package connector

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const mollieReplay = 7 * 24 * time.Hour

var errMollieOlder = errors.New("Mollie: end of newest-first replay window")

func (*mollieKind) Capture(_ Source, table string) Capture {
	switch table {
	// Mollie's documentation shows a balance's transactions newest first but
	// doesn't promise it. Out of that order a change read would stop early, and
	// the table's next reconcile brings in what it missed.
	case "balance_transactions",
		"payments", "refunds", "chargebacks", "captures",
		"settlement_payments", "settlement_captures", "settlement_refunds", "settlement_chargebacks":
		return CaptureCursor
	default:
		return CaptureFull
	}
}

// FullReadEvery has these tables followed only once a full read has stored
// them (FullReadSpacer), so a first read Mollie fails leaves the others to
// publish. Nothing waits: every sync reads a table not yet followed. The two
// ledgers are followed from the start, which is what takes the first cursor.
func (k *mollieKind) FullReadEvery(table string) time.Duration {
	if k.Capture(Source{}, table) == CaptureFull || table == "payments" || table == "balance_transactions" {
		return 0
	}
	return time.Nanosecond
}

// mollieCursor is when the last successful read started. Cursors stored
// before it was an object are the time alone.
type mollieCursor struct {
	At time.Time `json:"at"`
}

func mollieReadAt(cursor json.RawMessage) time.Time {
	var at time.Time
	if json.Unmarshal(cursor, &at) == nil {
		return at
	}
	var c mollieCursor
	if json.Unmarshal(cursor, &c) != nil {
		return time.Time{}
	}
	return c.At
}

func (*mollieKind) Start(_ context.Context, _ Source, _ []Table) (Start, error) {
	return Start{Cursor: encodeJSON(mollieCursor{At: time.Now().UTC()})}, nil
}

// Changes replays each table's newest rows. One whose list Mollie refuses or
// answers unreadably is reset, so it is read in full and fails alone.
func (k *mollieKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	now := time.Now().UTC()
	prior := mollieReadAt(cursor)
	if prior.IsZero() {
		return nil, ErrCursorExpired
	}
	if now.Before(prior) {
		now = prior
	}
	// Anchor the overlap to the previous successful read's start, not this
	// run's wall clock, so downtime does not create a gap.
	since := prior.Add(-mollieReplay)
	for _, table := range tables {
		t := mollieTableOf(table.Name)
		err := k.syncRows(ctx, src, t, since, func(row map[string]any) error {
			return w.Upsert(table.Name, row)
		})
		var alone *TableLimitError
		switch {
		case errors.Is(err, errMollieList) && errors.As(tableAlone(ctx, t.name, err), &alone):
			w.Reset(table.Name, alone.Message)
		case err != nil:
			return nil, err
		}
	}
	return encodeJSON(mollieCursor{At: now}), nil
}

func mollieBefore(o mollieObject, field string, since time.Time) bool {
	if since.IsZero() {
		return false
	}
	created, err := time.Parse(time.RFC3339Nano, o.text(field))
	return err == nil && created.Before(since)
}
