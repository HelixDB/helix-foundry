import { isFoundryStamp } from "../../../shared/foundry-labels";
import type { OntologyVersion } from "../../../shared/wfe";
import { versionFormat } from "../ontology/format";
import { readAgentBundle, readFoundry } from "../ontology/model";
import type * as subgraphs from "../ontology/subgraphs";

// How the ontology's current version names what its database holds: every
// place an entity shows (the Explorer's canvas, tooltips, inspector and
// search, Records, an entity's page, a document's view) labels it with
// readable() and leaves out what isInternal() says the layout keeps for
// itself. Nothing here reads the database: the rules come from the version
// alone, and a label the version doesn't know keeps its raw label and is
// named by the same rules over the props it holds.
//
// A readable name is, in order: the first non-empty `names` prop of the
// type, else a prop that names it (`title`, `full_name`), else its key props
// joined while they read as more than ids, else a way to reach it (`email`)
// or another name, else the stored `name`, else its key, else a short id
// (readable() has the details).

/** A type as the version declares it: its props, key props and names props. */
export type TypeNaming = {
  name: string;
  props: { name: string; type: string }[];
  // Empty: the type is known by its name.
  key: string[];
  // String props text names it by; a keyed type keeps `<prop>__nn` beside each.
  names: string[];
};

/** The rules of one version. `version` is null when there is none to go by. */
export type Naming = {
  version: string | null;
  types: ReadonlyMap<string, TypeNaming>;
  // The version's link names: fact edges between its types.
  links: ReadonlySet<string>;
  // Each link's ends: the types it goes from and to.
  ends: ReadonlyMap<string, { from: string; to: string }>;
  // The links that hold one value at a time.
  oneValued: ReadonlySet<string>;
  // The version's subgraphs: where each type and link lives. Whole for no
  // version, Definition v1 and a draft that doesn't parse.
  layout: subgraphs.Layout;
};

/** No version: every label keeps its raw label and id. */
export const NO_NAMING: Naming = {
  version: null,
  types: new Map(),
  links: new Set(),
  ends: new Map(),
  oneValued: new Set(),
  layout: { kind: "whole" },
};

/**
 * The naming rules of a version, in either format: an agent draft's types
 * with their key and names, or Definition v1's entities keyed by their
 * primary key (it declares no names). No version, or one that doesn't
 * parse, is NO_NAMING.
 *
 * @example
 * namingOf(null) === NO_NAMING; // true
 */
export function namingOf(v?: OntologyVersion | null): Naming {
  if (!v) return NO_NAMING;
  if (versionFormat(v) === "agent_bundle") {
    const bundle = readAgentBundle(v.definition);
    if (!bundle.ontology.ok) return { ...NO_NAMING, version: v.id };
    const o = bundle.ontology.value;
    return {
      version: v.id,
      types: new Map(
        o.types.map((t) => [
          t.name,
          { name: t.name, props: t.props, key: t.key, names: t.names },
        ]),
      ),
      links: new Set(o.links.map((l) => l.name)),
      ends: new Map(o.links.map((l) => [l.name, { from: l.from, to: l.to }])),
      oneValued: new Set(
        o.links.filter((l) => l.cardinality === "one").map((l) => l.name),
      ),
      layout: bundle.layout,
    };
  }
  const view = readFoundry(v.definition);
  return {
    version: v.id,
    types: new Map(
      view.entities.map((e) => [
        e.name,
        {
          name: e.name,
          props: e.properties.map((p) => ({ name: p.name, type: p.type })),
          key: e.primary_key ? [e.primary_key] : [],
          names: [],
        },
      ]),
    ),
    links: new Set(view.relationships.map((r) => r.name)),
    ends: new Map(
      view.relationships.map((r) => [r.name, { from: r.from, to: r.to }]),
    ),
    oneValued: new Set(),
    layout: { kind: "whole" },
  };
}

/** The labels of one heading of a grouped list: a subgraph's, or the bridges. */
export type LabelGroup = {
  title: string;
  nodes: ReadonlySet<string>;
  edges: ReadonlySet<string>;
};

/**
 * A split version's labels by subgraph, for lists of what a load holds: a
 * group for each subgraph in name order (its types, and the links that live
 * there with both ends), then Bridges, the links between two subgraphs.
 * Null for a version without subgraphs, whose lists stay as they are. It
 * reads where things live and nothing else: a layout with problems (a
 * projected version is never checked) groups all the same.
 *
 * @example
 * groupsOf(NO_NAMING); // null
 */
export function groupsOf(naming: Naming): LabelGroup[] | null {
  const { layout } = naming;
  if (layout.kind === "whole") return null;
  const bridges = new Set(layout.bridges);
  const homed = (homes: ReadonlyMap<string, string>, name: string) =>
    new Set(
      [...homes].flatMap(([item, home]) => (home === name ? [item] : [])),
    );
  return [
    ...layout.subgraphs.map((s) => ({
      title: s.name,
      nodes: homed(layout.homes.types, s.name),
      edges: new Set(
        [...homed(layout.homes.links, s.name)].filter((l) => !bridges.has(l)),
      ),
    })),
    ...(bridges.size
      ? [{ title: "Bridges", nodes: new Set<string>(), edges: bridges }]
      : []),
  ];
}

/** How a node reads: its name and type, and what the name was made of. */
export type Readable = {
  name: string;
  // The type the version names, or the raw label it doesn't know.
  type: string;
  known: boolean;
  // `prop`: a prop whose name says it names the node (nameRank).
  by: "names" | "prop" | "key" | "name" | "id";
};

/** A node's short id, for a node with nothing better to show. */
export const shortId = (dbId: number) => `#${dbId}`;

// A value as name text: trimmed strings and numbers; anything else, and a
// placeholder with no letter or digit ("." or ".."), is none.
const text = (v: unknown) => {
  const t =
    typeof v === "string"
      ? v.replace(/\s+/g, " ").trim()
      : typeof v === "number" && Number.isFinite(v)
        ? String(v)
        : "";
  return /[\p{L}\p{N}]/u.test(t) ? t : "";
};

// One tagged value of a key and the separator after it, and a whole key.
const KEY_PART = String.raw`([sidt])((?:\\[\\|]|\\u\{[\da-f]+\}|[^\\|])*)`;
const KEY_VALUE = new RegExp(`${KEY_PART}(?:\\||$)`, "g");
const KEY = new RegExp(`^${KEY_PART}(?:\\|${KEY_PART})*$`);
// A key's integers, dates and datetimes are canonical.
const KEY_CANONICAL = {
  i: /^-?(?:0|[1-9]\d*)$/,
  d: /^\d{4}-\d{2}-\d{2}$/,
  t: /^\d{4}-\d{2}-\d{2}T[\d:.]+Z$/,
};

/**
 * A keyed entity's id (the engine's key encoding, schema::Key: each value
 * tagged `s`tring, `i`nteger, `d`ate or date`t`ime, `|` between them, `\`
 * escaping `\`, `|` and control characters in a string) as its values in
 * words, joined by " · "; undefined for anything that isn't one.
 *
 * @example
 * keyText("sAA 100|d2026-03-14"); // "AA 100 · 2026-03-14"
 * keyText("sa\\|b|i42"); // "a|b · 42"
 * keyText("ord 0002"); // undefined
 */
export function keyText(id: string): string | undefined {
  if (!KEY.test(id)) return undefined;
  const values = [...id.matchAll(KEY_VALUE)].map(([, tag, raw]) =>
    tag === "s"
      ? raw!.replace(/\\(?:([\\|])|u\{([\da-f]+)\})/g, (_, c, hex) =>
          c ? c : String.fromCodePoint(parseInt(hex, 16)),
        )
      : KEY_CANONICAL[tag as "i" | "d" | "t"].test(raw!)
        ? raw!
        : undefined,
  );
  return values.every((v) => v) ? values.join(" · ") : undefined;
}

/**
 * Whether a value identifies rather than names: a bare number, a UUID or
 * hash, a prefixed token with capitals and digits (`cus_GLOBEX01`), an
 * all-caps code with a letter after a digit (`U024BE7LH`) or a long run of
 * letters and digits alone. A code or handle people read (`ORD-1001`,
 * `INV12345`, `john_doe123`) is not.
 *
 * @example
 * opaque("cus_GLOBEX01"); // true
 * opaque("ORD-1001"); // false
 */
export function opaque(value: string): boolean {
  const mixed = /\d/.test(value) && /[a-z]/i.test(value);
  return (
    /^\d+$/.test(value) ||
    (/^[\da-f-]{16,}$/i.test(value) && /\d/.test(value)) ||
    (/^[a-z]{1,8}_[a-z\d]{8,}$/i.test(value) &&
      /\d/.test(value) &&
      /[A-Z]/.test(value)) ||
    (/^[A-Z\d]{8,}$/.test(value) && /\d[A-Z]/.test(value)) ||
    (/^[a-z\d]{20,}$/i.test(value) && mixed)
  );
}

// A prop or type name's words, lowercase: `customerName` and `Customer_name`
// are ["customer", "name"].
const words = (s: string) =>
  s
    .replace(/(\p{Ll}|\p{N})(\p{Lu})/gu, "$1 $2")
    .toLowerCase()
    .split(/[^\p{L}\p{N}]+/u)
    .filter(Boolean);
// Props that name the node they're on.
const OWN = new Set([
  "name",
  "displayname",
  "fullname",
  "preferredname",
  "legalname",
  "nickname",
  "title",
  "subject",
  "headline",
  "label",
]);
// Props that reach the node: on a person, often all there is to go by.
const CONTACT = new Set([
  "email",
  "emailaddress",
  "username",
  "handle",
  "login",
  "slug",
  "domain",
]);
// A name's parts, which say nothing alone; FIRST and LAST read together.
const FIRST = new Set(["firstname", "givenname"]);
const LAST = new Set(["lastname", "familyname", "surname"]);
const PARTS = new Set([...FIRST, ...LAST, "middlename", "normname"]);

type Rank = 0 | 1 | 2 | null;
// nameRank's answers per version, so each label's props are ranked once.
const ranks = new WeakMap<Naming, Map<string, Rank>>();

/**
 * What a prop's name says about it naming a node of `label`, best first:
 * 0 its own name or title (`name`, `title`, a Customer's `customer_name`),
 * 1 a way to reach it (`email`, `handle`), 2 some other name (`file_name`),
 * null none. A prop whose name is another of the version's types followed
 * by more words (an Order's `customer_name`) names that one, not this, so
 * it is none.
 *
 * @example
 * nameRank(NO_NAMING, "Customer", "customer_name"); // 0
 * nameRank(NO_NAMING, "Person", "email"); // 1
 */
export function nameRank(naming: Naming, label: string, prop: string): Rank {
  const cache = ranks.get(naming) ?? new Map<string, Rank>();
  if (!ranks.has(naming)) ranks.set(naming, cache);
  const id = `${label}\0${prop}`;
  const hit = cache.get(id);
  if (hit !== undefined) return hit;
  const w = words(prop),
    p = w.join(""),
    own = words(label).join("");
  const another = [...naming.types.keys()].some((t) => {
    const tw = words(t);
    return (
      tw.join("") !== own &&
      w.length > tw.length &&
      tw.every((x, i) => w[i] === x)
    );
  });
  const rank: Rank =
    OWN.has(p) || p === `${own}name` || p === `${own}title`
      ? 0
      : another
        ? null
        : CONTACT.has(p)
          ? 1
          : !PARTS.has(p) && /(name|title)$/.test(p)
            ? 2
            : null;
  cache.set(id, rank);
  return rank;
}

/** The props that may name a node, by nameRank, and a name's two parts. */
type Candidates = {
  own: string[];
  first?: string;
  last?: string;
  contact: string[];
  other: string[];
};

const candidatesOf = (
  naming: Naming,
  label: string,
  props: readonly string[],
): Candidates => {
  const of = (rank: Rank) =>
    props.filter((k) => nameRank(naming, label, k) === rank);
  const part = (parts: ReadonlySet<string>) =>
    props.find((k) => parts.has(words(k).join("")));
  return {
    own: of(0),
    first: part(FIRST),
    last: part(LAST),
    contact: of(1),
    other: of(2),
  };
};

// A known type's candidates, from its declared strings, once per version.
const declared = new WeakMap<Naming, Map<string, Candidates>>();
const declaredOf = (naming: Naming, t: TypeNaming): Candidates => {
  const cache = declared.get(naming) ?? new Map<string, Candidates>();
  if (!declared.has(naming)) declared.set(naming, cache);
  const hit = cache.get(t.name);
  if (hit) return hit;
  const found = candidatesOf(
    naming,
    t.name,
    t.props.filter((p) => p.type === "string").map((p) => p.name),
  );
  cache.set(t.name, found);
  return found;
};

/**
 * The declared prop a keyed type's records read as when its `names` are
 * empty: its first string prop naming it (nameRank 0). What Records sorts
 * and searches its name column by; undefined for a type with names, a type
 * known by its name (its stored name is its identity) or one with none.
 *
 * @example
 * displayProp({ name: "Customer", props: [{ name: "customer_name", type: "string" }], key: ["customer_id"], names: [] }); // "customer_name"
 */
export function displayProp(t: TypeNaming): string | undefined {
  if (t.names.length || !t.key.length) return undefined;
  // Its own name or title never depends on the other types (nameRank).
  return t.props.find(
    (p) => p.type === "string" && nameRank(NO_NAMING, t.name, p.name) === 0,
  )?.name;
}

/**
 * A node's readable name by the version's rules, from its label, its stored
 * properties and its database id. In order: the type's first non-empty
 * `names` prop; for a type known by its name, its stored `name` (its
 * identity); its own name or title (nameRank 0), or its first and last names
 * together; its key props joined, while one of them reads as more than an
 * id (opaque); a way to reach it (1); another name (2); its stored `name`;
 * its key however it reads; a short id. A prop chosen by its name is read
 * unless its value is an opaque token (a bare number is still a name). A
 * label the version doesn't know goes by the same rules over the string
 * props it holds, with no names or key.
 *
 * @example
 * const naming = { ...NO_NAMING, version: "v", types: new Map([["OrderLine", { name: "OrderLine", props: [], key: ["order_number", "line_no"], names: [] }]]) };
 * readable(naming, "OrderLine", { order_number: "ORD-1001", line_no: 2 }, 7).name; // "ORD-1001 · 2"
 * readable(naming, "Account", { email: "ada@acme.example" }, 3); // { name: "ada@acme.example", type: "Account", known: false, by: "prop" }
 * readable(naming, "Account", { account_id: "acct_9fQ2x81Zk" }, 3); // { name: "#3", type: "Account", known: false, by: "id" }
 */
export function readable(
  naming: Naming,
  label: string,
  props: Readonly<Record<string, unknown>>,
  dbId: number,
): Readable {
  const t = naming.types.get(label);
  const known = t !== undefined;
  const read = (name: string, by: Readable["by"]): Readable => ({
    name,
    type: label,
    known,
    by,
  });
  for (const n of t?.names ?? []) {
    const value = text(props[n]);
    if (value) return read(value, "names");
  }
  const stored = text(props.name);
  if (t && !t.key.length && stored) return read(stored, "name");
  // A known type's declared strings, which reads project (namingKeys); else
  // the strings it holds that aren't the layout's.
  const c = t
    ? declaredOf(naming, t)
    : candidatesOf(
        naming,
        label,
        Object.keys(props).filter(
          (k) =>
            typeof props[k] === "string" &&
            !isInternal(naming, "node", label, k),
        ),
      );
  const named = (k: string | undefined) => {
    const value = k === undefined ? "" : text(props[k]);
    return value && (/^\d+$/.test(value) || !opaque(value)) ? value : "";
  };
  const first = (ks: readonly string[]) => ks.map(named).find(Boolean);
  const own = first(c.own);
  if (own) return read(own, "prop");
  const [given, family] = [named(c.first), named(c.last)];
  if (given && family) return read(`${given} ${family}`, "prop");
  const key = (t?.key ?? []).map((k) => text(props[k])).filter(Boolean);
  if (key.some((k) => !opaque(k))) return read(key.join(" · "), "key");
  const other = first(c.contact) || first(c.other);
  if (other) return read(other, "prop");
  if (stored) return read(stored, "name");
  return key.length ? read(key.join(" · "), "key") : read(shortId(dbId), "id");
}

// What the layout keeps on an entity of the version's types: its identity
// and the version that wrote it, which the type's own props already show.
const ENTITY_INTERNAL = new Set([
  "entity_key",
  "norm_name",
  "ontology_version",
]);
const FACT_INTERNAL = new Set(["fact_key", "ontology_version"]);

/**
 * Whether a property is the layout's own rather than the data's: a
 * normalized name or identifier (`<prop>__nn`, `<prop>__id`) and the load
 * anything was written by (`foundry_load`) on anything, Foundry's other
 * stamps (`foundry_*`: the request that created it, the part of its load
 * that made it) on all but Foundry's own labels, an entity's identity on the
 * version's types and a fact's key on its links. Property lists leave these
 * out.
 *
 * @example
 * isInternal(NO_NAMING, "node", "Customer", "company_name__nn"); // true
 * isInternal(NO_NAMING, "node", "Customer", "email__id"); // true
 * isInternal(NO_NAMING, "edge", "billed_to", "foundry_tx"); // true
 * isInternal(NO_NAMING, "node", "FoundryTx", "foundry_tx"); // false
 */
export function isInternal(
  naming: Naming,
  target: "node" | "edge",
  label: string,
  key: string,
): boolean {
  // Foundry's stamps include the load, which the Inspector says apart.
  if (
    key.endsWith("__nn") ||
    key.endsWith("__id") ||
    isFoundryStamp(target, label, key)
  )
    return true;
  return target === "node"
    ? naming.types.has(label) && ENTITY_INTERNAL.has(key)
    : naming.links.has(label) && FACT_INTERNAL.has(key);
}

/**
 * What a node of type `t` may be named by: its `names`, its key props, then
 * its declared string props readable() reads.
 *
 * @example
 * typeNamingKeys(NO_NAMING, { name: "Customer", props: [{ name: "customer_name", type: "string" }, { name: "notes", type: "string" }], key: ["customer_id"], names: [] }); // ["customer_id", "customer_name"]
 */
export function typeNamingKeys(naming: Naming, t: TypeNaming): string[] {
  const { own, first, last, contact, other } = declaredOf(naming, t);
  return [
    ...new Set([
      ...t.names,
      ...t.key,
      ...own,
      ...[first, last].filter((k) => k !== undefined),
      ...contact,
      ...other,
    ]),
  ];
}

/** The most properties a read projects for names: it stays one bounded row per node. */
export const MAX_NAMING_KEYS = 100;

/**
 * Every prop readable() may name a node of the version's types by: their
 * names and key props first, then the declared string props nameRank ranks
 * (and a name's first and last parts), so a read of nodes of any type
 * carries what their names are made of. At most MAX_NAMING_KEYS, keeping
 * names and keys before the rest.
 *
 * @example
 * namingKeys(NO_NAMING); // []
 */
export function namingKeys(naming: Naming): string[] {
  const types = [...naming.types.values()];
  const named = types.flatMap((t) =>
    t.props
      .filter(
        (p) =>
          p.type === "string" &&
          (nameRank(naming, t.name, p.name) !== null ||
            FIRST.has(words(p.name).join("")) ||
            LAST.has(words(p.name).join(""))),
      )
      .map((p) => p.name),
  );
  const keys = new Set(
    [...types.flatMap((t) => [...t.names, ...t.key]), ...named].filter(
      (k) => k !== "name" && !k.startsWith("$"),
    ),
  );
  return [...keys].slice(0, MAX_NAMING_KEYS).sort();
}

/**
 * A name folded the way the ontology agent stores `<prop>__nn` and
 * `norm_name` (oa extraction::text::norm_name): compatibility forms folded,
 * lowercase letter by letter (a final sigma is a sigma), every run of other
 * characters one space, trimmed. Symbols that tell names apart (`+ # & @ $`)
 * are kept, and so is a dot before a letter or digit that starts a word
 * (".NET") or follows two or more of them ("Node.js"); dots after initials
 * or a symbol separate. It is what searches and name filters compare.
 *
 * @example
 * normalizeName("  Helio Biosciences, Inc. "); // "helio biosciences inc"
 * normalizeName("J.K. Rowling") === normalizeName("J. K. Rowling"); // true
 */
export function normalizeName(name: string): string {
  return (
    name
      .normalize("NFKC")
      .toLowerCase()
      // "İ" lowercases to i and a combining dot; the agent folds it to i.
      .replace(/i̇/g, "i")
      // The agent lowercases letter by letter: a final sigma is a sigma.
      .replace(/ς/g, "σ")
      // A dot starts a word after a character that becomes a space, not
      // after a kept symbol ("C#.NET" is "c# net").
      .replace(
        /(?<=[\p{L}\p{N}]{2}|^|[^\p{L}\p{N}\p{M}+#&@$])\.(?=[\p{L}\p{N}])/gu,
        "\uE000",
      )
      .replace(/[^\p{L}\p{N}\p{M}+#&@$\uE000]+/gu, " ")
      .replace(/\uE000/g, ".")
      .trim()
  );
}
