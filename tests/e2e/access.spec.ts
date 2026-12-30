import type { Browser, Page } from "@playwright/test";
import {
  expect,
  mock,
  postToWfe,
  signIn,
  test,
  uploadAndLoadContract,
} from "./support/mock";

// Settings › Access and restricted mode: an owner makes an agent's key and
// gives it sources, then sees what it can read; restricts a member, who
// then sees only Founder (read only: it asks the Analyst about what's shared
// and changes nothing), the pinned dashboards, the ontologies their sources
// cover and their Records, entities and documents, read through typed
// reads, and calls nothing the WFE refuses and never the database; a member
// who can't query databases reads the same way, and only what their sources
// cover; someone whose sources hold part of an ontology reads that part,
// told so; taking every source away takes the ontology away, and Founder's
// composer with it; a change that would cut someone off asks first; and a
// Slack connection follows channel membership: Eve, given it, reads only
// the channels she is in (their documents, and in Records the rows of its
// tables keyed by them), and Source permissions says whom Slack matches.
// Eve is a member of Acme restricted to the General set; Alan, a member who
// queries databases, can't be restricted.

const O = "/ontology/ont_acme_contracts";
const O_API = `/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts`;
/** A customer's id in an entity page's address. */
const customer = (key: string) =>
  Buffer.from(`Customer\0k:${key}`).toString("base64url");

/** Opens a principal's sources from its row on Settings › Access. */
async function openSources(page: Page, tab: string, name: string) {
  await page.goto(`/settings/access?tab=${tab}`);
  await page.getByRole("button", { name: `Sources for ${name}` }).click();
  return page.getByRole("dialog", { name: `Sources for ${name}` });
}

/** Gives Eve Stripe beside her General: she reads Customer contracts. */
async function shareWithEve(page: Page) {
  const sources = await openSources(page, "people", "Eve Adler");
  await expect(
    sources.getByRole("checkbox", { name: /^General/ }),
  ).toBeChecked();
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  await expect(sources.getByRole("list", { name: "Can read" })).toContainText(
    "Customer contracts",
  );
  await sources.getByRole("button", { name: "Close" }).first().click();
}

/** The WFE's Foundry routes of Acme. */
const WS = "/v1/workspaces/ws_acme/foundry";

/**
 * Connects Acme's Slack, three days of its history, and waits for its first
 * sync, which reads who each channel is shared with: the connector.
 */
async function syncedSlack(page: Page): Promise<{ id: string }> {
  const { connector } = await postToWfe(page, `${WS}/connectors`, {
    name: "Acme Slack",
    config: {
      slack: { botToken: "xoxb-1234-5678-e2eAclTokenWXYZ", historyDays: 3 },
    },
  });
  await postToWfe(page, `${WS}/connectors/${connector.id}:sync`, {});
  await expect
    .poll(
      async () =>
        (
          await (
            await page.request.get(`/papi${WS}/connectors/${connector.id}`)
          ).json()
        ).connector.lastSync?.status,
      { timeout: 15_000 },
    )
    .toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
  return connector;
}

/** Founder's composer on its page. */
const composerOf = (page: Page) =>
  page.getByRole("main").getByRole("form", { name: "Message Founder" });
/** Founder's conversation on its page. */
const logOf = (page: Page) =>
  page.getByRole("main").getByRole("log", { name: "Conversation" });

/** Sends `text` to Founder from its page, as a grantee asks. */
async function tellFounder(page: Page, text: string) {
  const composer = composerOf(page);
  await composer.getByRole("textbox", { name: "Message" }).fill(text);
  await composer.getByRole("button", { name: "Send", exact: true }).click();
  await expect(logOf(page).getByText(text, { exact: true })).toBeVisible();
}

/** Eve, signed in in a browser of her own. */
async function asEve(browser: Browser) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const page = await context.newPage();
  await signIn(page, "eve@example.com");
  return page;
}

test("a limit to chosen ontologies takes the others away", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  const sources = await openSources(page, "people", "Eve Adler");
  // It starts on what she reads; a key's permission isn't hers to have.
  await expect(
    sources.getByRole("checkbox", { name: /^Sync status/ }),
  ).toHaveCount(0);
  await sources
    .getByRole("checkbox", { name: /^Only chosen ontologies/ })
    .check();
  const chosen = sources.getByRole("list", { name: "Chosen ontologies" });
  await expect(
    chosen.getByRole("checkbox", { name: "Customer contracts" }),
  ).toBeChecked();
  await chosen.getByRole("checkbox", { name: "Customer contracts" }).uncheck();
  await expect(sources).toContainText("No ontology chosen");
  await chosen.getByRole("checkbox", { name: "Sales graph" }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(sources).toContainText(
    "Nothing yet: none of the ontologies it’s limited to reads any of what is saved.",
  );
  await sources.getByRole("button", { name: "Close" }).first().click();
  await expect(page.getByRole("listitem", { name: "Eve Adler" })).toContainText(
    "Reads nothing yet · limited to 1 ontology",
  );

  const eve = await asEve(browser);
  await eve.goto(O);
  await expect(eve.getByText("Customer contracts")).toHaveCount(0);
  await eve.context().close();

  // A key's Sync status is kept, beside its own limit.
  const key = await openSources(page, "agents", "Support agent");
  await key.getByRole("checkbox", { name: /^Stripe/ }).check();
  await key.getByRole("checkbox", { name: /^Sync status/ }).check();
  await key.getByRole("checkbox", { name: /^Only chosen ontologies/ }).check();
  await key.getByRole("button", { name: "Save" }).click();
  await expect(
    page.getByText("Saved what Support agent can read."),
  ).toBeVisible();
  await page.reload();
  const again = await openSources(page, "agents", "Support agent");
  await expect(
    again.getByRole("checkbox", { name: /^Sync status/ }),
  ).toBeChecked();
  await expect(
    again.getByRole("checkbox", { name: /^Only chosen ontologies/ }),
  ).toBeChecked();
});

test("an agent's key reads the ontologies its sources cover", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await page.goto("/settings/access");
  await expect(page.getByRole("tab", { name: "Agent keys" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  // Acme's agent's key holds nothing yet.
  await expect(
    page.getByRole("listitem", { name: "Support agent" }),
  ).toContainText("Reads nothing yet");

  await page.getByRole("button", { name: "New key" }).click();
  const create = page.getByRole("dialog", { name: "New agent key" });
  await create.getByLabel("Name").fill("Billing bot");
  await create.getByRole("button", { name: "Create key" }).click();
  const made = page.getByRole("dialog", { name: "Key for Billing bot" });
  await expect(made.getByRole("textbox", { name: "Agent key" })).toHaveValue(
    /^hlxs_[0-9a-f]+$/,
  );
  await made.getByRole("button", { name: "Done" }).click();

  const sources = await openSources(page, "agents", "Billing bot");
  await expect(sources.getByRole("list", { name: "Can read" })).toHaveCount(0);
  await expect(
    sources.getByRole("list", { name: "Can’t read yet" }),
  ).toContainText("Customer contracts");
  // Stripe covers its tables: they show chosen and can't be changed alone.
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await expect(
    sources.getByRole("checkbox", { name: "invoices", exact: true }),
  ).toBeChecked();
  await expect(
    sources.getByRole("checkbox", { name: "invoices", exact: true }),
  ).toBeDisabled();
  await sources.getByRole("checkbox", { name: /^General/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(sources.getByRole("list", { name: "Can read" })).toContainText(
    "Customer contracts",
  );
  await sources.getByRole("button", { name: "Close" }).first().click();
  await expect(
    page.getByRole("listitem", { name: "Billing bot" }),
  ).toContainText("Reads Customer contracts");

  // Revoked, it goes with its sources.
  await page.getByRole("button", { name: "Revoke Billing bot" }).click();
  await page
    .getByRole("dialog", { name: "Revoke “Billing bot”?" })
    .getByRole("button", { name: "Revoke key" })
    .click();
  await expect(page.getByRole("listitem", { name: "Billing bot" })).toHaveCount(
    0,
  );
});

test("everything in the workspace gives what is loaded later, and a source chosen replaces it", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 200, memberQueryRead: false });
  await signIn(page);
  // Given before anything is loaded, it reads the load that comes after.
  const key = await openSources(page, "agents", "Support agent");
  const everything = key.getByRole("checkbox", {
    name: /^Everything in the workspace ·/,
  });
  await expect(everything).not.toBeChecked();
  // A key reads a source that follows its permissions only as far as it
  // shares with everyone, as an app does.
  await expect(key).toContainText(
    "gives only what the source shares with everyone; not People enrichment",
  );
  await expect(key).not.toContainText("the channels each person is in");
  await everything.check();
  // The sources one by one show off, to be chosen in its place.
  await expect(
    key.getByRole("checkbox", { name: /^Stripe/ }),
  ).not.toBeChecked();
  await expect(key.getByRole("checkbox", { name: /^Stripe/ })).toBeEnabled();
  const put = page.waitForRequest(
    (r) => r.method() === "PUT" && r.url().endsWith("/foundry/access/grants"),
  );
  await key.getByRole("button", { name: "Save" }).click();
  expect((await put).postDataJSON().targets).toEqual([
    { kind: "KIND_WORKSPACE" },
  ]);
  await expect(
    page.getByText("Saved what Support agent can read."),
  ).toBeVisible();
  await key.getByRole("button", { name: "Close" }).first().click();

  await uploadAndLoadContract(page);
  const again = await openSources(page, "agents", "Support agent");
  await expect(
    again.getByRole("checkbox", { name: /^Everything in the workspace ·/ }),
  ).toBeChecked();
  await expect(again.getByRole("list", { name: "Can read" })).toContainText(
    "Customer contracts",
  );
  // Choosing Stripe replaces it.
  await again.getByRole("checkbox", { name: /^Stripe/ }).check();
  await expect(
    again.getByRole("checkbox", { name: /^Everything in the workspace ·/ }),
  ).not.toBeChecked();
  await again.getByRole("button", { name: "Close" }).first().click();
  await expect(
    page.getByRole("listitem", { name: "Support agent" }),
  ).toContainText("Reads Customer contracts");

  // A member given it is told what restricting still takes.
  const alan = await openSources(page, "people", "Alan Turing");
  await alan
    .getByRole("checkbox", { name: /^Everything in the workspace ·/ })
    .check();
  await alan.getByRole("button", { name: "Save" }).click();
  const confirm = page.getByRole("dialog", { name: "Restrict Alan Turing?" });
  await expect(confirm).toContainText(
    "They keep every connection and document set, now and later, but lose People enrichment unless it’s chosen",
  );
  await confirm.getByRole("button", { name: "Save and restrict" }).click();
  await expect(
    page.getByText("Saved what Alan Turing can read."),
  ).toBeVisible();
  await expect(alan.getByRole("list", { name: "Can read" })).toContainText(
    "Customer contracts",
  );
});

test("a restricted member sees only what their sources cover", async ({
  page,
  browser,
}) => {
  await mock.configure({
    loadStepMs: 200,
    askStepMs: 100,
    agentStepMs: 100,
    agentDeltaMs: 10,
  });
  await signIn(page);
  await uploadAndLoadContract(page);
  // Eve is restricted; Alan queries databases, so he can't be.
  await page.goto("/settings/access?tab=people");
  const eve = page.getByRole("switch", { name: "Restrict Eve Adler" });
  await expect(eve).toBeChecked();
  await expect(
    page.getByRole("switch", { name: "Restrict Alan Turing" }),
  ).toBeDisabled();
  await expect(
    page.getByRole("listitem", { name: "Alan Turing" }),
  ).toContainText("queries its databases outside Foundry");
  await expect(
    page.getByRole("switch", { name: "Restrict Ada Lovelace" }),
  ).toHaveCount(0);
  // Holding sources is what restricts her, so it can't be lifted.
  await expect(eve).toBeDisabled();
  // Her General is part of what the load holds.
  await expect(page.getByRole("listitem", { name: "Eve Adler" })).toContainText(
    "Reads part of Customer contracts",
  );
  await shareWithEve(page);
  await page.goto("/settings/access?tab=people");
  await expect(page.getByRole("listitem", { name: "Eve Adler" })).toContainText(
    "Reads Customer contracts",
  );
  await page.close();

  const before = (await mock.stats()).requests.length;
  const as = await asEve(browser);
  // Founder opens on the one ontology shared with her.
  await expect(as).toHaveURL(/\/ask\/ont_acme_contracts/);
  const nav = as.getByRole("list", { name: "Workspace" });
  await expect(nav.getByRole("link")).toHaveText(["Ontologies", "Dashboards"]);
  await expect(as.getByRole("link", { name: "New chat" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  await expect(as.getByRole("link", { name: "Connectors" })).toHaveCount(0);
  await expect(
    as.getByRole("link", { name: "Settings", exact: true }),
  ).toHaveCount(0);
  await expect(
    as.getByRole("combobox", { name: "Load", exact: true }),
  ).toHaveCount(0);

  // She asks Founder, which asks the Analyst; the answer's sources open the
  // pages her sources read, named as those pages name them. A rule break
  // has no page there: its source opens its step.
  await tellFounder(as, "Who signed the services agreement?");
  const answer = logOf(as).getByRole("region", { name: "Answer" });
  await expect(answer).toBeVisible({ timeout: 20_000 });
  await expect(as.getByRole("group", { name: "Questions budget" })).toHaveCount(
    0,
  );
  // Three source cards, then "+N more" shows the rest.
  await answer.getByRole("button", { name: /^Show \d+ more sources$/ }).click();
  await expect(
    answer.getByRole("button", {
      name: "Source 7: A break of invoice_under_contract",
    }),
  ).toBeVisible();
  // An entity's page: its properties with what states them, its facts;
  // where documents name it isn't hers.
  const thread = as.url();
  await answer
    .getByRole("link", { name: "Source 1: Customer Globex Corporation" })
    .click();
  await expect(
    as.getByRole("heading", { level: 1, name: "Globex Corporation" }),
  ).toBeVisible();
  await expect(as.getByRole("main")).toContainText("emailap@globex.example");
  await as.getByRole("tab", { name: /^Facts/ }).click();
  await expect(
    as.getByRole("region", { name: /^billed_to from/ }),
  ).toBeVisible();
  await as.getByRole("tab", { name: "Mentions" }).click();
  await expect(
    as.getByText("Where documents name it is the load’s own record"),
  ).toBeVisible();
  // A quote opens its document, as uploaded.
  await as.goto(thread);
  await answer.getByRole("button", { name: /^Show \d+ more sources$/ }).click();
  await answer
    .getByRole("link", { name: "Source 4: Quote in contract.md" })
    .click();
  await expect(
    as.getByRole("heading", { level: 1, name: "contract.md" }),
  ).toBeVisible();
  await expect(as.getByLabel("Document text")).toContainText(
    "Globex Corporation",
  );

  // Records is her Explorer: the ontology's Explorer link opens it, with no
  // Graph view, and it pages, searches and opens a record.
  await as
    .getByRole("complementary", { name: "Ontologies" })
    .getByRole("link", { name: "Explorer" })
    .click();
  await expect(as).toHaveURL(/\/explore\/ont_acme_contracts\/records$/);
  await expect(as.getByRole("radio", { name: "Graph" })).toHaveCount(0);
  const types = as.getByRole("list", { name: "Types" });
  await expect(types.getByRole("button")).toHaveText([
    "Contract1",
    "Customer64",
    "Invoice65",
  ]);
  await types.getByRole("button", { name: /^Customer/ }).click();
  const customers = as.getByRole("grid", { name: "Customer records" });
  await expect(as.getByText("1–50 of 64")).toBeVisible();
  await as.getByRole("button", { name: "Next" }).click();
  await expect(as.getByText("51–64 of 64")).toBeVisible();
  await as
    .getByRole("searchbox", { name: "Search Customer records" })
    .fill("globex");
  await expect(customers.getByRole("row")).toHaveCount(2);
  await customers.getByRole("row").nth(1).click();
  const record = as.getByRole("dialog", { name: "Globex Corporation" });
  await expect(record).toContainText("Customer · cus_GLOBEX01");
  await expect(
    record.getByRole("button", { name: "Open in graph" }),
  ).toHaveCount(0);
  await record.getByRole("link", { name: "Open its page" }).click();
  await expect(
    as.getByRole("heading", { level: 1, name: "Globex Corporation" }),
  ).toBeVisible();

  // The Ontologies panel lists only what is shared; the overview is the
  // schema alone.
  await as.goto("/ontology");
  await expect(as).toHaveURL(new RegExp(`${O}$`));
  const panel = as.getByRole("complementary", { name: "Ontologies" });
  const listed = panel.getByRole("list", { name: "Ontologies" });
  await expect(listed).toContainText("Customer contracts");
  await expect(listed).not.toContainText("Sales graph");
  await expect(listed).not.toContainText("Renewals");
  await expect(panel.getByRole("link", { name: "Connections" })).toHaveCount(0);
  await expect(panel.getByRole("link", { name: "Explorer" })).toHaveAttribute(
    "href",
    `/explore/ont_acme_contracts/records`,
  );
  await expect(
    as.getByRole("heading", { level: 1, name: "Customer contracts" }),
  ).toBeVisible();
  await expect(as.getByText("Shared with you: the types")).toBeVisible();
  await expect(as.getByRole("button", { name: "Load data" })).toHaveCount(0);
  await expect(as.getByRole("link", { name: "Generate" })).toHaveCount(0);
  await expect(as.getByRole("button", { name: "Delete ontology" })).toHaveCount(
    0,
  );

  // Everything else opens Founder.
  for (const path of [
    "/data",
    "/settings",
    "/settings/access",
    `${O}/loads`,
    "/ontology/new",
  ]) {
    await as.goto(path);
    await expect(as, path).toHaveURL(/\/ask(\/|\?|$)|\/ontology\/ont_/);
  }
  // Her Settings is Personal alone (her theme and threads), opening on
  // Appearance.
  await as.getByRole("button", { name: "Account" }).click();
  await expect(as.getByRole("menu").getByRole("menuitem")).toHaveText([
    "All workspaces",
    "Create workspace",
    "Settings",
    "Slack",
    "Sign out",
  ]);
  await as.getByRole("menuitem", { name: "Settings" }).click();
  await expect(as).toHaveURL(/\/settings\/appearance$/);
  await expect(
    as.getByRole("navigation", { name: "Settings pages" }).getByRole("heading"),
  ).toHaveText(["Personal"]);

  // Nothing she did asked for what the WFE refuses her, or read the
  // database.
  const requests = (await mock.stats()).requests.slice(before);
  expect(requests.filter((r) => / 40[34]$/.test(r))).toEqual([]);
  expect(requests.filter((r) => r.includes("databases:query-read"))).toEqual(
    [],
  );
  expect(requests.some((r) => /\/loads\/load_\w+:read 200$/.test(r))).toBe(
    true,
  );
});

test("a grantee asks Founder about what's shared, and gets no cards", async ({
  page,
  browser,
}) => {
  await mock.configure({
    loadStepMs: 200,
    askStepMs: 100,
    agentStepMs: 100,
    agentDeltaMs: 10,
  });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  // Every dashboard of the workspace, as Ada reads them (Eve reads only the
  // pinned ones).
  const owner = page.context().request;
  const dashboards = async () => {
    const read = await owner.get(
      "/papi/v1/workspaces/ws_acme/foundry/dashboards",
    );
    const body = (await read.json()) as { dashboards?: unknown[] };
    return body.dashboards?.length ?? 0;
  };
  const had = await dashboards();
  await page.close();

  const before = (await mock.stats()).requests.length;
  const as = await asEve(browser);
  // Founder's page, on the one ontology shared with her: the load her
  // sources cover, so no Load picker, and its version's questions.
  await expect(as).toHaveURL(/\/ask\/ont_acme_contracts$/);
  await expect(
    as.getByRole("list", { name: "Workspace" }).getByRole("link"),
  ).toHaveText(["Ontologies", "Dashboards"]);
  await expect(
    as.getByRole("heading", {
      level: 1,
      name: "What do you want to know about Customer contracts?",
    }),
  ).toBeVisible();
  await expect(
    as.getByRole("combobox", { name: "Load", exact: true }),
  ).toHaveCount(0);
  await expect(
    as.getByRole("list", { name: "Suggested questions" }),
  ).toBeVisible();
  await expect(
    composerOf(as).getByRole("textbox", { name: "Message" }),
  ).toHaveAttribute("placeholder", "Ask about the data shared with you…");

  // Asked for a dashboard, Founder asks the Analyst, whose answer shows
  // inline with its figures, and makes none: no card, and nothing to add to
  // a dashboard.
  const asked = "Make a dashboard of how the invoices are doing";
  await tellFounder(as, asked);
  await expect(as).toHaveURL(/\/ask\/ont_acme_contracts\?chat=thr_\w+$/);
  const log = logOf(as);
  const answer = log
    .getByRole("article", { name: `Question: ${asked}` })
    .getByRole("region", { name: "Answer" });
  await expect(answer).toBeVisible({ timeout: 20_000 });
  await expect(
    answer.getByRole("figure", { name: "Invoices by status" }),
  ).toBeVisible({ timeout: 15_000 });
  await expect(
    log.getByText(
      "That's the answer, from what's shared with you of Customer contracts. Your access doesn't let me make dashboards, so I made none.",
    ),
  ).toBeVisible({ timeout: 20_000 });
  await expect(
    log.getByRole("button", { name: "Add to dashboard" }),
  ).toHaveCount(0);
  await expect(log.getByRole("region", { name: /^Action: / })).toHaveCount(0);
  expect(await dashboards()).toBe(had);

  // A change she asks for, Founder says it can't make.
  await tellFounder(as, "Load Customer contracts");
  await expect(
    log.getByText(
      "Your access lets me read and ask about the data shared with you, not change anything in this workspace, so I can't do that. Someone who manages it can.",
    ),
  ).toBeVisible({ timeout: 20_000 });
  await expect(log.getByRole("region", { name: /^Action: / })).toHaveCount(0);

  // Elsewhere, the dock holds the same thread, by its written title (the
  // mock's: the first message's first 6 words).
  await as.goto("/dashboards");
  await as
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  const dock = as.getByRole("complementary", { name: "Founder" });
  await expect(dock.getByRole("button", { name: /^Threads:/ })).toHaveText(
    "Make a dashboard of how the",
  );
  await expect(
    dock
      .getByRole("log", { name: "Conversation" })
      .getByText(/Someone who manages it can\./),
  ).toBeVisible();

  // Nothing she did was refused, ran or read a card, read the AI setting or
  // the runtime, or read the database.
  const requests = (await mock.stats()).requests.slice(before);
  expect(requests.filter((r) => / 40[34]$/.test(r))).toEqual([]);
  const refused =
    /\/agent\/actions\/|\/foundry\/ai\b|\/agent\/runtime|databases:query-read/;
  expect(requests.filter((r) => refused.test(r))).toEqual([]);
});

test("a member who can't query reads only what their sources cover", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200, askStepMs: 100 });
  await signIn(page);
  await uploadAndLoadContract(page);
  // Alan can't query databases: he reads through what he is given.
  await mock.configure({ memberQueryRead: false });
  const sources = await openSources(page, "people", "Alan Turing");
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("checkbox", { name: /^General/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await page
    .getByRole("dialog", { name: "Restrict Alan Turing?" })
    .getByRole("button", { name: "Save and restrict" })
    .click();
  await expect(sources.getByRole("list", { name: "Can read" })).toContainText(
    "Customer contracts",
  );
  await page.close();

  const before = (await mock.stats()).requests.length;
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const as = await context.newPage();
  await signIn(as, "alan@example.com");
  // Given sources, he is restricted: no Connectors. Founder opens the one
  // ontology he reads, and offers no other.
  await expect(
    as.getByRole("list", { name: "Workspace" }).getByRole("link"),
  ).toHaveText(["Ontologies", "Dashboards"]);
  await as.goto("/ask");
  await expect(as).toHaveURL(/\/ask\/ont_acme_contracts/);
  await as.getByRole("combobox", { name: "Ontology" }).click();
  await expect(as.getByRole("listbox").getByRole("option")).toHaveText([
    "Customer contracts",
  ]);
  await as.keyboard.press("Escape");
  await expect(
    as.getByRole("combobox", { name: "Load", exact: true }),
  ).toHaveCount(0);
  // One he doesn't read isn't there for him.
  await as.goto("/ask/ont_acme_sales");
  await expect(
    as.getByRole("heading", { name: "This ontology doesn’t exist" }),
  ).toBeVisible();
  // The one he reads: Records through typed reads.
  await as.goto("/explore/ont_acme_contracts");
  await expect(as).toHaveURL(/\/explore\/ont_acme_contracts\/records$/);
  await as
    .getByRole("list", { name: "Types" })
    .getByRole("button", { name: /^Invoice/ })
    .click();
  await expect(as.getByText("1–50 of 65")).toBeVisible();

  // Nothing refused but the ontology he was sent to that isn't there for him.
  const requests = (await mock.stats()).requests.slice(before);
  expect(
    requests.filter(
      (r) => / 40[34]$/.test(r) && !r.includes("/ont_acme_sales"),
    ),
  ).toEqual([]);
  expect(requests.filter((r) => r.includes("databases:query-read"))).toEqual(
    [],
  );
});

test("a member who can't query names only what their sources fill", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200, invoiceOnlyCustomers: 90 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await mock.configure({ memberQueryRead: false });
  const sources = await openSources(page, "people", "Alan Turing");
  await sources
    .getByRole("checkbox", { name: "customers", exact: true })
    .check();
  await sources.getByRole("button", { name: "Save" }).click();
  await page
    .getByRole("dialog", { name: "Restrict Alan Turing?" })
    .getByRole("button", { name: "Save and restrict" })
    .click();
  await expect(sources.getByRole("list", { name: "Can read" })).toContainText(
    "Part of it",
  );
  await page.close();

  const before = (await mock.stats()).requests.length;
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const as = await context.newPage();
  await signIn(as, "alan@example.com");
  await as.goto("/explore/ont_acme_contracts/records");
  // His version is whole; what he reads of it is the load's view.
  await expect(
    as.getByText("You can read part of this ontology"),
  ).toBeVisible();
  await expect(
    as.getByRole("list", { name: "Types" }).getByRole("button"),
  ).toHaveText(["Customer—"]);
  await expect(as.getByText("The first 64 records you can read")).toBeVisible();
  const requests = (await mock.stats()).requests.slice(before);
  expect(requests.filter((r) => r.includes("databases:query-read"))).toEqual(
    [],
  );
  expect(requests.filter((r) => / 40[34]$/.test(r))).toEqual([]);
});

test("taking every source away takes the ontology away", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  const sources = await openSources(page, "people", "Eve Adler");
  await sources.getByRole("checkbox", { name: /^Stripe/ }).uncheck();
  await sources.getByRole("checkbox", { name: /^General/ }).uncheck();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  await expect(
    sources.getByRole("list", { name: "Can’t read yet" }),
  ).toContainText("Stripe › customers");
  await page.close();

  const before = (await mock.stats()).requests.length;
  const as = await asEve(browser);
  await expect(
    as.getByRole("heading", { name: "Nothing shared with you yet" }),
  ).toBeVisible();
  expect(
    (await mock.stats()).requests.slice(before).filter((r) => / 403$/.test(r)),
  ).toEqual([]);
  await as.goto(O);
  await expect(
    as.getByRole("heading", { name: "This ontology doesn’t exist" }),
  ).toBeVisible();
});

test("someone whose sources hold part of an ontology reads that part", async ({
  page,
  browser,
}) => {
  // The invoices table also creates 90 customers, which come first in a read
  // of Customer; Eve is given only the customers table.
  await mock.configure({
    loadStepMs: 200,
    askStepMs: 100,
    agentStepMs: 100,
    agentDeltaMs: 10,
    invoiceOnlyCustomers: 90,
  });
  await signIn(page);
  await uploadAndLoadContract(page);
  const sources = await openSources(page, "people", "Eve Adler");
  await sources.getByRole("checkbox", { name: /^General/ }).uncheck();
  await sources
    .getByRole("checkbox", { name: "customers", exact: true })
    .check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  const reads = sources.getByRole("list", { name: "Can read" });
  await expect(reads).toContainText("Customer contracts");
  await expect(reads).toContainText("Part of it: not Stripe › invoices");
  await sources.getByRole("button", { name: "Close" }).first().click();
  await expect(page.getByRole("listitem", { name: "Eve Adler" })).toContainText(
    "Reads part of Customer contracts",
  );
  // Who an ontology is shared with: she reads part of it.
  await page.getByRole("tab", { name: "Ontologies" }).click();
  await expect(
    page.getByRole("listitem", { name: "Customer contracts" }),
  ).toContainText("Part of it: Eve Adler");
  await page.close();

  const before = (await mock.stats()).requests.length;
  const as = await asEve(browser);
  const note = as.getByText("You can read part of this ontology");

  // Founder's page says so, and the Analyst answers from what she holds.
  await expect(as).toHaveURL(/\/ask\/ont_acme_contracts/);
  await expect(note).toBeVisible();
  await tellFounder(as, "Who are they?");
  const answer = logOf(as).getByRole("region", { name: "Answer" });
  await expect(answer).toContainText(
    "Of what the sources shared with you hold",
    { timeout: 20_000 },
  );
  // A thread says so too.
  await expect(as).toHaveURL(/chat=/);
  await expect(note).toBeVisible();

  // Records: only Customer, uncounted: the first rows she can read, no pages.
  await as.goto("/explore/ont_acme_contracts/records");
  await expect(note).toBeVisible();
  const types = as.getByRole("list", { name: "Types" });
  await expect(types.getByRole("button")).toHaveText(["Customer—"]);
  const customers = as.getByRole("grid", { name: "Customer records" });
  await expect(as.getByText("The first 64 records you can read")).toBeVisible();
  await expect(customers).not.toContainText("cus_0");
  await expect(as.getByRole("button", { name: "Next" })).toHaveCount(0);
  // A page of an old link is the same read.
  await as.goto("/explore/ont_acme_contracts/records?type=Customer&page=3");
  await expect(as.getByText("The first 64 records you can read")).toBeVisible();
  await expect(as.getByRole("button", { name: "Previous" })).toHaveCount(0);

  // A sort of what is partly held: said, the rows as they were.
  await as.goto(
    "/explore/ont_acme_contracts/records?type=Customer&sort=customer_id",
  );
  await expect(
    as.getByText(
      "You can’t sort by customer ID: only part of it is in the sources shared with you.",
    ),
  ).toBeVisible();
  await expect(as.getByText("The first 64 records you can read")).toBeVisible();
  // A filter of it: said, in the table's place.
  await as.goto(
    "/explore/ont_acme_contracts/records?type=Customer&field=customer_id&value=cus_1",
  );
  await expect(
    as.getByText(
      "You can’t filter by customer ID: only part of it is in the sources shared with you.",
    ),
  ).toBeVisible();
  await expect(customers).toHaveCount(0);
  // What it holds whole filters as anyone's.
  await as.goto(
    "/explore/ont_acme_contracts/records?type=Customer&field=email&value=ap%40globex.example",
  );
  await expect(customers.getByRole("row").nth(1)).toContainText(
    "Globex Corporation",
  );
  await expect(as.getByText("You can’t filter by")).toHaveCount(0);

  // An entity's page: what she holds, none of what she doesn't.
  await as.goto(
    `/explore/ont_acme_contracts/entities/${customer("cus_GLOBEX01")}`,
  );
  await expect(
    as.getByRole("heading", { level: 1, name: "Globex Corporation" }),
  ).toBeVisible();
  await expect(note).toBeVisible();
  await expect(as.getByRole("main")).toContainText("ap@globex.example");
  await as.getByRole("tab", { name: /^Facts/ }).click();
  await expect(as.getByRole("region", { name: /^billed_to/ })).toHaveCount(0);
  // One only the invoices table states isn't in the load, for her.
  await as.goto(
    `/explore/ont_acme_contracts/entities/${customer("cus_00001")}`,
  );
  await expect(as.getByText("This entity isn’t in this load")).toBeVisible();

  // The overview's schema is what her sources fill.
  await as.goto(O);
  await expect(note).toBeVisible();
  await expect(as.getByRole("main")).not.toContainText("Invoice");
  const panel = as.getByRole("complementary", { name: "Ontologies" });
  await expect(panel).toContainText("Part shared with you");

  // She never read the database, or asked what the WFE refuses her.
  const requests = (await mock.stats()).requests.slice(before);
  expect(requests.filter((r) => r.includes("databases:query-read"))).toEqual(
    [],
  );
  expect(requests.filter((r) => / 403$/.test(r))).toEqual([]);
});

test("someone who reads part of an ontology is told plainly that its past isn't shared", async ({
  page,
  browser,
}) => {
  // Asked about another time, the agent shows such a reader no past, so it
  // declines as uncovered (contract 4.7.0).
  await mock.configure({
    loadStepMs: 200,
    askStepMs: 100,
    agentStepMs: 100,
    agentDeltaMs: 10,
    invoiceOnlyCustomers: 90,
    askOutcome: "cannot_answer",
  });
  await signIn(page);
  await uploadAndLoadContract(page);
  const sources = await openSources(page, "people", "Eve Adler");
  await sources.getByRole("checkbox", { name: /^General/ }).uncheck();
  await sources
    .getByRole("checkbox", { name: "customers", exact: true })
    .check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  await page.close();

  const as = await asEve(browser);
  await expect(
    as.getByText("You can read part of this ontology"),
  ).toBeVisible();
  await tellFounder(as, "Which customers did we have last March?");
  const log = logOf(as);
  await expect(log.getByText("This ontology can’t answer that")).toBeVisible({
    timeout: 20_000,
  });
  await expect(log.locator(".on-card .hf-tag")).toHaveText(
    "Only current values are shared with you",
  );
  await expect(as.getByText("No recorded state covers that time")).toHaveCount(
    0,
  );
  await expect(
    as.getByRole("link", { name: "Draft a new version with this" }),
  ).toHaveCount(0);
});

test("someone who holds all of an ontology reads an uncovered time as the load's", async ({
  page,
  browser,
}) => {
  // They see valid times and past values, so uncovered means the load
  // doesn't say: the general label, not the part reader's.
  await mock.configure({
    loadStepMs: 200,
    askStepMs: 100,
    agentStepMs: 100,
    agentDeltaMs: 10,
    askOutcome: "cannot_answer",
  });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  await page.close();

  const as = await asEve(browser);
  await as.route(
    (url) =>
      /\/ontologies\/ont_acme_contracts\/questions(?:\/[^/:]+)?$/.test(
        url.pathname,
      ),
    async (route) => {
      const response = await route.fetch();
      const body = await response.json();
      for (const question of body.questions ??
        (body.question ? [body.question] : [])) {
        if (!question.resultJson) continue;
        const result = JSON.parse(question.resultJson);
        if (result.status === "cannot_answer") result.kind = "uncovered";
        question.resultJson = JSON.stringify(result);
      }
      await route.fulfill({ response, json: body });
    },
  );
  await expect(as.getByText("You can read part of this ontology")).toHaveCount(
    0,
  );
  await tellFounder(as, "Who signed it last March?");
  const log = logOf(as);
  await expect(log.getByText("This ontology can’t answer that")).toBeVisible({
    timeout: 20_000,
  });
  await expect(log.locator(".on-card .hf-tag")).toHaveText(
    "No recorded state covers that time",
  );
});

test("someone whose sources hold all of a type pages past the first read", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200, invoiceOnlyCustomers: 150 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  await page.close();

  const as = await asEve(browser);
  await as.goto("/explore/ont_acme_contracts/records");
  await expect(as.getByText("You can read part of this ontology")).toHaveCount(
    0,
  );
  await as
    .getByRole("list", { name: "Types" })
    .getByRole("button", { name: /^Customer/ })
    .click();
  await expect(as.getByText("1–50 of 214")).toBeVisible();
  for (const span of ["51–100", "101–150", "151–200", "201–214"]) {
    await as.getByRole("button", { name: "Next" }).click();
    await expect(as.getByText(`${span} of 214`)).toBeVisible();
  }
  await expect(as.getByRole("button", { name: "Next" })).toBeDisabled();
  await expect(
    as.getByRole("grid", { name: "Customer records" }).getByRole("row"),
  ).toHaveCount(15);
});

test("someone who holds a type whole pages it, beside one they hold part of", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  // Stripe without the documents: invoices are whole; a customer's currency,
  // which documents may state too, isn't.
  const sources = await openSources(page, "people", "Eve Adler");
  await sources.getByRole("checkbox", { name: /^General/ }).uncheck();
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  await expect(sources.getByRole("list", { name: "Can read" })).toContainText(
    "Part of it",
  );
  await page.close();

  const as = await asEve(browser);
  await as.goto("/explore/ont_acme_contracts/records?type=Invoice");
  await expect(
    as.getByText("You can read part of this ontology"),
  ).toBeVisible();
  await expect(as.getByText("1–50 of 65")).toBeVisible();
  await as.getByRole("button", { name: "Next" }).click();
  await expect(as.getByText("51–65 of 65")).toBeVisible();
  await expect(
    as.getByRole("grid", { name: "Invoice records" }).getByRole("row"),
  ).toHaveCount(16);
  await as.goto("/explore/ont_acme_contracts/records?type=Customer");
  await expect(as.getByText("The first 64 records you can read")).toBeVisible();
  await expect(as.getByRole("button", { name: "Next" })).toHaveCount(0);
});

test("a busy or paused database reads as what it is, through grants", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  await page.close();

  const as = await asEve(browser);
  // Every slot taken: it waits its turn, and the page never says so.
  await mock.configure({ readsBusy: 3 });
  await as.goto("/explore/ont_acme_contracts/records?type=Invoice");
  await expect(as.getByText("1–50 of 65")).toBeVisible();
  await expect(as.getByText("already runs")).toHaveCount(0);
  // Queries paused: billing's words, with nothing to retry.
  await mock.configure({ helixGate: "WORKSPACE_GATE_REASON_NO_SUBSCRIPTION" });
  await as.goto("/explore/ont_acme_contracts/records?type=Customer");
  await expect(
    as.getByText("Queries are paused: this workspace has no active Helix plan"),
  ).toBeVisible();
  await expect(as.getByRole("button", { name: "Retry" })).toHaveCount(0);
});

test("access changed elsewhere shows on coming back to the tab", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  const as = await asEve(browser);
  await expect(as).toHaveURL(/\/ask\/ont_acme_contracts/);
  await expect(composerOf(as)).toBeVisible();

  const sources = await openSources(page, "people", "Eve Adler");
  await sources.getByRole("checkbox", { name: /^Stripe/ }).uncheck();
  await sources.getByRole("checkbox", { name: /^General/ }).uncheck();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  await expect(
    sources.getByRole("list", { name: "Can’t read yet" }),
  ).toContainText("Stripe › customers");

  await as.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
  await expect(composerOf(as)).toHaveCount(0);
});

test("offers a grantee nothing of the sample or of getting into production", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  await page.close();

  const before = (await mock.stats()).requests.length;
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const as = await context.newPage();
  // An ontology named as the sample is, which only its generations confirm.
  await as.route("**/foundry/ontologies?*", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    for (const o of json.ontologies || []) o.name = "Acme Corp customers";
    await route.fulfill({ response, json });
  });
  await signIn(as, "eve@example.com");
  await expect(as).toHaveURL(/\/ask\/ont_acme_contracts/);
  await expect(composerOf(as)).toBeVisible();
  await expect(as.getByRole("region", { name: "Getting started" })).toHaveCount(
    0,
  );
  await expect(as.getByRole("region", { name: "Sample data" })).toHaveCount(0);
  // The page it can't have sends it home.
  await as.goto("/ontology/sample");
  await expect(as).toHaveURL(/\/ask/);
  const requests = (await mock.stats()).requests.slice(before);
  expect(requests.filter((r) => r.includes("/generations"))).toEqual([]);
  expect(requests.filter((r) => r.includes("databases:query-read"))).toEqual(
    [],
  );
  expect(requests.filter((r) => / 403$/.test(r))).toEqual([]);
});

test("a member reading through grants isn't sent to query the database", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await mock.configure({ memberQueryRead: false });
  const sources = await openSources(page, "people", "Alan Turing");
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("checkbox", { name: /^General/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await page
    .getByRole("dialog", { name: "Restrict Alan Turing?" })
    .getByRole("button", { name: "Save and restrict" })
    .click();
  await expect(sources.getByRole("list", { name: "Can read" })).toContainText(
    "Customer contracts",
  );
  await page.close();

  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const as = await context.newPage();
  await signIn(as, "alan@example.com");
  await as.goto("/ask/ont_acme_contracts");
  await expect(composerOf(as)).toBeVisible();
  await expect(as.getByRole("region", { name: "Getting started" })).toHaveCount(
    0,
  );
  // Given it back he stays restricted, so he still reads through grants.
  await mock.configure({ memberQueryRead: true });
  await as.reload();
  await expect(composerOf(as)).toBeVisible();
  await expect(as.getByRole("region", { name: "Getting started" })).toHaveCount(
    0,
  );
});

test("the Analyst's threads say why they can't be read, with a retry", async ({
  page,
}) => {
  await signIn(page);
  let refuse = true;
  await page.route(
    (url) =>
      url.pathname.endsWith("/ontologies/ont_acme_contracts/questions") &&
      !url.searchParams.has("threadId"),
    (route) =>
      refuse && route.request().method() === "GET"
        ? route.fulfill({
            status: 500,
            json: { code: 13, message: "the questions couldn't be read" },
          })
        : route.fallback(),
  );
  await page.goto("/ask/ont_acme_contracts");
  const threads = page.getByRole("navigation", { name: "Threads" });
  // The earlier questions are under Settled, which shows while they fail.
  await threads.getByRole("button", { name: /^Settled/ }).click();
  await expect(threads.getByRole("alert")).toContainText(
    "Couldn’t read the earlier questions. The questions couldn't be read.",
    { timeout: 15_000 },
  );
  refuse = false;
  await threads.getByRole("button", { name: "Retry" }).click();
  await expect(threads.getByRole("alert")).toHaveCount(0);
});

test("flags a restricted member who holds raw access again", async ({
  page,
}) => {
  await signIn(page);
  await mock.configure({ memberQueryRead: false });
  await page.goto("/settings/access?tab=people");
  await page.getByRole("switch", { name: "Restrict Alan Turing" }).check();
  await expect(page.getByText("Alan Turing now sees only")).toBeVisible();
  const row = page.getByRole("listitem", { name: "Alan Turing" });
  await expect(row).not.toContainText("Raw access");
  // Given query access since, in the Helix dashboard.
  await mock.configure({ memberQueryRead: true });
  await page.reload();
  await expect(row).toContainText("Raw access");
  // Granting by subgraph on: Helix refuses their direct queries while
  // they're restricted, so only a key or write access is left to take.
  await expect(row).toContainText(
    "Helix refuses their direct queries of ontologies’ databases while they’re restricted",
  );
  // Off, it says what they still do outside Foundry.
  await mock.configure({ subgraphSplit: false });
  await page.reload();
  await expect(row).toContainText("queries its databases outside Foundry");
  // Nobody else is flagged, and the switch still takes it off.
  await expect(
    page.getByRole("listitem", { name: "Eve Adler" }),
  ).not.toContainText("Raw access");
  await expect(
    page.getByRole("switch", { name: "Restrict Alan Turing" }),
  ).toBeEnabled();
});

test("giving a member sources restricts them, and taking them away widens nothing", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 200, memberQueryRead: false });
  await signIn(page);
  await uploadAndLoadContract(page);
  await page.goto("/settings/access?tab=people");
  const row = page.getByRole("listitem", { name: "Alan Turing" }),
    alan = page.getByRole("switch", { name: "Restrict Alan Turing" });
  await expect(row).toContainText("Sees everything");
  await expect(alan).not.toBeChecked();

  // It says what they'll lose first, and backing out changes nothing.
  await page.getByRole("button", { name: "Sources for Alan Turing" }).click();
  const sources = page.getByRole("dialog", {
    name: "Sources for Alan Turing",
  });
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  const confirm = page.getByRole("dialog", { name: "Restrict Alan Turing?" });
  await expect(confirm).toContainText("see only what these sources hold");
  await expect(confirm).toContainText("other documents");
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect(confirm).toHaveCount(0);
  await sources.getByRole("button", { name: "Save" }).click();
  await confirm.getByRole("button", { name: "Save and restrict" }).click();
  await expect(
    page.getByText("Saved what Alan Turing can read."),
  ).toBeVisible();

  // Now restricted, it asks no more, and holding sources can't be lifted.
  await sources.getByRole("checkbox", { name: /^General/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(confirm).toHaveCount(0);
  await expect(sources.getByRole("list", { name: "Can read" })).toContainText(
    "Customer contracts",
  );
  await sources.getByRole("button", { name: "Close" }).first().click();
  await expect(alan).toBeChecked();
  await expect(alan).toBeDisabled();
  await expect(alan).toHaveAttribute(
    "aria-description",
    /Take those away first/,
  );

  // He sees only what they hold: no Connectors, and no other document's text.
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const as = await context.newPage();
  await signIn(as, "alan@example.com");
  await expect(
    as.getByRole("list", { name: "Workspace" }).getByRole("link"),
  ).toHaveText(["Ontologies", "Dashboards"]);

  // His last source taken away, he reads nothing, not everything.
  const again = await openSources(page, "people", "Alan Turing");
  await again.getByRole("checkbox", { name: /^Stripe/ }).uncheck();
  await again.getByRole("checkbox", { name: /^General/ }).uncheck();
  await again.getByRole("button", { name: "Save" }).click();
  await expect(page.getByRole("dialog", { name: /^Restrict/ })).toHaveCount(0);
  await again.getByRole("button", { name: "Close" }).first().click();
  await expect(alan).toBeChecked();
  await as.goto("/ask");
  await as.reload();
  await expect(
    as.getByRole("heading", { name: "Nothing shared with you yet" }),
  ).toBeVisible();

  // Only lifting it, with none left, gives him the workspace back.
  await expect(alan).toBeEnabled();
  await alan.uncheck();
  await expect(row).toContainText("Sees everything");
  await as.goto("/data");
  await expect(
    as.getByRole("list", { name: "Workspace" }).getByRole("link"),
  ).toHaveText(["Ontologies", "Agents", "Dashboards", "Connectors"]);
  await expect(
    as
      .getByRole("list", { name: "Workspace" })
      .getByRole("link", { name: "Connectors" }),
  ).toHaveAttribute("aria-current", "page");
});

test("a member who reads databases is given no sources, on their own or by a team", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/settings/access?tab=people");
  const button = page.getByRole("button", { name: "Sources for Alan Turing" });
  // Off, it stays focusable and says why, to a keyboard and a reader too.
  await expect(button).toBeDisabled();
  await expect(button).toHaveAccessibleDescription(/outside Foundry/);
  await button.focus();
  await expect(button).toBeFocused();
  // Through a team: the grant is refused, with why.
  await page.goto("/settings/access?tab=teams");
  await page.getByRole("button", { name: "New team" }).click();
  const make = page.getByRole("dialog", { name: "New team" });
  await make.getByRole("textbox", { name: "Name" }).fill("Finance");
  await make.getByRole("checkbox", { name: "Alan Turing" }).check();
  await make.getByRole("button", { name: "Create team" }).click();
  await page.getByRole("button", { name: "Sources for Finance" }).click();
  const sources = page.getByRole("dialog", { name: "Sources for Finance" });
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await page
    .getByRole("dialog", { name: "Restrict 1 member of Finance?" })
    .getByRole("button", { name: "Save and restrict" })
    .click();
  await expect(sources.getByRole("alert")).toContainText(
    "A member of this team can write a project",
  );
});

test("a team's sources restrict its members, and whoever joins it", async ({
  page,
}) => {
  await signIn(page);
  await mock.configure({ memberQueryRead: false });
  await page.goto("/settings/access?tab=teams");
  await page.getByRole("button", { name: "New team" }).click();
  const make = page.getByRole("dialog", { name: "New team" });
  await make.getByRole("textbox", { name: "Name" }).fill("Finance");
  await make.getByRole("checkbox", { name: "Alan Turing" }).check();
  // An owner may sit on a team; it changes nothing for them.
  await make.getByRole("checkbox", { name: "Ada Lovelace" }).check();
  await make.getByRole("button", { name: "Create team" }).click();

  await page.getByRole("button", { name: "Sources for Finance" }).click();
  const sources = page.getByRole("dialog", { name: "Sources for Finance" });
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Restrict 1 member of Finance?",
  });
  await expect(confirm).toContainText("Alan Turing");
  await expect(confirm).not.toContainText("Ada Lovelace");
  await confirm.getByRole("button", { name: "Save and restrict" }).click();
  await expect(page.getByText("Saved what Finance can read.")).toBeVisible();

  await page.goto("/settings/access?tab=people");
  const alan = page.getByRole("switch", { name: "Restrict Alan Turing" });
  await expect(alan).toBeChecked();
  await expect(alan).toBeDisabled();
  await expect(
    page.getByRole("listitem", { name: "Ada Lovelace" }),
  ).not.toContainText("Raw access");
});

test("joining a team that holds sources asks first, and restricts", async ({
  page,
}) => {
  await signIn(page);
  await mock.configure({ memberQueryRead: false });
  await page.goto("/settings/access?tab=teams");
  await page.getByRole("button", { name: "New team" }).click();
  const make = page.getByRole("dialog", { name: "New team" });
  await make.getByRole("textbox", { name: "Name" }).fill("Finance");
  await make.getByRole("checkbox", { name: "Ada Lovelace" }).check();
  await make.getByRole("button", { name: "Create team" }).click();
  // Only an owner on it: no one to restrict, so nothing to ask.
  await page.getByRole("button", { name: "Sources for Finance" }).click();
  const sources = page.getByRole("dialog", { name: "Sources for Finance" });
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Finance can read.")).toBeVisible();
  await sources.getByRole("button", { name: "Close" }).first().click();

  await page.getByRole("button", { name: "Edit Finance" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Finance" });
  await edit.getByRole("checkbox", { name: "Alan Turing" }).check();
  await edit.getByRole("button", { name: "Save" }).click();
  const confirm = page.getByRole("dialog", { name: "Restrict Alan Turing?" });
  await expect(confirm).toContainText("what Finance’s sources hold");
  // Backing out changes nothing.
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await edit.getByRole("button", { name: "Save" }).click();
  await confirm.getByRole("button", { name: "Save and restrict" }).click();
  await expect(page.getByText("Saved Finance.")).toBeVisible();

  await page.goto("/settings/access?tab=people");
  const alan = page.getByRole("switch", { name: "Restrict Alan Turing" });
  await expect(alan).toBeChecked();
  await expect(alan).toBeDisabled();
});

test("a team's confirmation still asks when its members can't be read", async ({
  page,
}) => {
  await signIn(page);
  await mock.configure({ memberQueryRead: false });
  await page.goto("/settings/access?tab=teams");
  await page.getByRole("button", { name: "New team" }).click();
  const make = page.getByRole("dialog", { name: "New team" });
  await make.getByRole("textbox", { name: "Name" }).fill("Finance");
  await make.getByRole("checkbox", { name: "Alan Turing" }).check();
  await make.getByRole("button", { name: "Create team" }).click();
  await expect(page.getByText("Made Finance.")).toBeVisible();
  await page.route("**/papi/v1/workspaces/*/members*", (route) =>
    route.fulfill({
      status: 500,
      json: { code: 13, message: "members couldn't be read" },
    }),
  );
  await page.reload();
  await page.getByRole("button", { name: "Sources for Finance" }).click();
  const sources = page.getByRole("dialog", { name: "Sources for Finance" });
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(
    page.getByRole("dialog", { name: "Restrict the members of Finance?" }),
  ).toContainText("Its members will see only");
});

test("nothing changes for anyone with no grants", async ({ page, browser }) => {
  await mock.configure({ loadStepMs: 200, invoiceOnlyCustomers: 90 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await page.close();

  const before = (await mock.stats()).requests.length;
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const as = await context.newPage();
  await signIn(as, "alan@example.com");
  await as.goto("/explore/ont_acme_contracts/records");
  await as
    .getByRole("list", { name: "Types" })
    .getByRole("button", { name: /^Customer/ })
    .click();
  // He reads the database, whole: its totals, and no word of sources.
  await expect(as.getByText("1–50 of 154")).toBeVisible();
  await expect(as.getByText("You can read part of this ontology")).toHaveCount(
    0,
  );
  const requests = (await mock.stats()).requests.slice(before);
  expect(requests.some((r) => r.includes("databases:query-read"))).toBe(true);
  expect(requests.some((r) => /:read /.test(r))).toBe(false);
});

test("asks before a change that would cut a grantee off", async ({ page }) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);

  // Version 2 reads the Shop database, which Eve isn't given: making it
  // current asks first, and Cancel leaves it as it is.
  await page.goto(`${O}/versions/ver_seed_2`);
  await page.getByRole("button", { name: "Make current" }).click();
  await page
    .getByRole("dialog", { name: "Make version 2 current?" })
    .getByRole("button", { name: "Make current" })
    .click();
  const warning = page.getByRole("dialog", {
    name: /\? Some people stop reading$/,
  });
  await expect(
    warning.getByRole("list", { name: "Who stops reading" }),
  ).toHaveText("Eve Adler: Customer contracts");
  await warning.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByText("Version 2 is now current.")).toHaveCount(0);

  // Its own verb makes it current; loading it asks again.
  await page.getByRole("button", { name: "Make current" }).click();
  await page
    .getByRole("dialog", { name: "Make version 2 current?" })
    .getByRole("button", { name: "Make current" })
    .click();
  await expect(warning).toHaveAccessibleName(
    "Make v2 current? Some people stop reading",
  );
  await warning.getByRole("button", { name: "Make v2 current" }).click();
  await expect(page.getByText("Version 2 is now current.")).toBeVisible();
  await page.goto(O);
  await page.getByRole("button", { name: "Load data" }).first().click();
  await page
    .getByRole("dialog", { name: /^Load version 2/ })
    .getByRole("button", { name: "Load" })
    .click();
  await expect(
    warning.getByRole("list", { name: "Who stops reading" }),
  ).toHaveText("Eve Adler: Customer contracts");
  await warning.getByRole("button", { name: "Cancel" }).click();
  await expect(page).toHaveURL(new RegExp(`${O}$`));
});

test("asks before making an older load current cuts a grantee off", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  // Version 2's load, which reads the Shop database, then version 3's.
  for (const n of [2, 3]) {
    await page.goto(`${O}/versions/ver_seed_${n}`);
    await page.getByRole("button", { name: "Make current" }).click();
    await page
      .getByRole("dialog", { name: `Make version ${n} current?` })
      .getByRole("button", { name: "Make current" })
      .click();
    await expect(page.getByText(`Version ${n} is now current.`)).toBeVisible();
    await page.goto(O);
    await page.getByRole("button", { name: "Load data" }).first().click();
    await page
      .getByRole("dialog", { name: new RegExp(`^Load version ${n}`) })
      .getByRole("button", { name: "Load" })
      .click();
    await expect(page).toHaveURL(/\/loads\/load_/);
    await expect(
      page.getByRole("status").filter({ hasText: "Loaded" }).first(),
    ).toBeVisible({ timeout: 20_000 });
  }
  await shareWithEve(page);

  await page.goto(`${O}#loads`);
  const setCurrent = async () => {
    await page.getByRole("button", { name: "More actions for v2" }).click();
    await page.getByRole("menuitem", { name: "Set current" }).click();
  };
  await setCurrent();
  const warning = page.getByRole("dialog", {
    name: /\? Some people stop reading$/,
  });
  await expect(
    warning.getByRole("list", { name: "Who stops reading" }),
  ).toHaveText("Eve Adler: Customer contracts");
  await warning.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByText("v2 is the current load")).toHaveCount(0);
  await setCurrent();
  await warning.getByRole("button", { name: "Set v2 current" }).click();
  await expect(page.getByText("v2 is the current load")).toBeVisible();
});

test("says who would keep part of what a change takes", async ({ page }) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await shareWithEve(page);
  // Without Stripe, Eve's General is still part of Customer contracts.
  await page.goto("/data/connections/conn_acme_stripe");
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Delete connection" }).click();
  await page
    .getByRole("dialog", { name: /^Delete/ })
    .getByRole("button", { name: "Delete connection" })
    .click();
  const warning = page.getByRole("dialog", {
    name: /\? Some people stop reading$/,
  });
  await expect(
    warning.getByRole("list", { name: "Who stops reading" }),
  ).toHaveText(
    "Eve Adler: Customer contracts (keeps the part their sources hold)",
  );
  await warning.getByRole("button", { name: "Cancel" }).click();
});

test("a grantee given Slack reads only the channels she's in, and Source permissions says whom Slack matches", async ({
  page,
  browser,
}) => {
  await signIn(page);
  const connector = await syncedSlack(page);

  // Its sync read who each channel is shared with: Slack knows Eve, Acme's
  // one restricted member, by her email.
  await page.goto("/settings/access?tab=sources");
  const row = page
    .getByRole("list", { name: "Source permissions" })
    .getByRole("listitem", { name: "Acme Slack" });
  await expect(row).toContainText("Follows Slack channel membership");
  await expect(row).toContainText("5 public channels, 1 private");
  await expect(row).toContainText("1 of 1 restricted person matched");
  await expect(
    row.getByRole("link", { name: "Open Acme Slack" }),
  ).toHaveAttribute("href", `/data/connections/${connector.id}`);

  // Given the connection, Eve gets only the channels she is in.
  const sources = await openSources(page, "people", "Eve Adler");
  const slack = sources.getByRole("checkbox", { name: /^Acme Slack ·/ });
  await expect(slack).toHaveAccessibleName(
    /only the channels each person is in, now and later/,
  );
  await slack.check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  await sources.getByRole("button", { name: "Close" }).first().click();

  // A key given it reads only what Slack shares with everyone.
  const key = await openSources(page, "agents", "Support agent");
  await expect(
    key.getByRole("checkbox", { name: /^Acme Slack ·/ }),
  ).toHaveAccessibleName(
    /only what the source shares with everyone, now and later/,
  );
  await key.getByRole("button", { name: "Close" }).first().click();

  // The connection's page says what it follows.
  await page.goto(`/data/connections/${connector.id}`);
  await expect(
    page.getByText("Follows channel membership in Slack"),
  ).toBeVisible();

  // Its Conversations, one per channel and day: #leadership is private,
  // without Eve.
  const set = (
    (await (await page.request.get(`/papi${WS}/document-sets`)).json())
      .sets as { id: string; connector?: { connectorId: string } }[]
  ).find((x) => x.connector?.connectorId === connector.id)!;
  const docs = (
    await (
      await page.request.get(`/papi${WS}/documents?setId=${set.id}`)
    ).json()
  ).documents as { id: string; source: { externalId: string } }[];
  const channel = (d: { source: { externalId: string } }) =>
    d.source.externalId.split(":")[0]!;
  const channels = [...new Set(docs.map(channel))].sort();
  expect(channels).toContain("C0MOCKLDR");
  const query = docs.map((d) => `ids=${d.id}`).join("&");

  const as = await asEve(browser);
  const read = await as.request.get(`/papi${WS}/documents?${query}`);
  expect(read.status()).toBe(200);
  const hers = [
    ...new Set(((await read.json()).documents as typeof docs).map(channel)),
  ].sort();
  expect(hers).toEqual(channels.filter((c) => c !== "C0MOCKLDR"));
  // Source permissions is for owners and admins.
  expect((await as.request.get(`/papi${WS}/access/sources`)).status()).toBe(
    403,
  );
});

test("a grantee given Slack reads its messages of her channels in Records, none of #leadership's", async ({
  page,
  browser,
}) => {
  await mock.configure({ ontologyStepMs: 100, loadStepMs: 100 });
  await signIn(page);
  const connector = await syncedSlack(page);
  // Customer contracts drafted from Slack's tables, current and loaded.
  const { generation } = await postToWfe(page, `${O_API}:generate`, {
    goal: "Who said what in Slack",
    connectorIds: [connector.id],
  });
  let versionId = "";
  await expect
    .poll(
      async () => {
        const g = (
          await (
            await page.request.get(`/papi${O_API}/generations/${generation.id}`)
          ).json()
        ).generation;
        versionId = g.resultVersionId || "";
        return g.status;
      },
      { timeout: 15_000 },
    )
    .toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
  await postToWfe(page, `${O_API}:set-current`, {
    versionId,
    expectedCurrentVersionId: "ver_seed_1",
  });
  const { load } = await postToWfe(page, `${O_API}/loads`, {
    versionId,
    clientToken: crypto.randomUUID(),
  });
  await expect
    .poll(
      async () =>
        (
          await (
            await page.request.get(`/papi${O_API}/loads/${load.id}`)
          ).json()
        ).load.status,
      { timeout: 20_000 },
    )
    .toBe("ready");

  // The owner reads every channel the app is in: #leadership's too. A
  // message is named by its key, "<channel>:<ts>".
  const general = "C0MOCKGEN:",
    leadership = "C0MOCKLDR:";
  await page.goto("/explore/ont_acme_contracts/records?type=Message");
  const owners = page.getByRole("grid", { name: "Message records" });
  await expect(owners).toContainText(general);
  await expect(owners).toContainText(leadership);

  const sources = await openSources(page, "people", "Eve Adler");
  await sources.getByRole("checkbox", { name: /^Acme Slack ·/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  await sources.getByRole("button", { name: "Close" }).first().click();

  // Eve reads the messages of the channels Slack shares with her, by the
  // channel in their key, and none of private #leadership's.
  const as = await asEve(browser);
  await as.goto("/explore/ont_acme_contracts/records?type=Message");
  await expect(
    as.getByText("You can read part of this ontology"),
  ).toBeVisible();
  const hers = as.getByRole("grid", { name: "Message records" });
  await expect(hers).toContainText(general);
  await expect(hers).not.toContainText(leadership);
});
