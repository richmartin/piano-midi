// Correcting a misread bar, through the UI: turn on "Correct a bar", see which bars the reader
// doubted, open one, see it as printed and as read, retype it with the beats adding up as you
// type, apply, and see the page redrawn from the corrected score. Run: npm test (in web-test/).
// The editing itself is Saxy's barpencil (a stand-in here, fake_barpencil.py, to the same contract).
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync, readFileSync, readdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright-core";

const here = dirname(fileURLToPath(import.meta.url));
const port = 20000 + Math.floor(Math.random() * 1000);
const base = `http://127.0.0.1:${port}`;
const python = process.env.PYTHON || join(here, "..", ".venv", "bin", "python");
let pianod, browser, page, data;

const clickBar = async n => {
  const b = await page.locator(`#sheet-paper g.measure[data-n="${n}"]`).boundingBox();
  await page.mouse.click(b.x + b.width / 2, b.y + b.height / 2);
};
const shot = async name => process.env.SHOT && page.screenshot({ path: join(process.env.SHOT, name), fullPage: true });

before(async () => {
  data = mkdtempSync(join(tmpdir(), "piano-e2e-"));
  pianod = spawn(python, [join(here, "harness.py"), String(port), data], { stdio: ["ignore", "pipe", "inherit"] });
  await new Promise((resolve, reject) => {
    pianod.stdout.on("data", b => String(b).includes("ready") && resolve());
    pianod.on("exit", c => reject(new Error(`pianod harness exited ${c}`)));
  });
  browser = await chromium.launch();
  page = await browser.newPage({ viewport: { width: 1200, height: 900 } });
  page.on("pageerror", e => { throw e; });
});

after(async () => {
  await browser?.close();
  pianod?.kill();
  rmSync(data, { recursive: true, force: true });
});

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
  await pencil.getByRole("button", { name: "Apply" }).click();
  await pencil.locator("#pencil-error").filter({ hasText: "staff 1 adds up to 2 beats of 4" }).waitFor();
  assert.ok(await pencil.isVisible(), "a refused bar stays open");
  assert.ok(readFileSync(join(data, "scores", readdirSync(join(data, "scores")).find(f => !f.includes(".")), "score.musicxml"), "utf8")
    .includes("<step>D</step><octave>5</octave>"), "nothing was written");
});

test("a retyped bar is drawn as typed, applied, and the page shows the corrected score", async () => {
  const pencil = page.getByRole("dialog");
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
  const sheet = await (await fetch(`${base}/api/score_sheet`, { method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ id: (await (await fetch(`${base}/api/scores`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" })).json()).scores[0].id }) })).json();
  assert.deepEqual(sheet.edited, [["P1", "2"]]);
  await shot("pencil-applied.png");
});

test("a bar a rewrite would take something from says so, cancel writes nothing, and with correcting off a click plays again", async () => {
  await clickBar(3);
  const pencil = page.getByRole("dialog");
  await pencil.waitFor();
  assert.match(await pencil.locator("#pencil-loses").textContent(), /slurs/);
  await pencil.getByRole("button", { name: "Cancel" }).click();
  await pencil.waitFor({ state: "hidden" });
  await page.getByRole("button", { name: "Correct a bar" }).click();
  assert.equal(await page.getByRole("button", { name: "Correct a bar" }).getAttribute("aria-pressed"), "false");
  await clickBar(3);
  await new Promise(r => setTimeout(r, 300));
  assert.equal(await page.getByRole("dialog").count(), 0);
});
