import os
import json

import mido
import pytest

from pianod import scores, sources
from pianod.library import Library


def midi_bytes(notes=((60, 0.5), (64, 0.5))) -> bytes:
    f = mido.MidiFile()
    t = mido.MidiTrack()
    f.tracks.append(t)
    for n, dur in notes:
        t.append(mido.Message("note_on", note=n, velocity=60, time=0))
        t.append(mido.Message("note_off", note=n, velocity=0, time=int(dur * 960)))
    import io
    b = io.BytesIO()
    f.save(file=b)
    return b.getvalue()


@pytest.fixture
def root(tmp_path):
    (tmp_path / "library.json").write_text(json.dumps({"composers": [
        {"name": "Chopin, Frederic", "works": [
            {"id": "file-id-000001", "title": "Nocturne Op.9 No.2", "url": "/midi-files/file-id-000001.mid"}]}]}))
    return str(tmp_path)


def test_a_fetched_score_converts_and_joins_its_composer(root):
    seen = {}

    def convert(path, kind, rec, workdir):
        seen["kind"] = kind
        assert open(path, "rb").read() == b"MThd mechanical"
        return midi_bytes()

    lib = None
    s = scores.Scores(root, convert, on_ready=lambda: lib.load(),
                      fetch=lambda url: b"MThd mechanical", accepts=("xml", "mid", "pdf"))
    lib = Library(root, scores=s.ready)
    item = {"source": "mutopia", "ref": "1590", "title": "Nocturne Op. 9 No. 3", "composer": "F. F. Chopin",
            "formats": {"pdf": "https://x/a.pdf", "mid": "https://x/a.mid"}, "page": "https://x"}
    rec = s.add_item(item)
    assert rec["state"] == "queued" and rec["input"] == "mid"        # mid before pdf: what it takes best
    assert s.step() and not s.step()
    assert seen["kind"] == "mid"
    [r] = s.list()
    assert r["state"] == "ready" and r["duration"] == 1.0
    w = lib.work(r["id"])
    assert w["score"] and w["source"] == "mutopia"
    assert w["composer"] == lib.work("file-id-000001")["composer"]   # filed under the same Chopin
    assert lib.path(w).endswith(f"scores/{r['id']}.mid")
    assert r["id"] not in {m["id"] for m in lib.missing()}            # ours, never fetched from murdoch


def test_a_failed_conversion_is_kept_with_its_reason_and_can_retry(root):
    calls = []

    def convert(path, kind, rec, workdir):
        calls.append(1)
        if len(calls) == 1:
            raise scores.PipelineError("the reading was doubtful")
        return midi_bytes()

    s = scores.Scores(root, convert)
    rec = s.add_upload("Gymnopedie_1.pdf", b"%PDF-1.4 ...", {"composer": "Erik Satie"})
    assert rec["title"] == "Gymnopedie 1"
    s.step()
    [r] = s.list()
    assert r["state"] == "failed" and "doubtful" in r["error"]
    s.retry(r["id"])
    s.step()
    assert s.list()[0]["state"] == "ready"


def test_not_a_midi_from_the_pipeline_fails_the_score(root):
    s = scores.Scores(root, lambda *a: b"<html>oops")
    s.add_upload("x.pdf", b"%PDF", {})
    s.step()
    assert "didn't return a MIDI" in s.list()[0]["error"]


def test_a_handoff_is_ready_at_once_and_a_reperform_replaces_it(root):
    s = scores.Scores(root, convert=None)
    meta = {"title": "Ständchen", "composer": "Franz Schubert",
            "source": {"kind": "saxy", "ref": "saxy-42", "url": "https://saxy/42"}}
    a = s.add_ready(meta, midi_bytes())
    b = s.add_ready(meta, midi_bytes(((60, 1.0), (62, 1.0))))
    assert a["id"] == b["id"] and len(s.list()) == 1
    assert s.list()[0]["duration"] == 2.0
    with pytest.raises(ValueError):
        s.add_ready(meta, b"not midi")


def test_restart_requeues_what_was_converting(root, tmp_path):
    s = scores.Scores(root, convert=None)
    rec = s.add_upload("a.mid", b"MThd", {})
    s.items[rec["id"]]["state"] = "converting"
    s._save()
    assert scores.Scores(root, convert=None).list()[0]["state"] == "queued"


def test_only_what_the_pipeline_takes_is_fetched(root):
    s = scores.Scores(root, convert=None, accepts=("xml",), fetch=lambda u: b"x")
    with pytest.raises(ValueError, match="download it"):
        s.add_item({"title": "t", "formats": {"pdf": "https://x/a.pdf"}})
    with pytest.raises(ValueError):
        s.add_upload("evil.exe", b"MZ", {})


MUTOPIA_PAGE = """<table class="table-bordered result-table"> <tr><td>Nocturne</td> <td>by F. F. Chopin (1810–1849)</td>
<td>Op. 9, No. 2</td> <td>&nbsp;</td> </tr><tr> <td>for Piano</td> <td>1833</td> <td>Romantic</td> <td></td> </tr><tr>
<td>G. Schirmer, New York, 1881</td> <td><a href="../legal.html#ccasa">Creative Commons Attribution-ShareAlike 3.0</a></td>
<td><a href="piece-info.cgi?id=1590">More Information</a></td> <td>2014/12/18</td> </tr><tr>
<td>Download: <a href="https://www.mutopiaproject.org/ftp/C/n2/n2.ly">.ly file</a></td>
<td><a href="https://www.mutopiaproject.org/ftp/C/n2/n2.mid">.mid file</a></td>
<td><a href="https://www.mutopiaproject.org/ftp/C/n2/n2-a4.pdf">A4 .pdf</a></td></tr></table>"""


def test_mutopia_results_parse():
    [r] = sources.parse_mutopia(MUTOPIA_PAGE)
    assert r["composer"] == "F. F. Chopin" and r["composer_dates"] == "1810–1849"
    assert r["title"] == "Nocturne, Op. 9, No. 2" and r["auto"]
    assert r["detail"] == "1833 · G. Schirmer, New York, 1881"
    assert set(r["formats"]) == {"ly", "mid", "pdf"} and r["formats"]["pdf"].endswith("-a4.pdf")
    assert r["page"].endswith("id=1590")


def test_imslp_results_link_out_and_a_dead_source_doesnt_empty_the_list():
    data = {"query": {"search": [{"title": "Gymnopédies (Satie, Erik)"}, {"title": "Category:Satie"}]}}

    def get(url):
        if "imslp" in url:
            return json.dumps(data).encode()
        raise OSError("mutopia is down")

    [r] = sources.search("satie", get=get)
    assert r["source"] == "imslp" and r["composer"] == "Erik Satie" and not r["auto"]
    assert r["page"] == "https://imslp.org/wiki/Gymnop%C3%A9dies_%28Satie%2C_Erik%29"


def test_openscore_songs_are_found_by_composer_or_title_without_accents():
    tree = {"tree": [
        {"path": "scores/Schubert,_Franz/Schwanengesang,_D.957/04_Ständchen/lc5148063.mxl"},
        {"path": "scores/Schubert,_Franz/Schwanengesang,_D.957/04_Ständchen/lc5148063.mscx"},
        {"path": "scores/Hensel,_Fanny/_/Schwanenlied/lc123.mxl"},
        {"path": "README.md"}]}
    sources._tree.update(at=0.0, songs=[])
    get = lambda url: json.dumps(tree).encode()
    [r] = sources.openscore("schubert standchen", get=get, now=lambda: 1e9)
    assert r["composer"] == "Franz Schubert" and r["title"] == "04 Ständchen"
    assert r["detail"] == "Schwanengesang, D.957" and r["auto"] and "_text" not in r
    assert r["formats"]["mxl"].endswith("04_Ständchen/lc5148063.mxl")
    [h] = sources.openscore("schwanenlied", get=lambda u: 1 / 0, now=lambda: 1e9 + 60)   # the list is kept
    assert h["detail"] == "" and h["composer"] == "Fanny Hensel"


def test_urls_with_umlauts_are_encoded_once():
    u = "https://raw.githubusercontent.com/OpenScore/Lieder/main/scores/Schubert,_Franz/_/Ständchen,_D.889/lc5133353.mxl"
    assert sources.safe_url(u).endswith("/St%C3%A4ndchen,_D.889/lc5133353.mxl")
    assert sources.safe_url(sources.safe_url(u)) == sources.safe_url(u)


def test_a_minute_of_silence_after_the_music_is_trimmed():
    import io
    import mido
    f = mido.MidiFile(file=io.BytesIO(midi_bytes()))
    f.tracks[0].append(mido.MetaMessage("end_of_track", time=54000))
    b = io.BytesIO()
    f.save(file=b)
    out = mido.MidiFile(file=io.BytesIO(scores.trim_tail(b.getvalue())))
    assert out.tracks[0][-1].time == 480 and out.length < 2.0
    assert scores.trim_tail(b"not midi") == b"not midi"


def test_ids_fold_accents():
    assert scores._slug("Ständchen, D.889") == "standchen-d-889"


def test_a_reperformed_score_is_fetched_again_and_stays_playable_meanwhile(root):
    versions = [midi_bytes(), midi_bytes(((60, 2.0),))]

    def convert(path, kind, rec, workdir):
        return versions.pop(0)

    s = scores.Scores(root, convert)
    sid = s.add_upload("a.pdf", b"%PDF", {})["id"]
    s.step()
    assert s.list()[0]["duration"] == 1.0
    with pytest.raises(ValueError):
        s.refresh("score-nothing")
    assert s.refresh(sid)["state"] == "ready"
    rec = s._next()
    assert rec["id"] == sid and s.list()[0]["state"] == "ready"      # still playable while it fetches
    s.items[sid]["refresh"] = True
    s.step()
    assert s.list()[0]["duration"] == 2.0 and not s.step()


def test_a_failed_fetch_again_keeps_the_performance_it_had(root):
    calls = []

    def convert(path, kind, rec, workdir):
        calls.append(1)
        if len(calls) > 1:
            raise scores.PipelineError("The piano's part could not be timed.")
        return midi_bytes()

    s = scores.Scores(root, convert)
    sid = s.add_upload("a.pdf", b"%PDF", {})["id"]
    s.step()
    s.refresh(sid)
    s.step()
    [r] = s.list()
    assert r["state"] == "ready" and "could not be timed" in r["warning"]
    assert s.ready() and s.ready()[0]["id"] == sid


def test_reimport_makes_a_fresh_score_from_the_stored_file(root):
    seen = []

    def convert(path, kind, rec, workdir):
        seen.append((open(path, "rb").read(), rec.get("revision")))
        rec["revision"] = f"s{len(seen)}"
        return midi_bytes()

    s = scores.Scores(root, convert, fetch=lambda u: b"%PDF mutopia", accepts=("pdf",))
    old = s.add_item({"source": "mutopia", "ref": "1590", "title": "Nocturne, Op. 9, No. 2",
                      "composer": "F. F. Chopin", "formats": {"pdf": "https://x/a.pdf"}})
    s.step()
    new = s.reimport(old["id"])
    assert new["id"] != old["id"] and new["source"] == "mutopia" and new["ref"] == "1590"
    s.step()
    assert seen == [(b"%PDF mutopia", None), (b"%PDF mutopia", None)]   # a new pipeline score, same file
    assert {r["id"]: r["revision"] for r in s.list()} == {old["id"]: "s1", new["id"]: "s2"}


def test_remove_takes_the_downloaded_file_too(root, tmp_path):
    s = scores.Scores(root, lambda *a: midi_bytes())
    sid = s.add_upload("a.pdf", b"%PDF", {})["id"]
    s.step()
    s.remove(sid)
    assert not (tmp_path / "scores" / sid).exists() and not (tmp_path / "scores" / f"{sid}.mid").exists()


PERFORM = {"notes": [{"startMs": 0.0, "endMs": 500.0, "pitch": 72, "velocity": 70, "measure": 1, "staff": 1,
                      "scoreNoteId": "zn1"},
                     {"startMs": 1000.0, "endMs": 1900.0, "pitch": 48, "velocity": 50, "measure": 2, "staff": 2,
                      "scoreNoteId": "zn2", "scoreTiedIds": ["zn3"]}],
           "pedals": [{"atMs": 0.0, "cc": 64, "value": 127}], "barsMs": [0, 1000.0, 2000.0],
           "measureMap": [{"index": 0, "measure": 1}, {"index": 1, "measure": 2}],
           "tempoBpm": 60.0, "writtenTempoBpm": 80.0, "durationMs": 2000.0, "style": "musical"}


MARKED = '<score-partwise><note id="zn1"/></score-partwise>'


def zeus_like(asked):
    def convert(path, kind, rec, workdir):
        asked.append({k: rec.get(k) for k in ("style", "tempo_scale", "piano_parts")})
        open(os.path.join(workdir, "score.musicxml"), "w").write("<score-partwise/>")
        rec["parts"] = [{"id": "P1", "name": "Voice", "staves": 1}, {"id": "P2", "name": "Piano", "staves": 2}]
        rec.setdefault("piano_parts", ["P2"])
        return {"musicxml": MARKED, "perform": PERFORM}      # Zeus's copy: an id on every note
    return convert


def test_a_performed_score_keeps_its_print_and_its_clock(root):
    s = scores.Scores(root, zeus_like([]))
    sid = s.add_upload("lied.musicxml", b"<score-partwise/>", {"title": "Ständchen", "composer": "Schubert"})["id"]
    s.step()
    [r] = s.list()
    assert r["state"] == "ready" and r["sheet"] and r["hands"] == [1, 2] and r["tempo"] == 60.0
    assert r["duration"] == 1.9                                    # the MIDI pianod wrote from the notes
    sheet = s.sheet(sid)
    assert sheet["musicxml"] == MARKED and sheet["piano_parts"] == ["P2"]   # the one the notes' ids point into
    assert open(os.path.join(root, "scores", sid, "score.musicxml")).read() == "<score-partwise/>"   # the reading, as read
    p = sheet["performance"]
    assert p["barsMs"] == [0, 1000, 2000] and p["measures"] == [1, 2] and p["hands"] == [1, 2]
    assert p["notes"] == [[0, 500, 72, 1, 0, "zn1"], [1000, 1900, 48, 2, 1, "zn2", ["zn3"]]]
    assert [e.a for e in s.events(sid, hands=[2]) if e.kind == "on"] == [48]
    assert len([e for e in s.events(sid) if e.kind == "on"]) == 2
    with pytest.raises(ValueError, match="no such score"):
        s.sheet("score-nothing")


def test_a_handoff_has_no_print_to_show(root):
    s = scores.Scores(root, convert=None)
    sid = s.add_ready({"title": "Blue Bossa", "source": {"kind": "saxy", "ref": "saxy:1"}}, midi_bytes())["id"]
    assert s.events(sid) is None
    with pytest.raises(ValueError, match="no printed score"):
        s.sheet(sid)
    with pytest.raises(ValueError, match="performed itself"):
        s.refresh(sid)


def test_performing_again_with_a_style_speed_or_parts(root):
    asked = []
    s = scores.Scores(root, zeus_like(asked))
    sid = s.add_upload("lied.musicxml", b"<score-partwise/>", {})["id"]
    s.step()
    for bad in ({"style": "jazzy"}, {"tempo_scale": 9}, {"piano_parts": ["P9"]}, {"piano_parts": []}):
        with pytest.raises(ValueError):
            s.refresh(sid, **bad)
    r = s.refresh(sid, style="literal", tempo_scale=0.75, piano_parts=["P1", "P2"])
    assert r["state"] == "ready"                                   # still playable meanwhile
    s.step()
    assert asked[-1] == {"style": "literal", "tempo_scale": 0.75, "piano_parts": ["P1", "P2"]}
    assert s.sheet(sid)["style"] == "literal" and s.sheet(sid)["tempo_scale"] == 0.75


def test_a_score_waiting_for_a_choice_of_part_keeps_the_parts_found(root):
    def convert(path, kind, rec, workdir):
        rec["parts"] = [{"id": "P1", "name": "Violin", "staves": 1}, {"id": "P2", "name": "Cello", "staves": 1}]
        if not rec.get("piano_parts"):
            raise scores.PipelineError("which part should the piano play? This score has Violin, Cello")
        return {"musicxml": "<score-partwise/>", "perform": PERFORM}

    s = scores.Scores(root, convert)
    sid = s.add_upload("duo.musicxml", b"<score-partwise/>", {})["id"]
    s.step()
    [r] = s.list()
    assert r["state"] == "failed" and [p["name"] for p in r["parts"]] == ["Violin", "Cello"]
    s.refresh(sid, piano_parts=["P2"])
    s.step()
    assert s.list()[0]["state"] == "ready"
