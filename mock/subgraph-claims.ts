import type {
  FoundryAccessTarget,
  FoundryOntologySubgraphAccess,
  FoundrySubgraphGrantState,
  OntologyVersionSubgraph,
} from "../src/shared/wfe";
import {
  mappingSource,
  readAgentBundle,
} from "../src/web/areas/ontology/model";

// What a subgraph grant gives, as the backend works it out (access.Claims,
// sourceaccess's versionReads and Snapshot): a grant of subgraph S of
// ontology O gives, of the version of O's current load, the tables S's
// mappings read, the sets its table files are in now and the sets its routes
// read, each only while every subgraph that reads it is held too, since the
// engine shows a writer whenever its source is visible, and nothing of a
// connector or set deleted since, though the load still holds it. A mapping
// or route with no home claims nothing. People enrichment, a connector whole
// and the workspace are never claimed. Pure: the caller gives the version's
// files, its generation's tables and table files, its scope, what is live
// and where each table file is now.

/** What of a version a subgraph grant reads. */
export type VersionFacts = {
  format?: string;
  definition: Record<string, unknown> | null | undefined;
  // Its subgraphs as the version stores them (name, description, types).
  stored: readonly OntologyVersionSubgraph[];
  // Its generation's connector tables, each with its agent source id, and
  // its table files (whose source id is their document id).
  tables: readonly { connectorId: string; table: string; source: string }[];
  files: readonly string[];
  scope: readonly string[];
};

/** One subgraph as its grants read it (ontologyagent.SubgraphMember). */
export type Member = {
  name: string;
  description: string;
  uses: string[];
  // Its types' names, sorted.
  types: string[];
  // The source ids its mappings read (a nested mapping's is its root's),
  // sorted.
  sources: string[];
  // The sets its routes name, sorted, and whether one reads every set.
  sets: string[];
  allSets: boolean;
};

/**
 * A version's subgraphs: none (`whole`, a version that stores none or isn't
 * an agent bundle), or every one of them with whether it enriches people,
 * or `unreadable` (its files don't parse, or break their own subgraphs), a
 * version a grant of which gives nothing.
 */
export type Split =
  | { kind: "whole" }
  | { kind: "unreadable" }
  | {
      kind: "split";
      members: Member[];
      enriches: boolean;
      tables: VersionFacts["tables"];
      files: readonly string[];
      scope: readonly string[];
    };

/**
 * What a version says of its subgraphs, as the backend's VersionSubgraphs
 * reads it.
 *
 * @example
 * readSplit({ format: "ONTOLOGY_FORMAT_AGENT_BUNDLE", definition, stored: [], tables: [], files: [], scope: [] }).kind; // "whole"
 */
export function readSplit(v: VersionFacts): Split {
  if (!v.stored.length || v.format !== "ONTOLOGY_FORMAT_AGENT_BUNDLE")
    return { kind: "whole" };
  const bundle = readAgentBundle(v.definition);
  const { layout } = bundle;
  if (
    layout.kind === "whole" ||
    layout.problems.length > 0 ||
    !bundle.mappings.ok ||
    !bundle.routes.ok ||
    !bundle.enrichments.ok
  )
    return { kind: "unreadable" };
  const mappings = bundle.mappings.value,
    routes = bundle.routes.value,
    homes = layout.homes;
  const members = layout.subgraphs
    .map((s): Member => {
      const own = routes.filter((r) => homes.routes.get(r.name) === s.name);
      return {
        name: s.name,
        description: v.stored.find((x) => x.name === s.name)?.description || "",
        uses: [...s.uses],
        types: [...homes.types]
          .filter(([, h]) => h === s.name)
          .map(([t]) => t)
          .sort(),
        sources: [
          ...new Set(
            mappings
              .filter((m) => homes.mappings.get(m.name) === s.name)
              .flatMap((m) => mappingSource(mappings, m) || []),
          ),
        ].sort(),
        sets: [
          ...new Set(
            own.flatMap((r) =>
              r.documents.kind === "sets" ? r.documents.ids : [],
            ),
          ),
        ].sort(),
        allSets: own.some((r) => r.documents.kind === "all"),
      };
    })
    .sort((a, b) => a.name.localeCompare(b.name));
  return {
    kind: "split",
    members,
    enriches: bundle.enrichments.value.length > 0,
    tables: v.tables,
    files: v.files,
    scope: v.scope,
  };
}

/** A target as a key, to tell two apart. */
export const targetKey = (t: FoundryAccessTarget) =>
  [t.kind, t.connectorId || "", t.table || "", t.documentSetId || ""].join(
    "\u001f",
  );

/** One target subgraphs read (Claims' `by`). */
type Claim = {
  target: FoundryAccessTarget;
  subgraphs: Set<string>;
  // Whether a source not deleted is read in it: only such a target is given.
  // One claimed only by table files deleted since is in no one's hands.
  live: boolean;
};
/**
 * Each target a version's subgraphs read, with the subgraphs whose writers
 * read it; and, by subgraph, how many of its sources resolved to nothing
 * (a table its generation doesn't name, a connector, table file or set
 * deleted).
 */
export type Claims = {
  by: Map<string, Claim>;
  unresolved: Map<string, number>;
};

/**
 * What a workspace has of a version's sources now (sourceaccess.Live and its
 * table files): its live connectors and sets, by id, and the set each table
 * file is in, or was deleted in; undefined for one that never was.
 */
export type Live = {
  connectors: ReadonlySet<string>;
  sets: ReadonlySet<string>;
  fileAt: (
    documentId: string,
  ) => { setId: string; deleted: boolean } | undefined;
};

/**
 * What a split version's subgraphs read (versionReads.claims): a mapping's
 * table, the set a table file is in (`moves`' set for one a change moves,
 * else where it is now), a route's sets, and the scope's live sets for a
 * route reading every set. A source that resolves to nothing is counted
 * unresolved, and gives nothing. The set of a deleted table file stays its
 * subgraph's all the same (Claims.ClaimDeleted): the load still holds the
 * file's rows, which whoever is given the set reads.
 */
export function claimsOf(
  split: Split,
  live: Live,
  moves: ReadonlyMap<string, string> = new Map(),
): Claims {
  const out: Claims = { by: new Map(), unresolved: new Map() };
  if (split.kind !== "split") return out;
  const claim = (
    target: FoundryAccessTarget,
    subgraph: string,
    isLive = true,
  ) => {
    const k = targetKey(target),
      entry = out.by.get(k) || {
        target,
        subgraphs: new Set<string>(),
        live: false,
      };
    entry.subgraphs.add(subgraph);
    entry.live ||= isLive;
    out.by.set(k, entry);
  };
  const unresolve = (subgraph: string) =>
    out.unresolved.set(subgraph, (out.unresolved.get(subgraph) || 0) + 1);
  const claimSet = (set: string, subgraph: string) =>
    live.sets.has(set)
      ? claim({ kind: "KIND_DOCUMENT_SET", documentSetId: set }, subgraph)
      : unresolve(subgraph);
  const tables = new Map(split.tables.map((t) => [t.source, t])),
    files = new Set(split.files);
  for (const m of split.members) {
    for (const src of m.sources) {
      const table = tables.get(src),
        file = files.has(src) ? live.fileAt(src) : undefined;
      if (table && live.connectors.has(table.connectorId))
        claim(
          {
            kind: "KIND_TABLE",
            connectorId: table.connectorId,
            table: table.table,
          },
          m.name,
        );
      else if (table || !file) unresolve(m.name);
      else if (file.deleted) {
        // It is in the set it was deleted in: nothing moves it.
        claim(
          { kind: "KIND_DOCUMENT_SET", documentSetId: file.setId },
          m.name,
          false,
        );
        unresolve(m.name);
      } else claimSet(moves.get(src) ?? file.setId, m.name);
    }
    for (const set of m.sets) claimSet(set, m.name);
    if (m.allSets)
      for (const set of split.scope)
        if (live.sets.has(set)) claimSet(set, m.name);
  }
  return out;
}

const KIND_ORDER: Record<string, number> = {
  KIND_CONNECTOR: 1,
  KIND_TABLE: 2,
  KIND_DOCUMENT_SET: 3,
  KIND_ENRICHMENT: 4,
  KIND_WORKSPACE: 5,
};
/** Targets in the backend's order (access.CompareTargets): by kind, then ids. */
export const compareTargets = (
  a: FoundryAccessTarget,
  b: FoundryAccessTarget,
) =>
  (KIND_ORDER[a.kind || ""] || 0) - (KIND_ORDER[b.kind || ""] || 0) ||
  (a.connectorId || "").localeCompare(b.connectorId || "") ||
  (a.table || "").localeCompare(b.table || "") ||
  (a.documentSetId || "").localeCompare(b.documentSetId || "");

/**
 * What a holder of `held` reads (Claims.Expand): each target a source not
 * deleted is read in, every subgraph claiming it held, sorted.
 *
 * @example
 * // invoices read by billing alone, customers by billing and core:
 * expand(claims, new Set(["billing"])); // [invoices]
 */
export function expand(
  claims: Claims,
  held: ReadonlySet<string>,
): FoundryAccessTarget[] {
  return [...claims.by.values()]
    .filter(
      (e) =>
        e.live &&
        e.subgraphs.size > 0 &&
        [...e.subgraphs].every((s) => held.has(s)),
    )
    .map((e) => e.target)
    .sort(compareTargets);
}

/**
 * What a grant of `subgraph` gives at a current load read at a version
 * whose subgraphs are `split` (undefined for an ontology with no current
 * load), with how many of its sources are gone.
 */
export function stateOf(
  split: Split | undefined,
  claims: Claims,
  subgraph: string,
): { state: FoundrySubgraphGrantState; unresolvedSources: number } {
  const state = (s: FoundrySubgraphGrantState, unresolvedSources = 0) => ({
    state: s,
    unresolvedSources,
  });
  if (!split) return state("FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD");
  if (split.kind === "unreadable")
    return state("FOUNDRY_SUBGRAPH_GRANT_STATE_UNREADABLE");
  if (split.kind === "whole" || !split.members.some((m) => m.name === subgraph))
    return state("FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION");
  const gone = claims.unresolved.get(subgraph) || 0;
  return gone
    ? state("FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED", gone)
    : state("FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE");
}

/** Whether a grant in `state` gives anything (access.Gives). */
export const givesState = (state: FoundrySubgraphGrantState) =>
  state === "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE" ||
  state === "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED";

/**
 * A split version's subgraphs as the access list shows them
 * (versionSubgraphAccess): in name order, each with what it reads alone and
 * what it reads with others, of what grants give.
 */
export function subgraphAccess(
  split: Split,
  claims: Claims,
): FoundryOntologySubgraphAccess[] {
  if (split.kind !== "split") return [];
  const claimed = [...claims.by.values()]
    .filter((e) => e.live)
    .sort((a, b) => compareTargets(a.target, b.target));
  return split.members.map((m) => ({
    name: m.name,
    description: m.description,
    uses: [...m.uses],
    types: [...m.types],
    targets: claimed
      .filter((e) => e.subgraphs.has(m.name) && e.subgraphs.size === 1)
      .map((e) => e.target),
    shared: claimed
      .filter((e) => e.subgraphs.has(m.name) && e.subgraphs.size > 1)
      .map((e) => ({ target: e.target, subgraphs: [...e.subgraphs].sort() })),
  }));
}
