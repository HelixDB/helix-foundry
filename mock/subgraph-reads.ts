import {
  mappingSource,
  readAgentBundle,
} from "../src/web/areas/ontology/model";

// What each subgraph of a version reads, as the backend's
// ontologyagent.SubgraphReads works it out for the current load's status
// rows and for a reload's plan (PlanReload): a mapping's source (a nested
// mapping's is its parent's) belongs to the mapping's home, a route's sets
// to the route's home. Pure: the caller gives the version's files, the
// connector tables its generation names (with their source ids) and its
// scope.

/** A connector's table. */
export type TableRef = { connectorId: string; table: string };

/** One subgraph's reads, as a status row counts them. */
export type SubgraphReads = {
  name: string;
  // The generation's connector tables its mappings read, in the
  // generation's order.
  tables: TableRef[];
  // The source ids its mappings read: tables and table files.
  sources: string[];
  // The document sets its routes read; `allSets`, every set of the scope
  // (a route of `documents = "all"`), which `sets` then lists.
  sets: string[];
  allSets: boolean;
  // The other subgraphs whose mappings read one of its sources, sorted.
  sharedWith: string[];
};

/** A connector table the version maps, and the subgraphs whose mappings read it. */
export type MappedTable = TableRef & { by: string[] };

/**
 * What a version reads, by subgraph: none for a version that declares no
 * subgraphs. Why none of them can be reloaded by the version's files alone,
 * in the backend's words: `enriches`, it enriches people (said before the
 * load's own refusals), or `unnamed`, a mapping reads a source its
 * generation doesn't name (said after them). A status row's `blocked` is
 * the first of the two.
 */
export type ReloadReads = {
  subgraphs: SubgraphReads[];
  mapped: MappedTable[];
  enriches?: string;
  unnamed?: string;
};

/** The tables a version's generation names, each with its agent source id. */
export type GenerationTable = TableRef & { source: string };

/**
 * What each subgraph of version `version` (its definition) reads.
 *
 * @example
 * reloadReads(2, splitBundle, [{ connectorId: "c", table: "invoices", source: "src_1" }], [], ["set_1"]);
 * // { subgraphs: [{ name: "billing", tables: [{ connectorId: "c", table: "invoices" }], … }, …], mapped: […] }
 */
export function reloadReads(
  version: number,
  definition: Record<string, unknown> | null | undefined,
  tables: readonly GenerationTable[],
  files: readonly string[],
  scope: readonly string[],
): ReloadReads {
  const bundle = readAgentBundle(definition);
  if (bundle.layout.kind === "whole") return { subgraphs: [], mapped: [] };
  const homes = bundle.layout.homes;
  const mappings = bundle.mappings.ok ? bundle.mappings.value : [];
  const routes = bundle.routes.ok ? bundle.routes.value : [];
  // Each mapped source, with the homes of the mappings that read it.
  const readers = new Map<string, Set<string>>();
  for (const m of mappings) {
    const source = mappingSource(mappings, m);
    if (!source) continue;
    const home = homes.mappings.get(m.name);
    const by = readers.get(source) ?? new Set<string>();
    if (home) by.add(home);
    readers.set(source, by);
  }
  const tableOf = new Map(tables.map((t) => [t.source, t]));
  const subgraphs = bundle.layout.subgraphs.map((s): SubgraphReads => {
    const sources = [...readers]
      .filter(([, by]) => by.has(s.name))
      .map(([source]) => source)
      .sort();
    const own = routes.filter((r) => homes.routes.get(r.name) === s.name);
    const allSets = own.some((r) => r.documents.kind === "all");
    return {
      name: s.name,
      tables: tables
        .filter((t) => sources.includes(t.source))
        .map(({ connectorId, table }) => ({ connectorId, table })),
      sources,
      sets: allSets
        ? [...scope]
        : [
            ...new Set(
              own.flatMap((r) =>
                r.documents.kind === "sets" ? r.documents.ids : [],
              ),
            ),
          ].sort(),
      allSets,
      sharedWith: [
        ...new Set(
          sources.flatMap((source) =>
            [...(readers.get(source) ?? [])].filter((by) => by !== s.name),
          ),
        ),
      ].sort(),
    };
  });
  const mapped = [...readers].flatMap(([source, by]): MappedTable[] => {
    const t = tableOf.get(source);
    return t
      ? [{ connectorId: t.connectorId, table: t.table, by: [...by].sort() }]
      : [];
  });
  const enriches = bundle.enrichments.ok && bundle.enrichments.value.length > 0;
  const unnamed = [...readers.keys()].some(
    (source) => !tableOf.has(source) && !files.includes(source),
  );
  return {
    subgraphs,
    mapped,
    ...(enriches
      ? {
          enriches: `v${version} enriches people, which only a full load applies; load it again in full`,
        }
      : {}),
    ...(unnamed
      ? {
          unnamed: `v${version} maps a table its generation doesn't name; load it in full`,
        }
      : {}),
  };
}
