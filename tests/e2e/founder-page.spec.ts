import type { Page } from "@playwright/test";
import type { FoundryAgentThread, FoundryQuestion } from "@/shared/wfe";
import {
  choose,
  expect,
  loadContracts,
  loadVersion3,
  makeContractsCurrent,
  mock,
  postToWfe,
  signIn,
  startFounderThread,
  test,
  uploadAndLoadContract,
} from "./support/mock";

// Founder's page (/ask, and /, which opens it): Founder full page, in the
// Analyst page's chrome. A new chat asks what the user wants to know, with
// Founder's suggestions under the composer (founder-suggestions.spec.ts),
// the load's competency questions its Questions, which fill it (while the
// ontology has no question, they are one-click asks instead); a
// message is a thread of Founder's, whose answers are the Analyst's, inline.
// New chat at the sidebar's top (and /) always opens a new chat. Its threads
// are the dock's, in the sidebar by recency (the dock goes on from the
// page's), one line each, with a context menu, and with the Analyst's
// threads from before Founder under Settled, read only. How a person keeps
// them (pins, groups, Settled) is threads.spec.ts's. A thread opens to the
// side of the page's own. The page has no dock. On a phone the threads are
// in the drawer. The Load picker's load goes with each message, as does an
// entity's name from its page.

const dockOf = (page: Page) =>
  page.getByRole("complementary", { name: "Founder" });
const composerOf = (page: Page) =>
  page.getByRole("main").getByRole("form", { name: "Message Founder" });
const logOf = (page: Page) =>
  page.getByRole("main").getByRole("log", { name: "Conversation" });
/** The sidebar's threads: Founder's, then the Analyst's. */
const threadsOf = (page: Page) =>
  page
    .getByRole("region", { name: "Threads" })
    .getByRole("navigation", { name: "Threads" });
const HELLO = "What do you want to know about Customer contracts?";
const ANSWERED =
  "That's the answer, from the current load of Customer contracts.";

/** Fast steps for Founder, the Analyst and loads. */
const fast = () =>
  mock.configure({
    agentStepMs: 100,
    agentDeltaMs: 10,
    askStepMs: 100,
    loadStepMs: 100,
  });

/** Sends `text` from Founder's page's composer. */
async function send(page: Page, text: string) {
  const composer = composerOf(page);
  await composer.getByRole("textbox", { name: "Message" }).fill(text);
  await composer.getByRole("button", { name: "Send", exact: true }).click();
  await expect(logOf(page).getByText(text, { exact: true })).toBeVisible();
}

test("opens / on Founder's page, which offers the load's questions, and the thread a message starts is the dock's too", async ({
  page,
}) => {
  await fast();
  await signIn(page);
  // The contract in General gives the Analyst a quoted fact to answer from.
  await uploadAndLoadContract(page);
  // The main page is Founder's, on the ontology last opened.
  await page.goto("/");
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts$/);
  await expect(
    page
      .getByRole("navigation", { name: "Main navigation" })
      .locator('[aria-current="page"]'),
  ).toHaveCount(0);
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  // A new chat: an empty composer that sends this page, and, while the
  // ontology has no question, the load's version's competency questions as
  // one-click asks, in place of the suggestions' Questions tab (which
  // founder-suggestions.spec.ts fills the composer from).
  const composer = composerOf(page),
    box = composer.getByRole("textbox", { name: "Message" });
  await expect(box).toHaveValue("");
  await expect(
    composer.getByText("Looking at: Customer contracts", { exact: true }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("group", { name: "Suggested questions" })
      .getByRole("button"),
  ).toHaveText([
    "Which customers are under contract, and which contracts are they signed with?",
    "What is each customer under contract billed?",
  ]);
  const kinds = page.getByRole("tablist", { name: "Suggestions" });
  await expect(
    kinds.getByRole("tab", { name: "Dashboards", exact: true }),
  ).toBeVisible();
  await expect(
    kinds.getByRole("tab", { name: "Questions", exact: true }),
  ).toHaveCount(0);
  await expect(page.getByRole("link", { name: "New chat" })).toHaveAttribute(
    "aria-current",
    "page",
  );

  // Send starts a thread.
  const question = "What is each customer under contract billed?";
  await box.fill(question);
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts$/);
  await composer.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?chat=thr_\w+$/);
  const log = logOf(page);
  await expect(log.getByText(question, { exact: true })).toBeVisible();

  // Founder asks the Analyst, whose answer shows inline.
  await expect(log.getByText(ANSWERED)).toBeVisible({ timeout: 20_000 });
  await expect(
    log
      .getByRole("article", { name: `Question: ${question}` })
      .getByRole("region", { name: "Answer" }),
  ).toBeVisible();
  // The bar holds the thread's title, written once its first turn ended
  // (the mock's: the message's first 6 words); the sidebar lists it, open.
  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "What is each customer under contract",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    threadsOf(page)
      .getByRole("list", { name: "Threads" })
      .getByRole("link", { name: /^What is each customer under contract/ }),
  ).toHaveAttribute("aria-current", "page");
  // The conversation followed its end, the reply's composer pinned at the
  // window's foot.
  const reply = composerOf(page);
  await expect(reply.getByRole("textbox", { name: "Message" })).toHaveAttribute(
    "placeholder",
    "Reply to Founder…",
  );
  await expect
    .poll(() =>
      log.evaluate((el) => el.scrollHeight - el.scrollTop - el.clientHeight),
    )
    .toBeLessThan(48);
  const foot = (await reply.boundingBox())!;
  expect(foot.y + foot.height).toBeGreaterThan(900 - 120);
  expect(foot.y + foot.height).toBeLessThanOrEqual(900);

  // Elsewhere, the dock holds the same thread, by its written title.
  const title = "What is each customer under contract";
  await page.goto("/dashboards");
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  const dock = dockOf(page),
    menu = dock.getByRole("button", { name: /^Threads:/ });
  await expect(menu).toHaveText(title);
  await expect(
    dock.getByRole("log", { name: "Conversation" }).getByText(ANSWERED),
  ).toBeVisible();
  await menu.click();
  await expect(
    page.getByRole("menuitemradio", { name: title }),
  ).toHaveAttribute("aria-checked", "true");
});

test("takes the focus as it arrives only while nothing has it, so what the reader focused while it loaded keeps it", async ({
  page,
}) => {
  await signIn(page);
  // The page waits for its ontology: held, it arrives after the reader has
  // moved on.
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve)),
    ontology = (url: URL) =>
      url.pathname.endsWith("/foundry/ontologies/ont_acme_contracts");
  await page.route(ontology, async (route) => {
    await held;
    await route.continue();
  });
  await page.goto("/ask/ont_acme_contracts");
  const handle = page.getByRole("separator", { name: "Resize sidebar" }),
    box = composerOf(page).getByRole("textbox", { name: "Message" });
  await handle.focus();
  release();
  await expect(box).toBeVisible();
  await expect(handle).toBeFocused();
  // The keys still move the handle, after the composer's later frame.
  await page.keyboard.press("ArrowRight");
  await expect(handle).toHaveAttribute("aria-valuenow", "304");
  await page.keyboard.press("ArrowLeft");
  await expect(handle).toHaveAttribute("aria-valuenow", "288");
  await expect(box).not.toBeFocused();

  // With nothing focused, it opens ready to write.
  await page.unroute(ontology);
  await page.reload();
  await expect(box).toBeFocused();
});

test("keeps the Questions tab for a member who can't ask about the load in one click", async ({
  page,
}) => {
  await fast();
  await signIn(page);
  await loadContracts(page);
  // A member who can't read the database's project gets the ontology
  // without its database: no one-click asks. The mock refuses this member
  // the question list, which already keeps the tab; the stub stands in for
  // a WFE that lists no question for them, so only the read access decides.
  await mock.configure({ ontologyDatabaseHidden: true });
  await listQuestions(page, []);
  await page.goto("/ask/ont_acme_contracts");
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  const kinds = page.getByRole("tablist", { name: "Suggestions" });
  await expect(
    kinds.getByRole("tab", { name: "Questions", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("group", { name: "Suggested questions" }),
  ).toHaveCount(0);
});

test("opens a thread started in the dock, and shows no dock of its own", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, agentDeltaMs: 10 });
  await signIn(page);
  await page.goto("/dashboards");
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  const dock = dockOf(page);
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  const answer = /^This workspace has \d+ ontologies: /;
  await expect(dock.getByText(answer)).toBeVisible({ timeout: 20_000 });
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await page.keyboard.press("ControlOrMeta+k");
  await palette.getByRole("combobox").fill("founder");
  await expect(
    palette.getByRole("option", { name: /Close Founder/ }),
  ).toBeVisible();
  await page.keyboard.press("Escape");

  // New chat opens a new chat, never the dock's thread, which the sidebar
  // lists and opens.
  await page.getByRole("link", { name: "New chat" }).click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?new=1$/);
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  await expect(page.getByRole("link", { name: "New chat" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  const link = threadsOf(page).getByRole("link", {
    name: /^What ontologies do I have/,
  });
  await expect(link).not.toHaveAttribute("aria-current");
  await link.click();
  await expect(logOf(page).getByText(answer)).toBeVisible();
  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "What ontologies do I have",
      exact: true,
    }),
  ).toBeVisible();
  await expect(link).toHaveAttribute("aria-current", "page");

  // The page is Founder: no dock, nor a way to open one.
  await expect(dockOf(page)).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Founder side chat", exact: true }),
  ).toHaveCount(0);
  await page.keyboard.press("ControlOrMeta+j");
  await expect(dockOf(page)).toHaveCount(0);
  await page.keyboard.press("ControlOrMeta+k");
  await palette.getByRole("combobox").fill("founder");
  await expect(
    palette.getByRole("option", { name: /(Open|Close) Founder/ }),
  ).toHaveCount(0);
  await page.keyboard.press("Escape");

  // Its link names it, and /ask keeps that as it opens the ontology.
  const href = (await link.getAttribute("href"))!;
  expect(href).toMatch(/^\/ask\/ont_acme_contracts\?chat=thr_\w+$/);
  const id = new URLSearchParams(href.split("?")[1]).get("chat")!;
  await page.goto(`/ask?chat=${id}`);
  await expect(page).toHaveURL(
    new RegExp(`/ask/ont_acme_contracts\\?chat=${id}$`),
  );
  await expect(logOf(page).getByText(answer)).toBeVisible();

  // Back on another page, the dock is open again.
  await page.goto("/dashboards");
  await expect(dockOf(page).getByText(answer)).toBeVisible();
});

test("opens an Analyst thread from before Founder read only, from the sidebar", async ({
  page,
}) => {
  await fast();
  await signIn(page);
  await uploadAndLoadContract(page);
  const question = "How are the invoices doing?";
  await postToWfe(
    page,
    "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts/questions",
    { question, clientToken: "e2e-analyst-thread" },
  );
  await page.goto("/ask/ont_acme_contracts");
  // Under Founder's threads, in Settled's Earlier questions: Settled opens
  // to show them.
  const settled = threadsOf(page).getByRole("button", { name: /^Settled/ });
  await expect(settled).toHaveAttribute("aria-expanded", "false");
  await expect(settled).toHaveText("Settled1");
  await settled.click();
  const link = threadsOf(page)
    .getByRole("list", { name: "Earlier questions" })
    .getByRole("link", { name: /^How are the invoices doing\?/ });
  await link.click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?thread=q_\w+$/);
  await expect(link).toHaveAttribute("aria-current", "page");

  // Its answer as the Analyst gave it: citations, charts and tables, each
  // of which can go on a dashboard.
  const main = page.getByRole("main");
  await expect(
    main.getByRole("heading", { level: 1, name: question }),
  ).toBeVisible();
  await expect(main.locator(".ak-bar .hf-tag")).toHaveText("Earlier question");
  const answer = main
    .getByRole("article", { name: `Question: ${question}` })
    .getByRole("region", { name: "Answer" });
  const byStatus = answer.getByRole("figure", { name: "Invoices by status" });
  await expect(byStatus).toBeVisible({ timeout: 15_000 });
  await expect(
    byStatus.getByRole("button", { name: "Add to dashboard" }),
  ).toBeVisible();
  const sources = answer.getByRole("list", { name: "Sources" });
  await expect(sources.getByRole("listitem").first()).toBeVisible();

  // Read only: no composer, but the way on to Founder.
  await expect(composerOf(page)).toHaveCount(0);
  await expect(main.getByRole("form", { name: "Ask a follow-up" })).toHaveCount(
    0,
  );
  await expect(main).toContainText(
    "This earlier question is read only. Ask Founder to go on.",
  );
  await main.getByRole("link", { name: "New chat" }).click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?new=1$/);
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  await expect(composerOf(page)).toBeVisible();
});

test("sends the load the picker chose with each message", async ({ page }) => {
  await fast();
  await signIn(page);
  await makeContractsCurrent(page);
  const first = await loadVersion3(page);
  await loadVersion3(page);
  await page.goto("/ask/ont_acme_contracts?new=1");
  const composer = composerOf(page),
    picker = page.getByRole("combobox", { name: "Load", exact: true });
  await expect(picker).toHaveText("Current · v3");
  await expect(
    composer.getByText("Looking at: Customer contracts", { exact: true }),
  ).toBeVisible();
  // The older load, in the URL and in what the composer sends.
  await choose(picker, /^v3 · /);
  await expect(page).toHaveURL(new RegExp(`[?&]load=${first}(&|$)`));
  await expect(
    composer.getByText("Looking at: Customer contracts / v3 load", {
      exact: true,
    }),
  ).toBeVisible();
  const sent = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith("/foundry/agent/turns"),
  );
  await send(page, "What ontologies do I have?");
  expect((await sent).postDataJSON().pageContext).toEqual({
    ontologyId: "ont_acme_contracts",
    loadId: first,
    // Every turn carries the browser's time zone.
    timeZone: await page.evaluate(
      () => Intl.DateTimeFormat().resolvedOptions().timeZone,
    ),
  });
  // The thread keeps it.
  await expect(page).toHaveURL(new RegExp(`\\?load=${first}&chat=thr_\\w+$`));
  await expect(picker).toHaveText(/^v3 · /);
});

test("asks about an entity from its page, in a new chat that names it", async ({
  page,
}) => {
  await fast();
  await signIn(page);
  await uploadAndLoadContract(page);
  await page.goto(
    `/explore/ont_acme_contracts/entities/${Buffer.from("Customer\0k:cus_GLOBEX01").toString("base64url")}`,
  );
  await expect(
    page.getByRole("heading", { level: 1, name: "Globex Corporation" }),
  ).toBeVisible();
  await page.getByRole("link", { name: "Ask about this" }).click();
  await expect(page).toHaveURL(
    /\/ask\/ont_acme_contracts\?about=Globex\+Corporation&new=1$/,
  );
  // Its message starts with the entity's name.
  const box = composerOf(page).getByRole("textbox", { name: "Message" });
  await expect(box).toHaveValue("About Globex Corporation: ");
  await box.press("End");
  await page.keyboard.type("which invoices did they get?");
  const text = "About Globex Corporation: which invoices did they get?";
  await composerOf(page)
    .getByRole("button", { name: "Send", exact: true })
    .click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?chat=thr_\w+$/);
  await expect(
    logOf(page)
      .getByRole("article", { name: `Question: ${text}` })
      .getByRole("region", { name: "Answer" }),
  ).toBeVisible({ timeout: 20_000 });
});

test("says why the Analyst refused a question, in Founder's words", async ({
  page,
}) => {
  await fast();
  await mock.configure({ askSpentUsdMicros: 29_600_000 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await page.goto("/ask/ont_acme_contracts");
  await send(page, "Which customers signed it?");
  await expect(
    logOf(page).getByText(
      "This workspace has used the month's budget for questions of the data: that limit is on questions, not on me. It starts again next month.",
    ),
  ).toBeVisible({ timeout: 20_000 });
});

/** Founder's threads the list answers with, for layout. */
async function listThreads(page: Page, threads: FoundryAgentThread[]) {
  await page.route(
    (url) => url.pathname.endsWith("/foundry/agent/threads"),
    (route) =>
      route.request().method() === "GET"
        ? route.fulfill({ json: { threads } })
        : route.fallback(),
  );
}
/** The Analyst's questions the list answers with, for layout. */
async function listQuestions(page: Page, questions: FoundryQuestion[]) {
  await page.route(
    (url) =>
      url.pathname.endsWith("/ontologies/ont_acme_contracts/questions") &&
      !url.searchParams.has("threadId"),
    (route) =>
      route.fulfill({
        json: {
          questions,
          budget: {
            monthlyUsdMicros: "30000000",
            spentUsdMicros: "280000",
            reservedUsdMicros: "0",
            questionUsdMicros: "500000",
          },
        },
      }),
  );
}
const day = 86_400_000;
/** Local midnight `days` days back. */
const midnight = (days: number) => {
  const d = new Date();
  return new Date(d.getFullYear(), d.getMonth(), d.getDate() - days);
};
const chat = (id: string, title: string, at: Date): FoundryAgentThread => ({
  id,
  title,
  createdAt: at.toISOString(),
  updatedAt: at.toISOString(),
});

test("lists Founder's threads by recency, those idle past a day and the Analyst's under Settled", async ({
  page,
}) => {
  await listThreads(page, [
    chat("thr_now", "Who signed the services agreement?", new Date()),
    chat(
      "thr_hours",
      "Which customers renew next?",
      new Date(Date.now() - 3 * 3_600_000),
    ),
    chat(
      "thr_week",
      "Which invoices bill no customer under contract?",
      new Date(midnight(3).getTime() + day / 2),
    ),
    chat(
      "thr_old",
      "What did Globex sign last year?",
      new Date(midnight(30).getTime() + day / 2),
    ),
    chat("thr_blank", "", new Date(midnight(40).getTime() + day / 2)),
  ]);
  await listQuestions(page, [
    {
      id: "q_old",
      threadId: "q_old",
      question: "Who renewed last quarter?",
      status: "answered",
      createdAt: new Date().toISOString(),
    },
  ]);
  await signIn(page);
  await page.goto("/ask/ont_acme_contracts");
  const threads = threadsOf(page);
  // No groups by date: the recent ones, newest first, with how long ago.
  await expect(threads.getByRole("heading", { level: 2 })).toHaveCount(0);
  await expect(
    threads.getByRole("list", { name: "Threads" }).getByRole("link"),
  ).toHaveText([
    "Who signed the services agreement?now",
    "Which customers renew next?3h",
  ]);
  // Untouched for over a day (the setting none was chosen of), they are
  // Settled, closed until opened, with the Analyst's earlier questions.
  const settled = threads.getByRole("button", { name: /^Settled/ });
  await expect(settled).toHaveText("Settled4");
  await expect(settled).toHaveAttribute("aria-expanded", "false");
  await expect(
    threads.getByRole("list", { name: "Settled threads" }),
  ).toHaveCount(0);
  await settled.click();
  await expect(settled).toHaveAttribute("aria-expanded", "true");
  // From four weeks, the day it last changed, as the kit's formatDate
  // writes it ("Nov 21", with the year when it isn't this one's).
  await expect(
    threads.getByRole("list", { name: "Settled threads" }).getByRole("link"),
  ).toHaveText([
    /^Which invoices bill no customer under contract\?\dd$/,
    /^What did Globex sign last year\?[A-Z][a-z]{2} \d{1,2}(, \d{4})?$/,
    /^Untitled[A-Z][a-z]{2} \d{1,2}(, \d{4})?$/,
  ]);
  await expect(
    threads.getByRole("list", { name: "Earlier questions" }).getByRole("link"),
  ).toHaveText(["Who renewed last quarter?now"]);
  // This browser keeps it open.
  await page.reload();
  await expect(settled).toHaveAttribute("aria-expanded", "true");
  // Each opens on Founder's page: a chat, or the Analyst's thread.
  await expect(
    threads.getByRole("link", { name: /^Who signed the services/ }),
  ).toHaveAttribute("href", "/ask/ont_acme_contracts?chat=thr_now");
  await expect(
    threads.getByRole("link", { name: /^Who renewed last quarter/ }),
  ).toHaveAttribute("href", "/ask/ont_acme_contracts?thread=q_old");
  // A new chat is the page.
  await expect(page.getByRole("link", { name: "New chat" })).toHaveAttribute(
    "aria-current",
    "page",
  );
});

test("on a phone, opens a new chat, with Founder's threads in the drawer", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, agentDeltaMs: 10 });
  await signIn(page);
  await startFounderThread(page, "What ontologies do I have?");
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/ask/ont_acme_contracts");
  // No sidebar beside the page, and no dock: a new chat, as on any screen.
  const main = page.getByRole("main");
  await expect(page.getByRole("region", { name: "Threads" })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Founder side chat", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  await expect(composerOf(page)).toBeVisible();
  await expect(main.getByRole("button", { name: "Threads" })).toHaveCount(0);

  // The drawer holds the sidebar, the threads under its sections; choosing
  // a thread closes it and opens the thread.
  await page.getByRole("button", { name: "Open navigation" }).click();
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  const sections = drawer.getByRole("navigation", { name: "Main navigation" });
  await expect(sections.getByRole("link")).toHaveCount(4);
  const newChat = drawer.getByRole("link", { name: "New chat" });
  await expect(newChat).toHaveAttribute("aria-current", "page");
  const threads = drawer.getByRole("region", { name: "Threads" });
  await expect(
    threads.getByRole("list", { name: "Threads" }).getByRole("link"),
  ).toHaveText([/^What ontologies do I have/]);
  await threads
    .getByRole("link", { name: /^What ontologies do I have/ })
    .click();
  await expect(drawer).toHaveCount(0);
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?chat=thr_\w+$/);
  await expect(
    logOf(page).getByText(/^This workspace has \d+ ontologies: /),
  ).toBeVisible({ timeout: 20_000 });
  // With no way back but the drawer's: New chat there is a new chat again.
  await expect(main.getByRole("button", { name: "Threads" })).toHaveCount(0);
  await page.getByRole("button", { name: "Open navigation" }).click();
  await newChat.click();
  await expect(drawer).toHaveCount(0);
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
});

test("on a phone, says why Founder's threads couldn't be read, in the drawer", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  let failing = true;
  await page.route(
    (url) => url.pathname.endsWith("/foundry/agent/threads"),
    (route) =>
      failing && route.request().method() === "GET"
        ? route.fulfill({
            status: 503,
            json: { code: 14, message: "the threads are unavailable" },
          })
        : route.continue(),
  );
  await signIn(page);
  await page.goto("/ask/ont_acme_contracts");
  // The new chat doesn't wait on them.
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  await expect(composerOf(page)).toBeVisible();
  await page.getByRole("button", { name: "Open navigation" }).click();
  const threads = page
    .getByRole("dialog", { name: "Navigation" })
    .getByRole("navigation", { name: "Threads" });
  await expect(threads.getByRole("alert")).toContainText(
    "Couldn’t read the threads. The threads are unavailable.",
    { timeout: 15_000 },
  );
  // Read again, there are none to list.
  failing = false;
  await threads.getByRole("button", { name: "Retry" }).click();
  await expect(threads).toContainText(
    "Nothing asked yet. Your chats with Founder stay here.",
  );
});

test("an answer on Founder's page: the question as its heading in a bubble, Working with its steps, then its sources as cards and chips, Copy and its time", async ({
  page,
}) => {
  await mock.configure({
    agentStepMs: 800,
    agentDeltaMs: 10,
    askStepMs: 100,
    loadStepMs: 100,
  });
  await signIn(page);
  await loadContracts(page);
  await page.goto("/ask/ont_acme_contracts?new=1");
  // The composer's strip says what Founder looks at and the model it runs
  // on, which opens the models it may pick.
  const composer = composerOf(page);
  await expect(
    composer.getByText(/^Looking at: Customer contracts/),
  ).toBeVisible();
  await expect(
    composer.getByRole("button", { name: /^Model: claude-sonnet-5-5\. / }),
  ).toBeVisible();

  const text = "Which customers have unpaid or overdue invoices?";
  await send(page, text);
  const log = logOf(page);
  // What was asked: a heading, as a bubble on the right of the log.
  const asked = log.getByRole("heading", {
    level: 3,
    name: `You asked: ${text}`,
  });
  await expect(asked).toBeVisible();
  const [bubble, room] = await Promise.all([
    asked.boundingBox(),
    log.boundingBox(),
  ]);
  expect(bubble!.x + bubble!.width).toBeGreaterThan(
    room!.x + room!.width / 2 + bubble!.width / 2 - 1,
  );
  // While it runs: Working, the time since it started, and its steps on a
  // rail in words from their inputs.
  const head = log.locator("p.ag-work-head");
  await expect(head.getByRole("status")).toHaveText("Working");
  await expect(head).toHaveText(/^Working\s*\d+s$/);
  await expect(log.getByText(/^List(ing|ed) the ontologies$/)).toBeVisible();

  await expect(log.getByText(ANSWERED)).toBeVisible({ timeout: 30_000 });
  // Ended, the steps close to how long it worked.
  await expect(
    log.getByRole("status").filter({ hasText: /^Working/ }),
  ).toHaveCount(0);
  const work = log.getByRole("group", { name: "Founder’s steps" });
  await expect(work.locator("summary").first()).toHaveText(
    /^Worked for \d+s · \d+ steps$/,
  );
  // The answer: its sources as cards, chips named by source, and no
  // heading of its own.
  const answer = log
    .getByRole("article", { name: `Question: ${text}` })
    .getByRole("region", { name: "Answer" });
  const cards = answer.getByRole("list", { name: "Sources" });
  await expect(
    cards.getByRole("link", { name: "Source 3: Customer Globex Corporation" }),
  ).toBeVisible();
  await expect(answer.getByText("Answer", { exact: true })).toHaveCount(0);
  const chip = answer.getByRole("button", {
    name: "Cited 3: Customer Globex Corporation",
  });
  await expect(chip).toHaveText("Customer");
  await chip.click();
  await answer.getByRole("menuitem", { name: /Globex Corporation/ }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Globex Corporation" }),
  ).toBeVisible();
  await page.goBack();
  // The turn's footer: Copy, and how long it took.
  await expect(
    log.getByRole("button", { name: "Copy Founder’s reply" }),
  ).toBeVisible();
  await expect(
    log.getByText(/^Answered in \d+(\.\d)?s|^Answered in \d+m/),
  ).toBeVisible();
});

test("marks a live thread Working in place of its time", async ({ page }) => {
  await listThreads(page, [
    // Newest first: the live one a second after the other.
    { ...chat("thr_live", "Who signed?", new Date()), live: true },
    chat("thr_idle", "What did Globex sign?", new Date(Date.now() - 1000)),
  ]);
  await signIn(page);
  await page.goto("/ask/ont_acme_contracts");
  const today = threadsOf(page).getByRole("list", { name: "Threads" });
  await expect(today.getByRole("link")).toHaveText([
    "Who signed?",
    "What did Globex sign?now",
  ]);
  await expect(
    today
      .getByRole("link", { name: /^Who signed\?/ })
      .getByRole("img", { name: "Working" }),
  ).toBeVisible();
  await expect(
    today
      .getByRole("link", { name: /^What did Globex/ })
      .getByRole("img", { name: "Working" }),
  ).toHaveCount(0);
});

test("a thread's context menu opens it, to the side, in a tab, copies its link and deletes it", async ({
  page,
  context,
}) => {
  await mock.configure({ agentStepMs: 100, agentDeltaMs: 10 });
  await signIn(page);
  const first = await startFounderThread(page, "What ontologies do I have?");
  const second = await startFounderThread(page, "Which loads are current?");
  await page.goto(`/ask/ont_acme_contracts?chat=${first}`);
  const today = threadsOf(page).getByRole("list", { name: "Threads" }),
    row = (name: RegExp) => today.getByRole("link", { name });
  const menu = page.getByRole("menu", { name: /^Thread: / });
  // The thread is read and its composer focused before the menu takes the
  // focus.
  await expect(
    logOf(page).getByText("What ontologies do I have?", { exact: true }),
  ).toBeVisible();
  await expect(
    composerOf(page).getByRole("textbox", { name: "Message" }),
  ).toBeFocused();

  // A right-click opens it, its first item focused; Escape closes it and
  // gives the focus back to the row. Pin, Settle and the groups to move it
  // to are threads.spec.ts's.
  await row(/^Which loads are current/).click({ button: "right" });
  await expect(menu.getByRole("menuitem")).toHaveText([
    "Open",
    "Open to the side",
    "Open in new browser tab",
    "Copy link",
    "Pin",
    "Settle",
    "New group…",
    "Delete",
  ]);
  await expect(
    menu.getByRole("menuitem", { name: "Open", exact: true }),
  ).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(
    menu.getByRole("menuitem", { name: "Open to the side" }),
  ).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(row(/^Which loads are current/)).toBeFocused();

  // Shift+F10 opens it from the keyboard too. Its own thread opens to no
  // side; a new tab and its link name the thread alone.
  await row(/^What ontologies do I have/).focus();
  await page.keyboard.press("Shift+F10");
  await expect(
    menu.getByRole("menuitem", { name: "Open to the side" }),
  ).toHaveAttribute("aria-disabled", "true");
  await expect(
    menu.getByRole("menuitem", { name: "Open in new browser tab" }),
  ).toHaveAttribute("href", `/ask/ont_acme_contracts?chat=${first}`);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await menu.getByRole("menuitem", { name: "Copy link" }).click();
  await expect(page.getByText("Copied the link")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
    `${new URL(page.url()).origin}/ask/ont_acme_contracts?chat=${first}`,
  );

  // Open to the side: two chats side by side, each with its composer, the
  // side one under its title with Close; both marked in the sidebar.
  await row(/^Which loads are current/).click({ button: "right" });
  await menu.getByRole("menuitem", { name: "Open to the side" }).click();
  await expect(page).toHaveURL(
    new RegExp(`/ask/ont_acme_contracts\\?chat=${first}&side=${second}$`),
  );
  const side = page.getByRole("region", { name: "Side chat" });
  await expect(
    side.getByRole("heading", { level: 2, name: /^Which loads are current/ }),
  ).toBeVisible();
  await expect(page.getByRole("form", { name: "Message Founder" })).toHaveCount(
    2,
  );
  await expect(
    side
      .getByRole("log", { name: "Conversation" })
      .getByText("Which loads are current?", { exact: true }),
  ).toBeVisible();
  await expect(row(/^What ontologies do I have/)).toHaveAttribute(
    "aria-current",
    "page",
  );
  await expect(row(/^Which loads are current/)).toHaveClass(/is-side/);
  await expect(row(/^Which loads are current/)).toHaveAccessibleName(
    /, open to the side/,
  );

  // Under 1100px the main pane alone.
  await page.setViewportSize({ width: 1000, height: 900 });
  await expect(side).toHaveCount(0);
  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(side).toBeVisible();

  // Opening a thread replaces the main pane and keeps the side; a new chat
  // too.
  await row(/^What ontologies do I have/).click({ button: "right" });
  await menu.getByRole("menuitem", { name: "Open", exact: true }).click();
  await expect(side).toBeVisible();
  await page.getByRole("link", { name: "New chat" }).click();
  await expect(page).toHaveURL(
    new RegExp(`/ask/ont_acme_contracts\\?side=${second}&new=1$`),
  );
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  await expect(side).toBeVisible();
  // Opening the side's own thread moves it to the main pane.
  await row(/^Which loads are current/).click();
  await expect(page).toHaveURL(
    new RegExp(`/ask/ont_acme_contracts\\?chat=${second}$`),
  );
  await expect(side).toHaveCount(0);

  // Close drops the side pane.
  await page.goto(`/ask/ont_acme_contracts?chat=${first}&side=${second}`);
  await side.getByRole("button", { name: "Close the side chat" }).click();
  await expect(page).toHaveURL(
    new RegExp(`/ask/ont_acme_contracts\\?chat=${first}$`),
  );

  // Delete asks first; the thread goes, and the page open on it starts a
  // new chat.
  await row(/^What ontologies do I have/).click({ button: "right" });
  await menu.getByRole("menuitem", { name: "Delete" }).click();
  const confirm = page.getByRole("dialog", {
    name: /^Delete “What ontologies do I have/,
  });
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect(row(/^What ontologies do I have/)).toBeVisible();
  await row(/^What ontologies do I have/).click({ button: "right" });
  await menu.getByRole("menuitem", { name: "Delete" }).click();
  await confirm.getByRole("button", { name: "Delete thread" }).click();
  await expect(row(/^What ontologies do I have/)).toHaveCount(0);
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?new=1$/);
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
});

test("queues messages while Founder works: edits and removes them in place, runs the next once the live turn ends, and keeps a sixth in the box", async ({
  page,
}) => {
  // A slow turn to queue behind; what is queued runs fast.
  await mock.configure({ agentStepMs: 5000, agentDeltaMs: 10 });
  await signIn(page);
  await page.goto("/ask/ont_acme_contracts");
  await send(page, "What ontologies do I have?");
  await mock.configure({ agentStepMs: 100, agentDeltaMs: 10 });
  const composer = composerOf(page),
    box = composer.getByRole("textbox", { name: "Message" }),
    queue = composer.getByRole("list", { name: "Queued messages" }),
    rows = queue.getByRole("listitem");
  // Stop and Send side by side: Send queues.
  await expect(composer.getByRole("button", { name: "Stop" })).toBeVisible();
  await expect(box).toHaveAttribute("placeholder", "Queue a message…");
  for (const text of ["First", "Second", "Third", "Fourth", "Fifth"]) {
    await box.fill(text);
    await box.press("Enter");
    // In the queue at once, the box free again.
    await expect(box).toHaveValue("");
    await expect(queue).toContainText(text);
  }
  await expect(rows).toHaveText([
    "Queued · 1 First",
    "Queued · 2 Second",
    "Queued · 3 Third",
    "Queued · 4 Fourth",
    "Queued · 5 Fifth",
  ]);
  // Held, they aren't in the conversation.
  await expect(logOf(page).getByText("First", { exact: true })).toHaveCount(0);
  // A sixth can't wait: it stays in the box, saying why.
  await box.fill("Sixth");
  await box.press("Enter");
  await expect(
    composer.getByText(
      "Up to 5 messages can wait; remove one or wait for Founder.",
    ),
  ).toBeVisible();
  await expect(box).toHaveValue("Sixth");
  await expect(rows).toHaveCount(5);
  // Remove takes one out.
  for (const text of ["Second", "Third", "Fourth", "Fifth"])
    await rows
      .filter({ hasText: text })
      .getByRole("button", { name: "Remove queued message" })
      .click();
  await expect(rows).toHaveText(["Queued · 1 First"]);
  // Edit in place: Escape keeps the text, Enter saves.
  await rows.getByRole("button", { name: "Edit queued message" }).click();
  const field = queue.getByRole("textbox", { name: "Queued message" });
  await expect(field).toBeFocused();
  await field.fill("Not this");
  await field.press("Escape");
  await expect(rows).toHaveText(["Queued · 1 First"]);
  await rows.getByRole("button", { name: "Edit queued message" }).click();
  await field.fill("Which one was loaded last?");
  await field.press("Enter");
  await expect(rows).toHaveText(["Queued · 1 Which one was loaded last?"]);
  // The live turn stops; the queued message runs after it, in the
  // conversation, and the removed ones never show.
  await composer.getByRole("button", { name: "Stop" }).click();
  await expect(logOf(page).getByText("Stopped.")).toBeVisible();
  await expect(queue).toHaveCount(0);
  await expect(
    logOf(page).getByText("Which one was loaded last?", { exact: true }),
  ).toBeVisible();
  await expect(logOf(page).getByText("Second", { exact: true })).toHaveCount(0);
  await expect(composer.getByRole("button", { name: "Stop" })).toHaveCount(0, {
    timeout: 15_000,
  });
  await expect(box).not.toHaveAttribute("placeholder", "Queue a message…");
});

test("says a queued message already started when it starts while it is edited", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 5000, agentDeltaMs: 10 });
  await signIn(page);
  await page.goto("/ask/ont_acme_contracts");
  await send(page, "What ontologies do I have?");
  await mock.configure({ agentStepMs: 100, agentDeltaMs: 10 });
  const composer = composerOf(page),
    box = composer.getByRole("textbox", { name: "Message" }),
    rows = composer
      .getByRole("list", { name: "Queued messages" })
      .getByRole("listitem"),
    field = composer.getByRole("textbox", { name: "Queued message" }),
    toast = page
      .locator(".hf-toast:not([aria-hidden])")
      .filter({ hasText: "already started" });
  for (const text of ["And Globex?", "And Initech?"]) {
    await box.fill(text);
    await box.press("Enter");
    await expect(rows.filter({ hasText: text })).toHaveCount(1);
  }
  // The WFE refuses the edit of one that no longer waits.
  await page.route("**/papi/**/turns/*:edit", (route) =>
    route.fulfill({
      status: 400,
      contentType: "application/json",
      body: JSON.stringify({
        code: 9,
        message: "the message is queued, no longer waiting: it can't be edited",
        details: [
          {
            "@type": "type.googleapis.com/google.rpc.ErrorInfo",
            reason: "FOUNDRY_AGENT_TURN_NOT_HELD",
          },
        ],
      }),
    }),
  );
  await rows
    .filter({ hasText: "And Initech?" })
    .getByRole("button", { name: "Edit queued message" })
    .click();
  await field.fill("And Umbrella?");
  await field.press("Enter");
  await expect(toast).toHaveText("That message already started");
  await expect(field).toHaveCount(0);
  await expect(box).toBeFocused();
  await toast.getByRole("button", { name: "Dismiss" }).click();
  // One the WFE takes while its text is open leaves the queue for the
  // conversation, saying so.
  await rows
    .filter({ hasText: "And Globex?" })
    .getByRole("button", { name: "Edit queued message" })
    .click();
  await expect(field).toBeFocused();
  await composer.getByRole("button", { name: "Stop" }).click();
  await expect(toast).toHaveText("That message already started");
  await expect(field).toHaveCount(0);
  await expect(
    logOf(page).getByText("And Globex?", { exact: true }),
  ).toBeVisible();
  await expect(rows).toHaveText(["Queued · 1 And Initech?"]);
});

test("picks the model and effort a message runs on: the thread keeps it, its continuation runs on it, and a new chat starts from it", async ({
  page,
}) => {
  await fast();
  await signIn(page);
  await loadContracts(page);
  await page.goto("/ask/ont_acme_contracts?new=1");
  const composer = composerOf(page);
  const chip = composer.getByRole("button", { name: /^Model: / });
  await expect(chip).toHaveAccessibleName(
    "Model: claude-sonnet-5-5. Choose the model Founder runs on",
  );
  // The menu: the models, each priced next to the default, then Claude's
  // efforts (Sonnet 5.5 at low by default), then Settings › AI models for an owner.
  await chip.click();
  const menu = page.getByRole("menu", { name: /^Model: / });
  await expect(
    menu.getByRole("menuitemradio", { name: /claude-sonnet-5-5/ }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(
    menu.getByRole("menuitemradio", { name: /claude-opus-5-5/ }),
  ).toContainText("2× cost");
  await expect(
    menu.getByRole("menuitemradio", { name: /^Low/ }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(menu.getByRole("menuitemradio", { name: /^Off/ })).toHaveCount(
    0,
  );
  await expect(
    menu.getByRole("menuitem", { name: "AI settings" }),
  ).toHaveAttribute("href", "/settings/ai");
  await menu.getByRole("menuitemradio", { name: /claude-opus-5-5/ }).click();
  await expect(menu).toHaveCount(0);
  await expect(chip).toBeFocused();
  // The keyboard picks too: High is the item above AI settings, the last.
  await page.keyboard.press("Enter");
  await expect(
    menu.getByRole("menuitemradio", { name: /claude-opus-5-5/ }),
  ).toHaveAttribute("aria-checked", "true");
  await page.keyboard.press("End");
  await page.keyboard.press("ArrowUp");
  await expect(
    menu.getByRole("menuitemradio", { name: /^High/ }),
  ).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(chip).toHaveAccessibleName(
    "Model: claude-opus-5-5, High effort. Choose the model Founder runs on",
  );

  await send(page, "Load Customer contracts");
  const log = logOf(page);
  const pick = log.getByText("On claude-opus-5-5 · High effort", {
    exact: true,
  });
  await expect(pick).toHaveCount(1);
  // The card's run goes on in a continuation, on the same pick.
  const card = log.getByRole("region", {
    name: "Action: Load v3 of “Customer contracts”",
  });
  await card.getByRole("button", { name: "Load", exact: true }).click();
  await expect(log.getByText(/You ran this action: it started/)).toBeVisible();
  await expect(pick).toHaveCount(2);

  // The thread keeps it, read again.
  await page.reload();
  await expect(
    composerOf(page).getByRole("button", { name: /^Model: / }),
  ).toHaveAccessibleName(
    "Model: claude-opus-5-5, High effort. Choose the model Founder runs on",
  );
  // A new chat starts from the workspace's last pick, kept in this browser.
  await page.getByRole("link", { name: "New chat" }).click();
  await expect(
    composerOf(page).getByRole("button", { name: /^Model: / }),
  ).toHaveAccessibleName(
    "Model: claude-opus-5-5, High effort. Choose the model Founder runs on",
  );
});

test("sizes the side chat by the line between the two, each chat keeping its least width", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, agentDeltaMs: 10 });
  await page.setViewportSize({ width: 1440, height: 900 });
  await signIn(page);
  const first = await startFounderThread(page, "What ontologies do I have?");
  const second = await startFounderThread(page, "Which loads are current?");
  // A share kept wider than this window allows holds only where it fits:
  // the main pane keeps its 360px.
  await page.evaluate(() =>
    localStorage.setItem("foundry.founder.side.share", "90"),
  );
  await page.goto(`/ask/ont_acme_contracts?chat=${first}&side=${second}`);
  const side = page.getByRole("region", { name: "Side chat" }),
    main = page.locator(".fd-split > :first-child"),
    line = side.getByRole("separator", { name: "Resize side chat" }),
    widthOf = async (pane: typeof side) => (await pane.boundingBox())!.width,
    now = async () => Number(await line.getAttribute("aria-valuenow"));
  await expect(side).toBeVisible();
  expect(await widthOf(main)).toBeGreaterThanOrEqual(359);
  // Reached, it reads the share that shows, within the room measured now.
  await line.focus();
  const max = Number(await line.getAttribute("aria-valuemax"));
  expect(max).toBeLessThan(90);
  expect(await now()).toBe(max);

  // Home leaves the side chat its least width; End the main pane its own.
  await page.keyboard.press("Home");
  await expect
    .poll(async () => Math.round(await widthOf(side)))
    .toBeGreaterThanOrEqual(359);
  expect(Math.round(await widthOf(side))).toBeLessThanOrEqual(362);
  await page.keyboard.press("End");
  await expect.poll(now).toBe(max);
  expect(await widthOf(main)).toBeGreaterThanOrEqual(359);

  // A double-click puts it back at half; a drag follows the pointer, and
  // Escape puts it back.
  await line.dblclick();
  await expect(line).toHaveAttribute("aria-valuenow", "50");
  const box = (await line.boundingBox())!,
    x = box.x + box.width / 2,
    y = box.y + box.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - 100, y, { steps: 2 });
  await expect.poll(now).toBeGreaterThan(50);
  await page.keyboard.press("Escape");
  await page.mouse.up();
  await expect(line).toHaveAttribute("aria-valuenow", "50");
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x + 100, y, { steps: 2 });
  await page.mouse.up();
  await expect.poll(now).toBeLessThan(50);
  const kept = await now();

  // This browser keeps it.
  await page.reload();
  await expect(side).toBeVisible();
  await line.focus();
  await expect(line).toHaveAttribute("aria-valuenow", String(kept));
});
