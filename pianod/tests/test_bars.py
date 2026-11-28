"""The bar editor's piano side. The grammar and the rewriting are Saxy's `barpencil` (one
implementation, theirs); these pin the contract pianod calls it by and what pianod adds."""
import json
import os
import sys

import pytest

from pianod import bars, scores
from test_scores import PERFORM, MARKED

FAKE = os.path.join(os.path.dirname(__file__), "fake_barpencil.py")
SCORE = ('<score-partwise><part id="P1"><measure number="1">C4/w|C3/w</measure>'
         '<measure number="2">E4/w voice2|C3/w</measure><measure number="3">triplet|r/w</measure></part></score-partwise>')


@pytest.fixture(autouse=True)
def cli(monkeypatch):
    monkeypatch.setattr(bars, "BIN", [sys.executable, FAKE])


def test_the_cli_is_asked_in_json_and_its_refusals_keep_their_code_and_words():
    bar = bars.ask("measure", musicxml=SCORE, part="P1", n="1")
    assert bar["staves"] == ["C4/w", "C3/w"] and bar["meter"] == "4/4" and "<one-bar>" in bar["musicxml"]
    with pytest.raises(bars.BarError, match="no bar 9 in part P1") as e:
        bars.ask("measure", musicxml=SCORE, part="P1", n="9")
    assert e.value.code == "bad_ref"
    with pytest.raises(bars.BarError, match="staff 1 adds up to 2 beats of 4") as e:
        bars.ask("preview", musicxml=SCORE, part="P1", n="1", staves=["C4", "C3/w"])
    assert e.value.code == "bad_bar"
    with pytest.raises(OSError, match="bar editor"):                    # misuse is ours, not Rich's typing
        bars.ask("erase", musicxml=SCORE)


def test_the_page_offers_correcting_only_where_it_can_be_done(s, monkeypatch):
    assert s.sheet(s.sid)["correctable"] and s.sheet(s.sid)["reading"]["doubtful"] == [["P1", "1"]]
    monkeypatch.setattr(bars, "BIN", ["/nonexistent/barpencil"])
    assert not s.sheet(s.sid)["correctable"]


def test_no_cli_on_this_piano_is_said_plainly(monkeypatch):
    monkeypatch.setattr(bars, "BIN", ["/nonexistent/barpencil"])
    with pytest.raises(OSError, match="isn't installed"):
        bars.ask("measure", musicxml=SCORE, part="P1", n="1")


@pytest.fixture
def s(tmp_path):
    sent = []

    def convert(path, kind, rec, workdir):
        kept = os.path.join(workdir, "score.musicxml")
        if not os.path.exists(kept):                       # as the pipeline: a kept reading isn't read again
            open(kept, "w").write(SCORE)
            json.dump({"job": "omr-1", "pages": 1, "measures": [
                {"part": "P1", "number": 1, "page": 1, "bbox": [10, 20, 300, 80], "confidence": 0.4,
                 "flags": ["the beats don't add up"]},
                {"part": "P1", "number": "2", "page": 1, "bbox": [310, 20, 300, 80], "confidence": 0.97, "flags": []}]},
                open(os.path.join(workdir, "reading.json"), "w"))
        rec["parts"] = [{"id": "P1", "name": "Piano", "staves": 2}]
        rec["piano_parts"] = ["P1"]
        sent.append(open(kept).read())
        return {"musicxml": MARKED, "perform": PERFORM}
    sc = scores.Scores(str(tmp_path), convert)
    sc.sent = sent
    sc.sid = sc.add_upload("piece.pdf", b"%PDF-1.4", {"title": "Piece"})["id"]
    sc.step()
    return sc


def test_a_bar_comes_with_where_it_is_on_the_page_and_why_it_was_doubted(s):
    bar = s.bar(s.sid, "P1", "1")
    assert bar["staves"] == ["C4/w", "C3/w"] and bar["meter"] == "4/4"
    assert bar["print"] == {"page": 1, "bbox": [10, 20, 300, 80], "confidence": 0.4, "doubtful": True,
                            "flags": ["the beats don't add up"]}
    assert s.bar(s.sid, "P1", 2)["print"]["doubtful"] is False              # a number as text or as a number
    assert s.bar(s.sid, "P1", "2")["loses"][0] == {"what": "voice", "staff": 1, "count": 1}
    with pytest.raises(bars.BarError, match="no bar 9"):
        s.bar(s.sid, "P1", "9")
    with pytest.raises(ValueError, match="no such score"):
        s.bar("score-nothing", "P1", "1")


def test_a_retyped_bar_is_written_and_the_score_performed_again(s):
    assert s.bar_preview(s.sid, "P1", "1", ["D4/w", "C3/w"])["staves"] == ["D4/w", "C3/w"]
    assert "C4/w|C3/w" in open(os.path.join(s.dir, s.sid, "score.musicxml")).read()      # a preview writes nothing
    r = s.bar_write(s.sid, "P1", "1", ["D4/w", "C3/w"])
    assert r["bar"]["staves"] == ["D4/w", "C3/w"] and r["score"]["edited"] == [["P1", "1"]]
    assert r["score"]["state"] == "ready" and r["score"]["refresh"]                      # playable meanwhile
    folder = os.path.join(s.dir, s.sid)
    assert '<measure number="1">D4/w|C3/w</measure>' in open(os.path.join(folder, "score.musicxml")).read()
    assert open(os.path.join(folder, "score.asread.musicxml")).read() == SCORE           # what Zeus read is kept
    s.step()
    [rec] = s.list()
    assert "D4/w|C3/w" in s.sent[-1] and not rec["refresh"]                              # Zeus performed the edit
    assert s.bar(s.sid, "P1", "1")["print"]["doubtful"] is False                          # Rich has seen to it
    s.bar_write(s.sid, "P1", "1", ["E4/w", "C3/w"])
    assert [rec["edited"] for rec in s.list()] == [[["P1", "1"]]]                         # once in the list
    assert open(os.path.join(folder, "score.asread.musicxml")).read() == SCORE


def test_what_cannot_be_written_is_refused_and_nothing_changes(s):
    before = open(os.path.join(s.dir, s.sid, "score.musicxml")).read()
    with pytest.raises(bars.BarError, match="adds up to 2 beats"):
        s.bar_write(s.sid, "P1", "1", ["D4", "C3/w"])
    with pytest.raises(ValueError, match="more than one voice"):             # it would delete the second voice
        s.bar_write(s.sid, "P1", "2", ["E4/w", "C3/w"])
    with pytest.raises(bars.BarError) as e:
        s.bar(s.sid, "P1", "3")
    assert e.value.code == "bar_unwritable"
    with pytest.raises(ValueError, match="staves"):
        s.bar_write(s.sid, "P1", "1", "D4/w")
    assert open(os.path.join(s.dir, s.sid, "score.musicxml")).read() == before
    assert not os.path.exists(os.path.join(s.dir, s.sid, "score.asread.musicxml"))


def test_only_a_score_the_piano_performed_itself_has_bars_to_correct(tmp_path):
    from pianod import smf
    smf.save(str(tmp_path / "x.mid"), [smf.Event("on", 0.0, 60, 64), smf.Event("off", 0.5, 60, 0)], "x")
    sc = scores.Scores(str(tmp_path), lambda *a: b"")
    sid = sc.add_ready({"title": "From Saxy", "source": {"kind": "saxy", "ref": "x"}}, (tmp_path / "x.mid").read_bytes(), SCORE.encode())["id"]
    with pytest.raises(ValueError, match="performed itself"):
        sc.bar(sid, "P1", "1")
    with pytest.raises(ValueError, match="performed itself"):
        sc.bar_write(sid, "P1", "1", ["D4/w", "C3/w"])
