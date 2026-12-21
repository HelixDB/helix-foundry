import "@xyflow/react/dist/base.css";
import "./automations.css";
import {
  createContext,
  memo,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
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
  SmoothStepEdge,
  getSmoothStepPath,
  useNodesState,
  useReactFlow,
  useViewport,
  type Edge,
  type EdgeProps,
  type Node,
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
 * A step's cost and how long it took, or has taken while it runs, and a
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
    usd = runUsd(step.usdMicros) > 0,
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
/** Undo's and redo's keys, as this computer names them. */
const HISTORY_KEYS = {
  undo: formatKeys("mod+Z"),
  redo: formatKeys("shift+mod+Z"),
};

/** Cuts the join from one step to another; unset while the canvas only shows. */
const CutJoin = createContext<((from: string, to: string) => void) | undefined>(
  undefined,
);

/**
 * A join between two steps, as React Flow draws a rounded elbow; picked
 * (a click), it shows Cut at its middle, below a branch's label.
 */
const JoinEdge = memo(function JoinEdge(props: EdgeProps) {
  const cut = useContext(CutJoin);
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
      {props.selected && cut && (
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
              cut(props.source, props.target);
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
  selected?: string;
  onSelect?: (id: string | undefined) => void;
  // Set, the person edits the graph: every change to its steps comes back as
  // a new spec. A join the graph can't take (model.ts cannotConnect) isn't
  // offered.
  onChange?: (spec: AutomationSpec) => void;
  // Set with onChange: steps dragged to new places (every step a drag
  // moved), apart from changes to the steps.
  onMove?: (places: Places) => void;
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
  onMode: (mode: "select" | "pan") => void;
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

function Canvas({
  spec,
  lists,
  email,
  states,
  run,
  selected,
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
  const [mode, setMode] = useState<"select" | "pan">(
    editable ? "select" : "pan",
  );
  // The joins picked (a click on one, Shift adds), which Delete or
  // Backspace cuts; React Flow tells their picking as changes.
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  const { names } = lists;
  const derived = useMemo<StepNode[]>(
    () =>
      spec.nodes.map((n) => {
        const step = states && run?.nodes?.find((s) => s.nodeId === n.id);
        return {
          id: n.id,
          type: "step",
          position: n.position,
          selected: n.id === selected,
          deletable: editable && n.kind !== "trigger",
          ariaLabel: `${KIND_HEADS[n.kind]}: ${stepTitle(n, names, email, "brief")}`,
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
    [spec, lists, names, email, states, run, selected, editable],
  );
  // Dragging moves the canvas's own copy; the spec takes the place it ends
  // at. A spec that comes in mid-drag (a save of an earlier move landing)
  // waits for its end, so the step under the pointer never jumps back.
  const [nodes, setNodes, onNodesChange] = useNodesState<StepNode>(derived);
  const dragging = useRef(false);
  useEffect(() => {
    if (!dragging.current) setNodes(derived);
  }, [derived, setNodes]);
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
  // Rounded elbows in a quiet stroke; the selected step's, and the way a
  // run took, in the accent.
  const edges = useMemo<Edge[]>(
    () =>
      spec.edges
        .map((e) => ({
          e,
          taken:
            states?.get(e.from) === "succeeded" &&
            states?.get(e.to) !== "waiting" &&
            states?.get(e.to) !== "skipped",
          near: !!selected && (e.from === selected || e.to === selected),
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
    [spec, states, editable, boxes, selected, picked],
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
  const select = mode === "select";
  return (
    <div
      className={cx("au-flow", editable && "is-editable")}
      role="region"
      aria-label={label}
    >
      <OutSides.Provider value={outSides}>
        <CutJoin.Provider
          value={
            onChange
              ? (from, to) => {
                  // Unpicked, so a join made again between them isn't.
                  setPicked((was) => {
                    const next = new Set(was);
                    next.delete(`${from}->${to}`);
                    return next;
                  });
                  onChange(disconnect(spec, from, to));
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
            nodesDraggable={editable}
            nodesConnectable={editable}
            connectionMode={ConnectionMode.Loose}
            elementsSelectable={!!onSelect}
            // Select: a drag on the pane selects, the wheel or two fingers pan;
            // pan: a drag on the pane moves it.
            panOnDrag={select ? [1, 2] : true}
            selectionOnDrag={select}
            panOnScroll={select}
            zoomOnPinch
            deleteKeyCode={editable ? ["Backspace", "Delete"] : null}
            onNodesChange={onNodesChange}
            onEdgesChange={(changes) =>
              setPicked((was) =>
                changes.reduce((now, c) => {
                  if (c.type !== "select") return now;
                  const next = new Set(now);
                  if (c.selected) next.add(c.id);
                  else next.delete(c.id);
                  return next;
                }, was),
              )
            }
            onNodeClick={(_, n) => onSelect?.(n.id)}
            onPaneClick={() => onSelect?.(undefined)}
            onNodeDragStart={() => {
              dragging.current = true;
            }}
            onNodeDragStop={(_, _node, moved) => {
              dragging.current = false;
              if (onMove)
                onMove(
                  Object.fromEntries(moved.map((n) => [n.id, n.position])),
                );
              else setNodes(derived);
            }}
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
            <Background variant={BackgroundVariant.Dots} gap={20} size={1.2} />
          </ReactFlow>
        </CutJoin.Provider>
      </OutSides.Provider>
      <Toolbar
        mode={mode}
        onMode={setMode}
        onAdd={editable ? onAdd : undefined}
        onTidy={editable ? onTidy : undefined}
        history={editable ? history : undefined}
        full={spec.nodes.length >= LIMITS.nodes}
      />
    </div>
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
