// The Piano: browse the library, and play it on the Disklavier through pianod on the Pi.
// The library is library.json, published beside this page; everything that plays or changes
// something goes to pianod's API (/api/, which murdoch passes through to the Pi). There is no
// sound in the browser: the piano is the only output.

import { beatsLine, beatsGlyph } from "./bargrammar.js";
import { tidyHairpins, staffBefore, tidyRestated } from "./scoretidy.js";

const $ = (sel, el = document) => el.querySelector(sel);
const view = $("#view");

// --- the library ----------------------------------------------------------------------------
const lib = { composers: [], pianists: [], works: new Map(), bySlug: new Map(), pianistBySlug: new Map(), people: {} };
const ERAS = [
  ["baroque", "Baroque", "1600–1750"],
  ["classical", "Classical", "1750–1820"],
  ["romantic", "Romantic", "1820–1910"],
  ["modern", "Modern", "1900 –"],
];

async function loadLibrary() {
  const [data, people] = await Promise.all([
    fetch("library.json", { cache: "no-cache" }).then(r => r.json()),
    fetch("people.json", { cache: "no-cache" }).then(r => (r.ok ? r.json() : {})).catch(() => ({})),
  ]);
  lib.people = people || {};
  lib.pianists = data.pianists || [];
  for (const p of lib.pianists) lib.pianistBySlug.set(p.slug, p);
  lib.composers = (data.composers || []).filter(c => c.works && c.works.length);
  for (const c of lib.composers) {
    lib.bySlug.set(c.slug, c);
    for (const w of c.works) {
      w.composer = c;
      w.pianist = w.performer ? lib.pianistBySlug.get(w.performer) : null;
      lib.works.set(w.id, w);
    }
  }
}

// Sheet music that has been learnt is a piece like any other: it is filed under its composer, beside
// the recordings, and plays the same way. (The server keeps the scores; the recordings' catalogue is
// library.json, so the two are put together here.)
function mergeScores(scores) {
  for (const c of lib.composers) c.works = c.works.filter(w => !w.score);
  for (const [id, w] of lib.works) if (w.score) lib.works.delete(id);
  for (const s of scores || []) {
    if (s.state !== "ready") continue;
    let c = lib.composers.find(c => fold(c.name) === fold(s.composer));
    if (!c) {
      const name = s.composer || "Unknown composer";
      c = { name, slug: "sheet-" + fold(name).replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, ""), short: name.split(" ").pop(), first: "", sort: fold(name.split(" ").reverse().join(" ")),
            born: null, died: null, era: null, works: [], onlyScores: true };
      lib.composers.push(c);
    }
    const w = { id: s.id, title: s.title, movement: null, performer: null, roll: null, duration: s.duration, score: true, composer: c, pianist: null };
    c.works.push(w);
    lib.works.set(w.id, w);
  }
  lib.composers = lib.composers.filter(c => c.works.length);
  lib.composers.sort((a, b) => (a.sort || "").localeCompare(b.sort || ""));
  lib.bySlug = new Map(lib.composers.map(c => [c.slug, c]));
}

const fold = s => (s || "").normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase();
const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const mmss = s => { s = Math.max(0, Math.floor(s || 0)); return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`; };
const dates = (b, d) => (b && d ? `${b}–${d}` : b ? `b. ${b}` : "");
const plural = (n, one, many = one + "s") => `${n} ${n === 1 ? one : many}`;
const totalTime = ws => { const s = ws.reduce((a, w) => a + (w.duration || 0), 0); const h = Math.floor(s / 3600), m = Math.round((s % 3600) / 60); return h ? `${h} h ${m} min` : `${m} min`; };

// --- the server, and where the music comes out -------------------------------------------------
// Everything is asked of the piano server. What plays the music is a target: the grand (through
// pianod, when it is on), this device's own sound, or a MIDI instrument plugged into it. The server
// keeps the queue for whichever is chosen; piano.state is that target's state.
const piano = { reachable: false, state: null, at: 0, favourites: new Set() };
const TRANSPORT = new Set(["play", "toggle", "pause", "resume", "stop", "next", "prev", "seek", "volume", "transpose", "speed", "hands"]);

async function api(cmd, args = {}) {
  let r;
  if (TRANSPORT.has(cmd)) { args = { ...args, target: targets.id() }; targets.arm(); }
  try {
    const res = await fetch(`api/${cmd}`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(args) });
    r = await res.json();
  } catch {
    toast("The piano isn't answering", true);
    return null;
  }
  if (!r.ok) toast(r.error || "That didn't work", true);
  return r.ok ? r : null;
}

// The same, for a caller that shows a refusal in its own place: {ok, error, code?, ...}.
async function ask(cmd, args = {}) {
  try {
    const res = await fetch(`api/${cmd}`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(args) });
    return await res.json();
  } catch {
    return { ok: false, error: "The piano isn't answering" };
  }
}

let stream = null;
function connect() {
  if (stream) stream.stop();
  setStatus("connecting");
  const es = new EventSource(`api/events?target=${encodeURIComponent(targets.id())}`);
  let alive = null, retry = null, stopped = false;
  const dead = () => {
    if (stopped) return;
    es.close(); clearTimeout(alive); piano.reachable = false; setStatus("offline");
    retry = setTimeout(connect, 3000);
  };
  const watch = () => { clearTimeout(alive); alive = setTimeout(dead, 40000); };   // heartbeats every 15 s
  es.onmessage = e => {
    watch();
    const msg = JSON.parse(e.data);
    if (msg.type === "state") onState(msg);
    else if (msg.type === "keys") keys.press(msg.on || [], msg.off || []);
  };
  es.onopen = watch;
  es.onerror = dead;
  stream = { stop() { stopped = true; es.close(); clearTimeout(alive); clearTimeout(retry); } };
}

function setStatus(kind) {
  const el = $("#target");
  const st = piano.state;
  let label = "Connecting", title = "Looking for the piano server…";
  if (kind === "offline") { label = "Not connected"; title = "The piano server isn't answering."; }
  if (kind === "connected") {
    label = targets.label();
    if (st && !st.ready) { kind = "off"; title = `${st.name || "It"} is off. Choose where to play.`; }
    else title = "Ready. Choose where to play.";
  }
  el.dataset.state = kind;
  el.dataset.id = targets.id();
  el.title = title;
  $(".label", el).textContent = label;
  document.body.classList.toggle("offline", kind !== "connected");
}

let lastError = "";
function onState(st) {
  const first = !piano.reachable;
  piano.reachable = true;
  piano.state = st;
  piano.at = performance.now();
  setStatus("connected");
  if (st.error && st.error !== lastError) toast(st.error, true);        // the device refused something (the curfew, say)
  lastError = st.error || "";
  renderPlayer();
  markPlaying();
  chat.mark();
  sheet.onState();
  if (first) {
    loadFavourites();
    ask("scores").then(r => {                                     // what has been learnt joins its composers
      if (!r.ok) return;
      mergeScores(r.scores);
      if (/^#\/?(composers?|$)/.test(location.hash || "#/")) route();
    });
    if (location.hash.replace(/^#\/?/, "") === "") home();       // the collections come from the piano
    if (location.hash.startsWith("#/scores")) scores();          // so do the scores
    if (location.hash.startsWith("#/score/") || location.hash.startsWith("#/shelf")) route();
  }
}

async function loadFavourites() {
  const r = await api("favourites");
  if (!r) return;
  piano.favourites = new Set(r.works.map(w => w.id));
  document.querySelectorAll(".star").forEach(b => b.classList.toggle("on", piano.favourites.has(b.dataset.id)));
  if (location.hash.startsWith("#/favourites")) route();
}

async function play(args) {
  if (await api("play", args)) toast(`Playing on ${targets.where()}`);
}

// --- targets: where the music comes out ---------------------------------------------------------
// The grand is first and the default. "This device" is a sampled piano in the page; a MIDI
// instrument is whatever the browser can see plugged in. The last two make this page itself a
// device of the server (device.js), so the queue, the key, the speed and the hands work the same.
const targets = (() => {
  const tab = (() => {                        // this tab's own id among the server's devices
    let t = sessionStorage.getItem("piano-tab");
    if (!t) { t = "tab-" + Math.random().toString(36).slice(2, 10); sessionStorage.setItem("piano-tab", t); }
    return t;
  })();
  const GRAND = { key: "grand", id: "grand", kind: "grand", name: "The grand piano" };
  let grandReady = false, midi = [], current = GRAND, local = null, dev = null;

  const id = () => current.id;
  const label = () => current.kind === "grand" ? (piano.state && !piano.state.ready ? "Grand piano · off" : "Grand piano") : current.name;
  const where = () => current.kind === "grand" ? "the piano" : current.kind === "speakers" ? "this device" : current.name;
  const options = () => [
    { ...GRAND, note: grandReady ? "Ready" : "Off" },
    { key: "speakers", kind: "speakers", name: "This device", note: "Its own speakers" },
    ...midi.map(m => ({ key: "midi:" + m.name, kind: "midi", name: m.name, note: "MIDI instrument", port: m.port })),
  ];

  async function refresh() {
    try {
      const r = await (await fetch("api/targets")).json();
      grandReady = !!(r.targets || []).find(t => t.id === "grand" && t.ready);
    } catch { /* the status pill already says the server isn't answering */ }
  }

  // The audio must be started from a tap (browsers insist); every transport command passes through here.
  function arm() { if (local && local.output.ready) local.output.ready().catch(() => {}); }

  function dropLocal() {
    if (!local) return;
    local.link.close();
    local = null;
  }

  async function choose(opt) {
    if (opt.key === current.key) return;
    if (opt.kind === "grand") { dropLocal(); current = GRAND; }
    else {
      dev = dev || await import("./device.js");
      dropLocal();
      const output = opt.kind === "speakers" ? new dev.SynthOutput({}) : new dev.MidiOutput(opt.port);
      // what this device strikes lights the keys at the foot of the page, as the grand's own keys do
      const send = output.send.bind(output);
      output.send = (kind, a, b, when) => {
        if (kind === "on" || kind === "off") {
          setTimeout(() => keys.press(kind === "on" ? [a] : [], kind === "off" ? [a] : []), Math.max(0, (when - performance.now() / 1000) * 1000));
          if (kind === "on") { (window.__pianoPlayed = window.__pianoPlayed || []).push(a); if (window.__pianoPlayed.length > 500) window.__pianoPlayed.shift(); }
        }
        return send(kind, a, b, when);
      };
      const transport = new dev.Transport({ output });
      const devId = `${tab}-${opt.kind}${opt.kind === "midi" ? "-" + fold(opt.name).replace(/[^a-z0-9]+/g, "-").slice(0, 30) : ""}`;
      const link = new dev.DeviceLink({ id: devId, kind: opt.kind, name: opt.name, transport });
      local = { link, transport, output };
      const up = new Promise(resolve => { link.onstate = () => resolve(); setTimeout(resolve, 4000); });
      link.connect();
      arm();
      if (opt.kind === "speakers") output.ready().catch(() => toast("This device's piano sound didn't load", true));
      await up;                                // the server knows the device once it has answered its hello
      link.onstate = () => {};
      current = { key: opt.key, id: devId, kind: opt.kind, name: opt.name };
    }
    try { localStorage.setItem("piano-target", current.key); } catch { /* private mode */ }
    piano.state = null;
    connect();
    renderPlayer();
  }

  async function lookForMidi() {
    dev = dev || await import("./device.js");
    midi = await dev.listMidiOutputs();
    if (!midi.length) toast("No MIDI instrument found. Plug one in and look again.");
  }

  async function menu() {
    const old = $("#target-menu");
    if (old) return old.remove();
    await refresh();
    const box = document.createElement("div");
    box.id = "target-menu"; box.className = "target-menu"; box.setAttribute("role", "menu"); box.setAttribute("aria-label", "Play on");
    const draw = () => {
      box.innerHTML = `<p class="eyebrow">Play on</p>` + options().map((o, i) =>
        `<button role="menuitemradio" aria-checked="${o.key === current.key}" data-i="${i}" class="target-opt" data-kind="${o.kind}">
           <span class="target-name">${esc(o.name)}</span><span class="target-note" data-ready="${o.kind !== "grand" || grandReady}">${esc(o.note)}</span></button>`).join("") +
        (navigator.requestMIDIAccess ? `<button class="target-opt target-more" id="target-midi">Look for a MIDI instrument…</button>` : "") +
        `<p class="target-credit">This device's piano: Salamander Grand Piano by Alexander Holm (CC BY 3.0)</p>`;
      box.querySelectorAll("[data-i]").forEach(b => (b.onclick = async () => { const o = options()[+b.dataset.i]; box.remove(); await choose(o); }));
      const m = $("#target-midi", box);
      if (m) m.onclick = async () => { await lookForMidi(); draw(); };
    };
    draw();
    document.body.append(box);
    const shut = () => { box.remove(); document.removeEventListener("pointerdown", away); document.removeEventListener("keydown", esc_); };
    const away = e => { if (!box.contains(e.target) && !$("#target").contains(e.target)) shut(); };
    const esc_ = e => { if (e.key === "Escape") shut(); };
    document.addEventListener("pointerdown", away);
    document.addEventListener("keydown", esc_);
  }

  return { id, label, where, arm, menu, choose, options, refresh };
})();
$("#target").onclick = () => targets.menu();

async function star(id, btn) {
  const r = await api("fav", { id });
  if (!r) return;
  r.fav ? piano.favourites.add(id) : piano.favourites.delete(id);
  document.querySelectorAll(`.star[data-id="${id}"]`).forEach(b => b.classList.toggle("on", r.fav));
  toast(r.fav ? "Added to favourites" : "Removed from favourites");
  if (piano.state && piano.state.id === id) piano.state.fav = r.fav;
}

// --- the player bar ---------------------------------------------------------------------------
function position() {
  const st = piano.state;
  if (!st) return 0;
  const extra = st.playing ? ((performance.now() - piano.at) / 1000) * (st.speed || 1) : 0;   // pos is in the piece's own time
  return Math.min(st.len || 0, (st.pos || 0) + extra);
}

function renderPlayer() {
  const st = piano.state || {};
  const player = $("#player");
  const has = !!st.title;
  player.dataset.empty = String(!has);
  player.classList.toggle("is-playing", !!st.playing);
  const w = st.id && lib.works.get(st.id);
  $(".np-title").textContent = has ? [st.title, st.movement].filter(Boolean).join(" · ") : "Nothing playing";
  const sub = has
    ? [st.composer, st.performer ? `played by ${st.performer}` : null, st.roll, st.count > 1 ? `${st.index + 1} of ${st.count}` : null].filter(Boolean).join(" · ")
    : !piano.reachable ? "The piano server isn't connected"
    : st.ready === false ? `${st.name || "It"} is off — choose where to play, top right` : "Choose something, or let the piano surprise you";
  $(".np-sub").textContent = sub;
  $("#np").onclick = () => { if (w) location.hash = `#/composer/${w.composer.slug}`; };
  $("#toggle").setAttribute("aria-label", st.playing ? "Pause" : "Play");
  for (const id of ["prev", "next"]) $("#" + id).disabled = !(st.count > 1);
  $("#stop").disabled = !has;
  if (document.activeElement !== $("#vol")) $("#vol").value = st.volume ?? 100;
  $("#len").textContent = mmss(st.len);
  tick();
}

function tick() {
  const st = piano.state;
  const p = position();
  $("#pos").textContent = mmss(p);
  $("#fill").style.width = st && st.len ? `${(100 * p) / st.len}%` : "0";
}
setInterval(tick, 250);

$("#toggle").onclick = () => (piano.state && piano.state.title ? api("toggle") : play({ all: true, shuffle: true }));
$("#prev").onclick = () => api("prev");
$("#next").onclick = () => api("next");
$("#stop").onclick = () => api("stop");
$("#vol").onchange = e => api("volume", { v: Number(e.target.value) });
$("#bar").onclick = e => {
  const st = piano.state;
  if (!st || !st.len) return;
  const r = e.currentTarget.getBoundingClientRect();
  api("seek", { t: ((e.clientX - r.left) / r.width) * st.len });
};

// The keyboard: 88 keys, lit as the piano plays them (its own key sensors, echoed by pianod).
const keys = (() => {
  const canvas = $("#keys");
  const ctx = canvas.getContext("2d");
  const down = new Map();          // key -> time it went down (for the glow)
  const black = k => [1, 3, 6, 8, 10].includes(k % 12);
  let geo = [];
  function layout() {
    const dpr = window.devicePixelRatio || 1;
    const w = canvas.clientWidth, h = canvas.clientHeight;
    canvas.width = w * dpr; canvas.height = h * dpr;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    const ww = w / 52;
    geo = [];
    let wi = 0;
    for (let k = 21; k <= 108; k++) {
      if (black(k)) geo[k] = { x: wi * ww - ww * 0.3, w: ww * 0.6, h: h * 0.6, black: true };
      else { geo[k] = { x: wi * ww, w: ww, h, black: false }; wi++; }
    }
    draw();
  }
  function draw() {
    const w = canvas.clientWidth, h = canvas.clientHeight;
    ctx.clearRect(0, 0, w, h);
    for (const pass of [false, true]) {
      for (let k = 21; k <= 108; k++) {
        const g = geo[k];
        if (!g || g.black !== pass) continue;
        const lit = down.has(k);
        ctx.fillStyle = lit ? (pass ? "#e2c172" : "#c9a24a") : pass ? "#0c0a09" : "#4a4038";
        ctx.fillRect(g.x + (pass ? 0 : 0.5), 0, g.w - (pass ? 0 : 1), g.h);
      }
    }
  }
  window.addEventListener("resize", layout);
  requestAnimationFrame(layout);
  return {
    press(on, off) {
      for (const k of off) down.delete(k);
      for (const k of on) down.set(k, performance.now());
      draw();
    },
  };
})();

// --- views ------------------------------------------------------------------------------------
const icon = {
  play: '<svg viewBox="0 0 24 24"><path d="M7 4v16l13-8z"/></svg>',
  shuffle: '<svg viewBox="0 0 24 24"><path d="M16 3h5v5l-1.8-1.8L5.4 20 4 18.6 17.8 4.8zM4 5.4 5.4 4l5 5L9 10.4zm10.6 9.2 1.4-1.4 3.2 3.2L21 14.6V20h-5.4l1.8-1.8z"/></svg>',
  star: '<svg viewBox="0 0 24 24"><path d="M12 3.5l2.6 5.6 6.1.7-4.5 4.2 1.2 6L12 17l-5.4 3 1.2-6-4.5-4.2 6.1-.7z"/></svg>',
};

function workRow(w, i, { showComposer = false, hidePianist = false } = {}) {
  const sub = [];
  if (showComposer) sub.push(esc(w.composer.short || w.composer.name));
  if (w.pianist && !hidePianist) sub.push(`played by <a class="roll" href="#/pianist/${w.pianist.slug}">${esc(w.pianist.name)}</a>`);
  if (w.roll) sub.push(esc(w.roll) + " roll");
  if (w.score) sub.push(`sheet music · <a href="#/score/${esc(w.id)}">open the score</a>`);
  return `<li class="work" data-id="${w.id}">
    <span class="num"><span class="n-text">${i + 1}</span><span class="eq"><i></i><i></i><i></i></span></span>
    <div><div class="title">${esc(w.title)}${w.movement ? ` <span class="sub">· ${esc(w.movement)}</span>` : ""}</div>
      ${sub.length ? `<div class="sub">${sub.join(" · ")}</div>` : ""}</div>
    <span class="dur">${w.duration ? mmss(w.duration) : ""}</span>
    <button class="star${piano.favourites.has(w.id) ? " on" : ""}" data-id="${w.id}" aria-label="Favourite">${icon.star}</button>
  </li>`;
}

function worksList(ws, opts) {
  return `<ol class="works">${ws.map((w, i) => workRow(w, i, opts)).join("")}</ol>`;
}

function bindWorks(ws) {
  view.querySelectorAll(".work").forEach(li => {
    li.onclick = e => {
      if (e.target.closest("a")) return;
      const btn = e.target.closest(".star");
      if (btn) return star(btn.dataset.id, btn);
      // Play from here to the end of the list, so the piano carries on.
      const i = ws.findIndex(w => w.id === li.dataset.id);
      play({ ids: ws.slice(i).map(w => w.id) });
    };
  });
  markPlaying();
}

function markPlaying() {
  const st = piano.state;
  view.querySelectorAll(".work").forEach(li => {
    const on = !!st && li.dataset.id === st.id;
    li.classList.toggle("playing", on);
    li.classList.toggle("paused", on && !st.playing);
  });
}

function actions(ws, args) {
  return `<div class="actions">
    <button class="btn primary" data-act="all">${icon.play} Play all</button>
    <button class="btn" data-act="shuffle">${icon.shuffle} Shuffle</button>
    <span class="note">${plural(ws.length, "piece")}${ws.some(w => w.duration) ? ` · ${totalTime(ws)}` : ""}</span>
  </div>`;
}
function bindActions(ws) {
  view.querySelectorAll("[data-act]").forEach(b => {
    b.onclick = () => play({ ids: ws.map(w => w.id), shuffle: b.dataset.act === "shuffle" });
  });
}

function portrait(kind, slug, name) {
  const p = (lib.people[kind] || {})[slug];
  if (p && p.image) return `<img class="portrait" src="${esc(p.image)}" alt="" loading="lazy" referrerpolicy="no-referrer">`;
  return `<div class="portrait none" aria-hidden="true">${esc((name || "?")[0])}</div>`;
}
function summary(kind, slug) {
  const p = (lib.people[kind] || {})[slug];
  return p && p.summary ? `<p class="lede">${esc(p.summary.length > 420 ? p.summary.slice(0, 420).replace(/\s\S*$/, "") + "…" : p.summary)}</p>` : "";
}

async function home() {
  const byEra = Object.fromEntries(ERAS.map(([k]) => [k, []]));
  for (const c of lib.composers) if (byEra[c.era]) byEra[c.era].push(c);
  const eraCol = ([k, name, span]) => {
    const cs = byEra[k].sort((a, b) => b.works.length - a.works.length || a.sort.localeCompare(b.sort)).slice(0, 12);
    return `<div class="era"><h3>${name}</h3><div class="span">${span}</div><ol>${cs.map((c, i) =>
      `<li class="${i < 3 ? "major" : ""}"><a href="#/composer/${c.slug}"><span class="who">${esc(c.short || c.name)}</span><span class="n">${c.works.length}</span></a></li>`).join("")}</ol></div>`;
  };
  const pianists = [...lib.pianists].sort((a, b) => b.works.length - a.works.length).slice(0, 24);
  view.innerHTML = `
    <div class="hero">
      <div>
        <p class="eyebrow">${lib.works.size} pieces · ${lib.composers.length} composers · ${lib.pianists.length} pianists</p>
        <h1>What shall the<br>piano <em>play?</em></h1>
      </div>
      <div class="actions"><button class="btn primary" id="surprise">${icon.shuffle} Surprise me</button></div>
    </div>
    <section id="shelves" hidden><div class="section-head"><h2>Collections</h2></div><div class="shelf"></div></section>
    <section><div class="section-head"><h2>Composers</h2><a href="#/composers">All, A–Z</a></div><div class="eras">${ERAS.map(eraCol).join("")}</div></section>
    <section><div class="section-head"><h2>Great pianists, on rolls</h2><a href="#/pianists">All pianists</a></div>
      <p class="note" style="margin:-8px 0 16px">Reproducing piano rolls: their own playing, recorded a century ago, on this piano tonight.</p>
      <div class="wall">${pianists.map(p => `<a class="chip" href="#/pianist/${p.slug}">${esc(p.name)}<span class="n">${p.works.length}</span></a>`).join("")}</div></section>`;
  $("#surprise").onclick = () => play({ all: true, shuffle: true });
  const r = piano.reachable ? await api("shelves") : null;
  if (r && r.collections && r.collections.length && location.hash.replace(/^#\/?/, "") === "") {
    const shelf = $("#shelves");
    shelf.hidden = false;
    $(".shelf", shelf).innerHTML = r.collections.map(c =>
      `<a class="card" href="#/collection/${c.slug}"><h3>${esc(c.name)}</h3><span class="count">${plural(c.count, "piece")}</span></a>`).join("");
  }
}

function composers() {
  const cs = [...lib.composers].filter(c => c.slug !== "unknown").sort((a, b) => fold(a.sort).localeCompare(fold(b.sort)));
  const letters = new Map();
  for (const c of cs) {
    const L = fold(c.sort)[0].toUpperCase();
    if (!letters.has(L)) letters.set(L, []);
    letters.get(L).push(c);
  }
  view.innerHTML = `<div class="hero"><div><p class="eyebrow">${cs.length} composers</p><h1>Composers</h1></div></div>
    <section><div class="az">${[...letters].map(([L, list]) => `<div class="letter"><h3>${L}</h3>${list.map(c =>
      `<a href="#/composer/${c.slug}"><span class="who">${esc(c.short && c.first ? `${c.short}, ${c.first}` : c.name)}</span><span class="meta">${dates(c.born, c.died)} · ${c.works.length}</span></a>`).join("")}</div>`).join("")}</div></section>`;
}

function composer(slug) {
  const c = lib.bySlug.get(slug);
  if (!c) return notFound();
  const ws = [...c.works].sort((a, b) => fold(a.title).localeCompare(fold(b.title), undefined, { numeric: true }));
  const era = ERAS.find(e => e[0] === c.era);
  view.innerHTML = `<div class="person">${portrait("composers", slug, c.short || c.name)}<div>
      <p class="eyebrow">Composer</p><h1>${esc(c.name)}</h1>
      <div class="dates">${dates(c.born, c.died)}${era ? `<b>${era[1]}</b>` : ""}</div>${summary("composers", slug)}
      ${actions(ws)}</div></div>
    <section>${worksList(ws)}</section>`;
  bindActions(ws);
  bindWorks(ws);
}

function pianists() {
  const ps = [...lib.pianists].sort((a, b) => fold(a.short || a.name).localeCompare(fold(b.short || b.name)));
  view.innerHTML = `<div class="hero"><div><p class="eyebrow">${ps.length} pianists, on piano rolls</p><h1>Pianists</h1>
      <p class="lede">Reproducing rolls recorded the playing itself: every note, its timing and its weight. These are the pianists, a century on.</p></div></div>
    <section><div class="az">${ps.map(p => `<a href="#/pianist/${p.slug}"><span class="who">${esc(p.name)}</span><span class="meta">${dates(p.born, p.died)} · ${p.works.length}</span></a>`).join("")}</div></section>`;
}

function pianist(slug) {
  const p = lib.pianistBySlug.get(slug);
  if (!p) return notFound();
  const ws = p.works.map(id => lib.works.get(id)).filter(Boolean);
  view.innerHTML = `<div class="person">${portrait("pianists", slug, p.short || p.name)}<div>
      <p class="eyebrow">Pianist, on rolls</p><h1>${esc(p.name)}</h1>
      <div class="dates">${dates(p.born, p.died)}</div>${summary("pianists", slug)}
      ${actions(ws)}</div></div>
    <section>${worksList(ws, { showComposer: true, hidePianist: true })}</section>`;
  bindActions(ws);
  bindWorks(ws);
}

async function listFromPiano(title, eyebrow, cmd, args, emptyText) {
  view.innerHTML = `<div class="hero"><div><p class="eyebrow">${esc(eyebrow)}</p><h1>${esc(title)}</h1></div></div><section><p class="empty">One moment…</p></section>`;
  if (!piano.reachable) {
    $("section", view).innerHTML = `<p class="empty">This comes from the piano, and it isn't connected just now.</p>`;
    return;
  }
  const r = await api(cmd, args);
  const ws = r ? r.works.map(w => lib.works.get(w.id)).filter(Boolean) : [];
  $("section", view).innerHTML = ws.length ? `${actions(ws)}<div style="margin-top:20px">${worksList(ws, { showComposer: true })}</div>` : `<p class="empty">${emptyText}</p>`;
  bindActions(ws);
  bindWorks(ws);
}

async function collection(slug) {
  const r = piano.reachable ? await api("shelves") : null;
  const c = r && r.collections.find(x => x.slug === slug);
  return listFromPiano(c ? c.name : "Collection", "Collection", "collection", { slug }, "Nothing here.");
}

function favourites() {
  return listFromPiano("Favourites", "Starred", "favourites", {}, "Nothing starred yet. Tap the ☆ beside any piece, or hold A on the panel.");
}

function search(q) {
  const f = fold(q).trim();
  if (!f) return home();
  const words = f.split(/\s+/);
  const hit = text => { const t = fold(text); return words.every(w => t.includes(w)); };
  const cs = lib.composers.filter(c => hit(`${c.name} ${c.short}`)).slice(0, 12);
  const ps = lib.pianists.filter(p => hit(p.name)).slice(0, 12);
  const ws = [...lib.works.values()].filter(w =>
    hit(`${w.title} ${w.movement || ""} ${w.composer.name} ${w.composer.short} ${w.pianist ? w.pianist.name : ""} ${w.roll || ""}`)).slice(0, 80);
  view.innerHTML = `<div class="hero"><div><p class="eyebrow">Search</p><h1>“${esc(q)}”</h1></div></div><div class="results">
    ${cs.length ? `<h2>Composers</h2><div class="wall">${cs.map(c => `<a class="chip" href="#/composer/${c.slug}">${esc(c.name)}<span class="n">${c.works.length}</span></a>`).join("")}</div>` : ""}
    ${ps.length ? `<h2>Pianists</h2><div class="wall">${ps.map(p => `<a class="chip" href="#/pianist/${p.slug}">${esc(p.name)}<span class="n">${p.works.length}</span></a>`).join("")}</div>` : ""}
    ${ws.length ? `<h2>Pieces</h2>${worksList(ws, { showComposer: true })}` : ""}
    ${!cs.length && !ps.length && !ws.length ? `<p class="empty">Nothing matches. Try a composer's name, or a word from a title.</p>` : ""}</div>`;
  bindWorks(ws);
}

// --- scores: sheet music the piano learns to play (pianod's scores.py; Zeus reads and performs it) ---
const SCORE_STATE = { queued: "Waiting", converting: "Interpreting…", ready: "Ready", failed: "Didn't work" };
let scoresTimer;

async function scores() {
  clearTimeout(scoresTimer);
  view.innerHTML = `<div class="hero"><div><p class="eyebrow">Sheet music</p><h1>The bookshelf</h1>
    <p class="lede">Printed music the piano can play: it reads the score and performs it, and the page follows
    along. Browse the shelves, search, or bring a score of your own.</p></div></div>
    <section class="scores">
      <div id="shelf-top" class="eras"></div>
      <form id="score-q" class="score-search" autocomplete="off">
        <input type="search" name="q" placeholder="A composer or a piece: “Satie Gymnopédie”, “Chopin nocturne”" aria-label="Search for a score">
        <button class="btn primary">Search</button>
      </form>
      <div id="score-results"></div>
      <h2 class="score-h">On the piano</h2>
      <div id="score-pipe"></div>
      <ol id="score-list" class="works"></ol>
      <details class="score-import"><summary>Import a score you already have</summary>
        <p class="note">A PDF or MusicXML file, say one you downloaded from IMSLP. Public domain only, please.</p>
        <form id="score-up" autocomplete="off">
          <input type="file" name="file" accept=".pdf,.xml,.musicxml,.mxl" required>
          <input type="text" name="title" placeholder="Title (optional)">
          <input type="text" name="composer" placeholder="Composer (optional)">
          <label class="score-layout">On the page
            <select name="layout" aria-label="What is printed on the page">
              <option value="piano">Piano alone</option>
              <option value="solo-with-piano">A voice or an instrument, with piano</option>
              <option value="">Something else, or not sure</option>
            </select></label>
          <button class="btn">Import</button>
        </form>
        ${firstDials()}
      </details>
    </section>`;
  if (!piano.reachable) {
    $("#score-list").outerHTML = `<p class="empty">Scores live on the piano, and it isn't connected just now.</p>`;
    return;
  }
  $("#score-q").onsubmit = async e => {
    e.preventDefault();
    const q = e.target.q.value.trim();
    if (!q) return;
    $("#score-results").innerHTML = `<p class="empty">Looking…</p>`;
    const r = await api("score_search", { q });
    showResults(r ? r.results : []);
  };
  $("#score-up").onsubmit = async e => {
    e.preventDefault();
    const f = e.target.file.files[0];
    if (!f) return;
    const data = await new Promise(res => { const rd = new FileReader(); rd.onload = () => res(rd.result.split(",")[1]); rd.readAsDataURL(f); });
    const r = await api("score_upload", { name: f.name, data_b64: data, title: e.target.title.value.trim() || undefined,
                                          composer: e.target.composer.value.trim() || undefined,
                                          layout: /\.pdf$/i.test(f.name) ? e.target.layout.value || undefined : undefined, ...firstAsk() });
    if (r) { toast(`“${r.score.title}” is in the queue`); e.target.reset(); refreshScores(); }
  };
  bindFirstDials(view);
  refreshScores();
  shelfTop();
}

// --- the bookshelf: the sources' catalogues as one set of shelves (pianod's shelf.py) ---
const SOURCE_NAMES = { openscore: "OpenScore", asap: "ASAP", mutopia: "Mutopia", imslp: "IMSLP", upload: "Yours" };

async function shelfTop() {
  const r = await api("shelf", { path: [] });
  const box = $("#shelf-top");
  if (!r || !box) return;
  box.innerHTML = r.nodes.length
    ? r.nodes.map(n => `<a class="era" href="#/shelf/${n.slug}"><span class="era-name">${esc(n.name)}</span>
        <span class="era-span">${esc(n.sub)}</span><span class="era-count">${plural(n.composers, "composer")} · ${plural(n.count, "score")}</span></a>`).join("")
    : `<p class="note">${r.sources.busy ? "Gathering the catalogues for the first time: a few minutes." : "The shelves are empty: the catalogues haven't been gathered yet."}</p>`;
  if (r.sources.busy) setTimeout(() => $("#shelf-top") && shelfTop(), 8000);
}

// One work on a shelf or in a search: take it onto the piano, open it if it's there, or go to its page.
function itemRow(r, i) {
  const act = r.have && r.have_state === "ready" ? `<a class="btn" href="#/score/${esc(r.have)}">Open</a>`
    : r.have && r.have_state === "failed" ? `<a class="btn" href="#/scores">Didn't work</a>`
    : r.have ? `<span class="badge learning">Interpreting…</span>`
    : r.auto ? `<button class="btn primary" data-add="${i}">Perform</button>`
    : `<a class="btn" href="${esc(r.page)}" target="_blank" rel="noopener">On ${esc(SOURCE_NAMES[r.source] || "its page")} ↗</a>`;
  return `<li class="work score" data-i="${i}">
    <span class="num"><span class="n-text">${esc(SOURCE_NAMES[r.source] || r.source)}</span></span>
    <div><div class="title">${esc(r.title)}</div>
      <div class="sub">${esc(r.composer)}${r.composer_dates ? ` (${esc(r.composer_dates)})` : ""}${r.detail ? ` · ${esc(r.detail)}` : ""}${
        r.auto && r.exact === false ? ` · <span title="This source has it as a printed page, which the piano reads: a bar may be misread">read from the page</span>` : ""}</div></div>
    <span class="dur">${act}</span></li>`;
}

// How far a performance departs from the page (Zeus's two dials), in words.
const dialWord = v => (v === 0 ? "as written" : v === 1 ? "as suits the music" : v < 1 ? "a little" : v <= 2 ? "more" : "much more");
const DIALS = [["timing", "Timing", "tempo bending: rubato, breathing between phrases"], ["dynamics", "Dynamics", "loud and soft shaped along the phrase"]];

// The same two dials for a score that has not been performed yet: set before Perform (or Import),
// they are how its first performance is asked for. Left in the middle, nothing is asked and Zeus
// chooses for the music. They stay as set while the shelves are browsed.
const first = { timing: 1, dynamics: 1, open: false };
const firstAsk = () => ({ ...(first.timing !== 1 ? { timing: first.timing } : {}), ...(first.dynamics !== 1 ? { dynamics: first.dynamics } : {}) });
function firstDials() {
  const shown = document.querySelector(".first-how");
  if (shown) first.open = shown.open;                // as it is on the page now (a redraw must not shut it)
  return `<details class="sheet-express first-how" ${first.open ? "open" : ""}><summary>How Perform should play it</summary>
    <p class="sheet-express-note">How far the playing departs from the page. In the middle is what suits the music; at the left it is played as written. You can change it afterwards on the score's own page.</p>
    ${DIALS.map(([k, name, what]) => `<label class="sheet-dial"><span>${name}</span><input type="range" data-first="${k}" min="0" max="3" step="0.25" value="${first[k]}" aria-label="${name} of the first performance: ${what}">
      <output data-first-out="${k}">${dialWord(first[k])}</output></label>`).join("")}</details>`;
}
function bindFirstDials(box) {
  const d = box.querySelector(".first-how");
  if (!d) return;
  d.ontoggle = () => { first.open = d.open; };
  d.querySelectorAll("[data-first]").forEach(i => (i.oninput = () => {
    first[i.dataset.first] = +i.value;
    d.querySelector(`[data-first-out="${i.dataset.first}"]`).textContent = dialWord(first[i.dataset.first]);
  }));
}

function bindItems(box, rs, again) {
  bindFirstDials(box);
  box.querySelectorAll("[data-add]").forEach(b => b.onclick = async () => {
    b.disabled = true;
    const r = await api("score_import", { item: rs[+b.dataset.add], ...firstAsk() });
    if (r) { toast(`“${r.score.title}” is being interpreted`); again(); }
    else b.disabled = false;
  });
}

async function shelf(path) {
  clearTimeout(scoresTimer);
  view.innerHTML = `<div class="hero"><div><p class="eyebrow" id="shelf-crumbs"><a href="#/scores">The bookshelf</a></p>
    <h1 id="shelf-title">…</h1><p class="lede" id="shelf-sub"></p></div></div><section id="shelf-body" class="scores"></section>`;
  if (!piano.reachable) { $("#shelf-title").textContent = "The bookshelf"; $("#shelf-sub").textContent = "The shelves are kept by the piano, and it isn't connected just now."; return; }
  const r = await api("shelf", { path });
  const body = $("#shelf-body");
  if (!body) return;
  if (!r) { $("#shelf-title").textContent = "Not on the shelves"; $("#shelf-sub").innerHTML = `<a href="#/scores" style="color:var(--brass)">Back to the bookshelf</a>`; return; }
  const here = r.path[r.path.length - 1];
  $("#shelf-crumbs").innerHTML = [`<a href="#/scores">The bookshelf</a>`, ...r.path.slice(0, -1).map((c, i) =>
    `<a href="#/shelf/${r.path.slice(0, i + 1).map(x => encodeURIComponent(x.slug)).join("/")}">${esc(c.name)}</a>`)].join(" › ");
  $("#shelf-title").textContent = here.name;
  $("#shelf-sub").textContent = [here.sub, r.nodes.length ? plural(r.nodes.length, r.path.length === 1 ? "composer" : "shelf", r.path.length === 1 ? "composers" : "shelves")
    : plural(r.items.length, "score")].filter(Boolean).join(" · ");
  const base = `#/shelf/${r.path.map(x => encodeURIComponent(x.slug)).join("/")}`;
  if (r.nodes.length) {
    body.innerHTML = `<div class="wall">${r.nodes.map(n => `<a class="chip" href="${base}/${encodeURIComponent(n.slug)}">${esc(n.name)}${
      n.sub ? ` <span class="n">${esc(n.sub)}</span>` : ""}<span class="n">${n.count}</span></a>`).join("")}</div>`;
    return;
  }
  // the works, under the set they belong to when the source says ("Schwanengesang", "Op. 10")
  let html = r.items.some(it => it.auto && !it.have) ? firstDials() : "", set = null;
  r.items.forEach((it, i) => {
    if ((it.detail || "") !== set) { html += `${set === null ? "" : "</ol>"}${it.detail ? `<h2 class="score-h">${esc(it.detail)}</h2>` : ""}<ol class="works score-results">`; set = it.detail || ""; }
    html += itemRow({ ...it, detail: "", composer_dates: "" }, i);
  });
  body.innerHTML = html + (r.items.length ? "</ol>" : `<p class="empty">Nothing on this shelf.</p>`);
  bindItems(body, r.items, () => shelf(path));
  if (r.items.some(i => i.have && i.have_state !== "ready" && i.have_state !== "failed"))   // one is being learnt: look again
    scoresTimer = setTimeout(() => location.hash.startsWith("#/shelf") && shelf(path), 3000);
}

function showResults(rs) {
  const box = $("#score-results");
  if (!box) return;
  if (!rs.length) { box.innerHTML = `<p class="empty">Nothing found. Try a composer's surname, or fewer words.</p>`; return; }
  box.innerHTML = `<ol class="works score-results">${rs.map(itemRow).join("")}</ol>
  ${rs.some(r => !r.auto) ? `<p class="note">IMSLP doesn't let programs download its files: open the page, download a PDF
  of a public-domain edition, and import it below.</p>` : ""}`;
  bindItems(box, rs, refreshScores);
}

async function refreshScores() {
  clearTimeout(scoresTimer);
  const list = $("#score-list");
  if (!list) return;
  const r = await api("scores");
  if (!r || !$("#score-list")) return;
  $("#score-pipe").innerHTML = r.pipeline ? "" :
    `<p class="note">The piano can't reach the reading-and-performing service yet, so new scores wait in line.</p>`;
  const ss = r.scores;
  mergeScores(ss);
  list.innerHTML = ss.length ? ss.map((s, i) => `<li class="work score state-${s.state}" data-id="${esc(s.id)}">
    <span class="num"><span class="n-text">${i + 1}</span><span class="eq"><i></i><i></i><i></i></span></span>
    <div><div class="title">${s.state === "ready" && s.sheet ? `<a href="#/score/${esc(s.id)}">${esc(s.title)}</a>` : esc(s.title)}</div>
      <div class="sub">${esc(s.composer)} · <span class="badge">${SCORE_STATE[s.state] || esc(s.state)}</span>
      ${s.state === "ready" && s.sheet ? ` · <a href="#/score/${esc(s.id)}">open the score</a>` : ""}
      ${s.warning ? ` · ${esc(s.warning)}` : ""}${s.state === "failed" && s.error ? `<br>${linkify(s.error)}` : ""}
      ${(s.reading && (s.reading.notes || []).length) || (s.warnings || []).length ? `<details class="read-notes"><summary>${s.reading && (s.reading.notes || []).length ? "What the reader said of its reading" : "How it was played"}</summary>
        ${s.reading && (s.reading.notes || []).length ? `<ul>${s.reading.notes.map(n => `<li>${esc(n)}</li>`).join("")}</ul>` : ""}
        ${(s.warnings || []).length ? `${s.reading && (s.reading.notes || []).length ? `<p class="read-head">How it was played</p>` : ""}<ul>${s.warnings.map(n => `<li>${esc(n)}</li>`).join("")}</ul>` : ""}</details>` : ""}
      ${s.state === "failed" && !s.piano_parts && (s.parts || []).length > 1 ? `<br><span class="part-pick">The piano plays: ${s.parts.map(p =>
        `<button class="chip" data-part="${esc(p.id)}" data-score="${esc(s.id)}">${esc(p.name || p.id)}</button>`).join("")}
        <button class="chip" data-part="*" data-score="${esc(s.id)}">all of them</button></span>` : ""}</div></div>
    <span class="dur">${s.state === "ready" ? mmss(s.duration) : s.state === "failed"
      ? `<button class="btn" data-retry="${esc(s.id)}">Try again</button>` : ""}</span>
    ${s.state === "ready" && s.input && s.input !== "mid" && s.source !== "saxy" ? `<button class="star rm" data-refresh="${esc(s.id)}" aria-label="Perform it again" title="Have it performed again">↻</button>` : ""}
    <button class="star rm" data-rm="${esc(s.id)}" aria-label="Remove">×</button>
  </li>`).join("") : `<p class="empty">None yet. Search above, or import a file.</p>`;
  list.querySelectorAll(".work.state-ready").forEach(li => li.onclick = e => {
    if (!e.target.closest("button, a")) play({ ids: [li.dataset.id] });
  });
  list.querySelectorAll("[data-refresh]").forEach(b => b.onclick = async () => {
    if (await api("score_refresh", { id: b.dataset.refresh })) { toast("Performing it again"); refreshScores(); }
  });
  list.querySelectorAll("[data-part]").forEach(b => b.onclick = async () => {
    const s = ss.find(x => x.id === b.dataset.score);
    const parts = b.dataset.part === "*" ? s.parts.map(p => p.id) : [b.dataset.part];
    if (await api("score_refresh", { id: s.id, piano_parts: parts })) refreshScores();
  });
  list.querySelectorAll("[data-retry]").forEach(b => b.onclick = async () => { await api("score_retry", { id: b.dataset.retry }); refreshScores(); });
  list.querySelectorAll("[data-rm]").forEach(b => b.onclick = async () => {
    if (confirm("Remove this score from the piano?")) { await api("score_remove", { id: b.dataset.rm }); refreshScores(); }
  });
  markPlaying();
  if (ss.some(s => s.state === "queued" || s.state === "converting" || s.refresh || s.again)) scoresTimer = setTimeout(refreshScores, 5000);
}

const linkify = t => esc(t).replace(/https:\/\/[^\s<]+/g, u => `<a href="${u}" target="_blank" rel="noopener">${u}</a>`);

function notFound() {
  view.innerHTML = `<div class="hero"><div><h1>Not here</h1><p class="lede">That page isn't in the library. <a href="#/" style="color:var(--brass)">Back to the start</a>.</p></div></div>`;
}

// --- the score page ----------------------------------------------------------------------------
// A score on the music desk: the printed page, drawn in the browser, following the piano as it plays.
//
// pianod holds the score (MusicXML) and Zeus's performance of it: where every bar starts and, for every
// note played, which printed note it is. The page is engraved here by Verovio (vendor/, LGPL: ordinary
// code, no model) and lit from pianod's clock. Key, speed and which hands play are the piano's own
// settings for the piece (pianod's transpose / speed / hands), so the page and the strings always agree.

const sheet = (() => {
  let tk = null, loading = null;            // the engraver, once
  let cur = null;                           // {id, data, perf, want: {transpose, speed, hands}, ...} for the open page
  let raf = 0;

  function engraver() {
    if (tk) return Promise.resolve(tk);
    if (!loading) loading = new Promise((resolve, reject) => {
      const s = document.createElement("script");
      s.src = "vendor/verovio-toolkit-wasm.js";
      s.onerror = () => { loading = null; reject(new Error("the engraver didn't load")); };
      s.onload = () => {
        const started = Date.now();
        (function ready() {                  // its WebAssembly finishes loading a moment after the script
          try { tk = new verovio.toolkit(); resolve(tk); }
          catch (e) { Date.now() - started > 20000 ? reject(e) : setTimeout(ready, 60); }
        })();
      };
      document.head.append(s);
    });
    return loading;
  }

  const HAND = { 1: "Right hand", 2: "Left hand" };
  const handName = h => HAND[h] || `Staff ${h}`;
  const loaded = () => !!(cur && piano.state && piano.state.id === cur.id);
  // What the controls show: the piano's own settings while this score is in the player, else what
  // was chosen here for when it starts.
  const now = () => {
    const st = piano.state;
    return loaded()
      ? { transpose: st.transpose || 0, speed: st.speed || 1, hands: st.playing_hands && st.playing_hands.length ? st.playing_hands : cur.want.hands }
      : cur.want;
  };

  // Are the dials where the performance the page has was made? (Never asked is the same as 1: the norm.)
  const asPlayed = () => cur.dials.timing === (cur.data.timing ?? 1) && cur.dials.dynamics === (cur.data.dynamics ?? 1);

  function keyText(n) {
    return n === 0 ? "As written" : `${Math.abs(n)} half step${Math.abs(n) === 1 ? "" : "s"} ${n > 0 ? "up" : "down"}`;
  }

  async function open(id) {
    cancelAnimationFrame(raf);
    cur = null;
    view.innerHTML = `<div class="hero"><div><p class="eyebrow"><a href="#/scores">Scores</a></p><h1 id="sheet-title">…</h1>
      <p class="lede" id="sheet-sub">Fetching the score from the piano…</p></div></div>
      <section class="sheet-wrap"><div id="sheet-controls" class="sheet-controls"></div>
      <div id="sheet-paper" class="sheet-paper" aria-label="The score"><p class="sheet-wait">Setting the type…</p></div></section>`;
    if (!piano.reachable) { $("#sheet-sub").textContent = "Scores live on the piano, and it isn't connected just now."; $("#sheet-paper").innerHTML = ""; return; }
    const data = await api("score_sheet", { id });
    if (!data || !$("#sheet-paper")) { if ($("#sheet-paper")) { $("#sheet-sub").textContent = "This score can't be shown."; $("#sheet-paper").innerHTML = ""; } return; }
    const perf = data.performance;
    cur = { id, data, perf, want: { transpose: 0, speed: 1, hands: perf ? perf.hands.slice() : [] }, drawn: null,
            bars: [], els: new Map(), lit: new Set(), bar: -1, follow: true, edit: false, marks: new Map(),
            dials: { timing: data.timing ?? 1, dynamics: data.dynamics ?? 1 }, expressOpen: false, performing: false };
    $("#sheet-title").textContent = data.title;
    $("#sheet-sub").textContent = [data.composer, perf && perf.style === "literal" ? "played exactly as written" : perf ? "played with expression" : null,
      perf && perf.tempo ? `${Math.round(perf.tempo)} beats a minute` : null].filter(Boolean).join(" · ");
    controls();
    await draw();
    frame();
  }

  function controls() {
    const box = $("#sheet-controls");
    if (!box || !cur) return;
    const shown = $("#sheet-express");
    if (shown) cur.expressOpen = shown.open;         // as it is on the page now: a redraw (the piano's state changing) must not shut it
    const s = now(), st = piano.state || {}, playing = loaded() && st.playing;
    const hands = cur.perf ? cur.perf.hands : [];
    const pct = Math.round(s.speed * 100);
    box.innerHTML = `
      <button class="btn primary" id="sheet-play" aria-pressed="${playing}">${playing ? "Pause" : loaded() && st.pos > 0 ? "Carry on" : "Play on " + targets.where()}</button>
      ${hands.length ? `<div class="sheet-group" role="group" aria-label="The piano plays">
        <span class="sheet-label">The piano plays</span>
        ${hands.map(h => `<button class="chip hand" data-hand="${h}" aria-pressed="${s.hands.includes(h)}">${handName(h)}</button>`).join("")}
      </div>` : ""}
      <div class="sheet-group" role="group" aria-label="Key">
        <span class="sheet-label">Key</span>
        <button class="chip step" id="key-down" aria-label="A half step lower" ${s.transpose <= -12 ? "disabled" : ""}>−</button>
        <span class="sheet-value" id="key-value">${keyText(s.transpose)}</span>
        <button class="chip step" id="key-up" aria-label="A half step higher" ${s.transpose >= 12 ? "disabled" : ""}>+</button>
      </div>
      <div class="sheet-group" role="group" aria-label="Speed">
        <span class="sheet-label">Speed</span>
        <button class="chip step" id="speed-down" aria-label="Slower" ${pct <= 25 ? "disabled" : ""}>−</button>
        <span class="sheet-value" id="speed-value">${pct === 100 ? "As written" : pct + "%"}</span>
        <button class="chip step" id="speed-up" aria-label="Faster" ${pct >= 200 ? "disabled" : ""}>+</button>
      </div>
      <label class="sheet-group sheet-follow"><input type="checkbox" id="sheet-follow" ${cur.follow ? "checked" : ""}> Turn the pages</label>
      ${cur.data.correctable ? `<button class="chip edit" id="sheet-edit" aria-pressed="${cur.edit}">Correct a bar</button>` : ""}
      ${cur.edit ? `<p class="sheet-edit-note" id="sheet-edit-note">${doubtLine()} Choose a bar on the page to retype it.</p>` : ""}
      ${cur.data.ours && cur.perf ? `<details class="sheet-express" id="sheet-express" ${cur.expressOpen ? "open" : ""}><summary>How it is played</summary>
        <p class="sheet-express-note">How far the playing departs from the page. In the middle is what suits this music; at the left it is played as written.</p>
        ${DIALS.map(([k, name, what]) =>
          `<label class="sheet-dial"><span>${name}</span><input type="range" id="dial-${k}" min="0" max="3" step="0.25" value="${cur.dials[k]}" aria-label="${name}: ${what}">
             <output id="dial-${k}-out">${dialWord(cur.dials[k])}</output></label>`).join("")}
        <button class="btn" id="sheet-reperform" ${cur.performing || asPlayed() ? "disabled" : ""}>${cur.performing ? "Interpreting…" : "Play it this way"}</button>
        ${(cur.data.warnings || []).length ? `<ul class="sheet-said">${cur.data.warnings.map(w => `<li>${esc(w)}</li>`).join("")}</ul>` : ""}
      </details>` : ""}`;
    const ex = $("#sheet-express");
    if (ex) {
      ex.ontoggle = () => { cur.expressOpen = ex.open; };
      for (const k of ["timing", "dynamics"]) $(`#dial-${k}`).oninput = e => {
        cur.dials[k] = +e.target.value;
        $(`#dial-${k}-out`).textContent = dialWord(cur.dials[k]);
        $("#sheet-reperform").disabled = cur.performing || asPlayed();      // nothing to ask for while the dials say what it already is
      };
      $("#sheet-reperform").onclick = async () => {
        const mine = cur;
        if (!(await api("score_refresh", { id: cur.id, timing: cur.dials.timing, dynamics: cur.dials.dynamics }))) return;
        toast("Zeus is interpreting it again");
        cur.performing = true; controls();
        await relearn(mine);
        if (cur === mine) { cur.performing = false; controls(); }
      };
    }
    if ($("#sheet-edit")) $("#sheet-edit").onclick = () => { cur.edit = !cur.edit; controls(); doubts(); };
    $("#sheet-play").onclick = () => {
      if (loaded()) return api("toggle");
      const w = cur.want, args = { ids: [cur.id] };
      if (w.transpose) args.transpose = w.transpose;
      if (w.speed !== 1) args.speed = w.speed;
      if (hands.length && w.hands.length !== hands.length) args.hands = w.hands;
      play(args);
    };
    box.querySelectorAll(".hand").forEach(b => (b.onclick = () => {
      const h = +b.dataset.hand, on = now().hands;
      const next = on.includes(h) ? on.filter(x => x !== h) : [...on, h].sort();
      if (!next.length) return toast("The piano keeps at least one hand");
      set({ hands: next });
    }));
    $("#key-down").onclick = () => set({ transpose: now().transpose - 1 });
    $("#key-up").onclick = () => set({ transpose: now().transpose + 1 });
    $("#speed-down").onclick = () => set({ speed: Math.max(0.25, Math.round(now().speed * 100 - 10) / 100) });
    $("#speed-up").onclick = () => set({ speed: Math.min(2, Math.round(now().speed * 100 + 10) / 100) });
    $("#sheet-follow").onchange = e => { cur.follow = e.target.checked; };
  }

  // A setting changed here: the piano's at once if this score is in the player, else kept for Play.
  async function set(change) {
    Object.assign(cur.want, change);
    if (loaded()) {
      const st = piano.state;
      if ("transpose" in change && await api("transpose", { semitones: change.transpose })) st.transpose = change.transpose;
      if ("speed" in change && await api("speed", { x: change.speed })) st.speed = change.speed;
      if ("hands" in change && await api("hands", { play: change.hands })) st.playing_hands = change.hands;
    }
    if (!cur) return;
    controls();
    if ("transpose" in change) await draw();
    if ("hands" in change) shade();
  }

  // Engrave the score in the key now chosen, as one tall page the width of the desk.
  async function draw() {
    const paper = $("#sheet-paper");
    if (!paper || !cur) return;
    const mine = cur, key = now().transpose, width = Math.max(320, paper.clientWidth - 32);
    if (cur.drawn && cur.drawn.key === key && cur.drawn.width === width) return;
    let v;
    try { v = await engraver(); } catch { paper.innerHTML = `<p class="sheet-wait">The score can't be drawn in this browser.</p>`; return; }
    if (cur !== mine) return;
    const scale = width < 700 ? 34 : 42;
    v.setOptions({ scale, pageWidth: Math.round((width * 100) / scale), pageHeight: 60000, adjustPageHeight: true,
                   breaks: "auto", header: "none", footer: "none", transpose: key ? String(key) : "",
                   svgViewBox: true, svgAdditionalAttribute: ["measure@n", "staff@n"] });
    // (a hairpin with no end is not drawn: scoretidy.js)
    if (!v.loadData(tidyRestated(tidyHairpins(cur.data.musicxml).xml).xml)) { paper.innerHTML = `<p class="sheet-wait">This score can't be drawn.</p>`; return; }
    const pages = v.getPageCount();
    let svg = "";
    for (let p = 1; p <= pages; p++) svg += `<div class="sheet-page">${v.renderToSVG(p)}</div>`;
    paper.innerHTML = svg + `<div id="sheet-bar" class="sheet-bar" hidden></div>`;
    cur.drawn = { key, width };
    // the printed bars by their number, in the order they are printed (a repeat plays one twice)
    cur.printed = new Map();
    paper.querySelectorAll("g.measure").forEach(m => { const n = m.dataset.n; if (n != null && !cur.printed.has(n)) cur.printed.set(n, m); });
    // a click anywhere in a bar goes there (the bar's own shapes are mostly empty space, so the
    // paper takes the click and finds the bar under it)
    paper.onclick = e => {
      for (const m of paper.querySelectorAll("g.measure")) {
        const r = m.getBoundingClientRect();
        if (e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top - 6 && e.clientY <= r.bottom + 6) {
          return cur.edit ? pencil(partAt(m, e.clientY), m.dataset.n) : seekTo(m.dataset.n);
        }
      }
    };
    cur.els.clear(); cur.lit.clear(); cur.bar = -1; cur.marks = new Map();
    shade();
    doubts();
  }

  // The hand the piano leaves out is drawn lighter: those notes are the player's own.
  function shade() {
    const paper = $("#sheet-paper");
    if (!paper || !cur || !cur.perf) return;
    const on = now().hands, all = cur.perf.hands;
    // (a hand is numbered within the piano part; a staff on the page from the top, past any voice or violin above)
    const above = staffBefore(cur.data.parts, cur.data.piano_parts);
    paper.querySelectorAll("g.staff").forEach(s => {
      const hand = +s.dataset.n - above;
      s.classList.toggle("yours", all.length > 0 && all.includes(hand) && !on.includes(hand));
    });
  }

  // --- correcting a bar ---------------------------------------------------------------------
  // A page Zeus read can have a bar wrong. With "Correct a bar" on, the bars the reader doubted are
  // outlined and a bar opens for retyping instead of playing from it. The editing is Saxy's barpencil
  // behind pianod (score_bar, score_bar_preview, score_bar_write); this is only its face here.
  const doubted = () => {
    const done = new Set((cur.data.edited || []).map(e => e.join("\n")));
    return ((cur.data.reading || {}).doubtful || []).filter(d => !done.has(d.join("\n")));
  };
  function doubtLine() {
    if (!cur.data.reading) return "";
    const n = doubted().length;
    return n === 0 ? "No bars are in doubt." : n === 1 ? "1 bar was hard to read (outlined)." : `${n} bars were hard to read (outlined).`;
  }
  function doubts() {
    const paper = $("#sheet-paper");
    if (!paper || !cur || !cur.printed) return;
    paper.querySelectorAll(".sheet-doubt").forEach(d => d.remove());
    if (!cur.edit) return;
    const p = paper.getBoundingClientRect();
    for (const [part, n] of doubted()) {
      const g = cur.printed.get(String(n));
      if (!g) continue;
      const r = g.getBoundingClientRect(), d = document.createElement("div");
      d.className = "sheet-doubt"; d.dataset.n = String(n); d.dataset.part = part;
      d.style.cssText = `left:${r.left - p.left}px;top:${r.top - p.top - 6}px;width:${r.width}px;height:${r.height + 12}px`;
      paper.append(d);
    }
  }
  // Which part a click in a bar is on: the nearest staff, and the part that staff belongs to.
  function partAt(measure, y) {
    const parts = cur.data.parts || [];
    let best = null, gap = Infinity;
    measure.querySelectorAll("g.staff").forEach(s => {
      const r = s.getBoundingClientRect(), d = Math.abs((r.top + r.bottom) / 2 - y);
      if (d < gap) { gap = d; best = +s.dataset.n; }
    });
    let first = 1;
    for (const p of parts) { if (best && best < first + (p.staves || 1)) return p.id; first += p.staves || 1; }
    return (cur.data.piano_parts || [])[0] || (parts[0] || {}).id;
  }

  let tk2 = null;                              // a second engraver, for the one bar in the editor
  async function engraveBar(box, musicxml) {
    try {
      await engraver();
      tk2 = tk2 || new verovio.toolkit();
      tk2.setOptions({ scale: 55, pageWidth: 1100, pageHeight: 60000, adjustPageHeight: true, adjustPageWidth: true, header: "none", footer: "none", svgViewBox: true });
      if (!tk2.loadData(musicxml)) throw new Error("not drawn");
      box.innerHTML = tk2.renderToSVG(1);
    } catch { box.innerHTML = `<p class="pencil-quiet">The bar could not be drawn.</p>`; }
  }

  const LOSES = { lyrics: "words" };          // barpencil's own words (slurs, grace notes, fermatas…) are shown as they are
  async function pencil(part, n) {
    if (!cur || !part || document.querySelector("dialog.pencil")) return;
    const mine = cur, id = cur.id;
    const bar = await ask("score_bar", { id, part, n: String(n) });
    if (cur !== mine) return;
    if (!bar.ok) return toast(bar.code === "bar_unwritable" ? `Bar ${n} can’t be retyped here yet: ${bar.error}` : bar.error || "That didn't work", true);
    const info = (cur.data.parts || []).find(p => p.id === part) || {};
    const label = i => bar.staves.length === 2 ? handName(i + 1) : bar.staves.length === 1 ? "The bar" : `Staff ${i + 1}`;
    const voices = (bar.loses || []).filter(l => l.what === "voice");
    const lost = (bar.loses || []).filter(l => l.what !== "voice").map(l => LOSES[l.what] || l.what);
    const pr = bar.print && ((cur.data.reading || {}).kept || []).includes(bar.print.page) ? bar.print : null;
    const dlg = document.createElement("dialog");
    dlg.className = "pencil";
    dlg.setAttribute("aria-labelledby", "pencil-title");
    dlg.innerHTML = `<form method="dialog" class="pencil-form">
      <h2 id="pencil-title">Bar ${esc(String(n))}${info.name && (cur.data.parts || []).length > 1 ? ` · ${esc(info.name)}` : ""}</h2>
      ${pr ? `<figure id="pencil-print"><figcaption>As printed</figcaption><div class="pencil-crop"><img alt="Bar ${esc(String(n))} on the printed page" src="api/score_page/${encodeURIComponent(id)}/${pr.page}.png"></div></figure>` : ""}
      <figure><figcaption id="pencil-read-cap">As read</figcaption><div id="pencil-read" class="pencil-read"></div></figure>
      ${typeof bar.barBeats === "number" ? `<p id="pencil-length" class="pencil-warn">As read, this bar is ${esc(beatsGlyph(bar.barBeats))} ${bar.barBeats === 1 ? "beat" : "beats"} long where the time signature has ${esc(String(bar.meter).split("/")[0])}. ${bar.barBeats < Number(String(bar.meter).split("/")[0]) ? "That is right for a pickup or a bar cut short by a repeat; if the print shows a full bar, type it out in full." : "A bar can’t be longer than its time signature: retype it as printed."}</p>` : ""}
      ${bar.print && bar.print.flags.length ? `<p id="pencil-why" class="pencil-quiet">Why it was doubted: ${esc(bar.print.flags.join("; "))}.</p>` : ""}
      ${voices.length ? `<p id="pencil-loses" class="pencil-warn">This bar has more than one voice on a staff. Retyping it here would delete the others, so it can’t be corrected here yet.</p>`
        : lost.length ? `<p id="pencil-loses" class="pencil-warn">Applying keeps the notes you type and the bar’s dynamics and pedal marks, but drops its ${esc(lost.join(", "))}.</p>` : ""}
      ${bar.staves.map((t, i) => `<label class="pencil-staff"><span>${label(i)}</span>
        <input type="text" id="pencil-staff-${i + 1}" value="${esc(t)}" autocomplete="off" autocapitalize="off" spellcheck="false" ${voices.length ? "disabled" : ""}>
        <small id="pencil-beats-${i + 1}">${esc(beatsLine(t, bar.meter))}</small></label>`).join("")}
      <p class="pencil-quiet pencil-hint">Notes as C4 Db5 F#3, a rest as r, a chord as [C4 E4 G4]; the length after a slash: /w /h /q /e /s /t, a dot or two. A tie: ~ on the end of the note that is held on (G4/q~ G4/e). A slur: ( on the end of the note where it begins and ) on the note where it ends (G4/q( F#4/e G4/e)); one left open is closed in a later bar. A triplet's length ends in 3 (three /e3 fill a quarter). A second voice on the staff goes after a |, and s is a silent space (s/h: half a bar of nothing before a voice comes in).</p>
      <p id="pencil-error" class="pencil-error" role="alert"></p>
      <div class="pencil-actions"><button type="button" class="btn" id="pencil-cancel">Cancel</button>
        <button type="button" class="btn primary" id="pencil-apply" ${voices.length ? "disabled" : ""}>Apply</button></div></form>`;
    document.body.append(dlg);
    const q = sel => dlg.querySelector(sel), fields = [...dlg.querySelectorAll(".pencil-staff input")];
    const typed = () => fields.map(f => f.value.trim());
    dlg.addEventListener("close", () => dlg.remove());
    q("#pencil-cancel").onclick = () => dlg.close();
    if (pr) {                                   // the page scaled and moved so the frame shows the bar, with a margin
      const img = q("#pencil-print img"), [x, y, w, h] = pr.bbox, mx = w * 0.06, my = h * 0.18;
      img.onload = () => {
        const X = Math.max(0, x - mx), Y = Math.max(0, y - my), W = Math.min(img.naturalWidth - X, w + 2 * mx), H = Math.min(img.naturalHeight - Y, h + 2 * my);
        q(".pencil-crop").style.aspectRatio = `${W} / ${H}`;
        img.style.cssText = `width:${(img.naturalWidth / W) * 100}%;left:${(-X / W) * 100}%;top:${(-Y / H) * 100}%`;
      };
      img.onerror = () => q("#pencil-print").remove();
    }
    engraveBar(q("#pencil-read"), bar.musicxml);
    let timer = 0, turn = 0, drawn = false;
    fields.forEach((f, i) => (f.oninput = () => {
      q(`#pencil-beats-${i + 1}`).textContent = beatsLine(f.value, bar.meter);
      clearTimeout(timer);
      timer = setTimeout(async () => {          // the bar as typed, drawn; a line that doesn't add up says why
        const mineTurn = ++turn, r = await ask("score_bar_preview", { id, part, n: String(n), staves: typed() });
        if (mineTurn !== turn || !dlg.isConnected) return;
        q("#pencil-error").textContent = r.ok ? "" : r.error || "That didn't work";
        // (a line that can't be written is not drawn: the picture says which bar it still shows)
        if (r.ok) { drawn = true; q("#pencil-read-cap").textContent = "As you type it"; engraveBar(q("#pencil-read"), r.musicxml); }
        else q("#pencil-read-cap").textContent = (drawn ? "As you last typed it" : "As read") + " · what you have typed can’t be drawn yet (see below)";
      }, 300);
    }));
    q("#pencil-apply").onclick = async () => {
      clearTimeout(timer); turn++;
      q("#pencil-apply").disabled = true;
      const r = await ask("score_bar_write", { id, part, n: String(n), staves: typed() });
      if (!dlg.isConnected) return;
      q("#pencil-apply").disabled = false;
      if (!r.ok) { q("#pencil-error").textContent = r.error || "That didn't work"; return; }
      dlg.close();
      toast("The bar now reads as you typed. The piano is learning it again.");
      relearn(mine);
    };
    dlg.showModal();
    (fields[0] || q("#pencil-cancel")).focus();
  }

  // After a correction the piano performs the score again; when it has, show the new page.
  async function relearn(mine) {
    const before = mine.data.performed, end = Date.now() + 120000;
    while (cur === mine && Date.now() < end) {
      const data = await ask("score_sheet", { id: mine.id });
      if (cur !== mine) return;
      if (data.ok && data.performed !== before) {
        Object.assign(cur, { data, perf: data.performance, drawn: null });
        controls();
        await draw();
        return;
      }
      await new Promise(r => setTimeout(r, 1000));
    }
  }

  function seekTo(n) {
    if (!cur || !cur.perf || !loaded()) return;
    const i = cur.perf.measures.findIndex(m => String(m) === String(n));
    if (i >= 0) api("seek", { t: cur.perf.barsMs[i] / 1000 + 0.001 });
  }

  const el = id => {
    if (!cur.els.has(id)) cur.els.set(id, document.getElementById(id));
    return cur.els.get(id);
  };

  // Every frame: which bar the piano is in, and which printed notes are sounding.
  function frame() {
    raf = requestAnimationFrame(frame);
    const paper = $("#sheet-paper");
    if (!paper) { cancelAnimationFrame(raf); cur = null; return; }
    if (!cur || !cur.perf || !cur.drawn) return;
    const bar = $("#sheet-bar");
    if (!loaded()) {
      if (cur.lit.size || cur.bar !== -1) { cur.lit.forEach(id => el(id) && el(id).classList.remove("sounding")); cur.lit.clear(); cur.bar = -1; bar.hidden = true; paper.dataset.bar = ""; }
      return;
    }
    const ms = position() * 1000, perf = cur.perf, bars = perf.barsMs;
    // the bar: the last bar line at or before now
    let lo = 0, hi = bars.length - 2;
    while (lo < hi) { const mid = (lo + hi + 1) >> 1; bars[mid] <= ms ? (lo = mid) : (hi = mid - 1); }
    const g = cur.printed.get(String(perf.measures[lo]));
    if (g) {
      const r = g.getBoundingClientRect(), p = paper.getBoundingClientRect();
      const frac = across(lo, ms, g, r);
      bar.hidden = false;
      bar.style.cssText = `left:${r.left - p.left}px;top:${r.top - p.top - 6}px;width:${r.width}px;height:${r.height + 12}px;--at:${(frac * 100).toFixed(1)}%`;
      if (lo !== cur.bar) {
        cur.bar = lo;
        paper.dataset.bar = String(perf.measures[lo]);
        if (cur.follow && piano.state.playing && (r.top < 90 || r.bottom > window.innerHeight - 170)) {
          window.scrollTo({ top: window.scrollY + r.top - window.innerHeight * 0.28, behavior: "smooth" });
        }
      }
    }
    // the notes: every performed note whose time holds now, by its printed note (and the notes tied on)
    const notes = perf.notes, sounding = new Set();
    lo = 0; hi = notes.length;
    while (lo < hi) { const mid = (lo + hi) >> 1; notes[mid][0] <= ms ? (lo = mid + 1) : (hi = mid); }
    for (let i = lo - 1; i >= 0 && i > lo - 400; i--) {
      const n = notes[i];
      if (n[1] <= ms || !n[5]) continue;
      sounding.add(n[5]);
      if (n[6]) n[6].forEach(t => sounding.add(t));
    }
    for (const id of cur.lit) if (!sounding.has(id)) { const e = el(id); if (e) e.classList.remove("sounding"); cur.lit.delete(id); }
    for (const id of sounding) if (!cur.lit.has(id)) { const e = el(id); if (e) e.classList.add("sounding"); cur.lit.add(id); }
  }

  // How far across its bar the playing is, as a share of the bar's width: by where the printed notes
  // are, not by the clock alone. A bar at the start of a line begins with the clef, the key and the
  // time signature, and a line drawn by time alone runs through those while the first note sounds.
  // So each moment a note is struck is tied to where that note is printed, and the line moves from
  // one to the next (and from the last to the bar line).
  function across(lo, ms, g, r) {
    const perf = cur.perf, bars = perf.barsMs;
    let marks = cur.marks.get(lo);
    if (!marks) {
      const at = new Map();                          // time a note is struck -> the leftmost notehead struck then
      for (const n of perf.notes) {
        if (n[4] !== lo || !n[5]) continue;
        const e = el(n[5]);
        if (!e || !g.contains(e)) continue;
        const head = e.querySelector(".notehead") || e;
        const x = (head.getBoundingClientRect().left - r.left) / Math.max(1, r.width);
        if (!at.has(n[0]) || x < at.get(n[0])) at.set(n[0], x);
      }
      marks = [...at.entries()].sort((a, b) => a[0] - b[0]);
      let far = 0;
      for (const m of marks) { m[1] = Math.max(far, Math.min(1, Math.max(0, m[1]))); far = m[1]; }   // never backwards
      if (marks.length) {
        if (marks[0][0] > bars[lo]) marks.unshift([bars[lo], marks[0][1]]);     // until the first note: waiting at it
        marks.push([bars[lo + 1], 1]);
      }
      cur.marks.set(lo, marks);
    }
    if (!marks.length) return Math.max(0, Math.min(1, (ms - bars[lo]) / Math.max(1, bars[lo + 1] - bars[lo])));
    if (ms <= marks[0][0]) return marks[0][1];
    for (let i = 1; i < marks.length; i++) {
      if (ms <= marks[i][0]) {
        const [t0, x0] = marks[i - 1], [t1, x1] = marks[i];
        return x0 + (x1 - x0) * (ms - t0) / Math.max(1, t1 - t0);
      }
    }
    return 1;
  }

  let was = "";
  function onState() {                       // from app.js, at every push from the piano
    if (!cur || !$("#sheet-controls")) return;
    const st = piano.state || {};
    const sig = [loaded(), st.playing, st.transpose, st.speed, (st.playing_hands || []).join(""), st.pos > 0].join("|");
    if (sig === was) return;
    was = sig;
    controls();
    draw().then(shade);
  }

  let resizing;
  window.addEventListener("resize", () => { clearTimeout(resizing); resizing = setTimeout(() => cur && draw(), 250); });

  return { open, onState };
})();

function score(id) { sheet.open(id); }

// --- routing ----------------------------------------------------------------------------------
function route() {
  const [path, query] = location.hash.replace(/^#\/?/, "").split("?");
  const [page, arg, ...more] = path.split("/").map(decodeURIComponent);
  document.querySelectorAll(".nav a").forEach(a => a.toggleAttribute("aria-current", a.getAttribute("href") === `#/${{ shelf: "scores", score: "scores" }[page] || page}`));
  if (page !== "search") $("#q").value = "";
  const pages = { "": home, composers, composer, pianists, pianist, collection, favourites, scores, score, shelf: () => shelf([arg, ...more].filter(Boolean)),
                  search: () => search(new URLSearchParams(query).get("q") || "") };
  (pages[page] || notFound)(arg);
  if (page !== "search") window.scrollTo(0, 0);
}

let searchTimer;
$("#q").addEventListener("input", e => {
  clearTimeout(searchTimer);
  searchTimer = setTimeout(() => {
    const q = e.target.value;
    history.replaceState(null, "", q.trim() ? `#/search?q=${encodeURIComponent(q)}` : "#/");
    route();
  }, 120);
});
document.addEventListener("keydown", e => {
  if (e.key === "/" && document.activeElement.tagName !== "INPUT") { e.preventDefault(); $("#q").focus(); }
  if (e.key === " " && !["INPUT", "BUTTON", "A"].includes(document.activeElement.tagName)) { e.preventDefault(); $("#toggle").click(); }
});

let toastTimer;
function toast(text, bad = false) {
  const t = $("#toast");
  t.textContent = text;
  t.classList.toggle("bad", bad);
  t.classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.remove("show"), 2200);
}

// --- the companion: ask the piano what to play (the server asks Zeus; nothing AI in the browser) ---
const chat = (() => {
  const KEY = "piano.companion";
  const panel = $("#chat"), log = $("#chat-log"), form = $("#chat-form"), input = $("#chat-in");
  const STARTERS = ["I don't know what to listen to next.", "Play something dark and broody.",
                    "What's the fastest, highest-energy piece in the library?", "Do I have any pieces composed after 1950?"];
  let messages = [], busy = false, ready = null;
  try { messages = JSON.parse(sessionStorage.getItem(KEY) || "[]"); } catch { messages = []; }
  const save = () => { try { sessionStorage.setItem(KEY, JSON.stringify(messages.slice(-30))); } catch {} };

  function pick(w, list) {
    const lw = lib.works.get(w.id);
    const title = (lw ? lw.title : w.title) + (w.movement ? ` · ${w.movement}` : "");
    const who = lw ? (lw.composer.short || lw.composer.name) : w.composer;
    const sub = [who, lw && lw.pianist ? `played by ${lw.pianist.name}` : null, w.duration ? mmss(w.duration) : null].filter(Boolean).join(" · ");
    return `<button class="pick" data-id="${esc(w.id)}" title="Play it">
      <span class="go">${icon.play}</span><span><span class="t">${esc(title)}</span><br><span class="c">${esc(sub)}</span></span>
      <span class="y">${list && w.year ? w.year : ""}</span></button>`;
  }

  function render() {
    if (!messages.length) {
      log.innerHTML = `<div class="chat-hello">${ready === false
        ? "The companion isn't set up yet: the piano server needs its token for Zeus, the house's AI service."
        : "Tell me a mood, a composer, a question — or that you <em>don't know what you want</em>. I know every piece in the library, your favourites, and what you've played lately."}</div>
        ${ready === false ? "" : `<div class="starters">${STARTERS.map(t => `<button>${esc(t)}</button>`).join("")}</div>`}`;
      log.querySelectorAll(".starters button").forEach(b => (b.onclick = () => send(b.textContent)));
    } else {
      log.innerHTML = messages.map(m => {
        if (m.role === "user") return `<div class="msg user">${esc(m.text)}</div>`;
        const ws = m.works || [];
        const list = m.action === "list";
        return `<div class="msg bot${m.err ? " err" : ""}"><div class="said">${esc(m.text)}</div>
          ${ws.length ? `<div class="picks">${ws.map(w => pick(w, list)).join("")}</div>` : ""}</div>`;
      }).join("") + (busy ? `<div class="thinking"><i></i><i></i><i></i></div>` : "");
    }
    log.querySelectorAll(".pick").forEach(b => (b.onclick = () => play({ ids: [b.dataset.id] })));
    mark();
    log.scrollTop = log.scrollHeight;
    $(".chat-send").disabled = busy || ready === false;
  }

  function mark() {
    const id = piano.state && piano.state.id;
    log.querySelectorAll(".pick").forEach(b => b.classList.toggle("playing", b.dataset.id === id));
  }

  async function send(text) {
    text = (text || "").trim();
    if (!text || busy) return;
    messages.push({ role: "user", text });
    busy = true; save(); render();
    // What it chooses is played where the page is playing. This device's own sound has to be started
    // from a tap, and the answer comes long after this one (two calls to Zeus: 10 to 60 seconds).
    const where = targets.where();
    targets.arm();
    const r = await ask("companion", { target: targets.id(),
      messages: messages.slice(-12).map(m => ({ role: m.role, text: m.text, ids: (m.works || []).map(w => w.id) })) });
    busy = false;
    if (r.ok) {
      messages.push({ role: "assistant", text: r.reply, works: r.works || [], action: r.action });
      if (r.action === "play") toast(`Playing on ${where}`);
      else if (r.error) toast(r.error, true);                    // it meant to play, and couldn't (the grand is off)
    } else {
      messages.push({ role: "assistant", err: true, text: `Sorry — ${(r.error || "something went wrong").replace(/^the companion is unavailable: /, "")}.` });
    }
    save(); render();
  }

  function open(on) {
    panel.hidden = !on;
    document.body.classList.toggle("chatting", on);
    $("#ask").setAttribute("aria-expanded", String(on));
    if (on) {
      if (ready === null) api("companion", { probe: true }).then(r => { ready = r ? r.ready : null; render(); });
      render();
      setTimeout(() => input.focus(), 50);
    }
  }

  form.onsubmit = e => { e.preventDefault(); const t = input.value; input.value = ""; send(t); };
  $("#ask").onclick = () => open(true);
  $("#chat-close").onclick = () => open(false);
  $("#chat-new").onclick = () => { messages = []; save(); render(); input.focus(); };
  document.addEventListener("keydown", e => { if (e.key === "Escape" && !panel.hidden) open(false); });
  return { mark };
})();

window.addEventListener("hashchange", route);
loadLibrary().then(() => { route(); renderPlayer(); }).catch(() => {
  view.innerHTML = `<div class="hero"><div><h1>The library didn't load</h1><p class="lede">library.json is missing or unreadable.</p></div></div>`;
});
connect();
