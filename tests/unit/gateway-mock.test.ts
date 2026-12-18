import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { FoundryDocument, FoundryDocumentSet } from "@/shared/wfe";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { pushGateway } from "../../mock/routes/gateway";
import { config, db, resetState } from "../../mock/state";

// SharePoint Server connections (kind sharepoint_server) in the mock WFE
// behave as the backend's do (plans/SHAREPOINT_SERVER_PUSH.md): made with a
// description and no credential, given send tokens, and fed by its Helix
// Gateway's requests to the door, which /__mock/gateway stands in for with
// the backend's rules, client-token replays and reasons. A write queues a
// sync that writes the live documents into the set "Documents" and the
// table "documents", and the last complete snapshot becomes the
// connection's audiences.

const ACME = "ws_acme";
const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));

async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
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
      principal: { user: db.users.get("usr_ada")!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}
const ok = (reply: MockReply & { body: any }) => {
  expect(reply.status, JSON.stringify(reply.body)).toBe(200);
  return reply.body;
};
const refusal = (reply: MockReply) => {
  const body = reply.body as any;
  return {
    status: reply.status,
    message: body.message as string,
    reason: body.details?.[0]?.reason as string | undefined,
  };
};
const base = `/v1/workspaces/${ACME}/foundry`;
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
const create = async (description = "Finance's libraries") =>
  ok(
    await call("POST", `${base}/connectors`, {
      name: "Finance farm",
      config: { sharepointServer: { description } },
    }),
  ).connector;
let n = 0;
const token = () => `6f1d0a4e-0000-4000-8000-${String(++n).padStart(12, "0")}`;
const doc = (id: string, version = "1", text = `# ${id}`) => ({
  external_id: id,
  version,
  library: "Shared Documents",
  title: `${id}.docx`,
  url: `https://sp.corp.example/${id}.docx`,
  modified_at: "2026-11-30T12:00:00Z",
  item: `scope:${id}`,
  text,
});
const push = (id: string, route: string, body: object = {}) =>
  pushGateway(id, route, body) as MockReply & { body: any };
const setOf = async (connectorId: string) =>
  (
    ok(await call("GET", `${base}/document-sets`)).sets as FoundryDocumentSet[]
  ).find((s) => s.connector?.connectorId === connectorId);
const documentsOf = async (setId: string): Promise<FoundryDocument[]> =>
  ok(await call("GET", `${base}/documents?setId=${setId}`)).documents;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-12-04T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("a SharePoint Server connection in the Data routes", () => {
  it("is a kind on every plan, made with a description and no credential, and gets send tokens", async () => {
    expect(
      ok(await call("GET", `${base}/connector-kinds`)).kinds.find(
        (k: { kind: string }) => k.kind === "sharepoint_server",
      ),
    ).toMatchObject({
      kind: "sharepoint_server",
      displayName: "SharePoint Server",
      requiresPro: false,
      available: true,
    });
    const c = await create("  Finance's libraries  ");
    expect(c.config).toEqual({
      sharepointServer: { description: "Finance's libraries" },
    });
    expect(c.secretHint).toBe("");
    expect(c.schedule.everySeconds).toBe("0");
    expect(
      refusal(
        await call("POST", `${base}/connectors`, {
          name: "Keyed",
          config: { sharepointServer: { description: "", apiKey: "x" } },
        }),
      ).message,
    ).toMatch(/takes no key/);
    const made = ok(await call("POST", `${base}/connectors/${c.id}/tokens`));
    expect(made.secret).toMatch(/^hx_ev_[0-9a-f]{64}$/);
    expect(
      ok(await call("GET", `${base}/connectors/${c.id}/tokens`)).tokens,
    ).toHaveLength(1);
  });
});

describe("a Helix Gateway's pushes", () => {
  // Its syncs merge what the gateway pushed, so none is cancelled, as the
  // backend refuses a pushed connection's.
  it("queue syncs no one cancels", async () => {
    const c = await create();
    ok(
      push(c.id, "documents", {
        client_token: token(),
        documents: [doc("q3")],
      }),
    );
    const queued = ok(await call("GET", `${base}/connectors/${c.id}`)).connector
      .lastSync;
    expect(queued.status).toBe("CONNECTOR_SYNC_STATUS_QUEUED");
    expect(
      refusal(
        await call("POST", `${base}/connector-syncs/${queued.id}:cancel`, {}),
      ),
    ).toMatchObject({
      status: 400,
      message:
        "this connection syncs as its data arrives; its syncs can't be cancelled",
    });
    later(5000);
    const conn = ok(await call("GET", `${base}/connectors/${c.id}`)).connector;
    expect(conn.tables.map((t: { rowCount: string }) => t.rowCount)).toEqual([
      "1",
    ]);
  });

  it("become the connection's documents and table at the sync they queue", async () => {
    const c = await create();
    const stored = ok(
      push(c.id, "documents", {
        client_token: token(),
        documents: [doc("q3"), doc("hr")],
      }),
    );
    expect(stored).toEqual({
      seq: 2,
      stored: 2,
      unchanged: 0,
      documents: 2,
      replayed: false,
    });
    later(5000);
    const set = (await setOf(c.id))!;
    expect(set.name).toBe("Documents");
    expect(set.description).toBe("Finance's libraries");
    const docs = await documentsOf(set.id);
    expect(docs.map((d) => d.name).sort()).toEqual(["hr.docx", "q3.docx"]);
    expect(docs.find((d) => d.name === "q3.docx")!.source).toMatchObject({
      externalId: "q3",
      version: "1",
      url: "https://sp.corp.example/q3.docx",
    });
    const conn = ok(await call("GET", `${base}/connectors/${c.id}`)).connector;
    expect(
      conn.tables.map((t: { name: string; rowCount: string }) => [
        t.name,
        t.rowCount,
      ]),
    ).toEqual([["documents", "2"]]);

    // A tombstone and a new version, at the next sync.
    ok(
      push(c.id, "documents:delete", {
        client_token: token(),
        external_ids: ["hr", "nope"],
      }),
    );
    ok(
      push(c.id, "documents", {
        client_token: token(),
        documents: [doc("q3", "2", "# Q3, revised")],
      }),
    );
    later(5000);
    const after = await documentsOf(set.id);
    expect(after.map((d) => [d.name, d.source?.version])).toEqual([
      ["q3.docx", "2"],
    ]);

    // The handshake lists what Foundry holds.
    expect(ok(push(c.id, "gateway"))).toMatchObject({
      seq: 4,
      documents: [{ external_id: "q3", version: "2" }],
      audiences: null,
      limits: { max_documents: 1000, max_batch_documents: 100 },
    });
  });

  it("replays a client token, refuses it with another body, and refuses a body the backend refuses", async () => {
    const c = await create(),
      t = token();
    const first = ok(
      push(c.id, "documents", { client_token: t, documents: [doc("a")] }),
    );
    expect(
      ok(push(c.id, "documents", { client_token: t, documents: [doc("a")] })),
    ).toEqual({
      ...first,
      replayed: true,
    });
    expect(
      refusal(
        push(c.id, "documents", { client_token: t, documents: [doc("b")] }),
      ).message,
    ).toMatch(/already used for a different request/);
    // Unchanged: the same version and text take no seq.
    expect(
      ok(
        push(c.id, "documents", {
          client_token: token(),
          documents: [doc("a")],
        }),
      ),
    ).toMatchObject({
      seq: 1,
      stored: 0,
      unchanged: 1,
    });
    for (const [body, says] of [
      [{ documents: [doc("a")] }, /client_token/],
      [{ client_token: token(), documents: [] }, /1 to 100 documents/],
      [{ client_token: token(), documents: [doc("a"), doc("a")] }, /twice/],
      [
        { client_token: token(), documents: [{ ...doc("a"), text: "" }] },
        /text is empty/,
      ],
      [
        { client_token: token(), documents: [{ ...doc("a"), item: "" }] },
        /item must be/,
      ],
      [
        {
          client_token: token(),
          documents: [{ ...doc("a"), modified_at: "yesterday" }],
        },
        /modified_at/,
      ],
      [
        {
          client_token: token(),
          documents: [{ ...doc("a"), text: "x".repeat((1 << 20) + 1) }],
        },
        /a document holds at most/,
      ],
    ] as const)
      expect(refusal(push(c.id, "documents", body)).message).toMatch(says);
    expect(
      refusal(
        push(c.id, "documents:delete", {
          client_token: token(),
          external_ids: [],
        }),
      ).message,
    ).toMatch(/1 to 1000/);
  });

  it("holds a connection to its documents' cap, and refuses another kind's connector", async () => {
    const c = await create();
    (config as { gatewayMaxDocuments?: number }).gatewayMaxDocuments = 1;
    ok(
      push(c.id, "documents", { client_token: token(), documents: [doc("a")] }),
    );
    expect(
      refusal(
        push(c.id, "documents", {
          client_token: token(),
          documents: [doc("b")],
        }),
      ),
    ).toMatchObject({
      status: 400,
      reason: "FOUNDRY_GATEWAY_FULL",
    });
    expect(
      push("conn_acme_stripe", "documents", {
        client_token: token(),
        documents: [doc("a")],
      }).body.details[0].reason,
    ).toBe("FOUNDRY_NOT_GATEWAY_SOURCE");
    expect(push("conn_gone", "gateway").status).toBe(404);
  });

  it("assembles an audience snapshot from its parts into the connection's audiences", async () => {
    const c = await create();
    const part = (
      generation: number,
      p: number,
      parts: number,
      extra: object,
    ) => ({
      client_token: token(),
      generation,
      part: p,
      parts,
      ...extra,
    });
    expect(
      ok(
        push(
          c.id,
          "audiences",
          part(3, 2, 2, {
            people: [{ email: "Grace@Corp.example" }],
            items: [{ id: "scope:hr", members: ["grace@corp.example"] }],
          }),
        ),
      ),
    ).toMatchObject({ received: 1, complete: false });
    expect(
      ok(
        push(
          c.id,
          "audiences",
          part(3, 1, 2, {
            people: [{ email: "ada@corp.example" }],
            items: [{ id: "scope:root", everyone: true }],
          }),
        ),
      ),
    ).toMatchObject({ received: 2, complete: true });
    expect(refusal(push(c.id, "audiences", part(3, 1, 1, {})))).toMatchObject({
      reason: "FOUNDRY_GATEWAY_STALE_SNAPSHOT",
    });
    expect(
      refusal(
        push(
          c.id,
          "audiences",
          part(4, 1, 1, {
            people: [],
            items: [{ id: "x", members: ["eve@corp.example"] }],
          }),
        ),
      ).message,
    ).toMatch(/not among its people/);
    expect(refusal(push(c.id, "audiences", part(5, 2, 1, {}))).message).toMatch(
      /part must be 1 to parts/,
    );
    expect(ok(push(c.id, "gateway")).audiences).toEqual({
      generation: 3,
      received_at: "2026-12-04T12:00:00.000Z",
    });
    // A write that completes a snapshot queues a sync, which stores it.
    later(5000);
    const sources = ok(await call("GET", `${base}/access/sources`)).sources;
    expect(
      sources.find((x: { connectorId: string }) => x.connectorId === c.id),
    ).toMatchObject({
      kind: "sharepoint_server",
      stale: false,
      everyoneItems: 1,
      membersItems: 1,
    });
  });
});
