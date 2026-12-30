// Package syncer runs one sync of a connector: it opens the credential, has
// the kind discover its tables, reads them in full or reads only what
// changed, and publishes each changed table as a snapshot and a change batch.
// It knows no source by name; package connector does. The sync worker
// (server/workers/foundry-sync-worker) claims a sync and calls Syncer.Run.
//
// The files, by topic: syncer.go (Run and the attempt), mode.go (full or
// changes, and when a full re-read is due), read_full.go and read_changes.go
// (the reads), pass_writer.go (the writers kinds write rows to), publish.go
// (comparing with the stored snapshot and storing the result), failure.go
// (what fails a table alone, a sync for now, or a sync for good),
// documents.go (a kind's documents), audiences.go (a source's own
// permissions), credential.go and slack_app.go (opening what a sync reads
// with), progress.go (a running sync's progress).
package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

type store interface {
	WorkspaceDeleting(ctx context.Context, id string) (bool, error)
	GetConnector(ctx context.Context, workspaceID, id string) (*model.Connector, error)
	ListConnectorTables(ctx context.Context, workspaceID, connectorID string) ([]*model.ConnectorTable, error)
	ConnectorTableTwins(ctx context.Context, names []string) (map[string]string, error)
	UpsertConnectorTable(ctx context.Context, t *model.ConnectorTable, batch *model.ConnectorChangeBatch, workerID string) error
	TouchConnectorTable(ctx context.Context, connectorID, table, syncID string, reconciled bool, workerID string) error
	SetConnectorTablesReconciled(ctx context.Context, connectorID string, tables []string, syncID string, at *time.Time, workerID string) error
	SetConnectorTableCoverage(ctx context.Context, t *model.ConnectorTable, syncID, workerID string) error
	PruneConnectorTables(ctx context.Context, workspaceID, connectorID string, keep []string, syncID, workerID string) ([]string, error)
	DropExcludedConnectorTables(ctx context.Context, workspaceID, connectorID string, excluded []string, syncID, workerID string) ([]string, error)
	UpdateConnectorCursor(ctx context.Context, connectorID string, generation int, cursor json.RawMessage, syncID, workerID string) error
	KeepConnectorReadPart(ctx context.Context, workspaceID, connectorID string, generation int, cursor json.RawMessage, s3Key, syncID, workerID string) error
	SourceAudienceRead(ctx context.Context, workspaceID, connectorID string) (model.FoundrySourceAudienceRead, error)
	ReplaceSourceAudiences(ctx context.Context, workspaceID, connectorID string, readAt time.Time, a connector.Audiences) error
	RecordSourceAudienceProblem(ctx context.Context, workspaceID, connectorID string, at time.Time, problem string) error
	ClearConnectorCursor(ctx context.Context, connectorID string, cursor json.RawMessage) error
	ListConnectorChangeBatches(ctx context.Context, workspaceID, syncID string) ([]*model.ConnectorChangeBatch, error)
	ListFoundryDocumentSets(ctx context.Context, workspaceID string) ([]*model.FoundryDocumentSet, error)
	SetConnectorDocumentsOverCap(ctx context.Context, workspaceID, setID string, count int64, syncID, workerID string) error
	EnsureConnectorDocumentSet(ctx context.Context, set *model.FoundryDocumentSet, syncID, workerID string) (string, error)
	ListConnectorDocuments(ctx context.Context, workspaceID, setID, after string, limit int) ([]model.ConnectorDocument, error)
	ReserveConnectorDocuments(ctx context.Context, workspaceID string, ids []string, syncID, workerID string) error
	PublishConnectorDocuments(ctx context.Context, p model.ConnectorDocumentsPublish, syncID, workerID string) ([]model.FoundryDocumentRead, error)
	FoundryDocumentSetSpend(ctx context.Context, workspaceID string, setIDs []string, month time.Time) (map[string]model.FoundryDocumentSetSpend, error)
	MarkFoundryDocumentSetSkipped(ctx context.Context, workspaceID, setID string, month time.Time) error
	ClearFoundryDocumentSetSkipped(ctx context.Context, workspaceID, setID, syncID, workerID string) error
	SumFoundryGraphJobSpend(ctx context.Context, workspaceID string, since time.Time) (int64, error)
	BreakConnectorAccount(ctx context.Context, workspaceID, connectorID string, generation int, reason string) (bool, error)
	MarkConnectorAccountChecked(ctx context.Context, workspaceID, connectorID string) error
	MarkConnectorSyncProgress(ctx context.Context, id, workerID string, state model.ConnectorSyncState, read bool) error
}

type planReader interface {
	Status(ctx context.Context, workspaceID string) (foundryplan.Status, error)
}

// Refresher marks the ontologies whose current load reads a changed table.
type Refresher interface {
	OweFoundryRefreshes(ctx context.Context, workspaceID, connectorID, syncID string, tables []string, refreshEvery time.Duration) error
}

// Syncer copies a connector's tables into snapshots.
type Syncer struct {
	DB      store
	Catalog *connector.Catalog
	Keys    *secretbox.Keyring
	// Accounts vends signed-in connectors' tokens; nil where none sign in,
	// and a connector with an account then waits, retried, for one.
	Accounts ports.ProviderAccounts
	// SlackApps opens the installs of Helix's Slack app that Slack
	// connectors read through; nil where foundry.slack.feed is off, and
	// such a connector then fails for good (Credentials.Source).
	SlackApps SlackApps
	// Plans is nil when the deployment sells no Foundry plan; every workspace is then Free.
	Plans       planReader
	PlanCatalog *foundryplan.Catalog
	// Refresh is nil where graphs are not refreshed.
	Refresh   Refresher
	Snapshots snapshot.Store
	MaxRows   int64
	// MaxBytes caps a table's snapshot, uncompressed.
	MaxBytes int64
	TempDir  string
	Now      func() time.Time
	// Documents holds the originals of connectors' documents, beside
	// uploads' (foundry.sync.data_bucket); a kind with streams needs it and
	// MonthBudget.
	Documents documentStore
	// MaxDocumentBytes caps one document's text (foundry.documents.max_bytes);
	// MaxPDFBytes one PDF, which a sync drops past it rather than cut
	// (foundry.documents.max_pdf_bytes); MaxPerStream the documents a full
	// read keeps of one stream (foundry.documents.max_per_stream).
	MaxDocumentBytes int64
	MaxPDFBytes      int64
	MaxPerStream     int
	// PurgeGrace is how long the sweep leaves a purge row
	// (foundry.sync.replaced_snapshot_grace): a flush publishes within half of it.
	PurgeGrace time.Duration
	// MonthBudget is the graph budget the extracts of new documents draw on
	// (config.FoundryGraphConfig.MonthBudget).
	MonthBudget func(now time.Time) model.FoundryGraphBudget
	// Allowances are, by connector kind, what work no person started may
	// spend in a UTC month extracting the sets a kind's streams keep
	// (config.FoundryConfig.SetAllowances). A sync of such a kind pauses a
	// stream while its set's allowance or the workspace's is spent, or the
	// month's graph budget leaves such work nothing: it writes and removes
	// none of the stream's documents, and the first sync with room again
	// reads in full. Their documents fan out as work no person started
	// (model.FoundryDocumentFanOut.SystemOnly). A kind it leaves out has none.
	Allowances map[string]model.FoundrySetAllowance
}

// sourceSnapshots counts the full reads of a connector.SnapshotKind that
// finished (readTables).
var sourceSnapshots = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_sync_source_snapshots_total",
	Help: "Finished full reads of two or more tables by a kind that reads them at one snapshot of its source, by kind and outcome: " +
		"one (every table at it), unavailable (the source took no snapshot; every table at a moment of its own) " +
		"or resumed (a retry kept the tables an earlier attempt wrote and read the rest a table at a time).",
}, []string{"kind", "outcome"})

// Result is what a sync did, for the worker to schedule the next one.
type Result struct {
	// Gaps are unverified table reads retained on the sync result.
	Gaps []string
	Rows int64
	// StoredRows are the rows the connector's tables held as the sync began,
	// once it read them; 0 when it stopped before. An event source's
	// spacing grows with them when its sync fails, since a sync that failed
	// part way wrote fewer rows than the merge it may have run read.
	StoredRows int64
	// Plan is the plan the sync ran under; nil when it stopped before reading it.
	Plan *foundryplan.Plan
	// Mode is how the sync read: changes when it followed its tables' changes.
	Mode model.ConnectorSyncMode
	// Changed are the tables whose content the sync changed.
	Changed []string
	// Settled are the tables that owe no reconcile once the sync's end is
	// stored, though still short (shortTable) or never counted (publishFull).
	Settled []string
	// SyncEverySeconds is the connector's own interval: nil the plan's, 0 manual only.
	SyncEverySeconds *int
	// AccountGeneration is the account generation the sync read the
	// connector at (0 for a key); nil when it stopped before reading it.
	AccountGeneration *int
	// MinEvery is the kind's own floor on the interval under these settings; 0 when it has none.
	MinEvery time.Duration
	// Pushed is set for a Pushed kind once the sync stored its cursor; nil
	// for any other kind, and for a sync that stopped before.
	Pushed *PushedResult
	// PushedConnector says the connector syncs when its data arrives
	// (model.Connector.Pushed), once the sync read it: a sync of it that
	// gives up tries again by its arrivals' spacing, not its plan's interval.
	PushedConnector bool
}

// PushedResult is what the worker schedules a Pushed kind's next sync by.
type PushedResult struct {
	// Backlog is what waits beyond the cursor the sync stored.
	Backlog connector.Backlog
	// Rows are the rows the kind's tables hold, which the spacing grows with.
	Rows int64
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// releaseTimeout bounds giving back what a failed first read took, which dials the source.
const releaseTimeout = 30 * time.Second

// Run copies every selected table and returns what it did. Tables are
// independent: one that completes keeps its new snapshot even if a later one fails.
// Every connector_tables write is refused once the sync's lease is lost.
// A kind's documents (connector.DocumentKind) are read with their table's
// rows and publish before its snapshot does (documents).
//  1. Load the workspace and connector; either being deleted ends the sync.
//     Drop the stored tables the connector leaves out (dropExcluded) before
//     anything else, so their rows go even when the rest of the sync fails,
//     and owe the refreshes that take them out of the ontologies' graphs.
//  2. Read the plan, which may have lapsed since the sync was queued; its
//     rules say which capture methods the sync may use.
//  3. Open the credential (Credentials): the stored key, or a signed-in
//     connector's token, asked of its broker for this sync. An account the
//     broker or Foundry's record says is broken fails for good, and is
//     recorded broken at the generation the sync asked with
//     (accountFailure); a broker that can't be reached is retried.
//     Re-discover with it, which also proves it still works.
//     A table in scope (chosen, or synced before when none is chosen) that the
//     source now cannot read fails rather than vanishing, alone (failTable),
//     as does one that never synced where the kind says so
//     (Discovery.PassingFails), and one whose name MySQL takes as another's
//     it reads.
//  4. Read in full or read changes (readMode); in full when a stream
//     catches up on what a paused sync skipped (Allowances). A full read
//     compares each table with its snapshot; a change read merges into it,
//     and reads in full the followed tables whose reconcile is due (reconcileDue).
//     A connector.SnapshotKind reads the tables it reads in full at one
//     snapshot of its source (readTables).
//     A table that did not change keeps its snapshot; one that did gets a
//     new snapshot and a change batch, in one lease-guarded write. A table
//     over a limit fails alone, as an unreadable one does: it keeps its
//     snapshot and the rest go on, and a followed one is read in full
//     again no more than once a reconcile interval (failTable). The sync fails for good only when every
//     table in scope failed, before storing anything more (and is retried
//     when one of those failures may pass, such as an outage); otherwise it
//     goes on to the end and then fails naming them (TablesFailed).
//  5. Once every table is in, empty the document sets of streams no longer
//     written, drop the tables no longer selected or discovered, then store
//     the cursor the next change read starts from.
//  6. Mark the ontologies that read a changed table as owing a refresh.
//  7. For a Pushed kind, read what waits beyond the stored cursor.
//  8. Last, a connector.Audienced kind reads and stores its source's
//     permissions once they are due (storeAudiences), which fails nothing
//     and delays nothing the sync owes.
//
// A provider that rejects a signed-in connector's token (connector.AuthError)
// gets one fresh token and steps 3 to 7 again: the broker renews one that
// ran out mid-sync, and this attempt's tables already written are kept. A
// second rejection breaks the account (access_revoked).
func (s *Syncer) Run(ctx context.Context, sync *model.ConnectorSync) (res Result, err error) {
	deleting, err := s.DB.WorkspaceDeleting(ctx, sync.WorkspaceID)
	if errors.Is(err, foundrystore.ErrNotFound) || err == nil && deleting {
		return res, &Failure{Message: "the workspace was deleted", Permanent: true}
	}
	if err != nil {
		return res, retryable(fmt.Errorf("load workspace: %w", err))
	}
	c, err := s.DB.GetConnector(ctx, sync.WorkspaceID, sync.ConnectorID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return res, &Failure{Message: "the connector was deleted", Permanent: true}
	}
	if err != nil {
		return res, retryable(fmt.Errorf("load connector: %w", err))
	}
	res.SyncEverySeconds, res.AccountGeneration, res.PushedConnector = c.SyncEverySeconds, AccountGeneration(c), c.Pushed
	if err := s.dropExcluded(ctx, sync, c); err != nil {
		return res, err
	}
	// The kind its settings read with: a Slack connector through Helix's
	// Slack app is pushed where one with a token is not.
	kind, err := s.Catalog.KindFor(c.Kind, c.Config)
	if errors.Is(err, connector.ErrUnknownKind) {
		return res, &Failure{Message: "this connector kind is no longer supported", Permanent: true, Err: err}
	}
	if err != nil {
		return res, &Failure{Message: "this connector's settings can't be read", Permanent: true, Err: err}
	}
	if floor, ok := kind.(connector.IntervalFloor); ok {
		res.MinEvery = floor.MinInterval(connector.Source{Settings: c.Config, WorkspaceID: c.WorkspaceID, ConnectorID: c.ID})
	}
	plan, err := s.plan(ctx, c.WorkspaceID, kind)
	if err != nil {
		return res, err
	}
	res.Plan = plan
	credentials := s.credentials()
	src, err := credentials.Source(ctx, c)
	var rejected *connector.AuthError
	if c.Account != nil && errors.As(err, &rejected) {
		// A token no provider takes, such as an empty one: ask once more,
		// and a second is a break, as a provider's second rejection is.
		if src, err = credentials.Source(ctx, c); errors.As(err, &rejected) {
			err = &ports.AccountBroken{Reason: ports.AccountAccessRevoked}
		}
	}
	if c.Account != nil && err != nil {
		return res, s.accountFailure(ctx, c, kind, err)
	}
	// A failure the credential says (an install of Helix's Slack app that
	// is gone) is the sync's as it is: retrying a permanent one would never
	// pause the schedule.
	var failure *Failure
	if errors.As(err, &failure) {
		return res, failure
	}
	if err != nil {
		return res, retryable(err)
	}
	src.ForSync = true
	// A first full read whose Start took a slot, and that then fails for good,
	// stores no cursor: no later sync or release tick would know to drop it.
	if releaser, ok := kind.(connector.Releaser); ok && c.ChangeCursor == nil {
		defer func() {
			var failure *Failure
			if !errors.As(err, &failure) || !failure.Permanent {
				return
			}
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
			defer cancel()
			if rerr := releaser.Release(releaseCtx, src, nil); rerr != nil {
				log.From(ctx).Warn("release after a failed first read failed", "connector", c.ID, "err", rerr)
			}
		}()
	}
	for _, capture := range plan.Sync.Capture {
		src.Captures = append(src.Captures, connector.Capture(capture))
	}
	base := res
	res, err = s.read(ctx, sync, c, kind, plan, &src, base, false)
	if c.Account == nil || !errors.As(err, &rejected) {
		return res, err
	}
	credential, terr := credentials.Token(ctx, c)
	if errors.As(terr, &rejected) {
		terr = &ports.AccountBroken{Reason: ports.AccountAccessRevoked}
	}
	if terr != nil {
		return res, s.accountFailure(ctx, c, kind, terr)
	}
	log.From(ctx).Info("a signed-in connector's token was rejected; reading again with a fresh one", "connector", c.ID,
		"sync", sync.ID, "expires_at", credential.ExpiresAt)
	src.Secret, src.Settings = credential.Value, c.Config
	res, err = s.read(ctx, sync, c, kind, plan, &src, base, true)
	if errors.As(err, &rejected) {
		return res, s.accountFailure(ctx, c, kind, &ports.AccountBroken{Reason: ports.AccountAccessRevoked})
	}
	return res, err
}

// read is Run's steps 3 to 7 with src, the credential opened: it discovers,
// reads, publishes and stores the cursor. again is a second read of the same
// attempt, which owes the refreshes of the tables the first changed as an
// earlier attempt's are.
func (s *Syncer) read(ctx context.Context, sync *model.ConnectorSync, c *model.Connector, kind connector.Kind,
	plan *foundryplan.Plan, src *connector.Source, res Result, again bool) (Result, error) {
	src.Limits = connector.Limits{MaxRows: s.MaxRows, MaxBytes: s.MaxBytes, TempDir: s.TempDir}
	discovery, err := kind.Discover(ctx, *src)
	if err != nil {
		return res, classify(err)
	}
	// Discovery may correct a setting, such as a bucket's region, for this
	// sync only: the next test or edit stores it.
	if discovery.Settings != nil {
		src.Settings = discovery.Settings
	}
	stored, err := s.DB.ListConnectorTables(ctx, c.WorkspaceID, c.ID)
	if err != nil {
		return res, retryable(fmt.Errorf("list connector tables: %w", err))
	}
	previous := map[string]*model.ConnectorTable{}
	for _, t := range stored {
		previous[t.TableName] = t
		res.StoredRows += t.RowCount
	}
	choice := tableChoice(c.Config)
	tables := slices.DeleteFunc(slices.Clone(selected(discovery, choice)), func(t connector.Table) bool { return slices.Contains(c.ExcludedTables, t.Name) })
	r := &run{s: s, sync: sync, connector: c, cursor: c.ChangeCursor, generation: *res.AccountGeneration, kind: kind, src: *src, previous: previous,
		progress: &progress{ctx: ctx, s: s, sync: sync}}
	ctx = connector.WithReportWait(ctx, func(waiting bool) {
		r.progress.update(func(st *model.ConnectorSyncState) { st.WaitingOnReport = waiting })
	})
	ctx = connector.WithStaging(ctx, r.progress)
	if wr, ok := kind.(connector.WindowReader); ok {
		scope, err := wr.Scope(*src)
		if err != nil {
			return res, classify(err)
		}
		r.scopes = map[string]string{}
		for _, t := range tables {
			if wr.Windows(t.Name) {
				r.scopes[t.Name] = scope
			}
		}
	}
	spacer, _ := kind.(connector.FullReadSpacer)
	r.tried = connector.FullReadTries(c.ChangeCursor)
	if spacer != nil && plan.Sync.ReconcileEvery > 0 {
		r.spacer, r.tries = spacer, map[string]connector.FullReadTry{}
	}
	r.floors = connector.FullReadFloors(c.ChangeCursor)
	r.open = connector.OpenGaps(c.ChangeCursor)
	r.closeLeftOut(c.ExcludedTables, choice, discovery.LeftOut)
	waiting := 0
	for _, u := range discovery.Unavailable {
		if slices.Contains(c.ExcludedTables, u.Name) {
			continue
		}
		if try, ok := r.tried[u.Name]; ok && r.tries != nil && previous[u.Name] == nil && len(r.open[u.Name]) > 0 {
			r.tries[u.Name] = try // once it can be read, it is still read alone
		}
		passing := slices.Contains(discovery.Passing, u.Name)
		if passing && r.waits(u.Name) { // it wouldn't be read now either
			waiting++
			continue
		}
		if _, wasSynced := previous[u.Name]; slices.Contains(choice, u.Name) || len(choice) == 0 && (wasSynced || passing && discovery.PassingFails) {
			reason := u.Reason
			if reason == "" {
				reason = "the connection cannot read it"
			}
			f := &tableFailure{table: u.Name, cause: tableUnreadable, message: fmt.Sprintf("table %s can't be synced: %s", u.Name, reason)}
			if passing {
				f.err = &connector.TableLimitError{Message: f.message, Passing: true}
			}
			if err := r.failTable(ctx, f); err != nil {
				return res, err
			}
		}
	}
	// connector_tables takes some names spelled differently as one
	// (ConnectorTableTwins), so of a source's tables named so (PostgreSQL's
	// "Users" and "users") a connection holds one, the one it holds already or
	// else the first listed, and each other fails alone: written too, it would
	// take the held one's place.
	names := slices.Clone(r.synced) // the stored tables kept above
	for _, held := range []bool{true, false} {
		for _, t := range tables {
			if (previous[t.Name] != nil) == held {
				names = append(names, t.Name)
			}
		}
	}
	twins, err := s.DB.ConnectorTableTwins(ctx, names)
	if err != nil {
		return res, retryable(err)
	}
	for _, t := range tables {
		if held, ok := twins[t.Name]; ok {
			if err := r.failTable(ctx, &tableFailure{table: t.Name, cause: tableUnreadable, message: fmt.Sprintf(
				"table %s can't be synced: its name differs from table %s's by no more than case, accents or symbols, and a connection holds only one of them; leave one out",
				t.Name, held)}); err != nil {
				return res, err
			}
		}
	}
	tables = slices.DeleteFunc(tables, func(t connector.Table) bool { _, twin := twins[t.Name]; return twin })
	inScope := len(tables) + len(r.failed) + waiting
	if r.docs, err = r.openDocuments(ctx, tables); err != nil {
		return res, err
	}
	// An earlier attempt's changes still owe their refreshes, though this
	// attempt keeps those tables or finds nothing new in them.
	if sync.Attempts > 1 || again {
		batches, err := s.DB.ListConnectorChangeBatches(ctx, c.WorkspaceID, sync.ID)
		if err != nil {
			return res, retryable(fmt.Errorf("list earlier attempts' changes: %w", err))
		}
		for _, b := range batches {
			if b.Kind != model.ConnectorDropBatch && !slices.Contains(r.earlier, b.TableName) {
				r.earlier = append(r.earlier, b.TableName)
			}
		}
	}
	if sync.WindowStart != "" {
		return r.readWindow(ctx, tables, plan, res)
	}
	reader, follows := kind.(connector.ChangeReader)
	// A Pushed kind's rows arrive only through Helix: a change read is the
	// only way to see them, so the plan's capture methods don't apply.
	pushed, isPushed := kind.(connector.Pushed)
	_, keyless := kind.(connector.KeylessFollower)
	_, takesNew := kind.(connector.NewTableFollower)
	followed := map[string]bool{}
	// reconcile are the followed tables a change read reads in full (reconcileDue).
	reconcile := map[string]bool{}
	unpublished := map[string]bool{}
	if follows {
		for _, t := range tables {
			capture := reader.Capture(*src, t.Name)
			// Changes merge by key, so a keyless table is read in full on
			// every sync, unless the kind Resets it whenever it changed.
			keyed := keyless || len(t.PrimaryKey) > 0 || previous[t.Name] != nil && len(prevKey(previous[t.Name])) > 0
			// A table whose full reads are spaced is followed once one has
			// stored it, so a first read that can't finish fails alone (failTable).
			unread := previous[t.Name] == nil && r.spaced(t.Name)
			follow := keyed && capture != connector.CaptureFull && (isPushed || plan.Sync.Allows(foundryplan.Capture(capture)))
			followed[t.Name], unpublished[t.Name] = follow && !unread, follow && unread
			reconcile[t.Name] = followed[t.Name] && (s.reconcileDue(c.ID, previous[t.Name], capture, plan.Sync.ReconcileEvery, isPushed) ||
				// Changes never merge into rows of another scope, unless the
				// full read that would replace them failed: its next is due as
				// any failed table's is (failTable).
				r.otherScope(t.Name) && !overLimit(previous[t.Name]))
		}
	}
	r.followed, r.unpublished = followed, unpublished
	cursor := c.ChangeCursor
	r.prior = c.ChangeCursor
	res.Mode = model.ConnectorSyncFull
	var expired error
	if !r.docs.catchUp() && s.readMode(sync, c, plan, tables, previous, followed, takesNew, isPushed) == model.ConnectorSyncChanges {
		next, err := r.readChanges(ctx, reader, tables, followed, reconcile, c.ChangeCursor)
		switch {
		case errors.Is(err, connector.ErrCursorExpired):
			expired = err
		case err != nil:
			return r.result(res), r.tablesLeft(err, tables)
		default:
			cursor, res.Mode = next, model.ConnectorSyncChanges
		}
	}
	if res.Mode == model.ConnectorSyncFull {
		if cursor, err = r.readFull(ctx, reader, tables, followed); err != nil {
			return r.result(res), r.tablesLeft(err, tables)
		}
		cursor = connector.KeepLastReset(cursor, c.ChangeCursor, expired)
		// A kind that reads one read behind keeps the bound of the cursor
		// before a full read, so the read after it isn't a second full scan.
		if behind, ok := kind.(connector.BehindReader); ok {
			cursor = behind.Behind(cursor, c.ChangeCursor)
		}
	}
	if len(r.failed) > 0 && len(r.failed) == inScope {
		failure := r.tablesFailure(true)
		// Spaced tables that may pass wait their interval: the try is stored
		// before the worker would read them again.
		untried := func(f *tableFailure) bool { _, ok := r.tries[f.table]; return !ok }
		if !failure.Permanent && !slices.ContainsFunc(r.failed, untried) {
			if err := r.storeCursor(ctx, connector.KeepFullReadTries(r.prior, r.tries), "store the change cursor"); err != nil {
				return r.result(res), err
			}
			failure.TablesFailed = true
		}
		return r.result(res), failure
	}
	for _, f := range r.failed {
		if !r.floors[f.table].IsZero() && r.followed[f.table] {
			r.fullGapTables = append(r.fullGapTables, f.table)
		}
	}
	if len(r.fullGapTables) > 0 && cursor != nil {
		reader, ok := kind.(connector.FullReadGapCursor)
		if !ok {
			return r.result(res), retryable(errors.New("connector cannot keep its cursor behind a full read gap"))
		}
		cursor, err = reader.WithoutFullReadCoverage(cursor, r.fullGapTables)
		if err != nil {
			return r.result(res), retryable(fmt.Errorf("retain unread full-table coverage: %w", err))
		}
	}
	if len(r.partial) > 0 && cursor != nil {
		reader, ok := kind.(connector.FullReadGapCursor)
		if !ok {
			return r.result(res), retryable(errors.New("connector cannot keep its cursor behind a part a full read left unread"))
		}
		if cursor, err = reader.WithPriorBounds(cursor, c.ChangeCursor, r.partial); err != nil {
			return r.result(res), retryable(fmt.Errorf("retain the change bounds of partly read tables: %w", err))
		}
	}
	if r.tries != nil {
		cursor = connector.KeepFullReadTries(cursor, r.tries)
	}
	if len(r.floors) > 0 {
		cursor = connector.KeepFullReadFloors(cursor, r.floors)
	}
	cursor = connector.KeepOpenGaps(cursor, r.open)
	if err := r.docs.prune(ctx); err != nil {
		return r.result(res), err
	}
	if _, err := s.DB.PruneConnectorTables(ctx, c.WorkspaceID, c.ID, r.synced, sync.ID, leaseOwner(sync)); err != nil {
		return r.result(res), published(err, "drop unselected tables")
	}
	// A connector that stops following changes gives back what it held, such as a replication slot.
	if cursor == nil && c.ChangeCursor != nil {
		if releaser, ok := kind.(connector.Releaser); ok {
			if err := releaser.Release(ctx, *src, c.ChangeCursor); err != nil {
				return r.result(res), classify(err)
			}
		}
	}
	if err := r.storeCursor(ctx, cursor, "store the change cursor"); err != nil {
		return r.result(res), err
	}
	res = r.result(res)
	if len(res.Changed) > 0 && s.Refresh != nil {
		if err := s.Refresh.OweFoundryRefreshes(ctx, c.WorkspaceID, c.ID, sync.ID, res.Changed, plan.Sync.RefreshEvery); err != nil {
			return res, retryable(fmt.Errorf("mark graph refreshes: %w", err))
		}
	}
	// Read last, so a failure here has already owed this sync's refreshes,
	// and the retry merges nothing twice.
	if isPushed {
		backlog, err := pushed.Backlog(ctx, *src, cursor)
		if err != nil {
			return res, retryable(fmt.Errorf("read what waits beyond the cursor: %w", err))
		}
		res.Pushed = &PushedResult{Backlog: backlog, Rows: res.Rows}
	}
	if audienced, ok := kind.(connector.Audienced); ok {
		s.storeAudiences(ctx, c, audienced, *src)
	}
	res.Settled = r.settle
	if len(r.failed) > 0 {
		f := r.tablesFailure(false)
		f.Message = strings.Join(append(r.short, f.Message), "; ")
		return res, f
	}
	if len(r.short) > 0 {
		message := strings.Join(r.short, "; ")
		return res, &Failure{Message: message, TablesFailed: true, Err: errors.New(message)}
	}
	return res, nil
}

// AccountGeneration is the connector's account generation: 0 for one with
// a key, which never moves.
func AccountGeneration(c *model.Connector) *int {
	generation := 0
	if c.Account != nil {
		generation = c.Account.Generation
	}
	return &generation
}

// credentials opens connectors' credentials with the syncer's keyring and
// broker, recording each token vended.
func (s *Syncer) credentials() Credentials {
	return Credentials{Keys: s.Keys, Accounts: s.Accounts, Checked: s.DB, SlackApps: s.SlackApps}
}

// Release gives back what a connector's change cursor holds on its source,
// such as a replication slot, then forgets the cursor. The sync worker calls
// it for connectors no sync will read again.
func (s *Syncer) Release(ctx context.Context, c *model.Connector) error {
	kind, err := s.Catalog.KindFor(c.Kind, c.Config)
	if err != nil {
		return err
	}
	if releaser, ok := kind.(connector.Releaser); ok {
		secret, err := s.Keys.Open(c.SecretCiphertext, c.SecretKeyID, connector.SecretContext(c.ID))
		if err != nil {
			return fmt.Errorf("open connector %s credential: %w", c.ID, err)
		}
		src := connector.Source{Settings: c.Config, Secret: string(secret), WorkspaceID: c.WorkspaceID, ConnectorID: c.ID}
		if err := releaser.Release(ctx, src, c.ChangeCursor); err != nil {
			return fmt.Errorf("release connector %s: %w", c.ID, err)
		}
	}
	return s.DB.ClearConnectorCursor(ctx, c.ID, c.ChangeCursor)
}

// ReleaserKinds are the catalog's kinds that hold something on their source between syncs.
func (s *Syncer) ReleaserKinds() []string {
	var kinds []string
	for _, k := range s.Catalog.Kinds() {
		if _, ok := k.(connector.Releaser); ok {
			kinds = append(kinds, k.Name())
		}
	}
	return kinds
}

// plan reads the workspace's plan and refuses a kind it doesn't include. An
// Autumn outage runs a kind Free includes on Free's rules, so it never stops
// a Free connector, and retries any other.
func (s *Syncer) plan(ctx context.Context, workspaceID string, kind connector.Kind) (*foundryplan.Plan, error) {
	free := s.PlanCatalog.Free()
	plan := free
	if s.Plans != nil {
		status, err := s.Plans.Status(ctx, workspaceID)
		switch {
		case err != nil && free.Includes(kind.Name()):
		case err != nil:
			return nil, retryable(fmt.Errorf("read foundry plan: %w", err))
		default:
			plan = status.Plan
		}
	}
	if plan.Includes(kind.Name()) {
		return plan, nil
	}
	needed := "a plan this installation does not sell"
	if lowest := s.PlanCatalog.LowestWith(kind.Name()); lowest != nil {
		needed = "Foundry " + lowest.DisplayName
	}
	return nil, &Failure{Message: "this connector needs " + needed, Permanent: true, PlanRequired: true}
}

// run is one attempt's state: what it read, and the tables it wrote.
type run struct {
	// scopes is each windowed table's connector.WindowReader.Scope today.
	scopes   map[string]string
	s        *Syncer
	sync     *model.ConnectorSync
	kind     connector.Kind
	src      connector.Source
	previous map[string]*model.ConnectorTable
	docs     *documents
	rows     int64
	synced   []string
	changed  []string
	// earlier are the tables an earlier attempt of this sync changed.
	earlier []string
	// failed are the tables that failed this attempt alone (failTable).
	failed []*tableFailure
	// short says of published tables that the source counts more rows than
	// this sync read (connector.Shortfaller).
	short               []string
	gaps, fullGapTables []string
	// open are the parts of tables no read has got yet, by table: the
	// connector's cursor keeps them, and every sync reports them. partial are
	// the followed tables this sync published in full but for such parts,
	// whose changes read in this sync the full read replaced.
	open    map[string][]connector.ReadGap
	partial []string
	floors  map[string]time.Time
	// followed are the tables a change read follows; nil before they are known.
	followed map[string]bool
	// unpublished are those it follows once a full read has stored them.
	unpublished map[string]bool
	// connector is as the sync loaded it, and cursor its change cursor as
	// stored now, under generation (storeCursor).
	connector  *model.Connector
	cursor     json.RawMessage
	generation int
	// prior is the connector's cursor as a full read begins, and resumed the
	// followed tables an earlier attempt read, kept now.
	prior   json.RawMessage
	resumed map[string]bool
	// spacer is the kind when it spaces its tables' full reads and the plan
	// follows changes, else nil. tried are the full reads that failed as the
	// connector's cursor keeps them, and tries those the next cursor keeps:
	// this attempt's failures, and those that still wait (waits).
	spacer       connector.FullReadSpacer
	tried, tries map[string]connector.FullReadTry
	// progress records that the source gives rows, through every row writer.
	progress *progress
	// settle becomes Result.Settled.
	settle []string
}

// storeCursor stores cursor as the connector's change cursor, with the
// documents its syncs missed. what says what for, in an error.
func (r *run) storeCursor(ctx context.Context, cursor json.RawMessage, what string) error {
	r.cursor = cursor
	if err := r.s.DB.UpdateConnectorCursor(ctx, r.sync.ConnectorID, r.generation, connector.KeepMissedDocuments(cursor, r.docs.missed),
		r.sync.ID, leaseOwner(r.sync)); err != nil {
		return published(err, what)
	}
	return nil
}

func (r *run) result(res Result) Result {
	res.Rows, res.Changed = r.rows, slices.Clone(r.changed)
	res.Gaps = slices.Clone(r.gaps)
	for _, table := range slices.Sorted(maps.Keys(r.open)) {
		for _, gap := range r.open[table] {
			res.Gaps = append(res.Gaps, fmt.Sprintf("table %s: %s", table, gap.Reason))
		}
	}
	for _, t := range r.earlier {
		if !slices.Contains(res.Changed, t) {
			res.Changed = append(res.Changed, t)
		}
	}
	return res
}

// owes reports a table an earlier attempt of this sync wrote that still owes
// a full read, as one published short of its source, or without its count,
// does (publishFull). No
// attempt may end the sync as a success over it, so only a full read that
// finds nothing missing, or the sync's stored end (Result.Settled), clears it,
// and none of its reads waits (waits).
// A table its kind doesn't count is never known short (connector.Counter).
func (r *run) owes(table string) bool {
	p := r.previous[table]
	return r.counts(table) && p != nil && p.SyncID == r.sync.ID && p.ReconciledAt == nil
}

func (r *run) counts(table string) bool {
	counter, ok := r.kind.(connector.Counter)
	return ok && counter.Counts(table)
}

// done reports a table this sync already wrote on an earlier attempt, which
// is not read again, unless it still owes a full read (owes). A followed table
// is read again, since this attempt's cursor is later than the one the
// earlier attempt read up to, unless the read resumes at that attempt's cursor
// (resume). A table of a read at one snapshot of its source is kept too,
// though it shows the earlier attempt's moment rather than the rest's
// (readTables).
func (r *run) done(table string, followed bool) bool {
	if p := r.previous[table]; (!followed || r.resumed[table]) && p != nil && p.SyncID == r.sync.ID && !r.owes(table) {
		r.keep(p)
		return true
	}
	return false
}

// keep counts a table whose snapshot stays as it is.
func (r *run) keep(p *model.ConnectorTable) {
	r.rows += p.RowCount
	r.synced = append(r.synced, p.TableName)
}

// leaseOwner is the worker the claim gave the sync to.
func leaseOwner(sync *model.ConnectorSync) string {
	if sync.LeaseOwner == nil {
		return ""
	}
	return *sync.LeaseOwner
}

// dropExcluded drops the stored tables c leaves out, under the sync's lease,
// as a sync drops a table no longer chosen: each gets a drop batch and its
// snapshot waits for the sweep. In the same write each ontology with refresh
// on whose current load reads one owes a refresh due now, which takes the
// table's rows out of its graph (DropExcludedConnectorTables): owed with the
// drop, never at the sync's end, since a sync that fails after it, or its
// retry, finds nothing left to drop.
func (s *Syncer) dropExcluded(ctx context.Context, sync *model.ConnectorSync, c *model.Connector) error {
	if len(c.ExcludedTables) == 0 {
		return nil
	}
	stored, err := s.DB.ListConnectorTables(ctx, c.WorkspaceID, c.ID)
	if err != nil {
		return retryable(fmt.Errorf("list connector tables: %w", err))
	}
	// Checked first, as the drop locks the workspace's ontologies.
	if !slices.ContainsFunc(stored, func(t *model.ConnectorTable) bool { return slices.Contains(c.ExcludedTables, t.TableName) }) {
		return nil
	}
	if _, err := s.DB.DropExcludedConnectorTables(ctx, c.WorkspaceID, c.ID, c.ExcludedTables, sync.ID, leaseOwner(sync)); err != nil {
		return published(err, "drop excluded tables")
	}
	return nil
}

// tableChoice is the settings' chosen tables; none means every table.
func tableChoice(settings json.RawMessage) []string {
	var choice struct {
		Tables []string `json:"tables"`
	}
	_ = json.Unmarshal(settings, &choice) // settings without a choice sync every table
	return choice.Tables
}

// selected is the discovered tables, narrowed to the choice when there is one.
func selected(d connector.Discovery, choice []string) []connector.Table {
	if len(choice) == 0 {
		return d.Tables
	}
	var out []connector.Table
	for _, t := range d.Tables {
		if slices.Contains(choice, t.Name) {
			out = append(out, t)
		}
	}
	return out
}
