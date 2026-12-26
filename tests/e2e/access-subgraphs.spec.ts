import type { Browser, Locator, Page } from "@playwright/test";
import {
  CONTRACT,
  csrfToken,
  expect,
  file,
  mock,
  postToWfe,
  signIn,
  splitAndLoad,
  test,
  uploadInData,
} from "./support/mock";

// Granting by subgraph (the L6 contract) in Settings › Access, against the
// mock's "Contracts by area" (subgraphFixture: `core` holds Customer and
// Contract, `billing` holds Invoice and uses core). A subgraph grant gives
// the tables and sets the subgraph reads at the current load's version;
// the grantee reads only those, and is told the subgraphs it reads.

const AREAS = "ont_acme_areas",
  NAME = "Contracts by area",
  WS = "/v1/workspaces/ws_acme/foundry",
  GENERAL = { kind: "KIND_DOCUMENT_SET", documentSetId: "set_acme_general" };

/** Opens a principal's sources from its row on Settings › Access. */
async function openSources(page: Page, tab: string, name: string) {
  await page.goto(`/settings/access?tab=${tab}`);
  await page.getByRole("button", { name: `Sources for ${name}` }).click();
  return page.getByRole("dialog", { name: `Sources for ${name}` });
}

/** The section's group of one ontology's subgraphs. */
const areasOf = (dialog: Locator) =>
  dialog
    .getByRole("group", { name: "By subgraph" })
    .getByRole("region", { name: `Subgraphs of ${NAME}` });

const pick = (dialog: Locator, name: string) =>
  areasOf(dialog).getByRole("checkbox", { name: new RegExp(`^${name}\\b`) });

/** Saves Alan's sources, restricting him the first time. */
async function saveAlan(page: Page, dialog: Locator, restricting = true) {
  await dialog.getByRole("button", { name: "Save" }).click();
  if (restricting)
    await page
      .getByRole("dialog", { name: "Restrict Alan Turing?" })
      .getByRole("button", { name: "Save and restrict" })
      .click();
  await expect(
    page.getByText("Saved what Alan Turing can read."),
  ).toBeVisible();
}

/** Signs Alan in, in a browser of his own. */
async function asAlan(browser: Browser) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const as = await context.newPage();
  await signIn(as, "alan@example.com");
  return as;
}

/** Puts a principal's grants through the BFF, as Settings › Access does. */
async function putGrants(
  page: Page,
  principal: { kind: string; id: string },
  targets: object[],
  subgraphs: string[],
) {
  const res = await page.request.put(`/papi${WS}/access/grants`, {
    data: {
      principal,
      targets,
      subgraphGrants: {
        refs: subgraphs.map((subgraph) => ({ ontologyId: AREAS, subgraph })),
      },
    },
    headers: {
      origin: new URL(page.url()).origin,
      "x-helix-csrf": await csrfToken(page),
    },
  });
  expect(res.status(), await res.text()).toBe(200);
}

const EVE = { kind: "KIND_USER", id: "usr_eve" };

/** The types Records lists for the reader on the fixture's ontology. */
async function typesOf(as: Page) {
  await as.goto(`/explore/${AREAS}`);
  await expect(as).toHaveURL(new RegExp(`/explore/${AREAS}/records`));
  return as.getByRole("list", { name: "Types" });
}

test("a subgraph granted alone says what it misses, and is all its grantee reads", async ({
  page,
  browser,
}) => {
  await mock.configure({ subgraphFixture: true, memberQueryRead: false });
  await signIn(page);
  const sources = await openSources(page, "people", "Alan Turing");
  const billing = pick(sources, "billing");
  await expect(billing.locator("..")).toContainText(
    "The invoices customers are billed.",
  );
  await expect(billing.locator("..")).toContainText("Types: Invoice");
  await expect(billing.locator("..")).toContainText("Reads: invoices");
  await billing.check();
  const also = areasOf(sources).getByRole("checkbox", {
    name: "Also grant the subgraphs it uses",
  });
  await expect(also).not.toBeChecked();
  await expect(areasOf(sources)).toContainText("Billing uses core");
  await expect(areasOf(sources)).toContainText(
    "Without core, they see billing’s Invoice but not the Contract and Customer it links to, and no links between them.",
  );
  await expect(sources).toContainText(
    "Owners, admins and members who can query this database see every subgraph.",
  );
  const saved = page.waitForRequest(
    (r) => r.method() === "PUT" && r.url().endsWith("/foundry/access/grants"),
  );
  await saveAlan(page, sources);
  expect((await saved).postDataJSON().subgraphGrants).toEqual({
    refs: [{ ontologyId: AREAS, subgraph: "billing" }],
  });
  await sources.getByRole("button", { name: "Close" }).first().click();
  await expect(
    page.getByRole("listitem", { name: "Alan Turing" }),
  ).toContainText("By subgraph: billing");

  const as = await asAlan(browser);
  const types = await typesOf(as);
  await expect(types.getByRole("button", { name: /^Invoice/ })).toBeVisible();
  await expect(types.getByRole("button", { name: /^Customer/ })).toHaveCount(0);
  // (Contract may list, empty: its route reads documents, and the load holds
  // none, so every document there is is his.)
  await expect(
    as.getByRole("note").filter({ hasText: "You read:" }),
  ).toHaveText("You read: billing");
  await expect(as.getByText("invoice_under_contract")).toHaveCount(0);
  await as.context().close();
});

test("Also grant the subgraphs it uses grants core with billing", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true, memberQueryRead: false });
  await signIn(page);
  const sources = await openSources(page, "people", "Alan Turing");
  await pick(sources, "billing").check();
  await areasOf(sources)
    .getByRole("checkbox", { name: "Also grant the subgraphs it uses" })
    .check();
  // core goes with it: ticked and fixed, and nothing is said missing.
  await expect(pick(sources, "core")).toBeChecked();
  await expect(pick(sources, "core")).toBeDisabled();
  await expect(areasOf(sources)).not.toContainText("Billing uses core");
  const saved = page.waitForRequest(
    (r) => r.method() === "PUT" && r.url().endsWith("/foundry/access/grants"),
  );
  await saveAlan(page, sources);
  expect((await saved).postDataJSON().subgraphGrants.refs).toEqual([
    { ontologyId: AREAS, subgraph: "billing" },
    { ontologyId: AREAS, subgraph: "core" },
  ]);
});

test("with granting by subgraph off, a held grant still lists and can be removed", async ({
  page,
  browser,
}) => {
  await mock.configure({ subgraphFixture: true, memberQueryRead: false });
  await signIn(page);
  const sources = await openSources(page, "people", "Alan Turing");
  await pick(sources, "billing").check();
  await saveAlan(page, sources);
  await mock.configure({ subgraphSplit: false });

  const again = await openSources(page, "people", "Alan Turing");
  // Nothing to add: only what he holds, with Remove.
  await expect(pick(again, "billing")).toHaveCount(0);
  const held = areasOf(again)
    .getByRole("list", { name: `Subgraphs granted of ${NAME}` })
    .getByRole("listitem", { name: "billing" });
  await expect(held).toContainText("Applies");
  const as = await asAlan(browser);
  await expect(
    (await typesOf(as)).getByRole("button", { name: /^Invoice/ }),
  ).toBeVisible();

  await held.getByRole("button", { name: `Remove billing of ${NAME}` }).click();
  await expect(held).toContainText("Taken away when you save");
  const saved = page.waitForRequest(
    (r) => r.method() === "PUT" && r.url().endsWith("/foundry/access/grants"),
  );
  await saveAlan(page, again, false);
  expect((await saved).postDataJSON().subgraphGrants).toEqual({ refs: [] });
  await expect(
    areasOf(again).getByRole("list", { name: `Subgraphs granted of ${NAME}` }),
  ).toHaveCount(0);
  await as.context().close();
});

test("making an unsplit version current says who stops reading, then the grant doesn't apply", async ({
  page,
  browser,
}) => {
  await mock.configure({ subgraphFixture: true, memberQueryRead: false });
  await signIn(page);
  const sources = await openSources(page, "people", "Alan Turing");
  await pick(sources, "billing").check();
  await saveAlan(page, sources);

  await page.goto(`/ontology/${AREAS}/versions/ver_areas_1`);
  await page.getByRole("button", { name: "Make current" }).first().click();
  await page
    .getByRole("dialog", { name: "Make version 1 current?" })
    .getByRole("button", { name: "Make current" })
    .click();
  const confirm = page.getByRole("dialog", {
    name: "Make v1 current? Some people stop reading",
  });
  await expect(
    confirm.getByRole("list", { name: "Who stops reading" }),
  ).toContainText(
    `Alan Turing stops reading billing of ${NAME}: the version it changes to has no billing, or its subgraphs can’t be read`,
  );
  await confirm.getByRole("button", { name: "Make v1 current" }).click();
  await expect(page.locator(".hf-toast").last()).toContainText(
    "Version 1 is now current",
  );

  const again = await openSources(page, "people", "Alan Turing");
  await expect(
    areasOf(again)
      .getByRole("list", { name: `Subgraphs granted of ${NAME}` })
      .getByRole("listitem", { name: "billing" }),
  ).toContainText("Not applied: its current load has no billing");
  const as = await asAlan(browser);
  await expect(as.getByText("Nothing shared with you yet")).toBeVisible();
  await as.context().close();
});

test("a change that gives a subgraph more says who reads more", async ({
  page,
}) => {
  // Version 3 is current: Stripe's invoices table is read by core and
  // billing, so billing alone doesn't give it. Version 2 has billing alone
  // read it.
  await splitAndLoad();
  await signIn(page);
  await page.goto("/");
  await putGrants(page, EVE, [GENERAL], ["billing"]);
  const sources = await openSources(page, "people", "Eve Adler");
  await expect(areasOf(sources)).toContainText(
    "invoices is also read by core: they read it only with core too.",
  );
  await sources.getByRole("button", { name: "Close" }).first().click();

  await page.goto(`/ontology/${AREAS}/versions/ver_areas_2`);
  await page.getByRole("button", { name: "Make current" }).first().click();
  await page
    .getByRole("dialog", { name: "Make version 2 current?" })
    .getByRole("button", { name: "Make current" })
    .click();
  const confirm = page.getByRole("dialog", {
    name: "Make v2 current? Some people read more",
  });
  await expect(
    confirm.getByRole("list", { name: "Who reads more" }),
  ).toContainText(
    `Eve Adler will also read invoices through billing of ${NAME}`,
  );
  // Cancelling changes nothing.
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect(confirm).toHaveCount(0);
  const { ontology } = await (
    await page.request.get(`/papi${WS}/ontologies/${AREAS}`)
  ).json();
  expect(ontology.currentVersionId).toBe("ver_areas_3");
});

test("moving the load to the current version checks access first", async ({
  page,
}) => {
  await splitAndLoad();
  await mock.configure({ loadStepMs: 300 });
  await signIn(page);
  await page.goto("/");
  await putGrants(page, EVE, [GENERAL], ["billing"]);
  // Version 2 current, the load kept at version 3: a reload moves it.
  const made = await postToWfe(page, `${WS}/ontologies/${AREAS}:set-current`, {
    versionId: "ver_areas_2",
    expectedCurrentVersionId: "ver_areas_3",
  });
  expect(made.loadMove).toMatchObject({ kept: {} });
  await page.goto(`/ontology/${AREAS}#loads`);
  await page
    .getByRole("button", { name: "Reload billing", exact: true })
    .click();
  const dialog = page.getByRole("dialog", {
    name: "Move the current load to version 2?",
  });
  const sent = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith(":reload"),
  );
  await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Move the load to v2? Some people read more",
  });
  await expect(
    confirm.getByRole("list", { name: "Who reads more" }),
  ).toContainText(
    `Eve Adler will also read invoices through billing of ${NAME}`,
  );
  await confirm.getByRole("button", { name: "Move the load to v2" }).click();
  await sent;
  await expect(page.locator(".hf-toast").last()).toContainText(
    "Moving the load to version 2",
  );
});

test("a subgraph grantee asks only the subgraph it picks, and its thread keeps the pick", async ({
  page,
  browser,
}) => {
  await mock.configure({
    agentEnabled: false,
    askStepMs: 100,
    subgraphFixture: true,
  });
  await signIn(page);
  await page.goto("/");
  // The load holds no document, so General gives Eve no source of core:
  // her view stays split, told of billing alone, as the backend's is.
  await putGrants(page, EVE, [GENERAL], ["billing"]);

  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const eve = await context.newPage();
  await signIn(eve, "eve@example.com");
  await eve.goto(`/ask/${AREAS}?new=1`);
  const control = eve.getByRole("button", { name: /^Subgraphs: / });
  await expect(control).toHaveAccessibleName("Subgraphs: Auto");
  await control.click();
  const menu = eve.getByRole("menu", { name: "Subgraphs: Auto" });
  // Told only of the subgraph its grant gives.
  await expect(menu.getByRole("menuitemradio")).toHaveText([
    "Auto",
    "All subgraphs",
    "billing",
  ]);
  await menu.getByRole("menuitemradio", { name: "billing" }).click();
  await expect(control).toHaveAccessibleName("Subgraphs: Only billing");

  const question = "Which invoices are overdue?";
  const sent = eve.waitForRequest(
    (r) =>
      r.method() === "POST" &&
      /\/foundry\/ontologies\/[^/]+\/questions$/.test(r.url()),
  );
  const form = eve.getByRole("form", { name: /^Ask a (question|follow-up)$/ });
  await form.getByRole("textbox", { name: /^Question/ }).fill(question);
  await form.getByRole("button", { name: "Ask", exact: true }).click();
  expect((await sent).postDataJSON().scope).toEqual({
    pick: { subgraphs: ["billing"] },
  });
  await expect(
    eve
      .getByRole("article", { name: `Question: ${question}` })
      .getByRole("region", { name: "Answer" }),
  ).toBeVisible({ timeout: 20_000 });
  // Its follow-up keeps the pick, as the worker sends it again: only.
  await expect(control).toHaveAccessibleName("Subgraphs: Only billing");
  const { questions } = await (
    await eve.request.get(`/papi${WS}/ontologies/${AREAS}/questions`)
  ).json();
  const asked = (questions as { question: string; resultJson?: string }[]).find(
    (q) => q.question === question,
  );
  expect(JSON.parse(asked?.resultJson || "{}").scope?.mode).toBe("only");
  await context.close();
});

test("a subgraph grantee whose sources show another is named only its own, and asks the version whole", async ({
  page,
  browser,
}) => {
  await mock.configure({
    agentEnabled: false,
    askStepMs: 100,
    subgraphFixture: true,
  });
  await signIn(page);
  await page.goto("/");
  // Billing's grant tells Eve of billing alone; General, whose contract
  // (uploaded here: the fixture's load holds no document) the Contract route
  // reads, shows core's Contract too. A split file can't leave core out and
  // keep Contract, so the agent views the version whole for her.
  await mock.configure({ loadStepMs: 100 });
  await uploadInData(page, [file("contract.md", CONTRACT)]);
  await putGrants(page, EVE, [GENERAL], ["billing"]);

  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const eve = await context.newPage();
  await signIn(eve, "eve@example.com");
  const types = await typesOf(eve);
  await expect(types.getByRole("button", { name: /^Invoice/ })).toBeVisible();
  await expect(types.getByRole("button", { name: /^Contract/ })).toBeVisible();
  for (const name of ["billing", "core"])
    await expect(types.getByRole("heading", { name })).toHaveCount(0);
  await expect(
    eve.getByRole("note").filter({ hasText: "You read:" }),
  ).toHaveText("You read: billing");

  // No pick to offer: the version it reads names no subgraph.
  await eve.goto(`/ask/${AREAS}?new=1`);
  const form = eve.getByRole("form", { name: /^Ask a (question|follow-up)$/ });
  await expect(form).toBeVisible();
  await expect(eve.getByRole("button", { name: /^Subgraphs: / })).toHaveCount(
    0,
  );
  const question = "Which invoices are overdue?";
  const sent = eve.waitForRequest(
    (r) =>
      r.method() === "POST" &&
      /\/foundry\/ontologies\/[^/]+\/questions$/.test(r.url()),
  );
  await form.getByRole("textbox", { name: /^Question/ }).fill(question);
  await form.getByRole("button", { name: "Ask", exact: true }).click();
  expect((await sent).postDataJSON().scope).toBeUndefined();
  const article = eve.getByRole("article", { name: `Question: ${question}` });
  await expect(article.getByRole("region", { name: "Answer" })).toBeVisible({
    timeout: 20_000,
  });
  // Its answer has no Tags: they would name core.
  await expect(
    article.getByRole("list", { name: "Subgraphs read" }),
  ).toHaveCount(0);
  const { questions } = await (
    await eve.request.get(`/papi${WS}/ontologies/${AREAS}/questions`)
  ).json();
  const asked = (questions as { question: string; resultJson?: string }[]).find(
    (q) => q.question === question,
  );
  expect(JSON.parse(asked?.resultJson || "{}").scope).toBeUndefined();
  expect(asked?.resultJson).not.toMatch(/\bcore\b/);
  await context.close();
});
