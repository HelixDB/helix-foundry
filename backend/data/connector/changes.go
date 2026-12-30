package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/events"
)

// Capture is how a table is followed between full reads. The values are the
// plan catalog's capture methods.
type Capture string

const (
	// CaptureFull reads every row; the table can't be followed.
	CaptureFull Capture = "full"
	// CaptureCursor reads rows the source says changed after a point.
	CaptureCursor Capture = "cursor"
	// CaptureEvents reads the source's change events.
	CaptureEvents Capture = "events"
	// CaptureLog reads a database's replication log.
	CaptureLog Capture = "log"
)

// ErrCursorExpired means the source no longer holds the changes after the
// cursor; the syncer reads every table in full and starts again.
var ErrCursorExpired = errors.New("connector: change cursor expired")

// PositionLostError is ErrCursorExpired when the source dropped the position
// the cursor held, such as a purged binlog; Reason becomes the last reset.
type PositionLostError struct{ Reason string }

func (e *PositionLostError) Error() string { return ErrCursorExpired.Error() + ": " + e.Reason }
func (e *PositionLostError) Unwrap() error { return ErrCursorExpired }

// KeepLastReset gives next, the cursor a full read began from, the last reset
// its CDC status shows: the one Start recorded, else the lost position that
// expired the change read, else prev's. A cursor without a "cdc" object is
// returned as it is.
func KeepLastReset(next, prev json.RawMessage, expired error) json.RawMessage {
	var cursor, status map[string]json.RawMessage
	if json.Unmarshal(next, &cursor) != nil || json.Unmarshal(cursor["cdc"], &status) != nil || status == nil || status["last_reset"] != nil {
		return next
	}
	var lost *PositionLostError
	if errors.As(expired, &lost) {
		status["last_reset_at"], status["last_reset"] = encodeJSON(time.Now().UTC()), encodeJSON(lost.Reason)
	} else {
		var old struct {
			CDC map[string]json.RawMessage `json:"cdc"`
		}
		if json.Unmarshal(prev, &old) != nil || old.CDC["last_reset"] == nil {
			return next
		}
		status["last_reset_at"], status["last_reset"] = old.CDC["last_reset_at"], old.CDC["last_reset"]
	}
	cursor["cdc"] = encodeJSON(status)
	return encodeJSON(cursor)
}

// encodeJSON encodes values that cannot fail to: times, strings, and maps of decoded JSON.
func encodeJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// ChangeWriter takes one change read's changes, per table, in the order the
// source reports them; the last change to a key wins. A DocumentKind Puts
// the documents of the rows it upserts, as its full read does; a change read
// has no cap, and a row that loses its text keeps its document until the
// next full read.
type ChangeWriter interface {
	DocumentWriter
	Upsert(table string, row map[string]any) error
	// UpsertJSON takes a row the source already encoded, as its full read does.
	UpsertJSON(table string, row []byte) error
	Delete(table string, key map[string]any) error
	// DeleteWhere removes every row whose column holds value: a cascade the
	// source doesn't report row by row.
	DeleteWhere(table, column string, value any) error
	// Reset says the change read can't follow table this time; the syncer
	// reads it in full in the same sync.
	Reset(table, reason string)
}

// ChangeGapWriter reports a table's changes a read could not get. What the
// read did write still merges and the stored rows it left out stay, so the
// reader's cursor must make a later read ask for the unread changes again.
type ChangeGapWriter interface {
	// ChangeGap reports one. The syncer remembers a gap with a period and
	// reports it until a read covers it; one without is reported once, so
	// every change read must ask for it again.
	ChangeGap(table string, gap ReadGap)
	// ChangeRead says the read asked again for every period of table from
	// from on: of those, only the ones it reports as gaps are still open.
	ChangeRead(table string, from time.Time)
}

// ReadGap is a part of a table a read could not get, and why: the period
// from Start to End, or no period in particular.
type ReadGap struct {
	Reason string    `json:"reason"`
	Start  time.Time `json:"start,omitzero"`
	End    time.Time `json:"end,omitzero"`
}

// openGaps is the field of a change cursor that holds the gaps no read has
// filled yet, by table. A kind's own cursor never uses the name.
const openGaps = "open_gaps"

// OpenGaps are the gaps cursor keeps, by table; empty for one without any.
func OpenGaps(cursor json.RawMessage) map[string][]ReadGap {
	var c struct {
		Gaps map[string][]ReadGap `json:"open_gaps"`
	}
	if json.Unmarshal(cursor, &c) != nil || c.Gaps == nil {
		return map[string][]ReadGap{}
	}
	return c.Gaps
}

// KeepOpenGaps is cursor, a JSON object or none, keeping gaps in place of
// those it keeps. One left with nothing else is no cursor.
func KeepOpenGaps(cursor json.RawMessage, gaps map[string][]ReadGap) json.RawMessage {
	fields := map[string]json.RawMessage{}
	if len(cursor) > 0 && (json.Unmarshal(cursor, &fields) != nil || fields == nil) {
		return cursor
	}
	_, kept := fields[openGaps]
	delete(fields, openGaps)
	switch {
	case len(gaps) > 0:
		fields[openGaps] = encodeJSON(gaps)
	case !kept:
		return cursor
	case len(fields) == 0:
		return nil
	}
	return encodeJSON(fields)
}

// FullReadGap means a source did not verify a table's coverage. The
// syncer keeps its previous snapshot, if any, and reports the gap.
type FullReadGap struct{ Message string }

func (e *FullReadGap) Error() string { return e.Message }

// UnreadKeeper is the RowWriter of a keyed table read in full in parts, of
// which the source may refuse one: the others still publish.
type UnreadKeeper interface {
	// KeepUnread, asked before the read writes a row, keeps each stored row
	// the read leaves out that unread says belongs to a part it could not
	// read, beside those an UnwrittenKeeper keeps. unread is called once the
	// read is over.
	//
	// from is where the periods the read asks for start, zero for a read of
	// the whole table: a gap from before it stays open.
	KeepUnread(from time.Time, unread func(row map[string]json.RawMessage) bool) error
	// Unread reports such a part on the sync's result, and on those after it
	// until a read covers it. A read that got no part at all returns a
	// FullReadGap after them: the stored rows then all stay, and a table
	// without any isn't published.
	Unread(gap ReadGap)
}

// FullReadFloor checkpoints monthly coverage before a connector reads it.
type FullReadFloor interface {
	HoldFullReadFloor(natural time.Time) (time.Time, error)
}

// FullReadFloors returns the stored monthly coverage, independent of change cursors.
func FullReadFloors(cursor json.RawMessage) map[string]time.Time {
	var c struct {
		Floors map[string]time.Time `json:"full_read_floors"`
	}
	if json.Unmarshal(cursor, &c) != nil || c.Floors == nil {
		return map[string]time.Time{}
	}
	return c.Floors
}

// KeepFullReadFloors replaces the monthly coverage in the cursor envelope.
func KeepFullReadFloors(cursor json.RawMessage, floors map[string]time.Time) json.RawMessage {
	fields := map[string]json.RawMessage{}
	if len(cursor) > 0 && (json.Unmarshal(cursor, &fields) != nil || fields == nil) {
		return cursor
	}
	delete(fields, "full_read_floors")
	if len(floors) > 0 {
		fields["full_read_floors"] = encodeJSON(floors)
	}
	if len(fields) == 0 {
		return nil
	}
	return encodeJSON(fields)
}

// FullReadGapCursor corrects the cursor for tables a full read left out, all
// or in part. WithoutFullReadCoverage drops those whose full read was skipped:
// their next change read must request a full read before following changes.
type FullReadGapCursor interface {
	WithoutFullReadCoverage(cursor json.RawMessage, tables []string) (json.RawMessage, error)
	// WithPriorBounds is cursor with tables' changes starting where prior's
	// did, if prior follows them under the same settings: a full read that
	// left a part unread replaced the changes read since, and one that first
	// published a table is followed from where it began.
	WithPriorBounds(cursor, prior json.RawMessage, tables []string) (json.RawMessage, error)
}

// VersionedWriter is a ChangeWriter that deletes a row of a table with a
// Version column only when the delete is not older than the stored row.
type VersionedWriter interface {
	DeleteVersion(table string, key map[string]any, version any) error
}

// ColumnWriter is a ChangeWriter that a kind can tell the columns its rows
// carry. A Dense table's stored rows are padded to them, and they replace
// the table's stored columns, types included. Other tables ignore them.
type ColumnWriter interface {
	Columns(table string, columns []Column)
}

// FullReadTeller is a ChangeWriter that says which tables their sync reads
// in full once Changes returns, whatever it writes of them: those due for a
// reconcile, and new ones. A kind may then ask its source for none of such a
// table's changes, as long as the cursor it returns starts that table's next
// read no later than it would have.
type FullReadTeller interface {
	ReadsInFull(table string) bool
}

// readsInFull reports a table w's sync reads in full anyway (FullReadTeller).
func readsInFull(w ChangeWriter, table string) bool {
	teller, ok := w.(FullReadTeller)
	return ok && teller.ReadsInFull(table)
}

// CoverageChangeWriter is a ChangeWriter that a kind tells the days a change
// read or a Window asked its source for every row of, as CoverageWriter: only
// when it asked for all of those days again, or for every row new in them.
type CoverageChangeWriter interface {
	Covers(table string, from, through time.Time)
}

// coversChanges tells w the days of table a read asked for where w takes
// them (CoverageChangeWriter).
func coversChanges(w ChangeWriter, table string, from, through time.Time) {
	if c, ok := w.(CoverageChangeWriter); ok {
		c.Covers(table, from, through)
	}
}

// deleteVersion deletes key as of version where w can compare versions.
func deleteVersion(w ChangeWriter, table string, key map[string]any, version any) error {
	if vw, ok := w.(VersionedWriter); ok {
		return vw.DeleteVersion(table, key, version)
	}
	return w.Delete(table, key)
}

// Start is where change reads begin after a full read.
type Start struct {
	Cursor json.RawMessage
	// Source, when set, is the source the full read must use: one bound to a
	// database snapshot that matches Cursor.
	Source *Source
	// Close releases what Start holds open until the full read ends; nil when nothing is.
	Close func()
}

// ChangeReader is a kind that can read only what changed. A table it can't
// follow under the given settings is read in full on every sync.
type ChangeReader interface {
	// Capture is how table is followed with src's settings; CaptureFull when it can't be.
	Capture(src Source, table string) Capture
	// Start returns the cursor a full read of tables begins from: every change
	// after it is the next change read's.
	Start(ctx context.Context, src Source, tables []Table) (Start, error)
	// Changes writes every change to tables after cursor and returns where the
	// next read starts. ErrCursorExpired asks for a full read.
	Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error)
}

// BehindReader is a ChangeReader whose change reads start one read behind,
// so a row whose transaction commits after a read is read by the next. A
// full read has no read before it: Start's cursor for a number column is
// behind nothing, so the read after it reads every row again. Behind gives
// that cursor the bound of the cursor stored before the full read where
// that still holds, so a reconcile's next read is one read behind as any
// other, and only a table new to the cursor reads every row twice.
type BehindReader interface {
	// Behind returns next, the cursor a full read began from, with the
	// bounds it takes from prev, the cursor stored before that read (nil or
	// another kind's when there is none to take).
	Behind(next, prev json.RawMessage) json.RawMessage
}

// columnCursor is one table's place in a cursor-column read: its column,
// where the next read starts (After), and the column's highest value in
// the last read (Highest). mysqlColumnCursor and sapHanaColumnCursor
// convert to it.
type columnCursor struct{ Column, After, Highest string }

// behind is next, a full read's cursor, started from prev's bound when next
// is a number column's that starts past nothing (After empty, Highest set)
// and prev followed the same column to a bound no higher than next's
// highest. A higher bound means the column's values went down, as after a
// TRUNCATE, so next keeps reading every row.
func (next columnCursor) behind(prev columnCursor, seen bool) columnCursor {
	bound := cmp.Or(prev.Highest, prev.After)
	if next.After != "" || next.Highest == "" || !seen || prev.Column != next.Column || bound == "" {
		return next
	}
	from, ok := new(big.Rat).SetString(bound)
	highest, okHighest := new(big.Rat).SetString(next.Highest)
	if !ok || !okHighest || from.Cmp(highest) > 0 {
		return next
	}
	next.After = bound
	return next
}

// KeylessFollower is a ChangeReader that follows a table without a key
// too: its Changes writes no row of one and Resets it whenever its content
// may have changed, so a sync keeps its snapshot otherwise. Its Start then
// covers every table it follows, keyless ones included.
type KeylessFollower interface {
	ChangeReader
	FollowsKeyless()
}

// NewTableFollower is a ChangeReader whose Changes takes a table the cursor
// doesn't know into the cursor it returns, which then covers every change to
// that table since before Changes returned, and still follows the others. So
// a table added to a connection is read in full alone, after the change
// read. A new table of any other kind makes the sync read every one in full.
type NewTableFollower interface {
	ChangeReader
	FollowsNewTables()
}

// Releaser is a kind that holds something on the source between change
// reads, such as a replication slot, and must give it up when the connector
// stops following changes.
type Releaser interface {
	Release(ctx context.Context, src Source, cursor json.RawMessage) error
}

// Backlog is what a Pushed kind holds beyond its cursor. It is the events
// package's, so the provider's batch reads answer the events kind directly.
type Backlog = events.Backlog

const (
	BacklogNone = events.BacklogNone // every row is in the tables
	BacklogSome = events.BacklogSome // sync again after the spacing
	BacklogMore = events.BacklogMore // more than one read takes: sync again at once
)

// Pushed is a kind whose rows Helix itself holds: nothing changes at a
// source, so it is followed on every plan, never reconciled, and synced when
// rows arrive.
type Pushed interface {
	ChangeReader
	// Backlog says what waits beyond cursor, the one the sync just stored.
	Backlog(ctx context.Context, src Source, cursor json.RawMessage) (Backlog, error)
}

// IntervalFloor is a kind that must not sync more often than a floor under
// some settings, whatever the plan allows: PostHog's query API, for one.
type IntervalFloor interface {
	MinInterval(src Source) time.Duration
}

// FullReadSpacer is a ChangeReader with tables that cost too much to read in
// full on every sync. One no change read follows, which changes little
// between two, a sync that reads changes keeps as it is while its last full
// read is younger than FullReadEvery (0: it is read every time). A full read
// that failed counts too (FullReadTry). One change reads can follow (Capture)
// is followed only once a full read has stored it, and until then is read as
// the others are, so one whose first read never finishes fails alone.
// Followed, one whose last full read failed isn't read in full again for a
// Reset, only once its reconcile is due.
type FullReadSpacer interface {
	ChangeReader
	FullReadEvery(table string) time.Duration
}

// FullReadTry is the last full read of a FullReadSpacer's table, when it
// failed: at what time, and whether the next comes sooner than FullReadEvery.
// The connector's change cursor keeps it, since a table that never synced
// has no row of its own to say it was tried, and would be read up to its
// limit again on every sync. A table FullReadEvery doesn't space has one too
// while its first read got no part of it (FullReadGap).
type FullReadTry struct {
	At   time.Time `json:"at"`
	Soon bool      `json:"soon,omitempty"`
}

// fullReadTries is the field of a change cursor that holds them, by table. A
// kind's own cursor never uses the name, and ignores it.
const fullReadTries = "full_read_tries"

// FullReadTries are the failed full reads cursor keeps, by table; empty for
// a cursor that keeps none.
func FullReadTries(cursor json.RawMessage) map[string]FullReadTry {
	var c struct {
		Tries map[string]FullReadTry `json:"full_read_tries"`
	}
	if json.Unmarshal(cursor, &c) != nil || c.Tries == nil {
		return map[string]FullReadTry{}
	}
	return c.Tries
}

// KeepFullReadTries is cursor, a JSON object or none, keeping tries in
// place of those it keeps. One left with nothing else is no cursor.
func KeepFullReadTries(cursor json.RawMessage, tries map[string]FullReadTry) json.RawMessage {
	if len(tries) == 0 {
		return keepField(cursor, fullReadTries, nil)
	}
	return keepField(cursor, fullReadTries, encodeJSON(tries))
}

// keepField is cursor, a JSON object or none, with value as its field name,
// or without the field for a nil value. One left with nothing is no cursor.
func keepField(cursor json.RawMessage, name string, value json.RawMessage) json.RawMessage {
	fields := map[string]json.RawMessage{}
	if len(cursor) > 0 && json.Unmarshal(cursor, &fields) != nil {
		return cursor
	}
	_, kept := fields[name]
	delete(fields, name)
	switch {
	case value != nil:
		fields[name] = value
	case !kept:
		return cursor
	case len(fields) == 0:
		return nil
	}
	return encodeJSON(fields)
}

// WindowReader reads some days of its daily tables again, apart from the
// change cursor.
type WindowReader interface {
	Kind
	// Windows says table holds rows by day that Window reads.
	Windows(table string) bool
	// Scope fingerprints whose rows a full read of src stores. Rows are
	// merged only into a table stored under the same scope.
	Scope(src Source) (string, error)
	// Window replaces the days from to to (both inclusive) of tables, each
	// one Windows says, with what the source returns, deleting no other row.
	Window(ctx context.Context, src Source, tables []Table, from, to time.Time, w ChangeWriter) error
}

// ChangeOverlap is how far a time cursor reaches back before the read that
// set it: "updated after" filters and clocks are not exact, and a row read
// twice changes nothing.
var ChangeOverlap = 2 * time.Minute

// FullReadResumer is a ChangeReader whose full read a retry of the same sync
// takes up where the earlier attempt stopped: a table that attempt read in
// full is kept, and the read stores the earlier attempt's cursor, so the next
// change read covers what changed since.
type FullReadResumer interface {
	// KeepsFullRead reports a table an attempt that started at cursor saved
	// read in full as still good for one that starts at cursor fresh.
	KeepsFullRead(saved, fresh json.RawMessage, table string) bool
}

// FullReadResume is the full read of a sync that hasn't finished: the sync,
// when it started and the cursor it took then.
type FullReadResume struct {
	SyncID string          `json:"sync_id"`
	At     time.Time       `json:"at"`
	Cursor json.RawMessage `json:"cursor"`
}

// fullReadResume is the field of a change cursor that holds it. A kind's own
// cursor never uses the name, and ignores it.
const fullReadResume = "full_read_resume"

// FullReadResumeOf is the unfinished full read cursor keeps, if any.
func FullReadResumeOf(cursor json.RawMessage) *FullReadResume {
	var c struct {
		Resume *FullReadResume `json:"full_read_resume"`
	}
	if json.Unmarshal(cursor, &c) != nil {
		return nil
	}
	return c.Resume
}

// KeepFullReadResume is cursor, a JSON object or none, keeping resume in
// place of what it keeps. One left with nothing else is no cursor.
func KeepFullReadResume(cursor json.RawMessage, resume *FullReadResume) json.RawMessage {
	if resume == nil {
		return keepField(cursor, fullReadResume, nil)
	}
	return keepField(cursor, fullReadResume, encodeJSON(resume))
}

// FullReadPart is what an attempt read of a table before it failed
// (PartKeeper): the sync, the table, the object that holds the rows and the
// kind's note of them. The sweep deletes the object after a while.
type FullReadPart struct {
	SyncID string          `json:"sync_id"`
	Table  string          `json:"table"`
	Key    string          `json:"key"`
	Note   json.RawMessage `json:"note"`
}

// fullReadPart is the field of a change cursor that holds it. A kind's own
// cursor never uses the name, and ignores it.
const fullReadPart = "full_read_part"

// FullReadPartOf is the part of a table cursor keeps, if any.
func FullReadPartOf(cursor json.RawMessage) *FullReadPart {
	var c struct {
		Part *FullReadPart `json:"full_read_part"`
	}
	if json.Unmarshal(cursor, &c) != nil {
		return nil
	}
	return c.Part
}

// KeepFullReadPart is cursor, a JSON object or none, keeping part in place
// of the one it keeps. One left with nothing else is no cursor.
func KeepFullReadPart(cursor json.RawMessage, part *FullReadPart) json.RawMessage {
	if part == nil {
		return keepField(cursor, fullReadPart, nil)
	}
	return keepField(cursor, fullReadPart, encodeJSON(part))
}
