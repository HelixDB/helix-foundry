import type { Page } from "@playwright/test";
import {
  choose,
  expect,
  loadContracts,
  csrfToken,
  mock,
  postToWfe,
  signIn,
  test,
} from "./support/mock";

// Hunts: goals and hunts written on the ontology's overview, with the model's
// draft (AI builds) or the criteria builder (every build), confirmed only
// after what they would find is counted; suggested variants applied only on
// Confirm; Hunt now; and what a person who can't write goals sees.

const O = "/ontology/ont_acme_contracts";
const API = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts";
const goals = (page: Page) => page.getByRole("region", { name: "Goals" });
const dialog = (page: Page) => page.getByRole("dialog", { name: /goal/i });

/** Owner turns "Find decisions with AI" off or on in Settings › Decisions. */
async function setAi(page: Page, on: boolean) {
  await page.goto("/settings/decisions");
  const sw = page.getByRole("switch", { name: "Find decisions with AI" });
  await expect(sw).toBeEnabled();
  // A switch saves before it moves.
  if ((await sw.isChecked()) !== on) await sw.click();
  await expect(sw).toBeChecked({ checked: on });
}

async function startHunt(page: Page, text: string) {
  await page.goto(O);
  await goals(page).getByRole("button", { name: "New goal" }).click();
  await dialog(page).getByLabel("What are you looking for?").fill(text);
}

test.beforeEach(async ({ page }) => {
  await signIn(page);
  await loadContracts(page);
});

test("drafts a hunt from words, edits a value and confirms it", async ({
  page,
}) => {
  await startHunt(page, "Customers who went cold and came back");
  const d = dialog(page);
  await d.getByRole("button", { name: "Draft criteria" }).click();
  // The criteria in words, each with how many it finds and who.
  const words = d.getByRole("region", { name: "What these criteria find" });
  await expect(words).toContainText("Customer");
  await expect(words.locator(".dg-count").first()).toContainText(
    /\d+ customers?/,
  );
  // Only values can be edited: a changed one is counted again.
  const value = d.getByRole("textbox", { name: "written_off_open status" });
  await expect(value).toHaveValue("uncollectible");
  await value.fill("void");
  await value.blur();
  await expect(words).toContainText("void");
  await d.getByRole("button", { name: "Confirm criteria" }).click();
  await expect(dialog(page)).toBeHidden();
  await expect(goals(page)).toContainText(
    "Customers who went cold and came back",
  );
  await expect(
    goals(page).getByText("Hunt", { exact: true }).first(),
  ).toBeVisible();
});

test("a draft the model could not make says why, and the builder is still there", async ({
  page,
}) => {
  await mock.configure({ findingsDraft: "cannot" });
  await startHunt(page, "Companies that raised after we passed");
  const d = dialog(page);
  await d.getByRole("button", { name: "Draft criteria" }).click();
  await expect(
    d.getByRole("status").filter({ hasText: "later-success data" }),
  ).toBeVisible();
  // The caveat that "Missed" needs dated later-success data.
  await expect(
    d.getByRole("note").filter({ hasText: "never “Missed”" }),
  ).toBeVisible();
  await d.getByRole("button", { name: "Build it myself" }).click();
  await expect(d.getByRole("group", { name: "Match 1" })).toBeVisible();
});

test("a success with nothing in it shows the data caveat", async ({ page }) => {
  await mock.configure({ findingsDraft: "unfilled" });
  await startHunt(page, "Customers who went cold");
  const d = dialog(page);
  await d.getByRole("button", { name: "Draft criteria" }).click();
  await expect(
    d.getByRole("note").filter({ hasText: "finds no dated rows" }),
  ).toBeVisible();
  await expect(d.getByText("No source fills this yet").first()).toBeVisible();
});

test("says when the month's budget is spent", async ({ page }) => {
  await mock.configure({ findingsSpent: true });
  await startHunt(page, "Customers who went cold");
  const d = dialog(page);
  await d.getByRole("button", { name: "Draft criteria" }).click();
  await expect(d.getByRole("alert")).toContainText(
    "budget for finding decisions is spent",
  );
  // The builder is still the way.
  await expect(
    d.getByRole("button", { name: "Build it myself" }),
  ).toBeVisible();
});

test("says when a person's drafts for the hour are used", async ({ page }) => {
  // Drafts already made count (the mock keeps them across tests): draft
  // until the hour's are used.
  for (let i = 0; i < 7; i++) {
    const res = await page.request.post(`/papi${API}/goals:draft-hunt`, {
      data: { text: "Customers who went cold" },
      headers: {
        origin: new URL(page.url()).origin,
        "x-helix-csrf": await csrfToken(page),
      },
    });
    if (res.status() === 429) break;
  }
  await startHunt(page, "Customers who went cold");
  const d = dialog(page);
  await d.getByRole("button", { name: "Draft criteria" }).click();
  await expect(d.getByRole("alert")).toContainText("5 an hour");
  await expect(d.getByRole("alert")).toContainText("20 a day");
});

test("builds a hunt by hand, counted as it grows, and confirms it", async ({
  page,
}) => {
  await setAi(page, false);
  await startHunt(page, "Customers whose contracts ended");
  const d = dialog(page);
  // The workspace's AI is off: the builder is the way.
  await expect(d.getByText("Drafting from your words needs")).toBeVisible();
  await choose(d.getByRole("combobox", { name: "Looking for" }), "Customer");
  const match = d.getByRole("group", { name: "Match 1" });
  await choose(
    match.getByRole("combobox", { name: "Customer property" }),
    "currency",
  );
  await match.getByLabel("currency value").fill("usd");
  await match.getByRole("button", { name: "Add condition" }).click();
  await expect(match).toContainText("Customer.currency is usd");
  // Nothing is counted until every criterion can be read.
  await expect(d).toContainText("Choose a date column for anchor_1");
  // "Passed on": a customer's contract, dated by when it was signed.
  const anchor = d.getByRole("group", { name: "Passed on" });
  await choose(
    anchor.getByRole("combobox", { name: "Follow a link" }),
    "← signed_with Contract",
  );
  await choose(
    anchor.getByRole("combobox", { name: "Date column" }),
    "Contract.signed_on",
  );
  await expect(match.locator(".dg-count")).toContainText(/\d+ customers?/);
  await expect(anchor.locator(".dg-count")).toContainText(/\d+ customers?/);
  await d
    .getByRole("textbox", { name: "What are you looking for?" })
    .fill("Customers whose contracts ended");
  await d.getByRole("button", { name: "Confirm criteria" }).click();
  await expect(dialog(page)).toBeHidden();
  await expect(goals(page)).toContainText("Customers whose contracts ended");
});

test("Hunt now runs once a day and says how the last hunt went", async ({
  page,
}) => {
  await mock.configure({ findingsHunt: "no_ai" });
  await page.goto(O);
  const hunt = goals(page)
    .getByRole("article")
    .filter({ hasText: "written off and never chased" });
  await expect(hunt).toContainText("Reached all 13");
  await hunt.getByRole("button", { name: "Hunt now" }).click();
  await expect(hunt).toContainText("the AI hunter was off");
  await hunt.getByRole("button", { name: "Hunt now" }).click();
  await expect(page.getByText("last day")).toBeVisible();
});

test("a suggested variant waits for Confirm, which bumps the criteria's revision", async ({
  page,
}) => {
  await mock.configure({ findingsVariant: true });
  await page.goto(O);
  const hunt = goals(page)
    .getByRole("article")
    .filter({ hasText: "written off and never chased" });
  const variant = hunt.getByRole("group", { name: "Suggested change" });
  await expect(variant).toContainText("Suggested: +8 customers");
  // Nothing changed yet: the criteria still read as before.
  const criteria = hunt.locator(".dg-words");
  await expect(criteria).not.toContainText("void");
  await variant.getByRole("button", { name: "Confirm" }).click();
  await expect(variant).toBeHidden();
  await expect(criteria).toContainText("status is void");
});

test("a dismissed variant is gone", async ({ page }) => {
  await mock.configure({ findingsVariant: true });
  await page.goto(O);
  const variant = goals(page).getByRole("group", { name: "Suggested change" });
  await variant.getByRole("button", { name: "Dismiss" }).click();
  await expect(variant).toBeHidden();
});

test("a metric is written with its target, and a goal can be archived", async ({
  page,
}) => {
  await page.goto(O);
  await goals(page).getByRole("button", { name: "New goal" }).click();
  const d = dialog(page);
  await d.getByRole("radio", { name: "Metric" }).click();
  await d
    .getByLabel("What do you want to watch?")
    .fill("Unpaid invoices to watch");
  await choose(d.getByRole("combobox", { name: "Type" }), "Invoice");
  await choose(d.getByRole("combobox", { name: "Invoice property" }), "status");
  await d.getByLabel("status value").fill("open");
  await d.getByRole("button", { name: "Add condition" }).click();
  await d.getByRole("checkbox", { name: "Set a target" }).check();
  await choose(d.getByRole("combobox", { name: "Direction" }), "Decrease to");
  await d.getByLabel("Target value").fill("5");
  await d.getByRole("button", { name: "Add goal" }).click();
  const card = goals(page)
    .getByRole("article")
    .filter({ hasText: "Unpaid invoices to watch" });
  await expect(card).toContainText("Decrease to 5");
  await card.getByRole("button", { name: "Archive" }).click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Archive" })
    .click();
  await expect(card).toBeHidden();
});

test("an owner or admin writes goals; limits are shown", async ({ page }) => {
  await page.goto(O);
  await expect(goals(page)).toContainText("2 of 10 goals in use");
  await expect(goals(page)).toContainText("At most 3 hunts in the workspace");
});

test("goal text from the server is shown as text", async ({ page }) => {
  await postToWfe(page, `${API}/goals`, {
    text: "<img src=x onerror=alert(1)> and <b>bold</b>",
  });
  await page.goto(O);
  await expect(goals(page)).toContainText(
    "<img src=x onerror=alert(1)> and <b>bold</b>",
  );
  await expect(goals(page).locator("img, b")).toHaveCount(0);
});

// The leads a hunt found (the Leads tab is Decisions'): one dismissed as
// already handled comes back when a success dated after it appears; one whose
// gap stopped holding reads "Acted on".
const D = "/decisions/ont_acme_contracts";
const main = (page: Page) => page.getByRole("main");
const lead = (page: Page, name: RegExp) =>
  main(page).getByRole("link", { name });

// Blocked by the mock's golden: the lead_shift state writes Silverbirch's gap
// value with an empty display, which the site refuses to read (a request to
// site-mock in the ledger). Everything else of the flow works.
test.fixme(
  "a lead dismissed as already handled comes back when a later success appears",
  async ({ page }) => {
    await page.goto(`${D}?tab=leads`);
    await lead(page, /Silverbirch Travel/).click();
    await main(page).getByRole("button", { name: "Dismiss" }).click();
    const why = page.getByRole("dialog", { name: "Dismiss this lead" });
    await why.getByRole("radio", { name: /^Already handled/ }).check();
    await why.getByRole("button", { name: "Dismiss" }).click();
    await expect(
      main(page).getByRole("button", { name: "Restore" }),
    ).toBeVisible({
      timeout: 15_000,
    });
    await page.goto(`${D}?tab=leads`);
    await expect(lead(page, /Silverbirch Travel/)).toHaveCount(0);
    // A paid invoice dated after the dismissal is a new round.
    await mock.configure({ findingsLeadShift: true });
    await page.goto(`${D}?tab=leads`);
    await expect(lead(page, /Silverbirch Travel/)).toBeVisible();
  },
);

test("a lead whose gap stopped holding is acted on", async ({ page }) => {
  // Vantor's lead is open first; its gap stops holding in the next run.
  await page.goto(`${D}?tab=leads`);
  await expect(lead(page, /Vantor/)).toBeVisible();
  await mock.configure({ findingsLeadActed: true });
  await page.goto(`${D}?tab=leads`);
  await expect(lead(page, /Vantor/)).toHaveCount(0);
  await page.getByRole("link", { name: "Show dismissed" }).click();
  const gone = main(page).getByRole("region", { name: "No longer holds" });
  await expect(gone).toContainText("Vantor");
  await expect(gone).toContainText("Acted on");
});
