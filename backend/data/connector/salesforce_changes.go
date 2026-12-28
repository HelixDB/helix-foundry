package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"
)

// salesforceDeletedWindow is the oldest start Salesforce's getDeleted takes:
// a cursor older than it reads every table in full again. Salesforce may
// keep less (earliestDateAvailable: what its recycle bin still holds).
const salesforceDeletedWindow = 30 * 24 * time.Hour

// salesforceCursor is where each table's next change read begins: Changed
// for records whose SystemModstamp is later, Deleted for deletes, each no
// later than Salesforce had covered (getDeleted's latestDateCovered lags
// the clock, and stays at the start of a transaction still open). Org is
// the My Domain the cursor was taken in.
type salesforceCursor struct {
	Org     string               `json:"org"`
	Changed map[string]time.Time `json:"changed"`
	Deleted map[string]time.Time `json:"deleted"`
}

// Capture follows every object: each has a SystemModstamp, which Changes
// checks, and resets a table without one.
func (k *salesforceKind) Capture(Source, string) Capture { return CaptureCursor }

// Start takes the cursor before the full read lists anything.
func (k *salesforceKind) Start(_ context.Context, src Source, tables []Table) (Start, error) {
	c, err := k.client(src)
	if err != nil {
		return Start{}, err
	}
	since := timeCursor(time.Now())
	cursor := salesforceCursor{Org: c.org, Changed: map[string]time.Time{}, Deleted: map[string]time.Time{}}
	for _, t := range tables {
		cursor.Changed[t.Name], cursor.Deleted[t.Name] = since, since
	}
	raw, err := json.Marshal(cursor)
	return Start{Cursor: raw}, err
}

// Changes writes each table's deletes since its cursor, then its records
// whose SystemModstamp is later than its cursor, in that order, so a record
// deleted and restored since stays. An object Salesforce keeps no deletes
// of (not replicateable) has its deletes read from the recycle bin, which
// holds them 15 days, when it has IsDeleted; without, the next reconcile
// finds them. A table the cursor has no time for, or without a
// SystemModstamp, is reset and read in full. A cursor of another org, or
// older than Salesforce keeps deletes, is expired.
func (k *salesforceKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	now := time.Now().UTC()
	next := timeCursor(now)
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	var prev salesforceCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.Org != c.org {
		return nil, fmt.Errorf("salesforce change cursor of another org or unreadable: %w", ErrCursorExpired)
	}
	objects, err := c.objects(ctx)
	if err != nil {
		return nil, err
	}
	out := salesforceCursor{Org: c.org, Changed: map[string]time.Time{}, Deleted: map[string]time.Time{}}
	for _, t := range tables {
		out.Changed[t.Name], out.Deleted[t.Name] = next, next
		changed, hasChanged := prev.Changed[t.Name]
		deleted, hasDeleted := prev.Deleted[t.Name]
		switch {
		case !hasChanged || !hasDeleted:
			w.Reset(t.Name, "the table has no change cursor yet")
			continue
		case !slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Name == "SystemModstamp" }):
			w.Reset(t.Name, "the object has no SystemModstamp to follow")
			continue
		}
		recycles := slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Name == "IsDeleted" })
		switch {
		case objects[t.Name].Replicateable:
			covered, err := c.deleted(ctx, t.Name, deleted, now, func(id string) error {
				return w.Delete(t.Name, map[string]any{"Id": id})
			})
			if err != nil {
				return nil, err
			}
			// Never past the next change read's start, nor back before this
			// one's. A record changed in a transaction Salesforce hadn't
			// covered may carry an earlier SystemModstamp than it commits
			// at, so the changes are read again from there too.
			clamp := func(from time.Time) time.Time {
				if covered.After(from) {
					from = covered
				}
				if from.After(next) {
					return next
				}
				return from
			}
			out.Deleted[t.Name], out.Changed[t.Name] = clamp(deleted), clamp(changed)
		case recycles:
			bin := Table{Name: t.Name, Columns: []Column{{Name: "Id"}, {Name: "SystemModstamp"}}}
			since := "SystemModstamp > " + deleted.UTC().Format(salesforceSOQLTime)
			err := c.read(ctx, bin, salesforceRecycled, since, func(row []byte) error {
				var r struct {
					ID string `json:"Id"`
				}
				if err := json.Unmarshal(row, &r); err != nil {
					return fmt.Errorf("salesforce %s: a deleted record: %w", t.Name, err)
				}
				return w.Delete(t.Name, map[string]any{"Id": r.ID})
			})
			if err != nil {
				return nil, err
			}
		}
		since := "SystemModstamp > " + changed.UTC().Format(salesforceSOQLTime)
		if err := c.read(ctx, t, salesforceCurrent, since, func(row []byte) error { return w.UpsertJSON(t.Name, row) }); err != nil {
			return nil, err
		}
	}
	return json.Marshal(out)
}

// deleted calls write with the id of every record of object deleted from
// start to end, and returns how far Salesforce's answer covers. A start
// Salesforce no longer keeps deletes from expires the cursor.
func (c *salesforceClient) deleted(ctx context.Context, object string, start, end time.Time, write func(id string) error) (time.Time, error) {
	if end.Sub(start) > salesforceDeletedWindow {
		return time.Time{}, fmt.Errorf("salesforce %s: deletes since %s: %w", object, start, ErrCursorExpired)
	}
	body, err := c.get(ctx, salesforceData+"/sobjects/"+url.PathEscape(object)+"/deleted/", url.Values{
		"start": {start.UTC().Format(time.RFC3339)}, "end": {end.UTC().Format(time.RFC3339)},
	})
	var apiErr *salesforceAPIError
	if errors.As(err, &apiErr) && (apiErr.code == "INVALID_REPLICATION_DATE" || apiErr.code == "EXCEEDED_ID_LIMIT") {
		return time.Time{}, fmt.Errorf("salesforce %s: deletes since %s: %s: %w", object, start, apiErr.message, ErrCursorExpired)
	}
	if err != nil {
		return time.Time{}, err
	}
	var answer struct {
		DeletedRecords []struct {
			ID string `json:"id"`
		} `json:"deletedRecords"`
		EarliestDateAvailable string `json:"earliestDateAvailable"`
		LatestDateCovered     string `json:"latestDateCovered"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return time.Time{}, fmt.Errorf("salesforce %s deletes: %w", object, err)
	}
	covered, err := salesforceTime(answer.LatestDateCovered)
	if err != nil {
		return time.Time{}, fmt.Errorf("salesforce %s deletes: latestDateCovered: %w", object, err)
	}
	if earliest, err := salesforceTime(answer.EarliestDateAvailable); err == nil && earliest.After(start) {
		return time.Time{}, fmt.Errorf("salesforce %s: deletes since %s are gone, the earliest is %s: %w", object, start, earliest, ErrCursorExpired)
	}
	for _, r := range answer.DeletedRecords {
		if !salesforceIDRE.MatchString(r.ID) {
			return time.Time{}, fmt.Errorf("salesforce %s deletes: a record has no valid id: %q", object, r.ID)
		}
		if err := write(r.ID); err != nil {
			return time.Time{}, err
		}
	}
	return covered, nil
}
