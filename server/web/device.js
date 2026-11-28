// The page as a playback device (docs/server.md, "The device protocol").
//
// The server sends every device the same thing: a piece as timed events and a handful of
// transport commands. This file is the device side of that for a browser:
//
//   Transport      plays a loaded piece into an output, on a clock
//   SynthOutput    this device's speakers: a sampled grand piano on WebAudio
//   MidiOutput     an instrument plugged into this device, through Web MIDI
//   DeviceLink     the protocol client: commands in over server-sent events, reports out
//
// Nothing here touches window, navigator, AudioContext, EventSource or fetch when the file is
// imported; each is passed in, or looked up the first time it is needed. That is what lets the
// tests (web-test/device.test.mjs) run it under Node with fakes.

const LOW = 21, HIGH = 108;          // a piano's keys, A0 to C8
const TRANSPOSE = 12;                // half steps either way
const SPEEDS = [0.25, 2];            // as slow and as fast as a piece is played
const LOOKAHEAD = 0.15;              // s: how far ahead of the clock events are handed to the output
const TICK_MS = 40;                  // how often the transport looks at the clock
const PEDALS = [64, 66, 67];         // sustain, sostenuto, soft
const KINDS = ["on", "off", "cc"];

const defaultClock = () => globalThis.performance.now() / 1000;
const defaultSetTimer = (fn, ms) => globalThis.setTimeout(fn, ms);
const defaultClearTimer = (id) => globalThis.clearTimeout(id);
const defaultFetch = (...args) => globalThis.fetch(...args);

const isNumber = (x) => typeof x === "number" && Number.isFinite(x);
const show = (x) => (x === undefined ? "undefined" : JSON.stringify(x));
const sameList = (a, b) => JSON.stringify(a) === JSON.stringify(b);
const milli = (x) => Math.round(x * 1000) / 1000;

// A note pushed off the keyboard comes back by octaves, so it stays in the key.
function fold(note, [low, high]) {
  while (note > high) note -= 12;
  while (note < low) note += 12;
  return note;
}

// The first event at or after time t (events are in playing order).
function indexAt(events, t) {
  let lo = 0, hi = events.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (events[mid][0] < t) lo = mid + 1; else hi = mid;
  }
  return lo;
}

// Where each pedal stands after the first `count` events: what a player who had played up to
// here would have their feet doing.
function pedalsAfter(events, count) {
  const down = new Map();
  for (let i = 0; i < count; i++) {
    const [, kind, a, b] = events[i];
    if (kind === "cc" && PEDALS.includes(a)) down.set(a, b);
  }
  return down;
}

function checkVolume(volume) {
  if (!isNumber(volume) || volume < 0 || volume > 127) {
    throw new Error(`volume is from 0 to 127, not ${show(volume)}`);
  }
  return volume;
}

function checkTranspose(transpose) {
  if (!Number.isInteger(transpose) || Math.abs(transpose) > TRANSPOSE) {
    throw new Error(`transpose is a whole number of half steps from -${TRANSPOSE} to ${TRANSPOSE}, not ${show(transpose)}`);
  }
  return transpose;
}

function checkSpeed(speed) {
  if (!isNumber(speed) || speed < SPEEDS[0] || speed > SPEEDS[1]) {
    throw new Error(`speed is from ${SPEEDS[0]} to ${SPEEDS[1]}, not ${show(speed)}`);
  }
  return speed;
}

function checkTime(what, t) {
  if (!isNumber(t) || t < 0) throw new Error(`${what} is a time of 0 or more seconds, not ${show(t)}`);
  return t;
}

// The hands to play: null for everything, or some of the hands the piece has.
function checkHands(hands, pieceHands) {
  if (hands === null) return null;
  const ok = Array.isArray(hands) && hands.length > 0 && hands.every((h) => pieceHands.includes(h));
  if (!ok) {
    throw new Error(`hands is null (everything) or some of the piece's hands ${show(pieceHands)}, not ${show(hands)}`);
  }
  return [...hands];
}

function checkEvents(events) {
  if (!Array.isArray(events)) throw new Error(`events is a list of [time, kind, a, b, staff?], not ${show(events)}`);
  events.forEach((e, i) => {
    const ok = Array.isArray(e) && isNumber(e[0]) && KINDS.includes(e[1]) && isNumber(e[2]);
    if (!ok) throw new Error(`events[${i}] is not [time, "on" | "off" | "cc", a, b, staff?]: ${show(e)}`);
  });
  return events;
}

// --- Transport -----------------------------------------------------------------------------------

/**
 * Plays a loaded piece into an output, on a clock.
 *
 * All times a caller sees (`at`, `seek`, `pos`, `duration`) are the piece's own: they do not
 * change with speed. Bad values are refused by throwing; a refused call changes nothing.
 *
 * `onchange(state)` is called when something a report should carry changes — not on every tick —
 * and with `ended: true` once when the piece plays out. `ended` is only ever true in that one
 * call: `state()` afterwards says `playing: false, ended: false`, so nobody is told twice.
 */
export class Transport {
  constructor({ output, clock = defaultClock, setTimer = defaultSetTimer, clearTimer = defaultClearTimer } = {}) {
    if (!output) throw new Error("a Transport needs an output to play into");
    this.output = output;
    this.onchange = () => {};
    this._clock = clock;
    this._setTimer = setTimer;
    this._clearTimer = clearTimer;
    this._volume = 100;
    this._timer = null;
    this._forget();
  }

  _forget() {
    this._piece = null;
    this._events = [];
    this._duration = 0;
    this._end = 0;                   // when the piece is over: its duration, or its last event if later
    this._pieceHands = [];
    this._hands = null;              // the staves to play; null is everything
    this._transpose = 0;
    this._speed = 1;
    this._playing = false;
    this._pos = 0;                   // the playhead while paused
    this._anchor = { clock: 0, pos: 0 };   // while playing: the clock time at which the piece was at pos
    this._next = 0;                  // the next event to hand to the output
    this._error = null;
  }

  // --- what is loaded -------------------------------------------------------------------------

  load({ piece, events, duration, hands } = {}, { at = 0, transpose = 0, speed = 1, play = false, handsPlaying = null } = {}) {
    if (typeof piece !== "string" || !piece) throw new Error(`load needs the piece's id, not ${show(piece)}`);
    checkEvents(events);
    if (!isNumber(duration) || duration < 0) throw new Error(`duration is the piece's length in seconds, not ${show(duration)}`);
    const pieceHands = Array.isArray(hands) ? [...hands] : [];
    checkTime("at", at);
    checkTranspose(transpose);
    checkSpeed(speed);
    const playing = checkHands(handsPlaying, pieceHands);

    this._halt();
    this._forget();
    this._piece = piece;
    this._events = events;
    this._duration = duration;
    this._end = Math.max(duration, events.length ? events[events.length - 1][0] : 0);
    this._pieceHands = pieceHands;
    this._hands = playing;
    this._transpose = transpose;
    this._speed = speed;
    this._pos = Math.min(at, duration);
    this.output.setVolume(this._volume);          // the output may be new; the volume is ours to keep
    if (play) this._run();
    this._changed();
  }

  // --- transport --------------------------------------------------------------------------------

  play() {
    this._needPiece("play");
    if (this._playing) return;
    if (this._pos >= this._end) this._pos = 0;    // played out: play again is from the top
    this._error = null;
    this._run();
    this._changed();
  }

  pause() {
    if (!this._playing) return;
    this._pos = this._position();
    this._playing = false;
    this._halt();
    this._changed();
  }

  stop() {
    this._halt();
    this._forget();
    this._changed();
  }

  seek(t) {
    checkTime("seek", t);
    this._needPiece("seek");
    this._halt();
    this._pos = Math.min(t, this._duration);
    if (this._playing) this._run();
    this._changed();
  }

  /** Any of { transpose, speed, hands, volume }; from where the piece now is. */
  set(settings = {}) {
    const next = this._checked(settings);
    const rekey = next.transpose !== this._transpose || !sameList(next.hands, this._hands);
    const retime = next.speed !== this._speed;
    const revolume = next.volume !== this._volume;
    if (!rekey && !retime && !revolume) return;

    const pos = this._position();
    // Other notes are about to sound: what is ringing in the old key, or the hand now left
    // out, has to stop first. A change of speed alone leaves the sound as it is.
    if (rekey && this._playing) this._halt();
    this._transpose = next.transpose;
    this._hands = next.hands;
    this._speed = next.speed;
    if (revolume) {
      this._volume = next.volume;
      this.output.setVolume(next.volume);
    }
    if (this._playing) {
      this._pos = pos;
      if (rekey) this._run();
      else this._anchor = { clock: this._clock(), pos };   // same bar, new speed from here on
    }
    this._changed();
  }

  _checked(settings) {
    const next = {
      transpose: this._transpose, speed: this._speed, hands: this._hands, volume: this._volume,
    };
    for (const [key, value] of Object.entries(settings)) {
      if (!(key in next)) {
        throw new Error(`unknown setting ${show(key)} — the settings are transpose, speed, hands and volume`);
      }
      if (value === undefined) continue;
      if (key === "transpose") next.transpose = checkTranspose(value);
      if (key === "speed") next.speed = checkSpeed(value);
      if (key === "volume") next.volume = checkVolume(value);
      if (key === "hands") next.hands = checkHands(value, this._pieceHands);
    }
    return next;
  }

  state() {
    return {
      piece: this._piece,
      playing: this._playing,
      pos: milli(Math.min(this._duration, this._position())),
      duration: this._duration,
      transpose: this._transpose,
      speed: this._speed,
      hands: this._hands ? [...this._hands] : null,
      volume: this._volume,
      ended: false,
      error: this._error,
    };
  }

  // --- the works --------------------------------------------------------------------------------

  _needPiece(what) {
    if (this._piece === null) throw new Error(`cannot ${what}: nothing is loaded`);
  }

  _changed(extra = {}) {
    this.onchange({ ...this.state(), ...extra });
  }

  // Where the piece is at clock time `now`, in its own time.
  _position(now = this._clock()) {
    if (!this._playing) return this._pos;
    return this._anchor.pos + (now - this._anchor.clock) * this._speed;
  }

  // The clock time at which piece time t is due.
  _due(t) {
    return this._anchor.clock + (t - this._anchor.pos) / this._speed;
  }

  // Stop handing events over and make the instrument quiet. The output takes back whatever it
  // was handed for the near future, so nothing of the old position sounds after this.
  _halt() {
    if (this._timer !== null) this._clearTimer(this._timer);
    this._timer = null;
    this.output.silence();
  }

  // Start (or start again) from this._pos: feet back on the pedals as they would be here, then
  // every event from here on. Notes that began before this point are not struck again.
  _run() {
    if (this._timer !== null) this._clearTimer(this._timer);
    const now = this._clock();
    this._playing = true;
    this._anchor = { clock: now, pos: this._pos };
    this._next = indexAt(this._events, this._pos);
    try {
      for (const [pedal, value] of pedalsAfter(this._events, this._next)) {
        if (value > 0) this.output.send("cc", pedal, value, now);
      }
    } catch (err) {
      return this._fail(err);
    }
    this._tick();
  }

  // Hand over everything due within the look-ahead, each with the exact time it is due. The
  // timer only has to be roughly on time: the output schedules on the timestamps.
  _tick() {
    this._timer = null;
    const now = this._clock();
    const horizon = this._position(now + LOOKAHEAD);
    try {
      while (this._next < this._events.length && this._events[this._next][0] <= horizon) {
        this._hand(this._events[this._next++]);
      }
    } catch (err) {
      return this._fail(err);
    }
    if (this._next >= this._events.length && this._position(now) >= this._end) return this._finish();
    this._timer = this._setTimer(() => this._tick(), TICK_MS);
  }

  _hand([time, kind, a, b, staff]) {
    if (kind !== "cc") {
      if (this._hands && staff != null && !this._hands.includes(staff)) return;
      a = fold(a + this._transpose, this.output.range ?? [LOW, HIGH]);
    }
    this.output.send(kind, a, b ?? 0, this._due(time));
  }

  _finish() {
    this._playing = false;
    this._pos = this._duration;
    this._changed({ ended: true });
  }

  // The output threw while playing. Nobody is on the stack to catch it (this runs from a
  // timer), so stop where we are and say so in the state.
  _fail(err) {
    this._pos = Math.min(this._duration, this._position());
    this._playing = false;
    this._error = `the output failed: ${err.message}`;
    try { this._halt(); } catch { /* it is already broken; the error above is the one to report */ }
    this._changed();
  }
}

// --- SynthOutput -----------------------------------------------------------------------------------

// One sample every minor third, A0 to C8: MIDI 21, 24 … 108 (piano-samples/README.md).
const SAMPLE_NOTES = Array.from({ length: 30 }, (_, i) => LOW + 3 * i);
const SAMPLE_LETTERS = { 0: "C", 3: "Ds", 6: "Fs", 9: "A" };
const sampleFile = (note) => `${SAMPLE_LETTERS[note % 12]}${Math.floor(note / 12) - 1}.mp3`;

const RELEASE = 0.12;                // s: how long a damped string takes to go quiet
const SOFT = 0.7;                    // what the soft pedal leaves of a note's loudness
const velocityGain = (velocity) => (Math.max(1, Math.min(127, velocity)) / 127) ** 1.7;
const volumeGain = (volume) => (volume / 127) ** 2;

// Safari took the promise form of decodeAudioData late; asking both ways works everywhere.
function decode(context, data) {
  return new Promise((resolve, reject) => {
    const promise = context.decodeAudioData(data, resolve, reject);
    if (promise && promise.then) promise.then(resolve, reject);
  });
}

/**
 * This device's speakers: a sampled grand piano on WebAudio (the Salamander Grand, see
 * piano-samples/README.md for the attribution the licence asks for).
 *
 * `ready()` must be called from a user gesture: browsers only let sound start from one. It
 * creates/resumes the AudioContext, then fetches and decodes the samples. It resolves when every
 * second sample is decoded — enough to play any note within three half steps of a real sample —
 * and the rest keep arriving behind it (`loaded` resolves when all have been tried; `missing`
 * lists any that failed). A note is played from the nearest sample that has arrived, sped up or
 * slowed down to pitch. Notes sent before `ready()` are dropped: there is nothing to play them on.
 *
 * Time. `send(..., when)` takes `when` on the Transport's clock (seconds). An AudioContext keeps
 * its own clock, so each send reads both clocks at that moment and schedules at
 * `context.currentTime + (when - clock())`. Measuring the offset on every send, rather than
 * once, means a context that was suspended for a while, or two clocks that drift, cannot put
 * the music out; and the events of one tick are sent within microseconds of each other, so they
 * keep their spacing exactly. A `when` already past plays now.
 */
export class SynthOutput {
  constructor({ context = null, baseUrl, fetch = defaultFetch, clock = defaultClock, name = "This device" } = {}) {
    this.name = name;
    this.kind = "speakers";
    this.range = [LOW, HIGH];
    this.context = context;
    this.baseUrl = String(baseUrl ?? new URL("piano-samples/", import.meta.url)).replace(/\/?$/, "/");
    this.loaded = null;              // settles when every sample has been fetched or has failed
    this.missing = [];               // "Ds4.mp3: HTTP 404" for each sample that could not be had
    this._fetch = fetch;
    this._clock = clock;
    this._volume = 100;
    this._master = null;             // the volume knob; exists once ready() has run
    this._buffers = new Map();       // sample note -> decoded AudioBuffer
    this._enough = null;             // the promise ready() hands back
    this._voices = new Map();        // note -> the voice that would answer its note-off
    this._live = new Set();          // every voice that may still make sound, releasing ones too
    this._liftPedals();
  }

  ready() {
    // Everything up to resume() runs before the first await, so it is still inside the gesture.
    try {
      this.context ??= new (globalThis.AudioContext ?? globalThis.webkitAudioContext)();
      this._plugIn();
      const resumed = this.context.state === "running" ? null : this.context.resume();
      this._enough ??= this._fetchSamples();
      return Promise.resolve(resumed).then(() => this._enough);
    } catch (err) {
      return Promise.reject(err);
    }
  }

  _plugIn() {
    if (this._master) return;
    this._master = this.context.createGain();
    this._master.gain.value = volumeGain(this._volume);
    this._master.connect(this.context.destination);
  }

  _fetchSamples() {
    const first = SAMPLE_NOTES.filter((_, i) => i % 2 === 0);
    const rest = SAMPLE_NOTES.filter((_, i) => i % 2 === 1);
    const enough = Promise.all(first.map((n) => this._fetchSample(n))).then(() => {
      if (this._buffers.size > 0) return;
      this._enough = null;                         // so that another ready() tries again
      throw new Error(`none of the piano samples could be loaded from ${this.baseUrl} (${this.missing[0]})`);
    });
    this.loaded = enough.then(() => Promise.all(rest.map((n) => this._fetchSample(n))), () => {}).then(() => {});
    return enough;
  }

  // One sample, fetched and decoded. A failure is written down in `missing` rather than thrown:
  // its neighbours cover for it.
  async _fetchSample(note) {
    const file = sampleFile(note);
    try {
      const reply = await this._fetch(this.baseUrl + file);
      if (!reply.ok) throw new Error(`HTTP ${reply.status}`);
      this._buffers.set(note, await decode(this.context, await reply.arrayBuffer()));
    } catch (err) {
      this.missing.push(`${file}: ${err.message}`);
    }
  }

  // The nearest sample that has arrived; of two equally near, the lower.
  _sampleFor(note) {
    for (let d = 0; d <= HIGH - LOW; d++) {
      if (this._buffers.has(note - d)) return note - d;
      if (this._buffers.has(note + d)) return note + d;
    }
    return null;
  }

  send(kind, a, b, when) {
    if (!KINDS.includes(kind)) throw new Error(`a piano has no ${show(kind)} event (on, off, cc)`);
    const t = this._master ? this._audioTime(when) : 0;
    if (kind === "cc") this._pedal(a, b, t);
    else if (!this._master) return;
    else if (kind === "on") this._strike(a, b, t);
    else this._lift(a, t);
  }

  _audioTime(when) {
    const now = this.context.currentTime;
    return when == null ? now : Math.max(now, now + (when - this._clock()));
  }

  _strike(note, velocity, t) {
    const sample = this._sampleFor(note);
    if (sample === null) return;
    const again = this._voices.get(note);
    if (again) this._release(again, t);            // the hammer lands on a string already ringing

    const source = this.context.createBufferSource();
    source.buffer = this._buffers.get(sample);
    source.playbackRate.value = 2 ** ((note - sample) / 12);
    const gain = this.context.createGain();
    gain.gain.setValueAtTime(velocityGain(velocity) * (this._soft ? SOFT : 1), t);
    source.connect(gain);
    gain.connect(this._master);
    source.start(t);

    const voice = { note, source, gain, start: t, keyDown: true, caught: false, released: false };
    source.onended = () => { this._live.delete(voice); gain.disconnect(); };
    this._voices.set(note, voice);
    this._live.add(voice);
  }

  // The key comes up. The damper falls unless a pedal is holding it off the string.
  _lift(note, t) {
    const voice = this._voices.get(note);
    if (!voice) return;
    voice.keyDown = false;
    if (!this._sustain && !voice.caught) this._release(voice, t);
  }

  _release(voice, t) {
    if (voice.released) return;
    voice.released = true;
    voice.gain.gain.setTargetAtTime(0, t, RELEASE / 3);    // three time constants: quiet in RELEASE
    voice.source.stop(t + RELEASE * 2);
    if (this._voices.get(voice.note) === voice) this._voices.delete(voice.note);
  }

  _pedal(pedal, value, t) {
    const down = value >= 64;
    if (pedal === 64) {
      this._sustain = down;
      if (!down) this._dampWhere((v) => !v.keyDown && !v.caught, t);
    } else if (pedal === 66) {
      // Sostenuto catches the notes held at the moment it goes down, and only those.
      if (down && !this._sostenuto) for (const v of this._voices.values()) v.caught = v.keyDown;
      if (!down) {
        const caught = [...this._voices.values()].filter((v) => v.caught);
        for (const v of caught) v.caught = false;
        if (!this._sustain) for (const v of caught) if (!v.keyDown) this._release(v, t);
      }
      this._sostenuto = down;
    } else if (pedal === 67) {
      this._soft = down;                           // heard on the notes struck from now on
    }
  }

  _dampWhere(test, t) {
    for (const voice of [...this._voices.values()]) if (test(voice)) this._release(voice, t);
  }

  _liftPedals() {
    this._sustain = false;
    this._sostenuto = false;
    this._soft = false;
  }

  silence() {
    this._liftPedals();
    if (!this._master) return;
    const now = this.context.currentTime;
    for (const voice of this._live) {
      if (voice.start > now) {
        voice.gain.disconnect();                   // handed over but not begun: it never sounds
        voice.source.stop();
      } else {
        voice.gain.gain.cancelScheduledValues(now);
        voice.gain.gain.setTargetAtTime(0, now, 0.015);    // a quick fade, not a click
        voice.source.stop(now + 0.1);
      }
    }
    this._live.clear();
    this._voices.clear();
  }

  setVolume(volume) {
    this._volume = checkVolume(volume);
    if (this._master) this._master.gain.setTargetAtTime(volumeGain(volume), this.context.currentTime, 0.02);
  }
}

// --- MidiOutput ------------------------------------------------------------------------------------

const NOTE_ON = 0x90, NOTE_OFF = 0x80, CONTROL = 0xb0;   // channel 1
const CC_VOLUME = 7, CC_ALL_NOTES_OFF = 123;

/**
 * An instrument plugged into this device: a Web MIDI `MIDIOutput` port, channel 1.
 *
 * Web MIDI timestamps are milliseconds on performance.now()'s timeline, which is the Transport's
 * default clock in seconds, so `when` becomes `when * 1000`. A Transport on another clock needs
 * `toTimestamp(when) -> ms` to match.
 *
 * `range` is the keyboard notes are folded into when transposed; it defaults to a piano's 88
 * keys (most of what gets plugged in is a piano). Pass `{ range: [0, 127] }` for all of MIDI.
 */
export class MidiOutput {
  constructor(port, { range = [LOW, HIGH], toTimestamp = (when) => when * 1000, now } = {}) {
    if (!port || typeof port.send !== "function") throw new Error("a MidiOutput needs a Web MIDI output port");
    this.port = port;
    this.name = port.name || "MIDI instrument";
    this.kind = "midi";
    this.range = range;
    this._toTimestamp = toTimestamp;
    this._now = now ?? (() => globalThis.performance?.now() ?? 0);
    this._struck = new Set();        // every note struck since the last silence
    this._latest = -Infinity;        // the latest timestamp handed to the port
  }

  ready() {
    return Promise.resolve(this.port.open?.()).then(() => {});
  }

  send(kind, a, b, when) {
    const status = { on: NOTE_ON, off: NOTE_OFF, cc: CONTROL }[kind];
    if (status === undefined) throw new Error(`MIDI output has no ${show(kind)} event (on, off, cc)`);
    if (kind === "on") this._struck.add(a);
    const bytes = [status, a & 0x7f, kind === "off" ? 0 : b & 0x7f];
    if (when == null) return this.port.send(bytes);
    const timestamp = this._toTimestamp(when);
    this._latest = Math.max(this._latest, timestamp);
    this.port.send(bytes, timestamp);
  }

  // Notes off, pedals up, now. Every note struck gets its own note-off as well as the
  // all-notes-off message, because not every instrument honours that one.
  silence() {
    this.port.clear?.();                           // take back what is queued in the port
    this._quiet(undefined);
    // Firefox has no clear(): a note-on queued a moment ahead would still sound, and hang. So
    // say it all again just after the last thing queued.
    if (!this.port.clear && this._latest > this._now()) this._quiet(this._latest + 1);
    this._struck.clear();
    this._latest = -Infinity;
  }

  _quiet(timestamp) {
    const say = (bytes) => (timestamp === undefined ? this.port.send(bytes) : this.port.send(bytes, timestamp));
    for (const pedal of PEDALS) say([CONTROL, pedal, 0]);
    for (const note of this._struck) say([NOTE_OFF, note & 0x7f, 0]);
    say([CONTROL, CC_ALL_NOTES_OFF, 0]);
  }

  setVolume(volume) {
    this.port.send([CONTROL, CC_VOLUME, Math.round(checkVolume(volume))]);
  }
}

/**
 * The MIDI outputs this browser can see: [{ id, name, port }]. Empty when there is no Web MIDI
 * here or the user said no — not being able to list instruments is not an error for the page.
 */
export async function listMidiOutputs(navigatorLike = globalThis.navigator) {
  try {
    if (typeof navigatorLike?.requestMIDIAccess !== "function") return [];
    const access = await navigatorLike.requestMIDIAccess();
    return [...access.outputs.values()].map((port) => ({ id: port.id, name: port.name, port }));
  } catch {
    return [];
  }
}

// --- DeviceLink --------------------------------------------------------------------------------------

const HEARTBEAT_MS = 5000;           // a report at least this often while playing
const RETRY_MS = [1000, 30000];      // the first wait before reconnecting, and the longest

/**
 * The protocol client. Opens the command stream, carries each command out on the transport in
 * the order they came (a load waits for its events before the next command runs), and reports
 * the transport's state: after every command, on every other change (the piece ending), and
 * every 5 s while playing.
 *
 * `state.n` is the last command carried out. A command that could not be carried out leaves `n`
 * where it was and sets `state.error`, which stays until the next command that works.
 *
 * The link takes over `transport.onchange`; a page that wants the changes too sets `onstate`.
 * `onerror(err)` hears what cannot go in a report: a report the server refused or never got.
 *
 * When the stream drops, the server counts this device as off and what was playing as over, so
 * the transport is stopped rather than left playing something the server no longer knows about;
 * then the stream is reopened after 1 s, 2 s, 4 s … up to 30 s.
 */
export class DeviceLink {
  constructor({ id, kind, name, transport, base = "", EventSource, fetch = defaultFetch,
                setTimer = defaultSetTimer, clearTimer = defaultClearTimer } = {}) {
    if (!id || !kind || !transport) throw new Error("a DeviceLink needs an id, a kind and a transport");
    this.id = id;
    this.kind = kind;
    this.name = name ?? "";
    this.transport = transport;
    this.base = base;
    this.n = 0;                      // the last command carried out
    this.error = null;               // why the last command could not be
    this.onstate = () => {};
    this.onerror = (err) => globalThis.console?.warn("piano device:", err);
    this._EventSource = EventSource;
    this._fetch = fetch;
    this._setTimer = setTimer;
    this._clearTimer = clearTimer;
    this._stream = null;
    this._closed = true;
    this._seq = 0;
    this._queue = Promise.resolve();
    this._muted = 0;                 // above 0 while a command is being carried out
    this._heartbeat = null;
    this._retry = null;
    this._wait = RETRY_MS[0];
    transport.onchange = (state) => {
      this.onstate(state);
      if (!this._muted) this._report(state);      // a command reports once, itself, when it is done
    };
  }

  connect() {
    this._closed = false;
    this._open();
  }

  close() {
    this._closed = true;
    this._drop();
    if (this._retry !== null) this._clearTimer(this._retry);
    this._retry = null;
  }

  /** Resolves when every command received so far has been carried out and reported. */
  idle() {
    return this._queue;
  }

  // --- the stream -------------------------------------------------------------------------------

  _open() {
    const Source = this._EventSource ?? globalThis.EventSource;
    const query = `device=${encodeURIComponent(this.id)}&kind=${encodeURIComponent(this.kind)}&name=${encodeURIComponent(this.name)}`;
    const stream = new Source(`${this.base}api/device/stream?${query}`);
    this._stream = stream;
    const mine = (fn) => (...args) => { if (this._stream === stream) fn(...args); };
    stream.onopen = mine(() => { this._wait = RETRY_MS[0]; });
    stream.onmessage = mine((message) => {
      this._wait = RETRY_MS[0];
      this._queue = this._queue.then(() => this._carryOut(message.data));
    });
    // The browser would retry by itself, at its own pace and without telling us; we close and
    // reopen ourselves so that the music stops and the waits grow.
    stream.onerror = mine(() => {
      this._drop();
      this._retry = this._setTimer(() => { this._retry = null; if (!this._closed) this._open(); }, this._wait);
      this._wait = Math.min(this._wait * 2, RETRY_MS[1]);
    });
  }

  // The stream is gone: for the server this device is now off and its music over. Make it so.
  _drop() {
    const stream = this._stream;
    this._stream = null;             // first, so that stopping does not try to report
    stream?.close();
    this._beat(false);
    this.transport.stop();
  }

  // --- commands ---------------------------------------------------------------------------------

  async _carryOut(line) {
    let command = null;
    try {
      command = this._parse(line);
      await this._do(command);
      this.n = command.n ?? this.n;
      this.error = null;
    } catch (err) {
      this.error = err.message;
    }
    this._report();
  }

  _parse(line) {
    let command;
    try { command = JSON.parse(line); } catch { command = null; }
    if (!command || typeof command.cmd !== "string") {
      throw new Error(`a line on the stream that is not a command: ${String(line).slice(0, 80)}`);
    }
    return command;
  }

  async _do(command) {
    const t = this.transport;
    const { n, cmd, ...rest } = command;
    const steps = {
      hello: () => {},                             // the answer is the report that follows
      load: () => this._load(command),
      play: () => this._quietly(() => t.play()),
      pause: () => this._quietly(() => t.pause()),
      stop: () => this._quietly(() => t.stop()),
      seek: () => this._quietly(() => t.seek(rest.t)),
      set: () => this._quietly(() => t.set(rest)),
    };
    if (!Object.hasOwn(steps, cmd)) {
      throw new Error(`unknown command ${show(cmd)} — the commands are ${Object.keys(steps).join(", ")}`);
    }
    try {
      await steps[cmd]();
    } catch (err) {
      throw new Error(`${cmd}: ${err.message}`);
    }
  }

  // A load that fails leaves nothing loaded: the piece that was asked for cannot play, and the
  // one before it is not what anyone wants to hear any more.
  async _load(command) {
    try {
      const body = await this._events(command.events);
      this._quietly(() => this.transport.load(
        { piece: command.piece, events: body.events, duration: body.duration ?? command.duration, hands: body.hands },
        {
          at: command.at ?? 0, transpose: command.transpose ?? 0, speed: command.speed ?? 1,
          play: Boolean(command.play), handsPlaying: command.hands ?? null,
        },
      ));
    } catch (err) {
      this._quietly(() => this.transport.stop());
      throw err;
    }
  }

  async _events(url) {
    if (typeof url !== "string" || !url) throw new Error(`no events URL (${show(url)})`);
    const reply = await this._fetch(this._resolve(url), { credentials: "same-origin" });
    if (!reply.ok) throw new Error(`could not fetch the events: HTTP ${reply.status}`);
    return reply.json();
  }

  // The server gives the events as a path from its root; `base` says where that root is.
  _resolve(url) {
    if (!this.base || /^[a-z]+:/i.test(url)) return url;
    return this.base.replace(/\/$/, "") + (url.startsWith("/") ? url : `/${url}`);
  }

  _quietly(fn) {
    this._muted++;
    try { return fn(); } finally { this._muted--; }
  }

  // --- reports ----------------------------------------------------------------------------------

  _report(state = this.transport.state()) {
    if (!this._stream) return;       // off, as far as the server is concerned; nobody to tell
    const report = {
      device: this.id,
      seq: ++this._seq,
      state: { ...state, error: this.error ?? state.error, n: this.n },
    };
    this._beat(state.playing);
    let sent;
    try {
      sent = Promise.resolve(this._fetch(`${this.base}api/device/report`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(report),
      }));
    } catch (err) {
      sent = Promise.reject(err);
    }
    sent.then((reply) => {
      if (!reply.ok) throw new Error(`the server refused report ${report.seq}: HTTP ${reply.status}`);
    }).catch((err) => this.onerror(err));
  }

  // While playing, the next report is due 5 s after the last one, whatever caused that one.
  _beat(playing) {
    if (this._heartbeat !== null) this._clearTimer(this._heartbeat);
    this._heartbeat = playing
      ? this._setTimer(() => { this._heartbeat = null; this._report(); }, HEARTBEAT_MS)
      : null;
  }
}
