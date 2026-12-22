package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// tripleWhaleCursor is where the next change read starts, for the settings
// and models it was made with.
type tripleWhaleCursor struct {
	Settings TripleWhaleSettings `json:"settings"`
	Models   [4]string           `json:"models"`
	Through  string              `json:"through"`
	// Over are the tables that were over a limit of Foundry's (tripleWhaleOver).
	// The syncer fails such a table alone and keeps its old snapshot while
	// Through moves on, so once that snapshot is over 90 days old, a change
	// read that fits would publish it without the days between. The kind
	// therefore has a table read in full while it is over a limit, and once
	// more when it no longer is, and never follows its changes in between.
	Over []string `json:"over,omitempty"`
}

func tripleWhaleCursorAt(s TripleWhaleSettings, today time.Time) tripleWhaleCursor {
	return tripleWhaleCursor{
		Settings: s,
		Models:   [4]string{tripleWhaleReports[1].model, tripleWhaleReports[2].model, tripleWhaleReports[3].model, tripleWhaleReports[4].model},
		Through:  today.AddDate(0, 0, -1).Format(time.DateOnly),
	}
}

// Capture follows both tables: a change read replaces the 90 days before the
// last read, which late conversions and refunds restate.
func (*tripleWhaleKind) Capture(src Source, _ string) Capture {
	if src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

// tripleWhaleOver says a table of rows rows of about rowBytes each (0 when
// none was read) is over the most one table may hold, or within a tenth of
// the most bytes, since rowBytes is a mean of recent rows.
func tripleWhaleOver(limits Limits, rows, rowBytes int64) bool {
	return limits.MaxRows > 0 && rows > limits.MaxRows || limits.MaxBytes > 0 && rows*rowBytes > limits.MaxBytes/10*9
}

func (k *tripleWhaleKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	s, first, today, err := tripleWhaleDates(src, time.Now())
	if err != nil {
		return Start{}, err
	}
	next, c := tripleWhaleCursorAt(s, today), k.client(src, s)
	for _, t := range tables {
		rows, err := c.tableRows(ctx, t.Name, first, today)
		if err != nil {
			return Start{}, err
		}
		if tripleWhaleOver(src.Limits, rows, 0) {
			next.Over = append(next.Over, t.Name)
		}
	}
	cursor, err := json.Marshal(next)
	return Start{Cursor: cursor}, err
}

func (k *tripleWhaleKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	s, first, today, err := tripleWhaleDates(src, time.Now())
	if err != nil {
		return nil, err
	}
	next := tripleWhaleCursorAt(s, today)
	var prev tripleWhaleCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.Settings != s || prev.Models != next.Models {
		return nil, fmt.Errorf("Triple Whale cursor belongs to other settings or models: %w", ErrCursorExpired)
	}
	last, err := time.Parse(time.DateOnly, prev.Through)
	if err != nil || prev.Through > next.Through || today.AddDate(0, 0, -91).After(last) {
		return nil, fmt.Errorf("Triple Whale cursor is invalid or older than the recovery window: %w", ErrCursorExpired)
	}
	c := k.client(src, s)
	// The syncer reads a table that is or was over a limit in full in this sync.
	followed := map[string]int64{}
	for _, t := range tables {
		rows, err := c.tableRows(ctx, t.Name, first, today)
		if err != nil {
			return nil, err
		}
		over := tripleWhaleOver(src.Limits, rows, 0)
		if over {
			next.Over = append(next.Over, t.Name)
		}
		if over || slices.Contains(prev.Over, t.Name) {
			w.Reset(t.Name, "it is or was over the most one table may hold")
		} else {
			followed[t.Name] = rows
		}
	}
	if since := last.AddDate(0, 0, -tripleWhaleDays); since.After(first) {
		first = since
	}
	for table := range followed {
		for day := first; day.Before(today); day = day.AddDate(0, 0, 1) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := w.DeleteWhere(table, "day", day.Format(time.DateOnly)); err != nil {
				return nil, err
			}
		}
	}
	written, size := map[string]int64{}, map[string]int64{}
	err = c.readRange(ctx, first, today, func(table string, row map[string]any) error {
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		written[table]++
		size[table] += int64(len(raw)) + 1
		return w.Upsert(table, row)
	}, func(table string) bool { _, ok := followed[table]; return ok })
	if err != nil {
		return nil, err
	}
	for table, rows := range followed {
		if written[table] > 0 && tripleWhaleOver(src.Limits, rows, size[table]/written[table]) {
			next.Over = append(next.Over, table)
			w.Reset(table, "it is about the most one table may hold")
		}
	}
	slices.Sort(next.Over)
	return json.Marshal(next)
}
