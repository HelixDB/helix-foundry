import type { Page } from "@playwright/test";
import { expect, mock, postToWfe, signIn, test } from "./support/mock";

// Building a new version on an existing one (issue #408): Generate builds
// on the current version by default, keeps what it has, says what it built
// on, shows what a draft changed, and asks before making current a version
// that lacks what the current one has.

const O = "/ontology/ont_acme_contracts";
const API = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts";
const generate = (page: Page) =>
  page.getByRole("button", { name: "Generate", exact: true });

// Customer contracts' version 3, a finished agent draft, made current in
// place of its hand-written version 1.
async function makeV3Current(page: Page) {
  await page.goto(O);
  await postToWfe(page, `${API}:set-current`, {
    versionId: "ver_seed_3",
    expectedCurrentVersionId: "ver_seed_1",
  });
}

test("builds on the current version by default and keeps every item of it", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 200 });
  await signIn(page);
  await makeV3Current(page);
  await page.goto(`${O}/generate`);
  await expect(
    page.getByRole("radio", { name: "Build on a version" }),
  ).toBeChecked();
  await expect(
    page.getByRole("combobox", { name: "Version to build on" }),
  ).toContainText("v3");
  await expect(page.getByText(/starts from everything v3 has/)).toBeVisible();
  const sent = page.waitForRequest(/ont_acme_contracts:generate$/);
  await generate(page).click();
  const body = (await sent).postDataJSON();
  // The base shown is sent, so a version made current meanwhile changes
  // nothing.
  expect(body).toEqual(
    expect.objectContaining({ baseVersionId: "ver_seed_3" }),
  );
  expect(body).not.toHaveProperty("fromScratch");
  await expect(page).toHaveURL(/\/generations\/gen_/);
  await expect(page.getByText("Built on", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("link", { name: "v3", exact: true }),
  ).toBeVisible();
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  // The new version keeps every item of version 3: nothing removed.
  const line = page.locator(".on-changes-line");
  await expect(line).toContainText("Compared with v3:");
  await expect(line).not.toContainText("removed");
  await page.getByRole("link", { name: "Review version 4" }).click();
  const changes = page.locator(".on-changes");
  await expect(
    changes.getByRole("heading", { name: "Changes from v3" }),
  ).toBeVisible();
  await expect(changes).toContainText(
    "Built on v3: the draft started from everything v3 has.",
  );
  await expect(changes.getByText(/^Removed/)).toHaveCount(0);
  // Nothing lacking: Make current is today's one confirmation.
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Make version 4 current?" });
  await expect(dialog).toContainText("You can switch back at any time.");
  await dialog
    .getByRole("button", { name: "Make current", exact: true })
    .click();
  await expect(page.getByText("Version 4 is now current.")).toBeVisible();
});

test("starts over when asked, and says so", async ({ page }) => {
  await mock.configure({ ontologyStepMs: 200 });
  await signIn(page);
  await makeV3Current(page);
  await page.goto(`${O}/generate`);
  await page
    .getByRole("radio", { name: "Start over from the sources" })
    .check();
  await expect(
    page.getByRole("combobox", { name: "Version to build on" }),
  ).toHaveCount(0);
  await expect(
    page.getByText(/v3 stays current until you make the new draft current/),
  ).toBeVisible();
  const sent = page.waitForRequest(/ont_acme_contracts:generate$/);
  await generate(page).click();
  expect((await sent).postDataJSON()).toMatchObject({ fromScratch: true });
  await expect(
    page.getByText("Started over from the sources", { exact: true }),
  ).toBeVisible();
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  await page.getByRole("link", { name: "Review version 4" }).click();
  await expect(page.locator(".on-changes")).toContainText(
    "Started over from the sources while v3 was current.",
  );
});

test("offers only finished drafts to build on, and says why not the others", async ({
  page,
}) => {
  await signIn(page);
  // Version 1, current, is hand-written.
  await page.goto(`${O}/generate`);
  await expect(
    page.getByText(
      "v1 can’t be built on: it is a hand-written definition, not an agent draft. Choose another version to build on, or start over.",
    ),
  ).toBeVisible();
  await page.getByRole("radio", { name: "Build on a version" }).check();
  await page.getByRole("combobox", { name: "Version to build on" }).click();
  const options = page.getByRole("listbox").getByRole("option");
  await expect(options.filter({ hasText: /^v3/ })).toHaveCount(1);
  await expect(options.filter({ hasText: /^v1\b/ })).toHaveCount(0);
  await page.keyboard.press("Escape");
  // A version page offers no Generate from this version for it, either.
  await page.goto(`${O}/versions/ver_seed_1`);
  await expect(
    page.getByRole("heading", { level: 1, name: "Version 1" }),
  ).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Generate from this version" }),
  ).toHaveCount(0);
  // A link naming it falls back, saying so.
  await page.goto(`${O}/generate?base=ver_seed_1`);
  await expect(
    page.getByText(/The version the link asked to build on can’t be built on/),
  ).toBeVisible();
});

test("warns when a source the base reads is unticked", async ({ page }) => {
  await signIn(page);
  await makeV3Current(page);
  await page.goto(`${O}/generate`);
  await expect(
    page.getByRole("radio", { name: "Build on a version" }),
  ).toBeChecked();
  const warning = page.getByText(/v3 reads Stripe .*which you’ve unticked/);
  await expect(warning).toHaveCount(0);
  await page
    .getByRole("list", { name: "Connectors" })
    .getByRole("checkbox", { name: /Stripe/ })
    .uncheck();
  await expect(warning).toBeVisible();
  // Starting over loses nothing the base fills: no warning.
  await page
    .getByRole("radio", { name: "Start over from the sources" })
    .check();
  await expect(warning).toHaveCount(0);
});

test("shows what a draft dropped, and asks before making it current", async ({
  page,
}) => {
  await mock.configure({
    ontologyStepMs: 200,
    ontologyDropOnExtend: ["type.Contract", "rule.co_signers"],
  });
  await signIn(page);
  await makeV3Current(page);
  await page.goto(`${O}/generate`);
  await page.getByLabel("Goal").fill("Contracts and their renewals");
  await generate(page).click();
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  // The generation's page counts it, naming what the draft lacks.
  const line = page.locator(".on-changes-line");
  await expect(line).toContainText("2 removed");
  await expect(line).toContainText(
    "it lacks the type Contract and the rule co signers",
  );
  await line.getByRole("link", { name: "See what changed" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Version 4" }),
  ).toBeVisible();

  // Its page lists them, what it removed open.
  const changes = page.locator(".on-changes");
  await expect(changes.getByText("2 removed")).toBeVisible();
  const removed = changes.locator("details").filter({ hasText: "Removed (2)" });
  await expect(removed).toHaveAttribute("open", "");
  await expect(removed.getByRole("listitem")).toHaveText([
    "Removed: Contract",
    "Removed: co signers",
  ]);

  // Make current asks, with both ways out; keeping version 3 is focused.
  const make = page.getByRole("button", { name: "Make current", exact: true });
  await make.click();
  const dialog = page.getByRole("dialog", { name: "Make version 4 current?" });
  await expect(dialog).toContainText("v4 lacks 2 items that v3 has.");
  await expect(dialog.getByRole("listitem")).toHaveText([
    "Removed: Contract",
    "Removed: co signers",
  ]);
  const keep = dialog.getByRole("button", { name: "Keep v3 current" });
  await expect(keep).toBeFocused();
  // Drafting again on version 3, with the same goal, is a link away.
  const again = dialog.getByRole("link", { name: "Generate again on v3" });
  await expect(again).toHaveAttribute("href", /base=ver_seed_3/);
  await expect(again).toHaveAttribute(
    "href",
    /goal=Contracts\+and\+their\+renewals/,
  );
  await keep.click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByText("Not current")).toBeVisible();
  expect(
    (await mock.stats()).requests.filter((r) =>
      r.includes("ont_acme_contracts:set-current"),
    ),
  ).toHaveLength(1);

  // Or make it current without them.
  await make.click();
  await dialog
    .getByRole("button", { name: "Make current without them" })
    .click();
  await expect(page.getByText("Version 4 is now current.")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Make current", exact: true }),
  ).toHaveCount(0);
});

test("asks before making an older finished draft current over what it lacks", async ({
  page,
}) => {
  await signIn(page);
  // The Sales graph's version 2, current, added People enrichment to 1.
  await page.goto("/ontology/ont_acme_sales/versions/ver_sales_1");
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Make version 1 current?" });
  await expect(dialog).toContainText("v1 lacks 2 items that v2 has.");
  await expect(dialog.getByText("Links", { exact: true })).toBeVisible();
  await expect(
    dialog.getByText("People enrichment", { exact: true }),
  ).toBeVisible();
  await dialog
    .getByRole("button", { name: "Make current without them" })
    .click();
  await expect(page.getByText("Version 1 is now current.")).toBeVisible();
});

test("Try again repeats the version a generation built on, or starting over", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 200, ontologyOutcome: "fail" });
  await signIn(page);
  await makeV3Current(page);
  // Built on version 2, an earlier finished draft.
  await page.goto(`${O}/generate?base=ver_seed_2`);
  await expect(
    page.getByRole("combobox", { name: "Version to build on" }),
  ).toContainText("v2");
  await generate(page).click();
  await expect(page.getByText("The draft failed")).toBeVisible({
    timeout: 15_000,
  });
  await page.getByRole("link", { name: "Try again" }).click();
  await expect(page).toHaveURL(/base=ver_seed_2/);
  await expect(
    page.getByRole("radio", { name: "Build on a version" }),
  ).toBeChecked();
  await expect(
    page.getByRole("combobox", { name: "Version to build on" }),
  ).toContainText("v2");

  // Started over.
  await page
    .getByRole("radio", { name: "Start over from the sources" })
    .check();
  await generate(page).click();
  await expect(page.getByText("The draft failed")).toBeVisible({
    timeout: 15_000,
  });
  await page.getByRole("link", { name: "Try again" }).click();
  await expect(page).toHaveURL(/from_scratch=1/);
  await expect(
    page.getByRole("radio", { name: "Start over from the sources" }),
  ).toBeChecked();
});

test("Try again of a generation from before drafts built on versions takes today's default", async ({
  page,
}) => {
  await signIn(page);
  // Renewals' newest generation failed before generations built on
  // versions: it names the version that was current, and never asked to
  // start over.
  await page.goto("/ontology/ont_acme_renewals/generations/gen_renewals_2");
  await page.getByRole("link", { name: "Try again" }).click();
  await expect(page).not.toHaveURL(/from_scratch=1/);
  await expect(
    page.getByRole("radio", { name: "Build on a version" }),
  ).toBeChecked();
});

test("keeps both of Make current's ways on a phone's screen", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page);
  await page.goto("/ontology/ont_acme_sales/versions/ver_sales_1");
  await page.getByRole("button", { name: "Make current", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Make version 1 current?" });
  for (const name of ["Keep v2 current", "Make current without them"]) {
    const box = (await dialog.getByRole("button", { name }).boundingBox())!;
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(390);
  }
});

test("shows a plain member what changed, with nothing to choose", async ({
  page,
}) => {
  await signIn(page, "alan@example.com");
  await page.goto("/ontology/ont_acme_sales/versions/ver_sales_2");
  // Version 2 built on version 1 and added People enrichment.
  const changes = page.locator(".on-changes");
  await expect(
    changes.getByRole("heading", { name: "Changes from v1" }),
  ).toBeVisible();
  await expect(changes).toContainText("2 added");
  await expect(
    page.getByRole("link", { name: "Generate from this version" }),
  ).toHaveCount(0);
  await page.goto("/ontology/ont_acme_sales/versions/ver_sales_1");
  await expect(
    page.getByRole("heading", { level: 1, name: "Version 1" }),
  ).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Generate from this version" }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Make current" })).toHaveCount(
    0,
  );
  await page.goto("/ontology/ont_acme_sales/generate");
  await expect(
    page.getByText("Only owners and admins can generate"),
  ).toBeVisible();
  await expect(
    page.getByRole("radio", { name: "Build on a version" }),
  ).toHaveCount(0);
});

test("Founder's draft card says what it builds on", async ({ page }) => {
  await mock.configure({ agentStepMs: 100 });
  await signIn(page);
  await page.goto("/ontology/ont_acme_sales");
  await expect(
    page
      .getByRole("button", { name: "Founder", exact: true })
      .filter({ visible: true })
      .first(),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+j");
  const dock = page.getByRole("complementary", { name: "Founder" });
  const say = async (text: string) => {
    await dock.getByRole("textbox", { name: "Message" }).fill(text);
    await dock.getByRole("button", { name: "Send", exact: true }).click();
  };
  const cards = dock.getByRole("region", {
    name: "Action: Draft a new version of “Sales graph”",
  });
  await say("Draft a new version of Sales graph");
  await expect(cards.first()).toContainText(
    "v2: keeps its types, links, mappings and rules",
  );
  await say("Draft a new version of Sales graph from scratch");
  await expect(cards).toHaveCount(2, { timeout: 15_000 });
  await expect(cards.nth(1)).toContainText(
    "Nothing: starts over from the sources",
  );
});

test("waits for the current version's read before choosing, so Start over is what it sends", async ({
  page,
}) => {
  await signIn(page);
  await makeV3Current(page);
  // The current version's read fails until Retry.
  let failing = true;
  await page.route(
    "**/papi/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts/versions/ver_seed_3",
    (route) =>
      failing
        ? route.fulfill({
            status: 503,
            contentType: "application/json",
            body: JSON.stringify({ code: 14, message: "unavailable" }),
          })
        : route.fallback(),
  );
  await page.goto(`${O}/generate`);
  await expect(
    page.getByText(
      /Couldn’t read the current version \(v3\) to see whether it can be built on/,
    ),
  ).toBeVisible();
  // Nothing is chosen for the person while it can't be told, and Generate
  // waits.
  await expect(
    page.getByRole("radio", { name: "Start over from the sources" }),
  ).toHaveCount(0);
  await expect(generate(page)).toBeDisabled();
  failing = false;
  await page
    .getByRole("region", { name: "How to draft" })
    .getByRole("button", { name: "Retry" })
    .click();
  await expect(
    page.getByRole("radio", { name: "Build on a version" }),
  ).toBeChecked();
  // Starting over says so, whatever the WFE's default would be.
  await page
    .getByRole("radio", { name: "Start over from the sources" })
    .check();
  const sent = page.waitForRequest(/ont_acme_contracts:generate$/);
  await generate(page).click();
  const body = (await sent).postDataJSON();
  expect(body).toMatchObject({ fromScratch: true });
  expect(body).not.toHaveProperty("baseVersionId");
});

// Founder's draft on an older version than the newest it could build on
// says so on its card, and asks before it runs: Cancel runs nothing, and
// "anyway" builds on the version the card names.
test("Founder's draft on an older version says so and asks before it runs", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, ontologyStepMs: 200 });
  await signIn(page);
  await page.goto("/ontology/ont_acme_sales");
  await expect(
    page
      .getByRole("button", { name: "Founder", exact: true })
      .filter({ visible: true })
      .first(),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+j");
  const dock = page.getByRole("complementary", { name: "Founder" });
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("Draft a new version of Sales graph, build on v1");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  const card = dock.getByRole("region", {
    name: "Action: Draft a new version of “Sales graph”",
  });
  await expect(card).toContainText(
    "v2, the current version, is newer than v1: this draft starts from v1’s types, links, mappings and rules, without what v2 added.",
  );
  await expect(card).not.toContainText("No longer the newest");

  await card.getByRole("button", { name: "Generate", exact: true }).click();
  const ask = page.getByRole("dialog", { name: "Build on v1, not v2?" });
  await expect(ask).toBeVisible();
  await expect(ask.getByRole("button", { name: "Cancel" })).toBeFocused();
  await expect(
    ask.getByRole("link", { name: "Generate on v2 instead" }),
  ).toBeVisible();
  await ask.getByRole("button", { name: "Cancel" }).click();
  await expect(ask).toHaveCount(0);
  await expect(
    card.getByRole("button", { name: "Generate", exact: true }),
  ).toBeVisible();

  await card.getByRole("button", { name: "Generate", exact: true }).click();
  await page
    .getByRole("dialog", { name: "Build on v1, not v2?" })
    .getByRole("button", { name: "Generate on v1 anyway" })
    .click();
  await expect(card.getByText("Ran", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  // It built on v1, as the card said.
  const newest = await page.evaluate(async () => {
    const r = await fetch(
      "/papi/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_sales/generations?limit=1",
    );
    return (await r.json()).generations?.[0];
  });
  expect(newest).toMatchObject({
    baseVersionId: "ver_sales_1",
    extendsBase: true,
  });
});

// A version that appears after Founder prepared a draft's card makes the
// card no longer the newest: it says so, and its Run asks first, offering
// Generate on the newer version with the card's goal and sources.
test("a card a newer version overtook says it's no longer the newest", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 100, ontologyStepMs: 200 });
  await signIn(page);
  await page.goto("/ontology/ont_acme_sales");
  await expect(
    page
      .getByRole("button", { name: "Founder", exact: true })
      .filter({ visible: true })
      .first(),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+j");
  const dock = page.getByRole("complementary", { name: "Founder" });
  const cards = dock.getByRole("region", {
    name: "Action: Draft a new version of “Sales graph”",
  });
  const say = async (text: string) => {
    await dock.getByRole("textbox", { name: "Message" }).fill(text);
    await dock.getByRole("button", { name: "Send", exact: true }).click();
  };
  await say("Draft a new version of Sales graph, goal: add renewals");
  await expect(cards).toHaveCount(1, { timeout: 15_000 });
  await say("Draft a new version of Sales graph, goal: add shipments");
  await expect(cards).toHaveCount(2, { timeout: 15_000 });
  for (const i of [0, 1])
    await expect(cards.nth(i)).toContainText(
      "v2: keeps its types, links, mappings and rules",
    );
  await expect(cards.nth(1)).not.toContainText("is newer than");

  // The first runs, drafting v3.
  await cards
    .nth(0)
    .getByRole("button", { name: "Generate", exact: true })
    .click();
  await expect(cards.nth(0).getByText("Ran", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  await expect
    .poll(
      () =>
        page.evaluate(async () => {
          const r = await fetch(
            "/papi/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_sales/versions?limit=100",
          );
          return ((await r.json()).versions ?? []).length as number;
        }),
      { timeout: 20_000 },
    )
    .toBeGreaterThanOrEqual(3);

  // The second, prepared on v2, asks first.
  const second = cards.nth(1);
  await second.getByRole("button", { name: "Generate", exact: true }).click();
  const ask = page.getByRole("dialog", { name: "Build on v2, not v3?" });
  await expect(ask).toBeVisible();
  await expect(ask).toContainText(
    "v3 appeared after Founder prepared this, so the card didn’t say so.",
  );
  await expect(second).toContainText(
    "No longer the newest version: v3 appeared after Founder prepared this.",
  );
  await ask.getByRole("link", { name: "Generate on v3 instead" }).click();
  await expect(page).toHaveURL(/\/ontology\/ont_acme_sales\/generate\?/);
  const url = new URL(page.url());
  expect(url.searchParams.get("goal")).toBe("add shipments");
  await expect(
    page.getByRole("combobox", { name: "Version to build on" }),
  ).toContainText("v3");
});
