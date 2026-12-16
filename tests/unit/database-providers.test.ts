import { beforeEach, describe, expect, it } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { MockReply } from "../../mock/http";
import { dataRoutes } from "../../mock/routes/data";
import { db, resetState } from "../../mock/state";
import {
  DATABASE_PROVIDERS,
  connectorProvider,
  detectProvider,
  emptyForm,
  isDatabaseProvider,
  providerEngines,
  providerHints,
  providerPlaceholders,
  rdsBundleUrl,
  suggestedName,
  type ConnectionForm,
  type DatabaseKind,
  type DatabaseProvider,
} from "@/web/areas/data/model";

// Hosted PostgreSQL and MySQL services (Supabase, Neon, Amazon RDS and
// Aurora, Google Cloud SQL, Azure Database): no kind of their own, but the
// postgres and mysql forms with each one's guide, chosen by the host typed
// (or the picker's card), and the hints under the fields that say what the
// host's service would refuse in words a failed test can't.

type DbForm = Extract<ConnectionForm, { kind: DatabaseKind }>;
const pg = (patch: Partial<DbForm>) =>
  ({ ...emptyForm("postgres"), ...patch }) as ConnectionForm;
const my = (patch: Partial<DbForm>) =>
  ({ ...emptyForm("mysql"), ...patch }) as ConnectionForm;
const CA = "-----BEGIN CERTIFICATE-----\nMIIDmock\n-----END CERTIFICATE-----\n";

describe("detectProvider", () => {
  it.each<[string, DatabaseProvider | undefined]>([
    ["db.abcdefghijklmnopqrst.supabase.co", "supabase"],
    ["aws-0-eu-west-2.pooler.supabase.com", "supabase"],
    ["AWS-1-US-EAST-1.POOLER.SUPABASE.COM.", "supabase"],
    ["ep-cool-darkness-123456.us-east-2.aws.neon.tech", "neon"],
    ["ep-cool-darkness-123456-pooler.us-east-2.aws.neon.tech", "neon"],
    ["app.c7tj4example.us-east-1.rds.amazonaws.com", "rds"],
    ["app.cluster-ro-c7tj4example.us-east-1.rds.amazonaws.com", "rds"],
    ["app.c7tj4example.cn-north-1.rds.amazonaws.com.cn", "rds"],
    ["abc123.proj.us-central1.sql.goog", "cloudsql"],
    ["app.postgres.database.azure.com", "azure"],
    ["app.mysql.database.azure.com", "azure"],
    ["app.postgres.database.usgovcloudapi.net", "azure"],
    ["app.mysql.database.chinacloudapi.cn", "azure"],
    ["abcdefghij-useast1-1.horizon.psdb.cloud", "planetscale"],
    ["aws.connect.psdb.cloud", "planetscale"],
    ["psdb.cloud.example.com", undefined],
    // Anything else, IP addresses among them, is no service's.
    ["34.120.1.9", undefined],
    ["db.example.com", undefined],
    ["supabase.co.example.com", undefined],
    ["neon.tech", undefined],
    ["app.database.windows.net", undefined],
    [" ", undefined],
  ])("%s is %s", (host, provider) => {
    expect(detectProvider(host)).toBe(provider);
  });

  it("names every provider's table entry", () => {
    for (const p of Object.keys(DATABASE_PROVIDERS)) {
      expect(isDatabaseProvider(p)).toBe(true);
      expect(DATABASE_PROVIDERS[p as DatabaseProvider].kinds.length).toBe(
        p === "supabase" || p === "neon" ? 1 : 2,
      );
    }
    expect(isDatabaseProvider("postgres")).toBe(false);
    expect(isDatabaseProvider("toString")).toBe(false);
  });
});

describe("connectorProvider", () => {
  it("reads a PostgreSQL or MySQL connection's host", () => {
    expect(
      connectorProvider({
        kind: "postgres",
        config: { postgres: { host: "ep-x.us-east-2.aws.neon.tech" } },
      }),
    ).toBe("neon");
    expect(
      connectorProvider({
        kind: "mysql",
        config: { mysql: { host: "shop.mysql.database.azure.com" } },
      }),
    ).toBe("azure");
  });

  it("is none for another kind, no host, or a service that doesn't run the engine", () => {
    expect(connectorProvider({ kind: "stripe", config: { stripe: {} } })).toBe(
      undefined,
    );
    expect(connectorProvider({ kind: "postgres", config: undefined })).toBe(
      undefined,
    );
    expect(
      connectorProvider({ kind: "postgres", config: { postgres: {} } }),
    ).toBe(undefined);
    // Supabase runs PostgreSQL only.
    expect(
      connectorProvider({
        kind: "mysql",
        config: { mysql: { host: "db.abc.supabase.co" } },
      }),
    ).toBe(undefined);
  });
});

describe("rdsBundleUrl", () => {
  it("names the host's region's bundle", () => {
    expect(rdsBundleUrl("app.c7tj4example.eu-west-2.rds.amazonaws.com")).toBe(
      "https://truststore.pki.rds.amazonaws.com/eu-west-2/eu-west-2-bundle.pem",
    );
    expect(
      rdsBundleUrl(
        "app.cluster-ro-c7tj4example.ap-southeast-4.rds.amazonaws.com",
      ),
    ).toBe(
      "https://truststore.pki.rds.amazonaws.com/ap-southeast-4/ap-southeast-4-bundle.pem",
    );
  });

  it("names GovCloud's from its own trust store", () => {
    expect(rdsBundleUrl("app.abc.us-gov-west-1.rds.amazonaws.com")).toBe(
      "https://truststore.pki.us-gov-west-1.rds.amazonaws.com/us-gov-west-1/us-gov-west-1-bundle.pem",
    );
  });

  it("falls back to the global bundle", () => {
    const global =
      "https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem";
    expect(rdsBundleUrl("")).toBe(global);
    expect(rdsBundleUrl("db.example.com")).toBe(global);
  });
});

describe("providerHints", () => {
  it("says nothing without a service, or on a form that isn't a database", () => {
    expect(providerHints(pg({ host: "db.example.com" }), undefined)).toEqual(
      [],
    );
    expect(providerHints(emptyForm("stripe"), "supabase")).toEqual([]);
  });

  it("asks for the engine the service runs", () => {
    expect(
      providerHints(my({ host: "db.abc.supabase.co" }), "supabase"),
    ).toEqual([
      "This is Supabase, which runs PostgreSQL: connect it as PostgreSQL.",
    ]);
    expect(
      providerHints(pg({ host: "shop.mysql.database.azure.com" }), "azure"),
    ).toEqual([
      "This is an Azure Database for MySQL server: connect it as MySQL.",
    ]);
    expect(
      providerHints(my({ host: "shop.postgres.database.azure.com" }), "azure"),
    ).toEqual([
      "This is an Azure Database for PostgreSQL server: connect it as PostgreSQL.",
    ]);
    // A host that doesn't say its engine leaves either.
    expect(providerHints(my({ host: "" }), "azure")).toEqual([]);
    expect(providerHints(my({ host: "", ca: CA }), "rds")).toEqual([]);
  });

  it("warns of Supabase's direct host, its pooler's username and transaction port, and its CA", () => {
    const direct = providerHints(
      pg({
        host: "db.abcdefghijklmnopqrst.supabase.co",
        user: "foundry_readonly.abcdefghijklmnopqrst",
      }),
      "supabase",
    );
    expect(direct).toHaveLength(3);
    expect(direct[0]).toMatch(/IPv6 only/);
    expect(direct[1]).toBe(
      "The direct host takes the role alone: foundry_readonly, without .abcdefghijklmnopqrst.",
    );
    expect(direct[2]).toMatch(
      /^Supabase signs its certificates with its own CA/,
    );

    const pooler = providerHints(
      pg({
        host: "aws-0-us-east-1.pooler.supabase.com",
        port: "6543",
        user: "foundry_readonly",
        ca: CA,
      }),
      "supabase",
    );
    expect(pooler).toEqual([
      "Port 6543 is Supabase’s transaction pooler, which doesn’t keep the prepared statements a sync reads with: use port 5432, the session pooler.",
      "On Supabase’s pooler the username is the role, a dot and the project ref: foundry_readonly.<project-ref>. Without it the pooler answers “Tenant or user not found”.",
    ]);

    // The session pooler, its username and CA right: nothing to say.
    expect(
      providerHints(
        pg({
          host: "aws-0-us-east-1.pooler.supabase.com",
          port: "5432",
          user: "foundry_readonly.abcdefghijklmnopqrst",
          ca: CA,
        }),
        "supabase",
      ),
    ).toEqual([]);
    // Before a host is typed, the guide says it all.
    expect(providerHints(pg({ database: "postgres" }), "supabase")).toEqual([]);
    // No TLS asks for no CA; a blank username says nothing yet.
    expect(
      providerHints(
        pg({ host: "aws-0-us-east-1.pooler.supabase.com", tls: "disable" }),
        "supabase",
      ),
    ).toEqual([]);
  });

  it("sends a pooled Neon host to the direct one", () => {
    expect(
      providerHints(
        pg({ host: "ep-cool-darkness-123456-pooler.us-east-2.aws.neon.tech" }),
        "neon",
      ),
    ).toEqual([
      "This is Neon’s pooled host. A sync reads each table in one long transaction, which Neon advises a direct connection for: remove -pooler from the host.",
    ]);
    // Neon's certificate is public: no CA is asked for.
    expect(
      providerHints(
        pg({ host: "ep-cool-darkness-123456.us-east-2.aws.neon.tech" }),
        "neon",
      ),
    ).toEqual([]);
  });

  it("asks for the RDS CA bundle, but not for an RDS Proxy", () => {
    const hint =
      "RDS signs its certificates with Amazon’s RDS CA: paste the region’s bundle under Connection options › CA certificate.";
    expect(
      providerHints(
        my({ host: "app.cluster-ro-c7tj4example.us-east-1.rds.amazonaws.com" }),
        "rds",
      ),
    ).toEqual([hint]);
    expect(
      providerHints(
        pg({ host: "app.proxy-c7tj4example.us-east-1.rds.amazonaws.com" }),
        "rds",
      ),
    ).toEqual([]);
    // Before a host is typed, the card's guide is enough.
    expect(providerHints(pg({ host: "" }), "rds")).toEqual([]);
  });

  it("says a Cloud SQL instance reached by IP can't be verified", () => {
    const hints = providerHints(pg({ host: "34.120.1.9" }), "cloudsql");
    expect(hints).toEqual([
      "Cloud SQL’s certificates name the instance, not its IP address, so Helix can’t verify one reached by IP: see the guide’s Encryption step.",
    ]);
    expect(
      providerHints(pg({ host: "34.120.1.9", tls: "disable" }), "cloudsql"),
    ).toEqual([]);
    expect(
      providerHints(pg({ host: "orders.db.example.com", ca: CA }), "cloudsql"),
    ).toEqual([]);
  });
});

describe("suggestedName", () => {
  it("names a hosted database by its database and service", () => {
    expect(suggestedName(pg({ database: "postgres" }), "supabase")).toBe(
      "postgres (Supabase)",
    );
    expect(suggestedName(my({ database: " shop " }), "rds")).toBe(
      "shop (Amazon RDS)",
    );
    expect(suggestedName(pg({}), "cloudsql")).toBe("Cloud SQL");
    expect(suggestedName(my({}), "azure")).toBe("Azure");
  });

  it("keeps a plain database's name", () => {
    expect(suggestedName(pg({ database: "app" }))).toBe("app");
    expect(suggestedName(pg({}))).toBe("PostgreSQL");
    expect(suggestedName(my({}))).toBe("MySQL");
  });
});

// The mock's test answers a hosted database as the connector does: its own
// CA's certificate fails verification until pasted, and Supabase's pooler
// can't connect a user without its project ref.
describe("the mock's hosted databases", () => {
  const compiled = dataRoutes.map((r) => ({
    ...r,
    c: compileTemplate(r.path),
  }));
  function call(method: HttpMethod, path: string, body?: unknown): MockReply {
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
        principal: { user: db.users.get("usr_ada")!, sessionId: "s" },
      });
      if (reply instanceof Promise) throw new Error("async mock route");
      return reply;
    }
    throw new Error(`no mock route for ${method} ${path}`);
  }
  const test = (postgres: Record<string, unknown>) => {
    const reply = call(
      "POST",
      "/v1/workspaces/ws_acme/foundry/connectors:test",
      {
        config: {
          postgres: {
            port: 5432,
            database: "postgres",
            password: "secret",
            ...postgres,
          },
        },
      },
    );
    return {
      status: reply.status,
      message: (reply.body as { message?: string }).message,
    };
  };
  const TLS =
    "TLS verification failed; check the CA certificate and server name, then test again";

  beforeEach(() => {
    resetState();
  });

  it("verifies Supabase's and RDS's certificates only with their CA", () => {
    for (const host of [
      "db.abcdefghijklmnopqrst.supabase.co",
      "app.c7tj4example.us-east-1.rds.amazonaws.com",
    ]) {
      expect(test({ host, user: "foundry" }).message).toBe(TLS);
      expect(test({ host, user: "foundry", ca: CA }).status).toBe(200);
      expect(test({ host, user: "foundry", disableTls: true }).status).toBe(
        200,
      );
    }
    // RDS Proxy and Neon have public certificates.
    for (const host of [
      "app.proxy-c7tj4example.us-east-1.rds.amazonaws.com",
      "ep-cool-darkness-123456.us-east-2.aws.neon.tech",
    ])
      expect(test({ host, user: "foundry" }).status).toBe(200);
  });

  it("can't connect a pooler user without its project ref", () => {
    const host = "aws-0-us-east-1.pooler.supabase.com";
    expect(test({ host, user: "foundry_readonly", ca: CA })).toEqual({
      status: 400,
      message:
        "could not connect; check the host, port and connection settings, then test again",
    });
    expect(
      test({ host, user: "foundry_readonly.abcdefghijklmnopqrst", ca: CA })
        .status,
    ).toBe(200);
  });
});

describe("PlanetScale", () => {
  it("offers Postgres, Neki and MySQL (Vitess), Neki as PostgreSQL", () => {
    expect(
      providerEngines("planetscale").map((e) => [e.value, e.kind, e.label]),
    ).toEqual([
      ["postgres", "postgres", "Postgres"],
      ["neki", "postgres", "Neki"],
      ["mysql", "mysql", "MySQL (Vitess)"],
    ]);
    // A provider without engines of its own offers its kinds.
    expect(providerEngines("rds").map((e) => e.label)).toEqual([
      "PostgreSQL",
      "MySQL",
    ]);
  });

  it("takes an engine's placeholders over the provider's", () => {
    expect(providerPlaceholders("planetscale", "neki").database).toBe(
      "postgres",
    );
    expect(providerPlaceholders("planetscale", "postgres").host).toMatch(
      /\.horizon\.psdb\.cloud$/,
    );
    expect(providerPlaceholders("planetscale").host).toBeUndefined();
    expect(providerPlaceholders("neon", "neki")).toEqual(
      DATABASE_PROVIDERS.neon.placeholders,
    );
  });

  it("names a connection on either engine, and suggests its name", () => {
    expect(
      connectorProvider({
        kind: "mysql",
        config: { mysql: { host: "aws.connect.psdb.cloud" } },
      }),
    ).toBe("planetscale");
    expect(
      connectorProvider({
        kind: "postgres",
        config: { postgres: { host: "x-useast1-1.horizon.psdb.cloud" } },
      }),
    ).toBe("planetscale");
    expect(suggestedName(pg({}), "planetscale")).toBe("PlanetScale");
  });

  it("hints at a Postgres host on the MySQL engine, and at PgBouncer's port", () => {
    expect(
      providerHints(
        my({ host: "x-useast1-1.horizon.psdb.cloud" }),
        "planetscale",
      ),
    ).toEqual([
      "This is a PlanetScale Postgres host: choose Postgres as the engine.",
    ]);
    expect(
      providerHints(
        pg({ host: "x-useast1-1.horizon.psdb.cloud", port: "6432" }),
        "planetscale",
      )[0],
    ).toMatch(/^Port 6432 is PlanetScale’s PgBouncer/);
    expect(
      providerHints(
        pg({ host: "x-useast1-1.horizon.psdb.cloud", port: "5432" }),
        "planetscale",
      ),
    ).toEqual([]);
  });
});
