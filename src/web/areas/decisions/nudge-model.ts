import type { Count, FindingTab, Summary } from "./model";

// When the sidebar's Decisions nudge and the overview's notice show
// (nudge.tsx): by what is new in the findings summary. The summary is read
// every minute, every 15 s while a run is live (api.ts). Pure.

/** What Later hid, by ontology: how many were new then. */
export type NudgeState = Readonly<Record<string, { seen: number }>>;

/** How much new must grow past what Later saw for the nudge to come back. */
export const NUDGE_GROWTH = 1.25;

/**
 * The stored state (localStorage `foundry.decisions.nudge.v1:<ws>`),
 * anything that doesn't read as one being none.
 *
 * @example
 * parseNudgeState('{"o1":{"seen":4}}'); // { o1: { seen: 4 } }
 * parseNudgeState("oops"); // {}
 */
export function parseNudgeState(raw: string): NudgeState {
  try {
    const v: unknown = JSON.parse(raw);
    if (typeof v !== "object" || v === null || Array.isArray(v)) return {};
    return Object.fromEntries(
      Object.entries(v).flatMap(([o, x]) => {
        const seen = (x as { seen?: unknown } | null)?.seen;
        return typeof seen === "number" && Number.isFinite(seen)
          ? [[o, { seen }]]
          : [];
      }),
    );
  } catch {
    return {};
  }
}

const tabCounts = (s: Summary, tab: FindingTab): Count[] =>
  s.counts.filter((c) => c.tab === tab);

/** New findings of a tab, or of the Decisions and Leads tabs (Data health is not nudged). */
export function newCount(s: Summary, tab?: FindingTab): number {
  return (
    tab
      ? tabCounts(s, tab)
      : [...tabCounts(s, "decisions"), ...tabCounts(s, "leads")]
  ).reduce((n, c) => n + c.new, 0);
}

/**
 * The ontology the nudge points at: the one with the most new, but those
 * Later hid until their new grows by NUDGE_GROWTH (and at least by one).
 * None when every one is hidden or has nothing new.
 *
 * @example
 * nudgeShown({}, [{ ontologyId: "o1", counts: [{ kind: "lead", tab: "leads", open: 3, new: 3 }], running: false }])?.ontologyId; // "o1"
 */
export function nudgeShown(
  state: NudgeState,
  summaries: readonly Summary[],
): Summary | undefined {
  return summaries
    .filter((s) => {
      const n = newCount(s),
        hidden = state[s.ontologyId];
      return (
        n > 0 &&
        (!hidden || n >= Math.max(hidden.seen + 1, hidden.seen * NUDGE_GROWTH))
      );
    })
    .sort((a, b) => newCount(b) - newCount(a))[0];
}

/** Later on an ontology: what was new then. */
export const nudgeLater = (state: NudgeState, s: Summary): NudgeState => ({
  ...state,
  [s.ontologyId]: { seen: newCount(s) },
});

/**
 * The nudge and the overview's notice in words.
 *
 * @example
 * nudgeText(summary); // "3 new decisions and 2 new leads"
 */
export function nudgeText(s: Summary): string {
  const decisions = newCount(s, "decisions"),
    leads = newCount(s, "leads");
  const parts = [
    ...(decisions
      ? [`${decisions} new ${decisions === 1 ? "decision" : "decisions"}`]
      : []),
    ...(leads ? [`${leads} new ${leads === 1 ? "lead" : "leads"}`] : []),
  ];
  return parts.join(" and ");
}
