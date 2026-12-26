import { join } from "node:path";
import type { Page } from "@playwright/test";
import { APP_ORIGIN, expect, mock, signIn, test } from "./support/mock";

// A person's own Gmail for Founder (Connectors › Gmail, /gmail/connected)
// against the mock (mock/routes/gmail.ts, agent.ts): they connect it at the
// mock Google's page, Founder searches and reads it as them, keeping only
// how many and links that open Gmail, the chat then uses nothing else and
// says when it is deleted, and disconnecting deletes it. A cancel, reading
// not ticked and an admin's block are said in fixed words. A restricted
// member connects theirs. The page isn't there while Gmail is off, and says
// why on the workspace's own AI provider. Their address is only ever shown
// to them: no request the app makes carries it.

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
