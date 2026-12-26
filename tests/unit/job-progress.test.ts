import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  GraphJob,
  OntologyGeneration,
  OntologyGenerationPhase,
} from "@/shared/wfe";
import {
  PHASE_SHARE,
  PHASE_TEXT,
  STOP_TEXT,
  USUAL_DRAFT_MS,
  USUAL_REVISION_MS,
  agentStats,
  draftStage,
  expectedDuration,
  failedCallNote,
  generationProgress,
  loadProgress,
  progressLine,
  stoppedOf,
  stoppedText,
  timeLeft,
  timeSoFar,
} from "@/web/areas/ontology/progress";
import {
  MAX_WATCHED,
  WATCH_MS,
  followJob,
  parseWatched,
  readWatched,
  shownOn,
  subscribeWatched,
  unwatchJob,
  watchJob,
  withJob,
  withoutJob,
  type WatchedJob,
} from "@/web/areas/ontology/watched-jobs";

// A job's bar and time left (src/web/areas/ontology/progress.ts), and the
// jobs this browser follows from any page (watched-jobs.ts).

const MIN = 60_000;
const T0 = Date.parse("2026-11-14T10:00:00Z");
const iso = (ms: number) => new Date(ms).toISOString();

describe("a load job's bar", () => {
  const job = (over: Partial<GraphJob>): GraphJob => ({
    id: "job_1",
    kind: "load",
    status: "running",
    phase: "provisioning",
    startedAt: iso(T0),
    ...over,
  });

  it("waits at the start while queued, and is full once it succeeded", () => {
    expect(loadProgress(job({ status: "queued" }), undefined, T0)).toEqual({
      fraction: 0,
      span: null,
      remainingMs: null,
      overdue: false,
      elapsedMs: 0,
      step: "Waiting to start",
    });
    expect(
      loadProgress(job({ status: "succeeded" }), undefined, T0 + MIN),
    ).toMatchObject({
      fraction: 1,
      remainingMs: 0,
      elapsedMs: MIN,
      step: "Done",
    });
    // Its time stops where it finished, however long the page stays.
    expect(
      loadProgress(
        job({
          status: "succeeded",
          finishedAt: new Date(T0 + 3 * MIN).toISOString(),
        }),
        undefined,
        T0 + 60 * MIN,
      ).elapsedMs,
    ).toBe(3 * MIN);
    // Ended any other way, nothing measures it.
    expect(
      loadProgress(
        job({ status: "failed", phase: "documents" }),
        undefined,
        T0,
      ),
    ).toMatchObject({ fraction: null, remainingMs: null });
  });

  it("moves by phase, the tables' stretch unmeasured", () => {
    expect(loadProgress(job({}), undefined, T0).fraction).toBe(0);
    // The tables have no total: unmeasured.
    const tables = loadProgress(
      job({ phase: "ingest", progress: { chunksDone: 40 } }),
      undefined,
      T0,
    );
    expect(tables).toMatchObject({
      fraction: null,
      remainingMs: null,
      step: "Loading tables",
    });
    // Its bar creeps through the tables' share instead: never back to the
    // provisioning phase's 5%, never into the documents' stretch.
    expect(tables.span?.[0]).toBeCloseTo(0.05);
    expect(tables.span?.[1]).toBeCloseTo(0.35);
    // Each phase's stretch starts where the one before ended.
    expect(loadProgress(job({}), undefined, T0).span).toEqual([0, 0.05]);
    expect(
      loadProgress(job({ phase: "finishing" }), undefined, T0).span?.[1],
    ).toBeCloseTo(0.95);
    // Never full before it succeeded.
    expect(
      loadProgress(job({ phase: "finishing" }), undefined, T0).fraction,
    ).toBeCloseTo(0.9);
    expect(
      loadProgress(
        job({
          phase: "documents",
          progress: { documentsDone: 9, documentsTotal: 9 },
        }),
        undefined,
        T0,
      ).fraction,
    ).toBeCloseTo(0.9);
  });

  it("reads through the documents phase, and estimates the rest at the rate seen", () => {
    const reading = job({
      phase: "documents",
      progress: { documentsDone: 20, documentsTotal: 40 },
    });
    // 10 documents read in the minute since first seen: 20 left, 2 minutes.
    expect(loadProgress(reading, { at: T0, done: 10 }, T0 + MIN)).toEqual({
      fraction: expect.closeTo(0.35 + 0.55 / 2),
      // Documents read measure it: nothing creeps past them.
      span: null,
      remainingMs: 2 * MIN,
      overdue: false,
      elapsedMs: MIN,
      step: "Reading 20 of 40 documents",
    });
    // Not seen yet, or nothing read since: no estimate.
    expect(loadProgress(reading, undefined, T0).remainingMs).toBeNull();
    expect(
      loadProgress(reading, { at: T0, done: 20 }, T0 + MIN).remainingMs,
    ).toBeNull();
    // A total that grew past what was read keeps the bar inside its phase.
    expect(
      loadProgress(
        job({
          phase: "documents",
          progress: { documentsDone: 50, documentsTotal: 40 },
        }),
        { at: T0, done: 10 },
        T0 + MIN,
      ),
    ).toMatchObject({ fraction: expect.closeTo(0.9), remainingMs: 0 });
  });

  it("moves an apply and a reload through their tables as a load does", () => {
    for (const kind of ["apply", "reload"] as const)
      expect(
        loadProgress(job({ kind, phase: "documents" }), undefined, T0).fraction,
      ).toBe(
        loadProgress(job({ kind: "load", phase: "documents" }), undefined, T0)
          .fraction,
      );
    expect(
      loadProgress(job({ kind: "reload", phase: "documents" }), undefined, T0)
        .fraction,
    ).not.toBe(
      loadProgress(job({ kind: "extract", phase: "documents" }), undefined, T0)
        .fraction,
    );
  });

  it("gives an extract's documents most of its bar", () => {
    expect(PHASE_SHARE.documents.ingest).toBeUndefined();
    expect(
      loadProgress(
        job({
          kind: "extract",
          phase: "documents",
          progress: { documentsDone: 1, documentsTotal: 2 },
        }),
        undefined,
        T0,
      ).fraction,
    ).toBeCloseTo(0.05 + 0.85 / 2);
  });
});

describe("a generation's bar", () => {
  const gen = (over: Partial<OntologyGeneration>): OntologyGeneration =>
    ({
      id: "gen_new",
      status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
      startedAt: iso(T0),
      ...over,
    }) as OntologyGeneration;
  // Succeeded in `minutes`, finishing at `end`.
  const took = (
    id: string,
    minutes: number,
    over: Partial<OntologyGeneration> = {},
    end = T0 - 50 * MIN,
  ) =>
    gen({
      id,
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      startedAt: iso(end - minutes * MIN),
      finishedAt: iso(end),
      ...over,
    });

  it("takes the usual time with no history of its kind", () => {
    expect(expectedDuration(gen({}), [], false)).toBe(USUAL_DRAFT_MS.hosted);
    expect(expectedDuration(gen({}), [], true)).toBe(USUAL_DRAFT_MS.local);
    const preview = gen({
      revision: { parentVersionId: "v", dryRun: true },
    } as Partial<OntologyGeneration>);
    expect(expectedDuration(preview, [took("a", 9)], false)).toBe(
      USUAL_REVISION_MS,
    );
  });

  it("takes the median of the latest five that succeeded, of its kind", () => {
    const history = [
      took("a", 4),
      took("b", 10),
      took("c", 6),
      gen({ id: "failed", status: "ONTOLOGY_GENERATION_STATUS_FAILED" }),
      gen({ id: "unfinished" }),
      took("save", 1, {
        revision: { parentVersionId: "v", dryRun: false },
      } as Partial<OntologyGeneration>),
      // Itself never counts.
      took("gen_new", 99),
    ];
    expect(expectedDuration(gen({}), history, false)).toBe(6 * MIN);
    expect(expectedDuration(gen({}), [...history, took("d", 8)], false)).toBe(
      7 * MIN,
    );
    // Only the latest five: the oldest, by when it finished, drops out.
    const latest = [1, 2, 3, 4, 5].map((n) =>
      took(`n${n}`, 20, {}, T0 - n * MIN),
    );
    const oldest = took("old", 1, {}, T0 - 60 * MIN);
    expect(expectedDuration(gen({}), [...latest, oldest], false)).toBe(
      20 * MIN,
    );
  });

  it("runs against its expected time, and says when it runs past it", () => {
    expect(generationProgress(gen({}), 15 * MIN, T0 + 5 * MIN)).toEqual({
      fraction: 1 / 3,
      span: null,
      remainingMs: 10 * MIN,
      overdue: false,
      elapsedMs: 5 * MIN,
      step: "Drafting types, links and mappings",
    });
    expect(generationProgress(gen({}), 15 * MIN, T0 + 20 * MIN)).toMatchObject({
      fraction: 0.95,
      remainingMs: null,
      overdue: true,
    });
    expect(
      generationProgress(
        gen({ revision: { parentVersionId: "v", dryRun: true } }),
        MIN,
        T0,
      ).step,
    ).toBe("Checking the edits");
    expect(
      generationProgress(
        gen({ revision: { parentVersionId: "v", dryRun: false } }),
        MIN,
        T0,
      ).step,
    ).toBe("Creating the edited version");
    // A split into subgraphs says so.
    expect(
      generationProgress(
        gen({ revision: { parentVersionId: "v", dryRun: true, split: true } }),
        MIN,
        T0,
      ).step,
    ).toBe("Checking the split");
    expect(
      generationProgress(
        gen({ revision: { parentVersionId: "v", dryRun: false, split: true } }),
        MIN,
        T0,
      ).step,
    ).toBe("Creating the split version");
  });

  it("times a plan's steps as drafts and its proposals as revisions, each against its own kind", () => {
    const step = gen({ planStep: { planId: "p", mode: "draft" } }),
      plan = gen({ propose: { kind: "draft" } }),
      split = gen({ propose: { kind: "split", versionId: "v" } });
    // No history of its kind: a step a draft's time, a proposal a revision's.
    expect(expectedDuration(step, [took("a", 9)], false)).toBe(
      USUAL_DRAFT_MS.hosted,
    );
    expect(expectedDuration(step, [], true)).toBe(USUAL_DRAFT_MS.local);
    expect(expectedDuration(plan, [took("a", 9)], false)).toBe(
      USUAL_REVISION_MS,
    );
    const history = [
      took("a", 9),
      took("s", 4, { planStep: { planId: "p", mode: "redraft" } }),
      took("p", 3, { propose: { kind: "draft" } }),
      took("x", 1, { propose: { kind: "split" } }),
    ];
    expect(expectedDuration(step, history, false)).toBe(4 * MIN);
    expect(expectedDuration(plan, history, false)).toBe(3 * MIN);
    expect(expectedDuration(split, history, false)).toBe(1 * MIN);
    expect(expectedDuration(gen({}), history, false)).toBe(9 * MIN);
  });

  it("says what a plan's proposal or exports step is doing", () => {
    const step = (over: Partial<OntologyGeneration>) =>
      generationProgress(gen(over), MIN, T0).step;
    expect(step({ propose: { kind: "draft" } })).toBe(
      "Proposing subgraphs to draft in turn",
    );
    expect(step({ propose: { kind: "split", versionId: "v" } })).toBe(
      "Proposing a split into subgraphs",
    );
    expect(
      step({
        planStep: { mode: "exports", subgraph: "sales" },
        revision: { parentVersionId: "v", dryRun: false },
      }),
    ).toBe("Adding exports to sales");
    expect(step({ planStep: { mode: "exports" } })).toBe(
      "Adding exports to the subgraph",
    );
    // A step that drafts says what its agent is doing, as a draft does.
    expect(step({ planStep: { mode: "draft", subgraph: "sales" } })).toBe(
      "Drafting types, links and mappings",
    );
  });

  it("waits while queued, or to retry", () => {
    const queued = gen({
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      startedAt: undefined,
    });
    expect(generationProgress(queued, MIN, T0)).toMatchObject({
      fraction: 0,
      elapsedMs: 0,
      step: "Waiting to start",
    });
    expect(generationProgress({ ...queued, attempts: 1 }, MIN, T0).step).toBe(
      "Waiting to retry",
    );
    // One Helix's own restart stopped before its turn began is given back
    // uncounted: its error alone says an attempt ran.
    expect(
      generationProgress(
        {
          ...queued,
          attempts: 0,
          error: "Helix restarted during the attempt; Helix will retry",
        },
        MIN,
        T0,
      ).step,
    ).toBe("Waiting to retry");
  });

  it("ends full, or unmeasured when it failed", () => {
    expect(
      generationProgress(
        gen({
          status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
          finishedAt: iso(T0 + 3 * MIN),
        }),
        MIN,
        T0 + 60 * MIN,
      ),
    ).toMatchObject({ fraction: 1, remainingMs: 0, elapsedMs: 3 * MIN });
    expect(
      generationProgress(
        gen({ status: "ONTOLOGY_GENERATION_STATUS_FAILED" }),
        MIN,
        T0,
      ),
    ).toMatchObject({ fraction: null, step: "Stopped" });
  });
});

describe("a draft's agent", () => {
  const running = (
    progress: OntologyGeneration["progress"],
  ): OntologyGeneration => ({
    id: "gen_1",
    status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
    startedAt: iso(T0),
    progress,
  });

  it("names what the agent is doing as its step, and when it is wrapping up", () => {
    expect(
      generationProgress(
        running({ phase: "ONTOLOGY_GENERATION_PHASE_READING" }),
        15 * MIN,
        T0 + 5 * MIN,
      ),
    ).toEqual({
      // The bar still runs against the usual time: the caps say nothing of
      // when a draft is done.
      fraction: 1 / 3,
      span: null,
      remainingMs: 10 * MIN,
      overdue: false,
      elapsedMs: 5 * MIN,
      step: "Reading tables and documents",
    });
    expect(
      generationProgress(
        running({
          phase: "ONTOLOGY_GENERATION_PHASE_WRITING",
          wrappingUp: true,
        }),
        MIN,
        T0,
      ).step,
    ).toBe("Writing types, links and mappings · wrapping up");
    // A phase this build doesn't know, or none yet, drafts.
    for (const phase of [
      undefined,
      "ONTOLOGY_GENERATION_PHASE_UNSPECIFIED",
      "ONTOLOGY_GENERATION_PHASE_NEW",
    ] as const)
      expect(
        generationProgress(
          running({
            phase: phase as OntologyGenerationPhase | undefined,
          }),
          MIN,
          T0,
        ).step,
      ).toBe("Drafting types, links and mappings");
    // Every phase has words.
    expect(Object.values(PHASE_TEXT).every(Boolean)).toBe(true);
  });

  it("says it waits for the model once its turn starts", () => {
    expect(
      generationProgress(
        running({ phase: "ONTOLOGY_GENERATION_PHASE_WAITING" }),
        MIN,
        T0,
      ).step,
    ).toBe("Waiting for the model");
    expect(draftStage("ONTOLOGY_GENERATION_PHASE_WAITING")).toBe(0);
  });

  it("notes the model call that failed last while the draft is live, not on a retry or once it ended", () => {
    const note =
      "Ollama was unavailable for the last model call (HTTP 500); Helix will retry";
    const gen = (g: Partial<OntologyGeneration>): OntologyGeneration => ({
      id: "gen_1",
      progress: { failedCall: ` ${note} ` },
      ...g,
    });
    expect(
      failedCallNote(gen({ status: "ONTOLOGY_GENERATION_STATUS_RUNNING" })),
    ).toBe(note);
    // Waiting to continue after the model failed: no attempt counted.
    expect(
      failedCallNote(gen({ status: "ONTOLOGY_GENERATION_STATUS_QUEUED" })),
    ).toBe(note);
    // A retry says its own error.
    for (const retry of [{ attempts: 1 }, { error: "Ollama is unavailable" }])
      expect(
        failedCallNote(
          gen({ status: "ONTOLOGY_GENERATION_STATUS_QUEUED", ...retry }),
        ),
      ).toBe("");
    for (const status of [
      "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      "ONTOLOGY_GENERATION_STATUS_FAILED",
      "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT",
      "ONTOLOGY_GENERATION_STATUS_CANCELLED",
    ] as const)
      expect(failedCallNote(gen({ status }))).toBe("");
    // None failed, or none worded.
    expect(
      failedCallNote({
        id: "gen_1",
        status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
      }),
    ).toBe("");
    expect(
      failedCallNote(
        gen({
          status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
          progress: { failedCall: "  " },
        }),
      ),
    ).toBe("");
  });

  it("says a queued draft continues, and why it stopped", () => {
    expect(
      generationProgress(
        {
          id: "gen_1",
          status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
          progress: {
            stopped: "ONTOLOGY_GENERATION_STOP_CONTEXT",
            continues: 1,
          },
        },
        MIN,
        T0,
      ).step,
    ).toBe("Continuing: its conversation grew too long for the model");
  });

  it("puts each phase in its stage", () => {
    expect(draftStage(undefined)).toBe(0);
    expect(draftStage("ONTOLOGY_GENERATION_PHASE_PREPARING")).toBe(0);
    expect(draftStage("ONTOLOGY_GENERATION_PHASE_READING")).toBe(0);
    expect(draftStage("ONTOLOGY_GENERATION_PHASE_CHECKING_KEYS")).toBe(1);
    expect(draftStage("ONTOLOGY_GENERATION_PHASE_WRITING")).toBe(1);
    for (const phase of [
      "ONTOLOGY_GENERATION_PHASE_DRY_RUN",
      "ONTOLOGY_GENERATION_PHASE_PREVIEWING",
      "ONTOLOGY_GENERATION_PHASE_EVALUATING",
      "ONTOLOGY_GENERATION_PHASE_CHECKING",
      "ONTOLOGY_GENERATION_PHASE_FINISHING",
    ] as const)
      expect(draftStage(phase)).toBe(2);
  });

  it("says why a draft stopped early, and nothing when it didn't", () => {
    expect(
      stoppedText({ stopped: "ONTOLOGY_GENERATION_STOP_WALL", continues: 2 }),
    ).toBe("It ran out of time, after continuing 2 times.");
    expect(
      stoppedText({ stopped: "ONTOLOGY_GENERATION_STOP_USD", continues: 1 }),
    ).toBe("It spent its budget, after continuing once.");
    expect(stoppedText({ stopped: "ONTOLOGY_GENERATION_STOP_STEPS" })).toBe(
      "It used all its steps.",
    );
    expect(
      stoppedText({ stopped: "ONTOLOGY_GENERATION_STOP_UNSPECIFIED" }),
    ).toBe("");
    expect(stoppedText(null)).toBe("");
    expect(stoppedOf({ stopped: "ONTOLOGY_GENERATION_STOP_MODEL" })).toBe(
      "ONTOLOGY_GENERATION_STOP_MODEL",
    );
    expect(
      stoppedText({ stopped: "ONTOLOGY_GENERATION_STOP_UNFINISHED" }),
    ).toBe("It stopped before accounting for every source.");
    expect(Object.keys(STOP_TEXT)).toHaveLength(7);
  });

  it("counts what it used against its caps", () => {
    expect(
      agentStats({
        steps: 42,
        maxSteps: 200,
        usd: 1.2,
        maxUsd: 10,
        elapsedSecs: 700,
        maxWallSecs: 2400,
        tablesRead: 3,
        tables: 5,
      }),
    ).toEqual([
      { label: "Steps", value: "42 of 200" },
      { label: "Tables read", value: "3 of 5" },
      { label: "Spend", value: "$1.20 of $10.00" },
      { label: "Time", value: "12 of 40 min" },
    ]);
    // Documents alone have no tables; a draft that continued says so.
    expect(
      agentStats({
        continues: 1,
        maxContinues: 2,
        maxSteps: 200,
        maxUsd: 10,
        maxWallSecs: 2400,
      }),
    ).toEqual([
      { label: "Steps", value: "0 of 200" },
      { label: "Spend", value: "$0.00 of $10.00" },
      { label: "Time", value: "0 of 40 min" },
      { label: "Continued", value: "1 of 2 times" },
    ]);
    // A continue still queued carries no caps (the store knows none): its
    // counts show alone, never "of 0".
    expect(
      agentStats({
        steps: 0,
        usd: 0,
        elapsedSecs: 0,
        tablesRead: 2,
        tables: 3,
      }),
    ).toEqual([
      { label: "Steps", value: "0" },
      { label: "Tables read", value: "2 of 3" },
      { label: "Spend", value: "$0.00" },
      { label: "Time", value: "0 min" },
    ]);
  });
});

describe("the time in words", () => {
  it("says the time left, rounded up past a minute", () => {
    expect(timeLeft(30_000)).toBe("Less than a minute left");
    expect(timeLeft(61_000)).toBe("About 2 min left");
    expect(timeLeft(59 * MIN)).toBe("About 59 min left");
    expect(timeLeft(60 * MIN)).toBe("About 1 h left");
    expect(timeLeft(75 * MIN)).toBe("About 1 h 15 min left");
  });

  it("says the time so far", () => {
    expect(timeSoFar(42_000)).toBe("Under a minute so far");
    expect(timeSoFar(185_000)).toBe("3 min so far");
  });

  it("puts the time left first, then that it's late, then the time so far", () => {
    const base = {
      fraction: 0.5,
      span: null,
      overdue: false,
      elapsedMs: 0,
      step: "",
    };
    expect(progressLine({ ...base, remainingMs: 2 * MIN })).toBe(
      "About 2 min left",
    );
    expect(
      progressLine({
        ...base,
        remainingMs: null,
        overdue: true,
        elapsedMs: 20 * MIN,
      }),
    ).toBe("Taking longer than usual · 20 min so far");
    expect(progressLine({ ...base, remainingMs: null, elapsedMs: 5000 })).toBe(
      "Under a minute so far",
    );
    expect(progressLine({ ...base, remainingMs: null })).toBe("");
    // Done, it says how long it took.
    expect(
      progressLine({ ...base, fraction: 1, remainingMs: 0, elapsedMs: 9000 }),
    ).toBe("Took under a minute");
    expect(
      progressLine({
        ...base,
        fraction: 1,
        remainingMs: 0,
        elapsedMs: 3 * MIN,
      }),
    ).toBe("Took 3 min");
    expect(progressLine({ ...base, fraction: 1, remainingMs: 0 })).toBe("");
  });
});

describe("the jobs this browser follows", () => {
  const job = (id: string, at: number, kind: WatchedJob["kind"] = "load") => ({
    kind,
    ontologyId: "ont_1",
    id,
    at,
  });

  it("reads anything, keeping well-formed jobs under a day old, newest first", () => {
    expect(parseWatched(null, T0)).toEqual([]);
    expect(parseWatched("{", T0)).toEqual([]);
    expect(parseWatched('{"kind":"load"}', T0)).toEqual([]);
    const raw = JSON.stringify([
      job("old", T0 - WATCH_MS),
      job("a", T0 - 2),
      { ...job("b", T0 - 1), extra: true },
      { ...job("c", T0), kind: "question" },
      { ...job("", T0) },
      { ...job("d", T0), ontologyId: 5 },
      null,
      "x",
    ]);
    expect(parseWatched(raw, T0)).toEqual([job("b", T0 - 1), job("a", T0 - 2)]);
    const many = JSON.stringify(
      [1, 2, 3, 4, 5].map((n) => job(`j${n}`, T0 - n)),
    );
    expect(parseWatched(many, T0).map((j) => j.id)).toEqual(["j1", "j2", "j3"]);
  });

  it("adds a job first, once, and keeps the newest few", () => {
    const list = [job("a", 2), job("b", 1)];
    expect(withJob(list, job("b", 3))).toEqual([job("b", 3), job("a", 2)]);
    expect(withJob(list, job("b", 3, "generation"))).toHaveLength(3);
    expect(
      withJob([job("a", 3), job("b", 2), job("c", 1)], job("d", 4)),
    ).toHaveLength(MAX_WATCHED);
    expect(withoutJob(list, "load", "a")).toEqual([job("b", 1)]);
    expect(withoutJob(list, "generation", "a")).toEqual(list);
  });

  it("leaves a job to the pages that show it", () => {
    const gen = job("gen_1", 0, "generation"),
      load = job("load_1", 0);
    expect(shownOn(gen, "/ontology/ont_1")).toBe(true);
    expect(shownOn(load, "/ontology/ont_1")).toBe(true);
    expect(shownOn(gen, "/ontology/ont_1/generations/gen_1")).toBe(true);
    expect(shownOn(gen, "/ontology/ont_1/generations/gen_2")).toBe(false);
    expect(shownOn(load, "/ontology/ont_1/loads/load_1")).toBe(true);
    expect(shownOn(load, "/ontology/ont_1/loads/load_2")).toBe(false);
    expect(shownOn(load, "/ontology/ont_1/generations/load_1")).toBe(false);
    expect(shownOn(gen, "/ontology/ont_2")).toBe(false);
    expect(shownOn(gen, "/data")).toBe(false);
    // The sample's tour shows the sample's jobs only.
    expect(shownOn(load, "/ontology/sample", "ont_1")).toBe(true);
    expect(shownOn(load, "/ontology/sample", "ont_9")).toBe(false);
    expect(shownOn(load, "/ontology/sample")).toBe(false);
  });

  describe("in storage", () => {
    let store: Map<string, string>;
    beforeEach(() => {
      store = new Map();
      vi.stubGlobal("localStorage", {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => void store.set(k, v),
        removeItem: (k: string) => void store.delete(k),
      });
      vi.useFakeTimers({ now: T0 });
    });
    afterEach(() => {
      vi.useRealTimers();
      vi.unstubAllGlobals();
    });
    const kept = (ws: string) =>
      JSON.parse(store.get("foundry.jobs.watched.v1:" + ws) ?? "[]");

    it("follows, hands on and stops following per workspace", () => {
      watchJob("ws_a", { kind: "generation", ontologyId: "o", id: "g" });
      expect(kept("ws_a")).toEqual([
        { kind: "generation", ontologyId: "o", id: "g", at: T0 },
      ]);
      expect(kept("ws_b")).toEqual([]);
      followJob("ws_a", kept("ws_a")[0], { kind: "load", id: "l" });
      expect(kept("ws_a")).toEqual([
        { kind: "load", ontologyId: "o", id: "l", at: T0 },
      ]);
      unwatchJob("ws_a", "load", "l");
      expect(store.has("foundry.jobs.watched.v1:ws_a")).toBe(false);
    });

    it("tells its subscribers of a change, here or in another tab", () => {
      const added: string[] = [],
        removed: string[] = [];
      vi.stubGlobal("window", {
        addEventListener: (type: string) => added.push(type),
        removeEventListener: (type: string) => removed.push(type),
      });
      const heard = vi.fn(),
        stop = subscribeWatched(heard);
      expect(added).toEqual(["storage"]);
      watchJob("ws_a", { kind: "load", ontologyId: "o", id: "l" });
      expect(heard).toHaveBeenCalledTimes(1);
      // Read again only when the stored list changes.
      expect(readWatched("ws_a")).toBe(readWatched("ws_a"));
      stop();
      expect(removed).toEqual(["storage"]);
      unwatchJob("ws_a", "load", "l");
      expect(heard).toHaveBeenCalledTimes(1);
      expect(readWatched("ws_a")).toEqual([]);
    });

    it("keeps nothing, and breaks nothing, when storage is blocked", () => {
      vi.stubGlobal("localStorage", {
        getItem: () => {
          throw new Error("blocked");
        },
        setItem: () => {
          throw new Error("blocked");
        },
        removeItem: () => {
          throw new Error("blocked");
        },
      });
      expect(() =>
        watchJob("ws_a", { kind: "load", ontologyId: "o", id: "l" }),
      ).not.toThrow();
      expect(() => unwatchJob("ws_a", "load", "l")).not.toThrow();
    });
  });
});
