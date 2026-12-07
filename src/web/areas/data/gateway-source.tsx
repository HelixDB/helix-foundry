import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Copy, ExternalLink, Server } from "lucide-react";
import type { Connector } from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { Button } from "../../kit";
import { useWorkspace } from "../../ui";
import { Callout } from "../ontology/parts";
import { ProGate, isProRequired } from "../workspace/pro-gate";
import { createConnector, updateConnector } from "./data-api";
import { EventSourceTokens } from "./event-source-tokens";
import { gatewaySettings, sharepointConfig } from "./model";

// A SharePoint Server connection (kind sharepoint_server): the customer's
// Helix Gateway, beside their farm, pushes its document libraries to
// Foundry with the connection's send tokens (plans/SHAREPOINT_SERVER_PUSH.md),
// so the form takes only a name and what its documents are, as an API
// source's does (event-source-form.tsx). Once made, its setup panel shows
// in the form's place; the connection's page shows the same panel. The
// site never pushes: the gateway does, through the foundry-events door, so
// a stamp without one (a local build) offers no such connection.

/** The longest description the WFE stores, in characters. */
const MAX_DESCRIPTION = 1000;
// The foundry-events door's origin, per stamp in next.config.ts; empty where
// there is none, and the kind is then not offered.
export const GATEWAY_URL = process.env.NEXT_PUBLIC_HELIX_EVENTS_URL || "";
/** Where the Helix Gateway's sync to Foundry is documented, in its repository. */
const GATEWAY_DOCS =
  "https://github.com/HelixDB/onprem-sharepoint-mcp/blob/main/docs/SETUP.md#6-optional-sync-to-helix-foundry";

export function GatewaySourceForm({
  connector,
  onCreated,
  onDone,
}: {
  // Editing this connection rather than making one.
  connector?: Connector;
  onCreated?: (connector: Connector) => void;
  onDone: (connector: Connector, message: string) => void | Promise<void>;
}) {
  const { id } = useWorkspace(),
    qc = useQueryClient();
  const was = connector ? sharepointConfig(connector).description || "" : "";
  const [name, setName] = useState(connector?.name || ""),
    [description, setDescription] = useState(was),
    [pending, setPending] = useState(false),
    [error, setError] = useState<Error | null>(null),
    // The connection this form made, whose setup shows in its place.
    [made, setMade] = useState<Connector>();
  const config = { sharepointServer: { description: description.trim() } };
  const changed =
    !connector || name.trim() !== connector.name || description.trim() !== was;
  const submit = async () => {
    setPending(true);
    setError(null);
    try {
      if (connector) {
        const saved = await updateConnector(id, connector.id, {
          ...(name.trim() !== connector.name ? { name: name.trim() } : {}),
          ...(description.trim() !== was ? { config } : {}),
        });
        await onDone(saved.connector, "Connection saved");
        return;
      }
      const created = await createConnector(id, { name: name.trim(), config });
      trackEvent("connector_created", { kind: "sharepoint_server" });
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
          <strong>{made.name}</strong> is ready. Make a send token, then give it
          to your Helix Gateway: its documents sync about a minute after they
          arrive.
        </p>
        <GatewaySetup source={made} />
        <button
          className="button primary"
          onClick={() => void onDone(made, "Connection created")}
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
            Your Helix Gateway, on a server beside SharePoint, reads the
            libraries you choose, converts each file to Markdown there, and
            pushes it to Foundry with who may read it. Foundry never connects to
            your farm. A connection keeps up to 1,000 documents.
          </p>
        )}
        <label className="span2">
          Name
          <input
            required
            maxLength={120}
            placeholder="e.g. Finance intranet"
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
        </label>
        <label className="span2">
          Description (optional)
          <textarea
            maxLength={MAX_DESCRIPTION}
            placeholder="Contracts, board papers and policies from the Finance site."
            value={description}
            onChange={(e) => setDescription(e.target.value)}
          />
          <small className="muted">
            What its documents are: Foundry’s agent reads this.
          </small>
        </label>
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
              : "Create connection"}
        </button>
      </form>
      {error &&
        (isProRequired(error) ? (
          <ProGate feature="SharePoint Server connections" />
        ) : (
          <p role="alert" className="error-box">
            {error.message}
          </p>
        ))}
    </div>
  );
}

/**
 * "Set up your Helix Gateway": what the gateway's config.json and
 * secrets.env take (gatewaySettings), each with Copy, a link to the
 * gateway's documentation, then the connection's send tokens.
 */
export function GatewaySetup({ source }: { source: Connector }) {
  const { notify } = useWorkspace(),
    settings = gatewaySettings(GATEWAY_URL, source.id);
  const copy = (text: string, what: string) =>
    navigator.clipboard
      .writeText(text)
      .then(() => notify(`Copied the gateway’s ${what}.`))
      .catch(() => notify(`Couldn’t copy the gateway’s ${what}.`, true));
  return (
    <section className="dc-event-send" aria-label="Set up your Helix Gateway">
      <Callout
        icon={Server}
        tone="muted"
        title="Set up your Helix Gateway"
        text={
          <>
            Add the <code>foundry</code> key to the gateway’s{" "}
            <code>config.json</code> and a send token to its{" "}
            <code>secrets.env</code>, restart it, then turn on Sync to Helix
            Foundry in its dashboard. It pushes outbound over HTTPS only.{" "}
            <a href={GATEWAY_DOCS} target="_blank" rel="noopener noreferrer">
              Gateway setup guide <ExternalLink size={12} aria-hidden />
            </a>
          </>
        }
      />
      <figure className="dc-policy" aria-label="Gateway config.json">
        <pre>{settings.config}</pre>
        <Button
          size="sm"
          variant="ghost"
          icon={Copy}
          aria-label="Copy the gateway’s config.json"
          onClick={() => void copy(settings.config, "config.json")}
        >
          Copy
        </Button>
      </figure>
      <figure className="dc-policy" aria-label="Gateway secrets.env">
        <pre>{settings.secrets}</pre>
        <Button
          size="sm"
          variant="ghost"
          icon={Copy}
          aria-label="Copy the gateway’s secrets.env"
          onClick={() => void copy(settings.secrets, "secrets.env")}
        >
          Copy
        </Button>
      </figure>
      <EventSourceTokens source={source} gateway />
    </section>
  );
}
