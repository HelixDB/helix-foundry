package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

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
	if pass, ok := r.kind.(connector.ResumablePass); ok && pass.ResumesPass(src) {
		return r.passTablesWithCursor(ctx, pass, src, tables, followed, pass)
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
	if err := r.storeCursor(ctx, next, "record the full read"); err != nil {
		return nil, err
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
	_, err := r.passTablesWithCursor(ctx, pass, src, tables, followed, nil)
	return err
}

func (r *run) passTablesWithCursor(ctx context.Context, pass connector.PassKind, src connector.Source, tables []connector.Table,
	followed map[string]bool, resume connector.ResumablePass) (json.RawMessage, error) {
	rows := map[string]connector.RowWriter{}
	var read []connector.Table
	for _, table := range tables {
		if resume == nil && r.done(table.Name, followed[table.Name]) {
			rows[table.Name] = &discard{progress: r.progress}
			if err := r.docs.begin(ctx, table.Name, discarding); err != nil {
				return nil, err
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
				return nil, retryable(err)
			}
			open = append(open, w)
			writers[table.Name] = &passWriter{Writer: w, table: table.Name, key: table.PrimaryKey, progress: r.progress}
			if table.Learned {
				writers[table.Name].keptColumns = map[string]bool{}
			}
			rows[table.Name] = writers[table.Name]
			if err := r.docs.begin(ctx, table.Name, readingFull); err != nil {
				return nil, err
			}
		}
		// A counted table this sync published owes this read, kept or not,
		// until it is known: an attempt lost once it finds the table short leaves that to
		// the next, which else might keep it, or read only its changes. One an
		// attempt could not read (longAgo) already owes a full read, and was
		// published whole: it owes as short only once found so, below.
		var again []string
		for _, table := range tables {
			if p := r.previous[table.Name]; r.counts(table.Name) && p != nil && p.SyncID == r.sync.ID && !r.owes(table.Name) && !p.ReconciledAt.Equal(longAgo) {
				again = append(again, table.Name)
			}
		}
		var markErr error
		marked := false
		passSource := src
		if len(again) > 0 {
			passSource.BeforeCount = func() error {
				marked = true
				if err := r.s.DB.SetConnectorTablesReconciled(ctx, r.sync.ConnectorID, again, r.sync.ID, nil, leaseOwner(r.sync)); err != nil {
					markErr = published(err, "owe tables "+strings.Join(again, ", ")+" a reconcile")
				}
				return markErr
			}
		}
		var written []connector.Table
		var retry, cursor json.RawMessage
		var err error
		if resume == nil {
			written, err = pass.SyncPass(ctx, passSource, tables, rows, r.docs)
		} else {
			written, retry, cursor, err = resume.ResumePass(ctx, src, tables, rows, r.docs, r.prior)
			// The cursor is every table's, so one over a limit stops them all.
			var limit *tableFailure
			for _, table := range read {
				if err == nil {
					err = r.keepRows(ctx, table.Name, writers[table.Name])
				}
				if limit == nil {
					limit = r.limitFailure(table.Name, writers[table.Name].err, tableOverInFull)
				}
			}
			if r.docs.err == nil && (limit != nil || errors.As(err, &limit)) {
				r.failed = append(r.failed, limit)
				return nil, r.tablesFailure(true)
			}
			if err := r.readFailure(err); err != nil {
				return nil, err
			}
		}
		if markErr != nil {
			return nil, markErr
		}
		if !marked {
			again = nil
		}
		var kept []*model.ConnectorTable
		var found []string // short, and not yet stored as such
		for _, table := range tables {
			p := r.previous[table.Name]
			ours := p != nil && p.SyncID == r.sync.ID
			// An attempt lost before it stored a shortfall left no trace of
			// it, so no retry succeeds on a read nothing was held against.
			retry := ours || r.sync.Reclaimed
			var why string
			switch w := rows[table.Name].(type) {
			case *discard:
				if w.short == "" && w.uncounted && (!w.countUnavailable || r.owes(table.Name)) {
					w.short = uncountedRetry
				}
				if why = w.short; why == "" && err == nil && slices.Contains(again, table.Name) {
					kept = append(kept, p)
				}
			case *passWriter:
				if w.short == "" && w.uncounted && (r.owes(table.Name) || retry && !w.countUnavailable) {
					w.short = uncountedRetry
				}
				why = w.short
			}
			if d, ok := rows[table.Name].(*discard); ok && len(d.missing) > 0 {
				// Nothing publishes the table again to say what it misses.
				if err := r.cover(ctx, p, model.TableCoverage{Days: p.Coverage.Days, Short: d.missing}); err != nil {
					return nil, err
				}
			}
			if why != "" && ours {
				r.shortTable(table.Name, why)
				if !slices.Contains(again, table.Name) && !r.owes(table.Name) {
					found = append(found, table.Name)
				}
				p.ReconciledAt = nil // as stored above or below, for owes
			}
		}
		if len(found) > 0 {
			if err := r.s.DB.SetConnectorTablesReconciled(ctx, r.sync.ConnectorID, found, r.sync.ID, nil, leaseOwner(r.sync)); err != nil {
				return nil, published(err, "owe tables "+strings.Join(found, ", ")+" a reconcile")
			}
		}
		// The kept tables not found short owe nothing again, so a retry that
		// publishes the rest needn't publish them too.
		for _, p := range kept {
			if err := r.s.DB.SetConnectorTablesReconciled(ctx, r.sync.ConnectorID, []string{p.TableName}, r.sync.ID, p.ReconciledAt, leaseOwner(r.sync)); err != nil {
				return nil, published(err, "keep table "+p.TableName)
			}
		}
		var over []string
		for _, table := range read {
			// The writer that hit a limit names the table that went over it.
			if limit := r.limitFailure(table.Name, writers[table.Name].err, tableOverInFull); limit != nil && r.docs.err == nil {
				if err := r.failTable(ctx, limit); err != nil {
					return nil, err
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
			return nil, err
		}
		if resume != nil {
			if err := r.storeCursor(ctx, retry, "record the read to retry"); err != nil {
				return nil, err
			}
		}
		for _, table := range read {
			got := table
			if i := slices.IndexFunc(written, func(t connector.Table) bool { return t.Name == table.Name }); i >= 0 {
				got = written[i]
			}
			if err := r.publishFull(ctx, table, got, writers[table.Name]); err != nil {
				return nil, err
			}
			done++
			tablesDone()
		}
		return cursor, nil
	}
	return r.prior, nil
}

// shortTable records that the source counts more rows of a table than its
// full read has (connector.Shortfaller). The cursor the sync stores is past
// the rows it missed, which no change read would then bring, so the table
// owes a reconcile, from the write that publishes it (publishFull): the next
// sync reads it in full, as a retry of this one does (done).
// A read that an earlier sync owed (reconciled_at nil before it) owes none
// once this sync's end is stored (Result.Settled), and the next waits a
// reconcile interval: a source whose count never agrees has each table read
// in full at most twice an interval, not at every sync.
func (r *run) shortTable(table, why string) {
	if !slices.Contains(r.short, why) {
		r.short = append(r.short, why)
	}
	if p := r.previous[table]; p != nil && p.ReconciledAt == nil && p.SyncID != r.sync.ID {
		r.settle = append(r.settle, table)
	}
}

// uncountedRetry fails a retry whose source couldn't be counted
// (connector.Shortfaller).
const uncountedRetry = "the source's count of its rows could not be read, and an earlier attempt of this sync may have found rows missing"

// fullTable reads one table in full, with its streams' documents, then
// publishes it (publishFull). A kind may go on from what an earlier attempt
// of the sync read of the table (connector.PartKeeper), and what it reads
// before it fails is kept for the next (keepPart).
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
	pw := &passWriter{Writer: w, table: table.Name, key: table.PrimaryKey, progress: r.progress}
	if p := r.previous[table.Name]; p != nil && p.S3Key != "" {
		pw.stored = &storedRows{ctx: ctx, s: s, key: p.S3Key}
		defer pw.stored.close()
	}
	if p := connector.FullReadPartOf(r.prior); p != nil && p.SyncID == r.sync.ID && p.Table == table.Name {
		pw.partNote, pw.part = p.Note, &storedRows{ctx: ctx, s: s, key: p.Key}
		defer pw.part.close()
	}
	var natural time.Time
	pw.holdFloor = func(start time.Time) (time.Time, error) {
		natural = start
		floors := connector.FullReadFloors(r.prior)
		if prior := floors[table.Name]; !prior.IsZero() && !start.Before(prior) {
			return prior, nil
		}
		floors[table.Name] = start
		next := connector.KeepFullReadFloors(r.prior, floors)
		if err := r.storeCursor(ctx, next, "checkpoint unread report floor"); err != nil {
			return time.Time{}, err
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
		r.keepPart(ctx, table.Name, pw, err)
		return err
	}
	if err := r.publishFull(ctx, table, written, pw); err != nil {
		return err
	}
	if !slices.ContainsFunc(r.failed, func(f *tableFailure) bool { return f.table == table.Name }) {
		delete(r.tries, table.Name)
		if !nothing && (had || len(pw.gaps) > 0) {
			r.fullGaps(table.Name, pw)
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

// keepPartTimeout bounds keeping what a failed read wrote. An attempt that
// ran out of time still holds its lease for longer, and a worker that stops
// may have 30 seconds in all, the last of which must record the attempt's end:
// one it doesn't record counts toward the sync's last.
const keepPartTimeout = 10 * time.Second

// keepPart keeps the rows a read of table wrote before it failed with why,
// for the sync's next attempt to go on from, once the kind noted how far
// they go (connector.PartKeeper): it stores them as an object the sweep
// deletes later, and names it in the connector's cursor. An attempt that ran
// out of time or whose worker stops keeps them too. One that can't leaves
// the next to read the table from its start, or from what an earlier
// attempt kept.
func (r *run) keepPart(ctx context.Context, table string, pw *passWriter, why error) {
	var failure *Failure
	if pw.note == nil || pw.err != nil || errors.As(why, &failure) && failure.Permanent {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keepPartTimeout)
	defer cancel()
	key := snapshot.Key(r.sync.WorkspaceID, r.sync.ConnectorID, table, id.New())
	err := pw.Upload(ctx, r.s.Snapshots, key)
	if err == nil {
		cursor := connector.KeepFullReadPart(r.cursor, &connector.FullReadPart{SyncID: r.sync.ID, Table: table, Key: key, Note: pw.note})
		cursor = connector.KeepMissedDocuments(cursor, r.docs.missed)
		if err = r.s.DB.KeepConnectorReadPart(ctx, r.sync.WorkspaceID, r.sync.ConnectorID, r.generation, cursor, key, r.sync.ID, leaseOwner(r.sync)); err != nil {
			_ = r.s.Snapshots.Delete(ctx, key) // best-effort: nothing points at it
		}
	}
	if err != nil {
		log.From(ctx).Warn("what a failed read wrote was not kept: the next attempt reads more of the table again",
			"connector", r.sync.ConnectorID, "sync", r.sync.ID, "table", table, "err", err)
	}
}
