package connector

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// googleAdsCursor is where a Google Ads connector's change reads stand: the
// UTC day each daily table was last read through, and the accounts, login
// customer and history start it was read with. A change read of other
// accounts or settings would leave days out, so it expires the cursor.
type googleAdsCursor struct {
	Customers    []string `json:"customers"`
	Login        string   `json:"login"`
	HistoryStart string   `json:"history_start"`
	// RecentDays are the settings' recent_days, 0 for the default: a wider
	// window has days no change read reads.
	RecentDays int               `json:"recent_days,omitempty"`
	Read       map[string]string `json:"read"`
}

// Capture follows the daily tables, which change only in their recent
// days, where the plan allows cursors. Entity tables are small and have no
// changed-since filter, so every sync reads them in full.
func (k *googleAdsKind) Capture(src Source, table string) Capture {
	if t, ok := googleAdsTableOf(table); ok && t.daily && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

// googleAdsCursorAt is the cursor of tables read through today with s.
func googleAdsCursorAt(tables []Table, today time.Time, s GoogleAdsSettings) (json.RawMessage, error) {
	c := googleAdsCursor{Customers: s.CustomerIDs, Login: s.LoginCustomerID, HistoryStart: s.HistoryStart, RecentDays: s.RecentDays,
		Read: make(map[string]string, len(tables))}
	for _, t := range tables {
		if d, ok := googleAdsTableOf(t.Name); ok && d.daily {
			c.Read[t.Name] = today.Format(time.DateOnly)
		}
	}
	return json.Marshal(c)
}

// Start takes the cursor before the full read lists anything: the next
// change read reads from googleAdsRestatedDays before today.
func (k *googleAdsKind) Start(_ context.Context, src Source, tables []Table) (Start, error) {
	s, _, err := googleAdsSettingsOf(src.Settings)
	if err != nil {
		return Start{}, err
	}
	cursor, err := googleAdsCursorAt(tables, googleAdsDay(googleAdsNow()), s)
	return Start{Cursor: cursor}, err
}

// Changes reads each followed table again from googleAdsRestatedDays before
// the day it was last read through (no earlier than the table's first day,
// since, or Google's floor) to tomorrow, for every account: it deletes those days
// first, so a row whose metrics restated to zero (which Google leaves out)
// leaves, then upserts every row read; an account Google refuses to read at
// all keeps its stored rows, and the sync says so (eachAccount). A table the cursor has no day for,
// or one last read more than googleAdsFollowedDays ago, is reset and read
// in full, as is one whose query Google refuses for its fields (Sync then
// fails it alone); a cursor of other accounts, login customer or history start is
// expired. Restatements older than the days read again wait for the
// daily reconcile.
func (k *googleAdsKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev googleAdsCursor
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("decode google ads change cursor: %w", ErrCursorExpired)
	}
	c, s, start, err := k.client(src)
	if err != nil {
		return nil, err
	}
	if !prev.of(s) {
		return nil, fmt.Errorf("google ads change cursor of other accounts or settings: %w", ErrCursorExpired)
	}
	today := googleAdsDay(googleAdsNow())
	for _, table := range tables {
		t, known := googleAdsTableOf(table.Name)
		read, err := time.Parse(time.DateOnly, prev.Read[table.Name])
		switch {
		case !known || !t.daily:
			w.Reset(table.Name, "Google Ads has no changes of this table to read")
			continue
		case err != nil:
			w.Reset(table.Name, "the table has no change cursor yet")
			continue
		case today.Sub(read) > googleAdsFollowedDays*24*time.Hour:
			w.Reset(table.Name, "the connector was off too long; reading it in full")
			continue
		case readsInFull(w, table.Name):
			continue
		}
		if columns, ok := w.(ColumnWriter); ok {
			columns.Columns(table.Name, t.schema().Columns)
		}
		if t.observed {
			// Today's day as the entities are now; earlier days stay.
			err = c.observeChanges(ctx, t, s, today, w)
		} else {
			since := slices.MinFunc([]time.Time{read, today}, time.Time.Compare).AddDate(0, 0, -t.restatedDays())
			first := slices.MaxFunc([]time.Time{t.since(start, today, s.recentDays()), t.floor(today)}, time.Time.Compare)
			from, to := slices.MaxFunc([]time.Time{since, first}, time.Time.Compare), today.AddDate(0, 0, 1)
			err = c.replace(ctx, t, s, from, to, w)
		}
		var e *GoogleAdsError
		switch {
		case errors.As(err, &e) && e.Fields:
			// The full read it is given instead fails the table alone.
			w.Reset(table.Name, "Google Ads refused the table's query")
		case err != nil:
			return nil, err
		}
	}
	return googleAdsCursorAt(tables, today, s)
}

// of says the cursor was stored by a read with these settings.
func (c googleAdsCursor) of(s GoogleAdsSettings) bool {
	return slices.Equal(c.Customers, s.CustomerIDs) && c.Login == s.LoginCustomerID && c.HistoryStart == s.HistoryStart &&
		cmp.Or(c.RecentDays, googleAdsRecentDays) == s.recentDays()
}

// googleAdsSpared keeps the stored rows of table of an account a change read
// leaves out (eachAccount) from its deletes by date, and tells w of it; nil
// when w can't.
func googleAdsSpared(w ChangeWriter, table string) func(customer, why string) error {
	gaps, tells := w.(ChangeGapWriter)
	sparing, spares := w.(SparingWriter)
	if !tells || !spares {
		return nil
	}
	return func(customer, why string) error {
		gaps.ChangeGap(table, ReadGap{Reason: why})
		return sparing.Spare(table, "customer_id", customer)
	}
}

// replace deletes t's rows of the days from to to, then upserts every row
// Google returns of them for each account, and tells w those days are read
// (coversChanges) unless an account was left out (eachAccount), whose rows
// stay.
func (c *googleAdsClient) replace(ctx context.Context, t googleAdsTable, s GoogleAdsSettings, from, to time.Time, w ChangeWriter) error {
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		if err := w.DeleteWhere(t.name, "date", day.Format(time.DateOnly)); err != nil {
			return err
		}
	}
	upsert := func(row map[string]any) error { return w.Upsert(t.name, row) }
	whole, err := eachAccount(s.CustomerIDs, upsert, googleAdsSpared(w, t.name), func(customer string, write func(map[string]any) error) error {
		return c.days(ctx, t, customer, from, to, func(r map[string]any) error {
			row, err := t.row(customer, r)
			if err != nil {
				return err
			}
			return write(row)
		})
	})
	if whole {
		coversChanges(w, t.name, from, to)
	}
	return err
}

// Windows are the daily reports; an observed table holds each day as it was
// seen, which Google serves no more.
func (k *googleAdsKind) Windows(table string) bool {
	t, ok := googleAdsTableOf(table)
	return ok && t.daily && !t.observed
}

// Scope is the accounts, login customer, history start and recent days.
func (k *googleAdsKind) Scope(src Source) (string, error) {
	s, _, err := googleAdsSettingsOf(src.Settings)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal([]any{s.CustomerIDs, s.LoginCustomerID, s.HistoryStart, s.recentDays()})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), err
}

// Window reads the days from to to of each table again, no earlier than the
// table's first day or Google's floor and no later than tomorrow.
func (k *googleAdsKind) Window(ctx context.Context, src Source, tables []Table, from, to time.Time, w ChangeWriter) error {
	c, s, start, err := k.client(src)
	if err != nil {
		return err
	}
	today := googleAdsDay(googleAdsNow())
	read := false
	for _, table := range tables {
		t, ok := googleAdsTableOf(table.Name)
		if !ok {
			return invalid("Google Ads has no table %q", table.Name)
		}
		first := slices.MaxFunc([]time.Time{from, t.since(start, today, s.recentDays()), t.floor(today)}, time.Time.Compare)
		last := slices.MinFunc([]time.Time{to, today.AddDate(0, 0, 1)}, time.Time.Compare)
		if t.eachDay {
			last = slices.MinFunc([]time.Time{last, today}, time.Time.Compare)
		}
		if first.After(last) {
			continue
		}
		if columns, ok := w.(ColumnWriter); ok {
			columns.Columns(table.Name, t.schema().Columns)
		}
		if err := c.replace(ctx, t, s, first, last, w); err != nil {
			return err
		}
		read = true
	}
	if !read {
		return invalid("Google Ads has no days of this window to read: it starts at the history start and goes no further back than 37 months")
	}
	return nil
}

// observeChanges replaces an observed table's today with the entities as
// they are now.
func (c *googleAdsClient) observeChanges(ctx context.Context, t googleAdsTable, s GoogleAdsSettings, today time.Time, w ChangeWriter) error {
	if err := w.DeleteWhere(t.name, "date", today.Format(time.DateOnly)); err != nil {
		return err
	}
	upsert := func(row map[string]any) error { return w.Upsert(t.name, row) }
	_, err := eachAccount(s.CustomerIDs, upsert, googleAdsSpared(w, t.name), func(customer string, write func(map[string]any) error) error {
		return c.search(ctx, customer, t.query(time.Time{}, time.Time{}, 0), func(r map[string]any) error {
			row, err := t.row(customer, r)
			if err != nil {
				return err
			}
			return write(row)
		})
	})
	return err
}
