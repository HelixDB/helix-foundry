import { useMemo } from "react";
import { useLocation } from "react-router-dom";
import { andList } from "../documents/model";
import { trackEvent } from "../../analytics";
import { plural } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { useOntology } from "./scope";
import type { AgentBundle, Graph, GraphNode } from "./model";
import type { Sources } from "./sources";
import * as subgraphs from "./subgraphs";
import {
  OntologySchema,
  type SchemaEntity,
  type SchemaLink,
} from "./suggested-ontology";

// A version's graph as the suggested-ontology schema: every type as a card,
// with its links drawn and named. A card opens its type on the version's
// page, except a grantee's, which has no such page.
//
// A version split into subgraphs is drawn by subgraph: all of it as a card
// for each subgraph, joined where bridges join them (a card opens its
// subgraph, `?subgraph=` on the page it is on); one subgraph as its types
// and the links homed there, with a dashed card for each type of another
// subgraph its bridges reach, which opens that subgraph.

const cardinality: Record<string, string> = {
  one_to_one: "one to one",
  one_to_many: "one to many",
  many_to_one: "many to one",
  many_to_many: "many to many",
};
const words = (name: string) => name.replace(/_/g, " ");

export function GraphView({
  graph,
  sources,
  versionId,
  tab,
  bundle,
  subgraph = null,
}: {
  // All of the version, whichever subgraph is chosen.
  graph: Graph;
  sources: Sources;
  versionId: string;
  // The tab that lists the types, for the cards' links.
  tab: string;
  // An agent draft, for its subgraphs, and the one chosen; a version without
  // any is drawn whole.
  bundle?: AgentBundle;
  subgraph?: subgraphs.SubgraphName | null;
}) {
  const { id: o } = useOntology(),
    { grantee } = useWorkspace(),
    { pathname, search } = useLocation();
  const layout = bundle?.layout,
    split = layout?.kind === "split" ? layout : undefined;
  // What is drawn: the version's subgraphs, or types (one subgraph's, with
  // the types its bridges reach, or every type of a whole version).
  const drawn = useMemo(() => {
    const byName =
      split && subgraph === null && subgraphs.subgraphGraph(bundle!);
    if (byName) return { kind: "subgraphs" as const, ...byName };
    if (!split || subgraph === null)
      return {
        kind: "types" as const,
        ...graph,
        stubs: new Map<string, string>(),
      };
    const stubs = new Map(
      subgraphs.stubsOf(bundle!, subgraph).map((s) => [s.type, s.subgraph]),
    );
    return {
      kind: "types" as const,
      nodes: graph.nodes.filter(
        (n) => split.homes.types.get(n.name) === subgraph || stubs.has(n.name),
      ),
      edges: graph.edges.filter(
        (e) => split.homes.links.get(e.name) === subgraph,
      ),
      stubs,
    };
  }, [graph, bundle, subgraph]);
  const entities: SchemaEntity[] = useMemo(
    () => {
      if (drawn.kind === "subgraphs")
        return drawn.nodes.map((s) => ({
          id: s.name,
          name: s.name,
          description: s.description,
          kind: "record",
          key: "",
          meta: `${plural(s.types.length, "type")}${s.exports.length ? ` · exports ${andList(s.exports)}` : ""}`,
          rows: 0,
          members: [],
          properties: s.types,
        }));
      const card = (n: GraphNode) => ({
        id: n.name,
        name: n.name,
        description: n.description,
        key: n.key.join(", "),
        // A Definition v1 entity is its table's rows; an agent type's
        // count isn't known before ingest (one table can make several).
        rows: n.sources.reduce(
          (sum, s) =>
            sum + (s.kind === "table" ? sources.resolve(s)?.rows || 0 : 0),
          0,
        ),
        // What is still being read has its place kept, never a raw id.
        members: n.sources.map((ref) => {
          const m = sources.member(ref);
          return sources.pending && !sources.resolve(ref)
            ? { id: m.id, tableId: m.tableId, pending: true as const }
            : m;
        }),
        properties: n.props.map((p) => p.name),
      });
      return drawn.nodes.map((n): SchemaEntity => {
        const home = drawn.stubs.get(n.name);
        return home === undefined
          ? { ...card(n), kind: "record" }
          : // Another subgraph's type: what it is, not where its rows come from.
            {
              ...card(n),
              kind: "activity",
              tag: `In ${home}`,
              rows: 0,
              members: [],
            };
      });
    },
    // sources.member changes identity each render; sources.key tracks its data.
    [drawn, sources.key, sources.pending],
  );
  const links: SchemaLink[] = useMemo(
    () =>
      drawn.kind === "subgraphs"
        ? drawn.edges.map((e) => {
            const [only, ...more] = e.bridges.map((name) =>
              graph.edges.find((l) => l.name === name),
            );
            return {
              id: `${e.from}.${e.to}`,
              from: e.from,
              to: e.to,
              ...(only && !more.length
                ? { name: only.name, facts: `${only.from} → ${only.to}` }
                : {
                    name: plural(e.bridges.length, "link"),
                    facts: andList(e.bridges.map(words)),
                  }),
            };
          })
        : drawn.edges.map((e) => ({
            id: e.name,
            name: e.name,
            from: e.from,
            to: e.to,
            facts:
              e.cardinality === "one" || e.cardinality === "many"
                ? `${e.cardinality}${e.required ? " · required" : ""}`
                : cardinality[e.cardinality] || e.cardinality,
            description: e.description || undefined,
            code: e.via,
          })),
    [drawn],
  );
  // The page it is on, reading one subgraph.
  const subgraphHref = (name: string) => {
    const q = new URLSearchParams(search);
    q.set("subgraph", name);
    return `${pathname}?${q}`;
  };
  return (
    <div className="on-graph">
      {drawn.kind === "subgraphs" && (
        // Of types and links, the schema says so itself.
        <p className="on-graph-count">
          {plural(drawn.nodes.length, "subgraph")} ·{" "}
          {plural(split?.bridges.length ?? 0, "bridge")}
        </p>
      )}
      <OntologySchema
        entities={entities}
        links={links}
        cards={drawn.kind}
        // A subgraph's card, or a type of another subgraph: it opens one.
        onOpen={(e) => {
          if (drawn.kind === "subgraphs" || drawn.stubs.has(e.id))
            trackEvent("subgraph_opened", { from: "graph" });
        }}
        entityHref={
          drawn.kind === "subgraphs"
            ? (e) => subgraphHref(e.id)
            : (e) => {
                const home = drawn.stubs.get(e.id);
                return home !== undefined
                  ? subgraphHref(home)
                  : grantee
                    ? undefined
                    : paths.version(o, versionId, tab) +
                      "#type-" +
                      encodeURIComponent(e.id);
              }
        }
      />
    </div>
  );
}
