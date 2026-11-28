import sys, json, glob, os, statistics as st
sys.path.insert(0, "/home/claude/Agents/piano/pianod")
from pianod import adapt, calibration
days={os.path.basename(f)[:10]:[json.loads(l) for l in open(f) if l.startswith("[")] for f in sorted(glob.glob("observe/*.jsonl"))}
train=[r for d in ("2026-11-01","2026-11-02","2026-11-03","2026-11-08") for r in days[d] if r[9]=="library"]
test=[r for d in ("2026-11-22","2026-11-23") for r in days[d] if r[9]=="library"]
train.sort(key=lambda r:r[0])
a=adapt.Adapt()
for r in train: a.learn(r[1], r[2], r[3], r[4], r[5], r[7], r[8])
q=lambda xs,p: sorted(xs)[min(len(xs)-1,int(len(xs)*p))]
def stats(name, errs):
    ab=[abs(e) for e in errs]
    print(f"  {name:<34} median {st.median(errs):6.1f}  p10 {q(errs,.1):6.1f}  p90 {q(errs,.9):6.1f}  | within 10 ms {100*sum(1 for e in ab if e<=10)/len(ab):4.0f}%  within 20 ms {100*sum(1 for e in ab if e<=20)/len(ab):4.0f}%  mean |err| {st.mean(ab):5.1f}")
print("learnt from", len(train), "notes of 1-8 Nov; judged on", len(test), "notes of 22-23 Nov (never seen)")
ok=[r for r in test if r[5] is not None and r[8] is not None]
stats("calibration alone", [r[5]-r[8] for r in ok])
stats("with what was learnt", [r[5]-(r[8]+a.late(r[1],r[2],r[3],r[4])) for r in ok])
for name, f in (("soft (sent <30)", lambda r:r[2]<30), ("under the pedal", lambda r:r[3]), ("soft and pedalled", lambda r:r[2]<30 and r[3]), ("6+ keys already down", lambda r:r[4]>=6)):
    sub=[r for r in ok if f(r)]
    print(f" {name} ({len(sub)} notes)")
    stats("calibration alone", [r[5]-r[8] for r in sub]); stats("with what was learnt", [r[5]-(r[8]+a.late(r[1],r[2],r[3],r[4])) for r in sub])
# the hold rule: of the test days' misses that were released early, how many were let go before the (learnt) predicted strike?
rel=[r for r in test if r[5] is None and r[7] is not None]
would=[r for r in rel if r[7] < r[8]+a.late(r[1],r[2],r[3],r[4])]
held=[r for r in test if r[5] is None and r[7] is None]
print(f"\nmisses on the test days: {sum(1 for r in test if r[5] is None)} of {len(test)} notes ({100*sum(1 for r in test if r[5] is None)/len(test):.1f}%)")
print(f"  released before striking: {len(rel)}; of those, let go before the model's predicted strike (the new rule holds them): {len(would)}")
print(f"  held and still silent: {len(held)} (the floor's business)")
s=a.summary(); print("\nlearnt:", json.dumps({k:s[k] for k in ("late_ms","crowd_ms","key_ms")}), "| floors raised on", len(s["floors"]), "key/pedal pairs, e.g.", dict(list(s["floors"].items())[:6]))
a.save("/tmp/claude-1008/pi/adapt-seed.json", anchor="x")
