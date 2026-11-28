// The bar editor's arithmetic (web/bargrammar.js), a port of Saxy's barGrammar.ts.
import { test } from "node:test";
import assert from "node:assert/strict";
import { beatsOf, beatsLine, tokensOf, meterBeats, voicesOf } from "../web/bargrammar.js";

test("lengths add up in the meter's beats", () => {
  for (const [text, meter, beats] of [
    ["C4/q E4/q D4/h", "4/4", 4], ["C4/q E4 D4", "4/4", 3], ["[C3 G3]/q Eb4/e F4/e r/q G4/q.~", "4/4", 4.5],
    ["r/w", "4/4", 4], ["C4/e D4 E4 F#4 G4 A4", "6/8", 6], ["C4/q..", "4/4", 1.75], ["", "3/4", 0],
    ["C4", "4/4", undefined], ["H4/q", "4/4", undefined], ["C4/q", "common", undefined], ["C4/q/", "4/4", undefined]]) {
    assert.equal(beatsOf(text, meter), beats, `${text} in ${meter}`);
  }
});

test("the line under the field", () => {
  assert.equal(beatsLine("C4/q E4/q", "4/4"), "4/4 · 2 beats so far");
  assert.equal(beatsLine("C4/q", "4/4"), "4/4 · 1 beat so far");
  assert.equal(beatsLine("C4/q E4/e", "4/4"), "4/4 · 1½ beats so far");
  assert.equal(beatsLine("C4/", "4/4"), "4/4 · can’t add this up yet");
  assert.deepEqual(tokensOf("[C4 E4]/q~ r"), ["[C4 E4]/q~", "r"]);
  assert.equal(meterBeats("6/8"), 6);
});

// Saxy's table of cases (saxy2: backend/barpencil/testdata/beats.json, copied here by
// image/build-barpencil.sh at the pinned commit): its Go grammar, its page and this page all pass it.
import { readFileSync } from "node:fs";
const near = (a, b) => (a == null || b == null ? a == b : Math.abs(a - b) < 1e-9);       // sums in thirds

test("Saxy's table of beats cases", () => {
  const { cases } = JSON.parse(readFileSync(new URL("./beats.json", import.meta.url), "utf8"));
  assert.ok(cases.length >= 56);
  for (const c of cases) {
    const say = `${JSON.stringify(c.text)} in ${c.meter}`;
    if ("voices" in c) {
      const got = voicesOf(c.text, c.meter).map(b => b ?? null);
      assert.ok(got.length === c.voices.length && got.every((g, i) => near(g, c.voices[i])), `${say}: ${JSON.stringify(got)} for ${JSON.stringify(c.voices)}`);
    } else assert.ok(near(beatsOf(c.text, c.meter) ?? null, c.beats), `${say}: ${beatsOf(c.text, c.meter)} for ${c.beats}`);
  }
});

test("triplets in the line under the field", () => {
  assert.equal(beatsLine("C4/e3 D4 E4", "4/4"), "4/4 · 1 beat so far");
  assert.equal(beatsLine("C4/q D4/e3 E4/e3", "4/4"), "4/4 · 1⅔ beats so far");
  assert.equal(beatsLine("C4/q.3", "4/4"), "4/4 · can’t add this up yet");
});

test("the line under the field, with voices", () => {
  assert.equal(beatsLine("C4/h D4/h | s/h E4/q", "4/4"), "4/4 · 4 + 3 beats so far, voice by voice");
  assert.equal(beatsLine("C4/w | ", "4/4"), "4/4 · can’t add this up yet");
  assert.equal(beatsLine("C3/h s/h", "4/4"), "4/4 · 4 beats so far");
});
