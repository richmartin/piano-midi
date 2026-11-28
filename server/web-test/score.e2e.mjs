// The score page, through the UI: open a score from the list, see it engraved, choose where to play,
// a hand, a key and a speed, play it, and watch the page follow. The music comes out of the browser
// itself here (a device like any other); targets.e2e.mjs covers the grand. Run: npm test.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { start, until, playOn, clickBar } from "./harness.mjs";

let h, page;
before(async () => { h = await start(); page = h.page; });
after(async () => { await h?.stop(); });

// the state of whatever the page is playing on
const target = () => page.evaluate(() => document.querySelector("#target").dataset.id);
const state = async () => h.state(await target());

test("a score opens from the list and is engraved with its bars and notes", async () => {
  await page.goto(`${h.base}/#/scores`);
  await page.getByRole("link", { name: "open the score" }).click();
  await page.waitForSelector("#sheet-paper svg g.measure");
  assert.equal(await page.locator("#sheet-title").textContent(), "Four Bars");
  assert.equal(await page.locator("#sheet-paper g.measure").count(), 4);
  assert.equal(await page.locator("#sheet-paper g.note").count(), 8);
  assert.equal(await page.locator("#zn1.note").count(), 1);          // Zeus's ids are the page's ids
  assert.match(await page.locator("#sheet-sub").textContent(), /Johann Sebastian Bach|Bach/);
});

test("with the grand off the page says so, and this device can be chosen instead", async () => {
  assert.match(await page.locator("#target .label").textContent(), /Grand piano · off/);
  await playOn(page, "This device");
  await until("this device to be the target", async () => (await page.locator("#target .label").textContent()) === "This device");
  await until("the server to know the device", async () => (await state()).ready);
});

test("a hand, a key and a speed chosen before playing are how it starts", async () => {
  await page.getByRole("button", { name: "Right hand" }).click();     // the right hand is left to the player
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

  await page.locator("#sheet-play").click();
  const st = await until("it to be playing", async () => { const s = await state(); return s.playing && s; });
  assert.equal(st.title, "Four Bars");
  assert.deepEqual([st.transpose, st.speed, st.playing_hands], [2, 0.9, [2]]);
});

test("the page follows the playing: the bar, the sounding notes, and the player's own hand", async () => {
  await until("bar 1 to be marked", async () => (await page.locator("#sheet-paper").getAttribute("data-bar")) === "1");
  assert.equal(await page.locator("#sheet-bar").isVisible(), true);
  // the line is at the note being played, not in the clef and time signature the first bar begins with
  const where = await page.evaluate(() => {
    const bar = document.querySelector("#sheet-bar"), head = document.querySelector("#zn2 .notehead") || document.querySelector("#zn2");
    const b = bar.getBoundingClientRect(), at = parseFloat(getComputedStyle(bar).getPropertyValue("--at")) / 100;
    return { line: b.left + b.width * at, note: head.getBoundingClientRect().left, barLeft: b.left, playing: document.querySelector("#sheet-paper").dataset.bar };
  });
  assert.equal(where.playing, "1");
  assert.ok(where.note - where.barLeft > 40, "bar 1 begins with a clef and a time signature");
  assert.ok(where.line >= where.note - 3, `the line is at ${Math.round(where.line)}, left of the note at ${Math.round(where.note)}`);
  await until("the left hand's first note to light", () => page.locator("#zn2.sounding").count());
  assert.equal(await page.locator("#zn1.sounding").count(), 1);       // the player's note lights too, in its own colour
  await until("bar 2 to be marked", async () => (await page.locator("#sheet-paper").getAttribute("data-bar")) === "2");
  await until("bar 2's notes to light and bar 1's to go out", async () =>
    (await page.locator("#zn4.sounding").count()) === 1 && (await page.locator("#zn2.sounding").count()) === 0);
});

test("the browser really is playing: its own piano has sounded the left hand's notes, in the key chosen", async () => {
  const played = await page.evaluate(() => window.__pianoPlayed || []);
  assert.ok(played.length >= 2, `notes struck so far: ${played}`);
  assert.equal(played[0], 50);                                        // C3 (48) two half steps up; the right hand (C5) is left out
  assert.ok(!played.includes(74), "the right hand was not played");
});

test("settings changed while it plays take effect at once, and it pauses and carries on", async () => {
  await page.getByRole("button", { name: "Right hand" }).click();
  await until("both hands playing", async () => (await state()).playing_hands.length === 2);
  await page.getByRole("button", { name: "A half step lower" }).click();
  await until("a half step lower", async () => (await state()).transpose === 1);
  await until("the key to read one half step up", async () => (await page.locator("#key-value").textContent()) === "1 half step up");
  await page.getByRole("button", { name: "Faster" }).click();
  await until("back at the written speed", async () => (await state()).speed === 1);
  await until("the speed to read as written", async () => (await page.locator("#speed-value").textContent()) === "As written");

  await page.locator("#sheet-play").click();                      // (the bar at the foot has a Pause too)
  await until("it to pause", async () => !(await state()).playing);
  await page.getByRole("button", { name: "Carry on" }).waitFor();
  await clickBar(page, 4);                                            // a bar clicked is where it goes
  await until("it to be at bar 4", async () => (await state()).pos >= 4.5);
});

test("when the piece ends the queue is over and the page says nothing is playing", async () => {
  await page.locator("#sheet-play").click();
  await until("the piece to play out", async () => !(await state()).id, 15000);
  await until("the bar at the foot to say so", async () => (await page.locator(".np-title").textContent()) === "Nothing playing");
});

test("a score that has been learnt is filed under its composer, beside the recordings, and plays from there", async () => {
  await page.goto(`${h.base}/#/composer/bach-js`);
  const row = page.locator(".work").filter({ hasText: "Four Bars" });
  await row.waitFor();
  assert.match(await row.textContent(), /sheet music/);
  assert.equal(await page.locator(".work").count(), 3);               // two recordings and the score
  await row.locator(".title").click();                                // played like any piece, from the list
  await until("it to be playing", async () => (await state()).title === "Four Bars");
  await page.locator("#stop").click();
  await until("it to stop", async () => !(await state()).id);
  await row.getByRole("link", { name: "open the score" }).click();
  await page.waitForSelector("#sheet-paper svg g.measure");
});

test("how far the playing bends is set with two dials, and Zeus is asked to interpret it again", async () => {
  await page.goto(`${h.base}/#/score/${h.score}`);
  await page.waitForSelector("#sheet-paper svg g.measure");
  await page.getByText("How it is played").click();
  const timing = page.getByLabel(/^Timing/), dynamics = page.getByLabel(/^Dynamics/);
  assert.equal(await timing.inputValue(), "1");                       // what suits the music, until someone says otherwise
  assert.equal(await page.locator("#dial-timing-out").textContent(), "as suits the music");
  const again = page.getByRole("button", { name: "Play it this way" });
  assert.ok(await again.isDisabled(), "the dials are where the performance already is: nothing to ask for");
  await timing.fill("0");
  assert.ok(await again.isEnabled());
  await timing.fill("1");
  assert.ok(await again.isDisabled(), "moved back to where it was");
  await timing.fill("0");
  await dynamics.fill("2");
  assert.equal(await page.locator("#dial-timing-out").textContent(), "as written");
  await page.getByRole("button", { name: "Play it this way" }).click();
  const asked = await until("Zeus to be asked again", () => h.zeus.seen.filter(r => r.perform).find(r => r.perform.timing === 0 && r.perform.dynamics === 2));
  assert.equal(asked.priority, "deferred");
  await until("the page to have the new performance", async () => (await h.api("score_sheet", { id: h.score })).timing === 0);
  await page.getByRole("button", { name: "Play it this way" }).waitFor({ timeout: 20000 });
  assert.equal(await page.getByLabel(/^Timing/).inputValue(), "0");   // and the dials stay where they were put
  assert.ok(await page.getByRole("button", { name: "Play it this way" }).isDisabled(), "it is now played that way");
  const first = h.zeus.seen.find(r => r.perform);
  assert.equal(first.perform.timing, undefined);                      // nothing is sent until asked: the norm is Zeus's
});

test("a picture of the page, for the eye", { skip: !process.env.SHOT }, async () => {
  await page.locator("#sheet-play").click();
  await until("bar 2", async () => (await page.locator("#sheet-paper").getAttribute("data-bar")) === "2");
  await page.screenshot({ path: process.env.SHOT + "/score.png" });
  await page.locator("#target").click();
  await page.screenshot({ path: process.env.SHOT + "/targets.png" });
  await page.keyboard.press("Escape");
});
