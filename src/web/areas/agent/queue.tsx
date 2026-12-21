import { useEffect, useRef, useState, type RefObject } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { LoaderCircle, Pencil, X } from "lucide-react";
import type {
  AgentThreadResponse,
  AgentTurnResponse,
} from "../../../shared/wfe";
import { ApiError, errorText } from "../../api";
import { Button, IconButton, cx, useDelayedFlag } from "../../kit";
import { useWorkspace } from "../../ui";
import { MAX_MESSAGE, agentRefusal, type QueuedMessage } from "./model";
import { PromptInput } from "./prompt-input";
import { editQueuedMessage, removeQueuedMessage } from "./queries";

const STARTED = "That message already started";

/**
 * The messages waiting for Founder in a thread, oldest first, over its
 * composer: each held turn's text (two lines), its place, Edit (in place:
 * Enter saves, Shift+Enter a new line, Escape cancels) and Remove; a
 * message still on its way shows as sending, with neither. One that
 * started meanwhile leaves the queue for the conversation, said in a toast
 * when the person was changing it.
 */
export function MessageQueue({
  threadId,
  queue,
  composer,
}: {
  threadId: string;
  queue: readonly QueuedMessage[];
  // The composer's field, which takes the focus back from a row.
  composer: RefObject<HTMLTextAreaElement | null>;
}) {
  const { id: ws, notify } = useWorkspace(),
    qc = useQueryClient();
  const [editing, setEditing] = useState<string | null>(null);
  const key = [ws, "agent", "thread", threadId];
  const held = queue.some((m) => m.kind === "held" && m.turnId === editing);
  const list = useRef<HTMLUListElement>(null);
  const done = (focus = true) => {
    setEditing(null);
    if (focus) composer.current?.focus();
  };
  // The message being edited started (or went) before it was saved. The
  // focus comes back only from the queue: the person may be typing
  // elsewhere by now.
  useEffect(() => {
    if (!editing || held) return;
    done(!!list.current?.contains(document.activeElement));
    notify(STARTED);
  }, [editing, held]);
  // The turn as the WFE answered, in the thread read, before it is read again.
  const settle = (r?: AgentTurnResponse) => {
    if (r)
      qc.setQueryData<AgentThreadResponse>(key, (d) =>
        d
          ? {
              ...d,
              turns: d.turns?.map((t) => (t.id === r.turn.id ? r.turn : t)),
            }
          : d,
      );
    void qc.invalidateQueries({ queryKey: key });
  };
  if (!queue.length) return null;
  return (
    <ul ref={list} className="ag-queue" aria-label="Queued messages">
      {queue.map((m, i) =>
        m.kind === "held" && editing === m.turnId ? (
          <QueueEditor
            key={m.key}
            text={m.text}
            onCancel={() => done()}
            onSave={async (text) => {
              try {
                settle(await editQueuedMessage(ws, m.turnId, text));
                done();
              } catch (e) {
                if (agentRefusal(e) !== "FOUNDRY_AGENT_TURN_NOT_HELD") throw e;
                done();
                notify(STARTED);
                settle();
              }
            }}
          />
        ) : (
          <li
            key={m.key}
            className={cx("ag-queued", m.kind === "sending" && "is-sending")}
          >
            <p className="ag-queued-text">
              <span className="ag-queued-label">
                {m.kind === "sending" ? (
                  <>
                    <SendingMark />
                    Sending
                  </>
                ) : (
                  `Queued · ${i + 1}`
                )}
              </span>{" "}
              {m.text}
            </p>
            {m.kind === "held" && (
              <span className="ag-queued-acts">
                <IconButton
                  size="sm"
                  icon={Pencil}
                  label="Edit queued message"
                  onClick={() => setEditing(m.turnId)}
                />
                <IconButton
                  size="sm"
                  icon={X}
                  label="Remove queued message"
                  onClick={async () => {
                    composer.current?.focus();
                    try {
                      const r = await removeQueuedMessage(ws, m.turnId);
                      settle(r);
                    } catch (e) {
                      settle();
                      notify(
                        e instanceof ApiError && e.code === 9
                          ? STARTED
                          : errorText(e),
                        !(e instanceof ApiError && e.code === 9),
                      );
                    }
                  }}
                />
              </span>
            )}
          </li>
        ),
      )}
    </ul>
  );
}

/** A queued message's text in place, saved as it stands with Enter. */
function QueueEditor({
  text,
  onSave,
  onCancel,
}: {
  text: string;
  onSave: (text: string) => Promise<void>;
  onCancel: () => void;
}) {
  const [draft, setDraft] = useState(text),
    [saving, setSaving] = useState(false),
    [error, setError] = useState("");
  const input = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    const el = input.current;
    if (!el) return;
    el.focus();
    el.setSelectionRange(el.value.length, el.value.length);
  }, []);
  const length = [...draft.trim()].length,
    over = length - MAX_MESSAGE;
  const save = async () => {
    if (saving || !length || over > 0) return;
    setSaving(true);
    setError("");
    try {
      await onSave(draft.trim());
    } catch (e) {
      setError(errorText(e));
      setSaving(false);
    }
  };
  return (
    <li className="ag-queued is-editing">
      <PromptInput
        inputRef={input}
        className="ag-queued-input"
        aria-label="Queued message"
        minRows={1}
        maxRows={6}
        value={draft}
        disabled={saving}
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            onCancel();
          } else if (
            e.key === "Enter" &&
            !e.shiftKey &&
            !e.nativeEvent.isComposing
          ) {
            e.preventDefault();
            void save();
          }
        }}
      />
      <div className="ag-queued-foot">
        <span
          className={cx("ag-queued-hint", (over > 0 || error) && "is-error")}
          role={error ? "alert" : undefined}
        >
          {error ||
            (over > 0
              ? `${over} characters too long.`
              : "Enter to save, Esc to cancel")}
        </span>
        <Button size="sm" variant="ghost" onClick={onCancel}>
          Cancel
        </Button>
        <Button
          size="sm"
          variant="primary"
          disabled={saving || !length || over > 0}
          onClick={() => void save()}
        >
          Save
        </Button>
      </div>
    </li>
  );
}

// The word shows at once; its spinner holds its place for 300ms, so a send
// that lands at once never flashes one.
function SendingMark() {
  const shown = useDelayedFlag(true);
  return (
    <LoaderCircle
      size={11}
      className="hf-spin"
      aria-hidden
      style={shown ? undefined : { visibility: "hidden" }}
    />
  );
}
