import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import type {
  Connector,
  ConnectorSync,
  EventsConnectorConfig,
  FoundryDocumentSet,
  ListFoundryEventBatchesResponse,
} from "@/shared/wfe";
import {
  restWindowed,
  restTarget,
  AMAZON_MARKETPLACES,
  addableKinds,
  catalogSlug,
  featuredFirst,
  EVENT_CAPACITY_WARNING,
  EVENT_SET_DEFAULTS,
  KINDS,
  MAX_NAME_BYTES,
  canLeaveTablesOut,
  configKind,
  configKey,
  exclusionChoices,
  exclusionProblem,
  leftOutTables,
  withLeftOut,
  connectorBadge,
  atlassianSite,
  databuddyWebsites,
  dealhubHost,
  dealhubInstanceOf,
  driveFolderIds,
  driveFolders,
  cdcLine,
  cdcMethod,
  emptyForm,
  manualOnly,
  newConnection,
  eventCapacity,
  eventSourceLine,
  eventSourceState,
  eventSourceWaiting,
  eventsConfig,
  eventsTable,
  formFromConfig,
  formatBytes,
  gatewaySettings,
  githubRepos,
  credentialName,
  hasCredential,
  hasTableChoice,
  fixedTables,
  SEVDESK_TABLES,
  testTables,
  isDatabase,
  isEventSource,
  isGatewaySource,
  isHanaCloudHost,
  isKnownKind,
  isLiveSync,
  liveSyncs,
  keyLabel,
  keySummary,
  kindFolders,
  lastSyncedAt,
  parseS3Uri,
  pausedReason,
  picked,
  piecesSet,
  previewGrid,
  redshiftEndpoint,
  redshiftPermissionsPolicy,
  redshiftRoleUser,
  referencesTo,
  relatedTables,
  rowTotal,
  s3PermissionsPolicy,
  setFolders,
  s3TrustPolicy,
  setHolding,
  missedNotice,
  setLimitNotice,
  setSpend,
  mongodbHost,
  mongodbSignIn,
  amazonSummary,
  amazonDated,
  AMAZON_OPTIONAL_TABLES,
  convexHost,
  shopifyStore,
  googleAdsCustomer,
  parseCursorColumns,
  keyProject,
  parseKeyColumns,
  sharepointConfig,
  sourceSummary,
  splitRedshiftEndpoint,
  suggestedName,
  signInConfig,
  notionRowsProblem,
  syncBadge,
  syncProgress,
  syncSummary,
  cancelledNote,
  CANCELLED_SYNC_NOTE,
  CANCELLED_UNRUN_NOTE,
  tableRows,
  tableSelection,
  textFieldChoices,
  textFieldConfirm,
  textFieldProblem,
  noTlsLabel,
  tlsHint,
  toConfig,
  type ConnectionForm,
} from "@/web/areas/data/model";
import * as rules from "../../mock/event-pieces";

// The Data area's logic: kinds, sync badges, API sources' states,
// capacity, text fields and documents, the credential forms and the configs
// they send, and how synced tables link.

const sync = (s: Partial<ConnectorSync>): ConnectorSync => ({ id: "s", ...s });
const connector = (c: Partial<Connector>): Connector => ({
  id: "c",
  kind: "stripe",
  ...c,
});

describe("kinds and roles", () => {
  it("knows the WFE's kinds, which are databases and which offer tables", () => {
    expect(KINDS).toEqual([
      "stripe",
      "workos",
      "posthog",
      "github",
      "linear",
      "calcom",
      "granola",
      "slack",
      "notion",
      "google",
      "databuddy",
      "attio",
      "postgres",
      "mysql",
      "s3",
      "sqlserver",
      "snowflake",
      "bigquery",
      "clickhouse",
      "mongodb",
      "oracle",
      "redshift",
      "databricks",
      "sap_hana",
      "salesforce",
      "atlassian",
      "microsoft365",
      "powerbi",
      "hubspot",
      "convex",
      "shopify",
      "klaviyo",
      "meta_ads",
      "google_ads",
      "microsoft_ads",
      "amazon_seller",
      "triple_whale",
      "paypal",
      "mollie",
      "sevdesk",
      "dealhub",
      "apollo",
      "rest",
      "ebay",
      "clay",
      "events",
      "sharepoint_server",
    ]);
    expect(isKnownKind("oracle")).toBe(true);
    expect(isDatabase("oracle")).toBe(false);
    expect(isKnownKind("redshift")).toBe(true);
    expect(isDatabase("redshift")).toBe(false);
    expect(isKnownKind("sap_hana")).toBe(true);
    expect(isDatabase("sap_hana")).toBe(false);
    expect(isKnownKind("salesforce")).toBe(true);
    expect(isKnownKind("databricks")).toBe(true);
    expect(isDatabase("databricks")).toBe(false);
    expect(isDatabase("salesforce")).toBe(false);
    expect(isKnownKind("atlassian")).toBe(true);
    expect(isDatabase("atlassian")).toBe(false);
    expect(isKnownKind("microsoft365")).toBe(true);
    expect(isDatabase("microsoft365")).toBe(false);
    expect(isKnownKind("powerbi")).toBe(true);
    expect(isDatabase("powerbi")).toBe(false);
    expect(isKnownKind("databuddy")).toBe(true);
    expect(isDatabase("databuddy")).toBe(false);
    expect(isKnownKind("attio")).toBe(true);
    expect(isDatabase("attio")).toBe(false);
    expect(isKnownKind("events")).toBe(true);
    expect(isKnownKind("google")).toBe(true);
    expect(isKnownKind("gdrive")).toBe(false);
    expect(isDatabase("notion")).toBe(false);
    expect(isKnownKind("posthog")).toBe(true);
    expect(isKnownKind("s3")).toBe(true);
    expect(isKnownKind("calcom")).toBe(true);
    expect(isKnownKind("cal_com")).toBe(false);
    expect(isDatabase("granola")).toBe(false);
    expect(isKnownKind("hubspot")).toBe(true);
    expect(isDatabase("hubspot")).toBe(false);
    expect(isKnownKind("convex")).toBe(true);
    expect(isDatabase("convex")).toBe(false);
    expect(isKnownKind("shopify")).toBe(true);
    expect(isDatabase("shopify")).toBe(false);
    expect(isKnownKind("klaviyo")).toBe(true);
    expect(isDatabase("klaviyo")).toBe(false);
    expect(isKnownKind("meta_ads")).toBe(true);
    expect(isDatabase("meta_ads")).toBe(false);
    expect(isKnownKind("google_ads")).toBe(true);
    expect(isDatabase("google_ads")).toBe(false);
    expect(isKnownKind("amazon_seller")).toBe(true);
    expect(isDatabase("amazon_seller")).toBe(false);
    expect(isKnownKind("sevdesk")).toBe(true);
    expect(isDatabase("sevdesk")).toBe(false);
    expect(isKnownKind("ebay")).toBe(true);
    expect(isDatabase("ebay")).toBe(false);
    expect(isKnownKind("dealhub")).toBe(true);
    expect(isDatabase("dealhub")).toBe(false);
    expect(isKnownKind("apollo")).toBe(true);
    expect(isDatabase("apollo")).toBe(false);
    expect(isKnownKind("pipedrive")).toBe(false);
    expect(isDatabase("mysql")).toBe(true);
    expect(isDatabase("postgres")).toBe(true);
    expect(isDatabase("stripe")).toBe(false);
    expect(isDatabase("s3")).toBe(false);
    expect(isDatabase("sqlserver")).toBe(true);
    expect(isDatabase("clickhouse")).toBe(false);
    expect(isDatabase("mongodb")).toBe(false);
    expect(KINDS.filter(hasTableChoice)).toEqual([
      "notion",
      "postgres",
      "mysql",
      "s3",
      "sqlserver",
      "snowflake",
      "bigquery",
      "clickhouse",
      "mongodb",
      "oracle",
      "redshift",
      "databricks",
      "sap_hana",
      "powerbi",
      "convex",
      "sevdesk",
    ]);
  });

  it("knows a SharePoint Server connection by its kind, and tells its gateway where to push", () => {
    expect(KINDS.filter(isGatewaySource)).toEqual(["sharepoint_server"]);
    expect(KINDS.at(-1)).toBe("sharepoint_server");
    expect(isGatewaySource("sharepoint")).toBe(false);
    expect(isEventSource("sharepoint_server")).toBe(false);
    const c: Connector = {
      id: "c",
      kind: "sharepoint_server",
      config: { sharepointServer: { description: "Finance" } },
    };
    expect(sharepointConfig(c)).toEqual({ description: "Finance" });
    expect(sharepointConfig({ id: "s", kind: "stripe" })).toEqual({});
    // The gateway reads a foundry key in config.json and its token from
    // secrets.env, not environment variables of Foundry's naming.
    const settings = gatewaySettings("https://ingest.helix-db.com/", "conn_1");
    expect(JSON.parse(settings.config)).toEqual({
      foundry: { url: "https://ingest.helix-db.com", connection: "conn_1" },
    });
    expect(settings).toEqual({
      config:
        '{\n  "foundry": {\n    "url": "https://ingest.helix-db.com",\n    "connection": "conn_1"\n  }\n}',
      secrets: "SP_MCP_FOUNDRY_TOKEN=<API key>",
      host: "ingest.helix-db.com",
    });
    // The host (and port) the gateway's network must reach, without the
    // scheme or path; none without a door.
    expect(
      gatewaySettings("https://ingest.dev.helix-db.com:8443/v1", "c").host,
    ).toBe("ingest.dev.helix-db.com:8443");
    expect(gatewaySettings("", "c").host).toBe("");
  });

  it("knows an event source (an API or Clay source) by its kind alone", () => {
    expect(KINDS.filter(isEventSource)).toEqual(["clay", "events"]);
    expect(isEventSource("event")).toBe(false);
    expect(isEventSource("Events")).toBe(false);
    expect(isEventSource("")).toBe(false);
  });
});

describe("syncs", () => {
  const now = Date.parse("2026-10-18T12:00:00Z");

  it("is live while queued or running", () => {
    expect(isLiveSync(sync({ status: "CONNECTOR_SYNC_STATUS_QUEUED" }))).toBe(
      true,
    );
    expect(isLiveSync(sync({ status: "CONNECTOR_SYNC_STATUS_RUNNING" }))).toBe(
      true,
    );
    expect(
      isLiveSync(sync({ status: "CONNECTOR_SYNC_STATUS_SUCCEEDED" })),
    ).toBe(false);
    expect(isLiveSync(sync({ status: "CONNECTOR_SYNC_STATUS_FAILED" }))).toBe(
      false,
    );
    expect(
      isLiveSync(sync({ status: "CONNECTOR_SYNC_STATUS_CANCELLED" })),
    ).toBe(false);
    expect(isLiveSync(null)).toBe(false);
    expect(isLiveSync(undefined)).toBe(false);
  });

  // Cancel sync stops them newest first: the follow-up before the sync it
  // waits behind, each once, the polled copy over the history's.
  it("lists a connection's live syncs, newest first", () => {
    const running = sync({
        id: "s1",
        status: "CONNECTOR_SYNC_STATUS_RUNNING",
        createdAt: "2026-10-18T12:00:00Z",
      }),
      followUp = sync({
        id: "s2",
        status: "CONNECTOR_SYNC_STATUS_QUEUED",
        createdAt: "2026-10-18T12:01:00Z",
      }),
      done = sync({
        id: "s0",
        status: "CONNECTOR_SYNC_STATUS_SUCCEEDED",
        createdAt: "2026-10-18T11:00:00Z",
      }),
      cancelled = sync({
        id: "s3",
        status: "CONNECTOR_SYNC_STATUS_CANCELLED",
        createdAt: "2026-10-18T12:02:00Z",
      });
    expect(
      liveSyncs(running, [cancelled, followUp, running, done]).map((s) => s.id),
    ).toEqual(["s2", "s1"]);
    expect(liveSyncs(followUp, [running, done]).map((s) => s.id)).toEqual([
      "s2",
      "s1",
    ]);
    // The polled copy says it ended: the history's stale copy isn't live.
    expect(
      liveSyncs({ ...running, status: "CONNECTOR_SYNC_STATUS_SUCCEEDED" }, [
        running,
      ]),
    ).toEqual([]);
    expect(liveSyncs(null, [])).toEqual([]);
    expect(liveSyncs(undefined, [done, cancelled])).toEqual([]);
  });

  // A cancelled sync is rolled back no more than a failed one: its row says
  // the tables it finished keep their new data, never an earlier attempt's
  // error, which its details show.
  it("sums a sync up for its Recent syncs row", () => {
    const at = {
      startedAt: "2026-10-18T12:00:00Z",
      finishedAt: "2026-10-18T12:00:04Z",
    };
    expect(
      syncSummary(sync({ status: "CONNECTOR_SYNC_STATUS_CANCELLED", ...at })),
    ).toBe(`${CANCELLED_SYNC_NOTE} · Took 4s`);
    expect(
      syncSummary(
        sync({
          status: "CONNECTOR_SYNC_STATUS_CANCELLED",
          error: "Stripe timed out",
          attempts: 2,
          ...at,
        }),
      ),
    ).toBe(`${CANCELLED_SYNC_NOTE} · Took 4s · 2 attempts`);
    // Cancelled while queued, before any attempt ran: it changed nothing,
    // and how long it waited isn't how long it ran.
    expect(
      syncSummary(sync({ status: "CONNECTOR_SYNC_STATUS_CANCELLED" })),
    ).toBe("Cancelled before it ran; no table changed");
    expect(
      syncSummary(
        sync({
          status: "CONNECTOR_SYNC_STATUS_CANCELLED",
          finishedAt: "2026-10-18T12:00:01Z",
        }),
      ),
    ).toBe(CANCELLED_UNRUN_NOTE);
    expect(
      syncSummary(
        sync({
          status: "CONNECTOR_SYNC_STATUS_FAILED",
          error: "bad key",
          attempts: 3,
          ...at,
        }),
      ),
    ).toBe("bad key");
    expect(
      syncSummary(
        sync({ status: "CONNECTOR_SYNC_STATUS_SUCCEEDED", attempts: 1, ...at }),
      ),
    ).toBe("Took 4s");
    // Its error is no failure: it lists what its source gave nothing about.
    expect(
      syncSummary(
        sync({
          status: "CONNECTOR_SYNC_STATUS_SUCCEEDED",
          error: "storage_fees: Amazon cancelled the report (2026-12-01)",
          ...at,
        }),
      ),
    ).toBe("Took 4s · Some data not read");
    expect(syncSummary(sync({ status: "CONNECTOR_SYNC_STATUS_QUEUED" }))).toBe(
      "—",
    );
  });

  // A cancelled sync that ran keeps the tables it finished (startedAt is its
  // first attempt's, kept while it retries); one that never ran kept
  // nothing; no other sync has a note.
  it("says what a cancelled sync kept", () => {
    const cancelled = "CONNECTOR_SYNC_STATUS_CANCELLED" as const;
    expect(
      cancelledNote({ status: cancelled, startedAt: "2026-10-18T12:00:00Z" }),
    ).toBe(CANCELLED_SYNC_NOTE);
    expect(cancelledNote({ status: cancelled })).toBe(CANCELLED_UNRUN_NOTE);
    expect(
      cancelledNote({
        status: "CONNECTOR_SYNC_STATUS_FAILED",
        startedAt: "2026-10-18T12:00:00Z",
      }),
    ).toBeUndefined();
    expect(cancelledNote({})).toBeUndefined();
  });

  it("badges every state", () => {
    expect(syncBadge(null)).toEqual({ status: "draft", label: "Not synced" });
    expect(syncBadge(sync({}))).toEqual({
      status: "draft",
      label: "Not synced",
    });
    expect(
      syncBadge(sync({ status: "CONNECTOR_SYNC_STATUS_UNSPECIFIED" })),
    ).toEqual({ status: "draft", label: "Not synced" });
    expect(
      syncBadge(sync({ status: "CONNECTOR_SYNC_STATUS_QUEUED" }), now),
    ).toEqual({ status: "queued", label: "Queued" });
    expect(
      syncBadge(sync({ status: "CONNECTOR_SYNC_STATUS_RUNNING" })),
    ).toEqual({ status: "running", label: "Syncing" });
    expect(
      syncBadge(sync({ status: "CONNECTOR_SYNC_STATUS_SUCCEEDED" })),
    ).toEqual({ status: "succeeded", label: "Synced" });
    expect(syncBadge(sync({ status: "CONNECTOR_SYNC_STATUS_FAILED" }))).toEqual(
      { status: "failed", label: "Failed" },
    );
    expect(
      syncBadge(sync({ status: "CONNECTOR_SYNC_STATUS_CANCELLED" })),
    ).toEqual({ status: "canceled", label: "Cancelled" });
  });

  it("says when a running sync last read rows, and only a running one", () => {
    const running = sync({
      status: "CONNECTOR_SYNC_STATUS_RUNNING",
      lastProgressAt: "2026-10-18T11:58:00Z",
    });
    expect(syncProgress(running, now)).toBe("Last progress 2m ago");
    expect(
      syncProgress({ ...running, lastProgressAt: "2026-10-18T11:59:50Z" }, now),
    ).toBe("Last progress just now");
    expect(
      syncProgress({ ...running, lastProgressAt: "2026-10-18T09:00:00Z" }, now),
    ).toBe("Last progress 3h ago");
    // Its attempt hasn't read a row yet, or the time doesn't read.
    // The same sync ages with the clock: a stalled attempt's poll returns
    // nothing new, so the page passes its own clock (useNow).
    const later = now + 10 * 60_000;
    expect(syncProgress(running, later)).toBe("Last progress 12m ago");
    expect(syncProgress({ ...running, lastProgressAt: null }, now)).toBe(
      "No rows read yet",
    );
    expect(syncProgress({ ...running, lastProgressAt: "soon" }, now)).toBe(
      "No rows read yet",
    );
    for (const status of [
      "CONNECTOR_SYNC_STATUS_QUEUED",
      "CONNECTOR_SYNC_STATUS_SUCCEEDED",
      "CONNECTOR_SYNC_STATUS_FAILED",
    ] as const)
      expect(syncProgress({ ...running, status }, now)).toBe("");
    expect(syncProgress(sync({}), now)).toBe("");
  });

  it("calls a queued sync that already ran and waits for later a retry", () => {
    const waiting = sync({
      status: "CONNECTOR_SYNC_STATUS_QUEUED",
      attempts: 1,
      nextAttemptAt: "2026-10-18T12:01:00Z",
    });
    expect(syncBadge(waiting, now).label).toBe("Retrying");
    // Due now, or never attempted: queued.
    expect(
      syncBadge({ ...waiting, nextAttemptAt: "2026-10-18T11:59:00Z" }, now)
        .label,
    ).toBe("Queued");
    expect(syncBadge({ ...waiting, attempts: 0 }, now).label).toBe("Queued");
    expect(syncBadge({ ...waiting, nextAttemptAt: null }, now).label).toBe(
      "Queued",
    );
  });

  it("says a connector is paused until fixed, but not while a sync of it is live", () => {
    const why =
      "table orders has more than 2,000,000 rows, the most one table may hold";
    const failed = sync({ status: "CONNECTOR_SYNC_STATUS_FAILED", error: why });
    const paused = connector({
      lastSync: failed,
      schedule: { pausedReason: why },
    });
    expect(pausedReason(paused)).toBe(why);
    expect(connectorBadge(paused)).toEqual({
      status: "stale",
      label: "Paused",
    });
    // A sync now may clear it: live, it says so.
    const retrying = {
      ...paused,
      lastSync: sync({ status: "CONNECTOR_SYNC_STATUS_RUNNING" }),
    };
    expect(pausedReason(retrying)).toBe("");
    expect(connectorBadge(retrying).label).toBe("Syncing");
    // Running, or never paused: no reason; a failure that will be retried
    // stays Failed.
    expect(pausedReason(connector({ schedule: { pausedReason: "" } }))).toBe(
      "",
    );
    expect(pausedReason(connector({ schedule: null }))).toBe("");
    expect(pausedReason(connector({}))).toBe("");
    expect(connectorBadge(connector({ lastSync: failed }))).toEqual({
      status: "failed",
      label: "Failed",
    });
    // Signing in again is the first thing to fix.
    expect(
      connectorBadge({
        ...paused,
        account: { state: "CONNECTOR_ACCOUNT_STATE_NEEDS_SIGN_IN" },
      }).label,
    ).toBe("Needs signing in again");
  });

  it("dates a connector by its newest table and totals its rows", () => {
    const c = connector({
      tables: [
        { name: "a", rowCount: "10", syncedAt: "2026-10-01T00:00:00Z" },
        { name: "b", rowCount: "5", syncedAt: "2026-10-03T00:00:00Z" },
        { name: "c", syncedAt: null },
      ],
    });
    expect(lastSyncedAt(c)).toBe("2026-10-03T00:00:00Z");
    expect(rowTotal(c)).toBe(15);
    expect(lastSyncedAt(connector({}))).toBeUndefined();
    expect(rowTotal(connector({ tables: [] }))).toBe(0);
    expect(rowTotal(connector({}))).toBe(0);
  });
});

describe("API sources", () => {
  const now = Date.parse("2026-10-23T10:05:00Z");
  const source = (c: Partial<Connector> = {}) =>
    connector({ id: "src", kind: "events", ...c });
  const events = (rowCount?: string, syncedAt?: string | null) =>
    source({ tables: [{ name: "events", rowCount, syncedAt }] });
  const sends = (
    s: Partial<ListFoundryEventBatchesResponse> = {},
  ): ListFoundryEventBatchesResponse => ({ batches: [], ...s });
  const batch = (pieces: number) => ({ id: `b${pieces}`, pieces });

  it("reads its description and fields, and nothing of another kind", () => {
    const fields = [{ name: "amount", type: "number" }];
    expect(
      eventsConfig(
        source({ config: { events: { description: "Orders", fields } } }),
      ),
    ).toEqual({ description: "Orders", fields });
    expect(eventsConfig(source({ config: { events: {} } }))).toEqual({});
    expect(eventsConfig(source({ config: null }))).toEqual({});
    expect(eventsConfig(source())).toEqual({});
    expect(
      eventsConfig(connector({ config: { stripe: { apiKey: "" } } })),
    ).toEqual({});
  });

  it("finds its events table once a sync wrote it", () => {
    expect(eventsTable(events("3"))).toEqual({
      name: "events",
      rowCount: "3",
      syncedAt: undefined,
    });
    expect(eventsTable(source())).toBeUndefined();
    expect(eventsTable(source({ tables: [] }))).toBeUndefined();
    expect(
      eventsTable(source({ tables: [{ name: "orders", rowCount: "1" }] })),
    ).toBeUndefined();
  });

  it("tells its state from its table and its sends", () => {
    const at = "2026-10-23T10:00:00Z";
    const cases: [
      string,
      Connector,
      ListFoundryEventBatchesResponse,
      unknown,
    ][] = [
      [
        "nothing sent",
        source(),
        sends({ pendingPieces: "0" }),
        { type: "empty" },
      ],
      ["nothing sent, sparse", source(), {}, { type: "empty" }],
      ["an empty table", events("0", at), sends(), { type: "empty" }],
      [
        "sent, not synced",
        source(),
        sends({ batches: [batch(3)], pendingPieces: "3" }),
        { type: "received", pieces: 3 },
      ],
      // The connector was read before the sync that took them ended.
      [
        "synced since the connector was read",
        source(),
        sends({ batches: [batch(2), batch(1)], pendingPieces: "0" }),
        { type: "received", pieces: 3 },
      ],
      [
        "synced",
        events("1200", at),
        sends({ batches: [batch(5)], pendingPieces: "0" }),
        { type: "synced", rows: 1200, syncedAt: at, arriving: 0 },
      ],
      [
        "synced, more arriving",
        events("1200", at),
        sends({ batches: [batch(5)], pendingPieces: "5" }),
        { type: "synced", rows: 1200, syncedAt: at, arriving: 5 },
      ],
      [
        "synced at no time the WFE gave",
        events("12", null),
        {},
        { type: "synced", rows: 12, arriving: 0 },
      ],
    ];
    for (const [what, c, s, want] of cases)
      expect(eventSourceState(c, s), what).toEqual(want);
  });

  it("says its state in a line", () => {
    const cases: [Parameters<typeof eventSourceLine>[0], string][] = [
      [{ type: "empty" }, "Waiting for its first records"],
      [
        { type: "received", pieces: 1 },
        "1 record received; its first sync is about a minute away",
      ],
      [
        { type: "received", pieces: 12000 },
        "12,000 records received; its first sync is about a minute away",
      ],
      [
        {
          type: "synced",
          rows: 1,
          syncedAt: "2026-10-23T10:04:40Z",
          arriving: 0,
        },
        "1 record, synced just now",
      ],
      [
        {
          type: "synced",
          rows: 1200,
          syncedAt: "2026-10-23T10:00:00Z",
          arriving: 5,
        },
        "1,200 records, synced 5m ago, 5 more arriving",
      ],
      [
        { type: "synced", rows: 3, arriving: 1500 },
        "3 records, 1,500 more arriving",
      ],
    ];
    for (const [state, line] of cases)
      expect(eventSourceLine(state, now)).toBe(line);
  });

  it("waits while its table has no rows or pieces are pending", () => {
    const cases: [
      string,
      Connector,
      ListFoundryEventBatchesResponse | undefined,
      boolean,
    ][] = [
      ["no table, sends not read", source(), undefined, true],
      ["no table, nothing sent", source(), sends({ pendingPieces: "0" }), true],
      ["an empty table", events("0"), sends({ pendingPieces: "0" }), true],
      [
        "no table, synced since",
        source(),
        sends({ batches: [batch(1)], pendingPieces: "0" }),
        true,
      ],
      ["rows, sends not read", events("5"), undefined, false],
      [
        "rows, nothing pending",
        events("5"),
        sends({ pendingPieces: "0" }),
        false,
      ],
      ["rows, pending left out", events("5"), sends(), false],
      [
        "rows, pieces pending",
        events("5"),
        sends({ pendingPieces: "2" }),
        true,
      ],
    ];
    for (const [what, c, s, want] of cases)
      expect(eventSourceWaiting(c, s), what).toBe(want);
  });

  it("says how full it is, amber from 80%", () => {
    const GiB = 2 ** 30,
      cap = (
        rows: number,
        bytes: number,
        maxRows = 2_000_000,
        maxBytes = 2 * GiB,
      ) => ({
        rows: String(rows),
        maxRows: String(maxRows),
        bytes: String(bytes),
        maxBytes: String(maxBytes),
      });
    expect(EVENT_CAPACITY_WARNING).toBe(80);
    // The doc example.
    expect(
      eventCapacity({
        rows: "240000",
        maxRows: "2000000",
        bytes: "268435456",
        maxBytes: "2147483648",
      }),
    ).toEqual({
      percent: 12,
      warn: false,
      text: "12% full: 240,000 of 2,000,000 records, 0.3 of 2 GiB",
    });
    const cases: [string, ReturnType<typeof cap>, number, boolean, string][] = [
      [
        "empty",
        cap(0, 0),
        0,
        false,
        "0% full: 0 of 2,000,000 records, 0 of 2 GiB",
      ],
      // Rounded down, as the WFE's warning counts it.
      [
        "just under",
        cap(1_599_999, 0),
        79,
        false,
        "79% full: 1,599,999 of 2,000,000 records, 0 of 2 GiB",
      ],
      [
        "at 80% of its rows",
        cap(1_600_000, 0),
        80,
        true,
        "80% full: 1,600,000 of 2,000,000 records, 0 of 2 GiB",
      ],
      [
        "at 85% of its bytes",
        cap(10, 1_825_361_101),
        85,
        true,
        "85% full: 10 of 2,000,000 records, 1.7 of 2 GiB",
      ],
      [
        "full",
        cap(2_000_000, GiB),
        100,
        true,
        "100% full: 2,000,000 of 2,000,000 records, 1 of 2 GiB",
      ],
      // Its bytes in the unit of their cap.
      [
        "a cap in KiB",
        cap(2, 5000, 10, 100_000),
        20,
        false,
        "20% full: 2 of 10 records, 4.9 of 97.7 KiB",
      ],
      [
        "a cap in bytes",
        cap(1, 500, 10, 1000),
        50,
        false,
        "50% full: 1 of 10 records, 500 of 1000 bytes",
      ],
      [
        "a cap of 1 KiB",
        cap(0, 512, 10, 1024),
        50,
        false,
        "50% full: 0 of 10 records, 0.5 of 1 KiB",
      ],
    ];
    for (const [what, c, percent, warn, text] of cases)
      expect(eventCapacity(c), what).toEqual({ percent, warn, text });
  });

  it("says nothing without both caps", () => {
    expect(eventCapacity(undefined)).toBeUndefined();
    expect(eventCapacity(null)).toBeUndefined();
    expect(eventCapacity({})).toBeUndefined();
    expect(
      eventCapacity({ rows: "1", maxRows: "10", bytes: "1" }),
    ).toBeUndefined();
    expect(
      eventCapacity({ rows: "1", maxRows: "0", bytes: "1", maxBytes: "10" }),
    ).toBeUndefined();
    expect(
      eventCapacity({ rows: "1", maxRows: "x", bytes: "1", maxBytes: "10" }),
    ).toBeUndefined();
  });
});

describe("API sources' documents", () => {
  const fields = [
    { name: "amount", type: "number" },
    { name: "body", type: "string" },
    { name: "customer", type: "object" },
    { name: "note", type: "null" },
    { name: "paid", type: "boolean" },
    { name: "tags", type: "array" },
    { name: "untyped" },
  ];

  it("offers the fields held as a string or only as null, in the WFE's order, and the one it has", () => {
    const cases: [string, EventsConnectorConfig, string[]][] = [
      ["no config", {}, []],
      ["no fields", { fields: [] }, []],
      ["strings and nulls", { fields }, ["body", "note", "untyped"]],
      ["none chosen", { fields, textField: "" }, ["body", "note", "untyped"]],
      [
        "its text field, listed once",
        { fields, textField: "body" },
        ["body", "note", "untyped"],
      ],
      // A WFE that left it out of the fields still has it.
      [
        "its text field, unlisted",
        { fields, textField: "reply" },
        ["reply", "body", "note", "untyped"],
      ],
      ["its text field alone", { textField: "reply" }, ["reply"]],
      [
        "no string or null field",
        { fields: [{ name: "qty", type: "number" }] },
        [],
      ],
    ];
    for (const [what, config, want] of cases)
      expect(textFieldChoices(config), what).toEqual(want);
  });

  it("checks a typed name as the WFE checks it", () => {
    const columnOf = (name: string) =>
      `${name} is a column of every record, not a field of its data.`;
    const holds = (name: string, held: string) =>
      `A text field holds strings; this API source holds ${name} as ${held}.`;
    const cases: [string, string, string | undefined][] = [
      ["a string field", "body", undefined],
      ["a field only ever null", "note", undefined],
      ["a field with no type yet", "untyped", undefined],
      ["an unseen field", "subject", undefined],
      ["a name of 64 bytes", "é".repeat(32), undefined],
      ["a name with a space and a quote", 'a "b', undefined],
      ["a name with a leading space", " body", undefined],
      ["any case of a column", "ID", undefined],
      ["no name", "", "A field’s name is 1 to 64 bytes; this one is 0."],
      [
        "a name of 65 bytes",
        "é".repeat(32) + "x",
        "A field’s name is 1 to 64 bytes; this one is 65.",
      ],
      [
        "a control character",
        "a\u0007b",
        "A field’s name has no control characters.",
      ],
      ["DEL", "a\u007fb", "A field’s name has no control characters."],
      [
        "a C1 control character",
        "a\u0085b",
        "A field’s name has no control characters.",
      ],
      ["a newline", "a\nb", "A field’s name has no control characters."],
      ["a backtick", "a`b", "A field’s name has no backticks."],
      ["id", "id", columnOf("id")],
      ["received_at", "received_at", columnOf("received_at")],
      ["occurred_at", "occurred_at", columnOf("occurred_at")],
      ["a number", "amount", holds("amount", "a number")],
      ["a boolean", "paid", holds("paid", "a boolean")],
      ["an object", "customer", holds("customer", "an object")],
      ["an array", "tags", holds("tags", "an array")],
    ];
    for (const [what, name, want] of cases) {
      expect(textFieldProblem(name, fields), what).toBe(want);
      // The mock's lock of the backend's rules agrees on each one.
      const schema = new Map(
        fields.map((f) => [f.name, (f.type || "null") as rules.FieldType]),
      );
      expect(rules.isRefusal(rules.withText(schema, name)), what).toBe(
        want !== undefined,
      );
    }
    // Without fields, only the name is checked.
    expect(textFieldProblem("amount")).toBeUndefined();
    expect(textFieldProblem("id")).toBe(columnOf("id"));
  });

  it("finds a source's own set of pieces, and no other", () => {
    const sets = [
      { id: "upload", name: "General" },
      {
        id: "notes",
        name: "Notes",
        connector: { connectorId: "granola", stream: "notes" },
      },
      {
        id: "other",
        name: "Pieces",
        connector: { connectorId: "elsewhere", stream: "pieces" },
      },
      {
        id: "mine",
        name: "Pieces",
        connector: { connectorId: "src", stream: "pieces" },
      },
    ];
    expect(piecesSet(sets, "src")?.id).toBe("mine");
    expect(piecesSet(sets, "elsewhere")?.id).toBe("other");
    expect(piecesSet(sets, "granola")).toBeUndefined();
    expect(piecesSet(sets, "nobody")).toBeUndefined();
    expect(piecesSet([], "src")).toBeUndefined();
    expect(piecesSet(undefined, "src")).toBeUndefined();
  });

  it("reports omissions only when the last full read counted them", () => {
    const set = {
      id: "pdfs",
      documents: 1000,
      connector: { maxDocuments: 1000 },
    };
    expect(setLimitNotice(set)).toBe("Keeps the newest 1,000");
    expect(setLimitNotice({ ...set, documents: 999 })).toBe("");
    expect(
      setLimitNotice({
        ...set,
        connector: { ...set.connector, overCap: "200" },
      }),
    ).toBe("Last full sync left out 200 documents (current limit 1,000)");
    expect(
      setLimitNotice({
        ...set,
        documents: 999,
        connector: { ...set.connector, overCap: "1" },
      }),
    ).toBe("Last full sync left out 1 document (current limit 1,000)");
    expect(setLimitNotice({ id: "uploads", documents: 1200 })).toBe("");
  });

  it("says how many of a set's documents couldn't be read, and why", () => {
    const missed = [
      { stream: "files", count: 1, reason: "sevdesk didn't answer" },
      { stream: "files", count: 1200, reason: "sevdesk refused" },
      { stream: "notes", count: 1, reason: "Granola didn't answer" },
      { stream: "empty", reason: "sevdesk refused" },
    ];
    expect(missedNotice(missed, "notes")).toBe(
      "1 document couldn’t be read: Granola didn't answer",
    );
    expect(missedNotice(missed, "files")).toBe(
      "1,201 documents couldn’t be read: sevdesk refused (1,200), sevdesk didn't answer (1)",
    );
    for (const stream of ["empty", "other", undefined])
      expect(missedNotice(missed, stream)).toBe("");
    expect(missedNotice(undefined, "files")).toBe("");
  });

  it("says how many documents a set holds of how many", () => {
    const set = (documents?: number, maxDocuments?: number) => ({
      id: "s",
      documents,
      connector: { connectorId: "src", stream: "pieces", maxDocuments },
    });
    const cases: [string, FoundryDocumentSet, string][] = [
      ["some", set(120, 500), "120 of 500"],
      ["none", set(0, 500), "0 of 500"],
      ["none, sparse", set(undefined, 500), "0 of 500"],
      ["full", set(500, 500), "500 of 500"],
      ["thousands", set(1000, 1000), "1,000 of 1,000"],
      ["no most", set(120), "120"],
      ["a set people made", { id: "g", documents: 7 }, "7"],
    ];
    for (const [what, s, want] of cases) expect(setHolding(s), what).toBe(want);
  });

  it("says this month's spend of the allowance, amber from 80%, and paused while the WFE says so until the 1st", () => {
    const oct = Date.parse("2026-10-24T12:00:00Z");
    const spend = (spent?: string, max?: string, paused?: boolean) => ({
      connectorId: "src",
      stream: "pieces",
      monthSystemUsdMicros: spent,
      maxMonthSystemUsdMicros: max,
      paused,
    });
    expect(EVENT_CAPACITY_WARNING).toBe(80);
    const cases: [string, ReturnType<typeof spend>, number, unknown][] = [
      [
        "nothing spent",
        spend("0", "5000000"),
        oct,
        { level: "room", text: "$0.00 of $5.00 this month" },
      ],
      [
        "nothing spent, sparse",
        spend(undefined, "5000000"),
        oct,
        { level: "room", text: "$0.00 of $5.00 this month" },
      ],
      [
        "some",
        spend("1200000", "5000000"),
        oct,
        { level: "room", text: "$1.20 of $5.00 this month" },
      ],
      // Cents rounded down: it never says more than was spent.
      [
        "just under 80%",
        spend("3999999", "5000000"),
        oct,
        { level: "room", text: "$3.99 of $5.00 this month" },
      ],
      [
        "at 80%",
        spend("4000000", "5000000"),
        oct,
        { level: "warn", text: "$4.00 of $5.00 this month" },
      ],
      [
        "a µ$ short",
        spend("4999999", "5000000"),
        oct,
        { level: "warn", text: "$4.99 of $5.00 this month" },
      ],
      [
        "spent",
        spend("5000000", "5000000", true),
        oct,
        {
          level: "paused",
          text: "$5.00 of $5.00 this month",
          until: "November 1",
        },
      ],
      // The documents in flight when it ran out may pass it.
      [
        "past it",
        spend("5031000", "5000000", true),
        oct,
        {
          level: "paused",
          text: "$5.03 of $5.00 this month",
          until: "November 1",
        },
      ],
      [
        "spent in December",
        spend("5000000", "5000000", true),
        Date.parse("2026-12-15T00:00:00Z"),
        {
          level: "paused",
          text: "$5.00 of $5.00 this month",
          until: "January 1",
        },
      ],
      // A UTC month, whatever the browser's zone.
      [
        "spent in the month's last second",
        spend("5000000", "5000000", true),
        Date.parse("2026-10-31T23:59:59Z"),
        {
          level: "paused",
          text: "$5.00 of $5.00 this month",
          until: "November 1",
        },
      ],
      [
        "spent in the month's first second",
        spend("5000000", "5000000", true),
        Date.parse("2026-11-01T00:00:00Z"),
        {
          level: "paused",
          text: "$5.00 of $5.00 this month",
          until: "December 1",
        },
      ],
      // Spent, but it holds no documents, so its next sync writes them.
      [
        "spent, not paused",
        spend("5000000", "5000000", false),
        oct,
        { level: "warn", text: "$5.00 of $5.00 this month" },
      ],
      [
        "spent, paused sparse",
        spend("5000000", "5000000"),
        oct,
        { level: "warn", text: "$5.00 of $5.00 this month" },
      ],
      // The workspace's allowance for its API sources is spent.
      [
        "paused with some of its own left",
        spend("1200000", "5000000", true),
        oct,
        {
          level: "paused",
          text: "$1.20 of $5.00 this month",
          until: "November 1",
        },
      ],
      [
        "another allowance",
        spend("6100000", "7500000"),
        oct,
        { level: "warn", text: "$6.10 of $7.50 this month" },
      ],
      [
        "a spend it can't read",
        spend("x", "5000000"),
        oct,
        { level: "room", text: "$0.00 of $5.00 this month" },
      ],
    ];
    for (const [what, c, now, want] of cases)
      expect(setSpend(c, now), what).toEqual(want);
  });

  it("says nothing of a set without an allowance", () => {
    expect(setSpend(undefined)).toBeUndefined();
    expect(setSpend(null)).toBeUndefined();
    // A Granola set: "0" spent, no allowance.
    expect(
      setSpend({
        connectorId: "g",
        stream: "notes",
        monthSystemUsdMicros: "0",
      }),
    ).toBeUndefined();
    expect(setSpend({ maxMonthSystemUsdMicros: "0" })).toBeUndefined();
    expect(setSpend({ maxMonthSystemUsdMicros: "x" })).toBeUndefined();
    expect(setSpend({ maxMonthSystemUsdMicros: "-1" })).toBeUndefined();
    // Paused says nothing without an allowance to say it of.
    expect(
      setSpend({ monthSystemUsdMicros: "0", paused: true }),
    ).toBeUndefined();
  });

  it("says what saving a text field costs before it saves, naming who reads the set", () => {
    const set = (
      maxDocuments?: number,
      max?: string,
      spent?: string,
      paused?: boolean,
    ): FoundryDocumentSet => ({
      id: "s",
      connector: {
        connectorId: "src",
        stream: "pieces",
        maxDocuments,
        maxMonthSystemUsdMicros: max,
        monthSystemUsdMicros: spent,
        paused,
      },
    });
    const oct = Date.parse("2026-10-24T12:00:00Z");
    const reread = (n: string, usd: string) =>
      `Foundry re-reads this API source’s newest ${n} records. Extracting them comes out of its ${usd} for the month.`;
    // A person's sync writes while the set is paused; extracting what it
    // wrote waits for the month, or a person's load.
    const later = (n: string, until: string) =>
      `Foundry re-reads this API source’s newest ${n} records. Its extraction is paused until ${until}, so ontologies read the new text from then, or from a load a person starts.`;
    const removed =
      "Foundry removes this API source’s records as documents at its next sync.";
    const save = (name: string) => ({
      title: `Use ${name} as the text field?`,
      action: "Save text field",
    });
    const cases: [
      string,
      Parameters<typeof textFieldConfirm>,
      ReturnType<typeof textFieldConfirm>,
    ][] = [
      // Before its first sync with one, it has no set: the defaults stand in.
      [
        "a first one",
        ["", "reply", undefined, []],
        { ...save("reply"), text: reread("500", "$5") },
      ],
      [
        "a change",
        ["reply", "body", set(500, "5000000"), []],
        { ...save("body"), text: reread("500", "$5") },
      ],
      [
        "a change, read by one",
        ["reply", "body", set(500, "5000000"), ["Support"]],
        { ...save("body"), text: `${reread("500", "$5")} Support reads them.` },
      ],
      [
        "a change, read by two",
        ["reply", "body", set(500, "5000000"), ["Support", "Sales"]],
        {
          ...save("body"),
          text: `${reread("500", "$5")} Support and Sales read them.`,
        },
      ],
      [
        "a change, read by three",
        ["reply", "body", set(500, "5000000"), ["Support", "Sales", "Ops"]],
        {
          ...save("body"),
          text: `${reread("500", "$5")} Support, Sales, and Ops read them.`,
        },
      ],
      // The set's own numbers win.
      [
        "another set's numbers",
        ["reply", "body", set(1000, "7500000"), []],
        { ...save("body"), text: reread("1,000", "$7.50") },
      ],
      [
        "a set that says none",
        ["reply", "body", set(), []],
        { ...save("body"), text: reread("500", "$5") },
      ],
      [
        "clearing",
        ["reply", "", set(500, "5000000"), []],
        {
          title: "Stop using reply as the text field?",
          text: removed,
          action: "Clear text field",
        },
      ],
      [
        "clearing, read by one",
        ["reply", "", set(500, "5000000"), ["Support"]],
        {
          title: "Stop using reply as the text field?",
          text: `${removed} Support reads them.`,
          action: "Clear text field",
        },
      ],
      [
        "a change with some of the month left",
        ["reply", "body", set(500, "5000000", "4990000", false), [], oct],
        { ...save("body"), text: reread("500", "$5") },
      ],
      [
        "a change while paused",
        ["reply", "body", set(500, "5000000", "5000000", true), [], oct],
        { ...save("body"), text: later("500", "November 1") },
      ],
      [
        "a change while paused, read by one",
        [
          "reply",
          "body",
          set(500, "5000000", "6000000", true),
          ["Support"],
          oct,
        ],
        {
          ...save("body"),
          text: `${later("500", "November 1")} Support reads them.`,
        },
      ],
      // The workspace's allowance for its API sources is spent.
      [
        "a change while paused with some of its own left",
        ["reply", "body", set(500, "5000000", "1000000", true), [], oct],
        { ...save("body"), text: later("500", "November 1") },
      ],
      [
        "a change while another month is paused, by another set's numbers",
        [
          "reply",
          "body",
          set(1000, "7500000", "7500000", true),
          [],
          Date.parse("2026-12-31T23:59:59Z"),
        ],
        { ...save("body"), text: later("1,000", "January 1") },
      ],
      // A set whose field was cleared holds no documents, so it is not
      // paused.
      [
        "a first one once the month is spent",
        ["", "reply", set(500, "5000000", "5000000", false), [], oct],
        { ...save("reply"), text: reread("500", "$5") },
      ],
      // Clearing spends nothing, so it never waits.
      [
        "clearing once the month is spent",
        ["reply", "", set(500, "5000000", "5000000", true), [], oct],
        {
          title: "Stop using reply as the text field?",
          text: removed,
          action: "Clear text field",
        },
      ],
    ];
    for (const [what, args, want] of cases)
      expect(textFieldConfirm(...args), what).toEqual(want);
    expect(EVENT_SET_DEFAULTS).toEqual({
      maxDocuments: 500,
      maxMonthUsdMicros: 5_000_000,
    });
  });
});

describe("the Data tree", () => {
  const ids = (folders: ReturnType<typeof kindFolders>) =>
    folders.map((f) => [f.kind, f.items.map((i) => i.connector.id)]);
  const table = (name: string) => ({ name });

  it("is the doc example", () => {
    expect(
      ids(
        kindFolders(
          [
            connector({ id: "a", kind: "postgres", name: "Shop" }),
            connector({ id: "b", kind: "stripe" }),
            connector({ id: "c", kind: "postgres", name: "Billing" }),
          ],
          ["stripe", "postgres"],
        ),
      ),
    ).toEqual([
      ["stripe", ["b"]],
      ["postgres", ["a", "c"]],
    ]);
  });

  it("puts folders in the kinds' order, then kinds it doesn't list", () => {
    const folders = kindFolders(
      [
        connector({ id: "x", kind: "pipedrive" }),
        connector({ id: "a", kind: "s3" }),
        connector({ id: "b", kind: "stripe" }),
        connector({ id: "y", kind: "zendesk" }),
        connector({ id: "z", kind: "pipedrive" }),
      ],
      KINDS,
    );
    expect(ids(folders)).toEqual([
      ["stripe", ["b"]],
      ["s3", ["a"]],
      ["pipedrive", ["x", "z"]],
      ["zendesk", ["y"]],
    ]);
    // Kinds without a connector have no folder, and nothing gives none.
    expect(kindFolders([], KINDS)).toEqual([]);
  });

  it("keeps what a search finds, by name, kind or tables", () => {
    const shop = connector({
        id: "shop",
        kind: "postgres",
        name: "Shop database",
        tables: [table("orders"), table("order_items"), table("customers")],
      }),
      stripe = connector({
        id: "stripe",
        kind: "stripe",
        tables: [table("customers"), table("charges")],
      }),
      list = [shop, stripe],
      label = (kind: string) =>
        ({ postgres: "PostgreSQL", stripe: "Stripe" })[kind] || kind;
    // By tables: only those, in their connector.
    expect(kindFolders(list, KINDS, " ORDER", label)).toEqual([
      {
        kind: "postgres",
        items: [
          {
            connector: shop,
            tables: [table("orders"), table("order_items")],
            sets: [],
          },
        ],
      },
    ]);
    expect(ids(kindFolders(list, KINDS, "customers", label))).toEqual([
      ["stripe", ["stripe"]],
      ["postgres", ["shop"]],
    ]);
    // By name, or by kind (an unnamed one is called by its kind): no tables.
    expect(kindFolders(list, KINDS, "shop", label)).toEqual([
      { kind: "postgres", items: [{ connector: shop, tables: [], sets: [] }] },
    ]);
    expect(kindFolders(list, KINDS, "postgresql", label)).toEqual([
      { kind: "postgres", items: [{ connector: shop, tables: [], sets: [] }] },
    ]);
    expect(kindFolders(list, KINDS, "stri", label)).toEqual([
      { kind: "stripe", items: [{ connector: stripe, tables: [], sets: [] }] },
    ]);
    // Nothing found, and a blank search keeps everything.
    expect(kindFolders(list, KINDS, "nothing", label)).toEqual([]);
    expect(ids(kindFolders(list, KINDS, "  ", label))).toEqual([
      ["stripe", ["stripe"]],
      ["postgres", ["shop"]],
    ]);
    // Without a label, a kind is its own name.
    expect(ids(kindFolders(list, KINDS, "postgres"))).toEqual([
      ["postgres", ["shop"]],
    ]);
  });

  it("lists each connector's tables and its own sets, or those a search finds", () => {
    const notes = {
        id: "n",
        name: "Notes",
        connector: { connectorId: "gr", stream: "notes" },
      },
      transcripts = {
        id: "t",
        name: "Transcripts",
        connector: { connectorId: "gr", stream: "transcripts" },
      },
      general = { id: "g", name: "General" },
      sets = [general, notes, transcripts],
      gr = connector({
        id: "gr",
        kind: "granola",
        name: "Team",
        tables: [table("notes"), table("folders")],
      }),
      other = connector({ id: "o", kind: "granola", name: "Other" });
    const folders = (term = "") =>
      kindFolders([gr, other], KINDS, term, undefined, sets);
    expect(folders()).toEqual([
      {
        kind: "granola",
        items: [
          { connector: gr, tables: gr.tables, sets: [notes, transcripts] },
          { connector: other, tables: [], sets: [] },
        ],
      },
    ]);
    // A search finds a set by its name, and a table by its; a connector's
    // name lists nothing.
    expect(folders("notes")[0]!.items).toEqual([
      { connector: gr, tables: [table("notes")], sets: [notes] },
    ]);
    expect(folders("transcr")[0]!.items).toEqual([
      { connector: gr, tables: [], sets: [transcripts] },
    ]);
    expect(folders("team")[0]!.items).toEqual([
      { connector: gr, tables: [], sets: [] },
    ]);
    // Without sets given, a connector lists none.
    expect(kindFolders([gr], KINDS)[0]!.items[0]!.sets).toEqual([]);
  });

  it("lays out documents/: a folder per set, its documents oldest first", () => {
    const sets = [
      { id: "g", name: "General" },
      { id: "b", name: "Board minutes" },
      { id: "e", name: "Empty" },
    ];
    const docs = [
      { id: "d3", name: "q3-minutes.md", setId: "b", createdAt: "2026-10-03" },
      { id: "d1", name: "contract.md", setId: "g", createdAt: "2026-10-01" },
      { id: "d2", name: "q2-minutes.md", setId: "b", createdAt: "2026-10-01" },
      // Its set isn't listed yet: it waits for the next read.
      { id: "d4", name: "stray.md", setId: "new", createdAt: "2026-10-04" },
    ];
    const ids = (term?: string) =>
      setFolders(sets, docs, term).map((f) => [
        f.set.id,
        f.documents.map((d) => d.id),
      ]);
    // Every set, in the WFE's order, empty ones too; documents as uploaded.
    expect(ids()).toEqual([
      ["g", ["d1"]],
      ["b", ["d2", "d3"]],
      ["e", []],
    ]);
    // A set's name keeps all its documents; else the documents matched.
    expect(ids("BOARD")).toEqual([["b", ["d2", "d3"]]]);
    expect(ids("q3")).toEqual([["b", ["d3"]]]);
    expect(ids("minutes")).toEqual([["b", ["d2", "d3"]]]);
    expect(ids("empty")).toEqual([["e", []]]);
    expect(ids("stray")).toEqual([]);
    expect(ids("  ")).toEqual(ids());
    expect(setFolders([], docs)).toEqual([]);
  });

  it("keeps setFolders' example", () => {
    expect(
      setFolders(
        [
          { id: "g", name: "General" },
          { id: "b", name: "Board" },
        ],
        [{ id: "d1", name: "minutes.md", setId: "b", createdAt: "2026-10-01" }],
        "minutes",
      ).map((f) => [f.set.id, f.documents.map((d) => d.id)]),
    ).toEqual([["b", ["d1"]]]);
  });

  it("says how much of a group is picked", () => {
    expect(picked(["a", "b"], new Set(["a"]))).toBe("some");
    expect(picked(["a", "b"], new Set(["a", "b", "c"]))).toBe("all");
    expect(picked(["a", "b"], new Set(["c"]))).toBe("none");
    expect(picked([], new Set(["a"]))).toBe("none");
  });
});

describe("credential forms", () => {
  it("starts each kind empty, with the database's default port", () => {
    expect(emptyForm("stripe")).toEqual({ kind: "stripe", apiKey: "" });
    expect(emptyForm("workos")).toEqual({ kind: "workos", apiKey: "" });
    expect(emptyForm("linear")).toEqual({ kind: "linear", apiKey: "" });
    expect(emptyForm("calcom")).toEqual({ kind: "calcom", apiKey: "" });
    // Granola's transcripts start off: each costs several notes to read.
    expect(emptyForm("granola")).toEqual({
      kind: "granola",
      apiKey: "",
      transcripts: false,
    });
    expect(emptyForm("github")).toEqual({
      kind: "github",
      token: "",
      repos: "",
      reviewDays: "90",
    });
    expect(emptyForm("posthog")).toMatchObject({
      region: "us",
      eventDays: "30",
    });
    expect(emptyForm("postgres")).toMatchObject({
      port: "5432",
      tls: "verify",
    });
    expect(emptyForm("mysql")).toMatchObject({ port: "3306" });
    // Slack keeps 90 days of history and Google Workspace 90 days of past
    // events, as the WFE's defaults do.
    expect(emptyForm("slack")).toEqual({
      kind: "slack",
      credential: "token",
      botToken: "",
      historyDays: "90",
      noticeVersion: 0,
    });
    expect(emptyForm("notion")).toEqual({
      kind: "notion",
      token: "",
      rowsOnly: false,
    });
    expect(emptyForm("google")).toEqual({
      kind: "google",
      serviceAccountKey: "",
      subject: "",
      eventDays: "90",
      folders: null,
      pdfSets: true,
    });
  });

  it("sends Slack's, Notion's and Google Workspace's credentials trimmed, with their days", () => {
    expect(
      toConfig({
        ...emptyForm("slack"),
        botToken: " xoxb-1-2 \n",
        historyDays: "30",
      } as ConnectionForm),
    ).toEqual({ slack: { botToken: "xoxb-1-2", historyDays: 30 } });
    expect(toConfig(emptyForm("slack"))).toEqual({
      slack: { botToken: "", historyDays: 90 },
    });
    // Blank days are left to the WFE's default.
    expect(
      toConfig({
        ...emptyForm("slack"),
        botToken: "xoxb-1",
        historyDays: "",
      } as ConnectionForm),
    ).toEqual({ slack: { botToken: "xoxb-1", historyDays: 0 } });
    expect(
      toConfig({ kind: "notion", token: "\tntn_1 ", rowsOnly: false }),
    ).toEqual({
      notion: { token: "ntn_1", pages: "NOTION_PAGES_UNSPECIFIED" },
    });
    const key = '{"type": "service_account", "client_email": "sa@p.iam"}';
    expect(
      toConfig({
        kind: "google",
        serviceAccountKey: `\n${key}\n`,
        subject: " ada@example.com ",
        eventDays: "14",
        folders: null,
        pdfSets: true,
      }),
    ).toEqual({
      google: {
        serviceAccountKey: key,
        subject: "ada@example.com",
        eventDays: 14,
      },
    });
    expect(
      toConfig({ ...emptyForm("google"), eventDays: "" } as ConnectionForm),
    ).toEqual({
      google: { serviceAccountKey: "", subject: "", eventDays: 0 },
    });
    // Only these Drive folders: their ids, from ids or links; a blank list
    // is still a scope, which the WFE refuses, never every file.
    const scoped = (folders: string, pdfSets = true) =>
      toConfig({ ...emptyForm("google"), folders, pdfSets } as ConnectionForm);
    expect(
      scoped(
        "https://drive.google.com/drive/folders/1AbC?usp=sharing\n0ADrv1, 1AbC",
      ),
    ).toEqual({
      google: {
        serviceAccountKey: "",
        subject: "",
        eventDays: 90,
        driveFolders: { folderIds: ["1AbC", "0ADrv1"], pdfSetPerFolder: true },
      },
    });
    // One PDFs set is said, so an edit can turn a set per folder off.
    expect(scoped("1AbC", false)).toMatchObject({
      google: { driveFolders: { folderIds: ["1AbC"], pdfSetPerFolder: false } },
    });
    expect(scoped(" \n")).toMatchObject({
      google: { driveFolders: { folderIds: [] } },
    });
  });

  it("sends an edit's blank credential blank beside new settings, so the WFE keeps the stored one", () => {
    expect(
      toConfig({
        ...formFromConfig("slack", {
          slack: { botToken: "", historyDays: 30 },
        }),
        historyDays: "60",
      } as ConnectionForm),
    ).toEqual({ slack: { botToken: "", historyDays: 60 } });
    expect(
      toConfig(formFromConfig("notion", { notion: { token: "" } })),
    ).toEqual({ notion: { token: "", pages: "NOTION_PAGES_UNSPECIFIED" } });
    expect(
      toConfig({
        ...formFromConfig("google", {
          google: {
            serviceAccountKey: "",
            subject: "ada@example.com",
            eventDays: 30,
          },
        }),
        subject: "alan@example.com",
      } as ConnectionForm),
    ).toEqual({
      google: {
        serviceAccountKey: "",
        subject: "alan@example.com",
        eventDays: 30,
      },
    });
  });

  // An edit with a table choice names the credential to enter again, as
  // its field is labelled.
  it("names each kind's credential to enter before a test", () => {
    expect(credentialName(emptyForm("oracle"))).toBe("the password");
    expect(credentialName(emptyForm("snowflake"))).toBe("the private key");
    expect(credentialName(emptyForm("bigquery"))).toBe(
      "the service account JSON key",
    );
    expect(credentialName(emptyForm("powerbi"))).toBe(
      "the client secret's value",
    );
    expect(credentialName(emptyForm("s3"))).toBe("the secret access key");
    const databricks = emptyForm("databricks") as ConnectionForm & {
      kind: "databricks";
    };
    expect(credentialName(databricks)).toBe("the OAuth secret");
    expect(credentialName({ ...databricks, auth: "token" })).toBe(
      "the personal access token",
    );
  });
  it("sends a Microsoft 365 app with its sites, OneDrive and Teams", () => {
    expect(emptyForm("microsoft365")).toEqual({
      kind: "microsoft365",
      tenantId: "",
      clientId: "",
      clientSecret: "",
      sites: "",
      oneDrive: false,
      teams: false,
    });
    // A site id holds commas, so sites are one per line.
    const site =
      "contoso.sharepoint.com,11111111-1111-1111-1111-111111111111,22222222-2222-2222-2222-222222222222";
    expect(
      toConfig({
        kind: "microsoft365",
        tenantId: " contoso.onmicrosoft.com ",
        clientId: " 00000000-0000-0000-0000-000000000001\n",
        clientSecret: " abC8Q~secret \n",
        sites: `https://contoso.sharepoint.com/sites/sales\n\n ${site} `,
        oneDrive: true,
        teams: true,
      }),
    ).toEqual({
      microsoft365: {
        tenantId: "contoso.onmicrosoft.com",
        clientId: "00000000-0000-0000-0000-000000000001",
        clientSecret: "abC8Q~secret",
        sites: ["https://contoso.sharepoint.com/sites/sales", site],
        oneDrive: true,
        teams: true,
      },
    });
    expect(toConfig(emptyForm("microsoft365"))).toEqual({
      microsoft365: {
        tenantId: "",
        clientId: "",
        clientSecret: "",
        sites: [],
        oneDrive: false,
        teams: false,
      },
    });
    // An edit's blank secret is sent blank, so the WFE keeps the stored one.
    const edit = formFromConfig("microsoft365", {
      microsoft365: {
        tenantId: "contoso.onmicrosoft.com",
        clientId: "00000000-0000-0000-0000-000000000001",
        clientSecret: "",
        sites: ["https://contoso.sharepoint.com/sites/sales", site],
        oneDrive: true,
        teams: true,
      },
    });
    expect(edit).toEqual({
      kind: "microsoft365",
      tenantId: "contoso.onmicrosoft.com",
      clientId: "00000000-0000-0000-0000-000000000001",
      clientSecret: "",
      sites: `https://contoso.sharepoint.com/sites/sales\n${site}`,
      oneDrive: true,
      teams: true,
    });
    expect(toConfig(edit)).toEqual({
      microsoft365: {
        tenantId: "contoso.onmicrosoft.com",
        clientId: "00000000-0000-0000-0000-000000000001",
        clientSecret: "",
        sites: ["https://contoso.sharepoint.com/sites/sales", site],
        oneDrive: true,
        teams: true,
      },
    });
    expect(formFromConfig("microsoft365", { microsoft365: {} })).toEqual(
      emptyForm("microsoft365"),
    );
    expect(hasCredential(emptyForm("microsoft365"))).toBe(false);
    expect(
      hasCredential({ ...edit, clientSecret: "abC8Q~x" } as ConnectionForm),
    ).toBe(true);
    expect(suggestedName(edit)).toBe("Microsoft 365");
    // It connects with the customer's own app only.
    expect(signInConfig(edit)).toBeUndefined();
    const summary = (sites?: string[], oneDrive?: boolean, teams?: boolean) =>
      sourceSummary(
        connector({
          kind: "microsoft365",
          config: { microsoft365: { sites, oneDrive, teams } },
        }),
      );
    expect(summary()).toBe("Every site");
    expect(summary([], true)).toBe("Every site · OneDrive");
    expect(summary(["https://contoso.sharepoint.com/sites/a"])).toBe(
      "https://contoso.sharepoint.com/sites/a",
    );
    expect(summary(["a", "b", "c"], true)).toBe("3 sites · OneDrive");
    expect(summary([], false, true)).toBe("Every site · Teams");
  });

  it("sends a Power BI app with its workspaces and chosen tables", () => {
    expect(emptyForm("powerbi")).toEqual({
      kind: "powerbi",
      tenantId: "",
      clientId: "",
      clientSecret: "",
      workspaces: "",
    });
    const ws =
      "https://app.powerbi.com/groups/aaaaaaaa-0000-0000-0000-000000000001/list";
    expect(
      toConfig(
        {
          kind: "powerbi",
          tenantId: " contoso.onmicrosoft.com ",
          clientId: " 00000000-0000-0000-0000-0000000000b1\n",
          clientSecret: " pBi8Q~secret \n",
          workspaces: `${ws}\n\n bbbbbbbb-0000-0000-0000-000000000002, `,
        },
        ["revenue__3f2a1b9c.Customers", "measures"],
      ),
    ).toEqual({
      powerbi: {
        tenantId: "contoso.onmicrosoft.com",
        clientId: "00000000-0000-0000-0000-0000000000b1",
        clientSecret: "pBi8Q~secret",
        workspaces: [ws, "bbbbbbbb-0000-0000-0000-000000000002"],
        tables: ["revenue__3f2a1b9c.Customers", "measures"],
      },
    });
    // Every table (none chosen) sends no tables: those added later sync too.
    expect(toConfig(emptyForm("powerbi"))).toEqual({
      powerbi: { tenantId: "", clientId: "", clientSecret: "", workspaces: [] },
    });
    // An edit's blank secret is sent blank, so the WFE keeps the stored one.
    const edit = formFromConfig("powerbi", {
      powerbi: {
        tenantId: "contoso.onmicrosoft.com",
        clientId: "00000000-0000-0000-0000-0000000000b1",
        clientSecret: "",
        workspaces: [
          "aaaaaaaa-0000-0000-0000-000000000001",
          "bbbbbbbb-0000-0000-0000-000000000002",
        ],
        tables: ["measures"],
      },
    });
    expect(edit).toEqual({
      kind: "powerbi",
      tenantId: "contoso.onmicrosoft.com",
      clientId: "00000000-0000-0000-0000-0000000000b1",
      clientSecret: "",
      workspaces:
        "aaaaaaaa-0000-0000-0000-000000000001\nbbbbbbbb-0000-0000-0000-000000000002",
    });
    expect(formFromConfig("powerbi", { powerbi: {} })).toEqual(
      emptyForm("powerbi"),
    );
    expect(hasCredential(edit)).toBe(false);
    expect(
      hasCredential({ ...edit, clientSecret: "pBi8Q~x" } as ConnectionForm),
    ).toBe(true);
    expect(suggestedName(edit)).toBe("Power BI");
    expect(signInConfig(edit)).toBeUndefined();
    expect(hasTableChoice("powerbi")).toBe(true);
    const summary = (workspaces?: string[]) =>
      sourceSummary(
        connector({ kind: "powerbi", config: { powerbi: { workspaces } } }),
      );
    expect(summary()).toBe("Every workspace");
    expect(summary(["a"])).toBe("1 workspace");
    expect(summary(["a", "b", "c"])).toBe("3 workspaces");
  });

  it("sends a Databuddy key with its websites and days of history", () => {
    expect(emptyForm("databuddy")).toEqual({
      kind: "databuddy",
      apiKey: "",
      websiteIds: "",
      historyDays: "90",
    });
    expect(
      toConfig({
        kind: "databuddy",
        apiKey: " dbdy_1 \n",
        websiteIds: "web_a\n web_b, ,web_c",
        historyDays: "30",
      }),
    ).toEqual({
      databuddy: {
        apiKey: "dbdy_1",
        websiteIds: ["web_a", "web_b", "web_c"],
        historyDays: 30,
      },
    });
    expect(toConfig(emptyForm("databuddy"))).toEqual({
      databuddy: { apiKey: "", websiteIds: [], historyDays: 90 },
    });
    expect(
      toConfig({
        ...emptyForm("databuddy"),
        historyDays: "",
      } as ConnectionForm),
    ).toEqual({ databuddy: { apiKey: "", websiteIds: [], historyDays: 0 } });
    // An edit's blank key is sent blank, so the WFE keeps the stored one.
    const edit = formFromConfig("databuddy", {
      databuddy: { apiKey: "", websiteIds: ["web_a", "web_b"], historyDays: 7 },
    });
    expect(edit).toEqual({
      kind: "databuddy",
      apiKey: "",
      websiteIds: "web_a\nweb_b",
      historyDays: "7",
    });
    expect(toConfig(edit)).toEqual({
      databuddy: { apiKey: "", websiteIds: ["web_a", "web_b"], historyDays: 7 },
    });
    expect(formFromConfig("databuddy", { databuddy: {} })).toEqual(
      emptyForm("databuddy"),
    );
    expect(databuddyWebsites(" , \n")).toEqual([]);
  });

  it("reads Drive folder ids from ids and links, each once", () => {
    expect(
      driveFolderIds(
        [
          "https://drive.google.com/drive/folders/1AbC_d-9?usp=sharing",
          "https://drive.google.com/drive/u/0/folders/0ADrv1",
          "https://drive.google.com/open?id=1Open",
          " 1Bare ,1AbC_d-9",
          "not a link",
        ].join("\n"),
      ),
    ).toEqual(["1AbC_d-9", "0ADrv1", "1Open", "1Bare", "not", "a", "link"]);
    expect(driveFolderIds(" , \n")).toEqual([]);
    expect(driveFolders({ folders: null, pdfSets: true })).toEqual({});
    expect(driveFolders({ folders: "", pdfSets: false })).toEqual({
      driveFolders: { folderIds: [], pdfSetPerFolder: false },
    });
    expect(hasCredential(emptyForm("databuddy"))).toBe(false);
    expect(
      hasCredential({
        ...emptyForm("databuddy"),
        apiKey: "dbdy_1",
      } as ConnectionForm),
    ).toBe(true);
    expect(suggestedName(emptyForm("databuddy"))).toBe("Databuddy");
    // Databuddy connects with a key only.
    expect(signInConfig(emptyForm("databuddy"))).toBeUndefined();
    const summary = (websiteIds?: string[]) =>
      sourceSummary(
        connector({ kind: "databuddy", config: { databuddy: { websiteIds } } }),
      );
    expect(summary()).toBe("Every website");
    expect(summary(["web_a", "web_b"])).toBe("web_a, web_b");
    expect(summary(["a", "b", "c"])).toBe("3 websites");
  });

  // SQL Server shares the database form: port 1433, a schema (dbo unless
  // typed) and cursor columns, which it follows tables by; the password
  // never comes back, so an edit starts blank.
  it("round-trips a SQL Server form through its config", () => {
    expect(emptyForm("sqlserver")).toMatchObject({ port: "1433", schema: "" });
    const form = {
      ...emptyForm("sqlserver"),
      host: " sql.example.com ",
      database: "Sales",
      user: "foundry_readonly",
      password: " p w ",
      schema: " crm ",
      cursorColumns: "Customers rv\nnope",
    } as ConnectionForm;
    expect(toConfig(form, ["Customers"])).toEqual({
      sqlserver: {
        host: "sql.example.com",
        port: 1433,
        database: "Sales",
        user: "foundry_readonly",
        password: " p w ",
        schema: "crm",
        tables: ["Customers"],
        cursorColumns: { Customers: "rv" },
      },
    });
    // PostgreSQL and MySQL follow tables by a cursor too, below log capture.
    expect(
      toConfig({
        ...emptyForm("postgres"),
        host: "h",
        database: "d",
        user: "u",
        password: "p",
        cursorColumns: "orders updated_at",
      } as ConnectionForm),
    ).toHaveProperty("postgres.cursorColumns", { orders: "updated_at" });
    const stored = {
      sqlserver: {
        host: "sql.example.com",
        port: 1433,
        database: "Sales",
        user: "foundry_readonly",
        password: "",
        schema: "crm",
        tables: ["Customers"],
        disableTls: true,
        ca: "",
        cursorColumns: { Customers: "rv" },
      },
    };
    expect(formFromConfig("sqlserver", stored)).toEqual({
      ...form,
      host: "sql.example.com",
      password: "",
      schema: "crm",
      tls: "disable",
      cursorColumns: "Customers rv",
    });
    expect(hasCredential(emptyForm("sqlserver"))).toBe(false);
    expect(suggestedName(emptyForm("sqlserver"))).toBe("SQL Server");
    expect(suggestedName(form)).toBe("Sales");
    expect(
      sourceSummary(connector({ kind: "sqlserver", config: stored })),
    ).toBe("foundry_readonly@sql.example.com:1433/Sales");
  });

  // Snowflake's form sends its account, key and scope, its schemas and
  // cursor columns parsed from text, and comes back without the key.
  it("round-trips a Snowflake form through its config", () => {
    expect(
      parseCursorColumns(
        "SALES.ORDERS UPDATED_AT\n SALES.ITEMS: ID \nSALES.X=V\nnope\n",
      ),
    ).toEqual({
      "SALES.ORDERS": "UPDATED_AT",
      "SALES.ITEMS": "ID",
      "SALES.X": "V",
    });
    const form = {
      ...emptyForm("snowflake"),
      account: " myorg-myaccount ",
      user: "FOUNDRY",
      privateKey: "\n-----BEGIN PRIVATE KEY-----\n",
      warehouse: "FOUNDRY_XS",
      database: "ANALYTICS",
      schemas: "SALES, FINANCE",
      cursorColumns: "SALES.ORDERS UPDATED_AT",
    } as ConnectionForm;
    expect(toConfig(form, ["SALES.ORDERS"])).toEqual({
      snowflake: {
        account: "myorg-myaccount",
        user: "FOUNDRY",
        privateKey: "-----BEGIN PRIVATE KEY-----",
        warehouse: "FOUNDRY_XS",
        database: "ANALYTICS",
        schemas: ["SALES", "FINANCE"],
        tables: ["SALES.ORDERS"],
        cursorColumns: { "SALES.ORDERS": "UPDATED_AT" },
      },
    });
    expect(
      toConfig({
        ...form,
        role: " R ",
        schemas: "",
        cursorColumns: "",
      } as ConnectionForm),
    ).toEqual({
      snowflake: {
        account: "myorg-myaccount",
        user: "FOUNDRY",
        privateKey: "-----BEGIN PRIVATE KEY-----",
        role: "R",
        warehouse: "FOUNDRY_XS",
        database: "ANALYTICS",
      },
    });
    const stored = {
      snowflake: {
        account: "myorg-myaccount",
        user: "FOUNDRY",
        privateKey: "",
        role: "",
        warehouse: "FOUNDRY_XS",
        database: "ANALYTICS",
        schemas: ["SALES", "FINANCE"],
        tables: ["SALES.ORDERS"],
        cursorColumns: { "SALES.ORDERS": "UPDATED_AT" },
      },
    };
    expect(formFromConfig("snowflake", stored)).toEqual({
      ...emptyForm("snowflake"),
      account: "myorg-myaccount",
      user: "FOUNDRY",
      warehouse: "FOUNDRY_XS",
      database: "ANALYTICS",
      schemas: "SALES\nFINANCE",
      cursorColumns: "SALES.ORDERS UPDATED_AT",
    });
    expect(hasCredential(emptyForm("snowflake"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(emptyForm("snowflake"))).toBe("Snowflake");
    expect(suggestedName(form)).toBe("ANALYTICS");
    expect(
      sourceSummary(connector({ kind: "snowflake", config: stored })),
    ).toBe("FOUNDRY@myorg-myaccount/ANALYTICS");
  });

  // Oracle's form sends its server, service, password byte for byte, its
  // schemas and cursor columns parsed from text, and its certificate checks
  // only with TCPS; it comes back without the password.
  it("round-trips an Oracle form through its config", () => {
    expect(emptyForm("oracle")).toEqual({
      kind: "oracle",
      host: "",
      port: "1521",
      serviceName: "",
      user: "",
      password: "",
      schemas: "",
      tls: "verify",
      ca: "",
      serverCertDn: "",
      cursorColumns: "",
    });
    const form = {
      ...emptyForm("oracle"),
      host: " db.example.com ",
      port: "2484",
      serviceName: " ORCLPDB1 ",
      user: " FOUNDRY ",
      password: " pw ",
      schemas: "SALES, HR\nFINANCE",
      ca: "-----BEGIN CERTIFICATE-----",
      serverCertDn: " CN=db,O=Acme ",
      cursorColumns: "SALES.ORDERS UPDATED_AT\nnope",
    } as ConnectionForm;
    expect(toConfig(form, ["SALES.ORDERS"])).toEqual({
      oracle: {
        host: "db.example.com",
        port: 2484,
        serviceName: "ORCLPDB1",
        user: "FOUNDRY",
        password: " pw ",
        schemas: ["SALES", "HR", "FINANCE"],
        tables: ["SALES.ORDERS"],
        ca: "-----BEGIN CERTIFICATE-----",
        serverCertDn: "CN=db,O=Acme",
        cursorColumns: { "SALES.ORDERS": "UPDATED_AT" },
      },
    });
    // No TLS sends no certificate checks; a blank port is the default.
    expect(
      toConfig({
        ...form,
        port: "",
        tls: "disable",
        schemas: "",
        cursorColumns: "",
      } as ConnectionForm),
    ).toEqual({
      oracle: {
        host: "db.example.com",
        port: 0,
        serviceName: "ORCLPDB1",
        user: "FOUNDRY",
        password: " pw ",
        disableTls: true,
      },
    });
    const stored = {
      oracle: {
        host: "db.example.com",
        port: 2484,
        serviceName: "ORCLPDB1",
        user: "FOUNDRY",
        password: "",
        schemas: ["SALES", "HR"],
        tables: ["SALES.ORDERS"],
        disableTls: false,
        ca: "",
        serverCertDn: "CN=db,O=Acme",
        cursorColumns: { "SALES.ORDERS": "UPDATED_AT" },
      },
    };
    expect(formFromConfig("oracle", stored)).toEqual({
      ...emptyForm("oracle"),
      host: "db.example.com",
      port: "2484",
      serviceName: "ORCLPDB1",
      user: "FOUNDRY",
      schemas: "SALES\nHR",
      serverCertDn: "CN=db,O=Acme",
      cursorColumns: "SALES.ORDERS UPDATED_AT",
    });
    expect(
      formFromConfig("oracle", {
        oracle: { ...stored.oracle, port: 0, disableTls: true },
      }),
    ).toMatchObject({ port: "1521", tls: "disable" });
    expect(formFromConfig("oracle", { snowflake: {} })).toEqual(
      emptyForm("oracle"),
    );
    expect(
      tlsHint(
        "TLS verification failed: the server's certificate isn't for host db",
        "oracle",
      ),
    ).toBe(
      "If the database has no certificate Helix can verify, paste its CA certificate, or choose No TLS (the password stays encrypted), both under Connection options › Encryption.",
    );
    expect(hasCredential(emptyForm("oracle"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(emptyForm("oracle"))).toBe("Oracle");
    expect(suggestedName(form)).toBe("ORCLPDB1");
    expect(sourceSummary(connector({ kind: "oracle", config: stored }))).toBe(
      "FOUNDRY@db.example.com:2484/ORCLPDB1",
    );
    expect(
      sourceSummary(
        connector({
          kind: "oracle",
          config: { oracle: { host: "db", serviceName: "S" } },
        }),
      ),
    ).toBe("db/S");
  });

  // Redshift sends its endpoint, database and schema with one sign-in: a
  // database user's password, byte for byte, or an IAM role, which has
  // none; it comes back without the password.
  it("round-trips a Redshift form through its config, with either sign-in", () => {
    const host = "sales.c1abc2.us-west-2.redshift.amazonaws.com";
    const form = {
      ...emptyForm("redshift"),
      host: ` ${host} `,
      database: " dev ",
      user: " foundry_reader ",
      password: " pw ",
      cursorColumns: "orders updated_at",
    } as ConnectionForm;
    expect(emptyForm("redshift")).toMatchObject({
      access: "password",
      port: "",
      schema: "",
    });
    expect(toConfig(form, ["orders"])).toEqual({
      redshift: {
        host,
        port: 0,
        database: "dev",
        tables: ["orders"],
        cursorColumns: { orders: "updated_at" },
        password: { user: "foundry_reader", password: " pw " },
      },
    });
    const role = {
      ...form,
      access: "role",
      roleArn: " arn:aws:iam::222222222222:role/helix-foundry ",
      port: "5440",
      schema: " sales ",
      cursorColumns: "",
    } as ConnectionForm;
    expect(toConfig(role)).toEqual({
      redshift: {
        host,
        port: 5440,
        database: "dev",
        schema: "sales",
        role: { roleArn: "arn:aws:iam::222222222222:role/helix-foundry" },
      },
    });
    const stored = {
      redshift: {
        host,
        port: 5439,
        database: "dev",
        schema: "public",
        tables: ["orders"],
        cursorColumns: { orders: "updated_at" },
        password: { user: "foundry_reader", password: "" },
      },
    };
    expect(formFromConfig("redshift", stored)).toEqual({
      ...emptyForm("redshift"),
      host,
      port: "5439",
      database: "dev",
      schema: "public",
      user: "foundry_reader",
      cursorColumns: "orders updated_at",
    });
    const storedRole = {
      redshift: {
        host,
        database: "dev",
        role: { roleArn: "arn:aws:iam::222222222222:role/helix-foundry" },
      },
    };
    expect(formFromConfig("redshift", storedRole)).toMatchObject({
      access: "role",
      roleArn: "arn:aws:iam::222222222222:role/helix-foundry",
      user: "",
      port: "",
    });
    expect(hasCredential(emptyForm("redshift"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(hasCredential({ ...role, roleArn: " " } as ConnectionForm)).toBe(
      false,
    );
    expect(hasCredential(role)).toBe(true);
    expect(suggestedName(emptyForm("redshift"))).toBe("Amazon Redshift");
    expect(suggestedName(form)).toBe("dev");
    expect(sourceSummary(connector({ kind: "redshift", config: stored }))).toBe(
      `foundry_reader@${host}:5439/dev`,
    );
    expect(
      sourceSummary(connector({ kind: "redshift", config: storedRole })),
    ).toBe(`${host}/dev · IAM role`);
  });

  // Databricks' form sends its workspace, warehouse and catalogs, its
  // schemas and cursor columns parsed from text, and the one credential its
  // sign-in names; it comes back without the secret, its sign-in kept.
  it("round-trips a Databricks form through its config, either way it signs in", () => {
    const form = {
      ...emptyForm("databricks"),
      workspaceUrl: " https://dbc-a1b2c3d4-e5f6.cloud.databricks.com ",
      warehouseId: " /sql/1.0/warehouses/abcdef0123456789 ",
      clientId: " 6f1c2b0e-8d3a-4c5e-9f00-0123456789ab ",
      clientSecret: "\ndose0123 ",
      token: "dapi-not-sent",
      catalogs: "main, finance",
      schemas: "main.sales\nfinance.ledger",
      cursorColumns: "main.sales.orders updated_at",
    } as ConnectionForm;
    expect(form.kind === "databricks" && form.auth).toBe("oauth");
    expect(toConfig(form, ["main.sales.orders"])).toEqual({
      databricks: {
        workspaceUrl: "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com",
        warehouseId: "/sql/1.0/warehouses/abcdef0123456789",
        catalogs: ["main", "finance"],
        schemas: ["main.sales", "finance.ledger"],
        tables: ["main.sales.orders"],
        cursorColumns: { "main.sales.orders": "updated_at" },
        oauth: {
          clientId: "6f1c2b0e-8d3a-4c5e-9f00-0123456789ab",
          clientSecret: "dose0123",
        },
      },
    });
    const token = {
      ...form,
      auth: "token",
      token: " dapi0123 ",
      schemas: "",
      cursorColumns: "",
    } as ConnectionForm;
    expect(toConfig(token)).toEqual({
      databricks: {
        workspaceUrl: "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com",
        warehouseId: "/sql/1.0/warehouses/abcdef0123456789",
        catalogs: ["main", "finance"],
        token: { token: "dapi0123" },
      },
    });
    const stored = {
      databricks: {
        workspaceUrl: "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com",
        warehouseId: "abcdef0123456789",
        catalogs: ["main"],
        schemas: ["main.sales"],
        tables: ["main.sales.orders"],
        cursorColumns: { "main.sales.orders": "updated_at" },
        oauth: { clientId: "6f1c2b0e-8d3a-4c5e-9f00-0123456789ab" },
      },
    };
    expect(formFromConfig("databricks", stored)).toEqual({
      ...emptyForm("databricks"),
      workspaceUrl: "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com",
      warehouseId: "abcdef0123456789",
      clientId: "6f1c2b0e-8d3a-4c5e-9f00-0123456789ab",
      catalogs: "main",
      schemas: "main.sales",
      cursorColumns: "main.sales.orders updated_at",
    });
    expect(
      formFromConfig("databricks", {
        databricks: {
          workspaceUrl: stored.databricks.workspaceUrl,
          catalogs: ["main"],
          token: {},
        },
      }),
    ).toMatchObject({ auth: "token", clientId: "" });
    expect(hasCredential(emptyForm("databricks"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    // The token in the form isn't the credential while OAuth is chosen.
    expect(hasCredential({ ...form, clientSecret: "" } as ConnectionForm)).toBe(
      false,
    );
    expect(hasCredential(token)).toBe(true);
    expect(suggestedName(emptyForm("databricks"))).toBe("Databricks");
    expect(suggestedName(form)).toBe("Databricks");
    expect(
      suggestedName({ ...form, catalogs: "`main`" } as ConnectionForm),
    ).toBe("main (Databricks)");
    expect(
      sourceSummary(connector({ kind: "databricks", config: stored })),
    ).toBe("dbc-a1b2c3d4-e5f6.cloud.databricks.com · main");
    expect(configKind(stored)).toBe("databricks");
  });

  // Amazon's form sends its region, marketplaces, app and history start,
  // and its secret pair trimmed; it comes back without the pair, and a
  // region's marketplaces name its countries.
  it("round-trips an Amazon seller form through its config", () => {
    expect(emptyForm("amazon_seller")).toEqual({
      kind: "amazon_seller",
      region: "na",
      marketplaces: [],
      clientId: "",
      clientSecret: "",
      refreshToken: "",
      extraTables: [],
      reportMonths: "",
      historyStart: "",
    });
    const form = {
      ...emptyForm("amazon_seller"),
      region: "eu",
      marketplaces: ["A1PA6795UKMFR9", "A13V1IB3VIYZZH"],
      clientId: " amzn1.application-oa2-client.abc ",
      clientSecret: " amzn1.oa2-cs.v1.def ",
      refreshToken: " Atzr|ghij\n",
      historyStart: " 2022-06-01 ",
    } as ConnectionForm;
    expect(toConfig(form)).toEqual({
      amazonSeller: {
        region: "eu",
        marketplaceIds: ["A1PA6795UKMFR9", "A13V1IB3VIYZZH"],
        clientId: "amzn1.application-oa2-client.abc",
        clientSecret: "amzn1.oa2-cs.v1.def",
        refreshToken: "Atzr|ghij",
        historyStart: "2022-06-01",
      },
    });
    const stored = {
      amazonSeller: {
        region: "eu",
        marketplaceIds: ["A1PA6795UKMFR9", "A13V1IB3VIYZZH"],
        clientId: "amzn1.application-oa2-client.abc",
        clientSecret: "",
        refreshToken: "",
        historyStart: "2022-06-01",
      },
    };
    expect(formFromConfig("amazon_seller", stored)).toEqual({
      ...emptyForm("amazon_seller"),
      region: "eu",
      marketplaces: ["A1PA6795UKMFR9", "A13V1IB3VIYZZH"],
      clientId: "amzn1.application-oa2-client.abc",
      historyStart: "2022-06-01",
    });
    expect(
      formFromConfig("amazon_seller", { amazonSeller: { region: "xx" } }),
    ).toEqual(emptyForm("amazon_seller"));
    expect(hasCredential(emptyForm("amazon_seller"))).toBe(false);
    expect(hasCredential({ ...form, refreshToken: "" } as ConnectionForm)).toBe(
      false,
    );
    expect(hasCredential(form)).toBe(true);
    expect(credentialName(form)).toBe(
      "the client secret and the refresh token",
    );
    expect(suggestedName(form)).toBe("Amazon Seller Central (EU)");
    expect(
      sourceSummary(connector({ kind: "amazon_seller", config: stored })),
    ).toBe("EU · Germany, France");
    expect(amazonSummary({ region: "na" })).toBe("NA · every marketplace");
    expect(
      amazonSummary({
        region: "eu",
        marketplaceIds: AMAZON_MARKETPLACES.eu.slice(0, 4).map(([id]) => id),
      }),
    ).toBe("EU · 4 marketplaces");
    expect(amazonSummary({ marketplaceIds: ["X1"] })).toBe("X1");
    expect(configKind(stored)).toBe("amazon_seller");

    // Optional tables go in the backend's order, months only with a dated
    // report stream.
    const extra = {
      ...form,
      extraTables: ["seller_performance", "storage_fees"],
      reportMonths: "6",
    } as ConnectionForm;
    expect(toConfig(extra)).toMatchObject({
      amazonSeller: {
        extraTables: ["storage_fees", "seller_performance"],
        reportMonths: 6,
      },
    });
    expect(
      toConfig({
        ...extra,
        extraTables: ["seller_performance"],
      } as ConnectionForm),
    ).not.toHaveProperty("amazonSeller.reportMonths");
    expect(toConfig(form)).not.toHaveProperty("amazonSeller.extraTables");
    expect(
      formFromConfig("amazon_seller", {
        amazonSeller: {
          ...stored.amazonSeller,
          extraTables: ["storage_fees"],
          reportMonths: 6,
        },
      }),
    ).toMatchObject({ extraTables: ["storage_fees"], reportMonths: "6" });
    expect(AMAZON_OPTIONAL_TABLES.map(([t]) => t)).toEqual([
      "transaction_breakdowns",
      "fba_fee_estimates",
      "fba_inventory_ledger",
      "storage_fees",
      "long_term_storage_fees",
      "storage_overage_fees",
      "reimbursements",
      "removal_orders",
      "removal_shipments",
      "stranded_inventory",
      "replacements",
      "seller_feedback",
      "seller_performance",
      "vat_transactions",
    ]);
    expect(amazonDated("fba_inventory_ledger")).toBe(true);
    expect(amazonDated("storage_fees")).toBe(true);
    expect(amazonDated("vat_transactions")).toBe(true);
    expect(amazonDated("seller_performance")).toBe(false);
    expect(amazonDated("transaction_breakdowns")).toBe(false);
  });

  // eBay's form sends its App ID and history start, and its secrets
  // trimmed; it comes back with neither secret, and the Cert ID and the
  // refresh token go together.
  it("round-trips an eBay form through its config", () => {
    expect(emptyForm("ebay")).toEqual({
      kind: "ebay",
      clientId: "",
      clientSecret: "",
      refreshToken: "",
      signingKey: "",
      signingJwe: "",
      historyStart: "",
    });
    const form = {
      ...emptyForm("ebay"),
      clientId: " Acme-Foundry-PRD-0a1b ",
      clientSecret: " PRD-2c3d ",
      refreshToken: " v^1.1#mock4e5f\n",
      signingKey: " mock-key ",
      signingJwe: " a.b.c.d.e ",
      historyStart: " 2025-06-01 ",
    } as ConnectionForm;
    expect(toConfig(form)).toEqual({
      ebay: {
        clientId: "Acme-Foundry-PRD-0a1b",
        clientSecret: "PRD-2c3d",
        refreshToken: "v^1.1#mock4e5f",
        signingPrivateKey: "mock-key",
        signingJwe: "a.b.c.d.e",
        historyStart: "2025-06-01",
      },
    });
    const stored = {
      ebay: {
        clientId: "Acme-Foundry-PRD-0a1b",
        clientSecret: "",
        refreshToken: "",
        historyStart: "2025-06-01",
      },
    };
    expect(formFromConfig("ebay", stored)).toEqual({
      ...emptyForm("ebay"),
      clientId: "Acme-Foundry-PRD-0a1b",
      historyStart: "2025-06-01",
    });
    expect(hasCredential(emptyForm("ebay"))).toBe(false);
    expect(hasCredential({ ...form, refreshToken: "" } as ConnectionForm)).toBe(
      false,
    );
    expect(hasCredential(form)).toBe(true);
    expect(credentialName(form)).toBe("the Cert ID and the refresh token");
    expect(suggestedName(form)).toBe("eBay");
    // No sign-in: WorkOS Pipes has no eBay provider.
    expect(signInConfig(form)).toBeUndefined();
    expect(sourceSummary(connector({ kind: "ebay", config: stored }))).toBe(
      "From 2025-06-01",
    );
    expect(configKind(stored)).toBe("ebay");
  });

  // Convex's form sends its deployment URL and deploy key trimmed, with the
  // tables chosen; it comes back without the key, named by its deployment.
  it("round-trips a Convex form through its config", () => {
    expect(emptyForm("convex")).toEqual({
      kind: "convex",
      deploymentUrl: "",
      apiKey: "",
    });
    const form = {
      ...emptyForm("convex"),
      deploymentUrl: " https://Happy-Otter-123.convex.cloud/ ",
      apiKey: " prod:happy-otter-123|eyJ0b2tlbiI6ImFiYyJ9\n",
    } as ConnectionForm;
    expect(toConfig(form, ["users", "messages"])).toEqual({
      convex: {
        deploymentUrl: "https://Happy-Otter-123.convex.cloud/",
        apiKey: "prod:happy-otter-123|eyJ0b2tlbiI6ImFiYyJ9",
        tables: ["users", "messages"],
      },
    });
    expect(toConfig(form)).toEqual({
      convex: {
        deploymentUrl: "https://Happy-Otter-123.convex.cloud/",
        apiKey: "prod:happy-otter-123|eyJ0b2tlbiI6ImFiYyJ9",
      },
    });
    const stored = {
      convex: {
        deploymentUrl: "https://happy-otter-123.convex.cloud",
        apiKey: "",
        tables: ["users"],
      },
    };
    expect(formFromConfig("convex", stored)).toEqual({
      ...emptyForm("convex"),
      deploymentUrl: "https://happy-otter-123.convex.cloud",
    });
    expect(formFromConfig("convex", { convex: {} })).toEqual(
      emptyForm("convex"),
    );
    expect(hasCredential(emptyForm("convex"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(credentialName(form)).toBe("the deploy key");
    expect(suggestedName(emptyForm("convex"))).toBe("Convex");
    expect(suggestedName(form)).toBe("happy-otter-123 (Convex)");
    expect(
      suggestedName({
        ...form,
        deploymentUrl: "convex.example.com:8443",
      } as ConnectionForm),
    ).toBe("convex.example.com:8443 (Convex)");
    expect(sourceSummary(connector({ kind: "convex", config: stored }))).toBe(
      "happy-otter-123.convex.cloud",
    );
    expect(
      sourceSummary(connector({ kind: "convex", config: { convex: {} } })),
    ).toBe("");
    expect(configKind(stored)).toBe("convex");
    expect(convexHost(" https://Happy-Otter-123.convex.cloud/ ")).toBe(
      "happy-otter-123.convex.cloud",
    );
    expect(convexHost("convex.example.com:8443/x")).toBe(
      "convex.example.com:8443",
    );
    expect(convexHost("  ")).toBe("");
  });

  // Shopify's form sends its store, Client ID and secret (or a custom app's
  // token) trimmed; it comes back without the secret, named by its store.
  it("round-trips a Shopify form through its config", () => {
    expect(emptyForm("shopify")).toEqual({
      kind: "shopify",
      shop: "",
      clientId: "",
      apiKey: "",
      historyStart: "",
      sales: false,
    });
    const form = {
      ...emptyForm("shopify"),
      shop: " https://admin.shopify.com/store/Acme ",
      clientId: " abc123 ",
      apiKey: " fake-client-secret-0000\n",
      historyStart: " 2025-01-01 ",
    } as ConnectionForm;
    expect(toConfig(form)).toEqual({
      shopify: {
        shop: "https://admin.shopify.com/store/Acme",
        clientId: "abc123",
        apiKey: "fake-client-secret-0000",
        historyStart: "2025-01-01",
        sales: false,
      },
    });
    // Sales are kept once chosen, both ways.
    expect(toConfig({ ...form, sales: true } as ConnectionForm)).toMatchObject({
      shopify: { sales: true },
    });
    expect(
      formFromConfig("shopify", { shopify: { sales: true } }),
    ).toMatchObject({ sales: true });
    const stored = {
      shopify: {
        shop: "acme.myshopify.com",
        clientId: "abc123",
        apiKey: "",
        historyStart: "2025-01-01",
      },
    };
    expect(formFromConfig("shopify", stored)).toEqual({
      ...emptyForm("shopify"),
      shop: "acme.myshopify.com",
      clientId: "abc123",
      historyStart: "2025-01-01",
    });
    expect(formFromConfig("shopify", { shopify: {} })).toEqual(
      emptyForm("shopify"),
    );
    expect(hasCredential(emptyForm("shopify"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(credentialName(form)).toBe("the client secret");
    expect(credentialName(emptyForm("shopify"))).toBe("the access token");
    expect(suggestedName(emptyForm("shopify"))).toBe("Shopify");
    expect(suggestedName(form)).toBe("acme (Shopify)");
    expect(
      suggestedName({ ...form, shop: "shop.acme.com" } as ConnectionForm),
    ).toBe("Shopify");
    expect(sourceSummary(connector({ kind: "shopify", config: stored }))).toBe(
      "acme.myshopify.com",
    );
    expect(
      sourceSummary(connector({ kind: "shopify", config: { shopify: {} } })),
    ).toBe("");
    expect(configKind(stored)).toBe("shopify");
    expect(hasTableChoice("shopify")).toBe(false);
  });

  // A store's name comes from its name, its myshopify.com domain or a URL of
  // it or its admin; anything else is no store.
  it.each([
    [" Acme ", "acme"],
    ["acme.myshopify.com", "acme"],
    ["https://acme.myshopify.com/admin", "acme"],
    ["admin.shopify.com/store/acme/orders", "acme"],
    ["https://admin.shopify.com/store/Acme-2", "acme-2"],
    ["admin.shopify.com", ""],
    ["http://acme.myshopify.com", ""],
    ["shop.acme.com", ""],
    ["-acme", ""],
    ["user@acme.myshopify.com", ""],
    ["", ""],
  ])("reads the Shopify store in %j as %j", (typed, store) => {
    expect(shopifyStore(typed)).toBe(store);
  });

  // Klaviyo's form sends its key trimmed, its history start, metric and
  // segment ids from text and whether to read predictive analytics; it comes
  // back without the key, summarised by its history start and segments.
  it("round-trips a Klaviyo form through its config", () => {
    expect(emptyForm("klaviyo")).toEqual({
      kind: "klaviyo",
      apiKey: "",
      historyStart: "",
      eventMetricIds: "",
      segmentIds: "",
      conversionMetricId: "",
      predictiveAnalytics: false,
    });
    const form = {
      ...emptyForm("klaviyo"),
      apiKey: " pk_" + "Fake0".repeat(5) + "\n",
      historyStart: " 2022-06-01 ",
      eventMetricIds: "UZf8Rk\n WqA9yd, ",
      segmentIds: "Xv7PqL",
      conversionMetricId: " UZf8Rk ",
      predictiveAnalytics: true,
    } as ConnectionForm;
    expect(toConfig(form)).toEqual({
      klaviyo: {
        apiKey: "pk_" + "Fake0".repeat(5),
        historyStart: "2022-06-01",
        eventMetricIds: ["UZf8Rk", "WqA9yd"],
        segmentIds: ["Xv7PqL"],
        conversionMetricId: "UZf8Rk",
        predictiveAnalytics: true,
      },
    });
    expect(toConfig(emptyForm("klaviyo"))).toEqual({
      klaviyo: {
        apiKey: "",
        historyStart: "",
        eventMetricIds: [],
        segmentIds: [],
        conversionMetricId: "",
        predictiveAnalytics: false,
      },
    });
    const stored = {
      klaviyo: {
        apiKey: "",
        historyStart: "2022-06-01",
        eventMetricIds: ["UZf8Rk", "WqA9yd"],
        segmentIds: ["Hn2TzM", "Xv7PqL"],
        conversionMetricId: "UZf8Rk",
        predictiveAnalytics: true,
      },
    };
    expect(formFromConfig("klaviyo", stored)).toEqual({
      ...emptyForm("klaviyo"),
      historyStart: "2022-06-01",
      eventMetricIds: "UZf8Rk\nWqA9yd",
      segmentIds: "Hn2TzM\nXv7PqL",
      conversionMetricId: "UZf8Rk",
      predictiveAnalytics: true,
    });
    expect(formFromConfig("klaviyo", { klaviyo: {} })).toEqual(
      emptyForm("klaviyo"),
    );
    expect(hasCredential(emptyForm("klaviyo"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(form)).toBe("Klaviyo");
    expect(sourceSummary(connector({ kind: "klaviyo", config: stored }))).toBe(
      "From 2022-06-01 · 2 segments",
    );
    expect(
      sourceSummary(
        connector({
          kind: "klaviyo",
          config: { klaviyo: { segmentIds: ["Xv7PqL"] } },
        }),
      ),
    ).toBe("1 segment");
    expect(
      sourceSummary(connector({ kind: "klaviyo", config: { klaviyo: {} } })),
    ).toBe("");
    expect(configKind(stored)).toBe("klaviyo");
  });

  // Meta Ads' form sends its token trimmed, its ad account ids split, and a
  // history start only when one is typed; it comes back without the token,
  // its accounts as digits under protojson's metaAds.
  it("round-trips a Meta Ads form through its config", () => {
    expect(emptyForm("meta_ads")).toEqual({
      kind: "meta_ads",
      apiKey: "",
      adAccountIds: "",
      historyStart: "",
      productInsights: false,
      monthlyInvoices: false,
      productMonths: "",
      breakdowns: [],
      catalogIds: "",
    });
    const form = {
      ...emptyForm("meta_ads"),
      apiKey: " metaToken\n",
      adAccountIds: "act_1234567890\n 2345678901, ",
      historyStart: " 2022-06-01 ",
    } as ConnectionForm;
    expect(toConfig(form)).toEqual({
      metaAds: {
        apiKey: "metaToken",
        adAccountIds: ["act_1234567890", "2345678901"],
        historyStart: "2022-06-01",
        monthlyInvoices: false,
        catalogIds: [],
      },
    });
    expect(toConfig(emptyForm("meta_ads"))).toEqual({
      metaAds: {
        apiKey: "",
        adAccountIds: [],
        monthlyInvoices: false,
        catalogIds: [],
      },
    });
    const stored = {
      metaAds: {
        apiKey: "",
        adAccountIds: ["1234567890", "2345678901"],
        historyStart: "2022-06-01",
      },
    };
    expect(formFromConfig("meta_ads", stored)).toEqual({
      ...emptyForm("meta_ads"),
      adAccountIds: "1234567890\n2345678901",
      historyStart: "2022-06-01",
    });
    expect(formFromConfig("meta_ads", { metaAds: {} })).toEqual(
      emptyForm("meta_ads"),
    );
    expect(hasCredential(emptyForm("meta_ads"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(emptyForm("meta_ads"))).toBe("Meta Ads");
    expect(suggestedName(form)).toBe("Meta Ads");
    expect(
      suggestedName({
        ...form,
        adAccountIds: " 1234567890 ",
      } as ConnectionForm),
    ).toBe("Meta Ads act_1234567890");
    expect(
      suggestedName({ ...form, adAccountIds: "act_42" } as ConnectionForm),
    ).toBe("Meta Ads act_42");
    expect(sourceSummary(connector({ kind: "meta_ads", config: stored }))).toBe(
      "act_1234567890, act_2345678901 · from 2022-06-01",
    );
    expect(
      sourceSummary(
        connector({
          kind: "meta_ads",
          config: { metaAds: { adAccountIds: ["1", "2", "3"] } },
        }),
      ),
    ).toBe("3 ad accounts");
    expect(
      sourceSummary(connector({ kind: "meta_ads", config: { metaAds: {} } })),
    ).toBe("Every ad account");
    expect(configKind(stored)).toBe("meta_ads");
  });

  // Catalog product insights are sent only when ticked, and come back ticked.
  it("sends a Meta Ads connection's choice of catalog product insights", () => {
    const form = {
      ...emptyForm("meta_ads"),
      apiKey: "metaToken",
      productInsights: true,
    } as ConnectionForm;
    expect(toConfig(form)).toEqual({
      metaAds: {
        apiKey: "metaToken",
        adAccountIds: [],
        productInsights: true,
        monthlyInvoices: false,
        catalogIds: [],
      },
    });
    const stored = {
      metaAds: { historyStart: "2026-01-01", productInsights: true },
    };
    expect(formFromConfig("meta_ads", stored)).toEqual({
      ...emptyForm("meta_ads"),
      historyStart: "2026-01-01",
      productInsights: true,
    });
    expect(sourceSummary(connector({ kind: "meta_ads", config: stored }))).toBe(
      "Every ad account · from 2026-01-01 · by product",
    );
  });

  // Product months go only with product insights and past 2; breakdowns in
  // the backend's order; catalogs split as ad accounts are.
  it("sends a Meta Ads connection's months, breakdowns and catalogs", () => {
    const form = {
      ...emptyForm("meta_ads"),
      apiKey: "metaToken",
      productInsights: true,
      productMonths: "12",
      breakdowns: ["hourly", "region"],
      catalogIds: "4567890123456789\n 5678901234567890, ",
    } as ConnectionForm;
    expect(toConfig(form)).toEqual({
      metaAds: {
        apiKey: "metaToken",
        adAccountIds: [],
        productInsights: true,
        productMonths: 12,
        breakdowns: ["region", "hourly"],
        monthlyInvoices: false,
        catalogIds: ["4567890123456789", "5678901234567890"],
      },
    });
    expect(
      toConfig({
        ...form,
        productInsights: false,
        productMonths: "12",
      } as ConnectionForm),
    ).not.toHaveProperty("metaAds.productMonths");
    expect(
      toConfig({ ...form, productMonths: "2" } as ConnectionForm),
    ).not.toHaveProperty("metaAds.productMonths");
    const stored = {
      metaAds: {
        productInsights: true,
        productMonths: 12,
        breakdowns: ["region", "hourly"],
        catalogIds: ["4567890123456789"],
      },
    };
    expect(formFromConfig("meta_ads", stored)).toEqual({
      ...emptyForm("meta_ads"),
      productInsights: true,
      productMonths: "12",
      breakdowns: ["region", "hourly"],
      catalogIds: "4567890123456789",
    });
    expect(sourceSummary(connector({ kind: "meta_ads", config: stored }))).toBe(
      "Every ad account · by product · by region, hour of day · 1 catalog",
    );
  });

  // Google Ads' form sends a JSON key as pasted, or builds authorized-user
  // JSON from an OAuth client's three parts; blank parts keep the stored
  // credential. It comes back without the credential, its accounts shown
  // as Google Ads shows them.
  it("round-trips a Google Ads form through its config", () => {
    expect(emptyForm("google_ads")).toEqual({
      kind: "google_ads",
      auth: "key",
      credentialsJson: "",
      clientId: "",
      clientSecret: "",
      refreshToken: "",
      loginCustomerId: "",
      customerIds: "",
      historyStart: "",
      recentDays: "90",
    });
    expect(toConfig(emptyForm("google_ads"))).toEqual({ googleAds: {} });
    // Days of detailed reports other than 90, the default, are sent.
    expect(
      toConfig({
        ...emptyForm("google_ads"),
        recentDays: "400",
      } as ConnectionForm),
    ).toEqual({ googleAds: { recentDays: 400 } });
    expect(
      toConfig({
        ...emptyForm("google_ads"),
        recentDays: "",
      } as ConnectionForm),
    ).toEqual({ googleAds: {} });
    const key = {
      ...emptyForm("google_ads"),
      credentialsJson: ' {"type": "service_account"}\n',
      loginCustomerId: " 111-111-1111 ",
      customerIds: "333-333-3333,\n444-444-4444",
      historyStart: " 2025-01-01 ",
    } as ConnectionForm;
    expect(toConfig(key, ["ignored"])).toEqual({
      googleAds: {
        credentialsJson: '{"type": "service_account"}',
        loginCustomerId: "111-111-1111",
        customerIds: ["333-333-3333", "444-444-4444"],
        historyStart: "2025-01-01",
      },
    });
    const oauth = {
      ...emptyForm("google_ads"),
      auth: "oauth",
      // Left over from the other mode: never sent.
      credentialsJson: "{}",
      clientId: " 48210-x.apps.googleusercontent.com ",
      clientSecret: " client-part ",
      refreshToken: " refresh-part ",
    } as ConnectionForm;
    expect(
      JSON.parse(
        (toConfig(oauth) as { googleAds: { credentialsJson: string } })
          .googleAds.credentialsJson,
      ),
    ).toEqual({
      type: "authorized_user",
      client_id: "48210-x.apps.googleusercontent.com",
      client_secret: "client-part",
      refresh_token: "refresh-part",
    });
    const blank = {
      ...oauth,
      clientId: "",
      clientSecret: "",
      refreshToken: "",
    };
    expect(toConfig(blank)).toEqual({ googleAds: {} });
    // A partial grant is never sent: blank parts would replace the stored
    // credential with a broken one.
    expect(
      toConfig({ ...blank, clientSecret: "client-part" } as ConnectionForm),
    ).toEqual({
      googleAds: {},
    });
    expect(hasCredential(emptyForm("google_ads"))).toBe(false);
    expect(hasCredential(key)).toBe(true);
    expect(hasCredential(oauth)).toBe(true);
    expect(
      hasCredential({ ...oauth, refreshToken: " " } as ConnectionForm),
    ).toBe(false);
    expect(credentialName(key)).toBe("the JSON key");
    expect(credentialName(oauth)).toBe("the client secret and refresh token");
    const stored = {
      googleAds: {
        credentialsJson: "",
        loginCustomerId: "1111111111",
        customerIds: ["3333333333", "4444444444", "5555555555"],
        historyStart: "2024-12-14",
        recentDays: 400,
      },
    };
    const back = formFromConfig("google_ads", stored);
    expect(back).toEqual({
      ...emptyForm("google_ads"),
      loginCustomerId: "111-111-1111",
      customerIds: "333-333-3333\n444-444-4444\n555-555-5555",
      historyStart: "2024-12-14",
      recentDays: "400",
    });
    expect(formFromConfig("google_ads", { googleAds: {} })).toEqual(
      emptyForm("google_ads"),
    );
    // An edit opens on how the stored credential signs in, from its hint.
    expect(
      formFromConfig("google_ads", stored, "OAuth client …0042"),
    ).toMatchObject({ auth: "oauth" });
    expect(
      formFromConfig(
        "google_ads",
        stored,
        "ads-reader@x.iam.gserviceaccount.com",
      ),
    ).toMatchObject({ auth: "key" });
    expect(suggestedName(back)).toBe("Google Ads");
    expect(
      suggestedName({ ...back, customerIds: "2222222222" } as ConnectionForm),
    ).toBe("222-222-2222 (Google Ads)");
    expect(
      sourceSummary(connector({ kind: "google_ads", config: stored })),
    ).toBe("3 accounts · through manager 111-111-1111");
    expect(
      sourceSummary(
        connector({
          kind: "google_ads",
          config: { googleAds: { customerIds: ["2222222222"] } },
        }),
      ),
    ).toBe("222-222-2222");
    expect(configKind(stored)).toBe("google_ads");
    expect(configKey("google_ads")).toBe("googleAds");
    expect(googleAdsCustomer("1234567890")).toBe("123-456-7890");
    expect(googleAdsCustomer("12-34")).toBe("12-34");
  });

  // SAP HANA's form sends its endpoint, user and password, its schemas and
  // cursor columns parsed from text, a CA only with TLS on, and comes back
  // without the password, under protojson's sapHana.
  it("round-trips an SAP HANA form through its config", () => {
    expect(emptyForm("sap_hana")).toEqual({
      kind: "sap_hana",
      host: "",
      port: "443",
      user: "",
      password: "",
      schemas: "",
      tls: "verify",
      ca: "",
      cursorColumns: "",
    });
    const form = {
      ...emptyForm("sap_hana"),
      host: " abc.hana.prod-eu10.hanacloud.ondemand.com ",
      user: " FOUNDRY ",
      password: " pass ",
      schemas: "SALES, FINANCE",
      ca: "-----BEGIN CERTIFICATE-----",
      cursorColumns: "SALES.ORDERS UPDATED_AT",
    } as ConnectionForm;
    expect(toConfig(form, ["SALES.ORDERS"])).toEqual({
      sapHana: {
        host: "abc.hana.prod-eu10.hanacloud.ondemand.com",
        port: 443,
        user: "FOUNDRY",
        password: " pass ",
        schemas: ["SALES", "FINANCE"],
        tables: ["SALES.ORDERS"],
        ca: "-----BEGIN CERTIFICATE-----",
        cursorColumns: { "SALES.ORDERS": "UPDATED_AT" },
      },
    });
    // No TLS sends no CA, and a blank port lets the WFE give 443.
    expect(
      toConfig({
        ...form,
        host: "hana.internal.example.com",
        port: "",
        tls: "disable",
        schemas: "",
        cursorColumns: "",
      } as ConnectionForm),
    ).toEqual({
      sapHana: {
        host: "hana.internal.example.com",
        port: 0,
        user: "FOUNDRY",
        password: " pass ",
        disableTls: true,
      },
    });
    const stored = {
      sapHana: {
        host: "hana.internal.example.com",
        port: 30015,
        user: "FOUNDRY",
        password: "",
        schemas: ["SALES"],
        tables: ["SALES.ORDERS"],
        disableTls: true,
        ca: "",
        cursorColumns: { "SALES.ORDERS": "UPDATED_AT" },
      },
    };
    expect(configKind(stored)).toBe("sap_hana");
    expect(formFromConfig("sap_hana", stored)).toEqual({
      ...emptyForm("sap_hana"),
      host: "hana.internal.example.com",
      port: "30015",
      user: "FOUNDRY",
      schemas: "SALES",
      tls: "disable",
      cursorColumns: "SALES.ORDERS UPDATED_AT",
    });
    expect(formFromConfig("sap_hana", { sapHana: {} })).toEqual(
      emptyForm("sap_hana"),
    );
    expect(hasCredential(emptyForm("sap_hana"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(emptyForm("sap_hana"))).toBe("SAP HANA");
    expect(suggestedName({ ...form, schemas: "SALES" } as ConnectionForm)).toBe(
      "SALES",
    );
    expect(suggestedName(form)).toBe("SAP HANA");
    expect(sourceSummary(connector({ kind: "sap_hana", config: stored }))).toBe(
      "FOUNDRY@hana.internal.example.com:30015 · SALES",
    );
    expect(
      sourceSummary(
        connector({
          kind: "sap_hana",
          config: { sapHana: { host: "h", schemas: ["A", "B", "C"] } },
        }),
      ),
    ).toBe("h · 3 schemas");
    expect(
      isHanaCloudHost("abc.hana.prod-eu10.hanacloud.ondemand.com:443"),
    ).toBe(true);
    expect(isHanaCloudHost(" ABC.HANACLOUD.ONDEMAND.COM ")).toBe(true);
    expect(isHanaCloudHost("hana.example.com")).toBe(false);
    expect(configKey("sap_hana")).toBe("sapHana");
    expect(configKey("sharepoint_server")).toBe("sharepointServer");
    expect(configKey("stripe")).toBe("stripe");
  });

  // BigQuery's form sends its key, its project only when typed, its datasets
  // and its cursor columns, whose table names may hold spaces; it comes back
  // without the key.
  it("round-trips a BigQuery form through its config", () => {
    expect(
      parseCursorColumns(
        "sales.orders updated_at\n sales.Line Items: id \nacme:sales.x=v\nnope\n\n",
      ),
    ).toEqual({
      "sales.orders": "updated_at",
      "sales.Line Items": "id",
      "acme:sales.x": "v",
    });
    const form = {
      ...emptyForm("bigquery"),
      serviceAccountKey: '\n{"type":"service_account"}\n',
      datasets: "sales, marketing",
      cursorColumns: "sales.orders updated_at",
    } as ConnectionForm;
    expect(toConfig(form, ["sales.orders"])).toEqual({
      bigquery: {
        serviceAccountKey: '{"type":"service_account"}',
        datasets: ["sales", "marketing"],
        tables: ["sales.orders"],
        cursorColumns: { "sales.orders": "updated_at" },
      },
    });
    expect(
      toConfig({
        ...form,
        project: " acme-analytics ",
        datasets: "",
        cursorColumns: "",
      } as ConnectionForm),
    ).toEqual({
      bigquery: {
        serviceAccountKey: '{"type":"service_account"}',
        project: "acme-analytics",
      },
    });
    const stored = {
      bigquery: {
        serviceAccountKey: "",
        project: "acme-analytics",
        datasets: ["sales"],
        tables: ["sales.orders"],
        cursorColumns: { "sales.orders": "updated_at" },
      },
    };
    expect(formFromConfig("bigquery", stored)).toEqual({
      ...emptyForm("bigquery"),
      project: "acme-analytics",
      datasets: "sales",
      cursorColumns: "sales.orders updated_at",
    });
    expect(hasCredential(emptyForm("bigquery"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(emptyForm("bigquery"))).toBe("BigQuery");
    expect(suggestedName(form)).toBe("BigQuery");
    expect(keyProject("{")).toBe("");
    expect(keyProject("[1]")).toBe("");
    expect(keyProject('{"project_id":7}')).toBe("");
    expect(
      suggestedName({
        ...form,
        serviceAccountKey:
          '{"type":"service_account","project_id":" acme-analytics "}',
      } as ConnectionForm),
    ).toBe("acme-analytics");
    expect(
      suggestedName({ ...form, project: "acme-analytics" } as ConnectionForm),
    ).toBe("acme-analytics");
    expect(
      suggestedName({ ...form, datasets: "sales" } as ConnectionForm),
    ).toBe("sales");
    expect(sourceSummary(connector({ kind: "bigquery", config: stored }))).toBe(
      "acme-analytics.sales",
    );
    expect(
      sourceSummary(
        connector({
          kind: "bigquery",
          config: { bigquery: { ...stored.bigquery, datasets: [] } },
        }),
      ),
    ).toBe("acme-analytics");
  });

  // ClickHouse's form sends its server, password byte for byte, scope,
  // TLS and the cursor and key columns parsed from text; an edit comes
  // back without the password.
  it("round-trips a ClickHouse form through its config", () => {
    expect(
      parseKeyColumns(
        "shop.events: id, at\n shop.orders id \nshop.x=a b\nshop.lone\n:\n",
      ),
    ).toEqual({
      "shop.events": { columns: ["id", "at"] },
      "shop.orders": { columns: ["id"] },
      "shop.x": { columns: ["a", "b"] },
    });
    expect(emptyForm("clickhouse")).toEqual({
      kind: "clickhouse",
      host: "",
      port: "",
      user: "",
      password: "",
      databases: "",
      tls: "verify",
      ca: "",
      cursorColumns: "",
      keyColumns: "",
    });
    const form = {
      ...emptyForm("clickhouse"),
      host: " https://abc.eu-west-1.aws.clickhouse.cloud:8443 ",
      user: " foundry_reader ",
      password: " pw ",
      databases: "shop, analytics",
      ca: "-----BEGIN CERTIFICATE-----",
      cursorColumns: "shop.orders updated_at",
      keyColumns: "shop.events id, at",
    } as ConnectionForm;
    expect(toConfig(form, ["shop.orders", "shop.events"])).toEqual({
      clickhouse: {
        host: "https://abc.eu-west-1.aws.clickhouse.cloud:8443",
        port: 0,
        user: "foundry_reader",
        password: " pw ",
        databases: ["shop", "analytics"],
        tables: ["shop.orders", "shop.events"],
        ca: "-----BEGIN CERTIFICATE-----",
        cursorColumns: { "shop.orders": "updated_at" },
        keyColumns: { "shop.events": { columns: ["id", "at"] } },
      },
    });
    // No TLS sends no CA, whatever the field holds.
    expect(
      toConfig({
        ...form,
        host: "ch.example.com",
        port: "8124",
        tls: "disable",
        databases: "",
        cursorColumns: "",
        keyColumns: "",
      } as ConnectionForm),
    ).toEqual({
      clickhouse: {
        host: "ch.example.com",
        port: 8124,
        user: "foundry_reader",
        password: " pw ",
        disableTls: true,
      },
    });
    const stored = {
      clickhouse: {
        host: "abc.eu-west-1.aws.clickhouse.cloud",
        port: 8443,
        user: "foundry_reader",
        password: "",
        databases: ["shop"],
        tables: ["shop.orders"],
        cursorColumns: { "shop.orders": "updated_at" },
        keyColumns: { "shop.events": { columns: ["id", "at"] } },
      },
    };
    expect(formFromConfig("clickhouse", stored)).toEqual({
      ...emptyForm("clickhouse"),
      host: "abc.eu-west-1.aws.clickhouse.cloud",
      port: "8443",
      user: "foundry_reader",
      databases: "shop",
      cursorColumns: "shop.orders updated_at",
      keyColumns: "shop.events id, at",
    });
    expect(
      formFromConfig("clickhouse", {
        clickhouse: { host: "h", disableTls: true },
      }),
    ).toEqual({ ...emptyForm("clickhouse"), host: "h", tls: "disable" });
    expect(hasCredential(emptyForm("clickhouse"))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(emptyForm("clickhouse"))).toBe("ClickHouse");
    expect(suggestedName(form)).toBe("ClickHouse");
    expect(
      suggestedName({ ...form, databases: " shop " } as ConnectionForm),
    ).toBe("shop");
    expect(
      sourceSummary(connector({ kind: "clickhouse", config: stored })),
    ).toBe("foundry_reader@abc.eu-west-1.aws.clickhouse.cloud:8443/shop");
    expect(
      sourceSummary(
        connector({
          kind: "clickhouse",
          config: { clickhouse: { host: "h" } },
        }),
      ),
    ).toBe("h");
  });

  // MongoDB sends its connection string as typed (the WFE takes a password
  // out of it), its password byte for byte, its databases, chosen
  // collections and cursor fields; an edit's form comes back without one.
  it("sends a MongoDB connection string, password, databases and cursor fields", () => {
    expect(emptyForm("mongodb")).toEqual({
      kind: "mongodb",
      connectionString: "",
      password: "",
      databases: "",
      cursorFields: "",
      sampleSize: "",
      ca: "",
    });
    const form = {
      ...emptyForm("mongodb"),
      connectionString: " mongodb+srv://foundry@cluster0.abcde.mongodb.net/ ",
      password: " s3cret ",
      databases: "shop, crm\nshop",
      cursorFields: "shop.orders updatedAt\nnope",
      sampleSize: "500",
      ca: " PEM ",
    } as ConnectionForm;
    expect(toConfig(form, ["shop.orders"])).toEqual({
      mongodb: {
        connectionString: "mongodb+srv://foundry@cluster0.abcde.mongodb.net/",
        password: " s3cret ",
        databases: ["shop", "crm", "shop"],
        tables: ["shop.orders"],
        cursorFields: { "shop.orders": "updatedAt" },
        sampleSize: 500,
        ca: "PEM",
      },
    });
    // Blank optional fields are the WFE's defaults.
    expect(
      toConfig({
        ...emptyForm("mongodb"),
        connectionString: "mongodb://db.example.com",
      } as ConnectionForm),
    ).toEqual({ mongodb: { connectionString: "mongodb://db.example.com" } });
    const stored = {
      mongodb: {
        connectionString: "mongodb+srv://foundry@cluster0.abcde.mongodb.net/",
        password: "",
        databases: ["shop", "crm"],
        tables: ["shop.orders"],
        cursorFields: { "shop.orders": "updatedAt" },
        sampleSize: 1000,
        ca: "",
        changeStreams: true,
      },
    };
    expect(formFromConfig("mongodb", stored)).toEqual({
      ...emptyForm("mongodb"),
      connectionString: "mongodb+srv://foundry@cluster0.abcde.mongodb.net/",
      databases: "shop\ncrm",
      cursorFields: "shop.orders updatedAt",
      sampleSize: "1000",
    });
    // A credential: a password, one in the string, or a server without
    // sign-in, which needs none.
    expect(hasCredential(formFromConfig("mongodb", stored))).toBe(false);
    expect(hasCredential(form)).toBe(true);
    for (const [text, signIn, has] of [
      [
        "mongodb+srv://ada:s3cret@cluster0.abcde.mongodb.net/",
        "password",
        true,
      ],
      ["mongodb://ada:p@ss@db.example.com/", "password", true],
      ["mongodb://ada@db.example.com/", "user", false],
      ["mongodb://ada:@db.example.com/", "user", false],
      ["mongodb://db.example.com/shop", "none", true],
      ["mongodb://db.example.com/sh@p", "none", true],
      ["", "none", true],
    ] as const) {
      expect(mongodbSignIn(text)).toBe(signIn);
      expect(
        hasCredential({
          ...emptyForm("mongodb"),
          connectionString: text,
        } as ConnectionForm),
      ).toBe(has);
    }
    expect(suggestedName(emptyForm("mongodb"))).toBe("MongoDB");
    expect(suggestedName(form)).toBe("cluster0.abcde.mongodb.net");
    expect(
      suggestedName({ ...form, databases: " shop " } as ConnectionForm),
    ).toBe("shop");
    expect(
      mongodbHost("mongodb://a.Example.com:27018,b.example.com/shop"),
    ).toBe("a.example.com");
    expect(mongodbHost("mongodb://ada:pw@[::1]:27017/")).toBe("[::1]");
    expect(mongodbHost("postgres://x")).toBe("");
    expect(sourceSummary(connector({ kind: "mongodb", config: stored }))).toBe(
      "foundry@cluster0.abcde.mongodb.net · shop, crm",
    );
    expect(
      sourceSummary(
        connector({
          kind: "mongodb",
          config: {
            mongodb: {
              connectionString: "mongodb://h:27017/",
              databases: ["a", "b", "c"],
            },
          },
        }),
      ),
    ).toBe("h:27017 · 3 databases");
  });

  it("sends a Salesforce org, its app's consumer key and its secret, trimmed", () => {
    expect(emptyForm("salesforce")).toEqual({
      kind: "salesforce",
      myDomain: "",
      consumerKey: "",
      consumerSecret: "",
    });
    const form = {
      kind: "salesforce",
      myDomain: " acme.my.salesforce.com ",
      consumerKey: " 3MVG9key\n",
      consumerSecret: " s3cret ",
    } satisfies ConnectionForm;
    // The WFE makes the My Domain an https origin.
    expect(toConfig(form)).toEqual({
      salesforce: {
        myDomain: "acme.my.salesforce.com",
        consumerKey: "3MVG9key",
        consumerSecret: "s3cret",
      },
    });
    // An edit starts from the stored org and key; a blank secret keeps the
    // stored one.
    const edit = formFromConfig("salesforce", {
      salesforce: {
        myDomain: "https://acme.my.salesforce.com",
        consumerKey: "3MVG9key",
        consumerSecret: "",
      },
    });
    expect(edit).toEqual({
      kind: "salesforce",
      myDomain: "https://acme.my.salesforce.com",
      consumerKey: "3MVG9key",
      consumerSecret: "",
    });
    expect(toConfig(edit)).toEqual({
      salesforce: {
        myDomain: "https://acme.my.salesforce.com",
        consumerKey: "3MVG9key",
        consumerSecret: "",
      },
    });
    expect(formFromConfig("salesforce", { salesforce: {} })).toEqual(
      emptyForm("salesforce"),
    );
    expect(formFromConfig("salesforce", { attio: {} })).toEqual(
      emptyForm("salesforce"),
    );
    expect(hasCredential(edit)).toBe(false);
    expect(hasCredential({ ...form, consumerSecret: " " })).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(form)).toBe("Salesforce");
    // Salesforce connects with its app's credentials only.
    expect(signInConfig(form)).toBeUndefined();
    expect(
      sourceSummary(
        connector({
          kind: "salesforce",
          config: {
            salesforce: { myDomain: "https://acme.my.salesforce.com" },
          },
          secretHint: "…CDEF",
        }),
      ),
    ).toBe("acme.my.salesforce.com");
  });

  it("sends an Attio access token, trimmed, and nothing else", () => {
    const token = "a".repeat(60) + "WXYZ";
    expect(emptyForm("attio")).toEqual({ kind: "attio", apiKey: "" });
    expect(toConfig({ kind: "attio", apiKey: ` ${token}\n` })).toEqual({
      attio: { apiKey: token },
    });
    // A blank token on an edit keeps the stored one.
    expect(toConfig(emptyForm("attio"))).toEqual({ attio: { apiKey: "" } });
    // The token never comes back, and Attio has no other setting.
    expect(formFromConfig("attio", { attio: { apiKey: "" } })).toEqual(
      emptyForm("attio"),
    );
    expect(formFromConfig("attio", { notion: {} })).toEqual(emptyForm("attio"));
    expect(hasCredential(emptyForm("attio"))).toBe(false);
    expect(hasCredential({ kind: "attio", apiKey: " " })).toBe(false);
    expect(hasCredential({ kind: "attio", apiKey: token })).toBe(true);
    expect(suggestedName({ kind: "attio", apiKey: token })).toBe("Attio");
    // Signed in, Attio sends no settings.
    expect(signInConfig({ kind: "attio", apiKey: token })).toEqual({
      attio: {},
    });
    // Where it reads from is the token's hint.
    expect(
      sourceSummary(
        connector({
          kind: "attio",
          config: { attio: {} },
          secretHint: "…WXYZ",
        }),
      ),
    ).toBe("…WXYZ");
  });

  it("sends a HubSpot access token, trimmed, and nothing else", () => {
    const token = ["pat", "na1", "test0000-0000-0000-0000-00000000wxyz"].join(
      "-",
    );
    expect(emptyForm("hubspot")).toEqual({ kind: "hubspot", apiKey: "" });
    expect(toConfig({ kind: "hubspot", apiKey: ` ${token}\n` })).toEqual({
      hubspot: { apiKey: token },
    });
    // A blank token on an edit keeps the stored one.
    expect(toConfig(emptyForm("hubspot"))).toEqual({
      hubspot: { apiKey: "" },
    });
    // The token never comes back, and HubSpot has no other setting.
    expect(formFromConfig("hubspot", { hubspot: { apiKey: "" } })).toEqual(
      emptyForm("hubspot"),
    );
    expect(formFromConfig("hubspot", { attio: {} })).toEqual(
      emptyForm("hubspot"),
    );
    expect(hasCredential(emptyForm("hubspot"))).toBe(false);
    expect(hasCredential({ kind: "hubspot", apiKey: token })).toBe(true);
    expect(suggestedName({ kind: "hubspot", apiKey: token })).toBe("HubSpot");
    expect(signInConfig({ kind: "hubspot", apiKey: token })).toEqual({
      hubspot: {},
    });
    expect(
      sourceSummary(
        connector({
          kind: "hubspot",
          config: { hubspot: {} },
          secretHint: "…wxyz",
        }),
      ),
    ).toBe("…wxyz");
  });

  it("offers sevdesk's fixed tables before a test, which sends the choice alone", () => {
    // The backend's list, in its order (sevdesk.go's sevdeskTables).
    const source = readFileSync("backend/data/connector/sevdesk.go", "utf8");
    const block = source.slice(
      source.indexOf("var sevdeskTables = []sevdeskTable{"),
      source.indexOf("\n}\n", source.indexOf("var sevdeskTables")),
    );
    expect(
      [...block.matchAll(/\{name: "([a-z_]+)"/g)].map((m) => m[1]),
    ).toEqual([...SEVDESK_TABLES]);
    expect(fixedTables("sevdesk")).toBe(SEVDESK_TABLES);
    // Any other kind's test lists its tables, so it asks for every one.
    expect(fixedTables("postgres")).toBeUndefined();
    expect(testTables("postgres", new Set(["orders"]))).toEqual([]);
    // sevdesk tests the chosen lists alone, in its order; every table is
    // none named, and none chosen isn't tested.
    const token = "0a1b".repeat(8);
    const sent = testTables(
      "sevdesk",
      new Set(["voucher_positions", "vouchers"]),
    );
    expect(sent).toEqual(["vouchers", "voucher_positions"]);
    expect(
      toConfig({ kind: "sevdesk", apiKey: token }, sent as string[]),
    ).toEqual({
      sevdesk: { apiKey: token, tables: ["vouchers", "voucher_positions"] },
    });
    expect(testTables("sevdesk", new Set(SEVDESK_TABLES))).toEqual([]);
    expect(testTables("sevdesk", new Set())).toBe("none");
    // A name sevdesk has no table for is never sent.
    expect(testTables("sevdesk", new Set(["vouchers", "Vouchers"]))).toEqual([
      "vouchers",
    ]);
  });

  it("round-trips a Triple Whale form through its config", () => {
    const empty = emptyForm("triple_whale");
    expect(empty).toEqual({
      kind: "triple_whale",
      apiKey: "",
      shopId: "",
      currency: "",
      timezone: "",
      historyStart: "",
      campaigns: false,
      orderCosts: false,
      adBids: false,
      reports: false,
    });
    const form: ConnectionForm = {
      kind: "triple_whale",
      apiKey: " tw-key\n",
      shopId: " example.myshopify.com ",
      currency: " usd ",
      timezone: " America/New_York ",
      historyStart: "2025-01-01",
      campaigns: false,
      orderCosts: false,
      adBids: false,
      reports: false,
    };
    const stored = {
      tripleWhale: {
        apiKey: "",
        shopId: "example.myshopify.com",
        currency: "USD",
        timezone: "America/New_York",
        historyStart: "2025-01-01",
      },
    };
    expect(toConfig(form)).toEqual({
      tripleWhale: { ...stored.tripleWhale, apiKey: "tw-key" },
    });
    // No first day is the backend's to choose: a year back.
    expect(toConfig({ ...form, historyStart: "" })).toEqual({
      tripleWhale: {
        apiKey: "tw-key",
        shopId: "example.myshopify.com",
        currency: "USD",
        timezone: "America/New_York",
      },
    });
    expect(formFromConfig("triple_whale", stored)).toEqual({
      ...empty,
      ...stored.tripleWhale,
    });
    const enabled = {
      campaigns: true,
      orderCosts: true,
      adBids: true,
      reports: true,
    };
    expect(toConfig({ ...form, ...enabled })).toMatchObject({
      tripleWhale: enabled,
    });
    expect(
      formFromConfig("triple_whale", { tripleWhale: enabled }),
    ).toMatchObject(enabled);
    expect(formFromConfig("triple_whale", { tripleWhale: {} })).toEqual(empty);
    expect(hasCredential(empty)).toBe(false);
    expect(hasCredential(form)).toBe(true);
    expect(suggestedName(empty)).toBe("Triple Whale");
    expect(suggestedName(form)).toBe("example.myshopify.com (Triple Whale)");
    expect(configKind(stored)).toBe("triple_whale");
    expect(
      sourceSummary(
        connector({
          kind: "triple_whale",
          config: stored,
          secretHint: "…-key",
        }),
      ),
    ).toBe("example.myshopify.com");
  });

  it("sends a sevdesk API token, trimmed, and the tables chosen", () => {
    const token = "0a1b".repeat(8);
    expect(emptyForm("sevdesk")).toEqual({ kind: "sevdesk", apiKey: "" });
    expect(toConfig({ kind: "sevdesk", apiKey: ` ${token}\n` })).toEqual({
      sevdesk: { apiKey: token },
    });
    // A test lists its tables to choose from; none chosen is every table.
    expect(hasTableChoice("sevdesk")).toBe(true);
    expect(
      toConfig({ kind: "sevdesk", apiKey: token }, [
        "vouchers",
        "voucher_positions",
      ]),
    ).toEqual({
      sevdesk: { apiKey: token, tables: ["vouchers", "voucher_positions"] },
    });
    // A blank token on an edit keeps the stored one.
    expect(toConfig(emptyForm("sevdesk"))).toEqual({
      sevdesk: { apiKey: "" },
    });
    // The token never comes back; the form reads the stored tables itself.
    expect(formFromConfig("sevdesk", { sevdesk: { apiKey: "" } })).toEqual(
      emptyForm("sevdesk"),
    );
    expect(
      formFromConfig("sevdesk", {
        sevdesk: { apiKey: "", tables: ["vouchers"] },
      }),
    ).toEqual(emptyForm("sevdesk"));
    expect(hasCredential(emptyForm("sevdesk"))).toBe(false);
    expect(hasCredential({ kind: "sevdesk", apiKey: token })).toBe(true);
    expect(suggestedName({ kind: "sevdesk", apiKey: token })).toBe("sevdesk");
    // No sign-in: sevdesk offers third parties no OAuth.
    expect(signInConfig({ kind: "sevdesk", apiKey: token })).toBeUndefined();
    expect(configKind({ sevdesk: {} })).toBe("sevdesk");
    expect(
      sourceSummary(
        connector({
          kind: "sevdesk",
          config: { sevdesk: {} },
          secretHint: "…0a1b",
        }),
      ),
    ).toBe("…0a1b");
  });

  it("sends a DealHub host from its instance, a client ID and secret, trimmed", () => {
    const secret = "s9".repeat(16);
    const empty = emptyForm("dealhub") as Extract<
      ConnectionForm,
      { kind: "dealhub" }
    >;
    expect(empty).toEqual({
      kind: "dealhub",
      instance: "",
      host: "",
      clientId: "",
      clientSecret: "",
    });
    // No instance chosen sends no host: the WFE says to choose one.
    expect(toConfig(empty)).toEqual({
      dealhub: { host: "", clientId: "", clientSecret: "" },
    });
    for (const [instance, host] of [
      ["us", "service-us2.dealhub.io"],
      ["eu", "service-eu2.dealhub.io"],
      ["api", "api.dealhub.io"],
    ] as const)
      expect(
        toConfig({
          ...empty,
          instance,
          // A host typed before choosing a datacenter is not sent.
          host: "acme-sandbox.dealhub.io",
          clientId: " cid7 ",
          clientSecret: ` ${secret}\n`,
        }),
      ).toEqual({ dealhub: { host, clientId: "cid7", clientSecret: secret } });
    const other = {
      ...empty,
      instance: "other" as const,
      host: " acme-sandbox.dealhub.io ",
      clientSecret: secret,
    };
    expect(toConfig(other)).toEqual({
      dealhub: {
        host: "acme-sandbox.dealhub.io",
        clientId: "",
        clientSecret: secret,
      },
    });
    // The secret never comes back; the host names its instance.
    expect(
      formFromConfig("dealhub", {
        dealhub: { host: "service-eu2.dealhub.io", clientId: "cid7" },
      }),
    ).toEqual({ ...empty, instance: "eu", clientId: "cid7" });
    expect(
      formFromConfig("dealhub", {
        dealhub: { host: "acme-sandbox.dealhub.io", clientSecret: "" },
      }),
    ).toEqual({ ...empty, instance: "other", host: "acme-sandbox.dealhub.io" });
    expect(hasCredential(empty)).toBe(false);
    expect(hasCredential({ ...empty, clientSecret: "  " })).toBe(false);
    expect(hasCredential(other)).toBe(true);
    expect(suggestedName({ ...empty, instance: "us" })).toBe("DealHub");
    expect(suggestedName(other)).toBe("DealHub (acme-sandbox)");
    expect(suggestedName({ ...other, host: "example.com" })).toBe("DealHub");
    expect(signInConfig(other)).toBeUndefined();
    expect(configKind({ dealhub: {} })).toBe("dealhub");
    expect(
      sourceSummary(
        connector({
          kind: "dealhub",
          config: { dealhub: { host: "service-us2.dealhub.io" } },
          secretHint: "…s9s9",
        }),
      ),
    ).toBe("service-us2.dealhub.io");
  });

  it("reads a DealHub host as dealhub.go does, and names its instance", () => {
    expect(dealhubHost("https://Acme-Sandbox.dealhub.io/quotes")).toBe(
      "acme-sandbox.dealhub.io",
    );
    expect(dealhubHost(" service-us2.dealhub.io ")).toBe(
      "service-us2.dealhub.io",
    );
    for (const typed of [
      "",
      "dealhub.example.com",
      "dealhub.io",
      "http://api.dealhub.io",
      "https://api.dealhub.io:8443",
      "https://api.dealhub.io:443",
      "api.dealhub.io:443/quotes",
      "api.dealhub.io:",
      "https://ada@api.dealhub.io",
      "https://-bad.dealhub.io",
      "https://[::1]",
    ])
      expect(dealhubHost(typed), typed).toBe("");
    expect(dealhubInstanceOf("service-us2.dealhub.io")).toBe("us");
    expect(dealhubInstanceOf("service-eu2.dealhub.io")).toBe("eu");
    expect(dealhubInstanceOf("api.dealhub.io")).toBe("api");
    expect(dealhubInstanceOf("acme-sandbox.dealhub.io")).toBe("other");
    expect(dealhubInstanceOf("")).toBe("other");
  });

  it("sends an Apollo API key, trimmed, and nothing else", () => {
    const key = "Zq7".repeat(6) + "4f2a";
    expect(emptyForm("apollo")).toEqual({ kind: "apollo", apiKey: "" });
    expect(toConfig({ kind: "apollo", apiKey: ` ${key}\n` })).toEqual({
      apollo: { apiKey: key },
    });
    // A blank key on an edit keeps the stored one.
    expect(toConfig(emptyForm("apollo"))).toEqual({ apollo: { apiKey: "" } });
    // The key never comes back, and Apollo has no other setting.
    expect(formFromConfig("apollo", { apollo: { apiKey: "" } })).toEqual(
      emptyForm("apollo"),
    );
    expect(hasCredential(emptyForm("apollo"))).toBe(false);
    expect(hasCredential({ kind: "apollo", apiKey: key })).toBe(true);
    expect(suggestedName({ kind: "apollo", apiKey: key })).toBe("Apollo");
    // No sign-in: Apollo routes integrations that act for others to its partner OAuth.
    expect(signInConfig({ kind: "apollo", apiKey: key })).toBeUndefined();
    expect(configKind({ apollo: {} })).toBe("apollo");
    expect(
      sourceSummary(
        connector({
          kind: "apollo",
          config: { apollo: {} },
          secretHint: "…4f2a",
        }),
      ),
    ).toBe("…4f2a");
  });

  it("sends a REST definition and its credential apart, and names it by its origin", () => {
    const definitionJson = JSON.stringify({
      url: "https://helpdesk.example",
      auth: "bearer",
      root: { name: "tickets", path: "/tickets", key: ["id"] },
    });
    const apiKey = "synthetic-read-key";
    expect(emptyForm("rest")).toEqual({
      kind: "rest",
      definitionJson: "",
      apiKey: "",
    });
    // A Basic password may end in a space, so the credential goes as typed.
    expect(
      toConfig({
        kind: "rest",
        definitionJson: ` ${definitionJson}\n`,
        apiKey: "user:pass ",
      }),
    ).toEqual({ rest: { definitionJson, credential: "user:pass " } });
    expect(
      formFromConfig("rest", { rest: { definitionJson, credential: "" } }),
    ).toEqual({ kind: "rest", definitionJson, apiKey: "" });
    expect(hasCredential(emptyForm("rest"))).toBe(false);
    expect(hasCredential({ kind: "rest", definitionJson, apiKey })).toBe(true);
    expect(suggestedName({ kind: "rest", definitionJson, apiKey })).toBe(
      "REST API",
    );
    expect(
      signInConfig({ kind: "rest", definitionJson, apiKey }),
    ).toBeUndefined();
    expect(configKind({ rest: { definitionJson } })).toBe("rest");
    // Its definition names its tables: there is nothing to leave out.
    expect(canLeaveTablesOut("rest")).toBe(false);
    expect(
      sourceSummary(
        connector({ kind: "rest", config: { rest: { definitionJson } } }),
      ),
    ).toBe("https://helpdesk.example");
    expect(
      sourceSummary(connector({ kind: "rest", config: { rest: {} } })),
    ).toBe("");
  });

  it("tells a REST definition's origin, auth and window from its text", () => {
    // A path, another case or a default port is the same server.
    expect(
      restTarget('{"url":"https://API.example.com:443/","auth":"basic"}'),
    ).toEqual({ origin: "https://api.example.com", auth: "basic" });
    for (const broken of ["", "{", '{"url":"nowhere"}'])
      expect(restTarget(broken)).toBeUndefined();
    expect(restWindowed('{"window":{"days":7,"column":"day"}}')).toBe(true);
    for (const none of ["", "{", "{}"]) expect(restWindowed(none)).toBe(false);
  });

  it("sends an Atlassian site, account and token with the products on and their keys", () => {
    const empty = emptyForm("atlassian");
    // Both products start on.
    expect(empty).toEqual({
      kind: "atlassian",
      site: "",
      email: "",
      apiToken: "",
      jira: true,
      confluence: true,
      projects: "",
      spaces: "",
    });
    expect(
      toConfig({
        ...empty,
        site: " https://acme.atlassian.net ",
        email: " ada@acme.com\n",
        apiToken: " ATATT3x-token \n",
        projects: "ENG\n ops, ,SALES",
        spaces: "DOCS",
      } as ConnectionForm),
    ).toEqual({
      atlassian: {
        siteUrl: "https://acme.atlassian.net",
        email: "ada@acme.com",
        apiToken: "ATATT3x-token",
        jira: true,
        confluence: true,
        projectKeys: ["ENG", "ops", "SALES"],
        spaceKeys: ["DOCS"],
      },
    });
    // A product that is off sends no keys: the WFE refuses them.
    expect(
      toConfig({
        ...empty,
        jira: false,
        projects: "ENG",
        spaces: "",
      } as ConnectionForm),
    ).toEqual({
      atlassian: {
        siteUrl: "",
        email: "",
        apiToken: "",
        jira: false,
        confluence: true,
        spaceKeys: [],
      },
    });
    // An edit starts from what is stored, its token blank, which keeps it.
    const stored = {
      atlassian: {
        siteUrl: "https://acme.atlassian.net",
        email: "ada@acme.com",
        apiToken: "",
        jira: true,
        confluence: false,
        projectKeys: ["ENG", "OPS"],
        spaceKeys: [],
      },
    };
    const edit = formFromConfig("atlassian", stored);
    expect(edit).toEqual({
      kind: "atlassian",
      site: "https://acme.atlassian.net",
      email: "ada@acme.com",
      apiToken: "",
      jira: true,
      confluence: false,
      projects: "ENG\nOPS",
      spaces: "",
    });
    expect(toConfig(edit)).toEqual({
      atlassian: {
        siteUrl: "https://acme.atlassian.net",
        email: "ada@acme.com",
        apiToken: "",
        jira: true,
        confluence: false,
        projectKeys: ["ENG", "OPS"],
      },
    });
    expect(formFromConfig("atlassian", { atlassian: {} })).toEqual({
      ...empty,
      jira: false,
      confluence: false,
    });
    expect(formFromConfig("atlassian", { attio: {} })).toEqual(empty);
    expect(hasCredential(edit)).toBe(false);
    expect(hasCredential({ ...edit, apiToken: " t " } as ConnectionForm)).toBe(
      true,
    );
    // Named by its products and site.
    expect(suggestedName(empty)).toBe("Jira and Confluence");
    expect(suggestedName(edit)).toBe("Jira (acme)");
    expect(
      suggestedName({
        ...empty,
        jira: false,
        site: "beta.atlassian.net",
      } as ConnectionForm),
    ).toBe("Confluence (beta)");
    expect(atlassianSite("https://Acme.atlassian.net/jira/software")).toBe(
      "acme",
    );
    expect(atlassianSite("acme")).toBe("acme");
    expect(atlassianSite("acme.example.com")).toBe("");
    expect(atlassianSite("")).toBe("");
    // It connects with a token only.
    expect(signInConfig(edit)).toBeUndefined();
    const summary = (atlassian: object) =>
      sourceSummary(connector({ kind: "atlassian", config: { atlassian } }));
    expect(summary(stored.atlassian)).toBe(
      "acme.atlassian.net · Jira: ENG, OPS",
    );
    expect(
      summary({
        siteUrl: "https://acme.atlassian.net",
        jira: true,
        confluence: true,
        spaceKeys: ["A", "B", "C"],
      }),
    ).toBe("acme.atlassian.net · Jira: every project · Confluence: 3 spaces");
  });

  it("sends API keys trimmed and nothing else", () => {
    expect(toConfig({ kind: "stripe", apiKey: " sk_test_1 " })).toEqual({
      stripe: { apiKey: "sk_test_1" },
    });
    expect(toConfig({ kind: "workos", apiKey: "sk_1\n" })).toEqual({
      workos: { apiKey: "sk_1" },
    });
    expect(toConfig({ kind: "linear", apiKey: " lin_api_1 " })).toEqual({
      linear: { apiKey: "lin_api_1" },
    });
    expect(toConfig({ kind: "calcom", apiKey: " cal_live_1\n" })).toEqual({
      calcom: { apiKey: "cal_live_1" },
    });
    expect(
      toConfig({ kind: "granola", apiKey: "\tgrn_1 ", transcripts: false }),
    ).toEqual({ granola: { apiKey: "grn_1", transcripts: false } });
    // An edit's blank key is sent blank: the WFE keeps the stored one.
    expect(toConfig(emptyForm("granola"))).toEqual({
      granola: { apiKey: "", transcripts: false },
    });
  });

  it("sends Granola's transcripts either way, so turning them off is sent", () => {
    expect(
      toConfig({ kind: "granola", apiKey: "grn_1", transcripts: true }),
    ).toEqual({ granola: { apiKey: "grn_1", transcripts: true } });
    // An edit that only turns them off keeps the stored key.
    expect(
      toConfig({
        ...emptyForm("granola"),
        transcripts: false,
      } as ConnectionForm),
    ).toEqual({ granola: { apiKey: "", transcripts: false } });
  });

  it("sends GitHub's token trimmed, its repositories as owner/name and its review days", () => {
    expect(
      toConfig({
        kind: "github",
        token: " github_pat_1 ",
        repos:
          "acme/api\n https://github.com/acme/web.git ,www.github.com/x/y/",
        reviewDays: "30",
      }),
    ).toEqual({
      github: {
        token: "github_pat_1",
        repos: ["acme/api", "acme/web", "x/y"],
        reviewDays: 30,
      },
    });
    // Blank repositories read every one; blank days are the WFE's default.
    expect(
      toConfig({ ...emptyForm("github"), reviewDays: "" } as ConnectionForm),
    ).toEqual({ github: { token: "", repos: [], reviewDays: 0 } });
    expect(githubRepos(" \n, ")).toEqual([]);
    expect(githubRepos("HTTP://GitHub.com/Acme/Api//")).toEqual(["Acme/Api"]);
  });

  it("sends PostHog settings, the host only for a custom region", () => {
    const form = emptyForm("posthog") as Extract<
      ConnectionForm,
      { kind: "posthog" }
    >;
    expect(
      toConfig({ ...form, apiKey: "phx_1", host: "https://ignored" }),
    ).toEqual({ posthog: { apiKey: "phx_1", region: "us", eventDays: 30 } });
    expect(
      toConfig({
        ...form,
        apiKey: "phx_1",
        region: "custom",
        host: " https://ph.example.com ",
        projectId: " 42 ",
        eventDays: "90",
      }),
    ).toEqual({
      posthog: {
        apiKey: "phx_1",
        region: "custom",
        host: "https://ph.example.com",
        projectId: "42",
        eventDays: 90,
      },
    });
    // Blank days are left to the WFE's default.
    expect(toConfig({ ...form, apiKey: "phx_1", eventDays: "" })).toMatchObject(
      { posthog: { eventDays: 0 } },
    );
  });

  it("sends database settings with the password as typed", () => {
    const pg = {
      ...emptyForm("postgres"),
      host: " db.example.com ",
      database: "app",
      user: "ro",
      password: " p w ",
    } as ConnectionForm;
    expect(toConfig(pg)).toEqual({
      postgres: {
        host: "db.example.com",
        port: 5432,
        database: "app",
        user: "ro",
        password: " p w ",
      },
    });
    expect(
      toConfig(
        { ...pg, schema: "sales", tls: "disable", ca: "PEM" } as ConnectionForm,
        ["orders"],
      ),
    ).toEqual({
      postgres: {
        host: "db.example.com",
        port: 5432,
        database: "app",
        user: "ro",
        password: " p w ",
        schema: "sales",
        tables: ["orders"],
        disableTls: true,
        ca: "PEM",
      },
    });
    // MySQL has no schema; a blank port is the WFE's default.
    const my = {
      ...emptyForm("mysql"),
      host: "h",
      port: "",
      database: "d",
      user: "u",
      password: "p",
      schema: "ignored",
    } as ConnectionForm;
    expect(toConfig(my)).toEqual({
      mysql: { host: "h", port: 0, database: "d", user: "u", password: "p" },
    });
  });

  it("knows whether a credential was entered", () => {
    expect(hasCredential({ kind: "stripe", apiKey: "  " })).toBe(false);
    expect(hasCredential({ kind: "stripe", apiKey: "sk" })).toBe(true);
    expect(hasCredential({ kind: "calcom", apiKey: " " })).toBe(false);
    expect(hasCredential({ kind: "calcom", apiKey: "cal_1" })).toBe(true);
    expect(hasCredential(emptyForm("granola"))).toBe(false);
    expect(
      hasCredential({ kind: "granola", apiKey: "grn_1", transcripts: true }),
    ).toBe(true);
    expect(
      hasCredential({ ...emptyForm("github"), token: " " } as ConnectionForm),
    ).toBe(false);
    expect(
      hasCredential({
        ...emptyForm("github"),
        token: "ghp_1",
      } as ConnectionForm),
    ).toBe(true);
    expect(hasCredential(emptyForm("slack"))).toBe(false);
    expect(
      hasCredential({
        ...emptyForm("slack"),
        botToken: "xoxb-1",
      } as ConnectionForm),
    ).toBe(true);
    expect(hasCredential({ kind: "notion", token: " ", rowsOnly: false })).toBe(
      false,
    );
    expect(
      hasCredential({ kind: "notion", token: "ntn_1", rowsOnly: false }),
    ).toBe(true);
    // An edit's Google form holds the subject, never the key.
    expect(
      hasCredential({
        ...emptyForm("google"),
        subject: "ada@example.com",
      } as ConnectionForm),
    ).toBe(false);
    expect(
      hasCredential({
        ...emptyForm("google"),
        serviceAccountKey: "{}",
      } as ConnectionForm),
    ).toBe(true);
    expect(hasCredential(emptyForm("postgres"))).toBe(false);
    expect(
      hasCredential({ ...emptyForm("mysql"), password: " " } as ConnectionForm),
    ).toBe(true);
  });

  it("names a connection after its database or Stripe mode", () => {
    expect(suggestedName({ kind: "stripe", apiKey: "rk_live_abc" })).toBe(
      "Stripe (live)",
    );
    expect(suggestedName({ kind: "stripe", apiKey: "sk_test_abc" })).toBe(
      "Stripe (test)",
    );
    expect(suggestedName({ kind: "stripe", apiKey: "" })).toBe("Stripe");
    expect(suggestedName({ kind: "workos", apiKey: "" })).toBe("WorkOS");
    expect(suggestedName(emptyForm("posthog"))).toBe("PostHog");
    expect(suggestedName(emptyForm("linear"))).toBe("Linear");
    expect(suggestedName({ kind: "calcom", apiKey: "cal_live_1" })).toBe(
      "Cal.com",
    );
    expect(suggestedName(emptyForm("granola"))).toBe("Granola");
    expect(suggestedName(emptyForm("slack"))).toBe("Slack");
    expect(suggestedName(emptyForm("notion"))).toBe("Notion");
    expect(suggestedName(emptyForm("google"))).toBe("Google Workspace");
    expect(suggestedName(emptyForm("github"))).toBe("GitHub");
    const github = emptyForm("github") as Extract<
      ConnectionForm,
      { kind: "github" }
    >;
    expect(suggestedName({ ...github, repos: " acme/api " })).toBe("acme/api");
    expect(suggestedName({ ...github, repos: "acme/api\nacme/web" })).toBe(
      "GitHub",
    );
    expect(suggestedName(emptyForm("postgres"))).toBe("PostgreSQL");
    expect(suggestedName(emptyForm("mysql"))).toBe("MySQL");
    expect(
      suggestedName({
        ...emptyForm("mysql"),
        database: " shop ",
      } as ConnectionForm),
    ).toBe("shop");
    expect(
      suggestedName({
        ...emptyForm("postgres"),
        database: "app",
      } as ConnectionForm),
    ).toBe("app");
  });
});

describe("editing a stored connector", () => {
  it("starts from its settings with the credential blank", () => {
    expect(
      formFromConfig("postgres", {
        postgres: {
          host: "db",
          port: 6543,
          database: "app",
          user: "ro",
          password: "",
          schema: "sales",
          tables: ["a"],
          disableTls: true,
          ca: "PEM",
        },
      }),
    ).toEqual({
      kind: "postgres",
      host: "db",
      port: "6543",
      database: "app",
      user: "ro",
      password: "",
      schema: "sales",
      tls: "disable",
      ca: "PEM",
      cursorColumns: "",
      cdc: false,
      publication: "",
      serverId: 0,
    });
    expect(
      formFromConfig("mysql", {
        mysql: { host: "db", port: 0, schema: "ignored" },
      }),
    ).toMatchObject({ port: "3306", schema: "", tls: "verify" });
    expect(
      formFromConfig("posthog", {
        posthog: {
          apiKey: "",
          region: "eu",
          projectId: "7",
          eventDays: 0,
        },
      }),
    ).toEqual({
      kind: "posthog",
      apiKey: "",
      region: "eu",
      host: "",
      projectId: "7",
      eventDays: "30",
    });
    expect(
      formFromConfig("posthog", {
        posthog: { region: "custom", host: "https://ph" },
      }),
    ).toMatchObject({ region: "custom", host: "https://ph" });
    expect(
      formFromConfig("posthog", { posthog: { region: "" } }),
    ).toMatchObject({ region: "us" });
    expect(
      formFromConfig("github", {
        github: { token: "", repos: ["acme/api", "acme/web"], reviewDays: 30 },
      }),
    ).toEqual({
      kind: "github",
      token: "",
      repos: "acme/api\nacme/web",
      reviewDays: "30",
    });
    expect(formFromConfig("github", { github: {} })).toEqual(
      emptyForm("github"),
    );
    expect(formFromConfig("linear", { linear: { apiKey: "" } })).toEqual(
      emptyForm("linear"),
    );
    expect(formFromConfig("calcom", { calcom: { apiKey: "" } })).toEqual(
      emptyForm("calcom"),
    );
    expect(formFromConfig("granola", { granola: {} })).toEqual(
      emptyForm("granola"),
    );
    // A Granola connection's transcripts, as stored.
    expect(
      formFromConfig("granola", { granola: { apiKey: "", transcripts: true } }),
    ).toEqual({ kind: "granola", apiKey: "", transcripts: true });
    expect(
      formFromConfig("granola", { granola: { transcripts: false } }),
    ).toEqual(emptyForm("granola"));
    // Slack's history and Google Workspace's subject and days, as stored,
    // with the credential blank; a sparse config takes the defaults.
    expect(
      formFromConfig("slack", { slack: { botToken: "", historyDays: 30 } }),
    ).toEqual({ ...emptyForm("slack"), historyDays: "30" });
    expect(formFromConfig("slack", { slack: { historyDays: 0 } })).toEqual(
      emptyForm("slack"),
    );
    expect(formFromConfig("notion", { notion: { token: "" } })).toEqual(
      emptyForm("notion"),
    );
    expect(
      formFromConfig("google", {
        google: {
          serviceAccountKey: "",
          subject: "ada@example.com",
          eventDays: 14,
        },
      }),
    ).toEqual({
      kind: "google",
      serviceAccountKey: "",
      subject: "ada@example.com",
      eventDays: "14",
      folders: null,
      pdfSets: false,
    });
    // A stored connection keeps its one PDFs set until someone turns a set
    // per folder on, also when an edit first names folders.
    expect(formFromConfig("google", { google: {} })).toEqual({
      ...emptyForm("google"),
      pdfSets: false,
    });
    // An edit keeps the folders, one per line; a scope stored empty stays one.
    expect(
      formFromConfig("google", {
        google: { driveFolders: { folderIds: ["1AbC", "0ADrv1"] } },
      }),
    ).toMatchObject({ folders: "1AbC\n0ADrv1", pdfSets: false });
    expect(
      formFromConfig("google", {
        google: {
          driveFolders: { folderIds: ["1AbC"], pdfSetPerFolder: true },
        },
      }),
    ).toMatchObject({ folders: "1AbC", pdfSets: true });
    expect(
      formFromConfig("google", { google: { driveFolders: {} } }),
    ).toMatchObject({ folders: "" });
    // Another kind's config is not this form's.
    expect(formFromConfig("granola", { calcom: { apiKey: "" } })).toEqual(
      emptyForm("granola"),
    );
    expect(formFromConfig("google", { slack: { historyDays: 30 } })).toEqual(
      emptyForm("google"),
    );
    expect(formFromConfig("stripe", { stripe: { apiKey: "" } })).toEqual({
      kind: "stripe",
      apiKey: "",
    });
  });

  it("fills what a sparse stored config leaves out", () => {
    expect(formFromConfig("postgres", { postgres: {} })).toEqual(
      emptyForm("postgres"),
    );
  });

  it("ignores a missing or mismatched config", () => {
    expect(formFromConfig("postgres", null)).toEqual(emptyForm("postgres"));
    expect(formFromConfig("postgres", { mysql: { host: "x" } })).toEqual(
      emptyForm("postgres"),
    );
    expect(configKind(null)).toBeUndefined();
    expect(configKind({ workos: {} })).toBe("workos");
  });
});

describe("source summaries", () => {
  it("says where a connector reads from, never its credential", () => {
    expect(
      sourceSummary(
        connector({
          kind: "postgres",
          config: {
            postgres: {
              host: "db",
              port: 5432,
              database: "app",
              user: "ro",
              password: "",
            },
          },
        }),
      ),
    ).toBe("ro@db:5432/app");
    expect(
      sourceSummary(
        connector({
          kind: "mysql",
          config: { mysql: { host: "h", database: "d" } },
        }),
      ),
    ).toBe("h/d");
    expect(
      sourceSummary(
        connector({
          kind: "posthog",
          config: { posthog: { region: "eu", projectId: "7" } },
        }),
      ),
    ).toBe("EU Cloud · project 7");
    expect(
      sourceSummary(
        connector({
          kind: "posthog",
          config: { posthog: { region: "custom", host: "https://ph.example" } },
        }),
      ),
    ).toBe("ph.example");
    expect(
      sourceSummary(
        connector({
          kind: "posthog",
          config: { posthog: { region: "custom" } },
        }),
      ),
    ).toBe("");
    expect(
      sourceSummary(
        connector({ kind: "posthog", config: { posthog: { region: "us" } } }),
      ),
    ).toBe("US Cloud");
    expect(
      sourceSummary(
        connector({
          config: { stripe: { apiKey: "" } },
          secretHint: "sk…4f2a",
        }),
      ),
    ).toBe("sk…4f2a");
    expect(sourceSummary(connector({ config: null, secretHint: "h" }))).toBe(
      "h",
    );
    expect(sourceSummary(connector({ config: null }))).toBe("");
    expect(sourceSummary(connector({ config: { workos: {} } }))).toBe("");
    const github = (repos?: string[]) =>
      sourceSummary(
        connector({ kind: "github", config: { github: { repos } } }),
      );
    expect(github()).toBe("Every repository");
    expect(github([])).toBe("Every repository");
    expect(github(["acme/api", "acme/web"])).toBe("acme/api, acme/web");
    expect(github(["a/1", "a/2", "a/3"])).toBe("3 repositories");
    expect(
      sourceSummary(
        connector({
          kind: "linear",
          config: { linear: { apiKey: "" } },
          secretHint: "lin_api…abcd",
        }),
      ),
    ).toBe("lin_api…abcd");
    expect(
      sourceSummary(
        connector({
          kind: "calcom",
          config: { calcom: { apiKey: "" } },
          secretHint: "cal_live…4f2a",
        }),
      ),
    ).toBe("cal_live…4f2a");
    expect(
      sourceSummary(
        connector({
          kind: "granola",
          config: { granola: { apiKey: "" } },
          secretHint: "grn…4f2a",
        }),
      ),
    ).toBe("grn…4f2a");
  });
});

describe("table selection and keys", () => {
  const all = ["accounts", "orders", "users"];

  it("sends every table as an empty list and none as nothing to send", () => {
    expect(tableSelection(all, new Set(all))).toEqual([]);
    expect(tableSelection(all, new Set())).toBe("none");
    expect(tableSelection(all, new Set(["users", "accounts"]))).toEqual([
      "accounts",
      "users",
    ]);
    // A stale choice not in the discovered list is dropped.
    expect(tableSelection(all, new Set(["gone"]))).toBe("none");
  });

  const tables = [
    { name: "accounts", foreignKeys: [] },
    {
      name: "users",
      foreignKeys: [
        {
          column: "account_id",
          referencedTable: "accounts",
          referencedColumn: "id",
        },
      ],
    },
    {
      name: "orders",
      foreignKeys: [
        {
          column: "account_id",
          referencedTable: "accounts",
          referencedColumn: "id",
        },
        { column: "user_id", referencedTable: "users", referencedColumn: "id" },
      ],
    },
    { name: "audit" },
  ];

  it("finds the tables linked to a selection", () => {
    expect([...relatedTables(tables, new Set(["users"]))].sort()).toEqual([
      "accounts",
      "orders",
    ]);
    expect([...relatedTables(tables, new Set(["accounts"]))].sort()).toEqual([
      "orders",
      "users",
    ]);
    expect(relatedTables(tables, new Set(all)).size).toBe(0);
    expect(relatedTables(tables, new Set()).size).toBe(0);
  });

  it("lists the foreign keys that point at a table", () => {
    expect(referencesTo(tables, "accounts")).toEqual([
      {
        table: "users",
        column: "account_id",
        referencedTable: "accounts",
        referencedColumn: "id",
      },
      {
        table: "orders",
        column: "account_id",
        referencedTable: "accounts",
        referencedColumn: "id",
      },
    ]);
    expect(referencesTo(tables, "audit")).toEqual([]);
  });

  it("names a table's primary key", () => {
    expect(keyLabel({ primaryKey: ["order_id", "line"] })).toBe(
      "Key order_id, line",
    );
    expect(keyLabel({ primaryKey: [] })).toBe("No primary key");
    expect(keyLabel({})).toBe("No primary key");
  });

  it("summarises a table's keys", () => {
    expect(keySummary({ primaryKey: ["id"], foreignKeys: [] })).toBe("Key id");
    expect(
      keySummary({
        primaryKey: ["order_id", "line"],
        foreignKeys: tables[2]!.foreignKeys,
      }),
    ).toBe("Key order_id, line · 2 links");
    expect(keySummary({ foreignKeys: tables[1]!.foreignKeys })).toBe(
      "No primary key · 1 link",
    );
    expect(keySummary({})).toBe("No primary key");
  });
});

describe("row estimates", () => {
  it("says a database's estimate, and warns past the row limit", () => {
    expect(tableRows({ estimatedRows: "3100000" }, "2000000")).toEqual({
      text: "About 3.1M rows, over the 2,000,000 limit",
      over: true,
    });
    expect(tableRows({ estimatedRows: "412" }, "2000000")).toEqual({
      text: "about 412 rows",
      over: false,
    });
    expect(tableRows({ estimatedRows: "22417" }, "2000000")?.text).toBe(
      "about 22.4K rows",
    );
    expect(tableRows({ estimatedRows: "1" }, "2000000")?.text).toBe(
      "about 1 row",
    );
    expect(tableRows({ estimatedRows: "0" }, "2000000")?.text).toBe(
      "about 0 rows",
    );
    // At the limit is within it.
    expect(tableRows({ estimatedRows: "2000000" }, "2000000")?.over).toBe(
      false,
    );
    // Without a limit nothing is over it; without an estimate, nothing.
    expect(tableRows({ estimatedRows: "3100000" })?.over).toBe(false);
    expect(tableRows({ estimatedRows: "3100000" }, "0")?.over).toBe(false);
    expect(tableRows({}, "2000000")).toBeUndefined();
  });
});

describe("S3", () => {
  type S3Form = Extract<ConnectionForm, { kind: "s3" }>;
  const blank = emptyForm("s3") as S3Form;
  const form = (f: Partial<S3Form>): S3Form => ({ ...blank, ...f });

  it("starts in role mode with every field blank", () => {
    expect(emptyForm("s3")).toEqual({
      kind: "s3",
      bucket: "",
      prefix: "",
      region: "",
      access: "role",
      roleArn: "",
      accessKeyId: "",
      secretAccessKey: "",
      endpoint: "",
    });
  });

  it("sends a role, trimmed, with only the settings filled in", () => {
    expect(
      toConfig(
        form({
          bucket: " acme-exports ",
          roleArn: " arn:aws:iam::123456789012:role/helix-foundry ",
          // Key fields typed before switching to a role are never sent.
          accessKeyId: "AKIA1",
          secretAccessKey: "s3cret",
          endpoint: "https://r2.example.com",
        }),
      ),
    ).toEqual({
      s3: {
        bucket: "acme-exports",
        role: { roleArn: "arn:aws:iam::123456789012:role/helix-foundry" },
      },
    });
    expect(
      toConfig(
        form({
          bucket: "b",
          prefix: " foundry/ ",
          region: " eu-west-2 ",
          roleArn: "arn",
        }),
        ["orders", "customers"],
      ),
    ).toEqual({
      s3: {
        bucket: "b",
        prefix: "foundry/",
        region: "eu-west-2",
        tables: ["orders", "customers"],
        role: { roleArn: "arn" },
      },
    });
  });

  it("sends a key with its secret and endpoint, never the role", () => {
    expect(
      toConfig(
        form({
          bucket: "b",
          access: "keys",
          roleArn: "arn:ignored",
          accessKeyId: " AKIAEXAMPLE ",
          secretAccessKey: " s3cret\n",
          endpoint: " https://abc.r2.cloudflarestorage.com ",
        }),
      ),
    ).toEqual({
      s3: {
        bucket: "b",
        keys: {
          accessKeyId: "AKIAEXAMPLE",
          secretAccessKey: "s3cret",
          endpoint: "https://abc.r2.cloudflarestorage.com",
        },
      },
    });
    // An edit's blank secret is sent blank: the WFE keeps the stored one.
    expect(
      toConfig(form({ bucket: "b", access: "keys", accessKeyId: "AKIA" })),
    ).toEqual({
      s3: { bucket: "b", keys: { accessKeyId: "AKIA", secretAccessKey: "" } },
    });
  });

  it("edits a stored role or key, with the secret blank", () => {
    expect(
      formFromConfig("s3", {
        s3: {
          bucket: "acme-exports",
          prefix: "foundry/",
          region: "eu-west-2",
          tables: ["orders"],
          role: { roleArn: "arn:aws:iam::123456789012:role/r" },
        },
      }),
    ).toEqual(
      form({
        bucket: "acme-exports",
        prefix: "foundry/",
        region: "eu-west-2",
        roleArn: "arn:aws:iam::123456789012:role/r",
      }),
    );
    expect(
      formFromConfig("s3", {
        s3: {
          bucket: "b",
          prefix: "",
          region: "",
          tables: [],
          keys: {
            accessKeyId: "AKIAEXAMPLE",
            secretAccessKey: "",
            endpoint: "https://minio.example.com",
          },
        },
      }),
    ).toEqual(
      form({
        bucket: "b",
        access: "keys",
        accessKeyId: "AKIAEXAMPLE",
        endpoint: "https://minio.example.com",
      }),
    );
    // Sparse configs, as a gateway omits empty fields.
    expect(formFromConfig("s3", { s3: { keys: {} } })).toEqual(
      form({ access: "keys" }),
    );
    expect(formFromConfig("s3", { s3: { role: {} } })).toEqual(blank);
    expect(formFromConfig("s3", { stripe: {} })).toEqual(blank);
  });

  it("needs a role's ARN or a key's secret as its credential, also when editing", () => {
    expect(hasCredential(blank)).toBe(false);
    expect(hasCredential(form({ roleArn: " " }))).toBe(false);
    expect(hasCredential(form({ roleArn: "arn" }))).toBe(true);
    // A key ID alone is not a credential: the secret is.
    expect(hasCredential(form({ access: "keys", accessKeyId: "AKIA" }))).toBe(
      false,
    );
    expect(hasCredential(form({ access: "keys", secretAccessKey: "s" }))).toBe(
      true,
    );
    // Editing: a stored role is ready to test; a stored key needs its secret
    // again, because a test never reads the stored one.
    const storedRole = formFromConfig("s3", {
      s3: { bucket: "b", role: { roleArn: "arn" } },
    });
    const storedKey = formFromConfig("s3", {
      s3: { bucket: "b", keys: { accessKeyId: "AKIA", secretAccessKey: "" } },
    });
    expect(hasCredential(storedRole)).toBe(true);
    expect(hasCredential(storedKey)).toBe(false);
    expect(
      hasCredential({ ...storedKey, secretAccessKey: "new" } as ConnectionForm),
    ).toBe(true);
  });

  it("names a connection after its bucket and folder", () => {
    expect(suggestedName(blank)).toBe("Amazon S3");
    expect(suggestedName(form({ bucket: " acme-exports " }))).toBe(
      "acme-exports",
    );
    expect(
      suggestedName(
        form({ bucket: "acme-exports", prefix: "/foundry/daily/" }),
      ),
    ).toBe("acme-exports/foundry/daily");
    expect(suggestedName(form({ prefix: "foundry" }))).toBe("Amazon S3");
  });

  it("keeps a suggested name within the WFE's 120 bytes", () => {
    const bytes = (s: string) => new TextEncoder().encode(s).length;
    // The longest bucket name S3 allows.
    const bucket = "b".repeat(63);
    expect(MAX_NAME_BYTES).toBe(120);
    // Exactly 120 bytes stay whole.
    const exact = form({ bucket, prefix: "f".repeat(56) });
    expect(suggestedName(exact)).toBe(`${bucket}/${"f".repeat(56)}`);
    expect(bytes(suggestedName(exact))).toBe(120);
    // One byte more keeps the bucket and the folder's last segments that fit.
    expect(
      suggestedName(form({ bucket, prefix: "f".repeat(53) + "/abc" })),
    ).toBe(`${bucket}/…/abc`);
    const name = suggestedName(
      form({
        bucket,
        prefix:
          "warehouse/exports/foundry/daily/2026-10-19/orders-partitioned-by-region/",
      }),
    );
    // With foundry/ it would be 121 bytes.
    expect(name).toBe(
      `${bucket}/…/daily/2026-10-19/orders-partitioned-by-region`,
    );
    expect(bytes(name)).toBe(113);
    // A folder as long as S3 allows keeps only what fits.
    const deep = suggestedName(
      form({ bucket, prefix: "a/".repeat(511) + "last" }),
    );
    expect(deep.startsWith(`${bucket}/…/`)).toBe(true);
    expect(deep.endsWith("/a/last")).toBe(true);
    expect(bytes(deep)).toBeLessThanOrEqual(120);
    // A last segment too long for any tail is cut short.
    const long = suggestedName(form({ bucket, prefix: "x".repeat(200) }));
    expect(long).toBe(`${bucket}/${"x".repeat(53)}…`);
    expect(bytes(long)).toBe(120);
    // Bytes, not characters: é is two and 😀 four, never split.
    const accents = suggestedName(form({ bucket, prefix: "é".repeat(40) }));
    expect(accents).toBe(`${bucket}/${"é".repeat(26)}…`);
    expect(bytes(accents)).toBe(119);
    const emoji = suggestedName(form({ bucket, prefix: "😀".repeat(20) }));
    expect(emoji).toBe(`${bucket}/${"😀".repeat(13)}…`);
    expect(bytes(emoji)).toBe(119);
    // A bucket typed too long for a name (S3 refuses it at test) is cut too.
    expect(bytes(suggestedName(form({ bucket: "c".repeat(300) })))).toBe(120);
  });

  it("summarises a connector as its s3:// folder", () => {
    expect(
      sourceSummary(
        connector({
          kind: "s3",
          config: {
            s3: { bucket: "acme-exports", prefix: "foundry/", role: {} },
          },
          secretHint: "IAM role",
        }),
      ),
    ).toBe("s3://acme-exports/foundry/");
    expect(
      sourceSummary(connector({ kind: "s3", config: { s3: { keys: {} } } })),
    ).toBe("s3:///");
  });

  it("splits a pasted s3:// URI and leaves plain names alone", () => {
    expect(parseS3Uri("s3://b")).toEqual({ bucket: "b", prefix: "" });
    expect(parseS3Uri("s3://b/")).toEqual({ bucket: "b", prefix: "" });
    expect(parseS3Uri("s3://b/p")).toEqual({ bucket: "b", prefix: "p" });
    expect(parseS3Uri(" S3://b/p/q/ ")).toEqual({
      bucket: "b",
      prefix: "p/q/",
    });
    expect(parseS3Uri("acme-exports")).toBeNull();
    expect(parseS3Uri("acme-exports/foundry")).toBeNull();
    expect(parseS3Uri("https://acme.s3.amazonaws.com/x")).toBeNull();
  });

  it("splits a pasted Redshift endpoint and reads what it names", () => {
    const serverless =
      "default.123456789012.us-east-1.redshift-serverless.amazonaws.com";
    expect(
      splitRedshiftEndpoint(`jdbc:redshift://${serverless}:5439/dev`),
    ).toEqual({
      host: serverless,
      port: "5439",
      database: "dev",
    });
    expect(
      splitRedshiftEndpoint(
        `jdbc:redshift:iam://${serverless.toUpperCase()}/Dev?ssl=true`,
      ),
    ).toEqual({ host: serverless, port: "", database: "Dev" });
    expect(splitRedshiftEndpoint(`${serverless}:5440`)).toEqual({
      host: serverless,
      port: "5440",
      database: "",
    });
    expect(splitRedshiftEndpoint(`${serverless}/dev/`)).toEqual({
      host: serverless,
      port: "",
      database: "dev",
    });
    // A host alone is left as typed, and anything else isn't split.
    expect(splitRedshiftEndpoint(serverless)).toBeNull();
    expect(splitRedshiftEndpoint("a b:5439")).toBeNull();
    expect(splitRedshiftEndpoint("host:port/db")).toBeNull();

    expect(redshiftEndpoint(serverless)).toEqual({
      serverless: true,
      name: "default",
      region: "us-east-1",
      account: "123456789012",
    });
    expect(
      redshiftEndpoint("Sales.c1abc2.us-west-2.redshift.amazonaws.com "),
    ).toEqual({
      serverless: false,
      name: "sales",
      region: "us-west-2",
      account: "",
    });
    for (const other of [
      "warehouse.acme.com",
      "a.b.redshift.amazonaws.com",
      "wg.123.us-east-1.redshift-serverless.amazonaws.com",
      "a.b.us-west-2.redshift.amazonaws.com.evil.com",
    ])
      expect(redshiftEndpoint(other)).toBeNull();
    expect(
      redshiftRoleUser(" arn:aws:iam::123456789012:role/svc/helix-foundry "),
    ).toBe('"IAMR:helix-foundry"');
    expect(redshiftRoleUser("")).toBe('"IAMR:<role name>"');
    expect(redshiftRoleUser('arn:aws:iam::123456789012:role/a"b')).toBe(
      '"IAMR:<role name>"',
    );
  });

  it("writes a Redshift role's permissions for a cluster, a workgroup, or either", () => {
    const role = "arn:aws:iam::222222222222:role/helix-foundry";
    const statements = (host: string, database = "dev", arn = role) =>
      JSON.parse(redshiftPermissionsPolicy(host, database, arn)).Statement;
    expect(statements("sales.c1abc2.us-west-2.redshift.amazonaws.com")).toEqual(
      [
        {
          Effect: "Allow",
          Action: "redshift:GetClusterCredentialsWithIAM",
          Resource: "arn:aws:redshift:us-west-2:222222222222:dbname:sales/dev",
        },
      ],
    );
    // A workgroup's account is its endpoint's, and its id no endpoint names.
    expect(
      statements(
        "default.123456789012.eu-west-1.redshift-serverless.amazonaws.com",
      ),
    ).toEqual([
      {
        Effect: "Allow",
        Action: "redshift-serverless:GetCredentials",
        Resource:
          "arn:aws:redshift-serverless:eu-west-1:123456789012:workgroup/*",
      },
    ]);
    // Before the endpoint is known: either, as narrow as the role says.
    expect(statements("", "", "")).toEqual([
      {
        Effect: "Allow",
        Action: "redshift:GetClusterCredentialsWithIAM",
        Resource: "arn:aws:redshift:*:*:dbname:*/*",
      },
      {
        Effect: "Allow",
        Action: "redshift-serverless:GetCredentials",
        Resource: "arn:aws:redshift-serverless:*:*:workgroup/*",
      },
    ]);
    expect(statements("x", "dev")[0].Resource).toBe(
      "arn:aws:redshift:*:222222222222:dbname:*/dev",
    );
  });

  it("writes the trust policy of the guide exactly", () => {
    const setup = {
      principalArn: "arn:aws:iam::000000000000:role/helix-foundry-connector",
      externalId: "helix-foundry-ws_acme",
    };
    const expected = {
      Version: "2012-10-17",
      Statement: [
        {
          Effect: "Allow",
          Principal: { AWS: setup.principalArn },
          Action: ["sts:AssumeRole", "sts:TagSession"],
          Condition: {
            StringEquals: { "sts:ExternalId": setup.externalId },
          },
        },
      ],
    };
    // Exact, key order included, as the customer pastes it.
    expect(s3TrustPolicy(setup)).toBe(JSON.stringify(expected, null, 2));
    expect(JSON.parse(s3TrustPolicy({})).Statement[0]).toMatchObject({
      Principal: { AWS: "" },
      Condition: { StringEquals: { "sts:ExternalId": "" } },
    });
  });

  it("writes the permissions policy for a folder or the whole bucket", () => {
    const withFolder = {
      Version: "2012-10-17",
      Statement: [
        {
          Sid: "List",
          Effect: "Allow",
          Action: "s3:ListBucket",
          Resource: "arn:aws:s3:::acme-exports",
          Condition: { StringLike: { "s3:prefix": ["foundry/*"] } },
        },
        {
          Sid: "Read",
          Effect: "Allow",
          Action: "s3:GetObject",
          Resource: "arn:aws:s3:::acme-exports/foundry/*",
        },
      ],
    };
    expect(s3PermissionsPolicy("acme-exports", "foundry/")).toBe(
      JSON.stringify(withFolder, null, 2),
    );
    // The folder as the WFE stores it: no leading slash, one trailing.
    for (const prefix of ["foundry", " /foundry ", "foundry/"])
      expect(s3PermissionsPolicy(" acme-exports ", prefix)).toBe(
        JSON.stringify(withFolder, null, 2),
      );
    expect(s3PermissionsPolicy("acme-exports", " ")).toBe(
      JSON.stringify(
        {
          Version: "2012-10-17",
          Statement: [
            {
              Sid: "List",
              Effect: "Allow",
              Action: "s3:ListBucket",
              Resource: "arn:aws:s3:::acme-exports",
            },
            {
              Sid: "Read",
              Effect: "Allow",
              Action: "s3:GetObject",
              Resource: "arn:aws:s3:::acme-exports/*",
            },
          ],
        },
        null,
        2,
      ),
    );
  });

  it("formats int64 byte counts in binary units", () => {
    expect(formatBytes(undefined)).toBe("0 B");
    expect(formatBytes("")).toBe("0 B");
    expect(formatBytes("nope")).toBe("0 B");
    expect(formatBytes("-5")).toBe("0 B");
    expect(formatBytes("1023")).toBe("1023 B");
    expect(formatBytes("1024")).toBe("1 KB");
    expect(formatBytes("1536")).toBe("1.5 KB");
    // Rounding up to 1024 moves to the next unit.
    expect(formatBytes("1048575")).toBe("1 MB");
    expect(formatBytes("1288490189")).toBe("1.2 GB");
    expect(formatBytes(String(20 * 2 ** 30))).toBe("20 GB");
    expect(formatBytes(String(14.2 * 2 ** 30))).toBe("14.2 GB");
    expect(formatBytes(String(3 * 2 ** 50))).toBe("3 PB");
    expect(formatBytes(String(2 ** 62))).toBe("4096 PB");
  });

  it("previews a table's rows as cells, cut to 80 characters", () => {
    const long = "x".repeat(81),
      emoji = "😀".repeat(81);
    const grid = previewGrid({
      columns: [
        { name: "id", type: "integer" },
        { name: "name", type: "string" },
        { name: "tags", type: "json" },
      ],
      preview: [
        '{"id":1,"name":"Ada","tags":["a","b"]}',
        `{"id":2,"name":"${long}","tags":null,"extra":true}`,
        `{"id":3,"name":"${emoji}"}`,
        "not json",
        "[1,2]",
        "null",
        '"a string"',
      ],
    });
    expect(grid.columns).toEqual(["id", "name", "tags", "extra"]);
    expect(grid.rows).toEqual([
      ["1", "Ada", '["a","b"]', null],
      ["2", "x".repeat(79) + "…", null, "true"],
      ["3", "😀".repeat(79) + "…", null, null],
    ]);
    expect(grid.rows[1]![1]).toHaveLength(80);
    // Exactly 80 characters stay whole.
    expect(
      previewGrid({ preview: [`{"a":"${"y".repeat(80)}"}`] }).rows[0]![0],
    ).toBe("y".repeat(80));
    // No columns (a bare table): the rows' keys, first seen first.
    expect(
      previewGrid({ preview: ['{"b":1}', '{"a":{"x":1},"b":2}'] }),
    ).toEqual({
      columns: ["b", "a"],
      rows: [
        ["1", null],
        ["2", '{"x":1}'],
      ],
    });
    expect(previewGrid({})).toEqual({ columns: [], rows: [] });
    expect(previewGrid({ columns: [{ name: "id" }] })).toEqual({
      columns: ["id"],
      rows: [],
    });
  });

  it("previews numbers exactly as the WFE wrote them", () => {
    // The WFE keeps big integers exact and decimals as their text.
    const row = [
      '{"id":9223372036854775807,"min":-9223372036854775808',
      ',"u64":18446744073709551615,"amount":12.30,"tiny":1e-7,"huge":1e400',
      ',"nested":{"n":12.30,"id":9223372036854775807,"s":"}],{\\"x\\":1"}',
      ',"list":[1.50,[2.0,{"a":[]}]],"text":"say \\"hi\\" \\\\","word":"null"',
      ',"none":null,"ok":true,"no":false,"empty":{}}',
    ].join("");
    expect(Object.keys(JSON.parse(row))).toHaveLength(14);
    const grid = previewGrid({ preview: [row] });
    expect(grid.columns).toEqual([
      "id",
      "min",
      "u64",
      "amount",
      "tiny",
      "huge",
      "nested",
      "list",
      "text",
      "word",
      "none",
      "ok",
      "no",
      "empty",
    ]);
    expect(grid.rows).toEqual([
      [
        "9223372036854775807",
        "-9223372036854775808",
        "18446744073709551615",
        "12.30",
        "1e-7",
        "1e400",
        '{"n":12.30,"id":9223372036854775807,"s":"}],{\\"x\\":1"}',
        '[1.50,[2.0,{"a":[]}]]',
        'say "hi" \\',
        // A string "null" is text; only JSON null is empty.
        "null",
        null,
        "true",
        "false",
        "{}",
      ],
    ]);
    // Space between tokens is allowed, an escaped key is decoded, a repeated
    // key keeps its last value, and an empty object is a row of nulls.
    expect(
      previewGrid({
        columns: [{ name: "ab" }, { name: "c" }],
        preview: [
          ' { "\\u0061b" : 1.10 , "c" : [ 1 , 2 ] , "c" : 3.00 }\n',
          "{}",
        ],
      }).rows,
    ).toEqual([
      ["1.10", "3.00"],
      [null, null],
    ]);
  });
});

describe("Notion's table choice", () => {
  it("sends its tables and which pages it reads, and reads them back", () => {
    const rowsOnly = {
      notion: {
        token: "",
        tables: ["pages", "customer_accounts"],
        pages: "NOTION_PAGES_DATABASE_ROWS" as const,
      },
    };
    const form = formFromConfig("notion", rowsOnly);
    expect(form).toEqual({ kind: "notion", token: "", rowsOnly: true });
    expect(toConfig(form, ["pages", "customer_accounts"])).toEqual(rowsOnly);
    // No choice is every table; every page is said outright, so an edit
    // never keeps a stored mode it didn't show.
    expect(
      toConfig({ kind: "notion", token: "ntn_1", rowsOnly: false }, []),
    ).toEqual({
      notion: { token: "ntn_1", pages: "NOTION_PAGES_UNSPECIFIED" },
    });
  });

  it("says why database rows only can't be saved, as the WFE refuses it", () => {
    expect(notionRowsProblem(true, ["customer_accounts"])).toBe(
      "Database rows only keeps the pages table: choose it too.",
    );
    expect(notionRowsProblem(true, ["users", "pages"])).toBe(
      "Database rows only keeps the rows of the chosen databases: choose a database’s table too.",
    );
    expect(notionRowsProblem(true, ["pages", "projects"])).toBe("");
    expect(notionRowsProblem(true, [])).toBe("");
    expect(notionRowsProblem(false, ["customer_accounts"])).toBe("");
  });
});

describe("signInConfig", () => {
  it("sends each kind's settings without its credential", () => {
    expect(
      signInConfig({
        kind: "github",
        token: "ghp_ignored",
        repos: "acme/api\nhttps://github.com/acme/web",
        reviewDays: "30",
      }),
    ).toEqual({ github: { repos: ["acme/api", "acme/web"], reviewDays: 30 } });
    expect(
      signInConfig({
        ...emptyForm("slack"),
        botToken: "xoxb-1",
        historyDays: "45",
      } as ConnectionForm),
    ).toEqual({ slack: { historyDays: 45 } });
    expect(
      signInConfig({
        kind: "posthog",
        apiKey: "phx_1",
        region: "us",
        host: "",
        projectId: " 12345 ",
        eventDays: "60",
      }),
    ).toEqual({ posthog: { region: "us", projectId: "12345", eventDays: 60 } });
    // Signed in, Google reads as the person: no key, and no one to act as.
    expect(
      signInConfig({
        kind: "google",
        serviceAccountKey: "{}",
        subject: "admin@example.com",
        eventDays: "30",
        folders: null,
        pdfSets: true,
      }),
    ).toEqual({ google: { eventDays: 30 } });
    // Its Drive folders go with it.
    expect(
      signInConfig({
        ...emptyForm("google"),
        folders: "1AbC",
      } as ConnectionForm),
    ).toEqual({
      google: {
        eventDays: 90,
        driveFolders: { folderIds: ["1AbC"], pdfSetPerFolder: true },
      },
    });
    for (const kind of [
      "linear",
      "calcom",
      "stripe",
      "attio",
      "hubspot",
    ] as const)
      expect(signInConfig({ kind, apiKey: "secret" })).toEqual({ [kind]: {} });
    expect(
      signInConfig({ kind: "notion", token: "ntn_1", rowsOnly: false }),
    ).toEqual({ notion: { pages: "NOTION_PAGES_UNSPECIFIED" } });
    // Its tables and pages go with it.
    expect(
      signInConfig({ kind: "notion", token: "", rowsOnly: true }, [
        "pages",
        "projects",
      ]),
    ).toEqual({
      notion: {
        tables: ["pages", "projects"],
        pages: "NOTION_PAGES_DATABASE_ROWS",
      },
    });
  });

  it("has none for PostHog beyond US Cloud, or a kind that can't sign in", () => {
    for (const region of ["eu", "custom"] as const)
      expect(
        signInConfig({
          kind: "posthog",
          apiKey: "",
          region,
          host: region === "custom" ? "https://posthog.example.com" : "",
          projectId: "",
          eventDays: "30",
        }),
        region,
      ).toBeUndefined();
    expect(signInConfig(emptyForm("granola"))).toBeUndefined();
    expect(signInConfig(emptyForm("postgres"))).toBeUndefined();
  });
});

describe("noTlsLabel", () => {
  it("names the form's option for each database", () => {
    expect(noTlsLabel("postgres")).toBe("No TLS");
    expect(noTlsLabel("mysql")).toBe("No TLS");
    expect(noTlsLabel("sqlserver")).toBe("No TLS but the login’s, unverified");
  });
});

describe("tlsHint", () => {
  const failed =
    "TLS verification failed; check the CA certificate and server name, then test again";
  it("says where No TLS and the CA are when verification fails", () => {
    expect(tlsHint(failed, "postgres")).toBe(
      "If the database has no certificate Helix can verify, paste its CA certificate, or choose No TLS, both under Connection options › Encryption.",
    );
  });
  it("names SQL Server's option as its form does", () => {
    expect(tlsHint(failed, "sqlserver")).toBe(
      "If the database has no certificate Helix can verify, paste its CA certificate, or choose No TLS but the login’s, unverified, both under Connection options › Encryption.",
    );
  });
  it("adds nothing to any other failure", () => {
    expect(
      tlsHint(
        "authentication failed; check the username, password and read permissions, then test again",
        "postgres",
      ),
    ).toBeUndefined();
    expect(tlsHint("", "sqlserver")).toBeUndefined();
  });
});

describe("change data capture", () => {
  const db = (kind: "postgres" | "mysql" | "sqlserver", host = "h") =>
    ({
      ...emptyForm(kind),
      host,
      database: "app",
      user: "ro",
      password: "pw",
    }) as ConnectionForm;

  it("reads PostgreSQL's log, MySQL's binlog, or a PlanetScale database's VStream", () => {
    expect(cdcMethod(db("postgres"))).toBe("wal");
    expect(cdcMethod(db("mysql", "db.example.com"))).toBe("binlog");
    expect(cdcMethod(db("mysql", " aws.connect.psdb.cloud "))).toBe("vstream");
    expect(cdcMethod(db("mysql", "US-EAST.CONNECT.PSDB.CLOUD."))).toBe(
      "vstream",
    );
    // A look-alike is another server.
    expect(cdcMethod(db("mysql", "psdb.cloud.example.com"))).toBe("binlog");
    expect(cdcMethod(db("sqlserver"))).toBeNull();
    expect(cdcMethod(emptyForm("stripe"))).toBeNull();
  });

  it("starts off, and sends the setting only when on", () => {
    expect(emptyForm("mysql")).toMatchObject({ cdc: false, publication: "" });
    expect(toConfig(db("mysql"))).toEqual({
      mysql: {
        host: "h",
        port: 3306,
        database: "app",
        user: "ro",
        password: "pw",
      },
    });
    expect(
      toConfig({ ...db("mysql"), cdc: true } as ConnectionForm),
    ).toMatchObject({
      mysql: { cdc: { enabled: true } },
    });
    // MySQL has no publication, whatever the form holds.
    expect(
      toConfig({
        ...db("mysql"),
        cdc: true,
        publication: "p",
      } as ConnectionForm),
    ).toMatchObject({ mysql: { cdc: { enabled: true } } });
    expect(
      (
        toConfig({
          ...db("mysql"),
          cdc: true,
          publication: "p",
        } as ConnectionForm) as {
          mysql: { cdc: object };
        }
      ).mysql.cdc,
    ).toEqual({ enabled: true });
  });

  it("sends PostgreSQL's publication when named, trimmed", () => {
    expect(
      toConfig({
        ...db("postgres"),
        cdc: true,
        publication: " sales_pub ",
      } as ConnectionForm),
    ).toMatchObject({
      postgres: { cdc: { enabled: true, publication: "sales_pub" } },
    });
    expect(
      (
        toConfig({
          ...db("postgres"),
          cdc: true,
          publication: "  ",
        } as ConnectionForm) as {
          postgres: { cdc: object };
        }
      ).postgres.cdc,
    ).toEqual({ enabled: true });
  });

  it("never sends it for SQL Server, which has no log capture", () => {
    const config = toConfig({
      ...db("sqlserver"),
      cdc: true,
    } as ConnectionForm) as {
      sqlserver: { cdc?: object };
    };
    expect(config.sqlserver.cdc).toBeUndefined();
  });

  it("keeps a MySQL replica id the API set through an edit", () => {
    const form = formFromConfig("mysql", {
      mysql: { host: "h", cdc: { enabled: true, serverId: 4242 } },
    });
    expect(form).toMatchObject({ cdc: true, serverId: 4242 });
    expect(
      toConfig({
        ...form,
        database: "app",
        user: "ro",
        password: "pw",
      } as ConnectionForm),
    ).toMatchObject({ mysql: { cdc: { enabled: true, serverId: 4242 } } });
  });

  it("keeps the stored setting on an edit", () => {
    expect(
      formFromConfig("postgres", {
        postgres: { host: "h", cdc: { enabled: true, publication: "pub" } },
      }),
    ).toMatchObject({ cdc: true, publication: "pub" });
    expect(formFromConfig("mysql", { mysql: { host: "h" } })).toMatchObject({
      cdc: false,
      publication: "",
    });
  });

  it("says a CDC connection follows the log, with where it reads in its tooltip", () => {
    const mysql = (
      cdc: boolean,
      status?: Connector["cdcStatus"],
    ): Connector => ({
      id: "c",
      kind: "mysql",
      config: {
        mysql: { host: "h", ...(cdc ? { cdc: { enabled: true } } : {}) },
      },
      cdcStatus: status,
    });
    expect(cdcLine(mysql(false))).toBeNull();
    expect(
      cdcLine({ id: "s", kind: "stripe", config: { stripe: {} } }),
    ).toBeNull();
    expect(cdcLine({ id: "n", kind: "mysql" })).toBeNull();
    expect(cdcLine(mysql(true))).toEqual({
      label: "Change data capture",
      detail: "",
    });
    expect(
      cdcLine(
        mysql(true, {
          position: "shop/-@MySQL56/x:1-9",
          lastReset: "table orders was read in full: a statement changed it",
        }),
      ),
    ).toEqual({
      label: "Change data capture",
      detail:
        "Reading from shop/-@MySQL56/x:1-9\nLast read in full: table orders was read in full: a statement changed it",
    });
  });
});

describe("tables a connection leaves out", () => {
  it("is offered to kinds whose settings don't choose tables, and none Helix is sent", () => {
    for (const kind of ["klaviyo", "hubspot", "github", "slack"])
      expect(canLeaveTablesOut(kind), kind).toBe(true);
    for (const kind of [
      "postgres",
      "mysql",
      "sqlserver",
      "snowflake",
      "notion",
      "s3",
      "powerbi",
      "sevdesk",
      "events",
      "sharepoint_server",
      "nope",
    ])
      expect(canLeaveTablesOut(kind), kind).toBe(false);
  });

  it("reads them sorted, none when unset", () => {
    expect(
      leftOutTables({
        klaviyo: {},
        excludedTables: { tables: ["profiles", "list_members"] },
      }),
    ).toEqual(["list_members", "profiles"]);
    expect(leftOutTables({ klaviyo: {} })).toEqual([]);
    expect(leftOutTables({ klaviyo: {}, excludedTables: {} })).toEqual([]);
    expect(leftOutTables(null)).toEqual([]);
    expect(leftOutTables(undefined)).toEqual([]);
  });

  it("lists a test's tables, else the synced ones, with those left out already", () => {
    expect(
      exclusionChoices(["orders", "customers"], ["refunds"], ["profiles"]),
    ).toEqual(["customers", "orders", "profiles"]);
    // A tested table that is also left out shows once.
    expect(exclusionChoices(["orders"], [], ["orders"])).toEqual(["orders"]);
    expect(exclusionChoices(null, ["orders"], ["profiles"])).toEqual([
      "orders",
      "profiles",
    ]);
    expect(exclusionChoices(null, [], [])).toEqual([]);
  });

  it("refuses leaving out every table the test lists, as the WFE does", () => {
    expect(
      exclusionProblem(["orders", "profiles"], new Set(["orders", "profiles"])),
    ).toBe("Keep at least one table syncing.");
    expect(
      exclusionProblem(
        ["orders", "profiles"],
        new Set(["orders", "profiles", "gone"]),
      ),
    ).toBe("Keep at least one table syncing.");
    expect(
      exclusionProblem(["orders", "profiles"], new Set(["profiles"])),
    ).toBe("");
    // Before a test there is nothing to check against.
    expect(exclusionProblem([], new Set(["orders"]))).toBe("");
  });

  it("sends them sorted, and an empty list to sync every table again", () => {
    expect(
      withLeftOut({ klaviyo: {} }, new Set(["profiles", "events"])),
    ).toEqual({
      klaviyo: {},
      excludedTables: { tables: ["events", "profiles"] },
    });
    expect(withLeftOut({ klaviyo: {} }, new Set())).toEqual({
      klaviyo: {},
      excludedTables: { tables: [] },
    });
  });
});

describe("newConnection", () => {
  const config = { stripe: { apiKey: "sk_test_1" } };
  it("leaves the schedule to the WFE's default when syncing automatically", () => {
    expect(newConnection("Billing", config, true)).toEqual({
      name: "Billing",
      config,
    });
  });
  it("creates a manual-only connection in the same call", () => {
    expect(newConnection("Billing", config, false)).toEqual({
      name: "Billing",
      config,
      syncEverySeconds: "-1",
    });
  });
});

describe("manualOnly", () => {
  it("is a schedule of -1 alone", () => {
    expect(manualOnly({ schedule: { everySeconds: "-1" } })).toBe(true);
    expect(manualOnly({ schedule: { everySeconds: "0" } })).toBe(false);
    expect(manualOnly({ schedule: { everySeconds: "7200" } })).toBe(false);
    // A pushed source, or a WFE that leaves the default out, has none.
    expect(manualOnly({ schedule: {} })).toBe(false);
    expect(manualOnly({ schedule: null })).toBe(false);
    expect(manualOnly({})).toBe(false);
  });
});

describe("featuredFirst", () => {
  const offered = [
    "snowflake",
    "oracle",
    "stripe",
    "postgres",
    "github",
    "linear",
    "notion",
  ].map((kind) => ({ kind }));
  const kinds = addableKinds(offered, { gateway: false });
  it("puts the featured kinds first, then the rest in the catalog's order", () => {
    expect(featuredFirst(kinds).map(catalogSlug)).toEqual([
      "postgres",
      "stripe",
      "notion",
      "github",
      "snowflake",
      "oracle",
      // PostgreSQL's hosted services' tiles, in the catalog where they are.
      "supabase",
      "neon",
      "rds",
      "cloudsql",
      "azure",
      "planetscale",
      "linear",
    ]);
  });
  it("lists every kind once", () => {
    const all = featuredFirst(kinds);
    expect(all).toHaveLength(kinds.length);
    expect(new Set(all).size).toBe(all.length);
    expect(featuredFirst([])).toEqual([]);
  });
});
