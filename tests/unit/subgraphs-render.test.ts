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
import { SubgraphFilter } from "@/web/areas/ontology/use-subgraph";
import { read, tabsOf } from "@/web/areas/ontology/version";
import { AgentLinks, AgentTypes } from "@/web/areas/ontology/version-agent";
import { VersionSubgraphs } from "@/web/areas/ontology/version-subgraphs";
import { WorkspaceContext, type WorkspaceRole } from "@/web/ui";
import type { OntologyVersion } from "@/shared/wfe";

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
const render = (element: ReactElement, role: WorkspaceRole = "owner") =>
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
          createElement(InOntology, {
            ontology: { id: "ont_1", name: "Contracts" },
            children: element,
          }),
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
      createElement(VersionSubgraphs, { bundle: split, canSplit: true }),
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
      createElement(VersionSubgraphs, { bundle: broken, canSplit: true }),
    );
    expect(html).toContain("This version’s subgraphs don’t add up");
    expect(html).toContain("type `Invoice` has no `subgraph`");
    expect(html).toContain("Not in a subgraph");
    expect(html).toContain("Invoice, billed_to");
  });

  it("tells a whole version's reader it can be split, by whom", () => {
    const owner = render(
      createElement(VersionSubgraphs, { bundle: whole, canSplit: true }),
    );
    expect(owner).toContain("One ontology, no subgraphs");
    expect(owner).toContain("Split this version into subgraphs");
    const member = render(
      createElement(VersionSubgraphs, { bundle: whole, canSplit: false }),
      "member",
    );
    expect(member).toContain(
      "An owner or admin can split this version into subgraphs.",
    );
    expect(member).not.toContain("Split this version");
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
