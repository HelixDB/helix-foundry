package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"
)

// apolloFollowed are the tables a change read follows: contacts with their
// list and sequence links (read newest first by their last update), and
// deals (filtered by the day of their last update). The rest are read in
// full on every sync: small, or with no time to read changes by.
var apolloFollowed = []string{"contacts", "contact_lists", "sequence_contacts", "deals"}

// apolloNow is the clock change reads take their cursor from. Tests set it.
var apolloNow = time.Now

// apolloCursor is where each followed table's next change read begins, and
// the Apollo team it was taken in.
type apolloCursor struct {
	Team   string               `json:"team"`
	Tables map[string]time.Time `json:"tables"`
}

// errApolloTooMany stops a change read that found more changes than
// apolloChangedCap: the table is read in full instead.
var errApolloTooMany = errors.New("apollo: too many changes")

// Capture follows apolloFollowed's tables.
func (k *apolloKind) Capture(_ Source, table string) Capture {
	if slices.Contains(apolloFollowed, table) {
		return CaptureCursor
	}
	return CaptureFull
}

// Start takes the cursor before the full read lists anything, in the team
// the key reads now.
func (k *apolloKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	since := timeCursor(apolloNow())
	team, err := k.client(src).team(ctx)
	if err != nil {
		return Start{}, err
	}
	cursor := apolloCursor{Team: team, Tables: map[string]time.Time{}}
	for _, t := range tables {
		cursor.Tables[t.Name] = since
	}
	return Start{Cursor: encodeJSON(cursor)}, nil
}

// Changes upserts the contacts updated after their cursor, newest first,
// with their lists and sequences (which replace those stored), and the
// deals updated since the day before theirs. Apollo lists no deletes or
// merges: those wait for the daily reconcile. A table the cursor has no
// time for, or with more than apolloChangedCap changes, is reset and read
// in full; a cursor of another team is expired.
func (k *apolloKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	next := timeCursor(apolloNow())
	var prev apolloCursor
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("decode apollo change cursor: %w", ErrCursorExpired)
	}
	c := k.client(src)
	team, err := c.team(ctx)
	if err != nil {
		return nil, err
	}
	if prev.Team != team {
		return nil, fmt.Errorf("apollo change cursor of another team: %w", ErrCursorExpired)
	}
	out := apolloCursor{Team: team, Tables: map[string]time.Time{}}
	since := map[string]time.Time{}
	for _, t := range tables {
		out.Tables[t.Name] = next
		at, ok := prev.Tables[t.Name]
		switch {
		case !slices.Contains(apolloFollowed, t.Name):
			w.Reset(t.Name, "Apollo can't follow its changes")
		case !ok:
			w.Reset(t.Name, "the table has no change cursor yet")
		default:
			since[t.Name] = at
		}
	}
	contacts := slices.DeleteFunc([]string{"contacts", "contact_lists", "sequence_contacts"}, func(t string) bool {
		_, ok := since[t]
		return !ok
	})
	if len(contacts) > 0 {
		earliest := since[contacts[0]]
		for _, t := range contacts[1:] {
			earliest = minTime(earliest, since[t])
		}
		err := c.changedContacts(ctx, earliest, func(raw map[string]any) error {
			for _, table := range contacts {
				if table != "contacts" {
					if err := w.DeleteWhere(table, "contact_id", raw["id"]); err != nil {
						return err
					}
				}
				for _, row := range apolloRows(table, raw) {
					if err := w.Upsert(table, row); err != nil {
						return err
					}
				}
			}
			return nil
		})
		switch {
		case errors.Is(err, errApolloTooMany):
			for _, t := range contacts {
				w.Reset(t, fmt.Sprintf("more than %d contacts changed", apolloChangedCap))
			}
		case err != nil:
			return nil, err
		}
	}
	if at, ok := since["deals"]; ok {
		s, _ := apolloSourceOf("deals")
		extra := url.Values{"opportunity_updated_at[min]": {at.UTC().AddDate(0, 0, -1).Format(time.DateOnly)}}
		n := 0
		err := c.read(ctx, s, extra, func(raw map[string]any) error {
			if n++; n > apolloChangedCap {
				return errApolloTooMany
			}
			return w.Upsert("deals", apolloRows("deals", raw)[0])
		})
		switch {
		case errors.Is(err, errApolloTooMany):
			w.Reset("deals", fmt.Sprintf("more than %d deals changed", apolloChangedCap))
		case err != nil:
			return nil, err
		}
	}
	return encodeJSON(out), nil
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// changedContacts writes, through emit, every contact updated at or after
// since, reading the team's contacts newest first by their last update and
// stopping at the first one updated before it. More than apolloChangedCap
// is errApolloTooMany, and so is one with no update time it can read.
func (c *apolloClient) changedContacts(ctx context.Context, since time.Time, emit func(map[string]any) error) error {
	s, _ := apolloSourceOf("contacts")
	extra := url.Values{"sort_by_field": {"contact_updated_at"}, "sort_ascending": {"false"}}
	seen := map[string]struct{}{}
	for page := 1; ; page++ {
		if page*apolloPage > min(apolloSearchCap, apolloChangedCap+apolloPage) {
			return errApolloTooMany
		}
		status, _, a, err := c.page(ctx, s, page, apolloPage, extra)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return apolloStatus(s, status, nil)
		}
		for _, row := range a.rows {
			at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row["updated_at"]))
			if err != nil {
				return errApolloTooMany
			}
			if at.Before(since) {
				return nil
			}
			id, _ := row["id"].(string)
			if _, done := seen[id]; done {
				continue
			}
			if seen[id] = struct{}{}; len(seen) > apolloChangedCap {
				return errApolloTooMany
			}
			if err := emit(row); err != nil {
				return err
			}
		}
		if len(a.rows) < apolloPage || a.total >= 0 && page*apolloPage >= a.total {
			return nil
		}
	}
}
