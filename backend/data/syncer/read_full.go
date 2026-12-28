package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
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
	if err := r.readTables(ctx, src, tables, followed); err != nil {
		return nil, err
	}
	return cursor, nil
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
			rows[table.Name] = discard{r.progress}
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
		var written []connector.Table
		var retry, cursor json.RawMessage
		var err error
		if resume == nil {
			written, err = pass.SyncPass(ctx, src, tables, rows, r.docs)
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
			if err := r.s.DB.UpdateConnectorCursor(ctx, r.sync.ConnectorID, r.generation, retry, r.sync.ID, leaseOwner(r.sync)); err != nil {
				return nil, published(err, "record the read to retry")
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
			if why := writers[table.Name].short; why != "" {
				if err := r.shortTable(ctx, table.Name, why); err != nil {
					return nil, err
				}
			}
			done++
			tablesDone()
		}
		return cursor, nil
	}
	return r.prior, nil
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
	var written connector.Table
	if kind, ok := r.kind.(connector.DocumentKind); ok && r.docs.carries(table.Name) {
		written, err = kind.SyncDocuments(ctx, src, table, pw, r.docs)
	} else {
		written, err = r.kind.Sync(ctx, src, table, pw)
	}
	if limit := r.limitFailure(table.Name, err, tableOverInFull); limit != nil && r.docs.err == nil {
		return r.failTable(ctx, limit)
	}
	if err := r.readFailure(err); err != nil {
		return err
	}
	return r.publishFull(ctx, table, written, pw)
}
