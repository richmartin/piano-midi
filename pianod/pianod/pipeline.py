"""Sheet music -> a performance, through Zeus (the fleet's AI services; its music lives in Orpheus).

pianod asks Zeus itself: /ai/v1/omr reads a printed score (a PDF) into MusicXML, /ai/v1/perform turns
MusicXML into a performance (every note with its time, loudness, printed bar and hand; the pedals;
where every bar starts). MusicXML that came as MusicXML is never "read": it goes straight to perform.
Nothing here runs a model, and nothing goes through another app.

Configured by ZEUS_URL and ZEUS_TOKEN (app "piano"; /var/lib/piano/zeus.env, never in the repo), the
same pair the companion uses. Unset, a conversion fails with a clear reason and the score waits.

Zeus's contract (jobs.go, components/orpheus/server.py; pinned by tests/test_pipeline.py):
  POST /ai/v1/omr       multipart file (PDF) + hint          -> 202 {job}
  POST /ai/v1/perform   {musicxml, parts, style, tempoScale?} -> 202 {job}     (an unknown field is a 400)
  GET  /ai/v1/<cap>/jobs/<job>   {state: queued|running|done|failed, error?, result?}; 404 job_not_found
  omr result:      {musicxml, parts[], quality{measures, low}, ...}
  perform result:  {notes[{startMs, endMs, pitch, velocity, part, measure, noteId, staff?,
                           scoreNoteId?, scoreTiedIds?}],
                    pedals[{atMs, cc, value}], barsMs[], measureMap[{index, measure}], tempoBpm,
                    writtenTempoBpm, durationMs, style, warnings[], model, revision, artefacts?{score}}
  GET  /ai/v1/perform/jobs/<job>/score.musicxml   the score as sent, every <note> given an id; a
                    performed note's scoreNoteId is its printed note there (the page lights it).
                    Kept only minutes after the job: fetched the moment it is done.
`style` in the result is the style produced, which may not be the one asked for.
Every request says how urgent it is (X-Zeus-Priority): "deferred" for a score Rich asked for and
will come back to, "batch" for anything nobody is waiting on.
"""

from __future__ import annotations

import io
import logging
import json
import os
import time
import urllib.error
import urllib.request
import uuid
import xml.etree.ElementTree as ET
import zipfile

from .performance import events, hands_of          # noqa: F401  (re-exported: the arithmetic on a reply)
from .scores import PipelineError

LOG = logging.getLogger("pianod")

ZEUS_URL = os.environ.get("ZEUS_URL", "").rstrip("/")
ZEUS_TOKEN = os.environ.get("ZEUS_TOKEN", "")
ACCEPTS = ("mxl", "musicxml", "xml", "pdf")      # best first: MusicXML needs no reading
POLL = 4.0
GIVE_UP = 45 * 60                                  # a long scan through a busy GPU, at the very worst
OUTAGE = 10 * 60                                   # Zeus restarting or deploying: wait this long
DOUBTFUL = 0.10                                    # share of low-confidence bars worth a warning
SEED = 7                                           # the same score performs the same way twice
MAX_UNPACKED = 20 * 1024 * 1024
RING = 5000.0                                      # ms a last chord may ring past the last bar line
STYLES = ("musical", "literal")


class JobGone(Exception):
    """Zeus no longer has the job (it expired, or Orpheus restarted): send the work again."""


class Outage(PipelineError):
    """Zeus can't be reached, or answered 5xx: worth waiting out, unlike a refusal."""


def ready() -> bool:
    return bool(ZEUS_URL and ZEUS_TOKEN)


def _request(method: str, path: str, data: bytes | None = None, ctype: str = "application/json",
             priority: str = "deferred", raw: bool = False):
    """-> (status, the JSON reply), or (status, bytes) with raw (an artefact)."""
    headers = {"User-Agent": "pianod", "Authorization": f"Bearer {ZEUS_TOKEN}", "X-Zeus-Priority": priority}
    if data is not None:
        headers["Content-Type"] = ctype
    req = urllib.request.Request(ZEUS_URL + path, method=method, headers=headers, data=data)
    try:
        with urllib.request.urlopen(req, timeout=120) as r:
            body = r.read()
            return r.status, body if raw else json.loads(body or b"{}")
    except urllib.error.HTTPError as e:
        body = e.read()
        try:
            err = json.loads(body)
        except ValueError:
            err = {"error": body[:200].decode("utf-8", "replace")}
        if e.code == 404 and err.get("code") == "job_not_found":
            raise JobGone(path) from e
        raise (Outage if e.code >= 500 else PipelineError)(f"Zeus: {err.get('error') or e.reason} ({e.code})") from e
    except ValueError as e:
        raise PipelineError(f"Zeus's reply made no sense: {e}") from e
    except OSError as e:
        raise Outage(f"can't reach Zeus: {e}") from e


def _multipart(fields: dict, filename: str, payload: bytes) -> tuple[bytes, str]:
    b = uuid.uuid4().hex
    out = [f'--{b}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode() for k, v in fields.items()]
    out.append(f'--{b}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
               f'Content-Type: application/octet-stream\r\n\r\n'.encode() + payload + b"\r\n")
    out.append(f"--{b}--\r\n".encode())
    return b"".join(out), f"multipart/form-data; boundary={b}"


# --- the score itself: ordinary parsing, no model -------------------------------------------
def sniff(data: bytes) -> str | None:
    """What a file is, by its bytes rather than its name: "pdf", "mxl" (a zip), "xml", or None."""
    head = data[:512].lstrip(b"\xef\xbb\xbf \t\r\n")
    if head.startswith(b"%PDF-"):
        return "pdf"
    if head.startswith(b"PK\x03\x04"):
        return "mxl"
    if head.startswith(b"<?xml") or b"<score-partwise" in head or b"<score-timewise" in head:
        return "xml"
    return None


def unpack_mxl(data: bytes) -> str:
    """A compressed MusicXML (.mxl) is a zip; META-INF/container.xml names the score inside."""
    try:
        with zipfile.ZipFile(io.BytesIO(data)) as z:
            root = None
            if "META-INF/container.xml" in z.namelist():
                found = ET.fromstring(z.read("META-INF/container.xml")).find(".//{*}rootfile")
                root = found.get("full-path") if found is not None else None
            if root is None:
                root = next((n for n in z.namelist()
                             if n.lower().endswith((".xml", ".musicxml")) and not n.startswith("META-INF/")), None)
            if root is None:
                raise PipelineError("that compressed score has no score inside")
            with z.open(root) as f:                # (the zip's declared size isn't trusted)
                xml = f.read(MAX_UNPACKED + 1)
            if len(xml) > MAX_UNPACKED:
                raise PipelineError("that compressed score unpacks to something far too big")
            return xml.decode("utf-8", "replace")
    except (zipfile.BadZipFile, KeyError, ET.ParseError) as e:
        raise PipelineError(f"that compressed score can't be opened: {e}") from e


def parts_of(musicxml: str) -> list[dict]:
    """The score's parts as printed: [{id, name, staves}]. Raises PipelineError if it isn't a score."""
    try:
        root = ET.fromstring(musicxml.encode("utf-8"))
    except ET.ParseError as e:
        raise PipelineError(f"that isn't a score the piano can read: {e}") from e
    if root.tag.rsplit("}", 1)[-1] not in ("score-partwise", "score-timewise"):
        raise PipelineError("that isn't a score the piano can read (no MusicXML score in it)")
    names = {sp.get("id"): " ".join((sp.findtext("{*}part-name") or "").split())
             for sp in root.iter() if sp.tag.rsplit("}", 1)[-1] == "score-part"}
    staves = {pid: 1 for pid in names}
    for part in root.iter():
        if part.tag.rsplit("}", 1)[-1] != "part" or part.get("id") not in staves:
            continue
        pid = part.get("id")
        for el in part.iter():
            tag = el.tag.rsplit("}", 1)[-1]
            if tag in ("staves", "staff") and (el.text or "").strip().isdigit():
                staves[pid] = max(staves[pid], int(el.text))
    if not names:
        raise PipelineError("that score has no parts in it")
    return [{"id": pid, "name": names[pid], "staves": staves[pid]} for pid in names]


def choose_parts(parts: list[dict]) -> list[str] | None:
    """What the piano plays when the choice is clear: the one two-staff part (solo piano, a song's
    accompaniment), both of two (four hands), or the only part there is. None: Rich chooses."""
    two = [p["id"] for p in parts if p["staves"] >= 2]
    if len(two) in (1, 2):
        return two
    return [parts[0]["id"]] if len(parts) == 1 else None


def checked(perform: dict) -> dict:
    """The performance, with its clock made sure of (or PipelineError: it isn't played at all).
    barsMs must rise and cover every performed bar the map names; durationMs is believed only when
    it agrees with the notes and the bar lines (the performer once sent twice the clock)."""
    notes = [n for n in perform.get("notes") or [] if n.get("endMs", 0) > n.get("startMs", -1)]
    if not notes:
        raise PipelineError("Zeus's performance has no notes in it")
    bars = perform.get("barsMs") or []
    if len(bars) < 2 or any(b <= a for a, b in zip(bars, bars[1:])):
        raise PipelineError("Zeus's performance doesn't keep time (its bar lines don't run forward)")
    if any(not 0 <= int(m.get("index", -1)) < len(bars) - 1 for m in perform.get("measureMap") or []):
        raise PipelineError("Zeus's performance names bars it has no time for")
    end = max(bars[-1], max(n["endMs"] for n in notes))
    said = perform.get("durationMs") or 0
    return {**perform, "notes": notes, "durationMs": said if end <= said <= end + RING else end}


# --- asking Zeus ---------------------------------------------------------------------------
def _job(cap: str, rec: dict, submit, sleep, end: float, clock) -> dict:
    """Run a Zeus job to its result, remembering its id on the record so a restart continues it."""
    key = f"{cap}_job"
    down = None                                    # when Zeus was first out, this stretch
    while True:
        try:
            if not rec.get(key):
                _, sent = submit()
                if not sent.get("job"):
                    raise PipelineError(f"Zeus didn't say which {cap} job it started")
                rec[key] = sent["job"]
            _, d = _request("GET", f"/ai/v1/{cap}/jobs/{rec[key]}")
            down = None
        except JobGone:
            rec.pop(key, None)
            continue
        except Outage:
            down = clock() if down is None else down
            if clock() - down > OUTAGE or clock() > end:
                raise
            sleep(POLL)
            continue
        state = d.get("state")
        if state == "done":
            job = rec.pop(key, None)
            if not isinstance(d.get("result"), dict):
                raise PipelineError(f"Zeus finished the {cap} job with nothing in it")
            return {**d["result"], "_job": job}
        if state == "failed":
            rec.pop(key, None)
            raise PipelineError(d.get("error") or f"Zeus couldn't finish the {cap} job")
        if clock() > end:
            raise PipelineError("Zeus took too long; try again later")
        sleep(POLL)


def _keep_reading(read: dict, workdir: str) -> None:
    """What the bar editor needs of a reading, kept beside the score (reading.json, pages/<n>.png):
    each bar's box on its page and how sure the reader was, and the pages themselves, which Zeus
    keeps only as long as the job's artefacts. A page that can't be fetched is done without."""
    kept = []
    os.makedirs(os.path.join(workdir, "pages"), exist_ok=True)
    for n, path in enumerate(read.get("pageImages") or [], 1):
        try:
            if not (isinstance(path, str) and path.startswith("/ai/v1/omr/jobs/")):
                raise PipelineError(f"not a page of the reading: {path!r}")
            _, png = _request("GET", path, raw=True)
            if not png.startswith(b"\x89PNG"):
                raise PipelineError("not a PNG")
            tmp = os.path.join(workdir, "pages", f"{n}.png.tmp")
            with open(tmp, "wb") as f:
                f.write(png)
            os.replace(tmp, tmp[:-4])
            kept.append(n)
        except (PipelineError, JobGone) as e:
            LOG.warning("page %d of the reading wasn't kept: %s", n, e)
    measures = [{k: m.get(k) for k in ("part", "number", "page", "bbox", "confidence", "flags")}
                for m in read.get("measures") or [] if isinstance(m, dict)]
    tmp = os.path.join(workdir, "reading.json.tmp")
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump({"job": read.get("_job"), "pages": read.get("pages"), "pageDpi": read.get("pageDpi"),
                   "kept": kept, "measures": measures, "realised": read.get("realised") or [],
                   "warnings": [str(w) for w in read.get("warnings") or []][:10]}, f)
    os.replace(tmp, tmp[:-4])


def _musicxml(path: str, kind: str, rec: dict, workdir: str, sleep, end, clock) -> str:
    kept = os.path.join(workdir, "score.musicxml")
    if os.path.exists(kept):
        with open(kept, encoding="utf-8") as f:
            return f.read()
    with open(path, "rb") as f:
        data = f.read()
    kind = sniff(data) or kind                     # an .xml that is really a zip, a PDF named .mxl
    if kind == "pdf":
        def submit():
            body, ctype = _multipart({"hint": "pianoform"}, "score.pdf", data)
            return _request("POST", "/ai/v1/omr", body, ctype)
        read = _job("omr", rec, submit, sleep, end, clock)
        xml = read.get("musicxml") or ""
        q = read.get("quality") or {}
        if q.get("measures") and (q.get("low") or 0) / q["measures"] > DOUBTFUL:
            rec["warning"] = "doubtful reading: some bars may be wrong"
        rec["reading"] = {**{k: q.get(k) for k in ("measures", "low") if k in q}, "pages": read.get("pages")}
        _keep_reading(read, workdir)
    else:
        xml = unpack_mxl(data) if kind == "mxl" else data.decode("utf-8", "replace")
    parts_of(xml)                                  # a score at all? (raises, before Zeus is asked)
    tmp = kept + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        f.write(xml)
    os.replace(tmp, kept)
    return xml


def convert(path: str, kind: str, rec: dict, workdir: str, sleep=time.sleep, clock=time.monotonic) -> dict:
    """The score at path -> {"musicxml": the score, "perform": Zeus's performance of it}.

    rec is the score's record, read and written: "style" and "tempo_scale" as asked, "piano_parts"
    when Rich chose them; the parts found, the job ids while they run, and what Zeus noted."""
    if kind not in ACCEPTS:
        raise PipelineError(f"the piano reads PDF and MusicXML, not .{kind}")
    if not ready():
        raise PipelineError("the piano can't reach Zeus yet (ZEUS_URL/ZEUS_TOKEN not set)")
    end = clock() + GIVE_UP
    xml = _musicxml(path, kind, rec, workdir, sleep, end, clock)
    rec["parts"] = parts_of(xml)
    known = {p["id"] for p in rec["parts"]}
    chosen = [p for p in rec.get("piano_parts") or [] if p in known] or choose_parts(rec["parts"])
    if not chosen:
        raise PipelineError("which part should the piano play? This score has "
                            + ", ".join(p["name"] or p["id"] for p in rec["parts"]))
    rec["piano_parts"] = chosen
    style = rec.get("style") if rec.get("style") in STYLES else "musical"
    body = {"musicxml": xml, "parts": chosen, "style": style, "seed": SEED}
    scale = float(rec.get("tempo_scale") or 1.0)
    if abs(scale - 1.0) > 1e-6:
        body["tempoScale"] = scale
    perform = _job("perform", rec, lambda: _request("POST", "/ai/v1/perform", json.dumps(body).encode()),
                   sleep, end, clock)
    job = perform.pop("_job", None)
    perform = checked(perform)
    if (perform.get("artefacts") or {}).get("score") and job:
        # the score with an id on every note, which the notes' scoreNoteId point into: the page
        # draws this one. It lives only minutes after the job; without it the bars still follow.
        try:
            _, marked = _request("GET", f"/ai/v1/perform/jobs/{job}/{perform['artefacts']['score']}", raw=True)
            parts_of(marked.decode("utf-8"))
            xml = marked.decode("utf-8")
        except (PipelineError, JobGone, UnicodeDecodeError):
            perform["notes"] = [{k: v for k, v in n.items() if k not in ("scoreNoteId", "scoreTiedIds")}
                                for n in perform["notes"]]
    rec["warnings"] = [str(w) for w in (perform.get("warnings") or [])][:10]
    rec["performed_as"] = perform.get("style") or style
    rec["revision"] = perform.get("revision")
    return {"musicxml": xml, "perform": perform}
