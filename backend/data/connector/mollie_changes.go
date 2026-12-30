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

func (*mollieKind) Start(_ context.Context, _ Source, _ []Table) (Start, error) {
	return Start{Cursor: encodeJSON(time.Now().UTC())}, nil
}

func (k *mollieKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	now := time.Now().UTC()
	var prior time.Time
	if err := json.Unmarshal(cursor, &prior); err != nil || prior.IsZero() {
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
		if err := k.syncRows(ctx, src, t, since, func(row map[string]any) error {
			return w.Upsert(table.Name, row)
		}); err != nil {
			return nil, err
		}
	}
	return encodeJSON(now), nil
}

func mollieBefore(o mollieObject, field string, since time.Time) bool {
	if since.IsZero() {
		return false
	}
	created, err := time.Parse(time.RFC3339Nano, o.text(field))
	return err == nil && created.Before(since)
}
