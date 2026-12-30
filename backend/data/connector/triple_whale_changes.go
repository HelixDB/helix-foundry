package connector

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// tripleWhaleSizedDays are the days a table found to fit is followed before
// it is sized again, which bounds the days a change read covers.
const tripleWhaleSizedDays = 30

// tripleWhaleCursor is what the next change read knows of each table's
// snapshot, for the settings and models it was read with.
//
// The syncer fails a table over a limit of Foundry's alone and stores the
// cursor all the same, so a cursor that only moved on could leave days
// unread between an old snapshot and the changes merged into it, and the
// kind isn't told which tables were stored. So a table is followed only from
// a day the kind itself read all of it and saw that it fits (Sized): every
// change read after that starts 90 days before that day, not before the last
// read, so whatever was or wasn't stored since, no day goes missing.
type tripleWhaleCursor struct {
	Settings TripleWhaleSettings         `json:"settings"`
	Models   [4]string                   `json:"models"`
	Sized    map[string]tripleWhaleSized `json:"sized,omitempty"`
}

// tripleWhaleSized is the shop day a table was sized, and whether it fits.
type tripleWhaleSized struct {
	Day  string `json:"day"`
	Fits bool   `json:"fits"`
}

func tripleWhaleCursorOf(s TripleWhaleSettings) tripleWhaleCursor {
	return tripleWhaleCursor{
		Settings: s,
		Models:   [4]string{tripleWhaleReports[1].model, tripleWhaleReports[2].model, tripleWhaleReports[3].model, tripleWhaleReports[4].model},
	}
}

// Capture follows the two base tables, not the campaign ones: a change read replaces at least the 90 days
// before today, which late conversions and refunds restate.
func (*tripleWhaleKind) Capture(src Source, table string) Capture {
	if src.Allows(CaptureCursor) && (table == "daily_spend" || table == "order_attribution") {
		return CaptureCursor
	}
	return CaptureFull
}

// Start sizes no table: whether the full read it begins is stored isn't
// known until it ends, so the first change read does.
func (k *tripleWhaleKind) Start(_ context.Context, src Source, _ []Table) (Start, error) {
	s, _, _, err := tripleWhaleDates(src, time.Now())
	if err != nil {
		return Start{}, err
	}
	cursor, err := json.Marshal(tripleWhaleCursorOf(s))
	return Start{Cursor: cursor}, err
}

func (k *tripleWhaleKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	s, first, today, err := tripleWhaleDates(src, time.Now())
	if err != nil {
		return nil, err
	}
	next := tripleWhaleCursorOf(s)
	next.Sized = map[string]tripleWhaleSized{}
	var prev tripleWhaleCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.Settings != s || prev.Models != next.Models {
		return nil, fmt.Errorf("Triple Whale cursor belongs to other settings or models: %w", ErrCursorExpired)
	}
	c := k.client(src, s)
	for _, t := range tables {
		sized := prev.Sized[t.Name]
		day, err := time.Parse(time.DateOnly, sized.Day)
		age := int(today.Sub(day) / (24 * time.Hour))
		if err != nil || age != 0 && (!sized.Fits || age < 0 || age > tripleWhaleSizedDays) {
			fits, err := c.fits(ctx, src.Limits, t.Name, first, today)
			if err != nil {
				return nil, err
			}
			next.Sized[t.Name] = tripleWhaleSized{Day: today.Format(time.DateOnly), Fits: fits}
			w.Reset(t.Name, "it was just sized, and its snapshot may be older")
			continue
		}
		next.Sized[t.Name] = sized
		if !sized.Fits {
			w.Reset(t.Name, "it is over the most one table may hold")
			continue
		}
		// Its next read starts from the same day as this one would have.
		if readsInFull(w, t.Name) {
			continue
		}
		since := day.AddDate(0, 0, -tripleWhaleDays)
		if since.Before(first) {
			since = first
		}
		if err := c.follow(ctx, t.Name, since, today, w); err != nil {
			return nil, err
		}
		coversChanges(w, t.Name, since, today.AddDate(0, 0, -1))
	}
	return json.Marshal(next)
}

// follow replaces a table's days from since up to until.
func (c *tripleWhaleClient) follow(ctx context.Context, table string, since, until time.Time, w ChangeWriter) error {
	for day := since; day.Before(until); day = day.AddDate(0, 0, 1) {
		if err := w.DeleteWhere(table, "day", day.Format(time.DateOnly)); err != nil {
			return err
		}
	}
	return c.readRange(ctx, since, until, w.Upsert, func(t string) bool { return t == table })
}

// fits reads a table's days from first up to until, no further than a limit,
// and says whether it leaves a hundredth of each limit free: the syncer's own
// read comes minutes later and may find a few rows more.
func (c *tripleWhaleClient) fits(ctx context.Context, limits Limits, table string, first, until time.Time) (bool, error) {
	stage, staging := tripleWhaleStage{limits: limits, buffer: bufio.NewWriter(io.Discard)}, stagingOf(ctx)
	err := c.readRange(ctx, first, until,
		func(_ string, row map[string]any) error {
			staging.Staged()
			return stage.write(row)
		},
		func(t string) bool { return t == table && !stage.over() })
	return (limits.MaxRows <= 0 || stage.rows <= limits.MaxRows-limits.MaxRows/100) &&
		(limits.MaxBytes <= 0 || stage.size <= limits.MaxBytes-limits.MaxBytes/100), err
}
