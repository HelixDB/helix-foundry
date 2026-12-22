import { readFileSync } from "node:fs";
import type { Locator, Page } from "@playwright/test";
import {
  choose,
  expect,
  mock,
  postToWfe,
  signIn,
  signInToNewWorkspace,
  test,
} from "./support/mock";

// Settings › Security's audit log (src/web/areas/workspace/audit.tsx) against the
// mock's log (mock/routes/audit.ts): Acme, on Pro, starts with 95 events
// over 60 days (hosted, projects and databases are Helix's, not Foundry's;
// the WFE records members, invitations and agent keys). An owner pages, filters, searches (a narrow search stops at
// its scan window and keeps searching), opens an event, sees a change she
// makes, and exports CSV; a Free workspace sees 30 days and no Export; a
// member sees neither the tab nor the log until made an admin.

const SEEDED = 95;
const W = "/v1/workspaces/ws_acme/foundry";

const grid = (page: Page) => page.getByRole("grid", { name: "Audit log" });
/** The rows the grid has drawn (it draws those in view), header aside. */
const rows = (page: Page) =>
  grid(page).locator('[role=row][aria-rowindex]:not([aria-rowindex="1"])');
/** A drawn row's cell texts, in column order: time, actor, action, resource, area. */
const cells = (row: Locator) =>
  row
    .getByRole("gridcell")
    .evaluateAll((els) =>
      els.map((e) => (e as HTMLElement).innerText.replace(/\s+/g, " ").trim()),
    );
/** Every drawn row's cell at `column`. */
const column = async (page: Page, column: number) =>
  Promise.all(
    (await rows(page).all()).map(async (r) => (await cells(r))[column]),
  );
/** The events the grid holds: its row count less the header. */
const loaded = async (page: Page) =>
  Number(await grid(page).getAttribute("aria-rowcount")) - 1;
/** A day `days` ago in this zone, as a date field takes it. */
const day = (days: number) => {
  const d = new Date(Date.now() - days * 86_400_000);
  return [
    d.getFullYear(),
    String(d.getMonth() + 1).padStart(2, "0"),
    String(d.getDate()).padStart(2, "0"),
  ].join("-");
};

const settingsPages = (page: Page) =>
  page.getByRole("navigation", { name: "Settings pages" });

async function openLog(page: Page) {
  await page.goto("/settings/security");
  await expect(grid(page)).not.toHaveAttribute("aria-busy", "true");
}

test("an owner pages, filters and searches the log", async ({ page }) => {
  await signIn(page);
  await page.goto("/settings");
  await settingsPages(page).getByRole("link", { name: "Security" }).click();
  await expect(page).toHaveURL(/\/settings\/security$/);
  await expect(grid(page)).not.toHaveAttribute("aria-busy", "true");
  // Pro: the whole history, no 30-day note, and Export.
  await expect(page.getByText("Free shows the last 30 days")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Export" })).toBeVisible();

  // Newest first: the graph worker's end of Ada's load, for her.
  const first = await cells(rows(page).first());
  expect(first.slice(1, 5)).toEqual([
    "System · Graph For Ada Lovelace",
    "A load ended",
    "load_acm… Load",
    "Ontologies",
  ]);
  // A page of 50, then the rest.
  expect(await loaded(page)).toBe(50);
  await page.getByRole("button", { name: "Load more" }).click();
  await expect.poll(() => loaded(page)).toBe(SEEDED);
  await expect(page.getByRole("button", { name: "Load more" })).toHaveCount(0);

  // Area: every row is the area's, and the URL keeps it.
  await choose(
    page.getByRole("combobox", { name: "Area", exact: true }),
    "Access",
  );
  await expect(page).toHaveURL(/[?&]area=access(&|$)/);
  await expect.poll(() => column(page, 4)).not.toContain("Ontologies");
  expect(new Set(await column(page, 4))).toEqual(new Set(["Access"]));

  // Action, within the area: Ada's Finance team, the one such event.
  await choose(
    page.getByRole("combobox", { name: "Action", exact: true }),
    "Created a team",
  );
  await expect(page).toHaveURL(/[?&]action=team_created(&|$)/);
  await expect.poll(() => loaded(page)).toBe(1);
  expect((await cells(rows(page).first())).slice(1, 4)).toEqual([
    "Ada Lovelace",
    "Created a team",
    expect.stringMatching(/^Finance/),
  ]);
  await page.getByRole("button", { name: "Clear", exact: true }).click();
  await expect(page).toHaveURL(/\/settings\/security$/);
  // The unfiltered log again, as it was read: both pages.
  await expect.poll(() => loaded(page)).toBe(SEEDED);

  // Actor: the scheduler: its coalesced syncs, one every fourth day, and an
  // ontology refresh it queued.
  await choose(
    page.getByRole("combobox", { name: "Actor", exact: true }),
    /^System · Scheduler/,
  );
  await expect(page).toHaveURL(/[?&]actor=system%3Ascheduler(&|$)/);
  await expect.poll(() => loaded(page)).toBe(16);
  expect(new Set(await column(page, 1))).toEqual(
    new Set(["System · Scheduler"]),
  );
  // Source, beside it: the scheduler is a worker, never through MCP.
  await choose(
    page.getByRole("combobox", { name: "Source", exact: true }),
    "MCP",
  );
  await expect(grid(page)).toContainText("No changes match these filters.");
  await page.getByRole("button", { name: "Clear", exact: true }).click();
  await expect(page).toHaveURL(/\/settings\/security$/);

  // Dates: the days around eight days ago hold Founder's runtime change,
  // not the export (5 days) or the first connection (59.5 days).
  // The Date pill opens its presets and fields.
  await page.getByRole("button", { name: "Date: Any time" }).click();
  const dates = page.getByRole("dialog", { name: "Date" });
  await expect(
    dates.getByRole("button", { name: "Any time", pressed: true }),
  ).toBeVisible();
  await dates.getByLabel("From", { exact: true }).fill(day(9.5));
  await dates.getByLabel("To", { exact: true }).fill(day(6.5));
  await expect(page).toHaveURL(new RegExp(`from=${day(9.5)}&to=${day(6.5)}`));
  // It says how many days, in whose time.
  await expect(dates).toContainText(/· \d+ days · your time, GMT/);
  await page.keyboard.press("Escape");
  await expect(dates).toHaveCount(0);
  await expect(grid(page)).toContainText("Changed where Founder runs");
  const actions = await column(page, 2);
  expect(actions).not.toContain("Exported the audit log");
  expect(actions).not.toContain("Created a connection");
  expect(await loaded(page)).toBeLessThan(10);
  await page.getByRole("button", { name: "Clear", exact: true }).click();
  await expect(page).toHaveURL(/\/settings\/security$/);

  // Search: a resource's name.
  await page
    .getByRole("searchbox", { name: "Search the audit log" })
    .fill("legacy crm");
  await expect(page).toHaveURL(/[?&]q=legacy\+crm(&|$)/);
  await expect.poll(() => loaded(page)).toBe(1);
  // And a person's name, which the site turns into her id.
  await page
    .getByRole("searchbox", { name: "Search the audit log" })
    .fill("Alan Turing");
  await expect.poll(() => column(page, 1)).toContain("Alan Turing via Slack");
  expect(await column(page, 1)).not.toContain("Ada Lovelace");

  // The event's dialog: every field, and Only this resource.
  await page
    .getByRole("searchbox", { name: "Search the audit log" })
    .fill("legacy crm");
  await expect.poll(() => loaded(page)).toBe(1);
  await rows(page).first().click();
  const dialog = page.getByRole("dialog", { name: "Deleted a connection" });
  await expect(dialog).toContainText("Ada Lovelace");
  await expect(dialog).toContainText("conn_acme_legacy_crm");
  await expect(dialog).toContainText("Connectors");
  // Each copy button says which id it copies.
  await expect(
    dialog.getByRole("button", { name: "Copy event ID" }),
  ).toBeVisible();
  await expect(
    dialog.getByRole("button", { name: "Copy resource ID" }),
  ).toBeVisible();
  await dialog.getByRole("button", { name: "Only this resource" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page).toHaveURL(
    /[?&]resource=connector%3Aconn_acme_legacy_crm(&|$)/,
  );
  await expect(
    page.getByRole("button", {
      name: "Remove filter: only connection Legacy CRM",
    }),
  ).toBeVisible();
});

test("a narrow search keeps searching window by window", async ({ page }) => {
  await signIn(page);
  // 20 index entries a window: the ontology is the 91st newest of 95.
  await mock.configure({ auditScanWindow: 20 });
  await page.goto("/settings/security?q=Customer+contracts");
  await expect(grid(page)).toContainText(/Nothing found back to /);
  const more = page.getByRole("button", { name: "Keep searching" }),
    searched = page.getByText(/^Searched back to /);
  // Three more windows reach back 80 events; the last 15 hold it.
  for (let i = 0; i < 3; i++) {
    const before = await searched.innerText();
    await more.click();
    await expect(searched).not.toHaveText(before);
    expect(await loaded(page)).toBe(0);
  }
  await more.click();
  await expect.poll(() => loaded(page)).toBe(1);
  expect((await cells(rows(page).first())).slice(2, 4)).toEqual([
    "Created an ontology",
    expect.stringMatching(/^Customer contracts/),
  ]);
  // The log's end: nothing more to search.
  await expect(more).toHaveCount(0);
});

test("an invitation and an agent key made here show in the log", async ({
  page,
}) => {
  await signIn(page);
  await postToWfe(page, "/v1/workspaces/ws_acme/members:invite", {
    email: "lin@example.com",
    role: "WORKSPACE_ROLE_MEMBER",
  });
  await postToWfe(page, "/v1/workspaces/ws_acme/service-credentials", {
    name: "Importer",
    grants: [],
  });
  await openLog(page);
  const [key, invite] = await rows(page).all();
  expect((await cells(key!)).slice(1, 5)).toEqual([
    "Ada Lovelace",
    "Created an agent key",
    expect.stringMatching(/^Importer/),
    "Access",
  ]);
  expect((await cells(invite!)).slice(1, 5)).toEqual([
    "Ada Lovelace",
    "Invited a member",
    expect.stringMatching(/^lin@example\.com/),
    "Access",
  ]);
  // The seed's key update, which only the WFE records, reads in words.
  await page.goto("/settings/security?action=agent_key_updated");
  await expect.poll(() => loaded(page)).toBe(1);
  expect((await cells(rows(page).first())).slice(1, 4)).toEqual([
    "Ada Lovelace",
    "Updated an agent key",
    expect.stringMatching(/^Support agent/),
  ]);
});

test("a change shows first, and Export downloads the log as CSV", async ({
  page,
}) => {
  await signIn(page);
  await postToWfe(page, `${W}/access/teams`, {
    name: "Auditors",
    memberUserIds: ["usr_alan"],
  });
  await openLog(page);
  expect((await cells(rows(page).first())).slice(1, 3)).toEqual([
    "Ada Lovelace",
    "Created a team",
  ]);
  expect((await cells(rows(page).first()))[3]).toMatch(/^Auditors/);

  await page.getByRole("button", { name: "Export" }).click();
  const download = page.waitForEvent("download");
  await page.getByRole("menuitem", { name: "CSV" }).click();
  const file = await download;
  expect(file.suggestedFilename()).toMatch(
    /^audit-acme-start-\d{4}-\d{2}-\d{2}\.csv$/,
  );
  const csv = readFileSync((await file.path())!, "utf8");
  const lines = csv.split("\r\n").filter(Boolean);
  expect(lines[0]).toBe(
    "time,id,action,action_label,area,actor_kind,actor_id,actor_name,source,on_behalf_of_user_id,automation_run_id,resource_type,resource_id,resource_name,ontology_id,fields,changed,count,ids",
  );
  // Export ends a minute ago: the seed, not the team made just now.
  expect(lines).toHaveLength(SEEDED + 1);
  expect(csv).toContain(
    ",connector_deleted,Deleted a connection,connectors,user,usr_ada,Ada Lovelace,app,,,connector,conn_acme_legacy_crm,Legacy CRM,",
  );
  expect(csv).not.toContain("Auditors");
  await expect(page.getByText(`Exported ${SEEDED} events`)).toBeVisible();

  // The export is itself recorded.
  await openLog(page);
  expect((await cells(rows(page).first())).slice(1, 3)).toEqual([
    "Ada Lovelace",
    "Exported the audit log",
  ]);
});

test("Free shows 30 days and no Export", async ({ page }) => {
  await signInToNewWorkspace(page);
  const list = page.waitForResponse((r) =>
    r.url().includes("/foundry/audit-events?"),
  );
  await openLog(page);
  const listed = (await list).url();
  const gate = page.getByRole("note").filter({
    hasText: "Free shows the last 30 days of the audit log",
  });
  await expect(gate).toBeVisible();
  await expect(
    gate.getByRole("link", { name: "Upgrade to Pro" }),
  ).toHaveAttribute("href", "/settings/billing");
  await expect(page.getByRole("button", { name: "Export" })).toHaveCount(0);
  await expect(grid(page)).toContainText("No changes recorded yet.");
  // The WFE refuses the export itself.
  const ws = /\/v1\/workspaces\/([^/]+)\//.exec(listed)![1];
  const refused = await page.request.get(
    `/papi/v1/workspaces/${ws}/foundry/audit-events:export`,
  );
  expect(refused.status()).toBe(400);
  expect(await refused.text()).toContain("FOUNDRY_PRO_REQUIRED");
});

test("a member sees no log until made an admin", async ({ page }) => {
  await signIn(page, "alan@example.com");
  await page.goto("/settings");
  // Security, the audit log, isn't in his Settings; a link to it says why.
  await expect(
    settingsPages(page).getByRole("link", { name: "Security" }),
  ).toHaveCount(0);
  await page.goto("/settings/security");
  await expect(
    page.getByText("Only owners and admins can see the audit log."),
  ).toBeVisible();
  await expect(grid(page)).toHaveCount(0);

  await mock.configure({ alanRole: "WORKSPACE_ROLE_ADMIN" });
  await page.reload();
  await expect(grid(page)).not.toHaveAttribute("aria-busy", "true");
  expect(await loaded(page)).toBe(50);
});
