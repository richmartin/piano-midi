// Hairpins that make no sense are left out of what is drawn (web/scoretidy.js).
import { test } from "node:test";
import assert from "node:assert/strict";
import { tidyHairpins } from "../web/scoretidy.js";

const wedge = (type, staff = 1, number = "") => `<direction placement="below"><direction-type><wedge type="${type}"${number ? ` number="${number}"` : ""}/></direction-type><staff>${staff}</staff></direction>`;
const note = '<note><pitch><step>C</step><octave>4</octave></pitch><duration>4</duration></note>';
const part = (id, ...body) => `<part id="${id}"><measure number="1">${body.join("")}</measure></part>`;
const score = (...parts) => `<score-partwise>${parts.join("")}</score-partwise>`;
const count = (xml, type) => xml.split(`type="${type}"`).length - 1;

test("a hairpin that opens and stops is kept as it is", () => {
  const xml = score(part("P1", wedge("crescendo"), note, wedge("stop"), wedge("diminuendo"), note, wedge("stop")));
  assert.deepEqual(tidyHairpins(xml), { xml, dropped: 0 });
});

test("an opening that never stops, and a stop with nothing open, are left out; the notes stay", () => {
  const xml = score(part("P1", wedge("crescendo"), note, wedge("crescendo"), note, wedge("stop"), wedge("stop"), note, wedge("diminuendo"), note));
  const got = tidyHairpins(xml);
  assert.equal(got.dropped, 3);                                     // the first opening, the second stop, the last opening
  assert.equal(count(got.xml, "crescendo"), 1);
  assert.equal(count(got.xml, "stop"), 1);
  assert.equal(count(got.xml, "diminuendo"), 0);
  assert.equal(got.xml.split("<note>").length - 1, 4);
});

test("each staff, each numbered hairpin and each part is paired on its own", () => {
  const two = score(part("P1", wedge("crescendo", 1), wedge("diminuendo", 2), note, wedge("stop", 1), wedge("stop", 2)));
  assert.equal(tidyHairpins(two).dropped, 0);                       // one on each staff, overlapping: both fine
  const numbered = score(part("P1", wedge("crescendo", 1, "1"), wedge("crescendo", 1, "2"), note, wedge("stop", 1, "2"), wedge("stop", 1, "1")));
  assert.equal(tidyHairpins(numbered).dropped, 0);
  const parts = score(part("P1", wedge("crescendo"), note), part("P2", wedge("stop"), note));
  assert.equal(tidyHairpins(parts).dropped, 2);                     // not paired across parts
});

test("a direction that is not a hairpin is never touched", () => {
  const words = '<direction><direction-type><words>risoluto</words></direction-type><staff>1</staff></direction>';
  const xml = score(part("P1", words, wedge("stop"), note));
  const got = tidyHairpins(xml);
  assert.ok(got.xml.includes("risoluto") && got.dropped === 1);
});
