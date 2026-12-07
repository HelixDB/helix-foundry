import "./ask.css";
import { useState } from "react";
import {
  Link,
  useLocation,
  useNavigate,
  useSearchParams,
} from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  Columns2,
  ExternalLink,
  Link as LinkIcon,
  SquarePen,
  Trash2,
} from "lucide-react";
import { FOUNDER } from "../../../shared/deployment";
import {
  ButtonLink,
  ConfirmDialog,
  ContextMenu,
  MenuItem,
  MenuSeparator,
  SkeletonText,
  SourceLogo,
  contextMenuTrigger,
  cx,
  formatDate,
  readStorage,
  useMedia,
  useNow,
  writeStorage,
  type ContextMenuAt,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { WorkMark } from "../agent/dock";
import { threadKey } from "../agent/model";
import { agentQueries, deleteAgentThread } from "../agent/queries";
import { readAccess } from "../workspace/access-model";
import { AskThreads } from "./ask-threads";
import { askOntologyId, threadGroups, threadsOf } from "./ask-model";
import {
  founderParams,
  founderSide,
  founderThreads,
  founderView,
  shortAgo,
  threadsPollMs,
  type FounderOpen,
} from "./founder-model";
import { withLoad } from "./model";
import { ontologyQueries, questionQueries } from "./queries";

// Ask's threads in the shell's sidebar, under the sections (on a phone, in
// its drawer). Where the build has Founder: New chat, Founder's threads by
// recency (the dock's list: one list wherever Founder is asked; a grantee's
// only those it made whose grants it still holds), one line each: its
// title, a Slack mark for one started in Slack, and when it last changed,
// or the Working mark while a turn of it is queued or running (the list is
// read every 2s while one is, else every 15s). The thread in the page's
// main pane is current, the one open to the side marked lighter. A row's
// context menu (right-click, the ContextMenu key or Shift+F10) opens it,
// opens it to the side (from 1100px), in a new browser tab, copies its link
// or deletes it. Then the open ontology's Analyst threads from before
// Founder (a grantee’s own questions), under Earlier questions, each opened
// read only. Else, and where the WFE has Founder off, the Analyst's threads
// (ask-threads.tsx). Rendered outside the ontology's scope: it reads the
// ontology from the path, and its links keep the page's `?load=`.

/** The ask section's sidebar content: Founder's threads, or the Analyst's. */
export function AskSidebar({ onNavigate }: { onNavigate?: () => void }) {
  return FOUNDER ? (
    <FounderThreads onNavigate={onNavigate} />
  ) : (
    <AskThreads onNavigate={onNavigate} />
  );
}

/** Where Founder's page shows two threads side by side. */
export const SIDE_BY_SIDE = "(min-width: 1100px)";

/** A thread's row, as its context menu and delete confirmation name it. */
type Row = { id: string; title: string };

export function FounderThreads({ onNavigate }: { onNavigate?: () => void }) {
  const { id: ws, notify } = useWorkspace(),
    qc = useQueryClient(),
    navigate = useNavigate(),
    { pathname } = useLocation(),
    [params] = useSearchParams(),
    wide = useMedia(SIDE_BY_SIDE),
    now = useNow(30_000);
  const o = askOntologyId(pathname);
  const threads = useQuery({
    ...agentQueries.threads(ws),
    refetchInterval: (q) =>
      q.state.data === "off" ? false : threadsPollMs(q.state.data?.threads),
  });
  const [menu, setMenu] = useState<(Row & { at: ContextMenuAt }) | null>(null);
  const [deleting, setDeleting] = useState<Row | null>(null);
  if (threads.data === "off") return <AskThreads onNavigate={onNavigate} />;
  const list = threads.data?.threads;
  const view = founderView(params),
    open = view.kind === "chat" ? view.id : "",
    side = wide ? founderSide(params) : undefined;
  // Off an ontology's page, /ask opens the last one opened and keeps the
  // query.
  const at = (q: URLSearchParams) =>
    (o ? paths.ask(o) : "/ask") + (q.size ? `?${q}` : "");
  const link = (to: FounderOpen) => at(founderParams(params, to));
  // A thread on its own, for another tab or someone else: its load kept.
  const alone = (id: string) =>
    at(
      founderParams(
        new URLSearchParams(
          params.get("load") ? { load: params.get("load")! } : {},
        ),
        { chat: id },
      ),
    );
  const copy = (id: string) =>
    void navigator.clipboard
      .writeText(`${window.location.origin}${alone(id)}`)
      .then(() => notify("Copied the link."))
      .catch(() => notify("Couldn’t copy the link.", true));
  const remove = async (id: string) => {
    try {
      await deleteAgentThread(ws, id);
    } catch (e) {
      notify((e as Error).message, true);
      return;
    } finally {
      setDeleting(null);
    }
    if (readStorage(threadKey(ws)) === id) writeStorage(threadKey(ws), null);
    if (id === open) navigate(link({ new: true }));
    else if (id === side) navigate(link({ side: null }));
    qc.removeQueries({ queryKey: [ws, "agent", "thread", id] });
    await qc.invalidateQueries({ queryKey: [ws, "agent", "threads"] });
  };
  return (
    <div className="ak-panel">
      <div className="ak-panel-head">
        <ButtonLink
          to={link({ new: true })}
          icon={SquarePen}
          className="ak-new"
          aria-current={view.kind === "new" ? "page" : undefined}
          onClick={onNavigate}
        >
          New chat
        </ButtonLink>
      </div>
      <nav className="ak-threads" aria-label="Threads">
        {threads.isPending ? (
          <div className="ak-threads-note" aria-busy="true">
            <SkeletonText lines={3} />
          </div>
        ) : threads.isError ? (
          <p className="ak-threads-note" role="alert">
            Couldn’t read the threads: {threads.error.message}{" "}
            <button
              type="button"
              className="ak-retry"
              onClick={() => void threads.refetch()}
            >
              Retry
            </button>
          </p>
        ) : !list?.length ? (
          <p className="ak-threads-note">
            Nothing asked yet. Your chats with Founder stay here.
          </p>
        ) : (
          threadGroups(founderThreads(list), new Date(now)).map((g) => (
            <section key={g.label} className="ak-group">
              <h2>{g.label}</h2>
              <ul aria-label={g.label}>
                {g.threads.map((t) => (
                  <li key={t.id}>
                    <Link
                      to={link({ chat: t.id })}
                      onClick={onNavigate}
                      className={cx(
                        "ak-thread",
                        "ak-thread--line",
                        t.id === open && "is-active",
                        t.id === side && "is-side",
                      )}
                      aria-current={t.id === open ? "page" : undefined}
                      title={t.title}
                      {...contextMenuTrigger((at) =>
                        setMenu({ id: t.id, title: t.title, at }),
                      )}
                    >
                      <span className="ak-thread-title">{t.title}</span>
                      {t.id === side && (
                        <span className="hf-sr-only">, open to the side</span>
                      )}
                      {/* Started in Slack, through Helix Foundry's app. */}
                      {t.slack && <SourceLogo source="slack" size={14} />}
                      {t.live ? (
                        <WorkMark label="Working" />
                      ) : (
                        <time
                          className="ak-thread-when"
                          dateTime={t.last}
                          title={t.last ? formatDate(t.last) : undefined}
                        >
                          {shortAgo(t.last, now)}
                        </time>
                      )}
                    </Link>
                  </li>
                ))}
              </ul>
            </section>
          ))
        )}
        {o && (
          <AnalystThreads
            key={o}
            ontologyId={o}
            open={view.kind === "analyst" ? view.id : ""}
            now={now}
            onNavigate={onNavigate}
          />
        )}
      </nav>
      {menu && (
        <ContextMenu
          label={`Thread: ${menu.title}`}
          at={menu.at}
          onClose={() => setMenu(null)}
        >
          <MenuItem
            icon={ArrowRight}
            to={link({ chat: menu.id })}
            onSelect={onNavigate}
          >
            Open
          </MenuItem>
          {wide && (
            <MenuItem
              icon={Columns2}
              to={link({ side: menu.id })}
              disabled={menu.id === open || menu.id === side}
              onSelect={onNavigate}
            >
              Open to the side
            </MenuItem>
          )}
          <MenuItem icon={ExternalLink} href={alone(menu.id)} external>
            Open in new browser tab
          </MenuItem>
          <MenuItem icon={LinkIcon} onSelect={() => copy(menu.id)}>
            Copy link
          </MenuItem>
          <MenuSeparator />
          <MenuItem
            icon={Trash2}
            danger
            onSelect={() => setDeleting({ id: menu.id, title: menu.title })}
          >
            Delete
          </MenuItem>
        </ContextMenu>
      )}
      {deleting && (
        <ConfirmDialog
          title="Delete this thread?"
          description={`“${deleting.title}”: its messages and the actions it prepared go with it. An answer still being written stops.`}
          confirmLabel="Delete"
          tone="danger"
          onCancel={() => setDeleting(null)}
          onConfirm={() => remove(deleting.id)}
        />
      )}
    </div>
  );
}

/**
 * The ontology's Analyst threads from before Founder, read only: nothing
 * while they're read or when there are none, as they are history.
 */
function AnalystThreads({
  ontologyId: o,
  open,
  now,
  onNavigate,
}: {
  ontologyId: string;
  open: string;
  now: number;
  onNavigate?: () => void;
}) {
  const me = useWorkspace(),
    { id: ws } = me,
    [params] = useSearchParams();
  const ontology = useQuery(ontologyQueries.ontology(ws, o)).data?.ontology;
  const unread = !!ontology && readAccess(me, ontology) === "none";
  const list = useQuery({
    ...questionQueries.list(ws, o),
    enabled: !!ontology && !unread,
  });
  const threads = threadsOf(list.data?.questions || []);
  if (list.isError)
    return (
      <p className="ak-threads-note" role="alert">
        Couldn’t read the earlier questions: {list.error.message}{" "}
        <button
          type="button"
          className="ak-retry"
          onClick={() => void list.refetch()}
        >
          Retry
        </button>
      </p>
    );
  if (!threads.length) return null;
  return (
    <section className="ak-group">
      <h2>Earlier questions</h2>
      <ul aria-label="Earlier questions">
        {threads.map((t) => {
          const first = t.questions[0]!;
          return (
            <li key={t.id}>
              <Link
                to={withLoad(
                  paths.ask(o, { thread: t.id }),
                  params.get("load"),
                )}
                onClick={onNavigate}
                className={cx(
                  "ak-thread",
                  "ak-thread--line",
                  t.id === open && "is-active",
                )}
                aria-current={t.id === open ? "page" : undefined}
                title={first.question}
              >
                <span className="ak-thread-title">{first.question}</span>
                {t.live ? (
                  <WorkMark label="Answering" />
                ) : (
                  <time
                    className="ak-thread-when"
                    dateTime={t.last}
                    title={t.last ? formatDate(t.last) : undefined}
                  >
                    {shortAgo(t.last, now)}
                  </time>
                )}
              </Link>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
