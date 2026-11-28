// The bookshelf, through the UI: browse period > composer > shelf, take a song onto the piano, and open it.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright-core";

const here = dirname(fileURLToPath(import.meta.url));
const port = 19000 + Math.floor(Math.random() * 1000);
const base = `http://127.0.0.1:${port}`;
const python = process.env.PYTHON || join(here, "..", ".venv", "bin", "python");
let pianod, browser, page, data;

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
  await page.locator("#shelf-body .work").filter({ hasText: "Ständchen" }).getByRole("button", { name: "Learn it" }).click();
  const open = page.locator("#shelf-body .work").filter({ hasText: "Ständchen" }).getByRole("link", { name: "Open" });
  await open.waitFor();                                       // the shelf now knows it's on the piano
  assert.equal(await page.locator("#shelf-body .work").filter({ hasText: "Der Lindenbaum" }).getByRole("button", { name: "Learn it" }).count(), 1);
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
