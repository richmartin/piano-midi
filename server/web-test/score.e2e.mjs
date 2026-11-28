// The score page, through the UI: open a score from the Scores list, see it engraved, choose a hand,
// a key and a speed, play it, and watch the page follow the piano. Run: npm test (in web-test/).
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright-core";

const here = dirname(fileURLToPath(import.meta.url));
const port = 18000 + Math.floor(Math.random() * 1000);
const base = `http://127.0.0.1:${port}`;
const python = process.env.PYTHON || join(here, "..", ".venv", "bin", "python");
let pianod, browser, page, data;

const state = async () => (await fetch(`${base}/api/state`)).json();
const until = async (what, cond, ms = 15000) => {
  const end = Date.now() + ms;
  for (;;) {
    const v = await cond();
    if (v) return v;
    if (Date.now() > end) assert.fail(`timed out waiting for ${what}`);
    await new Promise(r => setTimeout(r, 50));
  }
};

// A click in the middle of a printed bar, where there is only paper (as a finger would land).
const clickBar = async n => {
  const b = await page.locator(`#sheet-paper g.measure[data-n="${n}"]`).boundingBox();
  await page.mouse.click(b.x + b.width / 2, b.y + b.height / 2);
};

before(async () => {
  data = mkdtempSync(join(tmpdir(), "piano-e2e-"));
  pianod = spawn(python, [join(here, "harness.py"), String(port), data], { stdio: ["ignore", "pipe", "inherit"] });
  await new Promise((resolve, reject) => {
    pianod.stdout.on("data", b => String(b).includes("ready") && resolve());
    pianod.on("exit", c => reject(new Error(`pianod harness exited ${c}`)));
  });
  browser = await chromium.launch();
  page = await browser.newPage({ viewport: { width: 1200, height: 800 } });
  page.on("pageerror", e => { throw e; });
});

after(async () => {
  await browser?.close();
  pianod?.kill();
  rmSync(data, { recursive: true, force: true });
});

test("a score opens from the list and is engraved with its bars and notes", async () => {
  await page.goto(`${base}/#/scores`);
  await page.getByRole("link", { name: "open the score" }).click();
  await page.waitForSelector("#sheet-paper svg g.measure");
  assert.equal(await page.locator("#sheet-title").textContent(), "Four Bars");
  assert.equal(await page.locator("#sheet-paper g.measure").count(), 4);
  assert.equal(await page.locator("#sheet-paper g.note").count(), 8);
  assert.equal(await page.locator("#zn1.note").count(), 1);          // Zeus's ids are the page's ids
  assert.match(await page.locator("#sheet-sub").textContent(), /Johann Sebastian Bach|Bach/);
});

test("a hand, a key and a speed chosen before playing are how the piano starts", async () => {
  await page.getByRole("button", { name: "Right hand" }).click();     // the piano leaves the right hand to the player
  assert.equal(await page.getByRole("button", { name: "Right hand" }).getAttribute("aria-pressed"), "false");
  await until("the right-hand staff to be drawn as the player's", () => page.locator('g.staff[data-n="1"].yours').count());
  assert.equal(await page.locator('g.staff[data-n="2"].yours').count(), 0);
  await page.getByRole("button", { name: "Left hand" }).click();      // never both silent
  assert.equal(await page.getByRole("button", { name: "Left hand" }).getAttribute("aria-pressed"), "true");

  const before = await page.locator("#sheet-paper svg").first().innerHTML();
  await page.getByRole("button", { name: "A half step higher" }).click();
  await page.getByRole("button", { name: "A half step higher" }).click();
  await until("the key to read two half steps up", async () => (await page.locator("#key-value").textContent()) === "2 half steps up");
  await until("the page to be engraved again in the new key", async () => (await page.locator("#sheet-paper svg").first().innerHTML()) !== before);
  assert.ok(await page.locator("#sheet-paper g.keySig").count() > 0, "D major has a key signature; C major had none");

  await page.getByRole("button", { name: "Slower" }).click();
  assert.equal(await page.locator("#speed-value").textContent(), "90%");

  await page.getByRole("button", { name: "Play on the piano" }).click();
  const st = await until("the piano to be playing", async () => { const s = await state(); return s.playing && s; });
  assert.equal(st.title, "Four Bars");
  assert.deepEqual([st.transpose, st.speed, st.playing_hands], [2, 0.9, [2]]);
});

test("the page follows the piano: the bar, the sounding notes, and the player's own hand", async () => {
  await until("bar 1 to be marked", async () => (await page.locator("#sheet-paper").getAttribute("data-bar")) === "1");
  assert.equal(await page.locator("#sheet-bar").isVisible(), true);
  await until("the left hand's first note to light", () => page.locator("#zn2.sounding").count());
  assert.equal(await page.locator("#zn1.sounding").count(), 1);       // the player's note lights too, in its own colour
  await until("bar 2 to be marked", async () => (await page.locator("#sheet-paper").getAttribute("data-bar")) === "2");
  await until("bar 2's notes to light and bar 1's to go out", async () =>
    (await page.locator("#zn4.sounding").count()) === 1 && (await page.locator("#zn2.sounding").count()) === 0);
});

test("settings changed while it plays reach the piano at once, and it pauses and carries on", async () => {
  await page.getByRole("button", { name: "Right hand" }).click();
  await until("both hands on the piano", async () => (await state()).playing_hands.length === 2);
  await page.getByRole("button", { name: "A half step lower" }).click();
  await until("the piano a half step lower", async () => (await state()).transpose === 1);
  await until("the key to read one half step up", async () => (await page.locator("#key-value").textContent()) === "1 half step up");
  await page.getByRole("button", { name: "Faster" }).click();
  await until("the piano back at the written speed", async () => (await state()).speed === 1);
  await until("the speed to read as written", async () => (await page.locator("#speed-value").textContent()) === "As written");

  await page.locator("#sheet-play").click();                      // (the bar at the foot has a Pause too)
  await until("the piano to pause", async () => !(await state()).playing);
  await page.getByRole("button", { name: "Carry on" }).waitFor();
  await clickBar(4);                                                  // a bar clicked is where it goes
  await until("the piano at bar 4", async () => (await state()).pos >= 4.5);
});

test("a picture of the page, for the eye", { skip: !process.env.SHOT }, async () => {
  await page.getByRole("button", { name: "Right hand" }).click();
  await clickBar(1);
  await page.locator("#sheet-play").click();
  await until("bar 2", async () => (await page.locator("#sheet-paper").getAttribute("data-bar")) === "2");
  await page.screenshot({ path: process.env.SHOT });
  await page.setViewportSize({ width: 390, height: 800 });
  await new Promise(r => setTimeout(r, 900));
  await page.screenshot({ path: process.env.SHOT.replace(".png", "-phone.png") });
});
