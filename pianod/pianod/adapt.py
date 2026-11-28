"""The model corrects itself as the piano plays.

The key sensors echo every note the solenoids play (observe.py), so each note is a measurement of
the model that sent it: it struck this long after it was sent, or it never sounded. The
calibration (calibration.py) stays the anchor: measured with the microphone, one isolated note at
a time. This holds the corrections on top of it, learnt from music, which a calibration run never
plays: chords, the pedal at length, soft notes in the middle of things.

What 110,000 observed notes showed (November 2026; docs/design.md) and so what is learnt:

  - **Lateness.** Notes strike later than the calibration predicts: about 4 ms for a loud note,
    20 ms for a soft one, twice that under the pedal; a millisecond or so more for every key
    already down; and each key by a few milliseconds of its own (3 to 16), steady over weeks.
    Three small tables, added together: by velocity band and pedal, by notes already down, by key.
  - **The floor.** A soft note sometimes never sounds however long it is held. When that
    happens the key is asked for more from the very next note, and eases back a step at a time
    only after many soft notes have sounded; if easing costs a note, it eases more slowly after.

A note released before it struck (85% of the notes that never sounded) teaches neither: the cure
for those is in the rendering, which no longer lets a note go before the model says it has struck.

Everything moves a little at a time and within bounds, so one glitch (an echo attributed to the
wrong note, someone leaning on the piano) cannot bend the model, and a wrong idea cannot run away.
Loudness is deliberately not learnt here: the sensors measure the speed of a key, the calibration
was made by ear (the microphone), and the two are not the same thing.
"""

from __future__ import annotations

import json
import os
import threading

from .calibration import MIN_VELOCITY

BANDS = (20, 30, 45, 60, 75, 90)      # sent velocity: the edges between the bands lateness is kept by
CROWD = 8                             # keys already down, counted no further than this
RATE = 0.03                           # how far one note moves a correction once it is settled
WILD = 15.0                           # ms: an error is counted as no more than this, whatever it was: late
                                      # strikes straggle far more than early ones, and it is the usual note
                                      # the model should be right about, not the average of the stragglers
MAX_TERM = 45.0                       # ms: the most any one table may hold
MAX_LATE = 60.0                       # ms: the most the three together may add (or take away)
STEP = 3                              # sent velocity: how much more a key is asked for when it didn't sound
MAX_FLOOR = 18                        # ... and the most, above the softest velocity the piano takes
NEAR = 8                              # a note sent harder than this above its key's floor and still silent
                                      # was not too soft: something else happened, and the floor is left alone
EASE_AFTER = 300                      # soft notes that sounded before a raised floor comes down a step
MATTERS = 4.0                         # ms: a correction that has moved this far is worth re-timing the piece for


def _band(ov: int) -> int:
    for i, edge in enumerate(BANDS):
        if ov < edge:
            return i
    return len(BANDS)


class Adapt:
    def __init__(self):
        self.lock = threading.Lock()
        self.vel: dict[str, list] = {}      # "<band>/<pedal>" -> [ms, notes]
        self.crowd: dict[str, list] = {}    # "<keys down>"   -> [ms, notes]   (none or one down: nothing added)
        self.key: dict[str, list] = {}      # "<key>"         -> [ms, notes]
        self.floors: dict[str, list] = {}   # "<key>/<pedal>" -> [sent velocity, soft notes sounded since, patience, eased]
        self.notes = 0
        self._moved = False
        self._drift = 0.0                   # how far the lateness tables have moved since anyone was told
        self.dirty = False

    # --- what the model is asked --------------------------------------------------------------
    def late(self, key: int, ov: int, pedal: bool, down: int = 0) -> float:
        """Milliseconds to add to the calibration's time from send to strike."""
        with self.lock:
            return self._late(key, ov, pedal, down)

    def _terms(self, key: int, ov: int, pedal: bool, down: int) -> list[list]:
        out = [self.vel.setdefault(f"{_band(ov)}/{int(bool(pedal))}", [0.0, 0]), self.key.setdefault(str(key), [0.0, 0])]
        if down > 1:
            out.append(self.crowd.setdefault(str(min(down, CROWD)), [0.0, 0]))
        return out

    def _late(self, key: int, ov: int, pedal: bool, down: int) -> float:
        total = self.vel.get(f"{_band(ov)}/{int(bool(pedal))}", (0.0,))[0] + self.key.get(str(key), (0.0,))[0]
        if down > 1:
            total += self.crowd.get(str(min(down, CROWD)), (0.0,))[0]
        return max(-MAX_LATE, min(MAX_LATE, total))

    def floor(self, key: int, pedal: bool) -> int:
        """The softest velocity to send this key (0: whatever the calibration says)."""
        with self.lock:
            return int(self.floors.get(f"{key}/{int(bool(pedal))}", (0,))[0])

    def moved(self) -> bool:
        """Has the model changed enough, since this was last asked, to be worth rendering what is
        playing again? (A floor raised: yes, at once. Lateness: once it has drifted by MATTERS.)"""
        with self.lock:
            was, self._moved = self._moved, False
            return was

    # --- what the piano teaches ---------------------------------------------------------------
    def learn(self, key: int, ov: int, pedal, down: int, strike_ms, held_ms, base_ms) -> None:
        """One note as observed: sent at velocity ov with `down` keys already sounding; it struck
        strike_ms after it was sent (None: it never sounded); held_ms is how long it had been held
        if it was released before it struck (else None); base_ms is what the calibration alone
        predicted."""
        pedal = bool(pedal)
        with self.lock:
            self.notes += 1
            self.dirty = True
            name = f"{key}/{int(pedal)}"
            if strike_ms is None:
                if held_ms is not None:
                    return                           # let go too soon: not the floor's doing
                f = self.floors.get(name) or [0, 0, 1, False]
                if ov > max(int(f[0]), MIN_VELOCITY) + NEAR:
                    return                           # not a soft note: whatever silenced it, it wasn't the floor
                self.floors[name] = f
                if f[3]:                             # easing down cost this note: ease more slowly from now on
                    f[2], f[3] = min(16, f[2] * 2), False
                f[0] = min(MIN_VELOCITY + MAX_FLOOR, max(int(f[0]), int(ov)) + STEP)
                f[1] = 0
                self._moved = True
                return
            if base_ms is None:
                return
            err = float(strike_ms) - (float(base_ms) + self._late(key, ov, pedal, down))
            err = max(-WILD, min(WILD, err))
            terms = self._terms(key, ov, pedal, down)
            for t in terms:
                # a new table entry takes what it sees; a settled one moves a little at a time
                rate = max(RATE, 1.0 / (t[1] + 1))
                t[0] = max(-MAX_TERM, min(MAX_TERM, t[0] + rate * err / len(terms)))
                t[1] += 1
            self._drift += RATE * abs(err)
            if self._drift >= MATTERS:
                self._drift, self._moved = 0.0, True
            f = self.floors.get(name)
            if f and f[0] and ov <= f[0] + 2:        # a soft one sounded: a raised floor may come back down, in time
                f[1] += 1
                if f[1] >= EASE_AFTER * f[2]:
                    f[0], f[1], f[3] = (f[0] - 1 if f[0] - 1 > MIN_VELOCITY else 0), 0, True

    # --- kept between runs ----------------------------------------------------------------------
    def save(self, path: str, anchor: str = "") -> None:
        """Written beside the calibration it corrects (anchor names that calibration)."""
        with self.lock:
            body = {"version": 1, "anchor": anchor, "notes": self.notes, "vel": self.vel, "crowd": self.crowd,
                    "key": self.key, "floors": self.floors}
            self.dirty = False
        tmp = path + ".tmp"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(body, f, separators=(",", ":"))
        os.replace(tmp, path)

    def summary(self) -> dict:
        """For the state and the log: how much has been learnt, in a few numbers."""
        with self.lock:
            keys = sorted(v[0] for v in self.key.values() if v[1] >= 20)
            return {"notes": self.notes,
                    "late_ms": {k: round(v[0], 1) for k, v in sorted(self.vel.items()) if v[1] >= 20},
                    "crowd_ms": {k: round(v[0], 1) for k, v in sorted(self.crowd.items(), key=lambda kv: int(kv[0])) if v[1] >= 20},
                    "key_ms": [round(keys[0], 1), round(keys[-1], 1)] if keys else None,
                    "floors": {k: v[0] for k, v in sorted(self.floors.items()) if v[0]}}


def load(path: str, anchor: str = "") -> Adapt:
    """What was learnt before, if it was learnt on top of this same calibration; else a fresh
    start (a new calibration has measured the piano again: the old corrections are about the old one)."""
    a = Adapt()
    try:
        with open(path, encoding="utf-8") as f:
            body = json.load(f)
        if body.get("version") == 1 and body.get("anchor") == anchor:
            a.vel, a.crowd, a.key = dict(body.get("vel") or {}), dict(body.get("crowd") or {}), dict(body.get("key") or {})
            a.floors = {k: (list(v) + [0, 1, False])[:4] for k, v in (body.get("floors") or {}).items()}
            a.notes = int(body.get("notes") or 0)
    except (OSError, ValueError, TypeError, AttributeError):
        pass
    return a
