import { describe, expect, it } from "vitest";
import type * as wfe from "@/shared/wfe";
import {
  adviceRequest,
  adviceText,
  generateModes,
  MODE_WORDS,
  modeChoices,
  modeOf,
  planSourceOptions,
  proposalState,
  REDRAFT_DECISIONS,
  REDRAFT_LIMIT,
  redraftedAfter,
  redraftReads,
  stoppedText,
  subgraphFormProblems,
  subgraphPlanDraft,
  withNamed,
  type SubgraphForm,
} from "@/web/areas/ontology/plan-forms";
import {
  finishedBase,
  versionFinished,
} from "@/web/areas/ontology/finished-base";
import type { BaseSubgraph } from "@/web/areas/ontology/plan-model";
import type * as subgraphs from "@/web/areas/ontology/subgraphs";

// What Generate, the wizard and a planning generation's page decide before
// a subgraph plan exists (src/web/areas/ontology/plan-forms.ts).

const version = (
  id: string,
  n: number | undefined,
  split = false,
): wfe.OntologyVersion => ({
  id,
  ...(n === undefined ? {} : { version: n }),
  subgraphs: split ? [{ name: "core" }] : [],
});

describe("Generate's modes", () => {
  const over = (v: wfe.OntologyVersion | null) => ({ version: v, stopped: [] });

  it("offers nothing while the deployment doesn't plan or the versions are read", () => {
    expect(generateModes(false, over(null))).toEqual({ kind: "off" });
    expect(generateModes(undefined, over(null))).toEqual({ kind: "off" });
    expect(generateModes(true, undefined)).toEqual({ kind: "loading" });
    // No finished version yet: a plan starts from the sources.
    expect(generateModes(true, over(null))).toEqual({ kind: "first" });
    expect(modeChoices({ kind: "off" })).toEqual([]);
    expect(modeChoices({ kind: "loading" })).toEqual([]);
  });

  it("follows whether the newest finished version is split", () => {
    expect(generateModes(true, over(version("a", 1, true)))).toEqual({
      kind: "split",
      versionId: "a",
    });
    expect(generateModes(true, over(version("a", 1)))).toEqual({
      kind: "unsplit",
      versionId: "a",
    });
    expect(generateModes(true, over({ id: "x", version: 1 }))).toEqual({
      kind: "unsplit",
      versionId: "x",
    });
  });

  it("lists One draft first, Plan subgraphs disabled over an unsplit version", () => {
    expect(modeChoices({ kind: "first" })).toEqual([
      { mode: "draft", disabled: false },
      { mode: "plan", disabled: false },
    ]);
    expect(modeChoices({ kind: "unsplit", versionId: "v" })).toEqual([
      { mode: "draft", disabled: false },
      { mode: "plan", disabled: true },
    ]);
    expect(
      modeChoices({ kind: "split", versionId: "v" }).map(
        (c) => MODE_WORDS[c.mode],
      ),
    ).toEqual(["One draft", "Add a subgraph", "Redraft a subgraph"]);
  });

  it("shows the mode asked for only while it can be chosen, else One draft", () => {
    const split = { kind: "split", versionId: "v" } as const;
    expect(modeOf("redraft", split)).toBe("redraft");
    expect(modeOf("plan", split)).toBe("draft");
    expect(modeOf("plan", { kind: "first" })).toBe("plan");
    expect(modeOf("plan", { kind: "unsplit", versionId: "v" })).toBe("draft");
    expect(modeOf(null, { kind: "first" })).toBe("draft");
    expect(modeOf("anything", { kind: "off" })).toBe("draft");
  });
});

const csv = (
  id: string,
  setId: string,
  read: wfe.FoundryDocument["read"],
  extra: Partial<wfe.FoundryDocument> = {},
): wfe.FoundryDocument => ({
  id,
  setId,
  name: `${id}.csv`,
  mediaType: "text/csv",
  status: "uploaded",
  read,
  ...extra,
});
const READY = (rows?: string) => ({
  state: "FOUNDRY_FILE_READ_STATE_READY" as const,
  ...(rows === undefined ? {} : { rows }),
});

describe("the sources a plan can name", () => {
  const facts = {
    connectors: [
      {
        id: "shop",
        kind: "postgres",
        name: "Shop",
        tables: [
          { name: "public.orders", rowCount: "1200" },
          { name: "public.refunds", rowCount: "1" },
          { name: "public.empty" },
          { name: "public.blank", rowCount: "" },
          { name: "" },
        ],
      },
      { id: "anon", kind: "stripe", tables: [{ name: "charges" }] },
      { id: "bare", tables: [{ name: "t" }] },
      { id: "none", kind: "github" },
      {
        id: "app",
        kind: "events",
        name: "App",
        tables: [{ name: "events", rowCount: "3" }],
        config: { events: { textField: "body" } },
      },
      {
        id: "quiet",
        kind: "events",
        name: "Quiet",
        tables: [{ name: "events", rowCount: "0" }],
        config: { events: { textField: "body" } },
      },
      { id: "fresh", kind: "events", name: "Fresh" },
    ] as wfe.Connector[],
    sets: [
      { id: "g", name: "General", documents: 3 },
      { id: "e", documents: 1 },
      // A set the WFE sent without its count holds none.
      { id: "uncounted", name: "Uncounted" },
      {
        id: "pieces",
        name: "App / Pieces",
        documents: 2,
        connector: {
          connectorId: "app",
          stream: "pieces",
          connectorKind: "events",
        },
      },
      {
        id: "quiet-pieces",
        name: "Quiet / Pieces",
        documents: 0,
        connector: {
          connectorId: "quiet",
          stream: "pieces",
          connectorKind: "events",
        },
      },
    ] as wfe.FoundryDocumentSet[],
    documents: [
      csv("one", "g", READY("1")),
      csv("many", "g", READY("40")),
      csv("unknown", "g", READY()),
      // A file the WFE sent without a name reads as its id.
      csv("nameless", "g", READY("2"), { name: "" }),
      csv("reading", "g", { state: "FOUNDRY_FILE_READ_STATE_READING" }),
      csv("pending", "g", READY("2"), { status: "pending_upload" }),
      csv("piece", "pieces", READY("2")),
      {
        id: "notes",
        setId: "g",
        name: "notes.md",
        mediaType: "text/markdown",
        status: "uploaded",
      },
      csv("other", "elsewhere", READY("2")),
    ] as wfe.FoundryDocument[],
  };

  it("lists tables by connection, API sources by mode, read table files by set, then sets", () => {
    expect(
      planSourceOptions(facts).map((o) => [o.label, o.group, o.detail ?? null]),
    ).toEqual([
      ["public.orders", "Shop", "1,200 rows"],
      ["public.refunds", "Shop", "1 row"],
      ["public.empty", "Shop", null],
      ["public.blank", "Shop", null],
      ["charges", "stripe", null],
      ["t", "bare", null],
      ["App as records", "API sources", "3 records"],
      ["App as documents", "API sources", "2 documents"],
      ["one.csv", "Files in General", "1 row"],
      ["many.csv", "Files in General", "40 rows"],
      ["unknown.csv", "Files in General", null],
      ["nameless", "Files in General", "2 rows"],
      ["General", "Document sets", "3 documents"],
      ["e", "Document sets", "1 document"],
      ["Uncounted", "Document sets", "0 documents"],
    ]);
  });

  it("keys each by its reference, as a plan names it", () => {
    const options = planSourceOptions(facts);
    expect(options[0]!.ref).toEqual({
      table: { connectorId: "shop", table: "public.orders" },
    });
    expect(options.find((o) => o.label === "App as documents")!.ref).toEqual({
      eventSource: {
        connectorId: "app",
        mode: "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION",
      },
    });
    expect(new Set(options.map((o) => o.key)).size).toBe(options.length);
    expect(
      planSourceOptions({ connectors: [], sets: [], documents: [] }),
    ).toEqual([]);
  });

  it("keeps a named source the workspace no longer offers, once, so it can be taken out", () => {
    const options = planSourceOptions(facts);
    const rows = withNamed(options, [
      { table: { connectorId: "shop", table: "public.orders" } },
      { table: { connectorId: "shop", table: "public.gone" } },
      { table: { connectorId: "shop", table: "public.gone" } },
      { file: "deleted" },
      { set: "old" },
      {
        eventSource: {
          connectorId: "removed",
          mode: "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED",
        },
      },
      // A table without a name reads as its key.
      { table: { connectorId: "shop", table: "" } },
      // Holds no source, or two: dropped.
      {} as wfe.PlanSourceRef,
      { file: "a", set: "b" } as unknown as wfe.PlanSourceRef,
    ]);
    expect(rows.slice(0, options.length)).toEqual(options);
    expect(
      rows.slice(options.length).map((o) => [o.label, o.group, o.gone]),
    ).toEqual([
      ["public.gone", "No longer available", true],
      ["deleted", "No longer available", true],
      ["old", "No longer available", true],
      ["removed", "No longer available", true],
      ["table:shop\u0000", "No longer available", true],
    ]);
  });
});

// A split version: core, billing using core, support using billing.
const BASE: BaseSubgraph[] = [
  {
    name: "core",
    description: "Customers.",
    uses: [],
    sources: [{ set: "g" }],
  },
  {
    name: "billing",
    description: "Invoices.",
    uses: ["core"],
    sources: [{ set: "g" }],
  },
  {
    name: "support",
    description: "Tickets.",
    uses: ["billing"],
    sources: [{ set: "g" }],
  },
];
const ORDERS: wfe.PlanSourceRef = {
  table: { connectorId: "shop", table: "public.orders" },
};
const add = (over: Partial<Extract<SubgraphForm, { kind: "add" }>> = {}) =>
  ({
    kind: "add",
    name: "sales",
    description: "Orders.",
    uses: ["core"],
    goal: "",
    sources: [ORDERS],
    ...over,
  }) satisfies SubgraphForm;
const redraft = (
  over: Partial<Extract<SubgraphForm, { kind: "redraft" }>> = {},
) =>
  ({
    kind: "redraft",
    subgraph: "billing",
    includeDependents: false,
    goal: "",
    sources: [ORDERS],
    ...over,
  }) satisfies SubgraphForm;

describe("Add and Redraft's plans", () => {
  it("makes a new subgraph's entry, trimmed, with the goal only when there is one", () => {
    expect(
      subgraphPlanDraft(
        add({ name: " sales ", description: " Orders. ", goal: "  Sales. " }),
        BASE,
      ),
    ).toEqual({
      goal: "Sales.",
      entries: [
        {
          name: "sales",
          description: "Orders.",
          uses: ["core"],
          sources: [ORDERS],
          mode: "draft",
        },
      ],
    });
    expect(subgraphPlanDraft(add({ goal: "   " }), BASE).goal).toBeUndefined();
  });

  it("redrafts a subgraph with its description and uses as the version has them", () => {
    expect(subgraphPlanDraft(redraft({ goal: "Add refunds." }), BASE)).toEqual({
      goal: "Add refunds.",
      entries: [
        {
          name: "billing",
          description: "Invoices.",
          uses: ["core"],
          sources: [ORDERS],
          mode: "redraft",
        },
      ],
    });
    expect(
      subgraphPlanDraft(redraft({ includeDependents: true }), BASE)
        .includeDependents,
    ).toBe(true);
    // One the version lacks keeps nothing.
    expect(
      subgraphPlanDraft(redraft({ subgraph: "gone" }), BASE).entries[0],
    ).toMatchObject({ description: "", uses: [] });
  });

  it("finds nothing wrong with a sound Add or Redraft", () => {
    expect(subgraphFormProblems(add(), BASE)).toEqual([]);
    expect(subgraphFormProblems(redraft(), BASE)).toEqual([]);
    expect(
      subgraphFormProblems(redraft({ includeDependents: true }), BASE),
    ).toEqual([]);
  });

  it("says what the WFE would refuse, beside what it is about", () => {
    const fields = (form: SubgraphForm, base = BASE) =>
      subgraphFormProblems(form, base).map((p) => [p.field, p.message]);
    expect(fields(add({ sources: [] }))).toEqual([
      ["sources", expect.any(String)],
    ]);
    expect(fields(add({ name: "core" }))[0]![0]).toBe("name");
    expect(fields(add({ uses: ["nowhere"] }))[0]).toEqual([
      "uses",
      expect.stringContaining("nowhere"),
    ]);
    expect(fields(add({ description: "  " }))).toEqual([
      ["description", "Say what sales holds."],
    ]);
    expect(fields(add({ name: " ", description: "" })).at(-1)).toEqual([
      "description",
      "Say what the subgraph holds.",
    ]);
    expect(fields(redraft({ subgraph: "gone" }))[0]![0]).toBe("name");
    // A gone subgraph has no description to keep: its name says why.
    expect(
      fields(redraft({ subgraph: "gone" })).map(([field]) => field),
    ).not.toContain("description");
    // Over a version that isn't split: the plan is refused, not a field.
    expect(
      subgraphFormProblems(add(), []).map((p) => [p.entry, p.field]),
    ).toContainEqual([null, "plan"]);
  });

  it("lists the subgraphs a redraft redrafts after it, in drafting order", () => {
    expect(redraftedAfter("core", BASE)).toEqual(["billing", "support"]);
    expect(redraftedAfter("billing", BASE)).toEqual(["support"]);
    expect(redraftedAfter("support", BASE)).toEqual([]);
  });

  it("says what other subgraphs read of a subgraph", () => {
    const layout = {
      kind: "split",
      subgraphs: [
        {
          name: "core",
          description: "",
          uses: [],
          exports: ["Customer", "Contract"],
        },
        { name: "billing", description: "", uses: ["core"], exports: [] },
        {
          name: "support",
          description: "",
          uses: ["core", "billing"],
          exports: [],
        },
      ],
      homes: {} as subgraphs.Homes,
      bridges: [],
      problems: [],
    } satisfies subgraphs.Layout;
    expect(redraftReads(layout, "core")).toBe(
      "billing and support read Contract and Customer of core.",
    );
    expect(redraftReads(layout, "billing")).toBe(
      "support reads nothing it exports of billing.",
    );
    expect(redraftReads(layout, "support")).toBe(
      "No other subgraph reads support.",
    );
    expect(redraftReads({ kind: "whole" }, "core")).toBe(
      "No other subgraph reads core.",
    );
    expect(REDRAFT_LIMIT).toContain("One draft on the whole ontology");
    expect(REDRAFT_DECISIONS).toContain("made current");
  });
});

describe("the advice on planning", () => {
  it("is asked only with a goal and sources, connectors none when none are named", () => {
    expect(adviceRequest(" Sales. ", { connectorIds: ["c"] })).toEqual({
      goal: "Sales.",
      connectorIds: ["c"],
      documentSetIds: [],
      eventSources: [],
    });
    const pick = {
      connectorId: "app",
      mode: "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED",
    } as const;
    expect(
      adviceRequest("Sales.", {
        documentSetIds: ["g"],
        eventSources: [pick],
      }),
    ).toEqual({
      goal: "Sales.",
      connectorIds: [],
      documentSetIds: ["g"],
      eventSources: [pick],
    });
    expect(adviceRequest("", { connectorIds: ["c"] })).toBeNull();
    expect(adviceRequest("Sales.", null)).toBeNull();
  });

  it("is said only when it suggests planning, with a reason", () => {
    expect(
      adviceText({
        suggest: "ONTOLOGY_PLAN_SUGGESTION_PLAN",
        reason: " The goal spans sales, support and staffing.! ",
      }),
    ).toBe(
      "The goal spans sales, support and staffing. Planning subgraphs first drafts each part on its own.",
    );
    expect(
      adviceText({ suggest: "ONTOLOGY_PLAN_SUGGESTION_PLAN", reason: " " }),
    ).toBeNull();
    expect(
      adviceText({ suggest: "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT", reason: "" }),
    ).toBeNull();
    expect(adviceText(undefined)).toBeNull();
  });
});

describe("a planning generation's page", () => {
  const g = (
    status: wfe.OntologyGenerationStatus,
    propose: wfe.OntologyGenerationPropose | null,
    error = "",
  ) => ({ status, propose, error });

  it("is no planning generation's without `propose`", () => {
    expect(
      proposalState(g("ONTOLOGY_GENERATION_STATUS_RUNNING", null)),
    ).toBeNull();
  });

  it("goes to the plan once stored, whatever the status says", () => {
    expect(
      proposalState(
        g("ONTOLOGY_GENERATION_STATUS_SUCCEEDED", {
          kind: "draft",
          proposedPlanId: "p",
        }),
      ),
    ).toEqual({ kind: "plan", planId: "p" });
  });

  it("waits while live, and says why it ended without a plan", () => {
    const draft = { kind: "draft" as const, proposedPlanId: "" };
    for (const status of [
      "ONTOLOGY_GENERATION_STATUS_QUEUED",
      "ONTOLOGY_GENERATION_STATUS_RUNNING",
      "ONTOLOGY_GENERATION_STATUS_UNSPECIFIED",
    ] as const)
      expect(proposalState(g(status, draft))).toEqual({ kind: "live" });
    expect(
      proposalState(g("ONTOLOGY_GENERATION_STATUS_SUCCEEDED", draft)),
    ).toEqual({ kind: "failed", error: "The agent stored no plan." });
    expect(
      proposalState(g("ONTOLOGY_GENERATION_STATUS_FAILED", draft, "refused")),
    ).toEqual({ kind: "failed", error: "refused" });
    expect(
      proposalState(
        g("ONTOLOGY_GENERATION_STATUS_FAILED", draft),
        "the model gave up",
      ),
    ).toEqual({ kind: "failed", error: "the model gave up" });
    expect(
      proposalState(g("ONTOLOGY_GENERATION_STATUS_FAILED", draft)),
    ).toEqual({
      kind: "failed",
      error: "The agent stopped without saying why.",
    });
    expect(
      proposalState(g("ONTOLOGY_GENERATION_STATUS_CANCELLED", draft)),
    ).toEqual({ kind: "cancelled" });
  });

  it("goes to the split editor of a split proposal's version", () => {
    expect(
      proposalState(
        g("ONTOLOGY_GENERATION_STATUS_RUNNING", {
          kind: "split",
          versionId: "v",
        }),
      ),
    ).toEqual({ kind: "split", versionId: "v" });
    expect(
      proposalState(g("ONTOLOGY_GENERATION_STATUS_RUNNING", { kind: "split" })),
    ).toEqual({ kind: "failed", error: "This proposal names no version." });
  });
});

describe("the version a plan builds on", () => {
  const draft = (
    id: string,
    n: number | undefined,
    status?: string,
  ): wfe.OntologyVersion => ({
    ...version(id, n),
    format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
    ...(status ? { definition: { status } } : {}),
  });
  // Lists leave definitions out: what each reads as, alone.
  const base = async (...versions: wfe.OntologyVersion[]) => {
    const read: string[] = [];
    const found = await finishedBase(
      versions.map(({ definition: _, ...listed }) => listed),
      async (id) => {
        read.push(id);
        return versions.find((v) => v.id === id)!;
      },
    );
    return {
      version: found.version?.id ?? null,
      stopped: found.stopped.map((v) => v.id),
      read,
    };
  };

  it("counts a hand-written version as finished, and a draft once it ended done", () => {
    expect(versionFinished(version("a", 1))).toBe(true);
    expect(versionFinished(draft("a", 1, "done"))).toBe(true);
    expect(versionFinished(draft("a", 1, "budget_exhausted"))).toBe(false);
    expect(versionFinished(draft("a", 1))).toBe(false);
  });

  it("is the newest by number, read alone, whatever order they are listed in", async () => {
    expect(
      await base(
        draft("a", 2, "done"),
        draft("c", 5, "done"),
        draft("b", 3, "done"),
      ),
    ).toEqual({ version: "c", stopped: [], read: ["c"] });
    // A version without a number counts as 0.
    expect(
      (await base(draft("a", undefined, "done"), draft("b", 1, "done")))
        .version,
    ).toBe("b");
    expect(await base()).toEqual({ version: null, stopped: [], read: [] });
  });

  it("passes over newer drafts that stopped early, and is none when every one did", async () => {
    expect(
      await base(
        draft("d", 4, "budget_exhausted"),
        draft("c", 3, "budget_exhausted"),
        draft("b", 2, "done"),
        draft("a", 1, "done"),
      ),
    ).toEqual({ version: "b", stopped: ["d", "c"], read: ["d", "c", "b"] });
    expect(await base(draft("a", 1, "budget_exhausted"))).toEqual({
      version: null,
      stopped: ["a"],
      read: ["a"],
    });
  });

  it("says which versions a plan passes over, and what it builds on", () => {
    expect(stoppedText({ version: version("a", 1), stopped: [] })).toBe(
      undefined,
    );
    expect(
      stoppedText({
        version: version("a", 2),
        stopped: [version("c", 4), version("b", 3)],
      }),
    ).toBe(
      "Versions 3 and 4 stopped before they finished, so this builds on version 2, the newest finished one.",
    );
    expect(stoppedText({ version: null, stopped: [version("a", 1)] })).toBe(
      "Version 1 stopped before it finished, so a plan starts from your sources, as a first draft does.",
    );
  });
});
