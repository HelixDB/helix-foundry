import {
  CONTRACT,
  createFirstOntology,
  expect,
  file,
  makeContractsCurrent,
  mock,
  signIn,
  signInToNewWorkspace,
  startContractsLoad,
  test,
  uploadInData,
} from "./support/mock";

// A job's bar (src/web/areas/ontology/job-progress.tsx): the step it is
// at, a bar and the time left or so far, on the job's own page and the
// overview's live callouts; and the job dock (job-dock.tsx), at the
// sidebar's foot of every other page, following what this browser started
// until it ends and is seen.

const O = "/ontology/ont_acme_contracts";
const dock = (page: import("@playwright/test").Page) =>
  page.getByRole("region", { name: "Jobs in progress" });

test("follows a load from any page with its step and bar, then says it ended", async ({
  page,
}) => {
  await signIn(page);
  await mock.configure({ loadStepMs: 2500, askStepMs: 150 });
  // The contract in General gives the Analyst the facts its first question
  // asks about, and the answer reads them in several steps.
  await uploadInData(page, [file("contract.md", CONTRACT)]);
  await makeContractsCurrent(page);
  await startContractsLoad(page);
  await expect(page).toHaveURL(/\/loads\/load_/);
  // Its own page draws the bar, and leaves the sidebar to the rest.
  await expect(
    page.getByRole("progressbar", { name: "Progress of v3" }),
  ).toBeVisible();
  await expect(dock(page)).toHaveCount(0);

  // Another page's sidebar follows it, a reload too.
  await page.goto("/data");
  const card = dock(page);
  await expect(card).toContainText("Customer contracts");
  await expect(
    card.getByRole("progressbar", {
      name: "Progress of Customer contracts’s load",
    }),
  ).toBeVisible();
  await expect(
    card.getByRole("link", { name: "View progress" }),
  ).toHaveAttribute("href", /\/ontology\/ont_acme_contracts\/loads\/load_/);

  // It ends there, pointing at a new chat on Ask, which asks the load's
  // questions in one click while the ontology has none; following it stops
  // following the load.
  await expect(card).toContainText("Data loaded", { timeout: 30_000 });
  await card.getByRole("link", { name: "Ask about it" }).click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?new=1$/);
  await expect(dock(page)).toHaveCount(0);
  const suggested =
    "Which customers are under contract, and which contracts are they signed with?";
  const kinds = page.getByRole("tablist", { name: "Suggestions" });
  await expect(
    page.getByRole("group", { name: "Suggested questions" }),
  ).toBeVisible();
  // Founder's suggestions offer no Questions tab beside them, so each
  // question shows once.
  await expect(
    kinds.getByRole("tab", { name: "Dashboards", exact: true }),
  ).toBeVisible();
  await expect(
    kinds.getByRole("tab", { name: "Questions", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("main").getByText(suggested, { exact: true }),
  ).toHaveCount(1);
  await page
    .getByRole("group", { name: "Suggested questions" })
    .getByRole("button", { name: suggested })
    .click();
  // An Analyst question, answered in place; the questions stay with it.
  await expect(
    page
      .getByRole("article", { name: `Question: ${suggested}` })
      .getByRole("region", { name: "Answer" }),
  ).toBeVisible({ timeout: 20_000 });
  await expect(
    page.getByRole("group", { name: "Suggested questions" }),
  ).toBeVisible();
  // Once the ontology has a question, a new chat offers none.
  await page.reload();
  await expect(
    page.getByRole("heading", { name: /What do you want to know about/ }),
  ).toBeVisible();
  await expect(
    page.getByRole("group", { name: "Suggested questions" }),
  ).toHaveCount(0);
  await expect(
    kinds.getByRole("tab", { name: "Questions", exact: true }),
  ).toBeVisible();
});

test("follows a draft and its bar, and stops following one that's dismissed", async ({
  page,
}) => {
  await signIn(page);
  await mock.configure({ ontologyStepMs: 4000 });
  await page.goto(`${O}/generate`);
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  await expect(page).toHaveURL(/\/generations\/gen_/);
  // Its page: a bar against how long this ontology's drafts take.
  const bar = page.getByRole("progressbar", { name: /^Progress of / });
  await expect(bar).toBeVisible();

  await page.goto("/data");
  const card = dock(page);
  await expect(card).toContainText(/Drafting|Waiting/);
  await expect(card.getByRole("progressbar")).toBeVisible();
  await expect(card).toContainText("Draft ready to review", {
    timeout: 30_000,
  });
  await expect(card.getByRole("link", { name: "Review it" })).toHaveAttribute(
    "href",
    /\/ontology\/ont_acme_contracts\/versions\//,
  );
  await card.getByRole("button", { name: /^Dismiss/ }).click();
  await expect(dock(page)).toHaveCount(0);
  await page.reload();
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  await expect(dock(page)).toHaveCount(0);
});

test("stops following a job that ended on its own page", async ({ page }) => {
  await signIn(page);
  await mock.configure({ ontologyStepMs: 300 });
  await page.goto(`${O}/generate`);
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  await expect(page).toHaveURL(/\/generations\/gen_/);
  await expect(page.getByText(/^Drafted version \d+$/)).toBeVisible({
    timeout: 15_000,
  });
  await page.goto("/data");
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  await expect(dock(page)).toHaveCount(0);
});

test("draws a live load's bar on the overview's callout", async ({ page }) => {
  await signIn(page);
  await mock.configure({ loadStepMs: 2500 });
  await makeContractsCurrent(page);
  await startContractsLoad(page);
  await expect(page).toHaveURL(/\/loads\/load_/);
  await page.goto(O);
  await expect(
    page.getByRole("progressbar", {
      name: "Progress of Customer contracts’s load",
    }),
  ).toBeVisible();
});

test("follows a first draft into the load it queues, from any page", async ({
  page,
}) => {
  await signInToNewWorkspace(page);
  await mock.configure({ ontologyStepMs: 3000, loadStepMs: 3000 });
  await createFirstOntology(page);
  await page.goto("/data");
  const card = dock(page);
  await expect(card).toContainText("Drafting");
  // Drafted, made current and loaded: the card follows the load.
  await expect(card).toContainText("Loading the database", {
    timeout: 30_000,
  });
  await expect(
    card.getByRole("link", { name: "View progress" }),
  ).toHaveAttribute("href", /\/loads\/load_/);
  await expect(card).toContainText("Data loaded", { timeout: 60_000 });
});

test("a first draft's page follows the load it queued, then offers asking, or says why it failed", async ({
  page,
}) => {
  await signInToNewWorkspace(page);
  await mock.configure({ ontologyStepMs: 300, loadStepMs: 300 });
  await createFirstOntology(page);
  await expect(page.getByText(/now current and loaded$/)).toBeVisible({
    timeout: 30_000,
  });
  await expect(page.getByText(/Foundry is loading it/)).toHaveCount(0);
  const start = page.getByRole("region", { name: "Ask about your data" });
  await expect(
    start.getByRole("link", { name: "Ask your own question" }),
  ).toHaveAttribute("href", /^\/ask\/ont_\w+$/);
  await expect(
    start.getByRole("link", { name: "Open the Explorer" }),
  ).toBeVisible();
});

test("a first draft's page says why the load it queued failed", async ({
  page,
}) => {
  await signInToNewWorkspace(page);
  await mock.configure({
    ontologyStepMs: 300,
    loadStepMs: 300,
    loadOutcome: "fail",
  });
  await createFirstOntology(page);
  // The page's own callout (the dock may say so too).
  const main = page.getByRole("main");
  await expect(main.getByText("The load failed")).toBeVisible({
    timeout: 30_000,
  });
  await expect(main.getByRole("link", { name: "See why" })).toHaveAttribute(
    "href",
    /\/loads\/load_/,
  );
  await expect(
    page.getByRole("region", { name: "Ask about your data" }),
  ).toHaveCount(0);
});
