import { useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { Connector } from "../../../shared/wfe";
import { ApiError, errorText } from "../../api";
import { CopyButton, Dialog, Segmented, Select, SkeletonText } from "../../kit";
import { useWorkspace } from "../../ui";
import { ClayGuide } from "./clay-guide";
import { connectorQuery, eventBatchesQuery } from "./data-api";
import {
  eventSourcePrompt,
  eventSourceSendUrl,
  eventSourceSetupPrompt,
} from "./event-source-prompt";
import {
  guessId,
  idChoices,
  sendSnippet,
  type SendLanguage,
  type Shape,
} from "./event-source-shape";
import { EventSourceTokens } from "./event-source-tokens";
import {
  eventSourceState,
  eventSourceWaiting,
  eventsConfig,
  eventsTable,
  isEventSource,
} from "./model";

// How records reach an event source: its API keys, then, for an API source,
// the code that sends them (SendCode) and, for a Clay source, the steps that
// make a Clay table's HTTP API column send its rows. The same panel shows
// wherever a source is set up: its setup's second step
// (event-source-setup.tsx), its page, the Ontology area's source picker and
// its ?token=new dialog. The site never sends records: apps and agents do,
// over HTTP or through the Helix MCP.

// Set per stamp in next.config.ts.
const MCP_URL =
  process.env.NEXT_PUBLIC_HELIX_MCP_URL || "https://mcp.helix-db.com/mcp";
// Empty on a stamp without the HTTP endpoint: records come over the MCP.
const EVENTS_URL = process.env.NEXT_PUBLIC_HELIX_EVENTS_URL || "";

/**
 * The send panel of a live event source: its API keys, then an API source's
 * code or a Clay source's steps with its body template, which need the HTTP
 * endpoint (a stamp without it offers no Clay). `focusCreate` focuses
 * "Create an API key" when a dialog opens on it.
 */
export function EventSourceSend({
  source,
  focusCreate = false,
}: {
  source: Connector;
  focusCreate?: boolean;
}) {
  const { keyColumn, textField } = eventsConfig(source);
  return (
    <div className="dc-event-send">
      <EventSourceTokens source={source} focusCreate={focusCreate} />
      {source.kind !== "clay" ? (
        <SendCode source={source} />
      ) : EVENTS_URL ? (
        <ClayGuide
          sourceId={source.id}
          eventsUrl={EVENTS_URL}
          keyColumn={keyColumn}
          textField={textField}
        />
      ) : (
        <p className="muted small">
          This Foundry takes no records over HTTP, so Clay can’t send here.
        </p>
      )}
    </div>
  );
}

/** A new source's or a live one's id, name and description, for a prompt. */
const promptSource = (c: Connector) => ({
  id: c.id,
  name: c.name || "API source",
  description: eventsConfig(c).description,
});

/**
 * Copies the prompt that has a coding agent set the source up from end to
 * end, making it when there is none yet (eventSourceSetupPrompt). Nothing on
 * a stamp without the HTTP endpoint, whose senders use the MCP.
 */
export function CopySetupPrompt({
  source,
  primary = false,
}: {
  source?: Connector;
  primary?: boolean;
}) {
  const { id, name } = useWorkspace();
  if (!EVENTS_URL) return null;
  return (
    <CopyButton
      size="sm"
      variant={primary ? "primary" : "secondary"}
      what="the prompt"
      text={() =>
        eventSourceSetupPrompt({
          origin: window.location.origin,
          mcpUrl: MCP_URL,
          eventsUrl: EVENTS_URL,
          workspace: { id, name },
          ...(source ? { source: promptSource(source) } : {}),
        })
      }
    >
      Copy prompt
    </CopyButton>
  );
}

type Way = SendLanguage | "agent";
const WAYS: readonly { value: Way; label: string }[] = [
  { value: "curl", label: "cURL" },
  { value: "node", label: "Node" },
  { value: "python", label: "Python" },
  { value: "agent", label: "Coding agent" },
];

/**
 * The code that sends records to an API source, in cURL, Node or Python, or
 * the prompt that has a coding agent write it. Before the source is made
 * (`source` left out) it is a preview, whose URL has no id and which can't
 * be copied. `shape` and `idField` are what its owner just described, with
 * the unique id they chose; without them the code goes by the fields the
 * source holds, and asks which is the id. The code names HELIX_EVENT_TOKEN
 * and never holds a key.
 */
export function SendCode({
  source,
  shape,
  idField,
}: {
  source?: Connector;
  shape?: Shape;
  idField?: string;
}) {
  const { id, name } = useWorkspace(),
    [way, setWay] = useState<Way>(EVENTS_URL ? "curl" : "agent"),
    [picked, setPicked] = useState<string>();
  // A source seen again: its fields say nothing of the id beside them, so
  // it is chosen here, starting at one named as an id.
  const fields = (source && eventsConfig(source).fields) || [],
    held: Shape = {
      fields: fields.map((f) => ({
        name: f.name,
        type: (f.type || "null") as Shape["fields"][number]["type"],
      })),
    },
    guess = guessId(held),
    choices = ["id", ...idChoices(held)],
    unique =
      idField ?? picked ?? (guess && /id$|key$/i.test(guess) ? guess : "id");
  const snippet =
    way !== "agent" &&
    sendSnippet(way, {
      url: source
        ? eventSourceSendUrl({ eventsUrl: EVENTS_URL, sourceId: source.id })
        : `${EVENTS_URL}/v1/sources/<source id>/pieces`,
      shape: shape ?? (fields.length ? held : undefined),
      idField: unique,
    });
  return (
    <div className="dc-send">
      <div className="dc-send-bar">
        {EVENTS_URL && (
          <Segmented
            label="Send with"
            value={way}
            onChange={(v) => setWay(v as Way)}
            options={[...WAYS]}
          />
        )}
        {source && idField === undefined && way !== "agent" && (
          <div className="dc-send-id">
            <span aria-hidden>Unique id</span>
            <Select
              label="Unique id"
              value={choices.includes(unique) ? unique : "id"}
              onChange={setPicked}
              options={choices.map((c) => ({ value: c, label: c }))}
              align="end"
            />
          </div>
        )}
      </div>
      {snippet ? (
        <>
          <figure className="dc-policy" aria-label="Code">
            <pre tabIndex={0}>{snippet}</pre>
            {source && (
              <CopyButton
                size="sm"
                variant="ghost"
                text={snippet}
                what="the code"
                aria-label="Copy code"
              >
                Copy
              </CopyButton>
            )}
          </figure>
          {way === "curl" && !shape?.example && (
            <p className="muted small">
              Fill in a real record first: a field keeps the type of its first
              send.
            </p>
          )}
        </>
      ) : (
        <ul className="dc-send-prompts">
          {EVENTS_URL && (
            <li>
              <span>
                <strong>Write the code that sends</strong>
                <small>
                  It finds your records, sends them and adds them to an
                  ontology.
                </small>
              </span>
              {source && <CopySetupPrompt source={source} />}
            </li>
          )}
          <li>
            <span>
              <strong>Send as an agent, over the Helix MCP</strong>
              <small>
                For an agent whose own output is the data, such as notes or
                replies.
              </small>
            </span>
            {source && (
              <CopyButton
                size="sm"
                what="the prompt"
                aria-label="Copy prompt for sending over the MCP"
                text={() =>
                  eventSourcePrompt({
                    origin: window.location.origin,
                    mcpUrl: MCP_URL,
                    eventsUrl: EVENTS_URL,
                    workspace: { id, name },
                    source: promptSource(source),
                  })
                }
              >
                Copy prompt
              </CopyButton>
            )}
          </li>
        </ul>
      )}
    </div>
  );
}

/**
 * The send panel in the kit's dialog, for a source named by id alone (a
 * ?token=new link), with "Create an API key" focused. An id that is not a
 * live API source of the workspace says it is gone.
 */
export function EventSourceSendDialog({
  connectorId,
  onClose,
}: {
  connectorId: string;
  onClose: () => void;
}) {
  const { id } = useWorkspace();
  const connector = useQuery(connectorQuery(id, connectorId)),
    c = connector.data?.connector,
    gone =
      (c && !isEventSource(c.kind)) ||
      (connector.error instanceof ApiError && connector.error.status === 404);
  return (
    <Dialog
      title={
        c && !gone
          ? `Send records to ${c.name || (c.kind === "clay" ? "Clay source" : "API source")}`
          : "Send records"
      }
      size="lg"
      onClose={onClose}
    >
      {gone ? (
        <p role="alert">This API source is gone.</p>
      ) : c ? (
        <EventSourceSend source={c} focusCreate />
      ) : connector.error ? (
        <p role="alert" className="error-box">
          {errorText(connector.error)}
        </p>
      ) : (
        <SkeletonText lines={3} />
      )}
    </Dialog>
  );
}

/**
 * An API source's newest `limit` sends, polled while it waits for its
 * records (eventSourceWaiting), with its state (eventSourceState) once they
 * are read. The source and its sends are read apart, and a sync can start
 * and end between two reads of either, so each one's change says the other
 * is stale: when a sync takes the last pending pieces, the connectors are
 * read again (its table's rows and time follow), and when its table's
 * snapshot changes, its sends are (they say what is synced). Its page and
 * the Ontology area's source picker show sources through it; they also
 * poll their connectors while `waiting`.
 */
export function useEventSends(source: Connector, limit = 20) {
  const { id } = useWorkspace(),
    qc = useQueryClient();
  const sends = useQuery(eventBatchesQuery(id, source, limit)),
    pending = Number(sends.data?.pendingPieces || 0),
    syncedAt = eventsTable(source)?.syncedAt || "",
    seen = useRef({ pending, syncedAt });
  useEffect(() => {
    const before = seen.current;
    seen.current = { pending, syncedAt };
    if (before.pending > 0 && pending === 0)
      for (const key of [
        [id, "connectors"],
        [id, "connectors", source.id],
      ])
        void qc.invalidateQueries({ queryKey: key, exact: true });
    if (before.syncedAt !== syncedAt) void sends.refetch();
  }, [pending, syncedAt]);
  return {
    sends,
    state: sends.data && eventSourceState(source, sends.data),
    waiting: eventSourceWaiting(source, sends.data),
  };
}
