import "./plan.css";
import "./split.css";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowDown,
  ArrowUp,
  CircleCheck,
  CircleX,
  Hourglass,
  ListChecks,
  LoaderCircle,
  Pause,
  Play,
  Sparkles,
  Trash2,
  TriangleAlert,
} from "lucide-react";
import { SHOWS_COST } from "../../../shared/deployment";
import type * as wfe from "../../../shared/wfe";
import { ApiError, errorText, sentence } from "../../api";
import {
  Button,
  ButtonLink,
  ConfirmDialog,
  EmptyState,
  IconButton,
  Page,
  PageHeader,
  Panel,
  SkeletonText,
  StatusBadge,
  Tag,
  formatDate,
  formatRelative,
  plural,
  useNow,
  type Status,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { formatUsd } from "../documents/model";
import {
  AiRefusal,
  SettingsLinked,
  useAiConfigured,
} from "../workspace/ai-gate";
import { AllowanceStopped } from "../workspace/allowance";
import { readAgentBundle } from "./model";
import { Callout, MakeCurrent } from "./parts";
import {
  PLAN_STATE_WORDS,
  describeEntry,
  laneLine,
  madeVersions,
  moveEntry,
  nextPlanMode,
  planPolls,
  removeEntry,
  renameEntry,
  setSource,
  setUse,
  usdField,
  usdMicros,
  usableBy,
} from "./plan-edit";
import {
  HOLD_ACTION_WORDS,
  LANE_WORDS,
  continueOf,
  estimateLine,
  expandPlan,
  holdCopy,
  planBaseOf,
  planLanes,
  planReason,
  sourceKey,
  subgraphHue,
  validatePlanDraft,
  type HoldAction,
  type Lane,
  type PlanBase,
  type PlanField,
  type PlanProblem,
} from "./plan-model";
import {
  PlanSourceGrid,
  PlanSourcesPending,
  usePlanSourceOptions,
} from "./plan-sources";
import {
  ontologyQueries,
  planQueries,
  runOntologyPlan,
  updateOntologyPlan,
} from "./queries";
import { ontologyName, useOntology } from "./scope";
import { useSampleOntology } from "./use-sample-ontology";
import * as subgraphs from "./subgraphs";

// /ontology/:ontologyId/plans/:planId: one subgraph plan (contract 4.49.0),
// read every 3 s while it runs or a step of it is live.
//
// Proposed, owners and admins shape it before it runs: each subgraph's
// card (its name, description and uses; a redraft keeps the version's),
// its order and the sources each drafts from in a table-level grid (a
// source may sit in several). Every edit is checked as the WFE checks it
// (validatePlanDraft, after expandPlan) beside what it is about, and saved
// (PATCH, at the revision read) as a checkbox changes or a field is left,
// while nothing is wrong with it; a plan that moved on meanwhile is read
// again and the edits sent over it. Then the estimate, the ceiling on its
// spend, whether it stops for review after its first subgraph, whether it
// loads its last version when done, and Confirm.
//
// Running or holding, a lane per subgraph says where it stands
// (planLanes), and a hold says why it waits and what a person can do
// (holdCopy, continueOf). Done, it lists the versions its steps made and
// offers to make the last one current, unless it was made current and
// loaded as asked. Cancelled or expired, it is read only, with Start a new
// plan. Members see every state without its actions.

const PLAN_POLL_MS = 3000;

const STATE_STATUS: Record<wfe.PlanState, Status> = {
  proposed: "draft",
  running: "running",
  holding: "review",
  done: "succeeded",
  cancelled: "canceled",
  expired: "stale",
};

const LANE_STATUS: Record<Lane["state"], Status> = {
  planned: "queued",
  drafting: "running",
  needs_input: "review",
  drafted: "succeeded",
  stopped: "stale",
  failed: "failed",
};

// The checks' words start with a subgraph's name as often as not, whose
// case is its own: they get a closing stop, never a capital.
const stopped = (message: string) =>
  /[.!?]$/.test(message) ? message : message + ".";

export function PlanPage({ planId }: { planId: string }) {
  const { id, role } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    qc = useQueryClient();
  const query = useQuery({
    ...planQueries.plan(id, o, planId),
    refetchInterval: (q: { state: { data?: wfe.OntologyPlanResponse } }) =>
      planPolls(q.state.data?.plan ?? undefined) ? PLAN_POLL_MS : false,
  });
  const plan = query.data?.plan ?? undefined;
  // A step that ended, a hold or an end changes the ontology's versions,
  // generations and live plan: they are read again.
  const moved = plan
    ? `${plan.state}:${(plan.steps ?? []).map((s) => s.status).join()}`
    : "";
  const seen = useRef("");
  useEffect(() => {
    if (!moved) return;
    if (seen.current && seen.current !== moved) {
      void qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      void qc.invalidateQueries({ queryKey: [id, "ontologies"] });
    }
    seen.current = moved;
  }, [moved]);
  const crumbs = [
    { label: "Ontologies", to: paths.ontologies() },
    { label: ontologyName(ontology), to: paths.ontology(o) },
    { label: "Schema versions", to: paths.versions(o) },
  ];
  if (query.isPending)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title="Subgraph plan" />
        <SkeletonText lines={6} />
      </Page>
    );
  if (!plan) {
    const missing =
      query.error instanceof ApiError && query.error.status === 404;
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title="Plan unavailable" />
        <EmptyState
          icon={ListChecks}
          title={
            missing
              ? "This plan doesn’t exist in this ontology"
              : "Couldn’t load this plan"
          }
          text={missing ? undefined : errorText(query.error)}
          action={
            missing ? (
              <ButtonLink to={paths.ontology(o)}>
                Back to the ontology
              </ButtonLink>
            ) : (
              <Button
                pending={query.isFetching}
                onClick={() => void query.refetch()}
              >
                Retry
              </Button>
            )
          }
        />
      </Page>
    );
  }
  return (
    <PlanView
      key={plan.id}
      plan={plan}
      manages={canManage(role)}
      crumbs={crumbs}
    />
  );
}

function PlanView({
  plan,
  manages,
  crumbs,
}: {
  plan: wfe.OntologyPlan;
  manages: boolean;
  crumbs: { label: string; to: string }[];
}) {
  const { id } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient();
  const now = useNow(60_000);
  // The version the plan was made over, read whole: its subgraphs are the
  // plan's base. None for a plan over no finished version.
  const baseVersion = useQuery({
    ...ontologyQueries.version(id, o, plan.baseVersionId || ""),
    enabled: !!plan.baseVersionId,
  });
  const base: PlanBase | undefined = !plan.baseVersionId
    ? null
    : baseVersion.data?.version
      ? planBaseOf(
          readAgentBundle(baseVersion.data.version.definition).layout,
          baseVersion.data.version.subgraphs,
        )
      : undefined;
  const entries = plan.plan?.entries ?? [];
  const hueNames = [
    ...entries.map((e) => e.name),
    ...(base ?? []).map((s) => s.name),
  ];
  // A run's action: confirm, continue, pause or cancel, at the revision read.
  const [acting, setActing] = useState<string | null>(null),
    [actionError, setActionError] = useState<{
      what: string;
      error: unknown;
    } | null>(null);
  const run = async (
    what: string,
    action: Omit<wfe.RunOntologyPlanRequest, "revision">,
  ) => {
    setActing(what);
    setActionError(null);
    try {
      const r = await runOntologyPlan(id, o, plan, {
        ...action,
        revision: plan.revision ?? 0,
      } as wfe.RunOntologyPlanRequest);
      qc.setQueryData(planQueries.plan(id, o, plan.id).queryKey, r);
      return true;
    } catch (e) {
      setActionError({ what, error: e });
      // A plan that moved on is read again, so the next try is at its revision.
      if (planReason(e) === "FOUNDRY_SUBGRAPH_PLAN_STALE")
        void qc.invalidateQueries({
          queryKey: planQueries.plan(id, o, plan.id).queryKey,
        });
      return false;
    } finally {
      setActing(null);
    }
  };
  const [cancelling, setCancelling] = useState(false);
  const live =
    plan.state === "proposed" ||
    plan.state === "running" ||
    plan.state === "holding";
  const spent = Number(plan.spentUsdMicros || 0),
    ceiling = Number(plan.maxUsdMicros || 0);
  const title =
    plan.state === "proposed" ? "Review the subgraph plan" : "Subgraph plan";
  return (
    <Page>
      <PageHeader
        breadcrumbs={[...crumbs, { label: "Subgraph plan" }]}
        eyebrow="Subgraph plan"
        title={title}
        documentTitle="Subgraph plan"
        meta={
          <>
            <StatusBadge
              status={STATE_STATUS[plan.state]}
              label={PLAN_STATE_WORDS[plan.state]}
            />
            <span>{plural(entries.length, "subgraph")}</span>
            {SHOWS_COST && plan.state !== "proposed" && (
              <span>
                {formatUsd(spent)} spent
                {ceiling > 0 && ` of the ${formatUsd(ceiling)} ceiling`}
              </span>
            )}
            <span title={formatDate(plan.createdAt)}>
              {plan.proposedByGenerationId ? "Proposed" : "Planned"}{" "}
              {formatRelative(plan.createdAt || "", now)}
            </span>
            {plan.expiresAt &&
              (plan.state === "proposed" || plan.state === "holding") && (
                <span title={formatDate(plan.expiresAt)}>
                  Expires {formatDate(plan.expiresAt, false)}
                </span>
              )}
          </>
        }
        actions={
          manages &&
          live && (
            <>
              {plan.state === "running" && !plan.pauseRequested && (
                <Button
                  icon={Pause}
                  pending={acting === "pause"}
                  disabled={!!acting}
                  onClick={() => void run("pause", { pause: {} })}
                >
                  Pause
                </Button>
              )}
              <Button
                icon={CircleX}
                variant="ghost"
                disabled={!!acting}
                onClick={() => setCancelling(true)}
              >
                Cancel plan
              </Button>
            </>
          )
        }
      />
      <div className="on-stack">
        {actionError && (
          <ActionError
            what={actionError.what}
            error={actionError.error}
            onDismiss={() => setActionError(null)}
          />
        )}
        {plan.state === "proposed" ? (
          <ProposedPlan
            plan={plan}
            base={base}
            baseError={
              baseVersion.isError
                ? {
                    error: baseVersion.error,
                    retrying: baseVersion.isFetching,
                    retry: () => void baseVersion.refetch(),
                  }
                : null
            }
            hueNames={hueNames}
            manages={manages}
            confirming={acting === "confirm"}
            onConfirm={(confirm) => void run("confirm", { confirm })}
          />
        ) : (
          <>
            <PlanState
              plan={plan}
              manages={manages}
              acting={acting}
              onContinue={(action, cont) => void run(action.kind, cont)}
            />
            <Lanes plan={plan} hueNames={hueNames} />
            <Panel
              title="Sources"
              subtitle="What each subgraph drafts from."
              padded={false}
            >
              <SourceGrid plan={plan} hueNames={hueNames} />
            </Panel>
          </>
        )}
      </div>
      {cancelling && (
        <ConfirmDialog
          title="Cancel this plan?"
          description={
            plan.state === "proposed"
              ? "Nothing is drafted. You can plan again from Generate."
              : "Its live step is cancelled and nothing more is drafted. The versions its steps made stay."
          }
          confirmLabel="Cancel plan"
          cancelLabel="Keep it"
          tone="danger"
          pending={acting === "cancel"}
          onConfirm={async () => {
            if (await run("cancel", { cancel: {} })) setCancelling(false);
          }}
          onCancel={() => setCancelling(false)}
        />
      )}
    </Page>
  );
}

const ACTION_WORDS: Record<string, string> = {
  confirm: "Couldn’t start the plan",
  pause: "Couldn’t pause the plan",
  cancel: "Couldn’t cancel the plan",
};

/** Why a run's action was refused, in the WFE's words. */
function ActionError({
  what,
  error,
  onDismiss,
}: {
  what: string;
  error: unknown;
  onDismiss: () => void;
}) {
  const ready = useAiConfigured();
  return (
    <AiRefusal action="Drafting subgraphs" error={error} ready={ready}>
      <Callout
        icon={TriangleAlert}
        tone="danger"
        title={ACTION_WORDS[what] ?? "Couldn’t continue the plan"}
        text={
          <SettingsLinked
            text={
              // A plan the checks refuse is in their words.
              error instanceof ApiError && error.code === 3
                ? stopped(error.message)
                : errorText(error)
            }
          />
        }
        action={
          <Button size="sm" variant="ghost" onClick={onDismiss}>
            Dismiss
          </Button>
        }
      />
    </AiRefusal>
  );
}

// ---------------------------------------------------------------- Proposed

function ProposedPlan({
  plan,
  base,
  baseError,
  hueNames,
  manages,
  confirming,
  onConfirm,
}: {
  plan: wfe.OntologyPlan;
  // Undefined while the version it was made over is read, or when that
  // read failed (baseError).
  base: PlanBase | undefined;
  baseError: { error: Error; retrying: boolean; retry: () => void } | null;
  hueNames: string[];
  manages: boolean;
  confirming: boolean;
  onConfirm: (confirm: wfe.PlanConfirm) => void;
}) {
  const { id } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient(),
    ai = useAiConfigured();
  const key = planQueries.plan(id, o, plan.id).queryKey;
  // Edits not yet saved: null while the page shows the plan as stored.
  const [draft, setDraft] = useState<wfe.DraftPlan | null>(null);
  const shown: wfe.DraftPlan = draft ?? plan.plan ?? { entries: [] };
  const caps = { unitCap: plan.unitCap, maxTables: plan.maxTables };
  const check = (p: wfe.DraftPlan): PlanProblem[] =>
    base === undefined
      ? []
      : validatePlanDraft(expandPlan(p, base), base, caps);
  const problems = check(shown);
  // Saving: one PATCH at a time, each of the newest edits; a plan that moved
  // on is read again once and the edits sent over it.
  const latest = useRef<wfe.DraftPlan | null>(null),
    sending = useRef(false),
    revision = useRef(plan.revision ?? 0);
  revision.current = Math.max(revision.current, plan.revision ?? 0);
  const [saving, setSaving] = useState(false),
    [saveError, setSaveError] = useState<unknown>(null);
  const flush = async () => {
    if (sending.current || !latest.current) return;
    sending.current = true;
    setSaving(true);
    setSaveError(null);
    let reread = false;
    try {
      while (latest.current && !check(latest.current).length) {
        const sent: wfe.DraftPlan = latest.current;
        try {
          const r = await updateOntologyPlan(id, o, plan.id, {
            revision: revision.current,
            plan: sent,
          });
          qc.setQueryData(key, r);
          revision.current = r.plan?.revision ?? revision.current;
          if (latest.current === sent) {
            latest.current = null;
            setDraft(null);
          }
        } catch (e) {
          if (planReason(e) !== "FOUNDRY_SUBGRAPH_PLAN_STALE" || reread) {
            setSaveError(e);
            break;
          }
          reread = true;
          const fresh = await qc.fetchQuery({
            ...planQueries.plan(id, o, plan.id),
            staleTime: 0,
          });
          if (fresh.plan?.state !== "proposed") break;
          revision.current = fresh.plan.revision ?? 0;
        }
      }
    } catch (e) {
      setSaveError(e);
    } finally {
      sending.current = false;
      setSaving(false);
    }
  };
  // A field's edit shows at once and is saved when it is left; a tick saves
  // at once.
  const edit = (next: wfe.DraftPlan) => {
    latest.current = next;
    setDraft(next);
  };
  const commit = (next: wfe.DraftPlan) => {
    edit(next);
    void flush();
  };
  const sources = usePlanSourceOptions(useSampleOntology()?.id === o),
    options = sources.state === "ready" ? sources.options : undefined;
  // The run's settings, until Confirm.
  // The ceiling (an install's, in its own dollars; a hosted plan runs to the
  // estimate's without naming it) follows the newest estimate until the person types one
  // (null until then): Confirm then sends none, and the WFE takes the
  // estimate's.
  const suggested = Number(plan.estimate?.ceilingUsdMicros || 0);
  const [typedCeiling, setCeilingText] = useState<string | null>(null),
    [review, setReview] = useState(plan.reviewAfterFirst ?? true),
    [load, setLoad] = useState(!!plan.loadWhenDone);
  const ceilingText =
    typedCeiling ?? (suggested > 0 ? usdField(suggested) : "");
  const ceiling =
    typedCeiling !== null && typedCeiling.trim()
      ? usdMicros(typedCeiling)
      : undefined;
  const about = (entry: number, field: PlanField) =>
    problems
      .filter((p) => p.entry === entry && p.field === field)
      .map((p) => stopped(p.message));
  const planWide = problems
    .filter((p) => p.entry === null || p.entry >= shown.entries.length)
    .map((p) => stopped(p.message));
  const unsaved = draft !== null;
  const line = estimateLine(plan.estimate);
  const first = shown.entries[0]?.name || "the first subgraph";
  const fieldError = (messages: string[]) =>
    messages.length > 0 && (
      <small className="on-error-text">{messages.join(" ")}</small>
    );
  return (
    <>
      <p className="on-muted on-plan-intro">
        {plan.baseVersionId
          ? "Each subgraph is drafted in its turn over the version the plan was made on, every other subgraph kept as it is. Each step makes a version, the next step’s base."
          : "The agent proposed drafting this ontology in parts. Each subgraph is drafted in its turn, every earlier one kept as it is. Each step makes a version, the next step’s base."}
      </p>
      <Panel
        title="Subgraphs"
        subtitle="Drafted one at a time, in this order. A subgraph uses earlier ones, or the version’s."
      >
        <div className="on-plan-entries">
          {shown.entries.map((e, i) => {
            const redraft = e.mode === "redraft",
              locked = !manages || redraft,
              choices = usableBy(shown, base ?? null, i),
              bytes = new TextEncoder().encode(e.description).length,
              label = e.name || `Subgraph ${i + 1}`;
            return (
              <section
                key={i}
                className="on-plan-entry"
                aria-label={`${i + 1}. ${label}`}
              >
                <header className="on-plan-entry-head">
                  <span
                    className="on-plan-hue"
                    style={{ background: subgraphHue(hueNames, e.name) }}
                    aria-hidden
                  />
                  <strong>
                    {i + 1}. {label}
                  </strong>
                  <Tag>{redraft ? "Redraft" : "New"}</Tag>
                  <Tag>{plural(e.sources.length, "source")}</Tag>
                  {manages && (
                    <span className="on-plan-entry-actions">
                      <IconButton
                        size="sm"
                        icon={ArrowUp}
                        label={`Move ${label} earlier`}
                        disabled={i === 0}
                        onClick={() => commit(moveEntry(shown, i, -1))}
                      />
                      <IconButton
                        size="sm"
                        icon={ArrowDown}
                        label={`Move ${label} later`}
                        disabled={i === shown.entries.length - 1}
                        onClick={() => commit(moveEntry(shown, i, 1))}
                      />
                      <IconButton
                        size="sm"
                        icon={Trash2}
                        label={`Remove ${label} from the plan`}
                        disabled={shown.entries.length === 1}
                        onClick={() => commit(removeEntry(shown, i))}
                      />
                    </span>
                  )}
                </header>
                <div className="on-plan-fields">
                  <label className="hf-field">
                    <span>Name</span>
                    <input
                      value={e.name}
                      maxLength={64}
                      readOnly={locked}
                      aria-invalid={about(i, "name").length > 0 || undefined}
                      onChange={(ev) =>
                        edit(renameEntry(shown, i, ev.target.value))
                      }
                      onBlur={() => void flush()}
                    />
                    {fieldError(about(i, "name"))}
                  </label>
                  <label className="hf-field">
                    <span>Description</span>
                    <input
                      value={e.description}
                      readOnly={locked}
                      placeholder="What it holds, in a sentence or two"
                      aria-invalid={
                        about(i, "description").length > 0 || undefined
                      }
                      onChange={(ev) =>
                        edit(describeEntry(shown, i, ev.target.value))
                      }
                      onBlur={() => void flush()}
                    />
                    {fieldError(about(i, "description")) ||
                      (!locked && (
                        <small>
                          {bytes} of {subgraphs.MAX_DESCRIPTION_BYTES} bytes
                        </small>
                      ))}
                  </label>
                </div>
                {redraft && (
                  <p className="on-muted">
                    A redraft keeps the version’s name, description and uses of{" "}
                    {e.name}.
                  </p>
                )}
                {choices.length > 0 && (
                  <div
                    className="on-split-uses"
                    role="group"
                    aria-label={`${label} uses`}
                  >
                    <span>Uses</span>
                    {choices.map((n) => (
                      <label key={n} className="checkbox">
                        <input
                          type="checkbox"
                          checked={(e.uses ?? []).includes(n)}
                          disabled={locked}
                          onChange={(ev) =>
                            commit(setUse(shown, i, n, ev.target.checked))
                          }
                        />
                        {n}
                      </label>
                    ))}
                  </div>
                )}
                {fieldError(about(i, "uses"))}
                {fieldError(about(i, "sources"))}
              </section>
            );
          })}
        </div>
      </Panel>
      <Panel
        title="Sources"
        subtitle="Tick what each subgraph drafts from. A source may sit in several subgraphs."
        padded={false}
      >
        {sources.state === "ready" ? (
          <PlanSourceGrid
            label="Sources of the plan’s subgraphs"
            options={sources.options}
            maxHeight={420}
            columns={shown.entries.map((e, i) => ({
              name: String(i),
              label: e.name || `Subgraph ${i + 1}`,
              chosen: e.sources,
              hue: subgraphHue(hueNames, e.name),
            }))}
            onToggle={
              manages
                ? (column, source, on) =>
                    commit(setSource(shown, Number(column), source.ref, on))
                : undefined
            }
          />
        ) : (
          <PlanSourcesPending sources={sources} />
        )}
      </Panel>
      {(shown.leftOut ?? []).length > 0 && (
        <Panel
          title="Left out"
          subtitle="What the agent left out of the plan, and why. Tick one in the grid to draft it."
        >
          <ul className="on-plan-left-out">
            {(shown.leftOut ?? []).map((l, i) => {
              const k = sourceKey(l.source),
                option = options?.find((x) => x.key === k);
              return (
                <li key={i}>
                  <strong>{option?.label ?? "A source"}</strong>
                  {option && (
                    <span className="on-muted"> ({option.group})</span>
                  )}
                  {l.reason && <>: {l.reason}</>}
                </li>
              );
            })}
          </ul>
        </Panel>
      )}
      <Panel title="Run">
        <div className="on-plan-run">
          {line && <p>{line}</p>}
          {manages && (
            <>
              {SHOWS_COST && (
                <label className="hf-field on-plan-ceiling">
                  <span>Ceiling</span>
                  <input
                    inputMode="decimal"
                    value={ceilingText}
                    placeholder="The estimate’s"
                    aria-invalid={ceiling === null || undefined}
                    onChange={(e) => setCeilingText(e.target.value)}
                  />
                  {ceiling === null ? (
                    <small className="on-error-text">
                      Enter an amount in dollars, above $0.
                    </small>
                  ) : (
                    <small>
                      The run stops for you once it has spent this. It may pass
                      it by up to one step.
                    </small>
                  )}
                </label>
              )}
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={review}
                  onChange={(e) => setReview(e.target.checked)}
                />
                Stop for review after {first}
              </label>
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={load}
                  onChange={(e) => setLoad(e.target.checked)}
                />
                When done, make the last version current and load it
              </label>
            </>
          )}
        </div>
        {manages && (
          <div className="on-generate-foot">
            {planWide.length > 0 && (
              <p className="on-error-text" role="status">
                {planWide.join(" ")}
              </p>
            )}
            {unsaved && !saving && problems.length > 0 && (
              <p className="on-muted" role="status">
                Not saved yet: fix what the checks say first.
              </p>
            )}
            {saving && (
              <p className="on-muted" role="status">
                Saving…
              </p>
            )}
            {!!saveError && (
              <Callout
                icon={TriangleAlert}
                tone="danger"
                title="Couldn’t save the plan"
                text={
                  saveError instanceof ApiError && saveError.code === 3
                    ? stopped(saveError.message)
                    : errorText(saveError)
                }
                action={
                  <Button size="sm" onClick={() => void flush()}>
                    Try again
                  </Button>
                }
              />
            )}
            {baseError && (
              <Callout
                icon={TriangleAlert}
                tone="danger"
                title="Couldn’t read the version this plan builds on"
                text={`Confirm waits until it can be checked against it. ${errorText(baseError.error)}`}
                action={
                  <Button
                    size="sm"
                    pending={baseError.retrying}
                    onClick={baseError.retry}
                  >
                    Retry
                  </Button>
                }
              />
            )}
            {ai === false ? (
              <AiRefusal action="Drafting subgraphs" error={null} ready={ai} />
            ) : (
              <div className="hf-form-actions">
                <Button
                  variant="primary"
                  icon={Play}
                  pending={confirming}
                  disabled={
                    unsaved ||
                    saving ||
                    problems.length > 0 ||
                    base === undefined ||
                    ceiling === null
                  }
                  onClick={() =>
                    onConfirm({
                      reviewAfterFirst: review,
                      loadWhenDone: load,
                      ...(ceiling ? { maxUsdMicros: String(ceiling) } : {}),
                    })
                  }
                >
                  Confirm
                </Button>
              </div>
            )}
          </div>
        )}
      </Panel>
    </>
  );
}

// ---------------------------------------------------------------- Run

/**
 * What a plan past proposed says above its lanes: why it holds and what to
 * do (owners and admins), that it pauses after its live step, that it is
 * done (with the versions it made), or that it ended.
 */
function PlanState({
  plan,
  manages,
  acting,
  onContinue,
}: {
  plan: wfe.OntologyPlan;
  manages: boolean;
  acting: string | null;
  onContinue: (
    action: HoldAction,
    cont: { continue: wfe.PlanContinue },
  ) => void;
}) {
  const { id: o } = useOntology();
  const hold = holdCopy(plan);
  if (plan.state === "done") return <DonePlan plan={plan} />;
  if (plan.state === "cancelled" || plan.state === "expired")
    return (
      <Callout
        icon={CircleX}
        tone="muted"
        title={
          plan.state === "cancelled"
            ? "This plan was cancelled"
            : "This plan expired"
        }
        text={
          plan.state === "cancelled"
            ? "Nothing more is drafted. The versions its steps made stay."
            : "It waited too long for someone to confirm or continue it. The versions its steps made stay."
        }
        action={
          manages && (
            <ButtonLink
              size="sm"
              icon={Sparkles}
              to={paths.generate(o, { mode: nextPlanMode(plan) })}
            >
              Start a new plan
            </ButtonLink>
          )
        }
      />
    );
  if (!hold)
    return (
      <Callout
        icon={LoaderCircle}
        tone="muted"
        live
        title="Drafting subgraphs"
        text="Each subgraph is drafted in its turn. You can leave this page: the plan runs on its own."
      />
    );
  return (
    <HoldCallout
      hold={hold}
      plan={plan}
      manages={manages}
      acting={acting}
      onContinue={onContinue}
    />
  );
}

function HoldCallout({
  hold,
  plan,
  manages,
  acting,
  onContinue,
}: {
  hold: NonNullable<ReturnType<typeof holdCopy>>;
  plan: wfe.OntologyPlan;
  manages: boolean;
  acting: string | null;
  onContinue: (
    action: HoldAction,
    cont: { continue: wfe.PlanContinue },
  ) => void;
}) {
  const { id: o } = useOntology();
  // The ceiling a person may set as they continue: an install's. A hosted
  // plan names no amount, and goes on to the one suggested.
  const raise = SHOWS_COST
    ? hold.actions.find(
        (a): a is Extract<HoldAction, { kind: "raise" }> => a.kind === "raise",
      )
    : undefined;
  const [raiseText, setRaiseText] = useState(
    raise ? usdField(raise.suggestedUsdMicros) : "",
  );
  const raiseTo = raise ? usdMicros(raiseText) : null,
    raiseLow = !!raise && raiseTo !== null && raiseTo < raise.minUsdMicros;
  const title =
    hold.kind === "pausing"
      ? "Pausing"
      : hold.kind === "allowance"
        ? "Waiting for more AI"
        : hold.kind === "review"
          ? "Waiting for your review"
          : hold.kind === "failed" || hold.kind === "refused"
            ? "The plan stopped"
            : "Waiting for you";
  const text =
    hold.kind === "allowance" ? (
      <AllowanceStopped text={hold.text} resumes />
    ) : hold.settingsLinked ? (
      <SettingsLinked text={sentence(hold.text)} />
    ) : (
      hold.text
    );
  const buttons = manages
    ? hold.actions.map((a) => {
        if (a.kind === "review")
          return (
            <ButtonLink
              key="review"
              size="sm"
              to={`${paths.version(o, a.versionId, "subgraphs")}&subgraph=${encodeURIComponent(a.subgraph)}`}
            >
              {HOLD_ACTION_WORDS.review}
            </ButtonLink>
          );
        const cont = continueOf(a, raiseTo ?? undefined);
        return (
          <Button
            key={a.kind}
            size="sm"
            variant={a.kind === "skip" ? "secondary" : "primary"}
            pending={acting === a.kind}
            disabled={
              !!acting || (a === raise && (raiseTo === null || raiseLow))
            }
            onClick={() => cont && onContinue(a, { continue: cont })}
          >
            {HOLD_ACTION_WORDS[a.kind]}
          </Button>
        );
      })
    : [];
  // Members are told who can continue it.
  const note =
    !manages && hold.actions.length > 0
      ? " An owner or admin can continue it."
      : "";
  return (
    <Callout
      icon={
        hold.kind === "pausing"
          ? Hourglass
          : hold.kind === "failed" || hold.kind === "refused"
            ? TriangleAlert
            : ListChecks
      }
      tone={
        hold.kind === "failed" || hold.kind === "refused" ? "danger" : undefined
      }
      title={title}
      text={
        <>
          {text}
          {note}
        </>
      }
      action={
        buttons.length > 0 && (
          <span className="on-plan-hold-actions">{buttons}</span>
        )
      }
    >
      {manages && raise && (
        <label className="hf-field on-plan-ceiling">
          <span>New ceiling</span>
          <input
            inputMode="decimal"
            value={raiseText}
            aria-invalid={raiseTo === null || raiseLow || undefined}
            onChange={(e) => setRaiseText(e.target.value)}
          />
          <small
            className={
              raiseTo === null || raiseLow ? "on-error-text" : undefined
            }
          >
            {raiseTo === null
              ? "Enter an amount in dollars, above $0."
              : raiseLow
                ? `Above the ${formatUsd(Number(plan.spentUsdMicros || 0))} spent so far.`
                : `${formatUsd(Number(plan.spentUsdMicros || 0))} spent so far.`}
          </small>
        </label>
      )}
    </Callout>
  );
}

/** A done plan: the versions its steps made, and making the last current. */
function DonePlan({ plan }: { plan: wfe.OntologyPlan }) {
  const { id } = useWorkspace(),
    { id: o, ontology } = useOntology();
  const head = plan.headVersionId || "";
  const version = useQuery({
    ...ontologyQueries.version(id, o, head),
    enabled: !!head,
  });
  const current = ontology.currentVersionId || "";
  const loaded = plan.loadWhenDone && !!head && current === head;
  return (
    <Callout
      icon={CircleCheck}
      title="Every subgraph is drafted"
      text={
        loaded ? (
          <>
            Made current and loading.{" "}
            <Link to={paths.loads(o)}>See its load</Link>
          </>
        ) : current === head ? (
          "Its last version is the current version."
        ) : (
          "Review its last version, then make it current to load it."
        )
      }
      action={
        !loaded &&
        version.data?.version && (
          <MakeCurrent
            version={version.data.version}
            currentId={current}
            size="sm"
          />
        )
      }
    />
  );
}

/** A lane per subgraph: where it stands, what it spent, and its links. */
function Lanes({
  plan,
  hueNames,
}: {
  plan: wfe.OntologyPlan;
  hueNames: string[];
}) {
  const { id } = useWorkspace(),
    { id: o } = useOntology();
  const lanes = planLanes(plan);
  // Versions by number, for the links of drafted subgraphs.
  const versions = useQuery(ontologyQueries.versions(id, o)),
    numbers = useMemo(
      () =>
        new Map(
          (versions.data?.versions ?? []).map(
            (v) => [v.id, v.version] as const,
          ),
        ),
      [versions.data],
    );
  const made = madeVersions(plan);
  return (
    <Panel
      title="Subgraphs"
      subtitle="Drafted one at a time, in this order. Each step’s version is the next one’s base."
    >
      <ol className="on-plan-lanes" aria-label="The plan’s subgraphs">
        {lanes.map((lane) => {
          const link = ((): { to: string; text: string } | null => {
            switch (lane.state) {
              case "planned":
                return null;
              case "drafted":
              case "stopped":
                return lane.versionId
                  ? {
                      to: paths.version(o, lane.versionId),
                      text: numbers.has(lane.versionId)
                        ? `Version ${numbers.get(lane.versionId)}`
                        : "Its version",
                    }
                  : null;
              case "needs_input":
                return {
                  to: paths.generation(o, lane.generationId),
                  text: "Answer its questions",
                };
              default:
                return {
                  to: paths.generation(o, lane.generationId),
                  text: "Open the step",
                };
            }
          })();
          return (
            <li key={lane.entry} className="on-plan-lane">
              <span
                className="on-plan-hue"
                style={{ background: subgraphHue(hueNames, lane.name) }}
                aria-hidden
              />
              <div className="on-plan-lane-main">
                <strong>
                  {lane.entry + 1}. {lane.name}
                </strong>
                {lane.mode === "redraft" && <Tag>Redraft</Tag>}
                <p className="on-muted">
                  {laneLine(lane)}
                  {lane.state === "needs_input" &&
                    lane.answersDueAt &&
                    `. If no one answers by ${formatDate(lane.answersDueAt)}, Helix answers them itself`}
                </p>
              </div>
              <StatusBadge
                size="sm"
                status={
                  lane.state === "drafting" && lane.queued
                    ? "queued"
                    : LANE_STATUS[lane.state]
                }
                label={
                  lane.state === "drafting" && lane.queued
                    ? "Queued"
                    : LANE_WORDS[lane.state]
                }
              />
              {link ? (
                <Link className="on-plan-lane-link" to={link.to}>
                  {link.text}
                </Link>
              ) : (
                <span className="on-plan-lane-link" />
              )}
            </li>
          );
        })}
      </ol>
      {made.length > 0 && (
        <p className="on-muted on-plan-made">
          Versions made:{" "}
          {made.map((m, i) => (
            <span key={m.generationId}>
              {i > 0 && ", "}
              <Link to={paths.version(o, m.versionId)}>
                {numbers.has(m.versionId)
                  ? `version ${numbers.get(m.versionId)}`
                  : "a version"}
              </Link>{" "}
              ({m.mode === "exports" ? `exports for ${m.name}` : m.name})
            </span>
          ))}
          .
        </p>
      )}
    </Panel>
  );
}

/** The plan's sources, read only: a column per subgraph. */
function SourceGrid({
  plan,
  hueNames,
}: {
  plan: wfe.OntologyPlan;
  hueNames: string[];
}) {
  const { id: o } = useOntology();
  const sources = usePlanSourceOptions(useSampleOntology()?.id === o);
  if (sources.state !== "ready")
    return <PlanSourcesPending sources={sources} />;
  return (
    <PlanSourceGrid
      label="Sources of the plan’s subgraphs"
      options={sources.options.filter((op) =>
        (plan.plan?.entries ?? []).some((e) =>
          e.sources.some((s) => sourceKey(s) === op.key),
        ),
      )}
      maxHeight={320}
      columns={(plan.plan?.entries ?? []).map((e, i) => ({
        name: String(i),
        label: e.name,
        chosen: e.sources,
        hue: subgraphHue(hueNames, e.name),
      }))}
    />
  );
}
