import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import type { IncomingMessage, ServerResponse } from "node:http";
import { Readable } from "node:stream";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FOUNDRY_NODES } from "@/shared/foundry-labels";
import type { HttpMethod } from "@/shared/route-template";
import type { FoundryPropValue } from "@/shared/wfe";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import { contractErrors } from "../../mock/agent-contract";
import { config } from "../../mock/state";
import type { MockReply } from "../../mock/http";
import {
  decisionValue,
  decisions,
  pruneDecisions,
} from "../../mock/review-decisions";
import { routes } from "../../mock/routes";
import { tenantGraph } from "../../mock/routes/databases";
import { decideValue } from "../../mock/graph/extract";
import { statementHash } from "../../mock/review-cards";
import { HelixDateTime, MockGraph } from "../../mock/graph/store";
import stripeRows from "../../mock/fixtures/stripe-rows.json";
import { owePendingValue } from "../../mock/routes/loads";
import { MAX_PAGES, textPdf } from "../../mock/pdf-text";
import { FORMATS, handleDocumentUpload } from "../../mock/routes/documents";
import { sendPieces } from "../../mock/routes/event-sources";
import { db, resetState } from "../../mock/state";

// The mock WFE's ontologies, Helix databases, documents and loads behave as
// the revised Foundry routes and helix-website's Helix routes do: the e2e
// suite and dev:mock rely on their refusals and states.

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<MockReply & { body: any }> {
  const url = new URL(path, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    return (await r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}
const refusal = (r: MockReply & { body: any }) => [r.status, r.body.message];

const W = "/v1/workspaces/ws_acme/foundry/ontologies";
const O = `${W}/ont_acme_contracts`;
const CONTRACT = readFileSync(
  new URL("../../mock/fixtures/contract.md", import.meta.url),
);
const sha = (b: Buffer) => createHash("sha256").update(b).digest("hex");
/** A born-digital PDF of two pages, naming a Stripe customer. */
const TERMS = textPdf([
  ["Renewal terms", "Globex Corporation renews on 1 December 2026."],
  ["Notice", "Either party gives 90 days notice."],
]);

/** The bucket's side of a presigned PUT, as the browser sends it. */
async function put(
  url: string,
  bytes: Buffer,
  headers: Record<string, string>,
  method = "PUT",
) {
  const u = new URL(url);
  const req = Object.assign(Readable.from([bytes]), {
    method,
    headers: Object.fromEntries(
      Object.entries(headers).map(([k, v]) => [k.toLowerCase(), v]),
    ),
  }) as unknown as IncomingMessage;
  let status = 0,
    text = "",
    head: Record<string, string> = {};
  const res = {
    setHeader: () => res,
    writeHead: (s: number, h?: Record<string, string>) => (
      (status = s),
      (head = h || {}),
      res
    ),
    end: (body?: string) => {
      text = body || "";
    },
  } as unknown as ServerResponse;
  expect(await handleDocumentUpload(req, res, u)).toBe(true);
  return { status, text, head };
}

const WS = "/v1/workspaces/ws_acme/foundry";
const DOCS = `${WS}/documents`,
  SETS = `${WS}/document-sets`;
/** Acme's General set: where uploads go unless told otherwise. */
const GENERAL = "set_acme_general";

/** A file's media type by its extension, as the site sends it. */
const typeOf = (name: string) =>
  Object.entries(FORMATS).find(([, f]) => f.extensions.test(name))?.[0];

/** Creates a document in a set (General by default), PUTs its bytes and completes it. */
async function uploaded(name: string, bytes: Buffer, setId = GENERAL) {
  const created = await call("POST", DOCS, {
    name,
    mediaType: typeOf(name),
    sizeBytes: String(bytes.length),
    sha256: sha(bytes),
    clientToken: `tok-${name}`,
    setId,
  });
  expect(created.status, JSON.stringify(created.body)).toBe(200);
  const { document, upload } = created.body;
  if (upload)
    expect((await put(upload.url, bytes, upload.headers)).status).toBe(200);
  const done = await call("POST", `${DOCS}/${document.id}:complete`, {});
  expect(done.status).toBe(200);
  return done.body.document;
}
/** What completing or moving a document did, by ontology. */
const outcomes = (r: MockReply & { body: any }) =>
  Object.fromEntries(
    (r.body.reads as { ontologyId: string; outcome: string }[]).map((x) => [
      x.ontologyId,
      x.outcome.replace("FOUNDRY_DOCUMENT_READ_OUTCOME_", ""),
    ]),
  );

const read = async (tenantId: string, request: unknown) => {
  const r = await call("POST", "/v1/databases:query-read", {
    database: { tenantId },
    queryJson: Buffer.from(JSON.stringify(request)).toString("base64"),
  });
  expect(r.status).toBe(200);
  return {
    statusCode: r.body.statusCode,
    body: JSON.parse(Buffer.from(r.body.responseJson, "base64").toString()),
  };
};
const count = (label: string) => ({
  request_type: "read",
  query: {
    read: {
      entries: [
        {
          query: {
            name: "n",
            root: {
              count: {
                input: {
                  nodes_where: {
                    predicate: {
                      eq: {
                        left: { property: "$label" },
                        right: { constant: { string: label } },
                      },
                    },
                  },
                },
              },
            },
          },
        },
      ],
      returns: ["n"],
    },
  },
});

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-18T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("mock Helix projects and databases", () => {
  it("lists the workspace's projects and their databases, deleted ones too", async () => {
    const projects = await call("GET", "/v1/projects?workspaceId=ws_acme");
    expect(projects.body.projects.map((p: any) => p.displayName)).toEqual([
      "Staging",
      "Production",
    ]);
    const staging = await call("GET", "/v1/tenants?projectId=prj_acme_staging");
    expect(staging.body.tenants.map((t: any) => [t.name, t.status])).toEqual(
      expect.arrayContaining([
        ["sandbox", "RESOURCE_STATUS_ACTIVE"],
        ["old-orders", "RESOURCE_STATUS_DELETED"],
      ]),
    );
    // Pages of page.size, with an opaque token.
    const page = await call(
      "GET",
      "/v1/projects?workspaceId=ws_acme&page.size=1",
    );
    expect(page.body.projects).toHaveLength(1);
    expect(
      (
        await call(
          "GET",
          `/v1/projects?workspaceId=ws_acme&page.size=1&page.token=${page.body.nextPageToken}`,
        )
      ).body.projects[0].displayName,
    ).toBe("Production");
    expect(
      (await call("GET", "/v1/projects?workspaceId=ws_other")).status,
    ).toBe(403);
    expect((await call("GET", "/v1/tenants?projectId=nope")).status).toBe(404);
  });

  it("creates projects and shared-cluster databases for owners and admins", async () => {
    const project = await call("POST", "/v1/projects", {
      workspaceId: "ws_acme",
      slug: "foundry",
      displayName: "Foundry",
    });
    expect(project.body).toMatchObject({
      slug: "foundry",
      workspaceId: "ws_acme",
    });
    // A slug in use takes the next free number, as CreateProject allocates.
    for (const n of [2, 3])
      expect(
        (
          await call("POST", "/v1/projects", {
            workspaceId: "ws_acme",
            slug: "foundry",
            displayName: "Again",
          })
        ).body,
      ).toMatchObject({ slug: `foundry-${n}`, displayName: `Again ${n}` });
    expect(
      (
        await call("POST", "/v1/projects", {
          workspaceId: "ws_acme",
          slug: "Not A Slug",
          displayName: "x",
        })
      ).status,
    ).toBe(400);
    const tenant = await call("POST", "/v1/tenants", {
      projectId: project.body.id,
      name: "Renewals",
      slug: "renewals",
    });
    expect(tenant.body.tenant).toMatchObject({
      name: "Renewals",
      status: "RESOURCE_STATUS_ACTIVE",
      clusterId: "clu_shared_use2",
    });
    expect(
      refusal(
        await call("POST", "/v1/tenants", {
          projectId: project.body.id,
          name: "Again",
          slug: "renewals",
        }),
      ),
    ).toEqual([409, 'tenant "renewals" already exists in cluster']);
    expect(
      (
        await call("POST", "/v1/tenants", {
          projectId: project.body.id,
          name: "Dedicated",
          slug: "dedicated",
          clusterId: "clu_dedicated",
        })
      ).status,
    ).toBe(400);
    expect(
      (
        await call(
          "POST",
          "/v1/tenants",
          { projectId: "prj_acme_prod", name: "x", slug: "x" },
          "usr_alan",
        )
      ).status,
    ).toBe(403);
  });

  it("gives a workspace that never had a Helix plan its free one on its first database", async () => {
    const ws = (
      await call("POST", "/v1/workspaces", {
        slug: "globex",
        displayName: "Globex",
        region: "us-east-2",
      })
    ).body.id;
    const project = (
      await call("POST", "/v1/projects", {
        workspaceId: ws,
        slug: "globex",
        displayName: "Globex",
      })
    ).body.id;
    // The first database is granted the plan, and the next has it.
    for (const slug of ["ledger", "ledger-2"])
      expect(
        (
          await call("POST", "/v1/tenants", {
            projectId: project,
            name: slug,
            slug,
          })
        ).body.tenant,
      ).toMatchObject({
        name: slug,
        workspaceId: ws,
        status: "RESOURCE_STATUS_ACTIVE",
      });
  });

  it("refuses a database once every Helix plan lapsed, with its ErrorInfo, granting none", async () => {
    Object.assign(config, {
      helixGate: "WORKSPACE_GATE_REASON_NO_SUBSCRIPTION",
    });
    const ws = (
      await call("POST", "/v1/workspaces", {
        slug: "globex",
        displayName: "Globex",
        region: "us-east-2",
      })
    ).body.id;
    const project = (
      await call("POST", "/v1/projects", {
        workspaceId: ws,
        slug: "globex",
        displayName: "Globex",
      })
    ).body.id;
    // Acme's plan and a new workspace's alike: a lapsed plan is not granted
    // again, and nothing is created.
    for (const [workspaceId, projectId] of [
      ["ws_acme", "prj_acme_prod"],
      [ws, project],
    ]) {
      const refused = await call("POST", "/v1/tenants", {
        projectId,
        name: "Pipeline",
        slug: "pipeline",
      });
      expect(refused.status).toBe(400);
      expect(refused.body).toMatchObject({
        code: 9,
        message: "this workspace has no active subscription",
        details: [
          {
            "@type": "type.googleapis.com/google.rpc.ErrorInfo",
            reason: "NO_WORKSPACE_SUBSCRIPTION",
            domain: "billing.helix-db.com",
            metadata: { workspace_id: workspaceId, state: "expired" },
          },
        ],
      });
      const listed = await call("GET", `/v1/tenants?projectId=${projectId}`);
      expect(
        listed.body.tenants.map((t: { slug: string }) => t.slug),
      ).not.toContain("pipeline");
    }
  });

  it("pauses every database under a billing gate: listed, read and made as Helix does", async () => {
    const tenants = async () =>
      (await call("GET", "/v1/tenants?projectId=prj_acme_prod")).body
        .tenants as Record<string, string>[];
    const query = () =>
      call("POST", "/v1/databases:query-read", {
        database: { tenantId: "ten_acme_orders" },
        queryJson: Buffer.from(JSON.stringify(count("Account"))).toString(
          "base64",
        ),
      });
    expect((await tenants())[0]).toMatchObject({
      queryState: "TENANT_QUERY_STATE_ENABLED",
      gateReason: "WORKSPACE_GATE_REASON_UNSPECIFIED",
    });
    Object.assign(config, {
      helixGate: "WORKSPACE_GATE_REASON_QUOTA_EXHAUSTED",
    });
    for (const t of await tenants())
      expect(t).toMatchObject({
        queryState: "TENANT_QUERY_STATE_DISABLED",
        gateReason: "WORKSPACE_GATE_REASON_QUOTA_EXHAUSTED",
      });
    // The workspace keeps its plan: a new database is made, paused too.
    const made = await call("POST", "/v1/tenants", {
      projectId: "prj_acme_prod",
      name: "Pipeline",
      slug: "pipeline",
    });
    expect(made.body.tenant).toMatchObject({
      slug: "pipeline",
      queryState: "TENANT_QUERY_STATE_DISABLED",
      gateReason: "WORKSPACE_GATE_REASON_QUOTA_EXHAUSTED",
    });
    // Each gate's reads are refused in GatedQueryMessage's words;
    // UNSPECIFIED is its nil reason's.
    for (const [gate, words] of [
      [
        "WORKSPACE_GATE_REASON_QUOTA_EXHAUSTED",
        "queries are paused: the workspace has used its plan's query quota; turn on overage or upgrade the plan to resume",
      ],
      [
        "WORKSPACE_GATE_REASON_NO_SUBSCRIPTION",
        "queries are paused: the workspace has no active plan; choose a plan to resume",
      ],
      [
        "WORKSPACE_GATE_REASON_SUBSCRIPTION_UNPAID",
        "queries are paused: the workspace's plan payment is overdue; update the payment method to resume",
      ],
      [
        "WORKSPACE_GATE_REASON_CREDIT_EXHAUSTED",
        "queries are paused: overage is on but the credit balance is spent; top up to resume",
      ],
      [
        "WORKSPACE_GATE_REASON_WORKSPACE_DELINQUENT",
        "queries are paused: the workspace's balance is overdue; top up and reactivate to resume",
      ],
      [
        "WORKSPACE_GATE_REASON_WORKSPACE_OVER_LIMIT",
        "queries are paused: the workspace has reached its credit limit; settle the balance or contact support",
      ],
      [
        "WORKSPACE_GATE_REASON_UNSPECIFIED",
        "queries for this database are paused; check the workspace's billing status or contact support",
      ],
    ]) {
      Object.assign(config, { helixGate: gate });
      expect(refusal(await query())).toEqual([400, words]);
    }
    // A reset forgets it.
    resetState();
    expect((await tenants())[0]).toMatchObject({
      queryState: "TENANT_QUERY_STATE_ENABLED",
    });
    expect((await read("ten_acme_orders", count("Account"))).statusCode).toBe(
      200,
    );
  });

  it("answers query-read over a database's graph, for its workspace only", async () => {
    const answer = await read("ten_acme_orders", count("Account"));
    expect(answer).toEqual({ statusCode: 200, body: { n: 3 } });
    // A request the database can't decode is its own 400, inside a 200.
    const bad = await read("ten_acme_orders", { request_type: "read" });
    expect(bad.statusCode).toBe(400);
    expect(bad.body.error).toBe("invalid_query_json");
    for (const [database, status] of [
      [{ tenantId: "ten_acme_old" }, 404],
      [{ tenantId: "nope" }, 404],
      [{ clusterId: "clu_shared_use2" }, 400],
    ] as const)
      expect(
        (
          await call("POST", "/v1/databases:query-read", {
            database,
            queryJson: "",
          })
        ).status,
      ).toBe(status);
    expect(
      (
        await call("POST", "/v1/databases:query-read", {
          database: { tenantId: "ten_acme_orders" },
          queryJson: "!!!",
        })
      ).status,
    ).toBe(400);
  });

  it("refuses a database's first reads while it is starting, as the gateway does", async () => {
    Object.assign(config, { startingQueries: { orders: 2 } });
    const refused = {
      statusCode: 503,
      body: {
        error: "tenant_not_provisioned",
        msg: "this database is not provisioned on the gateway yet; retry shortly",
      },
    };
    expect(await read("ten_acme_orders", count("Account"))).toEqual(refused);
    // Only that database.
    expect(await read("ten_acme_sandbox", count("Account"))).toEqual({
      statusCode: 200,
      body: { n: 0 },
    });
    expect(await read("ten_acme_orders", count("Account"))).toEqual(refused);
    expect(await read("ten_acme_orders", count("Account"))).toEqual({
      statusCode: 200,
      body: { n: 3 },
    });
    // A reset forgets it.
    Object.assign(config, { startingQueries: { orders: 1 } });
    resetState();
    expect((await read("ten_acme_orders", count("Account"))).statusCode).toBe(
      200,
    );
  });
});

describe("mock date_time parameters", () => {
  it("read one as a DateTime through query-read, and refuse what isn't RFC 3339", async () => {
    const g = tenantGraph("ten_acme_sandbox");
    g.addNode("T", { at: new HelixDateTime(Date.UTC(2026, 2, 14, 8, 30)) });
    g.addNode("T", { at: "2026-03-14T08:30:00.000Z" });
    const at = (p: string, type: string) => ({
      request_type: "read",
      query: {
        read: {
          entries: [
            {
              query: {
                name: "r",
                root: {
                  values: {
                    input: {
                      nodes_where: {
                        predicate: {
                          eq: {
                            left: { property: "at" },
                            right: { param: "p" },
                          },
                        },
                      },
                    },
                    properties: ["$id", "at"],
                  },
                },
              },
            },
          ],
          returns: ["r"],
        },
      },
      parameters: { p },
      parameter_types: { p: type },
    });
    // The DateTime only, rendered as Helix renders one.
    expect(
      (
        await read(
          "ten_acme_sandbox",
          at("2026-03-14T09:30:00+01:00", "date_time"),
        )
      ).body,
    ).toEqual({ r: [{ $id: 0, at: "2026-03-14T08:30:00.000Z" }] });
    // As text, the text only.
    expect(
      (await read("ten_acme_sandbox", at("2026-03-14T08:30:00.000Z", "string")))
        .body,
    ).toEqual({ r: [{ $id: 1, at: "2026-03-14T08:30:00.000Z" }] });
    const bad = await read("ten_acme_sandbox", at("today", "date_time"));
    expect([bad.statusCode, bad.body.error]).toEqual([
      400,
      "invalid_query_json",
    ]);
  });
});

describe("a mock decision of a datetime prop", () => {
  it("is written as Helix's DateTime, and as text only for a prop declared otherwise", () => {
    const g = new MockGraph().view("load_1");
    const id = g.addNode("Invoice", {
      entity_key: "sin_1",
      created_at: new HelixDateTime(Date.UTC(2026, 0, 5, 9)),
      note: "x",
    });
    const decided = (prop: string, text: string) => ({
      id: `dec_${prop}`,
      kind: "prop" as const,
      type: "Invoice",
      entityKey: "sin_1",
      prop,
      value: { text },
    });
    const decisions = [
      decided("created_at", "2026-01-06T16:00:00.250Z"),
      decided("note", "2026-01-06T16:00:00Z"),
    ] as unknown as Parameters<typeof decideValue>[4];
    expect(
      decideValue(g, "Invoice", "sin_1", "created_at", decisions, true),
    ).toBe(true);
    expect(decideValue(g, "Invoice", "sin_1", "note", decisions, false)).toBe(
      true,
    );
    expect(g.node(id)!.props.created_at).toEqual(
      new HelixDateTime(Date.UTC(2026, 0, 6, 16, 0, 0, 250)),
    );
    expect(g.node(id)!.props.note).toBe("2026-01-06T16:00:00Z");
    expect(
      decideValue(g, "Invoice", "sin_2", "created_at", decisions, true),
    ).toBe(false);
  });
});

describe("mock ontologies", () => {
  it("binds one ontology to one live database of the workspace", async () => {
    const list = await call("GET", W);
    // Newest first: Renewals is older.
    expect(list.body.ontologies).toEqual([
      expect.objectContaining({
        id: "ont_acme_contracts",
        tenantId: "ten_acme_contracts",
        databaseName: "contracts",
      }),
      expect.objectContaining({
        id: "ont_acme_sales",
        tenantId: "ten_acme_sales",
        databaseName: "sales",
      }),
      expect.objectContaining({
        id: "ont_acme_renewals",
        tenantId: "ten_acme_subscriptions",
        currentVersionId: "ver_renewals_1",
      }),
    ]);
    const made = await call("POST", W, {
      name: "Orders",
      tenantId: "ten_acme_orders",
      clientToken: "a",
    });
    expect(made.body.ontology).toMatchObject({
      name: "Orders",
      projectId: "prj_acme_prod",
      currentVersionId: "",
      lastLoad: null,
      counts: { documents: 0 },
    });
    // The same client token is the same ontology.
    expect(
      (
        await call("POST", W, {
          name: "Orders",
          tenantId: "x",
          clientToken: "a",
        })
      ).body.ontology.id,
    ).toBe(made.body.ontology.id);
    expect(
      refusal(
        await call("POST", W, {
          name: "Again",
          tenantId: "ten_acme_orders",
          clientToken: "b",
        }),
      ),
    ).toEqual([
      409,
      "another ontology already uses this database; choose or create another",
    ]);
    for (const tenantId of ["ten_acme_old", "nope"])
      expect(
        (await call("POST", W, { name: "X", tenantId, clientToken: tenantId }))
          .status,
      ).toBe(404);
    expect(
      (await call("POST", W, { name: " ", tenantId: "x", clientToken: "c" }))
        .status,
    ).toBe(400);
    expect(
      (
        await call(
          "POST",
          W,
          { name: "X", tenantId: "ten_acme_sandbox", clientToken: "d" },
          "usr_alan",
        )
      ).status,
    ).toBe(403);
  });

  it("loads an invoice's created as Helix's DateTime, as its mapping parses it", async () => {
    await call("POST", `${O}:set-current`, {
      versionId: "ver_seed_3",
      expectedCurrentVersionId: "ver_seed_1",
    });
    Object.assign(config, { loadStepMs: 100 });
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "l",
    });
    vi.setSystemTime(Date.now() + 10_000);
    expect((await read("ten_acme_contracts", count("Invoice"))).body).toEqual({
      n: 65,
    });
    const created = new Map(
      [...tenantGraph("ten_acme_contracts").nodes.values()]
        .filter((n) => n.label === "Invoice")
        .map((n) => [n.props.invoice_id, n.props.created_at]),
    );
    // The table's `created`, as the Stripe sync writes it: every one a
    // DateTime.
    expect(created.get("in_1001")).toEqual(
      new HelixDateTime(Date.UTC(2026, 0, 5, 9)),
    );
    for (const [id, , , , at] of stripeRows.invoices)
      expect(created.get(id), String(id)).toEqual(
        HelixDateTime.parse(String(at)),
      );
    expect([...created.values()].every((v) => v instanceof HelixDateTime)).toBe(
      true,
    );
  });

  it("deletes Foundry's rows and its loads, never the database's own data", async () => {
    await call("POST", `${O}:set-current`, {
      versionId: "ver_seed_3",
      expectedCurrentVersionId: "ver_seed_1",
    });
    Object.assign(config, { loadStepMs: 100 });
    const first = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "l",
      })
    ).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    // The team's own node, linked to nothing of the load's.
    const own = await read("ten_acme_contracts", count("Customer"));
    expect(own.body).toEqual({ n: 64 });
    // A second load is live when the ontology goes: it stops.
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "m",
    });
    expect((await call("DELETE", O)).status).toBe(200);
    expect((await call("GET", O)).status).toBe(404);
    expect(
      (await call("GET", W)).body.ontologies.map((o: { id: string }) => o.id),
    ).toEqual(["ont_acme_sales", "ont_acme_renewals"]);
    expect(first.id).toMatch(/^load_/);
    // Both loads left the database.
    expect((await read("ten_acme_contracts", count("Customer"))).body).toEqual({
      n: 0,
    });
  });
});

describe("mock staged loads", () => {
  // As the backend's staged loads (store/foundry_staged_loads_test.go):
  // written beside the current load, never made current by their end.
  const summary = async () =>
    (await call("GET", "/v1/workspaces/ws_acme/foundry/review-summary")).body;
  const loaded = async () => {
    await call("POST", `${O}:set-current`, {
      versionId: "ver_seed_3",
      expectedCurrentVersionId: "ver_seed_1",
    });
    Object.assign(config, { loadStepMs: 100 });
  };
  const load = async (clientToken: string, staged?: boolean) =>
    call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken,
      ...(staged === undefined ? {} : { staged }),
    });
  const loads = async () =>
    (await call("GET", `${O}/loads`)).body.loads as {
      id: string;
      status: string;
      current: boolean;
      origin: string;
    }[];

  it("needs a current load, and stages one at a time", async () => {
    await loaded();
    expect(refusal(await load("s0", true))).toEqual([
      400,
      "a staged load keeps the current load serving; load the ontology first",
    ]);
    const first = (await load("u1")).body.load;
    expect(first.origin).toBe("user");
    vi.setSystemTime(Date.now() + 10_000);
    const staged = (await load("s1", true)).body.load;
    expect(staged).toMatchObject({ origin: "staged", status: "writing" });
    // The same token, staged differently, while the load shows it.
    expect(refusal(await load("s1"))).toEqual([
      400,
      "client_token was already used for a load staged differently",
    ]);
    expect((await load("s1", true)).body.load.id).toBe(staged.id);
    // Another version is refused before anything else, as the backend's.
    expect(
      refusal(
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_1",
          clientToken: "s1",
          staged: true,
        }),
      ),
    ).toEqual([400, "client_token was already used for another version"]);
    vi.setSystemTime(Date.now() + 10_000);
    // Its end never makes it current.
    expect(
      (await loads()).map((l) => [l.id, l.status, l.current, l.origin]),
    ).toEqual([
      [staged.id, "ready", false, "staged"],
      [first.id, "ready", true, "user"],
    ]);
    expect(refusal(await load("s2", true))).toEqual([
      400,
      "a staged load is already waiting; make it current or discard it first",
    ]);
    // A person's load still goes ahead beside it.
    expect((await load("u2")).status).toBe(200);
  });

  it("refuses a person's failed load replayed as staged", async () => {
    await loaded();
    Object.assign(config, { loadOutcome: "fail" });
    await load("u1");
    vi.setSystemTime(Date.now() + 10_000);
    expect((await loads())[0]).toMatchObject({
      status: "failed",
      origin: "user",
    });
    // A staged load that fails stays staged, so this one never was.
    expect(refusal(await load("u1", true))).toEqual([
      400,
      "client_token was already used for a load staged differently",
    ]);
  });

  it("reads a staged load's cards, then makes it the person's load", async () => {
    await loaded();
    const first = (await load("u1")).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    const staged = (await load("s1", true)).body.load;
    // Being written: counted as indexing, its cards not served yet.
    expect((await summary()).staged).toEqual([
      {
        ontologyId: "ont_acme_contracts",
        loadId: staged.id,
        open: 0,
        indexing: true,
      },
    ]);
    const cards = (loadId: string) =>
      call(
        "GET",
        `${O}/review-cards?lane=FOUNDRY_REVIEW_LANE_DECIDE&loadId=${loadId}`,
      );
    expect(refusal(await cards(staged.id))).toEqual([
      400,
      "the load is not ready",
    ]);
    vi.setSystemTime(Date.now() + 10_000);
    const ready = await summary();
    expect(ready.staged).toEqual([
      expect.objectContaining({ loadId: staged.id, indexing: false }),
    ]);
    expect(ready.ontologies).toContainEqual(
      expect.objectContaining({
        ontologyId: "ont_acme_contracts",
        loadId: first.id,
      }),
    );
    expect((await cards(staged.id)).body.loadId).toBe(staged.id);
    expect((await cards(first.id)).body.loadId).toBe(first.id);
    expect(refusal(await cards("load_missing"))).toEqual([
      404,
      "load not found",
    ]);
    // Made current, it is the person's load, and no longer staged.
    const promoted = (
      await call("POST", `${O}/loads/${staged.id}:set-current`, {})
    ).body.load;
    expect(promoted).toMatchObject({ current: true, origin: "user" });
    expect((await summary()).staged).toEqual([]);
    // The load it replaced is neither current nor staged: its cards aren't
    // read.
    expect(refusal(await cards(first.id))).toEqual([
      400,
      "only the current load's reviews, or a staged load's, can be read",
    ]);
  });

  it("discards a staged load, keeping the current one serving", async () => {
    await loaded();
    const first = (await load("u1")).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    // Cancelled while it is written.
    const writing = (await load("s1", true)).body.load;
    expect(
      (await call("POST", `${O}/loads/${writing.id}:cancel`, {})).body.load,
    ).toMatchObject({ status: "deleting", origin: "staged" });
    vi.setSystemTime(Date.now() + 10_000);
    // Deleted once ready.
    const ready = (await load("s2", true)).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await call("DELETE", `${O}/loads/${ready.id}`)).body.load.status,
    ).toBe("deleting");
    vi.setSystemTime(Date.now() + 10_000);
    expect((await loads()).map((l) => [l.id, l.current])).toEqual([
      [first.id, true],
    ]);
    // Nothing waits: another may be staged.
    expect((await load("s3", true)).status).toBe(200);
  });

  it("keeps a waiting staged load outside the loads retention keeps", async () => {
    await loaded();
    await load("u0");
    vi.setSystemTime(Date.now() + 10_000);
    const staged = (await load("s1", true)).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    for (const t of ["u1", "u2", "u3", "u4", "u5", "u6"]) {
      expect((await load(t)).status).toBe(200);
      vi.setSystemTime(Date.now() + 10_000);
    }
    const kept = (await loads()).filter((l) => l.status !== "deleting");
    // The five retention keeps, and the staged load beside them.
    expect(kept).toHaveLength(6);
    expect(kept.find((l) => l.id === staged.id)).toMatchObject({
      status: "ready",
      current: false,
      origin: "staged",
    });
  });
});

describe("mock document sets", () => {
  it("starts Acme with General, and keeps names unique in the workspace", async () => {
    const list = async () =>
      (await call("GET", SETS)).body.sets.map(
        (x: { name: string; documents: number }) => `${x.name} ${x.documents}`,
      );
    expect(await list()).toEqual(["General 0"]);
    const made = await call("POST", SETS, {
      name: "Board minutes",
      description: "Minutes of every board meeting.",
    });
    expect(made.body.set).toMatchObject({
      id: expect.stringMatching(/^set_/),
      name: "Board minutes",
      description: "Minutes of every board meeting.",
      documents: 0,
    });
    // Oldest first.
    expect(await list()).toEqual(["General 0", "Board minutes 0"]);
    // Names are unique in the workspace, case and accents aside.
    for (const name of ["general", "GENERAL", "Général"])
      expect(refusal(await call("POST", SETS, { name }))).toEqual([
        409,
        `the workspace already has a document set named "${name}"`,
      ]);
    expect((await call("POST", SETS, { name: "x".repeat(120) })).status).toBe(
      200,
    );
    // Trimmed, as the WFE takes it, then 1 to 120 characters.
    expect(
      (
        await call("POST", SETS, {
          name: "  Spaced ",
          description: " Padded. ",
        })
      ).body.set,
    ).toMatchObject({ name: "Spaced", description: "Padded." });
    for (const name of ["", "   ", "x".repeat(121)])
      expect(refusal(await call("POST", SETS, { name })), name).toEqual([
        400,
        "name must be 1 to 120 characters",
      ]);
    expect(
      refusal(
        await call("POST", SETS, {
          name: "Long",
          description: "x".repeat(1001),
        }),
      ),
    ).toEqual([400, "description must be at most 1000 characters"]);
    // Each field sent is set; one left out stays.
    const id = made.body.set.id;
    expect(
      (await call("PATCH", `${SETS}/${id}`, { name: "Minutes" })).body.set,
    ).toMatchObject({
      name: "Minutes",
      description: "Minutes of every board meeting.",
    });
    expect(
      (await call("PATCH", `${SETS}/${id}`, { description: "" })).body.set,
    ).toMatchObject({ name: "Minutes", description: "" });
    expect((await call("PATCH", `${SETS}/${id}`, { name: "" })).status).toBe(
      400,
    );
    // Renaming to its own name is no clash.
    expect(
      (await call("PATCH", `${SETS}/${id}`, { name: "minutes" })).status,
    ).toBe(200);
    expect(
      refusal(await call("PATCH", `${SETS}/${id}`, { name: "GENERAL" })),
    ).toEqual([
      409,
      'the workspace already has a document set named "GENERAL"',
    ]);
    expect(
      (await call("PATCH", `${SETS}/set_nope`, { name: "x" })).status,
    ).toBe(404);
    // A plain member reads them and changes none.
    expect((await call("GET", SETS, undefined, "usr_alan")).status).toBe(200);
    for (const [method, path] of [
      ["POST", SETS],
      ["PATCH", `${SETS}/${id}`],
      ["DELETE", `${SETS}/${id}`],
    ] as const)
      expect(
        (await call(method, path, { name: "Mine" }, "usr_alan")).status,
      ).toBe(403);
    // A workspace creates up to 20 sets.
    const held = (await call("GET", SETS)).body.sets.length;
    for (let i = held; i < 20; i++)
      expect((await call("POST", SETS, { name: `Set ${i}` })).status).toBe(200);
    expect(refusal(await call("POST", SETS, { name: "One more" }))).toEqual([
      400,
      "a workspace holds up to 20 document sets; delete an empty one first",
    ]);
  });

  it("deletes only an empty set, and moves a document between sets", async () => {
    const other = (await call("POST", SETS, { name: "Other" })).body.set.id;
    const doc = await uploaded("notes.md", Buffer.from("# Notes\n"), other);
    expect(doc.setId).toBe(other);
    expect(refusal(await call("DELETE", `${SETS}/${other}`))).toEqual([
      400,
      "the document set still holds documents; move or delete them first",
    ]);
    // No ontology's load reads either set yet: nothing to read it.
    const moved = await call("POST", `${DOCS}/${doc.id}:move`, {
      setId: GENERAL,
    });
    expect(moved.body).toEqual({
      document: expect.objectContaining({ id: doc.id, setId: GENERAL }),
      reads: [],
    });
    expect(
      refusal(await call("POST", `${DOCS}/${doc.id}:move`, { setId: "nope" })),
    ).toEqual([404, "document set not found"]);
    expect(refusal(await call("POST", `${DOCS}/${doc.id}:move`, {}))).toEqual([
      400,
      "set_id is required: the document set to move into",
    ]);
    expect(
      (await call("GET", SETS)).body.sets.map(
        (x: { documents: number }) => x.documents,
      ),
    ).toEqual([1, 0]);
    expect(await call("DELETE", `${SETS}/${other}`)).toMatchObject({
      status: 200,
      body: {},
    });
    expect((await call("GET", SETS)).body.sets).toHaveLength(1);
    // A deleted document holds no set back, can't move, and reads as deleted.
    await call("DELETE", `${DOCS}/${doc.id}`);
    expect(
      refusal(await call("POST", `${DOCS}/${doc.id}:move`, { setId: GENERAL })),
    ).toEqual([400, "the document is deleted"]);
    expect((await call("GET", `${DOCS}/${doc.id}`)).body.document.status).toBe(
      "deleted",
    );
    expect((await call("DELETE", `${SETS}/${GENERAL}`)).status).toBe(200);
  });

  it("renames a document as an upload names one, and serves its text", async () => {
    const doc = await uploaded("notes.md", Buffer.from("# Notes\n"));
    expect(
      (await call("PATCH", `${DOCS}/${doc.id}`, { name: " Notes (Q3) " })).body
        .document,
    ).toMatchObject({
      id: doc.id,
      name: "Notes (Q3)",
      mediaType: "text/markdown",
    });
    for (const name of ["", "a/b", "a\\b", "a\u0007b", "x".repeat(256)])
      expect(
        refusal(await call("PATCH", `${DOCS}/${doc.id}`, { name })),
        name,
      ).toEqual([
        400,
        "name must be 1 to 255 characters with no slash, backslash or control character",
      ]);
    expect(
      (await call("PATCH", `${DOCS}/${doc.id}`, { name: "x" }, "usr_alan"))
        .status,
    ).toBe(403);
    expect((await call("GET", `${DOCS}/${doc.id}:content`)).body).toEqual({
      text: "# Notes\n",
    });
    // Only an uploaded document has text.
    const pending = await call("POST", DOCS, {
      name: "later.md",
      mediaType: "text/markdown",
      sizeBytes: "3",
      sha256: sha(Buffer.from("abc")),
      clientToken: "later",
      setId: GENERAL,
    });
    expect(
      refusal(await call("GET", `${DOCS}/${pending.body.document.id}:content`)),
    ).toEqual([
      400,
      "the document is pending_upload; only an uploaded document can be read",
    ]);
    await call("DELETE", `${DOCS}/${doc.id}`);
    expect(
      refusal(await call("PATCH", `${DOCS}/${doc.id}`, { name: "Again" })),
    ).toEqual([400, "the document is deleted"]);
    // Another workspace's document is none of this one's.
    expect(
      (await call("GET", `/v1/workspaces/ws_none/foundry/documents/${doc.id}`))
        .status,
    ).not.toBe(200);
  });

  it("serves a text document's text, and any document's bytes", async () => {
    const csv = Buffer.from("a,b\n1,2\n"),
      pdf = Buffer.from("%PDF-1.7\n\u00e2\u00e3\n%%EOF\n", "latin1");
    const table = await uploaded("q3.csv", csv),
      deck = await uploaded("deck.pdf", pdf);
    expect(table.mediaType).toBe("text/csv");
    expect(deck.mediaType).toBe("application/pdf");
    expect((await call("GET", `${DOCS}/${table.id}:content`)).body).toEqual({
      text: "a,b\n1,2\n",
    });
    // A PDF's text is what its read gave: none until then, and none from
    // bytes that aren't a PDF.
    expect(refusal(await call("GET", `${DOCS}/${deck.id}:content`))).toEqual([
      400,
      "the PDF's text is still being read; try again shortly",
    ]);
    vi.setSystemTime(Date.now() + 10_000);
    expect(refusal(await call("GET", `${DOCS}/${deck.id}:content`))).toEqual([
      400,
      "the PDF's text can't be read: the file is damaged or is not a PDF",
    ]);
    for (const [d, bytes] of [
      [table, csv],
      [deck, pdf],
    ] as const) {
      const r = await call("GET", `${DOCS}/${d.id}:bytes`);
      expect(r.body.mediaType).toBe(d.mediaType);
      expect(Buffer.from(r.body.data, "base64")).toEqual(bytes);
    }
    // Read access, as :content: a member reads them.
    expect(
      (await call("GET", `${DOCS}/${deck.id}:bytes`, undefined, "usr_alan"))
        .status,
    ).toBe(200);
    const pending = await call("POST", DOCS, {
      name: "later.parquet",
      mediaType: "application/vnd.apache.parquet",
      sizeBytes: "4",
      sha256: sha(Buffer.from("PAR1")),
      clientToken: "later",
      setId: GENERAL,
    });
    expect(
      refusal(await call("GET", `${DOCS}/${pending.body.document.id}:bytes`)),
    ).toEqual([
      400,
      "the document is pending_upload; only an uploaded document can be read",
    ]);
    // A binary type has no text, uploaded or not.
    expect(
      refusal(await call("GET", `${DOCS}/${pending.body.document.id}:content`)),
    ).toEqual([400, "Parquet documents have no text; use :bytes"]);
    expect(
      (
        await call(
          "GET",
          `/v1/workspaces/ws_none/foundry/documents/${deck.id}:bytes`,
        )
      ).status,
    ).not.toBe(200);
  });

  it("reads a PDF of up to 1,000 pages on an install", async () => {
    vi.stubEnv("MOCK_LOCAL_TOKEN", "local-token");
    vi.resetModules();
    try {
      const { readPdfText } = await import("../../mock/pdf-text");
      const read = (n: number) =>
        readPdfText(textPdf(Array.from({ length: n }, () => ["A page."])));
      expect(await read(1_000)).toMatchObject({ ok: true, pages: 1_000 });
      expect(await read(1_001)).toMatchObject({
        ok: false,
        message: "the PDF has 1001 pages; Helix reads PDFs of up to 1000",
      });
    } finally {
      vi.unstubAllEnvs();
      vi.resetModules();
    }
  });

  it("reads a PDF's text once, page by page, and says why one can't be read", async () => {
    const terms = await uploaded("terms.pdf", TERMS),
      scan = await uploaded("scan.pdf", textPdf([[], []])),
      broken = await uploaded("broken.pdf", Buffer.from("%PDF-1.7\n")),
      long = await uploaded(
        "long.pdf",
        textPdf(Array.from({ length: MAX_PAGES + 1 }, () => ["A page."])),
      );
    const read = async (d: { id: string }) =>
      (await call("GET", `${DOCS}/${d.id}`)).body.document.read;
    expect(await read(terms)).toMatchObject({
      kind: "FOUNDRY_READ_KIND_PDF",
      state: "FOUNDRY_FILE_READ_STATE_READING",
    });
    vi.setSystemTime(Date.now() + 2_000);
    expect(await read(terms)).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_READY",
      pages: 2,
      error: null,
    });
    // Each page's text ends its lines with \n; a form feed between pages.
    expect((await call("GET", `${DOCS}/${terms.id}:content`)).body).toEqual({
      text: "Renewal terms\nGlobex Corporation renews on 1 December 2026.\n\fNotice\nEither party gives 90 days notice.\n",
    });
    expect(await read(scan)).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_FAILED",
      error: { code: "unsupported", message: "Scanned PDF: no text to read" },
    });
    expect(await read(broken)).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_FAILED",
      error: {
        code: "unsupported",
        message: "the file is damaged or is not a PDF",
      },
    });
    expect(await read(long)).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_FAILED",
      error: {
        code: "too_large",
        message: `the PDF has ${MAX_PAGES + 1} pages; Helix reads PDFs of up to ${MAX_PAGES}`,
      },
    });
    expect(refusal(await call("GET", `${DOCS}/${scan.id}:content`))).toEqual([
      400,
      "the PDF's text can't be read: Scanned PDF: no text to read",
    ]);
    // Its pages are its bytes, read or not.
    expect(
      Buffer.from(
        (await call("GET", `${DOCS}/${scan.id}:bytes`)).body.data,
        "base64",
      ),
    ).toEqual(textPdf([[], []]));
    // Deleted, its read goes with it.
    await call("DELETE", `${DOCS}/${terms.id}`);
    expect(await read(terms)).toBeNull();
  });

  it("holds a CSV, a JSON, a PDF, a scan and a transcript in Acme's General for dev:mock only", async () => {
    const general = async () =>
      (await call("GET", `${DOCS}?setId=${GENERAL}`)).body.documents;
    expect(await general()).toEqual([]);
    vi.stubEnv("MOCK_DOCUMENT_FIXTURES", "1");
    try {
      resetState();
      // Each is read as the mock starts; the scan has no text to read, and
      // the transcript, text, is ready as it is.
      await vi.waitFor(async () =>
        expect(
          (await general()).map(
            (d: { read: { state: string } }) => d.read.state,
          ),
        ).toEqual([
          "FOUNDRY_FILE_READ_STATE_READY",
          "FOUNDRY_FILE_READ_STATE_FAILED",
          ...Array(3).fill("FOUNDRY_FILE_READ_STATE_READY"),
        ]),
      );
      const [transcript, scan, ...docs] = await general();
      expect(
        [transcript, scan, ...docs].map(
          (d: { name: string; mediaType: string; status: string }) => [
            d.name,
            d.mediaType,
            d.status,
          ],
        ),
      ).toEqual([
        ["renewal-call.vtt", "text/vtt", "uploaded"],
        ["signed-order-form.pdf", "application/pdf", "uploaded"],
        ["renewal-terms.pdf", "application/pdf", "uploaded"],
        ["pricing.json", "application/json", "uploaded"],
        ["renewals.csv", "text/csv", "uploaded"],
      ]);
      expect(scan.read.error).toEqual({
        code: "unsupported",
        message: "Scanned PDF: no text to read",
      });
      expect(docs[0].read).toMatchObject({ pages: 2 });
      const pdf = (await call("GET", `${DOCS}/${docs[0].id}:content`)).body;
      expect(pdf.text.split("\f").map((p: string) => p.split("\n")[0])).toEqual(
        ["Renewal terms", "Notice"],
      );
      const json = (await call("GET", `${DOCS}/${docs[1].id}:content`)).body;
      expect(JSON.parse(json.text).plans).toHaveLength(2);
      const csv = (await call("GET", `${DOCS}/${docs[2].id}:content`)).body;
      expect(csv.text.split("\n")[0]).toBe(
        "customer,plan,seats,renews_on,owner",
      );
      expect(docs[2].sha256).toBe(sha(Buffer.from(csv.text)));
      // The transcript's :content is its cues, as uploaded.
      const vtt = (await call("GET", `${DOCS}/${transcript.id}:content`)).body;
      expect(vtt.text).toMatch(
        /^WEBVTT\n\n7b2f3c1e-[\w-]+\/12-0\n00:00:03\.120 --> /,
      );
      expect(transcript.read.kind).toBe("FOUNDRY_READ_KIND_TEXT");
    } finally {
      vi.unstubAllEnvs();
    }
  });

  it("returns the workspace's document for the same bytes, wherever it is", async () => {
    const other = (await call("POST", SETS, { name: "Other" })).body.set.id;
    const first = await uploaded("contract.md", CONTRACT, other);
    const again = await call("POST", DOCS, {
      name: "contract-copy.md",
      mediaType: "text/markdown",
      sizeBytes: String(CONTRACT.length),
      sha256: sha(CONTRACT),
      clientToken: "copy",
      setId: GENERAL,
    });
    // One copy: in the set it is in, with nothing to upload.
    expect(again.body).toEqual({
      document: expect.objectContaining({
        id: first.id,
        name: "contract.md",
        setId: other,
      }),
      upload: null,
      existing: true,
    });
    const fresh = await call("POST", DOCS, {
      name: "new.md",
      mediaType: "text/markdown",
      sizeBytes: "3",
      sha256: sha(Buffer.from("new")),
      clientToken: "new",
      setId: "set_nope",
    });
    expect(refusal(fresh)).toEqual([404, "document set not found"]);
    expect(
      refusal(
        await call("POST", DOCS, {
          name: "new.md",
          mediaType: "text/markdown",
          sizeBytes: "3",
          sha256: sha(Buffer.from("new")),
          clientToken: "new",
        }),
      ),
    ).toEqual([400, "set_id is required: the document set to upload into"]);
    // The workspace's list, by set.
    expect(
      (await call("GET", `${DOCS}?setId=${other}`)).body.documents.map(
        (d: { id: string }) => d.id,
      ),
    ).toEqual([first.id]);
    expect(
      (await call("GET", `${DOCS}?setId=${GENERAL}`)).body.documents,
    ).toEqual([]);
  });

  it("says which ontologies read each set, by their reading version's scope", async () => {
    const other = (await call("POST", SETS, { name: "Other" })).body.set.id;
    const readBy = async () =>
      Object.fromEntries(
        (await call("GET", SETS)).body.sets.map(
          (x: { name: string; readBy: unknown[] }) => [x.name, x.readBy],
        ),
      );
    // Renewals' current version reads General; Customer contracts' version
    // 1 (Definition v1) reads nothing.
    expect(await readBy()).toEqual({
      General: [{ ontologyId: "ont_acme_renewals", routed: true }],
      Other: [],
    });
    await call("POST", `${O}:set-current`, {
      versionId: "ver_seed_3",
      expectedCurrentVersionId: "ver_seed_1",
    });
    expect(await readBy()).toEqual({
      General: [
        { ontologyId: "ont_acme_contracts", routed: true },
        { ontologyId: "ont_acme_renewals", routed: true },
      ],
      Other: [],
    });
    // A document's ontologies: those whose reading version has its set.
    const doc = await uploaded("contract.md", CONTRACT);
    expect(
      (await call("GET", `${DOCS}/${doc.id}`)).body.document.ontologies,
    ).toEqual([
      { ontologyId: "ont_acme_contracts", routed: true, extraction: null },
      { ontologyId: "ont_acme_renewals", routed: true, extraction: null },
    ]);
    const stray = await uploaded("notes.md", Buffer.from("# Notes\n"), other);
    expect(
      (await call("GET", `${DOCS}/${stray.id}`)).body.document.ontologies,
    ).toEqual([]);
    // An ontology lists what it reads: its scope's documents.
    expect(
      (await call("GET", `${O}/documents`)).body.documents.map(
        (d: { id: string }) => d.id,
      ),
    ).toEqual([doc.id]);
    // And counts them.
    expect((await call("GET", O)).body.ontology.counts).toEqual({
      documents: 1,
    });
    // Any document of the workspace opens in an ontology's view.
    expect(
      (await call("GET", `${O}/documents/${stray.id}`)).body.document,
    ).toMatchObject({ id: stray.id, extraction: null });
  });

  it("fans an upload out to every ontology whose loads read its set", async () => {
    Object.assign(config, { loadStepMs: 100 });
    const R = `${W}/ont_acme_renewals`;
    await call("POST", `${O}:set-current`, {
      versionId: "ver_seed_3",
      expectedCurrentVersionId: "ver_seed_1",
    });
    // Neither has loaded: no load reads General yet.
    const early = await uploaded("a.md", Buffer.from("# A\nGlobex.\n"));
    expect(
      (await call("GET", `${DOCS}/${early.id}`)).body.document.ontologies,
    ).toHaveLength(2);
    for (const [o, versionId] of [
      [O, "ver_seed_3"],
      [R, "ver_renewals_1"],
    ])
      await call("POST", `${o}/loads`, { versionId, clientToken: o });
    // Live loads read what joins their scope while they run.
    await uploaded("b.md", Buffer.from("# B\n"));
    vi.setSystemTime(Date.now() + 30_000);
    const c = await call("POST", DOCS, {
      name: "c.md",
      mediaType: "text/markdown",
      sizeBytes: "4",
      sha256: sha(Buffer.from("# C\n")),
      clientToken: "c",
      setId: GENERAL,
    });
    await put(c.body.upload.url, Buffer.from("# C\n"), c.body.upload.headers);
    const done = await call(
      "POST",
      `${DOCS}/${c.body.document.id}:complete`,
      {},
    );
    // Both loads are current now: each queues an extract. The oldest
    // ontology comes first, as the WFE locks them.
    expect(outcomes(done)).toEqual({
      ont_acme_contracts: "QUEUED",
      ont_acme_renewals: "QUEUED",
    });
    expect(
      done.body.reads.map((r: { ontologyId: string }) => r.ontologyId),
    ).toEqual(["ont_acme_renewals", "ont_acme_contracts"]);
    // While those extracts run, the next upload is owed.
    const d = await call("POST", DOCS, {
      name: "d.md",
      mediaType: "text/markdown",
      sizeBytes: "4",
      sha256: sha(Buffer.from("# D\n")),
      clientToken: "d",
      setId: GENERAL,
    });
    await put(d.body.upload.url, Buffer.from("# D\n"), d.body.upload.headers);
    expect(
      outcomes(
        await call("POST", `${DOCS}/${d.body.document.id}:complete`, {}),
      ),
    ).toEqual({ ont_acme_contracts: "OWED", ont_acme_renewals: "OWED" });
    vi.setSystemTime(Date.now() + 60_000);
    // Every document of General was read into both loads.
    for (const o of [O, R])
      expect(
        (await call("GET", `${o}/documents?status=waiting`)).body.documents,
        o,
      ).toEqual([]);
    expect(
      (
        await call("GET", `${DOCS}/${d.body.document.id}`)
      ).body.document.ontologies.map(
        (x: { extraction: { status: string } }) => x.extraction.status,
      ),
    ).toEqual(["extracted", "extracted"]);
    // Moving a document a current load holds keeps what it read.
    const other = (await call("POST", SETS, { name: "Other" })).body.set.id;
    await call("POST", `${DOCS}/${early.id}:move`, { setId: other });
    expect(
      outcomes(
        await call("POST", `${DOCS}/${early.id}:move`, { setId: GENERAL }),
      ),
    ).toEqual({ ont_acme_contracts: "HELD", ont_acme_renewals: "HELD" });
    // A caller who can't write the databases reads into none.
    Object.assign(config, { ontologyDatabaseHidden: true });
    const e = await call("POST", DOCS, {
      name: "e.md",
      mediaType: "text/markdown",
      sizeBytes: "4",
      sha256: sha(Buffer.from("# E\n")),
      clientToken: "e",
      setId: GENERAL,
    });
    await put(e.body.upload.url, Buffer.from("# E\n"), e.body.upload.headers);
    expect(
      outcomes(
        await call("POST", `${DOCS}/${e.body.document.id}:complete`, {}),
      ),
    ).toEqual({ ont_acme_contracts: "SKIPPED", ont_acme_renewals: "SKIPPED" });
    // Completing twice reads nothing again.
    expect(
      (await call("POST", `${DOCS}/${e.body.document.id}:complete`, {})).body
        .reads,
    ).toBeUndefined();
  });

  it("reads into a load only its version's sets; a set no route names is stored", async () => {
    Object.assign(config, { loadStepMs: 100, ontologyStepMs: 100 });
    const other = (await call("POST", SETS, { name: "Other" })).body.set.id;
    const general = await uploaded("contract.md", CONTRACT);
    const stored = await uploaded(
      "notes.md",
      Buffer.from("# Notes\nGlobex.\n"),
      other,
    );
    // A generation that picks Other reads it, and only it; its draft routes
    // nothing.
    const g = (
      await call("POST", `${O}:generate`, {
        connectorIds: ["conn_acme_stripe"],
        documentSetIds: [other],
      })
    ).body.generation;
    vi.setSystemTime(Date.now() + 10_000);
    const v = (await call("GET", `${O}/generations/${g.id}`)).body.generation
      .resultVersionId;
    expect(
      (await call("GET", `${O}/versions/${v}`)).body.version.documentSetIds,
    ).toEqual([other]);
    await call("POST", `${O}:set-current`, {
      versionId: v,
      expectedCurrentVersionId: "ver_seed_1",
    });
    const created = (
      await call("POST", `${O}/loads`, { versionId: v, clientToken: "l" })
    ).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    const docs = (await call("GET", `${O}/documents`)).body.documents;
    expect(docs.map((d: { id: string }) => d.id)).toEqual([stored.id]);
    // Stored with its sections; nothing read, nothing spent.
    expect(docs[0].extraction).toMatchObject({
      status: "out_of_scope",
      entities: 0,
      usdMicros: "0",
    });
    expect(docs[0].extraction).not.toHaveProperty("unresolved");
    // The load says so itself, by set: its job counts the document as done.
    const load = (await call("GET", `${O}/loads/${created.id}`)).body.load;
    expect(load.jobs[0].progress).toMatchObject({ documentsDone: 1 });
    expect(load.documentSets).toEqual([
      {
        setId: other,
        routed: false,
        documents: 1,
        read: 0,
        duplicate: 0,
        failed: 0,
        notRead: 1,
        waiting: 0,
        facts: "0",
        attributes: "0",
        reviews: "0",
        unresolved: "0",
      },
    ]);
    // The list, which pages poll, carries none, and nor did the answer to
    // the call that made the load.
    const listed = (await call("GET", `${O}/loads`)).body.loads;
    expect(listed.every((l: object) => !("documentSets" in l))).toBe(true);
    expect(created).not.toHaveProperty("documentSets");
    expect(
      (await call("GET", `${O}/documents?status=out_of_scope`)).body.documents,
    ).toHaveLength(1);
    expect(
      (await call("GET", `${O}/documents/${general.id}`)).body.document
        .extraction,
    ).toBeNull();
    expect(refusal(await call("GET", `${O}/documents?status=nope`))).toEqual([
      400,
      'status "nope" is none of waiting, extracted, review, duplicate, failed or out_of_scope',
    ]);
  });

  it("checks a set create's cap before its name, and takes a set's own name as no rename", async () => {
    Object.assign(config, {
      legacyDocumentSets: [
        "GENERAL",
        ...Array.from({ length: 18 }, (_, i) => `Legacy ${i + 1}`),
      ],
    });
    const sets = (await call("GET", SETS)).body.sets;
    expect(sets).toHaveLength(20);
    // Full: the cap refuses before the name does.
    expect(refusal(await call("POST", SETS, { name: "General" }))).toEqual([
      400,
      "a workspace holds up to 20 document sets; delete an empty one first",
    ]);
    // An edit that sends the set's own name works beside its legacy twin;
    // a rename onto it doesn't.
    expect(
      (
        await call("PATCH", `${SETS}/${GENERAL}`, {
          name: "General",
          description: "Everything else.",
        })
      ).body.set,
    ).toMatchObject({ name: "General", description: "Everything else." });
    expect(
      refusal(await call("PATCH", `${SETS}/${GENERAL}`, { name: "general" })),
    ).toEqual([
      409,
      'the workspace already has a document set named "general"',
    ]);
  });

  it("reads at most 20 sets in a generation, checked after a live one, the connectors and tables", async () => {
    Object.assign(config, {
      legacyDocumentSets: Array.from({ length: 20 }, (_, i) => `Legacy ${i}`),
    });
    const all = (await call("GET", SETS)).body.sets.map(
      (x: { id: string }) => x.id,
    );
    expect(all).toHaveLength(21);
    expect(
      refusal(await call("POST", `${O}:generate`, { documentSetIds: all })),
    ).toEqual([
      400,
      "a generation reads at most 20 document sets; choose fewer",
    ]);
    // The connectors and tables are checked before the sets.
    expect(
      refusal(
        await call("POST", `${O}:generate`, {
          connectorIds: ["conn_nope"],
          documentSetIds: ["set_nope"],
        }),
      ),
    ).toEqual([404, "connector conn_nope not found"]);
    expect(
      (
        await call("POST", `${O}:generate`, {
          documentSetIds: all.slice(0, 20),
        })
      ).status,
    ).toBe(200);
    // A live generation is refused before anything else is checked.
    expect(
      refusal(
        await call("POST", `${O}:generate`, {
          connectorIds: ["conn_nope"],
          documentSetIds: all,
        }),
      ),
    ).toEqual([
      409,
      "an ontology generation is already queued, running or waiting for answers: answer or cancel it first",
    ]);
  });

  it("keeps in a version's scope only the sets that are live when it is stored", async () => {
    Object.assign(config, { ontologyStepMs: 100 });
    const other = (await call("POST", SETS, { name: "Other" })).body.set.id;
    const g = (
      await call("POST", `${O}:generate`, {
        connectorIds: ["conn_acme_stripe"],
        documentSetIds: [GENERAL, other],
      })
    ).body.generation;
    expect(g.documentSetIds).toEqual([GENERAL, other]);
    // Deleted while the agent drafts: the version doesn't read it.
    expect((await call("DELETE", `${SETS}/${other}`)).status).toBe(200);
    vi.setSystemTime(Date.now() + 10_000);
    const done = (await call("GET", `${O}/generations/${g.id}`)).body
      .generation;
    expect(done.documentSetIds).toEqual([GENERAL, other]);
    expect(
      (await call("GET", `${O}/versions/${done.resultVersionId}`)).body.version
        .documentSetIds,
    ).toEqual([GENERAL]);
    // Lists carry the scope too.
    expect(
      (await call("GET", `${O}/versions`)).body.versions.find(
        (v: { id: string }) => v.id === "ver_seed_3",
      ).documentSetIds,
    ).toEqual([GENERAL]);
  });

  it("records the document sets a generation drafts from: none when none", async () => {
    const other = (await call("POST", SETS, { name: "Other" })).body.set.id;
    expect(
      refusal(
        await call("POST", `${O}:generate`, { documentSetIds: ["set_nope"] }),
      ),
    ).toEqual([404, "document set set_nope not found"]);
    const g = (
      await call("POST", `${O}:generate`, {
        documentSetIds: [other, GENERAL, other],
      })
    ).body.generation;
    // In the sets' order, as the WFE records them.
    expect(g.documentSetIds).toEqual([GENERAL, other]);
    // None asked for is none.
    vi.setSystemTime(Date.now() + 60_000);
    const none = (await call("POST", `${O}:generate`, { documentSetIds: [] }))
      .body.generation;
    expect(none.documentSetIds).toEqual([]);
  });

  it("generates from a set's files alone, leaving out a file still being read", async () => {
    const other = (await call("POST", SETS, { name: "Files" })).body.set.id;
    const generate = (body: object) => call("POST", `${O}:generate`, body);
    // Nothing in the set yet.
    expect(
      (await generate({ noConnectors: true, documentSetIds: [other] })).status,
    ).toBe(400);
    expect(
      refusal(
        await generate({
          noConnectors: true,
          connectorIds: ["x"],
          documentSetIds: [other],
        }),
      ),
    ).toEqual([400, "connector_ids must be empty with no_connectors"]);
    const csv = await uploaded(
      "renewals.csv",
      Buffer.from("customer,amount\nGlobex,12\n"),
      other,
    );
    // Still being read: shown so, and nothing to draft from yet.
    expect(
      (await call("GET", `${DOCS}/${csv.id}`)).body.document.read,
    ).toMatchObject({
      kind: "FOUNDRY_READ_KIND_TABLE",
      state: "FOUNDRY_FILE_READ_STATE_READING",
    });
    expect(
      (await generate({ noConnectors: true, documentSetIds: [other] })).status,
    ).toBe(400);
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await call("GET", `${DOCS}/${csv.id}`)).body.document.read,
    ).toMatchObject({ state: "FOUNDRY_FILE_READ_STATE_READY", rows: "1" });
    const g = (await generate({ noConnectors: true, documentSetIds: [other] }))
      .body.generation;
    expect(g.tables || []).toEqual([]);
    expect(g.documents).toEqual([{ id: csv.id, setId: other }]);
  });

  it("generates from a set's PDFs once their text is read, never a scanned one's", async () => {
    const set = async (name: string) =>
      (await call("POST", SETS, { name })).body.set.id as string;
    const pdfs = await set("PDFs"),
      scans = await set("Scans");
    const generate = (id: string) =>
      call("POST", `${O}:generate`, {
        noConnectors: true,
        documentSetIds: [id],
      });
    await uploaded("terms.pdf", TERMS, pdfs);
    await uploaded("scan.pdf", textPdf([[]]), scans);
    // No text to read yet.
    expect((await generate(pdfs)).status).toBe(400);
    vi.setSystemTime(Date.now() + 2_000);
    // A scanned PDF has none.
    expect((await generate(scans)).status).toBe(400);
    const g = (await generate(pdfs)).body.generation;
    expect(g.documentSetIds).toEqual([pdfs]);
    // A PDF is text, not a table file of its own.
    expect(g.documents || []).toEqual([]);
  });
});

describe("mock document dedupe and the cap", () => {
  const create = (name: string, bytes: Buffer, clientToken = name) =>
    call("POST", DOCS, {
      name,
      mediaType: "text/markdown",
      sizeBytes: String(bytes.length),
      sha256: sha(bytes),
      clientToken,
      setId: GENERAL,
    });

  it("returns a deleted document for its own client token, and keeps every URL it gave working", async () => {
    const bytes = Buffer.from("# Minutes\n");
    const first = await create("minutes.md", bytes, "tok");
    const again = await create("minutes.md", bytes, "tok");
    // The same upload, asked for again: a fresh URL, the first still good.
    expect(again.body).toMatchObject({
      document: { id: first.body.document.id },
      existing: true,
    });
    expect(again.body.upload.url).not.toBe(first.body.upload.url);
    expect(
      (await put(first.body.upload.url, bytes, first.body.upload.headers))
        .status,
    ).toBe(200);
    await call("POST", `${DOCS}/${first.body.document.id}:complete`, {});
    await call("DELETE", `${DOCS}/${first.body.document.id}`);
    // Deleted, its token still names it; its bytes no longer do.
    expect((await create("minutes.md", bytes, "tok")).body).toMatchObject({
      document: { id: first.body.document.id, status: "deleted" },
      upload: null,
      existing: true,
    });
    const fresh = await create("minutes-2.md", bytes, "tok-2");
    expect(fresh.body).toMatchObject({ existing: false });
    expect(fresh.body.document.id).not.toBe(first.body.document.id);
  });

  it("returns the oldest of documents with the same bytes", async () => {
    const bytes = Buffer.from("# Same\n");
    const a = await create("a.md", bytes, "a");
    expect((await create("b.md", bytes, "b")).body.document.id).toBe(
      a.body.document.id,
    );
  });

  it("counts uploaded documents and live uploads, not abandoned ones", async () => {
    for (let i = 0; i < 2000; i++)
      expect((await create(`d${i}.md`, Buffer.from(`# ${i}\n`))).status).toBe(
        200,
      );
    expect(refusal(await create("over.md", Buffer.from("# over\n")))).toEqual([
      400,
      "a workspace holds up to 2000 documents; delete one first",
    ]);
    // Fifteen minutes on, the uploads that never came are abandoned.
    vi.setSystemTime(Date.now() + 16 * 60_000);
    for (let i = 0; i < 2000; i++)
      expect(
        (await create(`n${i}.md`, Buffer.from(`# new ${i}\n`))).status,
      ).toBe(200);
    // Asked for again, an abandoned one takes a place again: there is none.
    expect(refusal(await create("d0.md", Buffer.from("# 0\n")))).toEqual([
      400,
      "a workspace holds up to 2000 documents; delete one first",
    ]);
  });
});

describe("mock documents and loads", () => {
  it("uploads through a presigned PUT that checks what S3 checks", async () => {
    const bytes = Buffer.from("# Notes\n\nInitech asked for a discount.\n");
    const created = await call("POST", DOCS, {
      name: "notes.md",
      mediaType: "text/markdown",
      sizeBytes: String(bytes.length),
      sha256: sha(bytes),
      clientToken: "n",
      setId: "set_acme_general",
    });
    const { document, upload } = created.body;
    expect(document.status).toBe("pending_upload");
    // Not complete until the bytes arrived.
    expect(
      refusal(await call("POST", `${DOCS}/${document.id}:complete`, {})),
    ).toEqual([400, "upload the document's bytes to its URL first"]);
    // As S3 presigns it: the checksum in the URL, Content-Type the only
    // header, and a preflight that allows no other.
    expect(upload.headers).toEqual({ "Content-Type": "text/markdown" });
    const signed = new URL(upload.url);
    expect(signed.searchParams.get("X-Amz-Checksum-Sha256")).toBe(
      Buffer.from(sha(bytes), "hex").toString("base64"),
    );
    expect(
      (await put(upload.url, Buffer.alloc(0), {}, "OPTIONS")).head,
    ).toMatchObject({ "Access-Control-Allow-Headers": "content-type" });
    signed.searchParams.set("X-Amz-Checksum-Sha256", "x");
    expect((await put(signed.href, bytes, upload.headers)).status).toBe(403);
    const wrong = await put(upload.url, Buffer.from("other"), upload.headers);
    expect(wrong.status).toBe(403);
    expect(wrong.text).toContain("SignatureDoesNotMatch");
    expect(
      (
        await put(
          upload.url.replace(/token=\w+/, "token=x"),
          bytes,
          upload.headers,
        )
      ).status,
    ).toBe(403);
    Object.assign(config, { documentUploadFailures: 1 });
    expect((await put(upload.url, bytes, upload.headers)).status).toBe(503);
    expect((await put(upload.url, bytes, upload.headers)).status).toBe(200);
    const done = await call("POST", `${DOCS}/${document.id}:complete`, {});
    expect(done.body.document).toMatchObject({
      status: "uploaded",
      extraction: null,
    });
    // The same bytes again are the same document, with nothing to upload.
    const again = await call("POST", DOCS, {
      name: "copy.md",
      mediaType: "text/markdown",
      sizeBytes: String(bytes.length),
      sha256: sha(bytes),
      clientToken: "n2",
      setId: "set_acme_general",
    });
    expect(again.body).toEqual({
      document: expect.objectContaining({
        id: document.id,
        setId: "set_acme_general",
      }),
      upload: null,
      existing: true,
    });
    // Version 1 is current: a Definition v1 version reads no set. Renewals'
    // reads General.
    expect((await call("GET", O)).body.ontology.counts).toEqual({
      documents: 0,
    });
    expect(
      (await call("GET", `${W}/ont_acme_renewals`)).body.ontology.counts,
    ).toEqual({ documents: 1 });
  });

  it("refuses files it can't read", async () => {
    const make = (body: object) =>
      call("POST", DOCS, {
        name: "a.md",
        mediaType: "text/markdown",
        sizeBytes: "5",
        sha256: "a".repeat(64),
        clientToken: "t",
        setId: "set_acme_general",
        ...body,
      });
    expect(refusal(await make({ name: "deck.docx" }))).toEqual([
      400,
      'Foundry takes Markdown (.md, .markdown), MDX (.mdx), plain text (.txt), JSON (.json), CSV (.csv), TSV (.tsv), JSONL (.jsonl, .ndjson), Parquet (.parquet), PDF (.pdf) and WebVTT (.vtt) documents; "deck.docx" is none of them',
    ]);
    // Every format, by its own extension; a type it doesn't know, never.
    for (const [mediaType, name] of [
      ["text/mdx", "guide.mdx"],
      ["text/plain", "a.txt"],
      ["application/json", "a.json"],
      ["text/csv", "a.CSV"],
      ["text/tab-separated-values", "a.tsv"],
      ["application/x-ndjson", "a.ndjson"],
      ["application/vnd.apache.parquet", "a.parquet"],
      ["application/pdf", "deck.pdf"],
    ])
      expect(
        (
          await make({
            name,
            mediaType,
            clientToken: name,
            sha256: sha(Buffer.from(name)),
          })
        ).status,
        name,
      ).toBe(200);
    expect(
      (await make({ name: "a.pdf", mediaType: "text/markdown" })).status,
    ).toBe(400);
    expect(
      (await make({ name: "toString", mediaType: "toString" })).status,
    ).toBe(400);
    for (const name of [
      " a.md",
      "a/b.md",
      "a\u0007.md",
      "a".repeat(253) + ".md",
    ])
      expect((await make({ name })).status, name).toBe(400);
    expect(
      (await make({ name: "notes.text", mediaType: "text/plain" })).status,
    ).toBe(400);
    expect((await make({ name: "a.md", mediaType: "text/plain" })).status).toBe(
      400,
    );
    expect((await make({ sizeBytes: "0" })).status).toBe(400);
    expect(
      (
        await make({
          sizeBytes: String(1_048_576),
          clientToken: "mib",
          sha256: sha(Buffer.from("mib")),
        })
      ).status,
    ).toBe(200);
    expect(refusal(await make({ sizeBytes: String(1_048_577) }))).toEqual([
      400,
      "a Markdown document holds 1 byte to 1024 KiB; this one is 1048577 bytes",
    ]);
    expect((await make({ sha256: "nope" })).status).toBe(400);
    expect(refusal(await make({ setId: "" }))).toEqual([
      400,
      "set_id is required: the document set to upload into",
    ]);
    expect(refusal(await make({ setId: "set_other" }))).toEqual([
      404,
      "document set not found",
    ]);
    expect((await make({})).status).toBe(200);
  });

  it("loads a done agent draft: tables, then documents, into the ontology's database", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    // Only a done agent draft loads.
    expect(
      refusal(
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_1",
          clientToken: "x",
        }),
      ),
    ).toEqual([
      400,
      "only an ontology agent draft can be loaded; generate one",
    ]);
    const started = await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "go",
    });
    const load = started.body.load;
    expect(load).toMatchObject({
      status: "writing",
      current: false,
      versionId: "ver_seed_3",
      version: "foundry-v3",
      jobs: [
        { id: load.id, kind: "load", status: "queued", phase: "provisioning" },
      ],
    });
    // One live load; the same token is the same load.
    expect(
      refusal(
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: "again",
        }),
      ),
    ).toEqual([
      400,
      "a load or extract of this ontology is already queued or running",
    ]);
    expect(
      (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: "go",
        })
      ).body.load.id,
    ).toBe(load.id);
    expect((await call("GET", O)).body.ontology.activeJob).toMatchObject({
      kind: "load",
      loadId: load.id,
    });
    vi.setSystemTime(Date.now() + 10_000);
    const finished = (await call("GET", `${O}/loads/${load.id}`)).body.load;
    expect(finished).toMatchObject({ status: "ready", current: true });
    expect(finished.jobs[0]).toMatchObject({
      status: "succeeded",
      progress: { chunksDone: 2, documentsDone: 1, documentsTotal: 1 },
      usdMicros: "18400",
    });
    const doc = (await call("GET", `${O}/documents`)).body.documents[0];
    expect(doc.extraction).toMatchObject({
      status: "extracted",
      sections: 4,
      entities: 3,
      facts: 2,
      reviews: 1,
    });
    // The load adds its documents up by set: read, and what the reads wrote.
    expect(finished.documentSets).toMatchObject([
      {
        setId: doc.setId,
        routed: true,
        documents: 1,
        read: 1,
        notRead: 0,
        waiting: 0,
        facts: "2",
        reviews: "1",
      },
    ]);
    const ontology = (await call("GET", O)).body.ontology;
    expect(ontology).toMatchObject({
      currentLoad: { id: load.id, version: "foundry-v3" },
      lastLoad: { jobId: load.id, status: "succeeded" },
      activeJob: null,
    });
    expect((await read("ten_acme_contracts", count("Customer"))).body).toEqual({
      n: 64,
    });
    // A document uploaded once a load is current queues an extract of that
    // load: it reads only the documents.
    await uploaded("notes.txt", Buffer.from("Initech asked for a discount."));
    const jobs = (await call("GET", `${O}/loads`)).body.loads[0].jobs;
    expect(jobs).toHaveLength(2);
    expect(jobs[0]).toMatchObject({
      kind: "extract",
      status: "queued",
      phase: "documents",
    });
    vi.setSystemTime(Date.now() + 10_000);
    const second = (await call("GET", `${O}/loads/${load.id}`)).body.load
      .jobs[0];
    expect(second).toMatchObject({
      kind: "extract",
      status: "succeeded",
      phase: "finishing",
      progress: { chunksDone: 0, documentsDone: 1, documentsTotal: 1 },
    });
    expect(
      (await read("ten_acme_contracts", count(FOUNDRY_NODES.Document))).body,
    ).toEqual({
      n: 2,
    });
  });

  it("retries a load's attempt while its database is starting", async () => {
    Object.assign(config, {
      loadStepMs: 100,
      startingQueries: { contracts: 2 },
    });
    const id = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "go",
      })
    ).body.load.id;
    const at = async (ms: number) => {
      vi.setSystemTime(Date.now() + ms);
      return (await call("GET", `${O}/loads/${id}`)).body.load.jobs[0];
    };
    // Queued, running, then the ingest's first write is refused: the
    // attempt fails and the load waits, queued, to try again.
    expect(await at(350)).toMatchObject({
      status: "queued",
      phase: "ingest",
      error: "the database refused a write; Helix will retry",
    });
    expect((await at(100)).status).toBe("queued");
    expect(await at(10_000)).toMatchObject({
      status: "succeeded",
      error: "",
      progress: { chunksDone: 2 },
    });
    expect(config).toMatchObject({ startingQueries: { contracts: 0 } });
  });

  it("retries a load's attempts while a billing gate pauses its database, then gives up in the worker's words", async () => {
    Object.assign(config, {
      loadStepMs: 100,
      helixGate: "WORKSPACE_GATE_REASON_SUBSCRIPTION_UNPAID",
    });
    const id = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "go",
      })
    ).body.load.id;
    const at = async (ms: number) => {
      vi.setSystemTime(Date.now() + ms);
      return (await call("GET", `${O}/loads/${id}`)).body.load;
    };
    const words =
      "queries are paused: the workspace's plan payment is overdue; update the payment method to resume";
    // Its first attempt binds the database, which the gate refuses: it
    // waits, queued, to try again, having written nothing.
    expect((await at(150)).jobs[0]).toMatchObject({
      status: "queued",
      error: words,
      startedAt: null,
    });
    expect((await at(300)).jobs[0].status).toBe("queued");
    // Its fifth such attempt fails it.
    const failed = await at(10_000);
    expect(failed.status).toBe("failed");
    expect(failed.jobs[0]).toMatchObject({
      status: "failed",
      error: `${words} (gave up after 5 attempts)`,
      startedAt: null,
    });
  });

  it("retries a load's attempt while its database builds its indexes", async () => {
    Object.assign(config, { loadStepMs: 100, indexesPending: 1 });
    const id = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "go",
      })
    ).body.load.id;
    const at = async (ms: number) => {
      vi.setSystemTime(Date.now() + ms);
      return (await call("GET", `${O}/loads/${id}`)).body.load.jobs[0];
    };
    expect(await at(350)).toMatchObject({
      status: "queued",
      phase: "ingest",
      error: "the database is still indexing its data; Helix will retry",
    });
    // Claimed again, the attempt that runs shows none of that error.
    expect(await at(300)).toMatchObject({
      status: "running",
      phase: "ingest",
      error: "",
    });
    expect(await at(10_000)).toMatchObject({
      status: "succeeded",
      error: "",
      progress: { chunksDone: 2 },
    });
    expect(config).toMatchObject({ indexesPending: 0 });
  });

  it("writes foundry_load on every node and edge, and a marker per load", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    const load = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "a",
      })
    ).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/loads`);
    const g = tenantGraph("ten_acme_contracts");
    expect(g.nodes.size).toBeGreaterThan(100);
    for (const n of g.nodes.values())
      expect(n.props.foundry_load, n.label).toBe(load.id);
    for (const e of g.edges.values())
      expect(e.props.foundry_load, e.label).toBe(load.id);
    const marker = g
      .view(load.id)
      .find(FOUNDRY_NODES.Load, "foundry_load", load.id);
    expect(marker?.props).toMatchObject({
      ontology_version: "foundry-v3",
      deleting: false,
      node_labels: expect.arrayContaining([
        "Customer",
        "Invoice",
        "Contract",
        FOUNDRY_NODES.Document,
        FOUNDRY_NODES.Load,
      ]),
      edge_labels: expect.arrayContaining(["billed_to", "signed_with"]),
    });
  });

  it("reads MDX as Markdown with its code blanked, at the original's offsets", async () => {
    Object.assign(config, { loadStepMs: 100 });
    const original = [
      'import { Callout } from "./callout";',
      "",
      "# Renewal",
      "",
      '<Callout type="info">',
      "Globex Corporation pays {fmt(“€”, 48000)} a year.",
      "</Callout>",
    ].join("\n");
    const doc = await uploaded("renewal.mdx", Buffer.from(original));
    const load = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "mdx",
      })
    ).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/loads`);
    const g = tenantGraph("ten_acme_contracts").view(load.id);
    expect(
      g.find(FOUNDRY_NODES.Document, "doc_id", doc.id)?.props.media_type,
    ).toBe("markdown");
    const sections = [...g.nodes()].filter(
      (n) => n.label === FOUNDRY_NODES.Section && n.props.doc_id === doc.id,
    );
    const bytes = Buffer.from(original);
    const callout = sections.find((s) =>
      String(s.props.text).includes("<Callout"),
    )!;
    // Its text is the blanked bytes at its range: the original's, with
    // spaces where the code was.
    const { start, end, text } = callout.props as {
      start: number;
      end: number;
      text: string;
    };
    expect(Buffer.byteLength(text)).toBe(end - start);
    expect(text).not.toContain("fmt");
    expect(bytes.subarray(start, end).toString()).toBe(
      '# Renewal\n\n<Callout type="info">\nGlobex Corporation pays {fmt(“€”, 48000)} a year.\n</Callout>',
    );
    // The import is no section's; the name is found where it was written.
    expect(sections.some((s) => String(s.props.text).includes("import"))).toBe(
      false,
    );
    const mention = [...g.nodes()].find(
      (n) =>
        n.label === FOUNDRY_NODES.Mention &&
        n.props.doc_id === doc.id &&
        n.props.surface === "Globex Corporation",
    )!;
    const at = start + Number(mention.props.start);
    expect(
      bytes.subarray(at, start + Number(mention.props.end)).toString(),
    ).toBe("Globex Corporation");
  });

  it("keeps several loads side by side; set-current and delete as the WFE does", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    const loadOnce = async (token: string) => {
      const l = (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: token,
        })
      ).body.load;
      vi.setSystemTime(Date.now() + 10_000);
      return (await call("GET", `${O}/loads/${l.id}`)).body.load;
    };
    const a = await loadOnce("a");
    const b = await loadOnce("b");
    expect(a.status).toBe("ready");
    expect(b).toMatchObject({ status: "ready", current: true });
    // Two full copies: 64 customers each.
    expect((await read("ten_acme_contracts", count("Customer"))).body).toEqual({
      n: 128,
    });
    let loads = (await call("GET", `${O}/loads`)).body.loads;
    expect(loads.map((l: { id: string }) => l.id)).toEqual([b.id, a.id]);
    // The current load can't be deleted; a ready one can be made current.
    expect(refusal(await call("DELETE", `${O}/loads/${b.id}`))).toEqual([
      400,
      "the current load can't be deleted; make another load current first",
    ]);
    const made = await call("POST", `${O}/loads/${a.id}:set-current`, {});
    expect(made.body.load).toMatchObject({ id: a.id, current: true });
    expect((await call("GET", O)).body.ontology.currentLoad.id).toBe(a.id);
    // The team's own node, linked to one of b's: deleted with b.
    const g = tenantGraph("ten_acme_contracts");
    const theirs = g.addNode("Note", { text: "call Globex" });
    const globexOfB = g
      .view(b.id)
      .find("Customer", "entity_key", "cus_GLOBEX01")!;
    g.addEdge("about", theirs, globexOfB.id);
    const edgesBefore = g.edges.size;
    const deleting = await call("DELETE", `${O}/loads/${b.id}`);
    expect(deleting.body.load.status).toBe("deleting");
    // A load being deleted no longer serves reads.
    expect(
      refusal(
        await call("POST", `${O}/loads/${b.id}:read`, {
          readsJson: JSON.stringify([
            { entity: { type: "Customer", id: "cus_GLOBEX01" } },
          ]),
        }),
      ),
    ).toEqual([400, "the load is being deleted"]);
    expect((await call("GET", O)).body.ontology.activeJob).toMatchObject({
      kind: "delete",
      loadId: b.id,
    });
    vi.setSystemTime(Date.now() + 10_000);
    expect((await call("GET", `${O}/loads/${b.id}`)).status).toBe(404);
    loads = (await call("GET", `${O}/loads`)).body.loads;
    expect(loads.map((l: { id: string }) => l.id)).toEqual([a.id]);
    expect((await read("ten_acme_contracts", count("Customer"))).body).toEqual({
      n: 64,
    });
    // The team's node stays; its edge to b's node went with it.
    expect(g.nodes.get(theirs)).toBeDefined();
    expect(g.edges.size).toBeLessThan(edgesBefore);
    expect([...g.edges.values()].some((e) => e.label === "about")).toBe(false);
  });

  it("owes the current load an extract: after a delete, or on set-current", async () => {
    Object.assign(config, { loadStepMs: 100 });
    const loadOnce = async (token: string) => {
      const l = (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: token,
        })
      ).body.load;
      vi.setSystemTime(Date.now() + 10_000);
      return l.id as string;
    };
    const a = await loadOnce("a");
    const b = await loadOnce("b");
    // An upload while a's delete runs: one extract of b follows it.
    await call("DELETE", `${O}/loads/${a}`);
    await uploaded("contract.md", CONTRACT);
    vi.setSystemTime(Date.now() + 10_000);
    const kinds = async (id: string) =>
      (await call("GET", `${O}/loads/${id}`)).body.load.jobs.map(
        (j: { kind: string; status: string }) => `${j.kind}:${j.status}`,
      );
    expect(await kinds(b)).toEqual(["extract:succeeded", "load:succeeded"]);
    // c is current when a second document arrives; b lacks it, so making b
    // current again reads it into b.
    const c = await loadOnce("c");
    await uploaded("notes.txt", Buffer.from("Initech asked for a discount."));
    vi.setSystemTime(Date.now() + 10_000);
    expect(await kinds(c)).toEqual(["extract:succeeded", "load:succeeded"]);
    await call("POST", `${O}/loads/${b}:set-current`, {});
    vi.setSystemTime(Date.now() + 10_000);
    expect(await kinds(b)).toEqual([
      "extract:succeeded",
      "extract:succeeded",
      "load:succeeded",
    ]);
  });

  it("keeps an API source's pieces out of a load a person's job writes: the extract its end owes reads them", async () => {
    Object.assign(config, { loadStepMs: 1000, ontologyStepMs: 100 });
    const source = (
      await call("POST", `${WS}/connectors`, {
        name: "Replies",
        config: { events: { textField: "reply" } },
      })
    ).body.connector;
    // A piece sent, then its sync (about a second) writes its document.
    const piece = async (id: string) => {
      expect(
        sendPieces(source.id, { pieces: [{ id, data: { reply: id } }] }).status,
      ).toBe(200);
      vi.setSystemTime(Date.now() + 1000);
      await call("GET", SETS);
    };
    await piece("t-1");
    await uploaded("early.md", Buffer.from("# Early\n"));
    const g = (
      await call("POST", `${O}:generate`, {
        noConnectors: true,
        documentSetIds: [GENERAL],
        eventSources: [
          {
            connectorId: source.id,
            mode: "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION",
          },
        ],
      })
    ).body.generation;
    vi.setSystemTime(Date.now() + 10_000);
    const v = (await call("GET", `${O}/generations/${g.id}`)).body.generation
      .resultVersionId;
    await call("POST", `${O}:set-current`, {
      versionId: v,
      expectedCurrentVersionId: "ver_seed_1",
    });
    const start = Date.now();
    const load = (
      await call("POST", `${O}/loads`, { versionId: v, clientToken: "ada" })
    ).body.load;
    // While Ada's load runs (a step a second): a piece, then an upload of
    // hers, which joins alone, never bringing the piece with it.
    await piece("t-2");
    await uploaded("note.md", Buffer.from("# Note\n"));
    // Her job reads early.md, t-1 and note.md, and ends 7 s in, current; the
    // extract its end owes, no one's, takes t-2, and t-3, which arrives while
    // it runs.
    vi.setSystemTime(start + 7500);
    await piece("t-3");
    vi.setSystemTime(start + 60_000);
    const jobs = (await call("GET", `${O}/loads/${load.id}`)).body.load.jobs;
    expect(
      jobs.map(
        (j: { kind: string; status: string; progress: any }) =>
          `${j.kind}:${j.status}:${j.progress.documentsTotal}`,
      ),
    ).toEqual(["extract:succeeded:2", "load:succeeded:3"]);
    expect(
      (await call("GET", `${O}/documents?status=waiting`)).body.documents,
    ).toEqual([]);
  });

  it("stops a load once the workspace's AI is used up, pausing its API source's set, and goes on by itself once there is more", async () => {
    Object.assign(config, { loadStepMs: 1000, ontologyStepMs: 100 });
    const source = (
      await call("POST", `${WS}/connectors`, {
        name: "Replies",
        config: { events: { textField: "reply" } },
      })
    ).body.connector;
    const piece = async (id: string) => {
      expect(
        sendPieces(source.id, {
          pieces: [{ id, data: { reply: id, body: `Body ${id}` } }],
        }).status,
      ).toBe(200);
      vi.setSystemTime(Date.now() + 1000);
      await call("GET", SETS);
    };
    const pieces = async () =>
      (await call("GET", SETS)).body.sets.find(
        (s: { connector?: { connectorId: string } }) =>
          s.connector?.connectorId === source.id,
      );
    await piece("t-1");
    const setId = (await pieces()).id;
    // The source's documents the current load hasn't read.
    const waiting = async () =>
      (
        (await call("GET", `${O}/documents?status=waiting`)).body.documents as {
          setId: string;
        }[]
      ).filter((d) => d.setId === setId);
    const g = (
      await call("POST", `${O}:generate`, {
        noConnectors: true,
        eventSources: [
          {
            connectorId: source.id,
            mode: "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION",
          },
        ],
      })
    ).body.generation;
    vi.setSystemTime(Date.now() + 10_000);
    const v = (await call("GET", `${O}/generations/${g.id}`)).body.generation
      .resultVersionId;
    await call("POST", `${O}:set-current`, {
      versionId: v,
      expectedCurrentVersionId: "ver_seed_1",
    });
    const first = (
      await call("POST", `${O}/loads`, { versionId: v, clientToken: "ada" })
    ).body.load;
    vi.setSystemTime(Date.now() + 60_000);
    expect(
      (await call("GET", `${O}/loads/${first.id}`)).body.load,
    ).toMatchObject({ status: "ready" });
    expect(await waiting()).toEqual([]);

    // Used up: a send's sync writes nothing into the set, which holds t-1.
    Object.assign(config, { aiUsedPermille: 1000 });
    expect((await pieces()).connector.paused).toBe(true);
    await piece("t-2");
    expect((await pieces()).documents).toBe(1);
    // A text field's change is the person's sync: it writes both pieces by
    // the new field. The extract that owes them stops before its first.
    expect(
      (
        await call("PATCH", `${WS}/connectors/${source.id}`, {
          config: { events: { textField: "body" } },
        })
      ).status,
    ).toBe(200);
    vi.setSystemTime(Date.now() + 1000);
    expect((await pieces()).documents).toBe(2);
    vi.setSystemTime(Date.now() + 60_000);
    const held = (await call("GET", `${O}/loads/${first.id}`)).body.load.jobs;
    expect(
      held.map(
        (j: { kind: string; status: string; progress: any }) =>
          `${j.kind}:${j.status}:${j.progress.documentsTotal}`,
      ),
    ).toEqual(["extract:budget_exhausted:2", "load:succeeded:1"]);
    expect(held[0].error).toMatch(
      /^This workspace has used its AI for this period, .* It resets on /,
    );
    expect(await waiting()).toHaveLength(2);
    // It waits, and isn't tried again meanwhile.
    vi.setSystemTime(Date.now() + 5 * 60_000);
    expect(
      (await call("GET", `${O}/loads/${first.id}`)).body.load.jobs,
    ).toHaveLength(2);

    // There is more: it goes on by itself.
    Object.assign(config, { aiUsedPermille: 0 });
    await call("GET", `${O}/loads`);
    vi.setSystemTime(Date.now() + 60_000);
    const read = (await call("GET", `${O}/loads/${first.id}`)).body.load;
    expect(read).toMatchObject({ status: "ready", current: true });
    expect(read.jobs.map((j: { status: string }) => j.status)).toEqual([
      "succeeded",
      "budget_exhausted",
      "succeeded",
    ]);
    expect(await waiting()).toEqual([]);
  });

  it("goes on by itself with a load that stopped for the workspace's AI, making it current as its end would have", async () => {
    Object.assign(config, { loadStepMs: 1000 });
    await uploaded("contract.md", CONTRACT);
    const start = async (clientToken: string) =>
      (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken,
        })
      ).body.load.id as string;
    const read = async (id: string) =>
      (await call("GET", `${O}/loads/${id}`)).body.load;
    const wait = (ms: number) => vi.setSystemTime(Date.now() + ms);
    // The only one, stopped after its tables: partial, and current.
    const first = await start("first");
    Object.assign(config, { aiUsedPermille: 1000 });
    wait(60_000);
    expect(await read(first)).toMatchObject({
      status: "partial",
      current: true,
      jobs: [{ kind: "load", status: "budget_exhausted" }],
    });
    // A person who asks for another is refused: it would read the document.
    const refused = await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "refused",
    });
    expect(refused.body.details[0].reason).toBe("FOUNDRY_AI_ALLOWANCE_USED");
    Object.assign(config, { aiUsedPermille: 0 });
    await read(first);
    wait(60_000);
    expect(await read(first)).toMatchObject({
      status: "ready",
      jobs: [
        { kind: "extract", status: "succeeded" },
        { kind: "load", status: "budget_exhausted" },
      ],
    });
    // A second, beside it: its own load goes on, then takes its place.
    const second = await start("second");
    Object.assign(config, { aiUsedPermille: 1000 });
    wait(60_000);
    expect(await read(second)).toMatchObject({
      status: "partial",
      current: false,
    });
    expect((await read(first)).current).toBe(true);
    Object.assign(config, { aiUsedPermille: 0 });
    expect((await read(second)).status).toBe("writing");
    wait(60_000);
    expect(await read(second)).toMatchObject({
      status: "ready",
      current: true,
      jobs: [
        { kind: "load", status: "succeeded" },
        { kind: "load", status: "budget_exhausted" },
      ],
    });
  });

  it("lets a new load go before a delete, which runs again after it", async () => {
    Object.assign(config, { loadStepMs: 100 });
    const loadOnce = async (token: string) => {
      const l = (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: token,
        })
      ).body.load;
      vi.setSystemTime(Date.now() + 10_000);
      return l.id as string;
    };
    const a = await loadOnce("a");
    await loadOnce("b");
    await call("DELETE", `${O}/loads/${a}`);
    // The delete is queued; a new load stops it.
    const c = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "c",
      })
    ).body.load;
    const stopped = (await call("GET", `${O}/loads/${a}`)).body.load;
    expect(stopped.status).toBe("deleting");
    expect(stopped.jobs[0]).toMatchObject({
      kind: "delete",
      status: "cancelled",
      loadId: a,
    });
    vi.setSystemTime(Date.now() + 10_000);
    expect((await call("GET", `${O}/loads/${c.id}`)).body.load.current).toBe(
      true,
    );
    expect((await call("GET", `${O}/loads/${a}`)).status).toBe(404);
  });

  it("cancels a load being written as the WFE does: the current load keeps serving", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    const start = async (token: string) =>
      (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: token,
        })
      ).body.load.id as string;
    const a = await start("a");
    vi.setSystemTime(Date.now() + 10_000);
    expect((await call("GET", `${O}/loads/${a}`)).body.load.current).toBe(true);

    // Mid-write: part of b is in the database.
    const b = await start("b");
    vi.setSystemTime(Date.now() + 350);
    expect((await call("GET", `${O}/loads/${b}`)).body.load.status).toBe(
      "writing",
    );
    expect(
      (await call("POST", `${O}/loads/${b}:cancel`, {}, "usr_alan")).status,
    ).toBe(403);
    const cancelled = await call("POST", `${O}/loads/${b}:cancel`, {});
    expect(cancelled.body.load).toMatchObject({
      id: b,
      status: "deleting",
      current: false,
    });
    const ontology = (await call("GET", O)).body.ontology;
    expect(ontology.currentLoad.id).toBe(a);
    expect(ontology.activeJob).toMatchObject({ kind: "delete", loadId: b });
    const jobs = (await call("GET", `${O}/loads/${b}`)).body.load.jobs;
    expect(jobs[1]).toMatchObject({
      kind: "load",
      status: "cancelled",
      error: "the load was cancelled",
    });
    // A second cancel changes nothing; the current load is refused.
    expect(
      (await call("POST", `${O}/loads/${b}:cancel`, {})).body.load.status,
    ).toBe("deleting");
    expect(refusal(await call("POST", `${O}/loads/${a}:cancel`, {}))).toEqual([
      400,
      "the current load can't be cancelled; it keeps serving",
    ]);
    vi.setSystemTime(Date.now() + 10_000);
    expect((await call("GET", `${O}/loads/${b}`)).status).toBe(404);
    expect((await read("ten_acme_contracts", count("Customer"))).body).toEqual({
      n: 64,
    });
    expect(refusal(await call("POST", `${O}/loads/${b}:cancel`, {}))).toEqual([
      404,
      "load not found",
    ]);

    // A queued load wrote nothing; it goes too.
    const c = await start("c");
    expect(
      (await call("POST", `${O}/loads/${c}:cancel`, {})).body.load.status,
    ).toBe("deleting");
    vi.setSystemTime(Date.now() + 10_000);
    expect((await call("GET", `${O}/loads/${c}`)).status).toBe(404);
    expect((await call("GET", O)).body.ontology.currentLoad.id).toBe(a);

    // A finished load, and one deleted after it ended, aren't written.
    await start("d");
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/loads`);
    expect(refusal(await call("POST", `${O}/loads/${a}:cancel`, {}))).toEqual([
      400,
      "only a load being written can be cancelled",
    ]);
    await call("DELETE", `${O}/loads/${a}`);
    expect(refusal(await call("POST", `${O}/loads/${a}:cancel`, {}))).toEqual([
      400,
      "this load is being deleted already",
    ]);
    expect(refusal(await call("POST", `${O}/loads/nope:cancel`, {}))).toEqual([
      404,
      "load not found",
    ]);
  });

  it("keeps the current load and the newest others, five in all", async () => {
    Object.assign(config, { loadStepMs: 50 });
    const ids: string[] = [];
    for (const token of ["1", "2", "3", "4", "5", "6"]) {
      ids.push(
        (
          await call("POST", `${O}/loads`, {
            versionId: "ver_seed_3",
            clientToken: token,
          })
        ).body.load.id,
      );
      vi.setSystemTime(Date.now() + 5_000);
      await call("GET", `${O}/loads`);
    }
    vi.setSystemTime(Date.now() + 5_000);
    const loads = (await call("GET", `${O}/loads`)).body.loads;
    // The oldest was deleted by the chain once the sixth load ended.
    expect(loads.map((l: { id: string }) => l.id)).toEqual(
      ids.slice(1).reverse(),
    );
    expect(loads[0].current).toBe(true);
  });

  // Starts a load of version 3 and lets it end.
  const runLoad = async (token: string) => {
    const id = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: token,
      })
    ).body.load.id as string;
    vi.setSystemTime(Date.now() + 5_000);
    await call("GET", `${O}/loads`);
    return id;
  };

  it("keeps a replaced load to roll back to past failed loads", async () => {
    Object.assign(config, { loadStepMs: 50 });
    const base = await runLoad("base");
    Object.assign(config, { loadOutcome: "fail" });
    const failed: string[] = [];
    for (const token of ["f1", "f2", "f3", "f4"])
      failed.push(await runLoad(token));

    Object.assign(config, { loadOutcome: "succeed" });
    const next = await runLoad("next");
    const afterPromotion = (await call("GET", `${O}/loads`)).body.loads;
    expect(afterPromotion).toHaveLength(5);
    expect(afterPromotion[0]).toMatchObject({ id: next, current: true });
    expect(
      afterPromotion.find((l: { id: string }) => l.id === base),
    ).toMatchObject({ status: "ready" });
    expect((await call("GET", `${O}/loads/${failed[0]}`)).status).toBe(404);

    // Another failed load still keeps the only non-current ready load.
    Object.assign(config, { loadOutcome: "fail" });
    await runLoad("f5");
    expect((await call("GET", `${O}/loads/${base}`)).body.load.status).toBe(
      "ready",
    );
    expect((await call("GET", `${O}/loads/${failed[1]}`)).status).toBe(404);

    const rollback = await call("POST", `${O}/loads/${base}:set-current`, {});
    expect(rollback.status).toBe(200);
    expect(rollback.body.load.current).toBe(true);
  });

  it("keeps an older current load for rollback when a new load replaces it", async () => {
    Object.assign(config, { loadStepMs: 50 });
    const ids: string[] = [];
    for (const token of ["1", "2", "3", "4", "5"])
      ids.push(await runLoad(token));
    expect(
      (await call("POST", `${O}/loads/${ids[0]}:set-current`, {})).status,
    ).toBe(200);

    const sixth = await runLoad("6");
    const loads = (await call("GET", `${O}/loads`)).body.loads;
    expect(loads.map((l: { id: string }) => l.id)).toEqual([
      sixth,
      ids[4],
      ids[3],
      ids[2],
      ids[0],
    ]);
    expect(loads[4]).toMatchObject({ id: ids[0], status: "ready" });
    expect((await call("GET", `${O}/loads/${ids[1]}`)).status).toBe(404);

    const rollback = await call("POST", `${O}/loads/${ids[0]}:set-current`, {});
    expect(rollback.status).toBe(200);
    expect(rollback.body.load.current).toBe(true);
  });

  it("lists a load's newest 20 jobs, with the count and spend of all", async () => {
    Object.assign(config, { loadStepMs: 50 });
    const id = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "t",
      })
    ).body.load.id;
    vi.setSystemTime(Date.now() + 5_000);
    // One extract per upload, each read alone.
    for (let i = 0; i < 22; i++) {
      await uploaded(`note-${i}.txt`, Buffer.from(`Initech note ${i}.`));
      vi.setSystemTime(Date.now() + 5_000);
      await call("GET", `${O}/loads`);
    }
    const l = (await call("GET", `${O}/loads/${id}`)).body.load;
    expect(l.jobCount).toBe(23);
    expect(l.jobs).toHaveLength(20);
    expect(l.jobs.every((j: { kind: string }) => j.kind === "extract")).toBe(
      true,
    );
    const listed = l.jobs.reduce(
      (n: number, j: { usdMicros: string }) => n + Number(j.usdMicros),
      0,
    );
    expect(Number(l.usdMicros)).toBeGreaterThan(listed);
  });

  it("refuses set-current and delete as the WFE does, and retries a failed delete", async () => {
    Object.assign(config, { loadStepMs: 100, loadOutcome: "fail" });
    const failed = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "f",
      })
    ).body.load;
    // Writing: neither deleted nor made current.
    expect(refusal(await call("DELETE", `${O}/loads/${failed.id}`))).toEqual([
      400,
      "a job is writing this load; delete it once the job ends",
    ]);
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await call("GET", `${O}/loads/${failed.id}`)).body.load.status,
    ).toBe("failed");
    expect(
      refusal(await call("POST", `${O}/loads/${failed.id}:set-current`, {})),
    ).toEqual([400, "only a ready or partial load can be made current"]);
    Object.assign(config, { deleteOutcome: "fail" });
    await call("DELETE", `${O}/loads/${failed.id}`);
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await call("GET", `${O}/loads/${failed.id}`)).body.load.status,
    ).toBe("delete_failed");
    Object.assign(config, { deleteOutcome: "succeed" });
    expect(
      (await call("DELETE", `${O}/loads/${failed.id}`)).body.load.status,
    ).toBe("deleting");
    vi.setSystemTime(Date.now() + 10_000);
    expect((await call("GET", `${O}/loads/${failed.id}`)).status).toBe(404);
    expect(
      refusal(await call("POST", `${O}/loads/nope:set-current`, {})),
    ).toEqual([404, "load not found"]);
  });

  it("fails, stops at the cap, or reads a document as failed, as told", async () => {
    Object.assign(config, { loadStepMs: 100, loadOutcome: "sources_changed" });
    await uploaded("contract.md", CONTRACT);
    const load = async (token: string) => {
      const id = (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: token,
        })
      ).body.load.id;
      vi.setSystemTime(Date.now() + 10_000);
      return (await call("GET", `${O}/loads/${id}`)).body.load;
    };
    const changed = await load("a");
    expect(changed.status).toBe("failed");
    expect(changed.jobs[0]).toMatchObject({
      status: "failed",
      error:
        "the tables were synced again while this load was written; start a new load",
    });
    // Every document failed on the model's quota: the load failed, saying
    // so, never ready with nothing read.
    Object.assign(config, { loadOutcome: "succeed", documentOutcome: "fail" });
    const unread = await load("b");
    expect(unread).toMatchObject({
      status: "failed",
      unread: { documents: 1, modelFailure: "quota", reason: "provider quota" },
    });
    expect(unread.unread.rereadAt).toBeNull();
    expect(unread.jobs[0]).toMatchObject({
      status: "failed",
      error:
        "none of the load's documents could be read (1 document): the model provider's quota or credit ran out; continue this load to read them",
    });
    // A failed load is no one's current load, so the ontology's documents
    // say nothing of it; its unread above carries the class each row keeps.
    Object.assign(config, { documentOutcome: "succeed" });
    expect(await load("b2")).toMatchObject({ status: "ready", current: true });
    Object.assign(config, {
      loadOutcome: "budget_exhausted",
      documentOutcome: "succeed",
    });
    await uploaded("a.txt", Buffer.from("Hooli Inc"));
    vi.setSystemTime(Date.now() + 10_000);
    const partial = await load("c");
    // Partial, and not current while a ready load is.
    expect(partial).toMatchObject({ status: "partial", current: false });
  });

  it("continues a failed or partial load in place, as the WFE does", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    const load = async (token: string) => {
      const id = (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: token,
        })
      ).body.load.id;
      vi.setSystemTime(Date.now() + 10_000);
      return (await call("GET", `${O}/loads/${id}`)).body.load;
    };
    const retry = (id: string, clientToken: string) =>
      call("POST", `${O}/loads/${id}:retry`, { clientToken });
    // An uninterrupted load, for what a continued one should end with.
    const whole = await load("whole");
    const counts = (id: string) => {
      const n: Record<string, number> = {};
      for (const { label } of tenantGraph("ten_acme_contracts")
        .view(id)
        .nodes())
        n[label] = (n[label] || 0) + 1;
      return n;
    };

    // Its attempts ran out once its tables were in: what it wrote stays.
    Object.assign(config, { loadOutcome: "timeout" });
    const stopped = await load("stopped");
    expect(stopped).toMatchObject({
      status: "failed",
      current: false,
      continuable: true,
      jobs: [{ error: expect.stringMatching(/gave up after 5 attempts/) }],
    });
    const written = counts(stopped.id);
    expect(written.Customer).toBeGreaterThan(0);

    Object.assign(config, { loadOutcome: "succeed" });
    expect(
      (
        await call(
          "POST",
          `${O}/loads/${stopped.id}:retry`,
          { clientToken: "go" },
          "usr_alan",
        )
      ).status,
    ).toBe(403);
    expect((await retry(stopped.id, "")).status).toBe(400);
    const again = (await retry(stopped.id, "go")).body.load;
    expect(again).toMatchObject({ id: stopped.id, status: "writing" });
    expect(again.continuable).toBeFalsy();
    expect(again.jobs).toHaveLength(2);
    expect(again.jobs[0]).toMatchObject({ kind: "load", phase: "documents" });
    expect(again.jobs[0].id).not.toBe(stopped.id);
    // The site opens the ontology's last load by this id.
    expect((await call("GET", O)).body.ontology.lastLoad).toMatchObject({
      jobId: stopped.id,
      status: "queued",
    });
    // The same click returns it; another, or its token for something else,
    // starts nothing.
    expect((await retry(stopped.id, "go")).body.load.jobs).toHaveLength(2);
    expect(refusal(await retry(stopped.id, "twice"))).toEqual([
      400,
      "only a failed or partial load can be continued",
    ]);
    for (const reused of [
      await retry(whole.id, "go"),
      await retry(stopped.id, "whole"),
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "go",
      }),
    ])
      expect(refusal(reused)).toEqual([
        400,
        "client_token was already used for another request",
      ]);
    expect(counts(stopped.id)).toEqual(written);
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await call("GET", `${O}/loads/${stopped.id}`)).body.load,
    ).toMatchObject({ status: "ready", current: true, jobCount: 2 });
    expect(counts(stopped.id)).toEqual(counts(whole.id));

    // Ready, or failed for good: nothing to continue.
    expect(refusal(await retry(stopped.id, "ready"))).toEqual([
      400,
      "only a failed or partial load can be continued",
    ]);
    Object.assign(config, { loadOutcome: "fail" });
    const refused = await load("refused");
    expect(refused.continuable).toBeFalsy();
    expect(refusal(await retry(refused.id, "refused-2"))).toEqual([
      400,
      `this load can't be continued; start a new load. It failed with: ${refused.jobs[0].error}`,
    ]);

    // A failed load another took the place of.
    Object.assign(config, { loadOutcome: "timeout" });
    const old = await load("old");
    Object.assign(config, { loadOutcome: "succeed" });
    await load("newer");
    expect(
      (await call("GET", `${O}/loads/${old.id}`)).body.load.continuable,
    ).toBeFalsy();
    expect(refusal(await retry(old.id, "old-2"))).toEqual([
      400,
      "a newer load is current, so this one can't be continued; start a new load",
    ]);

    // A partial one reads the documents its budget left, beside the current
    // load, whose place it doesn't take.
    await uploaded("a.txt", Buffer.from("Hooli Inc"));
    vi.setSystemTime(Date.now() + 10_000);
    Object.assign(config, { loadOutcome: "budget_exhausted" });
    const partial = await load("partial");
    expect(partial).toMatchObject({ status: "partial", continuable: true });
    Object.assign(config, { loadOutcome: "succeed" });
    expect((await retry(partial.id, "rest")).body.load).toMatchObject({
      status: "partial",
      jobs: [{ kind: "extract", status: "queued" }, { kind: "load" }],
    });
    expect(refusal(await retry(partial.id, "rest-2"))).toEqual([
      400,
      "a load or extract of this ontology is already queued or running",
    ]);
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await call("GET", `${O}/loads/${partial.id}`)).body.load,
    ).toMatchObject({ status: "ready", current: false });

    // Cancelling a continued load deletes it, as any load being written.
    Object.assign(config, { loadOutcome: "timeout" });
    const last = await load("last");
    await retry(last.id, "last-2");
    for (let i = 0; i < 2; i++)
      expect(
        (await call("POST", `${O}/loads/${last.id}:cancel`, {})).body.load
          .status,
      ).toBe("deleting");
    expect(refusal(await retry(last.id, "last-3"))).toEqual([
      400,
      "this load is being deleted already",
    ]);
    expect((await retry("nope", "nope")).status).toBe(404);
  });

  it("reads a PDF's text as plain text, records one with no text for good, at no cost, and loads no table file as a document", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    await uploaded("renewals.csv", Buffer.from("customer\nGlobex\n"));
    const terms = await uploaded("terms.pdf", TERMS);
    await uploaded("scan.pdf", textPdf([[], []]));
    // Their reads done before the load.
    vi.setSystemTime(Date.now() + 2_000);
    const id = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "go",
      })
    ).body.load.id;
    vi.setSystemTime(Date.now() + 10_000);
    const load = (await call("GET", `${O}/loads/${id}`)).body.load;
    expect(load).toMatchObject({ status: "ready", current: true });
    // The Markdown document and the PDF's text cost a read each; the CSV
    // isn't a member.
    expect(load.jobs[0]).toMatchObject({
      progress: { documentsDone: 3, documentsTotal: 3 },
      usdMicros: "36800",
    });
    const extractions = Object.fromEntries(
      (await call("GET", `${O}/documents`)).body.documents.map(
        (d: { name: string; extraction: unknown }) => [d.name, d.extraction],
      ),
    );
    expect(extractions["contract.md"]).toMatchObject({ status: "extracted" });
    expect(extractions["terms.pdf"]).toMatchObject({
      status: "extracted",
      sections: 1,
    });
    expect(extractions["scan.pdf"]).toMatchObject({
      status: "failed",
      error: { code: "unsupported", retryable: false },
      usdMicros: "0",
    });
    expect(extractions["renewals.csv"]).toBeFalsy();
    // The PDF's section is its text as read, plain, its pages' break in it.
    const graph = tenantGraph("ten_acme_contracts").view(id);
    expect(
      graph.find(FOUNDRY_NODES.Document, "doc_id", terms.id)?.props.media_type,
    ).toBe("plain_text");
    expect(
      graph.find(FOUNDRY_NODES.Section, "doc_id", terms.id)?.props.text,
    ).toBe(
      "Renewal terms\nGlobex Corporation renews on 1 December 2026.\n\fNotice\nEither party gives 90 days notice.",
    );
    // Not retried: a later extract reads none of them again.
    expect(
      (await call("GET", `${O}/documents?status=waiting`)).body.documents,
    ).toEqual([]);
  });

  it("reads a scan with AI when asked, within the month's budget, and its load reads it again", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    const scan = await uploaded("scan.pdf", textPdf([[], []]));
    vi.setSystemTime(Date.now() + 2_000);
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "scan",
    });
    vi.setSystemTime(Date.now() + 10_000);
    const extraction = async () =>
      (await call("GET", `${O}/documents`)).body.documents.find(
        (d: { id: string }) => d.id === scan.id,
      ).extraction;
    expect(await extraction()).toMatchObject({
      status: "failed",
      error: { code: "unsupported", retryable: false },
    });
    const read = async () =>
      (await call("GET", `${DOCS}/${scan.id}`)).body.document.read;
    expect(await read()).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_FAILED",
      mode: "FOUNDRY_FILE_READ_MODE_STANDARD",
      scanned: true,
      pages: 2,
    });
    const quote = async () =>
      (await call("GET", `${DOCS}/${scan.id}:deep-read`)).body.quote;
    expect(await quote()).toEqual({
      available: true,
      pages: 2,
      model: expect.any(String),
      estimateUsdMicros: "1160",
      maxUsdMicros: "4456",
    });
    // Only a scan is read with AI, and only an owner or admin asks.
    const terms = await uploaded("terms.pdf", TERMS);
    vi.setSystemTime(Date.now() + 2_000);
    expect(
      (await call("GET", `${DOCS}/${terms.id}:deep-read`)).body.quote,
    ).toMatchObject({
      available: false,
      unavailable: "FOUNDRY_DEEP_READ_UNAVAILABLE_NOT_SCANNED",
    });
    expect(
      (await call("POST", `${DOCS}/${scan.id}:deep-read`, {}, "usr_alan"))
        .status,
    ).toBe(403);

    const started = await call("POST", `${DOCS}/${scan.id}:deep-read`, {});
    expect(started.body.document.read).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_READING",
      mode: "FOUNDRY_FILE_READ_MODE_DEEP",
      scanned: true,
    });
    expect(await quote()).toMatchObject({
      available: false,
      existing: "FOUNDRY_FILE_READ_STATE_READING",
    });
    // Asking again while it reads changes nothing.
    expect(
      (await call("POST", `${DOCS}/${scan.id}:deep-read`, {})).body.document
        .read.mode,
    ).toBe("FOUNDRY_FILE_READ_MODE_DEEP");
    vi.setSystemTime(Date.now() + 4_000);
    expect(await read()).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_READY",
      mode: "FOUNDRY_FILE_READ_MODE_DEEP",
      pages: 2,
      usdMicros: "1160",
    });
    const text: string = (await call("GET", `${DOCS}/${scan.id}:content`)).body
      .text;
    expect(text.split("\f")).toHaveLength(2);
    expect(text).toMatch(/^ORDER FORM\nCustomer: Globex Corporation\n/);
    // Its load, which recorded it failed for good, reads its text now.
    await call("GET", `${O}/loads`);
    vi.setSystemTime(Date.now() + 10_000);
    expect(await extraction()).toMatchObject({ status: "extracted" });
    const usage = (await call("GET", "/v1/workspaces/ws_acme/foundry/usage"))
      .body.usage;
    expect(
      usage.tasks.find(
        (t: { task: string }) => t.task === "FOUNDRY_USAGE_TASK_DEEP_READS",
      ),
    ).toEqual({
      task: "FOUNDRY_USAGE_TASK_DEEP_READS",
      spentUsdMicros: "1160",
      reservedUsdMicros: "0",
      capUsdMicros: "10000000",
    });
  });

  it("says why a scan can't be read with AI, and refuses one once the workspace's AI is used up", async () => {
    const scan = await uploaded("scan.pdf", textPdf([[], []]));
    vi.setSystemTime(Date.now() + 2_000);
    const ask = () => call("POST", `${DOCS}/${scan.id}:deep-read`, {});
    const reason = (r: MockReply & { body: any }) =>
      r.body.details?.[0]?.reason;
    for (const [knob, unavailable] of [
      ["PROVIDER", "FOUNDRY_DEEP_READ_UNAVAILABLE_PROVIDER"],
      ["NO_MODEL", "FOUNDRY_DEEP_READ_UNAVAILABLE_NO_MODEL"],
      ["DISABLED", "FOUNDRY_DEEP_READ_UNAVAILABLE_DISABLED"],
    ]) {
      Object.assign(config, { deepReadUnavailable: knob });
      expect(
        (await call("GET", `${DOCS}/${scan.id}:deep-read`)).body.quote,
      ).toMatchObject({ available: false, unavailable });
      const refused = await ask();
      expect([refused.status, reason(refused)]).toEqual([
        400,
        "FOUNDRY_DEEP_READ_UNAVAILABLE",
      ]);
    }
    Object.assign(config, {
      deepReadUnavailable: undefined,
      aiUsedPermille: 1000,
    });
    const refused = await ask();
    expect([refused.status, reason(refused)]).toEqual([
      400,
      "FOUNDRY_AI_ALLOWANCE_USED",
    ]);
    // A deep read that finds no text fails for good, and may be asked again.
    Object.assign(config, { aiUsedPermille: 0, deepReadOutcome: "fail" });
    expect((await ask()).status).toBe(200);
    vi.setSystemTime(Date.now() + 4_000);
    expect(
      (await call("GET", `${DOCS}/${scan.id}`)).body.document.read,
    ).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_FAILED",
      mode: "FOUNDRY_FILE_READ_MODE_DEEP",
      error: { message: "Helix's AI found no text on any page" },
    });
    expect(
      (await call("GET", `${DOCS}/${scan.id}:deep-read`)).body.quote,
    ).toMatchObject({
      available: true,
      existing: "FOUNDRY_FILE_READ_STATE_FAILED",
    });
  });

  it("reads a PDF into the current load once its text is read", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "first",
    });
    vi.setSystemTime(Date.now() + 10_000);
    expect((await call("GET", O)).body.ontology.currentLoad).toBeTruthy();
    // Being read: the current load holds it, and waits for its text.
    const created = await call("POST", DOCS, {
      name: "terms.pdf",
      mediaType: "application/pdf",
      sizeBytes: String(TERMS.length),
      sha256: sha(TERMS),
      clientToken: "terms",
      setId: GENERAL,
    });
    const { document, upload } = created.body;
    await put(upload.url, TERMS, upload.headers);
    const done = await call("POST", `${DOCS}/${document.id}:complete`, {});
    expect(outcomes(done)).toEqual({ ont_acme_contracts: "READING" });
    expect(done.body.document.read).toMatchObject({
      kind: "FOUNDRY_READ_KIND_PDF",
      state: "FOUNDRY_FILE_READ_STATE_READING",
    });
    expect(
      (await call("GET", `${O}/documents?status=waiting`)).body.documents.map(
        (d: { name: string }) => d.name,
      ),
    ).toEqual(["terms.pdf"]);
    // Read, the ontology that reads its set reads it into its current load.
    vi.setSystemTime(Date.now() + 2_000);
    expect((await call("GET", O)).body.ontology.activeJob).toMatchObject({
      kind: "extract",
    });
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await call("GET", `${O}/documents/${document.id}`)).body.document
        .extraction,
    ).toMatchObject({ status: "extracted" });
    // Read at once, it is read as its upload completes, as text is.
    Object.assign(config, { documentReadMs: 0 });
    const more = await uploaded(
      "more.pdf",
      textPdf([["Initech LLC renews on 15 January 2027."]]),
    );
    expect(more.read).toMatchObject({
      state: "FOUNDRY_FILE_READ_STATE_READY",
      pages: 1,
    });
    expect((await call("GET", O)).body.ontology.activeJob).toMatchObject({
      kind: "extract",
    });
  });

  it("reads a load with its rules evaluated, and sweeps its rule breaks", async () => {
    Object.assign(config, { loadStepMs: 100 });
    await uploaded("contract.md", CONTRACT);
    const load = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "rules",
      })
    ).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/loads`);
    // The sweep at its end stored one record per invoice whose customer no
    // contract names: all but Globex's two and Initech's one.
    expect(
      (await read("ten_acme_contracts", count(FOUNDRY_NODES.Violation))).body,
    ).toEqual({ n: 62 });
    const reads = (r: unknown[], id = load.id) =>
      call("POST", `${O}/loads/${id}:read`, { readsJson: JSON.stringify(r) });
    const globex = { type: "Customer", id: "cus_GLOBEX01" };
    const r = await reads([
      { entity: globex },
      {
        explain: {
          pred: "relation:co_signed",
          args: [globex, { type: "Customer", id: "cus_INITECH2" }],
        },
      },
      { violations: { constraint: "invoice_under_contract", limit: 50 } },
      { entity: { type: "Customer", id: "nobody" } },
    ]);
    expect(r.status).toBe(200);
    const result = JSON.parse(r.body.resultJson);
    expect(contractErrors("read_result", result)).toEqual([]);
    expect(result.asked_at).toBe("2026-10-18");
    const [entity, explain, violations, unknown] = result.results;
    expect(entity.ok.flags.map((f: { name: string }) => f.name).sort()).toEqual(
      ["invoiced", "under_contract"],
    );
    expect(
      entity.ok.derived.map((f: { pred: string; args: { id: string }[] }) => [
        f.pred,
        f.args.map((a) => a.id),
      ]),
    ).toEqual([
      ["relation:co_signed", ["cus_GLOBEX01", "cus_INITECH2"]],
      ["relation:co_signed", ["cus_INITECH2", "cus_GLOBEX01"]],
    ]);
    expect(entity.ok.violations).toEqual([
      {
        constraint: "co_signed.self_loop",
        severity: "warn",
        entities: [globex],
        stored: false,
      },
    ]);
    expect(explain.ok.steps[explain.ok.root].via).toBe("rule:co_signers");
    // A property's evidence: each document quote stating a value of it,
    // with the value.
    const msa = { type: "Contract", id: "master services agreement" };
    const ev = JSON.parse(
      (
        await reads([
          { evidence: { entity: msa, prop: "signed_on" } },
          { evidence: { entity: msa } },
        ])
      ).body.resultJson,
    );
    expect(contractErrors("read_result", ev)).toEqual([]);
    expect(ev.results[0].ok.items).toEqual([
      expect.objectContaining({ kind: "quote", value: "2026-10-01" }),
    ]);
    expect(ev.results[1].ok.items).toEqual([]);
    // A full page of the 62 records, and where the next starts.
    expect(violations.ok.records).toHaveLength(50);
    expect(violations.ok.next).toBe(violations.ok.records[49].violation_key);
    expect(unknown.error.code).toBe("unknown_entity");
    // A pred told to fail.
    Object.assign(config, { readErrors: { "derived:invoiced": "budget" } });
    const told = JSON.parse(
      (await reads([{ entity: globex }])).body.resultJson,
    );
    expect(contractErrors("read_result", told)).toEqual([]);
    expect(told.results[0].ok.errors).toEqual([
      {
        pred: "derived:invoiced",
        code: "budget",
        message: expect.any(String),
        limit: 64,
      },
    ]);
    // As of a day, every read but view and evidence is refused current_only,
    // never read as of now; the result echoes the day.
    const dated = JSON.parse(
      (
        await call("POST", `${O}/loads/${load.id}:read`, {
          readsJson: JSON.stringify([
            { entity: globex },
            { evidence: { entity: msa, prop: "signed_on" } },
            { view: {} },
          ]),
          validAt: "2026-10-01",
        })
      ).body.resultJson,
    );
    expect(contractErrors("read_result", dated)).toEqual([]);
    expect(dated).toMatchObject({
      asked_at: "2026-10-18",
      valid_at: "2026-10-01",
    });
    expect(dated.results[0].error).toEqual({
      code: "current_only",
      message:
        "an entity read gives what rules derive now, so it can't answer as of 2026-10-01 (valid_at)",
    });
    expect(dated.results[1].ok.kind).toBe("evidence");
    expect(dated.results[2].ok.kind).toBe("view");
    expect(
      refusal(
        await call("POST", `${O}/loads/${load.id}:read`, {
          readsJson: JSON.stringify([{ view: {} }]),
          validAt: "2026-10-19",
        }),
      ),
    ).toEqual([
      400,
      "valid_at 2026-10-19 is after today (2026-10-18, UTC): no load records the future",
    ]);
    // Refusals, as the WFE's.
    expect(refusal(await reads([]))).toEqual([
      400,
      "readsJson must be a list of reads",
    ]);
    expect(refusal(await reads([{ violations: { constraint: 3 } }]))[0]).toBe(
      400,
    );
    expect(refusal(await reads([{ entity: globex }], "load_nope"))).toEqual([
      404,
      "load not found",
    ]);
    Object.assign(config, { ontologyDatabaseHidden: true });
    expect(refusal(await reads([{ entity: globex }]))).toEqual([
      403,
      "permission denied",
    ]);
  });
});

describe("review decisions", () => {
  const variant = Buffer.from(
    "# Variant contract\n\nGlobexx Corporation signed. The Agreement runs for 24 months.\n",
  );
  async function loaded(token: string) {
    const load = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: token,
      })
    ).body.load;
    vi.setSystemTime(Date.now() + 10_000);
    expect((await call("GET", `${O}/loads/${load.id}`)).body.load.status).toBe(
      "ready",
    );
    return tenantGraph("ten_acme_contracts").view(load.id);
  }
  const reviews = (g: Awaited<ReturnType<typeof loaded>>) =>
    [...g.nodes()].filter((n) => n.label === FOUNDRY_NODES.Review);

  it("suggests candidates; settles, keeps old data, reloads linked, and removes a decision", async () => {
    await uploaded("variant.md", variant);
    const old = await loaded("first");
    const rv = reviews(old)[0]!;
    expect(rv.props).toMatchObject({
      reason: "unresolved",
      type: "Customer",
      norm_name: "globexx corporation",
    });
    expect(rv.props.candidates).toContain("cus_GLOBEX01");
    // A name that matched no record counts on the load, not on the document.
    const counted = (await call("GET", `${O}/loads`)).body.loads[0].id;
    expect(
      (await call("GET", `${O}/loads/${counted}`)).body.load.documentSets,
    ).toMatchObject([{ read: 1, unresolved: "1" }]);
    const at = `${O}/reviews/${rv.props.review_key}:settle`;
    const saved = (
      await call("POST", at, {
        decision: { resolve: { entityKey: "cus_GLOBEX01" } },
      })
    ).body.decision;
    expect(saved).toMatchObject({
      kind: "resolve",
      type: "Customer",
      docId: expect.any(String),
      normName: "globexx corporation",
      entityKey: "cus_GLOBEX01",
    });
    // A name the load links to no one applies at once (contract 4.22.0): it
    // waits, and this load, read before names could be settled in place,
    // leaves it to the next load; its review stays.
    expect(saved.applied).toEqual({ status: "pending" });
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await call("GET", `${O}/review-decisions`)).body.decisions[0].applied,
    ).toEqual({
      status: "refused",
      reason: "not_replayed",
      at: expect.any(String),
    });
    expect(reviews(old)).toHaveLength(1);
    expect(
      [...old.nodes()].filter((n) => n.props.resolved_by === "user"),
    ).toHaveLength(0);
    const next = await loaded("next");
    expect(reviews(next)).toHaveLength(0);
    expect(
      [...next.nodes()].filter((n) => n.props.resolved_by === "user"),
    ).toHaveLength(1);
    expect(
      (await call("GET", `${O}/review-decisions`)).body.decisions,
    ).toHaveLength(1);
    // A review from an old load can no longer be settled.
    expect(
      (await call("POST", at, { decision: { resolve: { notInData: true } } }))
        .status,
    ).toBe(404);
    expect(
      (await call("DELETE", `${O}/review-decisions/${saved.id}`)).status,
    ).toBe(200);
    expect(reviews(await loaded("third"))).toHaveLength(1);
    expect(
      (await call("DELETE", `${O}/review-decisions/${saved.id}`)).status,
    ).toBe(404);
  });

  it("settles a batch: per item refusals by reason, another person's decision kept, whole-batch refusals", async () => {
    await uploaded("variant.md", variant);
    const g = await loaded("batch");
    const rv = reviews(g)[0]!;
    g.addNode(FOUNDRY_NODES.Review, {
      ...rv.props,
      review_key: "billed",
      reason: "prop_conflict",
      type: "Customer",
      entity_key: "cus_GLOBEX01",
      prop: "currency",
    } as never);
    const load = (await call("GET", `${O}/loads`)).body.loads[0].id;
    const batch = (items: unknown[], user = "usr_ada", expectOpen = true) =>
      call(
        "POST",
        `${O}/reviews:batchSettle`,
        { loadId: load, items, expectOpen },
        user,
      );
    const link = {
      reviewId: rv.props.review_key,
      decision: { resolve: { entityKey: "cus_GLOBEX01" } },
    };
    const gbp = { reviewId: "billed", decision: { prop: { text: "GBP" } } };
    // Whole-batch refusals, nothing saved.
    expect((await batch([])).status).toBe(400);
    expect(
      (
        await batch([
          link,
          { ...link, decision: { resolve: { notInData: true } } },
        ])
      ).status,
    ).toBe(400);
    expect(
      refusal(
        await call("POST", `${O}/reviews:batchSettle`, {
          loadId: "load_old",
          items: [link],
        }),
      ),
    ).toEqual([400, "another load became current: read the cards again"]);
    expect(decisions.get("ont_acme_contracts") ?? []).toHaveLength(0);
    // FULL and STALE per item, beside one saved.
    Object.assign(config, { valueDecisionsFull: true, settleRefusals: 1 });
    const first = await batch([
      link,
      gbp,
      { reviewId: "missing", decision: link.decision },
    ]);
    expect(
      first.body.results.map((r: any) => r.refused?.reason ?? "saved"),
    ).toEqual([
      "FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_STALE",
      "FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_FULL",
      "FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_NOT_FOUND",
    ]);
    Object.assign(config, { valueDecisionsFull: false });
    const saved = (await batch([link, gbp])).body.results;
    expect(saved.map((r: any) => r.decision?.decidedByUserId)).toEqual([
      "usr_ada",
      "usr_ada",
    ]);
    // Ada's own choice again is settled again; Alan (an admin) is told Ada
    // decided it, and her decision stands.
    expect((await batch([link])).body.results[0].decision.id).toBe(
      saved[0].decision.id,
    );
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    const alan = await batch(
      [{ ...link, decision: { resolve: { notInData: true } } }],
      "usr_alan",
    );
    expect(alan.body.results[0].refused).toMatchObject({
      reason: "FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_DECIDED",
      decided: { id: saved[0].decision.id, decidedByUserId: "usr_ada" },
    });
    expect(
      decisions
        .get("ont_acme_contracts")!
        .find((d) => d.id === saved[0].decision.id),
    ).toMatchObject({ entityKey: "cus_GLOBEX01" });
    // Without expect open, the last word wins, as a single settle does.
    const replaced = await batch(
      [{ ...link, decision: { resolve: { notInData: true } } }],
      "usr_alan",
      false,
    );
    expect(replaced.body.results[0].decision.decidedByUserId).toBe("usr_alan");
  });

  it("settles the current review after an unchanged reload retains the same review key", async () => {
    await uploaded("variant.md", variant);
    const old = await loaded("first");
    const next = await loaded("unchanged");
    const previous = reviews(old)[0]!;
    const current = reviews(next)[0]!;
    expect(current.id).not.toBe(previous.id);
    expect(current.props.review_key).toBe(previous.props.review_key);
    const settled = await call(
      "POST",
      `${O}/reviews/${current.props.review_key}:settle`,
      { decision: { resolve: { entityKey: "cus_GLOBEX01" } } },
    );
    expect(settled.status).toBe(200);
    expect(settled.body.decision).toMatchObject({
      kind: "resolve",
      entityKey: "cus_GLOBEX01",
    });
    expect(reviews(old)).toHaveLength(1);
    expect(reviews(next)).toHaveLength(1);
  });

  it("replaces a decision with not-in-data, with no duplicate and no link", async () => {
    await uploaded("variant.md", variant);
    const g = await loaded("first"),
      rv = reviews(g)[0]!;
    const at = `${O}/reviews/${rv.props.review_key}:settle`;
    const a = await call("POST", at, {
      decision: { resolve: { entityKey: "cus_GLOBEX01" } },
    });
    const b = await call("POST", at, {
      decision: { resolve: { notInData: true } },
    });
    expect(b.body.decision.id).toBe(a.body.decision.id);
    expect(b.body.decision.entityKey).toBeUndefined();
    const next = await loaded("next");
    expect(reviews(next)).toHaveLength(0);
    expect(
      [...next.nodes()].filter(
        (n) =>
          n.label === FOUNDRY_NODES.Mention &&
          n.props.surface === "Globexx Corporation",
      ),
    ).toHaveLength(0);
  });

  it("settles property conflicts without changing old evidence", async () => {
    await uploaded("contract.md", CONTRACT);
    await uploaded(
      "amendment.md",
      Buffer.from(
        "# Master services agreement\n\nGlobex Corporation signed. The Agreement runs for 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "prop_conflict")!;
    expect(typeof rv.props.values).toBe("string");
    const contract = g.find(
      "Contract",
      "norm_name",
      "master services agreement",
    )!;
    expect(contract.props.term_months).toBeUndefined();
    // term_months is an integer: the backend refuses any other kind, and a choice
    // that isn't one FoundryPropValue arm.
    for (const value of [
      { boolean: true },
      { text: "36" },
      { number: 36.5 },
      { integer: "36.5" },
      { integer: "9223372036854775808" },
      { integer: "36", text: "36" },
      36,
      [],
      {},
    ]) {
      expect(
        (
          await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
            decision: { prop: value },
          })
        ).status,
        JSON.stringify(value),
      ).toBe(400);
    }
    const saved = await call(
      "POST",
      `${O}/reviews/${rv.props.review_key}:settle`,
      { decision: { prop: { integer: "36" } } },
    );
    expect(saved.body.decision).toMatchObject({
      kind: "prop",
      type: "Contract",
      entityKey: "master services agreement",
      prop: "term_months",
      value: { integer: "36" },
    });
    // It joins the load's decisions, and waits for its job.
    expect(saved.body.decision.applied).toEqual({ status: "pending" });
    expect(contract.props.term_months).toBeUndefined();
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(contract.props.term_months).toBe(36);
    const next = await loaded("next");
    expect(
      next.find("Contract", "norm_name", "master services agreement")!.props
        .term_months,
    ).toBe(36);
    // From contract 4.14.0 a load given the decision lists the documents'
    // conflict too, which the decision settles.
    const kept = reviews(next).find((n) => n.props.reason === "prop_conflict");
    expect(kept?.props).toMatchObject({ prop: "term_months" });
    expect(
      JSON.parse(String(kept!.props.values))
        .map((v: { value: number }) => v.value)
        .sort(),
    ).toEqual(
      JSON.parse(String(rv.props.values))
        .map((v: { value: number }) => v.value)
        .sort(),
    );
    expect(
      [...next.nodes()].filter(
        (n) =>
          n.props.prop === "term_months" && n.label === FOUNDRY_NODES.Evidence,
      ),
    ).toHaveLength(2);
  });

  it("seeds an opt-in adjudicated review and undoes it on the next load", async () => {
    Object.assign(config, { documentLinked: "adjudicated" });
    await uploaded("variant.md", variant);
    const g = await loaded("first"),
      rv = reviews(g)[0]!;
    expect(rv.props.reason).toBe("adjudicated");
    expect(
      [...g.nodes()].some((n) => n.props.resolved_by === "adjudicated"),
    ).toBe(true);
    expect(
      (
        await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
          decision: { resolve: { notInData: true } },
        })
      ).status,
    ).toBe(200);
    const next = await loaded("next");
    expect(
      [...next.nodes()].some((n) => n.props.resolved_by === "adjudicated"),
    ).toBe(false);
    expect(reviews(next)).toHaveLength(0);
  });

  it("pages decisions with an opaque last-id token and no duplicates", async () => {
    await uploaded("variant.md", variant);
    const g = await loaded("first"),
      rv = reviews(g)[0]!;
    for (let i = 0; i < 101; i++) {
      const key = `review-${i}`;
      g.addNode(FOUNDRY_NODES.Review, {
        ...rv.props,
        review_key: key,
        norm_name: `variant ${i}`,
      });
      expect(
        (
          await call("POST", `${O}/reviews/${key}:settle`, {
            decision: { resolve: { notInData: true } },
          })
        ).status,
      ).toBe(200);
    }
    const first = (await call("GET", `${O}/review-decisions`)).body;
    expect(first.decisions).toHaveLength(100);
    expect(first.nextPageToken).toBe(first.decisions.at(-1).id);
    const last = (
      await call(
        "GET",
        `${O}/review-decisions?pageToken=${encodeURIComponent(first.nextPageToken)}`,
      )
    ).body;
    expect(last.decisions).toHaveLength(1);
    expect(last.nextPageToken).toBe("");
    expect(
      new Set(
        [...first.decisions, ...last.decisions].map(
          (d: { id: string }) => d.id,
        ),
      ).size,
    ).toBe(101);
  });

  it("guards membership, permissions, choice shape, review scope and candidate existence", async () => {
    await uploaded("variant.md", variant);
    const g = await loaded("first"),
      rv = reviews(g)[0]!;
    const at = `${O}/reviews/${rv.props.review_key}:settle`,
      body = { decision: { resolve: { notInData: true } } };
    for (const decision of [
      undefined,
      {},
      [],
      { resolve: { notInData: false } },
      { resolve: { entityKey: "" } },
      { resolve: { entityKey: "cus_GLOBEX01", notInData: true } },
      { resolve: { notInData: true }, prop: { boolean: false } },
      { prop: 2 },
      { prop: { number: 2, integer: "2" } },
    ])
      expect((await call("POST", at, { decision })).status).toBe(400);
    expect(
      refusal(
        await call("POST", at, {
          decision: { resolve: { entityKey: "missing" } },
        }),
      ),
    ).toEqual([400, "the chosen entity is not in this load"]);
    expect((await call("POST", at, body, "usr_alan")).status).toBe(403);
    expect(
      (await call("GET", `${O}/review-decisions`, undefined, "usr_alan"))
        .status,
    ).toBe(200);
    expect(
      (await call("POST", `${O}/reviews/missing:settle`, body)).status,
    ).toBe(404);
    const saved = (await call("POST", at, body)).body.decision;
    expect(
      (
        await call(
          "DELETE",
          `${O}/review-decisions/${saved.id}`,
          undefined,
          "usr_alan",
        )
      ).status,
    ).toBe(403);
    const elsewhere = O.replace("ws_acme", "ws_elsewhere");
    expect((await call("GET", `${elsewhere}/review-decisions`)).status).toBe(
      403,
    );
    // A token is a decision id: the backend lists what follows it, and refuses only
    // one longer than an id.
    expect(
      (await call("GET", `${O}/review-decisions?pageToken=unknown`)).status,
    ).toBe(200);
    expect(
      (await call("GET", `${O}/review-decisions?pageToken=${"x".repeat(27)}`))
        .status,
    ).toBe(400);
  });

  it("refuses as the backend does: no current load, no identity, a type or prop the version lacks", async () => {
    const body = { decision: { resolve: { notInData: true } } };
    expect(
      refusal(await call("POST", `${O}/reviews/any:settle`, body)),
    ).toEqual([400, "load the ontology before settling a review"]);
    await uploaded("variant.md", variant);
    const g = await loaded("first"),
      rv = reviews(g)[0]!;
    const settle = (props: Record<string, unknown>, decision: unknown) => {
      const key = `synthetic-${reviews(g).length}`;
      g.addNode(FOUNDRY_NODES.Review, {
        ...rv.props,
        ...props,
        review_key: key,
      } as never);
      return call("POST", `${O}/reviews/${key}:settle`, { decision });
    };
    expect(refusal(await settle({ type: "" }, body.decision))).toEqual([
      400,
      "this review is missing its identity; start a new load before settling it",
    ]);
    expect(refusal(await settle({ type: "Ghost" }, body.decision))).toEqual([
      400,
      "the review type is not in the loaded version",
    ]);
    expect(refusal(await settle({ doc_id: "" }, body.decision))).toEqual([
      400,
      "the review is missing its decision identity",
    ]);
    expect(
      refusal(await settle({ reason: "violation" }, body.decision)),
    ).toEqual([400, "this review kind cannot be settled"]);
    expect(
      refusal(await settle({ reason: "unverified" }, body.decision)),
    ).toEqual([400, "this review requires a release or a reject decision"]);
    const held = (key = "a".repeat(64)) => ({
      reason: "low_confidence",
      type: "",
      claim_key: key,
      suggested_link: "signed_with",
      statement: "{}",
    });
    const release = { release: { statementHash: "0".repeat(64) } };
    expect(refusal(await settle(held(""), release))).toEqual([
      400,
      "this review is missing its identity; start a new load before settling it",
    ]);
    expect(
      refusal(await settle({ ...held(), statement: "" }, release)),
    ).toEqual([
      400,
      "this review is missing its identity; start a new load before settling it",
    ]);
    expect(refusal(await settle(held(), release))).toEqual([
      400,
      "this claim reads differently now; reload the review and decide on what it says",
    ]);
    // A rejection is bound to what was read as an approval is, and is one
    // choice: never with another.
    expect(
      refusal(
        await settle(held(), { reject: { statementHash: "0".repeat(64) } }),
      ),
    ).toEqual([
      400,
      "this claim reads differently now; reload the review and decide on what it says",
    ]);
    for (const choice of [
      { reject: true },
      { reject: {} },
      { reject: { statementHash: "0".repeat(64) }, ...release },
      {
        reject: { statementHash: "0".repeat(64) },
        resolve: { notInData: true },
      },
    ])
      expect(
        (await settle(held(), choice)).status,
        JSON.stringify(choice),
      ).toBe(400);
    expect(
      refusal(
        await settle(
          { reason: "unresolved" },
          { reject: { statementHash: "0".repeat(64) } },
        ),
      ),
    ).toEqual([400, "this review requires a resolve decision"]);
    expect(refusal(await settle({ reason: "unresolved" }, release))).toEqual([
      400,
      "this review requires a resolve decision",
    ]);
    expect(refusal(await settle(held(), { release: true }))).toEqual([
      400,
      "choose a candidate, not in data, or a property value",
    ]);
    expect(
      refusal(
        await settle({ reason: "ambiguous" }, { prop: { integer: "1" } }),
      ),
    ).toEqual([400, "this review requires a resolve decision"]);
    const contract = (prop: string) => ({
      reason: "prop_conflict",
      type: "Contract",
      entity_key: "variant contract",
      prop,
    });
    expect(
      refusal(await settle(contract("ghost"), { prop: { text: "x" } })),
    ).toEqual([400, "the property is not in the loaded version"]);
    expect(
      refusal(await settle({ ...contract("signed_on") }, body.decision)),
    ).toEqual([400, "this review requires a prop decision"]);
  });

  it("checks a value against the prop's type, and takes null as a removal", async () => {
    await uploaded("variant.md", variant);
    const g = await loaded("first"),
      rv = reviews(g)[0]!;
    // A signed_on (date) conflict on the variant's Contract.
    g.addNode(FOUNDRY_NODES.Review, {
      ...rv.props,
      review_key: "dated",
      reason: "prop_conflict",
      type: "Contract",
      entity_key: "variant contract",
      prop: "signed_on",
    } as never);
    const at = `${O}/reviews/dated:settle`;
    for (const value of [
      { text: "2026-13-45" },
      { text: "2026-02-30" },
      { text: "2026-00" },
      { text: "2026-3" },
      { text: "14 March 2026" },
      { text: "" },
      { integer: "20260314" },
      { number: 20260314 },
    ])
      expect(
        refusal(await call("POST", at, { decision: { prop: value } })),
      ).toEqual([400, "the chosen value does not match the property's type"]);
    // A year or a month is a date; what's stored is what the engine keeps.
    for (const [value, kept] of [
      ["2026", "2026"],
      ["2026-03", "2026-03"],
      [" 2026-03-14 ", "2026-03-14"],
    ])
      expect(
        (await call("POST", at, { decision: { prop: { text: value } } })).body
          .decision.value,
      ).toEqual({ text: kept });
    // A string is trimmed, and a blank one refused.
    g.addNode(FOUNDRY_NODES.Review, {
      ...rv.props,
      review_key: "billed",
      reason: "prop_conflict",
      type: "Customer",
      entity_key: "cus_GLOBEX01",
      prop: "currency",
    } as never);
    const billed = `${O}/reviews/billed:settle`;
    expect(
      refusal(
        await call("POST", billed, { decision: { prop: { text: "   " } } }),
      ),
    ).toEqual([400, "the chosen value does not match the property's type"]);
    expect(
      (await call("POST", billed, { decision: { prop: { text: "  GBP " } } }))
        .body.decision.value,
    ).toEqual({ text: "GBP" });
    const removed = await call("POST", at, {
      decision: { prop: { null: null } },
    });
    expect(removed.body.decision).toMatchObject({
      kind: "prop",
      value: { null: null },
    });
    // The removal applies to this load at once, and to the next.
    const contract = g.find("Contract", "norm_name", "variant contract")!;
    contract.props.signed_on = "2026-01-01";
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(contract.props).not.toHaveProperty("signed_on");
    const next = await loaded("next");
    expect(
      next.find("Contract", "norm_name", "variant contract")!.props,
    ).not.toHaveProperty("signed_on");
  });

  it("keeps a decision a newer draft drops until that draft is made current", async () => {
    await uploaded("contract.md", CONTRACT);
    await uploaded(
      "amendment.md",
      Buffer.from(
        "# Master services agreement\n\nGlobex Corporation signed. The Agreement runs for 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "prop_conflict")!;
    // The mock's agent drafts from tables only: no Contract.
    Object.assign(config, { ontologyStepMs: 10 });
    expect((await call("POST", `${O}:generate`, {})).status).toBe(200);
    vi.setSystemTime(Date.now() + 50);
    expect(
      (await call("GET", `${O}/generations`)).body.generations[0].status,
    ).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
    // The loaded version still has it: the backend takes it.
    expect(
      (
        await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
          decision: { prop: { integer: "36" } },
        })
      ).status,
    ).toBe(200);
    const listed = async () =>
      (await call("GET", `${O}/review-decisions`)).body.decisions;
    expect(await listed()).toHaveLength(1);
    // Making the draft current drops what it doesn't take.
    const versions = (await call("GET", `${O}/versions`)).body.versions;
    const current = versions.find((v: { isCurrent: boolean }) => v.isCurrent);
    expect(
      (
        await call("POST", `${O}:set-current`, {
          versionId: versions[0].id,
          expectedCurrentVersionId: current.id,
        })
      ).status,
    ).toBe(200);
    expect(await listed()).toEqual([]);
  });

  it("lists only the quotes that disagree with a table's value, and a decision replaces it", async () => {
    await uploaded(
      "billing.md",
      Buffer.from(
        "# Billing terms\n\nGlobex Corporation is billed in GBP. Globex Corporation signed.\n",
      ),
    );
    await uploaded(
      "agrees.md",
      Buffer.from(
        "# Renewal\n\nGlobex Corporation is billed in USD. Globex Corporation renewed.\n",
      ),
    );
    const g = await loaded("first");
    const customer = g.find("Customer", "entity_key", "cus_GLOBEX01")!;
    // Rows win: the table's value stays.
    expect(customer.props.currency).toBe("usd");
    const conflicts = reviews(g).filter(
      (n) => n.props.reason === "prop_conflict",
    );
    expect(conflicts).toHaveLength(1);
    const rv = conflicts[0]!;
    expect(rv.props).toMatchObject({
      type: "Customer",
      entity_key: "cus_GLOBEX01",
      prop: "currency",
    });
    // The quote agreeing with the table is evidence, not a review value.
    expect(
      JSON.parse(String(rv.props.values)).map(
        (v: { value: string }) => v.value,
      ),
    ).toEqual(["GBP"]);
    const saved = await call(
      "POST",
      `${O}/reviews/${rv.props.review_key}:settle`,
      { decision: { prop: { text: "GBP" } } },
    );
    expect(saved.status).toBe(200);
    // This load is sent it at once, and the next reads it.
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(customer.props.currency).toBe("GBP");
    const next = await loaded("next");
    expect(
      next.find("Customer", "entity_key", "cus_GLOBEX01")!.props.currency,
    ).toBe("GBP");
    // From contract 4.14.0 its review is weighed without the decision: the
    // quote that disagrees with the table's value, listed in every load.
    const kept = reviews(next).filter(
      (n) => n.props.reason === "prop_conflict",
    );
    expect(kept).toHaveLength(1);
    expect(
      JSON.parse(String(kept[0]!.props.values)).map(
        (v: { value: string }) => v.value,
      ),
    ).toEqual(["GBP"]);
    // Removed, the table's value is back at once, and the review stays.
    const id = saved.body.decision.id;
    expect((await call("DELETE", `${O}/review-decisions/${id}`)).status).toBe(
      200,
    );
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(
      next.find("Customer", "entity_key", "cus_GLOBEX01")!.props.currency,
    ).toBe("usd");
    expect(
      reviews(next).filter((n) => n.props.reason === "prop_conflict"),
    ).toHaveLength(1);
  });

  it("lists an adjudicated review's choice only", async () => {
    Object.assign(config, { documentLinked: "adjudicated" });
    await uploaded("variant.md", variant);
    const rv = reviews(await loaded("first"))[0]!;
    expect(rv.props).toMatchObject({
      reason: "adjudicated",
      entity_key: "cus_GLOBEX01",
      candidates: ["cus_GLOBEX01"],
    });
  });

  it("lists a legal form review's choice only, and settles it by a name", async () => {
    Object.assign(config, { documentLinked: "legal_form" });
    await uploaded("variant.md", variant);
    const g = await loaded("first"),
      rv = reviews(g)[0]!;
    expect(rv.props).toMatchObject({
      reason: "legal_form",
      entity_key: "cus_GLOBEX01",
      candidates: ["cus_GLOBEX01"],
    });
    expect(
      [...g.nodes()].some((n) => n.props.resolved_by === "legal_form"),
    ).toBe(true);
    const key = String(rv.props.review_key);
    const settled = await call("POST", `${O}/reviews/${key}:settle`, {
      decision: { resolve: { notInData: true } },
    });
    expect(settled.status).toBe(200);
  });

  // Contract 4.13.0's links, each with a review that names its row only
  // and, as no model judged it, no confidence.
  it.each(["part_name", "own_name"] as const)(
    "links a name by %s with its review, keeps the link as a person's or undoes it",
    async (linked) => {
      Object.assign(config, { documentLinked: linked });
      await uploaded("variant.md", variant);
      const g = await loaded("first"),
        rv = reviews(g)[0]!;
      expect(rv.props).toMatchObject({
        reason: linked,
        type: "Customer",
        norm_name: "globexx corporation",
        entity_key: "cus_GLOBEX01",
        candidates: ["cus_GLOBEX01"],
      });
      expect(rv.props).not.toHaveProperty("confidence");
      const by = (load: typeof g, how: string) =>
        [...load.nodes()].some((n) => n.props.resolved_by === how);
      expect(by(g, linked)).toBe(true);
      const settle = (resolve: object) =>
        call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
          decision: { resolve },
        });
      // Kept: the next load's link is the person's, with no review.
      const kept = await settle({ entityKey: "cus_GLOBEX01" });
      expect(kept.status).toBe(200);
      const next = await loaded("kept");
      expect([by(next, linked), by(next, "user")]).toEqual([false, true]);
      expect(reviews(next)).toHaveLength(0);
      // Overturned: the load after leaves the name unlinked.
      await call("DELETE", `${O}/review-decisions/${kept.body.decision.id}`);
      const again = await loaded("again");
      expect(by(again, linked)).toBe(true);
      const undo = reviews(again)[0]!;
      expect(
        (
          await call("POST", `${O}/reviews/${undo.props.review_key}:settle`, {
            decision: { resolve: { notInData: true } },
          })
        ).status,
      ).toBe(200);
      const last = await loaded("undone");
      expect([by(last, linked), by(last, "user")]).toEqual([false, false]);
      expect(reviews(last)).toHaveLength(0);
    },
  );

  it.each(["part_name", "own_name"] as const)(
    "keeps a claim approved at a %s end held, in the engine's word, beside the name's review",
    async (weak) => {
      Object.assign(config, { documentHeld: weak });
      await uploaded(
        "variant.md",
        Buffer.from(
          "# Hedged deal\n\nReportedly, Globex Corporation may have signed.\n",
        ),
      );
      const g = await loaded("first");
      const rv = reviews(g).find((n) => n.props.reason === "low_confidence")!;
      const name = reviews(g).find((n) => n.props.reason === weak)!;
      expect(name.props).toMatchObject({
        type: "Customer",
        norm_name: "globex corporation",
        candidates: ["cus_GLOBEX01"],
        // At the name, as the engine writes it, not at the claim's sentence.
        quote: "Globex Corporation",
        section: rv.props.section,
      });
      expect(Number(name.props.start)).toBeGreaterThan(Number(rv.props.start));
      const statementHash = createHash("sha256")
        .update(`signed_with\u001f${String(rv.props.statement)}`)
        .digest("hex");
      await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { release: { statementHash } },
      });
      vi.setSystemTime(Date.now() + 10_000);
      const [d] = (await call("GET", `${O}/review-decisions`)).body.decisions;
      expect(d.applied).toEqual({
        status: "refused",
        reason: weak,
        at: expect.any(String),
      });
      expect(
        reviews(g).filter((n) => n.props.reason === "low_confidence"),
      ).toHaveLength(1);
    },
  );

  it("applies an approval of a held claim to the current load at once", async () => {
    const hedged = Buffer.from(
      "# Hedged deal\n\nGlobex Corporation may have signed.\n",
    );
    await uploaded("variant.md", hedged);
    const g = await loaded("first");
    const held = () =>
      reviews(g).filter((n) => n.props.reason === "low_confidence");
    const rv = held()[0]!;
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    const approve = () =>
      call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { release: { statementHash } },
      });
    const listed = async () =>
      (await call("GET", `${O}/review-decisions`)).body.decisions;
    const facts = () =>
      [...g.nodes()].filter(
        (n) =>
          n.label === FOUNDRY_NODES.Evidence && n.props.link === "signed_with",
      );
    const document = async () =>
      (await call("GET", `${O}/documents`)).body.documents.find(
        (d: { name: string }) => d.name === "variant.md",
      ).extraction;
    expect(await document()).toMatchObject({ facts: 0, reviews: 1 });
    const cost = (await document()).usdMicros;

    // It joins the load's decisions, and waits for its job.
    const saved = (await approve()).body.decision;
    expect(saved.applied).toEqual({ status: "pending" });
    expect((await listed())[0].applied).toEqual({ status: "pending" });
    expect(held()).toHaveLength(1);
    expect(facts()).toHaveLength(0);
    // Taken back before the job ran, it is written nowhere.
    await call("DELETE", `${O}/review-decisions/${saved.id}`);
    vi.setSystemTime(Date.now() + 10_000);
    expect(await listed()).toEqual([]);
    expect(held()).toHaveLength(1);

    // Approved again: a job's step later the claim is a fact of the same
    // load, its review gone, and the document counts it.
    const section = [...g.nodes()].find(
      (n) =>
        n.label === FOUNDRY_NODES.Section &&
        n.props.doc_id === rv.props.doc_id &&
        n.props.ordinal === rv.props.section,
    )!;
    Object.assign(section.props, {
      model: "commit-extractor",
      verifier: "commit-verifier",
      prompt_version: "6",
    });
    const again = (await approve()).body.decision;
    vi.setSystemTime(Date.now() + 10_000);
    const [written] = await listed();
    expect(written.id).toBe(again.id);
    expect(written.applied).toEqual({
      status: "written",
      at: expect.any(String),
      takesBack: true,
    });
    expect(held()).toHaveLength(0);
    expect(facts()).toHaveLength(1);
    expect(facts()[0]!.props).toMatchObject({
      doc_id: rv.props.doc_id,
      quote: "Globex Corporation may have signed.",
      confidence: 0.72,
    });
    // Contract 4.17.0: written from what the load keeps, its quote names the
    // model work the commit recorded for its section (set apart here from
    // the workspace's models), and costs nothing.
    expect(facts()[0]!.props).toMatchObject({
      model: "commit-extractor",
      verifier: "commit-verifier",
      prompt_version: "6",
    });
    expect(await document()).toMatchObject({
      facts: 1,
      reviews: 0,
      usdMicros: cost,
    });
    // Its review is gone, so it can't be approved twice.
    expect(refusal(await approve())).toEqual([
      404,
      "review not found in the current load",
    ]);

    // A later load copies the decision, and its commit says what became of it.
    const next = await loaded("next");
    expect(reviews(next).filter((n) => n.props.claim_key)).toHaveLength(0);
    expect((await listed())[0].applied).toMatchObject({ status: "written" });
  });

  // Contract 4.17.0: the load holds the claim's document with other text
  // than a resend sends, so the engine refuses the approval in place, writes
  // nothing and spends nothing; a new load reads the text afresh and writes it.
  it("refuses an approval in place as document_changed, and a new load writes it", async () => {
    Object.assign(config, { documentChanged: true });
    await uploaded(
      "variant.md",
      Buffer.from("# Hedged deal\n\nGlobex Corporation may have signed.\n"),
    );
    const g = await loaded("first");
    const held = () =>
      reviews(g).filter((n) => n.props.reason === "low_confidence");
    const rv = held()[0]!;
    const document = async () =>
      (await call("GET", `${O}/documents`)).body.documents.find(
        (d: { name: string }) => d.name === "variant.md",
      ).extraction;
    const before = await document();
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
      decision: { release: { statementHash } },
    });
    vi.setSystemTime(Date.now() + 10_000);
    const listed = async () =>
      (await call("GET", `${O}/review-decisions`)).body.decisions;
    expect((await listed())[0].applied).toEqual({
      status: "refused",
      reason: "document_changed",
      at: expect.any(String),
    });
    expect(held()).toHaveLength(1);
    expect(await document()).toEqual(before);
    const next = await loaded("next");
    expect(
      reviews(next).filter((n) => n.props.reason === "low_confidence"),
    ).toHaveLength(0);
    expect((await listed())[0].applied).toMatchObject({ status: "written" });
  });

  it("approves a claim held as a conflict only on a link that holds one value, where it replaces what the link held", async () => {
    Object.assign(config, { documentHeld: "conflict" });
    await uploaded(
      "variant.md",
      Buffer.from(
        "# Hedged deal\n\nInitech LLC signed. Globex Corporation may have signed.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "conflict")!;
    expect(rv.props).toMatchObject({
      suggested_link: "signed_with",
      claim_key: expect.any(String),
      statement: expect.any(String),
    });
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    const approve = () =>
      call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { release: { statementHash } },
      });
    const signedWith = (load: typeof g) => {
      const deal = load.find("Contract", "norm_name", "hedged deal")!;
      return [...load.graph.edges.values()]
        .filter((e) => e.label === "signed_with" && e.from === deal.id)
        .map((e) => String(load.node(e.to)!.props.entity_key))
        .sort();
    };
    const quotes = (load: typeof g) =>
      [...load.nodes()]
        .filter(
          (n) =>
            n.label === FOUNDRY_NODES.Evidence &&
            n.props.link === "signed_with",
        )
        .map((n) => String(n.props.quote))
        .sort();
    expect(signedWith(g)).toEqual(["cus_INITECH2"]);
    // signed_with holds many here: a conflict is a property that differs,
    // which no approval changes, so neither an approval nor a rejection.
    expect(refusal(await approve())).toEqual([
      400,
      "this claim conflicts with a property of a fact the graph holds; only a conflict on a link that holds one value can be approved",
    ]);
    expect(
      (
        await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
          decision: { reject: { statementHash } },
        })
      ).status,
    ).toBe(400);
    expect((await call("GET", `${O}/review-decisions`)).body.decisions).toEqual(
      [],
    );

    // Where it holds one value, the approval decides the link: Globex
    // replaces Initech LLC, whose quote stays as evidence.
    Object.assign(config, { oneValuedLinks: ["signed_with"] });
    expect((await approve()).status).toBe(200);
    vi.setSystemTime(Date.now() + 10_000);
    const [d] = (await call("GET", `${O}/review-decisions`)).body.decisions;
    expect(d.applied).toEqual({
      status: "written",
      at: expect.any(String),
      takesBack: true,
    });
    expect(reviews(g).filter((n) => n.props.reason === "conflict")).toEqual([]);
    expect(signedWith(g)).toEqual(["cus_GLOBEX01"]);
    expect(quotes(g)).toEqual([
      "Globex Corporation may have signed.",
      "Initech LLC signed.",
    ]);

    // A new load given the approval holds the same.
    const next = await loaded("next");
    expect(signedWith(next)).toEqual(["cus_GLOBEX01"]);
    expect(quotes(next)).toEqual(quotes(g));
    expect(reviews(next).filter((n) => n.props.reason === "conflict")).toEqual(
      [],
    );
  });

  it("refuses an approval of a statement whose place another shares, and takes its reject", async () => {
    Object.assign(config, { documentHeld: "differs" });
    await uploaded(
      "variant.md",
      Buffer.from("# Hedged deal\n\nGlobex Corporation may have signed.\n"),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "low_confidence")!;
    // Another review of its claim, at its place, states something else.
    expect(
      reviews(g).filter(
        (n) =>
          n.props.claim_key === rv.props.claim_key &&
          n.props.start === rv.props.start &&
          n.props.statement !== rv.props.statement,
      ),
    ).toHaveLength(1);
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    const settle = (decision: object) =>
      call("POST", `${O}/reviews/${rv.props.review_key}:settle`, { decision });
    // An approval names the place, not the statement: refused as the
    // backend refuses it, in its words, and nothing is saved or sent.
    expect(refusal(await settle({ release: { statementHash } }))).toEqual([
      400,
      "another held statement shares this one's claim and place in its document, and an approval names the place, not the statement: " +
        "none of them can be approved in this load, and a reject rejects every statement of the claim at this place",
    ]);
    const batch = await call("POST", `${O}/reviews:batchSettle`, {
      loadId: g.load,
      items: [
        {
          reviewId: rv.props.review_key,
          decision: { release: { statementHash } },
        },
      ],
    });
    expect(batch.body.results[0].refused).toMatchObject({
      reason: "FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_INVALID",
      message: expect.stringContaining("none of them can be approved"),
    });
    expect((await call("GET", `${O}/review-decisions`)).body.decisions).toEqual(
      [],
    );
    // A reading that no longer reads as the person saw it is stale first.
    expect(
      refusal(await settle({ release: { statementHash: "0".repeat(64) } }))[1],
    ).toMatch(/reads differently now/);
    // A reject is taken: it rejects every statement of the claim there.
    expect((await settle({ reject: { statementHash } })).status).toBe(200);
    expect(
      (await call("GET", `${O}/review-decisions`)).body.decisions,
    ).toMatchObject([{ kind: "reject", claimKey: rv.props.claim_key }]);
  });

  it("ranks one link's approvals by when each was first approved, in place as in a new load", async () => {
    // Refused first: neither is written yet.
    Object.assign(config, {
      documentHeld: "refused",
      oneValuedLinks: ["signed_with"],
    });
    await uploaded(
      "variant.md",
      Buffer.from(
        "# Hedged deal\n\nGlobex Corporation and Initech may have signed.\n",
      ),
    );
    const g = await loaded("first");
    const held = (name: string) =>
      reviews(g).find(
        (n) =>
          n.props.reason === "low_confidence" &&
          String(n.props.statement).includes(name),
      )!;
    const approve = async (name: string) => {
      const rv = held(name);
      const statementHash = createHash("sha256")
        .update(`signed_with\u001f${String(rv.props.statement)}`)
        .digest("hex");
      const { body } = await call(
        "POST",
        `${O}/reviews/${rv.props.review_key}:settle`,
        { decision: { release: { statementHash } } },
      );
      // A job's step later a read applies it.
      vi.setSystemTime(Date.now() + 10_000);
      await call("GET", `${O}/review-decisions`);
      return body.decision;
    };
    const signedWith = (load: typeof g) => {
      const deal = load.find("Contract", "norm_name", "hedged deal")!;
      return [...load.graph.edges.values()]
        .filter((e) => e.label === "signed_with" && e.from === deal.id)
        .map((e) => String(load.node(e.to)!.props.entity_key));
    };
    const globex = await approve("Globex");
    Object.assign(config, { documentHeld: undefined });
    // Initech, approved later, is written and holds the link.
    await approve("Initech");
    expect(signedWith(g)).toEqual(["cus_INITECH2"]);
    // Globex approved again keeps when it was first approved, and by whom,
    // as the backend does: written now, it is the older approval, so its
    // quote is evidence and Initech keeps the link.
    const again = await approve("Globex");
    expect(again).toMatchObject({
      id: globex.id,
      decidedAt: globex.decidedAt,
      decidedByUserId: globex.decidedByUserId,
    });
    expect(held("Globex")).toBeUndefined();
    expect(signedWith(g)).toEqual(["cus_INITECH2"]);
    expect(
      [...g.nodes()].filter(
        (n) =>
          n.label === FOUNDRY_NODES.Evidence &&
          n.props.quote === "Globex Corporation and Initech may have signed.",
      ),
    ).toHaveLength(2);
    // A new load given both holds the same.
    expect(signedWith(await loaded("next"))).toEqual(["cus_INITECH2"]);
  });

  it("binds an approval to its claim under the key a rebuild gave it, as the engine and the backend do", async () => {
    Object.assign(config, { documentHeld: "refused" });
    await uploaded(
      "variant.md",
      Buffer.from("# Hedged deal\n\nGlobex Corporation may have signed.\n"),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "low_confidence")!;
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    const settle = async (choice: "release" | "reject") => {
      const { body } = await call(
        "POST",
        `${O}/reviews/${rv.props.review_key}:settle`,
        { decision: { [choice]: { statementHash } } },
      );
      vi.setSystemTime(Date.now() + 10_000);
      await call("GET", `${O}/review-decisions`);
      return body.decision;
    };
    const listed = async () =>
      (await call("GET", `${O}/review-decisions`)).body.decisions;
    const first = await settle("release");
    expect((await listed())[0].applied).toMatchObject({ status: "refused" });
    // A rebuild keys the sentence otherwise: its review, here, the same.
    const moved = "f".repeat(64);
    rv.props.claim_key = moved;
    // Approved at the new key: the decision approved again, under it.
    const again = await settle("release");
    expect(again).toMatchObject({
      id: first.id,
      decidedAt: first.decidedAt,
      claimKey: moved,
    });
    expect(await listed()).toHaveLength(1);
    // Rejected there: no approval of the claim is left, and none waits.
    rv.props.claim_key = "e".repeat(64);
    const no = await settle("reject");
    expect(no).toMatchObject({ kind: "reject", claimKey: "e".repeat(64) });
    expect((await listed()).map((d: { kind: string }) => d.kind)).toEqual([
      "reject",
    ]);
    // Approved after all, under yet another key: the rejection goes.
    rv.props.claim_key = "d".repeat(64);
    Object.assign(config, { documentHeld: undefined });
    await settle("release");
    expect(
      (await listed()).map((d: { kind: string; applied?: unknown }) => [
        d.kind,
        d.applied,
      ]),
    ).toEqual([
      [
        "release",
        { status: "written", at: expect.any(String), takesBack: true },
      ],
    ]);
  });

  it("writes an approval saved under the key the claim had, by its place and statement", async () => {
    await uploaded(
      "variant.md",
      Buffer.from("# Hedged deal\n\nGlobex Corporation may have signed.\n"),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "low_confidence")!;
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
      decision: { release: { statementHash } },
    });
    // The load's review is keyed otherwise before the job runs.
    rv.props.claim_key = "f".repeat(64);
    vi.setSystemTime(Date.now() + 10_000);
    const [d] = (await call("GET", `${O}/review-decisions`)).body.decisions;
    expect(d.applied).toMatchObject({ status: "written" });
    expect(
      reviews(g).filter((n) => n.props.reason === "low_confidence"),
    ).toHaveLength(0);
  });

  it.each([
    ["the older approval's document first", ["a-older.md", "b-newer.md"]],
    ["the newer approval's document first", ["b-newer.md", "a-older.md"]],
  ])(
    "holds a one-valued link for the newer of two approvals in two documents, %s",
    async (_, order) => {
      Object.assign(config, { oneValuedLinks: ["signed_with"] });
      const text: Record<string, string> = {
        "a-older.md": "# Deal\n\nInitech may have signed.\n",
        "b-newer.md": "# Deal\n\nGlobex Corporation may have signed.\n",
      };
      for (const name of order) await uploaded(name, Buffer.from(text[name]!));
      const g = await loaded("first");
      const approve = async (name: string) => {
        const rv = reviews(g).find(
          (n) =>
            n.props.reason === "low_confidence" &&
            String(n.props.statement).includes(name),
        )!;
        const statementHash = createHash("sha256")
          .update(`signed_with\u001f${String(rv.props.statement)}`)
          .digest("hex");
        await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
          decision: { release: { statementHash } },
        });
        vi.setSystemTime(Date.now() + 10_000);
        await call("GET", `${O}/review-decisions`);
      };
      await approve("Initech");
      await approve("Globex");
      const signedWith = (load: typeof g) => {
        const deal = load.find("Contract", "norm_name", "deal")!;
        return [...load.graph.edges.values()]
          .filter((e) => e.label === "signed_with" && e.from === deal.id)
          .map((e) => String(load.node(e.to)!.props.entity_key));
      };
      expect(signedWith(g)).toEqual(["cus_GLOBEX01"]);
      expect(signedWith(await loaded("next"))).toEqual(["cus_GLOBEX01"]);
    },
  );

  it.each([
    ["the approved document first", ["a-held.md", "b-plain.md"]],
    ["the plain document first", ["b-plain.md", "a-held.md"]],
  ])(
    "holds a one-valued link's approval against another document's statement, %s",
    async (_, order) => {
      Object.assign(config, { oneValuedLinks: ["signed_with"] });
      const text: Record<string, string> = {
        "a-held.md": "# Deal\n\nInitech may have signed.\n",
        "b-plain.md": "# Deal\n\nGlobex Corporation signed.\n",
      };
      for (const name of order) await uploaded(name, Buffer.from(text[name]!));
      const g = await loaded("first");
      const rv = reviews(g).find((n) => n.props.reason === "low_confidence")!;
      const statementHash = createHash("sha256")
        .update(`signed_with\u001f${String(rv.props.statement)}`)
        .digest("hex");
      await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { release: { statementHash } },
      });
      vi.setSystemTime(Date.now() + 10_000);
      await call("GET", `${O}/review-decisions`);
      const signedWith = (load: typeof g) => {
        const deal = load.find("Contract", "norm_name", "deal")!;
        return [...load.graph.edges.values()]
          .filter((e) => e.label === "signed_with" && e.from === deal.id)
          .map((e) => String(load.node(e.to)!.props.entity_key));
      };
      expect(signedWith(g)).toEqual(["cus_INITECH2"]);
      expect(signedWith(await loaded("next"))).toEqual(["cus_INITECH2"]);
    },
  );

  it("says why the current load kept an approved claim held", async () => {
    Object.assign(config, { documentHeld: "legal_form" });
    await uploaded(
      "variant.md",
      Buffer.from("# Hedged deal\n\nGlobex Corporation may have signed.\n"),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "low_confidence")!;
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
      decision: { release: { statementHash } },
    });
    vi.setSystemTime(Date.now() + 10_000);
    const [d] = (await call("GET", `${O}/review-decisions`)).body.decisions;
    expect(d.applied).toEqual({
      status: "refused",
      reason: "legal_form",
      at: expect.any(String),
    });
    expect(
      reviews(g).filter((n) => n.props.reason === "low_confidence"),
    ).toHaveLength(1);
    // A name the load links already (here by its legal form) is the next
    // load's: the engine keeps that link in place, so nothing is applied.
    const name = reviews(g).find((n) => n.props.reason === "legal_form")!;
    const resolved = (
      await call("POST", `${O}/reviews/${name.props.review_key}:settle`, {
        decision: { resolve: { notInData: true } },
      })
    ).body.decision;
    expect(resolved.applied).toBeUndefined();
  });

  it("keeps how the review queue drew a decision, and labels that measure precision", async () => {
    await uploaded("contract.md", CONTRACT);
    await uploaded(
      "variant.md",
      Buffer.from(
        "# Hedged deal\n\nGlobex Corporation and Initech may have signed.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "low_confidence")!;
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    const at = `${O}/reviews/${rv.props.review_key}:settle`;
    const labels = async (user = "usr_ada") =>
      (await call("GET", `${O}/review-labels`, undefined, user)).body.labels;
    // A draw the backend doesn't know is refused, and nothing is saved.
    expect(
      refusal(
        await call("POST", at, {
          decision: { release: { statementHash } },
          drawn: "lucky",
        }),
      ),
    ).toEqual([400, 'drawn must be ranked or random, not "lucky"']);
    expect(await labels()).toEqual([]);
    // Drawn at random: the decision says so, and is a label of the claim,
    // with the score its review was read at.
    const approved = (
      await call("POST", at, {
        decision: { release: { statementHash } },
        drawn: "random",
      })
    ).body.decision;
    expect(approved.drawn).toBe("random");
    expect(await labels()).toMatchObject([
      {
        drawn: "random",
        verdict: "right",
        docId: rv.props.doc_id,
        claimKey: rv.props.claim_key,
        claimSection: rv.props.section,
        statementHash,
        link: "signed_with",
        confidence: rv.props.confidence,
        decisionId: approved.id,
        decidedByUserId: "usr_ada",
      },
    ]);
    expect(
      (await call("GET", `${O}/review-decisions`)).body.decisions[0].drawn,
    ).toBe("random");

    // An accepted fact's quote, labelled as the load holds it.
    const graph = tenantGraph("ten_acme_contracts");
    const quote = [...g.nodes()].find(
      (n) =>
        n.label === FOUNDRY_NODES.Evidence &&
        typeof n.props.doc_id === "string" &&
        typeof n.props.fact_key === "string" &&
        Number(n.props.confidence) >= 0.9,
    )!;
    const section = graph.nodes.get(
      (graph.outgoing.get(quote.id) || [])
        .map((e) => graph.edges.get(e)!)
        .find((e) => e.label === "FOUNDRY_FROM_SECTION")!.to,
    )!.props.ordinal as number;
    const fact = {
      docId: quote.props.doc_id,
      section,
      start: quote.props.start,
      end: quote.props.end,
      factKey: quote.props.fact_key,
    };
    const label = (body: unknown, user = "usr_ada") =>
      call("POST", `${O}/review-labels`, body, user);
    const wrong = (await label({ fact, verdict: "wrong", drawn: "random" }))
      .body.label;
    expect(wrong).toMatchObject({
      drawn: "random",
      verdict: "wrong",
      factKey: quote.props.fact_key,
      link: quote.props.link,
      confidence: quote.props.confidence,
    });
    // Said again: the same label.
    expect(
      (await label({ fact, verdict: "right", drawn: "random" })).body.label,
    ).toMatchObject({ id: wrong.id, verdict: "right" });
    expect(
      refusal(
        await label({
          fact: { ...fact, section: section + 1 },
          verdict: "right",
          drawn: "random",
        }),
      ),
    ).toEqual([404, "the current load holds no such quote of the fact"]);
    expect(
      (await label({ fact, verdict: "maybe", drawn: "random" })).status,
    ).toBe(400);
    // A member settles nothing, and labels nothing.
    expect(
      (await label({ fact, verdict: "right", drawn: "random" }, "usr_alan"))
        .status,
    ).toBe(403);

    // A second person re-checks: the decision, or the label, of another.
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    expect(
      refusal(
        await label({
          decisionId: approved.id,
          verdict: "right",
          drawn: "recheck",
        }),
      ),
    ).toEqual([
      400,
      "a re-check is another person's word, not the decision's own",
    ]);
    expect(
      (
        await label(
          { decisionId: approved.id, verdict: "wrong", drawn: "recheck" },
          "usr_alan",
        )
      ).body.label,
    ).toMatchObject({
      drawn: "recheck",
      verdict: "wrong",
      against: "right",
      decisionId: approved.id,
      confidence: rv.props.confidence,
    });
    // Ada's label of the fact, by its id: against what it says.
    expect(
      (
        await label(
          { labelId: wrong.id, verdict: "wrong", drawn: "recheck" },
          "usr_alan",
        )
      ).body.label,
    ).toMatchObject({
      drawn: "recheck",
      against: "right",
      factKey: quote.props.fact_key,
      link: quote.props.link,
    });
    expect(
      refusal(
        await label({ labelId: wrong.id, verdict: "right", drawn: "recheck" }),
      ),
    ).toEqual([
      400,
      "a re-check is another person's word, not the label's own",
    ]);
    // A fact is labelled when drawn, never re-checked by itself; a decision
    // or a label is re-checked, never drawn.
    expect(
      refusal(await label({ fact, verdict: "right", drawn: "recheck" })),
    ).toEqual([400, "a claim the load holds is labelled when drawn at random"]);
    expect(
      refusal(
        await label({
          decisionId: approved.id,
          verdict: "wrong",
          drawn: "random",
        }),
      ),
    ).toEqual([400, "a decision or a label is re-checked, never drawn"]);
    // A re-check stands: the same person drawing the claim later can't
    // replace it with a random label.
    expect(
      refusal(
        await label({ fact, verdict: "wrong", drawn: "random" }, "usr_alan"),
      ),
    ).toEqual([400, "you have re-checked this claim; that word stands"]);
    // A held claim someone decided, drawn at random: labelled from its
    // review, its decision left as it is.
    const other = reviews(g).find(
      (n) =>
        n.props.reason === "low_confidence" &&
        n.props.review_key !== rv.props.review_key,
    );
    expect(other).toBeDefined();
    const held = (
      await label(
        {
          reviewId: other!.props.review_key,
          verdict: "right",
          drawn: "random",
        },
        "usr_alan",
      )
    ).body.label;
    expect(held).toMatchObject({
      drawn: "random",
      claimKey: other!.props.claim_key,
      link: "signed_with",
    });
    // One who labelled the claim at random re-checks no one's word on it.
    const otherHash = createHash("sha256")
      .update(`signed_with\u001f${String(other!.props.statement)}`)
      .digest("hex");
    const rejected = (
      await call("POST", `${O}/reviews/${other!.props.review_key}:settle`, {
        decision: { reject: { statementHash: otherHash } },
      })
    ).body.decision;
    expect(
      refusal(
        await label(
          { decisionId: rejected.id, verdict: "right", drawn: "recheck" },
          "usr_alan",
        ),
      ),
    ).toEqual([
      400,
      "you have labelled this claim already; a re-check is another person's",
    ]);
    expect(
      refusal(
        await label({ reviewId: "nope", verdict: "right", drawn: "random" }),
      ),
    ).toEqual([404, "review not found in the current load"]);
  });

  it("seeds random labels of a band, and refuses the next settles, for the walkthrough's tests", async () => {
    const labels = async () =>
      (await call("GET", `${O}/review-labels`)).body.labels as {
        id: string;
        confidence: number;
        verdict: string;
        claimStart: number;
        decidedByUserId: string;
      }[];
    Object.assign(config, {
      seedReviewLabels: { band: "0.7", right: 3, wrong: 1 },
    });
    // No current load: nothing is seeded.
    expect(await labels()).toEqual([]);
    await uploaded(
      "variant.md",
      Buffer.from("# Hedged deal\n\nGlobex Corporation may have signed.\n"),
    );
    const g = await loaded("first");
    const seeded = await labels();
    expect(seeded.map((l) => [l.confidence, l.verdict])).toEqual([
      [0.75, "right"],
      [0.75, "right"],
      [0.75, "right"],
      [0.75, "wrong"],
    ]);
    // Each at a place of its own, the caller's own.
    expect(new Set(seeded.map((l) => l.claimStart)).size).toBe(4);
    expect(seeded.every((l) => l.decidedByUserId === "usr_ada")).toBe(true);

    const rv = reviews(g).find((n) => n.props.reason === "low_confidence")!;
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    const settle = () =>
      call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { release: { statementHash } },
      });
    Object.assign(config, { settleRefusals: 1 });
    expect(refusal(await settle())).toEqual([
      400,
      "this claim reads differently now; reload the review and decide on what it says",
    ]);
    expect((await call("GET", `${O}/review-decisions`)).body.decisions).toEqual(
      [],
    );
    // The next is saved.
    expect((await settle()).status).toBe(200);
    expect(
      (await call("GET", `${O}/review-decisions`)).body.decisions,
    ).toHaveLength(1);
  });

  it("saves a rejection of a held claim, and tells no load", async () => {
    await uploaded(
      "variant.md",
      Buffer.from("# Hedged deal\n\nGlobex Corporation may have signed.\n"),
    );
    const g = await loaded("first");
    const held = () =>
      reviews(g).filter((n) => n.props.reason === "low_confidence");
    const rv = held()[0]!;
    const statementHash = createHash("sha256")
      .update(`signed_with\u001f${String(rv.props.statement)}`)
      .digest("hex");
    const settle = (kind: "release" | "reject") =>
      call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { [kind]: { statementHash } },
      });
    const listed = async () =>
      (await call("GET", `${O}/review-decisions`)).body.decisions;
    const facts = () =>
      [...g.nodes()].filter(
        (n) =>
          n.label === FOUNDRY_NODES.Evidence && n.props.link === "signed_with",
      );
    const before = [...g.nodes()].length;

    // The decision names the review as an approval does, and says nothing of
    // a load: no job, and the graph as it was.
    const rejected = (await settle("reject")).body.decision;
    expect(rejected).toMatchObject({
      kind: "reject",
      type: "",
      docId: rv.props.doc_id,
      claimKey: rv.props.claim_key,
      claimSection: rv.props.section,
      claimStart: rv.props.start,
      claimEnd: rv.props.end,
      statementHash,
    });
    expect(rejected.applied).toBeUndefined();
    expect((await call("GET", O)).body.ontology.activeJob).toBeNull();
    vi.setSystemTime(Date.now() + 10_000);
    expect((await listed()).map((d: { kind: string }) => d.kind)).toEqual([
      "reject",
    ]);
    expect(held()).toHaveLength(1);
    expect(facts()).toHaveLength(0);
    expect([...g.nodes()]).toHaveLength(before);
    // Rejected again, it is the same decision.
    expect((await settle("reject")).body.decision.id).toBe(rejected.id);

    // Approved instead, the rejection gives way, and the claim is written.
    const approved = (await settle("release")).body.decision;
    expect(approved.applied).toEqual({ status: "pending" });
    expect((await listed()).map((d: { kind: string }) => d.kind)).toEqual([
      "release",
    ]);
    // Rejected before its job ran, the approval is taken back: nothing is
    // written of a claim a person said is wrong.
    const again = (await settle("reject")).body.decision;
    vi.setSystemTime(Date.now() + 10_000);
    expect(
      (await listed()).map((d: { id: string; kind: string }) => [d.id, d.kind]),
    ).toEqual([[again.id, "reject"]]);
    expect(held()).toHaveLength(1);
    expect(facts()).toHaveLength(0);

    // A later load holds the claim again and copies no rejection: the
    // decision is still the ontology's, for pages to read.
    const next = await loaded("next");
    expect(
      reviews(next).filter((n) => n.props.reason === "low_confidence"),
    ).toHaveLength(1);
    expect((await listed())[0]).toMatchObject({ id: again.id, kind: "reject" });
    expect((await listed())[0].applied).toBeUndefined();

    // Removed, nothing is left of it.
    expect(
      (await call("DELETE", `${O}/review-decisions/${again.id}`)).status,
    ).toBe(200);
    expect(await listed()).toEqual([]);
  });

  it("applies a chosen value to the current load at once, and takes it back", async () => {
    await uploaded("contract.md", CONTRACT);
    await uploaded(
      "amendment.md",
      Buffer.from(
        "# Master services agreement\n\nGlobex Corporation signed. The Agreement runs for 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "prop_conflict")!;
    const contract = g.find(
      "Contract",
      "norm_name",
      "master services agreement",
    )!;
    const choose = async (months: string) =>
      (
        await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
          decision: { prop: { integer: months } },
        })
      ).body.decision;
    const listed = async () =>
      (await call("GET", `${O}/review-decisions`)).body.decisions;
    const live = async () => (await call("GET", O)).body.ontology.activeJob;
    const jobs = async () =>
      (await call("GET", `${O}/loads`)).body.loads[0].jobs.map(
        (j: { kind: string; status: string }) => [j.kind, j.status],
      );
    expect(await live()).toBeNull();

    // One job sends the load its decisions: the value shows in the same load.
    const saved = await choose("36");
    expect(saved.applied).toEqual({ status: "pending" });
    expect(await live()).toMatchObject({ kind: "resend" });
    expect(contract.props.term_months).toBeUndefined();
    vi.setSystemTime(Date.now() + 10_000);
    expect((await listed())[0].applied).toEqual({
      status: "applied",
      at: expect.any(String),
    });
    expect(contract.props.term_months).toBe(36);
    expect(await live()).toBeNull();
    expect(await jobs()).toEqual([
      ["resend", "succeeded"],
      ["load", "succeeded"],
    ]);
    // Its review stays: every load lists it (contract 4.14.0).
    expect(reviews(g).some((n) => n.props.reason === "prop_conflict")).toBe(
      true,
    );

    // Another value chosen: a new decision in place of the first, since the
    // engine keeps a decision once, by its id.
    const again = await choose("24");
    expect(again.id).not.toBe(saved.id);
    expect(again.applied).toEqual({ status: "pending" });
    expect((await listed()).map((d: { id: string }) => d.id)).toEqual([
      again.id,
    ]);
    expect(contract.props.term_months).toBe(36);
    vi.setSystemTime(Date.now() + 10_000);
    expect((await listed())[0].applied).toMatchObject({ status: "applied" });
    expect(contract.props.term_months).toBe(24);

    // The same value chosen again is the decision that stands, sent again.
    const same = await choose("24");
    expect(same).toMatchObject({
      id: again.id,
      decidedAt: again.decidedAt,
      applied: { status: "pending" },
    });
    vi.setSystemTime(Date.now() + 10_000);
    expect((await listed())[0].applied).toMatchObject({ status: "applied" });
    expect(contract.props.term_months).toBe(24);

    // Removed: a job sends the load its decisions without it, and the
    // property holds what its documents give again, which is nothing.
    await call("DELETE", `${O}/review-decisions/${again.id}`);
    expect(await listed()).toEqual([]);
    expect(await live()).toMatchObject({ kind: "resend" });
    expect(contract.props.term_months).toBe(24);
    vi.setSystemTime(Date.now() + 10_000);
    expect(await live()).toBeNull();
    expect(contract.props.term_months).toBeUndefined();

    // Removed before its job ran, it changes nothing.
    const brief = await choose("36");
    await call("DELETE", `${O}/review-decisions/${brief.id}`);
    vi.setSystemTime(Date.now() + 10_000);
    expect(await listed()).toEqual([]);
    expect(contract.props.term_months).toBeUndefined();
  });

  it("keeps a value decision once, by its id, as the engine does", async () => {
    await uploaded("contract.md", CONTRACT);
    await uploaded(
      "amendment.md",
      Buffer.from(
        "# Master services agreement\n\nGlobex Corporation signed. The Agreement runs for 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "prop_conflict")!;
    const contract = g.find(
      "Contract",
      "norm_name",
      "master services agreement",
    )!;
    const saved = (
      await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { prop: { integer: "36" } },
      })
    ).body.decision;
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(contract.props.term_months).toBe(36);

    // The load is sent another value under the id it holds, as a backend
    // that kept the id of a changed decision would send it: the job ends,
    // the decision reads applied, and the property holds what it held.
    owePendingValue("ont_acme_contracts", {
      ...saved,
      value: { integer: "24" },
    });
    vi.setSystemTime(Date.now() + 10_000);
    const [sent] = (await call("GET", `${O}/review-decisions`)).body.decisions;
    expect(sent.applied).toMatchObject({ status: "applied" });
    expect(contract.props.term_months).toBe(36);
  });

  it("gives a table's value back when the value chosen over it is removed", async () => {
    await uploaded(
      "billing.md",
      Buffer.from(
        "# Billing terms\n\nGlobex Corporation is billed in GBP. Globex Corporation signed.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "prop_conflict")!;
    const globex = g.find("Customer", "entity_key", "cus_GLOBEX01")!;
    expect(globex.props.currency).toBe("usd");
    const saved = (
      await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { prop: { text: "GBP" } },
      })
    ).body.decision;
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(globex.props.currency).toBe("GBP");
    await call("DELETE", `${O}/review-decisions/${saved.id}`);
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(globex.props.currency).toBe("usd");
  });

  it("leaves a chosen value unconfirmed when its job fails, until it is chosen again", async () => {
    await uploaded("contract.md", CONTRACT);
    await uploaded(
      "amendment.md",
      Buffer.from(
        "# Master services agreement\n\nGlobex Corporation signed. The Agreement runs for 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "prop_conflict")!;
    const contract = g.find(
      "Contract",
      "norm_name",
      "master services agreement",
    )!;
    const choose = () =>
      call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { prop: { integer: "36" } },
      });
    Object.assign(config, { loadOutcome: "fail" });
    await choose();
    vi.setSystemTime(Date.now() + 10_000);
    const [failed] = (await call("GET", `${O}/review-decisions`)).body
      .decisions;
    expect(failed.applied).toEqual({
      status: "unconfirmed",
      reason: "job_failed",
    });
    expect(contract.props.term_months).toBeUndefined();
    expect((await call("GET", O)).body.ontology.activeJob).toBeNull();
    Object.assign(config, { loadOutcome: "succeed" });
    await choose();
    vi.setSystemTime(Date.now() + 10_000);
    const [sent] = (await call("GET", `${O}/review-decisions`)).body.decisions;
    expect(sent.applied).toMatchObject({ status: "applied" });
    expect(contract.props.term_months).toBe(36);
  });

  it("settles held values together: applied at once, kept by a new load, taken back when removed", async () => {
    await uploaded(
      "unsure.md",
      Buffer.from(
        "# Unsure deal\n\nGlobex Corporation signed. The Agreement runs for about 36 months. Globex Corporation is probably billed in GBP.\n",
      ),
    );
    const g = await loaded("first");
    const held = (prop: string, of = g) =>
      reviews(of).find(
        (n) =>
          n.props.reason === "attribute_low_confidence" &&
          n.props.prop === prop,
      )!;
    const contract = (of = g) =>
      of.find("Contract", "norm_name", "unsure deal")!;
    expect(held("term_months").props).toMatchObject({
      type: "Contract",
      entity_key: "unsure deal",
      value: 36,
    });
    expect(contract().props.term_months).toBeUndefined();
    const cards = async () =>
      (
        await call("GET", `${O}/review-cards?lane=FOUNDRY_REVIEW_LANE_DECIDE`)
      ).body.cards.map(
        (c: { value?: { reviewKey: string } }) => c.value?.reviewKey,
      );
    const fyi = async () =>
      (
        await call("GET", `${O}/review-cards?lane=FOUNDRY_REVIEW_LANE_FYI`)
      ).body.cards.map(
        (c: { value?: { reviewKey: string } }) => c.value?.reviewKey,
      );
    expect(await cards()).toContain(held("term_months").props.review_key);
    // The table gives the customer a currency already.
    expect(await fyi()).toContain(held("currency").props.review_key);
    const loadId = (await call("GET", O)).body.ontology.currentLoad.id;
    const batch = await call("POST", `${O}/reviews:batchSettle`, {
      loadId,
      expectOpen: true,
      items: [
        {
          reviewId: held("term_months").props.review_key,
          decision: { prop: { integer: "36" } },
        },
        {
          reviewId: held("currency").props.review_key,
          decision: { prop: { text: "EUR" } },
        },
      ],
    });
    expect(batch.status).toBe(200);
    const [term, currency] = batch.body.results.map(
      (r: { decision: unknown }) => r.decision,
    );
    expect(term).toMatchObject({
      kind: "prop",
      type: "Contract",
      entityKey: "unsure deal",
      prop: "term_months",
      value: { integer: "36" },
    });
    expect(currency).toMatchObject({ kind: "prop", value: { text: "EUR" } });
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(contract().props.term_months).toBe(36);
    // The load keeps the review; its card is settled.
    expect(held("term_months")).toBeDefined();
    expect(await cards()).not.toContain(held("term_months").props.review_key);
    expect(await fyi()).not.toContain(held("currency").props.review_key);
    // A new load keeps the value, and asks no one again.
    const second = await loaded("second");
    expect(contract(second).props.term_months).toBe(36);
    expect(await cards()).not.toContain(
      held("term_months", second).props.review_key,
    );
    // Taken back: the value goes, and the card is open again.
    await call("DELETE", `${O}/review-decisions/${term.id}`);
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    expect(contract(second).props.term_months).toBeUndefined();
    expect(await cards()).toContain(
      held("term_months", second).props.review_key,
    );
  });

  it("rejects a held value: nothing is written, and its card is closed in this load and later ones", async () => {
    await uploaded(
      "unsure.md",
      Buffer.from(
        "# Unsure deal\n\nGlobex Corporation signed. The Agreement runs for about 36 months. Globex Corporation is probably billed in GBP.\n",
      ),
    );
    const g = await loaded("first");
    const held = (prop: string, of = g) =>
      reviews(of).find(
        (n) =>
          n.props.reason === "attribute_low_confidence" &&
          n.props.prop === prop,
      )!.props;
    const hash = (of = g) =>
      statementHash(
        "Contract\u001funsure deal\u001fterm_months",
        String(held("term_months", of).claim_key),
      );
    const open = async (lane = "DECIDE") =>
      (
        await call("GET", `${O}/review-cards?lane=FOUNDRY_REVIEW_LANE_${lane}`)
      ).body.cards.map(
        (c: { value?: { reviewKey: string } }) => c.value?.reviewKey,
      );
    const key = held("term_months").review_key;
    const settle = (decision: unknown, review = key) =>
      call("POST", `${O}/reviews/${review}:settle`, { decision });
    expect(
      refusal(await settle({ reject: { statementHash: "0".repeat(64) } })),
    ).toEqual([
      400,
      "this value reads differently now; reload the review and decide on what it says",
    ]);
    const loadId = (await call("GET", O)).body.ontology.currentLoad.id;
    const items = [
      { reviewId: key, decision: { reject: { statementHash: hash() } } },
      {
        reviewId: held("currency").review_key,
        decision: { prop: { text: "GBP" } },
      },
    ];
    const batch = (items: unknown[]) =>
      call("POST", `${O}/reviews:batchSettle`, {
        loadId,
        expectOpen: true,
        items,
      });
    expect(
      refusal(
        await batch([
          ...items,
          { reviewId: key, decision: { prop: { integer: "36" } } },
        ]),
      ),
    ).toEqual([400, "two items decide the same review; send one"]);
    const {
      results: [{ decision: rejected }],
    } = (await batch(items)).body;
    expect(rejected).toMatchObject({
      kind: "reject",
      type: "",
      claimKey: held("term_months").claim_key,
      statementHash: hash(),
    });
    // No claim of the walk's to check again, so it keeps no drawn.
    expect(rejected.drawn).toBeUndefined();
    vi.setSystemTime(Date.now() + 10_000);
    await call("GET", `${O}/review-decisions`);
    const contract = (of = g) =>
      of.find("Contract", "norm_name", "unsure deal")!;
    expect(contract().props.term_months).toBeUndefined();
    expect(await open()).not.toContain(key);
    const second = await loaded("second");
    expect(contract(second).props.term_months).toBeUndefined();
    const again = held("term_months", second).review_key;
    expect(await open()).not.toContain(again);
    // Removed, it is open again.
    await call("DELETE", `${O}/review-decisions/${rejected.id}`);
    expect(await open()).toContain(again);
  });

  it("holds a held value approved or rejected, never both, and rejects none a decision sets", async () => {
    await uploaded(
      "unsure.md",
      Buffer.from(
        "# Unsure deal\n\nGlobex Corporation signed. The Agreement runs for about 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find(
      (n) => n.props.reason === "attribute_low_confidence",
    )!.props;
    const reject = {
      reject: {
        statementHash: statementHash(
          "Contract\u001funsure deal\u001fterm_months",
          String(rv.claim_key),
        ),
      },
    };
    const settle = (decision: unknown) =>
      call("POST", `${O}/reviews/${rv.review_key}:settle`, { decision });
    const kinds = async () =>
      (await call("GET", `${O}/review-decisions`)).body.decisions.map(
        (d: { kind: string }) => d.kind,
      );
    expect((await settle(reject)).status).toBe(200);
    expect((await settle({ prop: { integer: "36" } })).status).toBe(200);
    expect(await kinds()).toEqual(["prop"]);
    expect(refusal(await settle(reject))).toEqual([
      400,
      "a saved decision sets this property's value; remove that decision before rejecting this one",
    ]);
    expect(await kinds()).toEqual(["prop"]);
  });

  it("refuses a held value's settle that isn't a value of its property, or whose review doesn't name it", async () => {
    await uploaded(
      "unsure.md",
      Buffer.from(
        "# Unsure deal\n\nGlobex Corporation signed. The Agreement runs for about 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find(
      (n) => n.props.reason === "attribute_low_confidence",
    )!;
    const settle = (decision: unknown) =>
      call("POST", `${O}/reviews/${rv.props.review_key}:settle`, { decision });
    expect(refusal(await settle({ prop: { text: "three years" } }))).toEqual([
      400,
      "the chosen value does not match the property's type",
    ]);
    expect(refusal(await settle({ resolve: { notInData: true } }))).toEqual([
      400,
      "this review requires a prop or a reject decision",
    ]);
    delete rv.props.claim_key;
    expect((await settle({ prop: { integer: "36" } })).status).toBe(400);
    expect((await call("GET", `${O}/review-decisions`)).body.decisions).toEqual(
      [],
    );
  });

  it("carries a value chosen while a load is written to that load", async () => {
    await uploaded("contract.md", CONTRACT);
    await uploaded(
      "amendment.md",
      Buffer.from(
        "# Master services agreement\n\nGlobex Corporation signed. The Agreement runs for 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "prop_conflict")!;
    const writing = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "second",
      })
    ).body.load;
    const saved = (
      await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
        decision: { prop: { integer: "36" } },
      })
    ).body.decision;
    // The load job holds the database: the value waits for its end.
    expect(saved.applied).toEqual({ status: "pending" });
    expect((await call("GET", O)).body.ontology.activeJob).toMatchObject({
      kind: "load",
    });
    vi.setSystemTime(Date.now() + 30_000);
    const [carried] = (await call("GET", `${O}/review-decisions`)).body
      .decisions;
    expect(carried.applied).toMatchObject({ status: "applied" });
    expect((await call("GET", O)).body.ontology.currentLoad.id).toBe(
      writing.id,
    );
    const second = tenantGraph("ten_acme_contracts").view(writing.id);
    expect(
      second.find("Contract", "norm_name", "master services agreement")!.props
        .term_months,
    ).toBe(36);
    // The load it was chosen on never got it: it is no longer current.
    expect(
      g.find("Contract", "norm_name", "master services agreement")!.props
        .term_months,
    ).toBeUndefined();
  });

  it("reads into a load the decisions saved when it was created, catch-up extracts included", async () => {
    await uploaded("contract.md", CONTRACT);
    await uploaded(
      "amendment.md",
      Buffer.from(
        "# Master services agreement\n\nGlobex Corporation signed. The Agreement runs for 36 months.\n",
      ),
    );
    const g = await loaded("first");
    const rv = reviews(g).find((n) => n.props.reason === "prop_conflict")!;
    expect(
      (
        await call("POST", `${O}/reviews/${rv.props.review_key}:settle`, {
          decision: { prop: { integer: "36" } },
        })
      ).status,
    ).toBe(200);
    // An upload reads into the current load, with the decisions it holds by
    // then: the value chosen stands over the one the new document states.
    await uploaded(
      "third.md",
      Buffer.from(
        "# Master services agreement\n\nGlobex Corporation signed. The Agreement runs for 48 months.\n",
      ),
    );
    vi.setSystemTime(Date.now() + 10_000);
    const docs = (await call("GET", `${O}/documents`)).body.documents;
    expect(
      docs.find((d: { name: string }) => d.name === "third.md").extraction
        .status,
    ).toBe("extracted");
    const contract = g.find(
      "Contract",
      "norm_name",
      "master services agreement",
    )!;
    expect(contract.props.term_months).toBe(36);
    // The review is weighed without the decision (contract 4.14.0): the new
    // document's value joins the ones in dispute, and the decision holds.
    expect(
      JSON.parse(String(rv.props.values)).map(
        (v: { value: number }) => v.value,
      ),
    ).toEqual([24, 36, 48]);
    // The next load reads it too.
    expect(
      (await loaded("next")).find(
        "Contract",
        "norm_name",
        "master services agreement",
      )!.props.term_months,
    ).toBe(36);
  });

  describe("review cards", () => {
    const knobs = config as typeof config & {
      reviewCardsPage?: number;
      reviewIndexing?: boolean;
      reviewModelAdvice?: boolean;
      reviewModelAdviceRationale?: string;
    };
    const SUMMARY = "/v1/workspaces/ws_acme/foundry/review-summary";
    const hedged = Buffer.from(
      "# Hedged deal\n\nGlobex Corporation and Initech may have signed.\n",
    );
    const summaryOf = async (user = "usr_ada") =>
      (await call("GET", SUMMARY, undefined, user)).body.ontologies?.find(
        (x: { ontologyId: string }) => x.ontologyId === "ont_acme_contracts",
      );
    /** Every open card to decide, a page at a time. */
    async function walk(query = "") {
      const cards: any[] = [];
      let token = "";
      do {
        const page = await call(
          "GET",
          `${O}/review-cards?${query}${token ? `&pageToken=${encodeURIComponent(token)}` : ""}`,
        );
        expect(page.status, JSON.stringify(page.body)).toBe(200);
        cards.push(...page.body.cards);
        token = page.body.nextPageToken;
      } while (token);
      return cards;
    }
    // A card's decisions to decide: itself, and a name's open held claims.
    const decisionsOf = (cards: any[]) =>
      cards.reduce((n, c) => n + 1 + (c.name?.held?.length ?? 0), 0);

    it("counts, orders and pages the current load's open cards", async () => {
      await uploaded("contract.md", CONTRACT);
      await uploaded("variant.md", variant);
      await uploaded("hedged.md", hedged);
      expect(refusal(await call("GET", `${O}/review-cards`))).toEqual([
        400,
        "load the ontology before reading its reviews",
      ]);
      const g = await loaded("first");
      const summary = await summaryOf();
      expect(summary).toMatchObject({
        loadId: expect.any(String),
        more: false,
        indexing: false,
      });
      expect(summary.open).toBeGreaterThan(1);
      const all = await walk();
      expect(decisionsOf(all)).toBe(summary.open);
      expect(new Set(all.map((c) => c.cardId)).size).toBe(all.length);
      // A page at a time: the same cards in the same order.
      knobs.reviewCardsPage = 1;
      expect((await walk()).map((c) => c.cardId)).toEqual(
        all.map((c) => c.cardId),
      );
      const first = await call("GET", `${O}/review-cards`);
      expect(first.body.precision).toEqual({
        bands: [],
        rechecksAgreed: 0,
        rechecksTotal: 0,
      });
      expect(
        (
          await call(
            "GET",
            `${O}/review-cards?pageToken=${encodeURIComponent(first.body.nextPageToken)}`,
          )
        ).body.precision,
      ).toBeUndefined();
      // Filters: a kind, a type, a document.
      knobs.reviewCardsPage = 50;
      const kinds = await walk("kind=FOUNDRY_REVIEW_CARD_KIND_CLAIM");
      expect(kinds.every((c) => c.claim)).toBe(true);
      expect(kinds.length).toBeGreaterThan(0);
      const doc = all[0].docId;
      expect(
        (await walk(`documentId=${doc}`)).every((c) => c.docId === doc),
      ).toBe(true);
      expect(
        refusal(await call("GET", `${O}/review-cards?lane=SIDEWAYS`)),
      ).toEqual([400, "lane is DECIDE or FYI"]);
      expect(refusal(await call("GET", `${O}/review-cards?kind=FACT`))).toEqual(
        [400, "kind is NAME, CLAIM or VALUE"],
      );
      expect(
        refusal(await call("GET", `${O}/review-cards?pageToken=nope`)),
      ).toEqual([400, "page_token is not one this list returned"]);
      // A decision closes its card, and the summary counts one fewer.
      const claim = kinds[0].claim;
      const rv = [...g.nodes()].find(
        (n) => n.props.review_key === claim.reviewKey,
      )!;
      const statementHash = createHash("sha256")
        .update(`signed_with\u001f${String(rv.props.statement)}`)
        .digest("hex");
      await call("POST", `${O}/reviews/${claim.reviewKey}:settle`, {
        decision: { reject: { statementHash } },
      });
      expect((await summaryOf()).open).toBe(summary.open - 1);
      expect(
        (await walk()).some((c) => c.claim?.reviewKey === claim.reviewKey),
      ).toBe(false);
      // Another load made current: a token of the first is refused.
      knobs.reviewCardsPage = 1;
      const token = (await call("GET", `${O}/review-cards`)).body.nextPageToken;
      await loaded("second");
      expect(
        refusal(
          await call(
            "GET",
            `${O}/review-cards?pageToken=${encodeURIComponent(token)}`,
          ),
        ),
      ).toEqual([
        400,
        "another load became current since the first page: list the cards again",
      ]);
      // The index is still being built.
      knobs.reviewIndexing = true;
      expect((await summaryOf()).indexing).toBe(true);
      expect((await call("GET", `${O}/review-cards`)).body.indexing).toBe(true);
    });

    it("serves Founder's model's advice on names and values, unless it is off", async () => {
      await uploaded("contract.md", CONTRACT);
      await uploaded(
        "tied.md",
        Buffer.from("# Tied\n\nGlobex Initech Holdings signed order form 9.\n"),
      );
      await loaded("first");
      const all = await walk();
      const advised = all.filter((c) => c.modelAdvice);
      expect(advised.length).toBeGreaterThan(0);
      for (const c of advised) {
        expect(c.claim).toBeUndefined();
        expect(c.modelAdvice.offered).toContainEqual(c.modelAdvice.choice);
        expect(c.modelAdvice.cites).toHaveLength(1);
        expect(c.modelAdvice.rationale).toBeTruthy();
      }
      const tied = advised.find((c) => c.name?.normName.includes("initech"));
      // Two candidates or more, then Not in data.
      expect(tied?.modelAdvice.offered.length).toBeGreaterThanOrEqual(3);
      knobs.reviewModelAdviceRationale = "<b>Read</b> https://x.test";
      expect(
        (await walk()).find((c) => c.cardId === tied.cardId).modelAdvice
          .rationale,
      ).toBe("<b>Read</b> https://x.test");
      knobs.reviewModelAdvice = false;
      expect((await walk()).some((c) => c.modelAdvice)).toBe(false);
    });

    it("draws spot checks once, the same for everyone, and a drawn claim is no card to decide", async () => {
      await uploaded("contract.md", CONTRACT);
      await uploaded("hedged.md", hedged);
      await loaded("first");
      const before = (await summaryOf()).open;
      const read = (user = "usr_ada") =>
        call("GET", `${O}/review-spot-checks`, undefined, user);
      expect((await read()).body.draws).toEqual([]);
      const load = (await read()).body.loadId;
      expect(
        refusal(
          await call("POST", `${O}/review-spot-checks:draw`, {
            loadId: "load_other",
          }),
        ),
      ).toEqual([
        400,
        "load_id is not the current load: read the spot checks again",
      ]);
      const drawn = (
        await call("POST", `${O}/review-spot-checks:draw`, { loadId: load })
      ).body.draws;
      expect(drawn.length).toBeGreaterThan(0);
      expect(drawn.length).toBeLessThanOrEqual(5);
      expect(drawn.map((d: { seq: string }) => d.seq)).toEqual(
        drawn.map((_: unknown, i: number) => String(i)),
      );
      // Drawn again, or read by someone else: the same.
      expect(
        (await call("POST", `${O}/review-spot-checks:draw`, { loadId: load }))
          .body.draws,
      ).toEqual(drawn);
      expect((await read("usr_alan")).body.draws).toEqual(drawn);
      // A held claim drawn is a spot check, not a card to decide.
      const held = drawn.filter((d: { held?: unknown }) => d.held).length;
      expect((await summaryOf()).open).toBe(before - held);
      // A quote labelled at random is done; the next draw tops up.
      const quote = drawn.find((d: { quote?: unknown }) => d.quote);
      if (quote) {
        await call("POST", `${O}/review-labels`, {
          fact: {
            docId: quote.docId,
            section: Number(quote.span.section),
            start: Number(quote.span.start),
            end: Number(quote.span.end),
            factKey: quote.quote.factKey,
          },
          verdict: "right",
          drawn: "random",
        });
        const again = (
          await call("POST", `${O}/review-spot-checks:draw`, { loadId: load })
        ).body;
        expect(
          again.draws.find((d: { seq: string }) => d.seq === quote.seq).done,
        ).toBe(true);
        expect(again.labels).toHaveLength(1);
      }
    });

    it("reads decisions by id, at most 100, never with a page token", async () => {
      await uploaded("contract.md", CONTRACT);
      await uploaded("variant.md", variant);
      const g = await loaded("first");
      const [a, b] = [...g.nodes()]
        .filter(
          (n) =>
            n.label === FOUNDRY_NODES.Review &&
            ["unresolved", "low_confidence"].includes(String(n.props.reason)),
        )
        .slice(0, 2);
      const settle = (n: typeof a) =>
        n!.props.reason === "unresolved"
          ? { resolve: { notInData: true } }
          : {
              reject: {
                statementHash: createHash("sha256")
                  .update(`signed_with\u001f${String(n!.props.statement)}`)
                  .digest("hex"),
              },
            };
      const da = (
        await call("POST", `${O}/reviews/${a!.props.review_key}:settle`, {
          decision: settle(a),
        })
      ).body.decision;
      await call("POST", `${O}/reviews/${b!.props.review_key}:settle`, {
        decision: settle(b),
      });
      const byId = (q: string) => call("GET", `${O}/review-decisions?${q}`);
      expect(
        (await byId(`ids=${da.id}&ids=decision_gone`)).body.decisions.map(
          (d: { id: string }) => d.id,
        ),
      ).toEqual([da.id]);
      expect(
        refusal(
          await byId(
            Array.from({ length: 101 }, (_, i) => `ids=d${i}`).join("&"),
          ),
        ),
      ).toEqual([400, "ids names at most 100 decisions"]);
      expect(refusal(await byId(`ids=${da.id}&pageToken=x`))).toEqual([
        400,
        "ids and page_token can't be used together",
      ]);
    });
  });
});

describe("a mock decision's value, as the backend keeps it", () => {
  it("is the engine's: UTC datetimes to the millisecond, partial dates, no coercion", () => {
    for (const [type, value, kept] of [
      ["datetime", "2026-10-19T20:00:00Z", "2026-10-19T20:00:00Z"],
      ["datetime", "2026-10-19T20:00:00.000Z", "2026-10-19T20:00:00Z"],
      ["datetime", "2026-03-14T09:30:00.25+01:00", "2026-03-14T08:30:00.250Z"],
      ["datetime", "2026-03-14T08:30:00.0001Z", "2026-03-14T08:30:00Z"],
      ["datetime", "2026-03-14T08:30:00.123999Z", "2026-03-14T08:30:00.123Z"],
      ["datetime", "2026-03-14T08:30:00.000000001Z", "2026-03-14T08:30:00Z"],
      ["datetime", "9999-12-31T23:59:59.999999Z", "9999-12-31T23:59:59.999Z"],
      ["datetime", "0000-01-01T00:30:00+01:00", undefined],
      ["datetime", "9999-12-31T23:30:00-01:00", undefined],
      ["datetime", "2026-10-19", undefined],
      ["datetime", "2026-10-19t20:00:00z", undefined],
      ["date", "2024-02-29", "2024-02-29"],
      ["date", "2026-02-29", undefined],
      ["date", "+026", undefined],
      ["string", "\tsigned ", "signed"],
      ["integer", "3", undefined],
      ["boolean", "true", undefined],
      ["bytes", "a", undefined],
    ] as const)
      expect(decisionValue(type, { text: value }), `${type} ${value}`).toEqual(
        kept === undefined ? undefined : { text: kept },
      );
  });
  it("keeps an integer's every digit, and reads a whole float back as an integer", () => {
    for (const [type, value, kept] of [
      ["integer", { integer: "3" }, { integer: "3" }],
      ["integer", { integer: "-0" }, { integer: "0" }],
      [
        "integer",
        { integer: "9223372036854775807" },
        { integer: "9223372036854775807" },
      ],
      ["integer", { integer: "9223372036854775808" }, undefined],
      ["integer", { number: 3 }, { integer: "3" }],
      ["integer", { number: 1.5 }, undefined],
      ["integer", { number: 1e21 }, undefined],
      ["float", { number: 1.5 }, { number: 1.5 }],
      ["float", { number: 3 }, { integer: "3" }],
      ["float", { integer: "3" }, { integer: "3" }],
      ["float", { number: 1e20 }, { number: 1e20 }],
      ["string", { integer: "3" }, undefined],
      ["boolean", { boolean: false }, { boolean: false }],
      ["integer", { boolean: true }, undefined],
      ["string", { null: null }, { null: null }],
    ] satisfies [string, FoundryPropValue, FoundryPropValue | undefined][])
      expect(
        decisionValue(type, value),
        `${type} ${JSON.stringify(value)}`,
      ).toEqual(kept);
  });
});

describe("decisions a version made current keeps, as the backend's Extractable", () => {
  const decided = {
    decidedByUserId: "usr_ada",
    decidedAt: "2026-10-20T10:00:00Z",
  };
  const resolve = (id: string, type: string, entityKey: string) => ({
    ...decided,
    id,
    kind: "resolve" as const,
    type,
    docId: "doc",
    normName: "globexx corporation",
    entityKey,
  });
  it("keeps a resolve whose entity key the type's key no longer reads, so its name is reviewed again", () => {
    decisions.set("o", [
      // Settled when Customer was keyed; now it is named.
      resolve("d1", "Customer", "cus_GLOBEX01"),
      resolve("d2", "Customer", "globex corporation"),
      resolve("d3", "Supplier", "acme"),
      {
        ...decided,
        id: "d4",
        kind: "prop",
        type: "Customer",
        entityKey: "globex corporation",
        prop: "currency",
        value: { text: "GBP" },
      },
      {
        ...decided,
        id: "d5",
        kind: "prop",
        type: "Customer",
        entityKey: "globex corporation",
        prop: "tier",
        value: { integer: "2" },
      },
    ]);
    pruneDecisions("o", {
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
      definition: {
        ontology_toml:
          '[types.Customer]\nprops = { name = "string", currency = "string" }',
      },
    });
    expect(decisions.get("o")!.map((d) => d.id)).toEqual(["d1", "d2", "d4"]);
  });
});
