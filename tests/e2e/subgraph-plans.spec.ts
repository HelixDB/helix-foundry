import type { Browser, Page } from "@playwright/test";
import {
  choose,
  expect,
  mock,
  openAdvanced,
  signIn,
  startOntology,
  test,
} from "./support/mock";

// Starting a subgraph plan (the L4 contract): the new-ontology wizard's
// review asks how to draft, One draft or Plan subgraphs first, with the
// advice on planning for the goal; planning has the agent propose a plan,
// whose generation's page goes on to the plan once it is stored. Generate
// offers the modes by the ontology's newest version: Plan subgraphs with
// none, disabled until an unsplit one is split, and Add or Redraft a
// subgraph over a split one, each making a plan. The plan's page edits a
// proposed plan in place, confirms it, and follows its run: a lane per
// subgraph, its holds and their actions, Pause and Cancel, and its end.

const AREAS = "/ontology/ont_acme_areas";
const ADVICE =
  "Your goal spans sales, support and staffing. Planning subgraphs first drafts each part on its own.";

const modes = (page: Page, name = "How to draft") =>
  page.getByRole("radiogroup", { name, exact: true });

/**
 * Walks Acme's wizard (every synced connection) to its review with
 * `goal`, on a new database.
 */
async function reviewWithGoal(page: Page, goal: string) {
  await startOntology(page);
  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByLabel("Goal").fill(goal);
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page).toHaveURL(/\/ontology\/new\?step=review$/);
}

/** The ontology a proposal's page belongs to, once it shows. */
async function proposalOf(page: Page): Promise<string> {
  await expect(page).toHaveURL(/\/ontology\/ont_\w+\/generations\/gen_/);
  return new URL(page.url()).pathname.replace(/\/generations\/.*$/, "");
}

test("the wizard plans subgraphs first, when asked, and opens the plan the agent proposed", async ({
  page,
}) => {
  await mock.configure({ planAdvice: "plan", ontologyStepMs: 400 });
  await signIn(page);
  await reviewWithGoal(page, "Sales, support and staffing.");
  const how = modes(page, "How to draft it");
  // Never chosen for the user, whatever the advice says.
  await expect(how.getByRole("radio", { name: "One draft" })).toBeChecked();
  await expect(page.getByText(ADVICE)).toBeVisible();
  await how.getByRole("radio", { name: "Plan subgraphs first" }).click();
  await expect(
    page.getByText("its agent proposes subgraphs to draft it in"),
  ).toBeVisible();
  // Kept across a refresh, with the rest of the wizard's choices.
  await page.reload();
  await expect(
    modes(page, "How to draft it").getByRole("radio", {
      name: "Plan subgraphs first",
    }),
  ).toBeChecked();
  await openAdvanced(page);
  await page.getByRole("button", { name: "Create and plan" }).click();

  const o = await proposalOf(page);
  await expect(
    page.getByRole("heading", { level: 1, name: "Proposing subgraphs" }),
  ).toBeVisible();
  // Once the plan is stored, its page replaces the proposal's.
  await expect(page).toHaveURL(new RegExp(`${o}/plans/plan_\\w+$`));
  const first = page.url();
  await page.goBack();
  await expect(page).not.toHaveURL(/\/generations\//);

  // Generate offers planning again, replacing the proposed plan.
  await page.goto(`${o}/generate?mode=plan`);
  await expect(
    modes(page).getByRole("radio", { name: "Plan subgraphs" }),
  ).toBeChecked();
  await expect(
    page.getByText(/^This replaces the proposed plan from /),
  ).toBeVisible();
  // No version drafted it, so its goal starts empty: no advice until one.
  await expect(page.getByText(ADVICE)).toHaveCount(0);
  await page.getByLabel("Goal").fill("Sales, support and staffing.");
  await expect(page.getByText(ADVICE)).toBeVisible();
  await page.getByRole("button", { name: "Propose subgraphs" }).click();
  await expect(page).toHaveURL(new RegExp(`${o}/plans/plan_\\w+$`));
  expect(page.url()).not.toBe(first);
});

test("a proposal that fails says why, and offers to try again or draft it whole", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 200, ontologyOutcome: "fail" });
  await signIn(page);
  await reviewWithGoal(page, "Sales and support.");
  // One draft suggested: no advice shows.
  await expect(
    modes(page, "How to draft it").getByRole("radio", { name: "One draft" }),
  ).toBeChecked();
  await expect(page.getByText(/^Your goal spans/)).toHaveCount(0);
  await modes(page, "How to draft it")
    .getByRole("radio", { name: "Plan subgraphs first" })
    .click();
  await openAdvanced(page);
  await page.getByRole("button", { name: "Create and plan" }).click();
  const o = await proposalOf(page);
  await expect(page.getByText("The proposal failed")).toBeVisible();
  await expect(page.getByRole("link", { name: "Try again" })).toHaveAttribute(
    "href",
    /\/generate\?mode=plan&/,
  );
  await page.getByRole("link", { name: "Draft as one instead" }).click();
  await expect(page).toHaveURL(new RegExp(`${o}/generate\\?`));
  expect(new URL(page.url()).searchParams.get("mode")).toBeNull();
  await expect(
    page.getByRole("heading", { level: 1, name: "Generate an ontology" }),
  ).toBeVisible();
});

test("Generate keeps Plan subgraphs off until the newest version is split", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/ontology/ont_acme_contracts/generate?mode=plan");
  const plan = modes(page).getByRole("radio", { name: "Plan subgraphs" });
  await expect(plan).toBeDisabled();
  await expect(plan).toHaveAttribute(
    "title",
    "Split this version into subgraphs first",
  );
  // A link asking for a mode it can't take shows One draft.
  await expect(
    modes(page).getByRole("radio", { name: "One draft" }),
  ).toBeChecked();
  await expect(
    page.getByRole("link", { name: "Split it with the agent" }),
  ).toHaveAttribute(
    "href",
    /\/ontology\/ont_acme_contracts\/versions\/ver_\w+\?tab=subgraphs&split=edit$/,
  );
});

test("Generate and the wizard offer no modes while the deployment doesn't plan", async ({
  page,
}) => {
  await mock.configure({ subgraphSplit: false, planAdvice: "plan" });
  await signIn(page);
  await page.goto("/ontology/ont_acme_contracts/generate?mode=plan");
  await expect(
    page.getByRole("heading", { level: 1, name: "Generate an ontology" }),
  ).toBeVisible();
  await expect(modes(page)).toHaveCount(0);
  await reviewWithGoal(page, "Sales, support and staffing.");
  await expect(
    page.getByRole("button", { name: "Create and generate" }),
  ).toBeVisible();
  await expect(modes(page, "How to draft it")).toHaveCount(0);
  await expect(page.getByText(ADVICE)).toHaveCount(0);
});

test("Add a subgraph checks the new subgraph, then makes its plan", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  await page.goto(`${AREAS}/generate`);
  await modes(page).getByRole("radio", { name: "Add a subgraph" }).click();
  await expect(page).toHaveURL(/\?mode=add$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Add a subgraph" }),
  ).toBeVisible();

  const create = page.getByRole("button", { name: "Plan this subgraph" });
  await page.getByLabel("Name").fill("refunds");
  await create.click();
  await expect(page.getByText("Say what refunds holds.")).toBeVisible();
  await expect(page).toHaveURL(/\?mode=add$/);
  // A name the version has is refused beside it.
  await page.getByLabel("Name").fill("core");
  await expect(page.locator(".on-error-text").first()).toHaveText(
    "core is already a subgraph of this version: redraft it instead.",
  );

  await page.getByLabel("Name").fill("refunds");
  await page.getByLabel("Description").fill("Refunds of invoices.");
  await page
    .getByRole("group", { name: "refunds uses" })
    .getByRole("checkbox", { name: "core" })
    .check();
  await page
    .getByRole("checkbox", { name: "invoices (Stripe) in refunds" })
    .check();
  await create.click();
  await expect(page).toHaveURL(new RegExp(`${AREAS}/plans/plan_\\w+$`));
});

test("Redraft a subgraph starts from it, says what others read of it, and makes its plan", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  await page.goto(`${AREAS}/generate?mode=redraft&subgraph=core`);
  await expect(
    page.getByRole("heading", { level: 1, name: "Redraft a subgraph" }),
  ).toBeVisible();
  await expect(
    page.getByText(
      "billing reads Contract and Customer of core. Changes to what other subgraphs read need One draft on the whole ontology.",
    ),
  ).toBeVisible();
  await expect(
    page.getByText(
      "Review decisions on types this redraft renames or removes are dropped when the new version is made current.",
    ),
  ).toBeVisible();
  // The goal and sources it was drafted from.
  await expect(page.getByLabel("What to change")).toHaveValue(
    "Contracts with our customers: who we signed with and what they are billed.",
  );
  await expect(
    page.getByRole("checkbox", { name: "customers (Stripe) in core" }),
  ).toBeChecked();
  await page
    .getByRole("checkbox", { name: "Then redraft the subgraphs that use it" })
    .check();
  await expect(
    page.getByText(
      /After core, the plan redrafts billing, so they can use what it adds\./,
    ),
  ).toBeVisible();
  // Choosing another subgraph starts from its sources.
  await choose(
    page.getByRole("combobox", { name: "Subgraph to redraft" }),
    "billing",
  );
  await expect(
    page.getByRole("checkbox", { name: "invoices (Stripe) in billing" }),
  ).toBeChecked();
  await expect(
    page.getByText("No other subgraph reads billing."),
  ).toBeVisible();
  await page.getByRole("button", { name: "Plan the redraft" }).click();
  await expect(page).toHaveURL(new RegExp(`${AREAS}/plans/plan_\\w+$`));

  // A new plan replaces the proposed one, and says so.
  await page.goto(`${AREAS}/generate?mode=add`);
  await expect(
    page.getByText(/^This replaces the proposed plan from /),
  ).toBeVisible();
});

/** Plans redrafting core of the split fixture, then billing, which uses it. */
async function planRedraft(page: Page): Promise<string> {
  await page.goto(`${AREAS}/generate?mode=redraft&subgraph=core`);
  await page
    .getByRole("checkbox", { name: "Then redraft the subgraphs that use it" })
    .check();
  await page.getByRole("button", { name: "Plan the redraft" }).click();
  await expect(page).toHaveURL(new RegExp(`${AREAS}/plans/plan_\\w+$`));
  await expect(
    page.getByRole("heading", { level: 1, name: "Review the subgraph plan" }),
  ).toBeVisible();
  return new URL(page.url()).pathname;
}

/** Plans adding refunds, over invoices, to the split fixture. */
async function planAdd(page: Page): Promise<string> {
  await page.goto(`${AREAS}/generate?mode=add`);
  await page.getByLabel("Name").fill("refunds");
  await page.getByLabel("Description").fill("Refunds of invoices.");
  await page
    .getByRole("checkbox", { name: "invoices (Stripe) in refunds" })
    .check();
  await page.getByRole("button", { name: "Plan this subgraph" }).click();
  await expect(page).toHaveURL(new RegExp(`${AREAS}/plans/plan_\\w+$`));
  await expect(
    page.getByRole("heading", { level: 1, name: "Review the subgraph plan" }),
  ).toBeVisible();
  return new URL(page.url()).pathname;
}

const lanes = (page: Page) =>
  page.getByRole("list", { name: "The plan’s subgraphs" });

test("a plan's page edits it in place, checked as it is typed, and saves it on leaving the field", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  const at = await planAdd(page);
  const refunds = page.getByRole("region", { name: "1. refunds" });
  await expect(refunds.getByText("New", { exact: true })).toBeVisible();
  await expect(page.getByText(/^About \$0\.25 and /)).toBeVisible();
  const confirm = page.getByRole("button", { name: "Confirm" });
  await expect(confirm).toBeEnabled();

  // A check the plan fails shows beside its field, and nothing is saved.
  const name = page.getByRole("textbox", { name: "Name" });
  await name.fill("core");
  await name.blur();
  await expect(
    page
      .getByRole("region", { name: "1. core" })
      .getByText(
        "core is already a subgraph of this version: redraft it instead.",
      ),
  ).toBeVisible();
  await expect(
    page.getByText("Not saved yet: fix what the checks say first."),
  ).toBeVisible();
  await expect(confirm).toBeDisabled();

  await name.fill("refunds");
  const description = refunds.getByLabel("Description");
  await description.fill("Refunds and the invoices they return.");
  await description.blur();
  await expect(page.getByText("Saving…")).toHaveCount(0);
  await expect(confirm).toBeEnabled();
  await page.reload();
  await expect(
    page.getByRole("region", { name: "1. refunds" }).getByLabel("Description"),
  ).toHaveValue("Refunds and the invoices they return.");

  // A ceiling that isn't an amount keeps it from starting.
  await page.getByLabel("Ceiling").fill("lots");
  await expect(
    page.getByText("Enter an amount in dollars, above $0."),
  ).toBeVisible();
  await expect(confirm).toBeDisabled();
  await page.getByLabel("Ceiling").fill("1.00");

  // Running, it pauses after its live step; cancelled, it is read only.
  await mock.configure({ ontologyStepMs: 60_000 });
  await confirm.click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Subgraph plan" }),
  ).toBeVisible();
  await expect(page.getByText("Drafting subgraphs")).toBeVisible();
  await expect(lanes(page).getByRole("listitem")).toHaveCount(1);
  await page.getByRole("button", { name: "Pause" }).click();
  await expect(page.getByText("Pausing", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Pause" })).toHaveCount(0);
  await page.getByRole("button", { name: "Cancel plan" }).click();
  const dialog = page.getByRole("dialog", { name: "Cancel this plan?" });
  await dialog.getByRole("button", { name: "Cancel plan" }).click();
  await expect(page.getByText("This plan was cancelled")).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Start a new plan" }),
  ).toHaveAttribute("href", new RegExp(`${AREAS}/generate\\?mode=add`));
  await expect(page.getByRole("button", { name: "Cancel plan" })).toHaveCount(
    0,
  );
  expect(new URL(page.url()).pathname).toBe(at);
});

test("a running plan holds for review after its first subgraph, then drafts the rest", async ({
  page,
  browser,
}) => {
  await mock.configure({ subgraphFixture: true, ontologyStepMs: 300 });
  await signIn(page);
  const at = await planRedraft(page);
  await expect(page.getByRole("region", { name: "1. core" })).toBeVisible();
  await expect(page.getByRole("region", { name: "2. billing" })).toBeVisible();
  // A redraft keeps the version's name.
  await expect(
    page.getByRole("region", { name: "1. core" }).getByLabel("Name"),
  ).toHaveAttribute("readonly", "");
  await expect(page.getByLabel("Stop for review after core")).toBeChecked();
  await page.getByRole("button", { name: "Confirm" }).click();

  await expect(page.getByText("Waiting for your review")).toBeVisible();
  const main = page.locator("#main");
  await expect(main.getByRole("link", { name: "Review it" })).toHaveAttribute(
    "href",
    /\/versions\/ver_\w+\?tab=subgraphs&subgraph=core$/,
  );
  await expect(lanes(page).getByRole("listitem").first()).toContainText(
    "Drafted",
  );

  // A member reads it, and is told who can continue it.
  await memberSees(browser, at);

  await main.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible();
  await expect(
    page.getByText("Review its last version, then make it current to load it."),
  ).toBeVisible();
  await expect(page.getByText(/^Versions made:/)).toBeVisible();
});

test("while a plan holds, the overview and the job dock point to it, and nothing else writes a version", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true, ontologyStepMs: 300 });
  await signIn(page);
  const at = await planRedraft(page);
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByText("Waiting for your review")).toBeVisible();
  // On its own page, the dock leaves it out.
  const dock = page.getByRole("status", { name: "A subgraph plan is waiting" });
  await expect(dock).toHaveCount(0);

  await page.goto(AREAS);
  const callout = page
    .locator("#main")
    .getByText("The subgraph plan is waiting", { exact: true });
  await expect(callout).toBeVisible();
  await expect(
    page.locator("#main").getByRole("link", { name: "Open the plan" }),
  ).toHaveAttribute("href", at);
  await expect(dock).toBeVisible();
  await expect(
    dock.getByRole("link", { name: "Open the plan" }),
  ).toHaveAttribute("href", at);
  await dock.getByRole("button", { name: /^Dismiss/ }).click();
  await expect(dock).toHaveCount(0);

  // Generate and the Edit tab say why they're off, with the plan's link.
  const note = page.getByRole("status").filter({
    hasText: "A subgraph plan is running: open it.",
  });
  await page.goto(`${AREAS}/generate`);
  await expect(note).toBeVisible();
  await expect(note.getByRole("link", { name: "open it" })).toHaveAttribute(
    "href",
    at,
  );
  await expect(page.getByRole("button", { name: "Generate" })).toBeDisabled();
  await page.goto(`${AREAS}/versions/ver_areas_2?tab=edit`);
  await expect(note).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Create version" }),
  ).toBeDisabled();
});

async function memberSees(browser: Browser, at: string) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const as = await context.newPage();
  await signIn(as, "alan@example.com");
  await as.goto(at);
  await expect(as.getByText("Waiting for your review")).toBeVisible();
  await expect(
    as.getByText(/An owner or admin can continue it\.$/),
  ).toBeVisible();
  await expect(
    as.locator("#main").getByRole("button", { name: "Continue" }),
  ).toHaveCount(0);
  await expect(as.getByRole("button", { name: "Cancel plan" })).toHaveCount(0);
  await context.close();
}

test("a plan holds at its ceiling and on a failed step, and goes on once told", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true, ontologyStepMs: 300 });
  await signIn(page);
  await planRedraft(page);
  await page.getByLabel("Stop for review after core").uncheck();
  await page.getByLabel("Ceiling").fill("0.10");
  await mock.configure({ ontologyOutcome: "fail" });
  await page.getByRole("button", { name: "Confirm" }).click();

  await expect(page.getByText("The plan stopped")).toBeVisible();
  await mock.configure({ ontologyOutcome: "succeed" });
  await page.getByRole("button", { name: "Try again" }).click();

  // Its first step spent more than the ceiling: it waits to be raised.
  await expect(
    page.getByText("Waiting for you", { exact: true }),
  ).toBeVisible();
  const raise = page.getByLabel("New ceiling");
  await raise.fill("0.05");
  await expect(
    page.getByText(/^Above the \$[\d.]+ spent so far\.$/),
  ).toBeVisible();
  const go = page.getByRole("button", { name: "Raise and continue" });
  await expect(go).toBeDisabled();
  await raise.fill("2");
  await go.click();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible();
});

test("a plan the ontology lacks says so", async ({ page }) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  await page.goto(`${AREAS}/plans/plan_none`);
  await expect(
    page.getByText("This plan doesn’t exist in this ontology"),
  ).toBeVisible();
});
