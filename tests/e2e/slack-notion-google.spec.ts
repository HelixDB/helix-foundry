import type { Locator, Page } from "@playwright/test";
import {
  addData,
  dataTree,
  expect,
  pickKind,
  signIn,
  test,
  chooseKeyForm,
} from "./support/mock";

// Slack, Notion and Google Workspace, each connected end to end: its
// guide and form, the WFE's refusals and what the credential can't read,
// then its tables, its first sync and the set of documents it writes, in
// the Documents panel's tree. The mock's Slack reads a
// document per channel and day, Notion one per page and Google one per
// Doc. A credential typed into a form never comes back from the BFF.

// A sync runs about 2.5 s in the mock, and the page polls every 1.5 s.
const SYNCED = { timeout: 15_000 };

const header = (page: Page) => page.locator(".hf-page-header");
const folder = (page: Page, name: string) =>
  dataTree(page).getByRole("treeitem", { name, exact: true });
/** One of the connection page's sets. */
const set = (page: Page, name: string) =>
  page
    .getByRole("region", { name: "Documents" })
    .getByRole("listitem", { name });
/** A row of the connection page's Details. */
const detail = (page: Page, label: string) =>
  page
    .locator(".hf-kv-row")
    .filter({ has: page.locator("dt", { hasText: new RegExp(`^${label}$`) }) })
    .locator("dd");
// The objects a test lists, not what it can't read below them.
const listed = (objects: Locator) =>
  objects.locator(".table-selection > .selection-row");
// The tables a test lists to choose from.
const choices = (tables: Locator) =>
  tables.locator(".table-selection > .selection-row");
const runTest = (page: Page) =>
  addData(page).getByRole("button", { name: "Test connection" }).click();

// Every /papi response body the page received, to search for credentials.
function recordResponses(page: Page) {
  const bodies: string[] = [];
  page.on("response", async (r) => {
    if (new URL(r.url()).pathname.startsWith("/papi/"))
      bodies.push(await r.text().catch(() => ""));
  });
  return bodies;
}

async function openPicker(page: Page, kind: string) {
  await page.goto("/data/new");
  await pickKind(page, kind);
  await expect(
    page.getByRole("heading", { level: 1, name: kind }),
  ).toBeVisible();
  // Each signs in too, and Slack reads through Helix's Slack app: these are
  // their keys' forms.
  if (kind === "Slack")
    await addData(page)
      .getByRole("radio", { name: "Use your own app’s token" })
      .click();
  else await chooseKeyForm(addData(page));
}

/**
 * A connection's set in the Documents panel, opened on its newest 50
 * documents.
 */
async function openInTree(page: Page, connection: string, setName: string) {
  await page.goto("/data/documents");
  const own = folder(page, `${connection} / ${setName}`);
  await expect(own).toHaveAttribute("aria-expanded", "false");
  await own.locator(":scope > .dt-row").click();
  await expect(own).toHaveAttribute("aria-expanded", "true");
  return own;
}

test("connects Slack, says which scope its token lacks, and keeps a document per channel and day", async ({
  page,
}) => {
  const token = "xoxb-1234-5678-e2eSlackTokenWXYZ";
  const bodies = recordResponses(page);
  await signIn(page);
  await openPicker(page, "Slack");
  const guide = addData(page).locator(".connection-guide");
  await expect(
    guide.getByRole("link", { name: "your apps in Slack" }),
  ).toHaveAttribute("href", "https://api.slack.com/apps");
  // Each kind of channel's scopes, as the kind reads them.
  await expect(guide).toContainText(
    "channels:read and channels:history for public channels, groups:read and groups:history for private ones",
  );
  await expect(guide).toContainText("/invite @Helix Foundry");
  await expect(guide).toContainText(
    "Direct messages are never read, nor are the answers of Helix’s own Slack app.",
  );
  const tokenField = addData(page).getByLabel("Bot token");
  await expect(tokenField).toHaveAttribute("placeholder", "xoxb-…");
  await expect(addData(page).getByLabel("Days of history")).toHaveValue("90");

  // A user token is refused as the WFE refuses it, and a revoked one by
  // Slack.
  await tokenField.fill("xoxp-1234-user");
  await runTest(page);
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Enter a Slack bot token (xoxb-…).",
  );
  await tokenField.fill("xoxb-1234-bad");
  await runTest(page);
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Slack rejected this token; check it and enter it again.",
  );
  // Without channels:history, the history's tables say what to add; the
  // members need only the channel lists.
  await tokenField.fill("xoxb-1234-noscope");
  await runTest(page);
  const objects = addData(page).getByRole("group", {
    name: "Slack tables to sync",
  });
  await expect(listed(objects)).toHaveCount(3);
  // Listed by name: what the key reads, channel_members among them.
  await expect(listed(objects)).toContainText([
    "channel_members",
    "channels",
    "users",
  ]);
  const unreadable = addData(page).locator(".dc-unavailable li");
  await expect(unreadable).toHaveText(
    ["messages", "channel_days"].map(
      (t) => `${t}: add the channels:history scope to the app and reinstall it`,
    ),
  );
  // An app in no channel is told how to invite it.
  await tokenField.fill("xoxb-1234-lonely");
  await runTest(page);
  await expect(
    addData(page).getByRole("list", { name: "Warnings" }),
  ).toHaveText(
    "The app is in no channels yet: invite it to each channel to sync with /invite @Foundry, then test again.",
  );

  await tokenField.fill(token);
  await addData(page).getByLabel("Days of history").fill("30");
  await runTest(page);
  await expect(listed(objects)).toHaveCount(5);
  await expect(objects).not.toContainText("cannot read");
  await expect(
    addData(page).getByRole("list", { name: "Warnings" }),
  ).toHaveCount(0);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(page).toHaveURL(/\/data\/connections\/conn_/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Slack" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("xoxb…WXYZ");
  await expect(detail(page, "Message history")).toHaveText("30 days");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(5);
  await expect(set(page, "Conversations")).toContainText(/\d+ documents/);

  const conversations = await openInTree(page, "Slack", "Conversations");
  const documents = conversations.getByRole("link");
  await expect(documents).toHaveCount(50);
  await expect(documents.first()).toHaveText(
    /^#(general|sales|support|engineering|leadership), \d{4}-\d{2}-\d{2}$/,
  );
  // A channel day's page: its messages, from Slack.
  await documents.first().click();
  await expect(page).toHaveURL(/\/data\/documents\/[^/]+$/);
  await expect(page.locator(".hf-page-header-meta")).toContainText(
    "From Slack · Conversations",
  );
  await expect(
    page.getByRole("link", { name: "Open in Slack" }),
  ).toHaveAttribute(
    "href",
    /^https:\/\/app\.slack\.com\/client\/T0MOCKACME\/C0MOCK\w+$/,
  );
  await expect(page.getByRole("main")).toContainText(/Channel: #\w+ \(C0MOCK/);
  for (const body of bodies) expect(body).not.toContain(token);
  expect(await page.content()).not.toContain(token);
});

test("connects Notion, shows its databases' first rows, and keeps its pages as documents", async ({
  page,
}) => {
  const secret = "ntn_e2eNotionSecret0123456789QRST";
  const bodies = recordResponses(page);
  await signIn(page);
  // The Helix MCP's connector link opens Notion's form.
  await page.goto("/data?add=notion");
  await expect(
    page.getByRole("heading", { level: 1, name: "Notion" }),
  ).toBeVisible();
  await chooseKeyForm(addData(page));
  const guide = addData(page).locator(".connection-guide");
  // Notion's developer portal, where internal connections are made now.
  await expect(
    guide.getByRole("link", { name: "Developer connections in Notion" }),
  ).toHaveAttribute("href", "https://app.notion.com/developers/connections");
  await expect(guide).toContainText("User information with email addresses");
  const secretField = addData(page).getByLabel("Integration secret");
  await expect(secretField).toHaveAttribute("placeholder", "ntn_…");
  await secretField.fill("ntn-not-a-secret");
  await runTest(page);
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Enter a Notion integration secret (ntn_…).",
  );
  await secretField.fill("ntn_badSecret");
  await runTest(page);
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Notion rejected this secret; check it and enter it again.",
  );
  await secretField.fill("ntn_emptySecret");
  await runTest(page);
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Nothing is shared with this integration yet: in Notion, add it to a page or database from its ••• menu › Connections, then test again.",
  );
  const objects = addData(page).getByRole("group", {
    name: "Choose tables to sync",
  });
  await secretField.fill("ntn_nousersSecret");
  await runTest(page);
  await expect(choices(objects)).toHaveCount(3);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveText([
    "users: choose User information with email addresses on the connection's Configuration tab",
  ]);

  await secretField.fill(secret);
  await runTest(page);
  await expect(choices(objects)).toHaveCount(4);
  await expect(addData(page).locator(".dc-unavailable")).toHaveCount(0);
  // A shared database is a table of its own: its columns and first rows.
  const accounts = choices(objects).filter({ hasText: "customer_accounts" });
  await accounts.getByText("Columns and preview").click();
  await expect(
    accounts.getByRole("list", { name: "customer_accounts columns" }),
  ).toContainText("renewal_date");
  const preview = accounts.getByRole("table", {
    name: "customer_accounts preview",
  });
  await expect(preview.locator("tbody tr")).toHaveCount(5);
  await expect(preview.locator("tbody tr").first()).toContainText("Globex");
  await addData(page)
    .getByRole("button", { name: "Connect and sync every table" })
    .click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Notion" }),
  ).toBeVisible();
  await expect(header(page)).toContainText("ntn…QRST");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(4);
  await expect(set(page, "Pages")).toContainText("60 documents");

  const pages = await openInTree(page, "Notion", "Pages");
  await expect(pages.locator(":scope > .dt-row .dt-count")).toHaveText("60");
  const documents = pages.getByRole("link");
  await expect(documents).toHaveCount(50);
  await expect(documents.first()).toHaveText("Onboarding playbook");
  await pages.getByRole("button", { name: "Show more" }).click();
  await expect(documents).toHaveCount(60);
  await documents.first().click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Onboarding playbook" }),
  ).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Open in Notion" }),
  ).toHaveAttribute(
    "href",
    /^https:\/\/www\.notion\.so\/Onboarding-playbook-[0-9a-f]{32}$/,
  );
  for (const body of bodies) expect(body).not.toContain(secret);
  expect(await page.content()).not.toContain(secret);
});

test("syncs the Notion tables chosen, keeps Pages to their databases' rows, and reads every page again once that's off", async ({
  page,
}) => {
  const patches: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "PATCH" && /\/connectors\/conn_\w+$/.test(r.url()))
      patches.push(r.postData() || "");
  });
  await signIn(page);
  await page.goto("/data?add=notion");
  await chooseKeyForm(addData(page));
  await addData(page)
    .getByLabel("Integration secret")
    .fill("ntn_e2eRowsSecret0123456789ROWS");
  await runTest(page);
  const tables = addData(page).getByRole("group", {
    name: "Choose tables to sync",
  });
  await expect(choices(tables)).toHaveCount(4);
  const pick = (name: string) =>
    tables.getByRole("checkbox", { name: new RegExp(`^${name}\\b`) });
  await pick("users").uncheck();
  await pick("projects").uncheck();
  const rowsOnly = addData(page).getByRole("checkbox", {
    name: /^Database rows only/,
  });
  await rowsOnly.check();
  // Database rows only keeps the pages table: without it, nothing to save.
  await pick("pages").uncheck();
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Database rows only keeps the pages table: choose it too.",
  );
  const connect = addData(page).getByRole("button", {
    name: "Connect and sync 1 table",
  });
  await expect(connect).toBeDisabled();
  await pick("pages").check();
  await addData(page)
    .getByRole("button", { name: "Connect and sync 2 tables" })
    .click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Notion" }),
  ).toBeVisible();
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(2);
  await expect(detail(page, "Tables")).toHaveText("pages, customer_accounts");
  await expect(detail(page, "Pages")).toHaveText(
    "Rows of the chosen databases only",
  );
  // Customer Accounts' 38 rows, and no page outside a database.
  await expect(set(page, "Pages")).toContainText("38 documents");

  // Every shared page again: the edit syncs in full, and keeps the tables.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Notion" });
  await expect(edit.getByText("Syncs pages, customer_accounts.")).toBeVisible();
  const editRows = edit.getByRole("checkbox", { name: /^Database rows only/ });
  await expect(editRows).toBeChecked();
  await editRows.uncheck();
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();
  await expect(detail(page, "Pages")).toHaveText("Every shared page");
  await expect(set(page, "Pages")).toContainText("60 documents", SYNCED);
  expect(patches.map((p) => JSON.parse(p))).toEqual([
    {
      config: {
        notion: {
          token: "",
          tables: ["pages", "customer_accounts"],
          pages: "NOTION_PAGES_UNSPECIFIED",
        },
      },
    },
  ]);
});

test("connects Google Workspace, keeps its stored key on an edit, and keeps its Docs and transcripts as documents", async ({
  page,
}) => {
  const key = (email = "foundry@acme-data.iam.gserviceaccount.com") =>
    JSON.stringify({
      type: "service_account",
      project_id: "acme-data",
      private_key_id: "0123456789abcdef9f3a",
      private_key:
        "-----BEGIN PRIVATE KEY-----\nMIIEe2eGoogleKey\n-----END PRIVATE KEY-----\n",
      client_email: email,
    });
  const bodies = recordResponses(page),
    patches: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "PATCH" && /\/connectors\/conn_\w+$/.test(r.url()))
      patches.push(r.postData() || "");
  });
  await signIn(page);
  await openPicker(page, "Google Workspace");
  const guide = addData(page).locator(".connection-guide");
  await expect(
    guide.getByRole("link", { name: "Manage Domain Wide Delegation" }),
  ).toHaveAttribute(
    "href",
    "https://admin.google.com/ac/owl/domainwidedelegation",
  );
  await expect(guide.locator("pre")).toHaveText(
    "https://www.googleapis.com/auth/drive.readonly,https://www.googleapis.com/auth/calendar.readonly,https://www.googleapis.com/auth/admin.directory.user.readonly",
  );
  const keyField = addData(page).getByLabel("Service account JSON key"),
    subject = addData(page).getByLabel("Acts as");
  await expect(addData(page).getByLabel("Days of past events")).toHaveValue(
    "90",
  );
  await keyField.fill('{"type": "authorized_user"}');
  await subject.fill("ada@example.com");
  await runTest(page);
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Paste the service account's JSON key.",
  );
  await keyField.fill(key());
  await subject.fill("nobody@example.com");
  await runTest(page);
  await expect(addData(page).getByRole("alert")).toHaveText(
    "Google has no user nobody@example.com, or the service account may not act as them; check the email.",
  );
  // A member can't read the Directory, and a key without Calendar's scope
  // its calendars.
  await keyField.fill(key("nocalendar@acme-data.iam.gserviceaccount.com"));
  await subject.fill("alan.member@example.com");
  await runTest(page);
  const objects = addData(page).getByRole("group", {
    name: "Google Workspace tables to sync",
  });
  await expect(listed(objects)).toHaveCount(1);
  await expect(addData(page).locator(".dc-unavailable li")).toHaveText([
    "users: alan.member@example.com is not an admin, so the Directory's users can't be read",
    ...["calendars", "calendar_events", "event_attendees"].map(
      (t) =>
        `${t}: allow the scope https://www.googleapis.com/auth/calendar.readonly for the service account's client ID in the Admin console's domain-wide delegation`,
    ),
  ]);

  await keyField.fill(key());
  await subject.fill("ada@example.com");
  await runTest(page);
  await expect(listed(objects)).toHaveCount(5);
  await addData(page).getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Google Workspace" }),
  ).toBeVisible();
  const hint = "foundry@acme-data.iam.gserviceaccount.com…9f3a";
  await expect(header(page)).toContainText(hint);
  await expect(detail(page, "Acts as")).toHaveText("ada@example.com");
  await expect(detail(page, "Event history")).toHaveText("90 days");
  await expect(header(page).getByText("Synced", { exact: true })).toBeVisible(
    SYNCED,
  );
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("listitem"),
  ).toHaveCount(5);
  await expect(set(page, "Docs")).toContainText("14 documents");
  await expect(set(page, "Transcripts")).toContainText("4 documents");
  await expect(set(page, "PDFs")).toContainText("3 documents");
  await expect(set(page, "Sheets and Office files")).toContainText(
    "2 documents",
  );
  await expect(set(page, "Slides and text files")).toContainText("2 documents");

  // An edit starts with the key blank and keeps the stored one when it is
  // left blank.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Google Workspace" });
  await expect(edit.getByLabel("Service account JSON key")).toHaveValue("");
  await expect(edit.getByLabel("Service account JSON key")).toHaveAttribute(
    "placeholder",
    `Leave blank to keep ${hint}`,
  );
  await expect(edit.getByLabel("Acts as")).toHaveValue("ada@example.com");
  await edit.getByLabel("Days of past events").fill("30");
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();
  await expect(detail(page, "Event history")).toHaveText("30 days");
  await expect(header(page)).toContainText(hint);
  expect(patches.map((p) => JSON.parse(p))).toEqual([
    {
      config: {
        google: {
          serviceAccountKey: "",
          subject: "ada@example.com",
          eventDays: 30,
        },
        excludedTables: { tables: [] },
      },
    },
  ]);

  // The new days queued a sync; the Docs are the same once it ends.
  const docs = await openInTree(page, "Google Workspace", "Docs");
  await expect(docs.locator(":scope > .dt-row .dt-count")).toHaveText("14");
  await expect(docs.getByRole("link")).toHaveCount(14);
  await docs.getByRole("link", { name: "Q4 planning" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Q4 planning" }),
  ).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Open in Google Workspace" }),
  ).toHaveAttribute(
    "href",
    /^https:\/\/docs\.google\.com\/document\/d\/1mockDoc0001\w+\/edit\?usp=drivesdk$/,
  );
  await expect(
    page.getByRole("heading", { name: "Next steps", exact: true }),
  ).toBeVisible();
  // Its meeting transcripts, the .vtt files in Drive, show as ontologies
  // read them: google.go's note of where each is, then a line a turn.
  const transcripts = folder(page, "Google Workspace / Transcripts");
  await transcripts.locator(":scope > .dt-row").click();
  await expect(transcripts).toHaveAttribute("aria-expanded", "true");
  await expect(transcripts.getByRole("link")).toHaveCount(4);
  await transcripts
    .getByRole("link", { name: "Globex renewal call.vtt" })
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Globex renewal call.vtt" }),
  ).toBeVisible();
  const turns = page.getByLabel("Transcript", { exact: true });
  await expect(turns).toContainText("Owner: ada@example.com");
  await expect(turns.getByRole("listitem").first()).toHaveText(
    "00:00:02Ada Lovelace: Globex wants a three year renewal starting in January.",
  );
  // Its PDFs are the files, read as an uploaded PDF is: a text layer's
  // pages, or why a scan can't be read.
  const pdfs = folder(page, "Google Workspace / PDFs");
  await pdfs.locator(":scope > .dt-row").click();
  await expect(pdfs).toHaveAttribute("aria-expanded", "true");
  await expect(pdfs.getByRole("link")).toHaveCount(3);
  await pdfs.getByRole("link", { name: "Globex order form.pdf" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Globex order form.pdf" }),
  ).toBeVisible();
  const pdfText = page.getByLabel("Document text");
  await expect(pdfText).toContainText("Customer: Globex", { timeout: 10_000 });
  await expect(
    pdfText.getByRole("separator", { name: "Page 2" }),
  ).toBeVisible();
  await pdfs.getByRole("link", { name: "Signed MSA (scan).pdf" }).click();
  await expect(
    page.getByText("Ontologies can’t read it", { exact: true }),
  ).toBeVisible({ timeout: 10_000 });
  await expect(
    page.getByText(
      "It’s a scan: its pages are pictures, with no text for ontologies to read.",
    ),
  ).toBeVisible();
  for (const body of bodies) expect(body).not.toContain("MIIEe2eGoogleKey");
  expect(await page.content()).not.toContain("MIIEe2eGoogleKey");
});
