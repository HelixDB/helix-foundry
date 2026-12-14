import type { Page } from "@playwright/test";
import {
  CONTRACT,
  expect,
  file,
  loadContracts,
  mock,
  signIn,
  test,
  uploadInData,
} from "./support/mock";

// Staged loads: a load written beside the current one, which keeps serving
// until a person makes the staged one current or discards it. Its row on
// the Loads list says it is staged and how long it has waited, its review
// cards read only (`?load=`), and Make current or Discard decide it.

const O = "/ontology/ont_acme_contracts";

const loadsGrid = (page: Page) => page.getByRole("grid", { name: "Loads" });
const loadRow = (page: Page, id: string) =>
  loadsGrid(page)
    .getByRole("row")
    .filter({ has: page.locator(`a[href$="/loads/${id}"]`) });

/** Stages a load of version 3 from the Load dialog; the staged load's id. */
async function stage(page: Page): Promise<string> {
  await page.goto(`${O}#loads`);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  const dialog = page.getByRole("dialog", {
    name: "Load version 3 into contracts?",
  });
  await dialog
    .getByRole("checkbox", {
      name: /Keep serving the current load until I make this one current/,
    })
    .check();
  const staging = page.getByRole("dialog", {
    name: "Stage version 3 into contracts?",
  });
  await expect(staging).toContainText(
    "beside the current load (a load of this version too), which keeps serving reads",
  );
  const sent = page.waitForRequest(
    (r) =>
      r.method() === "POST" &&
      r.url().endsWith("/loads") &&
      r.postDataJSON()?.staged === true,
  );
  await staging.getByRole("button", { name: "Stage", exact: true }).click();
  await sent;
  await expect(page).toHaveURL(/\/loads\/load_/);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 20_000 });
  return new URL(page.url()).pathname.split("/").pop()!;
}

test("stages a load beside the current one, reads its cards, then makes it current", async ({
  page,
}) => {
  await signIn(page);
  await uploadInData(page, [file("contract.md", CONTRACT)]);
  await loadContracts(page);
  await page.goto(`${O}#loads`);
  const current = new URL(
    await loadsGrid(page)
      .getByRole("row")
      .filter({ hasText: "Current" })
      .locator('a[href*="/loads/"]')
      .first()
      .evaluate((a) => (a as HTMLAnchorElement).href),
  ).pathname
    .split("/")
    .pop()!;

  const staged = await stage(page);
  // Its end never made it current: the first load still serves.
  await page.goto(`${O}#loads`);
  await expect(loadRow(page, current)).toContainText("Current");
  const row = loadRow(page, staged);
  await expect(row).toContainText("Staged");
  await expect(row).not.toContainText("Current");
  // How long it has waited: nothing discards it on its own.
  await expect(row).toContainText(/staged (just now|\d+[mhd] ago)/);
  // The overview says it waits for a person.
  await page.goto(O);
  await expect(
    page.getByText("A new load of v3 is staged, ready to review"),
  ).toBeVisible();

  // Its review cards, read only until it is made current.
  await page.goto(`${O}#loads`);
  await loadRow(page, staged)
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await page.getByRole("menuitem", { name: "Review cards" }).click();
  await expect(page).toHaveURL(new RegExp(`/review\\?load=${staged}`));
  const note = page.getByRole("note").filter({
    hasText: "Make the staged load current to settle these.",
  });
  await expect(note).toBeVisible();
  await expect(note).toContainText("the current load keeps serving");
  // A card shows, with no choices to settle it, nor a batch.
  await expect(
    page.locator(".rv-walk-main").getByRole("heading", { level: 2 }),
  ).toBeVisible();
  await expect(page.getByRole("list", { name: "Choices" })).toHaveCount(0);
  await expect(page.getByText("Accept all like this")).toHaveCount(0);

  // Make current, from its review note: the same version, so no version
  // choice.
  await note.getByRole("button", { name: "Make v3 current" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Make the staged v3 current?",
  });
  await expect(confirm).toContainText("v3 stays as the load to switch back to");
  await expect(confirm.getByRole("checkbox")).toHaveCount(0);
  const promoted = page.waitForRequest(
    (r) =>
      r.method() === "POST" && r.url().endsWith(`/loads/${staged}:set-current`),
  );
  await confirm.getByRole("button", { name: "Make current" }).click();
  await promoted;
  await expect(page.getByText("v3 is the current load")).toBeVisible();
  // Its cards are the current load's now, and settled here.
  await expect(note).toHaveCount(0);
  await page.goto(`${O}#loads`);
  await expect(loadRow(page, staged)).toContainText("Current");
  await expect(loadRow(page, staged)).not.toContainText("Staged");
});

test("stages another version, then makes it and its version current", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  // A done version that isn't current is only staged.
  await page.goto(`${O}/versions/ver_seed_2`);
  await page.getByRole("button", { name: "Stage a load" }).click();
  const dialog = page.getByRole("dialog", {
    name: "Stage version 2 into contracts?",
  });
  await expect(dialog.getByRole("checkbox")).toHaveCount(0);
  // Another version: the current load is named by its own.
  await expect(dialog).toContainText(
    "beside the current load, v3, which keeps serving reads",
  );
  const sent = page.waitForRequest(
    (r) =>
      r.method() === "POST" &&
      r.url().endsWith("/loads") &&
      r.postDataJSON()?.staged === true &&
      r.postDataJSON()?.versionId === "ver_seed_2",
  );
  await dialog.getByRole("button", { name: "Stage", exact: true }).click();
  await sent;
  await expect(page).toHaveURL(/\/loads\/load_/);
  const staged = new URL(page.url()).pathname.split("/").pop()!;
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 20_000 });

  await page.goto(O);
  await expect(page.getByText("v2 is staged, ready to review")).toBeVisible();
  await expect(
    page.getByText("v3, the current load, keeps serving."),
  ).toBeVisible();

  await page.goto(`${O}#loads`);
  await loadRow(page, staged)
    .getByRole("button", { name: "More actions for v2" })
    .click();
  await page.getByRole("menuitem", { name: "Make current" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Make the staged v2 current?",
  });
  await expect(
    confirm.getByRole("checkbox", {
      name: "Also make v2 the current version, so new loads write it",
    }),
  ).toBeChecked();
  // Checked as the version page's Make current checks it: what it lacks of
  // v3, which new loads stop writing.
  await expect(confirm).toContainText("v2 lacks");
  const without = confirm.getByRole("button", {
    name: /^Make current without/,
  });
  await expect(without).toBeEnabled();
  const loadCurrent = page.waitForRequest(
    (r) =>
      r.method() === "POST" && r.url().endsWith(`/loads/${staged}:set-current`),
  );
  const versionCurrent = page.waitForRequest(
    (r) =>
      r.method() === "POST" &&
      r.url().endsWith("/ont_acme_contracts:set-current") &&
      r.postDataJSON()?.versionId === "ver_seed_2" &&
      r.postDataJSON()?.expectedCurrentVersionId === "ver_seed_3",
  );
  await without.click();
  await loadCurrent;
  await versionCurrent;
  await expect(
    page.getByText("v2 is the current load and version"),
  ).toBeVisible();
  await expect(loadRow(page, staged)).toContainText("Current");
  await page.goto(`${O}/versions/ver_seed_2`);
  await expect(page.getByRole("button", { name: "Make current" })).toHaveCount(
    0,
  );
});

test("discards a staged load while it is written", async ({ page }) => {
  await signIn(page);
  await loadContracts(page);
  // Slow enough to stay writing while it is discarded.
  await mock.configure({ loadStepMs: 60_000 });
  await page.goto(`${O}#loads`);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await page
    .getByRole("dialog", { name: "Load version 3 into contracts?" })
    .getByRole("checkbox", { name: /Keep serving the current load/ })
    .check();
  await page
    .getByRole("dialog", { name: "Stage version 3 into contracts?" })
    .getByRole("button", { name: "Stage", exact: true })
    .click();
  await expect(page).toHaveURL(/\/loads\/load_/);
  const staged = new URL(page.url()).pathname.split("/").pop()!;
  await page.goto(O);
  // The overview's live callout says it is staged, and Discard stops it.
  const live = page.getByRole("status").filter({ hasText: /^Staging v3/ });
  await expect(live).toBeVisible();
  await expect(live.getByRole("button", { name: "Discard" })).toBeVisible();

  await page.goto(`${O}#loads`);
  await loadRow(page, staged)
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await page.getByRole("menuitem", { name: "Discard" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Discard the staged v3?",
  });
  const cancelled = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith(`/loads/${staged}:cancel`),
  );
  await confirm.getByRole("button", { name: "Discard load" }).click();
  await cancelled;
  await expect(page.getByText("Discarded v3")).toBeVisible();
  await expect(
    loadsGrid(page).getByRole("row").filter({ hasText: "Current" }),
  ).toHaveCount(1);
});

test("discards a staged load, and refuses a second while one waits", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  const staged = await stage(page);

  // One waits: the dialog's option says so, and stays off.
  await page.goto(`${O}#loads`);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  const dialog = page.getByRole("dialog", {
    name: "Load version 3 into contracts?",
  });
  const option = dialog.getByRole("checkbox", {
    name: /Keep serving the current load until I make this one current/,
  });
  await expect(option).toBeDisabled();
  await expect(dialog).toContainText("is staged already");
  await dialog.getByRole("button", { name: "Cancel" }).click();

  // Discard: what it wrote is deleted, and the current load serves on.
  await loadRow(page, staged)
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await page.getByRole("menuitem", { name: "Discard" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Discard the staged v3?",
  });
  await expect(confirm).toContainText("The current load keeps serving.");
  const deleted = page.waitForRequest(
    (r) => r.method() === "DELETE" && r.url().endsWith(`/loads/${staged}`),
  );
  await confirm.getByRole("button", { name: "Discard load" }).click();
  await deleted;
  await expect(loadRow(page, staged)).toHaveCount(0, { timeout: 15_000 });
  await expect(
    loadsGrid(page).getByRole("row").filter({ hasText: "Current" }),
  ).toHaveCount(1);
});
