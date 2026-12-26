import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { SELF_HOSTED } from "../../../shared/deployment";
import type { GraphJob, OntologyGeneration } from "../../../shared/wfe";
import { ProgressLine, cx, useNow } from "../../kit";
import { ontologyQueries } from "./queries";
import {
  expectedDuration,
  generationProgress,
  loadProgress,
  progressLine,
  type DocumentSample,
  type JobProgress,
} from "./progress";

// A job's bar (./progress.ts says what moves it): the step it is at, a
// bar, and the time left or so far. Drawn by the live callouts, the
// generation's and the load's pages and the job dock.

// When this browser first saw each job reading documents, for the rate
// its time left goes by. Kept for the visit, so every view of a job agrees.
const samples = new Map<string, DocumentSample>();

// How often a live bar moves: its words change by the minute at most.
const TICK_MS = 5000;

/** A load job's bar, moving while there is a job; null without one. */
export function useLoadJobProgress(job: GraphJob | null | undefined) {
  const now = useNow(job ? TICK_MS : 60_000),
    p = job?.progress,
    reading =
      job?.status === "running" &&
      job.phase === "documents" &&
      !!p?.documentsTotal;
  useEffect(() => {
    if (job && reading && !samples.has(job.id))
      samples.set(job.id, { at: Date.now(), done: p?.documentsDone || 0 });
  }, [job?.id, reading]);
  return job ? loadProgress(job, samples.get(job.id), now) : null;
}

/**
 * A generation's bar, against how long the ontology's earlier generations
 * of its kind took (its generations list, which pages poll while one is
 * live); null without a generation.
 */
export function useGenerationProgress(
  ws: string,
  ontologyId: string,
  g: OntologyGeneration | null | undefined,
) {
  const now = useNow(g ? TICK_MS : 60_000),
    history = useQuery({
      ...ontologyQueries.generations(ws, ontologyId),
      enabled: !!g,
    });
  return g
    ? generationProgress(
        g,
        expectedDuration(g, history.data?.generations || [], SELF_HOSTED),
        now,
      )
    : null;
}

/**
 * Holds a job's bar past its end, so it fills and fades before it goes:
 * `id` is the job this view last saw live (pass the live job's id, or
 * nothing), until `finish` (the bar's `onFinished`) is called. The view
 * draws that job once it succeeded, then lets it go.
 */
export function useHeldJob(liveId: string | undefined) {
  const ran = useRef(""),
    [finished, setFinished] = useState("");
  if (liveId) ran.current = liveId;
  const id = ran.current;
  return { id: id === finished ? "" : id, finish: () => setFinished(id) };
}

/**
 * The bar: its step, then the time left or so far. `id` names the job, so
 * the bar never shows less than it has for it (a retry queued again, the
 * dock's card and the page drawing the same job), and finishes before it
 * fades once the job is done; its line then says how long it took.
 */
export function ProgressBar({
  progress,
  id,
  label,
  onFinished,
  className,
}: {
  progress: JobProgress;
  id?: string;
  // What is in progress, for screen readers ("Drafting Sales graph").
  label: string;
  // Its line filled and faded (`ProgressLine`).
  onFinished?: () => void;
  className?: string;
}) {
  const line = progressLine(progress);
  return (
    <div className={cx("on-progress", className)}>
      <ProgressLine
        id={id}
        value={progress.fraction}
        span={progress.span}
        // A load's phases take minutes: its creep goes half the way left
        // every 20 s.
        pace={20_000}
        label={label}
        valueText={[progress.step, line].filter(Boolean).join(". ")}
        onFinished={onFinished}
      />
      <p className="on-progress-line">
        <span>{progress.step}</span>
        {line && <span className="on-progress-time">{line}</span>}
      </p>
    </div>
  );
}
