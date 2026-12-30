package syncer

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// googleTestTree is a My Drive a test edits between syncs: folders and
// PDFs, by id, and the edit that last changed each, which Drive's change
// feed shows after a token (the count of edits it was taken after).
type googleTestTree struct {
	files  map[string]googleTestNode
	edits  int
	edited map[string]int
}

// googleTestNode is a folder, or, with a modified day, a PDF.
type googleTestNode struct{ name, parent, modified string }

func (w *googleTestTree) edit(id string, n googleTestNode) {
	w.edits++
	w.files[id], w.edited[id] = n, w.edits
}

func (w *googleTestTree) file(id string) string {
	n := w.files[id]
	if n.modified == "" {
		return fmt.Sprintf(`{"id":%q,"name":%q,"mimeType":"application/vnd.google-apps.folder","parents":[%q],"modifiedTime":"2026-10-01T00:00:00Z","version":"1"}`,
			id, n.name, n.parent)
	}
	return fmt.Sprintf(`{"id":%q,"name":%q,"mimeType":"application/pdf","parents":[%q],"size":"9","modifiedTime":"%sT10:00:00Z","version":"1"}`,
		id, n.name, n.parent, n.modified)
}

func (w *googleTestTree) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		q, answer := r.URL.Query(), ""
		id, one := strings.CutPrefix(r.URL.Path, "/drive/v3/files/")
		_, found := w.files[id]
		switch path := r.URL.Path; {
		case path == "/token":
			answer = `{"access_token":"token","token_type":"Bearer","expires_in":3600}`
		case path == "/admin/directory/v1/users":
			answer = `{"users":[]}`
		case path == "/calendar/v3/users/me/calendarList":
			answer = `{"items":[]}`
		case path == "/drive/v3/drives":
			answer = `{"drives":[]}`
		case path == "/drive/v3/changes/startPageToken":
			answer = fmt.Sprintf(`{"startPageToken":"%d"}`, w.edits)
		case path == "/drive/v3/changes":
			token, _ := strconv.Atoi(q.Get("pageToken"))
			var changes []string
			for _, id := range slices.Sorted(maps.Keys(w.edited)) {
				if w.edited[id] > token {
					changes = append(changes, fmt.Sprintf(`{"changeType":"file","fileId":%q,"file":%s}`, id, w.file(id)))
				}
			}
			answer = fmt.Sprintf(`{"changes":[%s],"newStartPageToken":"%d"}`, strings.Join(changes, ","), w.edits)
		case path == "/drive/v3/files":
			var files []string
			for _, id := range slices.Sorted(maps.Keys(w.files)) {
				if n := w.files[id]; strings.Contains(q.Get("q"), "'"+n.parent+"' in parents") &&
					(n.modified == "" || !strings.HasPrefix(q.Get("q"), "mimeType=")) {
					files = append(files, w.file(id))
				}
			}
			answer = `{"files":[` + strings.Join(files, ",") + `]}`
		case one && q.Get("alt") == "media" && found:
			answer = "%PDF-1.7 " + id
		case one && found:
			answer = w.file(id)
		case one:
			rw.WriteHeader(http.StatusNotFound)
			answer = `{"error":{"code":404,"message":"File not found","errors":[{"reason":"notFound"}]}}`
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = rw.Write([]byte(answer))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// TestGoogleSyncPDFSets runs a connection of two Drive folders whose first
// holds more PDFs than a set keeps: with one set it pushes the other's out,
// and with a set per folder each keeps its own newest. The choice turned on
// or off, a PDF or a folder moved, a folder renamed or no longer named, each
// leaves every PDF in one set.
func TestGoogleSyncPDFSets(t *testing.T) {
	tree := &googleTestTree{files: map[string]googleTestNode{
		"inbox": {name: "Inbox", parent: "root"}, "booked": {name: "Booked", parent: "root"}, "old": {name: "Old", parent: "inbox"},
		"i1": {"i1.pdf", "inbox", "2026-10-20"}, "i2": {"i2.pdf", "inbox", "2026-10-21"}, "i3": {"i3.pdf", "old", "2026-10-22"},
		"b1": {"b1.pdf", "booked", "2026-10-01"}, "b2": {"b2.pdf", "booked", "2026-10-02"},
	}, edited: map[string]int{}}
	const one = `{"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["inbox","booked"]}}`
	const each = `{"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["inbox","booked"],"pdf_set_per_folder":true}}`
	f := googleFixtureAt(t, "pro", one, tree.serve(t))
	f.syncer.MaxPerStream = 3
	// sets are the connector's sets holding PDFs, or that held some: each
	// one's name, its live PDFs, and how many its cap left out.
	sets := func() string {
		t.Helper()
		var out []string
		for _, set := range f.store.sets {
			if !strings.HasPrefix(set.Owner.Stream, "pdfs") {
				continue
			}
			held := slices.Sorted(maps.Keys(f.held(t, set.Owner.Stream)))
			out = append(out, fmt.Sprintf("%s: %s", set.Name, strings.Join(append(held, fmt.Sprintf("over %d", set.Owner.OverCap)), " ")))
		}
		slices.Sort(out)
		return strings.Join(out, "; ")
	}
	run := 0
	sync := func(mode model.ConnectorSyncMode, want string) {
		t.Helper()
		run++
		if res := f.run(t, fmt.Sprintf("sync-%d", run)); res.Mode != mode {
			t.Fatalf("sync %d read %s, want %s", run, res.Mode, mode)
		}
		if got := sets(); got != want {
			t.Fatalf("sync %d left %q, want %q", run, got, want)
		}
	}
	configure := func(settings string) { f.store.connectors["conn-1"].Config = []byte(settings) }

	sync(model.ConnectorSyncFull, "PDFs: i1 i2 i3 over 2")
	// Turned on, the one set empties, and stays for the versions that read it.
	configure(each)
	sync(model.ConnectorSyncFull, "PDFs in Booked: b1 b2 over 0; PDFs in Inbox: i1 i2 i3 over 0; PDFs: over 0")
	sync(model.ConnectorSyncChanges, "PDFs in Booked: b1 b2 over 0; PDFs in Inbox: i1 i2 i3 over 0; PDFs: over 0")

	// A PDF moved to the other folder joins its set as a new document, and a
	// moved folder's PDFs go with it. The next full read trims a set past its cap.
	tree.edit("i1", googleTestNode{"i1.pdf", "booked", "2026-10-20"})
	sync(model.ConnectorSyncChanges, "PDFs in Booked: b1 b2 i1 over 0; PDFs in Inbox: i2 i3 over 0; PDFs: over 0")
	tree.edit("old", googleTestNode{name: "Old", parent: "booked"})
	sync(model.ConnectorSyncChanges, "PDFs in Booked: b1 b2 i1 i3 over 0; PDFs in Inbox: i2 over 0; PDFs: over 0")

	// A renamed folder keeps its set and documents, under its new name.
	kept := f.liveID(f.setNamed(t, "PDFs in Inbox").Owner.Stream, "i2")
	tree.edit("inbox", googleTestNode{name: "Post", parent: "root"})
	sync(model.ConnectorSyncChanges, "PDFs in Booked: b1 b2 i1 i3 over 0; PDFs in Post: i2 over 0; PDFs: over 0")
	if now := f.liveID(f.setNamed(t, "PDFs in Post").Owner.Stream, "i2"); now != kept {
		t.Fatalf("i2 = %s after its folder was renamed, was %s", now, kept)
	}

	// A folder no longer named: its set empties, and the others stay.
	configure(strings.Replace(each, `"inbox",`, "", 1))
	sync(model.ConnectorSyncFull, "PDFs in Booked: b2 i1 i3 over 1; PDFs in Post: over 0; PDFs: over 0")
	// Named again, and turned off again: one set, as at first.
	configure(each)
	sync(model.ConnectorSyncFull, "PDFs in Booked: b2 i1 i3 over 1; PDFs in Post: i2 over 0; PDFs: over 0")
	configure(one)
	sync(model.ConnectorSyncFull, "PDFs in Booked: over 0; PDFs in Post: over 0; PDFs: i1 i2 i3 over 2")
}

// TestGoogleSyncMovedPDFIsNoLongerMissed: a PDF no sync could read is moved
// to another chosen folder and read there, so its old folder's set stops
// saying it couldn't be, and goes on saying it of the PDF still there.
func TestGoogleSyncMovedPDFIsNoLongerMissed(t *testing.T) {
	tree := &googleTestTree{files: map[string]googleTestNode{
		"inbox": {name: "Inbox", parent: "root"}, "booked": {name: "Booked", parent: "root"}, "i1": {"i1.pdf", "inbox", "2026-10-20"},
	}, edited: map[string]int{}}
	f := googleFixtureAt(t, "pro", `{"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["inbox","booked"],"pdf_set_per_folder":true}}`, tree.serve(t))
	f.run(t, "sync-1")
	inbox, booked := f.setNamed(t, "PDFs in Inbox").Owner.Stream, f.setNamed(t, "PDFs in Booked").Owner.Stream
	conn := f.store.connectors["conn-1"]
	conn.ChangeCursor = connector.KeepMissedDocuments(conn.ChangeCursor, connector.MissedDocuments{inbox: {"i2": connector.MissUnanswered, "i3": connector.MissUnanswered}})
	tree.edit("i2", googleTestNode{"i2.pdf", "booked", "2026-10-21"})
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if held := f.held(t, booked); len(held) != 1 || !maps.Equal(f.missed(inbox), map[string]connector.MissReason{"i3": connector.MissUnanswered}) || len(f.missed(booked)) != 0 {
		t.Fatalf("booked holds %v; missed of inbox %v, of booked %v", held, f.missed(inbox), f.missed(booked))
	}
}

// setNamed is the connector's set called name.
func (f fixture) setNamed(t *testing.T, name string) *model.FoundryDocumentSet {
	t.Helper()
	for _, set := range f.store.sets {
		if set.Name == name {
			return set
		}
	}
	t.Fatalf("no set is named %q", name)
	return nil
}
