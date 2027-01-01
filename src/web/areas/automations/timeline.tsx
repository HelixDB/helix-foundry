import { SHOWS_COST } from "../../../shared/deployment";
import type { CSSProperties, ReactNode } from "react";
import { GitBranch } from "lucide-react";
import type {
  AutomationNode,
  AutomationSpec,
  FoundryAutomation,
  FoundryAutomationRun,
  FoundryAutomationRunNode,
} from "../../../shared/wfe";
import { StatusBadge, cx, useNow } from "../../kit";
import { useWorkspace } from "../../ui";
import {
  isLiveRun,
  runUsd,
  usdText,
  type Names,
  type StepState,
} from "./model";
import { RUN_STATUS, STEP_STATUS, nodeIcon, stepTitle } from "./parts";
import { useStepEvents } from "./queries";
import { CancelRun } from "./runs";
import {
  barOf,
  clock,
  laneState,
  runDuration,
  runLanes,
  spanOf,
  spendShares,
  stepUsage,
  ticks,
  tookText,
  toolSteps,
  typicalDuration,
  type Lane,
} from "./run-view";

// The Runs tab's Timeline (?view=timeline, beside the canvas): the run open
// as a waterfall. A row per step in the order a run takes them, its name on
// the left and, on one time axis from the run's start to its end (now while
// live), a bar where and as long as it ran, with how long on the right. A
// condition's branches follow it as groups, indented, a branch the run
// didn't take muted, "Not taken". To the agent's owner, a Founder step's
// tool calls follow it, each on the same axis. Under it, what its Founder
// steps spent of the run. A row selects its step, as the canvas does.

export function Timeline({
  automation,
  run,
  spec,
  order,
  states,
  runs,
  names,
  email,
  selected,
  onSelect,
}: {
  automation: FoundryAutomation;
  run: FoundryAutomationRun;
  spec: AutomationSpec;
  order: string[];
  states: ReadonlyMap<string, StepState>;
  // The runs read so far, for how long a run usually takes.
  runs: readonly FoundryAutomationRun[];
  names: Names;
  email: boolean;
  selected?: string;
  onSelect: (id: string) => void;
}) {
  const live = isLiveRun(run),
    now = useNow(live ? 1000 : 60_000);
  const lanes = runLanes(spec, order),
    byId = new Map(spec.nodes.map((n) => [n.id, n])),
    steps = new Map((run.nodes || []).map((n) => [n.nodeId, n]));
  const { start: from = Date.parse(run.createdAt || "") || now, end } =
      spanOf(run),
    axis = { from, to: end ?? (live ? now : from) },
    duration = axis.to - axis.from;
  const elapsed = runDuration(run, now),
    // Runs that took under a second say nothing of how long one takes.
    usual = typicalDuration(runs.filter((r) => r.id !== run.id)),
    typical = usual !== undefined && usual >= 1000 ? usual : undefined;
  const running = order.find((id) => states.get(id) === "running"),
    s = RUN_STATUS[run.status || "queued"];
  const marks = ticks(duration).map((t) => ({
    at: t / Math.max(1, duration),
    text: duration < 60_000 ? `${t / 1000} s` : clock(t),
  }));
  const branchName = (l: Lane) =>
    l.branch === "true"
      ? "When met"
      : l.branch === "false"
        ? "Otherwise"
        : `Branch ${l.id}`;

  // A lane's steps, each followed by the branches it leads to.
  const laneRows = (l: Lane, depth: number): ReactNode[] =>
    l.nodes.flatMap((id) => [
      <Row
        key={id}
        node={byId.get(id)!}
        step={steps.get(id)}
        state={states.get(id) ?? "waiting"}
        axis={axis}
        marks={marks}
        depth={depth}
        names={names}
        email={email}
        now={now}
        selected={selected === id}
        onSelect={() => onSelect(id)}
      />,
      ...lanes
        .filter((b) => b.from === id)
        .map((b) => {
          const taken = laneState(b, states) !== "not_taken";
          return (
            <div
              key={`lane-${b.id}`}
              role="group"
              aria-label={taken ? branchName(b) : `${branchName(b)}: not taken`}
              className={cx("au-wf-branch", !taken && "is-not-taken")}
            >
              <div
                className="au-wf-branch-head"
                style={{ "--au-depth": depth + 1 } as CSSProperties}
                aria-hidden
              >
                <GitBranch size={12} />
                {branchName(b)}
                {!taken && <span className="au-muted">· Not taken</span>}
              </div>
              {laneRows(b, depth + 1)}
            </div>
          );
        }),
    ]);

  return (
    <section className="au-timeline" aria-label="Timeline">
      <header className="au-timeline-head">
        <GitBranch size={15} aria-hidden className="au-muted" />
        <h2>{automation.name}</h2>
        <StatusBadge size="sm" status={s.status} label={s.label} />
        {running && (
          <span className="au-muted au-timeline-now">
            {stepTitle(byId.get(running)!, names, email, "brief")}
          </span>
        )}
        <span className="au-timeline-tools">
          <span
            className="au-timeline-clock"
            title={
              typical === undefined
                ? "How long it has run"
                : "How long it has run, and how long its runs usually take"
            }
          >
            {elapsed === undefined ? "—" : clock(elapsed)}
            {typical !== undefined && (
              <span className="au-muted"> / ~{clock(typical)}</span>
            )}
          </span>
          <CancelRun automationId={automation.id} run={run} />
        </span>
      </header>
      <div className="au-wf">
        <div className="au-wf-axis" aria-hidden>
          <span>Step</span>
          <span className="au-wf-track">
            {marks.map((m, i) => (
              <span
                key={m.at}
                className="au-wf-mark"
                style={{ left: `${m.at * 100}%` }}
                data-edge={i === 0 ? "start" : m.at > 0.97 ? "end" : undefined}
              >
                {m.text}
              </span>
            ))}
          </span>
          <span>Took</span>
        </div>
        {laneRows(lanes[0]!, 0)}
      </div>
      {SHOWS_COST && (
        <Spend
          run={run}
          // Only Founder steps spend: the others would be empty rows.
          order={order.filter(
            (id) =>
              byId.get(id)!.kind === "assistant" ||
              Number(steps.get(id)?.usdMicros || 0) > 0,
          )}
          byId={byId}
          steps={steps}
          names={names}
          email={email}
        />
      )}
    </section>
  );
}

type Axis = { from: number; to: number };
type Mark = { at: number; text: string };

/** The axis's marks as faint lines down a row's track. */
const Grid = ({ marks }: { marks: Mark[] }) =>
  marks.map((m) => (
    <span
      key={m.at}
      className="au-wf-grid"
      style={{ left: `${m.at * 100}%` }}
    />
  ));

/** One step: a button that selects it, then a Founder step's tool calls. */
function Row({
  node,
  step,
  state,
  axis,
  marks,
  depth,
  names,
  email,
  now,
  selected,
  onSelect,
}: {
  node: AutomationNode;
  step?: FoundryAutomationRunNode;
  state: StepState;
  axis: Axis;
  marks: Mark[];
  depth: number;
  names: Names;
  email: boolean;
  now: number;
  selected: boolean;
  onSelect: () => void;
}) {
  const title = stepTitle(node, names, email, "brief"),
    Icon = nodeIcon(node),
    // A step not taken or not run has no time of its own, whatever stamps it.
    span =
      step && state !== "skipped" && state !== "blocked" ? spanOf(step) : {},
    bar = barOf(span, axis),
    took =
      span.start === undefined
        ? undefined
        : (span.end ?? (state === "running" ? now : span.start)) - span.start;
  const said = [
    title,
    STEP_STATUS[state].label,
    took !== undefined && tookText(took),
  ]
    .filter(Boolean)
    .join(", ");
  return (
    <>
      <button
        type="button"
        className={cx("au-wf-row", `is-${state}`, selected && "is-selected")}
        style={{ "--au-depth": depth } as CSSProperties}
        aria-label={said}
        aria-pressed={selected}
        title={said}
        onClick={onSelect}
      >
        <span className="au-wf-name">
          <Icon size={13} aria-hidden />
          <span>{title}</span>
        </span>
        <span className="au-wf-track">
          <Grid marks={marks} />
          {bar ? (
            <span
              className="au-wf-bar"
              style={{
                left: `${bar.left * 100}%`,
                width: `${bar.width * 100}%`,
              }}
            />
          ) : (
            <span className="au-wf-state">{STEP_STATUS[state].label}</span>
          )}
        </span>
        <span className="au-wf-took">
          {took === undefined ? "—" : tookText(took)}
        </span>
      </button>
      {node.kind === "assistant" && step?.turnId && (
        <ToolRows
          turnId={step.turnId}
          axis={axis}
          marks={marks}
          depth={depth + 1}
          now={now}
        />
      )}
    </>
  );
}

/**
 * A Founder step's tool calls under it, each on the run's axis (its
 * owner's alone: only they read the turn); nothing until they're read.
 */
function ToolRows({
  turnId,
  axis,
  marks,
  depth,
  now,
}: {
  turnId: string;
  axis: Axis;
  marks: Mark[];
  depth: number;
  now: number;
}) {
  const { id: ws } = useWorkspace();
  const events = useStepEvents(ws, turnId);
  const calls = events.data
    ? toolSteps(events.data.events, !events.data.complete)
    : [];
  if (!calls.length) return null;
  return (
    <ul className="au-wf-tools" aria-label="Its tool calls">
      {calls.map((c) => {
        const end = c.end ?? (c.status === "running" ? now : c.at),
          bar = barOf({ start: c.at, end }, axis),
          took =
            c.at === undefined || end === undefined ? undefined : end - c.at;
        return (
          <li
            key={c.id}
            className={cx("au-wf-row is-tool", `is-${c.status}`)}
            style={{ "--au-depth": depth } as CSSProperties}
          >
            <span className="au-wf-name">
              <span>{c.label}</span>
            </span>
            <span className="au-wf-track">
              <Grid marks={marks} />
              {bar && (
                <span
                  className="au-wf-bar"
                  style={{
                    left: `${bar.left * 100}%`,
                    width: `${bar.width * 100}%`,
                  }}
                />
              )}
            </span>
            <span className="au-wf-took">
              {took === undefined ? "—" : tookText(took)}
            </span>
          </li>
        );
      })}
    </ul>
  );
}

/**
 * What each step spent of the run, on an install: a bar per step that spends (only Founder
 * steps do) against the run's total, with its tokens to whoever may see its
 * output.
 */
function Spend({
  run,
  order,
  byId,
  steps,
  names,
  email,
}: {
  run: FoundryAutomationRun;
  order: string[];
  byId: ReadonlyMap<string, AutomationNode>;
  steps: ReadonlyMap<string, FoundryAutomationRunNode>;
  names: Names;
  email: boolean;
}) {
  const rows = spendShares(
    order,
    new Map(order.map((id) => [id, Number(steps.get(id)?.usdMicros || 0)])),
    Number(run.usdMicros || 0),
  );
  return (
    <section className="au-spend" aria-label="Spend">
      <div className="au-spend-head">
        <h3>Spend</h3>
        <span className="au-muted">
          {runUsd(run.usdMicros) > 0
            ? `${usdText(run.usdMicros)} this run`
            : "Nothing spent: only Founder steps spend"}
        </span>
      </div>
      {rows.length > 0 && (
        <ul className="au-spend-rows">
          {rows.map((r) => {
            const Icon = nodeIcon(byId.get(r.id)!),
              tokens = stepUsage(steps.get(r.id))?.tokens;
            return (
              <li key={r.id} className={cx(r.micros === 0 && "is-none")}>
                <span className="au-spend-step">
                  <Icon size={12} aria-hidden />
                  <span className="au-spend-label">
                    <span>
                      {stepTitle(byId.get(r.id)!, names, email, "brief")}
                    </span>
                    {tokens && <small>{tokens}</small>}
                  </span>
                </span>
                <span
                  className="au-spend-bar"
                  role="meter"
                  aria-label="Share of the run’s spend"
                  aria-valuemin={0}
                  aria-valuemax={100}
                  aria-valuenow={Math.round(r.share * 100)}
                >
                  <span style={{ width: `${r.share * 100}%` }} />
                </span>
                <span className="au-spend-usd">
                  {r.micros > 0 ? usdText(String(r.micros)) : "–"}
                </span>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
