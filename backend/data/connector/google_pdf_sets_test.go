package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// googlePerFolder is googleSource reading only folders, with a PDF set for each.
func googlePerFolder(folders ...string) Source {
	src := googleScoped(folders...)
	src.Settings = json.RawMessage(strings.Replace(string(src.Settings), `]}}`, `],"pdf_set_per_folder":true}}`, 1))
	return src
}

// googlePDFStreamsOf are the PDF streams of src, a folder each, in the
// folders' order.
func googlePDFStreamsOf(src Source) []Stream {
	return slices.DeleteFunc((&googleKind{}).Streams(src), func(s Stream) bool { return s.Format != PDF })
}

// googleNamed says out's stream names as the folders whose PDFs they hold.
func googleNamed(src Source, folders []string, out []string) string {
	said := fmt.Sprint(out)
	for i, stream := range googlePDFStreamsOf(src) {
		said = strings.ReplaceAll(said, stream.Name, "pdfs:"+folders[i])
	}
	return said
}

func TestGooglePDFSets(t *testing.T) {
	ctx := context.Background()
	key, _ := googleTestKey()
	kind := kindOf(t, catalogFor("http://unused"), "google")
	prepare := func(folders string) (string, error) {
		settings, err := kind.Prepare(Source{Secret: key, Settings: json.RawMessage(`{"subject":"ada@acme.com","drive_folders":` + folders + `}`)})
		return string(settings), err
	}
	ids := func(n int) string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("f%d", i)
		}
		raw, _ := json.Marshal(out)
		return string(raw)
	}

	t.Run("stores the choice only when it is on", func(t *testing.T) {
		got, err := prepare(`{"folder_ids":["f1","f2"],"pdf_set_per_folder":true}`)
		if want := `{"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["f1","f2"],"pdf_set_per_folder":true}}`; err != nil || got != want {
			t.Fatalf("Prepare = (%s, %v), want %s", got, err, want)
		}
		got, err = prepare(`{"folder_ids":["f1"],"pdf_set_per_folder":false}`)
		if want := `{"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["f1"]}}`; err != nil || got != want {
			t.Fatalf("Prepare = (%s, %v), want %s", got, err, want)
		}
	})
	t.Run("takes at most 16 folders, whose sets one ontology can read", func(t *testing.T) {
		if _, err := prepare(`{"folder_ids":` + ids(16) + `,"pdf_set_per_folder":true}`); err != nil {
			t.Fatal(err)
		}
		var invalidErr *InvalidError
		if _, err := prepare(`{"folder_ids":` + ids(17) + `,"pdf_set_per_folder":true}`); !errors.As(err, &invalidErr) ||
			invalidErr.Message != "a PDF set for each folder takes at most 16 Drive folders; name fewer, or keep every folder's PDFs in one set" {
			t.Fatalf("Prepare(17 folders) error = %v", err)
		}
		// One set for them all takes as many as before.
		if _, err := prepare(`{"folder_ids":` + ids(50) + `}`); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("gives each folder a stream of its own, beside the others", func(t *testing.T) {
		streams := kind.(DocumentKind).Streams(googlePerFolder("f1", "f2"))
		var names []string
		for _, s := range streams {
			names = append(names, s.Name)
			if s.Problem() != "" || s.Table != "files" || s.Keep != (Keep{}) {
				t.Errorf("stream %+v: %s", s, s.Problem())
			}
		}
		if len(names) != 6 || names[0] != "docs" || names[1] != "transcripts" || names[4] != "office" || names[5] != "text" || slices.Contains(names, "pdfs") || names[2] == names[3] {
			t.Fatalf("streams = %v", names)
		}
		// A folder keeps its stream, and so its set, whatever others are named.
		if again := googlePDFStreamsOf(googlePerFolder("f3", "f2", "f1")); again[2].Name != names[2] || again[1].Name != names[3] {
			t.Fatalf("streams = %+v, were %v", again, names)
		}
		// Off, or without folders, the PDFs are in the one set they were in.
		for _, src := range []Source{googleScoped("f1", "f2"), googleSource()} {
			if pdfs := googlePDFStreamsOf(src); len(pdfs) != 1 || pdfs[0].Name != "pdfs" || pdfs[0].Title != "PDFs" {
				t.Fatalf("PDF streams of %s = %+v", src.Settings, pdfs)
			}
		}
	})
	t.Run("names each set by its folder", func(t *testing.T) {
		src := googlePerFolder("1AbCdEfGh", "1AbCdEfXy", "1Zz", "f4", "f5", "f6")
		long := strings.Repeat("ü", 200)
		names, _ := json.Marshal(map[string]string{"1AbCdEfGh": "2026", "1AbCdEfXy": " 2026 ", "1Zz": "Inbox\t/\nnew", "f4": long, "f5": " \u0000 "})
		src.Settings = json.RawMessage(strings.Replace(string(src.Settings), `}}`, `},"folder_names":`+string(names)+`}`, 1))
		var titles []string
		for _, s := range googlePDFStreamsOf(src) {
			titles = append(titles, s.Title)
			if s.Problem() != "" {
				t.Errorf("%s: %s", s.Title, s.Problem())
			}
		}
		// Two folders of one name are told apart by the end of their ids, and
		// one whose name isn't known, or is blank, goes by it.
		want := []string{"PDFs in 2026 (…CdEfGh)", "PDFs in 2026 (…CdEfXy)", "PDFs in Inbox / new", "PDFs in " + strings.Repeat("ü", 80), "PDFs in folder …f5", "PDFs in folder …f6"}
		if !slices.Equal(titles, want) {
			t.Fatalf("titles = %q, want %q", titles, want)
		}
		if d := googlePDFStreamsOf(src)[2].Description; !strings.Contains(d, "Inbox / new") || !strings.Contains(d, "1Zz") || !strings.Contains(d, "as the file itself") {
			t.Fatalf("description = %q", d)
		}
	})

	// names are the folder names Discover found, in the settings it returns.
	names := func(t *testing.T, d Discovery) string {
		t.Helper()
		if d.Settings == nil {
			return "none"
		}
		var s struct {
			DriveFolders json.RawMessage   `json:"drive_folders"`
			FolderNames  map[string]string `json:"folder_names"`
		}
		if err := json.Unmarshal(d.Settings, &s); err != nil || !strings.Contains(string(s.DriveFolders), `"pdf_set_per_folder":true`) {
			t.Fatalf("settings = %s, %v", d.Settings, err)
		}
		return fmt.Sprint(s.FolderNames)
	}
	t.Run("reads the folders' names at a test and at every sync", func(t *testing.T) {
		routes := func() map[string]func(*http.Request) (int, string) {
			routes := googleProbed(t)
			routes["/drive/v3/files/top"] = googleFolderRoute(t, `,"name":"Inbox"`)
			// A shared drive's top folder is always named Drive; the drive has the name.
			routes["/drive/v3/files/drv1"] = googleFolderRoute(t, `,"name":"Drive","driveId":"drv1"`)
			routes["/drive/v3/drives/drv1"] = func(*http.Request) (int, string) { return http.StatusOK, `{"name":"Accounting"}` }
			return routes
		}
		src := googlePerFolder("top", "drv1")
		for _, src.ForSync = range []bool{false, true} {
			d, err := googleAt(t, &googleWorkspace{routes: routes()}).Discover(ctx, src)
			if err != nil || names(t, d) != "map[drv1:Accounting top:Inbox]" {
				t.Fatalf("Discover = (%s, %v)", d.Settings, err)
			}
			if prepared, err := kind.Prepare(Source{Secret: key, Settings: d.Settings}); err != nil || string(prepared) != string(d.Settings) {
				t.Fatalf("Prepare = (%s, %v), want %s", prepared, err, d.Settings)
			}
		}
		// A drive whose name Drive refuses keeps its top folder's.
		refused := routes()
		refused["/drive/v3/drives/drv1"] = googleFailure(http.StatusNotFound, "Shared drive not found: drv1", "notFound")
		if d, err := googleAt(t, &googleWorkspace{routes: refused}).Discover(ctx, src); err != nil || names(t, d) != "map[drv1:Drive top:Inbox]" {
			t.Fatalf("Discover = (%s, %v)", d.Settings, err)
		}
		refused["/drive/v3/drives/drv1"] = googleFailure(http.StatusBadRequest, "Invalid Value", "invalid")
		if _, err := googleAt(t, &googleWorkspace{routes: refused}).Discover(ctx, src); err == nil {
			t.Fatal("Discover took a drive Drive failed to name")
		}
		refused["/drive/v3/drives/drv1"] = func(*http.Request) (int, string) { return http.StatusOK, `not json` }
		if _, err := googleAt(t, &googleWorkspace{routes: refused}).Discover(ctx, src); err == nil {
			t.Fatal("Discover took a drive answered with no JSON")
		}
	})
	t.Run("keeps the stored name of a folder a sync can't read, which a test refuses", func(t *testing.T) {
		routes := googleProbed(t)
		routes["/drive/v3/files/top"] = googleFolderRoute(t, `,"name":"Inbox"`)
		routes["/drive/v3/files/gone"] = googleFailure(http.StatusNotFound, "File not found: gone.", "notFound")
		src := googlePerFolder("top", "gone")
		src.Settings = json.RawMessage(strings.Replace(string(src.Settings), `}}`, `},"folder_names":{"gone":"Booked","left":"Old","top":"In"}}`, 1))
		if _, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, src); !strings.Contains(refusalOf(err), "cannot read Drive folder gone") {
			t.Fatalf("Discover error = %v", err)
		}
		src.ForSync = true
		// A folder no longer named is forgotten.
		if d, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, src); err != nil || names(t, d) != "map[gone:Booked top:Inbox]" {
			t.Fatalf("Discover = (%s, %v)", d.Settings, err)
		}
	})
	t.Run("goes by the id Drive gives a folder named by its alias root", func(t *testing.T) {
		routes := googleProbed(t)
		routes["/drive/v3/files/root"] = googleFolderRoute(t, googleTreeRoot)
		routes["/drive/v3/files/0Amy"] = googleFolderRoute(t, googleTreeRoot)
		routes["/drive/v3/files/top"] = googleFolderRoute(t, `,"name":"Inbox"`)
		// Named by both, it is one folder.
		src := googlePerFolder("top", "root", "0Amy")
		for _, src.ForSync = range []bool{false, true} {
			d, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, src)
			if err != nil || names(t, d) != "map[0Amy:My Drive top:Inbox]" || !strings.Contains(string(d.Settings), `"folder_ids":["top","0Amy"]`) {
				t.Fatalf("Discover = (%s, %v)", d.Settings, err)
			}
		}
	})
	t.Run("asks for no names with one set", func(t *testing.T) {
		routes := googleProbed(t)
		routes["/drive/v3/files/top"] = googleFolderRoute(t, `,"name":"Inbox"`)
		if d, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, googleScoped("top")); err != nil || d.Settings != nil {
			t.Fatalf("Discover = (%s, %v)", d.Settings, err)
		}
	})
}

// googleTreeRoot is googleTree's My Drive itself, which Drive also calls root.
const googleTreeRoot = `{"id":"0Amy","name":"My Drive","mimeType":"` + googleFolderType + `"}`

// googlePDFTree is googleTree's My Drive with a PDF in each folder: Top
// holds Sub, which holds Deep, and Other is beside Top. One PDF, from when
// Drive let a file be in two folders, is in one the user doesn't read and
// in Other.
func googlePDFTree() []string {
	pdf := func(id, parents string) string {
		return `{"id":"` + id + `","name":"` + id + `.pdf","mimeType":"application/pdf","parents":[` + parents + `],"modifiedTime":"2026-10-21T10:00:00Z","size":"9","version":"2"}`
	}
	return append(slices.DeleteFunc(slices.Clone(googleTree["user"]), func(f string) bool { return strings.Contains(f, `"application/pdf"`) }),
		pdf("pTop", `"top"`), pdf("pSub", `"sub"`), pdf("pDeep", `"deep"`), pdf("pOther", `"other"`), pdf("pBoth", `"elsewhere","other"`))
}

func googlePDFTreeRoutes(t *testing.T) map[string]func(*http.Request) (int, string) {
	routes := googleTreeRoutes(t)
	routes["/drive/v3/files"] = googleTreeRoute(t, map[string][]string{"user": googlePDFTree(), "drv1": googleTree["drv1"]})
	for _, id := range []string{"pTop", "pSub", "pDeep", "pOther", "pBoth"} {
		routes["/drive/v3/files/"+id] = func(*http.Request) (int, string) { return http.StatusOK, "%PDF-1.7 " + id }
	}
	for _, id := range []string{"docTop", "docOther", "pTop"} {
		routes["/drive/v3/files/"+id+"/export"] = func(*http.Request) (int, string) { return http.StatusOK, "Plan." }
	}
	return routes
}

// Each PDF is in the set of the nearest chosen folder that holds it.
func TestGooglePDFSetsFullRead(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		folders []string
		want    string
	}{
		"nested":              {[]string{"top", "deep", "other"}, "[docs docOther docs docTop pdfs:deep pDeep pdfs:other pBoth pdfs:other pOther pdfs:top pSub pdfs:top pTop]"},
		"nested, inner first": {[]string{"deep", "sub", "top"}, "[docs docTop pdfs:deep pDeep pdfs:sub pSub pdfs:top pTop]"},
		"one":                 {[]string{"sub"}, "[pdfs:sub pDeep pdfs:sub pSub]"},
	} {
		t.Run(name, func(t *testing.T) {
			src := googlePerFolder(tc.folders...)
			docs := &granolaDocs{want: map[string]bool{"docs": true}}
			for _, s := range googlePDFStreamsOf(src) {
				docs.want[s.Name] = true
			}
			w := &googleWorkspace{routes: googlePDFTreeRoutes(t)}
			if _, err := googleAt(t, w).SyncPass(ctx, src, []Table{{Name: "files"}}, map[string]RowWriter{"files": &rowSink{}}, docs); err != nil {
				t.Fatal(err)
			}
			if got := googleNamed(src, tc.folders, docs.putNames()); !samePairs(got, tc.want) {
				t.Fatalf("puts = %s, want %s", got, tc.want)
			}
		})
	}
}

// My Drive's own folder, named by Drive's alias root, keeps the PDFs in it
// through a full read and the change reads after it, with a set for each
// folder or one for them all.
func TestGooglePDFSetsOfMyDrive(t *testing.T) {
	ctx := context.Background()
	files := []Table{{Name: "files"}}
	for name, tc := range map[string]struct {
		src  Source
		puts string // the one set said as the first folder's
	}{
		"a set for each folder": {googlePerFolder("root", "sub"), "[docs docOther docs docTop pdfs:root pBoth pdfs:root pOther pdfs:root pTop pdfs:sub pDeep pdfs:sub pSub]"},
		"one set":               {googleScoped("root", "sub"), "[docs docOther docs docTop pdfs:root pBoth pdfs:root pOther pdfs:root pTop pdfs:root pDeep pdfs:root pSub]"},
	} {
		t.Run(name, func(t *testing.T) {
			routes := googlePDFTreeRoutes(t)
			maps.Copy(routes, googleProbed(t))
			tree, about := googleTreeRoute(t, map[string][]string{"user": googlePDFTree()}), routes["/drive/v3/files"]
			routes["/drive/v3/files"] = func(r *http.Request) (int, string) {
				if r.URL.Query().Get("q") == "" {
					return about(r)
				}
				return tree(r)
			}
			routes["/drive/v3/files/root"] = googleFolderRoute(t, googleTreeRoot)
			routes["/drive/v3/files/0Amy"] = googleFolderRoute(t, googleTreeRoot)
			routes["/drive/v3/files/pNew"] = func(*http.Request) (int, string) { return http.StatusOK, "%PDF-1.7 new" }
			routes["/drive/v3/drives"] = googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`})
			routes["/drive/v3/changes/startPageToken"] = googleStartRoute(t, map[string]string{"": "100"})
			routes["/drive/v3/changes"] = googleFeedRoute(t, map[string]map[string]string{"": {"100": `{"changes":[{"fileId":"pNew","file":` +
				googleChangeFile("pNew", "application/pdf", "2026-10-29T08:00:00Z", "5", `,"parents":["0Amy"],"size":"9"`) + `}],"newStartPageToken":"101"}`}})
			k, src := googleAt(t, &googleWorkspace{routes: routes}), tc.src
			src.ForSync = true
			d, err := k.Discover(ctx, src)
			if err != nil {
				t.Fatal(err)
			}
			// As a sync goes on from what Discover settled.
			if d.Settings != nil {
				src.Settings = d.Settings
			}
			start, err := k.Start(ctx, src, files)
			if err != nil {
				t.Fatal(err)
			}
			docs := &granolaDocs{want: map[string]bool{"docs": true}}
			for _, s := range googlePDFStreamsOf(src) {
				docs.want[s.Name] = true
			}
			if _, err := k.SyncPass(ctx, src, files, map[string]RowWriter{"files": &rowSink{}}, docs); err != nil {
				t.Fatal(err)
			}
			if got := googleNamed(src, []string{"root", "sub"}, docs.putNames()); !samePairs(got, tc.puts) {
				t.Fatalf("puts = %s, want %s", got, tc.puts)
			}
			changes := &googleChanges{}
			if _, err := k.Changes(ctx, src, files, start.Cursor, changes); err != nil {
				t.Fatal(err)
			}
			if got := googleNamed(src, []string{"root", "sub"}, changes.offers); !strings.Contains(got, "pdfs:root pNew ") || len(changes.resets) != 0 {
				t.Fatalf("offers = %s, resets = %v", got, changes.resets)
			}
		})
	}
}

// A PDF in none of the folders the read listed, as one whose folder is
// moved as it goes, is in no set, and the log says so once.
func TestGooglePDFSetsUnplaced(t *testing.T) {
	routes := googlePDFTreeRoutes(t)
	tree := routes["/drive/v3/files"]
	routes["/drive/v3/files"] = func(r *http.Request) (int, string) {
		status, body := tree(r)
		return status, strings.NewReplacer(`"parents":["sub"],"modified`, `"parents":["moved"],"modified`,
			`"parents":["deep"],"modified`, `"parents":["moved"],"modified`).Replace(body)
	}
	var logs bytes.Buffer
	src := googlePerFolder("top")
	docs := &granolaDocs{want: map[string]bool{googlePDFStreamsOf(src)[0].Name: true}}
	sink := &rowSink{}
	if _, err := googleAt(t, &googleWorkspace{routes: routes}).SyncPass(log.Into(context.Background(), log.NewWith(&logs, "json", "info")),
		src, []Table{{Name: "files"}}, map[string]RowWriter{"files": sink}, docs); err != nil {
		t.Fatal(err)
	}
	if got := googleNamed(src, []string{"top"}, docs.putNames()); !samePairs(got, "[pdfs:top pTop]") {
		t.Fatalf("puts = %s", got)
	}
	// Their rows stay.
	if n := len(slices.DeleteFunc(sink.rows, func(r map[string]any) bool { return r["parent_id"] != "moved" })); n != 2 {
		t.Fatalf("%d rows of the PDFs left out", n)
	}
	if said := logs.String(); strings.Count(said, "PDFs are left out of the read") != 1 || !strings.Contains(said, `"pdfs":2,"first":"pSub"`) {
		t.Fatalf("logs = %s", said)
	}
}

// A change read moves a PDF between the folders' sets as its folder says.
func TestGooglePDFSetsChanges(t *testing.T) {
	ctx := context.Background()
	folders := []string{"top", "deep", "other"}
	src := googlePerFolder(folders...)
	const head = `{"version":2,"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["top","deep","other"],"pdf_set_per_folder":true},`
	const kept = `"kept":["deep","other","sub","top"]},"events":null}`
	cursor := json.RawMessage(head + `"files":{"user":"100","drives":{},` + kept)
	stream := map[string]string{}
	for i, s := range googlePDFStreamsOf(src) {
		if len(googlePDFStreamsOf(src)) != len(folders) {
			t.Fatalf("PDF streams = %+v", googlePDFStreamsOf(src))
		}
		stream[folders[i]] = s.Name
	}
	routes := func(t *testing.T, changes ...string) map[string]func(*http.Request) (int, string) {
		routes := googlePDFTreeRoutes(t)
		maps.Copy(routes, map[string]func(*http.Request) (int, string){
			"/drive/v3/drives":                 googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`}),
			"/drive/v3/changes/startPageToken": googleStartRoute(t, map[string]string{"": "500"}),
			"/drive/v3/changes": googleFeedRoute(t, map[string]map[string]string{
				"": {"100": `{"changes":[` + strings.Join(changes, ",") + `],"newStartPageToken":"101"}`}}),
		})
		return routes
	}
	change := func(id, mimeType, parent, extra string) string {
		return `{"fileId":"` + id + `","file":` + googleChangeFile(id, mimeType, "2026-10-29T08:00:00Z", "5", `,"parents":["`+parent+`"]`+extra) + `}`
	}
	// read is what the read offered and dropped, each as "stream id", and the cursor after it.
	read := func(t *testing.T, r map[string]func(*http.Request) (int, string), held map[string]string) (*googleChanges, string, string, string) {
		t.Helper()
		got := &googleChanges{googleDocs: googleDocs{held: held}}
		next, err := googleAt(t, &googleWorkspace{routes: r}).Changes(ctx, src, []Table{{Name: "files"}}, cursor, got)
		if err != nil {
			t.Fatal(err)
		}
		var offered, dropped []string
		for _, o := range got.offers {
			at := strings.Fields(o)
			if at[2] == googleNotOfStream {
				dropped = append(dropped, at[0]+" "+at[1])
			} else {
				offered = append(offered, at[0]+" "+at[1])
			}
		}
		slices.Sort(dropped)
		slices.Sort(offered)
		return got, googleNamed(src, folders, offered), googleNamed(src, folders, dropped), string(next)
	}

	t.Run("moves a PDF to its new folder's set, and out of the old one's", func(t *testing.T) {
		got, offered, dropped, next := read(t, routes(t,
			change("pOther", "application/pdf", "sub", `,"size":"9"`),
			// Edited where it is.
			change("pDeep", "application/pdf", "deep", `,"size":"9"`),
			// A Doc now, in no PDF set.
			change("pTop", googleDocType, "top", ""),
			// Its owner keeps viewers from downloading it now.
			change("pSub", "application/pdf", "sub", `,"size":"9","capabilities":{"canDownload":false}`),
		), map[string]string{stream["other"] + " pOther": "1|old", stream["deep"] + " pDeep": "1|old", stream["top"] + " pTop": "1|old", stream["top"] + " pSub": "1|old"})
		if !samePairs(offered, "[docs pTop pdfs:deep pDeep pdfs:top pOther pdfs:top pSub]") {
			t.Fatalf("offered %s", offered)
		}
		if !samePairs(dropped, "[pdfs:other pOther pdfs:top pTop]") || !slices.Equal(slices.Sorted(slices.Values(got.drops)), []string{"pOther", "pSub", "pTop"}) || len(got.resets) != 0 {
			t.Fatalf("dropped %s, drops = %v, resets = %v", dropped, got.drops, got.resets)
		}
		if next != head+`"files":{"user":"101","drives":{},`+kept {
			t.Fatalf("next = %s", next)
		}
	})
	t.Run("moves a PDF no sync could read yet", func(t *testing.T) {
		was := cursor
		defer func() { cursor = was }()
		cursor = KeepMissedDocuments(cursor, MissedDocuments{stream["other"]: {"pOther": MissUnanswered, "pGone": MissUnanswered}})
		got, offered, dropped, next := read(t, routes(t, change("pOther", "application/pdf", "sub", `,"size":"9"`)), nil)
		if !samePairs(offered, "[pdfs:top pOther]") || !samePairs(dropped, "[pdfs:other pOther]") || !slices.Equal(got.drops, []string{"pOther"}) {
			t.Fatalf("offered %s, dropped %s, drops = %v", offered, dropped, got.drops)
		}
		if next != head+`"files":{"user":"101","drives":{},`+kept {
			t.Fatalf("next = %s", next)
		}
	})
	t.Run("moves what a moved folder holds", func(t *testing.T) {
		// Sub moved from Top into Other: Deep, under it, has a set of its own.
		r := routes(t, change("sub", googleFolderType, "other", ""))
		_, offered, dropped, _ := read(t, r, map[string]string{stream["top"] + " pSub": "1|old", stream["deep"] + " pDeep": "1|old"})
		if !samePairs(offered, "[pdfs:other pSub pdfs:deep pDeep]") || !samePairs(dropped, "[pdfs:top pSub]") {
			t.Fatalf("offered %s, dropped %s", offered, dropped)
		}
	})
	// Its folder was moved out of the folders, or unshared, as the read went:
	// the full read places it by the folders as they are.
	t.Run("reads files in full when a PDF's folder can't be told", func(t *testing.T) {
		r := routes(t, change("pSub", "application/pdf", "sub", `,"size":"9"`))
		r["/drive/v3/files/sub"] = googleFailure(http.StatusNotFound, "File not found: sub.", "notFound")
		got, offered, _, next := read(t, r, map[string]string{stream["top"] + " pSub": "1|old"})
		if got.resets["files"] != "the Drive folder that holds PDF pSub can't be told" || offered != "[]" || !strings.HasPrefix(next, head+`"files":{"user":"500"`) {
			t.Fatalf("resets = %v, offered %s, next = %s", got.resets, offered, next)
		}
	})
	t.Run("starts over on a cursor taken with the other choice", func(t *testing.T) {
		one := json.RawMessage(strings.Replace(string(cursor), `,"pdf_set_per_folder":true`, "", 1))
		for name, tc := range map[string]struct {
			src    Source
			cursor json.RawMessage
		}{"turned on": {src, one}, "turned off": {googleScoped(folders...), cursor}} {
			w := &googleWorkspace{routes: routes(t)}
			if _, err := googleAt(t, w).Changes(ctx, tc.src, []Table{{Name: "files"}}, tc.cursor, &googleChanges{}); !errors.Is(err, ErrCursorExpired) {
				t.Errorf("%s: Changes error = %v", name, err)
			}
		}
	})
	// As before the choice: one set, whichever folder the PDF is in.
	t.Run("keeps a moved PDF in the one set", func(t *testing.T) {
		got := &googleChanges{googleDocs: googleDocs{held: map[string]string{"pdfs pOther": "1|old"}}}
		one := json.RawMessage(strings.Replace(string(cursor), `,"pdf_set_per_folder":true`, "", 1))
		if _, err := googleAt(t, &googleWorkspace{routes: routes(t, change("pOther", "application/pdf", "sub", `,"size":"9"`))}).
			Changes(ctx, googleScoped(folders...), []Table{{Name: "files"}}, one, got); err != nil {
			t.Fatal(err)
		}
		if len(got.offers) != 1 || !strings.HasPrefix(got.offers[0], "pdfs pOther 1|") || len(got.drops) != 0 {
			t.Fatalf("offers = %v, drops = %v", got.offers, got.drops)
		}
	})
}

// googlePairs are the "stream id" pairs of a bracketed list, sorted.
func googlePairs(list string) []string {
	var pairs []string
	for pair := range slices.Chunk(strings.Fields(strings.Trim(list, "[]")), 2) {
		pairs = append(pairs, strings.Join(pair, " "))
	}
	slices.Sort(pairs)
	return pairs
}

func samePairs(a, b string) bool { return slices.Equal(googlePairs(a), googlePairs(b)) }
