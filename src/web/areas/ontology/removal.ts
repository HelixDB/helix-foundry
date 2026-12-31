import { datalogNames } from "./subgraphs";

// What a smaller version loses: a table mapping, what only it fills, and
// everything that refers to what goes. The engine decides (Revise refuses a
// batch that leaves a reference behind, naming each); this says it up front.

type Table = Record<string, unknown>;
const isTable = (v: unknown): v is Table =>
  !!v && typeof v === "object" && !Array.isArray(v);
const tables = (v: unknown): [string, Table][] =>
  isTable(v)
    ? Object.entries(v).filter((e): e is [string, Table] => isTable(e[1]))
    : [];
const names = (v: unknown): string[] =>
  (Array.isArray(v) ? v : []).filter((x): x is string => typeof x === "string");

/** A version's two files, parsed, and its competency questions' paths by id. */
export type Files = {
  ontology: Table;
  mappings: Table;
  questions: ReadonlyMap<string, readonly string[]>;
};

/**
 * An item that goes, by its id, and why. A subgraph (`subgraph.core`) stays,
 * and stops exporting `needs`.
 */
export type Taken = {
  itemId: string;
  why: string;
  // The item it can't do without, which goes too.
  needs: string;
};

// The table each kind of item lives in, and its file.
const PLACES: Record<string, ["ontology" | "mappings", string]> = {
  type: ["ontology", "types"],
  link: ["ontology", "links"],
  relation: ["ontology", "relations"],
  rule: ["ontology", "rules"],
  constraint: ["ontology", "constraints"],
  mapping: ["mappings", "mappings"],
  extraction: ["mappings", "extractions"],
  enrichment: ["mappings", "enrichments"],
};

const same = (a: unknown, b: unknown) =>
  JSON.stringify(a) === JSON.stringify(b);

/**
 * The files without item `itemId`, or undefined when they hold no such item:
 * a whole item (`link.placed_by`), a question (`cq.CQ1`), or one declaration
 * of a link or relation (`link.placed_by.inverse_of`,
 * `relation.near.implies.close_to`, `link.in.chain.in.part_of`).
 *
 * @example
 * const files = { ontology: { types: { Order: {} } }, mappings: {}, questions: new Map() };
 * without(files, "type.Order"); // { ontology: { types: {} }, mappings: {}, questions: Map {} }
 * without(files, "type.Refund"); // undefined
 */
export function without(files: Files, itemId: string): Files | undefined {
  const [kind = "", name = "", part, ...rest] = itemId.split(".");
  if (kind === "cq") {
    if (!files.questions.has(name) || part !== undefined) return undefined;
    return {
      ...files,
      questions: new Map([...files.questions].filter(([id]) => id !== name)),
    };
  }
  const [file, table] = PLACES[kind] ?? [];
  const items = file && files[file][table!];
  if (!isTable(items) || !Object.hasOwn(items, name)) return undefined;
  const put = (next: Table): Files => ({
    ...files,
    [file!]: { ...files[file!], [table!]: next },
  });
  if (part === undefined) {
    const { [name]: _, ...kept } = items;
    return put(kept);
  }
  const item = items[name];
  if ((kind !== "link" && kind !== "relation") || !isTable(item))
    return undefined;
  const { [part]: value, ...others } = item;
  const list = Array.isArray(value) ? value : undefined;
  const gone = part === "chain" ? rest : rest[0];
  const left =
    part === "inverse_of" && rest.length === 0 && value !== undefined
      ? []
      : list?.filter((x) => !same(x, gone));
  if (!left || (list && left.length === list.length)) return undefined;
  return put({
    ...items,
    [name]: left.length ? { ...others, [part]: left } : others,
  });
}

/**
 * What writes each type and link: its mappings and document routes, by their
 * ids. What People enrichment writes, and the item itself, is by the mappings
 * that make its people: its lookups fill people a table makes.
 */
function writers(files: Files): Map<string, string[]> {
  const out = new Map<string, string[]>();
  const add = (itemId: string, by: string[]) =>
    out.set(itemId, [...new Set([...(out.get(itemId) ?? []), ...by])]);
  const makers = new Map<string, string[]>();
  for (const [name, m] of tables(files.mappings.mappings)) {
    const by = [`mapping.${name}`];
    for (const [, bound] of tables(m.bind)) {
      add(`type.${bound.type}`, by);
      if (bound.missing === "create")
        makers.set(String(bound.type), [
          ...(makers.get(String(bound.type)) ?? []),
          ...by,
        ]);
    }
    for (const l of Array.isArray(m.links) ? m.links : [])
      if (isTable(l)) add(`link.${l.link}`, by);
  }
  for (const [name, route] of tables(files.mappings.extractions)) {
    const by = [`extraction.${name}`];
    for (const [type] of tables(route.types)) add(`type.${type}`, by);
    for (const link of names(route.links)) add(`link.${link}`, by);
  }
  for (const [name, e] of tables(files.mappings.enrichments)) {
    const by = makers.get(String(e.type));
    if (!by) continue;
    add(`enrichment.${name}`, by);
    if (isTable(e.work_history)) add(`link.${e.work_history.link}`, by);
  }
  // A link something writes needs both its ends.
  for (const [name, l] of tables(files.ontology.links))
    for (const end of [l.from, l.to])
      add(`type.${end}`, out.get(`link.${name}`) ?? []);
  return out;
}

/**
 * What `files` still holds that refers to something `gone`, each once with
 * the first it refers to. `gone` names what went by its id, what a rule
 * derived as `derived.<name>`, and what nothing reads any more as
 * `unread.<name>`, to the item that went. A mapping nested in a gone one or
 * that finds its rows, a link with a gone end, a declaration of a gone link
 * or relation, a route, rule, constraint, People enrichment item or question
 * that names a gone item, and a subgraph that exports a gone type all refer
 * to it.
 *
 * @example
 * const files = { ontology: { links: { of: { from: "Refund", to: "Order" } } }, mappings: {}, questions: new Map() };
 * referring(files, new Map([["type.Refund", "type.Refund"]]));
 * // [{ itemId: "link.of", why: "It joins Refund.", needs: "type.Refund" }]
 */
export function referring(
  files: Files,
  gone: ReadonlyMap<string, string>,
): Taken[] {
  const out: Taken[] = [];
  const add = (itemId: string, needs: string, why: string) => {
    if (!out.some((t) => t.itemId === itemId)) out.push({ itemId, why, needs });
  };
  const at = (kinds: string[], name: unknown) =>
    kinds.map((k) => gone.get(`${k}.${String(name)}`)).find(Boolean);
  for (const [name, m] of tables(files.mappings.mappings)) {
    const id = `mapping.${name}`,
      parent = at(["mapping"], m.parent);
    if (parent) add(id, parent, `Its rows are inside ${m.parent}’s.`);
    for (const [, b] of tables(m.bind)) {
      const found = isTable(b.lookup) && at(["mapping"], b.lookup.mapping);
      if (found && isTable(b.lookup))
        add(id, found, `It looks up ${b.lookup.mapping}’s rows.`);
      const type = at(["type"], b.type);
      if (type) add(id, type, `It fills ${b.type}.`);
    }
    for (const l of Array.isArray(m.links) ? m.links : []) {
      const link = isTable(l) && at(["link"], l.link);
      if (link) add(id, link, `It states ${l.link}.`);
    }
  }
  for (const [name, route] of tables(files.mappings.extractions)) {
    for (const [type] of tables(route.types)) {
      const id = at(["type"], type);
      if (id) add(`extraction.${name}`, id, `It reads documents for ${type}.`);
    }
    for (const link of names(route.links)) {
      const id = at(["link"], link);
      if (id) add(`extraction.${name}`, id, `It reads documents for ${link}.`);
    }
  }
  for (const [name, e] of tables(files.mappings.enrichments)) {
    const type = at(["type"], e.type),
      link = isTable(e.work_history) && at(["link"], e.work_history.link);
    if (type) add(`enrichment.${name}`, type, `It enriches ${e.type}.`);
    if (link && isTable(e.work_history))
      add(`enrichment.${name}`, link, `It fills ${e.work_history.link}.`);
  }
  for (const [kind, table] of [
    ["link", "links"],
    ["relation", "relations"],
  ] as const)
    for (const [name, l] of tables(files.ontology[table])) {
      const id = `${kind}.${name}`,
        end =
          kind === "link" && [l.from, l.to].find((type) => at(["type"], type));
      if (end) {
        add(id, `type.${end}`, `It joins ${end}.`);
        continue;
      }
      const inverse = at(["link", "relation"], l.inverse_of);
      if (inverse)
        add(`${id}.inverse_of`, inverse, `It reverses ${l.inverse_of}.`);
      for (const implied of names(l.implies)) {
        const to = at(["link", "relation"], implied);
        if (to) add(`${id}.implies.${implied}`, to, `It implies ${implied}.`);
      }
      for (const steps of Array.isArray(l.chain) ? l.chain : []) {
        const step = names(steps).find((s) => at(["link", "relation"], s));
        if (step)
          add(
            `${id}.chain.${names(steps).join(".")}`,
            at(["link", "relation"], step)!,
            `It goes through ${step}.`,
          );
      }
    }
  for (const [kind, table] of [
    ["rule", "rules"],
    ["constraint", "constraints"],
  ] as const)
    for (const [name, r] of tables(files.ontology[table])) {
      const { heads, reads } = datalogNames(String(r.datalog ?? ""));
      for (const read of reads) {
        const id = at(["type", "link", "relation", "derived"], read);
        if (id) add(`${kind}.${name}`, id, `It reads ${read}.`);
      }
      for (const head of heads) {
        const derived = at(["link", "relation"], head),
          reader = at(["unread"], head);
        if (derived) add(`${kind}.${name}`, derived, `It derives ${head}.`);
        if (reader)
          add(`${kind}.${name}`, reader, `Nothing left reads ${head}.`);
      }
    }
  for (const [id, path] of files.questions)
    for (const step of path) {
      const name = step.replace(/^<|>$/g, ""),
        to = at(["type", "link", "relation"], name);
      if (to) add(`cq.${id}`, to, `It asks about ${name}.`);
    }
  for (const [name, s] of tables(files.ontology.subgraphs))
    for (const type of names(s.exports)) {
      const id = at(["type"], type);
      if (id) add(`subgraph.${name}`, id, `It stops exporting ${type}.`);
    }
  return out;
}

/**
 * What went, as `referring` takes it: `ids`, what their rules derived that no
 * rule `left` does, and what a rule `left` derives of two things or more that
 * only they read, which the engine refuses (a flag, of one, stands alone). A
 * rule is read by what it derives, which needn't be its name.
 */
export function went(
  files: Files,
  left: Files,
  ids: readonly string[],
): Map<string, string> {
  const rules = (f: Files) =>
    (["rule", "constraint"] as const).flatMap((kind) =>
      tables(f.ontology[`${kind}s`]).map(([name, r]) => {
        const datalog = String(r.datalog ?? "");
        return { id: `${kind}.${name}`, datalog, ...datalogNames(datalog) };
      }),
    );
  const before = rules(files),
    after = rules(left),
    derives = (head: string) => after.some((r) => r.heads.includes(head)),
    reads = (name: string) => after.some((r) => r.reads.includes(name)),
    // The name before a `(` with a comma before its `)`, then `:-`.
    wide = (datalog: string, head: string) =>
      new RegExp(`\\b${head}\\s*\\([^()]*,[^()]*\\)\\s*:-`).test(datalog),
    lost = before.filter((r) => ids.includes(r.id));
  return new Map([
    ...ids.map((id) => [id, id] as const),
    ...lost.flatMap((r) =>
      r.heads
        .filter((head) => !derives(head))
        .map((head) => [`derived.${head}`, r.id] as const),
    ),
    ...lost.flatMap((r) =>
      r.reads
        .filter(
          (name) =>
            !reads(name) &&
            after.some((x) => wide(x.datalog, name)) &&
            !["links", "relations"].some(
              (t) =>
                isTable(left.ontology[t]) &&
                Object.hasOwn(left.ontology[t], name),
            ),
        )
        .map((name) => [`unread.${name}`, r.id] as const),
    ),
  ]);
}

/**
 * Everything that refers to `gone`, and to what goes with it in turn, until
 * nothing left does: what a batch that removes `gone` alone leaves behind.
 * `files` still holds `gone`.
 *
 * @example
 * leftBehind(files, ["type.Refund"]).map((t) => t.itemId); // ["link.refund_of", "rule.refunded"]
 */
export function leftBehind(files: Files, gone: readonly string[]): Taken[] {
  const taken: Taken[] = [];
  for (;;) {
    const ids = [...gone, ...taken.map((t) => t.itemId)],
      // A subgraph stays, whatever it stops exporting.
      left = ids.reduce<Files>((f, id) => without(f, id) ?? f, files);
    const more = referring(left, went(files, left, ids)).filter(
      (t) => !ids.includes(t.itemId),
    );
    if (!more.length) return taken;
    taken.push(...more);
  }
}

/**
 * What goes with `mappings`, themselves left out: the mappings that read
 * their rows, the types and links nothing left writes, and everything that
 * refers to any of them. What another mapping or a document route also writes
 * stays. The same whatever their order.
 *
 * @example
 * goesWith(files, ["refunds"]); // [{ itemId: "type.Refund", why: "Only refunds fills it.", needs: "mapping.refunds" }, …]
 */
export function goesWith(files: Files, mappings: readonly string[]): Taken[] {
  const first = mappings.map((m) => `mapping.${m}`),
    // The mappings that read their rows, and those that read theirs.
    along = leftBehind(files, first),
    gone = new Set([...first, ...along.map((t) => t.itemId)]),
    enriches = Object.fromEntries(tables(files.mappings.enrichments));
  const unwritten = [...writers(files)].flatMap(([itemId, by]): Taken[] => {
    const needs = by.findLast((w) => w.startsWith("mapping."));
    if (!needs || !by.every((w) => gone.has(w))) return [];
    const why = itemId.startsWith("enrichment.")
      ? `It enriches ${enriches[itemId.slice("enrichment.".length)]!.type}, which nothing left makes.`
      : by.length === 1
        ? `Only ${needs.slice("mapping.".length)} fills it.`
        : "Nothing left fills it.";
    return [{ itemId, why, needs }];
  });
  const taken = [
    ...along,
    // An enrichment item, then types, then links.
    ...["enrichment.", "type.", "link."].flatMap((kind) =>
      unwritten.filter((t) => t.itemId.startsWith(kind)),
    ),
  ];
  return [
    ...taken,
    ...leftBehind(files, [...first, ...taken.map((t) => t.itemId)]),
  ];
}
