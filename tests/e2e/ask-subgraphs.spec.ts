import type { Page, Request } from "@playwright/test";
import {
  csrfToken,
  expect,
  loadContracts,
  mock,
  signIn,
  test,
} from "./support/mock";

// Asking a version with subgraphs (the L3 contract) on the Analyst's page,
// where the WFE has Founder off: the bar's scope control (Auto, All
// subgraphs, or one subgraph alone) says what the next question reads, and
// starts where its thread left it; each answer's Tags say where it read; an
// answer that left a subgraph unopened offers Search the rest beside them,
// and one not found in what it read offers it in its place; a subgraph's
// Ask about it opens the page asking only it. The mock's "Contracts by
// area" splits the contracts draft: core (Contract, Customer) and billing
// (Invoice, using core).

const AREAS = "/ask/ont_acme_areas",
  WS = "/v1/workspaces/ws_acme/foundry",
  INVOICES = "Which invoices are overdue?",
  // No subgraph's names hold "bill": the engine's start opens nothing.
  BILLS = "Which bills are overdue?",
  CUSTOMERS = "Which customers do we have?";

/** The bar's scope control: its name says what it holds. */
const control = (page: Page) =>
  page.getByRole("button", { name: /^Subgraphs: / });

/** Chooses `option` in the scope control. */
async function chooseScope(page: Page, option: string) {
  await control(page).click();
  await page.getByRole("menuitemradio", { name: option, exact: true }).click();
}

/** Asks `question` from the page's composer: a new thread's, or a follow-up. */
async function askFrom(page: Page, question: string) {
  const form = page.getByRole("form", {
    name: /^Ask a (question|follow-up)$/,
  });
  await form.getByRole("textbox", { name: /^Question/ }).fill(question);
  await form.getByRole("button", { name: "Ask", exact: true }).click();
}

/** The `n`th (0-based, else the last) article asking `question`. */
const asked = (page: Page, question: string, n?: number) => {
  const all = page.getByRole("article", { name: `Question: ${question}` });
  return n === undefined ? all.last() : all.nth(n);
};

/** The Tags under a question: where it read. */
const tagsOf = (page: Page, question: string, n?: number) =>
  asked(page, question, n)
    .getByRole("list", { name: "Subgraphs read" })
    .getByRole("listitem");

/** Waits for the next question the page sends, and its scope. */
const nextAsk = (page: Page) =>
  page.waitForRequest(
    (r: Request) =>
      r.method() === "POST" &&
      /\/foundry\/ontologies\/[^/]+\/questions$/.test(r.url()),
  );

/** Signs Ada in where Founder is off, with Contracts by area seeded. */
async function ready(page: Page, extra: Record<string, unknown> = {}) {
  await mock.configure({
    agentEnabled: false,
    askStepMs: 100,
    subgraphFixture: true,
    ...extra,
  });
  await signIn(page);
}

test("routes a question, tags where it read, and offers the rest it left", async ({
  page,
}) => {
  await ready(page);
  await page.goto(`${AREAS}?new=1`);
  // A new thread routes until the asker chooses.
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Auto");
  await control(page).click();
  const menu = page.getByRole("menu", { name: "Subgraphs: Auto" });
  await expect(menu.getByRole("menuitemradio")).toHaveText([
    "Auto",
    "All subgraphs",
    "billing",
    "core",
  ]);
  await expect(
    menu.getByRole("menuitemradio", { name: "Auto" }),
  ).toHaveAttribute("aria-checked", "true");
  await page.keyboard.press("Escape");

  // Unchanged, it sends no scope: the thread's, which routes.
  const sent = nextAsk(page);
  await askFrom(page, INVOICES);
  expect((await sent).postDataJSON().scope).toBeUndefined();
  await expect(tagsOf(page, INVOICES)).toHaveText(
    ["billing", "core", "Named in the question"],
    { timeout: 20_000 },
  );
  // Nothing left unopened: no Search the rest.
  await expect(
    asked(page, INVOICES).getByRole("button", { name: "Search the rest" }),
  ).toHaveCount(0);
  // The route is the steps: the billing open at the start, as the
  // question names it.
  await asked(page, INVOICES)
    .getByRole("button", { name: "Show the steps" })
    .click();
  await expect(
    asked(page, INVOICES).getByRole("listitem", {
      name: "Step 2: Opened billing: the question names it",
    }),
  ).toBeVisible();

  // Its follow-up doesn't start from what the question's words opened:
  // its own words route again, to core alone, and it offers the rest.
  await askFrom(page, CUSTOMERS);
  await expect(tagsOf(page, CUSTOMERS)).toHaveText(["core"], {
    timeout: 20_000,
  });
  await expect(
    asked(page, CUSTOMERS).getByRole("button", { name: "Search the rest" }),
  ).toBeVisible();

  // A customer question of a new thread reads core alone, and offers the
  // rest beside its Tags.
  await page.goto(`${AREAS}?new=1`);
  await askFrom(page, CUSTOMERS);
  const answer = asked(page, CUSTOMERS).getByRole("region", { name: "Answer" });
  await expect(tagsOf(page, CUSTOMERS)).toHaveText(["core"], {
    timeout: 20_000,
  });
  const rest = answer.getByRole("button", { name: "Search the rest" });
  await expect(rest).toBeVisible();
  await expect(rest).toHaveClass(/hf-btn--secondary/);
});

test("routes from the index what the question names nothing of", async ({
  page,
}) => {
  await ready(page);
  await page.goto(`${AREAS}?new=1`);
  await askFrom(page, BILLS);
  await expect(tagsOf(page, BILLS)).toHaveText(["billing", "core"], {
    timeout: 20_000,
  });
  await asked(page, BILLS)
    .getByRole("button", { name: "Show the steps" })
    .click();
  await expect(
    asked(page, BILLS).getByRole("listitem", {
      name: /^Step \d+: Opened billing$/,
    }),
  ).toBeVisible();
});

test("widens on a miss, and says so", async ({ page }) => {
  await ready(page, { askScopeWiden: true });
  await page.goto(`${AREAS}?new=1`);
  await askFrom(page, BILLS);
  await expect(tagsOf(page, BILLS)).toHaveText(["billing", "core", "Widened"], {
    timeout: 20_000,
  });
  await asked(page, BILLS)
    .getByRole("button", { name: "Show the steps" })
    .click();
  const steps = asked(page, BILLS).getByRole("list", { name: "Steps" });
  await expect(
    steps.getByRole("listitem", { name: /^Step \d+: Searched every type$/ }),
  ).toBeVisible();
  await expect(
    steps.getByRole("listitem", { name: /^Step \d+: Widened to billing$/ }),
  ).toBeVisible();
});

test("a pick that can't hold the answer searches the rest, and the thread stays on all until Auto", async ({
  page,
}) => {
  await ready(page);
  await page.goto(`${AREAS}?new=1`);
  await chooseScope(page, "core");
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Only core");
  const first = nextAsk(page);
  await askFrom(page, INVOICES);
  expect((await first).postDataJSON().scope).toEqual({
    pick: { subgraphs: ["core"] },
  });
  // Not found in what it read: where it looked, and the rest in its place.
  const missed = asked(page, INVOICES, 0);
  await expect(missed).toContainText("Not found in what it read", {
    timeout: 20_000,
  });
  await expect(missed).toContainText("Not found in core.");
  await expect(
    missed.getByRole("link", { name: /Draft a new version/ }),
  ).toHaveCount(0);
  // The thread keeps its pick.
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Only core");
  const search = missed.getByRole("button", { name: "Search the rest" });
  await expect(search).toHaveClass(/hf-btn--primary/);
  const again = nextAsk(page);
  await search.click();
  const body = (await again).postDataJSON();
  expect(body.scope).toEqual({ all: {} });
  expect(body.question).toBe(INVOICES);
  expect(body.threadId).toBeTruthy();
  await expect(tagsOf(page, INVOICES, 1)).toHaveText(["All subgraphs"], {
    timeout: 20_000,
  });
  await expect(
    asked(page, INVOICES, 1).getByRole("region", { name: "Answer" }),
  ).toBeVisible();
  // The follow-up reads all, until Auto is chosen and asked.
  await expect(control(page)).toHaveAccessibleName("Subgraphs: All subgraphs");
  await chooseScope(page, "Auto");
  const reset = nextAsk(page);
  await askFrom(page, CUSTOMERS);
  expect((await reset).postDataJSON().scope).toEqual({ auto: {} });
  await expect(tagsOf(page, CUSTOMERS)).toHaveText(["core"], {
    timeout: 20_000,
  });
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Auto");
});

test("a refused Search the rest says why under the composer", async ({
  page,
}) => {
  await ready(page);
  await page.goto(`${AREAS}?new=1`);
  await chooseScope(page, "core");
  await askFrom(page, INVOICES);
  const search = asked(page, INVOICES).getByRole("button", {
    name: "Search the rest",
  });
  await expect(search).toBeVisible({ timeout: 20_000 });
  await page.route("**/foundry/ontologies/ont_acme_areas/questions", (route) =>
    route.request().method() === "POST"
      ? route.fulfill({
          status: 429,
          contentType: "application/json",
          body: JSON.stringify({
            code: 8,
            message: "this workspace asked 30 questions in the last hour",
          }),
        })
      : route.fallback(),
  );
  await search.click();
  await expect(
    page.getByRole("form", { name: "Ask a follow-up" }).getByRole("alert"),
  ).toContainText("30 questions");
  // Nothing was asked: the thread still has its pick.
  await expect(page.getByRole("article")).toHaveCount(1);
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Only core");
});

test("a subgraph's Ask about it opens the Analyst asking only it", async ({
  page,
}) => {
  await ready(page);
  await page.goto(
    "/ontology/ont_acme_areas/versions/ver_areas_2?tab=subgraphs",
  );
  // Its name keeps the words it shows, and the subgraph's name.
  await page.getByRole("link", { name: "Ask about it: billing" }).click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_areas\?.*subgraph=billing/);
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Only billing");
  const sent = nextAsk(page);
  await askFrom(page, INVOICES);
  expect((await sent).postDataJSON().scope).toEqual({
    pick: { subgraphs: ["billing"] },
  });
  await expect(tagsOf(page, INVOICES)).toHaveText(["billing", "core"], {
    timeout: 20_000,
  });
  await expect(page).not.toHaveURL(/subgraph=/);
  // It started in billing: the engine's own open.
  await asked(page, INVOICES)
    .getByRole("button", { name: "Show the steps" })
    .click();
  await expect(
    asked(page, INVOICES).getByRole("listitem", {
      name: /^Step 2: Started in billing$/,
    }),
  ).toBeVisible();

  // A name the version lacks is dropped from the URL.
  await page.goto(`${AREAS}?new=1&subgraph=nosuch`);
  await expect(page).not.toHaveURL(/subgraph=/);
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Auto");

  // Opened afresh (a shared link, a reload), it waits for the loads list
  // to say which load, and so which names, it asks: a slow list keeps it.
  await page.route(/\/foundry\/ontologies\/ont_acme_areas\/loads/, (route) =>
    setTimeout(() => void route.continue(), 1500),
  );
  await page.goto(`${AREAS}?new=1&subgraph=billing`);
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Only billing");
  await expect(page).toHaveURL(/subgraph=billing/);
});

test("on a phone, Ask about it opens a new thread's composer asking only it", async ({
  page,
}) => {
  await ready(page);
  // The ontology has a thread already, so a phone's /ask shows the list.
  const first = await page.request.post(
    `/papi${WS}/ontologies/ont_acme_areas/questions`,
    {
      data: { question: CUSTOMERS, clientToken: "phone-thread" },
      headers: {
        origin: new URL(page.url()).origin,
        "x-helix-csrf": await csrfToken(page),
      },
    },
  );
  expect(first.status()).toBe(200);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(
    "/ontology/ont_acme_areas/versions/ver_areas_2?tab=subgraphs",
  );
  await page.getByRole("link", { name: "Ask about it: billing" }).click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_areas\?.*subgraph=billing/);
  // The composer, not the threads, and the pick the link promised.
  await expect(
    page.getByRole("form", { name: "Ask a question" }),
  ).toBeVisible();
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Only billing");
  const sent = nextAsk(page);
  await askFrom(page, INVOICES);
  expect((await sent).postDataJSON().scope).toEqual({
    pick: { subgraphs: ["billing"] },
  });
});

test("a pick is its thread's: New thread starts on Auto", async ({ page }) => {
  await ready(page);
  await page.goto(`${AREAS}?new=1`);
  await chooseScope(page, "billing");
  const picked = nextAsk(page);
  await askFrom(page, INVOICES);
  expect((await picked).postDataJSON().scope).toEqual({
    pick: { subgraphs: ["billing"] },
  });
  await expect(tagsOf(page, INVOICES)).toHaveText(["billing", "core"], {
    timeout: 20_000,
  });
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Only billing");
  // A new thread routes until its asker chooses.
  await page.getByRole("link", { name: "New thread" }).click();
  await expect(
    page.getByRole("form", { name: "Ask a question" }),
  ).toBeVisible();
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Auto");
  const routed = nextAsk(page);
  await askFrom(page, CUSTOMERS);
  expect((await routed).postDataJSON().scope).toBeUndefined();
  await expect(tagsOf(page, CUSTOMERS)).toHaveText(["core"], {
    timeout: 20_000,
  });
});

test("a pick of the base sticks past its follow-ups", async ({ page }) => {
  await ready(page);
  await page.goto(`${AREAS}?new=1`);
  // core is the base: the engine records its pin as base alone.
  await chooseScope(page, "core");
  const first = nextAsk(page);
  await askFrom(page, CUSTOMERS);
  expect((await first).postDataJSON().scope).toEqual({
    pick: { subgraphs: ["core"] },
  });
  await expect(tagsOf(page, CUSTOMERS, 0)).toHaveText(["core"], {
    timeout: 20_000,
  });
  // Q2 and Q3 send none, and each stays on core.
  for (const n of [1, 2]) {
    await expect(control(page)).toHaveAccessibleName("Subgraphs: Only core");
    const sent = nextAsk(page);
    await askFrom(page, CUSTOMERS);
    expect((await sent).postDataJSON().scope).toBeUndefined();
    await expect(tagsOf(page, CUSTOMERS, n)).toHaveText(["core"], {
      timeout: 20_000,
    });
  }
  // What Q3 recorded is still the pick: the next reads only core too.
  await expect(control(page)).toHaveAccessibleName("Subgraphs: Only core");
});

test("a version past the versions list reads its subgraphs from itself", async ({
  page,
}) => {
  await ready(page);
  // The list (its first 100) without the load's version.
  await page.route(
    "**/ontologies/ont_acme_areas/versions?limit=100",
    async (route) => {
      const response = await route.fetch();
      const json = await response.json();
      json.versions = (json.versions || []).filter(
        (v: { id: string }) => v.id !== "ver_areas_2",
      );
      await route.fulfill({ response, json });
    },
  );
  let listed = false;
  page.on("response", (r) => {
    if (r.url().endsWith("/ontologies/ont_acme_areas/versions?limit=100"))
      listed = true;
  });
  // In its thread (which reads no version for suggestions), the control's
  // names come from the version itself.
  await page.goto(`${AREAS}?new=1`);
  await askFrom(page, CUSTOMERS);
  await expect(tagsOf(page, CUSTOMERS)).toHaveText(["core"], {
    timeout: 20_000,
  });
  await page.reload();
  await expect(control(page)).toBeVisible();
  expect(listed).toBe(true);
  await control(page).click();
  await expect(page.getByRole("menuitemradio")).toHaveText([
    "Auto",
    "All subgraphs",
    "billing",
    "core",
  ]);
});

test("a whole ontology has no scope control and no Tags", async ({ page }) => {
  await ready(page);
  await loadContracts(page);
  await page.goto("/ask/ont_acme_contracts?new=1");
  await expect(
    page.getByRole("form", { name: "Ask a question" }),
  ).toBeVisible();
  await askFrom(page, CUSTOMERS);
  // However it ends, it says nothing of subgraphs.
  await expect(
    asked(page, CUSTOMERS).locator(".ak-trace-status"),
  ).toContainText("Worked for", { timeout: 20_000 });
  await expect(control(page)).toHaveCount(0);
  await expect(
    asked(page, CUSTOMERS).getByRole("list", { name: "Subgraphs read" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Search the rest" }),
  ).toHaveCount(0);
});

test("with choosing subgraphs off, every question reads all: no control, no Search the rest", async ({
  page,
}) => {
  await ready(page, { subgraphSplit: false });
  await page.goto(`${AREAS}?new=1&subgraph=billing`);
  await expect(page).not.toHaveURL(/subgraph=/);
  await expect(
    page.getByRole("form", { name: "Ask a question" }),
  ).toBeVisible();
  await expect(control(page)).toHaveCount(0);
  const sent = nextAsk(page);
  await askFrom(page, CUSTOMERS);
  expect((await sent).postDataJSON().scope).toBeUndefined();
  await expect(tagsOf(page, CUSTOMERS)).toHaveText(["All subgraphs"], {
    timeout: 20_000,
  });
  await expect(control(page)).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Search the rest" }),
  ).toHaveCount(0);
});

/** Gives Eve exactly `targets`, through the BFF as Settings › Access does. */
async function grantEve(page: Page, targets: object[]) {
  const res = await page.request.put(`/papi${WS}/access/grants`, {
    data: { principal: { kind: "KIND_USER", id: "usr_eve" }, targets },
    headers: {
      origin: new URL(page.url()).origin,
      "x-helix-csrf": await csrfToken(page),
    },
  });
  expect(res.status(), await res.text()).toBe(200);
}

const STRIPE = { kind: "KIND_CONNECTOR", connectorId: "conn_acme_stripe" },
  GENERAL = { kind: "KIND_DOCUMENT_SET", documentSetId: "set_acme_general" },
  CUSTOMERS_TABLE = {
    kind: "KIND_TABLE",
    connectorId: "conn_acme_stripe",
    table: "customers",
  };

test("a grantee of part of it by source grants is told of no subgraph, in its answers too; one of all of it picks", async ({
  page,
  browser,
}) => {
  await ready(page);
  await page.goto("/");
  await grantEve(page, [CUSTOMERS_TABLE]);
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const eve = await context.newPage();
  await signIn(eve, "eve@example.com");
  await eve.goto(`${AREAS}?new=1&subgraph=billing`);
  // A pick isn't offered: the parameter is dropped. Source grants alone
  // tell it of no subgraph (the backend's granteeVersionSubgraphs), so the
  // version it reads names none and there is no control at all; it asks
  // the version whole, so its answer has no Tags either: they would name
  // the subgraphs it read.
  await expect(eve).not.toHaveURL(/subgraph=/);
  await expect(control(eve)).toHaveCount(0);
  await askFrom(eve, CUSTOMERS);
  await expect(asked(eve, CUSTOMERS).locator(".ak-trace-status")).toContainText(
    "Worked for",
    { timeout: 20_000 },
  );
  await expect(
    asked(eve, CUSTOMERS).getByRole("list", { name: "Subgraphs read" }),
  ).toHaveCount(0);
  await expect(
    asked(eve, CUSTOMERS).getByRole("button", { name: "Search the rest" }),
  ).toHaveCount(0);
  await asked(eve, CUSTOMERS)
    .getByRole("button", { name: "Show the steps" })
    .click();
  await expect(
    asked(eve, CUSTOMERS).getByRole("listitem", { name: /^Step \d+: Opened / }),
  ).toHaveCount(0);

  // Given every source, the version's own subgraphs.
  await grantEve(page, [GENERAL, STRIPE]);
  await eve.goto(`${AREAS}?new=1`);
  await control(eve).click();
  await expect(eve.getByRole("menuitemradio")).toHaveText([
    "Auto",
    "All subgraphs",
    "billing",
    "core",
  ]);
  await context.close();
});

test("Founder's answers show their Tags, and never Search the rest", async ({
  page,
}) => {
  await mock.configure({ askStepMs: 100, subgraphFixture: true });
  await signIn(page);
  const asked = await page.request.post(
    `/papi${WS}/ontologies/ont_acme_areas/questions`,
    {
      data: {
        question: CUSTOMERS,
        clientToken: "founder-tags",
      },
      headers: {
        origin: new URL(page.url()).origin,
        "x-helix-csrf": await csrfToken(page),
      },
    },
  );
  expect(asked.status()).toBe(200);
  const q = (await asked.json()).question;
  // Founder's page shows an Analyst thread read only: no control, and
  // where it read, but no Search the rest (Founder asks again itself).
  await page.goto(`${AREAS}?thread=${q.threadId || q.id}`);
  const article = page.getByRole("article", { name: `Question: ${CUSTOMERS}` });
  await expect(
    article.getByRole("list", { name: "Subgraphs read" }).getByRole("listitem"),
  ).toHaveText(["core"], { timeout: 20_000 });
  await expect(
    page.getByRole("button", { name: "Search the rest" }),
  ).toHaveCount(0);
  await expect(control(page)).toHaveCount(0);
});

test("Founder's inline answer in a chat turn shows its Tags, and no Search the rest", async ({
  page,
}) => {
  await mock.configure({
    askStepMs: 100,
    agentStepMs: 100,
    agentDeltaMs: 10,
    subgraphFixture: true,
  });
  await signIn(page);
  await page.goto(`${AREAS}`);
  const composer = page
    .getByRole("main")
    .getByRole("form", { name: "Message Founder" });
  await composer.getByRole("textbox", { name: "Message" }).fill(CUSTOMERS);
  await composer.getByRole("button", { name: "Send", exact: true }).click();
  const log = page.getByRole("main").getByRole("log", { name: "Conversation" });
  // The answer card in Founder's turn: where it read (core, leaving
  // billing unopened), but no Search the rest (Founder asks again itself).
  const inline = log.locator(".ak-inline");
  await expect(
    inline.getByRole("list", { name: "Subgraphs read" }).getByRole("listitem"),
  ).toHaveText(["core"], { timeout: 20_000 });
  await expect(inline.getByRole("region", { name: "Answer" })).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Search the rest" }),
  ).toHaveCount(0);
  await expect(control(page)).toHaveCount(0);
});
