import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowUpRight, RotateCcw } from "lucide-react";
import type {
  AutomationNode,
  AutomationRunCounts,
  FoundryAutomation,
  FoundryAutomationRunNode,
} from "../../../shared/wfe";
import { sentence as asSentence } from "../../api";
import {
  Button,
  SkeletonText,
  StatusBadge,
  StatusDot,
  cx,
  formatNumber,
  formatRelative,
  plural,
  useNow,
} from "../../kit";
import { useWorkspace } from "../../ui";
import { aiQuery } from "../workspace/ai-api";
import {
  isLiveRun,
  listTriggerText,
  parseSpec,
  runUsd,
  stepStates,
  usdText,
  type StepState,
} from "./model";
import {
  RUN_STATUS,
  STEP_STATUS,
  TargetMark,
  TriggerMark,
  VendorMark,
  automationStatus,
  nodeIcon,
  stepTitle,
} from "./parts";
import { automationPaths as paths } from "./paths";
import {
  automationQueries,
  runAutomation,
  useNames,
  useStepEvents,
} from "./queries";
import {
  askModel,
  clock,
  fleetCounts,
  nodeTargets,
  runDuration,
  spanOf,
  toolSteps,
} from "./run-view";
import { Wires } from "./wires";

// The overview's Board (?view=board): the workspace's workflows as cards,
// each with what starts it, what it is for and how its last run went; the
// card selected opens its steps beside it, as its last run ran them, joined
// to it by soft connectors. The cards come from the list the overview
// already reads; only the selected one reads its workflow and its last run
// (two calls, never one per card), read again while that run is live.

/** The Board: its head, the workflows, and the selected one's steps. */
export function Board({
  automations,
  totals,
  days,
  lists,
}: {
  automations: FoundryAutomation[];
  totals: AutomationRunCounts;
  days: number;
  lists: ReturnType<typeof useNames>;
}) {
  const live = automations.some((a) => isLiveRun(a.lastRun)),
    now = useNow(live ? 1000 : 30_000);
  const [picked, setPicked] = useState<string | undefined>();
  // The one picked while it is listed, else the first with a live run,
  // else the first.
  const selected =
    automations.find((a) => a.id === picked) ??
    automations.find((a) => isLiveRun(a.lastRun)) ??
    automations[0];
  const counts = fleetCounts(automations, totals);
  const left = useRef<HTMLUListElement>(null),
    right = useRef<HTMLDivElement>(null);
  // The steps sit level with the card selected, as far as they fit.
  const [offset, setOffset] = useState(0);
  useLayoutEffect(() => {
    const measure = () => {
      const card = left.current?.querySelector<HTMLElement>(
          "[aria-pressed=true]",
        ),
        steps = right.current;
      if (!card || !steps || !left.current) return setOffset(0);
      const room = left.current.offsetHeight - steps.offsetHeight;
      setOffset(
        Math.max(
          0,
          Math.min(
            room,
            card.offsetTop + card.offsetHeight / 2 - steps.offsetHeight / 2,
          ),
        ),
      );
    };
    measure();
    const seen = new ResizeObserver(measure);
    if (left.current) seen.observe(left.current);
    if (right.current) seen.observe(right.current);
    return () => seen.disconnect();
  }, [selected?.id]);
  const kindOf = (id?: string) =>
    lists.connectors.find((c) => c.id === id)?.kind;
  return (
    <section className="au-board" aria-label="Board">
      <p className="au-board-head">
        <span>{plural(counts.workflows, "workflow")}</span>
        <span className={cx(counts.running > 0 && "is-live")}>
          {formatNumber(counts.running)} running
        </span>
        <span className={cx(counts.waiting > 0 && "is-waiting")}>
          {formatNumber(counts.waiting)}{" "}
          {counts.waiting === 1 ? "needs" : "need"} you in {days} days
        </span>
        <span>
          <strong>{usdText(counts.usdMicros)}</strong> in {days} days
        </span>
      </p>
      <div className={cx("au-board-body", selected && "has-selection")}>
        <ul ref={left} className="au-fleet" aria-label="Workflows">
          {automations.map((a) => (
            <li key={a.id}>
              <FleetCard
                automation={a}
                selected={a.id === selected?.id}
                onSelect={() => setPicked(a.id)}
                lists={lists}
                connectorKind={kindOf(a.triggerTarget)}
                now={now}
              />
            </li>
          ))}
        </ul>
        <div
          ref={right}
          className="au-board-steps"
          style={{ marginTop: offset }}
        >
          {selected && (
            <SelectedSteps
              key={selected.id}
              automation={selected}
              lists={lists}
              now={now}
            />
          )}
        </div>
      </div>
    </section>
  );
}

/** One workflow's card: a button that selects it. */
function FleetCard({
  automation: a,
  selected,
  onSelect,
  lists,
  connectorKind,
  now,
}: {
  automation: FoundryAutomation;
  selected: boolean;
  onSelect: () => void;
  lists: ReturnType<typeof useNames>;
  connectorKind?: string;
  now: number;
}) {
  const s = automationStatus(a),
    run = a.lastRun,
    waiting = a.stats?.waiting || 0,
    took = run ? runDuration(run, now) : undefined;
  return (
    <button
      type="button"
      className="au-fleet-card"
      aria-pressed={selected}
      data-wire={`workflow:${a.id}`}
      onClick={onSelect}
    >
      <span className="au-fleet-head">
        <strong className="au-fleet-name">{a.name}</strong>
        {run && isLiveRun(run) ? (
          <StatusBadge
            size="sm"
            status={RUN_STATUS[run.status || "queued"].status}
            label={RUN_STATUS[run.status || "queued"].label}
          />
        ) : (
          <StatusBadge size="sm" status={s.dot} label={s.label} />
        )}
      </span>
      <span className="au-fleet-line">
        <TriggerMark automation={a} connectorKind={connectorKind} />
        <span>
          {listTriggerText(a.triggerKind, a.triggerTarget, lists.names)}
        </span>
      </span>
      {a.description && <span className="au-fleet-task">{a.description}</span>}
      <span className="au-fleet-foot">
        <span className="au-fleet-state">
          {waiting > 0 ? (
            <span className="is-waiting">
              {formatNumber(waiting)} {waiting === 1 ? "needs" : "need"} you
            </span>
          ) : run ? (
            <>
              {/* The words after it say the same. */}
              <span aria-hidden>
                <StatusDot status={RUN_STATUS[run.status || "queued"].status} />
              </span>
              {isLiveRun(run)
                ? "Running now"
                : `Last run ${RUN_STATUS[run.status || "queued"].label.toLowerCase()}${run.createdAt ? ` ${formatRelative(run.createdAt, now)}` : ""}`}
            </>
          ) : (
            "Never run"
          )}
        </span>
        {run && (
          <span className="au-fleet-cost">
            {runUsd(run.usdMicros) > 0 && (
              <strong>{usdText(run.usdMicros)}</strong>
            )}
            {took !== undefined && <span>{clock(took)}</span>}
          </span>
        )}
      </span>
    </button>
  );
}

/**
 * The selected workflow's steps as its last run ran them (as saved, before
 * it has run), each a card joined to the workflow's.
 */
function SelectedSteps({
  automation,
  lists,
  now,
}: {
  automation: FoundryAutomation;
  lists: ReturnType<typeof useNames>;
  now: number;
}) {
  const { id: ws } = useWorkspace(),
    qc = useQueryClient();
  const runId = automation.lastRun?.id || "";
  const saved = useQuery(automationQueries.automation(ws, automation.id)),
    ran = useQuery({
      ...automationQueries.run(ws, automation.id, runId),
      enabled: !!runId,
    });
  const a = saved.data?.automation ?? automation,
    run = ran.data?.run;
  const read = parseSpec(run?.specJson || a.specJson || "");
  const [pending, setPending] = useState(false),
    [error, setError] = useState("");
  if (!read.ok)
    return saved.isPending || (runId && ran.isPending) ? (
      <SkeletonText lines={4} />
    ) : (
      <p className="au-hint">Its steps can’t be read.</p>
    );
  const spec = read.spec,
    states = run ? stepStates(spec, run) : undefined,
    byId = new Map(spec.nodes.map((n) => [n.id, n])),
    steps = new Map((run?.nodes || []).map((n) => [n.nodeId, n])),
    shown = read.order.filter((id) => byId.get(id)!.kind !== "trigger");
  const runAgain = async () => {
    setPending(true);
    setError("");
    try {
      await runAutomation(ws, a.id, crypto.randomUUID());
      void qc.invalidateQueries({ queryKey: [ws, "automations"] });
    } catch (e) {
      setError(asSentence((e as Error).message));
    } finally {
      setPending(false);
    }
  };
  const failed = run?.status === "failed",
    // Run again shows on the step that failed, else under the steps.
    failedStep = shown.find((id) => states?.get(id) === "failed");
  const again = failed && a.canRun && (
    <Button
      size="sm"
      icon={RotateCcw}
      pending={pending}
      onClick={() => void runAgain()}
    >
      Run again
    </Button>
  );
  return (
    <>
      <div className="au-board-steps-head">
        <span className="au-muted">
          {run
            ? `${isLiveRun(run) ? "Its run now" : "Its last run"}${run.createdAt ? `, ${formatRelative(run.createdAt, now)}` : ""}`
            : "Its steps: it hasn’t run yet"}
        </span>
        <Link
          className="au-link"
          to={
            run
              ? paths.automationRun(a.id, run.id, "timeline")
              : paths.automation(a.id)
          }
        >
          {run ? "Open the run" : "Open"}
          <ArrowUpRight size={13} aria-hidden />
        </Link>
      </div>
      <ol className="au-board-step-list" aria-label={`${a.name}: its steps`}>
        {shown.map((id) => (
          <li key={id}>
            <StepCard
              node={byId.get(id)!}
              step={steps.get(id)}
              state={states?.get(id)}
              lists={lists}
              now={now}
              action={id === failedStep ? again : undefined}
            />
          </li>
        ))}
      </ol>
      {failed && !failedStep && again}
      {error && (
        <p role="alert" className="hf-form-error">
          {error}
        </p>
      )}
      <Wires
        wires={shown.map((id) => ({
          from: `workflow:${a.id}`,
          to: `step:${id}`,
          lit: states?.get(id) === "running",
        }))}
      />
    </>
  );
}

/** One step of the selected workflow: what it does, how it went, on what, at what cost. */
function StepCard({
  node,
  step,
  state,
  lists,
  now,
  action,
}: {
  node: AutomationNode;
  step?: FoundryAutomationRunNode;
  state?: StepState;
  lists: ReturnType<typeof useNames>;
  now: number;
  action?: ReactNode;
}) {
  const Icon = nodeIcon(node),
    targets = nodeTargets(node),
    { start, end } = step ? spanOf(step) : {},
    // A branch not taken, or a step that never ran, took no time.
    took =
      start === undefined || state === "skipped" || state === "blocked"
        ? undefined
        : (end ?? (state === "running" ? now : start)) - start;
  const named = (kind: string, id: string) =>
    (kind === "connector"
      ? lists.names.connector(id)
      : kind === "ontology"
        ? lists.names.ontology(id)
        : kind === "dashboard"
          ? lists.names.dashboard(id)
          : lists.names.set(id)) || "Gone";
  return (
    <div
      className={cx(
        "au-step-card",
        `au-node--${node.kind}`,
        state && `is-${state}`,
      )}
      data-wire={`step:${node.id}`}
    >
      <span className="au-step-card-head">
        <span className="au-node-icon" aria-hidden>
          <Icon size={13} />
        </span>
        <span className="au-step-card-title">
          {stepTitle(node, lists.names, true, "brief")}
        </span>
        {state && (
          <StatusBadge
            size="sm"
            status={STEP_STATUS[state].status}
            label={STEP_STATUS[state].label}
          />
        )}
      </span>
      {(node.kind === "assistant" || targets.length > 0) && (
        <span className="au-step-card-uses">
          {node.kind === "assistant" && <FounderModel />}
          {targets.map((t) => (
            <span key={`${t.kind}:${t.id}`} className="au-step-card-target">
              <TargetMark
                kind={t.kind}
                connectorKind={
                  lists.connectors.find((c) => c.id === t.id)?.kind
                }
                size={14}
              />
              {named(t.kind, t.id)}
            </span>
          ))}
        </span>
      )}
      {((step && state !== "skipped" && state !== "blocked") || action) && (
        <span className="au-step-card-foot">
          <span>
            {runUsd(step?.usdMicros) > 0 && (
              <strong>{usdText(step?.usdMicros)}</strong>
            )}
            {took !== undefined && <span>{clock(took)}</span>}
          </span>
          {node.kind === "assistant" && step?.turnId && (
            <ToolCount turnId={step.turnId} />
          )}
          {action}
        </span>
      )}
    </div>
  );
}

/** The model Founder steps run on: the workspace's, from its AI setting. */
function FounderModel() {
  const { id: ws } = useWorkspace();
  const ai = useQuery({ ...aiQuery(ws), retry: false }),
    { vendor, model } = askModel(ai.data);
  return (
    <span className="au-step-card-target">
      <VendorMark vendor={vendor} />
      {model || "Founder"}
    </span>
  );
}

/** How many tool calls a Founder step made: its owner's alone to read. */
function ToolCount({ turnId }: { turnId: string }) {
  const { id: ws } = useWorkspace();
  const events = useStepEvents(ws, turnId);
  if (!events.data) return null;
  const n = toolSteps(events.data.events, true).length;
  return <span className="au-muted">{plural(n, "call")}</span>;
}
