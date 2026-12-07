package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// hubspotOverlap is how far a cursor reaches back before the read that set
// it: HubSpot's search finds a record a few moments after it changes, and
// says no more than that.
const hubspotOverlap = 5 * time.Minute

// hubspotDeletedWindow is the oldest cursor a change read follows: HubSpot
// keeps an archived record in its recycle bin, where change reads find its
// delete, for 90 days. An older cursor reads every table in full again.
const hubspotDeletedWindow = 30 * 24 * time.Hour

// hubspotArchivedCap bounds the archived records a change read lists of
// one object: past it, the rest of its deletes wait for the next full read
// (Pro and Max reconcile daily), so a large recycle bin doesn't spend the
// account's daily limit on every sync.
var hubspotArchivedCap = 10_000

// hubspotCursor is where each table's next change read begins, and the
// account it was taken in.
type hubspotCursor struct {
	Portal string               `json:"portal"`
	Tables map[string]time.Time `json:"tables"`
}

// hubspotCursorAt is the cursor time of a read starting at start.
func hubspotCursorAt(start time.Time) time.Time {
	return start.Add(-hubspotOverlap).UTC().Truncate(time.Millisecond)
}

// Capture follows every object's and association's table by its records'
// last change; owners and pipelines, which are small and keep no such
// date, are read in full.
func (k *hubspotKind) Capture(_ Source, table string) Capture {
	switch table {
	case "owners", "pipelines", "pipeline_stages":
		return CaptureFull
	}
	return CaptureCursor
}

// Start takes the cursor before the full read lists anything.
func (k *hubspotKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	acct, err := k.client(src).account(ctx)
	if err != nil {
		return Start{}, err
	}
	cursor := hubspotCursor{Portal: acct.portal, Tables: map[string]time.Time{}}
	since := hubspotCursorAt(time.Now())
	for _, t := range tables {
		cursor.Tables[t.Name] = since
	}
	raw, err := json.Marshal(cursor)
	return Start{Cursor: raw}, err
}

// Changes writes, for each table, its records' deletes since its cursor
// (archived records, from the recycle bin), then its records changed since
// (a search by last change, then a batch read), in that order, so a record
// deleted and restored since stays. A record merged into another is
// deleted when the record it became changes. An association's table
// replaces the associations of every record of its from object that
// changed, and drops those of deleted records; an association added or
// removed without changing its from record's last change (HubSpot doesn't
// always move it) waits for the next full read. A table the cursor has no
// time for is reset and read in full; a cursor of another account, or older
// than HubSpot keeps deletes, is expired.
func (k *hubspotKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	now := time.Now()
	next := hubspotCursorAt(now)
	c := k.client(src)
	acct, err := c.account(ctx)
	if err != nil {
		return nil, err
	}
	var prev hubspotCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.Portal != acct.portal {
		return nil, fmt.Errorf("hubspot change cursor of another account or unreadable: %w", ErrCursorExpired)
	}
	for _, at := range prev.Tables {
		if now.Sub(at) > hubspotDeletedWindow {
			return nil, fmt.Errorf("hubspot change cursor at %s is older than HubSpot keeps deletes: %w", at, ErrCursorExpired)
		}
	}
	ch := &hubspotChanges{c: c, w: w, archived: map[string][]hubspotRecord{}, changed: map[string][]string{}}
	out := hubspotCursor{Portal: acct.portal, Tables: map[string]time.Time{}}
	for _, t := range tables {
		out.Tables[t.Name] = next
		since, ok := prev.Tables[t.Name]
		switch {
		case k.Capture(src, t.Name) != CaptureCursor:
			w.Reset(t.Name, "the table is read in full")
			continue
		case !ok:
			w.Reset(t.Name, "the table has no change cursor yet")
			continue
		}
		s, err := c.source(ctx, t.Name)
		if err != nil {
			return nil, err
		}
		if s.pair != nil {
			err = ch.pair(ctx, t, *s.pair, since)
		} else {
			err = ch.object(ctx, t, *s.object, since)
		}
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(out)
}

// hubspotChanges is one change read: its writer, and what it read of each
// object once for every table that needs it.
type hubspotChanges struct {
	c *hubspotClient
	w ChangeWriter
	// archived are each object's archived records, by its api name;
	// changed the ids of its records changed since a time, by api name
	// and time.
	archived map[string][]hubspotRecord
	changed  map[string][]string
}

// deleted are the ids of o's records archived since.
func (ch *hubspotChanges) deleted(ctx context.Context, o hubspotObject, since time.Time) ([]string, error) {
	records, ok := ch.archived[o.api]
	if !ok {
		err := ch.c.list(ctx, o, true, hubspotListPage, func(r hubspotRecord) error {
			if records = append(records, r); len(records) >= hubspotArchivedCap {
				return errStopPaging
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		ch.archived[o.api] = records
	}
	var ids []string
	for _, r := range records {
		if !hubspotTime(r.ArchivedAt).Before(since) {
			ids = append(ids, r.ID)
		}
	}
	return ids, nil
}

// updated are the ids of o's records changed since, once each.
func (ch *hubspotChanges) updated(ctx context.Context, o hubspotObject, since time.Time) ([]string, error) {
	key := o.api + "@" + since.Format(time.RFC3339Nano)
	if ids, ok := ch.changed[key]; ok {
		return ids, nil
	}
	ids, err := ch.c.changedSince(ctx, o, since)
	if err != nil {
		return nil, err
	}
	ch.changed[key] = ids
	return ids, nil
}

// object writes the deletes, then the changes, of o's table t: each
// changed record's row, a delete of each record merged into it, and its
// document when t carries a stream that is on.
func (ch *hubspotChanges) object(ctx context.Context, t Table, o hubspotObject, since time.Time) error {
	deleted, err := ch.deleted(ctx, o, since)
	if err != nil {
		return err
	}
	for _, id := range deleted {
		if err := ch.w.Delete(t.Name, map[string]any{"id": id}); err != nil {
			return err
		}
	}
	ids, err := ch.updated(ctx, o, since)
	if err != nil {
		return err
	}
	stream, isStream := hubspotStreamOf(t.Name)
	on := isStream && !ch.w.Paused(stream.Name)
	props := hubspotUnion(hubspotPropNames(t.Columns), []string{"hs_merged_object_ids"})
	if on {
		props = hubspotUnion(props, stream.props, []string{"hs_timestamp", "hubspot_owner_id"})
	}
	return hubspotBatches(ids, hubspotBatch, func(chunk []string) error {
		records, err := ch.c.read(ctx, o, chunk, props)
		if err != nil {
			return err
		}
		var activities []*hubspotActivity
		for _, r := range records {
			for _, merged := range hubspotSplit(r.prop("hs_merged_object_ids")) {
				if merged != r.ID {
					if err := ch.w.Delete(t.Name, map[string]any{"id": merged}); err != nil {
						return err
					}
				}
			}
			if err := ch.w.Upsert(t.Name, r.row(t.Columns)); err != nil {
				return err
			}
			if !on {
				continue
			}
			if a := stream.activity(r); !a.empty {
				activities = append(activities, a)
			} else if _, held := ch.w.Held(stream.Name, a.id); held {
				activities = append(activities, a)
			}
		}
		if !on {
			return nil
		}
		return ch.c.offer(ctx, stream, o, activities, ch.w)
	})
}

// hubspotSplit is a multiple value's parts: HubSpot joins them with ";".
func hubspotSplit(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == ';' || unicode.IsSpace(r) })
}

// pair drops the associations of the records of either end deleted since,
// then replaces those of each from record changed since.
func (ch *hubspotChanges) pair(ctx context.Context, t Table, p hubspotPair, since time.Time) error {
	for _, end := range []struct {
		object hubspotObject
		column string
	}{{p.from, p.fromCol}, {p.to, p.toCol}} {
		deleted, err := ch.deleted(ctx, end.object, since)
		if err != nil {
			return err
		}
		for _, id := range deleted {
			if err := ch.w.DeleteWhere(t.Name, end.column, id); err != nil {
				return err
			}
		}
	}
	ids, err := ch.updated(ctx, p.from, since)
	if err != nil {
		return err
	}
	return hubspotBatches(ids, hubspotAssociationBatch, func(chunk []string) error {
		for _, id := range chunk {
			if err := ch.w.DeleteWhere(t.Name, p.fromCol, id); err != nil {
				return err
			}
		}
		return ch.c.associations(ctx, p, chunk, func(row map[string]any) error { return ch.w.Upsert(t.Name, row) })
	})
}

// hubspotFilter is one of a search's filters.
type hubspotFilter struct {
	PropertyName string `json:"propertyName"`
	Operator     string `json:"operator"`
	Value        string `json:"value"`
}

// changedSince is the ids of o's records changed since, in the order of
// their last change, each once. One search returns at most
// hubspotSearchCap records, so a longer window is read as several: each
// next one from the last change the one before reached; records that all
// changed in one millisecond past the cap are read by id at that time.
func (c *hubspotClient) changedSince(ctx context.Context, o hubspotObject, since time.Time) ([]string, error) {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	from, op := since.UnixMilli(), "GTE"
	for {
		filters := []hubspotFilter{{o.modified, op, strconv.FormatInt(from, 10)}}
		n, last, _, err := c.search(ctx, o, filters, o.modified, add)
		if err != nil {
			return nil, err
		}
		switch {
		case n < hubspotSearchCap:
			return ids, nil
		case last > from:
			from, op = last, "GTE"
			continue
		}
		// Every record of the search changed at from: page them by id.
		lastID := "0"
		for {
			filters := []hubspotFilter{{o.modified, "EQ", strconv.FormatInt(from, 10)}, {"hs_object_id", "GT", lastID}}
			n, _, id, err := c.search(ctx, o, filters, "hs_object_id", add)
			if err != nil {
				return nil, err
			}
			if n < hubspotSearchCap {
				break
			}
			lastID = id
		}
		op = "GT"
	}
}

// search pages one search of o's records matching every filter, sorted
// ascending by sort, calling each with every id. It returns how many it
// read, at most hubspotSearchCap, and the last one's last change and id.
func (c *hubspotClient) search(ctx context.Context, o hubspotObject, filters []hubspotFilter, sort string, each func(string)) (int, int64, string, error) {
	path := "/crm/objects/" + hubspotVersion + "/" + url.PathEscape(o.api) + "/search"
	body := map[string]any{
		"filterGroups": []map[string]any{{"filters": filters}},
		"sorts":        []map[string]string{{"propertyName": sort, "direction": "ASCENDING"}},
		"properties":   []string{o.modified, "hs_object_id"},
		"limit":        hubspotSearchPage,
	}
	var (
		n      int
		last   int64
		lastID string
	)
	for n < hubspotSearchCap {
		var page struct {
			Results []hubspotRecord `json:"results"`
			Paging  struct {
				Next struct {
					After string `json:"after"`
				} `json:"next"`
			} `json:"paging"`
		}
		if err := c.call(ctx, http.MethodPost, path, nil, body, &page); err != nil {
			return 0, 0, "", err
		}
		for _, r := range page.Results {
			if r.ID == "" {
				return 0, 0, "", fmt.Errorf("hubspot %s: a found record has no id", path)
			}
			each(r.ID)
			n++
			lastID = r.ID
			if t := hubspotTime(r.prop(o.modified)); !t.IsZero() {
				last = t.UnixMilli()
			}
		}
		if page.Paging.Next.After == "" || len(page.Results) == 0 {
			break
		}
		body["after"] = page.Paging.Next.After
	}
	return n, last, lastID, nil
}
