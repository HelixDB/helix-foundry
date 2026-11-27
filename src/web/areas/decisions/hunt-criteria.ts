import { isRecord } from "../../../shared/json";

// A hunt's criteria as the backend reads them (backend/findings/criteria.go,
// ParseCriteria): closed JSON, in bounds. The types leave out the shapes the
// backend refuses: no alternative without an anchor (exactly one of
// decided/known, dated), no success without a date, no criterion without a
// query. parseCriteria reads criteria JSON without trust; criteriaJson
// writes what ParseCriteria reads. Whether they fit the ontology is the
// backend's Check, whose refusals the dry run reports.

/** The backend's bounds (criteria.go). */
export const CRITERIA_LIMITS = Object.freeze({
  queries: 16,
  match: 6,
  alternatives: 3,
  absent: 2,
  any: 4,
  rows: 3,
  columns: 20,
  steps: 8,
  valueLength: 256,
});

/** A criterion's, an alternative's name: `[a-z0-9_]{1,32}`. */
export const NAME_RE = /^[a-z0-9_]{1,32}$/;

export type Result<T> = { ok: true; value: T } | { ok: false; error: string };

export type ValueOp =
  | "="
  | "!="
  | "<"
  | "<="
  | ">"
  | ">="
  | "contains"
  | "starts_with";
export type NullOp = "is_null" | "not_null";
export type Value = string | number | boolean;
/** A test of one property; `is_null` and `not_null` take no value. */
export type Condition =
  | { prop: string; op: ValueOp; value: Value }
  | { prop: string; op: NullOp };
export type Step = {
  via: string;
  dir: "out" | "in";
  to: string;
  where: Condition[];
};
export type Expr = Record<"days_between" | "diff" | "ratio", [string, string]>;
/** A column: the entity at `at` (prop null), one of its props, or a number from two. */
export type Column =
  | { at: number; prop: string | null }
  | { at: number; expr: Partial<Expr> };
/**
 * One typed query of a criterion: rows from the subject along `steps`, the
 * entity first, ordered latest first by `order`, at most `limit` rows.
 * `filters` are the engine's, kept as read.
 */
export type Query = {
  where: Condition[];
  steps: Step[];
  columns: Column[];
  limit: number;
  order: { at: number; prop: string };
  filters: unknown[];
};
export type Criterion = { name: string; any: Query[] };
export type AnchorKind = "decided" | "known";
export type Anchor = { kind: AnchorKind; criterion: Criterion; date: number };
export type Success = { criterion: Criterion; date: number };
export type Alternative = {
  name: string;
  anchor: Anchor;
  absent: Criterion[];
  success: Success | null;
};
export type Rank = { criterion: string; col: number; scale: string };
export type Criteria = {
  subject: string;
  identity: string | null;
  match: Criterion[];
  alternatives: Alternative[];
  rank: Rank | null;
};

export type Role = "match" | "anchor" | "absent" | "success";
/** A criterion with its role, in the order the backend reads them. */
export type RoleCriterion = {
  role: Role;
  criterion: Criterion;
  // The alternative it belongs to; -1 for a match.
  alt: number;
};

/**
 * Every criterion with its role: matches, then per alternative its anchor,
 * absences and success.
 *
 * @example
 * criterionLines(c).map((l) => l.role); // ["match", "anchor", "absent", "success"]
 */
export function criterionLines(c: Criteria): RoleCriterion[] {
  return [
    ...c.match.map((criterion) => ({
      role: "match" as const,
      criterion,
      alt: -1,
    })),
    ...c.alternatives.flatMap((a, alt) => [
      { role: "anchor" as const, criterion: a.anchor.criterion, alt },
      ...a.absent.map((criterion) => ({
        role: "absent" as const,
        criterion,
        alt,
      })),
      ...(a.success
        ? [{ role: "success" as const, criterion: a.success.criterion, alt }]
        : []),
    ]),
  ];
}

/** The number of typed queries criteria hold. */
export const queryCount = (c: Criteria) =>
  criterionLines(c).reduce((n, l) => n + l.criterion.any.length, 0);

/**
 * What is out of bounds in criteria (criteria.go `bounds`), or null.
 *
 * @example
 * criteriaBounds({ subject: "", identity: null, match: [], alternatives: [], rank: null }); // "criteria need a subject type"
 */
export function criteriaBounds(c: Criteria): string | null {
  if (!c.subject) return "criteria need a subject type";
  if (c.match.length < 1 || c.match.length > CRITERIA_LIMITS.match)
    return `criteria need 1 to ${CRITERIA_LIMITS.match} match criteria, not ${c.match.length}`;
  if (
    c.alternatives.length < 1 ||
    c.alternatives.length > CRITERIA_LIMITS.alternatives
  )
    return `criteria need 1 to ${CRITERIA_LIMITS.alternatives} alternatives, not ${c.alternatives.length}`;
  const names = new Set<string>();
  for (const { criterion } of criterionLines(c)) {
    const { name, any } = criterion;
    if (!NAME_RE.test(name))
      return `criterion name "${name}" is not [a-z0-9_]{1,32}`;
    if (names.has(name)) return `criterion name "${name}" is used twice`;
    if (any.length < 1 || any.length > CRITERIA_LIMITS.any)
      return `criterion "${name}" has 1 to ${CRITERIA_LIMITS.any} queries, not ${any.length}`;
    names.add(name);
  }
  for (const a of c.alternatives) {
    if (!NAME_RE.test(a.name))
      return `alternative name "${a.name}" is not [a-z0-9_]{1,32}`;
    if (a.absent.length > CRITERIA_LIMITS.absent)
      return `alternative "${a.name}" has ${a.absent.length} absences; at most ${CRITERIA_LIMITS.absent}`;
  }
  if (queryCount(c) > CRITERIA_LIMITS.queries)
    return `criteria hold ${queryCount(c)} queries; at most ${CRITERIA_LIMITS.queries}`;
  if (c.rank && !names.has(c.rank.criterion))
    return `rank names "${c.rank.criterion}", which is no criterion`;
  return null;
}

// ---------------------------------------------------------------- parsing

class Refused extends Error {}
const refuse = (m: string): never => {
  throw new Refused(m);
};

/** A record with only the fields named (closed), each of them optional. */
function closed(v: unknown, what: string, fields: readonly string[]) {
  if (!isRecord(v)) return refuse(`${what} is not an object`);
  const extra = Object.keys(v).find((k) => !fields.includes(k));
  if (extra !== undefined) refuse(`${what}: unknown field "${extra}"`);
  return v;
}
const list = (v: unknown, what: string): unknown[] =>
  Array.isArray(v) ? v : refuse(`${what} is not a list`);
const text = (v: unknown, what: string): string =>
  typeof v === "string" ? v : refuse(`${what} is not text`);
const index = (v: unknown, what: string): number =>
  typeof v === "number" && Number.isInteger(v) && v >= 0
    ? v
    : refuse(`${what} is not a position`);
/** A field that is null or left out. */
const nothing = (v: unknown, what: string) =>
  v == null
    ? undefined
    : refuse(`${what} is set: a hunt names its subjects itself`);

const VALUE_OPS: readonly string[] = [
  "=",
  "!=",
  "<",
  "<=",
  ">",
  ">=",
  "contains",
  "starts_with",
];

function readCondition(v: unknown): Condition {
  const o = closed(v, "condition", ["prop", "op", "value"]);
  const prop = text(o.prop, "condition prop");
  if (o.op === "is_null" || o.op === "not_null") {
    nothing(o.value, `${prop} ${o.op} value`);
    return { prop, op: o.op };
  }
  if (typeof o.op !== "string" || !VALUE_OPS.includes(o.op))
    return refuse(`condition on ${prop}: unknown test`);
  const value = o.value;
  if (
    typeof value !== "string" &&
    typeof value !== "boolean" &&
    !(typeof value === "number" && Number.isFinite(value))
  )
    return refuse(`condition on ${prop}: a value is text, a number or yes/no`);
  return { prop, op: o.op as ValueOp, value };
}

const conditions = (v: unknown, what: string): Condition[] =>
  (v == null ? [] : list(v, what)).map(readCondition);

const EXPRS = ["days_between", "diff", "ratio"] as const;

function readColumn(v: unknown): Column {
  const o = closed(v, "column", ["at", "prop", "expr"]);
  const at = index(o.at, "column position");
  if (o.expr == null) {
    if (o.prop != null && typeof o.prop !== "string")
      return refuse("column prop is not text");
    return { at, prop: o.prop ?? null };
  }
  const e = closed(o.expr, "column expr", EXPRS);
  const [kind, ...more] = Object.keys(e);
  const pair = list(e[kind ?? ""], "column expr");
  if (!kind || more.length || pair.length !== 2)
    return refuse("column expr is one of two props");
  return {
    at,
    expr: { [kind]: [text(pair[0], "expr prop"), text(pair[1], "expr prop")] },
  };
}

function readQuery(subject: string, v: unknown): Query {
  const q = closed(v, "query", ["start", "steps", "filters", "return"]);
  const start = closed(q.start, "query start", [
    "type",
    "where",
    "ids",
    "keys",
    "text",
  ]);
  if (start.type !== subject)
    refuse(
      `query starts at "${String(start.type)}", not the subject "${subject}"`,
    );
  nothing(start.ids, "start ids");
  nothing(start.keys, "start keys");
  nothing(start.text, "start text");
  const ret = closed(q.return, "query return", ["rows"]);
  const rows = closed(
    ret.rows ?? refuse("query does not return rows"),
    "rows",
    ["columns", "limit", "offset", "order_by"],
  );
  const columns = list(rows.columns, "columns").map(readColumn);
  if (columns.length < 1 || columns.length > CRITERIA_LIMITS.columns)
    refuse(
      `query returns ${columns.length} columns; 1 to ${CRITERIA_LIMITS.columns}`,
    );
  const first = columns[0]!;
  if (first.at !== 0 || !("prop" in first) || first.prop !== null)
    refuse("column 0 is not the subject's entity (position 0)");
  const limit = rows.limit;
  if (
    typeof limit !== "number" ||
    !Number.isInteger(limit) ||
    limit < 1 ||
    limit > CRITERIA_LIMITS.rows
  )
    refuse(`limit is not 1 to ${CRITERIA_LIMITS.rows}`);
  if (rows.offset != null && rows.offset !== 0) refuse("query sets an offset");
  const ob = closed(
    rows.order_by ?? refuse("query is not ordered"),
    "order_by",
    ["at", "prop", "desc"],
  );
  if (ob.desc !== true || typeof ob.prop !== "string")
    refuse("query is not ordered by a property, latest first");
  const steps = list(q.steps ?? [], "steps");
  if (steps.length > CRITERIA_LIMITS.steps)
    refuse(`query has ${steps.length} steps; at most ${CRITERIA_LIMITS.steps}`);
  return {
    where: conditions(start.where, "start where"),
    steps: steps.map((s) => {
      const o = closed(s, "step", ["via", "dir", "to", "where"]);
      if (o.dir !== "out" && o.dir !== "in")
        refuse("step direction is out or in");
      return {
        via: text(o.via, "step link"),
        dir: o.dir as "out" | "in",
        to: text(o.to, "step type"),
        where: conditions(o.where, "step where"),
      };
    }),
    columns,
    limit: limit as number,
    order: { at: index(ob.at, "order position"), prop: ob.prop as string },
    filters: q.filters == null ? [] : list(q.filters, "filters"),
  };
}

function readCriterion(
  subject: string,
  v: unknown,
  dated: boolean,
): { criterion: Criterion; date: number } {
  const o = closed(v, "criterion", ["name", "any", "date"]);
  const name = text(o.name, "criterion name");
  if (dated !== (o.date != null))
    refuse(
      `criterion "${name}": a date column ${dated ? "is required" : "is not allowed"}`,
    );
  return {
    criterion: {
      name,
      any: list(o.any, `criterion "${name}" queries`).map((q) =>
        readQuery(subject, q),
      ),
    },
    date: dated ? index(o.date, `criterion "${name}" date`) : 0,
  };
}

/**
 * Reads criteria JSON without trust, as the backend's ParseCriteria does:
 * closed (an unknown field is refused), an anchor exactly one of decided and
 * known with a date, a success with a date, in bounds.
 *
 * @example
 * parseCriteria("{}").ok; // false
 */
export function parseCriteria(raw: string): Result<Criteria> {
  try {
    const parsed: unknown = JSON.parse(raw);
    const o = closed(parsed, "criteria", [
      "subject",
      "identity",
      "match",
      "alternatives",
      "rank",
    ]);
    const subject = text(o.subject, "subject");
    const alternatives = list(o.alternatives, "alternatives").map((a) => {
      const w = closed(a, "alternative", [
        "name",
        "anchor",
        "absent",
        "success",
      ]);
      const name = text(w.name, "alternative name");
      const anchor = closed(w.anchor, `alternative "${name}" anchor`, [
        "decided",
        "known",
      ]);
      const kinds = Object.keys(anchor) as AnchorKind[];
      if (kinds.length !== 1)
        refuse(
          `alternative "${name}": an anchor is exactly one of decided and known`,
        );
      const a0 = readCriterion(subject, anchor[kinds[0]!], true);
      const success =
        w.success == null ? null : readCriterion(subject, w.success, true);
      return {
        name,
        anchor: { kind: kinds[0]!, criterion: a0.criterion, date: a0.date },
        absent: (w.absent == null ? [] : list(w.absent, "absent")).map(
          (x) => readCriterion(subject, x, false).criterion,
        ),
        success: success && {
          criterion: success.criterion,
          date: success.date,
        },
      };
    });
    let rank: Rank | null = null;
    if (o.rank != null) {
      const r = closed(o.rank, "rank", ["criterion", "col", "scale"]);
      rank = {
        criterion: text(r.criterion, "rank criterion"),
        col: index(r.col, "rank column"),
        scale: text(r.scale, "rank scale"),
      };
    }
    if (o.identity != null && typeof o.identity !== "string")
      refuse("identity is not text");
    const criteria: Criteria = {
      subject,
      identity: (o.identity as string | undefined) ?? null,
      match: list(o.match, "match").map(
        (m) => readCriterion(subject, m, false).criterion,
      ),
      alternatives,
      rank,
    };
    const error = criteriaBounds(criteria);
    return error ? { ok: false, error } : { ok: true, value: criteria };
  } catch (e) {
    return {
      ok: false,
      error:
        e instanceof SyntaxError
          ? "criteria are not JSON"
          : (e as Refused).message,
    };
  }
}

// ---------------------------------------------------------------- writing

const writeCondition = (c: Condition) =>
  "value" in c
    ? { prop: c.prop, op: c.op, value: c.value }
    : { prop: c.prop, op: c.op };

const writeQuery = (subject: string, q: Query) => ({
  start: {
    type: subject,
    where: q.where.map(writeCondition),
    ids: null,
    text: null,
  },
  steps: q.steps.map((s) => ({ ...s, where: s.where.map(writeCondition) })),
  ...(q.filters.length ? { filters: q.filters } : {}),
  return: {
    rows: {
      columns: q.columns,
      limit: q.limit,
      order_by: { at: q.order.at, prop: q.order.prop, desc: true },
    },
  },
});

/**
 * Criteria as ParseCriteria reads them (criteria.go `JSON`).
 *
 * @example
 * const c = parseCriteria(text); c.ok && parseCriteria(criteriaJson(c.value)).ok; // true
 */
export function criteriaJson(c: Criteria): string {
  const crit = (x: Criterion, date?: number) => ({
    name: x.name,
    any: x.any.map((q) => writeQuery(c.subject, q)),
    ...(date === undefined ? {} : { date }),
  });
  return JSON.stringify({
    subject: c.subject,
    ...(c.identity === null ? {} : { identity: c.identity }),
    match: c.match.map((m) => crit(m)),
    alternatives: c.alternatives.map((a) => ({
      name: a.name,
      anchor: { [a.anchor.kind]: crit(a.anchor.criterion, a.anchor.date) },
      absent: a.absent.map((x) => crit(x)),
      success: a.success && crit(a.success.criterion, a.success.date),
    })),
    ...(c.rank ? { rank: c.rank } : {}),
  });
}

// ---------------------------------------------------------------- values

/** A condition's value in a criterion: where the person may edit it. */
export type ValueSlot = {
  // The criterion by name, the query in its `any`, the condition in the
  // start's `where` (step -1) or a step's.
  criterion: string;
  query: number;
  step: number;
  cond: number;
  prop: string;
  op: ValueOp;
  value: Value;
};

/**
 * Every condition value of criteria, in the order of their words: the only
 * thing a drafted hunt lets a person edit.
 *
 * @example
 * valueSlots(c).map((s) => `${s.prop} ${s.op} ${s.value}`); // ["status = passed"]
 */
export function valueSlots(c: Criteria): ValueSlot[] {
  return criterionLines(c).flatMap(({ criterion }) =>
    criterion.any.flatMap((q, query) =>
      [q.where, ...q.steps.map((s) => s.where)].flatMap((where, i) =>
        where.flatMap((cond, ci) =>
          "value" in cond
            ? [
                {
                  criterion: criterion.name,
                  query,
                  step: i - 1,
                  cond: ci,
                  prop: cond.prop,
                  op: cond.op,
                  value: cond.value,
                },
              ]
            : [],
        ),
      ),
    ),
  );
}

/**
 * Criteria with one value replaced by what a person typed, read as the kind
 * of value it replaces (a number, yes or no, or text of at most 256 characters);
 * what doesn't read as that is refused and nothing changes. Nothing else
 * about the criteria can change here.
 *
 * @example
 * editValue(c, slot, "12").ok; // true for a number slot
 * editValue(c, slot, "twelve").ok; // false for a number slot
 */
export function editValue(
  c: Criteria,
  slot: Pick<ValueSlot, "criterion" | "query" | "step" | "cond">,
  input: string,
): Result<Criteria> {
  const edited = structuredClone(c);
  const q = criterionLines(edited).find(
    (l) => l.criterion.name === slot.criterion,
  )?.criterion.any[slot.query];
  const where = q && (slot.step < 0 ? q.where : q.steps[slot.step]?.where);
  const cond = where?.[slot.cond];
  if (!cond || !("value" in cond)) return { ok: false, error: "no such value" };
  const t = input.trim();
  if (typeof cond.value === "number") {
    const n = Number(t);
    if (t === "" || !Number.isFinite(n))
      return { ok: false, error: "A number is needed here." };
    cond.value = n;
  } else if (typeof cond.value === "boolean") {
    if (t !== "true" && t !== "false")
      return { ok: false, error: "Yes or no is needed here." };
    cond.value = t === "true";
  } else {
    if (t === "" || t.length > CRITERIA_LIMITS.valueLength)
      return {
        ok: false,
        error: `Text of 1 to ${CRITERIA_LIMITS.valueLength} characters is needed here.`,
      };
    cond.value = t;
  }
  return { ok: true, value: edited };
}

/**
 * Criteria without one criterion a person deleted from a draft: a match (but
 * not the last), an absence, or a success (its alternative then says "Not
 * pursued"). An anchor, the last match and a name that is none leave nothing
 * to delete. A rank on the deleted one goes with it.
 *
 * @example
 * dropCriterion(c, "no_investment")?.alternatives[0]!.absent.length; // 0
 */
export function dropCriterion(c: Criteria, name: string): Criteria | undefined {
  const line = criterionLines(c).find((l) => l.criterion.name === name);
  if (
    !line ||
    line.role === "anchor" ||
    (line.role === "match" && c.match.length === 1)
  )
    return undefined;
  const drop = (x: Criterion) => x.name !== name;
  return {
    ...c,
    match: c.match.filter(drop),
    alternatives: c.alternatives.map((a) => ({
      ...a,
      absent: a.absent.filter(drop),
      success:
        a.success && a.success.criterion.name === name ? null : a.success,
    })),
    rank: c.rank?.criterion === name ? null : c.rank,
  };
}
