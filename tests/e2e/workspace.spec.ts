import type { Page } from "@playwright/test";
import {
  APP_ORIGIN,
  choose,
  createWorkspace,
  csrfToken,
  expect,
  mock,
  signIn,
  signInToNewWorkspace,
  test,
} from "./support/mock";

// The workspace area: settings (the Settings panel, general, members and
// invitations, plan and billing, usage, observability) and the account
// menu. Ada owns Acme, which is on Foundry
// Pro; Alan and Eve are members of it. Upgrades start from a new, Free workspace;
// switches between Pro and Max start from Acme.

// The shell's toast with this text (other status regions may be on screen).
const toast = (page: Page, text: string) =>
  page.locator(".hf-toast").filter({ hasText: text });

// The plan each checkout call asked for, in order.
function checkoutTiers(page: Page) {
  const tiers: unknown[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().endsWith("/foundry/plan:checkout"))
      tiers.push(r.postDataJSON()?.tier);
  });
  return tiers;
}

test("Settings › Usage draws its charts once the month replaces the dashes, and fits", async ({
  page,
}) => {
  let answer = () => {};
  const answered = new Promise<void>((resolve) => (answer = resolve));
  await page.route("**/papi/v1/workspaces/*/foundry/usage", async (route) => {
    await answered;
    const month = new Date().toISOString().slice(0, 7);
    await route.fulfill({
      json: {
        usage: {
          monthStart: `${month}-01T00:00:00Z`,
          totalUsdMicros: "170000",
          tasks: [
            {
              task: "FOUNDRY_USAGE_TASK_LOADS",
              spentUsdMicros: "130000",
              capUsdMicros: "100000000",
            },
            // No cap: no bar, and no row of the caps' table.
            {
              task: "FOUNDRY_USAGE_TASK_QUESTIONS",
              spentUsdMicros: "40000",
            },
          ],
          days: [
            {
              day: `${month}-01T00:00:00Z`,
              task: "FOUNDRY_USAGE_TASK_LOADS",
              spentUsdMicros: "130000",
            },
            {
              day: `${month}-01T00:00:00Z`,
              task: "FOUNDRY_USAGE_TASK_QUESTIONS",
              spentUsdMicros: "40000",
            },
          ],
        },
      },
    });
  });
  await signIn(page);
  await page.goto("/settings/usage");
  const usage = page.locator(".wk-settings");
  await expect(usage.locator(".wk-usage-total")).toHaveText("—");
  answer();
  await expect(usage.locator(".wk-usage-total")).toHaveText("$0.17");
  // A rolling number's strips are windowed for scrolling too, not only for
  // paint: in a box one line tall, it scrolls nothing.
  expect(
    await usage.locator(".wk-usage-total .hf-roll").evaluate((roll) => {
      const box = document.createElement("div");
      box.style.cssText = "overflow: auto; height: 40px";
      box.append(roll.cloneNode(true));
      document.body.append(box);
      const past = box.scrollHeight - box.clientHeight;
      box.remove();
      return past;
    }),
  ).toBe(0);
  // The first day's bar stacks both tasks; a table says it for screen
  // readers.
  const days = page.getByRole("table", {
    name: "AI spend by UTC day this month",
  });
  await expect(days.getByRole("row").nth(1)).toHaveText(
    /\$0\.13\$0\.04\$0\.17$/,
  );
  await expect(
    usage.locator(".wk-usage-bar-series .recharts-rectangle"),
  ).toHaveCount(2);
  // Loads' cap, labelled with its value and what is used.
  await expect(usage.locator(".wk-usage-cap-value")).toHaveText([
    "$0.13 of $100.00 · 0% used",
  ]);
  await expect(
    page
      .getByRole("table", { name: "Spend against each monthly cap" })
      .getByRole("row"),
  ).toHaveCount(2);
  expect(await usage.evaluate((m) => m.scrollWidth - m.clientWidth)).toBe(0);
  // The tables are heard, not seen: they take no room, so the page scrolls
  // no further than what shows.
  for (const table of await page.locator("table").all())
    expect(
      await table.evaluate((t) => t.closest(".hf-sr-only")?.clientHeight),
    ).toBeLessThanOrEqual(1);
  // A bar's tooltip has its exact values.
  await usage
    .locator(".wk-usage-bar-series .recharts-rectangle")
    .first()
    .hover();
  await expect(usage.locator(".hf-chart-tip")).toContainText("$0.17Total");
  // Each chart is named and in the accessibility tree, so the keyboard's
  // focus never lands on something hidden from screen readers.
  for (const name of [
    "AI spend by UTC day: arrow keys move between days",
    "Spend against each monthly cap: arrow keys move between caps",
  ]) {
    const chart = page.getByRole("application", { name });
    await chart.focus();
    await expect(chart).toBeFocused();
  }
  await expect(usage.locator("[aria-hidden] .recharts-surface")).toHaveCount(0);
});

test("Settings › Usage says when the month came without its days", async ({
  page,
}) => {
  await page.route("**/papi/v1/workspaces/*/foundry/usage", (route) =>
    route.fulfill({
      json: {
        usage: {
          monthStart: `${new Date().toISOString().slice(0, 7)}-01T00:00:00Z`,
          totalUsdMicros: "17200000",
          tasks: [
            {
              task: "FOUNDRY_USAGE_TASK_LOADS",
              spentUsdMicros: "12400000",
              capUsdMicros: "100000000",
            },
            {
              task: "FOUNDRY_USAGE_TASK_QUESTIONS",
              spentUsdMicros: "4800000",
              capUsdMicros: "30000000",
            },
          ],
        },
      },
    }),
  );
  await signIn(page);
  await page.goto("/settings/usage");
  const usage = page.locator(".wk-settings");
  await expect(usage.locator(".wk-usage-total")).toHaveText("$17.20");
  await expect(usage.getByRole("status")).toHaveText(
    "Helix doesn’t report spend by day here yet: the total above and the caps below are this month’s.",
  );
  // No chart or table of zero days; the caps still show.
  await expect(usage.locator(".wk-usage-legend")).toHaveCount(0);
  await expect(
    page.getByRole("table", { name: "AI spend by UTC day this month" }),
  ).toHaveCount(0);
  await expect(usage.locator(".wk-usage-cap-value")).toHaveText([
    "$12.40 of $100.00 · 12% used",
    "$4.80 of $30.00 · 16% used",
  ]);
});

test("opens Settings from the account menu, its pages from the Settings panel", async ({
  page,
}) => {
  await signIn(page);
  await page
    .getByRole("button", { name: "Account and workspace: Acme" })
    .click();
  // The menu is who you are, the workspaces, Settings and Sign out: the
  // plan, members, usage and the theme are Settings' pages.
  const menu = page.getByRole("menu");
  await expect(menu).toContainText("Owner · ada@example.com");
  await expect(
    menu.getByRole("menuitemradio", { name: "Acme" }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(menu.getByRole("menuitem")).toHaveText([
    "All workspaces",
    "Create workspace",
    "Settings",
    "Sign out",
  ]);
  await page.getByRole("menuitem", { name: "Settings" }).click();
  await expect(page).toHaveURL(/\/settings$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "General" }),
  ).toBeVisible();
  const panel = page.getByRole("navigation", { name: "Settings pages" });
  await expect(panel.getByRole("heading")).toHaveText([
    "Personal",
    "Workspace",
    "Billing & usage",
  ]);
  await expect(panel.getByRole("link")).toHaveText([
    "Appearance",
    "Threads",
    "General",
    "Members",
    "Roles",
    "Access",
    "Security",
    "Connected apps",
    "AI models",
    "Observability",
    "Plan",
    "Usage",
    "Limits",
  ]);
  await expect(panel.getByRole("link", { name: "General" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  // The sidebar's page previews keep pages rendered, hidden: read the page's own.
  const facts = page.getByRole("main").locator(".wk-settings");
  await expect(facts).toContainText("Acme");
  await expect(facts).toContainText("acme");
  // Created in the stamp's default region, one the WFE accepts.
  await expect(facts).toContainText("us-east-2");
  await expect(facts).toContainText("Owner");

  // General holds People enrichment's setting.
  await expect(
    facts.getByRole("heading", { name: "People enrichment" }),
  ).toBeVisible();

  // Each is a page: the URL follows, and reloading keeps it. Plan is
  // /settings/billing, where Stripe Checkout returns.
  await panel.getByRole("link", { name: "Plan", exact: true }).click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await page.reload();
  await expect(
    page.getByRole("heading", { level: 1, name: "Plan" }),
  ).toBeVisible();
  await expect(
    panel.getByRole("link", { name: "Plan", exact: true }),
  ).toHaveAttribute("aria-current", "page");

  // Usage: this month's AI spend by day, then each task against its cap.
  await panel.getByRole("link", { name: "Usage" }).click();
  await expect(page).toHaveURL(/\/settings\/usage$/);
  await expect(
    page.getByRole("main").locator(".wk-usage-legend li"),
  ).toHaveText(["Loads", "Questions"]);
  await expect(page.getByRole("main").locator(".wk-usage-cap-name")).toHaveText(
    [
      "Loads",
      "API sources",
      "Questions",
      "Run assessments",
      "Review suggestions",
      "PDFs read with AI",
    ],
  );
  await expect(
    page.getByRole("main").locator(".wk-usage-cap-value"),
  ).toHaveText([
    /^<?\$[\d.]+ of \$100\.00 · \d+% used$/,
    /^<?\$[\d.]+ of \$20\.00 · \d+% used$/,
    /^<?\$[\d.]+ of \$30\.00 · \d+% used$/,
    /^<?\$[\d.]+ of \$20\.00 · \d+% used$/,
    /^<?\$[\d.]+ of \$10\.00 · \d+% used$/,
    /^<?\$[\d.]+ of \$10\.00 · \d+% used$/,
  ]);
  // One row a day from the month's first through today.
  await expect(
    page
      .getByRole("table", { name: "AI spend by UTC day this month" })
      .getByRole("row"),
  ).toHaveCount(new Date().getUTCDate() + 1);

  // Limits: the monthly caps and the fixed limits, read-only.
  await page.getByRole("link", { name: "All limits" }).click();
  await expect(page).toHaveURL(/\/settings\/limits$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Limits" }),
  ).toBeVisible();
  await expect(panel.getByRole("link", { name: "Limits" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  const limits = page.getByRole("main").locator(".wk-settings");
  await expect(
    limits.locator(".hf-panel-head h3, .wk-limit-section h3"),
  ).toHaveText([
    "This month",
    "Each load and question",
    "Documents",
    "Synced data",
    "Ontologies",
    "Analyst",
  ]);
  // This month is open, a row a cap with its spend said in words.
  await expect(
    limits
      .getByRole("table", { name: "This month" })
      .getByRole("meter", { name: "Loads" }),
  ).toHaveAttribute("aria-valuetext", /^<?\$[\d.]+ of \$100\.00, \d+% used$/);
  // Every other section is closed until opened.
  const section = (name: string) =>
    limits.locator(".wk-limit-section", {
      has: page.getByRole("heading", { name }),
    });
  for (const name of ["Documents", "Synced data", "Analyst"])
    await expect(section(name)).not.toHaveAttribute("open");
  await expect(
    limits.getByRole("table", { name: "Documents" }),
  ).not.toBeVisible();
  await section("Documents").locator("summary").click();
  await section("Synced data").locator("summary").click();
  await expect(section("Documents")).toHaveAttribute("open");
  // What Acme holds (its General set, empty, and no API source).
  for (const [table, name, said] of [
    ["Documents", "Uploaded documents", "0 of 2,000, 0% used"],
    ["Documents", "Document sets", "1 of 20, 5% used"],
    ["Synced data", "API sources", "0 of 20, 0% used"],
  ])
    await expect(
      limits.getByRole("table", { name: table }).getByRole("meter", { name }),
    ).toHaveAttribute("aria-valuetext", said);
  for (const [table, label, value] of [
    ["Documents", "A text document", "1 MB"],
    ["Synced data", "API keys per API source", "10"],
  ])
    await expect(
      limits
        .getByRole("table", { name: table })
        .getByRole("row", { name: new RegExp(`^${label}`) }),
    ).toContainText(value);
  await section("Analyst").locator("summary").click();
  await expect(
    limits
      .getByRole("table", { name: "Analyst" })
      .getByRole("row", { name: /^Questions asked an hour/ }),
  ).toContainText("200");
  await limits.getByRole("link", { name: "Spend by day" }).click();
  await expect(page).toHaveURL(/\/settings\/usage$/);

  // Observability: the workspace at a glance.
  await panel.getByRole("link", { name: "Observability" }).click();
  await expect(page).toHaveURL(/\/settings\/observability$/);
  await expect(page.getByRole("main").locator(".wk-obs-stat dt")).toContainText(
    ["Ontologies", "Dashboards", "AI spend"],
  );
  await expect(page.getByRole("main").locator(".wk-obs-row")).not.toHaveCount(
    0,
  );

  await page.goto("/settings/nowhere");
  await expect(
    page.getByRole("heading", { name: "We couldn’t find that page" }),
  ).toBeVisible();
});

test("keeps Access and Connected apps from a member's Settings panel", async ({
  page,
}) => {
  await signIn(page, "alan@example.com");
  await page.goto("/settings");
  const panel = page.getByRole("navigation", { name: "Settings pages" });
  await expect(panel.getByRole("link", { name: "Members" })).toBeVisible();
  await expect(panel.getByRole("link", { name: "Access" })).toHaveCount(0);
  await expect(panel.getByRole("link", { name: "Connected apps" })).toHaveCount(
    0,
  );
});

test("lists members and invites people by email", async ({ page }) => {
  await signIn(page);
  await page.goto("/settings");
  await page
    .getByRole("navigation", { name: "Settings pages" })
    .getByRole("link", { name: "Members" })
    .click();
  await expect(page).toHaveURL(/\/settings\/members$/);
  const members = page.getByRole("list", { name: "Members" });
  await expect(members.getByRole("listitem")).toHaveCount(3);
  // Owners first; the signed-in user is marked.
  await expect(members.getByRole("listitem").first()).toContainText(
    "Ada LovelaceYou",
  );
  await expect(members.getByRole("listitem").first()).toContainText("Owner");
  await expect(members.getByRole("listitem").nth(1)).toContainText(
    "Alan Turing",
  );
  await expect(members.getByRole("listitem").nth(1)).toContainText(
    "alan@example.com",
  );
  await expect(members.getByRole("listitem").nth(1)).toContainText("Member");
  await expect(members.getByRole("listitem").nth(2)).toContainText("Eve Adler");

  await page.getByRole("button", { name: "Invite people" }).click();
  let dialog = page.getByRole("dialog", { name: "Invite to Acme" });
  await dialog.getByLabel("Email").fill("grace@example.com");
  await choose(dialog.getByLabel("Role"), "Admin");
  await expect(dialog).toContainText("manages billing");
  await dialog.getByRole("button", { name: "Send invitation" }).click();
  await expect(dialog).toBeHidden();
  await expect(
    toast(page, "Invitation sent to grace@example.com"),
  ).toBeVisible();

  // The WFE refuses a second invitation and an existing member.
  await page.getByRole("button", { name: "Invite people" }).click();
  dialog = page.getByRole("dialog", { name: "Invite to Acme" });
  await dialog.getByLabel("Email").fill("grace@example.com");
  await dialog.getByRole("button", { name: "Send invitation" }).click();
  await expect(dialog.getByRole("alert")).toContainText(
    "A pending invitation already exists for grace@example.com.",
  );
  await dialog.getByLabel("Email").fill("alan@example.com");
  await dialog.getByRole("button", { name: "Send invitation" }).click();
  await expect(dialog.getByRole("alert")).toContainText(
    "already a member of this workspace",
  );
  const requests = (await mock.stats()).requests.filter((r) =>
    r.includes("members:invite"),
  );
  expect(requests).toEqual([
    "POST /v1/workspaces/ws_acme/members:invite 200",
    "POST /v1/workspaces/ws_acme/members:invite 409",
    "POST /v1/workspaces/ws_acme/members:invite 409",
  ]);
});

test("a member sees members and the plan read-only", async ({ page }) => {
  await signIn(page, "alan@example.com");
  await page.goto("/settings/members");
  await expect(page.getByRole("list", { name: "Members" })).toContainText(
    "Alan TuringYou",
  );
  await expect(page.getByRole("button", { name: "Invite people" })).toHaveCount(
    0,
  );
  await expect(page.locator(".wk-settings")).toContainText(
    "Only owners and admins invite people or change roles.",
  );
  // No role, removal or invitation controls, and no pending invitations.
  await expect(page.getByRole("combobox", { name: /^Role of / })).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("button", { name: /^(Remove|Leave) / }),
  ).toHaveCount(0);
  await expect(page.getByText("Pending invitations")).toHaveCount(0);
  await page
    .getByRole("navigation", { name: "Settings pages" })
    .getByRole("link", { name: "Plan", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
  await expect(page.getByRole("button", { name: "Cancel Pro" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Switch to Max" })).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("button", { name: "Manage billing" }),
  ).toHaveCount(0);
  await expect(page.locator(".wk-settings")).toContainText(
    "Only owners and admins can change the plan.",
  );
  // And the WFE refuses them, through the BFF, all the same.
  const token = await csrfToken(page);
  const invite = await page.request.post(
    "/papi/v1/workspaces/ws_acme/members:invite",
    {
      data: { email: "eve@example.com", role: "WORKSPACE_ROLE_MEMBER" },
      headers: { origin: APP_ORIGIN, "x-helix-csrf": token },
    },
  );
  expect(invite.status()).toBe(403);
  const role = await page.request.patch(
    "/papi/v1/workspaces/ws_acme/members/usr_eve",
    {
      data: { role: "WORKSPACE_ROLE_ADMIN" },
      headers: { origin: APP_ORIGIN, "x-helix-csrf": token },
    },
  );
  expect(role.status()).toBe(403);
  for (const tier of ["FOUNDRY_TIER_PRO", "FOUNDRY_TIER_MAX"]) {
    const checkout = await page.request.post("/papi/v1/foundry/plan:checkout", {
      data: { workspaceId: "ws_acme", clientToken: "t", tier },
      headers: { origin: APP_ORIGIN, "x-helix-csrf": token },
    });
    expect(checkout.status()).toBe(403);
  }
});

test("upgrades to Pro through checkout, cancels and resumes", async ({
  page,
}) => {
  const tiers = checkoutTiers(page);
  await signInToNewWorkspace(page);
  await page.goto("/settings/billing");
  await expect(
    page.getByRole("heading", { name: /Foundry Free/ }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Foundry Free" }),
  ).toContainText("Current plan");
  // Pro and Max side by side, with their prices.
  await expect(page.getByRole("region", { name: "Foundry Pro" })).toContainText(
    "$100per month",
  );
  await expect(page.getByRole("region", { name: "Foundry Max" })).toContainText(
    "$500per month",
  );

  await page.getByRole("button", { name: "Upgrade", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Upgrade Foundry" });
  // Pro is picked first; Max is a click away.
  await expect(dialog.getByRole("radio", { name: "Pro" })).toBeChecked();
  await expect(dialog).toContainText(
    "A saved payment method may be charged immediately. Otherwise, you’ll complete payment on Stripe.",
  );
  await expect(
    dialog.getByRole("radio", { name: "Pro" }),
  ).toHaveAccessibleDescription("$100 a month");
  await expect(
    dialog.getByRole("radio", { name: "Max" }),
  ).toHaveAccessibleDescription("$500 a month");
  await dialog.getByLabel("Promotion code").fill("NOPE");
  await dialog.getByRole("button", { name: "Upgrade to Pro" }).click();
  await expect(dialog.getByRole("alert")).toContainText(
    "promotion code is invalid",
  );
  await dialog.getByLabel("Promotion code").fill("FOUNDRYTEST50");
  await dialog.getByRole("button", { name: "Upgrade to Pro" }).click();

  // Stripe Checkout (the mock's), then back to /settings/billing.
  await expect(
    page.getByRole("heading", { name: "Foundry Pro" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Pay and subscribe" }).click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
  await expect(toast(page, "Globex is on Foundry Pro")).toBeVisible();
  await expect(page.locator(".wk-settings")).toContainText("Renews on");
  await expect(page.getByRole("region", { name: "Foundry Pro" })).toContainText(
    "Current plan",
  );

  await page.getByRole("button", { name: "Cancel Pro" }).click();
  const confirm = page.getByRole("dialog", { name: "Cancel Foundry Pro?" });
  await expect(confirm).toContainText(
    /Pro stays on until \S+ \d+.*\. After that its faster syncs stop, and everything stays readable\./,
  );
  await confirm.getByRole("button", { name: "Cancel Pro" }).click();
  await expect(confirm).toBeHidden();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Ending");
  await expect(toast(page, "Foundry Pro ends on")).toBeVisible();

  await page.getByRole("button", { name: "Resume Pro" }).click();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
  const calls = (await mock.stats()).requests.filter((r) =>
    r.startsWith("POST /v1/foundry/"),
  );
  expect(calls).toEqual([
    "POST /v1/foundry/plan:checkout 400",
    "POST /v1/foundry/plan:checkout 200",
    "POST /v1/foundry/plan:cancel 200",
    "POST /v1/foundry/plan:resume 200",
  ]);
  expect(tiers).toEqual(["FOUNDRY_TIER_PRO", "FOUNDRY_TIER_PRO"]);
});

test("buys Max through checkout and shows it wherever the plan shows", async ({
  page,
}) => {
  const tiers = checkoutTiers(page);
  await signInToNewWorkspace(page);
  await page.goto("/settings/billing");
  // The Max card opens the upgrade dialog with Max picked.
  await page
    .getByRole("region", { name: "Foundry Max" })
    .getByRole("button", { name: "Choose Max" })
    .click();
  const dialog = page.getByRole("dialog", { name: "Upgrade Foundry" });
  await expect(dialog.getByRole("radio", { name: "Max" })).toBeChecked();
  await expect(dialog).toContainText("Max adds more soon.");
  await expect(dialog).toContainText("Syncs every 15 minutes");
  await dialog.getByLabel("Promotion code").fill("FOUNDRYTEST50");
  await dialog.getByRole("button", { name: "Upgrade to Max" }).click();

  await expect(
    page.getByRole("heading", { name: "Foundry Max" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Pay and subscribe" }).click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Active");
  await expect(toast(page, "Globex is on Foundry Max")).toBeVisible();
  await expect(page.getByRole("region", { name: "Foundry Max" })).toContainText(
    "Current plan",
  );
  await expect(
    page.getByRole("region", { name: "Foundry Pro" }),
  ).not.toContainText("Current plan");
  expect(tiers).toEqual(["FOUNDRY_TIER_MAX"]);

  // The account menu names the user, whom the mock names from their email.
  await page.getByRole("button", { name: "Account" }).click();
  await expect(page.getByRole("menu")).toContainText("Grace");
});

test("switches Pro to Max and back, and cancels and resumes Max", async ({
  page,
}) => {
  const tiers = checkoutTiers(page);
  await signIn(page);
  await page.goto("/settings/billing");
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
  await expect(
    page.getByRole("region", { name: "Foundry Pro" }),
  ).not.toContainText("Switch to");

  await page.getByRole("button", { name: "Switch to Max" }).click();
  const up = page.getByRole("dialog", { name: "Switch to Foundry Max?" });
  await expect(up).toContainText(
    "Acme moves from Pro at $100 a month to Max at $500 a month",
  );
  await expect(up).toContainText("Every connection stays on.");
  // Keeping Pro attaches nothing.
  await up.getByRole("button", { name: "Keep Pro" }).click();
  await expect(up).toBeHidden();
  expect(tiers).toEqual([]);

  await page.getByRole("button", { name: "Switch to Max" }).click();
  await up.getByRole("button", { name: "Switch to Max" }).click();
  // The switch answers the old plan for a moment; the page waits for Max.
  await expect(up).toBeHidden();
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Active", { timeout: 15_000 });
  await expect(toast(page, "Acme is on Foundry Max")).toBeVisible();
  await expect(page.getByText("Checking your payment…")).toBeHidden();
  await expect(page.getByRole("region", { name: "Foundry Max" })).toContainText(
    "Current plan",
  );

  await page.getByRole("button", { name: "Cancel Max" }).click();
  const cancel = page.getByRole("dialog", { name: "Cancel Foundry Max?" });
  await expect(cancel).toContainText("Max stays on until");
  await cancel.getByRole("button", { name: "Cancel Max" }).click();
  await expect(cancel).toBeHidden();
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Ending");
  await expect(toast(page, "Foundry Max ends on")).toBeVisible();
  await page.getByRole("button", { name: "Resume Max" }).click();
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Active");
  await expect(toast(page, "Acme will stay on Foundry Max")).toBeVisible();

  await page.getByRole("button", { name: "Switch to Pro" }).click();
  const down = page.getByRole("dialog", { name: "Switch to Foundry Pro?" });
  await expect(down).toContainText(
    /Acme moves from Max at \$500 a month to Pro at \$100 a month, on \S+ \d+/,
  );
  await down.getByRole("button", { name: "Switch to Pro" }).click();
  // Max is paid for to the end of its period, and Pro follows.
  await expect(toast(page, "Acme switches to Foundry Pro on")).toBeVisible();
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Ending");
  await expect(page.getByRole("main")).toContainText(
    /Max stays on until .*\. After that it switches to Pro\./,
  );
  await expect(page.getByText("Checking your payment…")).toBeHidden();
  await expect(page.getByRole("button", { name: "Switch to Pro" })).toHaveCount(
    0,
  );
  await mock.configure({ foundryPeriodEnded: true });
  await page.reload();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");

  expect(tiers).toEqual(["FOUNDRY_TIER_MAX", "FOUNDRY_TIER_PRO"]);
  const calls = (await mock.stats()).requests.filter((r) =>
    r.startsWith("POST /v1/foundry/"),
  );
  expect(calls).toEqual([
    "POST /v1/foundry/plan:checkout 200",
    "POST /v1/foundry/plan:cancel 200",
    "POST /v1/foundry/plan:resume 200",
    "POST /v1/foundry/plan:checkout 200",
  ]);
});

test("waits for Pro when a card on file is charged", async ({ page }) => {
  await mock.configure({ checkoutCardOnFile: true });
  await signInToNewWorkspace(page);
  await page.goto("/settings/billing");
  await page.getByRole("button", { name: "Upgrade", exact: true }).click();
  await page
    .getByRole("dialog", { name: "Upgrade Foundry" })
    .getByRole("button", { name: "Upgrade to Pro" })
    .click();
  // The charge answers Free for a moment; the page keeps reading the plan.
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await expect(page.getByText("Checking your payment…")).toBeVisible();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active", { timeout: 15_000 });
  await expect(page.getByText("Checking your payment…")).toBeHidden();
  await expect(toast(page, "Globex is on Foundry Pro")).toBeVisible();
});

test("opens the billing portal and comes back", async ({ page }) => {
  await signIn(page);
  await page.goto("/settings/billing");
  await page.getByRole("button", { name: "Manage billing" }).click();
  await expect(
    page.getByRole("heading", { name: "Mock billing portal" }),
  ).toBeVisible();
  await expect(page.getByRole("main")).toContainText("Acme");
  await page.getByRole("link", { name: "Return to Helix Foundry" }).click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
});

test("dialogs open on their first field, or on Cancel before a deletion", async ({
  page,
}) => {
  await signIn(page);
  await page
    .getByRole("button", { name: "Account and workspace: Acme" })
    .click();
  await page.getByRole("menuitem", { name: "Create workspace" }).click();
  const create = page.getByRole("dialog", { name: "Create a workspace" });
  await page.keyboard.type("Globex");
  await expect(create.getByLabel("Workspace name")).toHaveValue("Globex");
  await page.keyboard.press("Escape");

  await page.goto("/settings/members");
  await page.getByRole("button", { name: "Invite people" }).click();
  const invite = page.getByRole("dialog", { name: "Invite to Acme" });
  await page.keyboard.type("grace@example.com");
  await expect(invite.getByLabel("Email")).toHaveValue("grace@example.com");
  await page.keyboard.press("Escape");

  await page.goto("/data/connections/conn_acme_shop");
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Delete connection" }).click();
  await expect(
    page.getByRole("dialog").getByRole("button", { name: "Cancel" }),
  ).toBeFocused();
});

test("creates a workspace whose name another one already took", async ({
  page,
}) => {
  // Acme's slug, "acme", belongs to Ada's workspace.
  await signInToNewWorkspace(page, "Acme");
  await page.goto("/settings");
  await expect(page.getByText(/^acme-[a-z0-9]{4}$/)).toBeVisible();
  const posted = (await mock.stats()).requests.filter((r) =>
    r.startsWith("POST /v1/workspaces"),
  );
  expect(posted).toEqual([
    "POST /v1/workspaces 409",
    "POST /v1/workspaces 200",
  ]);
});

test("creates workspaces only in a region the WFE accepts", async ({
  page,
}) => {
  await mock.configure({ allowedRegions: ["us-east-1"] });
  await signIn(page);
  const dialog = await createWorkspace(page, "Initech");
  await expect(dialog.getByRole("alert")).toContainText(
    'Region "us-east-2" is not enabled.',
  );
});

test("an owner changes roles, removes people, and resends and revokes invitations", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/settings/members");
  const members = page.getByRole("list", { name: "Members" });
  await expect(members.getByRole("listitem")).toHaveCount(3);

  await choose(
    page.getByRole("combobox", { name: "Role of Alan Turing" }),
    "Admin",
  );
  await expect(toast(page, "Alan Turing is now an admin.")).toBeVisible();
  await expect(members.getByRole("listitem").nth(1)).toContainText("Admin");

  // Removing someone asks first.
  await page.getByRole("button", { name: "Remove Eve Adler" }).click();
  let confirm = page.getByRole("dialog", { name: "Remove Eve Adler?" });
  await expect(confirm).toContainText("Connections they signed in to");
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect(members.getByRole("listitem")).toHaveCount(3);
  await page.getByRole("button", { name: "Remove Eve Adler" }).click();
  confirm = page.getByRole("dialog", { name: "Remove Eve Adler?" });
  await confirm.getByRole("button", { name: "Remove member" }).click();
  await expect(toast(page, "Eve Adler was removed.")).toBeVisible();
  await expect(members.getByRole("listitem")).toHaveCount(2);

  // The only owner neither moves down nor leaves, and the row says why.
  await expect(members.getByRole("listitem").first()).toContainText(
    "You’re the only owner: make someone else an owner first.",
  );
  await expect(
    page.getByRole("combobox", { name: "Role of Ada Lovelace" }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Leave Acme" })).toHaveCount(0);

  // Invite, then resend and revoke.
  await expect(
    page.getByText("None. An invitation shows here until it’s accepted."),
  ).toBeVisible();
  await page.getByRole("button", { name: "Invite people" }).click();
  const dialog = page.getByRole("dialog", { name: "Invite to Acme" });
  await dialog.getByLabel("Email").fill("grace@example.com");
  await dialog.getByRole("button", { name: "Send invitation" }).click();
  const pending = page.getByRole("list", { name: "Pending invitations" });
  await expect(pending.getByRole("listitem")).toHaveCount(1);
  await expect(pending).toContainText("grace@example.com");
  await expect(pending).toContainText(/Member · Invited .+ · Expires .+/);
  await pending
    .getByRole("button", {
      name: "Resend the invitation to grace@example.com",
    })
    .click();
  await expect(
    toast(page, "Invitation sent to grace@example.com again"),
  ).toBeVisible();
  await pending
    .getByRole("button", { name: "Revoke grace@example.com" })
    .click();
  await page
    .getByRole("dialog", {
      name: "Revoke the invitation to grace@example.com?",
    })
    .getByRole("button", { name: "Revoke invitation" })
    .click();
  await expect(
    toast(page, "Invitation to grace@example.com revoked"),
  ).toBeVisible();
  await expect(pending).toHaveCount(0);

  const changed = (await mock.stats()).requests.filter((r) =>
    /^(PATCH|DELETE|POST) .*\/(members\/|invitations)/.test(r),
  );
  expect(changed).toEqual([
    "PATCH /v1/workspaces/ws_acme/members/usr_alan 200",
    "DELETE /v1/workspaces/ws_acme/members/usr_eve 200",
    expect.stringMatching(
      /^POST \/v1\/workspaces\/ws_acme\/invitations\/inv_\w+:resend 200$/,
    ),
    expect.stringMatching(
      /^DELETE \/v1\/workspaces\/ws_acme\/invitations\/inv_\w+ 200$/,
    ),
  ]);
});

test("says in the confirm why a removal was refused, then reads the list again", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/settings/members");
  const members = page.getByRole("list", { name: "Members" });
  await expect(members.getByRole("listitem")).toHaveCount(3);
  // Someone else removes Eve meanwhile.
  const token = await csrfToken(page);
  const gone = await page.request.delete(
    "/papi/v1/workspaces/ws_acme/members/usr_eve",
    { headers: { origin: APP_ORIGIN, "x-helix-csrf": token } },
  );
  expect(gone.status()).toBe(200);

  await page.getByRole("button", { name: "Remove Eve Adler" }).click();
  const confirm = page.getByRole("dialog", { name: "Remove Eve Adler?" });
  // It names a person, so session replay leaves it out.
  await expect(confirm).toHaveAttribute("data-replay-block", "true");
  await confirm.getByRole("button", { name: "Remove member" }).click();
  await expect(confirm.getByRole("alert")).toHaveText("Membership not found.");
  await expect(
    confirm.getByRole("button", { name: "Remove member" }),
  ).toBeEnabled();
  await expect(members.getByRole("listitem")).toHaveCount(3);
  // Closing it reads the list again, without her.
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect(confirm).toHaveCount(0);
  await expect(members.getByRole("listitem")).toHaveCount(2);
  await expect(members).not.toContainText("Eve Adler");
});

test("an admin manages members and admins, never an owner", async ({
  page,
}) => {
  // Ada invites an owner, which only an owner resends or revokes.
  await signIn(page);
  await page.goto("/settings/members");
  await page.getByRole("button", { name: "Invite people" }).click();
  const dialog = page.getByRole("dialog", { name: "Invite to Acme" });
  await dialog.getByLabel("Email").fill("kay@example.com");
  await choose(dialog.getByLabel("Role"), "Owner");
  await expect(dialog).toContainText("can delete the workspace");
  await dialog.getByRole("button", { name: "Send invitation" }).click();
  await expect(toast(page, "Invitation sent to kay@example.com")).toBeVisible();

  await mock.configure({ alanRole: "WORKSPACE_ROLE_ADMIN" });
  await page.context().clearCookies();
  await signIn(page, "alan@example.com");
  await page.goto("/settings/members");
  const members = page.getByRole("list", { name: "Members" });
  await expect(members.getByRole("listitem").first()).toContainText(
    "Only an owner changes or removes an owner.",
  );
  await expect(
    page.getByRole("combobox", { name: "Role of Ada Lovelace" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Remove Ada Lovelace" }),
  ).toHaveCount(0);
  await page.getByRole("combobox", { name: "Role of Eve Adler" }).click();
  await expect(page.getByRole("listbox").getByRole("option")).toHaveText([
    "Member",
    "Admin",
  ]);
  await page.keyboard.press("Escape");
  const pending = page.getByRole("list", { name: "Pending invitations" });
  await expect(pending).toContainText(
    "Only an owner resends or revokes an owner’s invitation.",
  );
  await expect(pending.getByRole("button")).toHaveCount(0);

  // Stepping down asks first, then the page is a member's.
  await choose(
    page.getByRole("combobox", { name: "Role of Alan Turing" }),
    "Member",
  );
  await page
    .getByRole("dialog", { name: "Make yourself a member?" })
    .getByRole("button", { name: "Change my role" })
    .click();
  await expect(toast(page, "You’re now a member.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Invite people" })).toHaveCount(
    0,
  );
  await expect(page.getByRole("combobox", { name: /^Role of / })).toHaveCount(
    0,
  );
});

test("an admin leaves the workspace", async ({ page }) => {
  await mock.configure({ alanRole: "WORKSPACE_ROLE_ADMIN" });
  await signIn(page, "alan@example.com");
  await page.goto("/settings/members");
  await page.getByRole("button", { name: "Leave Acme" }).click();
  await page
    .getByRole("dialog", { name: "Leave Acme?" })
    .getByRole("button", { name: "Leave" })
    .click();
  // Alan is in no workspace now.
  await expect(
    page.getByRole("button", { name: "Create workspace" }),
  ).toBeVisible();
  expect(
    (await mock.stats()).requests.filter((r) => r.startsWith("DELETE")),
  ).toEqual(["DELETE /v1/workspaces/ws_acme/members/usr_alan 200"]);
});

test("leaves the people a directory manages to it", async ({ page }) => {
  await mock.configure({ directoryTeams: true });
  await signIn(page);
  await page.goto("/settings/members");
  const members = page.getByRole("list", { name: "Members" });
  await expect(members.getByRole("listitem").nth(2)).toContainText(
    "Managed by Okta: they’re removed there.",
  );
  await expect(
    page.getByRole("button", { name: "Remove Eve Adler" }),
  ).toHaveCount(0);
  await choose(
    page.getByRole("combobox", { name: "Role of Eve Adler" }),
    "Admin",
  );
  await expect(toast(page, "Eve Adler is now an admin.")).toBeVisible();
});

test("forwards only the member routes it lists, with CSRF", async ({
  page,
}) => {
  await signIn(page);
  const token = await csrfToken(page);
  const noCsrf = await page.request.delete(
    "/papi/v1/workspaces/ws_acme/members/usr_alan",
    { headers: { origin: APP_ORIGIN } },
  );
  expect(noCsrf.status()).toBe(403);
  const members = await page.request.post(
    "/papi/v1/workspaces/ws_acme/members",
    { data: {}, headers: { origin: APP_ORIGIN, "x-helix-csrf": token } },
  );
  expect(members.status()).toBe(405);
  expect(members.headers()["allow"]).toBe("GET");
  const reached = (await mock.stats()).requests.join("\n");
  expect(reached).not.toMatch(
    /DELETE|POST \/v1\/workspaces\/ws_acme\/members /,
  );
});
