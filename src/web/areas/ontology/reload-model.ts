import { parse } from "smol-toml";
import type {
  FoundryLoad,
  FoundryLoadSubgraph,
  GraphJob,
  OntologyVersion,
} from "../../../shared/wfe";
import type { Status } from "../../kit";
import { sentence } from "../../api";
import { plural } from "../../kit/util";
import type { AgentBundle } from "./model";
import type { Layout } from "./subgraphs";

// Reloading some subgraphs of the current load (ReloadFoundryLoad), as the
// site decides what to offer: which subgraphs a reload covers, what a remap
// (the load moved in place to the ontology's current version) changes or
// refuses, where each subgraph stands in words, and whether its Reload is
// enabled. Pure: the screens give it the load, the loads list and the two
// versions' bundles. The server's checks and words stay the judge: what
// this says is what the dialog shows before asking.

// ---------------------------------------------------------------- Remap

/**
 * What keeps a remap from confining to the subgraphs selected: the engine's
 * `UnconfinedKind` (contract 4.50.0), by its JSON name.
 */
export type UnconfinedKind =
  | "outside_selection"
  | "type_removed"
  | "link_removed"
  | "key_changed"
  | "names_changed"
  | "identifiers_changed"
  | "prop_removed"
  | "prop_retyped"
  | "link_ends_changed"
  | "uses_changed"
  | "exports_changed"
  | "subgraph_added"
  | "subgraph_removed"
  | "enrichment"
  | "mapping_header"
  | "other";

/**
 * One reason a remap needs a full load: its kind, the item as a dotted path
 * of its table, and the subgraph it is homed in (`next`'s, else `base`'s);
 * null for an item homed in none.
 */
export type Unconfined = {
  kind: UnconfinedKind;
  item: string;
  subgraph: string | null;
};

/**
 * Whether a load of `base` may be remapped in place to `next` by reloading
 * the subgraphs selected: it may (the subgraphs a change is homed in, and
 * the routes whose documents are read again, each in name order), or it
 * needs a full load, for each reason in file then table order (each
 * subgraph changed but not selected once, in name order, when nothing else
 * refuses it).
 */
export type Confinement =
  | { kind: "confined"; subgraphs: string[]; reextractRoutes: string[] }
  | { kind: "needs_load"; why: [Unconfined, ...Unconfined[]] };

type Table = Record<string, unknown>;
type Homes = Extract<Layout, { kind: "split" }>["homes"];
/** One side of a remap: its two files as written, and where things live. */
type Side = { ontology: Table; mappings: Table; homes: Homes };
/** The kinds of item a change is homed by. */
type Item =
  | "types"
  | "links"
  | "relations"
  | "rules"
  | "constraints"
  | "mappings"
  | "routes"
  | "enrichments";
/** One item that differs, its homes (`base`'s, then `next`'s), and what refuses it. */
type Change = {
  item: string;
  homes: [string | null, string | null];
  refused?: UnconfinedKind;
};
/**
 * What the walk found: each item that differs, the types, links and routes
 * that changed in any way (added, removed or changed), by name, and
 * `next`'s side, whose routes are the ones read again.
 */
type Walked = {
  changes: Change[];
  types: Set<string>;
  links: Set<string>;
  routes: Set<string>;
  to: Side;
};

const byText = (a: string, b: string) => Number(a > b) - Number(a < b);
const isTable = (v: unknown): v is Table =>
  !!v && typeof v === "object" && !Array.isArray(v) && !(v instanceof Date);
const get = (t: Table, key: string): unknown =>
  Object.hasOwn(t, key) ? t[key] : undefined;
/** The sub-table `key` of `t`, empty when it isn't one. */
const section = (t: Table, key: string): Table => {
  const v = get(t, key);
  return isTable(v) ? v : {};
};
/** The item `key` of `t`, if it is a table. */
const table = (t: Table, key: string): Table | undefined => {
  const v = get(t, key);
  return isTable(v) ? v : undefined;
};
/** The keys either table has, each once, in order. */
const keys = (a: Table, b: Table) =>
  [...new Set([...Object.keys(a), ...Object.keys(b)])].sort(byText);

/**
 * Whether two TOML values are the same value, as the engine's `toml::Value`
 * compares them: tables by their entries whatever their order, arrays in
 * order, an integer never equal to a float, a date by what it says.
 */
function same(a: unknown, b: unknown): boolean {
  if (a instanceof Date || b instanceof Date)
    return a instanceof Date && b instanceof Date && String(a) === String(b);
  if (Array.isArray(a) || Array.isArray(b))
    return (
      Array.isArray(a) &&
      Array.isArray(b) &&
      a.length === b.length &&
      a.every((x, i) => same(x, b[i]))
    );
  if (isTable(a) || isTable(b)) {
    if (!isTable(a) || !isTable(b)) return false;
    const [ka, kb] = [Object.keys(a), Object.keys(b)];
    return (
      ka.length === kb.length &&
      ka.every((k) => Object.hasOwn(b, k) && same(a[k], b[k]))
    );
  }
  return a === b;
}

/** A file as written, or null when it doesn't parse. Integers stay apart from floats. */
const tomlOf = (source: string): Table | null => {
  try {
    return parse(source, { integersAsBigInt: true });
  } catch {
    return null;
  }
};

/**
 * ontology.toml without membership: no `subgraphs` table, and no
 * `subgraph` key in a type, relation, rule or constraint.
 */
function unsplit(ontology: Table): Table {
  const out: Table = {};
  for (const key of Object.keys(ontology)) {
    if (key === "subgraphs") continue;
    const v = ontology[key];
    out[key] =
      ["types", "relations", "rules", "constraints"].includes(key) && isTable(v)
        ? Object.fromEntries(
            Object.entries(v).map(([name, item]) => [
              name,
              isTable(item)
                ? Object.fromEntries(
                    Object.entries(item).filter(([k]) => k !== "subgraph"),
                  )
                : item,
            ]),
          )
        : v;
  }
  return out;
}

const sideOf = (bundle: AgentBundle): Side | null => {
  if (bundle.layout.kind !== "split") return null;
  const ontology = tomlOf(bundle.ontologyToml),
    mappings = tomlOf(bundle.mappingsToml);
  return ontology && mappings
    ? { ontology, mappings, homes: bundle.layout.homes }
    : null;
};

const homeOf = (side: Side, what: Item, name: string): string | null =>
  (side.homes[what] as ReadonlyMap<string, string | null>).get(name) ?? null;

/** The subgraph a change is said to be in: `next`'s, else `base`'s. */
const said = (c: Change) => c.homes[1] ?? c.homes[0];

/**
 * Every item of `base` that differs in `next`, in file then table order, as
 * the engine's walk finds them (heal's `fold::confined`): each with its
 * homes and, when it destroys something a load holds, what refuses it; and
 * the types, links and routes that changed. Null when a side declares no
 * subgraphs or a file doesn't parse.
 */
function walk(base: AgentBundle, next: AgentBundle): Walked | null {
  const [from, to] = [sideOf(base), sideOf(next)];
  if (!from || !to) return null;
  const changes: Change[] = [];
  const touched = {
    types: new Set<string>(),
    links: new Set<string>(),
    routes: new Set<string>(),
  };
  const homes = (what: Item, name: string): [string | null, string | null] => [
    homeOf(from, what, name),
    homeOf(to, what, name),
  ];
  // Whether either side declares a check whose violations a commit holds
  // back (a `block` constraint, a one-valued link) in the sweep's closure of
  // `at`: homed in one of them, in a subgraph one reaches through `uses`, or
  // in one that reaches one; one homed nowhere is near everything (heal's
  // `holds_back`). A load's commits hold such facts back, a remap only
  // sweeps, so what feeds those checks can't change in place.
  const holdsBack = (at: [string | null, string | null]) =>
    [from, to].some((side) => {
      const owed = at.filter((h): h is string => h !== null);
      const near = (home: string | undefined) =>
        home === undefined ||
        owed.some(
          (o) => o === home || reaches(side, o, home) || reaches(side, home, o),
        );
      const held = (
        key: "constraints" | "links",
        holds: (item: Table) => boolean,
      ) =>
        Object.entries(section(side.ontology, key)).flatMap(([name, item]) =>
          isTable(item) && holds(item) ? [side.homes[key].get(name)] : [],
        );
      return [
        ...held("constraints", (c) => get(c, "severity") === "block"),
        ...held("links", (l) => get(l, "cardinality") === "one"),
      ].some(near);
    });
  const change = (
    what: Item,
    name: string,
    item: string,
    refused?: UnconfinedKind,
  ) => changes.push({ item, homes: homes(what, name), refused });
  const props = (
    what: Item,
    name: string,
    at: string,
    old: Table,
    now: Table,
  ) => {
    const [a, b] = [section(old, "props"), section(now, "props")];
    for (const prop of keys(a, b)) {
      const [was, is] = [get(a, prop), get(b, prop)];
      const refused: UnconfinedKind | undefined | null =
        is === undefined
          ? "prop_removed"
          : was === undefined
            ? undefined
            : same(was, is)
              ? null
              : "prop_retyped";
      if (refused !== null) change(what, name, `${at}.${prop}`, refused);
    }
  };

  // ontology.toml: each item compared without membership.
  const [old, now] = [unsplit(from.ontology), unsplit(to.ontology)];
  for (const key of keys(from.ontology, to.ontology)) {
    const [a, b] = [section(old, key), section(now, key)];
    if (key === "version") continue;
    if (key === "subgraphs") {
      subgraphs(from.ontology, to.ontology, changes);
      continue;
    }
    if (key === "types") {
      for (const ty of keys(a, b)) {
        const at = `types.${ty}`;
        const [was, is] = [table(a, ty), table(b, ty)];
        if (was && is && same(was, is)) continue;
        touched.types.add(ty);
        if (!was) {
          change("types", ty, at);
          continue;
        }
        if (!is) {
          change("types", ty, at, "type_removed");
          continue;
        }
        for (const field of keys(was, is)) {
          if (same(get(was, field), get(is, field))) continue;
          if (field === "props") {
            props("types", ty, `${at}.props`, was, is);
            continue;
          }
          const refused = FIELD_REFUSALS[field];
          change(
            "types",
            ty,
            `${at}.${field}`,
            field === "description" ? undefined : (refused ?? "other"),
          );
        }
      }
      continue;
    }
    if (key === "links") {
      for (const link of keys(a, b)) {
        const at = `links.${link}`;
        const [was, is] = [table(a, link), table(b, link)];
        if (was && is && same(was, is)) continue;
        touched.links.add(link);
        if (!was) {
          // A one-valued link's own facts are rows and documents the remap
          // commits; `required`, and what it derives, reach other facts.
          const reaching =
            !!is && (get(is, "required") === true || derives(is));
          const near = reaching && holdsBack(homes("links", link));
          change("links", link, at, near ? "other" : undefined);
          continue;
        }
        if (!is) {
          change("links", link, at, "link_removed");
          continue;
        }
        for (const field of keys(was, is)) {
          if (same(get(was, field), get(is, field))) continue;
          if (field === "props") {
            props("links", link, `${at}.props`, was, is);
            continue;
          }
          const feeds = field === "required" || DERIVES.includes(field);
          change(
            "links",
            link,
            `${at}.${field}`,
            feeds && holdsBack(homes("links", link))
              ? "other"
              : linkRefusal(field),
          );
        }
      }
      continue;
    }
    if (key === "relations" || key === "rules" || key === "constraints") {
      for (const name of keys(a, b)) {
        const [was, is] = [get(a, name), get(b, name)];
        if (same(was, is)) continue;
        // A description changes nothing a load holds back. A constraint
        // `block` on either side does; a relation or rule may feed one.
        const block = (v: unknown) =>
          isTable(v) && get(v, "severity") === "block";
        const refuses =
          !same(saying(was), saying(is)) &&
          (key === "constraints"
            ? block(was) || block(is)
            : holdsBack(homes(key, name)));
        change(key, name, `${key}.${name}`, refuses ? "other" : undefined);
      }
      continue;
    }
    if (!same(get(old, key), get(now, key)))
      changes.push({ item: key, homes: [null, null], refused: "other" });
  }

  // mappings.toml.
  const versionOf = (t: Table) => get(t, "version");
  const follows = (m: Table, o: Table) =>
    typeof get(m, "ontology") === "string" &&
    get(m, "ontology") === versionOf(o);
  const [ma, mb] = [from.mappings, to.mappings];
  for (const key of keys(ma, mb)) {
    const [a, b] = [section(ma, key), section(mb, key)];
    if (key === "version") continue;
    if (
      key === "ontology" &&
      follows(ma, from.ontology) &&
      follows(mb, to.ontology)
    )
      continue;
    if (key === "mappings" || key === "extractions") {
      const what = key === "mappings" ? "mappings" : "routes";
      for (const name of keys(a, b)) {
        if (same(get(a, name), get(b, name))) continue;
        if (what === "routes") touched.routes.add(name);
        const homeless = homes(what, name).every((h) => h === null);
        change(what, name, `${key}.${name}`, homeless ? "other" : undefined);
      }
      continue;
    }
    if (key === "enrichments") {
      for (const name of keys(a, b))
        if (!same(get(a, name), get(b, name)))
          change("enrichments", name, `${key}.${name}`, "enrichment");
      continue;
    }
    if (same(get(ma, key), get(mb, key))) continue;
    changes.push({
      item: key,
      homes: [null, null],
      refused: key === "ontology" ? "mapping_header" : "other",
    });
  }
  return { changes, ...touched, to };
}

/** What the walk finds, its changes alone. */
const changesOf = (base: AgentBundle, next: AgentBundle) =>
  walk(base, next)?.changes ?? null;

/** The strings of a TOML array; none of anything else. */
const texts = (v: unknown) =>
  Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];

/**
 * The routes whose documents a remap reads again, in name order, as the
 * engine's `Remap.reextract_routes` has them: every route added, changed or
 * removed, and every route of `next` that writes or finds a type that
 * changed, states a link that changed, or states a link one of whose ends
 * changed, wherever it is homed.
 */
function reextract(w: Walked): string[] {
  const links = section(w.to.ontology, "links");
  const reads = (route: Table) => {
    const stated = texts(get(route, "links"));
    const ends = stated.flatMap((name) => {
      const link = table(links, name);
      return link ? texts([get(link, "from"), get(link, "to")]) : [];
    });
    return (
      [...Object.keys(section(route, "types")), ...ends].some((ty) =>
        w.types.has(ty),
      ) || stated.some((name) => w.links.has(name))
    );
  };
  const routes = section(w.to.mappings, "extractions");
  const read = Object.keys(routes).filter((name) => {
    const route = table(routes, name);
    return !!route && reads(route);
  });
  return [...new Set([...w.routes, ...read])].sort(byText);
}

/** What a changed field of a type refuses; `description` is allowed. */
const FIELD_REFUSALS: Partial<Record<string, UnconfinedKind>> = {
  key: "key_changed",
  names: "names_changed",
  identifiers: "identifiers_changed",
};

/**
 * What a changed field of a link refuses, as the engine's judge does: its ends
 * and `identity` destroy what the load holds; its description, `required` and
 * what it derives are allowed (the engine sweeps for the last two, and
 * refuses them near a check that holds facts back: `holdsBack`); its
 * `cardinality` (a one-valued link's commit keeps one statement of each slot,
 * so the edges held change) and any other field are `other`.
 */
function linkRefusal(field: string): UnconfinedKind | undefined {
  if (field === "from" || field === "to") return "link_ends_changed";
  if (field === "identity") return "key_changed";
  return LINK_ALLOWED.has(field) ? undefined : "other";
}

/** What a link may derive (heal's `DERIVES`). */
const DERIVES = ["implies", "inverse_of", "symmetric", "transitive", "chain"];

/** Whether a link derives anything: a field of `DERIVES` set, and not false or empty. */
const derives = (link: Table) =>
  DERIVES.some((key) => {
    const v = get(link, key);
    return v !== undefined && v !== false && !(Array.isArray(v) && !v.length);
  });

/** An item without its description: what it says. */
const saying = (v: unknown) =>
  isTable(v)
    ? Object.fromEntries(Object.entries(v).filter(([k]) => k !== "description"))
    : v;

/** Whether subgraph `from` of `side` reaches `to` through one or more `uses`. */
function reaches(side: Side, from: string, to: string): boolean {
  const subs = section(side.ontology, "subgraphs");
  const seen = new Set<string>();
  const todo = [from];
  while (todo.length) {
    for (const next of texts(get(section(subs, todo.pop()!), "uses"))) {
      if (next === to) return true;
      if (!seen.has(next)) {
        seen.add(next);
        todo.push(next);
      }
    }
  }
  return false;
}

const LINK_ALLOWED = new Set([
  "description",
  "required",
  "implies",
  "inverse_of",
  "symmetric",
  "transitive",
  "chain",
]);

/** The subgraph tables: one removed or added refuses, and so do changed `uses` or `exports`. */
function subgraphs(from: Table, to: Table, changes: Change[]) {
  const declared = (t: Table) => section(t, "subgraphs");
  const set = (sub: Table, key: string) => {
    const v = get(sub, key);
    return [
      ...new Set(
        Array.isArray(v)
          ? v.filter((x): x is string => typeof x === "string")
          : [],
      ),
    ]
      .sort(byText)
      .join("\n");
  };
  const [a, b] = [declared(from), declared(to)];
  for (const name of keys(a, b)) {
    const at = `subgraphs.${name}`;
    const refuse = (kind: UnconfinedKind, item: string) =>
      changes.push({ item, homes: [name, name], refused: kind });
    const [was, is] = [get(a, name), get(b, name)];
    if (was === undefined) refuse("subgraph_added", at);
    else if (is === undefined) refuse("subgraph_removed", at);
    else {
      const [old, now] = [section(a, name), section(b, name)];
      // A description is no part of what a load holds.
      if (set(old, "exports") !== set(now, "exports"))
        refuse("exports_changed", `${at}.exports`);
      if (set(old, "uses") !== set(now, "uses"))
        refuse("uses_changed", `${at}.uses`);
    }
  }
}

/**
 * Whether a load of `base` may be remapped in place to `next` by reloading
 * `selection`, as the engine judges it (heal's `fold::confined`, held to its
 * case table). Null when it can't judge: a side declares no subgraphs, a
 * file doesn't parse, or `next` declares no subgraph selected.
 *
 * @example
 * confinement(v7, v8, ["billing"]); // { kind: "confined", subgraphs: ["billing"], reextractRoutes: ["renewal_letters"] }
 * confinement(v7, v9, ["billing"]); // { kind: "needs_load", why: [{ kind: "prop_retyped", item: "types.Invoice.props.amount_usd", subgraph: "billing" }] }
 */
export function confinement(
  base: AgentBundle,
  next: AgentBundle,
  selection: readonly string[],
): Confinement | null {
  const walked = walk(base, next);
  if (!walked || next.layout.kind !== "split") return null;
  const { changes } = walked;
  const declared = new Set(next.layout.subgraphs.map((s) => s.name));
  if (selection.some((s) => !declared.has(s))) return null;
  const refused = changes.flatMap((c): Unconfined[] =>
    c.refused ? [{ kind: c.refused, item: c.item, subgraph: said(c) }] : [],
  );
  const [first, ...rest] = refused;
  if (first) return { kind: "needs_load", why: [first, ...rest] };
  // Each subgraph a change is homed in, with the first item homed there.
  const homed = new Map<string, string>();
  for (const c of changes)
    for (const home of c.homes)
      if (home !== null && !homed.has(home)) homed.set(home, c.item);
  const outside = [...homed]
    .filter(([home]) => !selection.includes(home))
    .sort(([a], [b]) => byText(a, b))
    .map(
      ([home, item]): Unconfined => ({
        kind: "outside_selection",
        item,
        subgraph: home,
      }),
    );
  const [out, ...more] = outside;
  return out
    ? { kind: "needs_load", why: [out, ...more] }
    : {
        kind: "confined",
        subgraphs: [...homed.keys()].sort(byText),
        reextractRoutes: reextract(walked),
      };
}

/**
 * The routes whose documents a remap from `base` to `next` reads again
 * (confinement's `reextractRoutes`, whatever is selected); empty when
 * something refuses the remap in place, or it can't be judged.
 *
 * @example
 * reextractRoutes(v7, v8); // ["renewal_letters"]
 */
export function reextractRoutes(
  base: AgentBundle,
  next: AgentBundle,
): string[] {
  const walked = walk(base, next);
  return walked && !walked.changes.some((c) => c.refused)
    ? reextract(walked)
    : [];
}

/**
 * The document sets `routes` read, each once, in order, as the graph
 * worker's remapReread owes them: a route's sets in `next` and in `base`
 * (a route the remap removes sends its documents with no route, and one it
 * changes reads its old sets and its new), or the whole `scope` (every set
 * the load reads) when either side's route reads every set.
 *
 * @example
 * rereadSetIds(["contracts"], v8, v7, ["set_a", "set_b"]); // ["set_a"]
 */
export function rereadSetIds(
  routes: readonly string[],
  next: AgentBundle,
  base: AgentBundle,
  scope: readonly string[],
): string[] {
  const named = [next, base].flatMap((b) =>
    (b.routes.ok ? b.routes.value : []).filter((r) => routes.includes(r.name)),
  );
  if (named.some((r) => r.documents.kind === "all")) return [...new Set(scope)];
  return [
    ...new Set(
      named.flatMap((r) => (r.documents.kind === "all" ? [] : r.documents.ids)),
    ),
  ];
}

/**
 * The line beside a remap's cost saying which routes' documents it reads
 * again (`routes`, as the mappings name them) and of which sets (`sets`,
 * by name); null when it reads none again.
 *
 * @example
 * rereadText(8, ["contracts"], ["General"], 20); // "v8 changes what `contracts` reads, so every document of General is read again (within the $20 cap)."
 * rereadText(8, ["contracts"], ["General"]); // "… (within a load’s spending cap)." (a self-hosted install, whose settings set it)
 */
export function rereadText(
  version: number,
  routes: readonly string[],
  sets: readonly string[],
  capUsd?: number,
): string | null {
  if (!routes.length) return null;
  const one = routes.length === 1;
  const of = sets.length
    ? `of ${andList(sets)}`
    : one
      ? "it reads"
      : "they read";
  return `v${version} changes what ${andList(quoted(routes))} ${one ? "reads" : "read"}, so every document ${of} is read again (within ${capUsd ? `the $${capUsd} cap` : "a load’s spending cap"}).`;
}

/**
 * The subgraphs a change from `base` to `next` is homed in, in name order:
 * what a remap must reload together. Empty when the versions differ by
 * membership alone, or when it can't be judged.
 *
 * @example
 * changedSubgraphs(v7, v8); // ["billing"]
 */
export function changedSubgraphs(
  base: AgentBundle,
  next: AgentBundle,
): string[] {
  const homed = new Set(
    (changesOf(base, next) || []).flatMap((c) =>
      c.homes.filter((h): h is string => h !== null),
    ),
  );
  return [...homed].sort(byText);
}

/**
 * Why a remap from `base` to `next` needs a full load whatever is selected,
 * in file then table order; empty when nothing refuses it (or it can't be
 * judged: the server then judges alone).
 *
 * @example
 * refusedKinds(v7, v9); // [{ kind: "prop_retyped", item: "types.Invoice.props.amount_usd", subgraph: "billing" }]
 */
export function refusedKinds(
  base: AgentBundle,
  next: AgentBundle,
): Unconfined[] {
  return (changesOf(base, next) || []).flatMap((c) =>
    c.refused ? [{ kind: c.refused, item: c.item, subgraph: said(c) }] : [],
  );
}

const quoted = (names: readonly string[]) => names.map((n) => `\`${n}\``);
const andList = (names: readonly string[]) =>
  new Intl.ListFormat("en", { style: "long", type: "conjunction" }).format(
    names,
  );
const orList = (names: readonly string[]) =>
  new Intl.ListFormat("en", { style: "long", type: "disjunction" }).format(
    names,
  );

/** Items joined as the backend joins them: "a", "a and b", "a, b and c". */
const serverList = (items: readonly string[]) =>
  items.length < 2
    ? items.join("")
    : `${items.slice(0, -1).join(", ")} and ${items[items.length - 1]}`;

/** The field each kind names last in its item's path, which its words say. */
const FIELD_OF: Partial<Record<Unconfined["kind"], readonly string[]>> = {
  key_changed: ["key", "identity"],
  names_changed: ["names"],
  identifiers_changed: ["identifiers"],
  link_ends_changed: ["from", "to"],
};

/**
 * One reason a remap needs a full load, its item named as the ontology
 * names it (the backend's `unconfinedPhrase`).
 *
 * @example
 * unconfinedPhrase({ kind: "prop_removed", item: "types.Lead.props.score", subgraph: null }); // "`Lead.score` was removed"
 */
export function unconfinedPhrase(u: Unconfined): string {
  const parts = u.item.split(".");
  const kept = (parts.length > 1 ? parts.slice(1) : parts).filter(
    (p) => p !== "props" && p !== "uses" && p !== "exports",
  );
  // The engine names a changed field of a type or link by its path
  // (`types.Invoice.identifiers`, `links.owns.from`, a link's key
  // `links.owns.identity`), said below in words.
  const field = FIELD_OF[u.kind];
  const named =
    kept.length > 1 && field?.includes(kept[kept.length - 1]!)
      ? kept.slice(0, -1)
      : kept;
  const bySubgraph =
    u.subgraph !== null &&
    (u.kind === "uses_changed" ||
      u.kind === "exports_changed" ||
      u.kind === "subgraph_added" ||
      u.kind === "subgraph_removed");
  const name = `\`${bySubgraph ? u.subgraph : named.join(".")}\``;
  switch (u.kind) {
    case "type_removed":
    case "link_removed":
    case "prop_removed":
      return `${name} was removed`;
    case "key_changed":
      return `${name}'s key changed`;
    case "names_changed":
      return `${name}'s names changed`;
    case "identifiers_changed":
      return `${name}'s identifiers changed`;
    case "prop_retyped":
      return `${name} changed type`;
    case "link_ends_changed":
      return `${name}'s ends changed`;
    case "uses_changed":
      return `what ${name} uses changed`;
    case "exports_changed":
      return `what ${name} exports changed`;
    case "subgraph_added":
      return `subgraph ${name} was added`;
    case "subgraph_removed":
      return `subgraph ${name} was removed`;
    case "enrichment":
      return "People enrichment changed";
    case "mapping_header":
      return "the mappings' header changed";
    default:
      return `${name} changed`;
  }
}

/**
 * Why a remap of `selected` into version `version` needs a full load, in
 * the backend's words (its graph worker's `notConfined`): the changes that
 * destroy what the load holds, at most three named, else the subgraphs it
 * also changes, to reload together.
 *
 * @example
 * notConfinedText(["billing"], 8, [{ kind: "prop_retyped", item: "types.Invoice.props.amount", subgraph: "billing" }]); // "v8 changes the ontology in a way the load can't take in place: `Invoice.amount` changed type; load v8 in full"
 * notConfinedText(["core"], 8, [{ kind: "outside_selection", item: "types.Invoice", subgraph: "billing" }]); // "v8 also changes `billing`; reload `billing` and `core` together, or load v8 in full"
 */
export function notConfinedText(
  selected: readonly string[],
  version: number,
  why: readonly Unconfined[],
): string {
  const outside: string[] = [],
    phrases: string[] = [];
  for (const u of why) {
    if (u.kind !== "outside_selection") {
      // A link's two ends are two reasons said in the same words: once.
      const phrase = unconfinedPhrase(u);
      if (!phrases.includes(phrase)) phrases.push(phrase);
      continue;
    }
    if (u.subgraph !== null && !outside.includes(`\`${u.subgraph}\``))
      outside.push(`\`${u.subgraph}\``);
  }
  if (!phrases.length && outside.length) {
    outside.sort(byText);
    const together = [...outside, ...quoted(selected)].sort(byText);
    return `v${version} also changes ${serverList(outside)}; reload ${serverList(together)} together, or load v${version} in full`;
  }
  const said = phrases.length ? phrases : ["what the load holds"];
  const more = said.length - 3;
  const named = more > 0 ? [...said.slice(0, 3), `${more} more`] : said;
  return `v${version} changes the ontology in a way the load can't take in place: ${serverList(named)}; load v${version} in full`;
}

// ---------------------------------------------------------------- Choices

/** One subgraph in the dialog's checklist. */
export type ReloadRow = {
  name: string;
  row: FoundryLoadSubgraph;
  // "3 tables, 1 behind", or for a remap "changed in v8".
  detail: string;
  // "Also re-reads `core`’s mapping of a shared table", when one is.
  shared?: string;
  // A remap changes it: it must be reloaded with the others changed.
  changed: boolean;
  // Why it can't be ticked, in words; unset when it can.
  blocked?: string;
  preselected: boolean;
};

/**
 * What the Load dialog's Reload subgraphs offers: nothing (and why), a
 * reload at the load's version, a remap to the dialog's version (what
 * changes, and what refuses it whatever is ticked), or a remap whose two
 * bundles are still being read.
 */
export type ReloadChoices =
  | { kind: "none"; why: string }
  | { kind: "same"; rows: ReloadRow[] }
  | { kind: "reading"; toVersionId: string }
  | {
      kind: "remap";
      toVersionId: string;
      changed: string[];
      // The routes whose documents it reads again; none while refused.
      rereads: string[];
      refused?: [Unconfined, ...Unconfined[]];
      rows: ReloadRow[];
    };

const rowStatus = (r: FoundryLoadSubgraph) => r.status;
/** Whether a row has something a reload would do at the load's version. */
const owes = (r: FoundryLoadSubgraph) =>
  (r.tablesBehind || 0) > 0 ||
  (r.documentsWaiting || 0) > 0 ||
  rowStatus(r) === "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED" ||
  rowStatus(r) === "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL";

const tablesDetail = (r: FoundryLoadSubgraph) =>
  `${plural(r.tables || 0, "table")}, ${r.tablesBehind || 0} behind`;
const sharedText = (r: FoundryLoadSubgraph) =>
  r.sharedWith?.length
    ? `Also re-reads ${andList(quoted(r.sharedWith).map((n) => `${n}’s`))} mapping of a shared table`
    : undefined;

/**
 * What Reload subgraphs offers on the current `load` from the Load dialog
 * of `currentVersion` (the ontology's current version): a remap when the
 * load carries `remapVersionId` and it is the dialog's version, which needs
 * both bundles (`loadBundle`, the load's version's; `currentBundle`, the
 * dialog's) read; else a reload at the load's version. `ticked`, the
 * subgraph a row's Reload or `?reload=` named, is the one preselected in a
 * reload (one by default: else the first that has something to do); a
 * remap preselects every subgraph it changes. `layout`, the load's
 * version's, orders the rows.
 *
 * @example
 * reloadChoices({ id: "l1", current: true }, { kind: "whole" }); // { kind: "none", why: "This load’s version declares no subgraphs." }
 * reloadChoices(load, layout, v8); // { kind: "same", rows: [{ name: "billing", detail: "3 tables, 1 behind", preselected: true, … }, …] }
 */
export function reloadChoices(
  load: FoundryLoad | undefined,
  layout: Layout,
  currentVersion?: OntologyVersion,
  loadBundle?: AgentBundle,
  currentBundle?: AgentBundle,
  ticked?: string,
): ReloadChoices {
  if (!load?.current) return { kind: "none", why: "Nothing is loaded yet." };
  const given = load.subgraphs || [];
  if (!given.length)
    return { kind: "none", why: "This load’s version declares no subgraphs." };
  // In the layout's order, then any the layout doesn't know.
  const order =
    layout.kind === "split" ? layout.subgraphs.map((s) => s.name) : [];
  const rank = (name: string) => {
    const at = order.indexOf(name);
    return at < 0 ? order.length : at;
  };
  const sorted = [...given].sort(
    (a, b) => rank(a.name) - rank(b.name) || byText(a.name, b.name),
  );
  const [firstBlocked] = sorted;
  if (firstBlocked && sorted.every((r) => r.blocked))
    return { kind: "none", why: sentence(firstBlocked.blocked!) };
  const remapTo =
    load.remapVersionId &&
    currentVersion &&
    load.remapVersionId === currentVersion.id
      ? currentVersion
      : undefined;
  if (!remapTo) {
    const pick =
      (ticked && sorted.find((r) => r.name === ticked && !r.blocked)) ||
      sorted.find((r) => !r.blocked && owes(r));
    return {
      kind: "same",
      rows: sorted.map((r) => ({
        name: r.name,
        row: r,
        detail: tablesDetail(r),
        ...(sharedText(r) ? { shared: sharedText(r) } : {}),
        changed: false,
        ...(r.blocked ? { blocked: sentence(r.blocked) } : {}),
        preselected: r === pick,
      })),
    };
  }
  if (!loadBundle || !currentBundle)
    return { kind: "reading", toVersionId: remapTo.id };
  const changed = changedSubgraphs(loadBundle, currentBundle);
  const [first, ...rest] = refusedKinds(loadBundle, currentBundle);
  const n = remapTo.version;
  return {
    kind: "remap",
    toVersionId: remapTo.id,
    changed,
    rereads: reextractRoutes(loadBundle, currentBundle),
    ...(first ? { refused: [first, ...rest] } : {}),
    rows: sorted.map((r) => {
      const isChanged = changed.includes(r.name);
      return {
        name: r.name,
        row: r,
        detail: isChanged
          ? `changed in ${n !== undefined ? `v${n}` : "the current version"}`
          : tablesDetail(r),
        ...(sharedText(r) ? { shared: sharedText(r) } : {}),
        changed: isChanged,
        ...(r.blocked ? { blocked: sentence(r.blocked) } : {}),
        preselected: isChanged || (!changed.length && r.name === ticked),
      };
    }),
  };
}

/**
 * Why the ticked subgraphs can't be sent as they are, as a sentence; null
 * when they can. A selection names 1 to 16 subgraphs, none blocked; a remap
 * to version `version` also names every subgraph it changes (else the
 * server's own words for what it also changes).
 *
 * @example
 * selectionProblem(remap, ["billing"], 8); // "v8 also changes `core`; reload `billing` and `core` together, or load v8 in full."
 */
export function selectionProblem(
  choices: ReloadChoices,
  selected: readonly string[],
  version: number,
): string | null {
  if (choices.kind !== "same" && choices.kind !== "remap") return null;
  if (!selected.length) return "Tick a subgraph to reload.";
  if (selected.length > 16) return "Reload at most 16 subgraphs at once.";
  const blocked = choices.rows.find(
    (r) => r.blocked && selected.includes(r.name),
  );
  if (blocked) return blocked.blocked!;
  if (choices.kind === "same") return null;
  const outside = choices.changed
    .filter((s) => !selected.includes(s))
    .map(
      (s): Unconfined => ({ kind: "outside_selection", item: s, subgraph: s }),
    );
  return outside.length
    ? `${notConfinedText(selected, version, outside)}.`
    : null;
}

// ---------------------------------------------------------------- Rows

/** A subgraph's state on the Loads page: its words, its badge and its notes. */
export type SubgraphStatusText = {
  text: string;
  status: Status;
  notes: string[];
};

/**
 * Where one subgraph of the current load stands, in words. `loads` (the
 * loads list) says how the full load Helix queued after a reload stopped
 * part way is going; `uses`, the subgraphs this one uses (its layout's),
 * says what to reload for rows left waiting on removed entities.
 *
 * @example
 * subgraphStatusText({ name: "billing", status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY", tablesBehind: 3 }, []).text; // "3 tables synced since"
 * subgraphStatusText({ name: "billing", status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL", documentsWaiting: 12 }, []).text; // "Partly read: 12 documents wait"
 */
export function subgraphStatusText(
  row: FoundryLoadSubgraph,
  loads: readonly FoundryLoad[],
  uses: readonly string[] = [],
): SubgraphStatusText {
  const behind = row.tablesBehind || 0,
    waiting = row.documentsWaiting || 0;
  const notes: string[] = [];
  const behindText = `${plural(behind, "table")} synced since`;
  const head = ((): Omit<SubgraphStatusText, "notes"> => {
    switch (row.status) {
      case "FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING":
        return {
          text:
            row.jobKind === "reload"
              ? "Reloading…"
              : row.jobKind === "apply"
                ? "Updating…"
                : "Loading…",
          status: "running",
        };
      case "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED": {
        const what = row.jobKind === "reload" ? "Reload" : "Load";
        const refresh = row.refreshLoadId
          ? loads.find((l) => l.id === row.refreshLoadId)
          : undefined;
        const v = refresh ? versionOf(refresh) : "";
        if (refresh?.status === "writing")
          return {
            text: `Helix is loading ${v} again in full`,
            status: "running",
          };
        if (refresh?.status === "failed")
          return {
            text: `The reload stopped part way and the full load failed; load ${v} in full`,
            status: "failed",
          };
        return {
          text: `${what} failed${row.error ? `: ${row.error.replace(/\.$/, "")}` : ""}`,
          status: "failed",
        };
      }
      case "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL":
        return {
          text: `Partly read: ${plural(waiting, "document")} ${waiting === 1 ? "waits" : "wait"}`,
          status: "review",
        };
      default:
        return behind > 0
          ? { text: behindText, status: "stale" }
          : { text: "Up to date", status: "succeeded" };
    }
  })();
  if (behind > 0 && head.text !== behindText) notes.push(behindText);
  const unsettled = Number(row.unsettled || 0);
  if (unsettled > 0) {
    const rows = `${plural(unsettled, "row")} ${unsettled === 1 ? "waits" : "wait"}`;
    notes.push(
      uses.length
        ? `${rows} for entities ${orList(quoted(uses))} removed; reload ${andList(quoted(uses))}`
        : `${rows} for entities another subgraph removed`,
    );
  }
  if (row.blocked) notes.push(sentence(row.blocked));
  return { ...head, notes };
}

const versionOf = (l: FoundryLoad) => {
  const n = /(\d+)$/.exec(l.version || "")?.[1];
  return n ? `v${n}` : "this version";
};

/** What the ontology's live job is: a load or job, and which load it is of. */
export type LiveJob = { load: FoundryLoad; job: GraphJob };

/** Whether a row's Reload is offered: enabled, or disabled with why. */
export type ReloadEnabled = { enabled: true } | { enabled: false; why: string };

/**
 * Whether one subgraph's Reload is enabled: when it has something to do (a
 * table synced since, documents waiting, a failed or partial status) or the
 * load can be moved to the current version; never while it is blocked, the
 * user can't read the database, the ontology's current version can't be
 * loaded (`offersLoad` false: Reload opens that version's Load dialog, which
 * isn't offered), or a job of the ontology is live.
 *
 * @example
 * reloadEnabled({ name: "billing", tablesBehind: 2 }, load, undefined, false); // { enabled: true }
 * reloadEnabled({ name: "billing" }, load, undefined, false); // { enabled: false, why: "`billing` is up to date." }
 * reloadEnabled({ name: "billing", tablesBehind: 2 }, load, undefined, false, false).enabled; // false
 */
export function reloadEnabled(
  row: FoundryLoadSubgraph,
  load: FoundryLoad,
  live: LiveJob | undefined,
  databaseHidden: boolean,
  offersLoad = true,
): ReloadEnabled {
  if (row.blocked) return { enabled: false, why: sentence(row.blocked) };
  if (databaseHidden)
    return {
      enabled: false,
      why: "You can’t read this ontology’s database, so you can’t reload it.",
    };
  if (!offersLoad)
    return {
      enabled: false,
      why: "The ontology’s current version can’t be loaded, so its subgraphs can’t be reloaded from here; make a version that loads current first.",
    };
  if (live)
    return {
      enabled: false,
      why:
        live.job.kind === "load" && live.load.origin === "staged"
          ? `A staged load of ${versionOf(live.load)} is being written; reload once it ends.`
          : "A load or job of this ontology is queued or running; reload once it ends.",
    };
  if (owes(row) || load.remapVersionId) return { enabled: true };
  return { enabled: false, why: `\`${row.name}\` is up to date.` };
}

/**
 * The note beside the current load's subgraphs when its version isn't the
 * ontology's current one and it can't be moved there in place: a reload
 * stays at its own version.
 *
 * @example
 * rowNote({ id: "l1", current: true, versionId: "v7", version: "foundry-v7", subgraphs: [{ name: "billing" }] }, { id: "v8", version: 8 }); // "Reloads at v7; v8 needs a full load."
 */
export function rowNote(
  load: FoundryLoad,
  currentVersion: OntologyVersion | undefined,
): string | undefined {
  if (
    !load.subgraphs?.length ||
    !currentVersion ||
    load.versionId === currentVersion.id ||
    load.remapVersionId
  )
    return undefined;
  const now =
    currentVersion.version !== undefined
      ? `v${currentVersion.version}`
      : "the current version";
  return `Reloads at ${versionOf(load)}; ${now} needs a full load.`;
}

// ---------------------------------------------------------------- ?reload=

/** What the page knows when it reads `?reload=`. */
export type ReloadParamContext = {
  // The user may manage the ontology (an owner or admin).
  canManage: boolean;
  // The current load, if any.
  load: FoundryLoad | undefined;
  // The page's header offers Load (the current version can be loaded).
  offersLoad: boolean;
  // The ontology's live job, if any.
  live: LiveJob | undefined;
};

/**
 * What `?reload=<name>` does once the page has read the loads: open the
 * Load dialog on Reload subgraphs with `name` ticked, or nothing (the page
 * drops the parameter either way). Only for owners and admins, when the
 * current load carries `name` among its subgraphs, the header offers Load
 * and no job is live.
 *
 * @example
 * reloadParam("billing", { canManage: true, load, offersLoad: true, live: undefined }); // { kind: "open", subgraph: "billing" }
 * reloadParam("nope", { canManage: true, load, offersLoad: true, live: undefined }); // { kind: "drop" }
 */
export function reloadParam(
  name: string,
  ctx: ReloadParamContext,
): { kind: "open"; subgraph: string } | { kind: "drop" } {
  const known = ctx.load?.current
    ? ctx.load.subgraphs?.some((s) => s.name === name)
    : false;
  return ctx.canManage && known && ctx.offersLoad && !ctx.live
    ? { kind: "open", subgraph: name }
    : { kind: "drop" };
}

// ---------------------------------------------------------------- Screens

/**
 * Whether the Load dialog offers Reload subgraphs: never when it only
 * stages a load; else when the current `load` carries its subgraphs (a
 * reload at its own version, or, when its `remapVersionId` is the dialog's
 * version, a remap to it).
 *
 * @example
 * offersReload({ id: "l1", current: true, subgraphs: [{ name: "billing" }] }, false); // true
 * offersReload({ id: "l1", current: true, subgraphs: [{ name: "billing" }] }, true); // false
 */
export const offersReload = (
  load: FoundryLoad | undefined,
  stageOnly: boolean,
) => !stageOnly && !!load?.current && !!load.subgraphs?.length;

/**
 * The dialog's Reload button: "Reload 1 subgraph", "Reload 3 subgraphs".
 *
 * @example
 * reloadButtonText(2); // "Reload 2 subgraphs"
 */
export const reloadButtonText = (n: number) =>
  `Reload ${plural(n, "subgraph")}`;

/**
 * What a reload of `selected` re-reads and spends, in a line: the tables
 * their mappings read (a table two of them read counts for each), every
 * other subgraph as loaded, and the documents waiting within the load's
 * cap of `capUsd` dollars, or without it (a self-hosted install, whose
 * settings set it) a cap it gives no number.
 *
 * @example
 * reloadCostText(rows, ["billing"], 20); // "Re-reads 3 tables; other subgraphs stay as loaded; documents waiting are read within the $20 cap."
 */
export function reloadCostText(
  rows: readonly ReloadRow[],
  selected: readonly string[],
  capUsd?: number,
): string {
  const tables = rows
    .filter((r) => selected.includes(r.name))
    .reduce((n, r) => n + (r.row.tables || 0), 0);
  return `Re-reads ${plural(tables, "table")}; other subgraphs stay as loaded; documents waiting are read within ${capUsd ? `the $${capUsd} cap` : "a load’s spending cap"}.`;
}

/**
 * A subgraph's tables on the Loads page: "5", or "3 of 5 behind".
 *
 * @example
 * tablesBehindText({ name: "billing", tables: 5, tablesBehind: 3 }); // "3 of 5 behind"
 */
export const tablesBehindText = (r: FoundryLoadSubgraph) =>
  (r.tablesBehind || 0) > 0
    ? `${r.tablesBehind} of ${r.tables || 0} behind`
    : String(r.tables || 0);

/**
 * A live job of a load in words, where the load's jobs are shown: a
 * reload by what it reloads, or, while it still moves the load to another
 * version (its version isn't the load's yet), "Moving the load to vN"
 * (`toVersion`, the job's version's number, when known). Undefined for a
 * job that isn't a reload.
 *
 * @example
 * reloadJobText({ id: "j", kind: "reload", subgraphs: ["billing"] }); // "Reloading `billing`"
 * reloadJobText({ id: "j", kind: "reload", subgraphs: ["a", "b"] }); // "Reloading 2 subgraphs"
 * reloadJobText({ id: "j", kind: "reload", versionId: "v8", subgraphs: ["a"] }, { id: "l", versionId: "v7" }, 8); // "Moving the load to v8"
 */
export function reloadJobText(
  job: GraphJob,
  load?: FoundryLoad,
  toVersion?: number,
): string | undefined {
  if (job.kind !== "reload") return undefined;
  if (load?.versionId && job.versionId && job.versionId !== load.versionId)
    return `Moving the load to ${toVersion !== undefined ? `v${toVersion}` : "the current version"}`;
  const [one, ...more] = job.subgraphs || [];
  return one && !more.length
    ? `Reloading \`${one}\``
    : `Reloading ${plural((job.subgraphs || []).length, "subgraph")}`;
}

/**
 * The newest job of `load` that wrote its tables, when it is a reload:
 * what the job dock and the overview say of a reload once it ended. Jobs
 * are newest first; an extract or resend that followed writes no tables.
 *
 * @example
 * newestReload({ id: "l", jobs: [{ id: "e", kind: "extract" }, { id: "r", kind: "reload" }] })?.id; // "r"
 */
export function newestReload(load: FoundryLoad | undefined) {
  const wrote = load?.jobs?.find(
    (j) => j.kind === "load" || j.kind === "apply" || j.kind === "reload",
  );
  return wrote?.kind === "reload" ? wrote : undefined;
}

/**
 * Whether a failed reload's words ask for a full load: a remap the load
 * can't take in place, one that also changes subgraphs not selected, or a
 * snapshot the load no longer holds. Not a reload that stopped part way,
 * after which Helix loads the version again in full by itself.
 *
 * @example
 * needsFullLoad("v8 changes the ontology in a way the load can't take in place: `Invoice.amount` changed type; load v8 in full"); // true
 * needsFullLoad("the reload stopped part way; Helix is loading v8 again in full"); // false
 */
export const needsFullLoad = (error: string | undefined) =>
  /\bload (v\d+|it again) in full\b/.test(error || "");

/**
 * The muted notes under an answer that read some subgraphs of the current
 * `load` (its scope's names): one for each whose row says it was being
 * reloaded, its last reload failed, or it is partly read. None for another
 * load's answer (`questionLoadId`), or a load that carries no subgraphs.
 *
 * @example
 * scopeReloadNotes(["billing"], load, "l1"); // ["`billing` was being reloaded"]
 */
export function scopeReloadNotes(
  names: readonly string[],
  load: FoundryLoad | undefined,
  questionLoadId: string | undefined,
): string[] {
  if (!load?.current || !questionLoadId || load.id !== questionLoadId)
    return [];
  const rows = new Map((load.subgraphs || []).map((r) => [r.name, r]));
  return [...new Set(names)].flatMap((name) => {
    switch (rows.get(name)?.status) {
      case "FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING":
        return [`\`${name}\` was being reloaded`];
      case "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED":
        return [`\`${name}\`’s last reload failed`];
      case "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL":
        return [`\`${name}\` is partly read`];
      default:
        return [];
    }
  });
}

/**
 * Text with `code` spans, as the server and these words write names: the
 * plain parts and the code parts in order, for a screen to set the code
 * apart. An unmatched backtick stays plain.
 *
 * @example
 * tickedParts("reload `billing` now"); // [{ text: "reload " }, { code: "billing" }, { text: " now" }]
 */
export function tickedParts(
  text: string,
): ({ text: string } | { code: string })[] {
  return text
    .split(/(`[^`]+`)/)
    .filter(Boolean)
    .map((part) =>
      /^`[^`]+`$/.test(part) ? { code: part.slice(1, -1) } : { text: part },
    );
}
