import type { Page } from "@playwright/test";
import { expect, mock, signIn, test } from "./support/mock";

// What a version changes from another (version-changes.tsx): its page's
// Changes from vN, and Make current listing what it drops before it
// replaces the current version. Acme's Sales graph has two agent drafts:
// version 2, current, adds People enrichment to version 1.

const SALES = "/ontology/ont_acme_sales";
const changesPanel = (page: Page, from: string) =>
  page.getByRole("region", { name: "Changes" }).filter({
    has: page.getByRole("heading", { level: 3, name: `Changes from ${from}` }),
  });
const setCurrents = async () =>
  (await mock.stats()).requests.filter((r) =>
    r.includes("ont_acme_sales:set-current"),
  );

test("Make current lists what a version drops, and asks before it replaces the current one", async ({
  page,
}) => {
  await signIn(page);
  await page.goto(`${SALES}/versions/ver_sales_1`);
  // Against the current version, version 1 lacks what enrichment added.
  const panel = changesPanel(page, "v2");
  await expect(panel.getByText("6 removed")).toBeVisible();
  await expect(panel.getByText("1 changed")).toBeVisible();
  await expect(panel.getByText(/\d+ added/)).toHaveCount(0);
  // What each is opens on request.
  await expect(panel.locator("details")).toHaveCount(0);
  await panel.getByRole("button", { name: "Show changes" }).click();
  await expect(
    panel.getByRole("button", { name: "Hide changes" }),
  ).toHaveAttribute("aria-expanded", "true");
  await expect(panel).toContainText(
    "v2 is the current version. Making this one current replaces it.",
  );
  // What it removed is open; what changed, on request.
  const removed = panel.locator("details").filter({ hasText: "Removed (6)" });
  await expect(removed).toHaveAttribute("open", "");
  for (const [kind, names] of [
    [
      "Properties",
      [
        "Person.country",
        "Person.current_title",
        "Person.location",
        "Person.profile_url",
      ],
    ],
    ["Links", ["worked_at"]],
    ["People enrichment", ["people"]],
  ] as const) {
    const group = removed.locator(".on-changes-groups > div").filter({
      has: page.getByRole("term").filter({ hasText: kind }),
    });
    await expect(group.getByRole("listitem")).toHaveText(
      names.map((n) => `Removed: ${n}`),
    );
  }
  const changed = panel.locator("details").filter({ hasText: "Changed (1)" });
  await expect(changed).not.toHaveAttribute("open", "");
  await changed.locator("summary").click();
  await expect(changed.getByRole("listitem")).toHaveText(["Person"]);
  await expect(panel.getByRole("link", { name: "Open v2" })).toHaveAttribute(
    "href",
    `${SALES}/versions/ver_sales_2`,
  );

  // Make current lists them, and keeping the current version is the default.
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Make version 1 current?" });
  await expect(dialog).toContainText(
    "v1 lacks 6 things that v2, the current version, defines. Once v1 is current, new loads stop writing them.",
  );
  // It lacks properties: set-current deletes their review decisions, which
  // switching back doesn't bring back.
  await expect(dialog).toContainText(
    "Review decisions about the types and properties it lacks are deleted, and making v2 current again doesn’t bring them back.",
  );
  await expect(dialog).not.toContainText("switch back");
  await expect(dialog.getByRole("listitem")).toHaveCount(6);
  const keep = dialog.getByRole("button", { name: "Keep v2 current" });
  await expect(keep).toBeFocused();
  await keep.click();
  await expect(dialog).toHaveCount(0);
  expect(await setCurrents()).toEqual([]);
  // Escape keeps it too.
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  await expect(dialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  expect(await setCurrents()).toEqual([]);

  // Confirmed, it is made current without them.
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  await dialog
    .getByRole("button", { name: "Make current without them" })
    .click();
  await expect(page.getByText("Version 1 is now current.")).toBeVisible();
  expect(await setCurrents()).toHaveLength(1);
  // Current now, and drafted from nothing before it: nothing to compare.
  await expect(changesPanel(page, "v2")).toHaveCount(0);

  // Version 2 drops nothing of version 1: Make current asks as it always has.
  await page.goto(`${SALES}/versions/ver_sales_2`);
  const back = changesPanel(page, "v1");
  await back.getByRole("button", { name: "Show changes" }).click();
  await expect(back).toContainText("v1 is the current version.");
  await expect(back.getByText("6 added")).toBeVisible();
  await expect(back.getByText("1 changed")).toBeVisible();
  await expect(back.getByText(/\d+ removed/)).toHaveCount(0);
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  const plain = page.getByRole("dialog", { name: "Make version 2 current?" });
  await expect(plain).toContainText(
    "The current version is replaced in this ontology. You can switch back at any time.",
  );
  await expect(plain.getByRole("listitem")).toHaveCount(0);
  await plain
    .getByRole("button", { name: "Make current", exact: true })
    .click();
  await expect(page.getByText("Version 2 is now current.")).toBeVisible();
  // Current again, it is compared with the version it was drafted on.
  await expect(back).toContainText(
    "v1 was current when this version was drafted.",
  );
  expect(await setCurrents()).toHaveLength(2);
});

test("says it couldn't read what the current version came from, never that it came from none, and Retry reads it", async ({
  page,
}) => {
  await signIn(page);
  const generation = /\/generations\/[^/?]+$/;
  await page.route(generation, (route) =>
    route.fulfill({ status: 404, json: { code: 5, message: "not found" } }),
  );
  await page.goto(`${SALES}/versions/ver_sales_2`);
  const row = page.getByRole("region", { name: "Changes" });
  await expect(row).toContainText("Couldn’t read the version to compare with");
  await expect(row).not.toContainText("drafted afresh");
  await page.unroute(generation);
  await row.getByRole("button", { name: "Retry" }).click();
  await expect(changesPanel(page, "v1").getByText("6 added")).toBeVisible();
});

test("versions of two formats aren't compared, and Make current asks as it always has", async ({
  page,
}) => {
  await signIn(page);
  // Customer contracts: version 1, current, is a Definition v1; version 3
  // an agent draft.
  await page.goto("/ontology/ont_acme_contracts/versions/ver_seed_3");
  await expect(
    page.getByRole("heading", { level: 1, name: "Version 3" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Make version 3 current?" });
  await expect(dialog).toContainText(
    "The current version is replaced in this ontology.",
  );
  await expect(
    dialog.getByRole("button", { name: "Make current" }),
  ).toBeEnabled();
  await expect(
    page.getByText(
      "What changed can’t be listed: it can’t be compared with the current version.",
    ),
  ).toBeVisible();
  await expect(page.getByText(/^Changes from/)).toHaveCount(0);
  await dialog.getByRole("button", { name: "Cancel" }).click();
});

test("a comparison that can't be read says so, and Make current warns until it is checked again", async ({
  page,
}) => {
  await signIn(page);
  // The current version can't be read (a client error, so no retry).
  const current =
    "**/papi/v1/workspaces/*/foundry/ontologies/ont_acme_sales/versions/ver_sales_2";
  await page.route(current, (route) =>
    route.fulfill({ status: 400, json: { code: 3, message: "nope" } }),
  );
  await page.goto(`${SALES}/versions/ver_sales_1`);
  await expect(
    page.getByText(
      "Couldn’t read the version to compare with to show what changed.",
    ),
  ).toBeVisible();
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Make version 1 current?" });
  await expect(dialog).toContainText(
    "Couldn’t read the versions to check what this one lacks of the current one",
  );
  // Unchecked, it says so on its button.
  await expect(
    dialog.getByRole("button", { name: "Make current without checking" }),
  ).toBeEnabled();

  // Read again, it lists what it drops.
  await page.unroute(current);
  await dialog.getByRole("button", { name: "Check again" }).click();
  await expect(dialog.getByRole("listitem")).toHaveCount(6);
  await expect(
    dialog.getByRole("button", { name: "Keep v2 current" }),
  ).toBeVisible();
  await dialog.getByRole("button", { name: "Keep v2 current" }).click();
  expect(await setCurrents()).toEqual([]);
});

test("Founder's card lists what a version made current drops", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  await page.goto(SALES);
  await expect(
    page
      .getByRole("button", { name: "Founder side chat", exact: true })
      .filter({ visible: true })
      .first(),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+j");
  const dock = page.getByRole("complementary", { name: "Founder" });
  await dock.getByRole("textbox", { name: "Message" }).fill("Make v1 current");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  const card = dock.getByRole("region", {
    name: "Action: Make v1 current for “Sales graph”",
  });
  await expect(card).toContainText(
    "It lacks 6 things v2 defines, and new loads stop writing them: the property Person.country, the property Person.current_title, the property Person.location, the property Person.profile_url, the link worked_at and the People enrichment item people.",
    { timeout: 15_000 },
  );
});
