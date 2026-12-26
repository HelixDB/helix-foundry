import type { Page } from "@playwright/test";
import {
  HEDGED,
  csrfToken,
  expect,
  file,
  mock,
  postToWfe,
  signIn,
  test,
  uploadAndLoadContract,
  uploadInData,
} from "./support/mock";

// Agents (the automations area, at /agents; once Workflows, at /workflows): a person's steps Foundry
// runs as them, on a schedule or when a sync, a load or documents arrive.
// The overview counts the runs of the last days and lists the agents; an
// new one starts as a conversation with Founder, from a template, or from
// scratch; an agent opens
// on a full-page canvas, where its owner edits its steps (on a phone, in
// the outline), saves them through the review of what runs unattended, and
// goes Live; nothing runs until its owner approves exactly what runs; the
// Runs tab colours the canvas by how a run went; three failures in a row
// pause it; another member sees how far a run went, never what it found.

const A = "/v1/workspaces/ws_acme/foundry/automations";
const HOUR = 3_600_000,
  DAY = 24 * HOUR;
const at = (y: number) => ({ x: 0, y });
const manual = {
  id: "start",
  kind: "trigger",
  config: { kind: "manual" },
  position: at(0),
};
const step = (id: string, kind: string, config: object, y: number) => ({
  id,
  kind,
  config,
  position: at(y),
});

/**
 * Makes an automation of Ada's through the WFE, its nodes in a chain (or
 * `edges`), and approves it.
 */
async function make(
  page: Page,
  name: string,
  nodes: object[],
  edges?: object[],
) {
  const ids = nodes.map((n) => (n as { id: string }).id);
  const made = (
    await postToWfe(page, A, {
      name,
      clientToken: `e2e-${name}`,
      specJson: JSON.stringify({
        v: 1,
        nodes,
        edges: edges ?? ids.slice(1).map((to, i) => ({ from: ids[i], to })),
      }),
    })
  ).automation;
  await postToWfe(page, `${A}/${made.id}:approve`, {
    expectedRevision: made.revision,
  });
  return made.id as string;
}

/** An automation of the workspace, as the WFE has it now. */
async function readAutomation(page: Page, id: string) {
  const res = await page.request.get(`/papi${A}/${id}`);
  expect(res.status(), await res.text()).toBe(200);
  return (await res.json()).automation;
}

const inspector = (page: Page) =>
  page.getByRole("complementary", { name: "Inspector" });
const live = (page: Page) => page.getByRole("switch", { name: "Live" });
const steps = (page: Page) =>
  page.getByRole("list", { name: "What each step did" });
const canvas = (page: Page) =>
  page.getByRole("region", { name: "Steps on a canvas" });
/** The name in the page's bar. */
const title = (page: Page, name: string) =>
  page
    .getByRole("navigation", { name: "Breadcrumbs" })
    .getByRole("heading", { name });
/** The run open has ended as `outcome`, said in the inspector's head. */
const ended = (page: Page, outcome: string) =>
  expect(
    inspector(page)
      .locator(".au-summary-head")
      .getByText(outcome, { exact: true }),
  ).toBeVisible({ timeout: 20_000 });

test("Settings › Observability counts the agents' runs of the last days, and the sidebar lists the agents on every agents page", async ({
  page,
}) => {
  await signIn(page);
  const tell = step("tell", "notify", { message: "Hi" }, 150);
  const morning = await make(page, "Morning check", [manual, tell]);
  const evening = await make(page, "Evening check", [manual, tell]);
  // The chart counts by the browser's day, so the two recent runs, 2h
  // apart, go on one: 1h and 3h ago once the page's day is past 03:10,
  // else that many whole hours before its midnight, in the day before.
  const sinceMidnight = await page.evaluate(() => {
    const now = new Date();
    return (
      now.getTime() -
      new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime()
    );
  });
  const margin = 10 * 60_000;
  const shift =
    sinceMidnight > 3 * HOUR + margin
      ? 0
      : Math.ceil((sinceMidnight + margin) / HOUR) * HOUR;
  const hoursAgo = (n: number) => `${n + shift / HOUR}h ago`;
  await mock.pastRuns(morning, [
    { status: "succeeded", ago: shift + HOUR, usdMicros: 30_000 },
    { status: "failed", ago: 2 * DAY },
  ]);
  await mock.pastRuns(evening, [
    { status: "succeeded", ago: 10 * DAY },
    { status: "cancelled", ago: shift + 3 * HOUR },
  ]);
  await page.goto("/settings/observability");
  const stat = (label: string) =>
    page.locator(".au-stat").filter({ hasText: label }).locator("dd").first();
  await expect(stat("Runs")).toHaveText("3");
  await expect(stat("Succeeded")).toHaveText("1");
  await expect(stat("Failed")).toHaveText("1");
  await expect(stat("Waiting for someone")).toHaveText("0");
  await expect(stat("Spend")).toHaveText("$0.03");
  // The chart has its legend, and says the same in words.
  await expect(page.locator(".au-chart-legend")).toContainText(
    "SucceededFailedOther (live, cancelled or skipped)",
  );
  await expect(
    page.getByRole("table", {
      name: /^Runs by day, .+: 3 runs, 1 succeeded, 1 failed, 1 other\. The busiest day was .+, with 2\.$/,
    }),
  ).toBeVisible();
  await page.getByRole("radio", { name: "30 days" }).click();
  await expect(stat("Runs")).toHaveText("4");
  await expect(stat("Succeeded")).toHaveText("2");

  // /agents is a new one's page, with the agents in the sidebar on it as
  // on every agents page, each with its status and when it last ran.
  await page.goto("/agents");
  await expect(page).toHaveURL(/\/agents\/new$/);
  const list = page.getByRole("navigation", { name: "Agents" });
  const item = (name: string) =>
    list.getByRole("link", { name: new RegExp(name) });
  await expect(item("Morning check")).toContainText(`Ran ${hoursAgo(1)}`);
  await expect(item("Morning check").getByRole("img")).toHaveAccessibleName(
    "Live",
  );
  await expect(item("Evening check")).toContainText(`Ran ${hoursAgo(3)}`);
  // Each is one link, current on its pages; its runs are on its Runs tab,
  // not under it.
  await expect(list.getByRole("button")).toHaveCount(0);
  await item("Morning check").click();
  await expect(page).toHaveURL(new RegExp(`/agents/${morning}$`));
  await expect(item("Morning check")).toHaveAttribute("aria-current", "page");
  await expect(list.getByRole("list", { name: /^Runs of / })).toHaveCount(0);
  await page.goto(`/agents/${evening}?tab=runs`);
  const runs = page.getByRole("list", { name: "Runs" });
  await expect(runs.getByRole("link")).toHaveText([
    new RegExp(`Cancelled · ${hoursAgo(3)}`),
    /Succeeded · /,
  ]);
  // A run opens on its agent's canvas, its agent current in the sidebar.
  await runs.getByRole("link", { name: /Cancelled/ }).click();
  await expect(page).toHaveURL(new RegExp(`/agents/${evening}/runs/[^/]+`));
  await expect(item("Evening check")).toHaveAttribute("aria-current", "page");
  await expect(item("Morning check")).not.toHaveAttribute("aria-current");
  // New agent is the list's +.
  await page
    .getByRole("region", { name: "Agents" })
    .getByRole("link", { name: "New agent" })
    .click();
  await expect(page).toHaveURL(/\/agents\/new$/);
  await expect(list).toContainText("Evening check");
});

test("a new agent starts as a conversation with Founder, whose card opens it on its canvas", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 60, automationSuggestionsMs: 0 });
  await signIn(page);
  await page.goto("/agents");
  await expect(page).toHaveURL(/\/agents\/new$/);
  await expect(page.getByRole("navigation", { name: "Agents" })).toContainText(
    "No agents yet",
  );
  await expect(
    page.getByRole("heading", { name: "What should happen?" }),
  ).toBeVisible();
  // Four suggestions written for the workspace's newest ontology, each a
  // prompt for Founder: hovered, it is the empty composer's
  // placeholder; clicked, its text, which nothing sends.
  const suggestions = page.getByRole("list", { name: "Suggestions" });
  await expect(suggestions.getByRole("button")).toHaveText([
    "Renewal radar",
    "Contract check",
    "Invoice watch",
    "Monday contracts brief",
  ]);
  const prompt =
    "When new documents arrive in a document set that Customer contracts reads, check each new contract's term and signing date against the customer it names, and email me any that don't match.";
  const check = suggestions.getByRole("button", { name: "Contract check" }),
    message = page.getByRole("textbox", { name: "Message" });
  await expect(check).toHaveAccessibleDescription(prompt);
  await expect(message).toHaveAttribute(
    "placeholder",
    "Describe what should happen…",
  );
  await check.hover();
  await expect(message).toHaveAttribute("placeholder", prompt);
  await page.getByRole("heading", { name: "What should happen?" }).hover();
  await expect(message).toHaveAttribute(
    "placeholder",
    "Describe what should happen…",
  );
  // Focused from the keyboard too: the first suggestion follows the
  // composer, after the page and model under its box.
  await page
    .getByRole("form", { name: "Message Founder" })
    .getByRole("button", { name: /^Model: / })
    .focus();
  await page.keyboard.press("Tab");
  await expect(
    suggestions.getByRole("button", { name: "Renewal radar" }),
  ).toBeFocused();
  await expect(message).toHaveAttribute(
    "placeholder",
    /^Every morning at 8am, find contracts in Customer contracts/,
  );
  await page.keyboard.press("Shift+Tab");
  await expect(message).toHaveAttribute(
    "placeholder",
    "Describe what should happen…",
  );
  await check.click();
  await expect(message).toHaveValue(prompt);
  await expect(message).toBeFocused();
  expect(
    await message.evaluate(
      (el: HTMLTextAreaElement) =>
        el.selectionStart === el.value.length &&
        el.selectionEnd === el.value.length,
    ),
  ).toBe(true);
  // What they type follows the prompt.
  await page.keyboard.type(" Only the ones over $10k.");
  await expect(message).toHaveValue(`${prompt} Only the ones over $10k.`);
  await expect(page).toHaveURL(/\/agents\/new$/);
  // The person's words are theirs to change before they send them; the
  // page tells Founder they're making an automation.
  await expect(page.getByText("Making a new agent")).toBeVisible();
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page).toHaveURL(/\/agents\/new\?thread=/);
  const card = page.getByRole("region", {
    name: /^Action: Set up the agent/,
  });
  await expect(card).toBeVisible({ timeout: 20_000 });
  await expect(
    card.getByText(/documents arrive in “General”/).first(),
  ).toBeVisible();
  // Nothing is made until the person's click, which opens it.
  await expect(page.getByRole("navigation", { name: "Agents" })).toContainText(
    "No agents yet",
  );
  await card.getByRole("button", { name: "Create and turn on" }).click();
  await expect(page).toHaveURL(/\/agents\/aut_[^/?]+$/);
  await expect(live(page)).toBeChecked();
  // When a document arrives in General, Founder's step, an email.
  await expect(canvas(page).locator(".react-flow__node")).toHaveCount(3);

  // The conversation is Founder's: the dock lists it.
  await page.keyboard.press("ControlOrMeta+j");
  const dock = page.getByRole("complementary", { name: "Founder" });
  await dock.getByRole("button", { name: /^Threads:/ }).click();
  await expect(
    page.getByRole("menuitemradio", {
      name: /^When new documents arrive/,
    }),
  ).toBeVisible();
});

test("on a phone a tap on a suggestion fills the composer, one under another", async ({
  browser,
}) => {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 },
    isMobile: true,
    hasTouch: true,
  });
  const page = await context.newPage();
  await mock.configure({ automationSuggestionsMs: 0 });
  await signIn(page);
  await page.goto("/agents/new");
  const chips = page
    .getByRole("list", { name: "Suggestions" })
    .getByRole("button");
  await expect(chips).toHaveCount(4);
  const [first, second] = await Promise.all([
    chips.nth(0).boundingBox(),
    chips.nth(1).boundingBox(),
  ]);
  expect(second!.y).toBeGreaterThan(first!.y + first!.height - 1);
  await chips.filter({ hasText: "Invoice watch" }).tap();
  const message = page.getByRole("textbox", { name: "Message" });
  await expect(message).toHaveValue(
    /^Every day, look in Customer contracts for invoices.*belong to\.$/,
  );
  // Focused, the caret at its end and that end in view.
  await expect(message).toBeFocused();
  expect(
    await message.evaluate(
      (el: HTMLTextAreaElement) =>
        el.selectionStart === el.value.length &&
        el.selectionEnd === el.value.length &&
        el.scrollTop + el.clientHeight >= el.scrollHeight - 1,
    ),
  ).toBe(true);
  await page.keyboard.type(" Weekdays only.");
  await expect(message).toHaveValue(/belong to\. Weekdays only\.$/);
  await expect(page).toHaveURL(/\/agents\/new$/);
  await context.close();
});

test("its composer wraps and never scrolls sideways, before and after sending", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 400, automationSuggestionsMs: 0 });
  await signIn(page);
  await page.goto("/agents/new");
  const message = page.getByRole("textbox", { name: "Message" });
  // Wider than it is: text wraps, the field grows down, never sideways.
  const fits = () =>
    message.evaluate(
      (el: HTMLTextAreaElement) =>
        el.scrollWidth <= el.clientWidth &&
        getComputedStyle(el).overflowX === "hidden",
    );
  await expect(message).toBeVisible();
  expect(await fits()).toBe(true);
  const tall = await message.evaluate((el) => el.clientHeight);
  // A suggestion's prompt previewed as the placeholder moves nothing.
  await page
    .getByRole("list", { name: "Suggestions" })
    .getByRole("button", { name: "Contract check" })
    .hover();
  await expect(message).toHaveAttribute(
    "placeholder",
    /^When new documents arrive/,
  );
  expect(await fits()).toBe(true);
  expect(await message.evaluate((el) => el.clientHeight)).toBe(tall);
  // An unbroken word wraps too.
  await message.fill(`Every day ${"x".repeat(400)}`);
  expect(await fits()).toBe(true);
  await message.fill("Every Monday, email me what changed last week.");
  await message.press("Enter");
  await expect(page).toHaveURL(/\/agents\/new\?thread=/);
  // While Founder works, Stop holds Send's place.
  await expect(page.getByRole("button", { name: "Stop" })).toBeVisible();
  expect(await fits()).toBe(true);
  await expect(
    page.getByRole("button", { name: "Send", exact: true }),
  ).toBeVisible({ timeout: 20_000 });
  expect(await fits()).toBe(true);
  await expect(page.getByText(/Enter to send/)).toHaveCount(0);
});

test("suggestions are written for the ontology last opened, and the picker changes them", async ({
  page,
}) => {
  await mock.configure({ automationSuggestionsMs: 0 });
  await signIn(page);
  await page.goto("/ask/ont_acme_sales");
  await expect
    .poll(() =>
      page.evaluate(() =>
        localStorage.getItem("foundry.ontology.last.v1:ws_acme"),
      ),
    )
    .toBe("ont_acme_sales");
  await page.goto("/agents/new");
  const suggestions = page.getByRole("list", { name: "Suggestions" }),
    message = page.getByRole("textbox", { name: "Message" }),
    picker = page.getByRole("combobox", { name: "Suggestions for" });
  await expect(suggestions.getByRole("button")).toHaveText([
    "New contacts brief",
    "Job change alert",
    "Account map refresh",
    "Weekly people report",
  ]);
  await expect(picker).toHaveText("Sales graph");
  // Hovered, a written one is the placeholder; clicked, the composer's text.
  const alert = suggestions.getByRole("button", { name: "Job change alert" });
  await alert.hover();
  await expect(message).toHaveAttribute(
    "placeholder",
    /^Every day, look in Sales graph for people whose title or company changed/,
  );
  await alert.click();
  await expect(message).toHaveValue(/^Every day, look in Sales graph/);
  await expect(message).toBeFocused();
  // Another ontology's, without leaving the page; remembered here.
  await picker.click();
  await page.getByRole("option", { name: "Customer contracts" }).click();
  await expect(suggestions.getByRole("button")).toHaveText([
    "Renewal radar",
    "Contract check",
    "Invoice watch",
    "Monday contracts brief",
  ]);
  await expect(page).toHaveURL(/\/agents\/new$/);
  await page.reload();
  await expect(picker).toHaveText("Customer contracts");
  await expect(suggestions.getByRole("button").first()).toHaveText(
    "Renewal radar",
  );
  // The picker follows the chips: Tab goes from the composer's last control
  // to them.
  await page
    .getByRole("form", { name: "Message Founder" })
    .getByRole("button", { name: /^Model: / })
    .focus();
  await page.keyboard.press("Tab");
  await expect(suggestions.getByRole("button").first()).toBeFocused();
});

test("while Founder writes suggestions, the competency questions' or placeholders show, then its own", async ({
  page,
}) => {
  await mock.configure({ automationSuggestionsMs: 4000 });
  await signIn(page);
  await page.goto("/agents/new");
  // Customer contracts' current version has no competency questions:
  // placeholders while it writes.
  const suggestions = page.getByRole("list", { name: "Suggestions" });
  await expect(
    page.getByRole("status").filter({ hasText: "Writing suggestions…" }),
  ).toBeAttached();
  await expect(suggestions).toHaveCount(0);
  await expect(suggestions.getByRole("button").first()).toHaveText(
    "Renewal radar",
    { timeout: 15_000 },
  );
  // Renewals' are made from its questions meanwhile, then replaced.
  await page.getByRole("combobox", { name: "Suggestions for" }).click();
  await page.getByRole("option", { name: "Renewals" }).click();
  await expect(suggestions.getByRole("button")).toHaveText([
    "Customers are under contract",
    "Each customer under contract",
  ]);
  await suggestions
    .getByRole("button", { name: "Customers are under contract" })
    .click();
  await expect(page.getByRole("textbox", { name: "Message" })).toHaveValue(
    'Every Monday, answer: "Which customers are under contract, and which contracts are they signed with?" from Renewals, and email me the answer.',
  );
  // A chip replaced under the pointer leaves no stale preview, and a
  // screen reader hears the chips changed.
  const message = page.getByRole("textbox", { name: "Message" });
  await suggestions
    .getByRole("button", { name: "Each customer under contract" })
    .hover();
  await expect(message).toHaveAttribute(
    "placeholder",
    /^Every Monday, answer: "What /,
  );
  await expect(suggestions.getByRole("button")).toHaveText(
    [
      "Renewal radar",
      "Contract check",
      "Invoice watch",
      "Monday contracts brief",
    ],
    { timeout: 15_000 },
  );
  await expect(message).toHaveAttribute(
    "placeholder",
    "Describe what should happen…",
  );
  await expect(
    page.getByRole("status").filter({ hasText: "Suggestions updated" }),
  ).toBeAttached();
});

test("without an AI provider, suggestions come from the competency questions, else the fixed four", async ({
  page,
}) => {
  await mock.configure({ automationSuggestionsAi: false });
  await signIn(page);
  await page.goto("/agents/new");
  const suggestions = page.getByRole("list", { name: "Suggestions" });
  // Customer contracts has no questions to make them from.
  await expect(suggestions.getByRole("button")).toHaveText([
    "Monday briefing",
    "Renewal radar",
    "Contract check",
    "Churn alert",
  ]);
  await page.getByRole("combobox", { name: "Suggestions for" }).click();
  await page.getByRole("option", { name: "Renewals" }).click();
  await expect(suggestions.getByRole("button")).toHaveText([
    "Customers are under contract",
    "Each customer under contract",
  ]);
  await expect(
    page.getByRole("status").filter({ hasText: "Writing" }),
  ).toHaveCount(0);
});

test("someone who reads no ontology gets the fixed suggestions, with no picker", async ({
  page,
}) => {
  await mock.configure({ memberQueryRead: false });
  await signIn(page, "alan@example.com");
  await page.goto("/agents/new");
  await expect(
    page.getByRole("list", { name: "Suggestions" }).getByRole("button"),
  ).toHaveText([
    "Monday briefing",
    "Renewal radar",
    "Contract check",
    "Churn alert",
  ]);
  await expect(
    page.getByRole("combobox", { name: "Suggestions for" }),
  ).toHaveCount(0);
});

test("starts from scratch on the full canvas: adds, joins, tidies and inspects its steps", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/agents/new");
  await page.getByRole("link", { name: "Start from scratch" }).click();
  await expect(page).toHaveURL(/\/agents\/new\?template=blank$/);
  const nodes = canvas(page).locator(".react-flow__node"),
    edges = canvas(page).locator(".react-flow__edge");
  // Only its trigger, which it can't be saved with.
  await expect(nodes).toHaveCount(1);
  await expect(
    page.getByRole("list", { name: "Before you save" }),
  ).toContainText("Add a step after what starts it.");
  await expect(
    page.getByRole("button", { name: "Review and save" }),
  ).toBeDisabled();

  // Add step, from the toolbar: after the trigger, joined, selected.
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Ask Founder" }).click();
  await expect(nodes).toHaveCount(2);
  await expect(edges).toHaveCount(1);
  await page
    .getByLabel("What should it do?")
    .fill("How many ontologies are there?");
  // A, outside a field, opens Add step: after the last step.
  await canvas(page)
    .locator(".react-flow__pane")
    .click({ position: { x: 24, y: 24 } });
  await expect(inspector(page).locator(".au-summary-head")).toBeVisible();
  await page.keyboard.press("a");
  await page.getByRole("menuitem", { name: "Email me" }).click();
  await expect(nodes).toHaveCount(3);
  await expect(edges).toHaveCount(2);
  await expect(page.getByLabel("Subject (optional)")).toBeVisible();

  // Cut a join (Founder's to the email: the last), and join them again.
  // A straight join's box has no width, which Playwright reads as hidden.
  await edges
    .last()
    .locator(".react-flow__edge-interaction")
    .dispatchEvent("click");
  await page.getByRole("button", { name: "Cut", exact: true }).click();
  await expect(edges).toHaveCount(1);
  // The email no longer follows from the trigger: Save says why, in sight.
  await expect(
    page.getByRole("list", { name: "Before you save" }),
  ).toContainText("reached from the trigger");
  const asks = nodes.filter({ hasText: "How many ontologies" }),
    email = nodes.filter({ hasText: "Email you" });
  await asks
    .locator(".react-flow__handle-bottom")
    .dragTo(email.locator(".react-flow__handle-top"));
  await expect(edges).toHaveCount(2);
  // The join undone from the keyboard, and done again from the toolbar.
  await page.keyboard.press("ControlOrMeta+z");
  await expect(edges).toHaveCount(1);
  await page.getByRole("button", { name: "Redo" }).click();
  await expect(edges).toHaveCount(2);
  await expect(page.getByRole("button", { name: "Redo" })).toBeDisabled();
  // A keyboard has the steps as a list, from the bar.
  const asList = page.getByRole("button", { name: "Steps as a list" });
  await asList.focus();
  await page.keyboard.press("Enter");
  await expect(
    page
      .getByRole("tabpanel", { name: "Editor" })
      .getByRole("list", { name: "Steps" })
      .getByRole("listitem"),
  ).toHaveCount(3);
  await asList.click();
  await expect(edges).toHaveCount(2);

  // Moved off its row, Tidy puts it back under the step before it.
  const box = (await email.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + 10);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width / 2 + 260, box.y + 140, {
    steps: 8,
  });
  await page.mouse.up();
  await expect(email).not.toHaveCSS(
    "transform",
    /matrix\(1, 0, 0, 1, 0, 300\)/,
  );
  await page.getByRole("button", { name: "Tidy the layout" }).click();
  await expect(email).toHaveCSS("transform", "matrix(1, 0, 0, 1, 0, 300)");

  // Selecting a step shows its settings; Back, the summary.
  await nodes.filter({ hasText: "By hand" }).click();
  await expect(
    inspector(page).getByText("Starts", { exact: true }),
  ).toBeVisible();
  await inspector(page)
    .getByRole("button", { name: "Back to the summary" })
    .click();
  await expect(inspector(page).locator(".au-summary-head")).toBeVisible();

  await page
    .getByRole("textbox", { name: "Name" })
    .fill("Count the ontologies");
  await page.getByRole("button", { name: "Review and save" }).click();
  const review = page.getByRole("dialog", {
    name: "Review what runs unattended",
  });
  // Its review says the steps in a sentence.
  await expect(review.locator(".au-sentence")).toHaveText(
    "When you run it, ask Founder: “How many ontologies are there?”, then email you what it found.",
  );
  await expect(
    review
      .getByRole("list", { name: "Steps that run unattended" })
      .getByRole("listitem"),
  ).toHaveCount(3);
  await review.getByRole("button", { name: "Save and turn on" }).click();
  await expect(page).toHaveURL(/\/agents\/aut_[^/?]+$/);
  await expect(live(page)).toBeChecked();
  await expect(title(page, "Count the ontologies")).toBeVisible();
});

test("a step added after one that leads on slots in between, and a blank Founder step reads without quotes", async ({
  page,
}) => {
  await signIn(page);
  const id = await make(page, "Insert between", [
    manual,
    step("ask", "assistant", { instruction: "Summarise." }, 150),
    step("tell", "notify", { message: "Done" }, 300),
  ]);
  await page.goto(`/agents/${id}`);
  const nodes = canvas(page).locator(".react-flow__node");
  await expect(nodes).toHaveCount(3);
  await nodes.filter({ hasText: "Summarise." }).click();
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Ask Founder" }).click();
  await expect(nodes).toHaveCount(4);
  // Joined from the step chosen and on to the one it led to: no new branch.
  await expect(canvas(page).locator(".react-flow__edge")).toHaveCount(3);
  const blank = nodes.filter({ hasText: "Write what Founder should do" });
  await expect(blank).toHaveCount(1);
  await expect(blank).not.toContainText("“");
  // The steps as a list say the same: the blank one between, unquoted, and
  // what it lacks.
  const asList = page.getByRole("button", { name: "Steps as a list" });
  await asList.focus();
  await page.keyboard.press("Enter");
  const listed = page
    .getByRole("list", { name: "Steps" })
    .getByRole("listitem");
  await expect(listed).toHaveCount(4);
  const row = (name: RegExp) =>
    listed.filter({ has: page.getByRole("button", { name }) });
  await expect(
    row(/^Founder Ask Founder: “Summarise\.”/).locator(".au-outline-links"),
  ).toHaveText(["After: Only when you run it", "Then: Ask Founder"]);
  await expect(
    row(/^Founder Ask Founder Write what Founder should do/).locator(
      ".au-outline-links",
    ),
  ).toHaveText(["After: Ask Founder: “Summarise.”", "Then: Email you “Done”"]);
});

test("starts from a template, runs only once approved, runs now, and colours the run on the canvas", async ({
  page,
}) => {
  await mock.configure({ automationStepMs: 100, agentStepMs: 60 });
  await signIn(page);
  // Agents opens a new one's page; a template's link (as Founder's and
  // the docs give) opens its draft.
  await page.getByRole("link", { name: "Agents", exact: true }).click();
  await expect(page).toHaveURL(/\/agents\/new$/);
  await page.goto("/agents/new?template=sync-and-summarise");
  // The template's description leads; its steps, its connection the
  // workspace's first, are drawn on the canvas.
  await expect(inspector(page).locator(".au-summary-text")).toHaveText(
    "A fresh sync and a short summary, every morning.",
  );
  await expect(canvas(page).locator(".au-node")).toHaveCount(4);
  await expect(canvas(page)).toContainText(/Every day at 08:00 (UTC|.+ time)/);
  await expect(canvas(page)).toContainText("Sync “Stripe”");
  await expect(canvas(page)).toContainText("Ask Founder:");
  await expect(live(page)).toBeDisabled();
  await page
    .getByRole("textbox", { name: "Name" })
    .fill("Morning Stripe summary");
  await page.getByRole("button", { name: "Review and save" }).click();
  const review = page.getByRole("dialog", {
    name: "Review what runs unattended",
  });
  const unattended = review.getByRole("list", {
    name: "Steps that run unattended",
  });
  await expect(unattended.getByRole("listitem")).toHaveCount(4);
  await expect(unattended).toContainText("Sync “Stripe”");
  await expect(unattended).toContainText("Runs without asking you, as you.");
  await expect(unattended).toContainText("Changes nothing without asking you");
  await review.getByRole("button", { name: "Save and turn on" }).click();

  await expect(page).toHaveURL(/\/agents\/aut_[^/?]+$/);
  await expect(live(page)).toBeChecked();
  await page.getByRole("button", { name: "Run now" }).click();
  await expect(page).toHaveURL(/\/agents\/aut_[^/]+\/runs\/arun_/);
  await ended(page, "Succeeded");
  const coloured = page.getByRole("region", {
    name: "Its steps on a canvas, coloured by how each went",
  });
  await expect(coloured.locator(".au-node--succeeded")).toHaveCount(4);
  await expect(page.getByRole("tab", { name: /Runs/ })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await expect(
    page.getByRole("list", { name: "Runs" }).getByRole("listitem"),
  ).toHaveCount(1);
  await expect(steps(page).getByRole("listitem")).toHaveCount(4);
  await expect(steps(page).getByRole("listitem").nth(1)).toContainText(
    /Synced its connector: it wrote \d+ rows\./,
  );
  await expect(steps(page).getByRole("listitem").nth(2)).toContainText(
    "What Founder reported",
  );
  await expect(steps(page).getByRole("listitem").nth(3)).toContainText(
    "Emailed its owner.",
  );
  // A step selected on the run's canvas: what it did, alone.
  await coloured
    .locator(".react-flow__node")
    .filter({ hasText: "Sync" })
    .click();
  await expect(inspector(page)).toContainText("What happened");
  await expect(inspector(page)).toContainText(
    /Synced its connector: it wrote \d+ rows\./,
  );
  await expect(steps(page)).toHaveCount(0);

  // The Editor tab is its steps again, as they stand.
  await page.getByRole("tab", { name: "Editor" }).click();
  await expect(canvas(page)).toBeVisible();
  await expect(canvas(page).locator(".au-node--succeeded")).toHaveCount(0);

  // A step added but not saved doesn't run unattended yet: the Runs tab
  // draws the steps as saved, which only the Editor changes.
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Email me" }).click();
  await expect(canvas(page).locator(".au-node")).toHaveCount(5);
  await expect(page.getByText("Unsaved changes")).toBeVisible();
  await inspector(page)
    .getByRole("button", { name: "Back to the summary" })
    .click();
  await page.getByRole("tab", { name: /Runs/ }).click();
  await expect(canvas(page).locator(".au-node")).toHaveCount(4);
  await canvas(page)
    .locator(".react-flow__node")
    .filter({ hasText: "Sync" })
    .click();
  await expect(
    inspector(page).getByText("Edit its steps in the Editor tab."),
  ).toBeVisible();
  await expect(inspector(page).getByText(/^Only its owner/)).toHaveCount(0);

  // The sidebar says it is live and that it ran (its runs are its Runs
  // tab's, above).
  const row = page
    .getByRole("navigation", { name: "Agents" })
    .getByRole("link", { name: /Morning Stripe summary/ });
  await expect(row.getByRole("img")).toHaveAccessibleName("Live");
  await expect(row).toContainText("Ran ");
});

test("edits its steps on the canvas, and waits for approval until approved", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/agents/new?template=load-after-sync");
  const nodes = canvas(page).locator(".react-flow__node");
  // The load waits for nothing it can be told to: take it out, and email
  // instead.
  await nodes.filter({ hasText: "Load" }).click();
  await inspector(page)
    .getByRole("button", { name: "Remove this step" })
    .click();
  await nodes.filter({ hasText: "A sync of" }).click();
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Email me" }).click();
  await expect(nodes).toHaveCount(2);
  await page.getByLabel("Subject (optional)").fill("Stripe synced");
  await inspector(page)
    .getByRole("button", { name: "Back to the summary" })
    .click();
  // The template's description still leads; its review lists the steps as
  // edited.
  await expect(inspector(page).locator(".au-summary-text")).toHaveText(
    "A new load after every successful sync.",
  );
  await page.getByRole("button", { name: "Review and save" }).click();
  await expect(
    page
      .getByRole("list", { name: "Steps that run unattended" })
      .getByRole("listitem"),
  ).toHaveText([
    "When a sync of “Stripe” succeeds",
    "Email you “Stripe synced”",
  ]);
  await page.getByRole("button", { name: "Save, turn on later" }).click();

  // Saved, it waits: what its owner approves is what it shows.
  await expect(page).toHaveURL(/\/agents\/aut_[^/?]+$/);
  await expect(
    inspector(page).getByText("It waits for your approval"),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Run now" })).toHaveCount(0);
  await expect(live(page)).not.toBeChecked();
  await inspector(page)
    .getByRole("button", { name: "Review and approve" })
    .click();
  const approve = page.getByRole("dialog", {
    name: "Approve what runs unattended",
  });
  await expect(
    approve.getByRole("list", { name: "Steps to approve" }),
  ).toContainText("Email you “Stripe synced”");
  await approve.getByRole("button", { name: "Approve and go live" }).click();
  await expect(live(page)).toBeChecked();
  await expect(
    inspector(page).getByText("It waits for your approval"),
  ).toHaveCount(0);

  // An edit of its steps waits for approval again.
  await nodes.filter({ hasText: "Email you" }).click();
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Ask Founder" }).click();
  await page
    .getByLabel("What should it do?")
    .fill("Say how many invoices changed.");
  await expect(page.getByText("Unsaved changes")).toBeVisible();
  await expect(live(page)).toBeDisabled();
  await page.getByRole("button", { name: "Review and save" }).click();
  await page.getByRole("button", { name: "Save, turn on later" }).click();
  await expect(page.getByText("Unsaved changes")).toHaveCount(0);
  await inspector(page)
    .getByRole("button", { name: "Back to the summary" })
    .click();
  await expect(
    inspector(page).getByText("It waits for your approval"),
  ).toBeVisible();
  await expect(live(page)).not.toBeChecked();
});

test("undo goes back over the draft's changes and Discard, never over a rename saved meanwhile", async ({
  page,
}) => {
  await signIn(page);
  const id = await make(page, "Undo check", [
    manual,
    step("hi", "notify", { message: "Hi" }, 150),
  ]);
  await page.goto(`/agents/${id}`);
  const nodes = canvas(page).locator(".react-flow__node");
  await nodes.filter({ hasText: "Email you" }).click();
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Ask Founder" }).click();
  await expect(nodes).toHaveCount(3);
  // A rename saves at once: undoing the step keeps the new name.
  await page.getByRole("button", { name: "Rename Undo check" }).click();
  await page.getByRole("textbox", { name: "Name" }).fill("Undo checked");
  await page.keyboard.press("Enter");
  await expect(title(page, "Undo checked")).toBeVisible();
  await page.getByRole("button", { name: "Undo", exact: true }).click();
  await expect(nodes).toHaveCount(2);
  await expect(title(page, "Undo checked")).toBeVisible();
  await expect(page.getByText("Unsaved changes")).toHaveCount(0);
  // Discard is undone too.
  await page.getByRole("button", { name: "Redo", exact: true }).click();
  await expect(nodes).toHaveCount(3);
  await page.getByRole("button", { name: "Discard" }).click();
  await expect(nodes).toHaveCount(2);
  await page.getByRole("button", { name: "Undo", exact: true }).click();
  await expect(nodes).toHaveCount(3);
  await expect(page.getByText("Unsaved changes")).toBeVisible();
});

test("the Live switch approves a waiting agent and pauses it; spaces are no change; a step deleted on the canvas keeps the chain joined; Settings renames and deletes it", async ({
  page,
}) => {
  await signIn(page);
  const made = (
    await postToWfe(page, A, {
      name: "Waiting chain",
      clientToken: "e2e-waiting-chain",
      specJson: JSON.stringify({
        v: 1,
        nodes: [
          manual,
          step("ask", "assistant", { instruction: "Count the invoices." }, 150),
          step("tell", "notify", { message: "Counted" }, 300),
        ],
        edges: [
          { from: "start", to: "ask" },
          { from: "ask", to: "tell" },
        ],
      }),
    })
  ).automation;
  await page.goto(`/agents/${made.id}`);
  await expect(inspector(page).locator(".hf-status")).toHaveText(
    "Needs approval",
  );
  await live(page).click();
  await page
    .getByRole("dialog", { name: "Approve what runs unattended" })
    .getByRole("button", { name: "Approve and go live" })
    .click();
  await expect(live(page)).toBeChecked();
  await live(page).click();
  await expect(live(page)).not.toBeChecked();
  await expect(
    inspector(page).getByText("Paused: it runs only when you run it by hand."),
  ).toBeVisible();
  await live(page).click();
  await expect(live(page)).toBeChecked();

  // A space at the end of an instruction is no change to save.
  const nodes = canvas(page).locator(".react-flow__node");
  await nodes.filter({ hasText: "Count the invoices." }).click();
  await page.getByLabel("What should it do?").fill("Count the invoices. ");
  await expect(
    page.getByRole("button", { name: "Review and save" }),
  ).toHaveCount(0);

  // Deleted on the canvas, the step's neighbours join: nothing is cut off.
  await nodes.filter({ hasText: "Count the invoices." }).click();
  await page.keyboard.press("Delete");
  await expect(nodes).toHaveCount(2);
  await expect(canvas(page).locator(".react-flow__edge")).toHaveCount(1);
  await expect(page.getByRole("list", { name: "Before you save" })).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("button", { name: "Review and save" }),
  ).toBeEnabled();
  await page.getByRole("button", { name: "Discard" }).click();
  await expect(nodes).toHaveCount(3);

  // Renamed in place, it keeps its approval.
  await page.getByRole("button", { name: "Rename Waiting chain" }).click();
  await page.getByRole("textbox", { name: "Name" }).fill("Invoice count");
  await page.keyboard.press("Enter");
  await expect(title(page, "Invoice count")).toBeVisible();
  await expect(live(page)).toBeChecked();

  await page.getByRole("tab", { name: "Settings" }).click();
  await expect(page.getByRole("heading", { name: "Approval" })).toBeVisible();
  await expect(
    page.getByRole("list", { name: "Approved steps" }).getByRole("listitem"),
  ).toHaveCount(3);
  await page.getByRole("button", { name: "Delete agent" }).click();
  await page
    .getByRole("dialog", { name: "Delete “Invoice count”?" })
    .getByRole("button", { name: "Delete agent" })
    .click();
  await expect(page).toHaveURL(/\/agents\/new$/);
  await expect(page.getByRole("navigation", { name: "Agents" })).toContainText(
    "No agents yet",
  );
});

test("a rename in the bar that ends after a change keeps the change, which then saves", async ({
  page,
}) => {
  await signIn(page);
  const tell = step("tell", "notify", { message: "Hi" }, 150);
  const id = await make(page, "Slow name", [manual, tell]);
  // The renames wait until the test lets them through.
  let gate: { held: Promise<void>; open: () => void } | undefined;
  const hold = () => {
    let open!: () => void;
    const held = new Promise<void>((r) => (open = r));
    gate = { held, open };
    return gate;
  };
  await page.route(`**/papi${A}/${id}`, async (route) => {
    if (route.request().method() === "PATCH" && gate) await gate.held;
    await route.fallback();
  });
  await page.goto(`/agents/${id}`);
  const nodes = canvas(page).locator(".react-flow__node");
  const addEmail = async () => {
    await page.getByRole("button", { name: "Add step" }).click();
    await page.getByRole("menuitem", { name: "Email me" }).click();
  };

  // Renamed with nothing changed, then a step added while it saves.
  let rename = hold();
  await page.getByRole("button", { name: "Rename Slow name" }).click();
  await page.getByRole("textbox", { name: "Name" }).fill("Quick name");
  await page.keyboard.press("Enter");
  await addEmail();
  await expect(nodes).toHaveCount(3);
  rename.open();
  await expect(title(page, "Quick name")).toBeVisible();
  await expect(nodes).toHaveCount(3);

  // Renamed with a change made, then another added while it saves.
  rename = hold();
  await page.getByRole("button", { name: "Rename Quick name" }).click();
  await page.getByRole("textbox", { name: "Name" }).fill("Quicker name");
  await page.keyboard.press("Enter");
  await addEmail();
  await expect(nodes).toHaveCount(4);
  rename.open();
  await expect(title(page, "Quicker name")).toBeVisible();
  await expect(nodes).toHaveCount(4);
  gate = undefined;

  // The draft goes on from the renamed automation: its save isn't refused.
  await page.getByRole("button", { name: "Review and save" }).click();
  const review = page.getByRole("dialog", {
    name: "Review what runs unattended",
  });
  await expect(
    review
      .getByRole("list", { name: "Steps that run unattended" })
      .getByRole("listitem"),
  ).toHaveCount(4);
  await review.getByRole("button", { name: "Save and turn on" }).click();
  await expect(review).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Review and save" }),
  ).toHaveCount(0);
  await expect(title(page, "Quicker name")).toBeVisible();
  await expect(nodes).toHaveCount(4);
});

test("its Runs tab counts the runs read so far, and says when there are more", async ({
  page,
}) => {
  await signIn(page);
  const id = await make(page, "Busy check", [
    manual,
    step("tell", "notify", { message: "Hi" }, 150),
  ]);
  await mock.pastRuns(
    id,
    Array.from({ length: 51 }, (_, i) => ({
      status: "succeeded" as const,
      ago: (i + 1) * 60_000,
    })),
  );
  await page.goto(`/agents/${id}`);
  await expect(page.getByRole("tab", { name: /^Runs\s*50\+$/ })).toBeVisible();
  await page.getByRole("tab", { name: /^Runs/ }).click();
  await page.getByRole("button", { name: "Show older runs" }).click();
  await expect(page.getByRole("tab", { name: /^Runs\s*51$/ })).toBeVisible();
  await expect(
    page.getByRole("list", { name: "Runs" }).getByRole("listitem"),
  ).toHaveCount(51);
});

test("old /automations and /workflows links open the agent, keeping their query", async ({
  page,
}) => {
  await signIn(page);
  const id = await make(page, "Old link", [
    manual,
    step("tell", "notify", { message: "Hi" }, 150),
  ]);
  await page.goto(`/automations/${id}?tab=runs`);
  await expect(page).toHaveURL(new RegExp(`/agents/${id}\\?tab=runs$`));
  await expect(page.getByRole("tab", { name: /^Runs/ })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await page.goto("/automations");
  // /agents opens the new-agent page.
  await expect(page).toHaveURL(/\/agents\/new$/);
  await page.goto(`/workflows/${id}?tab=runs#x`);
  await expect(page).toHaveURL(new RegExp(`/agents/${id}\\?tab=runs#x$`));
  await page.goto("/workflows/new");
  await expect(page).toHaveURL(/\/agents\/new$/);
});

test("fires on its schedule when the time comes", async ({ page }) => {
  await mock.configure({ automationStepMs: 100 });
  await signIn(page);
  const id = await make(page, "Weekly note", [
    {
      id: "start",
      kind: "trigger",
      config: {
        kind: "schedule",
        every: "week",
        weekday: "monday",
        at: "09:00",
        time_zone: "UTC",
      },
      position: at(0),
    },
    step("tell", "notify", { message: "Monday" }, 150),
  ]);
  await page.goto(`/agents/${id}?tab=runs`);
  await expect(page.getByText("No runs yet")).toBeVisible();
  // A week on, by the mock's clock: the page sees the run its schedule fired.
  await mock.configure({ automationClockMs: 8 * 24 * 3_600_000 });
  const runs = page.getByRole("list", { name: "Runs" });
  await expect(runs.getByRole("link", { name: /On its schedule/ })).toHaveCount(
    1,
    { timeout: 20_000 },
  );
  await runs.getByRole("link", { name: /On its schedule/ }).click();
  await ended(page, "Succeeded");
});

test("starts after a sync of its connection", async ({ page }) => {
  await mock.configure({ automationStepMs: 100 });
  await signIn(page);
  const id = await make(
    page,
    "After Stripe syncs",
    [
      {
        id: "start",
        kind: "trigger",
        config: {
          kind: "sync_finished",
          connector_id: "conn_acme_stripe",
          outcome: "succeeded",
        },
        position: at(0),
      },
      step(
        "enough",
        "condition",
        { check: "count", op: "at_least", value: 1 },
        150,
      ),
      step("tell", "notify", { message: "Rows synced" }, 300),
    ],
    [
      { from: "start", to: "enough" },
      { from: "enough", to: "tell", branch: "true" },
    ],
  );
  // What ended before it was on starts nothing.
  await page.goto(`/agents/${id}?tab=runs`);
  await expect(page.getByText("No runs yet")).toBeVisible();
  await page.goto("/data/connections/conn_acme_stripe");
  await page.getByRole("button", { name: "Sync now" }).click();
  await page.goto(`/agents/${id}?tab=runs`);
  const runs = page.getByRole("list", { name: "Runs" });
  await expect(
    runs.getByRole("link", { name: /A sync of “Stripe” succeeded/ }),
  ).toHaveCount(1, { timeout: 20_000 });
  await runs
    .getByRole("link", { name: /A sync of “Stripe” succeeded/ })
    .click();
  await ended(page, "Succeeded");
  await expect(steps(page).getByRole("listitem").nth(1)).toContainText(
    "It was met: it went the “When met” way.",
  );
});

test("emails when reviews wait in the current load: once, again after the count fell and rose, never under its threshold or while the index counts", async ({
  page,
}) => {
  await mock.configure({
    loadStepMs: 200,
    documentUnmatched: true,
    automationStepMs: 100,
  });
  await signIn(page);
  await uploadAndLoadContract(page, [file("variant.md", HEDGED)]);
  // What the index counts now: the threshold, so one card fewer is under it.
  const summary = await page.request.get(
    "/papi/v1/workspaces/ws_acme/foundry/review-summary",
  );
  const open: number = (await summary.json()).ontologies.find(
    (o: { ontologyId: string }) => o.ontologyId === "ont_acme_contracts",
  ).open;
  expect(open).toBeGreaterThan(1);
  const waiting = (name: string, atLeast: number) =>
    make(page, name, [
      {
        id: "start",
        kind: "trigger",
        config: {
          kind: "reviews_waiting",
          ontology_id: "ont_acme_contracts",
          at_least: atLeast,
        },
        position: at(0),
      },
      step("email", "notify", { message: "Reviews are waiting" }, 150),
    ]);
  const id = await waiting("Reviews waiting", open);
  const runs = page.getByRole("list", { name: "Runs" });
  const fired = runs.getByRole("link", {
    name: /to review in “Customer contracts”/,
  });
  // The load current when it was turned on fires it, once.
  await page.goto(`/agents/${id}?tab=runs`);
  await expect(
    runs.getByRole("link", {
      name: new RegExp(`${open} to review in “Customer contracts”`),
    }),
  ).toHaveCount(1, { timeout: 20_000 });
  await fired.click();
  await ended(page, "Succeeded");
  await page.reload();
  await expect(fired).toHaveCount(1);

  // One card decided takes the count under it, which arms it again; a
  // second hedged contract read into the current load takes it past.
  await page.goto("/ontology/ont_acme_contracts/review");
  await page
    .getByRole("article")
    .getByRole("button", { name: "Reject" })
    .first()
    .click();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Rejected." }),
  ).toBeVisible();
  await page.goto(`/agents/${id}?tab=runs`);
  await expect(fired).toHaveCount(1);
  await uploadInData(page, [
    file("second.md", HEDGED.replace("# Hedged deal", "# Second hedged deal")),
  ]);
  await expect
    .poll(
      async () => {
        await page.goto(`/agents/${id}?tab=runs`);
        await expect(fired.first()).toBeVisible();
        return fired.count();
      },
      { timeout: 30_000 },
    )
    .toBe(2);

  // Under its threshold, or while the index is still counting, nothing runs.
  const high = await waiting("Thousands waiting", 10_000);
  await page.goto(`/agents/${high}?tab=runs`);
  await expect(page.getByText("No runs yet")).toBeVisible();
  await mock.configure({ reviewIndexing: true });
  const counting = await waiting("While counting", 1);
  await page.goto(`/agents/${counting}?tab=runs`);
  await expect(page.getByText("No runs yet")).toBeVisible();
  await page.reload();
  await expect(page.getByText("No runs yet")).toBeVisible();
});

test("the walk's link drafts the reviews digest on the ontology it names, whose threshold can be emptied and retyped", async ({
  page,
}) => {
  await signIn(page);
  const drafted = canvas(page);
  // An id the workspace lacks drafts on its first ontology.
  await page.goto("/agents/new?template=reviews-digest&ontology=ont_nope");
  await expect(drafted).toContainText(
    "At least 50 cards wait for review in “Customer contracts”",
  );
  // Sales graph isn't the first: the draft is on the one the link names.
  await page.goto(
    "/agents/new?template=reviews-digest&ontology=ont_acme_sales",
  );
  await expect(drafted).toContainText(
    "At least 50 cards wait for review in “Sales graph”",
  );
  await canvas(page)
    .locator(".react-flow__node")
    .filter({ hasText: "cards wait for review" })
    .click();
  const atLeast = inspector(page).getByRole("spinbutton", {
    name: "Cards to review, at least",
  });
  await expect(atLeast).toHaveValue("50");
  // Emptied, it stays empty: 200 typed is 200, not 1200.
  await atLeast.press("End");
  await atLeast.press("Backspace");
  await atLeast.press("Backspace");
  await expect(atLeast).toHaveValue("");
  await atLeast.pressSequentially("200");
  await expect(atLeast).toHaveValue("200");
  // Left empty, it shows the number kept.
  await atLeast.fill("");
  await atLeast.blur();
  await expect(atLeast).toHaveValue("200");
  await inspector(page)
    .getByRole("button", { name: "Back to the summary" })
    .click();
  await expect(drafted).toContainText(
    "At least 200 cards wait for review in “Sales graph”",
  );
});

test("waits for the load its step started, and skips the sync another automation it set off started, saying why", async ({
  page,
}) => {
  await mock.configure({ automationStepMs: 100, loadStepMs: 100 });
  await signIn(page);
  // One loads Renewals after Stripe syncs; the other syncs Stripe after
  // Renewals loads: each would set the other off for ever.
  const loader = await make(page, "Load after Stripe", [
    {
      id: "start",
      kind: "trigger",
      config: {
        kind: "sync_finished",
        connector_id: "conn_acme_stripe",
        outcome: "succeeded",
      },
      position: at(0),
    },
    step(
      "load",
      "action",
      { operation: "create_load", ontology_id: "ont_acme_renewals" },
      150,
    ),
  ]);
  await make(page, "Sync after Renewals", [
    {
      id: "start",
      kind: "trigger",
      config: { kind: "load_ready", ontology_id: "ont_acme_renewals" },
      position: at(0),
    },
    step(
      "sync",
      "action",
      { operation: "sync_connector", connector_id: "conn_acme_stripe" },
      150,
    ),
  ]);
  await page.goto("/data/connections/conn_acme_stripe");
  await page.getByRole("button", { name: "Sync now" }).click();

  // The person's sync runs the loader, whose step waits for its load.
  await page.goto(`/automations/${loader}?tab=runs`);
  const runs = page.getByRole("list", { name: "Runs" });
  await expect(runs.getByRole("link")).toHaveCount(1, { timeout: 20_000 });
  await runs.getByRole("link").first().click();
  await ended(page, "Succeeded");
  await expect(steps(page).getByRole("listitem").nth(1)).toContainText(
    "Loaded its ontology's current version: the load is ready.",
  );

  // The load ran the other, whose sync would run the loader again: skipped.
  await page.goto(`/automations/${loader}?tab=runs`);
  await expect(runs.getByRole("link")).toHaveCount(2, { timeout: 30_000 });
  await runs.getByRole("link").first().click();
  await expect(
    inspector(page).getByText(
      "Skipped: the sync was started by an agent this one set off; running on it would loop.",
    ),
  ).toBeVisible();
});

test("pauses after three failed runs in a row, and says why", async ({
  page,
}) => {
  await mock.configure({
    automationStepMs: 100,
    agentStepMs: 60,
    agentOutcome: "fail",
  });
  await signIn(page);
  const id = await make(page, "Summaries", [
    manual,
    step(
      "ask",
      "assistant",
      { instruction: "Summarise overdue invoices." },
      150,
    ),
    step("tell", "notify", { message: "" }, 300),
  ]);
  for (let i = 0; i < 3; i++) {
    await page.goto(`/agents/${id}`);
    await page.getByRole("button", { name: "Run now" }).click();
    await ended(page, "Failed");
    await expect(
      inspector(page).getByText(/^It failed\. The assistant step "ask" failed/),
    ).toBeVisible();
    await expect(steps(page).getByRole("listitem").nth(1)).toContainText(
      "The model failed: overloaded.",
    );
    await expect(steps(page).getByRole("listitem").nth(2)).toContainText(
      "Not run",
    );
    await expect(
      page
        .getByRole("region", {
          name: "Its steps on a canvas, coloured by how each went",
        })
        .locator(".au-node--failed"),
    ).toHaveCount(1);
  }
  await page.goto(`/agents/${id}`);
  await expect(
    inspector(page).getByText(
      "Paused after 3 failed runs in a row. Fix what failed, then resume it.",
    ),
  ).toBeVisible();
  await expect(
    inspector(page).getByText(/^The last one failed because:/),
  ).toBeVisible();
  await expect(inspector(page).locator(".hf-status").first()).toHaveText(
    "Paused after failures",
  );
  await mock.configure({ agentOutcome: "" as never });
  await live(page).click();
  await expect(live(page)).toBeChecked();
});

test("leaves an action the owner didn't approve on the run, for them to run", async ({
  page,
  browser,
}) => {
  await mock.configure({
    automationStepMs: 100,
    agentStepMs: 60,
    loadStepMs: 100,
  });
  await signIn(page);
  const id = await make(page, "Load contracts", [
    manual,
    step(
      "ask",
      "assistant",
      { instruction: "Load Customer contracts and report what it holds." },
      150,
    ),
  ]);
  await page.goto(`/agents/${id}`);
  await page.getByRole("button", { name: "Run now" }).click();
  await ended(page, "Succeeded");
  await expect(
    inspector(page).getByText("One action it prepared waits for you:"),
  ).toBeVisible();
  // The overview counts it for its owner; another member counts the run
  // only, as they don't see what it prepared.
  const waiting = (p: Page) =>
    p
      .locator(".au-stat")
      .filter({ hasText: "Waiting for someone" })
      .locator("dd")
      .first();
  await page.goto("/settings/observability");
  await expect(waiting(page)).toHaveText("1");
  const context = await browser.newContext();
  const alan = await context.newPage();
  await signIn(alan, "alan@example.com");
  await alan.goto("/settings/observability");
  await expect(
    alan.locator(".au-stat").filter({ hasText: "Runs" }).locator("dd").first(),
  ).toHaveText("1");
  await expect(waiting(alan)).toHaveText("0");
  await context.close();
  await page.goto(`/agents/${id}?tab=runs`);
  await page.getByRole("list", { name: "Runs" }).getByRole("link").click();
  await ended(page, "Succeeded");
  const card = inspector(page).getByRole("region", {
    name: /^Action: Load v3 of “Customer contracts”/,
  });
  await card.getByRole("button", { name: "Load", exact: true }).click();
  await expect(card.getByText("Ran", { exact: true })).toBeVisible();
});

test("shows another member its steps and how far a run went, never what it found, and lets them change nothing", async ({
  page,
  browser,
}) => {
  await mock.configure({ automationStepMs: 100, agentStepMs: 60 });
  await signIn(page);
  const id = await make(page, "Ada's summary", [
    manual,
    step(
      "ask",
      "assistant",
      { instruction: "Summarise overdue invoices." },
      150,
    ),
  ]);
  const run = (
    await postToWfe(page, `${A}/${id}:run`, { clientToken: "member" })
  ).run.id as string;
  await page.goto(`/agents/${id}/runs/${run}`);
  await ended(page, "Succeeded");

  const context = await browser.newContext();
  const alan = await context.newPage();
  await signIn(alan, "alan@example.com");
  await alan.goto(`/agents/${id}`);
  await expect(title(alan, "Ada's summary")).toBeVisible();
  for (const name of ["Run now", "Rename Ada's summary", "Add step"])
    await expect(alan.getByRole("button", { name })).toHaveCount(0);
  await expect(live(alan)).toBeDisabled();
  // Off, it still says why, to a screen reader and on a tap.
  await expect(live(alan)).toHaveAccessibleDescription(
    "Only its owner, or an owner or admin, pauses it",
  );
  // Playwright waits for an enabled element; a person's tap doesn't.
  await live(alan).click({ force: true });
  await expect(live(alan)).toBeChecked();
  await expect(
    alan.getByRole("status").filter({
      hasText: "Only its owner, or an owner or admin, pauses it.",
    }),
  ).toBeVisible();
  // The tap asked nothing of the WFE: nothing was refused.
  await expect(alan.locator(".au-strip.is-danger")).toHaveCount(0);
  await expect(inspector(alan).getByText("Another member")).toBeVisible();
  await canvas(alan)
    .locator(".react-flow__node")
    .filter({ hasText: "Summarise overdue invoices." })
    .click();
  await expect(alan.getByLabel("What should it do?")).toBeDisabled();
  await expect(
    inspector(alan).getByText("Only its owner changes its steps"),
  ).toBeVisible();
  await alan.getByRole("tab", { name: "Settings" }).click();
  await expect(alan.getByRole("textbox", { name: "Name" })).toHaveAttribute(
    "readonly",
    "",
  );
  await expect(alan.getByRole("button", { name: "Delete agent" })).toHaveCount(
    0,
  );
  await alan.goto(`/agents/${id}/runs/${run}`);
  await ended(alan, "Succeeded");
  await expect(inspector(alan).getByText("What Founder reported")).toHaveCount(
    0,
  );
  // On the Workbench, the run's steps: never the Founder step's calls,
  // whose turn is its owner's.
  await alan.goto(`/agents/${id}/runs/${run}?view=timeline`);
  await alan
    .getByRole("region", { name: "Timeline" })
    .getByRole("button", { name: /^Ask Founder/ })
    .click();
  await expect(
    inspector(alan).getByRole("list", { name: "The run’s steps" }),
  ).toBeVisible();
  await expect(
    inspector(alan).getByRole("list", { name: "What it did" }),
  ).toHaveCount(0);
  // Their own, they may make.
  await alan.goto("/agents");
  await expect(
    alan
      .getByRole("region", { name: "Agents" })
      .getByRole("link", { name: "New agent" }),
  ).toBeVisible();
  await context.close();
});

test("on a phone the Editor tab is the outline, which edits the steps, and the inspector is a sheet", async ({
  browser,
}) => {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 },
    isMobile: true,
    hasTouch: true,
  });
  const page = await context.newPage();
  await signIn(page);
  const id = await make(page, "Phone check", [
    manual,
    step("ask", "assistant", { instruction: "Count the invoices." }, 150),
  ]);
  await page.goto(`/agents/${id}`);
  const outline = page.getByRole("list", { name: "Steps" });
  await expect(outline.getByRole("listitem")).toHaveCount(2);
  await expect(canvas(page)).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Add step" })).toHaveCount(0);
  await expect(inspector(page)).toHaveCount(0);
  // Its kind leads its name: the trigger's "Then:" names it too.
  await outline.getByRole("button", { name: /^Founder / }).tap();
  const sheet = page.getByRole("dialog", { name: "Step" });
  await expect(sheet.getByLabel("What should it do?")).toHaveValue(
    "Count the invoices.",
  );
  await sheet.getByRole("button", { name: "Close" }).click();
  await page
    .getByRole("button", { name: /^Change the step: Ask Founder/ })
    .click();
  await page.getByRole("menuitem", { name: "Email me" }).click();
  // The step it added opens in the sheet.
  await expect(
    page.getByRole("dialog", { name: "Step" }).getByLabel("Subject (optional)"),
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(
    page.getByRole("list", { name: "Steps" }).getByRole("listitem"),
  ).toHaveCount(3);
  await expect(
    page.getByRole("button", { name: "Review and save" }),
  ).toBeVisible();
  await context.close();
});

test("Founder sets one up from a card its person runs, in the dock", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 60 });
  await signIn(page);
  await page.goto("/agents");
  // ⌘J, once the shell (whose Founder button it presses) is on screen.
  await expect(
    page
      .getByRole("button", { name: "Founder side chat", exact: true })
      .filter({ visible: true })
      .first(),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+j");
  const dock = page.getByRole("complementary", { name: "Founder" });
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill(
      "Every Monday at 9, sync Stripe and email me a summary of overdue invoices.",
    );
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  const card = dock.getByRole("region", {
    name: /^Action: Set up the agent/,
  });
  await expect(card).toBeVisible({ timeout: 20_000 });
  const unattended = card.getByRole("list", { name: "Steps it approves" });
  await expect(unattended.getByRole("listitem")).toHaveCount(4);
  await expect(unattended).toContainText("Sync “Stripe”");
  await expect(unattended).toContainText("When every Monday at 09:00");
  await card.getByRole("button", { name: "Create and turn on" }).click();
  await expect(card.getByText("Ran", { exact: true })).toBeVisible();
  // The sidebar's list reads it again.
  await expect(
    page
      .getByRole("navigation", { name: "Agents" })
      .getByRole("link", { name: /Weekly summary/ }),
  ).toBeVisible();
  await dock.getByRole("link", { name: /\/agents\/aut_/ }).click();
  await expect(live(page)).toBeChecked();
  await expect(page.getByRole("navigation", { name: "Agents" })).toContainText(
    "Weekly summary",
  );
});

test.describe("in the browser's time zone", () => {
  test.use({ timezoneId: "America/New_York" });

  test("the Assistant schedules a weekly one without asking for a zone, said in words", async ({
    page,
  }) => {
    await mock.configure({ agentStepMs: 60 });
    await signIn(page);
    await page.goto("/agents/new");
    await page
      .getByRole("textbox", { name: "Message" })
      .fill(
        "Every Monday at 8am, give me a summary of overdue invoices from Customer contracts.",
      );
    await page.getByRole("button", { name: "Send", exact: true }).click();
    const card = page.getByRole("region", {
      name: /^Action: Set up the agent/,
    });
    await expect(card).toBeVisible({ timeout: 20_000 });
    // No question about the zone: the browser's went with the message.
    await expect(page.getByRole("radiogroup")).toHaveCount(0);
    const steps = card.getByRole("list", { name: "Steps it approves" });
    await expect(steps).toContainText(
      "When every Monday at 08:00 New York time",
    );
    await expect(steps).not.toContainText("America/New_York");
    // Its instruction names the ontology, never its id.
    await expect(steps).toContainText("the Customer contracts ontology");
    await expect(steps).not.toContainText(
      /\bont_\w+|\b[0-9A-HJKMNP-TV-Z]{26}\b/,
    );
    await card.getByRole("button", { name: "Create and turn on" }).click();
    await expect(page).toHaveURL(/\/agents\/aut_[^/?]+$/);
    await expect(inspector(page).locator(".au-side-facts")).toContainText(
      "Every Monday at 08:00 New York time",
    );
    // The Assistant step's inspector shows its instruction once: in its box.
    await canvas(page)
      .locator(".react-flow__node")
      .filter({ hasText: /Ask Founder/ })
      .click();
    const instruction = inspector(page).getByLabel("What should it do?");
    await expect(instruction).toHaveValue(
      /^Read the current load of the Customer contracts ontology\./,
    );
    await expect(inspector(page).getByText(/^Ask Founder: “/)).toHaveCount(0);
    // Its trigger's zone picker says the zone in words.
    await canvas(page)
      .locator(".react-flow__node")
      .filter({ hasText: "every Monday at 08:00" })
      .click();
    await expect(
      inspector(page).getByRole("combobox", { name: "Time zone" }),
    ).toContainText(/New York · GMT−[45]/);
  });
});

test("a long Founder instruction reads in a line in its steps as a list, whole only where it is opened", async ({
  page,
}) => {
  const instruction = `Every Monday, review what changed in the ontology over the last week. ${"Then list each new customer, each changed invoice and anything unusual, with why it matters. ".repeat(6)}`;
  await signIn(page);
  const id = await make(page, "Weekly changes email", [
    manual,
    step("ask", "assistant", { instruction }, 150),
    step("tell", "notify", { message: "Weekly changes" }, 300),
  ]);
  await page.goto(`/agents/${id}`);
  // Without a description, its summary says nothing of its steps: the
  // canvas draws them.
  await expect(inspector(page).locator(".au-summary-head")).toBeVisible();
  await expect(inspector(page).locator(".au-summary-text")).toHaveCount(0);
  // As a list, its first sentence, never the whole instruction.
  const asList = page.getByRole("button", { name: "Steps as a list" });
  await asList.focus();
  await page.keyboard.press("Enter");
  const listed = page.getByRole("list", { name: "Steps" });
  await expect(listed.getByRole("listitem")).toHaveCount(3);
  const line = listed.getByRole("button", {
    name: /^Founder Ask Founder: “Every Monday, review what changed in the ontology over the last week\.”/,
  });
  await expect(line).toBeVisible();
  await expect(
    page.getByText(/Then list each new customer/).filter({ visible: true }),
  ).toHaveCount(0);
  // A step's line opens it, its instruction whole in its box.
  await line.click();
  await expect(inspector(page).getByLabel("What should it do?")).toHaveValue(
    instruction.trim(),
  );

  // With a description, the summary is that alone.
  const described = await make(page, "Described", [
    manual,
    step("ask", "assistant", { instruction }, 150),
  ]);
  const read = await readAutomation(page, described);
  const patched = await page.request.patch(`/papi${A}/${described}`, {
    data: {
      expectedRevision: read.revision,
      description: "What the team reads every Monday.",
    },
    headers: {
      origin: new URL(page.url()).origin,
      "x-helix-csrf": await csrfToken(page),
    },
  });
  expect(patched.status(), await patched.text()).toBe(200);
  await page.goto(`/agents/${described}`);
  await expect(inspector(page).locator(".au-summary-text")).toHaveText(
    "What the team reads every Monday.",
  );

  // Approving shows every step whole, each in a block of its own.
  await page.goto(`/agents/${id}`);
  await canvas(page)
    .locator(".react-flow__node")
    .filter({ hasText: "Email you" })
    .click();
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Email me" }).click();
  await page.getByRole("button", { name: "Review and save" }).click();
  const review = page.getByRole("dialog", {
    name: "Review what runs unattended",
  });
  // Its sentence, a line of each; its steps, whole.
  await expect(review.locator(".au-sentence")).toContainText(
    "ask Founder: “Every Monday, review what changed in the ontology over the last week.”",
  );
  await expect(review.locator(".au-sentence")).not.toContainText(
    "Then list each new customer",
  );
  await expect(
    review
      .getByRole("list", { name: "Steps that run unattended" })
      .getByText(/Then list each new customer/),
  ).toBeVisible();
});

test("steps moved on the canvas save on their own, keep its approval, and stay where they were put", async ({
  page,
}) => {
  await signIn(page);
  const id = await make(page, "Moved steps", [
    manual,
    step("tell", "notify", { message: "Done" }, 150),
  ]);
  await page.goto(`/agents/${id}`);
  await expect(live(page)).toBeChecked();
  const tell = canvas(page)
    .locator(".react-flow__node")
    .filter({ hasText: "Email you" });
  await expect(tell).toHaveCSS("transform", "matrix(1, 0, 0, 1, 0, 150)");
  // Dragged up beside what starts it: a row, joined straight across.
  const box = (await tell.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + 12);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width / 2 + 320, box.y + 12 - 150, {
    steps: 10,
  });
  await page.mouse.up();
  await expect(
    page.getByRole("status").getByText("Layout saved"),
  ).toBeVisible();
  // No draft: nothing to review, and still live.
  await expect(page.getByText("Unsaved changes")).toHaveCount(0);
  await expect(live(page)).toBeChecked();
  const moved = await tell.evaluate((n) => getComputedStyle(n).transform);
  expect(moved).not.toBe("matrix(1, 0, 0, 1, 0, 150)");

  // Away and back: where it was put.
  await page.goto("/agents");
  await page.goto(`/agents/${id}`);
  await expect(tell).toHaveCSS("transform", moved);
  await expect(live(page)).toBeChecked();
  const saved = await readAutomation(page, id);
  expect(saved.status).toBe("active");
  expect(saved.approvedSpecRevision).toBe(saved.specRevision);

  // A step change stays a draft while a move still saves on its own.
  await tell.click();
  await page.getByLabel("Subject (optional)").fill("Changed");
  await expect(page.getByText("Unsaved changes")).toBeVisible();
  await page.getByRole("button", { name: "Tidy the layout" }).click();
  await expect(
    page.getByRole("status").getByText("Layout saved"),
  ).toBeVisible();
  await page.goto("/agents");
  await page.goto(`/agents/${id}`);
  await expect(tell).toHaveCSS("transform", "matrix(1, 0, 0, 1, 0, 150)");
  await expect(tell).toContainText("Email you “Done”");
  await expect(live(page)).toBeChecked();
});

test("the Timeline lays a run out by branch, and the Workbench shows a Founder step", async ({
  page,
}) => {
  await mock.configure({ automationStepMs: 100, agentStepMs: 60 });
  await signIn(page);
  const ask = step(
    "ask",
    "assistant",
    {
      instruction: "Does any contract renew this month?",
      allow: [{ operation: "create_load", ontology_id: "ont_acme_contracts" }],
    },
    150,
  );
  const check = step(
    "check",
    "condition",
    { check: "answer", equals: "yes" },
    300,
  );
  const tell = step("tell", "notify", { message: "Renewals due" }, 450);
  const load = step(
    "load",
    "action",
    { operation: "create_load", ontology_id: "ont_acme_contracts" },
    450,
  );
  const id = await make(
    page,
    "Renewal check",
    [manual, ask, check, tell, load],
    [
      { from: "start", to: "ask" },
      { from: "ask", to: "check" },
      { from: "check", to: "tell", branch: "true" },
      { from: "check", to: "load", branch: "false" },
    ],
  );
  const run = (await postToWfe(page, `${A}/${id}:run`, { clientToken: "b1" }))
    .run;
  await expect
    .poll(async () => (await readAutomation(page, id)).lastRun?.status, {
      timeout: 20_000,
    })
    .toBe("succeeded");

  // The Timeline: the branch taken and the one not, and the spend.
  await page.goto(`/agents/${id}/runs/${run.id}`);
  await page.getByRole("radio", { name: "Timeline" }).click();
  await expect(page).toHaveURL(/\?view=timeline$/);
  const timeline = page.getByRole("region", { name: "Timeline" });
  await expect(timeline.getByRole("group", { name: "When met" })).toBeVisible();
  await expect(
    timeline.getByRole("group", { name: "Otherwise: not taken" }),
  ).toBeVisible();
  await expect(
    timeline.getByRole("button", { name: /^If the answer is yes, Done/ }),
  ).toBeVisible();
  // A step on the branch not taken says so.
  await expect(
    timeline.getByRole("button", {
      name: /^Load the current version.*, Not taken$/,
    }),
  ).toBeVisible();
  // Only the Founder step spends, so only it has a row.
  await expect(
    timeline.getByRole("region", { name: "Spend" }).getByRole("meter"),
  ).toHaveCount(1);
  // Run now keeps the Timeline.
  await page.getByRole("button", { name: "Run now" }).click();
  await expect(page).toHaveURL(/\/runs\/arun_[^?]+\?view=timeline$/);
  await expect(timeline).toBeVisible();

  // The Workbench: who asked, what Founder did, what it works on.
  await timeline.getByRole("button", { name: /^Ask Founder/ }).click();
  await expect(
    inspector(page).getByRole("region", { name: "What started it" }),
  ).toContainText("Does any contract renew this month?");
  await expect(
    inspector(page).getByRole("list", { name: "What it did" }),
  ).toContainText("Listed the ontologies", { timeout: 20_000 });
  await expect(
    inspector(page).getByRole("region", { name: "The step" }),
  ).toContainText(/claude-sonnet-5-5.*\d+ tool calls?/, { timeout: 20_000 });
  await expect(
    inspector(page).getByRole("list", { name: "What it works on" }),
  ).toContainText("Customer contracts");
});

test("sizes the inspector and the runs list by their edges, keeps them, and leaves the canvas its least width", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await signIn(page);
  const id = await make(page, "Widths", [
    manual,
    step("tell", "notify", { message: "Hi" }, 150),
  ]);
  await page.goto(`/agents/${id}?tab=runs`);
  const runsList = page.getByRole("complementary", { name: "Its runs" }),
    side = inspector(page).getByRole("separator", {
      name: "Resize inspector",
    }),
    runs = runsList.getByRole("separator", { name: "Resize runs" }),
    stage = async () => (await page.locator(".au-stage").boundingBox())!.width,
    now = async (handle: typeof side) =>
      Number(await handle.getAttribute("aria-valuenow"));
  await expect(side).toHaveAttribute("aria-valuenow", "360");
  await expect(runs).toHaveAttribute("aria-valuenow", "300");
  await expect(runs).toHaveAttribute("aria-valuetext", "Runs 300 pixels");

  // Each widens to its bound or until the canvas keeps 360px, whichever
  // comes first: the runs list to its 420, then the inspector short of 560.
  await runs.focus();
  await page.keyboard.press("End");
  await expect(runs).toHaveAttribute("aria-valuenow", "420");
  await side.focus();
  await page.keyboard.press("End");
  await expect.poll(() => now(side)).toBeGreaterThan(360);
  expect(await now(side)).toBeLessThan(560);
  expect(await stage()).toBeGreaterThanOrEqual(359);

  // A drag of the runs list's edge follows the pointer; Escape puts it back.
  const box = (await runs.boundingBox())!,
    x = box.x + box.width / 2,
    y = box.y + box.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - 80, y, { steps: 2 });
  await expect(runs).toHaveAttribute("aria-valuenow", "340");
  await page.keyboard.press("Escape");
  await page.mouse.up();
  await expect(runs).toHaveAttribute("aria-valuenow", "420");
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - 120, y, { steps: 2 });
  await page.mouse.up();
  await expect(runs).toHaveAttribute("aria-valuenow", "300");

  // This browser keeps both; a double-click takes one back to its default.
  const kept = await now(side);
  await page.reload();
  await expect(runs).toHaveAttribute("aria-valuenow", "300");
  await expect(side).toHaveAttribute("aria-valuenow", String(kept));
  await side.dblclick();
  await expect(side).toHaveAttribute("aria-valuenow", "360");
});
