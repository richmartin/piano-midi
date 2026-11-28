// The bar editor's arithmetic (web/bargrammar.js), a port of Saxy's barGrammar.ts.
import { test } from "node:test";
import assert from "node:assert/strict";
import { beatsOf, beatsLine, tokensOf, meterBeats } from "../web/bargrammar.js";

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
