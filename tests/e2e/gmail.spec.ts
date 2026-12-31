import { join } from "node:path";
import type { Page, Request } from "@playwright/test";
import { APP_ORIGIN, expect, mock, signIn, test } from "./support/mock";

// A person's own Gmail for Founder (Connectors › Gmail, /gmail/connected)
// against the mock (mock/routes/gmail.ts, agent.ts): they connect it at the
// mock Google's page, Founder searches and reads it as them, keeping only
// how many and links that open Gmail, the chat then uses nothing else and
// says when it is deleted, and disconnecting deletes it. A cancel, reading
// not ticked and an admin's block are said in fixed words. A restricted
// member connects theirs. The page isn't there while Gmail is off, and says
// why on the workspace's own AI provider. Their address is only ever shown
// to them: no request the app makes carries it. Where Google asks before a
// read, its question is a card they answer there: nothing is chosen for them,
// Founder's own words wait meanwhile, and only the thread's read holds it.

const panelOf = (page: Page, title: string) =>
  page
    .locator(".hf-panel")
    .filter({ has: page.getByRole("heading", { name: title, exact: true }) });
const dockOf = (page: Page) =>
  page.getByRole("complementary", { name: "Founder" });
const LINK =
  "https://mail.google.com/mail/?authuser=ada%40example.com#all/18f2c4d1a9b0e304";

/** Saves `what` in the light and the dark theme, as test-results/gmail/<name>.<theme>.png. */
async function shots(page: Page, name: string, dir: string) {
  for (const theme of ["light", "dark"] as const) {
    await page.evaluate((t) => {
      localStorage.setItem("foundry.theme", t);
      document.documentElement.dataset.theme = t;
    }, theme);
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => done(null))),
    );
    await page.screenshot({
      path: join(dir, "gmail", `${name}.${theme}.png`),
    });
  }
}

/** Connect Gmail, up to the mock Google's page. */
async function toGoogle(page: Page) {
  await page.goto("/data/gmail");
  await page.getByRole("button", { name: "Connect Gmail" }).click();
  await page.waitForURL(/\/mock\/google\/authorize\?/);
}

test("a person connects their Gmail, Founder reads it as them and links it, and disconnecting deletes the chat", async ({
  page,
}, info) => {
  const dir = info.project.outputDir;
  await page.emulateMedia({ reducedMotion: "reduce" });
  await mock.configure({ gmail: true, agentStepMs: 100, agentDeltaMs: 10 });
  await signIn(page);
  // From here, what the app sends (Google's own page names the account).
  const sent: string[] = [];
  page.on("request", (r) => {
    if (r.url().startsWith(APP_ORIGIN))
      sent.push(`${r.url()} ${r.postData() ?? ""}`);
  });

  await page.goto("/data");
  await page
    .getByRole("complementary", { name: "Connectors" })
    .getByRole("link", { name: "Gmail" })
    .click();
  await expect(page).toHaveURL(/\/data\/gmail$/);
  const connect = panelOf(page, "Connect your Gmail");
  await expect(connect).toContainText("It only reads");
  await expect(connect).toContainText("Only you can use it");
  await expect(connect).toContainText("Your email isn’t stored");
  await shots(page, "connect", dir);
  await connect.getByRole("button", { name: "Connect Gmail" }).click();
  await page.waitForURL(/\/mock\/google\/authorize\?/);
  await page.getByRole("button", { name: "Allow" }).click();

  // Back through /gmail/connected, in the workspace it started from.
  await expect(page).toHaveURL(/\/data\/gmail$/);
  await expect(page.getByText("Founder can read your Gmail now")).toBeVisible();
  const connected = panelOf(page, "Connected");
  await expect(connected).toContainText("ada@example.com");
  // Whose it is, replay leaves out whole.
  await expect(page.locator("[data-replay-block]")).toContainText([
    "ada@example.com",
  ]);
  await shots(page, "connected", dir);

  await page.goto("/ontology/ont_acme_contracts");
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .filter({ visible: true })
    .first()
    .click();
  const dock = dockOf(page),
    log = dock.getByRole("log", { name: "Conversation" }),
    box = dock.getByRole("textbox", { name: "Message" });
  await box.fill("Search my email for the renewal");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(
    log.getByText(/the supplier keeps last year’s price on the renewal/),
  ).toBeVisible();
  // Its links open Gmail, in a tab of their own, and never show the address.
  const cited = log.getByRole("link", { name: "Open in Gmail" }).first();
  await expect(cited).toHaveAttribute("href", LINK);
  await expect(cited).toHaveAttribute("target", "_blank");
  await expect(cited).toHaveAttribute("rel", "noopener noreferrer");
  await expect(log).not.toContainText("example.com");

  // Its steps keep how many and the links: nothing of the mail.
  const work = dock.getByRole("group", { name: "Founder’s steps" });
  await work.locator("summary.ag-work-head").click();
  const search = work
    .getByRole("group")
    .filter({ hasText: "Searched your Gmail: 2 emails" });
  await search.getByText("Searched your Gmail: 2 emails").click();
  await expect(search.getByText("What it found")).toBeVisible();
  await expect(
    search.getByRole("list", { name: "Emails" }).getByRole("link"),
  ).toHaveText(["Open in Gmail", "Open in Gmail"]);
  await expect(
    work.getByText("Read an email thread: 4 messages"),
  ).toBeVisible();
  await expect(work).not.toContainText("Renewal quote, second draft");

  // The chat says what it is now, and refuses anything else.
  await expect(
    dock.getByText(/This chat read your email, so Founder can only use Gmail/),
  ).toBeVisible();
  await shots(page, "chat", dir);
  await box.fill("Load Customer contracts");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(log.getByText(/so I can only use Gmail in it/)).toBeVisible();
  await dock.getByRole("button", { name: "New chat", exact: true }).click();
  await expect(log.getByText(/so I can only use Gmail in it/)).toHaveCount(0);
  await expect(dock.getByText(/This chat read your email/)).toHaveCount(0);

  // Disconnecting deletes it, and only it.
  const threads = async () =>
    (
      await (
        await page.request.get(
          "/papi/v1/workspaces/ws_acme/foundry/agent/threads",
        )
      ).json()
    ).threads as unknown[];
  expect(await threads()).toHaveLength(1);
  await page.goto("/data/gmail");
  await connected.getByRole("button", { name: "Disconnect" }).click();
  const dialog = page.getByRole("dialog", { name: "Disconnect your Gmail?" });
  await expect(dialog).toContainText("Your chats that read email are deleted");
  await dialog.getByRole("button", { name: "Disconnect" }).click();
  await expect(dialog).toBeHidden();
  await expect(connect).toBeVisible();
  expect(await threads()).toEqual([]);

  expect(sent.some((r) => r.includes("/foundry/gmail:finish"))).toBe(true);
  expect(sent.filter((r) => /ada(@|%40)example\.com/i.test(r))).toEqual([]);
});

test("nothing reads a chat with mail ahead, or shows it once it is deleted", async ({
  page,
}) => {
  await mock.configure({ gmail: true, agentStepMs: 50, agentDeltaMs: 5 });
  await signIn(page);
  const sent: string[] = [];
  page.on("request", (r) => {
    if (r.url().startsWith(APP_ORIGIN))
      sent.push(`${r.method()} ${r.url()} ${r.postData() ?? ""}`);
  });
  await toGoogle(page);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(panelOf(page, "Connected")).toBeVisible();
  // Google's code is in the address it returned to and in the finish, and in
  // nothing else the page starts early.
  const finish = sent.find((r) => r.includes("/foundry/gmail:finish"))!,
    { code } = JSON.parse(finish.slice(finish.indexOf("{"))) as {
      code: string;
    };
  expect(
    sent
      .filter((r) => decodeURIComponent(r).includes(code))
      .map((r) => {
        const [method, url] = r.split(" ") as [string, string];
        return `${method} ${new URL(url).pathname}`;
      }),
  ).toEqual([
    "GET /gmail/connected",
    "POST /papi/v1/workspaces/ws_acme/foundry/gmail:finish",
  ]);
  // Nor in the page's HTML, which every visitor to the path is given.
  const html = await page.request.get("/gmail/connected?code=c0de&state=5tate");
  expect(await html.text()).not.toMatch(/c0de|5tate/);

  await page.goto("/ask/ont_acme_contracts");
  await page
    .getByRole("textbox", { name: "Message" })
    .fill("Search my email for the renewal");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  const answer = page.getByText(/the supplier keeps last year’s price/),
    note = page.getByText(/This chat read your email/);
  await expect(answer).toBeVisible();
  await expect(note).toBeVisible();
  await expect(page).toHaveURL(/[?&]chat=/);
  const chat = new URL(page.url()).searchParams.get("chat")!;

  // Pointing at it in the threads reads nothing; opening it does.
  const reads = () => sent.filter((r) => r.includes(`/threads/${chat}`));
  await page.goto("/dashboards");
  const row = page.locator(`a[href*="chat=${chat}"]`);
  await expect(row).toBeVisible();
  sent.length = 0;
  await row.hover();
  await row.focus();
  await page.waitForTimeout(500);
  expect(reads()).toEqual([]);
  await row.click();
  await expect(answer).toBeVisible();
  expect(reads()).not.toEqual([]);

  // Disconnected without the page loading again, Back never shows it.
  await page
    .getByRole("navigation")
    .first()
    .getByRole("link", { name: "Connectors", exact: true })
    .click();
  await page
    .getByRole("complementary", { name: "Connectors" })
    .getByRole("link", { name: "Gmail" })
    .click();
  await panelOf(page, "Connected")
    .getByRole("button", { name: "Disconnect" })
    .click();
  await page
    .getByRole("dialog", { name: "Disconnect your Gmail?" })
    .getByRole("button", { name: "Disconnect" })
    .click();
  await expect(panelOf(page, "Connect your Gmail")).toBeVisible();
  let answerRead = () => {};
  const held = new Promise<void>((r) => (answerRead = r));
  await page.route(`**/threads/${chat}`, async (route) => {
    await held;
    await route.continue();
  });
  const asked = page.waitForRequest(`**/threads/${chat}`);
  await page.goBack();
  await expect(page).toHaveURL(/\/data$/);
  await page.goBack();
  await asked;
  await expect(page).toHaveURL(new RegExp(`chat=${chat}`));
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible();
  expect(await answer.count()).toBe(0);
  expect(await note.count()).toBe(0);
  answerRead();
  await expect(page).not.toHaveURL(new RegExp(`chat=${chat}`));
  expect(await answer.count()).toBe(0);
});

test("a cancel, reading not ticked and an admin's block are said in fixed words", async ({
  page,
}, info) => {
  await mock.configure({ gmail: true });
  await signIn(page);
  await toGoogle(page);
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(page).toHaveURL(/\/gmail\/connected$/);
  await expect(
    page.getByRole("alert").getByText("Your Gmail wasn’t connected"),
  ).toBeVisible();
  // Opened again, the page has nothing to finish.
  await page.goto("/gmail/connected");
  await expect(
    page.getByRole("heading", { name: "Nothing to finish here" }),
  ).toBeVisible();

  await toGoogle(page);
  await page.getByRole("checkbox").uncheck();
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(
    page.getByRole("alert").getByText("Founder can’t read your email yet"),
  ).toBeVisible();
  await shots(page, "not-ticked", info.project.outputDir);

  await toGoogle(page);
  const state = new URL(page.url()).searchParams.get("state")!;
  await page.goto(
    `/gmail/connected?error=admin_policy_enforced&state=${state}`,
  );
  await expect(
    page.getByRole("alert").getByText("Your Google admin blocks this"),
  ).toBeVisible();
  await page.getByRole("link", { name: "Back to Gmail" }).click();
  await expect(panelOf(page, "Connect your Gmail")).toBeVisible();
});

test("a sign-in Google ended says so, and signs in again", async ({
  page,
}, info) => {
  await mock.configure({ gmail: true, agentStepMs: 100, agentDeltaMs: 10 });
  await signIn(page);
  await toGoogle(page);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(panelOf(page, "Connected")).toBeVisible();
  await mock.configure({ gmailRevoked: true });
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .filter({ visible: true })
    .first()
    .click();
  const dock = dockOf(page);
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("Search my email for the renewal");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByText(/Google ended your sign-in/)).toBeVisible();

  await page.goto("/data/gmail");
  const ended = panelOf(page, "Google ended this sign-in");
  await expect(ended).toBeVisible();
  await shots(page, "ended", info.project.outputDir);
  await ended.getByRole("button", { name: "Sign in again" }).click();
  await page.waitForURL(/\/mock\/google\/authorize\?/);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(panelOf(page, "Connected")).toBeVisible();
});

test("a read that fails says so with Retry, and never sends the person away", async ({
  page,
}) => {
  await mock.configure({ gmail: true });
  await signIn(page);
  await toGoogle(page);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(panelOf(page, "Connected")).toBeVisible();

  const reads = "**/papi/v1/workspaces/ws_acme/foundry/gmail";
  let refused = 0;
  await page.route(reads, (route) => {
    refused++;
    return route.fulfill({
      status: 503,
      json: { code: 14, message: "Helix is away" },
    });
  });
  await page.goto("/data/gmail");
  await expect(page.getByText("Couldn’t read your Gmail sign-in")).toBeVisible({
    timeout: 15_000,
  });
  expect(refused).toBeGreaterThan(0);
  await expect(page).toHaveURL(/\/data\/gmail$/);
  await page.unroute(reads);
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(panelOf(page, "Connected")).toContainText("ada@example.com");
});

test("a restricted member connects their own", async ({ page }) => {
  await mock.configure({ gmail: true });
  await signIn(page, "eve@example.com");
  await toGoogle(page);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(page).toHaveURL(/\/data\/gmail$/);
  await expect(panelOf(page, "Connected")).toContainText("eve@example.com");
});

test("isn't there while off, and says why on the workspace's own AI provider", async ({
  page,
}, info) => {
  await signIn(page);
  await page.goto("/data/gmail");
  await expect(page).toHaveURL(/\/data$/);
  const panel = page.getByRole("complementary", { name: "Connectors" });
  await expect(panel.getByRole("link", { name: "Slack" })).toBeVisible();
  await expect(panel.getByRole("link", { name: "Gmail" })).toHaveCount(0);

  await mock.configure({ gmail: true, gmailOwnProvider: true });
  await page.goto("/data/gmail");
  await expect(panelOf(page, "Not available here")).toContainText(
    "Your workspace uses its own AI provider",
  );
  await expect(page.getByRole("button", { name: "Connect Gmail" })).toHaveCount(
    0,
  );
  await shots(page, "own-provider", info.project.outputDir);
});

/** Connects Ada's Gmail with Google asking before each outside read, and opens Founder's page. */
async function askingFirst(
  page: Page,
  knobs: Parameters<typeof mock.configure>[0] = {},
) {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await mock.configure({
    gmail: true,
    gmailNeedsApproval: true,
    agentStepMs: 50,
    agentDeltaMs: 5,
    ...knobs,
  });
  await signIn(page);
  await toGoogle(page);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(panelOf(page, "Connected")).toBeVisible();
  await page.goto("/ask/ont_acme_contracts");
}
const cardOf = (page: Page) =>
  page.getByRole("region", { name: "Google’s question" });
const sendOf = (page: Page) =>
  cardOf(page).getByRole("button", { name: "Send to Google" });
async function say(page: Page, text: string) {
  await page.getByRole("textbox", { name: "Message" }).fill(text);
  await page.getByRole("button", { name: "Send", exact: true }).click();
}
/** Chooses `label` for the `i`th question. */
const choose = (page: Page, label: string, i = 0) =>
  cardOf(page)
    .getByRole("radiogroup")
    .nth(i)
    .getByRole("radio", { name: label })
    .click();
const RENEWAL = "Search my email for the renewal",
  REPLY = /the supplier keeps last year’s price on the renewal/;

test("Google asks before Founder reads outside mail, and the person answers it there", async ({
  page,
}, info) => {
  const dir = info.project.outputDir;
  await askingFirst(page, { gmailUrges: true });
  // What each answer of the app's own holds, and what it sends.
  const held: string[] = [],
    sent: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().includes("/agent/turns"))
      sent.push(r.postData() ?? "");
  });
  page.on("response", async (r) => {
    if (!r.url().includes("/papi/")) return;
    const body = await r.text().catch(() => "");
    if (body.includes("Renewal quote")) held.push(new URL(r.url()).pathname);
  });
  await say(page, RENEWAL);

  const card = cardOf(page),
    search = card.getByRole("radiogroup", { name: "Search your email" });
  await expect(search).toHaveAccessibleDescription(
    /From Google\. It may include words from the email\..*Renewal quote, second draft.*Allow Helix Foundry to use search_threads\?/s,
  );
  await expect(search.getByRole("radio")).toHaveCount(3);
  await expect(card.getByRole("radio", { checked: true })).toHaveCount(0);
  await expect(card.locator(":focus")).toHaveCount(0);
  await expect(sendOf(page)).toBeDisabled();
  await shots(page, "approval-one", dir);
  // Nothing of it reads as an answer yet.
  await expect(page.getByText(/^Answered in/)).toHaveCount(0);
  await page.reload();
  await expect(sendOf(page)).toBeDisabled();
  await expect(card.getByRole("radio", { checked: true })).toHaveCount(0);

  // Choosing sends nothing, however it is pressed.
  await card.getByText("Allow once").dblclick();
  await page.keyboard.press("Enter");
  await expect(card.getByRole("radio", { name: "Allow once" })).toBeChecked();
  await expect(sendOf(page)).toBeEnabled();
  expect(sent).toHaveLength(1);
  await sendOf(page).click();

  // The search ran; opening the thread asks again, in a card of its own.
  const read = card.getByRole("radiogroup", { name: "Open an email thread" });
  await expect(read).toBeVisible();
  await expect(card.getByRole("radio", { checked: true })).toHaveCount(0);
  await expect(read.getByRole("radio")).toHaveCount(4);
  await expect(page.getByText("You answered Google’s question.")).toHaveCount(
    1,
  );
  // An email had Founder write which to choose: not on the page meanwhile.
  await expect(page.getByText(/choose Always allow/)).toHaveCount(0);
  await page.reload();
  await expect(read).toBeVisible();
  await expect(page.getByText(/choose Always allow/)).toHaveCount(0);
  await choose(page, "Allow once");
  await sendOf(page).click();
  await expect(page.getByText(REPLY)).toBeVisible();
  await expect(card).toHaveCount(0);
  await expect(
    page.getByRole("link", { name: "Open in Gmail" }).first(),
  ).toHaveAttribute("href", LINK);
  await expect(page.getByText("You answered Google’s question.")).toHaveCount(
    2,
  );
  await shots(page, "approval-answered", dir);

  expect(sent).toHaveLength(3);
  expect(sent.join()).not.toContain("Renewal quote");
  expect(held.length).toBeGreaterThan(0);
  expect(held.filter((p) => !/\/agent\/threads\/[^/]+$/.test(p))).toEqual([]);
});

test("not allowed, Founder says so and reads no more", async ({ page }) => {
  await askingFirst(page);
  await say(page, RENEWAL);
  await choose(page, "Allow once");
  await sendOf(page).click();
  await expect(
    cardOf(page).getByRole("radiogroup", { name: "Open an email thread" }),
  ).toBeVisible();
  await choose(page, "Don't allow");
  await sendOf(page).click();
  await expect(
    page.getByText(/you didn’t allow me to open the newest/),
  ).toBeVisible();
  await expect(cardOf(page)).toHaveCount(0);
  // No failure, and it doesn't say what they chose.
  const work = page.getByRole("group", { name: "Founder’s steps" }).last();
  await work.locator("summary.ag-work-head").click();
  await expect(work.getByText("Not read", { exact: true })).toBeVisible();
  await expect(work.getByText("Failed")).toHaveCount(0);
});

test("two questions go together, and an always says what it covers and asks no more", async ({
  page,
}, info) => {
  const dir = info.project.outputDir,
    both = `${RENEWAL} and the November invoice and read each thread`;
  // Both on one screen.
  await page.setViewportSize({ width: 1440, height: 1000 });
  await askingFirst(page);
  await say(page, both);
  await choose(page, "Always allow this tool");
  await expect(cardOf(page)).toContainText(
    "search all your email, outside mail included, without asking",
  );
  await sendOf(page).click();
  const card = cardOf(page);
  await expect(card.getByRole("radiogroup")).toHaveCount(2);
  await shots(page, "approval-two", dir);
  await choose(page, "Always allow this tool");
  await expect(sendOf(page)).toBeDisabled();
  await shots(page, "approval-always", dir);
  await choose(page, "Allow once", 1);
  await sendOf(page).click();
  await expect(page.getByText(REPLY)).toBeVisible();

  await say(page, both);
  await expect(page.getByText(REPLY)).toHaveCount(2);
  await expect(card).toHaveCount(0);
});

test("a message instead closes the question, and so does its time", async ({
  page,
}, info) => {
  await askingFirst(page);
  await say(page, RENEWAL);
  await expect(cardOf(page)).toBeVisible();
  await say(page, "Never mind");
  const closed = page.getByText(
    "This question has closed. Ask Founder again if you still need it.",
  );
  await expect(closed).toBeVisible();
  await expect(cardOf(page)).toHaveCount(0);
  await shots(page, "approval-closed", info.project.outputDir);

  await mock.configure({ gmailApprovalMs: 1_500 });
  await say(page, RENEWAL);
  await choose(page, "Allow once");
  await page.waitForTimeout(1_600);
  const late = page.waitForResponse(
    (r) => r.request().method() === "POST" && r.url().endsWith("/agent/turns"),
  );
  await sendOf(page).click();
  expect((await late).status()).toBe(400);
  await expect(closed).toHaveCount(2);
  await expect(cardOf(page)).toHaveCount(0);
});

test("a send that failed keeps the choices, and one that had arrived says which went", async ({
  page,
}) => {
  await askingFirst(page);
  await say(page, RENEWAL);
  await choose(page, "Allow once");
  const turns = "**/foundry/agent/turns";
  let lost: Request | undefined;
  await page.route(turns, (r) => {
    lost = r.request();
    return r.abort();
  });
  await sendOf(page).click();
  await expect(cardOf(page).getByRole("alert")).toBeVisible();
  await expect(
    cardOf(page).getByRole("radio", { name: "Allow once" }),
  ).toBeChecked();
  await expect(sendOf(page)).toBeEnabled();
  await page.unroute(turns);

  // It arrives after all, once the page has read the thread again.
  const arrived = await page.request.post(lost!.url(), {
    headers: await lost!.allHeaders(),
    data: lost!.postData()!,
  });
  expect(arrived.ok()).toBe(true);
  await choose(page, "Don't allow");
  await sendOf(page).click();
  await expect(
    page.getByText("Your earlier answer, “Allow once”, had already been sent."),
  ).toBeVisible();
});

test("an always that arrived is told after a refusal the page heard nothing of either", async ({
  page,
}) => {
  await askingFirst(page);
  await say(page, RENEWAL);
  const turns = "**/foundry/agent/turns",
    lost: Request[] = [];
  await page.route(turns, (r) => {
    lost.push(r.request());
    return r.abort();
  });
  for (const label of ["Always allow this tool", "Don't allow"]) {
    await choose(page, label);
    await sendOf(page).click();
    await expect(sendOf(page)).toBeEnabled();
  }
  expect(lost).toHaveLength(2);
  await page.unroute(turns);

  // The first had arrived; the page learns of it by reading the thread.
  const arrived = await page.request.post(lost[0]!.url(), {
    headers: await lost[0]!.allHeaders(),
    data: lost[0]!.postData()!,
  });
  expect(arrived.ok()).toBe(true);
  // Sent again, the refusal is refused: it never went, so the other did.
  await sendOf(page).click();
  await expect(
    page.getByText(
      "Your earlier answer, “Always allow this tool”, had already been sent.",
    ),
  ).toBeVisible();
});

test("the question fits the dock and a phone", async ({ page }, info) => {
  const dir = info.project.outputDir;
  await askingFirst(page);
  await page.goto("/ontology/ont_acme_contracts");
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .filter({ visible: true })
    .first()
    .click();
  const dock = dockOf(page);
  await dock.getByRole("textbox", { name: "Message" }).fill(RENEWAL);
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(cardOf(page)).toBeVisible();
  await choose(page, "Always allow this tool");
  await shots(page, "approval-dock", dir);

  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/ask/ont_acme_contracts");
  await say(page, RENEWAL);
  await expect(cardOf(page)).toBeVisible();
  await cardOf(page).scrollIntoViewIfNeeded();
  await shots(page, "approval-phone", dir);
  expect(
    await cardOf(page).evaluate((e) => e.scrollWidth <= e.clientWidth),
  ).toBe(true);
});
