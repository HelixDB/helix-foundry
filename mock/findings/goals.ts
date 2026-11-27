import { now } from "../http";
import { onReset } from "../state";
import type { Segment as WireSegment } from "./types";
import { goldenOf } from "./store";
import type {
  Goal,
  HuntCriterionCount,
  HuntSample,
  HuntVariant,
  HuntWords,
} from "./types";

// Goals and hunts as findings.Criteria reads them (backend/findings/criteria.go),
// kept per ontology in memory. The seed goals come from the golden.

export const MAX_GOAL_TEXT = 1000;
export const GOALS_ACTIVE = 10;
export const HUNTS_ACTIVE = 3;
const NAME = /^[a-z0-9_]{1,32}$/;

export type StoredGoal = Goal & {
  // Variants the hunter proposed that people decided, by variant.
  decided: Map<string, "confirmed" | "dismissed">;
  // When Hunt now was last asked, for the day's limit.
  huntedAt?: number;
};

const goals = new Map<string, StoredGoal[]>();
onReset(() => goals.clear());

/** The ontology's goals, the seed's for the seeded ontology on first use. */
export function goalsOf(ontologyId: string, seeded: boolean): StoredGoal[] {
  let all = goals.get(ontologyId);
  if (!all) {
    all = seeded
      ? goldenOf().goals.map((g) => ({
          ...structuredClone(g),
          ontologyId,
          decided: new Map(),
        }))
      : [];
    goals.set(ontologyId, all);
  }
  return all;
}

/** Variants of a hunt still waiting on its owner. */
export function pendingVariants(g: StoredGoal): HuntVariant[] {
  if (!g.hunt) return [];
  return (goldenOf().variants[g.id] ?? []).filter(
    (v) => v.baseRev === g.hunt!.rev && !g.decided.has(v.variant),
  );
}

type Criterion = { name: string; any: unknown[]; date?: number };
export type Criteria = {
  subject: string;
  identity?: string;
  match: Criterion[];
  alternatives: {
    name: string;
    anchor: Record<string, Criterion>;
    absent?: Criterion[];
    success?: Criterion;
  }[];
  rank?: { criterion: string; col: number; scale: string };
};

/**
 * Criteria JSON as findings.ParseCriteria reads it: closed, in bounds. Returns
 * the criteria, or the words the backend refuses it in.
 */
export function parseCriteria(raw: string): Criteria | string {
  let c: Criteria;
  try {
    c = JSON.parse(raw) as Criteria;
  } catch (e) {
    return `criteria: ${(e as Error).message}`;
  }
  const bad = (m: string) => `criteria: ${m}`;
  if (!c || typeof c !== "object" || Array.isArray(c))
    return bad("json: cannot unmarshal into a criteria object");
  for (const k of Object.keys(c))
    if (!["subject", "identity", "match", "alternatives", "rank"].includes(k))
      return bad(`json: unknown field "${k}"`);
  const crit = (x: Criterion, dated: boolean): string | undefined => {
    if (!x || typeof x !== "object" || !Array.isArray(x.any))
      return `criterion ${JSON.stringify(x?.name)}: its queries are a list`;
    for (const k of Object.keys(x))
      if (!["name", "any", "date"].includes(k))
        return `json: unknown field "${k}"`;
    if (dated !== (x.date !== undefined))
      return `criterion "${x.name}": a date column ${dated ? "is required" : "is not allowed"}`;
    return undefined;
  };
  const all: Criterion[] = [];
  for (const m of c.match ?? []) {
    const e = crit(m, false);
    if (e) return bad(e);
    all.push(m);
  }
  for (const a of c.alternatives ?? []) {
    const anchors = Object.entries(a.anchor ?? {});
    if (anchors.length !== 1)
      return bad(
        `alternative "${a.name}": an anchor is exactly one of decided and known`,
      );
    const [kind, ac] = anchors[0]!;
    if (kind !== "decided" && kind !== "known")
      return bad(
        `alternative "${a.name}": anchor "${kind}" is not decided or known`,
      );
    for (const [x, dated] of [
      [ac, true],
      ...(a.absent ?? []).map((b) => [b, false] as const),
      ...(a.success ? [[a.success, true] as const] : []),
    ] as [Criterion, boolean][]) {
      const e = crit(x, dated);
      if (e) return bad(e);
      all.push(x);
    }
    if ((a.absent ?? []).length > 2)
      return `criteria need at most 2 absences, not ${a.absent!.length}`;
    if (!NAME.test(a.name ?? ""))
      return `alternative name ${JSON.stringify(a.name)} is not [a-z0-9_]{1,32}`;
  }
  if (!c.subject) return "criteria need a subject type";
  if ((c.match ?? []).length < 1 || c.match.length > 6)
    return `criteria need 1 to 6 match criteria, not ${(c.match ?? []).length}`;
  if ((c.alternatives ?? []).length < 1 || c.alternatives.length > 3)
    return `criteria need 1 to 3 alternatives, not ${(c.alternatives ?? []).length}`;
  const names = new Set<string>();
  for (const x of all) {
    if (!NAME.test(x.name ?? ""))
      return `criterion name ${JSON.stringify(x.name)} is not [a-z0-9_]{1,32}`;
    if (names.has(x.name)) return `criterion name "${x.name}" is used twice`;
    if (x.any.length < 1 || x.any.length > 4)
      return `criterion "${x.name}" has 1 to 4 queries, not ${x.any.length}`;
    names.add(x.name);
  }
  if (c.rank && !names.has(c.rank.criterion))
    return `rank names "${c.rank.criterion}", which is no criterion`;
  return c;
}

type Role = "match" | "anchor" | "absent" | "success";
/** Every criterion with its role, in the order words give them. */
export function roles(c: Criteria): { role: Role; c: Criterion }[] {
  return [
    ...c.match.map((m) => ({ role: "match" as const, c: m })),
    ...c.alternatives.flatMap((a) => [
      { role: "anchor" as const, c: Object.values(a.anchor)[0]! },
      ...(a.absent ?? []).map((x) => ({ role: "absent" as const, c: x })),
      ...(a.success ? [{ role: "success" as const, c: a.success }] : []),
    ]),
  ];
}

const OP_WORDS: Record<string, string> = {
  "=": "is",
  "!=": "is not",
  "<": "is below",
  "<=": "is at most",
  ">": "is above",
  ">=": "is at least",
  contains: "contains",
  starts_with: "starts with",
  is_null: "is empty",
  not_null: "is set",
};

/** A condition's value in words: `today-30d` is "30 days ago". */
export function valueWords(v: unknown): string {
  if (typeof v === "string") {
    const m = /^today([+-])(\d+)d$/.exec(v);
    if (v === "today") return "today";
    if (m) return m[1] === "-" ? `${m[2]} days ago` : `in ${m[2]} days`;
    return v;
  }
  return String(JSON.stringify(v) ?? "").replace(/^"|"$/g, "");
}

type Cond = { prop: string; op: string; value?: unknown };
type TypedQuery = {
  start: { type: string; where?: Cond[] };
  steps?: { via: string; to: string; where?: Cond[] }[];
};

/** A typed query in words: values as chips without evidence ("Deal whose status is Passed"). */
export function queryWords(q: TypedQuery): WireSegment[] {
  const out: WireSegment[] = [];
  const text = (s: string) => out.push({ text: s });
  const chip = (display: string) =>
    out.push({ value: { display, slot: "", evidence: "", pointer: "" } });
  const conds = (where: Cond[] = []) =>
    where.forEach((w, i) => {
      text(i === 0 ? " whose " : " and ");
      chip(w.prop);
      text(` ${OP_WORDS[w.op] ?? w.op}`);
      if (w.op !== "is_null" && w.op !== "not_null") {
        text(" ");
        chip(valueWords(w.value));
      }
    });
  text(q.start.type);
  conds(q.start.where);
  for (const st of q.steps ?? []) {
    text(`, ${st.via} `);
    text(st.to);
    conds(st.where);
  }
  return out;
}

/** Each criterion in words, its alternatives joined by "or". */
export function huntWords(c: Criteria): HuntWords[] {
  return roles(c).map(({ role, c: x }) => ({
    name: x.name,
    role,
    segments: x.any.flatMap((q, i) => [
      ...(i ? [{ text: " or " }] : []),
      ...queryWords(q as TypedQuery),
    ]),
  }));
}

/** The text of words, for tests and messages. */
export const plain = (segs: WireSegment[]) =>
  segs.map((s) => ("text" in s ? s.text : s.value.display)).join("");

export type Counted = HuntCriterionCount;
export const sample = (type: string, id: string, name: string): HuntSample => ({
  type,
  id,
  name,
});

export function newGoal(
  ontologyId: string,
  id: string,
  text: string,
  userId: string,
): StoredGoal {
  const at = now();
  return {
    id,
    ontologyId,
    text,
    createdByUserId: userId,
    createdAt: at,
    updatedAt: at,
    decided: new Map(),
  };
}
