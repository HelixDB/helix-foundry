package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// metaAdsReread is how many days back every change read reads insights
// again: Meta updates a day's insights for 28 days (late conversions), and
// not after.
const metaAdsReread = 30

// metaAdsCursor is where the next change read begins: the UTC day it was
// taken on, the insights tables it follows, and the accounts and history
// start it was taken for: a change read of other accounts, or of an earlier
// start, would leave out their days before the last 30.
type metaAdsCursor struct {
	Accounts     []string `json:"accounts"`
	HistoryStart string   `json:"history_start"`
	Since        string   `json:"since"`
	Tables       []string `json:"tables"`
}

// metaAdsCursorAt is the cursor of the report tables among tables, for
// accounts and s, taken on today.
func metaAdsCursorAt(tables []Table, accounts []metaAdsAccount, s MetaAdsSettings, today time.Time) (json.RawMessage, error) {
	c := metaAdsCursor{HistoryStart: s.HistoryStart, Since: today.Format(time.DateOnly), Accounts: []string{}, Tables: []string{}}
	for _, a := range accounts {
		c.Accounts = append(c.Accounts, a.id)
	}
	slices.Sort(c.Accounts)
	for _, t := range tables {
		if _, ok := metaAdsReportOf(t.Name); ok {
			c.Tables = append(c.Tables, t.Name)
		}
	}
	return json.Marshal(c)
}

// Capture follows the insights tables by date; the object tables are small,
// and Meta lists no changes to them, so they are read in full.
func (k *metaAdsKind) Capture(_ Source, table string) Capture {
	if _, ok := metaAdsReportOf(table); ok {
		return CaptureCursor
	}
	return CaptureFull
}

// Start takes the cursor before the full read lists anything: today, and
// the accounts the settings read now.
func (k *metaAdsKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	today := metaAdsDay(metaAdsNow())
	s, _, err := metaAdsSettingsOf(src.Settings)
	if err != nil {
		return Start{}, err
	}
	accounts, err := k.client(src).accounts(ctx, s, metaAdsAccountFields)
	if err != nil {
		return Start{}, err
	}
	cursor, err := metaAdsCursorAt(tables, accounts, s, today)
	return Start{Cursor: cursor}, err
}

// Changes reads each followed insights table again from the last 30 days,
// or from the day before the cursor's when that is earlier (a connector
// that didn't sync for a while), to today, never before the history start
// or the first whole month Meta serves, for every account, and upserts
// each row: a day read again replaces the row it was, and an ad's day of
// ad_insights_daily with nothing in it (metaAdsNothing) goes. Nothing else is
// deleted: a row Meta stops returning for a day it rereads (an action type gone
// from an ad's day) stays until the next full read, the daily reconcile. A
// table the cursor doesn't follow is reset and read in full, and an object
// table always is; a cursor of other accounts or another history start is
// expired. Catalog product insights are never read again here: a product
// report is Meta's heaviest, one day a report, and the daily reconcile's
// full read reads their whole window (metaAdsReport.servedFrom) again, so
// a change read reading them too would only read them twice.
func (k *metaAdsKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	today := metaAdsDay(metaAdsNow())
	var prev metaAdsCursor
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("decode meta ads change cursor: %w", ErrCursorExpired)
	}
	since, err := time.Parse(time.DateOnly, prev.Since)
	if err != nil {
		return nil, fmt.Errorf("meta ads change cursor without its day: %w", ErrCursorExpired)
	}
	s, start, err := metaAdsSettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	c := k.client(src)
	accounts, err := c.accounts(ctx, s, metaAdsAccountFields)
	if err != nil {
		return nil, err
	}
	next, err := metaAdsCursorAt(tables, accounts, s, today)
	if err != nil {
		return nil, err
	}
	var now metaAdsCursor
	_ = json.Unmarshal(next, &now) // just encoded
	if prev.HistoryStart != s.HistoryStart || !slices.Equal(prev.Accounts, now.Accounts) {
		return nil, fmt.Errorf("meta ads change cursor of other accounts or another history start: %w", ErrCursorExpired)
	}
	reread := slices.MinFunc([]time.Time{today.AddDate(0, 0, -metaAdsReread), since.AddDate(0, 0, -1)}, time.Time.Compare)
	for _, table := range tables {
		r, ok := metaAdsReportOf(table.Name)
		switch {
		case !ok:
			w.Reset(table.Name, "Meta's ad objects are read in full")
			continue
		case !slices.Contains(prev.Tables, table.Name):
			w.Reset(table.Name, "the table has no change cursor yet")
			continue
		case r.products, readsInFull(w, table.Name):
			continue
		}
		from := slices.MaxFunc([]time.Time{start, r.servedFrom(today, s), reread}, time.Time.Compare)
		coversChanges(w, table.Name, from, today)
		sink := metaAdsSink{
			write: func(row map[string]any) error { return w.Upsert(table.Name, row) },
			nothing: func(row map[string]any) error {
				return w.Delete(table.Name, map[string]any{"ad_id": row["ad_id"], "date": row["date"]})
			},
		}
		for _, a := range accounts {
			if err := c.report(ctx, a.id, r, from, today, sink); err != nil {
				return nil, err
			}
		}
	}
	return next, nil
}

// KeepsFullRead keeps an insights table read for the same accounts and
// history start, by a cursor that follows every table fresh does. Catalog product insights are read again: no change read
// covers them.
func (k *metaAdsKind) KeepsFullRead(saved, fresh json.RawMessage, table string) bool {
	var a, b metaAdsCursor
	if json.Unmarshal(saved, &a) != nil || json.Unmarshal(fresh, &b) != nil {
		return false
	}
	r, ok := metaAdsReportOf(table)
	return ok && !r.products && a.HistoryStart == b.HistoryStart && slices.Equal(a.Accounts, b.Accounts) &&
		!slices.ContainsFunc(b.Tables, func(t string) bool { return !slices.Contains(a.Tables, t) })
}
