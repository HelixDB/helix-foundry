import { useState } from "react";
import { useLocation } from "react-router-dom";
import { MessageSquareText } from "lucide-react";
import { SELF_HOSTED } from "../../shared/deployment";
import { trackEvent } from "../analytics";
import {
  FEEDBACK_KINDS,
  MAX_FEEDBACK_BYTES,
  feedbackBytes,
  feedbackPage,
  firstLine,
  sendFeedback,
  sendable,
  type FeedbackKind,
} from "../feedback";
import { Button, Dialog, Segmented, formatNumber } from "../kit";
import { useWorkspace } from "../ui";
import { errorText } from "../api";

// The sidebar's Feedback button, at its foot on every page (onboarding
// too), a row as the sections' links are (its name hidden in the rail, its
// title the tooltip there): a dialog that takes what kind it is and what
// happened, with the page it was sent from (../feedback.ts says where it
// goes).

export function FeedbackButton({ rail }: { rail: boolean }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button
        type="button"
        className="hf-nav-link hf-feedback-button"
        title={rail ? "Send feedback" : undefined}
        aria-haspopup="dialog"
        onClick={() => setOpen(true)}
      >
        <MessageSquareText size={17} aria-hidden />
        <span className="hf-nav-text">Feedback</span>
      </button>
      {open && <FeedbackDialog onClose={() => setOpen(false)} />}
    </>
  );
}

/**
 * The way to do what a page asks with "Contact Helix": the feedback dialog,
 * which reaches the Helix team with the page it was sent from.
 */
export function ContactHelix({ size }: { size?: "sm" }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button
        size={size}
        icon={MessageSquareText}
        aria-haspopup="dialog"
        onClick={() => setOpen(true)}
      >
        Contact Helix
      </Button>
      {open && <FeedbackDialog onClose={() => setOpen(false)} />}
    </>
  );
}

function FeedbackDialog({ onClose }: { onClose: () => void }) {
  const { id, notify } = useWorkspace(),
    { pathname } = useLocation();
  const [kind, setKind] = useState<FeedbackKind>("bug"),
    [message, setMessage] = useState(""),
    [pending, setPending] = useState(false),
    [error, setError] = useState("");
  const chosen = FEEDBACK_KINDS.find((k) => k.kind === kind)!,
    bytes = feedbackBytes(message),
    over = bytes > MAX_FEEDBACK_BYTES;
  return (
    <Dialog
      title="Send feedback"
      description={
        SELF_HOSTED
          ? "This opens an issue on GitHub with what you write, for you to send."
          : "Tell the Helix team what’s broken, confusing or missing. We read every message."
      }
      size="sm"
      onClose={onClose}
    >
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          if (!sendable(message) || pending) return;
          setPending(true);
          setError("");
          try {
            const how = await sendFeedback(
              {
                category: chosen.category,
                message: message.trim(),
                workspaceId: id,
                page: feedbackPage(pathname),
              },
              `${chosen.label}: ${firstLine(message)}`,
            );
            trackEvent("feedback_sent", { kind });
            if (how === "sent")
              notify("Thanks. Your feedback is with the Helix team.");
            onClose();
          } catch (err) {
            setError(errorText(err));
          } finally {
            setPending(false);
          }
        }}
      >
        <Segmented
          label="Kind of feedback"
          value={kind}
          onChange={(v) => setKind(v as FeedbackKind)}
          options={FEEDBACK_KINDS.map((k) => ({
            value: k.kind,
            label: k.label,
          }))}
        />
        <label className="hf-field">
          <span>{chosen.prompt}</span>
          <textarea
            data-autofocus
            rows={6}
            value={message}
            aria-invalid={over || undefined}
            onChange={(e) => setMessage(e.target.value)}
          />
          {over && (
            <small className="hf-form-error">
              Too long: {formatNumber(bytes)} of{" "}
              {formatNumber(MAX_FEEDBACK_BYTES)} bytes.
            </small>
          )}
          {!SELF_HOSTED && !over && (
            <small>
              Sent with the page you’re on. Leave out passwords, keys and
              customer data.
            </small>
          )}
        </label>
        {error && (
          <p role="alert" className="hf-form-error">
            {error}
          </p>
        )}
        <div className="hf-form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button
            type="submit"
            variant="primary"
            pending={pending}
            disabled={!sendable(message)}
          >
            {SELF_HOSTED ? "Open a GitHub issue" : "Send feedback"}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
