import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import {
  FOUNDRY_EDGES as E,
  FOUNDRY_NODES as N,
  FOUNDRY_LOAD,
} from "../../src/shared/foundry-labels";
import type { OntologyQuery } from "../../src/shared/wfe";
import { documentSet } from "../routes/documents";
import {
  answer,
  evaluate,
  lookupOf,
  refOf,
  type Answer,
  type Model,
} from "./rules";
import { LoadGraph, MockGraph, type MockNode } from "./store";
import { admit, narrows, type View } from "./view";
import type { Program } from "./rules";

// The reads of contract 4.36.0 beyond a query: `impact` (what taking some
// stored facts and values away changes, computed on a copy of the load with
// them gone), `admit` (whether the reader would get a reader of everything's
// answer to each read, from the grant model alone), `sections` (a search of
// the documents' sections, or the same sections again by span) and
// `measures` (the planned catalogue, served from the engine's own plan of
// each version, backend/findings/testdata/mock/measures.json).

export const MAX_REMOVALS = 20,
  MAX_WATCHED = 20,
  MAX_ADMITTED = 500,
  MAX_SECTIONS_SCOPE = 20;

type Rec = Record<string, any>;
const bad = (message: string, pointer?: string): Answer => ({
  error: { code: "invalid", message, ...(pointer ? { pointer } : {}) },
});

// ---------------------------------------------------------------- admit

type Verdict =
  | { verdict: "whole" }
  | { verdict: "narrowed"; why: Rec }
  | { verdict: "refused"; why: Rec };
const WHOLE: Verdict = { verdict: "whole" };
const unseen = (name: string): Verdict => ({
  verdict: "refused",
  why: { reason: "unseen", name },
});
const narrowed = (item: string): Verdict => ({
  verdict: "narrowed",
  why: { cause: "partial", item },
});
const RANK = { whole: 0, narrowed: 1, refused: 2 };
/** The worse of two verdicts: refused over narrowed over whole, the first of equals. */
const worst = (a: Verdict, b: Verdict) =>
  RANK[b.verdict] > RANK[a.verdict] ? b : a;
const key = (type: string, prop: string) => `${type}\u001f${prop}`;

/** The types a lookup may name: its own, or any the version has. */
const typesOf = (p: Program, lookup: unknown): string[] => {
  const t = (lookup as { type?: unknown } | null)?.type;
  return typeof t === "string" ? [t] : [...p.types];
};

/** The properties a query names, with the position's type. */
function namedProps(q: Rec, types: string[]): [string, string][] {
  const out: [string, string][] = [];
  const at = (i: number, prop: unknown) => {
    if (typeof prop === "string" && prop !== "name" && types[i])
      out.push([types[i]!, prop]);
  };
  const expr = (i: number, e: Rec | undefined) => {
    if (!e) return;
    for (const p of (e.days_between ?? e.diff ?? e.ratio ?? []) as string[])
      at(i, p);
  };
  for (const c of q.start.where ?? []) at(0, c.prop);
  (q.steps ?? []).forEach((s: Rec, i: number) => {
    for (const c of s.where ?? []) at(i + 1, c.prop);
  });
  const r = q.return;
  if (r.rows) {
    for (const c of r.rows.columns) {
      at(c.at, c.prop);
      expr(c.at, c.expr);
    }
    if (r.rows.order_by) {
      at(r.rows.order_by.at, r.rows.order_by.prop);
      expr(r.rows.order_by.at, r.rows.order_by.expr);
    }
  } else if (r.group_count) at(r.group_count.at, r.group_count.prop);
  else if (r.aggregate) {
    at(r.aggregate.at, r.aggregate.prop);
    expr(r.aggregate.at, r.aggregate.expr);
    if (r.aggregate.group_by)
      at(r.aggregate.group_by.at, r.aggregate.group_by.prop);
  }
  return out;
}

/** Whether the program has the predicate `kind:name` (`violation:` of a constraint). */
const hasPred = (p: Program, text: string) => {
  const [kind, ...rest] = text.split(":");
  const name = rest.join(":");
  if (kind === "link" || kind === "relation") return p.binary.has(text);
  if (kind === "derived") return p.rules.some((r) => r.head.pred === text);
  if (kind === "violation") return p.constraints.some((c) => c.name === name);
  return false;
};

function predVerdict(
  p: Program,
  v: View | undefined,
  text: string,
  explain: boolean,
): Verdict {
  if (!hasPred(p, text)) return unseen(text);
  if (!v) return WHOLE;
  const [kind, ...rest] = text.split(":");
  const name = rest.join(":");
  switch (kind) {
    case "link": {
      const reach = v.links.get(name);
      if (!reach) return unseen(name);
      if (reach === "partial")
        return explain
          ? {
              verdict: "refused",
              why: {
                reason: "partly",
                pointer: "/pred",
                message: `\`${name}\` is only partly in the sources you can read`,
              },
            }
          : narrowed(name);
      const ends = p.ends.get(name) ?? [];
      return !explain && ends.some((t) => v.types.get(t) === "partial")
        ? narrowed(name)
        : WHOLE;
    }
    case "relation":
      return v.kept.relations.has(name) ? WHOLE : unseen(text);
    case "derived":
      return v.kept.derived.has(name) ? WHOLE : unseen(text);
    default:
      return v.kept.constraints.has(name) ? WHOLE : unseen(text);
  }
}

function propVerdict(
  p: Program,
  v: View | undefined,
  type: string,
  prop: string,
): Verdict {
  if (!p.props.get(type)?.has(prop) && prop !== "name")
    return unseen(`${type}.${prop}`);
  if (!v || prop === "name") return WHOLE;
  if (v.withheld.has(key(type, prop)))
    return { verdict: "refused", why: { reason: "withheld", type, prop } };
  const reach = v.props.get(key(type, prop));
  return !reach
    ? unseen(`${type}.${prop}`)
    : reach === "full"
      ? WHOLE
      : narrowed(`${type}.${prop}`);
}

function entityVerdict(
  p: Program,
  v: View | undefined,
  lookup: unknown,
): Verdict {
  let out = WHOLE;
  for (const t of typesOf(p, lookup)) {
    if (!p.types.has(t)) return unseen(t);
    out = worst(
      out,
      v ? (v.types.get(t) ? narrowed("entity") : unseen(t)) : WHOLE,
    );
  }
  return out;
}

function queryVerdict(p: Program, v: View | undefined, q: Rec): Verdict {
  const types = [
    q.start.type,
    ...(q.steps ?? []).map((s: Rec) => s.to),
  ] as string[];
  for (const t of types) if (!p.types.has(t)) return unseen(t);
  for (const s of q.steps ?? [])
    if (
      !hasPred(p, `link:${s.via}`) &&
      !hasPred(p, `relation:${s.via}`) &&
      !hasPred(p, `derived:${s.via}`)
    )
      return unseen(s.via);
  const named = namedProps(q, types);
  for (const [t, prop] of named)
    if (!p.props.get(t)?.has(prop)) return unseen(`${t}.${prop}`);
  if (!v) return WHOLE;
  for (const t of types) if (!v.types.has(t)) return unseen(t);
  for (const s of q.steps ?? [])
    if (
      !v.links.has(s.via) &&
      !v.kept.relations.has(s.via) &&
      !v.kept.derived.has(s.via)
    )
      return unseen(s.via);
  for (const [t, p] of named) {
    if (v.withheld.has(key(t, p)))
      return {
        verdict: "refused",
        why: { reason: "withheld", type: t, prop: p },
      };
    if (!v.props.has(key(t, p))) return unseen(`${t}.${p}`);
  }
  for (const f of q.filters ?? []) {
    const flag = f.holds ?? f.not_holds,
      c = f.violates;
    if (flag !== undefined && !v.kept.derived.has(flag))
      return unseen(`derived:${flag}`);
    if (c !== undefined && !v.kept.constraints.has(c))
      return unseen(`violation:${c}`);
  }
  const refusal = admit(v, q as OntologyQuery);
  if (refusal)
    return {
      verdict: "refused",
      why: {
        reason: "partly",
        pointer: refusal.pointer,
        message: refusal.message,
      },
    };
  return narrows(v, q as OntologyQuery) ? narrowed("query") : WHOLE;
}

const docsVerdict = (v: View | undefined): Verdict =>
  !v || v.documents === "all"
    ? WHOLE
    : v.documents.only.length === 0
      ? unseen("documents")
      : { verdict: "narrowed", why: { cause: "documents" } };

function impactVerdict(p: Program, v: View | undefined, r: Rec): Verdict {
  let out = WHOLE;
  for (const f of r.change.remove ?? [])
    out = worst(out, predVerdict(p, v, `link:${f.link}`, false));
  for (const u of r.change.unset ?? [])
    for (const t of typesOf(p, u.entity))
      out = worst(out, propVerdict(p, v, t, u.prop));
  if (r.watch === "constraints")
    return v?.kept.constraintsDropped
      ? worst(out, narrowed("constraints"))
      : out;
  for (const watched of r.watch.preds ?? [])
    out = worst(out, predVerdict(p, v, watched, false));
  return out;
}

/** One read's verdict for the reader, with no read of the load. */
export function verdictOf(
  p: Program,
  view: View | undefined,
  item: Rec,
): Verdict {
  const v = view && !view.whole ? view : undefined;
  const kind = Object.keys(item)[0]!;
  const r = item[kind] as Rec;
  switch (kind) {
    case "view":
    case "measures":
      return v ? narrowed("version") : WHOLE;
    case "query":
      return queryVerdict(p, v, r);
    case "entity":
      return entityVerdict(p, v, r);
    case "pattern":
      return predVerdict(p, v, r.pred, false);
    case "explain":
      return predVerdict(p, v, r.pred, true);
    case "violations": {
      const page = r.constraint
        ? predVerdict(p, v, `violation:${r.constraint}`, false)
        : v
          ? narrowed("version")
          : WHOLE;
      return r.entity ? worst(page, entityVerdict(p, v, r.entity)) : page;
    }
    case "evidence":
      if (r.fact) return predVerdict(p, v, `link:${r.fact.link}`, false);
      if (r.prop == null) return entityVerdict(p, v, r.entity);
      return typesOf(p, r.entity).reduce(
        (all, t) =>
          worst(all, p.types.has(t) ? propVerdict(p, v, t, r.prop) : unseen(t)),
        WHOLE as Verdict,
      );
    case "sections": {
      const docs = docsVerdict(v);
      return r.scope?.entities
        ? (r.scope.entities as unknown[]).reduce(
            (all: Verdict, e) => worst(all, entityVerdict(p, v, e)),
            docs,
          )
        : docs;
    }
    case "impact":
      return impactVerdict(p, v, r);
  }
  return unseen(kind);
}

function admitRead(p: Program, view: View | undefined, r: Rec): Answer {
  const items = (r.items ?? []) as Rec[];
  if (items.length < 1 || items.length > MAX_ADMITTED)
    return bad(`${items.length} reads to admit, not 1 to ${MAX_ADMITTED}`);
  if (items.some((i) => "admit" in i))
    return bad("an admit read holds no admit read");
  return {
    ok: { kind: "admit", verdicts: items.map((i) => verdictOf(p, view, i)) },
  };
}

// ---------------------------------------------------------------- impact

type Violation = { constraint: string; severity: string; entities: Rec[] };

/** The load and its rules' model with some stored facts and values gone. */
function without(
  m: Model,
  removed: { link: string; from: number; to: number }[],
  unset: { node: number; prop: string }[],
): Model {
  const copy = new LoadGraph(new MockGraph(), m.g.load);
  const ids = new Map<number, number>();
  for (const n of m.g.nodes()) {
    const props = { ...n.props };
    for (const u of unset) if (u.node === n.id) delete props[u.prop];
    ids.set(n.id, copy.addNode(n.label, props));
  }
  for (const e of m.g.graph.edges.values())
    if (
      e.props[FOUNDRY_LOAD] === m.g.load &&
      ids.has(e.from) &&
      ids.has(e.to) &&
      !removed.some(
        (r) => r.link === e.label && r.from === e.from && r.to === e.to,
      )
    )
      copy.addEdge(e.label, ids.get(e.from)!, ids.get(e.to)!, { ...e.props });
  return evaluate(copy, m.program);
}

const violationsOf = (m: Model): Violation[] =>
  m.violations.map((v) => ({
    constraint: v.constraint,
    severity: v.severity,
    entities: v.args.map((a) => refOf(m.g.node(a)!)),
  }));
const sameBreach = (a: Violation, b: Violation) =>
  a.constraint === b.constraint &&
  JSON.stringify(a.entities) === JSON.stringify(b.entities);
const factsOf = (m: Model, preds: Set<string>) =>
  [...m.facts.values()]
    .filter((f) => preds.has(f.pred))
    .map((f) => ({
      pred: f.pred,
      args: f.args.map((a) => refOf(m.g.node(a)!)),
    }));
const sameFact = (a: Rec, b: Rec) =>
  a.pred === b.pred && JSON.stringify(a.args) === JSON.stringify(b.args);

function impactRead(
  m: Model,
  full: Program,
  view: View | undefined,
  r: Rec,
): Answer {
  const remove = (r.change?.remove ?? []) as Rec[],
    unset = (r.change?.unset ?? []) as Rec[];
  const n = remove.length + unset.length;
  if (n === 0) return bad("the change takes nothing away");
  if (n > MAX_REMOVALS)
    return bad(
      `${n} removals, more than the ${MAX_REMOVALS} one impact read takes`,
    );
  const found = (ref: unknown): MockNode | Answer => {
    const nodes = lookupOf(m, ref);
    return nodes.length === 1
      ? nodes[0]!
      : nodes.length
        ? bad(`${JSON.stringify(ref)} names more than one entity`)
        : {
            error: {
              code: "unknown_entity",
              message: `the load holds no ${JSON.stringify(ref)}`,
            },
          };
  };
  const removed: { link: string; from: number; to: number }[] = [];
  for (const f of remove) {
    const ends = full.ends.get(f.link);
    if (!ends) return bad(`\`${f.link}\` is not a link`);
    const s = found(f.subject),
      o = found(f.object);
    if (!("label" in s)) return s;
    if (!("label" in o)) return o;
    if (s.label !== ends[0] || o.label !== ends[1])
      return bad(
        `\`${f.link}\` goes from ${ends[0]} to ${ends[1]}, not ${s.label} to ${o.label}`,
      );
    const fact = m.facts.get(`link:${f.link}\u001f${s.id}\u001f${o.id}`);
    if (!fact?.stated)
      return bad(
        `the load holds no stated ${f.link} of ${s.label}:${refOf(s).id} to ${o.label}:${refOf(o).id}`,
      );
    removed.push({ link: f.link, from: s.id, to: o.id });
  }
  const unsets: { node: number; prop: string }[] = [];
  for (const u of unset) {
    const e = found(u.entity);
    if (!("label" in e)) return e;
    if (!full.props.get(e.label)?.has(u.prop))
      return bad(`\`${e.label}\` has no prop \`${u.prop}\``);
    unsets.push({ node: e.id, prop: u.prop });
  }
  const watch = r.watch as "constraints" | { preds: string[] };
  const preds = new Set<string>();
  if (watch !== "constraints") {
    const list = watch.preds ?? [];
    if (list.length < 1 || list.length > MAX_WATCHED)
      return bad(`${list.length} watched predicates, not 1 to ${MAX_WATCHED}`);
    for (const p of list) {
      if (!hasPred(full, p))
        return bad(
          `\`${p}\` is not a link, relation, rule-defined predicate or constraint`,
        );
      preds.add(p);
    }
  }
  if (view && !view.whole && impactVerdict(full, view, r).verdict !== "whole")
    return {
      error: {
        code: "not_visible",
        message:
          "an impact is only for what is wholly in the sources you can read",
      },
    };
  const after = without(m, removed, unsets);
  const [before, now] = [violationsOf(m), violationsOf(after)];
  const lacking = (xs: Violation[], ys: Violation[]) =>
    xs.filter((x) => !ys.some((y) => sameBreach(x, y)));
  const [b, a] = [factsOf(m, preds), factsOf(after, preds)];
  return {
    ok: {
      kind: "impact",
      opened: watch === "constraints" ? lacking(now, before) : [],
      resolved: watch === "constraints" ? lacking(before, now) : [],
      gained: a.filter((f) => !b.some((g) => sameFact(f, g))),
      lost: b.filter((f) => !a.some((g) => sameFact(f, g))),
    },
  };
}

// ---------------------------------------------------------------- sections

type Section = { doc: string; ordinal: number; text: string };

function sectionsOf(m: Model): Section[] {
  return [...m.g.nodes()]
    .filter((n) => n.label === N.Section)
    .map((n) => ({
      doc: String(n.props.doc_id),
      ordinal: Number(n.props.ordinal),
      text: String(n.props.text ?? ""),
    }))
    .sort((a, b) => a.doc.localeCompare(b.doc) || a.ordinal - b.ordinal);
}
const bytes = (s: string) => Buffer.byteLength(s);
/** A byte offset of a UTF-16 index. */
const byteAt = (s: string, i: number) => bytes(s.slice(0, i));

function words(text: string): string | undefined {
  const w = text.trim().split(/\s+/).filter(Boolean);
  if (!w.length) return "the text has no word to search for";
  if (w.length > 32 || bytes(text) > 256) return "at most 32 words, 256 bytes";
  return undefined;
}

function sectionsRead(m: Model, view: View | undefined, r: Rec): Answer {
  if (view && !view.whole && docsVerdict(view).verdict === "refused")
    return {
      error: {
        code: "not_visible",
        message: "the sources you can read hold no documents",
      },
    };
  const all = sectionsOf(m);
  const held = (doc: string) => !view || view.whole || view.holdsDocument(doc);
  if (Array.isArray(r.spans)) {
    const spans = r.spans as Rec[];
    if (spans.length < 1 || spans.length > MAX_SECTIONS_SCOPE)
      return bad(`${spans.length} spans, not 1 to ${MAX_SECTIONS_SCOPE}`);
    const bad_ = spans.find((s) => s.start > s.end);
    if (bad_)
      return bad(
        `a span of ${bad_.document} section ${bad_.section} starts at ${bad_.start}, after its end ${bad_.end}`,
      );
    return {
      ok: {
        kind: "spans",
        spans: spans.map((s) => {
          const sec = all.find(
            (x) => x.doc === s.document && x.ordinal === s.section,
          );
          const buf = sec && held(sec.doc) ? Buffer.from(sec.text) : undefined;
          return {
            document: s.document,
            section: s.section,
            start: s.start,
            end: s.end,
            text:
              buf && s.end <= buf.length
                ? buf.subarray(s.start, s.end).toString()
                : null,
          };
        }),
      },
    };
  }
  const texts = [r.text, ...(r.or ?? [])] as string[];
  if ((r.or ?? []).length >= 10)
    return bad(`${r.or.length} texts in \`or\`, at most 9`);
  for (const t of texts) {
    const e = words(String(t));
    if (e) return bad(`text: ${e}`);
  }
  const limit = r.limit ?? 10;
  if (limit < 1 || limit > 10) return bad("limit must be 1 to 10");
  const scope = r.scope as Rec;
  let docs: (d: string) => boolean;
  if (scope.entities) {
    const list = scope.entities as unknown[];
    if (list.length < 1 || list.length > MAX_SECTIONS_SCOPE)
      return bad(`${list.length} entities, not 1 to ${MAX_SECTIONS_SCOPE}`);
    const nodes: MockNode[] = [];
    for (const e of list) {
      const found = lookupOf(m, e);
      if (found.length !== 1)
        return {
          error: {
            code: "unknown_entity",
            message: `the load holds no ${JSON.stringify(e)}`,
          },
        };
      nodes.push(found[0]!);
    }
    const named = new Set<string>();
    for (const n of m.g.nodes())
      if (
        n.label === N.Mention &&
        (m.g.graph.outgoing.get(n.id) || []).some((k) => {
          const edge = m.g.graph.edges.get(k)!;
          return (
            edge.label === E.MENTION_OF && nodes.some((x) => x.id === edge.to)
          );
        })
      )
        named.add(String(n.props.doc_id));
    docs = (d) => named.has(d);
  } else if (scope.set) docs = (d) => documentSet(d).setId === scope.set;
  else {
    const list = scope.documents as string[];
    if (list.length < 1 || list.length > MAX_SECTIONS_SCOPE)
      return bad(`${list.length} documents, not 1 to ${MAX_SECTIONS_SCOPE}`);
    docs = (d) => list.includes(d);
  }
  const norm = (s: string) => s.toLowerCase().replace(/\s+/g, " ");
  const wanted = texts.map((t) => norm(t.trim()));
  const from = r.from as
    | { document: string; section: number }
    | null
    | undefined;
  const hits: Rec[] = [];
  const readDocs = new Set<string>();
  let readSections = 0,
    readBytes = 0,
    more: Section | undefined;
  for (const sec of all) {
    if (!docs(sec.doc) || !held(sec.doc)) continue;
    if (
      from &&
      (sec.doc < from.document ||
        (sec.doc === from.document && sec.ordinal < from.section))
    )
      continue;
    const text = norm(sec.text);
    const has = wanted.flatMap((w, i) => (text.includes(w) ? [i] : []));
    if (!has.length) {
      readDocs.add(sec.doc);
      readSections += 1;
      readBytes += bytes(sec.text);
      continue;
    }
    if (hits.length === limit) {
      more = sec;
      break;
    }
    readDocs.add(sec.doc);
    readSections += 1;
    readBytes += bytes(sec.text);
    const lower = sec.text.toLowerCase();
    const at = lower.indexOf(wanted[has[0]!]!.split(" ")[0]!);
    const first = Math.max(0, at < 0 ? 0 : at - 40),
      last = Math.min(
        sec.text.length,
        (at < 0 ? 0 : at) + wanted[has[0]!]!.length + 40,
      );
    hits.push({
      document: sec.doc,
      section: sec.ordinal,
      start: byteAt(sec.text, first),
      end: byteAt(sec.text, last),
      text: sec.text.slice(first, last),
      count: has.reduce((n, i) => n + (text.split(wanted[i]!).length - 1), 0),
      has,
    });
  }
  return {
    ok: {
      kind: "sections",
      hits,
      read: {
        documents: readDocs.size,
        sections: readSections,
        too_long: 0,
        bytes: readBytes,
      },
      ...(more
        ? {
            stopped: {
              why: "matches",
              next: { document: more.doc, section: more.ordinal },
            },
          }
        : {}),
    },
  };
}

// ---------------------------------------------------------------- measures

type Plans = { bundle_sha256: string; days: Record<string, Rec> };
let plans: Plans | undefined;
const PLANS = new URL(
  "../../backend/findings/testdata/mock/measures.json",
  import.meta.url,
);

/**
 * The planned catalogue of a version, from the engine's own plan of the
 * contracts bundle (the generated golden): the base day's, or the next run's
 * when `shifted`; all of it, or the measures a request's `keys` name, the
 * rest in `refused`. A reader of part of the load is refused.
 */
function measuresRead(
  view: View | undefined,
  version: { ontologyToml: string; mappingsToml: string; shifted: boolean },
  r: Rec,
): Answer {
  if (view && !view.whole)
    return {
      error: {
        code: "not_visible",
        message: "a catalogue of measures is for a reader of the whole load",
      },
    };
  plans ??= JSON.parse(readFileSync(PLANS, "utf8")) as Plans;
  const sha = createHash("sha256")
    .update(`${version.ontologyToml}\0${version.mappingsToml}`)
    .digest("hex");
  const days = Object.keys(plans.days).sort();
  const plan =
    sha === plans.bundle_sha256
      ? plans.days[days[version.shifted ? days.length - 1 : 0]!]
      : undefined;
  if (!plan) return bad("the mock holds no plan of this version's measures");
  const keys = r.keys as string[] | null | undefined;
  if (!keys) return { ok: { kind: "measures", ...structuredClone(plan) } };
  if (keys.length < 1 || keys.length > 1000)
    return bad(`${keys.length} keys, not 1 to 1000`);
  const all = (plan.measures ?? []) as Rec[];
  return {
    ok: {
      kind: "measures",
      measures: all.filter((x) => keys.includes(x.measure_key)),
      preds: [],
      fills: {},
      ends: {},
      left_out: 0,
      refused: keys
        .filter((k) => !all.some((x) => x.measure_key === k))
        .map((k) => ({
          measure_key: k,
          error: `\`${k}\` is not a measure of this version`,
        })),
    },
  };
}

// ---------------------------------------------------------------- dispatch

/**
 * A read's answer: the contract 4.36.0 reads here, every other as rules.ts
 * answers it. `versionId` names the plan `measures` is served from.
 */
export function answerRead(
  m: Model,
  read: unknown,
  opts: {
    errors?: Record<string, "budget" | "hub" | "invalid">;
    view?: View;
    // The version read, for the plan `measures` answers from.
    version?: { ontologyToml: string; mappingsToml: string; shifted: boolean };
    // The whole version's program: what names a read of a partial reader may use.
    full?: Program;
  } = {},
): Answer {
  const item = read as Rec;
  const full = opts.full ?? m.program;
  if ("impact" in item) return impactRead(m, full, opts.view, item.impact);
  if ("admit" in item) return admitRead(full, opts.view, item.admit);
  if ("sections" in item) return sectionsRead(m, opts.view, item.sections);
  if ("measures" in item)
    return measuresRead(
      opts.view,
      opts.version ?? { ontologyToml: "", mappingsToml: "", shifted: false },
      item.measures,
    );
  return answer(m, read as never, opts);
}
