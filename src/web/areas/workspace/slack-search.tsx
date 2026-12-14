import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { sentence } from "../../api";
import { tabStorage } from "../data/sign-ins";
import {
  Button,
  ConfirmDialog,
  KeyValue,
  Panel,
  StatusBadge,
  formatDate,
} from "../../kit";
import { useWorkspace } from "../../ui";
import {
  CONVERSATION_WORDS,
  connectFailed,
  connectFailure,
  disconnectSlackSearch,
  slackSearchQuery,
  startSlackSearch,
} from "./slack-api";

// Founder in Slack's "Search your Slack" (hosted, where Helix offers it):
// each person signs in to the workspace's Slack app with user scopes only,
// and Founder then searches Slack live as them, in their own threads (here,
// and in Slack only in a direct message with the app, never a channel),
// keeping no message text. Connect leaves for Slack's page and comes back
// through /slack/connected; Disconnect revokes and deletes the sign-in,
// keeping their link. Hidden while Helix doesn't offer it and they have
// no sign-in; a sign-in kept after Helix stopped offering it shows with
// Disconnect only.

const PURPOSE =
  "Founder searches your Slack live, as you, when a question needs it: only in your own threads here and in your direct messages with it in Slack, never in a channel.";
const KEEPS =
  "Foundry keeps no message text from Slack: only how many messages a search found, where, and their links.";

/** The caller's Slack sign-in for Founder's search, with Connect or Disconnect. */
export function SlackSearchPanel() {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient();
  const view = useQuery(slackSearchQuery(id)).data;
  const [starting, setStarting] = useState(false),
    [confirm, setConfirm] = useState(false),
    [removing, setRemoving] = useState(false),
    [error, setError] = useState("");
  if (!view || view.kind === "unavailable") return null;
  const connect = async () => {
    setStarting(true);
    setError("");
    try {
      window.location.assign(await startSlackSearch(id, tabStorage()));
    } catch (e) {
      connectFailed(connectFailure(e));
      setError(sentence((e as Error).message));
      setStarting(false);
    }
  };
  const disconnect = async () => {
    setRemoving(true);
    setError("");
    try {
      qc.setQueryData(
        slackSearchQuery(id).queryKey,
        await disconnectSlackSearch(id),
      );
      setConfirm(false);
      notify("Founder no longer searches your Slack");
    } catch (e) {
      setError(sentence((e as Error).message));
    } finally {
      setRemoving(false);
    }
  };
  const connected = view.kind === "connected" ? view : null;
  return (
    <Panel
      title="Search your Slack"
      subtitle={PURPOSE}
      actions={
        <>
          {(!connected ||
            (connected.available &&
              connected.conversations.length <
                Object.keys(CONVERSATION_WORDS).length)) && (
            <Button
              size="sm"
              variant="primary"
              pending={starting}
              onClick={() => void connect()}
            >
              {connected ? "Connect again" : "Connect your Slack"}
            </Button>
          )}
          {connected && (
            <Button size="sm" variant="danger" onClick={() => setConfirm(true)}>
              Disconnect
            </Button>
          )}
        </>
      }
    >
      {connected && (
        <div data-replay-block>
          <KeyValue
            columns={2}
            items={[
              {
                label: "Slack account",
                value: (
                  <>
                    {connected.slackName || (
                      <span className="hf-mono">{connected.slackUserId}</span>
                    )}{" "}
                    {connected.available ? (
                      <StatusBadge
                        status="healthy"
                        label="Connected"
                        size="sm"
                      />
                    ) : (
                      <StatusBadge status="stale" label="Paused" size="sm" />
                    )}
                  </>
                ),
              },
              {
                label: "Connected",
                value:
                  connected.connectedAt &&
                  formatDate(connected.connectedAt, false),
              },
              // Paused, the WFE names no kinds: the note below says why.
              ...(connected.available
                ? [
                    {
                      label: "Founder searches",
                      value: connected.conversations.length
                        ? connected.conversations
                            .map((c) => CONVERSATION_WORDS[c])
                            .join(", ")
                        : "Nothing: connect again and allow it",
                    },
                  ]
                : []),
            ]}
          />
        </div>
      )}
      <div className="wk-pad">
        <p className="wk-note">{KEEPS}</p>
        {!connected && (
          <p className="wk-note">
            Slack asks you to allow it to search what you can read, then brings
            you back here.
          </p>
        )}
        {connected && !connected.available && (
          <p className="wk-note">
            Founder doesn’t search Slack here now. Your sign-in stays until you
            disconnect it.
          </p>
        )}
        {connected?.available &&
          connected.conversations.length > 0 &&
          connected.conversations.length <
            Object.keys(CONVERSATION_WORDS).length && (
            <p className="wk-note">
              You let Founder search some kinds of conversation. Connect again
              to change that.
            </p>
          )}
        {error && !confirm && (
          <p role="alert" className="hf-form-error">
            {error}
          </p>
        )}
      </div>
      {confirm && (
        <ConfirmDialog
          title="Disconnect your Slack?"
          description="Founder stops searching your Slack, and Slack is asked to revoke its access. Your Slack account stays linked."
          confirmLabel="Disconnect"
          tone="danger"
          pending={removing}
          onConfirm={() => void disconnect()}
          onCancel={() => {
            setConfirm(false);
            setError("");
          }}
        >
          {error && (
            <p role="alert" className="hf-form-error">
              {error}
            </p>
          )}
        </ConfirmDialog>
      )}
    </Panel>
  );
}
