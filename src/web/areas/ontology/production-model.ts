// Getting started: the two steps from a workspace trying Foundry on the
// sample to asking about its own data, which the Analyst's card shows
// (./production.tsx) above its next steps. Both are read from the workspace;
// this browser remembers only whether the card was minimised.

export const GETTING_STARTED_STEPS = [
  { id: "load", title: "Load your own data" },
  { id: "ask", title: "Ask it a question" },
] as const;

export type GettingStartedStepId = (typeof GETTING_STARTED_STEPS)[number]["id"];

/** What this browser remembers of a workspace's card. */
export type GettingStartedState = {
  minimised: boolean;
};

export const gettingStartedKey = (workspace: string) =>
  `foundry.getting-started.v1:${workspace}`;

/**
 * What localStorage holds, as state: anything but `true`, or anything but
 * JSON, reads as not set.
 *
 * @example
 * parseGettingStartedState('{"minimised":true}').minimised; // true
 * parseGettingStartedState("not json").minimised; // false
 */
export function parseGettingStartedState(raw: string): GettingStartedState {
  let value: unknown;
  try {
    value = JSON.parse(raw);
  } catch {
    // Nothing kept.
  }
  const kept = (value ?? {}) as { minimised?: unknown };
  return { minimised: kept.minimised === true };
}

/** What the steps read of an ontology list's row. */
type Ontology = {
  id: string;
  currentLoad?: { id: string } | null;
  lastLoad?: { status?: string } | null;
};

/**
 * The workspace's ontologies other than the sample, `sample` being
 * useSampleOntology's: undefined until that can be told, while the list or
 * the sample is being read.
 *
 * @example
 * ownOntologies([{ id: "o1" }], { id: "o1" }); // []
 * ownOntologies([{ id: "o1" }], null); // [{ id: "o1" }]
 * ownOntologies([{ id: "o1" }], undefined); // undefined
 */
export const ownOntologies = <T extends { id: string }>(
  ontologies: readonly T[] | undefined,
  sample: { id: string } | null | undefined,
): readonly T[] | undefined =>
  ontologies && sample !== undefined
    ? ontologies.filter((o) => o.id !== sample?.id)
    : undefined;

export type GettingStartedStepState = "done" | "current" | "upcoming";

export type GettingStarted = {
  steps: readonly {
    id: GettingStartedStepId;
    title: string;
    state: GettingStartedStepState;
  }[];
  done: number;
  // The first step not done; null once both are.
  current: GettingStartedStepId | null;
  // The first step's action while it isn't done: the new-ontology wizard
  // with no own ontology, else Load data on one (the open one when it is
  // the workspace's own), or its page while its first load runs.
  load:
    | { kind: "create" }
    | { kind: "load" | "loading"; ontologyId: string }
    | null;
  // The ontology the second step asks: the open one when it is own and
  // loaded, else the first own one loaded; null while none is.
  ask: string | null;
};

/**
 * Where the steps are, in order. Loading is done once an own ontology has a
 * current load (one finished writing); asking waits for that, so a question
 * asked before (`asked`: of an own ontology, or a Founder thread) doesn't
 * count until then.
 *
 * @example
 * gettingStarted([], "s", false).load; // { kind: "create" }
 * gettingStarted([{ id: "o" }], "s", false).load; // { kind: "load", ontologyId: "o" }
 * gettingStarted([{ id: "o", lastLoad: { status: "running" } }], "s", false).load; // { kind: "loading", ontologyId: "o" }
 * gettingStarted([{ id: "o", currentLoad: { id: "l" } }], "s", false).ask; // "o"
 */
export function gettingStarted(
  own: readonly Ontology[],
  open: string,
  asked: boolean,
): GettingStarted {
  const loaded = own.filter((o) => o.currentLoad?.id),
    target = own.find((o) => o.id === open) ?? own[0];
  const done: Record<GettingStartedStepId, boolean> = {
    load: loaded.length > 0,
    ask: loaded.length > 0 && asked,
  };
  const current = GETTING_STARTED_STEPS.find((s) => !done[s.id])?.id ?? null;
  return {
    steps: GETTING_STARTED_STEPS.map((s) => ({
      ...s,
      state: done[s.id] ? "done" : s.id === current ? "current" : "upcoming",
    })),
    done: GETTING_STARTED_STEPS.filter((s) => done[s.id]).length,
    current,
    load: done.load
      ? null
      : target
        ? {
            kind:
              target.lastLoad?.status === "queued" ||
              target.lastLoad?.status === "running"
                ? "loading"
                : "load",
            ontologyId: target.id,
          }
        : { kind: "create" },
    ask: (loaded.find((o) => o.id === open) ?? loaded[0])?.id ?? null,
  };
}

/**
 * Whether the card starts minimised: when it was left so, once both steps are
 * done, and where the page is too narrow for it to start open (`fits`). Opened
 * in those last two cases, it is for that visit.
 */
export const cardStartsMinimised = (
  minimised: boolean,
  bothDone: boolean,
  fits: boolean,
) => minimised || bothDone || !fits;
