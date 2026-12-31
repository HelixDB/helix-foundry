import type {
  Connector,
  FoundryAccessGain,
  FoundryAccessGrant,
  FoundryAccessLoss,
  FoundryAccessTarget,
  FoundryDocumentSet,
  FoundryLoadAccessInputs,
  FoundryOntologyAccess,
  FoundryOntologySubgraphAccess,
  FoundryPrincipal,
  FoundryPrincipalKind,
  FoundrySourceAudience,
  FoundrySubgraphGrant,
  FoundryTeam,
  ListFoundryAccessResponse,
  ResourceScope,
  WorkspaceMember,
} from "../../../shared/wfe";
import { formatNumber, plural } from "../../kit/util";

// Source grants as Settings › Access and restricted mode read them, pure:
// what a grant gives (Grant, from and to the WFE's targets), the workspace's
// sources as the grants editor lists them (sourceTree), what a load holds
// that grants don't cover (missing, the backend's Grants.Missing), who reads
// what, whether a member can be restricted, where a grantee may go, and the
// connections whose sources' own permissions narrow their grants (Source
// permissions).

/**
 * What one grant gives, as the editor holds it: everything in the workspace
 * (every connector, table and document set, now and later, each as far as
 * its source shares; never People enrichment), a connector (its tables now
 * and later, and the sets it owns), one table of a connector, a document
 * set, or People enrichment. Each kind names exactly what it needs.
 */
export type Grant =
  | { kind: "workspace" }
  | { kind: "connector"; connectorId: string }
  | { kind: "table"; connectorId: string; table: string }
  | { kind: "set"; setId: string }
  | { kind: "enrichment" };

/** The grant of everything in the workspace. */
export const EVERYTHING: Grant = { kind: "workspace" };

/**
 * A grant as a key, unique per grant.
 *
 *     grantKey({ kind: "table", connectorId: "c", table: "t" }) // "table:c:t"
 */
export const grantKey = (g: Grant) =>
  g.kind === "workspace"
    ? "workspace"
    : g.kind === "connector"
      ? `connector:${g.connectorId}`
      : g.kind === "table"
        ? `table:${g.connectorId}:${g.table}`
        : g.kind === "set"
          ? `set:${g.setId}`
          : "enrichment";

/** A WFE target as a Grant; undefined for a kind this build doesn't know, or one missing what its kind names. */
export function grantOf(t: FoundryAccessTarget): Grant | undefined {
  const c = t.connectorId || "",
    table = t.table || "",
    set = t.documentSetId || "";
  switch (t.kind) {
    case "KIND_WORKSPACE":
      return !c && !table && !set ? EVERYTHING : undefined;
    case "KIND_CONNECTOR":
      return c ? { kind: "connector", connectorId: c } : undefined;
    case "KIND_TABLE":
      return c && table ? { kind: "table", connectorId: c, table } : undefined;
    case "KIND_DOCUMENT_SET":
      return set ? { kind: "set", setId: set } : undefined;
    case "KIND_ENRICHMENT":
      return { kind: "enrichment" };
    default:
      return undefined;
  }
}

/** A Grant as the WFE's target. */
export function targetOf(g: Grant): FoundryAccessTarget {
  switch (g.kind) {
    case "workspace":
      return { kind: "KIND_WORKSPACE" };
    case "connector":
      return { kind: "KIND_CONNECTOR", connectorId: g.connectorId };
    case "table":
      return { kind: "KIND_TABLE", connectorId: g.connectorId, table: g.table };
    case "set":
      return { kind: "KIND_DOCUMENT_SET", documentSetId: g.setId };
    case "enrichment":
      return { kind: "KIND_ENRICHMENT" };
  }
}

/** A principal as a key: "KIND_USER:usr_1". */
export const principalKey = (p: FoundryPrincipal) =>
  `${p.kind || "KIND_UNSPECIFIED"}:${p.id || ""}`;

/**
 * The agent's key a link to Settings › Access opens the sources of
 * (`?principal=service_credential:<id>`, paths.keySources): its id, or null
 * for anything else, which opens nothing.
 *
 * @example
 * keyParam("service_credential:sc_1"); // "sc_1"
 * keyParam("user:usr_1"); // null
 * keyParam(null); // null
 */
export function keyParam(raw: string | null): string | null {
  const id = raw?.startsWith("service_credential:")
    ? raw.slice("service_credential:".length)
    : "";
  return id || null;
}

/** The principals grants are for, as the editor names them. */
export type Principal = {
  kind: Exclude<FoundryPrincipalKind, "KIND_UNSPECIFIED">;
  id: string;
};

/** One principal's own grants, in the order they were made, once each. */
export function grantsOf(
  grants: readonly FoundryAccessGrant[],
  principal: Principal,
): Grant[] {
  const key = principalKey(principal);
  const out = new Map<string, Grant>();
  for (const g of grants) {
    if (principalKey(g.principal || {}) !== key) continue;
    const grant = g.target && grantOf(g.target);
    if (grant) out.set(grantKey(grant), grant);
  }
  return [...out.values()];
}

/**
 * A principal's own Usage permission (`workflows` on the wire) as saved: on unless turned off.
 *
 *     workflowsOn({ workflowsOff: [{ kind: "KIND_TEAM", id: "t" }] }, { kind: "KIND_TEAM", id: "t" }) // false
 */
export const workflowsOn = (
  access: ListFoundryAccessResponse,
  principal: Principal,
) =>
  !(access.workflowsOff || []).some(
    (p) => principalKey(p) === principalKey(principal),
  );

/**
 * The teams of a member that have Usage off, which turns it off for the
 * member too, whatever their own says; none for anyone else.
 */
export function workflowsOffBy(
  access: ListFoundryAccessResponse,
  principal: Principal,
): FoundryTeam[] {
  if (principal.kind !== "KIND_USER") return [];
  return (access.teams || []).filter(
    (t) =>
      t.memberUserIds?.includes(principal.id) &&
      !workflowsOn(access, { kind: "KIND_TEAM", id: t.id || "" }),
  );
}

/** Whether a principal's Sync status permission is on, as saved: off unless turned on. */
export const syncStatusOn = (
  access: ListFoundryAccessResponse,
  principal: Principal,
) =>
  (access.syncStatusOn || []).some(
    (p) => principalKey(p) === principalKey(principal),
  );

/**
 * The ontologies a principal is limited to, as saved, those deleted since
 * included; undefined while none limits it. An empty limit reads none.
 *
 *     ontologyLimitOf({ ontologyLimits: [{ principal: key, ontologyIds: ["o"] }] }, key) // ["o"]
 */
export function ontologyLimitOf(
  access: ListFoundryAccessResponse,
  principal: Principal,
): string[] | undefined {
  const limit = (access.ontologyLimits || []).find(
    (l) => principalKey(l.principal || {}) === principalKey(principal),
  );
  return limit && (limit.ontologyIds || []);
}

/**
 * Whether an ontology limit would limit the principal, once it holds
 * sources or not (`holds`): an agent's key, or a member who is restricted
 * or whom those sources restrict. A team's members are limited one by one.
 */
export const limitable = (
  access: ListFoundryAccessResponse,
  principal: Principal,
  holds: boolean,
) =>
  principal.kind === "KIND_SERVICE_CREDENTIAL" ||
  (principal.kind === "KIND_USER" &&
    (holds || !!access.restrictedUserIds?.includes(principal.id)));

/** A principal and, for a member, its teams: whose grants it reads with. */
function readersOf(
  access: ListFoundryAccessResponse,
  principal: Principal,
): Principal[] {
  const teams =
    principal.kind === "KIND_USER"
      ? (access.teams || []).filter((t) =>
          t.memberUserIds?.includes(principal.id),
        )
      : [];
  return [
    principal,
    ...teams.map((t): Principal => ({ kind: "KIND_TEAM", id: t.id || "" })),
  ];
}

/**
 * The grants a principal reads with: its own, and a member's teams' too
 * (a team's members hold its grants), with what their subgraph grants give
 * at each ontology's current load (subgraphTargets), each once.
 */
export function heldGrants(
  access: ListFoundryAccessResponse,
  principal: Principal,
): Grant[] {
  const readers = readersOf(access, principal);
  const all = [
    ...readers.flatMap((p) => grantsOf(access.grants || [], p)),
    ...subgraphTargets(
      access,
      readers.flatMap((p) =>
        subgraphGrantsOf(access.subgraphGrants || [], p).map(refOf),
      ),
    ),
  ];
  return [...new Map(all.map((g) => [grantKey(g), g])).values()];
}

// ---------------------------------------------------------------- subgraphs
//
// A subgraph grant gives a principal one named subgraph of an ontology. It
// is never stored as source grants: at each read the backend expands it into
// the tables and document sets the subgraph's writers read in the version of
// the ontology's current load (FoundryOntologyAccess.subgraphs lists them),
// so it follows the ontology. A source two subgraphs read is given only with
// both: the engine shows a writer whenever its source is visible.

/** One subgraph of one ontology, as a grant names it. */
export type SubgraphRef = { ontologyId: string; subgraph: string };

/**
 * A ref as a key, unique per ref.
 *
 *     subgraphKey({ ontologyId: "o", subgraph: "billing" }) // "o/billing"
 */
export const subgraphKey = (r: SubgraphRef) => `${r.ontologyId}/${r.subgraph}`;

/** A stored subgraph grant's ref. */
export const refOf = (g: FoundrySubgraphGrant): SubgraphRef => ({
  ontologyId: g.ontologyId || "",
  subgraph: g.subgraph || "",
});

/** One principal's own subgraph grants, in the order they were made. */
export const subgraphGrantsOf = (
  rows: readonly FoundrySubgraphGrant[],
  principal: Principal,
): FoundrySubgraphGrant[] =>
  rows.filter(
    (g) => principalKey(g.principal || {}) === principalKey(principal),
  );

/**
 * The subgraph grants a principal reads with: its own, and a member's
 * teams' too, each with the principal that holds it.
 */
export const heldSubgraphGrants = (
  access: ListFoundryAccessResponse,
  principal: Principal,
): FoundrySubgraphGrant[] =>
  readersOf(access, principal).flatMap((p) =>
    subgraphGrantsOf(access.subgraphGrants || [], p),
  );

/**
 * What a subgraph grant gives now, as its state names it: `active`, as
 * granted; `unresolved`, in part, `sources` of what it reads being gone;
 * and, giving nothing, `no_current_load`, `not_in_version` (the current
 * load's version lacks the subgraph: it applies again once a version that
 * has it is current) and `unreadable`. A state this build doesn't know
 * reads as `unreadable`: it gives nothing.
 */
export type SubgraphGrantState =
  | { kind: "active" }
  | { kind: "unresolved"; sources: number }
  | { kind: "no_current_load" }
  | { kind: "not_in_version" }
  | { kind: "unreadable" };

/**
 * A stored subgraph grant's state.
 *
 *     grantState({ state: "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED", unresolvedSources: 2 }) // { kind: "unresolved", sources: 2 }
 *     grantState({}) // { kind: "unreadable" }
 */
export function grantState(row: FoundrySubgraphGrant): SubgraphGrantState {
  switch (row.state) {
    case "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE":
      return { kind: "active" };
    case "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED":
      return {
        kind: "unresolved",
        sources: Math.max(1, row.unresolvedSources || 0),
      };
    case "FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD":
      return { kind: "no_current_load" };
    case "FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION":
      return { kind: "not_in_version" };
    default:
      return { kind: "unreadable" };
  }
}

/** Whether a grant in `state` gives anything. */
export const gives = (state: SubgraphGrantState) =>
  state.kind === "active" || state.kind === "unresolved";

/**
 * A subgraph grant's state in words, `ontology` its ontology's name.
 *
 *     grantStateText({ kind: "unresolved", sources: 2 }, { subgraph: "billing" }, "Customer contracts")
 *     // "Applies in part: 2 sources it reads are gone"
 *     grantStateText({ kind: "not_in_version" }, { subgraph: "billing" }, "Customer contracts")
 *     // "Not applied: its current load has no billing"
 */
export function grantStateText(
  state: SubgraphGrantState,
  row: { subgraph?: string },
  ontology: string,
): string {
  switch (state.kind) {
    case "active":
      return "Applies";
    case "unresolved":
      return `Applies in part: ${plural(state.sources, "source it reads is", "sources it reads are")} gone`;
    case "no_current_load":
      return `Not applied: ${ontology} has no current load`;
    case "not_in_version":
      return `Not applied: its current load has no ${row.subgraph || "such subgraph"}`;
    case "unreadable":
      return "Not applied: this version’s subgraphs can’t be read";
  }
}

/**
 * The names `held` reach through `uses`, held ones included, among the
 * ontology's subgraphs: what granting them with "Also grant the subgraphs
 * it uses" gives. A name the ontology doesn't list is left out.
 */
function usesClosure(
  ontology: FoundryOntologyAccess,
  held: ReadonlySet<string>,
): Set<string> {
  const by = new Map((ontology.subgraphs || []).map((s) => [s.name || "", s]));
  const out = new Set<string>();
  const visit = (name: string) => {
    if (out.has(name) || !by.has(name)) return;
    out.add(name);
    for (const used of by.get(name)!.uses || []) visit(used);
  };
  for (const name of held) visit(name);
  return out;
}

/**
 * What granting `held`, subgraphs of one ontology, would give, as the
 * backend expands it at the ontology's current load: `granted`, the names
 * granted (with every subgraph they use, through any number of `uses`, when
 * `alsoUses`), sorted; `reaches`, the sources they give (each a subgraph's
 * own, or one shared with others when every subgraph sharing it is
 * granted); `needs`, each shared source they don't give, with the subgraphs
 * it also needs; `missingUses`, the subgraphs those granted use and aren't
 * granted, sorted. A name the ontology doesn't list gives nothing.
 *
 *     subgraphChoice(contracts, new Set(["billing"]), false)
 *     // { granted: ["billing"], reaches: [Stripe's invoices], needs: [], missingUses: ["core"] }
 */
export function subgraphChoice(
  ontology: FoundryOntologyAccess,
  held: ReadonlySet<string>,
  alsoUses: boolean,
): {
  granted: string[];
  reaches: FoundryAccessTarget[];
  needs: { target: FoundryAccessTarget; missing: string[] }[];
  missingUses: string[];
} {
  const listed = new Set((ontology.subgraphs || []).map((s) => s.name || ""));
  const reached = usesClosure(ontology, held),
    granted = alsoUses
      ? reached
      : new Set([...held].filter((n) => listed.has(n)));
  const reaches = new Map<string, FoundryAccessTarget>(),
    needs = new Map<
      string,
      { target: FoundryAccessTarget; missing: string[] }
    >();
  for (const s of ontology.subgraphs || []) {
    if (!granted.has(s.name || "")) continue;
    for (const t of s.targets || []) reaches.set(targetKey(t), t);
    for (const shared of s.shared || []) {
      const t = shared.target || {},
        missing = (shared.subgraphs || []).filter((n) => !granted.has(n));
      if (missing.length) needs.set(targetKey(t), { target: t, missing });
      else reaches.set(targetKey(t), t);
    }
  }
  return {
    granted: [...granted].sort(),
    reaches: [...reaches.values()],
    needs: [...needs.values()],
    missingUses: [...reached].filter((n) => !granted.has(n)).sort(),
  };
}

/** A target as a key, to tell two apart. */
const targetKey = (t: FoundryAccessTarget) =>
  [t.kind, t.connectorId || "", t.table || "", t.documentSetId || ""].join(
    "\u001f",
  );

/**
 * What subgraph grants `refs` give together at each ontology's current
 * load, as grants: each ontology's refs held together (a source two of its
 * subgraphs read needs both), each source once. A ref of an ontology with
 * no current load, or of a subgraph its current load's version lacks,
 * gives nothing.
 */
export function subgraphTargets(
  access: ListFoundryAccessResponse,
  refs: readonly SubgraphRef[],
): Grant[] {
  const held = new Map<string, Set<string>>();
  for (const r of refs)
    held.set(
      r.ontologyId,
      (held.get(r.ontologyId) || new Set()).add(r.subgraph),
    );
  const out = (access.ontologies || []).flatMap((o) => {
    const names = held.get(o.ontologyId || "");
    return names ? subgraphChoice(o, names, false).reaches : [];
  });
  return [
    ...new Map(
      out.flatMap((t) => {
        const g = grantOf(t);
        return g ? [[grantKey(g), g] as const] : [];
      }),
    ).values(),
  ];
}

/** Whether `grants` hold everything in the workspace. */
export const holdsEverything = (grants: readonly Grant[]) =>
  grants.some((g) => g.kind === "workspace");

/**
 * The targets to save for `grants`: once each, without a table or a set
 * its connector's grant already covers (`owners` gives the connector that
 * owns a set, if one does), and with everything in the workspace, only that
 * and People enrichment.
 *
 *     targetsOf([EVERYTHING, { kind: "connector", connectorId: "c" }, { kind: "enrichment" }], new Map())
 *     // [{ kind: "KIND_WORKSPACE" }, { kind: "KIND_ENRICHMENT" }]
 */
export function targetsOf(
  grants: readonly Grant[],
  owners: ReadonlyMap<string, string>,
): FoundryAccessTarget[] {
  if (holdsEverything(grants))
    return [
      EVERYTHING,
      ...grants.filter((g) => g.kind === "enrichment").slice(0, 1),
    ].map(targetOf);
  const connectors = new Set(
    grants.flatMap((g) => (g.kind === "connector" ? [g.connectorId] : [])),
  );
  const kept = grants.filter((g) =>
    g.kind === "table"
      ? !connectors.has(g.connectorId)
      : g.kind === "set"
        ? !connectors.has(owners.get(g.setId) || "")
        : true,
  );
  return [...new Map(kept.map((g) => [grantKey(g), g])).values()].map(targetOf);
}

// ---------------------------------------------------------------- the sources

/** A connection of the grants editor: its tables and the sets it owns. */
export type SourceConnection = {
  id: string;
  name: string;
  kind: string;
  tables: string[];
  sets: { id: string; name: string }[];
};
/**
 * The workspace's sources as the grants editor lists them: each connection
 * with its synced tables and the sets its syncs write, then the sets people
 * made. A set whose connection is gone is listed with the others.
 */
export type SourceTree = {
  connections: SourceConnection[];
  sets: { id: string; name: string }[];
};

export function sourceTree(
  connectors: readonly Connector[],
  sets: readonly FoundryDocumentSet[],
): SourceTree {
  const ids = new Set(connectors.map((c) => c.id));
  const owned = (id: string) =>
    sets
      .filter((s) => s.connector?.connectorId === id)
      .map((s) => ({ id: s.id, name: s.name || s.id }));
  return {
    connections: connectors.map((c) => ({
      id: c.id,
      name: c.name || c.kind,
      kind: c.kind,
      tables: (c.tables || []).map((t) => t.name),
      sets: owned(c.id),
    })),
    sets: sets
      .filter((s) => !ids.has(s.connector?.connectorId || ""))
      .map((s) => ({ id: s.id, name: s.name || s.id })),
  };
}

/** Each connector-owned set's connector, by set id. */
export const setOwners = (sets: readonly FoundryDocumentSet[]) =>
  new Map(
    sets.flatMap((s) =>
      s.connector?.connectorId ? [[s.id, s.connector.connectorId]] : [],
    ),
  );

/**
 * How the editor shows one source given the grants chosen: chosen, or
 * covered by its connection's grant (shown chosen, and not to be changed
 * on its own), or neither. Everything in the workspace leaves each source
 * off, to be chosen in its place (toggle).
 */
export type SourceState = "chosen" | "covered" | "off";
export function sourceState(
  chosen: readonly Grant[],
  source: Grant,
  owner = "",
): SourceState {
  const keys = new Set(chosen.map(grantKey));
  const connector =
    source.kind === "table"
      ? source.connectorId
      : source.kind === "set"
        ? owner
        : "";
  if (
    connector &&
    keys.has(grantKey({ kind: "connector", connectorId: connector }))
  )
    return "covered";
  return keys.has(grantKey(source)) ? "chosen" : "off";
}

/**
 * `chosen` with `source` turned on or off. Everything in the workspace and
 * the sources it gives replace each other: choosing it drops every
 * connector, table and set chosen, and choosing one of those drops it.
 * People enrichment stays as it is either way.
 *
 *     toggle([{ kind: "set", setId: "s" }, { kind: "enrichment" }], EVERYTHING) // [{ kind: "enrichment" }, EVERYTHING]
 *     toggle([EVERYTHING], { kind: "set", setId: "s" }) // [{ kind: "set", setId: "s" }]
 */
export function toggle(chosen: readonly Grant[], source: Grant): Grant[] {
  const key = grantKey(source);
  if (chosen.some((g) => grantKey(g) === key))
    return chosen.filter((g) => grantKey(g) !== key);
  if (source.kind === "enrichment") return [...chosen, source];
  return [
    ...chosen.filter((g) =>
      source.kind === "workspace"
        ? g.kind === "enrichment"
        : g.kind !== "workspace",
    ),
    source,
  ];
}

// ---------------------------------------------------------------- coverage

/** What of a load the grants don't cover (the backend's Grants.Missing). */
export type Missing = {
  tables: { connectorId: string; table: string }[];
  // A set's id "" is a document in no set, which nothing covers.
  sets: { setId: string; connectorId: string }[];
  enrichment: boolean;
  // The load holds what no grant covers: loading again makes it shareable.
  uncoverable: boolean;
};

/**
 * What of `inputs` `grants` leave out: a table neither its connector nor
 * itself is granted, a set neither itself nor its owning connector is,
 * People enrichment, and whether the load holds what nothing covers.
 * Everything in the workspace gives every table and every set, but never
 * People enrichment or a document in no set.
 *
 *     missing([{ kind: "connector", connectorId: "c" }], {
 *       tables: [{ connectorId: "c", table: "t" }],
 *     }) // { tables: [], sets: [], enrichment: false, uncoverable: false }
 */
export function missing(
  grants: readonly Grant[],
  inputs: FoundryLoadAccessInputs,
): Missing {
  const keys = new Set(grants.map(grantKey)),
    everything = keys.has("workspace");
  const connector = (id: string) =>
    everything ||
    (!!id && keys.has(grantKey({ kind: "connector", connectorId: id })));
  return {
    tables: (inputs.tables || [])
      .map((t) => ({ connectorId: t.connectorId || "", table: t.table || "" }))
      .filter(
        (t) =>
          !connector(t.connectorId) &&
          !keys.has(grantKey({ kind: "table", ...t })),
      ),
    sets: (inputs.documentSets || [])
      .map((s) => ({
        setId: s.documentSetId || "",
        connectorId: s.connectorId || "",
      }))
      .filter(
        (s) =>
          !s.setId ||
          !(
            keys.has(grantKey({ kind: "set", setId: s.setId })) ||
            connector(s.connectorId)
          ),
      ),
    enrichment: !!inputs.enrichment && !keys.has("enrichment"),
    uncoverable: !!inputs.uncoverable,
  };
}

/** Whether nothing is missing: the grants cover the load. */
export const covered = (m: Missing) =>
  !m.tables.length && !m.sets.length && !m.enrichment && !m.uncoverable;

/**
 * Whether `grants` hold anything of `inputs` (the backend's Grants.Reaches), so
 * whoever holds them reads that part of the load. Nothing of a load that holds
 * what nothing covers: loading it again makes it shareable.
 *
 *     holdsAny([{ kind: "set", setId: "s" }], {
 *       tables: [{ connectorId: "c", table: "t" }],
 *       documentSets: [{ documentSetId: "s" }],
 *     }) // true
 */
export function holdsAny(
  grants: readonly Grant[],
  inputs: FoundryLoadAccessInputs,
): boolean {
  if (inputs.uncoverable) return false;
  const m = missing(grants, inputs);
  return (
    m.tables.length < (inputs.tables || []).length ||
    m.sets.length < (inputs.documentSets || []).length ||
    (!!inputs.enrichment && !m.enrichment)
  );
}

/** Names of what a page lists: connections, their tables' sets, ontologies. */
export type Names = {
  connection: (id: string) => string;
  set: (id: string) => string;
};

/**
 * What is missing, in words, one item a line: "Stripe › invoices", a set's
 * label, "People enrichment", "A document in no set"; a load nothing can
 * cover is "Load again to share" alone.
 */
export function missingText(m: Missing, names: Names): string[] {
  if (m.uncoverable) return ["Load again to share"];
  return [
    ...m.tables.map((t) => `${names.connection(t.connectorId)} › ${t.table}`),
    ...m.sets.map((s) =>
      s.setId ? names.set(s.setId) : "A document in no set",
    ),
    ...(m.enrichment ? ["People enrichment"] : []),
  ];
}

/**
 * What a principal reads of an ontology through its grants: all of it, the
 * part they hold, or nothing; and what they leave out.
 */
export type Reading = {
  ontologyId: string;
  reach: "all" | "part" | "none";
  missing: Missing;
};
/**
 * Each ontology with a current load, as `grants` see it: those they cover
 * first, then those they hold part of, then the rest, each group in the list's
 * order. The WFE's word for `principal` settles what the inputs can't say (a
 * decision whose documents weren't recorded leaves the rest readable), and
 * an ontology its limit leaves out is left out here.
 */
export function readings(
  access: ListFoundryAccessResponse,
  given: readonly Grant[],
  principal?: Principal,
  subgraphs: readonly SubgraphRef[] = [],
): Reading[] {
  // Subgraph grants give their sources wherever any ontology reads them.
  const grants = [...given, ...subgraphTargets(access, subgraphs)];
  const limit = principal && ontologyLimitOf(access, principal);
  const within = (access.ontologies || []).filter(
    (o) => !limit || limit.includes(o.ontologyId || ""),
  );
  const all = within.map((o): Reading => {
    const lacks = missing(grants, o.inputs || {});
    const told =
      !!principal &&
      !!o.partialReaders?.some(
        (p) => principalKey(p) === principalKey(principal),
      );
    return {
      ontologyId: o.ontologyId || "",
      reach: covered(lacks)
        ? "all"
        : told || holdsAny(grants, o.inputs || {})
          ? "part"
          : "none",
      missing: lacks,
    };
  });
  return (["all", "part", "none"] as const).flatMap((reach) =>
    all.filter((r) => r.reach === reach),
  );
}

/**
 * The line of what a principal reads: all of some ontologies, part of others.
 *
 *     readsText([{ ontologyId: "a", reach: "all", missing }, { ontologyId: "b", reach: "part", missing }], (o) => o) // "Reads a, part of b"
 */
export function readsText(
  reading: readonly Reading[],
  name: (ontologyId: string) => string,
): string {
  const all = reading.filter((r) => r.reach === "all"),
    part = reading.filter((r) => r.reach === "part");
  return all.length || part.length
    ? `Reads ${[
        ...all.map((r) => name(r.ontologyId)),
        ...part.map((r) => `part of ${name(r.ontologyId)}`),
      ].join(", ")}`
    : "Reads nothing yet";
}

// ---------------------------------------------------------------- losses

/**
 * Who stops reading which ontology after a change, one line per principal:
 * "Eve Adler: Customer contracts, Renewals (keeps the part their sources
 * hold)", in the order the WFE lists them; then a line for each subgraph
 * grant that stops applying, "Alan Turing stops reading billing of Customer
 * contracts: the version it changes to has no billing, or its subgraphs
 * can’t be read" (the WFE's loss says neither which, and the change hasn't
 * happened yet), which also says why that principal stops reading that
 * ontology (it isn't named twice).
 */
export function lossLines(
  losses: readonly FoundryAccessLoss[],
  principalName: (p: FoundryPrincipal) => string,
  ontologyName: (id: string) => string,
): string[] {
  const bySubgraph = losses.flatMap((l) =>
    l.subgraph?.subgraph
      ? [
          {
            principal: l.principal || {},
            ontologyId: l.ontologyId || "",
            name: l.subgraph.subgraph,
            ontology: l.subgraph.ontologyId || l.ontologyId || "",
          },
        ]
      : [],
  );
  const explained = new Set(
    bySubgraph.map((l) => `${principalKey(l.principal)}\u001f${l.ontologyId}`),
  );
  const by = new Map<string, { p: FoundryPrincipal; ontologies: string[] }>();
  for (const l of losses) {
    const p = l.principal || {},
      k = principalKey(p);
    if (
      l.subgraph?.subgraph ||
      explained.has(`${k}\u001f${l.ontologyId || ""}`)
    )
      continue;
    const entry = by.get(k) || { p, ontologies: [] };
    const name = `${ontologyName(l.ontologyId || "")}${l.keepsPart ? " (keeps the part their sources hold)" : ""}`;
    if (!entry.ontologies.includes(name)) entry.ontologies.push(name);
    by.set(k, entry);
  }
  const subgraphLines = bySubgraph.map(
    (l) =>
      `${principalName(l.principal)} stops reading ${l.name} of ${ontologyName(l.ontology)}: the version it changes to has no ${l.name}, or its subgraphs can’t be read`,
  );
  return [
    ...[...by.values()].map(
      (e) => `${principalName(e.p)}: ${e.ontologies.join(", ")}`,
    ),
    ...[...new Set(subgraphLines)],
  ];
}

/**
 * Whom a change gives more through a subgraph grant, one line each: "Alan
 * Turing will also read invoices_2024 through billing of Customer
 * contracts", a table by its name, a set by `names.set`.
 */
export function gainLines(
  gains: readonly FoundryAccessGain[],
  principalName: (p: FoundryPrincipal) => string,
  ontologyName: (id: string) => string,
  names: Names,
): string[] {
  return gains.flatMap((g) =>
    g.added?.length
      ? [
          `${principalName(g.principal || {})} will also read ${listNames(g.added.map((t) => targetWord(t, names)))} through ${g.subgraph?.subgraph || "a subgraph"} of ${ontologyName(g.subgraph?.ontologyId || "")}`,
        ]
      : [],
  );
}

/**
 * A source in a word: a table by its name, a set or a connection by
 * `names`, else People enrichment.
 *
 *     targetWord({ kind: "KIND_TABLE", connectorId: "c", table: "invoices" }, names) // "invoices"
 */
export function targetWord(t: FoundryAccessTarget, names: Names): string {
  switch (t.kind) {
    case "KIND_TABLE":
      return t.table || "a table";
    case "KIND_DOCUMENT_SET":
      return names.set(t.documentSetId || "");
    case "KIND_CONNECTOR":
      return names.connection(t.connectorId || "");
    case "KIND_WORKSPACE":
      return "everything in the workspace";
    default:
      return "People enrichment";
  }
}

/**
 * Names as a sentence joins them, without a serial comma.
 *
 *     joinAnd(["Customer", "Contract"]) // "Customer and Contract"
 *     joinAnd(["a", "b", "c"]) // "a, b and c"
 */
export const joinAnd = (names: readonly string[]) =>
  names.length > 1
    ? `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`
    : names[0] || "";

// ---------------------------------------------------------------- the grant dialog's subgraphs
//
// The grants editor's "By subgraph" section: each ontology whose current
// load is read at a version with subgraphs offers them one by one, while
// granting by subgraph is on; every subgraph grant the principal holds
// lists with what it gives, whatever the flag, and can be taken away.

/**
 * Whether the editor shows its "By subgraph" section for `principal`: it
 * holds a subgraph grant, or an ontology offers subgraphs (its current
 * load's version has them) or could once loaded (`splitVersion`).
 */
export const showsSubgraphs = (
  access: ListFoundryAccessResponse,
  principal: Principal,
) =>
  subgraphGrantsOf(access.subgraphGrants || [], principal).length > 0 ||
  (access.ontologies || []).some(
    (o) => (o.subgraphs || []).length > 0 || !!o.splitVersion,
  );

/**
 * The refs a save sends: those picked, and, for each picked one whose
 * "Also grant the subgraphs it uses" is ticked (`alsoUses`, by
 * subgraphKey), every subgraph it uses, through any number of `uses`,
 * among those its ontology lists; each once, picks first.
 *
 *     effectiveRefs(access, [billing], new Set(["o/billing"])) // [billing, core]
 */
export function effectiveRefs(
  access: ListFoundryAccessResponse,
  picks: readonly SubgraphRef[],
  alsoUses: ReadonlySet<string>,
): SubgraphRef[] {
  const out = new Map(picks.map((r) => [subgraphKey(r), r]));
  for (const r of picks) {
    if (!alsoUses.has(subgraphKey(r))) continue;
    const o = (access.ontologies || []).find(
      (x) => x.ontologyId === r.ontologyId,
    );
    if (!o) continue;
    for (const name of [...usesClosure(o, new Set([r.subgraph]))].sort()) {
      const used = { ontologyId: r.ontologyId, subgraph: name };
      if (!out.has(subgraphKey(used))) out.set(subgraphKey(used), used);
    }
  }
  return [...out.values()];
}

/**
 * Whether two lists of refs grant the same, in any order.
 *
 *     sameRefs([a, b], [b, a]) // true
 */
export const sameRefs = (
  a: readonly SubgraphRef[],
  b: readonly SubgraphRef[],
) => {
  const keys = (rs: readonly SubgraphRef[]) =>
    [...new Set(rs.map(subgraphKey))].sort().join("\u001f");
  return keys(a) === keys(b);
};

/**
 * What a subgraph reads, in words: its own sources, then those it shares,
 * "Reads: invoices, General"; "Reads nothing yet" for none.
 */
export function subgraphReadsText(
  s: FoundryOntologySubgraphAccess,
  names: Names,
): string {
  const words = [
    ...(s.targets || []),
    ...(s.shared || []).flatMap((x) => (x.target ? [x.target] : [])),
  ].map((t) => targetWord(t, names));
  return words.length ? `Reads: ${listNames(words)}` : "Reads nothing yet";
}

/**
 * The callout under a picked subgraph that uses others not granted with
 * it: what they see without them, written over its `uses` and their
 * types; null when it uses none, or every one it uses is `granted`.
 *
 *     usesCallout(contracts, "billing", new Set(["billing"]))
 *     // { title: "Billing uses core",
 *     //   text: "Without core, they see billing’s Invoice but not the Contract and Customer it links to, and no links between them." }
 */
export function usesCallout(
  ontology: FoundryOntologyAccess,
  name: string,
  granted: ReadonlySet<string>,
): { title: string; text: string } | null {
  const by = new Map((ontology.subgraphs || []).map((s) => [s.name || "", s]));
  const own = by.get(name);
  if (!own) return null;
  const without = [...usesClosure(ontology, new Set([name]))]
    .filter((n) => n !== name && !granted.has(n))
    .sort();
  if (!without.length) return null;
  const them = joinAnd(without),
    types = own.types || [],
    theirs = without.flatMap((n) => by.get(n)?.types || []);
  const sees = types.length ? `${name}’s ${joinAnd(types)}` : name;
  const lacks = theirs.length
    ? ` but not the ${joinAnd(theirs)} ${types.length > 1 ? "they link" : "it links"} to, and no links between them`
    : `, and no links to ${them}`;
  return {
    title: `${name.charAt(0).toUpperCase()}${name.slice(1)} uses ${them}`,
    text: `Without ${them}, they see ${sees}${lacks}.`,
  };
}

/**
 * A source a picked subgraph shares, in words, while a subgraph sharing
 * it isn't granted: "invoices is also read by core: they read it only with
 * core too."
 */
export function sharedNeedText(
  need: { target: FoundryAccessTarget; missing: readonly string[] },
  names: Names,
): string {
  const by = joinAnd(need.missing);
  return `${targetWord(need.target, names)} is also read by ${by}: they read it only with ${by} too.`;
}

/**
 * The other ontologies whose current loads read any of `targets`: a table
 * or set a subgraph grant gives is readable wherever it is read. In the
 * list's order, `ontologyId` left out.
 */
export function alsoReadableIn(
  access: ListFoundryAccessResponse,
  ontologyId: string,
  targets: readonly FoundryAccessTarget[],
): string[] {
  const tables = new Set(
      targets.flatMap((t) =>
        t.kind === "KIND_TABLE" ? [`${t.connectorId}\u001f${t.table}`] : [],
      ),
    ),
    sets = new Set(
      targets.flatMap((t) =>
        t.kind === "KIND_DOCUMENT_SET" ? [t.documentSetId || ""] : [],
      ),
    );
  return (access.ontologies || [])
    .filter(
      (o) =>
        o.ontologyId !== ontologyId &&
        ((o.inputs?.tables || []).some((t) =>
          tables.has(`${t.connectorId}\u001f${t.table}`),
        ) ||
          (o.inputs?.documentSets || []).some(
            (s) => !!s.documentSetId && sets.has(s.documentSetId),
          )),
    )
    .map((o) => o.ontologyId || "");
}

/**
 * A principal's own subgraph grants in one line for the lists, by
 * ontology, one that gives nothing marked: "By subgraph: billing and core
 * of Contracts by area"; "" for none.
 *
 *     subgraphGrantsLine([billingActive, coreNotInVersion], name)
 *     // "By subgraph: billing and core (not applied) of Contracts by area"
 */
export function subgraphGrantsLine(
  rows: readonly FoundrySubgraphGrant[],
  ontologyName: (id: string) => string,
): string {
  const by = new Map<string, string[]>();
  for (const r of rows) {
    const o = r.ontologyId || "";
    by.set(o, [
      ...(by.get(o) || []),
      `${r.subgraph || ""}${gives(grantState(r)) ? "" : " (not applied)"}`,
    ]);
  }
  return by.size
    ? `By subgraph: ${[...by].map(([o, names]) => `${joinAnd(names)} of ${ontologyName(o)}`).join("; ")}`
    : "";
}

/**
 * Who holds each subgraph of one ontology, for the Ontologies list: "By
 * subgraph: billing (Alan Turing, Support agent), core (Alan Turing)", in
 * name order; "" when none is granted.
 */
export function subgraphHoldersLine(
  rows: readonly FoundrySubgraphGrant[],
  ontologyId: string,
  principalName: (p: FoundryPrincipal) => string,
): string {
  const by = new Map<string, string[]>();
  for (const r of rows.filter((r) => r.ontologyId === ontologyId)) {
    const name = r.subgraph || "";
    by.set(name, [...(by.get(name) || []), principalName(r.principal || {})]);
  }
  return by.size
    ? `By subgraph: ${[...by]
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([name, who]) => `${name} (${who.join(", ")})`)
        .join(", ")}`
    : "";
}

// ---------------------------------------------------------------- members

const reaches = (s?: ResourceScope) => !!s?.mode && s.mode !== "none";

/**
 * Whether a member writes a project or queries its databases, so reads them
 * outside Foundry, whatever grants say.
 */
export function holdsRawAccess(m: WorkspaceMember) {
  const a = m.projectAccess;
  return reaches(a?.write) || reaches(a?.queryRead) || reaches(a?.queryWrite);
}

/**
 * Whether a member can be restricted to what grants give, else why not:
 * owners and admins see everything, and a member who holds raw access reads
 * the databases outside Foundry.
 */
export function restrictable(
  m: WorkspaceMember,
): { ok: true } | { ok: false; why: string } {
  if (m.role === "WORKSPACE_ROLE_OWNER" || m.role === "WORKSPACE_ROLE_ADMIN")
    return { ok: false, why: "Owners and admins see everything." };
  return holdsRawAccess(m)
    ? {
        ok: false,
        why: "Writes a project or queries its databases outside Foundry. Take that away in the Helix dashboard first.",
      }
    : { ok: true };
}

/** The team a principal is, if it is one of the workspace's. */
const teamOf = (access: ListFoundryAccessResponse, principal: Principal) =>
  principal.kind === "KIND_TEAM"
    ? (access.teams || []).find((t) => t.id === principal.id)
    : undefined;

/** A plain member with raw access, whom grants can't confine (the backend's unconfinable). */
const unconfinable = (m: WorkspaceMember) =>
  m.role === "WORKSPACE_ROLE_MEMBER" && holdsRawAccess(m);

/**
 * Who saving sources for this principal would restrict, as people: a member
 * given sources, or a team's members, while not restricted yet. An owner or
 * admin on a team stays as they are, and a synced team leaves out the plain
 * members with raw access rather than restricting them (`leftOutBy`).
 */
export function newlyRestricted(
  access: ListFoundryAccessResponse,
  people: readonly WorkspaceMember[],
  principal: Principal,
): WorkspaceMember[] {
  const team = teamOf(access, principal),
    reached = (id: string) =>
      principal.kind === "KIND_USER"
        ? id === principal.id
        : !!team?.memberUserIds?.includes(id);
  return people.filter(
    (m) =>
      m.role === "WORKSPACE_ROLE_MEMBER" &&
      reached(m.user?.id || "") &&
      !access.restrictedUserIds?.includes(m.user?.id || "") &&
      !(team?.directory && unconfinable(m)),
  );
}

/**
 * Whether `chosen` gives what `saved` doesn't (the backend's Grants.Holds):
 * only that has to confine whoever holds it (the backend checks the grantee
 * then), as taking sources away is always allowed. A table its saved
 * connector covers is nothing new, nor is any connector, table or set once
 * everything in the workspace is saved.
 *
 *     addsSources([{ kind: "connector", connectorId: "c" }], [{ kind: "table", connectorId: "c", table: "t" }]) // false
 *     addsSources([EVERYTHING], [{ kind: "enrichment" }]) // true
 */
export function addsSources(
  saved: readonly Grant[],
  chosen: readonly Grant[],
): boolean {
  const held = new Set(saved.map(grantKey));
  return chosen.some(
    (g) =>
      !held.has(grantKey(g)) &&
      !(
        held.has("workspace") &&
        (g.kind === "connector" || g.kind === "table" || g.kind === "set")
      ) &&
      !(
        g.kind === "table" &&
        held.has(grantKey({ kind: "connector", connectorId: g.connectorId }))
      ),
  );
}

// ---------------------------------------------------------------- directory teams

/**
 * The directory a synced team follows, as the words about it name it ("Okta",
 * else "your directory"); undefined for a team made by hand.
 */
export const syncedFrom = (team: FoundryTeam): string | undefined =>
  team.directory ? team.directory.provider || "your directory" : undefined;

/**
 * Whom giving a synced team sources leaves out, as people: its plain members
 * with raw access, whom its grants can't confine. They come off the team
 * (`directory.leftOutUserIds`) instead of the save being refused, as it is for
 * a team made by hand, which leaves out no one.
 */
export function leftOutBy(
  access: ListFoundryAccessResponse,
  people: readonly WorkspaceMember[],
  principal: Principal,
): WorkspaceMember[] {
  const team = teamOf(access, principal);
  if (!team?.directory) return [];
  return people.filter(
    (m) => team.memberUserIds?.includes(m.user?.id || "") && unconfinable(m),
  );
}

/**
 * What a synced team says of whom it left out: "Left out: Alan Turing, who
 * writes a project or queries its databases outside Foundry, so the team’s
 * sources can’t confine them."; nothing for no one.
 */
export function leftOutText(names: readonly string[]): string {
  if (!names.length) return "";
  const one = names.length === 1;
  return `Left out: ${names.join(", ")}, who ${one ? "writes a project or queries its" : "write a project or query its"} databases outside Foundry, so the team’s sources can’t confine them.`;
}

/**
 * The plain members who are restricted and hold no sources, their own or a
 * team's, so read nothing in Foundry: leaving a synced team that held sources
 * keeps them restricted, and lifting it is the workspace's to do.
 */
export function restrictedHoldingNothing(
  access: ListFoundryAccessResponse,
  people: readonly WorkspaceMember[],
): WorkspaceMember[] {
  const restricted = new Set(access.restrictedUserIds || []);
  return people.filter((m) => {
    const id = m.user?.id || "";
    const p: Principal = { kind: "KIND_USER", id };
    return (
      m.role === "WORKSPACE_ROLE_MEMBER" &&
      restricted.has(id) &&
      heldGrants(access, p).length === 0 &&
      // A subgraph grant holds them even while it gives nothing.
      heldSubgraphGrants(access, p).length === 0
    );
  });
}

// ---------------------------------------------------------------- restricted mode

/**
 * Where a grantee (a member restricted to what grants give) goes instead
 * of `pathname`, or undefined where it may stay: Ask, its ontologies'
 * overviews, the read-only pages of their shared loads (Records, an
 * entity's page and a document's view) and, with its Usage permission
 * (`workflows`), their Usage pages (old `/ontology/<id>/workflows` links too, which
 * redirect there), and Founder in Slack (/data/slack, and /settings/slack,
 * which goes there), where they see the install and unlink their own Slack
 * account. Connectors' other pages, Settings' tabs,
 * agents (people's alone, under `/agents` and the old `/workflows` and
 * `/automations`)
 * and making an ontology open Ask; the Explorer's graph opens Records, and
 * an ontology's other pages its overview.
 *
 *     granteeRedirect("/data/connections/c") // "/ask"
 *     granteeRedirect("/explore/o") // "/explore/o/records"
 *     granteeRedirect("/ontology/o/loads/l") // "/ontology/o"
 *     granteeRedirect("/ontology/o/usage/w", true) // undefined
 *     granteeRedirect("/ontology/o/usage/w") // "/ontology/o"
 *     granteeRedirect("/agents/a") // "/ask"
 *     granteeRedirect("/data/slack") // undefined
 *     granteeRedirect("/settings/slack") // undefined
 *     granteeRedirect("/settings/threads") // undefined
 *     granteeRedirect("/settings/members") // "/ask"
 *     granteeRedirect("/oauth/authorize") // undefined: only owners and admins connect apps, it says
 */
export function granteeRedirect(
  pathname: string,
  workflows = false,
): string | undefined {
  const [first = "", second, third, fourth] = pathname
    .split("/")
    .filter(Boolean);
  switch (first) {
    case "":
    case "ask":
      return undefined;
    case "ontology":
      if (second === "new" || second === "sample") return "/ask";
      return third === undefined ||
        (third === "documents" && fourth) ||
        ((third === "usage" || third === "workflows") && workflows)
        ? undefined
        : `/ontology/${second}`;
    case "explore":
      return second === undefined ||
        third === "records" ||
        (third === "entities" && fourth)
        ? undefined
        : `/explore/${second}/records`;
    case "settings":
      // Its own Slack link, and the Personal pages: the theme and how its
      // threads settle are a grantee's own.
      return (second === "slack" ||
        second === "appearance" ||
        second === "threads") &&
        third === undefined
        ? undefined
        : "/ask";
    // A partner app's consent page says that only owners and admins
    // connect apps.
    case "oauth":
      return undefined;
    case "data":
      // Its own Slack link, and the Personal pages: the theme and how its
      // threads settle are a grantee's own.
      return (second === "slack" ||
        second === "appearance" ||
        second === "threads") &&
        third === undefined
        ? undefined
        : "/ask";
    case "agents":
    case "workflows":
    case "automations":
      return "/ask";
    default:
      return undefined;
  }
}

/**
 * How the user reads an ontology's loads: "database", through its database
 * with their session (the host's callers, and anyone whose query access
 * isn't known); "grants", through the WFE's typed reads of the current
 * load their source grants hold (a grantee, or a member who can't query
 * the ontology's project, on an ontology `granted` names); or "none".
 */
export type ReadAccess = "database" | "grants" | "none";

/**
 * The user's ReadAccess to an ontology: `granted` are the ontologies whose
 * current loads their grants hold any of (.../foundry/access/me), `queryRead`
 * the projects whose databases they query (whoami's projectAccess),
 * undefined when that isn't known.
 *
 *     readAccess({ grantee: true, granted: ["o"] }, { id: "o" }) // "grants"
 *     readAccess({ grantee: false, granted: [], queryRead: { mode: "all" } }, { id: "o" }) // "database"
 *     readAccess({ grantee: false, granted: [], queryRead: {} }, { id: "o" }) // "none"
 */
export function readAccess(
  me: {
    grantee: boolean;
    granted: readonly string[];
    queryRead?: ResourceScope;
  },
  o: { id: string; projectId?: string },
): ReadAccess {
  const shared = me.granted.includes(o.id) ? "grants" : "none";
  if (me.grantee) return shared;
  const q = me.queryRead;
  if (!q) return "database";
  return q.mode === "all" ||
    (q.mode === "selected" &&
      !!o.projectId &&
      !!q.projectIds?.includes(o.projectId))
    ? "database"
    : shared;
}

/**
 * Whether the user reads only part of an ontology: they read it through source
 * grants that hold only some of its current load (`partial`,
 * .../foundry/access/me). What a read asks of what is partly held may be
 * refused (`not_visible`), and rows come without totals.
 *
 *     readsPart({ grantee: true, granted: ["o"], partial: ["o"] }, { id: "o" }) // true
 *     readsPart({ grantee: false, granted: ["o"], partial: ["o"], queryRead: { mode: "all" } }, { id: "o" }) // false
 */
export const readsPart = (
  me: Parameters<typeof readAccess>[0] & { partial: readonly string[] },
  o: { id: string; projectId?: string },
) => readAccess(me, o) === "grants" && me.partial.includes(o.id);

// ---------------------------------------------------------------- source permissions
//
// A Slack connection follows Slack's own permissions: someone restricted
// reads only the channels Slack shares with their email, and none of its
// tables (plans/SOURCE_ACLS.md). Its syncs read those permissions; a read
// over 7 days old (a day, once a read since failed), or none, leaves it to
// people who aren't restricted. The backend matches the people it narrows
// to Slack's, so Slack's own directory never reaches the page.

/**
 * When a connection's source permissions were last read: never (no read
 * has worked), too long ago (`stale`), or recently enough to narrow its
 * grants.
 */
export type AudienceRead =
  | { kind: "never" }
  | { kind: "stale"; at: string }
  | { kind: "fresh"; at: string };

/**
 * A connection's AudienceRead, from GET .../foundry/access/sources.
 *
 *     audienceRead({ readAt: "2026-11-20T10:00:00Z", stale: false }) // { kind: "fresh", at: "2026-11-20T10:00:00Z" }
 *     audienceRead({ stale: true }) // { kind: "never" }
 */
export const audienceRead = (a: FoundrySourceAudience): AudienceRead =>
  !a.readAt
    ? { kind: "never" }
    : a.stale
      ? { kind: "stale", at: a.readAt }
      : { kind: "fresh", at: a.readAt };

/**
 * What a grant of a Slack connection gives, said beside it in the grants
 * editor in place of "all of it".
 */
export const SLACK_GRANT_NOTE =
  "only the channels each person is in, now and later";

/**
 * Who a source is given to, for what its grant says it gives: people
 * (members and teams), who read a connection that follows its source's
 * permissions as far as each of them is let in; an agent's key, or a
 * partner app's install (an outside app), which reads one only as far as
 * the source shares with everyone.
 */
export type PickerAudience = "people" | "key" | "app";

/**
 * What a grant of everything in the workspace gives, said beside it: for
 * people, each person's channels of a Slack connection; for a key or an
 * app, what each source shares with everyone.
 *
 *     everythingNote("key").includes("what the source shares with everyone") // true
 *     everythingNote("people").includes("the channels each person is in") // true
 */
export const everythingNote = (audience: PickerAudience) =>
  `every connection, table and document set, including ones added later; a connection that follows its source’s permissions (Slack) gives only ${audience === "people" ? "the channels each person is in" : "what the source shares with everyone"}; not People enrichment`;

/** How many names a note lists before it counts the rest. */
const NAMES_LISTED = 5;

/**
 * The most channels a restricted person may be shared and still read a
 * Slack connection's tables by their rows (access.MaxHeldItems): past it,
 * they read only its documents.
 */
export const MAX_HELD_ITEMS = 1_000;

/**
 * Names, the first NAMES_LISTED of them, then how many more.
 *
 *     listNames(["Ada", "Eve"]) // "Ada, Eve"
 *     listNames(["A", "B", "C", "D", "E", "F", "G"]) // "A, B, C, D, E and 2 more"
 */
export const listNames = (names: readonly string[]) =>
  names.length > NAMES_LISTED
    ? `${names.slice(0, NAMES_LISTED).join(", ")} and ${formatNumber(names.length - NAMES_LISTED)} more`
    : names.join(", ");

/**
 * One Slack connection's row on Source permissions, in words: what it
 * follows (its tag), a line of when its permissions were read (`relative`
 * words a time), what they share and how many of the people it narrows
 * Slack has an account for, then notes: who it hasn't (named by `name`,
 * from their user id), its guests, that it lists more channels than a
 * restricted person may read the tables of (MAX_HELD_ITEMS), and why the
 * last read failed.
 *
 *     sourcePermissions({ readAt, everyoneItems: 5, membersItems: 1, grantees: 3 }, name, formatRelative)
 *     // { follows: "Follows Slack channel membership", line: "Read 2h ago · 5 public channels, 1 private · 3 of 3 restricted people matched", notes: [] }
 */
export function sourcePermissions(
  a: FoundrySourceAudience,
  name: (userId: string) => string,
  relative: (at: string) => string,
) {
  const read = audienceRead(a),
    grantees = a.grantees || 0,
    unmatched = a.unmatchedUserIds || [],
    guests = a.guestUserIds || [];
  const unread =
    "only owners, admins and members who aren’t restricted read it until a sync reads them again";
  const readText =
    read.kind === "never"
      ? `Not read yet: ${unread}`
      : read.kind === "stale"
        ? `Last read ${relative(read.at)}, too long ago: ${unread}`
        : `Read ${relative(read.at)}`;
  return {
    follows: "Follows Slack channel membership",
    line: [
      readText,
      read.kind !== "never" &&
        `${plural(a.everyoneItems || 0, "public channel")}, ${plural(a.membersItems || 0, "private", "private")}`,
      `${grantees - unmatched.length} of ${plural(grantees, "restricted person", "restricted people")} matched`,
    ]
      .filter(Boolean)
      .join(" · "),
    notes: [
      unmatched.length > 0 &&
        `Not in Slack by their email: ${listNames(unmatched.map(name))}. Restricted, they read none of its channels, and none of its users.`,
      guests.length > 0 &&
        `${guests.length > 1 ? "Guests" : "A guest"} in Slack: ${listNames(guests.map(name))}. Restricted, they read only the private channels that list them, and none of its users.`,
      read.kind !== "never" &&
        (a.everyoneItems || 0) + (a.membersItems || 0) > MAX_HELD_ITEMS &&
        `Over ${formatNumber(MAX_HELD_ITEMS)} channels: someone restricted who is in more than ${formatNumber(MAX_HELD_ITEMS)} reads its documents, but none of its tables.`,
      a.problem?.message &&
        `The last read of who it shares what with failed: ${a.problem.message}.`,
    ].filter((n): n is string => !!n),
  };
}
