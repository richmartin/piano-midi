// Correcting a misread bar, through the UI: turn on "Correct a bar", see which bars the reader
// doubted, open one, see it as printed and as read, retype it with the beats adding up as you
// type, apply, and see the page redrawn from the corrected score. Run: npm test (in web-test/).
// The editing itself is Saxy's barpencil: the real program (image/build-barpencil.sh native builds it).
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { start, clickBar as click } from "./harness.mjs";

let h, page, base, data;
before(async () => { h = await start(); page = h.page; base = h.base; data = h.data; });
after(async () => { await h?.stop(); });
const clickBar = n => click(page, n);
const shot = async name => process.env.SHOT && page.screenshot({ path: join(process.env.SHOT, name), fullPage: true });

test("the doubted bars are marked once correcting is on, and a click then opens the bar instead of playing from it", async () => {
  await page.goto(`${base}/#/scores`);
  await page.getByRole("link", { name: "open the score" }).click();
  await page.waitForSelector("#sheet-paper svg g.measure");
  assert.equal(await page.locator(".sheet-doubt").count(), 0);
  const toggle = page.getByRole("button", { name: "Correct a bar" });
  await toggle.click();
  assert.equal(await toggle.getAttribute("aria-pressed"), "true");
  assert.equal(await page.locator(".sheet-doubt").count(), 1);
  assert.equal(await page.locator(".sheet-doubt").getAttribute("data-n"), "2");
  assert.match(await page.locator("#sheet-edit-note").textContent(), /1 bar was hard to read/);
  await clickBar(2);
  const pencil = page.getByRole("dialog");
  await pencil.waitFor();
  assert.match(await pencil.locator("h2").textContent(), /Bar 2/);
});

test("the bar is shown as printed and as read, with a field for each hand", async () => {
  const pencil = page.getByRole("dialog");
  await pencil.locator("#pencil-read svg g.note").first().waitFor();
  assert.equal(await pencil.locator("#pencil-read svg g.note").count(), 2);
  const img = pencil.locator("#pencil-print img");
  assert.match(new URL(await img.getAttribute("src"), base).pathname, /^\/api\/score_page\/score-[a-z0-9-]+\/1\.png$/);
  await page.waitForFunction(() => document.querySelector("#pencil-print img").naturalWidth === 1240);
  // the crop: the frame shows the bar's box (with a margin), not the whole page
  const frame = await pencil.locator("#pencil-print .pencil-crop").boundingBox(), whole = await img.boundingBox();
  assert.ok(whole.width > frame.width * 2.5, "the page is scaled up behind a frame the size of the bar");
  assert.match(await pencil.locator("#pencil-why").textContent(), /no voice reaches the bar line/);
  assert.equal(await pencil.getByLabel("Right hand").inputValue(), "D5/w");
  assert.equal(await pencil.getByLabel("Left hand").inputValue(), "D3/w");
  assert.equal(await pencil.locator("#pencil-beats-1").textContent(), "4/4 · 4 beats so far");
  await shot("pencil-open.png");
});

test("the beats add up as you type, and what can't be written is refused in the editor's own words", async () => {
  const pencil = page.getByRole("dialog");
  await pencil.getByLabel("Right hand").fill("E5/h");
  assert.equal(await pencil.locator("#pencil-beats-1").textContent(), "4/4 · 2 beats so far");
  await pencil.locator("#pencil-error").filter({ hasText: "staff 1 adds up to 2 beats of 4" }).waitFor();
  // the picture still shows the bar as read, and says so: a changed note is not "not working"
  await pencil.locator("#pencil-read-cap").filter({ hasText: "As read · what you have typed can’t be drawn yet" }).waitFor();
  await pencil.getByRole("button", { name: "Apply" }).click();
  await pencil.locator("#pencil-error").filter({ hasText: "staff 1 adds up to 2 beats of 4" }).waitFor();
  assert.ok(await pencil.isVisible(), "a refused bar stays open");
  assert.ok(readFileSync(join(data, "scores", h.score, "score.musicxml"), "utf8")
    .includes("<step>D</step><octave>5</octave>"), "nothing was written");
});

test("a retyped bar is drawn as typed, applied, and the page shows the corrected score", async () => {
  const pencil = page.getByRole("dialog");
  // eighths within a beat are joined by a beam, with nothing typed for it (Rieding bar 7, as Rich typed it)
  await pencil.getByLabel("Right hand").fill("G4/q F#4/e G4/e B4/q A4/e G4/e");
  await page.waitForFunction(() => document.querySelectorAll("#pencil-read svg g.beam").length === 2);
  assert.equal(await pencil.locator("#pencil-read svg g.beam g.note").count(), 4, "notes 2-3 and 5-6 are beamed");
  // a slur is typed where it begins and ends, and drawn
  await pencil.getByLabel("Right hand").fill("G4/q( F#4/e G4/e) B4/q( A4/e G4/e)");
  assert.equal(await pencil.locator("#pencil-beats-1").textContent(), "4/4 · 4 beats so far");
  await page.waitForFunction(() => document.querySelectorAll("#pencil-read svg g.slur").length === 2);
  assert.equal(await pencil.locator("#pencil-error").textContent(), "");
  await pencil.getByLabel("Right hand").fill("G4/q( F#4/e( G4/e) B4/q A4/e G4/e");     // a second one opened inside the first
  await pencil.locator("#pencil-error").filter({ hasText: "a slur is already open" }).waitFor();
  await pencil.getByLabel("Right hand").fill("E5/h G5/h");
  await page.waitForFunction(() => document.querySelectorAll("#pencil-read svg g.note").length === 3);
  assert.equal(await pencil.locator("#pencil-error").textContent(), "");
  await shot("pencil-typed.png");
  await pencil.getByRole("button", { name: "Apply" }).click();
  await pencil.waitFor({ state: "hidden" });
  await page.waitForFunction(() => document.querySelectorAll("#sheet-paper g.note").length === 9, null, { timeout: 20000 });
  assert.equal(await page.locator('#sheet-paper g.measure[data-n="2"] g.note').count(), 3);
  assert.equal(await page.locator(".sheet-doubt").count(), 0, "a bar seen to is no longer doubted");
  assert.match(await page.locator("#sheet-edit-note").textContent(), /No bars are in doubt/);
  const sheet = await h.api("score_sheet", { id: h.score });
  assert.deepEqual(sheet.edited, [["P1", "2"]]);
  await shot("pencil-applied.png");
});

test("a bar a rewrite would take something from says so, cancel writes nothing, and with correcting off a click plays again", async () => {
  await clickBar(3);
  const pencil = page.getByRole("dialog");
  await pencil.waitFor();
  // the slur that begins in this bar is read into the field and so is kept; the fermata cannot be typed
  assert.equal(await pencil.getByLabel("Right hand").inputValue(), "E5/w(");
  const loses = await pencil.locator("#pencil-loses").textContent();
  assert.match(loses, /fermata/);
  assert.doesNotMatch(loses, /slur/);
  await pencil.getByRole("button", { name: "Cancel" }).click();
  await pencil.waitFor({ state: "hidden" });
  await page.getByRole("button", { name: "Correct a bar" }).click();
  assert.equal(await page.getByRole("button", { name: "Correct a bar" }).getAttribute("aria-pressed"), "false");
  await clickBar(3);
  await new Promise(r => setTimeout(r, 300));
  assert.equal(await page.getByRole("dialog").count(), 0);
});
