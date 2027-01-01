import "./ask.css";
import {
  Fragment,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from "react";
import { createPortal } from "react-dom";
import { useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowDown,
  ArrowUp,
  Ban,
  Boxes,
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Circle,
  CornerDownRight,
  CircleAlert,
  FileQuestion,
  Gauge,
  LoaderCircle,
  SearchX,
  Sparkles,
  SquarePen,
  CircleStop,
  X,
} from "lucide-react";
import { FOUNDER, SELF_HOSTED, SHOWS_COST } from "../../../shared/deployment";
import type { EntityRef } from "../../../shared/foundry-read";
import type {
  AskQuestionRequest,
  AskScopeRecord,
  FoundryQuestion,
  FoundryQuestionScope,
  ListQuestionsResponse,
  QuestionBudget,
} from "../../../shared/wfe";
import {
  Button,
  ButtonLink,
  Dialog,
  DropdownMenu,
  EmptyState,
  MenuItem,
  MenuLabel,
  MenuSeparator,
  Skeleton,
  SkeletonText,
  Tag,
  cx,
  formatDate,
  RelativeTime,
  plural,
  useMedia,
  useTitle,
  formatKeys,
} from "../../kit";
import { errorText } from "../../api";
import { paths } from "../../paths";
import { canManage, composing, useWorkspace } from "../../ui";
import { AnswerRating } from "./answer-rating";
import { trackEvent } from "../../analytics";
import { connectorsQuery } from "../data/data-api";
import {
  documentSetQueries,
  useDocumentLookup,
} from "../documents/documents-api";
import { formatUsd } from "../documents/model";
import { parseEntityId } from "../explore/model";
import { readQueries } from "../explore/reads";
import {
  useGraphReader,
  useReadAccess,
  useReadsPart,
} from "../explore/graph-reader";
import { PartNote, ReadSubgraphs } from "../explore/part-note";
import type { Naming } from "../explore/naming";
import { useNaming } from "../explore/use-naming";
import {
  AiRefusal,
  SettingsLinked,
  useAiConfigured,
} from "../workspace/ai-gate";
import {
  AFTER_AS_OF_DATE_LABEL,
  CANNOT_ANSWER_LABELS,
  EMPTY_STREAM,
  PART_UNCOVERED_LABEL,
  MAX_QUESTION,
  answerCopy,
  answerView,
  answeredIn,
  askSuggestions,
  askView,
  budgetStop,
  citationHref,
  citationText,
  citedEntities,
  draftGoal,
  gapDraft,
  graphQuery,
  groupCites,
  isEnding,
  isLiveQuestion,
  knownOf,
  notFoundIn,
  queryText,
  questionFocus,
  questionValidAt,
  questionView,
  reduceEvents,
  refusalText,
  resultLabel,
  resultText,
  scopeLine,
  scopeOptions,
  scopeRequest,
  readNames,
  scopeTags,
  searchRest,
  searchRestRequest,
  sourceCard,
  stepHeading,
  stepInput,
  threadScope,
  todayUtc,
  workedFor,
  threadsOf,
  type AnswerPart,
  type AskStep,
  type AskStream,
  type AskSuggestion,
  type CitationContext,
  type QuestionView,
  type ScopeChoice,
  type ScopeOption,
} from "./ask-model";
import {
  LoadNotice,
  LoadPicker,
  NotShared,
  NothingLoaded,
  useLoadSelection,
} from "./load-selection";
import {
  generationKind,
  generationPicks,
  loadVersion,
  withLoad,
} from "./model";
import { Callout } from "./parts";
import { ProductionCard } from "./production";
import {
  POLL_MS,
  askQuestion,
  cancelQuestion,
  moreQuestions,
  ontologyQueries,
  questionEvents,
  questionQueries,
} from "./queries";
import { PromptInput } from "../agent/prompt-input";
import { useTurnTrace } from "../agent/turn-trace";
import {
  AnswerFoot,
  CiteChip,
  SourceCards,
  type CitedSource,
} from "./ask-sources";
import { AskThreads, ShowMore } from "./ask-threads";
import { AskVisual } from "./ask-visual";
import { drawable, placeVisuals, visualPlan } from "./ask-visuals";
import { PinVisual } from "../dashboards/pin-visual";
import { OntologyPicker, ontologyName, useOntology } from "./scope";
import { useSources } from "./sources";
import { Ticked } from "./reload";
import { scopeReloadNotes } from "./reload-model";
import { recordQuestionAsked } from "../../shell/star-prompt";
import { PlanEnded, usePlanEnded } from "../workspace/plan-ended";
import { useAreaAccess, ViewOnly } from "../workspace/roles-access";

// /ask/:ontologyId: questions about a load, answered by the
// ontology agent's read-only query agent, laid out as a
// chat app is and as helix-foundry's Analyst chat: the threads in the
// shell's sidebar under its sections (ask-threads.tsx); here, a slim bar with
// the thread's title and the Ontology and Load pickers, then a thread as a conversation
// in one centred column: each question as a bubble, then the reply, its
// trace: closed, one line (the step it is on while it runs, how long it
// worked once it ended) that opens on its numbered steps as they stream,
// each a tool call: the tool's name, its
// input in words (a query as a readable path) and what it returned, which
// opens on its Input (the query, a graph query's code, or its arguments)
// and Output (a query's result as a table or chart); once it ends, the query as the agent ran it, entity ids resolved; a
// refused answer says why, for a person) and its answer: the model's
// blocks as plain text with numbered citation chips that open the entity,
// fact, derived fact, table row, document span or rule break they cite, or
// light the step whose result they cite. The conversation follows the newest answer unless scrolled
// up, and the follow-up composer stays pinned under it. A new thread asks
// what the user wants to know, its composer centred, with the draft's
// competency questions as suggestions, which a click asks, when nothing
// has been asked yet or its version is already read.
// An answer's visuals (contract 3.11.0) follow the blocks the model put
// them after: query results drawn from the output the engine recorded
// (ask-visual.tsx), and each query step has its Result the same way (the
// read of what the load holds and a graph query have only their summary:
// their events carry no result). Lists leave outputs out, so an answered
// question near the view, or a step's Result opened, reads its question
// once with them.
// Nothing the model writes renders as a link, an image or HTML. The entity
// page's "Ask about this" opens the same flow in a drawer (AskDrawer).
// Where the build has Founder, everyone (a grantee read-only) gets Founder's
// page here instead (founder-page.tsx, which reuses ChatBar and ThreadView);
// this page is the fallback for a build without Founder, or while the WFE
// has Founder off.

// The page's name: the Analyst's on a build without Founder; on a build
// with Founder (the WFE has it off), never the Analyst, a name people no
// longer see there.
const PAGE = FOUNDER ? "Questions" : "Analyst";

const askable = (status?: string) => status === "ready" || status === "partial";
// How close to the end of the conversation counts as at its newest answer.
const NEAR = 72;

/** The `?focus=` entity id as the ref a question carries. */
function focusOf(param: string | null): EntityRef | undefined {
  const e = param ? parseEntityId(param) : undefined;
  return e && { type: e.type, id: "key" in e ? e.key : e.name };
}

/**
 * Where the Analyst's questions of a load may read: the subgraphs of the
 * version the load is read at (`names`, in name order; empty for a version
 * without them; for one who reads part of the load through grants, those
 * its subgraph grants give anything of, which they pick among as anyone
 * picks, so a thread they picked in keeps its pick), and the control's choices
 * (scopeOptions: none while the names are read, for a version without
 * subgraphs, and while choosing them is off, so no control).
 */
export type ScopeSetup = {
  names: readonly string[];
  options: ScopeOption[];
  // The names are known, or there is no control to wait for.
  settled: boolean;
};

/**
 * The scope control's setup for questions about the load read at
 * `versionId`. The names come from the version's row of the versions list,
 * else from the version itself: one past the list's 100, and every
 * grantee's, who may read only the load's version (projected, for one who
 * reads part of it). Nothing is read while choosing subgraphs is off.
 * While the loads list is read (`loadPending`), which load is asked isn't
 * known yet, so neither are its names: the setup isn't settled, and a
 * `?subgraph=` link opened afresh waits for them rather than being dropped.
 */
function useScopeSetup(versionId: string, loadPending: boolean): ScopeSetup {
  const { id: ws, grantee } = useWorkspace(),
    { id: o, ontology } = useOntology();
  const on = !!ontology.subgraphScopes && !!versionId;
  const list = useQuery({
    ...ontologyQueries.versions(ws, o),
    enabled: on && !grantee,
  });
  const row = list.data?.versions?.find((v) => v.id === versionId);
  const own = useQuery({
    ...ontologyQueries.version(ws, o, versionId),
    enabled: on && (grantee || (list.isSuccess && !row) || list.isError),
  });
  const version = row ?? own.data?.version;
  const names = useMemo(
    () => (version?.subgraphs || []).map((s) => s.name),
    [version],
  );
  return useMemo(
    () => ({
      names,
      options: version ? scopeOptions(names, !!ontology.subgraphScopes) : [],
      settled:
        !ontology.subgraphScopes ||
        (!loadPending && (!versionId || !!version || own.isError)),
    }),
    [
      names,
      version,
      ontology.subgraphScopes,
      loadPending,
      versionId,
      own.isError,
    ],
  );
}

/** A new thread's scope until the asker chooses: it routes. */
const AUTO: ScopeChoice = { kind: "auto" };

/** Whether two choices are the same scope. */
const sameChoice = (a: ScopeChoice, b: ScopeChoice) =>
  a.kind === b.kind &&
  (a.kind !== "pick" ||
    (b.kind === "pick" && a.subgraphs.join("\0") === b.subgraphs.join("\0")));

/** `choice` when the control offers it, else null. */
const offered = (
  choice: ScopeChoice | null,
  scope: ScopeSetup,
): ScopeChoice | null =>
  choice && scope.options.some((o) => sameChoice(o.choice, choice))
    ? choice
    : null;

/**
 * The pick `?subgraph=<name>` preselects (a subgraph's Ask about it), once
 * the control offers it. A name it doesn't offer (the version lacks it, the
 * asker can't pick, or there is no control) is taken out of the URL with a
 * `replace`, as useSubgraphParam does; while the names are read it waits.
 */
function useSubgraphPreset(scope: ScopeSetup): ScopeChoice | undefined {
  const [params, setParams] = useSearchParams();
  const raw = params.get("subgraph");
  const preset = scope.options.find(
    (o) => o.choice.kind === "pick" && o.choice.subgraphs[0] === raw,
  )?.choice;
  const stray = raw !== null && scope.settled && !preset;
  useEffect(() => {
    if (stray)
      setParams(
        (p) => {
          const next = new URLSearchParams(p);
          next.delete("subgraph");
          return next;
        },
        { replace: true },
      );
  }, [stray]);
  return preset;
}

/**
 * The scope control in the conversation's bar: what the next question reads
 * (`value`), and the choices: Auto, All subgraphs, then each subgraph alone
 * under Only. Nothing when there are no choices. Choosing another reports
 * its kind (analyst_scope_chosen), never the subgraphs it names.
 */
function ScopeControl({
  options,
  value,
  onChange,
}: {
  options: readonly ScopeOption[];
  value: ScopeChoice | null;
  onChange: (choice: ScopeChoice) => void;
}) {
  if (!options.length || !value) return null;
  const line = scopeLine(value);
  const item = (o: ScopeOption) => (
    <MenuItem
      key={o.label}
      checked={sameChoice(o.choice, value)}
      onSelect={() => {
        if (!sameChoice(o.choice, value))
          trackEvent("analyst_scope_chosen", { scope: o.choice.kind });
        onChange(o.choice);
      }}
    >
      {o.label}
    </MenuItem>
  );
  const only = options.filter((o) => o.group === "Only");
  return (
    <DropdownMenu
      label={`Subgraphs: ${line}`}
      align="end"
      className="ak-scope-control"
      triggerClassName="hf-btn hf-btn--secondary hf-btn--sm"
      trigger={
        <>
          <Boxes size={14} aria-hidden />
          <span className="ak-scope-value">{line}</span>
          <ChevronDown size={14} aria-hidden />
        </>
      }
    >
      {options.filter((o) => o.group !== "Only").map(item)}
      {only.length > 0 && (
        <>
          <MenuSeparator />
          <MenuLabel>Only</MenuLabel>
          {only.map(item)}
        </>
      )}
    </DropdownMenu>
  );
}

export function AskPage() {
  const { id: ws, grantee } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    access = useReadAccess();
  const [params, setParams] = useSearchParams();
  const focus = focusOf(params.get("focus"));
  // The day a new thread is answered as of; empty for now. Its follow-ups
  // keep it (ThreadView).
  const [asOf, setAsOf] = useState("");
  // The question being asked, shown at once in the heading's place until
  // its thread opens.
  const [sending, setSending] = useState<string | null>(null);
  const selection = useLoadSelection();
  const list = useQuery({
    ...questionQueries.list(ws, o),
    enabled: access !== "none",
  });
  const threads = threadsOf(list.data?.questions || []);
  const load =
    selection.choice.kind === "load" ? selection.choice.load : undefined;
  // A narrow screen has no panel beside the page: it shows the threads
  // until one (or a new one) is chosen.
  const view = askView(
    params,
    useMedia("(max-width: 800px)"),
    list.data ? threads.length : undefined,
  );
  // The version the load holds names its suggestions. A version can be
  // large: it is read for them only while nobody has asked anything yet,
  // else only if a page already read it.
  const version = useQuery({
    ...ontologyQueries.version(ws, o, load?.versionId || ""),
    enabled: !!load?.versionId && list.data !== undefined && !threads.length,
  }).data?.version;
  // Where a question of a version with subgraphs reads: the control's
  // choices, and a new thread's choice, preselected by `?subgraph=`.
  const scope = useScopeSetup(load?.versionId || "", selection.pending);
  const [picked, setChosen] = useState<ScopeChoice | null>(null);
  // A choice the load's version can't take (another load was chosen since)
  // is no choice.
  const chosen = offered(picked, scope),
    preset = useSubgraphPreset(scope),
    ended = usePlanEnded();
  const choice = chosen ?? preset ?? AUTO;
  const suggestions = useMemo(
    () => askSuggestions(version, scope.options.length ? choice : undefined),
    [version, scope.options.length, choice],
  );
  useTitle(view.kind === "thread" ? undefined : PAGE);
  const setThread = (id: string) =>
    setParams(
      (p) => {
        const next = new URLSearchParams(p);
        next.delete("focus");
        next.delete("new");
        next.delete("subgraph");
        if (id) next.set("thread", id);
        else next.delete("thread");
        return next;
      },
      { replace: false },
    );
  // Through source grants, Ask asks the one load they cover: the Load
  // picker hides itself.
  const picker = (
    <>
      <OntologyPicker ontologyId={o} to={paths.ask} />
      <LoadPicker selection={selection} />
    </>
  );
  if (access === "none")
    return (
      <div className="ak-chat">
        <ChatBar title={PAGE}>{picker}</ChatBar>
        <div className="ak-scroll ak-chat--empty">
          <NotShared />
        </div>
      </div>
    );
  // Through grants, the WFE reads the load: the database isn't the user's
  // to name (a grantee isn't sent it).
  if (!ontology.tenantId && access === "database")
    return (
      <div className="ak-chat">
        <ChatBar title={PAGE}>{picker}</ChatBar>
        <div className="ak-scroll ak-chat--empty">
          <EmptyState
            icon={Ban}
            title="You can’t read this ontology’s database"
            text="Questions read the database a load wrote; ask someone who manages its project for access."
          />
        </div>
      </div>
    );
  if (view.kind === "threads")
    return (
      <div className="ak-chat">
        <ChatBar title={PAGE}>{picker}</ChatBar>
        <div className="ak-scroll">
          <AskThreads />
        </div>
      </div>
    );
  if (view.kind === "thread")
    return (
      <ThreadView
        key={view.id}
        thread={view.id}
        title={threads.find((t) => t.id === view.id)?.questions[0]?.question}
        load={load}
        budget={list.data?.budget}
        picker={picker}
        scope={scope}
        notice={
          <>
            <PartNote />
            <LoadNotice selection={selection} />
          </>
        }
        onBack={() => setThread("")}
      />
    );
  if (selection.choice.kind === "none" && !selection.pending)
    return (
      <div className="ak-chat">
        <ChatBar
          title={PAGE}
          onBack={threads.length > 0 ? () => setThread("") : undefined}
        >
          {picker}
        </ChatBar>
        <div className="ak-scroll ak-chat--empty">
          <NothingLoaded purpose="ask about its entities and facts" />
        </div>
      </div>
    );
  return (
    <div className="ak-chat">
      <ChatBar
        onBack={threads.length > 0 ? () => setThread("") : undefined}
        scope={
          <ScopeControl
            options={scope.options}
            value={choice}
            onChange={setChosen}
          />
        }
      >
        {picker}
        {/* A grantee asks through its grants, which the engine reads nothing as of a date through. */}
        {!grantee && <AsOfPicker value={asOf} onChange={setAsOf} />}
      </ChatBar>
      <div className="ak-scroll">
        <div className="ak-start">
          <LoadNotice selection={selection} />
          {sending ? (
            <PendingQuestion
              question={sending}
              focus={focus}
              validAt={(!grantee && asOf) || undefined}
            />
          ) : (
            <h1 className={ended ? "hf-sr-only" : "ak-hello"}>
              What do you want to know about {ontologyName(ontology)}?
            </h1>
          )}
          <PartNote />
          <Composer
            load={load}
            focus={focus}
            validAt={(!grantee && asOf) || undefined}
            scope={
              scope.options.length
                ? scopeRequest(choice, chosen !== null || !!preset)
                : undefined
            }
            suggestions={sending ? [] : suggestions}
            onSending={setSending}
            onAsked={(q) => {
              setSending(null);
              // The choice was this thread's: the next new thread routes
              // until its asker chooses, as a follow-up's choice clears.
              setChosen(null);
              setThread(q.threadId || q.id);
            }}
          />
        </div>
      </div>
    </div>
  );
}

/**
 * The day a new thread is answered as of, in the bar beside the Load picker:
 * empty is now, and no later day than today (UTC) can be chosen.
 */
function AsOfPicker({
  value,
  onChange,
}: {
  value: string;
  onChange: (day: string) => void;
}) {
  return (
    <label
      className="hf-filter-select ak-as-of"
      title="Answer as of this date: reads that can only show the load as it is now are left out. Empty answers as of now."
    >
      <span>As of</span>
      <input
        type="date"
        aria-label="Answer as of"
        value={value}
        max={todayUtc()}
        onChange={(e) => onChange(e.target.value)}
      />
    </label>
  );
}

/**
 * The conversation's slim bar: on a narrow screen, where the threads are a
 * page of their own, the way back; the thread's title, and a tag after it
 * (Founder's page marks an Analyst thread so); and the Ontology and Load
 * pickers, then the scope control (`scope`, a slot only the Analyst's page
 * fills: Founder's composer has none). Getting started's card hangs under it
 * (a local install has no Helix MCP, so no card). Founder's page has it too.
 */
export function ChatBar({
  title,
  tag,
  onBack,
  scope,
  children,
}: {
  title?: string;
  tag?: string;
  onBack?: () => void;
  scope?: ReactNode;
  children: ReactNode;
}) {
  // Its prompt has an agent read the database: not for who reads through grants.
  const reads = useReadAccess(),
    { ontology } = useOntology();
  return (
    <>
      <header className="ak-bar">
        {onBack && (
          <Button
            size="sm"
            variant="ghost"
            icon={ChevronLeft}
            className="ak-back"
            onClick={onBack}
          >
            Threads
          </Button>
        )}
        {title ? (
          <h1 className="ak-bar-title" title={title}>
            {title}
          </h1>
        ) : (
          <span className="ak-bar-title" />
        )}
        {tag && <Tag>{tag}</Tag>}
        <ReadSubgraphs ontology={ontology} />
        {children}
        {scope}
      </header>
      {!SELF_HOSTED && reads === "database" && <ProductionCard />}
    </>
  );
}

export type Load =
  | { id: string; status?: string; version?: string; current?: boolean }
  | undefined;

/**
 * A thread's questions, oldest first, following the newest answer unless
 * scrolled up, and the follow-up composer pinned under them. `readOnly`
 * (Founder's page, for an Analyst thread from before it): no composer, but
 * a note that Founder goes on from here, with New chat. `scope` (only the
 * Analyst's page passes it): the scope control in the bar, whose value is
 * what the next question reads (threadScope) until the asker changes it,
 * and Search the rest on the questions that offer it, sent as the
 * follow-up composer sends, so a refusal shows under it.
 */
export function ThreadView({
  thread,
  title,
  load,
  budget,
  picker,
  notice,
  onBack,
  scope,
  readOnly = false,
}: {
  thread: string;
  // Its title as the page's list has it, while the thread is read.
  title?: string;
  load: Load;
  budget?: QuestionBudget | null;
  picker: ReactNode;
  notice: ReactNode;
  onBack: () => void;
  scope?: ScopeSetup;
  readOnly?: boolean;
}) {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology(),
    [params] = useSearchParams();
  const qc = useQueryClient(),
    list = useQuery(questionQueries.list(ws, o, thread));
  const questions = threadsOf(list.data?.questions || [])[0]?.questions || [];
  const first = questions[0],
    last = questions[questions.length - 1];
  // The follow-up's scope: as the thread left it, until the asker changes
  // it; each question sent (Search the rest's too) clears the change.
  const asker = useAsker();
  const [picked, setChosen] = useState<ScopeChoice | null>(null);
  const chosen = scope ? offered(picked, scope) : null;
  const inherited = scope?.options.length
    ? threadScope(questions, scope.names)
    : null;
  const choice = chosen ?? inherited;
  const control = scope && (
    <ScopeControl options={scope.options} value={choice} onChange={setChosen} />
  );
  // A thread is answered as of its questions' day: follow-ups keep it.
  const validAt = questionValidAt(last);
  const tag = readOnly
    ? "Earlier question"
    : validAt
      ? `As of ${formatDate(validAt, false)}`
      : undefined;
  useTitle(first?.question);
  // A narrow screen's way back to the threads; Founder's page has none (its
  // threads are in the sidebar's drawer).
  const back = readOnly ? undefined : onBack;
  // The conversation follows its end until the reader scrolls up, and
  // again once they are back at it: content growing under a scroll the
  // page made is not the reader leaving.
  const scroller = useRef<HTMLDivElement>(null),
    log = useRef<HTMLDivElement>(null),
    stick = useRef(true),
    top = useRef(0),
    [away, setAway] = useState(false);
  // A follow-up being asked shows at the end at once, until the list holds
  // it (its id, once asked).
  const [sending, setSending] = useState<{
    question: string;
    id?: string;
  } | null>(null);
  const pending =
    sending && !questions.some((q) => q.id === sending.id) ? sending : null;
  const toEnd = (smooth = false) =>
    scroller.current?.scrollTo({
      top: scroller.current.scrollHeight,
      behavior: smooth ? "smooth" : "auto",
    });
  const fromEnd = (el: HTMLElement) =>
    el.scrollHeight - el.scrollTop - el.clientHeight;
  // Steps stream in and answers arrive: the end stays in view while the
  // reader is there, as does a window or composer resized.
  const shown = questions.length > 0;
  useLayoutEffect(() => {
    if (!shown) return;
    toEnd();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (stick.current) toEnd();
      else setAway(fromEnd(scroller.current!) >= NEAR);
    });
    observer.observe(log.current!);
    observer.observe(scroller.current!);
    return () => observer.disconnect();
  }, [shown]);
  if (!first || !last)
    return (
      <div className="ak-chat" aria-busy={list.isPending || undefined}>
        <ChatBar
          title={list.isPending ? title : undefined}
          tag={tag}
          onBack={back}
          scope={list.isPending ? undefined : control}
        >
          {picker}
        </ChatBar>
        {list.isPending ? (
          <div className="ak-scroll">
            <div className="ak-log">
              <SkeletonText lines={6} />
            </div>
          </div>
        ) : (
          <div className="ak-scroll ak-chat--empty">
            <EmptyState
              icon={SearchX}
              title={
                list.isError ? "Couldn’t read this thread" : "No such thread"
              }
              text={errorText(list.error)}
              action={
                <Button onClick={onBack}>
                  {readOnly ? "Back to Founder" : "New thread"}
                </Button>
              }
            />
          </div>
        )}
      </div>
    );
  return (
    <div className="ak-chat">
      <ChatBar
        title={first.question || "Thread"}
        tag={tag}
        onBack={back}
        scope={readOnly ? undefined : control}
      >
        {picker}
      </ChatBar>
      <div
        className="ak-scroll"
        ref={scroller}
        onScroll={(e) => {
          const el = e.currentTarget,
            near = fromEnd(el) < NEAR;
          if (near) stick.current = true;
          else if (el.scrollTop < top.current) stick.current = false;
          top.current = el.scrollTop;
          setAway(!stick.current);
        }}
      >
        <div
          className="ak-log"
          ref={log}
          onClick={(e) => {
            // A disclosure or step the reader opens or closes stays where
            // it is; the trace opening keeps following its steps.
            if (
              (e.target as Element).closest(
                "summary, .ak-call-head[aria-expanded]",
              )
            )
              stick.current = false;
          }}
        >
          {notice}
          {list.data?.nextPageToken && (
            <ShowMore
              read={() => {
                // What it adds goes above: the end isn't followed to.
                stick.current = false;
                return moreQuestions(qc, ws, o, thread);
              }}
            >
              Show earlier questions
            </ShowMore>
          )}
          {questions.map((q) => (
            <QuestionCard
              key={q.id}
              question={q}
              budget={budget}
              {...(scope && !readOnly
                ? {
                    searchBusy: asker.pending || isLiveQuestion(last),
                    onSearchRest: (
                      asked: FoundryQuestion,
                      placement: SearchTheRest["placement"],
                    ) =>
                      void asker
                        .send(
                          searchRestRequest(asked, thread, crypto.randomUUID()),
                        )
                        .then((sent) => {
                          if (!sent) return;
                          trackEvent("question_searched_rest", { placement });
                          setChosen(null);
                          stick.current = true;
                        }),
                  }
                : {})}
            />
          ))}
          {pending && (
            <PendingQuestion
              question={pending.question}
              focus={questionFocus(last)}
              validAt={validAt}
            />
          )}
        </div>
      </div>
      <div className="ak-dock">
        {away && (
          <button
            type="button"
            className="ak-jump"
            onClick={() => {
              stick.current = true;
              toEnd(true);
            }}
          >
            <ArrowDown size={14} aria-hidden />
            Jump to latest
          </button>
        )}
        {readOnly ? (
          <div className="ak-readonly">
            <p>This earlier question is read only. Ask Founder to go on.</p>
            <ButtonLink
              size="sm"
              icon={SquarePen}
              to={withLoad(paths.ask(o, { new: true }), params.get("load"))}
            >
              New chat
            </ButtonLink>
          </div>
        ) : (
          <Composer
            docked
            load={load}
            thread={thread}
            focus={questionFocus(last)}
            validAt={validAt}
            busy={isLiveQuestion(last)}
            asker={asker}
            scope={choice ? scopeRequest(choice, chosen !== null) : undefined}
            onSending={(question) => {
              if (question) stick.current = true;
              setSending(question === null ? null : { question });
            }}
            onAsked={(q) => {
              setChosen(null);
              stick.current = true;
              setSending((s) => s && { ...s, id: q.id });
            }}
          />
        )}
      </div>
    </div>
  );
}

/**
 * A question's events, polled after the last seq until the stream is
 * complete: the WFE says the question ended and its events reach its last
 * seq.
 */
function useStream(q: FoundryQuestion): AskStream {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient();
  const key = [ws, "ontology", o, "questions", "events", q.id];
  const stream = useQuery({
    queryKey: key,
    queryFn: async () => {
      const prev = qc.getQueryData<AskStream>(key) ?? EMPTY_STREAM;
      return reduceEvents(
        prev,
        await questionEvents(ws, o, q.id, prev.lastSeq),
      );
    },
    refetchInterval: (s) => (s.state.data?.complete ? false : POLL_MS),
    staleTime: (s) => (s.state.data?.complete ? Infinity : 0),
  });
  return stream.data ?? EMPTY_STREAM;
}

/**
 * What a page needs to name and open a question's citations, and `named`:
 * the names the pages of `cited` give them, by refKey, read in the
 * background with one lookup in the question's load. Entity names and
 * result labels come from its steps and `named` (knownOf: `name`,
 * `result`), which the caller adds. `naming` is the load's version's, which
 * heads its visuals' columns.
 */
function useCitations(
  q: FoundryQuestion,
  cited: readonly EntityRef[],
): Omit<CitationContext, "name" | "result"> & {
  named: ReadonlyMap<string, string>;
  naming: Naming;
} {
  const { id: ws, grantee } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    { access, reader } = useGraphReader(true);
  const loads = useQuery(ontologyQueries.loads(ws, o));
  const loadId = q.loadId || "";
  const versionId =
    q.versionId ||
    loads.data?.loads?.find((l) => l.id === loadId)?.versionId ||
    "";
  const { naming } = useNaming(versionId);
  // Through grants, the names are typed reads of the one load they cover:
  // a question asked of an earlier load names its entities as its steps do.
  const named = readQueries.names(ws, o, reader, loadId, cited, naming);
  const names = useQuery({
    ...named,
    enabled:
      named.enabled &&
      (access !== "grants" || loadId === ontology.currentLoad?.id),
  });
  // A citation names any document of the workspace, a connector's too, and
  // its card the app it came from (its set's connector) and its page there.
  const docs = useDocumentLookup(ws);
  const sets = useQuery({
    ...documentSetQueries.list(ws),
    enabled: !grantee,
  });
  const sources = useSources();
  return {
    named: names.data ?? new Map(),
    naming,
    ontologyId: o,
    loadId,
    ...(access === "grants" ? { shared: true as const } : {}),
    keyed: (type) => {
      const t = naming.types.get(type);
      return t ? t.key.length > 0 : undefined;
    },
    docName: (id) => {
      const d = docs(id);
      return d ? d.name || d.id : "a document";
    },
    docSource: (id) => {
      const d = docs(id);
      if (!d) return undefined;
      const set = sets.data?.find((x) => x.id === d.setId),
        c = set?.connector;
      return {
        kind: c?.connectorKind || "upload",
        app: c?.connectorName || set?.name || "Documents",
        ...(d.source?.url ? { url: d.source.url } : {}),
      };
    },
    table: (source) => {
      const t = sources.byAgentId(source);
      return (
        t && { to: t.to, table: t.table, connector: t.connector, kind: t.kind }
      );
    },
  };
}

/**
 * How a question's steps are headed: the phase (the dot's colour), what it
 * is doing or how it ended, and a note under the steps for a question that
 * waits.
 */
function traceOf(
  view: QuestionView,
  steps: number,
  budget?: QuestionBudget | null,
): { phase: string; headline: string; detail?: string; note?: string } {
  switch (view.kind) {
    case "waiting":
      return {
        phase: "waiting",
        headline: "Waiting for this month’s questions budget",
        note: `${SHOWS_COST ? `${formatUsd(budget?.spentUsdMicros || 0)} of ${formatUsd(budget?.monthlyUsdMicros || 0)} is spent. ` : ""}It runs once the month can hold what a question may spend, or cancel it.`,
      };
    case "held":
      return {
        phase: "waiting",
        headline: "Waiting to start",
        note: `${view.error} It starts on its own, or cancel it.`,
      };
    case "queued":
      return {
        phase: "working",
        headline: "Queued",
        detail: "It starts in a moment.",
      };
    case "retrying":
      return {
        phase: "waiting",
        headline: "An attempt failed. Helix will try again",
        note: view.error,
      };
    case "running":
      return {
        phase: "working",
        headline: "Answering",
        detail: `${plural(steps, "step")} so far`,
      };
    case "cancelled":
      return { phase: "cancelled", headline: "Cancelled" };
    case "failed":
      return { phase: "failed", headline: "Stopped with an error" };
    case "budget_exhausted":
      return {
        phase: "failed",
        headline: budgetStop(view.result.limit, budget).headline,
      };
    case "cannot_answer":
      return { phase: "unanswered", headline: "Couldn’t answer" };
    case "answered":
      return { phase: "answered", headline: "Answered" };
  }
}

/** The reply's mark: helix-foundry's Analyst avatar. */
function Avatar() {
  return (
    <span className="ak-avatar" aria-hidden>
      <Sparkles size={14} />
    </span>
  );
}

/** A step's mark: done, running, failed, or not reached. */
function StepMark({ step, live }: { step: AskStep; live: boolean }) {
  const Icon = step.result
      ? step.result.kind === "failed"
        ? CircleAlert
        : Check
      : live
        ? LoaderCircle
        : Circle,
    running = !step.result && live;
  return (
    <Icon
      size={13}
      className={cx("ak-step-mark", running && "hf-spin")}
      aria-hidden
    />
  );
}

/**
 * Whether an element has come within a screen of the view, once it has:
 * the conversation's scroller's view (`.ak-scroll`), else the window's.
 */
function useSeen(ref: RefObject<Element | null>) {
  const [seen, setSeen] = useState(
    () => typeof IntersectionObserver === "undefined",
  );
  useEffect(() => {
    const el = ref.current;
    if (seen || !el) return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) setSeen(true);
      },
      { root: el.closest(".ak-scroll"), rootMargin: "100% 0px" },
    );
    observer.observe(el);
    return () => observer.disconnect();
  }, [seen]);
  return seen;
}

/**
 * A question just asked, while the WFE takes it: shown at once where its
 * card will be, as the card looks while queued (what was asked, then the
 * reply starting), until the list holds the question.
 */
function PendingQuestion({
  question,
  focus,
  validAt,
}: {
  question: string;
  focus?: EntityRef;
  validAt?: string;
}) {
  const [at] = useState(() => new Date().toISOString());
  return (
    <article className="ak-turn" aria-label={`Question: ${question}`} aria-busy>
      <h2 className="ak-question">
        <span className="hf-sr-only">You asked: </span>
        <span>{question}</span>
      </h2>
      <p className="ak-question-meta">
        {focus && `About ${focus.type} ${focus.id} · `}
        {validAt && (
          <>
            As of <time dateTime={validAt}>{formatDate(validAt, false)}</time>
            {" · "}
          </>
        )}
        <RelativeTime value={at} />
      </p>
      <div className="ak-reply">
        <Avatar />
        <div className="ak-reply-body">
          <section className="ak-trace is-working">
            <div className="ak-trace-head">
              <button type="button" className="ak-trace-toggle" disabled>
                <span className="ak-trace-status" role="status">
                  <span className="ak-trace-dot" aria-hidden />
                  Starting…
                </span>
              </button>
            </div>
          </section>
        </div>
      </div>
    </article>
  );
}

/**
 * One question as a turn of the conversation: what was asked, then the
 * reply: its steps, then how it ended. An ended question from a list has
 * no outputs: once it is near the view and its answer has visuals, or a
 * step's Result is opened, it is read once with them (questionQueries.answer).
 * Shown elsewhere (Founder's turn), it may leave out what was asked
 * (`asked`), which the conversation shows already, and the avatar
 * (`avatar`); there it says no time of its own (its turn's footer does).
 * In the dock (`compact`) its sources show as chips only, no cards.
 * On a version with subgraphs, Tags under its outcome say where it read,
 * wherever it shows. Search the rest (asking it again of every subgraph,
 * searchRest) shows only where it is given `onSearchRest`: the Analyst's
 * thread, never Founder's or the sample's, whose agent or tour asks again
 * itself. `searchBusy` holds it while another question is being asked.
 */
export function QuestionCard({
  question: listed,
  budget,
  asked = true,
  avatar = true,
  compact = false,
  onSearchRest,
  searchBusy = false,
}: {
  question: FoundryQuestion;
  budget?: QuestionBudget | null;
  asked?: boolean;
  avatar?: boolean;
  compact?: boolean;
  onSearchRest?: (
    q: FoundryQuestion,
    placement: SearchTheRest["placement"],
  ) => void;
  searchBusy?: boolean;
}) {
  const { id: ws, notify } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    access = useReadAccess(),
    qc = useQueryClient(),
    // The Founder turn it is shown in, whose rail shows its steps.
    turnTrace = useTurnTrace();
  const card = useRef<HTMLElement>(null);
  const seen = useSeen(card);
  const [opened, setOpened] = useState(false);
  // Parsed once per question as listed (a list keeps an unchanged
  // question's object), and once more as read with its outputs.
  const first = useMemo(() => questionView(listed, budget), [listed, budget]);
  const settled = "result" in first && first.result ? first.result : undefined;
  // Outputs to read: none came with the question, and a visual or an
  // opened Result wants them.
  const wanted =
    !!settled &&
    settled.queries.length > 0 &&
    !settled.queries.some((r) => r.output) &&
    (opened ||
      (seen &&
        settled.status === "answered" &&
        (settled.answer.visuals?.length ?? 0) > 0));
  const full = useQuery({
    ...questionQueries.answer(ws, o, listed.id),
    enabled: wanted,
  });
  const read = full.data?.question.resultJson;
  const q = read ? { ...listed, resultJson: read } : listed;
  // Outputs that may still come: a visual or an opened Result holds its
  // place for them until they are read (or can't be).
  const reading =
    !!settled &&
    !settled.queries.some((r) => r.output) &&
    !full.isSuccess &&
    !full.isError;
  const stream = useStream(q);
  const view = useMemo(
    () =>
      read ? questionView({ ...listed, resultJson: read }, budget) : first,
    [read, listed, budget, first],
  );
  const citations = view.kind === "answered" ? view.result.citations : [];
  // Where it read, on a version with subgraphs: its route names the steps
  // that opened subgraphs, and its Tags.
  const where = "result" in view && view.result ? view.result.scope : undefined;
  const loads = useQuery({
    ...ontologyQueries.loads(ws, o),
    enabled: !!onSearchRest,
  });
  const placement = onSearchRest
    ? searchRest(q, {
        surface: "analyst",
        subgraphScopes: !!ontology.subgraphScopes,
        canAsk: access !== "none",
        loads: loads.data?.loads,
      })
    : "none";
  const searchTheRest =
    placement === "none"
      ? undefined
      : {
          placement,
          busy: searchBusy,
          onSearch: () => onSearchRest?.(q, placement),
        };
  // The cited entities are named as their pages name them, once near the
  // view: a long thread doesn't read the names of every answer it holds.
  const { named, naming, ...links } = useCitations(
    q,
    seen ? citedEntities(citations) : [],
  );
  const focus = questionFocus(q),
    validAt = questionValidAt(q);
  const [lit, setLit] = useState("");
  // The trace opened to every step, and the steps opened to their input
  // and output, by index.
  const [traceOpen, setTraceOpen] = useState(false);
  const [shown, setShown] = useState<ReadonlySet<number>>(new Set());
  const [cancelling, setCancelling] = useState(false);
  const stepId = (evidence: string) => `${q.id}-${evidence}`;
  // A citation with no page opens the step that returned it, and reads the
  // outputs its Output shows. The step is this card's own: the same
  // question may show twice at once (on its page and in Founder's dock).
  const showStep = (evidence: string) => {
    setLit("");
    setOpened(true);
    if (turnTrace) turnTrace.reveal();
    else setTraceOpen(true);
    requestAnimationFrame(() => {
      setLit(evidence);
      const id = stepId(evidence);
      const steps = turnTrace?.slot(q.id) ?? card.current;
      [...(steps?.querySelectorAll<HTMLElement>("[id]") ?? [])]
        .find((el) => el.id === id)
        ?.scrollIntoView({ block: "center", behavior: "smooth" });
    });
  };
  const cancel = async () => {
    setCancelling(true);
    try {
      await cancelQuestion(ws, o, q.id);
      await qc.invalidateQueries({
        queryKey: [ws, "ontology", o, "questions"],
      });
    } catch (e) {
      notify(errorText(e), e);
    } finally {
      setCancelling(false);
    }
  };
  const live = isLiveQuestion(q);
  const steps = stream.steps;
  const trace = traceOf(view, steps.length, budget);
  // Under a Founder turn, its work line counts these steps in the ask's
  // place, once they are read.
  const count = turnTrace?.count,
    stepsRead = stream !== EMPTY_STREAM;
  useEffect(() => {
    count?.(q.id, stepsRead ? steps.length : undefined);
  }, [count, q.id, stepsRead, steps.length]);
  useEffect(() => () => count?.(listed.id, undefined), [count, listed.id]);
  // The queries as the agent ran them, and their outputs, by the evidence
  // they were recorded as.
  const records = new Map(
    ("result" in view && view.result ? view.result.queries : []).map((r) => [
      r.evidence_id,
      r,
    ]),
  );
  const ran = new Map([...records].map(([e, r]) => [e, r.query]));
  const known = knownOf(steps, citations, named, naming);
  // Closed, the trace says how long the question worked once it ended, and
  // the step it is on while it runs. Shown inline without what was asked
  // (`asked` false: a one-click ask on Founder's new chat), it says what it
  // did and in how many steps instead. Under a Founder turn there is no
  // closed line: the turn's own counts these steps.
  const worked = live ? "" : workedFor(q.startedAt, q.finishedAt),
    workedLine = asked
      ? `Worked for ${worked}`
      : `Searched the data · ${plural(steps.length, "step")}`;
  const current = live ? steps[steps.length - 1] : undefined;
  const ctx: CitationContext = {
    ...links,
    name: known.name,
    result: (evidence) => resultLabel(steps, evidence, ran),
  };
  // An entity a visual shows opens its page, reading the question's load.
  const entityHref = (entity: EntityRef) => citationHref({ entity }, ctx);
  const stepList = steps.length > 0 && (
    <ol className="ak-steps ak-calls" id={`${q.id}-steps`} aria-label="Steps">
      {steps.map((s, i) => {
        const evidence =
          s.result?.kind === "recorded" ? s.result.evidenceId : undefined;
        const record =
          s.tool === "query" && evidence ? records.get(evidence) : undefined;
        const query = record?.query || s.query;
        const t = query && queryText(query);
        const graph = graphQuery(s);
        const failed = s.result?.kind === "failed";
        const result = s.result ? resultText(s) : live && "Working…";
        const said = t ? undefined : stepInput(s, known);
        // A refused answer: why, for a person; the engine's words
        // to the model stay behind a disclosure.
        const refusal =
          s.tool === "answer" && s.result?.kind === "failed"
            ? s.result.error
            : undefined;
        const ended = s.result?.kind === "ended" && isEnding(s.tool);
        // Its arguments, unless they show as a query or graph
        // code already, or hold nothing (the load's overview).
        const raw = query ?? s.input;
        const args =
          !ended &&
          !t &&
          graph === undefined &&
          raw !== null &&
          JSON.stringify(raw) !== "{}"
            ? JSON.stringify(raw, null, 2)
            : undefined;
        const input = !!t || graph !== undefined || !!args;
        const opens = input || !!record || refusal !== undefined;
        const open =
          opens && (shown.has(i) || (!!evidence && evidence === lit));
        const body = `${q.id}-step-${i}`;
        const toggle = () => {
          if (open && evidence === lit) setLit("");
          if (!open && record) setOpened(true);
          setShown((was) => {
            const next = new Set(was);
            if (open) next.delete(i);
            else next.add(i);
            return next;
          });
        };
        // The call that ended the question closes the list in
        // words: how it ended, no call to open.
        if (ended)
          return (
            <li key={i} className="ak-call is-done is-end">
              <div className="ak-call-head">
                <StepMark step={s} live={live} />
                <span className="ak-call-what">
                  <strong>{stepHeading(s, where)}</strong>
                </span>
              </div>
            </li>
          );
        const head = (
          <>
            <StepMark step={s} live={live} />
            <code className="ak-call-tool">{s.tool || "result"}</code>
            <span className="ak-call-what" title={stepHeading(s, where)}>
              {t?.path ??
                said ??
                (graph !== undefined
                  ? "A graph query"
                  : s.tool === "answer"
                    ? "Drafted an answer"
                    : stepHeading(s, where))}
            </span>
            {result && <span className="ak-call-result">{result}</span>}
            {opens && (
              <ChevronRight size={14} className="ak-call-chevron" aria-hidden />
            )}
          </>
        );
        return (
          <li
            key={i}
            id={evidence && stepId(evidence)}
            aria-label={`Step ${i + 1}: ${stepHeading(s, where)}`}
            className={cx(
              "ak-call",
              s.result
                ? failed
                  ? "is-error"
                  : "is-done"
                : live
                  ? "is-running"
                  : "is-stopped",
              open && "is-open",
              !!evidence && evidence === lit && "is-lit",
            )}
          >
            {opens ? (
              <button
                type="button"
                className="ak-call-head"
                aria-expanded={open}
                aria-controls={body}
                onClick={toggle}
              >
                {head}
              </button>
            ) : (
              <div className="ak-call-head">{head}</div>
            )}
            {refusal !== undefined && (
              <p className="ak-call-note">
                {refusalText(
                  refusal,
                  steps
                    .slice(i + 1)
                    .some(
                      (x) => isEnding(x.tool) && x.result?.kind === "ended",
                    ),
                )}
              </p>
            )}
            {open && (
              <div className="ak-call-body" id={body}>
                {input && (
                  <section className="ak-call-part" aria-label="Input">
                    <h4>Input</h4>
                    {t ? (
                      <div className="ak-query" aria-label="Query">
                        <code>{t.path}</code>
                        {t.filters.map((f) => (
                          <span key={f}>{f}</span>
                        ))}
                        <span>{t.returns}</span>
                      </div>
                    ) : (
                      <pre
                        className="on-code"
                        aria-label={
                          graph !== undefined ? "Graph query" : "Arguments"
                        }
                      >
                        <code>{graph ?? args}</code>
                      </pre>
                    )}
                  </section>
                )}
                {refusal !== undefined && (
                  <section
                    className="ak-call-part"
                    aria-label="What the agent was told"
                  >
                    <h4>What the agent was told</h4>
                    <pre className="on-code ak-told">
                      <code>{refusal}</code>
                    </pre>
                  </section>
                )}
                {record && (
                  <section
                    className="ak-call-part ak-step-result"
                    aria-label="Output"
                  >
                    <h4>Output</h4>
                    {record.output ? (
                      <AskVisual
                        output={record.output}
                        query={record.query}
                        href={entityHref}
                        naming={naming}
                        untitled
                      />
                    ) : reading ? (
                      <Skeleton width="100%" height={120} />
                    ) : (
                      <p className="ak-call-note">
                        {full.isError
                          ? "Its result couldn’t be read."
                          : "Its result wasn’t kept with the answer."}
                      </p>
                    )}
                  </section>
                )}
              </div>
            )}
          </li>
        );
      })}
    </ol>
  );
  const unreadable = stream.unreadable > 0 && (
    <p className="ak-trace-note">
      {stream.unreadable === 1
        ? "1 step couldn’t be read."
        : `${stream.unreadable} steps couldn’t be read.`}
    </p>
  );
  // Under a Founder turn, the steps show on its rail in this question's
  // place, while the rail shows.
  const slot = turnTrace?.open ? turnTrace.slot(q.id) : null;
  const status = (
    <span className="ak-trace-status" role="status">
      {current ? (
        <>
          <span className="ak-trace-dot" aria-hidden />
          <code className="ak-call-tool">{current.tool}</code>
          <span className="ak-trace-now">
            {(current.query && queryText(current.query).path) ??
              stepInput(current, known) ??
              stepHeading(current, where)}
          </span>
        </>
      ) : worked ? (
        trace.phase === "answered" ? (
          workedLine
        ) : (
          `${workedLine} · ${trace.headline}`
        )
      ) : (
        <>
          <span className="ak-trace-dot" aria-hidden />
          {trace.headline}
        </>
      )}
    </span>
  );
  const tools = (
    <span className="ak-trace-tools">
      {live && !current && trace.detail && (
        <span className="ak-trace-time">{trace.detail}</span>
      )}
      {live && (
        <Button
          size="sm"
          variant="ghost"
          icon={CircleStop}
          pending={cancelling}
          onClick={() => void cancel()}
        >
          Cancel
        </Button>
      )}
    </span>
  );
  return (
    <article
      className="ak-turn"
      aria-label={`Question: ${q.question}`}
      ref={card}
    >
      {asked && (
        <>
          <h2 className="ak-question">
            <span className="hf-sr-only">You asked: </span>
            <span>{q.question}</span>
          </h2>
          <p className="ak-question-meta">
            {focus && `About ${focus.type} ${focus.id} · `}
            {validAt && (
              <>
                As of{" "}
                <time dateTime={validAt}>{formatDate(validAt, false)}</time>
                {" · "}
              </>
            )}
            <RelativeTime value={q.createdAt || ""} />
          </p>
        </>
      )}
      <div className={avatar ? "ak-reply" : undefined}>
        {avatar && <Avatar />}
        <div className="ak-reply-body">
          {turnTrace ? (
            // Its steps are on the turn's rail: while it runs, only what it
            // is doing, and Cancel.
            live && (
              <section className={cx("ak-trace", `is-${trace.phase}`)}>
                <div className="ak-trace-head">
                  {status}
                  {tools}
                </div>
                {trace.note && <p className="ak-trace-note">{trace.note}</p>}
              </section>
            )
          ) : (
            <section className={cx("ak-trace", `is-${trace.phase}`)}>
              <div className="ak-trace-head">
                <button
                  type="button"
                  className="ak-trace-toggle"
                  aria-expanded={traceOpen}
                  aria-controls={`${q.id}-steps`}
                  aria-label={traceOpen ? "Hide the steps" : "Show the steps"}
                  disabled={!steps.length}
                  onClick={() => setTraceOpen((open) => !open)}
                >
                  {status}
                  {steps.length > 0 && (
                    <ChevronRight
                      size={15}
                      className="ak-trace-chevron"
                      aria-hidden
                    />
                  )}
                </button>
                {tools}
              </div>
              {traceOpen && stepList}
              {traceOpen && unreadable}
              {trace.note && <p className="ak-trace-note">{trace.note}</p>}
            </section>
          )}
          {slot &&
            createPortal(
              <>
                {stepList}
                {unreadable}
              </>,
              slot,
            )}
          <Outcome
            q={q}
            view={view}
            ctx={ctx}
            budget={budget}
            showStep={showStep}
            entityHref={entityHref}
            naming={naming}
            reading={reading}
            compact={compact}
            embedded={!asked}
            record={where}
            searchTheRest={searchTheRest}
          />
        </div>
      </div>
    </article>
  );
}

/** Search the rest as a question offers it: how, and what it does. */
type SearchTheRest = {
  placement: "primary" | "secondary";
  busy: boolean;
  onSearch: () => void;
};

/** Search the rest: the question asked again of every subgraph. */
function SearchRestButton({ search }: { search: SearchTheRest }) {
  return (
    <Button
      size="sm"
      variant={search.placement === "primary" ? "primary" : "secondary"}
      icon={Boxes}
      disabled={search.busy}
      title="Ask this again of every subgraph"
      onClick={search.onSearch}
    >
      Search the rest
    </Button>
  );
}

/**
 * Where a question of a version with subgraphs read, under its outcome: a
 * Tag per subgraph it read (Widened once it widened, or All subgraphs), and
 * an answer's secondary Search the rest, for one that left some unopened.
 * Nothing for a version without subgraphs.
 */
function ScopeRow({
  record,
  search,
  loadId,
}: {
  record?: AskScopeRecord | null;
  search?: SearchTheRest;
  loadId?: string;
}) {
  const { id: ws, grantee } = useWorkspace(),
    { id: o } = useOntology();
  const tags = scopeTags(record),
    secondary = search?.placement === "secondary" ? search : undefined;
  // A subgraph it read whose current-load row is reloading, failed or
  // partly read: said under the Tags, from the loads the page reads anyway.
  const named = record && record.mode !== "all" ? readNames(record) : [];
  const loads = useQuery({
    ...ontologyQueries.loads(ws, o),
    enabled: named.length > 0 && !grantee,
  });
  const notes = scopeReloadNotes(
    named,
    loads.data?.loads?.find((l) => l.current),
    loadId,
  );
  if (!tags.length && !secondary) return null;
  return (
    <div className="ak-scope">
      {tags.length > 0 && (
        <ul className="ak-scope-tags" aria-label="Subgraphs read">
          {tags.map((t) => (
            <li key={`${t.kind}:${t.label}`}>
              <Tag icon={t.kind === "subgraph" ? undefined : Boxes}>
                {t.label}
              </Tag>
            </li>
          ))}
        </ul>
      )}
      {secondary && <SearchRestButton search={secondary} />}
      {notes.length > 0 && (
        <ul className="ak-scope-notes">
          {notes.map((n) => (
            <li key={n}>
              <Ticked text={n} />
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/**
 * How an ended question ended, under its steps; nothing while it runs. On a
 * version with subgraphs, where it read follows (ScopeRow), and one not
 * found in what it read (`not_opened`) says where it looked and offers
 * Search the rest, never a new draft: what it needs may be in the rest.
 */
function Outcome({
  q,
  view,
  ctx,
  budget,
  showStep,
  entityHref,
  naming,
  reading,
  compact,
  embedded,
  record,
  searchTheRest,
}: {
  q: FoundryQuestion;
  view: QuestionView;
  ctx: CitationContext;
  budget?: QuestionBudget | null;
  showStep: (evidence: string) => void;
  entityHref: (r: EntityRef) => string | undefined;
  naming: Naming;
  reading: boolean;
  compact: boolean;
  embedded: boolean;
  record?: AskScopeRecord | null;
  searchTheRest?: SearchTheRest;
}) {
  const { id: o } = useOntology(),
    { grantee, role } = useWorkspace(),
    // Drafting a version is Ontologies' to change (Settings › Roles).
    drafts = useAreaAccess("ontologies") === "edit",
    readsPart = useReadsPart();
  const where = (
    <ScopeRow record={record} search={searchTheRest} loadId={q.loadId} />
  );
  switch (view.kind) {
    case "waiting":
    case "held":
    case "queued":
    case "retrying":
    case "running":
      return null;
    case "cancelled":
      return (
        <Callout
          icon={Ban}
          tone="muted"
          title="Cancelled"
          text="It stopped before it answered."
        />
      );
    case "failed":
      return (
        <>
          <Callout
            icon={CircleAlert}
            tone="danger"
            title="It couldn’t answer"
            text={
              <>
                <SettingsLinked text={view.error} />
              </>
            }
          />
          {where}
        </>
      );
    case "budget_exhausted": {
      const stop = budgetStop(view.result.limit, budget);
      return (
        <>
          <Callout
            icon={Gauge}
            tone="danger"
            title={stop.headline}
            text={stop.text}
          />
          {where}
        </>
      );
    }
    case "cannot_answer": {
      const gap = view.result.kind,
        // A property or link the ontology lacks: owners and admins add it.
        missing = gapDraft(q.question || "", view.result);
      if (gap === "not_opened")
        return (
          <>
            <Callout
              icon={SearchX}
              tone="muted"
              title={CANNOT_ANSWER_LABELS.not_opened}
              text={
                <>
                  {notFoundIn(record)}{" "}
                  {view.result.reason || "What it read doesn’t say."}
                  {searchTheRest?.placement === "primary" && (
                    <span className="ak-draft">
                      <SearchRestButton search={searchTheRest} />
                    </span>
                  )}
                </>
              }
            />
            {where}
            {!embedded && <AnswerRating ontologyId={ctx.ontologyId} q={q} />}
          </>
        );
      // Graded as an answer is: that it couldn't answer may be wrong.
      return (
        <>
          <Callout
            icon={FileQuestion}
            tone="muted"
            title="This ontology can’t answer that"
            text={
              <>
                {gap && (
                  <Tag>
                    {readsPart && gap === "uncovered"
                      ? PART_UNCOVERED_LABEL
                      : gap === "after_as_of" && questionValidAt(q)
                        ? AFTER_AS_OF_DATE_LABEL
                        : CANNOT_ANSWER_LABELS[gap]}
                  </Tag>
                )}{" "}
                {view.result.reason || "What it holds doesn’t say."}
                {view.result.gap && <> It lacks: {view.result.gap}</>}
                {!grantee && canManage(role) && drafts && (
                  <span className="ak-draft">
                    {missing ? (
                      <GapDraft draft={missing} />
                    ) : (
                      <ButtonLink
                        size="sm"
                        to={paths.generate(o, {
                          goal: draftGoal(q.question || "", view.result),
                        })}
                      >
                        Draft a new version with this
                      </ButtonLink>
                    )}
                  </span>
                )}
              </>
            }
          />
          {where}
          {!embedded && <AnswerRating ontologyId={ctx.ontologyId} q={q} />}
        </>
      );
    }
    case "answered":
      return (
        <Answer
          q={q}
          view={view}
          ctx={ctx}
          showStep={showStep}
          entityHref={entityHref}
          naming={naming}
          reading={reading}
          compact={compact}
          embedded={embedded}
          where={where}
        />
      );
  }
}

/**
 * An answer: its sources as cards (left out where it is `compact`, the
 * dock's width), then the day it is as of, if any, and its plain text with a chip per run of
 * side-by-side citations, each visual right after the block it follows
 * (outside the text's measure), then Copy and how long it took (left out
 * where it is `embedded` in Founder's turn: InlineQuestion copies it, and
 * the turn's footer says how long it took).
 * While the outputs are read (`reading`), a visual's place holds a
 * skeleton; one whose output never comes is left out.
 */
function Answer({
  q,
  view,
  ctx,
  showStep,
  entityHref,
  naming,
  reading,
  compact,
  embedded,
  where,
}: {
  q: FoundryQuestion;
  view: Extract<QuestionView, { kind: "answered" }>;
  ctx: CitationContext;
  showStep: (evidence: string) => void;
  entityHref: (r: EntityRef) => string | undefined;
  naming: Naming;
  reading: boolean;
  compact?: boolean;
  embedded?: boolean;
  // Where it read (ScopeRow), after its text and visuals.
  where?: ReactNode;
}) {
  const result = view.result,
    // Founder's chat read its person's Gmail: no answer of it is pinned.
    closed = !!useTurnTrace()?.closed;
  const { blocks, sources } = answerView(
    result.answer.blocks,
    result.citations,
  );
  const shown = new Map(blocks.map((b) => [b.at, b]));
  const drawn = new Map(drawable(result).map((d) => [d.visual.evidence_id, d]));
  const placed = placeVisuals(
    (result.answer.visuals ?? []).map((visual) => ({ visual })),
    result.answer.blocks.length,
  );
  // Each citation as its card and chip show it; with no page to open, it
  // opens the step its target came from.
  const cited = sources.map(({ n, citation: c }): CitedSource => {
    const href = citationHref(c.target, ctx),
      evidence =
        "result" in c.target ? c.target.result.evidence_id : c.evidence_id;
    return {
      n,
      card: sourceCard(c.target, ctx),
      label: citationText(c.target, ctx),
      ...(href ? { href } : evidence ? { evidence } : {}),
    };
  });
  const byNumber = new Map(cited.map((s) => [s.n, s]));
  const run = (parts: AnswerPart[]): ReactNode[] =>
    groupCites(parts).map((p, i) =>
      "cites" in p ? (
        <CiteChip
          key={i}
          sources={p.cites.flatMap((n) => byNumber.get(n) ?? [])}
          onShowStep={showStep}
        />
      ) : (
        <span key={i}>
          {i > 0 && !/^[.,;:!?)’”]/.test(p.text) ? " " : ""}
          {p.text}
        </span>
      ),
    );
  const block = (b: (typeof blocks)[number]) =>
    b.kind === "para" ? (
      <div className="ak-p">{run(b.parts)}</div>
    ) : (
      <ul>
        {b.items.map((item, j) => (
          <li key={j}>{run(item)}</li>
        ))}
      </ul>
    );
  const validAt = questionValidAt(q);
  return (
    <section className="ak-answer" aria-label="Answer">
      {!compact && cited.length > 0 && (
        <SourceCards sources={cited} onShowStep={showStep} />
      )}
      {validAt && (
        <p className="ak-answer-asof">
          As of <time dateTime={validAt}>{formatDate(validAt, false)}</time>
        </p>
      )}
      {placed.map((after, i) => (
        <Fragment key={i}>
          {shown.has(i) && block(shown.get(i)!)}
          {after.map(({ visual }) => {
            const d = drawn.get(visual.evidence_id);
            if (!d)
              return reading ? (
                <Skeleton
                  key={visual.evidence_id}
                  className="ak-visual-wait"
                  width="100%"
                  height={248}
                />
              ) : null;
            return (
              <AskVisual
                key={visual.evidence_id}
                output={d.output}
                query={d.query}
                hint={visual}
                href={entityHref}
                naming={naming}
                onShowQuery={() => showStep(visual.evidence_id)}
                actions={
                  !closed && (
                    <PinVisual
                      ontologyId={ctx.ontologyId}
                      questionId={q.id}
                      evidenceId={visual.evidence_id}
                      title={
                        visualPlan(d.output, d.query, visual, naming).title
                      }
                    />
                  )
                }
              />
            );
          })}
        </Fragment>
      ))}
      {where}
      {!embedded && (
        <AnswerFoot
          text={answerCopy(blocks)}
          took={answeredIn(q.startedAt, q.finishedAt)}
        />
      )}
      {!embedded && <AnswerRating ontologyId={ctx.ontologyId} q={q} />}
    </section>
  );
}

/**
 * Add <property or link> to the ontology: Generate, its goal saying what the
 * question lacked, reading what the current version reads: the connectors
 * and API sources of the generation that drafted it (a draft or a subgraph
 * plan's step; a revision's or a version without one leaves Generate's
 * defaults) and its sets. Disabled
 * until those are read; one that can't be read leaves Generate's default.
 */
function GapDraft({
  draft,
}: {
  draft: NonNullable<ReturnType<typeof gapDraft>>;
}) {
  const { id: ws } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    currentId = ontology.currentVersionId || "";
  const current = useQuery({
      ...ontologyQueries.version(ws, o, currentId),
      enabled: !!currentId,
    }),
    v = current.data?.version,
    drafted = useQuery({
      ...ontologyQueries.generation(ws, o, v?.generationId || ""),
      enabled: !!v?.generationId,
    }),
    g = drafted.data?.generation,
    connectors = useQuery(connectorsQuery(ws)),
    sets = useQuery(documentSetQueries.list(ws));
  const settled =
    !currentId ||
    !!current.error ||
    (!!v &&
      (!v.generationId || !!g || !!drafted.error) &&
      (!!connectors.data || !!connectors.error) &&
      (!!sets.data || !!sets.error));
  if (!settled)
    return (
      <Button size="sm" disabled>
        {draft.label}
      </Button>
    );
  // What drafted the version read sources: a draft, or a subgraph plan's
  // step (its tables are every source the plan's steps have read so far).
  const drafts =
    g && (generationKind(g) === "draft" || generationKind(g) === "step")
      ? g
      : undefined;
  const picks =
    v && connectors.data && sets.data
      ? generationPicks(
          {
            tables: drafts?.tables ?? [],
            documentSetIds: v.documentSetIds,
          },
          connectors.data.connectors || [],
          sets.data,
        )
      : undefined;
  return (
    <ButtonLink
      size="sm"
      icon={Sparkles}
      to={paths.generate(o, {
        goal: draft.goal,
        ...(picks && {
          documentSetIds: picks.documentSetIds,
          ...(drafts && {
            connectorIds: picks.connectorIds,
            eventSources: picks.eventSources,
          }),
        }),
      })}
      onClick={() => trackEvent("gap_draft_opened", { kind: draft.kind })}
    >
      {draft.label}
    </ButtonLink>
  );
}

/** What asks a question, and its last send: pending, or why it was refused. */
type Asker = {
  send: (request: AskQuestionRequest) => Promise<FoundryQuestion | undefined>;
  pending: boolean;
  error: unknown;
};

/**
 * Sends questions, one at a time: the question asked, or undefined once the
 * WFE refused it (`error` says why). It joins its thread's list in place, read
 * again behind it, so the thread shows what was asked at once.
 */
function useAsker(): Asker {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient();
  const [pending, setPending] = useState(false),
    [error, setError] = useState<unknown>(null);
  const send = async (request: AskQuestionRequest) => {
    setPending(true);
    setError(null);
    try {
      const r = await askQuestion(ws, o, request);
      void recordQuestionAsked();
      qc.setQueryData<ListQuestionsResponse>(
        questionQueries.list(ws, o, r.question.threadId || r.question.id)
          .queryKey,
        (was) =>
          was?.questions?.some((q) => q.id === r.question.id)
            ? was
            : { ...was, questions: [...(was?.questions || []), r.question] },
      );
      void qc.invalidateQueries({
        queryKey: [ws, "ontology", o, "questions"],
      });
      return r.question;
    } catch (e) {
      setError(e);
      return undefined;
    } finally {
      setPending(false);
    }
  };
  return { send, pending, error };
}

/**
 * Asks a question: a new thread (optionally about one entity) or, docked
 * under a thread, a follow-up in `thread`. Only a ready or partial load can
 * be asked about. `scope` is sent as it is (undefined: the thread's);
 * `asker`, when given, is the thread's, which Search the rest sends through
 * too, so its refusal shows here.
 */
// The composer where the user's role may ask: at View in the Analyst
// (Settings › Roles) the page reads, and says why it asks nothing. So it
// does once the workspace's plan has ended.
function Composer(props: Parameters<typeof AskComposer>[0]) {
  const access = useAreaAccess("analyst"),
    ended = usePlanEnded();
  if (access !== "edit") return <ViewOnly area="analyst" />;
  return ended ? <PlanEnded why={ended} /> : <AskComposer {...props} />;
}

function AskComposer({
  load,
  thread,
  focus,
  validAt,
  busy,
  docked,
  scope,
  asker: shared,
  suggestions = [],
  onSending,
  onAsked,
}: {
  load: Load;
  thread?: string;
  focus?: EntityRef;
  // The day to answer as of, YYYY-MM-DD; undefined for now.
  validAt?: string;
  busy?: boolean;
  docked?: boolean;
  scope?: FoundryQuestionScope;
  asker?: Asker;
  // Questions under the box that a click asks at once, each with the
  // subgraph it came from on a version with subgraphs.
  suggestions?: AskSuggestion[];
  // The question being asked, as it is sent (shown at once, before the
  // WFE answers), and null once it failed (its text back in the box).
  onSending?: (question: string | null) => void;
  onAsked?: (q: FoundryQuestion) => void;
}) {
  const own = useAsker(),
    { send, pending, error } = shared ?? own;
  const [text, setText] = useState(""),
    [about, setAbout] = useState(focus),
    [token, setToken] = useState(() => crypto.randomUUID());
  // Locally, questions wait for an AI provider: the WFE refuses them until
  // an owner chooses one.
  const aiReady = useAiConfigured();
  const input = useRef<HTMLTextAreaElement>(null),
    hint = useId();
  const ready = !!load && askable(load.status);
  const length = [...text.trim()].length,
    tooLong = length > MAX_QUESTION;
  // What the Ask button and the suggestions wait for; ⌘Enter submits the
  // form whatever the button says, so submit checks it too.
  const canAsk = ready && !busy && aiReady !== false;
  // The question shows at once (onSending) and the box empties; the WFE's
  // question then joins its thread's list in place, read again behind it.
  // A refusal puts the text back and says why, with the same client token,
  // so asking again is the same question.
  const submit = async (question = text.trim()) => {
    if (
      !load ||
      !canAsk ||
      pending ||
      !question ||
      [...question].length > MAX_QUESTION
    )
      return;
    const typed = question === text.trim();
    if (typed) setText("");
    onSending?.(question);
    const asked = await send({
      loadId: load.id,
      question,
      ...(thread ? { threadId: thread } : {}),
      ...(about ? { focusJson: JSON.stringify(about) } : {}),
      ...(validAt ? { validAt } : {}),
      ...(scope ? { scope } : {}),
      clientToken: token,
    });
    if (!asked) {
      if (typed) setText((now) => now || question);
      onSending?.(null);
      return;
    }
    setToken(crypto.randomUUID());
    onAsked?.(asked);
  };
  // The load as the area names it: "the current load (v3)", or "the v3 load".
  const named =
    load &&
    (load.current
      ? `the current load (${loadVersion(load)})`
      : `the ${loadVersion(load)} load`);
  const caption = tooLong
    ? `${length - MAX_QUESTION} characters too long.`
    : !load
      ? "Pick a load to ask about."
      : !ready
        ? `${named!.charAt(0).toUpperCase() + named!.slice(1)} can’t be asked about until it’s written.`
        : busy
          ? "You can ask a follow-up once this answer is ready."
          : `Answers from ${named}${validAt ? ` as of ${formatDate(validAt, false)}` : ""}${thread ? ", using this thread’s earlier answers" : ""} · ${formatKeys("mod+Enter")} to ask`;
  return (
    <form
      className="ag-composer"
      data-toast-avoid
      aria-label={thread ? "Ask a follow-up" : "Ask a question"}
      aria-busy={pending || undefined}
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <div
        className="ag-box"
        onClick={(e) => {
          if (e.target === e.currentTarget) input.current?.focus();
        }}
      >
        {about && (
          <span className="ag-chip">
            <Tag>
              About {about.type} {about.id}
            </Tag>
            {!thread && (
              <button
                type="button"
                className="ag-chip-drop"
                aria-label="Ask about anything"
                title="Ask about anything"
                onClick={() => setAbout(undefined)}
              >
                <X size={13} aria-hidden />
              </button>
            )}
          </span>
        )}
        <PromptInput
          inputRef={input}
          className="ag-input"
          aria-label="Question"
          aria-describedby={hint}
          aria-keyshortcuts="Meta+Enter Control+Enter"
          minRows={docked ? 1 : 2}
          maxRows={docked ? 6 : 8}
          value={text}
          data-autofocus
          placeholder={
            thread
              ? "Ask a follow-up…"
              : "e.g. Which customers have contracts over 100,000 signed this year, and who signed them?"
          }
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (
              e.key === "Enter" &&
              (e.metaKey || e.ctrlKey) &&
              !composing(e)
            ) {
              e.preventDefault();
              e.currentTarget.form?.requestSubmit();
            }
          }}
        />
        <button
          type="submit"
          className="ag-send"
          aria-label="Ask"
          title="Ask"
          disabled={pending || !canAsk || !text.trim() || tooLong}
        >
          {pending ? (
            <LoaderCircle size={17} className="hf-spin" aria-hidden />
          ) : (
            <ArrowUp size={17} aria-hidden />
          )}
        </button>
      </div>
      <p id={hint} className={cx("ag-status", tooLong && "is-error")}>
        {caption}
      </p>
      <AiRefusal action="Asking questions" error={error} ready={aiReady}>
        {!!error && (
          <p className="ag-status is-error" role="alert">
            <SettingsLinked text={errorText(error)} />
          </p>
        )}
      </AiRefusal>
      {suggestions.length > 0 && (
        <div
          className="ak-suggestions"
          role="group"
          aria-label="Suggested questions"
        >
          {suggestions.map((s) => (
            <button
              key={s.question}
              type="button"
              className="ak-suggestion"
              disabled={pending || !canAsk}
              onClick={() => void submit(s.question)}
            >
              <CornerDownRight size={14} aria-hidden />
              <span>{s.question}</span>
              {s.subgraph && <Tag>{s.subgraph}</Tag>}
            </button>
          ))}
        </div>
      )}
    </form>
  );
}

/**
 * "Ask about this": a new thread about one entity of the load the page
 * reads, in a drawer; once asked, the question streams here, and Ask holds
 * the thread.
 */
export function AskDrawer({
  focus,
  label,
  loadId,
  onClose,
}: {
  focus: EntityRef;
  label: string;
  loadId: string;
  onClose: () => void;
}) {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const loads = useQuery(ontologyQueries.loads(ws, o));
  const load = loads.data?.loads?.find((l) => l.id === loadId);
  const [asked, setAsked] = useState<FoundryQuestion | null>(null),
    [sending, setSending] = useState<string | null>(null);
  const live = useQuery({
    ...questionQueries.question(ws, o, asked?.id || ""),
    enabled: !!asked,
  });
  const q = live.data?.question ?? asked;
  return (
    <Dialog
      variant="drawer"
      size="lg"
      title={`Ask about ${label}`}
      onClose={onClose}
    >
      <div className="ak-drawer">
        {q ? (
          <>
            <QuestionCard question={q} />
            <ButtonLink
              className="ak-open"
              to={withLoad(
                paths.ask(o, { thread: q.threadId || q.id }),
                load?.current ? null : loadId,
              )}
            >
              Open in Analyst
            </ButtonLink>
          </>
        ) : (
          <>
            {sending && <PendingQuestion question={sending} focus={focus} />}
            <Composer
              load={load}
              focus={focus}
              onSending={setSending}
              onAsked={setAsked}
            />
          </>
        )}
      </div>
    </Dialog>
  );
}
