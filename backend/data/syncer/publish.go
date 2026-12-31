package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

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
	r.setGaps(table.Name, pw.gaps)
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
	prev := r.previous[table.Name]
	// A table read without a row of its own shows the columns it was last
	// read with, or its key's.
	if len(columns) == 0 && prev != nil && (w.Rows() == 0 || pw.keptStored) {
		_ = json.Unmarshal(prev.Columns, &columns) // written by jsonArray, always an array
	}
	if len(columns) == 0 && w.Rows() == 0 {
		for _, name := range written.PrimaryKey {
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
	if pw.short != "" {
		r.shortTable(table.Name, pw.short)
		row.ReconciledAt = nil
	} else if pw.uncounted && !pw.countUnavailable {
		// Nothing says it is whole, so a retry reads it again rather than
		// keep it; the sync's end settles it.
		r.settle = append(r.settle, table.Name)
		row.ReconciledAt = nil
	}
	same := prev != nil && bytes.Equal(prev.ContentDigest, digest)
	row.Coverage = r.fullCoverage(prev, pw, same)
	if same {
		// A new scope, or other days, are recorded below with the snapshot kept.
		if row.ReconciledAt != nil && reflect.DeepEqual(prev.Coverage, row.Coverage) && prev.SourceScope == row.SourceScope && sameJSON(prev.Columns, row.Columns) && sameJSON(prev.PrimaryKey, row.PrimaryKey) && sameJSON(prev.ForeignKeys, row.ForeignKeys) {
			if err := s.DB.TouchConnectorTable(ctx, r.sync.ConnectorID, table.Name, r.sync.ID, true, leaseOwner(r.sync)); err != nil {
				return published(err, "record table "+table.Name)
			}
			r.keep(prev)
			return nil
		}
		// The same rows, still short or under a new schema, such as a widened
		// column type: the snapshot stays, and the table records the full read
		// it owes and the schema later readers see.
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
// stored while its type was still null takes its locked type. coverage is
// what is known of the table's days once they are in (extend).
func (r *run) mergeTable(ctx context.Context, table connector.Table, set *snapshot.ChangeSet, declared []connector.Column,
	coverage model.TableCoverage) error {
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
		if err := r.cover(ctx, prev, coverage); err != nil {
			return err
		}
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
	// arrivals back.
	if _, pushed := r.kind.(connector.Pushed); pushed && overLimit(prev) {
		reconciledAt = nil
	}
	row := &model.ConnectorTable{
		ID: id.New(), ConnectorID: r.sync.ConnectorID, WorkspaceID: r.sync.WorkspaceID, TableName: table.Name,
		Columns: columns, PrimaryKey: prev.PrimaryKey, ForeignKeys: prev.ForeignKeys,
		RowCount: w.Rows(), SyncID: r.sync.ID, SyncedAt: s.now(), ContentDigest: snapshot.Digest(pairs, len(key) > 0),
		ReconciledAt: reconciledAt, SourceScope: prev.SourceScope, Coverage: coverage,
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
