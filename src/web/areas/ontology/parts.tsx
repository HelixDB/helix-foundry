import { useEffect, useRef, useState, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Check,
  CircleCheck,
  Gauge,
  KeyRound,
  LoaderCircle,
  RotateCcw,
  Sparkles,
  TriangleAlert,
  type LucideIcon,
} from "lucide-react";
import { SELF_HOSTED } from "../../../shared/deployment";
import type {
  FoundryLoad,
  FoundryOntology,
  GraphJob,
  JobStatus,
  OntologyGeneration,
  OntologySource,
  OntologyVersion,
} from "../../../shared/wfe";
import {
  Button,
  ButtonLink,
  ConfirmDialog,
  StatusBadge,
  cx,
  plural,
  useNow,
  type Status,
} from "../../kit";
import { sentence, errorText } from "../../api";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { SettingsLinked } from "../workspace/ai-gate";
import { AllowanceStopped } from "../workspace/allowance";
import { stoppedByAllowance } from "../workspace/usage";
import { usePlanEnded } from "../workspace/plan-ended";
import { DASHBOARD_URL } from "../workspace/members";
import {
  isRetrying,
  isUnderWay,
  isWaiting,
  ontologyQueries,
  setCurrentVersion,
} from "./queries";
import { GenerationQuestions } from "./questions";
import { versionFormat } from "./format";
import { ProgressBar, useGenerationProgress, useHeldJob } from "./job-progress";
import { failedCallNote } from "./progress";
import {
  generationTitle,
  jobBadge,
  lookingUp,
  revisionKind,
  ruleEvaluationRefusal,
} from "./model";
import { ontologyName, useOntology } from "./scope";
import { madeCurrentText, readLoadMove } from "./split-model";
import { useAccessCheck } from "../workspace/access-guard";
import { RemovedDialog, useComparison } from "./version-changes";
import { UnverifiedWarning, useUnverifiedSubgraphs } from "./make-current";

// Pieces several Ontology pages share.

const statuses: Record<string, Status> = {
  ONTOLOGY_GENERATION_STATUS_QUEUED: "queued",
  ONTOLOGY_GENERATION_STATUS_RUNNING: "running",
  ONTOLOGY_GENERATION_STATUS_SUCCEEDED: "succeeded",
  ONTOLOGY_GENERATION_STATUS_FAILED: "failed",
  ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT: "review",
  ONTOLOGY_GENERATION_STATUS_CANCELLED: "canceled",
};
export const generationStatus = (g?: OntologyGeneration | null): Status =>
  statuses[g?.status || ""] || "draft";
export function GenerationBadge({
  generation,
  size,
}: {
  generation?: OntologyGeneration;
  size?: "sm" | "md";
}) {
  const status = generationStatus(generation);
  return (
    <StatusBadge
      status={status}
      size={size}
      label={
        status === "draft"
          ? "Unknown"
          : isRetrying(generation)
            ? "Retrying"
            : isWaiting(generation)
              ? "Needs answers"
              : status === "canceled"
                ? "Cancelled"
                : undefined
      }
    />
  );
}

/** Why a retrying generation's last attempt failed, and when it runs next. */
function retryText(g: OntologyGeneration, now: number) {
  const reason = g.error ? sentence(g.error) : "The last attempt failed.",
    minutes = Math.ceil((Date.parse(g.nextAttemptAt || "") - now) / 60_000);
  return `${reason} Next attempt ${
    !(minutes > 0)
      ? "any moment now"
      : minutes === 1
        ? "within a minute"
        : `in ${minutes} minutes`
  }.`;
}

/**
 * That a generation in the queue again will be tried again, and why; one the
 * workspace's AI ran out under failed at nothing, and waits for more.
 */
export function GenerationRetry({
  generation: g,
  now,
}: {
  generation: OntologyGeneration;
  now: number;
}) {
  return stoppedByAllowance(g.error) ? (
    <Callout
      icon={Gauge}
      title="It waits for more AI"
      text={<AllowanceStopped text={g.error!} resumes />}
    />
  ) : (
    <Callout
      icon={RotateCcw}
      title="An attempt failed. Helix will try again"
      text={retryText(g, now)}
    />
  );
}

const loadBadges: Record<JobStatus, { status: Status; label: string }> = {
  queued: { status: "queued", label: "Queued" },
  running: { status: "running", label: "Loading" },
  succeeded: { status: "succeeded", label: "Loaded" },
  // Stopped before reading every document: a spending cap, the owner's
  // provider refusing its key or quota, or the model leaving some unread.
  budget_exhausted: { status: "stale", label: "Stopped early" },
  failed: { status: "failed", label: "Failed" },
  cancelled: { status: "canceled", label: "Cancelled" },
};
/**
 * How an ontology's newest load job went, for its row and its overview.
 * The overview passes its live load (`live`, liveRead of its loads): while
 * that load's job is parked looking people up, it reads queued, and the
 * badge says it is looking people up. A row has
 * only the job's status, which can't tell.
 */
export const lastLoadBadge = (
  o: FoundryOntology,
  live?: { load: FoundryLoad; job: GraphJob },
): { status: Status; label: string } =>
  live && lookingUp(live.job, live.load.enrichment)
    ? jobBadge(live.job, live.load.enrichment)
    : (o.lastLoad?.status && loadBadges[o.lastLoad.status]) || {
        status: "draft",
        label: "Not loaded",
      };

export const sourceLabel = (s?: OntologySource) =>
  s === "ONTOLOGY_SOURCE_MANUAL" ? "Written by hand" : "Generated";

/**
 * What a generation drafts from, for its one-line summary: its synced
 * tables and table files ("6 tables and 1 table file"), else its document
 * sets ("2 document sets").
 */
export function sourcesText(g: OntologyGeneration) {
  const tables = g.tables?.length || 0,
    files = g.documents?.length || 0;
  return tables || files
    ? [
        ...(tables ? [plural(tables, "table")] : []),
        ...(files ? [plural(files, "table file")] : []),
      ].join(" and ")
    : plural(g.documentSetIds?.length || 0, "document set");
}

// A callout card, as helix-foundry's Analyst cards (an-card).
export function Callout({
  icon: Icon,
  title,
  text,
  action,
  tone,
  live,
  children,
}: {
  icon: LucideIcon;
  title: ReactNode;
  text?: ReactNode;
  action?: ReactNode;
  tone?: "danger" | "muted";
  live?: boolean;
  // Under the text: a job's bar.
  children?: ReactNode;
}) {
  return (
    <div
      className={cx("on-card", tone && `is-${tone}`)}
      role={tone === "danger" ? "alert" : "status"}
    >
      <span className="on-card-icon" aria-hidden>
        <Icon size={16} className={live ? "hf-spin" : undefined} />
      </span>
      <div className="on-card-text">
        <strong>{title}</strong>
        {text && <p>{text}</p>}
        {children}
      </div>
      {action}
    </div>
  );
}

/**
 * One step of a step-by-step flow: the new-ontology wizard's, an
 * unfinished ontology's overview's and the sample's. Done, it is a line of
 * what it chose (`summary`), with Edit when `onEdit` is given; current or
 * running, it is open on `children`; upcoming, it says what it asks. A
 * `kept` step (the sample's, which runs by itself) is open on `children` in
 * every state, so nothing moves as the steps go by: its children say what
 * the step will hold until it does.
 */
export function FlowStep({
  id,
  number,
  title,
  text,
  optional,
  state,
  summary,
  onEdit,
  kept,
  children,
}: {
  id?: string;
  number: number;
  title: string;
  text: string;
  optional?: boolean;
  state: "done" | "current" | "running" | "upcoming";
  summary?: string;
  onEdit?: () => void;
  kept?: boolean;
  children?: ReactNode;
}) {
  const done = state === "done",
    open = kept || state === "current" || state === "running";
  return (
    <li
      id={id}
      className={cx("on-wizard-step", `is-${state}`)}
      aria-current={
        state === "current" || state === "running" ? "step" : undefined
      }
    >
      <div className="on-wizard-head">
        <span className="on-wizard-number" aria-hidden>
          {done ? (
            <Check size={12} />
          ) : state === "running" ? (
            <LoaderCircle size={12} className="hf-spin" />
          ) : (
            number
          )}
        </span>
        <span className="on-wizard-text">
          <strong>
            {title}
            {optional && <small>Optional</small>}
            {done && <span className="hf-sr-only"> (done)</span>}
            {state === "running" && (
              <span className="hf-sr-only"> (in progress)</span>
            )}
          </strong>
          <small>{done ? summary : text}</small>
        </span>
        {done && onEdit && (
          <Button
            size="sm"
            variant="ghost"
            aria-label={`Edit ${title}`}
            onClick={onEdit}
          >
            Edit
          </Button>
        )}
      </div>
      {open && <div className="on-wizard-body">{children}</div>}
    </li>
  );
}

/**
 * The ontology's queued or running generation, if any, as a callout, or
 * the questions one waits on. A subgraph plan's steps are its plan's to
 * show (./plan-live.tsx PlanCallout), and their questions its lanes'.
 */
export function LiveGeneration() {
  const { id } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    qc = useQueryClient();
  // A queued one waits for a card once the workspace's plan has ended.
  const planEnded = usePlanEnded();
  const list = useQuery(ontologyQueries.generations(id, o));
  const running = list.data?.generations?.find(
      (g) => isUnderWay(g) && !g.planStep,
    ),
    held = useHeldJob(running?.id),
    // A generation seen live that succeeded stays until its bar has
    // finished, drawn as it was running.
    ended = running
      ? undefined
      : list.data?.generations?.find(
          (g) =>
            g.id === held.id &&
            g.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        ),
    live = running ?? ended;
  const now = useNow();
  // When it ends, its version (or its failure) shows up on this page.
  const seen = useRef("");
  useEffect(() => {
    if (running) seen.current = running.id;
    else if (seen.current) {
      seen.current = "";
      void qc.invalidateQueries({ queryKey: [id, "ontology", o] });
    }
  }, [running?.id]);
  const progress = useGenerationProgress(id, o, live);
  if (!live) return null;
  if (isWaiting(live)) return <GenerationQuestions generation={live} />;
  const bar = progress && (
    <ProgressBar
      progress={progress}
      id={live.id}
      label={`Progress of ${ontologyName(ontology)}`}
      onFinished={held.finish}
    />
  );
  if (live.propose)
    return (
      <Callout
        icon={LoaderCircle}
        live
        title={
          live.propose.kind === "split"
            ? "The agent is proposing subgraphs"
            : "The agent is planning subgraphs"
        }
        text={
          isRetrying(live)
            ? retryText(live, now)
            : live.propose.kind === "split"
              ? "It groups a version’s types into subgraphs. Nothing changes until you create the split."
              : `From ${sourcesText(live)}. You review the plan before anything is drafted.`
        }
        action={
          <ButtonLink size="sm" to={paths.generation(o, live.id)}>
            View progress
          </ButtonLink>
        }
      >
        {bar}
      </Callout>
    );
  if (live.revision)
    return (
      <Callout
        icon={LoaderCircle}
        live
        title={
          revisionKind(live) === "split"
            ? live.revision.dryRun
              ? "Checking the split"
              : "Creating the split version"
            : live.revision.dryRun
              ? "Checking edits"
              : "Creating an edited version"
        }
        text={
          isRetrying(live)
            ? retryText(live, now)
            : "Your current version stays as it is."
        }
        action={
          <ButtonLink size="sm" to={paths.generation(o, live.id)}>
            View progress
          </ButtonLink>
        }
      >
        {bar}
      </Callout>
    );
  const title = generationTitle(live, ""),
    failedCall = failedCallNote(live);
  return (
    <Callout
      icon={LoaderCircle}
      live
      title={
        ended || live.status === "ONTOLOGY_GENERATION_STATUS_RUNNING"
          ? "Drafting a new ontology"
          : isRetrying(live)
            ? stoppedByAllowance(live.error)
              ? "A new ontology waits for more AI"
              : "Retrying a new ontology"
            : planEnded
              ? "A new ontology is waiting. It starts when a card is added"
              : "A new ontology is queued"
      }
      text={
        // The model call that failed last may say where an owner fixes it.
        <SettingsLinked
          text={`From ${sourcesText(live)}${title ? `, for “${title}”` : ""}. ${
            isRetrying(live)
              ? retryText(live, now)
              : failedCall
                ? sentence(failedCall)
                : ontology.currentVersionId
                  ? "Your current version stays as it is."
                  : "You review the draft before it is used."
          }`}
        />
      }
      action={
        <ButtonLink size="sm" to={paths.generation(o, live.id)}>
          View progress
        </ButtonLink>
      }
    >
      {bar}
    </Callout>
  );
}

/**
 * Points the ontology at `version`, from the current version the page saw:
 * nothing while it is that one.
 */
export function MakeCurrent({
  version,
  currentId,
  variant = "primary",
  size,
}: {
  version: OntologyVersion;
  // The current version's id, as loaded; "" for none.
  currentId: string;
  variant?: "primary" | "secondary";
  size?: "sm" | "md";
}) {
  const { id, role, notify } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient();
  const [confirming, setConfirming] = useState(false),
    [pending, setPending] = useState(false);
  // Who would stop reading through source grants, asked before it changes.
  const access = useAccessCheck();
  // What it lacks of the current version, which the confirmation lists:
  // read once it is asked for; and its subgraphs nobody verified, which it
  // warns of.
  const comparison = useComparison(version, currentId, confirming),
    unverified = useUnverifiedSubgraphs(version.id, confirming);
  if (!canManage(role) || version.id === currentId) return null;
  // Lists omit definitions. Open the immutable version to check its rules,
  // instead of fetching a potentially large definition for every list row.
  if (versionFormat(version) === "agent_bundle" && !version.definition)
    return (
      <ButtonLink
        to={paths.version(o, version.id)}
        variant={variant}
        size={size}
      >
        Review version
      </ButtonLink>
    );
  const refusal = ruleEvaluationRefusal(version.definition);
  if (refusal) return <p className="on-muted">{refusal}</p>;
  const run = async () => {
    setPending(true);
    if (
      !(await access.check(
        { loadVersion: { ontologyId: o, versionId: version.id } },
        `Make v${version.version} current`,
      ))
    ) {
      setPending(false);
      setConfirming(false);
      return;
    }
    try {
      const made = await setCurrentVersion(id, o, {
        versionId: version.id,
        expectedCurrentVersionId: currentId,
      });
      // With what became of the current load, when the two versions'
      // subgraphs made that a question; else the words it always had.
      notify(madeCurrentText(version.version, readLoadMove(made.loadMove)));
      setConfirming(false);
    } catch (e) {
      // A stale pointer (someone moved it) says so; the reload shows why.
      notify(errorText(e), e);
      setConfirming(false);
    } finally {
      setPending(false);
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
    }
  };
  return (
    <>
      <Button
        variant={variant}
        size={size}
        icon={CircleCheck}
        onClick={() => setConfirming(true)}
      >
        Make current
      </Button>
      {confirming &&
        (comparison.state === "ready" && comparison.changes.removed.length ? (
          <RemovedDialog
            version={version}
            current={comparison.against}
            removed={comparison.changes.removed}
            pending={pending}
            onConfirm={() => void run()}
            onCancel={() => setConfirming(false)}
          >
            <UnverifiedWarning unverified={unverified} />
          </RemovedDialog>
        ) : (
          <ConfirmDialog
            title={`Make version ${version.version} current?`}
            description={
              currentId
                ? "The current version is replaced in this ontology. You can switch back at any time."
                : "The ontology starts using this version."
            }
            // Unchecked, it may drop what the current version defines: it
            // says so, in the danger tone.
            confirmLabel={
              comparison.state === "failed"
                ? "Make current without checking"
                : "Make current"
            }
            tone={comparison.state === "failed" ? "danger" : "default"}
            // Until it is known whether it lacks what the current one has.
            pending={pending || comparison.state === "loading"}
            onConfirm={run}
            onCancel={() => setConfirming(false)}
          >
            {comparison.state === "loading" && (
              <p className="on-muted" role="status">
                Checking what it changes from the current version…
              </p>
            )}
            {comparison.state === "failed" && (
              <p className="on-muted" role="status">
                Couldn’t read the versions to check what this one lacks of the
                current one, which new loads would stop writing.{" "}
                <button
                  type="button"
                  className="on-link"
                  onClick={comparison.retry}
                >
                  Check again
                </button>
              </p>
            )}
            <UnverifiedWarning unverified={unverified} />
          </ConfirmDialog>
        ))}
      {access.dialog}
    </>
  );
}

/** "Generate" in a page header, for those who may. */
export function GenerateButton({
  variant = "primary",
}: {
  variant?: "primary" | "secondary";
}) {
  const { role } = useWorkspace(),
    { id: o } = useOntology();
  if (!canManage(role)) return null;
  return (
    <ButtonLink variant={variant} icon={Sparkles} to={paths.generate(o)}>
      Generate
    </ButtonLink>
  );
}

/**
 * What the new-ontology wizard leaves on the page it lands on, the
 * generation's or, when the draft didn't start, the ontology's: that it
 * created the database (whose first key nobody was shown), and why the
 * draft didn't start. What it asked for stays in this tab for the
 * overview's setup (./setup.tsx), which carries on from it.
 */
export type Arrival = {
  newDatabase?: boolean;
  generateFailed?: { message: string };
};

/** The wizard's notes (Arrival) as callouts, until dismissed. */
export function ArrivalNotes() {
  const { slug } = useWorkspace(),
    { ontology } = useOntology(),
    navigate = useNavigate();
  const arrival = (useLocation().state || {}) as Arrival,
    failed = arrival.generateFailed;
  const dismiss = (key: keyof Arrival) =>
    navigate(".", { replace: true, state: { ...arrival, [key]: undefined } });
  return (
    <>
      {failed && (
        <Callout
          icon={TriangleAlert}
          tone="danger"
          title={`${ontologyName(ontology)} is created, but its draft didn’t start`}
          text={
            <SettingsLinked
              text={`${sentence(failed.message)} What you chose is kept below: generate it again from there.`}
            />
          }
          action={
            <Button
              size="sm"
              variant="ghost"
              onClick={() => dismiss("generateFailed")}
            >
              Dismiss
            </Button>
          }
        />
      )}
      {/* A local build's database keys are never served, and it has no
          dashboard to revoke them in, so it says nothing. */}
      {!SELF_HOSTED && arrival.newDatabase && (
        <Callout
          icon={KeyRound}
          tone="muted"
          title={`Helix gave ${ontology.databaseName || "the new database"} a first API key`}
          text="Foundry doesn’t keep it: it reads the database with your session. If nothing else will use the key, revoke it in the Helix dashboard."
          action={
            <span className="on-card-actions">
              {ontology.projectId && ontology.tenantId && (
                <a
                  className="hf-btn hf-btn--secondary hf-btn--sm"
                  href={`${DASHBOARD_URL}/${encodeURIComponent(slug)}/${encodeURIComponent(ontology.projectId)}/database/${encodeURIComponent(ontology.tenantId)}`}
                  target="_blank"
                  rel="noreferrer"
                >
                  Open its keys
                </a>
              )}
              <Button
                size="sm"
                variant="ghost"
                onClick={() => dismiss("newDatabase")}
              >
                Dismiss
              </Button>
            </span>
          }
        />
      )}
    </>
  );
}
