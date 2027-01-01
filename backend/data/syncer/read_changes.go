package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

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
		columns: map[string][]connector.Column{}, full: reconcile, asked: map[string]*askedDays{}, gaps: map[string][]connector.ReadGap{}}
	defer w.close()
	next, err := reader.Changes(ctx, r.src, follow, cursor, w)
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
			if err = r.cover(ctx, r.previous[table.Name], w.coverage(r, table.Name)); err == nil {
				err = r.docs.finish(ctx, table.Name, nil, nil)
			}
		case len(prevKey(r.previous[table.Name])) == 0:
			// A keyless table's rows can't merge by key (connector.KeylessFollower).
			full = append(full, table)
		default:
			err = r.mergeTable(ctx, table, set, w.columns[table.Name], w.coverage(r, table.Name))
		}
		if err != nil {
			return nil, err
		}
		r.setGaps(table.Name, w.gaps[table.Name]) // a full read below says its own instead
	}
	if err := r.readTables(ctx, r.src, full, followed); err != nil {
		return nil, err
	}
	return next, nil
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
		columns: map[string][]connector.Column{}, asked: map[string]*askedDays{}, gaps: map[string][]connector.ReadGap{}}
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
			if err := r.cover(ctx, r.previous[table.Name], w.coverage(r, table.Name)); err != nil {
				return r.result(res), err
			}
		} else if err := r.mergeTable(ctx, table, set, w.columns[table.Name], w.coverage(r, table.Name)); err != nil {
			return r.result(res), err
		}
		r.setGaps(table.Name, w.gaps[table.Name])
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

// changeSets is the ChangeWriter one change read fills: a spooled set per
// table, the columns the read declared for it, the days it asked for, those
// it got nothing about, and the attempt's documents.
// The first spool error stops further writes and fails the read.
type changeSets struct {
	connector.DocumentWriter
	// progress notes each change the source gave (run.progress).
	progress *progress
	dir      string
	sets     map[string]*snapshot.ChangeSet
	resets   map[string]bool
	columns  map[string][]connector.Column
	asked    map[string]*askedDays
	gaps     map[string][]connector.ReadGap
	// full are the tables the sync reads in full after the change read.
	full map[string]bool
	err  error
}

var _ connector.FullReadTeller = (*changeSets)(nil)

// A change read of Google Ads goes on without an account it may not read
// only with a writer that is both, by type assertions.
var (
	_ connector.SparingWriter   = (*changeSets)(nil)
	_ connector.ChangeGapWriter = (*changeSets)(nil)
)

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

func (c *changeSets) Spare(table, column string, value any) error {
	return c.record(table, func(s *snapshot.ChangeSet) error { return s.Spare(column, value) })
}

func (c *changeSets) Reset(table, _ string) { c.resets[table] = true }

func (c *changeSets) ReadsInFull(table string) bool { return c.full[table] }

func (c *changeSets) Columns(table string, columns []connector.Column) {
	c.columns[table] = slices.Clone(columns)
}

func (c *changeSets) Covers(table string, from, through time.Time) {
	c.asked[table] = &askedDays{from: from, through: through}
}

func (c *changeSets) ChangeGap(table string, gap connector.ReadGap) {
	c.gaps[table] = append(c.gaps[table], gap)
}

// coverage is what is known of table's days once the changes are in.
func (c *changeSets) coverage(r *run, table string) model.TableCoverage {
	return extend(r.previous[table].Coverage, c.asked[table], r.s.now())
}

func (c *changeSets) close() {
	for _, set := range c.sets {
		_ = set.Close() // best-effort: removes the spool file
	}
}
