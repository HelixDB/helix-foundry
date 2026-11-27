import { expect, loadContracts, mock, signIn, test } from "./support/mock";

// What surrounds goals: Settings › Decisions (the owner's switches, the AI
// cap, the excluded-server note, muted kinds), the overview's notice, an
// entity's lead chip, and what a member who may not write goals sees.

const O = "/ontology/ont_acme_contracts";
const X = "/explore/ont_acme_contracts";
const entity = (key: string) =>
  `${X}/entities/${Buffer.from(`Customer\0k:${key}`).toString("base64url")}`;

test.beforeEach(async ({ page }) => {
  await signIn(page);
  await loadContracts(page);
});

test("the owner turns finding decisions with AI off and on, and sets its cap", async ({
  page,
}) => {
  await page.goto("/settings/decisions");
  await expect(page.getByRole("tab", { name: "Decisions" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  const ai = page.getByRole("switch", { name: "Find decisions with AI" });
  await expect(ai).toBeChecked();
  await ai.click();
  await expect(ai).not.toBeChecked();
  await page.reload();
  await expect(
    page.getByRole("switch", { name: "Find decisions with AI" }),
  ).not.toBeChecked();
  await page.getByRole("switch", { name: "Find decisions with AI" }).click();
  await expect(
    page.getByRole("switch", { name: "Find decisions with AI" }),
  ).toBeChecked();
  const cap = page.getByRole("textbox", { name: "Monthly cap for AI" });
  await cap.fill("lots");
  await expect(
    page.getByText("Enter dollars, like 20 or 12.50."),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Save cap" })).toBeDisabled();
  await cap.fill("$12.50");
  await page.getByRole("button", { name: "Save cap" }).click();
  await expect(page.getByText(/of \$12\.50 spent this month/)).toBeVisible();
  // It was saved: a fresh read has it.
  await page.reload();
  await expect(
    page.getByRole("textbox", { name: "Monthly cap for AI" }),
  ).toHaveValue("12.5");
});

test("mutes and unmutes a kind of finding", async ({ page }) => {
  await page.goto("/settings/decisions");
  const mix = () => page.getByRole("checkbox", { name: "Mix", exact: true });
  await mix().click();
  await expect(mix()).toBeChecked();
  await page.reload();
  await expect(mix()).toBeChecked();
  await mix().click();
  await expect(mix()).not.toBeChecked();
});

test("a server that takes too few calls at once can't run the AI, and says so", async ({
  page,
}) => {
  await mock.configure({ findingsAgent: "excluded" });
  await page.goto("/settings/decisions");
  await expect(
    page.getByRole("switch", { name: "Find decisions with AI" }),
  ).toBeDisabled();
  await expect(
    page.getByText(/Insights, changes and leads still appear/),
  ).toBeVisible();
});

test("a member who is not an owner reads the settings and can't change them", async ({
  page,
}) => {
  await page.context().clearCookies();
  await page.goto("/login");
  await signIn(page, "alan@example.com");
  await page.goto("/settings/decisions");
  await expect(
    page.getByRole("switch", { name: "Find decisions with AI" }),
  ).toBeDisabled();
  await expect(
    page.getByText("An owner of this workspace changes these."),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Save cap" })).toHaveCount(0);
});

test("the overview says what is new, and Later hides it until more is", async ({
  page,
}) => {
  await page.goto(O);
  // The sidebar says it too (the same Later hides both): this one is the page's.
  const notice = page
    .getByRole("main")
    .getByRole("status")
    .filter({ hasText: /\d+ new leads/ });
  await expect(notice).toBeVisible();
  await notice.getByRole("button", { name: "Later" }).click();
  await expect(notice).toBeHidden();
  await page.reload();
  await expect(
    page.getByRole("status").filter({ hasText: "new leads" }),
  ).toHaveCount(0);
});

test("an entity's page offers its open lead", async ({ page }) => {
  await page.goto(entity("cus_MERRIW39"));
  await expect(
    page.getByRole("heading", { level: 1, name: "Merriweather Pharmacy Ltd" }),
  ).toBeVisible({ timeout: 15_000 });
  const chip = page.getByRole("link", {
    name: /^Open lead for Find customers whose invoices were written/,
  });
  await expect(chip).toBeVisible();
  await expect(chip).toHaveAttribute(
    "href",
    /\/decisions\/ont_acme_contracts\//,
  );
  // Someone with no lead has no chip.
  await page.goto(entity("cus_GLOBEX01"));
  await expect(
    page.getByRole("heading", { level: 1, name: "Globex Corporation" }),
  ).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("link", { name: /^Open lead for/ })).toHaveCount(
    0,
  );
});

test("a member who may not write goals sees them without controls", async ({
  page,
}) => {
  await page.context().clearCookies();
  await page.goto("/login");
  await signIn(page, "alan@example.com");
  await page.goto(O);
  const goals = page.getByRole("region", { name: "Goals" });
  await expect(goals).toContainText(
    "Find customers whose invoices were written off and never chased",
  );
  await expect(goals.getByRole("button", { name: "New goal" })).toHaveCount(0);
  await expect(goals.getByRole("button", { name: "Hunt now" })).toHaveCount(0);
  await expect(goals.getByRole("button", { name: "Archive" })).toHaveCount(0);
  await expect(goals.getByText(/goals in use/)).toHaveCount(0);
});

test("a restricted member reads a hunt's text alone and writes nothing", async ({
  page,
  browser,
}) => {
  // An owner shares Stripe with Eve, which holds part of Customer contracts.
  await page.goto("/settings/access?tab=people");
  await page.getByRole("button", { name: "Sources for Eve Adler" }).click();
  const sources = page.getByRole("dialog", { name: "Sources for Eve Adler" });
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
  await mock.configure({ findingsGrantee: "partial" });

  const eve = await (
    await browser.newContext({ viewport: { width: 1440, height: 900 } })
  ).newPage();
  await signIn(eve, "eve@example.com");
  await eve.goto("/decisions/ont_acme_contracts");
  const goals = eve.getByRole("region", { name: "Goals" });
  await expect(goals).toContainText(
    "Find customers whose invoices were written off and never chased",
  );
  await expect(goals.getByRole("button", { name: "New goal" })).toHaveCount(0);
  await expect(goals.getByRole("button", { name: "Hunt now" })).toHaveCount(0);
  // No criteria, no counts: she doesn't read every source they name, so the
  // hunt is its text alone.
  await expect(goals.getByText("Hunt", { exact: true })).toHaveCount(0);
  await expect(goals.getByText("Match")).toHaveCount(0);
  await expect(goals).not.toContainText("Reached");
  await eve.context().close();
});
