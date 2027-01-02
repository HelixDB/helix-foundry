import type { Browser, Page } from "@playwright/test";
import {
  askAnalyst,
  expect,
  file,
  loadContracts,
  mock,
  postToWfe,
  signIn,
  signInToNewWorkspace,
  test,
  uploadAndLoadContract,
} from "./support/mock";

// The free trial of Pro and what follows it (mock/routes/billing.ts): a new
// workspace's first page starts it, its days left show at the sidebar's foot
// and on Settings › Plan, and once it is over Foundry starts no work until a
// card is added: everything loaded, asked and made before still reads, what
// would start work says why it doesn't, and paying carries on what waited.
// A workspace refused a trial opens on why. None of it shows where trials
// are off. A paid plan that Foundry will stop over, cancelled or unpaid,
// warns at the sidebar's foot first.

const DAY = 86_400_000;
const WS = "/v1/workspaces/ws_acme/foundry";
const O = "/ontology/ont_acme_contracts";
const STOPPED = "Foundry has stopped working on new data";
const SIDE = ".wk-plan-line";
const end = (why: "trial" | "paid" | "person") =>
  mock.configure({ foundryPlans: { ws_acme: { ended: why } } });
const composerNote = (page: Page) =>
  page.getByRole("main").getByRole("note").filter({ hasText: STOPPED });

async function as(browser: Browser, email: string) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const page = await context.newPage();
  await signIn(page, email);
  return page;
}

test("a new workspace's first page starts its trial, and says how long is left", async ({
  page,
}) => {
  await mock.configure({ foundryTrialDays: 14 });
  await signInToNewWorkspace(page);
  // While it sets up its first ontology, too.
  const line = page.locator(SIDE);
  await expect(line).toHaveText("14 days of Pro left");
  await line.click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await expect(
    page.getByRole("heading", { name: /Foundry Pro, 14 days left/ }),
  ).toContainText("Trial");
  await expect(page.getByRole("main")).toContainText(
    "Add a card to keep syncing and answering.",
  );
  // Pro and Max alone: Free is not something to go to.
  await expect(page.getByRole("region", { name: /^Foundry / })).toHaveCount(2);
  await expect(page.getByRole("region", { name: "Foundry Pro" })).toContainText(
    "More usage",
  );
  await expect(page.getByRole("region", { name: "Foundry Max" })).toContainText(
    "Most usage",
  );
  // No amount included is named, in dollars or any other way.
  await expect(page.getByRole("main")).not.toContainText(/of AI|included/i);

  // Paying ends the trial today, and says so first.
  await page.getByRole("button", { name: "Add a card" }).click();
  const dialog = page.getByRole("dialog", { name: "Add a card" });
  await expect(dialog).toContainText(
    "You’re charged today, and your trial ends.",
  );
  await dialog.getByRole("button", { name: "Continue with Pro" }).click();
  await page.getByRole("button", { name: "Pay and subscribe" }).click();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
  await expect(line).toHaveCount(0);
  // Each plan goes on saying how much it holds beside the other.
  await expect(page.getByRole("region", { name: "Foundry Pro" })).toContainText(
    "More usage",
  );
  await expect(page.getByRole("region", { name: "Foundry Max" })).toContainText(
    "Most usage",
  );
});

test("asks for a card in the trial's last three days", async ({
  page,
  browser,
}) => {
  const endsAt = new Date(Date.now() + 2.5 * DAY);
  await mock.configure({
    foundryPlans: { ws_acme: { trial: { endsInDays: 2.5 } } },
  });
  await signIn(page);
  const weekday = endsAt.toLocaleDateString("en-US", { weekday: "long" });
  await expect(page.locator(SIDE)).toHaveText(
    `Pro ends ${weekday}. Add a card`,
  );
  await page.locator(SIDE).click();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro, 3 days left/ }),
  ).toBeVisible();

  // A member is told, and can't change the plan.
  const alan = await as(browser, "alan@example.com");
  await expect(alan.locator(SIDE)).toHaveText(
    `Pro ends ${weekday}. Ask an owner or admin.`,
  );
  await expect(alan.locator(`a${SIDE}`)).toHaveCount(0);
  await alan.goto("/settings/billing");
  await expect(
    alan.getByRole("heading", { name: /Foundry Pro, 3 days left/ }),
  ).toBeVisible();
  await expect(alan.getByRole("button", { name: /Add a card/ })).toHaveCount(0);
  await expect(
    alan.getByText("Only owners and admins can change the plan."),
  ).toBeVisible();
  await alan.context().close();
});

test("says when a trial starts, on the plan page alone", async ({ page }) => {
  await mock.configure({
    foundryPlans: { ws_acme: { trial: { startsInDays: 10, endsInDays: 24 } } },
  });
  await signIn(page);
  await page.goto("/settings/billing");
  await expect(
    page.getByRole("heading", { name: /Foundry Free/ }),
  ).toBeVisible();
  const day = (n: number) =>
    new Date(Date.now() + n * DAY).toLocaleDateString("en-GB", {
      day: "numeric",
      month: "long",
      timeZone: "UTC",
    });
  await expect(page.getByRole("main")).toContainText(
    `Your free trial of Pro starts on ${day(10)} and ends on ${day(24)}. After that it needs a card to keep syncing and answering.`,
  );
  await expect(page.locator(SIDE)).toHaveCount(0);
});

test("an ended trial still reads all it held, and starts nothing", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await mock.configure({ loadStepMs: 100, askStepMs: 100 });
  await signIn(page);
  await uploadAndLoadContract(page);
  const loadPath = new URL(page.url()).pathname;
  const question = "How are the invoices doing?";
  await expect(
    (await askAnalyst(page, question)).getByRole("region", { name: "Answer" }),
  ).toBeVisible({ timeout: 15_000 });
  const thread = page.url();
  const { dashboard } = await postToWfe(page, `${WS}/dashboards`, {
    name: "Invoices",
    clientToken: "d",
    specJson: JSON.stringify({
      v: 1,
      tiles: [
        {
          id: "t",
          title: "Invoices by status",
          ontology_id: "ont_acme_contracts",
          load: { kind: "current" },
          query: {
            start: { type: "Invoice" },
            return: { group_count: { at: 0, prop: "status" } },
          },
          visual: { kind: "bar" },
        },
      ],
      layout: { rows: [["t"]] },
    }),
  });

  await end("trial");
  const before = (await mock.stats()).requests.length;
  await page.goto(`/dashboards/${dashboard.id}`);
  await expect(
    page.getByRole("figure", { name: "Invoices by status" }),
  ).toBeVisible();
  await expect(page.locator(SIDE)).toHaveText(
    "Foundry has stopped. Add a card",
  );
  await page.goto(thread);
  await expect(page.getByRole("region", { name: "Answer" })).toBeVisible();
  await page.goto("/explore/ont_acme_contracts");
  await expect(
    page.getByRole("application", { name: /^Graph of contracts: [1-9]/ }),
  ).toBeVisible({ timeout: 30_000 });
  await page.goto("/explore/ont_acme_contracts/records?type=Customer");
  await expect(
    page.getByRole("grid", { name: "Customer records" }).getByRole("row"),
  ).not.toHaveCount(0);
  await page.goto(loadPath);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible();
  // Nothing it read was refused.
  expect(
    (await mock.stats()).requests
      .slice(before)
      .filter((r) => / 4\d\d$/.test(r)),
  ).toEqual([]);

  // Founder's composer, on its page and beside another, says why instead.
  await page.goto("/ask/ont_acme_contracts");
  await expect(composerNote(page)).toContainText(
    /Your free trial ended on \d{1,2} [A-Z][a-z]+\. You can still read everything\. We keep your data for at least 60 days\./,
  );
  await expect(page.getByRole("textbox", { name: "Message" })).toHaveCount(0);
  await page.goto(O);
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  await expect(
    page.getByRole("complementary", { name: "Founder" }).getByRole("note"),
  ).toContainText(STOPPED);
  await page.keyboard.press("ControlOrMeta+j");

  // So do the pages that only start work.
  for (const path of [
    "/ontology/new",
    "/ontology/sample",
    `${O}/generate`,
    "/data/new",
    "/data/new/postgres",
    "/agents/new",
  ]) {
    await page.goto(path);
    await expect(
      page.getByRole("main").getByRole("heading", { name: STOPPED }),
      path,
    ).toBeVisible();
  }

  // Anything else that starts work is refused, saying the same.
  const refused = page.getByRole("dialog", { name: STOPPED });
  await page.goto("/data/connections/conn_acme_stripe");
  await page.getByRole("button", { name: "Sync now" }).click();
  await expect(refused).toContainText("You can still read everything.");
  // Once: no toast repeats it.
  await expect(
    page.locator(".hf-toast").filter({ hasText: /free trial/ }),
  ).toHaveCount(0);
  await refused.getByRole("button", { name: "Not now" }).click();
  await expect(refused).toBeHidden();

  await page.goto(`${O}/versions/ver_seed_2`);
  await page.getByRole("button", { name: "Make current" }).click();
  await page
    .getByRole("dialog", { name: /^Make version 2 current/ })
    .getByRole("button", { name: /^Make current/ })
    .click();
  // Who stops reading is asked first, as ever.
  await page.getByRole("button", { name: "Make v2 current" }).click();
  await expect(refused).toBeVisible();
  await refused.getByRole("link", { name: "Add a card" }).click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await expect(refused).toBeHidden();
  await expect(
    page.getByRole("main").getByRole("heading", { name: STOPPED }),
  ).toBeVisible();
});

test("an action refused before the page knew says so, and the app follows", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data/connections/conn_acme_stripe");
  await expect(page.getByRole("button", { name: "Sync now" })).toBeEnabled();
  await expect(page.locator(SIDE)).toHaveCount(0);
  await end("paid");
  await page.getByRole("button", { name: "Sync now" }).click();
  await expect(page.getByRole("dialog", { name: STOPPED })).toContainText(
    /Your Foundry plan ended on /,
  );
  await expect(page.locator(SIDE)).toContainText("Foundry has stopped");
});

test("an agent that is on says it waits once the plan has ended, and never when it next runs", async ({
  page,
}) => {
  await signIn(page);
  const {
    automation: { id, revision },
  } = await postToWfe(page, `${WS}/automations`, {
    name: "Weekly note",
    clientToken: "weekly",
    specJson: JSON.stringify({
      v: 1,
      nodes: [
        {
          id: "start",
          kind: "trigger",
          config: {
            kind: "schedule",
            every: "week",
            weekday: "monday",
            at: "09:00",
            time_zone: "UTC",
          },
          position: { x: 0, y: 0 },
        },
        {
          id: "tell",
          kind: "notify",
          config: { message: "Monday" },
          position: { x: 0, y: 150 },
        },
      ],
      edges: [{ from: "start", to: "tell" }],
    }),
  });
  await postToWfe(page, `${WS}/automations/${id}:approve`, {
    expectedRevision: revision,
  });
  await page.goto(`/agents/${id}`);
  const side = page.locator(".au-side-body");
  await expect(side.locator(".au-summary-head")).toContainText("Live");
  await expect(side).toContainText("Next run");
  await end("trial");
  await page.reload();
  await expect(side.locator(".au-summary-head")).toContainText("Waiting");
  await expect(side).toContainText(
    "Foundry has stopped, so it won’t run until someone adds a card.",
  );
  await expect(side).not.toContainText("Next run");
});

test("a card carries on what waited", async ({ page }) => {
  await signIn(page);
  await page.goto("/data/connections/conn_acme_stripe");
  await page.getByRole("button", { name: "Sync now" }).click();
  await end("trial");
  await page.reload();
  const waiting = "Waiting: starts when a card is added";
  await expect(page.getByText(waiting).first()).toBeVisible();
  await page.locator(SIDE).click();
  await page.getByRole("button", { name: "Add a card" }).click();
  const dialog = page.getByRole("dialog", { name: "Add a card" });
  await expect(dialog).toContainText(
    "You’re charged today, and Foundry starts working again.",
  );
  await dialog.getByRole("button", { name: "Continue with Pro" }).click();
  await page.getByRole("button", { name: "Pay and subscribe" }).click();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
  await expect(page.locator(SIDE)).toHaveCount(0);
  await page.goto("/data/connections/conn_acme_stripe");
  await expect(page.getByText(waiting)).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Sync now" })).toBeEnabled({
    timeout: 15_000,
  });
});

test("a workspace refused a trial opens on why, not on the wizard", async ({
  page,
}) => {
  await mock.configure({
    foundryTrialDays: 14,
    foundryTrialRefused: true,
  });
  await signIn(page, "grace@example.com");
  await page.getByRole("button", { name: "Create workspace" }).click();
  const create = page.getByRole("dialog", { name: "Create a workspace" });
  await create.getByLabel("Workspace name").fill("Globex");
  await create.getByRole("button", { name: "Create workspace" }).click();
  const main = page.getByRole("main");
  await expect(
    main.getByRole("heading", {
      name: "The owner of this workspace has already had a free trial in another one",
    }),
  ).toBeVisible();
  await expect(main).toContainText("Add a card to use Foundry here.");
  await expect(page.locator(SIDE)).toHaveText(
    "No Foundry plan yet. Add a card",
  );
  await expect(page.getByRole("heading", { name: "Get started" })).toHaveCount(
    0,
  );

  // Paying opens the wizard.
  await main.getByRole("link", { name: "Add a card" }).click();
  await page.getByRole("button", { name: "Add a card" }).click();
  await page
    .getByRole("dialog", { name: "Add a card" })
    .getByRole("button", { name: "Continue with Pro" })
    .click();
  await page.getByRole("button", { name: "Pay and subscribe" }).click();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
  await page.goto("/ontology/new");
  await expect(
    page.getByRole("heading", { level: 1, name: "Get started" }),
  ).toBeVisible();
});

test("a workspace whose trial ended before its first ontology still opens what it connected", async ({
  page,
}) => {
  await mock.configure({ foundryTrialDays: 14 });
  await signInToNewWorkspace(page);
  const { workspaces } = await (
    await page.request.get("/papi/v1/workspaces")
  ).json();
  const ws: string = workspaces[0].id;
  const nav = page.getByRole("navigation", { name: "Main navigation" });
  await expect(nav.getByRole("link", { name: "Connectors" })).toHaveCount(0);
  await postToWfe(page, `/v1/workspaces/${ws}/foundry/connectors`, {
    name: "Billing",
    config: { stripe: { apiKey: "rk_test_billing" } },
  });
  await mock.configure({ foundryPlans: { [ws]: { ended: "trial" } } });
  await page.goto("/");
  await expect(
    page.getByRole("main").getByRole("heading", { name: STOPPED }),
  ).toBeVisible();
  await nav.getByRole("link", { name: "Connectors" }).click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(
    page.getByRole("complementary", { name: "Connectors" }),
  ).toBeVisible();
  await page
    .getByRole("main")
    .getByRole("row")
    .filter({ hasText: "Billing" })
    .getByRole("link")
    .first()
    .click();
  await expect(page).toHaveURL(/\/data\/connections\//);
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Delete connection" }).click();
  await page
    .getByRole("dialog", { name: "Delete “Billing”?" })
    .getByRole("button", { name: "Delete connection" })
    .click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(page.getByText("Connection deleted")).toBeVisible();
});

test("the review cards still read once the plan has ended, and settle nothing", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await uploadAndLoadContract(page, [
    file(
      "variant.md",
      "# Hedged deal\n\nUmbrella Holdings was copied. Globex Corporation and Initech may have signed.\n",
    ),
  ]);
  const nudge = page.getByRole("status", { name: "Cards to review" });
  const card = page.getByRole("article");
  await page.goto(O);
  await expect(page.getByRole("main")).toContainText("to decide");
  await page.goto(`${O}/review`);
  await expect(card.getByRole("list", { name: "Choices" })).toBeVisible();

  await end("trial");
  await page.reload();
  const title = card.getByRole("heading", { level: 2 });
  await expect(title).toBeVisible();
  await expect(composerNote(page)).toContainText("Add a card");
  await expect(card.getByRole("list", { name: "Choices" })).toHaveCount(0);
  const before = (await mock.stats()).requests.length,
    first = await title.textContent();
  // No key decides; the arrows still read on.
  for (const key of ["1", "x", "n", "Enter"]) await page.keyboard.press(key);
  await expect(title).toHaveText(first!);
  await page.keyboard.press("ArrowRight");
  await expect(title).not.toHaveText(first!);
  expect(
    (await mock.stats()).requests
      .slice(before)
      .filter((r) => r.includes("ettle")),
  ).toEqual([]);

  // Nothing asks for a review that can't be done.
  await page.goto(O);
  await expect(page.locator(SIDE)).toContainText("Foundry has stopped");
  await expect(page.getByRole("main")).not.toContainText("to decide");
  await page.goto("/dashboards");
  await expect(page.locator(SIDE)).toContainText("Foundry has stopped");
  await expect(nudge).toHaveCount(0);
});

test("an upload refused as the plan ended says why on its card, in words", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data/documents");
  await expect(
    page.getByRole("button", { name: /^Upload/ }).first(),
  ).toBeEnabled();
  await end("trial");
  await page
    .locator('input[type="file"]')
    .first()
    .setInputFiles(file("notes.md", "# Notes\n\nGlobex.\n"));
  const refused = page.getByRole("dialog", { name: STOPPED });
  await expect(refused).toBeVisible();
  await refused.getByRole("button", { name: "Not now" }).click();
  await expect(
    page
      .getByRole("listitem", { name: "notes.md" })
      .getByText(/ · Your free trial of Foundry ended on \d+ \w+\.$/),
  ).toBeVisible();
});

test("an unpaid or cancelled plan warns before Foundry stops, and says what stops", async ({
  page,
  browser,
}) => {
  await mock.configure({ foundryTrialDays: 14, foundryPastDue: true });
  await signIn(page);
  await expect(page.locator(SIDE)).toHaveText("Payment due. Update card");
  await page.locator(SIDE).click();
  const main = page.getByRole("main");
  await expect(main).toContainText(
    "The last invoice wasn’t paid. Update the payment method, or Foundry stops working on new data.",
  );
  const alan = await as(browser, "alan@example.com");
  await expect(alan.locator(SIDE)).toHaveText(
    "Payment due. Ask an owner or admin.",
  );
  await alan.goto("/settings/billing");
  await expect(alan.getByRole("main")).toContainText(
    "Ask an owner or admin of Acme to update the payment method, or Foundry stops working on new data.",
  );
  await alan.context().close();

  // Cancelling says so before it is done.
  await mock.configure({ foundryPastDue: false });
  await page.reload();
  await expect(page.locator(SIDE)).toHaveCount(0);
  await page.getByRole("button", { name: "Cancel Pro" }).click();
  const cancel = page.getByRole("dialog");
  await expect(cancel).toContainText(
    "After that Foundry stops working on new data. You can still read everything.",
  );
  await cancel.getByRole("button", { name: "Cancel Pro" }).click();
  await expect(main).toContainText("Ending");
  // Its period ends in weeks: nothing to say yet.
  await expect(page.locator(SIDE)).toHaveCount(0);
});

test("a member is told who can add a card, a restricted one the refusal's words", async ({
  page,
  browser,
}) => {
  await signIn(page);
  await loadContracts(page);
  // Eve, restricted, reads Customer contracts.
  await page.goto("/settings/access?tab=people");
  await page.getByRole("button", { name: "Sources for Eve Adler" }).click();
  const sources = page.getByRole("dialog", { name: "Sources for Eve Adler" });
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();

  const eve = await as(browser, "eve@example.com");
  await eve.goto("/ask/ont_acme_contracts");
  const composer = eve
    .getByRole("main")
    .getByRole("form", { name: "Message Founder" });
  await expect(composer).toBeVisible();
  await end("trial");

  const alan = await as(browser, "alan@example.com");
  await alan.goto("/ask/ont_acme_contracts");
  await expect(composerNote(alan)).toContainText(
    "Ask an owner or admin of Acme to add a card.",
  );
  await expect(alan.getByRole("link", { name: "Add a card" })).toHaveCount(0);
  await expect(alan.locator(SIDE)).toHaveText(
    "Foundry has stopped. Ask an owner or admin.",
  );
  await alan.context().close();

  // She can't read the plan, so she learns of it from what is refused.
  await composer.getByRole("textbox", { name: "Message" }).fill("Who owes us?");
  await composer.getByRole("button", { name: "Send", exact: true }).click();
  const refused = eve.getByRole("dialog", {
    name: "This workspace needs a Foundry plan",
  });
  await expect(refused).toContainText(
    "An owner or admin can add a card to start it again.",
  );
  await expect(refused.getByRole("link")).toHaveCount(0);
  await refused.getByRole("button", { name: "Close" }).last().click();
  await expect(eve.locator(SIDE)).toHaveCount(0);
  await eve.context().close();
});

test("where trials are off nothing about one shows", async ({ page }) => {
  await signInToNewWorkspace(page);
  await expect(page.locator(SIDE)).toHaveCount(0);
  await page.goto("/settings/billing");
  await expect(
    page.getByRole("heading", { name: /Foundry Free/ }),
  ).toBeVisible();
  await expect(page.getByRole("main")).not.toContainText(/trial/i);
});
