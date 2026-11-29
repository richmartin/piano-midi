"""What this piano needs, per key, to sound a note when and how loud it is meant to.

The playback model (docs/design.md): a piece's events say when each note should *sound* and how
loud, in the piano's own key-sensor units. render() turns them into what to *send*, per key k:

  velocity   ov = clamp(iv * sv(k) + mv(k)); with the sustain pedal down at the strike, a soft
             note strikes weaker (C3 at 20-30: 15-20 dB quieter), so the key's pedal curve,
             sv_p / mv_p, from its own floor v_min_p — whichever asks for more
  latency    the note-on goes l_on(ov, k) early (l_on_p under the pedal: weaker strikes are
             slower), the note-off l_off(k) early; the sustain pedal l_cc_down / l_cc_up early,
             other pedals l_cc
  duration   the hold sent is at least md(ov, k), or the hammer is pulled back before it lands
  re-strike  a key needs mr(k) between its note-off and its next note-on to sound again

The result is in send-time order, and starts up to LEAD before the piece does. The numbers come
from calibration.json (written by a calibration run); without one, DEFAULTS — measured on this
piano's middle C and a sweep of all 88 keys, 2026-10-29 — apply to every key.
"""

from __future__ import annotations

import json
import logging
import os
from typing import Callable, NamedTuple

from .smf import Event

LOG = logging.getLogger("pianod")

LEAD = 0.25                    # the earliest anything is sent ahead of its sound time
_TINY = 0.002                  # the least gap between two messages for one key

DEFAULTS = {
    # sensor velocity wanted -> velocity to send: middle C's measured curve, fitted
    "sv": 1.466, "mv": -33.4,
    # (sent velocity, seconds): median strike times over all 88 keys, plus middle C at 70
    "l_on": [[15, 0.145], [30, 0.118], [60, 0.080], [70, 0.066]],
    "l_off": 0.048,
    # (sent velocity, seconds): the slowest key's shortest sounding hold, plus 20 ms
    "md": [[15, 0.150], [30, 0.120], [60, 0.060]],
    "mr": 0.100,               # not yet measured: a guess from the Gnossienne's re-strikes
}
L_CC = 0.048                   # pedals, unless measured: assumed to move like the dampers
# The sustain pedal, where the calibration did not time it. Measured on this piano 2026-11-29 from
# its own pedal sensor, five times each: reported down 61-68 ms after it was sent, up 82-87 ms.
L_CC_DOWN, L_CC_UP = 0.065, 0.085
# A change of pedal (up, and down again to catch the new harmony) is written by a player for a
# piano whose dampers fall at once: Zeus writes the two 90 ms apart. On this piano the pedal's
# sensor then reported it up for only about 55 ms (measured), and the dampers never settled on the
# strings: Rich heard the pedal as down throughout, every harmony blurred into the next. So the
# pedal stays up at least this long before it goes down again, and a key let go while it waits is
# held until the pedal has it. Not measured (there is no microphone): chosen, and judged by ear.
PEDAL_UP_MIN = 0.25
PEDAL_CATCH = 0.03             # a key held for the late pedal is let go this long after it is down
PEDAL_BRIEF = 0.08             # a pedal that, put down late, would be up again this soon is left out
MIN_VELOCITY = 12              # every key sounded at 12 when held long enough
RESTRIKE_LATE = 0.060          # a key struck again sooner than it can manage may land this late, no later
TOP_VELOCITY = 100             # sent harder than this, the piano plays no louder (measured, and
                               # again over 110,000 observed notes: the sensors stop at about 88)


class Sent(NamedTuple):
    """An event to send. `time` is when to send it; `sound` when it is meant to be heard."""
    kind: str
    time: float
    a: int
    b: int = 0
    sound: float = 0.0


def _interp(points, x: float) -> float:
    """Piecewise linear through (x, y) points, flat beyond the ends."""
    if x <= points[0][0]:
        return points[0][1]
    for (x0, y0), (x1, y1) in zip(points, points[1:]):
        if x <= x1:
            return y0 + (x - x0) * (y1 - y0) / (x1 - x0)
    return points[-1][1]


class Calibration:
    def __init__(self, keys: dict | None = None, l_cc: float = L_CC, info: dict | None = None,
                 l_cc_down: float | None = None, l_cc_up: float | None = None):
        self.keys = {int(k): {**DEFAULTS, **v} for k, v in (keys or {}).items()}
        self.l_cc = l_cc
        # the sustain pedal, measured from its own echo: lifting the dampers and dropping them
        self.l_cc_down = L_CC_DOWN if l_cc_down is None else l_cc_down
        self.l_cc_up = L_CC_UP if l_cc_up is None else l_cc_up
        self.info = info or {}             # when, which mic: whatever the run recorded
        self.adapt = None                  # adapt.Adapt: what playing has taught since (the daemon sets it)

    def _p(self, key: int) -> dict:
        return self.keys.get(key, DEFAULTS)

    def velocity(self, key: int, iv: float, pedal: bool = False) -> int:
        p = self._p(key)
        v = iv * p["sv"] + p["mv"]
        floor = MIN_VELOCITY
        if pedal and "sv_p" in p:
            v = max(v, iv * p["sv_p"] + p["mv_p"])
            floor = p.get("v_min_p", MIN_VELOCITY)
        if self.adapt is not None:         # a key that has lately not sounded this softly is asked for more
            floor = max(floor, self.adapt.floor(key, pedal))
        return max(floor, min(127, round(v)))

    # --- what the music asks for ------------------------------------------------------------
    def playable(self) -> tuple[float, float]:
        """The loudness this piano can play, in its sensors' units: from the softest strike that
        sounds to where striking harder gives no more. Each key's own ends come from its
        calibration (the velocity that just sounds, and the one past which it gets no louder);
        the range is the one nearly every key can cover, so a velocity means the same loudness
        from the bottom of the keyboard to the top and one odd key doesn't move it for the rest."""
        ps = list(self.keys.values()) or [DEFAULTS]
        floors = sorted((MIN_VELOCITY - p["mv"]) / p["sv"] for p in ps)
        tops = sorted((TOP_VELOCITY - p["mv"]) / p["sv"] for p in ps)
        return floors[min(len(floors) - 1, len(floors) * 9 // 10)], tops[len(tops) // 10]

    def standard(self, volume: int) -> Callable[[int], float]:
        """Stage one of the model: a velocity as MIDI means it (1 softest, 127 loudest) -> the
        loudness wanted of this piano, in its sensors' units.

        The volume comes first, as a factor on the velocity (8 is as written, 1 is silence): turned
        down, a piece is the same piece played softer. Then the scale is laid straight onto what
        the piano can play (playable). Nothing is fitted to the piece: what a score's dynamics
        mean is the music's business, and a recording of unknown scale is put right by the server
        before it is sent to any instrument."""
        floor, top = self.playable()
        factor = (max(1, min(11, volume)) - 1) / 7

        def loudness(v: int) -> float:
            if factor == 0:
                return 0.0
            return floor + (top - floor) * min(127.0, v * factor) / 127

        return loudness

    def base_l_on(self, key: int, ov: int, pedal: bool = False) -> float:
        """Send to strike, as the calibration measured it: one note alone."""
        p = self._p(key)
        return min(LEAD, _interp(p["l_on_p"] if pedal and p.get("l_on_p") else p["l_on"], ov))

    def l_on(self, key: int, ov: int, pedal: bool = False, down: int = 0) -> float:
        """Send to strike, as best known: the calibration, and what playing has taught since
        (adapt.py), with `down` other keys already sounding."""
        t = self.base_l_on(key, ov, pedal)
        if self.adapt is not None:
            t = max(0.0, t + self.adapt.late(key, ov, pedal, down) / 1000)
        return min(LEAD, t)

    def l_pedal(self, control: int, value: int) -> float:
        if control != 64:
            return min(LEAD, self.l_cc)
        return min(LEAD, self.l_cc_down if value >= 64 else self.l_cc_up)

    def l_off(self, key: int) -> float:
        return self._p(key)["l_off"]

    def md(self, key: int, ov: int) -> float:
        return _interp(self._p(key)["md"], ov)

    def mr(self, key: int) -> float:
        return self._p(key)["mr"]

    # --- the model ------------------------------------------------------------------------
    def render(self, events: list[Event], loudness: Callable[[int], float]) -> list[Sent]:
        """Sound-time events -> send-time events. `loudness` maps a file velocity to the
        sensor velocity wanted; 0 means don't play the note."""
        events = lifted(events)
        end = max((e.time for e in events), default=0.0)
        notes: list[list] = []                       # [key, t_on, t_off, ov, pedal]
        open_: dict[int, list] = {}
        pedal = False                                # the sustain pedal, in sound time
        # At one instant a release comes before a strike, whatever order the list has them in: a
        # note may end at the very moment the next of the same pitch begins, and read the other way
        # round the new note would be the one ended.
        for e in sorted(events, key=lambda e: (e.time, e.kind == "on")):
            if e.kind == "cc" and e.a == 64:
                pedal = e.b >= 64
            elif e.kind == "on":
                if e.a in open_:                     # re-struck without a note-off: end it here
                    open_.pop(e.a)[2] = e.time
                iv = loudness(e.b)
                note = [e.a, e.time, end, self.velocity(e.a, iv, pedal) if iv > 0 else 0, pedal, getattr(e, "fig", 0)]
                notes.append(note)
                open_[e.a] = note
            elif e.kind == "off" and e.a in open_:
                open_.pop(e.a)[2] = e.time

        out: list[Sent] = [Sent("cc", e.time - self.l_pedal(e.a, e.b), e.a, e.b, e.time)
                           for e in events if e.kind == "cc"]
        by_key: dict[int, list] = {}
        sounding: list[float] = []                   # when each note still down is let go
        for key, t_on, t_off, ov, pedal, _ in sorted(notes, key=lambda n: n[1]):
            if not ov:
                continue
            sounding = [t for t in sounding if t > t_on]
            strike = self.l_on(key, ov, pedal, len(sounding))        # slower with other keys down
            sounding.append(t_off)
            s_on = t_on - strike
            # Held at least as long as the key needs, and never let go before it is due to strike:
            # a note released before the hammer lands does not sound at all.
            s_off = max(t_off - self.l_off(key), s_on + self.md(key, ov), s_on + strike)
            by_key.setdefault(key, []).append([s_on, s_off, t_on, t_off, ov, strike])
        for key, ns in by_key.items():
            kept: list[list] = []
            for b in ns:
                while kept:
                    a = kept[-1]
                    b[0] = max(b[0], a[0] + 2 * _TINY)      # a loud note can't overtake a soft one
                    struck = a[0] + a[5]                    # the earliest the one before can be let go: as it strikes
                    free = b[0] - self.mr(key)              # ... and the latest, for the key to be back in time
                    if free >= struck:
                        a[1] = max(struck, min(a[1], free))
                        break
                    # The same key again sooner than it can do it. A note let go before it strikes
                    # is silent, and its half-thrown hammer spoils the next one as well (measured: an
                    # ornament of 70 ms notes came out as neither). So the note before is held until it
                    # strikes and this one waits for the key, if that makes it only a little late;
                    # otherwise the one before is not sent at all and this one is on time.
                    late = struck + self.mr(key) - b[0]
                    if late <= RESTRIKE_LATE:
                        a[1] = struck
                        b[0] = struck + self.mr(key)
                        b[1] = max(b[1], b[0] + b[5])
                        break
                    kept.pop()
                kept.append(b)
            for s_on, s_off, t_on, t_off, ov, _ in kept:
                out.append(Sent("on", s_on, key, ov, t_on))
                out.append(Sent("off", s_off, key, 0, t_off))
        # Send-time order; at the same instant, offs and pedals before ons.
        out.sort(key=lambda s: (s.time, s.kind == "on"))
        return out

    # --- the file -------------------------------------------------------------------------
    def to_json(self) -> dict:
        return {"version": 1, "info": self.info, "l_cc": self.l_cc,
                "l_cc_down": self.l_cc_down, "l_cc_up": self.l_cc_up,
                "keys": {str(k): v for k, v in sorted(self.keys.items())}}


def load(path: str) -> Calibration:
    """calibration.json, or the measured defaults if there isn't a usable one."""
    try:
        with open(path, encoding="utf-8") as f:
            d = json.load(f)
        if d.get("version") != 1:
            raise ValueError(f"unknown version {d.get('version')!r}")
        cal = Calibration(d.get("keys", {}), d.get("l_cc", L_CC), d.get("info", {}),
                          d.get("l_cc_down"), d.get("l_cc_up"))
        LOG.info("calibration: %s (%d keys)", path, len(cal.keys))
        return cal
    except FileNotFoundError:
        LOG.info("no calibration yet; using the measured defaults")
    except (OSError, ValueError, TypeError, AttributeError) as e:
        LOG.warning("calibration %s unusable (%s); using the measured defaults", path, e)
    return Calibration()


def file_loudness(events: list[Event], volume: int, fit: bool = True) -> Callable[[int], float]:
    """Loudness for a take recorded at this piano: its velocities are already in the sensors'
    units and are used as they are; the volume moves them above the floor in proportion (8 is as
    played, 1 is silence). `fit` is no longer honoured: pieces from the server go through
    Calibration.standard instead (the player chooses)."""
    FLOOR = 33.0
    factor = (max(1, min(11, volume)) - 1) / 7

    def loudness(v: int) -> float:
        if factor == 0:
            return 0.0
        return max(1.0, FLOOR + (max(FLOOR, min(120.0, v)) - FLOOR) * factor)

    return loudness


def lifted(events: list[Event]) -> list[Event]:
    """The events with every change of the sustain pedal given time to damp (PEDAL_UP_MIN): the
    pedal goes up when the music says and down again no sooner than the dampers need, and a key the
    music lets go while the pedal is still on its way is held until the pedal has caught it."""
    pedals = sorted((e for e in events if e.kind == "cc" and e.a == 64), key=lambda e: e.time)
    moved: dict[int, float] = {}                 # id(a pedal-down) -> when it goes down instead
    dropped: set[int] = set()
    holds: list[tuple[float, float]] = []        # (when the music put the pedal down, when it is down)
    up, i = None, 0
    while i < len(pedals):
        e = pedals[i]
        if e.b < 64:
            up = e.time
        elif up is not None and e.time - up < PEDAL_UP_MIN:
            late = up + PEDAL_UP_MIN
            after = pedals[i + 1] if i + 1 < len(pedals) else None
            if after is not None and after.b < 64 and after.time <= late + PEDAL_BRIEF:
                dropped.update((id(e), id(after)))       # too brief to be worth a late pedal: it stays up
                i += 2
                continue
            moved[id(e)] = late
            holds.append((e.time, late))
        i += 1
    if not moved and not dropped:
        return events
    out: list[Event] = []
    for e in events:
        if id(e) in dropped:
            continue
        if id(e) in moved:
            e = e._replace(time=moved[id(e)])
        elif e.kind == "off":
            for was, now in holds:
                if was <= e.time <= now:
                    e = e._replace(time=now + PEDAL_CATCH)
                    break
        out.append(e)
    return out
