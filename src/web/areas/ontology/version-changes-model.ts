import * as toml from "smol-toml";
import type {
  DefinitionItem,
  DefinitionKind,
  OntologyGeneration,
  OntologyVersion,
} from "../../../shared/wfe";
import { isRecord } from "../../../shared/json";
import { versionFormat, type Format } from "./format";

// How one version's definition differs from another's: what Make current's
// confirmation lists as lost, and a version page's "Changes from vN". The
// backend's ontologyagent.VersionDefinitionChanges reads definitions the same
// way for the Helix MCP (get_version's `changes`, set_current_version's
// note); backend/ontologyagent/testdata/version_changes.json holds the cases
// both check.

/** Each kind in list order (DefinitionKind in wfe.ts), named one and many. */
export const DEFINITION_KINDS: readonly {
  kind: DefinitionKind;
  one: string;
  many: string;
}[] = [
  { kind: "type", one: "type", many: "Types" },
  { kind: "prop", one: "property", many: "Properties" },
  { kind: "link", one: "link", many: "Links" },
  { kind: "relation", one: "relation", many: "Relations" },
  { kind: "mapping", one: "table mapping", many: "Table mappings" },
  { kind: "route", one: "document route", many: "Document routes" },
  {
    kind: "enrichment",
    one: "People enrichment item",
    many: "People enrichment",
  },
  { kind: "rule", one: "rule", many: "Rules" },
  { kind: "constraint", one: "constraint", many: "Constraints" },
];
const ORDER = DEFINITION_KINDS.map((k) => k.kind);

/**
 * How `next` differs from `base`, each list in kind order, then by name. A
 * renamed item is one removed and one added; a property is listed only on a
 * type both define.
 */
export type DefinitionChanges = {
  added: DefinitionItem[];
  // Both define it, other than by its description.
  changed: DefinitionItem[];
  removed: DefinitionItem[];
};

// Each item's body by kind and name, as canonical JSON without its
// description.
type Shape = Map<DefinitionKind, Map<string, string>>;

// JSON with object keys sorted, as Go's encoding/json writes a map; a
// missing value is null.
const canonical = (v: unknown): string =>
  JSON.stringify(v ?? null, (_, value: unknown) =>
    typeof value === "bigint"
      ? value.toString()
      : isRecord(value)
        ? Object.fromEntries(
            Object.keys(value)
              .sort()
              .map((k) => [k, value[k]]),
          )
        : value,
  );

const without = (t: Record<string, unknown>, ...keys: string[]) =>
  Object.fromEntries(Object.entries(t).filter(([k]) => !keys.includes(k)));

function put(shape: Shape, kind: DefinitionKind, name: string, body: unknown) {
  const of = shape.get(kind) ?? new Map<string, string>();
  shape.set(kind, of);
  if (!of.has(name)) of.set(name, canonical(body));
}

// The tables of a TOML table by name, leaving out any value that isn't one.
const tomlTables = (v: unknown): [string, Record<string, unknown>][] =>
  isRecord(v)
    ? Object.entries(v).filter((e): e is [string, Record<string, unknown>] =>
        isRecord(e[1]),
      )
    : [];

function agentShape(def: unknown): Shape | undefined {
  if (!isRecord(def)) return undefined;
  const file = (v: unknown) => {
    try {
      return toml.parse(typeof v === "string" ? v : "", {
        integersAsBigInt: "asNeeded",
      });
    } catch {
      return undefined;
    }
  };
  const ontology = file(def.ontology_toml),
    mappings = file(def.mappings_toml);
  if (!ontology || !mappings) return undefined;
  const types = tomlTables(ontology.types);
  if (!types.length) return undefined;
  const shape: Shape = new Map();
  for (const [name, t] of types) {
    for (const [prop, kind] of isRecord(t.props) ? Object.entries(t.props) : [])
      put(shape, "prop", `${name}.${prop}`, kind);
    put(shape, "type", name, without(t, "description", "props"));
  }
  const kinds: [DefinitionKind, unknown][] = [
    ["link", ontology.links],
    ["relation", ontology.relations],
    ["rule", ontology.rules],
    ["constraint", ontology.constraints],
    ["mapping", mappings.mappings],
    ["route", mappings.extractions],
    ["enrichment", mappings.enrichments],
  ];
  for (const [kind, v] of kinds)
    for (const [name, t] of tomlTables(v))
      put(shape, kind, name, without(t, "description"));
  return shape;
}

// The objects of a JSON array that have a non-empty string name.
const named = (v: unknown) =>
  (Array.isArray(v) ? v : []).filter(
    (e): e is Record<string, unknown> & { name: string } =>
      isRecord(e) && typeof e.name === "string" && e.name !== "",
  );

function foundryShape(def: unknown): Shape | undefined {
  if (!isRecord(def)) return undefined;
  const entities = named(def.entities);
  if (!entities.length) return undefined;
  const shape: Shape = new Map();
  for (const e of entities) {
    if (shape.get("type")?.has(e.name)) continue;
    for (const p of named(e.properties))
      put(shape, "prop", `${e.name}.${p.name}`, p.type);
    put(shape, "type", e.name, without(e, "description", "properties"));
  }
  const kinds: [DefinitionKind, unknown][] = [
    ["link", def.relationships],
    ["rule", def.rules],
    ["constraint", def.constraints],
  ];
  for (const [kind, v] of kinds)
    for (const entry of named(v))
      put(shape, kind, entry.name, without(entry, "description"));
  return shape;
}

// Byte order, as Go's strings.Compare: names are ASCII identifiers.
const byKindAndName = (a: DefinitionItem, b: DefinitionItem) =>
  ORDER.indexOf(a.kind) - ORDER.indexOf(b.kind) ||
  (a.name < b.name ? -1 : a.name > b.name ? 1 : 0);

/**
 * How `next` differs from `base` by what each defines (DefinitionChanges),
 * or undefined when they can't be compared: their formats differ, or either
 * definition doesn't read or defines no type (a version read without its
 * definition, as a list gives it, or an agent draft without its
 * ontology.toml).
 *
 * An agent draft defines its ontology.toml's types (each property of their
 * props apart), links, relations, rules and constraints, and its
 * mappings.toml's mappings, extractions (document routes) and enrichments. A
 * Definition v1 defines its entities (each of their properties apart, by
 * its type), relationships, rules and constraints, the first of a name
 * counted. An item changed when its table, less its description (and a
 * type's props, compared one by one), differs.
 *
 * @example
 * const v = (ontology: string) => ({ id: "v", format: "ONTOLOGY_FORMAT_AGENT_BUNDLE" as const, definition: { ontology_toml: ontology, mappings_toml: "" } });
 * definitionChanges(v('[types.Order]\nprops = { id = "string", eta = "date" }'), v('[types.Order]\nprops = { id = "string" }\n[types.Route]'));
 * // { added: [{ kind: "type", name: "Route" }], changed: [], removed: [{ kind: "prop", name: "Order.eta" }] }
 * definitionChanges(v("[types.Order]"), { id: "w", format: "ONTOLOGY_FORMAT_FOUNDRY_V1", definition: { entities: [{ name: "Order" }] } }); // undefined
 */
export function definitionChanges(
  base: OntologyVersion,
  next: OntologyVersion,
): DefinitionChanges | undefined {
  const format = versionFormat(base);
  if (format !== versionFormat(next)) return undefined;
  const read = format === "agent_bundle" ? agentShape : foundryShape;
  const before = read(base.definition),
    after = read(next.definition);
  if (!before || !after) return undefined;
  const has = (s: Shape, kind: DefinitionKind, name: string) =>
    !!s.get(kind)?.has(name);
  // A property counts only on a type both define: a type added or removed
  // carries its properties with it.
  const onBoth = (kind: DefinitionKind, name: string) => {
    if (kind !== "prop") return true;
    const type = name.slice(0, name.indexOf("."));
    return has(before, "type", type) && has(after, "type", type);
  };
  const items = (
    from: Shape,
    keep: (kind: DefinitionKind, name: string, body: string) => boolean,
  ) =>
    ORDER.flatMap((kind) =>
      [...(from.get(kind) ?? [])]
        .filter(([name, body]) => onBoth(kind, name) && keep(kind, name, body))
        .map(([name]) => ({ kind, name })),
    ).sort(byKindAndName);
  return {
    added: items(after, (kind, name) => !has(before, kind, name)),
    changed: items(after, (kind, name, body) => {
      const was = before.get(kind)?.get(name);
      return was !== undefined && was !== body;
    }),
    removed: items(before, (kind, name) => !has(after, kind, name)),
  };
}

/** Whether `changes` holds nothing. */
export const unchanged = (c: DefinitionChanges) =>
  !c.added.length && !c.changed.length && !c.removed.length;

/**
 * Items grouped by kind, in DEFINITION_KINDS' order, each with its kind's
 * name ("Types", "Document routes"); kinds with none are left out.
 *
 * @example
 * changeGroups([{ kind: "rule", name: "late" }, { kind: "type", name: "Order" }]);
 * // [{ kind: "type", label: "Types", names: ["Order"] }, { kind: "rule", label: "Rules", names: ["late"] }]
 */
export function changeGroups(
  items: readonly DefinitionItem[],
): { kind: DefinitionKind; label: string; names: string[] }[] {
  return DEFINITION_KINDS.flatMap((k) => {
    const names = items.filter((i) => i.kind === k.kind).map((i) => i.name);
    return names.length ? [{ kind: k.kind, label: k.many, names }] : [];
  });
}

/**
 * Items in a sentence, at most `most` of them named and the rest counted, as
 * the backend's ontologyagent.ItemsInWords words them.
 *
 * @example
 * itemsInWords([{ kind: "type", name: "A" }, { kind: "rule", name: "late" }], 5); // "the type A and the rule late"
 * itemsInWords([{ kind: "type", name: "A" }, { kind: "rule", name: "late" }], 1); // "the type A and 1 more"
 */
export function itemsInWords(
  items: readonly DefinitionItem[],
  most: number,
): string {
  const words = items
    .slice(0, most)
    .map(
      (i) =>
        `the ${DEFINITION_KINDS.find((k) => k.kind === i.kind)?.one ?? i.kind} ${i.name}`,
    );
  if (items.length > words.length)
    words.push(`${items.length - words.length} more`);
  return words.length < 2
    ? words.join("")
    : `${words.slice(0, -1).join(", ")} and ${words[words.length - 1]}`;
}

/**
 * Whether making a version of `format` current, in place of one that also
 * defines `removed`, deletes review decisions for good: set-current prunes
 * the decisions an agent draft no longer takes, those on a type or property
 * it doesn't define, and switching back doesn't bring them back (the
 * backend's ontologyagent.DropsDecisions). A Definition v1 prunes nothing.
 *
 * @example
 * dropsDecisions("agent_bundle", [{ kind: "prop", name: "Person.country" }]); // true
 * dropsDecisions("agent_bundle", [{ kind: "rule", name: "late" }]); // false
 */
export const dropsDecisions = (
  format: Format,
  removed: readonly DefinitionItem[],
) =>
  format === "agent_bundle" &&
  removed.some((i) => i.kind === "type" || i.kind === "prop");

/** What a version is compared with on its page, and why that one. */
export type ComparedWith = {
  id: string;
  // current: the ontology's current version, which Make current replaces;
  // base: the version current when its generation was requested;
  // edited: the version its revision edited.
  how: "current" | "base" | "edited";
};

/**
 * What a version's page compares it with: the current version it would
 * replace, else (it is current, or nothing is) the version it came from, its
 * revision's parent before its generation's base; nothing without either.
 *
 * @example
 * comparedWith("v1", "v2", undefined); // { id: "v2", how: "current" }
 * comparedWith("v2", "v2", { baseVersionId: "v1" }); // { id: "v1", how: "base" }
 */
export function comparedWith(
  versionId: string,
  currentId: string,
  generation:
    | Pick<OntologyGeneration, "baseVersionId" | "revision">
    | null
    | undefined,
): ComparedWith | undefined {
  if (currentId && currentId !== versionId)
    return { id: currentId, how: "current" };
  const parent = generation?.revision?.parentVersionId;
  if (parent) return { id: parent, how: "edited" };
  const base = generation?.baseVersionId;
  return base ? { id: base, how: "base" } : undefined;
}
