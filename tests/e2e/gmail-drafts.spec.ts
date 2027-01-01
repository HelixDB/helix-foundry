import { join } from "node:path";
import type { Locator, Page } from "@playwright/test";
import { expect, mock, signIn, test } from "./support/mock";

// Emails Founder drafts (areas/agent/gmail-draft.tsx) against the mock
// (mock/routes/gmail-drafts.ts): a reply or a new one shows on a card its
// person edits, steers, finishes with or sends. Nothing leaves before their
// own press, a press sends once and exactly what the card holds, and Google
// is asked to allow sending only at the first one, then comes back to the same
// chat and words. What Google asks, refuses, loses or adds is said plainly.

const LEGAL = "legal@example.com",
  SUPPLIER = "accounts@supplier.example.com",
  ANSWERED = "Attached is the renewal at last year's rate.",
  REPLY = "Reply to the supplier about the renewal";

/** Signs Ada in, with her Gmail connected for reading, on a new chat with Founder. */
async function start(
  page: Page,
  knobs: Parameters<typeof mock.configure>[0] = {},
) {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await mock.configure({
    gmail: true,
    gmailSend: true,
    agentStepMs: 60,
    agentDeltaMs: 5,
    ...knobs,
  });
  await signIn(page);
  await page.goto("/data/gmail");
  await expect(page.getByRole("main")).toContainText(
    "A draft, with the email it answers, is kept, encrypted",
  );
  await expect(page.getByRole("main")).not.toContainText("isn’t stored");
  await page.getByRole("button", { name: "Connect Gmail" }).click();
  await page.waitForURL(/\/mock\/google\/authorize\?/);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(page).toHaveURL(/\/data\/gmail$/);
  await page.goto("/ask/ont_acme_contracts?new=1");
}

const log = (page: Page) => page.getByRole("log", { name: "Conversation" });
const cards = (page: Page) =>
  log(page).getByRole("article", { name: /^(Reply|New email)/ });
async function say(page: Page, text: string) {
  await page.getByRole("textbox", { name: "Message" }).fill(text);
  await page.getByRole("textbox", { name: "Message" }).press("Enter");
}
async function drafted(page: Page, text: string): Promise<Locator> {
  await say(page, text);
  const card = cards(page);
  await expect(card.getByRole("button", { name: "Send" })).toBeEnabled();
  return card;
}
const send = (card: Locator) =>
  card.getByRole("button", { name: "Send", exact: true });
const body = (card: Locator) => card.getByRole("textbox", { name: "Email" });
/** The line that opens to the email a reply answers. */
const below = (card: Locator) =>
  card.getByText("Gmail adds the email you answer below", { exact: true });

/** Lets Google allow sending from the card's first Send, and comes back to it. */
async function allowSending(page: Page, card: Locator) {
  await send(card).click();
  await card.getByRole("button", { name: "Continue to Google" }).click();
  await page.waitForURL(/\/mock\/google\/authorize\?/);
  await page.getByRole("button", { name: "Allow" }).click();
  await page.waitForURL(/\/ask\/ont_acme_contracts/);
  await expect(send(card)).toBeEnabled();
}

/** Saves the card in the light and the dark theme, as test-results/gmail-drafts/<name>.<theme>.png. */
async function shots(page: Page, name: string, of?: Locator) {
  for (const theme of ["light", "dark"] as const) {
    await page.evaluate((t) => {
      localStorage.setItem("foundry.theme", t);
      document.documentElement.dataset.theme = t;
    }, theme);
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => done(null))),
    );
    await (of ?? page).screenshot({
      path: join(
        test.info().project.outputDir,
        "gmail-drafts",
        `${name}.${theme}.png`,
      ),
    });
  }
}

test("a reply shows on a card, keeps its person's edits, and Founder changes it from them", async ({
  page,
}) => {
  await start(page);
  const card = await drafted(page, REPLY);
  await expect(card).toHaveCount(1);
  await expect(card.getByRole("heading")).toHaveText(
    "Reply to Maya about “Renewal quote, second draft”",
  );
  await expect(card.getByRole("textbox", { name: "To" })).toHaveValue(SUPPLIER);
  await expect(card.getByRole("textbox", { name: "Subject" })).toHaveCount(0);
  await expect(body(card)).toHaveValue(/^Hi Maya,\n\n[^]*Thanks,\nAda$/);
  // It takes no focus, and Foundry draws its own words of it once.
  await expect(card.locator(":focus")).toHaveCount(0);
  await shots(page, "reply");
  await shots(page, "reply-card", card);
  // The email it answers goes under it: closed, and plain text once opened.
  await expect(card.getByText(ANSWERED)).toBeHidden();
  await below(card).click();
  await expect(card.getByText(ANSWERED)).toBeVisible();
  await expect(card).toContainText("It goes with its pictures and formatting.");
  await expect(card.getByRole("group").getByRole("link")).toHaveCount(0);
  await shots(page, "reply-open", card);
  await below(card).click();
  await expect(card.getByText(ANSWERED)).toBeHidden();

  const mine = "Hi Maya,\n\nYes to last year's rate. Send it over.\n\nAda";
  await body(card).fill(mine);
  await card.getByRole("textbox", { name: "To" }).fill("maya");
  await expect(card).toContainText("“maya” isn’t an email address.");
  await expect(send(card)).toBeDisabled();
  await card.getByRole("textbox", { name: "To" }).fill(SUPPLIER);
  await page.reload();
  await expect(body(card)).toHaveValue(mine);
  await shots(page, "edited", card);

  // Enter in it, and in its fields, sends nothing.
  await card.getByRole("textbox", { name: "To" }).press("Enter");
  await body(card).press("ControlOrMeta+Enter");
  await card.getByRole("button", { name: "Steer" }).click();
  const box = page.getByPlaceholder(
    "What should Founder change in the reply to Maya?",
  );
  await expect(box).toBeFocused();
  await box.fill("make it shorter");
  await box.press("Enter");
  await expect(card).toContainText("Founder changed the text.");
  await expect(card).toHaveCount(1);
  await expect(body(card)).not.toHaveValue(mine);
  await expect(below(card)).toBeVisible();
  await shots(page, "changed", card);
  await card.getByRole("button", { name: "Undo" }).click();
  await expect(body(card)).toHaveValue(mine);
  expect(await mock.gmail()).toEqual({ sent: [], drafts: [] });

  await card.getByRole("button", { name: "Done" }).click();
  await expect(card).toContainText(
    "You finished with this draft. Nothing was sent.",
  );
  await expect(below(card)).toHaveCount(0);
  await shots(page, "done", card);
  expect(await mock.gmail()).toEqual({ sent: [], drafts: [] });
});

test("the first Send asks Google to allow it, comes back to the same words, and the next sends them once", async ({
  page,
}) => {
  await start(page);
  const card = await drafted(page, REPLY),
    mine = "Hi Maya,\n\nGo ahead.\n\nAda",
    chat = page.url();
  await body(card).fill(mine);
  await card.getByRole("button", { name: "Add Cc" }).click();
  await expect(card.getByRole("textbox", { name: "Cc" })).toBeFocused();
  await page.keyboard.type(LEGAL);
  await send(card).click();
  await expect(card).toContainText("Google needs your OK first");
  await shots(page, "permission", card);
  await card.getByRole("button", { name: "Not now" }).click();
  await expect(send(card)).toBeEnabled();

  // Not ticked: it says so, and still nothing is sent.
  await send(card).click();
  await card.getByRole("button", { name: "Continue to Google" }).click();
  await page
    .getByRole("checkbox", { name: "Manage drafts and send emails" })
    .uncheck();
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(card).toContainText("so nothing was sent");
  expect(new URL(page.url()).searchParams.get("chat")).toBe(
    new URL(chat).searchParams.get("chat"),
  );
  await allowSending(page, card);
  await expect(body(card)).toHaveValue(mine);
  expect(await mock.gmail()).toEqual({ sent: [], drafts: [] });

  // Slow to answer, it is busy, and pressed once.
  await page.route("**/gmail-drafts/*:send", async (route) => {
    await new Promise((done) => setTimeout(done, 1_500));
    await route.continue();
  });
  await send(card).dblclick();
  await expect(send(card)).toHaveAttribute("aria-busy", "true");
  await expect(body(card)).toHaveAttribute("readonly", "");
  await shots(page, "sending", card);
  await expect(card).toContainText(`Sent to ${SUPPLIER} and ${LEGAL}`);
  await expect(
    card.getByRole("link", { name: "Open in Gmail" }),
  ).toHaveAttribute("href", /^https:\/\/mail\.google\.com\/mail\/\?authuser=/);
  await shots(page, "sent", card);
  const { sent, drafts } = await mock.gmail();
  expect(sent).toEqual([
    {
      from: "ada@example.com",
      to: [SUPPLIER],
      cc: [LEGAL],
      subject: "Re: Renewal quote, second draft",
      body: mine,
      // What the card showed from the start, so one press sent it.
      below: expect.stringContaining(ANSWERED),
    },
  ]);
  expect(drafts).toEqual([]);
  // Sent is sent, on a reload too, and its words are gone from the tab.
  await page.reload();
  await expect(card).toContainText("Sent to");
  expect(
    await page.evaluate(() =>
      sessionStorage.getItem("foundry.gmail.drafts.v1"),
    ),
  ).toBeNull();
});

test("Google's own question is answered on the card, and only a yes sends", async ({
  page,
}) => {
  await start(page);
  const card = await drafted(page, REPLY);
  await allowSending(page, card);
  await mock.configure({ gmailSendOutcome: "asks" });
  await send(card).click();
  await expect(card).toContainText("Google asks before this is sent");
  // Founder's words of it wait: an email may have written them.
  await expect(card).not.toContainText("Maya is holding");
  await expect(card).toContainText("Helix Foundry wants to send");
  await shots(page, "question", card);
  await card.getByRole("button", { name: "Don't allow" }).click();
  await expect(card).toContainText(
    "You told Google not to allow it. Nothing was sent.",
  );
  await expect(card).toContainText("A copy may be in your Gmail drafts.");
  await shots(page, "not-sent", card);
  expect((await mock.gmail()).sent).toEqual([]);

  await send(card).click();
  await card.getByRole("button", { name: "Edit again" }).click();
  await expect(send(card)).toBeEnabled();
  await send(card).click();
  await card.getByRole("button", { name: "Always allow" }).click();
  await expect(page.getByRole("menuitem")).toHaveCount(2);
  await expect(page.getByRole("menu")).toHaveCSS("opacity", "1");
  await shots(page, "question-always");
  await page.keyboard.press("Escape");
  await card.getByRole("button", { name: "Allow once" }).click();
  await expect(card).toContainText(`Sent to ${SUPPLIER}`);
  expect((await mock.gmail()).sent).toHaveLength(1);
  expect((await mock.gmail()).drafts).toEqual([]);

  // Asked a step earlier, before a copy is saved, it goes the same way.
  await mock.configure({ gmailSendOutcome: "asks_draft" });
  await page.goto("/ask/ont_acme_contracts?new=1");
  await drafted(page, "Email dana@newco.example about the kickoff");
  await send(card).click();
  await expect(card).toContainText("saved in your Gmail drafts, then sent");
  await card.getByRole("button", { name: "Don't allow" }).click();
  await expect(card).toContainText("Nothing was sent.");
  await expect(card).not.toContainText("A copy may be");
  await send(card).click();
  await card.getByRole("button", { name: "Allow once" }).click();
  await expect(card).toContainText("Sent to dana@newco.example");
  expect((await mock.gmail()).sent).toHaveLength(2);
});

test("a recipient Founder found is warned about, and one its person typed isn't", async ({
  page,
}) => {
  await start(page);
  const card = await drafted(page, "Email Dana about the kickoff");
  await expect(card.getByRole("heading")).toHaveText(
    "New email to dana@partner.example.com",
  );
  await expect(card).toContainText(
    "Founder found dana@partner.example.com; you didn’t write it.",
  );
  await expect(card).toContainText("Fill in [date] before you send.");
  await expect(card.getByRole("textbox", { name: "Subject" })).toHaveValue(
    "The kickoff",
  );
  await shots(page, "found", card);

  await page.goto("/ask/ont_acme_contracts?new=1");
  await drafted(page, "Email dana@newco.example about the kickoff");
  await expect(card.getByRole("heading")).toHaveText("New email");
  await expect(card).not.toContainText("Check it before you send");
  await expect(card).not.toContainText("Gmail adds");

  await page.goto("/ask/ont_acme_contracts?new=1");
  await drafted(page, REPLY);
  await say(page, "Copy their billing team");
  await expect(card).toContainText(
    "Founder added billing@supplier.example.com.",
  );
  await expect(card).toContainText(
    "billing@supplier.example.com isn’t in this email thread, and you didn’t write it.",
  );
  await expect(card).toContainText(
    "billing@supplier.example.com would also get the email you answer, shown below.",
  );
  await shots(page, "warned", card);
});

test("a Send Google never answered is settled, never repeated, and what else Gmail adds is shown first", async ({
  page,
}) => {
  await start(page, { gmailCheckMs: 6_000 });
  const card = await drafted(page, REPLY);
  await allowSending(page, card);

  await mock.configure({ gmailSendOutcome: "lost_unsent" });
  await send(card).click();
  await expect(card).toContainText(
    "Checking with Google whether this was sent",
  );
  await expect(card.getByRole("button", { name: "Send" })).toHaveCount(0);
  await expect(card.getByRole("button", { name: "Done" })).toHaveCount(0);
  await shots(page, "checking", card);
  // Past two minutes of not being told, it says so, and offers no Send.
  const read = /\/gmail-drafts\/[^/:]+$/;
  await page.route(read, async (route) => {
    const answer = await route.fetch(),
      { draft } = await answer.json();
    await route.fulfill({
      response: answer,
      json: {
        draft: {
          ...draft,
          status: "FOUNDRY_GMAIL_DRAFT_STATUS_SENDING",
          updatedAt: new Date(Date.now() - 150_000).toISOString(),
        },
      },
    });
  });
  await expect(card).toContainText("We can’t tell yet whether this was sent.");
  await expect(card.getByRole("button")).toHaveText([
    /^Copy text/,
    "Check again",
  ]);
  await shots(page, "cant-tell", card);
  await page.unroute(read);
  await expect(async () => {
    await card.getByRole("button", { name: "Check again" }).click();
    await expect(send(card)).toBeVisible({ timeout: 1_000 });
  }).toPass();
  await expect(card).toContainText("Google couldn’t be reached. Try again.", {
    timeout: 30_000,
  });
  expect((await mock.gmail()).sent).toEqual([]);

  // Someone who isn't in the thread would get the email it answers, and what
  // Gmail puts there beside that is shown before it goes.
  await mock.configure({ gmailAdds: "Sent with something new" });
  await card.getByRole("button", { name: "Add Cc" }).click();
  await page.keyboard.type("sam@newco.example");
  await expect(card).toContainText(
    "sam@newco.example would also get the email you answer, shown below.",
  );
  await send(card).click();
  await expect(card).toContainText("Gmail adds the text below.");
  await expect(card.getByText("Sent with something new")).toBeVisible();
  await expect(card.getByText(ANSWERED)).toBeVisible();
  await expect(card.getByRole("group").getByRole("link")).toHaveCount(0);
  await shots(page, "below", card);
  expect((await mock.gmail()).sent).toEqual([]);

  await mock.configure({ gmailSendOutcome: "lost" });
  await send(card).click();
  await expect(card).toContainText("Google’s answer was lost");
  await expect(
    card.getByRole("link", { name: "Open Sent mail" }),
  ).toBeVisible();
  await shots(page, "sent-lost", card);
  const { sent } = await mock.gmail();
  expect(sent).toHaveLength(1);
  expect(sent[0]!.below).toContain("Sent with something new");
});

test("two replies are two cards, each sent alone, in the dock and on a phone", async ({
  page,
}) => {
  await start(page);
  await say(page, "Reply to both about the renewal");
  const maya = log(page).getByRole("article", { name: /^Reply to Maya/ }),
    priya = log(page).getByRole("article", { name: /^Reply to Priya/ });
  await expect(send(maya)).toBeEnabled();
  await expect(send(priya)).toBeEnabled();
  await expect(maya).toContainText("Founder also read 1 other email thread");
  await shots(page, "two");
  await send(priya).click();
  await priya.getByRole("button", { name: "Continue to Google" }).click();
  await page.getByRole("button", { name: "Allow" }).click();
  await page.waitForURL(/\/ask\/ont_acme_contracts/);
  await send(priya).click();
  await expect(priya).toContainText(`Sent to ${LEGAL}`);
  await expect(send(maya)).toBeEnabled();
  expect((await mock.gmail()).sent).toHaveLength(1);

  // The dock goes on with the same chat.
  await page.goto("/ontology/ont_acme_contracts");
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .filter({ visible: true })
    .first()
    .click();
  await expect(send(maya)).toBeEnabled();
  await maya.scrollIntoViewIfNeeded();
  await shots(page, "dock");
  await shots(page, "dock-card", maya);

  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/ask/ont_acme_contracts?new=1");
  const card = cards(page);
  await drafted(page, REPLY);
  await send(card).scrollIntoViewIfNeeded();
  const [wide, button] = await Promise.all([
    card.boundingBox(),
    send(card).boundingBox(),
  ]);
  expect(wide!.width).toBeLessThanOrEqual(390);
  expect(button!.height).toBeGreaterThanOrEqual(40);
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(390);
  await shots(page, "phone");
  await say(page, "Copy their billing team");
  await expect(card).toContainText("isn’t in this email thread");
  await shots(page, "phone-warned", card);
  await mock.configure({ gmailSendOutcome: "asks" });
  await send(card).click();
  await expect(card).toContainText("Helix Foundry wants to send");
  await expect(card.getByRole("button", { name: "Allow once" })).toBeInViewport(
    { ratio: 1 },
  );
  await shots(page, "phone-question");
  await card.getByRole("button", { name: "Allow once" }).click();
  await expect(card).toContainText("Sent to");
  await shots(page, "phone-sent");
  expect((await mock.gmail()).sent).toHaveLength(2);
});

const kept = (page: Page) =>
  page.evaluate(() => sessionStorage.getItem("foundry.gmail.drafts.v1"));

test("a yes to Google is only to the email shown: one edited since goes anew, or to Founder", async ({
  page,
}) => {
  await start(page);
  const card = await drafted(page, REPLY),
    mine = "Hi Maya,\n\nYes to last year's rate. Send it over.\n\nAda",
    asks = card.getByRole("button", { name: "Allow once" });
  await allowSending(page, card);
  await mock.configure({ gmailSendOutcome: "asks" });
  await send(card).click();
  await card.getByRole("button", { name: "Edit again" }).click();
  await body(card).fill(mine);
  // Google's question is of the email before the edit, whatever is reloaded.
  await page.reload();
  await expect(body(card)).toHaveValue(mine);
  await expect(send(card)).toBeEnabled();
  await expect(asks).toHaveCount(0);
  // Founder goes on from the edit, and the question is closed.
  await card.getByRole("button", { name: "Steer" }).click();
  await say(page, "make it shorter");
  await expect(card).toContainText("Founder changed the text.");
  await expect(body(card)).toHaveValue(
    "Hi Maya,\n\nYes to last year's rate.\n\nAda",
  );
  await expect(asks).toHaveCount(0);
  await card.getByRole("button", { name: "Undo" }).click();
  await expect(body(card)).toHaveValue(mine);
  expect((await mock.gmail()).sent).toEqual([]);
  await send(card).click();
  await expect(body(card)).toHaveValue(mine);
  await asks.click();
  await expect(card).toContainText("Sent to");
  expect((await mock.gmail()).sent).toMatchObject([{ body: mine }]);
});

test("an answer to Google that is refused says why, and what to do", async ({
  page,
}) => {
  await start(page);
  const card = await drafted(page, REPLY),
    yes = card.getByRole("button", { name: "Allow once" });
  await allowSending(page, card);
  await mock.configure({ gmailSendOutcome: "asks" });
  await send(card).click();
  const refuse = (reason: string) =>
    page.route("**/gmail-drafts/*:send", (route) =>
      route.fulfill({
        status: 400,
        json: { code: 9, message: "refused", details: [{ reason }] },
      }),
    );
  await refuse("FOUNDRY_GMAIL_NEEDS_SENDING");
  await yes.click();
  await expect(card).toContainText("Google needs your OK first");
  await expect(yes).toHaveCount(0);
  await card.getByRole("button", { name: "Not now" }).click();
  await page.unrouteAll();

  await refuse("FOUNDRY_GMAIL_QUESTION_CLOSED");
  await yes.click();
  await expect(card.getByRole("alert")).toHaveText(
    "Google’s question ran out. Press Send again. Nothing was sent.",
  );
  await page.unrouteAll();
  await send(card).click();
  await expect(yes).toBeEnabled();

  await mock.configure({ gmailSend: false });
  await yes.click();
  await expect(card.getByRole("alert")).toHaveText(
    "Foundry doesn’t send email in this workspace now. Nothing was sent.",
  );
  expect((await mock.gmail()).sent).toEqual([]);
});

test("a card that couldn't be read is read again, and a Send with no answer is never offered twice", async ({
  page,
}) => {
  await start(page);
  const card = await drafted(page, REPLY),
    reads = /\/gmail-drafts\/[^/:]+$/,
    sends = /\/gmail-drafts\/[^/:]+:send$/;
  await allowSending(page, card);
  await page.route(reads, (route) => route.abort());
  await say(page, "Hello");
  await expect(card).toContainText("This email couldn’t be read again.");
  await expect(send(card)).toBeDisabled();
  await page.unroute(reads);
  await card.getByRole("button", { name: "Try again" }).click();
  await expect(send(card)).toBeEnabled();
  await expect(card).not.toContainText("Founder is working on this chat.");

  // It never got there: once it can be read, it is as it was.
  const mine = "Hi Maya,\n\nGo ahead.\n\nAda";
  await body(card).fill(mine);
  await page.route(reads, (route) => route.abort());
  await page.route(sends, (route) => route.abort());
  await send(card).click();
  await expect(card).toContainText("Checking with Google whether");
  await expect(card.getByRole("button")).toHaveCount(0);
  await expect(body(card)).toHaveValue(mine);
  await page.unroute(reads);
  await expect(send(card)).toBeEnabled();
  await expect(body(card)).toHaveValue(mine);
  await page.unroute(sends);
  expect((await mock.gmail()).sent).toEqual([]);

  // It did, and only its answer was lost: it says it was sent.
  await page.route(reads, (route) => route.abort());
  await page.route(sends, async (route) => {
    await route.fetch();
    await route.abort();
  });
  await send(card).click();
  await expect(card).toContainText("Checking with Google whether");
  await expect(card.getByRole("button")).toHaveCount(0);
  await page.unroute(reads);
  await expect(card).toContainText("Sent to");
  expect((await mock.gmail()).sent).toMatchObject([{ body: mine }]);
});

test("a copy gone from Gmail is said to be maybe sent until it is sent, and Done keeps the words on the card", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await start(page);
  const card = await drafted(page, REPLY),
    maybe = "An earlier version may already have been sent.";
  await allowSending(page, card);
  await mock.configure({ gmailSendOutcome: "gone" });
  await send(card).click();
  await expect(card).toContainText("Check your Sent mail before you press");
  await expect(card).not.toContainText(maybe);
  await shots(page, "gone", card);
  // So is one gone by the time Google can say what became of a Send.
  const words = await body(card).inputValue();
  await mock.configure({ gmailSendOutcome: "lost_late", gmailCheckMs: 3_000 });
  await send(card).click();
  await expect(card).toContainText("Checking with Google");
  await expect(card).toContainText("Check your Sent mail before you press", {
    timeout: 30_000,
  });
  await expect(body(card)).toHaveValue(words);
  const mine = "Hi Maya,\n\nMy own words.\n\nAda";
  await body(card).fill(mine);
  await expect(card).toContainText(maybe);
  await shots(page, "maybe-sent", card);
  await page.reload();
  await expect(card).toContainText(maybe);

  await card.getByRole("button", { name: "Done" }).click();
  await card.getByRole("button", { name: /^Copy text/ }).click();
  await expect
    .poll(() => page.evaluate(() => navigator.clipboard.readText()))
    .toBe(mine);
  expect((await mock.gmail()).sent).toHaveLength(1);
});

test("signing in again only to read works with sending off, and another account's edits go", async ({
  page,
}) => {
  await start(page);
  const card = await drafted(page, REPLY);
  await allowSending(page, card);
  await mock.configure({ gmailSend: false, gmailRevoked: true });
  await say(page, "Search my email for the renewal");
  await expect(log(page)).toContainText("Google ended your sign-in");
  // Edited since any message took it.
  await expect(send(card)).toBeVisible();
  await body(card).fill("Hi Maya,\n\nNot yet.");
  expect(await kept(page)).toContain("Not yet.");
  await page.goto("/data/gmail");
  await page.getByRole("button", { name: "Sign in again" }).click();
  await page.waitForURL(/\/mock\/google\/authorize\?/);
  await page
    .getByRole("textbox", { name: "Google account" })
    .fill("ada.other@example.com");
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(page).toHaveURL(/\/data\/gmail$/);
  await expect.poll(() => kept(page)).toBeNull();
});
