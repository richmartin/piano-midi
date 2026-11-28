// What the browser tests stand on: the real piano server (built from ../), signed in to, over a tiny
// library of its own, with a stand-in for Zeus (it "reads" a PDF as a four-bar score, "performs"
// whatever score it is sent, a bar every 1.5 s, and chats as the companion's model) and Saxy's real barpencil. No piano is needed: the
// browser's own sound is a device like any other, and a test can also stand in for the grand.
import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { createServer } from "node:http";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { deflateSync, crc32 } from "node:zlib";
import { chromium } from "playwright-core";

const here = dirname(fileURLToPath(import.meta.url));
const repo = join(here, "..", "..");
export const BAR = 1500;                    // ms: the stand-in performs four beats in this
export const DEVICE_TOKEN = "test-device-token-0123456789abcdef";
const ADMIN = { username: "rich", password: "a-test-password-1234" };

// --- the score the stand-in Zeus reads from any PDF: four bars, a whole note in each hand ---------
const RIGHT = ["C", "D", "E", "F"];
const note = (step, octave, staff, extra = "") =>
  `<note><pitch><step>${step}</step><octave>${octave}</octave></pitch><duration>4</duration><voice>${staff}</voice><type>whole</type><staff>${staff}</staff>${extra}</note>`;
const ATTRS = '<attributes><divisions>1</divisions><key><fifths>0</fifths></key><time><beats>4</beats><beat-type>4</beat-type></time><staves>2</staves>' +
  '<clef number="1"><sign>G</sign><line>2</line></clef><clef number="2"><sign>F</sign><line>4</line></clef></attributes>';
export const SCORE = '<?xml version="1.0"?><score-partwise version="4.0"><part-list><score-part id="P1"><part-name>Piano</part-name></score-part></part-list><part id="P1">' +
  RIGHT.map((s, i) => `<measure number="${i + 1}">${i ? "" : ATTRS}` +
    note(s, 5, 1, i === 2 ? '<notations><slur type="start" number="1"/></notations>' : i === 3 ? '<notations><slur type="stop" number="1"/></notations>' : "") +
    `<backup><duration>4</duration></backup>${note(s, 3, 2, i === 2 ? "<notations><fermata/></notations>" : "")}</measure>`).join("") + "</part></score-partwise>";

const STEP = { C: 0, D: 2, E: 4, F: 5, G: 7, A: 9, B: 11 };
// "Perform" a score: every note at its place in its bar, each naming the printed note it is.
function perform(xml) {
  let n = 0;
  const marked = xml.replace(/<note(?: id="[^"]*")?>/g, () => `<note id="zn${++n}">`);
  const notes = [], measureMap = [];
  let bar = 0;
  for (const m of marked.matchAll(/<measure number="([^"]+)">([\s\S]*?)<\/measure>/g)) {
    const at = { 1: 0, 2: 0 };
    for (const x of m[2].matchAll(/<note id="(zn\d+)">([\s\S]*?)<\/note>/g)) {
      const staff = +(/<staff>(\d)<\/staff>/.exec(x[2]) || [0, 1])[1], dur = +(/<duration>(\d+)<\/duration>/.exec(x[2]) || [0, 4])[1];
      const p = /<step>(.)<\/step>(?:<alter>(-?\d)<\/alter>)?<octave>(\d)<\/octave>/.exec(x[2]);
      if (p && !/<chord\/>/.test(x[2])) {
        notes.push({ startMs: bar * BAR + at[staff] * BAR / 4, endMs: bar * BAR + (at[staff] + dur) * BAR / 4 - 100, pitch: 12 * (+p[3] + 1) + STEP[p[1]] + (+p[2] || 0),
                     velocity: 60, part: "P1", measure: isNaN(+m[1]) ? m[1] : +m[1], noteId: x[1], staff, scoreNoteId: x[1] });
      }
      at[staff] += dur;
    }
    measureMap.push({ index: bar, measure: isNaN(+m[1]) ? m[1] : +m[1] });
    bar++;
  }
  return { marked, result: { notes, pedals: [], barsMs: Array.from({ length: bar + 1 }, (_, i) => i * BAR), measureMap, tempoBpm: 160, writtenTempoBpm: 160,
                             durationMs: bar * BAR, style: "musical", warnings: [], model: "stand-in", revision: "test", artefacts: { score: "score.musicxml" } } };
}

// A grey page with a darker band where bar 2 is: enough for the crop to be an image.
function png(w, h) {
  const row = y => Buffer.concat([Buffer.from([0]), Buffer.from(Array.from({ length: w }, (_, x) => (y >= 20 && y < 100 && x >= 310 && x < 610 ? 90 : 235)))]);
  const chunk = (kind, body) => { const k = Buffer.from(kind), len = Buffer.alloc(4), crc = Buffer.alloc(4); len.writeUInt32BE(body.length); crc.writeUInt32BE(crc32(Buffer.concat([k, body])) >>> 0); return Buffer.concat([len, k, body, crc]); };
  const head = Buffer.alloc(13); head.writeUInt32BE(w, 0); head.writeUInt32BE(h, 4); head[8] = 8;
  return Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), chunk("IHDR", head),
    chunk("IDAT", deflateSync(Buffer.concat(Array.from({ length: h }, (_, y) => row(y))))), chunk("IEND", Buffer.alloc(0))]);
}

// The companion's model (/ai/v1/chat). A turn is two calls: the plan (a search of the library), then
// the reply, which must choose among the works it is shown, each a line beginning "<id> | ". The
// stand-in searches for anything and plays the first work it is shown; a test may put its own
// plan and reply (a function of the prompt) in zeus.chat.
const firstShown = prompt => (/^(file-id-\d+|score-[\w-]+) \| /m.exec(prompt) || [])[1];
const CHAT = {
  plan: { search: true, order: "relevance" },
  reply: prompt => { const id = firstShown(prompt); return { reply: "How about this one?", action: id ? "play" : "none", ids: id ? [id] : [], years: [] }; },
};

function standInZeus() {
  const jobs = new Map();
  const chat = { ...CHAT };
  const seen = [];                          // {app token, priority, path} of every request, for the tests to look at
  const srv = createServer((req, res) => {
    const chunks = [];
    req.on("data", c => chunks.push(c));
    req.on("end", () => {
      const body = Buffer.concat(chunks), path = req.url;
      const hint = /name="hint"\r\n\r\n([^\r]*)/.exec(body.toString("latin1"));
      seen.push({ method: req.method, path, auth: req.headers.authorization, priority: req.headers["x-zeus-priority"], hint: hint ? hint[1] : null });
      const json = (code, v) => { res.writeHead(code, { "Content-Type": "application/json" }); res.end(JSON.stringify(v)); };
      let m;
      if (!path.startsWith("/ai/")) {         // not Zeus at all: a source's own file, fetched as anyone would
        if (/\.musicxml$/.test(path)) { res.writeHead(200); return res.end(SCORE); }
        return json(404, { error: "not found" });
      }
      if (req.headers.authorization !== "Bearer zeus-test-token") return json(401, { error: "unauthorized" });
      if (req.method === "POST" && path === "/ai/v1/chat") {
        const asked = JSON.parse(body);
        seen[seen.length - 1].chat = asked;
        try {
          const answer = asked.schema.required.includes("search") ? chat.plan : chat.reply(asked.prompt);
          return json(200, { text: JSON.stringify(answer), model: "stand-in" });
        } catch (e) { return json(500, { error: e.message }); }     // a test's reply that throws is Zeus failing
      }
      if (req.method === "POST" && path === "/ai/v1/omr") {
        const job = "omr" + (jobs.size + 1);
        jobs.set(job, { musicxml: SCORE, parts: [], pages: 1, pageDpi: 300, pageImages: [`/ai/v1/omr/jobs/${job}/page-1.png`], realised: [], warnings: ["read twice, at 300 and 400 dpi; kept the fuller one"],
          quality: { measures: 4, low: 1 },
          measures: [0, 1, 2, 3].map(i => ({ part: "P1", number: i + 1, page: 1, bbox: [10 + 300 * i, 20, 300, 80], confidence: i === 1 ? 0.3 : 0.95, flags: i === 1 ? ["no voice reaches the bar line"] : [] })) });
        return json(202, { job });
      }
      if (req.method === "POST" && path === "/ai/v1/perform") {
        const asked = JSON.parse(body);
        seen[seen.length - 1].perform = { timing: asked.timing, dynamics: asked.dynamics, style: asked.style };
        const job = "perform" + (jobs.size + 1), made = perform(asked.musicxml);
        jobs.set(job, made.result); jobs.set(job + "/score.musicxml", made.marked);
        return json(202, { job });
      }
      if ((m = /^\/ai\/v1\/(omr|perform)\/jobs\/([a-z0-9]+)$/.exec(path)) && jobs.has(m[2])) return json(200, { job: m[2], state: "done", result: jobs.get(m[2]) });
      if (/\/page-1\.png$/.test(path)) { res.writeHead(200, { "Content-Type": "image/png" }); return res.end(png(1240, 400)); }
      if ((m = /^\/ai\/v1\/perform\/jobs\/([a-z0-9]+)\/score\.musicxml$/.exec(path)) && jobs.has(m[1] + "/score.musicxml")) { res.writeHead(200); return res.end(jobs.get(m[1] + "/score.musicxml")); }
      json(404, { error: "job_not_found" });
    });
  });
  return new Promise(resolve => srv.listen(0, "127.0.0.1", () => resolve({ srv, seen, chat, url: `http://127.0.0.1:${srv.address().port}` })));
}

// A MIDI file of its own: a C major scale, a note every half second.
function midi(notes = [60, 62, 64, 65, 67, 69, 71, 72]) {
  const ev = [];
  for (const n of notes) ev.push(0, 0x90, n, 80, 0x83, 0x60, 0x80, n, 0);          // on; 480 ticks (as a 2-byte delta) later, off
  const track = Buffer.from([0, 0xff, 0x51, 3, 0x07, 0xa1, 0x20, ...ev, 0, 0xff, 0x2f, 0]);   // 500 000 µs a beat
  const len = Buffer.alloc(4); len.writeUInt32BE(track.length);
  return Buffer.concat([Buffer.from("MThd"), Buffer.from([0, 0, 0, 6, 0, 0, 0, 1, 0x03, 0xc0]), Buffer.from("MTrk"), len, track]);   // 960 ticks a beat
}

function library(dir) {
  mkdirSync(join(dir, "midi-files"), { recursive: true });
  for (const id of ["file-id-000001", "file-id-000002"]) writeFileSync(join(dir, "midi-files", id + ".mid"), midi());
  writeFileSync(join(dir, "people.json"), "{}");
  writeFileSync(join(dir, "library.json"), JSON.stringify({ version: 2, pianists: [], composers: [
    { name: "Johann Sebastian Bach", slug: "bach-js", short: "Bach", first: "Johann Sebastian", sort: "bach johann sebastian", born: 1685, died: 1750, era: "baroque",
      works: [{ id: "file-id-000001", title: "Prelude in C", url: "/midi-files/file-id-000001.mid", movement: null, performer: null, roll: null, duration: 4, original: "Prelude" },
              { id: "file-id-000002", title: "Invention No. 1", url: "/midi-files/file-id-000002.mid", movement: null, performer: null, roll: null, duration: 4, original: "Invention" }] }] }));
}

// The bookshelf as the sources would have filled it (no network in a test): gathered just now.
function shelf(data, zeus) {
  const item = (source, ref, title, composer, more = {}) => ({ source, ref, title, composer, composer_dates: null, detail: "", instrument: "Piano",
    licence: "CC0", formats: { musicxml: `${zeus}/${ref.replace(/\W+/g, "-")}.musicxml` }, page: "https://example.invalid/" + ref, auto: true, ...more });
  mkdirSync(join(data, "scores"), { recursive: true });
  const at = Date.now() / 1000;
  writeFileSync(join(data, "scores", "shelf.json"), JSON.stringify({
    items: [item("openscore", "lc1", "Ständchen", "Franz Schubert", { detail: "Schwanengesang, D.957", group: "Lieder and songs" }),
            item("openscore", "lc2", "Der Lindenbaum", "Franz Schubert", { detail: "Winterreise, D.911", group: "Lieder and songs" }),
            item("asap", "Schubert/Impromptu/3", "Impromptu Op. 90 No. 3", "Schubert"),
            item("asap", "Bach/Fugue/bwv_846", "Fugue, BWV 846", "Bach", { group: "Fugue" })],
    sources: { openscore: { at, count: 2, error: null }, asap: { at, count: 2, error: null }, mutopia: { at, count: 0, error: null } } }));
}

let built = null;
function build() {
  if (built) return built;
  const out = join(mkdtempSync(join(tmpdir(), "piano-bin-")), "piano");
  execFileSync("go", ["build", "-o", out, "."], { cwd: join(here, ".."), stdio: "inherit", env: { ...process.env, PATH: `${process.env.PATH}:/home/claude/go/bin:/usr/local/go/bin` } });
  return (built = out);
}

/** Start everything. opts.score: also bring a PDF in and wait until it is learnt (default true).
 *  opts.zeus false: the server is not told where Zeus is (nothing AI is set up). */
export async function start(opts = {}) {
  const barpencil = process.env.BARPENCIL || join(repo, "image", "cache", "barpencil-native");
  assert.ok(existsSync(barpencil), "Saxy's barpencil isn't built: run image/build-barpencil.sh native");
  const zeus = await standInZeus();
  const data = mkdtempSync(join(tmpdir(), "piano-e2e-")), lib = join(data, "library");
  library(lib); shelf(data, zeus.url);
  // A port nobody is using: asked of the system, and if another test's server takes it in the
  // moment between asking and starting (several test files start at once), ask again.
  let server, base, log = "";
  for (let attempt = 1; ; attempt++) {
    const port = await new Promise(resolve => { const probe = createServer(); probe.listen(0, "127.0.0.1", () => { const p = probe.address().port; probe.close(() => resolve(p)); }); });
    base = `http://127.0.0.1:${port}`;
    log = "";
    let gone = false;
    server = spawn(build(), [], { stdio: ["ignore", "pipe", "pipe"], env: { ...process.env, PIANO_DATA_DIR: data, PIANO_LIBRARY_DIR: lib, PIANO_HTTP_PORT: String(port),
      PIANO_ADMIN_USER: ADMIN.username, PIANO_ADMIN_PASSWORD: ADMIN.password, PIANO_DEVICE_TOKEN: DEVICE_TOKEN, PIANO_BASE_URL: base,
      PIANO_SESSION_SECRET: "0123456789abcdef0123456789abcdef0123456789abcdef", ZEUS_URL: opts.zeus === false ? "" : zeus.url, ZEUS_TOKEN: "zeus-test-token", PIANO_TEST_SOURCES: zeus.url, BARPENCIL: barpencil } });
    server.stderr.on("data", b => { log += b; });
    server.stdout.on("data", b => { log += b; });        // (its log goes to stdout; which server answered is read from it)
    server.on("exit", () => { gone = true; });
    const up = await until("the server to answer or give up", async () => {
      if (gone) return "gone";
      try { return (await fetch(`${base}/api/health`)).ok && log.includes(`listening on :${port}`) ? "up" : false; } catch { return false; }
    }, 30000);
    if (up === "up") break;
    assert.ok(attempt < 5, `the server would not start:\n${log}`);
  }

  const browser = await chromium.launch({ args: ["--autoplay-policy=no-user-gesture-required"] });
  const context = await browser.newContext({ viewport: { width: 1200, height: 900 } });
  const signedIn = await context.request.post(`${base}/login`, { form: ADMIN, headers: { Origin: base }, maxRedirects: 0 });
  assert.equal(signedIn.status(), 302, "signing in through the local form");
  const page = await context.newPage();
  page.on("pageerror", e => { throw e; });

  const api = async (cmd, args = {}) => (await context.request.post(`${base}/api/${cmd}`, { data: args })).json();
  const h = { base, page, context, data, zeus, api, log: () => log,
    state: async (target = "grand") => (await api("status", { target })).state,
    async stop() {
      await browser.close();
      // the server writes what was playing to its history as it stops: its files are only ours to remove once it has gone
      await new Promise(gone => { server.once("exit", gone); server.kill(); });
      zeus.srv.close(); rmSync(data, { recursive: true, force: true });
    } };
  if (opts.score !== false) {
    const r = await api("score_upload", { name: "four-bars.pdf", data_b64: Buffer.from("%PDF-1.4 four bars").toString("base64"), title: "Four Bars", composer: "Bach, J.S." });
    assert.ok(r.ok, JSON.stringify(r));
    h.score = r.score.id;
    await until("the score to be learnt", async () => (await api("scores")).scores.find(s => s.id === h.score && s.state === "ready"), 20000);
  }
  return h;
}

export async function until(what, cond, ms = 15000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await cond();
    if (v) return v;
    if (Date.now() > end) assert.fail(`timed out waiting for ${what}`);
    await new Promise(r => setTimeout(r, 50));
  }
}

/** Stand in for the grand: connect as pianod does, and hand back the commands as they come. */
export async function grand(base) {
  const ctl = new AbortController();
  const res = await fetch(`${base}/api/device/stream?device=grand&kind=grand`, { headers: { Authorization: `Bearer ${DEVICE_TOKEN}` }, signal: ctl.signal });
  assert.equal(res.status, 200);
  const commands = [];
  (async () => {
    const dec = new TextDecoder(); let buf = "";
    try {
      for await (const chunk of res.body) {
        buf += dec.decode(chunk, { stream: true });
        let i;
        while ((i = buf.indexOf("\n\n")) >= 0) { const line = buf.slice(0, i); buf = buf.slice(i + 2); if (line.startsWith("data: ")) commands.push(JSON.parse(line.slice(6))); }
      }
    } catch { /* closed */ }
  })();
  let seq = 0;
  return { commands, close: () => ctl.abort(),
    report: state => fetch(`${base}/api/device/report`, { method: "POST", headers: { Authorization: `Bearer ${DEVICE_TOKEN}`, "Content-Type": "application/json" },
      body: JSON.stringify({ device: "grand", seq: ++seq, state: { piece: null, playing: false, pos: 0, duration: 0, transpose: 0, speed: 1, hands: null, volume: 100, ended: false, error: null, n: 0, ...state } }) }).then(r => r.json()) };
}

/** Choose where to play from the page's own menu. */
export async function playOn(page, name) {
  await page.locator("#target").click();
  await page.getByRole("menuitemradio", { name: new RegExp(name) }).click();
  await page.locator("#target-menu").waitFor({ state: "detached" });
}

// A click in the middle of a printed bar, where there is only paper (as a finger would land).
export async function clickBar(page, n) {
  const b = await page.locator(`#sheet-paper g.measure[data-n="${n}"]`).boundingBox();
  await page.mouse.click(b.x + b.width / 2, b.y + b.height / 2);
}
