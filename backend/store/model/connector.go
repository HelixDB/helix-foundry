package model

import (
	"encoding/json"
	"time"
)

// Connector is a customer data source Helix Foundry reads from. Config holds
// only non-secret settings; credentials are sealed in SecretCiphertext under
// SecretKeyID and never leave the backend.
type Connector struct {
	ID               string
	WorkspaceID      string
	Kind             string
	Name             string
	Config           json.RawMessage
	SecretCiphertext []byte
	SecretKeyID      string
	// SecretHint identifies the credential to a person without revealing it, e.g. sk_live…4f2a.
	SecretHint      string
	CreatedByUserID *string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	// SyncEverySeconds is the owner's interval: nil is the plan's, 0 manual only.
	SyncEverySeconds *int
	// NextSyncAt is when the scheduler queues the next sync; nil when none is scheduled.
	NextSyncAt *time.Time
	// SchedulePaused is why automatic syncs stopped; nil while they run.
	SchedulePaused *string
	// ChangeCursor is where the next change read starts, in the kind's own JSON.
	ChangeCursor json.RawMessage
	// Account is the provider account a connector connected by signing in
	// reads with, in place of a key: its sealed secret is empty. Nil for a
	// connector that holds a key.
	Account *ConnectorAccount
	// Pushed is a connector its source schedules (an event source, a Slack
	// connector read through Helix's app): it syncs when something arrives,
	// never on an interval. An event source always is.
	Pushed bool
	// ExcludedTables are the tables it leaves out, sorted and distinct: no
	// sync reads or stores them, and each drops what one held. Nil is none.
	ExcludedTables []string
}

// ConnectorAccount is the provider account a signed-in connector reads
// with, which its host's broker (hosted: WorkOS Pipes) keeps: the connector
// asks the broker for a token each time it reads.
type ConnectorAccount struct {
	// ID is the broker's id for the account.
	ID string
	// UserID is the member it acts as: the one the broker says made it.
	UserID string
	// Label is who the provider says signed in: a GitHub login; a Linear
	// user and workspace. For people only: labels repeat.
	Label string
	// Identity is who signed in as the provider knows them, stably (a
	// GitHub user's number): it tells whether signing in again changed who
	// the connector reads as. Empty is unknown.
	Identity string
	// Generation counts the connector's sign-ins. A sync breaks the account
	// only while it holds the generation it asked with, so a late failure
	// never breaks one signed in again since.
	Generation int
	// Broken is why it needs signing in again, one of ConnectorAccountReasons;
	// nil while connected. Nothing syncs it until someone signs it in again.
	Broken   *string
	BrokenAt *time.Time
	// CheckedAt is when the broker last vended a token for it, or, after a
	// weekly check that got none, a time moved on so the next check comes
	// later (DeferConnectorAccountCheck).
	CheckedAt *time.Time
	// ConnectedAt is when it was last signed in.
	ConnectedAt *time.Time
}

// ConnectorAccountReasons are why an account needs signing in again: the
// member it acts as left the workspace, the provider rejected or revoked
// its access, its access lapsed and couldn't be renewed, or the broker no
// longer has it (ports.Account*).
var ConnectorAccountReasons = []string{"member_left", "access_revoked", "expired", "account_missing"}

// ConnectorUpdate changes a connector. A nil Config leaves config and
// credentials alone; a non-nil one replaces both, since they are tested together.
type ConnectorUpdate struct {
	Name             *string
	Config           json.RawMessage
	SecretCiphertext []byte
	SecretKeyID      string
	SecretHint       string
	// Schedule, when set, replaces the owner's interval, clears a pause and
	// sets the next sync.
	Schedule *ConnectorScheduleUpdate
	// ExcludedTables, when set, replaces the tables it leaves out (empty:
	// none); nil keeps them.
	ExcludedTables *[]string
	// AddsTablesTo, when set, is the selection Config and ExcludedTables
	// only add tables to: the change cursor stays while it is still the
	// stored one. Any other new Config drops the cursor.
	AddsTablesTo *ConnectorSelection
}

// ConnectorSelection is what a connector syncs: its settings, and the
// tables it leaves out.
type ConnectorSelection struct {
	Config         json.RawMessage
	ExcludedTables []string
}

// ConnectorScheduleUpdate is an owner's schedule choice. A nil
// SyncEverySeconds returns to the plan's interval; NextSyncAt nil schedules nothing.
type ConnectorScheduleUpdate struct {
	SyncEverySeconds *int
	NextSyncAt       *time.Time
}

// ConnectorSyncOrigin is what queued a sync.
type ConnectorSyncOrigin string

const (
	ConnectorSyncManual   ConnectorSyncOrigin = "manual"
	ConnectorSyncSchedule ConnectorSyncOrigin = "schedule"
	ConnectorSyncSettings ConnectorSyncOrigin = "settings"
	// ConnectorSyncEvents is every sync of an event source, whatever queued
	// it: a workspace runs one such sync at a time, beside its other syncs.
	ConnectorSyncEvents ConnectorSyncOrigin = "events"
	// ConnectorSyncPushed is the scheduler's sync of a pushed connector
	// that isn't an event source (a Slack connector read through Helix's
	// app): what arrived made it due.
	ConnectorSyncPushed ConnectorSyncOrigin = "pushed"
)

// ConnectorSyncMode is how much a sync may read: changes reads only what
// changed where a table allows it; full reads every table in full.
type ConnectorSyncMode string

const (
	ConnectorSyncChanges ConnectorSyncMode = "changes"
	ConnectorSyncFull    ConnectorSyncMode = "full"
)

// ConnectorSyncStatus is where a sync is in its run.
type ConnectorSyncStatus string

const (
	ConnectorSyncQueued    ConnectorSyncStatus = "queued"
	ConnectorSyncRunning   ConnectorSyncStatus = "running"
	ConnectorSyncSucceeded ConnectorSyncStatus = "succeeded"
	ConnectorSyncFailed    ConnectorSyncStatus = "failed"
	// ConnectorSyncCancelled is a sync someone stopped (CancelConnectorSync).
	ConnectorSyncCancelled ConnectorSyncStatus = "cancelled"
)

// ConnectorSync is one run copying a connector's tables to S3, and the
// leased job the sync worker claims. A connector has at most one live sync.
type ConnectorSync struct {
	ID          string
	ConnectorID string
	WorkspaceID string
	Status      ConnectorSyncStatus
	LeaseOwner  *string
	LeaseUntil  *time.Time
	Attempts    int
	// Reclaimed is set by a claim of a sync an earlier attempt began, also
	// one its stopping worker gave back, which Attempts doesn't count. It
	// isn't stored.
	Reclaimed         bool
	NextAttemptAt     time.Time
	Error             *string
	RowsSynced        *int64
	RequestedByUserID *string
	CreatedAt         time.Time
	StartedAt         *time.Time
	// WindowStart and WindowEnd are the days a windowed sync reads, both
	// empty for any other.
	WindowStart, WindowEnd string
	FinishedAt             *time.Time
	// LastProgressAt is when its latest attempt last read rows from the
	// source (MarkConnectorSyncProgress): nil until it reads one, and while
	// it is queued.
	LastProgressAt *time.Time
	// State is how far its latest attempt got; it says something only while
	// the sync runs.
	State  ConnectorSyncState
	Origin ConnectorSyncOrigin
	Mode   ConnectorSyncMode
}

// ConnectorSyncOutcome ends a sync's attempt. A non-nil RetryAt requeues it;
// otherwise Status must be succeeded or failed and the sync stops being live.
type ConnectorSyncOutcome struct {
	Status     ConnectorSyncStatus
	Error      string
	RowsSynced *int64
	RetryAt    *time.Time
	// Schedule, on a terminal outcome, is what the connector's schedule becomes.
	Schedule *ConnectorScheduleOutcome
	// Mode, on a terminal outcome, is how the sync read; empty keeps the mode it was queued with.
	Mode ConnectorSyncMode
	// Settled, on a terminal outcome, are the tables the sync published that
	// owe no reconcile any more: they count as read in full when it wrote them.
	Settled []string
}

// ConnectorScheduleOutcome is the connector's schedule after a sync: the next
// sync, or none with Paused saying why.
type ConnectorScheduleOutcome struct {
	NextSyncAt *time.Time
	Paused     string
	// Every is the connector's sync_every_seconds the outcome was worked out
	// from; a schedule the owner changed during the sync stays as they set it.
	Every *int
	// Generation is the account generation the sync read with (0 for a
	// connector with a key); nil when it never read the connector. A
	// connector signed in again since is no longer this outcome's: its pause
	// stays as it is, and it syncs now, with its new account.
	Generation *int
	// Pushed, for a pushed kind's connector (an event source), is its next
	// sync in place of NextSyncAt and Every, which must then be nil: it has
	// no interval, and a send may have scheduled a sync while this one ran.
	Pushed PushedNext
}

// PushedNext is when a pushed kind's connector syncs next: PushedKeep,
// PushedNotBefore or PushedAt, nothing else, as the unexported method seals
// it. Each says what becomes of a sync a send scheduled meanwhile.
type PushedNext interface{ pushedNext() }

// PushedKeep leaves the next sync as it is: none, or one a send scheduled.
type PushedKeep struct{}

// PushedNotBefore syncs no sooner than At: a later sync a send scheduled
// stays, and none or an earlier one becomes At, so the spacing between two
// syncs is never cut short.
type PushedNotBefore struct{ At time.Time }

// ScheduleRestore is a windowed sync's: it neither moves nor pauses the
// schedule, and only makes a connector due again whose next sync the
// scheduler cleared while this one ran.
type ScheduleRestore struct{}

// PushedAt syncs at At, whatever was scheduled.
type PushedAt struct{ At time.Time }

func (ScheduleRestore) pushedNext() {}
func (PushedKeep) pushedNext()      {}
func (PushedNotBefore) pushedNext() {}
func (PushedAt) pushedNext()        {}

// ConnectorTable is the latest snapshot of one source table. Columns,
// PrimaryKey and ForeignKeys are JSON arrays in the connector package's shapes.
type ConnectorTable struct {
	ID          string
	ConnectorID string
	WorkspaceID string
	TableName   string
	Columns     json.RawMessage
	PrimaryKey  json.RawMessage
	ForeignKeys json.RawMessage
	S3Key       string
	RowCount    int64
	SyncID      string
	SyncedAt    time.Time
	// ContentDigest is the SHA-256 of the table's sorted key and row hashes; nil before the first digest.
	ContentDigest []byte
	// ChangeSeq is the table's newest change batch, 0 before the first.
	ChangeSeq int64
	// SourceScope is the connector.WindowReader.Scope its rows were last read
	// in full under; empty for other tables.
	SourceScope string
	// ReconciledAt is the table's last full read.
	ReconciledAt *time.Time
	// Coverage is what is known of the days the snapshot covers.
	Coverage TableCoverage
}

// TableCoverage is what is known of the days one snapshot of a table covers
// and of the rows it lacks. The zero value knows of no days and no missing
// rows, which is not to say that there are none.
type TableCoverage struct {
	Days *CoveredDays `json:"days,omitempty"`
	// Short are the periods its source counted more rows of than the
	// snapshot's last full read gave.
	Short []TableShortfall `json:"short,omitempty"`
}

// CoveredDays are the days, both inclusive and YYYY-MM-DD in the source's
// own days, that the reads behind a snapshot asked its source for. Through is
// the end of what was asked, never a day still to come when it was: it
// does not say that the source had every row of it by then.
type CoveredDays struct {
	From    string `json:"from"`
	Through string `json:"through"`
	// Settings hashes the connector's settings of the full read behind them.
	Settings string `json:"settings,omitempty"`
}

// TableShortfall is a period a source counts more rows of than a full read
// gave. Of is the table whose rows are counted: the table itself, or the
// one it is read with, whose missing rows take its own along.
type TableShortfall struct {
	Of      string `json:"of"`
	Period  string `json:"period"`
	Counted int64  `json:"counted"`
	Read    int64  `json:"read"`
}

// ConnectorChangeKind is what a change batch says about its table.
type ConnectorChangeKind string

const (
	// ConnectorChangesBatch is a file of upserts and deletes by key.
	ConnectorChangesBatch ConnectorChangeKind = "changes"
	// ConnectorReplaceBatch is a table replaced whole: keyless, or a first snapshot.
	ConnectorReplaceBatch ConnectorChangeKind = "replace"
	// ConnectorDropBatch is a table no longer synced.
	ConnectorDropBatch ConnectorChangeKind = "drop"
)

// ConnectorChangeBatch is one sync's change to one table.
type ConnectorChangeBatch struct {
	ID          string
	WorkspaceID string
	ConnectorID string
	TableName   string
	Seq         int64
	SyncID      string
	Kind        ConnectorChangeKind
	S3Key       *string
	Inserts     int64
	Updates     int64
	Deletes     int64
	CreatedAt   time.Time
}

// ReplacedSnapshot is a snapshot a sync replaced, waiting for no load to pin it.
type ReplacedSnapshot struct {
	ID          string
	WorkspaceID string
	ConnectorID string
	S3Key       string
	ReplacedAt  time.Time
}

// ReplacedSnapshotCursor is where the sweep's pass over the replaced
// snapshots stands: the last one it looked at, whether it was listed or
// kept. The zero cursor starts a pass from the oldest.
type ReplacedSnapshotCursor struct {
	ReplacedAt time.Time
	ID         string
}

// FoundryLoadSource is one snapshot a load job reads, pinned on its first
// attempt. SyncID, SyncedAt and ChangeSeq come from the same ConnectorTable
// row as S3Key: the sync that last observed the snapshot, when, and the
// table's change batch the snapshot holds every change up to. A pin written
// before they were kept has no SyncID.
type FoundryLoadSource struct {
	ConnectorID string    `json:"connector_id"`
	Table       string    `json:"table"`
	S3Key       string    `json:"s3_key"`
	SyncID      string    `json:"sync_id"`
	SyncedAt    time.Time `json:"synced_at"`
	ChangeSeq   int64     `json:"change_seq"`
	// Coverage is the snapshot's as the job pinned it.
	Coverage TableCoverage `json:"coverage,omitzero"`
}

// ConnectorPartName is what the user calls a connector's table or document
// set: "<connection> / <name>".
//
//	ConnectorPartName("Granola", "Notes") // "Granola / Notes"
func ConnectorPartName(connectorName, name string) string { return connectorName + " / " + name }

// ConnectorAccountRef is a signed-in connector's provider account.
type ConnectorAccountRef struct {
	ConnectorID string
	WorkspaceID string
	Kind        string
	AccountID   string
	// UserID is the member the account acts as.
	UserID string
}

// ConnectorSyncState is how far a running sync's attempt is.
type ConnectorSyncState struct {
	TablesTotal     int    `json:"tables_total,omitempty"`
	TablesDone      int    `json:"tables_done,omitempty"`
	CurrentTable    string `json:"current_table,omitempty"`
	RowsRead        int64  `json:"rows_read,omitempty"`
	WaitingOnReport bool   `json:"waiting_on_report,omitempty"`
}
