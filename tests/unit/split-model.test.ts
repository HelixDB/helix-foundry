import { describe, expect, it } from "vitest";
import acme from "../../backend/onboarding/sample/acme.json";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import { ACME_REFUSED, CONTRACTS_SPLIT } from "../../mock/fixtures/subgraphs";
import { ApiError } from "@/web/api";
import { readAgentBundle } from "@/web/areas/ontology/model";
import {
  CANNOT_DIVIDE,
  applyOffer,
  canCreateSplit,
  canStage,
  cannotDivide,
  draftFromPartition,
  draftStorageKey,
  editorProblems,
  fixAll,
  isSplitOff,
  isStaged,
  landings,
  madeCurrentText,
  mergeFindings,
  named,
  parsePlanDraft,
  planProblems,
  readLoadMove,
  reduce,
  splitProposal,
  startDraft,
  storeDraft,
  toPartition,
  typeSources,
  wouldLoop,
  type Action,
  type DraftId,
  type PlanDraft,
} from "@/web/areas/ontology/split-model";
import * as subgraphs from "@/web/areas/ontology/subgraphs";
import type * as wfe from "@/shared/wfe";

// The split editor's state: where a draft starts, what each action makes of
// it and which it refuses, the partition it asks for, the instant problems
// with their fixes, Fix all, and what a Check and a set-current answer.

const whole = readAgentBundle(contracts),
  sample = readAgentBundle(acme);
const checked = subgraphs.checkPlan(whole, CONTRACTS_SPLIT);
if ("problems" in checked) throw new Error("the fixture split is refused");
const split = readAgentBundle({
  ...contracts,
  ontology_toml: checked.ontologyToml,
});

const S1 = "s1" as DraftId,
  S2 = "s2" as DraftId,
  S3 = "s3" as DraftId;
const run = (draft: PlanDraft, ...actions: Action[]) =>
  actions.reduce(reduce, draft);
/** The draft's subgraphs by name, with what each holds, uses and exports. */
const shape = (d: PlanDraft) =>
  Object.fromEntries(
    d.subgraphs.map((s) => [
      s.name,
      {
        types: [...d.home].filter(([, h]) => h === s.id).map(([t]) => t),
        uses: [...s.uses].map((u) => d.subgraphs.find((x) => x.id === u)!.name),
        exports: [...d.exported].filter((t) => d.home.get(t) === s.id).sort(),
      },
    ]),
  );
/** Where the draft places what it places by hand, by subgraph name. */
const placedOf = (d: PlanDraft) =>
  Object.fromEntries(
    (["relations", "rules", "constraints"] as const).flatMap((kind) =>
      [...d.placed[kind]].map(([name, id]) => [
        `${kind}.${name}`,
        d.subgraphs.find((s) => s.id === id)!.name,
      ]),
    ),
  );
/** The contracts draft cut in two, with nothing else decided: Invoice in a new `billing`. */
const twoSubgraphs = (describe = false) =>
  run(
    startDraft(whole),
    { kind: "add" },
    { kind: "rename", subgraph: S2, name: "billing" },
    { kind: "move", type: "Invoice", to: S2 },
    ...(describe
      ? ([
          { kind: "describe", subgraph: S1, description: "Customers." },
          { kind: "describe", subgraph: S2, description: "Invoices." },
        ] as const)
      : []),
  );
/** That cut made clean: billing uses core, which exports what billing reads. */
const cleanCut = () =>
  run(
    twoSubgraphs(true),
    { kind: "use", subgraph: S2, uses: S1, on: true },
    { kind: "export", type: "Customer", on: true },
    { kind: "export", type: "Contract", on: true },
  );
const partitionOf = (d: PlanDraft) => {
  const valid = named(d);
  if (!valid) throw new Error("the draft's names don't make a partition");
  return toPartition(valid);
};

describe("where the editor starts", () => {
  it("is one subgraph, core, holding every type, for a whole version", () => {
    const d = startDraft(sample);
    expect(d.subgraphs).toEqual([
      { id: "s1", name: "core", description: "", uses: new Set() },
    ]);
    expect([...d.home.keys()]).toHaveLength(9);
    expect(new Set(d.home.values())).toEqual(new Set(["s1"]));
    expect(d.exported.size).toBe(0);
    expect(placedOf(d)).toEqual({});
    expect(isStaged(d, sample)).toBe(false);
  });

  it("is a split version's own split, with its rules left to Foundry", () => {
    const d = startDraft(split);
    expect(d.subgraphs.map((s) => [s.name, s.description])).toEqual([
      ["billing", "The invoices customers are billed."],
      ["core", "Customers and the contracts signed with them."],
    ]);
    expect(shape(d)).toEqual({
      billing: { types: ["Invoice"], uses: ["core"], exports: [] },
      core: {
        types: ["Contract", "Customer"],
        uses: [],
        exports: ["Contract", "Customer"],
      },
    });
    expect(placedOf(d)).toEqual({});
    // Sent as it is, it is the version's own partition: a re-cut that
    // changes nothing.
    expect(subgraphs.canonicalPartition(partitionOf(d))).toBe(
      subgraphs.canonicalPartition(CONTRACTS_SPLIT),
    );
    expect(planProblems(split, d)).toEqual([]);
    // Left out, each rule keeps the home it has.
    expect(Object.fromEntries(landings(split, d).rules)).toEqual({
      co_signers: "core",
      contract_invoices: "billing",
      invoiced: "billing",
      under_contract: "billing",
    });
  });

  it("has no type for a draft whose ontology doesn't parse", () =>
    expect(
      startDraft(readAgentBundle({ ...contracts, ontology_toml: "[" })).home
        .size,
    ).toBe(0));
});

describe("where the editor starts from the agent's proposal", () => {
  it("is the proposed cut, in its order, with its uses, exports and placements", () => {
    const d = draftFromPartition(whole, {
      subgraphs: {
        core: {
          description: "Customers and their contracts.",
          exports: ["Customer", "Contract", "Invoice"],
        },
        billing: { description: "Invoices.", uses: ["core"] },
      },
      homes: {
        types: { Contract: "core", Customer: "core", Invoice: "billing" },
        rules: { invoiced: "billing" },
        relations: { co_signed: "core" },
      },
    });
    expect(d.subgraphs.map((s) => [s.id, s.name, s.description])).toEqual([
      ["s1", "core", "Customers and their contracts."],
      ["s2", "billing", "Invoices."],
    ]);
    // Invoice is exported by a subgraph that doesn't hold it: not ticked.
    expect(shape(d)).toEqual({
      core: {
        types: ["Contract", "Customer"],
        uses: [],
        exports: ["Contract", "Customer"],
      },
      billing: { types: ["Invoice"], uses: ["core"], exports: [] },
    });
    expect(placedOf(d)).toEqual({
      "relations.co_signed": "core",
      "rules.invoiced": "billing",
    });
    expect(isStaged(d, whole)).toBe(true);
    expect(planProblems(whole, d)).toEqual([]);
  });

  it("drops what it can't take: unknown homes, uses, items and a loop", () => {
    const d = draftFromPartition(whole, {
      subgraphs: {
        a: { description: "A.", uses: ["b", "a", "nowhere"] },
        b: { description: "B.", uses: ["a"], exports: ["Ghost"] },
      },
      homes: {
        // Contract's home is undeclared, Customer's missing: both go to
        // the first.
        types: { Contract: "nowhere", Invoice: "b" },
        rules: { ghost: "a", invoiced: "nowhere" },
        constraints: { invoice_under_contract: "b" },
      },
    });
    expect(shape(d)).toEqual({
      a: { types: ["Contract", "Customer"], uses: ["b"], exports: [] },
      b: { types: ["Invoice"], uses: [], exports: [] },
    });
    expect(placedOf(d)).toEqual({
      "constraints.invoice_under_contract": "b",
    });
  });

  it("keeps the first 16 subgraphs, homing the rest's types in the first", () => {
    const names = Array.from({ length: 18 }, (_, i) => `s_${i}`);
    const d = draftFromPartition(whole, {
      subgraphs: Object.fromEntries(names.map((n) => [n, { description: n }])),
      homes: { types: { Contract: "s_17", Customer: "s_3" } },
    });
    expect(d.subgraphs).toHaveLength(subgraphs.MAX_SUBGRAPHS);
    expect(d.home.get("Contract")).toBe("s1");
    expect(d.home.get("Customer")).toBe("s4");
    expect(d.home.get("Invoice")).toBe("s1");
  });

  it("starts as a version's own start when it proposes no subgraph", () => {
    expect(
      draftFromPartition(split, { subgraphs: {}, homes: { types: {} } }),
    ).toEqual(startDraft(split));
    // A draft that doesn't parse has no type to home.
    expect(
      draftFromPartition(
        readAgentBundle({ ...contracts, ontology_toml: "[" }),
        {
          subgraphs: { core: { description: "All." } },
          homes: { types: { Contract: "core" }, rules: { invoiced: "core" } },
        },
      ).home.size,
    ).toBe(0);
  });
});

describe("the agent's split proposal", () => {
  const usage = {
    input: 1,
    cache_read: 0,
    cache_write: 0,
    output: 1,
    usd: 0.04,
  };
  const proposal = (
    status: wfe.OntologyGenerationStatus,
    over: Partial<wfe.OntologyGeneration> = {},
  ) => ({
    status,
    propose: { kind: "split" as const, versionId: "v" },
    ...over,
  });

  it("is under way until its generation ends", () => {
    for (const status of [
      "ONTOLOGY_GENERATION_STATUS_QUEUED",
      "ONTOLOGY_GENERATION_STATUS_RUNNING",
      "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT",
    ] as const)
      expect(splitProposal(proposal(status), "v")).toEqual({ kind: "live" });
  });

  it("is its partition once it succeeds", () => {
    const read = splitProposal(
      proposal("ONTOLOGY_GENERATION_STATUS_SUCCEEDED", {
        proposal: JSON.stringify({
          status: "done",
          findings: [],
          partition: CONTRACTS_SPLIT,
          usage,
        }),
      }),
      "v",
    );
    if (read.kind !== "ready") throw new Error(`read ${read.kind}`);
    expect(subgraphs.canonicalPartition(read.partition)).toBe(
      subgraphs.canonicalPartition(CONTRACTS_SPLIT),
    );
  });

  it("says why it gave none: a result it can't read, a failure, a cancel", () => {
    // A draft plan where a partition belongs, or nothing at all.
    for (const result of [
      JSON.stringify({
        status: "done",
        findings: [],
        draft: {
          suggest: "plan",
          reason: "r",
          subgraphs: [{ name: "a", description: "A.", uses: [], sources: [] }],
        },
        usage,
      }),
      undefined,
    ])
      expect(
        splitProposal(
          proposal("ONTOLOGY_GENERATION_STATUS_SUCCEEDED", {
            proposal: result,
          }),
          "v",
        ),
      ).toEqual({
        kind: "failed",
        error: "The agent’s proposal couldn’t be read. Propose again.",
      });
    const failed = JSON.stringify({
      status: "failed",
      error: "no types",
      usage,
    });
    expect(
      splitProposal(
        proposal("ONTOLOGY_GENERATION_STATUS_FAILED", {
          error: "claude refused the key",
          proposal: failed,
        }),
        "v",
      ),
    ).toEqual({ kind: "failed", error: "Claude refused the key." });
    expect(
      splitProposal(
        proposal("ONTOLOGY_GENERATION_STATUS_FAILED", { proposal: failed }),
        "v",
      ),
    ).toEqual({ kind: "failed", error: "No types." });
    expect(
      splitProposal(proposal("ONTOLOGY_GENERATION_STATUS_FAILED"), "v"),
    ).toEqual({
      kind: "failed",
      error: "The agent stopped without saying why.",
    });
    expect(
      splitProposal(proposal("ONTOLOGY_GENERATION_STATUS_CANCELLED"), "v"),
    ).toEqual({ kind: "failed", error: "The proposal was cancelled." });
  });

  it("is none of this version's: a plan proposal, another version's, or no proposal", () => {
    const succeeded = "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" as const;
    expect(splitProposal(proposal(succeeded), "w")).toEqual({
      kind: "elsewhere",
    });
    expect(
      splitProposal(
        proposal(succeeded, {
          propose: { kind: "draft", proposedPlanId: "p" },
        }),
        "v",
      ),
    ).toEqual({ kind: "elsewhere" });
    expect(splitProposal({ status: succeeded }, "v")).toEqual({
      kind: "elsewhere",
    });
  });
});

describe("an action on a draft", () => {
  const start = startDraft(whole);

  it("renames and describes one subgraph", () => {
    const d = run(
      start,
      { kind: "rename", subgraph: S1, name: "sales" },
      { kind: "describe", subgraph: S1, description: "Everything sold." },
    );
    expect(d.subgraphs).toEqual([
      {
        id: "s1",
        name: "sales",
        description: "Everything sold.",
        uses: new Set(),
      },
    ]);
    expect(d.home).toBe(start.home);
    expect(isStaged(d, whole)).toBe(true);
    // The same value again, or a subgraph it doesn't have, changes nothing.
    expect(reduce(d, { kind: "rename", subgraph: S1, name: "sales" })).toBe(d);
    expect(reduce(d, { kind: "rename", subgraph: S2, name: "x" })).toBe(d);
    expect(
      reduce(d, { kind: "describe", subgraph: S2, description: "x" }),
    ).toBe(d);
    expect(
      reduce(d, {
        kind: "describe",
        subgraph: S1,
        description: "Everything sold.",
      }),
    ).toBe(d);
  });

  it("adds an unnamed subgraph with an id of its own, up to 16", () => {
    let d = reduce(start, { kind: "add" });
    expect(d.subgraphs[1]).toEqual({
      id: "s2",
      name: "",
      description: "",
      uses: new Set(),
    });
    // An id is never reused: a subgraph added after a removal is new.
    d = run(
      d,
      { kind: "add" },
      { kind: "remove", subgraph: S2 },
      {
        kind: "add",
      },
    );
    expect(d.subgraphs.map((s) => s.id)).toEqual(["s1", "s3", "s4"]);
    for (let i = 0; i < 20; i++) d = reduce(d, { kind: "add" });
    expect(d.subgraphs).toHaveLength(subgraphs.MAX_SUBGRAPHS);
    expect(reduce(d, { kind: "add" })).toBe(d);
  });

  it("moves one type or many, and only types and subgraphs it has", () => {
    const two = reduce(start, { kind: "add" });
    const d = reduce(two, { kind: "move", type: "Invoice", to: S2 });
    expect(d.home.get("Invoice")).toBe("s2");
    expect(reduce(d, { kind: "move", type: "Invoice", to: S2 })).toBe(d);
    expect(reduce(d, { kind: "move", type: "Order", to: S2 })).toBe(d);
    expect(reduce(d, { kind: "move", type: "Invoice", to: S3 })).toBe(d);
    const all = reduce(d, {
      kind: "moveMany",
      types: ["Contract", "Customer", "Invoice", "Order"],
      to: S2,
    });
    expect(new Set(all.home.values())).toEqual(new Set(["s2"]));
    expect([...all.home.keys()]).toEqual(["Contract", "Customer", "Invoice"]);
    expect(reduce(all, { kind: "moveMany", types: [], to: S1 })).toBe(all);
  });

  it("ticks and unticks an export, of its own types only", () => {
    const d = reduce(start, { kind: "export", type: "Customer", on: true });
    expect([...d.exported]).toEqual(["Customer"]);
    expect(reduce(d, { kind: "export", type: "Customer", on: true })).toBe(d);
    expect(reduce(d, { kind: "export", type: "Order", on: true })).toBe(d);
    expect(
      reduce(d, { kind: "export", type: "Customer", on: false }).exported.size,
    ).toBe(0);
  });

  it("places a rule by hand, and leaves it to Foundry again", () => {
    const two = reduce(start, { kind: "add" });
    const d = reduce(two, {
      kind: "place",
      item: "rules",
      name: "invoiced",
      to: S2,
    });
    expect(d.placed.rules.get("invoiced")).toBe("s2");
    expect(
      reduce(d, { kind: "place", item: "rules", name: "invoiced", to: S2 }),
    ).toBe(d);
    expect(
      reduce(d, { kind: "place", item: "rules", name: "invoiced", to: S3 }),
    ).toBe(d);
    const left = reduce(d, {
      kind: "place",
      item: "rules",
      name: "invoiced",
      to: null,
    });
    expect(left.placed.rules.size).toBe(0);
    expect(
      reduce(left, {
        kind: "place",
        item: "rules",
        name: "invoiced",
        to: null,
      }),
    ).toBe(left);
  });

  it("lets one subgraph use another, unless it loops, names itself or names nothing", () => {
    const three = run(start, { kind: "add" }, { kind: "add" });
    const d = run(
      three,
      { kind: "use", subgraph: S2, uses: S1, on: true },
      { kind: "use", subgraph: S3, uses: S2, on: true },
    );
    expect([...d.subgraphs[1]!.uses]).toEqual(["s1"]);
    expect(reduce(d, { kind: "use", subgraph: S2, uses: S1, on: true })).toBe(
      d,
    );
    // Itself, a subgraph it doesn't have, and both ways round a loop: the
    // direct one and the one through s2.
    expect(reduce(d, { kind: "use", subgraph: S1, uses: S1, on: true })).toBe(
      d,
    );
    expect(
      reduce(d, { kind: "use", subgraph: S1, uses: "s9" as DraftId, on: true }),
    ).toBe(d);
    expect(
      reduce(d, { kind: "use", subgraph: "s9" as DraftId, uses: S1, on: true }),
    ).toBe(d);
    expect(reduce(d, { kind: "use", subgraph: S1, uses: S2, on: true })).toBe(
      d,
    );
    expect(reduce(d, { kind: "use", subgraph: S1, uses: S3, on: true })).toBe(
      d,
    );
    expect(wouldLoop(d, S1, S3)).toBe(true);
    expect(wouldLoop(d, S1, S1)).toBe(true);
    expect(wouldLoop(d, S3, S1)).toBe(false);
    const off = reduce(d, { kind: "use", subgraph: S2, uses: S1, on: false });
    expect(off.subgraphs[1]!.uses.size).toBe(0);
    expect(wouldLoop(off, S1, S3)).toBe(false);
  });

  it("removes a subgraph only once it holds nothing, and never the last", () => {
    expect(reduce(start, { kind: "remove", subgraph: S1 })).toBe(start);
    const d = run(
      start,
      { kind: "add" },
      { kind: "add" },
      { kind: "use", subgraph: S3, uses: S2, on: true },
      { kind: "move", type: "Invoice", to: S2 },
    );
    // It holds a type; then a rule placed by hand.
    expect(reduce(d, { kind: "remove", subgraph: S2 })).toBe(d);
    const placed = run(
      d,
      { kind: "move", type: "Invoice", to: S1 },
      { kind: "place", item: "rules", name: "invoiced", to: S2 },
    );
    expect(reduce(placed, { kind: "remove", subgraph: S2 })).toBe(placed);
    expect(reduce(placed, { kind: "remove", subgraph: "s9" as DraftId })).toBe(
      placed,
    );
    const empty = reduce(placed, {
      kind: "place",
      item: "rules",
      name: "invoiced",
      to: null,
    });
    const gone = reduce(empty, { kind: "remove", subgraph: S2 });
    expect(gone.subgraphs.map((s) => s.id)).toEqual(["s1", "s3"]);
    // No one uses what is gone.
    expect(gone.subgraphs[1]!.uses.size).toBe(0);
  });

  it("makes a fix as the action it stands for", () => {
    const two = reduce(start, { kind: "add" });
    const d = run(
      two,
      { kind: "fix", fix: { kind: "use", subgraph: S2, uses: S1 } },
      { kind: "fix", fix: { kind: "export", type: "Customer" } },
      { kind: "fix", fix: { kind: "move_type", type: "Invoice", to: S2 } },
      {
        kind: "fix",
        fix: { kind: "place", item: "constraints", name: "c", to: S2 },
      },
    );
    expect([...d.subgraphs[1]!.uses]).toEqual(["s1"]);
    expect([...d.exported]).toEqual(["Customer"]);
    expect(d.home.get("Invoice")).toBe("s2");
    expect(d.placed.constraints.get("c")).toBe("s2");
  });
});

describe("a draft's names", () => {
  it("never merge two subgraphs, whatever is typed through", () => {
    let d = run(
      startDraft(whole),
      { kind: "rename", subgraph: S1, name: "sales" },
      { kind: "describe", subgraph: S1, description: "Sales." },
      { kind: "add" },
      { kind: "describe", subgraph: S2, description: "Operations." },
      { kind: "move", type: "Invoice", to: S2 },
    );
    const homes = [...d.home];
    for (let n = 1; n <= "sales_ops".length; n++) {
      const name = "sales_ops".slice(0, n);
      d = reduce(d, { kind: "rename", subgraph: S2, name });
      // Two subgraphs, each holding what it held.
      expect(d.subgraphs.map((s) => s.id)).toEqual(["s1", "s2"]);
      expect([...d.home]).toEqual(homes);
      if (name === "sales") {
        expect(editorProblems(d)).toEqual([
          {
            kind: "name_taken",
            subgraph: "s2",
            message: "Another subgraph is already named `sales`.",
          },
        ]);
        expect(named(d)).toBeNull();
        expect(planProblems(whole, d)).toEqual([]);
        expect(landings(whole, d).rules.size).toBe(0);
      } else {
        expect(editorProblems(d)).toEqual([]);
        expect(named(d)).toBe(d);
      }
    }
    expect(Object.keys(partitionOf(d).subgraphs)).toEqual([
      "sales",
      "sales_ops",
    ]);
  });

  it("are checked by the name rule, in the engine's words", () => {
    const d = run(
      startDraft(whole),
      { kind: "rename", subgraph: S1, name: "Core" },
      { kind: "describe", subgraph: S1, description: "All of it." },
    );
    expect(editorProblems(d)).toEqual([
      {
        kind: "name_invalid",
        subgraph: "s1",
        message: subgraphs.MESSAGES.subgraph_name({ name: "Core" }),
      },
    ]);
    expect(named(d)).toBeNull();
    // A new subgraph has no name yet: that alone is asked of it.
    expect(editorProblems(reduce(d, { kind: "add" })).slice(1)).toEqual([
      {
        kind: "name_invalid",
        subgraph: "s2",
        message:
          "a subgraph has no name yet: name it with a lower-case letter, then lower-case letters, digits or `_`",
      },
    ]);
  });
});

describe("a draft's descriptions", () => {
  it("are missing or too long in the engine's words, by bytes, trimmed", () => {
    const d = run(
      startDraft(whole),
      { kind: "describe", subgraph: S1, description: "  " },
      { kind: "add" },
      { kind: "rename", subgraph: S2, name: "billing" },
      { kind: "describe", subgraph: S2, description: "é".repeat(121) },
    );
    expect(editorProblems(d)).toEqual([
      {
        kind: "description",
        subgraph: "s1",
        boundary: "subgraph_description_empty",
        message:
          "subgraph `core` has no description: say what it holds in a sentence or two",
      },
      {
        kind: "description",
        subgraph: "s2",
        boundary: "subgraph_description_too_long",
        message:
          "subgraph `billing`'s description is 242 bytes: keep it to 240",
      },
    ]);
    expect(
      editorProblems(
        reduce(d, {
          kind: "describe",
          subgraph: S2,
          description: ` ${"é".repeat(120)} `,
        }),
      ),
    ).toHaveLength(1);
  });

  it("don't hide the crossings while they are still to write", () => {
    const d = twoSubgraphs();
    expect(editorProblems(d).map((p) => [p.subgraph, p.kind])).toEqual([
      ["s1", "description"],
      ["s2", "description"],
    ]);
    const listed = planProblems(whole, d);
    expect(listed[0]).toEqual({
      boundary: "link_unbridged",
      itemId: "link.billed_to",
      message:
        "link `billed_to` joins `Invoice` (`billing`) and `Customer` (`core`), and neither subgraph uses the other: add `core` to `uses` of `billing`, or move one of the types",
      offers: [
        {
          label: "Let billing use core",
          fixes: [{ kind: "use", subgraph: "s2", uses: "s1" }],
        },
      ],
    });
    expect(listed.every((p) => !p.boundary?.startsWith("subgraph_"))).toBe(
      true,
    );
    // The engine's own check answers a missing description with pass 1
    // alone.
    const strict = subgraphs.checkPlan(whole, partitionOf(d));
    expect(
      "problems" in strict && strict.problems.map((p) => p.boundary),
    ).toEqual(["subgraph_description_empty", "subgraph_description_empty"]);
  });
});

describe("the partition a draft asks for", () => {
  it("derives each subgraph's exports from the ticks and its types' homes", () => {
    const d = run(
      cleanCut(),
      { kind: "describe", subgraph: S2, description: "  Invoices.  " },
      // Ticked, then moved: it is exported from where it lives now.
      { kind: "move", type: "Contract", to: S2 },
    );
    expect(partitionOf(d)).toEqual({
      subgraphs: {
        core: { description: "Customers.", exports: ["Customer"] },
        billing: {
          description: "Invoices.",
          uses: ["core"],
          exports: ["Contract"],
        },
      },
      homes: {
        types: { Contract: "billing", Customer: "core", Invoice: "billing" },
      },
    });
  });

  it("names a relation, rule or constraint only when placed by hand", () => {
    const d = run(
      cleanCut(),
      { kind: "place", item: "rules", name: "invoiced", to: S2 },
      { kind: "place", item: "relations", name: "co_signed", to: S1 },
    );
    expect(partitionOf(d).homes).toEqual({
      types: { Contract: "core", Customer: "core", Invoice: "billing" },
      relations: { co_signed: "core" },
      rules: { invoiced: "billing" },
    });
  });

  it("is what the engine takes, once the draft is clean", () => {
    const d = cleanCut();
    expect(editorProblems(d)).toEqual([]);
    expect(planProblems(whole, d)).toEqual([]);
    expect("ontologyToml" in subgraphs.checkPlan(whole, partitionOf(d))).toBe(
      true,
    );
    // Where Foundry puts what the draft leaves to it.
    expect(Object.fromEntries(landings(whole, d).rules)).toEqual({
      co_signers: "core",
      contract_invoices: "billing",
      invoiced: "billing",
      under_contract: "billing",
    });
    expect(Object.fromEntries(landings(whole, d).constraints)).toEqual({
      invoice_under_contract: "billing",
    });
  });
});

describe("Fix all", () => {
  it("adds the use, then the exports, and leaves the descriptions to the person", () => {
    const fixed = fixAll(whole, twoSubgraphs());
    expect(fixed.applied).toBe(3);
    expect(shape(fixed.draft)).toEqual({
      core: {
        types: ["Contract", "Customer"],
        uses: [],
        exports: ["Contract", "Customer"],
      },
      billing: { types: ["Invoice"], uses: ["core"], exports: [] },
    });
    expect(placedOf(fixed.draft)).toEqual({});
    expect(planProblems(whole, fixed.draft)).toEqual([]);
    expect(editorProblems(fixed.draft).map((p) => p.kind)).toEqual([
      "description",
      "description",
    ]);
  });

  it("moves a constraint toward the subgraph that uses the other", () => {
    // The constraint in core reads a predicate billing's rule defines, and
    // billing uses core: the constraint goes to billing.
    const d = run(
      cleanCut(),
      {
        kind: "place",
        item: "constraints",
        name: "invoice_under_contract",
        to: S1,
      },
      { kind: "place", item: "rules", name: "under_contract", to: S2 },
    );
    const listed = planProblems(whole, d);
    expect(listed.map((p) => [p.boundary, p.itemId])).toEqual([
      ["rule_reads_hidden", "constraint.invoice_under_contract"],
      ["rule_reads_private", "constraint.invoice_under_contract"],
    ]);
    // Core can't use billing, which uses it: the loop form, and its move.
    expect(listed[0]!.message).toBe(
      "constraint `invoice_under_contract` of subgraph `core` reads `billed_to`: `core` does not use `billing`: move the constraint",
    );
    expect(listed[0]!.offers.map((o) => o.label)).toEqual([
      "Move it to billing",
    ]);
    expect(listed[1]!.offers.map((o) => o.label)).toEqual([
      "Move it to billing",
      "Move the rules that define under_contract to core",
    ]);
    const fixed = fixAll(whole, d);
    expect(fixed.applied).toBe(1);
    expect(placedOf(fixed.draft)).toEqual({
      "rules.under_contract": "billing",
      "constraints.invoice_under_contract": "billing",
    });
    expect(planProblems(whole, fixed.draft)).toEqual([]);
  });

  it("moves the rule instead when the two sit the other way round", () => {
    const d = run(
      cleanCut(),
      {
        kind: "place",
        item: "constraints",
        name: "invoice_under_contract",
        to: S2,
      },
      { kind: "place", item: "rules", name: "under_contract", to: S1 },
    );
    const listed = planProblems(whole, d);
    expect(listed.map((p) => [p.boundary, p.itemId])).toEqual([
      ["rule_reads_private", "constraint.invoice_under_contract"],
    ]);
    // Billing uses core, so what core holds moves up to it first.
    expect(listed[0]!.offers).toEqual([
      {
        label: "Move the rules that define under_contract to billing",
        fixes: [
          { kind: "place", item: "rules", name: "under_contract", to: "s2" },
        ],
      },
      {
        label: "Move it to core",
        fixes: [
          {
            kind: "place",
            item: "constraints",
            name: "invoice_under_contract",
            to: "s1",
          },
        ],
      },
    ]);
    const fixed = fixAll(whole, d);
    expect(fixed.applied).toBe(1);
    expect(placedOf(fixed.draft)).toEqual({
      "rules.under_contract": "billing",
      "constraints.invoice_under_contract": "billing",
    });
    expect(planProblems(whole, fixed.draft)).toEqual([]);
  });

  it("walks two fixes that undo each other once, and stops", () => {
    // Rule `b` derives a link of `left` and defines a predicate `a`, a rule
    // of `right`, also defines: in right its fix is the move to left, and in
    // left the move back.
    const bundle = readAgentBundle({
      format: "agent_bundle",
      status: "done",
      ontology_toml: [
        'version = "draft"',
        "[types.L]",
        'description = "Left."',
        "[types.R]",
        'description = "Right."',
        "[links.beside]",
        'from = "L"',
        'to = "L"',
        'description = "One is beside the other."',
        "[rules.a]",
        'description = "Every R is marked."',
        'datalog = "marked(x) :- R(x)."',
        "[rules.b]",
        'description = "Every L is beside itself, and marked."',
        'datalog = "beside(x, x) :- L(x). marked(x) :- L(x)."',
      ].join("\n"),
      mappings_toml: 'version = "draft"\nontology = "draft"\n',
    });
    const d = run(
      startDraft(bundle),
      { kind: "rename", subgraph: S1, name: "left" },
      { kind: "describe", subgraph: S1, description: "The left." },
      { kind: "add" },
      { kind: "rename", subgraph: S2, name: "right" },
      { kind: "describe", subgraph: S2, description: "The right." },
      { kind: "move", type: "R", to: S2 },
      { kind: "use", subgraph: S2, uses: S1, on: true },
      { kind: "export", type: "L", on: true },
      { kind: "place", item: "rules", name: "a", to: S2 },
      { kind: "place", item: "rules", name: "b", to: S2 },
    );
    expect(planProblems(bundle, d).map((p) => [p.boundary, p.offers])).toEqual([
      [
        "rule_foreign_head",
        [
          {
            label: "Move it to left",
            fixes: [{ kind: "place", item: "rules", name: "b", to: "s1" }],
          },
        ],
      ],
    ]);
    const fixed = fixAll(bundle, d);
    expect(fixed.applied).toBe(1);
    expect(placedOf(fixed.draft)).toEqual({
      "rules.a": "right",
      "rules.b": "left",
    });
    // What is left names the move back, which the walk has been at.
    expect(
      planProblems(bundle, fixed.draft).map((p) => [
        p.boundary,
        p.offers.map((o) => o.label),
      ]),
    ).toEqual([["rule_shares_predicate", ["Move it to right"]]]);
    expect(fixAll(bundle, fixed.draft).applied).toBe(1);
  });

  it("ends on the refused cut of the sample, with the moves that keep a mapping whole", () => {
    const start = startDraft(sample);
    const ids = new Map<string, DraftId>([["core", S1]]);
    let d = start;
    for (const name of ["billing", "support"]) {
      d = reduce(d, { kind: "add" });
      const id = d.subgraphs.at(-1)!.id;
      ids.set(name, id);
      d = reduce(d, { kind: "rename", subgraph: id, name });
    }
    for (const [name, s] of Object.entries(ACME_REFUSED.subgraphs)) {
      const id = ids.get(name)!;
      d = run(
        d,
        { kind: "describe", subgraph: id, description: s.description },
        ...(s.uses || []).map(
          (u): Action => ({
            kind: "use",
            subgraph: id,
            uses: ids.get(u)!,
            on: true,
          }),
        ),
        ...(s.exports || []).map(
          (type): Action => ({ kind: "export", type, on: true }),
        ),
      );
    }
    for (const [type, home] of Object.entries(ACME_REFUSED.homes.types))
      d = reduce(d, { kind: "move", type, to: ids.get(home)! });
    expect(subgraphs.canonicalPartition(partitionOf(d))).toBe(
      subgraphs.canonicalPartition(ACME_REFUSED),
    );
    // The contract's six findings (3.4), each with a way out, and no other.
    const listed = planProblems(sample, d);
    expect(
      listed.map((p) => [p.boundary, p.itemId, p.offers.map((o) => o.label)]),
    ).toEqual([
      [
        "end_not_exported",
        "link.attended_by",
        ["Export Contact", "Move Contact to support"],
      ],
      [
        "end_not_exported",
        "link.on_plan",
        ["Export Plan", "Move Plan to billing"],
      ],
      [
        "end_not_exported",
        "link.requested_by",
        ["Export Contact", "Move Contact to support"],
      ],
      [
        "mapping_creates_foreign",
        "mapping.subscriptions",
        ["Move Plan to billing"],
      ],
      ["mapping_resolves_hidden", "mapping.tickets", ["Export Contact"]],
      [
        "route_spans_subgraphs",
        "extraction.customer_documents",
        ["Move Commitment to core"],
      ],
    ]);
    expect(cannotDivide(listed)).toBe(true);
    expect(CANNOT_DIVIDE).toBe(
      "Splitting cannot divide a mapping. Keep these types in one subgraph.",
    );
    const fixed = fixAll(sample, d);
    // Six fixes: the exports of Contact and Plan, Plan to billing, then
    // Commitment and Conversation to core as the route's writes are named.
    expect(fixed.applied).toBe(6);
    expect(shape(fixed.draft)).toEqual({
      core: {
        types: ["Account", "Commitment", "Contact", "Conversation"],
        uses: [],
        exports: ["Account", "Contact", "Conversation"],
      },
      billing: {
        types: ["Invoice", "MonthlyUsage", "Plan", "Subscription"],
        uses: ["core"],
        exports: ["Plan"],
      },
      support: { types: ["Ticket"], uses: ["core"], exports: [] },
    });
    // What is left has no button: the route's write into support is a link.
    expect(
      planProblems(sample, fixed.draft).map((p) => [
        p.boundary,
        p.itemId,
        p.message,
        p.offers,
      ]),
    ).toEqual([
      [
        "route_spans_subgraphs",
        "extraction.customer_documents",
        "route `customer_documents` writes into two subgraphs: it fills `Account` (`core`) and it states link `discussed` (`support`): keep what it writes in one subgraph, or draft it again as one route per subgraph",
        [],
      ],
    ]);
  });
});

describe("the cuts membership alone can't make valid", () => {
  it("offers the move for a mapping that writes into two subgraphs, when the second write is a type", () => {
    const filled = readAgentBundle({
      ...contracts,
      mappings_toml: contracts.mappings_toml.replace(
        'key = { customer_id = "customer_id" }\nmissing = "report"',
        'key = { customer_id = "customer_id" }\nprops = { currency = "currency" }\nmissing = "report"',
      ),
    });
    const spans = planProblems(filled, cleanCut()).find(
      (p) => p.boundary === "mapping_spans_subgraphs",
    );
    expect(spans).toEqual({
      boundary: "mapping_spans_subgraphs",
      itemId: "mapping.invoices",
      message:
        "mapping `invoices` writes into two subgraphs: bind.invoice fills `Invoice` (`billing`) and bind.customer fills `Customer` (`core`): keep what it writes in one subgraph, or draft it again as one mapping per subgraph",
      offers: [
        {
          label: "Move Customer to billing",
          fixes: [{ kind: "move_type", type: "Customer", to: "s2" }],
        },
      ],
    });
  });

  it("offers the move for a route too", () => {
    // Contract in a subgraph of its own: the route creates it there and
    // fills the Customer of core.
    const d = run(
      cleanCut(),
      { kind: "add" },
      { kind: "rename", subgraph: S3, name: "agreements" },
      { kind: "describe", subgraph: S3, description: "Contracts." },
      { kind: "move", type: "Contract", to: S3 },
      { kind: "use", subgraph: S3, uses: S1, on: true },
    );
    const spans = planProblems(whole, d).find(
      (p) => p.boundary === "route_spans_subgraphs",
    );
    expect(spans?.message).toBe(
      "route `contracts` writes into two subgraphs: it creates `Contract` (`agreements`) and it fills `Customer` (`core`): keep what it writes in one subgraph, or draft it again as one route per subgraph",
    );
    expect(spans?.offers.map((o) => o.label)).toEqual([
      "Move Customer to agreements",
    ]);
    expect(cannotDivide(planProblems(whole, d))).toBe(true);
    expect(cannotDivide(planProblems(whole, twoSubgraphs()))).toBe(false);
  });

  it("offers nothing when the second write states a link", () => {
    // Core uses billing, so billed_to lives in core: the invoices mapping
    // fills billing's Invoice and states a link of core.
    const d = reduce(twoSubgraphs(true), {
      kind: "use",
      subgraph: S1,
      uses: S2,
      on: true,
    });
    const spans = planProblems(whole, d).find(
      (p) => p.boundary === "mapping_spans_subgraphs",
    );
    expect(spans?.message).toBe(
      "mapping `invoices` writes into two subgraphs: bind.invoice fills `Invoice` (`billing`) and it states link `billed_to` (`core`): keep what it writes in one subgraph, or draft it again as one mapping per subgraph",
    );
    expect(spans?.offers).toEqual([]);
  });
});

describe("what relations and chains get wrong", () => {
  // Two subgraphs that don't use each other. In `x`: A, a link on it that
  // implies a relation of `y`, a relation that implies that one too, and a
  // relation chained through a link of `y`. One relation nothing names.
  const bundle = readAgentBundle({
    format: "agent_bundle",
    status: "done",
    ontology_toml: [
      'version = "draft"',
      "[types.A]",
      'description = "A."',
      "[types.B]",
      'description = "B."',
      "[links.aa]",
      'from = "A"',
      'to = "A"',
      'description = "A to A."',
      'implies = ["theirs"]',
      "[links.bb]",
      'from = "B"',
      'to = "B"',
      'description = "B to B."',
      "[relations.far]",
      'description = "Through bb."',
      'chain = [["bb"]]',
      "[relations.ours]",
      'description = "Implies theirs."',
      'implies = ["theirs"]',
      "[relations.theirs]",
      'description = "Of y."',
      "[relations.unused]",
      'description = "Named by nothing."',
    ].join("\n"),
    mappings_toml: 'version = "draft"\nontology = "draft"\n',
  });
  const d = run(
    startDraft(bundle),
    { kind: "rename", subgraph: S1, name: "x" },
    { kind: "describe", subgraph: S1, description: "X." },
    { kind: "add" },
    { kind: "rename", subgraph: S2, name: "y" },
    { kind: "describe", subgraph: S2, description: "Y." },
    { kind: "move", type: "B", to: S2 },
    { kind: "place", item: "relations", name: "far", to: S1 },
    { kind: "place", item: "relations", name: "ours", to: S1 },
    { kind: "place", item: "relations", name: "theirs", to: S2 },
  );

  it("each has the move or the use that clears it, and an unplaced one none", () => {
    expect(
      planProblems(bundle, d).map((p) => [p.boundary, p.itemId, p.offers]),
    ).toEqual([
      [
        "implies_across",
        "link.aa",
        [
          {
            label: "Move relation theirs to x",
            fixes: [
              { kind: "place", item: "relations", name: "theirs", to: "s1" },
            ],
          },
        ],
      ],
      [
        "chain_step_hidden",
        "relation.far",
        [
          {
            label: "Let x use y",
            fixes: [{ kind: "use", subgraph: "s1", uses: "s2" }],
          },
        ],
      ],
      [
        "relation_across",
        "relation.ours",
        [
          {
            label: "Move relation theirs to x",
            fixes: [
              { kind: "place", item: "relations", name: "theirs", to: "s1" },
            ],
          },
        ],
      ],
      ["plan_unplaced", "relation.unused", []],
    ]);
  });

  it("offers a chain nothing when the use would close a loop", () => {
    // y uses x, so x can't use y: the chain's sentence has no fix but its own.
    const looped = reduce(d, { kind: "use", subgraph: S2, uses: S1, on: true });
    const chain = planProblems(bundle, looped).find(
      (p) => p.boundary === "chain_step_hidden",
    );
    expect(chain?.message).toBe(
      "`far` of subgraph `x` chains through `bb`: `x` does not use `y`: drop the chain",
    );
    expect(chain?.offers).toEqual([]);
  });

  it("is walked by Fix all up to what only the person can place", () => {
    // The relation moves, x uses y for the chain, and y exports the type
    // the chain's link ends at.
    const fixed = fixAll(bundle, d);
    expect(fixed.applied).toBe(3);
    expect(placedOf(fixed.draft)).toMatchObject({ "relations.theirs": "x" });
    expect(shape(fixed.draft)).toEqual({
      x: { types: ["A"], uses: ["y"], exports: [] },
      y: { types: ["B"], uses: [], exports: ["B"] },
    });
    expect(
      planProblems(bundle, fixed.draft).map((p) => [p.boundary, p.itemId]),
    ).toEqual([["plan_unplaced", "relation.unused"]]);
  });
});

describe("the engine's findings in the editor's list", () => {
  const instant = planProblems(whole, twoSubgraphs());
  const unbridged = instant[0]!;

  it("are listed in the engine's order, without its lint, each with the fixes the page knows", () => {
    const merged = mergeFindings(
      [
        {
          code: "Lint",
          item_id: "type.Contract",
          message: "Sentences: the description should be one or two sentences.",
        },
        {
          code: "Validation",
          boundary: "route_spans_subgraphs",
          item_id: "extraction.contracts",
          message: "route `contracts` writes into two subgraphs",
        },
        {
          code: "Validation",
          boundary: "link_unbridged",
          item_id: "link.billed_to",
          message: unbridged.message,
        },
        // The same rule about another item, and a finding with no boundary.
        {
          code: "Validation",
          boundary: "link_unbridged",
          item_id: "link.other",
          message: "link `other` joins two subgraphs",
        },
        {
          code: "InvalidEdit",
          item_id: null,
          message: "a partition declares 1 to 16 subgraphs",
        },
      ],
      instant,
    );
    expect(merged).toEqual([
      {
        boundary: "route_spans_subgraphs",
        itemId: "extraction.contracts",
        message: "route `contracts` writes into two subgraphs",
        offers: [],
      },
      unbridged,
      {
        boundary: "link_unbridged",
        itemId: "link.other",
        message: "link `other` joins two subgraphs",
        offers: [],
      },
      {
        boundary: null,
        itemId: null,
        message: "a partition declares 1 to 16 subgraphs",
        offers: [],
      },
    ]);
  });

  it("keep a fix when the engine words the same problem otherwise", () =>
    expect(
      mergeFindings(
        [
          {
            code: "Validation",
            boundary: "link_unbridged",
            item_id: "link.billed_to",
            message: "the engine's own words",
          },
        ],
        instant,
      ),
    ).toEqual([{ ...unbridged, message: "the engine's own words" }]));

  it("are none for a clean check that carries only lint", () =>
    expect(
      mergeFindings(
        [{ code: "Lint", item_id: "type.Contract", message: "Sentences." }],
        [],
      ),
    ).toEqual([]));
});

describe("Create", () => {
  const plan = partitionOf(cleanCut());
  const snapshot = subgraphs.canonicalPartition(plan);
  const clean: wfe.OntologyGeneration = {
    id: "gen_1",
    status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    revision: {
      parentVersionId: "ver_1",
      dryRun: true,
      split: true,
      resultJson:
        '{"status":"revised","findings":[],"cards":[],"rules":{"count":6,"evaluated":5}}',
    },
  };
  const at = { id: "gen_1", snapshot };

  it("is enabled by a clean check of this very partition, unevaluated rules and all", () =>
    expect(canCreateSplit(clean, at, plan)).toBe(true));

  it.each([
    ["nothing was checked", undefined, at, plan],
    ["no run", clean, null, plan],
    ["the draft has no partition", clean, at, null],
    ["it is another run's generation", { ...clean, id: "gen_2" }, at, plan],
    [
      "the draft changed since",
      clean,
      at,
      { ...plan, subgraphs: { ...plan.subgraphs, core: { description: "x" } } },
    ],
    [
      "it was not a dry run",
      { ...clean, revision: { ...clean.revision, dryRun: false } },
      at,
      plan,
    ],
    [
      "it checked edits, not a split",
      { ...clean, revision: { ...clean.revision, split: false } },
      at,
      plan,
    ],
    [
      "it failed",
      { ...clean, status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
      at,
      plan,
    ],
    [
      "it is still running",
      { ...clean, status: "ONTOLOGY_GENERATION_STATUS_RUNNING" },
      at,
      plan,
    ],
    [
      "it already made a version",
      { ...clean, resultVersionId: "ver_2" },
      at,
      plan,
    ],
    [
      "the engine refused",
      {
        ...clean,
        revision: {
          ...clean.revision,
          resultJson: '{"status":"refused","findings":[],"cards":[]}',
        },
      },
      at,
      plan,
    ],
    [
      "its result can't be read",
      { ...clean, revision: { ...clean.revision, resultJson: "{" } },
      at,
      plan,
    ],
  ] as const)("is not when %s", (_, g, run, partition) =>
    expect(
      canCreateSplit(
        g as wfe.OntologyGeneration | undefined,
        run,
        partition as wfe.OntologyPartition | null,
      ),
    ).toBe(false),
  );
});

describe("a split's flag", () => {
  it("lets only an owner or admin stage one, on a version that can be split now", () => {
    expect(canStage({ splitAvailable: true }, true)).toBe(true);
    expect(canStage({ splitAvailable: true }, false)).toBe(false);
    expect(canStage({ splitAvailable: false }, true)).toBe(false);
    expect(canStage({}, true)).toBe(false);
  });

  it("is read from the refusal's reason, never its words", () => {
    const off = new ApiError(
      "splitting an ontology into subgraphs is off in this deployment",
      400,
      9,
      [{ reason: "FOUNDRY_SUBGRAPH_SPLIT_OFF" }],
    );
    expect(isSplitOff(off)).toBe(true);
    expect(isSplitOff(new ApiError(off.message, 400, 9))).toBe(false);
    expect(
      isSplitOff(
        new ApiError(off.message, 400, 9, [
          null,
          { reason: "FOUNDRY_PRO_REQUIRED" },
        ]),
      ),
    ).toBe(false);
    expect(isSplitOff(new Error(off.message))).toBe(false);
  });
});

describe("a draft kept in the tab", () => {
  // Two subgraphs, a use, an export, a rule and a relation placed by hand.
  const staged = run(
    startDraft(whole),
    { kind: "add" },
    { kind: "rename", subgraph: S2, name: "billing" },
    { kind: "describe", subgraph: S2, description: 'Invoices, "as billed".' },
    { kind: "move", type: "Invoice", to: S2 },
    { kind: "use", subgraph: S2, uses: S1, on: true },
    { kind: "export", type: "Customer", on: true },
    { kind: "place", item: "rules", name: "invoiced", to: S2 },
    { kind: "place", item: "relations", name: "co_signed", to: S1 },
  );
  const stored = (change: (raw: any) => void) => {
    const raw = JSON.parse(storeDraft(staged));
    change(raw);
    return parsePlanDraft(JSON.stringify(raw), whole);
  };

  it("is kept by workspace and version", () => {
    expect(draftStorageKey("ws_1", "ver_3")).toBe(
      "foundry.ontology.split.v1:ws_1:ver_3",
    );
  });

  it("reads back as it was stored", () => {
    for (const draft of [staged, startDraft(whole), startDraft(split)]) {
      const bundle =
        draft === staged || draft.subgraphs.length === 1 ? whole : split;
      const back = parsePlanDraft(storeDraft(draft), bundle);
      expect(back).toEqual(draft);
      expect(isStaged(back!, bundle)).toBe(isStaged(draft, bundle));
    }
    // What it reads is a draft like any other: the next action applies.
    const back = parsePlanDraft(storeDraft(staged), whole)!;
    expect(shape(run(back, { kind: "add" }))).toHaveProperty("billing");
    expect(run(back, { kind: "add" }).subgraphs.at(-1)!.id).toBe("s3");
    expect(named(back)).not.toBeNull();
  });

  it("keeps a name still being typed, whatever it is", () => {
    const typing = run(staged, {
      kind: "rename",
      subgraph: S2,
      name: "Not a name yet!",
    });
    expect(parsePlanDraft(storeDraft(typing), whole)).toEqual(typing);
  });

  it("reads anything that isn't a draft as none", () => {
    for (const raw of [
      null,
      "",
      "not json",
      "null",
      "[]",
      "3",
      '"s1"',
      "{}",
      '{"subgraphs":[]}',
      '{"subgraphs":"s1"}',
      '{"subgraphs":[{"id":"s1"}]}',
    ])
      expect(parsePlanDraft(raw, whole)).toBeNull();
    expect(stored(() => {})).toEqual(staged);
  });

  it("reads a draft of another version as none: a type it lacks, or one with no home", () => {
    // Naming a type the version lacks.
    expect(stored((d) => d.home.push(["Account", "s1"]))).toBeNull();
    expect(stored((d) => (d.home[0][0] = "Account"))).toBeNull();
    expect(stored((d) => d.exported.push("Account"))).toBeNull();
    // Leaving a type of the version without a home.
    expect(stored((d) => d.home.pop())).toBeNull();
    // A type homed twice.
    expect(stored((d) => d.home.push([...d.home[0]]))).toBeNull();
    // A rule, constraint or relation the version lacks.
    expect(
      stored((d) => d.placed.rules.push(["renewal_due", "s1"])),
    ).toBeNull();
    expect(
      stored((d) => d.placed.constraints.push(["co_signed", "s1"])),
    ).toBeNull();
    // The sample's own draft is no draft of the contracts version.
    expect(parsePlanDraft(storeDraft(startDraft(sample)), whole)).toBeNull();
  });

  it("reads a dangling id as none: a home, a use or a placement no subgraph has", () => {
    expect(stored((d) => (d.home[0][1] = "s9"))).toBeNull();
    expect(stored((d) => d.subgraphs[1].uses.push("s9"))).toBeNull();
    expect(stored((d) => (d.placed.rules[0][1] = "s9"))).toBeNull();
    expect(stored((d) => (d.placed.relations[0][1] = "s9"))).toBeNull();
    // The subgraph they named is gone.
    expect(stored((d) => d.subgraphs.pop())).toBeNull();
  });

  it("reads what reduce would never leave as none", () => {
    // Two subgraphs under one id, or an id that isn't one.
    expect(stored((d) => (d.subgraphs[1].id = "s1"))).toBeNull();
    expect(stored((d) => (d.subgraphs[0].id = "__proto__"))).toBeNull();
    expect(stored((d) => (d.subgraphs[0].id = "s0"))).toBeNull();
    // A use of itself, and a loop.
    expect(stored((d) => d.subgraphs[0].uses.push("s1"))).toBeNull();
    expect(stored((d) => d.subgraphs[0].uses.push("s2"))).toBeNull();
    // More than 16 subgraphs.
    expect(
      stored((d) => {
        for (let i = 3; i <= 17; i++)
          d.subgraphs.push({
            id: `s${i}`,
            name: "",
            description: "",
            uses: [],
          });
      }),
    ).toBeNull();
    // Fields of the wrong kind.
    expect(stored((d) => (d.subgraphs[0].name = 3))).toBeNull();
    expect(stored((d) => (d.subgraphs[0].description = null))).toBeNull();
    expect(stored((d) => (d.subgraphs[0].uses = "s2"))).toBeNull();
    expect(stored((d) => (d.subgraphs[1].uses = [1]))).toBeNull();
    expect(stored((d) => (d.home = { Invoice: "s2" }))).toBeNull();
    expect(stored((d) => (d.home[0] = ["Invoice"]))).toBeNull();
    expect(stored((d) => (d.exported = "Customer"))).toBeNull();
    expect(stored((d) => (d.exported = [3]))).toBeNull();
    expect(stored((d) => delete d.placed)).toBeNull();
    expect(stored((d) => delete d.placed.constraints)).toBeNull();
  });

  it("reads nothing for a version whose ontology doesn't parse", () => {
    const broken = readAgentBundle({
      ...contracts,
      ontology_toml: "[types.A",
    });
    expect(parsePlanDraft(storeDraft(staged), broken)).toBeNull();
  });
});

describe("what a set-current did with the current load", () => {
  it.each([
    [
      "moved",
      { loadId: "L", fromVersionId: "V1", moved: {} },
      { kind: "moved", loadId: "L" },
    ],
    [
      "kept, to be loaded",
      {
        loadId: "L",
        fromVersionId: "V1",
        kept: {
          reason: "FOUNDRY_LOAD_KEPT_REASON_NEEDS_LOAD",
          message: "the current load is running: load version 2",
        },
      },
      {
        kind: "kept",
        reason: "needs_load",
        message: "the current load is running: load version 2",
      },
    ],
    [
      "kept, busy",
      {
        loadId: "L",
        kept: { reason: "FOUNDRY_LOAD_KEPT_REASON_BUSY", message: "moving" },
      },
      { kind: "kept", reason: "busy", message: "moving" },
    ],
    [
      "kept for a reason this page doesn't know",
      { loadId: "L", kept: { reason: "FOUNDRY_LOAD_KEPT_REASON_LATER" } },
      { kind: "kept", reason: "needs_load", message: "" },
    ],
    [
      "kept and moved at once: kept",
      { loadId: "L", moved: {}, kept: {} },
      { kind: "kept", reason: "needs_load", message: "" },
    ],
    ["nothing", null, { kind: "none" }],
    ["nothing at all", undefined, { kind: "none" }],
    ["neither outcome", { loadId: "L" }, { kind: "none" }],
    ["no load", { moved: {} }, { kind: "none" }],
    ["a load that is no id", { loadId: 4, moved: {} }, { kind: "none" }],
    [
      "an outcome that is no object",
      { loadId: "L", moved: true },
      { kind: "none" },
    ],
    ["a string", "moved", { kind: "none" }],
  ])("reads %s", (_, raw, read) => expect(readLoadMove(raw)).toEqual(read));
});

describe("the toast after a set-current", () => {
  it("is the words it always had when the WFE says nothing of the load", () =>
    expect(madeCurrentText(4, readLoadMove(null))).toBe(
      "Version 4 is now current.",
    ));

  it("says the version was applied to the load, or the WFE's reason it was kept", () => {
    expect(madeCurrentText(4, { kind: "moved", loadId: "L" })).toBe(
      "Version 4 is now current. Applied to the current load.",
    );
    expect(
      madeCurrentText(5, {
        kind: "kept",
        reason: "needs_load",
        message:
          "the current load is version 4, which differs from version 5 in more than its subgraphs: load version 5",
      }),
    ).toBe(
      "Version 5 is now current. The current load is version 4, which differs from version 5 in more than its subgraphs: load version 5.",
    );
    expect(
      madeCurrentText(5, { kind: "kept", reason: "busy", message: "" }),
    ).toBe("Version 5 is now current.");
  });
});

describe("a current split version whose load is read elsewhere", () => {
  const V = { id: "ver_2", isCurrent: true };
  const by = (revision?: wfe.OntologyRevision): wfe.OntologyGeneration => ({
    id: "gen_2",
    revision,
  });
  const split = by({ parentVersionId: "ver_1", dryRun: false, split: true });

  it("is applied to the load when it is a split of the very version the load reads", () =>
    expect(applyOffer(V, split, { versionId: "ver_1" })).toBe("apply"));

  it.each([
    ["a re-cut two steps from the load's version", split, "ver_0"],
    [
      "an edit of a split",
      by({ parentVersionId: "ver_1", dryRun: false, split: false }),
      "ver_1",
    ],
    ["a generated version", by(), "ver_1"],
    [
      "a dry run",
      by({ parentVersionId: "ver_1", dryRun: true, split: true }),
      "ver_1",
    ],
    ["a version whose generation isn't read yet", undefined, "ver_1"],
  ])("is loaded when it is %s", (_, generation, at) =>
    expect(applyOffer(V, generation, { versionId: at })).toBe("load"),
  );

  it.each([
    [
      "the version isn't current",
      { ...V, isCurrent: false },
      { versionId: "ver_1" },
    ],
    ["the load is read at it", V, { versionId: "ver_2" }],
    ["there is no load", V, null],
    ["the load doesn't say its version", V, {}],
  ])("has nothing to offer when %s", (_, version, currentLoad) =>
    expect(applyOffer(version, split, currentLoad)).toBe("none"),
  );
});

describe("what creates a type", () => {
  it("is the tables whose mappings create it, then the routes that may", () => {
    const sources = typeSources(whole);
    expect(sources.get("Customer")).toEqual([
      {
        key: "table:src_d15a4b332975dac0:",
        kind: "table",
        ref: {
          kind: "agent",
          sourceId: "src_d15a4b332975dac0",
          object: undefined,
        },
      },
    ]);
    expect(sources.get("Contract")).toEqual([
      { key: "route:contracts", kind: "route", route: "contracts" },
    ]);
    expect(sources.get("Invoice")?.map((s) => s.key)).toEqual([
      "table:src_07e1ecea14a36bd9:",
    ]);
  });
});
