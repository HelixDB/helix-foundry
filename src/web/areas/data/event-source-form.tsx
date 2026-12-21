import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import type { Connector } from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { useWorkspace } from "../../ui";
import { ProGate, isProRequired } from "../workspace/pro-gate";
import { createConnector, updateConnector } from "./data-api";
import { EventSourceSend } from "./event-source-send";
import { eventsConfig } from "./model";
import { errorText } from "../../api";

// A new event source, in the connection form's style (connection-form.tsx):
// an API source's name and what each piece is, a Clay source's also with
// its key column and text field, then, once made, its send panel in place of
// the form, so a token and the prompt (or Clay's steps) are a click away;
// Done hands the source on. `onCreated` hears of it as soon as it is made,
// since the form may be closed without Done. Editing (`connector` set)
// changes the name, description and a Clay source's key column only: its
// fields are learned from the pieces sent, never written here, and its text
// field is chosen on its page.

/** The longest description the WFE stores, in characters. */
const MAX_DESCRIPTION = 1000;
/** The longest key column the WFE stores, in characters. */
const MAX_KEY_COLUMN = 100;
// Set per stamp in next.config.ts: empty where API sources take pieces only
// over the Helix MCP (prod, local mode).
const OVER_HTTP = !!process.env.NEXT_PUBLIC_HELIX_EVENTS_URL;

export function EventSourceForm({
  connector,
  onCreated,
  onDone,
  clay: clayKind = false,
}: {
  // Editing this source rather than making one.
  connector?: Connector;
  // A new Clay source (kind clay) rather than an API source.
  clay?: boolean;
  onCreated?: (connector: Connector) => void;
  onDone: (connector: Connector, message: string) => void | Promise<void>;
}) {
  const { id } = useWorkspace(),
    qc = useQueryClient(),
    clay = connector ? connector.kind === "clay" : clayKind,
    noun = clay ? "Clay source" : "API source",
    stored = connector ? eventsConfig(connector) : {};
  const [name, setName] = useState(connector?.name || ""),
    [description, setDescription] = useState(stored.description || ""),
    [keyColumn, setKeyColumn] = useState(stored.keyColumn || ""),
    [textField, setTextField] = useState(""),
    [pending, setPending] = useState(false),
    [error, setError] = useState<Error | null>(null),
    // The source this form made, whose send panel shows in its place.
    [made, setMade] = useState<Connector>();
  const described = description.trim() !== (stored.description || ""),
    keyed = clay && keyColumn.trim() !== (stored.keyColumn || ""),
    changed =
      !connector || name.trim() !== connector.name || described || keyed;
  const submit = async () => {
    setPending(true);
    setError(null);
    try {
      if (connector) {
        const renamed = name.trim() !== connector.name,
          settings = {
            ...(described ? { description: description.trim() } : {}),
            ...(keyed ? { keyColumn: keyColumn.trim() } : {}),
          };
        const saved = await updateConnector(id, connector.id, {
          ...(renamed ? { name: name.trim() } : {}),
          ...(described || keyed
            ? { config: clay ? { clay: settings } : { events: settings } }
            : {}),
        });
        await onDone(saved.connector, `${noun} saved`);
        return;
      }
      const config = clay
        ? {
            clay: {
              description: description.trim(),
              ...(keyColumn.trim() ? { keyColumn: keyColumn.trim() } : {}),
              ...(textField.trim() ? { textField: textField.trim() } : {}),
            },
          }
        : { events: { description: description.trim() } };
      const created = await createConnector(id, { name: name.trim(), config });
      trackEvent("connector_created", { kind: clay ? "clay" : "events" });
      onCreated?.(created.connector);
      await qc.invalidateQueries({ queryKey: [id, "connectors"] });
      setMade(created.connector);
    } catch (e) {
      setError(e as Error);
    } finally {
      setPending(false);
    }
  };
  if (made)
    return (
      <div className="connect-data dc-event-made">
        <p role="status">
          {clay ? (
            <>
              <strong>{made.name}</strong> is ready. Make a send token, then add
              an HTTP API column to your Clay table as below.
            </>
          ) : (
            <>
              <strong>{made.name}</strong> is ready. Make a send token for an
              app or agent that sends on its own, or copy the prompt for the
              agent you work with. Pieces sync about a minute after they arrive.
            </>
          )}
        </p>
        <EventSourceSend source={made} />
        <button
          className="button primary"
          onClick={() => void onDone(made, `${noun} created`)}
        >
          Done
        </button>
      </div>
    );
  return (
    <div className="connect-data">
      <form
        className="form-grid"
        onSubmit={(e) => {
          e.preventDefault();
          if (!pending && changed && name.trim()) void submit();
        }}
      >
        {!connector && (
          <p className="span2">
            {clay
              ? "A Clay table sends it each row as a piece of data, through an HTTP API column: a JSON object keyed by a column such as the domain. Foundry keeps every piece, merges them by id into one table, and learns its fields from what arrives."
              : OVER_HTTP
                ? "Your apps and agents send it pieces of data over HTTP or the Helix MCP: JSON objects, each with an id. Foundry keeps every piece, merges them by id into one table, and learns its fields from what arrives."
                : "Your agents send it pieces of data over the Helix MCP: JSON objects, each with an id. Foundry keeps every piece, merges them by id into one table, and learns its fields from what arrives."}
          </p>
        )}
        <label className="span2">
          Name
          <input
            required
            maxLength={120}
            placeholder={clay ? "e.g. Clay companies" : "e.g. Order lines"}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
        </label>
        <label className="span2">
          Description (optional)
          <textarea
            maxLength={MAX_DESCRIPTION}
            placeholder={
              clay
                ? "A company from our Clay table: its domain, size and Claygent summary."
                : "One line of a customer’s order: what was bought, how many and for how much."
            }
            value={description}
            onChange={(e) => setDescription(e.target.value)}
          />
          <small className="muted">
            What each piece is: Foundry’s agent reads this.
          </small>
        </label>
        {clay && (
          <label className={connector ? "span2" : undefined}>
            Key column (optional)
            <input
              maxLength={MAX_KEY_COLUMN}
              placeholder="e.g. Domain"
              value={keyColumn}
              onChange={(e) => setKeyColumn(e.target.value)}
            />
            <small className="muted">
              The Clay column that tells rows apart: each row’s id.
            </small>
          </label>
        )}
        {clay && !connector && (
          <label>
            Text field (optional)
            <input
              maxLength={64}
              placeholder="e.g. summary"
              value={textField}
              onChange={(e) => setTextField(e.target.value)}
            />
            <small className="muted">
              The field of each row’s data Foundry reads as a document.
            </small>
          </label>
        )}
        <button
          className="button primary"
          disabled={pending || !changed || !name.trim()}
        >
          {pending
            ? connector
              ? "Saving…"
              : "Creating…"
            : connector
              ? "Save changes"
              : `Create ${noun}`}
        </button>
      </form>
      {error &&
        (isProRequired(error) ? (
          <ProGate feature={clay ? "Clay sources" : "API sources"} />
        ) : (
          <p role="alert" className="error-box">
            {errorText(error)}
          </p>
        ))}
    </div>
  );
}
