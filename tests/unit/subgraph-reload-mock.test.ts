import { createHash } from "node:crypto";
import type { IncomingMessage, ServerResponse } from "node:http";
import { Readable } from "node:stream";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { routes } from "../../mock/routes";
import { handleDocumentUpload } from "../../mock/routes/documents";
import { ontologyLoad } from "../../mock/routes/loads";
import { ontologyVersion, versionInputs } from "../../mock/routes/ontology";
import { sourceId } from "../../mock/routes/ontology-agent";
import { applyConfig, config, db, resetState } from "../../mock/state";
import { reloadReads } from "../../mock/subgraph-reads";
import {
  compileTemplate,
  matchTemplate,
  type HttpMethod,
} from "@/shared/route-template";
import type * as wfe from "@/shared/wfe";
import { readAgentBundle } from "@/web/areas/ontology/model";

// The mock's :reload (the L5 contract's §5.4 refusals it can know, the
// reload job's steps and the current load's subgraph rows), on the reload
// fixture: Contracts by area's version 3, split into core and billing,
// current and loaded in full, Stripe's invoices read by both.

const WS = "/v1/workspaces/ws_acme/foundry",
  O = `${WS}/ontologies/ont_acme_areas`,
  V3 = "ver_areas_3",
  V2 = "ver_areas_2",
  V1 = "ver_areas_1";

async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  user = "usr_ada",
) {
  const url = new URL(path, "http://mock");
  for (const r of routes) {
    const params =
      r.method === method &&
      matchTemplate(compileTemplate(r.path), url.pathname);
    if (params)
      return (await r.handle({
        method,
        path: url.pathname,
        params,
        query: url.searchParams,
        body,
        principal: { user: db.users.get(user)!, sessionId: "s" },
      })) as { status: number; body: any };
  }
  throw new Error(`Missing mock route: ${path}`);
}

const currentLoad = async () => {
  const o = (await call("GET", O)).body.ontology as wfe.FoundryOntology;
  return (await call("GET", `${O}/loads/${o.currentLoad!.id}`)).body
    .load as wfe.FoundryLoad;
};
const loads = async () =>
  (await call("GET", `${O}/loads`)).body.loads as wfe.FoundryLoad[];
const row = (l: wfe.FoundryLoad, name: string) =>
  l.subgraphs?.find((s) => s.name === name);
let n = 0;
const reload = (
  loadId: string,
  body: Partial<wfe.ReloadFoundryLoadRequest>,
  user?: string,
) =>
  call(
    "POST",
    `${O}/loads/${loadId}:reload`,
    { clientToken: `tok-${++n}`, ...body },
    user,
  );
/** The reload job's steps, run to their end. */
const later = () => vi.setSystemTime(Date.now() + 60_000);
const refusal = (r: { status: number; body: any }) => ({
  code: r.body?.code ?? r.status,
  message: r.body?.message,
});
const refused = async (
  r: Promise<{ status: number; body: any }>,
  message: string | RegExp,
) => {
  const got = await r;
  expect(got.status, JSON.stringify(got.body)).not.toBe(200);
  expect(refusal(got).message).toMatch(message);
};
/** Makes `versionId` current, its load kept where it is. */
const makeCurrent = (versionId: string, expected: string) =>
  call("POST", `${O}:set-current`, {
    versionId,
    expectedCurrentVersionId: expected,
  });

async function upload(name: string, text: string) {
  const bytes = Buffer.from(text);
  const created = await call("POST", `${WS}/documents`, {
    name,
    mediaType: "text/markdown",
    sizeBytes: String(bytes.length),
    sha256: createHash("sha256").update(bytes).digest("hex"),
    clientToken: `tok-${name}`,
    setId: "set_acme_general",
  });
  expect(created.status, JSON.stringify(created.body)).toBe(200);
  const { document, upload } = created.body;
  await handleDocumentUpload(
    Object.assign(Readable.from([bytes]), {
      method: "PUT",
      headers: Object.fromEntries(
        Object.entries(upload.headers as Record<string, string>).map(
          ([k, v]) => [k.toLowerCase(), v],
        ),
      ),
    }) as unknown as IncomingMessage,
    {
      setHeader: () => {},
      writeHead: () => {},
      end: () => {},
    } as unknown as ServerResponse,
    new URL(upload.url),
  );
  expect(
    (await call("POST", `${WS}/documents/${document.id}:complete`, {})).status,
  ).toBe(200);
  return document.id as string;
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-19T12:00:00Z"));
  resetState();
  Object.assign(config, { loadStepMs: 10, reloadFixture: true });
  applyConfig();
});
afterEach(() => vi.useRealTimers());

describe("the reload fixture", () => {
  it("declares no enrichment, and invoices read by both subgraphs", () => {
    const v = ontologyVersion("ont_acme_areas", V3)!;
    const bundle = readAgentBundle(v.definition);
    expect(bundle.enrichments.ok && bundle.enrichments.value).toEqual([]);
    expect(String(v.definition.mappings_toml)).not.toMatch(/enrichments/);
    const reads = reloadReads(
      v.version,
      v.definition,
      (versionInputs("ont_acme_areas", V3)?.tables || []).map((t) => ({
        connectorId: t.connectorId!,
        table: t.table!,
        source: sourceId(t.connectorId!, t.table!),
      })),
      [],
      ["set_acme_general"],
    );
    expect(reads.enriches).toBeUndefined();
    expect(reads.unnamed).toBeUndefined();
    expect(reads.subgraphs.map((s) => [s.name, s.sharedWith])).toEqual([
      ["billing", ["core"]],
      ["core", ["billing"]],
    ]);
    expect(reads.mapped.find((t) => t.table === "invoices")?.by).toEqual([
      "billing",
      "core",
    ]);
    // A whole version reads by no subgraph.
    expect(
      reloadReads(
        1,
        ontologyVersion("ont_acme_areas", V1)!.definition,
        [],
        [],
        [],
      ).subgraphs,
    ).toEqual([]);
  });

  it("is current and loaded, its subgraphs ready", async () => {
    const l = await currentLoad();
    expect(l).toMatchObject({ versionId: V3, status: "ready", current: true });
    expect(l.remapVersionId).toBeUndefined();
    for (const name of ["core", "billing"])
      expect(row(l, name)).toMatchObject({
        status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
        jobKind: "load",
        jobId: l.id,
        tablesBehind: 0,
        documentsWaiting: 0,
        unsettled: "0",
      });
    expect(row(l, "core")?.sharedWith).toEqual(["billing"]);
    expect(row(l, "billing")).toMatchObject({
      sharedWith: ["core"],
      tables: 1,
    });
    expect(row(l, "core")?.blocked).toBeUndefined();
    // No other load carries rows, nor any load with the flag off.
    for (const other of (await loads()).filter((x) => x.id !== l.id))
      expect(other.subgraphs).toBeUndefined();
    Object.assign(config, { subgraphSplit: false });
    expect((await currentLoad()).subgraphs).toBeUndefined();
  });
});

describe(":reload refusals", () => {
  it("checks the token and the selection first", async () => {
    const l = await currentLoad();
    for (const clientToken of ["", "x".repeat(65)])
      await refused(
        call("POST", `${O}/loads/${l.id}:reload`, {
          subgraphs: ["billing"],
          clientToken,
        }),
        "client_token is required, at most 64 characters",
      );
    for (const subgraphs of [
      [],
      ["billing", "billing"],
      ["Billing"],
      Array.from({ length: 17 }, (_, i) => `s${i}`),
    ])
      await refused(
        reload(l.id, { subgraphs }),
        "subgraphs: name 1 to 16 different subgraphs",
      );
  });

  it("is off with the deployment's flag, and an owner's or admin's", async () => {
    const l = await currentLoad();
    await refused(
      reload(l.id, { subgraphs: ["billing"] }, "usr_alan"),
      "permission denied",
    );
    Object.assign(config, { subgraphSplit: false });
    await refused(
      reload(l.id, { subgraphs: ["billing"] }),
      "reloading a subgraph is off on this deployment",
    );
  });

  it("reloads only the current load, ready, of a subgraph its version declares", async () => {
    const l = await currentLoad();
    await refused(
      reload("load_nope", { subgraphs: ["billing"] }),
      "load not found",
    );
    const old = (await loads()).find((x) => !x.current)!;
    await refused(
      reload(old.id, { subgraphs: ["billing"] }),
      "only the current load can be reloaded; make this load current first",
    );
    await refused(
      reload(l.id, { subgraphs: ["sales"] }),
      "v3 declares no subgraph `sales`",
    );
    Object.assign(config, { reloadBlocked: { billing: "the reason" } });
    await refused(reload(l.id, { subgraphs: ["billing"] }), "the reason");
    expect(row(await currentLoad(), "billing")?.blocked).toBe("the reason");
  });

  it("refuses while a job runs, and a load with no snapshots", async () => {
    const l = await currentLoad();
    expect((await reload(l.id, { subgraphs: ["billing"] })).status).toBe(200);
    await refused(
      reload(l.id, { subgraphs: ["core"] }),
      "a load or job of this ontology is queued or running; reload once it ends",
    );
    later();
    const stored = ontologyLoad("ont_acme_areas", l.id)!;
    stored.pins.clear();
    await refused(
      reload(l.id, { subgraphs: ["billing"] }),
      "this load was written before Helix recorded its tables' snapshots; load it again in full once, then reload its subgraphs",
    );
    expect(row(await currentLoad(), "core")?.blocked).toMatch(
      /before Helix recorded/,
    );
  });

  it("needs the snapshot of every table it doesn't reload", async () => {
    const l = await currentLoad();
    const stored = ontologyLoad("ont_acme_areas", l.id)!;
    const customers = [...stored.pins.keys()].find((k) =>
      k.endsWith("\u0000customers"),
    )!;
    stored.pins.delete(customers);
    await refused(
      reload(l.id, { subgraphs: ["billing"] }),
      /^the load holds no snapshot of .+ \/ customers, which `core` reads; load it again in full$/,
    );
    // Reloading core brings it up to date instead.
    expect((await reload(l.id, { subgraphs: ["core"] })).status).toBe(200);
  });

  it("moves the load only to the ontology's current version", async () => {
    const l = await currentLoad();
    await refused(
      reload(l.id, { subgraphs: ["billing"], versionId: V2 }),
      "only the ontology's current version, v3, can be reloaded into its current load",
    );
    // Made current, the whole version 1 can't take a reload; the load stays
    // at version 3.
    expect((await makeCurrent(V1, V3)).status).toBe(200);
    expect((await currentLoad()).remapVersionId).toBeUndefined();
    await refused(
      reload(l.id, { subgraphs: ["billing"], versionId: V1 }),
      "v1 declares no subgraphs; load it again in full",
    );
    expect((await makeCurrent(V2, V1)).status).toBe(200);
    Object.assign(config, { remapInPlace: false });
    expect((await currentLoad()).remapVersionId).toBeUndefined();
    await refused(
      reload(l.id, { subgraphs: ["billing"], versionId: V2 }),
      "moving the load to another version in place is off on this deployment; load v2 in full",
    );
  });

  it("replays a token for the same reload, and refuses it for anything else", async () => {
    const l = await currentLoad();
    const body = { subgraphs: ["billing", "core"], clientToken: "tok-same" };
    const first = await call("POST", `${O}/loads/${l.id}:reload`, body);
    expect(first.status).toBe(200);
    const again = await call("POST", `${O}/loads/${l.id}:reload`, {
      ...body,
      subgraphs: ["core", "billing"],
    });
    expect(again.status).toBe(200);
    expect(again.body.load.jobCount).toBe(first.body.load.jobCount);
    await refused(
      call("POST", `${O}/loads/${l.id}:reload`, {
        ...body,
        subgraphs: ["core"],
      }),
      "client_token was already used for another job",
    );
    // A load's own token is another job's.
    later();
    await refused(
      call("POST", `${O}/loads/${l.id}:reload`, {
        subgraphs: ["core"],
        clientToken: "seed:ont_acme_areas:ver_areas_3",
      }),
      "client_token was already used for another job",
    );
  });
});

describe("a reload job", () => {
  it("reloads its subgraphs in place and writes no load", async () => {
    const l = await currentLoad();
    const before = (await loads()).length;
    const queued = await reload(l.id, { subgraphs: ["billing"] });
    expect(queued.status).toBe(200);
    const live = await currentLoad();
    expect(live.jobs?.[0]).toMatchObject({
      kind: "reload",
      status: "queued",
      subgraphs: ["billing"],
      versionId: V3,
    });
    expect(row(live, "billing")).toMatchObject({
      status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING",
      jobKind: "reload",
      jobId: live.jobs![0]!.id,
    });
    expect(row(live, "core")?.status).toBe(
      "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
    );
    later();
    const done = await currentLoad();
    expect(done.jobs?.[0]).toMatchObject({
      kind: "reload",
      status: "succeeded",
    });
    expect(row(done, "billing")).toMatchObject({
      status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
      jobKind: "reload",
      jobId: done.jobs![0]!.id,
      loadedAt: done.jobs![0]!.finishedAt,
    });
    expect(row(done, "core")).toMatchObject({ jobKind: "load", jobId: l.id });
    expect(done).toMatchObject({ id: l.id, versionId: V3, status: "ready" });
    expect(await loads()).toHaveLength(before);
  });

  it("brings its tables up to date and leaves what it couldn't settle", async () => {
    const l = await currentLoad();
    Object.assign(config, {
      tablesBehind: { billing: 2 },
      documentsWaiting: { billing: 3 },
      reloadUnsettled: { billing: 4 },
    });
    const behind = await currentLoad();
    // Never more tables behind than it reads: billing reads one.
    expect(row(behind, "billing")).toMatchObject({
      status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL",
      tables: 1,
      tablesBehind: 1,
      documentsWaiting: 3,
    });
    expect(row(behind, "core")).toMatchObject({
      status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
      tablesBehind: 0,
    });
    await reload(l.id, { subgraphs: ["billing"] });
    later();
    expect(row(await currentLoad(), "billing")).toMatchObject({
      status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
      tablesBehind: 0,
      documentsWaiting: 0,
      unsettled: "4",
    });
  });

  it("fails untouched, or after it may have written with a full load in its place", async () => {
    const l = await currentLoad();
    Object.assign(config, { reloadOutcome: "fail" });
    await reload(l.id, { subgraphs: ["billing"] });
    later();
    const failed = await currentLoad();
    expect(row(failed, "billing")).toMatchObject({
      status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED",
      error: expect.stringMatching(/can't be reloaded in place/),
    });
    expect(row(failed, "billing")?.refreshLoadId).toBeUndefined();
    expect(row(failed, "core")?.status).toBe(
      "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
    );
    expect(failed.id).toBe(l.id);

    Object.assign(config, { reloadOutcome: "interrupted" });
    await reload(l.id, { subgraphs: ["core"] });
    vi.setSystemTime(Date.now() + 30);
    const touched = await currentLoad();
    expect(row(touched, "core")).toMatchObject({
      status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED",
      error: "the reload stopped part way; Helix is loading v3 again in full",
    });
    const refreshId = row(touched, "core")!.refreshLoadId!;
    const refresh = (await loads()).find((x) => x.id === refreshId);
    expect(refresh).toMatchObject({
      origin: "refresh",
      versionId: V3,
      current: false,
    });
    expect(ontologyLoad("ont_acme_areas", refreshId)?.clientToken).toBe(
      `reload-refresh:${touched.jobs!.find((j) => j.kind === "reload")!.id}`,
    );
    later();
    expect((await currentLoad()).id).toBe(refreshId);
  });

  it("stops at its cap", async () => {
    const l = await currentLoad();
    Object.assign(config, { reloadOutcome: "budget_exhausted" });
    await reload(l.id, { subgraphs: ["billing"] });
    later();
    const done = await currentLoad();
    expect(done.jobs?.[0]).toMatchObject({
      kind: "reload",
      status: "budget_exhausted",
    });
    expect(row(done, "billing")?.status).toBe(
      "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
    );
  });

  it("keeps the load where it is while it runs", async () => {
    const l = await currentLoad();
    await reload(l.id, { subgraphs: ["billing"] });
    expect((await makeCurrent(V2, V3)).body.loadMove).toMatchObject({
      kept: {
        reason: "FOUNDRY_LOAD_KEPT_REASON_BUSY",
        message:
          "Kept the current load as it is: a subgraph reload of it is running",
      },
    });
    expect((await currentLoad()).versionId).toBe(V3);
    await makeCurrent(V3, V2);
    await refused(
      call("POST", `${O}:set-current`, {
        versionId: V3,
        expectedCurrentVersionId: V3,
        fillFinding: "fnd_1",
      }),
      "a subgraph reload of this load is running; try once it ends",
    );
  });
});

describe("a reload to the current version", () => {
  it("moves the load, reading again only what the engine's routes say", async () => {
    const doc = await upload(
      "order-form.md",
      "# Order form\n\nGlobex Corporation signs.\n",
    );
    later();
    const l = await currentLoad();
    expect(l.jobs?.[0]).toMatchObject({ kind: "extract", status: "succeeded" });
    expect((await makeCurrent(V2, V3)).body.loadMove).toMatchObject({
      kept: {},
    });
    const before = await currentLoad();
    expect(before).toMatchObject({ versionId: V3, remapVersionId: V2 });
    const reads = reloadReads(
      2,
      ontologyVersion("ont_acme_areas", V2)!.definition,
      [],
      [],
      ["set_acme_general"],
    );
    const reader = reads.subgraphs.find(
      (s) => s.allSets || s.sets.includes("set_acme_general"),
    )!.name;
    const asked = {
      subgraphs: [reader],
      versionId: V2,
      clientToken: "tok-remap",
    };
    expect((await reload(l.id, asked)).status).toBe(200);
    later();
    const moved = await currentLoad();
    expect(moved).toMatchObject({ id: l.id, versionId: V2, status: "ready" });
    expect(moved.remapVersionId).toBeUndefined();
    // The same confirmation sent again once the job moved the load is the
    // remap it queued, never another job's token.
    const replayed = await reload(l.id, asked);
    expect(replayed.status, JSON.stringify(replayed.body)).toBe(200);
    expect(replayed.body.load.jobCount).toBe(moved.jobCount);
    await refused(
      reload(l.id, { subgraphs: [reader], clientToken: "tok-remap" }),
      "client_token was already used for another job",
    );
    // Version 2 changes no route the engine reads again
    // (reextract_routes), so, as the graph worker's remapReread owes them,
    // no document is read again, whatever subgraph is selected.
    expect(moved.jobs?.[0]).toMatchObject({
      kind: "reload",
      status: "succeeded",
      versionId: V2,
      progress: { documentsTotal: 0, documentsDone: 0 },
    });
    expect(row(moved, reader)?.status).toBe(
      "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
    );
    expect(doc).toBeTruthy();
  });

  it("reads a changed route's documents again", async () => {
    await upload(
      "order-form.md",
      "# Order form\n\nGlobex Corporation signs.\n",
    );
    later();
    const l = await currentLoad();
    // Version 4: version 3 with core's contracts route reading one prop less.
    const route =
      '[extractions.contracts]\ndocuments = ["set_acme_general"]\nlinks = ["signed_with"]\n\n[extractions.contracts.types.Contract]\ncreate = true\nprops = ["signed_on"]\n\n[extractions.contracts.types.Customer]\nprops = ["currency"]\n';
    const revised = await call("POST", `${O}/versions/${V3}:revise`, {
      edits: [{ put: { itemId: "extraction.contracts", toml: route } }],
    });
    expect(revised.status, JSON.stringify(revised.body)).toBe(200);
    let v4: string | undefined;
    for (let i = 0; i < 20 && !v4; i++) {
      later();
      v4 = (await call("GET", `${O}/generations/${revised.body.generation.id}`))
        .body.generation.resultVersionId;
    }
    expect(v4).toBeTruthy();
    expect((await makeCurrent(v4!, V3)).body.loadMove).toMatchObject({
      kept: {},
    });
    expect(
      (await reload(l.id, { subgraphs: ["core"], versionId: v4 })).status,
    ).toBe(200);
    later();
    const moved = await currentLoad();
    expect(moved).toMatchObject({ id: l.id, versionId: v4 });
    expect(moved.jobs?.[0]).toMatchObject({
      kind: "reload",
      status: "succeeded",
      progress: { documentsTotal: 1, documentsDone: 1 },
    });
  });

  it("is refused by the engine when the change reaches past the selection", async () => {
    const l = await currentLoad();
    await makeCurrent(V2, V3);
    for (const [outcome, words] of [
      [
        "not_confined",
        /^v2 changes the ontology in a way the load can't take in place: .+; load v2 in full$/,
      ],
      [
        "outside_selection",
        /^v2 also changes `core`; reload `billing` and `core` together, or load v2 in full$/,
      ],
    ] as const) {
      Object.assign(config, { reloadOutcome: outcome });
      await reload(l.id, { subgraphs: ["billing"], versionId: V2 });
      later();
      const after = await currentLoad();
      expect(after.versionId).toBe(V3);
      expect(row(after, "billing")?.error).toMatch(words);
    }
  });
});

describe("the local mock", () => {
  it("serves :reload", async () => {
    vi.resetModules();
    vi.stubEnv("MOCK_LOCAL_TOKEN", "local-token");
    try {
      const fresh = await import("../../mock/routes");
      const state = await import("../../mock/state");
      state.resetState();
      Object.assign(state.config, { loadStepMs: 10, reloadFixture: true });
      state.applyConfig();
      const local = async (
        method: HttpMethod,
        path: string,
        body?: unknown,
      ) => {
        const r = fresh.routes
          .map((x) => ({ ...x, c: compileTemplate(x.path) }))
          .find((x) => x.method === method && matchTemplate(x.c, path))!;
        return (await r.handle({
          method,
          path,
          params: matchTemplate(r.c, path) || {},
          query: new URLSearchParams(),
          body,
          principal: { user: state.db.users.get("usr_ada")!, sessionId: "s" },
        })) as { status: number; body: any };
      };
      const o = (await local("GET", O)).body.ontology as wfe.FoundryOntology;
      const r = await local("POST", `${O}/loads/${o.currentLoad!.id}:reload`, {
        subgraphs: ["billing"],
        clientToken: "tok-local",
      });
      expect(r.status, JSON.stringify(r.body)).toBe(200);
    } finally {
      vi.unstubAllEnvs();
      vi.resetModules();
    }
  });
});
