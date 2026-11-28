// The bookshelf, through the UI: browse period > composer > shelf, take a song onto the piano, and open it.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { start, until } from "./harness.mjs";

let h, page, base;
before(async () => { h = await start({ score: false }); page = h.page; base = h.base; });
after(async () => { await h?.stop(); });

test("the bookshelf opens on the periods that have something in them", async () => {
  await page.goto(`${base}/`);
  await page.getByRole("link", { name: "Bookshelf" }).click();
  await page.locator("a.era").first().waitFor();
  assert.deepEqual(await page.locator("a.era .era-name").allTextContents(), ["Baroque", "Romantic"]);
  assert.match(await page.locator('a.era[href="#/shelf/romantic"] .era-count').textContent(), /1 composer · 3 scores/);
  assert.equal(await page.getByRole("heading", { name: "On the piano" }).count(), 1);   // what's already learnt, below
});

test("Romantic, then Schubert, then his Lieder, set by set", async () => {
  await page.locator('a.era[href="#/shelf/romantic"]').click();
  await page.getByRole("heading", { level: 1, name: "Romantic" }).waitFor();
  await page.getByRole("link", { name: /Franz Schubert/ }).click();
  await page.getByRole("heading", { level: 1, name: "Franz Schubert" }).waitFor();
  assert.deepEqual((await page.locator("#shelf-body a.chip").allTextContents()).map(t => t.replace(/\s+/g, " ").trim()),
                   ["Impromptus1", "Lieder and songs2"]);
  await page.getByRole("link", { name: /Lieder and songs/ }).click();
  await page.getByRole("heading", { level: 1, name: "Lieder and songs" }).waitFor();
  assert.deepEqual(await page.locator("#shelf-body h2").allTextContents(), ["Schwanengesang, D.957", "Winterreise, D.911"]);
  assert.deepEqual(await page.locator("#shelf-body .work .title").allTextContents(), ["Ständchen", "Der Lindenbaum"]);
  assert.equal(await page.locator("#shelf-crumbs").textContent(), "The bookshelf › Romantic › Franz Schubert");
});

test("a song taken from the shelf is learnt, and opens as a score", async () => {
  await page.locator("#shelf-body .work").filter({ hasText: "Ständchen" }).getByRole("button", { name: "Perform" }).click();
  const open = page.locator("#shelf-body .work").filter({ hasText: "Ständchen" }).getByRole("link", { name: "Open" });
  await open.waitFor();                                       // the shelf now knows it's on the piano
  assert.equal(await page.locator("#shelf-body .work").filter({ hasText: "Der Lindenbaum" }).getByRole("button", { name: "Perform" }).count(), 1);
  await open.click();
  await page.waitForSelector("#sheet-paper svg g.measure", { timeout: 20000 });
  assert.equal(await page.locator("#sheet-title").textContent(), "Ständchen");
  await page.locator("#sheet-controls").getByRole("button", { name: "Play on the piano" }).waitFor();
});

test("a shelf that isn't there says so", async () => {
  await page.goto(`${base}/#/shelf/rococo`);
  await page.getByRole("heading", { level: 1, name: "Not on the shelves" }).waitFor();
});

test("a picture of the shelves, for the eye", { skip: !process.env.SHOT }, async () => {
  await page.goto(`${base}/#/scores`);
  await page.locator("a.era").first().waitFor();
  await page.screenshot({ path: process.env.SHOT.replace(".png", "-shelf.png") });
  await page.goto(`${base}/#/shelf/romantic/schubert/lieder-and-songs`);
  await page.locator("#shelf-body .work").first().waitFor();
  await page.screenshot({ path: process.env.SHOT.replace(".png", "-lieder.png") });
});

test("on a phone the ways in are still there: the bookshelf is one tap from the front page", async () => {
  await page.setViewportSize({ width: 390, height: 800 });
  await page.goto(`${base}/#/`);
  const link = page.getByRole("link", { name: "Bookshelf" });
  await link.waitFor();
  assert.ok(await link.isVisible(), "the Bookshelf link is hidden at phone width");
  for (const name of ["Composers", "Pianists", "Favourites"]) assert.ok(await page.getByRole("link", { name, exact: true }).first().isVisible(), name);
  await link.click();
  await page.getByRole("heading", { level: 1 }).filter({ hasText: /bookshelf/i }).waitFor();
  // and a work on a shelf can be taken from there: its button is on the row, and what is learnt can be opened
  await page.goto(`${base}/#/shelf/romantic/schubert/lieder-and-songs`);
  const learn = page.locator("#shelf-body .work").filter({ hasText: "Der Lindenbaum" }).getByRole("button", { name: "Perform" });
  await learn.waitFor();
  assert.ok(await learn.isVisible(), "Perform is hidden at phone width");
  const row = await page.locator("#shelf-body .work").filter({ hasText: "Der Lindenbaum" }).boundingBox(), btn = await learn.boundingBox();
  assert.ok(btn.x + btn.width <= 390 && btn.x >= row.x, "the button is on the screen");
  assert.ok(await page.locator("#shelf-body .work").filter({ hasText: "Ständchen" }).getByRole("link", { name: "Open" }).isVisible());
  await page.setViewportSize({ width: 1200, height: 900 });
});

test("a PDF brought to the bookshelf says what is on its page, and the reader's own notes are shown", async () => {
  await page.goto(`${base}/#/scores`);
  await page.getByText("Import a score you already have").click();
  await page.locator('#score-up input[type="file"]').setInputFiles({ name: "concerto.pdf", mimeType: "application/pdf", buffer: Buffer.from("%PDF-1.4 a violin and a piano") });
  await page.locator("#score-up input[name=title]").fill("Concerto in B minor");
  await page.getByLabel("What is printed on the page").selectOption({ label: "A voice or an instrument, with piano" });
  await page.getByRole("button", { name: "Import" }).click();
  const row = page.locator("#score-list .work").filter({ hasText: "Concerto in B minor" });
  await row.getByRole("link", { name: "open the score" }).waitFor({ timeout: 20000 });
  const asked = h.zeus.seen.filter(r => r.method === "POST" && r.path === "/ai/v1/omr").pop();
  assert.equal(asked.hint, "solo-with-piano");                // what is true of the page, not of what the piano plays
  assert.equal(asked.priority, "deferred");
  await row.getByText("What the reader said of its reading").click();
  await row.getByText("read twice, at 300 and 400 dpi").waitFor();
});

test("how a piece is to be played can be set before it is first performed", async () => {
  await page.goto(`${base}/#/shelf/romantic/schubert/lieder-and-songs`);
  await page.getByText("How Perform should play it").click();
  await page.getByLabel(/^Timing of the first performance/).fill("0");
  await page.getByLabel(/^Dynamics of the first performance/).fill("2.5");
  assert.equal(await page.locator('[data-first-out="timing"]').textContent(), "as written");
  await page.locator("#shelf-body .work").filter({ hasText: "Der Lindenbaum" }).getByRole("button", { name: "Perform" }).click();
  const asked = await until("Zeus to be asked that way the first time", () => h.zeus.seen.filter(r => r.perform).find(r => r.perform.timing === 0 && r.perform.dynamics === 2.5));
  assert.ok(asked);
  const open = page.locator("#shelf-body .work").filter({ hasText: "Der Lindenbaum" }).getByRole("link", { name: "Open" });
  await open.waitFor({ timeout: 20000 });
  assert.equal(await page.getByText("How Perform should play it").count(), 0);                 // nothing left on this shelf to perform
  await open.click();
  await page.waitForSelector("#sheet-paper svg g.measure");
  await page.getByText("How it is played").click();
  assert.equal(await page.getByLabel(/^Timing:/).inputValue(), "0");                             // and the score's own page shows how it was played
  assert.equal(await page.getByLabel(/^Dynamics:/).inputValue(), "2.5");
  assert.ok(await page.getByRole("button", { name: "Play it this way" }).isDisabled());
});
