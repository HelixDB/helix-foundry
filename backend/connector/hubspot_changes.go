package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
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
// one object: 10 list pages. HubSpot lists them by id, not by when they
// were archived, and can't filter them by that, so past the cap a read
// can't tell which are new: the object's recycle bin is then left to the
// full reads (Pro and Max reconcile daily) for the rest of its cursor's
// life, and its change reads spend nothing on it.
var hubspotArchivedCap = 1_000

// hubspotChangedCap bounds the ids a change read holds of one object's
// records changed since its cursor: past it (an import, a bulk edit or a
// workflow that touched most records), each table that needs them is
// reset, and the syncer reads it in full, streaming, in the same sync.
var hubspotChangedCap = 100_000

// hubspotTooMany is the reason a table past hubspotChangedCap is reset.
const hubspotTooMany = "too many records changed since the last sync"

// hubspotCursor is where each table's next change read begins, the
// account it was taken in, and the objects (by api name) whose recycle
// bins outgrew hubspotArchivedCap since the full read that started it, or
// can't be listed.
type hubspotCursor struct {
	Portal       string               `json:"portal"`
	Tables       map[string]time.Time `json:"tables"`
	ArchivedOver []string             `json:"archived_over,omitempty"`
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
// deleted, with its associations, when the record it became changes. An
// association's table replaces the associations of every record of its
// from object that changed, and drops those of deleted and merged records;
// an association added or removed without changing its from record's last
// change (HubSpot doesn't always move it) waits for the next full read. A
// table the cursor has no time for, or whose object changed past
// hubspotChangedCap records, is reset and read in full; a cursor of another
// account, or older than HubSpot keeps deletes, is expired.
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
	ch := &hubspotChanges{c: c, w: w, archived: map[string][]hubspotRecord{}, changed: map[string]hubspotChanged{},
		merged: map[string][]string{}, over: map[string]bool{}}
	for _, api := range prev.ArchivedOver {
		ch.over[api] = true
	}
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
	out.ArchivedOver = slices.Sorted(maps.Keys(ch.over))
	return json.Marshal(out)
}

// hubspotChanges is one change read: its writer, and what it read of each
// object once for every table that needs it.
type hubspotChanges struct {
	c *hubspotClient
	w ChangeWriter
	// archived are each object's archived records, by its api name;
	// changed its records changed since a time, and merged the records
	// merged into those, by api name and time; over the objects whose
	// recycle bins outgrew hubspotArchivedCap, by api name.
	archived map[string][]hubspotRecord
	changed  map[string]hubspotChanged
	merged   map[string][]string
	over     map[string]bool
}

// hubspotChanged is the ids of an object's records changed since a time,
// or, past hubspotChangedCap, none and tooMany.
type hubspotChanged struct {
	ids     []string
	tooMany bool
}

// hubspotSince keys what a change read learned of o since a time.
func hubspotSince(o hubspotObject, since time.Time) string {
	return o.api + "@" + since.Format(time.RFC3339Nano)
}

// deleted are the ids of o's records archived since, of the first
// hubspotArchivedCap its recycle bin lists; none once it outgrew them, or
// when HubSpot lists none of its archived records (meetings), whose
// deletes are then left to the full reads as past the cap.
func (ch *hubspotChanges) deleted(ctx context.Context, o hubspotObject, since time.Time) ([]string, error) {
	if ch.over[o.api] {
		return nil, nil
	}
	records, ok := ch.archived[o.api]
	if !ok {
		err := ch.c.list(ctx, o, true, hubspotListPage, func(r hubspotRecord) error {
			if records = append(records, r); len(records) >= hubspotArchivedCap {
				ch.over[o.api] = true
				return errStopPaging
			}
			return nil
		})
		if errors.Is(err, errHubSpotNoRecycleBin) {
			ch.over[o.api] = true
			return nil, nil
		}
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
func (ch *hubspotChanges) updated(ctx context.Context, o hubspotObject, since time.Time) (hubspotChanged, error) {
	key := hubspotSince(o, since)
	if changed, ok := ch.changed[key]; ok {
		return changed, nil
	}
	ids, ok, err := ch.c.changedSince(ctx, o, since)
	if err != nil {
		return hubspotChanged{}, err
	}
	changed := hubspotChanged{ids: ids, tooMany: !ok}
	ch.changed[key] = changed
	return changed, nil
}

// mergedInto are the ids of the records merged into o's records changed
// since: HubSpot deletes a merged record without archiving it. The object's
// own table learns them as it reads those records; any other table reads
// them here.
func (ch *hubspotChanges) mergedInto(ctx context.Context, o hubspotObject, since time.Time) ([]string, bool, error) {
	changed, err := ch.updated(ctx, o, since)
	if err != nil || changed.tooMany {
		return nil, false, err
	}
	key := hubspotSince(o, since)
	if ids, ok := ch.merged[key]; ok {
		return ids, true, nil
	}
	var ids []string
	err = hubspotBatches(changed.ids, hubspotBatch, func(chunk []string) error {
		records, err := ch.c.read(ctx, o, chunk, []string{"hs_merged_object_ids"})
		if err != nil {
			return err
		}
		for _, r := range records {
			ids = append(ids, hubspotMerged(r)...)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	ch.merged[key] = ids
	return ids, true, nil
}

// hubspotMerged are the ids of the records merged into r.
func hubspotMerged(r hubspotRecord) []string {
	return slices.DeleteFunc(hubspotSplit(r.prop("hs_merged_object_ids")), func(id string) bool { return id == r.ID })
}

// object writes the deletes, then the changes, of o's table t: each
// changed record's row, a delete of each record merged into it, and its
// document when t carries a stream that is on.
func (ch *hubspotChanges) object(ctx context.Context, t Table, o hubspotObject, since time.Time) error {
	deleted, err := ch.deleted(ctx, o, since)
	if err != nil {
		return err
	}
	changed, err := ch.updated(ctx, o, since)
	if err != nil {
		return err
	}
	if changed.tooMany {
		ch.w.Reset(t.Name, hubspotTooMany)
		return nil
	}
	for _, id := range deleted {
		if err := ch.w.Delete(t.Name, map[string]any{"id": id}); err != nil {
			return err
		}
	}
	stream, isStream := hubspotStreamOf(t.Name)
	on := isStream && !ch.w.Paused(stream.Name)
	props := hubspotUnion(hubspotPropNames(t.Columns), []string{"hs_merged_object_ids"})
	if on {
		props = hubspotUnion(props, stream.props, []string{"hs_timestamp", "hubspot_owner_id"})
	}
	var merged []string
	err = hubspotBatches(changed.ids, hubspotBatch, func(chunk []string) error {
		records, err := ch.c.read(ctx, o, chunk, props)
		if err != nil {
			return err
		}
		var activities []*hubspotActivity
		for _, r := range records {
			for _, id := range hubspotMerged(r) {
				merged = append(merged, id)
				if err := ch.w.Delete(t.Name, map[string]any{"id": id}); err != nil {
					return err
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
	if err != nil {
		return err
	}
	if _, known := ch.merged[hubspotSince(o, since)]; !known {
		ch.merged[hubspotSince(o, since)] = merged
	}
	return nil
}

// hubspotSplit is a multiple value's parts: HubSpot joins them with ";".
func hubspotSplit(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == ';' || unicode.IsSpace(r) })
}

// pair drops the associations of the records of either end deleted or
// merged since, then replaces those of each from record changed since.
func (ch *hubspotChanges) pair(ctx context.Context, t Table, p hubspotPair, since time.Time) error {
	changed, err := ch.updated(ctx, p.from, since)
	if err != nil {
		return err
	}
	if changed.tooMany {
		ch.w.Reset(t.Name, hubspotTooMany)
		return nil
	}
	ends := []struct {
		object hubspotObject
		column string
		gone   []string
	}{{object: p.from, column: p.fromCol}, {object: p.to, column: p.toCol}}
	for i, end := range ends {
		deleted, err := ch.deleted(ctx, end.object, since)
		if err != nil {
			return err
		}
		merged, ok, err := ch.mergedInto(ctx, end.object, since)
		if err != nil {
			return err
		}
		if !ok {
			ch.w.Reset(t.Name, hubspotTooMany)
			return nil
		}
		ends[i].gone = slices.Concat(deleted, merged)
	}
	for _, end := range ends {
		for _, id := range end.gone {
			if err := ch.w.DeleteWhere(t.Name, end.column, id); err != nil {
				return err
			}
		}
	}
	return hubspotBatches(changed.ids, hubspotAssociationBatch, func(chunk []string) error {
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
// their last change, each once; with ok false, more than hubspotChangedCap
// changed, and it returns none. It pages by key, never by HubSpot's offset
// (which skips a record when one before it changes or is archived while
// it pages): each search is a fresh one from the last change the one
// before reached, so a record changed meanwhile moves past the key, where
// this read or the next finds it. A page that all changed in one
// millisecond is followed by searches of that millisecond by id.
func (c *hubspotClient) changedSince(ctx context.Context, o hubspotObject, since time.Time) (ids []string, ok bool, err error) {
	seen := map[string]bool{}
	add := func(found []hubspotFound) bool {
		for _, f := range found {
			if !seen[f.id] {
				seen[f.id] = true
				ids = append(ids, f.id)
			}
		}
		return len(ids) <= hubspotChangedCap
	}
	from, op := since.UnixMilli(), "GTE"
	for {
		found, err := c.search(ctx, o, []hubspotFilter{{o.modified, op, strconv.FormatInt(from, 10)}}, o.modified)
		if err != nil {
			return nil, false, err
		}
		if !add(found) {
			return nil, false, nil
		}
		if len(found) < hubspotSearchPage {
			return ids, true, nil
		}
		last := found[len(found)-1].modified
		switch {
		case last > from:
			from, op = last, "GTE"
			continue
		case last < from:
			return nil, false, fmt.Errorf("hubspot search of %s: record %s has no last change past %d", o.api, found[len(found)-1].id, from)
		}
		// The whole page changed at from: page that millisecond by id.
		lastID := "0"
		for {
			found, err := c.search(ctx, o, []hubspotFilter{{o.modified, "EQ", strconv.FormatInt(from, 10)}, {"hs_object_id", "GT", lastID}}, "hs_object_id")
			if err != nil {
				return nil, false, err
			}
			if !add(found) {
				return nil, false, nil
			}
			if len(found) < hubspotSearchPage {
				break
			}
			lastID = found[len(found)-1].id
		}
		op = "GT"
	}
}

// hubspotFound is a record a search found: its id and last change, in
// epoch milliseconds.
type hubspotFound struct {
	id       string
	modified int64
}

// search is the first hubspotSearchPage of o's records matching every
// filter, sorted ascending by sort. It never asks for a next page: a
// caller pages by key.
func (c *hubspotClient) search(ctx context.Context, o hubspotObject, filters []hubspotFilter, sort string) ([]hubspotFound, error) {
	path := "/crm/objects/" + hubspotVersion + "/" + url.PathEscape(o.api) + "/search"
	body := map[string]any{
		"filterGroups": []map[string]any{{"filters": filters}},
		"sorts":        []map[string]string{{"propertyName": sort, "direction": "ASCENDING"}},
		"properties":   []string{o.modified, "hs_object_id"},
		"limit":        hubspotSearchPage,
	}
	var page struct {
		Results []hubspotRecord `json:"results"`
	}
	if err := c.call(ctx, http.MethodPost, path, nil, body, &page); err != nil {
		return nil, err
	}
	found := make([]hubspotFound, len(page.Results))
	for i, r := range page.Results {
		if r.ID == "" {
			return nil, fmt.Errorf("hubspot %s: a found record has no id", path)
		}
		found[i] = hubspotFound{id: r.ID, modified: hubspotTime(r.prop(o.modified)).UnixMilli()}
	}
	return found, nil
}
