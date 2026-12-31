import type { ReactNode } from "react";
import type { ConnectorSync } from "../../../shared/wfe";
import {
  CopyButton,
  Button,
  Dialog,
  KeyValue,
  NoValue,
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
// select or copy (for one that succeeded, the periods its source gave
// nothing about). A cancelled one says what it kept: nothing is rolled
// back, as after a failure, and one that never ran changed nothing.

export function SyncDetailDialog({
  sync: s,
  onClose,
}: {
  sync: ConnectorSync;
  onClose: () => void;
}) {
  const badge = syncBadge(s),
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
            // Muted, under the time, so the line never breaks at a
            // dangling "·" on a phone.
            <small>
              <RelativeTime value={iso} future={future} />
            </small>
          )}
        </>
      ) : (
        <NoValue />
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
      initialFocus="heading"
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
          ...runningFacts(s, at),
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
                : s.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED"
                  ? "Periods not read"
                  : "Last attempt’s error"}
            </strong>
            <CopyButton
              size="sm"
              variant="ghost"
              text={s.error}
              what={
                s.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED"
                  ? "the periods not read"
                  : "the error"
              }
            >
              Copy
            </CopyButton>
          </div>
          <pre aria-labelledby="dc-sync-error-label" tabIndex={0}>
            {s.error}
          </pre>
        </div>
      )}
    </Dialog>
  );
}

/** What a running sync's attempt says of how far it is; none once it ends. */
function runningFacts(s: ConnectorSync, at: (iso: string) => ReactNode) {
  if (s.status !== "CONNECTOR_SYNC_STATUS_RUNNING") return [];
  return [
    s.tablesTotal && {
      label: "Tables done",
      value: `${s.tablesDone || 0} of ${s.tablesTotal}`,
    },
    s.currentTable && { label: "Reading", value: s.currentTable },
    { label: "Rows read", value: formatNumber(s.rowsRead || 0) },
    s.waitingOnReport && {
      label: "Waiting",
      value: "For the vendor's report",
    },
    {
      label: "Last progress",
      value: s.lastProgressAt ? at(s.lastProgressAt) : "No rows read yet",
    },
  ].filter((fact) => !!fact);
}
