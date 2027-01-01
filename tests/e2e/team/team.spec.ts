import { expect, test as base, type Page } from "@playwright/test";
import { e2eTeamPorts } from "../../../mock/env";
import type { PlanKnob } from "../../../mock/routes/billing";
import { makeContractsCurrent } from "../support/mock";

// A team build (src/shared/deployment.ts) against its own mock, which plays a
// team install's API (MOCK_TEAM): people sign in with the company's SSO (the
// mock's identity provider signs anyone in by the email typed, Ada's being
// the install's owner), Acme is its one workspace, its people are managed
// here, and nothing of Helix's shows.

const MOCK = `http://127.0.0.1:${e2eTeamPorts.mock}`;
const configure = (config: {
  // The install still waits for its client secret.
  teamNotConfigured?: boolean;
  // The identity provider's settings can't be read (502).
  teamProviderDown?: boolean;
  teamAllowedDomains?: string[];
  // The install as it first starts: one empty workspace, My workspace.
  freshInstall?: boolean;
  // A plan that ended: an install holds none, so it changes nothing.
  foundryPlans?: Record<string, PlanKnob>;
}) =>
  fetch(`${MOCK}/__mock/config`, {
    method: "POST",
    body: JSON.stringify(config),
  });

const test = base.extend<{ fresh: void }>({
  fresh: [
    // Playwright fixtures must destructure their first argument.
    // eslint-disable-next-line no-empty-pattern
    async ({}, use) => {
      await fetch(`${MOCK}/__mock/reset`, { method: "POST" });
      await use();
    },
    { auto: true },
  ],
});

/** Signs in from the sign-in page as `email` at the mock's identity provider. */
async function signIn(page: Page, email: string, name = "") {
  await page.getByRole("button", { name: "Sign in with Acme SSO" }).click();
  await expect(page.getByRole("heading", { name: "Acme SSO" })).toBeVisible();
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Name").fill(name);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
}

async function signOut(page: Page) {
  await page.getByRole("button", { name: "Account" }).click();
  await page.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(page).toHaveURL(/\/login$/);
}

test("signs in with the company's SSO and lands where it was going", async ({
  page,
}) => {
  // No landing page: / is the app, which sends a signed-out visitor to sign in.
  await page.goto("/data");
  await expect(page).toHaveURL(/\/login\?return_to=%2Fdata$/);
  await expect(
    page.getByRole("heading", { name: "Sign in to Helix Foundry" }),
  ).toBeVisible();
  await expect(
    page.getByText("Use your company’s single sign-on."),
  ).toBeVisible();
  // One way in: no providers, password, pitch, demo or Helix's terms.
  await expect(page.getByRole("button", { name: /Continue with/ })).toHaveCount(
    0,
  );
  await expect(page.getByLabel("Password")).toHaveCount(0);
  await expect(page.getByText(/HelixDB Terms/)).toHaveCount(0);

  await signIn(page, "ada@example.com");
  await expect(page).toHaveURL(/\/data$/);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Acme" }),
  ).toBeVisible();

  // Signed in, /login goes straight on; sign-out ends the session.
  await page.goto("/login?return_to=/settings");
  await expect(page).toHaveURL(/\/settings$/);
  await signOut(page);
  await page.goto("/data");
  await expect(page).toHaveURL(/\/login\?return_to=%2Fdata$/);
});

test("says why sign-in came back, one reason per cause", async ({ page }) => {
  await page.goto("/login");
  // Cancelled at the identity provider.
  await page.getByRole("button", { name: "Sign in with Acme SSO" }).click();
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(page).toHaveURL(/\/login\?error=provider_error$/);
  await expect(page.getByRole("main").getByRole("alert")).toContainText(
    "Sign-in was cancelled.",
  );

  // An account the install doesn't let in.
  await configure({ teamAllowedDomains: ["example.com"] });
  await signIn(page, "mallory@elsewhere.example");
  await expect(page).toHaveURL(/\/login\?error=not_allowed$/);
  // The install's own words for why, as they come.
  const refused = page.getByRole("main").getByRole("alert");
  await expect(refused).toContainText("This account can’t sign in here.");
  await expect(refused).toContainText(
    "elsewhere.example addresses can't sign in to this Foundry.",
  );
  // Shown once: a reload has only the page's own words.
  await page.reload();
  await expect(refused).toContainText("doesn’t let that account in");

  // The identity provider's settings can't be read.
  await configure({ teamAllowedDomains: [], teamProviderDown: true });
  await page.getByRole("button", { name: "Sign in with Acme SSO" }).click();
  await expect(page).toHaveURL(/\/login\?error=provider_unavailable$/);
  await expect(page.getByRole("main").getByRole("alert")).toContainText(
    "Your company’s sign-in can’t be reached.",
  );
  await configure({ teamProviderDown: false });

  // An install still waiting for its client secret.
  await configure({ teamNotConfigured: true });
  await page.getByRole("button", { name: "Sign in with Acme SSO" }).click();
  await expect(page).toHaveURL(/\/login\?error=not_configured$/);
  await expect(page.getByRole("main").getByRole("alert")).toContainText(
    "Sign-in isn’t set up yet.",
  );

  // A link to the callback this browser never started.
  await page.goto("/login/callback?code=c&state=never-started");
  await expect(page).toHaveURL(/\/login\?error=missing_flow_cookie$/);
  await expect(page.getByRole("main").getByRole("alert")).toContainText(
    "Sign-in didn’t finish.",
  );
});

test("owners and admins manage the install's people", async ({ page }) => {
  await page.goto("/settings/members");
  await signIn(page, "ada@example.com");
  await expect(page).toHaveURL(/\/settings\/members$/);
  const members = page.getByRole("list", { name: "Members" });
  await expect(members.getByRole("listitem")).toHaveCount(3);
  await expect(members.getByRole("listitem").first()).toContainText(
    "Ada Lovelace",
  );
  // No one changes or removes themselves.
  await expect(
    page.getByRole("combobox", { name: "Role of Ada Lovelace" }),
  ).toHaveCount(0);

  // Give a role to someone who hasn't signed in yet.
  await page.getByRole("button", { name: "Add people" }).click();
  const add = page.getByRole("dialog", { name: "Add people to Acme" });
  await add.getByLabel("Email").fill("grace@example.com");
  await add.getByRole("combobox", { name: "Role" }).click();
  await page.getByRole("option", { name: "Admin" }).click();
  await add.getByRole("button", { name: "Add" }).click();
  await expect(
    page.getByText("grace@example.com gets the Admin role."),
  ).toBeVisible();
  const waiting = page.getByRole("list", { name: "Waiting to sign in" });
  await expect(waiting).toContainText("grace@example.com");
  await expect(waiting).toContainText("Admin once they sign in");
  // And an owner: only an owner revokes that.
  await page.getByRole("button", { name: "Add people" }).click();
  await add.getByLabel("Email").fill("katherine@example.com");
  await add.getByRole("combobox", { name: "Role" }).click();
  await page.getByRole("option", { name: "Owner" }).click();
  await add.getByRole("button", { name: "Add" }).click();
  await expect(
    page.getByText("katherine@example.com gets the Owner role."),
  ).toBeVisible();
  await expect(
    waiting.getByRole("button", { name: "Revoke katherine@example.com" }),
  ).toBeVisible();

  // Change a role.
  await page.getByRole("combobox", { name: "Role of Alan Turing" }).click();
  await page.getByRole("option", { name: "Admin" }).click();
  await expect(page.getByText("Alan Turing is now an admin.")).toBeVisible();

  // Remove someone.
  await page.getByRole("button", { name: "Remove Eve Adler" }).click();
  await page
    .getByRole("dialog", { name: "Remove Eve Adler?" })
    .getByRole("button", { name: "Remove member" })
    .click();
  await expect(page.getByText("Eve Adler was removed.")).toBeVisible();
  await expect(members.getByRole("listitem")).toHaveCount(2);

  // Grace signs in as the admin she was made.
  await signOut(page);
  await signIn(page, "grace@example.com", "Grace Hopper");
  await page.goto("/settings/members");
  await expect(members.getByRole("listitem")).toHaveCount(3);
  // An admin never changes an owner.
  await expect(
    page.getByRole("combobox", { name: "Role of Ada Lovelace" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("combobox", { name: "Role of Alan Turing" }),
  ).toBeVisible();
  // Nor revokes an owner's invitation.
  await expect(waiting).toContainText("katherine@example.com");
  await expect(
    waiting.getByRole("button", { name: "Revoke katherine@example.com" }),
  ).toHaveCount(0);

  // Eve was removed: she can't sign in again until added back.
  await signOut(page);
  await signIn(page, "eve@example.com");
  await expect(page).toHaveURL(/\/login\?error=not_allowed$/);
  await expect(page.getByRole("main").getByRole("alert")).toContainText(
    "You were removed from this Foundry.",
  );
});

test("a new install starts on Get started, with no agent prompt or sample", async ({
  page,
}) => {
  await configure({ freshInstall: true });
  await page.goto("/");
  await signIn(page, "ada@example.com");
  await expect(
    page.getByRole("heading", { level: 1, name: "Get started" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Account and workspace: My workspace" }),
  ).toBeVisible();
  // Set up here alone: the install offers its people no MCP yet, and has
  // no sample company's database.
  await expect(page.getByRole("button", { name: "Set up here" })).toBeVisible();
  await expect(page.getByText("Set up with your agent")).toHaveCount(0);
  await expect(
    page.getByRole("link", { name: "Or look around a sample company first" }),
  ).toHaveCount(0);
});

test("a member reads the people and changes nothing", async ({ page }) => {
  await page.goto("/settings/members");
  await signIn(page, "alan@example.com");
  await expect(page.getByRole("list", { name: "Members" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Add people" })).toHaveCount(0);
  await expect(page.getByRole("combobox", { name: /^Role of / })).toHaveCount(
    0,
  );
  await expect(
    page.getByText("Only owners and admins add people or change roles."),
  ).toBeVisible();
});

test("shows nothing of Helix's", async ({ page }) => {
  await configure({ foundryPlans: { ws_acme: { ended: "trial" } } });
  await page.goto("/settings");
  await signIn(page, "ada@example.com");
  await expect(page).toHaveURL(/\/settings$/);
  const settings = page.getByRole("navigation", { name: "Settings pages" });
  await expect(settings.getByRole("link")).toHaveText([
    "Appearance",
    "Threads",
    "General",
    "Members",
    "Roles",
    "Security",
    "AI models",
    "Observability",
  ]);
  await expect(page.getByText(/Helix dashboard/)).toHaveCount(0);
  for (const path of [
    "/settings/billing",
    "/settings/usage",
    "/settings/limits",
  ]) {
    await page.goto(path);
    await expect(
      page.getByRole("heading", { name: "Page not found" }),
    ).toBeVisible();
  }

  // Its one workspace: nothing to create.
  await page
    .getByRole("button", { name: "Account and workspace: Acme" })
    .click();
  await expect(
    page.getByRole("menuitem", { name: "Create workspace" }),
  ).toHaveCount(0);
  await page.keyboard.press("Escape");

  // The account menu is All workspaces, Settings and Sign out.
  await page.getByRole("button", { name: "Account" }).click();
  await expect(page.getByRole("menu").getByRole("menuitem")).toHaveText([
    "All workspaces",
    "Settings",
    "Sign out",
  ]);
  await page.keyboard.press("Escape");

  // No Slack: Slack's app is Helix's.
  await page.goto("/data");
  const panel = page.getByRole("navigation", { name: "Connectors pages" });
  await expect(panel.getByRole("link", { name: /Applications/ })).toBeVisible();
  await expect(panel.getByRole("link", { name: /Slack/ })).toHaveCount(0);
  await page.goto("/data/slack");
  await expect(page).toHaveURL(/\/data$/);
  // Nor a plan: none to try, or to end.
  await expect(page.locator(".wk-plan-line")).toHaveCount(0);

  // No files for Helix's crawlers and agents, and nothing for search engines.
  expect((await page.request.get("/llms.txt")).status()).toBe(404);
  expect(await (await page.request.get("/robots.txt")).text()).toContain(
    "Disallow: /",
  );
});

test("offers no Clay: no tile, no palette entry, and ?add=clay opens the kinds", async ({
  page,
}) => {
  // Clay's HTTP API column posts to Helix's HTTP door, which an install has
  // none of.
  await page.goto("/data/new");
  await signIn(page, "ada@example.com");
  const picker = page.locator(".dc-picker");
  await expect(
    picker.getByRole("link", { name: "PostgreSQL", exact: true }),
  ).toBeVisible();
  await expect(
    picker.getByRole("link", { name: "Clay", exact: true }),
  ).toHaveCount(0);

  await page.goto("/data?add=clay");
  await expect(page).toHaveURL(/\/data\/new$/);
  await page.goto("/data/new/clay");
  await expect(
    page.getByRole("heading", { level: 1, name: "Unknown connector" }),
  ).toBeVisible();

  await page.goto("/data");
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("new");
  await expect(
    palette.getByRole("option", { name: /Create an ontology/ }),
  ).toBeVisible();
  await expect(
    palette.getByRole("option", { name: /New Clay source/ }),
  ).toHaveCount(0);
});

test("says a load runs on the install's AI model, with no month's dollars", async ({
  page,
}) => {
  await page.goto("/ontology/ont_acme_contracts/versions/ver_seed_3");
  await signIn(page, "ada@example.com");
  await makeContractsCurrent(page);
  await page.goto("/ontology/ont_acme_contracts?new-load=1");
  const load = page.getByRole("dialog", { name: /^Load/ });
  await expect(load).toContainText(
    "Foundry sets no monthly limit; one load stops at the cap in your install’s settings.",
  );
  // The variable is a local install's.
  await expect(load).not.toContainText("FOUNDRY_LOAD_MAX_USD");
  await expect(load).not.toContainText("$");
});
