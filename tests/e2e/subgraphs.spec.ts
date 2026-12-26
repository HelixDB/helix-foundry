import type { Page } from "@playwright/test";
import {
  choose,
  expect,
  loadContracts,
  mock,
  postToWfe,
  signIn,
  signInToNewWorkspace,
  test,
} from "./support/mock";

// Subgraphs (the L2 contract): a version with none reads as it always did;
// an owner splits one on its Subgraphs tab, checks the cut with Foundry and
// creates the version; making it current moves the current load in place,
// and every view of it groups by subgraph; the mock's fixture, "Contracts by
// area", is a split with a moved load.

// The sample's draft in three subgraphs: the engine contract's worked split.
const ACME_SPLIT = {
  subgraphs: {
    core: {
      description:
        "Accounts, their contacts and tickets, and what was said and promised to them.",
      exports: ["Account"],
    },
    billing: {
      description: "Plans, subscriptions and invoices.",
      uses: ["core"],
    },
    usage: {
      description: "Each account's monthly product usage.",
      uses: ["core"],
    },
  },
  homes: {
    types: {
      Account: "core",
      Contact: "core",
      Ticket: "core",
      Conversation: "core",
      Commitment: "core",
      Plan: "billing",
      Subscription: "billing",
      Invoice: "billing",
      MonthlyUsage: "usage",
    },
  },
};

const O = "/ontology/ont_acme_contracts",
  B = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts",
  AREAS = "/ontology/ont_acme_areas";

const problems = (page: Page) =>
  page.getByRole("list", { name: "Problems" }).getByRole("listitem");
const check = (page: Page) =>
  page.getByRole("button", { name: "Check", exact: true });
const subgraphOf = (page: Page, type: string) =>
  page.getByRole("combobox", { name: `Subgraph of ${type}`, exact: true });

/** The Ontologies panel's Subgraphs group of the open ontology. */
const panelSubgraphs = (page: Page) =>
  page
    .getByRole("complementary", { name: "Ontologies" })
    .getByRole("list", { name: "Subgraphs" });

/** GET through the BFF, as the app reads. */
async function getFromWfe(page: Page, path: string) {
  const res = await page.request.get(`/papi${path}`);
  expect(res.status(), await res.text()).toBe(200);
  return res.json();
}

/**
 * Opens the split editor on Customer contracts' version 3 and cuts it as
 * the fixture does: `core` (Contract, Customer) and `billing` (Invoice),
 * with Fix all's uses and exports, and both described.
 */
async function cutContracts(page: Page) {
  await page.goto(`${O}/versions/ver_seed_3?tab=subgraphs`);
  await page.getByRole("button", { name: "Split into subgraphs" }).click();
  await page.getByRole("button", { name: "New subgraph" }).click();
  // The new subgraph's name has the focus.
  await expect(page.locator("#on-split-name-s2")).toBeFocused();
  await page.keyboard.type("billing");
  await choose(subgraphOf(page, "Invoice"), "billing");
  await page.getByRole("button", { name: "Fix all" }).click();
  await page
    .locator("#on-split-description-s1")
    .fill("Customers and the contracts signed with them.");
  await page
    .locator("#on-split-description-s2")
    .fill("The invoices customers are billed.");
}

/** Makes the version open on its page current, through its dialog. */
async function makeCurrent(page: Page, version: number) {
  await page.getByRole("button", { name: "Make current" }).first().click();
  await page
    .getByRole("dialog", { name: `Make version ${version} current?` })
    .getByRole("button", { name: "Make current" })
    .click();
}

test("a version without subgraphs reads as it always did", async ({ page }) => {
  await signIn(page);
  await page.goto(`${O}/versions/ver_seed_3`);
  await expect(page.getByRole("tab", { name: "Types" })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Subgraph" })).toHaveCount(0);
  await page.getByRole("tab", { name: "Links" }).click();
  await expect(
    page.getByRole("columnheader", { name: "Subgraph" }),
  ).toHaveCount(0);
  await expect(page.getByText("Bridge", { exact: true })).toHaveCount(0);
  // With the flag on, the one difference: a Subgraphs tab that offers it.
  await page.getByRole("tab", { name: /Subgraphs/ }).click();
  await expect(page.getByText("One ontology, no subgraphs")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Split into subgraphs" }),
  ).toBeVisible();
  await expect(panelSubgraphs(page)).toHaveCount(0);
  // An ontology nobody split says what it always said when a version is
  // made current: one toast, of these words alone.
  await page.goto("/ontology/ont_acme_sales/versions/ver_sales_1");
  await makeCurrent(page, 1);
  await expect(page.locator(".hf-toast")).toHaveCount(1);
  await expect(page.locator(".hf-toast")).toHaveText(
    "Version 1 is now current.",
  );
});

test("with the flag off nothing offers a split, and a split still reads grouped", async ({
  page,
}) => {
  await mock.configure({ subgraphSplit: false, subgraphFixture: true });
  await signIn(page);
  await page.goto(`${O}/versions/ver_seed_3`);
  await expect(page.getByRole("tab", { name: "Types" })).toBeVisible();
  await expect(page.getByRole("tab", { name: /Subgraphs/ })).toHaveCount(0);
  await page.goto(`${AREAS}/versions/ver_areas_2?tab=subgraphs`);
  await expect(
    page.getByRole("main").getByRole("gridcell", { name: "billing" }).first(),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Edit split" })).toHaveCount(0);
  await expect(panelSubgraphs(page).getByRole("link")).toHaveCount(2);
});

test("an owner splits a loaded version, makes it current, and every view groups by subgraph until it is undone", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await mock.configure({ ontologyStepMs: 100 });
  await signIn(page);
  await loadContracts(page);
  // What Records holds before the move.
  await page.goto("/explore/ont_acme_contracts/records");
  const types = page.getByRole("complementary", { name: "Types" });
  await expect(types.getByRole("button", { name: /Invoice/ })).toBeVisible();
  const before = await types.getByRole("listitem").allInnerTexts();
  const loaded = (await getFromWfe(page, B)).ontology.currentLoad.id;

  await page.goto(`${O}/versions/ver_seed_3?tab=subgraphs`);
  await page.getByRole("button", { name: "Split into subgraphs" }).click();
  // One subgraph, core, holding every type: its description is the one
  // problem.
  await expect(page.locator("#on-split-name-s1")).toHaveValue("core");
  await expect(problems(page)).toHaveCount(1);
  await expect(problems(page)).toContainText([/core has no description/]);
  await page.getByRole("button", { name: "New subgraph" }).click();
  await expect(page.locator("#on-split-name-s2")).toBeFocused();
  await page.keyboard.type("billing");
  await choose(subgraphOf(page, "Invoice"), "billing");
  // The crossings show beside the two descriptions.
  await expect(
    problems(page).filter({ hasText: /has no description/ }),
  ).toHaveCount(2);
  await expect(
    problems(page).filter({ hasText: /^Link billed_to joins Invoice/ }),
  ).toHaveCount(1);
  await page.getByRole("button", { name: "Fix all" }).click();
  await expect(
    page.getByRole("group", { name: "billing uses" }).getByLabel("core"),
  ).toBeChecked();
  await expect(page.getByLabel("Export Contract")).toBeChecked();
  await expect(page.getByLabel("Export Customer")).toBeChecked();
  await expect(problems(page)).toHaveCount(2);
  await page
    .locator("#on-split-description-s1")
    .fill("Customers and the contracts signed with them.");
  await page
    .locator("#on-split-description-s2")
    .fill("The invoices customers are billed.");
  await expect(problems(page)).toHaveCount(0);
  // Nothing placed by hand: Foundry places every rule.
  await check(page).click();
  await expect(
    page.getByText("Checked. Version 4 can be created."),
  ).toBeVisible();
  await page.getByRole("button", { name: "Create version 4" }).click();
  await expect(page.getByText("Version 4 created")).toBeVisible();
  await makeCurrent(page, 4);
  await expect(page.locator(".hf-toast")).toHaveText(
    "Version 4 is now current. Applied to the current load.",
  );
  // Moved in place: the same load, no job started.
  const ontology = (await getFromWfe(page, B)).ontology;
  expect(ontology.currentLoad.id).toBe(loaded);
  const v4 = ontology.currentVersionId as string;
  expect(ontology.currentLoad.versionId).toBe(v4);
  expect(
    ((await getFromWfe(page, `${B}/loads`)).loads as unknown[]).length,
  ).toBe(1);

  // Version 4's rules where Foundry placed them, and its filter.
  await page.goto(`${O}/versions/${v4}?tab=rules&subgraph=core`);
  await expect(page.getByText("co_signers").first()).toBeVisible();
  await expect(page.getByText("under_contract")).toHaveCount(0);
  await page.goto(`${O}/versions/${v4}?tab=rules&subgraph=billing`);
  await expect(page.getByText("under_contract").first()).toBeVisible();
  await expect(page.getByText("invoice_under_contract").first()).toBeVisible();
  await expect(page.getByText("co_signers")).toHaveCount(0);
  await page.goto(`${O}/versions/${v4}?tab=types&subgraph=billing`);
  await expect(page.getByRole("tab", { name: "Types 1" })).toBeVisible();
  await page.goto(`${O}/versions/${v4}?tab=links&subgraph=billing`);
  await expect(page.getByText("Bridge", { exact: true })).toBeVisible();

  // The panel, the overview, the Explorer and Records.
  await page.goto(O);
  await expect(panelSubgraphs(page).getByRole("link")).toHaveText([
    /billing/,
    /core/,
  ]);
  // The overview draws the two subgraphs as cards, joined by the bridge.
  await expect(page.getByText("2 subgraphs · 1 bridge")).toBeVisible();
  await page.goto("/explore/ont_acme_contracts");
  await expect(
    page.getByRole("heading", { name: "core", level: 4 }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "billing", level: 4 }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Bridges", level: 4 }),
  ).toBeVisible();
  await page.goto("/explore/ont_acme_contracts/records");
  await expect(types.getByRole("heading", { name: "billing" })).toBeVisible();
  await expect(types.getByRole("heading", { name: "core" })).toBeVisible();
  expect((await types.getByRole("listitem").allInnerTexts()).sort()).toEqual(
    before.sort(),
  );

  // A new load of version 3 is current: version 4 offers to apply itself.
  await postToWfe(page, `${B}/loads`, {
    versionId: "ver_seed_3",
    clientToken: "subgraphs-again",
  });
  await expect
    .poll(
      async () =>
        (await getFromWfe(page, B)).ontology.currentLoad?.versionId as string,
      { timeout: 20_000 },
    )
    .toBe("ver_seed_3");
  await page.goto(`${O}/versions/${v4}?tab=subgraphs`);
  await expect(
    page.getByText("The current load reads version 3"),
  ).toBeVisible();
  await page.getByRole("button", { name: "Apply to the current load" }).click();
  await expect(page.locator(".hf-toast")).toHaveText(
    "Applied to the current load.",
  );
  await expect(page.getByText("The current load reads version 3")).toHaveCount(
    0,
  );

  // A rule edit on a split version carries its subgraph.
  await page.goto(`${O}/versions/${v4}?tab=edit&subgraph=billing`);
  await choose(
    page.getByRole("combobox", { name: "Item to edit" }),
    "Add constraint",
  );
  await page.getByLabel("Item name").fill("large");
  await expect(page.getByLabel("Item TOML")).toHaveValue(
    /^\[constraints\.large\]\nsubgraph = "billing"\n/,
  );
  const large = (subgraph: string) =>
    `[constraints.large]\n${subgraph}description = "Large invoices need approval."\nseverity = "warn"\ndatalog = 'violation(i) :- Invoice(i), i.amount_due > 1000000.'\n`;
  await page.getByLabel("Item TOML").fill(large(""));
  await page.getByRole("button", { name: "Stage item" }).click();
  await expect(
    page
      .getByRole("alert")
      .filter({ hasText: /^Constraint `large` has no `subgraph`/ }),
  ).toBeVisible();
  await page.getByLabel("Item TOML").fill(large('subgraph = "billing"\n'));
  await page.getByRole("button", { name: "Stage item" }).click();
  await expect(
    page.getByRole("alert").filter({ hasText: /has no `subgraph`/ }),
  ).toHaveCount(0);
  // With an edit staged, the split waits for it.
  await page.getByRole("tab", { name: /Subgraphs/ }).click();
  await page.getByRole("button", { name: "Edit split" }).click();
  await expect(check(page)).toBeDisabled();
  await expect(
    page.getByText("Create or undo the pending edits on the Edit tab first."),
  ).toBeVisible();

  // An edit of the split, made current: the load stays, to be loaded.
  const edit = await postToWfe(page, `${B}/versions/${v4}:revise`, {
    edits: [
      {
        put: {
          itemId: "constraint.large",
          toml: large('subgraph = "billing"\n'),
        },
      },
    ],
  });
  await expect
    .poll(
      async () =>
        (await getFromWfe(page, `${B}/generations/${edit.generation.id}`))
          .generation.resultVersionId as string | undefined,
      { timeout: 20_000 },
    )
    .toBeTruthy();
  const v5 = (await getFromWfe(page, `${B}/generations/${edit.generation.id}`))
    .generation.resultVersionId as string;
  await page.goto(`${O}/versions/${v5}`);
  await makeCurrent(page, 5);
  await expect(page.locator(".hf-toast")).toContainText(
    "Version 5 is now current.",
  );
  await expect(page.locator(".hf-toast")).not.toContainText(
    "Applied to the current load.",
  );
  await page.goto(`${O}/versions/${v5}?tab=subgraphs`);
  await expect(
    page.getByText("Load version 5 to read it by subgraph."),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Apply to the current load" }),
  ).toHaveCount(0);

  // Going back: version 3 current, every screen whole again.
  await page.goto(`${O}/versions/ver_seed_3`);
  await makeCurrent(page, 3);
  await expect(page.locator(".hf-toast")).toHaveText(
    "Version 3 is now current. Applied to the current load.",
  );
  await page.goto(O);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  await expect(panelSubgraphs(page)).toHaveCount(0);
  await page.goto("/explore/ont_acme_contracts/records");
  await expect(types.getByRole("button", { name: /Invoice/ })).toBeVisible();
  await expect(types.getByRole("heading", { name: "billing" })).toHaveCount(0);
});

test("a name typed through another never merges two subgraphs", async ({
  page,
}) => {
  await signIn(page);
  await cutContracts(page);
  await expect(check(page)).toBeEnabled();
  // billing renamed a letter at a time: at `core` it is taken.
  const name = page.locator("#on-split-name-s2");
  await name.fill("");
  await name.pressSequentially("core", { delay: 20 });
  await expect(page.getByText("Another subgraph has this name.")).toBeVisible();
  await expect(check(page)).toBeDisabled();
  // Both rows and what they hold stay.
  const rows = page.getByRole("region", { name: "Subgraph core" });
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0).getByText("2 types")).toBeVisible();
  await expect(rows.nth(1).getByText("1 type")).toBeVisible();
  await expect(subgraphOf(page, "Invoice")).toHaveText("core");
  await name.pressSequentially("_ops", { delay: 20 });
  await expect(page.getByText("Another subgraph has this name.")).toHaveCount(
    0,
  );
  await expect(subgraphOf(page, "Invoice")).toHaveText("core_ops");
  await expect(check(page)).toBeEnabled();
});

test("a clean check lists none of the draft's lint", async ({ page }) => {
  await mock.configure({ ontologyStepMs: 100, reviseLint: true });
  await signIn(page);
  await cutContracts(page);
  await check(page).click();
  await expect(
    page.getByText("Checked. Version 4 can be created."),
  ).toBeVisible();
  await expect(page.getByRole("list", { name: "Problems" })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Create version 4" }),
  ).toBeEnabled();
});

test("the flag going off mid-session drops the split", async ({ page }) => {
  await mock.configure({ ontologyStepMs: 100 });
  await signIn(page);
  await cutContracts(page);
  await page.getByRole("tab", { name: "Edit" }).click();
  await expect(
    page.getByText("Finish or discard the split on the Subgraphs tab first."),
  ).toBeVisible();
  await page.getByRole("tab", { name: /Subgraphs/ }).click();
  await mock.configure({ subgraphSplit: false });
  await check(page).click();
  await expect(page.locator(".hf-toast")).toHaveText(
    "Splitting an ontology into subgraphs is off in this deployment.",
  );
  await expect(page.getByRole("tab", { name: /Subgraphs/ })).toHaveCount(0);
  await page.getByRole("tab", { name: "Edit" }).click();
  await expect(page.getByText("Finish or discard the split")).toHaveCount(0);
});

/** Checks the cut, then sends its Create and waits until it is accepted. */
async function createSplit(page: Page) {
  await check(page).click();
  await expect(
    page.getByText("Checked. Version 4 can be created."),
  ).toBeVisible();
  const sent = page.waitForResponse(
    (r) => r.url().endsWith(":revise") && r.request().method() === "POST",
  );
  await page.getByRole("button", { name: "Create version 4" }).click();
  expect((await sent).status()).toBe(200);
}

test("a split's Create ends its draft even when the page is reloaded before it ends", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 1500 });
  await signIn(page);
  await cutContracts(page);
  await createSplit(page);
  await page.reload();
  // The Create still runs, and the draft didn't come back with the page.
  await page.getByRole("tab", { name: "Edit" }).click();
  await expect(
    page.getByText("Finish or discard the split on the Subgraphs tab first."),
  ).toHaveCount(0);
  await expect
    .poll(
      async () =>
        ((await getFromWfe(page, `${B}/versions`)).versions as unknown[])
          .length,
      { timeout: 15_000 },
    )
    .toBe(4);
  await page.goto(`${O}/versions/ver_seed_3?tab=subgraphs&split=edit`);
  // The editor starts afresh: one subgraph, nothing to Create twice.
  await expect(page.locator("#on-split-name-s1")).toHaveValue("core");
  await expect(page.locator("#on-split-name-s2")).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: /^Create version/ }),
  ).toBeDisabled();
});

test("a split's Create ends its draft while another tab is open", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 1500 });
  await signIn(page);
  await cutContracts(page);
  await createSplit(page);
  await page.getByRole("tab", { name: "Edit" }).click();
  await expect(
    page.getByText("Finish or discard the split on the Subgraphs tab first."),
  ).toBeVisible();
  // Version 4 made, the Edit tab is free without a look at the editor.
  await expect(
    page.getByText("Finish or discard the split on the Subgraphs tab first."),
  ).toHaveCount(0, { timeout: 15_000 });
  await page.getByRole("tab", { name: /Subgraphs/ }).click();
  await expect(page.getByText("Version 4 created")).toBeVisible();
});

test("a cut that divides a mapping is refused, with a move that fixes it", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 100 });
  await signIn(page);
  await cutContracts(page);
  await page.getByRole("button", { name: "New subgraph" }).click();
  await expect(page.locator("#on-split-name-s3")).toBeFocused();
  await page.keyboard.type("agreements");
  await page.locator("#on-split-description-s3").fill("Contracts.");
  await choose(subgraphOf(page, "Contract"), "agreements");
  await page.getByRole("button", { name: "Let agreements use core" }).click();
  await expect(
    problems(page).filter({ hasText: /writes into two subgraphs/ }),
  ).not.toHaveCount(0);
  await expect(
    page.getByText(
      "Splitting cannot divide a mapping. Keep these types in one subgraph.",
    ),
  ).toBeVisible();
  await expect(page.getByRole("link", { name: /Generate/ })).toHaveCount(0);
  const move = problems(page).getByRole("button", { name: /^Move \w+ to / });
  await expect(move.first()).toBeVisible();
  await check(page).click();
  await expect(
    page.getByText(
      "Foundry refused this split. Fix the problems above and check again.",
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Create version 4" }),
  ).toBeDisabled();
  expect(
    ((await getFromWfe(page, `${B}/versions`)).versions as unknown[]).length,
  ).toBe(3);
  await move.first().click();
  await expect(
    page.getByText("Splitting cannot divide a mapping."),
  ).toHaveCount(0);
});

test("the sample's draft splits as the contract's worked example, and its load moves", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await mock.configure({
    ontologyStepMs: 300,
    loadStepMs: 200,
    checkoutCardOnFile: true,
  });
  await signInToNewWorkspace(page);
  // The mock sells databases with Pro (sample.spec.ts).
  await page.goto("/settings/billing");
  await page.getByRole("button", { name: "Upgrade", exact: true }).click();
  await page
    .getByRole("dialog", { name: "Upgrade Foundry" })
    .getByRole("button", { name: "Upgrade to Pro" })
    .click();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active", { timeout: 15_000 });
  await page.goto("/ontology/sample");
  const ws = (
    (await getFromWfe(page, "/v1/workspaces")).workspaces as {
      id: string;
    }[]
  )[0]!.id;
  // Until the tour's load is current.
  const sample = async () =>
    (
      (await getFromWfe(page, `/v1/workspaces/${ws}/foundry/ontologies`))
        .ontologies as {
        id: string;
        currentVersionId?: string;
        currentLoad?: { id: string };
      }[]
    )[0];
  await expect
    .poll(async () => (await sample())?.currentLoad?.id, { timeout: 90_000 })
    .toBeTruthy();
  const { id, currentVersionId: v1, currentLoad } = (await sample())!;
  const b = `/v1/workspaces/${ws}/foundry/ontologies/${id}`;
  const { generation } = await postToWfe(page, `${b}/versions/${v1}:revise`, {
    partition: ACME_SPLIT,
  });
  await expect
    .poll(
      async () =>
        (await getFromWfe(page, `${b}/generations/${generation.id}`)).generation
          .resultVersionId as string | undefined,
      { timeout: 20_000 },
    )
    .toBeTruthy();
  const v2 = (await getFromWfe(page, `${b}/generations/${generation.id}`))
    .generation.resultVersionId as string;
  const made = await postToWfe(page, `${b}:set-current`, {
    versionId: v2,
    expectedCurrentVersionId: v1,
  });
  expect(made.loadMove).toEqual({
    loadId: currentLoad!.id,
    fromVersionId: v1,
    moved: {},
  });
  await page.goto(`/ontology/${id}`);
  await expect(panelSubgraphs(page).getByRole("link")).toHaveText([
    /billing\s*3/,
    /core\s*5/,
    /usage\s*1/,
  ]);
  await page.goto(`/ontology/${id}/versions/${v2}?tab=links`);
  for (const bridge of ["subscription_of", "usage_of"])
    await expect(
      page
        .getByRole("row")
        .filter({ hasText: bridge })
        .getByText("Bridge", { exact: true }),
    ).toBeVisible();
  await expect(page.getByText("Bridge", { exact: true })).toHaveCount(2);
});

test("a member reads a split and can't change it", async ({ page }) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page, "alan@example.com");
  await page.goto(`${AREAS}/versions/ver_areas_2?tab=subgraphs`);
  await expect(
    page.getByRole("main").getByRole("gridcell", { name: "core" }).first(),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Edit split" })).toHaveCount(0);
  // Statuses read, with nothing that changes them.
  await expect(
    page.getByRole("main").getByRole("columnheader", { name: "Status" }),
  ).toBeVisible();
  await expect(
    page.getByRole("main").getByText("Drafted", { exact: true }),
  ).toHaveCount(2);
  await expect(
    page.getByRole("button", { name: /^(Mark verified|Redraft):/ }),
  ).toHaveCount(0);
  await page.goto(`${O}/versions/ver_seed_3?tab=subgraphs&split=edit`);
  await expect(
    page.getByText("An owner or admin can split this version into subgraphs."),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Split into subgraphs" }),
  ).toHaveCount(0);
});

const AREAS_B = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_areas";

test("an owner verifies a subgraph; one changed since reads so, and making it current warns of both", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true, ontologyStepMs: 100 });
  await signIn(page);
  await page.goto(`${AREAS}/versions/ver_areas_2?tab=subgraphs`);
  const main = page.getByRole("main");
  await expect(
    main.getByRole("columnheader", { name: "Status" }),
  ).toBeVisible();
  await expect(main.getByText("Drafted", { exact: true })).toHaveCount(2);
  await main.getByRole("button", { name: "Mark verified: core" }).click();
  await expect(page.locator(".hf-toast")).toHaveText("core is verified.");
  await expect(main.getByText("Verified", { exact: true })).toBeVisible();
  await expect(main.getByText(/^Ada Lovelace, /)).toBeVisible();
  await expect(
    main.getByRole("button", { name: "Mark verified: core" }),
  ).toHaveCount(0);
  await expect(
    main.getByRole("button", { name: "Mark verified: billing" }),
  ).toBeVisible();

  // Version 3: core described anew.
  const revised = await postToWfe(
    page,
    `${AREAS_B}/versions/ver_areas_2:revise`,
    {
      partition: {
        subgraphs: {
          core: {
            description: "Customers and every contract signed with them.",
            exports: ["Contract", "Customer"],
          },
          billing: {
            description: "The invoices customers are billed.",
            uses: ["core"],
          },
        },
        homes: {
          types: { Contract: "core", Customer: "core", Invoice: "billing" },
        },
      },
    },
  );
  // Read until it ends: reading a generation moves it on.
  const generation = `${AREAS_B}/generations/${revised.generation.id}`;
  await expect
    .poll(async () => (await getFromWfe(page, generation)).generation.status, {
      timeout: 15_000,
    })
    .toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
  const v3 = (await getFromWfe(page, generation)).generation
    .resultVersionId as string;
  await page.goto(`${AREAS}/versions/${v3}?tab=subgraphs`);
  await expect(main.getByText("Changed since verified")).toBeVisible();

  // Making it current names both, and still makes it current.
  await page.getByRole("button", { name: "Make current" }).first().click();
  const dialog = page.getByRole("dialog", { name: "Make version 3 current?" });
  const note = dialog.getByRole("note", { name: "Unverified subgraphs" });
  await expect(note).toContainText("2 subgraphs aren’t verified");
  await expect(note.getByRole("listitem")).toHaveText([
    /billing\s*Drafted/,
    /core\s*Changed since verified/,
  ]);
  await dialog.getByRole("button", { name: "Make current" }).click();
  await expect(page.locator(".hf-toast").last()).toContainText(
    "Version 3 is now current",
  );
  expect((await getFromWfe(page, AREAS_B)).ontology.currentVersionId).toBe(v3);
});

test("Redraft on the Subgraphs tab opens the plan form for that subgraph", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  await page.goto(`${AREAS}/versions/ver_areas_2?tab=subgraphs`);
  await page.getByRole("button", { name: "Redraft: billing" }).click();
  const dialog = page.getByRole("dialog", { name: "Redraft a subgraph" });
  await expect(dialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
});

test("the agent proposes a split, which the editor starts from, checks and creates", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 300 });
  await signIn(page);
  await page.goto(`${O}/versions/ver_seed_3?tab=subgraphs`);
  await page.getByRole("button", { name: "Split into subgraphs" }).click();
  await expect(page.locator("#on-split-name-s1")).toHaveValue("core");
  await page.getByRole("button", { name: "Propose with the agent" }).click();
  await expect(
    page.getByText("The agent is proposing subgraphs"),
  ).toBeVisible();
  await expect(
    page.getByText(/^Started from the agent’s proposal/),
  ).toBeVisible({ timeout: 15_000 });
  await expect(page.locator("#on-split-name-s1")).toHaveValue("stripe");
  await expect(page.locator("#on-split-description-s1")).toHaveValue(
    "Everything from Stripe.",
  );
  await expect(problems(page)).toHaveCount(0);
  await createSplit(page);
  await expect(page.getByText("Version 4 created")).toBeVisible({
    timeout: 15_000,
  });
});

test("a proposal the agent fails says why, keeps the editor's cut and offers another", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 100, ontologyOutcome: "fail" });
  await signIn(page);
  await page.goto(`${O}/versions/ver_seed_3?tab=subgraphs`);
  await page.getByRole("button", { name: "Split into subgraphs" }).click();
  await page.getByRole("button", { name: "Propose with the agent" }).click();
  await expect(page.getByText("The agent proposed no split")).toBeVisible({
    timeout: 15_000,
  });
  await expect(
    page.getByRole("button", { name: "Propose again" }),
  ).toBeEnabled();
  await expect(page.locator("#on-split-name-s1")).toHaveValue("core");
  await expect(
    page.getByText(/^Started from the agent’s proposal/),
  ).toHaveCount(0);
});
