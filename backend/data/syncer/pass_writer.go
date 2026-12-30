package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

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
	// short is what the source counts beyond this read, and uncounted that
	// its count couldn't be read (connector.Shortfaller).
	short            string
	missing          []model.TableShortfall
	uncounted        bool
	countUnavailable bool
	// asked are the days the read asked its source for, nil when it names
	// none (connector.CoverageWriter).
	asked *askedDays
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
	beforeScope   string
	beforeValues  map[string]time.Time
	parent        *passWriter
	parentColumn  string
	// keepAll keeps every unwritten row where neither narrows them
	// (KeepUnwritten); unread keeps those of a part the source refused
	// (KeepUnread), beside the rest, and gaps are those parts.
	keepAll bool
	unread  func(map[string]json.RawMessage) bool
	gaps    []connector.ReadGap
	// unreadFrom is where the periods the read asks for start (KeepUnread).
	unreadFrom time.Time
	// keptKeys are the keys of the stored rows keepRows kept, once it ran
	// (keptDone, with its error keptErr): the rows a child table keeps by.
	keptKeys map[[16]byte]struct{}
	keptDone bool
	// keptStored says the last snapshot was there to keep rows of.
	keptStored bool
	keptErr    error
	// keptColumns are the columns of those rows, for a table whose columns
	// are known only from its rows (connector.Table.Learned); nil for others.
	keptColumns map[string]bool
	// progress notes each row the source gave (run.progress).
	progress *progress
	// stored are the rows of the table's last snapshot
	// (connector.StoredReader); part and partNote what an earlier attempt of
	// the sync read of the table, and note how far this one is
	// (connector.PartKeeper). Each is nil when there is none.
	stored, part   *storedRows
	partNote, note json.RawMessage
}

func (w *passWriter) EachStored(fn func(row []byte) error) error { return w.stored.each(fn) }

func (w *passWriter) Part() json.RawMessage { return w.partNote }

func (w *passWriter) EachPartRow(fn func(row []byte) error) error { return w.part.each(fn) }

func (w *passWriter) NotePart(note json.RawMessage) { w.note = note }

// storedRows are the rows of the object at key, copied to a local file when
// first read.
type storedRows struct {
	ctx       context.Context
	s         *Syncer
	key, path string
}

// each calls fn with every row; nil has none.
func (o *storedRows) each(fn func(row []byte) error) error {
	if o == nil {
		return nil
	}
	if o.path == "" {
		path, err := snapshot.Download(o.ctx, o.s.Snapshots, o.key, o.s.TempDir)
		if err != nil {
			return err
		}
		o.path = path
	}
	return snapshot.EachRow(o.path, fn)
}

func (o *storedRows) close() {
	if o.path != "" {
		_ = os.Remove(o.path) // best-effort: scratch file
	}
}

// Short keeps what the source counts beyond this read (connector.Shortfaller).
func (w *passWriter) Short(why string, missing []model.TableShortfall) {
	w.short, w.missing = why, missing
}

// Covers keeps the days this read asked for (connector.CoverageWriter).
func (w *passWriter) Covers(from, through, kept time.Time) {
	w.asked = &askedDays{from: from, through: through, kept: kept}
}

// Uncounted keeps that nothing says whether this read is short.
func (w *passWriter) Uncounted(unavailable bool) { w.uncounted, w.countUnavailable = true, unavailable }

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
func (w *passWriter) KeepUnread(from time.Time, unread func(map[string]json.RawMessage) bool) error {
	w.unread, w.unreadFrom = unread, from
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

func (w *passWriter) HoldFullReadFloor(natural time.Time) (time.Time, error) {
	if w.holdFloor == nil {
		return time.Time{}, errors.New("full report floor requires a per-table read")
	}
	return w.holdFloor(natural)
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

// KeepUnwrittenBeforeFor keeps old rows before the cutoff for their scope
// value. The caller fills cutoffs during the read; keepStored uses it after.
func (w *passWriter) KeepUnwrittenBeforeFor(column, scope string, cutoffs map[string]time.Time) error {
	if err := w.KeepUnwritten(); err != nil {
		return err
	}
	w.beforeColumns = []string{column}
	w.beforeScope = scope
	w.beforeValues = cutoffs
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
type discard struct {
	progress         *progress
	short            string
	missing          []model.TableShortfall
	uncounted        bool
	countUnavailable bool
}

func (d *discard) Write(map[string]any) error { d.progress.read(); return nil }

func (d *discard) WriteJSON([]byte) error { d.progress.read(); return nil }

// Short keeps the shortfall: the earlier attempt's own is gone with it, and
// what it published may miss the same rows (connector.Shortfaller).
func (d *discard) Short(why string, missing []model.TableShortfall) {
	d.short, d.missing = why, missing
}

// Uncounted keeps that nothing says whether what was published is short.
func (d *discard) Uncounted(unavailable bool) { d.uncounted, d.countUnavailable = true, unavailable }

// FailTable drops nothing: the table is already published.
func (d *discard) FailTable(*connector.TableLimitError) error { return nil }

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
	pw.keptStored = true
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
	case !w.before.IsZero() || w.beforeValues != nil:
		before := w.before
		if w.beforeValues != nil {
			var value string
			if err := json.Unmarshal(fields[w.beforeScope], &value); err != nil {
				return false, nil
			}
			var ok bool
			if before, ok = w.beforeValues[value]; !ok {
				return false, nil
			}
		}
		for _, column := range w.beforeColumns {
			var text string
			if json.Unmarshal(fields[column], &text) != nil {
				continue
			}
			at, err := connector.ParseRowTime(text)
			if err != nil {
				// A date is that day in the window's timezone, which before carries.
				at, err = time.ParseInLocation(time.DateOnly, text, before.Location())
			}
			if err == nil && at.Before(before) {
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
