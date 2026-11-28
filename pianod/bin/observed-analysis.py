import json, glob, collections, statistics as st, os
cal=json.load(open("calibration.json"))["keys"]
rows=[]
for f in sorted(glob.glob("observe/*.jsonl")):
    day=os.path.basename(f)[:10]
    for l in open(f):
        try: r=json.loads(l)
        except Exception: continue
        rows.append((day,)+tuple(r[:10]))
print("rows", len(rows), "days", collections.Counter(r[0] for r in rows))
print("sources", collections.Counter(r[10] for r in rows))
def pct(xs,p): xs=sorted(xs); return xs[min(len(xs)-1,int(len(xs)*p))] if xs else None
def want(key, ov, pedal):
    k=cal.get(str(key))
    if not k: return None
    sv,mv=(k["sv"],k["mv"])
    if pedal and k.get("sv_p"):
        # pianod uses the pedal curve when it asks for more; we can't know which was used: take plain
        pass
    return (ov-mv)/sv
def table(name, groups):
    print("\n"+name)
    print(f"  {'group':<16}{'notes':>7}{'missed':>8}{'miss%':>7}{'t err p10':>10}{'p50':>6}{'p90':>6}{'sens err p10':>13}{'p50':>6}{'p90':>6}")
    for g in groups:
        rs=groups[g]
        if len(rs)<30: continue
        miss=[r for r in rs if r[6] is None]
        te=[r[6]-r[9] for r in rs if r[6] is not None and r[9] is not None]
        se=[r[7]-want(r[2],r[3],r[4]) for r in rs if r[7] is not None and want(r[2],r[3],r[4]) is not None and r[3]<100]
        f=lambda x: f"{x:6.0f}" if x is not None else "     -"
        print(f"  {str(g):<16}{len(rs):>7}{len(miss):>8}{100*len(miss)/len(rs):>7.1f}{f(pct(te,.1)):>10}{f(pct(te,.5))}{f(pct(te,.9))}{f(pct(se,.1)):>13}{f(pct(se,.5))}{f(pct(se,.9))}")
lib=[r for r in rows if r[10] in ("library",)]
def band(v): return f"sent {min(v//15*15,105):>3}+"
g=collections.defaultdict(list)
for r in lib: g[r[0]].append(r)
table("by day (library playback): timing error = actual strike ms - predicted; sensor error = measured - wanted (sensor units)", dict(sorted(g.items())))
g=collections.defaultdict(list)
for r in lib: g[band(r[3])].append(r)
table("by velocity sent", dict(sorted(g.items())))
g=collections.defaultdict(list)
for r in lib: g[("pedal" if r[4] else "no pedal")+", "+("soft<35" if r[3]<35 else "35+")].append(r)
table("by pedal and softness", dict(sorted(g.items())))
g=collections.defaultdict(list)
for r in lib: g[f"{min(r[5],6)} already down"+("+" if r[5]>=6 else "")].append(r)
table("by notes already sounding", dict(sorted(g.items())))
# held too short
short=[r for r in lib if r[6] is None and r[8] is not None]
print("\nmisses released before sounding:", len(short), "of", sum(1 for r in lib if r[6] is None), "misses; median hold ms", pct([r[8] for r in short],.5))
# per key
g=collections.defaultdict(list)
for r in lib: g[r[2]].append(r)
worst=sorted(((100*sum(1 for r in rs if r[6] is None)/len(rs), k, len(rs)) for k,rs in g.items() if len(rs)>=200), reverse=True)[:8]
print("keys that miss most (miss %, key, notes):", [(round(a,1),k,n) for a,k,n in worst])
se=collections.defaultdict(list)
for r in lib:
    w=want(r[2],r[3],r[4])
    if r[7] is not None and w is not None and r[3]<100 and not r[4]: se[r[2]].append(r[7]-w)
off=sorted(((st.median(v),k,len(v)) for k,v in se.items() if len(v)>=150))
print("keys landing softest vs wanted (median sensor error, key, n):", [(round(a,1),k,n) for a,k,n in off[:6]])
print("keys landing hardest vs wanted:", [(round(a,1),k,n) for a,k,n in off[-6:]])
# within a piece: timing error over the first minutes of continuous play
lib.sort(key=lambda r:r[1]); sessions=[]; cur=[]
for r in lib:
    if cur and r[1]-cur[-1][1]>30: sessions.append(cur); cur=[]
    cur.append(r)
sessions.append(cur)
long=[s for s in sessions if s[-1][1]-s[0][1]>240 and len(s)>400]
print("\nplaying sessions:", len(sessions), "over 4 min:", len(long))
buckets=collections.defaultdict(list)
for s in long:
    for r in s:
        if r[6] is not None and r[9] is not None: buckets[min(int((r[1]-s[0][1])//60),9)].append(r[6]-r[9])
print("timing error median by minute into a session (ms):", [(m, round(st.median(v),1), len(v)) for m,v in sorted(buckets.items())])
# sensor saturation: what sensor comes back by sent velocity
g=collections.defaultdict(list)
for r in lib:
    if r[7] is not None and not r[4]: g[min(r[3]//10*10,120)].append(r[7])
print("\nsent velocity -> sensor measured (median, no pedal):", [(k, round(st.median(v)), len(v)) for k,v in sorted(g.items())])
# today
t=[r for r in rows if r[0]=="2026-11-28"]
print("\ntoday:", len(t), "notes; sent velocity p10/p50/p90", pct([r[3] for r in t],.1), pct([r[3] for r in t],.5), pct([r[3] for r in t],.9), "| sensor measured p10/p50/p90", pct([r[7] for r in t if r[7]],.1), pct([r[7] for r in t if r[7]],.5), pct([r[7] for r in t if r[7]],.9), "| missed", sum(1 for r in t if r[6] is None))
