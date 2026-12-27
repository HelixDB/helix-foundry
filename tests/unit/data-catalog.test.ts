import { describe, expect, it } from "vitest";
import type {
  Connector,
  FoundryDocument,
  FoundryDocumentSet,
} from "@/shared/wfe";
import {
  CATALOG,
  CATALOG_GROUPS,
  KINDS,
  addableKinds,
  catalogDescription,
  catalogEntry,
  catalogGroups,
  catalogSlug,
  catalogTitle,
  categoryCounts,
  connectionsIn,
  connectorCategory,
  documentFolders,
  documentOf,
  eventsConfig,
  isEventSource,
  rowKeyAction,
  syncDuration,
  treeRows,
  type TreeRow,
} from "@/web/areas/data/model";

// The Connectors pages' logic: which page lists a connection, the kinds a
// workspace may add and in what order, the searches, the Documents panel's
// folders and rows, what a key does on a row, and how long a sync ran.

const every = KINDS.map((kind) => ({ kind }));

describe("categories", () => {
  it("lists databases, warehouses and files as databases", () => {
    for (const kind of [
      "postgres",
      "mysql",
      "sqlserver",
      "oracle",
      "sap_hana",
      "mongodb",
      "snowflake",
      "bigquery",
      "redshift",
      "databricks",
      "clickhouse",
      "convex",
      "powerbi",
      "s3",
      "sharepoint_server",
    ])
      expect(connectorCategory(kind)).toBe("databases");
  });

  it("gives Slack a page of its own", () => {
    expect(connectorCategory("slack")).toBe("slack");
  });

  it("lists every other kind, API sources and unknown ones as applications", () => {
    for (const kind of [
      "stripe",
      "salesforce",
      "google",
      "hubspot",
      "shopify",
      "klaviyo",
      "meta_ads",
      "google_ads",
      "microsoft_ads",
      "amazon_seller",
      "paypal",
      "mollie",
      "sevdesk",
      "dealhub",
      "apollo",
      "rest",
      "ebay",
      "events",
      "nope",
    ])
      expect(connectorCategory(kind)).toBe("applications");
  });

  it("counts each page's connections", () => {
    expect(
      categoryCounts([
        { kind: "postgres" },
        { kind: "slack" },
        { kind: "s3" },
        { kind: "events" },
      ]),
    ).toEqual({ databases: 2, applications: 1, slack: 1 });
    expect(categoryCounts([])).toEqual({
      databases: 0,
      applications: 0,
      slack: 0,
    });
  });
});

describe("the catalog", () => {
  it("holds every kind once, enterprise first and API sources last", () => {
    const kinds = CATALOG.filter((e) => !e.teams && !e.provider).map(
      (e) => e.kind,
    );
    expect([...kinds].sort()).toEqual([...KINDS].sort());
    expect(CATALOG.map(catalogSlug)).toEqual([
      "salesforce",
      "microsoft365",
      "teams",
      "snowflake",
      "sqlserver",
      "oracle",
      "sap_hana",
      "databricks",
      "powerbi",
      "atlassian",
      "google",
      "slack",
      "notion",
      "sharepoint_server",
      "postgres",
      "mysql",
      "mongodb",
      "bigquery",
      "redshift",
      "clickhouse",
      "convex",
      "supabase",
      "neon",
      "rds",
      "cloudsql",
      "azure",
      "planetscale",
      "s3",
      "stripe",
      "workos",
      "github",
      "linear",
      "posthog",
      "calcom",
      "granola",
      "databuddy",
      "attio",
      "hubspot",
      "apollo",
      "rest",
      "shopify",
      "klaviyo",
      "meta_ads",
      "google_ads",
      "microsoft_ads",
      "amazon_seller",
      "triple_whale",
      "paypal",
      "mollie",
      "ebay",
      "sevdesk",
      "dealhub",
      "clay",
      "events",
    ]);
  });

  it("keeps each group together, in the groups' order", () => {
    const order = CATALOG_GROUPS.map((g) => g.group);
    const seen = CATALOG.map((e) => order.indexOf(e.group));
    expect(seen).toEqual([...seen].sort((a, b) => a - b));
    expect(seen.includes(-1)).toBe(false);
  });

  it("names a kind by its title", () => {
    expect(catalogTitle("events")).toBe("API source");
    expect(catalogTitle("google")).toBe("Google Workspace");
    expect(catalogTitle("microsoft365")).toBe("Microsoft 365");
    expect(catalogTitle("nope")).toBeUndefined();
  });

  it("offers Microsoft Teams as Microsoft 365 with Teams on, under a slug of its own", () => {
    const teams = catalogEntry("teams")!;
    expect(teams).toMatchObject({
      kind: "microsoft365",
      title: "Microsoft Teams",
      group: "enterprise",
      teams: true,
    });
    expect(catalogTitle("teams")).toBe("Microsoft Teams");
    expect(catalogEntry("microsoft365")?.teams).toBeUndefined();
    expect(catalogEntry("nope")).toBeUndefined();
    // Each slug is one entry's, and no hosted database's is a kind.
    expect(
      CATALOG.filter((e) => e.provider).every(
        (e) => !(KINDS as readonly string[]).includes(catalogSlug(e)),
      ),
    ).toBe(true);
    const slugs = CATALOG.map(catalogSlug);
    expect(new Set(slugs).size).toBe(slugs.length);
  });

  it("says an API source takes HTTP only where the stamp does", () => {
    const events = CATALOG.find((e) => e.kind === "events")!;
    expect(catalogDescription(events, false)).toContain("over the Helix MCP");
    expect(catalogDescription(events, false)).not.toContain("HTTP");
    expect(catalogDescription(events, true)).toBe(
      "Send pieces of data from your app or agent, over HTTP or the Helix MCP. Foundry keeps every piece.",
    );
    const stripe = CATALOG.find((e) => e.kind === "stripe")!;
    expect(catalogDescription(stripe, true)).toBe(stripe.description);
  });

  it("offers Clay as a kind of its own, among the applications", () => {
    expect(catalogEntry("clay")).toMatchObject({
      kind: "clay",
      title: "Clay",
      group: "applications",
    });
    expect(catalogTitle("clay")).toBe("Clay");
    expect(isEventSource("clay")).toBe(true);
    expect(isEventSource("stripe")).toBe(false);
    expect(
      eventsConfig({
        id: "c",
        kind: "clay",
        config: { clay: { keyColumn: "Domain", textField: "summary" } },
      }),
    ).toEqual({ keyColumn: "Domain", textField: "summary" });
    expect(
      eventsConfig({ id: "c", kind: "stripe", config: { stripe: {} } }),
    ).toEqual({});
    const clay = catalogEntry("clay")!;
    expect(catalogDescription(clay, true)).toBe(clay.description);
    expect(clay.description).toBe(
      "Rows of your Clay tables, sent by an HTTP API column as they’re enriched",
    );
    expect(connectorCategory(catalogEntry("clay")!.kind)).toBe("applications");
  });

  it("offers each hosted database as its first engine's form, under its provider's slug", () => {
    expect(catalogEntry("rds")).toMatchObject({
      kind: "postgres",
      title: "Amazon RDS and Aurora",
      group: "databases",
      provider: "rds",
    });
    expect(catalogEntry("supabase")?.kind).toBe("postgres");
    expect(catalogTitle("azure")).toBe("Azure Database");
    // The engines' own entries are no provider's.
    expect(catalogEntry("postgres")?.provider).toBeUndefined();
  });
});

describe("the kinds a workspace may add", () => {
  it("matches the example", () => {
    expect(
      addableKinds(
        [
          { kind: "stripe" },
          { kind: "snowflake", available: false },
          { kind: "sharepoint_server" },
        ],
        { gateway: false },
      ).map((k) => [k.kind, k.available]),
    ).toEqual([
      ["snowflake", false],
      ["stripe", true],
    ]);
    expect(
      addableKinds([{ kind: "mysql" }], { gateway: false }).map(catalogSlug),
    ).toEqual(["mysql", "rds", "cloudsql", "azure", "planetscale"]);
  });

  it("offers a hosted database as the first engine offered, available while either engine is", () => {
    const hosted = (offered: { kind: string; available?: boolean }[]) =>
      addableKinds(offered, { gateway: true })
        .filter((k) => k.provider)
        .map((k) => [catalogSlug(k), k.kind, k.available]);
    expect(
      hosted([{ kind: "postgres", available: false }, { kind: "mysql" }]),
    ).toEqual([
      ["supabase", "postgres", false],
      ["neon", "postgres", false],
      ["rds", "postgres", true],
      ["cloudsql", "postgres", true],
      ["azure", "postgres", true],
      ["planetscale", "postgres", true],
    ]);
    expect(hosted([{ kind: "stripe" }])).toEqual([]);
  });

  it("offers only what the WFE offers, in the catalog's order", () => {
    expect(
      addableKinds([{ kind: "events" }, { kind: "slack" }, { kind: "zzz" }], {
        gateway: true,
      }).map((k) => k.kind),
    ).toEqual(["slack", "events"]);
    expect(addableKinds([], { gateway: true })).toEqual([]);
  });

  it("offers SharePoint Server only with the stamp's gateway door", () => {
    const kinds = (gateway: boolean) =>
      addableKinds(every, { gateway }).map((k) => k.kind);
    expect(kinds(true)).toContain("sharepoint_server");
    expect(kinds(false)).not.toContain("sharepoint_server");
  });

  it("keeps one page's kinds", () => {
    expect(
      addableKinds(every, { gateway: true, category: "databases" }).map(
        catalogSlug,
      ),
    ).toEqual([
      "snowflake",
      "sqlserver",
      "oracle",
      "sap_hana",
      "databricks",
      "powerbi",
      "sharepoint_server",
      "postgres",
      "mysql",
      "mongodb",
      "bigquery",
      "redshift",
      "clickhouse",
      "convex",
      "supabase",
      "neon",
      "rds",
      "cloudsql",
      "azure",
      "planetscale",
      "s3",
    ]);
    expect(
      addableKinds(every, { gateway: true, category: "slack" }).map(
        (k) => k.kind,
      ),
    ).toEqual(["slack"]);
    expect(
      addableKinds(every, { gateway: true, category: "applications" }).at(-1)
        ?.kind,
    ).toBe("events");
  });

  it("searches names and what they read, in any case", () => {
    const found = (term: string, overHttp = false) =>
      addableKinds(every, { gateway: true, term, overHttp }).map((k) => k.kind);
    expect(found("  STRIPE ")).toEqual(["stripe"]);
    expect(found("jira")).toEqual(["atlassian"]);
    expect(found("crm")).toEqual(["salesforce", "attio", "hubspot"]);
    expect(found("payouts")).toEqual(["shopify", "ebay"]);
    expect(found("sms marketing")).toEqual(["klaviyo"]);
    expect(found("instagram")).toEqual(["meta_ads"]);
    expect(found("seller central")).toEqual(["amazon_seller"]);
    expect(found("ebay")).toEqual(["ebay"]);
    expect(found("feedback")).toEqual(["ebay"]);
    expect(found("bookkeeping")).toEqual(["sevdesk"]);
    expect(found("Invoices")).toContain("sevdesk");
    expect(found("order attribution")).toEqual(["triple_whale"]);
    expect(found("cpq")).toEqual(["dealhub"]);
    expect(found("quote PDFs")).toEqual(["dealhub"]);
    expect(found("sequences")).toEqual(["apollo"]);
    expect(
      addableKinds(every, { gateway: true, term: "aurora" }).map(catalogSlug),
    ).toEqual(["rds"]);
    // Teams' tile is Microsoft 365's kind.
    expect(
      addableKinds(every, { gateway: true, term: "teams" }).map((k) => [
        k.kind,
        k.title,
      ]),
    ).toEqual([["microsoft365", "Microsoft Teams"]]);
    expect(found("http")).toEqual(["rest"]);
    expect(
      addableKinds(every, {
        gateway: true,
        term: "http",
        overHttp: true,
        clay: true,
      }).map(catalogSlug),
    ).toEqual(["rest", "clay", "events"]);
    // Clay's tile shows only where the build offers Clay (deployment.ts
    // CLAY): HTTP alone (prod's door, which requires a client_token) isn't.
    expect(found("clay")).toEqual([]);
    expect(found("clay", true)).toEqual([]);
    expect(
      addableKinds(every, {
        gateway: true,
        term: "http",
        overHttp: true,
      }).map(catalogSlug),
    ).toEqual(["rest", "events"]);
    expect(
      addableKinds(every, {
        gateway: true,
        term: "clay",
        overHttp: true,
        clay: true,
      }).map((k) => [catalogSlug(k), k.kind, k.title]),
    ).toEqual([["clay", "clay", "Clay"]]);
    expect(
      addableKinds(every, {
        gateway: true,
        category: "applications",
        overHttp: true,
        clay: true,
      })
        .slice(-2)
        .map(catalogSlug),
    ).toEqual(["clay", "events"]);
    expect(found("nothing like it")).toEqual([]);
  });

  it("groups them by the new-connector page's groups, leaving out empty ones", () => {
    expect(
      catalogGroups(
        addableKinds([{ kind: "events" }, { kind: "stripe" }], {
          gateway: true,
        }),
      ).map((g) => [g.label, g.kinds.map((k) => k.kind)]),
    ).toEqual([
      ["Applications", ["stripe"]],
      ["From your agent", ["events"]],
    ]);
    expect(
      catalogGroups(addableKinds(every, { gateway: true })).map((g) => g.group),
    ).toEqual(["enterprise", "databases", "applications", "agent"]);
    expect(catalogGroups([])).toEqual([]);
  });
});

describe("a page's connections", () => {
  const list: Connector[] = [
    {
      id: "a",
      kind: "postgres",
      name: "Shop",
      tables: [{ name: "public.orders" }],
    },
    { id: "b", kind: "stripe" },
    { id: "c", kind: "slack", name: "Team" },
  ];
  const label = (kind: string) =>
    ({ postgres: "PostgreSQL", stripe: "Stripe", slack: "Slack" })[kind] ||
    kind;
  const ids = (cs: Connector[]) => cs.map((c) => c.id);

  it("matches the example", () => {
    expect(
      ids(connectionsIn(list.slice(0, 2), { category: "databases" })),
    ).toEqual(["a"]);
  });

  it("lists every connection without a category, in the WFE's order", () => {
    expect(ids(connectionsIn(list, {}))).toEqual(["a", "b", "c"]);
    expect(ids(connectionsIn(list, { category: "slack" }))).toEqual(["c"]);
    expect(ids(connectionsIn(list, { category: "applications" }))).toEqual([
      "b",
    ]);
  });

  it("searches names, kinds and tables in any case", () => {
    const found = (term: string) => ids(connectionsIn(list, { term, label }));
    expect(found("SHOP")).toEqual(["a"]);
    expect(found("stripe")).toEqual(["b"]);
    expect(found("postgresql")).toEqual(["a"]);
    expect(found("orders")).toEqual(["a"]);
    expect(found(" ")).toEqual(["a", "b", "c"]);
    expect(found("nothing")).toEqual([]);
  });
});

describe("the Documents panel", () => {
  const sets: FoundryDocumentSet[] = [
    {
      id: "n",
      name: "Notes",
      connector: {
        connectorId: "c",
        stream: "notes",
        connectorName: "Granola",
      },
    },
    { id: "g", name: "General" },
    { id: "b", name: "Board" },
  ];
  const doc = (id: string, setId: string, at: string): FoundryDocument =>
    ({ id, name: `${id}.md`, setId, createdAt: at }) as FoundryDocument;
  const docs = [
    doc("d2", "g", "2026-10-02"),
    doc("d1", "g", "2026-10-01"),
    doc("minutes", "b", "2026-10-03"),
  ];

  it("lists people's sets with their uploads, oldest first, then the connections'", () => {
    expect(
      documentFolders(sets, docs).map((f) => [
        f.set.id,
        f.documents.map((d) => d.id),
      ]),
    ).toEqual([
      ["g", ["d1", "d2"]],
      ["b", ["minutes"]],
      ["n", []],
    ]);
  });

  it("keeps what a search finds: sets by name, documents, a connection's set by its connection", () => {
    const found = (term: string) =>
      documentFolders(sets, docs, term).map((f) => [
        f.set.id,
        f.documents.map((d) => d.id),
      ]);
    expect(found("general")).toEqual([["g", ["d1", "d2"]]]);
    expect(found("minutes")).toEqual([["b", ["minutes"]]]);
    expect(found("granola")).toEqual([["n", []]]);
    expect(found("notes")).toEqual([["n", []]]);
    expect(found("nothing")).toEqual([]);
  });

  it("shows the rows of open sets: uploads, or a connection's documents read so far", () => {
    const folders = documentFolders(sets, docs);
    const read = (setId: string) =>
      setId === "n" ? [doc("note", "n", "2026-10-04")] : [];
    expect(treeRows(folders, (key) => key !== "set:b", read)).toEqual([
      { key: "set:g", level: 1, state: "open" },
      { key: "d:d1", level: 2, state: "leaf" },
      { key: "d:d2", level: 2, state: "leaf" },
      { key: "set:b", level: 1, state: "closed" },
      { key: "set:n", level: 1, state: "open" },
      { key: "d:note", level: 2, state: "leaf" },
    ]);
    expect(treeRows(folders, () => true).at(-1)).toEqual({
      key: "set:n",
      level: 1,
      state: "open",
    });
    expect(treeRows([], () => true)).toEqual([]);
  });

  it("reads the document a page opens", () => {
    expect(documentOf("/data/documents/doc%201")).toBe("doc 1");
    expect(documentOf("/data/documents/d1/")).toBe("d1");
    expect(documentOf("/data/documents")).toBeNull();
    expect(documentOf("/data/connections/c")).toBeNull();
    expect(documentOf("/data/documents/%E0%A4%A")).toBeNull();
  });
});

describe("keys on a row", () => {
  // General (open): d1, d2; Board (closed); Notes (open, empty).
  const ROWS: TreeRow[] = [
    { key: "set:g", level: 1, state: "open" },
    { key: "d:d1", level: 2, state: "leaf" },
    { key: "d:d2", level: 2, state: "leaf" },
    { key: "set:b", level: 1, state: "closed" },
    { key: "set:n", level: 1, state: "open" },
  ];
  const act = (key: string, pressed: string) =>
    rowKeyAction(ROWS, key, pressed);

  it("matches the example", () => {
    const rows: TreeRow[] = [
      { key: "set:g", level: 1, state: "open" },
      { key: "d:a", level: 2, state: "leaf" },
    ];
    expect(rowKeyAction(rows, "d:a", "ArrowLeft")).toEqual({
      type: "focus",
      key: "set:g",
    });
    expect(rowKeyAction(rows, "set:g", "ArrowLeft")).toEqual({
      type: "toggle",
      key: "set:g",
    });
    expect(rowKeyAction(rows, "d:a", "ArrowDown")).toBeNull();
  });

  it("moves up and down, and to either end, stopping there", () => {
    expect(act("d:d1", "ArrowDown")).toEqual({ type: "focus", key: "d:d2" });
    expect(act("d:d1", "ArrowUp")).toEqual({ type: "focus", key: "set:g" });
    expect(act("set:g", "ArrowUp")).toBeNull();
    expect(act("set:n", "ArrowDown")).toBeNull();
    expect(act("d:d2", "Home")).toEqual({ type: "focus", key: "set:g" });
    expect(act("d:d1", "End")).toEqual({ type: "focus", key: "set:n" });
  });

  it("opens a closed set, moves into an open one, and stays on a leaf or an empty set", () => {
    expect(act("set:b", "ArrowRight")).toEqual({
      type: "toggle",
      key: "set:b",
    });
    expect(act("set:g", "ArrowRight")).toEqual({
      type: "focus",
      key: "d:d1",
    });
    expect(act("set:n", "ArrowRight")).toBeNull();
    expect(act("d:d1", "ArrowRight")).toBeNull();
  });

  it("closes an open set, and moves from a row to its set", () => {
    expect(act("set:g", "ArrowLeft")).toEqual({
      type: "toggle",
      key: "set:g",
    });
    expect(act("d:d2", "ArrowLeft")).toEqual({ type: "focus", key: "set:g" });
    expect(act("set:b", "ArrowLeft")).toBeNull();
  });

  it("opens and renames a row, and ignores other keys and unknown rows", () => {
    expect(act("d:d1", "Enter")).toEqual({ type: "open", key: "d:d1" });
    expect(act("set:g", "F2")).toEqual({ type: "rename", key: "set:g" });
    expect(act("d:d1", "a")).toBeNull();
    expect(act("d:gone", "ArrowDown")).toBeNull();
  });
});

describe("how long a sync ran", () => {
  it("matches the example", () => {
    expect(
      syncDuration({
        startedAt: "2026-12-01T10:00:00Z",
        finishedAt: "2026-12-01T10:02:05Z",
      }),
    ).toBe("2m 5s");
    expect(syncDuration({ startedAt: "2026-12-01T10:00:00Z" })).toBe("—");
  });

  it("counts from when it was queued when it never started, never below zero", () => {
    expect(
      syncDuration({
        createdAt: "2026-12-01T10:00:00Z",
        finishedAt: "2026-12-01T10:00:04Z",
      }),
    ).toBe("4s");
    expect(
      syncDuration({
        startedAt: "2026-12-01T10:00:05Z",
        finishedAt: "2026-12-01T10:00:00Z",
      }),
    ).toBe("0s");
    expect(
      syncDuration({
        startedAt: "2026-12-01T10:00:00Z",
        finishedAt: "2026-12-01T13:07:00Z",
      }),
    ).toBe("3h 7m");
    expect(syncDuration({ finishedAt: "2026-12-01T10:00:00Z" })).toBe("—");
  });
});
