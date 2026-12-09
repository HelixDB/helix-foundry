import {
  createdOntology,
  csrfToken,
  expect,
  file,
  finishOntology,
  mock,
  signIn,
  signInToNewWorkspace,
  startFirstOntology,
  test,
  uploadCard,
} from "./support/mock";

// A draft's page (src/web/areas/ontology/generations.tsx) follows what its
// agent says it is doing (progress.ts): its step, its stage in the feed,
// and its steps, spend, time and tables read against their caps. One that
// stopped early says why and what it hadn't checked, and offers owners and
// admins to continue it from its draft, once, or to generate again.

const O = "/ontology/ont_acme_contracts";

test("follows the agent's progress, then continues a draft that stopped early", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 4000, ontologyStopsEarly: true });
  await signIn(page);
  await page.goto(`${O}/generate`);
  await page.getByLabel("Goal").fill("Billing health");
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  await expect(page).toHaveURL(/\/generations\/gen_/);
  const first = page.url();

  // While it runs: the agent's phase and what it has used of its caps.
  const agent = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { level: 3, name: "The agent" }),
  });
  await expect(agent).toContainText("of 200", { timeout: 15_000 });
  await expect(agent).toContainText("of $10.00");
  await expect(agent).toContainText("of 40 min");
  await expect(
    page.getByRole("progressbar", { name: /^Progress of/ }),
  ).toHaveAttribute(
    "aria-valuetext",
    /Reading tables and documents|Checking keys and joins|Writing types, links and mappings|Trying the mappings on the data|Finishing the draft/,
  );

  // It stopped at its time cap after both its continues: why, and what it
  // hadn't checked yet.
  await expect(page.getByText("Stopped early", { exact: true })).toBeVisible({
    timeout: 20_000,
  });
  await expect(
    page.getByText(/It ran out of time, after continuing 2 times\./),
  ).toBeVisible();
  await expect(page.getByText(/It hadn’t checked .+ yet\./)).toBeVisible();
  await expect(agent).toContainText("2 of 2 times");
  await expect(page.getByRole("link", { name: "Regenerate" })).toHaveAttribute(
    "href",
    /\/generate\?/,
  );

  // Continue goes on from its draft: a new generation, under its title.
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await expect(page).toHaveURL(/\/generations\/gen_/);
  await expect(page).not.toHaveURL(first);
  await expect(
    page.getByRole("link", { name: "Continues an earlier draft" }),
  ).toHaveAttribute("href", new URL(first).pathname);
  // Queued, it has no caps yet (the store knows none): its counts show
  // alone, never "of 0", until a worker reports them.
  await expect(agent).toContainText("Steps");
  await expect(agent).not.toContainText(/of (0|\$0\.00)\b/);
  await expect(agent).toContainText("of 200", { timeout: 15_000 });
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible({
    timeout: 20_000,
  });
  await expect(page.getByText("Stopped early", { exact: true })).toHaveCount(0);

  // Once: the stopped draft offers to generate again, no more to continue.
  await page.getByRole("link", { name: "Continues an earlier draft" }).click();
  await expect(page.getByText("Stopped early", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "Regenerate" })).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Continue", exact: true }),
  ).toHaveCount(0);
});

// A first draft (loadWhenReady) that stopped early isn't loaded (only a
// finished draft is): continuing it asks for its load again, so the new
// ontology still ends up current and loaded.
test("continues a first draft that stopped early, then loads it", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 300, ontologyStopsEarly: true });
  await signInToNewWorkspace(page);
  // Drafted from a table file, the draft has a table it leaves unchecked.
  await startFirstOntology(page);
  const chooser = page.waitForEvent("filechooser");
  await page.getByRole("button", { name: "Upload documents" }).click();
  await (
    await chooser
  ).setFiles([file("accounts.csv", "id,name\n1,Acme\n2,Globex\n")]);
  await expect(uploadCard(page, "accounts.csv")).toContainText("Uploaded");
  await expect(page.getByRole("button", { name: "Continue" })).toBeEnabled({
    timeout: 10_000,
  });
  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  await finishOntology(page);
  await createdOntology(page);
  await expect(page.getByText("Stopped early", { exact: true })).toBeVisible({
    timeout: 20_000,
  });
  await expect(page.getByText(/It isn’t current yet\./)).toBeVisible();
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await expect(
    page.getByRole("link", { name: "Continues an earlier draft" }),
  ).toBeVisible();
  await expect(
    page.getByText(/now current( and loaded)?$/).first(),
  ).toBeVisible({ timeout: 30_000 });
});

test("refuses a continue of a draft that didn't stop early", async ({
  page,
}) => {
  await signIn(page);
  await page.goto(O);
  const res = await page.request.post(
    "/papi/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts:generate",
    {
      data: { continueGenerationId: "gen_seed_1" },
      headers: {
        origin: new URL(page.url()).origin,
        "x-helix-csrf": await csrfToken(page),
      },
    },
  );
  expect(res.status()).toBe(400);
  expect(await res.text()).toContain("only a draft that stopped early");
});
