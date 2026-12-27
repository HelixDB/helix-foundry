package syncer

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/gateway"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// gatewayPushes is what a SharePoint Server connection's gateway pushed, as
// the store keeps it: each external id's latest write, and the last complete
// snapshot. publish drops the text of every row at or below a seq, as the
// sync worker's sweep does once a sync has stored its cursor.
type gatewayPushes struct {
	rows   []gateway.Row
	snap   *gateway.Snapshot
	snapAt time.Time
}

func (g *gatewayPushes) GatewaySeq(context.Context, string) (int64, error) {
	var seq int64
	for _, r := range g.rows {
		seq = max(seq, r.Seq)
	}
	return seq, nil
}

func (g *gatewayPushes) GatewayRows(_ context.Context, _ string, after int64, limit int) ([]gateway.Row, error) {
	var out []gateway.Row
	for _, r := range g.rows {
		if r.Seq > after {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b gateway.Row) int { return int(a.Seq - b.Seq) })
	return out[:min(limit, len(out))], nil
}

func (g *gatewayPushes) GatewaySnapshot(context.Context, string) (gateway.Snapshot, time.Time, bool, error) {
	if g.snap == nil {
		return gateway.Snapshot{}, time.Time{}, false, nil
	}
	return *g.snap, g.snapAt, true, nil
}

func (g *gatewayPushes) GatewaySnapshotAt(context.Context, string) (time.Time, bool, error) {
	return g.snapAt, g.snap != nil, nil
}

func (g *gatewayPushes) push(id, version, text string) {
	seq, _ := g.GatewaySeq(context.Background(), "")
	g.rows = slices.DeleteFunc(g.rows, func(r gateway.Row) bool { return r.ExternalID == id })
	g.rows = append(g.rows, gateway.Row{Seq: seq + 1, ExternalID: id, Stored: &gateway.Stored{
		Meta: gateway.Meta{Version: version, Library: "Shared Documents", Title: id + ".docx", URL: "https://sp.corp.example/" + id,
			Item: "scope:" + id, ModifiedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)},
		Pending: []byte(text)}})
}

func (g *gatewayPushes) tombstone(id string) {
	seq, _ := g.GatewaySeq(context.Background(), "")
	g.rows = slices.DeleteFunc(g.rows, func(r gateway.Row) bool { return r.ExternalID == id })
	g.rows = append(g.rows, gateway.Row{Seq: seq + 1, ExternalID: id})
}

func (g *gatewayPushes) publish(through int64) {
	for i, r := range g.rows {
		if r.Stored != nil && r.Seq <= through {
			stored := *r.Stored
			stored.Pending = nil
			g.rows[i].Stored = &stored
		}
	}
}

// TestSharePointServerSyncDocuments runs a SharePoint Server connection
// through the syncer: pushes become its set's documents at the first sync,
// a later push replaces one and a tombstone removes one in a change read,
// published text is never needed again, and the snapshot becomes the
// connection's audiences.
func TestSharePointServerSyncDocuments(t *testing.T) {
	g := &gatewayPushes{}
	g.push("q3", "1", "# Q3 plan")
	g.push("hr", "1", "# HR handbook")
	g.snap = &gateway.Snapshot{Generation: 1, People: []gateway.Person{{Email: "ada@corp.example"}},
		Items: []gateway.Item{{ID: "scope:q3", Everyone: true}, {ID: "scope:hr", Members: []string{"ada@corp.example"}}}}
	g.snapAt = time.Now()
	f := newFixture(t, "http://unused", "sharepoint_server", `{"description":"Finance"}`, plan{code: "free"})
	f.store.connectors["conn-1"].Pushed = true
	f.syncer.Catalog = f.syncer.Catalog.WithGatewayPushes(g)

	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || res.Pushed == nil || res.Pushed.Backlog != connector.BacklogNone {
		t.Fatalf("mode = %s, pushed = %+v", res.Mode, res.Pushed)
	}
	if docs := f.held(t, "documents"); docs["q3"] != "# Q3 plan" || docs["hr"] != "# HR handbook" || len(docs) != 2 {
		t.Fatalf("documents = %q", docs)
	}
	if set := f.store.setOf("documents"); set.Name != "Documents" || set.Description != "Finance" || set.Owner.ConnectorID != "conn-1" {
		t.Fatalf("set = %+v", set)
	}
	q3 := f.store.docs[f.liveID("documents", "q3")]
	if q3.Name != "q3.docx" || q3.Source.URL == nil || *q3.Source.URL != "https://sp.corp.example/q3" || q3.Source.Version != "1" {
		t.Fatalf("q3 = %+v, source %+v", q3, q3.Source)
	}
	if items, people := audiencesText(f.store.audiences["conn-1"]); items != "scope:hr=ada@corp.example scope:q3=everyone" || people != "ada@corp.example" {
		t.Fatalf("audiences = %s; people = %s", items, people)
	}
	g.publish(2)

	// A snapshot that narrows an item, arriving within the hour of the last
	// read, is read at the next sync; one older than that read is not read
	// again.
	g.snap = &gateway.Snapshot{Generation: 2, People: []gateway.Person{{Email: "ada@corp.example"}},
		Items: []gateway.Item{{ID: "scope:q3", Members: []string{"ada@corp.example"}}, {ID: "scope:hr", Members: []string{"ada@corp.example"}}}}
	g.snapAt = time.Now()
	f.run(t, "sync-1b")
	if items, _ := audiencesText(f.store.audiences["conn-1"]); items != "scope:hr=ada@corp.example scope:q3=ada@corp.example" {
		t.Fatalf("a newer snapshot within the hour: audiences = %s", items)
	}
	read := f.store.audiencesAt["conn-1"]
	f.run(t, "sync-1c")
	if !f.store.audiencesAt["conn-1"].Equal(read) {
		t.Fatalf("a snapshot already read was read again at %s", f.store.audiencesAt["conn-1"])
	}

	// A new version, a tombstone and a new document, in a change read.
	g.push("q3", "2", "# Q3 plan, revised")
	g.tombstone("hr")
	g.push("budget", "1", "# Budget")
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if docs := f.held(t, "documents"); docs["q3"] != "# Q3 plan, revised" || docs["budget"] != "# Budget" || docs["hr"] != "" || len(docs) != 2 {
		t.Fatalf("documents = %q", docs)
	}
	g.publish(5)

	// A full read with every text published keeps every document as held.
	full := newSync("sync-3")
	full.Mode = model.ConnectorSyncFull
	if _, err := f.syncer.Run(context.Background(), full); err != nil {
		t.Fatal(err)
	}
	if docs := f.held(t, "documents"); docs["q3"] != "# Q3 plan, revised" || docs["budget"] != "# Budget" || len(docs) != 2 {
		t.Fatalf("documents after a full read = %q", docs)
	}
}
