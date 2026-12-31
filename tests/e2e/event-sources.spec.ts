import type { Locator, Page } from "@playwright/test";
import type { FoundryDocumentSet } from "@/shared/wfe";
import {
  choose,
  createdOntology,
  csrfToken,
  addData,
  explorer,
  expect,
  mock,
  postToWfe,
  signIn,
  signInToNewWorkspace,
  startFirstOntology,
  test,
} from "./support/mock";
import {
  clayBodyExample,
  eventSourceCurl,
  eventSourceSendUrl,
} from "../../src/web/areas/data/event-source-prompt";

// API sources (connector kind events): set up on one page (their fields from
// an example record or a JSON schema, their API key, shown once, the code
// that sends and the prompts a coding agent takes) and in the onboarding
// wizard's sources step, their records arriving without a reload and added
// to an ontology, the MCP's token link, Generate reading one beside a
// connector, and a member's view. Then
// entity extraction: a source's text field, chosen on its page or in place
// in the sources step, makes its newest pieces documents of its own set
// (Pieces), which a generation reads in mode extraction, its month's spend
// against its allowance, and the pause and hold once that is spent. The
// site never sends pieces: mock.sendPieces stands in for an agent's send
// through the Helix MCP, refused with the backend's messages. The mock build
// is dev's, so it shows how to send over HTTP too (the mock doesn't serve
// the endpoint).

const STRUCTURED = "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED",
  EXTRACTION = "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION";
const MAPPINGS =
  "Fields map to types and properties. Every record is kept, and arrives when the ontology refreshes.";
const EXTRACTS =
  "Foundry’s agent reads each record’s text as it arrives. The graph keeps the newest 500. About 1 cent a record for each ontology that reads it, up to $5 a month for this source; past that, new records wait for next month.";
const REREAD =
  "Foundry re-reads this API source’s newest 500 records. Extracting them comes out of its $5 for the month.";
const PIECES = [
  { id: "line-1", data: { sku: "A1", qty: 2, price: 9.5 } },
  { id: "line-2", data: { sku: "B2", qty: 1, price: 20 } },
  { id: "line-3", data: { sku: "C3", qty: 5, price: 1.25 } },
];
// Pieces whose body is text: two string fields either could hold.
const REPLIES = [
  {
    id: "t-1",
    data: { reply: "Refund sent for order 12.", body: "Order 12 refunded." },
  },
  {
    id: "t-2",
    data: { reply: "Your plan renews on 1 December.", body: "Renewal set." },
  },
  {
    id: "t-3",
    data: {
      reply: "You are on the annual plan now.",
      body: "Moved to annual.",
    },
  },
];
const O = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts";
// NEXT_PUBLIC_HELIX_EVENTS_URL of the mock build: next.config.ts's dev one.
const EVENTS_URL = "https://ingest.dev.helix-db.com";

/** The signed-in user's first workspace's id. */
const workspaceId = async (page: Page): Promise<string> =>
  (await (await page.request.get("/papi/v1/workspaces")).json()).workspaces[0]
    .id;

const get = async (page: Page, path: string) =>
  (await page.request.get(`/papi${path}`)).json();

/**
 * Makes an API source through the BFF, as its form does, with `textField`
 * if given, and returns its id. `pieces` are sent to it, and their first
 * sync is waited for.
 */
async function apiSource(
  page: Page,
  ws: string,
  name: string,
  pieces: { id: string; data: object }[] = [],
  textField?: string,
): Promise<string> {
  const id: string = (
    await postToWfe(page, `/v1/workspaces/${ws}/foundry/connectors`, {
      name,
      config: {
        events: { description: "", ...(textField ? { textField } : {}) },
      },
    })
  ).connector.id;
  if (!pieces.length) return id;
  expect((await mock.sendPieces(id, { pieces })).status).toBe(200);
  await expect
    .poll(
      async () =>
        (
          await (
            await page.request.get(
              `/papi/v1/workspaces/${ws}/foundry/connectors/${id}`,
            )
          ).json()
        ).connector.tables?.find((t: { name: string }) => t.name === "events")
          ?.rowCount,
      { timeout: 15_000 },
    )
    .toBe(String(pieces.length));
  return id;
}

/**
 * Waits for an API source's own set (Pieces) to hold `n` documents, as its
 * syncs write them, and returns its id.
 */
async function piecesOf(
  page: Page,
  ws: string,
  source: string,
  n: number,
): Promise<string> {
  const set = async () =>
    (
      (await get(page, `/v1/workspaces/${ws}/foundry/document-sets`))
        .sets as FoundryDocumentSet[]
    ).find((s) => s.connector?.connectorId === source);
  await expect
    .poll(async () => (await set())?.documents, { timeout: 15_000 })
    .toBe(n);
  return (await set())!.id;
}

/**
 * Drafts a version of Acme's Customer contracts through the BFF, reading
 * `source` by extraction alone, and makes it current: its id.
 */
async function currentFrom(page: Page, source: string): Promise<string> {
  const { generation } = await postToWfe(page, `${O}:generate`, {
    goal: "Support replies",
    noConnectors: true,
    eventSources: [{ connectorId: source, mode: EXTRACTION }],
  });
  let versionId = "";
  await expect
    .poll(
      async () => {
        const g = (await get(page, `${O}/generations/${generation.id}`))
          .generation;
        versionId = g.resultVersionId || "";
        return g.status;
      },
      { timeout: 15_000 },
    )
    .toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
  const { ontology } = await get(page, O);
  await postToWfe(page, `${O}:set-current`, {
    versionId,
    expectedCurrentVersionId: ontology.currentVersionId,
  });
  return versionId;
}

/** The 1st of next month (UTC), as a paused set says it: "November 1". */
const nextMonth = () => {
  const at = new Date();
  return new Date(
    Date.UTC(at.getUTCFullYear(), at.getUTCMonth() + 1, 1),
  ).toLocaleDateString("en-US", {
    month: "long",
    day: "numeric",
    timeZone: "UTC",
  });
};

/** A value of an API source page's Details, by its label. */
const detail = (page: Page, label: string) =>
  page
    .locator(".hf-kv-row")
    .filter({ has: page.getByRole("term").getByText(label, { exact: true }) })
    .getByRole("definition");

/** An API source's row in the ontology's sources step. */
const sourceRow = (page: Page, name: string) =>
  page
    .getByRole("list", { name: "API sources" })
    .getByRole("listitem")
    .filter({ hasText: name });
const sourceBox = (row: Locator) => row.getByRole("checkbox");

test("makes an API source in the onboarding wizard and drafts from its pieces", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  // Long enough to see its pieces received before they sync.
  await mock.configure({ eventSyncMs: 6000 });
  await signInToNewWorkspace(page);
  await startFirstOntology(page);
  await expect(
    page.getByRole("heading", { name: "No API sources yet" }),
  ).toBeVisible();

  // New API source opens its setup over the wizard, without the step that
  // adds it to an ontology: this wizard is that.
  await page.getByRole("button", { name: "New API source" }).click();
  const form = page.getByRole("dialog", { name: "API source" });
  await expect(form.getByText("Add to an ontology")).toHaveCount(0);
  await form.getByLabel("Name").fill("Order lines");
  await form
    .getByLabel("What is one record?")
    .fill("One line of a customer’s order.");
  await form.getByRole("radio", { name: "The first send" }).click();
  await form.getByLabel("Unique id").fill("line_id");
  const created = page.waitForResponse(
    (r) =>
      r.request().method() === "POST" &&
      new URL(r.url()).pathname.endsWith("/foundry/connectors"),
  );
  await form.getByRole("button", { name: "Create and get API key" }).click();
  const source: string = (await (await created).json()).connector.id;

  // Its first key is made with it, shown once: a password field, copied and
  // never shown.
  const made = form.getByRole("group", { name: "New API key" });
  const secret = await made.locator("input").inputValue();
  expect(secret).toMatch(/^hx_ev_[0-9a-f]{64}$/);
  await expect(made).toContainText(
    "Set it as HELIX_EVENT_TOKEN where your code runs, never in a chat or a browser.",
  );
  await expect(form.getByRole("grid", { name: "API keys" })).toHaveCount(0);

  // The MCP prompt names the source and the key's variable, never a key.
  await form.getByRole("radio", { name: "Coding agent" }).click();
  await form
    .getByRole("button", { name: "Copy prompt for sending over the MCP" })
    .click();
  await expect.poll(clipboard).toContain(source);
  const prompt = await clipboard();
  expect(prompt).toContain("helix_foundry_send_pieces");
  expect(prompt).toContain("${HELIX_EVENT_TOKEN}");
  expect(prompt).not.toContain("hx_ev_");
  expect(prompt).toContain(
    `\n${eventSourceCurl({ eventsUrl: EVENTS_URL, sourceId: source })}\n`,
  );

  // Closed without Done, the source is still the step's.
  await form.getByRole("button", { name: "Close" }).click();
  await expect(form).toHaveCount(0);
  const row = sourceRow(page, "Order lines");
  await expect(row).toContainText("Waiting for its first records");
  await expect(sourceBox(row)).toBeDisabled();
  await expect(page.getByRole("button", { name: "Continue" })).toBeDisabled();

  // Pieces an agent sends reach the row without a reload, and once synced
  // the source is chosen, read through mappings.
  expect(
    (
      await mock.sendPieces(source, {
        clientToken: crypto.randomUUID(),
        pieces: PIECES,
      })
    ).status,
  ).toBe(200);
  await expect(row).toContainText(
    "3 records received; its first sync is about a minute away",
    { timeout: 15_000 },
  );
  await expect(row).toContainText(/3 records, synced/, { timeout: 15_000 });
  await expect(sourceBox(row)).toBeChecked();
  await expect(row).toContainText(MAPPINGS);

  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  await expect(
    page.getByRole("button", { name: "Edit Your data" }),
  ).toHaveAttribute("title", "Order lines (mappings)");
  const sent = page.waitForRequest(/:generate$/);
  await page.getByRole("button", { name: "Create and generate" }).click();
  const body = (await sent).postDataJSON();
  expect(body).toMatchObject({
    noConnectors: true,
    eventSources: [{ connectorId: source, mode: STRUCTURED }],
    documentSetIds: [],
  });
  expect(body.connectorIds).toBeUndefined();
  await createdOntology(page);
});

test("opens the MCP's token link on the onboarding wizard's send panel", async ({
  page,
  context,
}) => {
  await signInToNewWorkspace(page);
  const ws = await workspaceId(page);
  const source = await apiSource(page, ws, "Order lines");

  // The link create_event_source returns, in a new tab: the workspace has
  // no Data pages yet, so it opens the wizard with the source's send panel.
  const tab = await context.newPage();
  await tab.goto(`/data/connections/${source}?token=new&workspace=${ws}`);
  await expect(tab).toHaveURL(/\/ontology\/new$/);
  const dialog = tab.getByRole("dialog", {
    name: "Send records to Order lines",
  });
  const create = dialog.getByRole("button", { name: "Create an API key" });
  await expect(create).toBeFocused();
  await create.click();
  await expect(
    dialog.getByRole("group", { name: "New API key" }).locator("input"),
  ).toHaveValue(/^hx_ev_/);
  await dialog.getByRole("button", { name: "Close" }).click();
  await expect(dialog).toHaveCount(0);
  // Over the first ontology's wizard, past Get started.
  await expect(
    tab.getByRole("heading", { level: 1, name: "Your first ontology" }),
  ).toBeVisible();
  await expect(tab).toHaveURL(/\/ontology\/new$/);

  // A link to a source that is gone says so.
  await tab.goto(`/data/connections/conn_gone?token=new`);
  await expect(
    tab.getByRole("dialog", { name: "Send records" }).getByRole("alert"),
  ).toHaveText("This API source is gone.");
});

const INCIDENT = {
  incident_id: "inc-1",
  title: "Checkout latency spike",
  severity: 2,
  resolved: false,
  owner: null,
};
/** The setup's code, as shown. */
const code = (page: Page) =>
  page.getByRole("figure", { name: "Code" }).locator("pre");

test("sets an API source up on one page, from an example record to an ontology", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  await mock.configure({ eventSyncMs: 4000 });
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();

  // The picker and the palette say what it takes.
  await page.goto("/data/new");
  const tile = page
    .getByRole("region", { name: "From your app or agent" })
    .getByRole("link", { name: "API source", exact: true });
  await expect(tile).toHaveAccessibleDescription(
    "Push JSON from your own app into Foundry, over HTTP.",
  );
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("New API source");
  await expect(
    palette.getByRole("option", { name: /New API source/ }),
  ).toContainText("Push JSON from your own app");
  await page.keyboard.press("Escape");
  await tile.click();
  await expect(page).toHaveURL(/\/data\/new\/events$/);

  // First, the prompt that has a coding agent do all of it: no key, and no
  // source yet.
  await page.getByRole("button", { name: "Copy prompt" }).click();
  await expect
    .poll(clipboard)
    .toContain("# Send this app’s data to Helix Foundry");
  const prompt = await clipboard();
  expect(prompt).toContain("create_event_source");
  expect(prompt).toContain("generate_ontology");
  expect(prompt).toContain(`${EVENTS_URL}/v1/sources/<source id>/pieces`);
  expect(prompt).not.toContain("hx_ev_");

  // An example gives the fields and the unique id, as it is typed.
  const create = page.getByRole("button", { name: "Create and get API key" });
  await page.getByLabel("Name").fill("Incidents");
  await page.getByLabel("What is one record?").fill("One incident");
  await expect(create).toBeDisabled();
  const example = page.getByRole("textbox", { name: "Example record" });
  await example.fill('{"incident_id": ');
  await expect(page.getByText("That isn’t valid JSON yet.")).toBeVisible();
  await expect(create).toBeDisabled();
  await example.fill(JSON.stringify(INCIDENT));
  const fields = page.getByRole("grid", { name: "Fields" });
  await expect(fields.getByRole("row", { name: "severity" })).toContainText(
    "number",
  );
  await expect(fields.getByRole("row", { name: "owner" })).toContainText(
    "from first send",
  );
  await expect(page.getByRole("combobox", { name: "Unique id" })).toContainText(
    "incident_id",
  );
  // Step 2 previews the code, which nobody can copy yet.
  await expect(code(page)).toContainText('"title": "Checkout latency spike"');
  await expect(page.getByRole("button", { name: "Copy code" })).toHaveCount(0);

  // Creating it declares those fields, and sends nothing.
  const posted = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith("/foundry/connectors"),
  );
  await create.click();
  expect((await posted).postDataJSON()).toEqual({
    name: "Incidents",
    config: {
      events: {
        description: "One incident",
        fields: [
          { name: "incident_id", type: "string" },
          { name: "title", type: "string" },
          { name: "severity", type: "number" },
          { name: "resolved", type: "boolean" },
          { name: "owner", type: "null" },
        ],
        idField: "incident_id",
      },
    },
  });
  await expect(page).toHaveURL(/\/data\/new\/events\?source=conn_/);
  const source = new URL(page.url()).searchParams.get("source")!;
  await expect(page.getByText("Waiting for your first record")).toBeVisible();
  const secret = await page
    .getByRole("group", { name: "New API key" })
    .locator("input")
    .inputValue();
  expect(secret).toMatch(/^hx_ev_/);

  // The code is its own: its URL and unique id, and never the key.
  for (const [way, says] of [
    ["cURL", '"id": "inc-1"'],
    ["Node", "String(data.incident_id)"],
    ["Python", 'str(r["incident_id"])'],
  ] as const) {
    await page.getByRole("radio", { name: way }).click();
    await expect(code(page)).toContainText(says);
    await expect(code(page)).toContainText(
      eventSourceSendUrl({ eventsUrl: EVENTS_URL, sourceId: source }),
    );
    await page.getByRole("button", { name: "Copy code" }).click();
    await expect.poll(clipboard).toBe(await code(page).innerText());
    expect(await clipboard()).not.toContain("hx_ev_");
  }
  // A teammate gets its page, never the key.
  await page.getByRole("button", { name: "Copy for a teammate" }).click();
  await expect
    .poll(clipboard)
    .toContain(`/data/connections/${source}?workspace=ws_acme&token=new`);
  expect(await clipboard()).not.toContain("hx_ev_");

  // The first record arrives without a reload; drafting waits for its sync.
  const { incident_id: id } = INCIDENT;
  expect(
    (await mock.sendPieces(source, { pieces: [{ id, data: INCIDENT }] }))
      .status,
  ).toBe(200);
  await expect(page.getByText("1 record received")).toBeVisible({
    timeout: 15_000,
  });
  await expect(page.getByRole("group", { name: "New API key" })).toBeHidden();
  const draft = page.getByRole("button", { name: "Draft with this data" });
  await expect(draft).toBeDisabled();
  await expect(draft).toBeEnabled({ timeout: 15_000 });

  // Adding it opens Generate reading what that ontology reads, and it.
  await page.getByRole("radio", { name: "Customer contracts" }).check();
  await draft.click();
  await expect(page).toHaveURL(/\/ontology\/ont_acme_contracts\/generate\?/);
  await expect(sourceBox(sourceRow(page, "Incidents"))).toBeChecked();
  await expect(
    page
      .getByRole("list", { name: "Connectors" })
      .getByRole("checkbox", { name: /Stripe/ }),
  ).toBeChecked();

  // From its page, a new ontology starts with it alone.
  await page.goto(`/data/connections/${source}`);
  await page.getByRole("button", { name: "Add to an ontology" }).click();
  const add = page.getByRole("dialog", {
    name: "Add Incidents to an ontology",
  });
  await add.getByRole("radio", { name: "New ontology" }).check();
  await add.getByRole("button", { name: "Draft with this data" }).click();
  await expect(page).toHaveURL(/\/ontology\/new\?step=sources/);
  await expect(sourceBox(sourceRow(page, "Incidents"))).toBeChecked();
  await expect(
    page
      .getByRole("list", { name: "Connectors" })
      .getByRole("checkbox", { checked: true }),
  ).toHaveCount(0);
});

test("reads an API source's fields from a JSON schema, changes them until something is sent, and goes on after a reload", async ({
  page,
}) => {
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  await page.goto("/data/new/events");
  await page.getByLabel("Name").fill("Tickets");
  await page.getByRole("radio", { name: "A JSON schema" }).click();
  const schema = page.getByRole("textbox", { name: "JSON schema" });
  await schema.fill('{"title": "Ticket"}');
  await expect(page.getByText(/The schema needs “properties”/)).toBeVisible();
  await schema.fill(
    JSON.stringify({
      properties: {
        ticket_id: { type: "string" },
        priority: { type: ["integer", "null"] },
      },
    }),
  );
  await page.getByRole("button", { name: "Create and get API key" }).click();
  await expect(page.getByText("Tickets · 2 fields")).toBeVisible();
  const source = new URL(page.url()).searchParams.get("source")!;

  // A reload goes on on its own page: the key is gone, and one can be made.
  await page.reload();
  await expect(page).toHaveURL(new RegExp(`/data/connections/${source}$`));
  await expect(page.getByText("Waiting for your first record")).toBeVisible();
  await expect(page.getByRole("group", { name: "New API key" })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Create an API key" }),
  ).toBeVisible();
  // It knows its fields and unique id still, so the code is a body to fill in.
  await expect(code(page)).toContainText('"priority": "<number>"');
  await page.getByRole("radio", { name: "Node" }).click();
  await expect(code(page)).toContainText("String(data.ticket_id)");
  await expect(page.getByRole("combobox", { name: "Unique id" })).toHaveCount(
    0,
  );
  await page.getByRole("radio", { name: "cURL" }).click();

  // Someone else describes it meanwhile: saving the fields leaves that.
  const path = `/v1/workspaces/ws_acme/foundry/connectors/${source}`;
  const described = await page.request.patch(`/papi${path}`, {
    data: { config: { events: { description: "One ticket" } } },
    headers: {
      "x-helix-csrf": await csrfToken(page),
      origin: new URL(page.url()).origin,
    },
  });
  expect(described.status()).toBe(200);
  await page.getByRole("button", { name: /^Edit/ }).click();
  await expect(schema).toHaveValue(/"ticket_id"/);
  await schema.fill(
    JSON.stringify({
      properties: { ticket_id: { type: "string" }, open: { type: "boolean" } },
    }),
  );
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(code(page)).toContainText('"open": "<boolean>"');
  expect((await get(page, path)).connector.config.events).toMatchObject({
    description: "One ticket",
    idField: "ticket_id",
    fields: [
      { name: "open", type: "boolean" },
      { name: "ticket_id", type: "string" },
    ],
  });

  // Once a record is in, its fields are its data's: no Edit.
  expect(
    (
      await mock.sendPieces(source, {
        pieces: [{ id: "t-1", data: { ticket_id: "t-1", open: true } }],
      })
    ).status,
  ).toBe(200);
  await expect(page.getByText("1 record received")).toBeVisible({
    timeout: 15_000,
  });
  await expect(page.getByRole("button", { name: /^Edit/ })).toHaveCount(0);
  await page.getByRole("button", { name: "Go to the source" }).click();
  await expect(page.getByRole("grid", { name: "Recent sends" })).toBeVisible();
});

test("shows a member how to send to an API source nothing was sent to, without a key or an ontology to add it to", async ({
  page,
  context,
}) => {
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const source = await apiSource(page, "ws_acme", "Order lines");
  await context.clearCookies();
  await signIn(page, "alan@example.com");
  await page.goto(`/data/connections/${source}`);
  await expect(page.getByText("Waiting for your first record")).toBeVisible();
  await expect(code(page)).toContainText(source);
  await expect(
    page.getByText("An owner or admin of the workspace makes API keys."),
  ).toBeVisible();
  for (const name of [
    "Create an API key",
    "Create and get API key",
    "Draft with this data",
  ])
    await expect(page.getByRole("button", { name })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^Edit/ })).toHaveCount(0);
});

test("makes a Clay source from its tile: its steps, a token, its rows and Pieces, and a draft reading it", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();

  // Its tile is an app's, not beside the API source's.
  await page.goto("/data/new");
  const tile = page
    .getByRole("region", { name: "Applications" })
    .getByRole("link", { name: "Clay", exact: true });
  await expect(tile).toHaveAccessibleDescription(
    "Rows of your Clay tables, sent by an HTTP API column as they’re enriched",
  );
  await expect(tile).toHaveAttribute("href", /\/data\/new\/clay$/);
  await expect(
    page
      .getByRole("region", { name: "From your app or agent" })
      .getByRole("link", { name: "Clay", exact: true }),
  ).toHaveCount(0);

  // The tile opens its form: a Clay source's, with its key column and text
  // field.
  await tile.click();
  await expect(page).toHaveURL(/\/data\/new\/clay$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Clay" }),
  ).toBeVisible();
  const form = addData(page);
  await expect(form).toContainText(
    "A Clay table sends it each row as a record, through an HTTP API column",
  );
  await form.getByLabel("Name").fill("Clay companies");
  await form.getByLabel("Key column (optional)").fill("Domain");
  await form.getByLabel("Text field (optional)").fill("summary");
  const created = page.waitForResponse(
    (r) =>
      r.request().method() === "POST" &&
      new URL(r.url()).pathname.endsWith("/foundry/connectors"),
  );
  await form.getByRole("button", { name: "Create Clay source" }).click();
  const made = await (await created).json();
  expect(made.connector.kind).toBe("clay");
  expect(made.connector.config.clay).toMatchObject({
    keyColumn: "Domain",
    textField: "summary",
  });
  const source: string = made.connector.id;

  // Its send step: the tokens, then Clay's steps for its key column and text
  // field, no agent prompt or curl.
  const clay = form.getByRole("region", { name: "Send from Clay" });
  await expect(clay).toBeVisible();
  await expect(form.getByRole("button", { name: "Copy prompt" })).toHaveCount(
    0,
  );
  await expect(
    form.getByRole("region", { name: "Send over HTTP" }),
  ).toHaveCount(0);
  const url = eventSourceSendUrl({ eventsUrl: EVENTS_URL, sourceId: source });
  await expect(
    clay.getByRole("figure", { name: "Endpoint" }).locator("pre"),
  ).toHaveText(url);
  await clay.getByRole("button", { name: "Copy endpoint" }).click();
  await expect.poll(clipboard).toBe(url);
  const body = clayBodyExample({ keyColumn: "Domain", textField: "summary" });
  expect(body).toContain("/Domain");
  await expect(
    clay.getByRole("figure", { name: "Body" }).locator("pre"),
  ).toHaveText(body);
  await clay.getByRole("button", { name: "Copy body" }).click();
  await expect.poll(clipboard).toBe(body);
  for (const line of [
    "your Domain column",
    "Never put the key in the column’s own headers",
    "Turn on the option to leave empty fields out of the request",
    "Keep existing results",
    "A row you delete in Clay stays in Foundry",
    "Foundry reads each record’s summary as a document",
    "at most 5 requests every 1,000 ms",
  ])
    await expect(clay).toContainText(line);
  // A token made here shows once, and never in Clay's steps.
  await form.getByRole("button", { name: "Create an API key" }).click();
  const secret = await form
    .getByRole("group", { name: "New API key" })
    .locator("input")
    .inputValue();
  expect(secret).toMatch(/^hx_ev_[0-9a-f]{64}$/);
  expect(await clay.innerText()).not.toContain(secret);
  await form.getByRole("button", { name: "Done" }).first().click();
  await form.getByRole("button", { name: "Done" }).click();
  await expect(page).toHaveURL(new RegExp(`/data/connections/${source}$`));

  // Its page is Clay's: the kind, its actions and its send panel.
  await expect(
    page.getByRole("heading", { level: 1, name: "Clay companies" }),
  ).toBeVisible();
  await expect(detail(page, "Connector")).toHaveText("Clay");
  await expect(
    page.getByRole("button", { name: "Clay source actions" }),
  ).toBeVisible();
  const send = page.getByRole("region", { name: "Send records" });
  await expect(send).toContainText(
    "A Clay table’s HTTP API column sends each row as a record",
  );
  await expect(
    send.getByRole("region", { name: "Send from Clay" }),
  ).toBeVisible();

  // Rows Clay sends (mock.sendPieces stands in for its column) reach the
  // page without a reload, and its text field makes them its Pieces.
  const rows = [
    { domain: "acme.example", company: "Acme", summary: "Acme makes anvils." },
    { domain: "globex.example", company: "Globex", summary: "Globex sells." },
    {
      domain: "initech.example",
      company: "Initech",
      summary: "Initech codes.",
    },
  ];
  expect(
    (
      await mock.sendPieces(source, {
        pieces: rows.map((data) => ({ id: data.domain, data })),
      })
    ).status,
  ).toBe(200);
  await expect(page.locator(".hf-page-header")).toContainText(
    /3 records, synced/,
    { timeout: 15_000 },
  );
  const set = await piecesOf(page, "ws_acme", source, 3);
  const sets = (await get(page, "/v1/workspaces/ws_acme/foundry/document-sets"))
    .sets as FoundryDocumentSet[];
  expect(sets.find((s) => s.id === set)?.connector).toMatchObject({
    connectorId: source,
    connectorKind: "clay",
    stream: "pieces",
  });

  // Generate offers it among the API sources, and reads it by extraction.
  await page.goto("/ontology/ont_acme_contracts/generate");
  await page.getByLabel("Goal").fill("Enriched companies");
  const row = sourceRow(page, "Clay companies");
  await expect(row).toContainText(/3 records, synced/);
  await expect(row).toContainText(
    "Text field summary · 3 of 500 records as documents",
  );
  await row.getByRole("radio", { name: "Entity extraction" }).click();
  await sourceBox(row).check();
  const sent = page.waitForRequest(/ont_acme_contracts:generate$/);
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  expect((await sent).postDataJSON()).toMatchObject({
    goal: "Enriched companies",
    eventSources: [{ connectorId: source, mode: EXTRACTION }],
    documentSetIds: [],
  });
});

test("opens Clay from the MCP's link and the palette, sets its text field on its page and edits its key column", async ({
  page,
}) => {
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();

  // The MCP's helix_foundry_connect links /data?add=clay: Clay's form.
  await page.goto("/data?add=clay");
  await expect(page).toHaveURL(/\/data\/new\/clay$/);
  await expect(
    addData(page).getByRole("button", { name: "Create Clay source" }),
  ).toBeVisible();

  // The palette's New Clay source opens the same form.
  await page.goto("/data");
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("New Clay source");
  await palette.getByRole("option", { name: /New Clay source/ }).click();
  await expect(page).toHaveURL(/\/data\/new\/clay$/);
  await expect(
    addData(page).getByRole("button", { name: "Create Clay source" }),
  ).toBeVisible();

  // A Clay source made without a text field, with rows sent.
  const source: string = (
    await postToWfe(page, "/v1/workspaces/ws_acme/foundry/connectors", {
      name: "Clay companies",
      config: { clay: { keyColumn: "Domain" } },
    })
  ).connector.id;
  expect(
    (
      await mock.sendPieces(source, {
        pieces: [
          {
            id: "acme.example",
            data: { domain: "acme.example", summary: "Acme makes anvils." },
          },
          {
            id: "globex.example",
            data: { domain: "globex.example", summary: "Globex sells." },
          },
        ],
      })
    ).status,
  ).toBe(200);
  await page.goto(`/data/connections/${source}`);
  await expect(page.locator(".hf-page-header")).toContainText(
    /2 records, synced/,
    { timeout: 15_000 },
  );

  // Its text field is chosen on its page, sent under its own kind.
  const docs = page.getByRole("region", { name: "Documents", exact: true });
  await expect(
    docs.getByRole("heading", { name: "No text field" }),
  ).toBeVisible();
  const patched = () =>
    page.waitForRequest(
      (r) =>
        r.method() === "PATCH" && r.url().endsWith(`/connectors/${source}`),
    );
  await choose(docs.getByRole("combobox", { name: "Text field" }), /^summary/);
  await docs.getByRole("button", { name: "Save text field" }).click();
  const saved = patched();
  await page
    .getByRole("dialog", { name: "Use summary as the text field?" })
    .getByRole("button", { name: "Save text field" })
    .click();
  expect((await saved).postDataJSON()).toEqual({
    config: { clay: { textField: "summary" } },
  });
  await expect(page.getByText("Text field saved")).toBeVisible();
  await expect(detail(page, "Text field")).toHaveText("summary");
  await piecesOf(page, "ws_acme", source, 2);

  // Edit Clay source changes its key column alone, and its send panel's
  // body follows.
  await page.getByRole("button", { name: "Clay source actions" }).click();
  await page.getByRole("menuitem", { name: "Edit Clay source" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Clay companies" });
  await edit.getByLabel("Key column (optional)").fill("Website");
  const keyed = patched();
  await edit.getByRole("button", { name: "Save changes" }).click();
  expect((await keyed).postDataJSON()).toEqual({
    config: { clay: { keyColumn: "Website" } },
  });
  await expect(page.getByText("Clay source saved")).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: "Send records" })
      .getByRole("region", { name: "Send from Clay" })
      .getByRole("figure", { name: "Body" })
      .locator("pre"),
  ).toHaveText(clayBodyExample({ keyColumn: "Website", textField: "summary" }));
  await expect(detail(page, "Text field")).toHaveText("summary");
});

test("manages an API source in the Data area: fields, refusals, tokens and delete", async ({
  page,
}) => {
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  // The palette's New API source opens its form.
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("New API source");
  await palette.getByRole("option", { name: /New API source/ }).click();
  await expect(page).toHaveURL(/\/data\/new\/events$/);
  const form = addData(page);
  await form.getByLabel("Name").fill("Order lines");
  await form.getByRole("radio", { name: "The first send" }).click();
  await form.getByLabel("Unique id").fill("line_id");
  await form.getByRole("button", { name: "Create and get API key" }).click();
  await expect(page).toHaveURL(/\?source=conn_/);
  const source = new URL(page.url()).searchParams.get("source")!;
  // Its own page goes on with the setup until something is sent; its details
  // are a menu away.
  await page.goto(`/data/connections/${source}`);
  await expect(page.getByText("Waiting for your first record")).toBeVisible();
  await page.getByRole("button", { name: "API source actions" }).click();
  await page.getByRole("menuitem", { name: "Show its details" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Order lines" }),
  ).toBeVisible();

  // It has no Sync, and Applications lists it.
  await expect(page.getByRole("button", { name: "Sync now" })).toHaveCount(0);
  await expect(
    explorer(page).getByRole("link", { name: /^Applications/ }),
  ).toHaveAttribute("aria-current", "true");

  const header = page.locator(".hf-page-header");
  const fields = page.getByRole("grid", { name: "Fields" });
  const field = (name: string) => fields.getByRole("row", { name });
  await expect(header).toContainText("Waiting for its first records");
  await expect(
    page.getByRole("heading", { name: "No fields yet" }),
  ).toBeVisible();

  // Its fields are learned from what is sent, each with its first type.
  expect(
    (
      await mock.sendPieces(source, {
        pieces: [{ id: "line-1", data: { sku: "A1", qty: 2 } }],
      })
    ).status,
  ).toBe(200);
  await expect(header).toContainText(/1 record, synced/, { timeout: 15_000 });
  await expect(field("sku")).toContainText("string");
  await expect(field("qty")).toContainText("number");
  await expect(field("price")).toHaveCount(0);
  expect(
    (
      await mock.sendPieces(source, {
        pieces: [{ id: "line-2", data: { sku: "B2", qty: 1, price: 20 } }],
      })
    ).status,
  ).toBe(200);
  await page.reload();
  await expect(field("price")).toContainText("number");
  await expect(header).toContainText(/2 records, synced/, { timeout: 15_000 });
  await expect(
    page.getByRole("list", { name: "Synced tables" }).getByRole("link"),
  ).toContainText("2 rows");

  // A field keeps its type: a send that changes it is refused whole.
  const conflict = await mock.sendPieces(source, {
    pieces: [{ id: "line-3", data: { sku: "C3", qty: "two" } }],
  });
  expect(conflict.status).toBe(400);
  expect(conflict.body.message).toBe(
    'piece 1 (id "line-3"): "qty" is a string; this source holds "qty" as a number',
  );
  // A client token retries its own send, never another.
  const clientToken = "e2e-order-lines-send-0001";
  const first = { clientToken, pieces: [{ id: "line-4", data: { qty: 3 } }] };
  expect((await mock.sendPieces(source, first)).body.replayed).toBe(false);
  expect((await mock.sendPieces(source, first)).body.replayed).toBe(true);
  const reused = await mock.sendPieces(source, {
    clientToken,
    pieces: [{ id: "line-5", data: { qty: 4 } }],
  });
  expect(reused.status).toBe(400);
  expect(reused.body.message).toBe(
    `client_token "${clientToken}" was already used for a different send; use a new client_token for new pieces`,
  );
  // Three sends stored, the replay and the refusals none.
  await page.reload();
  await expect(header).toContainText(/3 records, synced/, { timeout: 15_000 });
  await expect(
    page.getByRole("grid", { name: "Recent sends" }).getByRole("row"),
  ).toHaveCount(4);

  // A token made here, then revoked.
  const send = page.getByRole("region", { name: "Send records" });
  await send.getByRole("button", { name: "Create an API key" }).click();
  const secret = await send
    .getByRole("group", { name: "New API key" })
    .locator("input")
    .inputValue();
  await send.getByRole("button", { name: "Done" }).click();
  const prefix = `${secret.slice(0, 12)}…`;
  await send.getByRole("button", { name: `Revoke ${prefix}` }).click();
  await page
    .getByRole("dialog", { name: `Revoke ${prefix}?` })
    .getByRole("button", { name: "Revoke key" })
    .click();
  await expect(page.getByText("API key revoked")).toBeVisible();
  // Listed still, without Revoke.
  await expect(
    send.getByRole("button", { name: `Revoke ${prefix}` }),
  ).toHaveCount(0);
  await expect(send.getByRole("grid", { name: "API keys" })).toContainText(
    prefix,
  );

  // Deleting it leaves the Data page without it.
  await page.getByRole("button", { name: "API source actions" }).click();
  await page.getByRole("menuitem", { name: "Delete API source" }).click();
  await page
    .getByRole("dialog", { name: "Delete “Order lines”?" })
    .getByRole("button", { name: "Delete API source" })
    .click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(page.getByText("API source deleted")).toBeVisible();
  await expect(
    page.getByRole("grid", { name: "Connections" }).getByText("Order lines"),
  ).toHaveCount(0);
});

test("generates from an API source beside Stripe, and Try again keeps it", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 300, ontologyOutcome: "fail" });
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const source = await apiSource(page, "ws_acme", "Order lines", PIECES);

  await page.goto("/ontology/ont_acme_contracts/generate");
  await page.getByLabel("Goal").fill("Billing health");
  const connectors = page.getByRole("list", { name: "Connectors" });
  await connectors.getByRole("checkbox", { name: /Shop database/ }).uncheck();
  const row = sourceRow(page, "Order lines");
  await expect(row).toContainText(/3 records, synced/);
  // Not chosen until checked: the current version reads none.
  await expect(sourceBox(row)).not.toBeChecked();
  await sourceBox(row).check();
  await expect(row).toContainText(MAPPINGS);
  const sent = page.waitForRequest(/ont_acme_contracts:generate$/);
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  expect((await sent).postDataJSON()).toEqual({
    goal: "Billing health",
    connectorIds: ["conn_acme_stripe"],
    eventSources: [{ connectorId: source, mode: STRUCTURED }],
    documentSetIds: [],
  });

  await expect(page.getByText("The draft failed")).toBeVisible({
    timeout: 15_000,
  });
  await page.getByRole("link", { name: "Try again" }).click();
  await expect(page.getByLabel("Goal")).toHaveValue("Billing health");
  await expect(
    connectors.getByRole("checkbox", { name: /Stripe/ }),
  ).toBeChecked();
  await expect(
    connectors.getByRole("checkbox", { name: /Shop database/ }),
  ).not.toBeChecked();
  await expect(sourceBox(row)).toBeChecked();
  const again = page.waitForRequest(/ont_acme_contracts:generate$/);
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  expect((await again).postDataJSON()).toMatchObject({
    connectorIds: ["conn_acme_stripe"],
    eventSources: [{ connectorId: source, mode: STRUCTURED }],
  });
});

test("shows a member an API source and its tokens without changes", async ({
  page,
  context,
}) => {
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const source = await apiSource(page, "ws_acme", "Order lines", PIECES);
  const { prefix } = (
    await postToWfe(
      page,
      `/v1/workspaces/ws_acme/foundry/connectors/${source}/tokens`,
      {},
    )
  ).token;

  await context.clearCookies();
  await signIn(page, "alan@example.com");
  await page.goto(`/data/connections/${source}`);
  await expect(
    page.getByRole("heading", { level: 1, name: "Order lines" }),
  ).toBeVisible();
  await expect(page.locator(".hf-page-header")).toContainText(
    /3 records, synced/,
  );
  const send = page.getByRole("region", { name: "Send records" });
  const tokens = send.getByRole("grid", { name: "API keys" });
  await expect(
    tokens.getByRole("row", { name: new RegExp(prefix) }),
  ).toContainText("Live");
  await expect(send).toContainText(
    "An owner or admin of the workspace makes API keys.",
  );
  await expect(
    page.getByRole("button", { name: "Create an API key" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: /^Revoke hx_ev_/ }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "API source actions" }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Add data" })).toHaveCount(0);

  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("New API source");
  await expect(
    palette.getByRole("option", { name: /New API source/ }),
  ).toHaveCount(0);
});

test("chooses an API source's text field in the onboarding wizard, and drafts from its pieces by extraction", async ({
  page,
}) => {
  await signInToNewWorkspace(page);
  const ws = await workspaceId(page);
  const source = await apiSource(page, ws, "Replies", REPLIES);
  await startFirstOntology(page);
  const row = sourceRow(page, "Replies");
  await expect(row).toContainText(/3 records, synced/);

  // Without a text field it starts as mappings; extraction can't be chosen.
  const modes = row.getByRole("radiogroup", {
    name: "How the ontology reads Replies",
  });
  await expect(
    modes.getByRole("radio", { name: "Structured mappings" }),
  ).toHaveAttribute("aria-checked", "true");
  await modes.getByRole("radio", { name: "Entity extraction" }).click();
  await expect(row).toContainText(EXTRACTS);
  await expect(row).toContainText("It has no text field yet");
  await expect(sourceBox(row)).toBeDisabled();

  // Chosen in place: the confirm says what it costs, and the sync it queues
  // makes the pieces documents, so the row can be checked.
  await row.getByRole("button", { name: "Choose its text field" }).click();
  await choose(row.getByRole("combobox", { name: "Text field" }), /^reply/);
  await row.getByRole("button", { name: "Save text field" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Use reply as the text field?",
  });
  await expect(confirm).toContainText(REREAD);
  await confirm.getByRole("button", { name: "Save text field" }).click();
  await expect(page.getByText("Text field saved")).toBeVisible();
  await expect(row).toContainText(
    "Text field reply · 3 of 500 records as documents",
    { timeout: 15_000 },
  );
  await expect(sourceBox(row)).toBeEnabled();
  await sourceBox(row).check();

  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  await expect(
    page.getByRole("button", { name: "Edit Your data" }),
  ).toHaveAttribute("title", "Replies (extraction)");
  const sent = page.waitForRequest(/:generate$/);
  await page.getByRole("button", { name: "Create and generate" }).click();
  const body = (await sent).postDataJSON();
  // Its own set goes with the source, never among the sets.
  expect(body).toMatchObject({
    noConnectors: true,
    eventSources: [{ connectorId: source, mode: EXTRACTION }],
    documentSetIds: [],
  });
  expect(body.connectorIds).toBeUndefined();
  await createdOntology(page);
});

test("chooses an API source's text field on its page: its Pieces, this month's spend, a description alone, and a live sync's refusal", async ({
  page,
}) => {
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const source = await apiSource(page, "ws_acme", "Replies", REPLIES);
  await page.goto(`/data/connections/${source}`);
  const docs = page.getByRole("region", { name: "Documents", exact: true });
  await expect(
    docs.getByRole("heading", { name: "No text field" }),
  ).toBeVisible();
  await expect(detail(page, "Text field")).toHaveText("None");

  // The confirm says what it re-reads and what that costs; only the text
  // field is sent.
  const patched = () =>
    page.waitForRequest(
      (r) =>
        r.method() === "PATCH" && r.url().endsWith(`/connectors/${source}`),
    );
  await choose(docs.getByRole("combobox", { name: "Text field" }), /^reply/);
  await docs.getByRole("button", { name: "Save text field" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Use reply as the text field?",
  });
  await expect(confirm).toContainText(REREAD);
  const saved = patched();
  await confirm.getByRole("button", { name: "Save text field" }).click();
  expect((await saved).postDataJSON()).toEqual({
    config: { events: { textField: "reply" } },
  });
  await expect(page.getByText("Text field saved")).toBeVisible();
  await expect(detail(page, "Text field")).toHaveText("reply");
  // Its sync makes the pieces documents of its own set, N of 500, and
  // says what extracting them has spent this month.
  await expect(
    docs
      .getByRole("list", { name: "Document sets" })
      .getByRole("listitem", { name: "Pieces" }),
  ).toContainText("3 of 500 records", { timeout: 15_000 });
  await expect(detail(page, "Extraction")).toContainText(
    "$0.00 of $5.00 this month",
  );

  // A description alone leaves the text field.
  await page.getByRole("button", { name: "API source actions" }).click();
  await page.getByRole("menuitem", { name: "Edit API source" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Replies" });
  await edit
    .getByLabel("Description (optional)")
    .fill("A reply our support agent sent.");
  const described = patched();
  await edit.getByRole("button", { name: "Save changes" }).click();
  expect((await described).postDataJSON()).toEqual({
    config: { events: { description: "A reply our support agent sent." } },
  });
  await expect(page.getByText("API source saved")).toBeVisible();
  await expect(detail(page, "Description")).toHaveText(
    "A reply our support agent sent.",
  );
  await expect(detail(page, "Text field")).toHaveText("reply");

  // While a sync of it is live, a change is refused with the WFE's words,
  // and nothing changes.
  await mock.configure({ eventSyncMs: 60_000 });
  expect(
    (
      await mock.sendPieces(source, {
        pieces: [{ id: "t-4", data: { reply: "Late.", body: "Late." } }],
      })
    ).status,
  ).toBe(200);
  await choose(docs.getByRole("combobox", { name: "Text field" }), /^body/);
  await docs.getByRole("button", { name: "Save text field" }).click();
  await page
    .getByRole("dialog", { name: "Use body as the text field?" })
    .getByRole("button", { name: "Save text field" })
    .click();
  await expect(docs.getByRole("alert")).toHaveText(
    "A sync of this API source is running; change its text field in a minute.",
  );
  await page.reload();
  await expect(detail(page, "Text field")).toHaveText("reply");
});

test("generates from a version that read an API source by extraction, keeps it on Try again, and never lists its Pieces among the sets", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 300 });
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const source = await apiSource(page, "ws_acme", "Replies", REPLIES, "reply");
  const pieces = await piecesOf(page, "ws_acme", source, 3);
  await currentFrom(page, source);
  await mock.configure({ ontologyOutcome: "fail" });

  // Generate starts from what the current version's generation read.
  await page.goto("/ontology/ont_acme_contracts/generate");
  await page.getByLabel("Goal").fill("Support health");
  const row = sourceRow(page, "Replies");
  const extraction = row.getByRole("radio", { name: "Entity extraction" });
  await expect(sourceBox(row)).toBeChecked();
  await expect(extraction).toHaveAttribute("aria-checked", "true");
  await expect(row).toContainText(EXTRACTS);
  await expect(row).toContainText(
    "Text field reply · 3 of 500 records as documents",
  );
  // Its Pieces are the source's, never a set to choose.
  const sets = page.getByRole("list", { name: "Document sets" });
  await expect(sets).toBeVisible();
  await expect(sets).not.toContainText("Pieces");
  await expect(page.getByRole("list", { name: "Replies sets" })).toHaveCount(0);
  const sent = page.waitForRequest(/ont_acme_contracts:generate$/);
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  const body = (await sent).postDataJSON();
  expect(body).toMatchObject({
    goal: "Support health",
    eventSources: [{ connectorId: source, mode: EXTRACTION }],
  });
  expect(body.documentSetIds).not.toContain(pieces);

  await expect(page.getByText("The draft failed")).toBeVisible({
    timeout: 15_000,
  });
  await page.getByRole("link", { name: "Try again" }).click();
  await expect(page.getByLabel("Goal")).toHaveValue("Support health");
  await expect(sourceBox(row)).toBeChecked();
  await expect(extraction).toHaveAttribute("aria-checked", "true");
  const again = page.waitForRequest(/ont_acme_contracts:generate$/);
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  const retried = (await again).postDataJSON();
  expect(retried).toMatchObject({
    eventSources: [{ connectorId: source, mode: EXTRACTION }],
  });
  expect(retried.documentSetIds).not.toContain(pieces);
});

test("pauses an API source once its allowance is spent: its spend line says so, and a load no one started holds its pieces with its own message", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 300, loadStepMs: 200 });
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const source = await apiSource(page, "ws_acme", "Replies", REPLIES, "reply");
  await piecesOf(page, "ws_acme", source, 3);
  const versionId = await currentFrom(page, source);
  // A person's load of it reads the pieces, and is current.
  const { load } = await postToWfe(page, `${O}/loads`, {
    versionId,
    clientToken: crypto.randomUUID(),
  });
  await expect
    .poll(async () => (await get(page, `${O}/loads/${load.id}`)).load.status, {
      timeout: 15_000,
    })
    .toBe("ready");

  await mock.configure({ eventSetAllowanceSpent: true });
  await page.goto(`/data/connections/${source}`);
  const until = nextMonth();
  await expect(detail(page, "Extraction")).toContainText(
    "$5.00 of $5.00 this month",
  );
  await expect(detail(page, "Extraction")).toContainText(
    `Paused until ${until}: its syncs add no new records as documents until then, so ontologies keep the records they have.`,
  );

  // A text field's change is the person's sync, which writes even now; the
  // extract it owes is no one's, and holds the pieces back.
  const docs = page.getByRole("region", { name: "Documents", exact: true });
  await choose(docs.getByRole("combobox", { name: "Text field" }), /^body/);
  await docs.getByRole("button", { name: "Save text field" }).click();
  const confirm = page.getByRole("dialog", {
    name: "Use body as the text field?",
  });
  await expect(confirm).toContainText(
    `Foundry re-reads this API source’s newest 500 records. Its extraction is paused until ${until}, so ontologies read the new text from then, or from a load a person starts. Customer contracts reads them.`,
  );
  await confirm.getByRole("button", { name: "Save text field" }).click();
  await expect(page.getByText("Text field saved")).toBeVisible();
  await expect
    .poll(
      async () =>
        (await get(page, `${O}/loads/${load.id}`)).load.jobs?.[0]?.status,
      { timeout: 15_000 },
    )
    .toBe("budget_exhausted");

  await page.goto(`/ontology/ont_acme_contracts/loads/${load.id}`);
  await expect(page.getByText("It stopped at the spending cap")).toBeVisible();
  await expect(
    page.getByText(
      'The API source "Replies" spent its $5.00 of this month\'s extraction by work no one started; its newest pieces wait for next month or a load a person starts.',
      { exact: true },
    ),
  ).toBeVisible();
});

test("shows a member an API source's text field, Pieces and spend without changes", async ({
  page,
  context,
}) => {
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const source = await apiSource(page, "ws_acme", "Replies", REPLIES, "reply");
  await piecesOf(page, "ws_acme", source, 3);

  await context.clearCookies();
  await signIn(page, "alan@example.com");
  await page.goto(`/data/connections/${source}`);
  await expect(
    page.getByRole("heading", { level: 1, name: "Replies" }),
  ).toBeVisible();
  await expect(detail(page, "Text field")).toHaveText("reply");
  await expect(detail(page, "Extraction")).toContainText(
    "$0.00 of $5.00 this month",
  );
  const docs = page.getByRole("region", { name: "Documents", exact: true });
  await expect(
    docs
      .getByRole("list", { name: "Document sets" })
      .getByRole("listitem", { name: "Pieces" }),
  ).toContainText("3 of 500 records");
  await expect(docs.getByRole("combobox", { name: "Text field" })).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("button", { name: "Save text field" }),
  ).toHaveCount(0);
});
