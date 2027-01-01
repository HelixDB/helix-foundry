import { readFileSync } from "node:fs";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { Connector, ConnectorSync } from "@/shared/wfe";
import { SEVDESK_TABLES, testTables, toConfig } from "@/web/areas/data/model";
import type { MockReply } from "../../mock/http";
import { setFoundryPlan } from "../../mock/routes/billing";
import { dataRoutes } from "../../mock/routes/data";
import { layout, type Listed } from "../../mock/routes/data-files";
import {
  documentStreams,
  keyHint,
  syncTables,
} from "../../mock/routes/data-sources";
import { config, db, resetState } from "../../mock/state";

// The mock WFE's Data routes behave as the WFE's connector and sync RPCs
// do, so the e2e suite and dev:mock exercise
// the same refusals and states the real backend has. Above all, a
// credential never comes back in any response.

const ACME = "ws_acme",
  GLOBEX = "ws_globex";
const compiled = dataRoutes.map((r) => ({ ...r, c: compileTemplate(r.path) }));

function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): MockReply {
  const url = new URL(path, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    const reply = r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    });
    if (reply instanceof Promise) throw new Error("async mock route");
    return reply;
  }
  throw new Error(`no mock route for ${method} ${path}`);
}
const ok = <T>(reply: MockReply): T => {
  expect(reply.status, JSON.stringify(reply.body)).toBe(200);
  return reply.body as T;
};
const refusal = (reply: MockReply) => ({
  status: reply.status,
  message: (reply.body as { message: string }).message,
});
const base = (ws = ACME) => `/v1/workspaces/${ws}/foundry`;
const stripeKey = "sk_test_51SecretMockKeyAbcd";
const create = (config: unknown, name = "Source", ws = ACME) =>
  ok<{ connector: Connector }>(
    call("POST", `${base(ws)}/connectors`, { name, config }),
  ).connector;
const syncOf = (connectorId: string, ws = ACME) =>
  ok<{ sync: ConnectorSync }>(
    call("POST", `${base(ws)}/connectors/${connectorId}:sync`, {}),
  ).sync;
/** A Google service account's JSON key, with `extra` over its fields. */
const googleKey = (extra: Record<string, unknown> = {}) =>
  JSON.stringify({
    type: "service_account",
    project_id: "acme-data",
    private_key_id: "0123456789abcdef9f3a",
    private_key:
      "-----BEGIN PRIVATE KEY-----\nMIIEmock\n-----END PRIVATE KEY-----\n",
    client_email: "foundry@acme-data.iam.gserviceaccount.com",
    client_id: "104857600000000000000",
    ...extra,
  });
// A tested table's foreign keys, and every table's key, in a line each.
const links = (body: any, table: string) =>
  body.discovery.tables
    .find((t: { name: string }) => t.name === table)
    .foreignKeys.map(
      (f: {
        column: string;
        referencedTable: string;
        referencedColumn: string;
      }) => `${f.column}>${f.referencedTable}.${f.referencedColumn}`,
    );
const keys = (body: any) =>
  Object.fromEntries(
    body.discovery.tables.map((t: { name: string; primaryKey: string[] }) => [
      t.name,
      t.primaryKey.join("+"),
    ]),
  );
const pg = (extra: object = {}) => ({
  postgres: {
    host: "db.example.com",
    database: "app",
    user: "ro",
    password: "pw",
    ...extra,
  },
});

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-10-18T12:00:00Z"));
  resetState();
  // Globex: a Free workspace where Ada is a member, and one she is not in.
  db.workspaces.set(GLOBEX, { id: GLOBEX, slug: "globex" });
  db.memberships.push({
    id: "m",
    workspaceId: GLOBEX,
    userId: "usr_ada",
    role: "WORKSPACE_ROLE_ADMIN",
    createdAt: "",
  });
  db.workspaces.set("ws_other", { id: "ws_other", slug: "other" });
});
afterEach(() => vi.useRealTimers());

describe("connector kinds", () => {
  it("offers every kind, the database and file ones only on Foundry Pro", () => {
    // Slack, Notion and Google Workspace are on every plan, as the other
    // apps are.
    // API sources (events) and SharePoint Server are on every plan.
    const kinds = (ws: string) =>
      ok<{ kinds: { kind: string; available: boolean }[] }>(
        call("GET", `${base(ws)}/connector-kinds`),
      ).kinds.map((k) => `${k.kind}:${k.available}`);
    expect(kinds(ACME)).toEqual([
      "stripe:true",
      "workos:true",
      "posthog:true",
      "github:true",
      "linear:true",
      "calcom:true",
      "granola:true",
      "slack:true",
      "notion:true",
      "google:true",
      "databuddy:true",
      "attio:true",
      "postgres:true",
      "mysql:true",
      "s3:true",
      "sqlserver:true",
      "snowflake:true",
      "bigquery:true",
      "clickhouse:true",
      "mongodb:true",
      "oracle:true",
      "redshift:true",
      "databricks:true",
      "sap_hana:true",
      "salesforce:true",
      "atlassian:true",
      "microsoft365:true",
      "powerbi:true",
      "hubspot:true",
      "convex:true",
      "shopify:true",
      "klaviyo:true",
      "meta_ads:true",
      "google_ads:true",
      "microsoft_ads:true",
      "amazon_seller:true",
      "triple_whale:true",
      "paypal:true",
      "mollie:true",
      "sevdesk:true",
      "dealhub:true",
      "apollo:true",
      "rest:true",
      "ebay:true",
      "clay:true",
      "events:true",
      "sharepoint_server:true",
    ]);
    expect(kinds(GLOBEX)).toEqual([
      "stripe:true",
      "workos:true",
      "posthog:true",
      "github:true",
      "linear:true",
      "calcom:true",
      "granola:true",
      "slack:true",
      "notion:true",
      "google:true",
      "databuddy:true",
      "attio:true",
      "postgres:false",
      "mysql:false",
      "s3:false",
      "sqlserver:false",
      "snowflake:false",
      "bigquery:false",
      "clickhouse:false",
      "mongodb:false",
      "oracle:false",
      "redshift:false",
      "databricks:false",
      "sap_hana:false",
      "salesforce:true",
      "atlassian:true",
      "microsoft365:true",
      "powerbi:true",
      "hubspot:true",
      "convex:false",
      "shopify:true",
      "klaviyo:true",
      "meta_ads:true",
      "google_ads:true",
      "microsoft_ads:true",
      "amazon_seller:true",
      "triple_whale:true",
      "paypal:true",
      "mollie:true",
      "sevdesk:true",
      "dealhub:true",
      "apollo:true",
      "rest:false",
      "ebay:true",
      "clay:true",
      "events:true",
      "sharepoint_server:true",
    ]);
    setFoundryPlan(GLOBEX, "FOUNDRY_TIER_PRO");
    expect(kinds(GLOBEX)).toEqual(
      expect.arrayContaining(["mysql:true", "s3:true"]),
    );
    // Max grants what Pro grants.
    setFoundryPlan(GLOBEX, "FOUNDRY_TIER_MAX");
    expect(kinds(GLOBEX)).toEqual(
      expect.arrayContaining(["postgres:true", "mysql:true", "s3:true"]),
    );
    setFoundryPlan(GLOBEX, "FOUNDRY_TIER_FREE");
    expect(kinds(GLOBEX)).toEqual(
      expect.arrayContaining(["mysql:false", "s3:false"]),
    );
  });

  it("gives s3 the role setup of the workspace, unless role access is off", () => {
    const setups = (ws: string) =>
      Object.fromEntries(
        ok<{ kinds: { kind: string; s3?: unknown }[] }>(
          call("GET", `${base(ws)}/connector-kinds`),
        ).kinds.map((k) => [k.kind, k.s3]),
      );
    expect(setups(ACME)).toEqual({
      stripe: undefined,
      workos: undefined,
      posthog: undefined,
      postgres: undefined,
      mysql: undefined,
      sqlserver: undefined,
      snowflake: undefined,
      databricks: undefined,
      bigquery: undefined,
      clickhouse: undefined,
      s3: {
        principalArn:
          "arn:aws:iam::000000000000:role/helix-mock-foundry-connector",
        externalId: "helix-foundry-ws_acme",
      },
      // Redshift's roles trust the same principal, with the same ID.
      redshift: {
        principalArn:
          "arn:aws:iam::000000000000:role/helix-mock-foundry-connector",
        externalId: "helix-foundry-ws_acme",
      },
    });
    // Each workspace has its own external ID.
    expect(setups(GLOBEX).s3).toMatchObject({
      externalId: "helix-foundry-ws_globex",
    });
    Object.assign(config, { s3RoleAccess: false });
    expect(setups(ACME).s3).toBeUndefined();
    expect(setups(ACME).redshift).toBeUndefined();
    // A reset turns it back on.
    resetState();
    expect(setups(ACME).s3).toBeDefined();
  });
});

describe("testing and creating", () => {
  const restConfig = (
    definition: object | string,
    credential = "synthetic-read-key",
  ) => ({
    rest: {
      credential,
      definitionJson:
        typeof definition === "string"
          ? definition
          : JSON.stringify(definition),
    },
  });
  const helpdesk = {
    url: "https://helpdesk.example",
    auth: "bearer",
    root: { name: "tickets", path: "/tickets", key: ["id"] },
    child: { name: "messages", path: "/tickets/{id}/messages", key: ["id"] },
  };

  it("says which part of a REST definition to fix, never what it holds", () => {
    const { root, child } = helpdesk;
    for (const [definition, message] of [
      [
        '{\n  "url": "https://helpdesk.example"\n  "auth": "pasted"\n}',
        "the REST definition is not valid JSON; check line 3",
      ],
      ["", "the REST definition is not valid JSON; check line 1"],
      ["[]", "a REST definition must be an object"],
      [
        { ...helpdesk, root: { ...root, rwos: "data" } },
        'REST definition has an unknown field "rwos"; check its spelling and where it goes',
      ],
      [
        { ...helpdesk, url: "https://helpdesk.example/api" },
        "REST definition field url must be an HTTPS origin without a path, query or credentials",
      ],
      [
        { ...helpdesk, auth: "oauth" },
        "REST definition field auth must be bearer, basic, oauth2 or hmac_sha256",
      ],
      [
        { ...helpdesk, child: { name: "messages", path: child.path } },
        "REST definition field child.key must list one or more different column names",
      ],
      [
        { ...helpdesk, child: { ...child, name: "Tickets" } },
        "REST root and child need different table names, and upper and lower case don't tell them apart",
      ],
      [
        { ...helpdesk, root: { ...root, project: { subject: "subject" } } },
        "REST table tickets must have its key column id in columns or project",
      ],
      [
        { ...helpdesk, request_limit: 1 },
        "REST page budget exhausted before the read finished; raise request_limit (at most 10000) or read less",
      ],
    ] as const)
      expect(
        refusal(
          call("POST", `${base()}/connectors:test`, {
            config: restConfig(definition),
          }),
        ),
      ).toEqual({ status: 400, message });
  });

  it("takes a REST root with {from} alone for a backfill by cursor", () => {
    const test = (window: object, root: object = {}) =>
      call("POST", `${base()}/connectors:test`, {
        config: restConfig({
          ...helpdesk,
          root: { ...helpdesk.root, query: { since: "{from}" }, ...root },
          window: {
            days: 5,
            column: "id",
            backfill_from: "2024-01-01",
            ...window,
          },
        }),
      });
    ok(test({}));
    expect(refusal(test({ completed_days: true })).message).toMatch(
      /^window.completed_days needs a \{to\} or \{through\}/,
    );
    const numbered = { pagination: { page_param: "page" } };
    expect(refusal(test({}, numbered)).message).toMatch(
      /needs cursor or next_link pagination/,
    );
    const query = { since: "{from}", until: "{through}" };
    ok(test({ completed_days: true }, { ...numbered, query }));
  });

  it("refuses a REST source that denies, limits or shows nothing", () => {
    const test = (credential: string, definition: object = helpdesk) =>
      call("POST", `${base()}/connectors:test`, {
        config: restConfig(definition, credential),
      });
    expect(refusal(test("synthetic-bad")).message).toBe(
      "REST source denied access; check the credential and read scope",
    );
    expect(refusal(test("synthetic-limited")).message).toBe(
      "REST source rate limited the read",
    );
    expect(refusal(test("synthetic-empty")).message).toMatch(
      /^REST table tickets came back with no rows; .* or set allow_empty in the definition/,
    );
    ok(test("synthetic-empty", { ...helpdesk, allow_empty: true }));
    ok(
      test("synthetic-empty", {
        ...helpdesk,
        root: { ...helpdesk.root, total_rows: "total" },
      }),
    );
  });

  it("looks for a REST history's rows in its newest 24 parts only", () => {
    const test = (partDays: number, more: object = {}) =>
      call("POST", `${base()}/connectors:test`, {
        config: restConfig(
          {
            ...helpdesk,
            window: {
              days: partDays,
              column: "id",
              completed_days: true,
              history_start: new Date(Date.now() - 50 * 86_400_000)
                .toISOString()
                .slice(0, 10),
            },
            ...more,
          },
          "synthetic-empty",
        ),
      });
    // 25 parts of two days are one more than a test asks for.
    for (const more of [{}, { allow_empty: true }])
      expect(ok<any>(test(2, more)).discovery.warnings).toEqual([
        expect.stringMatching(/^REST table tickets has no rows in the newest/),
      ]);
    expect(refusal(test(3)).message).toMatch(/^REST table tickets came back/);
    expect(ok<any>(test(3, { allow_empty: true })).discovery.warnings).toEqual(
      [],
    );
    expect(refusal(test(2, { request_limit: 24 })).message).toMatch(
      /^REST page budget exhausted/,
    );
  });

  it("syncs REST tables with their columns, and retries one that changed meanwhile", () => {
    const synced = (credential: string) => {
      const c = create(restConfig(helpdesk, credential));
      syncOf(c.id);
      vi.advanceTimersByTime(3000);
      return ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${c.id}`),
      ).connector;
    };
    const good = synced("synthetic-read-key");
    expect(
      good.tables!.map((t) => [
        t.name,
        t.rowCount,
        t.columns!.map((col) => col.name),
      ]),
    ).toEqual([
      ["messages", "1", ["id", "parent_id"]],
      ["tickets", "1", ["id"]],
    ]);
    const changing = synced("synthetic-changing");
    expect(changing.lastSync?.error).toBe(
      "REST table tickets changed while Helix read it (it repeats a row key); Helix will read it again",
    );
    expect(changing.schedule?.pausedReason).toBe("");
  });

  it("keeps a REST credential for its origin and auth, and a window's rows for its definition", () => {
    const edit = (id: string, definition: object, credential = "", more = {}) =>
      call("PATCH", `${base()}/connectors/${id}`, {
        config: { ...restConfig(definition, credential), ...more },
      });
    const { id, config } = create(restConfig(helpdesk));
    // Given back indented, as the backend gives it, to be edited by hand.
    expect(config).toEqual({
      rest: { definitionJson: JSON.stringify(helpdesk, null, 2) },
    });
    for (const moved of [{ url: "https://other.example" }, { auth: "basic" }])
      expect(refusal(edit(id, { ...helpdesk, ...moved })).status).toBe(400);
    expect(
      refusal(
        edit(id, helpdesk, "", { excludedTables: { tables: ["messages"] } }),
      ).message,
    ).toBe("REST chooses its related tables in its definition");
    ok(edit(id, { ...helpdesk, root: { ...helpdesk.root, rows: "data" } }));

    const windowed = {
      ...helpdesk,
      window: { days: 7, column: "day" },
      request_limit: 1000,
    };
    const rolling = create(restConfig(windowed)).id;
    for (const changed of [
      { ...windowed, allow_empty: true, url: "https://other.example" },
      { ...windowed, window: { days: 7, column: "other" } },
      helpdesk,
    ])
      expect(refusal(edit(rolling, changed)).message).toMatch(
        /^a REST definition with a window can change only its request_limit, its allow_empty/,
      );
    ok(
      edit(rolling, {
        ...windowed,
        request_limit: 5000,
        allow_empty: true,
        window: { ...windowed.window, days: 30 },
      }),
    );
  });

  it("discovers projected REST report columns", () => {
    const body = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: {
          rest: {
            credential: "synthetic-read-key",
            definitionJson: JSON.stringify({
              url: "https://analytics.example",
              auth: "bearer",
              root: {
                name: "daily",
                path: "/api/v2/query",
                method: "REPORT_POST",
                rows: "results",
                key: ["day"],
                project: { day: "dimensions.0", visits: "metrics.0" },
                body: { site_id: "site.example" },
              },
            }),
          },
        },
      }),
    );
    expect(
      body.discovery.tables[0].columns.map((col: { name: string }) => col.name),
    ).toEqual(["day", "visits"]);
  });

  it("tests a Stripe key without echoing it", () => {
    const reply = call("POST", `${base()}/connectors:test`, {
      config: { stripe: { apiKey: ` ${stripeKey} ` } },
    });
    const body = ok<any>(reply);
    expect(body.config).toEqual({ stripe: { apiKey: "" } });
    expect(body.discovery.tables).toHaveLength(15);
    expect(body.discovery.unavailable).toEqual([]);
    expect(JSON.stringify(body)).not.toContain(stripeKey);
  });

  it("lists what a restricted key cannot read and drops keys into it", () => {
    const body = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: { stripe: { apiKey: "rk_live_restricted1" } },
      }),
    );
    expect(body.discovery.unavailable).toEqual([
      "disputes",
      "payouts",
      "balance_transactions",
    ]);
    const charges = body.discovery.tables.find(
      (t: { name: string }) => t.name === "charges",
    );
    expect(
      charges.foreignKeys.map((f: { column: string }) => f.column),
    ).toEqual(["customer_id", "invoice_id", "payment_intent_id"]);
  });

  it("refuses malformed settings and rejected credentials with the WFE's messages", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(undefined)).toEqual({
      status: 400,
      message: "config is required",
    });
    expect(test({ stripe: {}, workos: {} }).message).toBe("config is required");
    expect(test({ stripe: { apiKey: "pk_test_1" } }).message).toBe(
      "enter a Stripe secret or restricted key (sk_… or rk_…)",
    );
    expect(test({ stripe: { apiKey: "sk_test_badkey" } })).toEqual({
      status: 400,
      message: "Stripe rejected this key; check it and test again",
    });
    expect(test({ workos: { apiKey: "nope" } }).message).toBe(
      "enter a WorkOS API key (sk_…)",
    );
    expect(test({ workos: { apiKey: "sk_bad_1" } }).message).toBe(
      "WorkOS rejected this key; check it and test again",
    );
    expect(test({ posthog: { apiKey: "x" } }).message).toBe(
      "enter a PostHog personal API key (phx_…)",
    );
    expect(test({ posthog: { apiKey: "phx_bad" } }).message).toBe(
      "PostHog rejected this key; check it and the region, then test again",
    );
    expect(test({ posthog: { apiKey: "phx_1", region: "mars" } }).message).toBe(
      "PostHog region must be us, eu or custom",
    );
    expect(
      test({ posthog: { apiKey: "phx_1", region: "us", host: "https://x" } })
        .message,
    ).toBe("a PostHog host is only used with the custom region");
    for (const host of ["http://ph.example.com", "nonsense", "https://u:p@h"])
      expect(
        test({ posthog: { apiKey: "phx_1", region: "custom", host } }).message,
      ).toBe("enter the HTTPS address of your PostHog, without credentials");
    expect(
      test({ posthog: { apiKey: "phx_1", projectId: "abc" } }).message,
    ).toBe("the PostHog project ID is a number, found in project settings");
    expect(test({ posthog: { apiKey: "phx_1", eventDays: 400 } }).message).toBe(
      "PostHog event days must be between 1 and 365",
    );
    expect(test({ posthog: { apiKey: "phx_multi_1" } }).message).toBe(
      "enter a PostHog project ID: Web (12345), Mobile (67890)",
    );
    const pat = "github_pat_" + "a".repeat(22);
    for (const token of ["", "ghp_short", "glpat_" + "a".repeat(22)])
      expect(test({ github: { token } }).message).toBe(
        "enter a GitHub personal access token (github_pat_… or ghp_…)",
      );
    expect(test({ github: { token: "ghp_bad" + "a".repeat(20) } })).toEqual({
      status: 400,
      message: "GitHub rejected this token; check it and enter it again",
    });
    expect(
      test({ github: { token: pat, repos: ["https://github.com/acme/api"] } })
        .message,
    ).toBe(
      '"https://github.com/acme/api" is not a repository; write it as owner/name',
    );
    expect(
      test({
        github: {
          token: pat,
          repos: Array.from({ length: 101 }, (_, i) => `acme/r${i}`),
        },
      }).message,
    ).toBe("choose at most 100 repositories");
    expect(test({ github: { token: pat, reviewDays: 366 } }).message).toBe(
      "review days must be between 1 and 365",
    );
    expect(test({ github: { token: pat, reviewDays: -1 } }).message).toBe(
      "review days must be between 1 and 365",
    );
    expect(
      test({ github: { token: pat, repos: ["acme/api", "acme/missing"] } })
        .message,
    ).toBe("GitHub has no repository acme/missing that this token can read");
    expect(test({ linear: { apiKey: "lin_oauth_1" } }).message).toBe(
      "enter a Linear personal API key (lin_api_…)",
    );
    expect(test({ linear: { apiKey: "lin_api_bad1" } }).message).toBe(
      "Linear rejected this key; check it and enter it again",
    );
    for (const apiKey of ["", "live_1", "cal-live-1", "cal_live_1 2"])
      expect(test({ calcom: { apiKey } }).message).toBe(
        "enter a Cal.com API key (cal_live_… or cal_…)",
      );
    expect(test({ calcom: { apiKey: "cal_live_bad1" } })).toEqual({
      status: 400,
      message: "Cal.com rejected this key; check it and enter it again",
    });
    for (const apiKey of ["", "grn_", "grn-1", "grn_a 1", "lin_api_1"])
      expect(test({ granola: { apiKey } }).message).toBe(
        "enter a Granola API key (grn_…)",
      );
    expect(test({ granola: { apiKey: "grn_bad1" } })).toEqual({
      status: 400,
      message: "Granola rejected this key; check it and enter it again",
    });
  });

  it("lists what a Cal.com key without teams and a personal Granola key can't read, and drops keys into it", () => {
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));

    const cal = tested({ calcom: { apiKey: " cal_live_1 " } });
    expect(cal.config).toEqual({ calcom: { apiKey: "" } });
    expect(cal.discovery.unavailable).toEqual([]);
    expect(keys(cal)).toEqual({
      users: "user_id",
      teams: "team_id",
      team_memberships: "membership_id",
      event_types: "event_type_id",
      schedules: "schedule_id",
      bookings: "booking_uid",
      booking_attendees: "booking_uid+email",
      booking_hosts: "booking_uid+user_id",
    });
    expect(links(cal, "users")).toEqual([
      "default_schedule_id>schedules.schedule_id",
      "organization_id>teams.team_id",
    ]);
    expect(links(cal, "event_types")).toEqual([
      "owner_id>users.user_id",
      "team_id>teams.team_id",
      "parent_event_type_id>event_types.event_type_id",
      "schedule_id>schedules.schedule_id",
    ]);
    expect(links(cal, "bookings")).toEqual([
      "event_type_id>event_types.event_type_id",
      "rescheduled_from_uid>bookings.booking_uid",
      "rescheduled_to_uid>bookings.booking_uid",
    ]);
    expect(cal.discovery.warnings).toEqual([]);
    const member = tested({ calcom: { apiKey: "cal_live_member1" } });
    expect(member.discovery.warnings).toEqual([
      expect.stringContaining("not an admin of its Cal.com teams"),
    ]);
    const solo = tested({ calcom: { apiKey: "cal_live_solo1" } });
    expect(solo.discovery.unavailable).toEqual(["teams", "team_memberships"]);
    expect(links(solo, "users")).toEqual([
      "default_schedule_id>schedules.schedule_id",
    ]);
    expect(links(solo, "event_types")).toEqual([
      "owner_id>users.user_id",
      "parent_event_type_id>event_types.event_type_id",
      "schedule_id>schedules.schedule_id",
    ]);

    // Granola's keys may hold hyphens, as the WFE's check allows.
    const notes = tested({ granola: { apiKey: "grn_a-1" } });
    expect(notes.config).toEqual({
      granola: { apiKey: "", transcripts: false },
    });
    expect(notes.discovery.unavailable).toEqual([]);
    expect(keys(notes)).toEqual({
      notes: "note_id",
      note_attendees: "note_id+email",
      note_folders: "note_id+folder_id",
      folders: "folder_id",
      spaces: "space_id",
    });
    expect(links(notes, "folders")).toEqual([
      "parent_folder_id>folders.folder_id",
      "space_id>spaces.space_id",
    ]);
    expect(links(notes, "note_folders")).toEqual([
      "note_id>notes.note_id",
      "folder_id>folders.folder_id",
    ]);
    const personal = tested({ granola: { apiKey: "grn_personal1" } });
    expect(personal.discovery.unavailable).toEqual(["spaces"]);
    expect(links(personal, "folders")).toEqual([
      "parent_folder_id>folders.folder_id",
    ]);
  });

  it("reads GitHub's repositories once each, its default review days and what the token can't read", () => {
    const tested = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: {
          github: {
            token: "ghp_nopr" + "a".repeat(20),
            repos: [" acme/api ", "ACME/API", "acme/web"],
          },
        },
      }),
    );
    expect(tested.config).toEqual({
      github: { token: "", repos: ["acme/api", "acme/web"], reviewDays: 90 },
    });
    expect(tested.discovery.unavailable).toEqual([
      "pull_requests",
      "pull_request_reviews",
    ]);
    // A link to an unreadable table is left out.
    expect(
      tested.discovery.tables
        .find((t: { name: string }) => t.name === "issue_comments")
        .foreignKeys.map((f: { referencedTable: string }) => f.referencedTable),
    ).toEqual(["issues", "repositories", "users"]);
    const full = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: { github: { token: "github_pat_" + "b".repeat(22) } },
      }),
    );
    expect(full.config.github.repos).toEqual([]);
    expect(full.discovery.unavailable).toEqual([]);
    expect(
      full.discovery.tables
        .find((t: { name: string }) => t.name === "pull_requests")
        .foreignKeys.map(
          (f: { column: string; referencedTable: string }) =>
            `${f.column}>${f.referencedTable}`,
        ),
    ).toEqual([
      "issue_key>issues",
      "repository_id>repositories",
      "milestone_id>milestones",
      "user_id>users",
    ]);
  });

  it("checks Databuddy's settings, lists its tables and what a key without website permission can't read", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    for (const apiKey of ["", "sk_live_1", "dbdy_ x"])
      expect(test({ databuddy: { apiKey } }).message).toBe(
        "enter a Databuddy API key (dbdy_…)",
      );
    for (const historyDays of [-1, 366])
      expect(test({ databuddy: { apiKey: "dbdy_1", historyDays } })).toEqual({
        status: 400,
        message: "keep 1 to 365 days of history",
      });
    expect(
      test({ databuddy: { apiKey: "dbdy_1", websiteIds: [" "] } }).message,
    ).toBe("a website id is empty");
    expect(test({ databuddy: { apiKey: "dbdy_bad1" } })).toEqual({
      status: 400,
      message: "Databuddy rejected this key; check it and enter it again",
    });
    expect(
      test({ databuddy: { apiKey: "dbdy_1", websiteIds: ["web_gone"] } }),
    ).toEqual({
      status: 400,
      message:
        "this Databuddy key cannot read the website web_gone; choose another or give the key access to it",
    });

    const all = tested({
      databuddy: { apiKey: " dbdy_1 ", websiteIds: ["web_acme", " web_acme"] },
    });
    expect(all.config).toEqual({
      databuddy: { apiKey: "", websiteIds: ["web_acme"], historyDays: 90 },
    });
    expect(all.discovery.unavailable).toEqual([]);
    expect(keys(all)).toEqual({
      websites: "website_id",
      daily_metrics: "website_id+date",
      pages: "website_id+path",
      referrers: "website_id+referrer",
      custom_events: "website_id+event_name",
      custom_events_daily: "website_id+event_name+date",
      custom_event_occurrences: "website_id+event_id",
      sessions: "website_id+session_id",
      profiles: "website_id+visitor_id",
    });
    expect(links(all, "sessions")).toEqual(["website_id>websites.website_id"]);
    expect(links(all, "pages")).toEqual(["website_id>websites.website_id"]);
    const limited = tested({ databuddy: { apiKey: "dbdy_nocustom1" } });
    expect(limited.discovery.unavailable).toEqual([
      "custom_events: Website permission required",
      "custom_events_daily: Website permission required",
      "custom_event_occurrences: Website permission required",
      "profiles: Website permission required",
    ]);
    expect(links(limited, "sessions")).toEqual([
      "website_id>websites.website_id",
    ]);

    const key = "dbdy_" + "a".repeat(24) + "4f2a";
    const c = create({ databuddy: { apiKey: key, historyDays: 30 } });
    expect(c.secretHint).toBe("dbdy…4f2a");
    expect(c.config).toEqual({
      databuddy: { apiKey: "", websiteIds: [], historyDays: 30 },
    });
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).toEqual([
      "custom_event_occurrences",
      "custom_events",
      "custom_events_daily",
      "daily_metrics",
      "pages",
      "profiles",
      "referrers",
      "sessions",
      "websites",
    ]);
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(key);
  });

  it("checks a Salesforce org's settings, lists its objects and what a minimal Run As user can't read", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const secret = "0123456789abcdef".repeat(3) + "CDEF";
    const org = (extra: object = {}) => ({
      salesforce: {
        myDomain: "https://acme.my.salesforce.com",
        consumerKey: "3MVG9key",
        consumerSecret: secret,
        ...extra,
      },
    });
    const domain =
      "enter the org's My Domain URL, such as https://acme.my.salesforce.com";
    for (const myDomain of [
      "http://acme.my.salesforce.com",
      "https://acme.my.salesforce.com/lightning",
      "https://acme.my.salesforce.com:8443",
      "https://-acme.my.salesforce.com",
      "https://my.salesforce.com",
    ])
      expect(test(org({ myDomain })).message, myDomain).toBe(
        myDomain === "https://my.salesforce.com"
          ? "enter the org's My Domain URL, which ends in .my.salesforce.com (Setup › My Domain), not its lightning.force.com address"
          : domain,
      );
    expect(test(org({ myDomain: "acme.lightning.force.com" })).message).toBe(
      "enter the org's My Domain URL, which ends in .my.salesforce.com (Setup › My Domain), not its lightning.force.com address",
    );
    for (const consumerKey of ["", "3MVG9 key", "k".repeat(256)])
      expect(test(org({ consumerKey })).message).toBe(
        "enter the External Client App's consumer key",
      );
    for (const consumerSecret of [" ", "s3 cret"])
      expect(test(org({ consumerSecret })).message).toBe(
        "enter the External Client App's consumer secret",
      );
    expect(test(org({ consumerSecret: "badsecret" }))).toEqual({
      status: 400,
      message:
        "Salesforce rejected the consumer key or secret (invalid client credentials); copy both from the External Client App again",
    });
    expect(test(org({ consumerKey: "3MVG9norunas" })).message).toContain(
      "choose its Run As user",
    );
    expect(test(org({ consumerSecret: "limit" + secret })).message).toBe(
      "this Salesforce org has used 13500 of its 15000 API requests of the last 24 hours; Helix leaves the last 10% to your other integrations and will retry",
    );

    const all = tested(
      org({ myDomain: " Acme--UAT.sandbox.my.salesforce.com/ " }),
    );
    expect(all.config).toEqual({
      salesforce: {
        myDomain: "https://acme--uat.sandbox.my.salesforce.com",
        consumerKey: "3MVG9key",
        consumerSecret: "",
      },
    });
    expect(all.discovery.unavailable).toEqual([
      "Quote: the org doesn't have this object, or the Run As user may not read it; give the user Read access to it in a permission set",
    ]);
    expect(Object.keys(keys(all))).toHaveLength(20);
    expect(new Set(Object.values(keys(all)))).toEqual(new Set(["Id"]));
    expect(links(all, "Contact")).toEqual(["AccountId>Account.Id"]);
    expect(links(all, "Task")).toEqual([]);
    const account = all.discovery.tables[0];
    expect(account.estimatedRows).toBe("412");
    expect(
      account.columns.find(
        (c: { name: string }) => c.name === "BillingAddress",
      ),
    ).toEqual({ name: "BillingAddress", type: "object", nullable: true });
    expect(JSON.parse(account.preview[0]).Name).toBe("Acme Corp");

    const minimal = tested(org({ consumerSecret: "minimal" + secret }));
    expect(
      minimal.discovery.tables.map((t: { name: string }) => t.name),
    ).toEqual(["Account", "Contact", "Lead"]);
    expect(minimal.discovery.unavailable).toHaveLength(18);
    // Its owner is a user the Run As user can't read: no foreign key.
    expect(links(minimal, "Account")).toEqual([]);

    const c = create(org());
    expect(c.secretHint).toBe("…CDEF");
    expect(c.config).toEqual({
      salesforce: {
        myDomain: "https://acme.my.salesforce.com",
        consumerKey: "3MVG9key",
        consumerSecret: "",
      },
    });
    // A blank secret keeps the stored one for the same org and app only.
    const edit = (extra: object) =>
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: org({ consumerSecret: "", ...extra }),
      });
    for (const moved of [
      { myDomain: "https://other.my.salesforce.com" },
      { consumerKey: "3MVG9other" },
    ])
      expect(refusal(edit(moved))).toEqual({
        status: 400,
        message:
          "these settings connect to a different server; enter the credential again",
      });
    expect(ok<any>(edit({})).connector.secretHint).toBe("…CDEF");
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).toContain("Invoice__c");
    expect(read.tables).toHaveLength(20);
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(secret);
  });

  it("checks an Atlassian site, account and token, and says what the account can't read", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const token = (word = "") => "ATATT3x" + word + "-token-4f2a";
    const atlassian = (extra: object = {}) => ({
      atlassian: {
        siteUrl: "acme",
        email: "ada@acme.com",
        apiToken: token(),
        jira: true,
        confluence: true,
        ...extra,
      },
    });
    for (const [extra, message] of [
      [
        { apiToken: "short" },
        "enter an Atlassian API token, made at id.atlassian.com › Security › API tokens",
      ],
      [
        { siteUrl: "http://acme.atlassian.net" },
        "enter your Atlassian Cloud site, such as https://acme.atlassian.net",
      ],
      [
        { siteUrl: "https://acme.example.com" },
        "enter your Atlassian Cloud site, such as https://acme.atlassian.net: Foundry reads Cloud sites only",
      ],
      [
        { email: "ada" },
        "enter the email of the Atlassian account the API token belongs to",
      ],
      [{ jira: false, confluence: false }, "turn on Jira, Confluence or both"],
      [{ jira: false, projectKeys: ["ENG"] }, "project keys need Jira on"],
      [
        { confluence: false, spaceKeys: ["DOCS"] },
        "space keys need Confluence on",
      ],
      [{ projectKeys: ["1ENG"] }, '"1ENG" is not a Jira project key'],
      [{ spaceKeys: ["my space"] }, '"my space" is not a Confluence space key'],
    ] as const)
      expect(test(atlassian(extra))).toEqual({ status: 400, message });
    expect(test(atlassian({ apiToken: token("bad") }))).toEqual({
      status: 400,
      message:
        "Atlassian rejected this email and API token for https://acme.atlassian.net; check both and enter the token again",
    });
    expect(test(atlassian({ apiToken: token("nojira-noconfluence") }))).toEqual(
      {
        status: 400,
        message:
          "this account can read neither Jira nor Confluence on https://acme.atlassian.net; check its product access and test again",
      },
    );

    const all = tested(atlassian({ projectKeys: [" eng", "OPS", "ENG"] }));
    expect(all.config).toEqual({
      atlassian: {
        siteUrl: "https://acme.atlassian.net",
        email: "ada@acme.com",
        apiToken: "",
        jira: true,
        confluence: true,
        projectKeys: ["ENG", "OPS"],
        spaceKeys: [],
      },
    });
    expect(all.discovery.unavailable).toEqual([]);
    expect(keys(all)).toEqual({
      projects: "project_id",
      issues: "issue_id",
      issue_comments: "comment_id",
      issue_links: "link_id",
      users: "account_id",
      spaces: "space_id",
      pages: "page_id",
    });
    expect(links(all, "pages")).toEqual([
      "space_id>spaces.space_id",
      "parent_id>pages.page_id",
      "author_id>users.account_id",
      "owner_id>users.account_id",
    ]);
    const limited = tested(
      atlassian({
        apiToken: token("nousers-noconfluence"),
        projectKeys: ["ENG", "WEB"],
        spaceKeys: ["HR"],
      }),
    );
    expect(limited.discovery.unavailable).toEqual([
      "Jira project WEB: the account can't browse it, or no project has this key",
      "users: give the account the Browse users and groups global permission",
      "spaces: this account has no access to Confluence on this site",
      "pages: this account has no access to Confluence on this site",
    ]);
    expect(Object.keys(keys(limited))).toEqual([
      "projects",
      "issues",
      "issue_comments",
      "issue_links",
    ]);
    const missingSpace = tested(
      atlassian({ jira: false, spaceKeys: ["DOCS", "OLD"] }),
    );
    expect(missingSpace.discovery.unavailable).toEqual([
      "Confluence space OLD: the account can't view it, or no space has this key",
    ]);
    expect(Object.keys(keys(missingSpace))).toEqual(["spaces", "pages"]);
    // Without Jira's users, pages link no account.
    expect(links(missingSpace, "pages")).toEqual([
      "space_id>spaces.space_id",
      "parent_id>pages.page_id",
    ]);

    const c = create(atlassian({ spaceKeys: ["DOCS"] }));
    expect(c.secretHint).toBe("…4f2a");
    expect(JSON.stringify(c)).not.toContain(token());
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).toEqual([
      "issue_comments",
      "issue_links",
      "issues",
      "pages",
      "projects",
      "spaces",
      "users",
    ]);
    expect(read.tables!.find((t) => t.name === "issues")!.rowCount).toBe(
      String(137 * 3),
    );
  });

  it("checks an Attio token, lists its tables and says which scopes a token lacks", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const token = (word = "") => word + "k".repeat(60 - word.length) + "4f2a";
    // 64 characters, without spaces or control characters, after trimming.
    for (const apiKey of [
      "",
      "k".repeat(63),
      "k".repeat(65),
      "k".repeat(31) + " " + "k".repeat(32),
      "k".repeat(63) + "\u0007",
    ])
      expect(test({ attio: { apiKey } })).toEqual({
        status: 400,
        message: "enter an Attio access token (64 characters)",
      });
    expect(test({ attio: { apiKey: token("bad") } })).toEqual({
      status: 400,
      message: "Attio rejected this token; check it and enter it again",
    });

    const all = tested({ attio: { apiKey: ` ${token()}\n` } });
    expect(all.config).toEqual({ attio: { apiKey: "" } });
    expect(all.discovery.unavailable).toEqual([]);
    expect(keys(all)).toEqual({
      workspace_members: "workspace_member_id",
      objects: "object_id",
      people: "record_id",
      companies: "record_id",
      deals: "record_id",
      lists: "list_id",
      list_sales_pipeline: "entry_id",
      notes: "note_id",
      tasks: "task_id",
      task_assignees: "task_id+assignee_type+assignee_id",
      task_records: "task_id+target_object+target_record_id",
    });
    expect(links(all, "task_assignees")).toEqual(["task_id>tasks.task_id"]);
    expect(links(all, "task_records")).toEqual(["task_id>tasks.task_id"]);
    // Record references are polymorphic: nothing else links.
    expect(links(all, "notes")).toEqual([]);
    expect(links(all, "deals")).toEqual([]);
    // An object's table: the record's id, time and page, then its
    // attributes flattened as attio.go flattens them, a multiselect's
    // array never null.
    const table = (name: string) =>
      all.discovery.tables.find((t: { name: string }) => t.name === name);
    const typed = (name: string) =>
      table(name).columns.map(
        (c: { name: string; type: string; nullable?: boolean }) =>
          `${c.name}:${c.type}${c.nullable ? "?" : ""}`,
      );
    expect(typed("people")).toEqual([
      "record_id:string",
      "created_at:string?",
      "web_url:string?",
      "name:string?",
      "name_first_name:string?",
      "name_last_name:string?",
      "email_addresses:array",
      "job_title:string?",
      "company:string?",
      "company_object:string?",
      "primary_location:object?",
      "last_interaction:string?",
      "last_interaction_type:string?",
      "created_by:string?",
    ]);
    expect(typed("companies")).toEqual(
      expect.arrayContaining([
        "domains:array",
        "categories:array",
        "team:array",
      ]),
    );
    expect(typed("deals")).toContain("associated_people:array");
    // A note may be on no record.
    expect(typed("notes").slice(0, 3)).toEqual([
      "note_id:string",
      "parent_object:string?",
      "parent_record_id:string?",
    ]);
    // Each object's and list's table shows its first rows, every value in
    // a column of its own.
    for (const name of [
      "people",
      "companies",
      "deals",
      "list_sales_pipeline",
    ]) {
      const t = table(name);
      expect(t.preview).toHaveLength(5);
      const columns = t.columns.map((c: { name: string }) => c.name);
      for (const row of t.preview.map((r: string) => JSON.parse(r)))
        expect(Object.keys(row)).toEqual(columns);
    }
    const [deal] = table("deals").preview.map((r: string) => JSON.parse(r));
    expect(deal).toMatchObject({
      name: "Globex renewal",
      stage: "Won",
      value: 48000,
      value_currency: "USD",
      associated_company_object: "companies",
    });
    expect(deal.web_url).toBe(
      `https://app.attio.com/acme/deal/${deal.record_id}`,
    );
    const [person] = table("people").preview.map((r: string) => JSON.parse(r));
    expect(person).toMatchObject({
      name: "Grace Hopper",
      name_first_name: "Grace",
      name_last_name: "Hopper",
      email_addresses: ["grace@globex.example.com"],
      primary_location: { locality: "London", country_code: "GB" },
      last_interaction_type: "email",
    });
    for (const name of ["workspace_members", "notes", "tasks"])
      expect(table(name).preview).toEqual([]);

    const limited = tested({ attio: { apiKey: token("noscope") } });
    expect(limited.discovery.unavailable).toEqual([
      "notes: the token lacks the note:read scope",
      "tasks: the token lacks the task:read scope",
      "task_assignees: the token lacks the task:read scope",
      "task_records: the token lacks the task:read scope",
    ]);
    expect(Object.keys(keys(limited))).toEqual([
      "workspace_members",
      "objects",
      "people",
      "companies",
      "deals",
      "lists",
      "list_sales_pipeline",
    ]);

    const key = token();
    const c = create({ attio: { apiKey: key } });
    expect(c.secretHint).toBe("…4f2a");
    expect(c.config).toEqual({ attio: { apiKey: "" } });
    const scoped = create({ attio: { apiKey: token("noscope") } });
    for (const s of [c, scoped]) syncOf(s.id);
    vi.advanceTimersByTime(3000);
    const read = (id: string) =>
      ok<{ connector: Connector }>(call("GET", `${base()}/connectors/${id}`))
        .connector;
    expect(read(c.id).tables!.map((t) => t.name)).toEqual([
      "companies",
      "deals",
      "list_sales_pipeline",
      "lists",
      "notes",
      "objects",
      "people",
      "task_assignees",
      "task_records",
      "tasks",
      "workspace_members",
    ]);
    expect(read(c.id).tables!.find((t) => t.name === "deals")).toMatchObject({
      rowCount: "64",
      primaryKey: ["record_id"],
    });
    expect(read(scoped.id).tables!.map((t) => t.name)).not.toContain("notes");
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(key);
  });

  it("checks a HubSpot token, lists its objects, owners, pipelines and associations, and says which scopes a token lacks", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // pat-, a region, then 36 characters (built here, never written whole).
    const token = (word = "") =>
      ["pat", "na1", word + "k".repeat(32 - word.length) + "4f2a"].join("-");
    for (const apiKey of [
      "",
      "k".repeat(64),
      token().slice(0, -1),
      token().replace("na1", "nax"),
      token() + "k",
    ])
      expect(test({ hubspot: { apiKey } })).toEqual({
        status: 400,
        message:
          "enter a HubSpot service key or private app access token (pat-…)",
      });
    expect(test({ hubspot: { apiKey: token("bad") } })).toEqual({
      status: 400,
      message: "HubSpot rejected this token; check it and enter it again",
    });

    const all = tested({ hubspot: { apiKey: ` ${token()}\n` } });
    expect(all.config).toEqual({ hubspot: { apiKey: "" } });
    expect(all.discovery.unavailable).toEqual([]);
    expect(keys(all)).toMatchObject({
      contacts: "id",
      companies: "id",
      deals: "id",
      tickets: "id",
      tasks: "id",
      notes: "id",
      emails: "id",
      calls: "id",
      meetings: "id",
      products: "id",
      line_items: "id",
      quotes: "id",
      subscriptions: "id",
      owners: "id",
      pipelines: "object_type+pipeline_id",
      pipeline_stages: "object_type+pipeline_id+stage_id",
      contact_companies: "contact_id+company_id+category+type_id",
      company_companies: "company_id+associated_company_id+category+type_id",
      note_deals: "note_id+deal_id+category+type_id",
    });
    expect(links(all, "contacts")).toEqual(["hubspot_owner_id>owners.id"]);
    expect(links(all, "line_items")).toEqual(["hs_product_id>products.id"]);
    expect(links(all, "deal_contacts")).toEqual([
      "deal_id>deals.id",
      "contact_id>contacts.id",
    ]);

    const limited = tested({ hubspot: { apiKey: token("noscope") } });
    expect(limited.discovery.unavailable).toEqual(
      expect.arrayContaining([
        "tickets: the token lacks the crm.objects.tickets.read scope",
        "emails: the token lacks the sales-email-read scope",
        "custom objects: the token lacks the crm.schemas.custom.read scope, or the account's plan has no custom objects",
        "ticket_contacts: the tickets table can't be read: the token lacks the crm.objects.tickets.read scope",
        "email_deals: the emails table can't be read: the token lacks the sales-email-read scope",
      ]),
    );
    const readable = Object.keys(keys(limited));
    for (const name of [
      "tickets",
      "emails",
      "subscriptions",
      "subscription_companies",
      "note_tickets",
    ])
      expect(readable).not.toContain(name);
    expect(readable).toEqual(
      expect.arrayContaining(["contacts", "pipelines", "note_contacts"]),
    );

    const key = token();
    const c = create({ hubspot: { apiKey: key } });
    expect(c.secretHint).toBe("…4f2a");
    expect(c.config).toEqual({ hubspot: { apiKey: "" } });
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.find((t) => t.name === "deals")).toMatchObject({
      rowCount: "85",
      primaryKey: ["id"],
    });
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(key);
  });

  it("checks Klaviyo's key and settings, fills Placed Order and says which tables wait for what", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // Built here, so no scanner takes the fixture for a real key.
    const key = (word = "") => "pk_" + word + "a".repeat(20) + "4f2a";
    for (const apiKey of ["", "sk_" + "a".repeat(20), "pk_short", "pk_a b"])
      expect(test({ klaviyo: { apiKey } }).message).toBe(
        "enter a Klaviyo private API key (pk_…)",
      );
    const tomorrow = new Date(Date.now() + 86_400_000)
      .toISOString()
      .slice(0, 10);
    for (const historyStart of [
      "2011-12-31",
      "June 2022",
      "2022-02-30",
      tomorrow,
    ])
      expect(test({ klaviyo: { apiKey: key(), historyStart } })).toEqual({
        status: 400,
        message:
          "the history start must be a date from 2012-01-01 to today, like 2022-06-01",
      });
    expect(
      test({ klaviyo: { apiKey: key(), eventMetricIds: ["a b"] } }).message,
    ).toBe('"a b" is not a Klaviyo metric id');
    expect(
      test({ klaviyo: { apiKey: key(), segmentIds: ["x/y"] } }).message,
    ).toBe('"x/y" is not a Klaviyo segment id');
    expect(
      test({
        klaviyo: {
          apiKey: key(),
          segmentIds: Array.from({ length: 101 }, (_, i) => `S${i}`),
        },
      }).message,
    ).toBe("choose at most 100 segments");
    expect(test({ klaviyo: { apiKey: key("bad") } })).toEqual({
      status: 400,
      message:
        "Klaviyo rejected this private API key; check it and enter it again",
    });
    expect(
      test({ klaviyo: { apiKey: key(), eventMetricIds: ["NOPE"] } }).message,
    ).toBe("Klaviyo has no metric NOPE; choose metrics this account has");
    expect(
      test({ klaviyo: { apiKey: key(), segmentIds: ["NOPE"] } }).message,
    ).toBe("Klaviyo has no segment NOPE; choose segments this account has");

    const all = tested({
      klaviyo: {
        apiKey: ` ${key()}\n`,
        historyStart: "2022-06-01",
        segmentIds: ["Xv7PqL", " Hn2TzM", "Xv7PqL"],
      },
    });
    expect(all.config).toEqual({
      klaviyo: {
        apiKey: "",
        historyStart: "2022-06-01",
        eventMetricIds: ["UZf8Rk"],
        segmentIds: ["Hn2TzM", "Xv7PqL"],
        conversionMetricId: "UZf8Rk",
        predictiveAnalytics: false,
      },
    });
    expect(all.discovery.unavailable).toEqual([]);
    expect(keys(all)).toMatchObject({
      profiles: "id",
      list_members: "list_id+profile_id",
      campaign_message_stats: "campaign_message_id+send_channel",
      flow_message_daily: "flow_message_id+send_channel+date",
      flow_message_monthly: "flow_message_id+send_channel+month",
      metric_daily: "metric_id+date",
      metric_channel_daily: "metric_id+date+channel",
      metric_message_monthly: "metric_id+message_id+month",
      coupons: "id",
      coupon_codes: "id",
      templates: "id",
      forms: "id",
      form_versions: "id",
      form_daily: "date+form_id+form_version_id",
      custom_metrics: "id",
      mapped_metrics: "id",
      tracking_settings: "id",
    });
    for (const table of ["campaign_variations", "flow_messages"])
      expect(links(all, table)).not.toContain("template_id>templates.id");
    expect(
      tested({ klaviyo: { apiKey: key("notemplates") } }).discovery.unavailable,
    ).toContain(
      "templates: the key lacks Read access to Templates (templates:read)",
    );
    expect(links(all, "coupon_codes")).toEqual([
      "coupon_id>coupons.id",
      "profile_id>profiles.id",
    ]);
    expect(links(all, "events")).toEqual([
      "metric_id>metrics.id",
      "profile_id>profiles.id",
      "attributed_campaign_id>campaign_messages.id",
      "attributed_flow_message_id>flow_messages.id",
    ]);
    expect(
      tested({ klaviyo: { apiKey: key("noprofiles") } }).discovery.unavailable,
    ).toEqual([
      "profiles: the key lacks Read access to Profiles (profiles:read)",
      "list_members: the key lacks Read access to Profiles (profiles:read)",
      "segment_members: the key lacks Read access to Profiles (profiles:read)",
    ]);
    const unordered = tested({ klaviyo: { apiKey: key("noorders") } });
    expect(unordered.discovery.unavailable).toEqual([
      "segment_members: choose the segments whose members to read in the connection's settings",
      "campaign_message_stats: this account has no Placed Order metric; choose a conversion metric in the connection's settings",
      "flow_message_daily: this account has no Placed Order metric; choose a conversion metric in the connection's settings",
      "flow_message_monthly: this account has no Placed Order metric; choose a conversion metric in the connection's settings",
      "events: this account has no Placed Order metric; choose the metrics whose events to read in the connection's settings",
      "metric_channel_daily: this account has no Placed Order metric; choose the metrics whose events to read in the connection's settings",
    ]);
    expect(unordered.config.klaviyo.eventMetricIds).toEqual([]);

    const back = new Date();
    back.setUTCFullYear(back.getUTCFullYear() - 2);
    const c = create({ klaviyo: { apiKey: key(), predictiveAnalytics: true } });
    expect(c.secretHint).toBe("pk…4f2a");
    expect(c.config).toEqual({
      klaviyo: {
        apiKey: "",
        historyStart: back.toISOString().slice(0, 10),
        eventMetricIds: ["UZf8Rk"],
        segmentIds: [],
        conversionMetricId: "UZf8Rk",
        predictiveAnalytics: true,
      },
    });
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).not.toContain("segment_members");
    expect(read.tables!.map((t) => t.name)).toContain("campaign_message_stats");
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(key());
  });

  it("checks a Triple Whale key and shop as the backend does, and lists its two tables", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const tw = (extra: object = {}) => ({
      tripleWhale: {
        apiKey: "tw-test-key-a1b2",
        shopId: "example.myshopify.com",
        currency: "USD",
        timezone: "America/New_York",
        ...extra,
      },
    });
    for (const [extra, message] of [
      [{ apiKey: "" }, "enter a Triple Whale API key"],
      [{ apiKey: "two words" }, "enter a Triple Whale API key"],
      [
        { shopId: "not a shop" },
        "enter the shop ID as Triple Whale's address shows it after shop-id=, such as example.myshopify.com",
      ],
      [
        { currency: "usd" },
        "enter the reporting currency as a three-letter uppercase code, such as USD",
      ],
      [
        { timezone: "Mars/Base" },
        "enter the shop's IANA time zone (for example America/New_York)",
      ],
      ...["1999-12-31", "2999-01-01", "2025-02-30", "last year"].map(
        (historyStart) => [
          { historyStart },
          "enter a Triple Whale history start between 2000-01-01 and today (YYYY-MM-DD)",
        ],
      ),
      [
        { apiKey: "tw-bad-key" },
        "Triple Whale rejected the API key; check that it hasn't expired (keys last 90 days unless made otherwise) or been revoked under Data › APIs, and enter a current one",
      ],
      [
        { apiKey: "tw-limited-key" },
        "Triple Whale is limiting this account's requests; Helix will retry when the limit lifts",
      ],
      [
        { shopId: "refused.myshopify.com" },
        'Triple Whale refused the shop ID "refused.myshopify.com"; copy it from Triple Whale\'s address, after shop-id=, such as example.myshopify.com',
      ],
      [
        { shopId: "missing.myshopify.com" },
        expect.stringMatching(
          /^Triple Whale failed its daily_spend report for \d{4}-\d{2}-\d{2} \(HTTP 500\); check that the shop ID "missing\.myshopify\.com" is a store this API key's account has connected, else Helix will retry$/,
        ),
      ],
    ] as [object, unknown][])
      expect(test(tw(extra)), JSON.stringify(extra)).toEqual({
        status: 400,
        message,
      });

    const found = tested(tw({ shopId: " example.myshopify.com " }));
    expect(found.config.tripleWhale).toMatchObject({
      apiKey: "",
      shopId: "example.myshopify.com",
      currency: "USD",
      timezone: "America/New_York",
      historyStart: expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/),
    });
    expect(keys(found)).toEqual({
      daily_spend: "shop_id+account_id+channel+day",
      order_attribution: "shop_id+day+order_id+model+touch_key",
    });
    expect(
      found.discovery.tables.map(
        (t: { estimatedRows: string }) => t.estimatedRows,
      ),
    ).toEqual(["1460", "9840"]);

    // Campaigns are a choice, kept, and add their two tables, uncounted.
    const campaigns = tested(tw({ campaigns: true }));
    expect(found.config.tripleWhale.campaigns).toBeUndefined();
    expect(campaigns.config.tripleWhale.campaigns).toBe(true);
    expect(keys(campaigns)).toMatchObject({
      campaign_daily: "shop_id+day+channel+account_id+campaign_id",
      campaign_days: "shop_id+day",
    });
    expect(
      campaigns.discovery.tables.map(
        (t: { estimatedRows?: string }) => t.estimatedRows,
      ),
    ).toEqual(["1460", "9840", undefined, undefined]);

    const finance = tested(
      tw({ orderCosts: true, adBids: true, reports: true }),
    );
    expect(finance.config.tripleWhale).toMatchObject({
      orderCosts: true,
      adBids: true,
      reports: true,
    });
    expect(keys(finance)).toMatchObject({
      order_costs: "shop_id+order_id",
      ad_bids: "shop_id+account_id+channel+day+adset_id+ad_id",
      keywords: "shop_id+day+channel+account_id+adset_id+keyword_id",
    });

    const made = create(tw(), "Example (Triple Whale)");
    expect(made.secretHint).toBe("…a1b2");
    syncOf(made.id);
    vi.advanceTimersByTime(3000);
    const { connector: synced } = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${made.id}`),
    );
    // The columns are the backend's (triple_whale.go's Discover).
    const source = readFileSync(
        "backend/data/connector/triple_whale.go",
        "utf8",
      ),
      discover = source.slice(
        source.indexOf("func (k *tripleWhaleKind) Discover"),
        source.indexOf("type tripleWhalePreview struct"),
      ),
      touches = source
        .slice(source.indexOf("var tripleWhaleTouchFields"))
        .split("\n")[0]!,
      names = (text: string) =>
        [...text.matchAll(/"([a-z_]+)"/g)].map((m) => m[1]!);
    const columns = synced.tables!.map((t) => t.columns!.map((c) => c.name));
    for (const [i, table] of discover
      .split('{Name: "')
      .filter((t) => /^(daily_spend|order_attribution)"/.test(t))
      .entries())
      for (const key of names(table.slice(table.indexOf("PrimaryKey"))))
        if (key !== "string") expect(columns[i]).toContain(key);
    expect(columns[1]).toEqual(expect.arrayContaining(names(touches)));
    for (const column of discover.matchAll(/\{Name: "([a-z_]+)", Type/g))
      expect(columns.flat()).toContain(column[1]);
    expect(columns.flat()).not.toContain("weight");
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain("tw-test-key-a1b2");
  });

  it("reads a PayPal app's tables with the connector's columns, and refuses as it does", () => {
    const paypal = (clientSecret: string) => ({
      paypal: {
        clientId: "synthetic-client",
        clientSecret,
        startDate: new Date(Date.now() - 86400_000)
          .toISOString()
          .replace(/\.\d+Z$/, "Z"),
      },
    });
    expect(
      refusal(
        call("POST", `${base()}/connectors:test`, { config: paypal("bad") }),
      ),
    ).toEqual({
      status: 400,
      message: "check the PayPal app client ID and secret",
    });
    const { id } = create(paypal("synthetic-secret"), "PayPal");
    syncOf(id);
    vi.advanceTimersByTime(3000);
    const synced = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${id}`),
    ).connector;
    // Every column the backend's tables declare, and no other.
    const source = ["paypal.go", "paypal_reporting.go", "paypal_fields.go"]
      .map((file) => readFileSync(`backend/data/connector/${file}`, "utf8"))
      .join("\n");
    const declared = [...source.matchAll(/\{Name: "([a-z_]+)", Type/g)].map(
      (m) => m[1]!,
    );
    // Columns paypal_fields.go builds from its Go lists.
    const quoted = (text: string) =>
      [...text.matchAll(/"([a-z_]+)"/g)].map((m) => m[1]!);
    const goList = (name: string) =>
      quoted(
        source.match(
          new RegExp(`var ${name} = \\[\\]string\\{([^}]*)\\}`),
        )![1]!,
      );
    const bare = quoted(
      source.match(/func paypalMoneyColumns[\s\S]*?case ([^:]+):/)![1]!,
    );
    declared.push(
      ...goList("paypalTransactionStrings"),
      ...goList("paypalTransactionMoney").flatMap((name) => [
        bare.includes(name) ? name : `${name}_amount`,
        `${name}_currency_code`,
      ]),
      ...goList("paypalDisputeLists"),
      ...goList("paypalDisputeObjects"),
    );
    expect(declared).toContain("invoice_id");
    expect(
      synced.tables!.flatMap((t) => t.columns!.map((c) => c.name)).sort(),
    ).toEqual(declared.sort());
    expect(JSON.stringify(synced)).not.toContain("synthetic-secret");
  });

  it("refuses a Microsoft Ads grant and first day as microsoft_ads.go does, and reads its columns", () => {
    const day = (ago: number) =>
      new Date(Date.now() - ago * 86_400_000).toISOString().slice(0, 10);
    const microsoftAds = (
      grant: Record<string, string> = {},
      historyStart = "",
    ) => ({
      microsoftAds: {
        clientId: "01234567-89ab-cdef-0123-456789abcdef",
        customerId: "101",
        accountId: "202",
        historyStart,
        credentialsJson: JSON.stringify({
          client_secret: "synthetic-secret",
          refresh_token: "synthetic-refresh",
          developer_token: "synthetic-developer",
          ...grant,
        }),
      },
    });
    const test = (config: unknown) =>
      call("POST", `${base()}/connectors:test`, { config });
    const source = readFileSync(
      "backend/data/connector/microsoft_ads.go",
      "utf8",
    )
      // A string Go joins over two lines, as one.
      .replaceAll(/" ?\+\n\s*"/g, "");
    for (const config of [
      microsoftAds({ refresh_token: "expired-refresh" }),
      microsoftAds({ client_secret: "bad-secret" }),
      microsoftAds({}, day(1)),
      microsoftAds({}, "2026-02-30"),
    ]) {
      const { status, message } = refusal(test(config));
      expect(status).toBe(400);
      expect(source).toContain(message);
    }
    ok(test(microsoftAds({}, day(2))));

    const { id } = create(microsoftAds(), "Microsoft Ads");
    syncOf(id);
    vi.advanceTimersByTime(3000);
    const synced = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${id}`),
    ).connector;
    expect(
      synced.tables!.flatMap((t) => t.columns!.map((c) => c.name)),
    ).toEqual(
      [...source.matchAll(/\{"[A-Za-z]+", "([a-z_]+)", "/g)].map((m) => m[1]!),
    );
  });

  it("checks a sevdesk token, lists its bookkeeping, and says what a token can't read", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // 32 hexadecimal characters, a trigger word among them.
    const token = (word = "") => word + "0".repeat(28 - word.length) + "4f2a";
    for (const apiKey of [
      "",
      token().slice(0, -1),
      token() + "0",
      "g" + token().slice(1),
    ])
      expect(test({ sevdesk: { apiKey } })).toEqual({
        status: 400,
        message:
          "a sevdesk API token is 32 hexadecimal characters; copy it from Erweiterungen › API",
      });
    expect(test({ sevdesk: { apiKey: token("bad") } })).toEqual({
      status: 400,
      message:
        "sevdesk rejected the API token; copy the current one from Erweiterungen › API",
    });
    expect(test({ sevdesk: { apiKey: token("fee") } })).toEqual({
      status: 400,
      message:
        "sevdesk refused API access; the API needs the Buchhaltung Pro tariff or higher",
    });

    const all = tested({ sevdesk: { apiKey: ` ${token().toUpperCase()}\n` } });
    expect(all.config).toEqual({ sevdesk: { apiKey: "" } });
    expect(all.discovery.unavailable).toEqual([]);
    expect(all.discovery.warnings ?? []).toEqual([]);
    expect(Object.keys(keys(all))).toEqual([
      "contacts",
      "contact_addresses",
      "communication_ways",
      "communication_way_keys",
      "accounting_contacts",
      "contact_custom_field_settings",
      "contact_custom_fields",
      "categories",
      "invoices",
      "invoice_positions",
      "credit_notes",
      "credit_note_positions",
      "orders",
      "order_positions",
      "vouchers",
      "voucher_positions",
      "documents",
      "check_accounts",
      "check_account_balances",
      "check_account_transactions",
      "transaction_bookings",
      "private_transaction_rules",
      "accounts",
      "datev_accounts",
      "accounting_types",
      "tax_rules",
      "parts",
      "tags",
      "tag_relations",
      "tenant",
    ]);
    // The form offers the same tables before a test.
    expect(Object.keys(keys(all))).toEqual([...SEVDESK_TABLES]);
    expect(keys(all)).toMatchObject({
      contacts: "id",
      accounts: "account_datev_id",
      tax_rules: "id",
      check_account_balances: "check_account_id+day",
      datev_accounts: "id",
      tenant: "id",
    });
    expect(links(all, "communication_ways")).toEqual([
      "contact_id>contacts.id",
      "key_id>communication_way_keys.id",
    ]);
    expect(links(all, "check_account_balances")).toEqual([
      "check_account_id>check_accounts.id",
    ]);
    // Each document names its tax rule by id; a position reaches it through
    // its document.
    for (const name of ["invoices", "orders", "vouchers"])
      expect(links(all, name)).toContain("tax_rule_id>tax_rules.id");
    expect(links(all, "voucher_positions")).toEqual([
      "voucher_id>vouchers.id",
      "account_datev_id>accounts.account_datev_id",
      "accounting_type_id>accounting_types.id",
    ]);
    expect(links(all, "credit_notes")).toEqual([
      "contact_id>contacts.id",
      "ref_src_invoice_id>invoices.id",
      "tax_rule_id>tax_rules.id",
    ]);

    // Bookkeeping system 1.0: no accounts or tax rules, so no link to them.
    const legacy = tested({ sevdesk: { apiKey: token("decade") } });
    expect(legacy.discovery.unavailable).toEqual([
      "accounts: sevdesk serves booking accounts this way only on bookkeeping system 2.0",
      "tax_rules: sevdesk has tax rules only on bookkeeping system 2.0; documents of 1.0 name a tax type instead",
    ]);
    expect(links(legacy, "vouchers")).toEqual(["supplier_id>contacts.id"]);
    expect(legacy.discovery.warnings).toEqual([
      "this account still uses sevdesk's bookkeeping system 1.0; booking accounts come from accounting types",
    ]);
    expect(links(legacy, "voucher_positions")).toEqual([
      "voucher_id>vouchers.id",
      "accounting_type_id>accounting_types.id",
    ]);
    expect(
      tested({ sevdesk: { apiKey: token("face") } }).discovery.unavailable,
    ).toEqual([
      "check_accounts: the sevdesk user this token belongs to may not read check accounts; use an administrator's API token",
      "check_account_balances: the sevdesk user this token belongs to may not read check account balances; use an administrator's API token",
      "check_account_transactions: the sevdesk user this token belongs to may not read check account transactions; use an administrator's API token",
      "transaction_bookings: the sevdesk user this token belongs to may not read transaction bookings; use an administrator's API token",
    ]);
    expect(
      tested({ sevdesk: { apiKey: token("dead") } }).discovery.unavailable,
    ).toEqual([
      "categories: sevdesk no longer serves /Category, which is not part of its published API",
      "documents: sevdesk no longer serves /Document, which is not part of its published API",
      "transaction_bookings: sevdesk no longer serves /CheckAccountTransactionLog, which is not part of its published API",
      "datev_accounts: sevdesk no longer serves /AccountDatev, which is not part of its published API",
      "accounting_types: sevdesk no longer serves /AccountingType, which is not part of its published API",
      "tax_rules: sevdesk no longer serves /TaxRule, which is not part of its published API",
      "tenant: sevdesk no longer serves /SevClient, which is not part of its published API",
    ]);

    const key = token();
    const c = create({ sevdesk: { apiKey: key } });
    expect(c.secretHint).toBe("…4f2a");
    expect(c.config).toEqual({ sevdesk: { apiKey: "" } });
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.find((t) => t.name === "invoices")).toMatchObject({
      rowCount: "1840",
      primaryKey: ["id"],
    });
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(key);

    // A choice of tables, kept in sevdesk's order, is all a sync reads, and
    // only its lists can be unreadable.
    expect(
      test({ sevdesk: { apiKey: key, tables: ["vouchers", "Vouchers"] } }),
    ).toEqual({
      status: 400,
      message:
        'sevdesk has no table "Vouchers"; test the connection and choose among its tables',
    });
    const pair = tested({
      sevdesk: {
        apiKey: token("face"),
        tables: ["voucher_positions", " vouchers"],
      },
    });
    // The form's test sends the choice: the rest are listed, not asked.
    const asked = tested(
      toConfig(
        { kind: "sevdesk", apiKey: token("face") },
        testTables(
          "sevdesk",
          new Set(["vouchers", "voucher_positions"]),
        ) as string[],
      ),
    );
    expect(asked.config).toEqual(pair.config);
    expect(asked.discovery.unavailable).toEqual([]);
    expect(
      asked.discovery.tables!.map((t: { name: string }) => t.name),
    ).toEqual([...SEVDESK_TABLES]);
    expect(pair.config).toEqual({
      sevdesk: { apiKey: "", tables: ["vouchers", "voucher_positions"] },
    });
    expect(pair.discovery.unavailable).toEqual([]);
    expect(
      tested({
        sevdesk: {
          apiKey: token("face"),
          tables: ["vouchers", "check_accounts"],
        },
      }).discovery.unavailable,
    ).toEqual([
      "check_accounts: the sevdesk user this token belongs to may not read check accounts; use an administrator's API token",
    ]);
    const chosen = create({
      sevdesk: { apiKey: key, tables: ["vouchers", "voucher_positions"] },
    });
    expect(chosen.config).toEqual({
      sevdesk: { apiKey: "", tables: ["vouchers", "voucher_positions"] },
    });
    syncOf(chosen.id);
    vi.advanceTimersByTime(3000);
    expect(
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${chosen.id}`),
      ).connector.tables!.map((t) => t.name),
    ).toEqual(["voucher_positions", "vouchers"]);

    // Files sevdesk refuses are counted until a sync reads them; those of a
    // stream turned off are not.
    const filed = create({
      sevdesk: { apiKey: token("beef"), files: true },
    });
    const missedAfter = (config?: object) => {
      if (config)
        ok(
          call("PATCH", `${base()}/connectors/${filed.id}`, {
            config: { sevdesk: config },
          }),
        );
      // Refused where the save queued one itself.
      call("POST", `${base()}/connectors/${filed.id}:sync`, {});
      vi.advanceTimersByTime(3000);
      return ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${filed.id}`),
      ).connector.missedDocuments;
    };
    const reason = "sevdesk refused the download or sent nothing";
    expect(filed.missedDocuments).toEqual([]);
    expect(missedAfter()).toEqual([
      { stream: "voucher_files", count: 2, reason },
      { stream: "invoice_files", count: 2, reason },
    ]);
    expect(missedAfter({ apiKey: token("beef"), files: false })).toEqual([]);
    expect(missedAfter({ apiKey: token("beef"), files: true })).toHaveLength(2);
    expect(missedAfter({ apiKey: token(), files: true })).toEqual([]);
  });

  it("checks a DealHub host and token, lists its quotes, and says what a token can't read", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // A token's parts, built here: no vendor's pattern.
    const secret = (word = "") => word + "s9".repeat(8) + "7d2e";
    const dh = (extra: object = {}) => ({
      dealhub: {
        host: "service-us2.dealhub.io",
        clientId: "cid777",
        clientSecret: secret(),
        ...extra,
      },
    });
    for (const host of [
      "",
      "dealhub.example.com",
      "http://service-us2.dealhub.io",
      "https://service-us2.dealhub.io:8443",
      "https://service-us2.dealhub.io:443",
      "service-us2.dealhub.io:443",
      "https://ada@service-us2.dealhub.io",
      "dealhub.io",
    ])
      expect(test(dh({ host }))).toEqual({
        status: 400,
        message:
          "choose your DealHub instance's host: service-us2.dealhub.io (US), service-eu2.dealhub.io (EU), api.dealhub.io, or another <name>.dealhub.io host, such as a sandbox's",
      });
    for (const clientSecret of ["", "  ", "has space", "x".repeat(1025)])
      expect(test(dh({ clientSecret }))).toEqual({
        status: 400,
        message:
          "enter the client secret of a DealHub API token, made in Control Panel › System Settings › API Settings",
      });
    for (const clientId of ["a.b", "a b", "c".repeat(257)])
      expect(test(dh({ clientId }))).toEqual({
        status: 400,
        message:
          "a DealHub client ID has no spaces or dots; copy it from Control Panel › System Settings › API Settings",
      });
    expect(test(dh({ clientSecret: secret("bad") }))).toEqual({
      status: 400,
      message:
        "DealHub rejected the API token on service-us2.dealhub.io; check the host is your instance's and that the client ID and secret are current (Control Panel › System Settings › API Settings)",
    });
    expect(test(dh({ clientSecret: secret("nothing") }))).toEqual({
      status: 400,
      message:
        "this DealHub token reads no quotes, users or versions on service-us2.dealhub.io; use a token an administrator made on your instance's host",
    });

    // A URL on a sandbox's host is that host; the secret is trimmed and
    // never comes back.
    const all = tested(
      dh({
        host: " https://Acme-Sandbox.dealhub.io/quotes ",
        clientSecret: ` ${secret()}\n`,
      }),
    );
    expect(all.config).toEqual({
      dealhub: {
        host: "acme-sandbox.dealhub.io",
        clientId: "cid777",
        clientSecret: "",
      },
    });
    expect(all.discovery.unavailable).toEqual([]);
    expect(keys(all)).toEqual({
      quotes: "dealhub_quote_id",
      quote_line_items: "dealhub_quote_id+id",
      quote_answers: "dealhub_quote_id+position",
      quote_approvals: "dealhub_quote_id+position",
      users: "id",
      versions: "version_id",
      products: "version_id+sku",
    });
    expect(links(all, "quotes")).toEqual(["version_id>versions.version_id"]);
    expect(links(all, "quote_answers")).toEqual([
      "dealhub_quote_id>quotes.dealhub_quote_id",
    ]);
    // A legacy token is one secret, with no client ID.
    expect(tested(dh({ clientId: "" })).config.dealhub.clientId).toBe("");

    // A user's token: no users, versions or products, and no link to
    // versions.
    const member = tested(dh({ clientSecret: secret("member") }));
    expect(member.discovery.unavailable).toEqual([
      "users: DealHub doesn't let this token read users (Access denied); use a token an administrator made",
      "versions: DealHub doesn't let this token read versions (Access denied); use a token an administrator made",
      "products: DealHub doesn't let this token read versions (Access denied); use a token an administrator made",
    ]);
    expect(links(member, "quotes")).toEqual([]);
    expect(
      tested(dh({ clientSecret: secret("noversion") })).discovery.unavailable,
    ).toEqual([
      "products: DealHub has no active version, so it has no product catalog to read; activate a version in DealHub",
    ]);

    // More quotes than DealHub lists: the test passes, every sync fails
    // and is retried.
    expect(
      tested(dh({ host: "toomany.dealhub.io" })).discovery.unavailable,
    ).toEqual([]);
    expect(
      syncTables({
        kind: "dealhub",
        settings: { dealhub: { host: "toomany.dealhub.io" } },
        secret: secret(),
        workspaceId: ACME,
      }),
    ).toEqual({
      error:
        "this DealHub instance has more quotes than DealHub's API lists (at most 10050), so Helix can't read every quote and reads none rather than part of them",
      permanent: false,
    });

    const c = create(dh());
    expect(c.secretHint).toBe("…7d2e");
    expect(c.config).toEqual({
      dealhub: {
        host: "service-us2.dealhub.io",
        clientId: "cid777",
        clientSecret: "",
      },
    });
    // A blank secret keeps the stored one on the same host, whatever the
    // client ID; another host needs it again.
    const update = (config: unknown) =>
      call("PATCH", `${base()}/connectors/${c.id}`, { config });
    ok(update(dh({ clientId: "cid888", clientSecret: "" })));
    expect(
      refusal(update(dh({ host: "service-eu2.dealhub.io", clientSecret: "" })))
        .message,
    ).toBe(
      "these settings connect to a different server; enter the credential again",
    );
    // Its first sync, queued as it was made, and the one the new client ID
    // queued.
    vi.advanceTimersByTime(6000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.find((t) => t.name === "quotes")).toMatchObject({
      rowCount: "48",
      primaryKey: ["dealhub_quote_id"],
    });
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(secret());
  });

  it("checks an Apollo key, lists its team's tables, and says what a key or plan can't read", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // A key of no vendor's shape, a trigger word in it.
    const key = (word = "") => `${word}Zq7Zq7Zq7Zq74f2a`;
    for (const apiKey of ["", "short", key("has space "), "é".repeat(20)])
      expect(test({ apollo: { apiKey } })).toEqual({
        status: 400,
        message:
          "enter an Apollo API key, from Settings › Integrations › API Keys in Apollo",
      });
    expect(test({ apollo: { apiKey: key("bad") } })).toEqual({
      status: 400,
      message:
        "Apollo rejected the API key; make a new one in Settings › Integrations › API Keys and enter it",
    });
    expect(test({ apollo: { apiKey: key("deactivated") } })).toEqual({
      status: 400,
      message:
        "Apollo turned off API access because this Apollo workspace is no longer active; reactivate it in Apollo, then test the connection again",
    });

    const all = tested({ apollo: { apiKey: ` ${key()}\n` } });
    expect(all.config).toEqual({ apollo: { apiKey: "" } });
    expect(all.discovery.unavailable).toEqual([]);
    expect(all.discovery.warnings ?? []).toEqual([]);
    expect(Object.keys(keys(all))).toEqual([
      "contacts",
      "accounts",
      "deals",
      "deal_stages",
      "contact_stages",
      "account_stages",
      "lists",
      "contact_lists",
      "account_lists",
      "users",
      "sequences",
      "sequence_contacts",
      "emails",
      "tasks",
      "custom_fields",
    ]);
    expect(links(all, "sequence_contacts")).toEqual([
      "contact_id>contacts.id",
      "sequence_id>sequences.id",
    ]);

    expect(
      tested({ apollo: { apiKey: key("noplan") } }).discovery.unavailable,
    ).toEqual([
      "sequences: Apollo serves api/v1/emailer_campaigns/search through its API only to some Apollo plans, and not to this team's",
      "emails: Apollo serves api/v1/emailer_messages/search through its API only to some Apollo plans, and not to this team's",
    ]);
    const noscope = tested({ apollo: { apiKey: key("noscope") } });
    expect(noscope.discovery.unavailable).toEqual([
      "emails: the API key may not call api/v1/emailer_messages/search; tick it for the key in Apollo › Settings › Integrations › API Keys",
      "tasks: the API key may not call api/v1/tasks/search; tick it for the key in Apollo › Settings › Integrations › API Keys",
    ]);
    expect(
      tested({ apollo: { apiKey: key("big") } }).discovery.unavailable.map(
        (u: string) => u.split(":")[0],
      ),
    ).toEqual(["contacts", "contact_lists", "sequence_contacts"]);
    expect(
      tested({ apollo: { apiKey: key("lowbudget") } }).discovery.warnings,
    ).toEqual([
      "Apollo allows this team 40 more requests to api/v1/contacts/search today, shared with its other Apollo apps; a full read of its contacts takes about 19",
    ]);

    const c = create({ apollo: { apiKey: key() } });
    expect(c.secretHint).toBe("…4f2a");
    expect(c.config).toEqual({ apollo: { apiKey: "" } });
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.find((t) => t.name === "contacts")).toMatchObject({
      rowCount: "1840",
      primaryKey: ["id"],
    });
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(key());
  });

  it("offers a PDF of each submitted or won DealHub quote, at its win, else its submission", () => {
    const [stream] = documentStreams(
      {
        kind: "dealhub",
        settings: { dealhub: { host: "service-eu2.dealhub.io" } },
        secret: "s9".repeat(8),
        workspaceId: ACME,
      },
      "2026-12-17T09:00:00.000Z",
    );
    expect(stream!.stream).toMatchObject({
      name: "quote_documents",
      table: "quotes",
      title: "Quote documents",
      mediaType: "application/pdf",
      keepNewest: 1000,
    });
    const docs = stream!.documents!;
    // Of 48 quotes, 8 drafts and 8 archived have none.
    expect(docs).toHaveLength(32);
    expect(docs.map((d) => d.externalId)).not.toContain("dq_0001");
    expect(docs.map((d) => d.externalId)).not.toContain("dq_0005");
    const won = docs.find((d) => d.externalId === "dq_0003")!;
    expect(won).toMatchObject({
      title: "Umbrella renewal 3 (Q-1003)",
      at: "2026-09-07T00:00:00.000Z",
      url: "https://service-eu2.dealhub.io/quote/dq_0003",
    });
    expect(won.version).toMatch(/^1\|[0-9a-f]{32}$/);
    expect(docs.find((d) => d.externalId === "dq_0002")!.at).toBe(
      "2026-09-03T00:00:00.000Z",
    );
    for (const d of docs)
      expect((d.text as Buffer).subarray(0, 5).toString()).toBe("%PDF-");
  });

  it("checks a Convex deployment and deploy key, lists its tables, and follows a change page with a truncate and a delete", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // A production deploy key (built here, never written whole).
    const key = (word = "") =>
      ["prod:happy-otter-123", `eyJ${word}0b2tlbiI6ImFiYyJ94f2a`].join("|");
    const url = "https://happy-otter-123.convex.cloud";
    const example =
      "enter the deployment's URL, such as https://happy-otter-123.convex.cloud";
    for (const [deploymentUrl, message] of [
      ["", example],
      [`${url}/api`, example],
      [`${url}?x=1`, example],
      [`https://ada:pw@happy-otter-123.convex.cloud`, example],
      [
        "http://happy-otter-123.convex.cloud",
        "Helix sends the deploy key over HTTPS only: enter the deployment's https:// URL",
      ],
      [
        "https://happy-otter-123.convex.site",
        "enter the deployment's URL, which ends in .convex.cloud (on its Settings page), not its HTTP actions URL (.convex.site)",
      ],
      [
        "https://sad-cat-9.convex.cloud",
        "this deploy key is for deployment happy-otter-123, not sad-cat-9; make one in sad-cat-9's settings",
      ],
    ])
      expect(test({ convex: { deploymentUrl, apiKey: key() } })).toEqual({
        status: 400,
        message,
      });
    for (const apiKey of ["", "prod:x|has space", "k".repeat(4097)])
      expect(test({ convex: { deploymentUrl: url, apiKey } })).toEqual({
        status: 400,
        message:
          "enter a deploy key with the deployment:data:view permission, from the Deploy keys of the deployment's Settings",
      });
    expect(
      test({
        convex: { deploymentUrl: "https://127.0.0.1:3210", apiKey: key() },
      }),
    ).toEqual({
      status: 400,
      message:
        "https://127.0.0.1:3210 is not on the public internet; Helix can only reach public deployments",
    });
    expect(
      test({ convex: { deploymentUrl: url, apiKey: key("bad") } }).message,
    ).toMatch(/^Convex rejected the deploy key \(.*\); make a new one/);
    expect(
      test({ convex: { deploymentUrl: url, apiKey: key("free") } }).message,
    ).toContain("on its Pro plan only");
    expect(
      test({ convex: { deploymentUrl: url, apiKey: key("noread") } }).message,
    ).toContain("make one with the deployment:data:view permission");

    // A bare host is https; a self-hosted deployment's key names no deployment.
    const all = tested({
      convex: {
        deploymentUrl: " Happy-Otter-123.convex.cloud ",
        apiKey: ` ${key()}\n`,
        tables: ["users", " messages", "users", "gone"],
      },
    });
    expect(all.config).toEqual({
      convex: {
        deploymentUrl: url,
        apiKey: "",
        tables: ["users", "messages", "gone"],
      },
    });
    expect(keys(all)).toEqual({
      channels: "_id",
      messages: "_id",
      users: "_id",
    });
    expect(links(all, "messages")).toEqual([
      "author>users._id",
      "channel>channels._id",
    ]);
    expect(all.discovery.unavailable).toEqual([
      "rateLimiter/rateLimits: a table of the rateLimiter component; Helix reads the app's own tables",
      "gone: the deployment has no table gone; choose the tables again",
    ]);
    expect(
      tested({
        convex: {
          deploymentUrl: "https://convex.example.com:8443",
          apiKey: "convex-self-hosted|0123abcd",
        },
      }).config,
    ).toEqual({
      convex: {
        deploymentUrl: "https://convex.example.com:8443",
        apiKey: "",
        tables: [],
      },
    });

    // Free has no Convex.
    expect(
      call("POST", `${base(GLOBEX)}/connectors`, {
        name: "Convex",
        config: { convex: { deploymentUrl: url, apiKey: key() } },
      }).body,
    ).toMatchObject({
      code: 9,
      message: "Convex connectors need Foundry Pro",
      details: [{ reason: "FOUNDRY_PRO_REQUIRED" }],
    });

    const c = create({
      convex: {
        deploymentUrl: url,
        apiKey: key(),
        tables: ["users", "messages"],
      },
    });
    expect(c.secretHint).toBe("prod:happy-otter-123|…4f2a");
    expect(c.config).toEqual({
      convex: { deploymentUrl: url, apiKey: "", tables: ["users", "messages"] },
    });
    const rows = () =>
      Object.fromEntries(
        ok<{ connector: Connector }>(
          call("GET", `${base()}/connectors/${c.id}`),
        ).connector.tables!.map((t) => [t.name, t.rowCount]),
      );
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    expect(rows()).toEqual({ messages: "9830", users: "412" });
    // The next sync's change page truncates messages and deletes a user.
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    expect(rows()).toEqual({ messages: "9612", users: "411" });
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain(key());
  });

  it("checks a Shopify store and its app, lists its tables, and says which scopes and approvals the app lacks", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // A Client secret and an access token (built here, never written whole).
    const secret = (word = "", prefix = "shpss") =>
      [prefix, word + "x".repeat(28 - word.length) + "4f2a"].join("_");
    const token = (word = "") => secret(word, "shp" + "at");
    const app = (word = "", shop = "acme") => ({
      shopify: {
        shop,
        clientId: "abc123",
        apiKey: secret(word),
        historyStart: "2025-01-01",
      },
    });
    const domain =
      "enter the store's myshopify.com domain, such as acme.myshopify.com (Settings › Domains), not a custom domain";
    for (const shop of [
      "",
      "shop.acme.com",
      "http://acme.myshopify.com",
      "https://acme.myshopify.com:443",
      "https://ada@acme.myshopify.com",
      "admin.shopify.com/apps",
      "-acme",
    ])
      expect(test(app("", shop))).toEqual({ status: 400, message: domain });
    for (const [config, message] of [
      [
        { shop: "acme", clientId: "abc 123", apiKey: secret() },
        "the Client ID has a space in it: copy it again from the app's Settings in the Dev Dashboard",
      ],
      [
        { shop: "acme", clientId: "abc123", apiKey: " " },
        "enter the app's Client secret",
      ],
      [
        { shop: "acme" },
        "enter the app's Client ID and secret, or a custom app's Admin API access token",
      ],
      [
        { shop: "acme", apiKey: "shpss_x y" },
        "the key has a space in it: copy it again",
      ],
      [
        { shop: "acme", clientId: "abc123", apiKey: token() },
        "this is an Admin API access token: leave Client ID empty, or enter the app's Client secret",
      ],
      [
        { shop: "acme", apiKey: secret() },
        "this is an app's Client secret: also enter the app's Client ID",
      ],
    ] as const)
      expect(test({ shopify: config })).toEqual({ status: 400, message });
    expect(test(app("bad"))).toEqual({
      status: 400,
      message:
        "Shopify refused the Client ID or secret: copy both from the app's Settings in the Dev Dashboard",
    });
    expect(test({ shopify: { shop: "acme", apiKey: token("bad") } })).toEqual({
      status: 400,
      message:
        "Shopify rejected the Admin API access token: it was revoked or the app was uninstalled",
    });
    expect(test(app("", "missing")).message).toBe(
      "there is no Shopify store at missing.myshopify.com: check its myshopify.com domain",
    );
    expect(test(app("notinstalled")).message).toBe(
      "install the app on acme.myshopify.com from the Dev Dashboard, then test again",
    );
    expect(test(app("nothing")).message).toContain(
      "none of the access scopes Helix reads with",
    );
    expect(test(app("nobulk")).message).toContain(
      "Settings › Access requests and click Enable bulk queries",
    );

    // A store's admin URL is its domain; the test sends no secret back.
    const all = tested({
      shopify: {
        shop: " https://admin.shopify.com/store/Acme/orders ",
        clientId: " abc123 ",
        apiKey: ` ${secret()}\n`,
        historyStart: " 2025-01-01 ",
      },
    });
    expect(all.config).toEqual({
      shopify: {
        shop: "acme.myshopify.com",
        clientId: "abc123",
        apiKey: "",
        historyStart: "2025-01-01",
        sales: false,
      },
    });
    expect(all.discovery.unavailable).toEqual([
      expect.stringContaining(
        "daily_sessions: the app lacks the read_reports scope",
      ),
      expect.stringContaining(
        "daily_sales: the app lacks the read_reports scope",
      ),
      expect.stringContaining(
        "daily_sales_taxes: the app lacks the read_reports scope",
      ),
      expect.stringContaining(
        "monthly_inventory: the app lacks the read_reports scope",
      ),
    ]);
    expect(all.discovery.warnings ?? []).toEqual([]);
    expect(Object.keys(keys(all))).toEqual([
      "shop",
      "orders",
      "order_journeys",
      "order_lines",
      "shipping_lines",
      "order_transactions",
      "refunds",
      "fulfillments",
      "fulfillment_lines",
      "refund_restock_items",
      "refund_lines",
      "returns",
      "return_lines",
      "abandoned_checkouts",
      "abandoned_checkout_lines",
      "customers",
      "products",
      "product_variants",
      "product_variant_components",
      "inventory_items",
      "inventory_levels",
      "purchase_orders",
      "purchase_order_lines",
      "inventory_transfers",
      "inventory_transfer_lines",
      "inventory_shipment_lines",
      "locations",
      "discounts",
      "gift_cards",
      "gift_card_transactions",
      "payments_balances",
      "payments_balance_history",
      "payouts",
      "balance_transactions",
      "disputes",
    ]);
    // Each keyed by id, but a bundle's components, by their two variants.
    const { product_variant_components, ...others } = keys(all);
    expect(product_variant_components).toBe(
      "product_variant_id+component_variant_id",
    );
    expect(new Set(Object.values(others))).toEqual(new Set(["id"]));
    expect(links(all, "product_variant_components")).toEqual([
      "product_variant_id>product_variants.id",
      "component_variant_id>product_variants.id",
    ]);
    expect(links(all, "order_lines")).toEqual([
      "order_id>orders.id",
      "product_id>products.id",
      "variant_id>product_variants.id",
    ]);
    expect(links(all, "balance_transactions")).toEqual([
      "order_id>orders.id",
      "payout_id>payouts.id",
      "order_transaction_id>order_transactions.id",
    ]);
    // The sales table is there only once it is chosen, after refund_lines.
    const chosen = tested({
      shopify: { ...app().shopify, sales: true },
    });
    expect(chosen.config.shopify.sales).toBe(true);
    const names = Object.keys(keys(chosen));
    expect(names.filter((n) => n !== "sales")).toEqual(Object.keys(keys(all)));
    expect(names[names.indexOf("refund_lines") + 1]).toBe("sales");
    expect(links(chosen, "sales")).toEqual(links(chosen, "refund_lines"));
    // A custom app's token needs no Client ID.
    expect(
      tested({ shopify: { shop: "acme.myshopify.com", apiKey: token() } })
        .config,
    ).toEqual({
      shopify: {
        shop: "acme.myshopify.com",
        clientId: "",
        apiKey: "",
        historyStart: expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/),
        sales: false,
      },
    });

    const lacking = (word: string) =>
      (tested(app(word)).discovery.unavailable as string[]).map(
        (line) => line.split(": ")[0],
      );
    // Without read_all_orders the order tables are read, and the test warns
    // that Shopify gives only 60 days of them.
    expect(lacking("noall")).toEqual([
      "daily_sessions",
      "daily_sales",
      "daily_sales_taxes",
      "monthly_inventory",
    ]);
    expect(keys(tested(app("withreports"))).daily_sessions).toBe("day");
    expect(lacking("withreports-noprotected")).toContain("daily_sessions");
    expect(tested(app("noall")).discovery.warnings).toEqual([
      expect.stringContaining("only the orders of the last 60 days"),
    ]);
    expect(tested(app("noall-hidden")).discovery.warnings).toHaveLength(2);
    expect(tested(app("noall-noprotected")).discovery.warnings ?? []).toEqual(
      [],
    );
    expect(lacking("noscope")).toEqual([
      "returns",
      "return_lines",
      "inventory_items",
      "inventory_levels",
      "payouts",
      "balance_transactions",
      "daily_sessions",
      "daily_sales",
      "daily_sales_taxes",
      "monthly_inventory",
    ]);
    expect(tested(app("noscope")).discovery.unavailable).toContain(
      "payouts: the app lacks the read_shopify_payments_payouts scope: add it to the app's version in the Dev Dashboard, release it, and approve it on the store",
    );
    expect(lacking("noprotected")).toEqual([
      "orders",
      "order_journeys",
      "order_lines",
      "shipping_lines",
      "order_transactions",
      "refunds",
      "fulfillments",
      "fulfillment_lines",
      "refund_restock_items",
      "refund_lines",
      "returns",
      "return_lines",
      "abandoned_checkouts",
      "abandoned_checkout_lines",
      "customers",
      "daily_sessions",
      "daily_sales",
      "daily_sales_taxes",
      "monthly_inventory",
    ]);
    expect(
      tested(app("withreports"))
        .discovery.tables.find(
          (t: { name: string }) => t.name === "monthly_inventory",
        )
        .foreignKeys.map(
          (f: { column: string; referencedTable: string }) =>
            `${f.column}>${f.referencedTable}`,
        ),
    ).toEqual(["inventory_item_id>inventory_items"]);
    expect(tested(app("nopayments")).discovery.unavailable).toEqual([
      "payments_balances: the store doesn't use Shopify Payments",
      "payments_balance_history: the store doesn't use Shopify Payments",
      "payouts: the store doesn't use Shopify Payments",
      "balance_transactions: the store doesn't use Shopify Payments",
      "disputes: the store doesn't use Shopify Payments",
      expect.stringContaining(
        "daily_sessions: the app lacks the read_reports scope",
      ),
      expect.stringContaining(
        "daily_sales: the app lacks the read_reports scope",
      ),
      expect.stringContaining(
        "daily_sales_taxes: the app lacks the read_reports scope",
      ),
      expect.stringContaining(
        "monthly_inventory: the app lacks the read_reports scope",
      ),
    ]);
    // A table it can't read takes the links to it away.
    expect(links(tested(app("noprotected")), "balance_transactions")).toEqual([
      "payout_id>payouts.id",
    ]);

    // Names it withholds are a warning, worded by the kind of app.
    expect(tested(app("hidden")).discovery.warnings[0]).toContain(
      "until it is approved for them",
    );
    expect(
      tested({ shopify: { shop: "acme", apiKey: token("hidden") } }).discovery
        .warnings[0],
    ).toContain("a custom app made in the Shopify admin");
    expect(tested(app("hidden-noprotected")).discovery.warnings ?? []).toEqual(
      [],
    );

    // Every plan has Shopify.
    const c = create(app(), "Shopify", GLOBEX);
    expect(c.secretHint).toBe("shpss…4f2a");
    expect(c.config).toEqual({
      shopify: {
        shop: "acme.myshopify.com",
        clientId: "abc123",
        apiKey: "",
        historyStart: "2025-01-01",
        sales: false,
      },
    });
    syncOf(c.id, GLOBEX);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base(GLOBEX)}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.find((t) => t.name === "orders")).toMatchObject({
      rowCount: "1240",
      primaryKey: ["id"],
    });
    // Without sales, no sync writes them; an edit that asks for them does.
    const synced = () =>
      ok<{ connector: Connector }>(
        call("GET", `${base(GLOBEX)}/connectors/${c.id}`),
      ).connector.tables!.map((t) => t.name);
    expect(synced()).not.toContain("sales");
    for (const sales of [true, false]) {
      ok(
        call("PATCH", `${base(GLOBEX)}/connectors/${c.id}`, {
          config: {
            shopify: { ...(c.config as { shopify: object }).shopify, sales },
          },
        }),
      );
      vi.advanceTimersByTime(3000);
      expect(synced().includes("sales")).toBe(sales);
    }
    expect(
      JSON.stringify(call("GET", `${base(GLOBEX)}/connectors`).body),
    ).not.toContain(secret());
  });

  it("checks a Meta Ads token, its ad accounts and history start, and syncs every table on Free", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // A token of the right shape (built here, never written whole).
    const token = (word = "") =>
      "metaTest" + word + "0".repeat(28 - word.length) + "4f2a";
    for (const apiKey of ["", "short", token().replace("0", "-")])
      expect(test({ metaAds: { apiKey } })).toEqual({
        status: 400,
        message: "enter a Meta system user access token",
      });
    expect(
      test({ metaAds: { apiKey: token(), adAccountIds: ["acme"] } }),
    ).toEqual({
      status: 400,
      message:
        'an ad account id is act_ and its digits, or the digits alone: "acme" is neither',
    });
    for (const [historyStart, message] of [
      ["2022-6-1", "the history start is a date, YYYY-MM-DD"],
      ["2022-02-30", "the history start is a date, YYYY-MM-DD"],
      ["2009-12-31", "the history start is a day from 2010-01-01 to today"],
      ["2026-10-19", "the history start is a day from 2010-01-01 to today"],
    ])
      expect(test({ metaAds: { apiKey: token(), historyStart } })).toEqual({
        status: 400,
        message,
      });
    expect(test({ metaAds: { apiKey: token("bad") } }).message).toBe(
      "Meta rejected this access token (expired, revoked, or its system user was removed); generate a new one and enter it again",
    );
    expect(test({ metaAds: { apiKey: token("noperm") } }).message).toBe(
      "this access token lacks the ads_read permission; generate a new system user token with ads_read",
    );
    expect(test({ metaAds: { apiKey: token("noaccount") } }).message).toBe(
      "the system user is assigned no ad account; assign one in Business settings › Accounts › Ad accounts",
    );
    expect(
      test({ metaAds: { apiKey: token(), adAccountIds: ["act_999"] } }).message,
    ).toBe(
      "the system user can't read ad account act_999; assign it the account with View performance or Full control in Business settings › Accounts › Ad accounts",
    );

    // Two years back by default, inside what Meta serves: no warning.
    const fresh = tested({
      metaAds: { apiKey: ` ${token()}\n`, adAccountIds: [] },
    });
    expect(fresh.config).toEqual({
      metaAds: {
        apiKey: "",
        adAccountIds: [],
        historyStart: "2024-10-18",
        productInsights: false,
      },
    });
    expect(fresh.discovery.warnings).toEqual([]);
    expect(keys(fresh)).toEqual({
      ad_accounts: "account_id",
      campaigns: "campaign_id",
      ad_sets: "ad_set_id",
      ads: "ad_id",
      ad_creatives: "creative_id",
      ad_images: "image_id",
      ad_videos: "account_id+video_id",
      ads_pixels: "account_id+pixel_id",
      ads_pixel_stats: "pixel_id+aggregation+start_time+value",
      ad_labels: "label_id",
      promoted_pages: "account_id+page_id",
      instagram_accounts: "account_id+instagram_account_id",
      ad_insights_daily: "ad_id+date",
      ad_insights_age_gender_daily: "ad_id+date+age+gender",
      ad_insights_country_daily: "ad_id+date+country",
      ad_insights_placement_daily:
        "ad_id+date+publisher_platform+platform_position",
      ad_actions_daily: "ad_id+date+action_type",
    });
    expect(links(fresh, "ads")).toEqual([
      "ad_set_id>ad_sets.ad_set_id",
      "campaign_id>campaigns.campaign_id",
      "creative_id>ad_creatives.creative_id",
      "account_id>ad_accounts.account_id",
    ]);
    expect(links(fresh, "ad_insights_country_daily")).toEqual([
      "ad_id>ads.ad_id",
      "ad_set_id>ad_sets.ad_set_id",
      "campaign_id>campaigns.campaign_id",
      "account_id>ad_accounts.account_id",
    ]);
    // An older start warns of what Meta serves (37 months, to the first
    // whole month), and a development tier app of its rate limit.
    const old = tested({
      metaAds: {
        apiKey: token("devtier"),
        adAccountIds: ["2345678901", " act_1234567890", "1234567890"],
        historyStart: "2022-06-01",
      },
    });
    expect(old.config).toEqual({
      metaAds: {
        apiKey: "",
        adAccountIds: ["1234567890", "2345678901"],
        historyStart: "2022-06-01",
        productInsights: false,
      },
    });
    expect(old.discovery.warnings).toEqual([
      "Meta serves insights only from 2023-10-01 on, so Foundry never reads the days before it; each day Foundry reads stays once Meta no longer serves it",
      "this app has Meta's development access tier, whose low rate limit makes large accounts sync slowly; ask for standard access in the app's Marketing API settings",
    ]);

    // On every plan: Globex, on Free, syncs it too.
    const key = token();
    const c = create(
      {
        metaAds: {
          apiKey: key,
          adAccountIds: ["act_1234567890"],
          historyStart: "2023-01-01",
        },
      },
      "Meta Ads",
      GLOBEX,
    );
    expect(c.secretHint).toBe("…4f2a");
    expect(c.config).toEqual({
      metaAds: {
        apiKey: "",
        adAccountIds: ["1234567890"],
        historyStart: "2023-01-01",
        productInsights: false,
      },
    });
    syncOf(c.id, GLOBEX);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base(GLOBEX)}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name).sort()).toEqual(
      Object.keys(keys(fresh)).sort(),
    );
    expect(
      read.tables!.find((t) => t.name === "ad_insights_daily"),
    ).toMatchObject({ rowCount: "18420", primaryKey: ["ad_id", "date"] });
    expect(
      read
        .tables!.find((t) => t.name === "ad_actions_daily")!
        .columns!.map((col) => col.name)
        .slice(-4),
    ).toEqual([
      "value_1d_click",
      "value_7d_click",
      "value_28d_click",
      "value_1d_view",
    ]);
    expect(
      JSON.stringify(call("GET", `${base(GLOBEX)}/connectors`).body),
    ).not.toContain(key);
  });

  it("lists Meta Ads breakdowns, catalogs and deeper product months only when chosen", () => {
    const test = (config: unknown) =>
      call("POST", `${base()}/connectors:test`, { config });
    const token = (word = "") =>
      "metaTest" + word + "0".repeat(28 - word.length) + "4f2a";
    const plain = ok<any>(test({ metaAds: { apiKey: token() } }));
    for (const t of [
      "ad_insights_region_daily",
      "ad_insights_hourly",
      "product_catalogs",
      "product_items",
    ])
      expect(keys(plain)).not.toHaveProperty(t);

    // Breakdowns in the backend's order, each its own table.
    const chosen = ok<any>(
      test({
        metaAds: {
          apiKey: token(),
          breakdowns: ["hourly", " region", "region"],
        },
      }),
    );
    expect(chosen.config.metaAds.breakdowns).toEqual(["region", "hourly"]);
    // Meta serves hours for 13 months, less than the default two years.
    expect(plain.discovery.warnings).toEqual([]);
    expect(chosen.discovery.warnings).toEqual([
      "Meta serves insights by hour of day only from 2025-10-01 on, so ad_insights_hourly never reads the days before it; each day Foundry reads stays once Meta no longer serves it",
    ]);
    expect(keys(chosen)).toMatchObject({
      ad_insights_region_daily: "ad_id+date+region",
      ad_insights_hourly:
        "ad_id+date+hourly_stats_aggregated_by_advertiser_time_zone",
    });
    expect(keys(chosen)).not.toHaveProperty(
      "ad_insights_device_platform_daily",
    );
    expect(
      refusal(test({ metaAds: { apiKey: token(), breakdowns: ["dma"] } }))
        .message,
    ).toBe(
      '"dma" is no breakdown this connector reads: choose region, device_platform, impression_device or hourly',
    );

    // A named catalog lists its items, which the product report joins.
    const catalog = ok<any>(
      test({
        metaAds: {
          apiKey: token(),
          productInsights: true,
          catalogIds: ["4567890123456789"],
        },
      }),
    );
    expect(keys(catalog)).toMatchObject({
      product_catalogs: "catalog_id",
      product_items: "product_id",
    });
    expect(links(catalog, "product_items")).toContain(
      "catalog_id>product_catalogs.catalog_id",
    );
    expect(links(catalog, "ad_insights_product_daily")).toContain(
      "product_item_id>product_items.product_id",
    );
    expect(
      refusal(test({ metaAds: { apiKey: token(), catalogIds: ["5502"] } }))
        .message,
    ).toBe(
      "the system user can't read product catalog 5502; assign it the catalog in Business settings › Data sources › Catalogs and generate its token with the catalog_management permission, or remove the catalog from this connector",
    );
    expect(
      refusal(test({ metaAds: { apiKey: token(), catalogIds: ["cat"] } }))
        .message,
    ).toBe('a product catalog id is its digits: "cat" isn\'t');

    // Product months: kept past 2, refused outside 2 to 37, warned of.
    const deep = ok<any>(
      test({
        metaAds: { apiKey: token(), productInsights: true, productMonths: 6 },
      }),
    );
    expect(deep.config.metaAds.productMonths).toBe(6);
    expect(deep.discovery.warnings).toEqual([
      "catalog product insights read 6 months, one report a day: every daily full read builds 171 reports for each ad account again, which can take hours; fewer months read faster",
    ]);
    expect(
      ok<any>(
        test({
          metaAds: { apiKey: token(), productInsights: true, productMonths: 2 },
        }),
      ).config.metaAds,
    ).not.toHaveProperty("productMonths");
    expect(
      refusal(
        test({
          metaAds: {
            apiKey: token(),
            productInsights: true,
            productMonths: 40,
          },
        }),
      ).message,
    ).toBe("catalog product insights read 2 to 37 months");

    // A token that can't read pixels lists their tables unavailable.
    const nopixels = ok<any>(test({ metaAds: { apiKey: token("nopixels") } }));
    expect(keys(nopixels)).not.toHaveProperty("ads_pixels");
    expect(nopixels.discovery.unavailable).toEqual([
      "ads_pixels: Meta refused reading the ads pixels of ad account act_1234567890: (#200) Requires business_management permission to manage the object",
      "ads_pixel_stats: it reads the ads pixels: Meta refused reading the ads pixels of ad account act_1234567890: (#200) Requires business_management permission to manage the object",
    ]);
  });

  it("lists and syncs Meta Ads catalog product insights only when chosen", () => {
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const token = (word = "") =>
      "metaTest" + word + "0".repeat(28 - word.length) + "4f2a";
    const off = tested({ metaAds: { apiKey: token(), adAccountIds: [] } });
    expect(keys(off)).not.toHaveProperty("ad_insights_product_daily");
    const on = tested({
      metaAds: { apiKey: token(), adAccountIds: [], productInsights: true },
    });
    expect(on.config.metaAds.productInsights).toBe(true);
    expect(keys(on).ad_insights_product_daily).toBe("ad_id+date+product_id");
    // product_id joins nothing: the same links as every insights table.
    expect(links(on, "ad_insights_product_daily")).toEqual([
      "ad_id>ads.ad_id",
      "ad_set_id>ad_sets.ad_set_id",
      "campaign_id>campaigns.campaign_id",
      "account_id>ad_accounts.account_id",
    ]);
    expect(
      refusal(
        call("POST", `${base()}/connectors:test`, {
          config: {
            metaAds: {
              apiKey: token("noproducts"),
              adAccountIds: [],
              productInsights: true,
            },
          },
        }),
      ).message,
    ).toBe(
      "Meta refused reading the catalog product insights of ad account act_1234567890: (#100) Param breakdowns[0] must be one of {age, gender, country, publisher_platform, platform_position}; turn off Catalog product insights to read the rest without them",
    );
    // Without the choice, the same token tests clean.
    expect(
      tested({ metaAds: { apiKey: token("noproducts"), adAccountIds: [] } })
        .discovery.tables.length,
    ).toBe(17);

    const c = create(
      { metaAds: { apiKey: token(), productInsights: true } },
      "Meta Ads products",
    );
    expect(c.config).toMatchObject({ metaAds: { productInsights: true } });
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    const products = read.tables!.find(
      (t) => t.name === "ad_insights_product_daily",
    )!;
    expect(products).toMatchObject({
      rowCount: "61240",
      primaryKey: ["ad_id", "date", "product_id"],
    });
    expect(products.columns!.map((col) => col.name)).toEqual(
      expect.arrayContaining([
        "product_id",
        "attribution_setting",
        "purchases_7d_click",
        "purchase_value_1d_view",
      ]),
    );
    // meta_ads.go's order: each action metric, then each by window.
    const names = products.columns!.map((col) => col.name);
    expect(
      names.slice(names.indexOf("purchases"), names.indexOf("purchases") + 7),
    ).toEqual([
      "purchases",
      "purchase_value",
      "add_to_cart",
      "initiate_checkout",
      "landing_page_views",
      "purchases_1d_click",
      "purchases_7d_click",
    ]);
    expect(names.at(-1)).toBe("landing_page_views_1d_view");
  });

  it("checks a Google Ads credential, settles its accounts as google_ads.go does, and syncs its tables", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // An OAuth client's grant, built here, never a real one.
    const user = (word = "") =>
      JSON.stringify({
        type: "authorized_user",
        client_id: "48210-mock.apps.googleusercontent.com",
        client_secret: "mock-client-" + word,
        refresh_token: "mock-refresh-" + word,
      });
    const ads = (extra: object = {}) => ({
      googleAds: { credentialsJson: user(), ...extra },
    });
    for (const credentialsJson of [
      "",
      "not json",
      '{"type":"authorized_user","client_id":"x"}',
    ])
      expect(test({ googleAds: { credentialsJson } })).toEqual({
        status: 400,
        message:
          "paste a service account's JSON key, or the OAuth client ID, client secret and refresh token (authorized-user JSON)",
      });
    expect(test(ads({ customerIds: ["123-456-789"] })).message).toBe(
      'a Google Ads customer ID is 10 digits, such as 123-456-7890: "123-456-789" is not one',
    );
    expect(test(ads({ loginCustomerId: "mcc" })).message).toBe(
      'a Google Ads customer ID is 10 digits, such as 123-456-7890: "mcc" is not one',
    );
    expect(
      test(
        ads({
          customerIds: Array.from({ length: 51 }, (_, i) =>
            String(1000000000 + i),
          ),
        }),
      ).message,
    ).toBe("choose at most 50 Google Ads accounts");
    for (const historyStart of ["14/12/2024", "2025-02-30"])
      expect(test(ads({ historyStart })).message).toBe(
        "enter the first day of history as YYYY-MM-DD",
      );
    for (const historyStart of ["1999-12-31", "2999-01-01"])
      expect(test(ads({ historyStart })).message).toBe(
        "the first day of history must be between 2000-01-01 and today",
      );
    for (const recentDays of [29, 1131, 45.5])
      expect(test(ads({ recentDays })).message).toBe(
        "keep between 30 and 1130 days of the detailed reports",
      );
    expect(test(ads({ developerToken: "x" })).message).toBe(
      "this connector takes only its credential, its login customer ID, its account IDs, the first day of history to keep and the days of detailed reports to keep",
    );

    // The credential, by the header's words.
    const rejected = call("POST", `${base()}/connectors:test`, {
      config: ads({ credentialsJson: user("bad") }),
    });
    expect(refusal(rejected).message).toMatch(
      /^Google rejected the refresh token: it was revoked, went unused for six months/,
    );
    expect(
      test(ads({ credentialsJson: googleKey({ client_email: "bad@x.iam" }) }))
        .message,
    ).toBe(
      "Google rejected this service account key: the key, or its service account, was deleted or disabled; create a new JSON key and paste it",
    );
    expect(test(ads({ credentialsJson: user("apioff") })).message).toBe(
      "enable the Google Ads API in the Google Cloud project of this credential (APIs & Services › Library › Google Ads API)",
    );
    expect(test(ads({ credentialsJson: user("testaccess") })).message).toBe(
      "the Google Cloud project of this credential has Test access to the Google Ads API only; apply for Explorer access on its Google Ads API page in Cloud Console",
    );
    expect(test(ads({ credentialsJson: user("noaccounts") })).message).toBe(
      "this Google account or service account is a user of no Google Ads account; add it under Admin › Access and security in Google Ads",
    );

    // The accounts: chosen ones checked, none chosen settled and stored.
    expect(test(ads({ loginCustomerId: "777-777-7777" })).message).toBe(
      "777-777-7777 is not an account this credential is a user of; use the manager account it was added to",
    );
    expect(test(ads({ customerIds: ["1111111111"] })).message).toBe(
      "111-111-1111 is a manager account: set it as the login customer ID and choose the client accounts under it",
    );
    expect(test(ads({ customerIds: ["9999999999"] })).message).toBe(
      "the credential can't read Google Ads account 999-999-9999; set the manager account (login customer ID) it reaches 999-999-9999 through, or add the credential to the account",
    );
    expect(
      test(ads({ loginCustomerId: "1111111111", customerIds: ["2222222222"] }))
        .message,
    ).toBe(
      "the credential can't reach Google Ads account 222-222-2222 through manager account 111-111-1111; check the account IDs and the login customer ID",
    );
    expect(
      test(ads({ loginCustomerId: "1111111111", customerIds: ["5555555555"] }))
        .message,
    ).toBe(
      "Google Ads account 555-555-5555 is cancelled or not set up; remove it from the accounts",
    );
    const twoYears = new Date();
    twoYears.setUTCFullYear(twoYears.getUTCFullYear() - 2);
    const direct = tested(ads());
    expect(direct.config).toEqual({
      googleAds: {
        credentialsJson: "",
        customerIds: ["2222222222"],
        historyStart: twoYears.toISOString().slice(0, 10),
      },
    });
    expect(direct.discovery.warnings ?? []).toEqual([]);
    const managed = tested(
      ads({ loginCustomerId: "111-111-1111", historyStart: "2000-01-01" }),
    );
    expect(managed.config.googleAds).toMatchObject({
      loginCustomerId: "1111111111",
      customerIds: ["3333333333", "4444444444"],
    });
    expect(managed.discovery.warnings).toEqual([
      expect.stringMatching(
        /^Google Ads keeps daily data for 37 months: days before \d{4}-\d{2}-\d{2} can't be read, and are kept only from earlier syncs$/,
      ),
    ]);
    expect(
      tested(ads({ credentialsJson: user("sandbox") })).discovery.warnings,
    ).toEqual([
      "Google Ads test accounts serve no ads, so their reports have no metrics",
    ]);
    expect(keys(direct)).toMatchObject({
      customers: "customer_id",
      ads: "ad_group_id+ad_id",
      asset_groups: "asset_group_id",
      labels: "label_id",
      campaign_labels: "campaign_id+label_id",
      ad_labels: "ad_group_id+ad_id+label_id",
      campaign_daily: "campaign_id+date",
      ad_daily: "ad_group_id+ad_id+date",
      keyword_daily: "ad_group_id+criterion_id+date",
      search_terms_daily:
        "ad_group_id+keyword_criterion_id+search_term+match_type+date",
      pmax_search_terms_daily: "campaign_id+search_term+date",
      shopping_product_daily: "campaign_id+ad_group_id+product_item_id+date",
      campaign_assets: "campaign_id+asset_id+field_type",
      campaign_budgets: "budget_id+date",
      campaign_device_daily: "campaign_id+device+date",
      geographic_daily:
        "campaign_id+country_criterion_id+location_type+region_criterion_id+date",
      campaign_audience_daily: "campaign_id+criterion_id+date",
      clicks: "gclid_sha256+date",
      change_events: "event_id+date",
    });
    expect(links(direct, "campaign_audience_daily")).toEqual([
      "customer_id>customers.customer_id",
      "campaign_id>campaign_audiences.campaign_id",
      "criterion_id>campaign_audiences.criterion_id",
    ]);
    expect(links(direct, "ad_daily")).toEqual([
      "customer_id>customers.customer_id",
      "ad_group_id>ads.ad_group_id",
      "ad_id>ads.ad_id",
    ]);
    expect(links(direct, "keyword_daily")).toEqual([
      "customer_id>customers.customer_id",
      "ad_group_id>keywords.ad_group_id",
      "criterion_id>keywords.criterion_id",
    ]);
    expect(links(direct, "asset_groups")).toEqual([
      "customer_id>customers.customer_id",
      "campaign_id>campaigns.campaign_id",
    ]);
    expect(links(direct, "keyword_labels")).toEqual([
      "customer_id>customers.customer_id",
      "ad_group_id>keywords.ad_group_id",
      "criterion_id>keywords.criterion_id",
      "label_id>labels.label_id",
    ]);
    expect(links(direct, "conversions_daily")).toEqual([
      "customer_id>customers.customer_id",
      "campaign_id>campaigns.campaign_id",
      "conversion_action_id>conversion_actions.conversion_action_id",
    ]);

    // On Free too; the credential never comes back.
    const secret = user("free-plan");
    const c = create(ads({ credentialsJson: secret }), "Ads", GLOBEX);
    expect(c.secretHint).toBe("OAuth client …8210");
    expect(c.config).toEqual({
      googleAds: {
        credentialsJson: "",
        customerIds: ["2222222222"],
        historyStart: twoYears.toISOString().slice(0, 10),
      },
    });
    expect(
      create(ads({ credentialsJson: googleKey() }), "Ads key").secretHint,
    ).toBe("foundry@acme-data.iam.gserviceaccount.com…9f3a");
    // Days of detailed reports are kept, 90 (the default) as none.
    expect(
      (create(ads({ recentDays: 400 }), "Ads 400").config as any).googleAds,
    ).toMatchObject({ recentDays: 400 });
    expect(
      (create(ads({ recentDays: 90 }), "Ads 90").config as any).googleAds,
    ).not.toHaveProperty("recentDays");
    syncOf(c.id, GLOBEX);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base(GLOBEX)}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name).sort()).toEqual([
      "ad_daily",
      "ad_group_daily",
      "ad_group_labels",
      "ad_groups",
      "ad_labels",
      "ads",
      "asset_groups",
      "assets",
      "bidding_strategies",
      "campaign_assets",
      "campaign_audience_daily",
      "campaign_audiences",
      "campaign_budgets",
      "campaign_daily",
      "campaign_device_daily",
      "campaign_labels",
      "campaigns",
      "change_events",
      "clicks",
      "conversion_actions",
      "conversions_daily",
      "customers",
      "geographic_daily",
      "keyword_daily",
      "keyword_labels",
      "keywords",
      "labels",
      "pmax_search_terms_daily",
      "recommendations",
      "search_terms_daily",
      "shopping_product_daily",
    ]);
    expect(
      JSON.stringify(call("GET", `${base(GLOBEX)}/connectors`).body),
    ).not.toContain("free-plan");
  });

  it("checks an Amazon seller's app, says which roles it lacks, warns of a long first read, and keeps the secret pair only together", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // Built here, so no fixture is a whole credential.
    const clientId = "amzn1.application-oa2-client." + "0123abcd",
      secret = (word = "") => "amzn1.oa2-cs.v1." + word + "s3cr3t",
      token = (word = "") => "Atzr|" + word + "IwEBIrefresh9f2a";
    const seller = (extra: Record<string, unknown> = {}) => ({
      amazonSeller: {
        region: "eu",
        clientId,
        clientSecret: secret(),
        refreshToken: token(),
        ...extra,
      },
    });
    for (const [extra, message] of [
      [
        { region: "us" },
        "choose the region you sell in: na (North America and Brazil), eu (Europe, Middle East, India and Africa) or fe (Far East)",
      ],
      [
        { clientId: "amzn1.sp.solution.abc" },
        "that is the app's ID; copy the LWA client identifier under View LWA credentials (amzn1.application-oa2-client.…)",
      ],
      [
        { clientId: "" },
        "enter the app's LWA client identifier (amzn1.application-oa2-client.…)",
      ],
      [
        { marketplaceIds: ["ATVPDKIKX0DER"] },
        '"ATVPDKIKX0DER" is not a marketplace of the eu region',
      ],
      [
        { historyStart: "01/06/2022" },
        "enter the history start as a date, YYYY-MM-DD",
      ],
      [
        { historyStart: "2026-10-19" },
        "the history start can't be in the future",
      ],
      [
        { historyStart: "2014-12-31" },
        "the history start can't be before 2015-01-01",
      ],
      [
        { clientSecret: "", refreshToken: "" },
        "enter the app's client secret and the refresh token",
      ],
      [
        { refreshToken: "" },
        "enter the client secret and the refresh token together: a change to either needs both",
      ],
      [
        { clientSecret: "sk_live_x" },
        "enter the app's LWA client secret (amzn1.oa2-cs.v1.…), under View LWA credentials",
      ],
      [
        { refreshToken: "Atza|x" },
        "enter the refresh token Seller Central shows when you authorize the app (Atzr|…)",
      ],
    ] as const)
      expect(test(seller(extra))).toEqual({ status: 400, message });
    expect(test(seller({ refreshToken: token("bad") }))).toEqual({
      status: 400,
      message:
        "Amazon rejected the refresh token; authorize the app again in Seller Central › Apps and Services › Develop Apps and enter the new token with the client secret",
    });
    expect(test(seller({ clientSecret: secret("expired") })).message).toBe(
      "Amazon rejected the app's client id or secret. Amazon requires a new client secret every 180 days: rotate it under View LWA credentials and enter it here with the refresh token",
    );
    expect(test(seller({ marketplaceIds: ["A1805IZSGTT6HS"] })).message).toBe(
      "the seller doesn't sell in marketplace A1805IZSGTT6HS (NL); choose another",
    );

    // Every marketplace of five: two years of reports outlast an attempt.
    const all = tested(seller({ region: " EU " }));
    expect(all.config).toEqual({
      amazonSeller: {
        region: "eu",
        marketplaceIds: [],
        clientId,
        clientSecret: "",
        refreshToken: "",
        historyStart: "2024-10-18",
      },
    });
    expect(keys(all)).toMatchObject({
      order_items: "amazon_order_id+sku+line",
      transactions: "transaction_id+line",
      sales_traffic_asin_daily: "marketplace_id+date+asin",
    });
    expect(links(all, "transactions")).toEqual([
      "financial_event_group_id>financial_event_groups.financial_event_group_id",
    ]);
    expect(all.discovery.warnings).toEqual([
      "a full read asks Amazon for about 108 reports, which takes about 1.7 hours at Amazon's pace of one a minute: longer than one 2-hour sync attempt, so it may never finish. Choose a later history start, or on a local install raise foundry.sync.timeout",
    ]);
    const lacking = tested(
      seller({
        refreshToken: token("nofinance"),
        marketplaceIds: ["A1PA6795UKMFR9"],
        historyStart: "2022-06-01",
      }),
    );
    expect(lacking.discovery.unavailable).toEqual([
      "transactions: the app lacks the Finance and Accounting role: add it to the app in Seller Central, authorize the app again and enter the new refresh token",
      "financial_event_groups: the app lacks the Finance and Accounting role: add it to the app in Seller Central, authorize the app again and enter the new refresh token",
      "settlement_lines: the app lacks the Finance and Accounting role: add it to the app in Seller Central, authorize the app again and enter the new refresh token",
    ]);
    expect(lacking.discovery.warnings).toEqual([
      "Amazon serves transactions, payouts and sales and traffic for the last 2 years and settlement reports for the last 90 days, whatever the history start; what earlier syncs read before then is kept, and orders older than 2 years come from Amazon's archived-orders report",
      "a full read asks Amazon for about 137 reports, which takes about 2.2 hours at Amazon's pace of one a minute: longer than one 2-hour sync attempt, so it may never finish. Choose a later history start, or on a local install raise foundry.sync.timeout",
    ]);

    const c = create(seller({ marketplaceIds: ["A1PA6795UKMFR9"] }));
    expect(c.secretHint).toBe("Atzr|…9f2a");
    const patch = (config: unknown) =>
      call("PATCH", `${base()}/connectors/${c.id}`, { name: c.name, config });
    // Both blank keep the pair; one alone is refused; another app's or
    // region's settings take the pair again.
    expect(
      ok<{ connector: Connector }>(
        patch(
          seller({
            marketplaceIds: ["A1PA6795UKMFR9", "A13V1IB3VIYZZH"],
            clientSecret: "",
            refreshToken: "",
          }),
        ),
      ).connector.config,
    ).toMatchObject({
      amazonSeller: {
        marketplaceIds: ["A13V1IB3VIYZZH", "A1PA6795UKMFR9"],
        clientSecret: "",
      },
    });
    expect(refusal(patch(seller({ refreshToken: "" }))).message).toBe(
      "enter the client secret and the refresh token together: a change to either needs both",
    );
    expect(
      refusal(
        patch(
          seller({
            region: "na",
            clientSecret: "",
            refreshToken: "",
          }),
        ),
      ).message,
    ).toBe(
      "these settings connect to a different server; enter the credential again",
    );
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).toContain("sales_traffic_daily");
    const listed = JSON.stringify(call("GET", `${base()}/connectors`).body);
    expect(listed).not.toContain(secret());
    expect(listed).not.toContain(token());
    expect(read.tables!.map((t) => t.name)).not.toContain("storage_fees");
  });

  it("lists Amazon's optional tables only once chosen, with the backend's checks", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const seller = (extra: Record<string, unknown> = {}, word = "") => ({
      amazonSeller: {
        region: "eu",
        clientId: "amzn1.application-oa2-client." + "0123abcd",
        clientSecret: "amzn1.oa2-cs.v1." + "s3cr3t",
        refreshToken: "Atzr|" + word + "IwEBIrefresh9f2a",
        marketplaceIds: ["A1PA6795UKMFR9"],
        historyStart: "2026-01-01",
        ...extra,
      },
    });
    expect(test(seller({ extraTables: ["orders"] })).message).toBe(
      '"orders" is no table this connector can add: choose transaction_breakdowns, fba_fee_estimates, fba_inventory_ledger, storage_fees, long_term_storage_fees, storage_overage_fees, reimbursements, removal_orders, removal_shipments, stranded_inventory, replacements, seller_feedback, seller_performance or vat_transactions',
    );
    expect(
      test(seller({ extraTables: ["storage_fees"], reportMonths: 19 })).message,
    ).toBe("the report streams read 1 to 18 months back");
    const chosen = tested(
      seller(
        {
          extraTables: [
            "seller_performance",
            "transaction_breakdowns",
            "replacements",
            "fba_inventory_ledger",
            "storage_fees",
          ],
          reportMonths: 6,
        },
        "noinsights",
      ),
    );
    expect(chosen.config.amazonSeller).toMatchObject({
      extraTables: [
        "transaction_breakdowns",
        "fba_inventory_ledger",
        "storage_fees",
        "replacements",
        "seller_performance",
      ],
      reportMonths: 6,
    });
    expect(keys(chosen)).toMatchObject({
      transaction_breakdowns: "transaction_id+line+breakdown",
      fba_inventory_ledger: "date+location+fnsku+msku+disposition+store",
      storage_fees: "month+fnsku+fulfillment_center",
    });
    expect(chosen.discovery.unavailable).toEqual([
      "replacements: Amazon reports replacements only in North America and India",
      "seller_performance: the app lacks the Selling Partner Insights role: add it to the app in Seller Central, authorize the app again and enter the new refresh token",
    ]);
    // VAT transactions take a role of their own, in the stores Amazon
    // reports VAT for, and at least 2 months whatever is chosen.
    const vat = (extra: Record<string, unknown> = {}, word = "") =>
      tested(seller({ extraTables: ["vat_transactions"], ...extra }, word));
    expect(keys(vat())).toMatchObject({
      vat_transactions:
        "activity_transaction_id+transaction_type+transaction_event_id+seller_sku",
    });
    expect(vat({}, "notax").discovery.unavailable).toEqual([
      "vat_transactions: the app lacks the Tax Invoicing role: add it to the app in Seller Central, authorize the app again and enter the new refresh token",
    ]);
    expect(
      vat({ region: "na", marketplaceIds: [] }).discovery.unavailable,
    ).toEqual([
      "vat_transactions: Amazon reports VAT transactions only for Belgium, France, Germany, Ireland, Italy, the Netherlands, Poland, Spain, Sweden, the UK, Saudi Arabia and the UAE",
    ]);
    const reports = (extraTables: string[]) =>
      Number(
        /about (\d+) reports/.exec(
          tested(
            seller({
              historyStart: "",
              marketplaceIds: [],
              extraTables,
              reportMonths: 1,
            }),
          ).discovery.warnings[0],
        )![1],
      );
    expect(reports(["vat_transactions"]) - reports(["storage_fees"])).toBe(1);
    // Months go only with a dated stream, and 3 is the default.
    expect(
      tested(seller({ extraTables: ["stranded_inventory"], reportMonths: 6 }))
        .config.amazonSeller,
    ).not.toHaveProperty("reportMonths");
    expect(
      tested(seller({ extraTables: ["storage_fees"], reportMonths: 3 })).config
        .amazonSeller,
    ).not.toHaveProperty("reportMonths");
    // Each stream's reports count toward a long first read: 18 months of
    // every dated stream from two years back.
    const deep = tested(
      seller({
        historyStart: "",
        marketplaceIds: [],
        extraTables: [
          "storage_fees",
          "long_term_storage_fees",
          "storage_overage_fees",
          "reimbursements",
          "removal_orders",
          "removal_shipments",
          "seller_feedback",
        ],
        reportMonths: 18,
      }),
    );
    expect(deep.discovery.warnings).toEqual([
      "a full read asks Amazon for about 234 reports, which takes about 3.8 hours at Amazon's pace of one a minute: longer than one 2-hour sync attempt, so it may never finish. Choose a later history start, or on a local install raise foundry.sync.timeout",
    ]);
  });

  it("checks an eBay keyset, says which scopes a token lacks and when Finances needs a signing key, and keeps the secrets only together", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    // Built here, so no fixture is a whole credential.
    const clientId = "Acme-Foundry-PRD-" + "0a1b2c3d",
      cert = (word = "") => "PRD-" + word + "c3rt0a1b",
      token = (word = "") => "v^1.1#i^1#" + word + "mockrefresh9f2a";
    const seller = (extra: Record<string, unknown> = {}) => ({
      ebay: {
        clientId,
        clientSecret: cert(),
        refreshToken: token(),
        ...extra,
      },
    });
    for (const [extra, message] of [
      [
        { clientId: "" },
        "enter the keyset's App ID (Client ID), under Application Keys",
      ],
      [
        { clientId: "Acme-Foundry-SBX-0a1b" },
        "that is a Sandbox App ID; enter your Production keyset's App ID",
      ],
      [
        { historyStart: "01/06/2025" },
        "enter the history start as a date, YYYY-MM-DD",
      ],
      [
        { historyStart: "2026-10-19" },
        "the history start can't be in the future",
      ],
      [
        { historyStart: "2014-12-31" },
        "the history start can't be before 2015-01-01",
      ],
      [
        { clientSecret: "", refreshToken: "" },
        "enter the keyset's Cert ID and the refresh token",
      ],
      [
        { refreshToken: "" },
        "enter the Cert ID and the refresh token together: a change to any secret needs both",
      ],
      [
        { clientSecret: "SBX-0a1b" },
        "that is a Sandbox Cert ID; enter your Production keyset's Cert ID",
      ],
      [
        { refreshToken: "AgAAAA" + "x".repeat(30) },
        "that is an Auth'n'Auth token; enter the OAuth refresh token (v^1.1#…) eBay's authorization code grant gives",
      ],
      [
        { refreshToken: "v^1.1#short" },
        "enter the OAuth refresh token (v^1.1#…) eBay's authorization code grant gives",
      ],
      [
        { signingPrivateKey: "mock-key" },
        "enter the signing key's private key and its JWE together",
      ],
      [
        { signingPrivateKey: "mock-bad-key", signingJwe: "a.b.c.d.e" },
        "the signing key isn't a private key eBay's Key Management API made; paste its privateKey as returned",
      ],
      [
        { signingPrivateKey: "mock-key", signingJwe: "a.b.c" },
        "enter the signing key's JWE as the Key Management API returned it (five parts joined by dots)",
      ],
    ] as const)
      expect(test(seller(extra))).toEqual({ status: 400, message });
    expect(test(seller({ refreshToken: token("bad") }))).toEqual({
      status: 400,
      message:
        "eBay rejected the refresh token: it lasts 18 months and ends when the seller changes their eBay username or password, and the token eBay's User Tokens page shows is only an access token. Get a new one with eBay's authorization code grant and enter it with the Cert ID",
    });
    expect(test(seller({ clientSecret: cert("bad") })).message).toBe(
      "eBay rejected the App ID or Cert ID; copy both from the Production keyset under Application Keys",
    );

    const all = tested(seller());
    expect(all.config).toEqual({
      ebay: {
        clientId,
        clientSecret: "",
        refreshToken: "",
        signingPrivateKey: "",
        signingJwe: "",
        historyStart: "2024-10-18",
      },
    });
    expect(all.discovery.unavailable).toEqual([]);
    expect(all.discovery.warnings ?? []).toEqual([]);
    expect(Object.keys(keys(all))).toHaveLength(17);
    expect(keys(all)).toMatchObject({
      orders: "order_id",
      transactions: "transaction_key",
      transaction_fees: "transaction_key+line_item_id+fee_index",
      feedback_rating_summary: "rating_type+user_role+period_days",
    });
    expect(links(all, "transactions")).toEqual([
      "order_id>orders.order_id",
      "payout_id>payouts.payout_id",
    ]);
    expect(links(all, "transaction_fees")).toEqual([
      "transaction_key>transactions.transaction_key",
      "line_item_id>order_line_items.line_item_id",
    ]);
    // A token without sell.finances, a history start before eBay's two
    // years: no link to payouts, and the warning.
    const lacking = tested(
      seller({ refreshToken: token("nofinance"), historyStart: "2023-06-01" }),
    );
    const lacks =
      ": the refresh token lacks the https://api.ebay.com/oauth/api_scope/sell.finances scope; grant it to the keyset and enter a new refresh token";
    expect(lacking.discovery.unavailable).toEqual(
      ["transactions", "transaction_fees", "payouts", "seller_funds"].map(
        (t) => t + lacks,
      ),
    );
    expect(lacking.discovery.warnings).toEqual([
      "the history start is before what eBay serves: orders are read from 2024-10-18, returns, cancellations, inquiries and payment disputes from 2025-04-18, and Finances from 2023-06-01",
    ]);
    expect(
      tested(seller({ historyStart: "2016-01-01" })).discovery.warnings[0],
    ).toContain("and Finances from 2021-10-18");
    // A seller in the EU reads Finances only with a signing key.
    const unsigned = tested(seller({ refreshToken: token("euseller") }));
    expect(unsigned.discovery.unavailable).toEqual(
      ["transactions", "transaction_fees", "payouts", "seller_funds"].map(
        (t) =>
          t +
          ": eBay requires signed Finances requests for sellers in the EU and the UK; create a signing key with eBay's Key Management API and enter its private key and JWE",
      ),
    );
    const signed = {
      refreshToken: token("euseller"),
      signingPrivateKey: "mock-key",
      signingJwe: "a.b.c.d.e",
    };
    expect(tested(seller(signed)).discovery.unavailable).toEqual([]);

    const c = create(seller(signed));
    expect(c.secretHint).toBe("v^1.1#…9f2a");
    const patch = (config: unknown) =>
      call("PATCH", `${base()}/connectors/${c.id}`, { name: c.name, config });
    const blank = { clientSecret: "", refreshToken: "" };
    // Every secret blank keeps them all, the signing key too; one alone is
    // refused; another App ID takes them again.
    expect(
      ok<{ connector: Connector }>(
        patch(seller({ ...blank, historyStart: "2025-01-01" })),
      ).connector.config,
    ).toMatchObject({
      ebay: { historyStart: "2025-01-01", clientSecret: "" },
    });
    expect(refusal(patch(seller({ refreshToken: "" }))).message).toBe(
      "enter the Cert ID and the refresh token together: a change to any secret needs both",
    );
    expect(
      refusal(patch(seller({ ...blank, clientId: "Other-App-PRD-0a1b" })))
        .message,
    ).toBe(
      "these settings connect to a different server; enter the credential again",
    );
    // Another refresh token is taken for the same seller alone.
    expect(
      refusal(patch(seller({ refreshToken: token("otherseller") }))),
    ).toEqual({
      status: 400,
      message:
        "this refresh token reads another eBay seller; create a new connection for that seller",
    });
    ok(
      patch(
        seller({
          ...signed,
          refreshToken: token("eusellerrenewed"),
          historyStart: "2025-01-01",
        }),
      ),
    );
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).toContain("payouts");
    const listed = JSON.stringify(call("GET", `${base()}/connectors`).body);
    expect(listed).not.toContain(cert());
    expect(listed).not.toContain(token("euseller"));
    expect(listed).not.toContain("mock-key");
  });

  it("checks a Power BI app, lists its models' tables and says why it can't read the rest", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const secret = (word = "") =>
      "pBi8Q~" + word + "x".repeat(32 - word.length);
    const finance = "aaaaaaaa-1111-4111-8111-000000000001";
    const app = (extra: object = {}) => ({
      powerbi: {
        tenantId: " Contoso.onmicrosoft.com ",
        clientId: "00000000-0000-0000-0000-0000000000B1",
        clientSecret: ` ${secret()}\n`,
        ...extra,
      },
    });
    for (const clientSecret of ["", "short", "pBi8Q~ 0123456789abcdef"])
      expect(test(app({ clientSecret })).message).toBe(
        "paste the client secret's value (not its ID) from the app registration's Certificates & secrets",
      );
    expect(test(app({ tenantId: "contoso" })).message).toBe(
      "enter the directory (tenant) ID from the app registration's Overview",
    );
    expect(test(app({ clientId: "my-app" })).message).toBe(
      "enter the application (client) ID from the app registration's Overview",
    );
    expect(test(app({ workspaces: ["Finance"] })).message).toMatch(
      /^enter each workspace as its ID, or its address in Power BI/,
    );
    expect(test(app({ clientSecret: secret("bad") }))).toEqual({
      status: 400,
      message:
        "Microsoft rejected this client secret; check it and paste it again",
    });
    expect(test(app({ clientSecret: secret("nosp") })).message).toMatch(
      /Service principals can call Fabric public APIs/,
    );
    expect(test(app({ clientSecret: secret("viewer") })).message).toMatch(
      /^the app can read no semantic model: .*Finance \/ Revenue.*Contributor/,
    );
    expect(
      test(app({ workspaces: ["cccccccc-0000-0000-0000-000000000000"] }))
        .message,
    ).toBe(
      "the app isn't in workspace cccccccc-0000-0000-0000-000000000000: add it as a Contributor (Manage access in the workspace), and check the ID",
    );
    expect(test(app({ tables: ["revenue__3f2a1b9c.Nope"] })).message).toBe(
      'table "revenue__3f2a1b9c.Nope" is not in the semantic models the app can read',
    );

    const all = tested(app());
    expect(all.config).toEqual({
      powerbi: {
        tenantId: "contoso.onmicrosoft.com",
        clientId: "00000000-0000-0000-0000-0000000000b1",
        clientSecret: "",
        workspaces: [],
        tables: [],
      },
    });
    expect(keys(all)).toEqual({
      semantic_models: "id",
      measures: "model_id+table+name",
      "pipeline__7c8d9e0f.Accounts": "AccountID",
      "pipeline__7c8d9e0f.Opportunities": "OpportunityID",
      "revenue__3f2a1b9c.Customers": "CustomerID",
      "revenue__3f2a1b9c.Invoices": "InvoiceID",
    });
    expect(links(all, "revenue__3f2a1b9c.Invoices")).toEqual([
      "CustomerID>revenue__3f2a1b9c.Customers.CustomerID",
    ]);
    expect(links(all, "measures")).toEqual(["model_id>semantic_models.id"]);
    const invoices = all.discovery.tables.find(
      (t: { name: string }) => t.name === "revenue__3f2a1b9c.Invoices",
    );
    expect(invoices.estimatedRows).toBe("1240");
    expect(invoices.columns[2]).toEqual({
      name: "Amount",
      type: "Decimal",
      nullable: true,
    });
    expect(all.discovery.unavailable).toEqual([
      "Finance / Payroll: it has row-level security, under which Power BI lets no app query a model",
    ]);
    // A workspace's address is its ID; one workspace reads only its models.
    const one = tested(
      app({ workspaces: [`https://app.powerbi.com/groups/${finance}/list`] }),
    );
    expect(one.config.powerbi.workspaces).toEqual([finance]);
    expect(Object.keys(keys(one))).toEqual([
      "semantic_models",
      "measures",
      "revenue__3f2a1b9c.Customers",
      "revenue__3f2a1b9c.Invoices",
    ]);

    const c = create(
      app({ tables: ["revenue__3f2a1b9c.Customers", "measures"] }),
    );
    expect(c.secretHint).toBe("pBi…");
    expect(JSON.stringify(c)).not.toContain(secret());
    // A kept secret goes only to the tenant and app it was entered for.
    expect(
      refusal(
        call("PATCH", `${base()}/connectors/${c.id}`, {
          name: c.name,
          config: app({
            tenantId: "fabrikam.onmicrosoft.com",
            clientSecret: "",
          }),
        }),
      ).message,
    ).toBe(
      "these settings connect to a different server; enter the credential again",
    );
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => `${t.name}:${t.rowCount}`)).toEqual([
      "measures:3",
      "revenue__3f2a1b9c.Customers:48",
    ]);
  });

  it("checks a Microsoft 365 app, lists its tables, says which permission it lacks and keeps its documents", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const secret = (word = "") =>
      "abC8Q~" + word + "x".repeat(32 - word.length);
    const app = (extra: object = {}) => ({
      microsoft365: {
        tenantId: " Contoso.onmicrosoft.com ",
        clientId: "00000000-0000-0000-0000-00000000000A",
        clientSecret: ` ${secret()}\n`,
        ...extra,
      },
    });
    for (const clientSecret of ["", "short", "abC8Q~ 0123456789abcdef"])
      expect(test(app({ clientSecret })).message).toBe(
        "paste the client secret's value (not its ID) from the app registration's Certificates & secrets",
      );
    expect(test(app({ tenantId: "contoso" })).message).toBe(
      "enter the directory (tenant) ID from the app registration's Overview",
    );
    expect(test(app({ clientId: "my-app" })).message).toBe(
      "enter the application (client) ID from the app registration's Overview",
    );
    for (const site of [
      "http://contoso.sharepoint.com/sites/a",
      "https://contoso.example.com/sites/a",
      "sales",
    ])
      expect(test(app({ sites: [site] })).message).toMatch(
        /^enter each site as its address/,
      );
    expect(
      test(app({ sites: ["https://contoso-my.sharepoint.com/personal/ada"] }))
        .message,
    ).toMatch(/is a OneDrive; read OneDrive instead/);
    expect(test(app({ clientSecret: secret("bad") }))).toEqual({
      status: 400,
      message:
        "Microsoft rejected this client secret; check it and paste it again",
    });
    expect(test(app({ tenantId: "missing.onmicrosoft.com" })).message).toBe(
      "Microsoft has no tenant missing.onmicrosoft.com; check the directory (tenant) ID",
    );
    expect(
      test(app({ sites: ["https://contoso.sharepoint.com/sites/missing"] }))
        .message,
    ).toMatch(
      /^the app can't read site https:\/\/contoso\.sharepoint\.com\/sites\/missing/,
    );
    expect(
      test(app({ clientSecret: secret("nousers"), oneDrive: true })).message,
    ).toMatch(/^reading OneDrive needs the User\.Read\.All/);

    const all = tested(
      app({
        sites: [
          "https://Contoso.SharePoint.com/sites/Sales/",
          "https://contoso.sharepoint.com/sites/sales",
        ],
      }),
    );
    expect(all.config).toEqual({
      microsoft365: {
        tenantId: "contoso.onmicrosoft.com",
        clientId: "00000000-0000-0000-0000-00000000000a",
        clientSecret: "",
        sites: ["https://contoso.sharepoint.com/sites/sales"],
        oneDrive: false,
        teams: false,
      },
    });
    const list = Object.keys(keys(all)).find((t) => t.startsWith("list_"))!;
    expect(list).toMatch(/^list_customers__[0-9a-f]{8}$/);
    expect(keys(all)).toEqual({
      sites: "site_id",
      drives: "drive_id",
      files: "file_id",
      users: "user_id",
      groups: "group_id",
      group_members: "group_id+member_id",
      [list]: "item_id",
    });
    expect(links(all, "files")).toEqual([
      "drive_id>drives.drive_id",
      "site_id>sites.site_id",
    ]);
    expect(
      tested(app({ clientSecret: secret("nousers") })).discovery.unavailable,
    ).toEqual(["users: needs User.Read.All"]);
    expect(
      tested(app({ clientSecret: secret("nogroups") })).discovery.unavailable,
    ).toEqual([
      "groups: needs GroupMember.Read.All",
      "group_members: needs GroupMember.Read.All",
    ]);
    const selected = tested(app({ clientSecret: secret("selected") }));
    expect(Object.keys(keys(selected))).toEqual([
      "users",
      "groups",
      "group_members",
    ]);
    expect(selected.discovery.unavailable[0]).toBe(
      "sites: needs Sites.Read.All to list every site; with Sites.Selected, name the sites it was granted",
    );

    const c = create(app({ oneDrive: true }));
    expect(c.secretHint).toBe("abC…");
    expect(JSON.stringify(c)).not.toContain(secret());
    // A kept secret goes only to the tenant and app it was entered for.
    expect(
      refusal(
        call("PATCH", `${base()}/connectors/${c.id}`, {
          name: c.name,
          config: app({
            tenantId: "fabrikam.onmicrosoft.com",
            clientSecret: "",
          }),
        }),
      ).message,
    ).toBe(
      "these settings connect to a different server; enter the credential again",
    );
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).toEqual([
      "drives",
      "files",
      "group_members",
      "groups",
      list,
      "sites",
      "users",
    ]);
    const streams = documentStreams(
      {
        kind: "microsoft365",
        settings: {
          microsoft365: { tenantId: "t", clientId: "c", oneDrive: true },
        },
        secret: secret(),
        workspaceId: ACME,
      },
      new Date().toISOString(),
    );
    expect(
      streams.map((s) => [
        s.stream.name,
        s.stream.mediaType,
        s.documents!.length,
      ]),
    ).toEqual([
      ["files", "application/pdf", 3],
      ["files_text", "text/markdown", 2],
      ["onedrive", "application/pdf", 1],
      ["onedrive_text", "text/markdown", 1],
    ]);
    const note = streams[1]!.documents![0]!;
    expect(note.externalId).toMatch(/^b!mockSalesDocuments:01MOCK/);
    expect(note.text).toContain("Path: /Notes/Globex renewal.md\n");
    expect(String(streams[0]!.documents![0]!.text).startsWith("%PDF-")).toBe(
      true,
    );
    expect(
      documentStreams(
        {
          kind: "microsoft365",
          settings: { microsoft365: { tenantId: "t", clientId: "c" } },
          secret: secret(),
          workspaceId: ACME,
        },
        new Date().toISOString(),
      ).map((s) => s.stream.name),
    ).toEqual(["files", "files_text"]);
  });

  it("reads Microsoft Teams with Teams on: its tables, warnings and conversations", () => {
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config }));
    const secret = (word = "") =>
      "abC8Q~" + word + "x".repeat(32 - word.length);
    const app = (word = "", teams = true) => ({
      microsoft365: {
        tenantId: "contoso.onmicrosoft.com",
        clientId: "00000000-0000-0000-0000-00000000000a",
        clientSecret: secret(word),
        teams,
      },
    });
    const on = tested(app());
    expect(on.config.microsoft365.teams).toBe(true);
    expect(keys(on)).toMatchObject({
      teams: "team_id",
      team_members: "team_id+user_id",
      channels: "channel_id",
      channel_members: "channel_id+user_id",
      messages: "message_id",
      channel_days: "channel_day_id",
    });
    expect(links(on, "messages")).toEqual([
      "channel_id>channels.channel_id",
      "team_id>teams.team_id",
      "channel_day_id>channel_days.channel_day_id",
      "from_user_id>users.user_id",
    ]);
    expect(on.discovery.warnings || []).toEqual([]);
    expect(Object.keys(keys(tested(app("", false))))).not.toContain("teams");
    expect(
      refusal(
        call("POST", `${base()}/connectors:test`, { config: app("noteams") }),
      ).message,
    ).toBe(
      "reading Teams needs the Team.ReadBasic.All application permission, to list the teams; grant it with admin consent, or turn Teams off",
    );
    expect(tested(app("noinstall")).discovery.warnings).toEqual([
      "The Helix Foundry app isn't in team Support: add it to each team to read (the team's ••• › Manage team › Apps), then test again",
      "The Helix Foundry app isn't in private or shared channel Sales › #Deals: add it to each private or shared channel to read (the channel's ••• › Manage channel › Apps), then test again",
    ]);

    const src = (word = "") => ({
      kind: "microsoft365" as const,
      settings: { microsoft365: { tenantId: "t", clientId: "c", teams: true } },
      secret: secret(word),
      workspaceId: ACME,
    });
    const syncedAt = "2026-11-20T12:00:00.000Z";
    const streams = documentStreams(src(), syncedAt);
    expect(streams.map((s) => s.stream.name)).toEqual([
      "files",
      "files_text",
      "teams",
    ]);
    const days = streams[2]!.documents!;
    expect(streams[2]!.stream).toMatchObject({
      title: "Teams conversations",
      table: "channel_days",
      mediaType: "text/markdown",
    });
    // One of every three days of 90, per channel, newest first.
    expect(days.length).toBeGreaterThan(80);
    expect(days.every((d, i) => i === 0 || d.at <= days[i - 1]!.at)).toBe(true);
    const day = days[0]!;
    expect(day.externalId).toMatch(
      /^19:mock-[a-z-]+@thread\.tacv2\|2026-11-\d\d$/,
    );
    expect(day.title).toMatch(
      /^(Sales|Support) › #(General|Deals), 2026-11-\d\d$/,
    );
    expect(day.version).toMatch(/^1\|[0-9a-f]{40}$/);
    expect(String(day.text)).toMatch(
      /^# (Sales|Support) › #\w+, 2026-11-\d\d\n\nTeam: \w+\nChannel: #\w+ \((standard|private)\)\n\n\*\*[A-Z][a-z]+ [A-Z][a-z]+\*\* 09:\d\d: .+\n {2}- \*\*/,
    );
    expect(
      days.some((d) => d.externalId.startsWith("19:mock-sales-deals")),
    ).toBe(true);
    // Without the app in Support or Deals, neither has a conversation.
    const noinstall = documentStreams(src("noinstall"), syncedAt)[2]!
      .documents!;
    expect(
      noinstall.every((d) => d.externalId.startsWith("19:mock-sales-general")),
    ).toBe(true);
    // The same sync gives the same documents.
    expect(documentStreams(src(), syncedAt)[2]!.documents).toEqual(days);
  });

  it("syncs Cal.com and Granola tables with their key hints, never the key", () => {
    const calKey = "cal_live_" + "a".repeat(24) + "4f2a",
      grnKey = "grn_" + "b".repeat(24) + "QRST";
    const cal = create({ calcom: { apiKey: calKey } });
    expect(cal.secretHint).toBe("cal_live…4f2a");
    expect(cal.config).toEqual({ calcom: { apiKey: "" } });
    // A key without a mode keeps only its type.
    expect(
      create({ calcom: { apiKey: "cal_" + "c".repeat(12) + "WXYZ" } })
        .secretHint,
    ).toBe("cal…WXYZ");
    const grn = create({ granola: { apiKey: grnKey } });
    expect(grn.secretHint).toBe("grn…QRST");
    expect(grn.config).toEqual({ granola: { apiKey: "", transcripts: false } });
    const solo = create({
      calcom: { apiKey: "cal_live_solo" + "d".repeat(8) },
    });
    for (const c of [cal, grn, solo]) syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = (id: string) =>
      ok<{ connector: Connector }>(call("GET", `${base()}/connectors/${id}`))
        .connector;
    expect(read(cal.id).tables!.map((t) => t.name)).toEqual([
      "booking_attendees",
      "booking_hosts",
      "bookings",
      "event_types",
      "schedules",
      "team_memberships",
      "teams",
      "users",
    ]);
    expect(read(solo.id).tables!.map((t) => t.name)).not.toContain("teams");
    expect(read(grn.id).tables!.map((t) => t.name)).toEqual([
      "folders",
      "note_attendees",
      "note_folders",
      "notes",
      "spaces",
    ]);
    const listed = JSON.stringify(call("GET", `${base()}/connectors`).body);
    expect(listed).not.toContain(calKey);
    expect(listed).not.toContain(grnKey);
  });

  it("checks Slack's, Notion's and Google Workspace's settings and refuses their rejected credentials", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    for (const botToken of ["", "xoxp-1-2", "xoxb_1", "xoxb-1 2", "xoxb-"])
      expect(test({ slack: { botToken } }).message).toBe(
        "enter a Slack bot token (xoxb-…)",
      );
    for (const historyDays of [366, -1])
      expect(test({ slack: { botToken: "xoxb-1", historyDays } }).message).toBe(
        "keep 1 to 365 days of history",
      );
    expect(test({ slack: { botToken: "xoxb-1-bad" } })).toEqual({
      status: 400,
      message: "Slack rejected this token; check it and enter it again",
    });
    for (const token of ["", "ntn_", "secret-1", "ntn_a-1", "lin_api_1"])
      expect(test({ notion: { token } }).message).toBe(
        "enter a Notion integration secret (ntn_…)",
      );
    expect(test({ notion: { token: "secret_bad1" } })).toEqual({
      status: 400,
      message: "Notion rejected this secret; check it and enter it again",
    });
    // Nothing shared is a setting to fix in Notion, said as the WFE says it.
    expect(test({ notion: { token: "ntn_empty1" } })).toEqual({
      status: 400,
      message:
        "nothing is shared with this integration yet: in Notion, add it to a page or database from its ••• menu › Connections, then test again",
    });
    const subject = "ada@example.com";
    for (const serviceAccountKey of [
      "",
      "not json",
      "[]",
      googleKey({ type: "authorized_user" }),
      googleKey({ client_email: "" }),
      googleKey({ private_key: undefined }),
      googleKey({ private_key: "not a PEM key" }),
      googleKey({ private_key_id: undefined }),
    ])
      expect(test({ google: { serviceAccountKey, subject } }).message).toBe(
        "paste the service account's JSON key",
      );
    for (const s of ["", "ada", "ada@example", "a da@example.com"])
      expect(
        test({ google: { serviceAccountKey: googleKey(), subject: s } })
          .message,
      ).toBe("enter the email of the Workspace user Foundry acts as");
    expect(
      test({
        google: { serviceAccountKey: googleKey(), subject, eventDays: 400 },
      }).message,
    ).toBe("keep 1 to 365 days of past events");
    expect(
      test({
        google: {
          serviceAccountKey: googleKey({ client_id: "bad" }),
          subject,
        },
      }),
    ).toEqual({
      status: 400,
      message:
        "Google rejected this service account key; check it and paste it again",
    });
    expect(
      test({
        google: {
          serviceAccountKey: googleKey(),
          subject: "nobody@example.com",
        },
      }),
    ).toEqual({
      status: 400,
      message:
        "Google has no user nobody@example.com, or the service account may not act as them; check the email",
    });
    // Drive folders, as google.go takes them: never empty, Drive ids only,
    // at most 50; a folder the user can't read fails the test, saying which.
    const folders = (folderIds: string[] | undefined) =>
      test({
        google: {
          serviceAccountKey: googleKey(),
          subject,
          driveFolders: folderIds ? { folderIds } : {},
        },
      }).message;
    for (const ids of [undefined, [], [" "]])
      expect(folders(ids)).toBe(
        ids?.length
          ? 'a Drive folder is named by its id, the part of its link after /folders/: "" is not one'
          : "choose at least one Drive folder, or leave the folders out to read every file the user can open",
      );
    expect(folders(["https://drive.google.com/drive/folders/1AbC"])).toBe(
      'a Drive folder is named by its id, the part of its link after /folders/: "https://drive.google.com/drive/folders/1AbC" is not one',
    );
    expect(folders(Array.from({ length: 51 }, (_, i) => `f${i}`))).toBe(
      "choose at most 50 Drive folders",
    );
    expect(folders(["1AbC", "1deniedXyz"])).toBe(
      "this service account cannot read Drive folder 1deniedXyz as ada@example.com; check its id and that it is shared with them",
    );
    // A sync reads on without it: a folder gone since the test fails
    // neither Drive's other folders nor Calendar and the Directory.
    const synced = syncTables({
      kind: "google",
      settings: {
        google: {
          serviceAccountKey: "",
          subject,
          driveFolders: { folderIds: ["1AbC", "1deniedXyz"] },
        },
      },
      secret: googleKey(),
      workspaceId: "ws_acme",
    });
    expect("error" in synced ? synced.error : "").toBe("");
    // Trimmed, each once, and given back.
    const scoped = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: {
          google: {
            serviceAccountKey: googleKey(),
            subject,
            driveFolders: { folderIds: [" 1AbC ", "0ADrv", "1AbC"] },
          },
        },
      }),
    );
    expect(scoped.config.google.driveFolders).toEqual({
      folderIds: ["1AbC", "0ADrv"],
    });
    // A PDF set per folder: said only when on, for at most 16 folders.
    const perFolder = (folderIds: string[], pdfSetPerFolder: boolean) =>
      call("POST", `${base()}/connectors:test`, {
        config: {
          google: {
            serviceAccountKey: googleKey(),
            subject,
            driveFolders: { folderIds, pdfSetPerFolder },
          },
        },
      });
    const many = Array.from({ length: 17 }, (_, i) => `f${i}`);
    expect(
      ok<any>(perFolder(many.slice(1), true)).config.google.driveFolders,
    ).toEqual({ folderIds: many.slice(1), pdfSetPerFolder: true });
    expect(ok<any>(perFolder(many, false)).config.google.driveFolders).toEqual({
      folderIds: many,
    });
    expect(
      test({
        google: {
          serviceAccountKey: googleKey(),
          subject,
          driveFolders: { folderIds: many, pdfSetPerFolder: true },
        },
      }),
    ).toEqual({
      status: 400,
      message:
        "a PDF set for each folder takes at most 16 Drive folders; name fewer, or keep every folder's PDFs in one set",
    });
  });

  it("lists Slack's tables and says which scope a token lacks, or that the app is in no channel", () => {
    const tested = (botToken: string) =>
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: { slack: { botToken } },
        }),
      );
    const all = tested(" xoxb-1-2-abcd ");
    // Its days default to 90 and the token is never returned.
    expect(all.config).toEqual({ slack: { botToken: "", historyDays: 90 } });
    expect(keys(all)).toEqual({
      users: "user_id",
      channels: "channel_id",
      channel_members: "channel_id+user_id",
      messages: "message_id",
      channel_days: "channel_day_id",
    });
    expect(links(all, "channels")).toEqual(["creator_id>users.user_id"]);
    expect(links(all, "channel_members")).toEqual([
      "channel_id>channels.channel_id",
      "user_id>users.user_id",
    ]);
    expect(links(all, "messages")).toEqual([
      "channel_id>channels.channel_id",
      "user_id>users.user_id",
      "channel_day_id>channel_days.channel_day_id",
    ]);
    expect(links(all, "channel_days")).toEqual([
      "channel_id>channels.channel_id",
    ]);
    expect(all.discovery.unavailable).toEqual([]);
    expect(all.discovery.warnings).toEqual([]);
    // Without the history scope of its channels, the history's tables say
    // which scope to add; the members need only the channel lists.
    const noscope = tested("xoxb-1-noscope");
    expect(noscope.discovery.unavailable).toEqual(
      ["messages", "channel_days"].map(
        (t) =>
          `${t}: add the channels:history scope to the app and reinstall it`,
      ),
    );
    expect(Object.keys(keys(noscope))).toEqual([
      "users",
      "channels",
      "channel_members",
    ]);
    expect(noscope.discovery.warnings).toEqual([]);
    // An app in no channel reads every table, with a warning to invite it.
    const lonely = tested("xoxb-1-lonely");
    expect(lonely.discovery.unavailable).toEqual([]);
    expect(lonely.discovery.warnings).toEqual([
      "The app is in no channels yet: invite it to each channel to sync with /invite @Foundry, then test again",
    ]);
    expect(
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: { slack: { botToken: "xoxb-1", historyDays: 7 } },
        }),
      ).config.slack.historyDays,
    ).toBe(7);
  });

  it("lists Notion's users, pages and each shared database with its typed columns and first rows", () => {
    const tested = (token: string) =>
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: { notion: { token } },
        }),
      );
    const all = tested("ntn_team1234");
    expect(all.config).toEqual({
      notion: { token: "", pages: "NOTION_PAGES_UNSPECIFIED" },
    });
    expect(keys(all)).toEqual({
      users: "user_id",
      pages: "page_id",
      customer_accounts: "page_id",
      projects: "page_id",
    });
    expect(links(all, "pages")).toEqual([
      "created_by_id>users.user_id",
      "last_edited_by_id>users.user_id",
    ]);
    const columns = (body: any, table: string) =>
      body.discovery.tables
        .find((t: { name: string }) => t.name === table)
        .columns.map(
          (c: { name: string; type: string; nullable: boolean }) =>
            `${c.name}:${c.type}${c.nullable ? "?" : ""}`,
        );
    // Every table is typed by the JSON it holds; times are strings.
    expect(columns(all, "users")).toEqual([
      "user_id:string",
      "type:string",
      "name:string?",
      "email:string?",
    ]);
    expect(columns(all, "pages")).toContain("created_by_id:string?");
    // A database's own columns, then its properties in name order, a
    // date's end beside it.
    expect(columns(all, "customer_accounts")).toEqual([
      "page_id:string",
      "url:string?",
      "created_at:string",
      "last_edited_at:string",
      "arr:number?",
      "active:boolean?",
      "name:string?",
      "owner:array?",
      "renewal_date:string?",
      "renewal_date_end:string?",
      "stage:string?",
    ]);
    const accounts = all.discovery.tables.find(
      (t: { name: string }) => t.name === "customer_accounts",
    );
    expect(accounts.preview).toHaveLength(5);
    expect(JSON.parse(accounts.preview[0])).toMatchObject({
      name: "Globex",
      stage: "Customer",
      arr: 48000,
      renewal_date: "2026-11-30",
      renewal_date_end: null,
      owner: ["6f1c0001-2b3a-4c5d-9e8f-1a2b3c4d5e6f"],
      active: true,
    });
    // Users and pages show no rows at a test.
    expect(all.discovery.tables[0].preview).toEqual([]);
    const nousers = tested("secret_nousers1");
    expect(nousers.discovery.unavailable).toEqual([
      "users: choose User information with email addresses on the connection's Configuration tab",
    ]);
    expect(links(nousers, "pages")).toEqual([]);
  });

  it("lists Google Workspace's tables, and what a member or an undelegated scope can't read", () => {
    const tested = (subject: string, email?: string) =>
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: {
            google: {
              serviceAccountKey: googleKey(
                email ? { client_email: email } : {},
              ),
              subject: ` ${subject} `,
            },
          },
        }),
      );
    const all = tested("ada@example.com");
    // The key is never returned; the subject is kept trimmed and in lower
    // case, and the days default to 90.
    expect(all.config).toEqual({
      google: {
        serviceAccountKey: "",
        subject: "ada@example.com",
        eventDays: 90,
      },
    });
    expect(tested("Ada@Example.com").config.google.subject).toBe(
      "ada@example.com",
    );
    expect(keys(all)).toEqual({
      users: "user_id",
      files: "file_id",
      calendars: "calendar_id",
      calendar_events: "event_id",
      event_attendees: "event_id+email",
    });
    expect(links(all, "files")).toEqual([]);
    expect(links(all, "calendar_events")).toEqual([
      "calendar_id>calendars.calendar_id",
    ]);
    expect(links(all, "event_attendees")).toEqual([
      "event_id>calendar_events.event_id",
    ]);
    expect(all.discovery.unavailable).toEqual([]);
    expect(tested("ada.member@example.com").discovery.unavailable).toEqual([
      "users: ada.member@example.com is not an admin, so the Directory's users can't be read",
    ]);
    const nocalendar = tested(
      "ada@example.com",
      "nocalendar@acme-data.iam.gserviceaccount.com",
    );
    expect(nocalendar.discovery.unavailable).toEqual(
      ["calendars", "calendar_events", "event_attendees"].map(
        (t) =>
          `${t}: allow the scope https://www.googleapis.com/auth/calendar.readonly for the service account's client ID in the Admin console's domain-wide delegation`,
      ),
    );
    expect(Object.keys(keys(nocalendar))).toEqual(["users", "files"]);
    // The service account acting as itself, reading a shared drive with no
    // domain-wide delegation, is in no Workspace.
    const itself = tested(
      "Foundry@Acme-Data.iam.gserviceaccount.com",
      "foundry@acme-data.iam.gserviceaccount.com",
    );
    expect(itself.discovery.unavailable).toEqual([
      "users: foundry@acme-data.iam.gserviceaccount.com is in no Google Workspace, so the Directory's users can't be read; " +
        "to read them, act as a Workspace admin through domain-wide delegation",
    ]);
    expect(Object.keys(keys(itself))).toEqual([
      "files",
      "calendars",
      "calendar_events",
      "event_attendees",
    ]);
  });

  it("syncs Slack, Notion and Google Workspace with their hints, never the credential", () => {
    const slackToken = "xoxb-1234-5678-" + "a".repeat(16) + "WXYZ",
      notionToken = "ntn_" + "b".repeat(20) + "QRST",
      key = googleKey();
    const slack = create({ slack: { botToken: slackToken, historyDays: 30 } }),
      lonely = create({ slack: { botToken: "xoxb-lonely-" + "c".repeat(8) } }),
      noscope = create({
        slack: { botToken: "xoxb-noscope-" + "e".repeat(8) },
      }),
      notion = create({ notion: { token: notionToken } }),
      secret = create({ notion: { token: "secret_" + "d".repeat(12) } }),
      google = create({
        google: { serviceAccountKey: key, subject: "ada@example.com" },
      });
    expect(slack.secretHint).toBe("xoxb…WXYZ");
    expect(slack.config).toEqual({
      slack: { botToken: "", historyDays: 30 },
    });
    expect(notion.secretHint).toBe("ntn…QRST");
    expect(secret.secretHint).toBe("secret…dddd");
    // The key's service account and its key id's last four characters.
    expect(google.secretHint).toBe(
      "foundry@acme-data.iam.gserviceaccount.com…9f3a",
    );
    for (const c of [slack, lonely, noscope, notion, google]) syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const rows = (id: string) =>
      Object.fromEntries(
        ok<{ connector: Connector }>(
          call("GET", `${base()}/connectors/${id}`),
        ).connector.tables!.map((t) => [t.name, Number(t.rowCount)]),
      );
    // 30 days of history: the 30 before the sync's, two of every three of
    // them with messages in each of five channels, two messages a day (a
    // thread's reply is no row); the members of the five, and every
    // channel and person, the bot and the guest among them.
    const days = rows(slack.id).channel_days!;
    expect(days).toBe(100);
    expect(rows(slack.id)).toEqual({
      channel_days: days,
      channel_members: 24,
      channels: 6,
      messages: days * 2,
      users: 7,
    });
    // Without the history scope, the members are still read.
    expect(rows(noscope.id)).toEqual({
      channel_members: 24,
      channels: 6,
      users: 7,
    });
    // An app in no channel reads no history.
    expect(rows(lonely.id)).toEqual({
      channel_days: 0,
      channel_members: 0,
      channels: 6,
      messages: 0,
      users: 7,
    });
    // Pages holds every page, the databases' rows among them.
    expect(rows(notion.id)).toEqual({
      customer_accounts: 38,
      pages: 74 + 38 + 21,
      projects: 21,
      users: 12,
    });
    expect(rows(google.id)).toEqual({
      calendar_events: 684,
      calendars: 6,
      event_attendees: 2140,
      files: 312,
      users: 26,
    });
    // An event says when Google left its attendees out.
    expect(
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${google.id}`),
      )
        .connector.tables!.find((t) => t.name === "calendar_events")!
        .columns!.map((c) => c.name)
        .slice(-2),
    ).toEqual(["attendee_count", "attendees_omitted"]);
    // A Notion database keeps its typed columns once synced.
    const synced = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${notion.id}`),
    ).connector.tables!.find((t) => t.name === "projects")!;
    expect(synced.columns!.slice(4).map((c) => `${c.name}:${c.type}`)).toEqual([
      "due:string",
      "due_end:string",
      "lead:array",
      "name:string",
      "status:string",
      "tags:array",
    ]);
    const listed = JSON.stringify(call("GET", `${base()}/connectors`).body);
    for (const credential of [slackToken, notionToken, key, "PRIVATE KEY"])
      expect(listed).not.toContain(credential);
  });

  it("syncs a Notion choice of tables, and only the chosen databases' rows under database rows only", () => {
    const token = "ntn_" + "r".repeat(12) + "ROWS";
    const prepared = (notion: object) =>
      call("POST", `${base()}/connectors:test`, {
        config: { notion: { token, ...notion } },
      });
    const rowsOnly = "NOTION_PAGES_DATABASE_ROWS";
    // notion.go's rules: a known mode, and under database rows only the
    // pages table and a database's beside any choice.
    expect(refusal(prepared({ pages: "NOTION_PAGES_ALL" }))).toEqual({
      status: 400,
      message:
        "read every shared page, or only the rows of the chosen databases",
    });
    expect(
      refusal(prepared({ tables: ["customer_accounts"], pages: rowsOnly }))
        .message,
    ).toBe(
      "database rows only keeps the pages table to the chosen databases' rows: choose the pages table too",
    );
    expect(
      refusal(prepared({ tables: ["users", "pages"], pages: rowsOnly }))
        .message,
    ).toBe(
      "database rows only keeps the pages table to the chosen databases' rows: choose a database's table too",
    );
    const rows = (id: string) =>
      Object.fromEntries(
        ok<{ connector: Connector }>(
          call("GET", `${base()}/connectors/${id}`),
        ).connector.tables!.map((t) => [t.name, Number(t.rowCount)]),
      );
    const chosen = create({
      notion: {
        token,
        tables: [" pages", "customer_accounts", "pages"],
        pages: rowsOnly,
      },
    });
    expect(chosen.config).toEqual({
      notion: {
        token: "",
        tables: ["pages", "customer_accounts"],
        pages: rowsOnly,
      },
    });
    // Every shared database's rows while every table syncs.
    const every = create({ notion: { token, pages: rowsOnly } });
    syncOf(chosen.id);
    syncOf(every.id);
    vi.advanceTimersByTime(3000);
    expect(rows(chosen.id)).toEqual({ customer_accounts: 38, pages: 38 });
    expect(rows(every.id)).toEqual({
      customer_accounts: 38,
      pages: 38 + 21,
      projects: 21,
      users: 12,
    });
    // An update that leaves the mode out keeps it, as the WFE does.
    const kept = ok<{ connector: Connector }>(
      call("PATCH", `${base()}/connectors/${chosen.id}`, {
        config: { notion: { token: "", tables: ["pages", "projects"] } },
      }),
    ).connector;
    expect(kept.config).toEqual({
      notion: { token: "", tables: ["pages", "projects"], pages: rowsOnly },
    });
    // Its full sync ends before the next change.
    vi.advanceTimersByTime(3000);
    expect(rows(chosen.id)).toEqual({ pages: 21, projects: 21 });
    const back = ok<{ connector: Connector }>(
      call("PATCH", `${base()}/connectors/${chosen.id}`, {
        config: {
          notion: { token: "", tables: [], pages: "NOTION_PAGES_UNSPECIFIED" },
        },
      }),
    ).connector;
    expect(back.config).toEqual({
      notion: { token: "", pages: "NOTION_PAGES_UNSPECIFIED" },
    });
  });

  it("keeps a key's type and last four characters, never more of it", () => {
    expect(keyHint("cal_live_0123456789ab", 2)).toBe("cal_live…89ab");
    expect(keyHint("cal_0123456789ab", 2)).toBe("cal…89ab");
    expect(keyHint("sk_0123456789ab", 2)).toBe("sk…89ab");
    expect(keyHint("0123456789abcdef", 2)).toBe("…cdef");
    expect(keyHint("cal_short", 2)).toBe("…");
  });

  it("syncs GitHub and Linear tables with their key hints", () => {
    const gh = create({
      github: {
        token: "github_pat_" + "c".repeat(18) + "WXYZ",
        repos: ["acme/api"],
      },
    });
    expect(gh.secretHint).toBe("github_pat…WXYZ");
    expect(gh.config).toEqual({
      github: { token: "", repos: ["acme/api"], reviewDays: 90 },
    });
    const classic = create({
      github: { token: "ghp_" + "d".repeat(16) + "ABCD" },
    });
    expect(classic.secretHint).toBe("ghp…ABCD");
    const lin = create({
      linear: { apiKey: "lin_api_" + "e".repeat(8) + "QRST" },
    });
    expect(lin.secretHint).toBe("lin_api…QRST");
    expect(lin.config).toEqual({ linear: { apiKey: "" } });
    syncOf(gh.id);
    syncOf(lin.id);
    vi.advanceTimersByTime(3000);
    const tables = (id: string) =>
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${id}`),
      ).connector.tables!.map((t) => t.name);
    expect(tables(gh.id)).toEqual([
      "issue_comments",
      "issues",
      "labels",
      "milestones",
      "pull_request_reviews",
      "pull_requests",
      "repositories",
      "users",
    ]);
    expect(tables(lin.id)).toEqual([
      "comments",
      "cycles",
      "issue_labels",
      "issues",
      "projects",
      "teams",
      "users",
      "workflow_states",
    ]);
  });

  it("resolves the PostHog project the key sees and keeps a custom host's origin", () => {
    expect(
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: { posthog: { apiKey: "phx_1" } },
        }),
      ).config,
    ).toEqual({
      posthog: {
        apiKey: "",
        region: "us",
        host: "",
        projectId: "12345",
        eventDays: 30,
      },
    });
    expect(
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: {
            posthog: {
              apiKey: "phx_1",
              region: "custom",
              host: "https://ph.example.com/path",
              projectId: "9",
            },
          },
        }),
      ).config.posthog,
    ).toMatchObject({ host: "https://ph.example.com", projectId: "9" });
  });

  it("checks database settings and refuses what the guard refuses", () => {
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(pg({ host: "" })).message).toBe(
      "enter the database server's host name or IP address",
    );
    expect(test(pg({ host: "db example" })).message).toBe(
      "enter the database server's host name or IP address",
    );
    expect(test(pg({ database: " " })).message).toBe("enter the database name");
    expect(test(pg({ user: "" })).message).toBe("enter the database user");
    expect(test(pg({ password: "" })).message).toBe(
      "enter the database password",
    );
    expect(test(pg({ port: 70000 })).message).toBe(
      "the database port must be between 1 and 65535",
    );
    expect(test(pg({ ca: "not pem" })).message).toBe(
      "the CA certificate is not a PEM certificate",
    );
    expect(test({ mysql: { ...pg().postgres, schema: "x" } }).message).toBe(
      "this database has no schema setting; use the database name",
    );
    for (const host of [
      "10.0.0.1",
      "localhost",
      "192.168.1.4",
      "169.254.169.254",
    ])
      expect(test(pg({ host }))).toEqual({
        status: 400,
        message:
          "that host is not on the public internet; Helix can only reach public database hosts",
      });
    expect(test(pg({ host: "down.invalid" })).message).toBe(
      "could not connect; check the host, port and connection settings, then test again",
    );
    expect(test(pg({ password: "wrong" })).message).toBe(
      "authentication failed; check the username, password and read permissions, then test again",
    );
    expect(test(pg({ tables: ["orders", "nope"] })).message).toBe(
      'table "nope" is not in this database, or the user cannot read it',
    );
  });

  it("discovers typed tables with keys, sorted, and refuses a schema without one", () => {
    const tables = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config })).discovery
        .tables;
    const found = tables(pg());
    expect(found.map((t: { name: string }) => t.name)).toEqual([
      "accounts",
      "order_items",
      "orders",
      "people",
      "products",
      "users",
    ]);
    expect(found[1]).toMatchObject({
      primaryKey: ["order_id", "line"],
      foreignKeys: [
        {
          column: "order_id",
          referencedTable: "orders",
          referencedColumn: "id",
        },
        {
          column: "product_id",
          referencedTable: "products",
          referencedColumn: "id",
        },
      ],
    });
    expect(found[0].columns[0]).toEqual({
      name: "id",
      type: "uuid",
      nullable: false,
    });
    expect(tables({ mysql: pg().postgres })[0].columns[0].type).toBe(
      "char(36)",
    );
    expect(
      refusal(
        call("POST", `${base()}/connectors:test`, {
          config: pg({ schema: "analytics" }),
        }),
      ).message,
    ).toBe(
      "schema analytics has no tables; check the schema's name, then test again",
    );
  });

  // SQL Server shares the database form: port 1433 and schema dbo by
  // default, its own words for a refused login (a rejected credential) and a
  // database the login can't open, and a table it may see but not read.
  // Snowflake reads SCHEMA.TABLE names of the SALES schema with a key pair:
  // its own checks, its words for a rejected key and a database the role
  // can't use, a schema it can't read, and a warning of full reads.
  it("tests a Snowflake account with its checks and triggers", () => {
    const key = "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----";
    const sf = (extra: object = {}) => ({
      snowflake: {
        account: "https://MyOrg-MyAccount.snowflakecomputing.com/",
        user: "FOUNDRY",
        warehouse: "FOUNDRY_XS",
        database: "ANALYTICS",
        privateKey: key,
        ...extra,
      },
    });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(sf({ account: "my org" })).message).toBe(
      "enter the account identifier, such as myorg-myaccount (Admin › Accounts in Snowsight)",
    );
    expect(test(sf({ warehouse: " " })).message).toBe(
      "enter the warehouse the reads run on",
    );
    expect(
      test(sf({ privateKey: "-----BEGIN RSA PRIVATE KEY-----" })).message,
    ).toContain("PKCS#8");
    expect(
      test(sf({ privateKey: "-----BEGIN ENCRYPTED PRIVATE KEY-----" })).message,
    ).toContain("encrypted");
    expect(test(sf({ tables: ["ORDERS"] })).message).toBe(
      "name table ORDERS as SCHEMA.TABLE",
    );
    expect(test(sf({ privateKey: key.replace("MIIE", "bad") })).message).toBe(
      "Snowflake rejected the key pair; check the account identifier, the user, and that the user's RSA_PUBLIC_KEY matches this private key",
    );
    expect(test(sf({ database: "NOACCESS" })).message).toContain(
      "does not exist or not authorized",
    );
    const tested = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: sf({ schemas: ["SALES", "FINANCE"] }),
      }),
    ).discovery;
    expect(tested.tables.map((t: any) => t.name)).toContain("SALES.ORDERS");
    expect(
      tested.tables.find((t: any) => t.name === "SALES.ORDERS"),
    ).toMatchObject({
      primaryKey: ["ID"],
      foreignKeys: [
        {
          column: "ACCOUNT_ID",
          referencedTable: "SALES.ACCOUNTS",
          referencedColumn: "ID",
        },
        {
          column: "USER_ID",
          referencedTable: "SALES.USERS",
          referencedColumn: "ID",
        },
      ],
    });
    expect(
      tested.tables.find((t: any) => t.name === "SALES.ORDERS").columns,
    ).toContainEqual({ name: "TOTAL", type: "NUMBER(12,2)", nullable: false });
    expect(tested.unavailable).toEqual([
      "FINANCE: no table the role can read; grant it USAGE on the schema and SELECT on its tables",
    ]);
    expect(tested.warnings[0]).toMatch(/^6 tables have no cursor column/);
    const followed = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: sf({
          tables: ["SALES.ORDERS"],
          cursorColumns: { "SALES.ORDERS": "PLACED_AT" },
        }),
      }),
    ).discovery;
    expect(followed.warnings).toEqual([]);
    const created = ok<any>(
      call("POST", `${base()}/connectors`, {
        name: "Analytics",
        config: sf({ role: " FOUNDRY_READER " }),
      }),
    ).connector;
    expect(created.config).toEqual({
      snowflake: {
        account: "myorg-myaccount",
        user: "FOUNDRY",
        privateKey: "",
        role: "FOUNDRY_READER",
        warehouse: "FOUNDRY_XS",
        database: "ANALYTICS",
        schemas: [],
        tables: [],
        cursorColumns: {},
      },
    });
    expect(created.secretHint).toMatch(/^SHA256:/);
    expect(
      refusal(call("POST", `${base(GLOBEX)}/connectors:test`, { config: sf() }))
        .message,
    ).toBe("Snowflake connectors need Foundry Pro");
  });

  // Oracle reads SCHEMA.TABLE names of the SALES schema with a password:
  // connector/oracle.go's checks and folding, its words for a refused
  // password, a locked account, a service the listener doesn't know and a
  // certificate that names no host, a schema it can't read, and a cursor
  // column without an index.
  it("tests an Oracle database with its checks and triggers", () => {
    const ora = (extra: object = {}) => ({
      oracle: {
        host: "db.example.com",
        serviceName: "ORCLPDB1",
        user: "foundry",
        password: "s3cret",
        ...extra,
      },
    });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config })).discovery;
    for (const [extra, message] of [
      [
        { host: "db.example.com:1521" },
        "enter the host alone; its port has a field of its own",
      ],
      [
        { host: "(ADDRESS=(HOST=x))" },
        "enter the database server's host name or IP address",
      ],
      [
        { serviceName: " " },
        "enter the database's service name, such as FREEPDB1",
      ],
      [
        { serviceName: "db:1521/ORCLPDB1" },
        "enter the service name alone (letters, digits and . _ - $ #), not a connect descriptor or EZConnect string",
      ],
      [
        { user: "sys" },
        "sign in as a user made for Helix, not SYS: the connection guide's user can only read",
      ],
      [{ password: "" }, "enter the database password"],
      [{ port: 70000 }, "the database port must be between 1 and 65535"],
      [{ ca: "nope" }, "the CA certificate is not a PEM certificate"],
      [
        { serverCertDn: "db.example.com" },
        "the server certificate DN must read as CN=…,O=…: each part is TYPE=value",
      ],
      [{ tables: ["ORDERS"] }, "name table ORDERS as SCHEMA.TABLE"],
      [
        { schemas: ["hr"], tables: ["sales.orders"] },
        "table SALES.ORDERS is in schema SALES, which is not chosen",
      ],
      [
        { cursorColumns: { ORDERS: "ID" } },
        "name cursor column ID's table ORDERS as SCHEMA.TABLE",
      ],
      [
        { host: "10.0.0.5" },
        "that host is not on the public internet; Helix can only reach public database hosts",
      ],
      [
        { serviceName: "NOSUCH_PDB" },
        "the listener doesn't know service NOSUCH_PDB (ORA-12514); check the service name (lsnrctl services lists them, an Autonomous Database's are under Database connection), then test again",
      ],
      [
        { password: "bad-password" },
        "Oracle refused the user name or password (ORA-01017); check them, then test again",
      ],
      [
        { user: "locked_user" },
        "the account locked_user is locked (ORA-28000); unlock it with ALTER USER locked_user ACCOUNT UNLOCK, then test again",
      ],
      [
        { host: "selfsigned.example.com" },
        "TLS verification failed: the server's certificate isn't for host selfsigned.example.com; enter the host name it names, or, for one that names no host (as orapki makes them), its DN as Server certificate DN",
      ],
      [
        { cursorColumns: { "sales.orders": "status" } },
        "cursor column STATUS of table SALES.ORDERS is VARCHAR2; choose a DATE, TIMESTAMP or NUMBER column",
      ],
      [
        { cursorColumns: { "sales.orders": "nope" } },
        "table SALES.ORDERS has no column NOPE to use as its cursor",
      ],
    ] as [object, string][])
      expect(test(ora(extra)).message).toBe(message);
    // A certificate that names no host passes by its DN, and No TLS checks none.
    expect(
      tested(
        ora({ host: "selfsigned.example.com", serverCertDn: "CN=db,O=Acme" }),
      ).tables,
    ).not.toHaveLength(0);
    expect(
      tested(ora({ host: "selfsigned.example.com", disableTls: true })).tables,
    ).not.toHaveLength(0);
    const all = tested(ora({ schemas: ["sales", "finance"] }));
    expect(all.tables.map((t: any) => t.name)).toContain("SALES.ORDERS");
    expect(
      all.tables.find((t: any) => t.name === "SALES.ORDERS"),
    ).toMatchObject({
      primaryKey: ["ID"],
      foreignKeys: [
        {
          column: "ACCOUNT_ID",
          referencedTable: "SALES.ACCOUNTS",
          referencedColumn: "ID",
        },
        {
          column: "USER_ID",
          referencedTable: "SALES.USERS",
          referencedColumn: "ID",
        },
      ],
    });
    const columns = all.tables.find(
      (t: any) => t.name === "SALES.ORDERS",
    ).columns;
    expect(columns).toContainEqual({
      name: "TOTAL",
      type: "NUMBER(12,2)",
      nullable: false,
    });
    expect(columns).toContainEqual({
      name: "PLACED_AT",
      type: "TIMESTAMP(6) WITH TIME ZONE",
      nullable: false,
    });
    expect(all.unavailable).toEqual([
      "FINANCE: no table the user can read; check the schema's name, and grant the user SELECT on its tables",
    ]);
    const followed = tested(
      ora({
        tables: ["sales.orders"],
        cursorColumns: { "sales.orders": "placed_at" },
      }),
    );
    expect(followed.warnings).toEqual([
      'no index starts with cursor column SALES.ORDERS.PLACED_AT, so every change read scans the whole table: CREATE INDEX "ORDERS_PLACED_AT_HELIX" ON "SALES"."ORDERS" ("PLACED_AT")',
    ]);
    expect(
      tested(ora({ cursorColumns: { "sales.orders": "id" } })).warnings,
    ).toEqual([]);

    const c = create(
      ora({
        tables: ["sales.orders"],
        cursorColumns: { "sales.orders": "placed_at" },
        serverCertDn: " CN=db ",
      }),
      "Orders",
    );
    expect(c.config).toEqual({
      oracle: {
        host: "db.example.com",
        port: 1521,
        serviceName: "ORCLPDB1",
        user: "foundry",
        password: "",
        schemas: [],
        tables: ["SALES.ORDERS"],
        disableTls: false,
        ca: "",
        serverCertDn: "CN=db",
        cursorColumns: { "SALES.ORDERS": "PLACED_AT" },
      },
    });
    expect(c.secretHint).toBe("password set");
    expect(JSON.stringify(c)).not.toContain("s3cret");
    // A kept password goes only to the server and certificate it was
    // entered for.
    for (const extra of [
      { host: "other.example.com" },
      { serverCertDn: "CN=other" },
    ])
      expect(
        refusal(
          call("PATCH", `${base()}/connectors/${c.id}`, {
            name: c.name,
            config: ora({ ...extra, password: "" }),
          }),
        ).message,
      ).toBe(
        "these settings connect to a different server; enter the credential again",
      );
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).toEqual(["SALES.ORDERS"]);
    expect(
      refusal(
        call("POST", `${base(GLOBEX)}/connectors:test`, { config: ora() }),
      ).message,
    ).toBe("Oracle connectors need Foundry Pro");
  });

  // Redshift reads the Shop database's public schema with its own checks:
  // a pasted endpoint, names folded as Redshift folds them, a password or an
  // IAM role (the s3 kind's setup), and its words for each trigger.
  it("tests an Amazon Redshift database with its checks and triggers", () => {
    const host =
      "analytics.123456789012.us-west-1.redshift-serverless.amazonaws.com";
    const rs = (extra: object = {}) => ({
      redshift: {
        host,
        database: "dev",
        password: { user: "foundry_reader", password: "Secret-pw1" },
        ...extra,
      },
    });
    const role = (roleArn: string, extra: object = {}) =>
      rs({ password: undefined, role: { roleArn }, ...extra });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(rs({ host: "" })).message).toMatch(/^enter the endpoint/);
    expect(test(rs({ host: `${host}:5440`, port: 5439 })).message).toBe(
      "the endpoint names port 5440 but the port is 5439; keep one",
    );
    expect(test(rs({ database: "" })).message).toBe(
      "enter the database name, like dev",
    );
    expect(
      test(rs({ role: { roleArn: "arn:aws:iam::222222222222:role/x" } }))
        .message,
    ).toBe("choose a database user with a password, or an IAM role");
    expect(
      test(rs({ password: { user: "foundry_reader", password: "" } })).message,
    ).toBe("enter the database user's password");
    expect(
      test(
        role("arn:aws:iam::222222222222:role/helix-foundry", {
          host: "warehouse.acme.com",
        }),
      ).message,
    ).toMatch(/needs the cluster's or workgroup's own endpoint/);
    expect(
      test(rs({ password: { user: "foundry_reader", password: "bad-pw" } })),
    ).toEqual({
      status: 400,
      message:
        "Redshift refused the sign-in; check the user and password, then test again",
    });
    expect(test(rs({ database: "missing_db" })).message).toBe(
      "database missing_db does not exist on this cluster or workgroup; check its name",
    );
    expect(
      test(rs({ host: "closed.c1.us-west-1.redshift.amazonaws.com" })).message,
    ).toBe(
      "could not connect to closed.c1.us-west-1.redshift.amazonaws.com:5439; check the endpoint and port, that the cluster or workgroup is publicly accessible, and that its security group allows Helix's address",
    );
    expect(test(rs({ schema: "Finance" })).message).toBe(
      'schema finance has no tables "foundry_reader" can see; check the schema\'s name, then GRANT USAGE ON SCHEMA "finance" TO "foundry_reader"',
    );
    expect(
      test(role("arn:aws:iam::222222222222:role/untrusted")).message,
    ).toMatch(/^Helix could not assume the role/);
    expect(test(role("arn:aws:iam::222222222222:role/open")).message).toBe(
      "your role's trust policy must require external ID helix-foundry-ws_acme; Helix won't use a role that doesn't",
    );
    expect(test(role("arn:aws:iam::222222222222:role/nocreds")).message).toBe(
      "the role may not get database credentials; allow redshift-serverless:GetCredentials on arn:aws:redshift-serverless:us-west-1:123456789012:workgroup/*",
    );
    expect(
      test(rs({ cursorColumns: { orders: "status" }, tables: ["orders"] }))
        .message,
    ).toBe(
      "cursor column status of table orders is character varying(256); choose a timestamp, date or integer column",
    );
    const tested = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: rs({ host: `jdbc:redshift://${host.toUpperCase()}:5439/dev` }),
      }),
    );
    expect(tested.discovery.tables.map((t: any) => t.name)).toContain("orders");
    expect(
      tested.discovery.tables.find((t: any) => t.name === "orders").columns,
    ).toContainEqual({
      name: "account_id",
      type: "character(36)",
      nullable: false,
    });
    expect(tested.config).toEqual({
      redshift: {
        host,
        port: 5439,
        database: "dev",
        schema: "public",
        tables: [],
        cursorColumns: {},
        password: { user: "foundry_reader", password: "" },
      },
    });
    expect(JSON.stringify(tested)).not.toContain("Secret-pw1");
    const created = ok<any>(
      call("POST", `${base()}/connectors`, {
        name: "Warehouse",
        config: role("arn:aws:iam::222222222222:role/helix-foundry", {
          tables: ["Orders"],
          cursorColumns: { ORDERS: "Placed_At" },
        }),
      }),
    ).connector;
    expect(created.config.redshift).toMatchObject({
      tables: ["orders"],
      cursorColumns: { orders: "placed_at" },
      role: { roleArn: "arn:aws:iam::222222222222:role/helix-foundry" },
    });
    expect(created.config.redshift.password).toBeUndefined();
    expect(created.secretHint).toBe("IAM role");
    expect(
      refusal(call("POST", `${base(GLOBEX)}/connectors:test`, { config: rs() }))
        .message,
    ).toBe("Amazon Redshift connectors need Foundry Pro");
    // A password is kept on an edit only for the same endpoint and port.
    const withPassword = create(rs(), "Warehouse 2");
    const edit = (config: unknown) =>
      call("PATCH", `${base()}/connectors/${withPassword.id}`, { config });
    expect(
      edit(rs({ password: { user: "foundry_reader", password: "" } })).status,
    ).toBe(200);
    expect(
      refusal(
        edit(
          rs({
            host: "other.123456789012.us-west-1.redshift-serverless.amazonaws.com",
            password: { user: "foundry_reader", password: "" },
          }),
        ),
      ).message,
    ).toBe(
      "these settings connect to a different server; enter the credential again",
    );
  });

  // Databricks reads CATALOG.SCHEMA.TABLE names of its first catalog's
  // sales schema, signed in as a service principal or with a token: its own
  // checks, its words for a rejected secret, a warehouse it can't use and a
  // catalog it can't read, other catalogs and schemas it can't read, a
  // warning of full reads, and a kept secret only for its workspace and
  // principal.
  it("tests a Databricks workspace with its checks and triggers", () => {
    const db = (extra: object = {}) => ({
      databricks: {
        workspaceUrl: "https://DBC-A1B2C3D4-E5F6.cloud.databricks.com/?o=1",
        warehouseId: "/sql/1.0/warehouses/abcdef0123456789",
        catalogs: ["Main"],
        oauth: {
          clientId: "6F1C2B0E-8D3A-4C5E-9F00-0123456789AB",
          clientSecret: "dose0123456789abcdef",
        },
        ...extra,
      },
    });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(db({ workspaceUrl: "https://example.com" })).message).toContain(
      "is no Databricks workspace URL",
    );
    expect(
      test(db({ workspaceUrl: "accounts.cloud.databricks.com" })).message,
    ).toContain("account console");
    expect(test(db({ warehouseId: "no id" })).message).toContain(
      "SQL warehouse's ID",
    );
    expect(
      test(
        db({ oauth: { clientId: "x", clientSecret: "dose0123456789abcdef" } }),
      ).message,
    ).toContain("client ID, a UUID");
    expect(test(db({ oauth: undefined, token: { token: "" } })).message).toBe(
      "paste the personal access token",
    );
    expect(test(db({ oauth: undefined })).message).toBe(
      "choose how Helix signs in to Databricks: oauth or token",
    );
    expect(test(db({ catalogs: [] })).message).toBe(
      "enter at least one catalog to read",
    );
    expect(test(db({ catalogs: ["hive_metastore"] })).message).toContain(
      "no information_schema",
    );
    expect(test(db({ tables: ["orders"] })).message).toBe(
      "name orders as CATALOG.SCHEMA.TABLE",
    );
    expect(
      test(db({ schemas: ["sales"], tables: ["hr.people"] })).message,
    ).toBe("table main.hr.people is in schema main.hr, which is not chosen");
    const rejected = refusal(
      call("POST", `${base()}/connectors:test`, {
        config: db({
          oauth: {
            clientId: "6f1c2b0e-8d3a-4c5e-9f00-0123456789ab",
            clientSecret: "dose-bad-0123456789",
          },
        }),
      }),
    );
    expect(rejected.message).toBe(
      "Databricks rejected the client ID or OAuth secret; check both, and that the service principal is added to this workspace",
    );
    expect(
      test(db({ oauth: undefined, token: { token: "dapibad0123456789" } }))
        .message,
    ).toContain("rejected the personal access token");
    expect(test(db({ warehouseId: "0000nouse0000" })).message).toContain(
      "give the principal Can use on it",
    );
    expect(test(db({ catalogs: ["noaccess"] })).message).toContain(
      "does not have USE CATALOG on Catalog 'noaccess'",
    );
    const tested = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: db({
          catalogs: ["main", "finance"],
          schemas: ["main.sales", "main.hr"],
        }),
      }),
    ).discovery;
    expect(
      tested.tables.find((t: any) => t.name === "main.sales.orders"),
    ).toMatchObject({
      primaryKey: ["id"],
      foreignKeys: expect.arrayContaining([
        {
          column: "account_id",
          referencedTable: "main.sales.accounts",
          referencedColumn: "id",
        },
      ]),
    });
    expect(
      tested.tables.find((t: any) => t.name === "main.sales.orders").columns,
    ).toContainEqual({ name: "total", type: "DECIMAL(12,2)", nullable: false });
    expect(tested.tables[0].estimatedRows).toBeUndefined();
    expect(tested.unavailable).toEqual([
      "main.hr: no table the principal can read; grant it USE SCHEMA on the schema and SELECT on its tables",
      "finance: no table the principal can read; grant it USE CATALOG, USE SCHEMA and SELECT",
    ]);
    expect(tested.warnings[0]).toMatch(/^6 tables have no cursor column/);
    const followed = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: db({
          tables: ["sales.orders"],
          cursorColumns: { "sales.orders": "placed_at" },
        }),
      }),
    ).discovery;
    expect(followed.warnings).toEqual([]);
    const created = ok<any>(
      call("POST", `${base()}/connectors`, { name: "Lakehouse", config: db() }),
    ).connector;
    expect(created.config).toEqual({
      databricks: {
        workspaceUrl: "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com",
        warehouseId: "abcdef0123456789",
        catalogs: ["main"],
        schemas: [],
        tables: [],
        cursorColumns: {},
        oauth: {
          clientId: "6f1c2b0e-8d3a-4c5e-9f00-0123456789ab",
          clientSecret: "",
        },
      },
    });
    expect(created.secretHint).toBe("dose…cdef");
    // A blank secret keeps the stored one for the same workspace and
    // principal; signing in another way needs its own.
    const update = (config: unknown) =>
      call("PATCH", `${base()}/connectors/${created.id}`, {
        config,
      });
    ok(
      update(
        db({
          catalogs: ["main"],
          oauth: {
            clientId: "6f1c2b0e-8d3a-4c5e-9f00-0123456789ab",
            clientSecret: "",
          },
        }),
      ),
    );
    expect(
      refusal(update(db({ oauth: undefined, token: { token: "" } }))).message,
    ).toBe(
      "these settings connect to a different server; enter the credential again",
    );
    expect(
      refusal(call("POST", `${base(GLOBEX)}/connectors:test`, { config: db() }))
        .message,
    ).toBe("Databricks connectors need Foundry Pro");
  });

  // A catalog with metric views lists their definitions as three tables of
  // their own names, chosen beside the catalog's own and never warned of.
  it("lists a Databricks workspace's metric views", () => {
    const test = (extra: object = {}) =>
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: {
            databricks: {
              workspaceUrl: "https://dbc-1.cloud.databricks.com",
              warehouseId: "abcdef0123456789",
              catalogs: ["metrics"],
              token: { token: "dapi0123456789abcdef" },
              ...extra,
            },
          },
        }),
      ).discovery;
    const all = test();
    expect(all.tables.slice(-3).map((t: any) => t.name)).toEqual([
      "metric_views",
      "metric_view_measures",
      "metric_view_dimensions",
    ]);
    expect(
      all.tables.find((t: any) => t.name === "metric_view_measures"),
    ).toMatchObject({
      primaryKey: ["metric_view", "name"],
      foreignKeys: [
        {
          column: "metric_view",
          referencedTable: "metric_views",
          referencedColumn: "name",
        },
      ],
    });
    expect(all.warnings[0]).toMatch(/^6 tables have no cursor column/);
    expect(
      test({ tables: ["Metric_Views", "metric_view_measures"] }).warnings,
    ).toEqual([]);
  });

  // SAP HANA takes SAP HANA Cloud Central's endpoint, folds names as SAP
  // HANA does, refuses No TLS for SAP HANA Cloud, and has its own words for
  // a refused login (a rejected credential), a user whose initial password
  // must change, an instance whose allowed connections leave Helix out, a
  // schema it can't read and a cursor column it can't follow; a blank
  // password keeps the stored one for the same server only.
  it("tests an SAP HANA database with its checks and triggers", () => {
    const hana = (extra: object = {}) => ({
      sapHana: {
        host: "abc.hana.prod-eu10.hanacloud.ondemand.com:443",
        user: "FOUNDRY",
        password: "Secret-1",
        ...extra,
      },
    });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(hana({ host: "https://h.example.com" })).message).toContain(
      "enter the SQL endpoint's host",
    );
    expect(test(hana({ port: 30015 })).message).toBe(
      "the host names port 443 but the port is 30015; give one",
    );
    expect(test(hana({ password: "" })).message).toBe(
      "enter the database user's password",
    );
    expect(test(hana({ disableTls: true })).message).toBe(
      "SAP HANA Cloud takes TLS connections only; choose Require TLS",
    );
    expect(test(hana({ tables: ["ORDERS"] })).message).toBe(
      "name table ORDERS as SCHEMA.TABLE",
    );
    expect(test(hana({ host: "10.0.0.5:30015" })).message).toContain(
      "not on the public internet",
    );
    expect(test(hana({ password: "bad-1" }))).toEqual({
      status: 400,
      message:
        "SAP HANA refused the login; check the user and password, then test again",
    });
    expect(test(hana({ user: "FRESH_USER" })).message).toContain(
      "SAP HANA wants the user's password changed first",
    );
    expect(
      test(hana({ host: "closed.hana.prod-eu10.hanacloud.ondemand.com" }))
        .message,
    ).toContain("allowed connections include Helix's outbound address");
    expect(
      test(hana({ cursorColumns: { "sales.orders": "status" } })).message,
    ).toBe(
      "cursor column STATUS of table SALES.ORDERS is NVARCHAR(32); choose a TIMESTAMP, SECONDDATE, DATE, integer or DECIMAL column, or an NVARCHAR(8) date (YYYYMMDD)",
    );
    // A fixed-point DECIMAL, such as an ABAP time stamp, is a cursor, as is
    // an ABAP DATS date, an NVARCHAR(8).
    expect(
      test(hana({ cursorColumns: { "sales.orders": "total" } })).status,
    ).toBe(200);
    expect(
      test(hana({ cursorColumns: { "sales.orders": "aedat" } })).status,
    ).toBe(200);
    expect(
      test(hana({ cursorColumns: { "SALES.NOPE": "ID" } })).message,
    ).toContain("which is not in the schemas read");
    expect(test(hana({ schemas: ["finance"] })).message).toBe(
      "the user can read no table in the schemas chosen; GRANT SELECT ON SCHEMA … TO the user, then test again",
    );
    const tested = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: hana({
          schemas: ["sales", "finance"],
          cursorColumns: { "sales.orders": "placed_at" },
        }),
      }),
    ).discovery;
    expect(tested.tables.map((t: any) => t.name)).toContain("SALES.ORDERS");
    expect(
      tested.tables.find((t: any) => t.name === "SALES.ORDERS").columns,
    ).toContainEqual({ name: "TOTAL", type: "DECIMAL(12,2)", nullable: false });
    expect(
      tested.tables.find((t: any) => t.name === "SALES.ORDERS").columns,
    ).toContainEqual({ name: "AEDAT", type: "NVARCHAR(8)", nullable: false });
    expect(tested.unavailable).toEqual([
      `FINANCE: no table the user can read; GRANT SELECT ON SCHEMA "FINANCE" TO the user, or check the name's case`,
    ]);
    const created = ok<any>(
      call("POST", `${base()}/connectors`, {
        name: "Sales",
        config: hana({ tables: ["sales.orders"] }),
      }),
    ).connector;
    expect(created.config).toEqual({
      sapHana: {
        host: "abc.hana.prod-eu10.hanacloud.ondemand.com",
        port: 443,
        user: "FOUNDRY",
        password: "",
        schemas: [],
        tables: ["SALES.ORDERS"],
        disableTls: false,
        ca: "",
        cursorColumns: {},
      },
    });
    expect(created.secretHint).toBe("password set");
    const edit = (extra: object) =>
      call("PATCH", `${base()}/connectors/${created.id}`, {
        config: hana({ password: "", tables: ["SALES.ORDERS"], ...extra }),
      });
    expect(refusal(edit({ host: "other.example.com" }))).toEqual({
      status: 400,
      message:
        "these settings connect to a different server; enter the credential again",
    });
    expect(
      ok<any>(edit({ user: "READER" })).connector.config.sapHana.user,
    ).toBe("READER");
    // Connecting, and the edit, queued its syncs.
    vi.advanceTimersByTime(6000);
    const read = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${created.id}`),
    ).connector;
    expect(read.tables!.map((t) => t.name)).toEqual(["SALES.ORDERS"]);
    expect(
      JSON.stringify(call("GET", `${base()}/connectors`).body),
    ).not.toContain("Secret-1");
    expect(
      refusal(
        call("POST", `${base(GLOBEX)}/connectors:test`, { config: hana() }),
      ).message,
    ).toBe("SAP HANA connectors need Foundry Pro");
  });

  // BigQuery reads the Shop tables as the sales dataset with a service
  // account's key: its own checks (the key's project by default, a project
  // pasted before a dataset or table dropped), its words for a rejected key,
  // a service account that may not run queries ("nojobs") and datasets it
  // can't read ("private") or that aren't there, and its cost warnings.
  it("tests a BigQuery project with its checks and triggers", () => {
    const key = (email = "foundry@acme-analytics.iam.gserviceaccount.com") =>
      JSON.stringify({
        type: "service_account",
        project_id: "acme-analytics",
        private_key_id: "5c1e0d9f1a2b",
        private_key:
          "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n",
        client_email: email,
      });
    const bq = (extra: object = {}) => ({
      bigquery: { serviceAccountKey: key(), ...extra },
    });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(bq({ serviceAccountKey: "{}" })).message).toContain(
      "paste the service account's JSON key",
    );
    expect(test(bq({ project: "My Project" })).message).toContain(
      "enter the project ID that holds the datasets",
    );
    expect(test(bq({ datasets: ["sales-eu"] })).message).toContain(
      "dataset sales-eu: a dataset ID has only letters, digits and underscores",
    );
    expect(test(bq({ tables: ["orders"] })).message).toBe(
      "name table orders as DATASET.TABLE",
    );
    expect(
      test(bq({ datasets: ["sales"], tables: ["marketing.campaigns"] }))
        .message,
    ).toBe(
      "table marketing.campaigns is in dataset marketing, which is not chosen",
    );
    expect(
      test(bq({ serviceAccountKey: key().replace("MIIE", "bad") })),
    ).toMatchObject({
      message:
        "Google rejected this service account key: the key, or its service account, was deleted or disabled; create a new JSON key and paste it",
    });
    expect(
      test(
        bq({
          serviceAccountKey: key(
            "nojobs@acme-analytics.iam.gserviceaccount.com",
          ),
        }),
      ).message,
    ).toBe(
      "the service account may not run queries in project acme-analytics: grant it BigQuery Job User (roles/bigquery.jobUser) on the project",
    );
    expect(
      test(bq({ cursorColumns: { "sales.orders": "total" } })).message,
    ).toBe(
      "cursor column total of table sales.orders is NUMERIC(12, 2); choose a TIMESTAMP, DATETIME, DATE or INT64 column",
    );
    expect(
      test(bq({ cursorColumns: { "sales.orders": "nope" } })).message,
    ).toBe("table sales.orders has no column nope to use as its cursor");
    const tested = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: bq({
          datasets: ["acme-analytics.sales", "private_hr", "gone"],
        }),
      }),
    ).discovery;
    expect(tested.tables.map((t: any) => t.name)).toContain("sales.orders");
    expect(
      tested.tables.find((t: any) => t.name === "sales.orders"),
    ).toMatchObject({
      primaryKey: ["id"],
      foreignKeys: [
        {
          column: "account_id",
          referencedTable: "sales.accounts",
          referencedColumn: "id",
        },
        {
          column: "user_id",
          referencedTable: "sales.users",
          referencedColumn: "id",
        },
      ],
    });
    expect(
      tested.tables.find((t: any) => t.name === "sales.orders").columns,
    ).toContainEqual({
      name: "total",
      type: "NUMERIC(12, 2)",
      nullable: false,
    });
    expect(tested.unavailable).toHaveLength(2);
    expect(tested.unavailable[0]).toMatch(
      /^private_hr: BigQuery: Access Denied.*grant the service account BigQuery Data Viewer/,
    );
    expect(tested.unavailable[1]).toMatch(
      /^gone: BigQuery: Not found: Dataset/,
    );
    expect(tested.warnings[0]).toMatch(
      /^6 tables have no cursor column, so every sync reads them in full, at most every 6h0m0s, and each full read scans about [\d.]+ [KMG]B in project acme-analytics/,
    );
    const followed = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: bq({
          tables: ["sales.orders"],
          cursorColumns: { "acme-analytics.sales.orders": "placed_at" },
        }),
      }),
    ).discovery;
    expect(followed.warnings).toEqual([
      expect.stringMatching(
        /^table sales\.orders isn't partitioned by its cursor column placed_at, so each change read scans the whole table's columns/,
      ),
    ]);
    const created = ok<any>(
      call("POST", `${base()}/connectors`, {
        name: "Sales",
        config: bq({ datasets: ["sales"] }),
      }),
    ).connector;
    expect(created.config).toEqual({
      bigquery: {
        serviceAccountKey: "",
        project: "acme-analytics",
        datasets: ["sales"],
        tables: [],
        cursorColumns: {},
      },
    });
    expect(created.secretHint).toBe(
      "foundry@acme-analytics.iam.gserviceaccount.com…1a2b",
    );
    expect(
      refusal(call("POST", `${base(GLOBEX)}/connectors:test`, { config: bq() }))
        .message,
    ).toBe("BigQuery connectors need Foundry Pro");
  });

  // ClickHouse reads the Shop tables of database shop as DATABASE.TABLE: its
  // own checks of a pasted URL and the scope, its words for a rejected
  // password, a user with readonly = 1 and a Cloud service still waking,
  // a database it can't see, key columns and a cursor off a table's key.
  it("tests a ClickHouse server with its checks and triggers", () => {
    const ch = (extra: object = {}) => ({
      clickhouse: {
        host: "https://abc.eu-west-1.aws.clickhouse.cloud:8443",
        user: "foundry_reader",
        password: "Long-password-1",
        ...extra,
      },
    });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    const tested = (config: unknown) =>
      ok<any>(call("POST", `${base()}/connectors:test`, { config })).discovery;
    expect(test(ch({ host: "tcp://ch.example.com" })).message).toBe(
      "enter the ClickHouse server's host name, or its https:// URL",
    );
    expect(test(ch({ host: "ch.example.com/x" })).message).toBe(
      "enter the ClickHouse server's host name or IP address",
    );
    expect(test(ch({ user: " " })).message).toBe("enter the ClickHouse user");
    expect(test(ch({ password: "" })).message).toBe(
      "enter the ClickHouse user's password",
    );
    expect(test(ch({ port: 70000 })).message).toBe(
      "the port must be between 1 and 65535",
    );
    expect(test(ch({ ca: "nope" })).message).toBe(
      "the CA certificate is not a PEM certificate",
    );
    expect(test(ch({ databases: ["system"] })).message).toBe(
      "system is ClickHouse's own database; choose the databases that hold your tables",
    );
    expect(test(ch({ tables: ["orders"] })).message).toBe(
      "name table orders as DATABASE.TABLE",
    );
    expect(
      test(ch({ databases: ["shop"], tables: ["hr.people"] })).message,
    ).toBe("table hr.people is in database hr, which is not chosen");
    expect(
      test(
        ch({
          tables: ["shop.orders"],
          cursorColumns: { "shop.users": "created_at" },
        }),
      ).message,
    ).toBe(
      "cursor column created_at names table shop.users, which is not chosen",
    );
    expect(test(ch({ host: "127.0.0.1" })).message).toContain(
      "not on the public internet",
    );
    expect(test(ch({ password: "bad-pw" })).message).toBe(
      "ClickHouse rejected the user and password; check them, then test again",
    );
    expect(test(ch({ user: "locked_reader" })).message).toContain(
      "readonly = 2",
    );
    expect(test(ch({ host: "idle.clickhouse.cloud" })).message).toContain(
      "an idle ClickHouse Cloud service takes a minute to wake",
    );
    expect(
      test(ch({ keyColumns: { "shop.orders": { columns: ["nope"] } } }))
        .message,
    ).toBe("table shop.orders has no column nope to use in its key");
    expect(
      test(ch({ cursorColumns: { "shop.orders": "status" } })).message,
    ).toBe(
      "cursor column status of table shop.orders is String; choose a DateTime, DateTime64, Date or integer column",
    );
    const found = tested(ch({ databases: ["shop", "hr"] }));
    expect(found.tables.map((t: any) => t.name)).toContain("shop.orders");
    expect(
      found.tables.find((t: any) => t.name === "shop.orders"),
    ).toMatchObject({ primaryKey: ["id"], foreignKeys: [] });
    expect(
      found.tables.find((t: any) => t.name === "shop.orders").columns,
    ).toContainEqual({
      name: "total",
      type: "Decimal(12, 2)",
      nullable: false,
    });
    expect(
      found.tables.find((t: any) => t.name === "shop.users").columns,
    ).toContainEqual({
      name: "name",
      type: "Nullable(String)",
      nullable: true,
    });
    expect(found.unavailable).toEqual([
      "shop.daily_orders: a materialized view whose rows are in its TO table, which Helix reads, or in an inner table this user can't see",
      "hr: no table the user can see; check its name and grant the user SELECT on it (GRANT SELECT ON `hr`.* TO …)",
    ]);
    const followed = tested(
      ch({
        keyColumns: { "shop.orders": { columns: ["id", "placed_at"] } },
        cursorColumns: {
          "shop.orders": "placed_at",
          "shop.users": "created_at",
        },
      }),
    );
    expect(
      followed.tables.find((t: any) => t.name === "shop.orders").primaryKey,
    ).toEqual(["id", "placed_at"]);
    expect(followed.warnings).toEqual([
      "cursor column created_at of table shop.users is in neither its sorting key nor its partition key, so each change read scans the whole table",
    ]);
    const created = ok<any>(
      call("POST", `${base()}/connectors`, {
        name: "Shop",
        config: ch({ databases: [" shop "], tables: ["shop.orders"] }),
      }),
    ).connector;
    expect(created.config).toEqual({
      clickhouse: {
        host: "abc.eu-west-1.aws.clickhouse.cloud",
        port: 8443,
        user: "foundry_reader",
        password: "",
        databases: ["shop"],
        tables: ["shop.orders"],
        cursorColumns: {},
        keyColumns: {},
      },
    });
    expect(created.secretHint).toBe("password set");
    expect(
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: ch({ host: "http://ch.example.com" }),
        }),
      ).config.clickhouse,
    ).toMatchObject({ host: "ch.example.com", port: 8123, disableTls: true });
    expect(
      refusal(call("POST", `${base(GLOBEX)}/connectors:test`, { config: ch() }))
        .message,
    ).toBe("ClickHouse connectors need Foundry Pro");
  });

  // MongoDB takes the password out of its connection string, keeps only the
  // options the backend reads, and has its own words for a refused sign-in,
  // a user that may not read, a database holding nothing, a standalone
  // server and a private host.
  it("tests a MongoDB deployment with its checks and triggers", () => {
    const mongo = (extra: object = {}) => ({
      mongodb: {
        connectionString:
          "mongodb+srv://foundry:s3cret@cluster0.abcde.mongodb.net/?retryWrites=true&w=majority&appName=Cluster0",
        ...extra,
      },
    });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(mongo({ connectionString: "postgres://x" })).message).toBe(
      "enter the connection string, starting mongodb:// or mongodb+srv://",
    );
    expect(
      test(
        mongo({
          connectionString:
            "mongodb+srv://foundry:<db_password>@cluster0.abcde.mongodb.net/",
        }),
      ).message,
    ).toContain("replace <db_password> in the connection string");
    expect(
      test(mongo({ connectionString: "mongodb://foundry@db.example.com/" }))
        .message,
    ).toBe("enter the password of user foundry");
    expect(
      test(
        mongo({
          connectionString: "mongodb://db.example.com/",
          password: "p",
        }),
      ).message,
    ).toContain("add the user to the connection string");
    expect(
      test(
        mongo({
          connectionString:
            "mongodb://foundry:p@db.example.com/?tlsAllowInvalidCertificates=true",
        }),
      ).message,
    ).toContain("always verifies the server's certificate");
    expect(
      test(
        mongo({
          connectionString:
            "mongodb://foundry:p@db.example.com/?authMechanism=MONGODB-AWS",
        }),
      ).message,
    ).toContain("authMechanism MONGODB-AWS isn't supported");
    // PLAIN (LDAP) sends the password itself, so only over TLS.
    expect(
      test(
        mongo({
          connectionString:
            "mongodb://foundry:p@db.example.com/?authMechanism=PLAIN",
        }),
      ).message,
    ).toBe(
      "authMechanism=PLAIN sends the password in clear text; add tls=true to the connection string",
    );
    expect(test(mongo({ tables: ["orders"] })).message).toBe(
      "name collection orders as DATABASE.COLLECTION",
    );
    expect(test(mongo({ sampleSize: 50 })).message).toBe(
      "the sample size must be between 100 and 10000 documents",
    );
    expect(
      test(mongo({ connectionString: "mongodb://foundry:p@10.0.0.5/" }))
        .message,
    ).toContain("not on the public internet");
    expect(test(mongo({ password: "a-bad-one" }))).toEqual({
      status: 400,
      message:
        "MongoDB refused the sign-in; check the user, the password and the authSource (the database the user was made in, usually admin), then test again",
    });
    expect(
      test(mongo({ cursorFields: { "shop.orders": "status" } })).message,
    ).toBe(
      "cursor field status of shop.orders holds string; choose a field holding dates, timestamps or integers",
    );
    const tested = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: mongo({ databases: ["shop", "crm"] }),
      }),
    );
    expect(tested.discovery.tables.map((t: any) => t.name)).toEqual([
      "shop.customers",
      "shop.orders",
      "shop.events",
    ]);
    expect(tested.discovery.tables[1]).toMatchObject({
      primaryKey: ["_id"],
      estimatedRows: "9604",
    });
    expect(JSON.parse(tested.discovery.tables[1].preview[0])).toMatchObject({
      total: "1200.50",
    });
    expect(tested.discovery.unavailable).toEqual([
      "crm: no collection the user can read; check the database's name and that the user has the read role on it",
      "shop.big_customers: a view; Helix reads collections, so choose the ones it is built on",
    ]);
    expect(tested.discovery.warnings).toEqual([
      "in the 1000 documents sampled per collection, shop.orders.status holds string, int; such a field is read as text",
    ]);
    // Stored without the password, and change streams decided.
    expect(tested.config.mongodb).toMatchObject({
      connectionString: "mongodb+srv://foundry@cluster0.abcde.mongodb.net/",
      changeStreams: true,
      password: "",
    });
    // The read preference and its tag sets are kept, every one in order.
    expect(
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: mongo({
            connectionString:
              "mongodb+srv://foundry:s3cret@cluster0.abcde.mongodb.net/?readPreference=secondary&readPreferenceTags=nodeType:ANALYTICS&readPreferenceTags=&w=majority",
          }),
        }),
      ).config.mongodb.connectionString,
    ).toBe(
      "mongodb+srv://foundry@cluster0.abcde.mongodb.net/?readPreference=secondary&readPreferenceTags=nodeType%3AANALYTICS&readPreferenceTags=",
    );
    // In its canonical spelling, tags trimmed, as the backend stores them.
    expect(
      ok<any>(
        call("POST", `${base()}/connectors:test`, {
          config: mongo({
            connectionString:
              "mongodb+srv://foundry:s3cret@cluster0.abcde.mongodb.net/?readpreference=SECONDARYPREFERRED&readPreferenceTags=nodeType%20:%20ANALYTICS",
          }),
        }),
      ).config.mongodb.connectionString,
    ).toBe(
      "mongodb+srv://foundry@cluster0.abcde.mongodb.net/?readPreference=secondaryPreferred&readPreferenceTags=nodeType%3AANALYTICS",
    );
    // An unknown mode, tags without a mode other than primary, and a
    // malformed tag set are refused in the backend's words.
    for (const [query, message] of [
      [
        "readPreference=fastest",
        "the connection string's readPreference fastest isn't primary, primaryPreferred, secondary, secondaryPreferred or nearest",
      ],
      [
        "readPreferenceTags=dc:ny",
        "readPreferenceTags choose among secondaries; add readPreference=secondaryPreferred (or another mode than primary)",
      ],
      [
        "readPreference=primary&readPreferenceTags=dc:ny",
        "readPreferenceTags choose among secondaries; add readPreference=secondaryPreferred (or another mode than primary)",
      ],
      [
        "readPreference=nearest&readPreferenceTags=dc",
        'the connection string\'s readPreferenceTags "dc" is malformed; write name:value pairs joined by commas',
      ],
    ])
      expect(
        refusal(
          call("POST", `${base()}/connectors:test`, {
            config: mongo({
              connectionString: `mongodb+srv://foundry:s3cret@cluster0.abcde.mongodb.net/?${query}`,
            }),
          }),
        ).message,
      ).toBe(message);
    const noread = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: mongo({ password: "noread-pw" }),
      }),
    ).discovery;
    expect(noread.tables.map((t: any) => t.name)).toEqual(["shop.customers"]);
    expect(noread.unavailable).toContain(
      "shop.orders: the user may not read it; grant it the read role on shop",
    );
    const standalone = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: mongo({
          connectionString:
            "mongodb://foundry:p@standalone.example.com:27017/shop",
          cursorFields: { "shop.orders": "updatedAt" },
        }),
      }),
    );
    expect(standalone.config.mongodb.changeStreams).toBe(false);
    expect(standalone.config.mongodb.databases).toEqual(["shop"]);
    expect(standalone.discovery.warnings[1]).toBe(
      "this is a standalone server, which has no change streams, so 2 collections without a cursor field are read in full on every sync: run it as a replica set, or give large collections a cursor field",
    );
    const created = ok<any>(
      call("POST", `${base()}/connectors`, {
        name: "Shop",
        config: mongo({ tables: ["shop.orders"] }),
      }),
    ).connector;
    expect(created.secretHint).toBe("password set");
    expect(JSON.stringify(created)).not.toContain("s3cret");
    // An edit that leaves the password out keeps it, for the same hosts only.
    const update = (config: unknown) =>
      call("PATCH", `${base()}/connectors/${created.id}`, { config });
    ok(
      update({
        mongodb: {
          connectionString: "mongodb+srv://foundry@cluster0.abcde.mongodb.net/",
          tables: ["shop.orders", "shop.customers"],
        },
      }),
    );
    expect(
      refusal(
        update({
          mongodb: {
            connectionString:
              "mongodb+srv://foundry@cluster1.other.mongodb.net/",
          },
        }),
      ).message,
    ).toBe(
      "these settings connect to a different server; enter the credential again",
    );
    expect(
      refusal(
        call("POST", `${base(GLOBEX)}/connectors:test`, { config: mongo() }),
      ).message,
    ).toBe("MongoDB connectors need Foundry Pro");
  });

  it("tests a SQL Server database with its defaults and triggers", () => {
    const ms = (extra: object = {}) => ({
      sqlserver: { ...pg().postgres, ...extra },
    });
    const tested = ok<any>(
      call("POST", `${base()}/connectors:test`, { config: ms() }),
    );
    expect(tested.discovery.tables[0].columns[0]).toEqual({
      name: "id",
      type: "uniqueidentifier",
      nullable: false,
    });
    expect(
      tested.discovery.tables.find((t: any) => t.name === "orders").columns,
    ).toContainEqual({ name: "total", type: "decimal", nullable: false });
    const test = (config: unknown) =>
      refusal(call("POST", `${base()}/connectors:test`, { config }));
    expect(test(ms({ host: "sql.example.com\\SQLEXPRESS" })).message).toBe(
      "enter the server's host name without an instance name (host\\instance); give a named instance's TCP port instead",
    );
    for (const password of ["wrong", "a-bad-one"])
      expect(test(ms({ password })).message).toBe(
        "SQL Server refused the login; check the user and password, then test again",
      );
    expect(test(ms({ database: "noaccess" })).message).toBe(
      "the login can't open database noaccess; check its name and that the user is mapped to it",
    );
    const partial = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: ms({ database: "partial" }),
      }),
    ).discovery;
    expect(partial.unavailable).toEqual([
      "orders: the user may not SELECT from it",
    ]);
    expect(partial.tables.map((t: any) => t.name)).not.toContain("orders");
    expect(test(ms({ schema: "sales" })).message).toBe(
      "schema sales has no table the user may SELECT from; check its name and grant the user SELECT on it (GRANT SELECT ON SCHEMA::[sales] TO [ro]), then test again",
    );
    const created = ok<any>(
      call("POST", `${base()}/connectors`, { name: "Sales", config: ms() }),
    ).connector;
    expect(created.config).toEqual({
      sqlserver: {
        host: "db.example.com",
        port: 1433,
        database: "app",
        user: "ro",
        password: "",
        schema: "dbo",
        tables: [],
        disableTls: false,
        ca: "",
      },
    });
    expect(created.secretHint).toBe("password set");
    // Cursor columns, which SQL Server follows tables by, are kept.
    const followed = ok<any>(
      call("POST", `${base()}/connectors`, {
        name: "Followed",
        config: ms({ cursorColumns: { " orders ": " rv ", x: " " } }),
      }),
    ).connector;
    expect(followed.config.sqlserver.cursorColumns).toEqual({ orders: "rv" });
    expect(
      test(ms({ tables: ["orders"], cursorColumns: { audit: "rv" } })).message,
    ).toBe("cursor column rv names table audit, which is not chosen");
    expect(
      refusal(call("POST", `${base(GLOBEX)}/connectors:test`, { config: ms() }))
        .message,
    ).toBe("SQL Server connectors need Foundry Pro");
  });

  it("gates the database kinds on Foundry Pro with the billing reason", () => {
    const reply = call("POST", `${base(GLOBEX)}/connectors`, {
      name: "Shop",
      config: pg(),
    });
    expect(reply.status).toBe(400);
    expect(reply.body).toMatchObject({
      code: 9,
      message: "PostgreSQL connectors need Foundry Pro",
      details: [{ reason: "FOUNDRY_PRO_REQUIRED" }],
    });
    expect(
      refusal(
        call("POST", `${base(GLOBEX)}/connectors:test`, {
          config: { mysql: pg().postgres },
        }),
      ).message,
    ).toBe("MySQL connectors need Foundry Pro");
  });

  it("creates a connector whose responses never carry the credential", () => {
    expect(
      refusal(
        call("POST", `${base()}/connectors`, {
          name: " ",
          config: { stripe: { apiKey: stripeKey } },
        }),
      ).message,
    ).toBe("name must be 1 to 120 characters");
    expect(
      call("POST", `${base()}/connectors`, {
        name: "x".repeat(121),
        config: { stripe: { apiKey: stripeKey } },
      }).status,
    ).toBe(400);
    const created = call("POST", `${base()}/connectors`, {
      name: " Billing ",
      config: { stripe: { apiKey: stripeKey } },
    });
    const body = ok<any>(created);
    expect(body.connector).toMatchObject({
      name: "Billing",
      kind: "stripe",
      secretHint: "sk_test…Abcd",
      tables: [],
      lastSync: null,
      config: { stripe: { apiKey: "" } },
    });
    expect(body.discovery.tables).toHaveLength(15);
    const db = create(pg({ password: "s3cret-pw" }), "Shop");
    expect(db.secretHint).toBe("password set");
    expect(db.config).toEqual({
      postgres: {
        host: "db.example.com",
        port: 5432,
        database: "app",
        user: "ro",
        password: "",
        schema: "public",
        tables: [],
        disableTls: false,
        ca: "",
      },
    });
    const everything = JSON.stringify([
      call("GET", `${base()}/connectors`).body,
      call("GET", `${base()}/connectors/${db.id}`).body,
      call("GET", `${base()}/connectors/${body.connector.id}`).body,
    ]);
    expect(everything).not.toContain(stripeKey);
    expect(everything).not.toContain("s3cret-pw");
  });
});

describe("a create's schedule", () => {
  const stripe = { stripe: { apiKey: stripeKey } };
  const createWith = (syncEverySeconds: string, config: unknown = stripe) =>
    call("POST", `${base()}/connectors`, {
      name: "Billing",
      config,
      syncEverySeconds,
    });
  it("creates a connection manual only, with no sync until one is asked for", () => {
    const { connector } = ok<{ connector: Connector }>(createWith("-1"));
    expect(connector.schedule).toMatchObject({
      everySeconds: "-1",
      effectiveEverySeconds: "0",
      nextSyncAt: null,
    });
    expect(connector.lastSync).toBeNull();
    vi.advanceTimersByTime(60_000);
    expect(
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${connector.id}`),
      ).connector.lastSync,
    ).toBeNull();
    expect(syncOf(connector.id).status).toBe("CONNECTOR_SYNC_STATUS_QUEUED");
  });
  it("reads a create without one as the plan's interval", () => {
    const { connector } = ok<{ connector: Connector }>(
      call("POST", `${base()}/connectors`, { name: "Billing", config: stripe }),
    );
    expect(connector.schedule?.everySeconds).toBe("0");
  });
  it("keeps the plan's interval or a longer one", () => {
    expect(
      ok<{ connector: Connector }>(createWith("0")).connector.schedule
        ?.everySeconds,
    ).toBe("0");
    expect(
      ok<{ connector: Connector }>(createWith("7200")).connector.schedule
        ?.everySeconds,
    ).toBe("7200");
  });
  it("refuses an interval the backend refuses, storing nothing", () => {
    expect(refusal(createWith("900"))).toEqual({
      status: 400,
      message: "Foundry Pro syncs at most every 1h0m0s",
    });
    expect(refusal(createWith("-2")).status).toBe(400);
    expect(refusal(createWith("soon")).status).toBe(400);
    expect(refusal(createWith(String(31 * 86400))).status).toBe(400);
    expect(
      refusal(createWith("-1", { events: { description: "Notes" } })),
    ).toEqual({
      status: 400,
      message:
        "this connection syncs as its source sends data: it has no sync interval to set",
    });
    expect(
      ok<{ connectors: Connector[] }>(
        call("GET", `${base()}/connectors`),
      ).connectors.filter((c) => c.name === "Billing"),
    ).toEqual([]);
  });
});

describe("syncs", () => {
  it("queues, runs and writes each table's newest snapshot", () => {
    const c = create(pg({ tables: ["orders", "users"] }));
    const queued = syncOf(c.id);
    expect(queued).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_QUEUED",
      attempts: 0,
      startedAt: null,
      finishedAt: null,
      rowsSynced: "0",
      error: "",
      lastProgressAt: null,
    });
    expect(queued.nextAttemptAt).toBeTruthy();
    expect(
      refusal(call("POST", `${base()}/connectors/${c.id}:sync`, {})),
    ).toEqual({
      status: 409,
      message: "a sync of this connector is already queued or running",
    });
    const get = () =>
      ok<{ sync: ConnectorSync }>(
        call("GET", `${base()}/connector-syncs/${queued.id}`),
      ).sync;
    vi.advanceTimersByTime(1000);
    expect(get()).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_RUNNING",
      attempts: 1,
      // A running attempt read its first rows as it started, and has no
      // next attempt, whose time would only be past.
      nextAttemptAt: null,
    });
    expect(get().startedAt).toBeTruthy();
    expect(get().lastProgressAt).toBe(get().startedAt);
    vi.advanceTimersByTime(2000);
    expect(get().lastProgressAt).toBe(get().startedAt);
    expect(get()).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_SUCCEEDED",
      rowsSynced: String(9604 + 2318),
    });
    const after = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(after.lastSync?.id).toBe(queued.id);
    expect(after.tables?.map((t) => [t.name, t.rowCount, t.syncId])).toEqual([
      ["orders", "9604", queued.id],
      ["users", "2318", queued.id],
    ]);
    expect(after.tables?.[0]?.columns?.[2]).toEqual({
      name: "user_id",
      type: "uuid",
      nullable: true,
    });
  });

  // A publisher's last step (the backend's SyncConnectorRequest.follow_up):
  // the one sync that reads the source no earlier than the request.
  it("answers a follow-up request with the sync that reads after it, never ALREADY_EXISTS", () => {
    const c = create(pg({ tables: ["orders"] }));
    const followUp = () =>
      ok<{ sync: ConnectorSync }>(
        call("POST", `${base()}/connectors/${c.id}:sync`, {
          full: true,
          followUp: true,
        }),
      ).sync;
    const get = (id: string) =>
      ok<{ sync: ConnectorSync }>(
        call("GET", `${base()}/connector-syncs/${id}`),
      ).sync;
    // None live: a new sync, which answers again while it has never started.
    const first = followUp();
    expect(first.status).toBe("CONNECTOR_SYNC_STATUS_QUEUED");
    expect(followUp().id).toBe(first.id);
    // Once it reads, one follow-up, which every later request shares, while
    // a plain request is still refused.
    vi.advanceTimersByTime(1000);
    expect(get(first.id).status).toBe("CONNECTOR_SYNC_STATUS_RUNNING");
    const next = followUp();
    expect(next.id).not.toBe(first.id);
    expect(followUp().id).toBe(next.id);
    expect(
      refusal(call("POST", `${base()}/connectors/${c.id}:sync`, {})).status,
    ).toBe(409);
    // It waits for the live sync, past its own clock, and its clock starts
    // where that sync ended.
    vi.advanceTimersByTime(1400);
    const ended = get(first.id);
    expect(ended.status).toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
    expect(get(next.id)).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_QUEUED",
      startedAt: null,
    });
    // Queued and never started, it is the sync a request now is answered.
    expect(followUp().id).toBe(next.id);
    vi.advanceTimersByTime(600);
    expect(get(next.id)).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_RUNNING",
      startedAt: new Date(Date.parse(ended.finishedAt!) + 600).toISOString(),
    });
    // Reading, it gets a follow-up of its own.
    const third = followUp();
    expect([first.id, next.id]).not.toContain(third.id);
    vi.advanceTimersByTime(1800);
    expect(get(next.id).status).toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
    expect(get(third.id).status).toBe("CONNECTOR_SYNC_STATUS_QUEUED");
    vi.advanceTimersByTime(2400);
    expect(get(third.id).status).toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
    expect(
      ok<{ syncs: ConnectorSync[] }>(
        call("GET", `${base()}/connectors/${c.id}/syncs`),
      ).syncs.map((s) => s.id),
    ).toEqual([third.id, next.id, first.id]);
  });

  // The backend's CancelConnectorSync: a live sync ends cancelled at once,
  // writing nothing, and the connector syncs again.
  it("cancels a live sync before it writes, and a follow-up behind it runs next", () => {
    const c = create(pg({ tables: ["orders"] }));
    const cancel = (id: string, userId?: string) =>
      call("POST", `${base()}/connector-syncs/${id}:cancel`, {}, userId);
    const get = (id: string) =>
      ok<{ sync: ConnectorSync }>(
        call("GET", `${base()}/connector-syncs/${id}`),
      ).sync;
    const first = syncOf(c.id);
    vi.advanceTimersByTime(1000);
    expect(get(first.id).status).toBe("CONNECTOR_SYNC_STATUS_RUNNING");
    const followUp = ok<{ sync: ConnectorSync }>(
      call("POST", `${base()}/connectors/${c.id}:sync`, { followUp: true }),
    ).sync;
    // A member can't; an owner can, and a second cancel returns it.
    expect(refusal(cancel(first.id, "usr_alan")).status).toBe(403);
    const cancelled = ok<{ sync: ConnectorSync }>(cancel(first.id)).sync;
    expect(cancelled.status).toBe("CONNECTOR_SYNC_STATUS_CANCELLED");
    expect(cancelled.finishedAt).toBeTruthy();
    expect(ok<{ sync: ConnectorSync }>(cancel(first.id)).sync.status).toBe(
      "CONNECTOR_SYNC_STATUS_CANCELLED",
    );
    // Past its own clock it stays cancelled, having written no table, and
    // the follow-up, whose clock started at the cancel, syncs.
    vi.advanceTimersByTime(3000);
    expect(get(first.id).status).toBe("CONNECTOR_SYNC_STATUS_CANCELLED");
    expect(get(followUp.id).status).toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
    const tables = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector.tables;
    expect(tables?.map((t) => t.syncId)).toEqual([followUp.id]);
    // One that ended otherwise, or none, is refused.
    expect(refusal(cancel(followUp.id))).toEqual({
      status: 400,
      message: "the sync has already ended",
    });
    expect(refusal(cancel("sync_none")).status).toBe(404);
  });

  it("gives API tables the column names found in their rows", () => {
    const c = create({ workos: { apiKey: "sk_live_workos1" } });
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const tables = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector.tables!;
    expect(tables).toHaveLength(9);
    const members = tables.find((t) => t.name === "directory_group_members")!;
    expect(members.primaryKey).toEqual([
      "directory_group_id",
      "directory_user_id",
    ]);
    expect(members.columns).toEqual([
      { name: "directory_group_id", type: "", nullable: false },
      { name: "directory_user_id", type: "", nullable: false },
    ]);
  });

  it("fails PostHog's events over the row limit alone and keeps the history newest first", () => {
    const c = create({ posthog: { apiKey: "phx_1", eventDays: 120 } });
    const first = syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const second = syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const syncs = ok<{ syncs: ConnectorSync[] }>(
      call("GET", `${base()}/connectors/${c.id}/syncs`),
    ).syncs;
    expect(syncs.map((s) => s.id)).toEqual([second.id, first.id]);
    expect(syncs[0]).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_FAILED",
      error:
        "table events has more than 2,000,000 rows, the most one table may hold; the other tables synced",
    });
    expect(
      ok<{ syncs: ConnectorSync[] }>(
        call("GET", `${base()}/connectors/${c.id}/syncs?limit=1`),
      ).syncs,
    ).toHaveLength(1);
    // The other tables synced; events failed, and automatic syncs go on.
    const connector = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(connector.tables!.length).toBeGreaterThan(0);
    expect(connector.tables!.map((t) => t.name)).not.toContain("events");
    expect(connector.schedule?.pausedReason).toBeFalsy();
  });

  it("estimates a database's rows at a test, against the row limit", () => {
    const body = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: pg({ database: "bigshop" }),
      }),
    );
    expect(body.discovery.maxRows).toBe("2000000");
    const rows = Object.fromEntries(
      body.discovery.tables.map(
        (t: { name: string; estimatedRows: string }) => [
          t.name,
          t.estimatedRows,
        ],
      ),
    );
    expect(rows).toMatchObject({ orders: "3100000", accounts: "412" });
    // An API source's tables carry no estimate.
    const stripe = ok<any>(
      call("POST", `${base()}/connectors:test`, {
        config: { stripe: { apiKey: stripeKey } },
      }),
    );
    expect(stripe.discovery.tables[0]).not.toHaveProperty("estimatedRows");
  });

  it("fails a table over the row limit alone, syncing the rest", () => {
    const c = create(pg({ database: "bigshop" }), "Big shop");
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const failed = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(failed.lastSync).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_FAILED",
      error:
        "table orders has more than 2,000,000 rows, the most one table may hold; the other tables synced",
    });
    expect(failed.schedule?.pausedReason).toBeFalsy();
    expect(failed.tables!.map((t) => t.name)).toEqual([
      "accounts",
      "order_items",
      "people",
      "products",
      "users",
    ]);
  });

  it("pauses on a new table over the row limit that a cursor column follows", () => {
    const c = create(
      pg({ database: "bigshop", cursorColumns: { orders: "updated_at" } }),
      "Big shop",
    );
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const failed = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    const why =
      "table orders has more than 2,000,000 rows, the most one table may hold";
    expect(failed.lastSync).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_FAILED",
      error: why,
    });
    expect(failed.schedule?.pausedReason).toBe(why);
  });

  it("counts a failed table's kept rows in a partial sync's rows", () => {
    const c = create({ posthog: { apiKey: "phx_1" } });
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    ok(
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: { posthog: { apiKey: "phx_1", eventDays: 120 } },
      }),
    );
    // Moving the settings queues the sync.
    vi.advanceTimersByTime(3000);
    const connector = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(connector.lastSync?.status).toBe("CONNECTOR_SYNC_STATUS_FAILED");
    expect(connector.tables!.map((t) => t.name)).toContain("events");
    expect(connector.lastSync?.rowsSynced).toBe(
      String(connector.tables!.reduce((n, t) => n + Number(t.rowCount), 0)),
    );
  });

  it("pauses a connector whose every table is over the row limit, until its settings change", () => {
    const c = create(
      pg({ database: "bigshop", tables: ["orders"] }),
      "Big shop",
    );
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const failed = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    const why =
      "table orders has more than 2,000,000 rows, the most one table may hold";
    expect(failed.lastSync).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_FAILED",
      error: why,
    });
    expect(failed.schedule?.pausedReason).toBe(why);
    // Its tables keep nothing of the failed sync, nor do they take an
    // estimate.
    expect(failed.tables).toEqual([]);
    // Saving settings clears the pause; leaving the table out syncs the rest.
    const saved = ok<{ connector: Connector }>(
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: pg({
          database: "bigshop",
          password: "",
          tables: ["accounts", "users"],
        }),
      }),
    ).connector;
    expect(saved.schedule?.pausedReason).toBe("");
    vi.advanceTimersByTime(3000);
    const synced = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(synced.lastSync?.status).toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
    expect(synced.tables!.map((t) => t.name)).toEqual(["accounts", "users"]);
    expect(synced.tables![0]).not.toHaveProperty("estimatedRows");
  });

  it("keeps a pause through a sync now that fails again", () => {
    const c = create(
      pg({ database: "bigshop", tables: ["orders"] }),
      "Big shop",
    );
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const why = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector.schedule?.pausedReason;
    expect(why).toContain("table orders has more than");
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    const again = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(again.lastSync?.status).toBe("CONNECTOR_SYNC_STATUS_FAILED");
    expect(again.schedule?.pausedReason).toBe(why);
    // A rename alone keeps it.
    expect(
      ok<{ connector: Connector }>(
        call("PATCH", `${base()}/connectors/${c.id}`, { name: "Orders" }),
      ).connector.schedule?.pausedReason,
    ).toBe(why);
    // A connector whose syncs succeed has none.
    const shop = create(pg(), "Shop");
    syncOf(shop.id);
    vi.advanceTimersByTime(3000);
    expect(
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${shop.id}`),
      ).connector.schedule?.pausedReason,
    ).toBe("");
  });

  it("pauses an API connector whose stored key the provider rejects, until a new key is saved", () => {
    const c = create({ stripe: { apiKey: stripeKey } }, "Stripe");
    const shop = create(pg(), "Shop");
    Object.assign(config, { rejectStoredKeys: true });
    syncOf(c.id);
    syncOf(shop.id);
    vi.advanceTimersByTime(3000);
    const why = "Stripe rejected this key; check it and test again";
    const rejected = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${c.id}`),
    ).connector;
    expect(rejected.lastSync).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_FAILED",
      error: why,
    });
    expect(rejected.schedule?.pausedReason).toBe(why);
    // A database's password is no API key: it syncs on.
    expect(
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${shop.id}`),
      ).connector.schedule?.pausedReason,
    ).toBe("");
    // A new key resumes it.
    Object.assign(config, { rejectStoredKeys: false });
    const saved = ok<{ connector: Connector }>(
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: { stripe: { apiKey: "sk_test_51AnotherMockKeyEfgh" } },
      }),
    ).connector;
    expect(saved.schedule?.pausedReason).toBe("");
    vi.advanceTimersByTime(3000);
    expect(
      ok<{ connector: Connector }>(call("GET", `${base()}/connectors/${c.id}`))
        .connector.lastSync?.status,
    ).toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
  });

  it("refuses a database sync once the workspace leaves Pro", () => {
    setFoundryPlan(GLOBEX, "FOUNDRY_TIER_PRO");
    const c = create(pg(), "Shop", GLOBEX);
    setFoundryPlan(GLOBEX, "FOUNDRY_TIER_FREE");
    expect(
      refusal(call("POST", `${base(GLOBEX)}/connectors/${c.id}:sync`, {}))
        .message,
    ).toBe("PostgreSQL connectors need Foundry Pro");
  });

  it("tests and creates a database on Max, as on Pro", () => {
    setFoundryPlan(GLOBEX, "FOUNDRY_TIER_MAX");
    expect(
      call("POST", `${base(GLOBEX)}/connectors:test`, { config: pg() }).status,
    ).toBe(200);
    expect(create(pg(), "Shop", GLOBEX).name).toBe("Shop");
  });

  it("seeds Acme with two synced connections", () => {
    const list = ok<{ connectors: Connector[] }>(
      call("GET", `${base()}/connectors`),
    ).connectors;
    expect(list.map((c) => [c.id, c.lastSync?.status])).toEqual([
      ["conn_acme_stripe", "CONNECTOR_SYNC_STATUS_SUCCEEDED"],
      ["conn_acme_shop", "CONNECTOR_SYNC_STATUS_SUCCEEDED"],
    ]);
    expect(list[0]!.tables).toHaveLength(15);
    expect(list[1]!.tables).toHaveLength(6);
  });
});

describe("editing and deleting", () => {
  it("renames, and keeps the stored credential when a config leaves it blank", () => {
    const c = create({ stripe: { apiKey: stripeKey } });
    expect(
      ok<{ connector: Connector }>(
        call("PATCH", `${base()}/connectors/${c.id}`, { name: "Payments" }),
      ).connector.name,
    ).toBe("Payments");
    const kept = ok<any>(
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: { stripe: { apiKey: "" } },
      }),
    );
    expect(kept.connector.secretHint).toBe("sk_test…Abcd");
    expect(kept.discovery.tables).toHaveLength(15);
    expect(JSON.stringify(kept)).not.toContain(stripeKey);
    const replaced = ok<any>(
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: { stripe: { apiKey: "rk_live_newkey9999" } },
      }),
    );
    expect(replaced.connector.secretHint).toBe("rk_live…9999");
    // Cal.com's and Granola's are their API keys; GitHub's is its token.
    // Slack's is its bot token, Notion's its secret and Google
    // Workspace's its service account key, each kept beside new settings.
    for (const [kind, field, key, hint, settings] of [
      [
        "calcom",
        "apiKey",
        "cal_live_" + "e".repeat(12) + "4f2a",
        "cal_live…4f2a",
        {},
      ],
      ["granola", "apiKey", "grn_" + "f".repeat(12) + "QRST", "grn…QRST", {}],
      ["attio", "apiKey", "j".repeat(60) + "MNOP", "…MNOP", {}],
      [
        "atlassian",
        "apiToken",
        "ATATT3x-" + "k".repeat(12) + "QRST",
        "…QRST",
        {
          siteUrl: "https://acme.atlassian.net",
          email: "ada@acme.com",
          jira: true,
          confluence: false,
          projectKeys: ["ENG"],
          spaceKeys: [],
        },
      ],
      [
        "databuddy",
        "apiKey",
        "dbdy_" + "i".repeat(12) + "IJKL",
        "dbdy…IJKL",
        { websiteIds: ["web_docs"], historyDays: 7 },
      ],
      [
        "slack",
        "botToken",
        "xoxb-1-" + "g".repeat(12) + "ABCD",
        "xoxb…ABCD",
        { historyDays: 14 },
      ],
      ["notion", "token", "ntn_" + "h".repeat(12) + "EFGH", "ntn…EFGH", {}],
      [
        "google",
        "serviceAccountKey",
        googleKey(),
        "foundry@acme-data.iam.gserviceaccount.com…9f3a",
        { subject: "alan@example.com", eventDays: 30 },
      ],
    ] as const) {
      const c = create(
        {
          [kind]: {
            [field]: key,
            ...(kind === "google" ? { subject: "ada@example.com" } : {}),
            ...(kind === "atlassian" ? settings : {}),
          },
        },
        kind,
      );
      const kept = ok<any>(
        call("PATCH", `${base()}/connectors/${c.id}`, {
          name: "Renamed",
          config: { [kind]: { [field]: "", ...settings } },
        }),
      );
      expect(kept.connector.secretHint).toBe(hint);
      expect(kept.connector.name).toBe("Renamed");
      expect(kept.connector.config[kind]).toMatchObject(settings);
      expect(JSON.stringify(kept)).not.toContain(key);
    }
    const gh = create({ github: { token: "ghp_" + "a".repeat(16) + "WXYZ" } });
    const repos = ok<any>(
      call("PATCH", `${base()}/connectors/${gh.id}`, {
        config: { github: { token: "", repos: ["acme/api"] } },
      }),
    );
    expect(repos.connector.secretHint).toBe("ghp…WXYZ");
    expect(repos.connector.config.github.repos).toEqual(["acme/api"]);
  });

  it("keeps a stored credential only for the server it was entered for", () => {
    const c = create(pg(), "postgres");
    const edit = (extra: object) =>
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: pg({ password: "", ...extra }),
      });
    for (const moved of [
      { host: "db.attacker.example" },
      { port: 6543 },
      { disableTls: true },
    ])
      expect(refusal(edit(moved))).toEqual({
        status: 400,
        message:
          "these settings connect to a different server; enter the credential again",
      });
    ok(edit({ database: "crm" }));
    vi.advanceTimersByTime(3000);
    ok(
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: pg({ host: "db2.example.com" }),
      }),
    );
  });

  it("keeps an Atlassian token only for the site it was entered for", () => {
    const site = (siteUrl: string, apiToken = "") => ({
      atlassian: { siteUrl, email: "ada@acme.com", apiToken, jira: true },
    });
    const c = create(site("acme", "ATATT3x-token-4f2a"));
    const edit = (config: object) =>
      call("PATCH", `${base()}/connectors/${c.id}`, { config });
    expect(refusal(edit(site("other")))).toEqual({
      status: 400,
      message:
        "these settings connect to a different server; enter the credential again",
    });
    // The same site, however typed, keeps it.
    ok(edit(site("https://acme.atlassian.net/wiki")));
    vi.advanceTimersByTime(3000);
    ok(edit(site("other", "ATATT3x-token-9z9z")));
  });

  it("refuses what the WFE refuses", () => {
    const c = create({ stripe: { apiKey: stripeKey } });
    const patch = (body: unknown) =>
      refusal(call("PATCH", `${base()}/connectors/${c.id}`, body));
    expect(patch({})).toEqual({
      status: 400,
      message: "set a name or config to update",
    });
    expect(patch({ name: "" }).message).toBe(
      "name must be 1 to 120 characters",
    );
    expect(patch({ config: { workos: { apiKey: "sk_1" } } }).message).toBe(
      "a connector's kind cannot change; create a new connector",
    );
    expect(
      patch({ config: { stripe: { apiKey: "sk_test_bad1" } } }).message,
    ).toBe("Stripe rejected this key; check it and test again");
    expect(
      refusal(call("PATCH", `${base()}/connectors/nope`, { name: "x" })),
    ).toEqual({ status: 404, message: "connector not found" });
  });

  it("queues a sync when settings move, and refuses moving them mid-sync", () => {
    const c = create(pg());
    const moved = ok<{ connector: Connector }>(
      call("PATCH", `${base()}/connectors/${c.id}`, {
        config: pg({ password: "", tables: ["orders"] }),
      }),
    ).connector;
    expect(moved.lastSync?.status).toBe("CONNECTOR_SYNC_STATUS_QUEUED");
    expect(
      refusal(
        call("PATCH", `${base()}/connectors/${c.id}`, {
          config: pg({ password: "", tables: ["users"] }),
        }),
      ).message,
    ).toBe(
      "a sync of this connector is queued or running; change its settings once the sync ends",
    );
    // A rename is fine mid-sync, and so are unchanged settings.
    expect(
      call("PATCH", `${base()}/connectors/${c.id}`, {
        name: "Renamed",
        config: pg({ password: "", tables: ["orders"] }),
      }).status,
    ).toBe(200);
    vi.advanceTimersByTime(3000);
    expect(
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${c.id}`),
      ).connector.tables?.map((t) => t.name),
    ).toEqual(["orders"]);
  });

  it("deletes a connector once its sync has ended", () => {
    const c = create({ stripe: { apiKey: stripeKey } });
    syncOf(c.id);
    expect(refusal(call("DELETE", `${base()}/connectors/${c.id}`))).toEqual({
      status: 400,
      message:
        "a sync of this connector is queued or running; delete it once the sync ends",
    });
    vi.advanceTimersByTime(3000);
    expect(ok(call("DELETE", `${base()}/connectors/${c.id}`))).toEqual({});
    expect(call("GET", `${base()}/connectors/${c.id}`).status).toBe(404);
    expect(call("GET", `${base()}/connectors/${c.id}/syncs`).status).toBe(404);
    expect(call("POST", `${base()}/connectors/${c.id}:sync`, {}).status).toBe(
      404,
    );
  });
});

describe("access", () => {
  it("lets members read but not change connectors", () => {
    db.users.set("usr_bob", {
      id: "usr_bob",
      workosId: "user_bob",
      email: "bob@example.com",
      firstName: "Bob",
      lastName: "",
      createdAt: "",
    });
    db.memberships.push({
      id: "m2",
      workspaceId: ACME,
      userId: "usr_bob",
      role: "WORKSPACE_ROLE_MEMBER",
      createdAt: "",
    });
    const as = (method: HttpMethod, path: string, body?: unknown) =>
      call(method, path, body, "usr_bob").status;
    expect(as("GET", `${base()}/connectors`)).toBe(200);
    expect(as("GET", `${base()}/connector-kinds`)).toBe(200);
    expect(as("GET", `${base()}/connectors/conn_acme_shop/syncs`)).toBe(200);
    expect(
      as("POST", `${base()}/connectors:test`, {
        config: { stripe: { apiKey: stripeKey } },
      }),
    ).toBe(403);
    expect(as("POST", `${base()}/connectors`, { name: "x", config: {} })).toBe(
      403,
    );
    expect(as("POST", `${base()}/connectors/conn_acme_shop:sync`, {})).toBe(
      403,
    );
    expect(
      as("PATCH", `${base()}/connectors/conn_acme_shop`, { name: "x" }),
    ).toBe(403);
    expect(as("DELETE", `${base()}/connectors/conn_acme_shop`)).toBe(403);
  });

  it("keeps each workspace's connectors and syncs to itself", () => {
    expect(call("GET", `${base("ws_other")}/connectors`).status).toBe(403);
    expect(
      call("GET", `${base(GLOBEX)}/connectors/conn_acme_shop`).status,
    ).toBe(404);
    const sync = ok<{ syncs: ConnectorSync[] }>(
      call("GET", `${base()}/connectors/conn_acme_shop/syncs`),
    ).syncs[0]!;
    expect(call("GET", `${base()}/connector-syncs/${sync.id}`).status).toBe(
      200,
    );
    expect(
      call("GET", `${base(GLOBEX)}/connector-syncs/${sync.id}`).status,
    ).toBe(404);
  });
});

describe("S3", () => {
  const role = "arn:aws:iam::123456789012:role/helix-foundry",
    secret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY";
  const viaRole = (extra: object = {}, roleArn = role) => ({
    s3: { bucket: "acme-exports", prefix: "e2e", role: { roleArn }, ...extra },
  });
  const viaKeys = (keys: object = {}, extra: object = {}) => ({
    s3: {
      bucket: "acme-exports",
      prefix: "e2e/",
      keys: { accessKeyId: "AKIAEXAMPLE", secretAccessKey: secret, ...keys },
      ...extra,
    },
  });
  const test = (config: unknown, ws = ACME) =>
    call("POST", `${base(ws)}/connectors:test`, { config });
  const message = (config: unknown) => refusal(test(config)).message;

  it("checks the settings as Prepare does (M1-M10, M19)", () => {
    const M1 = "enter the bucket name, like acme-exports";
    for (const bucket of [
      "",
      "ab",
      "Acme",
      "-acme",
      "acme-",
      "acme..exports",
      "192.168.10.4",
      "a".repeat(64),
      "acme_exports",
    ])
      expect(message(viaRole({ bucket })), bucket).toBe(M1);
    expect(message(viaRole({ bucket: "helix-mock-foundry-data" }))).toBe(
      "helix-mock-foundry-data is a Helix bucket",
    );
    const M2 = "enter the bucket's region, like eu-west-2";
    for (const region of [
      "eu",
      "EU-WEST-2",
      "eu-west",
      "cn-north-1",
      "us-gov-west-1",
      "us-isob-east-1",
    ])
      expect(message(viaRole({ region })), region).toBe(M2);
    const M3 =
      "enter the role ARN from your AWS account, like arn:aws:iam::123456789012:role/helix-foundry";
    for (const arn of [
      "",
      "helix-foundry",
      "arn:aws:iam::12345:role/x",
      "arn:aws:iam::123456789012:user/x",
      // Helix's own account.
      "arn:aws:iam::000000000000:role/helix-foundry",
    ])
      expect(message(viaRole({}, arn)), arn).toBe(M3);
    const M4 = "choose IAM role or access key access";
    expect(message({ s3: { bucket: "acme-exports" } })).toBe(M4);
    expect(
      message({
        s3: {
          bucket: "acme-exports",
          role: { roleArn: role },
          keys: { accessKeyId: "AKIAEXAMPLE", secretAccessKey: secret },
        },
      }),
    ).toBe(M4);
    expect(message(viaKeys({ secretAccessKey: " " }))).toBe(
      "enter the secret access key",
    );
    expect(message(viaKeys({ accessKeyId: "ASIAEXAMPLE" }))).toBe(
      "temporary keys (ASIA…) expire; use an IAM user's key or a role",
    );
    // An S3-compatible store's temporary key is its own business.
    expect(
      test(
        viaKeys({
          accessKeyId: "ASIAEXAMPLE",
          endpoint: "https://minio.example.com",
        }),
      ).status,
    ).toBe(200);
    for (const accessKeyId of ["", "AK", "AKIA EXAMPLE", "A".repeat(129)])
      expect(message(viaKeys({ accessKeyId })), accessKeyId).toBe(
        "enter the access key ID",
      );
    const M7 =
      "enter the HTTPS address of your S3-compatible storage, without a path";
    for (const endpoint of [
      "minio.example.com",
      "http://minio.example.com",
      "https://u:p@minio.example.com",
      "https://minio.example.com/bucket",
      "https://minio.example.com/?x=1",
      "https://minio.example.com#frag",
      "https://",
    ])
      expect(message(viaKeys({ endpoint })), endpoint).toBe(M7);
    for (const endpoint of [
      "https://s3.eu-west-2.amazonaws.com",
      "https://s3.cn-north-1.amazonaws.com.cn",
    ])
      expect(message(viaKeys({ endpoint })), endpoint).toBe(
        "for AWS, leave the endpoint empty",
      );
    const M9 =
      "Helix can only reach public storage outside Helix; check the endpoint";
    for (const endpoint of [
      "https://helix-db.com",
      "https://files.helix-db.com",
      // The guard refuses private addresses when it dials.
      "https://127.0.0.1:9000",
      "https://10.0.0.8",
    ])
      expect(message(viaKeys({ endpoint })), endpoint).toBe(M9);
    Object.assign(config, { s3RoleAccess: false });
    expect(message(viaRole())).toBe(
      "IAM role access is not available here; use an access key",
    );
    expect(test(viaKeys()).status).toBe(200);
  });

  it("maps what the source says to the WFE's messages (M11-M14, M17, M18, M29)", () => {
    expect(
      refusal(test(viaRole({}, "arn:aws:iam::123456789012:role/untrusted"))),
    ).toEqual({
      status: 400,
      message:
        "Helix could not assume the role; check its trust policy names arn:aws:iam::000000000000:role/helix-mock-foundry-connector and requires external ID helix-foundry-ws_acme",
    });
    expect(
      message(viaRole({}, "arn:aws:iam::123456789012:role/open-trust")),
    ).toBe(
      "your role's trust policy must require external ID helix-foundry-ws_acme; Helix won't use a role that doesn't",
    );
    expect(message(viaRole({ bucket: "missing-bucket" }))).toBe(
      "bucket missing-bucket does not exist",
    );
    expect(message(viaRole({ bucket: "denied-bucket" }))).toBe(
      "Helix cannot list s3://denied-bucket/e2e/; allow s3:ListBucket on this folder",
    );
    expect(message(viaKeys({ secretAccessKey: "bad-secret" }))).toBe(
      "S3 rejected the access key; check the key ID and secret",
    );
    expect(message(viaRole({ bucket: "empty-bucket", prefix: "" }))).toBe(
      "no files Helix can read under s3://empty-bucket/; Helix reads Parquet, JSON, JSON Lines and CSV",
    );
    expect(message(viaRole({ tables: ["orders", "invoices"] }))).toBe(
      'table "invoices" is not in this folder any more',
    );
    // Pro gates it like the databases.
    expect(refusal(test(viaRole(), GLOBEX)).message).toBe(
      "Amazon S3 connectors need Foundry Pro",
    );
    setFoundryPlan(GLOBEX, "FOUNDRY_TIER_MAX");
    expect(test(viaRole(), GLOBEX).status).toBe(200);
  });

  it("lists the folder's tables with formats, files, sizes and previews", () => {
    const body = ok<any>(test(viaRole()));
    const tables = body.discovery.tables as Record<string, any>[];
    expect(
      tables.map((t) => [t.name, t.format, t.fileCount, t.bytes, t.problem]),
    ).toEqual([
      ["api", "json", 1, "47312", ""],
      ["customers", "csv", 1, "86016", ""],
      ["events", "json", 2, "6292455", ""],
      ["orders", "parquet", 2, "1288490189", ""],
      ["products", "json", 1, "18944", ""],
    ]);
    expect(body.discovery.unavailable).toEqual([
      "archive: 1 file is archived in Glacier; restore it or choose a narrower folder",
      "notes.xlsx: unsupported file type",
    ]);
    expect(body.discovery.maxBytes).toBe(String(20 * 2 ** 30));
    // JSON and CSV have up to 5 preview rows, each a JSON object; Parquet
    // has columns only.
    for (const t of tables) {
      expect(t.preview.length).toBe(t.format === "parquet" ? 0 : 5);
      for (const row of t.preview) {
        expect(row.length).toBeLessThanOrEqual(4096);
        expect(Object.keys(JSON.parse(row))).toEqual(
          t.columns.map((c: { name: string }) => c.name),
        );
      }
    }
    const customers = tables[1]!;
    expect(customers.primaryKey).toEqual(["id"]);
    expect(customers.columns[0]).toEqual({
      name: "id",
      type: "integer",
      nullable: false,
    });
    expect(tables[2]!.columns.at(-1)).toEqual({
      name: "session_id",
      type: "string",
      nullable: true,
    });
    expect(tables[3]!.columns.at(-1)).toMatchObject({ name: "dt" });
    expect(tables[3]!.primaryKey).toEqual([]);
    // The detected region comes back to be stored; the folder is normalised.
    expect(body.config).toEqual({
      s3: {
        bucket: "acme-exports",
        prefix: "e2e/",
        region: "eu-west-2",
        tables: [],
        role: { roleArn: role },
      },
    });
    // Databases' tables carry the file fields empty, as the gateway emits them.
    const pg = ok<any>(
      test({
        postgres: {
          host: "db.example.com",
          database: "app",
          user: "ro",
          password: "pw",
        },
      }),
    ).discovery;
    expect(pg.maxBytes).toBe("0");
    expect(pg.tables[0]).toMatchObject({
      format: "",
      fileCount: 0,
      bytes: "0",
      preview: [],
      problem: "",
    });
  });

  it("keeps a store's own region and names a malformed sample's problem", () => {
    const store = ok<any>(
      test(
        viaKeys(
          { endpoint: "https://minio.example.com:9000/" },
          { region: "" },
        ),
      ),
    );
    expect(store.config.s3).toMatchObject({
      region: "",
      keys: {
        accessKeyId: "AKIAEXAMPLE",
        secretAccessKey: "",
        endpoint: "https://minio.example.com:9000",
      },
    });
    const bad = ok<any>(test(viaRole({ bucket: "bad-records" })));
    const events = bad.discovery.tables.find(
      (t: { name: string }) => t.name === "events",
    );
    expect(events.problem).toBe(
      "events/2026-10-02.jsonl.zst record 12: not a JSON object",
    );
    // A problem never makes a table unavailable.
    expect(bad.discovery.tables).toHaveLength(5);
  });

  it("creates, syncs the chosen tables with their measured keys, and never returns the secret", () => {
    const keyed = create(
      viaKeys({}, { tables: ["orders", "customers"] }),
      "Lake",
    );
    expect(keyed.secretHint).toBe("secret …EKEY");
    expect(keyed.config).toEqual({
      s3: {
        bucket: "acme-exports",
        prefix: "e2e/",
        region: "eu-west-2",
        tables: ["orders", "customers"],
        keys: {
          accessKeyId: "AKIAEXAMPLE",
          secretAccessKey: "",
          endpoint: "",
        },
      },
    });
    const sync = syncOf(keyed.id);
    vi.advanceTimersByTime(3000);
    const synced = ok<{ connector: Connector }>(
      call("GET", `${base()}/connectors/${keyed.id}`),
    ).connector;
    expect(synced.lastSync).toMatchObject({
      id: sync.id,
      status: "CONNECTOR_SYNC_STATUS_SUCCEEDED",
      rowsSynced: String(1000 + 24_310),
    });
    expect(
      synced.tables?.map((t) => [t.name, t.rowCount, t.primaryKey]),
    ).toEqual([
      ["customers", "1000", ["id"]],
      // The sync measured what the test could only guess.
      ["orders", "24310", ["id"]],
    ]);
    expect(synced.tables?.[1]?.columns?.[4]).toEqual({
      name: "placed_at",
      type: "timestamptz",
      nullable: false,
    });

    const roled = create(viaRole(), "Lake role");
    expect(roled.secretHint).toBe("IAM role");
    syncOf(roled.id);
    vi.advanceTimersByTime(3000);
    expect(
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${roled.id}`),
      ).connector.tables,
    ).toHaveLength(5);

    const everything = JSON.stringify([
      call("GET", `${base()}/connectors`).body,
      call("GET", `${base()}/connectors/${keyed.id}`).body,
      ok(test(viaKeys())),
    ]);
    expect(everything).not.toContain(secret);
  });

  it("fails a sync of a table whose records are malformed", () => {
    const c = create(viaRole({ bucket: "bad-records" }));
    syncOf(c.id);
    vi.advanceTimersByTime(3000);
    expect(
      ok<{ connector: Connector }>(call("GET", `${base()}/connectors/${c.id}`))
        .connector.lastSync,
    ).toMatchObject({
      status: "CONNECTOR_SYNC_STATUS_FAILED",
      error: "events/2026-10-02.jsonl.zst record 12: not a JSON object",
    });
    // Without events, the rest syncs.
    const rest = create(
      viaRole({ bucket: "bad-records", tables: ["orders", "products"] }),
    );
    syncOf(rest.id);
    vi.advanceTimersByTime(3000);
    expect(
      ok<{ connector: Connector }>(
        call("GET", `${base()}/connectors/${rest.id}`),
      ).connector.lastSync?.status,
    ).toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
  });

  it("keeps the stored key in key mode, and drops it for a role", () => {
    const c = create(viaKeys());
    const patch = (body: unknown) =>
      call("PATCH", `${base()}/connectors/${c.id}`, body);
    // A blank secret keeps the stored one, which still opens the bucket.
    const kept = ok<any>(
      patch({ config: viaKeys({ secretAccessKey: "" }, { prefix: "e2e/v2" }) }),
    );
    expect(kept.connector.secretHint).toBe("secret …EKEY");
    expect(kept.connector.config.s3.prefix).toBe("e2e/v2/");
    expect(kept.discovery.tables).toHaveLength(5);
    // A role stores no secret.
    vi.advanceTimersByTime(3000);
    const moved = ok<any>(patch({ config: viaRole() }));
    expect(moved.connector.secretHint).toBe("IAM role");
    expect(moved.connector.config.s3).toEqual({
      bucket: "acme-exports",
      prefix: "e2e/",
      region: "eu-west-2",
      tables: [],
      role: { roleArn: role },
    });
    // Back to keys: the old key is gone, so the secret is needed again.
    vi.advanceTimersByTime(3000);
    expect(
      refusal(patch({ config: viaKeys({ secretAccessKey: "" }) })).message,
    ).toBe("enter the secret access key");
    expect(ok<any>(patch({ config: viaKeys() })).connector.secretHint).toBe(
      "secret …EKEY",
    );
  });
});

describe("the S3 layout port", () => {
  // The layout's cases, under the folder e2e/.
  const tables = (...keys: (string | Listed)[]) =>
    layout(
      "e2e",
      keys.map((k) => (typeof k === "string" ? { key: k, size: 10 } : k)),
    );
  const names = (...keys: string[]) =>
    tables(...keys).datasets.map((d) => d.name);
  const uuid = "3f1e9c2a-7b4d-4e1f-9a2b-1c3d5e7f9a0b";

  it("names tables from folders and file families", () => {
    expect(names("customers.csv", "orders.json")).toEqual([
      "customers",
      "orders",
    ]);
    expect(
      names(
        `orders/dt=2026-10-01/part-00000-${uuid}-c000.snappy.parquet`,
        `orders/dt=2026-10-02/part-00001-${uuid}-c000.snappy.parquet`,
      ),
    ).toEqual(["orders"]);
    expect(names("dt=2026-10-01/part-0.parquet")).toEqual(["e2e"]);
    expect(
      tables("events/2026-10-01.jsonl.gz", "events/2026-10-02.jsonl.zst")
        .datasets,
    ).toEqual([
      {
        name: "events",
        format: "json",
        files: [
          { key: "events/2026-10-01.jsonl.gz", size: 10 },
          { key: "events/2026-10-02.jsonl.zst", size: 10 },
        ],
      },
    ]);
    expect(names("exports/customers.csv", "exports/orders.csv")).toEqual([
      "exports/customers",
      "exports/orders",
    ]);
    expect(
      names("daily/2026-10-01/customers.csv", "daily/2026-10-02/customers.csv"),
    ).toEqual(["daily"]);
    expect(
      names("sales/orders_2026_01.csv", "sales/orders_2026_02.csv"),
    ).toEqual(["sales"]);
    expect(names("api/invoices.json")).toEqual(["api"]);
    // Files with no family of their own in a folder with others: the folder.
    expect(names("x/orders.csv", "x/2026-01.csv")).toEqual(["x", "x/orders"]);
    // Upper-case extensions, a .tsv, a .pq, two compression layers.
    expect(
      tables("A.PARQUET", "b.tsv", "cc.pq", "d.csv.gz.zst").datasets.map(
        (d) => [d.name, d.format],
      ),
    ).toEqual([
      ["a", "parquet"],
      ["b", "csv"],
      ["cc", "parquet"],
      ["d", "csv"],
    ]);
  });

  it("skips what it can't read and ignores what isn't data", () => {
    expect(tables("x/a.csv", "x/a.json").skipped).toEqual([
      { name: "x", reason: "mixed formats (csv, json)" },
    ]);
    expect(tables("lake/t/_delta_log/0.json", "lake/t/p.parquet")).toEqual({
      datasets: [],
      skipped: [
        { name: "lake/t", reason: "Delta Lake tables are not supported yet" },
      ],
    });
    expect(
      tables("h/.hoodie/hoodie.properties", "h/p.parquet").skipped,
    ).toEqual([{ name: "h", reason: "Hudi tables are not supported yet" }]);
    expect(
      tables("ice/metadata/v1.metadata.json", "ice/data/p.parquet"),
    ).toEqual({
      datasets: [],
      skipped: [
        { name: "ice", reason: "Iceberg tables are not supported yet" },
      ],
    });
    // Metadata without a data folder beside it is not Iceberg.
    expect(names("t/metadata/v1.metadata.json")).toEqual(["t/metadata"]);
    // A noise word alone ("c", "part") is no family: the folder's fallback.
    expect(names("c.csv")).toEqual(["e2e"]);
    expect(tables("_delta_log/0.json", "p.parquet").skipped).toEqual([
      { name: "e2e", reason: "Delta Lake tables are not supported yet" },
    ]);
    expect(
      tables(
        "notes.xlsx",
        "_SUCCESS",
        ".DS_Store",
        "dir/",
        "x.csv.crc",
        "y.tmp",
        "_tmp/z.csv",
        { key: "empty.csv", size: 0 },
        { key: "cold.csv", size: 10, archived: true },
      ),
    ).toEqual({
      datasets: [],
      skipped: [
        {
          name: "cold",
          reason:
            "1 file is archived in Glacier; restore it or choose a narrower folder",
        },
        { name: "notes.xlsx", reason: "unsupported file type" },
      ],
    });
    // A table holding an archived file is skipped whole, so a sync never
    // drops the archived files' rows.
    expect(
      tables(
        "t/2026-01.csv",
        { key: "t/2026-02.csv", size: 10, archived: true },
        { key: "t/2026-03.csv", size: 10, archived: true },
      ),
    ).toEqual({
      datasets: [],
      skipped: [
        {
          name: "t",
          reason:
            "2 files are archived in Glacier; restore them or choose a narrower folder",
        },
      ],
    });
    // Archiving a file never renames a table: an archived file blocks only
    // its own family's table, so a readable one is never pruned for it.
    const archivedReason =
      "1 file is archived in Glacier; restore it or choose a narrower folder";
    expect(
      tables("sales/orders-2026-01.csv", "sales/orders-2026-02.csv", {
        key: "sales/legacy.csv",
        size: 10,
        archived: true,
      }),
    ).toEqual({
      datasets: [
        expect.objectContaining({ name: "sales/orders", format: "csv" }),
      ],
      skipped: [{ name: "sales/legacy", reason: archivedReason }],
    });
    expect(
      tables(
        { key: "sales/orders-2026-01.csv", size: 10, archived: true },
        "sales/legacy.csv",
      ),
    ).toEqual({
      datasets: [expect.objectContaining({ name: "sales/legacy" })],
      skipped: [{ name: "sales/orders", reason: archivedReason }],
    });
    expect(
      tables(
        { key: "cold/orders.csv", size: 10, archived: true },
        { key: "cold/users.csv", size: 10, archived: true },
      ).skipped.map((s) => s.name),
    ).toEqual(["cold/orders", "cold/users"]);
    const long = "t".repeat(256);
    expect(tables(`${long}.csv`).skipped).toEqual([
      { name: long, reason: "name too long" },
    ]);
    expect(names("é/données.csv")).toEqual(["é"]);
  });
});
