package syncer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// Failure is why a sync stopped. Message is written for the customer; Err
// holds the detail for the log. A permanent failure cannot be fixed by retrying.
type Failure struct {
	Message   string
	Permanent bool
	// NotOffered is a kind the deployment has switched off; nothing tells
	// the connector when it is back, so the schedule checks daily.
	NotOffered bool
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

// longAgo is a last full read that every reconcile interval has passed.
var longAgo = time.Unix(0, 0).UTC()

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
//     reconciled, isn't read in full again. One this sync owes a full
//     read keeps owing it (owes): the next sync's read says the same;
//   - changes that took the table over the limit owe a reconcile, which
//     says whether it still is, unless its last full read already stopped
//     at the limit: its snapshot then waits for that interval, missing
//     what changed meanwhile, as it misses what is past the limit. A
//     pushed table has no interval: the first merge that fits again owes
//     it a reconcile (mergeTable), which reads those changes back.
//
// A table an earlier attempt of this sync published whole owes its reconcile
// as one last read longAgo, since nil would call it short (owes). A pushed
// table, which only nil has read in full (readMode), is never short.
//
// A followed table with no snapshot has no row to record that read in, so
// the cursor keeps it (connector.FullReadTry): the table is left out, neither
// followed nor read, and named by each sync (leftOut), until a reconcile
// interval later. One whose read may pass fails the sync, which is retried,
// and so does a pushed kind's, whose rows no later read brings back. One
// whose full reads the kind spaces isn't followed until it has a snapshot.
func (r *run) failTable(ctx context.Context, f *tableFailure) error {
	if slices.ContainsFunc(r.failed, func(g *tableFailure) bool { return g.table == f.table }) {
		return nil
	}
	r.failed = append(r.failed, f)
	p := r.previous[f.table]
	_, pushed := r.kind.(connector.Pushed)
	if p == nil && r.followed[f.table] {
		if pushed || f.passing() || r.tries == nil {
			failure := r.tablesFailure(true)
			failure.Permanent = !f.passing()
			return failure
		}
		r.tries[f.table] = connector.FullReadTry{At: r.s.now(), Why: f.message}
	}
	if f.cause == tableOverInFull && r.spacer != nil && !r.followed[f.table] && r.spacer.FullReadEvery(f.table) > 0 {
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
	case f.cause == tableOverInFull && !r.owes(f.table):
		now := r.s.now()
		at = &now
	case f.cause == tableOverInMerge && overLimit(p):
		return nil
	case p.SyncID == r.sync.ID && p.ReconciledAt != nil && !pushed:
		at = &longAgo
	}
	if err := r.s.DB.SetConnectorTablesReconciled(ctx, r.sync.ConnectorID, []string{f.table}, r.sync.ID, at, leaseOwner(r.sync)); err != nil {
		return published(err, "set table "+f.table+"'s reconcile")
	}
	return nil
}

// leftOut reports a table never stored whose full read failed within the
// last reconcile interval, and names it, with why, among those that failed:
// a connection that holds nothing of a table never reads as whole. A table
// whose full reads the kind spaces waits unnamed (waits).
func (r *run) leftOut(table string) bool {
	if r.previous[table] != nil || r.spacer != nil && r.spacer.FullReadEvery(table) > 0 || !r.waits(table) {
		return false
	}
	try := r.tried[table]
	message := fmt.Sprintf("%s (left out until it is read again, from %s)", try.Why, try.At.Add(r.reconcileEvery).Format(time.DateOnly))
	r.failed = append(r.failed, &tableFailure{table: table, cause: tableOverInFull, message: message, err: errors.New(message)})
	return true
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

// tablesLeft adds to why an attempt failed the tables it left as they were:
// those never read, and those that keep older data. It says so of a kind
// whose reads outlast an attempt (connector.FullReadResumer), where a failure
// leaves some tables of this sync and some of an earlier one. A failure for
// good keeps its words, the reason the schedule then pauses with.
func (r *run) tablesLeft(err error, tables []connector.Table) error {
	var failure *Failure
	if _, resumes := r.kind.(connector.FullReadResumer); !resumes || !errors.As(err, &failure) || failure.Permanent {
		return err
	}
	var unread, older []string
	for _, t := range tables {
		p := r.previous[t.Name]
		failed := slices.ContainsFunc(r.failed, func(f *tableFailure) bool { return f.table == t.Name })
		switch {
		case p != nil && p.SyncID == r.sync.ID, slices.Contains(r.synced, t.Name) && !failed:
		case p == nil:
			unread = append(unread, t.Name)
		default:
			older = append(older, t.Name)
		}
	}
	left := *failure
	switch len(tables) {
	case len(unread):
		left.Message += "; no table was read yet"
		return &left
	case len(older):
		left.Message += "; every table keeps its older data"
		return &left
	}
	if len(unread) > 0 {
		left.Message += "; not read yet: " + strings.Join(unread, ", ")
	}
	if len(older) > 0 {
		left.Message += "; keep older data: " + strings.Join(older, ", ")
	}
	return &left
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
