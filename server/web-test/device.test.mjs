// The page as a playback device (web/device.js): the transport on a fake clock, the two outputs
// against fake WebAudio / Web MIDI, and the protocol client against a scripted command stream.
// Run: node --test device.test.mjs

import test from "node:test";
import assert from "node:assert/strict";

import {
  Transport, SynthOutput, MidiOutput, DeviceLink, listMidiOutputs,
} from "../web/device.js";

// --- fakes ---------------------------------------------------------------------------------

// A clock that only moves when told to, and timers that fire as it passes them.
function fakeTime(start = 10) {
  let now = start;
  let ids = 0;
  const timers = new Map();
  const runDue = (until) => {
    for (;;) {
      let next = null;
      for (const [id, t] of timers) {
        if (t.at <= until + 1e-9 && (next === null || t.at < timers.get(next).at)) next = id;
      }
      if (next === null) return;
      const t = timers.get(next);
      timers.delete(next);
      now = Math.max(now, t.at);
      t.fn();
    }
  };
  return {
    clock: () => now,
    setTimer(fn, ms) { timers.set(++ids, { at: now + ms / 1000, fn }); return ids; },
    clearTimer(id) { timers.delete(id); },
    advance(dt) { const end = now + dt; runDue(end); now = end; },
    jump(dt) { now += dt; },                       // time passes and no timer fires: a stalled tab
    pending: () => timers.size,
  };
}

// An output that writes down what it is handed, and when (on the clock) it was handed it.
function recorder(time, range) {
  const out = {
    name: "recorder", kind: "speakers", range,
    sent: [], silences: 0, volumes: [],
    send(kind, a, b, when) { out.sent.push({ kind, a, b, when, at: time.clock() }); },
    silence() { out.silences++; out.sent.push({ kind: "silence", at: time.clock() }); },
    setVolume(v) { out.volumes.push(v); },
    ready: () => Promise.resolve(),
    notes: () => out.sent.filter((e) => e.kind !== "silence").map((e) => [e.kind, e.a, e.b]),
    since(i) { return out.sent.slice(i); },
  };
  return out;
}

function rig({ range } = {}) {
  const time = fakeTime();
  const output = recorder(time, range);
  const transport = new Transport({
    output, clock: time.clock, setTimer: time.setTimer, clearTimer: time.clearTimer,
  });
  const changes = [];
  transport.onchange = (s) => changes.push(s);
  return { time, output, transport, changes };
}

const near = (a, b, msg) => assert.ok(Math.abs(a - b) < 1e-6, `${msg ?? "value"}: ${a} is not ${b}`);

// Two hands, a pedal held for the first half, two seconds long.
const EVENTS = [
  [0, "cc", 64, 127],
  [0, "on", 60, 80, 1],
  [0.5, "off", 60, 0, 1],
  [0.5, "on", 64, 70, 2],
  [1, "cc", 64, 0],
  [1, "off", 64, 0, 2],
  [1.5, "on", 67, 60, 1],
  [2, "off", 67, 0, 1],
];
const PIECE = { piece: "p1", events: EVENTS, duration: 2, hands: [1, 2] };

// --- Transport -------------------------------------------------------------------------------

test("every event reaches the output with the clock time it is due, a little ahead of it", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(3);
  const played = output.sent.filter((e) => e.kind !== "silence");
  assert.deepEqual(played.map((e) => [e.kind, e.a, e.b]), EVENTS.map((e) => [e[1], e[2], e[3]]));
  played.forEach((e, i) => {
    near(e.when, 10 + EVENTS[i][0], `due time of event ${i}`);
    assert.ok(e.when - e.at <= 0.15 + 1e-9, `event ${i} handed over ${e.when - e.at}s ahead`);
    assert.ok(e.when - e.at >= -1e-9, `event ${i} handed over late`);
  });
});

test("at half speed the events are twice as far apart, and the position is still the piece's", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true, speed: 0.5 });
  time.advance(1);
  near(transport.state().pos, 0.5, "pos after one second at half speed");
  assert.equal(transport.state().duration, 2);
  time.advance(4);
  const played = output.sent.filter((e) => e.kind !== "silence");
  assert.equal(played.length, EVENTS.length);
  played.forEach((e, i) => near(e.when, 10 + EVENTS[i][0] / 0.5, `due time of event ${i}`));
});

test("a late timer does not move the music: events keep their true due times", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.jump(0.7);                                   // no timer ran for 0.7 s
  time.advance(0.05);
  const late = output.sent.filter((e) => e.kind === "on" && e.a === 64);
  assert.equal(late.length, 1);
  near(late[0].when, 10.5, "the note due while the tab was stalled");
});

test("pause keeps the position and silences; play carries on from there", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(0.25);
  const silencesBefore = output.silences;
  transport.pause();
  assert.equal(output.silences, silencesBefore + 1);
  assert.equal(transport.state().playing, false);
  near(transport.state().pos, 0.25, "pos at pause");

  const mark = output.sent.length;
  time.advance(5);
  assert.equal(output.sent.length, mark, "nothing is sent while paused");
  near(transport.state().pos, 0.25, "pos after waiting paused");

  transport.play();
  const resumedAt = time.clock();
  time.advance(3);
  const after = output.since(mark);
  // The pedal was down at 0.25: put it back. The C that began before is not struck again.
  assert.deepEqual([after[0].kind, after[0].a, after[0].b], ["cc", 64, 127]);
  near(after[0].when, resumedAt, "pedal re-asserted at the moment of resuming");
  assert.deepEqual(after.slice(1).map((e) => [e.kind, e.a, e.b]),
    EVENTS.slice(2).map((e) => [e[1], e[2], e[3]]));
  after.slice(1).forEach((e, i) => near(e.when, resumedAt + EVENTS[i + 2][0] - 0.25, `event ${i}`));
});

test("seek mid-piece silences, re-asserts the pedal and does not restrike what had begun", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(0.1);
  const mark = output.sent.length;
  transport.seek(0.7);
  const at = time.clock();
  near(transport.state().pos, 0.7, "pos after seek");
  time.advance(0.2);
  const after = output.since(mark);
  assert.equal(after[0].kind, "silence");
  assert.deepEqual([after[1].kind, after[1].a, after[1].b], ["cc", 64, 127]);
  near(after[1].when, at, "pedal re-asserted at once");
  assert.equal(after.filter((e) => e.kind === "on").length, 0, "notes begun before 0.7 stay unstruck");

  time.advance(2);
  const rest = output.since(mark).slice(2).map((e) => [e.kind, e.a, e.b]);
  assert.deepEqual(rest, EVENTS.slice(4).map((e) => [e[1], e[2], e[3]]));
  near(output.since(mark)[2].when, at + 0.3, "the pedal lift at 1.0");
});

test("seek to where the pedal is up re-asserts nothing; seek while paused sends nothing", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(0.1);
  let mark = output.sent.length;
  transport.seek(1.2);
  assert.deepEqual(output.since(mark).map((e) => e.kind), ["silence"]);

  transport.pause();
  mark = output.sent.length;
  transport.seek(0.7);
  time.advance(1);
  assert.deepEqual(output.since(mark).map((e) => e.kind), ["silence"]);
  near(transport.state().pos, 0.7, "pos");
  assert.equal(transport.state().playing, false);
});

test("seek past the end stops at the end", () => {
  const { transport } = rig();
  transport.load(PIECE);
  transport.seek(99);
  assert.equal(transport.state().pos, 2);
});

test("hands: notes of a staff left out are skipped, the pedals always play", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true, handsPlaying: [2] });
  assert.deepEqual(transport.state().hands, [2]);
  time.advance(3);
  assert.deepEqual(output.notes(), [
    ["cc", 64, 127], ["on", 64, 70], ["cc", 64, 0], ["off", 64, 0],
  ]);
});

test("changing hands mid-piece silences and carries on with the other hand", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(0.7);
  const mark = output.sent.length;
  transport.set({ hands: [1] });
  time.advance(3);
  const after = output.since(mark);
  assert.equal(after[0].kind, "silence");
  assert.deepEqual(after.slice(1).map((e) => [e.kind, e.a, e.b]), [
    ["cc", 64, 127], ["cc", 64, 0], ["on", 67, 60], ["off", 67, 0],
  ]);
  transport.set({ hands: null });
  assert.equal(transport.state().hands, null);
});

test("transpose folds a note pushed off either end of the keyboard back by octaves", () => {
  const events = [
    [0, "cc", 64, 127], [0, "on", 107, 9], [0, "on", 22, 9], [0.1, "off", 107, 0], [0.1, "off", 22, 0],
  ];
  const up = rig();
  up.transport.load({ piece: "t", events, duration: 1 }, { play: true, transpose: 3 });
  up.time.advance(2);
  assert.deepEqual(up.output.notes(), [
    ["cc", 64, 127], ["on", 98, 9], ["on", 25, 9], ["off", 98, 0], ["off", 25, 0],
  ]);

  const down = rig();
  down.transport.load({ piece: "t", events, duration: 1 }, { play: true, transpose: -3 });
  down.time.advance(2);
  assert.deepEqual(down.output.notes().filter((e) => e[0] === "on"), [["on", 104, 9], ["on", 31, 9]]);

  const wide = rig({ range: [0, 127] });           // an instrument with more keys folds less
  wide.transport.load({ piece: "t", events, duration: 1 }, { play: true, transpose: 3 });
  wide.time.advance(2);
  assert.deepEqual(wide.output.notes().filter((e) => e[0] === "on"), [["on", 110, 9], ["on", 25, 9]]);
});

test("changing the key mid-piece silences first and keeps the position", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(0.7);
  const mark = output.sent.length;
  transport.set({ transpose: 2 });
  near(transport.state().pos, 0.7, "pos");
  time.advance(3);
  const after = output.since(mark);
  assert.equal(after[0].kind, "silence");
  assert.deepEqual(after.slice(1).map((e) => [e.kind, e.a, e.b]), [
    ["cc", 64, 127], ["cc", 64, 0], ["off", 66, 0], ["on", 69, 60], ["off", 69, 0],
  ]);
});

test("changing speed mid-piece keeps the position and does not cut the sound", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(0.6);
  const mark = output.sent.length;
  transport.set({ speed: 2 });
  const at = time.clock();
  near(transport.state().pos, 0.6, "pos right after the change");
  assert.equal(transport.state().speed, 2);
  time.advance(0.1);
  near(transport.state().pos, 0.8, "pos runs twice as fast");
  time.advance(2);
  const after = output.since(mark);
  assert.equal(after.filter((e) => e.kind === "silence").length, 0);
  near(after[0].when, at + (1 - 0.6) / 2, "the pedal lift at 1.0, at double speed");
});

test("ended fires once when the piece plays out, and play starts it again from the top", () => {
  const { time, output, transport, changes } = rig();
  transport.load(PIECE, { play: true });
  const before = changes.length;
  time.advance(1.9);
  assert.equal(changes.length, before, "onchange is not called on every tick");
  time.advance(10);
  const ended = changes.filter((s) => s.ended);
  assert.equal(ended.length, 1);
  assert.equal(ended[0].playing, false);
  assert.equal(ended[0].pos, 2);
  assert.equal(transport.state().ended, false, "ended is said once, not left standing");
  assert.equal(transport.state().pos, 2);
  assert.equal(time.pending(), 0, "no timer left running after the end");

  const mark = output.sent.length;
  transport.play();
  time.advance(0.01);
  assert.deepEqual(output.since(mark).filter((e) => e.kind === "on").map((e) => e.a), [60]);
  time.advance(10);
  assert.equal(changes.filter((s) => s.ended).length, 2);
});

test("onchange is told of load, play, pause, seek, set and stop", () => {
  const { transport, changes } = rig();
  transport.load(PIECE);
  assert.equal(changes.length, 1);
  assert.deepEqual(changes[0], {
    piece: "p1", playing: false, pos: 0, duration: 2, transpose: 0, speed: 1,
    hands: null, volume: 100, ended: false, error: null,
  });
  transport.play();
  assert.equal(changes.at(-1).playing, true);
  transport.pause();
  transport.seek(1);
  assert.equal(changes.at(-1).pos, 1);
  transport.set({ volume: 80 });
  assert.equal(changes.at(-1).volume, 80);
  const n = changes.length;
  transport.set({ volume: 80 });
  assert.equal(changes.length, n, "a set that changes nothing is not a change");
  transport.stop();
  assert.equal(changes.at(-1).piece, null);
  assert.equal(changes.length, n + 1);
});

test("volume goes to the output", () => {
  const { output, transport } = rig();
  transport.load(PIECE);
  transport.set({ volume: 42 });
  assert.equal(output.volumes.at(-1), 42);
  assert.equal(transport.state().volume, 42);
});

test("stop silences and forgets the piece", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(0.2);
  const silences = output.silences;
  transport.stop();
  assert.equal(output.silences, silences + 1);
  assert.deepEqual(transport.state(), {
    piece: null, playing: false, pos: 0, duration: 0, transpose: 0, speed: 1,
    hands: null, volume: 100, ended: false, error: null,
  });
  const mark = output.sent.length;
  time.advance(5);
  assert.equal(output.sent.length, mark);
  assert.equal(time.pending(), 0);
});

test("load starts at `at`, and replaces what was loaded", () => {
  const { time, output, transport } = rig();
  transport.load(PIECE, { play: true });
  time.advance(0.2);
  const mark = output.sent.length;
  transport.load({ piece: "p2", events: EVENTS, duration: 2, hands: [1, 2] }, { at: 1.2, play: true });
  assert.equal(transport.state().piece, "p2");
  near(transport.state().pos, 1.2, "pos");
  time.advance(3);
  assert.deepEqual(output.since(mark).map((e) => [e.kind, e.a]), [
    ["silence", undefined], ["on", 67], ["off", 67],
  ]);
});

test("bad values are refused with a message, and change nothing", () => {
  const { transport } = rig();
  assert.throws(() => transport.play(), /nothing is loaded/);
  assert.throws(() => transport.seek(1), /nothing is loaded/);
  transport.load(PIECE);
  const before = transport.state();
  assert.throws(() => transport.set({ transpose: 13 }), /transpose/);
  assert.throws(() => transport.set({ transpose: -13 }), /transpose/);
  assert.throws(() => transport.set({ transpose: 1.5 }), /transpose/);
  assert.throws(() => transport.set({ speed: 0.1 }), /speed/);
  assert.throws(() => transport.set({ speed: 3 }), /speed/);
  assert.throws(() => transport.set({ speed: "fast" }), /speed/);
  assert.throws(() => transport.set({ hands: [] }), /hands/);
  assert.throws(() => transport.set({ hands: [3] }), /hands/);
  assert.throws(() => transport.set({ hands: 1 }), /hands/);
  assert.throws(() => transport.set({ volume: 128 }), /volume/);
  assert.throws(() => transport.set({ volume: -1 }), /volume/);
  assert.throws(() => transport.set({ tempo: 2 }), /unknown setting "tempo"/);
  assert.throws(() => transport.set({ transpose: 2, speed: 9 }), /speed/);
  assert.throws(() => transport.seek(-1), /seek/);
  assert.throws(() => transport.seek("soon"), /seek/);
  assert.deepEqual(transport.state(), before);

  assert.throws(() => transport.load(PIECE, { transpose: 40 }), /transpose/);
  assert.throws(() => transport.load(PIECE, { speed: 0 }), /speed/);
  assert.throws(() => transport.load(PIECE, { at: -1 }), /at/);
  assert.throws(() => transport.load(PIECE, { handsPlaying: [7] }), /hands/);
  assert.throws(() => transport.load({ piece: "x", duration: 2 }), /events/);
  assert.throws(() => transport.load({ piece: "x", events: [] }), /duration/);
  assert.throws(() => transport.load({ piece: "nohands", events: EVENTS, duration: 2 }, { handsPlaying: [1] }), /hands/);
  assert.deepEqual(transport.state(), before, "a refused load leaves what was loaded");
});

// --- SynthOutput -----------------------------------------------------------------------------

class FakeParam {
  constructor(value) { this.value = value; this.calls = []; }
  setValueAtTime(v, t) { this.calls.push(["set", v, t]); this.value = v; }
  setTargetAtTime(v, t, c) { this.calls.push(["target", v, t, c]); }
  cancelScheduledValues(t) { this.calls.push(["cancel", t]); }
}

class FakeAudioContext {
  constructor() {
    this.currentTime = 100;
    this.state = "suspended";
    this.destination = { name: "destination" };
    this.sources = [];
    this.gains = [];
    this.resumed = 0;
  }
  resume() { this.resumed++; this.state = "running"; return Promise.resolve(); }
  createGain() {
    const node = {
      gain: new FakeParam(1), to: null, disconnected: false,
      connect(target) { node.to = target; }, disconnect() { node.disconnected = true; },
    };
    this.gains.push(node);
    return node;
  }
  createBufferSource() {
    const node = {
      buffer: null, playbackRate: new FakeParam(1), to: null, started: null, stopped: null,
      connect(target) { node.to = target; },
      start(t) { node.started = t; },
      stop(t) { node.stopped = t; },
    };
    this.sources.push(node);
    return node;
  }
  decodeAudioData(data) { return Promise.resolve({ decodedFrom: data.url }); }
}

function synthRig({ failing = () => false } = {}) {
  const context = new FakeAudioContext();
  const fetched = [];
  const fetch = async (url) => {
    fetched.push(String(url));
    if (failing(String(url))) return { ok: false, status: 404 };
    return { ok: true, arrayBuffer: async () => ({ url: String(url) }) };
  };
  let now = 50;                                     // the transport's clock, not the context's
  const out = new SynthOutput({ context, baseUrl: "/piano-samples/", fetch, clock: () => now });
  return { context, fetched, out, setClock: (t) => { now = t; } };
}

const sampleOf = (source) => source.buffer.decodedFrom.split("/").pop();

test("SynthOutput: ready resumes the context and fetches the thirty samples", async () => {
  const { context, fetched, out } = synthRig();
  assert.equal(fetched.length, 0, "nothing is fetched before ready()");
  await out.ready();
  assert.equal(context.resumed, 1);
  await out.loaded;
  const names = fetched.map((u) => u.replace("/piano-samples/", "")).sort();
  assert.equal(names.length, 30);
  assert.deepEqual(new Set(names).size, 30);
  for (const n of ["A0.mp3", "C1.mp3", "Ds1.mp3", "Fs1.mp3", "A1.mp3", "C4.mp3", "Fs7.mp3", "A7.mp3", "C8.mp3"]) {
    assert.ok(names.includes(n), `${n} is fetched`);
  }
  await out.ready();
  assert.equal(fetched.length, 30, "a second ready() fetches nothing again");
  assert.deepEqual(out.range, [21, 108]);
  assert.equal(out.kind, "speakers");
});

test("SynthOutput: a note plays the nearest sample at the rate that makes its pitch", async () => {
  const { context, out } = synthRig();
  await out.ready();
  await out.loaded;
  const cases = [
    [60, "C4.mp3", 0], [61, "C4.mp3", 1], [62, "Ds4.mp3", -1], [63, "Ds4.mp3", 0],
    [21, "A0.mp3", 0], [22, "A0.mp3", 1], [107, "C8.mp3", -1], [108, "C8.mp3", 0], [66, "Fs4.mp3", 0],
  ];
  for (const [note, file, shift] of cases) {
    out.send("on", note, 90, 50);
    const source = context.sources.at(-1);
    assert.equal(sampleOf(source), file, `sample for note ${note}`);
    near(source.playbackRate.value, 2 ** (shift / 12), `rate for note ${note}`);
  }
});

test("SynthOutput: `when` on the transport's clock becomes AudioContext time", async () => {
  const { context, out, setClock } = synthRig();
  await out.ready();
  out.send("on", 60, 90, 50.1);                     // clock 50 is context time 100
  near(context.sources.at(-1).started, 100.1, "start");
  setClock(51);
  context.currentTime = 101.2;                      // the two clocks have drifted; the offset is re-read
  out.send("on", 62, 90, 51.05);
  near(context.sources.at(-1).started, 101.25, "start after drift");
  out.send("on", 64, 90, 40);                       // long overdue: now, not in the past
  near(context.sources.at(-1).started, 101.2, "an overdue note starts now");
});

test("SynthOutput: velocity makes gain on a curve, and the soft pedal takes a little off", async () => {
  const { context, out } = synthRig();
  await out.ready();
  const gainOf = (velocity) => {
    out.send("on", 60, velocity, 50);
    return context.sources.at(-1).to.gain.value;
  };
  const loud = gainOf(127), mid = gainOf(64), quiet = gainOf(20);
  assert.ok(loud > mid && mid > quiet && quiet > 0);
  assert.ok(loud <= 1);
  assert.ok(mid / loud < 64 / 127, "quieter than a straight line would make it");
  out.send("cc", 67, 127, 50);
  const soft = gainOf(64);
  assert.ok(soft < mid && soft > mid * 0.5, "the soft pedal takes a little off");
  out.send("cc", 67, 0, 50);
  near(gainOf(64), mid, "and gives it back");
});

const released = (source) => source.to.gain.calls.find((c) => c[0] === "target" && c[1] === 0);

test("SynthOutput: note-off releases over about 120 ms", async () => {
  const { context, out } = synthRig();
  await out.ready();
  out.send("on", 60, 90, 50);
  const source = context.sources.at(-1);
  assert.equal(released(source), undefined);
  out.send("off", 60, 0, 50.5);
  const r = released(source);
  near(r[2], 100.5, "release begins at the note-off");
  assert.ok(r[3] > 0.02 && r[3] < 0.06, "a time constant that is quiet in about 120 ms");
  assert.ok(source.stopped > 100.6 && source.stopped < 101, "the source is stopped once it is quiet");
});

test("SynthOutput: under the sustain pedal a note rings until the pedal comes up", async () => {
  const { context, out } = synthRig();
  await out.ready();
  out.send("cc", 64, 127, 50);
  out.send("on", 60, 90, 50);
  out.send("off", 60, 0, 50.2);
  const held = context.sources.at(-1);
  assert.equal(released(held), undefined, "held by the pedal");
  out.send("on", 64, 90, 50.3);                     // still under a finger when the pedal lifts
  const fingered = context.sources.at(-1);
  out.send("cc", 64, 0, 51);
  near(released(held)[2], 101, "released when the pedal lifts");
  assert.equal(released(fingered), undefined, "a key still down keeps sounding");
  out.send("off", 64, 0, 51.5);
  near(released(fingered)[2], 101.5, "and stops at its own note-off");
});

test("SynthOutput: the sostenuto pedal holds only the notes down when it was pressed", async () => {
  const { context, out } = synthRig();
  await out.ready();
  out.send("on", 60, 90, 50);
  const caught = context.sources.at(-1);
  out.send("cc", 66, 127, 50.1);
  out.send("on", 64, 90, 50.2);
  const later = context.sources.at(-1);
  out.send("off", 60, 0, 50.3);
  out.send("off", 64, 0, 50.3);
  assert.equal(released(caught), undefined);
  near(released(later)[2], 100.3, "a note struck after the pedal is not held");
  out.send("cc", 66, 0, 50.8);
  near(released(caught)[2], 100.8, "let go with the pedal");
});

test("SynthOutput: silence stops what sounds and what is still to come, and lifts the pedals", async () => {
  const { context, out } = synthRig();
  await out.ready();
  out.send("cc", 64, 127, 50);
  out.send("on", 60, 90, 49.9);                     // sounding
  out.send("on", 64, 90, 50.1);                     // handed over, not begun
  const [sounding, coming] = context.sources.slice(-2);
  out.silence();
  assert.ok(sounding.stopped !== null && sounding.stopped <= 100.2, "the sounding note is stopped");
  assert.ok(coming.to.disconnected, "the note not yet begun never reaches the speakers");
  out.send("on", 67, 90, 50.2);
  out.send("off", 67, 0, 50.3);
  near(released(context.sources.at(-1))[2], 100.3, "the pedal is up again after silence");
});

test("SynthOutput: volume sets the master gain; bad volume is refused", async () => {
  const { context, out } = synthRig();
  await out.ready();
  const master = context.gains.find((g) => g.to === context.destination);
  const level = () => master.gain.calls.at(-1)[1];
  out.setVolume(127);
  const full = level();
  out.setVolume(64);
  const half = level();
  out.setVolume(0);
  assert.equal(level(), 0);
  assert.ok(full > half && half > 0 && full <= 1);
  assert.throws(() => out.setVolume(200), /volume/);
});

test("SynthOutput: a sample that did not load is covered by its nearest neighbour", async () => {
  const { context, out } = synthRig({ failing: (url) => url.endsWith("/C4.mp3") });
  await out.ready();
  await out.loaded;
  out.send("on", 60, 90, 50);
  const source = context.sources.at(-1);
  assert.equal(sampleOf(source), "A3.mp3");
  near(source.playbackRate.value, 2 ** (3 / 12), "rate from A3 up to C4");
});

test("SynthOutput: ready fails, saying why, when no sample could be loaded", async () => {
  const { out } = synthRig({ failing: () => true });
  await assert.rejects(out.ready(), /piano samples/);
});

test("SynthOutput: a note sent before ready() is dropped, not an exception", () => {
  const { context, out } = synthRig();
  out.send("on", 60, 90, 50);
  out.silence();
  assert.equal(context.sources.length, 0);
});

// --- MidiOutput ------------------------------------------------------------------------------

function fakePort({ clearable = true } = {}) {
  const port = {
    name: "Clavinova", id: "abc", sent: [], cleared: 0, opened: 0,
    send(bytes, ts) { port.sent.push([Array.from(bytes), ts]); },
    open() { port.opened++; return Promise.resolve(port); },
  };
  if (clearable) port.clear = () => { port.cleared++; };
  return port;
}

test("MidiOutput: notes and pedals go out on channel 1 with millisecond timestamps", async () => {
  const port = fakePort();
  const out = new MidiOutput(port);
  assert.equal(out.name, "Clavinova");
  assert.equal(out.kind, "midi");
  assert.deepEqual(out.range, [21, 108]);
  assert.deepEqual(new MidiOutput(port, { range: [0, 127] }).range, [0, 127]);
  await out.ready();
  assert.equal(port.opened, 1);

  out.send("on", 60, 100, 12.5);
  out.send("cc", 64, 127, 12.5);
  out.send("off", 60, 0, 13.25);
  assert.deepEqual(port.sent, [
    [[0x90, 60, 100], 12500],
    [[0xb0, 64, 127], 12500],
    [[0x80, 60, 0], 13250],
  ]);
  assert.throws(() => out.send("bend", 1, 2, 3), /bend/);
});

test("MidiOutput: volume is channel volume, CC 7, sent at once", () => {
  const port = fakePort();
  const out = new MidiOutput(port);
  out.setVolume(80);
  assert.deepEqual(port.sent, [[[0xb0, 7, 80], undefined]]);
  assert.throws(() => out.setVolume(128), /volume/);
});

test("MidiOutput: silence clears what is queued, lifts the pedals and turns every note off", () => {
  const port = fakePort();
  const out = new MidiOutput(port);
  out.send("on", 60, 100, 1);
  out.send("on", 72, 100, 1.1);
  out.send("off", 60, 0, 1.2);
  port.sent.length = 0;
  out.silence();
  assert.equal(port.cleared, 1);
  const bytes = port.sent.map((m) => m[0]);
  for (const expected of [
    [0xb0, 64, 0], [0xb0, 66, 0], [0xb0, 67, 0], [0x80, 60, 0], [0x80, 72, 0], [0xb0, 123, 0],
  ]) {
    assert.ok(bytes.some((b) => b.join() === expected.join()), `sends ${expected}`);
  }
  assert.ok(port.sent.every((m) => m[1] === undefined), "all of it at once");

  port.sent.length = 0;
  out.silence();
  assert.ok(!port.sent.some((m) => m[0][0] === 0x80), "notes are only turned off once");
});

test("MidiOutput: where the port cannot clear its queue, silence is said again after the last queued message", () => {
  const port = fakePort({ clearable: false });
  const out = new MidiOutput(port);
  out.send("on", 60, 100, 5.1);                     // queued in the port; cannot be taken back
  port.sent.length = 0;
  out.silence();
  const again = port.sent.filter((m) => m[1] !== undefined);
  assert.ok(again.length > 0);
  assert.ok(again.every((m) => m[1] > 5100), "after the queued note-on");
  assert.ok(again.some((m) => m[0].join() === [0x80, 60, 0].join()));
});

test("listMidiOutputs: the ports, or nothing when Web MIDI is missing or refused", async () => {
  assert.deepEqual(await listMidiOutputs({}), []);
  assert.deepEqual(await listMidiOutputs(undefined), []);
  assert.deepEqual(await listMidiOutputs({
    requestMIDIAccess: () => Promise.reject(new Error("SecurityError")),
  }), []);
  assert.deepEqual(await listMidiOutputs({ requestMIDIAccess() { throw new Error("no"); } }), []);
  const port = fakePort();
  const found = await listMidiOutputs({
    requestMIDIAccess: async () => ({ outputs: new Map([["abc", port]]) }),
  });
  assert.deepEqual(found, [{ id: "abc", name: "Clavinova", port }]);
});

// --- DeviceLink ------------------------------------------------------------------------------

function linkRig({ base = "", eventsStatus = 200 } = {}) {
  const { time, output, transport } = rig();
  const streams = [];
  class FakeEventSource {
    constructor(url) { this.url = url; this.closed = false; streams.push(this); }
    close() { this.closed = true; }
    say(command) { this.onmessage({ data: JSON.stringify(command) }); }
  }
  const reports = [];
  const fetched = [];
  const fetch = async (url, init) => {
    if (String(url).endsWith("api/device/report")) {
      assert.equal(init.method, "POST");
      assert.equal(init.headers["Content-Type"], "application/json");
      reports.push(JSON.parse(init.body));
      return { ok: true, status: 200 };
    }
    fetched.push(String(url));
    if (eventsStatus !== 200) return { ok: false, status: eventsStatus };
    return {
      ok: true, status: 200,
      json: async () => ({ id: "p1", duration: 12, hands: [1, 2], events: [...EVENTS, [12, "cc", 64, 0]] }),
    };
  };
  const errors = [];
  const link = new DeviceLink({
    id: "tab-1", kind: "speakers", name: "Rich's laptop", transport, base,
    EventSource: FakeEventSource, fetch, setTimer: time.setTimer, clearTimer: time.clearTimer,
  });
  link.onerror = (e) => errors.push(e);
  return { time, output, transport, streams, reports, fetched, link, errors };
}

const LOAD = {
  cmd: "load", piece: "p1", events: "/api/pieces/p1/events", title: "T", composer: "C",
  duration: 12, at: 0, transpose: 0, speed: 1, hands: null, play: true,
};

test("DeviceLink: connects to the stream as this device", () => {
  const { streams, link } = linkRig();
  link.connect();
  assert.equal(streams.length, 1);
  assert.equal(streams[0].url, "api/device/stream?device=tab-1&kind=speakers&name=Rich's%20laptop");
  const based = linkRig({ base: "https://piano.example/" });
  based.link.connect();
  assert.ok(based.streams[0].url.startsWith("https://piano.example/api/device/stream?device=tab-1"));
});

test("DeviceLink: carries out a scripted command stream and reports after each command", async () => {
  const { time, transport, streams, reports, fetched, link } = linkRig();
  link.connect();
  const es = streams[0];

  es.say({ n: 1, cmd: "hello" });
  await link.idle();
  assert.equal(reports.length, 1);
  assert.equal(reports[0].device, "tab-1");
  assert.deepEqual(reports[0].state, {
    piece: null, playing: false, pos: 0, duration: 0, transpose: 0, speed: 1,
    hands: null, volume: 100, ended: false, error: null, n: 1,
  });

  es.say({ n: 2, ...LOAD, at: 0.2, transpose: 1, hands: [1] });
  await link.idle();
  assert.deepEqual(fetched, ["/api/pieces/p1/events"]);
  assert.equal(reports.length, 2, "one report for the load, not one per step of it");
  assert.deepEqual(reports[1].state, {
    piece: "p1", playing: true, pos: 0.2, duration: 12, transpose: 1, speed: 1,
    hands: [1], volume: 100, ended: false, error: null, n: 2,
  });

  time.advance(0.3);
  es.say({ n: 3, cmd: "pause" });
  await link.idle();
  assert.equal(reports[2].state.playing, false);
  assert.equal(reports[2].state.pos, 0.5);
  assert.equal(reports[2].state.n, 3);

  es.say({ n: 4, cmd: "seek", t: 1.25 });
  es.say({ n: 5, cmd: "set", transpose: -2, speed: 0.8, hands: [2], volume: 80 });
  es.say({ n: 6, cmd: "play" });
  await link.idle();
  assert.equal(reports[3].state.pos, 1.25);
  assert.deepEqual(
    [reports[4].state.transpose, reports[4].state.speed, reports[4].state.hands, reports[4].state.volume],
    [-2, 0.8, [2], 80]);
  assert.equal(reports[5].state.playing, true);
  assert.equal(reports[5].state.n, 6);

  es.say({ n: 7, cmd: "stop" });
  await link.idle();
  assert.equal(reports[6].state.piece, null);
  assert.equal(transport.state().piece, null);
  assert.deepEqual(reports.map((r) => r.seq), [1, 2, 3, 4, 5, 6, 7]);
});

test("DeviceLink: a command that cannot be carried out is reported, and the error clears on the next good one", async () => {
  const { streams, reports, link } = linkRig();
  link.connect();
  const es = streams[0];
  es.say({ n: 1, cmd: "hello" });
  es.say({ n: 2, ...LOAD, play: false });
  es.say({ n: 3, cmd: "set", transpose: 40 });
  await link.idle();
  assert.match(reports[2].state.error, /transpose/);
  assert.equal(reports[2].state.n, 2, "n stays at the last command carried out");
  assert.equal(reports[2].state.transpose, 0);

  es.say({ n: 4, cmd: "dance" });
  await link.idle();
  assert.match(reports[3].state.error, /unknown command "dance"/);
  assert.equal(reports[3].state.n, 2);

  es.say({ n: 5, cmd: "set", transpose: 3 });
  await link.idle();
  assert.equal(reports[4].state.error, null);
  assert.equal(reports[4].state.n, 5);
  assert.equal(reports[4].state.transpose, 3);
});

test("DeviceLink: a line that is not a command is reported too", async () => {
  const { streams, reports, link } = linkRig();
  link.connect();
  streams[0].onmessage({ data: "{not json" });
  await link.idle();
  assert.match(reports[0].state.error, /command/);
});

test("DeviceLink: a load whose events cannot be fetched is an error, and nothing is left playing", async () => {
  const { streams, reports, link, transport } = linkRig({ eventsStatus: 404 });
  link.connect();
  streams[0].say({ n: 1, ...LOAD });
  await link.idle();
  assert.match(reports[0].state.error, /404/);
  assert.equal(reports[0].state.piece, null);
  assert.equal(reports[0].state.n, 0);
  assert.equal(transport.state().playing, false);
});

test("DeviceLink: the events URL is resolved against base", async () => {
  const { streams, fetched, link } = linkRig({ base: "https://piano.example/" });
  link.connect();
  streams[0].say({ n: 1, ...LOAD });
  await link.idle();
  assert.deepEqual(fetched, ["https://piano.example/api/pieces/p1/events"]);
});

test("DeviceLink: reports every 5 s while playing, and ended once at the end", async () => {
  const { time, streams, reports, link } = linkRig();
  link.connect();
  streams[0].say({ n: 1, ...LOAD });
  await link.idle();
  assert.equal(reports.length, 1);
  time.advance(4.9);
  assert.equal(reports.length, 1);
  time.advance(0.2);
  assert.equal(reports.length, 2);
  assert.equal(reports[1].state.playing, true);
  assert.ok(Math.abs(reports[1].state.pos - 5) < 0.05, `pos ${reports[1].state.pos}`);
  time.advance(5);
  assert.equal(reports.length, 3);

  time.advance(30);
  const ended = reports.filter((r) => r.state.ended);
  assert.equal(ended.length, 1);
  assert.equal(ended[0].state.playing, false);
  assert.equal(ended[0].state.n, 1);
  const count = reports.length;
  time.advance(30);
  assert.equal(reports.length, count, "no heartbeat once nothing is playing");
  assert.deepEqual(reports.map((r) => r.seq), reports.map((_, i) => i + 1));
});

test("DeviceLink: a dropped stream stops the music and is reopened, waiting longer each time", async () => {
  const { time, streams, link, transport } = linkRig();
  link.connect();
  streams[0].say({ n: 1, ...LOAD });
  await link.idle();
  assert.equal(transport.state().playing, true);

  streams[0].onerror(new Error("gone"));
  assert.ok(streams[0].closed);
  assert.equal(transport.state().piece, null, "what was playing is over when the stream closes");
  time.advance(0.9);
  assert.equal(streams.length, 1);
  time.advance(0.2);
  assert.equal(streams.length, 2);

  streams[1].onerror(new Error("gone again"));
  time.advance(1.5);
  assert.equal(streams.length, 2, "the second wait is longer");
  time.advance(1);
  assert.equal(streams.length, 3);

  streams[2].say({ n: 1, cmd: "hello" });           // a working stream starts the waits over
  await link.idle();
  streams[2].onerror(new Error("gone"));
  time.advance(1.1);
  assert.equal(streams.length, 4);
});

test("DeviceLink: close shuts the stream, stops the music and does not reconnect", async () => {
  const { time, streams, reports, link, transport } = linkRig();
  link.connect();
  streams[0].say({ n: 1, ...LOAD });
  await link.idle();
  link.close();
  assert.ok(streams[0].closed);
  assert.equal(transport.state().piece, null);
  const count = reports.length;
  time.advance(120);
  assert.equal(streams.length, 1);
  assert.equal(reports.length, count);
});

test("DeviceLink: a report the server refuses is not swallowed", async () => {
  const { time, transport } = rig();
  const errors = [];
  class ES { constructor() { ES.last = this; } close() {} }
  const link = new DeviceLink({
    id: "d", kind: "midi", name: "n", transport, EventSource: ES,
    fetch: async () => ({ ok: false, status: 400, text: async () => "unknown field" }),
    setTimer: time.setTimer, clearTimer: time.clearTimer,
  });
  link.onerror = (e) => errors.push(e);
  link.connect();
  ES.last.onmessage({ data: JSON.stringify({ n: 1, cmd: "hello" }) });
  await link.idle();
  await new Promise((r) => setImmediate(r));
  assert.equal(errors.length, 1);
  assert.match(errors[0].message, /400/);
});
