# Prints, for each MIDI file named on the command line, what pianod's smf.load makes of it:
# {"<base name>": {"events", "notes", "duration", "last"} | {"error"}}.
import json, os, sys
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "..", "..", "pianod"))
from pianod import smf
out = {}
for p in sys.argv[1:]:
    try:
        ev, d = smf.load(p)
        out[os.path.basename(p)] = {"events": len(ev), "notes": sum(e.kind == "on" for e in ev),
                                    "duration": round(d, 6), "last": round(ev[-1].time, 6) if ev else 0}
    except Exception as e:
        out[os.path.basename(p)] = {"error": f"{type(e).__name__}: {e}"}
json.dump(out, sys.stdout, indent=1, sort_keys=True, ensure_ascii=False)
