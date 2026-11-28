// Where the music comes out: the grand is listed first and is the default, shown ready or off; this
// device's own sound and the queue work the same on either. A test stands in for the grand (pianod)
// over the same protocol pianod uses. Run: npm test.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { start, until, playOn, grand } from "./harness.mjs";

let h, page, piano;
before(async () => { h = await start({ score: false }); page = h.page; });
after(async () => { piano?.close(); await h?.stop(); });

test("the grand is the default target and is shown as off until the piano connects", async () => {
  await page.goto(`${h.base}/#/composer/bach-js`);
  await page.getByText("Prelude in C").first().waitFor();
  assert.match(await page.locator("#target .label").textContent(), /Grand piano · off/);
  await page.locator("#target").click();
  const first = page.getByRole("menuitemradio").first();
  assert.match(await first.textContent(), /The grand piano\s*Off/);
  assert.equal(await first.getAttribute("aria-checked"), "true");
  assert.ok(await page.getByRole("menuitemradio", { name: /This device/ }).count());
  await page.keyboard.press("Escape");
  await page.mouse.click(5, 300);
  await page.locator("#target-menu").waitFor({ state: "detached" });
});

test("playing on a grand that is off is refused in words", async () => {
  await page.getByRole("button", { name: "Play all" }).first().click();
  await page.locator("#toast").filter({ hasText: "The grand piano is off" }).waitFor();
});

test("when the piano connects it shows as ready, and what is played is sent to it", async () => {
  piano = await grand(h.base);
  await until("the hello", () => piano.commands.find(c => c.cmd === "hello"));
  await until("the page to show the grand ready", async () => (await page.locator("#target .label").textContent()) === "Grand piano");
  await page.getByRole("button", { name: "Play all" }).first().click();
  const load = await until("the piece to be sent to the piano", () => piano.commands.find(c => c.cmd === "load"));
  assert.equal(load.events, `/api/pieces/${load.piece}/events`);
  assert.equal(load.play, true);
  const events = await (await fetch(h.base + load.events, { headers: { Authorization: "Bearer test-device-token-0123456789abcdef" } })).json();
  assert.equal(events.events.filter(e => e[1] === "on").length, 8);
  await piano.report({ piece: load.piece, playing: true, pos: 1, duration: 4, n: load.n });
  await until("the bar at the foot to show it playing", async () => (await page.locator(".np-title").textContent()) !== "Nothing playing");
  assert.match(await page.locator(".np-sub").textContent(), /Bach · 1 of 2/);
});

test("the piano's own refusals reach the person (the curfew, say)", async () => {
  await piano.report({ piece: null, error: "The piano is resting until 07:00" });
  await page.locator("#toast").filter({ hasText: "resting until 07:00" }).waitFor();
});

test("the next piece is sent when the piano says the first has ended", async () => {
  const first = piano.commands.find(c => c.cmd === "load");
  await piano.report({ piece: first.piece, playing: false, pos: 4, duration: 4, ended: true });
  await until("the second piece", () => piano.commands.filter(c => c.cmd === "load").length === 2);
  await until("2 of 2", async () => /2 of 2/.test(await page.locator(".np-sub").textContent()));
});

test("this device plays a recording through its own sound, and the grand is left alone", async () => {
  await playOn(page, "This device");
  await until("this device to be the target", async () => (await page.locator("#target .label").textContent()) === "This device");
  const sent = piano.commands.length;
  await page.getByRole("button", { name: "Play all" }).first().click();
  const id = await page.evaluate(() => document.querySelector("#target").dataset.id);
  await until("it to be playing here", async () => (await h.state(id)).playing);
  await until("its notes to be struck", async () => (await page.evaluate(() => (window.__pianoPlayed || []).length)) >= 3);
  assert.deepEqual((await page.evaluate(() => window.__pianoPlayed)).slice(0, 3), [60, 62, 64]);
  assert.equal(piano.commands.length, sent, "nothing more was sent to the grand");
  assert.equal((await h.state("grand")).count, 2, "the grand keeps its own queue");
  await page.locator("#stop").click();
  await until("it to stop", async () => !(await h.state(id)).id);
});

test("going back to the grand leaves this device", async () => {
  const id = await page.evaluate(() => document.querySelector("#target").dataset.id);
  await playOn(page, "The grand piano");
  await until("the grand to be the target", async () => (await page.locator("#target .label").textContent()) === "Grand piano");
  await until("this device to be gone from the server", async () => !(await h.api("status", { target: id })).ok);
});

test("on a phone the volume is still there, and moving it reaches the piano", async () => {
  await page.setViewportSize({ width: 390, height: 844 });
  const vol = page.getByLabel("Volume");
  assert.ok(await vol.isVisible(), "the volume slider is hidden at phone width");
  const box = await vol.boundingBox();
  assert.ok(box.x >= 0 && box.x + box.width <= 390 && box.y + box.height <= 844, "the slider is on the screen");
  await vol.fill("40");
  await vol.dispatchEvent("change");
  const set = await until("the volume to be sent to the piano", () => piano.commands.find(c => c.cmd === "set" && c.volume === 40));
  assert.equal(set.volume, 40);
  await page.setViewportSize({ width: 1200, height: 900 });
});
