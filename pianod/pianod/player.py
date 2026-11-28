"""Plays a loaded piece to the piano, on time.

The scheduling itself is a pure Cursor over the event list (tested without threads); the Player
wraps it in one worker thread with a monotonic clock. Timing is all local — the network is never
in the play path.

With a Calibration, the piece goes through the playback model (calibration.py): the file's
velocities are fitted to the piano at the current volume, and every note is sent early, held long
enough and pitched in velocity for its key. Playback then starts LEAD after play, so the first
notes can go early too. Without one, volume is 1-11 as plain velocity scaling, matching the old
browser player: 11 is the file as written. Either way volume 1 is silence (the notes are
skipped, not sent at velocity 0).
"""

from __future__ import annotations

import threading
import time

from .calibration import LEAD, file_loudness
from .smf import Event

TICK = 0.05                    # longest the worker sleeps between looks at the clock
LOW, HIGH = 21, 108            # the piano's keys, A0 to C8
SPEEDS = (0.25, 2.0)           # as slow and as fast as a piece is played
TRANSPOSE = 12                 # half steps either way


def shape(events: list, transpose: int = 0, speed: float = 1.0) -> list:
    """The piece moved to another key and another speed: every note `transpose` half steps up (a note
    pushed off the keyboard comes back an octave, staying in the key), every time divided by
    `speed`. The pedals move in time only. Unchanged events are passed through as they are."""
    if not transpose and speed == 1.0:
        return events
    out = []
    for e in events:
        a = e.a
        if e.kind != "cc" and transpose:
            a += transpose
            while a > HIGH:
                a -= 12
            while a < LOW:
                a += 12
        out.append(e._replace(time=e.time / speed, a=a))
    return out


def scale_velocity(velocity: int, volume: int) -> int:
    """Volume 1-11 -> velocity; 0 means don't play the note at all."""
    factor = (max(1, min(11, volume)) - 1) / 10
    if factor == 0:
        return 0
    return max(1, min(127, round(velocity * factor)))


class Cursor:
    """A position in a sorted event list: hand over everything due, in order, exactly once."""

    def __init__(self, events: list):
        self.events = events
        self.i = 0
        self.min_sound: float | None = None

    def seek(self, t: float, lead: float = 0.0) -> None:
        """Position at t. With a lead, start that much earlier in send time — rendered events go
        out ahead of their sound — but skip anything meant to sound before t."""
        self.i = 0
        while self.i < len(self.events) and self.events[self.i].time < t - lead:
            self.i += 1
        self.min_sound = t if lead else None

    def due(self, elapsed: float) -> list:
        start = self.i
        while self.i < len(self.events) and self.events[self.i].time <= elapsed:
            self.i += 1
        due = self.events[start:self.i]
        if self.min_sound is not None:
            due = [e for e in due if e.sound >= self.min_sound]
        return due

    def next_time(self) -> float | None:
        return self.events[self.i].time if self.i < len(self.events) else None


class Player:
    def __init__(self, out, clock=time.monotonic, on_event=None, calibration=None):
        self.out = out                      # a midiio.MidiOut
        self.cal = calibration              # a calibration.Calibration, or None: send as written
        self.clock = clock
        self.on_event = on_event            # called with each note-on sent (the echo gate)
        self.on_ended = None                # called (from the worker thread) when the piece ends
        self.lock = threading.RLock()
        self.cond = threading.Condition(self.lock)
        self.events: list[Event] = []
        self.duration = 0.0                 # of the piece as written; playing it takes _span
        self.transpose = 0                  # half steps
        self.speed = 1.0                    # 1 = as written
        self.title = ""
        self.volume = 8
        self.fit = True                     # velocities are MIDI's (a piece); False: the piano's own (a take)
        self.playing = False
        self._pos = 0.0                     # the playhead while paused
        self._started = 0.0                 # clock() at (virtual) position zero while playing
        self._cursor = Cursor([])
        self._lead = LEAD if calibration else 0.0
        self._gen = 0                       # bumped by stop/load/seek so a stale worker exits
        threading.Thread(target=self._run, daemon=True, name="player").start()

    # --- state -------------------------------------------------------------------------
    def load(self, events: list[Event], duration: float, title: str = "",
             fit: bool = True) -> None:
        with self.lock:
            self.fit = fit
            self._silence()
            self.events = events
            self.duration = duration
            self.title = title
            self.playing = False
            self._pos = 0.0
            self._cursor = Cursor(self._render())
            self._gen += 1
            self.cond.notify_all()

    def _render(self) -> list:
        events = shape(self.events, self.transpose, self.speed)
        if self.cal is None:
            return events
        # a piece's velocities are MIDI's, laid onto what this piano can play; a take's are the piano's own
        loudness = self.cal.standard(self.volume) if self.fit else file_loudness(events, self.volume, False)
        return self.cal.render(events, loudness)

    @property
    def _span(self) -> float:
        """How long the piece takes at this speed. The worker's clock runs in this, played, time;
        position, duration and seek speak of the piece as written, so a bar is where it always was."""
        return self.duration / self.speed

    def _played(self) -> float:
        return max(0.0, min(self._span, self.clock() - self._started)) if self.playing else self._pos

    def position(self) -> float:
        with self.lock:
            return self._played() * self.speed

    def reshape(self, transpose: int | None = None, speed: float | None = None,
                events: list | None = None) -> None:
        """Another key, another speed, or other notes of the same piece (a hand left out), from
        where the piece now is: it carries on playing, or stays paused, at the same bar."""
        if transpose is not None and not -TRANSPOSE <= transpose <= TRANSPOSE:
            raise ValueError(f"transpose is from -{TRANSPOSE} to {TRANSPOSE} half steps")
        if speed is not None and not SPEEDS[0] <= speed <= SPEEDS[1]:
            raise ValueError(f"speed is from {SPEEDS[0]} to {SPEEDS[1]}")
        with self.lock:
            at = self._played() * self.speed
            if transpose is not None:
                self.transpose = int(transpose)
            if speed is not None:
                self.speed = float(speed)
            if events is not None:
                self.events = events
            if not self.events:
                return
            self._silence()
            now = at / self.speed
            self._cursor = Cursor(self._render())
            self._cursor.seek(now, self._lead)
            self._pos = now
            if self.playing:
                self._started = self.clock() - now + self._lead
            self._gen += 1
            self.cond.notify_all()

    def refresh(self) -> None:
        """The model has moved (adapt.py): work out the rest of the piece again with it, from
        where the piece is, without touching what is sounding."""
        with self.lock:
            if self.cal is None or not self.events:
                return
            now = self.clock() - self._started if self.playing else self._pos
            self._cursor = Cursor(self._render())
            if self.playing:
                self._cursor.seek(now)          # what is already on its way stays as sent
                self._cursor.min_sound = None
            else:
                self._cursor.seek(now, self._lead)
            self.cond.notify_all()

    def set_volume(self, volume: int) -> None:
        if not 1 <= volume <= 11:
            raise ValueError("volume must be 1-11")
        with self.lock:
            if volume == self.volume:
                return
            self.volume = volume
            if self.cal is not None and self.events:
                # Velocity changes latency, so the whole piece re-renders; carry on from now.
                now = self.clock() - self._started if self.playing else self._pos
                self._cursor = Cursor(self._render())
                if self.playing:
                    self._cursor.seek(now)
                    self._cursor.min_sound = None
                else:
                    self._cursor.seek(now, self._lead)

    # --- transport ---------------------------------------------------------------------
    def play(self) -> None:
        with self.lock:
            if self.playing or not self.events:
                return
            if self._pos >= self._span:
                self._pos = 0.0
                self._cursor.seek(0.0)
            if self._lead:
                self._cursor.seek(self._pos, self._lead)
            self._started = self.clock() - self._pos + self._lead
            self.playing = True
            self.cond.notify_all()

    def pause(self) -> None:
        with self.lock:
            if not self.playing:
                return
            self._pos = self._played()
            self.playing = False
            self._silence()
            self.cond.notify_all()

    def stop(self) -> None:
        with self.lock:
            self.playing = False
            self._pos = 0.0
            self._cursor.seek(0.0)
            self._gen += 1
            self._silence()
            self.cond.notify_all()

    def seek(self, t: float) -> None:
        with self.lock:
            t = max(0.0, min(self.duration, t)) / self.speed
            self._silence()
            self._pos = t
            self._cursor.seek(t, self._lead)
            if self.playing:
                self._started = self.clock() - t + self._lead
            self._gen += 1
            self.cond.notify_all()

    def _silence(self) -> None:
        self.out.panic()

    # --- the worker ----------------------------------------------------------------------
    def _send(self, e: Event) -> None:
        if e.kind == "on":
            v = e.b if self.cal is not None else scale_velocity(e.b, self.volume)
            if v:
                self.out.note_on(e.a, v)
                if self.on_event:
                    self.on_event(e.a)
        elif e.kind == "off":
            self.out.note_off(e.a)
        elif e.kind == "cc":
            self.out.cc(e.a, e.b)

    def _run(self) -> None:
        while True:
            with self.cond:
                while not self.playing:
                    self.cond.wait()
                gen = self._gen
                elapsed = self.clock() - self._started
                due = self._cursor.due(elapsed)
                nxt = self._cursor.next_time()
                for e in due:
                    self._send(e)
                if nxt is None and elapsed >= self._span:
                    self.playing = False
                    self._pos = self._span
                    ended = self.on_ended
                else:
                    wait = min(TICK, max(0.0, (nxt if nxt is not None else self._span) - elapsed))
                    self.cond.wait(wait if wait > 0 else 0.001)
                    continue
            # The piece is over; tell the daemon outside the lock (it will likely load the next).
            if ended and gen == self._gen:
                ended()
