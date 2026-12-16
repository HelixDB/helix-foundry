import {
  expect,
  makeContractsCurrent,
  mock,
  reviewOntology,
  signIn,
  startContractsLoad,
  startOntology,
  test,
} from "./support/mock";

// Helix's billing gate pauses every query of a workspace's databases (its
// tenants list query state DISABLED with the gate's reason). The wizard
// lists them, paused, and never offers a new database there: Helix refuses
// it for a lapsed plan, and pauses it too for any other gate. It offers
// billing instead, and for a lapsed plan a new Foundry workspace, which
// comes with a free Helix plan. A load of a paused database says so, with
// billing, while it waits to try again and once it gave up.

test("offers billing or a new Foundry workspace, never a new database, while a lapsed plan pauses the workspace's databases", async ({
  page,
}) => {
  await mock.configure({ helixGate: "WORKSPACE_GATE_REASON_NO_SUBSCRIPTION" });
  await signIn(page);
  await startOntology(page);
  await reviewOntology(page, "Pipeline");
  const callout = page
    .getByRole("alert")
    .filter({ hasText: "Helix has paused this workspace’s queries" });
  await expect(callout).toContainText(
    "This workspace has no active Helix plan",
  );
  // No new database while the gate holds, so the summary promises none.
  await expect(page.getByRole("main")).toContainText(
    "Foundry creates Pipeline on a database that takes queries",
  );
  await expect(
    callout.getByRole("link", { name: "Choose a plan" }),
  ).toHaveAttribute("href", /\/acme\/billing$/);
  // Every database is paused: none to use instead.
  await expect(
    callout.getByRole("button", { name: "Use an existing one" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Create and generate" }),
  ).toBeDisabled();
  // Advanced lists the databases, paused, and offers no new one.
  await expect(
    page.getByRole("radio", { name: "Create a new one" }),
  ).toHaveCount(0);
  await expect(page.getByLabel("Database name")).toHaveCount(0);
  await expect(
    page.getByRole("radio", { name: "sandbox in Staging" }),
  ).toBeDisabled();
  await expect(page.getByRole("list", { name: "Databases" })).toContainText(
    "Staging · queries paused: no active Helix plan",
  );
  expect(
    (await mock.stats()).requests.filter((r) =>
      r.startsWith("POST /v1/tenants"),
    ),
  ).toEqual([]);

  // A new Foundry workspace: the wizard starts afresh there.
  await callout
    .getByRole("button", { name: "Create a new Foundry workspace" })
    .click();
  const create = page.getByRole("dialog", { name: "Create a workspace" });
  await create.getByLabel("Workspace name").fill("Acme Foundry");
  await create.getByRole("button", { name: "Create workspace" }).click();
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Acme Foundry" }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { level: 1, name: "Get started" }),
  ).toBeVisible();
});

test("names a spent quota's way on, without a new workspace", async ({
  page,
}) => {
  await mock.configure({ helixGate: "WORKSPACE_GATE_REASON_QUOTA_EXHAUSTED" });
  await signIn(page);
  await startOntology(page);
  await reviewOntology(page, "Pipeline");
  const callout = page
    .getByRole("alert")
    .filter({ hasText: "Helix has paused this workspace’s queries" });
  await expect(callout).toContainText(
    "Turn on overage or upgrade the plan in the Helix dashboard.",
  );
  await expect(
    callout.getByRole("link", { name: "Open Helix billing" }),
  ).toHaveAttribute("href", /\/acme\/billing$/);
  await expect(
    callout.getByRole("button", { name: "Create a new Foundry workspace" }),
  ).toHaveCount(0);
  await expect(page.getByRole("list", { name: "Databases" })).toContainText(
    "queries paused: Helix query quota used",
  );
});

test("says a load's database is paused, with billing, while it waits and once it gave up", async ({
  page,
}) => {
  await signIn(page);
  await makeContractsCurrent(page);
  // Five attempts, three steps apart: about 15 s before it gives up.
  await mock.configure({
    loadStepMs: 1000,
    helixGate: "WORKSPACE_GATE_REASON_SUBSCRIPTION_UNPAID",
  });
  await startContractsLoad(page);
  await expect(page).toHaveURL(/\/loads\/load_/);
  const loadPage = page.url();
  const why =
    "Queries are paused: the workspace's plan payment is overdue; update the payment method to resume.";
  await expect(page.getByText("Queries are paused for billing")).toBeVisible({
    timeout: 10_000,
  });
  await expect(page.getByText(why)).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Open Helix billing" }),
  ).toHaveAttribute("href", /\/acme\/billing$/);
  await expect(page.getByText("An attempt failed")).toHaveCount(0);

  // The overview's live load and its Loads list say so too.
  await page.goto("/ontology/ont_acme_contracts");
  await expect(
    page
      .getByRole("status")
      .filter({ hasText: "Helix has paused this database’s queries" }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("grid", { name: "Loads" })
      .getByRole("row")
      .filter({
        has: page.locator(`a[href$="${new URL(loadPage).pathname}"]`),
      }),
  ).toContainText("queries paused");

  // Once it gave up: the same, never the worker's words.
  await page.goto(loadPage);
  await expect(page.getByText("Failed").first()).toBeVisible({
    timeout: 30_000,
  });
  await expect(page.getByText("Queries are paused for billing")).toBeVisible();
  await expect(page.getByText(why)).toBeVisible();
  await expect(page.getByText("The load failed")).toHaveCount(0);
  await expect(page.getByText(/gave up after/)).toHaveCount(0);
  // Once queries resume, it can be loaded again from here.
  await expect(page.getByRole("button", { name: "Load again" })).toBeVisible();
  await expect(
    page.getByRole("grid", { name: "Jobs" }).getByText("Queries paused"),
  ).toBeVisible();
});
