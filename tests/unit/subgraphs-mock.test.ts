import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import type { IncomingMessage, ServerResponse } from "node:http";
import { Readable } from "node:stream";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import acme from "../../backend/onboarding/sample/acme.json";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import {
  ACME_REFUSED,
  ACME_SPLIT,
  CONTRACTS_SPLIT,
} from "../../mock/fixtures/subgraphs";
import { routes } from "../../mock/routes";
import { tenantGraph } from "../../mock/routes/databases";
import { handleDocumentUpload } from "../../mock/routes/documents";
import { ontologyLoad } from "../../mock/routes/loads";
import { ontologyVersion } from "../../mock/routes/ontology";
import {
  reviseDefinition,
  splitDefinition,
} from "../../mock/routes/ontology-revise";
import { applyConfig, config, db, resetState } from "../../mock/state";
import {
  compileTemplate,
  matchTemplate,
  type HttpMethod,
} from "@/shared/route-template";
import { FOUNDRY_NODES } from "@/shared/foundry-labels";
import type * as wfe from "@/shared/wfe";
import { readAgentBundle } from "@/web/areas/ontology/model";
import * as subgraphs from "@/web/areas/ontology/subgraphs";

// The mock's :revise with a partition, as the backend's handler and worker
// and the engine's Revise answer one (the L2 contract's acceptance steps 2,
// 3, 4, 9, 11 and 13, on Customer contracts' version 3), the mock's engine
// itself on the sample's draft, and what a set-current then does with the
// current load (steps 5, 6, 10 and 12).

const O = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts",
  PARENT = "ver_seed_3";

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
const post = (body: unknown, version = PARENT) =>
  call("POST", `${O}/versions/${version}:revise`, body);
/** A revision queued, then read once it has ended. */
async function revise(body: unknown, version = PARENT) {
  const created = await post(body, version);
  expect(created.status).toBe(200);
  expect(created.body.generation.status).toBe(
    "ONTOLOGY_GENERATION_STATUS_QUEUED",
  );
  vi.setSystemTime(Date.now() + 100);
  return (await call("GET", `${O}/generations/${created.body.generation.id}`))
    .body.generation as wfe.OntologyGeneration;
}
const versions = async () =>
  (await call("GET", `${O}/versions`)).body.versions as wfe.OntologyVersion[];
const generations = async () =>
  (await call("GET", `${O}/generations`)).body
    .generations as wfe.OntologyGeneration[];
const result = (g: wfe.OntologyGeneration) =>
  JSON.parse(g.revision?.resultJson || "null");

/**
 * A cut membership can't make valid: the contract in a subgraph of its own,
 * while the document route that creates it also fills the customer's.
 */
const REFUSED: wfe.OntologyPartition = {
  subgraphs: {
    core: { description: "Customers.", exports: ["Customer"] },
    agreements: {
      description: "The contracts signed with customers.",
      uses: ["core"],
      exports: ["Contract"],
    },
    billing: {
      description: "The invoices customers are billed.",
      uses: ["agreements", "core"],
    },
  },
  homes: {
    types: { Contract: "agreements", Customer: "core", Invoice: "billing" },
  },
};
const SPANS = {
  code: "Validation",
  boundary: "route_spans_subgraphs",
  item_id: "extraction.contracts",
  message:
    "route `contracts` writes into two subgraphs: it creates `Contract` (`agreements`) and it fills `Customer` (`core`): keep what it writes in one subgraph, or draft it again as one route per subgraph",
};
/** An edit that crosses nothing: the documents route reads every set. */
const ROUTE: wfe.OntologyEdit = {
  put: {
    itemId: "extraction.contracts",
    toml: '[extractions.contracts]\ndocuments = "all"\nlinks = ["signed_with"]\n\n[extractions.contracts.types.Contract]\ncreate = true\nprops = ["signed_on", "term_months"]\n\n[extractions.contracts.types.Customer]\nprops = ["currency"]\n',
  },
};
const LISTED = [
  {
    name: "billing",
    description: "The invoices customers are billed.",
    types: 1,
  },
  {
    name: "core",
    description: "Customers and the contracts signed with them.",
    types: 2,
  },
];
// As a version lists them: each with its digest, and no review until one
// is verified.
const VERSION_LISTED = LISTED.map((s) => ({
  ...s,
  digest: expect.stringMatching(/^sha256:[0-9a-f]{64}$/),
  review: null,
}));

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-19T12:00:00Z"));
  resetState();
  Object.assign(config, { ontologyStepMs: 10 });
});
afterEach(() => vi.useRealTimers());

describe("a partition on :revise", () => {
  it("refuses a cut membership can't make valid, with its findings, and stores nothing", async () => {
    for (const dryRun of [true, false]) {
      const g = await revise({ partition: REFUSED, dryRun });
      expect(g).toMatchObject({
        status: "ONTOLOGY_GENERATION_STATUS_FAILED",
        error: "the ontology agent refused this split; see findings",
        resultVersionId: "",
        revision: { parentVersionId: PARENT, dryRun, split: true },
      });
      expect(result(g)).toEqual({
        status: "refused",
        findings: [SPANS],
        cards: [],
      });
    }
    expect(await versions()).toHaveLength(3);
  });

  it("checks a clean split without storing a version", async () => {
    const g = await revise({ partition: CONTRACTS_SPLIT, dryRun: true });
    expect(g).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      error: "",
      resultVersionId: "",
      // A revision has no base version, and copies its parent's inputs.
      baseVersionId: "",
      revision: { parentVersionId: PARENT, dryRun: true, split: true },
      documentSetIds: ["set_acme_general"],
    });
    expect(g.revision?.resultJson).toBe(
      '{"status":"revised","findings":[],"cards":[],"rules":{"count":5,"evaluated":5}}',
    );
    expect(await versions()).toHaveLength(3);
    // Lists say it is a split, and leave its result out.
    const [listed] = await generations();
    expect(listed).toMatchObject({
      id: g.id,
      revision: { parentVersionId: PARENT, dryRun: true, split: true },
    });
    expect(listed!.revision).not.toHaveProperty("resultJson");
    // A revision by edits is no split.
    const edited = await revise({
      edits: [ROUTE],
      dryRun: true,
    });
    expect(edited.revision).toMatchObject({ split: false });
  });

  it("creates a version that differs from its parent in its subgraphs only", async () => {
    const parent = (await call("GET", `${O}/versions/${PARENT}`)).body
      .version as wfe.OntologyVersion;
    const g = await revise({ partition: CONTRACTS_SPLIT });
    expect(g).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      revision: { parentVersionId: PARENT, dryRun: false, split: true },
    });
    expect(g.resultVersionId).toBeTruthy();
    expect(result(g)).toEqual({
      status: "revised",
      findings: [],
      cards: [],
      rules: { count: 5, evaluated: 5 },
    });
    const listed = await versions();
    expect(listed.map((v) => [v.version, v.subgraphs])).toEqual([
      [4, VERSION_LISTED],
      [3, []],
      [2, []],
      [1, []],
    ]);
    const made = (await call("GET", `${O}/versions/${g.resultVersionId}`)).body
      .version as wfe.OntologyVersion;
    expect(made).toMatchObject({
      version: 4,
      isCurrent: false,
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
      source: "ONTOLOGY_SOURCE_MANUAL",
      generationId: g.id,
      subgraphs: VERSION_LISTED,
      splitAvailable: true,
      // Its parent's scope.
      documentSetIds: parent.documentSetIds,
    });
    const before = parent.definition as Record<string, any>,
      after = made.definition as Record<string, any>;
    expect(after.parent_version_id).toBe(PARENT);
    expect(after.mappings_toml).toBe(before.mappings_toml);
    expect(after.rules).toEqual(before.rules);
    // Every line of the parent's file, as the engine renders it, is still
    // there, in place; the lines added are the subgraphs' tables and one
    // `subgraph` line an item.
    const was = subgraphs
      .canonicalOntology(String(before.ontology_toml))
      .split("\n");
    let at = 0;
    const added = String(after.ontology_toml)
      .split("\n")
      .filter((line) => {
        if (line !== was[at]) return true;
        at++;
        return false;
      });
    expect(at).toBe(was.length);
    expect(added).toEqual([
      "[subgraphs.billing]",
      'description = "The invoices customers are billed."',
      'uses = ["core"]',
      "",
      "[subgraphs.core]",
      'description = "Customers and the contracts signed with them."',
      'exports = ["Contract", "Customer"]',
      "",
      // The three types, the relation, the four rules and the constraint.
      'subgraph = "core"',
      'subgraph = "core"',
      'subgraph = "billing"',
      'subgraph = "core"',
      'subgraph = "core"',
      'subgraph = "billing"',
      'subgraph = "billing"',
      'subgraph = "billing"',
      'subgraph = "billing"',
    ]);
    expect(after.draft.ontology_toml).toBe(after.ontology_toml);
    // The draft: a new item a subgraph, each homed item's snippet with its
    // `subgraph` line and nothing else of it changed, one revision on.
    const items = after.draft.draft.items,
      old = before.draft.draft.items;
    expect(after.draft.draft.rev).toBe(before.draft.draft.rev + 1);
    expect(items["subgraph.billing"]).toEqual({
      toml: '[subgraphs.billing]\ndescription = "The invoices customers are billed."\nuses = ["core"]\n',
      status: "user_edited",
      rationale: "User-authored revision.",
      serves: [],
      evidence_ids: [],
      basis: "process",
      pending: null,
    });
    expect(Object.keys(items).filter((i) => i.startsWith("subgraph."))).toEqual(
      ["subgraph.billing", "subgraph.core"],
    );
    for (const [id, home] of [
      ["type.Invoice", "billing"],
      ["type.Customer", "core"],
      ["rule.co_signers", "core"],
      ["rule.under_contract", "billing"],
      ["constraint.invoice_under_contract", "billing"],
    ] as const) {
      const [header, ...rest] = String(old[id].toml).split("\n");
      expect(items[id]).toEqual({
        ...old[id],
        toml: [header, `subgraph = "${home}"`, ...rest].join("\n"),
      });
    }
    // What has no home of its own is untouched.
    for (const id of ["link.billed_to", "mapping.invoices", "cq.CQ1"])
      expect(items[id]).toEqual(old[id]);
    // Nothing else moved: the parent is as it was, and still not current.
    expect(
      (await call("GET", `${O}/versions/${PARENT}`)).body.version.definition,
    ).toEqual(before);
    expect((await call("GET", O)).body.ontology).toMatchObject({
      currentVersionId: "ver_seed_1",
      subgraphs: [],
    });
  });

  it("re-cuts a split version, dropping the subgraphs the plan no longer has", async () => {
    const first = await revise({ partition: CONTRACTS_SPLIT });
    const again = await revise(
      {
        partition: {
          subgraphs: { everything: { description: "All of it." } },
          homes: {
            types: {
              Contract: "everything",
              Customer: "everything",
              Invoice: "everything",
            },
          },
        },
      },
      first.resultVersionId!,
    );
    expect(again.revision).toMatchObject({
      parentVersionId: first.resultVersionId,
      split: true,
    });
    const made = (await call("GET", `${O}/versions/${again.resultVersionId}`))
      .body.version;
    // Read alone, each subgraph names the sources its mappings read.
    expect(made.subgraphs).toEqual([
      {
        name: "everything",
        description: "All of it.",
        types: 3,
        digest: expect.stringMatching(/^sha256:/),
        review: null,
        sources: expect.arrayContaining([
          { table: { connectorId: "conn_acme_stripe", table: "customers" } },
        ]),
      },
    ]);
    const items = made.definition.draft.draft.items;
    expect(Object.keys(items).filter((i) => i.startsWith("subgraph."))).toEqual(
      ["subgraph.everything"],
    );
    expect(items["rule.under_contract"].toml).toContain(
      '[rules.under_contract]\nsubgraph = "everything"\n',
    );
    expect(
      items["rule.under_contract"].toml.match(/subgraph = /g),
    ).toHaveLength(1);
  });

  it("takes edits or a partition, never both and never neither", async () => {
    const both = await post({
      edits: [ROUTE],
      partition: CONTRACTS_SPLIT,
    });
    expect([both.status, both.body.message]).toEqual([
      400,
      "send edits or a partition, not both",
    ]);
    for (const neither of [{}, { edits: [] }, { partition: null }, undefined]) {
      const r = await post(neither);
      expect([r.status, r.body.message]).toEqual([
        400,
        "provide 1 to 100 edits",
      ]);
    }
    expect(await generations()).toHaveLength(4);
  });

  it("checks a partition's size before it queues anything", async () => {
    const homes = CONTRACTS_SPLIT.homes;
    const many = (n: number) => ({
      subgraphs: Object.fromEntries(
        Array.from({ length: n }, (_, i) => [
          `s${i}`,
          { description: "One of many." },
        ]),
      ),
      homes,
    });
    for (const partition of [{}, { subgraphs: {}, homes }, many(17)]) {
      const r = await post({ partition, dryRun: true });
      expect([r.status, r.body.message]).toEqual([
        400,
        "a partition declares 1 to 16 subgraphs",
      ]);
    }
    const big = await post({
      partition: {
        subgraphs: { core: { description: "x".repeat(257 << 10) } },
        homes,
      },
    });
    expect([big.status, big.body.message]).toEqual([
      400,
      "the partition exceeds 256 KiB",
    ]);
    expect(await generations()).toHaveLength(4);
    // Sixteen it queues: what they hold is the engine's to judge.
    const sixteen = await revise({ partition: many(16), dryRun: true });
    expect(sixteen.status).toBe("ONTOLOGY_GENERATION_STATUS_FAILED");
    expect(result(sixteen).findings.map((f: any) => f.boundary)).toEqual([
      "unknown_subgraph",
      "unknown_subgraph",
      "unknown_subgraph",
    ]);
  });

  it("drops the keys it doesn't know, as the gateway does", async () => {
    const g = await revise({
      partition: {
        proposed: true,
        subgraphs: {
          core: { description: "All of it.", sources: ["stripe"], uses: [3] },
        },
        homes: {
          types: { Contract: "core", Customer: "core", Invoice: "core" },
          links: { billed_to: "core" },
          rules: { invoiced: 3 },
        },
      },
      dryRun: true,
    });
    expect(g.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
    expect(result(g).status).toBe("revised");
  });

  it("keeps the checks every revision has: a manager, a finished agent draft, one live generation", async () => {
    const body = { partition: CONTRACTS_SPLIT, dryRun: true };
    expect(
      (await call("POST", `${O}/versions/${PARENT}:revise`, body, "usr_alan"))
        .status,
    ).toBe(403);
    const v1 = await post(body, "ver_seed_1");
    expect([v1.status, v1.body.message]).toEqual([
      400,
      "only an agent version with generation inputs can be revised",
    ]);
    expect((await post(body)).status).toBe(200);
    const second = await post(body);
    expect(second.status).toBe(409);
    expect(second.body.message).toContain("already queued, running");
  });

  it("answers the flag off with its reason, and queues nothing", async () => {
    Object.assign(config, { subgraphSplit: false });
    expect(
      (await call("GET", `${O}/versions/${PARENT}`)).body.version
        .splitAvailable,
    ).toBe(false);
    const off = await post({ partition: CONTRACTS_SPLIT, dryRun: true });
    expect(off.status).toBe(400);
    expect(off.body).toMatchObject({
      code: 9,
      message: "splitting an ontology into subgraphs is off in this deployment",
      details: [
        {
          "@type": "type.googleapis.com/google.rpc.ErrorInfo",
          reason: "FOUNDRY_SUBGRAPH_SPLIT_OFF",
        },
      ],
    });
    expect(off.body.details[0].reason).toBe(subgraphs.SPLIT_OFF);
    expect(await generations()).toHaveLength(4);
    // Both and neither are told first, as the backend checks them.
    expect(
      (
        await post({
          edits: [ROUTE],
          partition: CONTRACTS_SPLIT,
        })
      ).body.message,
    ).toBe("send edits or a partition, not both");
    // The flag gates nothing else: an edit is still revised.
    const edited = await revise({
      edits: [ROUTE],
      dryRun: true,
    });
    expect(edited.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
  });

  it("never withholds a split's result: it measures no load", async () => {
    Object.assign(config, { ontologyDatabaseHidden: true });
    const split = await revise({ partition: CONTRACTS_SPLIT, dryRun: true });
    expect(split.revision).not.toHaveProperty("resultWithheld");
    expect(result(split).status).toBe("revised");
    const edited = await revise({
      edits: [ROUTE],
      dryRun: true,
    });
    expect(edited.revision).toMatchObject({ resultWithheld: true });
    expect(edited.revision).not.toHaveProperty("resultJson");
  });

  it("carries the draft's open lint on a clean split, which still succeeds", async () => {
    Object.assign(config, { reviseLint: true });
    const g = await revise({ partition: CONTRACTS_SPLIT });
    expect(g.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
    expect(g.resultVersionId).toBeTruthy();
    expect(result(g).findings).toEqual([
      {
        code: "Lint",
        item_id: "type.Contract",
        message:
          "Sentences: the description of `Contract` should be one or two sentences.",
      },
    ]);
    // A refused split lists only what refuses it.
    expect(
      result(await revise({ partition: REFUSED, dryRun: true })).findings,
    ).toEqual([SPANS]);
    // An edit's revised result carries it too; a reset turns it off.
    const edited = await revise({
      edits: [ROUTE],
      dryRun: true,
    });
    expect(result(edited).findings.map((f: any) => f.code)).toEqual(["Lint"]);
    resetState();
    Object.assign(config, { ontologyStepMs: 10 });
    expect(
      result(await revise({ partition: CONTRACTS_SPLIT, dryRun: true }))
        .findings,
    ).toEqual([]);
  });
});

describe("the mock's Revise on a partition", () => {
  it("splits the sample's draft as the engine contract's worked example", () => {
    const r = splitDefinition(acme, ACME_SPLIT);
    const { definition, ...rest } = r;
    expect(rest).toEqual({
      status: "revised",
      findings: [],
      cards: [],
      rules: { count: 3, evaluated: 3 },
    });
    const files = {
      ontologyToml: acme.ontology_toml,
      mappingsToml: acme.mappings_toml,
    };
    const worked = subgraphs.checkPlan(files, ACME_SPLIT);
    if ("problems" in worked) throw new Error("refused");
    expect(definition).toMatchObject({
      ontology_toml: worked.ontologyToml,
      mappings_toml: acme.mappings_toml,
      rules: acme.rules,
      summary: acme.summary,
    });
    expect(subgraphs.withoutMembership(String(definition!.ontology_toml))).toBe(
      acme.ontology_toml,
    );
    expect(subgraphs.subgraphsOf(readAgentBundle(definition).layout)).toEqual([
      {
        name: "billing",
        description: "Plans, subscriptions and invoices.",
        types: 3,
      },
      {
        name: "core",
        description:
          "Accounts, their contacts and tickets, and what was said and promised to them.",
        types: 5,
      },
      {
        name: "usage",
        description: "Each account's monthly product usage.",
        types: 1,
      },
    ]);
    // The parent is not written to.
    expect(readAgentBundle(acme).layout).toEqual({ kind: "whole" });
  });

  it("refuses the cut of the contract's 3.4 with its six findings, in its order", () => {
    const r = splitDefinition(acme, ACME_REFUSED);
    expect(r).toEqual({
      status: "refused",
      cards: [],
      findings: [
        {
          code: "Validation",
          boundary: "end_not_exported",
          item_id: "link.attended_by",
          message:
            "link `attended_by` of subgraph `support` ends at `Contact`, which subgraph `core` does not export: add `Contact` to `exports` of `core`, or move `Contact` to `support`",
        },
        {
          code: "Validation",
          boundary: "end_not_exported",
          item_id: "link.on_plan",
          message:
            "link `on_plan` of subgraph `billing` ends at `Plan`, which subgraph `core` does not export: add `Plan` to `exports` of `core`, or move `Plan` to `billing`",
        },
        {
          code: "Validation",
          boundary: "end_not_exported",
          item_id: "link.requested_by",
          message:
            "link `requested_by` of subgraph `support` ends at `Contact`, which subgraph `core` does not export: add `Contact` to `exports` of `core`, or move `Contact` to `support`",
        },
        {
          code: "Validation",
          boundary: "mapping_creates_foreign",
          item_id: "mapping.subscriptions",
          message:
            'mapping `subscriptions` of subgraph `billing` creates `Plan` of subgraph `core` when it is missing (bind.plan): only a mapping of `core` creates `Plan`. Move `Plan` to `billing`, or draft the mapping again with `missing = "report"` on bind.plan; a load then no longer creates a `Plan` that only this table names',
        },
        {
          code: "Validation",
          boundary: "mapping_resolves_hidden",
          item_id: "mapping.tickets",
          message:
            "mapping `tickets` of subgraph `support` looks up `Contact` (bind.requester): subgraph `core` does not export `Contact`: export it, or move `Contact` to `support`",
        },
        {
          code: "Validation",
          boundary: "route_spans_subgraphs",
          item_id: "extraction.customer_documents",
          message:
            "route `customer_documents` writes into two subgraphs: it fills `Account` (`core`) and it creates `Commitment` (`support`): keep what it writes in one subgraph, or draft it again as one route per subgraph",
        },
      ],
    });
  });

  it("splits a draft with an unevaluated rule, with its parent's counts as they are", () => {
    const r = splitDefinition(
      { ...contracts, rules: { count: 6, evaluated: 5 } },
      {
        subgraphs: { core: { description: "All of it." } },
        homes: {
          types: { Contract: "core", Customer: "core", Invoice: "core" },
        },
      },
    );
    expect(r).toMatchObject({
      status: "revised",
      findings: [],
      cards: [],
      rules: { count: 6, evaluated: 5 },
      definition: { rules: { count: 6, evaluated: 5 } },
    });
  });

  it("gives a pass-1 error and a plan it can't place the finding codes the engine gives them", () => {
    const unknown = splitDefinition(contracts, {
      ...CONTRACTS_SPLIT,
      homes: {
        types: { ...CONTRACTS_SPLIT.homes.types, Acount: "core" },
      },
    });
    expect(unknown).toEqual({
      status: "refused",
      cards: [],
      findings: [
        {
          code: "InvalidEdit",
          boundary: "plan_unknown_item",
          item_id: "type.Acount",
          message:
            "the partition names type `Acount`, which this version does not have: take it out of `homes.types`",
        },
      ],
    });
    // An empty plan never reaches the engine through the API.
    expect(
      splitDefinition(contracts, { subgraphs: {}, homes: { types: {} } }),
    ).toEqual({
      status: "refused",
      cards: [],
      findings: [
        {
          code: "InvalidEdit",
          item_id: null,
          message: "a partition declares 1 to 16 subgraphs",
        },
      ],
    });
  });

  // The engine's case table (contract 3.6): the mock answers every plan as
  // the engine's Revise does, the finding codes included.
  const cases = (
    JSON.parse(
      readFileSync(
        new URL("./__fixtures__/subgraph-cases.json", import.meta.url),
        "utf8",
      ),
    ) as {
      plans: {
        name: string;
        ontology_toml: string;
        mappings_toml: string;
        partition: wfe.OntologyPartition;
        ontology_toml_after: string | null;
        findings: wfe.OntologyReviseFinding[];
      }[];
    }
  ).plans;
  it.each(cases.map((c) => [c.name, c] as const))(
    "answers the case table's plan %s as the engine does",
    (_, c) => {
      const r = splitDefinition(
        { ontology_toml: c.ontology_toml, mappings_toml: c.mappings_toml },
        c.partition,
      );
      if (c.ontology_toml_after === null) {
        expect(r).toEqual({
          status: "refused",
          cards: [],
          findings: c.findings,
        });
        return;
      }
      expect(r).toMatchObject({
        status: "revised",
        findings: [],
        cards: [],
        definition: {
          ontology_toml: c.ontology_toml_after,
          mappings_toml: c.mappings_toml,
        },
      });
    },
  );
});

describe("edits on a split version", () => {
  /** The contracts draft split by CONTRACTS_SPLIT, as the mock stores it. */
  const split = () => {
    const r = splitDefinition(
      { ...contracts, rules: { count: 5, evaluated: 5 } },
      CONTRACTS_SPLIT,
    );
    if (r.status !== "revised") throw new Error("refused");
    return r.definition!;
  };

  it("never change a subgraph: that takes a partition", () => {
    const r = reviseDefinition(
      split(),
      [
        {
          put: {
            itemId: "subgraph.core",
            toml: '[subgraphs.core]\ndescription = "Everything."\n',
          },
        },
        { remove: { itemId: "subgraph.billing" } },
      ],
      "none",
    );
    const message =
      "Edit only extraction routes, rules, constraints and the People enrichment item; an existing type's identifiers, and new props that the enrichment item, a route or a mapping of the revision fills; an existing mapping's new props, bound from its table's columns; or a new link the enrichment item's work history states or a route reads. Remove those, or an existing mapping, type, link or relation; a competency question or a link's or relation's declaration only with what it refers to; subgraphs change with a partition, but for dropping exports of types the batch removes.";
    expect(r).toEqual({
      status: "refused",
      cards: [],
      findings: [
        { code: "EditNotAllowed", item_id: "subgraph.core", message },
        { code: "EditNotAllowed", item_id: "subgraph.billing", message },
      ],
    });
    // On a whole version too.
    expect(
      reviseDefinition(
        contracts,
        [{ remove: { itemId: "subgraph.core" } }],
        "none",
      ).findings,
    ).toEqual([{ code: "EditNotAllowed", item_id: "subgraph.core", message }]);
  });

  it("are refused as Validation, with the boundary, when the files they leave break one", () => {
    // The rule's snippet without its `subgraph` line.
    const r = reviseDefinition(
      split(),
      [
        {
          put: {
            itemId: "rule.invoiced",
            toml: '[rules.invoiced]\ndescription = "A customer is invoiced once an invoice bills it."\ndatalog = "invoiced(c) :- billed_to(i, c)."\n',
          },
        },
      ],
      "none",
    );
    expect(r).toEqual({
      status: "refused",
      cards: [],
      findings: [
        {
          code: "Validation",
          boundary: "no_subgraph",
          item_id: "rule.invoiced",
          message:
            'rule `invoiced` has no `subgraph`: every type, relation, rule and constraint names one once the ontology declares subgraphs; add `subgraph = "<name>"`',
        },
      ],
    });
  });

  it("still revise what crosses nothing", () => {
    const r = reviseDefinition(split(), [ROUTE], "none");
    expect(r.status).toBe("revised");
    // The version stays split.
    expect(subgraphs.subgraphsOf(readAgentBundle(r.definition).layout)).toEqual(
      LISTED,
    );
  });
});

describe("set-current and the current load", () => {
  const ID = "ont_acme_contracts",
    WS = "/v1/workspaces/ws_acme/foundry";
  const current = async (
    versionId: string,
    expectedCurrentVersionId: string,
    more: object = {},
    ontology = O,
  ) =>
    call("POST", `${ontology}:set-current`, {
      versionId,
      expectedCurrentVersionId,
      ...more,
    });
  /** A load of a version, read once it has ended. */
  const loaded = async (versionId: string, ontology = O) => {
    const queued = await call("POST", `${ontology}/loads`, {
      versionId,
      clientToken: `tok-${versionId}-${Date.now()}`,
    });
    expect(queued.status, JSON.stringify(queued.body)).toBe(200);
    vi.setSystemTime(Date.now() + 10_000);
    return (await call("GET", `${ontology}/loads/${queued.body.load.id}`)).body
      .load as wfe.FoundryLoad;
  };
  const load = async (id: string) =>
    (await call("GET", `${O}/loads/${id}`)).body.load as wfe.FoundryLoad;
  const ontology = async () =>
    (await call("GET", O)).body.ontology as wfe.FoundryOntology;
  /** A version created by a revision of `parent`: a split, or an edit. */
  const made = async (body: object, parent = PARENT) => {
    const g = await revise(body, parent);
    expect(g.resultVersionId, g.error).toBeTruthy();
    return g.resultVersionId!;
  };
  /** Version 3 current and loaded, and its split, version 4. */
  const splitOfLoaded = async () => {
    expect((await current(PARENT, "ver_seed_1")).body.loadMove).toBeNull();
    const l = await loaded(PARENT);
    expect(l).toMatchObject({ status: "ready", current: true });
    return { l, split: await made({ partition: CONTRACTS_SPLIT }) };
  };
  const kept = (
    reason: "NEEDS_LOAD" | "BUSY",
    message: string,
    l: wfe.FoundryLoad,
    from = PARENT,
  ) => ({
    loadId: l.id,
    fromVersionId: from,
    kept: { reason: `FOUNDRY_LOAD_KEPT_REASON_${reason}`, message },
  });
  /** What the load's graph holds: its size, and the version labels in it. */
  const graph = (l: wfe.FoundryLoad) => {
    const g = tenantGraph("ten_acme_contracts"),
      view = g.view(l.id);
    return {
      nodes: g.nodes.size,
      edges: g.edges.size,
      marker: view.find(FOUNDRY_NODES.Load, "foundry_load", l.id)?.props
        .ontology_version,
      labels: [
        ...new Set(
          [...view.nodes()].flatMap((n) =>
            typeof n.props.ontology_version === "string"
              ? [n.props.ontology_version]
              : [],
          ),
        ),
      ],
    };
  };
  beforeEach(() => Object.assign(config, { loadStepMs: 10 }));

  it("moves the load to a split in place: no job, nothing written", async () => {
    const { l, split } = await splitOfLoaded();
    const before = graph(l);
    expect(before).toMatchObject({
      marker: "foundry-v3",
      labels: ["foundry-v3"],
    });
    const done = await current(split, PARENT);
    expect(done.status).toBe(200);
    expect(done.body.version).toMatchObject({ id: split, isCurrent: true });
    expect(done.body.loadMove).toEqual({
      loadId: l.id,
      fromVersionId: PARENT,
      moved: {},
    });
    expect(await ontology()).toMatchObject({
      currentVersionId: split,
      currentLoad: { id: l.id, version: "foundry-v4", versionId: split },
      subgraphs: LISTED,
      activeJob: null,
    });
    // The load is read at version 4, with the counts and jobs it had, and
    // now says where each subgraph stands: written by its load.
    const { subgraphs: rows, ...moved } = await load(l.id);
    expect(moved).toEqual({
      ...l,
      versionId: split,
      version: "foundry-v4",
    });
    expect(rows?.map((r) => [r.name, r.status, r.jobKind, r.jobId])).toEqual([
      ["billing", "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY", "load", l.id],
      ["core", "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY", "load", l.id],
    ]);
    expect(graph(l)).toEqual(before);
    // A retry whose first answer was lost: the load is already there.
    expect((await current(split, split)).body.loadMove).toBeNull();
  });

  it("keeps the load reading and writing under its marker's version", async () => {
    const { l, split } = await splitOfLoaded();
    await current(split, PARENT);
    const read = await call("POST", `${O}/loads/${l.id}:read`, {
      readsJson: JSON.stringify([
        { entity: { type: "Customer", id: "cus_GLOBEX01" } },
      ]),
    });
    expect(read.status, JSON.stringify(read.body)).toBe(200);
    // An upload into the set it reads: its extract runs at version 4, and
    // writes under the label the marker holds.
    const bytes = Buffer.from("# Order form\n\nGlobex Corporation signs.\n");
    const created = await call("POST", `${WS}/documents`, {
      name: "order-form.md",
      mediaType: "text/markdown",
      sizeBytes: String(bytes.length),
      sha256: createHash("sha256").update(bytes).digest("hex"),
      clientToken: "tok-order-form",
      setId: "set_acme_general",
    });
    expect(created.status, JSON.stringify(created.body)).toBe(200);
    const { document, upload } = created.body;
    const url = new URL(upload.url);
    expect(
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
        url,
      ),
    ).toBe(true);
    const done = await call(
      "POST",
      `${WS}/documents/${document.id}:complete`,
      {},
    );
    expect(done.body.reads).toEqual([
      { ontologyId: ID, outcome: "FOUNDRY_DOCUMENT_READ_OUTCOME_QUEUED" },
    ]);
    vi.setSystemTime(Date.now() + 10_000);
    const after = await load(l.id);
    expect(after.jobs?.[0]).toMatchObject({
      kind: "extract",
      status: "succeeded",
      versionId: split,
    });
    expect(after).toMatchObject({ versionId: split, version: "foundry-v4" });
    const now = graph(l);
    expect(now.marker).toBe("foundry-v3");
    expect(now.labels).toEqual(["foundry-v3"]);
    expect(
      tenantGraph("ten_acme_contracts")
        .view(l.id)
        .find(FOUNDRY_NODES.Document, "doc_id", document.id),
    ).toBeDefined();
  });

  it("moves back to the unsplit version, and across again", async () => {
    const { l, split } = await splitOfLoaded();
    await current(split, PARENT);
    const back = await current(PARENT, split);
    expect(back.body.loadMove).toEqual({
      loadId: l.id,
      fromVersionId: split,
      moved: {},
    });
    expect(await ontology()).toMatchObject({
      currentVersionId: PARENT,
      currentLoad: { id: l.id, version: "foundry-v3", versionId: PARENT },
      subgraphs: [],
    });
    // The marker's version again: nothing is left of the move.
    expect(ontologyLoad(ID, l.id)).not.toHaveProperty("markerVersionId");
    expect(await load(l.id)).toEqual(l);
    expect((await current(split, PARENT)).body.loadMove).toMatchObject({
      moved: {},
    });
    // A re-cut of the split is the unsplit version's too: one more step.
    const recut = await made(
      {
        partition: {
          subgraphs: { whole: { description: "All of it." } },
          homes: {
            types: { Contract: "whole", Customer: "whole", Invoice: "whole" },
          },
        },
      },
      split,
    );
    expect((await current(recut, split)).body.loadMove).toMatchObject({
      fromVersionId: split,
      moved: {},
    });
    expect(ontologyLoad(ID, l.id)).toMatchObject({
      versionId: recut,
      markerVersionId: PARENT,
    });
  });

  it("brings along a load that fell behind when the current version is made current again", async () => {
    // The split is current before anything is loaded; then the unsplit
    // version is loaded.
    await current(PARENT, "ver_seed_1");
    const split = await made({ partition: CONTRACTS_SPLIT });
    expect((await current(split, PARENT)).body.loadMove).toBeNull();
    const l = await loaded(PARENT);
    expect(await ontology()).toMatchObject({
      currentVersionId: split,
      currentLoad: { id: l.id, versionId: PARENT },
    });
    const again = await current(split, split);
    expect(again.body.loadMove).toEqual({
      loadId: l.id,
      fromVersionId: PARENT,
      moved: {},
    });
    expect((await ontology()).currentLoad?.versionId).toBe(split);
  });

  it("keeps the load for a version that differs in more than its subgraphs", async () => {
    const { l, split } = await splitOfLoaded();
    await current(split, PARENT);
    // An edit of the split: one more version, no split of anything.
    const edited = await made({ edits: [ROUTE] }, split);
    const done = await current(edited, split);
    expect(done.body.version).toMatchObject({ id: edited, isCurrent: true });
    expect(done.body.loadMove).toEqual(
      kept(
        "NEEDS_LOAD",
        "the current load is version 4, which differs from version 5 in more than its subgraphs: load version 5",
        l,
        split,
      ),
    );
    expect(await ontology()).toMatchObject({
      currentVersionId: edited,
      currentLoad: { id: l.id, version: "foundry-v4", versionId: split },
    });
    // The unsplit version it started from is its root no more than the
    // split's: the load at version 4 stays for version 2 too.
    expect((await current("ver_seed_2", edited)).body.loadMove).toMatchObject({
      kept: { reason: "FOUNDRY_LOAD_KEPT_REASON_NEEDS_LOAD" },
    });
  });

  it("says nothing of the load on an ontology nobody split", async () => {
    const SALES = `${WS}/ontologies/ont_acme_sales`;
    const l = await loaded("ver_sales_2", SALES);
    expect(l.status).toBe("ready");
    const done = await current("ver_sales_1", "ver_sales_2", {}, SALES);
    expect(done.status).toBe(200);
    expect(done.body.loadMove).toBeNull();
    expect((await call("GET", SALES)).body.ontology).toMatchObject({
      currentVersionId: "ver_sales_1",
      currentLoad: { id: l.id, versionId: "ver_sales_2" },
    });
    // Nor with no load at all.
    expect((await current(PARENT, "ver_seed_1")).body.loadMove).toBeNull();
  });

  it("keeps a load that isn't ready, one a fill is moving, and one whose last move failed", async () => {
    const { l, split } = await splitOfLoaded();
    // A state no route leaves a current load in: its status is asked first.
    ontologyLoad(ID, l.id)!.status = "writing";
    expect((await current(split, PARENT)).body.loadMove).toEqual(
      kept("NEEDS_LOAD", "the current load is writing: load version 4", l),
    );
    ontologyLoad(ID, l.id)!.status = "ready";
    // A finding's Add this link moves the load by heal's own path, which
    // answers nothing here; while it moves, nothing else moves the load.
    const fill = await current(PARENT, split, { fillFinding: "fp_1" });
    expect(fill.body.loadMove).toBeNull();
    expect((await current(split, PARENT)).body.loadMove).toEqual(
      kept(
        "BUSY",
        "the current load is moving to another version: make version 4 current again once it has",
        l,
      ),
    );
    // A move that was sent and given up.
    Object.assign(config, { healMove: "move_failed" });
    expect((await current(split, split)).body.loadMove).toEqual(
      kept(
        "NEEDS_LOAD",
        "the current load's last move in place failed: load version 4",
        l,
      ),
    );
    expect((await ontology()).currentLoad?.versionId).toBe(PARENT);
  });

  it("compares what the versions read as the workspace holds it now", async () => {
    await current(PARENT, "ver_seed_1");
    const l = await loaded(PARENT);
    // The parent's one set is deleted before the split: the split stores
    // no set, the parent still names the one that is gone.
    expect(
      (await call("DELETE", `${WS}/document-sets/set_acme_general`)).status,
    ).toBe(200);
    const split = await made({ partition: CONTRACTS_SPLIT });
    expect(ontologyVersion(ID, PARENT)!.documentSetIds).toEqual([
      "set_acme_general",
    ]);
    expect(ontologyVersion(ID, split)!.documentSetIds).toEqual([]);
    expect((await current(split, PARENT)).body.loadMove).toMatchObject({
      moved: {},
    });
    expect((await current(PARENT, split)).body.loadMove).toMatchObject({
      moved: {},
    });
    // A set the split reads and the load's version doesn't.
    const set = (
      await call("POST", `${WS}/document-sets`, { name: "Order forms" })
    ).body.set as wfe.FoundryDocumentSet;
    ontologyVersion(ID, split)!.documentSetIds.push(set.id);
    expect((await current(split, PARENT)).body.loadMove).toEqual(
      kept(
        "NEEDS_LOAD",
        "version 4 reads other document sets or tables than the current load: load version 4",
        l,
      ),
    );
  });

  it("moves nothing for a stale expectation", async () => {
    const { l, split } = await splitOfLoaded();
    const stale = await current(split, "ver_seed_1");
    expect([stale.status, stale.body.message]).toEqual([
      400,
      "the current ontology changed since you loaded it; reload and try again",
    ]);
    expect(await ontology()).toMatchObject({
      currentVersionId: PARENT,
      currentLoad: { id: l.id, versionId: PARENT },
    });
  });

  it("moves with the flag off: turning it off strands no load", async () => {
    const { split } = await splitOfLoaded();
    Object.assign(config, { subgraphSplit: false });
    expect((await current(split, PARENT)).body.loadMove).toMatchObject({
      moved: {},
    });
    expect((await current(PARENT, split)).body.loadMove).toMatchObject({
      moved: {},
    });
  });
});

describe("Contracts by area", () => {
  const AREAS = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_areas";

  it("starts with a ready load written at version 1 and read at its split", async () => {
    Object.assign(config, { subgraphFixture: true });
    applyConfig();
    const o = (await call("GET", AREAS)).body.ontology as wfe.FoundryOntology;
    expect(o).toMatchObject({
      currentVersionId: "ver_areas_2",
      currentLoad: { version: "foundry-v2", versionId: "ver_areas_2" },
      subgraphs: LISTED,
      activeJob: null,
    });
    const l = (await call("GET", `${AREAS}/loads/${o.currentLoad!.id}`)).body
      .load as wfe.FoundryLoad;
    expect(l).toMatchObject({
      status: "ready",
      current: true,
      versionId: "ver_areas_2",
      version: "foundry-v2",
    });
    expect(ontologyLoad("ont_acme_areas", l.id)).toMatchObject({
      markerVersionId: "ver_areas_1",
    });
    // It holds the tables' rows, written under version 1's label.
    const view = tenantGraph("ten_acme_areas").view(l.id);
    expect(
      view.find(FOUNDRY_NODES.Load, "foundry_load", l.id)?.props
        .ontology_version,
    ).toBe("foundry-v1");
    expect([...view.nodes()].some((n) => n.label === "Customer")).toBe(true);
    // Going back is one set-current.
    const back = await call("POST", `${AREAS}:set-current`, {
      versionId: "ver_areas_1",
      expectedCurrentVersionId: "ver_areas_2",
    });
    expect(back.body.loadMove).toEqual({
      loadId: l.id,
      fromVersionId: "ver_areas_2",
      moved: {},
    });
  });
});
