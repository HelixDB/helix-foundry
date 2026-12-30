package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"
)

// amazonCursor is where each followed table's change reads stand, and what
// they were taken for: another region or app, marketplace set or history
// start expires it, since its tables hold other rows. Settlements are the
// settlement reports change reads have read, by when Amazon made them,
// kept amazonSettlementMemory.
type amazonCursor struct {
	V            int                          `json:"v"`
	Target       string                       `json:"target"`
	Marketplaces []string                     `json:"marketplaces"`
	HistoryStart string                       `json:"history_start"`
	Tables       map[string]amazonTableCursor `json:"tables"`
	Settlements  map[string]time.Time         `json:"settlements,omitempty"`
}

// amazonTableCursor is one table's: changes after At are the next read's,
// and Read is when its recent window was last read again (or, for a table
// read in full on a schedule, when it last was).
type amazonTableCursor struct {
	At   time.Time `json:"at"`
	Read time.Time `json:"read"`
	// Unread is the start of the first period of the recent window Amazon
	// gave no report for: the next recent read starts there again.
	Unread time.Time `json:"unread,omitzero"`
}

const (
	amazonCursorVersion = 1
	// amazonOrderLag is how far before its cursor an order change read
	// starts: Amazon's last-update times are not exact.
	amazonOrderLag = time.Hour
	// amazonTransactionLag is the most Amazon takes to list a transaction
	// ("financial events may not include orders from the last 48 hours").
	amazonTransactionLag = 48 * time.Hour
	// amazonSettlementLag is how far before its cursor a settlement change
	// read lists reports: one Amazon made before it may be done after.
	amazonSettlementLag = 24 * time.Hour
	// amazonSettlementMemory is how long a read settlement report is
	// remembered: longer than Amazon keeps reports (90 days).
	amazonSettlementMemory = 100 * 24 * time.Hour
)

func (k *amazonSellerKind) Capture(_ Source, table string) Capture {
	if t, ok := amazonTableOf(table); ok && t.follow != amazonFull {
		return CaptureCursor
	}
	return CaptureFull
}

// FullReadEvery spaces the full reads of the inventory ledger: no change
// read follows it, so one that Amazon gives with a gap fails alone, even
// the first (a followed table that never synced can't).
func (k *amazonSellerKind) FullReadEvery(table string) time.Duration {
	if t, ok := amazonTableOf(table); ok && t.follow == amazonFull {
		return t.every
	}
	return 0
}

// Start takes every followed table's cursor before the full read lists
// anything.
func (k *amazonSellerKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	now := time.Now().UTC()
	r, err := k.read(ctx, src)
	if err != nil {
		return Start{}, err
	}
	c := r.cursor()
	for _, t := range tables {
		c.Tables[t.Name] = amazonTableCursor{At: timeCursor(now), Read: now}
	}
	return Start{Cursor: encodeJSON(c)}, nil
}

// cursor is an empty cursor of the read's settings.
func (r *amazonRead) cursor() amazonCursor {
	return amazonCursor{V: amazonCursorVersion, Target: r.settings.Region + "|" + r.settings.ClientID, Marketplaces: r.ids(),
		HistoryStart: r.settings.HistoryStart, Tables: map[string]amazonTableCursor{}}
}

func (k *amazonSellerKind) WithoutFullReadCoverage(raw json.RawMessage, tables []string) (json.RawMessage, error) {
	var cursor amazonCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return nil, err
	}
	for _, table := range tables {
		delete(cursor.Tables, table)
	}
	return encodeJSON(cursor), nil
}

func (k *amazonSellerKind) WithPriorBounds(raw, prior json.RawMessage, tables []string) (json.RawMessage, error) {
	var cursor, was amazonCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return nil, err
	}
	if json.Unmarshal(prior, &was) != nil || was.V != cursor.V || !was.sameSettings(cursor) {
		return raw, nil
	}
	for _, table := range tables {
		if at, ok := was.Tables[table]; ok {
			cursor.Tables[table] = at
		}
	}
	return encodeJSON(cursor), nil
}

func (c amazonCursor) sameSettings(o amazonCursor) bool {
	return c.Target == o.Target && slices.Equal(c.Marketplaces, o.Marketplaces) && c.HistoryStart == o.HistoryStart
}

// Changes reads what Amazon restated since the cursor (see the kind's doc
// comment) and upserts it; nothing at Amazon reports deletes. A table the
// cursor doesn't hold is reset and read in full, as is an order table
// whose cursor is more than a report's 30 days old.
func (k *amazonSellerKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	return k.changesAt(ctx, src, tables, cursor, w, time.Now().UTC())
}

func (k *amazonSellerKind) changesAt(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter, now time.Time) (json.RawMessage, error) {
	var prev amazonCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.V != amazonCursorVersion {
		return nil, fmt.Errorf("decode amazon change cursor: %w", ErrCursorExpired)
	}
	r, err := k.read(ctx, src)
	if err != nil {
		return nil, err
	}
	next := r.cursor()
	if !prev.sameSettings(next) {
		return nil, fmt.Errorf("amazon change cursor of another app, marketplaces or history start: %w", ErrCursorExpired)
	}
	next.Settlements = maps.Clone(prev.Settlements)
	if next.Settlements == nil {
		next.Settlements = map[string]time.Time{}
	}
	floors := FullReadFloors(cursor)
	for _, table := range tables {
		t, known := amazonTableOf(table.Name)
		at, ok := prev.Tables[table.Name]
		fresh := amazonTableCursor{At: timeCursor(now), Read: now}
		switch {
		case !known || t.follow == amazonFull:
			w.Reset(table.Name, "Amazon's "+table.Name+" are read in full on every sync")
			continue
		case t.span == amazonMonthly && floors[table.Name].IsZero():
			w.Reset(table.Name, "the table has no full-report coverage floor")
			next.Tables[table.Name] = fresh
			continue
		case !ok:
			w.Reset(table.Name, "the table has no change cursor yet")
			next.Tables[table.Name] = fresh
			continue
		}
		upsert := func(row map[string]any) error { return w.Upsert(table.Name, row) }
		next.Tables[table.Name] = at
		switch t.follow {
		case amazonUpdated:
			from := maxTime(at.At.Add(-amazonOrderLag), r.historyStart)
			to := now.Add(-ChangeOverlap).Truncate(time.Second)
			if to.Sub(from) > 30*24*time.Hour {
				w.Reset(table.Name, "more than 30 days of order changes, more than one report holds")
				next.Tables[table.Name] = fresh
				continue
			}
			spec := amazonReportSpec{Type: amazonOrdersByUpdate, Marketplaces: r.ids(), Start: from, End: to}
			// The report holds every line of an updated order: its stored
			// lines go first, so a line it no longer has goes too.
			replaced := map[any]bool{}
			order := r.orderRow(func(row map[string]any) error {
				// An order bought before the history start, updated since, stays out as a full read leaves it.
				if bought, err := time.Parse(time.RFC3339, amazonString(row["purchase_date"])); err == nil && bought.Before(r.historyStart) {
					return nil
				}
				if id := row["amazon_order_id"]; !replaced[id] {
					replaced[id] = true
					if err := w.DeleteWhere(table.Name, "amazon_order_id", id); err != nil {
						return err
					}
				}
				return upsert(row)
			})
			missed := false
			var unread func(amazonReportSpec, string)
			if gaps, ok := w.(ChangeGapWriter); ok {
				unread = func(_ amazonReportSpec, reason string) {
					missed = true
					gaps.ChangeGap(table.Name, ReadGap{Reason: reason})
				}
			}
			err := r.client.reports(ctx, []amazonReportSpec{spec}, order, unread)
			if missed {
				continue // next already holds the prior cursor
			}
			if err != nil {
				return nil, err
			}
			coversChanges(w, table.Name, from, to)
			next.Tables[table.Name] = amazonTableCursor{At: to, Read: at.Read}
		case amazonRecent:
			read := at.Read
			var since time.Time
			switch {
			case now.Sub(at.Read) >= t.every:
				since, read = now.AddDate(0, 0, -t.recentDays), now
				if !at.Read.IsZero() && (t.source == amazonFromReport || t.source == amazonFromStream) {
					// Retain the first due report window until its rows publish.
					since = minTime(since, at.Read.Add(t.every).AddDate(0, 0, -t.recentDays))
					if !at.Unread.IsZero() {
						since = minTime(since, at.Unread)
					}
				}
			case t.source == amazonFromTransactions || t.source == amazonFromBreakdowns:
				since = at.At.Add(-amazonTransactionLag)
			default:
				continue // read again once every `every`
			}
			since = maxTime(since, r.historyStart)
			write := upsert
			if t.source == amazonFromBreakdowns {
				// A transaction Amazon restates (deferred, then released)
				// may hold other breakdowns: its stored ones go first.
				replaced := map[any]bool{}
				write = func(row map[string]any) error {
					if id := row["transaction_id"]; !replaced[id] {
						replaced[id] = true
						if err := w.DeleteWhere(table.Name, "transaction_id", id); err != nil {
							return err
						}
					}
					return upsert(row)
				}
			}
			r.gap, r.unread = nil, nil
			if gaps, ok := w.(ChangeGapWriter); ok {
				r.gap = func(gap ReadGap) { gaps.ChangeGap(table.Name, gap) }
				switch t.source {
				case amazonFromReport:
					gaps.ChangeRead(table.Name, since)
				case amazonFromStream:
					gaps.ChangeRead(table.Name, amazonMonthOf(since)) // streamSpecs reads whole months
				}
			}
			if err := r.recent(ctx, t, since, now, write); err != nil {
				return nil, err
			}
			done := amazonTableCursor{At: timeCursor(now), Read: read}
			if len(r.unread) > 0 {
				done.Unread = r.unread[0].Start // the oldest: they are read in order
			} else if first, last, ok := r.asked(t, since, now); ok {
				coversChanges(w, table.Name, first, last)
			}
			next.Tables[table.Name] = done
		case amazonNewReports:
			if err := r.settlements(ctx, at.At.Add(-amazonSettlementLag), next.Settlements, upsert); err != nil {
				return nil, err
			}
			maps.DeleteFunc(next.Settlements, func(_ string, made time.Time) bool { return now.Sub(made) > amazonSettlementMemory })
			next.Tables[table.Name] = amazonTableCursor{At: timeCursor(now), Read: at.Read}
		case amazonResetEvery:
			if now.Sub(at.Read) >= t.every {
				w.Reset(table.Name, fmt.Sprintf("Amazon's %s are read in full every %s", table.Name, t.every))
				next.Tables[table.Name] = fresh
			}
		}
	}
	if len(next.Settlements) == 0 {
		next.Settlements = nil
	}
	return encodeJSON(next), nil
}

// recent reads a followed table's rows from since to now, as its full read
// does over the whole history.
func (r *amazonRead) recent(ctx context.Context, t amazonTable, since, now time.Time, write func(map[string]any) error) error {
	switch t.source {
	case amazonFromTransactions:
		return r.transactions(ctx, since, now, write)
	case amazonFromBreakdowns:
		return r.breakdowns(ctx, since, now, write)
	case amazonFromStream:
		return r.stream(ctx, t, since, now, write)
	case amazonFromKiosk:
		return r.kiosk(ctx, t, since, now, write)
	case amazonFromReport:
		var specs []amazonReportSpec
		for _, w := range amazonWindows(since, now, t.windowDays) {
			specs = append(specs, amazonReportSpec{Type: t.report, Marketplaces: r.ids(), Start: w[0], End: w[1]})
		}
		return r.reports(ctx, specs, amazonDedupe(t.key, write))
	}
	return fmt.Errorf("amazon %s has no recent read", t.name)
}
