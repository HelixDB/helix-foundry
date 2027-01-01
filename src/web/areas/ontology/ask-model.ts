import { SHOWS_COST } from "../../../shared/deployment";
import type {
  AskAllBy,
  AskBlock,
  AskCitation,
  AskEvent,
  AskFailure,
  AskLimit,
  AskPinBy,
  AskQuestionRequest,
  AskResult,
  AskRouteBy,
  AskScopeRecord,
  AskVisual,
  CannotAnswerKind,
  CitationTarget,
  FoundryLoad,
  FoundryQuestion,
  FoundryQuestionScope,
  ListQuestionEventsResponse,
  OntologyQuery,
  OntologyVersion,
  QuestionBudget,
  QuestionStatus,
  QueryBucket,
  QueryPeriods,
  QueryExpr,
  QueryMeasure,
  QueryOutput,
  QueryWhere,
  VersionOf,
  VisualKind,
} from "../../../shared/wfe";
import { askLimit, cannotAnswerKind } from "../../../shared/foundry-ask";
import { zoneCity } from "../../../shared/time-zone";
import { entityRef, type EntityRef } from "../../../shared/foundry-read";
import { formatDate, plural } from "../../kit/util";
import { formatUsd } from "../documents/model";
import { sentence } from "../../api";
import { entityId } from "../explore/model";
import {
  keyText,
  NO_NAMING,
  normalizeName,
  type Naming,
} from "../explore/naming";
import { refKey } from "../explore/rule-breaks";
import { ENRICHMENT_SOURCE } from "./enrichment-fields";
import { versionFormat } from "./format";
import {
  type AgentBundle,
  MAX_GOAL,
  agentGraph,
  byDegree,
  foundryGraph,
  readAgentBundle,
  readFoundry,
  withLoad,
} from "./model";
import { ontologyPaths } from "./paths";
import * as subgraphs from "./subgraphs";
import { andList } from "../documents/model";
import { isRecord } from "../../../shared/json";

// The Ask panel's logic: a question's events
// folded into steps, a typed query as a readable path, an answer's blocks as
// plain text and citation chips, and what each citation opens. Everything
// here reads the engine's JSON (contract/ontology_agent/ask_event.json and
// ask_result.json) without trusting it: model and document text is only
// ever text, never markup, links or images.

const str = (x: unknown) => (typeof x === "string" ? x : undefined);
const num = (x: unknown) =>
  typeof x === "number" && Number.isFinite(x) ? x : undefined;
const json = (s: string): unknown => {
  try {
    return JSON.parse(s);
  } catch {
    return undefined;
  }
};

// ---------------------------------------------------------------- parsing

/**
 * A citation's target, or undefined when it isn't one.
 *
 * @example
 * parseTarget({ row: { source: "src_1", mapping: "m", row_key: "cus_1" } }); // the row
 * parseTarget({ row: { source: "foundry_enrichment", mapping: "m", row_key: "" } }); // a profile, by no key
 * parseTarget({ version: { tx: "01J…", at: "2026-10-03T09:14:07Z", of: { entity: { type: "Customer", id: "cus_1" } } } }); // a past state
 * parseTarget({ version: { tx: "01J…", at: "2026-10-03T09:14:07Z", of: { entity: { type: "Customer", id: "cus_1" } }, valid: { from: "x" } } }); // the past state, without its valid time
 * parseTarget({ link: "https://example.com" }); // undefined
 */
export function parseTarget(x: unknown): CitationTarget | undefined {
  if (!isRecord(x)) return undefined;
  const [kind, v] = Object.entries(x)[0] ?? [];
  if (Object.keys(x).length !== 1 || !isRecord(v)) return undefined;
  switch (kind) {
    case "entity": {
      const e = entityRef(v);
      return e && { entity: e };
    }
    case "fact": {
      const subject = entityRef(v.subject),
        object = entityRef(v.object),
        link = str(v.link);
      return subject && object && link
        ? { fact: { link, subject, object } }
        : undefined;
    }
    case "derived": {
      const pred = str(v.pred),
        args = Array.isArray(v.args) ? v.args.map(entityRef) : [];
      return pred && args.every((a) => a)
        ? { derived: { pred, args: args as EntityRef[] } }
        : undefined;
    }
    case "row": {
      // A People enrichment row has no key (contract 3.12.0): its key is the
      // provider's profile id, which a stored result never keeps. Every
      // other row has one.
      const source = str(v.source),
        rowKey = str(v.row_key) ?? "";
      return source && (rowKey === "") === (source === ENRICHMENT_SOURCE)
        ? { row: { source, mapping: str(v.mapping) || "", row_key: rowKey } }
        : undefined;
    }
    case "quote": {
      const doc = str(v.doc_id),
        section = num(v.section),
        start = num(v.start),
        end = num(v.end);
      return doc &&
        section !== undefined &&
        start !== undefined &&
        end !== undefined &&
        start >= 0 &&
        start < end
        ? { quote: { doc_id: doc, section, start, end } }
        : undefined;
    }
    case "violation": {
      const constraint = str(v.constraint),
        key = str(v.key);
      return constraint && key ? { violation: { constraint, key } } : undefined;
    }
    case "result": {
      const evidence = str(v.evidence_id);
      return evidence ? { result: { evidence_id: evidence } } : undefined;
    }
    case "version": {
      // The tx is opaque: only the engine reads it.
      const tx = str(v.tx),
        at = v.at,
        of = parseVersionOf(v.of),
        valid = parseValid(v.valid);
      return tx && isTime(at) && of
        ? { version: { tx, at, of, ...(valid ? { valid } : {}) } }
        : undefined;
    }
    default:
      return undefined;
  }
}

/** RFC 3339's date-time: a date, a time and an offset. */
const RFC_3339 =
  /^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})$/;

/** A real calendar day, as YYYY-MM-DD. */
const isDay = (x: unknown): x is string =>
  typeof x === "string" &&
  /^\d{4}-\d{2}-\d{2}$/.test(x) &&
  !Number.isNaN(Date.parse(`${x}T00:00:00Z`)) &&
  new Date(`${x}T00:00:00Z`).toISOString().startsWith(x);

const isTime = (x: unknown): x is string =>
  typeof x === "string" && RFC_3339.test(x) && !Number.isNaN(Date.parse(x));

/**
 * When a cited version's state held (contract 4.7.0's ValidRef), or
 * undefined when absent or malformed: any malformed part drops all of it,
 * never the citation, since a `from` without its `to` or its `day` would
 * misstate when it held. `day` is a source's day with no time of day, whose
 * `from` is the next midnight UTC.
 *
 * @example
 * parseValid({ from: "2026-03-04T00:00:00Z", day: "2026-03-03" }); // { from: "2026-03-04T00:00:00Z", day: "2026-03-03" }
 * parseValid({ from: "2026-03-04T00:00:00Z", to: null }); // { from: "2026-03-04T00:00:00Z" }
 * parseValid({ from: "2026-03-04T00:00:00Z", day: "March 3" }); // undefined
 */
export function parseValid(
  x: unknown,
): { from: string; to?: string; day?: string } | undefined {
  if (!isRecord(x)) return undefined;
  const { from, to, day } = x;
  if (!isTime(from)) return undefined;
  if (to != null && !(isTime(to) && Date.parse(to) > Date.parse(from)))
    return undefined;
  if (day != null && !isDay(day)) return undefined;
  return {
    from,
    ...(to != null ? { to } : {}),
    ...(day != null ? { day } : {}),
  };
}

/**
 * What a version citation is of, or undefined when it isn't one. An entity
 * and a fact read as their own targets do.
 *
 * @example
 * parseVersionOf({ prop: { entity: { type: "Customer", id: "cus_1" }, prop: "tier" } }); // the prop
 * parseVersionOf({ violation: { constraint: "c", key: "k" } }); // undefined: a record is `record`
 */
function parseVersionOf(x: unknown): VersionOf | undefined {
  if (!isRecord(x)) return undefined;
  const [kind, v] = Object.entries(x)[0] ?? [];
  if (Object.keys(x).length !== 1 || !isRecord(v)) return undefined;
  switch (kind) {
    case "entity":
    case "fact": {
      const t = parseTarget(x);
      return t && ("entity" in t || "fact" in t) ? t : undefined;
    }
    case "prop": {
      const entity = entityRef(v.entity),
        prop = str(v.prop);
      return entity && prop ? { prop: { entity, prop } } : undefined;
    }
    case "record": {
      const constraint = str(v.constraint),
        key = str(v.key);
      return constraint && key ? { record: { constraint, key } } : undefined;
    }
    default:
      return undefined;
  }
}

const OPS = new Set<QueryWhere["op"]>([
  "=",
  "!=",
  "<",
  "<=",
  ">",
  ">=",
  "contains",
  "starts_with",
  "is_null",
  "not_null",
]);
const wheres = (x: unknown): QueryWhere[] | undefined => {
  if (x === undefined || x === null) return [];
  if (!Array.isArray(x)) return undefined;
  const list = x.map((w) =>
    isRecord(w) && str(w.prop) && OPS.has(w.op as QueryWhere["op"])
      ? ({ prop: w.prop, op: w.op, value: w.value } as QueryWhere)
      : undefined,
  );
  return list.every((w) => w) ? (list as QueryWhere[]) : undefined;
};
const position = (x: unknown) => {
  const n = num(x);
  return n !== undefined && Number.isInteger(n) && n >= 0 ? n : undefined;
};

/**
 * A typed ontology query (the `query` tool's `query`), or undefined when the
 * shape isn't one: the page then shows its JSON only.
 */
export function parseQuery(x: unknown): OntologyQuery | undefined {
  if (!isRecord(x) || !isRecord(x.start) || !str(x.start.type))
    return undefined;
  const startWhere = wheres(x.start.where);
  const steps = Array.isArray(x.steps ?? [])
    ? ((x.steps ?? []) as unknown[]).map((s) => {
        const where = isRecord(s) ? wheres(s.where) : undefined;
        return isRecord(s) &&
          str(s.via) &&
          str(s.to) &&
          (s.dir === "out" || s.dir === "in") &&
          where
          ? { via: s.via as string, dir: s.dir, to: s.to as string, where }
          : undefined;
      })
    : [undefined];
  const filters = Array.isArray(x.filters ?? [])
    ? ((x.filters ?? []) as unknown[]).map((f) => {
        const at = isRecord(f) ? position(f.at) : undefined;
        if (!isRecord(f) || at === undefined) return undefined;
        for (const k of ["holds", "not_holds", "violates"] as const) {
          const name = str(f[k]);
          if (name)
            return { at, [k]: name } as NonNullable<
              OntologyQuery["filters"]
            >[number];
        }
        return undefined;
      })
    : [undefined];
  const ret = parseReturn(x.return);
  if (!startWhere || !ret || !steps.every((s) => s) || !filters.every((f) => f))
    return undefined;
  const ids = Array.isArray(x.start.ids)
    ? x.start.ids.filter((i): i is string => typeof i === "string")
    : null;
  // Keys' plain values (contract 4.27.0): a value, or an object of each key
  // property's value.
  const keyValue = (v: unknown) =>
    typeof v === "string" || typeof v === "number";
  const keys = Array.isArray(x.start.keys)
    ? x.start.keys.filter(
        (k): k is string | number | Record<string, string | number> =>
          keyValue(k) || (isRecord(k) && Object.values(k).every(keyValue)),
      )
    : null;
  return {
    start: {
      type: x.start.type as string,
      where: startWhere,
      ids,
      ...(keys ? { keys } : {}),
      text: str(x.start.text) ?? null,
      ...(x.start.text_match === "best" || x.start.text_match === "any"
        ? { text_match: x.start.text_match }
        : {}),
    },
    steps: steps as NonNullable<OntologyQuery["steps"]>,
    filters: filters as NonNullable<OntologyQuery["filters"]>,
    return: ret,
  };
}

/**
 * A computed measure's expression: one of its three forms, of two prop
 * names; undefined for anything else.
 *
 * @example
 * parseExpr({ days_between: ["opened_at", "closed_at"] }); // { days_between: ["opened_at", "closed_at"] }
 * parseExpr({ ratio: ["won"] }); // undefined
 * parseExpr({ diff: ["a", "b"], ratio: ["a", "b"] }); // undefined
 */
export function parseExpr(x: unknown): QueryExpr | undefined {
  if (!isRecord(x) || Object.keys(x).length !== 1) return undefined;
  const [op, operands] = Object.entries(x)[0]!;
  if (
    !["days_between", "diff", "ratio"].includes(op) ||
    !Array.isArray(operands) ||
    operands.length !== 2 ||
    !operands.every((p) => str(p))
  )
    return undefined;
  return { [op]: [operands[0], operands[1]] } as QueryExpr;
}

/**
 * What an order or an aggregate reads: its `prop` or its `expr`, exactly
 * one of them; undefined for neither, both, or a malformed one.
 */
function parseMeasure(x: Record<string, unknown>): QueryMeasure | undefined {
  if (x.expr !== undefined && x.expr !== null) {
    const expr = parseExpr(x.expr);
    return expr && !str(x.prop) ? { expr } : undefined;
  }
  return str(x.prop) ? { prop: x.prop as string } : undefined;
}

const BUCKETS = new Set<QueryBucket>([
  "day",
  "week",
  "month",
  "quarter",
  "year",
  "hour_of_day",
  "day_of_week",
]);

/**
 * A group's bucket and its zone as a query holds them (contract 4.38.0,
 * 4.46.0): a bucket the engine names, with its `time_zone` when it is text;
 * nothing for no bucket, or one the engine doesn't name, whose zone means
 * nothing without it.
 *
 * @example
 * periodsOf({ bucket: "hour_of_day", time_zone: "Europe/Berlin" }); // { bucket: "hour_of_day", time_zone: "Europe/Berlin" }
 * periodsOf({ time_zone: "Europe/Berlin" }); // {}
 */
export function periodsOf(g: Record<string, unknown>): QueryPeriods {
  if (!BUCKETS.has(g.bucket as QueryBucket)) return {};
  return {
    bucket: g.bucket as QueryBucket,
    ...(str(g.time_zone) ? { time_zone: g.time_zone as string } : {}),
  };
}

function parseReturn(x: unknown): OntologyQuery["return"] | undefined {
  if (!isRecord(x)) return undefined;
  if (isRecord(x.rows) && Array.isArray(x.rows.columns)) {
    // A column is its entity, a prop, or a computed number: an `expr` it
    // can't read, or one beside a prop, is no column.
    const columns = x.rows.columns.map((c) => {
      if (!isRecord(c) || position(c.at) === undefined) return undefined;
      if (c.expr === undefined || c.expr === null)
        return {
          at: c.at as number,
          ...(str(c.prop) ? { prop: c.prop as string } : {}),
        };
      const measure = parseMeasure(c);
      return measure ? { at: c.at as number, ...measure } : undefined;
    });
    if (!columns.every((c) => c)) return undefined;
    const o = x.rows.order_by;
    const by = isRecord(o) ? parseMeasure(o) : undefined;
    return {
      rows: {
        columns: columns as { at: number; prop?: string; expr?: QueryExpr }[],
        order_by:
          isRecord(o) && position(o.at) !== undefined && by
            ? { at: o.at as number, ...by, desc: o.desc === true }
            : null,
        ...(num(x.rows.limit) !== undefined
          ? { limit: x.rows.limit as number }
          : {}),
      },
    };
  }
  // A count at the last position leaves `distinct_at` out, or null.
  if (isRecord(x.count))
    return x.count.distinct_at === undefined || x.count.distinct_at === null
      ? { count: { distinct_at: null } }
      : position(x.count.distinct_at) !== undefined
        ? { count: { distinct_at: x.count.distinct_at as number } }
        : undefined;
  if (
    isRecord(x.group_count) &&
    position(x.group_count.at) !== undefined &&
    str(x.group_count.prop)
  )
    return {
      group_count: {
        at: x.group_count.at as number,
        prop: x.group_count.prop as string,
        ...periodsOf(x.group_count),
        ...(num(x.group_count.limit) !== undefined
          ? { limit: x.group_count.limit as number }
          : {}),
      },
    };
  const a = x.aggregate;
  const measure = isRecord(a) ? parseMeasure(a) : undefined;
  if (
    isRecord(a) &&
    ["sum", "avg", "min", "max"].includes(a.fn as string) &&
    position(a.at) !== undefined &&
    measure
  ) {
    const g = a.group_by;
    return {
      aggregate: {
        fn: a.fn as "sum" | "avg" | "min" | "max",
        at: a.at as number,
        ...measure,
        group_by:
          isRecord(g) && position(g.at) !== undefined && str(g.prop)
            ? { at: g.at as number, prop: g.prop as string, ...periodsOf(g) }
            : null,
        ...(num(a.limit) !== undefined ? { limit: a.limit as number } : {}),
      },
    };
  }
  return undefined;
}

/** One stored event's JSON as an AskEvent, or undefined when it isn't one. */
export function parseAskEvent(eventJson: string): AskEvent | undefined {
  const x = json(eventJson);
  if (!isRecord(x)) return undefined;
  switch (x.event) {
    case "started":
      return { event: "started", model: str(x.model) || "" };
    case "tool_call":
      return str(x.call_id) && str(x.tool)
        ? {
            event: "tool_call",
            call_id: x.call_id as string,
            tool: x.tool as string,
            input: x.input,
          }
        : undefined;
    case "tool_result": {
      // Evidence for a recorded read, an error for a failed call, neither
      // for the call that ended the question; never both.
      const call_id = str(x.call_id),
        summary = str(x.summary) ?? "",
        evidence = str(x.evidence_id),
        error = str(x.error);
      if (!call_id || (evidence && error)) return undefined;
      return evidence
        ? { event: "tool_result", call_id, summary, evidence_id: evidence }
        : error
          ? { event: "tool_result", call_id, summary, error }
          : { event: "tool_result", call_id, summary };
    }
    case "finished":
      return { event: "finished" };
    default:
      return undefined;
  }
}

/**
 * A number, a time (a string: the least or greatest of dates or datetimes,
 * contract 4.38.0) or null, as an aggregate is; undefined for anything else.
 */
const aggregateOf = (x: unknown) =>
  x === null ? null : typeof x === "string" && x !== "" ? x : num(x);

/**
 * An aggregate's `skipped` (contract 4.26.0) as it is kept: left out when
 * absent or 0, as the engine writes it; undefined when it isn't a count.
 */
const skippedOf = (x: Record<string, unknown>) => {
  if (x.skipped === undefined || x.skipped === null) return { of: {} };
  const n = position(x.skipped);
  return n === undefined ? undefined : { of: n > 0 ? { skipped: n } : {} };
};

/**
 * A query's recorded output (contract 3.11.0), or undefined when it isn't
 * one: the page then has no visual of it. Values stay as they came, since
 * the page shows each only as text; a row lacking its edges has none.
 *
 * @example
 * parseOutput({ kind: "count", count: 12 }); // { kind: "count", count: 12 }
 * parseOutput({ kind: "group_count", groups: [{ value: { untrusted: "Net 30" }, count: 2 }], total_groups: 1, cut: null });
 * // { kind: "group_count", groups: [{ value: { untrusted: "Net 30" }, count: 2 }], total_groups: 1 }
 * parseOutput({ kind: "rows", rows: "<table>" }); // undefined
 */
export function parseOutput(x: unknown): QueryOutput | undefined {
  if (!isRecord(x)) return undefined;
  const cut = str(x.cut) ? { cut: x.cut as string } : {};
  const list = <T>(
    items: unknown,
    item: (v: Record<string, unknown>) => T | undefined,
  ): T[] | undefined => {
    const all = Array.isArray(items)
      ? items.map((v) => (isRecord(v) ? item(v) : undefined))
      : [undefined];
    return all.every((v) => v !== undefined) ? (all as T[]) : undefined;
  };
  switch (x.kind) {
    case "rows": {
      const total = position(x.total);
      const rows = list(x.rows, (r) =>
        Array.isArray(r.cells)
          ? { cells: r.cells, edges: Array.isArray(r.edges) ? r.edges : [] }
          : undefined,
      );
      return rows && total !== undefined
        ? { kind: "rows", rows, total, ...cut }
        : undefined;
    }
    case "count": {
      const count = position(x.count);
      return count === undefined ? undefined : { kind: "count", count, ...cut };
    }
    case "aggregate": {
      const value = aggregateOf(x.value),
        values = position(x.values),
        skipped = skippedOf(x);
      return value === undefined || values === undefined || !skipped
        ? undefined
        : { kind: "aggregate", value, values, ...skipped.of, ...cut };
    }
    case "group_count":
    case "grouped_aggregate": {
      const total = position(x.total_groups);
      if (total === undefined) return undefined;
      if (x.kind === "group_count") {
        const groups = list(x.groups, (g) => {
          const count = position(g.count);
          return "value" in g && count !== undefined
            ? { value: g.value, count }
            : undefined;
        });
        return (
          groups && { kind: "group_count", groups, total_groups: total, ...cut }
        );
      }
      const groups = list(x.groups, (g) => {
        const aggregate = aggregateOf(g.aggregate),
          values = position(g.values),
          skipped = skippedOf(g);
        return "value" in g &&
          aggregate !== undefined &&
          values !== undefined &&
          skipped
          ? { value: g.value, aggregate, values, ...skipped.of }
          : undefined;
      });
      return (
        groups && {
          kind: "grouped_aggregate",
          groups,
          total_groups: total,
          ...cut,
        }
      );
    }
    default:
      return undefined;
  }
}

const VISUAL_KINDS = new Set<VisualKind>(["table", "bar", "line", "figure"]);
// The engine's limits on an answer's visuals and their titles.
export const MAX_VISUALS = 4,
  MAX_VISUAL_TITLE = 80;

/**
 * An answer's visuals, as far as they can be read: each of a query result
 * of `queries`, once, after a block of the `blocks` the result has (`after`
 * as given, an index into the raw blocks, or after the last), at most
 * MAX_VISUALS. A visual that isn't one, names no query result of the
 * answer, repeats one or follows a block the answer lacks is left out; a
 * kind the page doesn't know is no hint (the output's shape decides), and a
 * title is plain text (plainText), cut to MAX_VISUAL_TITLE characters.
 *
 * @example
 * parseVisuals(
 *   [{ evidence_id: "e2", after: 0, kind: "pie", title: "**Top** customers" }, { evidence_id: "e2" }, { evidence_id: "e9" }],
 *   new Set(["e2"]),
 *   1,
 * ); // [{ evidence_id: "e2", after: 0, title: "Top customers" }]
 */
export function parseVisuals(
  x: unknown,
  queries: ReadonlySet<string>,
  blocks: number,
): AskVisual[] {
  const visuals = (Array.isArray(x) ? x : []).flatMap((v): AskVisual[] => {
    if (!isRecord(v) || !queries.has(str(v.evidence_id) ?? "")) return [];
    const placed = v.after !== undefined && v.after !== null;
    const after = position(v.after);
    if (placed && (after === undefined || after >= blocks)) return [];
    const kind = VISUAL_KINDS.has(v.kind as VisualKind)
      ? (v.kind as VisualKind)
      : undefined;
    const title = [...plainText(str(v.title) ?? "").replace(/\s+/g, " ")];
    return [
      {
        evidence_id: v.evidence_id as string,
        ...(after !== undefined ? { after } : {}),
        ...(kind ? { kind } : {}),
        ...(title.length
          ? {
              title:
                title.length > MAX_VISUAL_TITLE
                  ? title.slice(0, MAX_VISUAL_TITLE - 1).join("") + "…"
                  : title.join(""),
            }
          : {}),
      },
    ];
  });
  return visuals
    .filter(
      (v, i) => visuals.findIndex((w) => w.evidence_id === v.evidence_id) === i,
    )
    .slice(0, MAX_VISUALS);
}

// Contract 4.0.0's model failures past unavailable and refused, which were
// model_failed before it. Helix's Claude's read as they always did: the
// WFE words every one as unavailable, Helix's to fix. A workspace's own
// provider's that an owner can act on, the WFE words in full sentences
// naming the provider, its model and Settings › AI models, which a
// question's view says instead.
const MODEL_FAILURES = new Set<AskFailure>([
  "model_auth",
  "model_permission",
  "model_not_found",
  "model_rate_limited",
  "model_quota",
  "model_unsupported",
  "model_truncated",
  "model_malformed",
  "model_timeout",
  "model_changed",
  "model_private_host",
]);
const FAILURES = new Set<AskFailure>([
  "model_failed",
  "model_refused",
  ...MODEL_FAILURES,
  "no_answer",
  "load_unknown",
  "load_mismatch",
  "store_failed",
]);

// Each mode's keys, in name order, and the reasons its opens may give.
const SCOPE_KEYS = {
  route: "ignored,mode,opened,unopened",
  only: "mode,opened,unopened",
  all: "mode,opened",
} as const;
const ROUTE_BY = new Set<AskRouteBy>([
  "base",
  "start",
  "focus",
  "question",
  "route",
  "widen",
]);
const PIN_BY = new Set<AskPinBy>(["base", "pinned"]);
const ALL_BY = new Set<AskAllBy>(["base", "all"]);

/**
 * A result's `scope` (where a question of a version with subgraphs read,
 * contract 4.48.0) as a record, or null when it isn't one: an unknown mode,
 * a key its mode doesn't have or a missing one, a subgraph that isn't a
 * subgraph's name, or a reason that isn't one of its mode's. It reads as the
 * ask worker's decoder does (engine.DecodeAskScopeRecord), so the
 * scope a thread inherits here is the worker's (threadScope); any malformed
 * piece is no record, so no Tags.
 *
 * @example
 * parseScopeRecord({ mode: "only", opened: [{ subgraph: "core", by: "base" }, { subgraph: "billing", by: "pinned" }], unopened: ["usage"] }); // the record
 * parseScopeRecord({ mode: "only", opened: [{ subgraph: "billing", by: "widen" }], unopened: [] }); // null: a pick never widens
 * parseScopeRecord({ mode: "all", opened: [], unopened: [] }); // null: all leaves nothing unopened
 * parseScopeRecord(undefined); // null
 */
export function parseScopeRecord(x: unknown): AskScopeRecord | null {
  if (!isRecord(x)) return null;
  const mode = x.mode;
  if (mode !== "route" && mode !== "only" && mode !== "all") return null;
  if (Object.keys(x).sort().join() !== SCOPE_KEYS[mode]) return null;
  const valid = (n: unknown): n is string =>
    typeof n === "string" && subgraphs.subgraphName(n) !== null;
  const names = (v: unknown): string[] | null =>
    Array.isArray(v) && v.every(valid) ? [...v] : null;
  const opened = <B extends string>(
    reasons: ReadonlySet<B>,
  ): { subgraph: string; by: B }[] | null =>
    Array.isArray(x.opened) &&
    x.opened.every(
      (o) =>
        isRecord(o) &&
        Object.keys(o).sort().join() === "by,subgraph" &&
        valid(o.subgraph) &&
        reasons.has(o.by as B),
    )
      ? (x.opened as { subgraph: string; by: B }[]).map((o) => ({
          subgraph: o.subgraph,
          by: o.by,
        }))
      : null;
  switch (mode) {
    case "route": {
      const open = opened(ROUTE_BY),
        unopened = names(x.unopened),
        ignored =
          Array.isArray(x.ignored) &&
          x.ignored.every((h) => typeof h === "string")
            ? (x.ignored as string[])
            : null;
      return open && unopened && ignored
        ? { mode, opened: open, unopened, ignored: [...ignored] }
        : null;
    }
    case "only": {
      const open = opened(PIN_BY),
        unopened = names(x.unopened);
      return open && unopened ? { mode, opened: open, unopened } : null;
    }
    case "all": {
      const open = opened(ALL_BY);
      return open && { mode, opened: open };
    }
  }
}

/**
 * A question's result JSON as an AskResult, or undefined when it isn't one
 * (an unknown status, a failure without a known reason). Blocks, citations,
 * queries and visuals that don't parse are left out, and so is an output
 * that doesn't (parseOutput); usage it lacks is 0. A visual's `after` then
 * indexes the blocks kept: one after a block left out follows the block
 * before it, or the first when none is. A result of an earlier contract has
 * no outputs or visuals. Its `scope` is kept when parseScopeRecord reads it.
 */
export function parseAskResult(resultJson: string): AskResult | undefined {
  const x = json(resultJson);
  if (!isRecord(x)) return undefined;
  const queries = (Array.isArray(x.queries) ? x.queries : []).flatMap((q) => {
    const query = isRecord(q) ? parseQuery(q.query) : undefined;
    const output = isRecord(q) ? parseOutput(q.output) : undefined;
    return isRecord(q) && str(q.evidence_id) && query
      ? [
          {
            evidence_id: q.evidence_id as string,
            query,
            ...(output && { output }),
          },
        ]
      : [];
  });
  const u = isRecord(x.usage) ? x.usage : {};
  const scope = parseScopeRecord(x.scope);
  const common = {
    queries,
    usage: {
      input: num(u.input) ?? 0,
      cache_read: num(u.cache_read) ?? 0,
      cache_write: num(u.cache_write) ?? 0,
      output: num(u.output) ?? 0,
      usd: num(u.usd) ?? 0,
    },
    ...(scope && { scope }),
  };
  switch (x.status) {
    case "answered": {
      const answer = isRecord(x.answer) ? x.answer : {};
      const raw = Array.isArray(answer.blocks) ? answer.blocks : [];
      const read = raw.map((b): AskBlock | undefined => {
        if (!isRecord(b)) return undefined;
        if (typeof b.para === "string") return { para: b.para };
        if (Array.isArray(b.list))
          return {
            list: b.list.filter((i): i is string => typeof i === "string"),
          };
        return undefined;
      });
      const blocks = read.filter((b): b is AskBlock => !!b);
      // A raw block's index among the blocks kept, or the one before it.
      const kept = (at: number) =>
        Math.max(0, read.slice(0, at + 1).filter(Boolean).length - 1);
      const visuals = parseVisuals(
        answer.visuals,
        new Set(queries.map((q) => q.evidence_id)),
        raw.length,
      ).map((v) =>
        typeof v.after === "number" ? { ...v, after: kept(v.after) } : v,
      );
      const citations = (Array.isArray(x.citations) ? x.citations : []).flatMap(
        (c): AskCitation[] => {
          const target = isRecord(c) ? parseTarget(c.target) : undefined;
          return isRecord(c) && str(c.marker) && str(c.evidence_id) && target
            ? [
                {
                  marker: c.marker as string,
                  evidence_id: c.evidence_id as string,
                  target,
                },
              ]
            : [];
        },
      );
      return {
        status: "answered",
        answer: { blocks, ...(visuals.length ? { visuals } : {}) },
        citations,
        ...common,
      };
    }
    case "cannot_answer": {
      const kind = cannotAnswerKind(x.kind);
      return {
        status: "cannot_answer",
        ...(kind ? { kind } : {}),
        reason: str(x.reason) || "",
        gap: str(x.gap) || "",
        ...common,
      };
    }
    case "budget_exhausted": {
      const limit = askLimit(x.limit);
      return {
        status: "budget_exhausted",
        ...(limit ? { limit } : {}),
        ...common,
      };
    }
    case "failed":
      return FAILURES.has(x.reason as AskFailure)
        ? { status: "failed", reason: x.reason as AskFailure, ...common }
        : undefined;
    default:
      return undefined;
  }
}

/** Plain labels for the engine's known reasons; reason and gap remain beside them. */
export const CANNOT_ANSWER_LABELS: Record<CannotAnswerKind, string> = {
  uncovered: "No recorded state covers that time",
  after_as_of: "After this question’s time",
  undeclared_relation: "Relationship not defined",
  undeclared_property: "Property not defined",
  absent: "Entity not found in the sources",
  // A version with subgraphs: notFoundIn says where it looked.
  not_opened: "Not found in what it read",
};

/**
 * `after_as_of` of a question asked as of a date (its `validAt`): the time
 * asked about is after that date, not after when it was asked.
 */
export const AFTER_AS_OF_DATE_LABEL = "After the as-of date";

/**
 * `uncovered` for someone who reads part of the load: the engine shows them
 * no past values, so their questions about another time or a change end
 * uncovered whatever the load records.
 */
export const PART_UNCOVERED_LABEL = "Only current values are shared with you";

const UNREACHED = "The model couldn’t be reached, after retries.";

/**
 * Why a question failed, for a person, where the WFE gave no words of its
 * own for it (questionView prefers those, which say what failed).
 */
export const FAILURE_TEXT: Record<AskFailure, string> = {
  model_failed: UNREACHED,
  model_refused: "The model declined to answer.",
  model_auth: UNREACHED,
  model_permission: UNREACHED,
  model_not_found: UNREACHED,
  model_rate_limited: UNREACHED,
  model_quota: UNREACHED,
  model_unsupported: UNREACHED,
  model_truncated: UNREACHED,
  model_malformed: UNREACHED,
  // The agent tried the call that stopped sending output once more.
  model_timeout: "The model provider stopped responding; ask again.",
  model_changed: UNREACHED,
  model_private_host: UNREACHED,
  no_answer: "The model stopped without an answer.",
  load_unknown: "The load is gone, or being deleted.",
  load_mismatch: "The load holds another version than the one asked about.",
  store_failed: "The graph couldn’t be read.",
};

/**
 * What a question stopped at one of its caps says: the cap its result names
 * (contract 4.41.0), with that cap's value from the questions budget, and
 * what to do; a result stored before then names none, so it lists every cap.
 * Without a budget (it isn't read yet, or the view has none: the answer in
 * Founder's turn, the MCP answer card) it names no value, since each
 * deployment sets its own.
 *
 * The engine stops at spend once what is left can't pay for another step,
 * so a question may stop there having spent less than the cap. A question
 * that ran out of time may have waited on a slow model or database rather
 * than asked too much, so that one says to ask again too.
 *
 * @example
 * budgetStop("steps", { maxSteps: 20 }).text; // "It took the 20 steps a question may before it could answer. Ask something narrower."
 * budgetStop("steps").text; // "It stopped before it could answer. Ask something narrower."
 */
export function budgetStop(
  limit: AskLimit | undefined,
  budget?: QuestionBudget | null,
): { headline: string; text: string } {
  const usd = SHOWS_COST ? formatUsd(budget?.questionUsdMicros) : "",
    steps = budget?.maxSteps ?? 0,
    secs = budget?.maxWallSecs ?? 0,
    wall =
      secs % 60 === 0 ? plural(secs / 60, "minute") : plural(secs, "second"),
    narrower = "Ask something narrower.",
    stop = (headline: string, stopped: string, advice = narrower) => ({
      headline,
      text: `${budget ? stopped : "It stopped before it could answer."} ${advice}`,
    });
  switch (limit) {
    case "spend":
      return stop(
        "Stopped at its spending limit",
        `What was left of ${usd ? `the ${usd}` : "what"} a question may spend couldn’t pay for another step before it could answer.`,
      );
    case "steps":
      return stop(
        "Stopped at its step limit",
        `It took the ${plural(steps, "step")} a question may before it could answer.`,
      );
    case "wall_time":
      return stop(
        "Stopped at its time limit",
        `It ran past the ${wall} a question may take before it could answer.`,
        "The model or the database may have been slow: ask again, or ask something narrower.",
      );
    case "context":
      return stop(
        "Stopped at the model’s context window",
        "Its work grew past what the model can read at once before it could answer.",
      );
    case undefined:
      // A result from before the engine named its cap: every cap that
      // applies, no dollars when unmetered or hosted.
      return stop(
        "Stopped at its limit",
        `It used what a question may (${budget?.unmetered || !usd ? "" : `${usd}, `}${plural(steps, "step")} or ${wall}${budget?.unmetered ? ", or the model’s context window" : ""}) before it could answer.`,
      );
  }
}

// ---------------------------------------------------------------- the stream

/**
 * How a call ended: recorded as evidence the answer may cite, a repeat of a
 * read an earlier step recorded (answered as that step's evidence, its
 * summary the earlier step's), failed (or refused) with why, or ended the
 * question (`answer`, `cannot_answer`).
 */
export type StepResult =
  | { kind: "recorded"; summary: string; evidenceId: string }
  | { kind: "repeated"; summary: string; evidenceId: string }
  | { kind: "failed"; summary: string; error: string }
  | { kind: "ended"; summary: string };

/** One tool call and, once it returned, its result. */
export type AskStep = {
  callId: string;
  tool: string;
  input: unknown;
  // The input as a typed query, for a `query` call that parses.
  query?: OntologyQuery;
  result?: StepResult;
};

/** A question's events so far, folded. */
export type AskStream = {
  // The last seq folded in: the next poll reads after it.
  lastSeq: number;
  model: string;
  steps: AskStep[];
  finished: boolean;
  // The question ended and every event it sent is folded: none follows.
  complete: boolean;
  // Events that didn't parse.
  unreadable: number;
};

export const EMPTY_STREAM: AskStream = {
  lastSeq: 0,
  model: "",
  steps: [],
  finished: false,
  complete: false,
  unreadable: 0,
};

/**
 * The typed query a `query` call ran: its input's `query` (contract 4.31.0),
 * or the input itself, as events an engine before 4.31.0 wrote hold it. The
 * engine reads a `query` or its `return` a model wrote as a string of its
 * JSON, as the event keeps it, so this does too.
 *
 * @example
 * queryInput({ query: { start: { type: "Customer" } } })?.start.type; // "Customer"
 * queryInput({ start: { type: "Customer" } })?.start.type; // "Customer"
 * queryInput({ query: '{"start": {"type": "Customer"}}' })?.start.type; // "Customer"
 * queryInput({ query: {} }); // undefined
 */
export function queryInput(x: unknown): OntologyQuery | undefined {
  const json = (v: unknown): unknown => {
    if (typeof v !== "string") return v;
    try {
      return JSON.parse(v) as unknown;
    } catch {
      return undefined;
    }
  };
  const q = isRecord(x) && "query" in x ? json(x.query) : x;
  return parseQuery(
    isRecord(q) && typeof q.return === "string"
      ? { ...q, return: json(q.return) }
      : q,
  );
}

/**
 * Folds a page of polled events into the stream, in seq order. An event at
 * or before `lastSeq` was folded already (a poll that overlapped) and is
 * skipped; a result without its call is kept as a step of its own. A
 * retried question's events go on from a new `started` (ListQuestionEvents),
 * and the engine numbers evidence from e1 again, so `started` begins the
 * steps afresh: the steps shown are the latest attempt's, the one its result
 * and citations come from. A read the model repeats is answered as the
 * earlier step's evidence, and shown as a repeat of it. The stream is
 * complete once the page says the question ended and its events reach the
 * page's `lastSeq`.
 *
 * @example
 * const s = reduceEvents(EMPTY_STREAM, {
 *   events: [
 *     { seq: 1, eventJson: '{"event":"tool_call","call_id":"a","tool":"query","input":{}}' },
 *     { seq: 2, eventJson: '{"event":"tool_result","call_id":"a","evidence_id":"e1","summary":"query: 3 of 3 rows"}' },
 *   ],
 *   status: "running",
 *   lastSeq: 2,
 * });
 * s.steps[0].result; // { kind: "recorded", summary: "query: 3 of 3 rows", evidenceId: "e1" }
 * s.complete; // false: it is still running
 * const again = reduceEvents(s, {
 *   events: [
 *     { seq: 3, eventJson: '{"event":"tool_call","call_id":"b","tool":"query","input":{}}' },
 *     { seq: 4, eventJson: '{"event":"tool_result","call_id":"b","evidence_id":"e1","summary":"query: as e1"}' },
 *   ],
 * });
 * again.steps[1].result; // { kind: "repeated", summary: "query: 3 of 3 rows", evidenceId: "e1" }
 */
export function reduceEvents(
  stream: AskStream,
  page: ListQuestionEventsResponse,
): AskStream {
  const next = [...(page.events || [])]
    .filter((e) => e.seq > stream.lastSeq)
    .sort((a, b) => a.seq - b.seq)
    .reduce((s, e) => {
      const next = { ...s, lastSeq: e.seq };
      const ev = parseAskEvent(e.eventJson);
      if (!ev) return { ...next, unreadable: s.unreadable + 1 };
      switch (ev.event) {
        case "started":
          return {
            ...next,
            model: ev.model,
            steps: [],
            finished: false,
            unreadable: 0,
          };
        case "finished":
          return { ...next, finished: true };
        case "tool_call":
          return {
            ...next,
            steps: [
              ...s.steps,
              {
                callId: ev.call_id,
                tool: ev.tool,
                input: ev.input,
                ...(ev.tool === "query" && queryInput(ev.input)
                  ? { query: queryInput(ev.input) }
                  : {}),
              },
            ],
          };
        case "tool_result": {
          // What the step that recorded this evidence first found, if one did.
          const earlier = s.steps.find(
            (st) =>
              st.result?.kind === "recorded" &&
              st.result.evidenceId === ev.evidence_id,
          )?.result?.summary;
          const result: StepResult =
            ev.evidence_id !== undefined
              ? earlier !== undefined
                ? {
                    kind: "repeated",
                    summary: earlier,
                    evidenceId: ev.evidence_id,
                  }
                : {
                    kind: "recorded",
                    summary: ev.summary,
                    evidenceId: ev.evidence_id,
                  }
              : ev.error !== undefined
                ? { kind: "failed", summary: ev.summary, error: ev.error }
                : { kind: "ended", summary: ev.summary };
          const at = s.steps.findIndex(
            (st) => st.callId === ev.call_id && !st.result,
          );
          return {
            ...next,
            steps:
              at < 0
                ? [
                    ...s.steps,
                    { callId: ev.call_id, tool: "", input: null, result },
                  ]
                : s.steps.map((st, i) => (i === at ? { ...st, result } : st)),
          };
        }
      }
    }, stream);
  const complete =
    !!page.status &&
    !isLiveQuestion(page) &&
    next.lastSeq >= (page.lastSeq || 0);
  return complete === next.complete ? next : { ...next, complete };
}

/** What a tool does, for a step's heading. */
export const TOOL_LABELS: Record<string, string> = {
  // The engine's own step, before the model's first call.
  load_profile: "Read what the load holds",
  describe_type: "Read a type",
  find_entities: "Found entities",
  get_entity: "Read an entity",
  query: "Queried",
  helix_query: "Queried the graph directly",
  explain: "Explained",
  evidence: "Read the evidence",
  violations: "Read rule breaks",
  history_of: "Read the history",
  changes: "Read the changes",
  search_sections: "Searched documents",
  read_section: "Read a document section",
  // A version with subgraphs' cards, opened for its reads: stepHeading
  // says which, and whether at the start or to widen.
  open_subgraphs: "Opened subgraphs",
  // The call, not its outcome: a refused answer is answered again.
  answer: "Answer",
  cannot_answer: "Can’t answer",
};
export const toolLabel = (tool: string) =>
  TOOL_LABELS[tool] ?? (tool ? tool.replace(/_/g, " ") : "A result");

/**
 * How long a question worked, from its start to its end, as "22s",
 * "1m 5s" or "1h 2m"; "" while either is unknown, or they disagree.
 *
 * @example
 * workedFor("2026-10-30T10:00:00Z", "2026-10-30T10:00:22.4Z"); // "22s"
 * workedFor("2026-10-30T10:00:00Z", "2026-10-30T10:01:05Z"); // "1m 5s"
 * workedFor("2026-10-30T10:00:00Z", "2026-10-30T11:02:00Z"); // "1h 2m"
 * workedFor("2026-10-30T10:00:00Z", null); // ""
 */
export function workedFor(start?: string | null, end?: string | null): string {
  const ms = start && end ? Date.parse(end) - Date.parse(start) : NaN;
  if (!Number.isFinite(ms) || ms < 0) return "";
  const s = Math.max(1, Math.round(ms / 1000)),
    m = Math.floor(s / 60),
    h = Math.floor(m / 60);
  if (s < 60) return `${s}s`;
  if (m < 60) return s % 60 ? `${m}m ${s % 60}s` : `${m}m`;
  return m % 60 ? `${h}h ${m % 60}m` : `${h}h`;
}

/**
 * How long an answer took, from its start to its end: "3.4s" under a
 * minute (one decimal), else as workedFor says it; "" while either is
 * unknown, or they disagree.
 *
 * @example
 * answeredIn("2026-10-30T10:00:00Z", "2026-10-30T10:00:03.42Z"); // "3.4s"
 * answeredIn("2026-10-30T10:00:00Z", "2026-10-30T10:00:00.01Z"); // "0.1s"
 * answeredIn("2026-10-30T10:00:00Z", "2026-10-30T10:01:05Z"); // "1m 5s"
 * answeredIn("2026-10-30T10:00:00Z", undefined); // ""
 */
export function answeredIn(start?: string | null, end?: string | null): string {
  const ms = start && end ? Date.parse(end) - Date.parse(start) : NaN;
  if (!Number.isFinite(ms) || ms < 0) return "";
  const tenths = Math.max(1, Math.round(ms / 100));
  return tenths < 600 ? `${(tenths / 10).toFixed(1)}s` : workedFor(start, end);
}

/** The tools whose accepted call ends the question. */
export const isEnding = (tool: string) =>
  tool === "answer" || tool === "cannot_answer";

/**
 * A step's heading: what its tool does (a search without a type searched
 * every type, or, asked to read only some subgraphs, the subgraphs it read,
 * as the engine searches only their types), or, for the call that ended the
 * question, how it ended. An
 * `open_subgraphs` step names what it opened: the engine's own open at the
 * start (its call id is `open_subgraphs`) started there, or opened what the
 * question names where the question's `record` says it opened them by
 * `question` (its own words or an id it gives named them), and a model's
 * open widened when the record says one of its subgraphs was opened by
 * `widen` (after a search of every type found something there). The record
 * comes with the result, so a start open of a question still running reads
 * "Started in" until it ends.
 *
 * @example
 * stepHeading({ callId: "a", tool: "answer", input: {}, result: { kind: "ended", summary: "answer: ended the question" } }); // "Answered"
 * stepHeading({ callId: "b", tool: "answer", input: {} }); // "Answer"
 * stepHeading({ callId: "c", tool: "find_entities", input: { by: "text", value: "Acme" } }); // "Searched every type"
 * stepHeading({ callId: "c", tool: "find_entities", input: { by: "text", value: "Acme" } }, { mode: "only", opened: [{ subgraph: "core", by: "base" }, { subgraph: "billing", by: "pinned" }], unopened: ["usage"] }); // "Searched billing and core"
 * stepHeading({ callId: "open_subgraphs", tool: "open_subgraphs", input: { subgraphs: ["billing"], reason: "start" } }); // "Started in billing"
 * stepHeading({ callId: "open_subgraphs", tool: "open_subgraphs", input: { subgraphs: ["billing"], reason: "start" } }, { mode: "route", opened: [{ subgraph: "core", by: "base" }, { subgraph: "billing", by: "question" }], unopened: [], ignored: [] }); // "Opened billing: the question names it"
 * stepHeading({ callId: "open_subgraphs", tool: "open_subgraphs", input: { subgraphs: ["usage", "billing"], reason: "start" } }, { mode: "route", opened: [{ subgraph: "core", by: "base" }, { subgraph: "usage", by: "focus" }, { subgraph: "billing", by: "question" }], unopened: [], ignored: [] }); // "Started in usage; the question names billing"
 * stepHeading({ callId: "d", tool: "open_subgraphs", input: { subgraphs: ["usage"], reason: "Usage per account." } }); // "Opened usage"
 */
export function stepHeading(step: AskStep, record?: AskScopeRecord): string {
  if (
    step.tool === "find_entities" &&
    !str(isRecord(step.input) ? step.input.type : undefined)
  )
    return record?.mode === "only"
      ? `Searched ${andList(readNames(record))}`
      : "Searched every type";
  if (step.tool === "open_subgraphs") {
    const i = isRecord(step.input) ? step.input : {};
    const names = (Array.isArray(i.subgraphs) ? i.subgraphs : []).filter(
      (n): n is string => typeof n === "string" && !!n,
    );
    if (!names.length) return toolLabel(step.tool);
    const said = andList(names);
    if (step.callId === "open_subgraphs") {
      const named = new Set(
        record?.mode === "route"
          ? record.opened.flatMap((o) =>
              o.by === "question" ? [o.subgraph] : [],
            )
          : [],
      );
      const by = names.filter((n) => named.has(n)),
        rest = names.filter((n) => !named.has(n));
      if (!by.length) return `Started in ${said}`;
      return rest.length
        ? `Started in ${andList(rest)}; the question names ${andList(by)}`
        : `Opened ${said}: the question names ${by.length === 1 ? "it" : "them"}`;
    }
    const widened =
      record?.mode === "route" &&
      record.opened.some((o) => o.by === "widen" && names.includes(o.subgraph));
    return widened ? `Widened to ${said}` : `Opened ${said}`;
  }
  if (step.result?.kind !== "ended") return toolLabel(step.tool);
  return step.tool === "cannot_answer" ? "Couldn’t answer" : "Answered";
}

/**
 * A step's result in a line, after its heading: what it found (its summary
 * without the tool's name, which heads the step), that it repeated an
 * earlier step's read and what that found, why it failed, that an answer
 * was refused (refusalText says why), or nothing for the call that ended
 * the question, whose heading says how.
 *
 * @example
 * resultText({ callId: "a", tool: "query", input: {}, result: { kind: "recorded", summary: "query: 3 of 40 rows", evidenceId: "e2" } }); // "3 of 40 rows"
 * resultText({ callId: "c", tool: "query", input: {}, result: { kind: "repeated", summary: "query: 3 of 40 rows", evidenceId: "e2" } }); // "Same as an earlier step: 3 of 40 rows"
 * resultText({ callId: "b", tool: "answer", input: {}, result: { kind: "ended", summary: "answer: ended the question" } }); // ""
 */
export function resultText(step: AskStep): string {
  const r = step.result;
  if (!r || r.kind === "ended") return "";
  if (r.kind === "failed")
    return step.tool === "answer" ? "Refused" : `Failed: ${r.error}`;
  const own = `${step.tool}: `;
  const found = r.summary.startsWith(own)
    ? r.summary.slice(own.length)
    : r.summary;
  return r.kind === "repeated" ? `Same as an earlier step: ${found}` : found;
}

/**
 * Why the engine refused an answer, for a person: the engine's words are
 * for the model, which then answers again. `corrected` once a later call
 * ended the question.
 *
 * @example
 * refusalText("the answer was refused; fix these and call answer again:\n- citation c2: e3 didn't show {\"entity\":\"n9\"}", true); // "An answer cited something no step had shown; the agent corrected it."
 * refusalText("the answer was refused; fix these and call answer again:\n- visual 1: e9 is not a result of this question", false); // "An answer’s table or chart didn’t pass the checks every visual must; the agent was told to fix it."
 */
export function refusalText(error: string, corrected: boolean): string {
  const what = /didn.t show/.test(error)
    ? "An answer cited something no step had shown"
    : /^- visual \d+:/m.test(error)
      ? "An answer’s table or chart didn’t pass the checks every visual must"
      : "An answer didn’t pass the checks every answer must";
  return `${what}; ${corrected ? "the agent corrected it." : "the agent was told to fix it."}`;
}

// ---------------------------------------------------------------- entities

/** What a question's steps tell the page about the entities they show. */
export type Known = {
  // A handle (such as n3) as the entity the accepted answer resolved it to.
  entity: (handle: unknown) => EntityRef | undefined;
  // An entity's name: as its page names it, else what the agent looked it
  // up by, else its id as is.
  name: (r: EntityRef) => string;
};

export const NOTHING_KNOWN: Known = {
  entity: () => undefined,
  name: (r) => r.id,
};

/**
 * Every entity an answer's citations name, once each: a cited entity, a
 * fact's subject and object, a derived fact's (or live rule break's) args,
 * and those of a recorded version's subject (a prop's entity). These are
 * the entities a page names (knownOf's `named`).
 *
 * @example
 * const order = { type: "Order", id: "ord 2" }, ada = { type: "Customer", id: "cus_1" };
 * citedEntities([
 *   { marker: "c1", evidence_id: "e1", target: { entity: order } },
 *   { marker: "c2", evidence_id: "e2", target: { fact: { link: "placed_by", subject: order, object: ada } } },
 * ]); // [order, ada]
 */
export function citedEntities(citations: readonly AskCitation[]): EntityRef[] {
  const refs = citations.flatMap(({ target }) => {
    // A recorded version names what its subject names.
    const t = "version" in target ? target.version.of : target;
    return "entity" in t
      ? [t.entity]
      : "fact" in t
        ? [t.fact.subject, t.fact.object]
        : "prop" in t
          ? [t.prop.entity]
          : "derived" in t
            ? t.derived.args
            : [];
  });
  return [...new Map(refs.map((r) => [refKey(r), r])).values()];
}

/**
 * What the steps tell about entities. The model names entities by the
 * handles results gave it (n1, n2, ...), never by id; the citations of its
 * accepted answer, as the model wrote them and as the result resolved them,
 * pair the handles it cited with entities, by marker. An entity is named as
 * its page names it when the page read that (`named`, by refKey: one
 * lookup of the cited entities in the question's load). Else, a named
 * type's id being its normalized name ("ord 0000002"), a lookup by name, of
 * the entity's type or of every type, whose value normalizes to an
 * entity's id names that entity as the lookup wrote it ("ORD-0000002"); a
 * lookup of its type comes first. Anything else keeps its id until its
 * page's name is read: a keyed type's key as its values in words
 * (keyText: "sAA 100|d2026-03-14" is "AA 100 · 2026-03-14"), a named type's
 * normalized name as it is. A type is keyed as `naming` (the load's
 * version's) declares it; a type it doesn't know is keyed when its id is a
 * key's encoding and no normalized name ("sacme" could be either, and stays).
 *
 * @example
 * const known = knownOf(
 *   [{ callId: "a", tool: "find_entities", input: { type: "Order", by: "name", value: "ORD-0002" }, result: { kind: "recorded", summary: "1 Order found", evidenceId: "e1" } }],
 *   [],
 *   new Map([[refKey({ type: "Customer", id: "scus_1" }), "Ada Lovelace"]]),
 * );
 * known.name({ type: "Order", id: "ord 0002" }); // "ORD-0002"
 * known.name({ type: "Order", id: "ord 0003" }); // "ord 0003"
 * known.name({ type: "Customer", id: "scus_1" }); // "Ada Lovelace"
 * known.name({ type: "Flight", id: "sAA 100|d2026-03-14" }); // "AA 100 · 2026-03-14"
 */
export function knownOf(
  steps: readonly AskStep[],
  citations: readonly AskCitation[],
  named: ReadonlyMap<string, string> = new Map(),
  naming: Naming = NO_NAMING,
): Known {
  const answered = steps.findLast(
    (s) => s.tool === "answer" && s.result?.kind === "ended",
  );
  const written =
    isRecord(answered?.input) && Array.isArray(answered.input.citations)
      ? answered.input.citations
      : [];
  const byMarker = new Map(citations.map((c) => [c.marker, c.target]));
  const handles = new Map(
    written
      .flatMap((w): [unknown, EntityRef | undefined][] => {
        const t = isRecord(w) ? byMarker.get(str(w.marker) ?? "") : undefined;
        const x = isRecord(w) && isRecord(w.target) ? w.target : {};
        if (!t) return [];
        if ("entity" in t) return [[x.entity, t.entity]];
        if ("fact" in t && isRecord(x.fact))
          return [
            [x.fact.subject, t.fact.subject],
            [x.fact.object, t.fact.object],
          ];
        if (
          "derived" in t &&
          isRecord(x.derived) &&
          Array.isArray(x.derived.args)
        )
          return x.derived.args.map((h, i) => [h, t.derived.args[i]]);
        return [];
      })
      .flatMap(([h, r]) =>
        typeof h === "string" && r ? [[h, r] as const] : [],
      ),
  );
  const names = new Map(
    steps.flatMap((s) => {
      const i =
        s.tool === "find_entities" &&
        s.result?.kind === "recorded" &&
        isRecord(s.input)
          ? s.input
          : {};
      // Every type's lookup is keyed by no type, which no type is.
      const type = str(i.type) ?? "",
        value = str(i.value)?.replace(/\s+/g, " ").trim();
      return i.by === "name" && value
        ? [[refKey({ type, id: normalizeName(value) }), value] as const]
        : [];
    }),
  );
  const keyed = (r: EntityRef) => {
    const t = naming.types.get(r.type);
    return t ? t.key.length > 0 : normalizeName(r.id) !== r.id;
  };
  return {
    entity: (h) => (typeof h === "string" ? handles.get(h) : undefined),
    name: (r) =>
      named.get(refKey(r)) ??
      names.get(refKey(r)) ??
      names.get(refKey({ type: "", id: r.id })) ??
      (keyed(r) ? keyText(r.id) : undefined) ??
      r.id,
  };
}

/** An entity in words: its type and name. */
const refText = (r: EntityRef, known: Pick<Known, "name">) =>
  `${r.type} ${known.name(r)}`;

/** A value the model wrote, quoted and cut short. */
const quoted = (v: string) => {
  const t = v.replace(/\s+/g, " ").trim();
  return `“${t.length > 80 ? t.slice(0, 79) + "…" : t}”`;
};

/** A predicate without its kind: `relation:co_signed` as "co_signed". */
const predName = (pred: string) => pred.slice(pred.indexOf(":") + 1);

/**
 * What an evidence or history read is of, in words: a fact, a rule break's
 * record, or an entity or, with `prop`, one of its properties.
 */
const targetText = (i: Record<string, unknown>, known: Known) => {
  const t = isRecord(i.target) ? i.target : {};
  const prop = str(i.prop);
  if (isRecord(t.fact) && str(t.fact.link)) {
    const s = known.entity(t.fact.subject),
      o = known.entity(t.fact.object);
    return s && o
      ? `${refText(s, known)} ${t.fact.link} ${refText(o, known)}`
      : `a ${t.fact.link} fact`;
  }
  const c = isRecord(t.record) ? str(t.record.constraint) : undefined;
  if (c) return `a break of ${c}`;
  const e = known.entity(t.entity);
  const who = e ? refText(e, known) : "an entity";
  return prop ? `the ${prop} of ${who}` : who;
};

/**
 * What a step asked for, in words, or undefined when there is nothing to
 * say: a query reads as its path (queryText), a graph query shows as its
 * code (graphQuery), the read of what the load holds asks for nothing, and
 * the calls that end the question show as the answer or callout under the
 * steps. Entities are named as knownOf names them, never by the model's
 * handles. A step's raw input stays behind its JSON.
 *
 * @example
 * stepInput({ callId: "a", tool: "find_entities", input: { type: "Order", by: "name", value: "ORD-2" } }, NOTHING_KNOWN); // "Order named “ORD-2”"
 * stepInput({ callId: "c", tool: "find_entities", input: { by: "text", value: "Acme" } }, NOTHING_KNOWN); // "Matching “Acme”"
 * stepInput({ callId: "b", tool: "evidence", input: { target: { fact: { link: "placed_by", subject: "n1", object: "n2" } } } }, NOTHING_KNOWN); // "For a placed_by fact"
 * stepInput({ callId: "d", tool: "history_of", input: { target: { entity: "n1" }, prop: "status", before: "01JB2", limit: 20 } }, NOTHING_KNOWN); // "History of the status of an entity, further back"
 * stepInput({ callId: "e", tool: "changes", input: { since: "2026-10-01T00:00:00Z", limit: 10 } }, NOTHING_KNOWN); // "Changes since “2026-10-01T00:00:00Z”"
 * stepInput({ callId: "f", tool: "search_sections", input: { text: "Acme", or: ["Globex"], scope: { sets: "all" } } }, NOTHING_KNOWN); // "“Acme” or “Globex”, in every document set"
 * stepInput({ callId: "g", tool: "read_section", input: { doc_id: "doc_1", section: 2 } }, NOTHING_KNOWN); // "Section 3 of a document"
 */
export function stepInput(step: AskStep, known: Known): string | undefined {
  const i = isRecord(step.input) ? step.input : {};
  const type = str(i.type);
  switch (step.tool) {
    case "describe_type":
      return type && `The ${type} type`;
    case "search_sections": {
      // Its texts, then where it looked: a scope this site doesn't know
      // says nothing of where.
      const texts = [i.text, ...(Array.isArray(i.or) ? i.or : [])].flatMap(
        (t) => (str(t)?.trim() ? [quoted(str(t)!)] : []),
      );
      const scope = isRecord(i.scope) ? i.scope : {};
      const handles = Array.isArray(scope.entities) ? scope.entities : [];
      const where =
        scope.sets === "all"
          ? "in every document set"
          : str(scope.set)
            ? `in the ${str(scope.set)} documents`
            : handles.length
              ? `in documents naming ${handles
                  .map((h) => {
                    const e = known.entity(h);
                    return e ? refText(e, known) : "an entity";
                  })
                  .join(", ")}`
              : Array.isArray(scope.documents)
                ? `in ${plural(scope.documents.length, "document")}`
                : undefined;
      const said = [texts.join(" or "), where].filter(Boolean).join(", ");
      return said ? said.charAt(0).toUpperCase() + said.slice(1) : undefined;
    }
    case "read_section": {
      const section = position(i.section);
      return section === undefined
        ? undefined
        : `Section ${section + 1} of a document`;
    }
    case "find_entities": {
      // Without a type it searched every type, as its heading says.
      const value = str(i.value);
      if (value === undefined) return type;
      const how =
        i.by === "name"
          ? `named ${quoted(value)}`
          : i.by === "identifier"
            ? `with the identifier ${quoted(value)}`
            : `matching ${quoted(value)}`;
      return type
        ? `${type} ${how}`
        : how.charAt(0).toUpperCase() + how.slice(1);
    }
    case "get_entity": {
      const e = known.entity(i.entity);
      if (e) return refText(e, known);
      // Its result says "a <Type>" once it read one, maybe with more after.
      const read =
        step.result?.kind === "recorded"
          ? /^(?:get_entity: )?an? ([^\s,;:()]+)/.exec(step.result.summary)?.[1]
          : undefined;
      return `One ${read ?? "entity"}`;
    }
    case "helix_query": {
      const limit = position(i.limit);
      return limit === undefined
        ? undefined
        : `At most ${plural(limit, "result")}`;
    }
    case "open_subgraphs":
      // Why the model opened them; the engine's own open at the start says
      // "start", which its heading says already.
      return step.callId === "open_subgraphs"
        ? undefined
        : str(i.reason)?.trim() || undefined;
    case "evidence":
      return `For ${targetText(i, known)}`;
    case "history_of":
      // `before` pages back from a transaction the last page ended at.
      return `History of ${targetText(i, known)}${str(i.before) ? ", further back" : ""}`;
    case "changes": {
      // `after` pages on from a transaction the last page ended at.
      const since = str(i.since)?.trim(),
        until = str(i.until)?.trim();
      const range =
        since && until
          ? `Changes between ${quoted(since)} and ${quoted(until)}`
          : since
            ? `Changes since ${quoted(since)}`
            : until
              ? `Changes until ${quoted(until)}`
              : "Every change";
      return `${range}${str(i.after) ? ", continued" : ""}`;
    }
    case "explain": {
      const pred = str(i.pred);
      if (!pred) return undefined;
      const args = Array.isArray(i.args) ? i.args.map(known.entity) : [];
      const who =
        args.length && args.every((a) => a)
          ? ` for ${(args as EntityRef[]).map((a) => refText(a, known)).join(" and ")}`
          : "";
      return `Why ${predName(pred)} holds${who}`;
    }
    case "violations": {
      const c = str(i.constraint);
      return c
        ? `Breaks of ${c}${type ? ` naming a ${type}` : ""}`
        : type
          ? `Breaks naming a ${type}`
          : "Every rule break";
    }
    default:
      return undefined;
  }
}

/**
 * A graph query's code (a `helix_query` call's Helix v3 JSON read), as JSON
 * laid out to read, or undefined for any other step or an input without
 * one. It is shown as is, as code: the page reads nothing into it.
 *
 * @example
 * graphQuery({ callId: "a", tool: "helix_query", input: { query: { count: { input: { nodes: { reference: "all" } } } } } });
 * // '{\n  "count": {\n    "input": {\n      "nodes": {\n        "reference": "all"\n      }\n    }\n  }\n}'
 * graphQuery({ callId: "b", tool: "query", input: { query: {} } }); // undefined
 */
export function graphQuery(step: AskStep): string | undefined {
  const i = isRecord(step.input) ? step.input : {};
  return step.tool === "helix_query" && i.query !== undefined
    ? JSON.stringify(i.query, null, 2)
    : undefined;
}

/**
 * A result citation in words: what the step that recorded it read, and
 * that step's number, as the steps list shows it. A query's kind is what
 * it returns (`ran` holds the queries as the agent ran them).
 *
 * @example
 * resultLabel([{ callId: "a", tool: "evidence", input: {}, result: { kind: "recorded", summary: "3 items", evidenceId: "e1" } }], "e1"); // "The evidence read in step 1"
 * resultLabel([{ callId: "p", tool: "load_profile", input: {}, result: { kind: "recorded", summary: "load_profile: 4 of 4 reads", evidenceId: "e1" } }], "e1"); // "The overview of the load in step 1"
 */
export function resultLabel(
  steps: readonly AskStep[],
  evidenceId: string,
  ran: ReadonlyMap<string, OntologyQuery> = new Map(),
): string {
  const at = steps.findIndex(
    (s) => s.result?.kind === "recorded" && s.result.evidenceId === evidenceId,
  );
  const step = steps[at];
  if (!step) return "A step’s result";
  const r = (ran.get(evidenceId) ?? step.query)?.return;
  const FN = { sum: "sum", avg: "average", min: "lowest", max: "highest" };
  const what =
    step.tool === "query"
      ? !r || "rows" in r
        ? "The query"
        : "count" in r
          ? "The count"
          : "group_count" in r
            ? "The counts"
            : `The ${FN[r.aggregate.fn]}`
      : ((
          {
            load_profile: "The overview of the load",
            open_subgraphs: "The subgraphs opened",
            describe_type: "The type read",
            find_entities: "The search",
            get_entity: "The entity read",
            helix_query: "The graph query",
            explain: "The explanation",
            evidence: "The evidence read",
            violations: "The rule breaks read",
            history_of: "The history read",
            changes: "The changes read",
          } as Record<string, string>
        )[step.tool] ?? "The result");
  return `${what} in step ${at + 1}`;
}

// ---------------------------------------------------------------- queries

const valueText = (v: unknown) =>
  typeof v === "string"
    ? /^today([+-]\d+d)?$/.test(v)
      ? v
      : JSON.stringify(v)
    : typeof v === "number" || typeof v === "boolean"
      ? String(v)
      : JSON.stringify(v ?? null);

const whereText = (w: QueryWhere) => {
  switch (w.op) {
    case "is_null":
      return `${w.prop} is empty`;
    case "not_null":
      return `${w.prop} is set`;
    case "contains":
      return `${w.prop} contains ${valueText(w.value)}`;
    case "starts_with":
      return `${w.prop} starts with ${valueText(w.value)}`;
    default:
      return `${w.prop} ${w.op} ${valueText(w.value)}`;
  }
};
const whereClause = (ws: QueryWhere[] = []) =>
  ws.length ? ` where ${ws.map(whereText).join(" and ")}` : "";

/** A typed query, read aloud: its path, its filters and what it returns. */
export type QueryText = { path: string; filters: string[]; returns: string };

/**
 * How a query names its positions and columns: a position by its type (a
 * type at more than one position gets its position: "Customer@2"), a
 * column by its position and prop ("Invoice.amount"), or the position alone
 * for the entity there.
 *
 * @example
 * const { at, col } = queryNames({
 *   start: { type: "Customer" },
 *   steps: [{ via: "refers", dir: "out", to: "Customer" }],
 *   return: { count: {} },
 * });
 * at(1); // "Customer@1"
 * col({ at: 0, prop: "name" }); // "Customer@0.name"
 */
export function queryNames(q: OntologyQuery) {
  const types = [q.start.type, ...(q.steps || []).map((s) => s.to)];
  const at = (i: number) => {
    const t = types[i];
    if (t === undefined) return `position ${i}`;
    return types.filter((x) => x === t).length > 1 ? `${t}@${i}` : t;
  };
  const col = (c: {
    at: number;
    prop?: string | null;
    expr?: QueryExpr | null;
  }) =>
    c.expr
      ? `${at(c.at)}: ${exprText(c.expr)}`
      : c.prop
        ? `${at(c.at)}.${c.prop}`
        : at(c.at);
  return { at, col, last: types.length - 1 };
}

/**
 * A computed measure in words.
 *
 * @example
 * exprText({ days_between: ["opened_at", "closed_at"] }); // "days from opened_at to closed_at"
 * exprText({ diff: ["revenue", "cost"] }); // "revenue − cost"
 * exprText({ ratio: ["won", "quoted"] }); // "won ÷ quoted"
 */
export function exprText(e: QueryExpr): string {
  if ("days_between" in e)
    return `days from ${e.days_between[0]} to ${e.days_between[1]}`;
  if ("diff" in e) return `${e.diff[0]} − ${e.diff[1]}`;
  return `${e.ratio[0]} ÷ ${e.ratio[1]}`;
}

/** What an aggregate's function computes, at the start of a phrase. */
export const AGGREGATE_FN = {
  sum: "Sum",
  avg: "Average",
  min: "Lowest",
  max: "Highest",
} as const;

/**
 * A bucket in words, and its zone's city when it isn't UTC (contract
 * 4.38.0, 4.46.0): "month", "hour of day (Berlin)"; empty without a bucket.
 *
 * @example
 * bucketWords({ bucket: "hour_of_day", time_zone: "Europe/Berlin" }); // "hour of day (Berlin)"
 * bucketWords({ bucket: "month", time_zone: "UTC" }); // "month"
 * bucketWords({}); // ""
 */
export const bucketWords = (p: QueryPeriods) =>
  p.bucket
    ? p.bucket.replaceAll("_", " ") +
      (p.time_zone && p.time_zone !== "UTC"
        ? ` (${zoneCity(p.time_zone)})`
        : "")
    : "";

/**
 * The words a bucketed group puts before what it groups by: "month of "
 * for a group by month; nothing without a bucket.
 *
 * @example
 * periodOf({ bucket: "month" }); // "month of "
 * periodOf({}); // ""
 */
const periodOf = (p: QueryPeriods) => (p.bucket ? `${bucketWords(p)} of ` : "");

/**
 * A typed query as a readable path, with its filters and what it returns,
 * named as queryNames names them.
 *
 * @example
 * queryText({
 *   start: { type: "Invoice", where: [{ prop: "status", op: "=", value: "open" }] },
 *   steps: [{ via: "billed_to", dir: "out", to: "Customer" }],
 *   return: { count: { distinct_at: 1 } },
 * }).path; // 'Invoice where status = "open" → billed_to → Customer'
 */
export function queryText(q: OntologyQuery): QueryText {
  const { at, col, last } = queryNames(q);
  const start =
    at(0) +
    (q.start.ids?.length ? ` (${q.start.ids.join(", ")})` : "") +
    (q.start.keys?.length
      ? ` (${q.start.keys.map((k) => (typeof k === "object" ? Object.values(k).join("/") : String(k))).join(", ")})`
      : "") +
    (q.start.text
      ? ` matching ${JSON.stringify(q.start.text)}` +
        (q.start.text_match === "best" ? " (best matches only)" : "")
      : "") +
    whereClause(q.start.where);
  const path = (q.steps || []).reduce(
    (p, s, i) =>
      p +
      (s.dir === "out" ? ` → ${s.via} → ` : ` ← ${s.via} ← `) +
      at(i + 1) +
      whereClause(s.where),
    start,
  );
  const filters = (q.filters || []).map((f) =>
    "holds" in f
      ? `${at(f.at)} holds ${f.holds}`
      : "not_holds" in f
        ? `${at(f.at)} doesn’t hold ${f.not_holds}`
        : `${at(f.at)} breaks ${f.violates}`,
  );
  const r = q.return;
  const returns =
    "rows" in r
      ? [
          `Rows: ${r.rows.columns.map(col).join(", ")}`,
          ...(r.rows.order_by
            ? [
                `sorted by ${col(r.rows.order_by)}${r.rows.order_by.desc ? ", highest first" : ""}`,
              ]
            : []),
          ...(r.rows.limit !== undefined ? [`at most ${r.rows.limit}`] : []),
        ].join(" · ")
      : "count" in r
        ? `Count of distinct ${at(r.count.distinct_at ?? last)}`
        : "group_count" in r
          ? `Count by ${periodOf(r.group_count)}${at(r.group_count.at)}.${r.group_count.prop}` +
            (r.group_count.limit !== undefined
              ? ` · top ${r.group_count.limit}`
              : "")
          : `${AGGREGATE_FN[r.aggregate.fn]} of ${col(r.aggregate)}` +
            (r.aggregate.group_by
              ? ` by ${periodOf(r.aggregate.group_by)}${col(r.aggregate.group_by)}`
              : "");
  return { path, filters, returns };
}

// ---------------------------------------------------------------- answers

/**
 * Model text as plain text: HTML tags and Markdown images go, a Markdown
 * link keeps only its words, and emphasis and code marks go. The page never
 * renders model text as anything but text; this keeps markup from showing
 * as noise.
 *
 * @example
 * plainText('<b>Paid</b> ![x](https://e.com/x.png) [see](https://e.com) **now**'); // "Paid see now"
 */
export function plainText(text: string): string {
  return text
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/<\/?[a-zA-Z][^>]*>/g, "")
    .replace(/\*\*|__|`/g, "")
    .replace(/^[ \t]*#{1,6}[ \t]+/gm, "")
    .replace(/[ \t]{2,}/g, " ")
    .trim();
}

/** A run of an answer: text, or a citation chip by its number (from 1). */
export type AnswerPart = { text: string } | { cite: number };
/** A block shown, by `at`, its index among the answer's blocks. */
export type AnswerBlock = { at: number } & (
  | { kind: "para"; parts: AnswerPart[] }
  | { kind: "list"; items: AnswerPart[][] }
);
export type AnswerView = {
  blocks: AnswerBlock[];
  // The citations the text cites, numbered by first use.
  sources: { n: number; citation: AskCitation }[];
};

const MARKER = /\[(c\d+)\]/g;

/**
 * An answer's blocks as plain text and citation chips. Markers become chips
 * numbered by first use; a marker no citation resolves is dropped, and so is
 * every bit of markup (plainText). A block left with nothing to show is
 * left out; each block shown keeps its index (`at`), which visuals follow.
 *
 * @example
 * const v = answerView([{ para: "Globex [c2] signed [c1]." }], [
 *   { marker: "c1", evidence_id: "e1", target: { entity: { type: "Contract", id: "msa" } } },
 *   { marker: "c2", evidence_id: "e2", target: { entity: { type: "Customer", id: "cus_1" } } },
 * ]);
 * v.blocks[0]; // { at: 0, kind: "para", parts: [{ text: "Globex" }, { cite: 1 }, { text: "signed" }, { cite: 2 }, { text: "." }] }
 */
export function answerView(
  blocks: readonly AskBlock[],
  citations: readonly AskCitation[],
): AnswerView {
  const byMarker = new Map(citations.map((c) => [c.marker, c]));
  const numbers = new Map<string, number>();
  const parts = (text: string): AnswerPart[] =>
    text.split(MARKER).flatMap((piece, i): AnswerPart[] => {
      if (i % 2 === 1) {
        if (!byMarker.has(piece)) return [];
        if (!numbers.has(piece)) numbers.set(piece, numbers.size + 1);
        return [{ cite: numbers.get(piece)! }];
      }
      const t = plainText(piece);
      return t ? [{ text: t }] : [];
    });
  const view = blocks.flatMap((b, at): AnswerBlock[] => {
    if ("para" in b) {
      const p = parts(b.para);
      return p.length ? [{ at, kind: "para", parts: p }] : [];
    }
    const items = b.list.map(parts).filter((p) => p.length);
    return items.length ? [{ at, kind: "list", items }] : [];
  });
  return {
    blocks: view,
    sources: [...numbers].map(([marker, n]) => ({
      n,
      citation: byMarker.get(marker)!,
    })),
  };
}

// ---------------------------------------------------------------- citations

/** What a page knows to name and link a citation. */
export type CitationContext = {
  ontologyId: string;
  // The load the question asked about: links read it.
  loadId: string;
  // Whether a type of the load's version is keyed; undefined if it doesn't know it.
  keyed: (type: string) => boolean | undefined;
  docName: (docId: string) => string;
  // A document's origin, once read: its connector's kind and name (an
  // upload's: "upload" and its set's name) and its page at the source.
  docSource?: (docId: string) => DocSource | undefined;
  // A source id's table, once named, and its page in Data: a synced table,
  // or a table file of a document set; `kind` its connector's ("upload"
  // for a file).
  table: (
    source: string,
  ) =>
    | { to: string; table: string; connector: string; kind?: string }
    | undefined;
  // An entity's name: as its page names it, else as the question's steps
  // tell it (knownOf).
  name: (r: EntityRef) => string;
  // A result citation's words: the step that recorded it (resultLabel).
  result: (evidenceId: string) => string;
  // The question's load is read through source grants: a rule break and a
  // People enrichment profile have no page there (theirs read the database
  // and the load's jobs), so each opens the step it came from.
  shared?: true;
};

/** `relation:co_signed` as "co signed". */
const predText = (pred: string) =>
  pred.slice(pred.indexOf(":") + 1).replace(/_/g, " ");

/**
 * A citation in words, for its chip's name and the sources list.
 *
 * @example
 * citationText({ quote: { doc_id: "d1", section: 0, start: 4, end: 9 } }, { docName: () => "contract.md" } as never); // "Quote in contract.md"
 * citationText({ entity: { type: "Order", id: "ord 2" } }, { name: () => "ORD-2" } as never); // "Order ORD-2"
 * citationText({ row: { source: "foundry_enrichment", mapping: "enrichment_people", row_key: "" } }, {} as never); // "A People enrichment profile"
 * citationText({ version: { tx: "01J…", at: "2026-10-03T09:14:07Z", of: { record: { constraint: "must_sign", key: "9f2c" } } } }, {} as never); // "As recorded Oct 3, 2026, 09:14 AM UTC: a break of must_sign" (en-US)
 * citationText({ version: { tx: "01J…", at: "2026-10-03T09:14:07Z", of: { record: { constraint: "must_sign", key: "9f2c" } }, valid: { from: "2026-03-04T00:00:00Z", day: "2026-03-03" } } }, {} as never); // "As recorded Oct 3, 2026, 09:14 AM UTC · Valid from Mar 3, 2026: a break of must_sign" (en-US)
 */
export function citationText(t: CitationTarget, ctx: CitationContext): string {
  const ref = (r: EntityRef) => refText(r, ctx);
  if ("entity" in t) return ref(t.entity);
  if ("fact" in t)
    return `${ref(t.fact.subject)} ${t.fact.link} ${ref(t.fact.object)}`;
  if ("derived" in t && t.derived.pred.startsWith("violation:"))
    return `A break of ${t.derived.pred.slice("violation:".length)}: ${t.derived.args.map(ref).join(", ")}`;
  if ("derived" in t)
    return `${predText(t.derived.pred)}: ${t.derived.args.map(ref).join(", ")} (derived)`;
  // A profile the load's People enrichment found, which Ask cites without
  // its id.
  if ("row" in t && t.row.source === ENRICHMENT_SOURCE)
    return "A People enrichment profile";
  if ("row" in t) {
    const table = ctx.table(t.row.source);
    return `${table ? `${table.connector} · ${table.table}` : "A table"} row ${t.row.row_key}`;
  }
  if ("quote" in t) return `Quote in ${ctx.docName(t.quote.doc_id)}`;
  if ("violation" in t) return `A break of ${t.violation.constraint}`;
  if ("version" in t) {
    const of = t.version.of;
    const subject =
      "prop" in of
        ? `the ${of.prop.prop} of ${ref(of.prop.entity)}`
        : "record" in of
          ? `a break of ${of.record.constraint}`
          : citationText(of, ctx);
    // The engine's times in UTC, named, so when it was recorded and when it
    // held read alike; a source's day as that day, not the midnight after it
    // that `from` is.
    const utc = (time: string) => formatDate(time, true, { zone: "UTC" });
    const valid = t.version.valid;
    const when = valid
      ? ` · Valid from ${valid.day ? formatDate(valid.day, false) : utc(valid.from)}${valid.to ? ` until ${utc(valid.to)}` : ""}`
      : "";
    return `As recorded ${utc(t.version.at)}${when}: ${subject}`;
  }
  return ctx.result(t.result.evidence_id);
}

/**
 * Where a citation opens: an entity's page (a fact its subject's Facts, a
 * derived fact its first entity's Derived, and a live rule break, derived
 * `violation:<c>`, its first entity's Needs review), a document at the
 * quoted span, the row's table (synced, or a file; a People enrichment
 * profile: the load that applied it), or the load's rule breaks of the
 * constraint from the cited record, each reading the question's load. A
 * recorded version opens its subject as the load holds it now (a prop its
 * entity, a fact its subject's Facts); a version of a violation record
 * opens nothing, since the load may no longer hold that record. A query's
 * result opens in the page (undefined), as does an entity of a type the
 * version doesn't know, and, read through source grants (`shared`), a rule
 * break or a People enrichment profile.
 */
export function citationHref(
  t: CitationTarget,
  ctx: CitationContext,
): string | undefined {
  const o = ctx.ontologyId;
  const entity = (r: EntityRef, tab?: string) => {
    const keyed = ctx.keyed(r.type);
    if (keyed === undefined) return undefined;
    const e = entityId(
      keyed ? { type: r.type, key: r.id } : { type: r.type, name: r.id },
    );
    return withLoad(ontologyPaths.entity(o, e, tab), ctx.loadId);
  };
  if ("entity" in t) return entity(t.entity);
  if ("fact" in t) return entity(t.fact.subject, "facts");
  if ("derived" in t)
    return (
      t.derived.args[0] &&
      entity(
        t.derived.args[0],
        t.derived.pred.startsWith("violation:") ? "reviews" : "derived",
      )
    );
  if ("violation" in t)
    return ctx.shared
      ? undefined
      : ontologyPaths.loadRuleBreaks(
          o,
          ctx.loadId,
          t.violation.constraint,
          t.violation.key,
        );
  if ("row" in t && t.row.source === ENRICHMENT_SOURCE)
    return ctx.shared ? undefined : ontologyPaths.load(o, ctx.loadId);
  if ("row" in t) {
    return ctx.table(t.row.source)?.to;
  }
  if ("quote" in t)
    return withLoad(
      ontologyPaths.document(o, t.quote.doc_id, undefined, t.quote),
      ctx.loadId,
    );
  if ("version" in t) {
    const of = t.version.of;
    if ("record" in of) return undefined;
    return citationHref("prop" in of ? { entity: of.prop.entity } : of, ctx);
  }
  return undefined;
}

// ---------------------------------------------------------------- sources

/** Where a cited document comes from (CitationContext.docSource). */
export type DocSource = {
  // A connector's kind ("notion"), or "upload".
  kind: string;
  // The connector's name, or an upload's set's.
  app: string;
  // Its page at the source: https only, else none.
  url?: string;
};

/**
 * What a source card shows first: a connector's logo (its kind, or
 * "upload"), or the mark of what the load holds.
 */
export type SourceMark =
  | { logo: string }
  | {
      icon: "entity" | "fact" | "derived" | "rule" | "history" | "result";
    };

/** A cited source as its card and its chip's preview name it. */
export type SourceCard = {
  mark: SourceMark;
  // The app it comes from, or the kind of record: "Notion", "Customer".
  app: string;
  // What it is: a page's title, a table, an entity's name.
  title: string;
  // Its page at the source (a connector's document's), https only.
  url?: string;
};

/**
 * A citation as a source card: a quote by its document and the app it came
 * from, a row by its table and connection, and what the load holds (an
 * entity, a fact, a derived fact, a rule break, a recorded version, a
 * query's result) by its type or kind and its words (citationText).
 *
 * @example
 * sourceCard({ quote: { doc_id: "d1", section: 0, start: 0, end: 4 } }, { docName: () => "Offsite plan", docSource: () => ({ kind: "notion", app: "Notion", url: "https://notion.so/p" }) } as never);
 * // { mark: { logo: "notion" }, app: "Notion", title: "Offsite plan", url: "https://notion.so/p" }
 * sourceCard({ entity: { type: "Customer", id: "cus_1" } }, { name: () => "Globex" } as never);
 * // { mark: { icon: "entity" }, app: "Customer", title: "Globex" }
 */
export function sourceCard(
  t: CitationTarget,
  ctx: CitationContext,
): SourceCard {
  if ("quote" in t) {
    const s = ctx.docSource?.(t.quote.doc_id);
    return {
      mark: { logo: s?.kind || "upload" },
      app: s?.app || "Documents",
      title: ctx.docName(t.quote.doc_id),
      ...(s?.url && /^https:\/\//.test(s.url) ? { url: s.url } : {}),
    };
  }
  if ("row" in t && t.row.source === ENRICHMENT_SOURCE)
    return {
      mark: { icon: "entity" },
      app: "People enrichment",
      title: "A profile",
    };
  if ("row" in t) {
    const table = ctx.table(t.row.source);
    return table
      ? {
          mark: { logo: table.kind || "upload" },
          app: table.connector,
          title: `${table.table} · ${t.row.row_key}`,
        }
      : {
          mark: { logo: "upload" },
          app: "A table",
          title: `Row ${t.row.row_key}`,
        };
  }
  if ("entity" in t)
    return {
      mark: { icon: "entity" },
      app: t.entity.type,
      title: ctx.name(t.entity),
    };
  // A fact by its ends' names and its link in words: the card's app is the
  // subject's type already.
  if ("fact" in t)
    return {
      mark: { icon: "fact" },
      app: t.fact.subject.type,
      title: `${ctx.name(t.fact.subject)} ${t.fact.link.replace(/_/g, " ").toLowerCase()} ${ctx.name(t.fact.object)}`,
    };
  if ("derived" in t)
    return t.derived.pred.startsWith("violation:")
      ? {
          mark: { icon: "rule" },
          app: "Rule break",
          title: citationText(t, ctx),
        }
      : {
          mark: { icon: "derived" },
          app: "Derived",
          title: citationText(t, ctx),
        };
  if ("violation" in t)
    return {
      mark: { icon: "rule" },
      app: "Rule break",
      title: t.violation.constraint,
    };
  if ("version" in t)
    return {
      mark: { icon: "history" },
      app: "History",
      title: citationText(t, ctx),
    };
  return {
    mark: { icon: "result" },
    app: "Query result",
    title: ctx.result(t.result.evidence_id),
  };
}

/**
 * A run of an answer as the page shows it: text, or the citations cited
 * side by side, as one chip.
 */
export type AnswerRun = { text: string } | { cites: number[] };

/**
 * An answer's parts with citations side by side (no text between them)
 * joined into one chip's run, each number once.
 *
 * @example
 * groupCites([{ text: "Globex" }, { cite: 1 }, { cite: 2 }, { text: "." }, { cite: 1 }]);
 * // [{ text: "Globex" }, { cites: [1, 2] }, { text: "." }, { cites: [1] }]
 */
export function groupCites(parts: readonly AnswerPart[]): AnswerRun[] {
  return parts.reduce<AnswerRun[]>((runs, p) => {
    const last = runs[runs.length - 1];
    if (!("cite" in p)) return [...runs, p];
    if (last && "cites" in last)
      return [
        ...runs.slice(0, -1),
        {
          cites: last.cites.includes(p.cite)
            ? last.cites
            : [...last.cites, p.cite],
        },
      ];
    return [...runs, { cites: [p.cite] }];
  }, []);
}

/**
 * A chip's words: its first source's app, and how many more it cites.
 *
 * @example
 * chipLabel([{ app: "Notion" }, { app: "Slack" }] as never); // "Notion +1"
 * chipLabel([{ app: "Customer" }] as never); // "Customer"
 */
export const chipLabel = (cards: readonly Pick<SourceCard, "app">[]) =>
  `${cards[0]?.app ?? "Source"}${cards.length > 1 ? ` +${cards.length - 1}` : ""}`;

/**
 * An answer as text to copy: its paragraphs, and its lists as "- " lines,
 * a blank line between blocks, without citation chips.
 *
 * @example
 * answerCopy([{ at: 0, kind: "para", parts: [{ text: "Globex" }, { cite: 1 }, { text: "signed." }] }, { at: 1, kind: "list", items: [[{ text: "One" }], [{ text: "Two" }]] }]);
 * // "Globex signed.\n\n- One\n- Two"
 */
export function answerCopy(blocks: readonly AnswerBlock[]): string {
  const line = (parts: readonly AnswerPart[]) =>
    parts
      .flatMap((p) => ("text" in p ? [p.text] : []))
      .reduce(
        (s, t) => (s && !/^[.,;:!?)’”]/.test(t) ? `${s} ${t}` : s + t),
        "",
      );
  return blocks
    .map((b) =>
      b.kind === "para"
        ? line(b.parts)
        : b.items.map((item) => `- ${line(item)}`).join("\n"),
    )
    .join("\n\n");
}

// ---------------------------------------------------------------- questions

/** The WFE's limit on a question, in characters (code points). */
export const MAX_QUESTION = 4000;

/** A result of one status. */
export type Ended<S extends AskResult["status"]> = Extract<
  AskResult,
  { status: S }
>;

/** A question as the page shows it. */
export type QuestionView =
  // Queued while the month's money can't hold its reservation (metered).
  | { kind: "waiting" }
  // Queued, and the backend's words why it waits: a workspace limit holds it
  // back ("waiting: …", said without that prefix), or, with no attempt
  // counted, an attempt was given back before the agent began.
  | { kind: "held"; error: string }
  | { kind: "queued" }
  // An attempt failed (`error` says why) and the worker will try again.
  | { kind: "retrying"; error: string }
  | { kind: "running" }
  | { kind: "answered"; result: Ended<"answered"> }
  | { kind: "cannot_answer"; result: Ended<"cannot_answer"> }
  | { kind: "budget_exhausted"; result: Ended<"budget_exhausted"> }
  | { kind: "failed"; error: string; result?: AskResult }
  | { kind: "cancelled" };

/** Millionths of a dollar as a number, 0 when unset or unreadable. */
const micros = (s?: string) => Number(s || 0) || 0;

/**
 * Whether the month's questions budget can't hold another question's
 * reservation: a queued question then waits. Never on an unmetered budget
 * (no month's budget binds its questions), nor on a month of 0, whose spend
 * says nothing: a grantee's with no budget of its own, or one that refuses
 * every question as it is asked.
 *
 * @example
 * budgetFull({ monthlyUsdMicros: "1000000", spentUsdMicros: "900000", questionUsdMicros: "500000" }); // true
 * budgetFull({ unmetered: true, monthlyUsdMicros: "0", questionUsdMicros: "500000" }); // false
 */
export function budgetFull(b?: QuestionBudget | null): boolean {
  if (!b || b.unmetered || !micros(b.monthlyUsdMicros)) return false;
  return (
    micros(b.spentUsdMicros) +
      micros(b.reservedUsdMicros) +
      micros(b.questionUsdMicros) >
    micros(b.monthlyUsdMicros)
  );
}

/**
 * What a question's row says: queued (held back by a limit, its `error`
 * saying which; waiting for the month's budget, on a metered one; or for
 * another attempt after one failed), running, or how it ended. The
 * engine's result decides an ended one's kind, so a budget stop the backend
 * records as failed shows as one, and a failure says the engine's reason:
 * a model failure but a refusal in the WFE's words, which say what failed
 * (a provider still busy after retries, a request Helix's Claude rejected,
 * Helix's model account) or, for a workspace's own provider, name it and
 * what an owner can do.
 */
export function questionView(
  q: FoundryQuestion,
  budget?: QuestionBudget | null,
): QuestionView {
  switch (q.status) {
    case "queued":
      // A limit that holds it back is why it waits now, after a retry too.
      if ((q.attempts || 0) > 0 && !q.error?.startsWith("waiting: "))
        return {
          kind: "retrying",
          error: sentence(q.error || "the last attempt stopped"),
        };
      if (q.error)
        return {
          kind: "held",
          error: sentence(q.error.replace(/^waiting: /, "")),
        };
      return budgetFull(budget) ? { kind: "waiting" } : { kind: "queued" };
    case "running":
      return { kind: "running" };
    case "cancelled":
      return { kind: "cancelled" };
  }
  const result = q.resultJson ? parseAskResult(q.resultJson) : undefined;
  if (result?.status === "answered") return { kind: "answered", result };
  if (result?.status === "cannot_answer")
    return { kind: "cannot_answer", result };
  if (result?.status === "budget_exhausted")
    return { kind: "budget_exhausted", result };
  if (result?.status === "failed")
    return {
      kind: "failed",
      error:
        (MODEL_FAILURES.has(result.reason) ||
          result.reason === "model_failed") &&
        q.error
          ? sentence(q.error)
          : FAILURE_TEXT[result.reason],
      result,
    };
  return {
    kind: "failed",
    error: q.error
      ? sentence(q.error)
      : q.status === "answered" || q.status === "cannot_answer"
        ? "Its answer couldn’t be read."
        : "It stopped before answering.",
  };
}

/** Whether a question (or its events' page) is queued or running. */
export const isLiveQuestion = (q?: { status?: QuestionStatus } | null) =>
  q?.status === "queued" || q?.status === "running";

/**
 * What a question was asked about (its `focusJson`), or undefined for none
 * or JSON that isn't an EntityRef.
 *
 * @example
 * questionFocus({ id: "q1", focusJson: '{"type":"Customer","id":"cus_1"}' }); // { type: "Customer", id: "cus_1" }
 * questionFocus({ id: "q2" }); // undefined
 */
export const questionFocus = (q: FoundryQuestion): EntityRef | undefined =>
  q.focusJson ? entityRef(json(q.focusJson)) : undefined;

/**
 * The day a question is answered as of (its `validAt`, YYYY-MM-DD), or
 * undefined for one answered as of when it was asked, or a value that isn't
 * a day. A thread's follow-ups are asked as of its last question's day.
 *
 * @example
 * questionValidAt({ id: "q1", validAt: "2026-03-01" }); // "2026-03-01"
 * questionValidAt({ id: "q2" }); // undefined
 * questionValidAt({ id: "q3", validAt: "March" }); // undefined
 */
export const questionValidAt = (
  q: Pick<FoundryQuestion, "validAt"> | undefined,
): string | undefined =>
  q?.validAt && /^\d{4}-\d{2}-\d{2}$/.test(q.validAt) ? q.validAt : undefined;

/**
 * Today in UTC, YYYY-MM-DD: the latest day a question may be asked as of
 * (the backend refuses a later one).
 *
 * @example
 * todayUtc(new Date("2026-11-18T23:30:00-05:00")); // "2026-11-19"
 */
export const todayUtc = (now = new Date()): string =>
  now.toISOString().slice(0, 10);

/** Questions of one thread, oldest first. */
export type Thread = {
  id: string;
  questions: FoundryQuestion[];
  // When its newest question was asked.
  last: string;
  live: boolean;
};

/**
 * Questions grouped by thread, the thread with the newest question first.
 * A question without a thread is a thread of its own.
 */
export function threadsOf(questions: readonly FoundryQuestion[]): Thread[] {
  const byThread = new Map<string, FoundryQuestion[]>();
  for (const q of questions) {
    const t = q.threadId || q.id;
    byThread.set(t, [...(byThread.get(t) || []), q]);
  }
  return [...byThread]
    .map(([id, qs]) => {
      const sorted = [...qs].sort((a, b) =>
        (a.createdAt || "").localeCompare(b.createdAt || ""),
      );
      return {
        id,
        questions: sorted,
        last: sorted[sorted.length - 1]!.createdAt || "",
        live: sorted.some(isLiveQuestion),
      };
    })
    .sort((a, b) => b.last.localeCompare(a.last));
}

/**
 * A question a new thread may start from, and on a version with subgraphs
 * the subgraph whose competency questions it is (shown as its Tag).
 */
export type AskSuggestion = { question: string; subgraph?: string };

/**
 * Up to four questions a new thread may start from: an agent draft's
 * competency questions, the ones it was drafted to answer, each once. None
 * for a Definition v1 or a version not read. On a version with subgraphs
 * they follow the scope `choice`: routed (auto), one of each subgraph's in
 * turn, in name order; picked, one of each picked subgraph's in turn; each
 * with its subgraph, the questions a subgraph's view of the draft holds
 * (subgraphs.viewBundle). Asked of every subgraph, with no choice (a page
 * without the scope control), or on a version without subgraphs, the
 * draft's own, with none.
 *
 * @example
 * askSuggestions({ id: "v1", format: "ONTOLOGY_FORMAT_FOUNDRY_V1" }); // []
 * askSuggestions(undefined); // []
 */
export function askSuggestions(
  v?: OntologyVersion | null,
  choice?: ScopeChoice,
): AskSuggestion[] {
  if (!v || versionFormat(v) !== "agent_bundle") return [];
  const bundle = readAgentBundle(v.definition),
    layout = bundle.layout;
  const asked = (b: AgentBundle) =>
    b.competency.map((c) => c.question.trim()).filter(Boolean);
  if (layout.kind === "whole" || !choice || choice.kind === "all")
    return [...new Set(asked(bundle))]
      .slice(0, 4)
      .map((question) => ({ question }));
  const lists = (
    choice.kind === "pick"
      ? choice.subgraphs
      : layout.subgraphs.map((s) => s.name)
  ).flatMap((raw) => {
    const name = subgraphs.subgraphName(raw);
    return name && layout.subgraphs.some((s) => s.name === name)
      ? [
          {
            subgraph: name as string,
            questions: asked(subgraphs.viewBundle(bundle, name)),
          },
        ]
      : [];
  });
  // Round by round: each subgraph's next question, then a question once,
  // with the first subgraph that offered it.
  const rounds = Math.max(0, ...lists.map((l) => l.questions.length));
  const inTurn = Array.from({ length: rounds }, (_, r) =>
    lists.flatMap(({ subgraph, questions }) => {
      const question = questions[r];
      return question === undefined ? [] : [{ question, subgraph }];
    }),
  ).flat();
  return inTurn
    .filter((s, i) => inTurn.findIndex((t) => t.question === s.question) === i)
    .slice(0, 4);
}

/**
 * The questions a load's first reader may ask with one click, and where they
 * came from (for analytics): the version's competency questions
 * (askSuggestions), else a few any load of its schema answers: how many of
 * each type it holds, then which entities have the most of another type
 * linked to them, for its most linked types first (at most four in all).
 * Undefined for a version not read, or one without a type.
 *
 * @example
 * startQuestions({ id: "v", format: "ONTOLOGY_FORMAT_FOUNDRY_V1", definition: { entities: [{ name: "Customer" }, { name: "Invoice" }], relationships: [{ name: "billed_to", from: "Invoice", to: "Customer" }] } });
 * // { source: "schema", questions: ["How many records of each type does this load hold?", "Which Customer records have the most Invoice records linked to them?"] }
 * startQuestions(undefined); // undefined
 */
export function startQuestions(
  v?: OntologyVersion | null,
): { source: "competency" | "schema"; questions: string[] } | undefined {
  if (!v) return undefined;
  const competency = askSuggestions(v).map((s) => s.question);
  if (competency.length) return { source: "competency", questions: competency };
  const graph =
      versionFormat(v) === "agent_bundle"
        ? agentGraph(readAgentBundle(v.definition))
        : foundryGraph(readFoundry(v.definition)),
    ranked = byDegree(graph).map((n) => n.name);
  if (!ranked.length) return undefined;
  const rank = (type: string) => ranked.indexOf(type);
  const linked = graph.edges
    .filter((e) => e.from !== e.to && rank(e.from) >= 0 && rank(e.to) >= 0)
    .sort((a, b) => rank(a.to) - rank(b.to) || rank(a.from) - rank(b.from))
    .map(
      (e) =>
        `Which ${e.to} records have the most ${e.from} records linked to them?`,
    );
  return {
    source: "schema",
    questions: [
      ...new Set([
        "How many records of each type does this load hold?",
        ...(linked.length
          ? linked
          : [`How many ${ranked[0]} records are there?`]),
      ]),
    ].slice(0, 4),
  };
}

// ---------------------------------------------------------------- scopes

/**
 * Where a question of a version with subgraphs reads, as the Analyst's
 * control holds it: routed (auto), only some subgraphs (the UI picks one; a
 * thread an agent asked through the MCP may hold several), or all.
 */
export type ScopeChoice =
  | { kind: "auto" }
  | { kind: "pick"; subgraphs: readonly [string, ...string[]] }
  | { kind: "all" };

/**
 * The scope a question was sent (FoundryQuestion.scope) as a choice, or
 * undefined when it was sent none, or what it holds isn't one scope (a pick
 * without a name among them).
 *
 * @example
 * questionScope({ id: "q1", scope: { pick: { subgraphs: ["billing"] } } }); // { kind: "pick", subgraphs: ["billing"] }
 * questionScope({ id: "q2" }); // undefined: it read where its thread did
 */
export function questionScope(
  q: Pick<FoundryQuestion, "scope">,
): ScopeChoice | undefined {
  const scope: unknown = q.scope;
  if (!isRecord(scope) || Object.keys(scope).length !== 1) return undefined;
  if (isRecord(scope.auto)) return { kind: "auto" };
  if (isRecord(scope.all)) return { kind: "all" };
  const pick = isRecord(scope.pick) ? scope.pick.subgraphs : undefined;
  const [first, ...rest] = Array.isArray(pick)
    ? pick.filter((n): n is string => typeof n === "string" && !!n)
    : [];
  return first === undefined
    ? undefined
    : { kind: "pick", subgraphs: [first, ...rest] };
}

/**
 * What the next question of a thread reads when its control isn't changed
 * (it is sent no scope), as the ask worker resolves it (resolveScope, the
 * build spec's rows 1 and 3 to 6): the control's initial value. `questions`
 * are the thread's, in any order; `split` the subgraphs of the version the
 * next question reads (the load's), empty for a version without them, which
 * reads everything (null: no control). For someone who reads part of the
 * load through grants, `split` is the subgraphs they are told of, those
 * their subgraph grants give anything of: they pick among those, so a pick
 * of any other (a grant lost since) routes, as the worker routes it.
 *
 * The newest question that was sent a scope, or whose result recorded one
 * parseScopeRecord reads, decides (others, queued or from before scopes,
 * are skipped): all stays all; a pick stays that pick while `split` has
 * every name it names, else routes (from them), a
 * recorded pick being its pinned names, or its base when it pinned none (a
 * pick of the base, which the engine records as base); auto
 * or a recorded route routes. With no such question, it routes. Choosing
 * subgraphs being off (rule 2: every question reads all) is the control's
 * to hide, so isn't asked here.
 *
 * @example
 * threadScope([], ["billing", "core"]); // { kind: "auto" }
 * threadScope([{ id: "q1", createdAt: "2026-12-01T10:00:00Z", scope: { all: {} } }], ["billing", "core"]); // { kind: "all" }
 * threadScope([{ id: "q1", scope: { all: {} } }], []); // null: a version without subgraphs
 */
export function threadScope(
  questions: readonly FoundryQuestion[],
  split: readonly string[],
): ScopeChoice | null {
  if (!split.length) return null;
  // As the worker's pickOf: the names the asker may still pick, each once.
  const pickOf = (names: readonly string[]): ScopeChoice => {
    const [first, ...rest] = [
      ...new Set(names.filter((n) => split.includes(n))),
    ];
    return first === undefined || rest.length + 1 < names.length
      ? { kind: "auto" }
      : { kind: "pick", subgraphs: [first, ...rest] };
  };
  return (
    [...questions]
      // Newest first, as the worker reads them: by (createdAt, id).
      .sort(
        (a, b) =>
          (b.createdAt || "").localeCompare(a.createdAt || "") ||
          b.id.localeCompare(a.id),
      )
      .map((q): ScopeChoice | undefined => {
        const sent = questionScope(q);
        if (sent) return sent.kind === "pick" ? pickOf(sent.subgraphs) : sent;
        const result = q.resultJson ? json(q.resultJson) : undefined;
        const record = isRecord(result) ? parseScopeRecord(result.scope) : null;
        switch (record?.mode) {
          case "all":
            return { kind: "all" };
          case "only": {
            // The engine records a pin of the base as base alone: it is
            // still that pick. A record with no pin opened only base (an
            // only record's opens are base or pinned), so it is every open.
            const pinned = record.opened.flatMap((o) =>
              o.by === "pinned" ? [o.subgraph] : [],
            );
            return pickOf(
              pinned.length ? pinned : record.opened.map((o) => o.subgraph),
            );
          }
          case "route":
            return { kind: "auto" };
          default:
            return undefined;
        }
      })
      .find((c) => c !== undefined) ?? { kind: "auto" }
  );
}

/**
 * The subgraphs a question read, as its page names them: those opened for
 * it in the order they were, then the base (every other subgraph uses it),
 * each once.
 */
export const readNames = (record: AskScopeRecord): string[] => [
  ...new Set([
    ...record.opened.flatMap((o) => (o.by === "base" ? [] : [o.subgraph])),
    ...record.opened.flatMap((o) => (o.by === "base" ? [o.subgraph] : [])),
  ]),
];

/**
 * A Tag under an answer: a subgraph it read, that its own words named one
 * it read, that it widened, or that it read every one.
 */
export type ScopeTag =
  | { kind: "subgraph"; subgraph: string; label: string }
  | { kind: "named"; label: "Named in the question" }
  | { kind: "widened"; label: "Widened" }
  | { kind: "all"; label: "All subgraphs" };

/**
 * The Tags of where a question read (its result's scope): one per subgraph
 * it opened (readNames' order), Named in the question once any was opened
 * by `question` (the engine opened it before the first step because the
 * question's words named it), and Widened once any was opened by `widen`;
 * one All subgraphs for a question asked of every subgraph. None without a
 * record (a version without subgraphs, an earlier contract, a malformed
 * one).
 *
 * @example
 * scopeTags({ mode: "route", opened: [{ subgraph: "core", by: "base" }, { subgraph: "billing", by: "widen" }], unopened: [], ignored: [] }).map((t) => t.label);
 * // ["billing", "core", "Widened"]
 * scopeTags({ mode: "route", opened: [{ subgraph: "core", by: "base" }, { subgraph: "billing", by: "question" }], unopened: [], ignored: [] }).map((t) => t.label);
 * // ["billing", "core", "Named in the question"]
 * scopeTags({ mode: "all", opened: [{ subgraph: "core", by: "base" }, { subgraph: "billing", by: "all" }] }).map((t) => t.label); // ["All subgraphs"]
 * scopeTags(undefined); // []
 */
export function scopeTags(record?: AskScopeRecord | null): ScopeTag[] {
  if (!record) return [];
  if (record.mode === "all") return [{ kind: "all", label: "All subgraphs" }];
  const by = (why: AskRouteBy) =>
    record.mode === "route" && record.opened.some((o) => o.by === why);
  return [
    ...readNames(record).map(
      (subgraph): ScopeTag => ({ kind: "subgraph", subgraph, label: subgraph }),
    ),
    ...(by("question")
      ? [{ kind: "named", label: "Named in the question" } as const]
      : []),
    ...(by("widen") ? [{ kind: "widened", label: "Widened" } as const] : []),
  ];
}

/**
 * A question's scope in a line: what it was asked with (`choice`) and, when
 * it routed, what it read (its record).
 *
 * @example
 * scopeLine({ kind: "auto" }, { mode: "route", opened: [{ subgraph: "core", by: "base" }, { subgraph: "billing", by: "route" }], unopened: [], ignored: [] }); // "Auto · billing, core"
 * scopeLine({ kind: "pick", subgraphs: ["billing"] }); // "Only billing"
 * scopeLine({ kind: "all" }); // "All subgraphs"
 */
export function scopeLine(
  choice: ScopeChoice,
  record?: AskScopeRecord | null,
): string {
  switch (choice.kind) {
    case "all":
      return "All subgraphs";
    case "pick":
      return `Only ${choice.subgraphs.join(", ")}`;
    case "auto": {
      const read = record?.mode === "route" ? readNames(record) : [];
      return read.length ? `Auto · ${read.join(", ")}` : "Auto";
    }
  }
}

/**
 * Where a `not_opened` question looked, in a sentence, after its label
 * (CANNOT_ANSWER_LABELS.not_opened): the subgraphs it read. Undefined
 * without a record that names them, or for one asked of every subgraph.
 *
 * @example
 * notFoundIn({ mode: "only", opened: [{ subgraph: "core", by: "base" }, { subgraph: "billing", by: "pinned" }], unopened: ["usage"] }); // "Not found in billing and core."
 */
export function notFoundIn(record?: AskScopeRecord | null): string | undefined {
  const read = record && record.mode !== "all" ? readNames(record) : [];
  return read.length ? `Not found in ${andList(read)}.` : undefined;
}

/** Where a question is shown, for searchRest: the Analyst's page, or Founder's. */
export type SearchRestContext = {
  surface: "analyst" | "founder";
  // The ontology's subgraphScopes: choosing subgraphs is on.
  subgraphScopes: boolean;
  // The viewer may ask questions of the ontology.
  canAsk: boolean;
  // The ontology's loads, undefined while they are read.
  loads: readonly Pick<FoundryLoad, "id" | "status">[] | undefined;
};

/**
 * Whether a question offers Search the rest (asking it again of every
 * subgraph, searchRestRequest), and how: `primary` for one not found in
 * what it read (`not_opened`), `secondary` for an answer that left
 * subgraphs unopened. `none` for one asked of every subgraph, a version
 * without subgraphs or an earlier contract (no record), while choosing
 * subgraphs is off, for a viewer who can't ask, a load that can't be asked
 * about (neither ready nor partial, or not in the loads read), and on
 * Founder's page, where Founder asks again itself.
 */
export function searchRest(
  q: FoundryQuestion,
  ctx: SearchRestContext,
): "primary" | "secondary" | "none" {
  if (ctx.surface === "founder" || !ctx.subgraphScopes || !ctx.canAsk)
    return "none";
  const status = ctx.loads?.find((l) => l.id === q.loadId)?.status;
  if (status !== "ready" && status !== "partial") return "none";
  const view = questionView(q);
  if (view.kind !== "answered" && view.kind !== "cannot_answer") return "none";
  const record = view.result.scope;
  if (!record || record.mode === "all") return "none";
  if (view.kind === "cannot_answer")
    return view.result.kind === "not_opened" ? "primary" : "none";
  return record.unopened.length ? "secondary" : "none";
}

/**
 * Search the rest's request: the same question, in its thread, about its
 * load, its focus and its day, asked of every subgraph, with a new client
 * token.
 *
 * @example
 * searchRestRequest({ id: "q2", question: "Which invoices are overdue?", loadId: "l1", threadId: "q1" }, "q1", "t1");
 * // { question: "Which invoices are overdue?", threadId: "q1", loadId: "l1", scope: { all: {} }, clientToken: "t1" }
 */
export function searchRestRequest(
  q: FoundryQuestion,
  thread: string,
  clientToken: string,
): AskQuestionRequest {
  const validAt = questionValidAt(q);
  return {
    question: q.question || "",
    threadId: thread,
    ...(q.loadId ? { loadId: q.loadId } : {}),
    ...(q.focusJson ? { focusJson: q.focusJson } : {}),
    ...(validAt ? { validAt } : {}),
    scope: { all: {} },
    clientToken,
  };
}

/**
 * A question's `scope` to send: the control's choice once the asker changed
 * it, else undefined, so the question keeps its thread's. A change to Auto
 * sends auto, which starts routing afresh.
 *
 * @example
 * scopeRequest({ kind: "auto" }, true); // { auto: {} }
 * scopeRequest({ kind: "pick", subgraphs: ["billing"] }, true); // { pick: { subgraphs: ["billing"] } }
 * scopeRequest({ kind: "all" }, false); // undefined
 */
export function scopeRequest(
  choice: ScopeChoice,
  changed: boolean,
): FoundryQuestionScope | undefined {
  if (!changed) return undefined;
  switch (choice.kind) {
    case "auto":
      return { auto: {} };
    case "pick":
      return { pick: { subgraphs: [...choice.subgraphs] } };
    case "all":
      return { all: {} };
  }
}

/** One choice of the Analyst's scope control; a pick's sits under "Only". */
export type ScopeOption = {
  choice: ScopeChoice;
  label: string;
  group?: "Only";
};

/**
 * The scope control's choices for a version's subgraphs (`names`, in name
 * order): none for a version without them or while choosing them is off
 * (`flagOn`, the ontology's subgraphScopes), so no control; else Auto,
 * All, then each subgraph alone, under Only. Someone who reads part of the
 * load is told only the subgraphs their subgraph grants give anything of,
 * and may pick among those (none, through source grants alone: no
 * control).
 *
 * @example
 * scopeOptions(["billing", "core"], true).map((o) => o.label); // ["Auto", "All subgraphs", "billing", "core"]
 * scopeOptions([], true); // []
 */
export function scopeOptions(
  names: readonly string[],
  flagOn: boolean,
): ScopeOption[] {
  if (!names.length || !flagOn) return [];
  return [
    { choice: { kind: "auto" }, label: "Auto" },
    { choice: { kind: "all" }, label: "All subgraphs" },
    ...names.map(
      (name): ScopeOption => ({
        choice: { kind: "pick", subgraphs: [name] },
        label: name,
        group: "Only",
      }),
    ),
  ];
}

/**
 * The ontology an Ask path is about, or "" for /ask itself, which opens
 * the ontology last opened, for a segment that isn't valid
 * percent-encoding, and for any other path.
 *
 * @example
 * askOntologyId("/ask/ont_acme%20contracts"); // "ont_acme contracts"
 * askOntologyId("/ask"); // ""
 * askOntologyId("/ask/ont%ZZ"); // ""
 * askOntologyId("/explore/ont_1"); // ""
 */
export function askOntologyId(pathname: string): string {
  const m = /^\/ask\/([^/]+)/.exec(pathname);
  if (!m) return "";
  try {
    return decodeURIComponent(m[1]!);
  } catch {
    return "";
  }
}

/** What the Ask page shows. */
export type AskView =
  | { kind: "thread"; id: string }
  | { kind: "new" }
  // A narrow screen's list of threads, where a wide one has its panel.
  | { kind: "threads" };

/**
 * What the Ask page shows, from its URL, the screen and how many threads
 * the list holds (undefined while it's read or when it couldn't be): a
 * thread; a new thread, for `?new` or `?focus`, or by default where the
 * threads are beside it (a wide screen) or there are none; else, on a
 * narrow screen, the threads, which also say why they couldn't be read.
 *
 * @example
 * askView(new URLSearchParams("thread=q1"), true, 3); // { kind: "thread", id: "q1" }
 * askView(new URLSearchParams(""), true, 3); // { kind: "threads" }
 * askView(new URLSearchParams("new=1"), true, 3); // { kind: "new" }
 * askView(new URLSearchParams(""), true, 0); // { kind: "new" }
 * askView(new URLSearchParams(""), false, 3); // { kind: "new" }
 */
export function askView(
  params: URLSearchParams,
  narrow: boolean,
  threads: number | undefined,
): AskView {
  const thread = params.get("thread");
  if (thread) return { kind: "thread", id: thread };
  return !narrow || params.has("new") || params.get("focus") || threads === 0
    ? { kind: "new" }
    : { kind: "threads" };
}

/**
 * The goal a new generation starts from when the ontology can't answer: the
 * question, and what it lacks.
 */
export function draftGoal(
  question: string,
  result: Ended<"cannot_answer">,
): string {
  return [
    `Make the ontology able to answer: “${question.trim()}”`,
    result.gap ? `It lacks: ${plainText(result.gap)}` : "",
    result.reason ? `Why it couldn’t: ${plainText(result.reason)}` : "",
  ]
    .filter(Boolean)
    .join("\n");
}

/**
 * What an owner or admin may draft from a question the ontology can't
 * answer because it declares no such property or link (`kind`
 * undeclared_property or undeclared_relation; any other kind is the data's,
 * not the schema's, so undefined): the button's label, naming the property
 * or link when the gap writes it as code (in backticks, or a snake_case
 * name), and Generate's goal, which says what is missing and why, at most
 * MAX_GOAL characters.
 *
 * @example
 * gapDraft("Who signed it?", { status: "cannot_answer", kind: "undeclared_relation", gap: "A signed_by link from Contract to Person", reason: "No link records it.", queries: [], usage: {} });
 * // { kind: "undeclared_relation", name: "signed_by", label: "Add signed_by to the ontology",
 * //   goal: "Add the signed_by link to the ontology, so it can answer: “Who signed it?”\nWhat’s missing: A signed_by link from Contract to Person\nWhy it couldn’t: No link records it." }
 */
export function gapDraft(
  question: string,
  result: Ended<"cannot_answer">,
):
  | {
      kind: "undeclared_property" | "undeclared_relation";
      name?: string;
      label: string;
      goal: string;
    }
  | undefined {
  const kind = result.kind;
  if (kind !== "undeclared_property" && kind !== "undeclared_relation")
    return undefined;
  const noun = kind === "undeclared_property" ? "property" : "link",
    gap = plainText(result.gap),
    name =
      /`([\w.-]{1,64})`/.exec(result.gap)?.[1] ??
      /\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b/.exec(gap)?.[0];
  const goal = [
    `Add ${name ? `the ${name} ${noun}` : `the missing ${noun}`} to the ontology, so it can answer: “${question.trim()}”`,
    gap ? `What’s missing: ${gap}` : "",
    result.reason ? `Why it couldn’t: ${plainText(result.reason)}` : "",
  ]
    .filter(Boolean)
    .join("\n");
  return {
    kind,
    ...(name ? { name } : {}),
    label: `Add ${name || `the missing ${noun}`} to the ontology`,
    goal: [...goal].slice(0, MAX_GOAL).join(""),
  };
}
