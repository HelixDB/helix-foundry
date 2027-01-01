import type { QueryClient } from "@tanstack/react-query";
import type {
  AdviseOntologyPlanRequest,
  CancelLoadResponse,
  CreateOntologyPlanRequest,
  AnswerOntologyGenerationRequest,
  AskQuestionRequest,
  ReviseOntologyVersionRequest,
  CreateLoadRequest,
  CreateOntologyRequest,
  DraftGoalRequest,
  DraftGoalResponse,
  FoundryLoad,
  GenerateOntologyRequest,
  GraphJob,
  ListLoadsResponse,
  ListQuestionEventsResponse,
  ListQuestionsResponse,
  ListOntologiesResponse,
  ListOntologyGenerationsResponse,
  ListOntologyVersionsResponse,
  LoadResponse,
  ReloadFoundryLoadRequest,
  RetryLoadRequest,
  OntologyGeneration,
  OntologyGenerationResponse,
  OntologyPlan,
  OntologyPlanResponse,
  OntologyResponse,
  OntologyVersion,
  OntologyVersionResponse,
  OntologyVersionSubgraphResponse,
  PlanAdvice,
  ProposeOntologyPlanRequest,
  QuestionResponse,
  RateQuestionRequest,
  RunOntologyPlanRequest,
  UpdateOntologyPlanRequest,
  ResearchCompanyResponse,
  SetCurrentOntologyVersionRequest,
  StopLoadEnrichmentResponse,
} from "../../../shared/wfe";
import {
  jobSeen,
  jobStarted,
  sizeBucket,
  trackEvent,
  type SampleJob,
} from "../../analytics";
import { api, ApiError, refusalOf } from "../../api";
import { readHeld, readMore } from "../../more-pages";
import { finishedBase } from "./finished-base";
import { planReason } from "./plan-model";
import { isSplitOff, readLoadMove } from "./split-model";
import { watchJob } from "./watched-jobs";

// The Ontology area's WFE calls, as TanStack Query options keyed by
// workspace, then ontology: [ws, "ontology", ontologyId, ...]. Every route
// here is on the /papi allowlist's Ontology section; the connectors a
// generation drafts from are the Data area's query.

const enc = encodeURIComponent;
const base = (ws: string) => `/v1/workspaces/${enc(ws)}/foundry/ontologies`;
const at = (ws: string, o: string) => `${base(ws)}/${enc(o)}`;
// A generation or a load is polled this often while it is live.
export const POLL_MS = 1500;
/** How often a generation waiting for answers is read again. */
export const WAITING_POLL_MS = 30_000;

export const isLive = (g?: OntologyGeneration | null) =>
  g?.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" ||
  g?.status === "ONTOLOGY_GENERATION_STATUS_RUNNING";

/**
 * Waiting for answers to the agent's questions: nothing runs, so it is
 * polled slowly (WAITING_POLL_MS), for answers given in another tab or the
 * defaults Helix takes once they are due; it is still the ontology's one
 * live generation.
 */
export const isWaiting = (g?: OntologyGeneration | null) =>
  g?.status === "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT";

/**
 * The ontology's one live generation, in the WFE's sense: queued, running
 * or waiting for answers. Another is refused (409) until it ends.
 */
export const isUnderWay = (g?: OntologyGeneration | null) =>
  isLive(g) || isWaiting(g);

/**
 * A queued generation that has run before: an attempt ended and Helix
 * retries it. One that failed is counted (`attempts`), as is one Helix's own
 * restart stopped once its turn began; one it stopped before its turn began
 * is given back uncounted, so only its `error` says so.
 */
export const isRetrying = (g?: OntologyGeneration | null) =>
  g?.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" &&
  ((g.attempts || 0) > 0 || !!g.error);

/** A job that is queued or running. */
export const isLiveJob = (j?: GraphJob | null) =>
  j?.status === "queued" || j?.status === "running";

/** A load something is still happening to: written, or deleted. */
export const isBusyLoad = (l?: FoundryLoad | null) =>
  l?.status === "writing" ||
  l?.status === "deleting" ||
  !!l?.jobs?.some(isLiveJob);

/**
 * What one read of the loads list says of an ontology's jobs, to tell when
 * one ends: the jobs queued or running, the jobs finished, and the loads.
 */
export type JobsSeen = { live: string[]; done: string[]; loads: string[] };
export const jobsSeen = (loads: readonly FoundryLoad[] = []): JobsSeen => ({
  live: loads.flatMap((l) => (l.jobs || []).filter(isLiveJob).map((j) => j.id)),
  done: loads.flatMap((l) =>
    (l.jobs || []).filter((j) => !isLiveJob(j)).map((j) => j.id),
  ),
  loads: loads.map((l) => l.id),
});

/**
 * Whether a job ended between two reads of the loads list: one live before
 * is finished or gone, one shows finished that didn't before (it ran between
 * two reads), or a load left the list (its delete ended). Jobs chain (a
 * retention delete or an owed extract starts as one ends), so something is
 * live throughout a chain; every end in it counts.
 */
export const jobEnded = (before: JobsSeen, now: JobsSeen) =>
  before.live.some((id) => !now.live.includes(id)) ||
  now.done.some((id) => !before.done.includes(id)) ||
  before.loads.some((id) => !now.loads.includes(id));

/** Every page of a list route (they page by pageToken), up to `max` items. */
async function all<T>(
  path: string,
  pick: (page: any) => T[] | undefined,
  max = 500,
): Promise<T[]> {
  const items: T[] = [];
  let token = "";
  do {
    const page = await api(
      path +
        (token
          ? `${path.includes("?") ? "&" : "?"}pageToken=${enc(token)}`
          : ""),
    );
    items.push(...(pick(page) || []));
    token = page?.nextPageToken || "";
  } while (token && items.length < max);
  return items;
}

export const ontologyQueries = {
  // The workspace's ontologies, newest first, and whether the deployment
  // drafts subgraphs (its first page's word).
  list: (ws: string) => ({
    queryKey: [ws, "ontologies"],
    queryFn: async (): Promise<ListOntologiesResponse> => {
      let subgraphPlans: boolean | undefined;
      const ontologies = await all(base(ws), (p: ListOntologiesResponse) => {
        subgraphPlans ??= p.subgraphPlans;
        return p.ontologies;
      });
      // A plan this browser runs that holds says so once (planSeen).
      jobSeen(
        "plan",
        ontologies.flatMap((o) =>
          o.livePlan
            ? [
                {
                  id: o.livePlan.id,
                  status: o.livePlan.state,
                  holdReason: o.livePlan.holdReason,
                },
              ]
            : [],
        ),
      );
      return {
        ontologies,
        ...(subgraphPlans !== undefined ? { subgraphPlans } : {}),
      };
    },
  }),
  // One ontology: its database, current version, current load and live
  // job. Polled while a job is live, so pages see it end.
  ontology: (ws: string, o: string) => ({
    queryKey: [ws, "ontology", o],
    queryFn: () => api<OntologyResponse>(at(ws, o)),
    refetchInterval: (q: { state: { data?: OntologyResponse } }) =>
      q.state.data?.ontology.activeJob ? POLL_MS : false,
  }),
  versions: (ws: string, o: string) => ({
    queryKey: [ws, "ontology", o, "versions"],
    queryFn: () =>
      api<ListOntologyVersionsResponse>(`${at(ws, o)}/versions?limit=100`),
  }),
  version: (ws: string, o: string, id: string) => ({
    queryKey: [ws, "ontology", o, "version", id],
    queryFn: () =>
      api<OntologyVersionResponse>(`${at(ws, o)}/versions/${enc(id)}`),
    // Versions are immutable; only isCurrent changes, through set-current.
    staleTime: 60_000,
  }),
  // What a new plan is made over (finished-base.ts): the versions listed,
  // each read alone from the newest until a finished one. The key holds the
  // newest listed, so a new version is read again.
  finishedBase: (
    ws: string,
    o: string,
    versions: readonly OntologyVersion[],
  ) => ({
    queryKey: [
      ws,
      "ontology",
      o,
      "finished-base",
      Math.max(0, ...versions.map((v) => v.version || 0)),
    ],
    queryFn: ({ client }: { client: QueryClient }) =>
      finishedBase(versions, async (id) => {
        const { version } = await client.fetchQuery(
          ontologyQueries.version(ws, o, id),
        );
        return version!;
      }),
  }),
  generations: (ws: string, o: string) => ({
    queryKey: [ws, "ontology", o, "generations"],
    queryFn: async () => {
      const r = await api<ListOntologyGenerationsResponse>(
        `${at(ws, o)}/generations?limit=100`,
      );
      jobSeen("generation", r.generations || []);
      jobSeen("revision", r.generations || []);
      jobSeen("split", r.generations || []);
      jobSeen("proposal", r.generations || []);
      jobSeen("step", r.generations || []);
      return r;
    },
    refetchInterval: (q: {
      state: { data?: ListOntologyGenerationsResponse };
    }) =>
      q.state.data?.generations?.some(isLive)
        ? POLL_MS
        : q.state.data?.generations?.some(isWaiting)
          ? WAITING_POLL_MS
          : false,
  }),
  generation: (ws: string, o: string, id: string) => ({
    queryKey: [ws, "ontology", o, "generation", id],
    queryFn: async () => {
      const r = await api<OntologyGenerationResponse>(
        `${at(ws, o)}/generations/${enc(id)}`,
      );
      jobSeen("generation", [r.generation]);
      jobSeen("revision", [r.generation]);
      jobSeen("split", [r.generation]);
      jobSeen("proposal", [r.generation]);
      jobSeen("step", [r.generation]);
      return r;
    },
    // Only while it is live, slowly while it waits for answers: a refused
    // read (gone, or no access) stops.
    refetchInterval: (q: { state: { data?: OntologyGenerationResponse } }) =>
      isLive(q.state.data?.generation)
        ? POLL_MS
        : isWaiting(q.state.data?.generation)
          ? WAITING_POLL_MS
          : false,
  }),
  // Every load not deleted yet, newest first, with its jobs: retention keeps
  // a handful, so there is one page. Polled while one is written or deleted.
  loads: (ws: string, o: string) => ({
    queryKey: [ws, "ontology", o, "loads"],
    queryFn: async () => {
      const r = await api<ListLoadsResponse>(`${at(ws, o)}/loads`);
      jobSeen("load", r.loads || []);
      jobSeen(
        "reload",
        (r.loads || []).flatMap((l) => l.jobs || []),
      );
      return r;
    },
    refetchInterval: (q: { state: { data?: ListLoadsResponse } }) =>
      q.state.data?.loads?.some(isBusyLoad) ? POLL_MS : false,
  }),
  // One load, polled while something happens to it. Gone once deleted.
  load: (ws: string, o: string, id: string) => ({
    queryKey: [ws, "ontology", o, "loads", id],
    queryFn: async () => {
      const r = await api<LoadResponse>(`${at(ws, o)}/loads/${enc(id)}`);
      jobSeen("load", [r.load]);
      jobSeen("reload", r.load.jobs || []);
      return r;
    },
    refetchInterval: (q: { state: { data?: LoadResponse } }) =>
      isBusyLoad(q.state.data?.load) ? POLL_MS : false,
    retry: false,
  }),
};

/** Creates an ontology on a database; the same client token is the same ontology. */
export const createOntology = (ws: string, body: CreateOntologyRequest) =>
  api<OntologyResponse>(base(ws), body);

/**
 * The new-ontology wizard's company step: the WFE reads `domain`'s site and
 * sums the company up with questions to ask (synchronous: up to about 45
 * s). Reports its start and how it ended, never the domain.
 */
export const researchCompany = async (ws: string, domain: string) => {
  trackEvent("company_research_started");
  const r = await api<ResearchCompanyResponse>(
    `/v1/workspaces/${enc(ws)}/foundry/company-research`,
    { domain },
  ).catch((e: unknown) => {
    trackEvent("company_research_failed", { reason: refusalOf(e) });
    throw e;
  });
  trackEvent("company_research_done", {
    fetched: !!r.research?.fetched,
    questions: r.research?.questions?.length || 0,
  });
  return r;
};

/**
 * A goal and a name drafted from research `researchId`, its answers and the
 * chosen data in plain text. Reports how it ended, never the goal.
 */
export const draftGoal = async (
  ws: string,
  researchId: string,
  body: DraftGoalRequest,
) => {
  const r = await api<DraftGoalResponse>(
    `/v1/workspaces/${enc(ws)}/foundry/company-research/${enc(researchId)}:draft-goal`,
    body,
  ).catch((e: unknown) => {
    trackEvent("goal_draft_failed", { reason: refusalOf(e) });
    throw e;
  });
  trackEvent("goal_drafted");
  return r;
};

/**
 * Deletes Foundry's rows for an ontology and, in the background, its loads
 * from its database; the database's other data stays.
 */
export const deleteOntology = (ws: string, o: string) =>
  api<OntologyResponse>(at(ws, o), undefined, "DELETE");

export const generateOntology = async (
  ws: string,
  o: string,
  body: GenerateOntologyRequest,
) => {
  const r = await api<OntologyGenerationResponse>(
    `${at(ws, o)}:generate`,
    body,
  ).catch((e: unknown) => {
    // A 409 is an earlier attempt's live generation, which callers follow.
    if (!(e instanceof ApiError && e.status === 409))
      trackEvent("generation_refused", { reason: refusalOf(e) });
    throw e;
  });
  jobStarted(
    { job: "generation", source: body.sample ? "sample" : "ai" },
    r.generation?.id,
  );
  if (r.generation?.id)
    watchJob(ws, { kind: "generation", ontologyId: o, id: r.generation.id });
  return r;
};

/**
 * Answers the questions a generation waits on and queues it to carry on;
 * `useDefaults` takes the agent's default for every question left out.
 */
export const answerGeneration = async (
  ws: string,
  o: string,
  g: string,
  body: AnswerOntologyGenerationRequest,
) => {
  const r = await api<OntologyGenerationResponse>(
    `${at(ws, o)}/generations/${enc(g)}:answer`,
    body,
  ).catch((e: unknown) => {
    trackEvent("generation_answer_refused", { reason: refusalOf(e) });
    throw e;
  });
  trackEvent("generation_answered", {
    with: !body.useDefaults
      ? "answers"
      : body.answers.length
        ? "some_defaults"
        : "defaults",
  });
  // Its end is this browser's to report from now on.
  jobStarted({ job: "generation", source: "ai" }, r.generation?.id, false);
  return r;
};

/** Ends a queued, running or waiting generation without a draft. */
export const cancelGeneration = async (ws: string, o: string, g: string) => {
  const r = await api<OntologyGenerationResponse>(
    `${at(ws, o)}/generations/${enc(g)}:cancel`,
    {},
  );
  trackEvent("generation_cancelled");
  return r;
};

export const setCurrentVersion = async (
  ws: string,
  o: string,
  body: SetCurrentOntologyVersionRequest,
) => {
  const r = await api<OntologyVersionResponse>(
    `${at(ws, o)}:set-current`,
    body,
  );
  trackEvent("version_made_current");
  // Only an ontology split into subgraphs is told what became of its load.
  const move = readLoadMove(r.loadMove);
  if (move.kind !== "none")
    trackEvent("load_move", {
      outcome: move.kind === "moved" ? "moved" : move.reason,
    });
  return r;
};

/**
 * Starts a load of `versionId`; the same client token is the same load. The
 * sample's tour passes `sample`, so its end is also reported as the sample's.
 */
export const createLoad = async (
  ws: string,
  o: string,
  body: CreateLoadRequest,
  sample?: SampleJob,
) => {
  const r = await api<LoadResponse>(`${at(ws, o)}/loads`, body).catch(
    (e: unknown) => {
      trackEvent("load_refused", { reason: refusalOf(e) });
      throw e;
    },
  );
  jobStarted(
    { job: "load", sample, ...(body.staged ? { staged: true as const } : {}) },
    r.load.id,
  );
  watchJob(ws, { kind: "load", ontologyId: o, id: r.load.id });
  return r;
};

/**
 * Continues `load`, which failed or stopped at its budget, in place: what it
 * wrote stays, and a new job writes the rest. The same client token
 * continues it once.
 */
export const continueLoad = async (
  ws: string,
  o: string,
  load: FoundryLoad,
  clientToken: string,
) => {
  const body: RetryLoadRequest = { clientToken };
  const r = await api<LoadResponse>(
    `${at(ws, o)}/loads/${enc(load.id)}:retry`,
    body,
  ).catch((e: unknown) => {
    trackEvent("load_continue_refused", { reason: refusalOf(e) });
    throw e;
  });
  const failed = load.status === "failed";
  trackEvent("load_continued", { status: failed ? "failed" : "partial" });
  // A failed load's end is this browser's to report from now on; a partial
  // one's has been.
  if (failed) jobStarted({ job: "load" }, load.id, false);
  watchJob(ws, { kind: "load", ontologyId: o, id: load.id });
  return r;
};

/**
 * Reloads some subgraphs of the ontology's current load in place
 * (ReloadFoundryLoad): their tables at their newest snapshots, every other
 * table as the load holds it, then the documents it waits for; with
 * `versionId`, the ontology's current version (the load's
 * `remapVersionId`), it also moves the load to that version (`remap`).
 * Reports its start by its job, which the job dock follows as its load's,
 * and why the WFE refused it.
 */
export const reloadLoad = async (
  ws: string,
  o: string,
  id: string,
  body: ReloadFoundryLoadRequest,
) => {
  const r = await api<LoadResponse>(
    `${at(ws, o)}/loads/${enc(id)}:reload`,
    body,
  ).catch((e: unknown) => {
    trackEvent("subgraph_reload_refused", { reason: refusalOf(e) });
    throw e;
  });
  jobStarted(
    {
      job: "reload",
      mode: body.versionId ? "remap" : "same",
      subgraphs: body.subgraphs.length,
    },
    r.load.jobs?.find((j) => j.kind === "reload" && isLiveJob(j))?.id,
  );
  watchJob(ws, { kind: "load", ontologyId: o, id: r.load.id });
  return r;
};

/**
 * Makes a ready or partial load the one reads go to; the documents it hasn't
 * read are read into it. A staged load (`staged`) becomes a person's load.
 */
export const setCurrentLoad = async (
  ws: string,
  o: string,
  id: string,
  staged = false,
) => {
  const r = await api<LoadResponse>(
    `${at(ws, o)}/loads/${enc(id)}:set-current`,
    {},
  );
  trackEvent(staged ? "load_promoted" : "load_made_current");
  return r;
};

/**
 * Cancels a load being written (owners and admins): its job stops and what
 * it wrote is deleted in the background; the current load keeps serving.
 */
export const cancelLoad = async (ws: string, o: string, id: string) => {
  const r = await api<CancelLoadResponse>(
    `${at(ws, o)}/loads/${enc(id)}:cancel`,
    {},
  );
  trackEvent(r.load.origin === "staged" ? "load_discarded" : "load_cancelled");
  return r;
};

/**
 * Stops a load's People enrichment lookups (owners and admins): a queued
 * step ends at once, a running one after its batch, and the load goes on
 * with what was found.
 */
export const stopLoadEnrichment = (ws: string, o: string, id: string) =>
  api<StopLoadEnrichmentResponse>(
    `${at(ws, o)}/loads/${enc(id)}:stop-enrichment`,
    {},
  );

/**
 * Deletes a load that is neither current nor being written, with the edges
 * anyone added to its nodes; a delete_failed one is tried again.
 */
export const deleteLoad = async (ws: string, o: string, id: string) => {
  const r = await api<LoadResponse>(
    `${at(ws, o)}/loads/${enc(id)}`,
    undefined,
    "DELETE",
  );
  if (r.load.origin === "staged") trackEvent("load_discarded");
  return r;
};

/** Poll the response with ontologyQueries.generation, as for agent drafts. */
export const reviseOntologyVersion = async (
  ws: string,
  o: string,
  versionId: string,
  body: ReviseOntologyVersionRequest,
) => {
  // A partition is a split, a job of its own, with how many subgraphs.
  const mode = body.dryRun ? "preview" : "save",
    started = body.partition
      ? ({
          job: "split",
          mode,
          subgraphs: sizeBucket(Object.keys(body.partition.subgraphs).length),
        } as const)
      : ({ job: "revision", mode } as const);
  const r = await api<OntologyGenerationResponse>(
    `${at(ws, o)}/versions/${enc(versionId)}:revise`,
    body,
  ).catch((e: unknown) => {
    if (started.job === "split")
      trackEvent("split_refused", {
        reason: isSplitOff(e) ? "off" : refusalOf(e),
      });
    else trackEvent("revision_refused", { reason: refusalOf(e) });
    throw e;
  });
  jobStarted(started, r.generation?.id);
  // A preview is waited for where it was asked; a save may be left.
  if (!body.dryRun && r.generation?.id)
    watchJob(ws, { kind: "generation", ontologyId: o, id: r.generation.id });
  return r;
};

// ---------------------------------------------------------------- questions

const questions = (ws: string, o: string) => `${at(ws, o)}/questions`;
export const isLiveQuestion = (q?: { status?: string } | null) =>
  q?.status === "queued" || q?.status === "running";

const questionsPage =
  (ws: string, o: string, thread: string) => (pageToken: string) => {
    const q = new URLSearchParams({
      ...(thread && { threadId: thread }),
      ...(pageToken && { pageToken }),
    });
    return api<ListQuestionsResponse>(
      questions(ws, o) + (q.size ? `?${q}` : ""),
    );
  };

export const questionQueries = {
  // The newest 50 questions (every thread, or one) and the pages
  // moreQuestions read after them, read again whole each time, with the
  // workspace's questions budget. Polled while one is live.
  list: (ws: string, o: string, thread = "") => ({
    queryKey: [ws, "ontology", o, "questions", thread],
    queryFn: async ({ client }: { client: QueryClient }) => {
      const r = await readHeld(
        questionsPage(ws, o, thread),
        "questions",
        client.getQueryData<ListQuestionsResponse>([
          ws,
          "ontology",
          o,
          "questions",
          thread,
        ]),
      );
      jobSeen("question", r.questions || []);
      return r;
    },
    refetchInterval: (q: { state: { data?: ListQuestionsResponse } }) =>
      q.state.data?.questions?.some(isLiveQuestion) ? POLL_MS : false,
  }),
  // One question, polled while it is live.
  question: (ws: string, o: string, id: string) => ({
    queryKey: [ws, "ontology", o, "questions", "one", id],
    queryFn: async () => {
      const r = await api<QuestionResponse>(`${questions(ws, o)}/${enc(id)}`);
      jobSeen("question", [r.question]);
      return r;
    },
    refetchInterval: (q: { state: { data?: QuestionResponse } }) =>
      isLiveQuestion(q.state.data?.question) ? POLL_MS : false,
  }),
  // An ended question as GET of one gives it: its result with the queries'
  // outputs (up to 512 KiB), which lists leave out. It never changes once
  // ended, so it is read once: its key is outside the ontology's, which
  // asking and the end of a job invalidate.
  answer: (ws: string, o: string, id: string) => ({
    queryKey: [ws, "ontology-answers", o, id],
    queryFn: () => api<QuestionResponse>(`${questions(ws, o)}/${enc(id)}`),
    staleTime: Infinity,
  }),
};

/** Reads the next 50 older questions (of every thread, or one) into the list. */
export const moreQuestions = (
  qc: QueryClient,
  ws: string,
  o: string,
  thread = "",
) =>
  readMore(
    qc,
    questionQueries.list(ws, o, thread).queryKey,
    questionsPage(ws, o, thread),
    "questions",
  );

/**
 * Up to 200 of a question's events after `afterSeq`, in seq order, with its
 * status and last seq (see reduceEvents).
 */
export const questionEvents = (
  ws: string,
  o: string,
  id: string,
  afterSeq: number,
) =>
  api<ListQuestionEventsResponse>(
    `${questions(ws, o)}/${enc(id)}/events?afterSeq=${afterSeq}`,
  );

/**
 * Asks about a load; the same client token is the same question. The sample's
 * tour passes `sample` for its first question, whose end is also reported as
 * the sample's.
 */
export const askQuestion = async (
  ws: string,
  o: string,
  body: AskQuestionRequest,
  sample?: SampleJob,
) => {
  const r = await api<QuestionResponse>(questions(ws, o), body).catch(
    (e: unknown) => {
      trackEvent("question_refused", { reason: refusalOf(e) });
      throw e;
    },
  );
  // The scope's kind, when one was sent: never the subgraphs it names.
  const scope = body.scope
    ? "pick" in body.scope
      ? "pick"
      : "all" in body.scope
        ? "all"
        : "auto"
    : undefined;
  jobStarted(
    { job: "question", sample, ...(scope && { scope }) },
    r.question.id,
  );
  return r;
};

/** Stops a queued or running question; a running one is charged what it reserved. */
export const cancelQuestion = async (ws: string, o: string, id: string) => {
  const r = await api<QuestionResponse>(
    `${questions(ws, o)}/${enc(id)}:cancel`,
    {},
  );
  trackEvent("question_cancelled");
  return r;
};

/**
 * Sets the caller's grade of an answered (or cannot_answer) question,
 * replacing the one they gave before; the question comes back with it as
 * `myRating`. The analytics event says the grade and whether a note came
 * with it, never the note.
 */
export const rateQuestion = async (
  ws: string,
  o: string,
  id: string,
  body: RateQuestionRequest,
) => {
  const r = await api<QuestionResponse>(
    `${questions(ws, o)}/${enc(id)}:rate`,
    body,
  );
  trackEvent("answer_rated", {
    rating: body.rating,
    note: !!body.note?.trim(),
  });
  return r;
};

// ---------------------------------------------------------------- Subgraph plans

/**
 * A read of a plan: how a run this browser confirmed or continued holds or
 * ends, and how the steps it queued ended, once each.
 */
function planSeen(plan: OntologyPlan | null | undefined) {
  if (!plan) return;
  jobSeen("plan", [
    { id: plan.id, status: plan.state, holdReason: plan.holdReason },
  ]);
  jobSeen(
    "step",
    (plan.steps ?? []).map((s) => ({ id: s.generationId, status: s.status })),
  );
}

/**
 * How a plan route's refusal is reported: by its plan reason
 * (planReason), else as any refusal.
 */
const planRefusal = (e: unknown) => {
  const reason = planReason(e);
  return reason === "FOUNDRY_SUBGRAPH_PLAN_LIVE"
    ? "plan_live"
    : reason === "FOUNDRY_SUBGRAPH_BASE_UNSPLIT"
      ? "base_unsplit"
      : reason === "FOUNDRY_SUBGRAPH_BASE_SPLIT"
        ? "base_split"
        : reason === "FOUNDRY_SUBGRAPH_SPLIT_OFF"
          ? "off"
          : refusalOf(e);
};

export const planQueries = {
  // One plan of an ontology, with its steps, estimate and hold.
  plan: (ws: string, o: string, id: string) => ({
    queryKey: [ws, "ontology", o, "plan", id],
    queryFn: async () => {
      const r = await api<OntologyPlanResponse>(
        `${at(ws, o)}/plans/${enc(id)}`,
      );
      planSeen(r.plan);
      return r;
    },
  }),
  // Whether a goal over these sources is worth planning in subgraphs:
  // asked once per goal and sources (the key holds both), never again in
  // the page's life, and never retried (a refusal answers one draft).
  advice: (ws: string, body: AdviseOntologyPlanRequest) => ({
    queryKey: [ws, "plan-advice", body],
    queryFn: async (): Promise<PlanAdvice> => {
      const r = await api<PlanAdvice>(
        `/v1/workspaces/${enc(ws)}/foundry/ontology-plans:advise`,
        body,
      );
      trackEvent("plan_advice_shown", {
        suggest:
          r.suggest === "ONTOLOGY_PLAN_SUGGESTION_PLAN" ? "plan" : "one_draft",
      });
      return r;
    },
    staleTime: Infinity,
    gcTime: 30 * 60_000,
    retry: false,
  }),
};

/**
 * Asks the agent to propose a subgraph plan for an ontology with no
 * version, from Generate's sources and goal: answers the planning
 * generation, whose success stores the plan (`propose.proposedPlanId`).
 * A 409 is a live generation, which callers follow.
 */
export const proposeOntologyPlan = async (
  ws: string,
  o: string,
  body: ProposeOntologyPlanRequest,
  source: "wizard" | "generate",
) => {
  const r = await api<OntologyGenerationResponse>(
    `${at(ws, o)}/plans:propose`,
    body,
  ).catch((e: unknown) => {
    if (!(e instanceof ApiError && e.status === 409))
      trackEvent("plan_refused", { reason: planRefusal(e) });
    throw e;
  });
  trackEvent("plan_proposed", { source });
  jobStarted({ job: "proposal", kind: "plan" }, r.generation?.id, false);
  if (r.generation?.id)
    watchJob(ws, { kind: "generation", ontologyId: o, id: r.generation.id });
  return r;
};

/**
 * Asks the agent to propose a split of a version into subgraphs (the split
 * editor's Propose with the agent): answers the planning generation, whose
 * `proposal`, once it succeeds, holds the partition the editor starts from.
 * A 409 is a live generation, which callers follow.
 */
export const proposeOntologySubgraphs = async (
  ws: string,
  o: string,
  versionId: string,
) => {
  const r = await api<OntologyGenerationResponse>(
    `${at(ws, o)}/versions/${enc(versionId)}/subgraphs:propose`,
    {},
  ).catch((e: unknown) => {
    if (!(e instanceof ApiError && e.status === 409))
      trackEvent("plan_refused", { reason: planRefusal(e) });
    throw e;
  });
  trackEvent("plan_proposed", { source: "split" });
  jobStarted({ job: "proposal", kind: "split" }, r.generation?.id, false);
  if (r.generation?.id)
    watchJob(ws, { kind: "generation", ontologyId: o, id: r.generation.id });
  return r;
};

/**
 * Verifies a version's subgraph at the digest the page read (a subgraph
 * that changed since is FAILED_PRECONDITION): answers the subgraph as
 * verified. Every version of the ontology with that digest reads as
 * verified from then on, and those of the same name with another digest
 * as changed.
 */
export const verifyOntologySubgraph = async (
  ws: string,
  o: string,
  versionId: string,
  name: string,
  digest: string,
) => {
  const r = await api<OntologyVersionSubgraphResponse>(
    `${at(ws, o)}/versions/${enc(versionId)}/subgraphs/${enc(name)}:verify`,
    { digest },
  );
  trackEvent("subgraph_verified");
  return r;
};

/**
 * Stores a person's plan over the ontology's newest finished version (Add or
 * Redraft a subgraph), proposed: it replaces a proposed plan, and is
 * refused while one runs or holds.
 */
export const createOntologyPlan = async (
  ws: string,
  o: string,
  body: CreateOntologyPlanRequest,
) => {
  const r = await api<OntologyPlanResponse>(`${at(ws, o)}/plans`, body).catch(
    (e: unknown) => {
      trackEvent("plan_refused", { reason: planRefusal(e) });
      throw e;
    },
  );
  const [first] = body.plan.entries;
  trackEvent("plan_created", {
    mode: first?.mode === "redraft" ? "redraft" : "add",
    dependents: !!body.plan.includeDependents,
  });
  return r;
};

/**
 * A proposed plan's new subgraphs, at the revision the page read
 * (FOUNDRY_SUBGRAPH_PLAN_STALE when it moved on): answers the plan as
 * stored, with its new estimate.
 */
export const updateOntologyPlan = (
  ws: string,
  o: string,
  planId: string,
  body: UpdateOntologyPlanRequest,
) =>
  api<OntologyPlanResponse>(`${at(ws, o)}/plans/${enc(planId)}`, body, "PATCH");

/**
 * Confirms, continues, pauses or cancels a plan at the revision the page
 * read: answers the plan after it. A confirm or a continue may queue a
 * step, which the job dock follows. Each reports itself once the WFE took
 * it (a confirm with how many subgraphs, a continue with the hold it
 * clears) and follows the run until a read sees it hold or end, and the
 * step it queued until that step ends.
 */
export const runOntologyPlan = async (
  ws: string,
  o: string,
  plan: OntologyPlan,
  body: RunOntologyPlanRequest,
) => {
  const r = await api<OntologyPlanResponse>(
    `${at(ws, o)}/plans/${enc(plan.id)}:run`,
    body,
  );
  if (body.confirm) {
    trackEvent("plan_confirmed", {
      subgraphs: sizeBucket(plan.plan?.entries.length ?? 0),
      review_after_first: body.confirm.reviewAfterFirst !== false,
    });
    jobStarted({ job: "plan" }, plan.id, false);
  } else if (body.continue) {
    if (plan.state === "holding")
      trackEvent("plan_continued", { reason: plan.holdReason });
    jobStarted({ job: "plan" }, plan.id, false);
  } else if (body.pause) trackEvent("plan_paused");
  else if (body.cancel)
    trackEvent("subgraph_plan_cancelled", {
      state:
        plan.state === "proposed" || plan.state === "holding"
          ? plan.state
          : "running",
    });
  const before = new Set((plan.steps ?? []).map((s) => s.generationId));
  const live = r.plan?.steps?.findLast(
    (s) =>
      s.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" ||
      s.status === "ONTOLOGY_GENERATION_STATUS_RUNNING",
  );
  if (live) {
    watchJob(ws, { kind: "generation", ontologyId: o, id: live.generationId });
    if (!before.has(live.generationId))
      jobStarted(
        { job: "step", mode: live.mode ?? "draft" },
        live.generationId,
        false,
      );
  }
  planSeen(r.plan);
  return r;
};
