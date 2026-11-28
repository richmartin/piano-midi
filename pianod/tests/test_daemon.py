"""The daemon's command handling, with a captured MIDI out and a tiny real library on disk."""

import json
import os
import time

import pytest

from pianod import daemon, smf
from pianod.midiio import CollectOut
from pianod.smf import Event


def tiny_piece(path, note):
    smf.save(path, [Event("on", 0.0, note, 100), Event("off", 0.02, note)])


@pytest.fixture
def d(tmp_path, monkeypatch):
    lib = {"composers": [{"name": "Bach, J.S.", "slug": "bach-js", "works": [
        {"id": "file-id-000001", "title": "Prelude", "url": "/midi-files/file-id-000001.mid"},
        {"id": "file-id-000002", "title": "Fugue", "url": "/midi-files/file-id-000002.mid"},
    ]}]}
    (tmp_path / "midi-files").mkdir()
    (tmp_path / "library.json").write_text(json.dumps(lib))
    tiny_piece(str(tmp_path / "midi-files" / "file-id-000001.mid"), 60)
    tiny_piece(str(tmp_path / "midi-files" / "file-id-000002.mid"), 62)
    monkeypatch.setattr(daemon, "DATA", str(tmp_path))
    monkeypatch.setattr(daemon, "SERVER_URL", "http://127.0.0.1:9")      # no test asks the real librarian
    return daemon.Pianod(out=CollectOut(), midi_in=None)


def ok(d, cmd, **kw):
    r = d.handle({"cmd": cmd, **kw})
    assert r["ok"], r.get("error")
    return r


def wait_for(cond, timeout=2.0):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if cond():
            return True
        time.sleep(0.005)
    return False


def test_status_shape(d):
    st = ok(d, "status")["state"]
    assert st["mode"] == "library"
    assert st["works"] == 2
    assert st["midi_out"] is True
    assert st["perf"]["state"] == "empty"


def test_unknown_command_fails_loudly(d):
    r = d.handle({"cmd": "frobnicate"})
    assert not r["ok"]
    assert "frobnicate" in r["error"]


def test_browse(d):
    r = ok(d, "composers")
    [bach] = r["composers"]                          # tidied by the catalogue on load
    assert (bach["name"], bach["slug"], bach["era"], bach["works"]) == ("Johann Sebastian Bach", "bach-js", "baroque", 2)
    r = ok(d, "works", slug="bach-js")
    assert sorted(w["title"] for w in r["works"]) == ["Fugue", "Prelude"]
    r = d.handle({"cmd": "works", "slug": "nobody"})
    assert not r["ok"]


def test_long_lists_come_in_pages_the_badge_can_read():
    from pianod.daemon import PAGE_BYTES, page
    items = [{"id": f"file-id-{i:06}", "title": "A rather long title, Op. %d" % i} for i in range(300)]
    got, offset, pages = [], 0, 0
    while offset is not None:
        r = page({"offset": offset}, "works", items)
        assert len(json.dumps(r)) < 4096 and len(json.dumps(r)) < PAGE_BYTES + 100
        got += r["works"]
        offset = r["next"]
        pages += 1
    assert got == items and pages > 5
    assert page({}, "works", items) == {"works": items}          # the CLI: everything at once
    assert page({"offset": 0}, "works", []) == {"works": [], "next": None}


def test_play_composer_runs_the_queue_to_the_end(d):
    ok(d, "play", slug="bach-js")
    # (index 1 and not playing is also true for a moment before the second piece starts)
    assert wait_for(lambda: not d.player.playing and d.index == 1
                    and len([s for s in d.out.sent if s[0] == "on"]) == 2)
    ons = [s for s in d.out.sent if s[0] == "on"]
    # Its notes are velocity 100 of MIDI's 127: that far up what the piano can play (sent 12 to 100).
    assert sorted(ons) == [("on", 60, 81), ("on", 62, 81)]
    st = d.state()
    assert st["title"] == d.queue[-1]["title"]


def test_play_ids_and_queue(d):
    ok(d, "play", ids=["file-id-000002"])
    r = ok(d, "queue")
    assert r["queue"] == ["Fugue"]
    assert wait_for(lambda: not d.player.playing)


def test_play_needs_a_target(d):
    r = d.handle({"cmd": "play"})
    assert not r["ok"]
    assert "play needs ids, slug" in r["error"]


def test_toggle_with_nothing_queued(d):
    r = d.handle({"cmd": "toggle"})
    assert not r["ok"]


def test_volume_is_validated_and_persists(d, tmp_path):
    ok(d, "volume", v=3)
    assert d.player.volume == 3
    assert not d.handle({"cmd": "volume", "v": 0})["ok"]
    assert not d.handle({"cmd": "volume", "v": 99})["ok"]
    # A fresh daemon picks the volume up again.
    d2 = daemon.Pianod(out=CollectOut(), midi_in=None)
    assert d2.player.volume == 3


def test_mode_switch_stops_playback(d):
    ok(d, "play", slug="bach-js")
    ok(d, "mode", mode="performance")
    assert not d.player.playing
    assert d.mode == "performance"
    assert not d.handle({"cmd": "mode", "mode": "disco"})["ok"]
    d.looper.layers.append(object())       # a take in the loop station: not thrown away by Play
    d.looper.state = "stopped"
    r = d.handle({"cmd": "play", "slug": "bach-js"})
    assert not r["ok"] and "take" in r["error"] and d.mode == "performance"


def test_play_from_the_library_leaves_an_empty_performance_mode(d):
    ok(d, "mode", mode="performance")
    ok(d, "play", slug="bach-js")          # nothing recorded: nothing to lose, so it just plays
    assert d.mode == "library" and d.player.playing


def test_perf_commands_need_performance_mode(d):
    r = d.handle({"cmd": "perf_record"})
    assert not r["ok"]
    assert "performance" in r["error"]


def test_perf_record_take_save(d, tmp_path):
    ok(d, "mode", mode="performance")
    ok(d, "perf_record")
    d.looper.note_in("on", 60, 90, now=d.looper._rec_start + 0.1)
    d.looper.note_in("off", 60, now=d.looper._rec_start + 0.3)
    ok(d, "perf_take")
    r = ok(d, "perf_save", title="Evening noodle")
    assert r["saved"] == "Evening noodle.mid"
    recs = ok(d, "recordings")["works"]
    assert recs[0]["title"] == "Evening noodle"
    # And a recording can be played back through the library queue.
    ok(d, "mode", mode="library")
    ok(d, "play", ids=[recs[0]["id"]])
    assert wait_for(lambda: not d.player.playing)
    # A take isn't fitted: sensor 90 as played, sent as 99 by the default curve, at volume 8.
    assert ("on", 60, 99) in d.out.sent


def test_perf_save_with_nothing_recorded(d):
    ok(d, "mode", mode="performance")
    r = d.handle({"cmd": "perf_save"})
    assert not r["ok"]


def test_panic_stops_and_silences(d):
    ok(d, "play", slug="bach-js")
    assert wait_for(lambda: any(s[0] == "on" for s in d.out.sent))
    ok(d, "panic")
    assert not d.player.playing
    assert ("cc", 123, 0) in d.out.sent


def test_calibrate_needs_a_working_mic(d):
    d.mic = {"ok": False, "why": "no mic plugged in"}
    r = d.handle({"cmd": "calibrate", "delay": 10})
    assert not r["ok"] and "no mic plugged in" in r["error"]
    assert d.calib is None


def test_calibrate_blocks_playback_and_fails_cleanly_with_no_piano(d, monkeypatch):
    from pianod import calibrate
    monkeypatch.setattr(calibrate.Mic, "find", classmethod(lambda cls: None))
    d.mic = {"ok": True, "name": "test"}
    ok(d, "calibrate")
    assert ok(d, "status")["state"]["calib"]["phase"] in ("preflight", "measuring")
    r = d.handle({"cmd": "play", "slug": "bach-js"})
    assert not r["ok"] and "calibrating" in r["error"]
    # Nothing answers on the key sensors, so preflight names the wagon settings.
    assert wait_for(lambda: d.calib.finished, timeout=5)
    c = ok(d, "status")["state"]["calib"]
    assert c["phase"] == "failed" and "MIDI button" in c["message"]
    ok(d, "play", slug="bach-js")                  # free again


def test_a_delayed_calibration_fails_before_the_countdown_not_after(d, monkeypatch):
    """Preflight runs at once: nobody goes out for ten minutes to come back to a failure."""
    from pianod import calibrate
    monkeypatch.setattr(calibrate.Mic, "find", classmethod(lambda cls: None))
    d.mic = {"ok": True, "name": "test"}
    ok(d, "calibrate", delay=10)
    assert wait_for(lambda: d.calib.finished, timeout=5)
    assert d.calib.phase == "failed" and d.calib.starts_at is None
    assert ok(d, "calibrate_summary")["lines"] == []


def test_favourites_star_and_unstar_and_play(d):
    assert ok(d, "fav", id="file-id-000002")["fav"] is True
    assert [w["id"] for w in ok(d, "favourites")["works"]] == ["file-id-000002"]
    assert ok(d, "shelves")["favourites"] == 1
    ok(d, "play", favourites=True)
    assert d.state()["fav"] is True
    assert ok(d, "fav", id="file-id-000002")["fav"] is False
    assert ok(d, "favourites")["works"] == []
    assert not d.handle({"cmd": "fav", "id": "file-id-999999"})["ok"]


def test_keys_go_to_the_panel_in_batches_and_short_notes_still_flash(d):
    got = []
    d.listeners.append(got.append)
    d._key_moved(60, True)
    d._key_moved(60, False)          # released within the batch
    d._key_moved(64, True)
    d._flush_keys(100.0)
    d._flush_keys(100.01)            # too soon: nothing
    d._flush_keys(100.1)
    keys = [m for m in got if m.get("type") == "keys"]
    assert keys[0] == {"type": "keys", "on": [60, 64], "off": []}
    assert keys[1] == {"type": "keys", "on": [], "off": [60]}
    assert len(keys) == 2


def test_the_panel_numbers_requests_with_rid_so_fav_keeps_its_work_id(d):
    sent, lines = [], [json.dumps({"cmd": "fav", "id": "file-id-000002", "rid": 7}), None]
    daemon._serve_lines(d, lambda: lines.pop(0), sent.append, False, "test")
    wait_for(lambda: sent)
    reply = json.loads(sent[0])
    assert reply["ok"] and reply["fav"] is True and reply["rid"] == 7 and "id" not in reply


def test_failures_are_logged_and_bugs_dont_kill_the_connection(d, caplog, monkeypatch):
    with caplog.at_level("WARNING", logger="pianod"):
        r = d.handle({"cmd": "pianist_works"})              # no slug
        assert not r["ok"] and r["error"] == "pianist_works: missing 'slug'"
        monkeypatch.setattr(d.lib, "pianist_list", lambda: 1 / 0)
        r = d.handle({"cmd": "pianists"})
        assert not r["ok"] and "ZeroDivisionError" in r["error"]
    text = caplog.text
    assert "pianist_works failed: missing 'slug'" in text and "pianists crashed" in text


def test_the_panel_can_log(d, caplog):
    with caplog.at_level("WARNING", logger="pianod"):
        assert d.handle({"cmd": "log", "text": "Traceback: boom"})["ok"]
    assert "panel: Traceback: boom" in caplog.text


def test_every_list_the_panel_asks_for_as_it_asks(d):
    """The panel's requests exactly as badge/CIRCUITPY/app.py sends them (fetch: paged, compact)."""
    lib = json.load(open(f"{daemon.DATA}/library.json"))
    lib["composers"][0]["works"][0]["title"] = "Sonata in D"        # so there's a collection
    open(f"{daemon.DATA}/library.json", "w").write(json.dumps(lib))
    d.lib.load()
    assert ok(d, "shelves")["collections"]
    def fetch(cmd, key, **kw):
        items, offset = [], 0
        while offset is not None:
            r = ok(d, cmd, offset=offset, compact=1, **kw)
            items += r[key]
            offset = r.get("next")
        return items
    composers = fetch("composers", "composers")
    assert fetch("works", "works", slug=composers[0][0])
    for p in fetch("pianists", "pianists"):
        fetch("pianist_works", "works", slug=p[0])
    for c in ok(d, "shelves")["collections"]:
        assert fetch("collection", "works", collection=c["slug"])
    fetch("favourites", "works")
    fetch("recordings", "works")


def test_a_work_republished_since_the_last_sync_is_fetched_when_asked_for(d, monkeypatch):
    # The web player is served by the librarian: it can offer a work this mirror hasn't got.
    newer = {"composers": [{"name": "Gershwin, George", "slug": "gershwin", "works": [
        {"id": "file-id-000811", "title": "Rhapsody in Blue", "url": "/midi-files/file-id-000811.mid"}]}]}
    piece = os.path.join(daemon.DATA, "rhapsody.mid")
    tiny_piece(piece, 64)
    fetched = []

    def fetch(url):
        fetched.append(url)
        if url.endswith("library.json"):
            return json.dumps(newer).encode()
        return open(piece, "rb").read()

    real = d.lib.sync
    monkeypatch.setattr(d.lib, "sync", lambda base, only=None: real(base, fetch=fetch, only=only))
    ok(d, "play", ids=["file-id-000811"])
    assert d.state()["title"] == "Rhapsody in Blue"
    assert len(fetched) == 2
    r = d.handle({"cmd": "play", "ids": ["file-id-999999"]})     # really not there: still an error
    assert not r["ok"] and "no such work" in r["error"]


def test_a_panel_that_stops_reading_cant_stop_the_music(d):
    # 2026-11-02 09:18: the badge wedged, a write to it blocked, and playback stopped with it.
    import threading
    stuck = threading.Event()
    lines = [json.dumps({"cmd": "status", "rid": 1})]
    reader_done = threading.Event()

    def read_line():
        if lines:
            return lines.pop(0)
        reader_done.wait()
        return None

    def write_line(s):
        stuck.wait()                                   # never returns until the test ends

    t = threading.Thread(target=daemon._serve_lines, args=(d, read_line, write_line, True, "panel"),
                         daemon=True)
    t.start()
    wait_for(lambda: d.listeners)
    start = time.monotonic()
    for _ in range(daemon.OUTBOX * 2):
        d._push()
    assert time.monotonic() - start < 2.0
    reader_done.set()
    stuck.set()
    t.join(2)
    assert not d.listeners


def test_a_score_handed_over_by_saxy_plays_and_shows_under_its_composer(d, tmp_path):
    import base64
    import io

    import mido
    f = mido.MidiFile()
    t = mido.MidiTrack()
    f.tracks.append(t)
    t.append(mido.Message("note_on", note=67, velocity=50, time=0))
    t.append(mido.Message("note_off", note=67, velocity=0, time=480))
    b = io.BytesIO()
    f.save(file=b)
    r = ok(d, "score_add", title="Ständchen", composer="F. Schubert",
           source={"kind": "saxy", "ref": "saxy:42"}, midi_b64=base64.b64encode(b.getvalue()).decode())
    sid = r["id"]
    w = d.lib.work(sid)
    assert w["composer"] == "Franz Schubert" and w["score"]
    assert ok(d, "scores")["scores"][0]["state"] == "ready"
    ok(d, "play", ids=[sid])
    assert d.state()["id"] == sid
    ok(d, "stop")
    ok(d, "score_remove", id=sid)
    with pytest.raises(ValueError):
        d.lib.work(sid)


PERFORM = {"notes": [{"startMs": 0.0, "endMs": 30.0, "pitch": 72, "velocity": 70, "measure": 1, "staff": 1},
                     {"startMs": 0.0, "endMs": 30.0, "pitch": 48, "velocity": 50, "measure": 1, "staff": 2}],
           "pedals": [], "barsMs": [0, 40.0], "measureMap": [{"index": 0, "measure": 1}],
           "tempoBpm": 60.0, "writtenTempoBpm": 60.0, "durationMs": 40.0, "style": "musical"}


@pytest.fixture
def score(d):
    """A score the piano performed itself: its print, and a performance that knows the hands."""
    def convert(path, kind, rec, workdir):
        open(os.path.join(workdir, "score.musicxml"), "w").write("<score-partwise/>")
        rec["parts"] = [{"id": "P1", "name": "Piano", "staves": 2}]
        return {"musicxml": "<score-partwise/>", "perform": PERFORM}
    d.scores.convert = convert
    sid = d.scores.add_upload("a.musicxml", b"<score-partwise/>", {"title": "Prelude in C", "composer": "Bach, J.S."})["id"]
    d.scores.step()
    return sid


def test_a_score_plays_one_hand_and_says_so(d, score):
    ok(d, "play", ids=[score])
    st = d.state()
    assert st["sheet"] and st["hands"] == [1, 2] and st["playing_hands"] == [1, 2]
    assert wait_for(lambda: not d.player.playing)
    assert sorted(m[1] for m in d.out.sent if m[0] == "on") == [48, 72]
    d.out.sent.clear()
    ok(d, "hands", play=[2])                              # the left hand alone: Rich plays the right
    assert d.state()["playing_hands"] == [2]
    ok(d, "toggle")
    assert wait_for(lambda: not d.player.playing)
    assert [m[1] for m in d.out.sent if m[0] == "on"] == [48]
    for bad in ([], [3], "left"):
        assert not d.handle({"cmd": "hands", "play": bad})["ok"]
    ok(d, "play", ids=["file-id-000001"])                 # a recording has no hands to choose
    assert d.state()["hands"] == [] and not d.state()["sheet"]
    r = d.handle({"cmd": "hands", "play": [1]})
    assert not r["ok"] and "hands" in r["error"]


def test_key_and_speed_are_set_reported_and_forgotten_with_the_piece(d):
    ok(d, "play", ids=["file-id-000001", "file-id-000002"])
    ok(d, "transpose", semitones=-2)
    ok(d, "speed", x=0.5)
    st = d.state()
    assert st["transpose"] == -2 and st["speed"] == 0.5
    assert not d.handle({"cmd": "transpose", "semitones": 40})["ok"]
    assert not d.handle({"cmd": "speed", "x": 0})["ok"]
    assert not d.handle({"cmd": "speed"})["ok"] and not d.handle({"cmd": "transpose", "x": 1})["ok"]
    assert wait_for(lambda: ("on", 58, 80) in d.out.sent or any(m[:2] == ("on", 58) for m in d.out.sent))
    ok(d, "next")                                         # another piece starts as it was written
    st = d.state()
    assert st["transpose"] == 0 and st["speed"] == 1.0


def test_the_sheet_of_a_score_and_performing_it_again(d, score):
    r = ok(d, "score_sheet", id=score)
    assert r["musicxml"] == "<score-partwise/>" and r["performance"]["barsMs"] == [0, 40]
    assert not d.handle({"cmd": "score_sheet", "id": "score-nothing"})["ok"]
    assert not d.handle({"cmd": "score_sheet"})["ok"]
    ok(d, "score_refresh", id=score, style="literal", tempo_scale=0.8)
    assert d.scores.list()[0]["style"] == "literal" and d.scores.list()[0]["tempo_scale"] == 0.8
    assert not d.handle({"cmd": "score_refresh", "id": score, "style": "swing"})["ok"]
    assert not d.handle({"cmd": "score_refresh", "id": score, "tempo": 0.8})["ok"]       # a misspelt field is refused


def test_a_score_can_start_in_its_key_at_its_speed_with_one_hand(d, score):
    ok(d, "play", ids=[score], transpose=2, speed=0.5, hands=[1])
    st = d.state()
    assert st["transpose"] == 2 and st["speed"] == 0.5 and st["playing_hands"] == [1]
    assert wait_for(lambda: not d.player.playing)
    assert [m[1] for m in d.out.sent if m[0] == "on"] == [74]
    assert not d.handle({"cmd": "play", "ids": ["file-id-000001"], "hands": [1]})["ok"]     # a recording has none
    ok(d, "play", ids=[score])                           # chosen again plainly: as written
    assert d.state()["transpose"] == 0 and d.state()["playing_hands"] == [1, 2]


def test_the_bookshelf_is_browsed_and_a_work_taken_from_it(d, monkeypatch):
    from pianod import shelf
    item = {"source": "openscore", "ref": "lc9", "title": "Ständchen", "composer": "Franz Schubert",
            "detail": "Schwanengesang", "group": "Lieder and songs", "formats": {"mxl": "https://x/lc9.mxl"},
            "auto": True, "page": "https://x"}
    d.shelf.items = [shelf.place(item)]
    top = ok(d, "shelf")
    assert [n["slug"] for n in top["nodes"]] == ["romantic"] and top["sources"]["sources"]
    works = ok(d, "shelf", path=["romantic", "schubert"])["items"]
    assert works[0]["title"] == "Ständchen" and works[0]["have"] is None and works[0]["exact"]
    r = d.handle({"cmd": "shelf", "path": ["rococo"]})
    assert not r["ok"] and "no such period" in r["error"]
    assert not d.handle({"cmd": "shelf", "paht": []})["ok"]                 # a misspelt field is refused
    d.scores.fetch = lambda url: b"PK\x03\x04 a compressed score"
    sid = ok(d, "score_import", item=works[0])["score"]["id"]
    now = ok(d, "shelf", path=["romantic", "schubert"])["items"][0]
    assert now["have"] == sid and now["have_state"] == "queued"            # on its way: not yet to be opened


# --- correcting a bar (the editing is Saxy's barpencil; test_bars.py has the rest) ---------

@pytest.fixture
def pencil(d, monkeypatch):
    import sys
    from pianod import bars
    monkeypatch.setattr(bars, "BIN", [sys.executable, os.path.join(os.path.dirname(__file__), "fake_barpencil.py")])
    xml = '<score-partwise><part id="P1"><measure number="1">C4/w|C3/w</measure></part></score-partwise>'

    def convert(path, kind, rec, workdir):
        if not os.path.exists(os.path.join(workdir, "score.musicxml")):
            open(os.path.join(workdir, "score.musicxml"), "w").write(xml)
            os.makedirs(os.path.join(workdir, "pages"))
            open(os.path.join(workdir, "pages", "1.png"), "wb").write(b"\x89PNG the page")
            json.dump({"pages": 1, "kept": [1], "measures": [{"part": "P1", "number": 1, "page": 1, "bbox": [1, 2, 3, 4],
                                                             "confidence": 0.3, "flags": ["unsure"]}]},
                      open(os.path.join(workdir, "reading.json"), "w"))
        rec["parts"] = [{"id": "P1", "name": "Piano", "staves": 2}]
        return {"musicxml": "<score-partwise/>", "perform": PERFORM}
    d.scores.convert = convert
    sid = d.scores.add_upload("a.pdf", b"%PDF-1.4", {"title": "Für Elise"})["id"]
    d.scores.step()
    return sid


def test_a_bar_is_read_previewed_and_written_by_command(d, pencil):
    r = ok(d, "score_bar", id=pencil, part="P1", n="1")
    assert r["staves"] == ["C4/w", "C3/w"] and r["print"]["doubtful"] and r["print"]["bbox"] == [1, 2, 3, 4]
    assert ok(d, "score_bar_preview", id=pencil, part="P1", n="1", staves=["D4/w", "C3/w"])["staves"][0] == "D4/w"
    r = ok(d, "score_bar_write", id=pencil, part="P1", n="1", staves=["D4/w", "C3/w"])
    assert r["score"]["edited"] == [["P1", "1"]] and r["bar"]["staves"][0] == "D4/w"
    bad = d.handle({"cmd": "score_bar_write", "id": pencil, "part": "P1", "n": "1", "staves": ["D4", "C3/w"]})
    assert bad == {"ok": False, "error": "staff 1 adds up to 2 beats of 4", "code": "bad_bar"}     # barpencil's own words
    assert d.handle({"cmd": "score_bar", "id": pencil, "part": "P1", "n": "7"})["code"] == "bad_ref"
    assert "unknown field" in d.handle({"cmd": "score_bar", "id": pencil, "part": "P1", "bar": "1"})["error"]
    assert "missing" in d.handle({"cmd": "score_bar", "id": pencil, "part": "P1"})["error"]
    assert "pages" in ok(d, "score_sheet", id=pencil)["reading"]            # the page knows there is a print to crop


def test_a_piano_without_the_bar_editor_says_so(d, pencil, monkeypatch):
    from pianod import bars
    monkeypatch.setattr(bars, "BIN", ["/nonexistent/barpencil"])
    r = d.handle({"cmd": "score_bar", "id": pencil, "part": "P1", "n": "1"})
    assert r == {"ok": False, "error": "the bar editor isn't installed on this piano (no barpencil)"}


# --- the piano as a device of the piano server (device.py has the rest) --------------------

def test_the_server_plays_a_piece_here_and_hears_when_it_ends(d):
    from pianod import device
    reports = []
    piece = {"id": "score-x", "duration": 0.05, "hands": [], "events": [[0, "on", 60, 80], [0.04, "off", 60, 0]]}
    ok(d, "play", ids=["file-id-000001"])                 # something of the piano's own is on
    d.link = device.Link("http://server", "t", d.player, fetch=lambda path: piece, post=reports.append, curfew="",
                         on_load=d._server_took_over)
    d.link.refresh_queue = lambda: None
    d.link.handle({"n": 1, "cmd": "load", "piece": "score-x", "events": "/api/pieces/score-x/events", "title": "X",
                   "duration": 0.05, "at": 0, "transpose": 0, "speed": 1, "hands": None, "play": True})
    assert d.state()["title"] == "X" and d.state()["server_piece"] == "score-x" and d.queue == []   # the queue is the server's now
    assert wait_for(lambda: any(r["state"]["ended"] for r in reports))
    assert ("on", 60) in [m[:2] for m in d.out.sent]
    d.link.handle({"n": 2, "cmd": "load", "piece": "score-x", "events": "/api/pieces/score-x/events", "title": "X", "play": False})
    d.queue, d.index = [{"id": "file-id-000001", "title": "Prelude", "composer": "Bach"}], 0
    d._load_current()                                     # a take chosen at the piano: the server is told its piece is over
    assert d.link.piece is None and reports[-1]["state"]["piece"] is None


def test_the_server_cannot_take_the_piano_from_someone_playing_it(d):
    from pianod import device
    reports = []
    d.link = device.Link("http://server", "t", d.player, fetch=lambda path: {"duration": 1, "events": [[0, "on", 60, 80], [1, "off", 60, 0]]},
                         post=reports.append, curfew="", on_load=d._server_took_over)
    d.mode = "performance"
    d.link.handle({"n": 1, "cmd": "load", "piece": "p", "events": "/api/pieces/p/events", "play": True})
    assert "Performance mode" in reports[-1]["state"]["error"] and not d.player.playing


def test_the_panels_library_and_queue_commands_are_the_servers_to_answer(d):
    from pianod import device
    asked = []

    class Server(device.Link):
        def panel(self, cmd, body):
            asked.append((cmd, body))
            if cmd == "fav":
                raise ValueError("no such work 'x'")
            return {"composers": [["bach", "Bach"]], "next": None} if cmd == "composers" else \
                {"state": {"id": "file-id-000009", "title": "Aragón", "composer": "Albéniz", "index": 0, "count": 3,
                           "next_title": "Tango", "works": 799}} if cmd == "state" else {}

    d.link = Server("http://server", "t", d.player, fetch=lambda p: {"duration": 9, "events": [[0, "on", 60, 80], [9, "off", 60, 0]]},
                    post=lambda r: None, curfew="", on_load=d._server_took_over)
    assert ok(d, "composers", offset=0, compact=1, rid=7)["composers"] == [["bach", "Bach"]]
    assert asked[-1] == ("composers", {"offset": 0, "compact": 1, "rid": 7})          # as the panel sent it
    ok(d, "play", slug="bach", shuffle=True)
    assert asked[-1] == ("play", {"slug": "bach", "shuffle": True}) and not d.player.playing   # the server sends the piece
    r = d.handle({"cmd": "fav", "id": "x"})
    assert r == {"ok": False, "error": "no such work 'x'"}                             # the server's words
    d.link.handle({"n": 1, "cmd": "load", "piece": "file-id-000009", "events": "/api/pieces/file-id-000009/events",
                   "title": "Aragón", "composer": "Albéniz", "play": True})
    st = ok(d, "status")["state"]
    assert (st["title"], st["composer"], st["index"], st["count"], st["next_title"], st["works"]) == \
        ("Aragón", "Albéniz", 0, 3, "Tango", 799) and st["playing"]
    ok(d, "next")
    assert asked[-1] == ("next", {})
    ok(d, "volume", v=5)                                   # the piano's own: answered here
    assert d.player.volume == 5 and asked[-1] == ("next", {})


def test_the_pianos_own_takes_and_modes_stay_at_the_piano(d):
    from pianod import device
    asked = []

    class Server(device.Link):
        def panel(self, cmd, body):
            asked.append(cmd)
            return {}

    d.link = Server("http://server", "t", d.player, post=lambda r: None, curfew="", on_load=d._server_took_over)
    r = d.handle({"cmd": "play", "ids": ["recording:nothing"]})
    assert not r["ok"] and "no such work" in r["error"] and asked == []                # looked for here, not on the server
    d.queue, d.index = [{"id": "file-id-000001", "title": "Prelude", "composer": "Bach"}], 0
    d._load_current()                                      # (something of the piano's own is on: a take, say)
    d.player.play()
    ok(d, "toggle")
    assert asked == [] and not d.player.playing            # its own piece: paused here, the server not asked


# --- the model corrects itself as the piano plays (adapt.py has the rest) ---------------------

def test_every_observed_note_teaches_the_model_and_it_is_kept(d, tmp_path):
    a = d.cal.adapt
    assert a is not None and a.notes == 0
    base = d.cal.base_l_on(60, 50)
    for _ in range(60):                                   # as the observer settles each note: 12 ms late, every time
        d._learn([0.0, 60, 50, 0, 0, base * 1000 + 12, 55, None, base * 1000, "library"])
    assert d.cal.l_on(60, 50) == pytest.approx(base + 0.012, abs=0.003)
    d._learn([0.0, 60, 13, 0, 0, None, None, None, 140.0, "library"])       # held, and silent: asked for more at once
    assert d.cal.velocity(60, 1.0) > 12 and a.moved()
    d._save_adapt()
    kept = json.loads((tmp_path / "adapt.json").read_text())
    assert kept["notes"] == 61 and kept["anchor"] == "defaults"


def test_what_is_playing_is_timed_again_when_the_model_moves(d):
    ok(d, "play", ids=["file-id-000001"])
    before = d.player._cursor
    d.player.refresh()
    assert d.player._cursor is not before and d.player.playing            # carried on, on the new timing


def test_a_fresh_model_is_taught_from_the_notes_already_observed(d, tmp_path):
    (tmp_path / "observe").mkdir(exist_ok=True)
    base = round(d.cal.base_l_on(64, 50) * 1000, 1)
    rows = [[1.0 + i, 64, 50, 0, 0, base + 10, 52, None, base, "library"] for i in range(80)] + ["not a row"]
    (tmp_path / "observe" / "2026-11-02.jsonl").write_text("\n".join(json.dumps(r) for r in rows) + "\n")
    a = __import__("pianod.adapt", fromlist=["Adapt"]).Adapt()
    d._teach_from_the_log(a)
    assert a.notes == 80 and a.late(64, 50, False, 0) == pytest.approx(10, abs=2)


def test_a_volume_set_from_the_server_is_kept_for_the_next_start(d, tmp_path):
    """Rich turned the piano down from his phone; an update rebooted the Pi and it came back loud."""
    from pianod import device
    d.link = device.Link("http://server", "t", d.player, post=lambda r: None, curfew="")
    d.link.on_volume = d._save_state
    d.link.handle({"n": 1, "cmd": "set", "volume": 51})
    assert d.player.volume == 5
    assert json.loads((tmp_path / "state.json").read_text())["volume"] == 5


def test_how_ornaments_are_fitted_can_be_switched_while_the_piano_runs(d):
    assert ok(d, "figures")["figures"] == "plain"
    assert ok(d, "figures", mode="even")["figures"] == "even" and d.cal.figures == "even"
    assert not d.handle({"cmd": "figures", "mode": "fancy"})["ok"]
    assert not d.handle({"cmd": "figures", "style": "even"})["ok"]
