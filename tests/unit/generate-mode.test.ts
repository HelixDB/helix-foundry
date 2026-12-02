import { describe, expect, it } from "vitest";
import type { OntologyVersion } from "@/shared/wfe";
import {
  baseChoices,
  baseRefusal,
  droppedSources,
  droppedText,
  generationMode,
  modeRequest,
  modeText,
  readAgentBundle,
  startingMode,
  type BaseChoice,
} from "@/web/areas/ontology/model";
import { ontologyPaths } from "@/web/areas/ontology/paths";
import contractsBundle from "../../mock/fixtures/agent-bundle-contracts.json";

// Generate's choice of how to draft (src/web/areas/ontology/model.ts):
// building on a finished agent draft, the current one by default, or
// starting over, as the WFE's generationBase decides, and what it sends.

const FINISHED = { status: "done", draft: { draft: { items: {} } } };
const agent = (
  id: string,
  definition: Record<string, unknown> | null = FINISHED,
  more: Partial<OntologyVersion> = {},
): OntologyVersion => ({
  id,
  format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
  definition,
  ...more,
});

describe("baseRefusal", () => {
  it("passes only a finished agent draft", () => {
    expect(baseRefusal(agent("v"))).toBe("");
    expect(
      baseRefusal({
        id: "v",
        format: "ONTOLOGY_FORMAT_FOUNDRY_V1",
        definition: {},
      }),
    ).toBe("it is a hand-written definition, not an agent draft");
    expect(
      baseRefusal(agent("v", { status: "budget_exhausted", draft: {} })),
    ).toBe("its draft ran out of budget before it finished");
    expect(baseRefusal(agent("v", { status: "needs_input", draft: {} }))).toBe(
      "its draft stopped to ask questions and never finished",
    );
    expect(baseRefusal(agent("v", {}))).toBe("its draft didn’t finish");
    expect(baseRefusal(agent("v", { status: "done" }))).toBe(
      "its draft doesn’t read",
    );
    // A list's version, without its definition, can't be told.
    expect(baseRefusal(agent("v", null))).toBeUndefined();
  });
});

describe("baseChoices", () => {
  it("offers the finished drafts read, newest first, labelled by their generation", () => {
    const listed = [
      agent("v4", null, { version: 4, generationId: "g4" }),
      agent("v3", null, { version: 3, isCurrent: true, generationId: "g3" }),
      agent("v2", null, { version: 2 }),
      { id: "v1", version: 1, format: "ONTOLOGY_FORMAT_FOUNDRY_V1" as const },
    ];
    const read = new Map([
      ["v4", agent("v4", { status: "budget_exhausted", draft: {} })],
      ["v3", agent("v3")],
      ["v2", agent("v2")],
    ]);
    expect(
      baseChoices(listed, read, [
        { id: "g3", title: "Orders and returns" },
        { id: "g4", goal: "Late shipments" },
      ]),
    ).toEqual([
      {
        id: "v3",
        version: 3,
        label: "v3 · Orders and returns (current)",
        current: true,
      },
      { id: "v2", version: 2, label: "v2", current: false },
    ]);
  });
});

const CHOICES: BaseChoice[] = [
  { id: "v3", version: 3, label: "v3", current: true },
  { id: "v1", version: 1, label: "v1", current: false },
];

describe("startingMode", () => {
  it("builds on the current version unless a link says otherwise", () => {
    const start = (
      base: string | null,
      fromScratch = false,
      choices = CHOICES,
    ) => startingMode({ base, fromScratch }, choices);
    expect(start(null)).toEqual({ mode: { kind: "extend", baseId: "v3" } });
    expect(start("v1")).toEqual({ mode: { kind: "extend", baseId: "v1" } });
    expect(start("v1", true)).toEqual({ mode: { kind: "scratch" } });
    // A current version that can't be built on: starting over, as the WFE.
    expect(start(null, false, [CHOICES[1]!])).toEqual({
      mode: { kind: "scratch" },
    });
    expect(start(null, false, [])).toEqual({ mode: { kind: "scratch" } });
    // A link's base that isn't offered gives way, and says so.
    expect(start("v9")).toEqual({
      mode: { kind: "extend", baseId: "v3" },
      note: "The version the link asked to build on can’t be built on, so Generate starts from the current version.",
    });
    expect(start("v9", false, [CHOICES[1]!]).note).toBe(
      "The version the link asked to build on can’t be built on, so Generate starts over from the sources.",
    );
  });
});

describe("modeRequest and generationMode", () => {
  it("always says what the page showed", () => {
    // The base, the current version's id too, so a version made current
    // meanwhile, or one the page couldn't read, changes nothing.
    expect(modeRequest({ kind: "extend", baseId: "v3" })).toEqual({
      baseVersionId: "v3",
    });
    expect(modeRequest({ kind: "extend", baseId: "v1" })).toEqual({
      baseVersionId: "v1",
    });
    // Starting over is sent whatever the page read of the current version:
    // left out, the WFE would build on it.
    expect(modeRequest({ kind: "scratch" })).toEqual({ fromScratch: true });
  });

  it("asks again as a generation was asked", () => {
    expect(generationMode({ extendsBase: true, baseVersionId: "v1" })).toEqual({
      baseVersionId: "v1",
    });
    expect(generationMode({ fromScratch: true, baseVersionId: "v1" })).toEqual({
      fromScratch: true,
    });
    // One that didn't ask to start over (it had nothing to build on, or
    // came before drafts built on versions) takes today's default.
    expect(generationMode({ baseVersionId: "v1" })).toEqual({});
    expect(generationMode({ baseVersionId: "" })).toEqual({});
    expect(generationMode({ sample: "acme", baseVersionId: "v1" })).toEqual({});
  });

  it("goes in Generate's link, starting over winning over a base", () => {
    expect(ontologyPaths.generate("o1", { baseVersionId: "v1" })).toBe(
      "/ontology/o1/generate?base=v1",
    );
    expect(ontologyPaths.generate("o1", { fromScratch: true, goal: "x" })).toBe(
      "/ontology/o1/generate?from_scratch=1&goal=x",
    );
    expect(
      ontologyPaths.generate("o1", { fromScratch: true, baseVersionId: "v1" }),
    ).toBe("/ontology/o1/generate?from_scratch=1");
    // Links that only prefill the goal keep the default.
    expect(ontologyPaths.generate("o1", { goal: "x" })).toBe(
      "/ontology/o1/generate?goal=x",
    );
  });
});

describe("modeText", () => {
  it("says what each mode does, and what stays current", () => {
    expect(modeText({ kind: "extend", baseId: "v3" }, CHOICES[0], 3)).toBe(
      "The draft starts from everything v3 has (its types, links, mappings, document routes and rules) and changes only what your goal and sources ask for. Check what it changed before you make it current.",
    );
    expect(modeText({ kind: "extend", baseId: "v1" }, CHOICES[1], 3)).toBe(
      "The draft starts from everything v1 has (its types, links, mappings, document routes and rules) and changes only what your goal and sources ask for. v3 stays current until you make the new draft current. Check what it changed before you make it current.",
    );
    expect(modeText({ kind: "scratch" }, undefined, 3)).toBe(
      "The agent drafts every type, link, mapping, document route and rule again from your sources and goal, keeping nothing of earlier versions. v3 stays current until you make the new draft current.",
    );
    expect(modeText({ kind: "scratch" }, undefined, undefined)).toBe(
      "The agent drafts every type, link, mapping, document route and rule again from your sources and goal, keeping nothing of earlier versions.",
    );
  });
});

describe("droppedSources", () => {
  // Version 3 of Customer contracts: Stripe's customers and invoices, and
  // a route reading General.
  const bundle = readAgentBundle(contractsBundle);
  const STRIPE = { id: "conn_acme_stripe", name: "Stripe", kind: "stripe" };
  const SHOP = {
    id: "conn_acme_shop",
    name: "Shop database",
    kind: "postgres",
  };
  const GENERAL = { id: "set_acme_general", name: "General" };
  const connectorOf = (s: string) =>
    ["src_d15a4b332975dac0", "src_07e1ecea14a36bd9"].includes(s)
      ? "conn_acme_stripe"
      : undefined;
  const dropped = (
    connectorIds: Set<string> | null,
    setIds: Set<string>,
    eventSources = new Map<string, unknown>(),
  ) =>
    droppedSources(
      bundle,
      ["set_acme_general"],
      { connectorIds, eventSources, setIds },
      { connectors: [STRIPE, SHOP], sets: [GENERAL] },
      connectorOf,
    );

  it("names nothing while every source the base reads is chosen", () => {
    expect(dropped(null, new Set(["set_acme_general"]))).toEqual([]);
    expect(
      dropped(new Set(["conn_acme_stripe"]), new Set(["set_acme_general"])),
    ).toEqual([]);
  });

  it("names each unticked source with what it fills", () => {
    const out = dropped(new Set(["conn_acme_shop"]), new Set());
    expect(out).toEqual([
      {
        kind: "connector",
        id: "conn_acme_stripe",
        name: "Stripe",
        fills: ["Customer", "Invoice"],
      },
      {
        kind: "set",
        id: "set_acme_general",
        name: "General",
        // The route finds customers and fills their currency.
        fills: ["Contract", "Customer", "signed with"],
      },
    ]);
    expect(droppedText(3, out)).toBe(
      "v3 reads Stripe (Customer and Invoice) and General (Contract, Customer, and signed with), which you’ve unticked: the draft drops what they fill unless you tick them again.",
    );
    expect(droppedText(3, out.slice(0, 1))).toBe(
      "v3 reads Stripe (Customer and Invoice), which you’ve unticked: the draft drops what it fills unless you tick it again.",
    );
    expect(droppedText(3, [])).toBe("");
  });

  it("counts a chosen API source as chosen", () => {
    expect(
      dropped(
        new Set(),
        new Set(["set_acme_general"]),
        new Map([["conn_acme_stripe", "structured"]]),
      ),
    ).toEqual([]);
  });
});
