"""A performance of a score, as Zeus returns it (pipeline.py), turned into what the piano plays.

Plain arithmetic on the reply: which hands there are, the notes as timed events, and the view of
it the score page follows (where each bar starts, which printed note is sounding).
"""

from __future__ import annotations

from .smf import Event

def hands_of(perform: dict) -> list[int]:
    """The staves a performance's notes are printed on (1 upper = right hand, 2 lower = left), when
    every note says: then each hand can be played or left out. [] when there is nothing to choose."""
    notes = perform.get("notes") or []
    if not notes or any("staff" not in n for n in notes):
        return []
    staves = sorted({int(n["staff"]) for n in notes})
    return staves if len(staves) > 1 else []


def events(perform: dict, hands: set[int] | None = None) -> list[Event]:
    """Zeus's performance as timed events (smf.Event). hands: the staves to play (None: all); the
    pedals always come, since a lone hand is still pedalled as written."""
    out: list[Event] = []
    for n in perform.get("notes") or []:
        if hands is not None and "staff" in n and int(n["staff"]) not in hands:
            continue
        pitch = int(n["pitch"])
        if not 0 <= pitch <= 127 or n["endMs"] <= n["startMs"]:
            continue
        out.append(Event("on", n["startMs"] / 1000, pitch, max(1, min(127, int(n["velocity"])))))
        out.append(Event("off", n["endMs"] / 1000, pitch, 0))
    for p in perform.get("pedals") or []:
        out.append(Event("cc", p["atMs"] / 1000, int(p["cc"]), max(0, min(127, int(p["value"])))))
    order = {"off": 0, "cc": 1, "on": 2}          # at one instant: release, pedal, then strike
    out.sort(key=lambda e: (e.time, order[e.kind]))
    return out


def sheet(perform: dict) -> dict:
    """What the score page needs to follow the playing, compactly: the bar clock, and every note as
    [startMs, endMs, pitch, staff (0: unknown), performed bar index, printed note id ("" if none)]."""
    bars = perform.get("barsMs") or []
    notes, i = [], 0
    for n in sorted(perform.get("notes") or [], key=lambda n: n["startMs"]):
        while i + 2 < len(bars) and bars[i + 1] <= n["startMs"]:
            i += 1
        notes.append([round(n["startMs"]), round(n["endMs"]), int(n["pitch"]), int(n.get("staff") or 0), i,
                      n.get("scoreNoteId") or "", *([n["scoreTiedIds"]] if n.get("scoreTiedIds") else [])])
    return {"barsMs": [round(b) for b in bars],
            "measures": [m["measure"] for m in sorted(perform.get("measureMap") or [], key=lambda m: m["index"])],
            "notes": notes, "hands": hands_of(perform),
            "tempo": perform.get("tempoBpm"), "writtenTempo": perform.get("writtenTempoBpm"),
            "style": perform.get("style"), "durationMs": perform.get("durationMs")}
