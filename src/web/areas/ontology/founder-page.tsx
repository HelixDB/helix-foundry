import "./ask.css";
import "./founder.css";
import {
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import { useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { X } from "lucide-react";
import { ApiError } from "../../api";
import {
  IconButton,
  Splitter,
  cx,
  useMedia,
  usePreview,
  useStoredState,
  useTitle,
  writeStorage,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import {
  Composer,
  RuntimeLine,
  Transcript,
  useComposerFocus,
  useThreadRuntime,
  type ComposerFocus,
} from "../agent/dock";
import { threadKey } from "../agent/model";
import { agentQueries } from "../agent/queries";
import { useReadAccess, useReadsPart } from "../explore/graph-reader";
import { PartNote } from "../explore/part-note";
import { AskPage, ChatBar, ThreadView } from "./ask";
import { askSuggestions, threadsOf } from "./ask-model";
import { AskStart, asksInOneClick } from "./ask-start";
import {
  SIDE_BY_SIDE,
  SIDE_SHARE_DEFAULT,
  SIDE_SHARE_KEY,
  founderParams,
  founderSide,
  founderView,
  sideShareBounds,
  storedSideShare,
  type FounderOpen,
} from "./founder-model";
import { FounderSuggestions } from "./founder-suggestions";
import {
  LoadNotice,
  LoadPicker,
  NotShared,
  useLoadSelection,
} from "./load-selection";
import { ontologyQueries, questionQueries } from "./queries";
import { usePlanEnded } from "../workspace/plan-ended";
import { OntologyPicker, ontologyName, useOntology } from "./scope";

// /ask/:ontologyId where the build has Founder: Founder, full page. The
// Analyst page's chrome (its slim bar with the thread's title and the
// Ontology and Load pickers, Getting started's card under it)
// around the dock's conversation (its turns, the Analyst's cited answers
// inline, cards, Undo) and composer, which sends this page (the ontology
// and the load picked) with each message. Its
// threads are the dock's, in the sidebar (founder-threads.tsx): `?chat=`
// opens one and makes it the dock's too, so the dock goes on from it on
// other pages; without it, the page is a new chat (Founder in the nav, and
// /, which opens it, never reopen a thread, on any screen). `?side=` opens a
// second thread beside it (from 1100px wide: below, the main pane alone),
// a full chat of its own under a slim bar with its title and Close.
// `?thread=` is an Analyst thread from before Founder, read only, so every
// Analyst link still reads. A new chat asks what the user wants to
// know, its composer centred, then Founder's suggestions for the ontology
// (founder-suggestions.tsx): a tab per kind (Questions, Dashboards,
// Ontologies, Agents) over its 2 cards, which preview their prompt as
// the composer's placeholder and fill it on a click (a grantee's: the
// load's competency questions, as cards); `?about=` (an entity page's Ask about this) starts its
// message. While the ontology has no question yet, the new chat also offers
// the load's competency questions as one-click asks (./ask-start.tsx; not a
// grantee's, whose cards are those questions): an Analyst question answered
// in place, not a turn of Founder's, so no model spend but the question's;
// the answer stays once asked. The shell shows no dock here. Where the WFE
// has Founder off, the Analyst's page. A grantee's Founder only reads and
// asks, about the load its grants cover (no Load picker, no cards); where
// its grants don't cover the ontology's current load, the page says so in
// place of any composer.

export function FounderPage() {
  const { id: ws, grantee } = useWorkspace(),
    qc = useQueryClient(),
    { id: o, ontology } = useOntology(),
    access = useReadAccess();
  const [params, setParams] = useSearchParams();
  const selection = useLoadSelection();
  const load =
    selection.choice.kind === "load" ? selection.choice.load : undefined;
  const threads = useQuery(agentQueries.threads(ws));
  const list = threads.data === "off" ? undefined : threads.data?.threads;
  const view = founderView(params),
    side = useMedia(SIDE_BY_SIDE) ? founderSide(params) : undefined;
  // How much of the two the side chat takes, kept per browser; a drag
  // writes it on the split each frame and keeps it once let go.
  const split = useRef<HTMLDivElement>(null),
    sideId = useId(),
    [shareStored, setShareStored] = useStoredState(SIDE_SHARE_KEY, ""),
    share = storedSideShare(shareStored),
    splitWidth = () => split.current?.clientWidth ?? 0;
  const chat = view.kind === "chat" ? view.id : "";
  const thread = useQuery({
    ...agentQueries.thread(ws, chat),
    enabled: !!chat,
    retry: false,
  });
  const where = useThreadRuntime("", undefined),
    takeFocus = useComposerFocus(),
    ended = usePlanEnded();
  const gone = isGone(thread.error),
    previewed = usePreview();
  // The thread open here is the dock's too, on every other page (not one a
  // page preview shows).
  useEffect(() => {
    if (chat && !gone && !previewed) writeStorage(threadKey(ws), chat);
  }, [ws, chat, gone, previewed]);
  // A thread deleted elsewhere starts a new chat.
  useEffect(() => {
    if (!gone) return;
    if (!previewed) writeStorage(threadKey(ws), null);
    go({ new: true }, true);
  }, [gone]);
  // An Analyst thread's questions, and its asker's budget; in a new chat,
  // whether the ontology has a question yet (its one-click asks until then).
  const questions = useQuery({
    ...questionQueries.list(ws, o),
    enabled:
      (view.kind === "analyst" ||
        (view.kind === "new" && !grantee && !!load)) &&
      access !== "none",
  });
  // The question a one-click ask asked here, by ontology: the picker opens
  // another on this page.
  const [asked, setAsked] = useState<{ o: string; id: string } | null>(null);
  // Its one-click asks show for a ready load the user can ask about, in
  // place of the suggestions' Questions tab.
  const starting =
    !grantee &&
    asksInOneClick(load, access, ontology) &&
    (asked?.o === o || questions.data?.questions?.length === 0);
  // A grantee's suggestions are the competency questions of the version
  // the load holds. A version can be large: it is read for them only while
  // Founder has no thread yet, else only if a page already read it.
  const version = useQuery({
    ...ontologyQueries.version(ws, o, load?.versionId || ""),
    enabled: grantee && !!load?.versionId && list?.length === 0,
  }).data?.version;
  const suggestions = useMemo(
    () => askSuggestions(version).map((s) => s.question),
    [version],
  );
  // A card's prompt under the pointer or the focus, as the empty
  // composer's placeholder.
  const [preview, setPreview] = useState("");
  // What the new chat's composer starts with: a card's prompt, or the
  // entity an Ask about this link names; a new key makes a new composer.
  const [seed, setSeed] = useState(() => {
    const about = params.get("about")?.trim();
    return { text: about ? `About ${about}: ` : "", n: 0 };
  });
  useTitle(
    view.kind === "analyst"
      ? undefined
      : view.kind === "chat"
        ? thread.data
          ? thread.data.thread.title || "Founder"
          : undefined
        : "Founder",
  );
  // Opens a chat, a new one or one to the side, keeping `?load=`.
  function go(to: FounderOpen, replace = false) {
    setParams((p) => founderParams(p, to), { replace });
  }
  // A message sent to a thread: the list and the thread read again.
  const refresh = (id: string) => {
    void qc.invalidateQueries({ queryKey: [ws, "agent", "threads"] });
    void qc.invalidateQueries({ queryKey: [ws, "agent", "thread", id] });
  };
  // From the main pane: a new chat's first message opens its thread.
  const sent = (id: string) => {
    refresh(id);
    setSeed((s) => ({ text: "", n: s.n + 1 }));
    if (id !== chat) go({ chat: id });
  };
  if (threads.data === "off") return <AskPage />;
  const picker = (
    <>
      <OntologyPicker ontologyId={o} to={paths.ask} />
      <LoadPicker selection={selection} />
    </>
  );
  // The page, and the thread open to the side of it. The page keeps its
  // place in the tree whether or not a side is open, so opening or closing
  // one never remounts it (a draft, its queue and its scroll stay).
  const paned = (page: ReactNode) => (
    <div
      ref={split}
      className={cx("fd-split", !side && "is-single")}
      style={{ "--fd-side": share } as CSSProperties}
    >
      {page}
      {side && (
        <SideChat
          key={side}
          id={side}
          paneId={sideId}
          takeFocus={takeFocus}
          onSent={refresh}
          onNewChat={() => go({ new: true })}
          onClose={() => go({ side: null })}
        >
          <Splitter
            side="left"
            reverse
            label="Resize side chat"
            value={share}
            min={() => sideShareBounds(splitWidth())[0]}
            max={() => sideShareBounds(splitWidth())[1]}
            defaultValue={SIDE_SHARE_DEFAULT}
            step={2}
            bigStep={10}
            precision={1}
            scale={() => splitWidth() / 100 || 1}
            controls={sideId}
            valueText={(v) => `Side chat ${Math.round(v)} percent`}
            onPreview={(v) =>
              split.current?.style.setProperty("--fd-side", String(v))
            }
            onCommit={(v) =>
              setShareStored(v === SIDE_SHARE_DEFAULT ? "" : String(v))
            }
          />
        </SideChat>
      )}
    </div>
  );

  // Read only through grants that don't cover the current load: nothing to
  // ask about, so no composer, whichever view the link names.
  if (access === "none")
    return (
      <div className="ak-chat">
        <ChatBar
          title={view.kind === "analyst" ? "Earlier question" : "Founder"}
        >
          {picker}
        </ChatBar>
        <div className="ak-scroll ak-chat--empty">
          <NotShared />
        </div>
      </div>
    );

  if (view.kind === "analyst") {
    const asked = threadsOf(questions.data?.questions || []);
    return paned(
      <ThreadView
        key={view.id}
        readOnly
        thread={view.id}
        title={asked.find((t) => t.id === view.id)?.questions[0]?.question}
        load={load}
        budget={questions.data?.budget}
        picker={picker}
        notice={
          <>
            <PartNote />
            <LoadNotice selection={selection} />
          </>
        }
        onBack={() => go({ new: true })}
      />,
    );
  }

  if (view.kind === "chat")
    return paned(
      <div className="ak-chat">
        <ChatBar title={thread.data?.thread.title || "Thread"}>
          {picker}
        </ChatBar>
        <FounderChat
          key={chat}
          id={chat}
          takeFocus={takeFocus}
          onSent={sent}
          onNewChat={() => go({ new: true })}
        />
      </div>,
    );

  const runtime = where && where.runtime !== "api" && (
    <RuntimeLine
      runtime={where.runtime}
      state={where.state}
      helper={where.helper}
      thread={false}
    />
  );

  // Nothing loaded: the Analyst has nothing to answer from, but Founder can
  // load data, or say how (a grantee's can't: it only reads).
  const nothing = selection.choice.kind === "none" && !selection.pending;
  const name = ontologyName(ontology);
  return paned(
    <div className="ak-chat">
      <ChatBar>{picker}</ChatBar>
      <div className="ak-scroll">
        <div className="ak-start fd-start" data-replay-block>
          <div className="fd-hero">
            <LoadNotice selection={selection} />
            {/* Said to nobody who can't ask: the composer's place says why. */}
            <h1 className={ended ? "hf-sr-only" : "ak-hello"}>
              What do you want to know about {name}?
            </h1>
            <PartNote />
            {nothing && !ended && (
              <p className="fd-note">
                {grantee
                  ? "Nothing shared with you is loaded yet."
                  : "Nothing is loaded yet, so Founder can’t answer questions about the data until it is; it can help you load it."}
              </p>
            )}
            {runtime}
            <Composer
              key={seed.n}
              takeFocus={takeFocus}
              threadId=""
              runtime={where?.runtime ?? "api"}
              hostState={where?.state ?? "ready"}
              placeholder={
                grantee
                  ? "Ask about the data shared with you…"
                  : preview ||
                    `Ask about ${name}, or ask Founder to do something…`
              }
              initialText={seed.text}
              minRows={3}
              onSent={sent}
            />
          </div>
          {!ended && (
            <div className="fd-tail">
              {starting && load && (
                <AskStart
                  load={load}
                  where="founder"
                  asked={asked?.o === o ? asked.id : null}
                  onAsked={(id) => setAsked({ o, id })}
                />
              )}
              <FounderSuggestions
                ontologyId={o}
                name={name}
                versioned={!!ontology?.currentVersionId}
                questions={suggestions}
                asking={starting}
                onPreview={setPreview}
                onPick={(prompt) => {
                  setPreview("");
                  setSeed((s) => ({ text: prompt, n: s.n + 1 }));
                }}
              />
            </div>
          )}
        </div>
      </div>
    </div>,
  );
}

const isGone = (e: unknown) => e instanceof ApiError && e.status === 404;

/**
 * One of Founder's threads as a chat: a part reader's note, where it runs
 * (a helper's state), its turns, and its composer, which replies to it.
 */
function FounderChat({
  id,
  takeFocus,
  onSent,
  onNewChat,
}: {
  id: string;
  takeFocus: ComposerFocus;
  onSent: (id: string) => void;
  onNewChat: () => void;
}) {
  const { id: ws } = useWorkspace(),
    part = useReadsPart();
  const thread = useQuery({
    ...agentQueries.thread(ws, id),
    retry: false,
  });
  const where = useThreadRuntime(id, thread.data);
  return (
    <div className="fd-chat" data-replay-block>
      {part && (
        <div className="fd-notice">
          <PartNote />
        </div>
      )}
      {where && where.runtime !== "api" && (
        <RuntimeLine
          runtime={where.runtime}
          state={where.state}
          helper={where.helper}
          thread
        />
      )}
      <Transcript
        data={thread.data}
        loading={thread.isPending}
        failed={thread.isError && !isGone(thread.error)}
        onRetry={() => void thread.refetch()}
      />
      <div className="fd-composer">
        <Composer
          threadId={id}
          thread={thread.data}
          takeFocus={takeFocus}
          runtime={where?.runtime ?? "api"}
          hostState={where?.state ?? "ready"}
          placeholder="Reply to Founder…"
          minRows={1}
          onSent={onSent}
          onNewChat={onNewChat}
        />
      </div>
    </div>
  );
}

/**
 * The thread open to the side of the page's own: a full chat under a slim
 * bar with its title and Close. One deleted elsewhere closes.
 */
function SideChat({
  id,
  paneId,
  takeFocus,
  onSent,
  onNewChat,
  onClose,
  children,
}: {
  id: string;
  paneId: string;
  takeFocus: ComposerFocus;
  onSent: (id: string) => void;
  // In the main pane.
  onNewChat: () => void;
  onClose: () => void;
  // The line between it and the main pane.
  children: ReactNode;
}) {
  const { id: ws } = useWorkspace();
  const thread = useQuery({
    ...agentQueries.thread(ws, id),
    retry: false,
  });
  const gone = isGone(thread.error);
  useEffect(() => {
    if (gone) onClose();
  }, [gone]);
  const title = thread.data?.thread.title || "Thread";
  return (
    <section id={paneId} className="ak-chat fd-side" aria-label="Side chat">
      {children}
      <header className="ak-bar">
        <h2 className="ak-bar-title" title={title}>
          {title}
        </h2>
        <IconButton
          size="sm"
          icon={X}
          label="Close the side chat"
          onClick={onClose}
        />
      </header>
      <FounderChat
        id={id}
        takeFocus={takeFocus}
        onSent={onSent}
        onNewChat={onNewChat}
      />
    </section>
  );
}
