import { isRecord } from "../../../shared/json";
import type {
  FoundryAgentThread,
  FoundryAutomationSuggestionKind,
  FoundryAutomationSuggestionSource,
  ListAutomationSuggestionsResponse,
} from "../../../shared/wfe";

// Founder's page (/ask/:ontologyId, founder-page.tsx) and its threads in the
// sidebar (founder-threads.tsx), as pure functions: what the page shows from
// its URL (its main pane and the thread open to the side), the links that
// open a thread there, Founder's threads as the sidebar lists them and when
// each last changed, and the new chat's suggestions (founder-suggestions.tsx):
// which kinds it offers, the cards of each, and the fixed examples where the
// WFE gives none.

/** What Founder's page shows in its main pane. */
export type FounderView =
  // One of Founder's threads.
  | { kind: "chat"; id: string }
  // A new chat: the composer, centred.
  | { kind: "new" }
  // An Analyst thread from before Founder, read only.
  | { kind: "analyst"; id: string };

/**
 * What Founder's page shows in its main pane, from its URL: `?thread=` is an
 * Analyst thread, `?chat=` one of Founder's, anything else a new chat (the
 * page never opens a thread its URL doesn't name, on any screen: the
 * threads are in the sidebar, and on a phone in its drawer).
 *
 * @example
 * const p = (q: string) => new URLSearchParams(q);
 * founderView(p("thread=q1&chat=t1")); // { kind: "analyst", id: "q1" }
 * founderView(p("chat=t1&side=t2")); // { kind: "chat", id: "t1" }
 * founderView(p("new=1")); // { kind: "new" }
 * founderView(p("")); // { kind: "new" }
 */
export function founderView(params: URLSearchParams): FounderView {
  const analyst = params.get("thread");
  if (analyst) return { kind: "analyst", id: analyst };
  const chat = params.get("chat");
  return chat ? { kind: "chat", id: chat } : { kind: "new" };
}

/** Where Founder's page shows a thread to the side of its own. */
export const SIDE_BY_SIDE = "(min-width: 1100px)";

/**
 * The thread open to the side of the main pane (`?side=`), unless it is the
 * main pane's own chat.
 *
 * @example
 * const p = (q: string) => new URLSearchParams(q);
 * founderSide(p("chat=t1&side=t2")); // "t2"
 * founderSide(p("side=t2")); // "t2"
 * founderSide(p("chat=t1&side=t1")); // undefined
 */
export function founderSide(params: URLSearchParams): string | undefined {
  const side = params.get("side");
  return side && side !== params.get("chat") ? side : undefined;
}

/**
 * What a link opens on Founder's page: a chat, a new chat or an Analyst
 * thread in the main pane (the side pane kept), or a thread to the side (the
 * main pane kept; `null` closes it).
 */
export type FounderOpen =
  | { chat: string }
  | { new: true }
  | { thread: string }
  | { side: string | null };

/**
 * The page's query once `to` opens, from the query it has now: `?load=` and
 * the side pane stay; opening the main pane drops what named the last one
 * (`chat`, `thread`, `new`, and a new chat's `focus` and `about`), and a
 * side pane that the main pane now holds. A thread opened to the side that
 * the main pane already holds changes nothing.
 *
 * @example
 * const p = (q: string) => new URLSearchParams(q);
 * String(founderParams(p("load=l1&chat=t1&side=t2"), { chat: "t3" })); // "load=l1&side=t2&chat=t3"
 * String(founderParams(p("chat=t1&side=t2"), { chat: "t2" })); // "chat=t2"
 * String(founderParams(p("chat=t1"), { side: "t2" })); // "chat=t1&side=t2"
 * String(founderParams(p("chat=t1&side=t2"), { side: null })); // "chat=t1"
 * String(founderParams(p("about=Globex&new=1&side=t2"), { new: true })); // "side=t2&new=1"
 */
export function founderParams(
  params: URLSearchParams,
  to: FounderOpen,
): URLSearchParams {
  const next = new URLSearchParams(params);
  if ("side" in to) {
    if (to.side === null) next.delete("side");
    else if (to.side !== params.get("chat")) next.set("side", to.side);
    return next;
  }
  for (const k of ["chat", "thread", "new", "focus", "about"]) next.delete(k);
  if ("chat" in to) {
    if (next.get("side") === to.chat) next.delete("side");
    next.set("chat", to.chat);
  } else if ("thread" in to) next.set("thread", to.thread);
  else next.set("new", "1");
  return next;
}

/** One of Founder's threads as the sidebar lists it. */
export type FounderThread = {
  id: string;
  title: string;
  // Its last activity (threadGroups groups by it).
  last: string;
  // A turn of it is queued or running.
  live: boolean;
  // Started in Slack (its first turn's surface), through Helix Foundry's
  // Slack app.
  slack: boolean;
};

/**
 * Founder's threads as the sidebar lists them, in the list's order (newest
 * first): untitled ones named so, dated by their last activity, else by
 * their start, live ones said so, and those started in Slack said so.
 *
 * @example
 * founderThreads([
 *   { id: "t1", title: "Unpaid invoices", updatedAt: "2026-11-16T09:00:00Z", live: true },
 *   { id: "t2", createdAt: "2026-11-15T09:00:00Z", surface: "FOUNDRY_AGENT_SURFACE_SLACK" },
 * ]);
 * // [{ id: "t1", title: "Unpaid invoices", last: "2026-11-16T09:00:00Z", live: true, slack: false },
 * //  { id: "t2", title: "Untitled", last: "2026-11-15T09:00:00Z", live: false, slack: true }]
 * founderThreads(undefined); // []
 */
export function founderThreads(
  threads: readonly FoundryAgentThread[] | undefined,
): FounderThread[] {
  return (threads || []).map((t) => ({
    id: t.id,
    title: t.title || "Untitled",
    last: t.updatedAt || t.createdAt || "",
    live: t.live === true,
    slack: t.surface === "FOUNDRY_AGENT_SURFACE_SLACK",
  }));
}

/** How often the sidebar reads Founder's threads: often while one is live. */
export const THREADS_POLL_MS = { live: 2000, idle: 15_000 } as const;

/**
 * How long until the sidebar reads Founder's threads again.
 *
 * @example
 * threadsPollMs([{ id: "t1", live: true }]); // 2000
 * threadsPollMs([{ id: "t1" }]); // 15000
 * threadsPollMs(undefined); // 15000
 */
export const threadsPollMs = (
  threads: readonly FoundryAgentThread[] | undefined,
) =>
  threads?.some((t) => t.live) ? THREADS_POLL_MS.live : THREADS_POLL_MS.idle;

const MONTH_DAY = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
});
const MONTH_DAY_YEAR = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  year: "numeric",
});

/**
 * How long ago a thread last changed, as its row says it in a few
 * characters: "now" under a minute (and for a time ahead of the clock),
 * then minutes, hours, days and weeks ("5m", "2h", "1d", "3w"), and from
 * four weeks the day ("25 Nov", with its year when it isn't this one's);
 * "" for no time.
 *
 * @example
 * const now = new Date(2026, 11, 7, 12).getTime();
 * shortAgo(new Date(2026, 11, 7, 11, 55).toISOString(), now); // "5m"
 * shortAgo(new Date(2026, 11, 7, 10).toISOString(), now); // "2h"
 * shortAgo(new Date(2026, 10, 16, 12).toISOString(), now); // "3w"
 * shortAgo(new Date(2026, 10, 2, 12).toISOString(), now); // "2 Nov"
 * shortAgo(new Date(2025, 10, 25, 12).toISOString(), now); // "25 Nov 2025"
 */
export function shortAgo(iso: string, now: number): string {
  const t = iso ? Date.parse(iso) : NaN;
  if (!Number.isFinite(t)) return "";
  const minutes = Math.floor((now - t) / 60_000);
  if (minutes < 1) return "now";
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h`;
  const days = Math.floor(hours / 24);
  if (days < 7) return `${days}d`;
  if (days < 28) return `${Math.floor(days / 7)}w`;
  const at = new Date(t);
  return (
    at.getFullYear() === new Date(now).getFullYear()
      ? MONTH_DAY
      : MONTH_DAY_YEAR
  ).format(at);
}

// -------------------------------------------------------------- suggestions

/** What a suggestion asks Founder for (FoundryAutomationSuggestionKind). */
export type SuggestionKind = "question" | "dashboard" | "ontology" | "workflow";
/** The kinds in the order the new chat's tabs show them (the WFE's). */
export const SUGGESTION_KINDS: readonly SuggestionKind[] = [
  "question",
  "dashboard",
  "ontology",
  "workflow",
];
/** Where a suggestion came from (FoundryAutomationSuggestionSource). */
export type SuggestionSource = "model" | "questions" | "setup" | "fixed";
/** A suggestion as a card shows it: its prompt, topic and kind. */
export type FounderSuggestion = {
  kind: SuggestionKind;
  title: string;
  prompt: string;
  topic: string;
  source: SuggestionSource;
};
/** How many cards a kind shows. */
export const SUGGESTION_CARDS = 2;
/** A suggestion's limits, in characters, as the WFE writes them. */
export const SUGGESTION_LIMITS = { title: 32, prompt: 400, topic: 24 } as const;
/** A kind's own topic, for a suggestion without one of its own. */
export const KIND_TOPIC: Record<SuggestionKind, string> = {
  question: "Question",
  dashboard: "Dashboard",
  ontology: "Ontology",
  workflow: "Workflow",
};
/** Where the kind last chosen is kept, per browser. */
export const SUGGESTION_KIND_KEY = "foundry.agent.suggestionKind";

const KINDS: Partial<Record<FoundryAutomationSuggestionKind, SuggestionKind>> =
  {
    FOUNDRY_AUTOMATION_SUGGESTION_KIND_UNSPECIFIED: "workflow",
    FOUNDRY_AUTOMATION_SUGGESTION_KIND_QUESTION: "question",
    FOUNDRY_AUTOMATION_SUGGESTION_KIND_DASHBOARD: "dashboard",
    FOUNDRY_AUTOMATION_SUGGESTION_KIND_ONTOLOGY: "ontology",
    FOUNDRY_AUTOMATION_SUGGESTION_KIND_WORKFLOW: "workflow",
  };
const SOURCES: Partial<
  Record<FoundryAutomationSuggestionSource, SuggestionSource>
> = {
  FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_MODEL: "model",
  FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_QUESTIONS: "questions",
  FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_SETUP: "setup",
  FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_FIXED: "fixed",
};
const length = (s: string) => [...s].length;
// eslint-disable-next-line no-control-regex
const CONTROL = /[\u0000-\u001f\u007f-\u009f]/;
/** A field trimmed, if it is text of 1 to `max` characters with no control character. */
const field = (v: unknown, max: number) => {
  const t = typeof v === "string" ? v.trim() : "";
  return t && length(t) <= max && !CONTROL.test(t) ? t : undefined;
};

/**
 * A response's suggestions for Founder's new chat, read without trust (a
 * model may have written them), in order: each with a title and prompt
 * within the WFE's limits once trimmed, of a known kind (none is a WFE
 * before kinds: a workflow), its topic the kind's own when it has none
 * that fits, and a source it doesn't name read as fixed.
 *
 * @example
 * readFounderSuggestions({ suggestions: [
 *   { title: "Unpaid", prompt: " Which invoices are unpaid? ", kind: "FOUNDRY_AUTOMATION_SUGGESTION_KIND_QUESTION", topic: "Revenue", source: "FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_MODEL" },
 *   { title: "Brief", prompt: "Every Monday, email me a brief." },
 *   { title: "", prompt: "x", kind: "FOUNDRY_AUTOMATION_SUGGESTION_KIND_DASHBOARD" },
 * ] });
 * // [{ kind: "question", title: "Unpaid", prompt: "Which invoices are unpaid?", topic: "Revenue", source: "model" },
 * //  { kind: "workflow", title: "Brief", prompt: "Every Monday, email me a brief.", topic: "Workflow", source: "fixed" }]
 */
export function readFounderSuggestions(
  r?: ListAutomationSuggestionsResponse,
): FounderSuggestion[] {
  const given: unknown = r?.suggestions;
  return (Array.isArray(given) ? given : []).flatMap((x: unknown) => {
    if (!isRecord(x)) return [];
    const kind =
      x.kind === undefined
        ? "workflow"
        : typeof x.kind === "string" && Object.hasOwn(KINDS, x.kind)
          ? KINDS[x.kind as FoundryAutomationSuggestionKind]
          : undefined;
    const title = field(x.title, SUGGESTION_LIMITS.title),
      prompt = field(x.prompt, SUGGESTION_LIMITS.prompt);
    if (!kind || !title || !prompt) return [];
    const source =
      (typeof x.source === "string" && Object.hasOwn(SOURCES, x.source)
        ? SOURCES[x.source as FoundryAutomationSuggestionSource]
        : undefined) ?? "fixed";
    return [
      {
        kind,
        title,
        prompt,
        topic: field(x.topic, SUGGESTION_LIMITS.topic) ?? KIND_TOPIC[kind],
        source,
      },
    ];
  });
}

/**
 * An ontology's name as the fixed examples write it, as the backend's
 * suggest package does: whitespace collapsed, cut with "…" at 100
 * characters, "this ontology" for none.
 */
const named = (name: string) => {
  const n = name.split(/\s+/).filter(Boolean).join(" ");
  if (!n || CONTROL.test(n)) return "this ontology";
  return length(n) <= 100 ? n : [...n].slice(0, 99).join("").trimEnd() + "…";
};

/**
 * The fixed examples, named for the ontology, of each kind in order (more
 * than a kind's cards, so a repeated prompt still leaves enough), as the
 * backend's suggest package writes them (fill.go `fixed`, `Starter`) where
 * nothing else fills a kind; the new chat shows them where the WFE gives
 * none. Without a current version (`versioned` false), the ontology's
 * examples connect data or upload documents and draft its first version.
 * A dashboard's prompt says "dashboard", a change's "draft" (so Founder
 * prepares it), and a workflow's when it starts and what it does.
 *
 * @example
 * founderSuggestions("Renewals", true).find((x) => x.kind === "dashboard")?.prompt;
 * // "Build me a dashboard of Renewals at a glance: how many of each type it holds and what was added most recently."
 * founderSuggestions("Renewals", false).find((x) => x.kind === "ontology")?.prompt;
 * // "Help me connect my data and draft the first version of Renewals."
 */
export function founderSuggestions(
  name: string,
  versioned: boolean,
): FounderSuggestion[] {
  const n = named(name);
  const of = (
    kind: SuggestionKind,
    rows: readonly (readonly [title: string, prompt: string])[],
  ) =>
    rows.map(([title, prompt]) => ({
      kind,
      title,
      prompt,
      topic: KIND_TOPIC[kind],
      source: "fixed" as const,
    }));
  return [
    ...of("question", [
      [
        "What it holds",
        `What does ${n} hold? List its types and how many of each it has.`,
      ],
      [
        "What changed recently",
        `What was added to ${n} most recently, and where did it come from?`,
      ],
      [
        "Missing details",
        `Which records in ${n} are missing important details?`,
      ],
    ]),
    ...of("dashboard", [
      [
        "Overview",
        `Build me a dashboard of ${n} at a glance: how many of each type it holds and what was added most recently.`,
      ],
      [
        "Data quality",
        `Build me a dashboard of the data quality of ${n}: the records missing key details and the open reviews.`,
      ],
      [
        "Activity by month",
        `Build me a dashboard of the activity in ${n} by month.`,
      ],
    ]),
    ...of(
      "ontology",
      versioned
        ? [
            [
              "Add missing details",
              `Draft a new version of ${n} that adds the properties people ask about most but it doesn't hold yet.`,
            ],
            [
              "Link related records",
              `Draft a new version of ${n} with links between the types that are related but not linked yet.`,
            ],
            [
              "Flag what breaks a standard",
              `Draft a new version of ${n} with rules that flag records breaking the business's standards.`,
            ],
          ]
        : [
            [
              "Connect your data",
              `Help me connect my data and draft the first version of ${n}.`,
            ],
            [
              "Start from documents",
              `Help me upload documents and draft the first version of ${n} from them.`,
            ],
            [
              "Draft from connected data",
              `Draft the first version of ${n} from the data already connected.`,
            ],
          ],
    ),
    ...of("workflow", [
      [
        "Monday brief",
        `Every Monday at 9am, summarise what changed in ${n} last week and email me.`,
      ],
      [
        "Fresh data daily",
        `Every day at 6am, sync my connections, then load ${n}.`,
      ],
      [
        "Load check",
        `When a load of ${n} is ready, check for records missing key details and email me any it finds.`,
      ],
      [
        "New documents digest",
        `When documents arrive in a document set ${n} reads, summarise what they add and email me.`,
      ],
      [
        "Rule breaks alert",
        `When a load of ${n} is ready, email me if it holds more open rule breaks than the last one.`,
      ],
    ]),
  ];
}

/** One kind's tab: its cards, or `undefined` while they are still coming. */
export type SuggestionTab = {
  kind: SuggestionKind;
  cards: readonly FounderSuggestion[] | undefined;
};
/** What the new chat shows under its composer. */
export type FounderSuggestionsView =
  // A tab per kind.
  | { kind: "tabs"; tabs: readonly SuggestionTab[] }
  // A grantee: the load's competency questions, no tabs.
  | { kind: "questions"; cards: readonly FounderSuggestion[] }
  | { kind: "none" };

/**
 * Whether a kind's cards are final while Founder writes the rest: a
 * question from the competency questions and a change from the ontology's
 * setup come first, so the model's won't replace them; the model's own are.
 */
const final = (x: FounderSuggestion) =>
  x.source === "model" ||
  (x.kind === "question" && x.source === "questions") ||
  (x.kind === "ontology" && x.source === "setup");

/**
 * What the new chat shows from its read of the suggestions. A grantee
 * never reads them: the load's competency questions (`questions`), else
 * nothing. A refusal (`refused`), or a failed read with nothing read before,
 * is the fixed examples (no workflows when refused: the WFE has none);
 * while the first read is pending, every kind is placeholders. Else a tab
 * per kind the response holds, a question, dashboard or change it lacks
 * filled from the fixed examples, each its first 2; while Founder writes
 * them (`generating`), a kind whose cards aren't all final is placeholders.
 * While the page offers the load's questions as one-click asks above
 * (`asking`, ./ask-start.tsx), there is no Questions tab: its cards would
 * repeat them as Founder turns.
 *
 * @example
 * founderSuggestionsView({ grantee: true, questions: [], name: "R", versioned: true, pending: false, failed: false }).kind; // "none"
 * founderSuggestionsView({ grantee: false, questions: [], name: "R", versioned: true, pending: true, failed: false });
 * // { kind: "tabs", tabs: [{ kind: "question", cards: undefined }, …4] }
 */
export function founderSuggestionsView(q: {
  grantee: boolean;
  questions: readonly string[];
  name: string;
  versioned: boolean;
  pending: boolean;
  failed: boolean;
  refused?: boolean;
  asking?: boolean;
  data?: ListAutomationSuggestionsResponse;
}): FounderSuggestionsView {
  if (q.grantee)
    return q.questions.length
      ? {
          kind: "questions",
          cards: q.questions.map((question) => ({
            kind: "question",
            title: question,
            prompt: question,
            topic: KIND_TOPIC.question,
            source: "questions",
          })),
        }
      : { kind: "none" };
  const fixed = founderSuggestions(q.name, q.versioned),
    kinds = SUGGESTION_KINDS.filter((k) => !q.asking || k !== "question");
  const tab = (
    kind: SuggestionKind,
    from: readonly FounderSuggestion[],
  ): SuggestionTab => ({
    kind,
    cards: from.filter((x) => x.kind === kind).slice(0, SUGGESTION_CARDS),
  });
  if (q.refused || (q.failed && !q.data))
    return {
      kind: "tabs",
      tabs: kinds
        .filter((k) => !q.refused || k !== "workflow")
        .map((k) => tab(k, fixed)),
    };
  if (!q.data)
    return {
      kind: "tabs",
      tabs: kinds.map((kind) => ({ kind, cards: undefined })),
    };
  const read = readFounderSuggestions(q.data),
    generating = q.data.generating === true;
  return {
    kind: "tabs",
    tabs: kinds.flatMap((kind): SuggestionTab[] => {
      const own = tab(kind, read).cards!;
      if (kind === "workflow" && !own.length) return [];
      if (generating && !(own.length && own.every(final)))
        return [{ kind, cards: undefined }];
      return [own.length ? { kind, cards: own } : tab(kind, fixed)];
    }),
  };
}

/**
 * The kind the new chat opens on: the one chosen last (kept per browser)
 * while a tab shows it, else Questions, else the first.
 *
 * @example
 * chosenKind("dashboard", ["question", "dashboard"]); // "dashboard"
 * chosenKind("workflow", ["question", "dashboard"]); // "question"
 * chosenKind("toString", ["question"]); // "question"
 * chosenKind("", ["dashboard"]); // "dashboard"
 */
export function chosenKind(
  stored: string,
  kinds: readonly SuggestionKind[],
): SuggestionKind | undefined {
  return (
    kinds.find((k) => k === stored) ??
    kinds.find((k) => k === "question") ??
    kinds[0]
  );
}
