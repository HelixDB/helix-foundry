import { validCondition, type PropKind } from "./hunt-builder";
import type { Condition } from "./hunt-criteria";
import type { FoundryGoalDirectionName } from "../../../shared/wfe";
import type { Goal, GoalDirection } from "./model";

// Goals (goals.tsx): who may author them, their limits, the text prefills
// and the metric builder. Pure.

export const GOAL_LIMITS = Object.freeze({ active: 10, hunts: 3, text: 1000 });

/** Owners and admins write goals; a member or a grantee reads them. */
export const canAuthorGoals = (role: string, grantee: boolean) =>
  !grantee && (role === "owner" || role === "admin");

/**
 * How full an ontology's goals are: active goals of at most 10, hunts among
 * them. The workspace's 3 hunts count over every ontology, which only the
 * backend sees: it refuses a fourth.
 *
 * @example
 * goalLimits([{ archived: false, kind: "hunt" }]).canAdd; // true
 */
export function goalLimits(goals: readonly Pick<Goal, "archived" | "kind">[]) {
  const active = goals.filter((g) => !g.archived);
  return {
    active: active.length,
    hunts: active.filter((g) => g.kind === "hunt").length,
    canAdd: active.length < GOAL_LIMITS.active,
  };
}

/** Goal text as the backend takes it: 1 to 1,000 characters, trimmed. */
export function goalText(
  input: string,
): { ok: true; text: string } | { ok: false; error: string } {
  const text = input.trim();
  if (text === "")
    return { ok: false, error: "Say what you want to understand or find." };
  if (text.length > GOAL_LIMITS.text)
    return {
      ok: false,
      error: `Goals are at most ${GOAL_LIMITS.text} characters.`,
    };
  return { ok: true, text };
}

export type Prefill = { label: string; text: string };

/**
 * The texts a new goal may start from, never made for anyone: the newest
 * company research's summary (a fund's site usually states its thesis), the
 * ontology's goal, and its competency questions. Empty ones leave out; each
 * is cut to the goal limit.
 *
 * @example
 * prefills({ research: " We back seed-stage devtools. ", goal: "", questions: ["Which deals did we pass on?"] });
 * // [{ label: "From your company research", text: "We back seed-stage devtools." }, { label: "A question this ontology answers", text: "Which deals did we pass on?" }]
 */
export function prefills(sources: {
  research?: string;
  goal?: string;
  questions?: readonly string[];
}): Prefill[] {
  return [
    { label: "From your company research", text: sources.research },
    { label: "From the ontology's goal", text: sources.goal },
    ...(sources.questions ?? []).map((q) => ({
      label: "A question this ontology answers",
      text: q,
    })),
  ].flatMap((p) => {
    const text = (p.text ?? "").trim().slice(0, GOAL_LIMITS.text);
    return text ? [{ label: p.label, text }] : [];
  });
}

// ---------------------------------------------------------------- metrics

export type MetricMeasure =
  | { kind: "count" }
  | { kind: "aggregate"; fn: "sum" | "avg" | "min" | "max"; prop: string };
export type MetricTarget = {
  value: string;
  direction: GoalDirection;
  by: string;
};
/** A metric: one typed query over a type, returning a count or an ungrouped aggregate. */
export type MetricState = {
  subject: string;
  where: Condition[];
  measure: MetricMeasure;
  // Where it should be; none is a number to watch.
  target: MetricTarget | null;
};

export type MetricBody = {
  queryJson: string;
  pointer: "/count" | "/value";
  target?: { value: string; direction: FoundryGoalDirectionName; by?: string };
};

/** A date (YYYY-MM-DD) that exists. */
const isDay = (s: string) =>
  /^\d{4}-\d{2}-\d{2}$/.test(s) &&
  new Date(s + "T00:00:00Z").toISOString().startsWith(s);

/**
 * The body of a metric goal: its typed query and the pointer to its number,
 * and its target (a decimal, a direction, a day or none). What is wrong is
 * said in words.
 *
 * @example
 * compileMetric({ subject: "Deal", where: [], measure: { kind: "count" }, target: null });
 * // { ok: true, value: { queryJson: '{"start":{"type":"Deal","where":[]},"steps":[],"return":{"count":{}}}', pointer: "/count" } }
 */
export function compileMetric(
  m: MetricState,
): { ok: true; value: MetricBody } | { ok: false; error: string } {
  if (!m.subject) return { ok: false, error: "Choose what to measure." };
  if (!m.where.every(validCondition))
    return {
      ok: false,
      error: "A condition needs a property and, for most tests, a value.",
    };
  if (m.measure.kind === "aggregate" && !m.measure.prop)
    return { ok: false, error: "Choose a property to add up." };
  const start = {
    type: m.subject,
    where: m.where.map((c) =>
      "value" in c
        ? { prop: c.prop, op: c.op, value: c.value }
        : { prop: c.prop, op: c.op },
    ),
  };
  const ret =
    m.measure.kind === "count"
      ? { count: {} }
      : { aggregate: { fn: m.measure.fn, at: 0, prop: m.measure.prop } };
  const queryJson = JSON.stringify({ start, steps: [], return: ret });
  const pointer = m.measure.kind === "count" ? "/count" : "/value";
  if (!m.target) return { ok: true, value: { queryJson, pointer } };
  if (!/^-?\d{1,14}(\.\d{1,6})?$/.test(m.target.value.trim()))
    return { ok: false, error: "A target is a number, like 1250 or 12.5." };
  if (m.target.by !== "" && !isDay(m.target.by))
    return { ok: false, error: "A target date is a day, like 2026-12-31." };
  return {
    ok: true,
    value: {
      queryJson,
      pointer,
      target: {
        value: m.target.value.trim(),
        direction: `FOUNDRY_GOAL_DIRECTION_${m.target.direction.toUpperCase() as Uppercase<GoalDirection>}`,
        ...(m.target.by ? { by: m.target.by } : {}),
      },
    },
  };
}

/** The props a measure may add up: numbers. */
export const numberProps = (props: ReadonlyMap<string, PropKind>) =>
  [...props].filter(([, k]) => k === "number").map(([p]) => p);

/** A metric's target in words: "Increase to 1,250 by 2026-12-31". */
export function targetWords(t: {
  value: string;
  direction: GoalDirection;
  by?: string;
}): string {
  const verb = {
    increase: "Increase to",
    decrease: "Decrease to",
    hold: "Hold at",
  }[t.direction];
  return `${verb} ${t.value}${t.by ? ` by ${t.by}` : ""}`;
}
