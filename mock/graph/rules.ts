import { createHash } from "node:crypto";
import { parse } from "smol-toml";
import {
  FOUNDRY_EDGES as E,
  FOUNDRY_NODES as N,
  isFoundryLabel,
} from "../../src/shared/foundry-labels";
import {
  MAX_READS,
  type EntityRef,
  type Read,
  type Severity,
} from "../../src/shared/foundry-read";
import { contractErrors } from "../agent-contract";
import type {
  QueryBucket,
  QueryExpr,
  QueryPeriods,
} from "../../src/shared/wfe";
import { WEEKDAYS, cycleOf, cyclePlace } from "../../src/shared/query-buckets";
import { normName } from "./extract";
import {
  HelixDateTime,
  type LoadGraph,
  type MockNode,
  type Value,
} from "./store";
import {
  MAX_SETTLED_ROWS,
  admit,
  nameUnsafe,
  narrows,
  settled,
  settles,
  widened,
  type View,
} from "./view";

// The mock's stand-in for the ontology agent's rules on the read path:
// a load's version's rules, link declarations and
// constraints evaluated over the load's stated facts, bottom-up, stratum by
// stratum, with the first derivation of each fact kept for "why". The
// engine evaluates on demand and within a budget; the mock's graphs are
// small, so it evaluates the whole load per request, and its answers have
// the engine's shapes exactly (contract/ontology_agent/read_result.json, as
// tests/unit/agent-contract.test.ts checks).
//
// The datalog it reads is the engine's without values: `head(x, y) :- a(x,
// z), not b(z, y).`, variables and `_` only, type atoms (`Customer(c)`), one
// or more clauses per rule. A rule or constraint with values (a property
// compared, a date) is the engine's alone: the mock leaves it out. A link or relation is declared `inverse_of`,
// `symmetric`, `transitive` or `implies`; each declaration is a rule of its
// own, named as the engine names it (`decl:in.transitive`,
// `decl:contains.inverse_of.in`, `decl:based_in.implies.located`). A
// constraint's head is `violation(...)`; its rules are `constraint:<name>`.
//
// A link declared `cardinality = "one"` is checked as the engine checks it,
// a constraint of its own (`<link>.cardinality`, block, by the rule
// `decl:<link>.cardinality`): `violation(x, a, b) :- link(x, a), link(x,
// b), a < b.`, one violation per conflicting pair (the mock orders entities
// by type, then key or name).
//
// A rule never derives a link or relation from an entity to itself: such a
// fact is a self-loop, counted as not checked and shown live on the
// entity's page as `<pred>.self_loop` (warn), never stored. A sweep
// (sweepViolations, at the end of each load and extract job) stores one
// FoundryViolation {violation_key, constraint, version, severity, entities,
// opened_by} per violation, -FOUNDRY_CONCERNS {position}-> each entity it
// names, as the engine's sweep does.

type Atom = { pred: string; args: string[] };
type Literal = { neg: boolean; atom: Atom };
// `via` names it as reads do: `rule:<name>`, `constraint:<name>` or
// `decl:<owner>.<what>`.
// `lt`: the first variable's entity orders before the second's.
type Rule = { via: string; head: Atom; body: Literal[]; lt?: [string, string] };
type Constraint = { name: string; severity: Severity; rules: Rule[] };

export type Program = {
  types: Set<string>;
  // Each type's props (each with its declared type) and names props, and
  // whether a text search may start from it (it has `names`, or is known by
  // its name).
  props: Map<string, Map<string, string>>;
  names: Map<string, string[]>;
  // Each type's key props, in the order the ontology declares them.
  keys: Map<string, string[]>;
  searchable: Set<string>;
  // Pred strings ("link:x", "relation:x") of what may never self-loop.
  binary: Set<string>;
  rules: Rule[];
  constraints: Constraint[];
};

type Fact = {
  pred: string;
  args: number[];
  stated: boolean;
  // The rules that derive it, by their `via`.
  rules: Set<string>;
  // Its first derivation: the rule, the facts it rests on, and what didn't
  // hold (an arg the rule wrote `_` is null).
  derivation?: {
    via: string;
    premises: string[];
    nots: { pred: string; args: (number | null)[] }[];
  };
};

export type Model = {
  g: LoadGraph;
  program: Program;
  facts: Map<string, Fact>;
  // Self-loops a rule would make, once per pred and entity.
  selfLoops: { pred: string; node: number }[];
  violations: {
    constraint: string;
    severity: Severity;
    args: number[];
    key: string;
  }[];
};

const VAR = /^(?:_|[a-z][A-Za-z0-9_]*)$/;
const ATOM = /^(not\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\(([^()]*)\)$/;
const factKey = (pred: string, args: number[]) =>
  `${pred}\u001f${args.join("\u001f")}`;

type Table = Record<string, unknown>;
const tables = (v: unknown): [string, Table][] =>
  v && typeof v === "object"
    ? Object.entries(v as Table).filter(
        (e): e is [string, Table] => !!e[1] && typeof e[1] === "object",
      )
    : [];
const texts = (v: unknown) =>
  (Array.isArray(v) ? v : typeof v === "string" ? [v] : []).filter(
    (x): x is string => typeof x === "string",
  );

/** Splits a body at its top-level commas: atoms keep theirs. */
function literals(body: string): string[] {
  const out: string[] = [];
  let depth = 0,
    from = 0;
  for (let i = 0; i < body.length; i++) {
    if (body[i] === "(") depth++;
    else if (body[i] === ")") depth--;
    else if (body[i] === "," && depth === 0) {
      out.push(body.slice(from, i));
      from = i + 1;
    }
  }
  out.push(body.slice(from));
  return out.map((s) => s.trim()).filter(Boolean);
}

/**
 * The version's rules as a program: each name resolved to a type atom, a
 * link, a relation or a derived predicate. Throws on datalog the mock can't
 * read, so a fixture it can't evaluate fails loudly.
 */
export function compile(ontologyToml: string): Program {
  const doc = parse(ontologyToml) as Table;
  const types = new Set(tables(doc.types).map(([n]) => n));
  const links = tables(doc.links),
    relations = tables(doc.relations);
  const kinds = new Map<string, string>([
    ...links.map(([n]) => [n, "link"] as const),
    ...relations.map(([n]) => [n, "relation"] as const),
  ]);
  const pred = (name: string, arity: number, head?: string) => {
    if (head) return head;
    if (types.has(name) && arity === 1) return `type:${name}`;
    return `${kinds.get(name) || "derived"}:${name}`;
  };
  const clauses = (via: string, datalog: string, head?: string): Rule[] =>
    datalog
      .split(/\.\s*(?=[A-Za-z_]|$)/)
      .map((c) => c.trim())
      .filter(Boolean)
      .map((clause) => {
        const [h, b = ""] = clause.split(":-");
        const atom = (s: string, asHead = false): Literal => {
          const m = ATOM.exec(s.trim());
          const args = (m?.[3] || "").split(",").map((a) => a.trim());
          if (!m || !args.every((a) => VAR.test(a)))
            throw new Error(`the mock can't read \`${s.trim()}\` in ${via}`);
          return {
            neg: !!m[1],
            atom: {
              pred: pred(m[2]!, args.length, asHead ? head : undefined),
              args,
            },
          };
        };
        return {
          via,
          head: atom(h!, true).atom,
          body: literals(b).map((l) => atom(l)),
        };
      });
  const declared = [...links, ...relations].flatMap(([name, t]) => {
    const p = `${kinds.get(name)}:${name}`,
      of = (owner: string, kind: string) => ({ via: `decl:${owner}.${kind}` });
    const pos = (q: string, ...args: string[]): Literal => ({
      neg: false,
      atom: { pred: q, args },
    });
    const rules: Rule[] = [];
    for (const inverse of texts(t.inverse_of)) {
      const q = `${kinds.get(inverse) || "link"}:${inverse}`;
      // Each side derives the other, a rule owned by its body's link.
      rules.push(
        {
          ...of(inverse, `inverse_of.${name}`),
          head: { pred: p, args: ["a", "b"] },
          body: [pos(q, "b", "a")],
        },
        {
          ...of(name, `inverse_of.${inverse}`),
          head: { pred: q, args: ["a", "b"] },
          body: [pos(p, "b", "a")],
        },
      );
    }
    if (t.symmetric === true)
      rules.push({
        ...of(name, "symmetric"),
        head: { pred: p, args: ["a", "b"] },
        body: [pos(p, "b", "a")],
      });
    if (t.transitive === true)
      rules.push({
        ...of(name, "transitive"),
        head: { pred: p, args: ["a", "c"] },
        body: [pos(p, "a", "b"), pos(p, "b", "c")],
      });
    for (const implied of texts(t.implies))
      rules.push({
        ...of(name, `implies.${implied}`),
        head: {
          pred: `${kinds.get(implied) || "link"}:${implied}`,
          args: ["a", "b"],
        },
        body: [pos(p, "a", "b")],
      });
    return rules;
  });
  const cardinality = links
    .filter(([, t]) => t.cardinality === "one")
    .map(([name]): Constraint => {
      const link = (...args: string[]): Literal => ({
        neg: false,
        atom: { pred: `link:${name}`, args },
      });
      return {
        name: `${name}.cardinality`,
        severity: "block",
        rules: [
          {
            via: `decl:${name}.cardinality`,
            head: {
              pred: `violation:${name}.cardinality`,
              args: ["x", "a", "b"],
            },
            body: [link("x", "a"), link("x", "b")],
            lt: ["a", "b"],
          },
        ],
      };
    });
  return {
    types,
    props: new Map(
      tables(doc.types).map(([n, t]) => [
        n,
        new Map(
          Object.entries(
            t.props && typeof t.props === "object" ? t.props : {},
          ).map(([p, ty]) => [p, String(ty)]),
        ),
      ]),
    ),
    names: new Map(tables(doc.types).map(([n, t]) => [n, texts(t.names)])),
    keys: new Map(tables(doc.types).map(([n, t]) => [n, texts(t.key)])),
    searchable: new Set(
      tables(doc.types)
        .filter(([, t]) => texts(t.names).length > 0 || !texts(t.key).length)
        .map(([n]) => n),
    ),
    binary: new Set([...kinds].map(([n, k]) => `${k}:${n}`)),
    rules: [
      ...declared,
      ...tables(doc.rules).flatMap(([name, r]) =>
        readable(() => clauses(`rule:${name}`, String(r.datalog || ""))),
      ),
    ],
    constraints: [
      ...tables(doc.constraints).flatMap(([name, c]): Constraint[] => {
        const rules = readable(() =>
          clauses(
            `constraint:${name}`,
            String(c.datalog || ""),
            `violation:${name}`,
          ),
        );
        return rules.length
          ? [
              {
                name,
                severity:
                  c.severity === "block" || c.severity === "info"
                    ? c.severity
                    : "warn",
                rules,
              },
            ]
          : [];
      }),
      ...cardinality,
    ],
  };
}

/** `read`'s rules, or none when their datalog has values the mock can't read. */
function readable(read: () => Rule[]): Rule[] {
  try {
    return read();
  } catch {
    return [];
  }
}

/** Each derived pred's stratum: after what it reads, past what it negates. */
function strata(rules: Rule[]): Rule[][] {
  const level = new Map<string, number>();
  const at = (p: string) => level.get(p) || 0;
  for (let changed = true, rounds = 0; changed; rounds++) {
    if (rounds > rules.length + 1)
      throw new Error("the mock's rules negate through a cycle");
    changed = false;
    for (const r of rules) {
      const need = Math.max(
        0,
        ...r.body.map((l) => at(l.atom.pred) + (l.neg ? 1 : 0)),
      );
      if (need > at(r.head.pred)) {
        level.set(r.head.pred, need);
        changed = true;
      }
    }
  }
  const out: Rule[][] = [];
  for (const r of rules) (out[at(r.head.pred)] ||= []).push(r);
  return out.filter(Boolean);
}

const isEntity = (n: MockNode, program: Program) =>
  program.types.has(n.label) &&
  (typeof n.props.entity_key === "string" ||
    typeof n.props.norm_name === "string");

/** Evaluates the program over one load's stated facts. */
export function evaluate(g: LoadGraph, program: Program): Model {
  const facts = new Map<string, Fact>();
  const byPred = new Map<string, Fact[]>();
  const add = (f: Fact) => {
    facts.set(factKey(f.pred, f.args), f);
    byPred.set(f.pred, [...(byPred.get(f.pred) || []), f]);
  };
  for (const n of g.nodes())
    if (isEntity(n, program))
      add({
        pred: `type:${n.label}`,
        args: [n.id],
        stated: true,
        rules: new Set(),
      });
  for (const e of g.graph.edges.values()) {
    if (e.props.foundry_load !== g.load || isFoundryLabel("edge", e.label))
      continue;
    const p = `link:${e.label}`;
    if (!program.binary.has(p) || facts.has(factKey(p, [e.from, e.to])))
      continue;
    add({ pred: p, args: [e.from, e.to], stated: true, rules: new Set() });
  }
  const selfLoops = new Map<string, { pred: string; node: number }>();

  // Every binding of a rule's body, with the facts it used.
  const bindings = (r: Rule) => {
    type B = { vars: Map<string, number>; used: string[] };
    let out: B[] = [{ vars: new Map(), used: [] }];
    for (const { neg, atom } of r.body) {
      const next: B[] = [];
      for (const b of out) {
        const matches = (byPred.get(atom.pred) || []).filter((f) =>
          atom.args.every((a, i) => {
            if (a === "_") return true;
            const bound = b.vars.get(a);
            return bound === undefined ? !neg : bound === f.args[i];
          }),
        );
        if (neg) {
          if (!matches.length) next.push(b);
          continue;
        }
        for (const f of matches) {
          const vars = new Map(b.vars);
          let fits = true;
          atom.args.forEach((a, i) => {
            if (a === "_") return;
            const bound = vars.get(a);
            if (bound === undefined) vars.set(a, f.args[i]!);
            else if (bound !== f.args[i]) fits = false;
          });
          if (fits)
            next.push({ vars, used: [...b.used, factKey(f.pred, f.args)] });
        }
      }
      out = next;
    }
    // The engine's order of entities: by type, then key or name.
    const order = (a: number) => {
      const n = g.node(a)!;
      return `${n.label}\u001f${canonical(n)}`;
    };
    const lt = r.lt;
    return out
      .filter(
        (b) => !lt || order(b.vars.get(lt[0])!) < order(b.vars.get(lt[1])!),
      )
      .map((b) => ({
        ...b,
        nots: r.body
          .filter((l) => l.neg)
          .map((l) => ({
            pred: l.atom.pred,
            args: l.atom.args.map((a) => (a === "_" ? null : b.vars.get(a)!)),
          })),
      }));
  };

  const fire = (r: Rule) => {
    let added = false;
    for (const b of bindings(r)) {
      const args = r.head.args.map((a) => b.vars.get(a));
      if (args.some((a) => a === undefined))
        throw new Error(`${r.via}: its head has an unbound variable`);
      const at = args as number[];
      if (
        program.binary.has(r.head.pred) &&
        at.length === 2 &&
        at[0] === at[1]
      ) {
        selfLoops.set(`${r.head.pred}\u001f${at[0]}`, {
          pred: r.head.pred,
          node: at[0]!,
        });
        continue;
      }
      const key = factKey(r.head.pred, at);
      const derivation = { via: r.via, premises: b.used, nots: b.nots };
      const f = facts.get(key);
      if (f) {
        f.rules.add(r.via);
        if (!f.derivation) {
          f.derivation = derivation;
          added = true;
        }
        continue;
      }
      add({
        pred: r.head.pred,
        args: at,
        stated: false,
        rules: new Set([r.via]),
        derivation,
      });
      added = true;
    }
    return added;
  };

  for (const stratum of strata(program.rules))
    for (let more = true; more; ) more = stratum.map(fire).some(Boolean);
  const model: Model = {
    g,
    program,
    facts,
    selfLoops: [...selfLoops.values()],
    violations: [],
  };
  for (const c of program.constraints) {
    c.rules.forEach(fire);
    for (const f of byPred.get(`violation:${c.name}`) || [])
      model.violations.push({
        constraint: c.name,
        severity: c.severity,
        args: f.args,
        key: violationKey(model, c.name, f.args),
      });
  }
  return model;
}

/** The engine's canonical form of an entity: \u0002 and its key, or its name. */
const canonical = (n: MockNode) =>
  typeof n.props.entity_key === "string"
    ? `\u0002${n.props.entity_key}`
    : String(n.props.norm_name);
const entities = (m: Model, args: number[]) =>
  args.map((a) => {
    const n = m.g.node(a)!;
    return `${n.label}\u001f${canonical(n)}`;
  });
const violationKey = (m: Model, constraint: string, args: number[]) =>
  createHash("sha256")
    .update([constraint, ...entities(m, args)].join("\u001e"))
    .digest("hex");

/** An entity node as the engine names it. */
export function refOf(n: MockNode): EntityRef {
  return {
    type: n.label,
    id: String(n.props.entity_key ?? n.props.norm_name),
  };
}

/**
 * The load's entity a lookup names, if it holds exactly one: by its id; by
 * its key's plain values (the mock keys a row by them as they are, a key of
 * several props by its values joined with `/`); or by a name in any spelling,
 * a named type's or one of a keyed type's names. With a key or a name and no
 * type, among every type, as the engine finds it.
 */
function keyText(m: Model, type: string, k: unknown): string | undefined {
  if (typeof k !== "object" || !k) return String(k).trim();
  const props = m.program.keys.get(type) || [];
  const values = k as Record<string, unknown>;
  if (
    props.length !== Object.keys(values).length ||
    props.some((p) => values[p] === undefined)
  )
    return undefined;
  return props.map((p) => String(values[p])).join("/");
}

function lookupOf(m: Model, ref: unknown): MockNode[] {
  const r = ref as Partial<
    Record<"type" | "id" | "name", unknown> & { key: unknown }
  > | null;
  if (!r || typeof r !== "object") return [];
  const held = (n: MockNode | undefined) =>
    n && isEntity(n, m.program) ? n : undefined;
  if (typeof r.id === "string") {
    const n =
      typeof r.type === "string"
        ? held(
            m.g.find(r.type, "entity_key", r.id) ||
              m.g.find(r.type, "norm_name", r.id),
          )
        : undefined;
    return n ? [n] : [];
  }
  const types = typeof r.type === "string" ? [r.type] : [...m.program.types];
  const found = new Set<MockNode>();
  for (const t of types) {
    const key = r.key === undefined ? undefined : keyText(m, t, r.key);
    const at: [string, string][] =
      key !== undefined
        ? [["entity_key", key]]
        : r.key !== undefined
          ? []
          : typeof r.name === "string"
            ? [
                "norm_name",
                ...(m.program.names.get(t) || []).map((p) => `${p}__nn`),
              ].map((p) => [p, normName(String(r.name))] as [string, string])
            : [];
    // Every match, not the first: two of a type sharing a name is ambiguous.
    for (const n of m.g.nodes())
      if (
        n.label === t &&
        held(n) &&
        at.some(([prop, value]) => n.props[prop] === value)
      )
        found.add(n);
  }
  return [...found];
}

/** What a read's lookups resolved to, as the reader sees them (see `answer`). */
const resolved = new WeakMap<object, MockNode>();

/** The one entity a lookup names: as the read resolved it, or if it names exactly one. */
function nodeOf(m: Model, ref: unknown): MockNode | undefined {
  if (ref && typeof ref === "object" && resolved.has(ref))
    return resolved.get(ref);
  const found = lookupOf(m, ref);
  return found.length === 1 ? found[0] : undefined;
}

/**
 * Brings the load's violation records up to date with the model, as the
 * engine's sweep does: every record is written again, so a closed
 * violation's record goes.
 */
export function sweepViolations(m: Model, version: string): void {
  for (const n of [...m.g.nodes()].filter((x) => x.label === N.Violation))
    m.g.graph.removeNode(n.id);
  for (const v of m.violations) {
    const id = m.g.addNode(N.Violation, {
      violation_key: v.key,
      constraint: v.constraint,
      version,
      severity: v.severity,
      entities: entities(m, v.args),
      opened_by: "sweep",
    });
    v.args.forEach((a, position) =>
      m.g.addEdge(E.CONCERNS, id, a, { position }),
    );
  }
}

/** The load's stored violation records, in key order. */
function records(m: Model) {
  return [...m.g.nodes()]
    .filter((n) => n.label === N.Violation)
    .map((n) => ({
      key: String(n.props.violation_key),
      constraint: String(n.props.constraint),
      version: String(n.props.version),
      severity: n.props.severity as Severity,
      openedBy: String(n.props.opened_by),
      args: (m.g.graph.outgoing.get(n.id) || [])
        .map((e) => m.g.graph.edges.get(e)!)
        .filter((e) => e.label === E.CONCERNS)
        .sort((a, b) => Number(a.props.position) - Number(b.props.position))
        .map((e) => e.to),
    }))
    .sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
}

const basisOf = (f: Fact) =>
  f.stated ? (f.derivation ? "both" : "stated") : "derived";
const refs = (m: Model, args: number[]) => args.map((a) => refOf(m.g.node(a)!));
// A link's facts are its own; a relation's or a rule's only rules give
// (the mock has no relation members).
const holderOf = (pred: string) => (pred.startsWith("link:") ? pred : null);
const rulesOf = (f: Fact) => [...f.rules].sort();
const byPredThenArgs = (m: Model) => (a: Fact, b: Fact) =>
  a.pred.localeCompare(b.pred) ||
  refs(m, a.args)
    .map((r) => r.id)
    .join("\u0000")
    .localeCompare(
      refs(m, b.args)
        .map((r) => r.id)
        .join("\u0000"),
    );

/**
 * A proof of a fact, as an explain read answers it: premises first, each
 * step once. A stated fact is its own proof, derived as well or not; a type
 * atom is a `type` step; a negated atom that held is a `not` step.
 */
function explain(m: Model, root: Fact | undefined) {
  const steps: {
    pred: string;
    args: (EntityRef | null)[];
    via: string;
    premises: number[];
  }[] = [];
  if (!root) return { kind: "explain", steps, root: null };
  const index = new Map<string, number>();
  const push = (s: (typeof steps)[number]) => steps.push(s) - 1;
  const step = (f: Fact): number => {
    const key = factKey(f.pred, f.args);
    const seen = index.get(key);
    if (seen !== undefined) return seen;
    const d = f.stated ? undefined : f.derivation;
    const premises = d
      ? [
          ...d.premises.map((p) => step(m.facts.get(p)!)),
          ...d.nots.map((n) =>
            push({
              pred: n.pred,
              args: n.args.map((a) =>
                a === null ? null : refOf(m.g.node(a)!),
              ),
              via: "not",
              premises: [],
            }),
          ),
        ]
      : [];
    const at = push({
      pred: f.pred,
      args: refs(m, f.args),
      via: d ? d.via : f.pred.startsWith("type:") ? "type" : "stated",
      premises,
    });
    index.set(key, at);
    return at;
  };
  return { kind: "explain", steps, root: step(root) };
}

/** A failure as the engine words it, with the fields its code carries. */
type Failure =
  | { code: "budget" | "hub"; message: string; limit: number }
  | { code: "unknown_entity"; message: string }
  | { code: "not_visible" | "invalid"; message: string; pointer?: string };
type Answer = { ok: Record<string, unknown> } | { error: Failure };
const invalid = (message: string): Answer => ({
  error: { code: "invalid", message },
});
/** A part or read told to fail with `code`, as the engine says it. */
const told = (code: "budget" | "hub" | "invalid"): Failure =>
  code === "invalid"
    ? { code, message: "the program can't evaluate it" }
    : code === "budget"
      ? {
          code,
          message: "the read needs more Rounds than its budget of 64",
          limit: 64,
        }
      : {
          code,
          message: "an adjacency list has more than 10000 facts",
          limit: 10000,
        };

/** The program's constraint a violations read names, as reads name it. */
const constraintOf = (m: Model, name: string) =>
  m.program.constraints.find((c) => c.name === name);

/** The evidence nodes about an entity. */
const aboutOf = (m: Model, id: number) =>
  [...m.g.nodes()].filter(
    (x) =>
      x.label === N.Evidence &&
      (m.g.graph.outgoing.get(x.id) || []).some((k) => {
        const edge = m.g.graph.edges.get(k)!;
        return edge.label === E.ABOUT && edge.to === id;
      }),
  );

/**
 * Whether an entity is one the reader may see: its type is full, or a row the
 * reader holds states it, or a document it holds names it. A keyed entity some
 * other row states isn't shown by a document: its id is its key, which is that
 * row's to say.
 */
function entityVisible(m: Model, view: View, n: MockNode) {
  const reach = view.types.get(n.label);
  if (reach === "full") return true;
  if (!reach) return false;
  const rows = aboutOf(m, n.id).filter(
    (x) => typeof x.props.source === "string",
  );
  if (
    rows.some((x) =>
      view.holdsRow(
        String(x.props.source),
        String(x.props.mapping),
        String(x.props.row_key),
      ),
    )
  )
    return true;
  if (view.keyed.has(n.label) && rows.length) return false;
  return [...m.g.nodes()].some(
    (x) =>
      x.label === N.Mention &&
      view.holdsDocument(String(x.props.doc_id)) &&
      (m.g.graph.outgoing.get(x.id) || []).some((k) => {
        const edge = m.g.graph.edges.get(k)!;
        return edge.label === E.MENTION_OF && edge.to === n.id;
      }),
  );
}

/** Whether a fact is one the reader may see: a row or quote it holds states it. */
function factVisible(m: Model, view: View, link: string, s: number, o: number) {
  const reach = view.links.get(link);
  if (reach === "full") return true;
  if (!reach) return false;
  const edge = (m.g.graph.outgoing.get(s) || [])
    .map((id) => m.g.graph.edges.get(id)!)
    .find((x) => x.label === link && x.to === o);
  return (
    !!edge &&
    [...m.g.nodes()].some(
      (x) =>
        x.label === N.Evidence &&
        x.props.fact_key === edge.props.fact_key &&
        (typeof x.props.source === "string"
          ? view.holdsRow(
              String(x.props.source),
              String(x.props.mapping),
              String(x.props.row_key),
            )
          : view.holdsDocument(String(x.props.doc_id))),
    )
  );
}

/** A property of an entity as the reader sees it. */
function settle(m: Model, view: View, n: MockNode, prop: string): unknown {
  const about = aboutOf(m, n.id);
  const s = settled(
    view,
    engineValue(n.props[prop]),
    about
      .filter(
        (x) =>
          typeof x.props.source === "string" &&
          Array.isArray(x.props.props) &&
          x.props.props.includes(prop),
      )
      .map((x) => {
        // What the row gave each property, as the engine keeps it: JSON of
        // {prop: {value, valid}}; none on a row written before rows kept them.
        const values =
          typeof x.props.values === "string"
            ? (JSON.parse(x.props.values) as Record<string, { value: unknown }>)
            : {};
        return {
          source: String(x.props.source),
          mapping: String(x.props.mapping),
          rowKey: String(x.props.row_key),
          ...(prop in values ? { value: values[prop]!.value } : {}),
        };
      }),
    about
      .filter((x) => typeof x.props.quote === "string" && x.props.prop === prop)
      .map((x) => ({
        documentId: String(x.props.doc_id),
        value: x.props.value,
      })),
  );
  return s.from === "stored"
    ? engineValue(n.props[prop])
    : s.from === "none"
      ? null
      : s.value;
}

/**
 * One read's answer over the model, in the engine's shapes. `errors` makes
 * a part of entity reads fail with that code (the mock's knob for a pred too
 * deep to compute): a pred string, or `violations`. `view` is what a reader
 * who holds only some of the load's sources may see (./view.ts): the model
 * is then of its projected ontology.
 */
export function answer(
  m: Model,
  read: Read,
  opts: {
    errors?: Record<string, "budget" | "hub" | "invalid">;
    view?: View;
  } = {},
): Answer {
  const errors = opts.errors || {};
  const view = opts.view?.whole ? undefined : opts.view;
  if ("view" in read)
    return {
      ok: {
        kind: "view",
        ontology_toml: view?.ontologyToml ?? "",
        mappings_toml: view?.mappingsToml ?? "",
        partial: view?.partial ?? [],
      },
    };
  // Every entity a read names must be one the load holds.
  const named: unknown[] =
    "entity" in read
      ? [read.entity]
      : "pattern" in read
        ? read.pattern.args.filter(Boolean)
        : "explain" in read
          ? read.explain.args
          : "violations" in read
            ? [read.violations.entity].filter(Boolean)
            : "evidence" in read
              ? "fact" in read.evidence
                ? [read.evidence.fact.subject, read.evidence.fact.object]
                : [read.evidence.entity]
              : [];
  for (const r of named) {
    const ref = r as Partial<EntityRef>;
    if (ref.type !== undefined && !m.program.types.has(ref.type))
      return invalid(`\`${ref.type}\` is not a type`);
    // One the reader may not see is one the load doesn't hold, for it; several are refused.
    const found = lookupOf(m, ref).filter(
      (n) => !view || entityVisible(m, view, n),
    );
    if (found.length > 1)
      return invalid(
        `${JSON.stringify(ref)} names more than one entity, such as ${found
          .slice(0, 5)
          .map((n) => JSON.stringify(refOf(n)))
          .join(", ")}; give its \`type\`, or its \`id\``,
      );
    const held = found[0];
    if (held && r && typeof r === "object") resolved.set(r, held);
    if (!held)
      return {
        error: {
          code: "unknown_entity",
          message: `the load holds no ${ref.id !== undefined ? `${ref.type} ${ref.id}` : JSON.stringify(ref)}`,
        },
      };
  }
  if ("entity" in read) {
    const n = nodeOf(m, read.entity)!;
    const mine = [...m.facts.values()]
      .filter(
        (f) =>
          f.derivation &&
          !f.pred.startsWith("type:") &&
          !f.pred.startsWith("violation:") &&
          !(f.pred in errors) &&
          f.args.includes(n.id),
      )
      .sort(byPredThenArgs(m));
    const stored = new Set(records(m).map((r) => r.key));
    return {
      ok: {
        kind: "entity",
        entity: refOf(n),
        derived: mine
          .filter((f) => f.args.length >= 2)
          .map((f) => ({
            pred: f.pred,
            holder: holderOf(f.pred),
            args: refs(m, f.args),
            basis: basisOf(f),
            rules: rulesOf(f),
          })),
        flags: mine
          .filter((f) => f.args.length === 1)
          .map((f) => ({
            name: f.pred.slice(f.pred.indexOf(":") + 1),
            rules: rulesOf(f),
          })),
        // The violations naming it first, self-loops among them.
        violations:
          "violations" in errors
            ? []
            : [
                ...m.violations
                  .filter((v) => v.args[0] === n.id)
                  .map((v) => ({
                    constraint: v.constraint,
                    severity: v.severity,
                    entities: refs(m, v.args),
                    stored: stored.has(v.key),
                  })),
                ...m.selfLoops
                  .filter((s) => s.node === n.id)
                  .map((s) => ({
                    constraint: `${s.pred.slice(s.pred.indexOf(":") + 1)}.self_loop`,
                    severity: "warn",
                    entities: [refOf(n)],
                    stored: false,
                  })),
              ],
        errors: Object.entries(errors).map(([pred, code]) => ({
          pred,
          ...told(code),
        })),
      },
    };
  }
  if ("pattern" in read) {
    const { pred, args } = read.pattern;
    if (!args.some(Boolean)) return invalid("a pattern needs a bound argument");
    const want = args.map((a) => (a ? nodeOf(m, a)!.id : null));
    return {
      ok: {
        kind: "pattern",
        rows: [...m.facts.values()]
          .filter(
            (f) =>
              f.pred === pred &&
              f.args.length === want.length &&
              want.every((w, i) => w === null || w === f.args[i]) &&
              (!view ||
                !pred.startsWith("link:") ||
                factVisible(
                  m,
                  view,
                  pred.slice("link:".length),
                  f.args[0]!,
                  f.args[1]!,
                )),
          )
          .sort(byPredThenArgs(m))
          .map((f) => ({
            args: refs(m, f.args),
            holder: holderOf(f.pred),
            basis: basisOf(f),
            rules: rulesOf(f),
          })),
      },
    };
  }
  if ("explain" in read) {
    if (
      view &&
      read.explain.pred.startsWith("link:") &&
      view.links.get(read.explain.pred.slice("link:".length)) !== "full"
    )
      return {
        error: {
          code: "not_visible",
          message: `\`${read.explain.pred}\` is only partly in the sources you can read`,
        },
      };
    const ids = read.explain.args.map((a) => nodeOf(m, a)!.id);
    return {
      ok: explain(m, m.facts.get(factKey(read.explain.pred, ids))),
    };
  }
  if ("violations" in read) {
    const { constraint, entity, after, limit = 100 } = read.violations;
    if (limit < 1 || limit > 1000)
      return invalid("a page holds 1 to 1,000 records");
    if (constraint && !constraintOf(m, constraint))
      return invalid(`no constraint \`${constraint}\` has stored records`);
    const n = entity ? nodeOf(m, entity) : undefined;
    const page = records(m)
      .filter(
        (r) =>
          (!constraint || r.constraint === constraint) &&
          (!n || r.args.includes(n.id)) &&
          (!after || r.key > after) &&
          (!view || !!constraintOf(m, r.constraint)),
      )
      .slice(0, limit);
    return {
      ok: {
        kind: "violations",
        records: page.map((r) => ({
          violation_key: r.key,
          constraint: r.constraint,
          version: r.version,
          severity: r.severity,
          entities: refs(m, r.args),
          opened_by: r.openedBy,
        })),
        // The engine gives `next` for a full page.
        next: page.length === limit ? page.at(-1)!.key : null,
      },
    };
  }
  if ("evidence" in read) {
    const e = read.evidence;
    const limit = e.limit ?? 10;
    if (limit < 1 || limit > 100)
      return invalid("evidence comes 1 to 100 pieces at a time");
    const evidence = [...m.g.nodes()].filter((x) => x.label === N.Evidence);
    const quote = (x: MockNode) => {
      const section = (m.g.graph.outgoing.get(x.id) || [])
        .map((id) => m.g.graph.edges.get(id)!)
        .find((y) => y.label === E.FROM_SECTION);
      return {
        kind: "quote",
        doc_id: String(x.props.doc_id),
        section: Number((section && m.g.node(section.to)?.props.ordinal) ?? 0),
        start: Number(x.props.start),
        end: Number(x.props.end),
        quote: String(x.props.quote),
        confidence: Number(x.props.confidence ?? 1),
      };
    };
    const row = (x: MockNode) => ({
      kind: "row",
      source: String(x.props.source),
      mapping: String(x.props.mapping),
      row_key: String(x.props.row_key),
      confidence: Number(x.props.confidence ?? 1),
    });
    if (!("fact" in e)) {
      // The rows that state the entity; with `prop`, the rows that set it,
      // then each document quote stating a value of it, with the value.
      const id = nodeOf(m, e.entity)!.id;
      const about = (x: MockNode) =>
        (m.g.graph.outgoing.get(x.id) || []).some((k) => {
          const edge = m.g.graph.edges.get(k)!;
          return edge.label === E.ABOUT && edge.to === id;
        });
      const prop = e.prop ?? null;
      const mine = evidence.filter(about);
      const rows = mine
        .filter(
          (x) =>
            typeof x.props.source === "string" &&
            (prop === null ||
              (Array.isArray(x.props.props) && x.props.props.includes(prop))),
        )
        .map(row);
      const quotes =
        prop === null
          ? []
          : mine
              .filter(
                (x) =>
                  typeof x.props.quote === "string" && x.props.prop === prop,
              )
              .map((x) => ({ ...quote(x), value: x.props.value }));
      return {
        ok: {
          kind: "evidence",
          items: [...rows, ...quotes]
            .filter((i) => !view || heldEvidence(view, i))
            .slice(0, limit),
        },
      };
    }
    const s = nodeOf(m, e.fact.subject)!,
      o = nodeOf(m, e.fact.object)!;
    const edge = [...(m.g.graph.outgoing.get(s.id) || [])]
      .map((id) => m.g.graph.edges.get(id)!)
      .find((x) => x.label === e.fact.link && x.to === o.id);
    const of = evidence.filter(
      (x) => !!edge && x.props.fact_key === edge.props.fact_key,
    );
    const quotes = of
      .filter((x) => typeof x.props.quote === "string")
      .map(quote);
    const rows = of.filter((x) => typeof x.props.source === "string").map(row);
    return {
      ok: {
        kind: "evidence",
        items: [...quotes, ...rows]
          .filter((i) => !view || heldEvidence(view, i))
          .slice(0, limit),
      },
    };
  }
  return typedQuery(m, read.query, view);
}

/** Whether the reader holds what a piece of evidence comes from. */
const heldEvidence = (
  view: View,
  i: {
    kind: string;
    source?: string;
    mapping?: string;
    row_key?: string;
    doc_id?: string;
  },
) =>
  i.kind === "row"
    ? view.holdsRow(String(i.source), String(i.mapping), String(i.row_key))
    : view.holdsDocument(String(i.doc_id));

type Query = Extract<Read, { query: unknown }>["query"];
type Where = NonNullable<Query["start"]["where"]>;

// A prop as the engine's JSON writes it (schema's Instant, AutoSi): a
// DateTime with no fraction when it is a whole second, else three digits.
const engineValue = (v: Value | undefined): Value =>
  v instanceof HelixDateTime ? v.toJSON().replace(/\.000Z$/, "Z") : (v ?? null);

/**
 * The first and last day of a date's month or year (contract 4.46.0), which
 * a date condition compares by, as the engine's `date_span` does; none for a
 * day, `today` or text that is no month or year.
 *
 * @example
 * dateSpan("2026-02"); // ["2026-02", "2026-02-28"]
 * dateSpan("2026"); // ["2026", "2026-12-31"]
 * dateSpan("2026-03-14"); // undefined
 */
export function dateSpan(s: string): [string, string] | undefined {
  const [, year, month] = /^(\d{4})(?:-(\d{2}))?$/.exec(s) ?? [];
  if (!year) return undefined;
  if (!month) return [s, `${year}-12-31`];
  const m = Number(month);
  if (m < 1 || m > 12) return undefined;
  const last = new Date(Date.UTC(Number(year), m, 0)).getUTCDate();
  return [s, `${year}-${month}-${String(last).padStart(2, "0")}`];
}

/** Whether `s` is a date condition's value: a real day, a month or year, or today's. */
const dateForm = (s: string): boolean => {
  if (dateSpan(s) || /^today(?:[+-]\d+d)?$/.test(s)) return true;
  if (!/^\d{4}-\d{2}-\d{2}$/.test(s)) return false;
  const day = new Date(`${s}T00:00:00Z`);
  return !Number.isNaN(day.getTime()) && day.toISOString().startsWith(s);
};

/**
 * A date condition on a month or year as the engine plans it: its span of
 * days, `=` within it, `<` before its first, `<=` up to its last, `>` past
 * its last, `>=` from its first (dates are ISO text, ordered as text).
 */
const spanned = (c: Where[number]): Where => {
  const span = typeof c.value === "string" ? dateSpan(c.value) : undefined;
  if (!span) return [c];
  const [first, last] = span;
  switch (c.op) {
    case "=":
      return [
        { prop: c.prop, op: ">=", value: first },
        { prop: c.prop, op: "<=", value: last },
      ];
    case "<=":
    case ">":
      return [{ ...c, value: last }];
    default:
      return [c];
  }
};

/**
 * Whether a node passes every condition, as the engine tests them. A
 * datetime holds Helix's DateTime, and a condition's value (RFC 3339, which
 * typedQuery has checked) is read as one, to the millisecond: they compare
 * by instant.
 */
function passes(n: MockNode, where: Where): boolean {
  return where.every((c) => {
    const held = n.props[c.prop];
    const v = held instanceof HelixDateTime ? held.ms : (held ?? null);
    if (c.op === "is_null") return v === null;
    if (c.op === "not_null") return v !== null;
    // A comparison never holds for an absent value, `!=` included.
    if (v === null) return false;
    const want =
      held instanceof HelixDateTime
        ? HelixDateTime.parse(String(c.value))!.ms
        : (c.value as string | number | boolean);
    switch (c.op) {
      case "=":
        return v === want;
      case "!=":
        return v !== want;
      case "<":
        return (v as number) < (want as number);
      case "<=":
        return (v as number) <= (want as number);
      case ">":
        return (v as number) > (want as number);
      case ">=":
        return (v as number) >= (want as number);
      case "contains":
        return typeof v === "string" && v.includes(String(want));
      case "starts_with":
        return typeof v === "string" && v.startsWith(String(want));
    }
  });
}

/** Words of a name or a search, folded. */
const words = (s: string) =>
  s
    .toLowerCase()
    .split(/[^\p{L}\p{N}]+/u)
    .filter(Boolean);

/** An expression's two props, in order. */
const exprOperands = (e: QueryExpr): [string, string] =>
  "days_between" in e ? e.days_between : "diff" in e ? e.diff : e.ratio;

/**
 * A number computed from two of an entity's props, as the engine computes
 * it (contract 4.26.0); null where either is missing or not of the kind it
 * takes, a date isn't to the day, or the result isn't a finite number.
 *
 * @example
 * exprValue({ a: "2026-03-01", b: HelixDateTime.parse("2026-03-03T12:00:00Z") }, { days_between: ["a", "b"] }); // 2.5
 * exprValue({ a: "2026-03", b: "2026-03-03" }, { days_between: ["a", "b"] }); // null
 * exprValue({ a: 7, b: 10 }, { diff: ["a", "b"] }); // -3
 * exprValue({ a: 5, b: 0 }, { ratio: ["a", "b"] }); // null
 */
export function exprValue(
  props: Record<string, unknown>,
  e: QueryExpr,
): number | null {
  const [a, b] = exprOperands(e).map((p) => props[p]);
  const finite = (x: number) => (Number.isFinite(x) ? x : null);
  if ("days_between" in e) {
    // A date to the day from its midnight UTC; a datetime's DateTime by
    // its millisecond.
    const time = (v: unknown) =>
      v instanceof HelixDateTime
        ? v.ms
        : typeof v === "string" && /^\d{4}-\d{2}-\d{2}$/.test(v)
          ? Date.parse(`${v}T00:00:00Z`)
          : null;
    const [from, to] = [time(a), time(b)];
    return from === null ||
      to === null ||
      Number.isNaN(from) ||
      Number.isNaN(to)
      ? null
      : finite((to - from) / 86_400_000);
  }
  if (typeof a !== "number" || typeof b !== "number") return null;
  if ("diff" in e) return finite(a - b);
  return b === 0 ? null : finite(a / b);
}

/**
 * A typed query's answer over the model, as the engine gives it: the start
 * type's entities (by ids, the best 100 of a text search of their names, or
 * all), each step along a link, relation or two-place derived predicate
 * from or to each, the filters, then rows, a count, counts by value or an
 * aggregate (groupCount, aggregateOf); a prop the type doesn't have, or a
 * limit out of range, is `invalid` with a pointer to it.
 */
function typedQuery(m: Model, q: Query, view?: View): Answer {
  const steps = q.steps || [],
    filters = q.filters || [];
  const bad = (pointer: string, message: string): Answer => ({
    error: { code: "invalid", message, pointer },
  });
  const types = [q.start.type, ...steps.map((s) => s.to)];
  for (const [i, t] of types.entries())
    if (!m.program.types.has(t))
      return bad(
        i ? `/steps/${i - 1}/to` : "/start/type",
        `\`${t}\` is not a type`,
      );
  const known = (at: number, prop: string) =>
    prop === "name" || !!m.program.props.get(types[at]!)?.has(prop);
  const conditions: [string, number, Where][] = [
    ["/start/where", 0, q.start.where || []],
    ...steps.map((s, i): [string, number, Where] => [
      `/steps/${i}/where`,
      i + 1,
      s.where || [],
    ]),
  ];
  // As the engine's `condition`: a text test only of text (`name` is), a
  // boolean only by = and !=, and a datetime's value an RFC 3339 instant.
  const typeOf = (at: number, prop: string) =>
    prop === "name" ? "string" : m.program.props.get(types[at]!)?.get(prop);
  for (const [pointer, at, where] of conditions)
    for (const [k, c] of where.entries()) {
      if (!known(at, c.prop))
        return bad(`${pointer}/${k}/prop`, `\`${c.prop}\` is no property`);
      const type = typeOf(at, c.prop);
      if ((c.op === "contains" || c.op === "starts_with") && type !== "string")
        return bad(`${pointer}/${k}/op`, `\`${c.prop}\` is not text`);
      if (
        type === "boolean" &&
        !["=", "!=", "is_null", "not_null"].includes(c.op)
      )
        return bad(
          `${pointer}/${k}/op`,
          "booleans are only compared with = and !=",
        );
      if (
        type === "datetime" &&
        c.op !== "is_null" &&
        c.op !== "not_null" &&
        (typeof c.value !== "string" || !HelixDateTime.parse(c.value))
      )
        return bad(
          `${pointer}/${k}/value`,
          `\`${c.prop}\` is a datetime: compare it with an RFC 3339 instant, such as 2026-03-14T09:30:00Z`,
        );
      if (type === "date" && c.op !== "is_null" && c.op !== "not_null") {
        if (typeof c.value !== "string" || !dateForm(c.value))
          return bad(
            `${pointer}/${k}/value`,
            `${JSON.stringify(c.value ?? null)} is not a date value: send an ISO date ("2026-10-01"), an ISO month or year ("2026-10", "2026") for its days, or "today" or "today-30d"`,
          );
        const span = dateSpan(c.value);
        if (span && c.op === "!=")
          return bad(
            `${pointer}/${k}/value`,
            `\`${c.prop}\` is a date, and outside ${c.value} is two ranges: query < "${span[0]}" and > "${span[1]}" apart`,
          );
      }
    }
  // Each position's conditions with a date's month or year as its days.
  const within = (at: number, where: Where): Where =>
    where.flatMap((c) => (typeOf(at, c.prop) === "date" ? spanned(c) : [c]));
  const preds = steps.map((s) =>
    m.program.binary.has(`link:${s.via}`)
      ? `link:${s.via}`
      : m.program.binary.has(`relation:${s.via}`)
        ? `relation:${s.via}`
        : `derived:${s.via}`,
  );
  const { ids = null, keys = null, text = null } = q.start;
  if ([ids, keys, text].filter((x) => x !== null).length > 1)
    return bad("/start/text", "give one of `ids`, `keys` and `text`");
  if (text !== null && !words(text).length)
    return bad("/start/text", "the text has no word to search for");
  const ret = q.return;
  const last = steps.length;
  const groupLimit = (pointer: string, limit: number) =>
    limit < 1 || limit > 100
      ? bad(pointer, "groups come 1 to 100 at a time")
      : undefined;
  // A date or a datetime prop's type: only those have calendar periods
  // and a least or greatest time (contract 4.38.0).
  const timeTypeOf = (at: number, prop: string) => {
    const t = typeOf(at, prop);
    return t === "date" || t === "datetime" ? t : undefined;
  };
  // A group's bucket and zone, checked as the engine's planner checks them
  // (bucketed): the zone first, then the prop's type, then a cyclic
  // bucket's limit, which keeps its whole cycle (contract 4.46.0).
  const bucketRefusal = (
    g: { at: number; prop: string } & QueryPeriods,
    pointer: string,
    limit: number,
    limitAt: string,
  ) => {
    const { bucket, time_zone } = g as {
      bucket?: QueryBucket;
      time_zone?: string;
    };
    if (time_zone !== undefined && !ianaZone(time_zone))
      return bad(
        `${pointer}/time_zone`,
        `\`${time_zone}\` is not an IANA time zone, such as \`Europe/Berlin\` or \`UTC\``,
      );
    if (time_zone !== undefined && !bucket)
      return bad(
        `${pointer}/time_zone`,
        "a `time_zone` reads a `bucket`: give one",
      );
    if (!bucket) return undefined;
    const t = timeTypeOf(g.at, g.prop);
    if (!t)
      return bad(
        `${pointer}/bucket`,
        `\`${g.prop}\` is not a date or datetime: only those group by a \`bucket\``,
      );
    if (bucket === "hour_of_day" && t === "date")
      return bad(
        `${pointer}/bucket`,
        `\`${g.prop}\` is a date, which has no hour: \`hour_of_day\` groups a datetime`,
      );
    const cycle = cycleOf(bucket);
    if (cycle !== undefined && limit < cycle)
      return bad(
        limitAt,
        `\`${bucket}\` has ${cycle} groups, which a limit keeps whole: give at least ${cycle}`,
      );
    return undefined;
  };
  if ("group_count" in ret) {
    const { at, prop, limit = 50 } = ret.group_count;
    const refused = groupLimit("/return/group_count/limit", limit);
    if (refused) return refused;
    if (at > last || !known(at, prop))
      return bad("/return/group_count/prop", `\`${prop}\` is no property`);
    const unbucketed = bucketRefusal(
      ret.group_count,
      "/return/group_count",
      limit,
      "/return/group_count/limit",
    );
    if (unbucketed) return unbucketed;
  }
  // An expression's two props, each one the type has (never `name`).
  const knownExpr = (at: number, e: QueryExpr) =>
    exprOperands(e).every((p) => p !== "name" && known(at, p));
  if ("aggregate" in ret) {
    const { at, group_by = null, limit = 50 } = ret.aggregate;
    const refused = groupLimit("/return/aggregate/limit", limit);
    if (refused) return refused;
    const a = ret.aggregate;
    if (a.expr !== undefined) {
      if (at > last || !knownExpr(at, a.expr))
        return bad("/return/aggregate/expr", "no such expression");
    } else if (at > last || a.prop === "name" || !known(at, a.prop))
      return bad("/return/aggregate/prop", `\`${a.prop}\` is no number`);
    // A date or a datetime has a least and a greatest, no sum or mean.
    if (a.prop && timeTypeOf(at, a.prop) && (a.fn === "sum" || a.fn === "avg"))
      return bad(
        "/return/aggregate/fn",
        `\`${a.prop}\` is a date or datetime: take its \`min\` or \`max\``,
      );
    if (group_by && (group_by.at > last || !known(group_by.at, group_by.prop)))
      return bad("/return/aggregate/group_by", "no such group");
    const unbucketed =
      group_by &&
      bucketRefusal(
        group_by,
        "/return/aggregate/group_by",
        limit,
        "/return/aggregate/limit",
      );
    if (unbucketed) return unbucketed;
  }
  if ("rows" in ret) {
    const { columns, order_by = null, limit = 50, offset = 0 } = ret.rows;
    if (limit < 1 || limit > 200)
      return bad("/return/rows/limit", "rows come 1 to 200 at a time");
    if (offset > 10_000)
      return bad("/return/rows/offset", "offset must be at most 10000");
    for (const [k, c] of columns.entries())
      if (
        c.at > last ||
        (c.prop != null && !known(c.at, c.prop)) ||
        (c.expr != null && (c.prop != null || !knownExpr(c.at, c.expr)))
      )
        return bad(`/return/rows/columns/${k}`, "no such column");
    if (
      order_by &&
      (order_by.at > last ||
        (order_by.expr !== undefined
          ? !knownExpr(order_by.at, order_by.expr)
          : !known(order_by.at, order_by.prop)))
    )
      return bad("/return/rows/order_by", "no such order");
  }
  if (view) {
    const refused = admit(view, q);
    if (refused) return { error: refused };
  }
  // Position 0.
  let start = [...m.g.nodes()].filter(
    (n) =>
      n.label === q.start.type &&
      isEntity(n, m.program) &&
      (!ids || ids.includes(refOf(n).id)) &&
      (!keys ||
        keys.some((k) => keyText(m, q.start.type, k) === n.props.entity_key)) &&
      passes(n, within(0, q.start.where || [])),
  );
  // A text search's matches, best first, by rank: exact (a name, or the key),
  // then names it begins, then shared words, as the engine ranks them.
  const rank = new Map<number, number>();
  if (text !== null) {
    const want = new Set(words(text));
    const norm = normName(text);
    const tier = (n: MockNode) => {
      const names = [
        n.props.norm_name,
        ...(m.program.names.get(n.label) || []).map((p) => n.props[`${p}__nn`]),
      ].filter((v): v is string => typeof v === "string");
      if (names.includes(norm) || n.props.entity_key === text.trim()) return 0;
      return names.some((v) => v.startsWith(`${norm} `)) ? 1 : 2;
    };
    // Query words its name or names props hold.
    const score = (n: MockNode) => {
      const have = new Set(
        [
          n.props.name,
          ...(m.program.names.get(n.label) || []).map((p) => n.props[p]),
        ].flatMap((v) => (typeof v === "string" ? words(v) : [])),
      );
      return [...want].filter((w) => have.has(w)).length;
    };
    start = start
      .map((n) => [n, tier(n), score(n)] as const)
      .filter(([, t, s]) => t === 0 || s > 0)
      .sort(
        ([a, t, x], [b, u, y]) =>
          t - u || y - x || canonical(a).localeCompare(canonical(b)),
      )
      .slice(0, 100)
      .map(([n]) => n);
    start.forEach((n, i) => rank.set(n.id, i));
  }
  // Every path: a node per position, and the fact each step went along.
  type Path = { nodes: number[]; facts: Fact[] };
  let paths: Path[] = start.map((n) => ({ nodes: [n.id], facts: [] }));
  steps.forEach((s, i) => {
    const out = s.dir === "out";
    const along = [...m.facts.values()].filter(
      (f) => f.pred === preds[i] && f.args.length === 2,
    );
    paths = paths.flatMap((p) => {
      const at = p.nodes[p.nodes.length - 1]!;
      return along.flatMap((f) => {
        const [from, to] = out ? f.args : [f.args[1]!, f.args[0]!];
        const n = from === at ? m.g.node(to!) : undefined;
        return n && n.label === s.to && passes(n, within(i + 1, s.where || []))
          ? [{ nodes: [...p.nodes, n.id], facts: [...p.facts, f] }]
          : [];
      });
    });
  });
  const stored = new Set(
    records(m).flatMap((r) => r.args.map((a) => `${r.constraint}\u001f${a}`)),
  );
  paths = paths.filter((p) =>
    filters.every((f) => {
      const n = p.nodes[f.at];
      if (n === undefined) return false;
      if ("holds" in f) return m.facts.has(factKey(`derived:${f.holds}`, [n]));
      if ("not_holds" in f)
        return !m.facts.has(factKey(`derived:${f.not_holds}`, [n]));
      return stored.has(`${f.violates}\u001f${n}`);
    }),
  );
  const echoReturn = () => {
    if ("rows" in ret)
      return {
        rows: {
          columns: ret.rows.columns.map((c) => ({
            at: c.at,
            prop: c.prop ?? null,
            ...(c.expr ? { expr: c.expr } : {}),
          })),
          order_by: ret.rows.order_by
            ? { desc: false, ...ret.rows.order_by }
            : null,
          limit: ret.rows.limit ?? 50,
          ...(ret.rows.offset ? { offset: ret.rows.offset } : {}),
        },
      };
    if ("count" in ret)
      return { count: { distinct_at: ret.count.distinct_at ?? null } };
    // As the engine writes them: a limit always, a bucket only when given.
    const given = <T extends object>(o: T) =>
      Object.fromEntries(Object.entries(o).filter(([, v]) => v !== undefined));
    if ("group_count" in ret)
      return {
        group_count: {
          ...given(ret.group_count),
          limit: ret.group_count.limit ?? 50,
        },
      };
    return {
      aggregate: {
        ...given(ret.aggregate),
        group_by: ret.aggregate.group_by ? given(ret.aggregate.group_by) : null,
        limit: ret.aggregate.limit ?? 50,
      },
    };
  };
  const echo = {
    start: {
      type: q.start.type,
      where: (q.start.where || []).map((c) => ({ value: null, ...c })),
      ids,
      ...(keys ? { keys } : {}),
      text,
    },
    steps: steps.map((s) => ({
      ...s,
      where: (s.where || []).map((c) => ({ value: null, ...c })),
    })),
    filters,
    return: echoReturn(),
  };
  // What a narrowed read matched would say how much it can't see.
  const narrowed = !!view && narrows(view, q);
  const stats = {
    matched: narrowed ? 0 : start.length,
    patterns: narrowed ? 0 : steps.length,
    terminal: "rust",
  };
  if ("count" in ret) {
    const at = ret.count.distinct_at ?? last;
    return {
      ok: {
        kind: "query",
        query_echo: echo,
        result: {
          kind: "count",
          count: new Set(paths.map((p) => p.nodes[at])).size,
        },
        stats,
      },
    };
  }
  if ("group_count" in ret || "aggregate" in ret) {
    // A group's entities may be ones the reader sees only some of.
    if (narrowed)
      return {
        error: {
          code: "not_visible",
          message:
            "only part of this is in the sources shared with you, so it can't be counted",
        },
      };
    const result =
      "group_count" in ret
        ? groupCount(m, paths, ret.group_count)
        : aggregateOf(
            m,
            paths,
            ret.aggregate,
            ret.aggregate.prop === undefined
              ? undefined
              : timeTypeOf(ret.aggregate.at, ret.aggregate.prop),
          );
    return { ok: { kind: "query", query_echo: echo, result, stats } };
  }
  const { columns, order_by = null, limit = 50, offset = 0 } = ret.rows;
  const named = [...new Set(columns.map((c) => c.at))];
  const value = (n: MockNode, prop: string) =>
    prop === "name" ? (n.props.name ?? null) : engineValue(n.props[prop]);
  // What an order reads: a prop (a DateTime by its instant), or a number
  // computed from two.
  const measured = (n: MockNode, by: { prop?: string; expr?: QueryExpr }) => {
    const held = by.prop === undefined ? undefined : n.props[by.prop];
    return by.expr
      ? exprValue(n.props, by.expr)
      : held instanceof HelixDateTime
        ? held.ms
        : value(n, by.prop!);
  };
  // Distinct over the positions the columns name.
  const rows = [
    ...new Map(
      paths.map((p) => [named.map((at) => p.nodes[at]).join(","), p]),
    ).values(),
  ];
  const entityOrder = (p: Path) =>
    named.map((at) => canonical(m.g.node(p.nodes[at]!)!)).join("\u0000");
  rows.sort((a, b) => {
    if (order_by) {
      const x = measured(m.g.node(a.nodes[order_by.at]!)!, order_by),
        y = measured(m.g.node(b.nodes[order_by.at]!)!, order_by);
      // Absent values first ascending, last descending.
      const c =
        x === y
          ? 0
          : x === null
            ? -1
            : y === null
              ? 1
              : (x as number | string) < (y as number | string)
                ? -1
                : 1;
      if (c) return order_by.desc ? -c : c;
    }
    // A text search's rows keep its ranks.
    const r =
      (rank.get(a.nodes[0]!) ?? Infinity) - (rank.get(b.nodes[0]!) ?? Infinity);
    if (r) return r;
    return entityOrder(a).localeCompare(entityOrder(b));
  });
  // For a reader who sees only some of them: of every row within reach, those
  // it may see, up to what it asked, with what is hidden not counted.
  const partly = (at: number, prop?: string | null) =>
    narrowed && settles(view!, types[at]!, prop);
  const page = !narrowed
    ? rows.slice(offset, offset + limit)
    : rows
        .slice(0, widened(view!, q))
        .filter(
          (p) =>
            named.every(
              (at) =>
                view!.types.get(types[at]!) !== "partial" ||
                entityVisible(m, view!, m.g.node(p.nodes[at]!)!),
            ) &&
            steps.every((s, i) => {
              if (!named.includes(i) || !named.includes(i + 1)) return true;
              const f = p.facts[i]!;
              return (
                !f.stated ||
                !f.pred.startsWith("link:") ||
                factVisible(m, view!, s.via, f.args[0]!, f.args[1]!)
              );
            }),
        )
        .slice(
          0,
          columns.some((c) => partly(c.at, c.prop))
            ? Math.min(limit, MAX_SETTLED_ROWS)
            : limit,
        );
  const nameOf = (n: MockNode) =>
    view && nameUnsafe(view, n.label)
      ? refOf(n).id
      : String(n.props.name ?? refOf(n).id);
  return {
    ok: {
      kind: "query",
      query_echo: echo,
      result: {
        kind: "rows",
        rows: page.map((p) => ({
          cells: columns.map((c) => {
            const n = m.g.node(p.nodes[c.at]!)!;
            if (c.expr) return exprValue(n.props, c.expr);
            return c.prop == null
              ? { ...refOf(n), name: nameOf(n) }
              : c.prop === "name"
                ? nameOf(n)
                : partly(c.at, c.prop)
                  ? settle(m, view!, n, c.prop)
                  : value(n, c.prop);
          }),
          // Each step whose two positions the columns both name.
          edges: steps.flatMap((_, i) => {
            if (!named.includes(i) || !named.includes(i + 1)) return [];
            const f = p.facts[i]!;
            return [
              f.stated && f.pred.startsWith("link:")
                ? {
                    step: i,
                    fact: {
                      link: f.pred.slice("link:".length),
                      subject: refOf(m.g.node(f.args[0]!)!),
                      object: refOf(m.g.node(f.args[1]!)!),
                    },
                  }
                : { step: i, derived: { pred: f.pred, args: refs(m, f.args) } },
            ];
          }),
        })),
        total: narrowed ? page.length : rows.length,
      },
      stats,
    },
  };
}

type Paths = { nodes: number[] }[];
type GroupValue = string | number | boolean | null;

const DAY = 86_400_000;

/**
 * Whether `zone` is one the engine's chrono-tz names: an IANA id in its own
 * shape (segments of letters, digits, `_`, `+` and `-`, each starting with a
 * capital: never an offset such as `+02:00`, which Intl takes since ES2024),
 * that Intl takes, and in its own case when canonical (chrono-tz's names are
 * case-sensitive; Intl's aren't). An alias Intl resolves to another id
 * (`US/Eastern`) is taken as written; one in the wrong case whose segments
 * still start with capitals (`Us/Eastern`) is taken too, which the engine
 * refuses: Intl gives no alias's own case.
 *
 * @example
 * ianaZone("Europe/Berlin"); // true
 * ianaZone("US/Eastern"); // true
 * ianaZone("europe/berlin"); // false
 * ianaZone("us/eastern"); // false
 * ianaZone("+02:00"); // false
 * ianaZone("Mars/Olympus"); // false
 */
export function ianaZone(zone: string): boolean {
  if (!/^[A-Z][A-Za-z0-9_+-]*(\/[A-Z][A-Za-z0-9_+-]*)*$/.test(zone))
    return false;
  let resolved: string;
  try {
    resolved = new Intl.DateTimeFormat("en-US", {
      timeZone: zone,
    }).resolvedOptions().timeZone;
  } catch {
    return false;
  }
  return (
    zone === resolved ||
    zone === "UTC" ||
    resolved.toLowerCase() !== zone.toLowerCase()
  );
}

/** An instant's local year, month, day, hour and ISO weekday (0 Monday) in `zone`. */
function localParts(ms: number, zone: string) {
  const parts = Object.fromEntries(
    new Intl.DateTimeFormat("en-US", {
      timeZone: zone,
      hourCycle: "h23",
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      weekday: "short",
    })
      .formatToParts(new Date(ms))
      .map((p) => [p.type, p.value]),
  );
  return {
    day: new Date(Date.UTC(+parts.year!, +parts.month! - 1, +parts.day!)),
    hour: +parts.hour! % 24,
  };
}

/**
 * The period (contract 4.38.0, 4.46.0) a held date or datetime is in by
 * `bucket`, named as the engine names it (Periods::period): a datetime by
 * its local day in `time_zone` (UTC when left out), an ISO week by the year
 * of its Thursday, a date to the month or year its own period, or the
 * bucket's that holds it; a datetime's local hour ("09:00"), and a date's or
 * datetime's day of week ("Mon"). Null for anything else: a date's hour, a
 * coarser date's day of week, a value that is no time.
 */
function periodOf(
  held: Value | undefined,
  { bucket, time_zone = "UTC" }: { bucket: QueryBucket; time_zone?: string },
): string | null {
  if (typeof held === "string" && /^\d{4}(?:-\d{2})?$/.test(held))
    return bucket === "hour_of_day" || bucket === "day_of_week"
      ? null
      : bucket === "year"
        ? held.slice(0, 4)
        : bucket === "quarter" && held.length === 7
          ? `${held.slice(0, 4)}-Q${Math.floor((+held.slice(5) - 1) / 3) + 1}`
          : held;
  const local =
    held instanceof HelixDateTime
      ? localParts(held.ms, time_zone)
      : typeof held === "string" && /^\d{4}-\d{2}-\d{2}$/.test(held)
        ? { day: new Date(`${held}T00:00:00Z`), hour: undefined }
        : undefined;
  if (!local || Number.isNaN(local.day.getTime())) return null;
  const { day, hour } = local;
  const iso = day.toISOString();
  switch (bucket) {
    case "day":
      return iso.slice(0, 10);
    case "month":
      return iso.slice(0, 7);
    case "quarter":
      return `${iso.slice(0, 4)}-Q${Math.floor(day.getUTCMonth() / 3) + 1}`;
    case "year":
      return iso.slice(0, 4);
    case "week": {
      const thursday = day.getTime() + (3 - ((day.getUTCDay() + 6) % 7)) * DAY,
        year = new Date(thursday).getUTCFullYear(),
        week = Math.floor((thursday - Date.UTC(year, 0, 1)) / (7 * DAY)) + 1;
      return `${year}-W${String(week).padStart(2, "0")}`;
    }
    case "hour_of_day":
      return hour === undefined ? null : `${String(hour).padStart(2, "0")}:00`;
    case "day_of_week":
      return WEEKDAYS[(day.getUTCDay() + 6) % 7]!;
  }
}

/**
 * The ms a period begins (Bucket::begins): a year, a quarter, an ISO week,
 * a month or a day.
 */
function begins(period: string): number {
  const [, year, quarter, week] =
    /^(\d{4})(?:-Q([1-4])|-W(\d{2}))?$/.exec(period) ?? [];
  if (!year) return Date.parse(period);
  if (quarter) return Date.UTC(+year, (+quarter - 1) * 3, 1);
  if (!week) return Date.UTC(+year, 0, 1);
  // Week 1 holds January 4th; its Monday is week 1's start.
  const jan4 = Date.UTC(+year, 0, 4),
    monday = jan4 - ((new Date(jan4).getUTCDay() + 6) % 7) * DAY;
  return monday + (+week - 1) * 7 * DAY;
}

/**
 * A prop's value at a node, as the engine groups by it (`name` its name),
 * or, by a `bucket` in its zone, its period (periodOf).
 */
const propOf = (
  m: Model,
  id: number,
  prop: string,
  periods: QueryPeriods = {},
): GroupValue => {
  const held = m.g.node(id)!.props[prop];
  if (periods.bucket) return periodOf(held, periods);
  const v = engineValue(held);
  return typeof v === "object" && v !== null ? JSON.stringify(v) : v;
};

/**
 * A group's value as the engine gives it: `{"untrusted": text}`, a
 * number's as JSON writes it, whatever gave it (a group is many entities'),
 * and null for the entities without one.
 */
const groupValue = (v: GroupValue) =>
  v === null ? null : { untrusted: typeof v === "string" ? v : String(v) };

/**
 * Groups in the engine's order, at most `limit`: by `measure` (a number, or
 * a date's text or a datetime's instant), greatest first, then by value,
 * the absent last; by a `bucket`, their periods in time order (time_order:
 * by the day each begins, a coarser one first, then as text), absent last,
 * the latest `limit` kept, then the absent if there is room; by a cyclic
 * one, in its cycle's order (cycle_order: "00:00" to "23:00", "Mon" to
 * "Sun"), absent last, the first `limit` kept (the cycle whole, as the
 * limit is at least it).
 */
function ordered<G extends { value: GroupValue }>(
  groups: G[],
  measure: (g: G) => number | string | null,
  limit: number,
  bucket?: QueryBucket,
): G[] {
  if (cycleOf(bucket) !== undefined)
    return groups
      .sort((a, b) =>
        a.value === null || b.value === null
          ? a.value === b.value
            ? 0
            : a.value === null
              ? 1
              : -1
          : (cyclePlace(String(a.value)) ?? 0) -
            (cyclePlace(String(b.value)) ?? 0),
      )
      .slice(0, limit);
  if (bucket) {
    const timed = groups.sort((a, b) => {
      if (a.value === null || b.value === null)
        return a.value === b.value ? 0 : a.value === null ? 1 : -1;
      const x = String(a.value),
        y = String(b.value);
      return (
        begins(x) - begins(y) ||
        x.length - y.length ||
        (x < y ? -1 : x > y ? 1 : 0)
      );
    });
    const periods = timed.filter((g) => g.value !== null).length;
    return timed.slice(Math.max(0, periods - limit)).slice(0, limit);
  }
  return groups
    .sort((a, b) => {
      const x = measure(a),
        y = measure(b);
      if (x !== y) return x === null ? 1 : y === null ? -1 : x < y ? 1 : -1;
      if (a.value === b.value) return 0;
      if (a.value === null) return 1;
      if (b.value === null) return -1;
      return String(a.value).localeCompare(String(b.value));
    })
    .slice(0, limit);
}

/**
 * How many distinct entities at `at` have each value of `prop` (or each
 * period of it, by `bucket`), most first (in time order).
 */
function groupCount(
  m: Model,
  paths: Paths,
  {
    at,
    prop,
    limit = 50,
    ...periods
  }: { at: number; prop: string; limit?: number } & QueryPeriods,
) {
  const { bucket } = periods;
  const counts = new Map<GroupValue, number>();
  for (const id of new Set(paths.map((p) => p.nodes[at]!))) {
    const v = propOf(m, id, prop, periods);
    counts.set(v, (counts.get(v) || 0) + 1);
  }
  const groups = ordered(
    [...counts].map(([value, count]) => ({ value, count })),
    (g) => g.count,
    limit,
    bucket,
  );
  return {
    kind: "group_count",
    groups: groups.map((g) => ({ value: groupValue(g.value), count: g.count })),
    total_groups: counts.size,
  };
}

/**
 * A function of a numeric prop (or a number computed from two, `expr`) over
 * the distinct entities at `at`, or by the groups of `group_by`'s values
 * (each entity once in each group it is in; by its `bucket`, its periods),
 * greatest first. A mean, least or greatest of no values is null; a
 * computed measure says how many entities it had no value for (`skipped`,
 * left out when none). The least or greatest of a date or datetime prop
 * (`time`, its type) is its value as the engine writes it: dates by their
 * text's byte order, as the engine compares them, datetimes by instant.
 */
function aggregateOf(
  m: Model,
  paths: Paths,
  aggregate: {
    fn: "sum" | "avg" | "min" | "max";
    at: number;
    group_by?: ({ at: number; prop: string } & QueryPeriods) | null;
    limit?: number;
  } & ({ prop: string; expr?: never } | { expr: QueryExpr; prop?: never }),
  time?: "date" | "datetime",
) {
  const { fn, at, group_by = null, limit = 50 } = aggregate;
  const of = (ids: Iterable<number>) => {
    const all = [...ids];
    if (time) {
      // How a time orders: a date by its text, a datetime by its instant.
      const held = all.flatMap((id): (string | HelixDateTime)[] => {
        const v = m.g.node(id)!.props[aggregate.prop!];
        return v instanceof HelixDateTime ||
          (time === "date" && typeof v === "string")
          ? [v]
          : [];
      });
      const key = (v: string | HelixDateTime) =>
        v instanceof HelixDateTime ? v.ms : v;
      const extreme = held.reduce<string | HelixDateTime | undefined>(
        (best, v) =>
          best === undefined ||
          (fn === "max" ? key(v) > key(best) : key(v) < key(best))
            ? v
            : best,
        undefined,
      );
      return {
        aggregate:
          extreme === undefined ? null : (engineValue(extreme) as string),
        rank: extreme === undefined ? null : key(extreme),
        values: held.length,
      };
    }
    const values = all.flatMap((id) => {
      const props = m.g.node(id)!.props;
      const v = aggregate.expr
        ? exprValue(props, aggregate.expr)
        : props[aggregate.prop];
      return typeof v === "number" && Number.isFinite(v) ? [v] : [];
    });
    const skipped = aggregate.expr ? all.length - values.length : 0;
    const sum = values.reduce((a, b) => a + b, 0);
    const value = !values.length
      ? fn === "sum"
        ? 0
        : null
      : fn === "sum"
        ? sum
        : fn === "avg"
          ? sum / values.length
          : fn === "min"
            ? Math.min(...values)
            : Math.max(...values);
    return {
      aggregate: value,
      rank: value,
      values: values.length,
      ...(skipped ? { skipped } : {}),
    };
  };
  if (!group_by) {
    const {
      aggregate: value,
      rank: _,
      ...counted
    } = of(new Set(paths.map((p) => p.nodes[at]!)));
    return { kind: "aggregate", value, ...counted };
  }
  const members = new Map<GroupValue, Set<number>>();
  for (const p of paths) {
    const v = propOf(m, p.nodes[group_by.at]!, group_by.prop, group_by);
    members.set(v, (members.get(v) || new Set()).add(p.nodes[at]!));
  }
  const groups = ordered(
    [...members].map(([value, ids]) => ({ value, ...of(ids) })),
    (g) => g.rank,
    limit,
    group_by.bucket,
  );
  return {
    kind: "grouped_aggregate",
    groups: groups.map((g) => ({
      value: groupValue(g.value),
      aggregate: g.aggregate,
      values: g.values,
      ...("skipped" in g && g.skipped ? { skipped: g.skipped } : {}),
    })),
    total_groups: members.size,
  };
}

/**
 * Reads `readsJson` as the engine's reads, or a message for
 * INVALID_ARGUMENT: the engine refuses a request whose reads don't fit its
 * schema before it reads anything.
 */
export function readsOf(readsJson: unknown): Read[] | string {
  let reads: unknown;
  try {
    reads = JSON.parse(String(readsJson ?? ""));
  } catch {
    return "readsJson isn't JSON";
  }
  if (!Array.isArray(reads) || !reads.length)
    return "readsJson must be a list of reads";
  if (reads.length > MAX_READS) return `at most ${MAX_READS} reads at once`;
  for (const [i, r] of reads.entries()) {
    const problems = contractErrors("read_request#/$defs/ReadItem", r);
    if (problems.length) return `read ${i}: ${problems[0]}`;
  }
  return reads as Read[];
}
