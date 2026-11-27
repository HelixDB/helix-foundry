import {
  CRITERIA_LIMITS,
  NAME_RE,
  type AnchorKind,
  type Column,
  type Condition,
  type Criteria,
  type Criterion,
  type Query,
  type Rank,
  type Result,
  type Role,
  type ValueOp,
} from "./hunt-criteria";

// The criteria builder's state (hunt.tsx): the only way to write criteria
// without an AI, and a way to change a drafted hunt's structure. Its types
// follow the closed criteria (./hunt-criteria.ts) and its actions refuse what
// would leave them (more than 3 alternatives, 16 queries, an absence beyond
// 2, the last match or alternative removed), returning the same state; the
// one thing a state may lack is a date column, which `compile` names. It
// writes the one column layout the backend checks, [entity, date?, ...extra],
// and orders by the date, latest first; the backend's Check says the rest
// (a creation date for "passed on", an absence no source fills).

// ---------------------------------------------------------------- the version

export type PropKind = "date" | "datetime" | "number" | "text" | "bool";
/** What the builder needs of the ontology's version. */
export type HuntSchema = {
  types: ReadonlyMap<
    string,
    { props: ReadonlyMap<string, PropKind>; identifiers: readonly string[] }
  >;
  links: readonly { name: string; from: string; to: string }[];
};

/**
 * A prop type as an ontology declares it ("string", "date", "datetime
 * iso", "number", "bool"...), as the builder knows it.
 *
 * @example
 * propKind("datetime iso"); // "datetime"
 * propKind("string"); // "text"
 */
export function propKind(declared: string): PropKind {
  const t = declared.trim().split(/\s+/)[0]!.toLowerCase();
  if (t === "date" || t === "datetime" || t === "bool") return t;
  return ["number", "int", "integer", "float", "decimal", "money"].includes(t)
    ? "number"
    : "text";
}

const isDate = (k: PropKind | undefined) => k === "date" || k === "datetime";

/** Record-creation props (criteria.go `creationColumns`): "known since", never "passed on". */
const CREATION = new Set([
  "createdat",
  "createdon",
  "created",
  "createdate",
  "creationdate",
  "createdtime",
  "datecreated",
  "addedat",
  "recordcreatedat",
  "createddate",
  "createtime",
  "createdts",
]);
export const isCreationColumn = (prop: string) =>
  CREATION.has(prop.toLowerCase().replace(/[_\- ]/g, ""));

/** The operators a prop of a kind is tested with. */
export function opsFor(
  kind: PropKind | undefined,
): readonly (ValueOp | "is_null" | "not_null")[] {
  switch (kind) {
    case "number":
    case "date":
    case "datetime":
      return ["=", "!=", "<", "<=", ">", ">=", "is_null", "not_null"];
    case "bool":
      return ["=", "!=", "is_null", "not_null"];
    default:
      return ["=", "!=", "contains", "starts_with", "is_null", "not_null"];
  }
}

// ---------------------------------------------------------------- state

export type ColRef = { at: number; prop: string };
/** A query of the builder: a path of types with conditions at each. */
export type BQuery = {
  where: Condition[];
  steps: Query["steps"];
  // The date column of a dated criterion (an anchor or a success); none yet, or none wanted.
  date: ColRef | null;
  // Columns after the entity and the date, as read (the identity's).
  extra: Column[];
  order: ColRef;
};
export type BCriterion = { name: string; any: [BQuery, ...BQuery[]] };
export type BAlternative = {
  name: string;
  kind: AnchorKind;
  anchor: BCriterion;
  absent: BCriterion[];
  success: BCriterion | null;
};
export type BuilderState = {
  subject: string;
  identity: string | null;
  match: [BCriterion, ...BCriterion[]];
  alternatives: [BAlternative, ...BAlternative[]];
  rank: Rank | null;
};

const typeOf = (subject: string, q: Pick<BQuery, "steps">, at: number) =>
  at === 0 ? subject : q.steps[at - 1]!.to;

/** The date columns a query's path offers, the end of the path first. */
export function dateColumns(
  schema: HuntSchema,
  subject: string,
  q: Pick<BQuery, "steps">,
  kind: AnchorKind | "success",
): ColRef[] {
  return Array.from(
    { length: q.steps.length + 1 },
    (_, i) => q.steps.length - i,
  ).flatMap((at) =>
    [...(schema.types.get(typeOf(subject, q, at))?.props ?? [])]
      .filter(
        ([prop, k]) =>
          isDate(k) && !(kind === "decided" && isCreationColumn(prop)),
      )
      .map(([prop]) => ({ at, prop })),
  );
}

/** What orders an undated query: a date at the end of its path, else the name. */
const defaultOrder = (
  schema: HuntSchema,
  subject: string,
  q: Pick<BQuery, "steps">,
): ColRef => {
  const at = q.steps.length;
  const t = schema.types.get(typeOf(subject, q, at));
  const date = [...(t?.props ?? [])].find(([, k]) => isDate(k));
  return { at, prop: date?.[0] ?? "name" };
};

/** A query of the subject that reaches every one, its date the first the path offers. */
function freshQuery(
  schema: HuntSchema,
  state: Pick<BuilderState, "subject">,
  steps: Query["steps"],
  dated: AnchorKind | "success" | null,
  extra: Column[],
): BQuery {
  const q = {
    where: [],
    steps,
    date: null,
    extra,
    order: { at: 0, prop: "name" },
  };
  const date = dated
    ? (dateColumns(schema, state.subject, q, dated)[0] ?? null)
    : null;
  return { ...q, date, order: date ?? defaultOrder(schema, state.subject, q) };
}

/**
 * The builder's first state for a subject type: one match that every subject
 * passes, and one alternative anchored on "passed on", its date to choose.
 *
 * @example
 * initialState(schema, "Company").alternatives.length; // 1
 */
export function initialState(
  schema: HuntSchema,
  subject: string,
): BuilderState {
  const s = { subject };
  return {
    subject,
    identity: null,
    match: [{ name: "match_1", any: [freshQuery(schema, s, [], null, [])] }],
    alternatives: [
      {
        name: "alt_1",
        kind: "decided",
        anchor: {
          name: "anchor_1",
          any: [freshQuery(schema, s, [], "decided", [])],
        },
        absent: [],
        success: null,
      },
    ],
    rank: null,
  };
}

// ---------------------------------------------------------------- actions

/** A criterion of the state. */
export type CriterionRef =
  | { role: "match"; index: number }
  | { role: "anchor" | "success"; alt: number }
  | { role: "absent"; alt: number; index: number };
/** A query of a criterion. */
export type QueryRef = CriterionRef & { branch: number };
/** Where in a query a condition sits: the subject (-1) or a step. */
export type CondRef = QueryRef & { step: number; cond: number };

export type BuilderAction =
  | { do: "subject"; type: string }
  | { do: "identity"; prop: string | null }
  | { do: "add_match" }
  | { do: "add_alternative" }
  | { do: "remove_alternative"; alt: number }
  | { do: "anchor_kind"; alt: number; kind: AnchorKind }
  | { do: "add_absent"; alt: number }
  | { do: "add_success"; alt: number }
  | { do: "remove"; ref: CriterionRef }
  | { do: "add_branch"; ref: CriterionRef }
  | { do: "remove_branch"; ref: QueryRef }
  | {
      do: "add_step";
      ref: QueryRef;
      via: string;
      dir: "out" | "in";
      to: string;
    }
  | { do: "remove_step"; ref: QueryRef }
  | { do: "date"; ref: QueryRef; col: ColRef }
  | { do: "add_condition"; ref: CondRef; condition: Condition }
  | { do: "set_condition"; ref: CondRef; condition: Condition }
  | { do: "remove_condition"; ref: CondRef };

const SOON = /^(today([+-]\d+d)?)$/;
/** The next unused `<prefix>_<n>` among names. */
const fresh = (prefix: string, taken: ReadonlySet<string>) => {
  let n = 1;
  while (taken.has(`${prefix}_${n}`)) n++;
  return `${prefix}_${n}`.slice(0, 32);
};
const namesOf = (s: BuilderState) =>
  new Set([
    ...s.alternatives.map((a) => a.name),
    ...criterionRefs(s).map((r) => criterionAt(s, r)!.name),
  ]);

/** Every criterion's ref, in the order of the criteria's words. */
export function criterionRefs(s: BuilderState): CriterionRef[] {
  return [
    ...s.match.map((_, index) => ({ role: "match" as const, index })),
    ...s.alternatives.flatMap((a, alt) => [
      { role: "anchor" as const, alt },
      ...a.absent.map((_, index) => ({ role: "absent" as const, alt, index })),
      ...(a.success ? [{ role: "success" as const, alt }] : []),
    ]),
  ];
}

export function criterionAt(
  s: BuilderState,
  r: CriterionRef,
): BCriterion | null | undefined {
  if (r.role === "match") return s.match[r.index];
  const a = s.alternatives[r.alt];
  if (r.role === "absent") return a?.absent[r.index];
  return r.role === "anchor" ? a?.anchor : a?.success;
}

const dateRole = (
  s: BuilderState,
  r: CriterionRef,
): AnchorKind | "success" | null =>
  r.role === "anchor"
    ? s.alternatives[r.alt]!.kind
    : r.role === "success"
      ? "success"
      : null;

/** The identity's column, which the first match returns. */
const idColumn = (s: Pick<BuilderState, "identity">): Column[] =>
  s.identity === null ? [] : [{ at: 0, prop: s.identity }];

/** The state with a criterion replaced; unchanged if there is none. */
function withCriterion(
  s: BuilderState,
  r: CriterionRef,
  f: (c: BCriterion) => BCriterion,
): BuilderState {
  const next = f(criterionAt(s, r)!);
  if (r.role === "match")
    return {
      ...s,
      match: s.match.map((m, i) =>
        i === r.index ? next : m,
      ) as BuilderState["match"],
    };
  return {
    ...s,
    alternatives: s.alternatives.map((a, i) => {
      if (i !== r.alt) return a;
      if (r.role === "absent")
        return {
          ...a,
          absent: a.absent.map((x, j) => (j === r.index ? next : x)),
        };
      return r.role === "anchor"
        ? { ...a, anchor: next }
        : { ...a, success: next };
    }) as BuilderState["alternatives"],
  };
}

/** The state with a query replaced; unchanged if there is none. */
function withQuery(
  s: BuilderState,
  r: QueryRef,
  f: (q: BQuery) => BQuery,
): BuilderState {
  return withCriterion(s, r, (c) => ({
    ...c,
    any: c.any.map((q, i) => (i === r.branch ? f(q) : q)) as BCriterion["any"],
  }));
}

/**
 * After the path or the kind of anchor changed: the date column is the first
 * the path offers (the end of the path first), or, when `keep`, the one chosen
 * if the path still offers it.
 */
function repath(
  schema: HuntSchema,
  s: BuilderState,
  r: QueryRef,
  q: BQuery,
  keep: boolean,
): BQuery {
  const role = dateRole(s, r);
  if (!role) return { ...q, order: defaultOrder(schema, s.subject, q) };
  const options = dateColumns(schema, s.subject, q, role);
  const held =
    keep && options.find((o) => o.at === q.date?.at && o.prop === q.date?.prop);
  const date = held || options[0] || null;
  return { ...q, date, order: date ?? defaultOrder(schema, s.subject, q) };
}

/** The identity's column first of the first match's queries, which have none yet. */
function withIdentity(s: BuilderState): BuilderState {
  if (s.identity === null) return s;
  const id = idColumn(s);
  const first = s.match[0];
  const any = first.any.map((q) => ({ ...q, extra: [...id, ...q.extra] }));
  return {
    ...s,
    match: [{ ...first, any: any as BCriterion["any"] }, ...s.match.slice(1)],
  };
}

const without = <T>(xs: readonly T[], i: number) =>
  xs.filter((_, j) => j !== i);
const dropRank = (s: BuilderState): BuilderState => {
  const names = new Set(criterionRefs(s).map((r) => criterionAt(s, r)?.name));
  return s.rank && !names.has(s.rank.criterion) ? { ...s, rank: null } : s;
};

/**
 * One step of the builder: the state an action leads to. An action that
 * would leave the closed criteria (a fourth alternative, a seventeenth
 * query, no match left) or names nothing returns the same state.
 *
 * @example
 * const s = initialState(schema, "Company");
 * reduceBuilder(schema, s, { do: "add_match" }).match.length; // 2
 */
export function reduceBuilder(
  schema: HuntSchema,
  s: BuilderState,
  a: BuilderAction,
): BuilderState {
  const L = CRITERIA_LIMITS;
  switch (a.do) {
    case "subject":
      return a.type === s.subject ? s : initialState(schema, a.type);
    case "identity": {
      const id = a.prop;
      if (id !== null && !schema.types.get(s.subject)?.identifiers.includes(id))
        return s;
      if (id === s.identity) return s;
      // The column of the old identity leaves with it.
      const stripped: BuilderState = {
        ...s,
        identity: id,
        match: [
          {
            ...s.match[0],
            any: s.match[0].any.map((q) => ({
              ...q,
              extra: q.extra.filter(
                (c) => !("prop" in c && c.at === 0 && c.prop === s.identity),
              ),
            })) as BCriterion["any"],
          },
          ...s.match.slice(1),
        ],
      };
      return withIdentity(stripped);
    }
    case "add_match": {
      if (s.match.length >= L.match || totalQueries(s) >= L.queries) return s;
      const name = fresh("match", namesOf(s));
      return {
        ...s,
        match: [
          ...s.match,
          { name, any: [freshQuery(schema, s, [], null, [])] },
        ],
      };
    }
    case "add_alternative": {
      if (
        s.alternatives.length >= L.alternatives ||
        totalQueries(s) >= L.queries
      )
        return s;
      const taken = namesOf(s);
      const alt = fresh("alt", taken);
      const anchor = fresh("anchor", new Set([...taken, alt]));
      return {
        ...s,
        alternatives: [
          ...s.alternatives,
          {
            name: alt,
            kind: "decided",
            anchor: {
              name: anchor,
              any: [freshQuery(schema, s, [], "decided", [])],
            },
            absent: [],
            success: null,
          },
        ],
      };
    }
    case "remove_alternative":
      return s.alternatives.length <= 1 || !s.alternatives[a.alt]
        ? s
        : dropRank({
            ...s,
            alternatives: without(
              s.alternatives,
              a.alt,
            ) as BuilderState["alternatives"],
          });
    case "anchor_kind": {
      const alt = s.alternatives[a.alt];
      if (!alt || alt.kind === a.kind) return s;
      const next = {
        ...s,
        alternatives: s.alternatives.map((x, i) =>
          i === a.alt ? { ...x, kind: a.kind } : x,
        ) as BuilderState["alternatives"],
      };
      const ref = { role: "anchor" as const, alt: a.alt };
      // Each branch keeps its date unless "passed on" can't use it.
      return withCriterion(next, ref, (c) => ({
        ...c,
        any: c.any.map((q) =>
          repath(schema, next, { ...ref, branch: 0 }, q, true),
        ) as BCriterion["any"],
      }));
    }
    case "add_absent": {
      const alt = s.alternatives[a.alt];
      if (!alt || alt.absent.length >= L.absent || totalQueries(s) >= L.queries)
        return s;
      const name = fresh("absent", namesOf(s));
      return {
        ...s,
        alternatives: s.alternatives.map((x, i) =>
          i === a.alt
            ? {
                ...x,
                absent: [
                  ...x.absent,
                  { name, any: [freshQuery(schema, s, [], null, [])] },
                ],
              }
            : x,
        ) as BuilderState["alternatives"],
      };
    }
    case "add_success": {
      const alt = s.alternatives[a.alt];
      if (!alt || alt.success || totalQueries(s) >= L.queries) return s;
      const name = fresh("success", namesOf(s));
      return {
        ...s,
        alternatives: s.alternatives.map((x, i) =>
          i === a.alt
            ? {
                ...x,
                success: {
                  name,
                  any: [freshQuery(schema, s, [], "success", [])],
                },
              }
            : x,
        ) as BuilderState["alternatives"],
      };
    }
    case "remove": {
      const r = a.ref;
      if (r.role === "match")
        return s.match.length <= 1 || !s.match[r.index]
          ? s
          : withIdentity(
              dropRank({
                ...s,
                match: without(s.match, r.index) as BuilderState["match"],
              }),
            );
      const alt = s.alternatives[r.alt];
      if (r.role === "anchor" || !alt) return s;
      if (r.role === "absent" ? !alt.absent[r.index] : !alt.success) return s;
      const left =
        r.role === "absent"
          ? { ...alt, absent: without(alt.absent, r.index) }
          : { ...alt, success: null };
      return dropRank({
        ...s,
        alternatives: s.alternatives.map((x, i) =>
          i === r.alt ? left : x,
        ) as BuilderState["alternatives"],
      });
    }
    case "add_branch": {
      const c = criterionAt(s, a.ref);
      if (!c || c.any.length >= L.any || totalQueries(s) >= L.queries) return s;
      // Only a layout the builder knows: no columns beyond the identity's.
      const extra =
        a.ref.role === "match" && a.ref.index === 0 ? idColumn(s) : [];
      if (c.any.some((q) => q.extra.length !== extra.length)) return s;
      const q = freshQuery(schema, s, [], dateRole(s, a.ref), extra);
      return withCriterion(s, a.ref, (x) => ({ ...x, any: [...x.any, q] }));
    }
    case "remove_branch": {
      const c = criterionAt(s, a.ref);
      if (!c || c.any.length <= 1 || !c.any[a.ref.branch]) return s;
      return withCriterion(s, a.ref, (x) => ({
        ...x,
        any: without(x.any, a.ref.branch) as BCriterion["any"],
      }));
    }
    case "add_step": {
      const q = criterionAt(s, a.ref)?.any[a.ref.branch];
      if (!q || q.steps.length >= L.steps) return s;
      const at =
        q.steps.length === 0 ? s.subject : q.steps[q.steps.length - 1]!.to;
      const link = schema.links.find(
        (l) =>
          l.name === a.via &&
          (a.dir === "out"
            ? l.from === at && l.to === a.to
            : l.to === at && l.from === a.to),
      );
      if (!link) return s;
      return withQuery(s, a.ref, (x) =>
        repath(
          schema,
          s,
          a.ref,
          {
            ...x,
            steps: [
              ...x.steps,
              { via: a.via, dir: a.dir, to: a.to, where: [] },
            ],
          },
          false,
        ),
      );
    }
    case "remove_step": {
      const q = criterionAt(s, a.ref)?.any[a.ref.branch];
      if (!q || q.steps.length === 0) return s;
      return withQuery(s, a.ref, (x) =>
        repath(schema, s, a.ref, { ...x, steps: x.steps.slice(0, -1) }, false),
      );
    }
    case "date": {
      const q = criterionAt(s, a.ref)?.any[a.ref.branch];
      const role = q && dateRole(s, a.ref);
      if (!q || !role) return s;
      const ok = dateColumns(schema, s.subject, q, role).some(
        (c) => c.at === a.col.at && c.prop === a.col.prop,
      );
      return ok
        ? withQuery(s, a.ref, (x) => ({ ...x, date: a.col, order: a.col }))
        : s;
    }
    case "add_condition":
    case "set_condition":
    case "remove_condition": {
      const { step, cond } = a.ref;
      const q = criterionAt(s, a.ref)?.any[a.ref.branch];
      const where = q && (step < 0 ? q.where : q.steps[step]?.where);
      if (!where) return s;
      const next =
        a.do === "add_condition"
          ? [...where, a.condition]
          : a.do === "remove_condition"
            ? without(where, cond)
            : where.map((w, i) => (i === cond ? a.condition : w));
      if (a.do !== "add_condition" && !where[cond]) return s;
      if (a.do !== "remove_condition" && !validCondition(a.condition)) return s;
      return withQuery(s, a.ref, (x) =>
        step < 0
          ? { ...x, where: next }
          : {
              ...x,
              steps: x.steps.map((st, i) =>
                i === step ? { ...st, where: next } : st,
              ),
            },
      );
    }
  }
}

/** Every query of the state counted: the bound of 16 is over all of them. */
const totalQueries = (s: BuilderState) =>
  criterionRefs(s).reduce((n, r) => n + criterionAt(s, r)!.any.length, 0);

/** A condition a person may write: a value of a kind the test takes. */
export function validCondition(c: Condition): boolean {
  if (!c.prop) return false;
  if (!("value" in c)) return true;
  return typeof c.value === "number"
    ? Number.isFinite(c.value)
    : typeof c.value === "boolean" ||
        (c.value.trim() !== "" &&
          c.value.length <= CRITERIA_LIMITS.valueLength);
}

/**
 * A condition's value as typed for a prop of a kind: a number reads as one,
 * yes/no as a boolean, a date as its text (`2025-01-31`, `today-30d`), else
 * text; none when it doesn't read.
 *
 * @example
 * typedValue("number", "12"); // 12
 * typedValue("date", "last week"); // undefined
 */
export function typedValue(
  kind: PropKind | undefined,
  input: string,
): string | number | boolean | undefined {
  const t = input.trim();
  if (t === "") return undefined;
  switch (kind) {
    case "number": {
      const n = Number(t);
      return Number.isFinite(n) ? n : undefined;
    }
    case "bool":
      return t === "true" ? true : t === "false" ? false : undefined;
    case "date":
    case "datetime":
      return /^\d{4}(-\d{2}(-\d{2})?)?$/.test(t) || SOON.test(t)
        ? t
        : undefined;
    default:
      return t.length <= CRITERIA_LIMITS.valueLength ? t : undefined;
  }
}

// ---------------------------------------------------------------- compile

const toQuery = (s: BuilderState, q: BQuery): Query => ({
  where: q.where,
  steps: q.steps,
  columns: [
    { at: 0, prop: null },
    ...(q.date ? [{ at: q.date.at, prop: q.date.prop }] : []),
    ...q.extra,
  ],
  limit: CRITERIA_LIMITS.rows,
  order: q.order,
  filters: [],
});

/**
 * The closed criteria a state stands for, or what is left to choose: a date
 * column for each anchor and success branch the path offers none for.
 *
 * @example
 * compile(schema, initialState(schema, "Company")); // { ok: true, value } once the anchor has a date
 */
export function compile(s: BuilderState): Result<Criteria> {
  const crit = (c: BCriterion): Criterion => ({
    name: c.name,
    any: c.any.map((q) => toQuery(s, q)),
  });
  const missing = s.alternatives.flatMap((a) =>
    [a.anchor, ...(a.success ? [a.success] : [])]
      .filter((c) => c.any.some((q) => !q.date))
      .map((c) => c.name),
  );
  if (missing.length)
    return {
      ok: false,
      error: `Choose a date column for ${missing.join(", ")}.`,
    };
  const criteria: Criteria = {
    subject: s.subject,
    identity: s.identity,
    match: s.match.map(crit),
    alternatives: s.alternatives.map((a) => ({
      name: a.name,
      anchor: { kind: a.kind, criterion: crit(a.anchor), date: 1 },
      absent: a.absent.map(crit),
      success: a.success && { criterion: crit(a.success), date: 1 },
    })),
    rank: s.rank,
  };
  return { ok: true, value: criteria };
}

/**
 * The builder's state for criteria as read, to refine them: the shapes the
 * builder writes (date at column 1, ordered by it; the identity column
 * first of the rest) and no filters. Criteria it can't take (a draft
 * with other columns) are changed by editing values, not here.
 *
 * @example
 * fromCriteria(c).ok; // true for criteria the builder wrote
 */
export function fromCriteria(c: Criteria): Result<BuilderState> {
  const no = (error: string): Result<BuilderState> => ({ ok: false, error });
  const readQuery = (
    l: { role: Role; criterion: Criterion },
    q: Query,
    first: boolean,
  ): BQuery | string => {
    const dated = l.role === "anchor" || l.role === "success";
    const [, ...rest] = q.columns;
    const date = dated ? rest[0] : undefined;
    const extra = dated ? rest.slice(1) : rest;
    if (q.filters.length) return `${l.criterion.name} uses filters`;
    if (dated && !(date && "prop" in date && date.prop !== null))
      return `${l.criterion.name} has no date column`;
    const ref =
      date && "prop" in date && date.prop !== null
        ? { at: date.at, prop: date.prop }
        : null;
    if (ref && (q.order.at !== ref.at || q.order.prop !== ref.prop))
      return `${l.criterion.name} is not ordered by its date`;
    if (
      first &&
      c.identity !== null &&
      !(
        extra[0] &&
        "prop" in extra[0] &&
        extra[0].at === 0 &&
        extra[0].prop === c.identity
      )
    )
      return `${l.criterion.name} does not return the identity first`;
    return { where: q.where, steps: q.steps, date: ref, extra, order: q.order };
  };
  const read = (
    l: { role: Role; criterion: Criterion },
    first = false,
  ): BCriterion | string => {
    if (!NAME_RE.test(l.criterion.name))
      return `${l.criterion.name} has no name`;
    const any: BQuery[] = [];
    for (const q of l.criterion.any) {
      const r = readQuery(l, q, first);
      if (typeof r === "string") return r;
      any.push(r);
    }
    return { name: l.criterion.name, any: any as BCriterion["any"] };
  };
  const dated = (a: Criteria["alternatives"][number]) => [
    a.anchor.date,
    a.success?.date ?? 1,
  ];
  if (c.alternatives.some((a) => dated(a).some((d) => d !== 1)))
    return no("A date column is not the first column after the entity.");
  const match: BCriterion[] = [];
  for (const [i, m] of c.match.entries()) {
    const r = read({ role: "match", criterion: m }, i === 0);
    if (typeof r === "string") return no(r);
    match.push(r);
  }
  const alternatives: BAlternative[] = [];
  for (const a of c.alternatives) {
    const anchor = read({ role: "anchor", criterion: a.anchor.criterion });
    const success = a.success
      ? read({ role: "success", criterion: a.success.criterion })
      : null;
    const absent = a.absent.map((x) => read({ role: "absent", criterion: x }));
    const bad = [anchor, success, ...absent].find((x) => typeof x === "string");
    if (typeof bad === "string") return no(bad);
    alternatives.push({
      name: a.name,
      kind: a.anchor.kind,
      anchor: anchor as BCriterion,
      absent: absent as BCriterion[],
      success: success as BCriterion | null,
    });
  }
  return {
    ok: true,
    value: {
      subject: c.subject,
      identity: c.identity,
      match: match as BuilderState["match"],
      alternatives: alternatives as BuilderState["alternatives"],
      rank: c.rank,
    },
  };
}

/**
 * The links a path can take from the end of `steps`, out and in, each with
 * the type it lands on.
 *
 * @example
 * stepOptions(schema, "Company", []); // [{ via: "deal_for", dir: "in", to: "Deal" }, ...]
 */
export function stepOptions(
  schema: HuntSchema,
  subject: string,
  steps: Pick<Query, "steps">["steps"],
): { via: string; dir: "out" | "in"; to: string }[] {
  const at = steps.length === 0 ? subject : steps[steps.length - 1]!.to;
  return schema.links.flatMap((l) => [
    ...(l.from === at ? [{ via: l.name, dir: "out" as const, to: l.to }] : []),
    ...(l.to === at ? [{ via: l.name, dir: "in" as const, to: l.from }] : []),
  ]);
}
