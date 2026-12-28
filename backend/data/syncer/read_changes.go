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
