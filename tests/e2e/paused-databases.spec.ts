import {
  expect,
  loadContracts,
  makeContractsCurrent,
  mock,
  reviewOntology,
  signIn,
  startContractsLoad,
  startOntology,
  test,
} from "./support/mock";

// Helix pauses every query of a workspace's databases (its tenants list
// query state DISABLED, with a gate's reason or none). Foundry sells no
// database plan, so whatever the reason it says one thing: the queries are
// paused, contact Helix. The wizard lists the databases, paused, and offers
// no new one there. The explorer, Records and a load say it too, and no page
// says why or links billing.

const PAUSED = "Queries on this database are paused",
  NO_DATABASE = "Foundry couldn’t make a new database for this workspace",
  // What the WFE's own words for a gate, and the pages before, named.
  BILLING =
    /Helix (plan|billing|credit)|no active plan|overage|top up|overdue/i;

const REASONS = [
  "NO_SUBSCRIPTION",
  "SUBSCRIPTION_UNPAID",
  "QUOTA_EXHAUSTED",
  "CREDIT_EXHAUSTED",
  "WORKSPACE_DELINQUENT",
  "WORKSPACE_OVER_LIMIT",
] as const;

for (const reason of REASONS)
  test(`says to contact Helix, never why, while ${reason} pauses the workspace's databases`, async ({
    page,
  }) => {
    await mock.configure({ helixGate: `WORKSPACE_GATE_REASON_${reason}` });
    await signIn(page);
    await startOntology(page);
    await reviewOntology(page, "Pipeline");
    const main = page.getByRole("main"),
      callout = page.getByRole("alert").filter({ hasText: NO_DATABASE });
    await expect(
      callout.getByRole("button", { name: "Contact Helix" }),
    ).toBeVisible();
    // No new database, so the summary promises none, and none is offered.
    await expect(main).toContainText(
      "Foundry creates Pipeline on a database that takes queries",
    );
    await expect(
      callout.getByRole("button", { name: "Use an existing one" }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("radio", { name: "Create a new one" }),
    ).toHaveCount(0);
    await expect(page.getByLabel("Database name")).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Create and generate" }),
    ).toBeDisabled();
    await expect(
      page.getByRole("radio", { name: "sandbox in Staging" }),
    ).toBeDisabled();
    await expect(page.getByRole("list", { name: "Databases" })).toContainText(
      "Staging · queries paused",
    );
    await expect(main).not.toContainText(BILLING);
    await expect(main.locator('a[href*="billing"]')).toHaveCount(0);
    expect(
      (await mock.stats()).requests.filter((r) =>
        r.startsWith("POST /v1/tenants"),
      ),
    ).toEqual([]);
  });

test("still offers a new database while Helix paused databases one by one", async ({
  page,
}) => {
  await mock.configure({ helixGate: "WORKSPACE_GATE_REASON_UNSPECIFIED" });
  await signIn(page);
  await startOntology(page);
  await reviewOntology(page, "Pipeline");
  await expect(
    page.getByRole("button", { name: "Create and generate" }),
  ).toBeEnabled();
  await expect(page.getByText(NO_DATABASE)).toHaveCount(0);
});

test("says the same in the Explorer and Records, whatever pauses the database, and reaches Helix from there", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await loadContracts(page);
  const main = page.getByRole("main");
  for (const reason of [...REASONS, "UNSPECIFIED"] as const) {
    await mock.configure({ helixGate: `WORKSPACE_GATE_REASON_${reason}` });
    for (const path of ["", "/records?type=Customer"]) {
      await page.goto(`/explore/ont_acme_contracts${path}`);
      await expect(main.getByText(PAUSED)).toBeVisible();
      await expect(
        main.getByRole("button", { name: "Contact Helix" }),
      ).toBeVisible();
      await expect(main.getByRole("button", { name: "Retry" })).toHaveCount(0);
      await expect(main).not.toContainText(BILLING);
      await expect(main.locator('a[href*="billing"]')).toHaveCount(0);
    }
  }

  await main.getByRole("button", { name: "Contact Helix" }).click();
  const dialog = page.getByRole("dialog", { name: "Send feedback" });
  await dialog.getByRole("textbox").fill("Our queries are paused");
  await dialog.getByRole("button", { name: "Send feedback" }).click();
  await expect(
    page.getByText("Thanks. Your feedback is with the Helix team."),
  ).toBeVisible();
  expect(await mock.feedback()).toMatchObject([
    {
      message: "Our queries are paused",
      page: "/explore/ont_acme_contracts/records",
    },
  ]);
});

test("says a load's database is paused while it waits and once it gave up", async ({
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
  const loadPage = page.url(),
    main = page.getByRole("main");
  await expect(page.getByText(PAUSED)).toBeVisible({ timeout: 10_000 });
  await expect(
    main.getByRole("button", { name: "Contact Helix" }),
  ).toBeVisible();
  await expect(main).not.toContainText(BILLING);
  await expect(page.getByText("An attempt failed")).toHaveCount(0);

  // The overview's live load and its Loads list say so too.
  await page.goto("/ontology/ont_acme_contracts");
  await expect(
    page.getByRole("status").filter({ hasText: PAUSED }),
  ).toContainText("Contact Helix to turn queries back on.");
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
  await expect(page.getByText(PAUSED)).toBeVisible();
  await expect(main).not.toContainText(BILLING);
  await expect(page.getByText("The load failed")).toHaveCount(0);
  await expect(page.getByText(/gave up after/)).toHaveCount(0);
  // Once queries resume, it can be loaded again from here.
  await expect(page.getByRole("button", { name: "Load again" })).toBeVisible();
  await expect(
    page.getByRole("grid", { name: "Jobs" }).getByText("Queries paused"),
  ).toBeVisible();
});
