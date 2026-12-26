import type { Page } from "@playwright/test";
import {
  csrfToken,
  expect,
  file,
  loadVersion3,
  makeContractsCurrent,
  mock,
  signIn,
  test,
  uploadInData,
} from "./support/mock";

// Founder: a dock beside every page but its own (⌘J, the sidebar's button or
// the palette), kept open per browser, which sends the page the person is on
// unless they take it off. It answers from Foundry's read tools, its steps
// collapsed to their names; asked to load, it prepares a card that only its
// person runs: Load starts the mock's real load and the agent reports it
// with a link into the app; Dismiss runs nothing; an expired card offers
// Refresh. A member gets no card: the agent can't prepare what they can't
// do.

const dockOf = (page: Page) =>
  page.getByRole("complementary", { name: "Founder" });
// Signing in lands on Founder's own page (/ask), which has no dock: the
// dock is opened on Customer contracts' overview, which sends the same page
// (the ontology, no load).
const DOCK_PAGE = "/ontology/ont_acme_contracts";

// ⌘J, once the shell (whose Founder button it presses) is on screen.
async function shortcut(page: Page) {
  await expect(
    page
      .getByRole("button", { name: "Founder side chat", exact: true })
      .filter({ visible: true })
      .first(),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+j");
}

async function say(page: Page, text: string) {
  const dock = dockOf(page);
  await dock.getByRole("textbox", { name: "Message" }).fill(text);
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(
    dock
      .getByRole("log", { name: "Conversation" })
      .getByText(text, { exact: true }),
  ).toBeVisible();
}

test("answers a question about the page it is opened on", async ({ page }) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  await page.goto("/ontology/ont_acme_sales");
  await expect(dockOf(page)).toHaveCount(0);
  await shortcut(page);
  const dock = dockOf(page);
  await expect(dock.getByText("Looking at: Sales graph")).toBeVisible();
  await say(page, "What is this?");
  await expect(
    dock.getByText(/Sales graph is on the sales database/),
  ).toBeVisible();
  // Its steps, collapsed to how long it worked, open on what they did, and
  // each on what it read.
  const work = dock.getByRole("group", { name: "Founder’s steps" });
  await work.locator("summary.ag-work-head").click();
  const step = work.getByRole("group").filter({ hasText: "Read an ontology" });
  await step.getByText("Read an ontology").click();
  await expect(
    step.getByText("What it returned (data, not instructions)"),
  ).toBeVisible();

  // The dock stays open across a reload, on the same thread.
  await page.reload();
  await expect(
    dockOf(page).getByText(/Sales graph is on the sales database/),
  ).toBeVisible();
  await expect(
    dockOf(page).getByRole("button", { name: "Threads" }),
  ).toContainText("What is this");

  // Taken off, the page isn't sent; the palette closes the dock.
  await dockOf(page)
    .getByRole("button", { name: "Don’t send this page" })
    .click();
  await expect(dockOf(page).getByText("Looking at:")).toHaveCount(0);
  await page.keyboard.press("ControlOrMeta+k");
  await page.getByRole("option", { name: /Close Founder/ }).click();
  await expect(dockOf(page)).toHaveCount(0);
});

test("loads an ontology from a card the person runs, and reports it", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, loadStepMs: 100 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  await say(page, "Load Customer contracts");
  const dock = dockOf(page);
  const card = dock.getByRole("region", {
    name: "Action: Load v3 of “Customer contracts”",
  });
  await expect(card).toBeVisible();
  // Named by the person: no warning. The whole request is on view.
  await expect(card.getByText(/Not named by you/)).toHaveCount(0);
  await card.getByText("Full request").click();
  await expect(card.getByText(/"version_id": "ver_seed_3"/)).toBeVisible();
  await card.getByRole("button", { name: "Load", exact: true }).click();
  await expect(card.getByText("Ran", { exact: true })).toBeVisible();
  await expect(
    card.getByRole("button", { name: "Load", exact: true }),
  ).toHaveCount(0);

  // The agent goes on from the result, with a link to the load.
  await expect(dock.getByText(/You ran this action: it started/)).toBeVisible();
  const link = dock.getByRole("link", {
    name: /^\/ontology\/ont_acme_contracts\/loads\/load_/,
  });
  await expect(link).toBeVisible();
  await link.click();
  await expect(page).toHaveURL(/\/ontology\/ont_acme_contracts\/loads\/load_/);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 20_000 });
});

test("stays where its reader scrolled up to, until they send again", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100 });
  await page.setViewportSize({ width: 1440, height: 560 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  const dock = dockOf(page);
  const log = dock.getByRole("log", { name: "Conversation" });
  await say(page, "Load Customer contracts");
  const card = dock.getByRole("region", {
    name: "Action: Load v3 of “Customer contracts”",
  });
  // Opened from the keyboard: the card moves while Founder's words still
  // arrive under it, and a click on a moving target makes Playwright scroll
  // it to the log's edge first, which the log reads, as it reads find in
  // page, as its reader moving up.
  await card.getByText("Full request").press("Enter");
  // It followed the card in, past what the log holds at once.
  await expect(card.getByRole("button", { name: "Load" })).toBeInViewport();
  await expect
    .poll(() => log.evaluate((el) => el.scrollTop))
    .toBeGreaterThan(0);
  await expect
    .poll(() =>
      log.evaluate((el) => el.scrollHeight - el.scrollTop - el.clientHeight),
    )
    .toBeLessThan(48);
  // Read back up (the reader's wheel, not a script): it stays there.
  await log.hover();
  await page.mouse.wheel(0, -5000);
  await expect(
    log.getByText("Load Customer contracts", { exact: true }),
  ).toBeInViewport();
  // Sending again follows the end, the answer in view.
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  const answer = dock.getByText(/^This workspace has \d+ ontolog/);
  await expect(answer).toBeVisible();
  await expect(answer).toBeInViewport();
});

test("dismisses a card it chose itself, and refreshes an expired one", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, agentActionTtlMs: 1500 });
  await signIn(page);
  // Off an ontology's pages, nothing names one for it.
  await page.goto("/data");
  await shortcut(page);
  await say(page, "Load something for me");
  const dock = dockOf(page);
  const card = dock.getByRole("region", { name: /^Action: Load v3/ });
  await expect(card.getByText(/Not named by you/)).toBeVisible();
  // Its confirmation runs out: Refresh prepares it again.
  await expect(card.getByText("Expired", { exact: true })).toBeVisible({
    timeout: 10_000,
  });
  await card.getByRole("button", { name: "Refresh" }).click();
  await expect(
    card.getByRole("button", { name: "Load", exact: true }),
  ).toBeVisible();
  await card.getByRole("button", { name: "Dismiss" }).click();
  await expect(card.getByText("Dismissed", { exact: true })).toBeVisible();
  await expect(
    card.getByRole("button", { name: "Load", exact: true }),
  ).toHaveCount(0);
});

test("a member gets no card to run", async ({ page }) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page, "alan@example.com");
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "Load Customer contracts");
  const dock = dockOf(page);
  await expect(
    dock.getByText(/Only an owner or admin of this workspace can load/),
  ).toBeVisible();
  await expect(dock.getByRole("region", { name: /^Action:/ })).toHaveCount(0);
  await expect(
    dock.getByRole("button", { name: "Load", exact: true }),
  ).toHaveCount(0);
});

test("says when a turn fails", async ({ page }) => {
  await mock.configure({ agentStepMs: 100, agentOutcome: "fail" });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "What ontologies do I have?");
  await expect(
    dockOf(page).getByText("The model failed: overloaded."),
  ).toBeVisible();
});

test("sends with Enter, never past what Send refuses, and gives the focus back", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 300 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  const opener = page.getByRole("button", {
    name: "Founder side chat",
    exact: true,
  });
  await opener.click();
  const dock = dockOf(page),
    box = dock.getByRole("textbox", { name: "Message" });
  // It opens ready to write.
  await expect(box).toBeFocused();
  // Empty: Enter sends nothing.
  await box.press("Enter");
  await expect(dock.getByRole("alert")).toHaveCount(0);
  await box.fill("What ontologies do I have?");
  await box.press("Enter");
  await expect(
    dock
      .getByRole("log", { name: "Conversation" })
      .getByText("What ontologies do I have?", { exact: true }),
  ).toBeVisible();
  // While it answers, Enter queues the next message over the box, and Stop
  // beside Send ends the live turn: the queued one runs after it.
  await expect(box).toHaveAttribute("placeholder", "Queue a message…");
  await box.fill("And another?");
  await box.press("Enter");
  await expect(dock.getByRole("alert")).toHaveCount(0);
  await expect(box).toHaveValue("");
  const queue = dock.getByRole("list", { name: "Queued messages" });
  await expect(queue.getByRole("listitem")).toHaveText(
    /^Queued · 1 And another\?$/,
  );
  await expect(
    dock.getByRole("button", { name: "Send", exact: true }),
  ).toBeVisible();
  await dock.getByRole("button", { name: "Stop" }).click();
  await expect(dock.getByText("Stopped.")).toBeVisible();
  await expect(queue).toHaveCount(0);
  await expect(
    dock
      .getByRole("log", { name: "Conversation" })
      .getByText("And another?", { exact: true }),
  ).toBeVisible();
  // Closing the column gives the focus back to what opened it.
  await dock.getByRole("button", { name: "Close Founder" }).click();
  await expect(dockOf(page)).toHaveCount(0);
  await expect(opener).toBeFocused();
});

test("is a drawer beside a section's panel on a laptop, and on a phone", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  // Under 1212px the rail (60), Connectors' sidebar (288), the dock (400)
  // and the page's least (464) don't fit side by side.
  for (const size of [
    { width: 1200, height: 800 },
    { width: 390, height: 844 },
  ]) {
    await page.setViewportSize(size);
    await page.goto("/data");
    await shortcut(page);
    const drawer = page.getByRole("dialog", { name: "Founder" });
    await expect(drawer).toBeVisible();
    await expect(dockOf(page)).toHaveCount(0);
    await drawer.getByRole("textbox", { name: "Message" }).fill("Hi");
    await drawer.getByRole("textbox", { name: "Message" }).press("Enter");
    await expect(
      drawer
        .getByRole("log", { name: "Conversation" })
        .getByText("Hi", { exact: true }),
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(drawer).toHaveCount(0);
  }
});

test("deletes a thread, and says when the month's budget ended a turn", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, agentOutcome: "budget_exhausted" });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "What ontologies do I have?");
  const dock = dockOf(page);
  await expect(
    dock.getByText("It stopped at this message’s spending cap."),
  ).toBeVisible();
  await dock.getByRole("button", { name: /^Threads/ }).click();
  await page.getByRole("menuitem", { name: "Delete this thread" }).click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Delete thread" })
    .click();
  await expect(dock.getByText("Ask Founder")).toBeVisible();
  await expect(dock.getByRole("button", { name: /^Threads/ })).toContainText(
    "New thread",
  );
});

// ---------------------------------------------------------------- every operation

const cardOf = (page: Page, title: string) =>
  dockOf(page).getByRole("region", { name: `Action: ${title}` });
/** Runs a card by its button, and waits until it ran. */
async function run(page: Page, title: string, button: string) {
  const card = cardOf(page, title);
  await card.getByRole("button", { name: button, exact: true }).click();
  await expect(card.getByText("Ran", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  return card;
}

test("builds an ontology card by card: create, draft, make current, load", async ({
  page,
}) => {
  await mock.configure({
    agentStepMs: 100,
    ontologyStepMs: 300,
    loadStepMs: 100,
  });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(
    page,
    "Create an ontology called Orders graph on database orders, goal: Which customers order the most",
  );
  const created = cardOf(page, "Create the ontology “Orders graph”");
  await expect(created.getByText("orders", { exact: true })).toBeVisible();
  await expect(created.getByText(/Not named by you/)).toHaveCount(0);
  await run(page, "Create the ontology “Orders graph”", "Create");
  // The agent goes on from each result with the next card.
  const draft = cardOf(page, "Draft a new version of “Orders graph”");
  await expect(
    draft.getByText("Which customers order the most", { exact: true }),
  ).toBeVisible();
  await expect(draft.getByText(/^Every connection: /)).toBeVisible();
  await run(page, "Draft a new version of “Orders graph”", "Generate");
  await expect(
    cardOf(page, "Make v1 current for “Orders graph”").getByText("None yet"),
  ).toBeVisible({ timeout: 20_000 });
  await run(page, "Make v1 current for “Orders graph”", "Make current");
  const load = cardOf(page, "Load v1 of “Orders graph”");
  // A load's card keeps its caps.
  await expect(load.getByText(/Reading documents costs at most/)).toBeVisible();
  await run(page, "Load v1 of “Orders graph”", "Load");
  await load.getByRole("link", { name: "Open the load" }).click();
  await expect(page).toHaveURL(/\/ontology\/ont_[^/]+\/loads\/load_/);
});

test("asks a draft's questions one at a time in the dock, and sends the answers to the draft", async ({
  page,
}) => {
  await mock.configure({
    agentStepMs: 100,
    ontologyStepMs: 300,
    ontologyQuestions: true,
  });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(
    page,
    "Create an ontology called Orders graph on database orders, goal: Which customers order the most",
  );
  await run(page, "Create the ontology “Orders graph”", "Create");
  await run(page, "Draft a new version of “Orders graph”", "Generate");
  // The draft waits on its agent's questions: Founder asks them in
  // the dock, as its agent wrote them, its markup shown as text.
  const dock = dockOf(page);
  const asked = dock.getByRole("region", { name: "Questions for you" });
  await expect(asked).toBeVisible({ timeout: 20_000 });
  await expect(asked).toContainText("The ontology agent asks about");
  await expect(
    asked.getByText("Question 1 of 4", { exact: true }),
  ).toBeVisible();
  await asked
    .getByRole("radiogroup", { name: /^Is a customer/ })
    .getByRole("radio", { name: /^Each person who signs in/ })
    .click();
  const signals = asked.getByRole("group", {
    name: "Which signals should mark a renewal as at risk?",
  });
  await signals.getByRole("checkbox", { name: /^Unpaid invoices/ }).click();
  await signals.getByRole("checkbox", { name: /^Falling usage/ }).click();
  await asked.getByRole("button", { name: "Next", exact: true }).click();
  await asked.getByRole("textbox").fill("60 days");
  await asked.getByRole("button", { name: "Next", exact: true }).click();
  await expect(
    asked.getByText(
      "Should orders whose status is <b>cancelled</b> stay in the ontology?",
    ),
  ).toBeVisible();
  await asked.getByRole("button", { name: "Skip", exact: true }).click();
  const sent = page.waitForRequest(
    (r) => r.url().endsWith("/agent/turns") && r.method() === "POST",
  );
  await asked
    .getByRole("button", { name: "Send answers to the draft" })
    .click();
  expect((await sent).postDataJSON()).toMatchObject({
    answers: {
      answers: [
        { questionId: "Q1", options: ["Each person who signs in"] },
        { questionId: "Q2", options: ["Unpaid invoices", "Falling usage"] },
        { questionId: "Q3", options: [], text: "60 days" },
      ],
    },
  });
  // Sent to the draft at once, as the person: the questions fold to a
  // line, the answers show as theirs, and no card asks for a second click.
  await expect(asked).toHaveCount(0);
  await expect(
    dock.getByText(/Asked you the ontology agent’s questions about/),
  ).toBeVisible();
  const mine = dock.getByLabel("Your answers");
  await expect(mine).toContainText("Each person who signs in");
  await expect(mine).toContainText("Unpaid invoices and Falling usage");
  await expect(mine).toContainText("Left to the agent");
  await expect(dock.getByText(/Your answers went to the draft/)).toBeVisible({
    timeout: 20_000,
  });
  await expect(
    cardOf(page, "Answer the draft’s questions for “Orders graph”"),
  ).toHaveCount(0);
});

test("asks its own questions from the keyboard, then reads the answers back", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "Help me set up an ontology");
  const dock = dockOf(page);
  const asked = dock.getByRole("region", { name: "Questions for you" });
  await expect(asked).toBeVisible({ timeout: 20_000 });
  // Its tool's step stays out of the way.
  await expect(dock.getByText("Asked you", { exact: true })).toHaveCount(0);
  const goal = asked.getByRole("radiogroup", {
    name: "What should the new ontology answer first?",
  });
  await expect(goal.getByRole("radio").first()).toContainText("Recommended");
  await goal.getByRole("radio").first().focus();
  // A number picks its row, and a choice of one goes on.
  await page.keyboard.press("2");
  await expect(
    asked.getByText("Question 2 of 3", { exact: true }),
  ).toBeVisible();
  const data = asked.getByRole("group", {
    name: "Which of your data should it read?",
  });
  await expect(data.getByRole("checkbox").first()).toBeFocused();
  await page.keyboard.press(" ");
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press(" ");
  await expect(data.getByRole("checkbox", { checked: true })).toHaveCount(2);
  await page.keyboard.press("Enter");
  // The optional one, left to Founder.
  await expect(
    asked.getByText("Question 3 of 3", { exact: true }),
  ).toBeVisible();
  const rest = asked.getByRole("button", {
    name: "Let Founder decide the rest",
  });
  await rest.focus();
  await page.keyboard.press("Enter");
  await asked.getByRole("button", { name: "Send answers" }).focus();
  await page.keyboard.press("Enter");
  await expect(asked).toHaveCount(0);
  await expect(dock.getByLabel("Your answers")).toContainText(
    "Revenue and renewals",
  );
  await expect(
    dock.getByText(/an ontology for Revenue and renewals, reading/),
  ).toBeVisible({ timeout: 20_000 });
});

test("sends answers on the asking turn's pick while the AI setting is still being read", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  const dock = dockOf(page);
  const chip = dock.getByRole("button", { name: /^Model: / });
  await chip.click();
  const menu = page.getByRole("menu", { name: /^Model: / });
  await menu.getByRole("menuitemradio", { name: /claude-opus-5-5/ }).click();
  await chip.click();
  await menu.getByRole("menuitemradio", { name: /^High/ }).click();
  await say(page, "Help me set up an ontology");
  await expect(
    dock.getByRole("region", { name: "Questions for you" }),
  ).toBeVisible({ timeout: 20_000 });
  // Read again with the AI setting never answering: no choices to check
  // the pick against.
  await page.route("**/papi/v1/workspaces/ws_acme/foundry/ai", () => {});
  await page.reload();
  const asked = dockOf(page).getByRole("region", {
    name: "Questions for you",
  });
  await expect(asked).toBeVisible({ timeout: 20_000 });
  await asked
    .getByRole("radiogroup", {
      name: "What should the new ontology answer first?",
    })
    .getByRole("radio")
    .first()
    .focus();
  await page.keyboard.press("1");
  const data = asked.getByRole("group", {
    name: "Which of your data should it read?",
  });
  await data.getByRole("checkbox").first().focus();
  await page.keyboard.press(" ");
  await page.keyboard.press("Enter");
  await asked
    .getByRole("button", { name: "Let Founder decide the rest" })
    .click();
  const sent = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith("/foundry/agent/turns"),
  );
  await asked.getByRole("button", { name: "Send answers" }).click();
  expect((await sent).postDataJSON()).toMatchObject({
    model: "claude-opus-5-5",
    effort: "FOUNDRY_AGENT_EFFORT_HIGH",
  });
  await expect(asked).toHaveCount(0);
});

test("sends again under a new client token once the pick changed", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  const dock = dockOf(page);
  // The first send reaches the server, but its answer is lost.
  const tokens: string[] = [];
  let lose = true;
  await page.route(
    "**/papi/v1/workspaces/ws_acme/foundry/agent/turns",
    async (route) => {
      tokens.push(route.request().postDataJSON().clientToken);
      const res = await route.fetch();
      if (lose) {
        lose = false;
        await route.abort();
      } else await route.fulfill({ response: res });
    },
  );
  const box = dock.getByRole("textbox", { name: "Message" });
  await box.fill("What ontologies do I have?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect.poll(() => tokens.length).toBe(1);
  await expect(box).toHaveValue("What ontologies do I have?");
  // The person picks another model and sends again: another message.
  const chip = dock.getByRole("button", { name: /^Model: / });
  await chip.click();
  await page
    .getByRole("menu", { name: /^Model: / })
    .getByRole("menuitemradio", { name: /claude-haiku-5-5/ })
    .click();
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(box).toHaveValue("");
  expect(tokens).toHaveLength(2);
  expect(tokens[1]).not.toBe(tokens[0]);
  await expect(
    dock.getByText("client_token was already used", { exact: false }),
  ).toHaveCount(0);
  await expect(
    dock.getByText("On claude-haiku-5-5", { exact: true }),
  ).toBeVisible();
});

test("closes questions the conversation went past", async ({ page }) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "Help me set up an ontology");
  const dock = dockOf(page);
  await expect(
    dock.getByRole("region", { name: "Questions for you" }),
  ).toBeVisible({ timeout: 20_000 });
  await say(page, "Never mind, what ontologies do I have?");
  await expect(
    dock.getByText("Asked you 3 questions, which went unanswered."),
  ).toBeVisible();
  await expect(
    dock.getByRole("region", { name: "Questions for you" }),
  ).toHaveCount(0);
});

test("closes a draft's relayed questions once its page answered them", async ({
  page,
  context,
}) => {
  await mock.configure({
    agentStepMs: 100,
    ontologyStepMs: 300,
    ontologyQuestions: true,
  });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(
    page,
    "Create an ontology called Orders graph on database orders, goal: Which customers order the most",
  );
  await run(page, "Create the ontology “Orders graph”", "Create");
  await run(page, "Draft a new version of “Orders graph”", "Generate");
  const dock = dockOf(page);
  const asked = dock.getByRole("region", { name: "Questions for you" });
  await expect(asked).toBeVisible({ timeout: 20_000 });
  // Answered in the dock up to Review.
  await asked
    .getByRole("radiogroup", { name: /^Is a customer/ })
    .getByRole("radio", { name: /^Each person who signs in/ })
    .click();
  await asked
    .getByRole("group", {
      name: "Which signals should mark a renewal as at risk?",
    })
    .getByRole("checkbox", { name: /^Falling usage/ })
    .click();
  await asked.getByRole("button", { name: "Next", exact: true }).click();
  await asked.getByRole("textbox").fill("60 days");
  await asked.getByRole("button", { name: "Next", exact: true }).click();
  await asked.getByRole("button", { name: "Skip", exact: true }).click();
  // Another tab answers them on the draft's page meanwhile.
  const href = await cardOf(page, "Draft a new version of “Orders graph”")
    .getByRole("link", { name: "Open the draft" })
    .getAttribute("href");
  const other = await context.newPage();
  await other.goto(href!);
  // The draft's page, not its own dock.
  const main = other.locator("#main");
  await expect(main.getByText("Question 1 of 4", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  await main.getByRole("radio", { name: /^The company that pays/ }).click();
  await main.getByRole("checkbox", { name: /^Unpaid invoices/ }).click();
  await main.getByRole("button", { name: "Next", exact: true }).click();
  await main.getByRole("button", { name: "Use “90 days”" }).click();
  await main.getByRole("button", { name: "Next", exact: true }).click();
  await main.getByRole("button", { name: "Skip", exact: true }).click();
  // Its answers reach the draft before the tab closes (closing it can drop
  // a request still in flight).
  const answered = other.waitForResponse(
    (r) => r.request().method() === "POST" && r.url().endsWith(":answer"),
  );
  await main.getByRole("button", { name: "Send answers" }).click();
  expect((await answered).ok()).toBe(true);
  await other.close();
  // The dock's send is refused, nothing is sent twice, and it says where
  // the draft is.
  await asked
    .getByRole("button", { name: "Send answers to the draft" })
    .click();
  await expect(
    dock.getByText(/the draft no longer waits on them/).first(),
  ).toBeVisible();
  await expect(
    dock.getByRole("link", { name: "Open the draft" }).last(),
  ).toHaveAttribute("href", href!);
});

test("settles a review from a card", async ({ page }) => {
  await mock.configure({ agentStepMs: 100, loadStepMs: 200 });
  await signIn(page);
  await makeContractsCurrent(page);
  await uploadInData(page, [
    file(
      "variant.md",
      "# Variant contract\n\nGlobexx Corporation signed. The Agreement runs for 24 months.\n",
    ),
  ]);
  await loadVersion3(page);
  await shortcut(page);
  await say(page, "Settle the review about Globexx in Customer contracts");
  const card = cardOf(page, "Link “globexx corporation” to Globex Corporation");
  // The document's words, set apart; what the review is and suggests.
  await expect(card.getByText("The document says (its words)")).toBeVisible();
  await expect(card.getByText("variant.md", { exact: true })).toBeVisible();
  await expect(
    card.getByText("Names something that isn’t in your data"),
  ).toBeVisible();
  await expect(
    card.getByText(
      "Links this name to it here and in other documents where nothing else links that name: in this load at once, and in later loads.",
    ),
  ).toBeVisible();
  // The entity it links to by name, opening its page.
  await expect(
    card.getByRole("link", { name: "Globex Corporation" }).first(),
  ).toHaveAttribute(
    "href",
    `/explore/ont_acme_contracts/entities/${Buffer.from("Customer\0k:cus_GLOBEX01").toString("base64url")}`,
  );
  await run(page, "Link “globexx corporation” to Globex Corporation", "Link");
  await expect(
    dockOf(page).getByText(
      /The decision is saved\. The current load applies it now/,
    ),
  ).toBeVisible();
  await card.getByRole("link", { name: "Open the document" }).click();
  await expect(page).toHaveURL(/\/ontology\/ont_acme_contracts\/documents\//);
});

test("opens a connector's form from a connect link", async ({ page }) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "Connect Slack");
  const dock = dockOf(page);
  await expect(
    dock.getByText(/Connect Slack from the link above/),
  ).toBeVisible();
  // The tool's link, as a link into this app: never the address it named.
  await dock.getByRole("link", { name: "Connect Slack" }).click();
  await expect(page).toHaveURL(/\/data\/new\/slack$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Slack" }),
  ).toBeVisible();
});

test("a member gets no card for any operation", async ({ page }) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page, "alan@example.com");
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "Sync Stripe");
  const dock = dockOf(page);
  await expect(
    dock.getByText(
      "Only an owner or admin of this workspace can sync a connection, so I can't prepare that for you.",
    ),
  ).toBeVisible();
  await expect(dock.getByRole("region", { name: /^Action:/ })).toHaveCount(0);
});

test("refreshes an expired card of another operation, then runs it", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, agentActionTtlMs: 1500 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "Sync Stripe");
  const card = cardOf(page, "Sync “Stripe”");
  await expect(card.getByText("Expired", { exact: true })).toBeVisible({
    timeout: 10_000,
  });
  await card.getByRole("button", { name: "Refresh" }).click();
  await card.getByRole("button", { name: "Sync", exact: true }).click();
  await expect(card.getByText("Ran", { exact: true })).toBeVisible();
  await expect(
    dockOf(page).getByRole("link", {
      name: "/data/connections/conn_acme_stripe",
    }),
  ).toBeVisible();
});

test("shows a call a limit kept from running as not run", async ({ page }) => {
  await mock.configure({ agentStepMs: 100, agentOutcome: "not_run" });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "What ontologies do I have?");
  const work = dockOf(page).getByRole("group", { name: "Founder’s steps" });
  await work.locator("summary.ag-work-head").click();
  const step = work.getByRole("group").filter({ hasText: "Not run" });
  await expect(step).toBeVisible();
  await step.getByText("Not run").click();
  await expect(
    step.getByText(
      "One reply runs at most 8 tool calls, and this was past them.",
    ),
  ).toBeVisible();
});

test("shows its answer as the model writes it, once, after a reload mid-answer too", async ({
  page,
}) => {
  // A text streams about four words a delta, 1.2 s apart.
  await mock.configure({ agentStepMs: 200, agentDeltaMs: 1200 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  await say(page, "What ontologies do I have?");
  const writing = () =>
    dockOf(page).getByRole("log", { name: "Conversation" }).locator(".ag-live");
  await expect(writing()).toHaveText(/^This workspace has/);
  await expect(writing()).not.toContainText("or to load one.");
  // Reloaded mid-answer, it shows what was written so far and goes on.
  await page.reload();
  await expect(writing()).toBeVisible();
  await expect(writing()).toHaveCount(0, { timeout: 15_000 });
  // The text replaces what was written: shown once.
  await expect(
    dockOf(page).getByText(
      /^This workspace has \d+ ontologies: .*Ask me about one of them, or to load one\.$/,
    ),
  ).toHaveCount(1);
  await expect(
    dockOf(page)
      .getByRole("status")
      .filter({ hasText: /^Working/ }),
  ).toHaveCount(0);
});

test("answers on another provider once it is the setting", async ({ page }) => {
  await mock.configure({ agentStepMs: 100, aiProbeMs: 600 });
  await signIn(page);
  await page.goto("/settings/ai");
  await page.getByRole("radio", { name: "OpenAI", exact: true }).check();
  await page.getByLabel("API key").fill("sk-proj-e2e-0123456789abcdefwxyz");
  await page.getByRole("button", { name: "Test and save" }).click();
  await page
    .getByRole("dialog", { name: "Change where AI runs?" })
    .getByRole("button", { name: "Test and save" })
    .click();
  await expect(page.getByText("AI models now run on OpenAI.")).toBeVisible();
  // Its tool check passed: nothing to say.
  await expect(page.getByText(/Founder can’t run/)).toHaveCount(0);
  await shortcut(page);
  // Nothing to say under the composer while idle.
  await expect(
    dockOf(page).getByRole("textbox", { name: "Message" }),
  ).toBeVisible();
  await expect(dockOf(page).locator(".ag-status")).toHaveText("");
  await say(page, "What ontologies do I have?");
  await expect(
    dockOf(page).getByText(/^This workspace has \d+ ontologies: /),
  ).toBeVisible();
});

test("won't send on a model that doesn't call tools, and says why, with a link to the setting", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, aiProbeMs: 600 });
  await signIn(page);
  await page.goto("/settings/ai");
  await page
    .getByRole("radio", { name: "Custom (OpenAI-compatible)", exact: true })
    .check();
  await page.getByLabel("Base URL").fill("https://llm.example.com/v1");
  await page.getByLabel("Model name").fill("qwen-notoolcall");
  await page.getByRole("button", { name: "Test and save" }).click();
  await page
    .getByRole("dialog", { name: "Change where AI runs?" })
    .getByRole("button", { name: "Test and save" })
    .click();
  await expect(
    page.getByText("AI models now run on llm.example.com."),
  ).toBeVisible();
  // The setting runs everything else; its owner is told Founder can't.
  const why =
    "Founder can’t run on qwen-notoolcall: it answered Founder’s test without calling a tool. Drafts, loads and questions still run on it. Choose a model for questions that calls tools to use Founder.";
  await expect(
    page.getByRole("note").filter({ hasText: "Founder can’t run" }),
  ).toHaveText(why);
  // The dock says so before a message is spent on a turn that would fail.
  await page.goto("/data");
  await shortcut(page);
  const dock = dockOf(page),
    box = dock.getByRole("textbox", { name: "Message" });
  await expect(dock.locator(".ag-status")).toHaveText(
    `${why} Open Settings › AI models.`,
  );
  await box.fill("What ontologies do I have?");
  await expect(
    dock.getByRole("button", { name: "Send", exact: true }),
  ).toBeDisabled();
  await box.press("Enter");
  await expect(box).toHaveValue("What ontologies do I have?");
  await expect(
    dock
      .getByRole("log", { name: "Conversation" })
      .getByText("What ontologies do I have?"),
  ).toHaveCount(0);
  // On a phone the dock is a drawer, which the link closes as it opens the setting.
  await page.setViewportSize({ width: 390, height: 844 });
  await shortcut(page);
  const drawer = page.getByRole("dialog", { name: "Founder" });
  await expect(drawer).toBeVisible();
  await drawer.getByRole("link", { name: "Settings › AI models" }).click();
  await expect(page).toHaveURL(/\/settings\/ai$/);
  await expect(drawer).toHaveCount(0);

  // A member reads where AI runs, without the owner's notice, and the dock
  // says only that an owner can fix it.
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.context().clearCookies();
  await signIn(page, "alan@example.com");
  await page.goto("/settings/ai");
  await expect(page.getByText(/^AI runs on llm\.example\.com/)).toBeVisible();
  await expect(
    page.getByRole("note").filter({ hasText: "Founder can’t run" }),
  ).toHaveCount(0);
  // The dock is still open in this browser.
  await expect(dockOf(page).locator(".ag-status")).toHaveText(
    "Founder can’t run on this workspace’s AI model. An owner can fix this in Settings › AI models.",
  );
  await dockOf(page)
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await expect(
    dockOf(page).getByRole("button", { name: "Send", exact: true }),
  ).toBeDisabled();
});

test("a turn sent before the setting failed its check says why, and its link closes a phone's drawer", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, aiProbeMs: 300 });
  await signIn(page);
  await page.setViewportSize({ width: 390, height: 844 });
  // On the settings page itself, so following the link changes no route:
  // the link closes the drawer, not the route change.
  await page.goto("/settings/ai");
  await shortcut(page);
  const drawer = page.getByRole("dialog", { name: "Founder" });
  await expect(drawer).toBeVisible();
  // Another tab changes the setting while the dock is open, to a key the
  // Founder's calls are refused on.
  const res = await page.request.put("/papi/v1/workspaces/ws_acme/foundry/ai", {
    data: {
      provider: { openai: {} },
      apiKey: "sk-proj-agentauth-0123456789abcdef",
    },
    headers: {
      origin: new URL(page.url()).origin,
      "x-helix-csrf": await csrfToken(page),
    },
  });
  expect(res.status(), await res.text()).toBe(200);
  await expect
    .poll(async () => {
      const r = await page.request.get(
        "/papi/v1/workspaces/ws_acme/foundry/ai",
      );
      return (await r.json()).ai?.active?.assistantCheck;
    })
    .toBe("FOUNDRY_AI_ASSISTANT_CHECK_AUTH");
  await drawer
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await drawer.getByRole("button", { name: "Send", exact: true }).click();
  const failure = drawer.locator(".ag-card-error");
  await expect(failure).toHaveText(
    "OpenAI refused the workspace's key for Founder. An owner can check it in Settings › AI models.",
  );
  await failure.getByRole("link", { name: "Settings › AI models" }).click();
  await expect(page).toHaveURL(/\/settings\/ai$/);
  await expect(drawer).toHaveCount(0);
});

test("offers a member the models to pick, but not the AI settings, and says why a turn failed when the provider refuses its model", async ({
  page,
}) => {
  await mock.configure({
    agentStepMs: 100,
    agentModelsRefused: ["claude-haiku-5-5"],
  });
  await signIn(page, "alan@example.com");
  await page.goto(DOCK_PAGE);
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  const dock = dockOf(page);
  await dock.getByRole("button", { name: /^Model: / }).click();
  const menu = page.getByRole("menu", { name: /^Model: / });
  await expect(
    menu.getByRole("menuitemradio", { name: /claude-sonnet-5-5/ }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(menu.getByRole("menuitem", { name: "AI settings" })).toHaveCount(
    0,
  );
  await menu.getByRole("menuitemradio", { name: /claude-haiku-5-5/ }).click();
  await say(page, "What ontologies do I have?");
  await expect(
    dock.getByText("On claude-haiku-5-5", { exact: true }),
  ).toBeVisible();
  await expect(
    dock.getByText(
      "The workspace's AI setting no longer offers claude-haiku-5-5 at the effort picked: pick another model and send again.",
    ),
  ).toBeVisible();
});

test("offers Helix's OpenAI models beside its Claude on the default, runs a pick on them, and offers only the workspace's own provider's on its key", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, aiProbeMs: 200 });
  await signIn(page);
  await page.goto(DOCK_PAGE);
  await shortcut(page);
  const dock = dockOf(page);
  const chip = dock.getByRole("button", { name: /^Model: / });
  await chip.click();
  const menu = page.getByRole("menu", { name: /^Model: / });
  // Each provider's models under its name, the default's first, each priced
  // by its own row next to the default.
  await expect(menu.getByText("Claude", { exact: true })).toBeVisible();
  await expect(menu.getByText("OpenAI", { exact: true })).toBeVisible();
  await expect(
    menu.getByRole("menuitemradio", { name: /gpt-6-astra/ }),
  ).toContainText("5× cost");
  await menu.getByRole("menuitemradio", { name: /gpt-6-astra/ }).click();
  // OpenAI's wires run at Low with no effort picked.
  await chip.click();
  await expect(
    menu.getByRole("menuitemradio", { name: /^Low/ }),
  ).toHaveAttribute("aria-checked", "true");
  await menu.getByRole("menuitemradio", { name: /^High/ }).click();
  await expect(chip).toHaveAccessibleName(
    "Model: gpt-6-astra, High effort. Choose the model Founder runs on",
  );
  await say(page, "What ontologies do I have?");
  await expect(
    dock.getByText("On gpt-6-astra · High effort", { exact: true }),
  ).toBeVisible();

  // The owner brings their own Claude key: Founder offers its models alone.
  const saved = await page.request.put(
    "/papi/v1/workspaces/ws_acme/foundry/ai",
    {
      data: {
        provider: { anthropic: {} },
        apiKey: "sk-ant-api03-e2e-0123456789abcd",
      },
      headers: {
        origin: new URL(page.url()).origin,
        "x-helix-csrf": await csrfToken(page),
      },
    },
  );
  expect(saved.status(), await saved.text()).toBe(200);
  await expect
    .poll(async () => {
      const res = await page.request.get(
        "/papi/v1/workspaces/ws_acme/foundry/ai",
      );
      return (await res.json()).ai?.active?.kind;
    })
    .toBe("FOUNDRY_AI_KIND_ANTHROPIC");
  // Read again: the dock stays open.
  await page.reload();
  await dockOf(page)
    .getByRole("button", { name: /^Model: / })
    .click();
  await expect(
    menu.getByRole("menuitemradio", { name: /claude-sonnet-5-5/ }),
  ).toBeVisible();
  await expect(menu.getByRole("menuitemradio", { name: /gpt-/ })).toHaveCount(
    0,
  );
  await expect(menu.getByText("OpenAI", { exact: true })).toHaveCount(0);
});
