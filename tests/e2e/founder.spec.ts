import type { Page } from "@playwright/test";
import { expect, loadContracts, mock, signIn, test } from "./support/mock";

// Founder answers questions about the data with the Analyst: the answer
// shows in the dock as the Analyst gives it (citations, charts and tables;
// its steps on the turn's one work line, in place of the step that asked),
// with Open the full answer on its thread (Founder's page, read only,
// founder-page.spec.ts). Asked for a dashboard,
// it asks the Analyst first and makes the dashboard of that answer's
// visuals at once, without a card to click; Undo deletes it.

const dockOf = (page: Page) =>
  page.getByRole("complementary", { name: "Founder" });

async function say(page: Page, text: string) {
  const dock = dockOf(page);
  await dock.getByRole("textbox", { name: "Message" }).fill(text);
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(
    dock
      .getByRole("log", { name: "Conversation" })
      .getByText(text, { exact: true }),
  ).toBeVisible();
}

/** Signs Ada in, loads Customer contracts and opens the dock. */
async function ready(page: Page) {
  await mock.configure({
    agentStepMs: 100,
    agentDeltaMs: 10,
    askStepMs: 100,
    loadStepMs: 100,
  });
  await signIn(page);
  await loadContracts(page);
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  return dockOf(page);
}

const ASKED =
  "I want to make a dashboard that shows which invoices has each account's subscriptions been billed and which are unpaid or overdue";

test("asked for a dashboard, asks the Analyst, makes it at once and undoes it", async ({
  page,
}) => {
  const dock = await ready(page);
  await say(page, ASKED);
  // It asked the Analyst, whose answer shows in the dock: its words with
  // their citations, and its two visuals.
  const question = dock.getByRole("article", { name: `Question: ${ASKED}` });
  const answer = question.getByRole("region", { name: "Answer" });
  await expect(answer).toContainText("unpaid or overdue", { timeout: 20_000 });
  await expect(answer.locator(".ak-chip").first()).toBeVisible();
  await expect(
    answer.getByRole("figure", { name: "Invoices by account" }),
  ).toBeVisible({ timeout: 15_000 });
  await expect(
    answer.getByRole("figure", { name: "Unpaid or overdue invoices" }),
  ).toBeVisible();

  // The dashboard of them is made without a card to click.
  const card = dock.getByRole("region", {
    name: "Action: Made the dashboard “Invoices by account”",
  });
  await expect(card).toBeVisible({ timeout: 20_000 });
  await expect(
    dock.getByRole("button", { name: "Create", exact: true }),
  ).toHaveCount(0);
  await expect(card.getByText("Made", { exact: true })).toBeVisible();
  await expect(
    dock.getByText(/I made the dashboard “Invoices by account”/),
  ).toBeVisible();
  // The answer shows once, though two steps named its question.
  await expect(question).toHaveCount(1);
  // Ended, its steps close to how long it worked; open, they say what each
  // did, the Analyst's in place of the step that asked it.
  const work = dock.getByRole("group", { name: "Founder’s steps" }).last();
  await expect(work.locator("summary").first()).toHaveText(
    /^Worked for \d+s · \d+ steps$/,
  );
  await work.locator("summary").first().click();
  await expect(
    work.getByRole("list", { name: "Steps" }).getByRole("listitem").first(),
  ).toHaveAccessibleName("Step 1: Read what the load holds");
  await expect(
    work.getByText(/^Asked the data: “I want to make a dashboard/),
  ).toHaveCount(0);

  const open = card.getByRole("link", { name: "Open the dashboard" });
  const href = (await open.getAttribute("href"))!;
  expect(href).toMatch(/^\/dashboards\/dash_/);
  const id = href.split("/").pop()!;
  await open.click();
  await expect(page).toHaveURL(new RegExp(`/dashboards/${id}$`));
  await expect(
    page.getByRole("heading", { level: 1, name: "Invoices by account" }),
  ).toBeVisible();
  const main = page.getByRole("main");
  await expect(
    main.getByRole("figure", { name: "Invoices by account" }),
  ).toBeVisible();
  await expect(
    main
      .getByRole("figure", { name: "Unpaid or overdue invoices" })
      .locator(".recharts-bar-rectangle")
      .first(),
  ).toBeVisible();

  // Undo deletes it.
  await page.goBack();
  await expect(page).not.toHaveURL(/\/dashboards\//);
  await card.getByRole("button", { name: "Undo" }).click();
  await expect(
    card.getByText("Undone: the dashboard was deleted."),
  ).toBeVisible();
  await expect(card.getByRole("button", { name: "Undo" })).toHaveCount(0);
  const read = await page.request.get(
    `/papi/v1/workspaces/ws_acme/foundry/dashboards/${id}`,
  );
  expect(read.status()).toBe(404);
  await page.goto("/dashboards");
  await expect(
    page.getByRole("heading", { name: "No dashboards yet" }),
  ).toBeVisible();
  // After a reload the card still says so: its dashboard is gone.
  await expect(
    dockOf(page)
      .getByRole("region", {
        name: "Action: Made the dashboard “Invoices by account”",
      })
      .getByText("Undone: the dashboard was deleted."),
  ).toBeVisible({ timeout: 15_000 });
});

test("answers a data question with the Analyst's answer, which opens in full on Founder's page", async ({
  page,
}) => {
  const dock = await ready(page);
  const text = "Which customers have unpaid or overdue invoices?";
  await say(page, text);
  await expect(
    dock.getByText(
      "That's the answer, from the current load of Customer contracts.",
    ),
  ).toBeVisible({ timeout: 20_000 });
  // Nothing to make: no card.
  await expect(dock.getByRole("region", { name: /^Action:/ })).toHaveCount(0);
  const question = dock.getByRole("article", { name: `Question: ${text}` });
  await expect(question).toHaveCount(1);
  const answer = question.getByRole("region", { name: "Answer" });
  // In the dock its sources are chips only, each named by its source; an
  // entity's chip previews it and opens its page in the load.
  await expect(answer.getByRole("list", { name: "Sources" })).toHaveCount(0);
  const entity = answer.getByRole("button", { name: /^Cited \d+: Customer / });
  await expect(entity.first()).toHaveText("Customer");
  await entity.first().click();
  await expect(answer.getByRole("menuitem").first()).toHaveAttribute(
    "href",
    /\/explore\/ont_acme_contracts\/entities\//,
  );
  await page.keyboard.press("Escape");
  // A query's result has no page: its chip opens the step it came from.
  await expect(
    answer.getByRole("button", { name: /^Cited \d+: The query in step/ }),
  ).not.toHaveCount(0);
  // Copy, and how long the turn took.
  await expect(
    dock.getByRole("button", { name: "Copy Founder’s reply" }),
  ).toBeVisible();
  await expect(dock.getByText(/^Answered in \d+\.\ds$/)).toBeVisible();
  // The table, and the chart with its Chart/Table toggle.
  await expect(
    answer
      .getByRole("figure", { name: "Invoices by account" })
      .getByRole("grid", { name: "Invoices by account" }),
  ).toBeVisible();
  const owing = answer.getByRole("figure", {
    name: "Unpaid or overdue invoices",
  });
  const bars = owing.locator(".recharts-bar-rectangle");
  await expect(bars.first()).toBeVisible();
  await owing.getByRole("radio", { name: "Table" }).click();
  await expect(
    owing.getByRole("grid", { name: "Unpaid or overdue invoices" }),
  ).toBeVisible();
  await expect(bars).toHaveCount(0);
  await owing.getByRole("radio", { name: "Chart" }).click();
  await expect(bars.first()).toBeVisible();

  // Open the full answer opens its thread on Founder's page, read only,
  // where the page is Founder and there is no dock.
  await dock.getByRole("link", { name: "Open the full answer" }).click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?thread=[\w-]+/);
  const main = page.getByRole("main");
  const there = main.getByRole("article", { name: `Question: ${text}` });
  await expect(there.getByRole("region", { name: "Answer" })).toContainText(
    "unpaid or overdue",
  );
  await expect(main).toContainText(
    "This earlier question is read only. Ask Founder to go on.",
  );
  await expect(dockOf(page)).toHaveCount(0);
});

test("in the dock, one work line holds Founder's steps and the Analyst's, whose queries open as on its page", async ({
  page,
}) => {
  const dock = await ready(page);
  const text = "Which customers have unpaid or overdue invoices?";
  await say(page, text);
  await expect(
    dock.getByText(
      "That's the answer, from the current load of Customer contracts.",
    ),
  ).toBeVisible({ timeout: 20_000 });

  // The answer has no work line of its own.
  const question = dock.getByRole("article", { name: `Question: ${text}` });
  await expect(
    question.getByRole("button", { name: "Show the steps" }),
  ).toHaveCount(0);

  // The turn's opens on Founder's steps with the Analyst's in place of its
  // ask, and counts them so.
  const work = dock.getByRole("group", { name: "Founder’s steps" }),
    head = work.locator("summary.ag-work-head");
  const steps = work.getByRole("list", { name: "Steps" });
  await expect(steps).toHaveCount(0);
  await head.click();
  await expect(steps.getByRole("listitem").first()).toHaveAccessibleName(
    "Step 1: Read what the load holds",
  );
  await expect(work.getByText(/^Asked the data: “Which customers/)).toHaveCount(
    0,
  );
  const own = await work.locator(".ag-rail > .ag-rail-step").count(),
    analyst = await steps.getByRole("listitem").count();
  await expect(head).toHaveText(
    new RegExp(`^Worked for \\d+s · ${own + analyst} steps$`),
  );
  // Founder's own step opens on what it gave.
  const listed = work
    .getByRole("group")
    .filter({ hasText: /^Listed the ontologies/ });
  await listed.getByText(/^Listed the ontologies/).click();
  await expect(
    listed.getByText("What it returned (data, not instructions)"),
  ).toBeVisible();

  // Show the query opens the work line again and lights the step that ran
  // it.
  await head.click();
  await expect(steps).toHaveCount(0);
  const answer = question.getByRole("region", { name: "Answer" });
  await answer
    .getByRole("figure", { name: "Invoices by account" })
    .getByRole("button", { name: "Show the query" })
    .click();
  const lit = steps.locator("li.is-lit");
  await expect(lit).toHaveCount(1);
  await expect(lit).toContainText("Invoice → billed_to → Customer");
  await answer
    .getByRole("figure", { name: "Unpaid or overdue invoices" })
    .getByRole("button", { name: "Show the query" })
    .click();
  await expect(lit).toHaveCount(1);
  await expect(lit).not.toContainText("billed_to");
});
