import { readFileSync } from "node:fs";
import { expect, test as base, type Page } from "@playwright/test";
import { e2eLocalPorts } from "../../../mock/env";
import { choose } from "../support/mock";

// Settings › Security's audit log in a local build, against its own mock: the owner
// (Ada, never signed in) sees Acme's whole history, with no plan's gate,
// changes made through Founder say so, and Export downloads JSON Lines.

const MOCK = `http://127.0.0.1:${e2eLocalPorts.mock}`;
const SEEDED = 96;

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

const grid = (page: Page) => page.getByRole("grid", { name: "Audit log" });
const loaded = async (page: Page) =>
  Number(await grid(page).getAttribute("aria-rowcount")) - 1;

test("the owner reads the whole log and exports JSON Lines", async ({
  page,
}) => {
  await page.goto("/settings");
  await page
    .getByRole("navigation", { name: "Settings pages" })
    .getByRole("link", { name: "Security" })
    .click();
  await expect(page).toHaveURL(/\/settings\/security$/);
  await expect(grid(page)).not.toHaveAttribute("aria-busy", "true");
  // No plan: no 30-day note, and Export.
  await expect(page.getByText("Free shows the last 30 days")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Export" })).toBeVisible();
  // Nor a note about the Helix dashboard's changes: a local install has none.
  await expect(page.getByText(/changed in the Helix dashboard/)).toHaveCount(0);

  // The whole history, back to the first project 60 days ago.
  expect(await loaded(page)).toBe(50);
  await page.getByRole("button", { name: "Load more" }).click();
  await expect.poll(() => loaded(page)).toBe(SEEDED);

  // The directory's changes are this install's to record: Ada's revoked
  // agent key, and the first project by name.
  await choose(
    page.getByRole("combobox", { name: "Area", exact: true }),
    "Access",
  );
  await choose(
    page.getByRole("combobox", { name: "Action", exact: true }),
    "Revoked an agent key",
  );
  await expect(page).toHaveURL(/[?&]action=agent_key_revoked(&|$)/);
  await expect.poll(() => loaded(page)).toBe(1);
  await expect(grid(page)).toContainText("Old import script");
  await page.getByRole("button", { name: "Clear", exact: true }).click();
  await page
    .getByRole("searchbox", { name: "Search the audit log" })
    .fill("Production");
  await expect(grid(page)).toContainText("Created a project");
  await page.getByRole("button", { name: "Clear", exact: true }).click();
  await expect(page).toHaveURL(/\/settings\/security$/);

  // Changes made through Founder: Ada's, and the agent key's.
  await choose(
    page.getByRole("combobox", { name: "Source", exact: true }),
    "Founder",
  );
  await expect(page).toHaveURL(/[?&]source=founder(&|$)/);
  await expect(grid(page)).toContainText("Asked a question");
  await expect(grid(page)).toContainText("via Founder");
  const actors = await grid(page)
    .locator('[role=row][aria-rowindex]:not([aria-rowindex="1"])')
    .evaluateAll((rows) =>
      rows.map((r) =>
        (r.children[1] as HTMLElement).innerText.replace(/\s+/g, " ").trim(),
      ),
    );
  expect(actors.length).toBeGreaterThan(0);
  for (const actor of actors) expect(actor).toMatch(/via Founder$/);
  expect(actors).toContain("Ada Lovelace via Founder");

  // Export what the filter holds, as JSON Lines: the events as the API
  // gave them.
  await page.getByRole("button", { name: "Export" }).click();
  const download = page.waitForEvent("download");
  await page.getByRole("menuitem", { name: "JSON Lines" }).click();
  const file = await download;
  expect(file.suggestedFilename()).toMatch(
    /^audit-acme-start-\d{4}-\d{2}-\d{2}\.jsonl$/,
  );
  const events = readFileSync((await file.path())!, "utf8")
    .split("\n")
    .filter(Boolean)
    .map(
      (line) =>
        JSON.parse(line) as {
          action: string;
          actor: { id: string; source: string };
        },
    );
  expect(events).toHaveLength(actors.length);
  for (const e of events)
    expect(e.actor.source).toBe("FOUNDRY_AUDIT_SOURCE_FOUNDER");
  expect(events).toContainEqual(
    expect.objectContaining({
      action: "FOUNDRY_AUDIT_ACTION_QUESTION_ASKED",
      actor: expect.objectContaining({ id: "usr_ada" }),
    }),
  );
});
