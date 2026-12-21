import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Copy, Server } from "lucide-react";
import type { Connector } from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { Button } from "../../kit";
import { useWorkspace } from "../../ui";
import { Callout } from "../ontology/parts";
import { ProGate, isProRequired } from "../workspace/pro-gate";
import { External } from "./connection-guides";
import { createConnector, updateConnector } from "./data-api";
import { EventSourceTokens } from "./event-source-tokens";
import { gatewaySettings, sharepointConfig } from "./model";
import { errorText } from "../../api";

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
            {errorText(error)}
          </p>
        ))}
    </div>
  );
}

/**
 * "Set up your Helix Gateway": the steps from an installed gateway to its
 * first push, written out here (the gateway's own guide isn't public): the
 * permissions its sync needs beyond the gateway's, what its network must
 * reach, then what its config.json and secrets.env take
 * (gatewaySettings), each with Copy, then the connection's send tokens.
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
        text="The gateway runs on a server beside your farm and pushes to Foundry outbound over HTTPS; Foundry never connects to SharePoint."
      >
        <ol className="dc-gateway-steps" aria-label="Gateway setup steps">
          <li>
            Install the Helix Gateway on that server (Helix sends it with its
            setup guide: ask your Helix contact), run its <code>init</code> in
            the gateway’s folder, beside its <code>compose.yaml</code>, where it
            writes <code>config.json</code> and <code>secrets.env</code>, and
            check it with its <code>doctor</code> command.
          </li>
          <li>
            In the gateway’s Entra app registration (
            <External href="https://go.microsoft.com/fwlink/?linkid=2083908">
              App registrations
            </External>{" "}
            › the app › <strong>API permissions</strong>), add the Microsoft
            Graph application permissions <code>User.Read.All</code> and{" "}
            <code>GroupMember.Read.All</code> (
            <External href="https://learn.microsoft.com/en-us/graph/permissions-reference">
              Microsoft’s reference
            </External>
            ), and click <strong>Grant admin consent</strong>. The sync uses
            them to match SharePoint’s users to people and to expand AD groups.
          </li>
          <li>
            Give the gateway’s SharePoint service account read access to every
            site it syncs, with Enumerate Permissions, so it can read who may
            open each document: a Full Read user policy on the web application
            gives both (Central Administration › Manage web applications › the
            web application › <strong>User Policy</strong> ›{" "}
            <strong>Add Users</strong>;{" "}
            <External href="https://learn.microsoft.com/en-us/sharepoint/administration/manage-permission-policies-for-a-web-application">
              Microsoft’s guide
            </External>
            ). A SharePoint group whose membership only its members can see
            needs the account as a member or owner.
          </li>
          <li>
            Allow outbound HTTPS from the gateway to{" "}
            {settings.host ? (
              <code>{settings.host}</code>
            ) : (
              "Foundry’s ingest host"
            )}
            , <code>login.microsoftonline.com</code> (for Graph’s token) and{" "}
            <code>graph.microsoft.com</code>. In a national cloud, allow its
            hosts instead (
            <External href="https://learn.microsoft.com/en-us/graph/deployments">
              Microsoft’s list
            </External>
            ): <code>login.microsoftonline.us</code> and{" "}
            <code>graph.microsoft.us</code> (or{" "}
            <code>dod-graph.microsoft.us</code>) for US Government,{" "}
            <code>login.chinacloudapi.cn</code> and{" "}
            <code>microsoftgraph.chinacloudapi.cn</code> for 21Vianet.
          </li>
          <li>
            Create a send token below. Add the <code>foundry</code> key below
            (the ingest URL and this connection’s ID) to the{" "}
            <code>config.json</code> and the token to the{" "}
            <code>secrets.env</code> that <code>init</code> wrote, then restart
            the gateway.
          </li>
          <li>
            In the gateway’s dashboard, open Connections › Sync to Helix Foundry
            and choose Turn on sync. It pushes every 15 minutes, and at once
            from its own Sync now.
          </li>
        </ol>
        <p className="dc-gateway-note">
          Sync now on this page syncs what the gateway has already sent; it
          doesn’t make the gateway push.
        </p>
      </Callout>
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
