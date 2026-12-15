import { expect, test, type Page } from "@playwright/test";

// After stack.spec.ts, in the disposable stack: the real install's audit
// log holds what the suite changed through the site, the directory's own
// changes (a project and a database the wizard made) as well as Foundry's
// (the PostgreSQL connection and the ontology), each by the owner through
// the app, and its filters run on the real index.
test.use({ trace: "off" });

const grid = (page: Page) => page.getByRole("grid", { name: "Audit log" });
const rows = (page: Page) =>
  grid(page).locator('[role=row][aria-rowindex]:not([aria-rowindex="1"])');

test("records the suite's changes, the directory's too", async ({ page }) => {
  await page.goto("/settings/security");
  await expect(grid(page)).not.toHaveAttribute("aria-busy", "true");
  // A local install has no plan's gate and nothing kept in the Helix
  // dashboard.
  await expect(page.getByText("Free shows the last 30 days")).toHaveCount(0);
  await expect(page.getByText(/the Helix dashboard keeps them/)).toHaveCount(0);

  const search = page.getByRole("searchbox", { name: "Search the audit log" });
  for (const action of [
    "Created a connection",
    "Created a project",
    "Created a database",
    "Created an ontology",
  ]) {
    // Free text matches the backend's words for an action.
    await search.fill(action);
    await expect(page).toHaveURL(/[?&]q=/);
    await expect(grid(page)).toContainText(action);
    const row = rows(page).filter({ hasText: action }).first();
    await expect(row).toContainText("Owner");
    // Its dialog: the owner, through the app.
    await row.click();
    const dialog = page.getByRole("dialog", { name: action });
    await expect(dialog).toContainText("Owner");
    await expect(dialog).toContainText("Foundry app");
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
  }
});
