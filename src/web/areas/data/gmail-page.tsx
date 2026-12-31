import { useState } from "react";
import { Navigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Mail } from "lucide-react";
import { errorText } from "../../api";
import {
  Button,
  ConfirmDialog,
  EmptyState,
  KeyValue,
  Page,
  PageHeader,
  Panel,
  SkeletonText,
  formatDate,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import {
  disconnectGmail,
  forgetChats,
  gmailFailed,
  gmailFailure,
  gmailQuery,
  showsGmail,
  startGmail,
  type GmailView,
} from "./gmail-api";
import { tabStorage } from "./sign-ins";

// /data/gmail (hosted): the caller's own Gmail, which Founder reads live
// for them alone. Any member connects theirs, a grantee too, and nobody
// sees another's. What Founder reads, who can use it, what is kept and who
// writes the answer stand right over Connect Gmail, which leaves for
// Google's page and comes back through /gmail/connected. A sign-in kept
// while the workspace doesn't offer Gmail shows with Disconnect alone.

/** What connecting means, said before it, each a thing to agree to. */
const terms = (sends: boolean): readonly [what: string, how: string][] => [
  sends
    ? [
        "It can’t send by itself",
        "Founder reads your email when you ask, and can draft one. Only you can send it, by pressing Send. Foundry then saves it in your Gmail drafts and sends it from there. It changes nothing else.",
      ]
    : [
        "It only reads",
        "Founder searches and reads your email when you ask about it. It can’t send, change or delete any.",
      ],
  [
    "Only you can use it",
    "Nobody else here can, not even the workspace’s owners.",
  ],
  [
    "Your email isn’t stored",
    `Foundry keeps Founder’s answers, how many emails it found and links that open them in Gmail. If Google asks you to approve a read${sends ? " or an email you send" : ""}, Foundry keeps its question, encrypted, until you answer, for a day at most.${
      sends
        ? " A draft is kept, encrypted, until you send it, or for up to 30 days after its last change. After you send it, Foundry keeps only who it went to, its subject and a link, for up to 30 days."
        : ""
    }`,
  ],
  [
    "An AI model reads it",
    "The emails Founder opens are sent to Helix’s AI provider to write your answer: Anthropic (Claude), or OpenAI when you pick one of its models.",
  ],
  [
    "Those chats are deleted",
    "A chat that reads your email is deleted 30 days later.",
  ],
];

export function GmailPage() {
  const { id, grantee } = useWorkspace(),
    gmail = useQuery(gmailQuery(id)),
    view = gmail.data;
  if (view && !showsGmail(view))
    return <Navigate to={grantee ? "/ask" : paths.data()} replace />;
  return (
    <Page width="narrow">
      <PageHeader
        breadcrumbs={
          grantee
            ? undefined
            : [{ label: "Connectors", to: paths.data() }, { label: "Gmail" }]
        }
        icon={<Mail size={22} aria-hidden />}
        title="Gmail"
        subtitle="Ask Founder about your own email."
      />
      <div data-replay-block>
        {view ? (
          view.kind === "kept" ? (
            <Kept view={view} />
          ) : view.offer === "offered" ? (
            <Panel title="Connect your Gmail">
              <dl className="dc-gmail-terms">
                {terms(view.sendOffered).map(([what, how]) => (
                  <div key={what}>
                    <dt>{what}</dt>
                    <dd>{how}</dd>
                  </div>
                ))}
              </dl>
              <Connect label="Connect Gmail" />
            </Panel>
          ) : (
            <Panel title="Not available here">
              <p className="dc-gmail-note">{OWN_PROVIDER}</p>
            </Panel>
          )
        ) : gmail.isError ? (
          <EmptyState
            size="sm"
            title="Couldn’t read your Gmail sign-in"
            text={errorText(gmail.error)}
            action={<Button onClick={() => void gmail.refetch()}>Retry</Button>}
          />
        ) : (
          <SkeletonText lines={4} />
        )}
      </div>
    </Page>
  );
}

const OWN_PROVIDER =
  "Your workspace uses its own AI provider, which could keep your email. Founder reads Gmail only on Helix’s.";

/** Leaves for Google's page, or says why it can't. */
function Connect({ label, send }: { label: string; send?: boolean }) {
  const { id } = useWorkspace();
  const [starting, setStarting] = useState(false),
    [error, setError] = useState("");
  return (
    <div className="dc-gmail-connect">
      <Button
        variant="primary"
        pending={starting}
        onClick={async () => {
          setStarting(true);
          setError("");
          try {
            window.location.assign(
              await startGmail(id, tabStorage(), { send }),
            );
          } catch (e) {
            gmailFailed(gmailFailure(e));
            setError(errorText(e));
            setStarting(false);
          }
        }}
      >
        {label}
      </Button>
      {error && (
        <p role="alert" className="hf-form-error">
          {error}
        </p>
      )}
    </div>
  );
}

/** A sign-in kept: whose it is, whether Founder reads it now, and its end. */
function Kept({ view }: { view: Extract<GmailView, { kind: "kept" }> }) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient();
  const [confirm, setConfirm] = useState(false),
    [removing, setRemoving] = useState(false),
    [error, setError] = useState("");
  const paused = view.offer !== "offered",
    ended = !view.live && !paused;
  const disconnect = async () => {
    setRemoving(true);
    setError("");
    try {
      qc.setQueryData(gmailQuery(id).queryKey, await disconnectGmail(id));
      // The chats that read it went with it.
      forgetChats(qc, id);
      notify("Gmail disconnected");
    } catch (e) {
      setError(errorText(e));
      setRemoving(false);
    }
  };
  return (
    <Panel
      title={
        paused ? "Paused" : ended ? "Google ended this sign-in" : "Connected"
      }
      subtitle={
        view.offer === "own_ai_provider"
          ? OWN_PROVIDER
          : paused
            ? "Gmail is off for this workspace. Your sign-in stays until you disconnect it."
            : ended
              ? "Sign in again to go on asking about your email."
              : "Ask Founder about your email in a new chat. Only you can."
      }
      actions={
        <Button size="sm" variant="danger" onClick={() => setConfirm(true)}>
          Disconnect
        </Button>
      }
    >
      <KeyValue
        items={[
          { label: "Google account", value: view.address },
          {
            label: "Connected on",
            value: view.connectedAt && formatDate(view.connectedAt, false),
          },
        ]}
      />
      {ended && (
        <>
          <p className="dc-gmail-note">
            Signing in to another Google account deletes the chats that read
            this one.
          </p>
          {/* It asks for sending if they had allowed it. */}
          <Connect label="Sign in again" send={view.sends} />
        </>
      )}
      {confirm && (
        <ConfirmDialog
          title="Disconnect your Gmail?"
          description="Founder stops reading it, and Google is asked to end its access. Your chats that read email are deleted. Anything you told Google to always allow stays at Google for up to 90 days. Remove it in Google Workspace Studio."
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
