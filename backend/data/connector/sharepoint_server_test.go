package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/gateway"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// gatewayFake is what a connection's gateway pushed, as the store keeps it:
// each external id's latest write by seq, and the last complete snapshot.
type gatewayFake struct {
	rows     []gateway.Row
	snap     *gateway.Snapshot
	snapAt   time.Time
	err      error
	reads    int
	readSize []int
}

func (g *gatewayFake) GatewaySeq(context.Context, string) (int64, error) {
	var seq int64
	for _, r := range g.rows {
		seq = max(seq, r.Seq)
	}
	return seq, g.err
}

func (g *gatewayFake) GatewayRows(_ context.Context, _ string, after int64, limit int) ([]gateway.Row, error) {
	g.reads++
	var out []gateway.Row
	for _, r := range g.rows {
		if r.Seq > after {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b gateway.Row) int { return int(a.Seq - b.Seq) })
	out = out[:min(limit, len(out))]
	g.readSize = append(g.readSize, len(out))
	return out, g.err
}

func (g *gatewayFake) GatewaySnapshot(context.Context, string) (gateway.Snapshot, time.Time, bool, error) {
	if g.snap == nil {
		return gateway.Snapshot{}, time.Time{}, false, g.err
	}
	return *g.snap, g.snapAt, true, g.err
}

func (g *gatewayFake) GatewaySnapshotAt(context.Context, string) (time.Time, bool, error) {
	return g.snapAt, g.snap != nil, g.err
}

// push writes id's next version, pending; text "" is a document a sync
// published (its text dropped), and gone a tombstone.
func (g *gatewayFake) push(id, version, text string, gone bool) {
	seq, _ := g.GatewaySeq(context.Background(), "")
	g.rows = slices.DeleteFunc(g.rows, func(r gateway.Row) bool { return r.ExternalID == id })
	row := gateway.Row{Seq: seq + 1, ExternalID: id}
	if !gone {
		row.Stored = &gateway.Stored{Meta: gateway.Meta{Version: version, Library: "Shared Documents", Title: id + ".docx",
			URL: "https://sp.corp.example/" + id, Item: "scope:" + id, ModifiedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}}
		if text != "" {
			row.Stored.Pending = []byte(text)
		}
	}
	g.rows = append(g.rows, row)
}

// spDocs is a DocumentWriter holding versions by external id: Want says
// yes to a version it doesn't hold, and it records each Put and Drop.
type spDocs struct {
	held  map[string]string
	puts  []Document
	drops []string
}

func (d *spDocs) Want(_, id, version string) bool { return d.held[id] != version }
func (d *spDocs) Put(_ context.Context, _ string, doc Document) error {
	d.puts = append(d.puts, doc)
	d.held[doc.ExternalID] = doc.Version
	return nil
}
func (d *spDocs) Drop(_, id string) error { d.drops = append(d.drops, id); return nil }
func (d *spDocs) Missed(_, id string, _ MissReason) error {
	return fmt.Errorf("a Missed of document %s", id)
}

func (d *spDocs) Held(_, id string) (string, bool) { v, ok := d.held[id]; return v, ok }
func (d *spDocs) Paused(string) bool               { return false }

// spChanges is a ChangeWriter recording upserts and deletes by key.
type spChanges struct {
	*spDocs
	upserts []string
	deletes []string
}

func (c *spChanges) Upsert(string, map[string]any) error {
	return errors.New("rows are written as JSON")
}
func (c *spChanges) UpsertJSON(_ string, row []byte) error {
	var r struct {
		ExternalID string `json:"external_id"`
	}
	_ = json.Unmarshal(row, &r)
	c.upserts = append(c.upserts, r.ExternalID)
	return nil
}
func (c *spChanges) Delete(_ string, key map[string]any) error {
	c.deletes = append(c.deletes, fmt.Sprint(key["external_id"]))
	return nil
}
func (c *spChanges) DeleteWhere(string, string, any) error { return errors.New("no cascade") }
func (c *spChanges) Reset(string, string)                  {}

func sharepointWith(g *gatewayFake) *sharepointServerKind {
	k, err := NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}).WithGatewayPushes(g).Kind("sharepoint_server")
	if err != nil {
		panic(err)
	}
	return k.(*sharepointServerKind)
}

var spSource = Source{ConnectorID: "conn-sp", Settings: json.RawMessage(`{"description":"Finance"}`)}

func TestSharePointServerSettings(t *testing.T) {
	k := &sharepointServerKind{}
	got, err := k.Prepare(Source{Settings: json.RawMessage(`{"description":"  Finance libraries  "}`)})
	if err != nil || string(got) != `{"description":"Finance libraries"}` {
		t.Fatalf("Prepare = %s, %v", got, err)
	}
	if got, err := k.Prepare(Source{}); err != nil || string(got) != `{"description":""}` {
		t.Fatalf("Prepare of nothing = %s, %v", got, err)
	}
	for name, src := range map[string]Source{
		"a key":             {Secret: "hx_ev_x", Settings: json.RawMessage(`{}`)},
		"another setting":   {Settings: json.RawMessage(`{"site":"x"}`)},
		"a long one":        {Settings: json.RawMessage(`{"description":"` + strings.Repeat("é", 1001) + `"}`)},
		"settings not JSON": {Settings: json.RawMessage(`{`)},
	} {
		var bad *InvalidError
		if _, err := k.Prepare(src); !errors.As(err, &bad) {
			t.Errorf("%s: %v", name, err)
		}
	}
	d, err := k.Discover(context.Background(), spSource)
	if err != nil || len(d.Tables) != 1 || d.Tables[0].Name != "documents" || !slices.Equal(d.Tables[0].PrimaryKey, []string{"external_id"}) {
		t.Fatalf("Discover = %+v, %v", d, err)
	}
	streams := k.Streams(spSource)
	if len(streams) != 1 || streams[0].Title != "Documents" || streams[0].Description != "Finance" || streams[0].Keep.Newest() != 0 {
		t.Fatalf("streams = %+v", streams)
	}
	if k.Streams(Source{})[0].Description == "" {
		t.Fatal("a connection with no description has a set with none")
	}
	if k.Capture(spSource, "documents") != CaptureEvents || k.Capture(spSource, "other") != CaptureFull || k.Hint("anything") != "" {
		t.Fatal("capture or hint")
	}
	if k.Name() != "sharepoint_server" || k.DisplayName() != "SharePoint Server" {
		t.Fatalf("named %s %q", k.Name(), k.DisplayName())
	}
}

func TestSharePointServerReads(t *testing.T) {
	ctx := context.Background()
	// A catalog built without the store discovers but can't sync.
	t.Run("an unwired kind syncs nothing", func(t *testing.T) {
		k := &sharepointServerKind{}
		if _, err := k.Start(ctx, spSource, nil); !errors.Is(err, errGatewayUnwired) {
			t.Fatal(err)
		}
		if _, err := k.SyncDocuments(ctx, spSource, Table{}, &rowSink{}, nil); !errors.Is(err, errGatewayUnwired) {
			t.Fatal(err)
		}
		if _, err := k.Changes(ctx, spSource, nil, json.RawMessage(`{"seq":0}`), nil); !errors.Is(err, errGatewayUnwired) {
			t.Fatal(err)
		}
		if _, err := k.Backlog(ctx, spSource, nil); !errors.Is(err, errGatewayUnwired) {
			t.Fatal(err)
		}
		if _, err := k.Audiences(ctx, spSource); !errors.Is(err, errGatewayUnwired) {
			t.Fatal(err)
		}
	})
	// An empty connection reads as empty, and starts at seq 0.
	t.Run("an empty connection", func(t *testing.T) {
		g := &gatewayFake{}
		k := sharepointWith(g)
		start, err := k.Start(ctx, spSource, nil)
		if err != nil || string(start.Cursor) != `{"seq":0}` {
			t.Fatalf("Start = %s, %v", start.Cursor, err)
		}
		rows, docs := &rowSink{}, &spDocs{held: map[string]string{}}
		if _, err := k.SyncDocuments(ctx, spSource, Table{Name: "documents"}, rows, docs); err != nil || len(rows.rows) != 0 || len(docs.puts) != 0 {
			t.Fatalf("full read = %v, %v", rows.rows, err)
		}
		if b, err := k.Backlog(ctx, spSource, start.Cursor); err != nil || b != BacklogNone {
			t.Fatalf("Backlog = %v, %v", b, err)
		}
	})
	// A full read pages through every live document to the end: a row
	// each, the pending ones' documents Put, a held version kept, one whose
	// text is gone and which the set no longer holds dropped, tombstones
	// left out.
	t.Run("a full read writes every live document, a page at a time", func(t *testing.T) {
		g := &gatewayFake{}
		for i := range 60 {
			g.push(fmt.Sprintf("d%02d", i), "1", "# doc", false)
		}
		g.push("published", "1", "", false)
		g.push("lost", "1", "", false)
		g.push("gone", "1", "# gone", true)
		k := sharepointWith(g)
		rows, docs := &rowSink{}, &spDocs{held: map[string]string{"d00": "1", "published": "1"}}
		if _, err := k.SyncDocuments(ctx, spSource, Table{Name: "documents"}, rows, docs); err != nil {
			t.Fatal(err)
		}
		if len(rows.rows) != 62 || len(docs.puts) != 59 || !slices.Equal(docs.drops, []string{"lost"}) {
			t.Fatalf("rows = %d, puts = %d, drops = %v", len(rows.rows), len(docs.puts), docs.drops)
		}
		if !slices.Equal(g.readSize, []int{25, 25, 13}) {
			t.Fatalf("pages = %v", g.readSize)
		}
		first := docs.puts[0]
		if first.ExternalID != "d01" || first.Title != "d01.docx" || first.URL != "https://sp.corp.example/d01" || string(first.Text) != "# doc" ||
			!first.At.Equal(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)) {
			t.Fatalf("first document = %+v", first)
		}
		row, _ := json.Marshal(rows.rows[0])
		if !strings.Contains(string(row), `"item":"scope:d00"`) || !strings.Contains(string(row), `"library":"Shared Documents"`) {
			t.Fatalf("row = %s", row)
		}
		// Sync is the same read with no stream on.
		rows = &rowSink{}
		if _, err := k.Sync(ctx, spSource, Table{Name: "documents"}, rows); err != nil || len(rows.rows) != 62 {
			t.Fatalf("Sync = %d rows, %v", len(rows.rows), err)
		}
	})
	// A change read takes the writes above its cursor up to the seq it
	// began at, in seq order: an upsert's row and document, a tombstone's
	// delete. The cursor moves to the last seq read.
	t.Run("a change read follows the writes past its cursor", func(t *testing.T) {
		g := &gatewayFake{}
		g.push("a", "1", "# a", false)
		g.push("b", "1", "# b", false)
		k := sharepointWith(g)
		cursor := json.RawMessage(`{"seq":2}`)
		g.push("a", "2", "# a, edited", false)
		g.push("b", "", "", true)
		g.push("c", "1", "# c", false)
		if b, err := k.Backlog(ctx, spSource, cursor); err != nil || b != BacklogSome {
			t.Fatalf("Backlog = %v, %v", b, err)
		}
		w := &spChanges{spDocs: &spDocs{held: map[string]string{"a": "1", "b": "1"}}}
		next, err := k.Changes(ctx, spSource, nil, cursor, w)
		if err != nil || string(next) != `{"seq":5}` {
			t.Fatalf("Changes = %s, %v", next, err)
		}
		if !slices.Equal(w.upserts, []string{"a", "c"}) || !slices.Equal(w.deletes, []string{"b"}) || len(w.puts) != 2 || string(w.puts[0].Text) != "# a, edited" {
			t.Fatalf("upserts %v, deletes %v, puts %+v", w.upserts, w.deletes, w.puts)
		}
		// Nothing new: the cursor stays.
		w = &spChanges{spDocs: &spDocs{held: map[string]string{}}}
		if again, err := k.Changes(ctx, spSource, nil, next, w); err != nil || string(again) != string(next) || len(w.upserts) != 0 {
			t.Fatalf("again = %s, %v, %v", again, err, w.upserts)
		}
		if b, err := k.Backlog(ctx, spSource, next); err != nil || b != BacklogNone {
			t.Fatalf("Backlog = %v, %v", b, err)
		}
	})
	// A cursor that is no seq asks for a full read.
	t.Run("a cursor it can't read expires", func(t *testing.T) {
		k := sharepointWith(&gatewayFake{})
		for _, cursor := range []string{`{}`, `{"seq":-1}`, `"x"`} {
			if _, err := k.Changes(ctx, spSource, nil, json.RawMessage(cursor), &spChanges{spDocs: &spDocs{}}); !errors.Is(err, ErrCursorExpired) {
				t.Errorf("%s: %v", cursor, err)
			}
			if _, err := k.Backlog(ctx, spSource, json.RawMessage(cursor)); err == nil {
				t.Errorf("Backlog of %s read", cursor)
			}
		}
	})
	// The store failing fails the read, to be tried again.
	t.Run("a store that fails fails the read", func(t *testing.T) {
		g := &gatewayFake{err: errors.New("down")}
		k := sharepointWith(g)
		if _, err := k.SyncDocuments(ctx, spSource, Table{}, &rowSink{}, &spDocs{held: map[string]string{}}); err == nil {
			t.Fatal("a failed read synced")
		}
		if _, err := k.Changes(ctx, spSource, nil, json.RawMessage(`{"seq":0}`), &spChanges{spDocs: &spDocs{}}); err == nil {
			t.Fatal("a failed read followed changes")
		}
	})
}

func TestSharePointServerAudiences(t *testing.T) {
	ctx := context.Background()
	g := &gatewayFake{}
	k := sharepointWith(g)
	var refusedErr *RefusedError
	if _, err := k.Audiences(ctx, spSource); !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "has not sent") {
		t.Fatalf("no snapshot = %v", err)
	}
	g.snap = &gateway.Snapshot{Generation: 3,
		People: []gateway.Person{{Email: "ada@corp.example"}, {Email: "guest@other.example", Guest: true}},
		Items: []gateway.Item{{ID: "scope:root", Everyone: true}, {ID: "scope:hr", Members: []string{"ada@corp.example", "bad"}},
			{ID: "scope:none"}}}
	g.snapAt = time.Now().Add(-25 * time.Hour)
	if _, err := k.Audiences(ctx, spSource); !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "last sent") {
		t.Fatalf("a stale snapshot = %v", err)
	}
	g.snapAt = time.Now().Add(-time.Hour)
	a, err := k.Audiences(ctx, spSource)
	if err != nil {
		t.Fatal(err)
	}
	ada, _ := ParseEmail("ada@corp.example")
	guest, _ := ParseEmail("guest@other.example")
	if len(a.People) != 2 || a.People[ada].Guest || !a.People[guest].Guest {
		t.Fatalf("people = %v", a.People)
	}
	if a.Items["scope:root"].Kind() != AudienceEveryone || !slices.Equal(a.Items["scope:hr"].Members(), []Email{ada}) ||
		len(a.Items["scope:none"].Members()) != 0 || len(a.Items) != 3 {
		t.Fatalf("items = %v", a.Items)
	}
	// A document's item is the one its gateway pushed it with.
	for _, tc := range []struct {
		ref  access.DocumentRef
		item string
		ok   bool
	}{
		{access.DocumentRef{Stream: "documents", ExternalID: "d1", Item: "scope:hr"}, "scope:hr", true},
		{access.DocumentRef{Stream: "documents", ExternalID: "d1"}, "", false},
		{access.DocumentRef{Stream: "pages", ExternalID: "d1", Item: "scope:hr"}, "scope:hr", false},
	} {
		if item, ok := k.ItemOfDocument(tc.ref); item != tc.item || ok != tc.ok {
			t.Errorf("ItemOfDocument(%+v) = %q, %v", tc.ref, item, ok)
		}
	}
	if (k.TableRows("documents") != access.RowRule{}) {
		t.Fatal("the documents table tells its rows' items")
	}
	if kind, ok := AudiencedKind("sharepoint_server"); !ok || kind.TableRows("documents") != (access.RowRule{}) {
		t.Fatal("not audienced")
	}
}
