import type { Browser, Page } from "@playwright/test";
import {
  APP_ORIGIN,
  choose,
  csrfToken,
  expect,
  mock,
  signIn,
  test,
} from "./support/mock";

// Settings › Roles (src/web/areas/workspace/roles.tsx): owners set what
// admins and members may do in each area, never above what they could do
// before; admins read it; members don't see it. A level at View takes an
// area's changes away, and Hidden the area itself, in the site and the API.

async function asAlan(browser: Browser) {
  const context = await browser.newContext({ baseURL: APP_ORIGIN });
  const alan = await context.newPage();
  await signIn(alan, "alan@example.com");
  return alan;
}

/** Ada sets members' level in `area` and saves it, confirming what changes. */
async function setMembers(page: Page, area: string, level: string) {
  await signIn(page);
  await page.goto("/settings/roles");
  await expect(
    page.getByRole("heading", { level: 1, name: "Roles" }),
  ).toBeVisible();
  const main = page.getByRole("main");
  await expect(
    main.getByRole("button", { name: "Save", exact: true }),
  ).toBeDisabled();
  await choose(main.getByRole("combobox", { name: `Members: ${area}` }), level);
  await main.getByRole("button", { name: "Save", exact: true }).click();
  const dialog = page.getByRole("dialog", {
    name: "Change what roles can do?",
  });
  await expect(dialog.getByRole("listitem")).toHaveText([
    `Members: ${area} from Edit to ${level}`,
  ]);
  await dialog.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Roles saved")).toBeVisible();
  await expect(page.getByText(/Last changed on/)).toBeVisible();
}

test("an owner sets members' Dashboards to View: no New dashboard, and the API refuses one", async ({
  page,
  browser,
}) => {
  await setMembers(page, "Dashboards", "View");
  // A level above what a member could do before isn't offered.
  await page
    .getByRole("main")
    .getByRole("combobox", { name: "Members: Connectors" })
    .click();
  await expect(
    page.getByRole("listbox").getByRole("option", { name: "Edit" }),
  ).toHaveCount(0);
  await page.keyboard.press("Escape");

  const alan = await asAlan(browser);
  await alan.goto("/dashboards");
  await expect(
    alan.getByRole("heading", { level: 1, name: "Dashboards" }),
  ).toBeVisible();
  await expect(
    alan.getByRole("main").getByRole("button", { name: "New dashboard" }),
  ).toHaveCount(0);
  const res = await alan.request.post(
    "/papi/v1/workspaces/ws_acme/foundry/dashboards",
    {
      data: { name: "Mine", specJson: "{}", clientToken: crypto.randomUUID() },
      headers: { origin: APP_ORIGIN, "x-helix-csrf": await csrfToken(alan) },
    },
  );
  expect(res.status()).toBe(403);
  expect(JSON.stringify(await res.json())).toContain("FOUNDRY_ROLE_REFUSED");
  // Members don't see the Roles page.
  await alan.goto("/settings");
  await expect(
    alan
      .getByRole("navigation", { name: "Settings pages" })
      .getByRole("link", { name: "Roles" }),
  ).toHaveCount(0);
});

test("Hidden takes the section out of the sidebar, and its page says so", async ({
  page,
  browser,
}) => {
  await setMembers(page, "Dashboards", "Hidden");
  const alan = await asAlan(browser);
  await alan.goto("/ontology");
  const nav = alan.getByRole("navigation", { name: "Main navigation" });
  await expect(nav.getByRole("link", { name: "Ontologies" })).toBeVisible();
  await expect(nav.getByRole("link", { name: "Dashboards" })).toHaveCount(0);
  await alan.goto("/dashboards");
  await expect(
    alan.getByRole("heading", { name: "You don’t have access to Dashboards" }),
  ).toBeVisible();
  // Reset to defaults gives it back.
  await page.getByRole("button", { name: "Reset to defaults" }).click();
  await page
    .getByRole("main")
    .getByRole("button", { name: "Save", exact: true })
    .click();
  await page
    .getByRole("dialog", { name: "Change what roles can do?" })
    .getByRole("button", { name: "Save", exact: true })
    .click();
  await expect(page.getByText("Roles saved")).toBeVisible();
  await alan.goto("/dashboards");
  await expect(
    alan.getByRole("heading", { level: 1, name: "Dashboards" }),
  ).toBeVisible();
});

test("an admin reads the roles but can't change them", async ({ browser }) => {
  await mock.configure({ alanRole: "WORKSPACE_ROLE_ADMIN" });
  const alan = await asAlan(browser);
  await alan.goto("/settings/roles");
  await expect(
    alan.getByRole("heading", { level: 1, name: "Roles" }),
  ).toBeVisible();
  const main = alan.getByRole("main");
  await expect(
    main.getByRole("combobox", { name: "Members: Dashboards" }),
  ).toBeDisabled();
  await expect(
    main.getByRole("combobox", { name: "Admins: Settings" }),
  ).toBeDisabled();
  await expect(
    main.getByText("Only owners change what roles can do."),
  ).toBeVisible();
  await expect(main.getByRole("button", { name: "Save" })).toHaveCount(0);
  await expect(
    main.getByRole("button", { name: "Reset to defaults" }),
  ).toHaveCount(0);
});
