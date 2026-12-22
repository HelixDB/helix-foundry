import { beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "@/web/api";
import { founderAsked, jobSeen, jobStarted, trackEvent } from "@/web/analytics";
import {
  cancelSyncs,
  connectorsQuery,
  syncConnector,
} from "@/web/areas/data/data-api";
import {
  documentQueries,
  moveDocument,
} from "@/web/areas/documents/documents-api";
import {
  answerGeneration,
  askQuestion,
  cancelGeneration,
  cancelQuestion,
  createLoad,
  createOntologyPlan,
  draftGoal,
  generateOntology,
  ontologyQueries,
  planQueries,
  proposeOntologyPlan,
  proposeOntologySubgraphs,
  reloadLoad,
  researchCompany,
  reviseOntologyVersion,
  runOntologyPlan,
  setCurrentLoad,
  setCurrentVersion,
  verifyOntologySubgraph,
} from "@/web/areas/ontology/queries";
import { deleteReviewDecision, settleReview } from "@/web/areas/reviews/api";
import { EMPTY_STREAM } from "@/web/areas/agent/model";
import {
  agentQueries,
  dismissAgentAction,
  editQueuedMessage,
  executeAgentAction,
  pairAgentHelper,
  removeQueuedMessage,
  revokeAgentHelper,
  sendAgentMessage,
  setAgentRuntime,
  turnEvents,
} from "@/web/areas/agent/queries";
import { cancelPlan, resumePlan } from "@/web/areas/workspace/plan";
import {
  addQuestionVisual,
  createDashboard,
  deleteDashboard,
  pinDashboard,
  publishDashboard,
  unpublishDashboard,
  updateDashboard,
} from "@/web/areas/dashboards/queries";

// The API calls that report a custom event (src/web/analytics.ts): once the
// WFE accepts them, and never when it refuses; those that start a job start
// it (jobStarted) or report why the WFE refused it.

vi.mock("@/web/api", async (actual) => ({
  ...(await actual<typeof import("@/web/api")>()),
  api: vi.fn(),
}));
vi.mock("@/web/analytics", async (actual) => ({
  // What a call reports is its own: only the reporting is watched.
  sizeBucket: (await actual<typeof import("@/web/analytics")>()).sizeBucket,
  founderAsked: vi.fn(),
  jobSeen: vi.fn(),
  jobStarted: vi.fn(),
  trackEvent: vi.fn(),
  trackBeforeLeaving: vi.fn(),
}));
const call = vi.mocked(api);

beforeEach(() => {
  call.mockReset().mockResolvedValue({
    generation: { id: "gen_1" },
    load: { id: "load_1" },
    question: { id: "q_1" },
    sync: { id: "sync_1" },
  });
  vi.mocked(trackEvent).mockClear();
  vi.mocked(jobStarted).mockClear();
  vi.mocked(jobSeen).mockClear();
  vi.mocked(founderAsked).mockClear();
});

const cases: [string, () => Promise<unknown>, unknown[]][] = [
  ["a document move", () => moveDocument("ws", "d1", "s1"), ["document_moved"]],
  [
    "a version made current",
    () => setCurrentVersion("ws", "o", { versionId: "v2" }),
    ["version_made_current"],
  ],
  [
    "a load made current",
    () => setCurrentLoad("ws", "o", "l1"),
    ["load_made_current"],
  ],
  [
    "a cancelled generation",
    () => cancelGeneration("ws", "o", "g1"),
    ["generation_cancelled"],
  ],
  [
    "a cancelled question",
    () => cancelQuestion("ws", "o", "q1"),
    ["question_cancelled"],
  ],
  [
    "a settled resolve review",
    () =>
      settleReview("ws", "o", "r1", {
        decision: { resolve: { notInData: true } },
      }),
    ["review_settled", { kind: "resolve" }],
  ],
  [
    "a settled property review",
    () =>
      settleReview("ws", "o", "r1", { decision: { prop: { boolean: false } } }),
    ["review_settled", { kind: "prop" }],
  ],
  [
    "an approved held claim",
    () =>
      settleReview("ws", "o", "r1", {
        decision: { release: { statementHash: "a".repeat(64) } },
      }),
    ["review_settled", { kind: "release" }],
  ],
  [
    "a rejected held claim",
    () =>
      settleReview("ws", "o", "r1", {
        decision: { reject: { statementHash: "a".repeat(64) } },
      }),
    ["review_settled", { kind: "reject" }],
  ],
  [
    "a removed decision",
    () => deleteReviewDecision("ws", "o", "d1"),
    ["review_decision_removed"],
  ],
  [
    "a cancelled sync",
    () => cancelSyncs("ws", "stripe", ["s1"]),
    ["connector_sync_cancelled", { kind: "stripe" }],
  ],
  ["a cancelled plan", () => cancelPlan("ws"), ["plan_cancelled"]],
  ["a resumed plan", () => resumePlan("ws"), ["plan_resumed"]],
];

describe("custom events of API calls", () => {
  it.each(cases)("reports %s once it is accepted", async (_, run, event) => {
    await run();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([event]);
  });

  it.each(cases)("reports nothing when %s is refused", async (_, run) => {
    call.mockRejectedValueOnce(new Error("refused"));
    await expect(run()).rejects.toThrow("refused");
    expect(trackEvent).not.toHaveBeenCalled();
  });

  // A confirm whose syncs all ended has nothing to cancel: no call, and no
  // cancel reported.
  it("cancels nothing and reports nothing without a live sync", async () => {
    await cancelSyncs("ws", "stripe", []);
    expect(call).not.toHaveBeenCalled();
    expect(trackEvent).not.toHaveBeenCalled();
  });

  // A cut in two subgraphs; an event carries their number, never a name.
  const PARTITION = {
    subgraphs: {
      core: { description: "Customers." },
      billing: { description: "Invoices.", uses: ["core"] },
    },
    homes: { types: { Customer: "core", Invoice: "billing" } },
  };
  const jobs: [string, () => Promise<unknown>, unknown[], string | null][] = [
    [
      "a sync, with where it was queued",
      () => syncConnector("ws", "c1", "connection"),
      [{ job: "sync", from: "connection" }, "sync_1"],
      null,
    ],
    [
      "a generation, with its source",
      () => generateOntology("ws", "o", { sample: "acme" }),
      [{ job: "generation", source: "sample" }, "gen_1"],
      "generation_refused",
    ],
    [
      "a revision's preview",
      () => reviseOntologyVersion("ws", "o", "v", { edits: [], dryRun: true }),
      [{ job: "revision", mode: "preview" }, "gen_1"],
      "revision_refused",
    ],
    [
      "a revision that saves",
      () => reviseOntologyVersion("ws", "o", "v", { edits: [] }),
      [{ job: "revision", mode: "save" }, "gen_1"],
      "revision_refused",
    ],
    [
      "a split's check, with how many subgraphs",
      () =>
        reviseOntologyVersion("ws", "o", "v", {
          partition: PARTITION,
          dryRun: true,
        }),
      [{ job: "split", mode: "preview", subgraphs: "2-9" }, "gen_1"],
      "split_refused",
    ],
    [
      "a split that creates its version",
      () => reviseOntologyVersion("ws", "o", "v", { partition: PARTITION }),
      [{ job: "split", mode: "save", subgraphs: "2-9" }, "gen_1"],
      "split_refused",
    ],
    [
      "a load",
      () => createLoad("ws", "o", { versionId: "v", clientToken: "t" }),
      [{ job: "load" }, "load_1"],
      "load_refused",
    ],
    [
      "a question",
      () =>
        askQuestion("ws", "o", {
          loadId: "l",
          question: "?",
          clientToken: "t",
        }),
      [{ job: "question" }, "q_1"],
      "question_refused",
    ],
    [
      "a question sent a scope, by its kind only",
      () =>
        askQuestion("ws", "o", {
          loadId: "l",
          question: "?",
          clientToken: "t",
          scope: { pick: { subgraphs: ["billing"] } },
        }),
      [{ job: "question", scope: "pick" }, "q_1"],
      "question_refused",
    ],
    [
      "a question asked of every subgraph",
      () =>
        askQuestion("ws", "o", {
          loadId: "l",
          question: "?",
          clientToken: "t",
          scope: { all: {} },
        }),
      [{ job: "question", scope: "all" }, "q_1"],
      "question_refused",
    ],
    [
      "a question sent auto",
      () =>
        askQuestion("ws", "o", {
          loadId: "l",
          question: "?",
          clientToken: "t",
          scope: { auto: {} },
        }),
      [{ job: "question", scope: "auto" }, "q_1"],
      "question_refused",
    ],
    [
      "the sample's load",
      () =>
        createLoad(
          "ws",
          "o",
          { versionId: "v", clientToken: "t" },
          { since: "2026-11-24T10:00:00Z" },
        ),
      [{ job: "load", sample: { since: "2026-11-24T10:00:00Z" } }, "load_1"],
      "load_refused",
    ],
    [
      "the sample's first question",
      () =>
        askQuestion(
          "ws",
          "o",
          { loadId: "l", question: "?", clientToken: "t" },
          {},
        ),
      [{ job: "question", sample: {} }, "q_1"],
      "question_refused",
    ],
  ];

  it.each(jobs)("starts %s once it is accepted", async (_, run, started) => {
    await run();
    expect(vi.mocked(jobStarted).mock.calls).toEqual([started]);
    expect(trackEvent).not.toHaveBeenCalled();
  });

  it.each(jobs)(
    "reports why %s was refused, and starts nothing",
    async (_, run, __, refused) => {
      call.mockRejectedValueOnce(new ApiError("slow down", 429));
      await expect(run()).rejects.toThrow("slow down");
      call.mockRejectedValueOnce(new ApiError("over the cap", 400));
      await expect(run()).rejects.toThrow("over the cap");
      call.mockRejectedValueOnce(new TypeError("Failed to fetch"));
      await expect(run()).rejects.toThrow("Failed to fetch");
      expect(jobStarted).not.toHaveBeenCalled();
      expect(vi.mocked(trackEvent).mock.calls).toEqual(
        refused
          ? [
              [refused, { reason: "rate_limit" }],
              [refused, { reason: "refused" }],
              [refused, { reason: "error" }],
            ]
          : [],
      );
    },
  );

  it("starts a subgraph reload by its live reload job, never naming one", async () => {
    call.mockResolvedValueOnce({
      load: {
        id: "load_1",
        jobs: [
          { id: "job_r", kind: "reload", status: "queued" },
          { id: "job_l", kind: "load", status: "succeeded" },
        ],
      },
    });
    await reloadLoad("ws", "o", "load_1", {
      subgraphs: ["billing", "core"],
      clientToken: "t",
    });
    call.mockResolvedValueOnce({
      load: {
        id: "load_1",
        jobs: [{ id: "job_m", kind: "reload", status: "running" }],
      },
    });
    await reloadLoad("ws", "o", "load_1", {
      subgraphs: ["billing"],
      versionId: "v8",
      clientToken: "t2",
    });
    expect(call.mock.calls[0]![0]).toBe(
      "/v1/workspaces/ws/foundry/ontologies/o/loads/load_1:reload",
    );
    expect(vi.mocked(jobStarted).mock.calls).toEqual([
      [{ job: "reload", mode: "same", subgraphs: 2 }, "job_r"],
      [{ job: "reload", mode: "remap", subgraphs: 1 }, "job_m"],
    ]);
    expect(trackEvent).not.toHaveBeenCalled();
  });

  it("reports why a subgraph reload was refused, and starts nothing", async () => {
    const run = () =>
      reloadLoad("ws", "o", "load_1", {
        subgraphs: ["billing"],
        clientToken: "t",
      });
    call.mockRejectedValueOnce(new ApiError("slow down", 429));
    await expect(run()).rejects.toThrow("slow down");
    call.mockRejectedValueOnce(new ApiError("needs a full load", 400));
    await expect(run()).rejects.toThrow("needs a full load");
    call.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(run()).rejects.toThrow("Failed to fetch");
    expect(jobStarted).not.toHaveBeenCalled();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["subgraph_reload_refused", { reason: "rate_limit" }],
      ["subgraph_reload_refused", { reason: "refused" }],
      ["subgraph_reload_refused", { reason: "error" }],
    ]);
  });

  it("reports how a generation's questions were answered, and carries its end on", async () => {
    await answerGeneration("ws", "o", "g1", {
      answers: [{ questionId: "q1", text: "x" }],
      round: 1,
    });
    await answerGeneration("ws", "o", "g1", {
      answers: [{ questionId: "q1", options: ["A"] }],
      useDefaults: true,
      round: 1,
    });
    await answerGeneration("ws", "o", "g1", {
      answers: [],
      useDefaults: true,
      round: 1,
    });
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["generation_answered", { with: "answers" }],
      ["generation_answered", { with: "some_defaults" }],
      ["generation_answered", { with: "defaults" }],
    ]);
    // Remembered for its end, without reporting a second start.
    expect(vi.mocked(jobStarted).mock.calls[0]).toEqual([
      { job: "generation", source: "ai" },
      "gen_1",
      false,
    ]);
  });

  it("reports why answers were refused, and carries nothing on", async () => {
    call.mockRejectedValueOnce(new ApiError("not waiting", 400));
    await expect(
      answerGeneration("ws", "o", "g1", {
        answers: [],
        useDefaults: true,
        round: 1,
      }),
    ).rejects.toThrow("not waiting");
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["generation_answer_refused", { reason: "refused" }],
    ]);
    expect(jobStarted).not.toHaveBeenCalled();
  });

  it("says a split was refused because splitting is off, apart from other refusals", async () => {
    call.mockRejectedValueOnce(
      new ApiError(
        "splitting an ontology into subgraphs is off in this deployment",
        400,
        9,
        [{ reason: "FOUNDRY_SUBGRAPH_SPLIT_OFF" }],
      ),
    );
    await expect(
      reviseOntologyVersion("ws", "o", "v", {
        partition: PARTITION,
        dryRun: true,
      }),
    ).rejects.toThrow("is off in this deployment");
    // The same reason on an edit is no split's refusal.
    call.mockRejectedValueOnce(
      new ApiError("refused", 400, 9, [
        { reason: "FOUNDRY_SUBGRAPH_SPLIT_OFF" },
      ]),
    );
    await expect(
      reviseOntologyVersion("ws", "o", "v", { edits: [] }),
    ).rejects.toThrow("refused");
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["split_refused", { reason: "off" }],
      ["revision_refused", { reason: "refused" }],
    ]);
    expect(jobStarted).not.toHaveBeenCalled();
  });

  it("reports what a set-current did with the load, only when the WFE says", async () => {
    const made = async (loadMove: unknown) => {
      vi.mocked(trackEvent).mockClear();
      call.mockResolvedValueOnce({ version: { id: "v2" }, loadMove });
      await setCurrentVersion("ws", "o", { versionId: "v2" });
      return vi.mocked(trackEvent).mock.calls;
    };
    expect(
      await made({ loadId: "l1", fromVersionId: "v1", moved: {} }),
    ).toEqual([["version_made_current"], ["load_move", { outcome: "moved" }]]);
    expect(
      await made({
        loadId: "l1",
        kept: { reason: "FOUNDRY_LOAD_KEPT_REASON_NEEDS_LOAD", message: "m" },
      }),
    ).toEqual([
      ["version_made_current"],
      ["load_move", { outcome: "needs_load" }],
    ]);
    expect(
      await made({
        loadId: "l1",
        kept: { reason: "FOUNDRY_LOAD_KEPT_REASON_BUSY", message: "m" },
      }),
    ).toEqual([["version_made_current"], ["load_move", { outcome: "busy" }]]);
    // An ontology nobody split: no word of its load, so no event of it.
    for (const none of [undefined, null, {}, { moved: {} }, "moved"])
      expect(await made(none)).toEqual([["version_made_current"]]);
  });

  it("leaves a generation already live unreported: callers follow it", async () => {
    call.mockRejectedValueOnce(new ApiError("already live", 409));
    await expect(generateOntology("ws", "o", {})).rejects.toThrow();
    expect(trackEvent).not.toHaveBeenCalled();
  });
});

describe("subgraph plans' events", () => {
  const entry = (mode: "draft" | "redraft") => ({
    name: "core",
    description: "Customers.",
    sources: [{ set: "s" }],
    mode,
  });
  const reason = (r: string) =>
    new ApiError("refused", 400, 9, [{ reason: r }]);

  it("reports a proposal by where it was asked for, and its refusal by its plan reason", async () => {
    await proposeOntologyPlan("ws", "o", { goal: "x" }, "wizard");
    await proposeOntologyPlan("ws", "o", {}, "generate");
    for (const [r, why] of [
      ["FOUNDRY_SUBGRAPH_BASE_UNSPLIT", "base_unsplit"],
      ["FOUNDRY_SUBGRAPH_BASE_SPLIT", "base_split"],
      ["FOUNDRY_SUBGRAPH_PLAN_LIVE", "plan_live"],
      ["FOUNDRY_SUBGRAPH_SPLIT_OFF", "off"],
    ]) {
      call.mockRejectedValueOnce(reason(r!));
      await expect(
        proposeOntologyPlan("ws", "o", {}, "generate"),
      ).rejects.toThrow("refused");
      expect(vi.mocked(trackEvent).mock.calls.at(-1)).toEqual([
        "plan_refused",
        { reason: why },
      ]);
    }
    call.mockRejectedValueOnce(new ApiError("slow down", 429));
    await expect(
      proposeOntologyPlan("ws", "o", {}, "generate"),
    ).rejects.toThrow();
    // A live generation is followed, not reported.
    call.mockRejectedValueOnce(new ApiError("already live", 409));
    await expect(
      proposeOntologyPlan("ws", "o", {}, "wizard"),
    ).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls.slice(0, 2)).toEqual([
      ["plan_proposed", { source: "wizard" }],
      ["plan_proposed", { source: "generate" }],
    ]);
    expect(vi.mocked(trackEvent).mock.calls.at(-1)).toEqual([
      "plan_refused",
      { reason: "rate_limit" },
    ]);
    expect(vi.mocked(trackEvent).mock.calls).toHaveLength(7);
  });

  it("reports a split proposal and its refusal, and leaves a live generation to its caller", async () => {
    await proposeOntologySubgraphs("ws", "o", "v");
    call.mockRejectedValueOnce(reason("FOUNDRY_SUBGRAPH_PLAN_LIVE"));
    await expect(proposeOntologySubgraphs("ws", "o", "v")).rejects.toThrow();
    call.mockRejectedValueOnce(new ApiError("already live", 409));
    await expect(proposeOntologySubgraphs("ws", "o", "v")).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["plan_proposed", { source: "split" }],
      ["plan_refused", { reason: "plan_live" }],
    ]);
  });

  it("reports a subgraph verified, and nothing when the WFE refuses it", async () => {
    call.mockRejectedValueOnce(new ApiError("changed", 400, 9));
    await expect(
      verifyOntologySubgraph("ws", "o", "v", "core", "sha256:00"),
    ).rejects.toThrow();
    await verifyOntologySubgraph("ws", "o", "v", "core", "sha256:00");
    expect(vi.mocked(trackEvent).mock.calls).toEqual([["subgraph_verified"]]);
  });

  it("reports a person's plan by its mode and whether it redrafts dependents, and its refusal", async () => {
    await createOntologyPlan("ws", "o", {
      plan: { entries: [entry("draft")] },
    });
    await createOntologyPlan("ws", "o", {
      plan: { entries: [entry("redraft")], includeDependents: true },
    });
    call.mockRejectedValueOnce(reason("FOUNDRY_SUBGRAPH_PLAN_LIVE"));
    await expect(
      createOntologyPlan("ws", "o", { plan: { entries: [entry("draft")] } }),
    ).rejects.toThrow();
    call.mockRejectedValueOnce(new ApiError("bad plan", 400, 3));
    await expect(
      createOntologyPlan("ws", "o", { plan: { entries: [] } }),
    ).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["plan_created", { mode: "add", dependents: false }],
      ["plan_created", { mode: "redraft", dependents: true }],
      ["plan_refused", { reason: "plan_live" }],
      ["plan_refused", { reason: "refused" }],
    ]);
  });

  it("follows a proposal's end without reporting its start twice", async () => {
    await proposeOntologyPlan("ws", "o", {}, "generate");
    await proposeOntologySubgraphs("ws", "o", "v");
    expect(vi.mocked(jobStarted).mock.calls).toEqual([
      [{ job: "proposal", kind: "plan" }, "gen_1", false],
      [{ job: "proposal", kind: "split" }, "gen_1", false],
    ]);
  });

  describe("a plan's run", () => {
    const step = (
      generationId: string,
      status: string,
      mode: "draft" | "exports" = "draft",
    ) => ({ generationId, status, mode });
    const plan = (state: string, over: object = {}) =>
      ({
        id: "plan_1",
        state,
        revision: 3,
        plan: { entries: [entry("draft"), entry("draft")] },
        steps: [],
        ...over,
      }) as never;

    it("reports a confirm with its size, follows the run and the step it queued", async () => {
      call.mockResolvedValueOnce({
        plan: plan("running", {
          steps: [step("gen_s0", "ONTOLOGY_GENERATION_STATUS_QUEUED")],
        }),
      });
      await runOntologyPlan("ws", "o", plan("proposed"), {
        revision: 3,
        confirm: { reviewAfterFirst: false },
      });
      call.mockResolvedValueOnce({ plan: plan("running") });
      await runOntologyPlan("ws", "o", plan("proposed"), {
        revision: 3,
        confirm: {},
      });
      expect(vi.mocked(trackEvent).mock.calls).toEqual([
        ["plan_confirmed", { subgraphs: "2-9", review_after_first: false }],
        ["plan_confirmed", { subgraphs: "2-9", review_after_first: true }],
      ]);
      expect(vi.mocked(jobStarted).mock.calls).toEqual([
        [{ job: "plan" }, "plan_1", false],
        [{ job: "step", mode: "draft" }, "gen_s0", false],
        [{ job: "plan" }, "plan_1", false],
      ]);
      // Its answer is a read of it: how it stands now, and its steps.
      expect(vi.mocked(jobSeen).mock.calls[0]).toEqual([
        "plan",
        [{ id: "plan_1", status: "running", holdReason: undefined }],
      ]);
      expect(vi.mocked(jobSeen).mock.calls[1]).toEqual([
        "step",
        [{ id: "gen_s0", status: "ONTOLOGY_GENERATION_STATUS_QUEUED" }],
      ]);
    });

    it("reports a continue by the hold it clears, and follows only a step it queued", async () => {
      const live = step("gen_s1", "ONTOLOGY_GENERATION_STATUS_RUNNING");
      call.mockResolvedValueOnce({
        plan: plan("running", {
          steps: [
            step("gen_x", "ONTOLOGY_GENERATION_STATUS_QUEUED", "exports"),
          ],
        }),
      });
      await runOntologyPlan(
        "ws",
        "o",
        plan("holding", { holdReason: "exports_wanted" }),
        { revision: 3, continue: { exports: "ONTOLOGY_PLAN_EXPORTS_APPLY" } },
      );
      // A step already live before the call isn't this call's.
      call.mockResolvedValueOnce({ plan: plan("running", { steps: [live] }) });
      await runOntologyPlan(
        "ws",
        "o",
        plan("holding", { holdReason: "paused", steps: [live] }),
        { revision: 3, continue: {} },
      );
      expect(vi.mocked(trackEvent).mock.calls).toEqual([
        ["plan_continued", { reason: "exports_wanted" }],
        ["plan_continued", { reason: "paused" }],
      ]);
      expect(vi.mocked(jobStarted).mock.calls).toEqual([
        [{ job: "plan" }, "plan_1", false],
        [{ job: "step", mode: "exports" }, "gen_x", false],
        [{ job: "plan" }, "plan_1", false],
      ]);
    });

    it("reports a pause and a cancel by the state it left, and nothing the WFE refused", async () => {
      call.mockResolvedValueOnce({ plan: plan("running") });
      await runOntologyPlan("ws", "o", plan("running"), {
        revision: 3,
        pause: {},
      });
      for (const state of ["proposed", "running", "holding"]) {
        call.mockResolvedValueOnce({ plan: plan("cancelled") });
        await runOntologyPlan(
          "ws",
          "o",
          plan(state, state === "holding" ? { holdReason: "review" } : {}),
          { revision: 3, cancel: {} },
        );
      }
      call.mockRejectedValueOnce(reason("FOUNDRY_SUBGRAPH_PLAN_STALE"));
      await expect(
        runOntologyPlan("ws", "o", plan("running"), { revision: 2, pause: {} }),
      ).rejects.toThrow();
      expect(vi.mocked(trackEvent).mock.calls).toEqual([
        ["plan_paused"],
        ["subgraph_plan_cancelled", { state: "proposed" }],
        ["subgraph_plan_cancelled", { state: "running" }],
        ["subgraph_plan_cancelled", { state: "holding" }],
      ]);
      expect(jobStarted).not.toHaveBeenCalled();
    });

    it("reads the ontologies' live plans as reads of their runs", async () => {
      call.mockResolvedValueOnce({
        ontologies: [
          {
            id: "o1",
            livePlan: { id: "plan_1", state: "holding", holdReason: "review" },
          },
          { id: "o2" },
        ],
      });
      await ontologyQueries.list("ws").queryFn();
      expect(vi.mocked(jobSeen).mock.calls).toEqual([
        ["plan", [{ id: "plan_1", status: "holding", holdReason: "review" }]],
      ]);
    });

    it("reads a plan as a read of its run and steps", async () => {
      call.mockResolvedValueOnce({
        plan: plan("holding", {
          holdReason: "review",
          steps: [step("gen_s0", "ONTOLOGY_GENERATION_STATUS_SUCCEEDED")],
        }),
      });
      await planQueries.plan("ws", "o", "plan_1").queryFn();
      call.mockResolvedValueOnce({});
      await planQueries.plan("ws", "o", "plan_1").queryFn();
      expect(vi.mocked(jobSeen).mock.calls).toEqual([
        ["plan", [{ id: "plan_1", status: "holding", holdReason: "review" }]],
        [
          "step",
          [{ id: "gen_s0", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" }],
        ],
      ]);
    });
  });

  it("reports the advice shown by what it suggests, and nothing when it fails", async () => {
    const ask = planQueries.advice("ws", {
      goal: "g",
      connectorIds: [],
      documentSetIds: [],
      eventSources: [],
    }).queryFn;
    call.mockResolvedValueOnce({
      suggest: "ONTOLOGY_PLAN_SUGGESTION_PLAN",
      reason: "a and b",
    });
    await ask();
    call.mockResolvedValueOnce({
      suggest: "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT",
    });
    await ask();
    call.mockRejectedValueOnce(new ApiError("no", 400));
    await expect(ask()).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["plan_advice_shown", { suggest: "plan" }],
      ["plan_advice_shown", { suggest: "one_draft" }],
    ]);
  });
});

describe("dashboards' events", () => {
  const visual = {
    expectedRevision: "1",
    ontologyId: "o",
    questionId: "q",
    evidenceId: "e2",
  };
  const calls: [string, () => Promise<unknown>, unknown[], string][] = [
    [
      "one made from an Analyst answer",
      () => createDashboard("ws", { name: "n", clientToken: "t" }, "analyst"),
      ["dashboard_created", { from: "analyst" }],
      "create",
    ],
    [
      "its name changed",
      () => updateDashboard("ws", "d", { expectedRevision: "1", name: "n" }),
      ["dashboard_edited", { tiles: false }],
      "edit",
    ],
    [
      "its tiles changed",
      () =>
        updateDashboard("ws", "d", {
          expectedRevision: "1",
          spec: { v: 1, tiles: [], layout: { rows: [] } },
        }),
      ["dashboard_edited", { tiles: true }],
      "edit",
    ],
    [
      "its delete",
      () => deleteDashboard("ws", "d"),
      ["dashboard_deleted"],
      "delete",
    ],
    [
      "its pin",
      () => pinDashboard("ws", "d", true, "1"),
      ["dashboard_pinned"],
      "pin",
    ],
    [
      "its unpin",
      () => pinDashboard("ws", "d", false, "1"),
      ["dashboard_unpinned"],
      "pin",
    ],
    [
      "an answer's visual, reading the current load",
      () => addQuestionVisual("ws", "d", visual),
      ["dashboard_visual_added", { load: "current" }],
      "add_visual",
    ],
    [
      "an answer's visual, reading its own load",
      () => addQuestionVisual("ws", "d", { ...visual, pinLoad: true }),
      ["dashboard_visual_added", { load: "pinned" }],
      "add_visual",
    ],
    [
      "its first publish",
      () => publishDashboard("ws", "d", "1", true),
      ["dashboard_published", { first: true }],
      "publish",
    ],
    [
      "a new snapshot",
      () => publishDashboard("ws", "d", "2", false),
      ["dashboard_published", { first: false }],
      "publish",
    ],
    [
      "its unpublish",
      () => unpublishDashboard("ws", "d"),
      ["dashboard_unpublished"],
      "unpublish",
    ],
  ];

  it.each(calls)("reports %s once it is accepted", async (_, run, event) => {
    await run();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([event]);
  });

  it.each(calls)(
    "reports why %s was refused, and nothing else",
    async (_, run, __, action) => {
      call.mockRejectedValueOnce(new ApiError("changed", 400));
      await expect(run()).rejects.toThrow("changed");
      call.mockRejectedValueOnce(new TypeError("Failed to fetch"));
      await expect(run()).rejects.toThrow("Failed to fetch");
      expect(vi.mocked(trackEvent).mock.calls).toEqual([
        ["dashboard_refused", { action, reason: "refused" }],
        ["dashboard_refused", { action, reason: "error" }],
      ]);
    },
  );
});

describe("reads that see jobs end", () => {
  it("hands each connector's newest sync to jobSeen, with its kind", async () => {
    call.mockResolvedValueOnce({
      connectors: [
        {
          id: "c1",
          kind: "stripe",
          lastSync: { id: "s1", status: "CONNECTOR_SYNC_STATUS_FAILED" },
        },
        { id: "c2", kind: "newkind", lastSync: { id: "s2" } },
        { id: "c3", kind: "github" },
      ],
    });
    await connectorsQuery("ws").queryFn();
    expect(vi.mocked(jobSeen).mock.calls).toEqual([
      [
        "sync",
        [
          { id: "s1", status: "CONNECTOR_SYNC_STATUS_FAILED", kind: "stripe" },
          { id: "s2", kind: "other" },
          undefined,
        ],
      ],
    ]);
  });

  it("hands each upload's read to jobSeen, with its format and code", async () => {
    const pdf = {
      id: "d1",
      mediaType: "application/pdf",
      read: {
        state: "FOUNDRY_FILE_READ_STATE_FAILED",
        error: { code: "unsupported", message: "Scanned PDF: no text to read" },
      },
    };
    call.mockResolvedValueOnce({ documents: [pdf, { id: "d2" }] });
    await documentQueries.workspace("ws").queryFn();
    call.mockResolvedValueOnce({ document: pdf });
    await documentQueries.workspaceDocument("ws", "d1").queryFn();
    const read = {
      id: "d1",
      status: "FOUNDRY_FILE_READ_STATE_FAILED",
      format: "application/pdf",
      code: "unsupported",
    };
    expect(vi.mocked(jobSeen).mock.calls).toEqual([
      ["read", [read, { id: "d2" }]],
      ["read", [read]],
    ]);
  });
});

describe("Founder's events", () => {
  const action = {
    id: "act_1",
    operation: "create_load",
    payloadHash: "h",
    targetNamedByUser: false,
  };

  it("starts a message's turn from its section, or says why it was refused", async () => {
    call.mockResolvedValueOnce({ turn: { id: "turn_1" }, thread: { id: "t" } });
    await sendAgentMessage("ws", { text: "Hi", clientToken: "c" }, "ask");
    call.mockResolvedValueOnce({
      turn: { id: "turn_2" },
      thread: { id: "t2", runtime: "claude_code" },
    });
    await sendAgentMessage("ws", { text: "Hi", clientToken: "e" }, "data");
    expect(vi.mocked(jobStarted).mock.calls).toEqual([
      [{ job: "agent_turn", section: "ask", runtime: "api" }, "turn_1", true],
      [
        { job: "agent_turn", section: "data", runtime: "claude_code" },
        "turn_2",
        true,
      ],
    ]);
    call.mockRejectedValueOnce(new ApiError("slow down", 429));
    await expect(
      sendAgentMessage("ws", { text: "Hi", clientToken: "d" }, "none"),
    ).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["agent_turn_refused", { reason: "rate_limit" }],
    ]);
  });

  it("says a message sent to a busy thread waits in its queue", async () => {
    call.mockResolvedValueOnce({
      turn: { id: "turn_3", status: "held" },
      thread: { id: "t" },
    });
    await sendAgentMessage(
      "ws",
      { threadId: "t", text: "And?", clientToken: "f" },
      "ask",
    );
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["agent_message_queued", { section: "ask" }],
    ]);
    // Its turn starts once Founder takes it, not now.
    expect(vi.mocked(jobStarted).mock.calls).toEqual([
      [
        { job: "agent_turn", section: "ask", runtime: "api", held: true },
        "turn_3",
        false,
      ],
    ]);
  });

  it("reports a queued message edited or removed, and one that started meanwhile", async () => {
    const turn = { id: "turn_3", status: "held" };
    call.mockResolvedValueOnce({ turn, thread: { id: "t" } });
    await editQueuedMessage("ws", "turn_3", "And now?");
    expect(call).toHaveBeenLastCalledWith(
      "/v1/workspaces/ws/foundry/agent/turns/turn_3:edit",
      { text: "And now?" },
    );
    call.mockRejectedValueOnce(
      new ApiError("the message is running", 400, 9, [
        { reason: "FOUNDRY_AGENT_TURN_NOT_HELD" },
      ]),
    );
    await expect(
      editQueuedMessage("ws", "turn_3", "Too late"),
    ).rejects.toThrow();
    call.mockRejectedValueOnce(new ApiError("down", 503));
    await expect(editQueuedMessage("ws", "turn_3", "Down")).rejects.toThrow();
    call.mockResolvedValueOnce({
      turn: { ...turn, status: "cancelled" },
      thread: { id: "t" },
    });
    await removeQueuedMessage("ws", "turn_3");
    expect(call).toHaveBeenLastCalledWith(
      "/v1/workspaces/ws/foundry/agent/turns/turn_3:cancel",
      {},
    );
    call.mockRejectedValueOnce(new ApiError("the turn already ended", 400, 9));
    await expect(removeQueuedMessage("ws", "turn_3")).rejects.toThrow();
    call.mockRejectedValueOnce(new ApiError("down", 503));
    await expect(removeQueuedMessage("ws", "turn_3")).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["agent_queued_message_edited", { outcome: "saved" }],
      ["agent_queued_message_edited", { outcome: "started" }],
      ["agent_queued_message_edited", { outcome: "error" }],
      ["agent_queued_message_removed", { outcome: "removed" }],
      ["agent_queued_message_removed", { outcome: "started" }],
      ["agent_queued_message_removed", { outcome: "error" }],
    ]);
  });

  it("polls a thread while it is busy or holds a message", () => {
    const poll = (turns: object[], actions: object[] = []) =>
      agentQueries.thread("ws", "t").refetchInterval({
        state: { data: { thread: { id: "t" }, turns, actions } as never },
      });
    expect(poll([{ id: "a", status: "done" }])).toBe(false);
    expect(poll([{ id: "a", status: "running" }])).toBe(1500);
    expect(poll([{ id: "a", status: "held" }])).toBe(1500);
    expect(
      poll([{ id: "a", status: "done" }], [{ id: "x", status: "executing" }]),
    ).toBe(1500);
  });

  it("hands a thread's turns to jobSeen", async () => {
    const turns = [{ id: "turn_1", status: "done", steps: 3 }];
    call.mockResolvedValueOnce({ thread: { id: "t" }, turns });
    await agentQueries.thread("ws", "t").queryFn();
    expect(vi.mocked(jobSeen).mock.calls).toEqual([["agent_turn", turns]]);
  });

  it.each([
    ["succeeded", "succeeded"],
    ["failed", "failed"],
    ["unknown", "unknown"],
  ])("reports a run that %s, with its operation", async (status, outcome) => {
    call.mockResolvedValueOnce({ action: { ...action, status } });
    await executeAgentAction("ws", action);
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      [
        "agent_action_executed",
        { operation: "create_load", outcome, target_named_by_user: false },
      ],
    ]);
  });

  it("follows the turn a run goes on in as this browser's, once it ran", async () => {
    call.mockResolvedValueOnce({
      action: { ...action, status: "succeeded" },
      continuation: { id: "turn_c" },
    });
    await executeAgentAction("ws", action);
    call.mockResolvedValueOnce({ action: { ...action, status: "dismissed" } });
    await executeAgentAction("ws", action);
    expect(vi.mocked(jobStarted).mock.calls).toEqual([
      [{ job: "agent_turn", continued: true }, "turn_c", false],
      [{ job: "agent_turn", continued: true }, undefined, false],
    ]);
  });

  it("reports where Founder runs once chosen, and its helpers paired and revoked, never when refused", async () => {
    call.mockResolvedValueOnce({ runtime: { runtime: "claude_code" } });
    expect(await setAgentRuntime("ws", "claude_code")).toEqual({
      runtime: "claude_code",
    });
    expect(call.mock.calls.at(-1)).toEqual([
      "/v1/workspaces/ws/foundry/agent/runtime",
      { runtime: "claude_code" },
      "PATCH",
    ]);
    await pairAgentHelper("ws");
    await revokeAgentHelper("ws", "01HOST");
    expect(call.mock.calls.at(-1)?.[0]).toBe(
      "/v1/workspaces/ws/foundry/agent/hosts/01HOST:revoke",
    );
    call.mockRejectedValueOnce(new ApiError("no", 400));
    await expect(setAgentRuntime("ws", "codex")).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["agent_runtime_set", { runtime: "claude_code" }],
      ["agent_helper_pairing_made"],
      ["agent_helper_revoked"],
    ]);
  });

  it("reports a refused run, and an unknown operation as other", async () => {
    call.mockRejectedValueOnce(new ApiError("expired", 400));
    await expect(executeAgentAction("ws", action)).rejects.toThrow();
    call.mockResolvedValueOnce({ action: { ...action, status: "dismissed" } });
    await dismissAgentAction("ws", { ...action, operation: "drop_all" });
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["agent_action_refused", { reason: "refused" }],
      [
        "agent_action_dismissed",
        { operation: "other", target_named_by_user: false },
      ],
    ]);
  });

  it("reports a card shown while its turn runs, never one read after", async () => {
    const card = {
      seq: 1,
      eventJson: JSON.stringify({
        type: "action_card",
        action_id: "a",
        operation: "create_load",
        target_named_by_user: true,
      }),
    };
    call.mockResolvedValueOnce({ events: [card], status: "done", lastSeq: 1 });
    await turnEvents("ws", "turn_1", EMPTY_STREAM);
    expect(trackEvent).not.toHaveBeenCalled();
    call.mockResolvedValueOnce({
      events: [card],
      status: "running",
      lastSeq: 1,
    });
    await turnEvents("ws", "turn_2", EMPTY_STREAM);
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      [
        "agent_action_prepared",
        { operation: "create_load", target_named_by_user: true },
      ],
    ]);
  });

  it("hands each question a turn asked to founderAsked, live or read after, once", async () => {
    const result = (seq: number, name: string, question?: unknown) => ({
      seq,
      eventJson: JSON.stringify({
        type: "tool_result",
        tool_use_id: `t${seq}`,
        name,
        is_error: false,
        ...(question !== undefined && { question }),
      }),
    });
    const events = [
      result(1, "helix_foundry_ask", { ontology_id: "ont_1", id: "q_1" }),
      // Waiting on a question isn't asking one.
      result(2, "helix_foundry_get_question", {
        ontology_id: "ont_1",
        id: "q_1",
      }),
      // No ref, or one whose ids aren't ids.
      result(3, "helix_foundry_ask"),
      result(4, "helix_foundry_ask", { ontology_id: "../x", id: "q_2" }),
      result(5, "helix_foundry_ask", { ontology_id: "ont_1", id: "q_3" }),
    ];
    call.mockResolvedValueOnce({ events, status: "done", lastSeq: 5 });
    const prev = await turnEvents("ws", "turn_1", EMPTY_STREAM);
    // Only events after the last seq read are new.
    call.mockResolvedValueOnce({ events, status: "done", lastSeq: 5 });
    await turnEvents("ws", "turn_1", { ...prev, lastSeq: 1 });
    expect(vi.mocked(founderAsked).mock.calls).toEqual([
      ["turn_1", "q_1"],
      ["turn_1", "q_3"],
      ["turn_1", "q_3"],
    ]);
  });
});

describe("company research's events", () => {
  it("reports its start and how it ended, never the domain", async () => {
    call.mockResolvedValueOnce({
      research: {
        id: "r1",
        fetched: true,
        questions: [{ id: "q1" }, { id: "q2" }],
      },
    });
    await researchCompany("ws", "globex.com");
    expect(call).toHaveBeenCalledWith(
      "/v1/workspaces/ws/foundry/company-research",
      { domain: "globex.com" },
    );
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["company_research_started"],
      ["company_research_done", { fetched: true, questions: 2 }],
    ]);
    vi.mocked(trackEvent).mockClear();
    call.mockResolvedValueOnce({ research: { id: "r2" } });
    await researchCompany("ws", "globex.com");
    expect(vi.mocked(trackEvent).mock.calls[1]).toEqual([
      "company_research_done",
      { fetched: false, questions: 0 },
    ]);
  });

  it("reports why research failed", async () => {
    call.mockRejectedValueOnce(new ApiError("slow down", 429));
    await expect(researchCompany("ws", "globex.com")).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["company_research_started"],
      ["company_research_failed", { reason: "rate_limit" }],
    ]);
  });

  it("reports a goal drafted, or why not, never the goal", async () => {
    call.mockResolvedValueOnce({ goal: "Ops asks.", name: "Globex" });
    const body = { answers: [{ questionId: "q1", answer: "Ops" }], data: "" };
    expect(await draftGoal("ws", "r/1", body)).toEqual({
      goal: "Ops asks.",
      name: "Globex",
    });
    expect(call).toHaveBeenCalledWith(
      "/v1/workspaces/ws/foundry/company-research/r%2F1:draft-goal",
      body,
    );
    expect(vi.mocked(trackEvent).mock.calls).toEqual([["goal_drafted"]]);
    vi.mocked(trackEvent).mockClear();
    call.mockRejectedValueOnce(new ApiError("unavailable", 503));
    await expect(draftGoal("ws", "r1", body)).rejects.toThrow();
    expect(vi.mocked(trackEvent).mock.calls).toEqual([
      ["goal_draft_failed", { reason: "error" }],
    ]);
  });
});
