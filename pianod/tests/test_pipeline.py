import io
import json
import zipfile

import pytest

from pianod import pipeline
from pianod.scores import PipelineError

PIANO = """<?xml version="1.0"?>
<score-partwise version="4.0">
  <part-list>{partlist}</part-list>
  {parts}
</score-partwise>"""


def musicxml(*parts):
    """parts: (id, name, staves) -> a MusicXML with those parts, one bar each."""
    plist = "".join(f'<score-part id="{i}"><part-name>{n}</part-name></score-part>' for i, n, _ in parts)
    body = "".join(
        f'<part id="{i}"><measure number="1"><attributes><divisions>1</divisions>'
        + (f"<staves>{s}</staves>" if s > 1 else "")
        + "</attributes><note><pitch><step>C</step><octave>4</octave></pitch><duration>4</duration>"
        + "<staff>1</staff></note></measure></part>" for i, _, s in parts)
    return PIANO.format(partlist=plist, parts=body)


PERFORMANCE = {
    "notes": [{"startMs": 0.0, "endMs": 500.0, "pitch": 60, "velocity": 70, "part": "P1", "measure": 1,
               "noteId": "a", "staff": 1},
              {"startMs": 0.0, "endMs": 1000.0, "pitch": 36, "velocity": 50, "part": "P1", "measure": 1,
               "noteId": "b", "staff": 2}],
    "pedals": [{"atMs": 10.0, "cc": 64, "value": 127}, {"atMs": 900.0, "cc": 64, "value": 0}],
    "barsMs": [0, 2000.0], "measureMap": [{"index": 0, "measure": 1}],
    "tempoBpm": 120.0, "writtenTempoBpm": 120.0, "durationMs": 2000.0, "style": "musical",
    "warnings": [], "model": "perform-musical-rules-1", "revision": "0123456789ab",
}


class FakeZeus:
    """Zeus's omr and perform as its handlers answer (jobs.go, orpheus/server.py), scripted per test."""

    def __init__(self, xml=None, perform=None, omr_states=("running", "done"), perform_states=("done",),
                 quality=None, gone=()):
        self.xml = xml or musicxml(("P1", "Piano", 2))
        self.perform = perform or PERFORMANCE
        self.states = {"omr": list(omr_states), "perform": list(perform_states)}
        self.quality = quality or {"measures": 40, "low": 1}
        self.gone = set(gone)
        self.calls = []
        self.down = 0                # calls that fail as an outage before Zeus is back
        self.pages_gone = False
        self.marked = None           # the id-bearing score artefact, when Zeus has one

    def __call__(self, method, path, data=None, ctype="application/json", priority="deferred", raw=False):
        self.calls.append((method, path, data, ctype, priority))
        if self.down:
            self.down -= 1
            raise pipeline.Outage("can't reach Zeus: refused")
        cap = path.split("/")[3]
        if path.endswith(".png"):
            if self.pages_gone:
                raise pipeline.JobGone(path)
            return 200, b"\x89PNG page " + path.rsplit("-", 1)[-1].encode()
        if path.endswith("/score.musicxml"):
            if self.marked is None:
                raise pipeline.JobGone(path)
            return 200, self.marked.encode()
        if method == "POST":
            return 202, {"job": f"{cap}-{sum(1 for c in self.calls if c[0] == 'POST' and c[1] == path)}"}
        job = path.rsplit("/", 1)[-1]
        if job in self.gone:
            raise pipeline.JobGone(job)
        states = self.states[cap]
        state = states.pop(0) if len(states) > 1 else states[0]
        out = {"job": job, "state": state}
        if state == "failed":
            out["error"] = "no staves found on any page"
        if state == "done":
            out["result"] = self.perform if cap == "perform" else {
                "musicxml": self.xml, "parts": [], "quality": self.quality, "pages": 2, "pageDpi": 300,
                "pageImages": [f"/ai/v1/omr/jobs/{job}/page-1.png", f"/ai/v1/omr/jobs/{job}/page-2.png"],
                "measures": [{"part": "P1", "number": 1, "page": 1, "bbox": [10, 20, 300, 80], "confidence": 0.4,
                              "flags": ["no voice reaches the bar line"], "implicit": False, "printedNumber": "1"}],
                "realised": [], "warnings": ["read twice"]}
        return 200, out

    def posts(self, cap):
        return [c for c in self.calls if c[0] == "POST" and c[1] == f"/ai/v1/{cap}"]


@pytest.fixture
def zeus(monkeypatch):
    monkeypatch.setattr(pipeline, "ZEUS_URL", "http://zeus")
    monkeypatch.setattr(pipeline, "ZEUS_TOKEN", "t")
    z = FakeZeus()
    monkeypatch.setattr(pipeline, "_request", z)
    return z


def convert(tmp_path, name, data, rec=None):
    rec = {"title": "Gymnopédie No. 1", "composer": "Erik Satie", **(rec or {})}
    p = tmp_path / name
    p.write_bytes(data)
    work = tmp_path / "work"
    work.mkdir(exist_ok=True)
    return pipeline.convert(str(p), name.rsplit(".", 1)[-1], rec, str(work), sleep=lambda s: None), rec, work


def test_a_pdf_is_read_by_zeus_then_performed(zeus, tmp_path):
    out, rec, work = convert(tmp_path, "input.pdf", b"%PDF-1.4 scan")
    omr, perform = zeus.posts("omr")[0], zeus.posts("perform")[0]
    assert b"%PDF-1.4 scan" in omr[2] and b'name="hint"' in omr[2] and b"pianoform" in omr[2]
    assert omr[3].startswith("multipart/form-data") and omr[4] == "deferred"
    body = json.loads(perform[2])
    assert body == {"musicxml": zeus.xml, "parts": ["P1"], "style": "musical", "seed": 7}      # nothing Zeus would refuse
    assert out["perform"]["style"] == "musical" and out["musicxml"] == zeus.xml
    assert (work / "score.musicxml").read_text() == zeus.xml                        # kept: a retry doesn't read it again
    assert rec["parts"] == [{"id": "P1", "name": "Piano", "staves": 2}] and rec["piano_parts"] == ["P1"]


def test_musicxml_skips_the_reading(zeus, tmp_path):
    convert(tmp_path, "input.musicxml", zeus.xml.encode())
    assert not zeus.posts("omr") and len(zeus.posts("perform")) == 1


def test_a_compressed_score_is_unpacked(zeus, tmp_path):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        z.writestr("META-INF/container.xml",
                   '<container><rootfiles><rootfile full-path="lied/score.xml"/></rootfiles></container>')
        z.writestr("lied/score.xml", zeus.xml)
    out, _, _ = convert(tmp_path, "input.mxl", buf.getvalue())
    assert out["musicxml"] == zeus.xml and not zeus.posts("omr")


def test_a_song_plays_its_accompaniment_and_four_hands_both_parts(zeus, tmp_path):
    zeus.xml = musicxml(("P1", "Voice", 1), ("P2", "Piano", 2))
    _, rec, _ = convert(tmp_path, "input.xml", zeus.xml.encode())
    assert json.loads(zeus.posts("perform")[0][2])["parts"] == ["P2"]
    assert pipeline.choose_parts(pipeline.parts_of(musicxml(("P1", "Primo", 2), ("P2", "Secondo", 2)))) == ["P1", "P2"]
    assert pipeline.choose_parts(pipeline.parts_of(musicxml(("P1", "Flute", 1)))) == ["P1"]     # the only line there is


def test_no_clear_piano_part_asks_rich_and_his_choice_is_used(zeus, tmp_path):
    zeus.xml = musicxml(("P1", "Violin I", 1), ("P2", "Violin II", 1), ("P3", "Cello", 1))
    with pytest.raises(PipelineError, match="which part"):
        convert(tmp_path, "input.xml", zeus.xml.encode())
    _, rec, _ = convert(tmp_path, "input.xml", zeus.xml.encode(), {"piano_parts": ["P1", "P3"]})
    assert json.loads(zeus.posts("perform")[-1][2])["parts"] == ["P1", "P3"]


def test_a_retry_picks_up_where_it_stopped(zeus, tmp_path):
    _, rec, work = convert(tmp_path, "input.pdf", b"%PDF")
    assert "omr_job" not in rec and "perform_job" not in rec       # finished jobs aren't polled again
    zeus.calls.clear()
    convert(tmp_path, "input.pdf", b"%PDF", {"perform_job": "perform-9"})
    assert not zeus.posts("omr") and not zeus.posts("perform")     # the reading is on disk, the job still running
    assert ("GET", "/ai/v1/perform/jobs/perform-9") == zeus.calls[0][:2]


def test_a_job_zeus_forgot_is_sent_again(zeus, tmp_path):
    zeus.gone = {"perform-9"}
    _, rec, _ = convert(tmp_path, "input.xml", zeus.xml.encode(), {"perform_job": "perform-9"})
    assert len(zeus.posts("perform")) == 1


def test_speed_and_style_are_sent_only_when_asked(zeus, tmp_path):
    convert(tmp_path, "input.xml", zeus.xml.encode(), {"style": "literal", "tempo_scale": 0.75})
    assert json.loads(zeus.posts("perform")[0][2]) == {"musicxml": zeus.xml, "parts": ["P1"], "style": "literal",
                                                        "seed": 7, "tempoScale": 0.75}


def test_failure_doubt_and_fallback_are_reported(zeus, tmp_path):
    zeus.states["omr"] = ["failed"]
    with pytest.raises(PipelineError, match="no staves"):
        convert(tmp_path, "input.pdf", b"%PDF")
    z = FakeZeus(quality={"measures": 40, "low": 9}, perform={**PERFORMANCE, "style": "literal",
                                                               "warnings": ["musical unavailable"]})
    pipeline._request = z
    _, rec, _ = convert(tmp_path, "b.pdf", b"%PDF")
    assert "doubtful" in rec["warning"] and rec["warnings"] == ["musical unavailable"]
    assert rec["performed_as"] == "literal" and rec["revision"] == "0123456789ab"


def test_not_connected_or_unreadable_kind(monkeypatch, zeus, tmp_path):
    with pytest.raises(PipelineError, match="reads PDF and MusicXML"):
        convert(tmp_path, "input.ly", b"\\version")
    monkeypatch.setattr(pipeline, "ZEUS_TOKEN", "")
    with pytest.raises(PipelineError, match="ZEUS_TOKEN"):
        convert(tmp_path, "input.pdf", b"%PDF")


def test_bad_musicxml_fails_before_zeus_is_asked(zeus, tmp_path):
    with pytest.raises(PipelineError, match="isn't a score"):
        convert(tmp_path, "input.xml", b"<html>not music</html>")
    assert not zeus.calls


def test_midi_events_from_a_performance():
    ev = pipeline.events(PERFORMANCE)
    assert [(e.kind, round(e.time, 3), e.a, e.b) for e in ev] == [
        ("on", 0.0, 60, 70), ("on", 0.0, 36, 50), ("cc", 0.01, 64, 127), ("off", 0.5, 60, 0),
        ("cc", 0.9, 64, 0), ("off", 1.0, 36, 0)]
    right = pipeline.events(PERFORMANCE, hands={1})
    assert [e.a for e in right if e.kind == "on"] == [60] and sum(e.kind == "cc" for e in right) == 2
    assert pipeline.hands_of(PERFORMANCE) == [1, 2]
    assert pipeline.hands_of({"notes": [{"startMs": 0, "endMs": 1, "pitch": 60, "velocity": 1}]}) == []


def test_an_outage_is_waited_out_but_a_refusal_is_not(zeus, tmp_path):
    zeus.down = 3
    out, _, _ = convert(tmp_path, "input.xml", zeus.xml.encode())
    assert out["perform"]["notes"] and len(zeus.posts("perform")) == 4      # three refused, then the real one
    t = iter(range(0, 100000, 60))
    zeus.down = 10 ** 6
    p = tmp_path / "input.xml"
    with pytest.raises(pipeline.Outage):
        pipeline.convert(str(p), "xml", {}, str(tmp_path / "work"), sleep=lambda s: None, clock=lambda: next(t))


def test_the_file_is_what_its_bytes_say(zeus, tmp_path):
    convert(tmp_path, "input.xml", b"%PDF-1.7 a scan saved under the wrong name")
    assert len(zeus.posts("omr")) == 1
    assert pipeline.sniff(b"\xef\xbb\xbf<?xml version='1.0'?>") == "xml" and pipeline.sniff(b"PK\x03\x04..") == "mxl"
    assert pipeline.sniff(b"MThd") is None


def test_a_clock_that_cannot_be_trusted_is_not_played(zeus, tmp_path):
    for bad, why in (({"barsMs": [0, 2000.0, 2000.0]}, "keep time"), ({"barsMs": [0]}, "keep time"),
                     ({"measureMap": [{"index": 1, "measure": 2}]}, "no time for"), ({"notes": []}, "no notes")):
        with pytest.raises(PipelineError, match=why):
            pipeline.checked({**PERFORMANCE, **bad})
    assert pipeline.checked({**PERFORMANCE, "durationMs": 9000.0})["durationMs"] == 2000.0   # far past the last note: no
    assert pipeline.checked({**PERFORMANCE, "durationMs": 2600.0})["durationMs"] == 2600.0   # a chord ringing: yes


def test_the_score_with_note_ids_is_the_one_kept_for_the_page(zeus, tmp_path):
    zeus.marked = zeus.xml.replace("<note>", '<note id="zn1">')
    zeus.perform = {**PERFORMANCE, "artefacts": {"score": "score.musicxml"},
                    "notes": [{**n, "scoreNoteId": "zn1"} for n in PERFORMANCE["notes"]]}
    out, _, _ = convert(tmp_path, "input.xml", zeus.xml.encode())
    assert 'id="zn1"' in out["musicxml"] and out["perform"]["notes"][0]["scoreNoteId"] == "zn1"
    zeus.marked = None                              # the artefact already swept: the ids would point nowhere
    out, _, _ = convert(tmp_path, "b.xml", zeus.xml.encode())
    assert 'id="zn1"' not in out["musicxml"] and "scoreNoteId" not in out["perform"]["notes"][0]


def test_the_reading_keeps_its_pages_and_where_each_bar_is(zeus, tmp_path):
    """For the bar editor: the page images (they don't outlive the job at Zeus), each bar's box and
    how sure the reading was, and the job, which Zeus can be asked about for 14 days."""
    _, rec, work = convert(tmp_path, "input.pdf", b"%PDF-1.4 scan")
    reading = json.loads((work / "reading.json").read_text())
    assert reading["job"] == "omr-1" and reading["pages"] == 2 and reading["pageDpi"] == 300
    assert reading["measures"] == [{"part": "P1", "number": 1, "page": 1, "bbox": [10, 20, 300, 80], "confidence": 0.4,
                                    "flags": ["no voice reaches the bar line"]}]
    assert (work / "pages" / "1.png").read_bytes() == b"\x89PNG page 1.png"
    assert (work / "pages" / "2.png").read_bytes() == b"\x89PNG page 2.png"
    assert reading["kept"] == [1, 2] and rec["reading"]["pages"] == 2


def test_pages_zeus_no_longer_has_dont_stop_the_score(zeus, tmp_path):
    zeus.pages_gone = True
    out, rec, work = convert(tmp_path, "input.pdf", b"%PDF-1.4 scan")
    assert out["perform"]["notes"] and json.loads((work / "reading.json").read_text())["kept"] == []
    assert not (work / "pages" / "1.png").exists()


def test_a_notation_file_has_no_reading(zeus, tmp_path):
    _, _, work = convert(tmp_path, "input.musicxml", zeus.xml.encode())
    assert not (work / "reading.json").exists()
