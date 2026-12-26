import type { Browser, Page } from "@playwright/test";
import {
  choose,
  expect,
  mock,
  csrfToken,
  openAdvanced,
  postToWfe,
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
  "The goal spans sales, support and staffing. Planning subgraphs first drafts each part on its own.";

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
  await expect(page.getByText(/^The goal spans/)).toHaveCount(0);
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

test("Generate adds a subgraph to the newest finished version when a newer draft stopped early", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  await mock.configure({ ontologyStepMs: 0, ontologyStopsEarly: true });
  const areas = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_areas";
  const { generation } = await postToWfe(page, `${areas}:generate`, {
    connectorIds: ["conn_acme_stripe"],
  });
  await expect
    .poll(async () => {
      const res = await page.request.get(
        `/papi${areas}/generations/${generation.id}`,
      );
      return (await res.json()).generation.status;
    })
    .toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");

  await page.goto(`${AREAS}/generate?mode=add`);
  await expect(page.getByRole("note")).toHaveText(
    "Version 3 stopped before it finished, so this builds on version 2, the newest finished one.",
  );
  await expect(
    page.getByText("Draft one new subgraph over version 2."),
  ).toBeVisible();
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

  // The ceiling follows the estimate until one is typed, then stays.
  const ceiling = page.getByLabel("Ceiling");
  await expect(ceiling).toHaveValue("0.38");
  await page
    .getByRole("checkbox", { name: "customers (Stripe) in refunds" })
    .check();
  await expect(page.getByText(/^About \$0\.50 and /)).toBeVisible();
  await expect(ceiling).toHaveValue("0.75");
  await ceiling.fill("2");
  await page
    .getByRole("checkbox", { name: "customers (Stripe) in refunds" })
    .uncheck();
  await expect(page.getByText(/^About \$0\.25 and /)).toBeVisible();
  await expect(ceiling).toHaveValue("2");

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
    main(page)
      .locator(".on-card")
      .getByText("Waiting for you", { exact: true }),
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

// ---------------------------------------------------------------- A run to its end, and each hold

const GOAL = "Sales, support and staffing.";
const main = (page: Page) => page.locator("#main");

/**
 * A new ontology planned from the wizard's review, as the advice suggests:
 * the agent's proposal (stripe, then shop_database), on its plan's page.
 */
async function wizardPlan(page: Page): Promise<string> {
  await reviewWithGoal(page, GOAL);
  await expect(page.getByText(ADVICE)).toBeVisible();
  await modes(page, "How to draft it")
    .getByRole("radio", { name: "Plan subgraphs first" })
    .click();
  await openAdvanced(page);
  await page.getByRole("button", { name: "Create and plan" }).click();
  await expect(page).toHaveURL(/\/ontology\/ont_\w+\/plans\/plan_\w+$/, {
    timeout: 20_000,
  });
  await expect(
    page.getByRole("heading", { level: 1, name: "Review the subgraph plan" }),
  ).toBeVisible();
  return new URL(page.url()).pathname;
}

/** A plan page's address as the WFE's route. */
const planRoute = (at: string) => {
  const [, , o, , planId] = at.split("/");
  return `/v1/workspaces/ws_acme/foundry/ontologies/${o}/plans/${planId}`;
};

test("from the wizard's advice to a current version: proposed, confirmed, reviewed after its first subgraph, drafted to its end and made current with the warning", async ({
  page,
}) => {
  await mock.configure({ planAdvice: "plan", ontologyStepMs: 300 });
  await signIn(page);
  const at = await wizardPlan(page);
  await expect(page.getByRole("region", { name: "1. stripe" })).toBeVisible();
  await expect(
    page.getByRole("region", { name: "2. shop_database" }),
  ).toBeVisible();
  // A proposed plan waits a week for its review, and says until when (with
  // the year only when it is another one).
  await expect(page.getByText(/^Expires \w{3} \d+(, \d{4})?$/)).toBeVisible();
  // The wizard asked for a load once it is drafted; this run leaves it to
  // be made current by hand.
  const load = page.getByLabel(
    "When done, make the last version current and load it",
  );
  await expect(load).toBeChecked();
  await load.uncheck();
  await expect(page.getByLabel("Stop for review after stripe")).toBeChecked();
  await page.getByRole("button", { name: "Confirm" }).click();

  await expect(page.getByText("Waiting for your review")).toBeVisible();
  await expect(
    main(page).getByText("stripe is drafted. Review it, then continue."),
  ).toBeVisible();
  await expect(lanes(page).getByRole("listitem")).toHaveText([
    /1\. stripe.*Drafted/,
    /2\. shop_database.*Planned/,
  ]);

  // Review it opens the step's version on stripe, which is verified there.
  await main(page).getByRole("link", { name: "Review it" }).click();
  await expect(page).toHaveURL(
    /\/versions\/ver_\w+\?tab=subgraphs&subgraph=stripe$/,
  );
  await page.getByRole("button", { name: "Mark verified: stripe" }).click();
  await expect(page.locator(".hf-toast")).toHaveText("stripe is verified.");
  await page.goto(at);

  await main(page).getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible();
  await expect(lanes(page).getByRole("listitem")).toHaveText([
    /1\. stripe.*Drafted/,
    /2\. shop_database.*Drafted/,
  ]);
  await expect(
    page.getByText("Review its last version, then make it current to load it."),
  ).toBeVisible();
  await expect(page.getByText(/^Versions made:/)).toContainText(
    "version 1 (stripe), version 2 (shop_database)",
  );

  // Making it current warns of the subgraph nobody verified, and goes on.
  await main(page).getByRole("button", { name: "Make current" }).click();
  const dialog = page.getByRole("dialog", { name: "Make version 2 current?" });
  const note = dialog.getByRole("note", { name: "Unverified subgraphs" });
  await expect(note).toContainText("shop_database isn’t verified");
  await expect(note.getByRole("listitem")).toHaveText([
    /shop_database\s*Drafted/,
  ]);
  await dialog.getByRole("button", { name: "Make current" }).click();
  await expect(page.locator(".hf-toast").last()).toContainText(
    "Version 2 is now current",
  );
  await expect(
    page.getByText("Its last version is the current version."),
  ).toBeVisible();
  await expect(
    main(page).getByRole("button", { name: "Make current" }),
  ).toHaveCount(0);
});

/**
 * The wizard's plan made two subgraphs over Stripe, core (customers) and
 * billing (invoices, which name their customer), as someone could tick it
 * on the plan's page; confirmed, held for review after core, then
 * continued with `planOutcome: "exports"`: billing's step reaches into
 * core's Customer, and the plan holds for what it wanted.
 */
async function exportsWanted(page: Page): Promise<string> {
  await mock.configure({ planAdvice: "plan", ontologyStepMs: 300 });
  await signIn(page);
  const at = await wizardPlan(page);
  const route = planRoute(at);
  const { plan } = await (await page.request.get(`/papi${route}`)).json();
  const stripe = (table: string) => ({
    table: { connectorId: "conn_acme_stripe", table },
  });
  const res = await page.request.fetch(`/papi${route}`, {
    method: "PATCH",
    data: {
      revision: plan.revision,
      plan: {
        goal: GOAL,
        entries: [
          {
            name: "core",
            description: "Customers.",
            sources: [stripe("customers")],
            mode: "draft",
          },
          {
            name: "billing",
            description: "Invoices.",
            uses: ["core"],
            sources: [stripe("invoices")],
            mode: "draft",
          },
        ],
      },
    },
    headers: {
      origin: new URL(page.url()).origin,
      "x-helix-csrf": await csrfToken(page),
    },
  });
  expect(res.status(), await res.text()).toBe(200);
  await page.reload();
  await expect(page.getByRole("region", { name: "2. billing" })).toBeVisible();
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByText("Waiting for your review")).toBeVisible();
  await mock.configure({ planOutcome: "exports" });
  await main(page).getByRole("button", { name: "Continue" }).click();
  await expect(
    main(page).getByText(/^billing wants Customer from core/),
  ).toBeVisible();
  await expect(
    main(page)
      .locator(".on-card")
      .getByText("Waiting for you", { exact: true }),
  ).toBeVisible();
  return at;
}

test("a step that wants what an earlier subgraph has holds; Add and redraft adds it, then redrafts the subgraph", async ({
  page,
}) => {
  const at = await exportsWanted(page);
  await mock.configure({ planStepMs: 1_500 });
  await main(page).getByRole("button", { name: "Add and redraft" }).click();
  await expect(page.getByText("Drafting subgraphs")).toBeVisible();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible({
    timeout: 30_000,
  });
  await expect(page.getByText(/^Versions made:/)).toContainText(
    "(exports for billing)",
  );
  const plan = (await (await page.request.get(`/papi${planRoute(at)}`)).json())
    .plan;
  expect(plan.steps.map((s: { mode: string }) => s.mode)).toEqual([
    "draft",
    "draft",
    "exports",
    "redraft",
  ]);
});

test("a step that wants what an earlier subgraph has goes on without it on Skip", async ({
  page,
}) => {
  const at = await exportsWanted(page);
  await main(page).getByRole("button", { name: "Skip" }).click();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible();
  await expect(page.getByText(/^Versions made:/)).not.toContainText(
    "exports for",
  );
  const plan = (await (await page.request.get(`/papi${planRoute(at)}`)).json())
    .plan;
  expect(plan.steps.map((s: { mode: string }) => s.mode)).toEqual([
    "draft",
    "draft",
  ]);
});

/**
 * The split fixture's redraft of core then billing, confirmed with no
 * review, each step taking 3 s; `knobs` are set once core's step runs, so
 * the plan's own sweep meets them when it queues billing's.
 */
async function runningCore(
  page: Page,
  knobs: Parameters<typeof mock.configure>[0],
): Promise<string> {
  await mock.configure({ subgraphFixture: true, planStepMs: 1_500 });
  await signIn(page);
  const at = await planRedraft(page);
  await page.getByLabel("Stop for review after core").uncheck();
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByText("Drafting subgraphs")).toBeVisible();
  await mock.configure(knobs);
  return at;
}

/** The split fixture's redraft held for review after core, then `knobs` set. */
async function reviewedCore(
  page: Page,
  knobs: Parameters<typeof mock.configure>[0],
): Promise<string> {
  await mock.configure({ subgraphFixture: true, ontologyStepMs: 300 });
  await signIn(page);
  const at = await planRedraft(page);
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByText("Waiting for your review")).toBeVisible();
  await mock.configure(knobs);
  return at;
}

test("a step stopped at its step limit holds, and Continue carries it on", async ({
  page,
}) => {
  await reviewedCore(page, { planOutcome: "capped" });
  await main(page).getByRole("button", { name: "Continue" }).click();
  await expect(
    main(page).getByText("billing stopped at its step limit."),
  ).toBeVisible();
  await expect(lanes(page).getByRole("listitem").last()).toContainText(
    "Stopped at its step limit",
  );
  await mock.configure({ planStepMs: 1_500 });
  await main(page).getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText("Drafting subgraphs")).toBeVisible();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible({
    timeout: 30_000,
  });
});

test("a step's questions wait on its generation's page, and the plan goes on once they are answered", async ({
  page,
}) => {
  const at = await reviewedCore(page, { planOutcome: "needs_input" });
  await main(page).getByRole("button", { name: "Continue" }).click();
  const billing = lanes(page).getByRole("listitem").last();
  await expect(billing).toContainText("Waiting for answers");
  await expect(billing).toContainText(
    /If no one answers by .+, Helix answers them itself/,
  );
  // Still running: nothing to continue, the step asks.
  await expect(page.getByText("Drafting subgraphs")).toBeVisible();
  await billing.getByRole("link", { name: "Answer its questions" }).click();
  await expect(page).toHaveURL(/\/generations\/gen_\w+$/);
  await expect(
    page.getByRole("heading", {
      level: 3,
      name: /The agent has 4 questions before it drafts/,
    }),
  ).toBeVisible();
  const generation = new URL(page.url()).pathname.split("/").at(-1);
  await postToWfe(
    page,
    `/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_areas/generations/${generation}:answer`,
    { round: 1, useDefaults: true },
  );
  await page.goto(at);
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible({
    timeout: 15_000,
  });
});

test("a step the plan can't build holds in the backend's words, and Try again builds it; a Continue it can't build is refused", async ({
  page,
}) => {
  const at = await runningCore(page, { planOutcome: "refused" });
  await expect(page.getByText("The plan stopped")).toBeVisible({
    timeout: 15_000,
  });
  await expect(
    main(page).getByText(/^No AI provider is set up\. An owner can choose one/),
  ).toBeVisible();
  await expect(
    main(page).getByRole("link", { name: "Settings › AI models" }),
  ).toBeVisible();
  await main(page).getByRole("button", { name: "Try again" }).click();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible({
    timeout: 15_000,
  });
  expect(new URL(page.url()).pathname).toBe(at);

  // A Continue whose step can't be built is refused, and the plan waits as
  // it was.
  const again = await planRedraft(page);
  await mock.configure({ ontologyStepMs: 300, planStepMs: 300 });
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByText("Waiting for your review")).toBeVisible();
  await mock.configure({ planOutcome: "refused" });
  await main(page).getByRole("button", { name: "Continue" }).click();
  const refused = main(page)
    .locator(".on-card")
    .filter({ hasText: "Couldn’t continue the plan" });
  await expect(refused).toContainText("No AI provider is set up.");
  await expect(page.getByText("Waiting for your review")).toBeVisible();
  expect(new URL(page.url()).pathname).toBe(again);
});

test("a head too large for one more step holds with nothing to do but cancel", async ({
  page,
}) => {
  await runningCore(page, { planOutcome: "too_large" });
  await expect(
    main(page).getByText(
      "This ontology is too large to draft one more subgraph in a step.",
    ),
  ).toBeVisible({ timeout: 15_000 });
  await expect(
    main(page).getByRole("button", { name: /^(Continue|Try again)$/ }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Cancel plan" }).click();
  await page
    .getByRole("dialog", { name: "Cancel this plan?" })
    .getByRole("button", { name: "Cancel plan" })
    .click();
  await expect(page.getByText("This plan was cancelled")).toBeVisible();
});

test("a driver who can no longer manage the plan holds it, and another admin's Continue takes it over", async ({
  page,
  browser,
}) => {
  const at = await runningCore(page, { planDriverGone: true });
  await expect(
    main(page).getByText(
      "The person running this plan can no longer manage it. Continue to take it over.",
    ),
  ).toBeVisible({ timeout: 15_000 });

  // Alan, an admin, takes it over.
  await mock.configure({ alanRole: "WORKSPACE_ROLE_ADMIN" });
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const alan = await context.newPage();
  await signIn(alan, "alan@example.com");
  await alan.goto(at);
  await main(alan).getByRole("button", { name: "Continue" }).click();
  await expect(alan.getByText("Every subgraph is drafted")).toBeVisible({
    timeout: 15_000,
  });
  const plan = (await (await alan.request.get(`/papi${planRoute(at)}`)).json())
    .plan;
  expect(plan.driverUserId).toBe("usr_alan");
  await context.close();
});

test("a plan paused while a step drafts says so, waits once it ends, and goes on on Continue", async ({
  page,
}) => {
  await runningCore(page, {});
  await page.getByRole("button", { name: "Pause" }).click();
  await expect(page.getByText("Pausing", { exact: true })).toBeVisible();
  await expect(
    main(page).getByText("Paused: core finishes first."),
  ).toBeVisible();
  await expect(main(page).getByText("Paused.", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  await expect(
    main(page)
      .locator(".on-card")
      .getByText("Waiting for you", { exact: true }),
  ).toBeVisible();
  await expect(lanes(page).getByRole("listitem")).toHaveText([
    /1\. core.*Drafted/,
    /2\. billing.*Planned/,
  ]);
  await main(page).getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible({
    timeout: 15_000,
  });
});

test("a plan left waiting expires, read only, and Generate writes again", async ({
  page,
}) => {
  await reviewedCore(page, { planExpire: true });
  await page.reload();
  await expect(page.getByText("This plan expired")).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Start a new plan" }),
  ).toHaveAttribute("href", new RegExp(`${AREAS}/generate\\?mode=`));
  await expect(
    main(page).getByRole("button", { name: "Continue" }),
  ).toHaveCount(0);
  await page.goto(`${AREAS}/generate`);
  await expect(
    page.getByText("A subgraph plan is running: open it."),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Generate", exact: true }),
  ).toBeEnabled();
});

test("a Generate opened before a plan ran is refused once it runs, saying why", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true, ontologyStepMs: 60_000 });
  await signIn(page);
  const at = await planAdd(page);
  // Proposed, the plan keeps nothing from writing.
  await page.goto(`${AREAS}/generate`);
  const generate = page.getByRole("button", { name: "Generate", exact: true });
  await expect(generate).toBeEnabled();
  // Someone confirms it meanwhile.
  const route = planRoute(at);
  const { plan } = await (await page.request.get(`/papi${route}`)).json();
  await postToWfe(page, `${route}:run`, {
    revision: plan.revision,
    confirm: {},
  });
  await generate.click();
  const note = page.getByRole("status").filter({
    hasText: "A subgraph plan is running: open it.",
  });
  await expect(note).toBeVisible();
  await expect(note.getByRole("link", { name: "open it" })).toHaveAttribute(
    "href",
    at,
  );
  await expect(generate).toBeDisabled();
});

/** Answers GETs of urls matching `path` with a 500 saying `message`. */
async function failReads(page: Page, path: RegExp, message: string) {
  await page.route(path, (route) =>
    route.request().method() === "GET"
      ? route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({ code: 13, message, details: [] }),
        })
      : route.fallback(),
  );
}

/** The danger callout titled `title`. */
const alertOf = (page: Page, title: string) =>
  page.getByRole("alert").filter({ hasText: title });

test("an ontology whose wizard chose Plan subgraphs first proposes its plan from its setup when the wizard's proposal didn't start", async ({
  page,
}) => {
  await mock.configure({ planAdvice: "plan", ontologyStepMs: 400 });
  await signIn(page);
  await reviewWithGoal(page, "Sales, support and staffing.");
  await modes(page, "How to draft it")
    .getByRole("radio", { name: "Plan subgraphs first" })
    .click();
  const propose = /\/plans:propose$/;
  await page.route(propose, (route) =>
    route.fulfill({
      status: 503,
      contentType: "application/json",
      body: JSON.stringify({
        code: 14,
        message: "planning is unavailable",
        details: [],
      }),
    }),
  );
  await openAdvanced(page);
  await page.getByRole("button", { name: "Create and plan" }).click();
  // The ontology is made; its proposal didn't start, which it says.
  await expect(page).toHaveURL(/\/ontology\/ont_\w+(\?.*)?$/);
  await expect(
    page.getByText(/planning is unavailable/i).first(),
  ).toBeVisible();
  await page.unroute(propose);

  // Its setup carries the wizard's choice on: it plans, never one draft.
  const plan = page.getByRole("button", {
    name: "Plan subgraphs",
    exact: true,
  });
  await expect(plan).toBeVisible();
  const proposed = page.waitForRequest(
    (r) => r.method() === "POST" && propose.test(new URL(r.url()).pathname),
  );
  await plan.click();
  await proposed;
});

test("a plan's sources that can't be read say so, with Retry, rather than loading for ever", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  const documents = /\/foundry\/documents(\?[^/]*)?$/;
  await failReads(page, documents, "documents are unavailable");
  await page.goto(`${AREAS}/generate?mode=add`);
  await page.getByLabel("Name").fill("refunds");
  const failed = alertOf(page, "Couldn’t read the workspace’s sources");
  await expect(failed).toContainText("Documents are unavailable.");
  await page.unroute(documents);
  await failed.getByRole("button", { name: "Retry" }).click();
  await expect(
    page.getByRole("checkbox", { name: "invoices (Stripe) in refunds" }),
  ).toBeVisible();
  await expect(failed).toHaveCount(0);
});

test("a proposed plan whose version can't be read says why Confirm waits, with Retry", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  const at = await planAdd(page);
  const version = /\/ontologies\/ont_acme_areas\/versions\/[^/?:]+$/;
  await failReads(page, version, "versions are unavailable");
  await page.goto(at);
  const failed = alertOf(page, "Couldn’t read the version this plan builds on");
  await expect(failed).toContainText("Versions are unavailable.");
  await expect(page.getByRole("button", { name: "Confirm" })).toBeDisabled();
  await page.unroute(version);
  await failed.getByRole("button", { name: "Retry" }).click();
  await expect(failed).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Confirm" })).toBeEnabled();
});

test("Generate's ?mode= link says when it can't read how the ontology drafts, and shows no One draft form meanwhile", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  const versions = /\/ontologies\/ont_acme_areas\/versions(\?[^/]*)?$/;
  await failReads(page, versions, "versions are unavailable");
  await page.goto(`${AREAS}/generate?mode=add`);
  await expect(
    page.getByText("Couldn’t read how this ontology drafts"),
  ).toBeVisible();
  await expect(page.getByText("Versions are unavailable.")).toBeVisible();
  await expect(page.getByLabel("Goal")).toHaveCount(0);
  await expect(page.getByRole("radio", { name: "One draft" })).toHaveCount(0);
  await page.unroute(versions);
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Add a subgraph" }),
  ).toBeVisible();
  await expect(page.getByLabel("Name")).toBeVisible();
});
