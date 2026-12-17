import type { Page } from "@playwright/test";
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
// subgraph over a split one, each making a plan. The plan's own page is
// the next part's: here only its address is checked.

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
