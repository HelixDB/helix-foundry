import { Copy } from "lucide-react";
import type { ConnectorSync } from "../../../shared/wfe";
import { useWorkspace } from "../../ui";
import {
  Button,
  Dialog,
  KeyValue,
  RelativeTime,
  StatusBadge,
  formatDate,
  formatNumber,
  formatRelative,
} from "../../kit";
import { cancelledNote, syncBadge, syncDuration } from "./model";

// One sync of a connection, opened from its Recent syncs row: its status,
// when it was queued, started and finished, how long it ran, its attempts,
// when a running one last read rows, when a queued one runs next, the rows
// its tables held after it and, for one that failed, why, in full, to
// select or copy. A cancelled one says what it kept: nothing is rolled
// back, as after a failure, and one that never ran changed nothing.

export function SyncDetailDialog({
  sync: s,
  onClose,
}: {
  sync: ConnectorSync;
  onClose: () => void;
}) {
  const { notify } = useWorkspace(),
    badge = syncBadge(s),
    // A time to the second with its zone (it is pasted into support
    // threads), and how long ago or how far off where that says more than
    // its date.
    at = (iso?: string | null, future = false) =>
      iso ? (
        <>
          <time dateTime={iso}>
            {formatDate(iso, true, { zone: true, seconds: true })}
          </time>
          {formatRelative(iso, Date.now(), { future }) !==
            formatDate(iso, false) && (
            <RelativeTime value={iso} prefix=" · " future={future} />
          )}
        </>
      ) : (
        "—"
      ),
    // A queued sync's next attempt, while it is ahead.
    next =
      s.status === "CONNECTOR_SYNC_STATUS_QUEUED" &&
      s.nextAttemptAt &&
      Date.parse(s.nextAttemptAt) > Date.now()
        ? s.nextAttemptAt
        : null;
  return (
    <Dialog
      title="Sync details"
      description={<StatusBadge status={badge.status} label={badge.label} />}
      size="md"
      onClose={onClose}
      footer={<Button onClick={onClose}>Close</Button>}
    >
      {cancelledNote(s) && (
        <p className="dc-sync-detail-note">{cancelledNote(s)}.</p>
      )}
      <KeyValue
        items={[
          { label: "Queued", value: at(s.createdAt) },
          { label: "Started", value: at(s.startedAt) },
          { label: "Finished", value: at(s.finishedAt) },
          { label: "Duration", value: syncDuration(s) },
          { label: "Attempts", value: formatNumber(s.attempts || 0) },
          ...(s.status === "CONNECTOR_SYNC_STATUS_RUNNING"
            ? [
                {
                  label: "Last progress",
                  value: s.lastProgressAt
                    ? at(s.lastProgressAt)
                    : "No rows read yet",
                },
              ]
            : []),
          ...(next ? [{ label: "Next attempt", value: at(next, true) }] : []),
          // The rows its tables held once it ended, not the rows it
          // changed (as the connection's Recent syncs says).
          {
            label: "Total rows",
            value:
              s.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED"
                ? formatNumber(s.rowsSynced)
                : "—",
          },
        ]}
      />
      {s.error && (
        <div className="dc-sync-detail-error">
          <div className="dc-sync-detail-head">
            <strong id="dc-sync-error-label">
              {s.status === "CONNECTOR_SYNC_STATUS_FAILED"
                ? "Why it failed"
                : "Last attempt’s error"}
            </strong>
            <Button
              size="sm"
              variant="ghost"
              icon={Copy}
              onClick={() =>
                void navigator.clipboard.writeText(s.error!).then(
                  () => notify("Error copied"),
                  () => notify("Couldn’t copy the error.", true),
                )
              }
            >
              Copy
            </Button>
          </div>
          <pre aria-labelledby="dc-sync-error-label" tabIndex={0}>
            {s.error}
          </pre>
        </div>
      )}
    </Dialog>
  );
}
