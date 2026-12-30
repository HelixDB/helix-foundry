package connector

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// notedRows is a Staging that counts the rows staged.
type notedRows struct {
	staged    int
	replaying bool
}

func (n *notedRows) Staged() { n.staged++ }

func (n *notedRows) Replay(write func() error) error {
	n.replaying = true
	defer func() { n.replaying = false }()
	return write()
}

// replayed is a RowWriter that fails a row written outside a Replay, and
// every one with err.
type replayed struct {
	rowSink
	t     *testing.T
	noted *notedRows
	err   error
}

func (w *replayed) WriteJSON(row []byte) error {
	if !w.noted.replaying {
		w.t.Errorf("wrote %s outside a replay", row)
	}
	if w.err != nil {
		return w.err
	}
	return w.rowSink.WriteJSON(row)
}

// Every document Convex sent counts once, those a newer revision, a delete
// or a truncate then took from the read too.
func TestConvexStagedRows(t *testing.T) {
	f := newConvexFake(t)
	f.sync = func(cursor string, _ []string) (int, string) {
		if cursor == "" {
			return http.StatusOK, convexPageJSON("snapshotting", "c1", nil,
				convexDoc("users", "u0", `"name":"Old"`), convexDoc("users", "u1", `"name":"Old"`))
		}
		return http.StatusOK, convexPageJSON("upToDate", "c2", []string{"users"},
			convexDoc("users", "u1", `"name":"Ada"`), convexDoc("users", "u1", `"name":"Ada L."`),
			convexDoc("users", "u2", `"name":"Bea"`), convexGone("users", "u2"))
	}
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
	table := Table{Name: "users", PrimaryKey: []string{"_id"}}
	full := errors.New("the disk is full")
	for name, c := range map[string]struct {
		start bool
		err   error
	}{"alone": {}, "from Start's read": {start: true}, "to a writer that fails": {err: full}} {
		t.Run(name, func(t *testing.T) {
			noted := &notedRows{}
			ctx, src := WithStaging(context.Background(), noted), src
			if c.start {
				start, err := k.Start(ctx, src, []Table{table})
				if err != nil {
					t.Fatal(err)
				}
				defer start.Close()
				if src = *start.Source; noted.staged != 5 {
					t.Fatalf("Start staged %d rows, want 5", noted.staged)
				}
			}
			w := &replayed{t: t, noted: noted, err: c.err}
			if _, err := k.Sync(ctx, src, table, w); !errors.Is(err, c.err) {
				t.Fatalf("Sync = %v, want %v", err, c.err)
			}
			if want := map[bool]int{true: 1}[c.err == nil]; noted.staged != 5 || noted.replaying || len(w.rows) != want {
				t.Fatalf("staged %d rows, want 5; wrote %v, replaying %v", noted.staged, w.rows, noted.replaying)
			}
		})
	}
}

// slackUpserts is a ChangeWriter that counts its upserts outside a Replay.
type slackUpserts struct {
	*slackChanges
	noted    *notedRows
	replayed int
	direct   int
}

func (w *slackUpserts) Upsert(table string, row map[string]any) error {
	if w.noted.replaying {
		w.replayed++
	} else {
		w.direct++
	}
	return w.slackChanges.Upsert(table, row)
}

// A message Slack gave counts once: as it is held, or, past what the read
// holds, as it is written. One of a day whose rows stay as they are counts too.
func TestSlackStagedRows(t *testing.T) {
	saved := slackHeldBytes
	slackHeldBytes = 1000
	t.Cleanup(func() { slackHeldBytes = saved })
	noted := &notedRows{}
	w := &slackUpserts{slackChanges: newSlackChanges(&granolaDocs{}), noted: noted}
	h := &slackHeldRows{w: w, staging: noted, from: "2026-10-28", rows: map[string]map[string][]map[string]any{}}
	row := func(ts, day, text string) map[string]any {
		return map[string]any{"message_id": ts, "channel_id": "C1", "ts": ts, "day": day, "text": text}
	}
	for _, c := range []struct {
		row                      map[string]any
		staged, replayed, direct int
	}{
		{row("1", "2026-10-28", "held"), 1, 0, 0},
		{row("2", "2026-10-27", "an older day"), 2, 0, 0},
		{row("3", "2026-10-28", strings.Repeat("a", 1000)), 3, 2, 0},
		{row("4", "2026-10-28", "past the bound"), 3, 2, 1},
		{row("5", "2026-10-27", "an older day"), 4, 2, 1},
	} {
		if err := h.Write(c.row); err != nil {
			t.Fatal(err)
		}
		if noted.staged != c.staged || w.replayed != c.replayed || w.direct != c.direct {
			t.Fatalf("after %v: staged %d, replayed %d, written %d; want %d, %d, %d",
				c.row["ts"], noted.staged, w.replayed, w.direct, c.staged, c.replayed, c.direct)
		}
	}
}

// A read no one follows stages and replays all the same.
func TestStagingOfNone(t *testing.T) {
	s, failed := stagingOf(context.Background()), errors.New("failed")
	s.Staged()
	if err := s.Replay(func() error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("Replay = %v", err)
	}
}
