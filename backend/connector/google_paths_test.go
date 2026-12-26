package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"testing"
)

// TestGoogleFolderPaths reads googleTree's folder paths: a full read's,
// with and without a folder scope, and a change read's, which looks up the
// folders it doesn't know and agrees with the full read.
func TestGoogleFolderPaths(t *testing.T) {
	ctx := context.Background()
	// routes serve googleTree, My Drive's own folder as 0Amy, and drv1 as Legal team.
	routes := func(t *testing.T) map[string]func(*http.Request) (int, string) {
		routes := googleTreeRoutes(t)
		maps.Copy(routes, map[string]func(*http.Request) (int, string){
			"/drive/v3/files/root":             func(*http.Request) (int, string) { return http.StatusOK, `{"id":"0Amy","name":"My Drive"}` },
			"/drive/v3/files/0Amy":             googleFolderRoute(t, `{"id":"0Amy","name":"My Drive","mimeType":"`+googleFolderType+`"}`),
			"/drive/v3/drives":                 googleDrivesRoute(t, map[string]string{"": `{"drives":[{"id":"drv1","name":"Legal team"}]}`}),
			"/drive/v3/changes/startPageToken": googleStartRoute(t, map[string]string{"": "500", "drv1": "600"}),
			"/drive/v3/files/docTop/export":    func(*http.Request) (int, string) { return http.StatusOK, "Plan." },
			"/drive/v3/files/docOther/export":  func(*http.Request) (int, string) { return http.StatusOK, "Diary." },
			"/drive/v3/files/pdfDeep":          func(*http.Request) (int, string) { return http.StatusOK, "%PDF-1.7" },
		})
		return routes
	}
	paths := func(t *testing.T, w *googleWorkspace, src Source) map[string]any {
		t.Helper()
		sink := &rowSink{}
		if _, err := googleAt(t, w).Sync(ctx, src, Table{Name: "files"}, sink); err != nil {
			t.Fatal(err)
		}
		got := map[string]any{}
		for _, row := range sink.rows {
			got[fmt.Sprint(row["file_id"])] = row["folder_path"]
		}
		return got
	}
	unscoped := map[string]any{
		"top": "My Drive", "sub": "My Drive/Top", "deep": "My Drive/Top/Sub", "pdfDeep": "My Drive/Top/Sub/Deep", "docTop": "My Drive/Top",
		"other": "My Drive", "docOther": "My Drive/Other", "lone": nil, "sheetLone": "Lone",
		"legal": "Legal team", "contracts": "Legal team/Legal", "sheetC": "Legal team/Legal/Contracts", "deckD": "Legal team",
	}

	t.Run("goes up to the drive in a read of all of Drive", func(t *testing.T) {
		w := &googleWorkspace{routes: routes(t)}
		if got := paths(t, w, googleSource()); fmt.Sprint(got) != fmt.Sprint(unscoped) {
			t.Fatalf("folder paths = %v", got)
		}
	})
	t.Run("goes up to the chosen folder under a folder scope", func(t *testing.T) {
		want := map[string]any{"top": nil, "sub": "Top", "deep": "Top/Sub", "pdfDeep": "Top/Sub/Deep", "docTop": "Top",
			"contracts": nil, "sheetC": "Contracts"}
		w := &googleWorkspace{routes: routes(t)}
		if got := paths(t, w, googleScoped("top", "contracts")); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("folder paths = %v", got)
		}
		// A shared drive chosen whole is named by its top folder.
		want = map[string]any{"legal": "Legal team", "contracts": "Legal team/Legal", "sheetC": "Legal team/Legal/Contracts", "deckD": "Legal team"}
		if got := paths(t, &googleWorkspace{routes: routes(t)}, googleScoped("drv1")); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("folder paths = %v", got)
		}
		if len(w.looked) != 0 {
			t.Fatalf("looked up %v", w.looked)
		}
	})

	cursor := json.RawMessage(googleCursorHead + `"files":{"user":"100","drives":{"drv1":"200"}},"events":null}`)
	change := func(id, mimeType, parent, name string) string {
		return `{"fileId":"` + id + `","file":{"id":"` + id + `","name":"` + name + `","mimeType":"` + mimeType + `","parents":["` + parent + `"]}}`
	}
	changes := func(t *testing.T, w *googleWorkspace, src Source, cursor json.RawMessage, user string) *googleChanges {
		t.Helper()
		w.routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{
			"": {"100": `{"changes":[` + user + `],"newStartPageToken":"101"}`}, "drv1": {"200": `{"newStartPageToken":"201"}`}})
		got := &googleChanges{}
		if _, err := googleAt(t, w).Changes(ctx, src, []Table{{Name: "files"}}, cursor, got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	t.Run("looks up a changed file's folders once each, as a full read names them", func(t *testing.T) {
		w := &googleWorkspace{routes: routes(t)}
		user := change("sheetNew", "application/vnd.google-apps.presentation", "deep", "Q4") + "," +
			change("sheetToo", "application/vnd.google-apps.presentation", "sub", "Q5")
		got := changes(t, w, googleSource(), cursor, user)
		if got.row("files", "sheetNew")["folder_path"] != unscoped["pdfDeep"] || got.row("files", "sheetToo")["folder_path"] != unscoped["deep"] ||
			len(got.resets) != 0 {
			t.Fatalf("rows = %v, resets = %v", got.rows, got.resets)
		}
		if asked := w.requested("/drive/v3/files/"); fmt.Sprint(asked) != "[/drive/v3/files/deep?fields=id%2Cname%2CmimeType%2Cparents&supportsAllDrives=true "+
			"/drive/v3/files/sub?fields=id%2Cname%2CmimeType%2Cparents&supportsAllDrives=true "+
			"/drive/v3/files/top?fields=id%2Cname%2CmimeType%2Cparents&supportsAllDrives=true "+
			"/drive/v3/files/0Amy?fields=id%2Cname%2CmimeType%2Cparents&supportsAllDrives=true]" {
			t.Fatalf("looked up %v", asked)
		}
	})
	t.Run("lists again what a renamed folder holds, for its new path", func(t *testing.T) {
		w := &googleWorkspace{routes: routes(t)}
		got := changes(t, w, googleSource(), cursor, change("sub", googleFolderType, "top", "Renamed"))
		if fmt.Sprint(got.log) != "[upsert files deep upsert files pdfDeep upsert files sub]" ||
			got.row("files", "deep")["folder_path"] != "My Drive/Top/Renamed" || got.row("files", "pdfDeep")["folder_path"] != "My Drive/Top/Renamed/Deep" ||
			got.row("files", "sub")["folder_path"] != "My Drive/Top" {
			t.Fatalf("log = %v, rows = %v", got.log, got.rows)
		}
		// Under a scope, up to the chosen folder.
		scoped := json.RawMessage(`{"version":1,"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["top"]},` +
			`"files":{"user":"100","drives":{"drv1":"200"},"kept":["deep","sub","top"]},"events":null}`)
		got = changes(t, &googleWorkspace{routes: routes(t)}, googleScoped("top"), scoped, change("sub", googleFolderType, "top", "Renamed"))
		if got.row("files", "pdfDeep")["folder_path"] != "Top/Renamed/Deep" || got.row("files", "sub")["folder_path"] != "Top" {
			t.Fatalf("rows = %v", got.rows)
		}
	})
	t.Run("reads files in full past the folders it may look up", func(t *testing.T) {
		saved := googleFolderLookups
		googleFolderLookups = 2
		t.Cleanup(func() { googleFolderLookups = saved })
		w := &googleWorkspace{routes: routes(t)}
		got := changes(t, w, googleSource(), cursor, change("sheetNew", "application/vnd.google-apps.presentation", "deep", "Q4"))
		if got.resets["files"] != "more than 2 folders would be looked up for the files' folder paths" || len(got.log) != 0 {
			t.Fatalf("log = %v, resets = %v", got.log, got.resets)
		}
	})
}
