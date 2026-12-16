import type {
  AskRouteBy,
  AskScopeRecord,
  FoundryQuestionScope,
} from "../src/shared/wfe";
import type { Layout } from "../src/web/areas/ontology/subgraphs";
import { contractErrors } from "./agent-contract";

// Where a question of a version split into subgraphs reads, for the mock's
// questions (./routes/questions.ts), in two halves:
//
// - The worker's: resolveScope ports foundry-ask-worker's resolveScope (the
//   build spec's rows 1 to 6), which turns the scope a question was sent, or
//   with none what its thread last said, into the scope the engine is asked
//   with (ask_request.json AskScope).
// - The engine's: Routing is crates/ask's scope as far as the mock's agent
//   needs it. A question reads its version's base (the subgraph every other
//   one reaches through `uses`) and what it opens: before its first step its
//   start (a route's hints and the focused entity's subgraph, a pinned
//   question's subgraphs, or of all every other subgraph), then what the
//   model opens with `open_subgraphs`, routed only. A type is readable when
//   an open subgraph holds it, or uses its subgraph directly and that one
//   exports it. Its record (ask_result.json ScopeRecord) says what it opened,
//   why and what it never did. Every card fits: the mock has no room to run
//   out of.

/** The scope the worker sends the engine (ask_request.json AskScope). */
export type EngineScope =
  | { route: { start: string[] } }
  | { only: string[] }
  | { all: Record<string, never> };

/**
 * A scope as a question was sent it, once the API took it: routed, a pick
 * of 1 to 16 names, sorted and each once, or all (model.QuestionScope).
 */
export type SentScope =
  | { kind: "auto" }
  | { kind: "pick"; subgraphs: readonly [string, ...string[]] }
  | { kind: "all" };

/** What one earlier question of a thread says of where the next one reads. */
export type ThreadRow = {
  scope?: SentScope;
  // Its result's `scope`, as the engine wrote it: anything the contract's
  // ScopeRecord refuses is no record, as DecodeAskScopeRecord refuses it.
  record?: unknown;
};

/** A version split into subgraphs, as ../src/web/areas/ontology/subgraphs reads it. */
export type SplitLayout = Extract<Layout, { kind: "split" }>;

/** The most subgraphs a pick names (model.MaxSubgraphs). */
const MAX_PICK = 16;

/**
 * The scope a question was sent, as the API's questionScopeOf reads it:
 * none (undefined), a scope, or why it is refused, in the API's words. A
 * pick's names are checked for count and repeats here; whether the version
 * declares them is checkPick's.
 *
 * @example
 * sentScope({ pick: { subgraphs: ["usage", "billing"] } }); // { kind: "pick", subgraphs: ["billing", "usage"] }
 * sentScope({}); // { error: "scope is one of auto, pick and all; leave it out to keep the thread's" }
 */
export function sentScope(
  raw: FoundryQuestionScope | undefined | null,
): SentScope | undefined | { error: string } {
  if (raw === undefined || raw === null) return undefined;
  const modes = (["auto", "pick", "all"] as const).filter(
    (m) => typeof raw === "object" && m in raw,
  );
  if (modes.length !== 1)
    return {
      error: `scope is one of auto, pick and all; leave it out to keep the thread's`,
    };
  if (modes[0] !== "pick") return { kind: modes[0]! };
  const names = (raw as { pick?: { subgraphs?: unknown } }).pick?.subgraphs;
  const sorted = Array.isArray(names)
    ? names.filter((n): n is string => typeof n === "string").sort()
    : [];
  const [first, ...rest] = sorted;
  return first === undefined ||
    sorted.length !== (names as unknown[]).length ||
    sorted.length > MAX_PICK ||
    new Set(sorted).size !== sorted.length
    ? { error: `scope.pick names 1 to ${MAX_PICK} subgraphs, each once` }
    : { kind: "pick", subgraphs: [first, ...rest] };
}

/** Whether two sent scopes are one (model.SameQuestionScope): by value. */
export const sameScope = (a?: SentScope, b?: SentScope) =>
  JSON.stringify(a ?? null) === JSON.stringify(b ?? null);

/** A sent scope as the API answers it (FoundryQuestion.scope). */
export const scopeOut = (s: SentScope): FoundryQuestionScope =>
  s.kind === "pick"
    ? { pick: { subgraphs: [...s.subgraphs] } }
    : s.kind === "auto"
      ? { auto: {} }
      : { all: {} };

/** A result's scope as the worker decodes it: null unless the contract's. */
export const recordOf = (x: unknown): AskScopeRecord | null =>
  x !== undefined &&
  x !== null &&
  !contractErrors("ask_result#/$defs/ScopeRecord", x).length
    ? (x as AskScopeRecord)
    : null;

/** Names that split has, in their order, each once (the worker's within). */
const within = (split: readonly string[], names: readonly string[]) => [
  ...new Set(names.filter((n) => split.includes(n))),
];

/**
 * The scope a question is asked with, as foundry-ask-worker's resolveScope
 * gives it: `split` the subgraphs of the version it reads (none for a
 * version without them), `flagOn` foundry.ontology.split_subgraphs,
 * `partial` that its grantee holds part of the load, `thread` its thread's
 * earlier questions it may be told of, newest first.
 *
 * - 1, a version without subgraphs: undefined, no scope;
 * - 2, choosing subgraphs off: all;
 * - 3 to 5, sent auto (a route with no start), a pick (as 6b) or all;
 * - 6, sent none: the newest row sent a scope or holding a record decides:
 *   a pick, the record's pinned names, else its base (6b, 6e): only those the version
 *   has, or a route starting from them once one is gone or the asker holds
 *   part of the load; all (6c, 6f); auto or a recorded route (6d): a route
 *   starting from what that route opened but its base; no such row (6a): a
 *   route with no start.
 *
 * @example
 * resolveScope(["billing", "core"], true, false, undefined, []); // { route: { start: [] } }
 * resolveScope(["billing", "core"], false, false, { kind: "auto" }, []); // { all: {} }
 * resolveScope([], true, false, { kind: "all" }, []); // undefined
 */
export function resolveScope(
  split: readonly string[],
  flagOn: boolean,
  partial: boolean,
  sent: SentScope | undefined,
  thread: readonly ThreadRow[],
): EngineScope | undefined {
  if (!split.length) return undefined;
  if (!flagOn) return { all: {} };
  const pickOf = (names: readonly string[]): EngineScope => {
    const kept = within(split, names);
    return partial || !kept.length || kept.length < names.length
      ? { route: { start: kept } }
      : { only: kept };
  };
  const routed = (record: AskScopeRecord | null): EngineScope => ({
    route: {
      start: within(
        split,
        record?.mode === "route"
          ? record.opened.flatMap((o) => (o.by === "base" ? [] : [o.subgraph]))
          : [],
      ),
    },
  });
  const decide = (
    scope: SentScope | undefined,
    record: AskScopeRecord | null,
  ): EngineScope | undefined => {
    switch (scope?.kind) {
      case "all":
        return { all: {} };
      case "pick":
        return pickOf(scope.subgraphs);
      case "auto":
        return routed(record);
    }
    switch (record?.mode) {
      case "all":
        return { all: {} };
      case "only": {
        // A pin of the base is recorded as base alone: still that pick.
        const pinned = record.opened.flatMap((o) =>
          o.by === "pinned" ? [o.subgraph] : [],
        );
        return pickOf(
          pinned.length
            ? pinned
            : record.opened.flatMap((o) =>
                o.by === "base" ? [o.subgraph] : [],
              ),
        );
      }
      case "route":
        return routed(record);
    }
    return undefined;
  };
  if (sent) return decide(sent, null);
  for (const row of thread) {
    const decided = decide(row.scope, recordOf(row.record));
    if (decided) return decided;
  }
  return { route: { start: [] } };
}

/** What an open showed: the names asked, and the engine's summary of it. */
export type Opening = { asked: string[]; summary: string };

/**
 * A split version's question, as the engine's scope reads it: what is open,
 * what is readable, the opens it makes and its record. `layout` is the
 * version as the asker reads it (a partial grantee's projection), `scope`
 * the engine's, `focus` the type of the entity the question is about.
 */
export class Routing {
  readonly base: string | undefined;
  private readonly names: string[];
  private readonly hints: string[];
  private readonly ignored: string[];
  // Routed: what it opened, base first, in open order, with why.
  private readonly opened: { subgraph: string; by: AskRouteBy }[] = [];
  // The subgraphs whose cards it has: the base, then each it opened.
  private readonly shown = new Set<string>();
  // Where an untyped find found something: an open there widens.
  private readonly foundIn = new Set<string>();

  constructor(
    private readonly layout: SplitLayout,
    readonly scope: EngineScope,
    private readonly focus?: string,
  ) {
    this.names = layout.subgraphs.map((s) => s.name).sort();
    this.base = this.names.find((b) =>
      this.names.every((s) => s === b || this.reaches(s, b)),
    );
    if (this.base !== undefined) {
      this.shown.add(this.base);
      this.opened.push({ subgraph: this.base, by: "base" });
    }
    const start = "route" in scope ? [...new Set(scope.route.start)] : [];
    this.hints = start.filter((h) => this.names.includes(h));
    this.ignored = start.filter((h) => !this.names.includes(h));
  }

  /** Whether `from` reaches `to` along `uses`. */
  private reaches(from: string, to: string): boolean {
    const uses = (s: string) =>
      this.layout.subgraphs.find((x) => x.name === s)?.uses || [];
    const seen = new Set([from]);
    for (const at of seen)
      for (const next of uses(at)) {
        if (next === to) return true;
        seen.add(next);
      }
    return false;
  }

  /** The subgraph that holds `type`; none for a type the version lacks. */
  homeOf = (type: string) => this.layout.homes.types.get(type);

  /** The subgraphs it reads now; every one for a question of all. */
  private readers(): Set<string> {
    if ("all" in this.scope) return new Set(this.names);
    if ("only" in this.scope)
      return new Set([
        ...(this.base === undefined ? [] : [this.base]),
        ...this.scope.only,
      ]);
    return new Set(this.shown);
  }

  /**
   * Whether a read may name `type`: an open subgraph holds it, or uses its
   * subgraph and that one exports it. A type of no subgraph is read by all.
   */
  readable(type: string): boolean {
    const home = this.homeOf(type);
    if (home === undefined) return true;
    return [...this.readers()].some((s) => {
      if (s === home) return true;
      const sub = this.layout.subgraphs.find((x) => x.name === s);
      const owner = this.layout.subgraphs.find((x) => x.name === home);
      return !!sub?.uses.includes(home) && !!owner?.exports.includes(type);
    });
  }

  /** `subgraph` with how many types and links it holds: `billing (1 type, 3 links)`. */
  private counted(subgraph: string): string {
    const count = (m: ReadonlyMap<string, string>) =>
      [...m.values()].filter((h) => h === subgraph).length;
    const plural = (n: number, one: string) =>
      n === 1 ? `1 ${one}` : `${n} ${one}s`;
    return `${subgraph} (${plural(count(this.layout.homes.types), "type")}, ${plural(count(this.layout.homes.links), "link")})`;
  }

  /** Shows the cards of `asked` not shown yet, each recorded `by` why. */
  private show(asked: readonly string[], by: (s: string) => AskRouteBy) {
    const opened = asked.filter((s) => {
      if (this.shown.has(s)) return false;
      this.shown.add(s);
      if ("route" in this.scope) this.opened.push({ subgraph: s, by: by(s) });
      return true;
    });
    return opened.length
      ? `Opened ${opened.map((s) => this.counted(s)).join(", ")}`
      : "Opened nothing";
  }

  /**
   * The start open, before the first step: a route's hints (by start), then
   * the focused entity's subgraph (by focus); a pinned question's subgraphs;
   * of all, every other subgraph. Never the base, nor one twice. Undefined
   * when it opens nothing, as the engine then sends no events.
   */
  start(): Opening | undefined {
    const home = this.focus === undefined ? undefined : this.homeOf(this.focus);
    const candidates =
      "all" in this.scope
        ? this.names
        : "only" in this.scope
          ? [...this.scope.only]
          : [...this.hints, ...(home === undefined ? [] : [home])];
    const asked = [...new Set(candidates)].filter((s) => !this.shown.has(s));
    if (!asked.length) return undefined;
    const hints = this.hints;
    return {
      asked,
      summary: this.show(asked, (s) => (hints.includes(s) ? "start" : "focus")),
    };
  }

  /** Whether the model may open subgraphs: only a routed question. */
  get routed() {
    return "route" in this.scope;
  }

  /** Notes where an untyped find found something, so an open there widens. */
  found(types: readonly string[]) {
    for (const t of types) {
      const home = this.homeOf(t);
      if (home !== undefined && !this.shown.has(home)) this.foundIn.add(home);
    }
  }

  /** The subgraphs found in by untyped finds and not open yet, by name. */
  get widening(): string[] {
    return [...this.foundIn].filter((s) => !this.shown.has(s)).sort();
  }

  /** A routed question's `open_subgraphs` call: widened where a find found it. */
  open(names: readonly string[]): Opening {
    if (!this.routed) throw new Error("only a routed question opens subgraphs");
    return {
      asked: [...names],
      summary: this.show(names, (s) =>
        this.foundIn.has(s) ? "widen" : "route",
      ),
    };
  }

  /**
   * How a question that can't be answered ends, its model having said
   * `kind`: absent only once nothing that could hold it is unopened, else
   * not_opened (the engine's gate on the last call).
   */
  ending<K extends string>(kind: K): K | "not_opened" {
    return kind === "absent" && this.unopened().length ? "not_opened" : kind;
  }

  /** What it can't read now, by name; none of a question of all. */
  unopened(): string[] {
    const readers = this.readers();
    return this.names.filter((s) => !readers.has(s));
  }

  /** Where it read (the result's scope). */
  record(): AskScopeRecord {
    const base = this.base === undefined ? [] : [this.base];
    if ("only" in this.scope)
      return {
        mode: "only",
        opened: [
          ...base.map((s) => ({ subgraph: s, by: "base" as const })),
          ...this.scope.only
            .filter((s) => s !== this.base)
            .sort()
            .map((s) => ({ subgraph: s, by: "pinned" as const })),
        ],
        unopened: this.unopened(),
      };
    if ("all" in this.scope)
      return {
        mode: "all",
        opened: [
          ...base.map((s) => ({ subgraph: s, by: "base" as const })),
          ...this.names
            .filter((s) => s !== this.base)
            .map((s) => ({ subgraph: s, by: "all" as const })),
        ],
      };
    return {
      mode: "route",
      opened: [...this.opened],
      unopened: this.unopened(),
      ignored: [...this.ignored],
    };
  }
}
