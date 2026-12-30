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
	"strings"
	"testing"
	"time"
)

// googleDocs is a DocumentWriter that holds a version of some documents and,
// as the syncer does, wants one unless its stream holds that version or this
// read offered it already. It records each offer, Put and Drop.
type googleDocs struct {
	held   map[string]string // by "stream id"
	offers []string
	puts   []Document
	drops  []string
	seen   map[string]bool
	missed map[string]MissReason
}

func (d *googleDocs) Want(stream, id, version string) bool {
	d.offers = append(d.offers, stream+" "+id+" "+version)
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	wanted := !d.seen[stream+" "+id] && d.held[stream+" "+id] != version
	d.seen[stream+" "+id] = true
	return wanted
}

func (d *googleDocs) Put(_ context.Context, _ string, doc Document) error {
	d.puts = append(d.puts, doc)
	return nil
}

func (d *googleDocs) Drop(_, id string) error {
	d.drops = append(d.drops, id)
	return nil
}

func (d *googleDocs) Missed(_, id string, why MissReason) error {
	if d.missed == nil {
		d.missed = map[string]MissReason{}
	}
	d.missed[id] = why
	return nil
}

func (d *googleDocs) Held(stream, id string) (string, bool) {
	version, ok := d.held[stream+" "+id]
	return version, ok
}

func (d *googleDocs) Paused(string) bool { return false }

// googleChanges is a ChangeWriter that logs each change by its key, in the
// order written, keeps the rows upserted, and takes documents as googleDocs.
type googleChanges struct {
	googleDocs
	log    []string
	rows   map[string][]map[string]any
	resets map[string]string
}

// googleKeyOf is a row's key as the log names it.
func googleKeyOf(table string, row map[string]any) string {
	switch table {
	case "files":
		return fmt.Sprint(row["file_id"])
	case "event_attendees":
		return fmt.Sprint(row["event_id"], " ", row["email"])
	case "messages":
		return fmt.Sprint(row["message_id"])
	case "channel_days":
		return fmt.Sprint(row["channel_day_id"])
	}
	return fmt.Sprint(row["event_id"])
}

func (c *googleChanges) Upsert(table string, row map[string]any) error {
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return c.UpsertJSON(table, b)
}

func (c *googleChanges) UpsertJSON(table string, b []byte) error {
	var row map[string]any
	if err := json.Unmarshal(b, &row); err != nil {
		return err
	}
	if c.rows == nil {
		c.rows = map[string][]map[string]any{}
	}
	c.rows[table] = append(c.rows[table], row)
	c.log = append(c.log, "upsert "+table+" "+googleKeyOf(table, row))
	return nil
}

// row is the last row of table upserted with key id; nil for none.
func (c *googleChanges) row(table, id string) map[string]any {
	for i := len(c.rows[table]) - 1; i >= 0; i-- {
		if googleKeyOf(table, c.rows[table][i]) == id {
			return c.rows[table][i]
		}
	}
	return nil
}

func (c *googleChanges) Delete(table string, key map[string]any) error {
	c.log = append(c.log, "delete "+table+" "+googleKeyOf(table, key))
	return nil
}

func (c *googleChanges) DeleteWhere(table, column string, value any) error {
	c.log = append(c.log, fmt.Sprintf("cascade %s %s=%v", table, column, value))
	return nil
}

func (c *googleChanges) Reset(table, reason string) {
	if c.resets == nil {
		c.resets = map[string]string{}
	}
	c.resets[table] = reason
}

// failingChanges is googleChanges that fails the first change of kind at
// (upsert, delete or cascade) to table, and every change after it.
type failingChanges struct {
	*googleChanges
	table, at string
	err       error
	failed    bool
}

func (c *failingChanges) check(table, at string) error {
	if c.failed || table == c.table && at == c.at {
		c.failed = true
		return c.err
	}
	return nil
}

func (c *failingChanges) Upsert(table string, row map[string]any) error {
	_ = c.googleChanges.Upsert(table, row)
	return c.check(table, "upsert")
}

func (c *failingChanges) Delete(table string, key map[string]any) error {
	_ = c.googleChanges.Delete(table, key)
	return c.check(table, "delete")
}

func (c *failingChanges) DeleteWhere(table, column string, value any) error {
	_ = c.googleChanges.DeleteWhere(table, column, value)
	return c.check(table, "cascade")
}

// googleStartRoute answers Drive's start page token of each feed in starts,
// by drive id ("" the user's); a shared drive it lacks is not found.
func googleStartRoute(t *testing.T, starts map[string]string) func(*http.Request) (int, string) {
	return func(r *http.Request) (int, string) {
		q := r.URL.Query()
		if q.Get("supportsAllDrives") != "true" || len(q) != 1+len(q["driveId"]) {
			t.Errorf("startPageToken query = %s", r.URL.RawQuery)
		}
		token, ok := starts[q.Get("driveId")]
		if !ok {
			return googleFailure(http.StatusNotFound, "Shared drive not found: "+q.Get("driveId"), "notFound")(r)
		}
		return http.StatusOK, `{"kind":"drive#startPageToken","startPageToken":"` + token + `"}`
	}
}

// googleFeedRoute serves Drive's change feeds: pages[drive][pageToken] is
// the page of drive's feed ("" the user's) from that token. It checks each
// request asks for every drive's items, removed ones with the file while
// the user can read it, and a listing's fields.
func googleFeedRoute(t *testing.T, pages map[string]map[string]string) func(*http.Request) (int, string) {
	return func(r *http.Request) (int, string) {
		q := r.URL.Query()
		fields := "nextPageToken,newStartPageToken,changes(changeType,removed,fileId,driveId,file(" + googleFileFieldList + ",trashed))"
		if q.Get("pageSize") != "1000" || q.Get("includeItemsFromAllDrives") != "true" || q.Get("supportsAllDrives") != "true" ||
			q.Get("includeRemoved") != "true" || q.Get("includeCorpusRemovals") != "true" || q.Get("fields") != fields ||
			!strings.Contains(googleFileFields, googleFileFieldList) {
			t.Errorf("changes query = %s", r.URL.RawQuery)
		}
		page, ok := pages[q.Get("driveId")][q.Get("pageToken")]
		if !ok {
			t.Errorf("changes of %q from %q", q.Get("driveId"), q.Get("pageToken"))
			return http.StatusNotFound, `{}`
		}
		return http.StatusOK, page
	}
}

// googleEventFeed serves one calendar's events: pages["window"] is its
// window's list, pages[token] its changes after a sync token, and
// "<either>/<pageToken>" each later page. A window list must ask for the
// days of events a full read keeps; every list asks for instances and
// cancelled events, and a sync token's no time.
func googleEventFeed(t *testing.T, days int, pages map[string]string) func(*http.Request) (int, string) {
	return func(r *http.Request) (int, string) {
		q := r.URL.Query()
		if q.Get("singleEvents") != "true" || q.Get("showDeleted") != "true" || q.Get("maxResults") != "2500" || q.Has("orderBy") {
			t.Errorf("events query = %s", r.URL.RawQuery)
		}
		key := q.Get("syncToken")
		if key == "" {
			key = "window"
			from, errFrom := time.Parse(time.RFC3339, q.Get("timeMin"))
			to, errTo := time.Parse(time.RFC3339, q.Get("timeMax"))
			now := time.Now().UTC()
			if errFrom != nil || errTo != nil || now.AddDate(0, 0, -days).Sub(from).Abs() > time.Minute || now.AddDate(0, 0, 30).Sub(to).Abs() > time.Minute {
				t.Errorf("window query = %s", r.URL.RawQuery)
			}
		} else if q.Has("timeMin") || q.Has("timeMax") {
			t.Errorf("sync token query = %s", r.URL.RawQuery)
		}
		if token := q.Get("pageToken"); token != "" {
			key += "/" + token
		}
		page, ok := pages[key]
		if !ok {
			t.Errorf("%s: no page %q", r.URL.Path, key)
			return http.StatusNotFound, `{}`
		}
		return http.StatusOK, page
	}
}

// googleTestEvent is an event starting at start for an hour, with fields
// added (a JSON object's members, or "").
func googleTestEvent(id string, start time.Time, fields string) string {
	if fields != "" {
		fields = "," + fields
	}
	return fmt.Sprintf(`{"id":%q,"status":"confirmed","summary":"Event %s","start":{"dateTime":%q},"end":{"dateTime":%q}%s}`,
		id, id, start.UTC().Format(time.RFC3339), start.Add(time.Hour).UTC().Format(time.RFC3339), fields)
}

// googleChangeFile is a file as a change shows it: doc1, the Q3 plan, at
// version, unless id names another file, in the trash when trashed.
func googleChangeFile(id, mimeType, modified, version, extra string) string {
	return fmt.Sprintf(`{"id":%q,"name":"File %s","mimeType":%q,"owners":[{"emailAddress":"ada@acme.com"}],"modifiedTime":%q,`+
		`"webViewLink":"https://docs.google.com/document/d/%s/edit","version":%q%s}`, id, id, mimeType, modified, id, version, extra)
}

// googleCursorHead opens a cursor taken under googleSource's settings.
const googleCursorHead = `{"version":2,"subject":"ada@acme.com","event_days":90,`

func TestGoogleChanges(t *testing.T) {
	ctx := context.Background()
	src := googleSource()
	allFollowed := []Table{{Name: "files"}, {Name: "calendar_events"}, {Name: "event_attendees"}}
	now := time.Now().UTC()
	soon := now.Add(48 * time.Hour).Truncate(time.Second)
	// calendarList lists Ada's calendar, the holidays' and Grace's, of which she sees only the free/busy.
	calendarList := func(*http.Request) (int, string) {
		return http.StatusOK, `{"items":[{"id":"ada@acme.com"},{"id":"en.uk#holiday@group.v.calendar.google.com"},{"id":"grace@acme.com"}]}`
	}
	unchanged := func() map[string]func(*http.Request) (int, string) {
		return map[string]func(*http.Request) (int, string){
			"/drive/v3/drives":                   googleDrivesRoute(t, map[string]string{"": `{"drives":[{"id":"drv1"}]}`}),
			"/drive/v3/changes/startPageToken":   googleStartRoute(t, map[string]string{"": "500", "drv1": "600"}),
			"/drive/v3/changes":                  googleFeedRoute(t, map[string]map[string]string{"": {"100": `{"newStartPageToken":"101"}`}, "drv1": {"200": `{"newStartPageToken":"201"}`}}),
			"/calendar/v3/users/me/calendarList": calendarList,
			"/calendar/v3/calendars/ada@acme.com/events": googleEventFeed(t, 90, map[string]string{
				"s1": `{"items":[],"nextSyncToken":"s2"}`, "window": `{"items":[],"nextSyncToken":"w1"}`}),
			"/calendar/v3/calendars/en.uk#holiday@group.v.calendar.google.com/events": googleEventFeed(t, 90, map[string]string{
				"h1": `{"nextSyncToken":"h2"}`, "window": `{"nextSyncToken":"hw"}`}),
			"/calendar/v3/calendars/grace@acme.com/events": googleFailure(http.StatusForbidden, "Forbidden", "forbidden"),
		}
	}
	cursor := json.RawMessage(googleCursorHead + `"files":{"user":"100","drives":{"drv1":"200"}},` +
		`"events":{"ada@acme.com":"s1","en.uk#holiday@group.v.calendar.google.com":"h1"}}`)
	// changes reads Changes of tables from cursor under routes, failing the test on an error.
	changes := func(t *testing.T, w *googleWorkspace, tables []Table, cursor json.RawMessage, held map[string]string) (*googleChanges, string) {
		t.Helper()
		got := &googleChanges{googleDocs: googleDocs{held: held}}
		next, err := googleAt(t, w).Changes(ctx, src, tables, cursor, got)
		if err != nil {
			t.Fatal(err)
		}
		return got, string(next)
	}

	t.Run("follows files and the event tables, and reads users and calendars in full", func(t *testing.T) {
		kind := googleAt(t, &googleWorkspace{})
		want := map[string]Capture{"users": CaptureFull, "files": CaptureCursor, "calendars": CaptureFull,
			"calendar_events": CaptureCursor, "event_attendees": CaptureCursor}
		for table, capture := range want {
			if got := kind.Capture(src, table); got != capture {
				t.Errorf("Capture(%s) = %s, want %s", table, got, capture)
			}
		}
	})
	// Calendar gives a sync token only on a list's last page.
	t.Run("starts from each Drive feed's token and each calendar's window", func(t *testing.T) {
		routes := unchanged()
		routes["/drive/v3/drives"] = googleDrivesRoute(t, map[string]string{"": `{"drives":[{"id":"drv1"},{"id":"drv2"}]}`})
		routes["/calendar/v3/calendars/ada@acme.com/events"] = googleEventFeed(t, 90, map[string]string{
			"window": `{"items":[` + googleTestEvent("ev1", soon, "") + `],"nextPageToken":"p2"}`, "window/p2": `{"items":[],"nextSyncToken":"w1"}`})
		w := &googleWorkspace{routes: routes}
		start, err := googleAt(t, w).Start(ctx, src, allFollowed)
		if err != nil {
			t.Fatal(err)
		}
		// drv2, whose token is refused, is kept with none; Grace's calendar, refused, is left out.
		if want := googleCursorHead + `"files":{"user":"500","drives":{"drv1":"600","drv2":""}},"events":{"ada@acme.com":"w1","en.uk#holiday@group.v.calendar.google.com":"hw"}}`; string(start.Cursor) != want {
			t.Fatalf("cursor = %s, want %s", start.Cursor, want)
		}
		if start.Source != nil || start.Close != nil {
			t.Fatalf("start = %+v", start)
		}
		if listed := w.requested("/drive/v3/files"); len(listed) != 0 {
			t.Fatalf("Start listed files: %v", listed)
		}
		if events := w.requested("/calendar/v3/calendars/"); len(events) != 4 {
			t.Fatalf("event lists = %v; want Ada's two pages, the holidays' and Grace's", events)
		}
	})
	t.Run("starts only the feeds of the tables followed", func(t *testing.T) {
		w := &googleWorkspace{routes: unchanged()}
		start, err := googleAt(t, w).Start(ctx, src, []Table{{Name: "files"}})
		if err != nil || string(start.Cursor) != googleCursorHead+`"files":{"user":"500","drives":{"drv1":"600"}},"events":null}` || len(w.requested("/calendar/")) != 0 {
			t.Fatalf("Start = (%s, %v) after %v", start.Cursor, err, w.requested("/"))
		}
		w = &googleWorkspace{routes: unchanged()}
		start, err = googleAt(t, w).Start(ctx, src, []Table{{Name: "event_attendees"}})
		if err != nil || !strings.HasPrefix(string(start.Cursor), googleCursorHead+`"files":null,"events":{"ada@acme.com":"w1",`) || len(w.requested("/drive/")) != 0 {
			t.Fatalf("Start = (%s, %v) after %v", start.Cursor, err, w.requested("/"))
		}
	})
	t.Run("fails a start Google refuses", func(t *testing.T) {
		for name, route := range map[string]string{"the user's token": "/drive/v3/changes/startPageToken", "the drives": "/drive/v3/drives",
			"the calendar list": "/calendar/v3/users/me/calendarList"} {
			routes := unchanged()
			routes[route] = googleFailure(http.StatusBadRequest, "Invalid Value", "invalid")
			if _, err := googleAt(t, &googleWorkspace{routes: routes}).Start(ctx, src, allFollowed); err == nil {
				t.Errorf("%s: Start took a refusal", name)
			}
		}
		routes := unchanged()
		routes["/drive/v3/changes/startPageToken"] = func(*http.Request) (int, string) { return http.StatusOK, `{}` }
		if _, err := googleAt(t, &googleWorkspace{routes: routes}).Start(ctx, src, allFollowed); err == nil {
			t.Error("Start took an answer without a token")
		}
	})
	// Google's own full sync takes its token from a list from a time; should
	// Calendar give a window's list none, the calendar is listed from its
	// window at every change read.
	t.Run("lists the window of a calendar Calendar gives no sync token", func(t *testing.T) {
		routes := unchanged()
		routes["/calendar/v3/calendars/ada@acme.com/events"] = googleEventFeed(t, 90, map[string]string{
			"window": `{"items":[` + googleTestEvent("ev1", soon, "") + `,{"id":"ev2","status":"cancelled"}]}`})
		routes["/calendar/v3/calendars/en.uk#holiday@group.v.calendar.google.com/events"] = googleEventFeed(t, 90, map[string]string{
			"window": `{"nextSyncToken":"hw"}`, "hw": `{"nextSyncToken":"h3"}`, "h1": `{"nextSyncToken":"h2"}`})
		start, err := googleAt(t, &googleWorkspace{routes: routes}).Start(ctx, src, allFollowed[1:])
		if err != nil || string(start.Cursor) != googleCursorHead+`"files":null,"events":{"ada@acme.com":"","en.uk#holiday@group.v.calendar.google.com":"hw"}}` {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		got, next := changes(t, &googleWorkspace{routes: routes}, allFollowed[1:], start.Cursor, nil)
		want := []string{"upsert calendar_events ada@acme.com:ev1", "cascade event_attendees event_id=ada@acme.com:ev1",
			"delete calendar_events ada@acme.com:ev2", "cascade event_attendees event_id=ada@acme.com:ev2"}
		if !slices.Equal(got.log, want) || len(got.resets) != 0 ||
			next != googleCursorHead+`"files":null,"events":{"ada@acme.com":"","en.uk#holiday@group.v.calendar.google.com":"h3"}}` {
			t.Fatalf("log = %v, resets = %v, next = %s", got.log, got.resets, next)
		}
		// A sync token's list without a new one leaves the calendar to its window next time.
		routes["/calendar/v3/calendars/ada@acme.com/events"] = googleEventFeed(t, 90, map[string]string{"s1": `{"items":[]}`})
		if _, next := changes(t, &googleWorkspace{routes: routes}, allFollowed[1:], cursor, nil); next !=
			googleCursorHead+`"files":null,"events":{"ada@acme.com":"","en.uk#holiday@group.v.calendar.google.com":"h2"}}` {
			t.Fatalf("next = %s", next)
		}
	})
	// An hourly read of nothing: one page of each feed, and the list and one page of each calendar.
	t.Run("writes nothing and exports nothing when nothing changed", func(t *testing.T) {
		w := &googleWorkspace{routes: unchanged()}
		got, next := changes(t, w, allFollowed, cursor, nil)
		if len(got.log) != 0 || len(got.resets) != 0 || len(got.offers) != 0 {
			t.Fatalf("log = %v, resets = %v, offers = %v", got.log, got.resets, got.offers)
		}
		if want := googleCursorHead + `"files":{"user":"101","drives":{"drv1":"201"}},"events":{"ada@acme.com":"s2","en.uk#holiday@group.v.calendar.google.com":"h2"}}`; next != want {
			t.Fatalf("next = %s, want %s", next, want)
		}
		// Grace's calendar has no token, so it is tried from its window.
		if asked := len(w.requested("/")); asked != 7 {
			t.Fatalf("asked %d: %v", asked, w.requested("/"))
		}
	})
	t.Run("writes a changed file's row, exports a changed Doc and deletes a gone file", func(t *testing.T) {
		routes := unchanged()
		edited := googleChangeFile("doc1", googleDocType, "2026-10-29T08:00:00Z", "43", "")
		pdf := googleChangeFile("pdf1", "application/pdf", "2026-10-29T09:00:00Z", "4", `,"driveId":"drv2"`)
		doc5 := func(extra string) string {
			return googleChangeFile("doc5", googleDocType, "2026-10-29T10:00:00Z", "2", extra)
		}
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			// drv9, which the user is not in, changed: no file of it is read.
			"": {
				"100": `{"changes":[{"changeType":"file","fileId":"doc1","file":` + edited + `},
					{"changeType":"file","fileId":"sheet1","file":` + googleChangeFile("sheet1", "application/vnd.google-apps.drawing",
					"2026-10-29T08:00:00Z", "10", `,"trashed":true`) + `},
					{"changeType":"drive","driveId":"drv9","drive":{"id":"drv9","name":"Legal"}}],"nextPageToken":"100b"}`,
				"100b": `{"changes":[{"changeType":"file","fileId":"fold1","removed":true},
					{"changeType":"file","fileId":"doc4","file":` + googleChangeFile("doc4", googleDocType, "2026-10-29T09:00:00Z", "1", "") + `},
					{"changeType":"file","fileId":"pdf1","file":` + pdf + `},{"changeType":"file","fileId":"doc5","file":` + doc5("") + `}],
					"newStartPageToken":"102"}`,
			},
			// pdf1 moved from drv1 to drv2, which the user can read, so drv1's
			// removal carries it; deck1 was deleted, and doc5 moved to the trash.
			"drv1": {"200": `{"changes":[{"fileId":"pdf1","removed":true,"file":` + pdf + `},{"fileId":"deck1","removed":true},
				{"fileId":"doc5","file":` + doc5(`,"trashed":true`) + `}],"newStartPageToken":"202"}`},
		})
		for _, id := range []string{"doc1", "doc4"} {
			routes["/drive/v3/files/"+id+"/export"] = func(*http.Request) (int, string) { return http.StatusOK, "## " + id + "\n\nEdited." }
		}
		w := &googleWorkspace{routes: routes}
		got, next := changes(t, w, []Table{{Name: "files"}}, cursor, map[string]string{"docs doc1": "1|2026-10-20T15:30:00.250Z|42|old"})
		want := []string{"upsert files doc1", "delete files sheet1", "delete files fold1", "upsert files doc4", "upsert files pdf1",
			"upsert files doc5", "upsert files pdf1", "delete files deck1", "delete files doc5"}
		if !slices.Equal(got.log, want) || len(got.resets) != 0 {
			t.Fatalf("log = %v, resets = %v", got.log, got.resets)
		}
		if next != googleCursorHead+`"files":{"user":"102","drives":{"drv1":"202"}},"events":null}` || len(w.requested("/calendar/")) != 0 {
			t.Fatalf("next = %s", next)
		}
		if moved := got.rows["files"][len(got.rows["files"])-1]; moved["file_id"] != "pdf1" || moved["drive_id"] != "drv2" {
			t.Fatalf("pdf1 = %v", moved)
		}
		// The Docs are exported once every feed is read, newest first; doc5, in the trash since, is not.
		asked := w.requested("/drive/")
		if i := slices.IndexFunc(asked, func(a string) bool { return strings.Contains(a, "driveId=drv1") }); i < 0 ||
			fmt.Sprint(asked[i+1:]) != "[/drive/v3/files/doc4/export?mimeType=text%2Fmarkdown /drive/v3/files/doc1/export?mimeType=text%2Fmarkdown]" {
			t.Fatalf("asked %v", asked)
		}
		// Its row is the full read's.
		row := got.rows["files"][0]
		if fmt.Sprint(row) != fmt.Sprint(map[string]any{"file_id": "doc1", "name": "File doc1", "mime_type": googleDocType, "drive_id": nil,
			"parent_id": nil, "folder_path": nil, "owner_email": "ada@acme.com", "last_modifying_user_email": nil, "created_at": nil,
			"modified_at": "2026-10-29T08:00:00Z", "size": nil, "md5_checksum": nil, "document_exclusion": nil, "web_view_link": "https://docs.google.com/document/d/doc1/edit", "shared": false, "starred": false}) {
			t.Fatalf("row = %v", row)
		}
		if len(got.puts) != 2 || got.puts[1].ExternalID != "doc1" || !strings.HasPrefix(got.puts[1].Version, "1|2026-10-29T08:00:00Z|43|") ||
			string(got.puts[1].Text) != "# File doc1\n\nOwner: ada@acme.com\nLast modified: 2026-10-29 08:00 UTC\nFile id: doc1\n\n## doc1\n\nEdited.\n" ||
			got.puts[0].ExternalID != "doc4" {
			t.Fatalf("puts = %+v", got.puts)
		}
	})
	// Drive gives a removed file as it is now while the user can read it
	// (includeCorpusRemovals): a move's removal from one drive's feed may
	// come a read before or after the other drive's feed shows it.
	t.Run("keeps a file a feed removed while the user can read it", func(t *testing.T) {
		pdf := func(extra string) string {
			return googleChangeFile("pdf1", "application/pdf", "2026-10-29T09:00:00Z", "4", `,"driveId":"drv2"`+extra)
		}
		for name, tc := range map[string]struct{ change, log string }{
			"moved to a drive it can read": {`{"fileId":"pdf1","removed":true,"file":` + pdf("") + `}`, "[upsert files pdf1]"},
			"in the trash":                 {`{"fileId":"pdf1","removed":true,"file":` + pdf(`,"trashed":true`) + `}`, "[delete files pdf1]"},
			"no longer the user's to read": {`{"fileId":"pdf1","removed":true}`, "[delete files pdf1]"},
		} {
			routes := unchanged()
			routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{"": {"100": `{"newStartPageToken":"101"}`},
				"drv1": {"200": `{"changes":[` + tc.change + `],"newStartPageToken":"201"}`}})
			got, _ := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "files"}}, cursor, nil)
			if fmt.Sprint(got.log) != tc.log || len(got.resets) != 0 {
				t.Errorf("%s: log = %v, resets = %v", name, got.log, got.resets)
			}
			if tc.log == "[upsert files pdf1]" && got.rows["files"][0]["drive_id"] != "drv2" {
				t.Errorf("%s: row = %v", name, got.rows["files"][0])
			}
		}
	})
	// A list that changes while it is paged shows a file again, as it is later.
	t.Run("takes a file's last change in a feed", func(t *testing.T) {
		routes := unchanged()
		sheet := func(id string) string {
			return `{"fileId":"` + id + `","file":` + googleChangeFile(id, "application/vnd.google-apps.drawing", "2026-10-29T08:00:00Z", "10", "") + `}`
		}
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"": {"100": `{"changes":[` + sheet("sheet1") + `,{"fileId":"sheet2","removed":true}],"nextPageToken":"100b"}`,
				"100b": `{"changes":[{"fileId":"sheet1","removed":true},` + sheet("sheet2") + `],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		got, _ := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "files"}}, cursor, nil)
		if fmt.Sprint(got.log) != "[upsert files sheet1 delete files sheet2 delete files sheet1 upsert files sheet2]" {
			t.Fatalf("log = %v", got.log)
		}
	})
	// A Doc offered by two feeds, as one in a shared drive shared with the user, is exported once.
	t.Run("exports a Doc two feeds show once", func(t *testing.T) {
		routes := unchanged()
		doc := `{"changes":[{"fileId":"doc1","file":` + googleChangeFile("doc1", googleDocType, "2026-10-29T08:00:00Z", "43", `,"driveId":"drv1"`) + `}],`
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"": {"100": doc + `"newStartPageToken":"101"}`}, "drv1": {"200": doc + `"newStartPageToken":"201"}`}})
		routes["/drive/v3/files/doc1/export"] = func(*http.Request) (int, string) { return http.StatusOK, "Text." }
		w := &googleWorkspace{routes: routes}
		got, _ := changes(t, w, []Table{{Name: "files"}}, cursor, nil)
		if fmt.Sprint(got.log) != "[upsert files doc1 upsert files doc1]" || len(got.puts) != 1 || len(w.requested("/drive/v3/files/doc1/export")) != 1 {
			t.Fatalf("log = %v, puts = %d, exports = %v", got.log, len(got.puts), w.requested("/drive/v3/files/"))
		}
	})
	// A full read leaves such a Doc unoffered, so the stream drops it; Drive's version changes with the setting.
	t.Run("drops the document of a Doc its owner no longer lets the user download", func(t *testing.T) {
		withheld := func(id string) string {
			return googleChangeFile(id, googleDocType, "2026-10-20T15:30:00Z", "43", `,"capabilities":{"canDownload":false}`)
		}
		var f map[string]any
		if err := json.Unmarshal([]byte(withheld("doc2")), &f); err != nil {
			t.Fatal(err)
		}
		_, doc2, err := googleFile("doc2", f, nil)
		if err != nil || !doc2.withheld {
			t.Fatalf("googleFile = (%+v, %v)", doc2, err)
		}
		routes := unchanged()
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"": {"100": `{"changes":[{"fileId":"doc1","file":` + withheld("doc1") + `},{"fileId":"doc2","file":` + withheld("doc2") + `},` +
				`{"fileId":"doc3","file":` + withheld("doc3") + `}],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		w := &googleWorkspace{routes: routes}
		// doc1 is held at an older version, doc2 at the one listed, which a
		// full read leaves out, and doc3 not at all.
		got, _ := changes(t, w, []Table{{Name: "files"}}, cursor, map[string]string{"docs doc1": "1|old", "docs doc2": doc2.version})
		if fmt.Sprint(got.drops) != "[doc1]" || len(got.offers) != 2 || len(got.puts) != 0 || len(w.requested("/drive/v3/files/")) != 0 ||
			len(got.rows["files"]) != 3 {
			t.Fatalf("drops = %v, offers = %v, exports = %v", got.drops, got.offers, w.requested("/drive/v3/files/"))
		}
	})
	t.Run("downloads a changed transcript, and drops one grown too large to keep", func(t *testing.T) {
		routes := unchanged()
		edited := googleChangeFile("call1", "text/vtt", "2026-11-03T10:00:00Z", "6", `,"size":"80"`)
		grown := googleChangeFile("call2", "text/vtt", "2026-11-04T10:00:00Z", "3", `,"size":"10485761"`)
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"":     {"100": `{"changes":[{"fileId":"call1","file":` + edited + `},{"fileId":"call2","file":` + grown + `}],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		routes["/drive/v3/files/call1"] = func(*http.Request) (int, string) {
			return http.StatusOK, "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n<v Ada>Edited.\n"
		}
		w := &googleWorkspace{routes: routes}
		got, _ := changes(t, w, []Table{{Name: "files"}}, cursor, map[string]string{"transcripts call1": "1|old", "transcripts call2": "1|old"})
		if fmt.Sprint(got.log) != "[upsert files call1 upsert files call2]" || fmt.Sprint(got.drops) != "[call2]" || len(got.puts) != 1 ||
			!strings.HasPrefix(got.puts[0].Version, "1|2026-11-03T10:00:00Z|6|") ||
			string(got.puts[0].Text) != "WEBVTT\n\nNOTE\nFile call1\nOwner: ada@acme.com\nLast modified: 2026-11-03 10:00 UTC\nFile id: call1\n\n"+
				"00:00:01.000 --> 00:00:02.000\n<v Ada>Edited.\n" {
			t.Fatalf("log = %v, drops = %v, puts = %+v", got.log, got.drops, got.puts)
		}
		if asked := w.requested("/drive/v3/files/"); fmt.Sprint(asked) != "[/drive/v3/files/call1?alt=media&supportsAllDrives=true]" {
			t.Fatalf("downloads = %v", asked)
		}
	})
	t.Run("drops the transcript of a .vtt file renamed, which is no transcript now", func(t *testing.T) {
		routes := unchanged()
		// call3 was a transcript by its name alone; notes is a text file the stream never held.
		renamed := googleChangeFile("call3", "application/zip", "2026-11-05T10:00:00Z", "4", `,"name":"call3.txt"`)
		notes := googleChangeFile("notes", "application/zip", "2026-11-05T11:00:00Z", "2", `,"name":"notes.txt"`)
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"":     {"100": `{"changes":[{"fileId":"call3","file":` + renamed + `},{"fileId":"notes","file":` + notes + `}],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		w := &googleWorkspace{routes: routes}
		got, _ := changes(t, w, []Table{{Name: "files"}}, cursor, map[string]string{"transcripts call3": "1|old"})
		if fmt.Sprint(got.log) != "[upsert files call3 upsert files notes]" || fmt.Sprint(got.drops) != "[call3]" || len(got.puts) != 0 ||
			fmt.Sprint(got.offers) != "[transcripts call3 "+googleNotOfStream+"]" || len(w.requested("/drive/v3/files/")) != 0 {
			t.Fatalf("log = %v, drops = %v, offers = %v, puts = %+v", got.log, got.drops, got.offers, got.puts)
		}
	})
	t.Run("downloads a PDF's new version, and drops one refused or grown too large to keep", func(t *testing.T) {
		routes := unchanged()
		pdf := func(id, version, extra string) string {
			return googleChangeFile(id, "application/pdf", "2026-11-0"+version+"T10:00:00Z", version, extra)
		}
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"": {"100": `{"changes":[{"fileId":"pdf1","file":` + pdf("pdf1", "6", `,"size":"12"`) + `},` +
				`{"fileId":"pdf2","file":` + pdf("pdf2", "5", `,"size":"3145729"`) + `},` +
				`{"fileId":"pdf3","file":` + pdf("pdf3", "4", `,"size":"12","capabilities":{"canDownload":false}`) + `},` +
				`{"fileId":"pdf4","file":` + pdf("pdf4", "3", `,"size":"12"`) + `}],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		routes["/drive/v3/files/pdf1"] = func(*http.Request) (int, string) { return http.StatusOK, "%PDF-1.7\n\xff new" }
		routes["/drive/v3/files/pdf4"] = googleFailure(http.StatusForbidden, "The user has not granted the app read access to the file.",
			"cannotDownloadFile")
		w := &googleWorkspace{routes: routes}
		got, _ := changes(t, w, []Table{{Name: "files"}}, cursor,
			map[string]string{"pdfs pdf1": "1|old", "pdfs pdf2": "1|old", "pdfs pdf3": "1|old", "pdfs pdf4": "1|old"})
		if fmt.Sprint(got.drops) != "[pdf4 pdf2 pdf3]" || len(got.puts) != 1 || got.puts[0].ExternalID != "pdf1" ||
			!strings.HasPrefix(got.puts[0].Version, "1|2026-11-06T10:00:00Z|6|") || string(got.puts[0].Text) != "%PDF-1.7\n\xff new" {
			t.Fatalf("drops = %v, puts = %+v", got.drops, got.puts)
		}
		if asked := w.requested("/drive/v3/files/"); fmt.Sprint(asked) != "[/drive/v3/files/pdf1?alt=media&supportsAllDrives=true "+
			"/drive/v3/files/pdf4?alt=media&supportsAllDrives=true]" {
			t.Fatalf("downloads = %v", asked)
		}
	})
	t.Run("drops a text document whose file changed type, or is gone, and one it missed", func(t *testing.T) {
		routes := unchanged()
		zipped := googleChangeFile("zipped", "application/zip", "2026-11-05T10:00:00Z", "4", "")
		pdf := googleChangeFile("printed", "application/pdf", "2026-11-04T10:00:00Z", "3", `,"size":"12"`)
		// The set lacks lost, which the last sync couldn't read, and is told it is no text file now.
		lost := googleChangeFile("lost", "application/zip", "2026-11-03T10:00:00Z", "2", "")
		missed := KeepMissedDocuments(cursor, MissedDocuments{"text": {"lost": MissUnanswered}})
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"": {"100": `{"changes":[{"fileId":"zipped","file":` + zipped + `},{"fileId":"printed","file":` + pdf +
				`},{"fileId":"lost","file":` + lost + `},{"fileId":"gone","removed":true}],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		routes["/drive/v3/files/printed"] = func(*http.Request) (int, string) { return http.StatusOK, "%PDF-1.7\n\xff" }
		got, _ := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "files"}}, missed,
			map[string]string{"text zipped": "1|old", "text printed": "1|old", "text gone": "1|old"})
		if fmt.Sprint(got.log) != "[upsert files zipped upsert files printed upsert files lost delete files gone]" ||
			fmt.Sprint(got.drops) != "[lost printed zipped]" || len(got.puts) != 1 || got.puts[0].ExternalID != "printed" {
			t.Fatalf("log = %v, drops = %v, puts = %+v", got.log, got.drops, got.puts)
		}
	})
	t.Run("moves a file that changed kind from the stream that held it", func(t *testing.T) {
		routes := unchanged()
		// pdf1 was a PDF and is a transcript now; call1 was a transcript and is a PDF now.
		vtt := googleChangeFile("pdf1", "text/vtt", "2026-11-05T10:00:00Z", "4", `,"size":"40"`)
		pdf := googleChangeFile("call1", "application/pdf", "2026-11-04T10:00:00Z", "3", `,"size":"12"`)
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"":     {"100": `{"changes":[{"fileId":"pdf1","file":` + vtt + `},{"fileId":"call1","file":` + pdf + `}],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		routes["/drive/v3/files/pdf1"] = func(*http.Request) (int, string) {
			return http.StatusOK, "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n<v Ada>Now a call.\n"
		}
		routes["/drive/v3/files/call1"] = func(*http.Request) (int, string) { return http.StatusOK, "%PDF-1.7\n\xff" }
		w := &googleWorkspace{routes: routes}
		got, _ := changes(t, w, []Table{{Name: "files"}}, cursor, map[string]string{"pdfs pdf1": "1|old", "transcripts call1": "1|old"})
		if fmt.Sprint(got.drops) != "[call1 pdf1]" || len(got.puts) != 2 || got.puts[0].ExternalID != "pdf1" ||
			got.puts[1].ExternalID != "call1" {
			t.Fatalf("drops = %v, offers = %v, puts = %+v", got.drops, got.offers, got.puts)
		}
		// Newest first, then the removals, which have no time.
		want := "[transcripts pdf1 " + got.puts[0].Version + " pdfs call1 " + got.puts[1].Version + " transcripts call1 " + googleNotOfStream +
			" pdfs pdf1 " + googleNotOfStream + "]"
		if fmt.Sprint(got.offers) != want {
			t.Fatalf("offers = %v, want %s", got.offers, want)
		}
	})
	t.Run("skips a changed Doc Drive fails to export, as a full read does", func(t *testing.T) {
		noBackoff(t)
		routes := unchanged()
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"":     {"100": `{"changes":[{"fileId":"doc1","file":` + googleChangeFile("doc1", googleDocType, "2026-10-29T08:00:00Z", "43", "") + `}],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		routes["/drive/v3/files/doc1/export"] = func(*http.Request) (int, string) { return http.StatusBadGateway, `` }
		got, _ := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "files"}}, cursor, nil)
		if fmt.Sprint(got.log) != "[upsert files doc1]" || len(got.puts) != 0 || len(got.drops) != 0 {
			t.Fatalf("log = %v, puts = %v, drops = %v", got.log, got.puts, got.drops)
		}
	})
	t.Run("downloads a changed Excel file, and skips every Sheet Drive fails to export", func(t *testing.T) {
		noBackoff(t)
		routes := unchanged()
		feed := []string{`{"fileId":"book","file":` + googleChangeFile("book", googleExcelType, "2026-10-20T08:00:00Z", "43", `,"size":"900"`) + `}`}
		for _, id := range []string{"sheet1", "sheet2", "sheet3", "sheet4"} {
			feed = append(feed, `{"fileId":"`+id+`","file":`+googleChangeFile(id, googleSheetType, "2026-10-29T08:00:00Z", "43", "")+`}`)
			routes["/drive/v3/files/"+id+"/export"] = func(*http.Request) (int, string) { return http.StatusBadGateway, `` }
		}
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"":     {"100": `{"changes":[` + strings.Join(feed, ",") + `],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"newStartPageToken":"201"}`}})
		book := officeZip(t, officeBook(`<c t="inlineStr"><is><t>edited</t></is></c>`, nil))
		routes["/drive/v3/files/book"] = func(*http.Request) (int, string) { return http.StatusOK, book }
		got, _ := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "files"}}, cursor, map[string]string{"office book": "1|old", "office sheet1": "1|old"})
		if len(got.puts) != 1 || got.puts[0].ExternalID != "book" || !strings.Contains(string(got.puts[0].Text), "edited") || len(got.drops) != 0 {
			t.Fatalf("puts = %v, drops = %v", got.puts, got.drops)
		}
	})
	// Drive refuses a token it no longer takes with a 400 naming the parameter.
	t.Run("reads files in full, from new tokens for every feed, when Drive no longer takes a page token", func(t *testing.T) {
		routes := unchanged()
		feeds := googleFeedRoute(t, map[string]map[string]string{"": {"100": `{"changes":[{"fileId":"doc1","file":` +
			googleChangeFile("doc1", googleDocType, "2026-10-29T08:00:00Z", "43", "") + `}],"newStartPageToken":"101"}`}})
		routes["/drive/v3/changes"] = func(r *http.Request) (int, string) {
			if r.URL.Query().Get("driveId") == "drv1" {
				return http.StatusBadRequest, `{"error":{"code":400,"message":"Invalid Value","errors":[{"domain":"global","reason":"invalid",
					"message":"Invalid Value","locationType":"parameter","location":"pageToken"}]}}`
			}
			return feeds(r)
		}
		w := &googleWorkspace{routes: routes}
		got, next := changes(t, w, []Table{{Name: "files"}}, cursor, nil)
		// The user's feed, read first, takes a new token too, and its Doc is left to the full read.
		if got.resets["files"] != "Drive no longer holds the changes after the cursor" || len(got.offers) != 0 ||
			next != googleCursorHead+`"files":{"user":"500","drives":{"drv1":"600"}},"events":null}` || len(w.requested("/drive/v3/changes?")) != 2 ||
			len(w.requested("/drive/v3/files/")) != 0 {
			t.Fatalf("resets = %v, offers = %v, next = %s, asked %v", got.resets, got.offers, next, w.requested("/drive/"))
		}
		// Another 400 is no expired token.
		routes["/drive/v3/changes"] = googleFailure(http.StatusBadRequest, "Invalid Value", "invalid")
		if _, err := googleAt(t, &googleWorkspace{routes: routes}).Changes(ctx, src, []Table{{Name: "files"}}, cursor, &googleChanges{}); errors.Is(err, errTokenGone) ||
			refusalOf(err) != "Google returned HTTP 400 for /drive/v3/changes" {
			t.Fatalf("Changes error = %v", err)
		}
	})
	// A feed left at its old token would replay what the full read holds,
	// such as files moved into the drive joined, with no feed to cancel it.
	t.Run("reads files in full, from new tokens for every feed, when the user joins or leaves a shared drive", func(t *testing.T) {
		for name, tc := range map[string]struct{ drives, reason, next string }{
			"joins": {`{"drives":[{"id":"drv1"},{"id":"drv3"}]}`, "the user joined shared drive drv3",
				googleCursorHead + `"files":{"user":"500","drives":{"drv1":"600","drv3":"700"}},"events":null}`},
			"leaves": {`{"drives":[]}`, "the user left shared drive drv1", googleCursorHead + `"files":{"user":"500","drives":{}},"events":null}`},
		} {
			routes := unchanged()
			routes["/drive/v3/drives"] = googleDrivesRoute(t, map[string]string{"": tc.drives})
			routes["/drive/v3/changes/startPageToken"] = googleStartRoute(t, map[string]string{"": "500", "drv1": "600", "drv3": "700"})
			w := &googleWorkspace{routes: routes}
			got, next := changes(t, w, []Table{{Name: "files"}}, cursor, nil)
			if got.resets["files"] != tc.reason || next != tc.next || len(w.requested("/drive/v3/changes?")) != 0 {
				t.Errorf("%s: resets = %v, next = %s, feeds = %v", name, got.resets, next, w.requested("/drive/v3/changes?"))
			}
		}
	})
	t.Run("reads files in full when a shared drive's feed is refused", func(t *testing.T) {
		routes := unchanged()
		feeds := googleFeedRoute(t, map[string]map[string]string{"": {"100": `{"newStartPageToken":"101"}`}})
		routes["/drive/v3/changes"] = func(r *http.Request) (int, string) {
			if r.URL.Query().Get("driveId") == "drv1" {
				return googleFailure(http.StatusNotFound, "Shared drive not found: drv1", "notFound")(r)
			}
			return feeds(r)
		}
		routes["/drive/v3/changes/startPageToken"] = googleStartRoute(t, map[string]string{"": "500"})
		got, next := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "files"}}, cursor, nil)
		if got.resets["files"] != "the user can no longer read shared drive drv1" ||
			next != googleCursorHead+`"files":{"user":"500","drives":{"drv1":""}},"events":null}` {
			t.Fatalf("resets = %v, next = %s", got.resets, next)
		}
	})
	// Left out of the cursor, it would be joined at every read.
	t.Run("keeps a shared drive whose token is refused, and reads files in full once Drive gives it one", func(t *testing.T) {
		refused := json.RawMessage(googleCursorHead + `"files":{"user":"100","drives":{"drv1":""}},"events":null}`)
		routes := unchanged()
		routes["/drive/v3/changes/startPageToken"] = googleStartRoute(t, map[string]string{"": "500"})
		w := &googleWorkspace{routes: routes}
		got, next := changes(t, w, []Table{{Name: "files"}}, refused, nil)
		if len(got.resets) != 0 || next != googleCursorHead+`"files":{"user":"101","drives":{"drv1":""}},"events":null}` ||
			len(w.requested("/drive/v3/changes?driveId")) != 0 || len(w.requested("/drive/v3/changes/startPageToken?driveId=drv1")) != 1 {
			t.Fatalf("resets = %v, next = %s, asked %v", got.resets, next, w.requested("/drive/"))
		}
		// Leaving it changes no listing.
		routes["/drive/v3/drives"] = googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`})
		if got, next := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "files"}}, refused, nil); len(got.resets) != 0 ||
			next != googleCursorHead+`"files":{"user":"101","drives":{}},"events":null}` {
			t.Fatalf("resets = %v, next = %s", got.resets, next)
		}
		routes = unchanged()
		got, next = changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "files"}}, refused, nil)
		if got.resets["files"] != "the user can read shared drive drv1 again" ||
			next != googleCursorHead+`"files":{"user":"500","drives":{"drv1":"600"}},"events":null}` {
			t.Fatalf("resets = %v, next = %s", got.resets, next)
		}
	})
	// Its restrictions decide which Docs may be downloaded; Drive's feed
	// doesn't say it shows each of its files again.
	t.Run("reads files in full when a member drive's settings change", func(t *testing.T) {
		for feed, token := range map[string]string{"": "100", "drv1": "200"} {
			pages := map[string]map[string]string{"": {"100": `{"newStartPageToken":"101"}`}, "drv1": {"200": `{"newStartPageToken":"201"}`}}
			pages[feed][token] = `{"changes":[{"changeType":"drive","driveId":"drv1",` +
				`"drive":{"id":"drv1","restrictions":{"downloadRestriction":{"restrictedForReaders":true}}}},{"fileId":"doc1","file":` +
				googleChangeFile("doc1", googleDocType, "2026-10-29T08:00:00Z", "43", "") + `}],"newStartPageToken":"102"}`
			routes := unchanged()
			routes["/drive/v3/changes"] = googleFeedRoute(t, pages)
			w := &googleWorkspace{routes: routes}
			got, next := changes(t, w, []Table{{Name: "files"}}, cursor, nil)
			if got.resets["files"] != "the settings of shared drive drv1 changed" || len(got.log) != 0 || len(got.offers) != 0 ||
				next != googleCursorHead+`"files":{"user":"500","drives":{"drv1":"600"}},"events":null}` {
				t.Errorf("%q's feed: log = %v, resets = %v, next = %s", feed, got.log, got.resets, next)
			}
		}
	})
	// Drive doesn't say it reports the files in a folder moved to the trash.
	t.Run("reads files in full when a folder moves to the trash", func(t *testing.T) {
		folder := func(id, extra string) string {
			return `{"fileId":"` + id + `","file":` + googleChangeFile(id, googleFolderType, "2026-10-29T08:00:00Z", "3", extra) + `}`
		}
		routes := unchanged()
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"": {"100": `{"changes":[` + folder("fold2", "") + `,` + folder("fold1", `,"trashed":true`) + `],"newStartPageToken":"101"}`}})
		// What fold2 holds is listed again: nothing.
		routes["/drive/v3/files"] = googleTreeRoute(t, map[string][]string{"user": nil})
		w := &googleWorkspace{routes: routes}
		got, next := changes(t, w, []Table{{Name: "files"}}, cursor, nil)
		if got.resets["files"] != "folder fold1 moved to the trash" || fmt.Sprint(got.log) != "[upsert files fold2]" || len(w.requested("/drive/v3/files?")) != 1 ||
			next != googleCursorHead+`"files":{"user":"500","drives":{"drv1":"600"}},"events":null}` {
			t.Fatalf("log = %v, resets = %v, next = %s", got.log, got.resets, next)
		}
	})
	t.Run("reads files in full, from new tokens, without a cursor for them", func(t *testing.T) {
		w := &googleWorkspace{routes: unchanged()}
		got, next := changes(t, w, []Table{{Name: "files"}}, json.RawMessage(googleCursorHead+`"files":null,"events":null}`), nil)
		if got.resets["files"] != "the table has no change cursor yet" || next != googleCursorHead+`"files":{"user":"500","drives":{"drv1":"600"}},"events":null}` {
			t.Fatalf("resets = %v, next = %s", got.resets, next)
		}
	})
	// Ending early would lose changes the next read starts after.
	for name, page := range map[string]string{
		"is not JSON":                         `<html>Bad gateway</html>`,
		"is null":                             `null`,
		"names no file":                       `{"changes":[{"changeType":"file","removed":true}],"newStartPageToken":"101"}`,
		"names no drive of a drive's change":  `{"changes":[{"changeType":"drive","removed":true}],"newStartPageToken":"101"}`,
		"lists null":                          `{"changes":[null],"newStartPageToken":"101"}`,
		"shows a file without it":             `{"changes":[{"fileId":"doc1"}],"newStartPageToken":"101"}`,
		"ends without a start token":          `{"changes":[]}`,
		"gives back the token it was asked":   `{"changes":[],"nextPageToken":"100"}`,
		"has a list that is not one":          `{"changes":{"fileId":"doc1"},"newStartPageToken":"101"}`,
		"has a Doc without its modified time": `{"changes":[{"fileId":"doc1","file":{"id":"doc1","mimeType":"` + googleDocType + `"}}],"newStartPageToken":"101"}`,
	} {
		t.Run("fails a change page that "+name, func(t *testing.T) {
			routes := unchanged()
			routes["/drive/v3/changes"] = func(*http.Request) (int, string) { return http.StatusOK, page }
			got := &googleChanges{}
			if _, err := googleAt(t, &googleWorkspace{routes: routes}).Changes(ctx, src, []Table{{Name: "files"}}, cursor, got); err == nil || len(got.resets) != 0 {
				t.Fatalf("Changes = %v, resets = %v; want a failure", err, got.resets)
			}
		})
	}
	t.Run("fails a feed refused after its first page", func(t *testing.T) {
		routes := unchanged()
		routes["/drive/v3/changes"] = func(r *http.Request) (int, string) {
			if r.URL.Query().Get("pageToken") == "100" {
				return http.StatusOK, `{"changes":[],"nextPageToken":"100b"}`
			}
			return googleFailure(http.StatusNotFound, "Not Found", "notFound")(r)
		}
		_, err := googleAt(t, &googleWorkspace{routes: routes}).Changes(ctx, src, []Table{{Name: "files"}}, cursor, &googleChanges{})
		if want := "Google stopped listing /drive/v3/changes as ada@acme.com part way through; try again"; refusalOf(err) != want {
			t.Fatalf("Changes error = %v", err)
		}
		// The user's own feed refused is no shared drive left.
		routes["/drive/v3/changes"] = googleFailure(http.StatusNotFound, "Not Found", "notFound")
		if _, err := googleAt(t, &googleWorkspace{routes: routes}).Changes(ctx, src, []Table{{Name: "files"}}, cursor, &googleChanges{}); !errors.Is(err, errNoAccess) {
			t.Fatalf("Changes error = %v", err)
		}
	})

	// ev1 changed in the window; ev2 and an instance of ev3 were cancelled;
	// ev5 moved past the window and ev6 is long past: neither is in it.
	adaChanges := map[string]string{
		"s1": `{"items":[` + googleTestEvent("ev1", soon, `"attendees":[{"email":"Ada@acme.com","responseStatus":"accepted","self":true},
			{"email":"grace@acme.com","responseStatus":"needsAction"},{"email":"room@resource.calendar.google.com","resource":true}]`) + `],"nextPageToken":"p2"}`,
		"s1/p2": `{"items":[{"id":"ev2","status":"cancelled"},{"id":"ev3_20261101T090000Z","status":"cancelled","recurringEventId":"ev3"},
			` + googleTestEvent("ev5", now.AddDate(0, 0, 60), "") + `,` + googleTestEvent("ev6", now.AddDate(0, 0, -200), "") + `],"nextSyncToken":"s2"}`,
	}
	t.Run("replaces a changed event's rows, removes a cancelled one's, and leaves one outside the window", func(t *testing.T) {
		routes := unchanged()
		routes["/calendar/v3/calendars/ada@acme.com/events"] = googleEventFeed(t, 90, adaChanges)
		w := &googleWorkspace{routes: routes}
		got, next := changes(t, w, allFollowed[1:], cursor, nil)
		want := []string{"upsert calendar_events ada@acme.com:ev1", "cascade event_attendees event_id=ada@acme.com:ev1",
			"upsert event_attendees ada@acme.com:ev1 ada@acme.com", "upsert event_attendees ada@acme.com:ev1 grace@acme.com",
			"delete calendar_events ada@acme.com:ev2", "cascade event_attendees event_id=ada@acme.com:ev2",
			"delete calendar_events ada@acme.com:ev3_20261101T090000Z", "cascade event_attendees event_id=ada@acme.com:ev3_20261101T090000Z"}
		if !slices.Equal(got.log, want) || len(got.resets) != 0 {
			t.Fatalf("log = %v, resets = %v", got.log, got.resets)
		}
		if row := got.rows["calendar_events"][0]; row["start_at"] != soon.Format(time.RFC3339) || row["attendee_count"] != float64(2) || row["summary"] != "Event ev1" {
			t.Fatalf("row = %v", row)
		}
		if want := googleCursorHead + `"files":null,"events":{"ada@acme.com":"s2","en.uk#holiday@group.v.calendar.google.com":"h2"}}`; next != want {
			t.Fatalf("next = %s", next)
		}
		if len(w.requested("/drive/")) != 0 {
			t.Fatalf("asked Drive %v", w.requested("/drive/"))
		}
	})
	t.Run("takes an event's last change in a list", func(t *testing.T) {
		routes := unchanged()
		routes["/calendar/v3/calendars/ada@acme.com/events"] = googleEventFeed(t, 90, map[string]string{
			"s1":    `{"items":[` + googleTestEvent("ev1", soon, "") + `],"nextPageToken":"p2"}`,
			"s1/p2": `{"items":[{"id":"ev1","status":"cancelled"}],"nextSyncToken":"s2"}`})
		got, _ := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "calendar_events"}}, cursor, nil)
		if fmt.Sprint(got.log) != "[upsert calendar_events ada@acme.com:ev1 delete calendar_events ada@acme.com:ev1]" {
			t.Fatalf("log = %v", got.log)
		}
	})
	// The table's earlier rows go by DeleteWhere, but not the ones an earlier
	// copy wrote in the same read: they go by key.
	t.Run("takes back the attendees an earlier copy of an event wrote", func(t *testing.T) {
		ev1 := googleTestEvent("ev1", soon, `"attendees":[{"email":"ada@acme.com"},{"email":"grace@acme.com"}]`)
		for name, tc := range map[string]struct{ later, log string }{
			"cancelled": {`{"id":"ev1","status":"cancelled"}`, "[delete calendar_events ada@acme.com:ev1 cascade event_attendees event_id=ada@acme.com:ev1 " +
				"delete event_attendees ada@acme.com:ev1 ada@acme.com delete event_attendees ada@acme.com:ev1 grace@acme.com]"},
			"changed": {googleTestEvent("ev1", soon, `"attendees":[{"email":"ada@acme.com"}]`), "[upsert calendar_events ada@acme.com:ev1 " +
				"cascade event_attendees event_id=ada@acme.com:ev1 delete event_attendees ada@acme.com:ev1 ada@acme.com " +
				"delete event_attendees ada@acme.com:ev1 grace@acme.com upsert event_attendees ada@acme.com:ev1 ada@acme.com]"},
		} {
			routes := unchanged()
			routes["/calendar/v3/calendars/ada@acme.com/events"] = googleEventFeed(t, 90, map[string]string{
				"s1": `{"items":[` + ev1 + `],"nextPageToken":"p2"}`, "s1/p2": `{"items":[` + tc.later + `],"nextSyncToken":"s2"}`})
			got, _ := changes(t, &googleWorkspace{routes: routes}, allFollowed[1:], cursor, nil)
			first := "[upsert calendar_events ada@acme.com:ev1 cascade event_attendees event_id=ada@acme.com:ev1 " +
				"upsert event_attendees ada@acme.com:ev1 ada@acme.com upsert event_attendees ada@acme.com:ev1 grace@acme.com "
			if fmt.Sprint(got.log) != first+strings.TrimPrefix(tc.log, "[") {
				t.Errorf("%s: log = %v", name, got.log)
			}
		}
	})
	t.Run("writes only the event table followed", func(t *testing.T) {
		routes := unchanged()
		routes["/calendar/v3/calendars/ada@acme.com/events"] = googleEventFeed(t, 90, adaChanges)
		got, _ := changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "calendar_events"}}, cursor, nil)
		if fmt.Sprint(got.log) != "[upsert calendar_events ada@acme.com:ev1 delete calendar_events ada@acme.com:ev2 "+
			"delete calendar_events ada@acme.com:ev3_20261101T090000Z]" {
			t.Fatalf("log = %v", got.log)
		}
		got, _ = changes(t, &googleWorkspace{routes: routes}, []Table{{Name: "event_attendees"}}, cursor, nil)
		if len(got.log) != 5 || slices.ContainsFunc(got.log, func(l string) bool { return strings.Contains(l, "calendar_events") }) {
			t.Fatalf("log = %v", got.log)
		}
	})
	// A calendar the user just subscribed to has no token.
	t.Run("lists a calendar without a token from its window, keeping what is in it", func(t *testing.T) {
		routes := unchanged()
		routes["/calendar/v3/calendars/en.uk#holiday@group.v.calendar.google.com/events"] = googleEventFeed(t, 90, map[string]string{
			"window": `{"items":[{"id":"hol1","status":"confirmed","start":{"date":"` + soon.Format(time.DateOnly) + `"},"end":{"date":"` +
				soon.AddDate(0, 0, 1).Format(time.DateOnly) + `"}},{"id":"hol0","status":"cancelled"}],"nextSyncToken":"hw"}`})
		got, next := changes(t, &googleWorkspace{routes: routes}, allFollowed[1:], json.RawMessage(googleCursorHead+`"files":null,"events":{"ada@acme.com":"s1"}}`), nil)
		want := []string{"upsert calendar_events en.uk#holiday@group.v.calendar.google.com:hol1",
			"cascade event_attendees event_id=en.uk#holiday@group.v.calendar.google.com:hol1",
			"delete calendar_events en.uk#holiday@group.v.calendar.google.com:hol0",
			"cascade event_attendees event_id=en.uk#holiday@group.v.calendar.google.com:hol0"}
		if !slices.Equal(got.log, want) || len(got.resets) != 0 || !strings.Contains(next, `"en.uk#holiday@group.v.calendar.google.com":"hw"`) {
			t.Fatalf("log = %v, resets = %v, next = %s", got.log, got.resets, next)
		}
	})
	// Calendar answers a sync token it no longer takes with 410 Gone.
	t.Run("reads the event tables in full when Calendar no longer takes a sync token", func(t *testing.T) {
		routes := unchanged()
		ada := googleEventFeed(t, 90, map[string]string{"window": `{"items":[],"nextSyncToken":"w1"}`})
		routes["/calendar/v3/calendars/ada@acme.com/events"] = func(r *http.Request) (int, string) {
			if r.URL.Query().Has("syncToken") {
				return googleFailure(http.StatusGone, "Sync token is no longer valid, a full sync is required.", "fullSyncRequired")(r)
			}
			return ada(r)
		}
		got, next := changes(t, &googleWorkspace{routes: routes}, allFollowed[1:], cursor, nil)
		reason := "Google no longer holds the changes of calendar ada@acme.com"
		if fmt.Sprint(got.resets) != fmt.Sprint(map[string]string{"calendar_events": reason, "event_attendees": reason}) ||
			next != googleCursorHead+`"files":null,"events":{"ada@acme.com":"w1","en.uk#holiday@group.v.calendar.google.com":"h2"}}` {
			t.Fatalf("resets = %v, next = %s", got.resets, next)
		}
	})
	t.Run("reads the event tables in full when a calendar leaves the list or its events are refused", func(t *testing.T) {
		for name, tc := range map[string]struct{ cursor, reason, next string }{
			"left": {googleCursorHead + `"files":null,"events":{"ada@acme.com":"s1","gone@acme.com":"g1"}}`, "calendar gone@acme.com left the user's calendar list",
				googleCursorHead + `"files":null,"events":{"ada@acme.com":"s2","en.uk#holiday@group.v.calendar.google.com":"hw"}}`},
			"refused": {googleCursorHead + `"files":null,"events":{"grace@acme.com":"r1"}}`, "the user can no longer read the events of calendar grace@acme.com",
				googleCursorHead + `"files":null,"events":{"ada@acme.com":"w1","en.uk#holiday@group.v.calendar.google.com":"hw"}}`},
			"left, listed by its window": {googleCursorHead + `"files":null,"events":{"ada@acme.com":"s1","gone@acme.com":""}}`,
				"calendar gone@acme.com left the user's calendar list",
				googleCursorHead + `"files":null,"events":{"ada@acme.com":"s2","en.uk#holiday@group.v.calendar.google.com":"hw"}}`},
			"refused, listed by its window": {googleCursorHead + `"files":null,"events":{"ada@acme.com":"s1","grace@acme.com":""}}`,
				"the user can no longer read the events of calendar grace@acme.com",
				googleCursorHead + `"files":null,"events":{"ada@acme.com":"s2","en.uk#holiday@group.v.calendar.google.com":"hw"}}`},
			"none": {googleCursorHead + `"files":null,"events":null}`, "the table has no change cursor yet",
				googleCursorHead + `"files":null,"events":{"ada@acme.com":"w1","en.uk#holiday@group.v.calendar.google.com":"hw"}}`},
		} {
			got, next := changes(t, &googleWorkspace{routes: unchanged()}, allFollowed[1:], json.RawMessage(tc.cursor), nil)
			if got.resets["calendar_events"] != tc.reason || got.resets["event_attendees"] != tc.reason || next != tc.next {
				t.Errorf("%s: resets = %v, next = %s", name, got.resets, next)
			}
		}
	})
	t.Run("fails the event tables on a refusal that is no token's", func(t *testing.T) {
		noBackoff(t)
		routes := unchanged()
		routes["/calendar/v3/calendars/ada@acme.com/events"] = googleFailure(http.StatusForbidden, "Calendar usage limits exceeded.", "quotaExceeded")
		got := &googleChanges{}
		_, err := googleAt(t, &googleWorkspace{routes: routes}).Changes(ctx, src, allFollowed[1:], cursor, got)
		if refusalOf(err) != "this service account has used up its Google rate limit; try again in a few minutes" || len(got.resets) != 0 {
			t.Fatalf("Changes error = %v, resets = %v", err, got.resets)
		}
	})
	// A spool that fails takes no more changes.
	t.Run("stops at the writer's error", func(t *testing.T) {
		routes := unchanged()
		routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"": {"100": `{"changes":[{"fileId":"sheet1","file":` + googleChangeFile("sheet1", "application/vnd.google-apps.drawing",
				"2026-10-29T08:00:00Z", "10", "") + `},{"fileId":"fold1","removed":true}],"newStartPageToken":"101"}`},
			"drv1": {"200": `{"changes":[{"fileId":"deck1","removed":true}],"newStartPageToken":"201"}`}})
		routes["/calendar/v3/calendars/ada@acme.com/events"] = googleEventFeed(t, 90, adaChanges)
		full := errors.New("spool full")
		for _, table := range []string{"files", "calendar_events", "event_attendees"} {
			for _, at := range []string{"upsert", "delete", "cascade"} {
				got := &googleChanges{}
				failing := &failingChanges{googleChanges: got, table: table, at: at, err: full}
				_, err := googleAt(t, &googleWorkspace{routes: routes}).Changes(ctx, src, allFollowed, cursor, failing)
				wrote := slices.ContainsFunc(got.log, func(l string) bool { return strings.HasPrefix(l, at+" "+table+" ") })
				if wrote != errors.Is(err, full) {
					t.Errorf("%s %s: Changes error = %v after %v", at, table, err, got.log)
				}
			}
		}
	})
	t.Run("starts over on a cursor it can't read", func(t *testing.T) {
		_, err := googleAt(t, &googleWorkspace{}).Changes(ctx, src, allFollowed, json.RawMessage(`[]`), &googleChanges{})
		if !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("Changes error = %v, want ErrCursorExpired", err)
		}
	})
	// A settings change can race a sync queued before it.
	t.Run("starts over on a cursor taken as another user or for another window", func(t *testing.T) {
		for _, settings := range []string{`{"version":2,"subject":"grace@acme.com","event_days":90}`, `{"version":2,"subject":"ada@acme.com","event_days":30}`} {
			other := src
			other.Settings = json.RawMessage(settings)
			w := &googleWorkspace{routes: unchanged()}
			if _, err := googleAt(t, w).Changes(ctx, other, allFollowed, cursor, &googleChanges{}); !errors.Is(err, ErrCursorExpired) || len(w.requested("/")) != 0 {
				t.Errorf("%s: Changes error = %v after %v", settings, err, w.requested("/"))
			}
		}
	})
	t.Run("refuses a table it doesn't follow and settings Prepare never stores", func(t *testing.T) {
		var invalidErr *InvalidError
		if _, err := googleAt(t, &googleWorkspace{}).Changes(ctx, src, []Table{{Name: "users"}}, cursor, &googleChanges{}); !errors.As(err, &invalidErr) {
			t.Fatalf("Changes error = %v, want InvalidError", err)
		}
		bad := Source{Secret: "{}", Settings: googleSettings}
		if _, err := googleAt(t, &googleWorkspace{}).Changes(ctx, bad, allFollowed, cursor, &googleChanges{}); !errors.As(err, &invalidErr) {
			t.Fatalf("Changes error = %v, want InvalidError", err)
		}
		if _, err := googleAt(t, &googleWorkspace{}).Start(ctx, bad, allFollowed); !errors.As(err, &invalidErr) {
			t.Fatalf("Start error = %v, want InvalidError", err)
		}
	})
	t.Run("keeps an event in the window as Calendar does", func(t *testing.T) {
		from, to := googleWindow(now, 90)
		for event, want := range map[string]bool{
			googleTestEvent("in", soon, ""):                                        true,
			googleTestEvent("ends at the start", from.Add(-time.Hour), ""):         false,
			googleTestEvent("ends after the start", from.Add(-30*time.Minute), ""): true,
			googleTestEvent("starts at the end", to, ""):                           false,
			`{"id":"day","start":{"date":"` + soon.Format(time.DateOnly) + `"},"end":{"date":"` + soon.AddDate(0, 0, 1).Format(time.DateOnly) + `"}}`: true,
			`{"id":"no times"}`: false,
			`{"id":"bad time","start":{"dateTime":"soon"},"end":{"dateTime":"later"}}`: false,
		} {
			var e map[string]any
			if err := json.Unmarshal([]byte(event), &e); err != nil {
				t.Fatal(err)
			}
			if got := googleInWindow(e, from, to); got != want {
				t.Errorf("googleInWindow(%s) = %v", event, got)
			}
		}
	})
}

// Under a folder scope, the cursor keeps the folders it read (googleTree's
// Top, Sub and Deep for Top): a file is in it by its parent, a folder
// joining it has what it holds listed, and one leaving it reads the files
// in full.
func TestGoogleFolderChanges(t *testing.T) {
	ctx := context.Background()
	src := googleScoped("top")
	const head = `{"version":2,"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["top"]},`
	const fresh = head + `"files":{"user":"500","drives":{"drv1":"600"},"kept":["deep","sub","top"]},"events":null}`
	cursor := json.RawMessage(head + `"files":{"user":"100","drives":{"drv1":"200"},"kept":["deep","sub","top"]},"events":null}`)
	files := []Table{{Name: "files"}}
	// routes serve googleTree and the feeds' pages: the user's from 100 and drv1's from 200.
	routes := func(t *testing.T, user, drv1 string) map[string]func(*http.Request) (int, string) {
		routes := googleTreeRoutes(t)
		maps.Copy(routes, map[string]func(*http.Request) (int, string){
			"/drive/v3/drives":                 googleDrivesRoute(t, map[string]string{"": `{"drives":[{"id":"drv1"}]}`}),
			"/drive/v3/changes/startPageToken": googleStartRoute(t, map[string]string{"": "500", "drv1": "600"}),
			"/drive/v3/changes": googleFeedRoute(t, map[string]map[string]string{
				"": {"100": `{"changes":[` + user + `],"newStartPageToken":"101"}`}, "drv1": {"200": `{"changes":[` + drv1 + `],"newStartPageToken":"201"}`}}),
			"/drive/v3/files/docTop/export":   func(*http.Request) (int, string) { return http.StatusOK, "Plan." },
			"/drive/v3/files/docOther/export": func(*http.Request) (int, string) { return http.StatusOK, "Diary." },
			"/drive/v3/files/pdfDeep":         func(*http.Request) (int, string) { return http.StatusOK, "%PDF-1.7" },
		})
		return routes
	}
	// change is a change to file id of type mimeType in parent; "" for none, extra added.
	change := func(id, mimeType, parent, extra string) string {
		if parent != "" {
			extra = `,"parents":["` + parent + `"]` + extra
		}
		return `{"fileId":"` + id + `","file":` + googleChangeFile(id, mimeType, "2026-10-29T08:00:00Z", "5", extra) + `}`
	}
	read := func(t *testing.T, w *googleWorkspace, cursor json.RawMessage, held map[string]string) (*googleChanges, string) {
		t.Helper()
		got := &googleChanges{googleDocs: googleDocs{held: held}}
		next, err := googleAt(t, w).Changes(ctx, src, files, cursor, got)
		if err != nil {
			t.Fatal(err)
		}
		return got, string(next)
	}
	// listed are the files listings w was asked.
	listed := func(w *googleWorkspace) []string {
		var qs []string
		for _, a := range w.requested("/drive/v3/files?") {
			u, _ := url.Parse(a)
			qs = append(qs, u.Query().Get("q"))
		}
		return qs
	}

	t.Run("starts with the folders it keeps, listed after the tokens", func(t *testing.T) {
		w := &googleWorkspace{routes: routes(t, "", "")}
		start, err := googleAt(t, w).Start(ctx, src, files)
		if err != nil || string(start.Cursor) != fresh {
			t.Fatalf("Start = (%s, %v), want %s", start.Cursor, err, fresh)
		}
		asked := w.requested("/drive/")
		if i := slices.IndexFunc(asked, func(a string) bool { return strings.HasPrefix(a, "/drive/v3/files") }); i < 0 ||
			slices.ContainsFunc(asked[:i], func(a string) bool {
				return !strings.HasPrefix(a, "/drive/v3/drives") && !strings.HasPrefix(a, "/drive/v3/changes/")
			}) ||
			!slices.Equal(asked[i:i+1], []string{"/drive/v3/files/top?fields=" + url.QueryEscape(googleFileFieldList+",trashed") + "&supportsAllDrives=true"}) {
			t.Fatalf("asked %v", asked)
		}
		// The folders under the chosen one alone, nothing else.
		only := "mimeType='" + googleFolderType + "' and trashed=false and "
		if got := listed(w); !slices.Equal(got, []string{only + "('top' in parents)", only + "('sub' in parents)", only + "('deep' in parents)"}) {
			t.Fatalf("listed %q", got)
		}
		// Without folders, the cursor is as before folder scopes.
		w = &googleWorkspace{routes: routes(t, "", "")}
		start, err = googleAt(t, w).Start(ctx, googleSource(), files)
		if err != nil || string(start.Cursor) != googleCursorHead+`"files":{"user":"500","drives":{"drv1":"600"}},"events":null}` ||
			len(w.requested("/drive/v3/files")) != 0 {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
	})
	t.Run("writes a file in the folders, and deletes one outside them, moved out or new", func(t *testing.T) {
		user := strings.Join([]string{
			change("docTop", googleDocType, "top", ""),
			// Moved out of Deep into Other.
			change("pdfDeep", "application/pdf", "other", `,"size":"9"`),
			// New in Other, which isn't read.
			change("docNew", googleDocType, "other", ""),
			// Shared with the user without a parent they can read.
			change("docShared", googleDocType, "", ""),
		}, ",")
		w := &googleWorkspace{routes: routes(t, user, change("sheetC", "application/vnd.google-apps.drawing", "contracts", ""))}
		got, next := read(t, w, cursor, map[string]string{"pdfs pdfDeep": "1|old"})
		want := "[upsert files docTop delete files pdfDeep delete files docNew delete files docShared delete files sheetC]"
		if fmt.Sprint(got.log) != want || len(got.resets) != 0 {
			t.Fatalf("log = %v, resets = %v", got.log, got.resets)
		}
		// Only the kept Doc is offered; the moved PDF's document goes with its row.
		if fmt.Sprint(got.offers) != "[docs docTop "+got.puts[0].Version+"]" || len(got.drops) != 0 ||
			len(w.requested("/drive/v3/files/docNew")) != 0 || len(w.requested("/drive/v3/files/pdfDeep")) != 0 {
			t.Fatalf("offers = %v, drops = %v, asked %v", got.offers, got.drops, w.requested("/drive/v3/files/"))
		}
		if next != head+`"files":{"user":"101","drives":{"drv1":"201"},"kept":["deep","sub","top"]},"events":null}` {
			t.Fatalf("next = %s", next)
		}
		// The folders are not listed again.
		if got := listed(w); len(got) != 0 {
			t.Fatalf("listed %v", got)
		}
	})
	t.Run("keeps a folder renamed in it, and leaves out one changed outside it", func(t *testing.T) {
		user := strings.Join([]string{
			change("sub", googleFolderType, "top", ""),
			// The chosen folder is kept wherever it moves.
			change("top", googleFolderType, "other", ""),
			change("other", googleFolderType, "0Amy", ""),
			// A folder outside the scope moved to the trash holds none of its files.
			change("lone", googleFolderType, "", `,"trashed":true`),
		}, ",")
		got, _ := read(t, &googleWorkspace{routes: routes(t, user, "")}, cursor, nil)
		// What each kept folder holds is listed again, for its folder_path.
		want := "[upsert files deep upsert files pdfDeep upsert files sub upsert files sub upsert files docTop upsert files top " +
			"delete files other delete files lone]"
		if fmt.Sprint(got.log) != want || len(got.resets) != 0 {
			t.Fatalf("log = %v, resets = %v", got.log, got.resets)
		}
		// Up to the chosen folder, never above it, by the names the changes
		// show (Deep's, listed under Sub before Top's change was read, names
		// Top as Drive's lookup of it does).
		for id, path := range map[string]any{"pdfDeep": "Top/File sub/Deep", "sub": "File top", "docTop": "File top", "top": nil} {
			if row := got.row("files", id); row == nil || row["folder_path"] != path {
				t.Errorf("%s = %v; want folder_path %v", id, row, path)
			}
		}
	})
	// Drive reports the folder, not the files under it.
	t.Run("lists what a folder joining the folders holds, never Drive in full", func(t *testing.T) {
		user := strings.Join([]string{
			// New in Top: it holds nothing yet.
			change("fresh", googleFolderType, "top", ""),
			// Other, with its Doc, moved into Deep.
			change("other", googleFolderType, "deep", ""),
			// A Sheet new in Other, kept from then on.
			change("sheetOther", "application/vnd.google-apps.drawing", "other", ""),
		}, ",")
		w := &googleWorkspace{routes: routes(t, user, "")}
		got, next := read(t, w, cursor, nil)
		if fmt.Sprint(got.log) != "[upsert files fresh upsert files docOther upsert files other upsert files sheetOther]" || len(got.resets) != 0 {
			t.Fatalf("log = %v, resets = %v", got.log, got.resets)
		}
		if got := listed(w); !slices.Equal(got, []string{"trashed=false and ('fresh' in parents)", "trashed=false and ('other' in parents)"}) {
			t.Fatalf("listed %q", got)
		}
		if len(got.offers) != 1 || !strings.HasPrefix(got.offers[0], "docs docOther ") {
			t.Fatalf("offers = %v", got.offers)
		}
		if next != head+`"files":{"user":"101","drives":{"drv1":"201"},"kept":["deep","fresh","other","sub","top"]},"events":null}` {
			t.Fatalf("next = %s", next)
		}
	})
	// A sync leaves out a chosen folder it can't read, so the cursor may keep none.
	t.Run("reads a cursor that keeps no folders, listing a chosen one back in Drive", func(t *testing.T) {
		bare := json.RawMessage(head + `"files":{"user":"100","drives":{"drv1":"200"}},"events":null}`)
		user := change("docTop", googleDocType, "top", "") + "," + change("top", googleFolderType, "0Amy", "")
		got, next := read(t, &googleWorkspace{routes: routes(t, user, "")}, bare, nil)
		want := "[delete files docTop upsert files sub upsert files docTop upsert files deep upsert files pdfDeep upsert files top]"
		if fmt.Sprint(got.log) != want || len(got.resets) != 0 {
			t.Fatalf("log = %v, resets = %v", got.log, got.resets)
		}
		if next != head+`"files":{"user":"101","drives":{"drv1":"201"},"kept":["deep","sub","top"]},"events":null}` {
			t.Fatalf("next = %s", next)
		}
		// Still none: every file is outside the folders.
		got, next = read(t, &googleWorkspace{routes: routes(t, change("docTop", googleDocType, "top", ""), "")}, bare, nil)
		if fmt.Sprint(got.log) != "[delete files docTop]" || next != head+`"files":{"user":"101","drives":{"drv1":"201"}},"events":null}` {
			t.Fatalf("log = %v, next = %s", got.log, next)
		}
	})
	t.Run("reads files in full when a folder leaves the folders", func(t *testing.T) {
		for name, tc := range map[string]struct{ change, reset string }{
			"moved out":            {change("sub", googleFolderType, "other", ""), "folder sub left the Drive folders read"},
			"moved to the trash":   {change("deep", googleFolderType, "sub", `,"trashed":true`), "folder deep left the Drive folders read"},
			"no longer readable":   {`{"fileId":"sub","removed":true}`, "folder sub left the Drive folders read"},
			"chosen, in the trash": {change("top", googleFolderType, "0Amy", `,"trashed":true`), "folder top left the Drive folders read"},
			// Joined from a shared drive the user is not in: its listing is refused.
			"joined, unlisted": {change("far", googleFolderType, "deep", `,"driveId":"drv2"`), "folder far joined the Drive folders read"},
		} {
			got, next := read(t, &googleWorkspace{routes: routes(t, change("docTop", googleDocType, "top", "")+","+tc.change, "")}, cursor, nil)
			// The Doc before it is left to the full read, from new tokens and the folders as they are now.
			if got.resets["files"] != tc.reset || len(got.offers) != 0 || next != fresh {
				t.Errorf("%s: resets = %v, offers = %v, next = %s", name, got.resets, got.offers, next)
			}
		}
	})
	// A settings change can race a sync queued before it: the files of
	// other folders are no change of these.
	t.Run("starts over on a cursor taken under other folders", func(t *testing.T) {
		unscoped := json.RawMessage(googleCursorHead + `"files":{"user":"100","drives":{"drv1":"200"}},"events":null}`)
		for name, tc := range map[string]struct {
			src    Source
			cursor json.RawMessage
		}{
			"none before":   {src, unscoped},
			"none now":      {googleSource(), cursor},
			"another":       {googleScoped("top", "legal"), cursor},
			"another order": {googleScoped("legal", "top"), json.RawMessage(strings.Replace(string(cursor), `["top"]`, `["top","legal"]`, 1))},
		} {
			w := &googleWorkspace{routes: routes(t, "", "")}
			if _, err := googleAt(t, w).Changes(ctx, tc.src, files, tc.cursor, &googleChanges{}); !errors.Is(err, ErrCursorExpired) || len(w.requested("/")) != 0 {
				t.Errorf("%s: Changes error = %v after %v", name, err, w.requested("/"))
			}
		}
		// The same folders read on.
		if _, err := googleAt(t, &googleWorkspace{routes: routes(t, "", "")}).Changes(ctx, src, files, cursor, &googleChanges{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("fails a listing Drive refuses", func(t *testing.T) {
		for name, user := range map[string]string{
			"a joining folder's": change("fresh", googleFolderType, "top", ""),
			"a reset's start's":  change("sub", googleFolderType, "other", ""),
		} {
			r := routes(t, user, "")
			r["/drive/v3/files"] = googleFailure(http.StatusBadRequest, "Invalid Value", "invalid")
			if _, err := googleAt(t, &googleWorkspace{routes: r}).Changes(ctx, src, files, cursor, &googleChanges{}); err == nil || errors.Is(err, errFilesReset) {
				t.Errorf("%s: Changes error = %v", name, err)
			}
		}
		r := routes(t, "", "")
		r["/drive/v3/files"] = googleFailure(http.StatusBadRequest, "Invalid Value", "invalid")
		if _, err := googleAt(t, &googleWorkspace{routes: r}).Start(ctx, src, files); err == nil {
			t.Fatal("Start took a refused folder listing")
		}
	})
}
