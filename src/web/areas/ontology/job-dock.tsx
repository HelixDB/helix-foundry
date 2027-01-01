import "./ontology.css";
import { useEffect, useState, type ReactNode } from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  CircleAlert,
  CircleCheck,
  ListChecks,
  LoaderCircle,
  X,
} from "lucide-react";
import type {
  FoundryLoad,
  FoundryOntology,
  FoundryOntologyLivePlan,
  FoundryReviewSummary,
  OntologyGeneration,
} from "../../../shared/wfe";
import { ApiError } from "../../api";
import { formatNumber, useStoredState } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { liveRead } from "../documents/model";
import { refreshSummary, useReviewSummary } from "../reviews/cards-api";
import {
  ProgressBar,
  useGenerationProgress,
  useHeldJob,
  useLoadJobProgress,
} from "./job-progress";
import { generationKind, generationTitle, revisionKind } from "./model";
import { newestReload, reloadJobText } from "./reload-model";
import {
  isBusyLoad,
  isLive,
  isLiveJob,
  isWaiting,
  ontologyQueries,
} from "./queries";
import { usePlanEnded } from "../workspace/plan-ended";
import { liveHoldLine } from "./plan-edit";
import { ontologyName } from "./scope";
import { useSampleOntology } from "./use-sample-ontology";
import { useWatchedJobs } from "./use-watched-jobs";
import {
  followJob,
  shownOn,
  unwatchJob,
  type WatchedJob,
} from "./watched-jobs";

// The job dock: at the sidebar's foot on every page, a card for each
// generation and load this browser started (./watched-jobs.ts) while the
// page open doesn't show it, with its step, bar and time left, then how it
// ended and where to go next. In the sidebar, it never covers the page.
// A first draft that queues its load (loadWhenReady) hands its card to that
// load. Dismissing a card, opening where it points once it ended, or
// seeing it end on a page that shows it stops following it; a job the WFE
// says is gone or not the person's to read is dropped.

export function JobDock() {
  const { id } = useWorkspace(),
    { pathname } = useLocation(),
    jobs = useWatchedJobs(id),
    sample = useSampleOntology()?.id;
  // Subgraph plans waiting for a person, from the cached ontology list
  // (the shell reads it): never read for the dock alone.
  const holding = (
    useQuery({ ...ontologyQueries.list(id), enabled: false }).data
      ?.ontologies ?? []
  ).flatMap((o) =>
    o.livePlan?.state === "holding" ? [{ ontology: o, plan: o.livePlan }] : [],
  );
  const [dismissedText, setDismissed] = useStoredState(
      `foundry.jobs.plan-holds.dismissed.v1:${id}`,
      "",
    ),
    dismissed = dismissedText.split("\n").filter(Boolean),
    holds = holding.filter(
      (h) =>
        !dismissed.includes(holdKey(h.plan)) &&
        !pathname.startsWith(paths.plan(h.ontology.id, h.plan.id)),
    );
  if (!jobs.length && !holds.length) return null;
  return (
    <section className="on-job-dock" aria-label="Jobs in progress">
      {holds.map((h) => (
        <PlanHoldCard
          key={"plan" + h.plan.id}
          ontology={h.ontology}
          plan={h.plan}
          onDismiss={() =>
            // The newest few: older holds have long moved on.
            setDismissed(
              [holdKey(h.plan), ...dismissed].slice(0, 20).join("\n"),
            )
          }
        />
      ))}
      {jobs.map((job) => {
        const hidden = shownOn(job, pathname, sample);
        return job.kind === "generation" ? (
          <GenerationCard
            key={job.kind + job.id}
            ws={id}
            job={job}
            hidden={hidden}
          />
        ) : (
          <LoadCard key={job.kind + job.id} ws={id} job={job} hidden={hidden} />
        );
      })}
    </section>
  );
}

// A hold is dismissed until the plan holds again, for another reason or
// another subgraph.
const holdKey = (p: FoundryOntologyLivePlan) =>
  `${p.id}:${p.holdReason}:${p.entryName || ""}`;

/** A subgraph plan that waits for a person: why, and a way to it. */
function PlanHoldCard({
  ontology,
  plan,
  onDismiss,
}: {
  ontology: FoundryOntology;
  plan: FoundryOntologyLivePlan;
  onDismiss: () => void;
}) {
  const title = "A subgraph plan is waiting";
  return (
    <section
      className="on-job-card is-waiting"
      aria-label={title}
      role="status"
    >
      <span className="on-job-card-icon" aria-hidden>
        <ListChecks size={16} />
      </span>
      <div className="on-job-card-text">
        <strong>{title}</strong>
        <span className="on-job-card-name">{ontologyName(ontology)}</span>
        <span>{liveHoldLine(plan)}</span>
        <span className="on-job-card-links">
          <Link
            className="on-job-card-link"
            to={paths.plan(ontology.id, plan.id)}
          >
            Open the plan
          </Link>
        </span>
      </div>
      <button
        type="button"
        className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
        aria-label={`Dismiss ${title}`}
        title="Dismiss"
        onClick={onDismiss}
      >
        <X size={14} aria-hidden />
      </button>
    </section>
  );
}

type Ending = {
  tone: "done" | "failed";
  title: string;
  go: string;
  label: string;
  // A quieter second link beside it.
  also?: { go: string; label: string };
};

function Card({
  ws,
  job,
  hidden,
  name,
  title,
  ending,
  progressTo,
  children,
}: {
  ws: string;
  job: WatchedJob;
  // Where View progress goes while it runs: its page, unless said.
  progressTo?: string;
  // The page open shows the job: no card, and once it ends there, seen.
  hidden: boolean;
  name: string;
  // While it runs.
  title: string;
  ending: Ending | null;
  children?: ReactNode;
}) {
  const seen = hidden && !!ending;
  useEffect(() => {
    if (seen) unwatchJob(ws, job.kind, job.id);
  }, [seen]);
  if (hidden) return null;
  const stop = () => {
      unwatchJob(ws, job.kind, job.id);
      // The card goes: Feedback, right under the dock, takes its focus.
      document.querySelector<HTMLElement>(".hf-feedback-button")?.focus();
    },
    Icon = !ending
      ? LoaderCircle
      : ending.tone === "done"
        ? CircleCheck
        : CircleAlert;
  return (
    <section
      className={"on-job-card" + (ending ? ` is-${ending.tone}` : "")}
      aria-label={ending ? ending.title : title}
      role={ending?.tone === "failed" ? "alert" : "status"}
    >
      <span className="on-job-card-icon" aria-hidden>
        <Icon size={16} className={ending ? undefined : "hf-spin"} />
      </span>
      <div className="on-job-card-text">
        <strong>{ending ? ending.title : title}</strong>
        <span className="on-job-card-name">{name}</span>
        {children}
        <span className="on-job-card-links">
          <Link
            className="on-job-card-link"
            to={ending ? ending.go : progressTo || jobPath(job)}
            // Following it opens another page, which the keys then reach.
            onClick={
              ending ? () => unwatchJob(ws, job.kind, job.id) : undefined
            }
          >
            {ending ? ending.label : "View progress"}
          </Link>
          {ending?.also && (
            <Link
              className="on-job-card-link is-quiet"
              to={ending.also.go}
              onClick={() => unwatchJob(ws, job.kind, job.id)}
            >
              {ending.also.label}
            </Link>
          )}
        </span>
      </div>
      <button
        type="button"
        className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
        aria-label={`Dismiss ${ending ? ending.title : title}`}
        title="Dismiss"
        onClick={stop}
      >
        <X size={14} aria-hidden />
      </button>
    </section>
  );
}

// A job the WFE says is gone (deleted, with its ontology) or no longer the
// person's to read; any other failure is read again.
const gone = (e: unknown) =>
  e instanceof ApiError && (e.status === 404 || e.status === 403);

const jobPath = (job: WatchedJob) =>
  job.kind === "generation"
    ? paths.generation(job.ontologyId, job.id)
    : paths.load(job.ontologyId, job.id);

/** The ontology's name, from its read or the cached list. */
function useOntologyLabel(ws: string, o: string) {
  const one = useQuery(ontologyQueries.ontology(ws, o));
  return one.data ? ontologyName(one.data.ontology) : "";
}

function GenerationCard({
  ws,
  job,
  hidden,
}: {
  ws: string;
  job: WatchedJob;
  hidden: boolean;
}) {
  const o = job.ontologyId,
    read = useQuery(ontologyQueries.generation(ws, o, job.id)),
    g = read.data?.generation,
    name = useOntologyLabel(ws, o),
    held = useHeldJob(g && isLive(g) ? g.id : undefined);
  const succeeded = g?.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    // A first draft's load was queued as it was stored: its card follows
    // that load, once a read of the loads started after the draft was seen
    // done says (until then it hasn't ended, here or on a page showing it).
    handoff = succeeded && !!g?.loadWhenReady,
    [fresh, setFresh] = useState(false),
    // Its bar finishes beside the ending before it goes.
    progress = useGenerationProgress(
      ws,
      o,
      g && (isLive(g) || (succeeded && held.id === g.id)) ? g : undefined,
    );
  const loads = useQuery({
    ...ontologyQueries.loads(ws, o),
    enabled: handoff,
  });
  useEffect(() => {
    // A read already under way may predate the load: this one replaces it.
    if (handoff) void loads.refetch().then(() => setFresh(true));
  }, [handoff]);
  const next = fresh ? liveRead(loads.data?.loads) : undefined;
  useEffect(() => {
    if (next) followJob(ws, job, { kind: "load", id: next.load.id });
  }, [next && next.load.id]);
  useEffect(() => {
    if (gone(read.error)) unwatchJob(ws, job.kind, job.id);
  }, [read.error]);
  if (!g || next) return null;
  return (
    <Card
      ws={ws}
      job={job}
      hidden={hidden}
      name={name}
      title={generationRunning(g)}
      // A plan's step is followed on its plan.
      progressTo={
        g.planStep?.planId ? paths.plan(o, g.planStep.planId) : undefined
      }
      ending={handoff && !fresh ? null : generationEnding(g, o)}
    >
      {progress && (
        <ProgressBar
          progress={progress}
          id={job.id}
          label={`Progress of ${name}`}
          onFinished={held.finish}
        />
      )}
    </Card>
  );
}

/** What a generation's card says while it runs, by its kind. */
export function generationRunning(g: OntologyGeneration): string {
  const sub = g.planStep?.subgraph ? `“${g.planStep.subgraph}”` : "a subgraph";
  switch (generationKind(g)) {
    case "plan":
      return "Proposing subgraphs";
    case "proposal":
      return "Proposing a split into subgraphs";
    case "step":
      return g.planStep?.mode === "exports"
        ? `Adding exports to ${sub}`
        : g.planStep?.mode === "redraft"
          ? `Redrafting ${sub}`
          : `Drafting ${sub}`;
    case "preview":
    case "save":
      return revisionKind(g) === "split"
        ? "Splitting into subgraphs"
        : "Creating an edited version";
    case "draft":
      return `Drafting ${generationTitle(g, "") ? `“${generationTitle(g, "")}”` : "an ontology"}`;
  }
}

/**
 * How a generation's card ends: what it made, or that it failed, and where
 * to look. A plan's proposal opens the plan it stored (or the split editor
 * on its cut); a plan's step opens its plan, which goes on or waits.
 */
export function generationEnding(
  g: OntologyGeneration,
  o: string,
): Ending | null {
  if (isLive(g)) return null;
  const succeeded = g.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    kind = generationKind(g);
  if (kind === "plan" || kind === "proposal") {
    const go =
      succeeded && kind === "plan" && g.propose?.proposedPlanId
        ? paths.plan(o, g.propose.proposedPlanId)
        : succeeded && kind === "proposal" && g.propose?.versionId
          ? paths.splitEditor(o, g.propose.versionId, g.id)
          : paths.generation(o, g.id);
    return succeeded
      ? {
          tone: "done",
          title:
            kind === "plan"
              ? "Subgraph plan ready to review"
              : "Split proposal ready",
          go,
          label: "Review it",
        }
      : {
          tone: "failed",
          title: "The proposal failed",
          go,
          label: "See why",
        };
  }
  if (kind === "step") {
    const sub = g.planStep?.subgraph
        ? `“${g.planStep.subgraph}”`
        : "A subgraph",
      go = g.planStep?.planId
        ? paths.plan(o, g.planStep.planId)
        : paths.generation(o, g.id);
    if (isWaiting(g))
      return {
        tone: "done",
        title: `${sub} has questions for you`,
        go: paths.generation(o, g.id),
        label: "Answer them",
      };
    return succeeded
      ? { tone: "done", title: `${sub} drafted`, go, label: "Open the plan" }
      : {
          tone: "failed",
          title: `${sub} didn’t draft`,
          go,
          label: "Open the plan",
        };
  }
  if (succeeded)
    return {
      tone: "done",
      title: g.revision
        ? revisionKind(g) === "split"
          ? "Split version ready"
          : "Edited version ready"
        : "Draft ready to review",
      go: g.resultVersionId
        ? paths.version(o, g.resultVersionId)
        : paths.generation(o, g.id),
      label: "Review it",
    };
  return {
    tone: "failed",
    title: g.revision
      ? revisionKind(g) === "split"
        ? "The split failed"
        : "The edited version failed"
      : "The draft failed",
    go: paths.generation(o, g.id),
    label: "See why",
  };
}

function LoadCard({
  ws,
  job,
  hidden,
}: {
  ws: string;
  job: WatchedJob;
  hidden: boolean;
}) {
  const o = job.ontologyId,
    read = useQuery(ontologyQueries.load(ws, o, job.id)),
    l = read.data?.load,
    summary = useReviewSummary().get(o),
    live = l?.jobs?.find(isLiveJob),
    name = useOntologyLabel(ws, o),
    planEnded = usePlanEnded(),
    held = useHeldJob(live?.id),
    // Its bar finishes beside the ending before it goes.
    bar =
      live ??
      l?.jobs?.find((j) => j.id === held.id && j.status === "succeeded"),
    progress = useLoadJobProgress(bar);
  useEffect(() => {
    if (gone(read.error)) unwatchJob(ws, job.kind, job.id);
  }, [read.error]);
  // Its end may have made it current, with cards to decide.
  const qc = useQueryClient(),
    busy = !l || isBusyLoad(l);
  useEffect(() => {
    if (!busy) void refreshSummary(qc, ws);
  }, [busy]);
  if (!l) return null;
  return (
    <Card
      ws={ws}
      job={job}
      hidden={hidden}
      name={name}
      title={
        live?.kind === "reload"
          ? `${reloadJobText(live, l)!.replace(/`/g, "")}${live.status === "queued" ? ": queued" : ""}`
          : live?.status === "queued"
            ? planEnded
              ? "The load starts when a card is added"
              : "Load queued"
            : "Loading the database"
      }
      ending={loadEnding(l, o, summary?.loadId === l.id ? summary : undefined)}
    >
      {progress && (
        <ProgressBar
          progress={progress}
          id={bar?.id}
          label={`Progress of ${name}’s load`}
          onFinished={held.finish}
        />
      )}
    </Card>
  );
}

// A current load points at asking about it (a new chat on the ontology's
// Ask), else at the Explorer; cards to decide add a quieter link to the
// Review page. The count is the review cards index's (`counted`, the
// summary of this load, less the walk's own choices); while the index is
// still sorting its reviews, the link names none.
function loadEnding(
  l: FoundryLoad,
  o: string,
  counted: FoundryReviewSummary | undefined,
): Ending | null {
  if (isBusyLoad(l)) return null;
  // A reload of some subgraphs ends by its own job: the load stays as it
  // was, current, whatever came of it.
  const reload = newestReload(l);
  if (reload?.status === "failed" || reload?.status === "cancelled")
    return {
      tone: "failed",
      title:
        reload.status === "cancelled"
          ? "The reload was cancelled"
          : "The reload failed",
      go: paths.load(o, l.id),
      label: "See why",
    };
  if (l.status !== "ready" && l.status !== "partial")
    return {
      tone: "failed",
      title: "The load failed",
      go: paths.load(o, l.id),
      label: "See why",
    };
  const open = counted?.open ?? 0;
  const review = open
    ? `Review ${formatNumber(open)}${counted?.more ? "+" : ""}`
    : counted?.indexing && "Review";
  return {
    tone: "done",
    title: reload
      ? reload.status === "budget_exhausted"
        ? "Subgraphs reloaded, in part"
        : "Subgraphs reloaded"
      : l.status === "ready"
        ? "Data loaded"
        : "Data loaded, in part",
    ...(l.current
      ? { go: paths.ask(o, { new: true }), label: "Ask about it" }
      : { go: paths.explore(o), label: "Explore it" }),
    ...(review && { also: { go: paths.review(o), label: review } }),
  };
}
