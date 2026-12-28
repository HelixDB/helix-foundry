package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// Failure is why a sync stopped. Message is written for the customer; Err
// holds the detail for the log. A permanent failure cannot be fixed by retrying.
type Failure struct {
	Message   string
	Permanent bool
	// PlanRequired is a kind the workspace's plan no longer includes; buying
	// the plan again fixes it, so the schedule checks back daily.
	PlanRequired bool
	// TablesFailed is a sync that published every table but those Message
	// names, which failed alone (failTable) and kept their snapshots. A
	// retry would fail them again, so the sync ends now and the schedule
	// goes on; it is never Permanent, which needs every table to fail. So is
	// one that published every table, some short of what the source counts
	// (shortTable).
	TablesFailed bool
	Err          error
}

func (f *Failure) Error() string {
	if f.Err == nil {
		return f.Message
	}
	return f.Message + ": " + f.Err.Error()
}

func (f *Failure) Unwrap() error { return f.Err }

type store interface {
	WorkspaceDeleting(ctx context.Context, id string) (bool, error)
	GetConnector(ctx context.Context, workspaceID, id string) (*model.Connector, error)
	ListConnectorTables(ctx context.Context, workspaceID, connectorID string) ([]*model.ConnectorTable, error)
	ConnectorTableTwins(ctx context.Context, names []string) (map[string]string, error)
	UpsertConnectorTable(ctx context.Context, t *model.ConnectorTable, batch *model.ConnectorChangeBatch, workerID string) error
	TouchConnectorTable(ctx context.Context, connectorID, table, syncID string, reconciled bool, workerID string) error
	SetConnectorTableReconciled(ctx context.Context, connectorID, table, syncID string, at *time.Time, workerID string) error
	PruneConnectorTables(ctx context.Context, workspaceID, connectorID string, keep []string, syncID, workerID string) ([]string, error)
	DropExcludedConnectorTables(ctx context.Context, workspaceID, connectorID string, excluded []string, syncID, workerID string) ([]string, error)
	UpdateConnectorCursor(ctx context.Context, connectorID string, generation int, cursor json.RawMessage, syncID, workerID string) error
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
	r := &run{s: s, sync: sync, kind: kind, src: *src, previous: previous, progress: &progress{ctx: ctx, s: s, sync: sync}}
	ctx = connector.WithReportWait(ctx, func(waiting bool) {
		r.progress.update(func(st *model.ConnectorSyncState) { st.WaitingOnReport = waiting })
	})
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
	// Only a read that covers its period closes an open gap, so one of a
	// table the source doesn't offer now stays; one the owner leaves out goes.
	r.open = connector.OpenGaps(c.ChangeCursor)
	maps.DeleteFunc(r.open, func(name string, _ []connector.ReadGap) bool {
		return slices.Contains(c.ExcludedTables, name) || len(choice) > 0 && !slices.Contains(choice, name)
	})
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
	res.Mode = model.ConnectorSyncFull
	var expired error
	r.prior, r.generation = c.ChangeCursor, *res.AccountGeneration
	if !r.docs.catchUp() && s.readMode(sync, c, plan, tables, previous, followed, isPushed) == model.ConnectorSyncChanges {
		next, err := r.readChanges(ctx, reader, tables, followed, reconcile, c.ChangeCursor)
		switch {
		case errors.Is(err, connector.ErrCursorExpired):
			expired = err
		case err != nil:
			return r.result(res), err
		default:
			cursor, res.Mode = next, model.ConnectorSyncChanges
		}
	}
	if res.Mode == model.ConnectorSyncFull {
		if cursor, err = r.readFull(ctx, reader, tables, followed); err != nil {
			return r.result(res), err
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
			if err := s.DB.UpdateConnectorCursor(ctx, c.ID, *res.AccountGeneration,
				connector.KeepFullReadTries(r.prior, r.tries), sync.ID, leaseOwner(sync)); err != nil {
				return r.result(res), published(err, "store the change cursor")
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
	if err := s.DB.UpdateConnectorCursor(ctx, c.ID, *res.AccountGeneration, cursor, sync.ID, leaseOwner(sync)); err != nil {
		return r.result(res), published(err, "store the change cursor")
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

// AudienceEvery is how often a connector's syncs read its source's
// permissions again: a sync within it of the last read that worked, with no
// read failed since, reads none. Slack's users, channels and members lists
// are paged at Tier 2 (a page every 3 s), so a large workspace's read takes
// minutes, and a pushed connector syncs whenever rows arrive.
const AudienceEvery = time.Hour

// audienceTimeout bounds one read of a source's permissions and its write.
const audienceTimeout = 10 * time.Minute

// storeAudiences reads who the connector's source shares each item with
// (connector.Audienced), in full, and stores it in place of what was, at the
// time the read began, once AudienceEvery has passed since the last read
// that worked, a read since failed, or the source's audiences changed since
// (connector.AudiencesStamped: a gateway's new snapshot, which may narrow
// them, is read at the sync its arrival schedules). It runs after everything the sync
// owes, bounded by audienceTimeout. A read or a write that fails keeps what
// was stored, records why for owners and admins, and fails nothing: the sync
// has published, and a connector whose audiences are stale shows its content
// to full readers only (plans/SOURCE_ACLS.md). A sync whose context ended
// records nothing: the next one reads them again.
func (s *Syncer) storeAudiences(ctx context.Context, c *model.Connector, kind connector.Audienced, src connector.Source) {
	ctx, cancel := context.WithTimeout(ctx, audienceTimeout)
	defer cancel()
	at := s.now()
	last, err := s.DB.SourceAudienceRead(ctx, c.WorkspaceID, c.ID)
	if err != nil {
		log.From(ctx).Warn("a connector's audiences were not read", "workspace", c.WorkspaceID, "connector", c.ID, "kind", c.Kind, "err", err)
		return
	}
	if last.ReadAt != nil && at.Sub(*last.ReadAt) < AudienceEvery && (last.ProblemAt == nil || !last.ProblemAt.After(*last.ReadAt)) {
		stamped, ok := kind.(connector.AudiencesStamped)
		if !ok {
			return
		}
		changed, ok, err := stamped.AudiencesChangedAt(ctx, src)
		if err != nil {
			log.From(ctx).Warn("when a connector's audiences changed was not read", "workspace", c.WorkspaceID, "connector", c.ID, "kind", c.Kind, "err", err)
		}
		if err != nil || !ok || !changed.After(*last.ReadAt) {
			return
		}
	}
	audiences, err := kind.Audiences(ctx, src)
	var problem string
	if err != nil {
		var failure *Failure
		_ = errors.As(classify(err), &failure) // classify's errors are all Failures
		problem = failure.Message
	} else if err = s.DB.ReplaceSourceAudiences(ctx, c.WorkspaceID, c.ID, at, audiences); err != nil {
		problem = "Helix could not store who the source shares what with; it will try again at the next sync"
	}
	if err == nil {
		return
	}
	log.From(ctx).Warn("a connector's audiences were not stored", "workspace", c.WorkspaceID, "connector", c.ID, "kind", c.Kind, "err", err)
	if ctx.Err() != nil {
		return
	}
	if err := s.DB.RecordSourceAudienceProblem(ctx, c.WorkspaceID, c.ID, at, problem); err != nil {
		log.From(ctx).Warn("a connector's audience problem was not recorded", "workspace", c.WorkspaceID, "connector", c.ID, "err", err)
	}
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

// accountFailure is why a signed-in connector's sync stopped when its
// credential failed. A broken account fails for good, in its reason's words;
// one the broker found broken is recorded so at the generation the sync
// asked with, so the schedule, Sync now and every retry refuse it until
// someone signs it in again. If the connector was signed in again since the
// sync asked, nothing breaks, and the sync retries with the new account. A
// broker that can't be reached, or none, is a refusal that is retried, never
// a permanent failure, which would pause the connector for good.
func (s *Syncer) accountFailure(ctx context.Context, c *model.Connector, kind connector.Kind, err error) error {
	var broken *ports.AccountBroken
	switch {
	case errors.As(err, &broken) && c.Account.Broken == nil:
		broke, berr := s.DB.BreakConnectorAccount(ctx, c.WorkspaceID, c.ID, c.Account.Generation, broken.Reason)
		if berr != nil {
			return retryable(fmt.Errorf("record the broken account of connector %s: %w", c.ID, berr))
		}
		if !broke {
			return &Failure{Message: kind.DisplayName() + " was signed in again during the sync; Helix will retry", Err: err}
		}
		CountAccountBreak(broken.Reason)
		log.From(ctx).Warn("a signed-in connector's account broke", "workspace", c.WorkspaceID, "connector", c.ID, "kind", c.Kind,
			"user", c.Account.UserID, "account", c.Account.ID, "reason", broken.Reason, "generation", c.Account.Generation)
		fallthrough
	case errors.As(err, &broken):
		return &Failure{Message: AccountBrokenMessage(kind.DisplayName(), broken.Reason), Permanent: true, Err: err}
	case errors.Is(err, ports.ErrAccountsUnavailable):
		return &Failure{Message: "signing in to " + kind.DisplayName() + " is unavailable right now; Helix will retry", Err: err}
	}
	return retryable(err)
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

// readMode decides between reading changes and reading in full. A sync reads
// in full when asked to, when the connector has no cursor or no table can be
// followed under the plan, when a followed table is new or predates digests
// (the cursor may not cover it: Start does), when a followed table's primary
// key changed (a merge matches rows by the stored key), and when a pushed
// kind's followed table was never read in full (its full read needs the
// Source its Start returns). A followed table whose reconcile is due keeps
// the sync a change read, which reads that table in full (reconcileDue),
// as it reads every table it doesn't follow, new ones included.
func (s *Syncer) readMode(sync *model.ConnectorSync, c *model.Connector, plan *foundryplan.Plan, tables []connector.Table,
	previous map[string]*model.ConnectorTable, followed map[string]bool, pushed bool) model.ConnectorSyncMode {
	// Tries alone (connector.FullReadTry) say nothing of where a change read starts.
	if sync.Mode == model.ConnectorSyncFull || connector.KeepOpenGaps(connector.KeepFullReadFloors(connector.KeepFullReadTries(connector.KeepFullReadResume(c.ChangeCursor, nil), nil), nil), nil) == nil || plan.Sync.ReconcileEvery <= 0 && !pushed {
		return model.ConnectorSyncFull
	}
	anyFollowed := false
	for _, t := range tables {
		if !followed[t.Name] {
			continue
		}
		anyFollowed = true
		p := previous[t.Name]
		if p == nil || p.ContentDigest == nil || pushed && p.ReconciledAt == nil {
			return model.ConnectorSyncFull
		}
		if len(t.PrimaryKey) > 0 && !slices.Equal(t.PrimaryKey, prevKey(p)) {
			return model.ConnectorSyncFull
		}
	}
	if !anyFollowed {
		return model.ConnectorSyncFull
	}
	return model.ConnectorSyncChanges
}

// logReconcileFactor stretches the reconcile of a table its database's log
// follows: the log carries its deletes and truncates, so its full read is a
// safety net for what the log can't say, not how deletes arrive.
const logReconcileFactor = 7

// reconcileDue reports a followed table that a change read reads in full,
// after the change read and with the tables it Resets: one never read in
// full or owed a reconcile (ReconciledAt nil: failTable, shortTable), or
// whose last full read was reconcileAfter ago, every apart
// (logReconcileFactor times that for log capture). The full read is what
// catches deletes and edits a change read can't see. Each table is due on
// its own, so a reconcile that outlasts an attempt finishes across attempts
// and syncs: a table one published is no longer due. A pushed kind's rows
// change nowhere a change read misses, so its tables never are: one never
// read in full makes the sync read in full (readMode), since only Start
// gives its full read the Source it needs.
func (s *Syncer) reconcileDue(connectorID string, p *model.ConnectorTable, capture connector.Capture, every time.Duration, pushed bool) bool {
	if pushed {
		return false
	}
	if p == nil || p.ReconciledAt == nil {
		return true
	}
	if every <= 0 {
		return false
	}
	if capture == connector.CaptureLog {
		every *= logReconcileFactor
	}
	return !s.now().Before(p.ReconciledAt.Add(reconcileAfter(every, connectorID, p.TableName)))
}

// reconcileAfter is how long after its last full read a table is due
// again: every, less up to a quarter of it picked by the connector and
// table, so the tables one full read reconciled together come due at
// different syncs, and none waits longer than every.
func reconcileAfter(every time.Duration, connectorID, table string) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(connectorID + "\x00" + table)) // a hash.Hash never fails to write
	// FNV's high bits barely move with a name's last byte; a prime modulus
	// spreads every bit.
	const steps = 1_000_003
	return every - time.Duration(float64(every/4)*float64(h.Sum64()%steps)/steps)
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
	// prior is the connector's cursor before a full read, under generation,
	// and resumed the followed tables an earlier attempt read, kept now.
	prior      json.RawMessage
	generation int
	resumed    map[string]bool
	// spacer is the kind when it spaces its tables' full reads and the plan
	// follows changes, else nil. tried are the full reads that failed as the
	// connector's cursor keeps them, and tries those the next cursor keeps:
	// this attempt's failures, and those that still wait (waits).
	spacer       connector.FullReadSpacer
	tried, tries map[string]connector.FullReadTry
	// progress records that the source gives rows, through every row writer.
	progress *progress
}

// tableFailure is why one table fails a sync alone: it is over a limit, or
// the source can no longer read it. The other tables go on (failTable).
type tableFailure struct {
	table, message string
	cause          tableCause
	err            error
}

// tableCause is how a table failed alone, which says what its reconcile
// becomes (failTable).
type tableCause int

const (
	// tableUnreadable is a table the source can no longer read.
	tableUnreadable tableCause = iota
	// tableOverInFull is a full read that stopped at a limit.
	tableOverInFull
	// tableOverInMerge is a merge of changes that went over a limit, or one
	// the stored rows can't take (otherScope).
	tableOverInMerge
)

func (f *tableFailure) Error() string { return f.message }
func (f *tableFailure) Unwrap() error { return f.err }

// passing reports a failure of this read rather than of the table
// (connector.TableLimitError.Passing).
func (f *tableFailure) passing() bool {
	var limit *connector.TableLimitError
	return errors.As(f.err, &limit) && limit.Passing
}

// soonAgain is how soon a table whose full reads are spaced is read again
// after a failure that may pass.
const soonAgain = time.Hour

// unpublishedEvery spaces the reads of a table the kind doesn't space, whose
// first read got no part of it (connector.FullReadGap).
const unpublishedEvery = 24 * time.Hour

// spaced reports a table whose full reads are apart: the kind spaces them,
// or none got any part of it yet.
func (r *run) spaced(table string) bool {
	_, tried := r.tried[table]
	return r.spacer != nil && (r.spacer.FullReadEvery(table) > 0 || tried && r.previous[table] == nil)
}

// waits reports a table whose next full read, which the kind spaces
// (connector.FullReadSpacer), isn't due, and leaves it as it is: with its
// snapshot, or without one if it never synced. A read that failed
// (failTable) counts as one that worked, except that the first of a run of
// failures is tried again soonAgain when it may pass. None waits in a sync
// asked to read in full, as after the connection's settings change. A table
// with a coverage floor (connector.FullReadFloor) that waits after a failure
// still misses the periods it was to read, so the sync reports it as a gap.
func (r *run) waits(table string) bool {
	if r.spacer == nil || r.sync.Mode == model.ConnectorSyncFull {
		return false
	}
	every, p := r.spacer.FullReadEvery(table), r.previous[table]
	try, tried := r.tried[table]
	last := try.At
	if every == 0 && r.spaced(table) {
		every = unpublishedEvery
	}
	switch {
	case tried && try.Soon:
		every = min(every, soonAgain)
	case !tried && (p == nil || p.ReconciledAt == nil):
		return false
	case !tried:
		last = *p.ReconciledAt
	}
	if r.s.now().Sub(last) >= every {
		return false
	}
	if tried {
		r.tries[table] = try
		if !r.floors[table].IsZero() {
			r.gaps = append(r.gaps, fmt.Sprintf("table %s: its last full read failed; it is read again after %s",
				table, last.Add(every).UTC().Format(time.RFC3339)))
		}
	}
	if p != nil {
		r.keep(p)
	}
	return true
}

// failTable records that a table failed this attempt alone and keeps its
// snapshot, if it has one, so it is neither dropped nor emptied. The
// cursor the sync stores may be past what that snapshot holds, so a table
// the source can't read owes a reconcile: the first sync that can read it
// reads it in full (reconcileDue, readMode). A followed table over a
// limit is read in full again no more than once a reconcile interval,
// since each full read would stop at the limit again (a table no change
// read follows is read in full, up to the limit, on every sync, unless the
// kind spaces its full reads: then the cursor keeps this one too, waits):
//   - a full read that stopped at the limit records that read
//     (reconciled_at, after the snapshot's synced_at: overLimit), so its
//     next is a reconcile interval away, and a pushed table, never
//     reconciled, isn't read in full again;
//   - changes that took the table over the limit owe a reconcile, which
//     says whether it still is, unless its last full read already stopped
//     at the limit: its snapshot then waits for that interval, missing
//     what changed meanwhile, as it misses what is past the limit. A
//     pushed table has no interval: the first merge that fits again owes
//     it a reconcile (mergeTable), which reads those changes back.
//
// A followed table with no snapshot can't fail alone: nothing stored would
// say the cursor covers it, so every later sync would read the whole
// connector in full (readMode). It fails the sync for good, as every table
// failing does, until the owner changes the connection. One whose full reads
// the kind spaces isn't followed until it has a snapshot, so it can.
func (r *run) failTable(ctx context.Context, f *tableFailure) error {
	if slices.ContainsFunc(r.failed, func(g *tableFailure) bool { return g.table == f.table }) {
		return nil
	}
	r.failed = append(r.failed, f)
	p := r.previous[f.table]
	if p == nil && r.followed[f.table] {
		failure := r.tablesFailure(true)
		failure.Permanent = !f.passing()
		return failure
	}
	if f.cause == tableOverInFull && !r.followed[f.table] && r.spaced(f.table) {
		r.tries[f.table] = connector.FullReadTry{At: r.s.now(), Soon: f.passing() && !r.tried[f.table].Soon}
	}
	log.From(ctx).Warn("a table failed the sync alone; the other tables go on", "connector", r.sync.ConnectorID,
		"sync", r.sync.ID, "table", f.table, "reason", f.message, "err", f.err)
	if p == nil {
		return nil
	}
	r.keep(p)
	var at *time.Time
	switch {
	case f.cause == tableOverInFull:
		now := r.s.now()
		at = &now
	case f.cause == tableOverInMerge && overLimit(p):
		return nil
	}
	if err := r.s.DB.SetConnectorTableReconciled(ctx, r.sync.ConnectorID, f.table, r.sync.ID, at, leaseOwner(r.sync)); err != nil {
		return published(err, "set table "+f.table+"'s reconcile")
	}
	return nil
}

// otherScope reports a stored table whose rows were last read in full under
// other settings than today's (connector.WindowReader.Scope).
func (r *run) otherScope(table string) bool {
	p := r.previous[table]
	return p != nil && p.SourceScope != r.scopes[table]
}

// failOtherScope fails alone a table whose stored rows can't take the days
// just read (otherScope).
func (r *run) failOtherScope(ctx context.Context, table string) error {
	return r.failTable(ctx, &tableFailure{table: table, cause: tableOverInMerge, message: fmt.Sprintf(
		"table %s wasn't updated: its stored days may be of other settings, which only a sync in full replaces", table)})
}

// overLimit reports a stored table whose last full read stopped at a limit
// (failTable) and that no sync has written since: every write of a
// snapshot stamps reconciled_at no later than synced_at.
func overLimit(p *model.ConnectorTable) bool {
	return p.ReconciledAt != nil && p.ReconciledAt.After(p.SyncedAt)
}

// tablesFailure is the sync's failure once tables failed alone, naming
// each: for good when they are every table in scope and none may pass, which
// nothing but the owner can change, retried when one may, else TablesFailed.
func (r *run) tablesFailure(every bool) *Failure {
	messages, errs := make([]string, len(r.failed)), make([]error, len(r.failed))
	for i, f := range r.failed {
		messages[i], errs[i] = f.message, f
	}
	message := strings.Join(messages, "; ")
	if every {
		return &Failure{Message: message, Permanent: !slices.ContainsFunc(r.failed, (*tableFailure).passing), Err: errors.Join(errs...)}
	}
	return &Failure{Message: message + "; the other tables synced", TablesFailed: true, Err: errors.Join(errs...)}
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

// done reports a table this sync already wrote on an earlier attempt, which
// is not read again. A followed table is read again, since this attempt's
// cursor is later than the one the earlier attempt read up to, unless the
// read resumes at that attempt's cursor (resume). A table of a read at one snapshot
// of its source is kept too, though it shows the earlier attempt's moment
// rather than the rest's (readTables).
func (r *run) done(table string, followed bool) bool {
	if p := r.previous[table]; (!followed || r.resumed[table]) && p != nil && p.SyncID == r.sync.ID {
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

// readFull reads every table in full. When the kind can follow some of
// them, the cursor is taken first, so every change made during the read is
// read again next time; it is stored once every table is in. A spaced table
// whose last read failed waits all the same, and so does any spaced table
// when none is followed, since every scheduled sync is then a full read
// (waits).
func (r *run) readFull(ctx context.Context, reader connector.ChangeReader, tables []connector.Table, followed map[string]bool) (json.RawMessage, error) {
	var cursor json.RawMessage
	none := !slices.ContainsFunc(tables, func(t connector.Table) bool { return followed[t.Name] })
	tables = slices.DeleteFunc(slices.Clone(tables), func(t connector.Table) bool {
		_, tried := r.tried[t.Name]
		return (tried || none) && r.waits(t.Name)
	})
	src := r.src
	var follow []connector.Table
	for _, t := range tables {
		if followed[t.Name] {
			follow = append(follow, t)
		}
	}
	if len(follow) > 0 {
		start, err := reader.Start(ctx, r.src, follow)
		if err != nil {
			return nil, classify(err)
		}
		if start.Close != nil {
			defer start.Close()
		}
		cursor = start.Cursor
		if start.Source != nil {
			src = *start.Source
		}
		if resumer, ok := r.kind.(connector.FullReadResumer); ok {
			if cursor, err = r.resume(ctx, resumer, follow, cursor); err != nil {
				return nil, err
			}
		}
	}
	bounds, err := r.startUnpublished(ctx, reader, tables)
	if err != nil {
		return nil, err
	}
	if err := r.readTables(ctx, src, tables, followed); err != nil {
		return nil, err
	}
	return r.followPublished(cursor, bounds)
}

// resume takes up an earlier attempt's full read: it marks the followed
// tables that attempt read as kept and returns its cursor. With none to keep,
// it records this attempt's cursor fresh for a retry and returns it.
func (r *run) resume(ctx context.Context, kind connector.FullReadResumer, follow []connector.Table, fresh json.RawMessage) (json.RawMessage, error) {
	if saved := connector.FullReadResumeOf(r.prior); saved != nil && saved.SyncID == r.sync.ID {
		r.resumed = map[string]bool{}
		for _, t := range follow {
			p := r.previous[t.Name]
			// reconciled since the read started: read in full by it
			if p != nil && p.SyncID == r.sync.ID && p.ReconciledAt != nil && !p.ReconciledAt.Before(saved.At) &&
				!overLimit(p) && kind.KeepsFullRead(saved.Cursor, fresh, t.Name) {
				r.resumed[t.Name] = true
			}
		}
		if len(r.resumed) > 0 {
			return saved.Cursor, nil
		}
	}
	next := connector.KeepFullReadResume(r.prior, &connector.FullReadResume{SyncID: r.sync.ID,
		At: r.s.now().UTC().Truncate(time.Microsecond), Cursor: fresh})
	if err := r.s.DB.UpdateConnectorCursor(ctx, r.sync.ConnectorID, r.generation, next, r.sync.ID, leaseOwner(r.sync)); err != nil {
		return nil, published(err, "record the full read")
	}
	r.prior = next
	return fresh, nil
}

// readTables reads tables in full, one at a time, or all in one pass for a
// PassKind. A table an earlier attempt of this sync wrote is not read again
// (done); a pass still reads it, into writers that discard it.
//
// A SnapshotKind reads two or more tables at one snapshot of its source, so
// they agree with each other. A retry keeps the tables an earlier attempt
// wrote, which show another moment, so a read longer than one attempt still
// finishes across attempts, and reads the rest a table at a time. A source
// that takes no snapshot is read as before, a table at a moment of its own.
// The log and helix_foundry_sync_source_snapshots_total say which of these a
// finished read was.
func (r *run) readTables(ctx context.Context, src connector.Source, tables []connector.Table, followed map[string]bool) (err error) {
	if pass, ok := r.kind.(connector.PassKind); ok {
		return r.passTables(ctx, pass, src, tables, followed)
	}
	todo := slices.DeleteFunc(slices.Clone(tables), func(t connector.Table) bool { return r.done(t.Name, followed[t.Name]) })
	if snapshots, ok := r.kind.(connector.SnapshotKind); ok && len(tables) > 1 {
		var snap connector.SourceSnapshot
		outcome := "resumed"
		switch {
		case len(todo) < len(tables):
			log.From(ctx).Warn("a retry keeps the tables an earlier attempt wrote: they show another moment than the rest",
				"connector", r.sync.ConnectorID, "kept", len(tables)-len(todo))
		default:
			var serr error
			if snap, serr = snapshots.SourceSnapshot(ctx, src); serr != nil {
				outcome = "unavailable"
				log.From(ctx).Warn("the source took no snapshot: each table is read at a moment of its own",
					"connector", r.sync.ConnectorID, "err", serr)
			} else {
				src, outcome = snap.Source, "one"
			}
		}
		defer func() {
			if snap.Close != nil {
				snap.Close()
			}
			if err == nil {
				sourceSnapshots.WithLabelValues(r.kind.Name(), outcome).Inc()
			}
		}()
	}
	done := len(tables) - len(todo)
	for _, table := range todo {
		r.progress.update(func(st *model.ConnectorSyncState) {
			st.TablesTotal, st.TablesDone, st.CurrentTable = len(tables), done, table.Name
		})
		if err := r.fullTable(ctx, src, table); err != nil {
			return err
		}
		done++
	}
	r.progress.update(func(st *model.ConnectorSyncState) { st.TablesDone, st.CurrentTable = done, "" })
	return nil
}

// passTables reads tables in one SyncPass, then publishes each in turn. A
// table over a limit stops the pass (its passWriter returns the limit), so
// nothing past the limit is read: it fails alone (failTable), and a pass
// that stopped short reads the rest again without it.
func (r *run) passTables(ctx context.Context, pass connector.PassKind, src connector.Source, tables []connector.Table,
	followed map[string]bool) error {
	rows := map[string]connector.RowWriter{}
	var read []connector.Table
	for _, table := range tables {
		if r.done(table.Name, followed[table.Name]) {
			rows[table.Name] = discard{r.progress}
			if err := r.docs.begin(ctx, table.Name, discarding); err != nil {
				return err
			}
			continue
		}
		read = append(read, table)
	}
	total, done := len(tables), len(tables)-len(read)
	tablesDone := func() {
		r.progress.update(func(st *model.ConnectorSyncState) { st.TablesTotal, st.TablesDone = total, done })
	}
	tablesDone()
	var open []*snapshot.Writer
	defer func() {
		for _, w := range open {
			_ = w.Close() // best-effort: removes the temp file
		}
	}()
	// Each pass that goes round again reads one table fewer than the last. A
	// table the kind gives up on by itself (connector.TableFailer) leaves the
	// pass whole, so nothing is read twice for it.
	for len(read) > 0 {
		writers := map[string]*passWriter{}
		for _, table := range read {
			w, err := snapshot.NewWriter(r.s.TempDir, r.s.MaxRows, r.s.MaxBytes)
			if err != nil {
				return retryable(err)
			}
			open = append(open, w)
			writers[table.Name] = &passWriter{Writer: w, table: table.Name, key: table.PrimaryKey, progress: r.progress}
			if table.Learned {
				writers[table.Name].keptColumns = map[string]bool{}
			}
			rows[table.Name] = writers[table.Name]
			if err := r.docs.begin(ctx, table.Name, readingFull); err != nil {
				return err
			}
		}
		written, err := pass.SyncPass(ctx, src, tables, rows, r.docs)
		var over []string
		for _, table := range read {
			// The writer that hit a limit names the table that went over it.
			if limit := r.limitFailure(table.Name, writers[table.Name].err, tableOverInFull); limit != nil && r.docs.err == nil {
				if err := r.failTable(ctx, limit); err != nil {
					return err
				}
				over = append(over, table.Name)
				done++
				tablesDone()
			}
		}
		failed := func(t connector.Table) bool { return slices.Contains(over, t.Name) }
		read = slices.DeleteFunc(read, failed)
		if len(over) > 0 && err != nil {
			tables = slices.DeleteFunc(slices.Clone(tables), failed)
			for _, name := range over {
				delete(rows, name)
			}
			continue
		}
		if err := r.readFailure(err); err != nil {
			return err
		}
		for _, table := range read {
			got := table
			if i := slices.IndexFunc(written, func(t connector.Table) bool { return t.Name == table.Name }); i >= 0 {
				got = written[i]
			}
			if err := r.publishFull(ctx, table, got, writers[table.Name]); err != nil {
				return err
			}
			if why := writers[table.Name].short; why != "" {
				if err := r.shortTable(ctx, table.Name, why); err != nil {
					return err
				}
			}
			done++
			tablesDone()
		}
		return nil
	}
	return nil
}

// shortTable records that the source counts more rows of a table than the
// full read just published (connector.Shortfaller). The cursor the sync
// stores is past the rows it missed, which no change read would then bring,
// so the table owes a reconcile: the next sync reads it in full. A read that
// was itself owed so (reconciled_at nil before it) owes none, and the next
// waits a reconcile interval: a source whose count never agrees has each
// table read in full at most twice an interval, not at every sync.
func (r *run) shortTable(ctx context.Context, table, why string) error {
	if !slices.Contains(r.short, why) {
		r.short = append(r.short, why)
	}
	if p := r.previous[table]; p != nil && p.ReconciledAt == nil {
		return nil
	}
	if err := r.s.DB.SetConnectorTableReconciled(ctx, r.sync.ConnectorID, table, r.sync.ID, nil, leaseOwner(r.sync)); err != nil {
		return published(err, "owe table "+table+" a reconcile")
	}
	return nil
}

// passWriter is a table's snapshot in a full read, keeping the error that
// stopped it, so a limit names its table, and what of its stored rows the
// kind keeps (connector.RowKeeper, connector.UnwrittenKeeper), which
// publishFull copies in.
type passWriter struct {
	holdFloor func(time.Time) (time.Time, error)
	*snapshot.Writer
	table string
	err   error
	kept  []snapshot.Where
	short string
	// key is the table's key. written, set once the kind keeps the stored
	// rows its read leaves out, holds the keys of the rows it wrote.
	key     []string
	written map[[16]byte]struct{}
	// before and its columns keep only the unwritten rows one of whose
	// columns holds a time before it (KeepUnwrittenBefore); parent and its
	// column only those whose column holds the key of a row parent kept
	// (KeepUnwrittenOf).
	before        time.Time
	beforeColumns []string
	parent        *passWriter
	parentColumn  string
	// keepAll keeps every unwritten row where neither narrows them
	// (KeepUnwritten); unread keeps those of a part the source refused
	// (KeepUnread), beside the rest, and gaps are those parts.
	keepAll bool
	unread  func(map[string]json.RawMessage) bool
	gaps    []connector.ReadGap
	// keptKeys are the keys of the stored rows keepRows kept, once it ran
	// (keptDone, with its error keptErr): the rows a child table keeps by.
	keptKeys map[[16]byte]struct{}
	keptDone bool
	keptErr  error
	// keptColumns are the columns of those rows, for a table whose columns
	// are known only from its rows (connector.Table.Learned); nil for others.
	keptColumns map[string]bool
	// progress notes each row the source gave (run.progress).
	progress *progress
}

// Short keeps what the source counts beyond this read (connector.Shortfaller).
func (w *passWriter) Short(why string) { w.short = why }

// FailTable stops this table alone, as a limit does (connector.TableFailer):
// limitFailure reads err once the pass ends. A writer that already met a
// limit fails by that one; one that failed otherwise, such as on a full
// disk, fails the pass.
func (w *passWriter) FailTable(why *connector.TableLimitError) error {
	if w.err == nil {
		w.err = why
	}
	var limit *connector.TableLimitError
	if errors.As(w.err, &limit) || errors.Is(w.err, snapshot.ErrRowLimit) || errors.Is(w.err, snapshot.ErrByteLimit) {
		return nil
	}
	return w.err
}

func (w *passWriter) KeepWhere(column string, value any) error {
	w.kept = append(w.kept, snapshot.Where{Column: column, Value: value})
	return nil
}

// KeepUnwritten is asked for before the read writes a row of a keyed
// table: the keys of every row it writes are noted from then on.
func (w *passWriter) KeepUnwritten() error {
	w.keepAll = true
	return w.noteWritten()
}

// KeepUnread keeps the stored rows the read leaves out that unread says are
// of a part it could not read.
func (w *passWriter) KeepUnread(unread func(map[string]json.RawMessage) bool) error {
	w.unread = unread
	return w.noteWritten()
}

// Unread reports a part the read could not get (connector.UnreadKeeper).
func (w *passWriter) Unread(gap connector.ReadGap) { w.gaps = append(w.gaps, gap) }

func (w *passWriter) noteWritten() error {
	switch {
	case len(w.key) == 0:
		return errors.New("syncer: only a keyed table keeps the stored rows its read leaves out")
	case w.Rows() > 0 && w.written == nil:
		return errors.New("syncer: a read keeps the stored rows it leaves out before it writes a row")
	case w.written == nil:
		w.written = map[[16]byte]struct{}{}
	}
	return nil
}

// KeepUnwrittenBefore keeps the stored rows the read leaves out whose
// columns hold a time before at: those of a window the source no longer
// shows.
func (w *passWriter) KeepUnwrittenBefore(at time.Time, columns ...string) error {
	if len(columns) == 0 || at.IsZero() {
		return errors.New("syncer: a window to keep the stored rows before needs a time and a column")
	}
	if err := w.KeepUnwritten(); err != nil {
		return err
	}
	w.before, w.beforeColumns = at, columns
	return nil
}

// KeepUnwrittenOf keeps the stored rows the read leaves out whose column
// holds the key of a row parent keeps; with no parent of this pass, every
// row the read leaves out, as KeepUnwritten.
func (w *passWriter) KeepUnwrittenOf(parent connector.RowWriter, column string) error {
	if err := w.KeepUnwritten(); err != nil {
		return err
	}
	p, ok := parent.(*passWriter)
	switch {
	case !ok || p == nil:
		return nil
	case len(p.key) != 1:
		return fmt.Errorf("syncer: %s keeps its rows by %s, whose key isn't one column", w.table, p.table)
	case p.written == nil:
		return fmt.Errorf("syncer: %s keeps its rows by %s, which keeps none of its own", w.table, p.table)
	}
	w.parent, w.parentColumn = p, column
	return nil
}

func (w *passWriter) Write(row map[string]any) error {
	w.progress.read()
	if w.written != nil {
		k, err := snapshot.KeyHash(w.key, row)
		if err != nil {
			return w.keep(err)
		}
		w.written[k] = struct{}{}
	}
	return w.keep(w.Writer.Write(row))
}

func (w *passWriter) WriteJSON(row []byte) error {
	w.progress.read()
	if w.written != nil {
		k, err := snapshot.LineKey(row, w.key)
		if err != nil {
			return w.keep(err)
		}
		w.written[k] = struct{}{}
	}
	return w.keep(w.Writer.WriteJSON(row))
}

func (w *passWriter) keep(err error) error {
	if w.err == nil {
		w.err = err
	}
	return err
}

// discard takes the rows of a table a pass reads that an earlier attempt
// of the sync already published: read from the source all the same.
type discard struct{ progress *progress }

func (d discard) Write(map[string]any) error { d.progress.read(); return nil }
func (d discard) WriteJSON([]byte) error     { d.progress.read(); return nil }

// FailTable drops nothing: the table is already published.
func (d discard) FailTable(*connector.TableLimitError) error { return nil }

// readChanges reads every followed table's changes in one pass, merges each
// into its snapshot, and reads in full the tables the kind can't follow or
// asked to reset, and those whose reconcile is due. A table the kind spaces
// the full reads of stays as it is until its next is due (waits). Reading a
// table in full after the change read is safe: the next change read starts
// at or before the full read's moment, and reading a change twice changes
// nothing.
func (r *run) readChanges(ctx context.Context, reader connector.ChangeReader, tables []connector.Table,
	followed, reconcile map[string]bool, cursor json.RawMessage) (json.RawMessage, error) {
	var follow []connector.Table
	for _, t := range tables {
		if !followed[t.Name] {
			continue
		}
		// A sync's discovery may list a table without its schema; the change read gets the stored one.
		if p := r.previous[t.Name]; p != nil && len(t.Columns) == 0 {
			_ = json.Unmarshal(p.Columns, &t.Columns) // written by jsonArray, always an array
			t.PrimaryKey = prevKey(p)
		}
		follow = append(follow, t)
	}
	for _, t := range follow {
		if err := r.docs.begin(ctx, t.Name, readingChanges); err != nil {
			return nil, err
		}
	}
	w := &changeSets{DocumentWriter: r.docs, progress: r.progress, dir: r.s.TempDir, sets: map[string]*snapshot.ChangeSet{}, resets: map[string]bool{},
		columns: map[string][]connector.Column{}}
	defer w.close()
	next, err := reader.Changes(ctx, r.src, follow, cursor, w)
	for _, table := range follow {
		for _, gap := range w.gaps[table.Name] {
			if gap.Start.IsZero() {
				r.gaps = append(r.gaps, fmt.Sprintf("table %s: %s", table.Name, gap.Reason))
			}
		}
	}

	if r.docs.err != nil {
		return nil, r.docs.err
	}
	if errors.Is(err, connector.ErrCursorExpired) {
		return nil, err
	}
	if err != nil {
		return nil, classify(err)
	}
	if w.err != nil {
		return nil, retryable(fmt.Errorf("spool changes: %w", w.err))
	}
	// The tables read in full go last, together: a PassKind reads them in one pass.
	var full []connector.Table
	for _, table := range tables {
		set := w.sets[table.Name]
		switch {
		case !followed[table.Name] && r.waits(table.Name):
		// A spaced table's full read that just failed isn't repeated for a
		// Reset at every sync: its snapshot waits for the reconcile (failTable).
		case w.resets[table.Name] && !reconcile[table.Name] && r.spacer != nil && r.spacer.FullReadEvery(table.Name) > 0 && overLimit(r.previous[table.Name]):
			r.keep(r.previous[table.Name])
			err = r.docs.finish(ctx, table.Name, nil, nil)
		case !followed[table.Name] || w.resets[table.Name] || reconcile[table.Name]:
			full = append(full, table)
		case r.otherScope(table.Name):
			err = r.failOtherScope(ctx, table.Name)
		case set == nil || set.Empty():
			r.keep(r.previous[table.Name])
			err = r.docs.finish(ctx, table.Name, nil, nil)
		case len(prevKey(r.previous[table.Name])) == 0:
			// A keyless table's rows can't merge by key (connector.KeylessFollower).
			full = append(full, table)
		default:
			err = r.mergeTable(ctx, table, set, w.columns[table.Name])
		}
		if err != nil {
			return nil, err
		}
		if followed[table.Name] && !w.resets[table.Name] {
			dropped := slices.ContainsFunc(full, func(t connector.Table) bool { return t.Name == table.Name }) ||
				slices.ContainsFunc(r.failed, func(f *tableFailure) bool { return f.table == table.Name })
			r.changeGaps(table.Name, w, !dropped)
		}
	}
	bounds, err := r.startUnpublished(ctx, reader, full)
	if err != nil {
		return nil, err
	}
	if err := r.readTables(ctx, r.src, full, followed); err != nil {
		return nil, err
	}
	if next, err = r.followPublished(next, bounds); err != nil {
		return nil, err
	}
	// A reset table's read replaced no changes: none were read.
	r.partial = slices.DeleteFunc(r.partial, func(table string) bool { return w.resets[table] })
	return next, nil
}

// changeGaps updates table's open gaps by its change read: those from where
// it read on are the ones it reports now. Changes that weren't merged fill
// none. A full read of the table later in the sync has the last word once it
// publishes (fullTable).
func (r *run) changeGaps(table string, w *changeSets, merged bool) {
	if from, ok := w.read[table]; ok && merged {
		r.setOpen(table, slices.DeleteFunc(slices.Clone(r.open[table]), func(g connector.ReadGap) bool { return !g.Start.IsZero() && !g.Start.Before(from) }))
	}
	r.addOpen(table, slices.DeleteFunc(slices.Clone(w.gaps[table]), func(g connector.ReadGap) bool { return g.Start.IsZero() }))
}

// addOpen adds gaps to table's open ones, listing no period twice: gaps
// replace the open ones they cover, and one an open one covers adds nothing.
func (r *run) addOpen(table string, gaps []connector.ReadGap) {
	open := slices.DeleteFunc(slices.Clone(r.open[table]), func(g connector.ReadGap) bool { return gapCovered(g, gaps) })
	added := slices.DeleteFunc(slices.Clone(gaps), func(g connector.ReadGap) bool { return gapCovered(g, open) })
	r.setOpen(table, append(open, added...))
}

// gapCovered reports whether gaps together span gap's period, or, when it
// names none, whether one of them names none either.
func gapCovered(gap connector.ReadGap, gaps []connector.ReadGap) bool {
	if gap.Start.IsZero() {
		return slices.ContainsFunc(gaps, func(g connector.ReadGap) bool { return g.Start.IsZero() })
	}
	to := gap.Start
	for _, g := range slices.SortedFunc(slices.Values(gaps), func(a, b connector.ReadGap) int { return a.Start.Compare(b.Start) }) {
		if !g.Start.IsZero() && !g.Start.After(to) && g.End.After(to) {
			to = g.End
		}
	}
	return !to.Before(gap.End)
}

// startUnpublished is the cursor changes of the tables among full that the
// kind follows, but this sync doesn't since none is published yet
// (r.unpublished), begin from; taken before they are read in full.
func (r *run) startUnpublished(ctx context.Context, reader connector.ChangeReader, full []connector.Table) (json.RawMessage, error) {
	first := slices.DeleteFunc(slices.Clone(full), func(t connector.Table) bool { return !r.unpublished[t.Name] })
	if _, ok := r.kind.(connector.FullReadGapCursor); !ok || len(first) == 0 {
		return nil, nil
	}
	start, err := reader.Start(ctx, r.src, first)
	if err != nil {
		return nil, classify(err)
	}
	if start.Close != nil {
		start.Close() // these are read from the source itself
	}
	return start.Cursor, nil
}

// followPublished is cursor following from bounds (startUnpublished) the
// tables published since, so the next sync doesn't read them in full again.
// With no cursor, as when the sync follows no other table, it is bounds
// without the tables still unpublished.
func (r *run) followPublished(cursor, bounds json.RawMessage) (json.RawMessage, error) {
	if bounds == nil {
		return cursor, nil
	}
	var published, rest []string
	for table, unpublished := range r.unpublished {
		switch {
		case !unpublished:
		case slices.Contains(r.synced, table):
			published = append(published, table)
		default:
			rest = append(rest, table)
		}
	}
	if len(published) == 0 {
		return cursor, nil
	}
	kind := r.kind.(connector.FullReadGapCursor)
	var next json.RawMessage
	var err error
	if cursor == nil {
		next, err = kind.WithoutFullReadCoverage(bounds, rest)
	} else {
		next, err = kind.WithPriorBounds(cursor, bounds, published)
	}
	if err != nil {
		return nil, retryable(fmt.Errorf("follow the tables first published: %w", err))
	}
	return next, nil
}

func (r *run) setOpen(table string, gaps []connector.ReadGap) {
	if len(gaps) == 0 {
		delete(r.open, table)
		return
	}
	r.open[table] = gaps
}

// checkpointOpen stores the open gaps before the sync's cursor is, so a
// retry that keeps a table this attempt wrote still knows them.
func (r *run) checkpointOpen(ctx context.Context) error {
	next := connector.KeepOpenGaps(r.prior, r.open)
	if err := r.s.DB.UpdateConnectorCursor(ctx, r.sync.ConnectorID, r.generation, next, r.sync.ID, leaseOwner(r.sync)); err != nil {
		return published(err, "checkpoint the open gaps")
	}
	r.prior = next
	return nil
}

// readWindow reads the sync's days again of the stored daily tables and
// merges them: every other row and table stays, as does the change cursor.
// A report stored under other settings fails alone (failOtherScope).
func (r *run) readWindow(ctx context.Context, tables []connector.Table, plan *foundryplan.Plan, res Result) (Result, error) {
	reader, ok := r.kind.(connector.WindowReader)
	from, ferr := time.Parse(time.DateOnly, r.sync.WindowStart)
	to, terr := time.Parse(time.DateOnly, r.sync.WindowEnd)
	if !ok || ferr != nil || terr != nil {
		return res, &Failure{Message: "this source can't sync that window of days", Permanent: true}
	}
	var read []connector.Table
	var other []string
	for _, t := range tables {
		p := r.previous[t.Name]
		if p == nil || !reader.Windows(t.Name) {
			continue
		}
		if r.otherScope(t.Name) {
			other = append(other, t.Name)
			continue
		}
		if len(t.Columns) == 0 {
			_ = json.Unmarshal(p.Columns, &t.Columns) // written by jsonArray, always an array
			t.PrimaryKey = prevKey(p)
		}
		read = append(read, t)
	}
	switch {
	case len(read) == 0 && len(other) > 0:
		return res, &Failure{Message: "sync the connection in full first: its stored days may be of other settings", Permanent: true}
	case len(read) == 0:
		return res, &Failure{Message: "no daily report has synced yet: sync the connection in full first", Permanent: true}
	}
	for _, table := range other {
		if err := r.failOtherScope(ctx, table); err != nil {
			return r.result(res), err
		}
	}
	w := &changeSets{DocumentWriter: r.docs, progress: r.progress, dir: r.s.TempDir, sets: map[string]*snapshot.ChangeSet{}, resets: map[string]bool{},
		columns: map[string][]connector.Column{}}
	defer w.close()
	if err := reader.Window(ctx, r.src, read, from, to, w); err != nil {
		return r.result(res), classify(err)
	}
	if w.err != nil {
		return r.result(res), retryable(fmt.Errorf("spool changes: %w", w.err))
	}
	for _, table := range read {
		if set := w.sets[table.Name]; set == nil || set.Empty() {
			r.keep(r.previous[table.Name])
		} else if err := r.mergeTable(ctx, table, set, w.columns[table.Name]); err != nil {
			return r.result(res), err
		}
	}
	res = r.result(res)
	res.Mode = model.ConnectorSyncChanges
	if len(res.Changed) > 0 && r.s.Refresh != nil {
		if err := r.s.Refresh.OweFoundryRefreshes(ctx, r.sync.WorkspaceID, r.sync.ConnectorID, r.sync.ID, res.Changed, plan.Sync.RefreshEvery); err != nil {
			return res, retryable(fmt.Errorf("mark graph refreshes: %w", err))
		}
	}
	if len(r.failed) > 0 {
		return res, r.tablesFailure(false)
	}
	return res, nil
}

// limitFailure names the limit a table went over, or returns nil: Foundry's
// own (rows, bytes) or one the source keeps (a connector.TableLimitError,
// worded by the kind). The table fails alone (failTable), by cause.
func (r *run) limitFailure(table string, err error, cause tableCause) *tableFailure {
	var own *connector.TableLimitError
	switch {
	case errors.As(err, &own):
		return &tableFailure{table: table, err: err, cause: cause, message: own.Message}
	case errors.Is(err, snapshot.ErrRowLimit):
		return &tableFailure{table: table, err: err, cause: cause,
			message: message.NewPrinter(language.English).Sprintf("table %s has more than %d rows, the most one table may hold", table, r.s.MaxRows)}
	case errors.Is(err, snapshot.ErrByteLimit):
		return &tableFailure{table: table, err: err, cause: cause,
			message: fmt.Sprintf("table %s holds more than %s, the most one table may hold", table, connector.FormatBytes(r.s.MaxBytes))}
	}
	return nil
}

// readFailure is why a kind's read failed, or nil: a document it offered
// wrong or that could not be stored, or the kind's own error. A table over
// a limit is the caller's to fail alone, first.
func (r *run) readFailure(err error) error {
	if r.docs.err != nil {
		return r.docs.err
	}
	if err != nil {
		return classify(err)
	}
	return nil
}

func (w *passWriter) HoldFullReadFloor(natural time.Time) (time.Time, error) {
	if w.holdFloor == nil {
		return time.Time{}, errors.New("full report floor requires a per-table read")
	}
	return w.holdFloor(natural)
}

// fullTable reads one table in full, with its streams' documents, then
// publishes it (publishFull).
func (r *run) fullTable(ctx context.Context, src connector.Source, table connector.Table) error {
	s := r.s
	w, err := snapshot.NewWriter(s.TempDir, s.MaxRows, s.MaxBytes)
	if err != nil {
		return retryable(err)
	}
	defer func() { _ = w.Close() }() // best-effort: removes the temp file
	if err := r.docs.begin(ctx, table.Name, readingFull); err != nil {
		return err
	}
	pw := &passWriter{Writer: w, key: table.PrimaryKey, progress: r.progress}
	var natural time.Time
	pw.holdFloor = func(start time.Time) (time.Time, error) {
		natural = start
		floors := connector.FullReadFloors(r.prior)
		if prior := floors[table.Name]; !prior.IsZero() && !start.Before(prior) {
			return prior, nil
		}
		floors[table.Name] = start
		next := connector.KeepFullReadFloors(r.prior, floors)
		if err := s.DB.UpdateConnectorCursor(ctx, r.sync.ConnectorID, r.generation, next, r.sync.ID, leaseOwner(r.sync)); err != nil {
			return time.Time{}, published(err, "checkpoint unread report floor")
		}
		r.prior = next
		r.floors[table.Name] = start
		return start, nil
	}
	var written connector.Table
	if kind, ok := r.kind.(connector.DocumentKind); ok && r.docs.carries(table.Name) {
		written, err = kind.SyncDocuments(ctx, src, table, pw, r.docs)
	} else {
		written, err = r.kind.Sync(ctx, src, table, pw)
	}
	var gap *connector.FullReadGap
	skipped := errors.As(err, &gap) && r.docs.err == nil
	nothing := skipped // no part was read, so no open gap closes
	stored := r.previous[table.Name]
	if skipped && len(pw.gaps) > 0 && stored != nil {
		// Every part is unread, so every stored row stays: published as they
		// are, the table isn't read in full again at every sync.
		skipped, err = false, nil
	}
	had := len(r.open[table.Name]) > 0
	if len(pw.gaps) > 0 || skipped {
		if len(pw.gaps) == 0 {
			pw.gaps = []connector.ReadGap{{Reason: gap.Message}}
		}
		// Beside those open before, until what this read got is published.
		r.addOpen(table.Name, pw.gaps)
		if err := r.checkpointOpen(ctx); err != nil {
			return err
		}
	}
	if skipped {
		if r.followed[table.Name] {
			r.fullGapTables = append(r.fullGapTables, table.Name)
		}
		if stored != nil {
			r.keep(stored)
		} else if r.tries != nil {
			// Its next read waits, and is its own: followed, a table without
			// a snapshot has every table read in full (readMode).
			r.tries[table.Name] = connector.FullReadTry{At: r.s.now(), Soon: !r.tried[table.Name].Soon}
		}
		return nil
	}
	if limit := r.limitFailure(table.Name, err, tableOverInFull); limit != nil && r.docs.err == nil {
		return r.failTable(ctx, limit)
	}
	if err := r.readFailure(err); err != nil {
		return err
	}
	if err := r.publishFull(ctx, table, written, pw); err != nil {
		return err
	}
	if !slices.ContainsFunc(r.failed, func(f *tableFailure) bool { return f.table == table.Name }) {
		delete(r.tries, table.Name)
		if !nothing && (had || len(pw.gaps) > 0) {
			r.setOpen(table.Name, pw.gaps)
			if err := r.checkpointOpen(ctx); err != nil {
				return err
			}
		}
		if len(pw.gaps) > 0 && r.followed[table.Name] {
			r.partial = append(r.partial, table.Name)
		}
		if !natural.IsZero() && len(pw.gaps) == 0 {
			r.floors[table.Name] = natural
		}
	}
	return nil
}

// publishFull copies in the stored rows the read kept (keepRows), hashes a
// table read in full, finishes its streams' documents against the hashes,
// and compares it with its snapshot: a table that did not change keeps it,
// one that did publishes a new one, a Learned table's with its columns shown
// in the rows the ontology engine learns them from (snapshot.Writer.ShowColumns).
func (r *run) publishFull(ctx context.Context, table, written connector.Table, pw *passWriter) error {
	s := r.s
	if err := r.keepRows(ctx, table.Name, pw); err != nil {
		// Kept rows that take the table over a limit fail it alone: its
		// snapshot stays and nothing is published.
		if limit := (*tableFailure)(nil); errors.As(err, &limit) {
			return r.failTable(ctx, limit)
		}
		return err
	}
	w := pw.Writer
	pairs, err := w.Hash(written.PrimaryKey)
	if err != nil {
		return retryable(fmt.Errorf("hash table %s: %w", table.Name, err))
	}
	if err := r.docs.finish(ctx, table.Name, written.PrimaryKey, pairs); err != nil {
		return err
	}
	digest := snapshot.Digest(pairs, len(written.PrimaryKey) > 0)
	// The kind's own columns win; a source known only from its rows has the writer's.
	columns := written.Columns
	if len(columns) == 0 {
		for _, name := range w.Columns() {
			columns = append(columns, connector.Column{Name: name})
		}
	}
	if len(pw.keptColumns) > 0 {
		for _, c := range columns {
			delete(pw.keptColumns, c.Name)
		}
		columns = slices.Clone(columns)
		for name := range pw.keptColumns {
			columns = append(columns, connector.Column{Name: name})
		}
		slices.SortFunc(columns, func(a, b connector.Column) int { return strings.Compare(a.Name, b.Name) })
	}
	reconciled := s.now()
	row := &model.ConnectorTable{
		ID: id.New(), ConnectorID: r.sync.ConnectorID, WorkspaceID: r.sync.WorkspaceID, TableName: table.Name,
		Columns: jsonArray(columns), PrimaryKey: jsonArray(written.PrimaryKey), ForeignKeys: jsonArray(written.ForeignKeys),
		RowCount: w.Rows(), SyncID: r.sync.ID, SyncedAt: reconciled, ContentDigest: digest, ReconciledAt: &reconciled,
		SourceScope: r.scopes[table.Name],
	}
	prev := r.previous[table.Name]
	if prev != nil && bytes.Equal(prev.ContentDigest, digest) {
		// A new scope is recorded below with the snapshot kept.
		if prev.SourceScope == row.SourceScope && sameJSON(prev.Columns, row.Columns) && sameJSON(prev.PrimaryKey, row.PrimaryKey) && sameJSON(prev.ForeignKeys, row.ForeignKeys) {
			if err := s.DB.TouchConnectorTable(ctx, r.sync.ConnectorID, table.Name, r.sync.ID, true, leaseOwner(r.sync)); err != nil {
				return published(err, "record table "+table.Name)
			}
			r.keep(prev)
			return nil
		}
		// The same rows under a new schema, such as a widened column type: the
		// snapshot stays, and the table records the schema later readers see.
		row.S3Key = prev.S3Key
		if err := s.DB.UpsertConnectorTable(ctx, row, nil, leaseOwner(r.sync)); err != nil {
			return published(err, "record table "+table.Name)
		}
		r.keep(row)
		return nil
	}
	batch := r.batch(table.Name, model.ConnectorReplaceBatch)
	batch.Inserts = w.Rows()
	var file *snapshot.BatchWriter
	if prev != nil && prev.ContentDigest != nil && len(written.PrimaryKey) > 0 && slices.Equal(prevKey(prev), written.PrimaryKey) {
		counts, f, err := r.compare(ctx, prev, w, written.Windowed || table.Windowed)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }() // best-effort: removes the temp file
		batch.Kind, batch.Inserts, batch.Updates, batch.Deletes = model.ConnectorChangesBatch, counts.Inserts, counts.Updates, counts.Deletes
		file = f
		if !counts.Changed() {
			// Rows moved out of a window without any changing.
			batch, file = nil, nil
		}
	}
	if table.Learned {
		if err := w.ShowColumns(engine.CatalogRows); err != nil {
			return retryable(fmt.Errorf("show table %s's columns: %w", table.Name, err))
		}
	}
	return r.publish(ctx, row, w, batch, file)
}

// keepRows copies into pw the rows of table's last snapshot that its read
// kept (connector.RowKeeper), or every one it didn't write
// (connector.UnwrittenKeeper), byte for byte, and keeps the documents those
// rows carry (documents.keep). A table with no snapshot, or one stored
// under another key, keeps none.
func (r *run) keepRows(ctx context.Context, table string, pw *passWriter) error {
	if !pw.keptDone {
		pw.keptDone, pw.keptErr = true, r.keepStored(ctx, table, pw)
	}
	return pw.keptErr
}

// keepStored is keepRows' work, done once per writer. A table that keeps
// its rows by a parent's keeps the parent's first, and fails with it.
func (r *run) keepStored(ctx context.Context, table string, pw *passWriter) error {
	if pw.parent != nil {
		err := r.keepRows(ctx, pw.parent.table, pw.parent)
		if limit := (*tableFailure)(nil); errors.As(err, &limit) {
			if own := r.limitFailure(table, limit.err, tableOverInFull); own != nil {
				return own
			}
		}
		if err != nil {
			return err
		}
	}
	prev := r.previous[table]
	keeps := pw.keepAll || len(pw.gaps) > 0 // else KeepUnread alone was asked, and nothing is unread
	if len(pw.kept) == 0 && !keeps || prev == nil || prev.S3Key == "" ||
		pw.written != nil && !slices.Equal(prevKey(prev), pw.key) {
		return nil
	}
	prevPath, err := snapshot.Download(ctx, r.s.Snapshots, prev.S3Key, r.s.TempDir)
	if err != nil {
		return retryable(fmt.Errorf("read the previous snapshot of %s: %w", table, err))
	}
	defer func() { _ = os.Remove(prevPath) }() // best-effort: scratch file
	kept := func(fields map[string]json.RawMessage) {
		r.docs.keep(table, fields)
		if pw.keptColumns != nil {
			for name := range fields {
				pw.keptColumns[name] = true
			}
		}
	}
	if pw.written != nil {
		pw.keptKeys = map[[16]byte]struct{}{}
		err = snapshot.KeepIf(prevPath, pw.key, pw.Writer, func(k [16]byte, fields map[string]json.RawMessage) (bool, error) {
			if _, ok := pw.written[k]; ok {
				return false, nil
			}
			keep, err := pw.unseen(fields)
			if keep {
				pw.keptKeys[k] = struct{}{}
			}
			return keep, err
		}, kept)
	} else {
		err = snapshot.Keep(prevPath, pw.kept, pw.Writer, kept)
	}
	if limit := r.limitFailure(table, err, tableOverInFull); limit != nil {
		return limit
	}
	if err != nil {
		return retryable(fmt.Errorf("keep the stored rows of %s: %w", table, err))
	}
	return nil
}

// unseen says a stored row the read left out is one its source no longer
// shows, so it stays: one of its columns holds a time (RFC 3339, or a date
// as its midnight UTC) before the window's (KeepUnwrittenBefore), or its column holds the key of a row its parent
// kept (KeepUnwrittenOf); with neither, every one KeepUnwritten asked for.
// One of a part the read could not get stays whatever those say (KeepUnread).
func (w *passWriter) unseen(fields map[string]json.RawMessage) (bool, error) {
	if len(w.gaps) > 0 && w.unread(fields) {
		return true, nil
	}
	switch {
	case !w.before.IsZero():
		for _, column := range w.beforeColumns {
			var text string
			if json.Unmarshal(fields[column], &text) != nil {
				continue
			}
			at, err := connector.ParseRowTime(text)
			if err != nil {
				// A date is that day in the window's timezone, which before carries.
				at, err = time.ParseInLocation(time.DateOnly, text, w.before.Location())
			}
			if err == nil && at.Before(w.before) {
				return true, nil
			}
		}
		return false, nil
	case w.parent != nil:
		k, err := snapshot.KeyHash(w.parent.key, map[string]any{w.parent.key[0]: fields[w.parentColumn]})
		if err != nil {
			return false, err
		}
		_, ok := w.parent.keptKeys[k]
		return ok, nil
	}
	return w.keepAll, nil
}

func (r *run) batch(table string, kind model.ConnectorChangeKind) *model.ConnectorChangeBatch {
	return &model.ConnectorChangeBatch{ID: id.New(), WorkspaceID: r.sync.WorkspaceID, ConnectorID: r.sync.ConnectorID,
		TableName: table, SyncID: r.sync.ID, Kind: kind}
}

// compare downloads the previous snapshot and finds what the new one changed.
func (r *run) compare(ctx context.Context, prev *model.ConnectorTable, w *snapshot.Writer, windowed bool) (snapshot.Counts, *snapshot.BatchWriter, error) {
	prevPath, err := snapshot.Download(ctx, r.s.Snapshots, prev.S3Key, r.s.TempDir)
	if err != nil {
		return snapshot.Counts{}, nil, retryable(fmt.Errorf("read the previous snapshot of %s: %w", prev.TableName, err))
	}
	defer func() { _ = os.Remove(prevPath) }() // best-effort: scratch file
	batch, err := snapshot.NewBatchWriter(r.s.TempDir)
	if err != nil {
		return snapshot.Counts{}, nil, retryable(err)
	}
	counts, err := snapshot.Compare(prevPath, w, windowed, batch)
	if err != nil {
		_ = batch.Close()
		return snapshot.Counts{}, nil, retryable(fmt.Errorf("compare table %s: %w", prev.TableName, err))
	}
	return counts, batch, nil
}

// mergeTable applies one table's changes to its snapshot. A Dense table
// whose read declared its columns has its stored rows padded to them, and
// stores them, types included, in place of the stored columns: a column
// stored while its type was still null takes its locked type.
func (r *run) mergeTable(ctx context.Context, table connector.Table, set *snapshot.ChangeSet, declared []connector.Column) error {
	s := r.s
	prev := r.previous[table.Name]
	key := prevKey(prev)
	prevPath, err := snapshot.Download(ctx, s.Snapshots, prev.S3Key, s.TempDir)
	if err != nil {
		return retryable(fmt.Errorf("read the previous snapshot of %s: %w", table.Name, err))
	}
	defer func() { _ = os.Remove(prevPath) }() // best-effort: scratch file
	w, err := snapshot.NewWriter(s.TempDir, s.MaxRows, s.MaxBytes)
	if err != nil {
		return retryable(err)
	}
	defer func() { _ = w.Close() }() // best-effort: removes the temp file
	file, err := snapshot.NewBatchWriter(s.TempDir)
	if err != nil {
		return retryable(err)
	}
	defer func() { _ = file.Close() }() // best-effort: removes the temp file
	w.SetKey(key)
	columns, dense := mergeColumns(prev.Columns, set.Columns), []string(nil)
	if table.Dense && declared != nil {
		columns = jsonArray(declared)
		for _, c := range declared {
			dense = append(dense, c.Name)
		}
	}
	counts, err := snapshot.Merge(prevPath, set, w, file, table.Version, dense)
	if limit := r.limitFailure(table.Name, err, tableOverInMerge); limit != nil {
		return r.failTable(ctx, limit)
	}
	if err != nil {
		return retryable(fmt.Errorf("merge table %s: %w", table.Name, err))
	}
	if !counts.Changed() {
		r.keep(prev)
		return r.docs.finish(ctx, table.Name, nil, nil)
	}
	pairs, err := w.Hash(key)
	if err != nil {
		return retryable(fmt.Errorf("hash table %s: %w", table.Name, err))
	}
	if err := r.docs.finish(ctx, table.Name, key, pairs); err != nil {
		return err
	}
	reconciledAt := prev.ReconciledAt
	// A pushed table whose last full read stopped at a limit dropped every
	// merge that went over it (failTable), and is never reconciled: the
	// first merge that fits again owes it the full read that brings those
	// arrivals back, before it is published, since the snapshot's write
	// keeps a stored reconciled_at it isn't given.
	if _, pushed := r.kind.(connector.Pushed); pushed && overLimit(prev) {
		if err := s.DB.SetConnectorTableReconciled(ctx, r.sync.ConnectorID, table.Name, r.sync.ID, nil, leaseOwner(r.sync)); err != nil {
			return published(err, "owe table "+table.Name+" a reconcile")
		}
		reconciledAt = nil
	}
	row := &model.ConnectorTable{
		ID: id.New(), ConnectorID: r.sync.ConnectorID, WorkspaceID: r.sync.WorkspaceID, TableName: table.Name,
		Columns: columns, PrimaryKey: prev.PrimaryKey, ForeignKeys: prev.ForeignKeys,
		RowCount: w.Rows(), SyncID: r.sync.ID, SyncedAt: s.now(), ContentDigest: snapshot.Digest(pairs, len(key) > 0),
		ReconciledAt: reconciledAt, SourceScope: prev.SourceScope,
	}
	batch := r.batch(table.Name, model.ConnectorChangesBatch)
	batch.Inserts, batch.Updates, batch.Deletes = counts.Inserts, counts.Updates, counts.Deletes
	return r.publish(ctx, row, w, batch, file)
}

// publish uploads a table's new snapshot and its batch file, then points
// connector_tables at them with the batch recorded in the same write. A nil
// batch is a snapshot whose rows moved without changing.
func (r *run) publish(ctx context.Context, row *model.ConnectorTable, w *snapshot.Writer, batch *model.ConnectorChangeBatch,
	file *snapshot.BatchWriter) error {
	s := r.s
	row.S3Key = snapshot.Key(r.sync.WorkspaceID, r.sync.ConnectorID, row.TableName, id.New())
	if err := w.Upload(ctx, s.Snapshots, row.S3Key); err != nil {
		return retryable(err)
	}
	if file != nil {
		key := snapshot.BatchKey(r.sync.WorkspaceID, r.sync.ConnectorID, row.TableName, batch.ID)
		if err := file.Upload(ctx, s.Snapshots, key); err != nil {
			_ = s.Snapshots.Delete(ctx, row.S3Key) // best-effort: nothing points at it
			return retryable(err)
		}
		batch.S3Key = &key
	}
	if err := s.DB.UpsertConnectorTable(ctx, row, batch, leaseOwner(r.sync)); err != nil {
		_ = s.Snapshots.Delete(ctx, row.S3Key) // best-effort: nothing points at it
		if batch != nil && batch.S3Key != nil {
			_ = s.Snapshots.Delete(ctx, *batch.S3Key) // best-effort: nothing points at it
		}
		return published(err, "record table "+row.TableName)
	}
	r.rows += row.RowCount
	r.synced = append(r.synced, row.TableName)
	if batch != nil {
		r.changed = append(r.changed, row.TableName)
	}
	return nil
}

// changeSets is the ChangeWriter one change read fills: a spooled set per
// table, the columns the read declared for it, and the attempt's documents.
// The first spool error stops further writes and fails the read.
type changeSets struct {
	connector.DocumentWriter
	// progress notes each change the source gave (run.progress).
	progress *progress
	dir      string
	sets     map[string]*snapshot.ChangeSet
	resets   map[string]bool
	gaps     map[string][]connector.ReadGap
	read     map[string]time.Time // from where on ChangeRead covers a table
	columns  map[string][]connector.Column
	err      error
}

// The events kind declares its columns through it, by a type assertion: a
// change read of an event source refuses a writer that is not one.
var _ connector.ColumnWriter = (*changeSets)(nil)

func (c *changeSets) record(table string, fn func(*snapshot.ChangeSet) error) error {
	c.progress.read()
	if c.err != nil {
		return c.err
	}
	set, ok := c.sets[table]
	if !ok {
		var err error
		if set, err = snapshot.NewChangeSet(c.dir); err != nil {
			c.err = err
			return err
		}
		c.sets[table] = set
	}
	if err := fn(set); err != nil {
		c.err = err
	}
	return c.err
}

func (c *changeSets) Upsert(table string, row map[string]any) error {
	return c.record(table, func(s *snapshot.ChangeSet) error { return s.Upsert(row) })
}

func (c *changeSets) UpsertJSON(table string, row []byte) error {
	return c.record(table, func(s *snapshot.ChangeSet) error { return s.UpsertJSON(row) })
}

func (c *changeSets) Delete(table string, key map[string]any) error {
	return c.record(table, func(s *snapshot.ChangeSet) error { return s.Delete(key) })
}

func (c *changeSets) DeleteVersion(table string, key map[string]any, version any) error {
	return c.record(table, func(s *snapshot.ChangeSet) error { return s.DeleteVersion(key, version) })
}

func (c *changeSets) DeleteWhere(table, column string, value any) error {
	return c.record(table, func(s *snapshot.ChangeSet) error { return s.DeleteWhere(column, value) })
}

func (c *changeSets) ChangeGap(table string, gap connector.ReadGap) {
	if c.gaps == nil {
		c.gaps = make(map[string][]connector.ReadGap)
	}
	c.gaps[table] = append(c.gaps[table], gap)
}

func (c *changeSets) ChangeRead(table string, from time.Time) {
	if c.read == nil {
		c.read = make(map[string]time.Time)
	}
	c.read[table] = from
}

func (c *changeSets) Reset(table, _ string) { c.resets[table] = true }

func (c *changeSets) Columns(table string, columns []connector.Column) {
	c.columns[table] = slices.Clone(columns)
}

func (c *changeSets) close() {
	for _, set := range c.sets {
		_ = set.Close() // best-effort: removes the spool file
	}
}

// prevKey is a stored table's primary key.
func prevKey(t *model.ConnectorTable) []string {
	var key []string
	_ = json.Unmarshal(t.PrimaryKey, &key) // written by jsonArray, always an array of names
	return key
}

// sameJSON compares stored JSON by value, since MySQL rewrites it on the way in.
func sameJSON(a, b json.RawMessage) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

// mergeColumns adds columns first seen in upserted rows to the stored ones.
func mergeColumns(stored json.RawMessage, seen []string) json.RawMessage {
	var columns []connector.Column
	_ = json.Unmarshal(stored, &columns) // written by jsonArray, always an array
	for _, name := range seen {
		if !slices.ContainsFunc(columns, func(c connector.Column) bool { return c.Name == name }) {
			columns = append(columns, connector.Column{Name: name})
		}
	}
	return jsonArray(columns)
}

// leaseOwner is the worker the claim gave the sync to.
func leaseOwner(sync *model.ConnectorSync) string {
	if sync.LeaseOwner == nil {
		return ""
	}
	return *sync.LeaseOwner
}

func retryable(err error) error {
	return &Failure{Message: "the sync failed; Helix will retry", Err: err}
}

// published classifies a failed connector_tables write; a lost lease means
// another attempt owns the sync now, and this one's result is dropped.
func published(err error, what string) error {
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retryable(fmt.Errorf("%s: lease lost", what))
	}
	return retryable(fmt.Errorf("%s: %w", what, err))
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

// classify gives a connector error its customer message. A refusal can be a
// blip, so it is retried until attempts run out; one of the credential
// itself (a connector.AuthError: a key the provider rejects) comes back
// every time until someone enters another, so it is for good, which pauses
// the schedule. A signed-in connector's Run still finds the AuthError
// through the Failure and asks for a fresh token first.
func classify(err error) error {
	var invalidErr *connector.InvalidError
	var refusedErr *connector.RefusedError
	var documentErr *connector.DocumentError
	var rejected *connector.AuthError
	var limitErr *connector.TableLimitError
	switch {
	case errors.As(err, &documentErr):
		return documentFailure(documentErr)
	case errors.As(err, &invalidErr):
		return &Failure{Message: invalidErr.Message, Permanent: true, Err: err}
	case errors.As(err, &refusedErr):
		return &Failure{Message: refusedErr.Message, Permanent: errors.As(err, &rejected), Err: err}
	case errors.As(err, &limitErr):
		// A source's limit met outside one table's full read (a change
		// read) can't fail that table alone: the sync is retried.
		return &Failure{Message: limitErr.Message, Err: err}
	case errors.Is(err, context.DeadlineExceeded):
		return &Failure{Message: "the sync took too long; Helix will retry", Err: err}
	}
	return retryable(err)
}

// jsonArray encodes a slice, nil as []. The connector package's plain structs cannot fail to encode.
func jsonArray[T any](items []T) json.RawMessage {
	if items == nil {
		items = []T{}
	}
	b, err := json.Marshal(items)
	if err != nil {
		panic(err)
	}
	return b
}
