import { join } from "node:path";
import type { Page } from "@playwright/test";
import { expect, mock, signIn, test } from "./support/mock";

// Search your Slack (Founder in Slack, /slack/connected) against the mock
// (mock/routes/slack.ts, agent.ts): a member signs in to the workspace's
// Slack app through the mock Slack's page, which links them; Founder then
// searches their Slack as them, its step keeping only how many it found,
// where and the permalinks, which open Slack; they disconnect it. A cancel
// is said in fixed words, and the panel hides while Helix doesn't offer it.

const settingsPanel = (page: Page, title: string) =>
  page
    .locator(".hf-panel")
    .filter({ has: page.getByRole("heading", { name: title, exact: true }) });
const dockOf = (page: Page) =>
  page.getByRole("complementary", { name: "Founder" });
const DM = "https://acme.slack.com/archives/D0ADA0001/p1765001200000400";

/** Ada adds Helix Foundry to Acme's Slack from Connectors › Slack. */
async function addToSlack(page: Page) {
  await page.goto("/data/slack");
  await page.getByRole("button", { name: "Add to Slack" }).click();
  await page.waitForURL(/\/mock\/slack\/authorize\?/);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(page).toHaveURL(/\/data\/slack$/);
  await expect(settingsPanel(page, "Slack app")).toContainText("Acme Slack");
}

/** Connect your Slack, then the mock Slack page's `choice`. */
async function connect(page: Page, choice: "Allow" | "Cancel") {
  await settingsPanel(page, "Search your Slack")
    .getByRole("button", { name: "Connect your Slack" })
    .click();
  await page.waitForURL(/\/mock\/slack\/authorize\?/);
  await expect(
    page.getByText(/Helix Foundry asks to search the public channels/),
  ).toBeVisible();
  await page.getByRole("button", { name: choice }).click();
}

test("a member connects their Slack, Founder searches it as them, and they disconnect it", async ({
  page,
}, info) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await mock.configure({ slackUserSearch: true, agentStepMs: 100 });
  await signIn(page);
  await addToSlack(page);
  const search = settingsPanel(page, "Search your Slack");
  await expect(search).toContainText(
    "Founder searches your Slack live, as you",
  );
  await expect(search).toContainText(
    "Foundry keeps no message text from Slack",
  );
  await connect(page, "Allow");

  // Back through /slack/connected, in the workspace it started from.
  await expect(page).toHaveURL(/\/data\/slack$/);
  await expect(
    page.getByText("Founder can search your Slack now"),
  ).toBeVisible();
  await expect(search).toContainText("Ada Lovelace");
  await expect(search).toContainText("Connected");
  await expect(search).toContainText(
    "public channels, private channels you’re in, group messages, direct messages",
  );
  // Her Slack account is in it: replay leaves it out whole.
  await expect(search.locator("[data-replay-block]")).toContainText(
    "Ada Lovelace",
  );
  // The sign-in linked her Slack account.
  await expect(settingsPanel(page, "Your Slack account")).toContainText(
    "U0ADA",
  );
  for (const theme of ["light", "dark"] as const) {
    await page.evaluate((t) => {
      localStorage.setItem("foundry.theme", t);
      document.documentElement.dataset.theme = t;
    }, theme);
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => done(null))),
    );
    await search.screenshot({
      path: join(info.project.outputDir, "slack-search", `panel.${theme}.png`),
    });
  }

  await page.goto("/ontology/ont_acme_contracts");
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .filter({ visible: true })
    .first()
    .click();
  const dock = dockOf(page);
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("Search my Slack for the Globex renewal");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(
    dock.getByText(/I found 4 messages in your Slack about/),
  ).toBeVisible();
  // Its permalinks open Slack, in a tab of their own.
  const cited = dock
    .getByRole("log", { name: "Conversation" })
    .getByRole("link", { name: DM })
    .first();
  await expect(cited).toHaveAttribute("href", DM);
  await expect(cited).toHaveAttribute("target", "_blank");
  await expect(cited).toHaveAttribute("rel", "noopener noreferrer");

  // Its step keeps how many, where and the links: no message text.
  const work = dock.getByRole("group", { name: "Founder’s steps" });
  await work.locator("summary.ag-work-head").click();
  const step = work
    .getByRole("group")
    .filter({ hasText: "Searched Slack: 4 messages in #deals, #sales" });
  await step.getByText("Searched Slack: 4 messages in #deals, #sales").click();
  await expect(step.getByText("What it found")).toBeVisible();
  await expect(
    step.getByRole("list", { name: "Messages it found" }).getByRole("link"),
  ).toHaveCount(4);
  await expect(step.getByText("What it returned")).toHaveCount(0);
  await expect(step).not.toContainText("Globex wants to renew");
  await page.screenshot({
    path: join(info.project.outputDir, "slack-search", "dock.dark.png"),
  });

  await page.goto("/data/slack");
  await search.getByRole("button", { name: "Disconnect" }).click();
  const dialog = page.getByRole("dialog", { name: "Disconnect your Slack?" });
  await dialog.getByRole("button", { name: "Disconnect" }).click();
  await expect(dialog).toBeHidden();
  await expect(
    search.getByRole("button", { name: "Connect your Slack" }),
  ).toBeVisible();
  // Disconnecting keeps her link.
  await expect(settingsPanel(page, "Your Slack account")).toContainText(
    "U0ADA",
  );
});

test("a cancel on Slack's page says so in fixed words, and nothing is connected", async ({
  page,
}) => {
  await mock.configure({ slackUserSearch: true });
  await signIn(page);
  await addToSlack(page);
  await connect(page, "Cancel");
  await expect(page).toHaveURL(/\/slack\/connected$/);
  await expect(
    page.getByRole("alert").getByText("Your Slack wasn’t connected"),
  ).toBeVisible();
  await page.getByRole("link", { name: "Open Founder in Slack" }).click();
  await expect(
    settingsPanel(page, "Search your Slack").getByRole("button", {
      name: "Connect your Slack",
    }),
  ).toBeVisible();
  // Opened again, the page has nothing to finish.
  await page.goto("/slack/connected");
  await expect(
    page.getByRole("heading", { name: "Nothing to finish here" }),
  ).toBeVisible();
});

test("the panel hides while Helix doesn't offer the search", async ({
  page,
}) => {
  await signIn(page);
  await addToSlack(page);
  await expect(settingsPanel(page, "Your Slack account")).toBeVisible();
  await expect(settingsPanel(page, "Search your Slack")).toHaveCount(0);
});
