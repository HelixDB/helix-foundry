import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import type { IncomingMessage, ServerResponse } from "node:http";
import { Readable } from "node:stream";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type * as wfe from "@/shared/wfe";
import { FOUNDRY_NODES } from "@/shared/foundry-labels";
import type { MockReply, MockSeen } from "../../mock/http";
import type { Visibility } from "../../mock/graph/view";
import { decisionDocuments, decisions } from "../../mock/review-decisions";
import { tenantGraph } from "../../mock/routes/databases";
import { contractErrors } from "../../mock/agent-contract";
import { routes } from "../../mock/routes";
import { guarded, WORKFLOWS_OFF } from "../../mock/routes/access";
import { connectorAudiences } from "../../mock/routes/data";
import { handleDocumentUpload } from "../../mock/routes/documents";
import { pushGateway } from "../../mock/routes/gateway";
import { applyConfig, config, db, resetState } from "../../mock/state";

// The mock WFE's source grants behave as the backend's (backend/workspace/access,
// backend/server/api/access*.go): what a load holds and who reads it through
// grants, a grantee refused every route its rules don't admit and every
// ontology its grants don't cover, narrowed answers (its loads, version,
// questions and documents), restricted members, teams, the preview of a
// change, and the WFE's agents' keys.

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

const WS = "/v1/workspaces/ws_acme",
  F = `${WS}/foundry`,
  A = `${F}/access`,
  O = `${F}/ontologies/ont_acme_contracts`;
const CONTRACT = readFileSync(
  new URL("../../mock/fixtures/contract.md", import.meta.url),
);
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
const refusal = (r: MockReply & { body: any }) => [r.status, r.body.message];
const eve = (method: HttpMethod, path: string, body?: unknown) =>
  call(method, path, body, "usr_eve");
const user = (id: string): wfe.FoundryPrincipal => ({ kind: "KIND_USER", id });
const stripe: wfe.FoundryAccessTarget = {
  kind: "KIND_CONNECTOR",
  connectorId: "conn_acme_stripe",
};
const general: wfe.FoundryAccessTarget = {
  kind: "KIND_DOCUMENT_SET",
  documentSetId: "set_acme_general",
};
const everything: wfe.FoundryAccessTarget = { kind: "KIND_WORKSPACE" };
// As the WFE answers it: the ids it doesn't name are "".
const STORED_EVERYTHING = {
  ...everything,
  connectorId: "",
  table: "",
  documentSetId: "",
};
const grant = (
  principal: wfe.FoundryPrincipal,
  targets: wfe.FoundryAccessTarget[],
) => call("PUT", `${A}/grants`, { principal, targets });

/** Uploads the seeded contract into General through its presigned PUT. */
const uploadContract = () =>
  upload("contract.md", CONTRACT, "set_acme_general", "c");

/** Uploads a Markdown document into a set through its presigned PUT. */
async function upload(
  name: string,
  bytes: Buffer,
  setId: string,
  clientToken = name,
) {
  const sha = createHash("sha256").update(bytes).digest("hex");
  const { document, upload: presigned } = (
    await call("POST", `${F}/documents`, {
      name,
      mediaType: "text/markdown",
      sizeBytes: String(bytes.length),
      sha256: sha,
      clientToken,
      setId,
    })
  ).body;
  const req = Object.assign(Readable.from([bytes]), {
    method: "PUT",
    headers: Object.fromEntries(
      Object.entries(presigned.headers as Record<string, string>).map(
        ([k, v]) => [k.toLowerCase(), v],
      ),
    ),
  }) as unknown as IncomingMessage;
  const res = {
    setHeader: () => res,
    writeHead: () => res,
    end: () => undefined,
  } as unknown as ServerResponse;
  await handleDocumentUpload(req, res, new URL(presigned.url));
  await call("POST", `${F}/documents/${document.id}:complete`, {});
  return document.id as string;
}

/** Customer contracts' version 3 loaded with the contract, current. */
async function loaded() {
  Object.assign(config, { loadStepMs: 50 });
  const doc = await uploadContract();
  const load = (
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "l",
    })
  ).body.load;
  later(10_000);
  expect((await call("GET", `${O}/loads/${load.id}`)).body.load).toMatchObject({
    status: "ready",
    current: true,
  });
  return { load: load.id as string, doc };
}

const contractsAccess = async () =>
  (
    (await call("GET", A)).body as wfe.ListFoundryAccessResponse
  ).ontologies!.find((o) => o.ontologyId === "ont_acme_contracts");

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-19T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("mock source grants", () => {
  it("seeds Eve restricted to General and an agent's key holding nothing", async () => {
    const list = (await call("GET", A)).body as wfe.ListFoundryAccessResponse;
    expect(list.restrictedUserIds).toEqual(["usr_eve"]);
    expect(list.teams).toEqual([]);
    expect(list.grants).toEqual([
      expect.objectContaining({
        principal: user("usr_eve"),
        target: { ...general, connectorId: "", table: "" },
      }),
    ]);
    // Nothing is loaded yet: no ontology to read.
    expect(list.ontologies).toEqual([]);
    const keys = (await call("GET", `${WS}/service-credentials`)).body
      .credentials as wfe.ServiceCredential[];
    expect(keys.map((k) => [k.name, k.grants, k.revokedAt])).toEqual([
      ["Support agent", [], null],
    ]);
    // The members' project policies: Eve queries nothing, Alan does.
    const members = (await call("GET", `${WS}/members`)).body
      .members as wfe.WorkspaceMember[];
    const policy = (email: string) =>
      members.find((m) => m.user?.email === email)?.projectAccess;
    expect(policy("eve@example.com")).toMatchObject({
      write: { mode: "none" },
      queryRead: { mode: "none" },
    });
    expect(policy("alan@example.com")).toMatchObject({
      queryRead: { mode: "all" },
    });
    Object.assign(config, { memberQueryRead: false });
    const after = (await call("GET", `${WS}/members`)).body
      .members as wfe.WorkspaceMember[];
    expect(
      after.find((m) => m.user?.email === "alan@example.com")?.projectAccess
        ?.queryRead,
    ).toEqual({ mode: "none" });
  });

  it("refuses a restricted member every Foundry route its rules don't admit", async () => {
    const admitted = new Set([
      `GET ${F}/access/me`,
      `GET ${F}/ontologies`,
      `GET ${F}/ontologies/{ontologyId}`,
      `GET ${F}/ontologies/{ontologyId}/versions/{id}`,
      `GET ${F}/ontologies/{ontologyId}/loads`,
      `GET ${F}/ontologies/{ontologyId}/loads/{id}`,
      `POST ${F}/ontologies/{ontologyId}/loads/{loadId}:read`,
      `POST ${F}/ontologies/{ontologyId}/questions`,
      `GET ${F}/ontologies/{ontologyId}/questions`,
      `GET ${F}/ontologies/{ontologyId}/questions/{id}`,
      `GET ${F}/ontologies/{ontologyId}/questions/{id}/events`,
      `POST ${F}/ontologies/{ontologyId}/questions/{id}:cancel`,
      `POST ${F}/ontologies/{ontologyId}/questions/{id}:rate`,
      `GET ${F}/documents`,
      `GET ${F}/documents/{id}:content`,
      `GET ${F}/ontologies/{ontologyId}/documents`,
      `GET ${F}/ontologies/{ontologyId}/documents/{id}`,
      // With the Workflows permission, on unless turned off.
      `GET ${F}/ontologies/{ontologyId}/workflows`,
      `GET ${F}/ontologies/{ontologyId}/workflows:insights`,
      `GET ${F}/ontologies/{ontologyId}/workflows/{id}`,
      `POST ${F}/ontologies/{ontologyId}/workflows/{workflowId}/runs`,
      `GET ${F}/ontologies/{ontologyId}/workflows/{workflowId}/runs`,
      `GET ${F}/ontologies/{ontologyId}/workflows/{workflowId}/runs/{id}`,
      `POST ${F}/ontologies/{ontologyId}/workflows/{workflowId}/runs/{id}:finish`,
      `GET ${F}/ontologies/{ontologyId}/workflows/{workflowId}/runs/{id}/accesses`,
      // The pinned dashboards, whose tiles it reads through its grants.
      `GET ${F}/dashboards`,
      `GET ${F}/dashboards/{id}`,
      // Founder, read only, in its own threads: no cards, runtime or helpers.
      `POST ${F}/agent/turns`,
      `GET ${F}/agent/threads`,
      `GET ${F}/agent/threads/{id}`,
      `DELETE ${F}/agent/threads/{id}`,
      `GET ${F}/agent/turns/{id}/events`,
      `POST ${F}/agent/turns/{id}:cancel`,
      // And keeps them its own way: pins, groups, settling.
      `PATCH ${F}/agent/threads/{id}`,
      `POST ${F}/agent/thread-groups`,
      `PATCH ${F}/agent/thread-groups/{id}`,
      `DELETE ${F}/agent/thread-groups/{id}`,
      `PUT ${F}/agent/thread-settings`,
      // Review cards: the summary, which answers it with none.
      `GET ${F}/review-summary`,
      // How the workspace's answers read, which its answers follow.
      `GET ${F}/answer-settings`,
      // What its role may do, which the shell reads to show it.
      `GET ${F}/roles`,
      // Slack: the install, and its own link.
      `GET ${F}/slack`,
      `POST ${F}/slack/links:preview`,
      `POST ${F}/slack/links`,
      `DELETE ${F}/slack/links/{slackUserId}`,
      // Its own Gmail.
      `GET ${F}/gmail`,
      `POST ${F}/gmail:start`,
      `POST ${F}/gmail:finish`,
      `DELETE ${F}/gmail`,
      // And the emails Founder drafted for it.
      `GET ${F}/agent/gmail-drafts/{id}`,
      `POST ${F}/agent/gmail-drafts/{id}:send`,
      `POST ${F}/agent/gmail-drafts/{id}:close`,
    ]);
    const foundry = routes.filter((r) =>
      /^\/v1\/(foundry|workspaces\/\{workspaceId\}\/foundry)/.test(r.path),
    );
    expect(foundry.length).toBeGreaterThan(60);
    for (const r of foundry) {
      const path = r.path
        .replace("{workspaceId}", "ws_acme")
        .replace(/\{\w+\}/g, "x");
      const key = `${r.method} ${r.path.replace("{workspaceId}", "ws_acme")}`;
      const reply = await eve(
        r.method,
        path + (path.startsWith("/v1/foundry") ? "?workspaceId=ws_acme" : ""),
        { workspaceId: "ws_acme" },
      );
      if (admitted.has(key)) continue;
      expect(refusal(reply), key).toEqual([
        403,
        "source grants don't allow this call",
      ]);
    }
    // An ontology its grants don't cover isn't there; documents only by id.
    expect((await eve("GET", O)).status).toBe(404);
    expect(refusal(await eve("GET", `${F}/documents`))).toEqual([
      403,
      "source grants let a grantee name documents only by id",
    ]);
    expect((await eve("GET", `${F}/ontologies`)).body.ontologies).toEqual([]);
    expect((await eve("GET", `${A}/me`)).body).toEqual({
      grantee: true,
      hasGrants: true,
      ontologyIds: [],
      partialOntologyIds: [],
      workflows: true,
    });
    // The WFE's own routes answer as for any member, but query-read: Eve
    // holds no query access.
    expect((await eve("GET", `${WS}/members`)).status).toBe(200);
    expect(
      (
        await eve("POST", "/v1/databases:query-read", {
          database: { tenantId: "ten_acme_contracts" },
          queryJson: "{}",
        })
      ).status,
    ).toBe(403);
    // Ada and Alan aren't grantees.
    expect((await call("GET", `${A}/me`)).body.grantee).toBe(false);
    expect(
      (await call("GET", `${F}/connectors`, undefined, "usr_alan")).status,
    ).toBe(200);
  });

  it("turns a principal's Workflows off and on, and a team's off for its members", async () => {
    const W = `${O}/workflows`;
    const set = (
      principal: wfe.FoundryPrincipal,
      targets: wfe.FoundryAccessTarget[],
      workflows?: boolean,
    ) => call("PUT", `${A}/grants`, { principal, targets, workflows });
    // On until turned off: Eve, who holds nothing of a load yet, reaches the
    // ontology check, not the permission's.
    expect((await eve("GET", `${A}/me`)).body.workflows).toBe(true);
    expect((await eve("GET", W)).status).toBe(404);
    const off = await set(user("usr_eve"), [general], false);
    expect(off.body.workflows).toBe(false);
    expect(refusal(await eve("GET", W))).toEqual([403, WORKFLOWS_OFF]);
    expect((await eve("GET", `${A}/me`)).body.workflows).toBe(false);
    expect((await call("GET", A)).body.workflowsOff).toEqual([user("usr_eve")]);
    // A save that leaves it out keeps it; on again, it is.
    expect((await set(user("usr_eve"), [general])).body.workflows).toBe(false);
    expect((await set(user("usr_eve"), [general], true)).body.workflows).toBe(
      true,
    );
    expect((await eve("GET", W)).status).toBe(404);
    // Off for a team of hers is off for her, until the team goes.
    const team = (
      await call("POST", `${A}/teams`, {
        name: "Sales",
        memberUserIds: ["usr_eve"],
      })
    ).body.team as wfe.FoundryTeam;
    await set({ kind: "KIND_TEAM", id: team.id! }, [], false);
    expect(refusal(await eve("GET", W))).toEqual([403, WORKFLOWS_OFF]);
    await call("DELETE", `${A}/teams/${team.id}`);
    expect((await call("GET", A)).body.workflowsOff).toEqual([]);
    expect((await eve("GET", W)).status).toBe(404);
  });

  it("covers a load once every table and set it holds is granted", async () => {
    const { load, doc } = await loaded();
    expect(await contractsAccess()).toEqual({
      ontologyId: "ont_acme_contracts",
      loadId: load,
      inputs: {
        tables: [
          { connectorId: "conn_acme_stripe", table: "customers" },
          { connectorId: "conn_acme_stripe", table: "invoices" },
        ],
        documentSets: [{ documentSetId: "set_acme_general", connectorId: "" }],
        enrichment: false,
        uncoverable: false,
      },
      readers: [],
      // Eve's General is part of what it holds.
      partialReaders: [user("usr_eve")],
    });
    // One table isn't both: she holds part of it.
    await grant(user("usr_eve"), [
      general,
      {
        kind: "KIND_TABLE",
        connectorId: "conn_acme_stripe",
        table: "customers",
      },
    ]);
    expect((await eve("GET", `${A}/me`)).body).toMatchObject({
      ontologyIds: ["ont_acme_contracts"],
      partialOntologyIds: ["ont_acme_contracts"],
      workflows: true,
    });
    await grant(user("usr_eve"), [
      general,
      {
        kind: "KIND_TABLE",
        connectorId: "conn_acme_stripe",
        table: "customers",
      },
      {
        kind: "KIND_TABLE",
        connectorId: "conn_acme_stripe",
        table: "invoices",
      },
    ]);
    expect((await eve("GET", `${A}/me`)).body).toMatchObject({
      ontologyIds: ["ont_acme_contracts"],
      partialOntologyIds: [],
      workflows: true,
    });
    // The connector covers every table; the grant kept keeps its id.
    const before = (await call("GET", A)).body
      .grants as wfe.FoundryAccessGrant[];
    const set = await grant(user("usr_eve"), [general, stripe]);
    expect(
      set.body.grants.map((g: wfe.FoundryAccessGrant) => g.target!.kind),
    ).toEqual(["KIND_DOCUMENT_SET", "KIND_CONNECTOR"]);
    expect(set.body.grants[0].id).toBe(before[0]!.id);
    expect(await contractsAccess()).toMatchObject({
      readers: [user("usr_eve")],
      partialReaders: [],
    });

    // What Eve sees: the ontology without its database or versions, its
    // one load without jobs, its version without cards.
    const list = (await eve("GET", `${F}/ontologies`)).body.ontologies;
    expect(list).toEqual([
      {
        id: "ont_acme_contracts",
        name: "Customer contracts",
        createdAt: expect.any(String),
        currentLoad: {
          id: load,
          version: "foundry-v3",
          finishedAt: expect.any(String),
          // The version the load is read at, which its loads name too.
          versionId: "ver_seed_3",
        },
        subgraphScopes: true,
      },
    ]);
    expect((await eve("GET", O)).body.ontology).toEqual(list[0]);
    const loads = (await eve("GET", `${O}/loads`)).body.loads;
    expect(loads).toEqual([
      expect.objectContaining({
        id: load,
        versionId: "ver_seed_3",
        jobs: [],
        usdMicros: "0",
        enrichment: null,
      }),
    ]);
    expect((await eve("GET", `${O}/loads/other`)).status).toBe(404);
    // How fresh the connectors behind it are: only those of the tables it
    // reads, with no settings or a sync's own words.
    const alone = (await eve("GET", `${O}/loads/${load}`)).body
      .load as wfe.FoundryLoad;
    expect(alone.sources!.map((s) => s.connectorId)).toEqual(
      alone.sources!.map(() => "conn_acme_stripe"),
    );
    expect(alone.connectors).toEqual([
      expect.objectContaining({
        connectorId: "conn_acme_stripe",
        kind: "stripe",
        problem: "",
      }),
    ]);
    const allowed = [
      "connectorId",
      "name",
      "kind",
      "syncedAt",
      "lastSyncId",
      "lastSyncStatus",
      "lastSyncFinishedAt",
      "problem",
      "nextSyncAt",
      "syncEverySeconds",
      "pushed",
    ];
    expect(
      Object.keys(alone.connectors![0]!).filter((k) => !allowed.includes(k)),
    ).toEqual([]);
    expect(JSON.stringify(alone.connectors)).not.toMatch(
      /config|secret|error/i,
    );
    expect((await eve("GET", `${O}/versions/ver_seed_3`)).status).toBe(200);
    expect((await eve("GET", `${O}/versions/ver_seed_1`)).status).toBe(404);
    expect(
      (await eve("POST", `${O}/loads/other:read`, { readsJson: "[]" })).status,
    ).toBe(404);
    // Renewals has no load: not there.
    expect((await eve("GET", `${F}/ontologies/ont_acme_renewals`)).status).toBe(
      404,
    );
    // Documents by id, in sets it holds.
    expect(
      (await eve("GET", `${F}/documents?ids=${doc}`)).body.documents.map(
        (d: wfe.FoundryDocument) => d.id,
      ),
    ).toEqual([doc]);
    // The documents its load holds: their text and their page, never
    // their bytes.
    expect((await eve("GET", `${F}/documents/${doc}:content`)).status).toBe(
      200,
    );
    expect((await eve("GET", `${F}/documents/${doc}:bytes`)).status).toBe(403);
    expect(
      (await eve("GET", `${O}/documents`)).body.documents.map(
        (d: wfe.FoundryDocument) => d.id,
      ),
    ).toEqual([doc]);
    expect((await eve("GET", `${O}/documents/${doc}`)).status).toBe(200);
    await grant(user("usr_eve"), [stripe]);
    expect(
      (await eve("GET", `${F}/documents?ids=${doc}`)).body.documents,
    ).toEqual([]);
    expect((await eve("GET", `${F}/documents/${doc}:content`)).status).toBe(
      404,
    );
    // Stripe alone still holds part of it, without the document.
    expect((await eve("GET", `${F}/ontologies`)).body.ontologies).toEqual([
      expect.objectContaining({
        id: "ont_acme_contracts",
        partialAccess: true,
      }),
    ]);
    expect((await eve("GET", `${O}/documents`)).body.documents).toEqual([]);
    expect((await eve("GET", `${O}/documents/${doc}`)).status).toBe(404);
    await grant(user("usr_eve"), []);
    expect((await eve("GET", `${F}/ontologies`)).body.ontologies).toEqual([]);
  });

  it("gives everything in the workspace, sets made later included, and keeps it past a connector's deletion", async () => {
    const { load, doc } = await loaded();
    const set = await grant(user("usr_eve"), [everything]);
    expect(set.status).toBe(200);
    expect(
      set.body.grants.map((g: wfe.FoundryAccessGrant) => g.target),
    ).toEqual([STORED_EVERYTHING]);
    // Every table and set the load holds: all of it.
    expect(await contractsAccess()).toMatchObject({
      loadId: load,
      readers: [user("usr_eve")],
      partialReaders: [],
    });
    expect((await eve("GET", `${A}/me`)).body).toMatchObject({
      ontologyIds: ["ont_acme_contracts"],
      partialOntologyIds: [],
    });
    expect((await eve("GET", `${F}/documents/${doc}:content`)).status).toBe(
      200,
    );
    // A set made after the grant is given too.
    const board = (await call("POST", `${F}/document-sets`, { name: "Board" }))
      .body.set as wfe.FoundryDocumentSet;
    expect(
      (
        await call("POST", `${F}/documents/${doc}:move`, {
          setId: board.id,
        })
      ).status,
    ).toBe(200);
    expect(
      (await eve("GET", `${F}/documents?ids=${doc}`)).body.documents.map(
        (d: wfe.FoundryDocument) => d.id,
      ),
    ).toEqual([doc]);
    // Everything names no connector, so deleting one keeps it.
    expect(
      (await call("DELETE", `${F}/connectors/conn_acme_stripe`)).status,
    ).toBe(200);
    expect(
      ((await call("GET", A)).body.grants as wfe.FoundryAccessGrant[])
        .filter((g) => g.principal?.id === "usr_eve")
        .map((g) => g.target),
    ).toEqual([STORED_EVERYTHING]);
    // The load still holds its tables, which no grant gives any longer.
    expect((await eve("GET", `${A}/me`)).body).toMatchObject({
      ontologyIds: ["ont_acme_contracts"],
      partialOntologyIds: ["ont_acme_contracts"],
    });
    // It names nothing.
    expect(
      refusal(
        await grant(user("usr_eve"), [
          { kind: "KIND_WORKSPACE", documentSetId: "set_acme_general" },
        ]),
      ),
    ).toEqual([
      400,
      `access: a workspace grant can't name connector "", table "" and set "set_acme_general"`,
    ]);
  });

  it("holds every connector, table and set with everything, so narrowing it needs no check", async () => {
    // Alan, given raw access since he was given everything.
    Object.assign(config, { memberQueryRead: false });
    expect((await grant(user("usr_alan"), [everything])).status).toBe(200);
    Object.assign(config, { memberQueryRead: true });
    expect((await grant(user("usr_alan"), [everything])).status).toBe(200);
    // From everything to sources one by one is narrowing.
    expect(
      (
        await grant(user("usr_alan"), [
          stripe,
          general,
          { ...stripe, kind: "KIND_TABLE", table: "customers" },
        ])
      ).status,
    ).toBe(200);
    // Back to everything, or People enrichment beside it, is new.
    expect(refusal(await grant(user("usr_alan"), [everything]))?.[1]).toContain(
      "take that access away in the Helix dashboard first",
    );
    Object.assign(config, { memberQueryRead: false });
    await grant(user("usr_alan"), [everything]);
    Object.assign(config, { memberQueryRead: true });
    expect(
      refusal(
        await grant(user("usr_alan"), [
          everything,
          { kind: "KIND_ENRICHMENT" },
        ]),
      )?.[1],
    ).toContain("take that access away in the Helix dashboard first");
  });

  it("lets a grantee ask its load and see only its own questions", async () => {
    const { load } = await loaded();
    await grant(user("usr_eve"), [general, stripe]);
    const Q = `${O}/questions`;
    const mine = await eve("POST", Q, {
      question: "Who signed?",
      clientToken: "e1",
    });
    expect(mine.body.question).toMatchObject({ loadId: load });
    expect(
      refusal(
        await eve("POST", Q, {
          question: "x",
          clientToken: "e2",
          loadId: "load_other",
        }),
      ),
    ).toEqual([404, "load not found"]);
    const ada = (
      await call("POST", Q, { question: "Totals?", clientToken: "a1" })
    ).body.question;
    const ids = async (as: "usr_ada" | "usr_eve") =>
      (await call("GET", Q, undefined, as)).body.questions.map(
        (q: wfe.FoundryQuestion) => q.id,
      );
    expect(await ids("usr_eve")).toEqual([mine.body.question.id]);
    expect(await ids("usr_ada")).toEqual([ada.id, mine.body.question.id]);
    expect((await eve("GET", `${Q}/${ada.id}`)).status).toBe(404);
    expect((await eve("GET", `${Q}/${ada.id}/events`)).status).toBe(404);
    expect((await eve("POST", `${Q}/${ada.id}:cancel`, {})).status).toBe(404);
    // Another's thread isn't one to add to, nor its client token.
    expect(
      refusal(
        await eve("POST", Q, {
          question: "And?",
          clientToken: "e3",
          threadId: ada.id,
        }),
      ),
    ).toEqual([404, "thread not found"]);
    expect(
      (await eve("POST", Q, { question: "Totals?", clientToken: "a1" })).status,
    ).toBe(400);
    expect(
      (await eve("POST", `${Q}/${mine.body.question.id}:cancel`, {})).status,
    ).toBe(200);
  });

  it("holds a team's grants for its members", async () => {
    await loaded();
    const team = (
      await call("POST", `${A}/teams`, {
        name: " Sales ",
        memberUserIds: ["usr_eve", "usr_eve"],
      })
    ).body.team as wfe.FoundryTeam;
    expect(team).toMatchObject({ name: "Sales", memberUserIds: ["usr_eve"] });
    await grant({ kind: "KIND_TEAM", id: team.id! }, [stripe]);
    // Eve holds General herself and Stripe through Sales; neither principal's
    // own grants cover the load.
    expect((await eve("GET", `${A}/me`)).body.ontologyIds).toEqual([
      "ont_acme_contracts",
    ]);
    expect((await contractsAccess())!.readers).toEqual([]);
    expect(
      refusal(
        await call("POST", `${A}/teams`, { name: "sales", memberUserIds: [] }),
      ),
    ).toEqual([409, "the workspace has a team of that name"]);
    expect(
      refusal(
        await call("POST", `${A}/teams`, { name: " ", memberUserIds: [] }),
      ),
    ).toEqual([400, "a team's name is 1 to 120 characters"]);
    expect(
      refusal(
        await call("POST", `${A}/teams`, {
          name: "Ops",
          memberUserIds: ["usr_nobody"],
        }),
      ),
    ).toEqual([400, "usr_nobody is not a member of the workspace"]);
    // Renamed with its members replaced; then deleted with its grants.
    const renamed = await call("PUT", `${A}/teams/${team.id}`, {
      name: "Revenue",
      memberUserIds: [],
    });
    expect(renamed.body.team).toMatchObject({
      name: "Revenue",
      memberUserIds: [],
    });
    // Her own General is still part of it.
    expect((await eve("GET", `${A}/me`)).body.partialOntologyIds).toEqual([
      "ont_acme_contracts",
    ]);
    expect((await call("DELETE", `${A}/teams/${team.id}`)).status).toBe(200);
    expect(
      ((await call("GET", A)).body.grants as wfe.FoundryAccessGrant[]).map(
        (g) => g.principal!.kind,
      ),
    ).toEqual(["KIND_USER"]);
    expect((await call("DELETE", `${A}/teams/${team.id}`)).status).toBe(404);
    expect(
      (
        await call("PUT", `${A}/teams/${team.id}`, {
          name: "X",
          memberUserIds: [],
        })
      ).status,
    ).toBe(404);
  });

  describe("a grantee who holds part of a load", () => {
    const customersTable: wfe.FoundryAccessTarget = {
      kind: "KIND_TABLE",
      connectorId: "conn_acme_stripe",
      table: "customers",
    };
    const invoicesTable: wfe.FoundryAccessTarget = {
      kind: "KIND_TABLE",
      connectorId: "conn_acme_stripe",
      table: "invoices",
    };
    /** Reads as Eve, each outcome held to read_result.json. */
    const read = async (load: string, reads: unknown[]) => {
      const r = await eve("POST", `${O}/loads/${load}:read`, {
        readsJson: JSON.stringify(reads),
      });
      expect(r.status).toBe(200);
      const body = JSON.parse(r.body.resultJson);
      expect(contractErrors("read_result", body)).toEqual([]);
      return body.results as any[];
    };
    const rows = (
      type: string,
      columns: unknown[],
      more: Record<string, unknown> = {},
    ) => ({
      query: { start: { type }, return: { rows: { columns, ...more } } },
    });

    it("sees the version as its sources fill it", async () => {
      await loaded();
      await grant(user("usr_eve"), [customersTable]);
      const v = (await eve("GET", `${O}/versions/ver_seed_3`)).body.version;
      expect(v.definition.ontology_toml).toContain("[types.Customer]");
      for (const gone of [
        "types.Invoice",
        "types.Contract",
        "billed_to",
        "signed_with",
        "under_contract",
        "invoice_under_contract",
      ])
        expect(v.definition.ontology_toml).not.toContain(gone);
      // Only what names the files, and nothing else of the definition.
      expect(v.definition.mappings_toml).not.toContain("mappings.");
      expect(v.definition.mappings_toml).not.toContain("extractions.");
      expect(Object.keys(v.definition).sort()).toEqual([
        "format",
        "mappings_toml",
        "ontology_toml",
        "status",
      ]);
      expect(v.generationId).toBe("");
      expect(v.documentSetIds).toEqual([]);
      const list = (await eve("GET", `${F}/ontologies`)).body.ontologies;
      expect(list[0].partialAccess).toBe(true);
      // Holding it all, the version is the version, cards aside.
      await grant(user("usr_eve"), [general, stripe]);
      const whole = (await eve("GET", `${O}/versions/ver_seed_3`)).body.version;
      expect(whole.definition.ontology_toml).toContain("[types.Invoice]");
      expect(whole.generationId).toBe("gen_seed_4");
      // Without what drafting it found and cost.
      for (const gone of ["summary", "usage", "rules", "parent_version_id"])
        expect(whole.definition[gone]).toBeUndefined();
      for (const item of Object.values<Record<string, unknown>>(
        whole.definition.draft?.draft?.items || {},
      )) {
        expect(item.rationale).toBeUndefined();
        expect(item.card).toBeUndefined();
      }
      expect(
        (await eve("GET", `${F}/ontologies`)).body.ontologies[0].partialAccess,
      ).toBeUndefined();
    });

    it("is told of the days and shortfalls of the tables it reads alone", async () => {
      const { load } = await loaded();
      const short = {
        period: "2026-08",
        countedTable: "customers",
        sourceCount: "12",
        readCount: "0",
      };
      Object.assign(config, {
        loadCoverage: {
          customers: {
            coveredFrom: "2026-07-01",
            coveredThrough: "2026-11-30",
            short: [short, { ...short, countedTable: "invoices" }],
          },
          invoices: { coveredFrom: "2026-01-01", coveredThrough: "2026-11-30" },
        },
      });
      await grant(user("usr_eve"), [customersTable]);
      const sources = (await eve("GET", `${O}/loads/${load}`)).body.load
        .sources as wfe.FoundryLoadSource[];
      expect(sources).toHaveLength(1);
      expect(sources[0]).toMatchObject({
        table: "customers",
        coveredFrom: "2026-07-01",
        coveredThrough: "2026-11-30",
        short: [short, { period: "2026-08" }],
      });
      expect(sources[0]!.short![1]).toEqual({ period: "2026-08" });
    });

    it("reads only what it holds, and can't filter or count the rest", async () => {
      Object.assign(config, { invoiceOnlyCustomers: 90 });
      const { load } = await loaded();
      await grant(user("usr_eve"), [customersTable]);
      const [view, first, paged, count, byId, byIdSort, gone, hidden] =
        await read(load, [
          { view: {} },
          rows("Customer", [{ at: 0 }, { at: 0, prop: "currency" }], {
            limit: 100,
          }),
          rows("Customer", [{ at: 0 }], { limit: 100, offset: 100 }),
          { query: { start: { type: "Customer" }, return: { count: {} } } },
          {
            query: {
              start: {
                type: "Customer",
                where: [{ prop: "customer_id", op: "=", value: "x" }],
              },
              return: { rows: { columns: [{ at: 0 }] } },
            },
          },
          rows("Customer", [{ at: 0 }], {
            order_by: { at: 0, prop: "customer_id" },
          }),
          { entity: { type: "Customer", id: "cus_00001" } },
          rows("Invoice", [{ at: 0 }]),
        ]);
      expect(view.ok.partial).toEqual(
        expect.arrayContaining(["Customer", "Customer.customer_id"]),
      );
      // The first 90 of Customer are the invoices table's alone, and the read
      // reads past them: its limit says nothing of what it left out.
      expect(first.ok.result.rows).toHaveLength(64);
      expect(first.ok.result.total).toBe(64);
      expect(first.ok.result.more).toBeUndefined();
      expect(first.ok.stats).toMatchObject({ matched: 0, patterns: 0 });
      expect(first.ok.result.rows[0].cells[0].id).not.toMatch(/^cus_0/);
      // Its name is its id: its stored name may be another source's.
      expect(first.ok.result.rows[0].cells[0].name).toBe(
        first.ok.result.rows[0].cells[0].id,
      );
      // Where a page ended would say how much it can't see.
      expect(paged.error).toMatchObject({
        code: "not_visible",
        pointer: "/return/rows/offset",
      });
      expect(count.error).toMatchObject({
        code: "not_visible",
        pointer: "/start/type",
      });
      expect(byId.error).toMatchObject({
        code: "not_visible",
        pointer: "/start/where/0/prop",
      });
      expect(byIdSort.error).toMatchObject({
        code: "not_visible",
        pointer: "/return/rows/order_by/prop",
      });
      expect(gone.error.code).toBe("unknown_entity");
      expect(hidden.error.code).toBe("invalid");
    });

    it("settles a value from what it holds", async () => {
      const { load } = await loaded();
      // General alone: Customer isn't created by what it holds; Contract is.
      await grant(user("usr_eve"), [general]);
      const [contracts, customers] = await read(load, [
        rows("Contract", [{ at: 0 }, { at: 0, prop: "term_months" }]),
        rows("Customer", [{ at: 0 }]),
      ]);
      expect(contracts.ok.result.rows.length).toBeGreaterThan(0);
      expect(customers.error.code).toBe("invalid");
      // The customers table alone: its row's currency stands, what documents
      // say of it aside, and the row's rows only.
      await grant(user("usr_eve"), [customersTable]);
      const [row, evidence] = await read(load, [
        rows("Customer", [{ at: 0 }, { at: 0, prop: "currency" }], {
          limit: 1,
        }),
        {
          evidence: {
            entity: { type: "Customer", id: "cus_GLOBEX01" },
            prop: "currency",
          },
        },
      ]);
      expect(row.ok.result.rows[0].cells[1]).toEqual(expect.any(String));
      expect(
        evidence.ok.items.every((i: { kind: string }) => i.kind === "row"),
      ).toBe(true);
    });

    it("reads a column it settles at most 100 rows at a time", async () => {
      Object.assign(config, { invoiceOnlyCustomers: 150 });
      const { load } = await loaded();
      await grant(user("usr_eve"), [invoicesTable]);
      const [settling, plain] = await read(load, [
        rows("Customer", [{ at: 0 }, { at: 0, prop: "customer_id" }], {
          limit: 200,
        }),
        rows("Customer", [{ at: 0 }], { limit: 200 }),
      ]);
      expect(settling.ok.result.rows).toHaveLength(100);
      expect(settling.ok.result.total).toBe(100);
      expect(plain.ok.result.rows.length).toBeGreaterThan(100);
      expect(plain.ok.result.total).toBe(plain.ok.result.rows.length);
    });

    it("shows a keyed entity by a row it holds, never by a document alone", async () => {
      Object.assign(config, { invoiceOnlyCustomers: 5 });
      const { load } = await loaded();
      // Invoices and documents: a customer only the customers table states
      // stays out, whatever a document says of it.
      await grant(user("usr_eve"), [invoicesTable, general]);
      const [shown, globex] = await read(load, [
        rows("Customer", [{ at: 0 }], { limit: 200 }),
        { entity: { type: "Customer", id: "cus_GLOBEX01" } },
      ]);
      const ids = shown.ok.result.rows.map(
        (r: { cells: { id: string }[] }) => r.cells[0]!.id,
      );
      expect(ids).toContain("cus_00001");
      expect(ids).not.toContain("cus_GLOBEX01");
      expect(globex.error.code).toBe("unknown_entity");
      // The customers table states it.
      await grant(user("usr_eve"), [customersTable]);
      const [held] = await read(load, [
        { entity: { type: "Customer", id: "cus_GLOBEX01" } },
      ]);
      expect(held.ok).toBeDefined();
    });

    it("gives a grantee its own budget, and refusals that say nothing of the workspace", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: false, now: Date.now() });
      await loaded();
      await grant(user("usr_eve"), [customersTable]);
      const ask = (who: typeof eve, clientToken: string) =>
        who("POST", `${O}/questions`, { question: "Who?", clientToken });
      const budget = async () =>
        (await eve("GET", `${O}/questions`)).body.budget;
      expect(await budget()).toMatchObject({
        monthlyUsdMicros: "10000000",
        spentUsdMicros: "0",
        hourlyLimit: 10,
      });
      // Someone else's spend isn't in it.
      Object.assign(config, { askSpentUsdMicros: 1_000_000 });
      expect((await budget()).spentUsdMicros).toBe("0");
      Object.assign(config, { askSpentUsdMicros: 0 });
      // Its own hour.
      for (const i of Array.from({ length: 10 }, (_, n) => n))
        expect((await ask(eve, `own${i}`)).status).toBe(200);
      const own = await ask(eve, "own10");
      expect(own.status).toBe(429);
      expect(own.body.message).toBe(
        "you have asked 10 questions in the last hour; try again later",
      );
      // Its own month, its live questions at their caps.
      later(3_700_000);
      Object.assign(config, { askGranteeSpentUsdMicros: 9_800_000 });
      expect(Number((await budget()).spentUsdMicros)).toBeGreaterThan(
        9_800_000,
      );
      const spent = await ask(eve, "own11");
      expect(spent.status).toBe(400);
      expect(spent.body.message).toBe(
        "you have spent this month's $10.00 of questions",
      );
      Object.assign(config, { askGranteeSpentUsdMicros: 0 });
      // The workspace's month, in words that don't say what it spent.
      Object.assign(config, { askSpentUsdMicros: 30_000_000 });
      const month = await ask(eve, "own12");
      expect(month.status).toBe(400);
      expect(month.body.message).toBe(
        "this workspace's questions are used up for the month",
      );
      expect((await ask(call as typeof eve, "ada1")).body.message).toContain(
        "the workspace has spent this month's",
      );
      Object.assign(config, { askSpentUsdMicros: 0 });
      // The workspace's hour, likewise.
      later(3_700_000);
      for (const i of Array.from({ length: 200 }, (_, n) => n))
        expect((await ask(call as typeof eve, `ada-hour${i}`)).status).toBe(
          200,
        );
      const hour = await ask(eve, "own13");
      expect(hour.status).toBe(429);
      expect(hour.body.message).toBe(
        "too many questions have been asked here in the last hour; try again later",
      );
      expect(
        (await ask(call as typeof eve, "ada-past")).body.message,
      ).toContain("the workspace has asked 200 questions");
    });

    it("answers a question from what it holds, and keeps what it read", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: false, now: Date.now() });
      Object.assign(config, { askStepMs: 10 });
      const { load } = await loaded();
      await grant(user("usr_eve"), [customersTable]);
      const q = (
        await eve("POST", `${O}/questions`, {
          question: "Who are they?",
          clientToken: "part",
        })
      ).body.question;
      expect(q.loadId).toBe(load);
      later(60_000);
      const asked = (await eve("GET", `${O}/questions/${q.id}`)).body.question;
      expect(asked.status).toBe("answered");
      const result = JSON.parse(asked.resultJson);
      expect(contractErrors("ask_result", result)).toEqual([]);
      expect(JSON.stringify(result)).not.toContain("Invoice");
      const events = (await eve("GET", `${O}/questions/${q.id}/events`)).body
        .events;
      const tools = events
        .map((e: { eventJson: string }) => JSON.parse(e.eventJson))
        .filter((e: { event: string }) => e.event === "tool_call")
        .map((e: { tool: string }) => e.tool);
      // It reads no past (4.7.0): no history, no changes, no valid times.
      expect(tools).not.toContain("helix_query");
      expect(tools).not.toContain("history_of");
      expect(tools).not.toContain("changes");
      expect(JSON.stringify(result)).not.toContain('"valid"');
      expect(tools).toContain("query");
      // Its answer goes with what it read.
      await grant(user("usr_eve"), [general]);
      expect((await eve("GET", `${O}/questions/${q.id}`)).status).toBe(404);
      await grant(user("usr_eve"), [customersTable]);
      expect((await eve("GET", `${O}/questions/${q.id}`)).status).toBe(200);
    });

    it("asks through a view, with no history, when it holds all of the load", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: false, now: Date.now() });
      Object.assign(config, { askStepMs: 10 });
      await loaded();
      await grant(user("usr_eve"), [general, stripe]);
      const q = (
        await eve("POST", `${O}/questions`, {
          question: "Who signed it?",
          clientToken: "whole",
        })
      ).body.question;
      later(60_000);
      const asked = (await eve("GET", `${O}/questions/${q.id}`)).body.question;
      expect(asked.status).toBe("answered");
      const result = JSON.parse(asked.resultJson);
      expect(contractErrors("ask_result", result)).toEqual([]);
      // No tool reads the graph as stored under any view, whole ones too.
      const tools = (
        await eve("GET", `${O}/questions/${q.id}/events`)
      ).body.events
        .map((e: { eventJson: string }) => JSON.parse(e.eventJson))
        .filter((e: { event: string }) => e.event === "tool_call")
        .map((e: { tool: string }) => e.tool);
      expect(tools).not.toContain("helix_query");
      expect(tools).not.toContain("history_of");
      expect(tools).not.toContain("changes");
      expect(JSON.stringify(result)).not.toContain('"version"');
      expect(
        result.citations.map((c: { marker: string }) => c.marker),
      ).not.toContain("c11");
      expect(tools.at(-1)).toBe("answer");
    });

    it("declines a question about another time as uncovered", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: false, now: Date.now() });
      Object.assign(config, { askStepMs: 10, askOutcome: "cannot_answer" });
      await loaded();
      await grant(user("usr_eve"), [customersTable]);
      const q = (
        await eve("POST", `${O}/questions`, {
          question: "Which customers did we have last March?",
          clientToken: "part-past",
        })
      ).body.question;
      later(60_000);
      const asked = (await eve("GET", `${O}/questions/${q.id}`)).body.question;
      expect(asked.status).toBe("cannot_answer");
      const result = JSON.parse(asked.resultJson);
      expect(contractErrors("ask_result", result)).toEqual([]);
      expect(result).toMatchObject({ kind: "uncovered" });
      const declined = (
        await eve("GET", `${O}/questions/${q.id}/events`)
      ).body.events
        .map((e: { eventJson: string }) => JSON.parse(e.eventJson))
        .find((e: { tool?: string }) => e.tool === "cannot_answer");
      expect(declined.input).toMatchObject({ kind: "uncovered" });
    });

    it("pages a whole type by offset, with its total", async () => {
      Object.assign(config, { invoiceOnlyCustomers: 150 });
      const { load } = await loaded();
      await grant(user("usr_eve"), [general, stripe]);
      const [first, last, tooDeep] = await read(load, [
        rows("Customer", [{ at: 0 }], { limit: 200 }),
        rows("Customer", [{ at: 0 }], { limit: 200, offset: 200 }),
        rows("Customer", [{ at: 0 }], { offset: 10_001 }),
      ]);
      expect(first.ok.result.rows).toHaveLength(200);
      expect(first.ok.result.total).toBe(214);
      expect(first.ok.result.more).toBeUndefined();
      expect(last.ok.result.rows).toHaveLength(14);
      expect(tooDeep.error).toMatchObject({
        code: "invalid",
        pointer: "/return/rows/offset",
      });
    });
  });

  it("previews who a change cuts off", async () => {
    const { doc } = await loaded();
    const preview = (change: unknown) =>
      call("POST", `${A}:preview`, { change });
    // Eve's General alone reads only part of it: nobody loses all of it. With
    // no grant at all, there is nothing to tell.
    expect(
      (await preview({ deleteConnector: "conn_acme_stripe" })).body,
    ).toEqual({ losses: [] });
    await grant(user("usr_eve"), []);
    expect(
      (await preview({ deleteConnector: "conn_acme_stripe" })).body,
    ).toEqual({});
    await grant(user("usr_eve"), [general, stripe]);
    const loss = {
      principal: user("usr_eve"),
      ontologyId: "ont_acme_contracts",
      keepsPart: false,
    };
    // Without Stripe, her General is still part of it.
    expect(
      (await preview({ deleteConnector: "conn_acme_stripe" })).body.losses,
    ).toEqual([{ ...loss, keepsPart: true }]);
    expect(
      (await preview({ deleteConnector: "conn_acme_shop" })).body.losses,
    ).toEqual([]);
    // Version 2 reads the Shop database's tables, which Eve doesn't hold.
    expect(
      (
        await preview({
          loadVersion: {
            ontologyId: "ont_acme_contracts",
            versionId: "ver_seed_2",
          },
        })
      ).body.losses,
    ).toEqual([loss]);
    expect(
      (
        await preview({
          loadVersion: {
            ontologyId: "ont_acme_contracts",
            versionId: "ver_seed_3",
          },
        })
      ).body.losses,
    ).toEqual([]);
    // Moving the contract to a set she doesn't hold: Stripe stays hers.
    const set = (await call("POST", `${F}/document-sets`, { name: "Board" }))
      .body.set;
    expect(
      (
        await preview({
          moveDocument: { documentId: doc, documentSetId: set.id },
        })
      ).body.losses,
    ).toEqual([{ ...loss, keepsPart: true }]);
    expect(
      refusal(
        await preview({
          moveDocument: { documentId: doc, documentSetId: "set_gone" },
        }),
      ),
    ).toEqual([404, "document set not found"]);
    expect(
      refusal(
        await preview({
          loadVersion: {
            ontologyId: "ont_acme_contracts",
            versionId: "ver_gone",
          },
        }),
      ),
    ).toEqual([404, "version not found"]);
    expect(refusal(await preview({ deleteConnector: "conn_gone" }))).toEqual([
      404,
      "connector not found",
    ]);
    expect(refusal(await preview({}))).toEqual([400, "name a change"]);
    // Members can't ask.
    expect(
      (await call("POST", `${A}:preview`, { change: {} }, "usr_alan")).status,
    ).toBe(403);
  });

  it("previews a deleted connector's loss to a workspace grantee", async () => {
    await loaded();
    const preview = (change: unknown) =>
      call("POST", `${A}:preview`, { change });
    await grant(user("usr_eve"), [everything]);
    // Everything gives a connector's tables only while it is live
    // (Grants.WithoutConnector): without Stripe, General is still hers.
    expect(
      (await preview({ deleteConnector: "conn_acme_stripe" })).body.losses,
    ).toEqual([
      {
        principal: user("usr_eve"),
        ontologyId: "ont_acme_contracts",
        keepsPart: true,
      },
    ]);
    // The contracts load reads nothing of the Shop database.
    expect(
      (await preview({ deleteConnector: "conn_acme_shop" })).body.losses,
    ).toEqual([]);
  });

  it("checks grants, and drops those of a connector that is gone", async () => {
    expect(refusal(await grant({ kind: "KIND_USER" }, []))).toEqual([
      400,
      "name a principal: a user, a service credential or a team, and its id",
    ]);
    expect(
      refusal(
        await grant(user("usr_eve"), [
          { kind: "KIND_TABLE", connectorId: "conn_acme_stripe" },
        ]),
      ),
    ).toEqual([
      400,
      `access: a table grant can't name connector "conn_acme_stripe", table "" and set ""`,
    ]);
    expect(
      refusal(
        await grant(user("usr_eve"), [
          { kind: "KIND_CONNECTOR", connectorId: "conn_gone" },
        ]),
      ),
    ).toEqual([
      404,
      "a connector or document set to grant is not in the workspace",
    ]);
    // An empty list takes them all away.
    expect((await grant(user("usr_eve"), [])).body.grants).toEqual([]);
    await grant(user("usr_eve"), [stripe, { kind: "KIND_ENRICHMENT" }]);
    expect(
      (await call("DELETE", `${F}/connectors/conn_acme_stripe`)).status,
    ).toBe(200);
    expect(
      ((await call("GET", A)).body.grants as wfe.FoundryAccessGrant[]).map(
        (g) => g.target!.kind,
      ),
    ).toEqual(["KIND_ENRICHMENT"]);
    // Only owners and admins manage access.
    expect((await call("GET", A, undefined, "usr_alan")).status).toBe(403);
    expect((await grant(user("usr_eve"), [])).status).toBe(200);
  });

  it("restricts whoever sources reach, and taking them away widens nothing", async () => {
    Object.assign(config, { memberQueryRead: false });
    const lift = (userId: string) =>
        call("PUT", `${A}/members/${userId}`, { restricted: false }),
      restricted = async () =>
        (await call("GET", A)).body.restrictedUserIds as string[];
    await grant(user("usr_alan"), [stripe]);
    expect(await restricted()).toContain("usr_alan");
    expect(refusal(await lift("usr_alan"))).toEqual([
      400,
      "this member holds sources, their own or a team's; take those away first",
    ]);
    await grant(user("usr_alan"), []);
    expect(await restricted()).toContain("usr_alan");
    expect((await lift("usr_alan")).body).toEqual({ restricted: false });
    expect(await restricted()).not.toContain("usr_alan");

    // A team: its members when it gets sources, and whoever joins after.
    const team = (
      await call("POST", `${A}/teams`, {
        name: "Finance",
        memberUserIds: ["usr_alan", "usr_ada"],
      })
    ).body.team as wfe.FoundryTeam;
    expect(await restricted()).not.toContain("usr_alan");
    const principal: wfe.FoundryPrincipal = { kind: "KIND_TEAM", id: team.id! };
    await grant(principal, [stripe]);
    expect(await restricted()).toContain("usr_alan");
    expect(refusal(await lift("usr_alan"))?.[0]).toBe(400);
    await call("PUT", `${A}/teams/${team.id}`, {
      name: "Finance",
      memberUserIds: ["usr_eve"],
    });
    expect(await restricted()).toContain("usr_alan");
    expect((await lift("usr_alan")).body).toEqual({ restricted: false });

    expect(
      refusal(await grant({ kind: "KIND_TEAM", id: "team_none" }, [stripe])),
    ).toEqual([404, "the workspace has no such team"]);
  });

  it("gives sources only to whom they can confine", async () => {
    expect(refusal(await grant(user("usr_ada"), [stripe]))).toEqual([
      400,
      "only a member can be restricted: owners and admins see everything",
    ]);
    expect(refusal(await grant(user("usr_alan"), [stripe]))?.[1]).toContain(
      "take that access away in the Helix dashboard first",
    );
    expect(refusal(await grant(user("usr_nobody"), [stripe]))).toEqual([
      404,
      "member not found",
    ]);
    // Taking away is always allowed, even some of what one given raw access
    // since holds; adding isn't.
    expect((await grant(user("usr_alan"), [])).body.grants).toEqual([]);
    Object.assign(config, { memberQueryRead: false });
    await grant(user("usr_alan"), [stripe, general]);
    Object.assign(config, { memberQueryRead: true });
    expect((await grant(user("usr_alan"), [stripe])).body.grants).toHaveLength(
      1,
    );
    expect(refusal(await grant(user("usr_alan"), [general]))?.[1]).toContain(
      "take that access away in the Helix dashboard first",
    );
    // A connector down to one of its tables is narrowing too.
    expect(
      (
        await grant(user("usr_alan"), [
          { ...stripe, kind: "KIND_TABLE", table: "customers" },
        ])
      ).status,
    ).toBe(200);
    await grant(user("usr_alan"), []);

    const team = (
      await call("POST", `${A}/teams`, {
        name: "Finance",
        memberUserIds: ["usr_alan"],
      })
    ).body.team as wfe.FoundryTeam;
    const principal: wfe.FoundryPrincipal = { kind: "KIND_TEAM", id: team.id! };
    expect(refusal(await grant(principal, [stripe]))?.[1]).toContain(
      "a member of this team can write a project",
    );
    await call("PUT", `${A}/teams/${team.id}`, {
      name: "Finance",
      memberUserIds: ["usr_eve"],
    });
    await grant(principal, [stripe]);
    // Joining with raw access is refused; someone given it since doesn't stop a rename.
    expect(
      refusal(
        await call("PUT", `${A}/teams/${team.id}`, {
          name: "Finance",
          memberUserIds: ["usr_eve", "usr_alan"],
        }),
      )?.[1],
    ).toContain("a member of this team can write a project");
    Object.assign(config, { memberQueryRead: false });
    await call("PUT", `${A}/teams/${team.id}`, {
      name: "Finance",
      memberUserIds: ["usr_eve", "usr_alan"],
    });
    Object.assign(config, { memberQueryRead: true });
    expect(
      (
        await call("PUT", `${A}/teams/${team.id}`, {
          name: "Renamed",
          memberUserIds: ["usr_eve", "usr_alan"],
        })
      ).status,
    ).toBe(200);
  });

  it("keeps a synced team's name and members its group's, and leaves out whom grants can't confine", async () => {
    Object.assign(config, { directoryTeams: true });
    const teams = async () =>
      ((await call("GET", A)).body as wfe.ListFoundryAccessResponse).teams!;
    expect(await teams()).toMatchObject([
      {
        name: "Engineering",
        memberUserIds: ["usr_ada", "usr_alan"],
        directory: { provider: "Okta", leftOutUserIds: [] },
      },
      {
        name: "Finance",
        memberUserIds: ["usr_alan", "usr_eve"],
        directory: { provider: "Okta", leftOutUserIds: [] },
      },
    ]);
    const finance = (await teams()).find((t) => t.name === "Finance")!;
    const synced =
      "this team is synced from Okta: change its name and members there";
    expect(
      refusal(
        await call("PUT", `${A}/teams/${finance.id}`, {
          name: "Money",
          memberUserIds: ["usr_eve"],
        }),
      ),
    ).toEqual([400, synced]);
    expect(refusal(await call("DELETE", `${A}/teams/${finance.id}`))).toEqual([
      400,
      synced,
    ]);
    // A name a synced team has is taken; synced teams don't count toward the cap.
    expect(
      (await call("POST", `${A}/teams`, { name: "finance", memberUserIds: [] }))
        .status,
    ).toBe(409);
    for (let i = 0; i < 100; i++)
      expect(
        (
          await call("POST", `${A}/teams`, {
            name: `Team ${i}`,
            memberUserIds: [],
          })
        ).status,
      ).toBe(200);
    expect(
      refusal(
        await call("POST", `${A}/teams`, {
          name: "One more",
          memberUserIds: [],
        }),
      ),
    ).toEqual([400, "a workspace has at most 100 teams"]);

    // Alan queries databases: Finance leaves him out rather than refusing.
    const principal: wfe.FoundryPrincipal = {
      kind: "KIND_TEAM",
      id: finance.id!,
    };
    expect((await grant(principal, [stripe])).status).toBe(200);
    const after = (await teams()).find((t) => t.id === finance.id)!;
    expect(after).toMatchObject({
      memberUserIds: ["usr_eve"],
      directory: { leftOutUserIds: ["usr_alan"] },
    });
    const access = (await call("GET", A)).body as wfe.ListFoundryAccessResponse;
    expect(access.restrictedUserIds).toContain("usr_eve");
    expect(access.restrictedUserIds).not.toContain("usr_alan");
    // Taking sources away keeps him out until the next sync.
    await grant(principal, []);
    expect(
      (await teams()).find((t) => t.id === finance.id)!.directory!
        .leftOutUserIds,
    ).toEqual(["usr_alan"]);
  });

  it("restricts plain members without query access only", async () => {
    const restrict = (userId: string, restricted = true) =>
      call("PUT", `${A}/members/${userId}`, { restricted });
    expect(refusal(await restrict("usr_ada"))).toEqual([
      400,
      "only a member can be restricted: owners and admins see everything",
    ]);
    expect(refusal(await restrict("usr_alan"))).toEqual([
      400,
      "this member can write a project or query its databases outside Foundry; take that access away in the Helix dashboard first",
    ]);
    expect(refusal(await restrict("usr_nobody"))).toEqual([
      404,
      "member not found",
    ]);
    Object.assign(config, { memberQueryRead: false });
    expect((await restrict("usr_alan")).body).toEqual({ restricted: true });
    expect(
      (await call("GET", `${A}/me`, undefined, "usr_alan")).body.grantee,
    ).toBe(true);
    // Made an admin, the restriction no longer holds.
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    expect(
      (await call("GET", `${A}/me`, undefined, "usr_alan")).body.grantee,
    ).toBe(false);
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_MEMBER" });
    await grant(user("usr_eve"), []);
    expect((await restrict("usr_eve", false)).body).toEqual({
      restricted: false,
    });
    expect((await call("GET", A)).body.restrictedUserIds).toEqual(["usr_alan"]);
    expect((await eve("GET", `${F}/connectors`)).status).toBe(200);
  });

  it("sends a member without query access through grants on Ask and the graph", async () => {
    const { load } = await loaded();
    Object.assign(config, { memberQueryRead: false });
    const alan = (method: HttpMethod, path: string, body?: unknown) =>
      call(method, path, body, "usr_alan");
    // Everything else as before: every ontology, with its database.
    const list = (await alan("GET", `${F}/ontologies`)).body.ontologies;
    expect(list.map((o: wfe.FoundryOntology) => o.databaseName)).toContain(
      "contracts",
    );
    expect((await alan("GET", `${A}/me`)).body).toEqual({
      grantee: false,
      hasGrants: false,
      ontologyIds: [],
      partialOntologyIds: [],
      workflows: true,
    });
    // Asking and reading need grants; review decisions and query-read are refused.
    // The WFE's own refusal, not an ontology it can't see: it lists this one.
    const refused = await alan("GET", `${O}/questions`);
    expect(refused.status).toBe(403);
    expect(refused.body.message).toBe("permission denied");
    expect(
      (
        await alan("POST", `${O}/loads/${load}:read`, {
          readsJson: JSON.stringify([{ view: {} }]),
        })
      ).status,
    ).toBe(403);
    const decisions = await alan("GET", `${O}/review-decisions`);
    expect(decisions.status).toBe(403);
    expect(decisions.body.message).toBe("permission denied");
    expect(
      (
        await alan("POST", "/v1/databases:query-read", {
          database: { tenantId: "ten_acme_contracts" },
          queryJson: "{}",
        })
      ).status,
    ).toBe(403);
    // Given sources, he is restricted to them.
    await grant(user("usr_alan"), [general, stripe]);
    expect((await alan("GET", `${A}/me`)).body).toEqual({
      grantee: true,
      hasGrants: true,
      ontologyIds: ["ont_acme_contracts"],
      partialOntologyIds: [],
      workflows: true,
    });
    expect(
      (
        await alan("POST", `${O}/questions`, {
          question: "Who?",
          clientToken: "x",
        })
      ).body.question,
    ).toMatchObject({
      loadId: load,
    });
    expect(
      (
        await alan("POST", `${O}/loads/${load}:read`, {
          readsJson: JSON.stringify([
            { entity: { type: "Customer", id: "cus_GLOBEX01" } },
          ]),
        })
      ).status,
    ).toBe(200);
  });

  it("gives a key, and only a key, the Syncs permission, until it is turned off or the key revoked", async () => {
    const key = (
      await call("POST", `${WS}/service-credentials`, { name: "Publisher" })
    ).body.credential as wfe.ServiceCredential;
    const principal: wfe.FoundryPrincipal = {
      kind: "KIND_SERVICE_CREDENTIAL",
      id: key.id!,
    };
    const set = (p: wfe.FoundryPrincipal, syncs?: boolean) =>
      call("PUT", `${A}/grants`, { principal: p, targets: [stripe], syncs });
    // Off until turned on, and a save that leaves it out keeps it.
    expect((await set(principal)).body.syncs).toBe(false);
    expect((await set(principal, true)).body.syncs).toBe(true);
    expect((await set(principal)).body.syncs).toBe(true);
    expect((await call("GET", A)).body.syncsOn).toEqual([principal]);
    expect((await set(principal, false)).body.syncs).toBe(false);
    expect((await call("GET", A)).body.syncsOn).toEqual([]);
    // A member or a team never has it; turning it off for one is a no-op.
    expect(refusal(await set(user("usr_eve"), true))).toEqual([
      400,
      "only a service credential may have the Syncs permission",
    ]);
    expect((await set(user("usr_eve"), false)).body.syncs).toBe(false);
    // Revoked, the key's permission goes with its grants.
    await set(principal, true);
    await call("DELETE", `${WS}/service-credentials/${key.id}`);
    expect((await call("GET", A)).body.syncsOn).toEqual([]);
  });

  it("gives a key, and only a key, the Sync status permission, apart from Syncs", async () => {
    const key = (
      await call("POST", `${WS}/service-credentials`, { name: "Monitor" })
    ).body.credential as wfe.ServiceCredential;
    const principal: wfe.FoundryPrincipal = {
      kind: "KIND_SERVICE_CREDENTIAL",
      id: key.id!,
    };
    const set = (p: wfe.FoundryPrincipal, syncStatus?: boolean) =>
      call("PUT", `${A}/grants`, {
        principal: p,
        targets: [stripe],
        syncStatus,
      });
    // Off until turned on, and a save that leaves it out keeps it.
    expect((await set(principal)).body.syncStatus).toBe(false);
    expect((await set(principal, true)).body).toMatchObject({
      syncStatus: true,
      syncs: false,
    });
    expect((await set(principal)).body.syncStatus).toBe(true);
    expect((await call("GET", A)).body).toMatchObject({
      syncStatusOn: [principal],
      syncsOn: [],
    });
    expect((await set(principal, false)).body.syncStatus).toBe(false);
    expect((await call("GET", A)).body.syncStatusOn).toEqual([]);
    expect(refusal(await set(user("usr_eve"), true))).toEqual([
      400,
      "only a service credential may have the Sync status permission",
    ]);
    expect((await set(user("usr_eve"), false)).body.syncStatus).toBe(false);
    // Revoked, the key's permission goes with its grants.
    await set(principal, true);
    await call("DELETE", `${WS}/service-credentials/${key.id}`);
    expect((await call("GET", A)).body.syncStatusOn).toEqual([]);
  });

  describe("an ontology limit", () => {
    const limit = (
      principal: wfe.FoundryPrincipal,
      ontologyLimit: unknown,
      targets = [general, stripe],
    ) => call("PUT", `${A}/grants`, { principal, targets, ontologyLimit });
    const only = (...ontologyIds: string[]) => ({ only: { ontologyIds } });
    const CONTRACTS = "ont_acme_contracts",
      SALES = "ont_acme_sales";

    it("takes away the ontologies it doesn't name, and adds none", async () => {
      const { load, doc } = await loaded();
      const eveP = user("usr_eve");
      const mine = async () =>
        (await eve("GET", `${A}/me`)).body.ontologyIds as string[];
      const named = async () =>
        (await eve("GET", `${F}/documents?ids=${doc}`)).body.documents.length;
      await limit(eveP, undefined);
      expect(await mine()).toEqual([CONTRACTS]);
      expect(await named()).toBe(1);
      // An answer of hers from before.
      const asked = (
        await eve("POST", `${O}/questions`, {
          loadId: load,
          question: "Who signed?",
          clientToken: "q",
        })
      ).body.question.id as string;
      // Limited to another ontology, one she reads nothing of: none is left,
      // and this one is as absent as one she never held.
      const set = await limit(eveP, only(SALES));
      expect(set.body.ontologyLimit).toEqual({
        principal: eveP,
        ontologyIds: [SALES],
      });
      expect((await call("GET", A)).body.ontologyLimits).toEqual([
        { principal: eveP, ontologyIds: [SALES] },
      ]);
      expect(await mine()).toEqual([]);
      expect((await eve("GET", `${F}/ontologies`)).body.ontologies).toEqual([]);
      const absent = [404, "ontology not found"];
      for (const [method, path, body] of [
        ["GET", O],
        ["GET", `${O}/loads/${load}`],
        ["POST", `${O}/loads/${load}:read`, { readsJson: "[]" }],
        ["GET", `${O}/questions`],
        ["GET", `${O}/questions/${asked}`],
        ["POST", `${O}/questions`, { loadId: load, question: "And now?" }],
        ["GET", `${O}/workflows`],
        ["GET", `${F}/ontologies/ont_nowhere`],
      ] as [HttpMethod, string, unknown?][])
        expect(refusal(await eve(method, path, body)), path).toEqual(absent);
      expect(await named()).toBe(0);
      expect((await eve("GET", `${F}/documents/${doc}:content`)).status).toBe(
        404,
      );
      const seen = await contractsAccess();
      for (const p of [...seen!.readers!, ...seen!.partialReaders!])
        expect(p).not.toEqual(eveP);
      // She has nothing left there for a change to take.
      const losses = async () =>
        (
          await call("POST", `${A}:preview`, {
            change: { deleteConnector: "conn_acme_stripe" },
          })
        ).body.losses;
      expect(await losses()).toEqual([]);
      // A save that leaves it out keeps it; a team's grants don't lift it.
      await grant(eveP, [general]);
      const team = (
        await call("POST", `${A}/teams`, {
          name: "Support",
          memberUserIds: ["usr_eve"],
        })
      ).body.team.id as string;
      await grant({ kind: "KIND_TEAM", id: team }, [general, stripe]);
      expect(await mine()).toEqual([]);
      // Named, she reads it again, and what she asked of it is hers.
      await limit(eveP, only(CONTRACTS, SALES));
      expect(await mine()).toEqual([CONTRACTS]);
      expect(await losses()).toContainEqual({
        principal: eveP,
        ontologyId: CONTRACTS,
        keepsPart: true,
      });
      expect((await eve("GET", `${O}/questions/${asked}`)).status).toBe(200);
      expect(await named()).toBe(1);
      const lifted = await limit(eveP, { none: {} });
      expect(lifted.body).not.toHaveProperty("ontologyLimit");
      expect((await call("GET", A)).body.ontologyLimits).toEqual([]);
      expect(await mine()).toEqual([CONTRACTS]);
    });

    it("gives nothing while it names none, or only ontologies deleted since", async () => {
      await loaded();
      const eveP = user("usr_eve");
      const mine = async () =>
        (await eve("GET", `${A}/me`)).body.ontologyIds as string[];
      expect((await limit(eveP, only())).body.ontologyLimit).toEqual({
        principal: eveP,
        ontologyIds: [],
      });
      expect(await mine()).toEqual([]);
      await limit(eveP, only(SALES));
      expect(
        (await call("DELETE", `${F}/ontologies/${SALES}`)).status,
      ).toBeLessThan(300);
      expect(await mine()).toEqual([]);
      // The one deleted stays named; it can't be named afresh.
      expect((await limit(eveP, only(SALES))).body.ontologyLimit).toEqual({
        principal: eveP,
        ontologyIds: [SALES],
      });
      await limit(eveP, { none: {} });
      expect(refusal(await limit(eveP, only(SALES)))).toEqual([
        404,
        "the ontology was not found",
      ]);
    });

    it("is a key's or a restricted member's, and refused where it would limit no one", async () => {
      const made = await call("POST", `${A}/teams`, {
        name: "Support",
        memberUserIds: [],
      });
      expect(
        refusal(
          await limit({ kind: "KIND_TEAM", id: made.body.team.id }, only()),
        ),
      ).toEqual([400, "a team has no ontology limit: limit its members"]);
      expect(refusal(await limit(user("usr_eve"), {}))).toEqual([
        400,
        "ontology_limit must say none or only",
      ]);
      expect(
        refusal(
          await limit(
            user("usr_eve"),
            only(...Array.from({ length: 201 }, (_, i) => `ont_${i}`)),
          ),
        ),
      ).toEqual([400, "a limit names at most 200 ontologies"]);
      expect(refusal(await limit(user("usr_eve"), only("ont_x")))).toEqual([
        404,
        "the ontology was not found",
      ]);
      expect(refusal(await limit(user("usr_alan"), only(), []))).toEqual([
        400,
        "this member isn't restricted, so a limit would change nothing: restrict them or give them sources first",
      ]);
      expect((await call("GET", A)).body.ontologyLimits).toEqual([]);
      // A key's goes with the key.
      const key = (
        await call("POST", `${WS}/service-credentials`, { name: "Bot" })
      ).body.credential as wfe.ServiceCredential;
      await limit(
        { kind: "KIND_SERVICE_CREDENTIAL", id: key.id! },
        only(CONTRACTS),
      );
      expect((await call("GET", A)).body.ontologyLimits).toHaveLength(1);
      await call("DELETE", `${WS}/service-credentials/${key.id}`);
      expect((await call("GET", A)).body.ontologyLimits).toEqual([]);
    });
  });

  it("makes agents' keys with their token shown once, and revokes them with their grants", async () => {
    const made = await call("POST", `${WS}/service-credentials`, {
      name: " Billing bot ",
    });
    expect(made.body.token).toMatch(/^hlxs_[0-9a-f]{48}$/);
    const key = made.body.credential as wfe.ServiceCredential;
    expect(key).toMatchObject({
      name: "Billing bot",
      grants: [],
      revokedAt: null,
    });
    expect(made.body.token.startsWith(key.tokenPrefix!)).toBe(true);
    expect(
      JSON.stringify((await call("GET", `${WS}/service-credentials`)).body),
    ).not.toContain(made.body.token);
    expect(
      refusal(await call("POST", `${WS}/service-credentials`, { name: "" })),
    ).toEqual([400, "name must be 1 to 100 characters"]);
    await grant({ kind: "KIND_SERVICE_CREDENTIAL", id: key.id }, [stripe]);
    expect(
      (await call("DELETE", `${WS}/service-credentials/${key.id}`)).status,
    ).toBe(200);
    expect(
      ((await call("GET", A)).body.grants as wfe.FoundryAccessGrant[]).some(
        (g) => g.principal!.id === key.id,
      ),
    ).toBe(false);
    const listed = (await call("GET", `${WS}/service-credentials`)).body
      .credentials;
    expect(
      listed.find((c: wfe.ServiceCredential) => c.id === key.id).revokedAt,
    ).toEqual(expect.any(String));
    expect(
      (await call("DELETE", `${WS}/service-credentials/${key.id}`)).status,
    ).toBe(404);
    expect(
      (await call("GET", `${WS}/service-credentials`, undefined, "usr_alan"))
        .status,
    ).toBe(403);
  });
});

describe("a source's own permissions", () => {
  const SOURCES = `${A}/sources`,
    LEADERSHIP = "C0MOCKLDR";
  /** A Slack connection of three days' history, synced once. */
  async function slack(botToken = "xoxb-1-team1234") {
    const created = await call("POST", `${F}/connectors`, {
      name: "Acme Slack",
      config: { slack: { botToken, historyDays: 3 } },
    });
    expect(created.status, JSON.stringify(created.body)).toBe(200);
    const id: string = created.body.connector.id;
    expect((await call("POST", `${F}/connectors/${id}:sync`, {})).status).toBe(
      200,
    );
    later(3000);
    return id;
  }
  /** The connection's Conversations set and every document in it. */
  async function conversations(connectorId: string) {
    const set = (
      (await call("GET", `${F}/document-sets`)).body
        .sets as wfe.FoundryDocumentSet[]
    ).find((x) => x.connector?.connectorId === connectorId)!;
    const docs = (await call("GET", `${F}/documents?setId=${set.id}`)).body
      .documents as wfe.FoundryDocument[];
    return { set: set.id!, docs };
  }
  const channelOf = (d: wfe.FoundryDocument) =>
    d.source!.externalId!.split(":")[0];
  const byIds = async (ids: string[], as = "usr_eve") =>
    (
      (
        await call(
          "GET",
          `${F}/documents?${ids.map((id) => `ids=${id}`).join("&")}`,
          undefined,
          as,
        )
      ).body.documents as wfe.FoundryDocument[]
    ).map(channelOf);

  it("says what each Slack connection's syncs read of who its channels are shared with, to owners and admins", async () => {
    expect((await call("GET", SOURCES)).body).toEqual({ sources: [] });
    const created = await call("POST", `${F}/connectors`, {
      name: "Acme Slack",
      config: { slack: { botToken: "xoxb-1-team1234", historyDays: 3 } },
    });
    const id = created.body.connector.id as string;
    // Never read: stale, and Eve, restricted, matched to no one.
    expect((await call("GET", SOURCES)).body.sources).toEqual([
      expect.objectContaining({
        connectorId: id,
        kind: "slack",
        stale: true,
        everyoneItems: 0,
        membersItems: 0,
        grantees: 1,
        unmatchedUserIds: ["usr_eve"],
        guestUserIds: [],
      }),
    ]);
    await call("POST", `${F}/connectors/${id}:sync`, {});
    later(3000);
    const [read] = (await call("GET", SOURCES)).body
      .sources as wfe.FoundrySourceAudience[];
    // Every public channel, #random too, and the private one the app is in;
    // Eve matched by her email, and Slack's own people never sent.
    expect(read).toEqual({
      connectorId: id,
      kind: "slack",
      readAt: expect.any(String),
      stale: false,
      everyoneItems: 5,
      membersItems: 1,
      grantees: 1,
      unmatchedUserIds: [],
      guestUserIds: [],
    });
    // Members and grantees aren't told.
    expect((await call("GET", SOURCES, undefined, "usr_alan")).status).toBe(
      403,
    );
    expect((await eve("GET", SOURCES)).status).toBe(403);
    // A read over 7 days old is stale, kept as it was.
    later(8 * 86_400_000);
    expect((await call("GET", SOURCES)).body.sources[0]).toMatchObject({
      readAt: read!.readAt,
      stale: true,
      membersItems: 1,
    });
  });

  it("says why a read failed, keeping what an earlier one read, and fails no sync", async () => {
    const id = await slack("xoxb-1-noemail1");
    expect(
      (await call("GET", `${F}/connectors/${id}`)).body.connector,
    ).toMatchObject({
      lastSync: { status: "CONNECTOR_SYNC_STATUS_SUCCEEDED" },
    });
    expect((await call("GET", SOURCES)).body.sources[0]).toMatchObject({
      stale: true,
      problem: {
        message:
          "add the users:read.email scope to the app and reinstall it, so Foundry can follow who each channel is shared with",
        at: expect.any(String),
      },
      unmatchedUserIds: ["usr_eve"],
    });
    expect((await call("GET", SOURCES)).body.sources[0].readAt).toBeUndefined();
  });

  it("gives a grantee only the Conversations of the channels Slack shares with them", async () => {
    const id = await slack();
    const { set, docs } = await conversations(id);
    const ids = docs.map((d) => d.id!);
    const channels = [...new Set(docs.map(channelOf))].sort();
    expect(channels).toContain(LEADERSHIP);
    // Eve isn't in #leadership: the connection gives her the rest.
    await grant(user("usr_eve"), [
      general,
      { kind: "KIND_CONNECTOR", connectorId: id },
    ]);
    const public_ = channels.filter((c) => c !== LEADERSHIP);
    expect([...new Set(await byIds(ids))].sort()).toEqual(public_);
    // As does its set alone.
    await grant(user("usr_eve"), [
      general,
      { kind: "KIND_DOCUMENT_SET", documentSetId: set },
    ]);
    expect([...new Set(await byIds(ids))].sort()).toEqual(public_);
    // Ada, no grantee, reads every one.
    expect((await byIds(ids, "usr_ada")).length).toBe(ids.length);
    // Once the read is over 7 days old, the channels are unknown: none.
    later(8 * 86_400_000);
    expect(await byIds(ids)).toEqual([]);
    // The next sync reads them again.
    await call("POST", `${F}/connectors/${id}:sync`, {});
    later(3000);
    expect(new Set(await byIds(ids))).toEqual(new Set(public_));
  });

  it("gives a grantee only the SharePoint Server documents of the scopes its gateway says she reads", async () => {
    const created = await call("POST", `${F}/connectors`, {
      name: "Finance farm",
      config: { sharepointServer: { description: "" } },
    });
    expect(created.status, JSON.stringify(created.body)).toBe(200);
    const id: string = created.body.connector.id;
    let n = 0;
    const token = () =>
      `6f1d0a4e-0000-4000-8000-${String(++n).padStart(12, "0")}`;
    const doc = (name: string, item: string) => ({
      external_id: name,
      version: "1",
      library: "Shared Documents",
      title: `${name}.docx`,
      modified_at: "2026-11-30T12:00:00Z",
      item,
      text: `# ${name}`,
    });
    expect(
      pushGateway(id, "documents", {
        client_token: token(),
        documents: [
          doc("handbook", "scope:root"),
          doc("salaries", "scope:hr"),
          doc("plan", "scope:board"),
        ],
      }).status,
    ).toBe(200);
    expect(
      pushGateway(id, "audiences", {
        client_token: token(),
        generation: 1,
        part: 1,
        parts: 1,
        people: [{ email: "ada@example.com" }, { email: "Eve@Example.com" }],
        items: [
          { id: "scope:root", everyone: true },
          { id: "scope:board", members: ["eve@example.com"] },
          { id: "scope:hr", members: ["ada@example.com"] },
        ],
      }).status,
    ).toBe(200);
    later(5000);
    const set = (
      (await call("GET", `${F}/document-sets`)).body
        .sets as wfe.FoundryDocumentSet[]
    ).find((x) => x.connector?.connectorId === id)!;
    const ids = (
      (await call("GET", `${F}/documents?setId=${set.id}`)).body
        .documents as wfe.FoundryDocument[]
    ).map((d) => d.id!);
    expect(ids).toHaveLength(3);
    await grant(user("usr_eve"), [
      general,
      { kind: "KIND_CONNECTOR", connectorId: id },
    ]);
    const read = async (as: string) =>
      (
        (
          await call(
            "GET",
            `${F}/documents?${ids.map((x) => `ids=${x}`).join("&")}`,
            undefined,
            as,
          )
        ).body.documents as wfe.FoundryDocument[]
      )
        .map((d) => d.source!.externalId!)
        .sort();
    // Eve reads everyone's scope and the board's, not HR's; Ada, no
    // grantee, reads every one.
    expect(await read("usr_eve")).toEqual(["handbook", "plan"]);
    expect(await read("usr_ada")).toEqual(["handbook", "plan", "salaries"]);
  });

  it("gives everything's grantee a Slack connection made later, as far as Slack shares with her", async () => {
    await grant(user("usr_eve"), [everything]);
    const id = await slack();
    const { docs } = await conversations(id);
    const ids = docs.map((d) => d.id!);
    const channels = [...new Set(docs.map(channelOf))].sort();
    expect(channels).toContain(LEADERSHIP);
    // Not #leadership, which Slack doesn't share with her.
    expect([...new Set(await byIds(ids))].sort()).toEqual(
      channels.filter((c) => c !== LEADERSHIP),
    );
    // She is one of the people the connection narrows.
    expect((await call("GET", SOURCES)).body.sources).toEqual([
      expect.objectContaining({ connectorId: id, grantees: 1 }),
    ]);
    // Unknown channels give none.
    later(8 * 86_400_000);
    expect(await byIds(ids)).toEqual([]);
  });

  it("gives a grantee part of a load of Slack's, its tables by her channels' rows, and keeps her answer with its channels", async () => {
    Object.assign(config, { loadStepMs: 50, ontologyStepMs: 100 });
    const id = await slack();
    const { set, docs } = await conversations(id);
    const generated = await call("POST", `${O}:generate`, {
      connectorIds: [id],
      documentSetIds: [set],
    });
    expect(generated.status, JSON.stringify(generated.body)).toBe(200);
    later(10_000);
    const versionId = (
      await call("GET", `${O}/generations/${generated.body.generation.id}`)
    ).body.generation.resultVersionId as string;
    expect(
      (
        await call("POST", `${O}:set-current`, {
          versionId,
          expectedCurrentVersionId: "ver_seed_1",
        })
      ).status,
    ).toBe(200);
    const load = (
      await call("POST", `${O}/loads`, { versionId, clientToken: "slack" })
    ).body.load;
    later(30_000);
    expect(
      (await call("GET", `${O}/loads/${load.id}`)).body.load,
    ).toMatchObject({ status: "ready", current: true });
    const inputs = (await contractsAccess())!.inputs!;
    expect(inputs.tables!.every((t) => t.connectorId === id)).toBe(true);
    expect(inputs.tables!.length).toBeGreaterThan(0);
    expect(inputs.documentSets).toEqual([
      { documentSetId: set, connectorId: id },
    ]);

    // The connection gives Eve her channels' documents, and of its tables
    // the rows of her channels (told by their row key) and Slack's users.
    await grant(user("usr_eve"), [
      general,
      { kind: "KIND_CONNECTOR", connectorId: id },
    ]);
    /** Reads the load as `as`, each outcome held to read_result.json. */
    const read = async (reads: unknown[], as = "usr_eve") => {
      const r = await call(
        "POST",
        `${O}/loads/${load.id}:read`,
        { readsJson: JSON.stringify(reads) },
        as,
      );
      expect(r.status, JSON.stringify(r.body)).toBe(200);
      const body = JSON.parse(r.body.resultJson);
      expect(contractErrors("read_result", body)).toEqual([]);
      return body.results as any[];
    };
    const texts = {
      query: {
        start: { type: "Message" },
        return: { rows: { columns: [{ at: 0, prop: "text" }], limit: 200 } },
      },
    };
    const said = (result: any) =>
      (result.ok.result.rows as { cells: unknown[] }[]).map((r) =>
        String(r.cells[0]),
      );
    const [all] = await read([texts], "usr_ada");
    const leadershipLines = said(all).filter((t) =>
      /board pack|Hiring plan|acquisition talks|compensation review|draft budget/.test(
        t,
      ),
    );
    expect(leadershipLines.length).toBeGreaterThan(0);
    const [view, hers, count, people] = await read([
      { view: {} },
      texts,
      { query: { start: { type: "Message" }, return: { count: {} } } },
      { query: { start: { type: "User" }, return: { count: {} } } },
    ]);
    expect(view.ok.partial).toEqual(
      expect.arrayContaining(["Message", "Channel"]),
    );
    expect(view.ok.partial).not.toContain("User");
    expect(said(hers)).toEqual(
      expect.arrayContaining([
        expect.stringMatching(
          /weekly metrics|all-hands|Welcome Margaret|office is closed|Q4 planning/,
        ),
      ]),
    );
    expect(said(hers).filter((t) => leadershipLines.includes(t))).toEqual([]);
    expect(said(hers).length).toBe(said(all).length - leadershipLines.length);
    // A count of what she holds some of would say how much she can't see.
    expect(count.error).toMatchObject({ code: "not_visible" });
    // Slack's directory is hers whole: Slack has an account for her.
    expect(people.error).toBeUndefined();
    expect(JSON.stringify(people.ok.result)).toMatch(/[1-9]/);
    const me = (await eve("GET", `${A}/me`))
      .body as wfe.GetMyFoundryAccessResponse;
    expect(me.ontologyIds).toContain("ont_acme_contracts");
    expect(me.partialOntologyIds).toContain("ont_acme_contracts");
    // Founder records the channels shared with her as its turns run.
    const shared = me.sourceItems!.map((i) => i.itemKey);
    expect(shared).toEqual([...shared].sort());
    expect(shared).not.toContain(LEADERSHIP);
    // Slack's directory is an item of hers while Slack has a non-guest
    // account for her (access.DirectoryItem).
    expect(shared).toContain("*directory");
    expect(shared).toEqual(
      expect.arrayContaining(
        [...new Set(docs.map(channelOf))].filter((c) => c !== LEADERSHIP),
      ),
    );
    expect(me.sourceItems!.every((i) => i.connectorId === id)).toBe(true);
    expect(
      ((await call("GET", `${A}/me`)).body as wfe.GetMyFoundryAccessResponse)
        .sourceItems,
    ).toBeUndefined();
    // Her answer is kept with the channels it read.
    const asked = (
      await eve("POST", `${O}/questions`, {
        question: "What did #general say?",
        clientToken: "slack-q",
      })
    ).body.question as wfe.FoundryQuestion;
    expect((await eve("GET", `${O}/questions/${asked.id}`)).status).toBe(200);
    // Slack makes her a guest: its directory is no longer one of her items,
    // nor her answer, which read it, hers; made a member again, both are.
    const eveInSlack = connectorAudiences(id)!.people!.find(
      (p) => p.email === "eve@example.com",
    )!;
    eveInSlack.guest = true;
    const asGuest = (await eve("GET", `${A}/me`))
      .body as wfe.GetMyFoundryAccessResponse;
    expect((asGuest.sourceItems || []).map((i) => i.itemKey)).not.toContain(
      "*directory",
    );
    expect((await eve("GET", `${O}/questions/${asked.id}`)).status).toBe(404);
    eveInSlack.guest = false;
    expect((await eve("GET", `${O}/questions/${asked.id}`)).status).toBe(200);
    const listed = (await eve("GET", `${O}/documents`)).body
      .documents as wfe.FoundryDocument[];
    expect(listed.length).toBe(
      docs.filter((d) => channelOf(d) !== LEADERSHIP).length,
    );
    expect(listed.some((d) => channelOf(d) === LEADERSHIP)).toBe(false);
    const leadership = docs.find((d) => channelOf(d) === LEADERSHIP)!;
    expect((await eve("GET", `${O}/documents/${leadership.id}`)).status).toBe(
      404,
    );
    expect(
      (await eve("GET", `${F}/documents/${leadership.id}:content`)).status,
    ).toBe(404);
    expect((await contractsAccess())!.partialReaders).toContainEqual(
      user("usr_eve"),
    );
    // A table alone gives her its rows of her channels, and nothing more.
    await grant(user("usr_eve"), [
      general,
      { kind: "KIND_TABLE", connectorId: id, table: "messages" },
    ]);
    expect(
      ((await eve("GET", `${A}/me`)).body as wfe.GetMyFoundryAccessResponse)
        .partialOntologyIds,
    ).toContain("ont_acme_contracts");
    const [onlyMessages, noChannels] = await read([
      texts,
      {
        query: {
          start: { type: "Channel" },
          return: { rows: { columns: [{ at: 0 }] } },
        },
      },
    ]);
    expect(said(onlyMessages)).toEqual(said(hers));
    expect(noChannels.ok?.result.rows ?? []).toEqual([]);
    // An agent's key is no one in Slack: the public channels' rows, part of
    // it, and none of Slack's users.
    await grant({ kind: "KIND_SERVICE_CREDENTIAL", id: "sc_acme_support" }, [
      { kind: "KIND_CONNECTOR", connectorId: id },
    ]);
    expect((await contractsAccess())!.partialReaders).toContainEqual({
      kind: "KIND_SERVICE_CREDENTIAL",
      id: "sc_acme_support",
    });
    // Stale, the channels are unknown: Eve's connection gives her none of it.
    await grant(user("usr_eve"), [
      general,
      { kind: "KIND_CONNECTOR", connectorId: id },
    ]);
    // Two days on the read still counts; past seven, the channels are unknown.
    later(2 * 86_400_000);
    expect(
      ((await eve("GET", `${A}/me`)).body as wfe.GetMyFoundryAccessResponse)
        .ontologyIds,
    ).toContain("ont_acme_contracts");
    later(6 * 86_400_000);
    expect(
      ((await eve("GET", `${A}/me`)).body as wfe.GetMyFoundryAccessResponse)
        .ontologyIds || [],
    ).not.toContain("ont_acme_contracts");
    expect((await eve("GET", O)).status).toBe(404);
  });
});

describe("a grantee of part of an ontology split into subgraphs", () => {
  // Contracts by area: core (Contract, Customer) and billing (Invoice), its
  // load read at the split.
  const AREAS = `${F}/ontologies/ont_acme_areas`;
  const invoices: wfe.FoundryAccessTarget = {
      kind: "KIND_TABLE",
      connectorId: "conn_acme_stripe",
      table: "invoices",
    },
    customers: wfe.FoundryAccessTarget = { ...invoices, table: "customers" };
  beforeEach(() => {
    Object.assign(config, { subgraphFixture: true });
    applyConfig();
  });
  // The fixture's load holds no document: one uploaded into General joins it
  // (the WFE's fan-out), for the Contract route to read.
  const withContract = async () => {
    Object.assign(config, { loadStepMs: 50 });
    const doc = await uploadContract();
    later(10_000);
    return doc;
  };

  it("is shown its version whole as its sources fill it, told of no subgraph", async () => {
    // Core's table: Customer, and General: the Contract its document states.
    // Of billing it keeps no type, only the rule that reads core's link.
    // Source grants alone tell it of no subgraph (D10): a subgraph's name and
    // description may be of what is withheld, so the agent reads the version
    // whole for it, and its projected file names none.
    await withContract();
    await grant(user("usr_eve"), [customers, general]);
    const v = (await eve("GET", `${AREAS}/versions/ver_areas_2`)).body
      .version as wfe.OntologyVersion;
    expect(v.subgraphs).toEqual([]);
    const toml = String(v.definition?.ontology_toml);
    expect(toml).toContain("[rules.under_contract]");
    expect(toml).toContain("[types.Customer]");
    expect(toml).not.toMatch(/subgraph|\bbilling\b|\bcore\b/);
    for (const gone of ["[types.Invoice]", "billed_to", "invoiced"])
      expect(toml).not.toContain(gone);
    // Nor can it split or cut again.
    expect(v.splitAvailable).toBe(false);
  });

  it("holds none of a load that holds no document, as Grants.Part reads it", async () => {
    // The fixture's load holds no document. The backend's Part says
    // AllDocuments only while the load holds one and the reader reads every
    // one, so a reader of General is sent `{only: []}`, never "all", and the
    // Contract route, which reads General, holds nothing of core for it.
    await call("PUT", `${A}/grants`, {
      principal: user("usr_eve"),
      targets: [general],
      subgraphGrants: {
        refs: [{ ontologyId: "ont_acme_areas", subgraph: "billing" }],
      },
    });
    const path = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
    const seen = guarded({
      method: "GET",
      path,
      handle: (req) => ({
        status: 200,
        body: req.grantee?.visibility(req.params.ontologyId),
      }),
    });
    const ask = async () =>
      (
        await seen.handle({
          method: "GET",
          path: `${F}/ontologies/ont_acme_areas`,
          params: { workspaceId: "ws_acme", ontologyId: "ont_acme_areas" },
          query: new URLSearchParams(),
          body: undefined,
          principal: { user: db.users.get("usr_eve")!, sessionId: "s" },
        })
      ).body;
    expect(await ask()).toMatchObject({ documents: { only: [] }, sets: [] });
    // Once the load holds one, and General gives it, it holds them all.
    await withContract();
    expect(await ask()).toMatchObject({
      documents: "all",
      sets: ["set_acme_general"],
    });
  });

  it("is shown only the subgraph it is told of while it holds none of core", async () => {
    // Billing's grant: Invoice. The load holds no document, so it holds
    // nothing of core (Grants.Part's `{only: []}`): its view stays split,
    // billing alone, using and naming nothing of core.
    await call("PUT", `${A}/grants`, {
      principal: user("usr_eve"),
      targets: [],
      subgraphGrants: {
        refs: [{ ontologyId: "ont_acme_areas", subgraph: "billing" }],
      },
    });
    const v = (await eve("GET", `${AREAS}/versions/ver_areas_2`)).body
      .version as wfe.OntologyVersion;
    expect(v.subgraphs?.map((s) => s.name)).toEqual(["billing"]);
    const toml = String(v.definition?.ontology_toml);
    expect(toml).toContain("[subgraphs.billing]");
    expect(toml).toContain("[types.Invoice]");
    for (const gone of ["[types.Customer]", "[types.Contract]", "uses"])
      expect(toml).not.toContain(gone);
    expect(toml).not.toMatch(/\bcore\b/);
  });

  it("is named no subgraph it isn't told of, where what it holds shows one", async () => {
    // Billing's grant tells it of billing alone, while what it holds (General,
    // whose document the Contract route reads) shows core's Contract too: a
    // split file can't leave core out and keep Contract, so the agent views
    // the version whole for it, and nothing it reads names a subgraph.
    await withContract();
    await call("PUT", `${A}/grants`, {
      principal: user("usr_eve"),
      targets: [general],
      subgraphGrants: {
        refs: [{ ontologyId: "ont_acme_areas", subgraph: "billing" }],
      },
    });
    const o = (await eve("GET", AREAS)).body.ontology as wfe.FoundryOntology;
    expect(o.subgraphs?.map((s) => s.name)).toEqual(["billing"]);
    const v = (await eve("GET", `${AREAS}/versions/ver_areas_2`)).body
      .version as wfe.OntologyVersion;
    expect(v.subgraphs).toEqual([]);
    const toml = String(v.definition?.ontology_toml);
    for (const kept of ["[types.Contract]", "[types.Invoice]"])
      expect(toml).toContain(kept);
    expect(toml).not.toMatch(/subgraph|\bbilling\b|\bcore\b/);
    const read = await eve("POST", `${AREAS}/loads/${o.currentLoad!.id}:read`, {
      readsJson: JSON.stringify([{ view: {} }]),
    });
    expect(read.status).toBe(200);
    expect(
      JSON.parse((read.body as wfe.ReadFoundryGraphResponse).resultJson ?? "")
        .results[0].ok?.ontology_toml,
    ).toBe(toml);
    // Asked of all, or of billing picked, it reads the version whole: no
    // scope record, and no event names a subgraph.
    const Q = `${AREAS}/questions`;
    for (const [token, scope] of [
      ["t1", undefined],
      ["t2", { pick: { subgraphs: ["billing"] } }],
    ] as const) {
      const q = (
        await eve("POST", Q, {
          question: "Which invoices?",
          clientToken: token,
          ...(scope ? { scope } : {}),
        })
      ).body.question as wfe.FoundryQuestion;
      later(60_000);
      const done = (await eve("GET", `${Q}/${q.id}`)).body
        .question as wfe.FoundryQuestion;
      expect(done.status).toBe("answered");
      const result = JSON.parse(done.resultJson!);
      expect(contractErrors("ask_result", result)).toEqual([]);
      expect(result.scope).toBeUndefined();
      const events = JSON.stringify(
        (await eve("GET", `${Q}/${q.id}/events`)).body,
      );
      expect(events).not.toMatch(/\bcore\b/);
      expect(done.resultJson).not.toMatch(/\bcore\b/);
    }
  });

  it("is told nothing of the subgraphs on its ontology", async () => {
    await grant(user("usr_eve"), [invoices]);
    const o = (await eve("GET", AREAS)).body.ontology as wfe.FoundryOntology;
    expect(o.partialAccess).toBe(true);
    expect(o.subgraphs).toBeUndefined();
    const listed = (
      (await eve("GET", `${F}/ontologies`)).body
        .ontologies as wfe.FoundryOntology[]
    ).find((x) => x.id === "ont_acme_areas");
    expect(listed).toBeDefined();
    expect(listed!.subgraphs).toBeUndefined();
    // Ada, who reads all of it, is told both.
    expect(
      (await call("GET", AREAS)).body.ontology.subgraphs.map(
        (s: wfe.OntologyVersionSubgraph) => s.name,
      ),
    ).toEqual(["billing", "core"]);
  });

  it("asks the version whole, never a pick, with nothing that names a subgraph", async () => {
    await grant(user("usr_eve"), [invoices]);
    expect(
      ((await eve("GET", AREAS)).body.ontology as wfe.FoundryOntology)
        .subgraphScopes,
    ).toBe(true);
    const Q = `${AREAS}/questions`;
    expect(
      refusal(
        await eve("POST", Q, {
          question: "Which invoices?",
          clientToken: "e1",
          scope: { pick: { subgraphs: ["billing"] } },
        }),
      ),
    ).toEqual([
      400,
      "you can ask about every subgraph you can read, or all of them; picking isn't offered with partial access",
    ]);
    // Routed or asked of all, it reads its invoices of the version whole:
    // no scope record, no open, and no event names a subgraph.
    for (const [token, scope] of [
      ["e2", undefined],
      ["e3", { all: {} }],
    ] as const) {
      const q = (
        await eve("POST", Q, {
          question: "Which invoices?",
          clientToken: token,
          ...(scope ? { scope } : {}),
        })
      ).body.question as wfe.FoundryQuestion;
      later(60_000);
      const done = (await eve("GET", `${Q}/${q.id}`)).body
        .question as wfe.FoundryQuestion;
      expect(done.status).toBe("answered");
      const result = JSON.parse(done.resultJson!);
      expect(contractErrors("ask_result", result)).toEqual([]);
      expect(result.queries[0].query.start.type).toBe("Invoice");
      expect(result.scope).toBeUndefined();
      const events = JSON.stringify(
        (await eve("GET", `${Q}/${q.id}/events`)).body,
      );
      expect(events).not.toMatch(/subgraph|\bbilling\b|\bcore\b/);
      expect(done.resultJson).not.toMatch(/subgraph|\bbilling\b|\bcore\b/);
    }
  });

  it("reads its customers of the version whole, leaving nothing unopened", async () => {
    await grant(user("usr_eve"), [customers]);
    const Q = `${AREAS}/questions`;
    const q = (
      await eve("POST", Q, { question: "Which customers?", clientToken: "e1" })
    ).body.question as wfe.FoundryQuestion;
    later(60_000);
    const result = JSON.parse(
      (await eve("GET", `${Q}/${q.id}`)).body.question.resultJson,
    );
    expect(contractErrors("ask_result", result)).toEqual([]);
    expect(result.queries[0].query.start.type).toBe("Customer");
    expect(result.scope).toBeUndefined();
  });

  it("reads the Records' rows of the version whole: no read names a subgraph", async () => {
    await grant(user("usr_eve"), [invoices]);
    const load = (
      (await eve("GET", AREAS)).body.ontology as wfe.FoundryOntology
    ).currentLoad!.id;
    const read = await eve("POST", `${AREAS}/loads/${load}:read`, {
      readsJson: JSON.stringify([{ view: {} }]),
    });
    expect(read.status).toBe(200);
    const view = JSON.parse(
      (read.body as wfe.ReadFoundryGraphResponse).resultJson ?? "",
    ).results[0];
    const toml = String(view.ok?.ontology_toml);
    expect(toml).toContain("[types.Invoice]");
    expect(toml).not.toMatch(/subgraph|\bbilling\b|\bcore\b/);
  });

  it("reads the version's own subgraphs once it holds every source", async () => {
    await grant(user("usr_eve"), [general, stripe]);
    const v = (await eve("GET", `${AREAS}/versions/ver_areas_2`)).body
      .version as wfe.OntologyVersion;
    expect(v.subgraphs?.map((s) => s.name)).toEqual(["billing", "core"]);
    expect(String(v.definition?.ontology_toml)).toContain("[subgraphs.core]");
    expect(v.splitAvailable).toBe(false);
  });
});

describe("a grantee's Founder", () => {
  const AG = `${F}/agent`,
    LIST = "helix_foundry_list_ontologies",
    ASK = "helix_foundry_ask",
    GET_QUESTION = "helix_foundry_get_question",
    READ_ONLY =
      "Your access lets me read and ask about the data shared with you, not change anything in this workspace, so I can't do that. Someone who manages it can.";
  let n = 0;
  const say = (text: string, extra: object = {}, userId = "usr_eve") =>
    call(
      "POST",
      `${AG}/turns`,
      { text, clientToken: `f${++n}`, ...extra },
      userId,
    );
  /**
   * A turn's events once it has ended, read as `userId`: a question holds
   * the turn while it runs, so time moves on until it ends.
   */
  async function ended(turnId: string, userId = "usr_eve") {
    for (let i = 0; i < 6; i++) {
      later(60_000);
      const r = await call(
        "GET",
        `${AG}/turns/${turnId}/events?afterSeq=0`,
        undefined,
        userId,
      );
      const page = r.body as wfe.ListAgentTurnEventsResponse;
      if (page.status === "queued" || page.status === "running") continue;
      const events = (page.events || []).map(
        (e) => JSON.parse(e.eventJson) as wfe.AgentEvent,
      );
      return {
        status: page.status,
        events,
        tools: events.flatMap((e) => (e.type === "tool_call" ? [e.name] : [])),
        said: events
          .flatMap((e) => (e.type === "text" ? [e.text] : []))
          .join(" "),
        result: (name: string) =>
          events.find(
            (e): e is Extract<wfe.AgentEvent, { type: "tool_result" }> =>
              e.type === "tool_result" && e.name === name,
          ),
      };
    }
    throw new Error(`turn ${turnId} never ended`);
  }
  /** A message as Eve, its turn once ended, and its thread as she reads it. */
  async function turn(text: string, extra: object = {}, userId = "usr_eve") {
    const sent = await say(text, extra, userId);
    expect(sent.status).toBe(200);
    const done = await ended(sent.body.turn.id, userId);
    const r = await call(
      "GET",
      `${AG}/threads/${sent.body.thread.id}`,
      undefined,
      userId,
    );
    return { sent, ...done, thread: r.body as wfe.AgentThreadResponse };
  }
  /** Customer contracts loaded, all of it Eve's through her grants. */
  async function shared() {
    const { load } = await loaded();
    await grant(user("usr_eve"), [general, stripe]);
    return load;
  }

  it("says nothing is shared while Eve's grants hold no load", async () => {
    const t = await turn("Who signed the contract?");
    expect(t.status).toBe("done");
    expect(t.tools).toEqual([LIST]);
    expect(t.result(LIST)?.output).toMatchObject({ ontologies: [] });
    expect(t.said).toBe(
      "Nothing is shared with you yet, so there's nothing I can ask about.",
    );
  });

  it("lists what Eve holds as she reads it, and asks her load as her", async () => {
    const load = await shared();
    const t = await turn("Who signed the contract?");
    expect(t.tools).toEqual([LIST, ASK, GET_QUESTION]);
    const output = t.result(LIST)?.output as { ontologies: object[] };
    expect(output.ontologies).toEqual([
      expect.objectContaining({
        id: "ont_acme_contracts",
        name: "Customer contracts",
      }),
    ]);
    for (const hidden of ["database_name", "project_id", "tenant_id"])
      expect(output.ontologies[0]).not.toHaveProperty(hidden);
    // The question is Eve's, of her load, in her list and Ada's.
    const asked = t.result(ASK)!;
    expect(asked).toMatchObject({
      is_error: false,
      output: { load_id: load },
    });
    const qid = (asked.output as { id: string }).id;
    const ids = async (as: "usr_ada" | "usr_eve") =>
      (await call("GET", `${O}/questions`, undefined, as)).body.questions.map(
        (q: wfe.FoundryQuestion) => q.id,
      );
    expect(await ids("usr_eve")).toEqual([qid]);
    expect(await ids("usr_ada")).toContain(qid);
    expect(
      (await call("GET", `${O}/questions/${qid}`)).body.question,
    ).toMatchObject({ askedByUserId: "usr_eve", loadId: load });
    expect(t.result(GET_QUESTION)).toMatchObject({
      is_error: false,
      output: { status: "answered" },
    });
    expect(t.said).toBe(
      "That's the answer, from what's shared with you of Customer contracts.",
    );
    expect(t.thread.actions || []).toEqual([]);
  });

  it("says the Analyst's limit on Eve's questions is its own", async () => {
    await shared();
    for (const i of Array.from({ length: 10 }, (_, k) => k))
      expect(
        (
          await eve("POST", `${O}/questions`, {
            question: "Who?",
            clientToken: `q${i}`,
          })
        ).status,
      ).toBe(200);
    const t = await turn("Who signed the contract?");
    expect(t.result(ASK)).toMatchObject({ is_error: true });
    expect(t.tools).not.toContain(GET_QUESTION);
    expect(t.said).toBe(
      "Your question was refused: you have asked 10 questions in the last hour; try again later. That's the limit on your questions, not on me.",
    );
  });

  it("prepares nothing Eve asks to change, and makes no dashboard", async () => {
    await shared();
    const load = await turn("Load Customer contracts");
    expect(load.tools).toEqual([LIST]);
    expect(load.said).toBe(READ_ONLY);
    expect(load.events.some((e) => e.type === "action_card")).toBe(false);
    expect(load.thread.actions || []).toEqual([]);
    // A dashboard asked for: the Analyst asked, nothing made.
    const board = await turn(
      "Make a dashboard of invoices by status for Customer contracts",
    );
    expect(board.tools).toEqual([LIST, ASK, GET_QUESTION]);
    expect(board.events.some((e) => e.type === "action_card")).toBe(false);
    expect(board.said).toMatch(
      /^That's the answer, from what's shared with you of Customer contracts\. Your access doesn't let me make dashboards, so I made none\.$/,
    );
    expect((await call("GET", `${F}/dashboards`)).body.dashboards).toEqual([]);
    // Nor a draft's questions, nor a dashboard's change.
    expect((await turn("Answer the draft's questions")).said).toBe(
      "You can't answer a draft's questions: an owner or admin answers them on the generation's page in Foundry.",
    );
    expect((await turn("Pin this dashboard")).said).toBe(READ_ONLY);
    // Cards are never Eve's to run, refresh or dismiss.
    for (const verb of ["execute", "refresh", "dismiss"])
      expect(
        refusal(
          await eve("POST", `${AG}/actions/act_x:${verb}`, {
            payloadHash: "0".repeat(64),
          }),
        ),
      ).toEqual([403, "source grants don't allow this call"]);
  });

  it("keeps only what Eve's grants hold of her page", async () => {
    const load = await shared();
    const elsewhere = await turn("What is this?", {
      pageContext: { ontologyId: "ont_acme_sales" },
    });
    expect(elsewhere.thread.turns![0]!.pageContext).toBeNull();
    expect(elsewhere.result(ASK)).toMatchObject({
      output: { load_id: load },
    });
    const asked = elsewhere.events.find(
      (e) => e.type === "tool_call" && e.name === ASK,
    );
    expect(asked).toMatchObject({
      input: { ontology_id: "ont_acme_contracts" },
    });
    // Another load, an unpinned dashboard and a new automation go: what
    // she writes is a question, not an automation.
    const here = await turn("Who signed it?", {
      pageContext: {
        ontologyId: "ont_acme_contracts",
        loadId: "load_other",
        dashboardId: "dash_unpinned",
        newAutomation: true,
      },
    });
    expect(here.thread.turns![0]!.pageContext).toEqual({
      ontologyId: "ont_acme_contracts",
    });
    expect(here.tools).toEqual([LIST, ASK, GET_QUESTION]);
    const same = await turn("Who signed?", {
      pageContext: { ontologyId: "ont_acme_contracts", loadId: load },
    });
    expect(same.thread.turns![0]!.pageContext).toEqual({
      ontologyId: "ont_acme_contracts",
      loadId: load,
    });
  });

  it("hides Eve's threads from before her restriction", async () => {
    // Unrestricted, she talks to Founder as a member.
    await grant(user("usr_eve"), []);
    await call("PUT", `${A}/members/usr_eve`, { restricted: false });
    const before = await turn("What ontologies do I have?");
    const thread = before.sent.body.thread.id,
      turnId = before.sent.body.turn.id;
    expect(before.tools[0]).toBe(LIST);
    later(1_000);
    await grant(user("usr_eve"), [general]);
    expect((await eve("GET", `${AG}/threads`)).body.threads).toEqual([]);
    expect(refusal(await eve("GET", `${AG}/threads/${thread}`))).toEqual([
      404,
      "thread not found",
    ]);
    expect((await eve("GET", `${AG}/turns/${turnId}/events`)).status).toBe(404);
    expect((await eve("POST", `${AG}/turns/${turnId}:cancel`, {})).status).toBe(
      404,
    );
    expect((await eve("DELETE", `${AG}/threads/${thread}`)).status).toBe(404);
    expect(refusal(await say("And now?", { threadId: thread }))).toEqual([
      404,
      "thread not found",
    ]);
    // A thread since is hers, and the only one she sees.
    const mine = (await turn("Who signed?")).sent.body.thread.id;
    expect(
      (await eve("GET", `${AG}/threads`)).body.threads.map(
        (t: wfe.FoundryAgentThread) => t.id,
      ),
    ).toEqual([mine]);
    expect((await eve("DELETE", `${AG}/threads/${mine}`)).status).toBe(200);
  });

  it("refuses answers to a draft's questions once Eve is restricted again", async () => {
    // Made an admin, she drafts, and the draft asks its questions.
    Object.assign(config, { ontologyQuestions: true, ontologyStepMs: 300 });
    const eveMember = db.memberships.find(
      (m) => m.workspaceId === "ws_acme" && m.userId === "usr_eve",
    )!;
    eveMember.role = "WORKSPACE_ROLE_ADMIN";
    const draft = await turn("Generate a draft of Sales graph from Stripe");
    const card = draft.thread.actions!.at(-1)!;
    expect(card.operation).toBe("generate_ontology");
    const ran = await eve("POST", `${AG}/actions/${card.id}:execute`, {
      payloadHash: card.payloadHash,
    });
    expect(ran.status).toBe(200);
    const relayed = await ended(ran.body.continuation.id);
    expect(relayed.events.some((e) => e.type === "questions")).toBe(true);
    const asking = (
      await eve("GET", `${AG}/threads/${draft.sent.body.thread.id}`)
    ).body.turns.at(-1);
    expect(asking.asked.generation).toBeDefined();
    // A member again, restricted since before the thread: what she made
    // with the whole view, cards and all, is gone, and so is answering for
    // the draft.
    eveMember.role = "WORKSPACE_ROLE_MEMBER";
    const thread = draft.sent.body.thread.id;
    expect(refusal(await eve("GET", `${AG}/threads/${thread}`))).toEqual([
      404,
      "thread not found",
    ]);
    expect(
      (await eve("GET", `${AG}/threads`)).body.threads.map(
        (t: wfe.FoundryAgentThread) => t.id,
      ),
    ).not.toContain(thread);
    expect((await eve("GET", `${AG}/turns/${asking.id}/events`)).status).toBe(
      404,
    );
    const answered = await eve("POST", `${AG}/turns`, {
      threadId: thread,
      answers: { turnId: asking.id, answers: [] },
      clientToken: "relay",
    });
    expect(refusal(answered)).toEqual([404, "thread not found"]);
  });

  it("hides a thread Eve made as a grantee once she sent in it as an admin", async () => {
    const mine = (await turn("Who signed?")).sent.body.thread.id;
    const eveMember = db.memberships.find(
      (m) => m.workspaceId === "ws_acme" && m.userId === "usr_eve",
    )!;
    eveMember.role = "WORKSPACE_ROLE_ADMIN";
    await turn("And who pays?", { threadId: mine });
    eveMember.role = "WORKSPACE_ROLE_MEMBER";
    expect(refusal(await eve("GET", `${AG}/threads/${mine}`))).toEqual([
      404,
      "thread not found",
    ]);
  });

  it("keeps Eve's thread while a connector grant still holds its table, not once only another table does", async () => {
    await grant(user("usr_eve"), [general, stripe]);
    const thread = (await turn("Who pays?")).sent.body.thread.id;
    expect((await eve("GET", `${AG}/threads/${thread}`)).status).toBe(200);
    await grant(user("usr_eve"), [
      general,
      {
        kind: "KIND_TABLE",
        connectorId: stripe.connectorId,
        table: "customers",
      },
    ]);
    expect(refusal(await eve("GET", `${AG}/threads/${thread}`))).toEqual([
      404,
      "thread not found",
    ]);
    await grant(user("usr_eve"), [general, stripe]);
    expect((await eve("GET", `${AG}/threads/${thread}`)).status).toBe(200);
  });

  it("hides Eve's threads from before her ontology limit took one away", async () => {
    const before = (await turn("Who signed?")).sent.body.thread.id;
    const limit = (ontologyLimit: unknown) =>
      call("PUT", `${A}/grants`, {
        principal: user("usr_eve"),
        targets: [general],
        ontologyLimit,
      });
    later(1_000);
    await limit({ only: { ontologyIds: ["ont_acme_sales"] } });
    expect(refusal(await eve("GET", `${AG}/threads/${before}`))).toEqual([
      404,
      "thread not found",
    ]);
    expect((await eve("GET", `${AG}/threads`)).body.threads).toEqual([]);
    // One begun since is hers, and stays so once the limit names more.
    const since = (await turn("What do I have?")).sent.body.thread.id;
    later(1_000);
    await limit({
      only: { ontologyIds: ["ont_acme_contracts", "ont_acme_sales"] },
    });
    expect((await eve("GET", `${AG}/threads/${since}`)).status).toBe(200);
    expect((await eve("GET", `${AG}/threads/${before}`)).status).toBe(404);
    await limit({ none: {} });
    expect((await eve("GET", `${AG}/threads/${before}`)).status).toBe(200);
  });

  it("hides Eve's thread once she loses a grant it ran under, until she holds it again", async () => {
    const first = await turn("Who signed?");
    const thread = first.sent.body.thread.id;
    expect((await eve("GET", `${AG}/threads/${thread}`)).status).toBe(200);
    // Narrowed: General taken away, the thread and its turn are gone.
    await grant(user("usr_eve"), []);
    expect(refusal(await eve("GET", `${AG}/threads/${thread}`))).toEqual([
      404,
      "thread not found",
    ]);
    expect((await eve("GET", `${AG}/threads`)).body.threads).toEqual([]);
    expect(
      (await eve("GET", `${AG}/turns/${first.sent.body.turn.id}/events`))
        .status,
    ).toBe(404);
    expect(refusal(await say("And now?", { threadId: thread }))).toEqual([
      404,
      "thread not found",
    ]);
    // Given it again, it is hers again.
    await grant(user("usr_eve"), [general]);
    expect((await eve("GET", `${AG}/threads/${thread}`)).status).toBe(200);
  });
});

describe("subgraph grants", () => {
  // Contracts by area at its split (version 2): core (Contract, Customer)
  // reads Stripe's customers table and General, billing (Invoice) its
  // invoices table; version 3 (the reload fixture) has core read invoices
  // too. Grants are saved, listed, checked and expanded as the backend's
  // (backend/server/api/access_subgraphs.go, sourceaccess.Snapshot).
  const AREAS_ID = "ont_acme_areas",
    AREAS = `${F}/ontologies/${AREAS_ID}`;
  const invoices: wfe.FoundryAccessTarget = {
      kind: "KIND_TABLE",
      connectorId: "conn_acme_stripe",
      table: "invoices",
    },
    customers: wfe.FoundryAccessTarget = { ...invoices, table: "customers" };
  const ref = (subgraph: string, ontologyId = AREAS_ID) => ({
    ontologyId,
    subgraph,
  });
  const save = (
    principal: wfe.FoundryPrincipal,
    refs: { ontologyId?: string; subgraph?: string }[] | undefined,
    targets: wfe.FoundryAccessTarget[] = [],
  ) =>
    call("PUT", `${A}/grants`, {
      principal,
      targets,
      ...(refs ? { subgraphGrants: { refs } } : {}),
    });
  const list = async () =>
    (await call("GET", A)).body as wfe.ListFoundryAccessResponse;
  const reason = (r: { body: any }) => r.body.details?.[0]?.reason;
  const states = async () =>
    ((await list()).subgraphGrants || []).map((g) => [
      g.principal?.id,
      g.subgraph,
      g.state,
    ]);
  const me = async () =>
    (await eve("GET", `${A}/me`)).body as wfe.GetMyFoundryAccessResponse;
  const preview = (change: unknown) => call("POST", `${A}:preview`, { change });
  const strip = (t: wfe.FoundryAccessTarget) =>
    Object.fromEntries(Object.entries(t).filter(([, v]) => v !== ""));
  beforeEach(() => {
    Object.assign(config, { subgraphFixture: true });
    applyConfig();
  });

  it("saves a principal's subgraph grants and lists each with what it gives", async () => {
    const r = await save(user("usr_eve"), [ref("billing")]);
    expect(r.status).toBe(200);
    expect(
      (r.body as wfe.SetFoundryAccessGrantsResponse).subgraphGrants,
    ).toEqual([
      expect.objectContaining({
        principal: user("usr_eve"),
        ontologyId: AREAS_ID,
        subgraph: "billing",
        createdByUserId: "usr_ada",
        state: "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE",
      }),
    ]);
    const l = await list();
    expect(l.subgraphGrantsOn).toBe(true);
    expect(await states()).toEqual([
      ["usr_eve", "billing", "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE"],
    ]);
    // Her source grants are what she was given: none.
    expect(l.grants).toEqual([]);
    // The ontology's subgraphs as a grant of each reads them, and she reads
    // part of its load through billing's invoices.
    const areas = l.ontologies!.find((o) => o.ontologyId === AREAS_ID)!;
    expect(areas.subgraphs!.map((s) => s.name)).toEqual(["billing", "core"]);
    const billing = areas.subgraphs!.find((s) => s.name === "billing")!;
    expect(billing).toMatchObject({
      description: "The invoices customers are billed.",
      uses: ["core"],
      types: ["Invoice"],
      shared: [],
    });
    expect(billing.targets!.map(strip)).toEqual([invoices]);
    const core = areas.subgraphs!.find((s) => s.name === "core")!;
    expect(core.types).toEqual(["Contract", "Customer"]);
    expect(core.targets!.map(strip)).toContainEqual(customers);
    expect(areas.splitVersion).toBeUndefined();
    expect(areas.partialReaders).toEqual([user("usr_eve")]);
    expect(areas.readers).toEqual([]);
    // Saving again keeps the grant's id and creation.
    const id = (await list()).subgraphGrants![0]!.id;
    await save(user("usr_eve"), [ref("billing")], [general]);
    expect((await list()).subgraphGrants!.map((g) => g.id)).toEqual([id]);
  });

  it("gives nothing of a connection once it is deleted, as its preview says, and the rest as before", async () => {
    // Stripe's tables stay in the load: billing reads them alone, core
    // General's contract too, so only billing's holder stops reading it.
    const alan = user("usr_alan");
    Object.assign(config, { memberQueryRead: false, loadStepMs: 50 });
    await uploadContract();
    later(10_000);
    await save(user("usr_eve"), [ref("billing")]);
    await save(alan, [ref("core")]);
    expect(await me()).toMatchObject({ ontologyIds: [AREAS_ID] });
    const { losses } = (await preview({ deleteConnector: "conn_acme_stripe" }))
      .body as wfe.PreviewFoundryAccessChangeResponse;
    expect(losses).toEqual([
      { principal: user("usr_eve"), ontologyId: AREAS_ID, keepsPart: false },
    ]);
    const before = (await list()).ontologies!.find(
      (o) => o.ontologyId === AREAS_ID,
    )!;
    expect(before.partialReaders).toEqual([user("usr_eve"), alan]);
    expect(
      (await call("DELETE", `${F}/connectors/conn_acme_stripe`)).status,
    ).toBe(200);
    const after = await list(),
      areas = after.ontologies!.find((o) => o.ontologyId === AREAS_ID)!;
    expect(areas.inputs!.tables!.map((t) => t.connectorId)).toContain(
      "conn_acme_stripe",
    );
    expect(areas.partialReaders).toEqual([alan]);
    expect(await me()).toMatchObject({ ontologyIds: [], hasGrants: true });
    expect(
      areas.subgraphs!.flatMap((s) => [
        ...s.targets!,
        ...s.shared!.map((x) => x.target!),
      ]),
    ).toEqual([general]);
    expect(await states()).toEqual([
      ["usr_eve", "billing", "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED"],
      ["usr_alan", "core", "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED"],
    ]);
  });

  it("refuses refs in the backend's order and words", async () => {
    const eveSave = (refs: { ontologyId?: string; subgraph?: string }[]) =>
      save(user("usr_eve"), refs);
    const many = Array.from({ length: 101 }, (_, i) => ref(`s${i}`));
    expect(refusal(await eveSave(many))).toEqual([
      400,
      "a principal holds at most 100 subgraph grants",
    ]);
    expect(refusal(await eveSave([{ subgraph: "billing" }]))).toEqual([
      400,
      "name the ontology of each subgraph grant",
    ]);
    for (const bad of ["Billing", "foundry_core", "all", ""])
      expect(refusal(await eveSave([ref(bad)]))).toEqual([
        400,
        "subgraph names are lowercase letters, digits and underscores",
      ]);
    expect(refusal(await eveSave([ref("billing"), ref("billing")]))).toEqual([
      400,
      "each subgraph is granted once",
    ]);
    expect(refusal(await eveSave([ref("billing", "ont_gone")]))).toEqual([
      404,
      "the ontology was not found",
    ]);
    const missing = await eveSave([ref("usage")]);
    expect(refusal(missing)).toEqual([
      400,
      `the ontology's current load has no subgraph "usage"`,
    ]);
    expect(reason(missing)).toBe("FOUNDRY_SUBGRAPH_NOT_LOADED");
    // An ontology whose current load has no subgraphs: Customer contracts.
    await loaded();
    const whole = await eveSave([ref("billing", "ont_acme_contracts")]);
    expect(reason(whole)).toBe("FOUNDRY_SUBGRAPH_NOT_LOADED");
    // Nothing was saved by any of them.
    expect(await states()).toEqual([]);
    // Where granting by subgraph is off, a new ref is refused.
    Object.assign(config, { subgraphSplit: false });
    const off = await eveSave([ref("billing")]);
    expect(refusal(off)).toEqual([
      400,
      "granting subgraphs is off in this deployment",
    ]);
    expect(reason(off)).toBe("FOUNDRY_SUBGRAPH_SPLIT_OFF");
    expect((await list()).subgraphGrantsOn).toBe(false);
  });

  it("checks only new refs, keeps rows a save leaves out, and removes with the flag off", async () => {
    await save(user("usr_eve"), [ref("billing")]);
    Object.assign(config, { subgraphSplit: false });
    // Held already: never checked again, flag or not.
    expect((await save(user("usr_eve"), [ref("billing")])).status).toBe(200);
    expect(
      reason(await save(user("usr_eve"), [ref("billing"), ref("core")])),
    ).toBe("FOUNDRY_SUBGRAPH_SPLIT_OFF");
    // A save naming no subgraph grants leaves them as they are.
    expect((await save(user("usr_eve"), undefined, [general])).status).toBe(
      200,
    );
    expect(await states()).toEqual([
      ["usr_eve", "billing", "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE"],
    ]);
    // Taking them away is always allowed.
    expect((await save(user("usr_eve"), [])).status).toBe(200);
    expect(await states()).toEqual([]);
  });

  it("confines whom it gives, as source grants do", async () => {
    // Alan queries databases outside Foundry: a new ref can't confine him.
    expect(refusal(await save(user("usr_alan"), [ref("billing")]))).toEqual([
      400,
      "this member can write a project or query its databases outside Foundry; take that access away in the Helix dashboard first",
    ]);
    // A key given one holds it, and is listed among the principals.
    const key = {
      kind: "KIND_SERVICE_CREDENTIAL",
      id: "sc_acme_support",
    } as const;
    expect((await save(key, [ref("core")])).status).toBe(200);
    // Eve holding only subgraph grants still holds sources: her restriction
    // can't be lifted until they go.
    await save(user("usr_eve"), [ref("billing")]);
    expect(
      refusal(await call("PUT", `${A}/members/usr_eve`, { restricted: false })),
    ).toEqual([
      400,
      "this member holds sources, their own or a team's; take those away first",
    ]);
    await save(user("usr_eve"), []);
    expect(
      (await call("PUT", `${A}/members/usr_eve`, { restricted: false })).status,
    ).toBe(200);
    // Revoking the key deletes its subgraph grants.
    expect(await states()).toEqual([
      ["sc_acme_support", "core", "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE"],
    ]);
    await call("DELETE", `${WS}/service-credentials/sc_acme_support`);
    expect(await states()).toEqual([]);
  });

  it("restricts a team's members, and goes with the team", async () => {
    const team = (
      await call("POST", `${A}/teams`, {
        name: "Billing",
        memberUserIds: ["usr_eve"],
      })
    ).body.team as wfe.FoundryTeam;
    await save(user("usr_eve"), []);
    await call("PUT", `${A}/members/usr_eve`, { restricted: false });
    expect((await list()).restrictedUserIds).toEqual([]);
    const principal = { kind: "KIND_TEAM", id: team.id! } as const;
    expect((await save(principal, [ref("billing")])).status).toBe(200);
    expect((await list()).restrictedUserIds).toEqual(["usr_eve"]);
    // Eve reads through her team's grant: she is told her team's row.
    const mine = await me();
    expect(mine.hasGrants).toBe(true);
    expect(mine.partialOntologyIds).toContain(AREAS_ID);
    expect(mine.subgraphGrants!.map((g) => [g.principal, g.subgraph])).toEqual([
      [principal, "billing"],
    ]);
    // The team holds sources, so its member stays restricted.
    expect(
      (await call("PUT", `${A}/members/usr_eve`, { restricted: false })).status,
    ).toBe(400);
    await call("DELETE", `${A}/teams/${team.id}`);
    expect(await states()).toEqual([]);
  });

  it("counts a subgraph grant that gives nothing as a grant on /me", async () => {
    await save(user("usr_eve"), [ref("billing")]);
    // Its ontology deleted, the row goes with it.
    expect((await call("DELETE", AREAS)).status).toBe(200);
    expect(await states()).toEqual([]);
    expect((await me()).subgraphGrants).toBeUndefined();
  });

  it("isn't told on /me of a subgraph grant its ontology limit leaves out", async () => {
    await save(user("usr_eve"), [ref("billing")]);
    const told = async () =>
      (await me()).subgraphGrants?.map((g) => g.ontologyId);
    expect(await told()).toEqual([AREAS_ID]);
    const limit = (ontologyId: string) =>
      call("PUT", `${A}/grants`, {
        principal: user("usr_eve"),
        targets: [],
        ontologyLimit: { only: { ontologyIds: [ontologyId] } },
      });
    expect((await limit("ont_acme_sales")).status).toBe(200);
    expect(await told()).toBeUndefined();
    expect((await limit(AREAS_ID)).status).toBe(200);
    expect(await told()).toEqual([AREAS_ID]);
  });

  it("is told only the subgraphs it holds, and picks among them", async () => {
    await save(user("usr_eve"), [ref("billing")]);
    const o = (await eve("GET", AREAS)).body.ontology as wfe.FoundryOntology;
    expect(o.partialAccess).toBe(true);
    expect(o.subgraphs!.map((s) => s.name)).toEqual(["billing"]);
    const v = (await eve("GET", `${AREAS}/versions/ver_areas_2`)).body
      .version as wfe.OntologyVersion;
    expect(v.subgraphs!.map((s) => s.name)).toEqual(["billing"]);
    const Q = `${AREAS}/questions`;
    const pick = (subgraphs: string[], clientToken: string) =>
      eve("POST", Q, {
        question: "Which invoices?",
        clientToken,
        scope: { pick: { subgraphs } },
      });
    // One it isn't told of reads the same, declared or not.
    for (const hidden of ["core", "usage"])
      expect(refusal(await pick([hidden], hidden))).toEqual([
        400,
        `scope.pick names \`${hidden}\`, which is not a subgraph of this ontology you can read`,
      ]);
    expect((await pick(["billing"], "p1")).status).toBe(200);
    // Holding both, it holds the whole load and is told every subgraph.
    await save(user("usr_eve"), [ref("billing"), ref("core")]);
    const all = (await eve("GET", AREAS)).body.ontology as wfe.FoundryOntology;
    expect(all.partialAccess).toBeUndefined();
    expect(all.subgraphs!.map((s) => s.name)).toEqual(["billing", "core"]);
    expect((await me()).ontologyIds).toContain(AREAS_ID);
    expect((await me()).partialOntologyIds || []).not.toContain(AREAS_ID);
  });

  it("previews a version that drops a subgraph as a subgraph loss", async () => {
    await save(user("usr_eve"), [ref("billing")]);
    const losses = (
      await preview({
        loadVersion: { ontologyId: AREAS_ID, versionId: "ver_areas_1" },
      })
    ).body.losses as wfe.FoundryAccessLoss[];
    expect(losses).toEqual([
      { principal: user("usr_eve"), ontologyId: AREAS_ID, keepsPart: false },
      {
        principal: user("usr_eve"),
        ontologyId: AREAS_ID,
        keepsPart: false,
        subgraph: ref("billing"),
      },
    ]);
    // With no grant of either kind, there is nothing to tell.
    await save(user("usr_eve"), []);
    expect(
      (
        await preview({
          loadVersion: { ontologyId: AREAS_ID, versionId: "ver_areas_1" },
        })
      ).body,
    ).toEqual({});
  });

  it("previews what a version gives a subgraph grant more of", async () => {
    // At version 3 invoices are read by core and billing: billing alone
    // gives nothing of them, and version 2 gives them to billing alone.
    Object.assign(config, { reloadFixture: true });
    applyConfig();
    await save(user("usr_eve"), [ref("billing")]);
    const areas = (await list()).ontologies!.find(
      (o) => o.ontologyId === AREAS_ID,
    )!;
    const billing = areas.subgraphs!.find((s) => s.name === "billing")!;
    expect(billing.targets).toEqual([]);
    expect(billing.shared!.map((x) => [strip(x.target!), x.subgraphs])).toEqual(
      [[invoices, ["billing", "core"]]],
    );
    const r = (
      await preview({
        loadVersion: { ontologyId: AREAS_ID, versionId: "ver_areas_2" },
      })
    ).body as wfe.PreviewFoundryAccessChangeResponse;
    expect(r.gains).toEqual([
      {
        principal: user("usr_eve"),
        subgraph: ref("billing"),
        added: [invoices],
      },
    ]);
    // Deleting the connector both read gives no one more.
    expect(
      (await preview({ deleteConnector: "conn_acme_stripe" })).body.gains,
    ).toBeUndefined();
  });
});

describe("value decisions a grantee holds part of a load with", () => {
  // As the backend's Grants.Part reads FoundryLoadHoldings: each property's
  // decisions are withheld unless every one recorded the documents its value
  // came from and the reader covers the sets those are in now, whatever the
  // documents of the load the reader reads. One it covers gives its sets to
  // what a question it asks keeps (Part.DecisionSets).
  const ONT = "ont_acme_contracts";
  const newSet = async (name: string) =>
    (await call("POST", `${F}/document-sets`, { name })).body.set.id as string;
  const hr = () => newSet("HR");
  const setTarget = (documentSetId: string): wfe.FoundryAccessTarget => ({
    kind: "KIND_DOCUMENT_SET",
    documentSetId,
  });
  const doc = (name: string, setId: string) =>
    upload(
      name,
      Buffer.from(`# ${name}\n\nA note of its own: ${name}.\n`),
      setId,
    );
  /** Value decisions saved on the ontology, each with the documents it came from. */
  const decide = (
    ...made: { prop: string; documents: string[]; entityKey?: string }[]
  ) => {
    decisions.set(
      ONT,
      made.map((d, i) => ({
        id: `dec_value_${i}`,
        kind: "prop" as const,
        type: "Customer",
        entityKey: d.entityKey ?? "cus_GLOBEX01",
        prop: d.prop,
        value: { text: `value ${i}` },
        decidedByUserId: "usr_ada",
        decidedAt: "2026-10-19T12:00:00Z",
      })),
    );
    made.forEach(
      (d, i) =>
        d.documents.length &&
        decisionDocuments.set(`dec_value_${i}`, d.documents),
    );
  };
  /** Version 3 loaded, current, copying the decisions saved now. */
  async function load(token = "l") {
    Object.assign(config, { loadStepMs: 50 });
    const made = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: token,
      })
    ).body.load;
    later(10_000);
    expect(
      (await call("GET", `${O}/loads/${made.id}`)).body.load,
    ).toMatchObject({ status: "ready", current: true });
    return made.id as string;
  }
  /** What `userId` is told of the load through `guarded`, if a grantee. */
  async function told(userId = "usr_eve") {
    const route = guarded({
      method: "GET",
      path: "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}",
      handle: (req) => ({
        status: 200,
        body: req.grantee && {
          visibility: req.grantee.visibility(ONT),
          seen: req.grantee.seen(ONT),
          partial: req.grantee.covered.get(ONT)?.partial,
        },
      }),
    });
    const r = await route.handle({
      method: "GET",
      path: O,
      params: { workspaceId: "ws_acme", ontologyId: ONT },
      query: new URLSearchParams(),
      body: undefined,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    });
    expect(r.status).toBe(200);
    return r.body as
      | { visibility: Visibility; seen: MockSeen; partial: boolean }
      | undefined;
  }
  const set = (setId: string) => ({ setId, connectorId: "" });

  it("withholds, of a load of no documents, only what the reader doesn't cover", async () => {
    // The documents the values came from are in sets version 3 doesn't
    // read, so the load reads Stripe alone and holds no document.
    const billingSet = await newSet("Billing"),
      hrSet = await hr();
    const billing = await doc("billing.md", billingSet),
      staff = await doc("staff.md", hrSet);
    decide(
      { prop: "currency", documents: [billing] },
      { prop: "email", documents: [staff] },
    );
    await load();
    await grant(user("usr_eve"), [stripe, general, setTarget(billingSet)]);
    const part = (await told())!;
    expect(part.partial).toBe(true);
    expect(part.visibility.documents).toEqual({ only: [] });
    // Before, a load of no documents withheld every decision.
    expect(part.visibility.withheld).toEqual([
      { type: "Customer", prop: "email" },
    ]);
    expect(part.seen.decisionSets).toEqual([set(billingSet)]);
    // Without Billing, it covers neither.
    await grant(user("usr_eve"), [stripe]);
    expect((await told())!.visibility.withheld).toEqual([
      { type: "Customer", prop: "currency" },
      { type: "Customer", prop: "email" },
    ]);
  });

  it("withholds, of a load whose documents it reads all, what it doesn't cover or was never recorded", async () => {
    const hrSet = await hr();
    const contract = await uploadContract(),
      staff = await doc("staff.md", hrSet);
    decide(
      { prop: "currency", documents: [staff] },
      { prop: "email", documents: [] },
      { prop: "company_name", documents: [contract] },
    );
    await load();
    await grant(user("usr_eve"), [stripe, general]);
    const part = (await told())!;
    expect(part.partial).toBe(true);
    expect(part.visibility.documents).toBe("all");
    // Before, a reader of every document was withheld nothing.
    expect(part.visibility.withheld).toEqual([
      { type: "Customer", prop: "currency" },
      { type: "Customer", prop: "email" },
    ]);
    expect(part.seen.decisionSets).toEqual([set("set_acme_general")]);
    // A decision never recorded holds what nothing covers: even everything
    // in the workspace reads the load only in part, and withholds it.
    await grant(user("usr_eve"), [everything]);
    const all = (await told())!;
    expect(all.partial).toBe(true);
    expect(all.visibility.withheld).toEqual([
      { type: "Customer", prop: "email" },
    ]);
    expect((await contractsAccess())?.inputs?.uncoverable).toBe(true);
  });

  it("gives, of a load whose documents it reads some of, a decision it covers", async () => {
    const hrSet = await hr();
    const contract = await uploadContract(),
      notes = await doc("notes.md", "set_acme_general");
    decide(
      { prop: "currency", documents: [contract] },
      { prop: "email", documents: [notes] },
    );
    await load();
    // The notes move out of General after the load read them: they count
    // by the set they are in now.
    await call("POST", `${F}/documents/${notes}:move`, { setId: hrSet });
    await grant(user("usr_eve"), [stripe, general]);
    const part = (await told())!;
    expect(part.visibility.documents).toEqual({ only: [contract] });
    // Before, a reader of some documents was withheld every decision.
    expect(part.visibility.withheld).toEqual([
      { type: "Customer", prop: "email" },
    ]);
    expect(part.seen.decisionSets).toEqual([set("set_acme_general")]);
    // Two decisions of one property: one it doesn't cover withholds both.
    decide(
      { prop: "currency", documents: [contract] },
      { prop: "currency", documents: [notes], entityKey: "cus_INITECH2" },
    );
    await load("again");
    expect((await told())!.visibility.withheld).toEqual([
      { type: "Customer", prop: "currency" },
    ]);
  });

  it("leaves a manager and a reader of the whole load as they were", async () => {
    const hrSet = await hr();
    const contract = await uploadContract(),
      staff = await doc("staff.md", hrSet);
    decide(
      { prop: "currency", documents: [contract] },
      { prop: "email", documents: [staff] },
    );
    await load();
    // A manager reads through no grants.
    expect(await told("usr_ada")).toBeUndefined();
    // Covering every set the load and its decisions read, Eve reads it whole.
    await grant(user("usr_eve"), [stripe, general, setTarget(hrSet)]);
    const whole = (await told())!;
    expect(whole.partial).toBe(false);
    expect(whole.visibility).toMatchObject({ documents: "all", withheld: [] });
    // Its decisions' sets are among what the load reads.
    expect(
      (await contractsAccess())?.inputs?.documentSets?.map(
        (s) => s.documentSetId,
      ),
    ).toEqual(["set_acme_general", hrSet]);
    // HR alone is what she lacks without it.
    await grant(user("usr_eve"), [stripe, general]);
    expect((await told())!.partial).toBe(true);
  });

  it("records what a chosen value came from, and a new value keeps it", async () => {
    const billing = await doc("billing.md", "set_acme_general");
    await upload(
      "terms.md",
      Buffer.from(
        "# Billing terms\n\nGlobex Corporation is billed in GBP. Globex Corporation signed.\n",
      ),
      "set_acme_general",
    );
    const loadId = await load();
    const review = [...tenantGraph("ten_acme_contracts").view(loadId).nodes()]
      .filter((n) => n.label === FOUNDRY_NODES.Review)
      .find((n) => n.props.reason === "prop_conflict")!;
    const quoted = JSON.parse(String(review.props.values)).map(
      (q: { doc_id: string }) => q.doc_id,
    );
    expect(quoted).not.toContain(billing);
    const settle = (text: string) =>
      call("POST", `${O}/reviews/${review.props.review_key}:settle`, {
        decision: { prop: { text } },
      });
    const first = (await settle("GBP")).body.decision.id as string;
    expect(decisionDocuments.get(first)).toEqual(quoted);
    // Another value is a new decision, decided from what the first was.
    const next = (await settle("EUR")).body.decision.id as string;
    expect(next).not.toBe(first);
    expect(decisionDocuments.get(next)).toEqual(quoted);
    // Its documents in a set Eve doesn't hold, she is withheld it.
    const hrSet = await hr();
    for (const d of quoted)
      await call("POST", `${F}/documents/${d}:move`, { setId: hrSet });
    await grant(user("usr_eve"), [stripe, general]);
    expect((await told())!.visibility.withheld).toEqual([
      { type: "Customer", prop: "currency" },
    ]);
    await grant(user("usr_eve"), [stripe, general, setTarget(hrSet)]);
    expect((await told())!.visibility.withheld).toEqual([]);
  });
});
