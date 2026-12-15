import "./audit.css";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Copy, Download, FileJson, FileSpreadsheet, X } from "lucide-react";
import { LOCAL, SELF_HOSTED } from "../../../shared/deployment";
import type { FoundryAuditEvent } from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import {
  Button,
  DataGrid,
  Dialog,
  DropdownMenu,
  FilterBar,
  FilterSelect,
  IconButton,
  KeyValue,
  MenuItem,
  Panel,
  Tag,
  formatDate,
  formatNumber,
  formatRelative,
  plural,
  useNow,
  type GridColumn,
} from "../../kit";
import { canManage, useWorkspace } from "../../ui";
import { automationQueries } from "../automations/queries";
import { keysQuery } from "./access-api";
import { auditQuery, exportAudit } from "./audit-api";
import {
  AREAS,
  AREA_LABELS,
  ACTOR_KIND_LABELS,
  MAX_QUERY_ACTORS,
  RESOURCE_LABELS,
  RESOURCE_TYPES,
  SOURCES,
  SOURCE_LABELS,
  actionLabel,
  actionOptions,
  actorDisplay,
  actorOptions,
  auditKey,
  changedText,
  clipQuery,
  exportFileName,
  fieldLabel,
  filtering,
  listQuery,
  queryActorIds,
  readFilters,
  resourceName,
  resourcePath,
  runPath,
  toCsv,
  toJsonl,
  withArea,
  withParam,
  writeFilters,
  type AuditFilters,
  type AuditNames,
  type ExportFormat,
} from "./audit-model";
import { membersQuery } from "./members";
import { ProGate, isProRequired } from "./pro-gate";

// Settings › Security's audit log: who changed what in the workspace, newest first,
// owners' and admins' only. Its filters live in the URL (audit-model.ts
// readFilters), every one applied by the WFE; free text also sends the
// actors whose names match it, since Foundry keeps people by id only. A
// filtered page reads a window of the log, and one that stops short says
// how far back it searched, with Keep searching. On Free the WFE shows the
// last 30 days and refuses Export; elsewhere Export downloads CSV or JSONL.

const MEMBER_PAGES = 20;

/**
 * The names of the workspace's actors the page can read: every member
 * (hosted and team builds; a local install's owner is the user), agent key
 * and automation. A list that can't be read names none: its actors read
 * as former or deleted.
 */
function useAuditNames(): AuditNames {
  const { id, user } = useWorkspace();
  const members = useInfiniteQuery({
      ...membersQuery(id),
      enabled: !LOCAL,
      retry: false,
    }),
    keys = useQuery({ ...keysQuery(id), retry: false }),
    automations = useQuery({ ...automationQueries.list(id), retry: false });
  // Every page of members, up to MEMBER_PAGES of 50: names on any row.
  const pages = members.data?.pages.length || 0;
  useEffect(() => {
    if (
      members.hasNextPage &&
      !members.isFetchingNextPage &&
      pages < MEMBER_PAGES
    )
      void members.fetchNextPage();
  }, [members, pages]);
  return useMemo(
    () => ({
      people: new Map([
        [user.id, { name: user.name, email: user.email }],
        ...(members.data?.pages || [])
          .flatMap((p) => p.members || [])
          .filter((m) => m.user?.id)
          .map(
            (m) =>
              [
                m.user!.id,
                {
                  name: m.user!.displayName || m.user!.email || "",
                  email: m.user!.email,
                },
              ] as const,
          ),
      ]),
      keys: new Map(
        (keys.data || []).map((k) => [k.id, k.name || k.tokenPrefix || k.id]),
      ),
      automations: new Map(
        (automations.data?.automations || []).map((a) => [
          a.id,
          a.name || a.id,
        ]),
      ),
    }),
    [user, members.data, keys.data, automations.data],
  );
}

export function AuditTab() {
  const { role } = useWorkspace();
  return canManage(role) ? (
    <AuditLog />
  ) : (
    <p className="wk-note">Only owners and admins can see the audit log.</p>
  );
}

function AuditLog() {
  const { id, name } = useWorkspace(),
    ws = id,
    names = useAuditNames(),
    now = useNow(60_000);
  const [params, setParams] = useSearchParams();
  const filters = useMemo(() => readFilters(params), [params]);
  // Each change reads the filters from the URL as it is when it applies,
  // so one made before the page re-renders (right after Clear) keeps it.
  const update = (change: (current: AuditFilters) => AuditFilters) =>
    setParams((prev) => writeFilters(change(readFilters(prev))), {
      replace: true,
    });
  // The search box, sent 300 ms after typing stops; a change made
  // elsewhere (Clear, Back) shows in it.
  const [text, setText] = useState(filters.q),
    sent = useRef(filters.q);
  useEffect(() => {
    if (filters.q !== sent.current) setText((sent.current = filters.q));
  }, [filters.q]);
  useEffect(() => {
    if (text === filters.q) return;
    const t = setTimeout(() => {
      sent.current = text;
      update((f) => ({ ...f, q: text }));
    }, 300);
    return () => clearTimeout(t);
    // `update` is a new function each render; the text and filters decide.
  }, [text, filters]);

  const matched = useMemo(
      () => queryActorIds(filters.q, names),
      [filters.q, names],
    ),
    query = useMemo(
      () => listQuery(filters, matched.ids),
      [filters, matched.ids],
    );
  const list = useInfiniteQuery(auditQuery(id, query));
  const pages = list.data?.pages || [],
    events = pages.flatMap((p) => p.events || []),
    last = pages.at(-1),
    // Set on every page when the plan limits history (Free).
    historyStarts = pages[0]?.historyStartsAt;
  const [open, setOpen] = useState<FoundryAuditEvent>(),
    [exporting, setExporting] = useState<ExportFormat>(),
    [gated, setGated] = useState(false);

  const columns: GridColumn<FoundryAuditEvent>[] = [
    {
      key: "time",
      label: "Time",
      type: "string",
      width: 100,
      sortable: false,
      render: (e) => (
        <span title={e.time && formatDate(e.time)}>
          {e.time ? formatRelative(e.time, now) : "—"}
        </span>
      ),
    },
    {
      key: "actor",
      label: "Actor",
      type: "string",
      width: 190,
      sortable: false,
      render: (e) => {
        const who = actorDisplay(e.actor, names);
        return (
          <span className="wk-audit-cell" title={who.name}>
            <span>{who.name}</span>
            {who.detail && <small>{who.detail}</small>}
          </span>
        );
      },
    },
    {
      key: "action",
      label: "Action",
      type: "string",
      width: 240,
      sortable: false,
      render: (e) => <span title={actionLabel(e)}>{actionLabel(e)}</span>,
    },
    {
      key: "resource",
      label: "Resource",
      type: "string",
      width: 190,
      sortable: false,
      render: (e) => {
        const to = resourcePath(e),
          label = resourceName(e, ws);
        return (
          <span className="wk-audit-cell" title={label}>
            {to ? (
              <Link to={to} onClick={(ev) => ev.stopPropagation()}>
                {label}
              </Link>
            ) : (
              <span>{label || "—"}</span>
            )}
            <small>
              {
                RESOURCE_LABELS[
                  e.resource?.type || "FOUNDRY_AUDIT_RESOURCE_TYPE_UNSPECIFIED"
                ]
              }
            </small>
          </span>
        );
      },
    },
    {
      key: "area",
      label: "Area",
      type: "string",
      width: 110,
      sortable: false,
      render: (e) => (
        <Tag>{AREA_LABELS[e.area || "FOUNDRY_AUDIT_AREA_UNSPECIFIED"]}</Tag>
      ),
    },
  ];

  // A page that stopped at its scan window: how far back it searched.
  const scannedTo = list.hasNextPage ? last?.scannedTo : undefined;
  const footer =
    list.hasNextPage &&
    (scannedTo ? (
      <span className="wk-audit-foot">
        <span>Searched back to {formatDate(scannedTo, false)}</span>
        <Button
          size="sm"
          variant="ghost"
          pending={list.isFetchingNextPage}
          onClick={() => void list.fetchNextPage()}
        >
          Keep searching
        </Button>
      </span>
    ) : (
      <Button
        size="sm"
        variant="ghost"
        pending={list.isFetchingNextPage}
        onClick={() => void list.fetchNextPage()}
      >
        Load more
      </Button>
    ));
  const actor = filters.actor,
    resource = filters.resource,
    // The one resource the filter keeps, as its chip names it.
    onlyResource =
      resource?.id &&
      `${RESOURCE_LABELS[resource.type].toLowerCase()} ${
        events.find((e) => e.resource?.id === resource.id)?.resource?.name ||
        resource.id
      }`;

  return (
    <>
      {(historyStarts || gated) && (
        <ProGate
          feature="Audit log export"
          title="Free shows the last 30 days of the audit log"
          pitch="Foundry Pro shows its whole history and exports it as CSV or JSON Lines."
        />
      )}
      <FilterBar
        className="wk-audit-filters"
        search={{
          value: text,
          onChange: (v) => setText(clipQuery(v)),
          placeholder: "Search names, ids and actions",
          label: "Search the audit log",
        }}
        actions={
          <>
            {filtering(filters) && (
              <Button
                size="sm"
                variant="ghost"
                onClick={() => {
                  setText((sent.current = ""));
                  update(() => ({ q: "" }));
                }}
              >
                Clear
              </Button>
            )}
            {list.data && !historyStarts && !gated && (
              <DropdownMenu
                label="Export"
                align="end"
                triggerClassName="hf-btn hf-btn--secondary hf-btn--sm"
                trigger={
                  <>
                    <Download size={14} aria-hidden />
                    Export
                  </>
                }
              >
                <MenuItem
                  icon={FileSpreadsheet}
                  onSelect={() => setExporting("csv")}
                >
                  CSV
                </MenuItem>
                <MenuItem
                  icon={FileJson}
                  onSelect={() => setExporting("jsonl")}
                >
                  JSON Lines
                </MenuItem>
              </DropdownMenu>
            )}
          </>
        }
      >
        <FilterSelect
          label="Area"
          value={filters.area ? auditKey("area", filters.area) : ""}
          onChange={(v) =>
            update((f) =>
              withArea(
                f,
                AREAS.find((a) => auditKey("area", a) === v),
              ),
            )
          }
          options={[
            { value: "", label: "Any area" },
            ...AREAS.map((a) => ({
              value: auditKey("area", a),
              label: AREA_LABELS[a],
            })),
          ]}
        />
        <FilterSelect
          label="Action"
          value={filters.action ? auditKey("action", filters.action) : ""}
          onChange={(v) => update((f) => withParam(f, "action", v))}
          options={actionOptions(filters.area)}
        />
        <FilterSelect
          label="Actor"
          value={actor ? `${auditKey("kind", actor.kind)}:${actor.id}` : ""}
          onChange={(v) => update((f) => withParam(f, "actor", v))}
          options={actorOptions(names, actor)}
        />
        <FilterSelect
          label="Source"
          value={filters.source ? auditKey("source", filters.source) : ""}
          onChange={(v) => update((f) => withParam(f, "source", v))}
          options={[
            { value: "", label: "Any source" },
            ...SOURCES.map((s) => ({
              value: auditKey("source", s),
              label: SOURCE_LABELS[s],
            })),
          ]}
        />
        <FilterSelect
          label="Resource"
          value={resource ? auditKey("resource", resource.type) : ""}
          onChange={(v) => update((f) => withParam(f, "resource", v))}
          options={[
            { value: "", label: "Any resource" },
            ...RESOURCE_TYPES.map((t) => ({
              value: auditKey("resource", t),
              label: RESOURCE_LABELS[t],
            })),
          ]}
        />
        <label className="hf-filter-select wk-audit-day">
          <span>From</span>
          <input
            type="date"
            aria-label="From"
            value={filters.from || ""}
            min={historyStarts?.slice(0, 10)}
            max={filters.to}
            onChange={(e) => update((f) => ({ ...f, from: e.target.value }))}
          />
        </label>
        <label className="hf-filter-select wk-audit-day">
          <span>To</span>
          <input
            type="date"
            aria-label="To"
            value={filters.to || ""}
            min={filters.from}
            onChange={(e) => update((f) => ({ ...f, to: e.target.value }))}
          />
        </label>
        {resource?.id && (
          <Button
            size="sm"
            variant="ghost"
            iconRight={X}
            aria-label={`Remove filter: only ${onlyResource}`}
            title="Remove this filter"
            onClick={() =>
              update((f) => ({ ...f, resource: { type: resource.type } }))
            }
          >
            Only {onlyResource}
          </Button>
        )}
      </FilterBar>
      {matched.more && (
        <p className="wk-note" role="status">
          More than {MAX_QUERY_ACTORS} people, keys and automations match this
          search: it covers the first {MAX_QUERY_ACTORS}. Narrow it, or choose
          one in Actor.
        </p>
      )}
      <Panel
        title="Audit log"
        subtitle={`Who changed what in ${name}, newest first.`}
        padded={false}
      >
        {list.error ? (
          <div className="wk-pad">
            <p role="alert" className="hf-form-error">
              Couldn’t load the audit log. {list.error.message}
            </p>
            <Button size="sm" onClick={() => void list.refetch()}>
              Retry
            </Button>
          </div>
        ) : (
          <div data-replay-block>
            <DataGrid<FoundryAuditEvent>
              label="Audit log"
              rows={events}
              columns={columns}
              getRowKey={(e) => e.id}
              onRowClick={setOpen}
              rowHeight={48}
              maxHeight={640}
              loading={list.isPending}
              emptyText={
                scannedTo
                  ? `Nothing found back to ${formatDate(scannedTo, false)}.`
                  : filtering(filters)
                    ? "No changes match these filters."
                    : "No changes recorded yet."
              }
              footer={footer || undefined}
            />
          </div>
        )}
      </Panel>
      {!SELF_HOSTED && (
        <p className="wk-note">
          Changes to members, invitations and roles, made here in Settings ›
          Members or in Helix, and to agent keys, projects and databases aren’t
          listed here: the Helix dashboard keeps them.
        </p>
      )}
      {open && (
        <EventDialog
          event={open}
          names={names}
          onClose={() => setOpen(undefined)}
          onFilter={(next) => {
            setOpen(undefined);
            update(next);
          }}
        />
      )}
      {exporting && (
        <ExportDialog
          format={exporting}
          filters={filters}
          ids={matched.ids}
          names={names}
          onClose={(refused) => {
            setExporting(undefined);
            if (refused) setGated(true);
          }}
        />
      )}
    </>
  );
}

// An id in the event's dialog, with a button that copies it, named by what
// it copies ("Copy event ID").
function CopyableId({ value, name }: { value: string; name: string }) {
  const { notify } = useWorkspace();
  return (
    <span className="wk-audit-id">
      <span>{value}</span>
      <IconButton
        size="sm"
        icon={Copy}
        label={`Copy ${name}`}
        onClick={() =>
          void navigator.clipboard
            .writeText(value)
            .then(() => notify("Copied"))
            .catch(() => notify("Couldn’t copy", true))
        }
      />
    </span>
  );
}

function EventDialog({
  event: e,
  names,
  onClose,
  onFilter,
}: {
  event: FoundryAuditEvent;
  names: AuditNames;
  onClose: () => void;
  onFilter: (next: (f: AuditFilters) => AuditFilters) => void;
}) {
  const { id: ws } = useWorkspace();
  const who = actorDisplay(e.actor, names),
    to = resourcePath(e),
    run = runPath(e.actor),
    type = e.resource?.type || "FOUNDRY_AUDIT_RESOURCE_TYPE_UNSPECIFIED",
    kind = e.actor?.kind || "FOUNDRY_AUDIT_ACTOR_KIND_UNSPECIFIED";
  const owner = e.actor?.onBehalfOfUserId;
  return (
    <Dialog
      title={actionLabel(e)}
      description={e.time && formatDate(e.time)}
      size="lg"
      onClose={onClose}
      footer={
        <>
          {e.actor?.id && kind !== "FOUNDRY_AUDIT_ACTOR_KIND_UNSPECIFIED" && (
            <Button
              size="sm"
              onClick={() =>
                onFilter((f) => ({
                  ...f,
                  actor: { kind, id: e.actor!.id! },
                }))
              }
            >
              Only this actor
            </Button>
          )}
          {e.resource?.id &&
            e.resource.id !== ws &&
            type !== "FOUNDRY_AUDIT_RESOURCE_TYPE_UNSPECIFIED" && (
              <Button
                size="sm"
                onClick={() =>
                  onFilter((f) => ({
                    ...f,
                    resource: { type, id: e.resource!.id! },
                  }))
                }
              >
                Only this resource
              </Button>
            )}
          <Button size="sm" variant="primary" onClick={onClose}>
            Done
          </Button>
        </>
      }
    >
      <div data-replay-block>
        <KeyValue
          columns={2}
          items={[
            { label: "Actor", value: who.name, hint: who.detail },
            {
              label: `${ACTOR_KIND_LABELS[kind]} ID`,
              value: e.actor?.id && (
                <CopyableId
                  value={e.actor.id}
                  name={`${ACTOR_KIND_LABELS[kind].toLowerCase()} ID`}
                />
              ),
            },
            {
              label: "Source",
              value:
                SOURCE_LABELS[
                  e.actor?.source || "FOUNDRY_AUDIT_SOURCE_UNSPECIFIED"
                ],
            },
            ...(owner
              ? [
                  {
                    label: "On behalf of",
                    value: actorDisplay(
                      { kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER", id: owner },
                      names,
                    ).name,
                  },
                ]
              : []),
            ...(e.actor?.automationRunId
              ? [
                  {
                    label: "Automation run",
                    value: run ? (
                      <Link to={run}>Open the run</Link>
                    ) : (
                      e.actor.automationRunId
                    ),
                  },
                ]
              : []),
            {
              label: RESOURCE_LABELS[type],
              value: to ? (
                <Link to={to}>{resourceName(e, ws)}</Link>
              ) : (
                resourceName(e, ws)
              ),
            },
            {
              label: "Resource ID",
              value: e.resource?.id && (
                <CopyableId value={e.resource.id} name="resource ID" />
              ),
            },
            ...(e.resource?.ontologyId
              ? [
                  {
                    label: "Ontology ID",
                    value: (
                      <CopyableId
                        value={e.resource.ontologyId}
                        name="ontology ID"
                      />
                    ),
                  },
                ]
              : []),
            {
              label: "Area",
              value: AREA_LABELS[e.area || "FOUNDRY_AUDIT_AREA_UNSPECIFIED"],
            },
            {
              label: "Event ID",
              value: <CopyableId value={e.id} name="event ID" />,
            },
            ...Object.entries(e.fields || {}).map(([k, v]) => ({
              label: fieldLabel(k),
              value: v,
              mono: true,
            })),
            ...(e.count
              ? [{ label: "Count", value: formatNumber(e.count) }]
              : []),
          ]}
        />
        {e.changed?.length ? (
          <p className="wk-note">{changedText(e.changed)}</p>
        ) : null}
        {e.ids?.length ? (
          <div className="wk-audit-ids">
            <p className="wk-note">
              {e.count && e.count > e.ids.length
                ? `The first ${e.ids.length} of ${formatNumber(e.count)}:`
                : `${plural(e.ids.length, "ID")}:`}
            </p>
            <ul>
              {e.ids.map((one, i, all) => (
                <li key={one}>
                  <CopyableId
                    value={one}
                    name={`ID ${i + 1} of ${all.length}`}
                  />
                </li>
              ))}
            </ul>
          </div>
        ) : null}
        {e.action === "FOUNDRY_AUDIT_ACTION_UNSPECIFIED" && (
          <p className="wk-note">
            A newer release of Foundry recorded this action.
          </p>
        )}
      </div>
    </Dialog>
  );
}

// Today in the viewer's zone, for an export's file name.
const today = () => {
  const d = new Date();
  return [
    d.getFullYear(),
    String(d.getMonth() + 1).padStart(2, "0"),
    String(d.getDate()).padStart(2, "0"),
  ].join("-");
};

/**
 * Exports what the filters match, page after page, with how many so far
 * and Cancel; then downloads the file and closes, or says why not. Closes
 * with `refused` when the plan doesn't include Export.
 */
function ExportDialog({
  format,
  filters,
  ids,
  names,
  onClose,
}: {
  format: ExportFormat;
  filters: AuditFilters;
  ids: readonly string[];
  names: AuditNames;
  onClose: (refused?: boolean) => void;
}) {
  const { id, slug, notify } = useWorkspace();
  const [count, setCount] = useState(0),
    [error, setError] = useState(""),
    [capped, setCapped] = useState(false);
  const done = useRef(onClose);
  done.current = onClose;
  useEffect(() => {
    const stop = new AbortController();
    exportAudit(id, listQuery(filters, ids), setCount, stop.signal)
      .then(({ events, complete }) => {
        const text = format === "csv" ? toCsv(events, names) : toJsonl(events);
        const url = URL.createObjectURL(
          new Blob([text], {
            type: format === "csv" ? "text/csv" : "application/x-ndjson",
          }),
        );
        Object.assign(document.createElement("a"), {
          href: url,
          download: exportFileName(slug, filters, format, today()),
        }).click();
        // The download reads the URL after the click returns.
        setTimeout(() => URL.revokeObjectURL(url), 40_000);
        trackEvent("audit_log_exported", { format });
        if (complete) {
          notify(`Exported ${plural(events.length, "event")}`);
          done.current();
        } else setCapped(true);
      })
      .catch((e: unknown) => {
        if (stop.signal.aborted) return;
        if (isProRequired(e)) done.current(true);
        else setError((e as Error).message);
      });
    return () => stop.abort();
    // One export per dialog: what it was opened with.
  }, []);
  return (
    <Dialog
      title="Exporting the audit log"
      size="sm"
      onClose={() => onClose()}
      footer={
        <Button size="sm" onClick={() => onClose()}>
          {capped || error ? "Close" : "Cancel"}
        </Button>
      }
    >
      {error ? (
        <p role="alert" className="hf-form-error">
          Couldn’t export the audit log. {error}
        </p>
      ) : capped ? (
        <p>
          Exported the newest {formatNumber(count)} events, the most one export
          holds. Narrow the dates to export more.
        </p>
      ) : (
        <p aria-live="polite">
          {formatNumber(count)} {count === 1 ? "event" : "events"} so far…
        </p>
      )}
    </Dialog>
  );
}
