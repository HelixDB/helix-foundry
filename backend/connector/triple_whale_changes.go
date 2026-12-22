package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

type tripleWhaleCursor struct {
	Settings TripleWhaleSettings `json:"settings"`
	Models   [4]string           `json:"models"`
	Through  string              `json:"through"`
}

func tripleWhaleCursorAt(s TripleWhaleSettings, today time.Time) tripleWhaleCursor {
	return tripleWhaleCursor{
		Settings: s,
		Models:   [4]string{tripleWhaleReports[1].model, tripleWhaleReports[2].model, tripleWhaleReports[3].model, tripleWhaleReports[4].model},
		Through:  today.AddDate(0, 0, -1).Format(time.DateOnly),
	}
}

func (*tripleWhaleKind) Capture(src Source, _ string) Capture {
	if src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (*tripleWhaleKind) Start(_ context.Context, src Source, _ []Table) (Start, error) {
	s, _, today, err := tripleWhaleDates(src, time.Now())
	if err != nil {
		return Start{}, err
	}
	cursor, err := json.Marshal(tripleWhaleCursorAt(s, today))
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
	if since := last.AddDate(0, 0, -tripleWhaleDays); since.After(first) {
		first = since
	}
	selected := make(map[string]bool, len(tables))
	for _, t := range tables {
		selected[t.Name] = true
		for day := first; day.Before(today); day = day.AddDate(0, 0, 1) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := w.DeleteWhere(t.Name, "day", day.Format(time.DateOnly)); err != nil {
				return nil, err
			}
		}
	}
	err = k.readRange(ctx, src, s, first, today, w.Upsert, func(table string) bool { return selected[table] })
	if err != nil {
		return nil, err
	}
	return json.Marshal(next)
}
