import type {
  AskRouteBy,
  AskScopeRecord,
  FoundryQuestionScope,
} from "../src/shared/wfe";
import { parse } from "smol-toml";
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
//   start (a route's hints, the focused entity's subgraph and those the
//   question's own words name (Router), a pinned question's subgraphs, or
//   of all every other subgraph), then what the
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

/** An asker that may pick every subgraph (the worker's anyPick). */
export const anyPick = (_subgraph: string): boolean => true;

/** Names that split has, in their order, each once (the worker's within). */
const within = (split: readonly string[], names: readonly string[]) => [
  ...new Set(names.filter((n) => split.includes(n))),
];

/**
 * The scope a question is asked with, as foundry-ask-worker's resolveScope
 * gives it: `split` the subgraphs of the version it reads (none for a
 * version without them), `flagOn` foundry.ontology.split_subgraphs,
 * `may` whether the asker may pick a subgraph (any, but for a grantee
 * holding part of the load: those its subgraph grants give), `thread` its
 * thread's earlier questions it may be told of, newest first.
 *
 * - 1, a version without subgraphs: undefined, no scope;
 * - 2, choosing subgraphs off: all;
 * - 3 to 5, sent auto (a route with no start), a pick (as 6b) or all;
 * - 6, sent none: the newest row sent a scope or holding a record decides:
 *   a pick, the record's pinned names, else its base (6b, 6e): only those the version
 *   has, or a route starting from them once one is gone or is one the asker
 *   may no longer pick; all (6c, 6f); auto or a recorded route (6d): a route
 *   starting from what that route opened but its base; no such row (6a): a
 *   route with no start.
 *
 * @example
 * resolveScope(["billing", "core"], true, anyPick, undefined, []); // { route: { start: [] } }
 * resolveScope(["billing", "core"], false, anyPick, { kind: "auto" }, []); // { all: {} }
 * resolveScope([], true, anyPick, { kind: "all" }, []); // undefined
 */
export function resolveScope(
  split: readonly string[],
  flagOn: boolean,
  may: (subgraph: string) => boolean,
  sent: SentScope | undefined,
  thread: readonly ThreadRow[],
): EngineScope | undefined {
  if (!split.length) return undefined;
  if (!flagOn) return { all: {} };
  const pickOf = (names: readonly string[]): EngineScope => {
    const kept = within(split, names);
    return !kept.length || kept.length < names.length || !kept.every(may)
      ? { route: { start: kept } }
      : { only: kept };
  };
  const routed = (record: AskScopeRecord | null): EngineScope => ({
    route: {
      start: within(
        split,
        record?.mode === "route"
          ? record.opened.flatMap((o) =>
              // The base is always open, and what a question's words opened
              // was its own guess: the next one's words route again.
              o.by === "base" || o.by === "question" ? [] : [o.subgraph],
            )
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

// ---------------------------------------------------------------- the router

/** The most subgraphs a question's words open (route::QUESTION_OPENS). */
const QUESTION_OPENS = 2;
/** The least score that opens one, in names (route::MIN_SCORE). */
const MIN_SCORE = 2;
/** Scores in twelfths, so halves and shares among two stay whole. */
const UNIT = 12;

/**
 * The singulars a lowercase word may be, as far as its ending tells, the
 * likelier first: two where the ending reads both ways (route::forms), so a
 * plural meets its singular whichever side writes it.
 *
 * @example
 * forms("categories"); // ["category", "categorie"]
 * forms("cookies"); // ["cooky", "cookie"]
 * forms("sizes"); // ["siz", "size"]
 * forms("invoices"); // ["invoice"]
 * forms("status"); // ["status"]
 */
export function forms(word: string): string[] {
  const long = [...word].length > 4;
  const cut = (n: number) => word.slice(0, -n);
  if (word === "series") return [word];
  if (long && word.endsWith("ies")) return [`${cut(3)}y`, cut(1)];
  if (long && (word.endsWith("oses") || word.endsWith("yses")))
    return [`${cut(2)}is`, cut(1)];
  if (
    long &&
    ["sses", "xes", "ches", "shes", "zes"].some((e) => word.endsWith(e))
  )
    return [cut(2), cut(1)];
  if (long && word.endsWith("ses")) return [cut(1), cut(2)];
  return word.endsWith("s") &&
    [...word].length > 3 &&
    !["ss", "us", "is"].some((k) => word.endsWith(k))
    ? [cut(1)]
    : [word];
}

/**
 * `text` as lowercase words: runs of letters and digits, split again where a
 * lowercase letter meets an uppercase one (route::words). A word is matched
 * by its forms.
 *
 * @example
 * routeWords("WholesaleOrderLine"); // ["wholesale", "order", "line"]
 * routeWords("Which invoices are overdue?"); // ["which", "invoices", "are", "overdue"]
 */
export function routeWords(text: string): string[] {
  const out: string[] = [];
  let word = "",
    lower = false;
  const end = () => {
    if (word) out.push(word);
    word = "";
  };
  for (const c of text) {
    if (!/[\p{L}\p{N}]/u.test(c)) {
      end();
      lower = false;
      continue;
    }
    if (c !== c.toLowerCase() && lower) end();
    lower = c !== c.toUpperCase();
    word += c.toLowerCase();
  }
  end();
  return out;
}

/** The forms of the words that name nothing of a schema (route::STOP). */
const STOP = new Set(
  (
    "about after again all also and any anything are been before being between both but can could did does doing " +
    "done down during each ever every few for from get give going got had has have having her here him his how into " +
    "its just know least less like list made make many matter more most much must never none nor not now off once " +
    "one only other our out over own per same say says see shall she should show since some such tell than that the " +
    "their them then there these they thing this those through top total under until upon very was were what when " +
    "where whether which while who whom whose why will with within without would yet you your"
  )
    .split(" ")
    .flatMap(forms),
);

/** Whether a lowercase word may route a question (route::telling). */
const telling = (w: string) =>
  [...w].length >= 3 && !/\d/.test(w) && !forms(w).some((f) => STOP.has(f));

/**
 * What each subgraph of a split version is called, to route a question by
 * its own words (route::Router::of): each form of a telling word by the
 * subgraphs other than the base that hold it, by a name of their own (2) or
 * only in a description (1), and the words the base's own names hold.
 * Names are a subgraph's own, its types' and their props', its links' and
 * its relations'; descriptions its own, its types' and its links'.
 * `ontologyToml` is the version as the asker reads it, as `layout` is.
 */
export class Router {
  private readonly words = new Map<string, Map<string, 1 | 2>>();
  private readonly base = new Set<string>();

  constructor(layout: SplitLayout, ontologyToml: string, base?: string) {
    const held = new Map<string, Map<string, 1 | 2>>();
    const hold = (subgraph: string | undefined, text: unknown, how: 1 | 2) => {
      if (subgraph === undefined || typeof text !== "string") return;
      const words = held.get(subgraph) ?? new Map<string, 1 | 2>();
      held.set(subgraph, words);
      for (const w of routeWords(text).filter(telling))
        for (const f of forms(w))
          words.set(f, Math.max(words.get(f) ?? 1, how) as 1 | 2);
    };
    for (const s of layout.subgraphs) {
      hold(s.name, s.name, 2);
      hold(s.name, s.description, 1);
    }
    let doc: Record<string, unknown> = {};
    try {
      doc = parse(ontologyToml) as Record<string, unknown>;
    } catch {
      // A file that doesn't read routes by its subgraphs' own words alone.
    }
    const table = (k: string) =>
      (doc[k] && typeof doc[k] === "object" ? doc[k] : {}) as Record<
        string,
        Record<string, unknown> | undefined
      >;
    for (const [name, ty] of Object.entries(table("types"))) {
      const home = layout.homes.types.get(name);
      hold(home, name, 2);
      hold(home, ty?.description, 1);
      const props = ty?.props && typeof ty.props === "object" ? ty.props : {};
      for (const prop of Object.keys(props)) hold(home, prop, 2);
    }
    for (const [name, link] of Object.entries(table("links"))) {
      const home = layout.homes.links.get(name);
      hold(home, name, 2);
      hold(home, link?.description, 1);
    }
    for (const name of Object.keys(table("relations")))
      hold(layout.homes.relations.get(name), name, 2);
    for (const [subgraph, words] of held) {
      if (subgraph === base) {
        for (const [w, how] of words) if (how === 2) this.base.add(w);
        continue;
      }
      for (const [w, how] of words) {
        const holders = this.words.get(w) ?? new Map<string, 1 | 2>();
        this.words.set(w, holders);
        holders.set(subgraph, how);
      }
    }
  }

  /**
   * The subgraphs `question`'s words name, best first, none of `open`
   * (route::Router::route): each telling word, once, that no open subgraph
   * holds and at most two others do gives each holder its weight, halved
   * where the base's names hold it too and shared among its holders; those
   * scoring at least two names' worth and half the best open, at most two,
   * and of more alike none. The mock looks no id up (the engine looks up
   * two by key, untyped), so a question's ids name nothing here.
   *
   * @example
   * router.route("Which invoices are overdue?", new Set(["core"])); // ["billing"]
   */
  route(question: string, open: ReadonlySet<string>): string[] {
    const seen = new Set<string>(),
      scores = new Map<string, number>();
    for (const w of routeWords(question).filter(telling)) {
      const own = forms(w);
      if (own.some((f) => seen.has(f))) continue;
      for (const f of own) seen.add(f);
      // The subgraphs that hold any of its forms, each by its strongest.
      const holders = new Map<string, 1 | 2>();
      for (const f of own)
        for (const [s, how] of this.words.get(f) ?? [])
          holders.set(s, Math.max(holders.get(s) ?? 1, how) as 1 | 2);
      if (!holders.size || holders.size > QUESTION_OPENS) continue;
      if ([...holders.keys()].some((s) => open.has(s))) continue;
      const base = own.some((f) => this.base.has(f)) ? 2 : 1;
      for (const [s, how] of holders)
        scores.set(
          s,
          (scores.get(s) ?? 0) + Math.floor((how * UNIT) / holders.size / base),
        );
    }
    let ranked = [...scores].sort(
      ([a, x], [b, y]) => y - x || (a < b ? -1 : a > b ? 1 : 0),
    );
    if (!ranked.length) return [];
    const bar = Math.max(MIN_SCORE * UNIT, Math.ceil(ranked[0]![1] / 2));
    ranked = ranked.filter(([, n]) => n >= bar);
    const past = ranked[QUESTION_OPENS]?.[1];
    if (past !== undefined) ranked = ranked.filter(([, n]) => n > past);
    return ranked.map(([s]) => s);
  }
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
  // Routed: what the question's words name (Router).
  private readonly router: Router | undefined;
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
    // The question's text and the version's file, as the asker reads it:
    // routed, its start opens what the text names.
    private readonly question: string = "",
    ontologyToml: string = "",
  ) {
    this.names = layout.subgraphs.map((s) => s.name).sort();
    this.base = this.names.find((b) =>
      this.names.every((s) => s === b || this.reaches(s, b)),
    );
    if (this.base !== undefined) {
      this.shown.add(this.base);
      this.opened.push({ subgraph: this.base, by: "base" });
    }
    this.router =
      "route" in scope
        ? new Router(layout, ontologyToml, this.base)
        : undefined;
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
   * The start open, before the first step: a route's hints (by start), the
   * focused entity's subgraph (by focus), then those the question's own
   * words name past them (by question, Router.route); a pinned question's
   * subgraphs; of all, every other subgraph. Never the base, nor one twice.
   * Undefined when it opens nothing, as the engine then sends no events.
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
    const named =
      this.router?.route(this.question, new Set([...this.shown, ...asked])) ??
      [];
    asked.push(...named);
    if (!asked.length) return undefined;
    const hints = this.hints;
    return {
      asked,
      summary: this.show(asked, (s) =>
        hints.includes(s) ? "start" : named.includes(s) ? "question" : "focus",
      ),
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
