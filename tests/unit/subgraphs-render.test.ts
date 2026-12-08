import { createElement, type ReactElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import { CONTRACTS_SPLIT } from "../../mock/fixtures/subgraphs";
import { agentGraph, readAgentBundle } from "@/web/areas/ontology/model";
import { InOntology } from "@/web/areas/ontology/scope";
import * as subgraphs from "@/web/areas/ontology/subgraphs";
import { SplitEditor } from "@/web/areas/ontology/split-editor";
import {
  reduce,
  startDraft,
  type DraftId,
  type PlanDraft,
} from "@/web/areas/ontology/split-model";
import { SubgraphFilter } from "@/web/areas/ontology/use-subgraph";
import { read, tabsOf } from "@/web/areas/ontology/version";
import { AgentLinks, AgentTypes } from "@/web/areas/ontology/version-agent";
import { AgentEdit } from "@/web/areas/ontology/version-edit";
import { VersionSubgraphs } from "@/web/areas/ontology/version-subgraphs";
import { WorkspaceContext, type WorkspaceRole } from "@/web/ui";
import type {
  FoundryOntology,
  OntologyEdit,
  OntologyGeneration,
  OntologyVersion,
} from "@/shared/wfe";

// A version's page with and without subgraphs, as it first renders: a whole
// version has the tabs, the links table and the type cards it always had,
// and a split one says where everything lives.

const placed = subgraphs.resolvePlan(
  {
    ontologyToml: contracts.ontology_toml,
    mappingsToml: contracts.mappings_toml,
  },
  CONTRACTS_SPLIT,
);
if (placed.kind !== "placed") throw new Error("the fixture split is refused");
const SPLIT_TOML = subgraphs.renderSplit(
  contracts.ontology_toml,
  placed.resolved,
);
const version = (ontology_toml: string, more: Partial<OntologyVersion> = {}) =>
  ({
    id: "ver_1",
    version: 1,
    format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
    definition: { ...contracts, ontology_toml },
    ...more,
  }) satisfies OntologyVersion;
const WHOLE = version(contracts.ontology_toml),
  SPLIT = version(SPLIT_TOML);
const whole = readAgentBundle(WHOLE.definition),
  split = readAgentBundle(SPLIT.definition);

const NO_SOURCES = {
  key: "",
  resolve: () => undefined,
  member: () => ({ name: "", detail: "" }),
} as never;
/** Sources that name every table by its id. */
const SOURCES = {
  key: "",
  resolve: () => undefined,
  member: (ref: { sourceId?: string }) => ({
    id: ref.sourceId || "",
    tableId: ref.sourceId || "",
    source: "upload",
    table: ref.sourceId || "",
    label: "Stripe",
  }),
} as never;
const render = (
  element: ReactElement,
  role: WorkspaceRole = "owner",
  ontology: FoundryOntology = { id: "ont_1", name: "Contracts" },
) =>
  renderToStaticMarkup(
    createElement(
      QueryClientProvider,
      { client: new QueryClient() },
      createElement(
        WorkspaceContext.Provider,
        {
          value: {
            id: "ws_1",
            slug: "acme",
            name: "Acme",
            role,
            user: { id: "usr_1", name: "Ada", email: "ada@example.com" },
            onboarding: false,
            grantee: false,
            granted: [],
            partial: [],
            workflows: true,
            notify: () => {},
          },
        },
        createElement(
          MemoryRouter,
          null,
          createElement(InOntology, { ontology, children: element }),
        ),
      ),
    ),
  );
const TODAY = [
  "graph",
  "types",
  "links",
  "mappings",
  "sources",
  "rules",
  "questions",
  "toml",
  "edit",
];

describe("a version's tabs", () => {
  it("are today's for a whole version that can't be split", () => {
    expect(tabsOf(read(WHOLE)).map((t) => t.id)).toEqual(TODAY);
    expect(tabsOf(read(WHOLE), whole, false).map((t) => t.id)).toEqual(TODAY);
    // Definition v1 never has one.
    expect(
      tabsOf(read({ id: "v", definition: {} }), undefined, true).map(
        (t) => t.id,
      ),
    ).not.toContain("subgraphs");
  });

  it("gain Subgraphs, before TOML, once a whole version can be split", () => {
    const tabs = tabsOf(read(WHOLE), whole, true);
    expect(tabs.map((t) => t.id)).toEqual([
      ...TODAY.slice(0, 7),
      "subgraphs",
      "toml",
      "edit",
    ]);
    expect(tabs.find((t) => t.id === "subgraphs")?.count).toBeUndefined();
  });

  it("always list a split version's subgraphs, and count what the filter shows", () => {
    const tabs = tabsOf(read(SPLIT));
    expect(tabs.find((t) => t.id === "subgraphs")).toEqual({
      id: "subgraphs",
      label: "Subgraphs",
      count: 2,
    });
    const count = (id: string, name: string | null) =>
      tabsOf(
        read(SPLIT),
        subgraphs.viewBundle(
          split,
          name === null ? null : subgraphs.subgraphParam(split.layout, name),
        ),
      ).find((t) => t.id === id)?.count;
    expect([count("types", null), count("links", null)]).toEqual([3, 2]);
    expect([count("types", "core"), count("links", "core")]).toEqual([2, 2]);
    // billed_to is a bridge: it shows in both.
    expect([count("types", "billing"), count("links", "billing")]).toEqual([
      1, 1,
    ]);
    expect([count("rules", "core"), count("rules", "billing")]).toEqual([2, 4]);
    expect([count("mappings", "core"), count("mappings", "billing")]).toEqual([
      1, 1,
    ]);
  });
});

describe("the Subgraphs tab", () => {
  it("lists a split version's subgraphs and its bridges", () => {
    const html = render(
      createElement(VersionSubgraphs, {
        bundle: split,
        version: SPLIT,
        canSplit: true,
      }),
    );
    expect(html).toContain("Customers and the contracts signed with them.");
    expect(html).toContain("The invoices customers are billed.");
    expect(html).toContain("Contract, Customer");
    expect(html).toContain("billed_to");
    expect(html).not.toContain("signed_with");
    expect(html).not.toContain("Not in a subgraph");
    expect(html).not.toContain("don’t add up");
  });

  it("says what a split that breaks the grammar leaves without a home", () => {
    const broken = readAgentBundle({
      ...contracts,
      ontology_toml: SPLIT_TOML.replace(
        '[types.Invoice]\nsubgraph = "billing"\n',
        "[types.Invoice]\n",
      ),
    });
    const html = render(
      createElement(VersionSubgraphs, {
        bundle: broken,
        version: SPLIT,
        canSplit: true,
      }),
    );
    expect(html).toContain("This version’s subgraphs don’t add up");
    expect(html).toContain("type `Invoice` has no `subgraph`");
    expect(html).toContain("Not in a subgraph");
    expect(html).toContain("Invoice, billed_to");
  });

  it("tells a whole version's reader it can be split, by whom", () => {
    const owner = render(
      createElement(VersionSubgraphs, {
        bundle: whole,
        version: WHOLE,
        canSplit: true,
      }),
    );
    expect(owner).toContain("One ontology, no subgraphs");
    expect(owner).toContain("Split this version into subgraphs");
    const member = render(
      createElement(VersionSubgraphs, {
        bundle: whole,
        version: WHOLE,
        canSplit: false,
      }),
      "member",
    );
    expect(member).toContain(
      "An owner or admin can split this version into subgraphs.",
    );
    expect(member).not.toContain("Split this version");
  });
});

describe("the way into the split editor", () => {
  const state = {
    sources: SOURCES,
    draft: null,
    setDraft: () => {},
    run: null,
    setRun: () => {},
    editsStaged: false,
  };

  it("is Split into subgraphs on a whole version that can be split now", () => {
    const html = render(
      createElement(VersionSubgraphs, {
        bundle: whole,
        version: WHOLE,
        canSplit: true,
        split: state,
      }),
    );
    expect(html).toContain("One ontology, no subgraphs");
    expect(html).toMatch(/<button[^>]*>.*Split into subgraphs<\/button>/);
    // Without it (a member, or splitting off) there is no button.
    expect(
      render(
        createElement(VersionSubgraphs, {
          bundle: whole,
          version: WHOLE,
          canSplit: true,
        }),
      ),
    ).not.toContain("<button");
  });

  it("is Edit split on a split version, above what it declares", () => {
    const html = render(
      createElement(VersionSubgraphs, {
        bundle: split,
        version: SPLIT,
        canSplit: true,
        split: state,
      }),
    );
    expect(html).toMatch(/<button[^>]*>.*Edit split<\/button>/);
    expect(html).toContain("The invoices customers are billed.");
    expect(
      render(
        createElement(VersionSubgraphs, {
          bundle: split,
          version: SPLIT,
          canSplit: false,
        }),
        "member",
      ),
    ).not.toContain("Edit split");
  });
});

describe("a current split version whose load reads another version", () => {
  // Version 1 is current and split; the current load is read at version 3.
  const behind: FoundryOntology = {
    id: "ont_1",
    name: "Contracts",
    currentVersionId: SPLIT.id,
    currentLoad: { id: "load_1", version: "foundry-v3", versionId: "ver_3" },
  };
  const tab = (
    generation: OntologyGeneration | undefined,
    role: WorkspaceRole = "owner",
    ontology = behind,
  ) =>
    render(
      createElement(VersionSubgraphs, {
        bundle: split,
        version: SPLIT,
        generation,
        canSplit: role !== "member",
      }),
      role,
      ontology,
    );
  const splitOf = (parentVersionId: string): OntologyGeneration => ({
    id: "gen_1",
    revision: { parentVersionId, dryRun: false, split: true },
  });

  it("offers to apply a split of that very version to the load", () => {
    const html = tab(splitOf("ver_3"));
    expect(html).toContain("The current load reads version 3");
    expect(html).toContain(
      "Version 1 differs from it in its subgraphs only: apply it to read the load by subgraph.",
    );
    expect(html).toMatch(/<button[^>]*>Apply to the current load<\/button>/);
    // A member reads the same words, with nothing to press.
    const member = tab(splitOf("ver_3"), "member");
    expect(member).toContain("The current load reads version 3");
    expect(member).not.toContain("Apply to the current load");
  });

  it("asks for a load of anything else, with no Apply", () => {
    for (const generation of [splitOf("ver_2"), { id: "gen_1" }, undefined]) {
      const html = tab(generation);
      expect(html).toContain("The current load reads version 3");
      expect(html).toContain("Load version 1 to read it by subgraph.");
      expect(html).not.toContain("Apply to the current load");
    }
  });

  it("says nothing once the load reads the version, or while it isn't current", () => {
    for (const ontology of [
      { ...behind, currentLoad: { id: "load_1", versionId: SPLIT.id } },
      { ...behind, currentVersionId: "ver_3" },
      { ...behind, currentLoad: null },
    ])
      expect(tab(splitOf("ver_3"), "owner", ontology)).not.toContain(
        "The current load reads",
      );
  });
});

describe("the split editor", () => {
  const editor = (
    bundle: typeof whole,
    version: OntologyVersion,
    draft: PlanDraft | null = null,
    editsStaged = false,
  ) =>
    render(
      createElement(SplitEditor, {
        bundle,
        version,
        sources: SOURCES,
        draft,
        setDraft: () => {},
        run: null,
        setRun: () => {},
        editsStaged,
        onClose: () => {},
      }),
    );

  it("starts a whole version as one subgraph, core, still to describe", () => {
    const html = editor(whole, WHOLE);
    expect(html).toContain("<h2>Split into subgraphs</h2>");
    expect(html).toMatch(/<input id="on-split-name-s1"[^>]*value="core"/);
    expect(html).toContain("0 of 240 bytes");
    expect(html).toContain("3 types");
    // Its one problem, in the engine's words, and why Check waits.
    expect(html).toContain(
      "Subgraph <code>core</code> has no description: say what it holds in a sentence or two.",
    );
    expect(html).toContain("Name and describe each subgraph to check.");
    expect(html).toMatch(/<button[^>]*disabled=""[^>]*>Check<\/button>/);
    expect(html).toMatch(
      /<button[^>]*disabled=""[^>]*>Create version 1<\/button>/,
    );
    // One subgraph: nothing to use, to filter by or to move to.
    expect(html).not.toContain("Uses");
    expect(html).not.toContain("shown to");
    // Every rule, constraint and relation is left to Foundry, and lands
    // in the one subgraph.
    expect(html.match(/Leave to Foundry · core/g)).toHaveLength(6);
    expect(html).not.toContain("Fix all");
  });

  it("starts a split version from its own split, with nothing to fix", () => {
    const html = editor(split, SPLIT);
    expect(html).toContain("<h2>Edit split</h2>");
    expect(html).toMatch(/<input id="on-split-name-s1"[^>]*value="billing"/);
    expect(html).toMatch(/<input id="on-split-name-s2"[^>]*value="core"/);
    expect(html).toContain('value="The invoices customers are billed."');
    expect(html).not.toContain("Problems");
    expect(html).toContain("Leave to Foundry · billing");
    expect(html).toMatch(/<button[^>]*>Check<\/button>/);
    expect(html).not.toMatch(/<button[^>]*disabled=""[^>]*>Check<\/button>/);
  });

  it("lists a draft's crossings with their fixes beside its missing descriptions", () => {
    const S2 = "s2" as DraftId;
    const draft = [
      { kind: "add" } as const,
      { kind: "rename", subgraph: S2, name: "billing" } as const,
      { kind: "move", type: "Invoice", to: S2 } as const,
    ].reduce(reduce, startDraft(whole));
    const html = editor(whole, WHOLE, draft);
    expect(html).toContain("Subgraph <code>billing</code> has no description");
    expect(html).toContain(
      "Link <code>billed_to</code> joins <code>Invoice</code> (<code>billing</code>) and <code>Customer</code> (<code>core</code>), and neither subgraph uses the other",
    );
    expect(html).toContain(">Let billing use core</button>");
    expect(html).toContain(">Fix all</button>");
    expect(html).not.toContain("Splitting cannot divide a mapping");
  });

  it("holds Check back while edits are pending on the Edit tab", () => {
    const html = editor(split, SPLIT, null, true);
    expect(html).toContain(
      "Create or undo the pending edits on the Edit tab first.",
    );
    expect(html).toMatch(/<button[^>]*disabled=""[^>]*>Check<\/button>/);
  });
});

describe("the Edit tab beside a staged split", () => {
  const tab = (splitStaged: boolean) =>
    render(
      createElement(AgentEdit, {
        bundle: whole,
        version: WHOLE,
        edits: [{ remove: { itemId: "rule.invoiced" } }] as OntologyEdit[],
        setEdits: () => {},
        run: null,
        setRun: () => {},
        tryBase: null,
        setTryBase: () => {},
        splitStaged,
      }),
    );

  it("previews and creates as before without one", () => {
    const html = tab(false);
    expect(html).not.toContain("Subgraphs tab");
    expect(html).toMatch(/<button[^>]*>Preview edits<\/button>/);
    expect(html).not.toMatch(
      /<button[^>]*disabled=""[^>]*>Preview edits<\/button>/,
    );
  });

  it("holds its Preview and Create back until the split is done with", () => {
    const html = tab(true);
    expect(html).toContain(
      "Finish or discard the split on the Subgraphs tab first.",
    );
    expect(html).toMatch(
      /<button[^>]*disabled=""[^>]*>Preview edits<\/button>/,
    );
    expect(html).toMatch(
      /<button[^>]*disabled=""[^>]*>Create version<\/button>/,
    );
  });
});

describe("the subgraph filter", () => {
  const filter = (bundle: typeof whole, value: string | null) =>
    render(
      createElement(SubgraphFilter, {
        layout: bundle.layout,
        value: value === null ? null : subgraphs.subgraphName(value),
        onChange: () => {},
      }),
    );

  it("is nothing for a whole version", () =>
    expect(filter(whole, null)).toBe(""));

  it("offers All and each subgraph, with its type count", () => {
    const html = filter(split, "core");
    expect(html).toContain('role="radiogroup"');
    expect(html.match(/role="radio"/g)).toHaveLength(3);
    expect(html).toMatch(/aria-checked="true"[^>]*>core<span>2<\/span>/);
    expect(html).toMatch(/aria-checked="false"[^>]*>All</);
    expect(html).toMatch(/aria-checked="false"[^>]*>billing<span>1<\/span>/);
  });

  it("is a select past six subgraphs", () => {
    const seven = Object.fromEntries(
      Array.from({ length: 7 }, (_, i) => [
        `area_${i}`,
        { description: "One of seven." },
      ]),
    );
    const many = subgraphs.resolvePlan(
      {
        ontologyToml: contracts.ontology_toml,
        mappingsToml: contracts.mappings_toml,
      },
      {
        subgraphs: seven,
        homes: {
          types: { Contract: "area_0", Customer: "area_0", Invoice: "area_0" },
          relations: { co_signed: "area_0" },
          rules: {
            co_signers: "area_0",
            contract_invoices: "area_0",
            invoiced: "area_0",
            under_contract: "area_0",
          },
          constraints: { invoice_under_contract: "area_0" },
        },
      },
    );
    if (many.kind !== "placed") throw new Error("refused");
    const html = filter(
      readAgentBundle({
        ...contracts,
        ontology_toml: subgraphs.renderSplit(
          contracts.ontology_toml,
          many.resolved,
        ),
      }),
      null,
    );
    expect(html).not.toContain('role="radiogroup"');
    expect(html).toContain("Subgraph");
  });
});

describe("a version's links and types", () => {
  it("render as before for a whole version", () => {
    const links = render(createElement(AgentLinks, { bundle: whole }));
    expect(links).toContain("billed_to");
    expect(links).not.toContain("Subgraph");
    expect(links).not.toContain("Bridge");
    const types = render(
      createElement(AgentTypes, {
        bundle: whole,
        graph: agentGraph(whole),
        sources: NO_SOURCES,
        versionId: "ver_1",
      }),
    );
    expect(types).toContain("Customer");
    expect(types).not.toContain("Exported");
    expect(types).not.toMatch(/hf-tag[^>]*>(<svg.*?<\/svg>)?(core|billing)</);
  });

  it("say where each lives, and which link is a bridge, for a split one", () => {
    const links = render(createElement(AgentLinks, { bundle: split }));
    expect(links).toContain("Subgraph");
    expect(links.match(/>Bridge</g)).toHaveLength(1);
    // billed_to lives in billing, signed_with in core.
    expect(links).toMatch(/billed_to.*?>billing<.*?>Bridge</s);
    const types = render(
      createElement(AgentTypes, {
        bundle: split,
        graph: agentGraph(split),
        sources: NO_SOURCES,
        versionId: "ver_1",
      }),
    );
    expect(types.match(/>Exported</g)).toHaveLength(2);
    expect(types).toMatch(/Invoice<\/h3><span class="hf-tag[^>]*>.*?billing</s);
  });
});
