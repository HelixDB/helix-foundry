import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import {
  BookOpen,
  Cable,
  Check,
  FileText,
  LayoutDashboard,
  List,
  Loader2,
  MessageSquare,
  Minus,
  Play,
  Send,
  Shapes,
  Sparkles,
  Waypoints,
  Wrench,
  X,
  Zap,
  type LucideIcon,
} from "lucide-react";
import type {
  AutomationNode,
  AutomationSpec,
  FoundryAutomationRun,
  FoundryAutomationRunNode,
} from "../../../shared/wfe";
import { StatusBadge, cx, formatRelative, plural, useNow } from "../../kit";
import { useWorkspace } from "../../ui";
import { documentQueries } from "../documents/documents-api";
import { formatBytes } from "../documents/model";
import { dataPaths } from "../data/paths";
import { modelVendor } from "../workspace/ai-api";
import { initials } from "../workspace/people";
import { VendorMark } from "../workspace/vendor-mark";
import {
  eventText,
  isLiveRun,
  parseEvent,
  triggerOf,
  type StepState,
} from "./model";
import {
  STEP_STATUS,
  TargetMark,
  nodeIcon,
  stepTitle,
  useOwners,
} from "./parts";
import { useStepEvents, type useNames } from "./queries";
import {
  UNNAMED_TARGET,
  USE_TEXT,
  mentions,
  nodeTargets,
  specTargets,
  stepUsage,
  toolSteps,
  type Target,
  type ToolStep,
} from "./run-view";
import { RunNotice, StepOutcome } from "./runs";
import { Wires } from "./wires";

// The Workbench: a Founder step of a run open in the inspector, as cards
// joined by soft connectors: who or what started the run (with the
// documents that arrived, when they did) and the request the step was
// given, the step at work with its checklist (and, to whoever may see its
// output, the model it ran, its tokens and its tool calls), and what the
// agent works on, with a light on the one in use. Its owner reads the step's tool
// calls (the turn is theirs alone); another member sees the run's steps.
// What the step found, failed with and left waiting follows (StepOutcome).

/** An icon for a tool, by what its name says it does. */
function toolIcon(name: string): LucideIcon {
  if (name.includes("ask") || name.includes("question")) return MessageSquare;
  if (name.includes("graph")) return Waypoints;
  if (name.includes("dashboard")) return LayoutDashboard;
  if (name.includes("workflow_report")) return Send;
  if (name.includes("workflow")) return Zap;
  if (name.includes("connector") || name.includes("connect")) return Cable;
  if (name.includes("document")) return FileText;
  if (name.includes("guide")) return BookOpen;
  if (name.includes("prepare_operation")) return Play;
  if (name.includes("ontolog") || name.includes("version")) return Shapes;
  if (name.includes("list")) return List;
  return Wrench;
}

const CHECK_ICONS: Record<ToolStep["status"], LucideIcon> = {
  running: Loader2,
  done: Check,
  failed: X,
  not_run: Minus,
};
const checkOf = (s: StepState): ToolStep["status"] =>
  s === "running"
    ? "running"
    : s === "succeeded"
      ? "done"
      : s === "failed"
        ? "failed"
        : "not_run";

export function Workbench({
  run,
  node,
  step,
  spec,
  order,
  states,
  lists,
  email,
}: {
  run: FoundryAutomationRun;
  node: Extract<AutomationNode, { kind: "assistant" }>;
  step?: FoundryAutomationRunNode;
  spec: AutomationSpec;
  order: string[];
  states?: ReadonlyMap<string, StepState>;
  lists: ReturnType<typeof useNames>;
  email: boolean;
}) {
  const { id: ws, user } = useWorkspace(),
    now = useNow(isLiveRun(run) ? 5000 : 60_000),
    ownerOf = useOwners();
  const events = useStepEvents(ws, step?.turnId),
    calls = events.data
      ? toolSteps(events.data.events, !events.data.complete)
      : [];
  const event = parseEvent(run.triggerEventJson),
    by = event?.kind === "manual" ? event.by_user_id : undefined,
    docIds = event?.document_ids || [];
  const state = states?.get(node.id) ?? "waiting",
    working = state === "running",
    usage = stepUsage(step);
  const targets = specTargets(spec);
  // In use: an action step on it running now, or a call open on it.
  const busy = (t: Target) =>
    spec.nodes.some(
      (n) =>
        n.kind === "action" &&
        states?.get(n.id) === "running" &&
        nodeTargets(n).some((x) => x.kind === t.kind && x.id === t.id),
    ) || calls.some((c) => c.status === "running" && mentions(c.input, t.id));
  const lit = targets.some(busy);
  const works = node.config.allow?.length
    ? `May ${[...new Set(node.config.allow.map((a) => USE_TEXT[a.operation].toLowerCase()))].join(", ")} without asking`
    : "Asks you before it changes anything";
  return (
    <div className="au-workbench">
      <section
        className="au-wb-card"
        data-wire="wb:who"
        aria-label="What started it"
      >
        <header className="au-wb-head">
          {by ? (
            <span className="hf-avatar" aria-hidden>
              {initials(by === user.id ? user.name || "You" : ownerOf(by))}
            </span>
          ) : (
            <span className="au-mark au-wb-icon" aria-hidden>
              <Zap size={13} />
            </span>
          )}
          <strong>
            {by
              ? by === user.id
                ? user.name || "You"
                : ownerOf(by)
              : eventText(event, triggerOf(spec).config, lists.names)}
          </strong>
        </header>
        {node.config.instruction.trim() && (
          <p className="au-wb-request">{node.config.instruction}</p>
        )}
        {docIds.length > 0 && <Inputs ids={docIds} />}
      </section>
      <section
        className={cx("au-wb-card", "au-wb-step", working && "is-working")}
        data-wire="wb:step"
        aria-label="The step"
      >
        <header className="au-wb-head">
          <span className="au-mark au-wb-icon" aria-hidden>
            <Sparkles size={13} />
          </span>
          <span className="au-wb-title">
            <strong>Founder</strong>
            <small>{works}</small>
          </span>
          <StatusBadge
            size="sm"
            status={STEP_STATUS[state].status}
            label={working ? "Working" : STEP_STATUS[state].label}
          />
        </header>
        {usage && (
          <p className="au-wb-usage">
            {usage.model && (
              <span className="au-wb-model">
                <VendorMark vendor={modelVendor(usage.model)} />
                {usage.model}
              </span>
            )}
            <span className="au-wb-counts">
              {usage.tokens && <span>{usage.tokens}</span>}
              <span>{plural(usage.calls, "tool call")}</span>
            </span>
          </p>
        )}
        {step?.turnId ? (
          <ol className="au-wb-checks" aria-label="What it did">
            {calls.map((c) => {
              const Status = CHECK_ICONS[c.status],
                Tool = toolIcon(c.name),
                on = targets.find((t) => mentions(c.input, t.id));
              return (
                <li key={c.id} className={`is-${c.status}`}>
                  <Status
                    size={13}
                    aria-label={
                      c.status === "running"
                        ? "Running"
                        : c.status === "done"
                          ? "Done"
                          : c.status === "failed"
                            ? "Failed"
                            : "Not run"
                    }
                    role="img"
                    className={cx(c.status === "running" && "hf-spin")}
                  />
                  <Tool size={13} aria-hidden className="au-muted" />
                  <span>{c.label}</span>
                  {on && (
                    <TargetMark
                      kind={on.kind}
                      connectorKind={
                        lists.connectors.find((x) => x.id === on.id)?.kind
                      }
                      size={14}
                    />
                  )}
                </li>
              );
            })}
            {events.isPending && (
              <li className="au-muted">Reading its calls…</li>
            )}
            {events.data && !calls.length && (
              <li className="au-muted">
                {working ? "No calls yet." : "It made no tool calls."}
              </li>
            )}
          </ol>
        ) : (
          <ol className="au-wb-checks" aria-label="The run’s steps">
            {order
              .filter(
                (id) => spec.nodes.find((n) => n.id === id)?.kind !== "trigger",
              )
              .map((id) => {
                const n = spec.nodes.find((x) => x.id === id)!,
                  s = checkOf(states?.get(id) ?? "waiting"),
                  Status = CHECK_ICONS[s],
                  Icon = nodeIcon(n);
                return (
                  <li
                    key={id}
                    className={cx(`is-${s}`, id === node.id && "is-this")}
                  >
                    <Status
                      size={13}
                      aria-label={
                        STEP_STATUS[states?.get(id) ?? "waiting"].label
                      }
                      role="img"
                      className={cx(s === "running" && "hf-spin")}
                    />
                    <Icon size={13} aria-hidden className="au-muted" />
                    <span>{stepTitle(n, lists.names, email, "brief")}</span>
                  </li>
                );
              })}
          </ol>
        )}
        {step && state === "waiting" && <RunNotice run={run} />}
        <StepOutcome node={node} step={step} run={run} />
      </section>
      {targets.length > 0 && (
        <ul
          className="au-wb-targets"
          data-wire="wb:targets"
          aria-label="What it works on"
        >
          {targets.map((t) => {
            const on = busy(t),
              last = calls
                .filter(
                  (c) => c.status !== "running" && mentions(c.input, t.id),
                )
                .at(-1),
              synced =
                t.kind === "connector"
                  ? lists.connectors.find((c) => c.id === t.id)?.lastSyncAt
                  : undefined,
              at = last?.end ?? last?.at;
            // The newest call that named it, else its last sync.
            const lastText = last
              ? `Last: ${last.label.charAt(0).toLowerCase()}${last.label.slice(1)}${at === undefined ? "" : ` · ${formatRelative(new Date(at).toISOString(), now)}`}`
              : synced && `Last synced ${formatRelative(synced, now)}`;
            return (
              <li
                key={`${t.kind}:${t.id}`}
                className={cx("au-wb-card", on && "is-lit")}
              >
                <header className="au-wb-head">
                  <TargetMark
                    kind={t.kind}
                    connectorKind={
                      lists.connectors.find((c) => c.id === t.id)?.kind
                    }
                    size={18}
                  />
                  <span className="au-wb-title">
                    <strong>
                      {lists.names[t.kind](t.id) || UNNAMED_TARGET[t.kind]}
                    </strong>
                    <small>{t.uses.map((u) => USE_TEXT[u]).join(" · ")}</small>
                  </span>
                  <StatusBadge
                    size="sm"
                    status={on ? "running" : "queued"}
                    label={on ? "In use" : "Ready"}
                  />
                </header>
                {lastText && <p className="au-wb-last">{lastText}</p>}
              </li>
            );
          })}
        </ul>
      )}
      <Wires
        dir="y"
        wires={[
          { from: "wb:who", to: "wb:step" },
          ...(targets.length
            ? [{ from: "wb:step", to: "wb:targets", lit }]
            : []),
        ]}
      />
    </div>
  );
}

/** The documents that arrived and started the run: name, size, a PDF's pages. */
function Inputs({ ids }: { ids: string[] }) {
  const { id: ws } = useWorkspace();
  const docs = useQuery(documentQueries.byIds(ws, ids));
  return (
    <div className="au-wb-inputs">
      <small className="au-muted">
        {ids.length === 1 ? "1 document" : `${ids.length} documents`}
      </small>
      {docs.isPending ? (
        <p className="au-muted">Reading them…</p>
      ) : (
        <ul>
          {ids.map((id) => {
            const d = docs.data?.find((x) => x.id === id);
            return (
              <li key={id}>
                <FileText size={13} aria-hidden className="au-muted" />
                {d ? (
                  <Link to={dataPaths.dataDocument(id)}>{d.name || id}</Link>
                ) : (
                  <span className="au-muted">Gone</span>
                )}
                {d && (
                  <span className="au-muted">
                    {d.read?.pages
                      ? `${d.read.pages} ${d.read.pages === 1 ? "page" : "pages"}`
                      : formatBytes(d.sizeBytes)}
                  </span>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
