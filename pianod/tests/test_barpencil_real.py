"""pianod against Saxy's real `barpencil` (image/build-barpencil.sh builds it from the pinned saxy
commit). The grammar is tested in Saxy; this holds the contract pianod relies on (bars.py) to the
real program, so a change there is seen here. Skipped where the binary hasn't been built."""
import os

import pytest

from pianod import bars

REAL = os.environ.get("BARPENCIL_REAL") or os.path.join(os.path.dirname(__file__), "..", "..", "image", "cache",
                                                         "barpencil-native")
pytestmark = pytest.mark.skipif(not os.path.isfile(REAL), reason="barpencil not built (image/build-barpencil.sh)")


def note(step, octave, staff, dur=4, kind="whole"):
    return (f"<note><pitch><step>{step}</step><octave>{octave}</octave></pitch><duration>{dur}</duration>"
            f"<voice>{staff}</voice><type>{kind}</type><staff>{staff}</staff></note>")


ATTRS = ('<attributes><divisions>1</divisions><key><fifths>0</fifths></key><time><beats>4</beats><beat-type>4'
         '</beat-type></time><staves>2</staves><clef number="1"><sign>G</sign><line>2</line></clef>'
         '<clef number="2"><sign>F</sign><line>4</line></clef></attributes>')
BARS = [("0", "C", "C"), ("1", "D", "D"), ("X2", "E", "E")]
SCORE = ('<?xml version="1.0"?>\n<score-partwise version="4.0"><part-list><score-part id="P1"><part-name>Piano'
         '</part-name></score-part></part-list><part id="P1">'
         + "".join(f'<measure number="{n}">{ATTRS if i == 0 else ""}{note(r, 5, 1)}<backup><duration>4</duration></backup>'
                   f'{note(l, 3, 2)}</measure>' for i, (n, r, l) in enumerate(BARS))
         + "</part></score-partwise>")


@pytest.fixture(autouse=True)
def real(monkeypatch):
    monkeypatch.setattr(bars, "BIN", [REAL])


def test_a_bar_is_read_by_its_number_as_the_score_spells_it():
    bar = bars.ask("measure", musicxml=SCORE, part="P1", n="1")
    assert bar["part"] == "P1" and bar["number"] == "1" and bar["meter"] == "4/4"
    assert bar["staves"] == ["D5/w", "D3/w"]
    assert "<score-partwise" in bar["musicxml"] and "<clef" in bar["musicxml"]      # a one-bar score, attributes carried in
    assert bars.ask("measure", musicxml=SCORE, part="P1", n="X2")["staves"] == ["E5/w", "E3/w"]
    assert bars.ask("measure", musicxml=SCORE, part="P1", n="0")["number"] == "0"


def test_a_preview_writes_nothing_and_a_rewrite_changes_only_that_bar():
    typed = ["E5/h G5/h", "[C3 G3]/w"]
    seen = bars.ask("preview", musicxml=SCORE, part="P1", n="1", staves=typed)
    assert seen["staves"] == typed and seen["number"] == "1"
    made = bars.ask("rewrite", musicxml=SCORE, part="P1", n="1", staves=typed)
    assert made["bar"]["staves"] == typed
    new = made["musicxml"]
    cut = lambda xml, n: xml.split(f'<measure number="{n}">')[1].split("</measure>")[0]      # noqa: E731
    assert cut(new, "0") == cut(SCORE, "0") and cut(new, "X2") == cut(SCORE, "X2")
    assert cut(new, "1") != cut(SCORE, "1")
    assert bars.ask("measure", musicxml=new, part="P1", n="1")["staves"] == typed            # and it reads back


def test_refusals_come_with_their_code_and_words():
    for code, fields in (("bad_bar", dict(op="preview", n="1", staves=["E5/h", "D3/w"])),
                         ("bad_ref", dict(op="measure", n="9")),
                         ("bad_ref", dict(op="measure", n="1", part="P7")),
                         ("bad_score", dict(op="measure", n="1", musicxml="<x/>"))):
        req = {"musicxml": SCORE, "part": "P1", **fields}
        with pytest.raises(bars.BarError) as e:
            bars.ask(req.pop("op"), **req)
        assert e.value.code == code and str(e.value), code
    with pytest.raises(bars.BarError, match="2 beats"):                       # the person's own mistake, in words
        bars.ask("preview", musicxml=SCORE, part="P1", n="1", staves=["E5/h", "D3/w"])
    with pytest.raises(OSError, match="bar editor failed"):                   # a request it can't take is pianod's fault
        bars.ask("measure", musicxml=SCORE, part="P1", n="1", bar="1")


def test_a_second_voice_is_read_and_kept():
    """Two voices on a staff read side by side and a rewrite keeps both: no voice is lost."""
    plain = bars.ask("measure", musicxml=SCORE, part="P1", n="1")
    assert not plain.get("loses")
    second = ("<backup><duration>4</duration></backup><note><pitch><step>A</step><octave>4</octave></pitch>"
              "<duration>4</duration><voice>3</voice><type>whole</type><staff>1</staff></note>")
    two = SCORE.replace('<measure number="1">' + note("D", 5, 1), '<measure number="1">' + note("D", 5, 1) + second)
    assert two != SCORE
    bar = bars.ask("measure", musicxml=two, part="P1", n="1")
    assert bar["staves"][0] == "D5/w | A4/w"
    assert not [x for x in bar.get("loses") or [] if x.get("what") == "voice"]
