package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// sfChanges records a change read's writes in order.
type sfChanges struct {
	noDocuments
	ops    []string
	resets []string
}

func (c *sfChanges) Upsert(table string, row map[string]any) error {
	return fmt.Errorf("unexpected decoded upsert to %s", table)
}

func (c *sfChanges) UpsertJSON(table string, row []byte) error {
	var r struct{ Id string }
	if err := json.Unmarshal(row, &r); err != nil {
		return err
	}
	c.ops = append(c.ops, "upsert "+table+" "+r.Id)
	return nil
}

func (c *sfChanges) Delete(table string, key map[string]any) error {
	c.ops = append(c.ops, fmt.Sprintf("delete %s %v", table, key["Id"]))
	return nil
}

func (c *sfChanges) DeleteWhere(table, _ string, _ any) error {
	return fmt.Errorf("unexpected cascade on %s", table)
}

func (c *sfChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

func sfCursor(t *testing.T, org string, changed, deleted map[string]time.Time) json.RawMessage {
	return json.RawMessage(encode(t, salesforceCursor{Org: org, Changed: changed, Deleted: deleted}))
}

func TestSalesforceChanges(t *testing.T) {
	ctx := context.Background()
	columns := []Column{{Name: "Id"}, {Name: "Company"}, {Name: "SystemModstamp"}}
	lead := Table{Name: "Lead", Columns: columns}
	now := time.Now().UTC()
	since := now.Add(-2 * time.Hour).Truncate(time.Second)

	t.Run("follows every object", func(t *testing.T) {
		if c := sfKind(t, "").Capture(Source{}, "Anything__c"); c != CaptureCursor {
			t.Fatalf("Capture = %s", c)
		}
	})
	t.Run("starts each table before the full read, less the overlap", func(t *testing.T) {
		before := time.Now()
		start, err := sfKind(t, "").Start(ctx, sfSource(), []Table{lead, {Name: "Account"}})
		after := time.Now()
		if err != nil {
			t.Fatal(err)
		}
		var cursor salesforceCursor
		if err := json.Unmarshal(start.Cursor, &cursor); err != nil || cursor.Org != sfDomain || len(cursor.Changed) != 2 {
			t.Fatalf("cursor = %s, %v", start.Cursor, err)
		}
		assertTimeCursor(t, cursor.Changed["Account"], before, after)
		assertTimeCursor(t, cursor.Deleted["Lead"], before, after)
	})
	// Deletes come first, so a record deleted and restored since stays; an
	// object Salesforce keeps no deletes of has its upserts only.
	t.Run("reads deletes, then records changed since the cursor", func(t *testing.T) {
		o := newSFOrg(t)
		o.object("Lead", true, nil,
			map[string]any{"Id": sfID("00Q", 1), "SystemModstamp": sfStamp(since.Add(-time.Minute))},
			map[string]any{"Id": sfID("00Q", 2), "SystemModstamp": sfStamp(since.Add(time.Hour))},
			map[string]any{"Id": sfID("00Q", 3), "SystemModstamp": sfStamp(since.Add(time.Minute))})
		o.object("Note__c", false, nil, map[string]any{"Id": sfID("a02", 1), "SystemModstamp": sfStamp(since.Add(time.Minute))})
		o.object("Odd__c", true, nil)
		o.deleted["Lead"] = []string{sfID("00Q", 2), sfID("00Q", 9)}
		o.earliest = sfStamp(now.AddDate(0, 0, -15))
		covered := since.Add(time.Hour).Truncate(time.Minute)
		o.covered = sfStamp(covered)
		changes := &sfChanges{}
		before := time.Now()
		next, err := sfKind(t, o.serve()).Changes(ctx, sfSource(), []Table{lead, {Name: "Note__c", Columns: columns},
			{Name: "Odd__c", Columns: []Column{{Name: "Id"}}}, {Name: "Contact", Columns: columns}},
			sfCursor(t, sfDomain, map[string]time.Time{"Lead": since, "Note__c": since, "Odd__c": since},
				map[string]time.Time{"Lead": since, "Note__c": since, "Odd__c": since}), changes)
		after := time.Now()
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"delete Lead 00Q000000000000002", "delete Lead 00Q000000000000009", "upsert Lead 00Q000000000000003",
			"upsert Lead 00Q000000000000002", "upsert Note__c a02000000000000001"}
		if !slices.Equal(changes.ops, want) || !slices.Equal(changes.resets, []string{"Odd__c", "Contact"}) {
			t.Fatalf("ops = %v, resets = %v", changes.ops, changes.resets)
		}
		if q := o.queries[0]; q != "SELECT Id,SystemModstamp,Company FROM Lead WHERE SystemModstamp > "+since.Format("2006-01-02T15:04:05.000Z")+
			" ORDER BY SystemModstamp, Id LIMIT 2000" {
			t.Fatalf("query = %s", q)
		}
		if slices.Contains(o.paths, "/services/data/v62.0/sobjects/Note__c/deleted/") {
			t.Fatal("asked for the deletes of an object Salesforce keeps none of")
		}
		var cursor salesforceCursor
		if err := json.Unmarshal(next, &cursor); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Lead", "Note__c", "Odd__c", "Contact"} {
			assertTimeCursor(t, cursor.Changed[name], before, after)
		}
		// Salesforce had covered deletes only so far: the next read starts there.
		if !cursor.Deleted["Lead"].Equal(covered) {
			t.Fatalf("deleted cursor = %s, want %s", cursor.Deleted["Lead"], covered)
		}
		assertTimeCursor(t, cursor.Deleted["Note__c"], before, after)
	})
	// A covered time past the next read's start is that start; one before
	// this read's start (Salesforce lagging) never moves the cursor back.
	for name, tc := range map[string]struct {
		covered func(next time.Time) time.Time
		want    func(next time.Time) time.Time
	}{
		"ahead of the clock": {func(next time.Time) time.Time { return next.Add(time.Hour) }, func(next time.Time) time.Time { return next }},
		"behind the cursor":  {func(time.Time) time.Time { return since.Add(-time.Hour) }, func(time.Time) time.Time { return since }},
	} {
		t.Run("keeps a delete cursor covered "+name, func(t *testing.T) {
			o := newSFOrg(t)
			o.object("Lead", true, nil)
			next := timeCursor(time.Now())
			o.covered = sfStamp(tc.covered(next))
			raw, err := sfKind(t, o.serve()).Changes(ctx, sfSource(), []Table{lead},
				sfCursor(t, sfDomain, map[string]time.Time{"Lead": since}, map[string]time.Time{"Lead": since}), &sfChanges{})
			var cursor salesforceCursor
			if err != nil || json.Unmarshal(raw, &cursor) != nil {
				t.Fatalf("Changes = (%s, %v)", raw, err)
			}
			if got, want := cursor.Deleted["Lead"], tc.want(next); got.Sub(want).Abs() > 2*time.Second {
				t.Fatalf("deleted cursor = %s, want %s", got, want)
			}
		})
	}
	// Records changed at one instant across a page boundary are read by
	// (SystemModstamp, Id), so none is skipped or read twice.
	t.Run("pages records changed at one instant by Id", func(t *testing.T) {
		o := newSFOrg(t)
		o.object("Lead", true, nil)
		o.covered = sfStamp(now)
		at := since.Add(time.Minute)
		for i := range 2001 {
			o.records["Lead"] = append(o.records["Lead"], map[string]any{"Id": sfID("00Q", i+1), "SystemModstamp": sfStamp(at)})
		}
		o.records["Lead"] = append(o.records["Lead"], map[string]any{"Id": sfID("00Q", 0), "SystemModstamp": sfStamp(at.Add(time.Second))})
		changes := &sfChanges{}
		_, err := sfKind(t, o.serve()).Changes(ctx, sfSource(), []Table{lead},
			sfCursor(t, sfDomain, map[string]time.Time{"Lead": since}, map[string]time.Time{"Lead": since}), changes)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(changes.ops)
		if len(changes.ops) != 2002 || len(slices.Compact(changes.ops)) != 2002 || changes.ops[0] != "upsert Lead 00Q000000000000000" {
			t.Fatalf("%d upserts", len(changes.ops))
		}
		stamp := at.Format("2006-01-02T15:04:05.000Z")
		if len(o.queries) != 2 || !strings.Contains(o.queries[1],
			fmt.Sprintf("WHERE (SystemModstamp > %s OR (SystemModstamp = %s AND Id > '00Q000000000002000'))", stamp, stamp)) {
			t.Fatalf("queries = %q", o.queries)
		}
	})
	expiring := map[string]struct {
		cursor json.RawMessage
		answer func(r *http.Request) (int, string, bool)
		dials  bool
	}{
		"a cursor of another org": {cursor: sfCursor(t, "https://other.my.salesforce.com", map[string]time.Time{"Lead": since},
			map[string]time.Time{"Lead": since})},
		"an unreadable cursor": {cursor: json.RawMessage(`[`)},
		"deletes older than Salesforce keeps": {cursor: sfCursor(t, sfDomain, map[string]time.Time{"Lead": since},
			map[string]time.Time{"Lead": now.AddDate(0, 0, -31)}), dials: true},
		"a start Salesforce refuses": {cursor: sfCursor(t, sfDomain, map[string]time.Time{"Lead": since}, map[string]time.Time{"Lead": since}),
			answer: func(r *http.Request) (int, string, bool) {
				return http.StatusBadRequest, `[{"message":"startDate is before the earliest available date","errorCode":"INVALID_REPLICATION_DATE"}]`,
					strings.HasSuffix(r.URL.Path, "/deleted/")
			}, dials: true},
		"too many deletes": {cursor: sfCursor(t, sfDomain, map[string]time.Time{"Lead": since}, map[string]time.Time{"Lead": since}),
			answer: func(r *http.Request) (int, string, bool) {
				return http.StatusBadRequest, `[{"message":"too many ids","errorCode":"EXCEEDED_ID_LIMIT"}]`, strings.HasSuffix(r.URL.Path, "/deleted/")
			}, dials: true},
		"deletes the recycle bin emptied": {cursor: sfCursor(t, sfDomain, map[string]time.Time{"Lead": since}, map[string]time.Time{"Lead": since}),
			answer: func(r *http.Request) (int, string, bool) {
				return http.StatusOK, fmt.Sprintf(`{"deletedRecords":[],"earliestDateAvailable":%q,"latestDateCovered":%q}`,
					sfStamp(since.Add(time.Hour)), sfStamp(now)), strings.HasSuffix(r.URL.Path, "/deleted/")
			}, dials: true},
	}
	for name, tc := range expiring {
		t.Run("expires "+name, func(t *testing.T) {
			o := newSFOrg(t)
			o.object("Lead", true, nil)
			o.answer = tc.answer
			changes := &sfChanges{}
			_, err := sfKind(t, o.serve()).Changes(ctx, sfSource(), []Table{lead}, tc.cursor, changes)
			if !errors.Is(err, ErrCursorExpired) || len(changes.ops) != 0 || (len(o.paths) > 0) != tc.dials {
				t.Fatalf("Changes error = %v, ops = %v, paths = %v", err, changes.ops, o.paths)
			}
		})
	}
	for name, body := range map[string]string{
		"deletes that aren't JSON":     `<html>`,
		"deletes without their cover":  `{"deletedRecords":[]}`,
		"a delete without a valid id":  `{"deletedRecords":[{"id":"x"}],"latestDateCovered":"2026-11-02T10:00:00.000+0000"}`,
		"a record without a timestamp": ``,
	} {
		t.Run("fails "+name, func(t *testing.T) {
			o := newSFOrg(t)
			o.object("Lead", true, nil)
			o.covered = sfStamp(now)
			path := "/deleted/"
			if body == "" {
				// A full page whose last record's SystemModstamp can't start the next.
				records := make([]string, 2000)
				for i := range records {
					records[i] = fmt.Sprintf(`{"Id":%q,"SystemModstamp":"yesterday"}`, sfID("00Q", i+1))
				}
				path, body = "/query", `{"done":true,"records":[`+strings.Join(records, ",")+`]}`
			}
			o.answer = func(r *http.Request) (int, string, bool) {
				return http.StatusOK, body, strings.HasSuffix(r.URL.Path, path)
			}
			_, err := sfKind(t, o.serve()).Changes(ctx, sfSource(), []Table{lead},
				sfCursor(t, sfDomain, map[string]time.Time{"Lead": since}, map[string]time.Time{"Lead": since}), &sfChanges{})
			if err == nil || errors.Is(err, ErrCursorExpired) {
				t.Fatalf("Changes error = %v", err)
			}
		})
	}
	t.Run("fails a refused describeGlobal", func(t *testing.T) {
		o := newSFOrg(t)
		o.answer = func(r *http.Request) (int, string, bool) {
			return http.StatusForbidden, `[{"message":"API is disabled","errorCode":"API_DISABLED_FOR_ORG"}]`, r.URL.Path == "/services/data/v62.0/sobjects"
		}
		_, err := sfKind(t, o.serve()).Changes(ctx, sfSource(), []Table{lead},
			sfCursor(t, sfDomain, map[string]time.Time{"Lead": since}, map[string]time.Time{"Lead": since}), &sfChanges{})
		var authErr *AuthError
		if !errors.As(err, &authErr) {
			t.Fatalf("Changes error = %v", err)
		}
	})
}
