import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import {
  LabelRail,
  type LabelHeading,
  type LabelRailProps,
} from "@/web/areas/explore/explorer/LabelRail";

// The Explorer's label panel: one list of node labels and one of edge
// labels, as it always was, or, given headings (a version's subgraphs), the
// data's labels under each, with what no heading lists under Other.

const props: LabelRailProps = {
  nodeLabels: [
    { label: "Contract", count: 1 },
    { label: "Customer", count: 64 },
    { label: "FoundryDocument", count: 3 },
    { label: "Invoice", count: 65 },
    { label: "Note", count: 2 },
  ],
  edgeLabels: [
    { label: "billed_to", count: 65 },
    { label: "FOUNDRY_ABOUT", count: 9 },
    { label: "signed_with", count: 2 },
  ],
  loading: false,
  countsFailed: false,
  countsRetrying: false,
  onRetryCounts: () => {},
  loaded: { nodes: new Map(), edges: new Map() },
  hiddenLabels: new Set(),
  hiddenCount: 0,
  focus: null,
  colorFor: () => "var(--hf-type-1)",
  isLoadingLabel: () => false,
  isLabelExhausted: () => false,
  onFocus: () => {},
  onLoad: () => {},
  onToggleHidden: () => {},
  onShowAll: () => {},
  internals: {
    shown: true,
    onShownChange: () => {},
    isInternal: (_, label) => label.toLowerCase().startsWith("foundry"),
  },
};
const GROUPS: LabelHeading[] = [
  { title: "billing", nodes: new Set(["Invoice"]), edges: new Set() },
  {
    title: "core",
    nodes: new Set(["Contract", "Customer"]),
    edges: new Set(["signed_with"]),
  },
  { title: "Bridges", nodes: new Set(), edges: new Set(["billed_to"]) },
];
const render = (more: Partial<LabelRailProps> = {}) =>
  renderToStaticMarkup(createElement(LabelRail, { ...props, ...more }));
/** The labels listed, in order, each after the headings that precede it. */
const outline = (html: string) =>
  [
    ...html.matchAll(
      /<h3>([^<]+)<\/h3>|<h4 class="([^"]+)">([^<]+)<\/h4>|class="ex-label-name ex-truncate">([^<]+)</g,
    ),
  ].map((m) => m[1] ?? (m[3] ? `- ${m[3]}` : `  ${m[4]}`));

describe("the label panel", () => {
  it("lists the data's labels in one list, then Foundry's own, without headings", () => {
    const html = render();
    expect(outline(html)).toEqual([
      "Node labels",
      "  Contract",
      "  Customer",
      "  Invoice",
      "  Note",
      "- Foundry internals",
      "  FoundryDocument",
      "Edge labels",
      "  billed_to",
      "  signed_with",
      "- Foundry internals",
      "  FOUNDRY_ABOUT",
    ]);
    // The data's list is the heading's next sibling, unnamed, as it was.
    expect(html).toContain("<h3>Node labels</h3><ul><li");
    expect(html).toContain("<h3>Edge labels</h3><ul><li");
    expect(html).not.toContain("is-group");
    expect(html).not.toContain("Other");
    // No headings is no headings, however it is said.
    expect(render({ groups: undefined })).toBe(html);
  });

  it("lists them under a version's subgraphs, then Bridges, then the rest", () => {
    const html = render({ groups: GROUPS });
    expect(outline(html)).toEqual([
      "Node labels",
      "- billing",
      "  Invoice",
      "- core",
      "  Contract",
      "  Customer",
      // A label the version doesn't name.
      "- Other",
      "  Note",
      "- Foundry internals",
      "  FoundryDocument",
      "Edge labels",
      "- core",
      "  signed_with",
      "- Bridges",
      "  billed_to",
      "- Foundry internals",
      "  FOUNDRY_ABOUT",
    ]);
    expect(html).toContain(
      '<h4 class="ex-label-subhead is-group">billing</h4><ul aria-label="billing node labels">',
    );
    expect(html).toContain('<ul aria-label="Bridges edge labels">');
    // Foundry's own heading stays as it was.
    expect(html).toContain(
      '<h4 class="ex-label-subhead">Foundry internals</h4>',
    );
  });

  it("lists a label once, under the first heading that names it", () => {
    const html = render({
      groups: [
        ...GROUPS,
        {
          title: "late",
          nodes: new Set(["Invoice", "Note"]),
          edges: new Set(),
        },
      ],
    });
    expect(outline(html).slice(0, 8)).toEqual([
      "Node labels",
      "- billing",
      "  Invoice",
      "- core",
      "  Contract",
      "  Customer",
      "- late",
      "  Note",
    ]);
    expect(html.match(/>Invoice</g)).toHaveLength(1);
  });

  it("has no heading for a group none of the labels fall under", () => {
    const html = render({
      nodeLabels: [{ label: "Invoice", count: 65 }],
      edgeLabels: [],
      groups: GROUPS,
    });
    expect(outline(html)).toEqual(["Node labels", "- billing", "  Invoice"]);
  });

  it("is headings with no data labels when the groups are empty", () => {
    // An empty list of headings is still a grouped list: everything is Other.
    expect(outline(render({ groups: [] })).slice(0, 3)).toEqual([
      "Node labels",
      "- Other",
      "  Contract",
    ]);
  });
});
