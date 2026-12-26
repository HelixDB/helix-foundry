import type { Page } from "@playwright/test";
import {
  dataTree,
  expect,
  explorer,
  file,
  signIn,
  test,
  uploadInData,
} from "./support/mock";

// The Connectors panel beside every Connectors page: the section's pages,
// and on the Documents pages the documents as a tree, as an IDE's: one Tab
// stop, walked with the arrow keys (Enter opens a row, F2 renames it, Tab
// goes on to its buttons), the row of the page open marked as the URL
// changes with its set opened, a document dragged onto another set moved
// there, and a connection's own set paging its documents in 50 at a time.

const row = (page: Page, name: string) =>
  dataTree(page).getByRole("treeitem", { name, exact: true });
const current = (page: Page) => dataTree(page).locator("[aria-current=page]");

/** Makes the set `name` from the panel's New set. */
async function newSet(page: Page, name: string) {
  await explorer(page).getByRole("button", { name: "New set" }).click();
  const dialog = page.getByRole("dialog", { name: "New document set" });
  await dialog.getByLabel("Name").fill(name);
  await dialog.getByRole("button", { name: "Create set" }).click();
  await expect(row(page, name)).toBeVisible();
}

test("walks the documents tree with the keyboard", async ({ page }) => {
  await signIn(page);
  await uploadInData(page, [
    file("notes.md", "# Notes\n\nHooli called.\n"),
    file("plan.md", "# Plan\n"),
  ]);
  await newSet(page, "Board");
  const general = row(page, "General"),
    notes = row(page, "notes.md"),
    plan = row(page, "plan.md"),
    board = row(page, "Board");
  // One Tab stop: the first row while no document's page is open.
  await explorer(page)
    .getByRole("searchbox", { name: "Filter documents" })
    .focus();
  await page.keyboard.press("Tab");
  await expect(general).toBeFocused();
  await expect(
    dataTree(page).locator("[role=treeitem][tabindex='0']"),
  ).toHaveCount(1);

  // Down into a set; Left to the set, then Left closes it and Right opens
  // it again; Right then moves in.
  await page.keyboard.press("ArrowDown");
  await expect(notes).toBeFocused();
  await page.keyboard.press("ArrowLeft");
  await expect(general).toBeFocused();
  await page.keyboard.press("ArrowLeft");
  await expect(general).toHaveAttribute("aria-expanded", "false");
  await expect(notes).toHaveCount(0);
  await page.keyboard.press("ArrowRight");
  await expect(general).toHaveAttribute("aria-expanded", "true");
  await page.keyboard.press("ArrowRight");
  await expect(notes).toBeFocused();
  // End and Home: the last row (the empty Board) and the first.
  await page.keyboard.press("End");
  await expect(board).toBeFocused();
  await expect(board).toHaveAttribute("aria-level", "1");
  await page.keyboard.press("Home");
  await expect(general).toBeFocused();

  // Enter on a document opens its page; the focus stays on its row.
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowDown");
  await expect(plan).toBeFocused();
  await expect(plan).toHaveAttribute("aria-level", "2");
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("heading", { level: 1, name: "plan.md" }),
  ).toBeVisible();
  await expect(plan).toBeFocused();
  await expect(plan).toHaveAttribute("aria-current", "page");

  // F2 renames it; Escape keeps the name and gives the focus back.
  await page.keyboard.press("F2");
  const field = page.getByRole("textbox", { name: "Name for plan.md" });
  await expect(field).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(field).toHaveCount(0);
  await expect(plan).toBeFocused();
  // Tab goes on to its buttons, which show while they have the focus, and
  // Shift+Tab comes back.
  await page.keyboard.press("Tab");
  await expect(
    page.getByRole("button", { name: "Rename plan.md" }),
  ).toBeFocused();
  await page.keyboard.press("Tab");
  const actions = page.getByRole("button", { name: "plan.md actions" });
  await expect(actions).toBeFocused();
  await expect(actions.locator("xpath=..")).toHaveCSS("opacity", "1");
  for (let i = 0; i < 2; i++) await page.keyboard.press("Shift+Tab");
  await expect(plan).toBeFocused();

  // The row of the page open takes the Tab stop once the tree has had none.
  await page.reload();
  await explorer(page)
    .getByRole("searchbox", { name: "Filter documents" })
    .focus();
  await page.keyboard.press("Tab");
  await expect(plan).toBeFocused();
});

test("lists the section's pages, and the documents on theirs", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data");
  const nav = explorer(page).getByRole("navigation", {
    name: "Connectors pages",
  });
  await expect(dataTree(page)).toHaveCount(0);
  await nav.getByRole("link", { name: /^Documents/ }).click();
  await expect(page).toHaveURL(/\/data\/documents$/);
  await expect(nav).toHaveCount(0);
  await expect(
    explorer(page).getByRole("link", { name: "Documents", exact: true }),
  ).toHaveAttribute("aria-current", "page");
  await uploadInData(page, [file("notes.md", "# Notes\n\nHooli called.\n")]);
  const notes = row(page, "notes.md");
  // The Documents page opens no row; a document's page marks its row.
  await expect(current(page)).toHaveCount(0);
  await notes.getByRole("link").click();
  await expect(
    page.getByRole("heading", { level: 1, name: "notes.md" }),
  ).toBeVisible();
  await expect(notes).toHaveAttribute("aria-current", "page");
  // A page opened with its set closed opens it, once: closed again, it
  // stays closed on that page.
  const general = row(page, "General");
  await general.locator(":scope > .dt-row .dt-chevron").click();
  await expect(general).toHaveAttribute("aria-expanded", "false");
  await page.reload();
  await expect(general).toHaveAttribute("aria-expanded", "true");
  await expect(current(page)).toHaveAccessibleName("notes.md");
  await general.locator(":scope > .dt-row .dt-chevron").click();
  await expect(notes).toHaveCount(0);
  // The filter opens what it finds.
  const filter = explorer(page).getByRole("searchbox", {
    name: "Filter documents",
  });
  await filter.fill("notes");
  await expect(notes).toBeVisible();
  await filter.fill("zzz");
  await expect(
    explorer(page).getByText("No sets or documents match “zzz”."),
  ).toBeVisible();
  await filter.fill("");

  // All connectors goes back to the list of pages.
  await explorer(page).getByRole("link", { name: "All connectors" }).click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(nav).toBeVisible();
});

test("moves a document dragged onto another set", async ({ page }) => {
  await signIn(page);
  await uploadInData(page, [file("minutes.md", "# Minutes\n\nWe met.\n")]);
  await newSet(page, "Board");
  const minutes = row(page, "minutes.md"),
    board = row(page, "Board");
  await minutes.dragTo(board.locator(":scope > .dt-row"));
  // The move asks first, on the set it was dropped on.
  const move = page.getByRole("dialog", { name: "Move minutes.md" });
  await expect(move.getByRole("combobox", { name: "Set" })).toContainText(
    "Board",
  );
  await move.getByRole("button", { name: "Move" }).click();
  await expect(move).toHaveCount(0);
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Moved minutes.md to Board." }),
  ).toBeVisible();
  await expect(
    board.getByRole("treeitem", { name: "minutes.md" }),
  ).toBeVisible();
  await expect(
    row(page, "General").getByRole("treeitem", { name: "minutes.md" }),
  ).toHaveCount(0);

  // Its menu moves it too.
  await page.getByRole("button", { name: "minutes.md actions" }).click({
    force: true,
  });
  await page.getByRole("menuitem", { name: "Move to another set…" }).click();
  await expect(
    page
      .getByRole("dialog", { name: "Move minutes.md" })
      .getByRole("combobox", { name: "Set" }),
  ).toContainText("General");
});

test("opens a connection's own set, 50 documents at a time", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data?add=granola");
  const form = page.locator(".dc-connect-page");
  await form.getByLabel("API key").fill("grn_e2eTeamGranolaKey");
  await form.getByRole("button", { name: "Test connection" }).click();
  await form.getByRole("button", { name: "Connect and sync" }).click();
  await expect(
    page.getByRole("region", { name: "Documents" }).getByRole("listitem", {
      name: "Notes",
    }),
  ).toContainText("418 documents", { timeout: 15_000 });
  // Its sync writes each note into a set of its own, after people's.
  await page.goto("/data/documents");
  const notes = row(page, "Granola / Notes");
  await expect(notes).toHaveAttribute("aria-expanded", "false");
  await expect(notes.locator(":scope > .dt-row .dt-count")).toHaveText("418");
  await expect(notes.getByRole("button", { name: /^Upload into/ })).toHaveCount(
    0,
  );

  // Opened, the set reads its newest 50; Show more reads 50 more.
  await notes.locator(":scope > .dt-row").click();
  await expect(notes).toHaveAttribute("aria-expanded", "true");
  const documents = notes.getByRole("link");
  await expect(documents).toHaveCount(50);
  await expect(documents.first()).toHaveText("Weekly pipeline review");
  await notes.getByRole("button", { name: "Show more" }).click();
  await expect(documents).toHaveCount(100);
  // The arrow keys walk into the documents read.
  await notes.focus();
  await page.keyboard.press("ArrowRight");
  await expect(notes.getByRole("treeitem").first()).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(notes.getByRole("treeitem").nth(1)).toBeFocused();

  // A document opens its page, and its row is the page's; reloaded, its set
  // opens on it again.
  await documents.nth(1).click();
  await expect(page).toHaveURL(/\/data\/documents\/[^/]+$/);
  await expect(current(page)).toHaveAccessibleName("Globex renewal call");
  await notes.locator(":scope > .dt-row .dt-chevron").click();
  await expect(notes).toHaveAttribute("aria-expanded", "false");
  await page.reload();
  await expect(notes).toHaveAttribute("aria-expanded", "true");
  await expect(current(page)).toHaveAccessibleName("Globex renewal call");
});
