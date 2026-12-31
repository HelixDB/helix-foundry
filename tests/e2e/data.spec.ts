import type { Page } from "@playwright/test";
import {
  addBillingReplica,
  createFirstOntology,
  createWorkspace,
  csrfToken,
  addData,
  explorer,
  pickKind,
  expect,
  mock,
  postToWfe,
  signIn,
  signInToNewWorkspace,
  startFirstOntology,
  test,
  chooseKeyForm,
  choose,
} from "./support/mock";

// The Data area: connecting each kind of source with its credential form,
// syncs and their status, synced tables with their keys, and the WFE's
// refusals (bad credentials, Foundry Pro, a sync already running). A
// credential typed into a form never comes back from the BFF.

// A sync runs about 2.5 s in the mock, and the page polls every 1.5 s.
const SYNCED = { timeout: 15_000 };

const header = (page: Page) => page.locator(".hf-page-header");
// The Connectors pages' grid of connections, and a connection's row in it.
const connections = (page: Page) =>
  page.getByRole("grid", { name: "Connections" });
const row = (page: Page, name: string) =>
  connections(page).getByRole("row").filter({ hasText: name });

// Every /papi response body the page received, to search for credentials.
function recordResponses(page: Page) {
  const bodies: string[] = [];
  page.on("response", async (r) => {
    if (new URL(r.url()).pathname.startsWith("/papi/"))
      bodies.push(await r.text().catch(() => ""));
  });
  return bodies;
}

async function openPicker(page: Page) {
  await page.goto("/data");
  await page.getByRole("link", { name: "New connector" }).click();
  await expect(page).toHaveURL(/\/data\/new$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "New connector" }),
  ).toBeVisible();
}

/**
 * A new workspace's picker. With no ontology it has no Data pages: it
 * connects from its first ontology's sources step, which `?step=sources`
 * opens past Get started.
 */
async function openOnboardingPicker(page: Page) {
  await page.goto("/ontology/new?step=sources");
  await page.getByRole("button", { name: "Add data" }).first().click();
  await expect(addData(page)).toHaveAttribute("aria-label", "Add data");
}

test("connects Stripe, syncs it and opens its tables and keys", async ({
  page,
}) => {
  const key = "rk_test_51E2eRestrictedKeyZq8w";
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  // A kind already connected says so as a status, never a mark that reads
  // as chosen; one not connected says nothing.
  const stripeTile = addData(page).getByRole("link", {
    name: "Stripe",
    exact: true,
  });
  await expect(stripeTile.locator(".hf-status")).toHaveText("Connected");
  await expect(stripeTile).toHaveAccessibleDescription(/Connected$/);
  await expect(
    addData(page)
      .getByRole("link", { name: "MySQL", exact: true })
      .locator(".hf-status"),
  ).toHaveCount(0);
  await pickKind(page, "Stripe");
  await chooseKeyForm(addData(page));
  // The numbered steps end "paste it below": they sit above the key field.
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("paste it below");
  const keyField = addData(page).getByLabel("Restricted API key");
  expect((await guide.boundingBox())!.y).toBeLessThan(
    (await keyField.boundingBox())!.y,
  );
  expect(
    await guide
      .locator("ol")
      .evaluate((el) => getComputedStyle(el).listStyleType),
  ).toBe("decimal");
  await addData(page).getByLabel("Restricted API key").fill(key);
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(addData(page).getByText("Stripe tables to sync")).toBeVisible();
  await expect(addData(page)).toContainText(
    "This key cannot read: disputes, payouts, balance_transactions.",
  );
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(page).toHaveURL(/\/data\/connections\/conn_/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Stripe (test)" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("rk_test…Zq8w");
  // Queued, then syncing, then synced: the page follows it by polling.
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const tables = page.getByRole("list", { name: "Synced tables" });
  await expect(tables.getByRole("listitem")).toHaveCount(12);
  await expect(
    page.getByRole("grid", { name: "Recent syncs" }).getByRole("row"),
  ).toHaveCount(2);

  await tables
    .getByRole("link", { name: /invoices/ })
    .first()
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "invoices" }),
  ).toBeVisible();
  const columns = page.getByRole("grid", { name: "Columns" });
  await expect(
    columns.getByRole("row", { name: /invoice_id/ }).first(),
  ).toContainText("Primary");
  await expect(
    page.getByText("is an API source: its columns are the fields found"),
  ).toBeVisible();
  // The snapshot says when, not which internal sync.
  await expect(page.getByText(/rows, synced /)).toBeVisible();
  await expect(page.getByText(/sync_\w+/)).toHaveCount(0);
  await page
    .getByRole("list", { name: "Foreign keys" })
    .getByRole("link", { name: "customers.customer_id" })
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "customers" }),
  ).toBeVisible();
  await expect(page.getByRole("list", { name: "Referenced by" })).toContainText(
    "invoices.customer_id",
  );

  const calls = (await mock.stats()).requests.join("\n");
  expect(calls).toMatch(
    /POST \/v1\/workspaces\/ws_acme\/foundry\/connectors:test 200/,
  );
  expect(calls).toMatch(
    /POST \/v1\/workspaces\/ws_acme\/foundry\/connectors 200/,
  );
  expect(calls).toMatch(
    /POST \/v1\/workspaces\/ws_acme\/foundry\/connectors\/conn_\w+:sync 200/,
  );
  expect(calls).toMatch(
    /GET \/v1\/workspaces\/ws_acme\/foundry\/connector-syncs\/sync_\w+ 200/,
  );
  // The key went out in two requests and never came back.
  expect(bodies.length).toBeGreaterThan(5);
  for (const body of bodies) expect(body).not.toContain(key);
  expect(await page.content()).not.toContain(key);
});

test("connects Stripe manual only when asked, starting no sync", async ({
  page,
}) => {
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Stripe");
  await chooseKeyForm(addData(page));
  await addData(page)
    .getByLabel("Restricted API key")
    .fill("rk_test_51E2eManualOnlyKeyQ4p");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  // Automatic is the default; manual only is the person's to pick.
  const syncs = addData(page).getByRole("radiogroup", { name: "How it syncs" });
  await expect(
    syncs.getByRole("radio", { name: "Sync automatically" }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(
    addData(page).getByRole("button", { name: "Connect and sync" }),
  ).toBeVisible();
  await syncs
    .getByRole("radio", { name: "Only when I press Sync now" })
    .click();
  await expect(addData(page)).toContainText(
    "Nothing syncs until you press Sync now on the connection’s page.",
  );
  await addData(page)
    .getByRole("button", { name: "Connect", exact: true })
    .click();

  await expect(page).toHaveURL(/\/data\/connections\/conn_/);
  await expect(
    page.getByText("Connected. Nothing syncs until you press Sync now"),
  ).toBeVisible();
  await expect(page.locator(".hf-kv")).toContainText(
    "Only when you press Sync now",
  );
  const id = new URL(page.url()).pathname.split("/").pop()!;
  const calls = (await mock.stats()).requests;
  expect(
    calls.filter((r) => /POST \S+\/foundry\/connectors 200/.test(r)),
  ).toHaveLength(1);
  expect(calls.filter((r) => r.includes(`${id}:sync`))).toHaveLength(0);
  const { connector } = await (
    await page.request.get(
      `/papi/v1/workspaces/ws_acme/foundry/connectors/${id}`,
    )
  ).json();
  expect(connector.lastSync).toBeFalsy();
  expect(connector.schedule.everySeconds).toBe("-1");
});

// A publisher's last step (issue #518), through the BFF: a follow-up request
// is never refused while a sync runs; it is answered with the one sync that
// reads the source after it, which waits for the live sync to end.
test("answers a follow-up sync request with the sync that reads after it", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data/connections/conn_acme_shop");
  const path = "/v1/workspaces/ws_acme/foundry/connectors/conn_acme_shop:sync",
    followUp = async () =>
      (await postToWfe(page, path, { full: true, followUp: true })).sync as {
        id: string;
        status: string;
      },
    status = async (id: string) =>
      (
        await (
          await page.request.get(
            `/papi/v1/workspaces/ws_acme/foundry/connector-syncs/${id}`,
          )
        ).json()
      ).sync.status;
  const live = await followUp();
  expect(live.status).toBe("CONNECTOR_SYNC_STATUS_QUEUED");
  await expect
    .poll(() => status(live.id))
    .toBe("CONNECTOR_SYNC_STATUS_RUNNING");
  const next = await followUp();
  expect(next.id).not.toBe(live.id);
  expect((await followUp()).id).toBe(next.id);
  await expect
    .poll(() => status(live.id), SYNCED)
    .toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
  await expect
    .poll(() => status(next.id), SYNCED)
    .toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
});

test("connects Cal.com, syncs it and edits it keeping the stored key", async ({
  page,
}) => {
  const key = "cal_live_e2eCalcomKey0123456789abcd4f2a";
  const bodies = recordResponses(page),
    patches: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "PATCH" && /\/connectors\/conn_\w+$/.test(r.url()))
      patches.push(r.postData() || "");
  });
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Cal.com");
  await expect(
    page.getByRole("heading", { level: 1, name: "Cal.com" }),
  ).toBeVisible();
  await chooseKeyForm(addData(page));
  const guide = addData(page).locator(".connection-guide");
  await expect(
    guide.getByRole("link", { name: "Settings → Developer → API keys" }),
  ).toHaveAttribute("href", "https://app.cal.com/settings/developer/api-keys");
  await expect(guide).toContainText("Never expires");
  const keyField = addData(page).getByLabel("API key");
  await expect(keyField).toHaveAttribute("placeholder", "cal_live_…");
  expect((await guide.boundingBox())!.y).toBeLessThan(
    (await keyField.boundingBox())!.y,
  );
  // Another app's key is refused as the WFE refuses it.
  await keyField.fill("lin_api_notcalcom");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Enter a Cal.com API key (cal_live_… or cal_…).",
  );
  // A key whose user administers none of its teams connects, with a warning.
  await keyField.fill("cal_live_member0123456789");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(
    addData(page).getByRole("list", { name: "Warnings" }),
  ).toContainText(
    "This key's user is not an admin of its Cal.com teams, so team_memberships and users leave out the other members; use a team admin's key to read them.",
  );
  await keyField.fill(key);
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  const objects = addData(page).getByRole("group", {
    name: "Cal.com tables to sync",
  });
  await expect(
    objects.locator(".table-selection > .selection-row"),
  ).toHaveCount(8);
  await expect(objects).toContainText("Untick a table to leave it out");
  await expect(objects).not.toContainText("cannot read");
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(page).toHaveURL(/\/data\/connections\/conn_/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Cal.com" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("cal_live…4f2a");
  await expect(page.locator(".hf-kv")).toContainText("ConnectorCal.com");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(8);

  // An edit starts with the key blank; a key typed and cleared again is
  // sent blank, and the WFE keeps the stored one.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Cal.com" });
  await expect(edit.getByLabel("API key")).toHaveValue("");
  await expect(edit.getByLabel("API key")).toHaveAttribute(
    "placeholder",
    "Leave blank to keep cal_live…4f2a",
  );
  await expect(
    edit.getByRole("button", { name: "Test connection" }),
  ).toHaveCount(0);
  await edit.getByLabel("Connection name").fill("Cal.com bookings");
  await edit.getByLabel("API key").fill("cal_live_typo");
  await edit.getByLabel("API key").fill("");
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Cal.com bookings" }),
  ).toBeVisible();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("cal_live…4f2a");
  expect(patches.map((p) => JSON.parse(p))).toEqual([
    {
      name: "Cal.com bookings",
      config: { calcom: { apiKey: "" }, excludedTables: { tables: [] } },
    },
  ]);
  // The settings didn't move, so no sync was queued.
  await expect(
    page.getByRole("grid", { name: "Recent syncs" }).getByRole("row"),
  ).toHaveCount(2);
  for (const body of bodies) expect(body).not.toContain(key);
  expect(await page.content()).not.toContain(key);
});

test("connects Granola and says what its key can't read", async ({ page }) => {
  await signIn(page);
  // The Helix MCP's connector link opens Granola's form.
  await page.goto("/data?add=granola");
  await expect(
    page.getByRole("heading", { level: 1, name: "Granola" }),
  ).toBeVisible();
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("Settings → Connectors → API keys");
  await expect(guide).toContainText(
    "Transcripts are kept only when you turn them on below.",
  );
  await expect(
    guide.getByRole("link", { name: "Granola Business and Enterprise" }),
  ).toBeVisible();
  const keyField = addData(page).getByLabel("API key");
  await expect(keyField).toHaveAttribute("placeholder", "grn_…");
  await keyField.fill("grn_badE2eGranolaKey");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Granola rejected this key; check it and enter it again.",
  );
  await expect(
    addData(page).getByRole("button", { name: "Connect and sync" }),
  ).toHaveCount(0);
  // A personal key can't read spaces: the rest is listed and synced. Enter
  // tests it, as Test connection does.
  await keyField.fill("grn_personalE2eGranolaKeyQRST");
  await keyField.press("Enter");
  const objects = addData(page).getByRole("group", {
    name: "Granola tables to sync",
  });
  await expect(
    objects.locator(".table-selection > .selection-row"),
  ).toHaveCount(4);
  await expect(objects).toContainText("This key cannot read: spaces.");
  // A change to the key after the test hides Connect and says to test again.
  await keyField.fill("grn_personalE2eGranolaKeyQRSU");
  await keyField.fill("grn_personalE2eGranolaKeyQRST");
  await expect(
    addData(page).getByRole("button", { name: "Connect and sync" }),
  ).toHaveCount(0);
  await expect(addData(page)).toContainText(
    "The settings changed since the last test.",
  );
  await keyField.press("Enter");
  await expect(
    objects.locator(".table-selection > .selection-row"),
  ).toHaveCount(4);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Granola" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("grn…QRST");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const tables = page.getByRole("list", { name: "Synced tables" });
  await expect(tables.getByRole("listitem")).toHaveCount(4);
  await expect(tables.getByRole("link", { name: /spaces/ })).toHaveCount(0);
  // Folders keep their parent folder but lose the link to spaces.
  await tables.getByRole("link", { name: /^folders/ }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "folders" }),
  ).toBeVisible();
  await expect(
    page.getByRole("list", { name: "Foreign keys" }).getByRole("listitem"),
  ).toHaveText(["parent_folder_idfolders.folder_id"]);
});

test("connects Databuddy with the websites chosen and its days of history", async ({
  page,
}) => {
  const key = "dbdy_e2eDatabuddyKey0123456789abcdWXYZ";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=databuddy");
  await expect(
    page.getByRole("heading", { level: 1, name: "Databuddy" }),
  ).toBeVisible();
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("Organization settings → API keys");
  await expect(guide).toContainText("read:data");
  await expect(
    guide.getByRole("link", {
      name: "Organization settings → API keys in Databuddy",
    }),
  ).toHaveAttribute(
    "href",
    "https://app.databuddy.cc/organizations/settings#api-keys",
  );
  const keyField = addData(page).getByLabel("API key");
  await expect(keyField).toHaveAttribute("placeholder", "dbdy_…");
  await expect(addData(page).getByLabel("Days of history")).toHaveValue("90");
  await keyField.fill("dbdy_badE2eKey");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Databuddy rejected this key; check it and enter it again.",
  );
  // A key without website permission can't read custom events or profiles.
  await keyField.fill("dbdy_nocustomE2eKey");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  const objects = addData(page).getByRole("group", {
    name: "Databuddy tables to sync",
  });
  await expect(objects).toContainText("Website permission required");
  // A website the key doesn't read fails the test.
  await keyField.fill(key);
  const websites = addData(page).getByLabel("Websites (optional)");
  await websites.fill("web_acme\nweb_gone");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(addData(page).getByRole("alert")).toContainText(
    "cannot read the website web_gone",
  );
  await websites.fill("web_acme");
  await addData(page).getByLabel("Days of history").fill("30");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(
    objects.locator(".table-selection > .selection-row"),
  ).toHaveCount(9);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Databuddy" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("Databuddy · web_acme");
  await expect(page.locator(".hf-kv")).toContainText("Websitesweb_acme");
  await expect(page.locator(".hf-kv")).toContainText("History30 days");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(9);
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Attio with an access token and says which scopes a token lacks", async ({
  page,
}) => {
  // Attio's tokens are 64 characters.
  const token = (word: string) => word + "x".repeat(60 - word.length) + "WXYZ";
  const key = token("e2eAttioToken");
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=attio");
  await expect(
    page.getByRole("heading", { level: 1, name: "Attio" }),
  ).toBeVisible();
  // Attio signs in where the stamp offers it; its token is the way back.
  await expect(
    addData(page).getByRole("button", { name: "Connect with Attio" }),
  ).toBeVisible();
  await expect(addData(page).locator(".connection-guide")).toContainText(
    "Only an admin of the Attio workspace can authorize it.",
  );
  await chooseKeyForm(addData(page));
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("Workspace settings → Developers");
  await expect(guide).toContainText("User management");
  await expect(
    guide.getByRole("link", { name: "Attio’s guide" }),
  ).toHaveAttribute(
    "href",
    "https://attio.com/help/apps/other-apps/generating-an-api-key",
  );
  const keyField = addData(page).getByLabel("Access token");
  await expect(keyField).toHaveAttribute("placeholder", "64 characters");
  const test = () =>
    addData(page).getByRole("button", { name: "Test connection" }).click();
  await keyField.fill("too-short");
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Enter an Attio access token (64 characters).",
  );
  await keyField.fill(token("bad"));
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Attio rejected this token; check it and enter it again.",
  );
  // A token without the notes and tasks scopes reads the rest, and says
  // which scope each table it can't read needs.
  await keyField.fill(token("noscope"));
  await test();
  const objects = addData(page).getByRole("group", {
    name: "Attio tables to sync",
  });
  const listed = objects.locator(".table-selection > .selection-row");
  await expect(listed).toHaveCount(7);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveText([
    "notes: the token lacks the note:read scope",
    "tasks: the token lacks the task:read scope",
    "task_assignees: the token lacks the task:read scope",
    "task_records: the token lacks the task:read scope",
  ]);
  await keyField.fill(key);
  await test();
  await expect(listed).toHaveCount(11);
  for (const name of ["people", "companies", "deals", "list_sales_pipeline"])
    await expect(objects).toContainText(name);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveCount(0);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Attio" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("…WXYZ");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(11);
  // Each note with a body is a document in the connection's Notes.
  await expect(
    page
      .getByRole("region", { name: "Documents" })
      .getByRole("listitem", { name: "Notes" }),
  ).toContainText("23 documents", SYNCED);
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects HubSpot with a service key and says which scopes a token lacks", async ({
  page,
}) => {
  // pat-, a region, then 36 characters (built here, never written whole).
  const token = (word: string) =>
    ["pat", "na1", word + "x".repeat(32 - word.length) + "WXYZ"].join("-");
  const key = token("e2eHubSpot");
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=hubspot");
  await expect(
    page.getByRole("heading", { level: 1, name: "HubSpot" }),
  ).toBeVisible();
  // HubSpot signs in where the stamp offers it; its key is the way back.
  await expect(
    addData(page).getByRole("button", { name: "Connect with HubSpot" }),
  ).toBeVisible();
  await chooseKeyForm(addData(page));
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("crm.objects.contacts.read");
  await expect(guide).toContainText("sales-email-read");
  const keyField = addData(page).getByLabel("Service key or access token");
  await expect(keyField).toHaveAttribute("placeholder", "pat-na1-…");
  const test = () =>
    addData(page).getByRole("button", { name: "Test connection" }).click();
  await keyField.fill("too-short");
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Enter a HubSpot service key or private app access token (pat-…).",
  );
  await keyField.fill(token("bad"));
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "HubSpot rejected this token; check it and enter it again.",
  );
  // A token without the tickets, emails and custom schemas scopes reads the
  // rest, and says which scope each table it can't read needs.
  await keyField.fill(token("noscope"));
  await test();
  const objects = addData(page).getByRole("group", {
    name: "HubSpot tables to sync",
  });
  const listed = objects.locator(".table-selection > .selection-row");
  await expect(listed).toHaveCount(34);
  const unavailable = addData(page).locator(".dc-unavailable li");
  await expect(unavailable).toHaveCount(14);
  await expect(unavailable.first()).toHaveText(
    "tickets: the token lacks the crm.objects.tickets.read scope",
  );
  await keyField.fill(key);
  await test();
  await expect(listed).toHaveCount(49);
  await expect(unavailable).toHaveCount(0);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "HubSpot" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("…WXYZ");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  // Each activity with a body is a document in its stream's set.
  const documents = page.getByRole("region", { name: "Documents" });
  await expect(
    documents.getByRole("listitem", { name: "Notes" }),
  ).toContainText("2 documents", SYNCED);
  await expect(
    documents.getByRole("listitem", { name: "Meetings" }),
  ).toContainText("1 document");
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Triple Whale with a key and a shop, and says why a key or a shop is refused", async ({
  page,
}) => {
  const key = "test-key-not-a-vendor-credential";
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Triple Whale");
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("Data → APIs");
  await expect(guide).toContainText("expires after 90 days");
  await expect(guide).toContainText("never add them together");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await form.getByLabel("API key").fill("a-bad-key");
  await form.getByLabel("Shop ID").fill("missing.myshopify.com");
  await form.getByLabel("Reporting currency").fill("usd");
  await form.getByLabel("Shop time zone").fill("America/New_York");
  await form.getByLabel(/^History start/).fill("2025-01-01");
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Triple Whale rejected the API key; check that it hasn't expired (keys last 90 days unless made otherwise) or been revoked under Data › APIs, and enter a current one.",
  );
  await form.getByLabel("API key").fill(key);
  await test();
  await expect(form.getByRole("alert")).toContainText(
    'check that the shop ID "missing.myshopify.com" is a store this API key\'s account has connected',
  );
  await form.getByLabel("Shop ID").fill("example.myshopify.com");
  await test();
  // Each table's rows, against the most one may hold.
  await expect(form).toContainText("about 9,840 rows");
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "example.myshopify.com (Triple Whale)",
    }),
  ).toBeVisible();
  await expect(page.locator(".hf-kv")).toContainText("History from2025-01-01");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("daily_spend", { exact: true })).toBeVisible();
  await expect(
    page.getByText("order_attribution", { exact: true }),
  ).toBeVisible();

  // An edit starts with the key blank and the settings as stored.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", {
    name: "Edit example.myshopify.com (Triple Whale)",
  });
  await expect(edit.getByLabel("API key")).toHaveValue("");
  await expect(edit.getByLabel("Shop ID")).toHaveValue("example.myshopify.com");
  await expect(edit.getByLabel("Reporting currency")).toHaveValue("USD");
  expect(bodies.length).toBeGreaterThan(0);
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Klaviyo with a private key, a history start and segments, and says which tables wait for what", async ({
  page,
}) => {
  // pk_ and 24 letters or digits (built here, never written whole).
  const token = (word: string) =>
    "pk_" + word + "x".repeat(20 - word.length) + "WXYZ";
  const key = token("e2eKlaviyo");
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Klaviyo");
  await expect(
    page.getByRole("heading", { level: 1, name: "Klaviyo" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("Read-Only Key");
  await expect(guide).toContainText("2023-06-01");
  const keyField = form.getByLabel("Private API key");
  await expect(keyField).toHaveAttribute("placeholder", "pk_…");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await keyField.fill("pk_short");
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Enter a Klaviyo private API key (pk_…).",
  );
  await keyField.fill(token("bad"));
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Klaviyo rejected this private API key; check it and enter it again.",
  );
  // An account without Placed Order: events, the channel statistics and the
  // campaign and flow statistics wait for metrics chosen in the settings.
  await keyField.fill(token("noorders"));
  await test();
  const unavailable = form.locator(".dc-unavailable li");
  await expect(unavailable).toHaveText([
    "segment_members: choose the segments whose members to read in the connection's settings",
    "campaign_message_stats: this account has no Placed Order metric; choose a conversion metric in the connection's settings",
    "flow_message_daily: this account has no Placed Order metric; choose a conversion metric in the connection's settings",
    "flow_message_monthly: this account has no Placed Order metric; choose a conversion metric in the connection's settings",
    "events: this account has no Placed Order metric; choose the metrics whose events to read in the connection's settings",
    "metric_channel_daily: this account has no Placed Order metric; choose the metrics whose events to read in the connection's settings",
  ]);
  await keyField.fill(key);
  await form.getByLabel("History from (optional)").fill("2022-06-01");
  await form.getByLabel("Segments (optional)").fill("Xv7PqL");
  await test();
  await expect(unavailable).toHaveCount(0);
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Klaviyo" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("From 2022-06-01 · 1 segment");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  // The test filled Placed Order as the events' and the reports' metric.
  const details = page.locator(".hf-kv");
  await expect(details).toContainText("UZf8Rk");
  await expect(details).toContainText("Xv7PqL");
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Meta Ads with a system user token, its ad accounts and a history start", async ({
  page,
}) => {
  // Letters and digits, 32 or more (built here, never written whole).
  const token = (word: string) =>
    "meta" + word + "0".repeat(32 - word.length) + "WXYZ";
  const key = token("e2eMetaAds");
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=meta_ads");
  await expect(
    page.getByRole("heading", { level: 1, name: "Meta Ads" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("Users › System users");
  await expect(guide).toContainText("ads_read");
  await expect(form).toContainText("Meta serves only the last 37 months");
  const keyField = form.getByLabel("System user access token");
  await expect(keyField).toHaveAttribute("placeholder", "EAA…");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await keyField.fill("too-short");
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Enter a Meta system user access token.",
  );
  await keyField.fill(token("bad"));
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Meta rejected this access token (expired, revoked, or its system user was removed); generate a new one and enter it again.",
  );
  await keyField.fill(token("noaccount"));
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "The system user is assigned no ad account; assign one in Business settings › Accounts › Ad accounts.",
  );
  // Named accounts, and a start older than Meta serves, which warns.
  await keyField.fill(key);
  await form
    .getByRole("textbox", { name: /^Ad accounts/ })
    .fill("act_1234567890\n2345678901");
  await form.getByLabel(/^History start/).fill("2022-06-01");
  const invoices = form.getByRole("checkbox", { name: /^Monthly invoices/ });
  await expect(invoices).not.toBeChecked();
  await test();
  const tables = form.getByRole("group", { name: "Meta Ads tables to sync" });
  await expect(tables.locator(".table-selection > .selection-row")).toHaveCount(
    17,
  );
  const invoiceTable = tables.getByRole("checkbox", { name: /^ad_invoices\b/ });
  await expect(invoiceTable).toHaveCount(0);
  await invoices.check();
  await test();
  await expect(invoiceTable).toBeChecked();
  await expect(form.getByRole("list", { name: "Warnings" })).toContainText(
    "Meta serves insights only from",
  );
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Meta Ads" }),
  ).toBeVisible();
  // The accounts and start stand in the header where a key's hint would.
  await expect(header(page)).toContainText(
    "act_1234567890, act_2345678901 · from 2022-06-01",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const synced = page.getByRole("list", { name: "Synced tables" });
  await expect(synced.getByRole("listitem")).toHaveCount(18);
  await expect(synced.getByText("ad_invoices", { exact: true })).toBeVisible();
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Meta Ads with catalog product insights, and Meta's refusal of them says why", async ({
  page,
}) => {
  const token = (word: string) =>
    "meta" + word + "0".repeat(32 - word.length) + "WXYZ";
  const key = token("e2eProducts");
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=meta_ads");
  const form = addData(page);
  await expect(form.locator(".connection-guide")).toContainText(
    "Catalog product insights",
  );
  const products = form.getByRole("checkbox", {
    name: /^Catalog product insights/,
  });
  await expect(products).not.toBeChecked();
  await products.check();
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  const keyField = form.getByLabel("System user access token");
  await keyField.fill(token("noproducts"));
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Meta refused reading the catalog product insights of ad account act_1234567890: (#100) Param breakdowns[0] must be one of {age, gender, country, publisher_platform, platform_position}; turn off Catalog product insights to read the rest without them.",
  );
  await keyField.fill(key);
  await test();
  const tables = form
    .getByRole("group", { name: "Meta Ads tables to sync" })
    .locator(".table-selection > .selection-row");
  await expect(tables).toHaveCount(18);
  await expect(
    tables.filter({ hasText: "ad_insights_product_daily" }),
  ).toHaveCount(1);
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Meta Ads" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("Every ad account");
  await expect(header(page)).toContainText("by product");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const synced = page
    .getByRole("list", { name: "Synced tables" })
    .getByRole("listitem");
  await expect(synced).toHaveCount(18);
  await expect(
    synced.filter({ hasText: "ad_insights_product_daily" }),
  ).toHaveCount(1);
  await expect(page.locator(".hf-kv")).toContainText(
    "Read for this month and the one before; earlier months kept",
  );
  for (const body of bodies) expect(body).not.toContain(key);
});

test("tests a PayPal app and shows the merchant reporting tables", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data?add=paypal");
  const form = addData(page);
  await form
    .getByLabel("Client ID", { exact: true })
    .fill("synthetic-paypal-client");
  await form
    .getByLabel("Client secret", { exact: true })
    .fill("synthetic-paypal-secret");
  const start = new Date(Date.now() - 3 * 86400_000)
    .toISOString()
    .replace(/\.\d+Z$/, "Z");
  await form.getByLabel("History start", { exact: true }).fill(start);
  await form.getByRole("button", { name: "Test connection" }).click();
  const tables = form.getByRole("group", { name: "PayPal tables to sync" });
  await expect(
    tables.getByRole("checkbox", {
      name: /^transactions Key transaction_id, transaction_event_code$/,
    }),
  ).toBeChecked();
  await expect(
    tables.getByRole("checkbox", {
      name: /^balances Key as_of_time, currency_code$/,
    }),
  ).toBeChecked();
  await expect(
    tables.getByRole("checkbox", { name: /^disputes Key dispute_id$/ }),
  ).toBeChecked();
});

test("connects sevdesk with an API token and says what a token can't read", async ({
  page,
}) => {
  // 32 hexadecimal characters, a trigger word among them.
  const token = (word: string) => word + "0".repeat(28 - word.length) + "abcd";
  const key = token("e2e5ec");
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=sevdesk");
  await expect(
    page.getByRole("heading", { level: 1, name: "sevdesk" }),
  ).toBeVisible();
  // No sign-in: the token is the form.
  await expect(
    addData(page).getByRole("button", { name: "Connect with sevdesk" }),
  ).toHaveCount(0);
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("Erweiterungen → API");
  await expect(guide).toContainText("no BWA, SuSa or EÜR");
  const keyField = addData(page).getByLabel("API token");
  await expect(keyField).toHaveAttribute(
    "placeholder",
    "32 hexadecimal characters",
  );
  await expect(keyField).toHaveAttribute("type", "password");
  const test = () =>
    addData(page).getByRole("button", { name: "Test connection" }).click();
  await keyField.fill("too-short");
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "A sevdesk API token is 32 hexadecimal characters; copy it from Erweiterungen › API.",
  );
  await keyField.fill(token("bad"));
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Sevdesk rejected the API token; copy the current one from Erweiterungen › API.",
  );
  // sevdesk's tables are fixed: the form offers every one before a test.
  const objects = addData(page).getByRole("group", {
    name: "Choose tables to sync",
  });
  const listed = objects.getByRole("checkbox");
  await expect(listed).toHaveCount(30);
  // An account on bookkeeping system 1.0 reads the rest, warning why its
  // booking accounts are accounting types.
  await keyField.fill(token("decade"));
  await test();
  await expect(listed).toHaveCount(28);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveText([
    "accounts: sevdesk serves booking accounts this way only on bookkeeping system 2.0",
    "tax_rules: sevdesk has tax rules only on bookkeeping system 2.0; documents of 1.0 name a tax type instead",
  ]);
  await expect(
    addData(page).getByRole("list", { name: "Warnings" }).getByRole("listitem"),
  ).toHaveText([
    // The page says the backend's warning as a sentence.
    "This account still uses sevdesk's bookkeeping system 1.0; booking accounts come from accounting types.",
  ]);
  await keyField.fill(key);
  await test();
  await expect(listed).toHaveCount(30);
  for (const name of [
    "invoices",
    "voucher_positions",
    "transaction_bookings",
    "tax_rules",
    "check_account_balances",
    "datev_accounts",
    "tenant",
  ])
    await expect(objects).toContainText(name);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveCount(0);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "sevdesk" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("…abcd");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(30);
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Mollie with settlement-only read access", async ({ page }) => {
  const token = "synthetic-settlements-only";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=mollie");
  await addData(page).getByLabel("Advanced access token").fill(token);
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(
    addData(page).getByRole("checkbox", { name: /^current_settlements/ }),
  ).toBeChecked();
  await expect(addData(page).locator(".dc-unavailable")).toContainText(
    "payments.read",
  );
  await addData(page)
    .getByRole("checkbox", { name: /^settlements/ })
    .uncheck();
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const tables = page.getByRole("list", { name: "Synced tables" });
  await expect(tables.getByRole("listitem")).toHaveCount(1);
  await expect(tables).toContainText("current_settlements");
  for (const body of bodies) expect(body).not.toContain(token);
});

test("connects an eBay seller in the EU, whose Finances tables take a signing key", async ({
  page,
}) => {
  // The keyset's parts, built here: no vendor's pattern.
  const secrets = {
    cert: "PRD-" + "c3rt".repeat(4),
    token: "v^1.1#i^1#" + "euseller" + "mockrefresh9f2a",
    key: "mock-signing-key",
  };
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=ebay");
  const form = addData(page);
  await form.getByLabel("App ID (Client ID)").fill("Acme-Foundry-PRD-0a1b2c3d");
  await form.getByLabel("Cert ID (Client Secret)").fill(secrets.cert);
  await form.getByLabel("User refresh token").fill(secrets.token);
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("checkbox", { name: /^orders/ })).toBeChecked();
  await expect(form.locator(".dc-unavailable")).toContainText(
    "eBay requires signed Finances requests for sellers in the EU and the UK",
  );

  await form.getByText("Signing key (sellers in the EU or the UK)").click();
  // Clearing a key to paste another leaves its fields open.
  await form.getByLabel("Private key").fill("wrong-key");
  await form.getByLabel("Private key").fill("");
  await expect(form.getByLabel("JWE", { exact: true })).toBeVisible();
  await form.getByLabel("Private key").fill(secrets.key);
  await form.getByLabel("JWE", { exact: true }).fill("a.b.c.d.e");
  await test();
  await expect(
    form.getByRole("checkbox", { name: /^transactions/ }),
  ).toBeChecked();
  await expect(form.locator(".dc-unavailable li")).toHaveCount(0);
  await form.getByRole("checkbox", { name: /^feedback_rating/ }).uncheck();
  await form.getByRole("button", { name: "Connect and sync" }).click();
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const tables = page.getByRole("list", { name: "Synced tables" });
  await expect(tables.getByRole("listitem")).toHaveCount(16);
  await expect(tables).toContainText("payouts");
  for (const body of bodies)
    for (const secret of Object.values(secrets))
      expect(body).not.toContain(secret);
});

test("syncs sevdesk's tax rules beside vouchers, so a voucher position resolves its rule by id", async ({
  page,
}) => {
  const key = "7a" + "0".repeat(26) + "beef";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=sevdesk");
  await addData(page).getByLabel("API token").fill(key);
  // Tax rules are offered before a test, beside the other fixed tables.
  const choice = addData(page).getByRole("group", {
    name: "Choose tables to sync",
  });
  await choice.getByRole("button", { name: "Clear" }).click();
  for (const name of ["vouchers", "voucher_positions", "tax_rules"])
    await choice.getByRole("checkbox", { name, exact: true }).check();
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(
    addData(page).getByRole("checkbox", { name: /^tax_rules/ }),
  ).toBeChecked();
  await expect(addData(page).locator(".dc-unavailable li")).toHaveCount(0);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const synced = page.getByRole("list", { name: "Synced tables" });
  await expect(synced.getByRole("listitem")).toHaveCount(3);
  await expect(synced.getByText("tax_rules", { exact: true })).toBeVisible();

  // A position names its voucher, and the voucher its tax rule's id.
  await synced.getByRole("link", { name: /^voucher_positions/ }).click();
  const keys = page.getByRole("list", { name: "Foreign keys" });
  await expect(keys.getByRole("listitem").first()).toContainText("voucher_id");
  await keys.getByRole("link", { name: "vouchers.id" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "vouchers" }),
  ).toBeVisible();
  await expect(keys).toContainText("tax_rule_id");
  await keys.getByRole("link", { name: "tax_rules.id" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "tax_rules" }),
  ).toBeVisible();
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects DealHub on its instance's host with a client ID and secret, and says what a token can't read", async ({
  page,
}) => {
  // The token's parts, built here: no vendor's pattern.
  const secret = (word = "") => word + "s9".repeat(8) + "e2e5";
  const key = secret();
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=dealhub");
  await expect(
    page.getByRole("heading", { level: 1, name: "DealHub" }),
  ).toBeVisible();
  const form = addData(page);
  await expect(
    form.getByRole("button", { name: "Connect with DealHub" }),
  ).toHaveCount(0);
  await expect(form.locator(".connection-guide")).toContainText(
    "Control Panel → System Settings → API Settings",
  );
  const secretField = form.getByLabel("Client secret", { exact: true });
  await expect(secretField).toHaveAttribute("type", "password");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await form.getByLabel("Client ID", { exact: true }).fill("cid777");
  await secretField.fill(key);
  // No instance chosen: the WFE says to choose one.
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Choose your DealHub instance's host: service-us2.dealhub.io (US), service-eu2.dealhub.io (EU), api.dealhub.io, or another <name>.dealhub.io host, such as a sandbox's.",
  );
  // Other asks for the host.
  await form.getByRole("combobox", { name: "Instance" }).click();
  await page.getByRole("option", { name: /^Other/ }).click();
  await form
    .getByLabel("Host", { exact: true })
    .fill("acme-sandbox.dealhub.io");
  await secretField.fill(secret("bad"));
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "DealHub rejected the API token on acme-sandbox.dealhub.io; check the host is your instance's and that the client ID and secret are current (Control Panel › System Settings › API Settings).",
  );
  await form.getByRole("combobox", { name: "Instance" }).click();
  await page.getByRole("option", { name: /^EU/ }).click();
  await expect(form.getByLabel("Host", { exact: true })).toHaveCount(0);
  // A user's token reads the quotes alone.
  await secretField.fill(secret("member"));
  await test();
  // Each table the token reads may be left out.
  const tables = form
    .getByRole("group", { name: "DealHub tables to sync" })
    .locator(".table-selection > .selection-row");
  await expect(tables).toHaveCount(4);
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "users: DealHub doesn't let this token read users (Access denied); use a token an administrator made",
    "versions: DealHub doesn't let this token read versions (Access denied); use a token an administrator made",
    "products: DealHub doesn't let this token read versions (Access denied); use a token an administrator made",
  ]);
  await secretField.fill(key);
  await test();
  await expect(tables).toHaveCount(7);
  await expect(form.locator(".dc-unavailable li")).toHaveCount(0);
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "DealHub" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("service-eu2.dealhub.io");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(7);
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Apollo with a scoped API key and says what the key or plan can't read", async ({
  page,
}) => {
  // A key of no vendor's shape, a trigger word in it.
  const keyOf = (word: string) => `${word}Zq7Zq7Zq7Zq7wxyz`;
  const key = keyOf("e2e");
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=apollo");
  await expect(
    page.getByRole("heading", { level: 1, name: "Apollo" }),
  ).toBeVisible();
  // No sign-in: the key is the form.
  await expect(
    addData(page).getByRole("button", { name: "Connect with Apollo" }),
  ).toHaveCount(0);
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("Set as master key off");
  await expect(guide).toContainText("deals/api/v1/opportunities/search");
  await expect(guide).toContainText("spends no credits");
  const keyField = addData(page).getByLabel("API key");
  await expect(keyField).toHaveAttribute(
    "placeholder",
    "A scoped key, not a master key",
  );
  await expect(keyField).toHaveAttribute("type", "password");
  const test = () =>
    addData(page).getByRole("button", { name: "Test connection" }).click();
  await keyField.fill("too-short");
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Enter an Apollo API key, from Settings › Integrations › API Keys in Apollo.",
  );
  await keyField.fill(keyOf("bad"));
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Apollo rejected the API key; make a new one in Settings › Integrations › API Keys and enter it.",
  );
  // A Free team reads the rest; sequences and outreach emails need a paid plan.
  await keyField.fill(keyOf("noplan"));
  await test();
  // Each table the key reads may be left out.
  const objects = addData(page).getByRole("group", {
    name: "Apollo tables to sync",
  });
  const listed = objects.locator(".table-selection > .selection-row");
  await expect(listed).toHaveCount(13);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveText([
    "sequences: Apollo serves api/v1/emailer_campaigns/search through its API only to some Apollo plans, and not to this team's",
    "emails: Apollo serves api/v1/emailer_messages/search through its API only to some Apollo plans, and not to this team's",
  ]);
  await keyField.fill(key);
  await test();
  await expect(listed).toHaveCount(15);
  for (const name of ["contacts", "sequence_contacts", "custom_fields"])
    await expect(objects).toContainText(name);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveCount(0);
  // Outreach emails left out: never read nor stored.
  await objects.getByRole("checkbox", { name: /^emails\b/ }).uncheck();
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Apollo" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("…wxyz");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const synced = page
    .getByRole("list", { name: "Synced tables" })
    .getByRole("listitem");
  await expect(synced).toHaveCount(14);
  await expect(synced.filter({ hasText: /^emails\b/ })).toHaveCount(0);
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Atlassian's Jira and Confluence with an API token, and says what the account can't read", async ({
  page,
}) => {
  const key = "ATATT3x-e2eAtlassianToken-WXYZ";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=atlassian");
  await expect(
    page.getByRole("heading", { level: 1, name: "Atlassian" }),
  ).toBeVisible();
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("Browse users and groups");
  await expect(
    guide.getByRole("link", {
      name: "id.atlassian.com → Security → API tokens",
    }),
  ).toHaveAttribute(
    "href",
    "https://id.atlassian.com/manage-profile/security/api-tokens",
  );
  const form = addData(page);
  // Both products start on.
  await expect(form.getByRole("checkbox", { name: /^Jira\b/ })).toBeChecked();
  await expect(
    form.getByRole("checkbox", { name: /^Confluence\b/ }),
  ).toBeChecked();
  await form.getByLabel("Site").fill("acme");
  await form.getByLabel("Account email").fill("foundry@acme.com");
  const tokenField = form.getByLabel("API token");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await tokenField.fill("ATATT3x-bad-token-WXYZ");
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Atlassian rejected this email and API token for https://acme.atlassian.net; check both and enter the token again.",
  );
  // An account without Browse users and groups, naming a project the site
  // lacks, reads the rest and says why it can't read those.
  await tokenField.fill("ATATT3x-nousers-token-WXYZ");
  await form.getByLabel("Jira projects (optional)").fill("ENG\nWEB");
  await test();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "Jira project WEB: the account can't browse it, or no project has this key",
    "users: give the account the Browse users and groups global permission",
  ]);
  // Confluence off: no spaces to name, and only Jira's tables.
  await form.getByRole("checkbox", { name: /^Confluence\b/ }).uncheck();
  await expect(form.getByLabel("Confluence spaces (optional)")).toHaveCount(0);
  await tokenField.fill(key);
  await form.getByLabel("Jira projects (optional)").fill("ENG");
  await form.getByRole("checkbox", { name: /^Confluence\b/ }).check();
  await form.getByLabel("Confluence spaces (optional)").fill("DOCS");
  await test();
  const objects = form.getByRole("group", {
    name: "Atlassian tables to sync",
  });
  await expect(
    objects.locator(".table-selection > .selection-row"),
  ).toHaveCount(7);
  await expect(form.locator(".dc-unavailable li")).toHaveCount(0);
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Jira and Confluence (acme)" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "acme.atlassian.net · Jira: ENG · Confluence: DOCS",
  );
  await expect(page.locator(".hf-kv")).toContainText("Jira projectsENG");
  await expect(page.locator(".hf-kv")).toContainText("Confluence spacesDOCS");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(7);
  // Each page of the DOCS space is a document in the connection's Pages.
  await expect(
    page
      .getByRole("region", { name: "Documents" })
      .getByRole("listitem", { name: "Pages" }),
  ).toContainText("14 documents", SYNCED);
  for (const body of bodies) expect(body).not.toContain(key);
});

test("connects Microsoft 365 with an app registration and says which permission it lacks", async ({
  page,
}) => {
  const secret = (word = "") =>
    "abC8Q~" + word + "x".repeat(28 - word.length) + "WXYZ";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=microsoft365");
  await expect(
    page.getByRole("heading", { level: 1, name: "Microsoft 365" }),
  ).toBeVisible();
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("New registration");
  await expect(guide).toContainText("Grant admin consent for");
  // Files.Read.All only with OneDrive on, which a new form leaves off.
  await expect(guide.locator("code")).toContainText([
    "Sites.Read.All",
    "User.Read.All",
    "GroupMember.Read.All",
  ]);
  await expect(guide).not.toContainText("Files.Read.All");
  await addData(page)
    .getByLabel("Directory (tenant) ID")
    .fill("contoso.onmicrosoft.com");
  await addData(page)
    .getByLabel("Application (client) ID")
    .fill("00000000-0000-0000-0000-000000000001");
  const secretField = addData(page).getByLabel("Client secret value");
  const test = () =>
    addData(page).getByRole("button", { name: "Test connection" }).click();
  await secretField.fill("short");
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Paste the client secret's value (not its ID) from the app registration's Certificates & secrets.",
  );
  await secretField.fill(secret("bad"));
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Microsoft rejected this client secret; check it and paste it again.",
  );
  // A secret without User.Read.All reads the rest, and says what users need.
  await secretField.fill(secret("nousers"));
  await test();
  const objects = addData(page).getByRole("group", {
    name: "Microsoft 365 tables to sync",
  });
  const listed = objects.locator(".table-selection > .selection-row");
  await expect(listed).toHaveCount(6);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveText([
    "users: needs User.Read.All",
  ]);
  await secretField.fill(secret());
  await addData(page)
    .getByRole("checkbox", { name: /OneDrive/ })
    .check();
  await test();
  await expect(listed).toHaveCount(7);
  await expect(objects).toContainText("list_customers__");
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Microsoft 365" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("Every site · OneDrive");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  // Each PDF, Office and text file is a document of its set.
  const documents = page.getByRole("region", { name: "Documents" });
  await expect(
    documents.getByRole("listitem", { name: "Files", exact: true }),
  ).toContainText("3 documents", SYNCED);
  await expect(
    documents.getByRole("listitem", { name: "OneDrive text files" }),
  ).toContainText("1 document", SYNCED);
  for (const body of bodies) expect(body).not.toContain(secret());
});

test("connects Power BI with a service principal, the tables chosen and why it can't read a model", async ({
  page,
}) => {
  const secret = (word = "") =>
    "pBi8Q~" + word + "x".repeat(28 - word.length) + "WXYZ";
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Power BI");
  await expect(
    page.getByRole("heading", { level: 1, name: "Power BI" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("New registration");
  await expect(guide).toContainText(
    "Service principals can call Fabric public APIs",
  );
  await expect(guide).toContainText("Semantic Model Execute Queries REST API");
  await expect(guide).toContainText("Add people or groups");
  await form
    .getByLabel("Directory (tenant) ID")
    .fill("contoso.onmicrosoft.com");
  await form
    .getByLabel("Application (client) ID")
    .fill("00000000-0000-0000-0000-0000000000b1");
  const secretField = form.getByLabel("Client secret value");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await secretField.fill("short");
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Paste the client secret's value (not its ID) from the app registration's Certificates & secrets.",
  );
  await secretField.fill(secret("bad"));
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "Microsoft rejected this client secret; check it and paste it again.",
  );
  await secretField.fill(secret("nosp"));
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Service principals can call Fabric public APIs",
  );
  await secretField.fill(secret("viewer"));
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "add it to the workspace as a Contributor",
  );
  await secretField.fill(secret());
  await form
    .getByLabel("Workspaces (optional)")
    .fill("cccccccc-0000-0000-0000-000000000000");
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "The app isn't in workspace cccccccc-0000-0000-0000-000000000000",
  );
  await form.getByLabel("Workspaces (optional)").fill("");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "Finance / Payroll: it has row-level security, under which Power BI lets no app query a model",
  ]);
  await form.getByRole("button", { name: "Clear" }).click();
  await form
    .getByRole("checkbox", { name: /^revenue__3f2a1b9c\.Customers/ })
    .check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Power BI" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("Every workspace");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByText("revenue__3f2a1b9c.Customers").first(),
  ).toBeVisible();
  // An edit keeps the table chosen, until a test with the secret lists them.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  await expect(
    page.getByRole("dialog", { name: "Edit Power BI" }),
  ).toContainText(
    "Syncs revenue__3f2a1b9c.Customers. To change which tables sync, enter the client secret's value and test the connection.",
  );
  for (const body of bodies) expect(body).not.toContain(secret());
});

test("connects Microsoft Teams through a Microsoft 365 app's Teams package", async ({
  page,
}) => {
  const secret = (word = "") =>
    "abC8Q~" + word + "x".repeat(28 - word.length) + "WXYZ";
  await signIn(page);
  const heading = (name: string) =>
    page.getByRole("heading", { level: 1, name });
  // Its own tile, beside Microsoft 365's, opens Microsoft 365's form with Teams on.
  await openPicker(page);
  await pickKind(page, "Microsoft Teams");
  await expect(page).toHaveURL(/\/data\/new\/teams$/);
  await expect(heading("Microsoft Teams")).toBeVisible();
  const teamsSwitch = page.getByRole("checkbox", { name: /Microsoft Teams/ }),
    teams = addData(page).locator(teamsSwitch);
  // The switch's row, the last above Connection options.
  const teamsRow = () =>
    addData(page).locator(".selection-row").filter({ has: teamsSwitch });
  await expect(teams).toBeChecked();
  await page.goBack();
  await pickKind(page, "Microsoft 365");
  await expect(heading("Microsoft 365")).toBeVisible();
  await expect(teams).not.toBeChecked();
  await expect(teamsRow()).toHaveCSS("border-bottom-width", "0px");
  // add=teams is the same form.
  await page.goto("/data?add=teams");
  await expect(heading("Microsoft Teams")).toBeVisible();
  await expect(teams).toBeChecked();
  const guide = addData(page).locator(".connection-guide");
  await expect(guide.locator("code")).toContainText([
    "Team.ReadBasic.All",
    "ChannelMessage.Read.Group",
    "ChannelSettings.Read.Group",
    "TeamSettings.Read.Group",
    "TeamMember.Read.Group",
    "ChannelMember.Read.Group",
  ]);
  await expect(guide).toContainText("Upload new app");
  const download = guide.getByRole("button", {
    name: "Download Teams package",
  });
  await expect(download).toBeDisabled();
  await addData(page)
    .getByLabel("Directory (tenant) ID")
    .fill("contoso.onmicrosoft.com");
  await addData(page)
    .getByLabel("Application (client) ID")
    .fill("00000000-0000-0000-0000-000000000001");
  const [file] = await Promise.all([
    page.waitForEvent("download"),
    download.click(),
  ]);
  expect(file.suggestedFilename()).toBe("helix-foundry-teams.zip");

  const secretField = addData(page).getByLabel("Client secret value");
  const test = () =>
    addData(page).getByRole("button", { name: "Test connection" }).click();
  await secretField.fill(secret("noteams"));
  await test();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Reading Teams needs the Team.ReadBasic.All application permission, to list the teams; grant it with admin consent, or turn Teams off.",
  );
  // A package missing from a team and a private channel is a warning.
  await secretField.fill(secret("noinstall"));
  await test();
  await expect(
    addData(page).getByRole("list", { name: "Warnings" }).getByRole("listitem"),
  ).toHaveText([
    /isn't in team Support/,
    /isn't in private or shared channel Sales › #Deals/,
  ]);
  // Its tables are the Microsoft 365 ones, then Teams': the list scrolls
  // to them.
  const objects = addData(page).getByRole("group", {
    name: "Microsoft 365 tables to sync",
  });
  const names = objects.locator(
    ".table-selection > .selection-row .checkbox > span",
  );
  await expect(names).toHaveCount(13);
  for (const table of [
    "teams",
    "team_members",
    "channels",
    "channel_members",
    "messages",
    "channel_days",
  ]) {
    const row = names.filter({ hasText: new RegExp(`^${table}Key`) });
    await expect(row).toHaveCount(1);
    await row.scrollIntoViewIfNeeded();
    await expect(row).toBeInViewport();
  }
  // No empty band between the last switch and Connection options: one rule.
  await expect(teamsRow()).toHaveCSS("border-bottom-width", "0px");
  await secretField.fill(secret());
  await test();
  await expect(objects).toContainText("channel_days");
  await expect(objects).toContainText("team_members");
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();
  await expect(header(page)).toContainText("Every site · Teams");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const documents = page.getByRole("region", { name: "Documents" });
  await expect(
    documents.getByRole("listitem", { name: "Teams conversations" }),
  ).toContainText(/\d+ documents/, SYNCED);
});

test("connects SharePoint Server, whose Helix Gateway pushes its documents", async ({
  page,
}) => {
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "SharePoint Server");
  await addData(page).getByLabel("Name").fill("Finance intranet");
  await addData(page)
    .getByLabel("Description (optional)")
    .fill("Contracts and policies from the Finance site.");
  const created = page.waitForResponse(
    (r) =>
      r.request().method() === "POST" &&
      new URL(r.url()).pathname.endsWith("/connectors"),
  );
  await addData(page)
    .getByRole("button", { name: "Create connection" })
    .click();
  const id = ((await (await created).json()) as { connector: { id: string } })
    .connector.id;
  const setup = addData(page).getByRole("region", {
    name: "Set up your Helix Gateway",
  });
  // The steps are on the page, with what the sync needs beyond the
  // gateway's own setup: no link to a guide customers can't open, only to
  // Microsoft's pages for the steps in Entra, Graph and Central
  // Administration.
  const steps = setup.getByRole("list", { name: "Gateway setup steps" });
  await expect(steps.getByRole("listitem")).toHaveCount(6);
  await expect(steps).toContainText(
    "application permissions User.Read.All and GroupMember.Read.All (Microsoft’s reference), and click Grant admin consent",
  );
  await expect(steps).toContainText("a Full Read user policy");
  // Graph's token comes from login.microsoftonline.com, so an egress list
  // without it breaks the sync.
  await expect(steps).toContainText(
    "Allow outbound HTTPS from the gateway to ingest.dev.helix-db.com, login.microsoftonline.com (for Graph’s token) and graph.microsoft.com.",
  );
  await expect(steps.getByRole("link")).toHaveCount(4);
  for (const link of await steps.getByRole("link").all()) {
    await expect(link).toHaveAttribute(
      "href",
      /^https:\/\/(learn|go)\.microsoft\.com\//,
    );
    await expect(link).toHaveAttribute("target", "_blank");
    await expect(link).toHaveAttribute("rel", "noopener noreferrer");
  }
  await expect(steps).toContainText("choose Turn on sync");
  await expect(setup).toContainText(
    "Sync now on this page syncs what the gateway has already sent; it doesn’t make the gateway push.",
  );
  await expect(setup.getByRole("link")).toHaveCount(4);
  await expect(
    setup.getByRole("figure", { name: "Gateway config.json" }),
  ).toContainText('"url": "https://ingest.dev.helix-db.com"');
  await expect(
    setup.getByRole("figure", { name: "Gateway secrets.env" }),
  ).toContainText("SP_MCP_FOUNDRY_TOKEN=<API key>");
  await setup.getByRole("button", { name: "Create an API key" }).click();
  await expect(setup.getByLabel(/Copy your API key now/)).toHaveValue(
    /^hx_ev_/,
  );
  await expect(setup.getByLabel("New API key")).toContainText(
    "SP_MCP_FOUNDRY_TOKEN",
  );
  await setup
    .getByLabel("New API key")
    .getByRole("button", { name: "Done" })
    .click();
  await addData(page).getByRole("button", { name: "Done" }).click();

  // The gateway pushes two files; a sync writes them.
  const doc = (name: string) => ({
    external_id: `spdoc:${name}`,
    version: "1",
    library: "Shared Documents",
    title: `${name}.docx`,
    url: `https://sp.corp.example/${name}.docx`,
    modified_at: "2026-11-30T12:00:00Z",
    item: "scope:root",
    text: `# ${name}`,
  });
  const pushed = await mock.pushGateway(id, "documents", {
    client_token: "e2e-gateway-0000000001",
    documents: [doc("Budget"), doc("Policy")],
  });
  expect(pushed.status).toBe(200);
  expect(pushed.body).toMatchObject({ stored: 2, documents: 2 });
  const refused = await mock.pushGateway(id, "documents", {
    client_token: "e2e-gateway-0000000002",
    documents: [{ ...doc("Empty"), text: "" }],
  });
  expect(refused.status).toBe(400);
  await page.goto(`/data/connections/${id}`);
  await expect(header(page)).toContainText("Finance intranet");
  await expect(
    page.getByRole("region", { name: "Set up your Helix Gateway" }),
  ).toBeVisible();
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  // Sync now syncs what the gateway sent; it never asks it to push.
  await expect(
    header(page).getByRole("button", { name: "Sync now" }),
  ).toHaveAttribute(
    "title",
    "Syncs what the gateway has already sent; it doesn’t make the gateway push",
  );
  await expect(
    page
      .getByRole("list", { name: "Synced tables" })
      .getByRole("link", { name: /documents/ }),
  ).toBeVisible();
});

test("connects a PostgreSQL database with the tables chosen", async ({
  page,
}) => {
  const password = "e2e-db-password-91x";
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "PostgreSQL");
  const form = addData(page);
  // The guide gives the stamp's outbound addresses to allow.
  await expect(form).toContainText(
    "allow these addresses: 192.0.2.10, 192.0.2.11.",
  );
  await form.getByLabel("Host", { exact: true }).fill("db.example.com");
  await form.getByLabel("Database", { exact: true }).fill("warehouse");
  await form.getByLabel("Username", { exact: true }).fill("foundry_readonly");
  await form.getByLabel("Password", { exact: true }).fill(password);
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  // Every table starts chosen; choose two, and see what they link to.
  await expect(
    form.getByRole("button", { name: "Connect and sync every table" }),
  ).toBeVisible();
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^orders/ }).check();
  await form.getByRole("checkbox", { name: /^order_items/ }).check();
  await expect(
    form.getByRole("checkbox", { name: /^products/ }),
  ).toHaveAccessibleName(/Related to your selection/);
  await form.getByRole("button", { name: "Connect and sync 2 tables" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "warehouse" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "foundry_readonly@db.example.com:5432/warehouse",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const tables = page.getByRole("list", { name: "Synced tables" });
  await expect(tables.getByRole("listitem")).toHaveCount(2);
  await expect(page.getByText("order_items, orders")).toBeVisible();

  await tables.getByRole("link", { name: /^orders/ }).click();
  const columns = page.getByRole("grid", { name: "Columns" });
  await expect(columns.getByRole("row", { name: /user_id/ })).toContainText(
    "uuid · nullable",
  );
  await expect(columns.getByRole("row", { name: /placed_at/ })).toContainText(
    "timestamp with time zone",
  );
  // accounts was not synced, so its key is named but not linked.
  const foreign = page.getByRole("list", { name: "Foreign keys" });
  await expect(foreign).toContainText("accounts.id");
  await expect(foreign.getByRole("link")).toHaveCount(0);
  await page
    .getByRole("list", { name: "Referenced by" })
    .getByRole("link", { name: "order_items.order_id" })
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "order_items" }),
  ).toBeVisible();
  await expect(
    page
      .locator(".hf-panel")
      .filter({ has: page.getByRole("heading", { name: "Primary key" }) }),
  ).toContainText("order_id, line");
  for (const body of bodies) expect(body).not.toContain(password);
});

test("connects a SQL Server database, saying what a login can't read", async ({
  page,
}) => {
  const password = "e2e-sqlserver-password-42";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=sqlserver");
  await expect(
    page.getByRole("heading", { level: 1, name: "SQL Server" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("GRANT SELECT ON SCHEMA::[dbo]");
  await expect(guide).toContainText("rowversion");
  await expect(form.getByLabel("Port", { exact: true })).toHaveAttribute(
    "placeholder",
    "1433",
  );
  await expect(form.getByLabel("Schema", { exact: true })).toHaveAttribute(
    "placeholder",
    "dbo",
  );
  await form.getByLabel("Host", { exact: true }).fill("sql.example.com");
  await form.getByLabel("Database", { exact: true }).fill("partial_sales");
  await form.getByLabel("Username", { exact: true }).fill("foundry_readonly");
  await form.getByLabel("Password", { exact: true }).fill("wrong");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "SQL Server refused the login; check the user and password, then test again.",
  );
  // The login may see orders but not read it: the test says so.
  await form.getByLabel("Password", { exact: true }).fill(password);
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "orders: the user may not SELECT from it",
  ]);
  await form.getByLabel("Database", { exact: true }).fill("sales");
  await test();
  await expect(form.locator(".dc-unavailable li")).toHaveCount(0);
  await form
    .getByRole("button", { name: "Connect and sync every table" })
    .click();

  await expect(
    page.getByRole("heading", { level: 1, name: "sales" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "foundry_readonly@sql.example.com:1433/sales",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await page
    .getByRole("list", { name: "Synced tables" })
    .getByRole("link", { name: /^orders/ })
    .click();
  await expect(
    page
      .getByRole("grid", { name: "Columns" })
      .getByRole("row", { name: /placed_at/ }),
  ).toContainText("datetimeoffset");
  for (const body of bodies) expect(body).not.toContain(password);
});

test("connects Snowflake with a key pair and a cursor column, warning of full reads", async ({
  page,
}) => {
  const key =
    "-----BEGIN PRIVATE KEY-----\ne2eSnowflakeSecret\n-----END PRIVATE KEY-----";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=snowflake");
  await expect(
    page.getByRole("heading", { level: 1, name: "Snowflake" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("openssl pkcs8 -topk8 -nocrypt");
  await expect(guide).toContainText("AUTO_SUSPEND = 60");
  await form
    .getByLabel("Account identifier", { exact: true })
    .fill("myorg-myaccount");
  await form.getByLabel("Username", { exact: true }).fill("FOUNDRY");
  await form.getByLabel("Warehouse", { exact: true }).fill("FOUNDRY_XS");
  await form.getByLabel("Database", { exact: true }).fill("ANALYTICS");
  await form
    .getByRole("textbox", { name: "Private key", exact: true })
    .fill(key.replace("e2e", "bad"));
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Snowflake rejected the key pair",
  );
  await form
    .getByRole("textbox", { name: "Private key", exact: true })
    .fill(key);
  await form
    .getByLabel("Schemas (optional)", { exact: true })
    .fill("SALES, FINANCE");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "FINANCE: no table the role can read; grant it USAGE on the schema and SELECT on its tables",
  ]);
  await expect(form).toContainText("6 tables have no cursor column");
  await form
    .getByLabel("Cursor columns (optional)", { exact: true })
    .fill("SALES.ORDERS PLACED_AT");
  await test();
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^SALES\.ORDERS/ }).check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "ANALYTICS" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("FOUNDRY@myorg-myaccount/ANALYTICS");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("SALES.ORDERS.PLACED_AT")).toBeVisible();
  for (const body of bodies) expect(body).not.toContain("e2eSnowflakeSecret");
});

test("connects Oracle over TCPS checked by its certificate's DN, with a cursor column", async ({
  page,
}) => {
  const password = "e2eOracleSecret";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=oracle");
  await expect(
    page.getByRole("heading", { level: 1, name: "Oracle" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText(
    "GRANT READ ANY TABLE ON SCHEMA app TO foundry;",
  );
  await expect(guide).toContainText("Require mutual TLS (mTLS) authentication");
  await expect(form.getByLabel("Port", { exact: true })).toHaveAttribute(
    "placeholder",
    "1521",
  );
  await form.getByLabel("Host", { exact: true }).fill("selfsigned.example.com");
  await form.getByLabel("Service name", { exact: true }).fill("ORCLPDB1");
  await form.getByLabel("Username", { exact: true }).fill("foundry");
  await form.getByLabel("Password", { exact: true }).fill("bad-" + password);
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  // A certificate that names no host: checked by its DN instead.
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "TLS verification failed: the server's certificate isn't for host selfsigned.example.com",
  );
  await form.locator("summary", { hasText: "Connection options" }).click();
  await form
    .getByRole("textbox", { name: /^Server certificate DN \(optional\)/ })
    .fill("CN=db,O=Acme");
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Oracle refused the user name or password (ORA-01017)",
  );
  await form.getByLabel("Password", { exact: true }).fill(password);
  await form
    .getByLabel("Schemas (optional)", { exact: true })
    .fill("sales, finance");
  await form
    .getByRole("textbox", { name: /^Cursor columns \(optional\)/ })
    .fill("sales.orders placed_at");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "FINANCE: no table the user can read; check the schema's name, and grant the user SELECT on its tables",
  ]);
  await expect(form).toContainText(
    "index starts with cursor column SALES.ORDERS.PLACED_AT",
  );
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^SALES\.ORDERS/ }).check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "ORCLPDB1" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "foundry@selfsigned.example.com:1521/ORCLPDB1",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("SALES.ORDERS.PLACED_AT")).toBeVisible();
  await expect(page.getByText("TCPS, verified as CN=db,O=Acme")).toBeVisible();
  for (const body of bodies) expect(body).not.toContain(password);
});

const REDSHIFT_HOST =
  "analytics.123456789012.us-west-1.redshift-serverless.amazonaws.com";

test("connects Amazon Redshift as a database user from the picker, a pasted endpoint filling its port and database", async ({
  page,
}) => {
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Amazon Redshift");
  await expect(
    page.getByRole("heading", { level: 1, name: "Amazon Redshift" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("CREATE USER foundry_reader PASSWORD");
  await expect(guide).toContainText("Publicly accessible");
  await expect(
    form.getByRole("radio", { name: "Database user" }),
  ).toBeChecked();
  // The console's JDBC URL, pasted whole, is split when the field is left.
  await form
    .getByLabel("Endpoint", { exact: true })
    .fill(`jdbc:redshift://${REDSHIFT_HOST}:5439/dev`);
  await form.getByLabel("Endpoint", { exact: true }).blur();
  await expect(form.getByLabel("Endpoint", { exact: true })).toHaveValue(
    REDSHIFT_HOST,
  );
  await expect(form.getByLabel("Database", { exact: true })).toHaveValue("dev");
  await form.getByText("Advanced", { exact: true }).click();
  await expect(form.getByLabel("Port", { exact: true })).toHaveValue("5439");
  await form.getByLabel("Username", { exact: true }).fill("foundry_reader");
  await form.getByLabel("Password", { exact: true }).fill("e2e-bad-Redshift1");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Redshift refused the sign-in; check the user and password",
  );
  await form.getByLabel("Password", { exact: true }).fill("e2e-Redshift1");
  await form.getByLabel("Schema", { exact: true }).fill("Finance");
  await test();
  await expect(form.getByRole("alert")).toContainText(
    'GRANT USAGE ON SCHEMA "finance" TO "foundry_reader"',
  );
  await form.getByLabel("Schema", { exact: true }).fill("");
  // Its help names what a cursor column must be.
  await form
    .getByRole("textbox", { name: /^Cursor columns \(optional\)/ })
    .fill("orders placed_at");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^orders/ }).check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "dev" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    `foundry_reader@${REDSHIFT_HOST}:5439/dev`,
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("orders.placed_at")).toBeVisible();
  for (const body of bodies) expect(body).not.toContain("e2e-Redshift1");
});

test("connects Amazon Redshift through an IAM role, with its trust, permissions and grants to paste", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data?add=redshift");
  await expect(
    page.getByRole("heading", { level: 1, name: "Amazon Redshift" }),
  ).toBeVisible();
  const form = addData(page);
  await form.getByLabel("Endpoint", { exact: true }).fill(REDSHIFT_HOST);
  await form.getByLabel("Database", { exact: true }).fill("dev");
  await form.getByRole("radio", { name: "IAM role" }).check();
  await expect(form.getByLabel("External ID", { exact: true })).toHaveValue(
    "helix-foundry-ws_acme",
  );
  const trust = form
    .getByRole("figure", { name: "trust policy" })
    .locator("pre");
  expect(JSON.parse((await trust.textContent())!).Statement[0]).toMatchObject({
    Principal: {
      AWS: "arn:aws:iam::000000000000:role/helix-mock-foundry-connector",
    },
    Condition: { StringEquals: { "sts:ExternalId": "helix-foundry-ws_acme" } },
  });
  const permissions = form
    .getByRole("figure", { name: "permissions policy" })
    .locator("pre");
  expect(JSON.parse((await permissions.textContent())!).Statement).toEqual([
    {
      Effect: "Allow",
      Action: "redshift-serverless:GetCredentials",
      Resource:
        "arn:aws:redshift-serverless:us-west-1:123456789012:workgroup/*",
    },
  ]);
  const grants = form.getByRole("figure", { name: "grants" });
  await expect(grants).toContainText('CREATE USER "IAMR:<role name>"');
  await form
    .getByLabel("Role ARN")
    .fill("arn:aws:iam::222222222222:role/nocreds");
  await expect(grants).toContainText(
    'GRANT USAGE ON SCHEMA "public" TO "IAMR:nocreds"',
  );
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "The role may not get database credentials; allow redshift-serverless:GetCredentials",
  );
  // A custom domain can't take a role, and says so before any test.
  await form.getByLabel("Endpoint", { exact: true }).fill("warehouse.acme.com");
  await expect(
    form.getByText(
      "An IAM role needs the cluster’s or workgroup’s own endpoint",
    ),
  ).toBeVisible();
  await form.getByLabel("Endpoint", { exact: true }).fill(REDSHIFT_HOST);
  await form
    .getByLabel("Role ARN")
    .fill("arn:aws:iam::222222222222:role/helix-foundry");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await form.getByRole("button", { name: /^Connect and sync/ }).click();
  await expect(header(page)).toContainText(
    `${REDSHIFT_HOST}:5439/dev · IAM role`,
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
});

test("connects Databricks as a service principal on a warehouse, warning of full reads", async ({
  page,
}) => {
  const secret = "dose0123e2eDatabricksSecret";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=databricks");
  await expect(
    page.getByRole("heading", { level: 1, name: "Databricks" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  // The guide follows the way in chosen: a service principal's secret, or
  // a personal access token.
  await expect(guide).toContainText("Generate secret");
  await expect(guide).toContainText("GRANT USE CATALOG ON CATALOG `main`");
  await form.getByRole("radio", { name: "Personal access token" }).click();
  await expect(guide).toContainText("Generate new token");
  await expect(form.getByLabel("Client ID", { exact: true })).toHaveCount(0);
  await form.getByRole("radio", { name: "Service principal (OAuth)" }).click();
  await form
    .getByLabel("Workspace URL", { exact: true })
    .fill("https://dbc-a1b2c3d4-e5f6.cloud.databricks.com/?o=1");
  await form
    .getByLabel("SQL warehouse ID", { exact: true })
    .fill("/sql/1.0/warehouses/0000nouse0000");
  await form
    .getByLabel("Client ID", { exact: true })
    .fill("6f1c2b0e-8d3a-4c5e-9f00-0123456789ab");
  await form
    .getByLabel("OAuth secret", { exact: true })
    .fill(secret.replace("e2e", "bad"));
  await form.getByLabel("Catalogs", { exact: true }).fill("main");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Databricks rejected the client ID or OAuth secret",
  );
  await form.getByLabel("OAuth secret", { exact: true }).fill(secret);
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "give the principal Can use on it",
  );
  await form
    .getByLabel("SQL warehouse ID", { exact: true })
    .fill("/sql/1.0/warehouses/abcdef0123456789");
  await form
    .getByLabel("Schemas (optional)", { exact: true })
    .fill("sales, hr");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "main.hr: no table the principal can read; grant it USE SCHEMA on the schema and SELECT on its tables",
  ]);
  await expect(form).toContainText("6 tables have no cursor column");
  await form
    .getByLabel("Cursor columns (optional)", { exact: true })
    .fill("main.sales.orders placed_at");
  await test();
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^main\.sales\.orders/ }).check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "main (Databricks)" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "dbc-a1b2c3d4-e5f6.cloud.databricks.com · main",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("main.sales.orders.placed_at")).toBeVisible();
  await expect(
    page.getByText("Service principal 6f1c2b0e-8d3a-4c5e-9f00-0123456789ab"),
  ).toBeVisible();
  for (const body of bodies) expect(body).not.toContain("e2eDatabricksSecret");
});

test("connects SAP HANA Cloud from its tile with a cursor column, refusing No TLS", async ({
  page,
}) => {
  const password = "e2eHanaSecret-1";
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "SAP HANA");
  await expect(
    page.getByRole("heading", { level: 1, name: "SAP HANA" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("Copy SQL Endpoint");
  await expect(guide).toContainText("NO FORCE_FIRST_PASSWORD_CHANGE");
  await expect(guide).toContainText("Manage Configuration");
  await expect(form.getByLabel("Port", { exact: true })).toHaveValue("443");
  await form
    .getByLabel("Host", { exact: true })
    .fill("abc.hana.prod-eu10.hanacloud.ondemand.com:443");
  await form.getByLabel("Username", { exact: true }).fill("FOUNDRY");
  await form.getByLabel("Password", { exact: true }).fill("bad-password");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "SAP HANA refused the login; check the user and password",
  );
  await form.getByLabel("Password", { exact: true }).fill(password);
  await form
    .getByLabel("Schemas (optional)", { exact: true })
    .fill("sales, finance");
  // SAP HANA Cloud takes TLS only: No TLS can't be chosen for it.
  await form.locator("summary", { hasText: "Connection options" }).click();
  await form.getByRole("combobox", { name: "Encryption" }).click();
  await expect(
    page.getByRole("listbox").getByRole("option", { name: /^No TLS/ }),
  ).toHaveAttribute("aria-disabled", "true");
  await page
    .getByRole("listbox")
    .getByRole("option", { name: "Require TLS with certificate verification" })
    .click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    `FINANCE: no table the user can read; GRANT SELECT ON SCHEMA "FINANCE" TO the user, or check the name's case`,
  ]);
  await form
    .getByRole("textbox", { name: /^Cursor columns \(optional\)/ })
    .fill("sales.orders status");
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Cursor column STATUS of table SALES.ORDERS is NVARCHAR(32)",
  );
  await form
    .getByRole("textbox", { name: /^Cursor columns \(optional\)/ })
    .fill("SALES.ORDERS PLACED_AT");
  await test();
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^SALES\.ORDERS/ }).check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "SAP HANA" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "FOUNDRY@abc.hana.prod-eu10.hanacloud.ondemand.com:443 · SALES, FINANCE",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("SALES.ORDERS.PLACED_AT")).toBeVisible();
  for (const body of bodies) expect(body).not.toContain(password);
});

test("connects BigQuery with a service account key and a cursor column, warning of what full reads scan", async ({
  page,
}) => {
  const key = (marker: string) =>
    JSON.stringify({
      type: "service_account",
      project_id: "acme-analytics",
      private_key_id: "5c1e0d9f1a2b",
      private_key: `-----BEGIN PRIVATE KEY-----\n${marker}\n-----END PRIVATE KEY-----\n`,
      client_email: "foundry@acme-analytics.iam.gserviceaccount.com",
    });
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=bigquery");
  await expect(
    page.getByRole("heading", { level: 1, name: "BigQuery" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("BigQuery Job User");
  await expect(guide).toContainText("BigQuery Data Viewer");
  await expect(guide).toContainText(
    "iam.managed.disableServiceAccountKeyCreation",
  );
  const keyField = form.getByRole("textbox", {
    name: "Service account JSON key",
    exact: true,
  });
  await keyField.fill(key("bad"));
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Google rejected this service account key",
  );
  await keyField.fill(key("e2eBigQuerySecret"));
  await form
    .getByLabel("Datasets (optional)", { exact: true })
    .fill("sales, private_hr");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toContainText([
    "private_hr: BigQuery: Access Denied",
  ]);
  await expect(form).toContainText("6 tables have no cursor column");
  await expect(form).toContainText("in project acme-analytics");
  await form
    .getByLabel("Cursor columns (optional)", { exact: true })
    .fill("sales.orders placed_at");
  await test();
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^sales\.orders/ }).check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "acme-analytics" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("acme-analytics");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("sales.orders.placed_at")).toBeVisible();
  for (const body of bodies) expect(body).not.toContain("e2eBigQuerySecret");
});

test("connects ClickHouse Cloud by its URL, with key and cursor columns", async ({
  page,
}) => {
  const password = "e2eClickHouseSecret-1";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=1");
  await pickKind(page, "ClickHouse");
  await expect(
    page.getByRole("heading", { level: 1, name: "ClickHouse" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("SETTINGS readonly = 2");
  await expect(guide).toContainText("GRANT SELECT ON analytics.* TO");
  // Fields with a hint below them are named by it too.
  await form
    .getByRole("textbox", { name: /^Host/ })
    .fill("https://abc.eu-west-1.aws.clickhouse.cloud:8443");
  await form.getByLabel("Username", { exact: true }).fill("foundry_reader");
  await form.getByLabel("Password", { exact: true }).fill("bad-password-1");
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "ClickHouse rejected the user and password",
  );
  await form.getByLabel("Password", { exact: true }).fill(password);
  await form
    .getByLabel("Databases (optional)", { exact: true })
    .fill("shop, hr");
  await form.locator("summary", { hasText: "Connection options" }).click();
  await form
    .getByRole("textbox", { name: /^Key columns \(optional\)/ })
    .fill("shop.orders id, placed_at");
  await form
    .getByRole("textbox", { name: /^Cursor columns \(optional\)/ })
    .fill("shop.orders placed_at");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "shop.daily_orders: a materialized view whose rows are in its TO table, which Helix reads, or in an inner table this user can't see",
    "hr: no table the user can see; check its name and grant the user SELECT on it (GRANT SELECT ON `hr`.* TO …)",
  ]);
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^shop\.orders/ }).check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "ClickHouse" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "foundry_reader@abc.eu-west-1.aws.clickhouse.cloud:8443/shop, hr",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("shop.orders (id, placed_at)")).toBeVisible();
  await expect(page.getByText("shop.orders.placed_at")).toBeVisible();
  for (const body of bodies) expect(body).not.toContain(password);
});

test("connects MongoDB from a connection string, keeping its password apart", async ({
  page,
}) => {
  const uri = (password: string) =>
    `mongodb+srv://foundry:${password}@cluster0.abcde.mongodb.net/?retryWrites=true&w=majority&appName=Cluster0`;
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "MongoDB");
  await expect(
    page.getByRole("heading", { level: 1, name: "MongoDB" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("Database & Network Access");
  await expect(guide).toContainText("Add New Database User");
  await expect(guide).toContainText('roles: [{ role: "read", db: "app" }]');
  const connection = form.getByLabel("Connection string", { exact: true });
  await connection.fill(uri("badMongoSecret"));
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "MongoDB refused the sign-in",
  );
  await connection.fill(uri("e2eMongoSecret"));
  await form
    .getByLabel("Databases (optional)", { exact: true })
    .fill("shop, crm");
  await form.getByText("Connection options", { exact: true }).click();
  await form
    .getByRole("textbox", { name: /^Cursor fields \(optional\)/ })
    .fill("shop.orders updatedAt");
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "crm: no collection the user can read; check the database's name and that the user has the read role on it",
    "shop.big_customers: a view; Helix reads collections, so choose the ones it is built on",
  ]);
  await expect(form).toContainText(
    "shop.orders.status holds string, int; such a field is read as text",
  );
  // A collection's sampled columns and first documents.
  const orders = form.locator(".selection-row", { hasText: "shop.orders" });
  await orders.getByText("Columns and preview").click();
  await expect(
    orders.getByRole("list", { name: "shop.orders columns" }),
  ).toContainText("decimal");
  await expect(
    orders.getByRole("table", { name: "shop.orders preview" }),
  ).toContainText("1200.50");
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^shop\.orders/ }).check();
  await form.getByRole("button", { name: "Connect and sync 1 table" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "cluster0.abcde.mongodb.net" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "foundry@cluster0.abcde.mongodb.net · shop, crm",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByText("Change streams, where the plan reads"),
  ).toBeVisible();
  await expect(
    page.getByText("mongodb+srv://foundry@cluster0.abcde.mongodb.net/"),
  ).toBeVisible();
  for (const body of bodies) expect(body).not.toContain("e2eMongoSecret");
});

test("connects a public REST source without returning its credential", async ({
  page,
}) => {
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "REST API");
  const form = addData(page),
    guide = form.locator(".connection-guide"),
    definition = form.getByLabel("REST definition (JSON)");
  await expect(guide).toContainText('"cursor_path": "next"');
  await expect(
    guide.getByRole("link", { name: "The REST API guide" }),
  ).toHaveAttribute("href", /docs\/rest-connector\.md$/);
  // A mistyped field is named, never what the definition holds.
  await definition.fill('{"url":"https://analytics.example","aut":"e2eTyped"}');
  await form.getByLabel("Read-only credential").fill("e2eSyntheticReadToken");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(
    form.getByText(/unknown field "aut"; check its spelling/),
  ).toBeVisible();
  await expect(form.getByRole("alert")).not.toContainText("e2eTyped");
  await definition.fill(
    JSON.stringify({
      url: "https://analytics.example",
      auth: "bearer",
      root: {
        name: "daily",
        path: "/api/v2/query",
        method: "REPORT_POST",
        rows: "results",
        key: ["day"],
        project: { day: "dimensions.0", visits: "metrics.0" },
        total_rows: "meta.total_rows",
        body: {
          site_id: "site.example",
          dimensions: ["time:day"],
          metrics: ["visits"],
          date_range: ["{from}", "{through}"],
          include: { total_rows: true },
        },
      },
      window: {
        days: 7,
        column: "day",
        timezone: "Europe/Berlin",
        completed_days: true,
      },
    }),
  );
  const credential = form.getByLabel("Read-only credential");
  await credential.fill("e2eSyntheticReadToken");
  await form.getByRole("button", { name: "Test connection" }).click();
  await form
    .getByRole("button", { name: "Connect and sync", exact: true })
    .click();
  await expect(header(page)).toContainText("https://analytics.example");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("daily", { exact: true }).first()).toBeVisible();
  for (const body of bodies)
    expect(body).not.toContain("e2eSyntheticReadToken");
});

test("a REST source that changes mid-read keeps its schedule, and a windowed one takes a longer window", async ({
  page,
}) => {
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "REST API");
  const form = addData(page);
  const definition = (days: number, path = "/visits") =>
    JSON.stringify({
      url: "https://analytics.example",
      auth: "bearer",
      root: {
        name: "daily",
        path,
        key: ["day"],
        query: { from: "{from}", to: "{to}" },
      },
      window: { days, column: "day" },
    });
  await form.getByLabel("REST definition (JSON)").fill(definition(7));
  await form.getByLabel("Read-only credential").fill("e2e-changing-token");
  await form.getByRole("button", { name: "Test connection" }).click();
  await form
    .getByRole("button", { name: "Connect and sync", exact: true })
    .click();
  await expect(
    page.getByText(/daily changed while Helix read it/).first(),
  ).toBeVisible(SYNCED);
  await expect(page.getByText(/Automatic syncs are paused/)).toHaveCount(0);

  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog");
  await expect(edit).toContainText(
    "only its request_limit, its allow_empty and the window’s days can change",
  );
  // The stored definition reads as a person writes one.
  await expect(edit.getByLabel("REST definition (JSON)")).toHaveValue(
    JSON.stringify(JSON.parse(definition(7)), null, 2),
  );
  await edit
    .getByLabel("REST definition (JSON)")
    .fill(definition(7, "/archive"));
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(edit).toContainText("create a new REST connection");
  await edit.getByLabel("REST definition (JSON)").fill(definition(30));
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(edit).toBeHidden();
});

test("connects a Convex deployment with a deploy key and the tables chosen", async ({
  page,
}) => {
  // Built here, never written whole.
  const key = (word: string) =>
    ["prod:happy-otter-123", `eyJ${word}0b2tlbiI6ImFiYyJ94f2a`].join("|");
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Convex");
  await expect(
    page.getByRole("heading", { level: 1, name: "Convex" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("Pro plan only");
  await expect(guide).toContainText("deployment:data:view");
  await expect(
    guide.getByRole("link", { name: "streaming export" }),
  ).toHaveAttribute(
    "href",
    "https://docs.convex.dev/production/integrations/streaming-import-export",
  );
  await expect(form).toContainText(
    "Foundry reads through Convex’s streaming export, which Convex Cloud offers on its Pro plan",
  );
  await form
    .getByLabel("Deployment URL", { exact: true })
    .fill("happy-otter-123.convex.cloud");
  const deployKey = form.getByLabel("Deploy key", { exact: true });
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await deployKey.fill(key("free"));
  await test();
  await expect(form.getByRole("alert")).toContainText("on its Pro plan only");
  await deployKey.fill(key("e2eConvexSecret"));
  await test();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "rateLimiter/rateLimits: a table of the rateLimiter component; Helix reads the app's own tables",
  ]);
  await form.getByRole("button", { name: "Clear" }).click();
  await form.getByRole("checkbox", { name: /^messages/ }).check();
  await form.getByRole("checkbox", { name: /^users/ }).check();
  await form.getByRole("button", { name: "Connect and sync 2 tables" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "happy-otter-123 (Convex)" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("happy-otter-123.convex.cloud");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("messages, users")).toBeVisible();
  for (const body of bodies) expect(body).not.toContain("e2eConvexSecret");
});

test("connects a Shopify store with a Dev Dashboard app, and says what the app lacks", async ({
  page,
}) => {
  // Built here, never written whole.
  const secret = (word: string) =>
    ["shpss", word + "x".repeat(28 - word.length) + "4f2a"].join("_");
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Shopify");
  await expect(
    page.getByRole("heading", { level: 1, name: "Shopify" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("read_all_orders");
  await expect(guide).toContainText("current balance per currency");
  await expect(guide).toContainText("Protected customer data");
  await expect(guide).toContainText("Enable bulk queries");
  await expect(
    guide.getByRole("link", { name: "protected customer data" }),
  ).toHaveAttribute(
    "href",
    "https://shopify.dev/docs/apps/launch/protected-customer-data",
  );
  await form
    .getByLabel("Store", { exact: true })
    .fill("https://admin.shopify.com/store/acme");
  await expect(
    form.getByLabel("Client secret or access token", { exact: true }),
  ).toBeVisible();
  await form.getByLabel("Client ID", { exact: true }).fill("abc123");
  await form.getByLabel(/^Reports history start/).fill("2025-01-01");
  const key = form.getByLabel("Client secret", { exact: true });
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await key.fill(secret("bad"));
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Shopify refused the Client ID or secret",
  );
  await key.fill(secret("e2eShopifynobulk"));
  await test();
  await expect(form.getByRole("alert")).toContainText("Enable bulk queries");
  // Without read_all_orders the order tables are read, with a warning.
  await key.fill(secret("e2eShopifynoallnopayments"));
  // The sales table is off until it is chosen.
  const sales = form.getByRole("checkbox", { name: /^Sales/ });
  await expect(sales).not.toBeChecked();
  await sales.check();
  await test();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    "payments_balances: the store doesn't use Shopify Payments",
    "payments_balance_history: the store doesn't use Shopify Payments",
    "payouts: the store doesn't use Shopify Payments",
    "balance_transactions: the store doesn't use Shopify Payments",
    "disputes: the store doesn't use Shopify Payments",
    /daily_sessions: the app lacks the read_reports scope/,
    /daily_sales: the app lacks the read_reports scope/,
    /daily_sales_taxes: the app lacks the read_reports scope/,
    /monthly_inventory: the app lacks the read_reports scope/,
  ]);
  await expect(form.getByRole("list", { name: "Warnings" })).toContainText(
    "only the orders of the last 60 days",
  );
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "acme (Shopify)" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("acme.myshopify.com");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  expect(
    bodies.some((body) => body.includes('"historyStart":"2025-01-01"')),
  ).toBe(true);
  await expect(page.getByText("Optional tables")).toBeVisible();
  expect(bodies.some((body) => body.includes('"sales":true'))).toBe(true);
  for (const body of bodies) expect(body).not.toContain("e2eShopify");
});

test("connects Microsoft Ads without returning its delegated credential", async ({
  page,
}) => {
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=microsoft_ads");
  const form = addData(page);
  await form
    .getByLabel("Entra application (client) ID")
    .fill("01234567-89ab-cdef-0123-456789abcdef");
  await form.getByLabel("Manager customer ID").fill("101");
  await form.getByLabel("Advertiser account ID").fill("202");
  const secrets = [
    ["Client secret", "msads-fixture-client"],
    ["Refresh token", "msads-fixture-refresh"],
    ["Developer token", "msads-fixture-developer"],
  ] as const;
  for (const [label, value] of secrets)
    await form.getByLabel(label, { exact: true }).fill(value);
  await expect(form).toContainText("A refresh token lasts about 90 days");
  const refresh = form.getByLabel("Refresh token", { exact: true });
  await refresh.fill("msads-expired");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toContainText(
    "get a new refresh token and enter it with the client secret and developer token",
  );
  await refresh.fill("msads-fixture-refresh");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(
    form.getByRole("checkbox", { name: /^campaign_daily\b/ }),
  ).toBeChecked();
  await form.getByRole("button", { name: "Connect and sync" }).click();
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(header(page)).toContainText("Account 202");
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Microsoft Ads" });
  await expect(edit.getByLabel("Advertiser account ID")).toHaveValue("202");
  await expect(edit.getByLabel("Advertiser account ID")).toHaveAttribute(
    "readonly",
    "",
  );
  for (const [label, value] of secrets) {
    await expect(edit.getByLabel(label, { exact: true })).toHaveValue("");
    expect(bodies.join(" ")).not.toContain(value);
  }
});

test("connects Google Ads with an OAuth client, its manager account and its history", async ({
  page,
}) => {
  // Built here, never written whole.
  const secret = ["e2e", "AdsSecret"].join("");
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=google_ads");
  await expect(
    page.getByRole("heading", { level: 1, name: "Google Ads" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("no developer token");
  await expect(guide).toContainText("Explorer access");
  await form.getByRole("radio", { name: "OAuth client" }).click();
  await expect(guide).toContainText("https://www.googleapis.com/auth/adwords");
  await form
    .getByLabel("Client ID", { exact: true })
    .fill("48210-e2e.apps.googleusercontent.com");
  await form.getByLabel("Client secret", { exact: true }).fill(secret);
  const refresh = form.getByLabel("Refresh token", { exact: true });
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await refresh.fill("bad-" + secret);
  await test();
  await expect(form.getByRole("alert")).toContainText(
    "Google rejected the refresh token",
  );
  await refresh.fill(secret);
  const manager = form.getByLabel("Manager account ID (optional)");
  await manager.fill("777-777-7777");
  await test();
  await expect(form.getByRole("alert")).toHaveText(
    "777-777-7777 is not an account this credential is a user of; use the manager account it was added to.",
  );
  await manager.fill("111-111-1111");
  const history = form.getByLabel("First day of history (optional)");
  // The WFE takes 2000-01-01 to today.
  await expect(history).toHaveAttribute("min", "2000-01-01");
  await expect(history).toHaveAttribute(
    "max",
    new Date().toISOString().slice(0, 10),
  );
  await history.fill("2001-01-01");
  await test();
  await expect(
    form
      .getByRole("group", { name: "Google Ads tables to sync" })
      .locator(".table-selection > .selection-row"),
  ).toHaveCount(31);
  await expect(form.getByRole("list", { name: "Warnings" })).toContainText(
    "Google Ads keeps daily data for 37 months",
  );
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Google Ads" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "333-333-3333, 444-444-4444 · through manager 111-111-1111",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByText("2001-01-01", { exact: true })).toBeVisible();

  // Editing it opens on its OAuth client, and a partial grant is refused
  // rather than sent with blank parts.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Google Ads" });
  await expect(edit.getByRole("radio", { name: "OAuth client" })).toBeChecked();
  const clientId = edit.getByLabel("Client ID", { exact: true });
  await expect(clientId).toHaveAttribute(
    "placeholder",
    /^Leave blank to keep OAuth client …8210$/,
  );
  await expect(clientId).not.toHaveAttribute("required");
  await edit.getByLabel("Client secret", { exact: true }).fill(secret);
  await expect(clientId).toHaveAttribute("required");
  await expect(
    edit.getByLabel("Refresh token", { exact: true }),
  ).toHaveAttribute("required");
  await page.keyboard.press("Escape");
  for (const body of bodies) expect(body).not.toContain(secret);
});

test("connects an Amazon seller with a private app's credentials, keeping the pair together", async ({
  page,
}) => {
  // Built here, never written whole.
  const secret = (word: string) => "amzn1.oa2-cs.v1." + word + "0000",
    token = (word: string) => "Atzr|" + word + "IwEBI9f2a";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=amazon_seller");
  const form = addData(page);
  await expect(
    page.getByRole("heading", { level: 1, name: "Amazon Seller Central" }),
  ).toBeVisible();
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("Apps and Services → Develop Apps");
  await expect(guide).toContainText("Finance and Accounting");
  await expect(guide).toContainText("every 180 days");
  await expect(form).toContainText(
    "Enter the client secret and the refresh token together",
  );
  // Another region lists its own marketplaces.
  await form.getByRole("combobox", { name: "Region" }).click();
  await page
    .getByRole("option", { name: "Europe, Middle East, India and Africa" })
    .click();
  await form.getByRole("checkbox", { name: /^Germany/ }).check();
  await form
    .getByLabel("LWA client identifier", { exact: true })
    .fill("amzn1.application-oa2-client.e2e0000");
  const clientSecret = form.getByLabel("LWA client secret", { exact: true }),
    refreshToken = form.getByLabel("Refresh token", { exact: true });
  const test = () =>
    form.getByRole("button", { name: "Test connection" }).click();
  await clientSecret.fill(secret("e2eAmazonSecret"));
  await refreshToken.fill(token("nofinance"));
  await test();
  await expect(form.locator(".dc-unavailable li")).toHaveText([
    /^transactions: the app lacks the Finance and Accounting role/,
    /^financial_event_groups: /,
    /^settlement_lines: /,
  ]);
  const ledger = form.getByRole("checkbox", { name: /^FBA inventory ledger/ });
  await expect(ledger).not.toBeChecked();
  await ledger.check();
  await form.getByLabel("Months of monthly reports (optional)").fill("2");
  await refreshToken.fill(token("nodataE2eAmazonToken"));
  await test();
  await form.getByRole("button", { name: /^Connect and sync/ }).click();

  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "Amazon Seller Central (EU)",
    }),
  ).toBeVisible();
  await expect(header(page)).toContainText("EU · Germany");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  // Amazon cancelled a report: the sync succeeds and says for which days.
  await page.getByText("Some periods not read").click();
  const details = page.getByRole("dialog", { name: "Sync details" });
  await expect(details).toContainText("Periods not read");
  await expect(details).toContainText(
    "fba_returns: Amazon cancelled the report, as it does when it has no data (2026-11-02 to 2026-12-01)",
  );
  for (const body of bodies) {
    expect(body).not.toContain("e2eAmazonSecret");
    expect(body).not.toContain("nodataE2eAmazonToken");
  }
});

test("shows the WFE's reasons for bad credentials and unreachable hosts", async ({
  page,
}) => {
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Stripe");
  await chooseKeyForm(addData(page));
  await addData(page)
    .getByLabel("Restricted API key")
    .fill("pk_test_publishable");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Enter a Stripe secret or restricted key (sk_… or rk_…).",
  );
  await addData(page).getByLabel("Restricted API key").fill("sk_test_badkey42");
  await addData(page).getByRole("button", { name: "Test connection" }).click();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Stripe rejected this key; check it and test again.",
  );
  // No objects were discovered, so there is nothing to connect.
  await expect(
    addData(page).getByRole("button", { name: "Connect and sync" }),
  ).toHaveCount(0);

  // Back to the kinds, from the form's breadcrumbs.
  await page.getByRole("link", { name: "New connector" }).click();
  await pickKind(page, "MySQL");
  const form = addData(page);
  // MySQL can't share one snapshot between connections, so the guide says so.
  await expect(form.locator(".connection-guide")).toContainText(
    "A sync reads each table in its own transaction, so tables can reflect slightly different moments.",
  );
  await form.getByLabel("Host", { exact: true }).fill("10.0.0.12");
  await form.getByLabel("Database", { exact: true }).fill("app");
  await form.getByLabel("Username", { exact: true }).fill("foundry");
  await form.getByLabel("Password", { exact: true }).fill("wrong");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "That host is not on the public internet; Helix can only reach public database hosts.",
  );
  await form.getByLabel("Host", { exact: true }).fill("mysql.example.com");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "Authentication failed; check the username, password and read permissions, then test again.",
  );
  // A database without a certificate Helix can verify: the form says where
  // No TLS is, and with it the test goes through.
  await form.getByLabel("Host", { exact: true }).fill("selfsigned.example.com");
  await form.getByLabel("Password", { exact: true }).fill("secret");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toContainText(
    "TLS verification failed; check the CA certificate and server name, then test again",
  );
  await expect(form.getByRole("alert")).toContainText(
    "choose No TLS, both under Connection options › Encryption",
  );
  await form.locator("summary", { hasText: "Connection options" }).click();
  await choose(form.getByRole("combobox", { name: "Encryption" }), "No TLS");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toHaveCount(0);
});

test("says no data is connected when the first ontology read only documents", async ({
  page,
}) => {
  await signInToNewWorkspace(page);
  await createFirstOntology(page);
  await page.goto("/data");
  const connections = page.getByRole("region", { name: "Connections" });
  await expect(
    connections.getByRole("heading", { name: "No data connected" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("0 connections");
  await expect(header(page)).toContainText("1 document");
  // The kinds to add sit under it, each a link to its form.
  await page
    .getByRole("region", { name: "Add more data sources" })
    .getByRole("link", { name: "Stripe", exact: true })
    .click();
  await expect(page).toHaveURL(/\/data\/new\/stripe$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Stripe" }),
  ).toBeVisible();
  // Its document is on the Documents page, in General.
  await page.goto("/data/documents");
  await expect(
    page
      .getByRole("list", { name: "Document sets" })
      .getByRole("listitem", { name: "General", exact: true }),
  ).toContainText("1 document");
});

// Hosted databases are PostgreSQL and MySQL connections with their
// service's guide: a tile opens the engine's form for it, the host typed
// switches the guide, the hints under the fields say what the service would
// refuse, and an edit keeps the guide in a disclosure.
test("connects a hosted database from its tile, with its service's guide", async ({
  page,
}) => {
  const ca =
    "-----BEGIN CERTIFICATE-----\nMIIDsupabaseRoot2021\n-----END CERTIFICATE-----";
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "Supabase");
  await expect(page).toHaveURL(/\/data\/new\/supabase$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Supabase" }),
  ).toBeVisible();
  const form = addData(page);
  const guide = form.locator(".connection-guide");
  await expect(guide).toContainText("Session pooler");
  await expect(guide).toContainText("allow 192.0.2.10/32, 192.0.2.11/32.");
  // A Supabase project's database is postgres, and its pooler's username
  // carries the project ref.
  await expect(form.getByLabel("Database", { exact: true })).toHaveValue(
    "postgres",
  );
  await expect(form.getByLabel("Username", { exact: true })).toHaveAttribute(
    "placeholder",
    "foundry_readonly.abcdefghijklmnopqrst",
  );
  // No engine to choose: Supabase runs PostgreSQL only.
  await expect(form.getByRole("radiogroup", { name: "Engine" })).toHaveCount(0);
  const hints = form.getByRole("list", { name: "About this host" });
  await form
    .getByLabel("Host", { exact: true })
    .fill("aws-0-us-east-1.pooler.supabase.com");
  await form.getByLabel("Port", { exact: true }).fill("6543");
  await form.getByLabel("Username", { exact: true }).fill("foundry_readonly");
  await form.getByLabel("Password", { exact: true }).fill("secret");
  await expect(hints).toContainText(
    "Port 6543 is Supabase’s transaction pooler",
  );
  await expect(hints).toContainText(
    "On Supabase’s pooler the username is the role, a dot and the project ref: foundry_readonly.<project-ref>.",
  );
  await expect(hints).toContainText("Supabase signs its certificates");
  // The test can only say it couldn't connect; the hint says why.
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "Could not connect; check the host, port and connection settings, then test again.",
  );
  await form.getByLabel("Port", { exact: true }).fill("5432");
  await form
    .getByLabel("Username", { exact: true })
    .fill("foundry_readonly.abcdefghijklmnopqrst");
  await expect(hints.getByRole("listitem")).toHaveCount(1);
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toContainText(
    "TLS verification failed",
  );
  // Its CA, pasted, verifies it.
  await form.locator("summary", { hasText: "Connection options" }).click();
  await form.getByLabel("CA certificate (optional)").fill(ca);
  await expect(hints).toHaveCount(0);
  await expect(form.getByLabel("Connection name (optional)")).toHaveAttribute(
    "placeholder",
    "postgres (Supabase)",
  );
  await form.getByRole("button", { name: "Test connection" }).click();
  await form
    .getByRole("button", { name: "Connect and sync every table" })
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "postgres (Supabase)" }),
  ).toBeVisible();

  // Editing it, its guide is a disclosure and its hints still show.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", {
    name: "Edit postgres (Supabase)",
  });
  await expect(edit.locator(".connection-guide")).toBeHidden();
  await edit.locator("summary", { hasText: "How to connect Supabase" }).click();
  await expect(edit.locator(".connection-guide")).toContainText(
    "Session pooler",
  );
  await edit.getByLabel("Username", { exact: true }).fill("foundry_readonly");
  await expect(
    edit.getByRole("list", { name: "About this host" }),
  ).toContainText("foundry_readonly.<project-ref>");
  // Another service's host changes the guide, still open.
  await edit
    .getByLabel("Host", { exact: true })
    .fill("ep-cool-darkness-123456-pooler.us-east-2.aws.neon.tech");
  await expect(
    edit.locator("summary", { hasText: "How to connect Neon" }),
  ).toBeVisible();
  await expect(edit.locator(".connection-guide")).toContainText(
    "Connection pooling",
  );
  await expect(
    edit.getByRole("list", { name: "About this host" }),
  ).toContainText("remove -pooler from the host");
  await page.keyboard.press("Escape");

  // The tile counts the connection; RDS offers both engines, its guide
  // following the one chosen.
  await openPicker(page);
  await expect(
    addData(page).getByRole("link", { name: "Supabase", exact: true }),
  ).toHaveAccessibleDescription(/Connected$/);
  await pickKind(page, "Amazon RDS and Aurora");
  await expect(
    page.getByRole("heading", { level: 1, name: "Amazon RDS and Aurora" }),
  ).toBeVisible();
  const rds = addData(page);
  const engine = rds.getByRole("radiogroup", { name: "Engine" });
  await expect(engine.getByRole("radio", { name: "PostgreSQL" })).toBeChecked();
  await expect(rds.locator(".connection-guide")).toContainText(
    "Type PostgreSQL and Source Custom",
  );
  await engine.getByRole("radio", { name: "MySQL" }).click();
  await expect(rds.locator(".connection-guide")).toContainText(
    "Type MYSQL/Aurora and Source Custom",
  );
  // A host in eu-west-2 links that region's CA bundle, which a test needs.
  await rds
    .getByLabel("Host", { exact: true })
    .fill("app.cluster-ro-c7tj4example.eu-west-2.rds.amazonaws.com");
  await expect(
    rds.getByRole("link", { name: "your region’s RDS CA bundle" }),
  ).toHaveAttribute(
    "href",
    "https://truststore.pki.rds.amazonaws.com/eu-west-2/eu-west-2-bundle.pem",
  );
  await rds.getByLabel("Database", { exact: true }).fill("shop");
  await rds.getByLabel("Username", { exact: true }).fill("foundry");
  await rds.getByLabel("Password", { exact: true }).fill("secret");
  await rds.getByRole("button", { name: "Test connection" }).click();
  await expect(rds.getByRole("alert")).toContainText("TLS verification failed");
  // A Supabase host on the MySQL form asks for PostgreSQL.
  await rds
    .getByLabel("Host", { exact: true })
    .fill("db.abcdefghijklmnopqrst.supabase.co");
  await expect(
    rds.getByRole("list", { name: "About this host" }),
  ).toContainText(
    "This is Supabase, which runs PostgreSQL: connect it as PostgreSQL.",
  );

  // A link opens a service's form, as add=<kind> does a kind's.
  await page.goto("/data?add=neon");
  await expect(
    page.getByRole("heading", { level: 1, name: "Neon" }),
  ).toBeVisible();
  await expect(addData(page).locator(".connection-guide")).toContainText(
    "turn Connection pooling off",
  );
});

test("offers databases once the workspace upgrades to Foundry Pro", async ({
  page,
}) => {
  await signInToNewWorkspace(page);
  // Set up here, past its company, opens the sources, where nothing is
  // connected yet.
  await startFirstOntology(page);
  await expect(
    page.getByRole("heading", { name: "No connectors yet" }),
  ).toBeVisible();
  await openOnboardingPicker(page);
  const postgres = addData(page).getByRole("button", {
    name: "PostgreSQL",
    exact: true,
  });
  await expect(postgres).toHaveAccessibleDescription(/Needs Foundry Pro/);
  await expect(
    addData(page).getByRole("button", { name: "Amazon S3", exact: true }),
  ).toHaveAccessibleDescription(/Needs Foundry Pro/);
  // A hosted database's tile is gated as its engine is.
  await expect(
    addData(page).getByRole("button", { name: "Supabase", exact: true }),
  ).toHaveAccessibleDescription(/Needs Foundry Pro/);
  await postgres.click();
  const gate = addData(page).getByRole("note");
  await expect(gate).toContainText("PostgreSQL connections need Foundry Pro");
  await expect(gate).toContainText(
    "Pro adds database, warehouse and storage connections to Globex",
  );
  await expect(
    gate.getByRole("link", { name: "Upgrade to Pro" }),
  ).toHaveAttribute("href", "/settings/billing");

  // The WFE holds the gate whatever the page shows.
  const ws = (await (await page.request.get("/papi/v1/workspaces")).json())
    .workspaces[0].id;
  const refused = await page.request.post(
    `/papi/v1/workspaces/${ws}/foundry/connectors`,
    {
      data: {
        name: "Shop",
        config: {
          postgres: {
            host: "db.example.com",
            database: "shop",
            user: "ro",
            password: "pw",
          },
        },
      },
      headers: {
        origin: new URL(page.url()).origin,
        "x-helix-csrf": await csrfToken(page),
      },
    },
  );
  expect(refused.status()).toBe(400);
  expect(await refused.json()).toMatchObject({
    message: "PostgreSQL connectors need Foundry Pro",
    details: [expect.objectContaining({ reason: "FOUNDRY_PRO_REQUIRED" })],
  });

  // The gate leads to Settings › Plan; after checkout, Data offers databases.
  await gate.getByRole("link", { name: "Upgrade to Pro" }).click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await page.getByRole("button", { name: "Upgrade", exact: true }).click();
  await page
    .getByRole("dialog", { name: "Upgrade Foundry" })
    .getByRole("button", { name: "Upgrade to Pro" })
    .click();
  await page.getByRole("button", { name: "Pay and subscribe" }).click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active");
  // The wizard carries on where it was, now offering databases.
  await openOnboardingPicker(page);
  await expect(
    addData(page).getByRole("button", { name: "PostgreSQL", exact: true }),
  ).not.toHaveAccessibleDescription(/Needs Foundry Pro/);
  await pickKind(page, "PostgreSQL");
  await expect(addData(page).getByRole("note")).toHaveCount(0);
  await expect(addData(page).getByLabel("Host", { exact: true })).toBeVisible();
  await addData(page).getByRole("button", { name: "All connectors" }).click();
  await pickKind(page, "Amazon S3");
  await expect(addData(page).getByRole("note")).toHaveCount(0);
  await expect(addData(page).getByLabel("Bucket")).toBeVisible();
});

test("offers databases on Foundry Max, as on Pro", async ({ page }) => {
  await mock.configure({ checkoutCardOnFile: true });
  await signInToNewWorkspace(page);
  await page.goto("/settings/billing");
  await page.getByRole("button", { name: "Upgrade", exact: true }).click();
  const upgrade = page.getByRole("dialog", { name: "Upgrade Foundry" });
  await upgrade.getByRole("radio", { name: "Max" }).check();
  await upgrade.getByRole("button", { name: "Upgrade to Max" }).click();
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Active", { timeout: 15_000 });

  await startFirstOntology(page);
  await openOnboardingPicker(page);
  for (const name of ["PostgreSQL", "MySQL", "Amazon S3"])
    await expect(
      addData(page).getByRole("button", { name, exact: true }),
    ).not.toHaveAccessibleDescription(/Needs Foundry Pro/);
  await pickKind(page, "PostgreSQL");
  await expect(addData(page).getByRole("note")).toHaveCount(0);
  await expect(addData(page).getByLabel("Host", { exact: true })).toBeVisible();
});

test("turns on change data capture on Foundry Max, PlanetScale's through its change stream", async ({
  page,
}) => {
  await signIn(page);
  const fill = async () => {
    await openPicker(page);
    await pickKind(page, "MySQL");
    const form = addData(page);
    await form
      .getByLabel("Host", { exact: true })
      .fill("aws.connect.psdb.cloud");
    await form.getByLabel("Database", { exact: true }).fill("shop");
    await form.getByLabel("Username", { exact: true }).fill("foundry_ro");
    await form.getByLabel("Password", { exact: true }).fill("pscale_pw_e2e");
    await form.locator("summary", { hasText: "Connection options" }).click();
    return form;
  };

  // Acme is on Pro: CDC is Max's, so the choice is off with the way to Max.
  let form = await fill();
  const cdc = form.getByRole("checkbox", { name: /Change data capture/ });
  await expect(cdc).toBeDisabled();
  await expect(form.getByRole("note")).toContainText(
    "Change data capture needs Foundry Max",
  );
  await expect(
    form.getByRole("link", { name: "Upgrade to Max" }),
  ).toHaveAttribute("href", "/settings/billing");

  await page.goto("/settings/billing");
  await page.getByRole("button", { name: "Switch to Max" }).click();
  await page
    .getByRole("dialog", { name: "Switch to Foundry Max?" })
    .getByRole("button", { name: "Switch to Max" })
    .click();
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Active", { timeout: 15_000 });

  // On Max, a PlanetScale host follows its change stream with nothing to set up.
  form = await fill();
  await expect(cdc).toBeEnabled();
  await expect(form.getByRole("note")).toHaveCount(0);
  await expect(cdc).toHaveAccessibleName(/PlanetScale’s change stream/);
  await cdc.check();
  await form.getByRole("button", { name: "Test connection" }).click();
  await form
    .getByRole("button", { name: /^Connect and sync every table/ })
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "shop" }),
  ).toBeVisible();
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const line = header(page).getByText("Change data capture", { exact: true });
  await expect(line).toHaveAttribute(
    "title",
    /^Reading from shop\/-@MySQL56\//,
  );

  // The setting comes back on an edit.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  await addData(page)
    .locator("summary", { hasText: "Connection options" })
    .click();
  await expect(
    addData(page).getByRole("checkbox", { name: /Change data capture/ }),
  ).toBeChecked();
  await page.keyboard.press("Escape");

  // Back on Pro, the stored setting can still be turned off, and a save that
  // keeps it meets the Max gate, not Pro's.
  const connection = page.url();
  await page.goto("/settings/billing");
  await page.getByRole("button", { name: "Switch to Pro" }).click();
  await page
    .getByRole("dialog", { name: "Switch to Foundry Pro?" })
    .getByRole("button", { name: "Switch to Pro" })
    .click();
  await expect(
    page.getByRole("heading", { name: /Foundry Pro/ }),
  ).toContainText("Active", { timeout: 15_000 });
  await page.goto(connection);
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  form = addData(page);
  await form.locator("summary", { hasText: "Connection options" }).click();
  await expect(cdc).toBeChecked();
  await expect(cdc).toBeEnabled();
  await form.getByLabel("Password", { exact: true }).fill("pscale_pw_e2e");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("note").last()).toContainText(
    "Change data capture needs Foundry Max",
  );
  await expect(form).not.toContainText("MySQL connections need Foundry Pro");
});

test("gates a database connection's syncs once the workspace leaves Pro", async ({
  page,
}) => {
  // The mock's Pro ends only at a period end, so the catalog says it has.
  await page.route("**/foundry/connector-kinds", (route) =>
    route.fulfill({
      json: {
        kinds: [
          { kind: "stripe", requiresPro: false, available: true },
          { kind: "postgres", requiresPro: true, available: false },
        ],
      },
    }),
  );
  await signIn(page);
  await page.goto("/data/connections/conn_acme_shop");
  const gate = page.getByRole("note");
  await expect(gate).toContainText("PostgreSQL connections need Foundry Pro");
  await expect(
    gate.getByRole("link", { name: "Upgrade to Pro" }),
  ).toHaveAttribute("href", "/settings/billing");
  await expect(page.getByRole("button", { name: "Sync now" })).toBeDisabled();
  // A Stripe connection is in every plan.
  await page.goto("/data/connections/conn_acme_stripe");
  await expect(
    page.getByRole("heading", { level: 1, name: "Stripe" }),
  ).toBeVisible();
  await expect(page.getByRole("note")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Sync now" })).toBeEnabled();
});

test("cancels a live sync, and the connection syncs again", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data/connections/conn_acme_stripe");
  await header(page).getByRole("button", { name: "Sync now" }).click();
  await expect(
    header(page).getByRole("button", { name: "Syncing…" }),
  ).toBeDisabled();
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Cancel sync" }).click();
  // The confirm says what stops and what it keeps.
  const confirm = page.getByRole("dialog", { name: "Cancel this sync?" });
  await expect(
    confirm.getByText("Tables it has already read keep their new data"),
  ).toBeVisible();
  await confirm.getByRole("button", { name: "Keep syncing" }).click();
  await expect(confirm).toHaveCount(0);
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Cancel sync" }).click();
  await confirm.getByRole("button", { name: "Cancel sync" }).click();
  await expect(page.getByText("Sync cancelled")).toBeVisible();
  await expect(
    header(page).getByText("Cancelled", { exact: true }),
  ).toBeVisible();
  // Past the time it would have taken, it stays cancelled, and nothing live
  // is left to cancel.
  await page.waitForTimeout(3000);
  await expect(
    header(page).getByText("Cancelled", { exact: true }),
  ).toBeVisible();
  // Its row, and its details, say the tables it finished keep their data.
  const row = page
    .getByRole("grid", { name: "Recent syncs" })
    .getByRole("row")
    .filter({ hasText: "Tables it finished keep their new data" });
  await expect(row).toHaveCount(1);
  await row.click();
  const details = page.getByRole("dialog", { name: "Sync details" });
  await expect(
    details.getByText("Tables it finished keep their new data."),
  ).toBeVisible();
  await details
    .getByRole("button", { name: "Close" })
    .filter({ hasText: "Close" })
    .click();
  await expect(details).toHaveCount(0);
  await page.getByRole("button", { name: "Connection actions" }).click();
  await expect(page.getByRole("menuitem", { name: "Cancel sync" })).toHaveCount(
    0,
  );
  await page.keyboard.press("Escape");
  await header(page).getByRole("button", { name: "Sync now" }).click();
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
});

test("closes Cancel sync's confirm once its sync ends, cancelling nothing", async ({
  page,
}) => {
  const cancels: string[] = [];
  page.on("request", (r) => {
    if (r.url().endsWith(":cancel")) cancels.push(r.url());
  });
  await signIn(page);
  await page.goto("/data/connections/conn_acme_stripe");
  await header(page).getByRole("button", { name: "Sync now" }).click();
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Cancel sync" }).click();
  const confirm = page.getByRole("dialog", { name: "Cancel this sync?" });
  await expect(confirm).toBeVisible();
  // The mock's sync ends while the owner reads: there is nothing left to
  // cancel, so the confirm goes, sends nothing and says nothing was.
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(confirm).toHaveCount(0);
  await expect(page.getByText("Sync cancelled")).toHaveCount(0);
  expect(cancels).toEqual([]);
});

test("shows a failed sync, refuses a second live sync and deletes the connection", async ({
  page,
}) => {
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "PostHog");
  const form = addData(page);
  await chooseKeyForm(form);
  await form.getByLabel("Personal API key").fill("phx_e2eKey123");
  await form.getByLabel("Event history (days)").fill("120");
  await form.getByRole("button", { name: "Test connection" }).click();
  // The test pinned the key's only project.
  await expect(form.getByLabel("Project ID (optional)")).toHaveValue("12345");
  await expect(form).toContainText("PostHog tables to sync");
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "PostHog" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("US Cloud · project 12345");
  // A table over the row limit fails alone: the other tables sync, the
  // sync fails naming it, and automatic syncs go on.
  const failed = page
    .getByRole("alert")
    .filter({ hasText: "The last sync failed" });
  await expect(failed).toContainText(
    "table events has more than 2,000,000 rows, the most one table may hold; the other tables synced",
    SYNCED,
  );
  await expect(header(page).getByText("Failed", { exact: true })).toBeVisible();
  await expect(
    failed.getByRole("button", { name: "Edit connection" }),
  ).toBeVisible();
  await expect(failed.getByRole("button", { name: "Sync now" })).toBeVisible();
  await expect(
    page.getByRole("alert").filter({
      hasText: "Automatic syncs are paused until this is fixed",
    }),
  ).toHaveCount(0);

  // Not paused, Sync now stays in the header; while it runs, a second sync
  // and deleting are refused.
  await header(page).getByRole("button", { name: "Sync now" }).click();
  await expect(page.getByRole("button", { name: "Syncing…" })).toBeDisabled();
  const id = new URL(page.url()).pathname.split("/").pop()!;
  const again = await page.request.post(
    `/papi/v1/workspaces/ws_acme/foundry/connectors/${id}:sync`,
    {
      data: {},
      headers: {
        origin: new URL(page.url()).origin,
        "x-helix-csrf": await csrfToken(page),
      },
    },
  );
  expect(again.status()).toBe(409);
  expect((await again.json()).message).toBe(
    "a sync of this connector is already queued or running",
  );
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Delete connection" }).click();
  await page
    .getByRole("dialog", { name: "Delete “PostHog”?" })
    .getByRole("button", { name: "Delete connection" })
    .click();
  await expect(
    page.locator(".hf-toast.is-error").filter({
      hasText:
        "A sync of this connector is queued or running; delete it once the sync ends.",
    }),
  ).toBeVisible();
  await page
    .getByRole("dialog", { name: "Delete “PostHog”?" })
    .getByRole("button", { name: "Cancel" })
    .click();

  // Once it has ended, failed again, the connection deletes and leaves the
  // Data page.
  await expect(header(page).getByText("Failed", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("grid", { name: "Recent syncs" }).getByRole("row"),
  ).toHaveCount(3);
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Delete connection" }).click();
  await page
    .getByRole("dialog", { name: "Delete “PostHog”?" })
    .getByRole("button", { name: "Delete connection" })
    .click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection deleted" }),
  ).toBeVisible();
  await expect(row(page, "PostHog")).toHaveCount(0);
  await expect(row(page, "Stripe")).toBeVisible();
});

test("warns of a table past the row limit, syncs the rest and edits it out", async ({
  page,
}) => {
  await signIn(page);
  await openPicker(page);
  await pickKind(page, "PostgreSQL");
  const form = addData(page);
  await form.getByLabel("Host", { exact: true }).fill("db.example.com");
  await form.getByLabel("Database", { exact: true }).fill("bigshop");
  await form.getByLabel("Username", { exact: true }).fill("foundry");
  await form.getByLabel("Password", { exact: true }).fill("secret");
  await form.getByRole("button", { name: "Test connection" }).click();
  // The database's own estimates, and the table past the limit.
  await expect(form).toContainText(
    "About 3.1M rows, over the 2,000,000 limit. A sync that includes it fails.",
  );
  await expect(form).toContainText("about 412 rows");
  // A hint: Connect stays open.
  await form.getByRole("button", { name: /^Connect and sync/ }).click();
  // Named after its database; wait for its page, since /data's own heading
  // shows until the link opens it.
  const name = "bigshop";
  await expect(
    page.getByRole("heading", { level: 1, name, exact: true }),
  ).toBeVisible();

  // Its sync fails orders alone: the other tables sync, and automatic
  // syncs go on rather than pausing.
  const failed = page
    .getByRole("alert")
    .filter({ hasText: "The last sync failed" });
  await expect(failed).toContainText(
    "table orders has more than 2,000,000 rows, the most one table may hold; the other tables synced",
    SYNCED,
  );
  await expect(header(page).getByText("Failed", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("alert").filter({
      hasText: "Automatic syncs are paused until this is fixed",
    }),
  ).toHaveCount(0);

  // The fix: leave orders out.
  await failed.getByRole("button", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: `Edit ${name}` });
  // Choosing tables takes a test, which takes the password.
  await edit.getByLabel("Password", { exact: true }).fill("secret");
  await edit.getByRole("button", { name: "Test connection" }).click();
  await edit.getByRole("button", { name: "Clear" }).click();
  await edit.getByRole("checkbox", { name: /^accounts/ }).check();
  await edit.getByRole("checkbox", { name: /^users/ }).check();
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();

  // Leaving orders out syncs the rest cleanly.
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(failed).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Sync now" })).toBeEnabled();
  await page.goto("/data/databases");
  await expect(row(page, name)).toContainText("Synced");
});

test("pauses a connection whose key the provider rejects until a new key is saved", async ({
  page,
}) => {
  await signIn(page);
  await mock.configure({ rejectStoredKeys: true });
  await page.goto("/data/connections/conn_acme_stripe");
  await page.getByRole("button", { name: "Sync now" }).click();
  // The key's own refusal comes back every time: paused, not retried daily.
  await expect(
    page.getByRole("alert").filter({
      hasText: "Automatic syncs are paused until this is fixed",
    }),
  ).toContainText("Stripe rejected this key; check it and test again.", SYNCED);
  await expect(header(page).getByText("Paused", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Sync now" })).toHaveCount(0);

  // Edit connection opens on the key; a new one resumes it.
  await page.getByRole("button", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Stripe" });
  const key = edit.getByLabel("Restricted API key");
  await expect(key).toBeFocused();
  await mock.configure({ rejectStoredKeys: false });
  await key.fill("rk_test_51E2eAnotherKeyQ7r2");
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();
  await expect(
    page.getByRole("alert").filter({
      hasText: "Automatic syncs are paused until this is fixed",
    }),
  ).toHaveCount(0);
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(page.getByRole("button", { name: "Sync now" })).toBeEnabled();
});

test("edits a connection and keeps its stored credential", async ({ page }) => {
  await signIn(page);
  await page.goto("/data");
  await connections(page).getByRole("link", { name: "Shop database" }).click();
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const form = page.getByRole("dialog", { name: "Edit Shop database" });
  await expect(form.getByLabel("Password", { exact: true })).toHaveValue("");
  await expect(form.getByLabel("Password", { exact: true })).toHaveAttribute(
    "placeholder",
    "Leave blank to keep the stored password",
  );
  await form.getByLabel("Connection name").fill("Shop (primary)");
  await form.getByLabel("Database", { exact: true }).fill("shop_replica");
  await form.getByRole("button", { name: "Save changes" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Shop (primary)" }),
  ).toBeVisible();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();
  // New settings point elsewhere, so the WFE queued a sync of them, which
  // the stored password still opens.
  await expect(header(page)).toContainText(
    "db.acme.example.com:5432/shop_replica",
  );
  await expect(
    page.getByRole("grid", { name: "Recent syncs" }).getByRole("row"),
  ).toHaveCount(3, SYNCED);
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  expect((await mock.stats()).requests).toContain(
    "PATCH /v1/workspaces/ws_acme/foundry/connectors/conn_acme_shop 200",
  );
});

test("finds connections and tables, and keeps Data routes on the allowlist", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data");
  const search = page.getByRole("searchbox", { name: "Search connections" });
  // A table's name finds its connection; a kind's name its connections; a
  // name that matches nothing says so.
  await search.fill("order_it");
  await expect(connections(page).getByRole("link")).toHaveText([
    "Shop database",
  ]);
  await search.fill("stripe");
  await expect(connections(page).getByRole("link")).toHaveText(["Stripe"]);
  await search.fill("zzz");
  await expect(
    page.getByRole("heading", { name: "No connection matches “zzz”" }),
  ).toBeVisible();
  // The empty state's Clear search (the field's own is its × button).
  await page
    .getByRole("button", { name: "Clear search" })
    .filter({ hasText: "Clear search" })
    .click();
  await expect(connections(page).getByRole("link")).toHaveText([
    "Stripe",
    "Shop database",
  ]);

  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("balance_trans");
  await expect(palette.getByText("balance_transactions")).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("heading", { level: 1, name: "balance_transactions" }),
  ).toBeVisible();

  const origin = new URL(page.url()).origin;
  const put = await page.request.put(
    "/papi/v1/workspaces/ws_acme/foundry/connectors/conn_acme_shop",
    { headers: { origin }, data: {} },
  );
  expect(put.status()).toBe(405);
  expect(put.headers()["allow"]).toBe("DELETE, GET, PATCH");
  const nested = await page.request.get(
    "/papi/v1/workspaces/ws_acme/foundry/connectors/conn_acme_shop/secret",
  );
  expect(nested.status()).toBe(404);
  expect((await mock.stats()).requests.join("\n")).not.toMatch(/PUT|secret/);
});

test("lists connections by category, with the kinds to add under them", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data");
  await addBillingReplica(page);
  await page.reload();
  // The panel lists the section's pages with how many each holds, and
  // marks the page open.
  const nav = explorer(page).getByRole("navigation", {
    name: "Connectors pages",
  });
  const entry = (name: string) => nav.getByRole("link", { name });
  await expect(nav.getByRole("link")).toHaveText([
    "All connectors3",
    "Databases2",
    "Applications1",
    "Slack0",
    "Documents0",
  ]);
  await expect(entry("All connectors")).toHaveAttribute("aria-current", "page");
  await expect(header(page)).toContainText("3 connections");
  // Created without a sync: not synced yet.
  await expect(row(page, "Billing replica")).toContainText("Not synced");
  await expect(row(page, "Shop database")).toContainText("PostgreSQL");

  // Databases: its connections, and only its kinds to add.
  await entry("Databases").click();
  await expect(page).toHaveURL(/\/data\/databases$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Databases" }),
  ).toBeVisible();
  await expect(entry("Databases")).toHaveAttribute("aria-current", "page");
  await expect(connections(page).getByRole("link")).toHaveText([
    "Shop database",
    "Billing replica",
  ]);
  const tiles = page
    .getByRole("region", { name: "Add more data sources" })
    .getByRole("list")
    .getByRole("link");
  await expect(tiles).toHaveText([
    "Snowflake",
    "SQL Server",
    "Oracle",
    "SAP HANA",
    "Databricks",
    "Power BI",
    "SharePoint Server",
    "PostgreSQL2 connected",
    "MySQL",
    "MongoDB",
    "BigQuery",
    "Amazon Redshift",
    "ClickHouse",
    "Convex",
    "Supabase",
    "Neon",
    "Amazon RDS and Aurora",
    "Google Cloud SQL",
    "Azure Database",
    "PlanetScale",
    "Amazon S3",
  ]);
  // A connection's page marks its category.
  await connections(page)
    .getByRole("link", { name: "Billing replica" })
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Billing replica" }),
  ).toBeVisible();
  await expect(entry("Databases")).toHaveAttribute("aria-current", "true");

  // Applications: the apps and API sources, enterprise first.
  await entry("Applications").click();
  await expect(connections(page).getByRole("link")).toHaveText(["Stripe"]);
  await expect(tiles.first()).toHaveAccessibleName("Salesforce");
  // Clay, the last app (where the build offers it, as the mock's does), then
  // the API source.
  await expect(tiles.nth(-2)).toHaveAccessibleName("Clay");
  await expect(tiles.last()).toHaveAccessibleName("API source");
  await tiles.filter({ hasText: "Linear" }).click();
  await expect(page).toHaveURL(/\/data\/new\/linear$/);
  await expect(entry("Applications")).toHaveAttribute("aria-current", "true");
});

test("finds a connector to add, and requests one Foundry lacks", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data/new");
  const groups = page.locator(".dc-picker-group h2");
  await expect(groups).toHaveText([
    "Enterprise",
    "Databases",
    "Applications",
    "From your app or agent",
  ]);
  const search = page.getByRole("searchbox", { name: "Search connectors" });
  await expect(search).toBeFocused();
  // By name or by what it reads.
  await search.fill("jira");
  await expect(page.locator(".dc-picker").getByRole("link")).toHaveText([
    /^Atlassian/,
  ]);
  await search.fill("crm");
  const found = page.locator(".dc-picker").getByRole("link");
  await expect(found).toHaveText([/^Salesforce/, /^Attio/, /^HubSpot/]);
  await search.fill("zendesk");
  await expect(
    page.getByRole("heading", { name: "No connector matches “zendesk”" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Request a connector" }).click();
  await expect(
    page.getByRole("dialog", { name: "Request a connector" }),
  ).toBeVisible();

  // A member sees the kinds, and is told who adds them.
  await page.context().clearCookies();
  await signIn(page, "alan@example.com");
  await page.goto("/data");
  await expect(page.getByRole("link", { name: "New connector" })).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("region", { name: "Add more data sources" }),
  ).toHaveCount(0);
  await page.goto("/data/new/stripe");
  await expect(
    page.getByRole("heading", { name: "An owner or admin adds data" }),
  ).toBeVisible();
});

test("keeps a loaded page when a refresh fails, and says what failed", async ({
  page,
}) => {
  const stripe =
    "**/papi/v1/workspaces/ws_acme/foundry/connectors/conn_acme_stripe";
  const down = (route: { fulfill: (r: object) => Promise<void> }) =>
    route.fulfill({
      status: 503,
      contentType: "application/json",
      body: JSON.stringify({ code: 14, message: "upstream connect error" }),
    });
  await signIn(page);
  await page.goto("/data/connections/conn_acme_stripe");
  await expect(
    header(page).getByRole("heading", { name: "Stripe" }),
  ).toBeVisible();

  // Its next refetch fails: the page stays, with a note and Retry.
  await page.route(stripe, down);
  await page
    .getByRole("link", { name: "Connectors", exact: true })
    .first()
    .click();
  await expect(
    page.getByRole("grid", { name: "Connections" }).getByText("Shop database"),
  ).toBeVisible();
  await page.waitForTimeout(5500);
  await page
    .getByRole("link", { name: /Stripe/ })
    .first()
    .click();
  const note = page
    .getByRole("status")
    .filter({ hasText: "Couldn’t refresh." });
  await expect(note).toBeVisible({ timeout: 10_000 });
  await expect(
    header(page).getByRole("heading", { name: "Stripe" }),
  ).toBeVisible();
  await page.unroute(stripe);
  await note.getByRole("button", { name: "Retry" }).click();
  await expect(note).toHaveCount(0);

  // Never loaded: an error that is not a 404 offers Retry, not "gone".
  await page.route(stripe, down);
  await page.goto("/data/connections/conn_acme_stripe");
  await expect(page.getByText("Couldn’t load this connection")).toBeVisible({
    timeout: 10_000,
  });
  await page.unroute(stripe);
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(
    header(page).getByRole("heading", { name: "Stripe" }),
  ).toBeVisible();

  // A 404 is a connection that no longer exists.
  await page.goto("/data/connections/conn_gone");
  await expect(
    page.getByText("This connection no longer exists"),
  ).toBeVisible();
});

// ---------------------------------------------------------------- Amazon S3

async function openS3(page: Page) {
  await openPicker(page);
  await pickKind(page, "Amazon S3");
  await expect(
    page.getByRole("heading", { level: 1, name: "Amazon S3" }),
  ).toBeVisible();
}
const ROLE = "arn:aws:iam::123456789012:role/helix-foundry";
// A secret in a response would show as a non-empty secretAccessKey.
const SECRET_FIELD = /"secretAccessKey":"[^"]/;

test("connects Amazon S3 with an IAM role, syncs the chosen tables and opens one", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const bodies = recordResponses(page);
  await signIn(page);
  await openS3(page);
  const form = addData(page);
  await expect(form.locator(".connection-guide")).toContainText(
    "must require that ID",
  );
  await expect(
    form.getByRole("radio", { name: "IAM role (recommended)" }),
  ).toBeChecked();
  // The workspace's external ID, read-only and copyable.
  const externalId = form.getByLabel("External ID", { exact: true });
  await expect(externalId).toHaveValue("helix-foundry-ws_acme");
  await expect(externalId).toHaveAttribute("readonly", "");
  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  await form.getByRole("button", { name: "Copy external ID" }).click();
  await expect.poll(clipboard).toBe("helix-foundry-ws_acme");
  // The trust policy names Helix's principal and requires the ID.
  const trust = form
    .getByRole("figure", { name: "trust policy" })
    .locator("pre");
  expect(JSON.parse((await trust.textContent())!)).toEqual({
    Version: "2012-10-17",
    Statement: [
      {
        Effect: "Allow",
        Principal: {
          AWS: "arn:aws:iam::000000000000:role/helix-mock-foundry-connector",
        },
        Action: ["sts:AssumeRole", "sts:TagSession"],
        Condition: {
          StringEquals: { "sts:ExternalId": "helix-foundry-ws_acme" },
        },
      },
    ],
  });
  await form.getByRole("button", { name: "Copy trust policy" }).click();
  await expect.poll(clipboard).toBe(await trust.textContent());
  // The button says so in place.
  await expect(
    form.getByRole("button", { name: "Copy trust policy" }),
  ).toHaveAttribute("data-copied", "");

  // A pasted s3:// URI fills bucket and folder, and the permissions follow.
  const permissions = form.getByRole("figure", {
    name: "permissions policy",
  });
  await expect(permissions).toContainText("arn:aws:s3:::your-bucket/*");
  await page.evaluate(() =>
    navigator.clipboard.writeText("s3://acme-exports/e2e/"),
  );
  await form.getByLabel("Bucket").focus();
  await page.keyboard.press("ControlOrMeta+V");
  await expect(form.getByLabel("Bucket")).toHaveValue("acme-exports");
  await expect(form.getByLabel("Folder (optional)")).toHaveValue("e2e/");
  await expect(permissions).toContainText("arn:aws:s3:::acme-exports/e2e/*");
  await expect(permissions).toContainText('"e2e/*"');
  await form.getByLabel("Role ARN").fill(ROLE);
  await form.getByRole("button", { name: "Test connection" }).click();

  // The test found the region and the folder's tables.
  await expect(form.getByText("The bucket is in eu-west-2.")).toBeVisible();
  const orders = form.getByRole("group", { name: "orders" });
  await expect(orders).toContainText("PARQUET");
  await expect(orders).toContainText(
    "2 files · 1.2 GB · 8 columns · No primary key",
  );
  await expect(form.getByRole("group", { name: "customers" })).toContainText(
    "1 file · 84 KB · 5 columns · Key id",
  );
  await expect(form.getByRole("status")).toHaveText(
    "Selected 1.2 GB of 20 GB.",
  );
  await expect(form).toContainText("notes.xlsx: unsupported file type");
  await form.getByRole("button", { name: "Clear" }).click();
  await expect(form.getByRole("status")).toHaveText("Selected 0 B of 20 GB.");
  for (const name of ["customers", "events", "orders"])
    await form.getByRole("checkbox", { name: new RegExp(`^${name}`) }).check();
  await form.getByRole("button", { name: "Connect and sync 3 tables" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "acme-exports/e2e" }),
  ).toBeVisible();
  await expect(header(page)).toContainText(
    "Amazon S3 · s3://acme-exports/e2e/",
  );
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  const details = page.locator(".hf-kv");
  for (const text of [
    "IAM role",
    "eu-west-2",
    ROLE,
    "customers, events, orders",
  ])
    await expect(details).toContainText(text);
  const tables = page.getByRole("list", { name: "Synced tables" });
  await expect(tables.getByRole("listitem")).toHaveCount(3);
  // The sync measured orders' key, which the test could not.
  const synced = tables.getByRole("link", { name: /^orders/ });
  await expect(synced).toContainText("24,310 rows · 8 columns");
  await expect(synced).toContainText("Key id");
  await synced.click();
  const columns = page.getByRole("grid", { name: "Columns" });
  await expect(columns.getByRole("row", { name: /placed_at/ })).toContainText(
    "timestamptz",
  );
  await expect(columns.getByRole("row", { name: /shipping/ })).toContainText(
    "json · nullable",
  );
  await expect(
    page.getByText("Column types are inferred from the files."),
  ).toBeVisible();
  await expect(page.getByText("is an API source")).toHaveCount(0);

  const calls = (await mock.stats()).requests.join("\n");
  expect(calls).toMatch(
    /POST \/v1\/workspaces\/ws_acme\/foundry\/connectors:test 200/,
  );
  expect(calls).toMatch(
    /POST \/v1\/workspaces\/ws_acme\/foundry\/connectors\/conn_\w+:sync 200/,
  );
  for (const body of bodies) expect(body).not.toMatch(SECRET_FIELD);
});

test("drops an S3 test's result when the settings change while it runs", async ({
  page,
}) => {
  // The first test is held until the folder has been changed.
  let release = () => {};
  const held = new Promise<void>((r) => (release = r));
  await page.route(
    "**/foundry/connectors:test",
    async (route) => {
      const response = await route.fetch();
      await held;
      await route.fulfill({ response });
    },
    { times: 1 },
  );
  await signIn(page);
  await openS3(page);
  const form = addData(page);
  await form.getByLabel("Bucket").fill("acme-exports");
  await form.getByLabel("Role ARN").fill(ROLE);
  const testButton = form.getByRole("button", { name: /^Test/ });
  await testButton.click();
  await expect(testButton).toHaveText("Testing connection…");
  await form.getByLabel("Folder (optional)").fill("e2e");
  release();
  // The result describes the whole bucket: the edit stays, nothing is shown.
  await expect(testButton).toHaveText("Test connection");
  await expect(form.getByLabel("Folder (optional)")).toHaveValue("e2e");
  await expect(form.getByText("Choose tables to sync")).toHaveCount(0);
  await expect(form.getByRole("alert")).toHaveCount(0);
  // Tested again, the folder's tables show.
  await testButton.click();
  await expect(form.getByText("The bucket is in eu-west-2.")).toBeVisible();
  await expect(form.getByLabel("Folder (optional)")).toHaveValue("e2e");
  await expect(
    form.getByRole("button", { name: "Connect and sync every table" }),
  ).toBeVisible();
});

test("takes an S3 role connection's region when the test asks for it", async ({
  page,
}) => {
  const tested = page.waitForRequest("**/foundry/connectors:test");
  await signIn(page);
  await openS3(page);
  const form = addData(page);
  await form.getByLabel("Bucket").fill("acme-exports");
  await form.getByLabel("Role ARN").fill(ROLE);
  // A role has no endpoint, so Advanced holds only the region.
  await form.getByText("Advanced", { exact: true }).click();
  await expect(form.getByLabel(/^Endpoint/)).toHaveCount(0);
  const region = form.getByLabel("Region");
  await expect(region).toHaveAttribute("placeholder", "Detected automatically");
  await region.fill("eu-west");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "Enter the bucket's region, like eu-west-2.",
  );
  expect((await tested).postDataJSON().config.s3).toEqual({
    bucket: "acme-exports",
    region: "eu-west",
    role: { roleArn: ROLE },
  });
  await region.fill("eu-west-2");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByText("The bucket is in eu-west-2.")).toBeVisible();
});

test("connects Amazon S3 with an access key once S3 accepts it, and edits it keeping the key", async ({
  page,
}) => {
  const secret = "e2eS3cretAccessKey/ExampleOnly+Zq8w";
  const bodies = recordResponses(page);
  // Without Helix's connector role, only keys are offered.
  await mock.configure({ s3RoleAccess: false });
  await signIn(page);
  await openS3(page);
  const form = addData(page);
  await expect(
    form.getByRole("radio", { name: "IAM role (recommended)" }),
  ).toBeDisabled();
  await expect(form.getByRole("radio", { name: "Access key" })).toBeChecked();
  await expect(form).toContainText(
    "IAM role access isn’t available here; use an access key.",
  );
  await expect(form.getByLabel("External ID", { exact: true })).toHaveCount(0);
  // AWS keys come with the permissions an IAM user needs.
  await form.getByLabel("Bucket").fill("acme-exports");
  await expect(
    form.getByRole("figure", { name: "permissions policy" }),
  ).toContainText('"Resource": "arn:aws:s3:::acme-exports/*"');
  await form.getByLabel("Access key ID").fill("AKIAE2EEXAMPLE");
  await form.getByLabel("Secret access key").fill("bad-secret");
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "S3 rejected the access key; check the key ID and secret.",
  );
  await expect(
    form.getByRole("button", { name: /^Connect and sync/ }),
  ).toHaveCount(0);
  await form.getByLabel("Secret access key").fill(secret);
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByText("Choose tables to sync")).toBeVisible();
  await form
    .getByRole("button", { name: "Connect and sync every table" })
    .click();

  await expect(
    page.getByRole("heading", { level: 1, name: "acme-exports" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("s3://acme-exports/");
  await expect(page.locator(".hf-kv")).toContainText("secret …Zq8w");
  await expect(page.locator(".hf-kv")).toContainText("AKIAE2EEXAMPLE");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(5);

  // An edit starts with the secret blank and keeps the stored one.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: "Edit acme-exports" });
  await expect(edit.getByLabel("Secret access key")).toHaveValue("");
  await expect(edit.getByLabel("Secret access key")).toHaveAttribute(
    "placeholder",
    "Saved — leave blank to keep",
  );
  await expect(edit).toContainText(
    "Syncs every table. To change which tables sync, enter the secret access key and test the connection.",
  );
  await expect(
    edit.getByRole("button", { name: "Test connection" }),
  ).toHaveCount(0);
  await expect(edit.getByLabel("Access key ID")).toHaveValue("AKIAE2EEXAMPLE");
  await edit.getByLabel("Folder (optional)").fill("e2e");
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("s3://acme-exports/e2e/");
  await expect(page.locator(".hf-kv")).toContainText("secret …Zq8w");
  // The new folder queued a sync, which the stored key opens.
  await expect(
    page.getByRole("grid", { name: "Recent syncs" }).getByRole("row"),
  ).toHaveCount(3, SYNCED);
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  expect((await mock.stats()).requests).toContain(
    `PATCH /v1/workspaces/ws_acme/foundry/connectors/${page.url().split("/").pop()} 200`,
  );
  for (const body of bodies) {
    expect(body).not.toContain(secret);
    expect(body).not.toMatch(SECRET_FIELD);
  }
  expect(await page.content()).not.toContain(secret);
});

test("keeps a stored S3 role when role access or the kinds are missing, and renames it", async ({
  page,
}) => {
  await signIn(page);
  const id = (
    await postToWfe(page, "/v1/workspaces/ws_acme/foundry/connectors", {
      name: "Exports",
      config: { s3: { bucket: "acme-exports", role: { roleArn: ROLE } } },
    })
  ).connector.id;
  const edit = page.getByRole("dialog", { name: "Edit Exports" });
  const openEdit = async () => {
    await page.goto(`/data/connections/${id}`);
    await page.getByRole("button", { name: "Connection actions" }).click();
    await page.getByRole("menuitem", { name: "Edit connection" }).click();
  };

  // The kinds can't be read: the form can't know the access choices.
  await page.route("**/foundry/connector-kinds", (route) =>
    route.fulfill({
      status: 403,
      json: { message: "the connector kinds are unavailable" },
    }),
  );
  await openEdit();
  await expect(edit.getByRole("alert")).toHaveText(
    "The connector kinds are unavailable.",
  );
  await expect(edit.getByRole("button", { name: "Save changes" })).toHaveCount(
    0,
  );
  await page.unroute("**/foundry/connector-kinds");

  // Role access is off: the role stays, shown but not tested.
  await mock.configure({ s3RoleAccess: false });
  await openEdit();
  await expect(
    edit.getByRole("radio", { name: "IAM role (recommended)" }),
  ).toBeChecked();
  await expect(
    edit.getByRole("radio", { name: "IAM role (recommended)" }),
  ).toBeDisabled();
  await expect(edit.getByLabel("Role ARN")).toHaveValue(ROLE);
  await expect(edit.getByLabel("Role ARN")).toHaveAttribute("readonly", "");
  await expect(edit.getByLabel("Access key ID")).toHaveCount(0);
  await expect(edit.getByLabel("Secret access key")).toHaveCount(0);
  await expect(edit.getByRole("button", { name: /^Test/ })).toHaveCount(0);
  await expect(edit).toContainText(
    "Syncs every table. To change which tables sync, use an access key and test the connection.",
  );
  // A rename sends the name alone, which needs no test.
  const patched = page.waitForRequest(
    (r) => r.method() === "PATCH" && r.url().endsWith(id),
  );
  await edit.getByLabel("Connection name").fill("Exports (role)");
  await edit.getByRole("button", { name: "Save changes" }).click();
  expect((await patched).postDataJSON()).toEqual({ name: "Exports (role)" });
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { level: 1, name: "Exports (role)" }),
  ).toBeVisible();
  await expect(page.locator(".hf-kv")).toContainText(ROLE);
});

test("previews S3 tables, warns of a problem and holds Connect over the size limit", async ({
  page,
}) => {
  // The mock's folder is small, so the WFE's limit is made smaller: 1 GiB.
  await page.route("**/foundry/connectors:test", async (route) => {
    const response = await route.fetch();
    const body = await response.json();
    if (body.discovery) body.discovery.maxBytes = String(2 ** 30);
    await route.fulfill({ response, json: body });
  });
  await signIn(page);
  await openS3(page);
  const form = addData(page);
  await form.getByLabel("Bucket").fill("s3://bad-records/e2e");
  await form.getByLabel("Role ARN").fill(ROLE);
  // The URI splits once the field is left.
  await expect(form.getByLabel("Bucket")).toHaveValue("bad-records");
  await expect(form.getByLabel("Folder (optional)")).toHaveValue("e2e");
  await form.getByRole("button", { name: "Test connection" }).click();

  // A malformed sample is a warning on its table, not a refusal.
  await expect(form.getByRole("group", { name: "events" })).toContainText(
    "events/2026-10-02.jsonl.zst record 12: not a JSON object. The sync will fail until this is fixed.",
  );
  // Columns and preview rows on demand; Parquet has no preview yet.
  const customers = form.getByRole("group", { name: "customers" });
  await expect(customers.getByRole("table")).toBeHidden();
  await customers.getByText("Columns and preview").click();
  await expect(
    customers.getByRole("list", { name: "customers columns" }),
  ).toContainText("signed_upstring");
  const preview = customers.getByRole("table", { name: "customers preview" });
  await expect(preview.getByRole("row")).toHaveCount(6);
  await expect(preview).toContainText("ada@example.com");
  const orders = form.getByRole("group", { name: "orders" });
  await orders.getByText("Columns and preview").click();
  await expect(orders).toContainText("placed_attimestamptz");
  await expect(orders).toContainText("Preview after the first sync.");
  await expect(form).toContainText(
    "archive: 1 file is archived in Glacier; restore it or choose a narrower folder",
  );

  // Over the limit, Connect waits for fewer tables.
  await expect(form.getByRole("status")).toHaveText(
    "Selected 1.2 GB of 1 GB. Choose fewer tables or a narrower folder to connect.",
  );
  const connect = form.getByRole("button", { name: /^Connect and sync/ });
  await expect(connect).toBeDisabled();
  await form.getByRole("checkbox", { name: /^orders/ }).uncheck();
  await expect(form.getByRole("status")).toHaveText("Selected 6.1 MB of 1 GB.");
  await expect(connect).toHaveText("Connect and sync 4 tables");
  await connect.click();

  // events is in the sync, so it fails on the record the test sampled: for
  // good, so automatic syncs pause until the connection changes.
  await expect(
    page.getByRole("heading", { level: 1, name: "bad-records/e2e" }),
  ).toBeVisible();
  await expect(
    page.getByRole("alert").filter({
      hasText: "Automatic syncs are paused until this is fixed",
    }),
  ).toContainText(
    "events/2026-10-02.jsonl.zst record 12: not a JSON object",
    SYNCED,
  );
});

// The Helix MCP's connector links name the workspace and the kind, so the
// user enters the credentials here and never through an agent.
test("opens a connector's form from a link to its workspace", async ({
  page,
}) => {
  const link = "/data?add=postgres&workspace=ws_acme";
  // Signed out, the link survives signing in.
  await page.goto(link);
  await expect(page).toHaveURL(/\/login\?return_to=/);
  await signIn(page);
  await expect(
    page.getByRole("heading", { level: 1, name: "PostgreSQL" }),
  ).toBeVisible();
  await expect(addData(page).getByLabel("Host", { exact: true })).toBeVisible();
  await expect(page).toHaveURL(/\/data\/new\/postgres$/);

  // A workspace without an ontology has no Data pages: a link of its own
  // opens the form over its onboarding wizard, and the wizard stays.
  await createWorkspace(page, "Initech");
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Get started" }),
  ).toBeVisible();
  // The link starts the user's own data: the wizard, past Get started.
  const wizard = page.getByRole("heading", {
    level: 1,
    name: "Your first ontology",
  });
  await page.goto("/data?add=stripe");
  await expect(page.getByRole("dialog", { name: "Stripe" })).toBeVisible();
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(wizard).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(addData(page)).toHaveCount(0);
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Initech" }),
  ).toBeVisible();

  // With another workspace open, the link opens its own, and it stays chosen.
  await page.goto(link);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Acme" }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { level: 1, name: "PostgreSQL" }),
  ).toBeVisible();
  await page.goto("/");
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts$/);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Acme" }),
  ).toBeVisible();

  // A workspace the user isn't in switches nothing, and a kind Foundry
  // doesn't offer opens the picker.
  await page.goto("/data?add=foxpro&workspace=ws_globex");
  await expect(
    page.locator(".hf-toast").filter({
      hasText: "That link is for a workspace you aren’t a member of.",
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { level: 1, name: "New connector" }),
  ).toBeVisible();
  await expect(page).toHaveURL(/\/data\/new$/);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Acme" }),
  ).toBeVisible();
});

test("connects Salesforce with its My Domain and an External Client App's key and secret", async ({
  page,
}) => {
  const secret = "e2eSalesforceConsumerSecret0123456789CDEF";
  const bodies = recordResponses(page);
  await signIn(page);
  await page.goto("/data?add=salesforce");
  await expect(
    page.getByRole("heading", { level: 1, name: "Salesforce" }),
  ).toBeVisible();
  const guide = addData(page).locator(".connection-guide");
  await expect(guide).toContainText("External Client App Manager");
  await expect(guide).toContainText("Enable Client Credentials Flow");
  await expect(guide).toContainText("Run As");
  const domain = addData(page).getByLabel("My Domain URL"),
    key = addData(page).getByLabel("Consumer key"),
    secretField = addData(page).getByLabel("Consumer secret");
  const test = () =>
    addData(page).getByRole("button", { name: "Test connection" }).click();
  await domain.fill("https://acme.lightning.force.com");
  await key.fill("3MVG9e2eKey");
  await secretField.fill(secret);
  await test();
  await expect(addData(page).getByRole("alert")).toContainText(
    "ends in .my.salesforce.com",
  );
  await domain.fill("https://acme.my.salesforce.com");
  await secretField.fill("badSecret");
  await test();
  await expect(addData(page).getByRole("alert")).toContainText(
    "Salesforce rejected the consumer key or secret",
  );
  // A Run As user with minimal access reads accounts, contacts and leads.
  await secretField.fill("minimal" + secret);
  await test();
  const objects = addData(page).getByRole("group", {
    name: "Salesforce tables to sync",
  });
  const listed = objects.locator(".table-selection > .selection-row");
  await expect(listed).toHaveCount(3);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveCount(18);
  await secretField.fill(secret);
  await test();
  await expect(listed).toHaveCount(20);
  for (const name of ["Account", "Opportunity", "Invoice__c"])
    await expect(objects).toContainText(name);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveText([
    /^Quote: /,
  ]);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Salesforce" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("acme.my.salesforce.com");
  await expect(page.locator(".hf-kv")).toContainText("Consumer key3MVG9e2eKey");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(20);
  for (const body of bodies) expect(body).not.toContain(secret);
});

test("shows a failed sync's whole message and each sync's details", async ({
  page,
}) => {
  // Stripe's last sync failed, with an error longer than a line.
  const error =
    "stripe: GET /v1/invoices: 500 Internal Server Error: the request could not be completed\nretry 3 of 3 failed; the next scheduled sync tries again";
  const failed = <T extends { id?: string }>(s: T) => ({
    ...s,
    status: "CONNECTOR_SYNC_STATUS_FAILED",
    error,
    rowsSynced: "0",
  });
  let lastId = "";
  await page.route("**/foundry/connectors/conn_acme_stripe", async (route) => {
    const response = await route.fetch(),
      body = await response.json();
    lastId = body.connector.lastSync.id;
    body.connector.lastSync = failed(body.connector.lastSync);
    await route.fulfill({ response, json: body });
  });
  await page.route(
    "**/foundry/connectors/conn_acme_stripe/syncs?*",
    async (route) => {
      const response = await route.fetch(),
        body = await response.json();
      body.syncs = body.syncs.map((s: { id: string }) =>
        s.id === lastId ? failed(s) : s,
      );
      await route.fulfill({ response, json: body });
    },
  );
  await signIn(page);
  await page.goto("/data/connections/conn_acme_stripe");

  // The callout says it in full, with what to do.
  const callout = page
    .getByRole("alert")
    .filter({ hasText: "The last sync failed" });
  await expect(callout).toContainText(
    "retry 3 of 3 failed; the next scheduled sync tries again",
  );
  await expect(callout.getByRole("button", { name: "Sync now" })).toBeVisible();
  await expect(
    callout.getByRole("button", { name: "Edit connection" }),
  ).toBeVisible();

  // Sync details: its times, attempts and the error to copy.
  await callout.getByRole("button", { name: "Sync details" }).click();
  const details = page.getByRole("dialog", { name: "Sync details" });
  await expect(details).toContainText("Failed");
  await expect(details).toContainText("Attempts");
  await expect(details.getByLabel("Why it failed")).toHaveText(error);
  await details
    .getByRole("button", { name: "Close" })
    .filter({ hasText: "Close" })
    .click();
  await expect(details).toHaveCount(0);

  // Its Recent syncs row opens the same details.
  await page
    .getByRole("grid", { name: "Recent syncs" })
    .getByRole("row")
    .filter({ hasText: "Failed" })
    .click();
  await expect(details.getByLabel("Why it failed")).toHaveText(error);
});
