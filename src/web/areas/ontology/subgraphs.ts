import { parse } from "smol-toml";
import { isRecord } from "../../../shared/json";
import type {
  BoundaryCode,
  OntologyPartition,
  OntologyVersionSubgraph,
} from "../../../shared/wfe";
import type { AgentBundle } from "./model";

// An ontology's subgraphs, as the ontology agent reads them (engine contract
// 4.47.0): ontology.toml may declare `[subgraphs.<name>]` tables, and then
// every type, relation, rule and constraint names its own with `subgraph`.
// Everything else is derived from the two files and never written: a link's
// home, a mapping's, a route's and an enrichment's, and which links are
// bridges (their ends sit in two subgraphs).
//
// A file is whole (no subgraphs: every screen reads it as before) or split.
// This module is the site's and the mock's port of the engine's reading and
// of its checks, words included: the editor's instant list, the mock's
// Revise and the engine say the same sentences. Nothing here trusts a
// file's shape, and nothing throws.
//
// Nothing runs when this module loads (its one call is marked pure), so a
// bundle that reaches it through ./model without using it, as the MCP
// Apps views do (src/mcp-apps), leaves it out whole.

// ---------------------------------------------------------------- Names

declare const subgraphBrand: unique symbol;
/** A subgraph's name that passed the name rule: safe as a map key and a URL value. */
export type SubgraphName = string & { readonly [subgraphBrand]: true };

/** The most subgraphs an ontology declares. */
export const MAX_SUBGRAPHS = 16;
/** The most bytes of a subgraph's description, trimmed. */
export const MAX_DESCRIPTION_BYTES = 240;
/** The ErrorInfo reason of a partition the WFE refuses while splitting is off. */
export const SPLIT_OFF = "FOUNDRY_SUBGRAPH_SPLIT_OFF";

const NAME = /^[a-z][a-z0-9_]{0,63}$/,
  RESERVED = ["all", "auto", "bridges", "default", "foundry", "none"];

/**
 * A subgraph name, or null for one the grammar refuses: a lower-case letter,
 * then lower-case letters, digits or `_`, at most 64 bytes, and no reserved
 * word.
 *
 * @example
 * subgraphName("billing"); // "billing"
 * subgraphName("Billing"); // null
 * subgraphName("foundry_core"); // null
 * subgraphName("__proto__"); // null
 */
export const subgraphName = (raw: string): SubgraphName | null =>
  NAME.test(raw) && !RESERVED.includes(raw) && !raw.startsWith("foundry_")
    ? (raw as SubgraphName)
    : null;

// ---------------------------------------------------------------- Problems

/** A subgraph as its `[subgraphs.<name>]` table declares it, lists sorted. */
export type Subgraph = {
  name: string;
  description: string;
  uses: string[];
  exports: string[];
};

/** Where everything of a split version lives; a mapping or route may have no home. */
export type Homes = {
  types: ReadonlyMap<string, string>;
  links: ReadonlyMap<string, string>;
  relations: ReadonlyMap<string, string>;
  rules: ReadonlyMap<string, string>;
  constraints: ReadonlyMap<string, string>;
  mappings: ReadonlyMap<string, string | null>;
  routes: ReadonlyMap<string, string | null>;
  enrichments: ReadonlyMap<string, string>;
};

/**
 * One thing wrong with an ontology's subgraphs, in the engine's finding
 * shape: its `code`, which rule it breaks, the item it is about and the
 * engine's sentence, which carries the fix.
 */
export type BoundaryProblem = {
  code: "Validation" | "InvalidEdit";
  boundary: BoundaryCode;
  itemId: string | null;
  message: string;
};

/** A version's subgraphs: none, or all of it. */
export type Layout =
  | { kind: "whole" }
  | {
      kind: "split";
      subgraphs: readonly [Subgraph, ...Subgraph[]];
      homes: Homes;
      // The links whose ends sit in two subgraphs, in name order.
      bridges: readonly string[];
      // Empty for a stored version: the engine checked it before storing.
      problems: readonly BoundaryProblem[];
    };

type What = "type" | "relation" | "rule" | "constraint";
/** The items a partition may place, by the key of `homes` that holds them. */
export type PlacedKind = "relations" | "rules" | "constraints";
type Kind = "types" | PlacedKind;
const KIND: Record<What, Kind> = {
  type: "types",
  relation: "relations",
  rule: "rules",
  constraint: "constraints",
};
const WHAT: Record<Kind, What> = {
  types: "type",
  relations: "relation",
  rules: "rule",
  constraints: "constraint",
};

/**
 * Why a subgraph can't read something of another: it doesn't use that
 * subgraph (`loop`: using it would close a loop of `uses`), or that
 * subgraph doesn't export the type.
 */
export type Hidden =
  | { kind: "unused"; subgraph: string; other: string; loop: boolean }
  | { kind: "unexported"; other: string; type: string };
/**
 * One write of a mapping or route, in the words its error names it by, with
 * the type it fills or creates (none for a link it states).
 */
export type Write = { words: string; subgraph: string; type?: string };

type Params = {
  subgraph_name: { name: string };
  too_many_subgraphs: { n: number };
  subgraph_description_empty: { subgraph: string };
  subgraph_description_too_long: { subgraph: string; n: number };
  unknown_use: { subgraph: string; use: string };
  uses_itself: { subgraph: string };
  uses_cycle: { loop: string[] };
  export_not_type: { subgraph: string; name: string };
  export_elsewhere: { subgraph: string; type: string; other: string };
  unknown_subgraph: {
    what: What;
    name: string;
    subgraph: string;
    declared: string[];
  };
  subgraph_without_subgraphs: { what: What; name: string; subgraph: string };
  no_subgraph: { what: What; name: string };
  link_unbridged: {
    link: string;
    from: string;
    fromHome: string;
    to: string;
    toHome: string;
    // Add `use` to `uses` of `user`.
    user: string;
    use: string;
  };
  end_not_exported: { link: string; home: string; type: string; other: string };
  implies_across: {
    link: string;
    home: string;
    relation: string;
    other: string;
  };
  relation_across: {
    relation: string;
    home: string;
    how: "implies" | "is the inverse of";
    target: string;
    other: string;
  };
  chain_step_hidden: {
    owner: string;
    home: string;
    step: string;
    hidden: Hidden;
  };
  rule_reads_hidden: {
    what: "rule" | "constraint";
    name: string;
    home: string;
    reads: string;
    hidden: Hidden;
  };
  rule_reads_private: {
    what: "rule" | "constraint";
    name: string;
    home: string;
    reads: string;
    other: string;
  };
  rule_shares_predicate: {
    rule: string;
    home: string;
    predicate: string;
    first: string;
    other: string;
  };
  rule_foreign_head: {
    rule: string;
    home: string;
    head: "link" | "relation";
    name: string;
    other: string;
  };
  mapping_spans_subgraphs: { mapping: string; a: Write; b: Write };
  mapping_creates_foreign: {
    mapping: string;
    home: string;
    type: string;
    other: string;
    binding: string;
  };
  mapping_resolves_hidden: {
    mapping: string;
    home: string;
    type: string;
    binding: string;
    hidden: Hidden;
  };
  route_spans_subgraphs: { route: string; a: Write; b: Write };
  route_resolves_hidden: {
    route: string;
    home: string;
    type: string;
    hidden: Hidden;
  };
  enrichment_spans_subgraphs: {
    enrichment: string;
    type: string;
    home: string;
    link: string;
    other: string;
  };
  plan_unknown_item: { what: What; name: string };
  plan_unplaced: { what: What; name: string };
  more: { n: number };
};

/**
 * The finding code of each boundary error, in the order the engine lists
 * one item's errors (contract 2.2's table). `too_many_subgraphs` is
 * `InvalidEdit` when a partition declares them.
 */
export const CODES: Record<BoundaryCode, BoundaryProblem["code"]> = {
  subgraph_name: "Validation",
  too_many_subgraphs: "Validation",
  subgraph_description_empty: "Validation",
  subgraph_description_too_long: "Validation",
  unknown_use: "Validation",
  uses_itself: "Validation",
  uses_cycle: "Validation",
  export_not_type: "Validation",
  export_elsewhere: "Validation",
  unknown_subgraph: "Validation",
  subgraph_without_subgraphs: "Validation",
  no_subgraph: "Validation",
  link_unbridged: "Validation",
  end_not_exported: "Validation",
  implies_across: "Validation",
  relation_across: "Validation",
  chain_step_hidden: "Validation",
  rule_reads_hidden: "Validation",
  rule_reads_private: "Validation",
  rule_shares_predicate: "Validation",
  rule_foreign_head: "Validation",
  mapping_spans_subgraphs: "Validation",
  mapping_creates_foreign: "Validation",
  mapping_resolves_hidden: "Validation",
  route_spans_subgraphs: "Validation",
  route_resolves_hidden: "Validation",
  enrichment_spans_subgraphs: "Validation",
  plan_unknown_item: "InvalidEdit",
  plan_unplaced: "InvalidEdit",
  more: "Validation",
};
/** The 30 boundary codes, in the order of contract 2.2's table. */
export const BOUNDARY_CODES = /* @__PURE__ */ Object.keys(
  CODES,
) as BoundaryCode[];

/** `{hidden}`: the reason and its fix, then the template's own way out. */
const hiddenText = (h: Hidden, fix: string) =>
  h.kind === "unexported"
    ? `subgraph \`${h.other}\` does not export \`${h.type}\`: export it, or ${fix}`
    : h.loop
      ? `\`${h.subgraph}\` does not use \`${h.other}\`: ${fix}`
      : `\`${h.subgraph}\` does not use \`${h.other}\`: add \`${h.other}\` to \`uses\` of \`${h.subgraph}\`, or ${fix}`;

/** The engine's sentence for each boundary error (contract 2.2), word for word. */
export const MESSAGES: { [K in BoundaryCode]: (p: Params[K]) => string } = {
  subgraph_name: (p) =>
    `subgraph \`${p.name}\` is not a valid name: a lower-case letter, then lower-case letters, digits or \`_\`, at most 64 bytes, and not \`all\`, \`auto\`, \`bridges\`, \`default\`, \`foundry\`, \`none\` or \`foundry_…\``,
  too_many_subgraphs: (p) =>
    `${p.n} subgraphs: an ontology has at most ${MAX_SUBGRAPHS}; merge some`,
  subgraph_description_empty: (p) =>
    `subgraph \`${p.subgraph}\` has no description: say what it holds in a sentence or two`,
  subgraph_description_too_long: (p) =>
    `subgraph \`${p.subgraph}\`'s description is ${p.n} bytes: keep it to ${MAX_DESCRIPTION_BYTES}`,
  unknown_use: (p) =>
    `subgraph \`${p.subgraph}\` uses \`${p.use}\`, which is not declared: declare \`[subgraphs.${p.use}]\`, or take it out of \`uses\``,
  uses_itself: (p) =>
    `subgraph \`${p.subgraph}\` uses itself: take \`${p.subgraph}\` out of its \`uses\``,
  uses_cycle: (p) =>
    `subgraphs use each other in a loop: ${p.loop.join(" -> ")}: drop one \`uses\`, or move what both need into a subgraph that uses neither`,
  export_not_type: (p) =>
    `subgraph \`${p.subgraph}\` exports \`${p.name}\`, which is not a type: export only types`,
  export_elsewhere: (p) =>
    `subgraph \`${p.subgraph}\` exports \`${p.type}\`, which belongs to subgraph \`${p.other}\`: export it from \`${p.other}\`, or move \`${p.type}\` to \`${p.subgraph}\``,
  unknown_subgraph: (p) =>
    `${p.what} \`${p.name}\` names subgraph \`${p.subgraph}\`, which is not declared: declare \`[subgraphs.${p.subgraph}]\`, or name one of ${p.declared.join(", ")}`,
  subgraph_without_subgraphs: (p) =>
    `${p.what} \`${p.name}\` names subgraph \`${p.subgraph}\`, but the ontology declares no subgraphs: remove the \`subgraph\` key`,
  no_subgraph: (p) =>
    `${p.what} \`${p.name}\` has no \`subgraph\`: every type, relation, rule and constraint names one once the ontology declares subgraphs; add \`subgraph = "<name>"\``,
  link_unbridged: (p) =>
    `link \`${p.link}\` joins \`${p.from}\` (\`${p.fromHome}\`) and \`${p.to}\` (\`${p.toHome}\`), and neither subgraph uses the other: add \`${p.use}\` to \`uses\` of \`${p.user}\`, or move one of the types`,
  end_not_exported: (p) =>
    `link \`${p.link}\` of subgraph \`${p.home}\` ends at \`${p.type}\`, which subgraph \`${p.other}\` does not export: add \`${p.type}\` to \`exports\` of \`${p.other}\`, or move \`${p.type}\` to \`${p.home}\``,
  implies_across: (p) =>
    `link \`${p.link}\` of subgraph \`${p.home}\` implies relation \`${p.relation}\` of subgraph \`${p.other}\`: a relation and the links that imply it share a subgraph; set \`subgraph = "${p.home}"\` on \`${p.relation}\`, or drop the \`implies\``,
  relation_across: (p) =>
    `relation \`${p.relation}\` of subgraph \`${p.home}\` ${p.how} \`${p.target}\` of subgraph \`${p.other}\`: relations that declare each other share a subgraph; give both the same \`subgraph\``,
  chain_step_hidden: (p) =>
    `\`${p.owner}\` of subgraph \`${p.home}\` chains through \`${p.step}\`: ${hiddenText(p.hidden, "drop the chain")}`,
  rule_reads_hidden: (p) =>
    `${p.what} \`${p.name}\` of subgraph \`${p.home}\` reads \`${p.reads}\`: ${hiddenText(p.hidden, `move the ${p.what}`)}`,
  rule_reads_private: (p) =>
    `${p.what} \`${p.name}\` of subgraph \`${p.home}\` reads \`${p.reads}\`, which rules of subgraph \`${p.other}\` define: a predicate a rule defines is private to its subgraph; move the ${p.what} to \`${p.other}\`, or move the rules that define \`${p.reads}\` to \`${p.home}\``,
  rule_shares_predicate: (p) =>
    `rule \`${p.rule}\` of subgraph \`${p.home}\` defines \`${p.predicate}\`, which rule \`${p.first}\` of subgraph \`${p.other}\` also defines: rules that define one predicate share a subgraph; move one, or rename the predicate`,
  rule_foreign_head: (p) =>
    `rule \`${p.rule}\` of subgraph \`${p.home}\` derives ${p.head} \`${p.name}\` of subgraph \`${p.other}\`: a rule derives only its own subgraph's ${p.head}s; move the rule to \`${p.other}\``,
  mapping_spans_subgraphs: (p) =>
    `mapping \`${p.mapping}\` writes into two subgraphs: ${p.a.words} (\`${p.a.subgraph}\`) and ${p.b.words} (\`${p.b.subgraph}\`): keep what it writes in one subgraph, or draft it again as one mapping per subgraph`,
  mapping_creates_foreign: (p) =>
    `mapping \`${p.mapping}\` of subgraph \`${p.home}\` creates \`${p.type}\` of subgraph \`${p.other}\` when it is missing (bind.${p.binding}): only a mapping of \`${p.other}\` creates \`${p.type}\`. Move \`${p.type}\` to \`${p.home}\`, or draft the mapping again with \`missing = "report"\` on bind.${p.binding}; a load then no longer creates a \`${p.type}\` that only this table names`,
  mapping_resolves_hidden: (p) =>
    `mapping \`${p.mapping}\` of subgraph \`${p.home}\` looks up \`${p.type}\` (bind.${p.binding}): ${hiddenText(p.hidden, `move \`${p.type}\` to \`${p.home}\``)}`,
  route_spans_subgraphs: (p) =>
    `route \`${p.route}\` writes into two subgraphs: ${p.a.words} (\`${p.a.subgraph}\`) and ${p.b.words} (\`${p.b.subgraph}\`): keep what it writes in one subgraph, or draft it again as one route per subgraph`,
  route_resolves_hidden: (p) =>
    `route \`${p.route}\` of subgraph \`${p.home}\` resolves \`${p.type}\`: ${hiddenText(p.hidden, `take \`${p.type}\` out of the route`)}`,
  enrichment_spans_subgraphs: (p) =>
    `enrichment \`${p.enrichment}\` fills \`${p.type}\` of subgraph \`${p.home}\`, but its work history link \`${p.link}\` belongs to subgraph \`${p.other}\`: move the link's other type to \`${p.home}\`, or drop \`work_history\``,
  plan_unknown_item: (p) =>
    `the partition names ${p.what} \`${p.name}\`, which this version does not have: take it out of \`homes.${KIND[p.what]}\``,
  plan_unplaced: (p) =>
    `the partition leaves ${p.what} \`${p.name}\` out and nothing it names has a home: name its subgraph in \`homes.${KIND[p.what]}\``,
  more: (p) => `and ${p.n} more boundary errors: fix these and check again`,
};

/**
 * What a boundary error is about, by its code: the names its sentence is
 * made of, for a reader that acts on one (the split editor's fixes) without
 * parsing its words.
 */
export type Detail = {
  [K in BoundaryCode]: { boundary: K } & Params[K];
}[BoundaryCode];
/** A boundary error with what it is about. */
export type Explained = BoundaryProblem & { detail: Detail };

/** A boundary error: its sentence from MESSAGES, its finding code from CODES. */
const problem = <K extends BoundaryCode>(
  boundary: K,
  itemId: string | null,
  params: Params[K],
  code = CODES[boundary],
): Explained => ({
  code,
  boundary,
  itemId,
  message: MESSAGES[boundary](params),
  detail: { boundary, ...params } as Detail,
});
/** A boundary error as the engine's finding has it: without what it is about. */
const bare = ({
  code,
  boundary,
  itemId,
  message,
}: BoundaryProblem): BoundaryProblem => ({ code, boundary, itemId, message });

// The engine's item order: `subgraph.*`, then type, link, relation, rule,
// constraint, mapping, extraction, enrichment.
const ITEM_ORDER = [
  "subgraph",
  "type",
  "link",
  "relation",
  "rule",
  "constraint",
  "mapping",
  "extraction",
  "enrichment",
];
const MAX_LISTED = 100;
const byText = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

/**
 * Problems as the engine lists them: those about no item first, then by
 * item, then by code in CODES' order; the first 100, then one `more`.
 */
function listed(problems: Explained[]): Explained[] {
  const key = (p: BoundaryProblem): [number, string] => {
    if (p.itemId === null) return [-1, ""];
    const dot = p.itemId.indexOf(".");
    return [
      ITEM_ORDER.indexOf(p.itemId.slice(0, dot)),
      p.itemId.slice(dot + 1),
    ];
  };
  // Array.prototype.sort is stable: errors of one item and code keep the
  // order they were found in.
  const sorted = [...problems].sort((a, b) => {
    const [ka, na] = key(a),
      [kb, nb] = key(b);
    return (
      ka - kb ||
      byText(na, nb) ||
      BOUNDARY_CODES.indexOf(a.boundary) - BOUNDARY_CODES.indexOf(b.boundary)
    );
  });
  return sorted.length > MAX_LISTED
    ? [
        ...sorted.slice(0, MAX_LISTED),
        problem("more", null, { n: sorted.length - MAX_LISTED }),
      ]
    : sorted;
}

// ---------------------------------------------------------------- The two files

type Table = Record<string, unknown>;
const text = (v: unknown) => (typeof v === "string" ? v : "");
const texts = (v: unknown) =>
  Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
/** A table's sub-tables by name; a Map, so a key like `__proto__` is only a key. */
const tablesOf = (v: unknown): Map<string, Table> =>
  new Map(
    isRecord(v)
      ? Object.entries(v).filter((e): e is [string, Table] => isRecord(e[1]))
      : [],
  );
const sortedSet = (list: string[]) => [...new Set(list)].sort(byText);
const names = (m: ReadonlyMap<string, unknown>) => [...m.keys()].sort(byText);
const tomlOf = (source: string): Table => {
  try {
    return parse(source);
  } catch {
    return {};
  }
};
// A line that may declare subgraphs: a `[subgraphs…]` header or a
// `subgraphs` key.
const DECLARES = /^\s*\[\s*subgraphs\b|^\s*subgraphs\s*[.=]/m;

/** What the checks read of ontology.toml and mappings.toml. */
type Doc = {
  // `[subgraphs.*]`; an entry that isn't a table reads as an empty one.
  declared: Map<string, Table>;
  types: Map<string, Table>;
  links: Map<string, Table>;
  relations: Map<string, Table>;
  rules: Map<string, Table>;
  constraints: Map<string, Table>;
  mappings: Map<string, Table>;
  extractions: Map<string, Table>;
  enrichments: Map<string, Table>;
};

function readDoc(ontologyToml: string, mappingsToml: string): Doc {
  const o = tomlOf(ontologyToml),
    m = tomlOf(mappingsToml);
  return {
    declared: new Map(
      isRecord(o.subgraphs)
        ? Object.entries(o.subgraphs).map(([name, t]): [string, Table] => [
            name,
            isRecord(t) ? t : {},
          ])
        : [],
    ),
    types: tablesOf(o.types),
    links: tablesOf(o.links),
    relations: tablesOf(o.relations),
    rules: tablesOf(o.rules),
    constraints: tablesOf(o.constraints),
    mappings: tablesOf(m.mappings),
    extractions: tablesOf(m.extractions),
    enrichments: tablesOf(m.enrichments),
  };
}

/**
 * The predicates a rule's or constraint's Datalog derives (`heads`) and the
 * ones its bodies read, each once in the order written. An identifier before
 * `(` names a predicate; comments, string literals, `x.prop` and the value
 * functions `date(` and `datetime(` name none.
 *
 * @example
 * datalogNames("covers(k, i) :- signed_with(k, c), billed_to(i, c)."); // { heads: ["covers"], reads: ["signed_with", "billed_to"] }
 * datalogNames('due(s) :- Subscription(s), s.status != "paid(x)", s.ends <= date("2027-01-01"). % late(s)'); // { heads: ["due"], reads: ["Subscription"] }
 */
export function datalogNames(datalog: string): {
  heads: string[];
  reads: string[];
} {
  // Without its string literals and comments.
  let code = "";
  for (let i = 0; i < datalog.length; i++) {
    const c = datalog[i]!;
    if (c === '"') {
      for (i++; i < datalog.length && datalog[i] !== '"'; i++)
        if (datalog[i] === "\\") i++;
      code += '""';
    } else if (c === "%") {
      while (i < datalog.length && datalog[i] !== "\n") i++;
      code += "\n";
    } else code += c;
  }
  const heads: string[] = [],
    reads: string[] = [];
  // A `.` ends a clause before a space or the end, never `x.prop`.
  for (const clause of code.split(/\.(?:\s+|$)/)) {
    const at = clause.indexOf(":-");
    if (at < 0) continue;
    const head = /^\s*([A-Za-z][A-Za-z0-9_]*)\s*\(/.exec(clause)?.[1];
    if (head && !heads.includes(head)) heads.push(head);
    for (const [, name] of clause
      .slice(at + 2)
      .matchAll(/([A-Za-z][A-Za-z0-9_]*)\s*\(/g))
      if (name !== "date" && name !== "datetime" && !reads.includes(name!))
        reads.push(name!);
  }
  return { heads, reads };
}

// ---------------------------------------------------------------- The cut

/** The subgraphs and the written homes: what a file's keys, or a plan, say. */
type Cut = {
  // In name order.
  subgraphs: Subgraph[];
  types: Map<string, string>;
  relations: Map<string, string>;
  rules: Map<string, string>;
  constraints: Map<string, string>;
};

declare const resolvedBrand: unique symbol;
/** An item a partition leaves out that nothing it names gives a home. */
export type ItemRef = { kind: PlacedKind; name: string };
/**
 * A cut with no structural error, every type, relation, rule and constraint
 * homed or listed as unplaced: what the crossings are checked on. Made only
 * by resolveFile (nothing unplaced) and resolvePlan.
 */
export type Resolved = {
  readonly subgraphs: readonly Subgraph[];
  readonly homes: {
    readonly types: ReadonlyMap<string, string>;
    readonly relations: ReadonlyMap<string, string>;
    readonly rules: ReadonlyMap<string, string>;
    readonly constraints: ReadonlyMap<string, string>;
  };
  readonly unplaced: readonly ItemRef[];
  readonly [resolvedBrand]: true;
};
const resolved = (cut: Cut, unplaced: ItemRef[]) =>
  ({
    subgraphs: cut.subgraphs,
    homes: {
      types: cut.types,
      relations: cut.relations,
      rules: cut.rules,
      constraints: cut.constraints,
    },
    unplaced,
  }) as unknown as Resolved;
const cutOf = (r: Resolved): Cut => ({
  subgraphs: [...r.subgraphs],
  types: new Map(r.homes.types),
  relations: new Map(r.homes.relations),
  rules: new Map(r.homes.rules),
  constraints: new Map(r.homes.constraints),
});

const subgraphsOfTables = (declared: ReadonlyMap<string, Table>): Subgraph[] =>
  names(declared).map((name) => {
    const t = declared.get(name)!;
    return {
      name,
      description: text(t.description),
      uses: sortedSet(texts(t.uses)),
      exports: sortedSet(texts(t.exports)),
    };
  });

/**
 * The structural errors (contract 2.2's S rows) of a set of subgraphs and
 * the homes written for `judged`: the items that must name one. A home is
 * the raw `subgraph` value, so one that is no string reads as none.
 */
function structure(
  doc: Doc,
  declared: ReadonlyMap<string, Table>,
  judged: Record<Kind, ReadonlyMap<string, unknown>>,
  fromPlan: boolean,
): Explained[] {
  const found: Explained[] = [];
  const all = names(declared);
  // A table whose name is no subgraph's has that error alone: it declares
  // nothing, so nothing of it is checked, and nothing may name it.
  const valid = new Map(
    all.filter((s) => subgraphName(s)).map((s) => [s, declared.get(s)!]),
  );
  if (all.length > MAX_SUBGRAPHS)
    found.push(
      problem(
        "too_many_subgraphs",
        null,
        { n: all.length },
        fromPlan ? "InvalidEdit" : "Validation",
      ),
    );
  const usesOf = (s: string) => sortedSet(texts(valid.get(s)!.uses));
  for (const s of all)
    if (!valid.has(s))
      found.push(problem("subgraph_name", `subgraph.${s}`, { name: s }));
  for (const [s, t] of valid) {
    const item = `subgraph.${s}`;
    const bytes = new TextEncoder().encode(text(t.description).trim()).length;
    if (!bytes)
      found.push(problem("subgraph_description_empty", item, { subgraph: s }));
    else if (bytes > MAX_DESCRIPTION_BYTES)
      found.push(
        problem("subgraph_description_too_long", item, {
          subgraph: s,
          n: bytes,
        }),
      );
    for (const use of usesOf(s))
      if (use === s) found.push(problem("uses_itself", item, { subgraph: s }));
      else if (!valid.has(use))
        found.push(problem("unknown_use", item, { subgraph: s, use }));
    for (const name of sortedSet(texts(t.exports))) {
      if (!doc.types.has(name)) {
        found.push(problem("export_not_type", item, { subgraph: s, name }));
        continue;
      }
      // A type whose own home is missing or undeclared has its own error.
      const other = text(judged.types.get(name));
      if (other !== s && valid.has(other))
        found.push(
          problem("export_elsewhere", item, { subgraph: s, type: name, other }),
        );
    }
  }
  // The first loop of `uses` in name order, walked by name.
  const loop = (start: string): string[] | undefined => {
    const seen = new Set<string>();
    const walk = (at: string, path: string[]): string[] | undefined => {
      for (const next of usesOf(at)) {
        // A subgraph that uses itself has its own error.
        if (next === at) continue;
        if (next === start) return [...path, start];
        if (!valid.has(next) || seen.has(next)) continue;
        seen.add(next);
        const through = walk(next, [...path, next]);
        if (through) return through;
      }
      return undefined;
    };
    return walk(start, [start]);
  };
  for (const s of valid.keys()) {
    const through = loop(s);
    if (!through) continue;
    found.push(problem("uses_cycle", `subgraph.${s}`, { loop: through }));
    break;
  }
  for (const kind of ["types", "relations", "rules", "constraints"] as const)
    for (const name of names(judged[kind])) {
      const what = WHAT[kind],
        item = `${what}.${name}`,
        home = judged[kind].get(name);
      if (typeof home !== "string")
        found.push(problem("no_subgraph", item, { what, name }));
      else if (!valid.has(home))
        found.push(
          problem("unknown_subgraph", item, {
            what,
            name,
            subgraph: home,
            declared: [...valid.keys()],
          }),
        );
    }
  return found;
}

/** The homes a file's `subgraph` keys write, declared or not, strings only. */
const written = (doc: Doc, declared: ReadonlyMap<string, Table>): Cut => {
  const homes = (items: Map<string, Table>) =>
    new Map(
      [...items]
        .map(([name, t]): [string, unknown] => [name, t.subgraph])
        .filter(
          (e): e is [string, string] =>
            typeof e[1] === "string" && declared.has(e[1]),
        ),
    );
  return {
    subgraphs: subgraphsOfTables(declared),
    types: homes(doc.types),
    relations: homes(doc.relations),
    rules: homes(doc.rules),
    constraints: homes(doc.constraints),
  };
};

/** A cut refused in pass 1, each error with what it is about. */
type Refused = { kind: "refused"; problems: Explained[] };

/** A file's own cut, or what is wrong with how it declares one. */
export type FileResolution =
  | { kind: "whole" }
  | { kind: "split"; resolved: Resolved }
  | { kind: "refused"; problems: BoundaryProblem[] };

function resolveDoc(
  doc: Doc,
): Exclude<FileResolution, { kind: "refused" }> | Refused {
  const items = {
    types: doc.types,
    relations: doc.relations,
    rules: doc.rules,
    constraints: doc.constraints,
  };
  if (!doc.declared.size) {
    // A file with no subgraphs reads as it always did; a `subgraph` key in
    // it is refused.
    const stray = (
      ["types", "relations", "rules", "constraints"] as const
    ).flatMap((kind) =>
      names(items[kind]).flatMap((name) => {
        const subgraph = items[kind].get(name)!.subgraph;
        return typeof subgraph === "string"
          ? [
              problem("subgraph_without_subgraphs", `${WHAT[kind]}.${name}`, {
                what: WHAT[kind],
                name,
                subgraph,
              }),
            ]
          : [];
      }),
    );
    return stray.length
      ? { kind: "refused", problems: listed(stray) }
      : { kind: "whole" };
  }
  const subgraphKeys = (m: Map<string, Table>) =>
    new Map([...m].map(([name, t]): [string, unknown] => [name, t.subgraph]));
  const problems = structure(
    doc,
    doc.declared,
    {
      types: subgraphKeys(doc.types),
      relations: subgraphKeys(doc.relations),
      rules: subgraphKeys(doc.rules),
      constraints: subgraphKeys(doc.constraints),
    },
    false,
  );
  return problems.length
    ? { kind: "refused", problems: listed(problems) }
    : { kind: "split", resolved: resolved(written(doc, doc.declared), []) };
}

/**
 * The cut ontology.toml declares (pass 1 of the engine's check): whole, a
 * split with every home written, or its structural errors, among them a
 * `subgraph` key in a file that declares no subgraphs.
 */
export const resolveFile = (ontologyToml: string): FileResolution => {
  const file = resolveDoc(readDoc(ontologyToml, ""));
  return file.kind === "refused"
    ? { kind: "refused", problems: file.problems.map(bare) }
    : file;
};

// ---------------------------------------------------------------- Derived homes

/** What a cut lets its subgraphs see of each other, and the homes derived from it. */
function scopeOf(cut: Cut, doc: Doc) {
  const declared = new Set(cut.subgraphs.map((s) => s.name));
  const uses = new Map(
    cut.subgraphs.map((s) => [
      s.name,
      new Set(s.uses.filter((u) => u !== s.name && declared.has(u))),
    ]),
  );
  const exported = new Map(
    cut.subgraphs.map((s) => [s.name, new Set(s.exports)]),
  );
  const using = (s: string, other: string) => !!uses.get(s)?.has(other);
  // Whether `from` gets to `to` along `uses`: `to` using `from` would then
  // close a loop.
  const reaches = (from: string, to: string) => {
    const seen = new Set([from]);
    for (const at of seen)
      for (const next of uses.get(at) || []) {
        if (next === to) return true;
        seen.add(next);
      }
    return false;
  };
  const unused = (subgraph: string, other: string): Hidden => ({
    kind: "unused",
    subgraph,
    other,
    loop: reaches(other, subgraph),
  });
  // D1: why `subgraph` doesn't see a type, or null when it does. A type
  // with no home has its own error.
  const typeHidden = (subgraph: string, type: string): Hidden | null => {
    const home = cut.types.get(type);
    return home === undefined || home === subgraph
      ? null
      : !using(subgraph, home)
        ? unused(subgraph, home)
        : !exported.get(home)!.has(type)
          ? { kind: "unexported", other: home, type }
          : null;
  };
  // D2: a link lives where both its ends do, else at the end whose subgraph
  // uses the other's.
  const linkHome = (link: string): string | undefined => {
    const t = doc.links.get(link);
    const from = cut.types.get(text(t?.from)),
      to = cut.types.get(text(t?.to));
    if (from === undefined || to === undefined) return undefined;
    return from === to || using(from, to)
      ? from
      : using(to, from)
        ? to
        : undefined;
  };
  // D6: why a rule or chain of `subgraph` can't read a link, or null: its
  // own, or one of a subgraph it uses when it sees both its ends.
  const linkHidden = (subgraph: string, link: string): Hidden | null => {
    const home = linkHome(link),
      t = doc.links.get(link);
    return home === undefined || home === subgraph
      ? null
      : !using(subgraph, home)
        ? unused(subgraph, home)
        : (typeHidden(subgraph, text(t?.from)) ??
          typeHidden(subgraph, text(t?.to)));
  };
  // D6: likewise a relation: its own, or one of a subgraph it uses when it
  // can read every link that implies it.
  const relationHidden = (
    subgraph: string,
    relation: string,
  ): Hidden | null => {
    const home = cut.relations.get(relation);
    if (home === undefined || home === subgraph) return null;
    if (!using(subgraph, home)) return unused(subgraph, home);
    for (const link of names(doc.links))
      if (texts(doc.links.get(link)!.implies).includes(relation)) {
        const hidden = linkHidden(subgraph, link);
        if (hidden) return hidden;
      }
    return null;
  };
  // D5: a mapping's writes, each in the words its error names it by:
  // bindings with props fill, those that only create create, and it states
  // its links.
  const mappingWrites = (m: Table) => {
    const fills: Write[] = [],
      creates: (Write & { binding: string; type: string })[] = [],
      lookups: { binding: string; type: string }[] = [];
    const bind = tablesOf(m.bind);
    for (const binding of names(bind)) {
      const b = bind.get(binding)!,
        type = text(b.type),
        subgraph = cut.types.get(type);
      if (subgraph === undefined) continue;
      if (isRecord(b.props) && Object.keys(b.props).length)
        fills.push({
          words: `bind.${binding} fills \`${type}\``,
          subgraph,
          type,
        });
      else if (b.missing === "create")
        creates.push({
          words: `bind.${binding} creates \`${type}\``,
          subgraph,
          binding,
          type,
        });
      else lookups.push({ binding, type });
    }
    const stated = sortedSet(
      (Array.isArray(m.links) ? m.links : [])
        .filter(isRecord)
        .map((l) => text(l.link)),
    ).flatMap((link): Write[] => {
      const subgraph = linkHome(link);
      return subgraph === undefined
        ? []
        : [{ words: `it states link \`${link}\``, subgraph }];
    });
    return { fills, creates, lookups, links: stated };
  };
  const mappingHome = (m: Table): string | null => {
    const w = mappingWrites(m);
    const fills = sortedSet([...w.fills, ...w.links].map((x) => x.subgraph)),
      creates = sortedSet(w.creates.map((x) => x.subgraph));
    return fills.length === 1
      ? fills[0]!
      : !fills.length && creates.length === 1
        ? creates[0]!
        : null;
  };
  // D5r: a route's writes: a type it may create, one it only fills, and the
  // links it lists.
  const routeWrites = (r: Table) => {
    const fills: Write[] = [],
      creates: Write[] = [],
      resolves: string[] = [];
    const types = tablesOf(r.types);
    for (const type of names(types)) {
      const t = types.get(type)!,
        subgraph = cut.types.get(type);
      if (subgraph === undefined) continue;
      if (t.create === true)
        creates.push({ words: `it creates \`${type}\``, subgraph, type });
      else if (texts(t.props).length)
        fills.push({ words: `it fills \`${type}\``, subgraph, type });
      else resolves.push(type);
    }
    const stated = sortedSet(texts(r.links)).flatMap((link): Write[] => {
      const subgraph = linkHome(link);
      return subgraph === undefined
        ? []
        : [{ words: `it states link \`${link}\``, subgraph }];
    });
    return { fills, creates, resolves, links: stated };
  };
  const routeHome = (r: Table): string | null => {
    const w = routeWrites(r);
    const homes = sortedSet(
      [...w.fills, ...w.creates, ...w.links].map((x) => x.subgraph),
    );
    return homes.length === 1 ? homes[0]! : null;
  };
  return {
    exported,
    using,
    reaches,
    typeHidden,
    linkHidden,
    relationHidden,
    linkHome,
    mappingWrites,
    mappingHome,
    routeWrites,
    routeHome,
  };
}

/** Every home of a cut, written or derived (D2, D3, D5, D5r, D5e), and its bridges. */
function homesOf(cut: Cut, doc: Doc): { homes: Homes; bridges: string[] } {
  const scope = scopeOf(cut, doc);
  const links = new Map(
    names(doc.links).flatMap((l): [string, string][] => {
      const home = scope.linkHome(l);
      return home === undefined ? [] : [[l, home]];
    }),
  );
  return {
    homes: {
      types: cut.types,
      links,
      relations: cut.relations,
      rules: cut.rules,
      constraints: cut.constraints,
      mappings: new Map(
        names(doc.mappings).map((m) => [
          m,
          scope.mappingHome(doc.mappings.get(m)!),
        ]),
      ),
      routes: new Map(
        names(doc.extractions).map((r) => [
          r,
          scope.routeHome(doc.extractions.get(r)!),
        ]),
      ),
      // D5e: an enrichment lives with the type it fills.
      enrichments: new Map(
        names(doc.enrichments).flatMap((e): [string, string][] => {
          const home = cut.types.get(text(doc.enrichments.get(e)!.type));
          return home === undefined ? [] : [[e, home]];
        }),
      ),
    },
    bridges: [...links.keys()].filter((l) => {
      const t = doc.links.get(l)!;
      return cut.types.get(text(t.from)) !== cut.types.get(text(t.to));
    }),
  };
}

/**
 * The crossings of a cut (contract 2.2's X rows): what its links, chains,
 * rules, mappings, routes and enrichments do that the subgraphs' `uses`
 * and `exports` don't allow, each once. An item with no home is skipped:
 * its own error says why it has none.
 */
function crossingsOf(cut: Cut, doc: Doc): Explained[] {
  const scope = scopeOf(cut, doc);
  const found: Explained[] = [];
  // D3: every step of a chain is readable from its owner's home.
  const chain = (owner: string, item: string, home: string, t: Table) => {
    const steps = (Array.isArray(t.chain) ? t.chain : []).flatMap(texts);
    for (const step of [...new Set(steps)]) {
      const hidden = doc.links.has(step)
        ? scope.linkHidden(home, step)
        : scope.relationHidden(home, step);
      if (hidden)
        found.push(
          problem("chain_step_hidden", item, { owner, home, step, hidden }),
        );
    }
  };
  for (const link of names(doc.links)) {
    const t = doc.links.get(link)!,
      item = `link.${link}`,
      from = text(t.from),
      to = text(t.to);
    const fromHome = cut.types.get(from),
      toHome = cut.types.get(to);
    if (fromHome === undefined || toHome === undefined) continue;
    const home = scope.linkHome(link);
    if (home === undefined) {
      // The end that can use the other: the from end, unless that would
      // close a loop.
      const user = scope.reaches(toHome, fromHome) ? toHome : fromHome;
      found.push(
        problem("link_unbridged", item, {
          link,
          from,
          fromHome,
          to,
          toHome,
          user,
          use: user === fromHome ? toHome : fromHome,
        }),
      );
      continue;
    }
    // D2: a bridge's far end is exported by its home.
    const [type, other] = home === fromHome ? [to, toHome] : [from, fromHome];
    if (other !== home && !scope.exported.get(other)!.has(type))
      found.push(
        problem("end_not_exported", item, { link, home, type, other }),
      );
    for (const relation of sortedSet(texts(t.implies))) {
      const other = cut.relations.get(relation);
      if (other !== undefined && other !== home)
        found.push(
          problem("implies_across", item, { link, home, relation, other }),
        );
    }
    chain(link, item, home, t);
  }
  for (const relation of names(doc.relations)) {
    const t = doc.relations.get(relation)!,
      item = `relation.${relation}`,
      home = cut.relations.get(relation);
    if (home === undefined) continue;
    const declared = [
      ...sortedSet(texts(t.implies)).map((target) => ["implies", target]),
      ...(text(t.inverse_of)
        ? [["is the inverse of", text(t.inverse_of)]]
        : []),
    ] as ["implies" | "is the inverse of", string][];
    for (const [how, target] of declared) {
      const other = cut.relations.get(target);
      if (other !== undefined && other !== home)
        found.push(
          problem("relation_across", item, {
            relation,
            home,
            how,
            target,
            other,
          }),
        );
    }
    chain(relation, item, home, t);
  }
  // The rules that define each predicate only rules define, in name order.
  const rules = names(doc.rules).map((name) => ({
    name,
    ...datalogNames(text(doc.rules.get(name)!.datalog)),
  }));
  const isPrivate = (p: string) =>
    !doc.types.has(p) && !doc.links.has(p) && !doc.relations.has(p);
  const definers = (predicate: string) =>
    rules.filter((r) => r.heads.includes(predicate)).map((r) => r.name);
  for (const kind of ["rules", "constraints"] as const)
    for (const name of names(doc[kind])) {
      const home = cut[kind].get(name);
      if (home === undefined) continue;
      const what = WHAT[kind] as "rule" | "constraint",
        item = `${what}.${name}`;
      const { heads, reads } = datalogNames(text(doc[kind].get(name)!.datalog));
      // D6: what it reads.
      for (const predicate of sortedSet(reads)) {
        if (isPrivate(predicate)) {
          // A predicate it defines itself is D7's to judge.
          if (kind === "rules" && heads.includes(predicate)) continue;
          const other = definers(predicate)
            .map((r) => cut.rules.get(r))
            .find((h) => h !== undefined && h !== home);
          if (other !== undefined)
            found.push(
              problem("rule_reads_private", item, {
                what,
                name,
                home,
                reads: predicate,
                other,
              }),
            );
          continue;
        }
        const hidden = doc.types.has(predicate)
          ? scope.typeHidden(home, predicate)
          : doc.links.has(predicate)
            ? scope.linkHidden(home, predicate)
            : scope.relationHidden(home, predicate);
        if (hidden)
          found.push(
            problem("rule_reads_hidden", item, {
              what,
              name,
              home,
              reads: predicate,
              hidden,
            }),
          );
      }
      if (kind !== "rules") continue;
      // D7: what it derives: a link or relation of its own subgraph, or a
      // predicate whose rules all share one.
      for (const head of sortedSet(heads)) {
        if (isPrivate(head)) {
          const first = definers(head)[0]!,
            other = cut.rules.get(first);
          if (first !== name && other !== undefined && other !== home)
            found.push(
              problem("rule_shares_predicate", item, {
                rule: name,
                home,
                predicate: head,
                first,
                other,
              }),
            );
          continue;
        }
        const other = doc.links.has(head)
          ? scope.linkHome(head)
          : cut.relations.get(head);
        if (!doc.types.has(head) && other !== undefined && other !== home)
          found.push(
            problem("rule_foreign_head", item, {
              rule: name,
              home,
              head: doc.links.has(head) ? "link" : "relation",
              name: head,
              other,
            }),
          );
      }
    }
  // The two smallest subgraphs something writes into, each with its first
  // write (fills, then creates, then links; each by name).
  const span = (writes: Write[]): { a: Write; b: Write } => {
    const [a, b] = sortedSet(writes.map((w) => w.subgraph));
    return {
      a: writes.find((w) => w.subgraph === a)!,
      b: writes.find((w) => w.subgraph === b)!,
    };
  };
  for (const mapping of names(doc.mappings)) {
    const t = doc.mappings.get(mapping)!,
      item = `mapping.${mapping}`,
      w = scope.mappingWrites(t);
    const fills = sortedSet([...w.fills, ...w.links].map((x) => x.subgraph)),
      creates = sortedSet(w.creates.map((x) => x.subgraph));
    if (fills.length > 1 || (!fills.length && creates.length > 1)) {
      found.push(
        problem("mapping_spans_subgraphs", item, {
          mapping,
          ...span([...w.fills, ...w.creates, ...w.links]),
        }),
      );
      continue;
    }
    const home = fills[0] ?? creates[0];
    if (home === undefined) continue;
    for (const c of w.creates)
      if (c.subgraph !== home)
        found.push(
          problem("mapping_creates_foreign", item, {
            mapping,
            home,
            type: c.type,
            other: c.subgraph,
            binding: c.binding,
          }),
        );
    // Its lookups, and the bindings of its parent that its links end at.
    const parent = tablesOf(doc.mappings.get(text(t.parent))?.bind);
    const ends = sortedSet(
      (Array.isArray(t.links) ? t.links : [])
        .filter(isRecord)
        .flatMap((l) => [text(l.from), text(l.to)])
        .filter((end) => end.startsWith("parent.")),
    ).map((binding) => ({
      binding,
      type: text(parent.get(binding.slice("parent.".length))?.type),
    }));
    for (const { binding, type } of [...w.lookups, ...ends]) {
      const hidden = scope.typeHidden(home, type);
      if (hidden)
        found.push(
          problem("mapping_resolves_hidden", item, {
            mapping,
            home,
            type,
            binding,
            hidden,
          }),
        );
    }
  }
  for (const route of names(doc.extractions)) {
    const item = `extraction.${route}`,
      w = scope.routeWrites(doc.extractions.get(route)!),
      writes = [...w.fills, ...w.creates, ...w.links];
    const [home, second] = sortedSet(writes.map((x) => x.subgraph));
    if (second !== undefined) {
      found.push(
        problem("route_spans_subgraphs", item, { route, ...span(writes) }),
      );
      continue;
    }
    if (home === undefined) continue;
    for (const type of w.resolves) {
      const hidden = scope.typeHidden(home, type);
      if (hidden)
        found.push(
          problem("route_resolves_hidden", item, { route, home, type, hidden }),
        );
    }
  }
  // D5e: an enrichment's work history link lives with its type.
  for (const enrichment of names(doc.enrichments)) {
    const t = doc.enrichments.get(enrichment)!,
      type = text(t.type),
      home = cut.types.get(type),
      link = isRecord(t.work_history) ? text(t.work_history.link) : "",
      other = scope.linkHome(link);
    if (home !== undefined && other !== undefined && other !== home)
      found.push(
        problem("enrichment_spans_subgraphs", `enrichment.${enrichment}`, {
          enrichment,
          type,
          home,
          link,
          other,
        }),
      );
  }
  return found;
}

/**
 * The crossings of a resolved cut over its two files (pass 2 of the
 * engine's check), as the engine lists them. It takes only a Resolved, so
 * it never runs on a file or plan with a structural error.
 */
export const crossings = (
  cut: Resolved,
  ontologyToml: string,
  mappingsToml: string,
): BoundaryProblem[] =>
  listed(crossingsOf(cutOf(cut), readDoc(ontologyToml, mappingsToml))).map(
    bare,
  );

/** A file's cut and its problems: its structural errors, else its crossings. */
function checkDoc(doc: Doc): Explained[] {
  const file = resolveDoc(doc);
  return file.kind === "refused"
    ? file.problems
    : file.kind === "split"
      ? listed(crossingsOf(cutOf(file.resolved), doc))
      : [];
}

/**
 * Everything wrong with the subgraphs of two files, as the engine checks
 * any definition: the structural errors, and only when there is none, the
 * crossings. None for a whole version, but a `subgraph` key it must not have.
 */
export const checkFile = (
  ontologyToml: string,
  mappingsToml: string,
): BoundaryProblem[] => checkDoc(readDoc(ontologyToml, mappingsToml)).map(bare);

/**
 * A version's subgraphs, read from its two files. Whole when ontology.toml
 * has no `[subgraphs]` table, or it isn't a table, or it is empty: nothing
 * else is read then. Never throws: a file that doesn't parse is whole, and
 * a split that breaks the grammar or crosses its own boundaries is a split
 * with `problems`, holding the homes that could still be read.
 *
 * @example
 * layoutOf('version = "draft"\n[types.Order]\ndescription = "A purchase."', "").kind; // "whole"
 * layoutOf('[subgraphs.core]\ndescription = "Orders."\n[types.Order]\nsubgraph = "core"\ndescription = "A purchase."', ""); // { kind: "split", subgraphs: [{ name: "core", description: "Orders.", uses: [], exports: [] }], homes: …, bridges: [], problems: [] }
 */
export function layoutOf(ontologyToml: string, mappingsToml: string): Layout {
  // The whole check first: no other work for a version without subgraphs.
  if (!DECLARES.test(ontologyToml)) return { kind: "whole" };
  const doc = readDoc(ontologyToml, mappingsToml);
  const [first, ...rest] = subgraphsOfTables(doc.declared);
  if (!first) return { kind: "whole" };
  return {
    kind: "split",
    subgraphs: [first, ...rest],
    ...homesOf(written(doc, doc.declared), doc),
    problems: checkDoc(doc).map(bare),
  };
}

/**
 * A layout's subgraphs as the WFE lists them on a version: name,
 * description and how many types each holds, in name order.
 */
export const subgraphsOf = (layout: Layout): OntologyVersionSubgraph[] =>
  layout.kind === "whole"
    ? []
    : layout.subgraphs.map((s) => ({
        name: s.name,
        description: s.description,
        types: [...layout.homes.types.values()].filter((h) => h === s.name)
          .length,
      }));

// ---------------------------------------------------------------- A partition

/** Where a partition leaves an item it did not name. */
type Placement = { kind: "at"; subgraph: string } | { kind: "unplaced" };

/** A partition with every item homed or unplaced, or its pass-1 errors. */
export type PlanResolution =
  | { kind: "placed"; resolved: Resolved }
  | { kind: "refused"; problems: BoundaryProblem[] };

/** A partition's `homes` map as a Map, strings only; anything else is empty. */
const planHomes = (v: unknown) =>
  new Map(
    isRecord(v)
      ? Object.entries(v).filter(
          (e): e is [string, string] => typeof e[1] === "string",
        )
      : [],
  );

/**
 * What a partition makes of a version (contract 3.3 steps 1 and 2). The
 * homes it writes, and the homes a split parent's relations, rules and
 * constraints keep while the plan still declares their subgraph, are
 * checked for structure (pass 1, with `plan_unknown_item`). Then every
 * other relation, rule and constraint is placed with what must share its
 * home: in a plan of one subgraph, there; else by the homes the derived
 * rules force, then by what it reads; one that names nothing with a home
 * is unplaced. A plan with no subgraph is the API's to refuse, and reads
 * here as every type unhomed.
 */
export const resolvePlan = (
  bundle: Pick<AgentBundle, "ontologyToml" | "mappingsToml">,
  plan: OntologyPartition,
): PlanResolution => {
  const placed = resolvePlanDoc(
    readDoc(bundle.ontologyToml, bundle.mappingsToml),
    plan,
  );
  return placed.kind === "refused"
    ? { kind: "refused", problems: placed.problems.map(bare) }
    : placed;
};

function resolvePlanDoc(
  doc: Doc,
  plan: OntologyPartition,
): Exclude<PlanResolution, { kind: "refused" }> | Refused {
  const declared = new Map(
    (isRecord(plan.subgraphs) ? Object.entries(plan.subgraphs) : []).map(
      ([name, s]): [string, Table] => [name, isRecord(s) ? s : {}],
    ),
  );
  const homes = isRecord(plan.homes) ? plan.homes : { types: {} };
  const named: Record<Kind, Map<string, string>> = {
    types: planHomes(homes.types),
    relations: planHomes(homes.relations),
    rules: planHomes(homes.rules),
    constraints: planHomes(homes.constraints),
  };
  const items: Record<Kind, Map<string, Table>> = {
    types: doc.types,
    relations: doc.relations,
    rules: doc.rules,
    constraints: doc.constraints,
  };
  const found: Explained[] = [];
  const judged: Record<Kind, Map<string, unknown>> = {
    types: new Map(),
    relations: new Map(),
    rules: new Map(),
    constraints: new Map(),
  };
  const pending: ItemRef[] = [];
  for (const kind of ["types", "relations", "rules", "constraints"] as const) {
    for (const name of names(named[kind]))
      if (!items[kind].has(name))
        found.push(
          problem("plan_unknown_item", `${WHAT[kind]}.${name}`, {
            what: WHAT[kind],
            name,
          }),
        );
    for (const name of names(items[kind])) {
      const kept = items[kind].get(name)!.subgraph;
      if (named[kind].has(name)) judged[kind].set(name, named[kind].get(name));
      // Every type is named. A relation, rule or constraint left out keeps
      // the home a split parent gave it while the plan declares it.
      else if (kind === "types") judged.types.set(name, undefined);
      else if (
        doc.declared.size &&
        typeof kept === "string" &&
        declared.has(kept)
      )
        judged[kind].set(name, kept);
      else pending.push({ kind, name });
    }
  }
  found.push(...structure(doc, declared, judged, true));
  if (found.length) return { kind: "refused", problems: listed(found) };
  const home = (m: Map<string, unknown>) => m as Map<string, string>;
  const cut: Cut = {
    subgraphs: subgraphsOfTables(declared),
    types: home(judged.types),
    relations: home(judged.relations),
    rules: home(judged.rules),
    constraints: home(judged.constraints),
  };
  const unplaced: ItemRef[] = [];
  for (const [item, placement] of place(cut, doc, pending))
    if (placement.kind === "at")
      cut[item.kind].set(item.name, placement.subgraph);
    else unplaced.push(item);
  return { kind: "placed", resolved: resolved(cut, unplaced) };
}

/**
 * Where each pending relation, rule and constraint goes (contract 3.3 step
 * 2). It looks only at types, links and the homes `cut` already holds,
 * never at an item it places itself, except for the last step, which runs
 * once after the others: so the order pending items come in changes nothing.
 */
function place(cut: Cut, doc: Doc, pending: ItemRef[]): [ItemRef, Placement][] {
  if (cut.subgraphs.length === 1)
    return pending.map((item) => [
      item,
      { kind: "at", subgraph: cut.subgraphs[0]!.name },
    ]);
  const scope = scopeOf(cut, doc);
  const key = (i: ItemRef) => `${i.kind}.${i.name}`;
  const isPending = new Set(pending.map(key));
  // Each rule's and constraint's names, read once: the editor places a
  // draft on every change.
  const parsed = new Map<string, ReturnType<typeof datalogNames>>();
  const datalog = (kind: "rules" | "constraints", name: string) => {
    const id = `${kind}.${name}`;
    if (!parsed.has(id))
      parsed.set(id, datalogNames(text(doc[kind].get(name)!.datalog)));
    return parsed.get(id)!;
  };
  // A rule's heads; a constraint derives only `violation`, which is no
  // predicate of the ontology.
  const heads = (i: ItemRef) =>
    i.kind === "rules" ? datalog("rules", i.name).heads : [];
  const reads = (i: ItemRef) =>
    i.kind === "relations" ? [] : datalog(i.kind, i.name).reads;
  // A predicate only rules define: no type, link or relation.
  const isPrivate = (p: string) =>
    !doc.types.has(p) && !doc.links.has(p) && !doc.relations.has(p);
  // What a relation declares of others: `implies` and `inverse_of`.
  const declares = (relation: string) => {
    const t = doc.relations.get(relation)!;
    return [
      ...texts(t.implies),
      ...(text(t.inverse_of) ? [text(t.inverse_of)] : []),
    ];
  };

  // Groups: pending items that must share a home.
  const parent = new Map(pending.map((i) => [key(i), key(i)]));
  const find = (k: string): string => {
    const p = parent.get(k)!;
    if (p === k) return k;
    const root = find(p);
    parent.set(k, root);
    return root;
  };
  const union = (a: string, b: string) => parent.set(find(a), find(b));
  const pendingRules = pending.filter((i) => i.kind === "rules");
  for (const rule of pendingRules)
    for (const head of heads(rule)) {
      // The rules that define one predicate, and the relation they derive.
      for (const other of pendingRules)
        if (heads(other).includes(head)) union(key(rule), key(other));
      if (isPending.has(`relations.${head}`))
        union(key(rule), `relations.${head}`);
      // The pending rules and constraints that read a predicate it defines.
      if (isPrivate(head))
        for (const reader of pending)
          if (reads(reader).includes(head)) union(key(rule), key(reader));
    }
  for (const relation of pending.filter((i) => i.kind === "relations"))
    for (const other of declares(relation.name))
      if (isPending.has(`relations.${other}`))
        union(key(relation), `relations.${other}`);
  const groups = new Map<string, ItemRef[]>();
  for (const item of pending) {
    const root = find(key(item));
    groups.set(root, [...(groups.get(root) || []), item]);
  }

  const homed = (kind: PlacedKind) =>
    names(cut[kind]).map((name) => ({ kind, name }) satisfies ItemRef);
  const homedRules = homed("rules"),
    homedReaders = [...homedRules, ...homed("constraints")];
  const homeOf = (i: ItemRef) => cut[i.kind].get(i.name)!;
  const some = (homes: (string | undefined)[]) =>
    sortedSet(homes.filter((h): h is string => h !== undefined));

  // The homes D3, D6 and D7 already fix for a group.
  const forced = (group: ItemRef[]) => {
    const relations = group
        .filter((i) => i.kind === "relations")
        .map((i) => i.name),
      defined = group.flatMap(heads),
      read = group.flatMap(reads).filter(isPrivate);
    return some([
      // A link that implies one of its relations, or that a rule derives.
      ...names(doc.links)
        .filter(
          (l) =>
            texts(doc.links.get(l)!.implies).some((r) =>
              relations.includes(r),
            ) || defined.includes(l),
        )
        .map(scope.linkHome),
      // A homed relation a rule derives, or that declares or is declared
      // by one of its relations.
      ...names(cut.relations)
        .filter(
          (r) =>
            defined.includes(r) ||
            declares(r).some((x) => relations.includes(x)) ||
            relations.some((x) => declares(x).includes(r)),
        )
        .map((r) => cut.relations.get(r)),
      // A homed rule that defines a predicate the group defines or reads,
      // or derives one of its relations: a rule derives only its own
      // subgraph's relations.
      ...homedRules
        .filter((r) =>
          heads(r).some(
            (h) =>
              relations.includes(h) ||
              (isPrivate(h) && (defined.includes(h) || read.includes(h))),
          ),
        )
        .map(homeOf),
      // A homed rule or constraint that reads a predicate the group defines.
      ...homedReaders
        .filter((r) =>
          reads(r).some((p) => isPrivate(p) && defined.includes(p)),
        )
        .map(homeOf),
    ]);
  };
  // The homes of what a group reads.
  const readHomes = (group: ItemRef[]) =>
    some([
      ...group.flatMap(reads).flatMap((p) => {
        const link = doc.links.get(p);
        return link
          ? [
              scope.linkHome(p),
              cut.types.get(text(link.from)),
              cut.types.get(text(link.to)),
            ]
          : [cut.types.get(p), cut.relations.get(p)];
      }),
      ...group
        .filter((i) => i.kind === "relations")
        .flatMap((i) => {
          const chain = doc.relations.get(i.name)!.chain;
          return (Array.isArray(chain) ? chain : []).flatMap(texts);
        })
        .map((step) =>
          doc.links.has(step) ? scope.linkHome(step) : cut.relations.get(step),
        ),
    ]);

  const placed = new Map<string, Placement>();
  const waiting: ItemRef[][] = [];
  for (const group of groups.values()) {
    const fixed = forced(group),
      read = fixed.length ? [] : readHomes(group);
    // The one read home that uses every other, else the first by name.
    const subgraph =
      fixed[0] ??
      read.find((h) => read.every((o) => o === h || scope.using(h, o))) ??
      read[0];
    if (subgraph === undefined) waiting.push(group);
    else for (const i of group) placed.set(key(i), { kind: "at", subgraph });
  }
  // A group with neither goes beside the rules and constraints, homed or
  // placed above, that read one of its relations: of their subgraphs, the
  // first by name (never the subgraph of the reader first by name).
  const settled = new Map<string, Placement>(placed);
  for (const group of waiting) {
    const relations = group
      .filter((i) => i.kind === "relations")
      .map((i) => i.name);
    const [subgraph] = some(
      [...homedReaders, ...pending.filter((i) => i.kind !== "relations")]
        .filter((r) => reads(r).some((p) => relations.includes(p)))
        .map((r) => {
          const at = placed.get(key(r));
          return (
            cut[r.kind].get(r.name) ??
            (at?.kind === "at" ? at.subgraph : undefined)
          );
        }),
    );
    for (const i of group)
      settled.set(
        key(i),
        subgraph === undefined
          ? { kind: "unplaced" }
          : { kind: "at", subgraph },
      );
  }
  return pending.map((i) => [i, settled.get(key(i))!]);
}

/**
 * What a partition makes of a version, as the engine's Revise judges it
 * (contract 3.3): its ontology.toml with the cut written in, and that
 * file's layout, only when nothing is wrong; else the problems. Pass 1
 * (the plan's structure, resolvePlan) ends it alone; pass 2 lists the
 * crossings and one `plan_unplaced` an item nothing could place, together.
 * mappings.toml never changes.
 */
export function checkPlan(
  bundle: Pick<AgentBundle, "ontologyToml" | "mappingsToml">,
  plan: OntologyPartition,
): { ontologyToml: string; layout: Layout } | { problems: BoundaryProblem[] } {
  const judged = judgePlan(bundle, plan);
  if ("problems" in judged) return { problems: judged.problems.map(bare) };
  const ontologyToml = renderSplit(bundle.ontologyToml, judged.cut);
  return { ontologyToml, layout: layoutOf(ontologyToml, bundle.mappingsToml) };
}

/** A partition's cut when nothing is wrong with it, else its problems (both passes). */
function judgePlan(
  bundle: Pick<AgentBundle, "ontologyToml" | "mappingsToml">,
  plan: OntologyPartition,
): { cut: Resolved } | { problems: Explained[] } {
  const doc = readDoc(bundle.ontologyToml, bundle.mappingsToml);
  const plan1 = resolvePlanDoc(doc, plan);
  if (plan1.kind === "refused") return { problems: plan1.problems };
  const { resolved: cut } = plan1;
  const problems = listed([
    ...crossingsOf(cutOf(cut), doc),
    ...cut.unplaced.map((i) =>
      problem("plan_unplaced", `${WHAT[i.kind]}.${i.name}`, {
        what: WHAT[i.kind],
        name: i.name,
      }),
    ),
  ]);
  return problems.length ? { problems } : { cut };
}

/**
 * What is wrong with a partition, as checkPlan lists it, each problem with
 * what it is about (`detail`); none for a plan checkPlan takes.
 *
 * @example
 * explainPlan(bundle, plan)[0]?.detail; // { boundary: "link_unbridged", link: "billed_to", user: "billing", use: "core", … }
 */
export const explainPlan = (
  bundle: Pick<AgentBundle, "ontologyToml" | "mappingsToml">,
  plan: OntologyPartition,
): Explained[] => {
  const judged = judgePlan(bundle, plan);
  return "problems" in judged ? judged.problems : [];
};

/**
 * A split version's own partition: its subgraphs and the home of every
 * type. Relations, rules and constraints are left out, so a re-cut keeps
 * the homes they have.
 */
export const planOf = (
  layout: Extract<Layout, { kind: "split" }>,
): OntologyPartition => ({
  subgraphs: Object.fromEntries(
    layout.subgraphs.map((s) => [
      s.name,
      {
        description: s.description,
        ...(s.uses.length ? { uses: [...s.uses] } : {}),
        ...(s.exports.length ? { exports: [...s.exports] } : {}),
      },
    ]),
  ),
  homes: { types: Object.fromEntries(layout.homes.types) },
});

/**
 * A partition as one string that is the same for the same cut, however it
 * was written: keys sorted, `uses` and `exports` sorted and without
 * repeats, empty lists and empty optional maps left out.
 *
 * @example
 * canonicalPartition({ subgraphs: { core: { description: "All.", uses: [] } }, homes: { types: { B: "core", A: "core" }, rules: {} } }); // '{"subgraphs":{"core":{"description":"All."}},"homes":{"types":{"A":"core","B":"core"}}}'
 */
export function canonicalPartition(plan: OntologyPartition): string {
  const sorted = <T>(m: Record<string, T> | undefined) =>
    Object.entries(m || {}).sort(([a], [b]) => byText(a, b));
  const list = (key: string, values: string[] | undefined) =>
    values?.length ? { [key]: sortedSet(values) } : {};
  const placed = (kind: PlacedKind) => {
    const homes = sorted(plan.homes[kind]);
    return homes.length ? { [kind]: Object.fromEntries(homes) } : {};
  };
  return JSON.stringify({
    subgraphs: Object.fromEntries(
      sorted(plan.subgraphs).map(([name, s]) => [
        name,
        {
          description: s.description,
          ...list("uses", s.uses),
          ...list("exports", s.exports),
        },
      ]),
    ),
    homes: {
      types: Object.fromEntries(sorted(plan.homes.types)),
      ...placed("relations"),
      ...placed("rules"),
      ...placed("constraints"),
    },
  });
}

// ---------------------------------------------------------------- Rendering

/**
 * A string as the engine's renderer writes it (the `toml` crate's display):
 * a basic string when it needs no escape, else a literal one when it holds
 * no `'`, else the multi-line forms, else a basic string with escapes.
 *
 * @example
 * tomlString("Plans and invoices."); // '"Plans and invoices."'
 * tomlString('The "core" accounts.'); // "'The \"core\" accounts.'"
 * tomlString("C:\\accounts"); // "'C:\\accounts'"
 * tomlString("it's \"core\""); // '"""it\'s "core""""'
 */
export function tomlString(value: string): string {
  const run = (quote: string) =>
    Math.max(
      0,
      ...(value.match(new RegExp(`${quote}+`, "g")) || []).map((m) => m.length),
    );
  // Control characters but tab and newline need escape codes.
  // eslint-disable-next-line no-control-regex
  const codes = /[\u0000-\u0008\u000b-\u001f\u007f]/.test(value),
    escape = value.includes("\\"),
    newline = value.includes("\n"),
    singles = run("'"),
    doubles = run('"');
  const escaped = (multiline: boolean) => {
    let out = "",
      quotes = 0;
    for (const c of value) {
      quotes = c === '"' ? quotes + 1 : 0;
      const code = c.charCodeAt(0),
        quote = c === '"' && quotes > (multiline ? 2 : 0);
      // An escaped quote starts the run over.
      if (quote) quotes = 0;
      out += quote
        ? '\\"'
        : c === "\b"
          ? "\\b"
          : c === "\t"
            ? "\\t"
            : c === "\n" && !multiline
              ? "\\n"
              : c === "\f"
                ? "\\f"
                : c === "\r"
                  ? "\\r"
                  : c === "\\"
                    ? "\\\\"
                    : (code <= 0x1f && c !== "\n") || code === 0x7f
                      ? `\\u${code.toString(16).toUpperCase().padStart(4, "0")}`
                      : c;
    }
    return out;
  };
  const lead = newline ? "\n" : "";
  if (!codes && !escape && !doubles && !newline) return `"${escaped(false)}"`;
  if (!codes && !singles && !newline) return `'${value}'`;
  if (!codes && !escape && doubles <= 2) return `"""${lead}${escaped(true)}"""`;
  if (!codes && singles <= 2) return `'''${lead}${value}'''`;
  return newline ? `"""${lead}${escaped(true)}"""` : `"${escaped(false)}"`;
}

const HEADER = /^\s*\[\s*([A-Za-z0-9_-]+)(?:\s*\.\s*([^\].]+?))?\s*\]\s*$/,
  HOMED = ["types", "relations", "rules", "constraints"];

/**
 * ontology.toml without its subgraphs: every `[subgraphs.*]` table and every
 * `subgraph` line of a type, relation, rule or constraint removed, and not
 * one other byte. A rendered split file gives the rendered unsplit file.
 */
export function withoutMembership(ontologyToml: string): string {
  const kept: string[] = [];
  // The table a line is in, and whether it is a `[kind.name]` table itself
  // (not a table inside one, where `subgraph` could be a property's name).
  let table = "",
    item = false;
  for (const line of ontologyToml.split("\n")) {
    const header = /^\s*\[/.test(line);
    if (header) {
      const named = HEADER.exec(line);
      table = named?.[1] || /^\s*\[\s*([A-Za-z0-9_-]+)/.exec(line)?.[1] || "";
      item = !!named?.[2];
    }
    // A subgraph's table goes with the blank line that follows it.
    if (table === "subgraphs") continue;
    if (
      !header &&
      item &&
      HOMED.includes(table) &&
      /^\s*subgraph\s*=/.test(line)
    )
      continue;
    kept.push(line);
  }
  return kept.join("\n");
}

/**
 * A subgraph's own table as the engine renders it, which is also its draft
 * item's snippet (`subgraph.<name>`): `description`, then `uses`, then
 * `exports`, an empty list not written.
 *
 * @example
 * renderSubgraph({ name: "billing", description: "Invoices.", uses: ["core"], exports: [] }); // '[subgraphs.billing]\ndescription = "Invoices."\nuses = ["core"]'
 */
export const renderSubgraph = (s: Subgraph): string =>
  [
    `[subgraphs.${s.name}]`,
    `description = ${tomlString(s.description)}`,
    ...(s.uses.length ? [`uses = [${s.uses.map(tomlString).join(", ")}]`] : []),
    ...(s.exports.length
      ? [`exports = [${s.exports.map(tomlString).join(", ")}]`]
      : []),
  ].join("\n");

/**
 * A draft item's snippet with its home: `subgraph` as the first key of its
 * own table, or no `subgraph` for none. Every other line stays.
 *
 * @example
 * renderItem('[rules.due]\ndescription = "Due."\n', "billing"); // '[rules.due]\nsubgraph = "billing"\ndescription = "Due."\n'
 * renderItem('[rules.due]\nsubgraph = "billing"\ndescription = "Due."\n', undefined); // '[rules.due]\ndescription = "Due."\n'
 */
export function renderItem(toml: string, home: string | undefined): string {
  const lines = withoutMembership(toml).split("\n");
  const at = lines.findIndex((line) => {
    const [, kind, name] = HEADER.exec(line) || [];
    return !!name && HOMED.includes(kind!);
  });
  if (home !== undefined && at >= 0)
    lines.splice(at + 1, 0, `subgraph = ${tomlString(home)}`);
  return lines.join("\n");
}

// Each table's keys in the order the engine writes them, the rest after
// them by name (engine:crates/agent/src/snippet.rs KEY_ORDER), and an
// inline table's (INLINE_ORDER).
const KEY_ORDER: Record<string, readonly string[]> = {
  subgraphs: ["description", "uses", "exports"],
  types: ["subgraph", "description", "props", "key", "names", "identifiers"],
  links: [
    "from",
    "to",
    "description",
    "cardinality",
    "required",
    "props",
    "identity",
    "implies",
    "inverse_of",
    "symmetric",
    "transitive",
    "chain",
  ],
  relations: [
    "subgraph",
    "description",
    "implies",
    "inverse_of",
    "symmetric",
    "transitive",
    "chain",
  ],
  rules: ["subgraph", "description", "datalog"],
  constraints: ["subgraph", "description", "severity", "datalog"],
};
const INLINE_ORDER = [
  "link",
  "match",
  "from",
  "to",
  "mapping",
  "on",
  "field",
  "parse",
  "transform",
  "format",
  "tz",
  "props",
];
// What a table states that its item's shape leaves out: an empty list or
// table, and a link part or declaration at its default.
const DEFAULTS: Record<string, unknown> = {
  cardinality: "many",
  required: false,
  symmetric: false,
  transitive: false,
};
const SKIPPED_EMPTY = [
  "uses",
  "exports",
  "props",
  "names",
  "identifiers",
  "identity",
  "implies",
  "chain",
];
const ordered = (t: Table, order: readonly string[]) => {
  const at = (k: string) =>
    order.includes(k) ? order.indexOf(k) : order.length;
  return Object.entries(t).sort(([a], [b]) => at(a) - at(b) || byText(a, b));
};
const tomlKey = (k: string) => (/^[A-Za-z0-9_-]+$/.test(k) ? k : tomlString(k));

/** A value on one line, but an array of tables at a table's top: a line each. */
function inline(value: unknown, top: boolean): string {
  if (typeof value === "string") return tomlString(value);
  if (value instanceof Date) return value.toISOString();
  if (Array.isArray(value))
    return top && value.length && value.every(isRecord)
      ? `[\n${value.map((v) => `  ${inline(v, false)},\n`).join("")}]`
      : `[${value.map((v) => inline(v, false)).join(", ")}]`;
  if (isRecord(value)) {
    const entries = ordered(value, INLINE_ORDER);
    return entries.length
      ? `{ ${entries.map(([k, v]) => `${tomlKey(k)} = ${inline(v, false)}`).join(", ")} }`
      : "{}";
  }
  return String(value);
}

/** A list of names as one item each writes it: once, in name order. */
const byName = (v: unknown) =>
  Array.isArray(v) && v.every((x) => typeof x === "string") ? sortedSet(v) : v;
/** Chains as their items write them: in step order. */
const bySteps = (v: unknown) =>
  Array.isArray(v) && v.every((c) => Array.isArray(c))
    ? [...v].sort((a: unknown[], b: unknown[]) => {
        for (let i = 0; i < Math.min(a.length, b.length); i++) {
          const d = byText(String(a[i]), String(b[i]));
          if (d) return d;
        }
        return a.length - b.length;
      })
    : v;

/**
 * ontology.toml as the engine renders a draft's items (contract 1.2,
 * engine:crates/agent/src/snippet.rs `Files::render`): `version`, then each
 * `[subgraphs.*]`, `[types.*]`, `[links.*]`, `[relations.*]`, `[rules.*]`
 * and `[constraints.*]` table in name order, a blank line before each, its
 * keys in the engine's order, without the comments and the defaults it
 * drops. A file the engine rendered comes back byte for byte.
 *
 * @example
 * canonicalOntology('version = "draft"\n[links.in]\nto = "B"\nfrom = "A"\ndescription = "In."\ncardinality = "many"\n');
 * // 'version = "draft"\n\n[links.in]\nfrom = "A"\nto = "B"\ndescription = "In."\n'
 */
export const canonicalOntology = (ontologyToml: string): string =>
  renderDoc(tomlOf(ontologyToml));

function renderDoc(doc: Table): string {
  let out =
    typeof doc.version === "string"
      ? `version = ${tomlString(doc.version)}\n`
      : "";
  for (const ns of Object.keys(KEY_ORDER)) {
    const tables = tablesOf(doc[ns]);
    for (const name of names(tables)) {
      const kept = Object.entries(tables.get(name)!)
        .filter(
          ([k, v]) =>
            !(Object.hasOwn(DEFAULTS, k) && v === DEFAULTS[k]) &&
            !(
              SKIPPED_EMPTY.includes(k) &&
              (Array.isArray(v)
                ? !v.length
                : isRecord(v) && !Object.keys(v).length)
            ),
        )
        .map(([k, v]): [string, unknown] => [
          k,
          ["uses", "exports", "implies"].includes(k)
            ? byName(v)
            : k === "chain"
              ? bySteps(v)
              : v,
        ]);
      out += `\n[${tomlKey(ns)}.${tomlKey(name)}]\n`;
      for (const [k, v] of ordered(Object.fromEntries(kept), KEY_ORDER[ns]!))
        out += `${tomlKey(k)} = ${inline(v, true)}\n`;
    }
  }
  return out;
}

/**
 * ontology.toml with a cut written into it, as the engine renders it
 * (contract 1.2, canonicalOntology): the cut's `[subgraphs.*]` tables, and
 * `subgraph` as the first key of each type, relation, rule and constraint
 * that has a home, none on one that has none.
 */
export function renderSplit(ontologyToml: string, cut: Resolved): string {
  const doc = tomlOf(ontologyToml);
  doc.subgraphs = Object.fromEntries(
    cut.subgraphs.map((s) => [
      s.name,
      { description: s.description, uses: s.uses, exports: s.exports },
    ]),
  );
  const homes: Record<string, ReadonlyMap<string, string>> = cut.homes;
  for (const kind of HOMED)
    for (const [name, table] of tablesOf(doc[kind]))
      if (homes[kind]!.has(name)) table.subgraph = homes[kind]!.get(name);
      else delete table.subgraph;
  return renderDoc(doc);
}

// ---------------------------------------------------------------- Views

/**
 * The `?subgraph=` value a layout takes: a subgraph it declares, else null
 * (no value, a whole version, or a name it doesn't have).
 *
 * @example
 * subgraphParam({ kind: "whole" }, "billing"); // null
 */
export function subgraphParam(
  layout: Layout,
  raw: string | null,
): SubgraphName | null {
  const name = raw === null ? null : subgraphName(raw);
  return name &&
    layout.kind === "split" &&
    layout.subgraphs.some((s) => s.name === name)
    ? name
    : null;
}

/**
 * A bundle as one subgraph shows it; the bundle itself for none (null) and
 * for a whole version. Its types, relations, rules, constraints, mappings,
 * routes and enrichments are the ones homed there (a mapping or route with
 * no home shows only unfiltered); its links those with an end there, so a
 * bridge shows in both its subgraphs; its competency questions those whose
 * path names one of those types or links. Gaps, what was left out, the
 * files and the layout stay whole.
 */
export function viewBundle(
  bundle: AgentBundle,
  name: SubgraphName | null,
): AgentBundle {
  const layout = bundle.layout;
  if (name === null || layout.kind === "whole") return bundle;
  const { homes } = layout;
  const at = (m: ReadonlyMap<string, string | null>) => (x: { name: string }) =>
    m.get(x.name) === name;
  const linked = (l: { name: string; from: string; to: string }) =>
    homes.links.has(l.name) &&
    (homes.types.get(l.from) === name || homes.types.get(l.to) === name);
  const ontology = bundle.ontology.ok
    ? {
        ok: true as const,
        value: {
          types: bundle.ontology.value.types.filter(at(homes.types)),
          links: bundle.ontology.value.links.filter(linked),
          relations: bundle.ontology.value.relations.filter(
            at(homes.relations),
          ),
          rules: bundle.ontology.value.rules.filter(at(homes.rules)),
          constraints: bundle.ontology.value.constraints.filter(
            at(homes.constraints),
          ),
        },
      }
    : bundle.ontology;
  const shown = new Set(
    ontology.ok
      ? [...ontology.value.types, ...ontology.value.links].map((x) => x.name)
      : [],
  );
  return {
    ...bundle,
    ontology,
    mappings: bundle.mappings.ok
      ? { ok: true, value: bundle.mappings.value.filter(at(homes.mappings)) }
      : bundle.mappings,
    routes: bundle.routes.ok
      ? { ok: true, value: bundle.routes.value.filter(at(homes.routes)) }
      : bundle.routes,
    enrichments: bundle.enrichments.ok
      ? {
          ok: true,
          value: bundle.enrichments.value.filter(at(homes.enrichments)),
        }
      : bundle.enrichments,
    // A path's link steps carry their direction: "<signed_with", "billed_to>".
    competency: bundle.competency.filter((q) =>
      q.path.some((step) => shown.has(step.replace(/^<|>$/g, ""))),
    ),
  };
}

// ---------------------------------------------------------------- Drawn

/** A split version drawn by subgraph: a card each, and what joins them. */
export type SubgraphGraph = {
  // In name order, each with its types, in the file's order.
  nodes: (Subgraph & { types: string[] })[];
  // One for each pair of subgraphs that bridges join, from the subgraph
  // that uses the other, with those bridges in name order.
  edges: { from: string; to: string; bridges: string[] }[];
};

/** The subgraph at a bridge's far end from its home, when both are known. */
const farHome = (
  homes: Homes,
  link: { name: string; from: string; to: string },
): { home: string; far: string; type: string } | undefined => {
  const home = homes.links.get(link.name),
    from = homes.types.get(link.from),
    to = homes.types.get(link.to);
  if (home === undefined || from === undefined || to === undefined) return;
  return from === home
    ? { home, far: to, type: link.to }
    : { home, far: from, type: link.from };
};

/**
 * A split version's subgraphs as a graph: every subgraph, and an edge for
 * each pair its bridges join. Null for a whole version, which has none.
 */
export function subgraphGraph(bundle: AgentBundle): SubgraphGraph | null {
  const { layout } = bundle;
  if (layout.kind === "whole") return null;
  const ontology = bundle.ontology.ok ? bundle.ontology.value : undefined;
  const edges = new Map<string, SubgraphGraph["edges"][number]>();
  for (const name of layout.bridges) {
    const link = ontology?.links.find((l) => l.name === name),
      ends = link && farHome(layout.homes, link);
    if (!ends) continue;
    const key = `${ends.home} ${ends.far}`,
      edge = edges.get(key) ?? { from: ends.home, to: ends.far, bridges: [] };
    edge.bridges.push(name);
    edges.set(key, edge);
  }
  return {
    nodes: layout.subgraphs.map((s) => ({
      ...s,
      types: (ontology?.types || []).flatMap((t) =>
        layout.homes.types.get(t.name) === s.name ? [t.name] : [],
      ),
    })),
    edges: [...edges.values()],
  };
}

/**
 * The types of other subgraphs that one subgraph's own bridges reach (the
 * exported types it links to), each with its subgraph, in name order. They
 * are drawn beside its types as stubs. None for a whole version.
 */
export function stubsOf(
  bundle: AgentBundle,
  name: SubgraphName,
): { type: string; subgraph: string }[] {
  const { layout } = bundle;
  if (layout.kind === "whole" || !bundle.ontology.ok) return [];
  const stubs = new Map<string, string>();
  for (const link of bundle.ontology.value.links) {
    const ends = farHome(layout.homes, link);
    if (ends && ends.home === name && ends.far !== name)
      stubs.set(ends.type, ends.far);
  }
  // Each type once, so no two compare equal.
  return [...stubs]
    .map(([type, subgraph]) => ({ type, subgraph }))
    .sort((a, b) => (a.type < b.type ? -1 : 1));
}
