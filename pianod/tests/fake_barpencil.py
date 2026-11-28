#!/usr/bin/env python3
"""A stand-in for Saxy's `barpencil` CLI, to the contract agreed with the Saxy agent (2026-11-28):
strict JSON on stdin, JSON on stdout; exit 0 done, 1 refused ({error:{code,message}}), 2 misuse.
Its "score" is tiny: <measure number="N">text of staff 1|text of staff 2</measure>. Only the
contract is real; the grammar is Saxy's and is tested there."""
import json
import re
import sys

FIELDS = {"measure": {"op", "musicxml", "part", "n"}, "rewrite": {"op", "musicxml", "part", "n", "staves"},
          "preview": {"op", "musicxml", "part", "n", "staves"}}


def refuse(code, message):
    print(json.dumps({"error": {"code": code, "message": message}}))
    sys.exit(1)


try:
    req = json.load(sys.stdin)
    fields = FIELDS[req["op"]]
except Exception as e:
    print(f"barpencil: {e}", file=sys.stderr)
    sys.exit(2)
extra = set(req) - fields
if extra:
    refuse("bad_request", f"unknown field \"{sorted(extra)[0]}\"")
xml = req["musicxml"]
if "<score-partwise" not in xml:
    refuse("bad_score", "line 1: not a score")
m = re.search(r'(<measure number="%s">)(.*?)(</measure>)' % re.escape(str(req["n"])), xml, re.S)
if req["part"] != "P1" or not m:
    refuse("bad_ref", f"no bar {req['n']} in part {req['part']}")


def shape(staves):
    out = {"part": "P1", "number": str(req["n"]), "meter": "4/4", "staves": staves,
           "musicxml": "<score-partwise><one-bar>%s</one-bar></score-partwise>" % "|".join(staves)}
    if "voice2" in m.group(2):
        out["loses"] = [{"what": "voice", "staff": 1, "count": 1}, {"what": "slurs"}]
    return out


if "triplet" in m.group(2):
    refuse("bar_unwritable", "this bar has a length the grammar has no word for")
if req["op"] == "measure":
    print(json.dumps(shape(m.group(2).replace("voice2", "").split("|"))))
    sys.exit(0)
staves = req["staves"]
if len(staves) != 2 or any("/q" not in s and "/w" not in s and "/h" not in s for s in staves):
    refuse("bad_bar", "staff 1 adds up to 2 beats of 4")
if req["op"] == "preview":
    print(json.dumps(shape(staves)))
else:
    print(json.dumps({"musicxml": xml[:m.start(2)] + "|".join(staves) + xml[m.end(2):], "bar": shape(staves)}))
