import "@xyflow/react/dist/base.css";
import "./automations.css";
import {
  createContext,
  memo,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
} from "react";
import { useQuery } from "@tanstack/react-query";
import {
  Background,
  BackgroundVariant,
  ConnectionMode,
  EdgeLabelRenderer,
  Handle,
  MarkerType,
  Position,
  ReactFlow,
  ReactFlowProvider,
  SelectionMode,
  SmoothStepEdge,
  applyNodeChanges,
  getSmoothStepPath,
  useReactFlow,
  useStoreApi,
  useViewport,
  type Edge,
  type EdgeProps,
  type Node,
  type NodeChange,
  type NodePositionChange,
  type NodeProps,
} from "@xyflow/react";
import {
  AlignVerticalDistributeCenter,
  ChevronDown,
  CircleAlert,
  Hand,
  Maximize,
  MousePointer2,
  Plus,
  Redo2,
  Scissors,
  Undo2,
} from "lucide-react";
import { SHOWS_COST } from "../../../shared/deployment";
import type {
  AutomationNode,
  AutomationSpec,
  AutomationTrigger,
  FoundryAutomationRun,
  FoundryAutomationRunNode,
} from "../../../shared/wfe";
import {
  DropdownMenu,
  MenuItem,
  MenuSeparator,
  StatusBadge,
  cx,
  plural,
  useNow,
  formatKeys,
  isMac,
  useToasts,
} from "../../kit";
import { useCurrentTheme } from "../../shell/theme";
import { singleKeysOn } from "../../shell/single-keys";
import { useWorkspace } from "../../ui";
import { aiQuery, founderChoices } from "../workspace/ai-api";
import {
  KIND_HEADS,
  KIND_LABELS,
  LIMITS,
  cannotConnect,
  connect,
  disconnect,
  edgeSides,
  incomplete,
  removeSelection,
  runUsd,
  triggerText,
  usdText,
  type Box,
  type Kind,
  type Names,
  type Place,
  type Places,
  type Side,
  type StepState,
} from "./model";
import {
  KIND_ICONS,
  STEP_STATUS,
  TargetMark,
  nodeIcon,
  stepTitle,
} from "./parts";
import type { useNames } from "./queries";
import {
  SNAP,
  lineUp,
  lockAxis,
  snapMove,
  type Axis,
  type Held,
  type Lineup,
  type Other,
} from "./snap";
import {
  UNNAMED_TARGET,
  USE_TEXT,
  clock,
  nodeTargets,
  spanOf,
  stepUsage,
  type TargetKind,
} from "./run-view";

// An automation's graph on a canvas (React Flow, @xyflow/react), lazy-loaded
// so the rest of the app never carries it: its steps as cards, top to
// bottom, joined by their edges (a condition's labelled When met and
// Otherwise). It fills the automation's page under its bar. Editable, its
// person drags steps (onMove: where they are drawn, which saves on its own),
// joins them from a handle on any side of a step to any side of another,
// and selects one to change it in the inspector; read only (a
// run's colours, a member's view, a phone) it pans, zooms and selects. A
// An edge leaves and arrives by the sides its steps face (model.ts
// edgeSides), so steps side by side join straight across. A
// toolbar floats at its foot: the zoom, fit, pan or select, and, editable,
// Add step (A) and Tidy. Its colours are the kit's tokens
// (automations.css). Editable, a click picks a join, which its Cut (or
// Delete) cuts. The
// outline (outline.tsx) is the same graph from menus: on a phone the place
// to edit it, and on a wider screen a list a keyboard opens from the bar.

type StepData = {
  node: AutomationNode;
  // Its kind as the card's name ("Sync", "Founder", "When"), and what it
  // acts on or how, muted under it (a Founder step's is its model).
  head: string;
  sub?: string;
  text: string;
  // What it works on, as logos before its text.
  targets: { key: string; kind: TargetKind; connectorKind?: string }[];
  problem?: string;
  state?: StepState;
  // How it went in the run shown, once it started.
  step?: FoundryAutomationRunNode;
};
type StepNode = Node<StepData, "step">;

/** The sides of each step an edge leaves from, where its handles show. */
const OutSides = createContext<ReadonlyMap<string, ReadonlySet<Side>>>(
  new Map(),
);

const TRIGGER_SUBS: Record<AutomationTrigger["kind"], string> = {
  schedule: "On a schedule",
  sync_finished: "After a sync",
  load_ready: "A load is ready",
  document_arrived: "Documents arrive",
  generation_finished: "After a draft",
  reviews_waiting: "Reviews wait",
  manual: "By hand",
};

/** A step's card: its name, what it acts on, its text, how it went. */
const StepCard = memo(function StepCard({
  id,
  data,
  selected,
}: NodeProps<StepNode>) {
  const { node, head, sub, text, targets, problem, state, step } = data,
    Icon = nodeIcon(node),
    out = useContext(OutSides).get(id);
  return (
    <div
      className={cx(
        "au-node",
        `au-node--${node.kind}`,
        state && `au-node--${state}`,
        // In a run its text keeps to a line, over its cost and time.
        state && "is-run",
        selected && "is-selected",
      )}
    >
      {/* A handle on each side, each where joins leave and arrive (the
          flow's loose connection mode): an edge picks its sides. Those an
          edge leaves from show as rings. */}
      {SIDES.map((side) => (
        <Handle
          key={side}
          id={side}
          type="source"
          position={SIDE_POSITIONS[side]}
          className={cx(out?.has(side) && "is-out")}
        />
      ))}
      <div className="au-node-head">
        <span className="au-node-icon" aria-hidden>
          <Icon size={15} />
        </span>
        <span className="au-node-names">
          <span className="au-node-name">{head}</span>
          <span className="au-node-sub">
            {node.kind === "assistant"
              ? stepUsage(step)?.model || <FounderModel />
              : sub}
          </span>
        </span>
        {state && (
          <StatusBadge
            size="sm"
            status={STEP_STATUS[state].status}
            label={STEP_STATUS[state].label}
          />
        )}
      </div>
      <div className="au-node-body">
        {targets.length > 0 && (
          <span className="au-node-logos" aria-hidden>
            {targets.slice(0, 3).map((t) => (
              <TargetMark
                key={t.key}
                kind={t.kind}
                connectorKind={t.connectorKind}
                size={14}
              />
            ))}
          </span>
        )}
        <p className="au-node-text">{text}</p>
      </div>
      {problem && (
        <p className="au-node-problem">
          <CircleAlert size={12} aria-hidden />
          {problem}
        </p>
      )}
      {/* What starts it takes no time and spends nothing. */}
      {step &&
        state &&
        node.kind !== "trigger" &&
        state !== "skipped" &&
        state !== "blocked" && <StepFoot step={step} state={state} />}
    </div>
  );
});

/**
 * The model Founder steps run on: the workspace's, from its AI setting,
 * where a run shown doesn't say the one its step ran.
 */
function FounderModel() {
  const { id: ws } = useWorkspace();
  const ai = useQuery({ ...aiQuery(ws), retry: false });
  const choices = ai.data && founderChoices({ runtime: "api", ai: ai.data });
  return choices?.default || "The workspace’s model";
}

/**
 * A step's cost (an install's) and how long it took, or has taken while it runs, and a
 * Founder step's tool calls, to whoever may see its output.
 */
function StepFoot({
  step,
  state,
}: {
  step: FoundryAutomationRunNode;
  state: StepState;
}) {
  const live = state === "running",
    now = useNow(live ? 1000 : 60_000),
    { start, end } = spanOf(step),
    took =
      start === undefined
        ? undefined
        : Math.max(0, (end ?? (live ? now : start)) - start),
    usd = SHOWS_COST && runUsd(step.usdMicros) > 0,
    usage = stepUsage(step);
  if (!usd && took === undefined && !usage) return null;
  return (
    <p className="au-node-foot">
      <span>
        {usd && <strong>{usdText(step.usdMicros)}</strong>}
        {took !== undefined && <span>{clock(took)}</span>}
      </span>
      {usage && <span>{plural(usage.calls, "tool call")}</span>}
    </p>
  );
}

/** A step's name, what it acts on or how, and its text, as its card says them. */
function cardWords(
  n: AutomationNode,
  names: Names,
  email: boolean,
): Pick<StepData, "head" | "sub" | "text"> {
  const target = nodeTargets(n)[0],
    targetName =
      target && (names[target.kind](target.id) || UNNAMED_TARGET[target.kind]);
  switch (n.kind) {
    case "trigger":
      return {
        head: KIND_HEADS.trigger,
        sub: TRIGGER_SUBS[n.config.kind],
        text: cap(triggerText(n.config, names)),
      };
    case "action":
      return {
        head: USE_TEXT[n.config.operation],
        sub: targetName,
        text: stepTitle(n, names, email),
      };
    case "condition":
      return {
        head: KIND_HEADS.condition,
        sub:
          n.config.check === "answer"
            ? "Checks the answer before it"
            : "Checks a count",
        text: stepTitle(n, names, email),
      };
    case "notify":
      return {
        head: email ? KIND_HEADS.notify : "Note",
        sub: email ? "To you" : "In the run",
        text: stepTitle(n, names, email),
      };
    case "assistant":
      return { head: KIND_HEADS.assistant, text: stepTitle(n, names, email) };
  }
}
const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

const NODE_TYPES = { step: StepCard };
const IS_MAC = isMac();
/** A finger, which needs more room before a press is a drag. */
const COARSE =
  typeof matchMedia !== "undefined" && matchMedia("(pointer: coarse)").matches;
/** Undo's and redo's keys, as this computer names them. */
const HISTORY_KEYS = {
  undo: formatKeys("mod+Z"),
  redo: formatKeys("shift+mod+Z"),
};

/**
 * Cuts the join from one step to another, and the one join picked alone
 * (whose Cut shows); unset while the canvas only shows.
 */
const CutJoin = createContext<
  { cut: (from: string, to: string) => void; lone?: string } | undefined
>(undefined);

/**
 * A join between two steps, as React Flow draws a rounded elbow; picked
 * (a click), it shows Cut at its middle, below a branch's label.
 */
const JoinEdge = memo(function JoinEdge(props: EdgeProps) {
  const joins = useContext(CutJoin);
  const [, x, y] = getSmoothStepPath({
    sourceX: props.sourceX,
    sourceY: props.sourceY,
    sourcePosition: props.sourcePosition,
    targetX: props.targetX,
    targetY: props.targetY,
    targetPosition: props.targetPosition,
    borderRadius: 12,
    offset: 16,
  });
  return (
    <>
      <SmoothStepEdge {...props} />
      {/* Only for a join picked alone: a box or ⌘/Ctrl-clicks pick many. */}
      {props.selected && joins?.lone === props.id && (
        <EdgeLabelRenderer>
          <button
            type="button"
            className="hf-btn hf-btn--secondary hf-btn--sm au-cut nodrag nopan"
            style={{
              transform: `translate(-50%, -50%) translate(${x}px, ${y + (props.label ? 26 : 0)}px)`,
            }}
            // Not on to the edge's own click, which would pick it again.
            onClick={(e) => {
              e.stopPropagation();
              joins.cut(props.source, props.target);
            }}
          >
            <Scissors size={13} aria-hidden />
            Cut
          </button>
        </EdgeLabelRenderer>
      )}
    </>
  );
});
const EDGE_TYPES = { join: JoinEdge };

const SIDES: readonly Side[] = ["top", "right", "bottom", "left"];
const SIDE_POSITIONS: Record<Side, Position> = {
  top: Position.Top,
  right: Position.Right,
  bottom: Position.Bottom,
  left: Position.Left,
};
// A card's size until the canvas has measured it (automations.css .au-node).
const CARD = { width: 248, height: 84 };

const ADDABLE: Exclude<Kind, "trigger">[] = [
  "assistant",
  "action",
  "condition",
  "notify",
];
const ZOOMS = [0.5, 0.75, 1, 1.5];
const FIT = { padding: 0.2, maxZoom: 1 };

export type CanvasProps = {
  spec: AutomationSpec;
  // The workspace's lists: what its steps' targets are called, and each
  // connection's kind, for its logo.
  lists: ReturnType<typeof useNames>;
  email: boolean;
  // Each step's state in a run, to colour them, and the run, for each
  // step's cost and time.
  states?: ReadonlyMap<string, StepState>;
  run?: FoundryAutomationRun;
  // The steps selected, and what selects others: a click on one, a box on
  // the pane (Shift adds, ⌘/Ctrl flips), ⌘/Ctrl-click to add or take one
  // away, ⌘/Ctrl+A, Escape to clear.
  selected?: ReadonlySet<string>;
  onSelect?: (ids: ReadonlySet<string>) => void;
  // Set, the person edits the graph: every change to its steps comes back as
  // a new spec. A join the graph can't take (model.ts cannotConnect) isn't
  // offered.
  onChange?: (spec: AutomationSpec) => void;
  // Set with onChange: steps dragged (snapped) or nudged with the arrow keys
  // to new places (every step it moved), apart from changes to the steps.
  onMove?: (places: Places, how: "drag" | "nudge") => void;
  // Set with onChange: Add step's kinds, after the selected step.
  onAdd?: (kind: Exclude<Kind, "trigger">) => void;
  // Set with onChange: the steps laid out anew (model.ts tidy).
  onTidy?: () => void;
  // Set with onChange: undo and redo, each unset while there is none.
  history?: { undo?: () => void; redo?: () => void };
  label: string;
};

/** The toolbar at the canvas's foot: zoom, fit, pan or select, add, tidy, undo and redo. */
function Toolbar({
  mode,
  onMode,
  onAdd,
  onTidy,
  history,
  full,
}: {
  mode: "select" | "pan";
  // Unset read only: nothing there selects more than one step.
  onMode?: (mode: "select" | "pan") => void;
  onAdd?: CanvasProps["onAdd"];
  onTidy?: CanvasProps["onTidy"];
  history?: CanvasProps["history"];
  // The graph holds as many steps as it may.
  full: boolean;
}) {
  const flow = useReactFlow(),
    { zoom } = useViewport(),
    add = useRef<HTMLDivElement>(null);
  // A, outside a field, opens Add step.
  useEffect(() => {
    if (!onAdd) return;
    const key = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      if (
        e.key.toLowerCase() !== "a" ||
        !singleKeysOn() ||
        e.isComposing ||
        e.metaKey ||
        e.ctrlKey ||
        e.altKey ||
        t?.closest("input, textarea, select, [contenteditable], [role=menu]") ||
        document.querySelector("dialog[open]")
      )
        return;
      e.preventDefault();
      add.current?.querySelector<HTMLButtonElement>("button")?.click();
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [onAdd]);
  return (
    <div className="au-toolbar" role="toolbar" aria-label="Canvas">
      <DropdownMenu
        label={`Zoom: ${Math.round(zoom * 100)}%`}
        side="top"
        triggerClassName="hf-btn hf-btn--ghost hf-btn--sm au-zoom"
        trigger={
          <>
            {Math.round(zoom * 100)}%
            <ChevronDown size={13} aria-hidden />
          </>
        }
      >
        <MenuItem onSelect={() => void flow.zoomIn({ duration: 150 })}>
          Zoom in
        </MenuItem>
        <MenuItem onSelect={() => void flow.zoomOut({ duration: 150 })}>
          Zoom out
        </MenuItem>
        <MenuSeparator />
        {ZOOMS.map((z) => (
          <MenuItem
            key={z}
            checked={Math.abs(zoom - z) < 0.01}
            onSelect={() => void flow.zoomTo(z, { duration: 150 })}
          >
            {z * 100}%
          </MenuItem>
        ))}
        <MenuSeparator />
        <MenuItem onSelect={() => void flow.fitView({ ...FIT, duration: 150 })}>
          Fit the steps in view
        </MenuItem>
      </DropdownMenu>
      <button
        type="button"
        className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
        aria-label="Fit the steps in view"
        title="Fit the steps in view"
        onClick={() => void flow.fitView({ ...FIT, duration: 150 })}
      >
        <Maximize size={15} aria-hidden />
      </button>
      {onMode && (
        <>
          <span className="au-toolbar-sep" aria-hidden />
          <button
            type="button"
            className={cx(
              "hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon",
              mode === "select" && "is-active",
            )}
            aria-label="Select: drag to select steps"
            title="Select: drag to select steps"
            aria-pressed={mode === "select"}
            onClick={() => onMode("select")}
          >
            <MousePointer2 size={15} aria-hidden />
          </button>
          <button
            type="button"
            className={cx(
              "hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon",
              mode === "pan" && "is-active",
            )}
            aria-label="Pan: drag to move the canvas"
            title="Pan: drag to move the canvas"
            aria-pressed={mode === "pan"}
            onClick={() => onMode("pan")}
          >
            <Hand size={15} aria-hidden />
          </button>
        </>
      )}
      {onAdd && (
        <>
          <span className="au-toolbar-sep" aria-hidden />
          <div ref={add}>
            <DropdownMenu
              label="Add step"
              side="top"
              triggerClassName="hf-btn hf-btn--ghost hf-btn--sm au-add-step"
              trigger={
                <>
                  <Plus size={15} aria-hidden />
                  Add step
                  <kbd className="au-kbd" aria-hidden>
                    A
                  </kbd>
                </>
              }
            >
              {ADDABLE.map((kind) => (
                <MenuItem
                  key={kind}
                  icon={KIND_ICONS[kind]}
                  disabled={full}
                  onSelect={() => onAdd(kind)}
                >
                  {KIND_LABELS[kind]}
                </MenuItem>
              ))}
            </DropdownMenu>
          </div>
        </>
      )}
      {onTidy && (
        <button
          type="button"
          className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
          aria-label="Tidy the layout"
          title="Tidy the layout"
          onClick={() => {
            onTidy();
            // Once the canvas has the new places.
            requestAnimationFrame(() =>
              requestAnimationFrame(
                () => void flow.fitView({ ...FIT, duration: 200 }),
              ),
            );
          }}
        >
          <AlignVerticalDistributeCenter size={15} aria-hidden />
        </button>
      )}
      {history && (
        <>
          <span className="au-toolbar-sep" aria-hidden />
          <button
            type="button"
            className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
            aria-label="Undo"
            aria-keyshortcuts="Meta+Z Control+Z"
            title={`Undo (${HISTORY_KEYS.undo})`}
            disabled={!history.undo}
            onClick={history.undo}
          >
            <Undo2 size={15} aria-hidden />
          </button>
          <button
            type="button"
            className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
            aria-label="Redo"
            aria-keyshortcuts="Meta+Shift+Z Control+Shift+Z Control+Y"
            title={`Redo (${HISTORY_KEYS.redo})`}
            disabled={!history.redo}
            onClick={history.redo}
          >
            <Redo2 size={15} aria-hidden />
          </button>
        </>
      )}
    </div>
  );
}

/** Nothing selected. */
const NONE: ReadonlySet<string> = new Set();
const ARROWS: Record<string, [number, number]> = {
  ArrowUp: [0, -1],
  ArrowDown: [0, 1],
  ArrowLeft: [-1, 0],
  ArrowRight: [1, 0],
};
/** A field, a menu or a tree keeps its own keys. */
const OWN_KEYS =
  "input, textarea, select, [contenteditable], [role=menu], [role=listbox]";
// The product's words for React Flow's descriptions: steps and joins
// (it reads the keyboardDisabled one while keys work). What starts an
// agent can't be removed, so its own description (TRIGGER_KEYS) leaves
// Delete out.
const TRIGGER_KEYS =
  "Press Enter or Space to select a step, then the arrow keys to move it.";
const STEP_KEYS = `${TRIGGER_KEYS} Delete removes it.`;
const ARIA_LABELS = {
  "node.a11yDescription.default": STEP_KEYS,
  "node.a11yDescription.keyboardDisabled": STEP_KEYS,
  "edge.a11yDescription.default":
    "Press Enter or Space to select a join. Delete cuts it.",
};
const READ_ONLY_LABELS = {
  "node.a11yDescription.default": "Press Enter or Space to select a step.",
  "node.a11yDescription.keyboardDisabled":
    "Press Enter or Space to select a step.",
  "edge.a11yDescription.default": "A join from one step to the next.",
};
/** How long a nudge shows what it now lines up with, in ms. */
const NUDGE_GUIDES_MS = 700;
/**
 * How long the selection, or a run of arrow-key nudges, settles before it
 * is said, in ms: once, never per step.
 */
const SAY_SETTLED_MS = 400;

// A drag of steps: their places when it began and their box, the
// neighbours in view they may snap to, what the pointer last put them at
// and where they landed, the snaps held, and whether Escape put them back.
type Gesture = {
  start: ReadonlyMap<string, Place>;
  box: Box;
  others: Other[];
  raw?: Map<string, Place>;
  placed?: ReadonlyMap<string, Place>;
  lineup?: Lineup;
  held: Held;
  touch: boolean;
  cancelled: boolean;
};
// A box drawn on the pane: what was selected and picked when it began, so
// each frame decides every step again (Shift adds to it, ⌘/Ctrl flips it).
type Boxing = {
  base: ReadonlySet<string>;
  picked: ReadonlySet<string>;
  now?: ReadonlySet<string>;
};

const modKey = (e: { metaKey: boolean; ctrlKey: boolean }) =>
  IS_MAC ? e.metaKey : e.ctrlKey;

function Canvas({
  spec,
  lists,
  email,
  states,
  run,
  selected = NONE,
  onSelect,
  onChange,
  onMove,
  onAdd,
  onTidy,
  history,
  label,
}: CanvasProps) {
  const theme = useCurrentTheme();
  const editable = !!onChange;
  const store = useStoreApi<StepNode, Edge>();
  const { announce } = useToasts();
  const root = useRef<HTMLDivElement>(null);
  // The keys held, read live so a drag or a box answers them without a
  // move.
  const held = useRef({ shift: false, mod: false, alt: false }).current;
  const [mode, setMode] = useState<"select" | "pan">(
    editable ? "select" : "pan",
  );
  // The joins picked (a click on one, ⌘/Ctrl-click adds or takes one away),
  // which Delete or Backspace cuts; React Flow tells their picking as
  // changes.
  const [picked, setPicked] = useState<ReadonlySet<string>>(NONE);
  const { names } = lists;
  const triggerKeys = `${useId()}-trigger-keys`;
  const derived = useMemo<StepNode[]>(
    () =>
      spec.nodes.map((n) => {
        const step = states && run?.nodes?.find((s) => s.nodeId === n.id);
        return {
          id: n.id,
          type: "step",
          position: n.position,
          selected: selected.has(n.id),
          deletable: editable && n.kind !== "trigger",
          ariaLabel: `${KIND_HEADS[n.kind]}: ${stepTitle(n, names, email, "brief")}`,
          // A step, not React Flow's "node" (spread over its own).
          domAttributes: {
            "aria-roledescription": "step",
            ...(editable &&
              n.kind === "trigger" && { "aria-describedby": triggerKeys }),
          },
          data: {
            node: n,
            ...cardWords(n, names, email),
            targets: nodeTargets(n).map((t) => ({
              key: `${t.kind}:${t.id}`,
              kind: t.kind,
              ...(t.kind === "connector" && {
                connectorKind: lists.connectors.find((c) => c.id === t.id)
                  ?.kind,
              }),
            })),
            ...(editable && { problem: incomplete(n) }),
            ...(states && { state: states.get(n.id) }),
            ...(step && { step }),
          },
        };
      }),
    [spec, lists, names, email, states, run, selected, editable, triggerKeys],
  );
  // Dragging moves the canvas's own copy, snapped (snap.ts); the spec takes
  // the place it ends at. A spec that comes in mid-drag (a save of an
  // earlier move landing) waits for its end, so the step under the pointer
  // never jumps back; so does one mid-box.
  const [nodes, setNodes] = useState<StepNode[]>(derived);
  const drag = useRef<Gesture>(undefined),
    boxing = useRef<Boxing>(undefined),
    // Set for the turn of a Shift or ⌘/Ctrl click on the pane, whose
    // clearing React Flow does after: what is selected stays.
    keepPicks = useRef(false);
  useEffect(() => {
    if (!drag.current && !boxing.current) setNodes(derived);
  }, [derived]);
  // What a drag, or a nudge for a moment, lines up with.
  const [lineup, setLineup] = useState<Lineup>();
  const nudgeShown = useRef<ReturnType<typeof setTimeout>>(undefined),
    nudgeSaid = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(
    () => () => {
      clearTimeout(nudgeShown.current);
      clearTimeout(nudgeSaid.current);
    },
    [],
  );
  // Each edge by the sides its steps face, where the canvas has them now (a
  // drag redraws them as it goes).
  const boxes = useMemo(
    () =>
      new Map<string, Box>(
        nodes.map((n) => [
          n.id,
          {
            ...n.position,
            width: n.measured?.width ?? CARD.width,
            height: n.measured?.height ?? CARD.height,
          },
        ]),
      ),
    [nodes],
  );
  /** A step's name, as its card's brief line says it. */
  const nameOf = (id: string) => {
    const n = spec.nodes.find((x) => x.id === id);
    return n ? stepTitle(n, names, email, "brief") : "a step";
  };
  // Rounded elbows in a quiet stroke; the selected step's, and the way a
  // run took, in the accent.
  const one = selected.size === 1 ? [...selected][0] : undefined;
  const edges = useMemo<Edge[]>(
    () =>
      spec.edges
        .map((e) => ({
          e,
          taken:
            states?.get(e.from) === "succeeded" &&
            states?.get(e.to) !== "waiting" &&
            states?.get(e.to) !== "skipped",
          near: !!one && (e.from === one || e.to === one),
        }))
        // The accent ones drawn last, so where a condition's two branches
        // share their first stretch, the way taken shows over the other.
        .sort((a, b) => +(a.taken || a.near) - +(b.taken || b.near))
        .map(({ e, taken, near }) => {
          const from = boxes.get(e.from),
            to = boxes.get(e.to),
            sides = from && to ? edgeSides(from, to) : undefined;
          return {
            id: `${e.from}->${e.to}`,
            source: e.from,
            target: e.to,
            ...(sides && {
              sourceHandle: sides.source,
              targetHandle: sides.target,
            }),
            type: "join",
            // A join between named steps, not React Flow's "edge" by ids.
            ariaLabel: `Join from ${nameOf(e.from)} to ${nameOf(e.to)}`,
            domAttributes: { "aria-roledescription": "join" },
            pathOptions: { borderRadius: 12, offset: 16 },
            deletable: editable,
            selectable: editable,
            selected: picked.has(`${e.from}->${e.to}`),
            markerEnd: {
              type: MarkerType.ArrowClosed,
              width: 14,
              height: 14,
              color:
                taken || near ? "var(--hf-accent)" : "var(--hf-border-strong)",
            },
            className: cx(
              "au-edge",
              e.branch && `au-edge--${e.branch}`,
              taken && "is-taken",
              near && "is-near",
            ),
            ...(e.branch && {
              label: e.branch === "true" ? "When met" : "Otherwise",
              labelBgPadding: [6, 3] as [number, number],
              labelBgBorderRadius: 4,
            }),
          };
        }),
    // nameOf reads spec, names and email.
    [spec, names, email, states, editable, boxes, one, picked],
  );
  const outSides = useMemo(
    () =>
      edges.reduce(
        (out, e) =>
          e.sourceHandle
            ? out.set(
                e.source,
                new Set([...(out.get(e.source) ?? []), e.sourceHandle as Side]),
              )
            : out,
        new Map<string, Set<Side>>(),
      ),
    [edges],
  );

  // A drag ends: where its steps landed saved and said, or, put back with
  // Escape (or given up by React Flow: a second finger), the steps as they
  // were.
  const endDrag = () => {
    const g = drag.current;
    drag.current = undefined;
    setLineup(undefined);
    if (!g) return;
    const placed = !g.cancelled && g.placed;
    const moved =
      placed &&
      [...placed].some(([id, p]) => {
        const s = g.start.get(id)!;
        return s.x !== p.x || s.y !== p.y;
      });
    if (placed && moved && onMove) {
      onMove(Object.fromEntries(placed), "drag");
      announce(landedText(placed, g.lineup));
    } else setNodes(derived);
  };
  const endDragNow = useRef(endDrag);
  endDragNow.current = endDrag;

  /** Where steps landed, in words: one sentence for a drop or a nudge. */
  const landedText = (placed: ReadonlyMap<string, Place>, l?: Lineup) => {
    const [id, at] = [...placed][0]!,
      with_ = (l?.aligned ?? []).filter((x) => !placed.has(x)).map(nameOf);
    return [
      placed.size === 1
        ? `Moved ${nameOf(id)} to ${at.x}, ${at.y}.`
        : `Moved ${plural(placed.size, "step")}.`,
      with_.length && `In line with ${with_.slice(0, 3).join(", ")}.`,
      l?.gaps.length && "Evenly spaced.",
    ]
      .filter(Boolean)
      .join(" ");
  };
  /** The neighbours of `ids` in view, in canvas units: what they may snap to. */
  const neighbours = (ids: ReadonlySet<string>) => {
    const { width, height, transform } = store.getState(),
      [tx, ty, z] = transform,
      view = { x: -tx / z, y: -ty / z, width: width / z, height: height / z };
    return [...boxes]
      .filter(
        ([id, b]) =>
          !ids.has(id) &&
          b.x < view.x + view.width &&
          view.x < b.x + b.width &&
          b.y < view.y + view.height &&
          view.y < b.y + b.height,
      )
      .map(([id, b]) => ({ id, ...b }));
  };
  // Where a drag puts its steps now: their box from where the pointer put
  // the first, locked to an axis with Shift, snapped unless ⌘/Ctrl is held.
  const place = (g: Gesture) => {
    const [id, from] = [...g.start][0]!,
      raw = g.raw?.get(id) ?? from,
      zoom = store.getState().transform[2];
    let dx = raw.x - from.x,
      dy = raw.y - from.y;
    const lock = held.shift ? lockAxis(dx, dy, zoom) : undefined;
    if (lock === "x") dx = 0;
    if (lock === "y") dy = 0;
    const to = snapMove(
      { ...g.box, x: g.box.x + dx, y: g.box.y + dy },
      g.others,
      { zoom, touch: g.touch, free: held.mod, lock },
      g.held,
    );
    g.held = to.held;
    const ox = to.x - g.box.x,
      oy = to.y - g.box.y;
    g.placed = new Map(
      [...g.start].map(([id, p]) => [id, { x: p.x + ox, y: p.y + oy }]),
    );
    g.lineup = held.mod
      ? undefined
      : lineUp({ ...g.box, x: to.x, y: to.y }, g.others);
    setLineup(g.lineup);
    return g.placed;
  };
  const moveTo = (placed: ReadonlyMap<string, Place>) =>
    setNodes((ns) =>
      ns.map((n) => {
        const p = placed.get(n.id);
        return p ? { ...n, position: p } : n;
      }),
    );
  // What a box covers now, decided again from where it began: every step
  // it touches (all of it, with Alt), added to (Shift) or flipping (⌘/Ctrl)
  // what was selected before it.
  const boxFrame = () => {
    const b = boxing.current,
      { userSelectionRect: r, transform, nodeLookup } = store.getState();
    if (!b || !r) return;
    const [tx, ty, z] = transform,
      area = {
        x: (r.x - tx) / z,
        y: (r.y - ty) / z,
        width: r.width / z,
        height: r.height / z,
      };
    const hits = new Set(
      [...boxes]
        .filter(([, s]) =>
          held.alt
            ? s.x >= area.x &&
              s.y >= area.y &&
              s.x + s.width <= area.x + area.width &&
              s.y + s.height <= area.y + area.height
            : s.x < area.x + area.width &&
              area.x < s.x + s.width &&
              s.y < area.y + area.height &&
              area.y < s.y + s.height,
        )
        .map(([id]) => id),
    );
    const now = new Set(
      [...boxes.keys()].filter((id) =>
        held.shift
          ? b.base.has(id) || hits.has(id)
          : held.mod
            ? b.base.has(id) !== hits.has(id)
            : hits.has(id),
      ),
    );
    // React Flow marks what the box covers on its own copy; the steps are
    // given again wherever that differs from what is selected.
    setNodes((ns) =>
      ns.map((n) => {
        const want = now.has(n.id);
        return n.selected === want && nodeLookup.get(n.id)?.selected === want
          ? n
          : { ...n, selected: want };
      }),
    );
    setPicked(held.shift || held.mod ? b.picked : NONE);
    b.now = now;
  };
  const boxFrameNow = useRef(boxFrame);
  boxFrameNow.current = boxFrame;
  useEffect(
    () =>
      store.subscribe((s, was) => {
        if (s.userSelectionRect !== was.userSelectionRect)
          boxFrameNow.current();
      }),
    [store],
  );
  // The steps selected now, told to the page once a gesture settles; kept
  // until the page has them, so changes that come before go on from them.
  const told = useRef(selected);
  useEffect(() => {
    told.current = selected;
  }, [selected]);
  const report = (ids: Iterable<string>) => {
    told.current = new Set(ids);
    onSelect?.(told.current);
  };

  const onNodesChange = (changes: NodeChange<StepNode>[]) => {
    const g = drag.current;
    let out = changes;
    if (g) {
      // A drag: where the pointer puts each step, snapped; nothing once
      // Escape put them back.
      const raw = changes.filter(
        (c): c is NodePositionChange =>
          c.type === "position" && !!c.position && g.start.has(c.id),
      );
      if (raw.length && g.cancelled)
        out = changes.filter((c) => c.type !== "position");
      else if (raw.length) {
        g.raw = new Map([
          ...(g.raw ?? []),
          ...raw.map((c) => [c.id, c.position!] as const),
        ]);
        const placed = place(g);
        out = changes.map((c) =>
          c.type === "position" && placed.has(c.id)
            ? { ...c, position: placed.get(c.id) }
            : c,
        );
      }
    } else
      // Outside a drag a move is none of the person's: React Flow putting
      // back an earlier drag's places as it gives up on a press (a second
      // finger). Only a drag's end and a nudge save, so it is dropped.
      out = changes.filter((c) => c.type !== "position");
    const picks = out.filter((c) => c.type === "select");
    if (boxing.current || keepPicks.current)
      out = out.filter((c) => c.type !== "select");
    else if (picks.length) {
      const next = new Set(told.current);
      for (const c of picks)
        if (c.selected) next.add(c.id);
        else next.delete(c.id);
      told.current = next;
      // After this turn: a box that starts clears the selection first, and
      // tells the page what it selected once it ends instead.
      queueMicrotask(() => {
        if (!boxing.current) report(next);
      });
    }
    setNodes((ns) => applyNodeChanges(out, ns));
  };

  // Escape puts a drag or a box back, or clears what is selected;
  // ⌘/Ctrl+A selects every step. The keys a drag or a box reads are kept
  // live.
  const keysNow = useRef<(e: KeyboardEvent) => void>(undefined);
  keysNow.current = (e) => {
    held.shift = e.shiftKey;
    held.alt = e.altKey;
    held.mod = modKey(e);
    const g = drag.current;
    if (e.type === "keydown" && e.key === "Escape" && g && !g.cancelled) {
      e.preventDefault();
      e.stopPropagation();
      g.cancelled = true;
      moveTo(g.start);
      setLineup(undefined);
      return;
    }
    if (e.type === "keydown" && e.key === "Escape" && boxing.current) {
      e.preventDefault();
      e.stopPropagation();
      const { base, picked: was } = boxing.current;
      boxing.current = undefined;
      store.setState({ userSelectionRect: null, userSelectionActive: false });
      setNodes((ns) => ns.map((n) => ({ ...n, selected: base.has(n.id) })));
      setPicked(was);
      report(base);
      return;
    }
    if (g && !g.cancelled && g.raw) moveTo(place(g));
    if (boxing.current) boxFrame();
    const t = e.target as HTMLElement | null;
    if (
      e.type !== "keydown" ||
      !t ||
      !root.current?.contains(t) ||
      t.closest(OWN_KEYS) ||
      document.querySelector("dialog[open]")
    )
      return;
    if (e.key === "Escape" && (selected.size || picked.size)) {
      // All of it, not only the step focused, as React Flow would.
      e.stopPropagation();
      setPicked(NONE);
      report([]);
    } else if (
      e.key.toLowerCase() === "a" &&
      modKey(e) &&
      !e.shiftKey &&
      !e.altKey &&
      editable &&
      onSelect
    ) {
      // Not the page's text.
      e.preventDefault();
      setPicked(NONE);
      report(spec.nodes.map((n) => n.id));
    }
  };
  useEffect(() => {
    const key = (e: KeyboardEvent) => keysNow.current?.(e);
    window.addEventListener("keydown", key, true);
    window.addEventListener("keyup", key, true);
    return () => {
      window.removeEventListener("keydown", key, true);
      window.removeEventListener("keyup", key, true);
    };
  }, []);
  // The count is said once the selection settles; a single step's settings
  // say enough.
  const said = useRef(selected.size);
  useEffect(() => {
    const was = said.current;
    said.current = selected.size;
    if (selected.size < 2 && (selected.size || !was)) return;
    const t = setTimeout(
      () =>
        announce(
          selected.size
            ? `${plural(selected.size, "step")} selected`
            : "Selection cleared",
        ),
      SAY_SETTLED_MS,
    );
    return () => clearTimeout(t);
  }, [selected, announce]);

  // An arrow key, on a step or on the canvas (after a box or ⌘/Ctrl+A),
  // moves the steps selected 1 px (10 with Shift), exactly: no snapping,
  // then shows for a moment what they now line up with, and says where
  // they landed once the keys stop.
  const nudge = (e: ReactKeyboardEvent) => {
    const step = ARROWS[e.key],
      node = (e.target as HTMLElement).closest(".react-flow__node"),
      id = node?.getAttribute("data-id");
    if (!onMove || !step || (!node && e.target !== root.current)) return;
    if (!node && !selected.size) return;
    // Never on to React Flow's own arrow keys, which move 5 px (with Alt
    // or ⌘/Ctrl too): these are the moves.
    e.preventDefault();
    e.stopPropagation();
    if (
      e.metaKey ||
      e.ctrlKey ||
      e.altKey ||
      !selected.size ||
      (id && !selected.has(id))
    )
      return;
    const by = e.shiftKey ? 10 : 1,
      placed = new Map(
        spec.nodes
          .filter((n) => selected.has(n.id))
          .map((n) => [
            n.id,
            { x: n.position.x + step[0] * by, y: n.position.y + step[1] * by },
          ]),
      );
    onMove(Object.fromEntries(placed), "nudge");
    const all = [...placed].map(([id, p]) => ({ ...boxes.get(id)!, ...p }));
    const x = Math.min(...all.map((b) => b.x)),
      y = Math.min(...all.map((b) => b.y)),
      l = lineUp(
        {
          x,
          y,
          width: Math.max(...all.map((b) => b.x + b.width)) - x,
          height: Math.max(...all.map((b) => b.y + b.height)) - y,
        },
        neighbours(selected),
      );
    setLineup(l);
    clearTimeout(nudgeShown.current);
    nudgeShown.current = setTimeout(
      () => setLineup(undefined),
      NUDGE_GUIDES_MS,
    );
    const text = landedText(placed, l);
    clearTimeout(nudgeSaid.current);
    nudgeSaid.current = setTimeout(() => announce(text), SAY_SETTLED_MS);
  };

  const select = mode === "select";
  const lone = picked.size === 1 && !selected.size ? [...picked][0] : undefined;
  return (
    <div
      ref={root}
      className={cx("au-flow", editable && "is-editable")}
      role="region"
      aria-label={label}
      // Focused by a click on the pane, so ⌘/Ctrl+A and Escape are its.
      tabIndex={-1}
      onKeyDownCapture={nudge}
      // A press on a step with ⌘/Ctrl held only frees its drag from
      // snapping: until the pointer is up, React Flow doesn't read the key
      // as adding or taking the step away, which it would as the drag
      // starts. A click (no drag) still does, as the key is back by then.
      onPointerDownCapture={(e) => {
        if (
          !editable ||
          !modKey(e) ||
          !(e.target as HTMLElement).closest(".react-flow__node")
        )
          return;
        store.setState({ multiSelectionActive: false });
        const done = new AbortController(),
          up = (u: PointerEvent) => {
            if (u.pointerId !== e.pointerId) return;
            done.abort();
            store.setState({ multiSelectionActive: modKey(u) });
          };
        window.addEventListener("pointerup", up, {
          capture: true,
          signal: done.signal,
        });
        window.addEventListener("pointercancel", up, {
          capture: true,
          signal: done.signal,
        });
      }}
    >
      {editable && (
        <p id={triggerKeys} className="hf-sr-only">
          {TRIGGER_KEYS}
        </p>
      )}
      <OutSides.Provider value={outSides}>
        <CutJoin.Provider
          value={
            onChange
              ? {
                  lone,
                  cut: (from, to) => {
                    // Unpicked, so a join made again between them isn't.
                    setPicked((was) => {
                      const next = new Set(was);
                      next.delete(`${from}->${to}`);
                      return next;
                    });
                    onChange(disconnect(spec, from, to));
                  },
                }
              : undefined
          }
        >
          <ReactFlow<StepNode, Edge>
            nodes={nodes}
            edges={edges}
            nodeTypes={NODE_TYPES}
            edgeTypes={EDGE_TYPES}
            colorMode={theme}
            fitView
            fitViewOptions={FIT}
            minZoom={0.25}
            maxZoom={1.5}
            ariaLabelConfig={editable ? ARIA_LABELS : READ_ONLY_LABELS}
            nodesDraggable={editable}
            nodesConnectable={editable}
            connectionMode={ConnectionMode.Loose}
            elementsSelectable={!!onSelect}
            // A click is no drag: a press moves a step only past 3 px (6
            // with a finger), and starts a box only past 4.
            nodeDragThreshold={COARSE ? 6 : 3}
            paneClickDistance={4}
            // Select: a drag on the pane draws a box, the wheel or two
            // fingers pan; pan: a drag on the pane moves it. Read only,
            // nothing selects more than one step.
            panOnDrag={select ? [1, 2] : true}
            selectionOnDrag={editable && select}
            // No key turns a press into a box: Shift held on a step locks
            // its drag's axis, and on the pane adds the box to what is
            // selected (boxFrame reads the keys).
            selectionKeyCode={null}
            multiSelectionKeyCode={
              editable ? (IS_MAC ? "Meta" : "Control") : null
            }
            // Any step the box touches (boxFrame decides, Alt for whole).
            selectionMode={SelectionMode.Partial}
            panOnScroll={select}
            zoomOnPinch
            deleteKeyCode={editable ? ["Backspace", "Delete"] : null}
            onNodesChange={onNodesChange}
            onEdgesChange={(changes) => {
              if (boxing.current || keepPicks.current) return;
              setPicked((was) =>
                changes.reduce((now, c) => {
                  if (c.type !== "select") return now;
                  const next = new Set(now);
                  if (c.selected) next.add(c.id);
                  else next.delete(c.id);
                  return next;
                }, was),
              );
            }}
            // A click on the pane clears what is selected, but with Shift
            // or ⌘/Ctrl, which add to it, it changes nothing.
            onPaneClick={(e) => {
              root.current?.focus({ preventScroll: true });
              if (e.shiftKey || modKey(e)) {
                keepPicks.current = true;
                queueMicrotask(() => (keepPicks.current = false));
              } else report([]);
            }}
            // A click on one of several steps selected picks it alone,
            // which React Flow leaves as it is (it never calls this after
            // a drag, so a drag of them keeps them all).
            onNodeClick={(e, n) => {
              if (modKey(e) || selected.size < 2) return;
              setPicked(NONE);
              report([n.id]);
            }}
            onSelectionStart={(e) => {
              held.shift = e.shiftKey;
              held.alt = e.altKey;
              held.mod = modKey(e);
              boxing.current = { base: selected, picked };
            }}
            onSelectionEnd={() => {
              const b = boxing.current;
              boxing.current = undefined;
              if (!b) return;
              report(b.now ?? b.base);
              root.current?.focus({ preventScroll: true });
            }}
            onNodeDragStart={(e, _node, dragged) => {
              const start = new Map(
                dragged.map((n) => [n.id, { ...n.position }]),
              );
              const all = dragged.map((n) => boxes.get(n.id)!),
                x = Math.min(...all.map((b) => b.x)),
                y = Math.min(...all.map((b) => b.y));
              held.shift = e.shiftKey;
              held.alt = e.altKey;
              held.mod = modKey(e);
              drag.current = {
                start,
                box: {
                  x,
                  y,
                  width: Math.max(...all.map((b) => b.x + b.width)) - x,
                  height: Math.max(...all.map((b) => b.y + b.height)) - y,
                },
                others: neighbours(new Set(start.keys())),
                held: {},
                touch: COARSE,
                cancelled: false,
              };
              // A drag React Flow gives up on (a second finger) ends with
              // no stop: once the first pointer is up or cancelled, whatever
              // is left of it is put back here.
              const gesture = drag.current,
                done = new AbortController(),
                up = (u: PointerEvent) => {
                  if (!u.isPrimary) return;
                  done.abort();
                  setTimeout(() => {
                    if (drag.current !== gesture) return;
                    gesture.cancelled = true;
                    endDragNow.current();
                  }, 50);
                };
              window.addEventListener("pointerup", up, {
                capture: true,
                signal: done.signal,
              });
              window.addEventListener("pointercancel", up, {
                capture: true,
                signal: done.signal,
              });
            }}
            onNodeDragStop={endDrag}
            onConnect={(c) => onChange?.(connect(spec, c.source, c.target))}
            isValidConnection={(c) =>
              editable && !cannotConnect(spec, c.source, c.target)
            }
            onDelete={({ nodes: gone, edges: cut }) =>
              onChange?.(
                removeSelection(
                  spec,
                  gone.map((n) => n.id),
                  cut.map((e) => ({ from: e.source, to: e.target })),
                ),
              )
            }
          >
            <Background
              variant={BackgroundVariant.Dots}
              gap={SNAP.grid}
              size={1.2}
            />
          </ReactFlow>
        </CutJoin.Provider>
      </OutSides.Provider>
      <Guides lineup={lineup} />
      <Toolbar
        mode={mode}
        onMode={editable ? setMode : undefined}
        onAdd={editable ? onAdd : undefined}
        onTidy={editable ? onTidy : undefined}
        history={editable ? history : undefined}
        full={spec.nodes.length >= LIMITS.nodes}
      />
    </div>
  );
}

/**
 * The guides of a drag or a nudge, in screen space over the canvas: a 1 px
 * line through every step on a shared edge or centre with a × at each
 * aligned point, and each equal gap as a band with its distance. They fade
 * in and out (at once with less motion); the steps never ease.
 */
function Guides({ lineup }: { lineup?: Lineup }) {
  const { x: tx, y: ty, zoom } = useViewport();
  // The last shown, kept while they fade out.
  const [kept, setKept] = useState(lineup);
  if (lineup && lineup !== kept) setKept(lineup);
  const shown = lineup ?? kept;
  const sx = (v: number) => Math.round(v * zoom + tx) + 0.5,
    sy = (v: number) => Math.round(v * zoom + ty) + 0.5;
  // Screen points on a guide: x along it for a row's, y for a column's.
  const at = (axis: Axis, along: number, across: number): [number, number] =>
    axis === "x" ? [sx(across), sy(along)] : [sx(along), sy(across)];
  return (
    <svg className={cx("au-guides", lineup && "is-on")} aria-hidden>
      {shown?.guides.map((g) => {
        const [x1, y1] = at(g.axis, g.from, g.at),
          [x2, y2] = at(g.axis, g.to, g.at);
        return (
          <g key={`${g.axis}${g.at}`}>
            <line x1={x1} y1={y1} x2={x2} y2={y2} />
            {g.marks.map((m) => {
              const [cx_, cy] = at(g.axis, m, g.at);
              return (
                <path key={m} d={`M${cx_ - 2.5} ${cy - 2.5}l5 5m0 -5l-5 5`} />
              );
            })}
          </g>
        );
      })}
      {shown?.gaps.map((g) => {
        // A gap on x runs across the row at `at`; on y, down the column.
        const [x1, y1] =
            g.axis === "x" ? [sx(g.from), sy(g.at)] : [sx(g.at), sy(g.from)],
          [x2, y2] =
            g.axis === "x" ? [sx(g.to), sy(g.at)] : [sx(g.at), sy(g.to)],
          text = String(Math.round(g.to - g.from)),
          w = text.length * 7 + 10,
          mx = (x1 + x2) / 2,
          my = (y1 + y2) / 2,
          tick = g.axis === "x" ? "v" : "h";
        return (
          <g key={`${g.axis}${g.from}`}>
            <rect
              className="au-guide-band"
              x={g.axis === "x" ? x1 : x1 - 8}
              y={g.axis === "x" ? y1 - 8 : y1}
              width={g.axis === "x" ? x2 - x1 : 16}
              height={g.axis === "x" ? 16 : y2 - y1}
            />
            <line x1={x1} y1={y1} x2={x2} y2={y2} />
            <path
              d={
                tick === "v"
                  ? `M${x1} ${y1 - 3.5}v7M${x2} ${y2 - 3.5}v7`
                  : `M${x1 - 3.5} ${y1}h7M${x2 - 3.5} ${y2}h7`
              }
            />
            <g className="au-guide-pill">
              <rect x={mx - w / 2} y={my - 9} width={w} height={18} rx={4} />
              <text
                x={mx}
                y={my}
                dominantBaseline="central"
                textAnchor="middle"
              >
                {text}
              </text>
            </g>
          </g>
        );
      })}
    </svg>
  );
}

/** The canvas in its own React Flow context. */
export default function AutomationCanvas(props: CanvasProps) {
  return (
    <ReactFlowProvider>
      <Canvas {...props} />
    </ReactFlowProvider>
  );
}
