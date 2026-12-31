import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Bot, Plus, Share2, Shapes } from "lucide-react";
import type {
  Connector,
  CreateFoundryEventSourceTokenResponse,
  EventSourceField,
} from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { errorText } from "../../api";
import {
  Button,
  ButtonLink,
  CopyButton,
  DataGrid,
  Field,
  Segmented,
  Select,
  StatusBadge,
  Tag,
  formatNumber,
  plural,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { Callout, FlowStep } from "../ontology/parts";
import { ontologyQueries } from "../ontology/queries";
import { SAMPLE } from "../ontology/sample";
import { ontologyName } from "../ontology/scope";
import { ProGate, isProRequired } from "../workspace/pro-gate";
import {
  connectorQuery,
  createConnector,
  createEventToken,
  updateConnector,
} from "./data-api";
import { CopySetupPrompt, SendCode, useEventSends } from "./event-source-send";
import {
  declaredFields,
  guessId,
  idChoices,
  readExample,
  readJsonSchema,
  schemaText,
  type Shape,
  type ShapeField,
} from "./event-source-shape";
import { EventSourceTokens } from "./event-source-tokens";
import { eventsConfig, fieldNameProblem } from "./model";

// Setting an API source up, on one page: the prompt that has a coding agent
// do all of it, then three steps, each open where it is reached. Describe
// your data (its name, what one record is, and its fields from an example
// record, a JSON schema or the first send) makes the source and its first
// API key at once; Send records has the key, the code written for those
// records, and says when the first ones arrive; Add to an ontology opens
// Generate, or a new ontology, with the source chosen. It is
// /data/new/events, a source's own page until something is sent to it, and,
// without its last step (`draft` false), the dialog of the ontology's
// wizard and Generate, which choose the source themselves once it holds
// records.

/** The longest description the WFE stores, in characters. */
const MAX_DESCRIPTION = 1000;

type Mode = "example" | "schema" | "detect";

export function EventSourceSetup({
  source: given,
  draft,
  onCreated,
  onDone,
}: {
  // The source to go on setting up; none makes one.
  source?: Connector;
  // Ends with adding it to an ontology, rather than Done.
  draft: boolean;
  // Hears of the source as soon as it is made: a dialog may be closed
  // without Done.
  onCreated?: (connector: Connector) => void;
  onDone: (connector: Connector, message: string) => void | Promise<void>;
}) {
  const { id, role } = useWorkspace(),
    qc = useQueryClient(),
    [made, setMade] = useState(given),
    // As it is now: another tab, or its page's details, may have edited it.
    read = useQuery({
      ...connectorQuery(id, made?.id || ""),
      enabled: !!made,
    }),
    source = read.data?.connector ?? made,
    // The key made with the source; null when that failed.
    [key, setKey] = useState<CreateFoundryEventSourceTokenResponse | null>(
      null,
    ),
    // What its owner described here: the code sends their example.
    [described, setDescribed] = useState<Described>(),
    [editing, setEditing] = useState(false),
    [preview, setPreview] = useState<Described>();
  // Records arrived: its fields are theirs now.
  const [sent, setSent] = useState(false),
    manage = canManage(role),
    fields = source ? eventsConfig(source).fields?.length || 0 : 0;
  return (
    <div className="dc-setup">
      {!source && (
        <Callout
          icon={Bot}
          tone="muted"
          title="Have your coding agent do all of it"
          text="Paste one prompt into Claude Code, Codex or Cursor. It finds your records, writes the code that sends them and adds them to an ontology."
          action={<CopySetupPrompt primary />}
        />
      )}
      <ol className="on-wizard">
        <FlowStep
          number={1}
          title="Describe your data"
          text="Its name, and what one record looks like"
          state={source && !editing ? "done" : "current"}
          summary={
            source &&
            [source.name, fields ? plural(fields, "field") : ""]
              .filter(Boolean)
              .join(" · ")
          }
          onEdit={
            source && manage && !sent ? () => setEditing(true) : undefined
          }
        >
          <Describe
            source={source}
            start={described}
            onPreview={setPreview}
            onCancel={source && (() => setEditing(false))}
            onSaved={(saved, next, first) => {
              if (!source) {
                setKey(first ?? null);
                onCreated?.(saved);
              }
              qc.setQueryData(connectorQuery(id, saved.id).queryKey, {
                connector: saved,
              });
              setMade(saved);
              setDescribed(next);
              setEditing(false);
            }}
          />
        </FlowStep>
        <FlowStep
          number={2}
          title="Send records"
          text="From your server, with an API key"
          state={!source ? "upcoming" : sent ? "done" : "current"}
          summary="Records are arriving"
          kept={!!source || !!preview?.shape}
        >
          {source ? (
            <Send
              source={source}
              fresh={key}
              shape={described?.shape}
              table={draft}
              onSent={setSent}
            />
          ) : (
            <SendCode shape={preview?.shape} idField={preview?.idField} />
          )}
        </FlowStep>
        {draft && (
          <FlowStep
            number={3}
            title="Add to an ontology"
            text={
              sent
                ? "Foundry drafts a new version that also reads these records"
                : "After your first record arrives"
            }
            state={sent ? "current" : "upcoming"}
          >
            {source && <AddToOntology source={source} />}
          </FlowStep>
        )}
      </ol>
      {source && (!draft || sent) && (
        <div className="dc-setup-foot">
          <Button
            variant={draft ? "ghost" : "primary"}
            onClick={() => void onDone(source, "API source created")}
          >
            {draft ? "Go to the source" : "Done"}
          </Button>
          {!draft && (
            <p className="muted small">
              Find it under API sources here once its first records arrive.
            </p>
          )}
        </div>
      )}
    </div>
  );
}

// What step 1 holds: how the fields are given, each way's text, and the
// shape read from it (none when the first send decides), and the field that
// is each record's unique id.
type Described = {
  mode: Mode;
  texts: { example: string; schema: string };
  shape?: Shape;
  idField?: string;
};

const EXAMPLE = `{
  "incident_id": "inc-123",
  "title": "Checkout latency spike",
  "severity": 2,
  "resolved": false
}`;
const SCHEMA = `{
  "type": "object",
  "properties": {
    "incident_id": { "type": "string" },
    "severity": { "type": "integer" }
  }
}`;

// Step 1's form: it makes the source with its fields and its first API key,
// or, until something is sent, changes them.
function Describe({
  source,
  start,
  onPreview,
  onCancel,
  onSaved,
}: {
  source?: Connector;
  start?: Described;
  // What it reads now, for step 2's code before the source is made.
  onPreview: (described: Described) => void;
  onCancel?: () => void;
  onSaved: (
    connector: Connector,
    described: Described,
    key?: CreateFoundryEventSourceTokenResponse,
  ) => void;
}) {
  const { id } = useWorkspace(),
    qc = useQueryClient(),
    // As it was when the form opened: only what is changed here is saved.
    [opened] = useState(source),
    stored = opened ? eventsConfig(opened) : {},
    declared: EventSourceField[] = stored.fields || [],
    declaredText = schemaText([
      ...(stored.idField === "id" ? [{ name: "id", type: "string" }] : []),
      ...declared,
    ]);
  const [name, setName] = useState(opened?.name || ""),
    [description, setDescription] = useState(stored.description || ""),
    [mode, setMode] = useState<Mode>(
      start?.mode ??
        (declared.length ? "schema" : stored.idField ? "detect" : "example"),
    ),
    [texts, setTexts] = useState(
      start?.texts ?? {
        example: "",
        schema: declared.length ? declaredText : "",
      },
    ),
    [picked, setPicked] = useState(stored.idField || ""),
    [pending, setPending] = useState(false),
    [error, setError] = useState<Error | null>(null);
  const text = mode === "detect" ? "" : texts[mode],
    read = !text.trim()
      ? undefined
      : mode === "example"
        ? readExample(text)
        : readJsonSchema(text),
    shape = read?.ok ? read.shape : undefined,
    choices = shape ? idChoices(shape) : [],
    named = picked.trim(),
    // No field to choose from until the first send: it is typed.
    unnamed = named && named !== "id" ? fieldNameProblem(named) : undefined,
    idField =
      mode === "detect"
        ? (!unnamed && named) || undefined
        : shape && (choices.includes(picked) ? picked : guessId(shape)),
    // Without one, two records can't be told apart.
    unidentified = !!shape && !idField,
    described: Described = {
      mode,
      texts,
      ...(shape ? { shape } : {}),
      ...(idField ? { idField } : {}),
    },
    ready = !!name.trim() && !!idField;
  useEffect(() => {
    if (!source) onPreview(described);
  }, [mode, text, idField]);
  const submit = async () => {
    setPending(true);
    setError(null);
    const fields = shape && declaredFields(shape),
      same = (a: EventSourceField[], b: EventSourceField[]) =>
        a.length === b.length &&
        a.every((f) =>
          b.some(
            (g) =>
              g.name === f.name && (g.type || "null") === (f.type || "null"),
          ),
        ),
      events = {
        ...(description.trim() !== (stored.description || "")
          ? { description: description.trim() }
          : {}),
        ...(fields && !same(fields, declared) ? { fields } : {}),
        ...(idField !== stored.idField ? { idField } : {}),
      },
      renamed = name.trim() !== opened?.name,
      changed = Object.keys(events).length > 0;
    try {
      const { connector } = !opened
        ? await createConnector(id, { name: name.trim(), config: { events } })
        : renamed || changed
          ? await updateConnector(id, opened.id, {
              ...(renamed ? { name: name.trim() } : {}),
              ...(changed ? { config: { events } } : {}),
            })
          : { connector: opened };
      if (!opened) trackEvent("connector_created", { kind: "events" });
      // A key that can't be made is made in step 2, which says why not.
      const key = opened
        ? undefined
        : await createEventToken(id, connector.id).catch(() => undefined);
      void qc.invalidateQueries({ queryKey: [id, "connectors"] });
      onSaved(connector, described, key);
    } catch (e) {
      setError(e as Error);
      setPending(false);
    }
  };
  return (
    <form
      className="dc-describe"
      onSubmit={(e) => {
        e.preventDefault();
        if (ready && !pending) void submit();
      }}
    >
      <Field label="Name">
        <input
          required
          maxLength={120}
          placeholder="e.g. Incidents"
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
      </Field>
      <Field label="What is one record?">
        <input
          maxLength={MAX_DESCRIPTION}
          placeholder="e.g. One production incident"
          value={description}
          onChange={(e) => setDescription(e.target.value)}
        />
      </Field>
      <div className="dc-describe-mode">
        <span aria-hidden>Get its fields from</span>
        <Segmented
          label="Get its fields from"
          value={mode}
          onChange={(v) => {
            setMode(v as Mode);
            setError(null);
          }}
          options={[
            { value: "example", label: "An example" },
            { value: "schema", label: "A JSON schema" },
            // Fields declared already are changed, never forgotten.
            ...(declared.length
              ? []
              : [{ value: "detect", label: "The first send" }]),
          ]}
        />
      </div>
      {mode === "detect" ? (
        <Field
          label="Unique id"
          hint="The field that tells two records apart. Foundry learns the others from your first send."
          error={unnamed}
        >
          <input
            required
            spellCheck={false}
            placeholder="e.g. incident_id"
            value={picked}
            onChange={(e) => setPicked(e.target.value)}
          />
        </Field>
      ) : (
        <>
          <Field
            className="dc-describe-json"
            label={mode === "example" ? "Example record" : "JSON schema"}
            hint={
              mode === "example"
                ? "Paste a real one. It isn’t sent or stored."
                : "Of one record. Only its top-level fields are read."
            }
            error={
              read && !read.ok
                ? read.problem
                : unidentified &&
                  "Add a field that is unique to each record: text with no spaces, or a number."
            }
          >
            <textarea
              className="hf-mono"
              rows={11}
              spellCheck={false}
              placeholder={mode === "example" ? EXAMPLE : SCHEMA}
              value={text}
              onChange={(e) => {
                setTexts({ ...texts, [mode]: e.target.value });
                setError(null);
              }}
            />
          </Field>
          <div className="dc-describe-fields">
            <DataGrid<ShapeField>
              label="Fields"
              typeIcons={false}
              rows={shape?.fields || []}
              getRowKey={(f) => f.name}
              maxHeight={230}
              emptyText="Its fields show here."
              columns={[
                {
                  key: "name",
                  label: "Field",
                  width: 190,
                  sortable: false,
                  render: (f) => (
                    <span className="dc-describe-field">
                      <span className="hf-mono">{f.name}</span>
                      {f.name === idField && <Tag>id</Tag>}
                    </span>
                  ),
                },
                {
                  key: "type",
                  label: "Type",
                  width: 130,
                  sortable: false,
                  render: (f) =>
                    f.type === "null" ? (
                      <span className="muted">from first send</span>
                    ) : (
                      f.type
                    ),
                },
              ]}
            />
            {choices.length > 1 && (
              <div className="dc-send-id">
                <span aria-hidden>Unique id</span>
                <Select
                  label="Unique id"
                  value={idField!}
                  onChange={setPicked}
                  options={choices.map((c) => ({ value: c, label: c }))}
                  align="end"
                />
              </div>
            )}
          </div>
        </>
      )}
      <div className="dc-describe-wide dc-event-actions">
        <Button
          type="submit"
          variant="primary"
          pending={pending}
          disabled={!ready}
        >
          {source ? "Save" : "Create and get API key"}
        </Button>
        {onCancel && (
          <Button variant="ghost" onClick={onCancel}>
            Cancel
          </Button>
        )}
      </div>
      {error && (
        <div className="dc-describe-wide">
          {isProRequired(error) ? (
            <ProGate feature="API sources" />
          ) : (
            <p role="alert" className="error-box">
              {errorText(error)}
            </p>
          )}
        </div>
      )}
    </form>
  );
}

// Step 2 of a source that exists: its key, the code, and what has arrived,
// asked again while nothing has reached its table.
function Send({
  source,
  fresh,
  shape,
  table,
  onSent,
}: {
  source: Connector;
  fresh: CreateFoundryEventSourceTokenResponse | null;
  // What its owner just described, for the code.
  shape?: Shape;
  // Links to its table, which leaves the page.
  table: boolean;
  onSent: (sent: boolean) => void;
}) {
  const { live, state } = useLive(source),
    { id: ws } = useWorkspace(),
    arrived = !!state && state.type !== "empty";
  useEffect(() => {
    if (arrived) onSent(true);
  }, [arrived]);
  // Once records arrive the key and the code step aside for the next step.
  const [open, setOpen] = useState(false),
    names = (eventsConfig(live).fields || []).map((f) => f.name);
  return (
    <div className="dc-event-send">
      <div className="dc-event-send" hidden={arrived && !open}>
        <EventSourceTokens source={source} fresh={fresh} />
        <SendCode source={live} shape={shape} />
      </div>
      <div className="dc-setup-live">
        <div role="status">
          <StatusBadge
            status={arrived ? "succeeded" : "running"}
            label={
              arrived
                ? `${plural(state.type === "received" ? state.pieces : state.rows, "record")} received`
                : "Waiting for your first record"
            }
          />
          {arrived && names.length > 0 && (
            <small className="muted">
              With {names.slice(0, 6).join(", ")}
              {names.length > 6 &&
                ` and ${formatNumber(names.length - 6)} more`}
            </small>
          )}
        </div>
        {arrived ? (
          <div>
            <Button
              size="sm"
              variant="ghost"
              aria-expanded={open}
              onClick={() => setOpen(!open)}
            >
              {open ? "Hide the code" : "Show the code"}
            </Button>
            {table && state.type === "synced" && (
              <ButtonLink size="sm" to={paths.syncedTable(source.id, "events")}>
                See the records
              </ButtonLink>
            )}
          </div>
        ) : (
          <CopyButton
            size="sm"
            icon={Share2}
            what="a message for a teammate"
            text={() => teammateText(source, ws)}
          >
            Copy for a teammate
          </CopyButton>
        )}
      </div>
    </div>
  );
}

// The source as it is now and where its records are, read again while it
// waits for them.
function useLive(source: Connector) {
  const { id } = useWorkspace(),
    live = useQuery(connectorQuery(id, source.id)).data?.connector ?? source,
    { state, waiting } = useEventSends(live);
  // Another reader of the same query, polling.
  useQuery(connectorQuery(id, source.id, waiting));
  return { live, state };
}

/** What to send whoever writes the code: the source's page, never a key. */
const teammateText = (source: Connector, workspaceId: string) =>
  [
    `Please send our “${source.name}” records to Helix Foundry.`,
    `The code to copy is here: ${window.location.origin}${paths.connection(source.id)}?${new URLSearchParams({ workspace: workspaceId, token: "new" })}`,
    "An owner or admin of the workspace makes the API key on that page. It goes in HELIX_EVENT_TOKEN on the server, never in a message.",
  ].join("\n");

/**
 * Adds an API source to an ontology: one that is there, whose Generate form
 * then opens reading what its current version reads and this source, or a
 * new one, whose wizard opens on its sources with this one chosen. Drafting
 * waits for the source's first sync, as the WFE takes no empty source.
 */
export function AddToOntology({ source }: { source: Connector }) {
  const { id, role } = useWorkspace(),
    navigate = useNavigate(),
    { live, state } = useLive(source),
    list = useQuery(ontologyQueries.list(id)),
    ontologies = (list.data?.ontologies || []).filter(
      (o) => o.name !== SAMPLE.ontology,
    ),
    [picked, setPicked] = useState<string>(),
    chosen = picked ?? ontologies[0]?.id ?? "",
    group = useRef(`ontology-${source.id}`).current,
    synced = state?.type === "synced";
  if (!canManage(role))
    return (
      <p className="muted small">
        An owner or admin of the workspace adds it to an ontology.
      </p>
    );
  if (list.isPending) return null;
  const pick = {
    connectorId: source.id,
    mode: eventsConfig(live).textField
      ? ("FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION" as const)
      : ("FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED" as const),
  };
  return (
    <div className="dc-add">
      <ul className="on-connectors" role="radiogroup" aria-label="Ontology">
        {[
          ...ontologies.map((o) => ({
            id: o.id,
            name: ontologyName(o),
            Icon: Shapes,
          })),
          {
            id: "",
            name: "New ontology",
            Icon: Plus,
          },
        ].map(({ id: value, name, Icon }) => (
          <li key={value} className="on-connector" role="presentation">
            <div className="on-connector-row">
              <label className="on-check">
                <input
                  type="radio"
                  name={group}
                  checked={chosen === value}
                  onChange={() => setPicked(value)}
                />
                <Icon size={18} aria-hidden />
                <span className="on-connector-text">
                  <strong>{name}</strong>
                </span>
              </label>
            </div>
          </li>
        ))}
      </ul>
      <div className="dc-event-actions">
        <Button
          variant="primary"
          disabled={!synced}
          onClick={() =>
            navigate(
              chosen
                ? paths.generate(chosen, { addEventSource: pick })
                : paths.newOntology(pick),
            )
          }
        >
          Draft with this data
        </Button>
        {!synced && (
          <small className="muted" role="status">
            Ready in about a minute, once Foundry has read the first records.
          </small>
        )}
      </div>
    </div>
  );
}
