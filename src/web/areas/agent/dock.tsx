import "./agent.css";
import {
  Fragment,
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowUp,
  ChevronDown,
  ChevronRight,
  CircleHelp,
  Cpu,
  Eye,
  CircleAlert,
  TriangleAlert,
  LoaderCircle,
  Plug,
  MessageSquarePlus,
  Sparkles,
  Square,
  Trash2,
  X,
} from "lucide-react";
import { LOCAL } from "../../../shared/deployment";
import type {
  AgentPageContext,
  AgentRuntime,
  AgentThreadResponse,
  FoundryAgentAction,
  FoundryAgentTurn,
  FoundryAi,
} from "../../../shared/wfe";
import { ApiError, sentence, errorText, refusalOf } from "../../api";
import {
  Button,
  ConfirmDialog,
  DropdownMenu,
  EmptyState,
  MenuItem,
  MenuLabel,
  MenuSeparator,
  SkeletonText,
  Tag,
  cx,
  plural,
  readStorage,
  useNow,
  writeStorage,
  usePreview,
} from "../../kit";
import { GMAIL_LINK_TEXT } from "../../../shared/gmail-link";
import type { DockSeed } from "../../shell/context";
import { activeSection } from "../../shell/nav";
import { recordQuestionAsked } from "../../shell/star-prompt";
import { PlanEnded, usePlanEnded } from "../workspace/plan-ended";
import { useAreaAccess, ViewOnly } from "../workspace/roles-access";
import { composing, useWorkspace } from "../../ui";
import { loadVersion } from "../ontology/model";
import { answeredIn, workedFor } from "../ontology/ask-model";
import { AnswerFoot } from "../ontology/ask-sources";
import { dashboardQueries } from "../dashboards/queries";
import { ontologyPaths } from "../ontology/paths";
import { ontologyQueries } from "../ontology/queries";
import {
  AiRefusal,
  SettingsLinked,
  useAiConfigured,
} from "../workspace/ai-gate";
import {
  aiQuery,
  assistantCheckText,
  founderChoices,
  inForce,
  modelVendor,
  type FounderChoices,
} from "../workspace/ai-api";
import { VendorMark } from "../workspace/vendor-mark";
import { ActionCard } from "./cards";
import { AnswerSummary, QuestionFlow } from "../../questions/flow";
import { answerText, questionName, readQuestions } from "../../questions/model";
import { Command } from "./runtime-settings";
import { ModelPicker } from "./model-picker";
import {
  ASK_PERSON,
  CODEX_UPDATE,
  EMPTY_STREAM,
  HELPER_COMMANDS,
  RUNTIMES,
  MAX_MESSAGE,
  MAX_QUEUED,
  NOT_RUN_TEXT,
  STARTS_WORK,
  stepLabel,
  stepTime,
  stopNote,
  turnCopy,
  agentRefusal,
  answerBlocks,
  connectLink,
  conversationTurns,
  isLiveTurn,
  messageQueue,
  offeredPick,
  parsePick,
  pickKey,
  turnPick,
  EFFORT_NAMES,
  GMAIL_DRAFT,
  GMAIL_READ,
  GMAIL_SEARCH,
  gmailChatEnds,
  gmailNamed,
  gmailSummary,
  mailDraftBlocks,
  pageContext,
  pretty,
  questionOf,
  railCount,
  railItems,
  slackSearchSummary,
  SLACK_SEARCH,
  textParts,
  threadKey,
  threadRuntime,
  unseenSent,
  type FounderPick,
  type RuntimeState,
  type SentMessage,
  type ThreadRuntime,
  type AgentBlock,
  type AgentStep,
  type RailItem,
  type TurnStream,
  streamWords,
  wordPace,
} from "./model";
import {
  EVENTS_POLL_MS,
  RUNTIME_POLL_MS,
  agentQueries,
  cancelAgentTurn,
  deleteAgentThread,
  sendAgentMessage,
  setAgentRuntime,
  threadBusy,
  turnEvents,
} from "./queries";
import {
  askedFirst,
  askedState,
  concealedTurns,
  readGmailAsks,
  sentInstead,
  unapproved,
  type AskedState,
  type SentAnswer,
} from "./gmail-asks";
import {
  mailBrought,
  mailTaken,
  rereadMail,
  useAskingMailTurns,
  useSteer,
} from "./gmail-draft-api";
import { forgetEdits, keptIn, steer } from "./gmail-draft-edits";
import { TurnTraceContext, type TurnTrace } from "./turn-trace";
import { PromptInput } from "./prompt-input";
import { MessageQueue } from "./queue";

// The Analyst's answer under the step that asked it: its card and the
// explore reads it needs load only once a thread holds one.
const InlineQuestion = lazy(() => import("../ontology/ask-inline"));
// An email Founder drafted, once a thread holds one.
const GmailDraftCard = lazy(() => import("./gmail-draft"));
// Google's question before a read of mail, and the Markdown it is in.
const GmailApproval = lazy(() => import("./gmail-approval"));

/**
 * Founder's dock: the person's threads with it, the open thread's
 * turns as they stream (polled), the actions it prepared as cards, and the
 * composer, which sends what page the person is on (ids only) unless they
 * take it off. Rendered by the shell outside the page's routes, so it reads
 * only the URL and the query cache. Everything the model wrote is plain
 * text; only paths into this app are links (`onNavigate` runs on each, to
 * close a phone's drawer). Left out of session replay whole.
 */
export function AgentDock({
  onClose,
  onNavigate,
  seed,
  opened = "kept",
}: {
  onClose: () => void;
  onNavigate?: () => void;
  // A compose (useShell().assistant.compose): a new thread whose composer
  // starts with its text; each one remounts the composer.
  seed?: DockSeed | null;
  // Whether the reader opened it ("asked": its composer takes the focus) or
  // it shows because it was left open ("kept": a page that loads with it,
  // or one gone to from Founder's page): its composer takes the focus only
  // while nothing else has it.
  opened?: "asked" | "kept";
}) {
  const { id: ws } = useWorkspace(),
    qc = useQueryClient(),
    takeFocus = useComposerFocus(opened === "asked" ? "always" : "unclaimed");
  const [threadId, setThreadId] = useState(() =>
    seed ? "" : readStorage(threadKey(ws)),
  );
  const open = (id: string) => {
    writeStorage(threadKey(ws), id || null);
    setThreadId(id);
  };
  useEffect(() => setThreadId(readStorage(threadKey(ws))), [ws]);
  const seeded = seed?.n;
  useEffect(() => {
    if (seeded) open("");
  }, [seeded]);
  const threads = useQuery(agentQueries.threads(ws));
  const thread = useQuery({
    ...agentQueries.thread(ws, threadId),
    enabled: !!threadId,
    retry: false,
  });
  // A thread deleted elsewhere opens a new one.
  const gone = thread.error instanceof ApiError && thread.error.status === 404;
  useEffect(() => {
    if (gone) open("");
  }, [gone]);
  const [deleting, setDeleting] = useState(false);
  const title =
    (threadId && thread.data?.thread.title) ||
    (threadId ? "Thread" : "New thread");
  const disabled = threads.data === "off",
    list = threads.data === "off" ? undefined : threads.data?.threads;
  const where = useThreadRuntime(threadId, thread.data);
  return (
    <div className="ag-dock" data-replay-block>
      <header className="ag-head">
        <Sparkles size={16} aria-hidden className="ag-head-icon" />
        <h2 className="ag-head-title">Founder</h2>
        <DropdownMenu
          label={`Threads: ${title}`}
          align="end"
          triggerClassName="hf-btn hf-btn--ghost hf-btn--sm ag-threads-trigger"
          trigger={
            <>
              <span className="ag-threads-title">{title}</span>
              <ChevronDown size={14} aria-hidden />
            </>
          }
        >
          <MenuItem icon={MessageSquarePlus} onSelect={() => open("")}>
            New thread
          </MenuItem>
          {!!list?.length && (
            <>
              <MenuSeparator />
              <MenuLabel>Threads</MenuLabel>
              {list.map((t) => (
                <MenuItem
                  key={t.id}
                  checked={t.id === threadId}
                  onSelect={() => open(t.id)}
                >
                  {t.title || "Untitled"}
                  {/* Started in Slack, through Helix Foundry's app. */}
                  {t.surface === "FOUNDRY_AGENT_SURFACE_SLACK" && (
                    <>
                      {" "}
                      <Tag>Slack</Tag>
                    </>
                  )}
                </MenuItem>
              ))}
            </>
          )}
          {!!threadId && (
            <>
              <MenuSeparator />
              <MenuItem icon={Trash2} danger onSelect={() => setDeleting(true)}>
                Delete this thread
              </MenuItem>
            </>
          )}
        </DropdownMenu>
        <button
          type="button"
          className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
          aria-label="Close Founder"
          title="Close Founder"
          onClick={onClose}
        >
          <X size={16} aria-hidden />
        </button>
      </header>
      {disabled ? (
        <EmptyState
          size="sm"
          icon={Sparkles}
          title="Founder isn’t available here"
          text="It is off for this Foundry."
        />
      ) : (
        <>
          {where && where.runtime !== "api" && (
            <RuntimeLine
              runtime={where.runtime}
              state={where.state}
              helper={where.helper}
              thread={!!threadId}
              onNavigate={onNavigate}
            />
          )}
          <Transcript
            data={threadId ? thread.data : undefined}
            loading={!!threadId && thread.isPending}
            failed={!!threadId && thread.isError && !gone}
            onRetry={() => void thread.refetch()}
            onNavigate={onNavigate}
            compact
          />
          <div className="ag-dock-composer">
            <Composer
              // A thread of its own: a queued send that fails after the
              // dock moved on never lands in another thread's box.
              key={`${seed?.n ?? 0}:${threadId}`}
              takeFocus={takeFocus}
              initialText={seed?.text}
              threadId={threadId}
              thread={threadId ? thread.data : undefined}
              runtime={where?.runtime ?? "api"}
              hostState={where?.state ?? "ready"}
              minRows={threadId ? 1 : 2}
              onNavigate={onNavigate}
              onNewChat={() => open("")}
              onSent={(id) => {
                if (id !== threadId) open(id);
                void qc.invalidateQueries({
                  queryKey: [ws, "agent", "threads"],
                });
                void qc.invalidateQueries({
                  queryKey: [ws, "agent", "thread", id],
                });
              }}
            />
          </div>
        </>
      )}
      {deleting && (
        <ConfirmDialog
          title="Delete this thread?"
          description="Its messages and the actions it prepared go with it. An answer still being written stops."
          confirmLabel="Delete thread"
          tone="danger"
          permanent
          onCancel={() => setDeleting(false)}
          onConfirm={async () => {
            await deleteAgentThread(ws, threadId);
            setDeleting(false);
            open("");
            await qc.invalidateQueries({ queryKey: [ws, "agent", "threads"] });
          }}
        />
      )}
    </div>
  );
}

/**
 * Where a thread runs (a new one, `threadId` empty: the workspace's setting,
 * which only a local install's owner reads), read often while its helper
 * isn't running; undefined until the thread is read.
 */
export function useThreadRuntime(
  threadId: string,
  thread?: AgentThreadResponse,
) {
  const { id: ws, role } = useWorkspace();
  const runtimeNow: AgentRuntime | undefined = threadId
    ? thread?.thread.runtime
    : undefined;
  const setting = useQuery({
    ...agentQueries.runtime(ws),
    enabled: LOCAL && role === "owner",
    retry: false,
    refetchInterval: (q) =>
      q.state.data &&
      q.state.data !== "off" &&
      threadRuntime(runtimeNow, q.state.data).state !== "ready"
        ? RUNTIME_POLL_MS
        : false,
  });
  return !threadId || thread
    ? threadRuntime(
        runtimeNow,
        setting.data === "off" ? undefined : setting.data,
      )
    : undefined;
}

/**
 * Where the open thread (or a new one) runs, when it is a helper's: on the
 * person's subscription; while none runs it, how to start the helper paired
 * for it, or, with none paired, to pair one in Settings (the WFE refuses to
 * send until one runs), and, in one click, to run new threads on the
 * workspace's AI model again, which this thread then goes on on too.
 */
export function RuntimeLine({
  runtime,
  state,
  helper,
  thread,
  onNavigate,
}: {
  runtime: Exclude<AgentRuntime, "api">;
  state: RuntimeState;
  helper?: ThreadRuntime["helper"];
  // An open thread's, not the workspace's for a new one.
  thread: boolean;
  onNavigate?: () => void;
}) {
  const r = RUNTIMES[runtime],
    which = thread ? "this thread" : "new threads";
  const { id: ws, notify } = useWorkspace(),
    qc = useQueryClient();
  const [moving, setMoving] = useState(false);
  const toApi = async () => {
    setMoving(true);
    try {
      qc.setQueryData(
        agentQueries.runtime(ws).queryKey,
        await setAgentRuntime(ws, "api"),
      );
      notify(`New Founder threads run on ${RUNTIMES.api.on}.`);
    } catch (e) {
      notify(errorText(e), e);
    } finally {
      setMoving(false);
    }
  };
  return (
    <div
      className={cx("ag-runtime", state !== "ready" && "is-offline")}
      role={state === "ready" ? undefined : "status"}
    >
      <p className="ag-runtime-line">
        {state !== "ready" ? (
          <TriangleAlert size={14} aria-hidden />
        ) : runtime === "codex" ? (
          <span className="ag-mark-openai" aria-hidden />
        ) : (
          <img src="/providers/claude.svg" alt="" />
        )}
        <span>
          {state === "ready" ? (
            `${thread ? "This thread runs" : "New threads run"} on ${r.on}, through ${r.cli} on your computer.`
          ) : state === "stopped" ? (
            `${r.cli}’s helper isn’t running, so ${which} can’t be sent. Start it on your computer:`
          ) : state === "outdated" ? (
            `The ${r.cli} on ${helper?.host ?? "your computer"}${helper?.version ? ` is ${helper.version},` : " is"} older than ${helper?.min || "Foundry runs"}, so ${which} can’t be sent. Update it there, then send again in a minute:`
          ) : state === "unstarted" ? (
            `The ${r.cli} on ${helper?.host ?? "your computer"} didn’t start, so ${which} can’t be sent. To see why, run this there:`
          ) : (
            <SettingsLinked
              text={`No helper running ${r.cli} is paired, so ${which} can’t be sent. Pair one in Settings › AI models, then start it.`}
              onNavigate={onNavigate}
            />
          )}
        </span>
      </p>
      {state === "outdated" && (
        <Command text={CODEX_UPDATE} label="Update command" />
      )}
      {state === "unstarted" && (
        <Command text="codex --version" label="Check command" />
      )}
      {state === "stopped" && (
        <>
          <Command text={HELPER_COMMANDS.run} label="Run command" />
          <p className="ag-runtime-line">
            To keep it running at every login, use install in place of run.
          </p>
        </>
      )}
      {state !== "ready" && (
        <p className="ag-runtime-line">
          <Button
            size="sm"
            variant="secondary"
            pending={moving}
            onClick={() => void toApi()}
          >
            {thread
              ? `Continue on ${RUNTIMES.api.on}`
              : `Run new threads on ${RUNTIMES.api.on}`}
          </Button>
        </p>
      )}
    </div>
  );
}

/**
 * The open thread's turns, following its end until the reader scrolls up:
 * the dock's, and a page's that holds one conversation (Founder's, a new
 * automation's). In the dock (`compact`) an answer's sources show as
 * chips, without its row of cards.
 */
export function Transcript({
  data,
  loading,
  failed,
  onRetry,
  onNavigate,
  compact = false,
}: {
  data?: AgentThreadResponse;
  loading: boolean;
  // The thread couldn't be read (not that it is gone).
  failed: boolean;
  onRetry: () => void;
  onNavigate?: () => void;
  compact?: boolean;
}) {
  const { id: ws, grantee } = useWorkspace();
  const askingMail = useAskingMailTurns(ws, data?.thread.id);
  const log = useRef<HTMLDivElement>(null),
    body = useRef<HTMLDivElement>(null),
    stick = useRef(true),
    lastTop = useRef(0),
    // Its height at the last scroll, and when its reader last moved it
    // (wheel, touch, keys, a pointer): a move up is the reader's when they
    // just moved it, or when nothing changed size since (find in page, a
    // screen reader, the scrollbar). The browser moves it up too, clamping
    // it while a step's content is swapped (an answer moving under a later
    // step), and that is no reading up.
    lastHeight = useRef(0),
    readerAt = useRef(-Infinity),
    turnsSeen = useRef(0);
  // What the conversation shows: a held message waits in the composer's
  // queue, and joins it once Founder takes it.
  const said = useMemo(
      () => conversationTurns(data?.turns || []),
      [data?.turns],
    ),
    // Whose words of Founder's wait while Google asks about its mail, or
    // about an email it drafted.
    concealed = useMemo(
      () => concealedTurns(said, askingMail),
      [said, askingMail],
    ),
    threadId = data?.thread.id,
    turns = said.length;
  useLayoutEffect(() => {
    const el = log.current,
      inner = body.current;
    if (!el || !inner || typeof ResizeObserver === "undefined") return;
    // Another thread opens at its end, wherever the last one was read.
    stick.current = true;
    lastTop.current = 0;
    lastHeight.current = 0;
    const follow = () => {
      if (stick.current) el.scrollTop = el.scrollHeight;
    };
    follow();
    // The turns growing, and the log itself shrinking (the composer above
    // the keyboard, or the page it sends coming and going).
    const observer = new ResizeObserver(follow);
    observer.observe(inner);
    observer.observe(el);
    return () => observer.disconnect();
  }, [threadId]);
  // A turn starts with what the person did (a message, a card run, answers),
  // so a new one follows the end again, however far up they had read.
  useLayoutEffect(() => {
    const el = log.current;
    if (turns > turnsSeen.current && turnsSeen.current > 0 && el) {
      stick.current = true;
      el.scrollTop = el.scrollHeight;
    }
    turnsSeen.current = turns;
  }, [threadId, turns]);
  const busy = threadBusy(data);
  const actions = useMemo(
    () => new Map((data?.actions || []).map((a) => [a.id, a])),
    [data?.actions],
  );
  const reading = () => {
    readerAt.current = performance.now();
  };
  return (
    <div
      ref={log}
      className="ag-log"
      role="log"
      aria-label="Conversation"
      tabIndex={0}
      onWheel={(e) => {
        reading();
        // A wheel up is its reader moving up, whatever the scroll it
        // starts says later: the turns growing before that scroll's event
        // would follow the end again and undo it.
        if (e.deltaY < 0 && e.currentTarget.scrollTop > 0)
          stick.current = false;
      }}
      onTouchMove={reading}
      onPointerDown={reading}
      onKeyDown={reading}
      onScroll={(e) => {
        const el = e.currentTarget;
        // At the end it follows again; it stops only when its reader moves
        // up. Turns growing after a scroll to the end is not that: the
        // scroll's event can come after they grew, short of the new end.
        if (el.scrollHeight - el.scrollTop - el.clientHeight < 48)
          stick.current = true;
        else if (
          el.scrollTop < lastTop.current &&
          (el.scrollHeight === lastHeight.current ||
            performance.now() - readerAt.current < 1000)
        )
          stick.current = false;
        lastTop.current = el.scrollTop;
        lastHeight.current = el.scrollHeight;
      }}
    >
      <div ref={body} className="ag-log-body">
        {failed ? (
          <EmptyState
            size="sm"
            icon={CircleAlert}
            title="This thread couldn’t be read"
            action={
              <Button size="sm" onClick={onRetry}>
                Try again
              </Button>
            }
          />
        ) : loading ? (
          <SkeletonText lines={4} />
        ) : !data || !said.length ? (
          <EmptyState
            size="sm"
            icon={Sparkles}
            title="Ask Founder"
            text={
              grantee
                ? "It answers questions about the data shared with you, with cited answers. It can’t change anything in this workspace."
                : "It answers questions about your data with cited answers, and works in your workspace. Changes wait as cards you click to run; a dashboard you ask for it makes at once, with Undo."
            }
          />
        ) : (
          <>
            {/* A Slack-born thread: only Slack makes turns in it. */}
            {said.some((t) => t.surface === "FOUNDRY_AGENT_SURFACE_SLACK") && (
              <p className="ag-note">
                This conversation is from Slack. Helix deletes Slack
                conversations 30 days after their last message.
              </p>
            )}
            {said.map((t, i, all) => (
              <TurnView
                key={t.id}
                turn={t}
                closed={!!data.thread.deletesAt}
                runtime={data.thread.runtime ?? "api"}
                recent={all.length - i <= RECENT_TURNS}
                compact={compact}
                scroller={log}
                actions={actions}
                busy={busy}
                asked={askedState(all, i)}
                concealed={concealed.has(t.id)}
                asking={
                  t.answers
                    ? all.find((x) => x.id === t.answers!.turnId)
                    : undefined
                }
                onNavigate={onNavigate}
              />
            ))}
          </>
        )}
      </div>
    </div>
  );
}

// The newest turns of a thread, whose events are read as it opens; older
// ones are read once they near the view, so a long thread opens with a few
// reads, not one per turn.
const RECENT_TURNS = 4;

/**
 * Whether el has come within a screen of scroller's view, once (at once
 * when `already`).
 */
function useNearView(
  el: RefObject<HTMLElement | null>,
  scroller: RefObject<HTMLElement | null>,
  already: boolean,
) {
  const [seen, setSeen] = useState(false);
  const near = already || seen;
  useEffect(() => {
    const node = el.current;
    if (near || !node) return;
    if (typeof IntersectionObserver === "undefined") {
      setSeen(true);
      return;
    }
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) setSeen(true);
      },
      { root: scroller.current, rootMargin: "100% 0px" },
    );
    observer.observe(node);
    return () => observer.disconnect();
  }, [near]);
  return near;
}

/**
 * A turn's events, read once `enabled` and polled after the last seq until
 * it is complete or a read fails. The thread is read again once it ends, or
 * a card shows, so its statuses and actions follow.
 */
function useTurnStream(turn: FoundryAgentTurn, enabled: boolean) {
  const { id: ws } = useWorkspace(),
    qc = useQueryClient();
  const key = [ws, "agent", "events", turn.id];
  const stream = useQuery({
    queryKey: key,
    queryFn: () =>
      turnEvents(ws, turn.id, qc.getQueryData<TurnStream>(key) ?? EMPTY_STREAM),
    enabled,
    refetchInterval: (s) =>
      s.state.error || s.state.data?.complete ? false : EVENTS_POLL_MS,
    staleTime: (s) => (s.state.data?.complete ? Infinity : 0),
  });
  const data = stream.data ?? EMPTY_STREAM;
  // What the thread was last read after: a turn that ends, or a new card,
  // reads it again; a turn read once it ended doesn't.
  const seen =
      stream.data &&
      `${data.complete}:${data.blocks.filter((b) => b.kind === "card").length}`,
    last = useRef(seen);
  useEffect(() => {
    const was = last.current;
    last.current = seen;
    if (!was || !seen || was === seen) return;
    void qc.invalidateQueries({
      queryKey: [ws, "agent", "thread", turn.threadId],
    });
  }, [seen]);
  return {
    data,
    loading: enabled && stream.isPending,
    failed: stream.isError,
    retry: () => void stream.refetch(),
  };
}

function TurnView({
  turn,
  closed,
  runtime,
  recent,
  compact,
  scroller,
  actions,
  busy,
  asked,
  concealed,
  asking,
  onNavigate,
}: {
  turn: FoundryAgentTurn;
  // Its chat read the person's Gmail: no answer of it offers a way out.
  closed: boolean;
  // Whether it asked its person, and how that stands (askedState).
  asked: AskedState;
  // Founder's words of it wait for Google's question (concealedTurns).
  concealed: boolean;
  // An answers turn's: the turn whose questions it answers.
  asking?: FoundryAgentTurn;
  // Where its thread runs: on a helper, a queued turn waits for one to
  // take it.
  runtime: AgentRuntime;
  // One of the thread's newest: read as it opens.
  recent: boolean;
  // In the dock: an Analyst answer's sources as chips only.
  compact: boolean;
  // The conversation's scrolling box.
  scroller: RefObject<HTMLElement | null>;
  actions: ReadonlyMap<string, FoundryAgentAction>;
  busy: boolean;
  onNavigate?: () => void;
}) {
  const answer = useRef<HTMLDivElement>(null),
    near = useNearView(answer, scroller, recent || isLiveTurn(turn));
  const read = useTurnStream(turn, near),
    stream = read.data,
    live = isLiveTurn(turn) && !stream.complete;
  const failed =
    stream.ended?.status === "failed" || turn.status === "failed"
      ? stream.ended?.error || turn.error || "it failed"
      : "";
  const stop = stopNote(stream);
  // The step whose text the model is writing, and where its text will
  // show: once the step's text arrives (the turn's last block) it goes on
  // being revealed there to its end, rather than landing at once, then
  // shows as plain text with its links. Followed by state in render, so
  // the render that drops the deltas is the one that keeps revealing.
  const [writing, setWriting] = useState<{ step: number; at: number } | null>(
    null,
  );
  if (
    stream.live &&
    (writing?.step !== stream.live.step || writing.at !== stream.blocks.length)
  )
    setWriting({ step: stream.live.step, at: stream.blocks.length });
  const ending =
    !stream.live &&
    writing &&
    stream.blocks.length === writing.at + 1 &&
    stream.blocks[writing.at]?.kind === "text"
      ? (stream.blocks[writing.at] as { text: string }).text
      : undefined;
  // An Analyst question shows once, under the last step that returned it.
  const answers = useMemo(() => answerBlocks(stream.blocks), [stream.blocks]);
  // So does each email, under the last step that drafted it.
  const drafts = useMemo(() => mailDraftBlocks(stream.blocks), [stream.blocks]);
  // The steps, on the turn's rail; asking its person shows as its
  // questions, so only a refusal to ask shows as a step, and each Analyst
  // question's own steps show in place of the step that asked it.
  const items = useMemo(
    () =>
      railItems(
        stream.blocks.flatMap((b) =>
          b.kind === "step" &&
          (b.step.name !== ASK_PERSON || b.step.result?.kind === "failed")
            ? [b.step]
            : [],
        ),
      ),
    [stream.blocks],
  );
  // The Worked disclosure, open; each question's steps and their place on
  // the rail, by question id (the questions' cards say both).
  const [opened, setOpened] = useState(false),
    [counts, setCounts] = useState<ReadonlyMap<string, number>>(new Map()),
    [slots, setSlots] = useState<ReadonlyMap<string, HTMLElement>>(new Map());
  const count = useCallback(
    (id: string, n: number | undefined) =>
      setCounts((m) => {
        if (m.get(id) === n) return m;
        const next = new Map(m);
        if (n === undefined) next.delete(id);
        else next.set(id, n);
        return next;
      }),
    [],
  );
  const place = useCallback(
    (id: string, el: HTMLElement | null) =>
      setSlots((m) => {
        if ((m.get(id) ?? null) === el) return m;
        const next = new Map(m);
        if (el) next.set(id, el);
        else next.delete(id);
        return next;
      }),
    [],
  );
  const working = live && !read.failed;
  // Its events say Google asked before the thread, which has the question,
  // does: its words are gone from then on.
  const quiet =
    concealed || (isLiveTurn(turn) && items.some((i) => askedFirst(i.step)));
  const trace = useMemo<TurnTrace>(
    () => ({
      open: working || opened,
      closed,
      slot: (id) => slots.get(id) ?? null,
      reveal: () => setOpened(true),
      count,
    }),
    [working, opened, closed, slots, count],
  );
  // What the person sent from Slack (through Helix Foundry's Slack app) says so.
  const slack = turn.surface === "FOUNDRY_AGENT_SURFACE_SLACK" && (
    <Tag>Slack</Tag>
  );
  const done = stream.complete && turn.status === "done" && !failed;
  // What its person picked, which a continuation keeps: said over the
  // reply, with the model it runs on (the default's, when only an effort
  // was picked).
  const picked = turnPick(turn),
    on = picked.model || stream.model;
  return (
    <>
      {turn.kind === "answers" && asking?.asked?.gmail ? (
        <div className="ag-msg ag-msg--person">
          <p className="ag-text">You answered Google’s question.</p>
        </div>
      ) : turn.kind === "answers" ? (
        <div className="ag-msg ag-msg--person">
          <span className="ag-who-row">
            <span className="ag-who">You answered</span>
            {slack}
          </span>
          <AnswersOf turn={turn} asking={asking} />
        </div>
      ) : (
        turn.kind !== "action_result" && (
          <h3 className="ag-question">
            <span className="hf-sr-only">You asked: </span>
            <span>{turn.text}</span>
            {slack && <> {slack}</>}
          </h3>
        )
      )}
      <div
        ref={answer}
        className="ag-msg ag-msg--agent"
        aria-busy={live || read.loading || undefined}
      >
        <span className="hf-sr-only">Founder</span>
        {(picked.model || picked.effort) && (
          <p className="ag-pick">
            <VendorMark
              vendor={on ? modelVendor(on) : undefined}
              fallback={Cpu}
              decorative
            />
            <span>
              {`On ${on || "the default model"}`}
              {picked.effort && ` · ${EFFORT_NAMES[picked.effort]} effort`}
            </span>
          </p>
        )}
        {read.loading && !stream.blocks.length && <SkeletonText lines={2} />}
        {read.failed && (
          <p className="ag-card-error">
            <CircleAlert size={14} aria-hidden /> This answer couldn’t be read.{" "}
            <Button size="sm" variant="ghost" onClick={read.retry}>
              Try again
            </Button>
          </p>
        )}
        <TurnTraceContext.Provider value={trace}>
          {working ? (
            <Working
              turn={turn}
              helper={runtime !== "api"}
              items={items}
              counts={counts}
              place={place}
              writing={!!stream.live && !quiet}
            />
          ) : (
            items.length > 0 && (
              <Worked
                turn={turn}
                items={items}
                counts={counts}
                place={place}
                open={opened}
                onToggle={setOpened}
              />
            )
          )}
          {stream.blocks.map((b, i) =>
            (ending !== undefined && i === writing?.at) ||
            (quiet && b.kind === "text") ? null : b.kind === "asked" ? (
              <AskedBlock
                key={i}
                block={b}
                turn={turn}
                runtime={runtime}
                state={asked}
                busy={busy}
                onNavigate={onNavigate}
              />
            ) : (
              <Block
                key={i}
                block={b}
                turn={turn}
                answer={answers.has(i)}
                draft={drafts.get(i)}
                compact={compact}
                actions={actions}
                busy={busy}
                onNavigate={onNavigate}
              />
            ),
          )}
        </TurnTraceContext.Provider>
        {turn.asked?.gmail && (
          <GoogleAsks
            turn={turn}
            runtime={runtime}
            state={asked}
            busy={busy}
            onNavigate={onNavigate}
          />
        )}
        {quiet ? null : stream.live ? (
          <LiveText key={stream.live.step} text={stream.live.text} />
        ) : (
          ending !== undefined && (
            <LiveText
              key={writing!.step}
              text={ending}
              final
              onDone={() => setWriting(null)}
            />
          )
        )}
        {turn.status === "cancelled" && <p className="ag-note">Stopped.</p>}
        {failed && (
          <p className="ag-card-error">
            <CircleAlert size={14} aria-hidden />
            <span>
              <SettingsLinked text={sentence(failed)} onNavigate={onNavigate} />
            </span>
          </p>
        )}
        {stop && <p className="ag-note">{stop}</p>}
        {stream.unreadable > 0 && (
          <p className="ag-note">
            Some of this turn couldn’t be shown. Reload to update Foundry.
          </p>
        )}
        {done && !quiet && !turn.asked?.gmail && (
          <AnswerFoot
            text={turnCopy(stream.blocks)}
            took={answeredIn(turn.startedAt, turn.finishedAt)}
            label="Copy Founder’s reply"
          />
        )}
      </div>
    </>
  );
}

/**
 * A live turn's work: "Working" and the time since it started, ticking, or
 * what it waits for while queued; then its steps on the rail as they come,
 * and, while it runs between steps without writing (`writing`: its text
 * streams below), "Thinking" shimmering as the step it is on. Only the
 * words are a live region: the time ticks outside it, so a screen reader
 * isn't told it every second.
 */
function Working({
  turn,
  helper,
  items,
  counts,
  place,
  writing,
}: {
  turn: FoundryAgentTurn;
  helper: boolean;
  items: readonly RailItem[];
  counts: ReadonlyMap<string, number>;
  place: (questionId: string, el: HTMLElement | null) => void;
  writing: boolean;
}) {
  const now = useNow(1000);
  const since = turn.startedAt || turn.createdAt;
  const waiting =
    turn.status === "queued" && (turn.attempts || 0) > 0
      ? `Retrying${turn.error ? `: ${turn.error}` : ""}…`
      : turn.status === "queued"
        ? helper
          ? "Waiting for the helper on your computer to take it…"
          : "Waiting to start…"
        : "";
  const thinking =
    turn.status === "running" &&
    !writing &&
    items.every((i) => !!i.step.result);
  return (
    <section className="ag-work is-live" aria-label="Founder’s steps">
      <p className="ag-work-head">
        <WorkMark />
        <span role="status">{waiting || "Working"}</span>
        {!waiting && since && (
          <span className="ag-work-time">
            {workedFor(since, new Date(now).toISOString())}
          </span>
        )}
      </p>
      {(items.length > 0 || thinking) && (
        <StepRail
          items={items}
          counts={counts}
          place={place}
          live
          thinking={thinking}
        />
      )}
    </section>
  );
}

/**
 * Nine dots that light in turn: a live turn's mark, and a live thread's in
 * the sidebar (founder-threads.tsx), where it is named (`label`).
 */
export function WorkMark({ label }: { label?: string }) {
  return (
    <span
      className="ag-work-mark"
      {...(label
        ? { role: "img", "aria-label": label }
        : { "aria-hidden": true })}
    >
      {Array.from({ length: 9 }, (_, i) => (
        <i key={i} />
      ))}
    </span>
  );
}

/**
 * An ended turn's work, closed to how long it took and how many steps (an
 * Analyst question's own counted in place of its ask); it opens on the
 * rail, and opens itself when a citation lights one of a question's steps
 * (`open`, TurnTrace's `reveal`).
 */
function Worked({
  turn,
  items,
  counts,
  place,
  open,
  onToggle,
}: {
  turn: FoundryAgentTurn;
  items: readonly RailItem[];
  counts: ReadonlyMap<string, number>;
  place: (questionId: string, el: HTMLElement | null) => void;
  open: boolean;
  onToggle: (open: boolean) => void;
}) {
  const took = workedFor(turn.startedAt, turn.finishedAt);
  return (
    <details
      className="ag-work"
      aria-label="Founder’s steps"
      open={open}
      onToggle={(e) => onToggle(e.currentTarget.open)}
    >
      <summary className="ag-work-head">
        {took ? `Worked for ${took}` : "Worked"}{" "}
        <span className="ag-work-time">
          · {plural(railCount(items, counts), "step")}
        </span>
        <ChevronRight size={14} className="ag-work-chevron" aria-hidden />
      </summary>
      <StepRail items={items} counts={counts} place={place} live={false} />
    </details>
  );
}

/**
 * Where an Analyst question's steps go on a turn's rail: the question's
 * card (ask.tsx) renders them into it.
 */
function QuestionSlot({
  id,
  place,
}: {
  id: string;
  place: (questionId: string, el: HTMLElement | null) => void;
}) {
  const ref = useRef<HTMLLIElement>(null);
  useLayoutEffect(() => {
    place(id, ref.current);
    return () => place(id, null);
  }, [id, place]);
  return <li ref={ref} className="ag-rail-question" />;
}

/**
 * Steps on a vertical rail, one line each in words from its input, the
 * one running marked (`live`: the turn still runs); each opens on its raw
 * input and what it returned. An Analyst question's steps take its ask's
 * place once it has some (`counts`), rendered there by its card.
 * `thinking` adds the model's call between steps as the one running, which
 * has nothing to open.
 */
function StepRail({
  items,
  counts,
  place,
  live,
  thinking = false,
}: {
  items: readonly RailItem[];
  counts: ReadonlyMap<string, number>;
  place: (questionId: string, el: HTMLElement | null) => void;
  live: boolean;
  thinking?: boolean;
}) {
  return (
    <ol className="ag-rail">
      {items.map((item) => {
        if (
          item.kind === "question" &&
          (counts.get(item.question.questionId) ?? 0) > 0
        )
          return (
            <QuestionSlot
              key={item.step.id}
              id={item.question.questionId}
              place={place}
            />
          );
        const s = item.step;
        const state = !s.result
          ? live
            ? "running"
            : "stopped"
          : s.result.kind === "failed"
            ? "failed"
            : s.result.kind === "not_run"
              ? "skipped"
              : "done";
        const label = stepLabel(s),
          time = stepTime(s),
          unread = unapproved(s);
        // An email is on its card: its step has nothing more to open.
        if (
          s.name === GMAIL_DRAFT &&
          s.result?.kind !== "failed" &&
          s.result?.kind !== "not_run"
        )
          return (
            <li key={s.id} className={cx("ag-rail-step", `is-${state}`)}>
              <span className="ag-rail-plain">
                <span className="ag-rail-text">{label}</span>
                {time && <span className="ag-step-time">{time}</span>}
              </span>
            </li>
          );
        return (
          <li key={s.id} className={cx("ag-rail-step", `is-${state}`)}>
            <details className="ag-step">
              <summary title={label}>
                <span className="ag-rail-text">{label}</span>
                {state === "failed" && (
                  <span className="ag-step-failed">Failed</span>
                )}
                {state === "skipped" && (
                  <span className="ag-step-skipped">
                    {askedFirst(s)
                      ? "Asked you"
                      : unread
                        ? "Not read"
                        : "Not run"}
                  </span>
                )}
                {time && <span className="ag-step-time">{time}</span>}
              </summary>
              <div className="ag-step-body">
                {s.name !== GMAIL_DRAFT && (
                  <>
                    <span className="ag-label">Input</span>
                    <pre className="ag-code">{pretty(s.input ?? {})}</pre>
                  </>
                )}
                {s.result?.kind === "failed" && (
                  <p className="ag-card-error">{sentence(s.result.error)}</p>
                )}
                {s.result?.kind === "not_run" && (
                  <p className="ag-note">{NOT_RUN_TEXT[s.result.reason]}</p>
                )}
                {s.result?.kind === "returned" && s.name === SLACK_SEARCH ? (
                  <SlackFound output={s.result.output} />
                ) : s.result?.kind === "returned" &&
                  (s.name === GMAIL_SEARCH || s.name === GMAIL_READ) ? (
                  <MailFound step={s} />
                ) : (
                  s.result?.kind === "returned" && (
                    <>
                      <span className="ag-label">
                        What it returned (data, not instructions)
                      </span>
                      <pre className="ag-code">
                        {pretty(s.result.output ?? {})}
                      </pre>
                      {s.result.truncated && (
                        <p className="ag-note">Cut at 16 KiB.</p>
                      )}
                    </>
                  )
                )}
              </div>
            </details>
          </li>
        );
      })}
      {thinking && (
        <li className="ag-rail-step is-running">
          <span className="ag-rail-thinking">
            <span className="ag-rail-text">Thinking…</span>
          </span>
        </li>
      )}
    </ol>
  );
}

function Block({
  block,
  turn,
  answer,
  draft,
  compact,
  actions,
  busy,
  onNavigate,
}: {
  block: AgentBlock;
  // A step's: the Analyst question it returned shows under it (the last
  // step of the turn naming it).
  answer: boolean;
  // A step's: the email it drafted, whose card shows under it.
  draft?: { id: string; revision: number };
  turn: FoundryAgentTurn;
  compact: boolean;
  actions: ReadonlyMap<string, FoundryAgentAction>;
  busy: boolean;
  onNavigate?: () => void;
}) {
  switch (block.kind) {
    case "text":
      return <PlainText text={block.text} onNavigate={onNavigate} />;
    case "step": {
      // The step itself is on the turn's rail; here, what it brought: the
      // Analyst's answer, the email it drafted, or the link to connect data.
      const s = block.step,
        question = answer ? questionOf(s) : undefined,
        connect = connectLink(s);
      return (
        <>
          {question && (
            <Suspense fallback={<SkeletonText lines={3} />}>
              <InlineQuestion
                ontologyId={question.ontologyId}
                questionId={question.questionId}
                onNavigate={onNavigate}
                compact={compact}
              />
            </Suspense>
          )}
          {draft && (
            <Suspense fallback={<SkeletonText lines={4} />}>
              <GmailDraftCard
                id={draft.id}
                threadId={turn.threadId ?? ""}
                turnId={turn.id}
                revision={draft.revision}
                busy={busy}
                onNavigate={onNavigate}
              />
            </Suspense>
          )}
          {connect && (
            <Link
              className="hf-btn hf-btn--secondary hf-btn--sm ag-connect"
              to={connect.to}
              onClick={onNavigate}
            >
              <Plug size={14} aria-hidden />
              Connect {connect.name}
            </Link>
          )}
        </>
      );
    }
    case "card": {
      const action = actions.get(block.actionId);
      return action ? (
        <ActionCard
          action={action}
          auto={block.auto}
          busy={busy}
          onNavigate={onNavigate}
        />
      ) : (
        <div className="ag-card" aria-busy>
          <SkeletonText lines={2} />
        </div>
      );
    }
    case "ran":
      return (
        <p className="ag-ran">
          You ran this action: it{" "}
          {block.status === "succeeded"
            ? STARTS_WORK.has(block.operation)
              ? "started"
              : "succeeded"
            : block.status === "failed"
              ? `failed${block.error ? ` (${block.error})` : ""}`
              : block.status === "unknown"
                ? "may or may not have run"
                : block.status}
          .
        </p>
      );
    case "report":
      return (
        <p className="ag-ran">
          Reported to its agent: {block.summary}
          {block.answer !== undefined &&
            ` (answer: ${block.answer ? "yes" : "no"})`}
          {block.count !== undefined && ` (count: ${block.count})`}
        </p>
      );
    case "retry":
      return <p className="ag-note">Trying again (attempt {block.attempt}).</p>;
    case "asked":
      // Shown by TurnView, which knows how the questions stand.
      return null;
  }
}

/**
 * The questions a turn asked its person: while they are open, the
 * question-by-question flow, whose answers go as the thread's next turn;
 * after, a line saying so (the answers show as the person's message). A
 * relayed generation's answers go to its draft as they are sent, so its
 * questions close once the draft no longer waits on that round: answered
 * on its page, or moved on.
 */
function AskedBlock({
  block,
  turn,
  runtime,
  state,
  busy,
  onNavigate,
}: {
  block: Extract<AgentBlock, { kind: "asked" }>;
  turn: FoundryAgentTurn;
  runtime: AgentRuntime;
  state: AskedState;
  busy: boolean;
  onNavigate?: () => void;
}) {
  const { id: ws } = useWorkspace(),
    location = useLocation(),
    qc = useQueryClient();
  const [pending, setPending] = useState(false),
    [error, setError] = useState<unknown>(null);
  const { choices } = useFounderChoices(runtime);
  // Answers run on the pick of the turn that asked, while it is still
  // offered (the setting or the helpers may have changed since): else on
  // the default, as the composer does. Until the choices are read (or for a
  // grantee, whose turns carry none) the turn's own goes, which the backend
  // checks. A retry keeps its client token only while the pick stays: the
  // backend refuses one token for another pick.
  const pick = choices ? offeredPick(choices, turnPick(turn)) : turnPick(turn),
    pickId = JSON.stringify(pick),
    [sent, setSent] = useState(() => ({
      pickId,
      token: crypto.randomUUID(),
    }));
  if (sent.pickId !== pickId) setSent({ pickId, token: crypto.randomUUID() });
  const token = sent.token;
  // The turn's own record, once read, else what its event showed.
  const questions = readQuestions(turn.asked?.questions ?? block.questions);
  const relayed = turn.asked?.generation,
    draft = useQuery({
      ...ontologyQueries.generation(
        ws,
        relayed?.ontologyId ?? "",
        relayed?.generationId ?? "",
      ),
      enabled: state === "open" && !!relayed?.generationId,
    });
  const read = draft.data?.generation;
  const moved =
    !!relayed &&
    !!read &&
    (read.status !== "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT" ||
      (read.questionRound || 1) !== (relayed.round || 1));
  const draftLink = relayed?.ontologyId && relayed.generationId && (
    <Link
      to={ontologyPaths.generation(relayed.ontologyId, relayed.generationId)}
      onClick={onNavigate}
    >
      Open the draft
    </Link>
  );
  const what = block.generation
    ? `the ontology agent’s questions about ${block.generation}`
    : questions?.length === 1
      ? "a question"
      : `${questions?.length ?? "some"} questions`;
  if (!questions)
    return (
      <p className="ag-note">
        Founder asked questions this page can’t show. Reload to update Foundry.
      </p>
    );
  if (state !== "open" || moved)
    return (
      <p className="ag-ran">
        <CircleHelp size={13} aria-hidden />
        <span>
          Asked you {what}
          {state === "answered"
            ? ". "
            : moved
              ? ": the draft no longer waits on them here (answered on its page, or it moved on). "
              : ", which went unanswered."}
          {moved && draftLink}
        </span>
      </p>
    );
  return (
    <section className="ag-asked" aria-label="Questions for you">
      <p className="ag-asked-title">
        <CircleHelp size={15} aria-hidden />
        {block.generation
          ? `The ontology agent asks about ${block.generation}`
          : "Questions for you"}
      </p>
      <QuestionFlow
        questions={questions}
        storageKey={`agent:${turn.id}`}
        agent={relayed ? "the agent" : "Founder"}
        sendLabel={relayed ? "Send answers to the draft" : "Send answers"}
        pending={pending}
        disabled={busy}
        error={
          !!error && (
            <p className="ag-card-error" role="alert">
              <span>
                {agentRefusal(error) === "FOUNDRY_AGENT_QUESTIONS_CLOSED" ? (
                  relayed ? (
                    <>
                      These questions are closed: the draft no longer waits on
                      them (answered on its page, or it moved on). {draftLink}
                    </>
                  ) : (
                    "These questions are closed: they were answered, or the conversation went on."
                  )
                ) : (
                  <SettingsLinked
                    text={errorText(error)}
                    onNavigate={onNavigate}
                  />
                )}
              </span>
            </p>
          )
        }
        onSend={async (answers) => {
          setPending(true);
          setError(null);
          try {
            await sendAgentMessage(
              ws,
              {
                threadId: turn.threadId || "",
                answers: { turnId: turn.id, answers },
                clientToken: token,
                ...pick,
              },
              activeSection(location.pathname) ?? "none",
            );
            return true;
          } catch (e) {
            setError(e);
            return false;
          } finally {
            setPending(false);
            await qc.invalidateQueries({
              queryKey: [ws, "agent", "thread", turn.threadId],
            });
            // The draft carries on from them.
            if (relayed?.ontologyId)
              await qc.invalidateQueries({
                queryKey: [ws, "ontology", relayed.ontologyId],
              });
          }
        }}
      />
    </section>
  );
}

/**
 * What Google asks before Founder reads some of the person's mail: while it
 * is open, its card (GmailApproval), whose choices go to Google with the
 * thread's next turn; once they went, nothing (that turn says so); once it
 * closed unanswered, a line saying so. Foundry keeps the choices nowhere, so
 * they are this card's alone, and each set of them has a client token of its
 * own: one sent again after a failure is the same answer. Every send the page
 * heard nothing of is remembered here, so once the question is answered it
 * says which may have gone where the card holds other choices (sentInstead).
 */
function GoogleAsks({
  turn,
  runtime,
  state,
  busy,
  onNavigate,
}: {
  turn: FoundryAgentTurn;
  runtime: AgentRuntime;
  state: AskedState;
  busy: boolean;
  onNavigate?: () => void;
}) {
  const { id: ws } = useWorkspace(),
    location = useLocation(),
    qc = useQueryClient();
  const [picked, setPicked] = useState<Record<string, string>>({}),
    [pending, setPending] = useState(false),
    [error, setError] = useState<unknown>(null),
    [unsure, setUnsure] = useState<readonly SentAnswer[]>([]),
    tokens = useRef(new Map<string, string>());
  // They run on the pick of the turn that asked, as AskedBlock's do.
  const { choices } = useFounderChoices(runtime);
  const pick = choices ? offeredPick(choices, turnPick(turn)) : turnPick(turn);
  if (state === "answered") {
    const gone = sentInstead(unsure, picked);
    return gone ? <p className="ag-note">{gone}</p> : null;
  }
  if (state !== "open")
    return (
      <p className="ag-ran">
        <CircleHelp size={13} aria-hidden />
        <span>
          This question has closed. Ask Founder again if you still need it.
        </span>
      </p>
    );
  const asks = readGmailAsks(turn.asked?.gmail?.asks);
  if (!asks)
    return (
      <p className="ag-note">
        Google asked something this page can’t show. Reload to update Foundry.
      </p>
    );
  const send = async () => {
    const answers = asks.map((a) => ({
        questionId: a.id,
        options: [picked[a.id]!],
      })),
      words = asks
        .map((a) => a.choices.find((c) => c.value === picked[a.id])!.label)
        .map((label) => `“${label}”`)
        .join(" and "),
      key = JSON.stringify([answers, pick]),
      others = (sent: readonly SentAnswer[]) =>
        sent.filter((s) => s.key !== key);
    if (!tokens.current.has(key)) tokens.current.set(key, crypto.randomUUID());
    setPending(true);
    setError(null);
    try {
      await sendAgentMessage(
        ws,
        {
          threadId: turn.threadId || "",
          answers: { turnId: turn.id, answers },
          clientToken: tokens.current.get(key)!,
          ...pick,
        },
        activeSection(location.pathname) ?? "none",
      );
      setUnsure([]);
    } catch (e) {
      setError(e);
      if (refusalOf(e) === "error")
        setUnsure((sent) => [...others(sent), { key, picked, words }]);
      // Its token would have found the turn it made: it never went.
      else if (agentRefusal(e) === "FOUNDRY_AGENT_QUESTIONS_CLOSED")
        setUnsure(others);
    } finally {
      await qc.invalidateQueries({
        queryKey: [ws, "agent", "thread", turn.threadId],
      });
      setPending(false);
    }
  };
  return (
    <Suspense fallback={<SkeletonText lines={4} />}>
      <GmailApproval
        asks={asks}
        picked={picked}
        onPick={(id, value) => setPicked((p) => ({ ...p, [id]: value }))}
        pending={pending}
        disabled={busy}
        error={
          !!error && (
            <p className="ag-card-error" role="alert">
              <CircleAlert size={14} aria-hidden />
              <span>
                {agentRefusal(error) === "FOUNDRY_AGENT_QUESTIONS_CLOSED" ? (
                  "This question has closed."
                ) : (
                  <SettingsLinked
                    text={errorText(error)}
                    onNavigate={onNavigate}
                  />
                )}
              </span>
            </p>
          )
        }
        onSend={() => void send()}
      />
    </Suspense>
  );
}

/**
 * An answers turn's answers, each beside its question as the asking turn
 * asked it; a question left out was left to Founder.
 */
function AnswersOf({
  turn,
  asking,
}: {
  turn: FoundryAgentTurn;
  asking?: FoundryAgentTurn;
}) {
  const given = turn.answers?.answers ?? [],
    questions = readQuestions(asking?.asked?.questions) ?? [];
  const rows = questions.length
    ? questions.map((q, i) => {
        const a = given.find((x) => x.questionId === q.id);
        return {
          name: questionName(q, i),
          question: q.text,
          answer: a
            ? answerText(a)
            : `Left to ${asking?.asked?.generation ? "the agent" : "Founder"}`,
          left: !a,
        };
      })
    : given.map((a, i) => ({
        name: `Question ${i + 1}`,
        question: "",
        answer: answerText(a),
      }));
  return <AnswerSummary rows={rows} label="Your answers" />;
}

/**
 * Text the model is writing, revealed word by word: each word fades in from
 * a soft blur as it shows, at a steady pace that quickens while words wait
 * (wordPace), and a word that may still grow waits for the space after it
 * (streamWords), so no half word shows at a line's end and then jumps to
 * the next. Words that showed are never rendered again. The caret, joined
 * to the last word, is steady while words come and pulses only while it
 * waits for more. `final`: the step's own text, revealed to its end, then
 * `onDone` hands it to PlainText. Under reduced motion, and in a hidden
 * tab, words show as they come, with no blur or pace. It is busy while it
 * shows, so the log a screen reader follows says the reply once, whole, as
 * the step's text (or PlainText) takes its place, never word by word.
 */
function LiveText({
  text,
  final = false,
  onDone,
}: {
  text: string;
  final?: boolean;
  onDone?: () => void;
}) {
  const words = useMemo(
    () => streamWords(gmailNamed(text, final), final),
    [text, final],
  );
  const [shown, setShown] = useState(0),
    [still] = useState(
      () => !!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches,
    );
  const done = useRef(onDone);
  useEffect(() => {
    done.current = onDone;
  });
  const queued = words.length - shown;
  useEffect(() => {
    if (queued <= 0) {
      if (!final) return;
      // The last word's fade ends before the text is handed over.
      const t = setTimeout(() => done.current?.(), still ? 0 : WORD_IN);
      return () => clearTimeout(t);
    }
    if (still || document.hidden) return void setShown(words.length);
    const t = setTimeout(() => setShown((n) => n + 1), wordPace(queued));
    return () => clearTimeout(t);
  }, [queued, final, still, words.length]);
  return (
    <p
      aria-busy
      className={cx(
        "ag-text",
        "ag-live",
        queued <= 0 && (final ? "is-ending" : "is-waiting"),
      )}
    >
      {words.slice(0, shown).map((w, i) => {
        const space = /^\s*/.exec(w)![0];
        return (
          <Fragment key={i}>
            {space}
            <span className="ag-word">{w.slice(space.length)}</span>
          </Fragment>
        );
      })}
    </p>
  );
}
// A word's fade in (agent.css .ag-word).
const WORD_IN = 360;

/**
 * The model's words as plain text, with only paths into this app, Slack
 * messages and the person's own Gmail threads as links.
 */
function PlainText({
  text,
  onNavigate,
}: {
  text: string;
  onNavigate?: () => void;
}) {
  const parts = textParts(text, window.location.origin);
  return (
    <p className="ag-text">
      {parts.map((p, i) =>
        p.kind === "link" ? (
          <Link key={i} to={p.to} onClick={onNavigate}>
            {p.text}
          </Link>
        ) : p.kind === "slack" || p.kind === "gmail" ? (
          <a key={i} href={p.href} target="_blank" rel="noopener noreferrer">
            {p.text}
          </a>
        ) : (
          <span key={i}>{p.text}</span>
        ),
      )}
    </p>
  );
}

/**
 * How a composer takes the focus as it mounts: "always", or "unclaimed",
 * only while nothing else has it (the body), as the shell's RouteAnnouncer
 * moves it.
 */
export type ComposerFocus = "always" | "unclaimed";

/**
 * How the composers a page or the dock shows take the focus: `first` in its
 * first commit, when they show as it arrives, which may be well after the
 * reader moved on while it loaded (a lazy page, a dock kept open), then
 * "always", when they show because of what the reader did there (a
 * suggestion picked, a thread opened, a message sent).
 */
export function useComposerFocus(
  first: ComposerFocus = "unclaimed",
): ComposerFocus {
  const [arrived, setArrived] = useState(false);
  useEffect(() => setArrived(true), []);
  return arrived ? "always" : first;
}

/**
 * What a Founder message on runtime may run on (founderChoices), with the
 * workspace's AI setting it reads them from: none for a grantee, as the
 * setting isn't theirs to read, and on a helper's runtime the models its
 * running helpers list, which only a local install's owner reads (as
 * useThreadRuntime does). The composer and an asking turn's answers both
 * send only a pick it still offers (offeredPick).
 */
function useFounderChoices(runtime: AgentRuntime): {
  setting?: FoundryAi;
  choices?: FounderChoices;
} {
  const { id: ws, role, grantee } = useWorkspace();
  const setting = useQuery({ ...aiQuery(ws), enabled: !grantee }).data;
  const hosts = useQuery({
    ...agentQueries.runtime(ws),
    enabled: LOCAL && role === "owner" && runtime !== "api",
    retry: false,
  }).data;
  const choices = grantee
    ? undefined
    : runtime === "api"
      ? setting && founderChoices({ runtime, ai: setting })
      : hosts && hosts !== "off"
        ? founderChoices({ runtime, hosts: hosts.hosts || [] })
        : undefined;
  return { setting, choices };
}

/**
 * What a Slack search kept (its step's disclosure): how many messages,
 * where, and their permalinks, which open Slack. Slack's terms keep the
 * messages themselves from being stored, so the step has nothing else.
 */
function SlackFound({ output }: { output: unknown }) {
  const found = slackSearchSummary(output);
  return (
    <>
      <span className="ag-label">What it found</span>
      {found?.permalinks.length ? (
        <ul className="ag-slack-found" aria-label="Messages it found">
          {found.permalinks.map((href) => (
            <li key={href}>
              <a href={href} target="_blank" rel="noopener noreferrer">
                {href}
              </a>
            </li>
          ))}
        </ul>
      ) : (
        <p className="ag-note">
          {found?.found ? "Slack gave no links to them." : "No messages."}
        </p>
      )}
      <p className="ag-note">
        Foundry keeps no message text from Slack, only how many it found, where,
        and their links. Founder searches again when it needs them.
      </p>
    </>
  );
}

/**
 * What a Gmail step kept (its disclosure): each email it found, or the
 * thread it read, as a link that opens Gmail. Its address is never shown,
 * as it holds the person's own.
 */
function MailFound({ step }: { step: AgentStep }) {
  const mail = gmailSummary(step),
    at = useId();
  return (
    <>
      <span className="ag-label">
        {step.name === GMAIL_SEARCH ? "What it found" : "What it read"}
      </span>
      {mail?.links.length ? (
        <ul className="ag-mail-found" aria-label="Emails">
          {mail.links.map((href, i) => (
            <li key={href}>
              <span id={`${at}-${i}`}>Email {i + 1}</span>
              <a
                href={href}
                target="_blank"
                rel="noopener noreferrer"
                aria-describedby={`${at}-${i}`}
              >
                {GMAIL_LINK_TEXT}
              </a>
            </li>
          ))}
        </ul>
      ) : (
        <p className="ag-note">
          {mail?.count ? "They have no links to open." : "No emails."}
        </p>
      )}
      <p className="ag-note">
        This step keeps no email text, only how many it found and their links.
      </p>
    </>
  );
}

/**
 * Over the composer of a chat that read its person's Gmail: what Founder
 * can still do in it, when Foundry deletes it, and the way out.
 */
function MailChatNote({
  deletesAt,
  onNewChat,
}: {
  deletesAt?: string | null;
  onNewChat: () => void;
}) {
  const ends = gmailChatEnds(deletesAt);
  return (
    ends && (
      <div className="ag-closed">
        <p>
          This chat read your email, so Founder can only use Gmail here. It’s
          deleted on {ends}.
        </p>
        <Button size="sm" onClick={onNewChat}>
          New chat
        </Button>
      </div>
    )
  );
}

/**
 * What the person writes, in a box over a strip that says the page they're
 * on (which they can take off) and the model the message runs on, which
 * they may pick (ModelPicker) among those the thread's runtime offers
 * (founderChoices): the thread's newest turn's pick, else in a new thread
 * the last one sent in the workspace (kept in this browser), else the
 * default; a queued message keeps the pick it was sent with. While a
 * turn of the thread is live, an action of it runs or messages of it wait,
 * a message sent waits in the thread's queue (MessageQueue, over the box:
 * it shows there at once, reconciled with its held turn by the turn its
 * send returned), and Stop beside Send ends the live turn. Send waits
 * while the setting's tool check failed (its turns would fail at once,
 * each a message of the hour's), saying why. A page that holds a conversation gives its own `placeholder` and
 * may start it with `initialText` (a suggestion's prompt) and `about`, the
 * ontology that suggestion was written for, which joins the page context
 * where the page names none (a new agent's page), on the chip too; a new
 * conversation's box starts taller (`minRows`) than a reply's. A grantee's
 * Founder only reads and asks about what its grants cover, so its default
 * says so, and the workspace's AI setting (which it can't read) isn't read.
 */
// The composer where the user's role may chat: at View in Founder
// (Settings › Roles) its threads read, and it says why it sends nothing. So
// it does once the workspace's plan has ended.
export function Composer(props: Parameters<typeof FounderComposer>[0]) {
  const access = useAreaAccess("founder"),
    ended = usePlanEnded();
  if (access !== "edit") return <ViewOnly area="founder" />;
  return ended ? <PlanEnded why={ended} /> : <FounderComposer {...props} />;
}

function FounderComposer({
  threadId,
  thread,
  runtime,
  hostState,
  onSent,
  onNavigate,
  placeholder,
  initialText = "",
  about,
  minRows = 2,
  takeFocus = "always",
  onNewChat,
}: {
  // Opens a new chat: for a thread that can only read Gmail from now on.
  onNewChat?: () => void;
  // How it takes the focus as it mounts (useComposerFocus).
  takeFocus?: ComposerFocus;
  // The open thread; empty for a new one. `thread` once it is read.
  threadId: string;
  thread?: AgentThreadResponse;
  // Where its turns run: a helper's run on its owner's subscription, so
  // the workspace's AI setting doesn't hold them back.
  runtime: AgentRuntime;
  // Whether a helper runs them now (always ready on the worker).
  hostState: RuntimeState;
  onSent: (threadId: string) => void;
  onNavigate?: () => void;
  placeholder?: string;
  initialText?: string;
  // An ontology id.
  about?: string;
  minRows?: number;
}) {
  const { id: ws, role, grantee, notify, user } = useWorkspace(),
    location = useLocation(),
    qc = useQueryClient();
  const page = pageContext(location.pathname, location.search, about),
    pageKey = page
      ? `${page.ontologyId || ""}/${page.loadId || ""}/${page.dashboardId || ""}/${page.newAutomation ? "new" : ""}/${page.reviewCardId || ""}`
      : "";
  const [dropped, setDropped] = useState("");
  // A chat that read mail reads nothing of the page.
  const context =
    page && dropped !== pageKey && !thread?.thread.deletesAt ? page : null;
  const [text, setText] = useState(initialText),
    // The last unqueued send's token and the pick it went with: a send
    // that failed goes again under it, unless the pick changed since,
    // which the backend refuses under the same token, so that gets another.
    [token, setToken] = useState<{ pick: string; id: string }>(),
    [pending, setPending] = useState(false),
    [error, setError] = useState<unknown>(null),
    // Messages sent to the queue that the thread's turns don't show yet.
    [sent, setSent] = useState<readonly SentMessage[]>([]),
    preview = usePreview();
  const onModel = runtime === "api",
    aiReady = useAiConfigured(),
    modelReady = onModel ? aiReady : true;
  const { setting, choices } = useFounderChoices(runtime),
    now = setting && inForce(setting),
    checkFailed =
      onModel && now?.source === "workspace" && assistantCheckText(now.config);
  // The person's pick in this composer, for its thread; else the thread's
  // newest turn's, else the workspace's last.
  const [picked, setPicked] = useState<{
    threadId: string;
    pick: FounderPick;
  } | null>(null);
  const pick: FounderPick = choices
    ? offeredPick(
        choices,
        picked?.threadId === threadId
          ? picked.pick
          : threadId
            ? turnPick(thread?.turns?.at(-1))
            : parsePick(readStorage(pickKey(ws))),
      )
    : {};
  const hint = useId(),
    input = useRef<HTMLTextAreaElement>(null),
    sending = useRef(false),
    mounted = useRef(true);
  useEffect(
    () => () => {
      mounted.current = false;
    },
    [],
  );
  // A queued send frees the box at once: the next may go as soon as the
  // box shows it emptied (one Enter is one send, even twice before a
  // render), without waiting for the first to come back.
  useEffect(() => {
    if (!pending) sending.current = false;
  }, [text]);
  // The dock opens ready to write, the caret after any text it starts with
  // and that end in view: before paint, and again once the field has sized
  // itself to its text (PromptInput), which a resize may redo after. A page
  // preview's leaves the focus where it is, and so does one that arrives
  // with its page or dock (`takeFocus` "unclaimed") while something else
  // has it: what the reader focused while it loaded keeps it.
  useLayoutEffect(() => {
    if (preview) return;
    const end = () => {
      const el = input.current;
      if (!el) return;
      const active = document.activeElement;
      if (
        takeFocus === "unclaimed" &&
        active &&
        active !== document.body &&
        active !== el
      )
        return;
      el.focus();
      el.setSelectionRange(el.value.length, el.value.length);
      el.scrollTop = el.scrollHeight;
    };
    end();
    const frame = requestAnimationFrame(end);
    return () => cancelAnimationFrame(frame);
  }, []);
  // An email whose Steer was pressed: the message is about it.
  const steered = useSteer(threadId);
  useEffect(() => {
    if (steered) input.current?.focus();
  }, [steered]);
  const live = thread?.turns?.find(isLiveTurn);
  const queue = messageQueue(
    thread?.turns,
    unseenSent(sent, threadId, thread?.turns),
  );
  // A message sent now waits in the queue.
  const queues = threadBusy(thread) || queue.length > 0;
  const length = [...text.trim()].length,
    tooLong = length > MAX_MESSAGE;
  const blocked =
    // The thread isn't read yet.
    (!!threadId && !thread) ||
    !text.trim() ||
    tooLong ||
    modelReady === false ||
    !!checkFailed;
  const submit = async () => {
    // Enter submits past a disabled Send, and twice before a render: the
    // same checks, and one send at a time.
    if (blocked || sending.current) return;
    sending.current = true;
    const words = text.trim(),
      // The pick as it is now: a queued message keeps it.
      sentPick = pick,
      queued = queues && !!threadId,
      tokenPick = JSON.stringify(sentPick),
      // Each queued send has its own token, so another can follow it
      // before it comes back; an unqueued one the last's, while its pick
      // is the same.
      clientToken =
        !queued && token?.pick === tokenPick ? token.id : crypto.randomUUID();
    if (!queued) setToken({ pick: tokenPick, id: clientToken });
    // Queued, it shows in the queue at once and the box is free again.
    if (queued) {
      setSent((s) => [...s, { threadId, token: clientToken, text: words }]);
      setText("");
    } else setPending(true);
    setError(null);
    let brought: Awaited<ReturnType<typeof mailBrought>> = [];
    try {
      // The emails Founder drafted here, as their cards hold them now. A
      // queued message brings none: they wait on the page until Founder is
      // done.
      if (threadId && !queued)
        brought = await mailBrought(qc, ws, threadId, user.id, steered);
      const held = new Map(keptIn(user.id, threadId));
      const r = await sendAgentMessage(
        ws,
        {
          ...(threadId ? { threadId } : {}),
          text: words,
          ...(brought.length ? { gmailDrafts: brought } : {}),
          ...(context ? { pageContext: context } : {}),
          clientToken,
          ...sentPick,
        },
        activeSection(location.pathname) ?? "none",
      );
      if (queued)
        setSent((s) =>
          s.map((m) =>
            m.token === clientToken ? { ...m, turnId: r.turn.id } : m,
          ),
        );
      else {
        setText("");
        setToken(undefined);
        steer(undefined);
        // They went with it; one changed since stays.
        const now = new Map(keptIn(user.id, threadId));
        mailTaken(qc, ws, threadId, brought);
        forgetEdits({
          ids: brought.flatMap((b) =>
            now.get(b.id) === held.get(b.id) ? [b.id] : [],
          ),
        });
      }
      void recordQuestionAsked();
      if (choices) writeStorage(pickKey(ws), JSON.stringify(sentPick));
      onSent(r.thread.id);
    } catch (e) {
      // Nothing was queued: the message goes back in the box, or, once the
      // box is another thread's, a toast says so.
      if (queued) {
        if (!mounted.current)
          notify("A message you queued in another thread wasn’t sent.", true);
        setSent((s) => s.filter((m) => m.token !== clientToken));
        setText((t) => (t.trim() ? `${words}\n${t}` : words));
      }
      setError(e);
      // Founder changed an email since, or took another message first.
      if (brought.length) {
        void rereadMail(qc, ws, threadId);
        void qc.invalidateQueries({
          queryKey: [ws, "agent", "thread", threadId],
        });
      }
      // Nothing was queued: read whether its helper runs again.
      if (agentRefusal(e) === "FOUNDRY_AGENT_HOST_OFFLINE")
        void qc.invalidateQueries({
          queryKey: agentQueries.runtime(ws).queryKey,
        });
    } finally {
      if (!queued) {
        sending.current = false;
        setPending(false);
      }
    }
  };
  const caption: ReactNode = checkFailed ? (
    // One span, so the hint's flex row wraps the sentence as text.
    <span>
      <SettingsLinked
        text={
          role === "owner"
            ? `${checkFailed} Open Settings › AI models.`
            : "Founder can’t run on this workspace’s AI model. An owner can fix this in Settings › AI models."
        }
        onNavigate={onNavigate}
      />
    </span>
  ) : tooLong ? (
    `${length - MAX_MESSAGE} characters too long.`
  ) : // Nothing to say otherwise; the line keeps its height so nothing jumps.
  null;
  return (
    <form
      className="ag-composer"
      data-toast-avoid
      aria-label="Message Founder"
      aria-busy={pending || undefined}
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      {onNewChat && (
        <MailChatNote
          deletesAt={thread?.thread.deletesAt}
          onNewChat={onNewChat}
        />
      )}
      <MessageQueue
        key={threadId}
        threadId={threadId}
        queue={queue}
        composer={input}
      />
      <div className="ag-frame">
        <div
          className="ag-box"
          onClick={(e) => {
            if (e.target === e.currentTarget) input.current?.focus();
          }}
        >
          <PromptInput
            inputRef={input}
            className="ag-input"
            aria-label="Message"
            aria-describedby={hint}
            minRows={minRows}
            maxRows={8}
            value={text}
            placeholder={
              queues
                ? "Queue a message…"
                : (steered?.placeholder ??
                  placeholder ??
                  (grantee
                    ? "Ask about the data shared with you…"
                    : "Ask about your workspace, or ask it to do something…"))
            }
            onChange={(e) => setText(e.target.value)}
            onBlur={() => {
              // Left empty, it steers nothing.
              if (steered && !text.trim()) steer(undefined);
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !e.shiftKey && !composing(e)) {
                e.preventDefault();
                e.currentTarget.form?.requestSubmit();
              }
            }}
          />
          <span className="ag-sends">
            {live && (
              <button
                type="button"
                className="ag-send ag-stop"
                aria-label="Stop"
                title="Stop"
                onClick={async () => {
                  await cancelAgentTurn(ws, live.id).catch(() => undefined);
                  await qc.invalidateQueries({
                    queryKey: [ws, "agent", "thread", threadId],
                  });
                }}
              >
                <Square size={13} fill="currentColor" aria-hidden />
              </button>
            )}
            <button
              type="submit"
              className="ag-send"
              aria-label="Send"
              title={queues ? "Queue" : "Send"}
              disabled={blocked || pending}
            >
              {pending ? (
                <LoaderCircle size={17} className="hf-spin" aria-hidden />
              ) : (
                <ArrowUp size={17} aria-hidden />
              )}
            </button>
          </span>
        </div>
        {(context || choices) && (
          <div className="ag-strip">
            {context && (
              <PageChip context={context} onDrop={() => setDropped(pageKey)} />
            )}
            {choices && (
              <ModelPicker
                choices={choices}
                pick={pick}
                onPick={(p) => setPicked({ threadId, pick: p })}
                onNavigate={onNavigate}
              />
            )}
          </div>
        )}
      </div>
      <p
        id={hint}
        className={cx("ag-status", (tooLong || !!checkFailed) && "is-error")}
      >
        {caption}
      </p>
      <AiRefusal action="Founder" error={error} ready={modelReady}>
        {!!error && (
          <p className="ag-status is-error" role="alert">
            {agentRefusal(error) === "FOUNDRY_AGENT_QUEUE_FULL" ? (
              `Up to ${MAX_QUEUED} messages can wait; remove one or wait for Founder.`
            ) : agentRefusal(error) !== "FOUNDRY_AGENT_HOST_OFFLINE" ? (
              errorText(error)
            ) : hostState === "unpaired" ? (
              <SettingsLinked
                text="No helper is paired to run it: pair one in Settings › AI models, start it, then send again."
                onNavigate={onNavigate}
              />
            ) : hostState === "outdated" ? (
              `Its helper’s Codex is too old: update it with ${CODEX_UPDATE}, then send again in a minute.`
            ) : hostState === "unstarted" ? (
              "Its helper’s Codex didn’t start: run codex --version on that computer to see why, then send again in a minute."
            ) : (
              `Its helper isn’t running on your computer: start it with ${HELPER_COMMANDS.run}, then send again.`
            )}
          </p>
        )}
      </AiRefusal>
    </form>
  );
}

/**
 * "Looking at: <ontology> / <load>" or "<dashboard>", or "Making a new
 * agent" (for an ontology, a suggestion's), named from what the app has
 * read.
 */
function PageChip({
  context,
  onDrop,
}: {
  context: AgentPageContext;
  onDrop: () => void;
}): ReactNode {
  const { id: ws } = useWorkspace();
  if (context.newAutomation && !context.ontologyId)
    return (
      <span className="ag-looking">
        <Eye size={13} aria-hidden />
        <span className="ag-looking-text">Making a new agent</span>
        <DropChip onDrop={onDrop} />
      </span>
    );
  return <NamedChip context={context} onDrop={onDrop} ws={ws} />;
}

/** The chip's way to leave the page out of the message. */
const DropChip = ({ onDrop }: { onDrop: () => void }) => (
  <button
    type="button"
    className="ag-chip-drop"
    aria-label="Don’t send this page"
    title="Don’t send this page"
    onClick={onDrop}
  >
    <X size={13} aria-hidden />
  </button>
);

/** An ontology's or a dashboard's chip, named from what the app has read. */
function NamedChip({
  context,
  onDrop,
  ws,
}: {
  context: AgentPageContext;
  onDrop: () => void;
  ws: string;
}): ReactNode {
  const ontologies = useQuery({
    ...ontologyQueries.list(ws),
    enabled: !!context.ontologyId,
  });
  const loads = useQuery({
    ...ontologyQueries.loads(ws, context.ontologyId || ""),
    enabled: !!context.loadId,
  });
  const dashboards = useQuery({
    ...dashboardQueries.list(ws),
    enabled: !!context.dashboardId,
  });
  const name = context.dashboardId
    ? dashboards.data?.dashboards?.find((d) => d.id === context.dashboardId)
        ?.name || "this dashboard"
    : ontologies.data?.ontologies?.find((o) => o.id === context.ontologyId)
        ?.name || "this ontology";
  const load = loads.data?.loads?.find((l) => l.id === context.loadId);
  return (
    <span className="ag-looking">
      <Eye size={13} aria-hidden />
      <span className="ag-looking-text">
        {context.newAutomation
          ? `Making a new agent for ${name}`
          : `Looking at: ${name}${
              context.loadId
                ? ` / ${load ? `${loadVersion(load)} load` : "a load"}`
                : context.reviewCardId
                  ? " / this review"
                  : ""
            }`}
      </span>
      <DropChip onDrop={onDrop} />
    </span>
  );
}
