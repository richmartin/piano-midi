"""pianod as the grand's device (docs/server.md): the commands the server sends are carried out on
the player, and the reports say what the piano is doing. The network is a scripted stand-in."""
import json

import pytest

from pianod import device
from pianod.midiio import CollectOut
from pianod.player import Player

EVENTS = {"id": "score-elise", "duration": 4.0, "hands": [1, 2], "events": [
    [0, "cc", 64, 127], [0, "on", 72, 80, 1], [0, "on", 48, 70, 2], [1.0, "off", 72, 0, 1], [1.0, "off", 48, 0, 2],
    [2.0, "on", 74, 80, 1], [3.0, "off", 74, 0, 1], [3.5, "cc", 64, 0]]}


def at(hour):
    """A wall-clock time today at that hour, local."""
    import time
    return time.mktime((2026, 11, 28, hour, 0, 0, 0, 0, -1))


class Clock:
    def __init__(self):
        self.t = 100.0

    def __call__(self):
        return self.t


@pytest.fixture
def link():
    clock = Clock()
    out = CollectOut()
    player = Player(out, clock=clock)
    fetched, reports = [], []

    def fetch(path):
        fetched.append(path)
        if "missing" in path:
            raise OSError("404 no such work")
        return EVENTS

    ln = device.Link("http://server", "token", player, fetch=fetch, post=reports.append, curfew="", wall=lambda: at(12))
    ln.clock, ln.out, ln.fetched, ln.reports = clock, out, fetched, reports
    return ln


LOAD = {"n": 2, "cmd": "load", "piece": "score-elise", "events": "/api/pieces/score-elise/events", "title": "Für Elise",
        "composer": "Beethoven", "duration": 4.0, "at": 0, "transpose": 0, "speed": 1, "hands": None, "play": True}


def test_hello_is_answered_with_a_report_of_nothing_loaded(link):
    link.handle({"n": 1, "cmd": "hello"})
    [r] = link.reports
    assert r["device"] == "grand" and r["seq"] == 1
    assert r["state"] == {"piece": None, "playing": False, "pos": 0.0, "duration": 0.0, "transpose": 0, "speed": 1.0,
                          "hands": None, "volume": 89, "ended": False, "error": None, "n": 1,
                          "device": {"curfew": False, "midi_out": True}}


def test_a_piece_is_fetched_loaded_and_played(link):
    link.handle(LOAD)
    assert link.fetched == ["/api/pieces/score-elise/events"]
    st = link.reports[-1]["state"]
    assert st["piece"] == "score-elise" and st["playing"] and st["duration"] == 4.0 and st["n"] == 2 and st["error"] is None
    assert link.player.title == "Für Elise" and len([e for e in link.player.events if e.kind == "on"]) == 3


def test_key_speed_hands_seek_pause_and_stop(link):
    link.handle(LOAD)
    link.handle({"n": 3, "cmd": "set", "transpose": 2, "speed": 0.5, "hands": [2]})
    st = link.reports[-1]["state"]
    assert (st["transpose"], st["speed"], st["hands"], st["n"]) == (2, 0.5, [2], 3)
    assert [e.a for e in link.player.events if e.kind == "on"] == [48]          # the right hand is left out
    assert [e.a for e in link.player.events if e.kind == "cc"] == [64, 64]      # the pedal still comes
    link.handle({"n": 4, "cmd": "seek", "t": 2.0})
    assert link.reports[-1]["state"]["pos"] == 2.0                             # in the piece's own time, whatever the speed
    link.handle({"n": 5, "cmd": "pause"})
    assert not link.reports[-1]["state"]["playing"] and link.reports[-1]["state"]["pos"] == 2.0
    link.handle({"n": 6, "cmd": "play"})
    assert link.reports[-1]["state"]["playing"]
    link.handle({"n": 7, "cmd": "set", "hands": None, "volume": 127})
    assert link.reports[-1]["state"]["hands"] is None and link.reports[-1]["state"]["volume"] == 127
    assert link.player.volume == 11 and len([e for e in link.player.events if e.kind == "on"]) == 3
    link.handle({"n": 8, "cmd": "stop"})
    st = link.reports[-1]["state"]
    assert st["piece"] is None and not st["playing"] and st["n"] == 8


def test_volume_is_the_pianos_own_scale(link):
    for sent, own in ((0, 1), (64, 6), (127, 11)):
        link.handle({"n": 1, "cmd": "set", "volume": sent})
        assert link.player.volume == own
    assert link.reports[-1]["state"]["volume"] == 127


def test_the_end_of_the_piece_is_reported_once(link):
    link.handle(LOAD)
    link.ended()
    st = link.reports[-1]["state"]
    assert st["ended"] and st["piece"] == "score-elise" and not st["playing"]
    link.report()
    assert not link.reports[-1]["state"]["ended"]


def test_what_cannot_be_done_is_reported_not_dropped(link):
    link.handle({**LOAD, "piece": "missing", "events": "/api/pieces/missing/events"})
    st = link.reports[-1]["state"]
    assert st["piece"] is None and "load: " in st["error"] and "no such work" in st["error"] and st["n"] == 0
    link.handle(LOAD)
    assert link.reports[-1]["state"]["error"] is None
    link.handle({"n": 3, "cmd": "set", "transpose": 40})
    assert "set: " in link.reports[-1]["state"]["error"] and link.reports[-1]["state"]["n"] == 2
    link.handle({"n": 4, "cmd": "dance"})
    assert "unknown command" in link.reports[-1]["state"]["error"]
    link.handle({"n": 5, "cmd": "set", "tempo": 2})
    assert "unknown" in link.reports[-1]["state"]["error"]
    link.handle({"n": 6, "cmd": "set", "hands": [3]})
    assert "hands" in link.reports[-1]["state"]["error"]


def test_in_quiet_hours_the_piano_is_not_played_and_says_why(link):
    link.curfew = "22:00-07:00"
    link.wall = lambda: at(23)
    link.handle(LOAD)
    st = link.reports[-1]["state"]
    assert not st["playing"] and "quiet hours" in st["error"] and st["device"]["curfew"]
    assert not any(m[0] == "on" for m in link.out.sent)
    link.handle({"n": 3, "cmd": "play"})
    assert not link.reports[-1]["state"]["playing"] and "quiet hours" in link.reports[-1]["state"]["error"]
    link.wall = lambda: at(8)
    link.handle({"n": 4, "cmd": "play"})
    assert link.reports[-1]["state"]["playing"] and link.reports[-1]["state"]["error"] is None


def test_the_stream_is_read_line_by_line_and_comments_are_no_commands(link):
    lines = [b": still here\n", b"\n", b'data: {"n": 1, "cmd": "hello"}\n', b"\n",
             b"data: " + json.dumps(LOAD).encode() + b"\n", b"\n", b"data: not json\n", b"\n"]
    link.read(iter(lines))
    assert [r["state"]["n"] for r in link.reports] == [1, 2, 2]
    assert "not a command" in link.reports[-1]["state"]["error"]
