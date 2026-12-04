import {
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
} from "react";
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
  clock,
  fitSteps,
  forkCounts,
  laneState,
  runDuration,
  runLanes,
  spanOf,
  spendShares,
  stepUsage,
  ticks,
  toolSteps,
  typicalDuration,
  type Lane,
  type Placed,
  type Span,
} from "./run-view";

// The Runs tab's Timeline (?view=timeline, beside the canvas): the run open
// on a time axis, from its start to its end (now while live), each branch
// of the workflow a lane in its own colour, each step a pill where and as
// long as it ran. Steps run one after another, so lanes never overlap; a
// branch the run didn't take is a dashed lane, "Not taken", and a step that
// leads to several says how many it took. To the workflow's owner, a
// Founder step's pill splits into its tool calls. Under it, what its
// Founder steps spent of the run. A pill selects its step, as the canvas does.

/** Each lane's height, the axis's, and where a pill sits in its lane, in px. */
const LANE = 52,
  AXIS = 26,
  PILL_TOP = 20,
  PILL = 26,
  PAD = 16;
/**
 * A pill is as wide as its title (and a lane's first, its lane's label)
 * needs, from `MIN` to `MAX`; `GAP` from the one before it, and `FORK` from
 * the step its branch leaves, room for the wire bending into it.
 */
const MIN = 96,
  MAX = 240,
  GAP = 6,
  FORK = 32;
/**
 * Helix Mono's advance at the pill's and label's 11px, and what a pill
 * adds to its title (padding, border, icon and gap) and a label to its
 * text (its swatch), in px: Helix Mono sets all text, so a title's width is
 * its length.
 */
const CH = 7,
  PILL_CHROME = 36,
  LABEL_CHROME = 16;
const forkText = (f: { taken: number; total: number }) =>
  `${f.taken}/${f.total} taken`;

const laneY = (i: number) => AXIS + i * LANE + PILL_TOP + PILL / 2;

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
  const body = useRef<HTMLDivElement>(null),
    [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const el = body.current;
    if (!el) return;
    const measure = () => setWidth(Math.max(0, el.clientWidth - 2 * PAD));
    measure();
    const seen = new ResizeObserver(measure);
    seen.observe(el);
    return () => seen.disconnect();
  }, []);

  const lanes = useMemo(() => runLanes(spec, order), [spec, order]);
  const byId = new Map(spec.nodes.map((n) => [n.id, n])),
    steps = new Map((run.nodes || []).map((n) => [n.nodeId, n])),
    laneOf = new Map(
      lanes.flatMap((l) => l.nodes.map((id): [string, number] => [id, l.id])),
    );
  const { start: from = Date.parse(run.createdAt || "") || now, end } =
    spanOf(run);
  const to = end ?? (live ? now : from),
    // A branch not taken has no time of its own: it follows its fork.
    spans = new Map(
      order.map((id): [string, Span] => {
        const s = steps.get(id);
        return [id, s && states.get(id) !== "skipped" ? spanOf(s) : {}];
      }),
    );
  const forks = forkCounts(lanes, states),
    elapsed = runDuration(run, now),
    // Runs that took under a second say nothing of how long one takes.
    usual = typicalDuration(runs.filter((r) => r.id !== run.id)),
    typical = usual !== undefined && usual >= 1000 ? usual : undefined;
  const running = order.find((id) => states.get(id) === "running"),
    s = RUN_STATUS[run.status || "queued"];
  const label = (l: Lane) =>
    l.id === 0
      ? automation.name || "Workflow"
      : l.branch === "true"
        ? "When met"
        : l.branch === "false"
          ? "Otherwise"
          : `Branch ${l.id}`;
  const laneText = (l: Lane) =>
    laneState(l, states) === "not_taken" ? `${label(l)} · Not taken` : label(l);
  // Each pill as wide as its title, its fork count and, first on its lane,
  // the lane's label need.
  const widths = new Map(
    order.map((id): [string, number] => {
      const lane = lanes[laneOf.get(id) ?? 0]!,
        fork = forks.get(id),
        title =
          states.get(id) === "skipped"
            ? "Not taken"
            : stepTitle(byId.get(id)!, names, email, "brief");
      const own =
          PILL_CHROME +
          CH * title.length +
          (fork ? CH * forkText(fork).length + 14 : 0),
        head =
          lane.nodes[0] === id ? LABEL_CHROME + CH * laneText(lane).length : 0;
      return [id, Math.min(MAX, Math.max(MIN, own, head))];
    }),
  );
  // The axis narrows so steps that took no time still fit by its end.
  const { places, extent, scale } = fitSteps(
    spec,
    order,
    lanes,
    spans,
    { from, to, width },
    { min: MIN, gap: GAP, fork: FORK, widths },
  );
  const px = (t: number) => ((t - from) / Math.max(1, to - from)) * scale;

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
      <div className="au-timeline-body" ref={body}>
        <div
          className="au-timeline-track"
          style={{
            width: extent + 2 * PAD,
            height: AXIS + lanes.length * LANE + 8,
          }}
        >
          <div className="au-timeline-axis" aria-hidden>
            {width > 0 &&
              ticks(to - from).map((t) => (
                <span key={t} style={{ left: PAD + px(from + t) }}>
                  {clock(t)}
                </span>
              ))}
            {live && width > 0 && (
              <span className="is-now" style={{ left: PAD + px(now) }}>
                now
              </span>
            )}
          </div>
          {width > 0 && (
            <Curves
              lanes={lanes}
              places={places}
              laneOf={laneOf}
              states={states}
              nowX={live ? PAD + px(now) : undefined}
              // Where the run ended, when steps that took no time follow
              // past it.
              endX={!live && extent > scale + 1 ? PAD + scale : undefined}
              height={AXIS + lanes.length * LANE}
            />
          )}
          {width > 0 &&
            lanes.map((l) => {
              const state = laneState(l, states),
                first = places.get(l.nodes[0]!)!;
              return (
                <div
                  key={l.id}
                  role="group"
                  aria-label={
                    state === "not_taken" ? `${label(l)}: not taken` : label(l)
                  }
                  className={cx(
                    "au-lane",
                    state === "not_taken" && "is-not-taken",
                  )}
                  style={
                    {
                      "--au-lane": `var(--hf-chart-${(l.id % 6) + 1})`,
                      // Its row of the track, so the group has a box.
                      top: AXIS + l.id * LANE,
                      height: LANE,
                    } as CSSProperties
                  }
                >
                  <span
                    className="au-lane-label"
                    // Over its first step, which is as wide as it needs, so
                    // it never reaches back over the wire from its fork.
                    style={{
                      left: PAD + first.x,
                      maxWidth: Math.max(first.width, extent - first.x),
                    }}
                  >
                    {label(l)}
                    {state === "not_taken" && (
                      <span className="au-muted"> · Not taken</span>
                    )}
                  </span>
                  {l.nodes.map((id) => (
                    <Pill
                      key={id}
                      node={byId.get(id)!}
                      step={steps.get(id)}
                      state={states.get(id) ?? "waiting"}
                      place={places.get(id)!}
                      top={PILL_TOP}
                      fork={forks.get(id)}
                      names={names}
                      email={email}
                      now={now}
                      selected={selected === id}
                      onSelect={() => onSelect(id)}
                    />
                  ))}
                </div>
              );
            })}
        </div>
      </div>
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
        laneOf={laneOf}
        names={names}
        email={email}
      />
    </section>
  );
}

/**
 * The lanes' lines and where they branch and meet: a line through each
 * lane's pills (dashed where not taken or not reached), a curve from the
 * step a lane branched from to its first, and from its last to where it
 * meets the lane it came from; now, while the run is live, and where it
 * ended, when steps that took no time follow past it.
 */
function Curves({
  lanes,
  places,
  laneOf,
  states,
  nowX,
  endX,
  height,
}: {
  lanes: Lane[];
  places: ReadonlyMap<string, Placed>;
  laneOf: ReadonlyMap<string, number>;
  states: ReadonlyMap<string, StepState>;
  nowX?: number;
  endX?: number;
  height: number;
}) {
  const at = (id: string) => places.get(id)!,
    end = (id: string) => PAD + at(id).x + at(id).width,
    start = (id: string) => PAD + at(id).x;
  const curve = (x1: number, y1: number, x2: number, y2: number) => {
    const bend = Math.min(24, Math.max(8, (x2 - x1) / 2));
    return `M${x1},${y1} C${x1 + bend},${y1} ${x2 - bend},${y2} ${x2},${y2}`;
  };
  return (
    <svg
      className="au-timeline-lines"
      aria-hidden
      focusable="false"
      width="100%"
      height={height}
    >
      {nowX !== undefined && (
        <line
          className="au-timeline-now-line"
          x1={nowX}
          x2={nowX}
          y1={AXIS - 4}
          y2={height}
        />
      )}
      {endX !== undefined && (
        <line
          className="au-timeline-end-line"
          x1={endX}
          x2={endX}
          y1={AXIS - 4}
          y2={height}
        />
      )}
      {lanes.map((l) => {
        const y = laneY(l.id),
          first = l.nodes[0]!,
          last = l.nodes[l.nodes.length - 1]!,
          state = laneState(l, states),
          dashed = state !== "taken";
        const parentY = l.parent === undefined ? y : laneY(l.parent);
        return (
          <g
            key={l.id}
            className={cx("au-lane-line", dashed && "is-dashed")}
            style={
              {
                "--au-lane": `var(--hf-chart-${(l.id % 6) + 1})`,
              } as CSSProperties
            }
          >
            <path d={`M${start(first)},${y} H${end(last)}`} />
            {l.from && (
              <path d={curve(end(l.from), parentY, start(first), y)} />
            )}
            {l.to && (
              <path
                d={curve(
                  end(last),
                  y,
                  start(l.to),
                  laneY(laneOf.get(l.to) ?? 0),
                )}
              />
            )}
          </g>
        );
      })}
    </svg>
  );
}

/** One step on the axis: a button that selects it. */
function Pill({
  node,
  step,
  state,
  place,
  top,
  fork,
  names,
  email,
  now,
  selected,
  onSelect,
}: {
  node: AutomationNode;
  step?: FoundryAutomationRunNode;
  state: StepState;
  place: Placed;
  top: number;
  fork?: { taken: number; total: number };
  names: Names;
  email: boolean;
  now: number;
  selected: boolean;
  onSelect: () => void;
}) {
  const title = stepTitle(node, names, email, "brief"),
    Icon = nodeIcon(node),
    { start, end } = step ? spanOf(step) : {},
    took =
      start === undefined || state === "skipped"
        ? undefined
        : (end ?? (state === "running" ? now : start)) - start;
  const said = [
    title,
    STEP_STATUS[state].label,
    took !== undefined && clock(took),
    fork && `${fork.taken} of ${fork.total} branches taken`,
  ]
    .filter(Boolean)
    .join(", ");
  return (
    <button
      type="button"
      className={cx("au-pill", `is-${state}`, selected && "is-selected")}
      style={{ left: PAD + place.x, top, width: place.width }}
      aria-label={said}
      aria-pressed={selected}
      title={said}
      onClick={onSelect}
    >
      {node.kind === "assistant" && step?.turnId && place.width >= 120 ? (
        <ToolPills turnId={step.turnId} title={title} now={now} />
      ) : (
        <>
          <Icon size={12} aria-hidden />
          <span className="au-pill-text">
            {state === "skipped" ? "Not taken" : title}
          </span>
        </>
      )}
      {fork && (
        <span className="au-fork" aria-hidden>
          {forkText(fork)}
        </span>
      )}
    </button>
  );
}

/**
 * A Founder step's tool calls inside its pill, each as wide as it took
 * (its owner's alone: only they read the turn); its title until they're read.
 */
function ToolPills({
  turnId,
  title,
  now,
}: {
  turnId: string;
  title: string;
  now: number;
}) {
  const { id: ws } = useWorkspace();
  const events = useStepEvents(ws, turnId);
  const calls = events.data
    ? toolSteps(events.data.events, !events.data.complete)
    : [];
  if (!calls.length) return <span className="au-pill-text">{title}</span>;
  return (
    <span className="au-pill-tools">
      {calls.map((c) => (
        <span
          key={c.id}
          className={cx("au-pill-tool", `is-${c.status}`)}
          style={{
            flexGrow: Math.max(
              1,
              ((c.end ?? (c.status === "running" ? now : (c.at ?? 0))) -
                (c.at ?? 0)) /
                1000,
            ),
          }}
        >
          {c.label}
        </span>
      ))}
    </span>
  );
}

/**
 * What each step spent of the run: a bar per step that spends (only Founder
 * steps do) against the run's total, with its tokens to whoever may see its
 * output.
 */
function Spend({
  run,
  order,
  byId,
  steps,
  laneOf,
  names,
  email,
}: {
  run: FoundryAutomationRun;
  order: string[];
  byId: ReadonlyMap<string, AutomationNode>;
  steps: ReadonlyMap<string, FoundryAutomationRunNode>;
  laneOf: ReadonlyMap<string, number>;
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
              <li
                key={r.id}
                className={cx(r.micros === 0 && "is-none")}
                style={
                  {
                    "--au-lane": `var(--hf-chart-${((laneOf.get(r.id) ?? 0) % 6) + 1})`,
                  } as CSSProperties
                }
              >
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
