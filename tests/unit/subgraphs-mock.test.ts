import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import acme from "../../backend/sample/acme.json";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import {
  ACME_REFUSED,
  ACME_SPLIT,
  CONTRACTS_SPLIT,
} from "../../mock/fixtures/subgraphs";
import { routes } from "../../mock/routes";
import {
  reviseDefinition,
  splitDefinition,
} from "../../mock/routes/ontology-revise";
import { config, db, resetState } from "../../mock/state";
import {
  compileTemplate,
  matchTemplate,
  type HttpMethod,
} from "@/shared/route-template";
import type * as wfe from "@/shared/wfe";
import { readAgentBundle } from "@/web/areas/ontology/model";
import * as subgraphs from "@/web/areas/ontology/subgraphs";

// The mock's :revise with a partition, as the backend's handler and worker
// and the engine's Revise answer one (the L2 contract's acceptance steps 2,
// 3, 4, 9, 11 and 13, on Customer contracts' version 3), and the mock's
// engine itself on the sample's draft.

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
      [4, LISTED],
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
      subgraphs: LISTED,
      splitAvailable: true,
      // Its parent's scope.
      documentSetIds: parent.documentSetIds,
    });
    const before = parent.definition as Record<string, any>,
      after = made.definition as Record<string, any>;
    expect(after.parent_version_id).toBe(PARENT);
    expect(after.mappings_toml).toBe(before.mappings_toml);
    expect(after.rules).toEqual(before.rules);
    // Every line of the parent's file is still there, in place; the lines
    // added are the subgraphs' tables and one `subgraph` line an item.
    const was = String(before.ontology_toml).split("\n");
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
    expect(made.subgraphs).toEqual([
      { name: "everything", description: "All of it.", types: 3 },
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
      "Edit only extraction routes, rules, constraints and the People enrichment item; an existing type's identifiers, and new props that the enrichment item, a route or a mapping of the revision fills; an existing mapping's new props, bound from its table's columns; or a new link the enrichment item's work history states or a route reads; subgraphs change with a partition.";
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
