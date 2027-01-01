import {
  memo,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type DragEvent,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { Link, useLocation } from "react-router-dom";
import {
  useInfiniteQuery,
  useIsFetching,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  ArrowLeft,
  ChevronRight,
  FileText,
  FolderInput,
  FolderPlus,
  MoreHorizontal,
  NotebookPen,
  Trash2,
  Upload,
} from "lucide-react";
import type { FoundryDocument, FoundryDocumentSet } from "../../../shared/wfe";
import { errorText } from "../../api";
import { paths } from "../../paths";
import { RefreshFailed, canManage, useAction, useWorkspace } from "../../ui";
import {
  Button,
  ConfirmDialog,
  DropdownMenu,
  IconButton,
  MenuItem,
  SearchInput,
  Skeleton,
  SkeletonText,
  StatusDot,
  SourceLogo,
  cx,
  formatDate,
  formatRelative,
  plural,
  useStoredState,
} from "../../kit";
import {
  deleteDocumentSet,
  documentQueries,
  documentSetQueries,
  renameDocument,
  updateDocumentSet,
} from "../documents/documents-api";
import {
  FORMAT_NAMES,
  MAX_DOCUMENT_NAME,
  MAX_SET_NAME,
  documentNameProblem,
  fileRead,
  fileReadLabel,
  formatBytes,
  readersText,
  setLabel,
  setNameProblem,
} from "../documents/model";
import { MoveDialog, SetDialog, useOntologyNames } from "../documents/sets";
import { connectorsQuery } from "./data-api";
import { InlineName } from "./inline-name";
import {
  documentFolders,
  documentOf,
  rowKeyAction,
  setLimitNotice,
  treeRows,
  type SetFolder,
} from "./model";
import { useDataUpload } from "./upload";

// The Documents panel: the workspace's documents as a file system, beside
// the Documents pages (/data/documents and a document's page). Under a way
// back to the Connectors list (All connectors), its head links the Documents page and holds
// Upload documents and New set; a filter, then the tree: the sets people
// made, each a folder of its uploads, then the connections' own sets
// ("Granola / Notes"), which page their documents in once opened (50 at a
// time, newest first). A document opens its page, its row marked
// (aria-current) and its set opened each time the URL changes. Closed sets
// are remembered per browser (foundry.data.closed; a connection's start
// closed, those opened in foundry.data.opened).
//
// It is a tree as in an IDE: one Tab stop (the row last focused, else the
// page's, else the first; only that row's buttons are in the Tab order),
// the arrow keys, Home and End move between rows and open and close sets,
// Enter opens a row and F2 renames it. Owners and admins rename a set or a
// document in place (./inline-name.tsx), describe a set, delete an empty
// one, upload into one with its button or by dropping files on it (files
// dropped anywhere else go to the default set: ./upload.tsx), and move a
// document by dragging it onto another set people made, or with its menu
// (both through the Move dialog, which warns what it breaks). A
// connection's sets are read-only. Members see the tree only.
//
// It reads everything from the URL and the query cache, so it sits outside
// the page's routes; `onNavigate` runs on every link it follows (a phone's
// drawer closes on it).

/** What a dragged document row carries. */
const DOCUMENT_DRAG = "application/x-foundry-document";
const carriesDocument = (e: DragEvent) =>
  [...(e.dataTransfer?.types || [])].includes(DOCUMENT_DRAG);

/** The page's document and the Tab stop, by their rows' keys. */
type Marks = { current: string | null; tabStop: string | null };

/** A row's attributes: a set's says whether it is `open`. */
const treeItem = (
  key: string,
  level: number,
  { current, tabStop }: Marks,
  open?: boolean,
) => ({
  role: "treeitem",
  "data-row": key,
  "aria-level": level,
  "aria-expanded": open,
  "aria-current": current === key ? ("page" as const) : undefined,
  tabIndex: tabStop === key ? 0 : -1,
});

/** Indents a row (or a note in a set) to its level, with its guides. */
const rowLevel = (level: number) => ({ "--dt-level": level }) as CSSProperties;

export function DocumentsTree({ onNavigate }: { onNavigate?: () => void }) {
  const { id, role } = useWorkspace(),
    manage = canManage(role),
    { pathname } = useLocation(),
    qc = useQueryClient();
  const sets = useQuery(documentSetQueries.list(id)),
    documents = useQuery(documentQueries.workspace(id)),
    files = useDataUpload();
  const [search, setSearch] = useState(""),
    [creating, setCreating] = useState(false),
    term = search.trim();
  // A drag of a document over a set it may move to, and the move a drop
  // opens.
  const [dragOver, setDragOver] = useState<string | null>(null),
    [moving, setMoving] = useState<{
      document: FoundryDocument;
      into: string;
    } | null>(null);
  // The same function each render: the documents' rows are memoised.
  const onMove = useCallback(
    (document: FoundryDocument) => setMoving({ document, into: "" }),
    [],
  );
  const setList = sets.data || [],
    folders = documentFolders(setList, documents.data || [], term);
  // People's sets start open, a connection's closed (they read their
  // documents once opened). A filter opens every set people made.
  const [closedText, setClosedText] = useStoredState("foundry.data.closed", ""),
    [openedText, setOpenedText] = useStoredState("foundry.data.opened", ""),
    closed = new Set(closedText.split(",").filter(Boolean)),
    opened = new Set(openedText.split(",").filter(Boolean)),
    own = new Set(setList.flatMap((s) => (s.connector ? [`set:${s.id}`] : []))),
    isOpen = (key: string) =>
      own.has(key) ? opened.has(key) : !!term || !closed.has(key),
    toggle = (key: string) => {
      if (term && !own.has(key)) return;
      const [held, save] = own.has(key)
        ? [opened, setOpenedText]
        : [closed, setClosedText];
      const next = new Set(held);
      if (!next.delete(key)) next.add(key);
      save([...next].join(","));
    };

  // The page's document: its row, and its set opened once each time the URL
  // changes (once the document says its set), so a set closed afterwards
  // stays closed.
  const selectedId = documentOf(pathname),
    selected = useQuery({
      ...documentQueries.workspaceDocument(id, selectedId || ""),
      enabled: !!selectedId,
    }),
    holding = selected.data?.document.setId,
    current = selectedId ? `d:${selectedId}` : null,
    revealed = useRef({ pathname: "", done: false });
  useEffect(() => {
    if (revealed.current.pathname !== pathname)
      revealed.current = { pathname, done: false };
    if (revealed.current.done || !holding || !sets.data) return;
    revealed.current.done = true;
    const key = `set:${holding}`;
    if (own.has(key) ? !opened.has(key) : closed.has(key)) toggle(key);
  }, [pathname, holding, !!sets.data]);

  // The rows as shown, for the keyboard: a connection's set's documents as
  // far as they are read (reading a page re-renders the tree).
  useIsFetching({ queryKey: [id, "document-sets"] });
  const rows = treeRows(folders, isOpen, (setId) =>
      (
        qc.getQueryData(documentQueries.set(id, setId).queryKey)?.pages || []
      ).flatMap((p) => p.documents || []),
    ),
    shown = (key: string | null) =>
      key !== null && rows.some((r) => r.key === key);
  const [active, setActive] = useState<string | null>(null),
    tabStop = shown(active)
      ? active
      : shown(current)
        ? current
        : (rows[0]?.key ?? null);
  const body = useRef<HTMLUListElement>(null);
  // Tab reaches the buttons of that row only: the kit's buttons and menus
  // take no tabIndex, so it is set here, after each render.
  useLayoutEffect(() => {
    for (const button of body.current?.querySelectorAll<HTMLElement>(
      "[role=treeitem] > .dt-row button",
    ) || []) {
      const to =
        button.closest<HTMLElement>("[role=treeitem]")?.dataset.row === tabStop
          ? 0
          : -1;
      // Written only where it changes: thousands of rows have a button.
      if (button.tabIndex !== to) button.tabIndex = to;
    }
  });
  const onKeyDown = (e: KeyboardEvent) => {
    const item = e.target as HTMLElement;
    if (
      item.getAttribute("role") !== "treeitem" ||
      e.altKey ||
      e.ctrlKey ||
      e.metaKey
    )
      return;
    const action = rowKeyAction(rows, item.dataset.row || "", e.key);
    if (!action) return;
    e.preventDefault();
    const inRow = (selector: string) =>
      item.querySelector<HTMLElement>(`:scope > .dt-row ${selector}`);
    switch (action.type) {
      case "focus":
        return body.current
          ?.querySelector<HTMLElement>(`[data-row="${CSS.escape(action.key)}"]`)
          ?.focus();
      case "toggle":
        return toggle(action.key);
      case "open": {
        const link = inRow(".dt-link");
        return link ? link.click() : toggle(action.key);
      }
      case "rename":
        return inRow(".dt-rename")?.click();
    }
  };
  // A set people made takes dropped files (an upload into it) and a
  // dragged document of another set (a move into it, through the dialog).
  const dropOnto = (s: FoundryDocumentSet) => {
    if (s.connector || !manage) return {};
    const upload = files.onto(s.id);
    return {
      onDragOver: (e: DragEvent) => {
        if (!carriesDocument(e)) return upload.onDragOver?.(e);
        e.preventDefault();
        e.stopPropagation();
        e.dataTransfer.dropEffect = "move";
        if (dragOver !== s.id) setDragOver(s.id);
      },
      onDragLeave: (e: DragEvent) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null))
          setDragOver(null);
      },
      onDrop: (e: DragEvent) => {
        if (!carriesDocument(e)) return upload.onDrop?.(e);
        e.preventDefault();
        e.stopPropagation();
        setDragOver(null);
        const d = documents.data?.find(
          (x) => x.id === e.dataTransfer.getData(DOCUMENT_DRAG),
        );
        if (d && d.setId !== s.id) setMoving({ document: d, into: s.id });
      },
    };
  };

  const failed = !sets.data || !documents.data;
  return (
    <div
      className="dx"
      {...files.surface}
      onClick={(e) => {
        if ((e.target as Element).closest("a")) onNavigate?.();
      }}
    >
      <Link to={paths.data()} className="dx-back">
        <ArrowLeft size={15} aria-hidden />
        All connectors
      </Link>
      <div className="dx-head">
        <Link
          to={paths.dataDocuments()}
          className="dx-title"
          aria-current={pathname === paths.dataDocuments() ? "page" : undefined}
        >
          <FileText size={15} aria-hidden />
          Documents
        </Link>
        {manage && (
          <span className="dx-actions">
            <IconButton
              icon={Upload}
              label="Upload documents"
              size="sm"
              disabled={!files.ready}
              onClick={() => files.choose()}
            />
            <IconButton
              icon={FolderPlus}
              label="New set"
              size="sm"
              disabled={!sets.data}
              onClick={() => setCreating(true)}
            />
          </span>
        )}
      </div>
      {files.chooser}
      {/* The head's uploads, above the filter so it is next to the tree. */}
      {files.list}
      <SearchInput
        className="dx-filter"
        value={search}
        onChange={setSearch}
        label="Filter documents"
        placeholder="Filter"
      />
      {sets.data && <RefreshFailed query={sets} />}
      {sets.isPending || documents.isPending ? (
        <div className="dx-loading" aria-busy="true">
          {Array.from({ length: 4 }, (_, i) => (
            <Skeleton key={i} height={22} />
          ))}
        </div>
      ) : failed ? (
        <div className="dt-note dx-failed">
          <span role="alert">
            Couldn’t load the documents.{" "}
            {errorText(sets.error ?? documents.error)}
          </span>
          <Button
            size="sm"
            onClick={() => {
              void sets.refetch();
              void documents.refetch();
            }}
          >
            Retry
          </Button>
        </div>
      ) : !folders.length ? (
        <p className={cx("dx-none", files.over === "documents" && "is-over")}>
          {term ? (
            `No sets or documents match “${term}”.`
          ) : manage ? (
            <>
              No documents yet. Drop {FORMAT_NAMES} files here, or{" "}
              <button
                type="button"
                className="dc-drop-choose"
                onClick={() => files.choose()}
              >
                choose files
              </button>
              .
            </>
          ) : (
            "No documents yet. An owner or admin can upload them."
          )}
        </p>
      ) : (
        <ul
          ref={body}
          role="tree"
          aria-label="Documents"
          className="dt-tree dx-body"
          onKeyDown={onKeyDown}
          onFocus={(e) => {
            const row = (e.target as Element).closest<HTMLElement>(
              "[role=treeitem]",
            );
            if (row?.dataset.row) setActive(row.dataset.row);
          }}
          onClick={(e) => {
            // A click on a row (its link included) leaves the focus on it,
            // for the arrow keys.
            const target = e.target as Element;
            if (target.closest("button, input, dialog")) return;
            target
              .closest<HTMLElement>("[role=treeitem]")
              ?.focus({ preventScroll: true });
          }}
        >
          {folders.map((f) => (
            <SetItem
              key={f.set.id}
              folder={f}
              sets={setList}
              open={isOpen(`set:${f.set.id}`)}
              toggle={() => toggle(`set:${f.set.id}`)}
              manage={manage}
              over={files.over === f.set.id || dragOver === f.set.id}
              drop={dropOnto(f.set)}
              onChoose={files.choose}
              marks={{ current, tabStop }}
              onMove={onMove}
            />
          ))}
        </ul>
      )}
      {creating && (
        <SetDialog sets={setList} onClose={() => setCreating(false)} />
      )}
      {moving && (
        <MoveDialog
          document={moving.document}
          into={moving.into}
          onClose={() => setMoving(null)}
        />
      )}
    </div>
  );
}

// A set: its name (renamed in place; what it holds and which ontologies
// read it in the name's tooltip), how many documents it holds, and, for one
// people made, Upload, Describe and Delete while hovered or focused. A
// connection's set shows its logo and pages its documents in once open.
function SetItem({
  folder: { set: s, documents },
  sets,
  open,
  toggle,
  manage,
  over,
  drop,
  onChoose,
  marks,
  onMove,
}: {
  folder: SetFolder;
  sets: readonly FoundryDocumentSet[];
  open: boolean;
  toggle: () => void;
  manage: boolean;
  over: boolean;
  drop: Record<string, unknown>;
  onChoose: (setId?: string) => void;
  marks: Marks;
  onMove: (document: FoundryDocument) => void;
}) {
  const { id } = useWorkspace(),
    action = useAction(),
    qc = useQueryClient(),
    name = useOntologyNames(),
    kind = useQuery({
      ...connectorsQuery(id),
      enabled: !!s.connector,
    }).data?.connectors?.find((c) => c.id === s.connector?.connectorId)?.kind;
  const [editing, setEditing] = useState(false),
    [deleting, setDeleting] = useState(false);
  const label = setLabel(s),
    held = s.documents ?? documents.length,
    hint = [
      plural(held, "document"),
      setLimitNotice(s, held),
      readersText(label, s.readBy || [], name),
      s.description,
    ]
      .filter(Boolean)
      .join("\n");
  return (
    <li
      className={cx("dt-node", over && "is-over")}
      aria-label={label}
      {...treeItem(`set:${s.id}`, 1, marks, open)}
      {...drop}
    >
      <div
        className="dt-row dt-folder-row"
        style={rowLevel(1)}
        onClick={(e) => {
          if (!(e.target as Element).closest("button, input, a")) toggle();
        }}
      >
        <ChevronRight size={14} className="dt-chevron" aria-hidden />
        {kind && <SourceLogo source={kind} size={16} />}
        {s.connector ? (
          <span className="dt-name" title={[label, hint].join("\n")}>
            {label}
          </span>
        ) : (
          <InlineName
            name={label}
            hint={hint}
            manage={manage}
            maxLength={MAX_SET_NAME * 2}
            check={(value) => setNameProblem(value, sets, s.id)}
            save={(value) =>
              action.run(async () => {
                await updateDocumentSet(id, s.id, { name: value });
                return true;
              }, "Set renamed")
            }
          />
        )}
        <span className="dt-count">{held}</span>
        {manage && !s.connector && (
          <span className="dt-row-actions">
            <IconButton
              icon={Upload}
              label={`Upload into ${label}`}
              size="sm"
              variant="ghost"
              onClick={() => onChoose(s.id)}
            />
            <IconButton
              icon={NotebookPen}
              label={`Describe ${label}`}
              size="sm"
              variant="ghost"
              onClick={() => setEditing(true)}
            />
            <IconButton
              icon={Trash2}
              label={`Delete ${label}`}
              disabledReason={
                held ? "Move or delete its documents to delete it" : undefined
              }
              size="sm"
              variant="ghost"
              disabled={action.pending}
              onClick={() => setDeleting(true)}
            />
          </span>
        )}
      </div>
      {open && (
        <ul role="group" className="dt-group">
          {s.connector ? (
            <ConnectorDocuments set={s} marks={marks} />
          ) : documents.length ? (
            documents.map((d) => (
              <DocumentItem
                key={d.id}
                document={d}
                manage={manage}
                isCurrent={marks.current === `d:${d.id}`}
                isTabStop={marks.tabStop === `d:${d.id}`}
                onMove={onMove}
              />
            ))
          ) : (
            <Note>
              {manage
                ? "Empty. Drop files here to upload them into it."
                : "Empty."}
            </Note>
          )}
        </ul>
      )}
      {editing && (
        <SetDialog set={s} sets={sets} onClose={() => setEditing(false)} />
      )}
      {deleting && (
        <ConfirmDialog
          title={`Delete “${label}”?`}
          description="It holds no documents. Versions that read it read nothing more from it."
          confirmLabel="Delete set"
          permanent
          tone="danger"
          pending={action.pending}
          onConfirm={async () => {
            // Gone from the tree with the toast, before the sets are read
            // again.
            await action.run(async () => {
              await deleteDocumentSet(id, s.id);
              qc.setQueryData<FoundryDocumentSet[]>(
                documentSetQueries.list(id).queryKey,
                (sets) => sets?.filter((x) => x.id !== s.id),
              );
            }, `Deleted ${label}.`);
            setDeleting(false);
          }}
          onCancel={() => setDeleting(false)}
        />
      )}
    </li>
  );
}

/** A line in a set where its documents would be. */
const Note = ({ children }: { children: ReactNode }) => (
  <li role="none" className="dt-empty" style={rowLevel(2)}>
    {children}
  </li>
);

// A connection's set's documents, newest first, 50 at a time; Show more
// reads the next 50. Its connection's syncs alone rename, move or delete
// them.
function ConnectorDocuments({
  set: s,
  marks,
}: {
  set: FoundryDocumentSet;
  marks: Marks;
}) {
  const { id } = useWorkspace(),
    documents = useInfiniteQuery(documentQueries.set(id, s.id)),
    shown = documents.data?.pages.flatMap((p) => p.documents || []) || [];
  return (
    <>
      {documents.isPending ? (
        <Note>
          <SkeletonText lines={2} />
        </Note>
      ) : documents.isError && !shown.length ? (
        <Note>
          <span role="alert">
            Couldn’t load its documents. {errorText(documents.error)}
          </span>{" "}
          <Button
            size="sm"
            variant="ghost"
            onClick={() => void documents.refetch()}
          >
            Retry
          </Button>
        </Note>
      ) : !shown.length ? (
        <Note>Empty.</Note>
      ) : (
        shown.map((d) => {
          const name = d.name || d.id;
          return (
            <li
              key={d.id}
              className="dt-node"
              aria-label={name}
              {...treeItem(`d:${d.id}`, 2, marks)}
            >
              <div className="dt-row" style={rowLevel(2)}>
                <span className="dt-twist" aria-hidden />
                <FileText size={14} className="dt-icon" aria-hidden />
                <Link
                  to={paths.dataDocument(d.id)}
                  className="dt-link"
                  title={[
                    name,
                    [
                      formatBytes(d.sizeBytes),
                      d.source?.at && formatDate(d.source.at),
                    ]
                      .filter(Boolean)
                      .join(" · "),
                  ].join("\n")}
                  tabIndex={-1}
                >
                  {name}
                </Link>
              </div>
            </li>
          );
        })
      )}
      {documents.hasNextPage && (
        <Note>
          <Button
            size="sm"
            variant="ghost"
            pending={documents.isFetchingNextPage}
            onClick={() => void documents.fetchNextPage()}
          >
            Show more
          </Button>
        </Note>
      )}
    </>
  );
}

// An upload: its name (renamed in place; its size, when it was uploaded
// and, for a table file, its rows in the name's tooltip), and a dot when
// its upload didn't finish or it couldn't be read. It opens its page;
// owners and admins drag it onto another set, or move it from its menu.
// Memoised, as an install's set may hold thousands: an arrow key redraws the
// row it leaves and the row it reaches.
const DocumentItem = memo(function DocumentItem({
  document: d,
  manage,
  isCurrent,
  isTabStop,
  onMove,
}: {
  document: FoundryDocument;
  manage: boolean;
  isCurrent: boolean;
  isTabStop: boolean;
  onMove: (document: FoundryDocument) => void;
}) {
  const { id } = useWorkspace(),
    action = useAction();
  const name = d.name || d.id,
    unfinished = d.status === "pending_upload",
    movable = manage && d.status !== "deleted",
    read = fileRead(d),
    key = `d:${d.id}`;
  return (
    <li
      className="dt-node"
      aria-label={unfinished ? `${name}, Upload didn’t finish` : name}
      draggable={movable}
      onDragStart={(e) => {
        e.dataTransfer.setData(DOCUMENT_DRAG, d.id);
        e.dataTransfer.effectAllowed = "move";
      }}
      {...treeItem(key, 2, {
        current: isCurrent ? key : null,
        tabStop: isTabStop ? key : null,
      })}
    >
      <div className="dt-row" style={rowLevel(2)}>
        <span className="dt-twist" aria-hidden />
        <FileText size={14} className="dt-icon" aria-hidden />
        <InlineName
          name={name}
          to={paths.dataDocument(d.id)}
          hint={
            unfinished
              ? "Its upload didn’t finish. Upload the file again."
              : [
                  formatBytes(d.sizeBytes),
                  d.createdAt && `uploaded ${formatRelative(d.createdAt)}`,
                  fileReadLabel(d),
                ]
                  .filter(Boolean)
                  .join(" · ")
          }
          manage={movable}
          maxLength={MAX_DOCUMENT_NAME * 2}
          check={documentNameProblem}
          save={(value) =>
            action.run(async () => {
              await renameDocument(id, d.id, value);
              return true;
            }, "Document renamed")
          }
        />
        {unfinished && (
          <StatusDot status="stale" label="Upload didn’t finish" />
        )}
        {read.state === "failed" && (
          <StatusDot status="failed" label={read.message} />
        )}
        {movable && (
          <span className="dt-row-actions">
            <DropdownMenu
              label={`${name} actions`}
              align="end"
              trigger={<MoreHorizontal size={14} aria-hidden />}
            >
              <MenuItem icon={FolderInput} onSelect={() => onMove(d)}>
                Move to another set…
              </MenuItem>
            </DropdownMenu>
          </span>
        )}
      </div>
    </li>
  );
});
