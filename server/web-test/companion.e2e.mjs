// "Ask the piano": the chat at the corner of the page. The server asks Zeus twice a turn (what to
// search for, then what to say and do) and plays what the companion chose where the page is playing.
// Zeus here is the harness's stand-in, which plays the first work it is shown. Run: npm test.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { start, until, playOn } from "./harness.mjs";

let h, page;
before(async () => { h = await start({ score: false }); page = h.page; });
after(async () => { await h?.stop(); });

const chats = () => h.zeus.seen.filter(s => s.path === "/ai/v1/chat");
const say = async text => { await page.locator("#chat-in").fill(text); await page.locator("#chat-in").press("Enter"); };

test("the Ask button opens the companion, which says what it is for", async () => {
  await page.goto(`${h.base}/#/composer/bach-js`);
  await page.getByText("Prelude in C").first().waitFor();
  await page.getByRole("button", { name: "Ask the piano" }).click();
  await page.locator("#chat .chat-hello").filter({ hasText: "Tell me a mood, a composer, a question" }).waitFor();
  assert.equal(await page.locator("#chat .starters button").count(), 4);
  assert.equal(await page.locator(".chat-send").isDisabled(), false);
});

test("with the grand off, what it chose is offered and the page says why it isn't playing", async () => {
  await say("Play me something");
  await page.locator("#chat .msg.user").filter({ hasText: "Play me something" }).waitFor();
  await page.locator("#chat .msg.bot .said").filter({ hasText: "How about this one?" }).waitFor();
  await page.locator("#toast").filter({ hasText: "The grand piano is off" }).waitFor();
  assert.equal(await page.locator("#chat .msg.bot .pick").count(), 1);
  assert.match(await page.locator("#chat .msg.bot .pick").textContent(), /(Prelude in C|Invention No\. 1)\s*Bach · 0:04/);
  assert.equal((await h.state("grand")).count, 0);
});

test("asked while this device is where the music plays, the piece it chose starts here", async () => {
  await page.locator("#chat-close").click();
  await playOn(page, "This device");
  await until("this device to be the target", async () => (await page.locator("#target .label").textContent()) === "This device");
  const id = await page.evaluate(() => document.querySelector("#target").dataset.id);
  await page.getByRole("button", { name: "Ask the piano" }).click();
  await page.locator("#chat-new").click();
  const before = chats().length;
  await say("Something by Bach, please");
  await page.locator("#chat .thinking").waitFor();                                   // it says it is thinking
  await page.locator("#chat .msg.bot .said").filter({ hasText: "How about this one?" }).waitFor();
  await page.locator("#toast").filter({ hasText: "Playing on this device" }).waitFor();
  const st = await until("it to be playing here", async () => { const s = await h.state(id); return s.playing && s; });
  await until("its notes to be struck", async () => (await page.evaluate(() => (window.__pianoPlayed || []).length)) >= 3);
  await until("the work it chose to be marked as playing", () => page.locator(`#chat .pick.playing[data-id="${st.id}"]`).count());
  assert.equal((await h.state("grand")).count, 0, "the grand was left alone");

  // the turn was two calls to Zeus, each saying someone is waiting; the second was shown the library
  const [plan, reply] = chats().slice(before);
  assert.equal(chats().length, before + 2);
  assert.deepEqual([plan.priority, reply.priority], ["interactive", "interactive"]);
  assert.equal(plan.auth, "Bearer zeus-test-token");
  assert.match(plan.chat.prompt, /Listener: Something by Bach, please/);
  assert.match(reply.chat.prompt, /The library has 2 works by 1 composers\./);
  assert.match(reply.chat.prompt, new RegExp(`^${st.id} \\| Johann Sebastian Bach \\| `, "m"));
});

test("the conversation is sent back each turn, with the works it named", async () => {
  h.zeus.chat.plan = { search: false, order: "relevance" };
  h.zeus.chat.reply = () => ({ reply: "It is by Bach: a prelude.", action: "none", ids: [], years: [] });
  await say("What is this?");
  await page.locator("#chat .msg.bot .said").filter({ hasText: "It is by Bach: a prelude." }).waitFor();
  const reply = chats().at(-1).chat.prompt;
  assert.match(reply, /Companion: How about this one\? {2}\[works mentioned: file-id-00000\d Bach: /);
  assert.match(reply, /Played lately \(newest first\): Bach: (Prelude in C|Invention No\. 1)/);
});

test("when Zeus fails, the companion says so in the conversation", async () => {
  h.zeus.chat.reply = () => { throw new Error("the stand-in was told to fail"); };
  await say("And now?");
  await page.locator("#chat .msg.bot.err").filter({ hasText: "Sorry — the AI service said 500." }).waitFor();
});

test("with no Zeus set up, the companion says plainly that it isn't there", async () => {
  const bare = await start({ score: false, zeus: false });
  try {
    await bare.page.goto(`${bare.base}/#/composer/bach-js`);
    await bare.page.getByRole("button", { name: "Ask the piano" }).click();
    await bare.page.locator("#chat .chat-hello").filter({ hasText: "The companion isn't set up yet" }).waitFor();
    assert.equal(await bare.page.locator(".chat-send").isDisabled(), true);
    assert.equal(await bare.page.locator("#chat .starters button").count(), 0);
  } finally { await bare.stop(); }
});
