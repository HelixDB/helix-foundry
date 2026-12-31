import "./ask.css";
import { useEffect, useRef, useState, type DragEvent } from "react";
import {
  Link,
  useLocation,
  useNavigate,
  useSearchParams,
} from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Archive,
  ArchiveRestore,
  ArrowRight,
  ChevronRight,
  Columns2,
  ExternalLink,
  Folder,
  FolderMinus,
  FolderPlus,
  Link as LinkIcon,
  MoreHorizontal,
  Pencil,
  Pin,
  PinOff,
  Plus,
  SquarePen,
  Trash2,
} from "lucide-react";
import type { FoundryAgentThreadGroup } from "../../../shared/wfe";
import { FOUNDER } from "../../../shared/deployment";
import {
  useCopy,
  ConfirmDialog,
  ContextMenu,
  DropdownMenu,
  IconButton,
  MenuItem,
  MenuLabel,
  MenuSeparator,
  SkeletonText,
  SourceLogo,
  contextMenuTrigger,
  RelativeTime,
  cx,
  readStorage,
  useIntentPrefetch,
  useMedia,
  useNow,
  useStoredState,
  writeStorage,
  type ContextMenuAt,
} from "../../kit";
import { paths } from "../../paths";
import { composing, useWorkspace } from "../../ui";
import { WorkMark } from "../agent/dock";
import { threadKey } from "../agent/model";
import {
  agentQueries,
  changeThreads,
  createThreadGroup,
  deleteAgentThread,
  moreThreads,
} from "../agent/queries";
import { readAccess } from "../workspace/access-model";
import { useAreaAccess } from "../workspace/roles-access";
import { AskThreads, ShowMore } from "./ask-threads";
import { askOntologyId, threadsOf } from "./ask-model";
import {
  SIDE_BY_SIDE,
  founderParams,
  founderSide,
  founderThreads,
  founderView,
  threadsPollMs,
  type FounderOpen,
  type FounderThread,
} from "./founder-model";
import { withLoad } from "./model";
import { moreQuestions, ontologyQueries, questionQueries } from "./queries";
import {
  GROUPS_MAX,
  GROUP_NAME_MAX,
  groupNameProblem,
  isSettled,
  moveTo,
  organizeThreads,
  placeOf,
  type ThreadChange,
  type ThreadPlace,
} from "./thread-organize";
import { errorText } from "../../api";

// Ask's threads in the shell's sidebar, under the sections (on a phone, in
// its drawer). Where the build has Founder: a "Threads" head whose + offers
// New thread and New group, then Founder's threads (the dock's list: one
// list wherever Founder is asked; a grantee's only those it made whose
// grants it still holds) as the person keeps them (thread-organize.ts):
// Pinned, each of their groups as a folder (closed ones remembered per
// browser), the rest by recency, and Settled, closed until opened, which
// also holds the open ontology's Analyst threads from before Founder (a
// grantee’s own questions) under Earlier questions, each opened read only.
// A row is one line: its title, a Slack mark for one started in Slack, and
// when it last changed, or the Working mark while a turn of it is queued or
// running (the list is read every 2s while one is, else every 15s, and
// what has settled is worked out again every 30s). The thread in the page's
// main pane is current, the one open to the side marked lighter. A row's
// context menu (right-click, the ContextMenu key or Shift+F10) opens it,
// opens it to the side (from 1100px), in a new browser tab, copies its
// link, pins it, settles it, moves it to a group, or deletes it; a row
// dragged onto Pinned, a group, the ungrouped or Settled goes there. Pins,
// groups and settling show at once and are put back when the WFE refuses
// them. Else, and where the WFE has Founder off, the Analyst's threads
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

/** A thread's row, as its context menu and delete confirmation name it. */
type Row = { id: string; title: string };
/** The group name being typed: a new group (to move a thread into), or a rename. */
type Naming = { kind: "new"; move?: string } | { kind: "rename"; id: string };
/** What a dragged row carries. */
const DRAG_TYPE = "application/x-foundry-thread";

export function FounderThreads({ onNavigate }: { onNavigate?: () => void }) {
  const { id: ws, notify } = useWorkspace(),
    copyText = useCopy(),
    qc = useQueryClient(),
    // A row's thread is read while the pointer rests on it.
    intent = useIntentPrefetch(),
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
  const earlier = useEarlierQuestions(o);
  // Founder at View (Settings › Roles): the threads only read, so nothing
  // starts, moves, renames or deletes one.
  const edit = useAreaAccess("founder") === "edit";
  const [menu, setMenu] = useState<(Row & { at: ContextMenuAt }) | null>(null);
  const [deleting, setDeleting] = useState<Row | null>(null);
  const [naming, setNaming] = useState<Naming | null>(null);
  // The row being dragged, and the place it is over.
  const [dragging, setDragging] = useState<string | null>(null),
    [over, setOver] = useState<string | null>(null);
  // Closed groups (by id), and whether Settled is open, per browser.
  const [closedRaw, setClosed] = useStoredState(
      `foundry.founder.groups.closed:${ws}`,
      "",
    ),
    [settledOpen, setSettledOpen] = useStoredState(
      `foundry.founder.settled.open:${ws}`,
      "",
    );
  const closed = new Set(closedRaw.split(" ").filter(Boolean));
  const data = threads.data === "off" ? undefined : threads.data,
    list = data?.threads,
    groups = data?.groups || [],
    autoSettle = data?.autoSettle;
  const view = founderView(params),
    open = view.kind === "chat" ? view.id : "",
    side = wide ? founderSide(params) : undefined;
  // The folder holding the page's thread opens, once each time the URL
  // changes (and once the list is read).
  const openThread = list?.find((t) => t.id === open),
    openPlace = openThread && placeOf(openThread, groups, autoSettle, now);
  const holder =
    view.kind === "analyst" || openPlace?.kind === "settled"
      ? "settled"
      : openPlace?.kind === "group"
        ? openPlace.id
        : "";
  // Only when the URL or the list's arrival changes, not as it is kept.
  useEffect(() => {
    if (holder === "settled") setSettledOpen("open");
    else if (holder)
      setClosed((c) =>
        c
          .split(" ")
          .filter((x) => x && x !== holder)
          .join(" "),
      );
  }, [open, view.kind, !!list]);
  if (threads.data === "off") return <AskThreads onNavigate={onNavigate} />;
  const toggle = (key: string) =>
    setClosed(
      [...closed]
        .filter((x) => x !== key)
        .concat(closed.has(key) ? [] : [key])
        .join(" "),
    );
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
    void copyText(`${window.location.origin}${alone(id)}`, "the link");
  const remove = async (id: string) => {
    try {
      await deleteAgentThread(ws, id);
    } catch (e) {
      notify(errorText(e), true);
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
  const change = (c: ThreadChange) =>
    void changeThreads(qc, ws, c).catch((e: unknown) =>
      notify(errorText(e), true),
    );
  const patch = (id: string, p: Parameters<typeof moveTo>[1]) => {
    const t = list?.find((x) => x.id === id);
    const req = t && moveTo(t, p, groups, autoSettle, now);
    if (req) change({ kind: "thread", id, patch: req });
  };
  // A new group's name, or a group's new one: checked as the WFE checks it,
  // a thread waiting to go in moved once the group is made.
  const name = async (n: Naming, value: string | null) => {
    setNaming(null);
    const current = n.kind === "rename" && groups.find((g) => g.id === n.id);
    if (value === null || (current && current.name === value.trim())) return;
    const problem = groupNameProblem(
      value,
      groups,
      n.kind === "rename" ? n.id : undefined,
    );
    if (problem) return notify(problem, true);
    if (n.kind === "rename")
      return change({ kind: "renameGroup", id: n.id, name: value.trim() });
    try {
      const g = await createThreadGroup(qc, ws, value.trim());
      if (n.move) patch(n.move, { kind: "group", id: g.id });
    } catch (e) {
      notify(errorText(e), true);
    }
  };
  const newGroup = (move?: string) =>
    groups.length >= GROUPS_MAX
      ? notify(
          `You have ${GROUPS_MAX} groups, the most there can be: delete one first.`,
          true,
        )
      : setNaming({ kind: "new", move });
  // Where a row can be dropped: a place, said by its key while one is over.
  const drop = (key: string, to: ThreadPlace, className?: string) => ({
    className: cx(className, over === key && "is-over"),
    onDragOver: (e: DragEvent) => {
      if (!dragging) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = "move";
      setOver(key);
    },
    onDragLeave: (e: DragEvent) => {
      if (!e.currentTarget.contains(e.relatedTarget as Node | null))
        setOver((x) => (x === key ? null : x));
    },
    onDrop: (e: DragEvent) => {
      e.preventDefault();
      const id = e.dataTransfer.getData(DRAG_TYPE) || dragging;
      setDragging(null);
      setOver(null);
      if (id) patch(id, to);
    },
  });
  const laid = list && organizeThreads(list, groups, autoSettle, now);
  // While a row is dragged, the places it isn't in show even when empty,
  // to drop it on.
  const dragged = dragging && list?.find((t) => t.id === dragging),
    from = dragged && placeOf(dragged, groups, autoSettle, now).kind;
  const row = (t: FounderThread) => (
    <ThreadRow
      key={t.id}
      t={t}
      to={link({ chat: t.id })}
      open={t.id === open}
      side={t.id === side}
      onNavigate={onNavigate}
      intent={intent(() => {
        // One that read its person's Gmail is read only once opened.
        if (!t.mail) void qc.prefetchQuery(agentQueries.thread(ws, t.id));
      })}
      edit={edit}
      menuOpen={menu?.id === t.id}
      onMenu={(at) => setMenu({ id: t.id, title: t.title, at })}
      onDrag={(e) => {
        if (!e) return void (setDragging(null), setOver(null));
        e.dataTransfer.setData(DRAG_TYPE, t.id);
        e.dataTransfer.effectAllowed = "move";
        // After the drag has started: changing the list as it starts (the
        // empty places it may go) would end it.
        setTimeout(() => setDragging(t.id));
      }}
    />
  );
  const menuThread = menu && list?.find((t) => t.id === menu.id);
  const menuPlace = menuThread && placeOf(menuThread, groups, autoSettle, now);
  const settledCount = (laid?.settled.length || 0) + earlier.threads.length;
  return (
    <div className="ak-panel">
      <div className="ak-threads-head">
        <h2>Threads</h2>
        {edit && (
          <DropdownMenu
            label="New…"
            align="end"
            triggerClassName="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
            trigger={
              <span className="ak-threads-new" title="New thread or group">
                <Plus size={15} aria-hidden />
              </span>
            }
          >
            <MenuItem
              icon={SquarePen}
              to={link({ new: true })}
              onSelect={onNavigate}
            >
              New thread
            </MenuItem>
            <MenuItem icon={FolderPlus} onSelect={() => newGroup()}>
              New group
            </MenuItem>
          </DropdownMenu>
        )}
      </div>
      <nav className="ak-threads" aria-label="Threads">
        {threads.isPending ? (
          <div className="ak-threads-note" aria-busy="true">
            <SkeletonText lines={3} />
          </div>
        ) : threads.isError ? (
          <p className="ak-threads-note" role="alert">
            Couldn’t read the threads. {errorText(threads.error)}{" "}
            <button
              type="button"
              className="ak-retry"
              onClick={() => void threads.refetch()}
            >
              Retry
            </button>
          </p>
        ) : (
          laid && (
            <>
              {!list?.length && !groups.length && naming?.kind !== "new" && (
                <p className="ak-threads-note">
                  Nothing asked yet. Your chats with Founder stay here.
                </p>
              )}
              {(laid.pinned.length > 0 || (from && from !== "pinned")) && (
                <section {...drop("pinned", { kind: "pinned" }, "ak-group")}>
                  <h2>Pinned</h2>
                  <ul aria-label="Pinned">
                    {founderThreads(laid.pinned).map(row)}
                  </ul>
                  {!laid.pinned.length && (
                    <p className="ak-threads-note">Drop here to pin.</p>
                  )}
                </section>
              )}
              {naming?.kind === "new" && (
                <div className="ak-folder-head">
                  <Folder size={14} aria-hidden className="ak-folder-icon" />
                  <GroupName
                    value=""
                    label="New group"
                    onDone={(v) => void name(naming, v)}
                  />
                </div>
              )}
              {laid.groups.map(({ group: g, threads: ts }) => (
                <section
                  key={g.id}
                  {...drop(g.id, { kind: "group", id: g.id }, "ak-folder")}
                >
                  <GroupHead
                    group={g}
                    count={ts.length}
                    open={!closed.has(g.id)}
                    renaming={naming?.kind === "rename" && naming.id === g.id}
                    edit={edit}
                    onToggle={() => toggle(g.id)}
                    onRename={() => setNaming({ kind: "rename", id: g.id })}
                    onRenamed={(v) =>
                      void name({ kind: "rename", id: g.id }, v)
                    }
                    onDelete={() => change({ kind: "deleteGroup", id: g.id })}
                  />
                  {!closed.has(g.id) && (
                    <ul className="ak-folder-list" aria-label={g.name}>
                      {founderThreads(ts).map(row)}
                    </ul>
                  )}
                </section>
              ))}
              {(laid.ungrouped.length > 0 ||
                (from && from !== "ungrouped")) && (
                <section
                  {...drop("ungrouped", { kind: "ungrouped" }, "ak-group")}
                >
                  <ul
                    aria-label={
                      laid.pinned.length || groups.length
                        ? "Other threads"
                        : "Threads"
                    }
                  >
                    {founderThreads(laid.ungrouped).map(row)}
                  </ul>
                  {!laid.ungrouped.length && (
                    <p className="ak-threads-note">
                      Drop here to take it out of its group.
                    </p>
                  )}
                </section>
              )}
            </>
          )
        )}
        {(settledCount > 0 ||
          earlier.error ||
          (from && from !== "settled" && !dragged.live)) && (
          <section {...drop("settled", { kind: "settled" }, "ak-folder")}>
            <div className="ak-folder-head">
              <button
                type="button"
                className="ak-folder-toggle"
                aria-expanded={settledOpen === "open"}
                onClick={() => setSettledOpen(settledOpen ? "" : "open")}
              >
                <ChevronRight size={14} aria-hidden className="ak-chevron" />
                <span className="ak-folder-name">Settled</span>
                <span className="ak-folder-count">{settledCount}</span>
              </button>
            </div>
            {settledOpen === "open" && laid && (
              <ul className="ak-folder-list" aria-label="Settled threads">
                {founderThreads(laid.settled).map(row)}
              </ul>
            )}
            {settledOpen === "open" && o && (
              <EarlierQuestions
                ontologyId={o}
                earlier={earlier}
                open={view.kind === "analyst" ? view.id : ""}
                onNavigate={onNavigate}
              />
            )}
          </section>
        )}
        {/* Under Settled, where most of what is older goes. */}
        {data?.nextPageToken && (
          <ShowMore read={() => moreThreads(qc, ws)}>
            Show older threads
          </ShowMore>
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
          {edit && menuThread && menuPlace && (
            <>
              <MenuSeparator />
              {menuPlace.kind === "pinned" ? (
                <MenuItem
                  icon={PinOff}
                  onSelect={() =>
                    change({
                      kind: "thread",
                      id: menu.id,
                      patch: { pinned: false },
                    })
                  }
                >
                  Unpin
                </MenuItem>
              ) : (
                <MenuItem
                  icon={Pin}
                  onSelect={() => patch(menu.id, { kind: "pinned" })}
                >
                  Pin
                </MenuItem>
              )}
              {isSettled(menuThread, autoSettle, now) ? (
                <MenuItem
                  icon={ArchiveRestore}
                  onSelect={() =>
                    change({
                      kind: "thread",
                      id: menu.id,
                      patch: { settle: "FOUNDRY_THREAD_SETTLE_KEPT" },
                    })
                  }
                >
                  Unsettle
                </MenuItem>
              ) : (
                <MenuItem
                  icon={Archive}
                  disabled={!!menuThread.live}
                  onSelect={() => patch(menu.id, { kind: "settled" })}
                >
                  Settle
                </MenuItem>
              )}
              <MenuSeparator />
              <MenuLabel>Move to group</MenuLabel>
              {groups.map((g) => (
                <MenuItem
                  key={g.id}
                  checked={menuThread.groupId === g.id}
                  onSelect={() => patch(menu.id, { kind: "group", id: g.id })}
                >
                  {g.name}
                </MenuItem>
              ))}
              {menuThread.groupId &&
                groups.some((g) => g.id === menuThread.groupId) && (
                  <MenuItem
                    icon={FolderMinus}
                    onSelect={() => patch(menu.id, { kind: "ungrouped" })}
                  >
                    No group
                  </MenuItem>
                )}
              <MenuItem icon={FolderPlus} onSelect={() => newGroup(menu.id)}>
                New group…
              </MenuItem>
            </>
          )}
          {edit && (
            <>
              <MenuSeparator />
              <MenuItem
                icon={Trash2}
                danger
                onSelect={() => setDeleting({ id: menu.id, title: menu.title })}
              >
                Delete
              </MenuItem>
            </>
          )}
        </ContextMenu>
      )}
      {deleting && (
        <ConfirmDialog
          title={`Delete “${deleting.title}”?`}
          description="Its messages and the actions it prepared go with it. An answer still being written stops."
          confirmLabel="Delete thread"
          permanent
          tone="danger"
          onCancel={() => setDeleting(null)}
          onConfirm={() => remove(deleting.id)}
        />
      )}
    </div>
  );
}

/**
 * One of Founder's threads in the sidebar: a link, dragged to move it, with
 * its menu on a right-click, the ContextMenu key or Shift+F10, its More
 * button (shown while the row is hovered or focused, and always on a touch
 * screen) and, on a touch screen, a long press: iOS fires no contextmenu on
 * a held link (it previews the link instead), and drags nothing to drop.
 */
function ThreadRow({
  t,
  to,
  open,
  side,
  edit,
  menuOpen,
  onNavigate,
  intent,
  onMenu,
  onDrag,
}: {
  t: FounderThread;
  intent: ReturnType<ReturnType<typeof useIntentPrefetch>>;
  to: string;
  open: boolean;
  side: boolean;
  // Founder at Edit: the row drags to move it.
  edit: boolean;
  // Its menu is open.
  menuOpen: boolean;
  onNavigate?: () => void;
  onMenu: (at: ContextMenuAt) => void;
  // A drag starting (its event), or ending (null).
  onDrag: (e: DragEvent | null) => void;
}) {
  const touch = useMedia("(hover: none)");
  // A finger held still for LONG_PRESS opens the menu where it is; the
  // click its lift then sends doesn't open the thread.
  const press = useRef<{ x: number; y: number; timer: number } | null>(null),
    pressed = useRef(false),
    // Whether its menu was open as More was pressed: that press closes it
    // (the menu's own outside press, after this one), and its click, which
    // may come after the menu has gone, mustn't open it again.
    wasOpen = useRef(false);
  const release = () => {
    if (press.current) clearTimeout(press.current.timer);
    press.current = null;
  };
  useEffect(() => release, []);
  return (
    <li className="ak-thread-row">
      <Link
        to={to}
        onClick={(e) => {
          if (pressed.current) {
            pressed.current = false;
            e.preventDefault();
            return;
          }
          onNavigate?.();
        }}
        className={cx(
          "ak-thread",
          "ak-thread--line",
          open && "is-active",
          side && "is-side",
        )}
        aria-current={open ? "page" : undefined}
        title={t.title}
        {...intent}
        draggable={edit && !touch}
        onDragStart={onDrag}
        onDragEnd={() => onDrag(null)}
        onPointerDown={(e) => {
          // The press is also the touch's sign it opens (intent's own).
          intent.onPointerDown();
          pressed.current = false;
          if (e.pointerType !== "touch") return;
          const el = e.currentTarget,
            x = e.clientX,
            y = e.clientY;
          release();
          press.current = {
            x,
            y,
            timer: window.setTimeout(() => {
              press.current = null;
              pressed.current = true;
              navigator.vibrate?.(10);
              onMenu({ x, y, from: el });
            }, LONG_PRESS),
          };
        }}
        onPointerMove={(e) => {
          const p = press.current;
          // A scroll of the list, not a press.
          if (p && Math.hypot(e.clientX - p.x, e.clientY - p.y) > 8) release();
        }}
        onPointerUp={release}
        onPointerCancel={release}
        {...contextMenuTrigger(onMenu)}
      >
        <span className="ak-thread-title">{t.title}</span>
        {side && <span className="hf-sr-only">, open to the side</span>}
        {/* Started in Slack, through Helix Foundry's app. */}
        {t.slack && <SourceLogo source="slack" size={14} />}
        {t.live ? (
          <WorkMark label="Working" />
        ) : (
          <RelativeTime value={t.last} compact className="ak-thread-when" />
        )}
      </Link>
      {/* A sibling of the link: a button can't sit inside it. */}
      <IconButton
        size="sm"
        icon={MoreHorizontal}
        label={`More actions for ${t.title}`}
        className="ak-thread-more"
        aria-haspopup="menu"
        aria-expanded={menuOpen}
        onPointerDown={() => {
          wasOpen.current = menuOpen;
        }}
        onClick={(e) => {
          if (wasOpen.current) {
            wasOpen.current = false;
            return;
          }
          const r = e.currentTarget.getBoundingClientRect();
          onMenu({ x: r.left, y: r.bottom + 4, from: e.currentTarget });
        }}
      />
    </li>
  );
}

// How long a finger rests on a thread before its menu opens.
const LONG_PRESS = 500;

/** A group's folder row: open or close it, and its menu (Rename, Delete group). */
function GroupHead({
  group: g,
  count,
  open,
  renaming,
  edit,
  onToggle,
  onRename,
  onRenamed,
  onDelete,
}: {
  group: FoundryAgentThreadGroup;
  count: number;
  open: boolean;
  renaming: boolean;
  onToggle: () => void;
  onRename: () => void;
  onRenamed: (name: string | null) => void;
  onDelete: () => void;
  // Founder at Edit: the group has its menu.
  edit: boolean;
}) {
  const [menu, setMenu] = useState<ContextMenuAt | null>(null);
  // Enter or Escape in the name gives the focus back to the row; leaving
  // the field for elsewhere leaves it there.
  const toggle = useRef<HTMLButtonElement>(null),
    wasRenaming = useRef(renaming);
  useEffect(() => {
    if (
      wasRenaming.current &&
      !renaming &&
      document.activeElement === document.body
    )
      toggle.current?.focus();
    wasRenaming.current = renaming;
  }, [renaming]);
  if (renaming)
    return (
      <div className="ak-folder-head">
        <Folder size={14} aria-hidden className="ak-folder-icon" />
        <GroupName value={g.name} label={g.name} onDone={onRenamed} />
      </div>
    );
  const items = (
    <>
      <MenuItem icon={Pencil} onSelect={onRename}>
        Rename
      </MenuItem>
      <MenuItem icon={Trash2} danger onSelect={onDelete}>
        Delete group
      </MenuItem>
    </>
  );
  return (
    <div className="ak-folder-head">
      <button
        ref={toggle}
        type="button"
        className="ak-folder-toggle"
        aria-expanded={open}
        title={g.name}
        onClick={onToggle}
        {...(edit ? contextMenuTrigger(setMenu) : {})}
      >
        <ChevronRight size={14} aria-hidden className="ak-chevron" />
        <span className="ak-folder-name">{g.name}</span>
        <span className="ak-folder-count">{count}</span>
      </button>
      {edit && (
        <DropdownMenu
          label={`More actions for ${g.name}`}
          align="end"
          className="ak-folder-more"
          triggerClassName="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
          trigger={<MoreHorizontal size={14} aria-hidden />}
        >
          {items}
        </DropdownMenu>
      )}
      {menu && (
        <ContextMenu
          label={`Group: ${g.name}`}
          at={menu}
          onClose={() => setMenu(null)}
        >
          {items}
        </ContextMenu>
      )}
    </div>
  );
}

/**
 * A group's name being typed: Enter or leaving the field saves it (an empty
 * one saves nothing), Escape cancels; null is cancelled.
 */
function GroupName({
  value,
  label,
  onDone,
}: {
  value: string;
  label: string;
  onDone: (name: string | null) => void;
}) {
  const [draft, setDraft] = useState(value);
  // Enter's or Escape's blur must not finish a second time.
  const done = useRef(false);
  const finish = (v: string | null) => {
    if (done.current) return;
    done.current = true;
    onDone(v?.trim() ? v : null);
  };
  return (
    <input
      className="ak-folder-input"
      value={draft}
      maxLength={GROUP_NAME_MAX}
      autoFocus
      aria-label={`Name for ${label}`}
      placeholder="Group name"
      onFocus={(e) => e.currentTarget.select()}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={() => finish(draft)}
      onKeyDown={(e) => {
        // An IME's Enter and Escape are its composition's.
        if ((e.key !== "Enter" && e.key !== "Escape") || composing(e)) return;
        e.preventDefault();
        e.stopPropagation();
        finish(e.key === "Enter" ? draft : null);
      }}
    />
  );
}

/**
 * The open ontology's Analyst threads from before Founder, read only:
 * nothing while they're read or when there are none, as they are history.
 */
function useEarlierQuestions(o: string) {
  const me = useWorkspace(),
    { id: ws } = me;
  const ontology = useQuery({
    ...ontologyQueries.ontology(ws, o),
    enabled: !!o,
  }).data?.ontology;
  const unread = !!ontology && readAccess(me, ontology) === "none";
  const list = useQuery({
    ...questionQueries.list(ws, o),
    enabled: !!o && !!ontology && !unread,
  });
  return {
    threads: o ? threadsOf(list.data?.questions || []) : [],
    more: !!list.data?.nextPageToken,
    error: o && list.isError ? list.error : null,
    refetch: () => void list.refetch(),
  };
}

function EarlierQuestions({
  ontologyId: o,
  earlier,
  open,
  onNavigate,
}: {
  ontologyId: string;
  earlier: ReturnType<typeof useEarlierQuestions>;
  open: string;
  onNavigate?: () => void;
}) {
  const [params] = useSearchParams(),
    { id: ws } = useWorkspace(),
    qc = useQueryClient();
  if (earlier.error)
    return (
      <p className="ak-threads-note" role="alert">
        Couldn’t read the earlier questions. {errorText(earlier.error)}{" "}
        <button type="button" className="ak-retry" onClick={earlier.refetch}>
          Retry
        </button>
      </p>
    );
  if (!earlier.threads.length) return null;
  return (
    <div className="ak-group ak-folder-list">
      <h2>Earlier questions</h2>
      <ul aria-label="Earlier questions">
        {earlier.threads.map((t) => {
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
                  <RelativeTime
                    value={t.last}
                    compact
                    className="ak-thread-when"
                  />
                )}
              </Link>
            </li>
          );
        })}
      </ul>
      {earlier.more && (
        <ShowMore read={() => moreQuestions(qc, ws, o)}>
          Show older questions
        </ShowMore>
      )}
    </div>
  );
}
