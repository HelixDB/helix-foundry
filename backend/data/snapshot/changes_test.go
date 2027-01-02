package snapshot

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// snapshotFile writes rows as a previous snapshot would sit on disk.
func snapshotFile(t *testing.T, rows ...string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	for _, r := range rows {
		_, _ = gz.Write([]byte(r + "\n"))
	}
	_ = gz.Close()
	path := filepath.Join(t.TempDir(), "prev.jsonl.gz")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// written fills a new writer with rows and hashes it by key.
func written(t *testing.T, key []string, rows ...map[string]any) *Writer {
	t.Helper()
	w, err := NewWriter(t.TempDir(), 100, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	for _, r := range rows {
		if err := w.Write(r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Hash(key); err != nil {
		t.Fatal(err)
	}
	return w
}

func newBatch(t *testing.T) *BatchWriter {
	t.Helper()
	b, err := NewBatchWriter(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

// batchLines reads a batch back as its JSON lines, sorted for comparison.
func batchLines(t *testing.T, b *BatchWriter) []string {
	t.Helper()
	if err := b.gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.buf.Flush(); err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := eachLine(b.file.Name(), func(line []byte) error {
		lines = append(lines, string(line))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(lines)
	return lines
}

func writerLines(t *testing.T, w *Writer) []string {
	t.Helper()
	if err := w.finish(); err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := eachLine(w.file.Name(), func(line []byte) error {
		lines = append(lines, string(line))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(lines)
	return lines
}

func TestDigest(t *testing.T) {
	key := []string{"id"}
	// A source may page its rows in any order; the same rows must read as the same table.
	t.Run("ignores row order", func(t *testing.T) {
		a := written(t, key, map[string]any{"id": 1, "n": "a"}, map[string]any{"id": 2, "n": "b"})
		b := written(t, key, map[string]any{"id": 2, "n": "b"}, map[string]any{"id": 1, "n": "a"})
		if !bytes.Equal(Digest(a.pairs, true), Digest(b.pairs, true)) {
			t.Fatal("digests differ for the same rows")
		}
	})
	t.Run("moves when a value changes", func(t *testing.T) {
		a := written(t, key, map[string]any{"id": 1, "n": "a"})
		b := written(t, key, map[string]any{"id": 1, "n": "z"})
		if bytes.Equal(Digest(a.pairs, true), Digest(b.pairs, true)) {
			t.Fatal("digests match for changed rows")
		}
	})
	// A database returns 1 as 1 and an API as 1.0 decoded to a float; both are one key.
	t.Run("hashes equal keys equally whatever their encoding", func(t *testing.T) {
		fromJSON, _, err := pairOf([]byte(`{"id":1,"n":"a"}`), key)
		if err != nil {
			t.Fatal(err)
		}
		fromGo, err := KeyHash(key, map[string]any{"id": json.Number("1")})
		if err != nil || fromJSON.Key != fromGo {
			t.Fatalf("keys differ: %x vs %x (%v)", fromJSON.Key, fromGo, err)
		}
		escaped, _, _ := pairOf([]byte(`{"id":"a<b"}`), key)
		plain, _, _ := pairOf([]byte(`{"id":"a<b"}`), key)
		if escaped.Key != plain.Key {
			t.Fatal("an escaped string hashed differently")
		}
	})
}

func TestCompare(t *testing.T) {
	key := []string{"id"}
	// The batch is what an engine applying changes would read: new rows whole, deleted rows by key.
	t.Run("finds inserts, updates and deletes", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"a"}`, `{"id":2,"n":"b"}`, `{"id":3,"n":"c"}`)
		w := written(t, key, map[string]any{"id": 1, "n": "a"}, map[string]any{"id": 2, "n": "B"}, map[string]any{"id": 4, "n": "d"})
		batch := newBatch(t)
		counts, err := Compare(prev, w, false, batch)
		if err != nil {
			t.Fatal(err)
		}
		if counts != (Counts{Inserts: 1, Updates: 1, Deletes: 1}) {
			t.Fatalf("counts = %+v", counts)
		}
		want := []string{
			`{"op":"delete","key":{"id":3}}`,
			`{"op":"upsert","key":{"id":2},"row":{"id":2,"n":"B"}}`,
			`{"op":"upsert","key":{"id":4},"row":{"id":4,"n":"d"}}`,
		}
		if got := batchLines(t, batch); !slices.Equal(got, want) {
			t.Fatalf("batch = %v", got)
		}
	})
	t.Run("finds nothing in an unchanged table", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"a"}`)
		counts, err := Compare(prev, written(t, key, map[string]any{"id": 1, "n": "a"}), false, newBatch(t))
		if err != nil || counts.Changed() {
			t.Fatalf("Compare = (%+v, %v)", counts, err)
		}
	})
	// Rows leave a time window while they still exist at the source.
	t.Run("reports no deletes for a windowed table", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"a"}`, `{"id":2,"n":"b"}`)
		counts, err := Compare(prev, written(t, key, map[string]any{"id": 2, "n": "b"}), true, newBatch(t))
		if err != nil || counts.Changed() {
			t.Fatalf("Compare = (%+v, %v)", counts, err)
		}
	})
	// A source paging while rows arrive can return a row twice; its last copy is the row.
	t.Run("takes the last copy of a repeated key", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"a"}`)
		w := written(t, key, map[string]any{"id": 1, "n": "a"}, map[string]any{"id": 1, "n": "b"})
		counts, err := Compare(prev, w, false, newBatch(t))
		if err != nil || counts != (Counts{Updates: 1}) {
			t.Fatalf("Compare = (%+v, %v)", counts, err)
		}
	})
}

func TestMerge(t *testing.T) {
	key := []string{"id"}
	mergeVersioned := func(t *testing.T, prev string, set *ChangeSet, version string) (*Writer, Counts, []string) {
		t.Helper()
		w, err := NewWriter(t.TempDir(), 100, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		w.key = key
		batch := newBatch(t)
		counts, err := Merge(prev, set, w, batch, version, nil)
		if err != nil {
			t.Fatal(err)
		}
		return w, counts, batchLines(t, batch)
	}
	mergeInto := func(t *testing.T, prev string, set *ChangeSet) (*Writer, Counts, []string) {
		t.Helper()
		return mergeVersioned(t, prev, set, "")
	}
	newSet := func(t *testing.T) *ChangeSet {
		t.Helper()
		set, err := NewChangeSet(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = set.Close() })
		return set
	}
	// Merging must leave the table a full read would have produced.
	t.Run("applies upserts and deletes onto the previous rows", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"a"}`, `{"id":2,"n":"b"}`, `{"id":3,"n":"c"}`)
		set := newSet(t)
		_ = set.Upsert(map[string]any{"id": 2, "n": "B"})
		_ = set.Upsert(map[string]any{"id": 4, "n": "d"})
		_ = set.Delete(map[string]any{"id": 3})
		w, counts, batch := mergeInto(t, prev, set)
		if counts != (Counts{Inserts: 1, Updates: 1, Deletes: 1}) {
			t.Fatalf("counts = %+v", counts)
		}
		if got := writerLines(t, w); !slices.Equal(got, []string{`{"id":1,"n":"a"}`, `{"id":2,"n":"B"}`, `{"id":4,"n":"d"}`}) {
			t.Fatalf("rows = %v", got)
		}
		if len(batch) != 3 {
			t.Fatalf("batch = %v", batch)
		}
	})
	// A change read hands over the same JSON a full read does, line breaks
	// included: the row is one line to both, so reading it again is no change.
	t.Run("reads a row whose JSON has line breaks as a full read wrote it", func(t *testing.T) {
		row := []byte("{\"id\":1,\"doc\":{\n  \"x\": 1\n}}")
		full, err := NewWriter(t.TempDir(), 10, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer full.Close()
		if err := full.WriteJSON(row); err != nil {
			t.Fatal(err)
		}
		stored := writerLines(t, full)
		set := newSet(t)
		_ = set.UpsertJSON(row)
		_ = set.UpsertJSON([]byte("{\"id\":2,\"doc\":[\n]}"))
		w, counts, batch := mergeInto(t, snapshotFile(t, stored...), set)
		if counts != (Counts{Inserts: 1}) || len(batch) != 1 {
			t.Fatalf("counts = %+v, batch = %q, want the second row alone", counts, batch)
		}
		if got, want := writerLines(t, w), []string{stored[0], `{"id":2,"doc":[ ]}`}; !slices.Equal(got, want) {
			t.Fatalf("rows = %q, want %q", got, want)
		}
	})
	// A replayed export carries rows older than the ones stored; they must not
	// undo newer details, and an old delete must not remove a newer row.
	t.Run("keeps a stored row newer than the change", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"new","v":5}`, `{"id":2,"n":"kept","v":7}`, `{"id":3,"n":"old","v":1}`)
		set := newSet(t)
		_ = set.Upsert(map[string]any{"id": 1, "n": "stale", "v": 4})
		_ = set.DeleteVersion(map[string]any{"id": 2}, 6)
		_ = set.Upsert(map[string]any{"id": 3, "n": "newer", "v": 2})
		w, counts, batch := mergeVersioned(t, prev, set, "v")
		want := []string{`{"id":1,"n":"new","v":5}`, `{"id":2,"n":"kept","v":7}`, `{"id":3,"n":"newer","v":2}`}
		if got := writerLines(t, w); counts != (Counts{Updates: 1}) || !slices.Equal(got, want) || len(batch) != 1 {
			t.Fatalf("counts = %+v, rows = %v, batch = %v", counts, got, batch)
		}
		set = newSet(t)
		_ = set.DeleteVersion(map[string]any{"id": 2}, 7)
		if _, counts, _ := mergeVersioned(t, prev, set, "v"); counts != (Counts{Deletes: 1}) {
			t.Fatalf("a delete as new as the row: counts = %+v", counts)
		}
	})
	// The last change to a key is the source's state, whatever came before it in the same read.
	t.Run("keeps the last change to a key", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"a"}`)
		set := newSet(t)
		_ = set.Upsert(map[string]any{"id": 1, "n": "x"})
		_ = set.Delete(map[string]any{"id": 1})
		_ = set.Upsert(map[string]any{"id": 1, "n": "y"})
		w, counts, _ := mergeInto(t, prev, set)
		if counts != (Counts{Updates: 1}) || !slices.Equal(writerLines(t, w), []string{`{"id":1,"n":"y"}`}) {
			t.Fatalf("counts = %+v", counts)
		}
	})
	// Overlapping reads and re-fetches return rows that did not change; they must not refresh a graph.
	t.Run("counts a row read again unchanged as no change", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"a"}`)
		set := newSet(t)
		_ = set.Upsert(map[string]any{"id": 1, "n": "a"})
		_, counts, batch := mergeInto(t, prev, set)
		if counts.Changed() || len(batch) != 0 {
			t.Fatalf("counts = %+v, batch = %v", counts, batch)
		}
	})
	t.Run("ignores a delete of a row that was never there", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"a"}`)
		set := newSet(t)
		_ = set.Delete(map[string]any{"id": 9})
		_, counts, _ := mergeInto(t, prev, set)
		if counts.Changed() {
			t.Fatalf("counts = %+v", counts)
		}
	})
	// WorkOS sends no member events when a group goes; the cascade removes them by column.
	t.Run("deletes every row a cascade names", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"group":"g1"}`, `{"id":2,"group":"g1"}`, `{"id":3,"group":"g2"}`)
		set := newSet(t)
		_ = set.DeleteWhere("group", "g1")
		w, counts, batch := mergeInto(t, prev, set)
		if counts != (Counts{Deletes: 2}) || !slices.Equal(writerLines(t, w), []string{`{"id":3,"group":"g2"}`}) {
			t.Fatalf("counts = %+v, rows = %v", counts, writerLines(t, w))
		}
		if !strings.Contains(strings.Join(batch, "\n"), `"key":{"id":1}`) {
			t.Fatalf("batch = %v", batch)
		}
	})
	// Cascades of many values over several columns: each row's column is read once.
	t.Run("deletes every row any of many cascades names, by column", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"group":"g7"}`, `{"id":2,"group":"g\u0038"}`, `{"id":3,"group":"g2000"}`,
			`{"id":4,"team":7}`, `{"id":5,"team":"7"}`, `{"id":6}`)
		set := newSet(t)
		for i := range 1000 {
			_ = set.DeleteWhere("group", fmt.Sprintf("g%d", i))
		}
		_ = set.DeleteWhere("team", 7)
		w, counts, _ := mergeInto(t, prev, set)
		want := []string{`{"id":3,"group":"g2000"}`, `{"id":5,"team":"7"}`, `{"id":6}`}
		if counts != (Counts{Deletes: 3}) || !slices.Equal(writerLines(t, w), want) {
			t.Fatalf("counts = %+v, rows = %v", counts, writerLines(t, w))
		}
	})
	// A part of the source the read got nothing about stays out of a cascade that spans it.
	t.Run("spares the rows of a part it is told of, asked before or after", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"group":"g1","of":"a"}`, `{"id":2,"group":"g1","of":"b"}`, `{"id":3,"group":"g2","of":"b"}`, `{"id":4,"group":"g1","of":"c"}`, `{"id":5,"group":"g1","of":"b"}`)
		set := newSet(t)
		_ = set.Spare("of", "c")
		_ = set.DeleteWhere("group", "g1")
		_ = set.Spare("of", "b")
		_ = set.Delete(map[string]any{"id": 5})
		w, counts, _ := mergeInto(t, prev, set)
		want := []string{`{"id":2,"group":"g1","of":"b"}`, `{"id":3,"group":"g2","of":"b"}`, `{"id":4,"group":"g1","of":"c"}`}
		if counts != (Counts{Deletes: 2}) || !slices.Equal(writerLines(t, w), want) {
			t.Fatalf("counts = %+v, rows = %v", counts, writerLines(t, w))
		}
	})
	// A row the cascade names but the set upserts again survives: the upsert is newer.
	t.Run("keeps an upsert over a cascade", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"group":"g1"}`)
		set := newSet(t)
		_ = set.DeleteWhere("group", "g1")
		_ = set.Upsert(map[string]any{"id": 1, "group": "g1", "n": "back"})
		w, _, _ := mergeInto(t, prev, set)
		if got := writerLines(t, w); len(got) != 1 || !strings.Contains(got[0], "back") {
			t.Fatalf("rows = %v", got)
		}
	})
	// A database's own JSON is kept byte for byte, so its hash matches a full read's.
	t.Run("keeps a database's row bytes", func(t *testing.T) {
		prev := snapshotFile(t, `{"id": 1, "n": "a"}`)
		set := newSet(t)
		_ = set.UpsertJSON([]byte(`{"id": 1, "n": "a"}`))
		_, counts, _ := mergeInto(t, prev, set)
		if counts.Changed() {
			t.Fatalf("counts = %+v", counts)
		}
	})
}

// A full read keeps the stored rows of what it couldn't read this time:
// each row whose column holds a kept value, byte for byte, beside the rows
// it wrote; a row only one where matches is kept once.
func TestKeep(t *testing.T) {
	prev := snapshotFile(t, `{"id": 1, "drive": "a", "site": "s"}`, `{"id":2,"drive":"b"}`, `{"id":3,"site":"s"}`, `{"id":4,"drive":null}`)
	w, err := NewWriter(t.TempDir(), 100, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if err := w.Write(map[string]any{"id": 5, "drive": "c"}); err != nil {
		t.Fatal(err)
	}
	var kept []string
	if err := Keep(prev, []Where{{Column: "drive", Value: "a"}, {Column: "site", Value: "s"}}, w, func(fields map[string]json.RawMessage) {
		kept = append(kept, string(fields["id"]))
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{`{"drive":"c","id":5}`, `{"id": 1, "drive": "a", "site": "s"}`, `{"id":3,"site":"s"}`}
	if got := writerLines(t, w); !slices.Equal(got, want) || !slices.Equal(kept, []string{"1", "3"}) {
		t.Fatalf("rows = %v, kept = %v", got, kept)
	}
	// The kept rows count toward the writer's limits.
	small, err := NewWriter(t.TempDir(), 1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = small.Close() })
	if err := Keep(prev, []Where{{Column: "site", Value: "s"}}, small, func(map[string]json.RawMessage) {}); !errors.Is(err, ErrRowLimit) {
		t.Fatalf("err = %v, want the row limit", err)
	}
}

func TestKeepUnwritten(t *testing.T) {
	prev := snapshotFile(t, `{"id": 1, "name": "old"}`, `{"id":2,"name":"gone from view"}`, `{"id":"3","name":"a string key"}`)
	w, err := NewWriter(t.TempDir(), 100, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	key := []string{"id"}
	written := map[[16]byte]struct{}{}
	// The read wrote 1 as a map and 3 as JSON: whichever way a key was
	// written, the stored row with that key isn't kept.
	for _, row := range []map[string]any{{"id": json.Number("1"), "name": "new"}} {
		k, err := KeyHash(key, row)
		if err != nil {
			t.Fatal(err)
		}
		written[k] = struct{}{}
		if err := w.Write(row); err != nil {
			t.Fatal(err)
		}
	}
	line := []byte(`{"id":"3","name":"read again"}`)
	k, err := LineKey(line, key)
	if err != nil {
		t.Fatal(err)
	}
	written[k] = struct{}{}
	if err := w.WriteJSON(line); err != nil {
		t.Fatal(err)
	}
	var kept []string
	if err := KeepUnwritten(prev, key, written, w, func(fields map[string]json.RawMessage) {
		kept = append(kept, string(fields["id"]))
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{`{"id":"3","name":"read again"}`, `{"id":1,"name":"new"}`, `{"id":2,"name":"gone from view"}`}
	if got := writerLines(t, w); !slices.Equal(got, want) || !slices.Equal(kept, []string{"2"}) {
		t.Fatalf("rows = %v, kept = %v", got, kept)
	}
	if err := KeepUnwritten(prev, nil, written, w, func(map[string]json.RawMessage) {}); err == nil {
		t.Fatal("a keyless table kept its unwritten rows")
	}
	if _, err := LineKey([]byte(`not json`), key); err == nil {
		t.Fatal("a malformed row has a key")
	}
	// The kept rows count toward the writer's limits.
	small, err := NewWriter(t.TempDir(), 1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = small.Close() })
	if err := KeepUnwritten(prev, key, nil, small, func(map[string]json.RawMessage) {}); !errors.Is(err, ErrRowLimit) {
		t.Fatalf("err = %v, want the row limit", err)
	}
}

// The first rows of a table show every column, by the row that shows it best,
// and the rows are otherwise as they were.
func TestShowColumns(t *testing.T) {
	const n = 3
	for _, tc := range []struct {
		name string
		rows []string
		// front is where the rows moved to the front were; none when the
		// first n show every column.
		front []int
	}{
		{"an empty table", nil, nil},
		{"no more rows than are read", []string{`{"id":1}`, `{"id":2}`, `{"id":3,"a":{}}`}, nil},
		{"a column of the last row", []string{`{"id":1}`, `{"id":2}`, `{"id":3}`, `{"id":4,"a":"x"}`}, []int{0, 3}},
		{"values kept as written", []string{`{"id": 1.0}`, `{"id":2}`, `{"id":3}`, `{"q\"<é>": 1e2,"id":4}`}, []int{0, 3}},
		{"an object over an earlier value and null", []string{`{"id":1,"a":null}`, `{"id":2,"a":"x"}`, `{"id":3}`, `{"id":4,"a": {"b":1}}`, `{"id":5,"a":{}}`}, []int{0, 3}},
		{"an array over an earlier value", []string{`{"id":1,"a":true}`, `{"id":2}`, `{"id":3}`, `{"id":4,"a":[]}`}, []int{0, 3}},
		{"a value over an earlier null", []string{`{"id":1,"a":null}`, `{"id":2}`, `{"id":3}`, `{"id":4,"a":0}`}, []int{0, 3}},
		{"a column only ever null", []string{`{"id":1}`, `{"id":2}`, `{"id":3}`, `{"id":4,"a":null}`}, []int{0, 3}},
		{"rows without a field", []string{`{}`, `{}`, `{}`, `{"a":1}`}, []int{3}},
		{"an early row that alone shows a column stays in front", []string{`{"id":1}`, `{"id":2}`, `{"id":3,"a":1}`, `{"id":4,"b":1}`}, []int{0, 2, 3}},
		{"first rows that show every column", []string{`{"id":1}`, `{"id":2}`, `{"id":3,"a":{"b":1}}`, `{"id":4,"a":{"c":1}}`}, nil},
		{"more columns than rows are read", []string{`{"a":1}`, `{"b":1}`, `{"c":1}`, `{"c":2}`, `{"d":1}`}, []int{0, 1, 2, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Moving rows takes no more of either limit than they took.
			var size int64
			for _, r := range tc.rows {
				size += int64(len(r)) + 1
			}
			dir := t.TempDir()
			w, err := NewWriter(dir, int64(len(tc.rows)), size)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range tc.rows {
				if err := w.WriteJSON([]byte(r)); err != nil {
					t.Fatal(err)
				}
			}
			before, err := w.Hash([]string{"id"})
			if err != nil {
				t.Fatal(err)
			}
			if err := w.ShowColumns(n); err != nil {
				t.Fatal(err)
			}
			var want, rest []string
			for i, r := range tc.rows {
				if slices.Contains(tc.front, i) {
					want = append(want, r)
				} else {
					rest = append(rest, r)
				}
			}
			want = append(want, rest...)
			store := memStore{}
			if err := w.Upload(context.Background(), store, "k"); err != nil {
				t.Fatal(err)
			}
			if got := readLines(t, bytes.NewReader(store["k"])); !slices.Equal(got, want) || w.Rows() != int64(len(want)) {
				t.Fatalf("rows = %q (%d), want %q", got, w.Rows(), want)
			}
			after, err := w.Hash([]string{"id"})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(Digest(after, false), Digest(before, false)) {
				t.Error("moving rows changed the digest")
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Errorf("temp files = %v, %v; want the snapshot alone", entries, err)
			}
			if err := w.Close(); err != nil {
				t.Error(err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Errorf("temp files left = %v, %v", entries, err)
			}
		})
	}
	t.Run("a row that is no object", func(t *testing.T) {
		w, err := NewWriter(t.TempDir(), 2, 100)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		for _, r := range []string{`{"id":1}`, `[1]`} {
			if err := w.WriteJSON([]byte(r)); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.ShowColumns(1); err == nil {
			t.Error("ShowColumns took it")
		}
	})
}

func TestMergeDense(t *testing.T) {
	key := []string{"id"}
	// merge applies set to prev with these dense columns, and returns the
	// rows, their digest, the counts and the batch lines.
	merge := func(t *testing.T, prev string, rows []string, version string, dense []string) ([]string, []byte, Counts, []string) {
		t.Helper()
		set, err := NewChangeSet(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = set.Close() })
		for _, r := range rows {
			if err := set.UpsertJSON([]byte(r)); err != nil {
				t.Fatal(err)
			}
		}
		w, err := NewWriter(t.TempDir(), 100, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		w.SetKey(key)
		batch := newBatch(t)
		counts, err := Merge(prev, set, w, batch, version, dense)
		if err != nil {
			t.Fatal(err)
		}
		pairs, err := w.Hash(key)
		if err != nil {
			t.Fatal(err)
		}
		return writerLines(t, w), Digest(pairs, true), counts, batchLines(t, batch)
	}
	// The engine catalogs a table from its first rows, which a merge copies
	// first: a column missing from the oldest rows would never be cataloged.
	// Padding changes no row's content, so it is no change.
	t.Run("pads every previous row to the declared columns", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":"a","x":1}`, `{"id":"b","x":2,"y":"s"}`, `{"id": "c"} `)
		insert := `{"id":"d","x":3,"y":null,"z":null}`
		dense := []string{"id", "x", "y", "z"}
		rows, digest, counts, batch := merge(t, prev, []string{insert}, "", dense)
		want := []string{
			`{"id": "c","x":null,"y":null,"z":null}`,
			`{"id":"a","x":1,"y":null,"z":null}`,
			`{"id":"b","x":2,"y":"s","z":null}`,
			insert,
		}
		if !slices.Equal(rows, want) {
			t.Fatalf("rows = %v", rows)
		}
		plainRows, plainDigest, plainCounts, plainBatch := merge(t, prev, []string{insert}, "", nil)
		if counts != plainCounts || counts != (Counts{Inserts: 1}) || !slices.Equal(batch, plainBatch) || len(batch) != 1 {
			t.Fatalf("counts = %+v against %+v, batch = %v against %v", counts, plainCounts, batch, plainBatch)
		}
		if bytes.Equal(digest, plainDigest) || slices.Equal(rows, plainRows) {
			t.Fatal("padding left the table's digest as it was")
		}
	})
	// A field name is the sender's text; written raw, a quote would end the
	// name early and corrupt the row.
	t.Run("escapes a column's name", func(t *testing.T) {
		name := `we"ird\<b>`
		rows, _, _, _ := merge(t, snapshotFile(t, `{"id":"a"}`), []string{`{"id":"b"}`}, "", []string{"id", name})
		if rows[0] != `{"id":"a","we\"ird\\<b>":null}` {
			t.Fatalf("padded row = %s", rows[0])
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(rows[0]), &fields); err != nil {
			t.Fatal(err)
		}
		if v, ok := fields[name]; !ok || v != nil {
			t.Fatalf("fields = %v", fields)
		}
	})
	// A row that already carries a column, null or not, keeps its bytes, and
	// an empty row gains no stray comma.
	t.Run("pads only the columns a row lacks", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":"a","x":null}`, `{}`, `{ "id":"w" }`)
		rows, _, counts, _ := merge(t, prev, []string{`{"id":"z","x":0}`}, "", []string{"id", "x"})
		want := []string{`{ "id":"w" ,"x":null}`, `{"id":"a","x":null}`, `{"id":"z","x":0}`, `{"id":null,"x":null}`}
		if !slices.Equal(rows, want) || counts != (Counts{Inserts: 1}) {
			t.Fatalf("rows = %v, counts = %+v", rows, counts)
		}
	})
	// A change read again after the table learned a column carries it as
	// null; it must publish, or the stored rows would stay unpadded.
	t.Run("counts a change that only adds padding as an update", func(t *testing.T) {
		rows, _, counts, batch := merge(t, snapshotFile(t, `{"id":"a","x":1}`), []string{`{"id":"a","x":1,"y":null}`}, "", []string{"id", "x", "y"})
		if !slices.Equal(rows, []string{`{"id":"a","x":1,"y":null}`}) || counts != (Counts{Updates: 1}) || len(batch) != 1 {
			t.Fatalf("rows = %v, counts = %+v, batch = %v", rows, counts, batch)
		}
	})
	// A stored row kept over an older change is a previous row too.
	t.Run("pads a stored row kept over an older change", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"v":5}`)
		rows, _, counts, batch := merge(t, prev, []string{`{"id":1,"n":null,"v":4}`}, "v", []string{"id", "n", "v"})
		if !slices.Equal(rows, []string{`{"id":1,"v":5,"n":null}`}) || counts.Changed() || len(batch) != 0 {
			t.Fatalf("rows = %v, counts = %+v, batch = %v", rows, counts, batch)
		}
	})
	// A null line parses as no fields; padding it would write a broken row.
	t.Run("refuses a previous row that is not an object", func(t *testing.T) {
		set, err := NewChangeSet(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = set.Close() })
		_ = set.UpsertJSON([]byte(`{"id":"b"}`))
		w := written(t, key)
		if _, err := Merge(snapshotFile(t, `null`), set, w, newBatch(t), "", []string{"id"}); err == nil || !strings.Contains(err.Error(), "not a JSON object") {
			t.Fatalf("Merge = %v", err)
		}
	})
	// Padding needs each row's parsed fields, which only a keyed merge has.
	t.Run("refuses dense columns on a keyless table", func(t *testing.T) {
		set, err := NewChangeSet(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = set.Close() })
		w := written(t, nil)
		if _, err := Merge(snapshotFile(t, `{"a":1}`), set, w, newBatch(t), "", []string{"a"}); err == nil || !strings.Contains(err.Error(), "need the table's key") {
			t.Fatalf("Merge = %v", err)
		}
	})
}

// memStore is a Store of gzipped objects held in memory.
type memStore map[string][]byte

func (m memStore) Put(_ context.Context, key string, body io.ReadSeeker) error {
	b, err := io.ReadAll(body)
	m[key] = b
	return err
}

func (m memStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	b, ok := m[key]
	if !ok {
		return nil, fmt.Errorf("no object %s", key)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m memStore) Delete(_ context.Context, key string) error {
	delete(m, key)
	return nil
}

// gzLines is lines as a stored change batch.
func gzLines(lines ...string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	for _, l := range lines {
		_, _ = gz.Write([]byte(l + "\n"))
	}
	_ = gz.Close()
	return buf.Bytes()
}

func TestMergeBatches(t *testing.T) {
	// An apply sends one change per key: what the table holds after the last batch.
	t.Run("keeps each key's last change", func(t *testing.T) {
		store := memStore{
			"b1": gzLines(`{"op":"upsert","key":{"id":1},"row":{"id":1,"n":"a"}}`, `{"op":"upsert","key":{"id":2},"row":{"id":2,"n":"b"}}`),
			"b2": gzLines(`{"op":"delete","key":{"id":1}}`, `{"op":"upsert","key":{"id":3},"row":{"id":3,"n":"c"}}`),
			"b3": gzLines(`{"op":"upsert","key":{"id":2},"row":{"id":2,"n":"B"}}`),
		}
		dst := filepath.Join(t.TempDir(), "changes.jsonl")
		n, err := MergeBatches(context.Background(), store, []string{"b1", "b2", "b3"}, dst)
		if err != nil || n != 3 {
			t.Fatalf("MergeBatches = (%d, %v)", n, err)
		}
		got, _ := os.ReadFile(dst)
		want := `{"op":"delete","key":{"id":1}}` + "\n" + `{"op":"upsert","key":{"id":2},"row":{"id":2,"n":"B"}}` + "\n" +
			`{"op":"upsert","key":{"id":3},"row":{"id":3,"n":"c"}}` + "\n"
		if string(got) != want {
			t.Fatalf("change file =\n%s", got)
		}
	})
	// A batch swept since the position can't be replayed; the caller sends the snapshot.
	t.Run("fails on a batch that is gone", func(t *testing.T) {
		_, err := MergeBatches(context.Background(), memStore{}, []string{"gone"}, filepath.Join(t.TempDir(), "changes.jsonl"))
		if err == nil {
			t.Fatal("merged a batch that is gone")
		}
	})
}

func TestMergeVersionedTimestampsAndOutOfOrderBatch(t *testing.T) {
	runMerge := func(t *testing.T, prev string, set *ChangeSet, version string) (*Writer, Counts, []string) {
		t.Helper()
		w, err := NewWriter(t.TempDir(), 100, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		w.SetKey([]string{"id"})
		batch := newBatch(t)
		counts, err := Merge(prev, set, w, batch, version, nil)
		if err != nil {
			t.Fatal(err)
		}
		return w, counts, batchLines(t, batch)
	}

	t.Run("keeps newer RFC 3339 updated_at row", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":"gid://shopify/Order/1","status":"paid","updated_at":"2026-12-02T10:00:00Z"}`)
		set, err := NewChangeSet(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = set.Close() })
		if err := set.Upsert(map[string]any{
			"id":         "gid://shopify/Order/1",
			"status":     "pending",
			"updated_at": "2026-12-01T10:00:00Z",
		}); err != nil {
			t.Fatal(err)
		}
		w, counts, batch := runMerge(t, prev, set, "updated_at")
		want := []string{`{"id":"gid://shopify/Order/1","status":"paid","updated_at":"2026-12-02T10:00:00Z"}`}
		if counts.Changed() || len(batch) != 0 || !slices.Equal(writerLines(t, w), want) {
			t.Fatalf("stale RFC 3339 row overwrote newer row: counts=%+v rows=%v batch=%v", counts, writerLines(t, w), batch)
		}
	})

	t.Run("keeps newer version when older version follows in same ChangeSet", func(t *testing.T) {
		prev := snapshotFile(t, `{"id":1,"n":"v4","v":4}`)
		set, err := NewChangeSet(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = set.Close() })
		if err := set.Upsert(map[string]any{"id": 1, "n": "v5", "v": 5}); err != nil {
			t.Fatal(err)
		}
		if err := set.Upsert(map[string]any{"id": 1, "n": "v3", "v": 3}); err != nil {
			t.Fatal(err)
		}

		w, counts, batch := runMerge(t, prev, set, "v")
		want := []string{`{"id":1,"n":"v5","v":5}`}
		if counts != (Counts{Updates: 1}) || len(batch) != 1 || !slices.Equal(writerLines(t, w), want) {
			t.Fatalf("newer in-batch update lost: counts=%+v rows=%v batch=%v", counts, writerLines(t, w), batch)
		}
	})
}
