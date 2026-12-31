import { useEffect, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import {
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  Braces,
  Folder,
  MoreHorizontal,
  Pencil,
  Settings2,
  Shapes,
  Table2,
  Trash2,
} from "lucide-react";
import type { Connector, FoundryEventBatch } from "../../../shared/wfe";
import { paths } from "../../paths";
import { RefreshFailed, canManage, useAction, useWorkspace } from "../../ui";
import {
  Button,
  ConfirmDialog,
  DataGrid,
  Dialog,
  DropdownMenu,
  EmptyState,
  KeyValue,
  MenuItem,
  Page,
  PageHeader,
  Panel,
  RelativeTime,
  Section,
  Select,
  SkeletonText,
  SourceLogo,
  Tag,
  connectorLabel,
  formatDate,
  formatNumber,
  plural,
  NoValue,
} from "../../kit";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import { readersText } from "../documents/model";
import { useOntologyNames } from "../documents/sets";
import {
  connectorQuery,
  deleteConnector,
  setEventTextField,
  syncConnector,
  useSetsAfterSyncs,
} from "./data-api";
import { EventSourceForm } from "./event-source-form";
import { AddToOntology, EventSourceSetup } from "./event-source-setup";
import {
  EventSourceSend,
  EventSourceSendDialog,
  useEventSends,
} from "./event-source-send";
import {
  eventCapacity,
  eventSourceLine,
  eventsConfig,
  eventsTable,
  formatBytes,
  isLiveSync,
  piecesSet,
  setHolding,
  setSpend,
  textFieldChoices,
  textFieldConfirm,
  textFieldProblem,
} from "./model";
import { useAccessCheck } from "../workspace/access-guard";
import { errorText } from "../../api";

const crumbs = [{ label: "Connectors", to: paths.data() }];
// As the connection page's sync history: four columns of one width.
const COL = 170;

/**
 * /data/connections/:connectorId of an event source (an API source, or a
 * Clay source, labelled Clay, whose send panel holds Clay's steps): what it is (its name and
 * description, which owners and admins edit), the fields its pieces have
 * carried with their types (read-only: a field keeps its first type), its
 * table, its state, capacity and recent sends, and its send panel. It has
 * no credential, test, schedule or Sync: pieces sync as they arrive. A sync
 * that failed shows why, with Resume. While it waits for pieces, or a sync
 * of it is live (a new text field's), it polls its sends and itself, so its
 * state moves on without a reload, and its set is read again as each sync
 * ends. While nothing has been sent to an API source the page is its setup
 * (event-source-setup.tsx), and once it has records Add to an ontology
 * drafts with them. ?token=new (the Helix MCP's token link) opens the send panel in a
 * dialog. Its text field (owners and admins choose it; members read it) makes
 * its newest pieces documents of its own set (Documents), which shows how
 * many it holds of how many, with a link into its folder of the Documents
 * panel, and Details what extracting them has spent of its allowance
 * this month. `source` is the page's connector query's, re-read with it.
 */
export function EventSourcePage({ source: c }: { source: Connector }) {
  const { id, role, notify } = useWorkspace(),
    manage = canManage(role),
    action = useAction(),
    qc = useQueryClient(),
    navigate = useNavigate(),
    [params, setParams] = useSearchParams();
  const { sends, state, waiting } = useEventSends(c);
  // Another reader of the page's connector query, polling while it waits or
  // a sync of it is live.
  useQuery(connectorQuery(id, c.id, waiting || isLiveSync(c.lastSync)));
  useSetsAfterSyncs(id, [c]);
  const sets = useQuery(documentSetQueries.list(id)),
    ontologyName = useOntologyNames(),
    pieces = piecesSet(sets.data, c.id),
    piecesLabel = pieces?.name || pieces?.id || "",
    readers = pieces?.readBy || [],
    spend = setSpend(pieces?.connector);
  // Its newest piece's page opens the set's folder in the Documents panel. An
  // emptied set keeps no link to a piece it held.
  const listed = useInfiniteQuery({
      ...documentQueries.set(id, pieces?.id || ""),
      enabled: !!pieces?.documents,
    }),
    newest = pieces?.documents
      ? listed.data?.pages[0]?.documents?.[0]
      : undefined;
  const [editing, setEditing] = useState(false),
    [adding, setAdding] = useState(false),
    // An API source nothing was sent to when the page opened is still being
    // set up: undefined until its sends say. It stays so as its first
    // records arrive, for the step after them.
    [setup, setSetup] = useState<boolean | undefined>(
      // events-only: a Clay source's setup is its guide, in its form.
      c.kind === "events" ? undefined : false,
    ),
    [deleting, setDeleting] = useState<"confirm" | "pending" | null>(null);
  useEffect(() => {
    if (setup === undefined && !sends.isPending)
      setSetup(state?.type === "empty");
  }, [setup, sends.isPending]);
  // Who would stop reading through source grants, asked before it goes.
  const access = useAccessCheck();
  const tokenDialog = params.get("token") === "new",
    closeTokenDialog = () =>
      setParams(
        (p) => {
          const next = new URLSearchParams(p);
          next.delete("token");
          return next;
        },
        { replace: true },
      );
  const noun = c.kind === "clay" ? "Clay source" : "API source",
    name = c.name || connectorLabel(c.kind),
    { description, fields = [], textField } = eventsConfig(c),
    table = eventsTable(c),
    batches = sends.data?.batches || [],
    last = batches[0]?.createdAt,
    capacity = eventCapacity(sends.data?.capacity),
    failed =
      c.lastSync?.status === "CONNECTOR_SYNC_STATUS_FAILED" && c.lastSync;
  // Leaves the page before the deleted source is refetched as missing.
  const remove = async () => {
    setDeleting("pending");
    if (!(await access.check({ deleteConnector: c.id }, `Delete ${noun}`)))
      return setDeleting("confirm");
    try {
      await deleteConnector(id, c.id);
      navigate(paths.data());
      qc.removeQueries({ queryKey: [id, "connectors", c.id] });
      // Its set and its documents went with it.
      await Promise.all(
        ["connectors", "document-sets", "documents"].map((key) =>
          qc.invalidateQueries({ queryKey: [id, key] }),
        ),
      );
      notify(`${noun} deleted`);
    } catch (e) {
      setDeleting("confirm");
      notify(errorText(e), true);
    }
  };
  return (
    <Page>
      <PageHeader
        breadcrumbs={[...crumbs, { label: name }]}
        icon={<SourceLogo source={c.kind} size={42} />}
        title={name}
        subtitle={connectorLabel(c.kind)}
        meta={
          <>
            <span>
              {state
                ? eventSourceLine(state)
                : sends.isPending
                  ? "Reading its sends…"
                  : "Couldn’t read its sends"}
            </span>
            {last && (
              <RelativeTime value={last} prefix="Last record received " />
            )}
          </>
        }
        actions={
          <>
            {manage && setup === false && state?.type === "synced" && (
              <Button icon={Shapes} onClick={() => setAdding(true)}>
                Add to an ontology
              </Button>
            )}
            {manage && (
              <DropdownMenu
                label={`${noun} actions`}
                align="end"
                trigger={<MoreHorizontal size={16} aria-hidden />}
              >
                {setup && (
                  <MenuItem icon={Settings2} onSelect={() => setSetup(false)}>
                    Show its details
                  </MenuItem>
                )}
                <MenuItem icon={Pencil} onSelect={() => setEditing(true)}>
                  Edit {noun}
                </MenuItem>
                <MenuItem
                  icon={Trash2}
                  danger
                  onSelect={() => setDeleting("confirm")}
                >
                  Delete {noun}
                </MenuItem>
              </DropdownMenu>
            )}
          </>
        }
      />
      <RefreshFailed query={sends} />
      {failed && (
        <div role="alert" className="error-box dc-sync-error dc-event-paused">
          <p>
            <strong>The last sync failed.</strong> {failed.error}
          </p>
          {manage && (
            <Button
              size="sm"
              pending={action.pending}
              onClick={() =>
                void action.run(
                  () => syncConnector(id, c.id, "api_source"),
                  "Sync queued",
                )
              }
            >
              Resume
            </Button>
          )}
        </div>
      )}
      {setup === undefined ? (
        <SkeletonText lines={6} />
      ) : setup ? (
        <div className="dc-connect-page">
          <EventSourceSetup source={c} draft onDone={() => setSetup(false)} />
        </div>
      ) : (
        <>
          <div className="dc-connection-grid">
            <Panel title="Recent sends" padded={false}>
              <DataGrid<FoundryEventBatch>
                label="Recent sends"
                typeIcons={false}
                loading={sends.isPending}
                rows={batches}
                getRowKey={(b) => b.id}
                maxHeight={360}
                emptyText={
                  sends.error && !sends.data
                    ? `Couldn’t load its sends. ${errorText(sends.error)}`
                    : "Nothing sent yet."
                }
                columns={[
                  {
                    key: "createdAt",
                    label: "Received",
                    type: "timestamp",
                    width: COL,
                    render: (b) => (
                      <span className="dc-clip">
                        {b.createdAt ? (
                          <RelativeTime value={b.createdAt} />
                        ) : (
                          <NoValue />
                        )}
                      </span>
                    ),
                  },
                  {
                    key: "pieces",
                    label: "Records",
                    type: "integer",
                    width: COL,
                    render: (b) => formatNumber(b.pieces || 0),
                  },
                  {
                    key: "bytes",
                    label: "Size",
                    width: COL,
                    sortValue: (b) => Number(b.bytes || 0),
                    render: (b) => formatBytes(b.bytes),
                  },
                  {
                    key: "synced",
                    label: "Table",
                    width: COL,
                    render: (b) => (b.synced ? "Synced" : "Arriving"),
                  },
                ]}
              />
            </Panel>
            <Panel title="Details">
              <KeyValue
                items={[
                  { label: "Connector", value: connectorLabel(c.kind) },
                  { label: "Description", value: description },
                  {
                    label: "Text field",
                    value: textField ? (
                      <span className="hf-mono">{textField}</span>
                    ) : (
                      "None"
                    ),
                  },
                  ...(spend
                    ? [
                        {
                          label: "Extraction",
                          value: (
                            <span
                              className={
                                spend.level === "room"
                                  ? undefined
                                  : "dc-capacity-warn"
                              }
                            >
                              {spend.text}
                            </span>
                          ),
                          hint:
                            spend.level === "paused"
                              ? `Paused until ${spend.until}: its syncs add no new records as documents until then, so ontologies keep the records they have.`
                              : spend.level === "warn"
                                ? "Once it is spent, its syncs add no new records as documents until next month."
                                : "Extracting its records as they arrive and at refreshes, for every ontology that reads them. A load a person starts spends its own budget.",
                        },
                      ]
                    : []),
                  {
                    label: "Capacity",
                    value: capacity && (
                      <span
                        className={
                          capacity.warn ? "dc-capacity-warn" : undefined
                        }
                      >
                        {capacity.text}
                      </span>
                    ),
                    hint: capacity?.warn
                      ? "Once it is full, sends are refused: send new records to a new API source before then."
                      : undefined,
                  },
                  {
                    label: "Created",
                    value: c.createdAt && formatDate(c.createdAt),
                  },
                ]}
              />
            </Panel>
          </div>
          <Section
            title="Fields"
            id="es-fields"
            description="The top-level keys its records have carried, each with the JSON type it first had. A field keeps its first type."
          >
            {fields.length ? (
              <DataGrid
                label="Fields"
                rows={fields}
                getRowKey={(f) => f.name}
                maxHeight={320}
                columns={[
                  {
                    key: "name",
                    label: "Field",
                    width: 260,
                    render: (f) => <span className="hf-mono">{f.name}</span>,
                  },
                  {
                    key: "type",
                    label: "Type",
                    width: 200,
                    render: (f) =>
                      !f.type || f.type === "null" ? "null so far" : f.type,
                  },
                ]}
              />
            ) : (
              <EmptyState
                size="sm"
                icon={Braces}
                title="No fields yet"
                text="Its fields are learned from the records sent to it."
              />
            )}
          </Section>
          <Section
            title="Table"
            id="es-table"
            description="Its records, one row per id: a later record with the same id replaces the earlier one."
          >
            {table ? (
              <ul className="dc-dataset-list" aria-label="Synced tables">
                <li>
                  <Link to={paths.syncedTable(c.id, table.name)}>
                    <Table2 size={15} aria-hidden />
                    <strong className="ds-name" title={table.name}>
                      {table.name}
                    </strong>
                    <span className="dc-dataset-meta">
                      {plural(Number(table.rowCount || 0), "row")} ·{" "}
                      {plural((table.columns || []).length, "column")}
                    </span>
                    <span className="dc-dataset-meta">Key id</span>
                  </Link>
                </li>
              </ul>
            ) : (
              <EmptyState
                size="sm"
                icon={Table2}
                title="No table yet"
                text="Its table appears with the first sync, about a minute after the first records arrive."
              />
            )}
          </Section>
          <Section
            title="Documents"
            id="es-documents"
            description="With a text field, its newest records are Markdown documents of a set of its own, which ontologies read by entity extraction. Extracting them as they arrive is about 1 cent a record for each ontology, within the API source’s allowance for the month."
          >
            <div className="dc-event-documents">
              {manage && <EventSourceTextField source={c} />}
              {pieces ? (
                <ul className="dt-sets" aria-label="Document sets">
                  <li aria-label={piecesLabel}>
                    <Folder size={16} className="dt-icon" aria-hidden />
                    <span className="dt-set-text">
                      <strong>
                        {newest ? (
                          <Link
                            to={paths.dataDocument(newest.id)}
                            title="Its newest record, in its folder of the Documents panel"
                          >
                            {piecesLabel}
                          </Link>
                        ) : (
                          piecesLabel
                        )}
                      </strong>
                      <span>
                        {setHolding(pieces)} records ·{" "}
                        {readersText(piecesLabel, readers, ontologyName)}
                      </span>
                    </span>
                    <Tag tone={readers.length ? "success" : "neutral"}>
                      {readers.length
                        ? `Read by ${readers.length === 1 ? ontologyName(readers[0]!.ontologyId) : plural(readers.length, "ontology", "ontologies")}`
                        : "Not read"}
                    </Tag>
                  </li>
                </ul>
              ) : (
                <EmptyState
                  size="sm"
                  icon={Folder}
                  title={textField ? "No documents yet" : "No text field"}
                  text={
                    textField
                      ? "Its records become documents at its next sync."
                      : manage
                        ? "Choose the field that holds each record’s text, and its newest records become documents."
                        : "An owner or admin of the workspace chooses the field that holds each record’s text."
                  }
                />
              )}
            </div>
          </Section>
          <Section
            title="Send records"
            id="es-send"
            description={
              c.kind === "clay"
                ? "A Clay table’s HTTP API column sends each row as a record, with an API key as its bearer. Anyone who can send can replace a record by its id."
                : "From your server, with an API key. A record sent again with the same id replaces it."
            }
          >
            <EventSourceSend source={c} />
          </Section>
        </>
      )}
      {adding && (
        <Dialog
          title={`Add ${name} to an ontology`}
          onClose={() => setAdding(false)}
        >
          <AddToOntology source={c} />
        </Dialog>
      )}
      {editing && (
        <Dialog
          title={`Edit ${name}`}
          size="lg"
          onClose={() => setEditing(false)}
        >
          <div className="dc-connect-form">
            <EventSourceForm
              connector={c}
              onDone={async (_, message) => {
                await qc.invalidateQueries({ queryKey: [id, "connectors"] });
                setEditing(false);
                notify(message);
              }}
            />
          </div>
        </Dialog>
      )}
      {tokenDialog && (
        <EventSourceSendDialog connectorId={c.id} onClose={closeTokenDialog} />
      )}
      {deleting && (
        <ConfirmDialog
          title={`Delete “${name}”?`}
          description="Deletes its records and their documents, and revokes its API keys."
          confirmLabel={`Delete ${noun}`}
          permanent
          tone="danger"
          pending={deleting === "pending"}
          onCancel={() => setDeleting(null)}
          onConfirm={remove}
        />
      )}
      {access.dialog}
    </Page>
  );
}

// "Another field…" among the text field's choices: a backtick, which no
// field's name may hold, so it is never a field.
const OTHER = "`";

/**
 * An API source's text field, for owners and admins: none, a field its
 * pieces have carried as a string or only as null (textFieldChoices), or
 * another typed by name, checked as the WFE checks it (textFieldProblem).
 * Saving asks first, saying what it costs (textFieldConfirm), then sends the
 * text field alone (setEventTextField), so its description stays; the WFE
 * queues the one full sync that re-renders its newest pieces, and refuses
 * the change while a sync of the source is live, whose message shows here.
 * It reads the source's set and its readers itself, so it works wherever a
 * source shows: its page, and the Ontology area's source picker, in place.
 * `onSaved` hears of the source as saved.
 */
export function EventSourceTextField({
  source,
  onSaved,
}: {
  source: Connector;
  onSaved?: (source: Connector) => void;
}) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient(),
    sets = useQuery(documentSetQueries.list(id)),
    ontologyName = useOntologyNames();
  const config = eventsConfig(source),
    held = config.textField || "",
    fields = config.fields || [];
  // "" for none, OTHER while a name is typed, else a field's name.
  const [choice, setChoice] = useState(held),
    [typed, setTyped] = useState(""),
    // The text field the choice started from: once the source has another
    // (saved here or elsewhere), the choice starts again from that one.
    [from, setFrom] = useState(held),
    [confirming, setConfirming] = useState<"confirm" | "pending" | null>(null),
    [error, setError] = useState("");
  if (from !== held) {
    setFrom(held);
    setChoice(held);
    setTyped("");
  }
  const next = choice === OTHER ? typed : choice,
    problem = next ? textFieldProblem(next, fields) : undefined,
    ready = next !== held && !problem && (choice !== OTHER || !!typed),
    set = piecesSet(sets.data, source.id),
    confirm = textFieldConfirm(
      held,
      next,
      set,
      (set?.readBy || []).map((r) => ontologyName(r.ontologyId)),
    );
  const save = async () => {
    setConfirming("pending");
    try {
      const saved = await setEventTextField(id, source, next);
      await Promise.all(
        ["connectors", "document-sets"].map((key) =>
          qc.invalidateQueries({ queryKey: [id, key] }),
        ),
      );
      setConfirming(null);
      notify(next ? "Text field saved" : "Text field cleared");
      onSaved?.(saved.connector);
    } catch (e) {
      setConfirming(null);
      setError(errorText(e));
    }
  };
  return (
    <div className="connect-data">
      <form
        className="form-grid"
        onSubmit={(e) => {
          e.preventDefault();
          if (!ready) return;
          setError("");
          setConfirming("confirm");
        }}
      >
        <label>
          Text field
          <Select
            label="Text field"
            value={choice}
            onChange={(value) => {
              setChoice(value);
              setError("");
            }}
            options={[
              { value: "", label: "None" },
              ...textFieldChoices(config).map((name) => {
                const field = fields.find((f) => f.name === name);
                return {
                  value: name,
                  label: name,
                  hint: !field
                    ? undefined
                    : field.type === "string"
                      ? "string"
                      : "null so far",
                };
              }),
              { value: OTHER, label: "Another field…" },
            ]}
          />
          <small className="muted">
            The top-level field holding each record’s text. Once chosen, later
            records must send it as a string.
          </small>
        </label>
        {choice === OTHER && (
          <label>
            Field name
            <input
              autoFocus
              placeholder="e.g. reply"
              value={typed}
              onChange={(e) => {
                setTyped(e.target.value);
                setError("");
              }}
            />
            <small className="muted">
              {(typed && problem) ||
                "A field its records haven’t carried yet, which they must then send as a string."}
            </small>
          </label>
        )}
        <div className="span2">
          <Button type="submit" variant="primary" disabled={!ready}>
            Save text field
          </Button>
        </div>
      </form>
      {error && (
        <p role="alert" className="error-box">
          {error}
        </p>
      )}
      {confirming && (
        <ConfirmDialog
          title={confirm.title}
          description={confirm.text}
          confirmLabel={confirm.action}
          tone={next ? "default" : "danger"}
          pending={confirming === "pending"}
          onCancel={() => setConfirming(null)}
          onConfirm={save}
        />
      )}
    </div>
  );
}
