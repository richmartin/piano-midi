"""pianod as a device of the piano server (docs/server.md): the grand.

The server decides what is played (the library, the scores and the queue are its own); pianod plays
it on this piano. It connects out to the server, is sent commands over an event stream, fetches the
piece it is told to load as timed events, plays them through the player (which knows this piano:
its calibration, its latency, its volume), and reports what the piano is doing.

  GET  <server>/api/device/stream?device=grand&kind=grand     commands, as server-sent events
  POST <server>/api/device/report {device, seq, state}        after every command, when the piece
                                                              ends, and every few seconds while playing
  GET  <server><events path>                                  {id, duration, hands, events[[t, kind, a, b, staff?]]}

Authorization: Bearer PIANO_DEVICE_TOKEN (the server's own; kept in /var/lib/piano/server.env).
The house's quiet hours are this piano's business, so they are kept here: inside PIANO_CURFEW a
piece is loaded but not played, and the report says why.
"""

from __future__ import annotations

import json
import logging
import threading
import time
import urllib.error
import urllib.request

from . import live
from .smf import Event

LOG = logging.getLogger("pianod")
DEVICE = "grand"
BEAT = 5.0                    # seconds between reports while a piece plays
RETRY = (1, 2, 5, 10, 30)     # seconds to wait before connecting again, growing


def to_own(volume: int) -> int:
    """The server's volume (0-127) on this piano's own scale (1-11)."""
    return 1 + round(max(0, min(127, int(volume))) * 10 / 127)


def from_own(volume: int) -> int:
    return round((volume - 1) * 12.7)


class Link:
    def __init__(self, base: str, token: str, player, fetch=None, post=None, curfew: str = live.CURFEW,
                 wall=time.time, on_load=None):
        self.base, self.token, self.player = base.rstrip("/"), token, player
        self.fetch = fetch or self._fetch
        self.post = post or self._post
        self.curfew, self.wall = curfew, wall
        self.on_load = on_load          # called when the server takes the piano over (the daemon drops its own queue)
        self.on_volume = None           # called when the server has changed the volume (the daemon keeps it)
        self.lock = threading.RLock()
        self.piece: str | None = None
        self.all: list = []             # the piece's events with their staves: [(Event, staff)]
        self.piece_hands: list[int] = []
        self.hands: list[int] | None = None
        self.volume: int | None = None  # as the server last set it (0-127); None: the piano's own
        self.n = 0                      # the last command carried out
        self.seq = 0
        self.error: str | None = None
        self.connected = False
        self.queue_state: dict = {}     # the server's own account of what is on here (refresh_queue)

    # --- the network ---------------------------------------------------------------------
    def _open(self, path: str, data: bytes | None = None, timeout: float = 20):
        req = urllib.request.Request(self.base + path, data=data, headers={
            "Authorization": f"Bearer {self.token}", "User-Agent": "pianod", "Content-Type": "application/json"})
        return urllib.request.urlopen(req, timeout=timeout)

    def _fetch(self, path: str) -> dict:
        if not path.startswith("/api/pieces/"):
            raise ValueError(f"not a piece of the server's: {path!r}")
        with self._open(path) as r:
            return json.load(r)

    def _post(self, report: dict) -> None:
        try:
            with self._open("/api/device/report", json.dumps(report).encode(), timeout=10) as r:
                r.read()
        except urllib.error.HTTPError as e:      # refused: say why in our own log, the server has it too
            LOG.warning("the server refused a report: %s %s", e.code, e.read()[:200])
        except OSError as e:
            LOG.warning("a report didn't reach the server: %s", e)

    def panel(self, cmd: str, body: dict) -> dict:
        """One of the panel's library or queue commands, answered by the server (which has the
        library and the queue; docs/server.md). The reply's own fields, or ValueError with the
        server's words."""
        try:
            with self._open(f"/api/panel/{cmd}", json.dumps(body).encode(), timeout=15) as r:
                reply = json.load(r)
        except urllib.error.HTTPError as e:
            try:
                reply = json.load(e)
            except ValueError:
                reply = {"error": f"the piano server answered {e.code}"}
        except OSError as e:
            raise ValueError(f"the piano server isn't answering ({e})") from None
        if not reply.get("ok"):
            raise ValueError(reply.get("error") or "the piano server refused")
        return {k: v for k, v in reply.items() if k != "ok"}

    def refresh_queue(self) -> None:
        """What the server's queue says is on here (the title, where it is in the queue), for the
        panel's display. Best effort: the piano plays on without it."""
        try:
            self.queue_state = self.panel("state", {}).get("state") or {}
        except ValueError as e:
            LOG.warning("couldn't ask the server what is on: %s", e)

    # --- what the piano is doing ------------------------------------------------------------
    def quiet(self) -> bool:
        return live.in_curfew(self.curfew, self.wall())

    def state(self, ended: bool = False) -> dict:
        p = self.player
        return {"piece": self.piece, "playing": bool(p.playing) and self.piece is not None and not ended,
                "pos": round(p.position(), 2) if self.piece else 0.0,
                "duration": round(p.duration, 2) if self.piece else 0.0,
                "transpose": p.transpose if self.piece else 0, "speed": p.speed if self.piece else 1.0,
                "hands": self.hands, "volume": self.volume if self.volume is not None else from_own(p.volume),
                "ended": ended, "error": self.error, "n": self.n,
                "device": {"curfew": self.quiet(), "midi_out": bool(getattr(p.out, "connected", True))}}

    def report(self, ended: bool = False) -> None:
        with self.lock:
            self.seq += 1
            body = {"device": DEVICE, "seq": self.seq, "state": self.state(ended)}
        self.post(body)

    def release(self) -> None:
        """The piano has been given something else to do at the piano itself (the panel, the
        keyboard): what the server had on it is over, and the server is told."""
        with self.lock:
            if self.piece is None:
                return
            self.piece, self.all, self.piece_hands, self.hands = None, [], [], None
        self.report()

    def ended(self) -> None:
        """From the player: the piece played to its end. Said once; the server moves its queue on."""
        if self.piece is not None:
            self.report(ended=True)

    # --- commands ---------------------------------------------------------------------------
    def handle(self, cmd: dict) -> None:
        """Carry out one command and report. A command that can't be carried out is reported
        with its reason and leaves n where it was."""
        name = cmd.get("cmd")
        with self.lock:
            try:
                do = {"hello": self._hello, "load": self._load, "play": self._play, "pause": self._pause,
                      "seek": self._seek, "set": self._set, "stop": self._stop}.get(name)
                if do is None:
                    raise ValueError(f"unknown command {name!r}")
                self.error = None
                do(cmd)
                self.n = int(cmd.get("n") or self.n)
            except (ValueError, KeyError, TypeError, OSError) as e:
                self.error = f"{name}: {e}"
                LOG.warning("from the server: %s", self.error)
        self.report()

    def _hello(self, cmd):
        pass

    def _clear(self):
        self.player.stop()
        self.player.load([], 0.0, "")
        self.piece, self.all, self.piece_hands, self.hands = None, [], [], None
        self.queue_state = {k: v for k, v in self.queue_state.items() if k == "works"}   # nothing of the server's is on

    def _events(self) -> list:
        return [e for e, staff in self.all if self.hands is None or not staff or staff in self.hands]

    def _check_hands(self, hands):
        if hands is None:
            return None
        if not isinstance(hands, list) or not hands or not set(hands) <= set(self.piece_hands):
            raise ValueError(f"the hands to play must be some of {self.piece_hands}, and at least one")
        return sorted(set(hands))

    def _load(self, cmd):
        try:
            got = self.fetch(str(cmd["events"]))
            rows = got["events"]
            events = [(Event(str(r[1]), float(r[0]), int(r[2]), int(r[3]), int(r[5]) if len(r) > 5 else 0),
                       int(r[4]) if len(r) > 4 else 0) for r in rows]
            if not any(e.kind == "on" for e, _ in events):
                raise ValueError("the piece has no notes")
        except Exception:
            self._clear()                           # the old piece is over either way
            raise
        if self.on_load:
            self.on_load()
        self.piece, self.all = str(cmd["piece"]), events
        self.piece_hands = [int(h) for h in got.get("hands") or []]
        self.hands = self._check_hands(cmd.get("hands"))
        self.player.load(self._events(), float(got.get("duration") or cmd.get("duration") or 0.0), str(cmd.get("title") or ""))
        self.player.reshape(transpose=int(cmd.get("transpose") or 0), speed=float(cmd.get("speed") or 1.0))
        if cmd.get("at"):
            self.player.seek(float(cmd["at"]))
        self.queue_state = {"id": self.piece, "title": cmd.get("title"), "composer": cmd.get("composer")}
        self.refresh_queue()
        if cmd.get("play"):
            self._play(cmd)

    def _loaded(self):
        if self.piece is None:
            raise ValueError("nothing is loaded")

    def _play(self, cmd):
        self._loaded()
        if self.quiet():
            raise ValueError(f"quiet hours ({self.curfew}): the piano isn't played now")
        self.player.play()

    def _pause(self, cmd):
        self._loaded()
        self.player.pause()

    def _seek(self, cmd):
        self._loaded()
        self.player.seek(float(cmd["t"]))

    def _stop(self, cmd):
        self._clear()

    def _set(self, cmd):
        extra = set(cmd) - {"cmd", "n", "transpose", "speed", "hands", "volume"}
        if extra:
            raise ValueError(f"unknown setting {sorted(extra)[0]!r}")
        if "volume" in cmd:
            v = cmd["volume"]
            if isinstance(v, bool) or not isinstance(v, int) or not 0 <= v <= 127:
                raise ValueError("volume is from 0 to 127")
            self.player.set_volume(to_own(v))
            self.volume = v
            if self.on_volume:
                self.on_volume()                 # kept, so the piano comes back as loud as it was left
        if "transpose" in cmd or "speed" in cmd or "hands" in cmd:
            self._loaded()
            events = None
            if "hands" in cmd:
                hands = self._check_hands(cmd["hands"])
                self.hands, events = hands, None
                events = self._events()
            self.player.reshape(transpose=cmd.get("transpose"), speed=cmd.get("speed"), events=events)

    # --- the stream ---------------------------------------------------------------------------
    def read(self, lines) -> None:
        """Server-sent events: each `data:` line is a command; a comment line (": ...") keeps the
        stream open and is nothing."""
        for raw in lines:
            line = raw.decode("utf-8", "replace").rstrip("\r\n")
            if not line.startswith("data:"):
                continue
            try:
                cmd = json.loads(line[5:].strip())
                if not isinstance(cmd, dict):
                    raise ValueError
            except ValueError:
                with self.lock:
                    self.error = "not a command: " + line[5:60].strip()
                self.report()
                continue
            self.handle(cmd)

    def run(self) -> None:
        """In its own thread, for good: hold the stream, and when it drops (the server restarting,
        the network) stop what the server was playing here and connect again."""
        threading.Thread(target=self._beat, daemon=True, name="device-beat").start()
        tries = 0
        while True:
            try:
                with self._open("/api/device/stream?device=grand&kind=grand", timeout=60) as r:
                    self.connected, tries = True, 0
                    LOG.info("connected to the piano server at %s", self.base)
                    self.read(r)
            except Exception as e:          # whatever it was, the piano must go on trying
                LOG.warning("the piano server's stream: %s", e)
            self.connected = False
            with self.lock:
                if self.piece is not None:      # what the server was playing here is over (docs/server.md)
                    self._clear()
            time.sleep(RETRY[min(tries, len(RETRY) - 1)])
            tries += 1

    def _beat(self) -> None:
        while True:
            time.sleep(BEAT)
            if self.connected and self.piece is not None and self.player.playing:
                self.report()
