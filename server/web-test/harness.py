#!/usr/bin/env python3
"""A real pianod for the browser tests: its web API and the web player on a port, a captured MIDI out
instead of a piano, and one score already performed (four bars, a note in each hand in every bar, each
performed note naming its printed note, as Zeus's perform does).

    harness.py <port> <data dir>      prints "ready" when serving; GET /api/state as usual.
"""
import json
import os
import sys
import threading
import time

HERE = os.path.dirname(os.path.realpath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "pianod"))
port, data = int(sys.argv[1]), sys.argv[2]
os.environ.update(PIANO_DATA=data, PIANO_WEB=os.path.join(HERE, "..", "web"), PIANO_HTTP=str(port))

from pianod import bars, daemon, web  # noqa: E402

bars.BIN = [sys.executable, os.path.join(HERE, "fake_barpencil.py")]
from pianod.midiio import CollectOut  # noqa: E402

BAR = 1500.0
RIGHT, LEFT = [72, 74, 76, 77], [48, 50, 52, 53]
STEP = {72: ("C", 5), 74: ("D", 5), 76: ("E", 5), 77: ("F", 5), 48: ("C", 3), 50: ("D", 3), 52: ("E", 3), 53: ("F", 3)}


def note(nid, pitch, staff):
    step, octave = STEP[pitch]
    return (f'<note id="{nid}"><pitch><step>{step}</step><octave>{octave}</octave></pitch><duration>4</duration>'
            f'<voice>{staff}</voice><type>whole</type><staff>{staff}</staff></note>')


def fixture():
    measures, notes = [], []
    for i in range(4):
        attrs = ('<attributes><divisions>1</divisions><key><fifths>0</fifths></key><time><beats>4</beats>'
                 '<beat-type>4</beat-type></time><staves>2</staves><clef number="1"><sign>G</sign><line>2</line></clef>'
                 '<clef number="2"><sign>F</sign><line>4</line></clef></attributes>') if i == 0 else ""
        r, l = f"zn{2 * i + 1}", f"zn{2 * i + 2}"
        measures.append(f'<measure number="{i + 1}">{attrs}{note(r, RIGHT[i], 1)}<backup><duration>4</duration></backup>'
                        f'{note(l, LEFT[i], 2)}</measure>')
        for nid, pitch, staff in ((r, RIGHT[i], 1), (l, LEFT[i], 2)):
            notes.append({"startMs": i * BAR, "endMs": i * BAR + BAR - 100, "pitch": pitch, "velocity": 60,
                          "part": "P1", "measure": i + 1, "noteId": nid, "staff": staff, "scoreNoteId": nid})
    xml = ('<?xml version="1.0"?><score-partwise version="4.0"><part-list><score-part id="P1"><part-name>Piano'
           '</part-name></score-part></part-list><part id="P1">' + "".join(measures) + "</part></score-partwise>")
    perform = {"notes": notes, "pedals": [], "barsMs": [i * BAR for i in range(5)],
               "measureMap": [{"index": i, "measure": i + 1} for i in range(4)], "tempoBpm": 160.0,
               "writtenTempoBpm": 160.0, "durationMs": 4 * BAR, "style": "musical", "warnings": []}
    return xml, perform


os.makedirs(os.path.join(data, "midi-files"), exist_ok=True)
with open(os.path.join(data, "library.json"), "w") as f:
    json.dump({"composers": []}, f)
daemon.DATA = data
d = daemon.Pianod(out=CollectOut(), midi_in=None)
xml, perform = fixture()


def png(w, h):
    """A grey page with a darker band where bar 2 is: enough for the crop to be an image."""
    import struct
    import zlib
    rows = b"".join(b"\0" + bytes(90 if 20 <= y < 100 and 310 <= x < 610 else 235 for x in range(w)) for y in range(h))

    def chunk(kind, body):
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 0, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b""))


def convert(path, kind, rec, workdir):
    """As the pipeline: a kept reading isn't read again (so a corrected bar stays corrected), and the
    reading came from a page: where each bar is on it, and one bar the reader doubted."""
    kept = os.path.join(workdir, "score.musicxml")
    if not os.path.exists(kept):
        with open(kept, "w") as f:
            f.write(xml)
        os.makedirs(os.path.join(workdir, "pages"), exist_ok=True)
        with open(os.path.join(workdir, "pages", "1.png"), "wb") as f:
            f.write(png(1240, 400))
        with open(os.path.join(workdir, "reading.json"), "w") as f:
            json.dump({"job": "omr-1", "pages": 1, "kept": [1], "measures": [
                {"part": "P1", "number": i + 1, "page": 1, "bbox": [10 + 300 * i, 20, 300, 80],
                 "confidence": 0.3 if i == 1 else 0.95, "flags": ["no voice reaches the bar line"] if i == 1 else []}
                for i in range(4)]}, f)
    with open(kept) as f:
        now = f.read()
    rec["parts"] = [{"id": "P1", "name": "Piano", "staves": 2}]
    rec["piano_parts"] = ["P1"]
    return {"musicxml": now, "perform": perform}


d.scores.convert = convert
if not d.scores.list():
    d.scores.add_upload("four-bars.musicxml", xml.encode(), {"title": "Four Bars", "composer": "Bach, J.S."})
    d.scores.step()
# The bookshelf as the sources would fill it (no network in a test), and a fetch that hands back the
# fixture score whatever is asked for.
from pianod import shelf  # noqa: E402

d.shelf.plugins = {}
d.shelf.items = [shelf.place(i) for i in (
    {"source": "openscore", "ref": "lc1", "title": "Ständchen", "composer": "Franz Schubert", "detail": "Schwanengesang, D.957",
     "group": "Lieder and songs", "formats": {"musicxml": "https://example.invalid/lc1.musicxml"}, "auto": True, "page": "https://example.invalid/lc1"},
    {"source": "openscore", "ref": "lc2", "title": "Der Lindenbaum", "composer": "Franz Schubert", "detail": "Winterreise, D.911",
     "group": "Lieder and songs", "formats": {"musicxml": "https://example.invalid/lc2.musicxml"}, "auto": True, "page": "https://example.invalid/lc2"},
    {"source": "asap", "ref": "Schubert/Impromptu/3", "title": "Impromptu Op. 90 No. 3", "composer": "Schubert",
     "formats": {"musicxml": "https://example.invalid/i3.musicxml"}, "auto": True, "page": "https://example.invalid/i3"},
    {"source": "asap", "ref": "Bach/Fugue/bwv_846", "title": "Fugue, BWV 846", "composer": "Bach", "group": "Fugue",
     "formats": {"musicxml": "https://example.invalid/f.musicxml"}, "auto": True, "page": "https://example.invalid/f"},
)]
d.scores.fetch = lambda url: xml.encode()
d.scores.accepts = ("musicxml", "mxl", "xml", "pdf")


def learn():
    while True:
        d.scores.step()
        time.sleep(0.2)


threading.Thread(target=learn, daemon=True).start()

if web.serve(d, data, port) is None:
    sys.exit("port in use")


def push():
    while True:
        time.sleep(1.0)
        d._push()


threading.Thread(target=push, daemon=True).start()
print("ready", flush=True)
while True:
    time.sleep(3600)
