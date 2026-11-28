#!/usr/bin/env python3
"""A stand-in for Saxy's `barpencil` for the browser tests, to the same contract (see
pianod/pianod/bars.py), over the harness's own score: whole, half and quarter notes, one voice a
staff. The real grammar and rewriting are Saxy's, tested there."""
import json
import re
import sys

req = json.load(sys.stdin)
LEN = {"w": (4, "whole"), "h": (2, "half"), "q": (1, "quarter")}
ATTRS = ('<attributes><divisions>1</divisions><key><fifths>0</fifths></key><time><beats>4</beats><beat-type>4</beat-type>'
         '</time><staves>2</staves><clef number="1"><sign>G</sign><line>2</line></clef><clef number="2"><sign>F</sign>'
         '<line>4</line></clef></attributes>')


def refuse(code, message):
    print(json.dumps({"error": {"code": code, "message": message}}))
    sys.exit(1)


xml = req["musicxml"]
m = re.search(r'<measure number="%s">(.*?)</measure>' % re.escape(str(req["n"])), xml, re.S)
if req["part"] != "P1" or not m:
    refuse("bad_ref", f"no bar {req['n']} in part {req['part']}")


def read(body):
    staves = {1: [], 2: []}
    for step, octave, kind, staff in re.findall(
            r"<step>(.)</step><octave>(\d)</octave>.*?<type>(\w+)</type><staff>(\d)</staff>", body):
        staves[int(staff)].append(f"{step}{octave}/{kind[0]}")
    return [" ".join(staves[1]), " ".join(staves[2])]


def write(staves):
    if len(staves) != 2:
        refuse("bad_bar", "this bar has 2 staves: one line each")
    out = []
    for i, line in enumerate(staves, 1):
        beats, notes = 0, ""
        for tok in line.split():
            t = re.fullmatch(r"([A-G])(\d)/([whq])", tok)
            if not t:
                refuse("bad_bar", f"staff {i}: \"{tok}\" is not a note the bar grammar knows")
            dur, kind = LEN[t.group(3)]
            beats += dur
            notes += (f"<note><pitch><step>{t.group(1)}</step><octave>{t.group(2)}</octave></pitch><duration>{dur}"
                      f"</duration><voice>{i}</voice><type>{kind}</type><staff>{i}</staff></note>")
        if beats != 4:
            refuse("bad_bar", f"staff {i} adds up to {beats} beats of 4")
        out.append(notes)
    return out[0] + "<backup><duration>4</duration></backup>" + out[1]


def shape(staves, body):
    one = ('<?xml version="1.0"?><score-partwise version="4.0"><part-list><score-part id="P1"><part-name>Piano</part-name>'
           f'</score-part></part-list><part id="P1"><measure number="{req["n"]}">{ATTRS}{body}</measure></part></score-partwise>')
    return {"part": "P1", "number": str(req["n"]), "meter": "4/4", "staves": staves, "musicxml": one,
            "loses": [{"what": "slurs"}] if str(req["n"]) == "3" else []}


if req["op"] == "measure":
    body = re.sub(r"<attributes>.*?</attributes>", "", m.group(1), flags=re.S)
    print(json.dumps(shape(read(body), body)))
elif req["op"] == "preview":
    print(json.dumps(shape(req["staves"], write(req["staves"]))))
else:
    body = write(req["staves"])
    keep = re.search(r"<attributes>.*?</attributes>", m.group(1), re.S)
    print(json.dumps({"musicxml": xml[:m.start(1)] + (keep.group(0) if keep else "") + body + xml[m.end(1):],
                      "bar": shape(req["staves"], body)}))
