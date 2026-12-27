package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const m365SyncSite = "contoso.sharepoint.com,11111111-1111-1111-1111-111111111111,22222222-2222-2222-2222-222222222222"

// m365TestTenant is a Microsoft 365 tenant a test edits between syncs: one
// site whose library holds files by id, each with a version that a change
// bumps; the delta links name the change log's length, and expired makes
// Graph refuse every old one. With second, the site has a second, empty
// library, b!e; locked makes an admin's lock of the first answer 423. It
// counts requests by kind.
type m365TestTenant struct {
	mu      sync.Mutex
	files   map[string]m365TestDoc
	log     []string // the ids changed, in order
	expired bool
	second  bool
	locked  bool
	asked   map[string]int
	url     string
}

type m365TestDoc struct {
	name, text, modified string
	version              int
	deleted              bool
	perms                string
}

func (m *m365TestTenant) edit(id string, doc m365TestDoc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	doc.version = m.files[id].version + 1
	m.files[id] = doc
	m.log = append(m.log, id)
}

func (m *m365TestTenant) took() map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	asked := m.asked
	m.asked = map[string]int{}
	return asked
}

func (m *m365TestTenant) item(id string) string {
	d := m.files[id]
	if d.deleted {
		return fmt.Sprintf(`{"id":%q,"deleted":{"state":"deleted"},"file":{}}`, id)
	}
	return fmt.Sprintf(`{"id":%q,"name":%q,"size":%d,"eTag":"\"{%s},%d\"","webUrl":"https://contoso.sharepoint.com/f/%s","file":{},`+
		`"parentReference":{"id":"root"},"lastModifiedDateTime":%q,"lastModifiedBy":{"user":{"email":"ada@contoso.com"}}}`,
		id, d.name, len(d.text), id, d.version, id, d.modified)
}

// m365SyncMember is the Sales group's one member.
const m365SyncMember = `{"@odata.type":"#microsoft.graph.user","id":"u1","mail":"ada@contoso.com"}`

func (m *m365TestTenant) serve(t *testing.T) string {
	t.Helper()
	page := func(items []string, delta string) string {
		out := `{"value":[` + strings.Join(items, ",") + `]`
		if delta != "" {
			out += `,"@odata.deltaLink":"` + m.url + `/v1.0/drives/b!d/root/delta?token=` + delta + `"`
		}
		return out + "}"
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/v1.0")
		kind := path
		var body string
		switch {
		case strings.HasPrefix(r.URL.Path, "/login/"):
			if err := r.ParseForm(); err != nil || r.PostForm.Get("client_secret") != "sk_test_abc" {
				t.Errorf("token request = %v", r.PostForm)
			}
			kind, body = "token", `{"access_token":"tok","token_type":"Bearer","expires_in":3599}`
		case path == "/users":
			body = `{"value":[{"id":"u1","displayName":"Ada","mail":"ada@contoso.com","userType":"Member","accountEnabled":true}]}`
		case path == "/groups":
			body = `{"value":[{"id":"g1","displayName":"Sales"}]}`
		case path == "/groups/g1/members":
			body = `{"value":[` + m365SyncMember + `]}`
		case path == "/sites/getAllSites":
			body = `{"value":[{"id":"` + m365SyncSite + `","displayName":"Sales"}]}`
		case path == "/sites/"+m365SyncSite+"/drives" && m.second:
			body = `{"value":[{"id":"b!d","name":"Documents","driveType":"documentLibrary"},{"id":"b!e","name":"Archive","driveType":"documentLibrary"}]}`
		case path == "/sites/"+m365SyncSite+"/drives":
			body = `{"value":[{"id":"b!d","name":"Documents","driveType":"documentLibrary"}]}`
		case path == "/drives/b!d/root/delta" && m.locked:
			kind = "delta locked"
			w.WriteHeader(http.StatusLocked)
			body = `{"error":{"code":"resourceLocked"}}`
		case path == "/drives/b!e/root/delta":
			kind = "delta e"
			body = `{"value":[],"@odata.deltaLink":"` + m.url + `/v1.0/drives/b!e/root/delta?token=0"}`
		case path == "/sites/"+m365SyncSite+"/lists":
			body = `{"value":[{"id":"l1","displayName":"Customers","list":{"template":"genericList"}}]}`
		case path == "/sites/"+m365SyncSite+"/lists/l1/columns":
			body = `{"value":[{"name":"Title","text":{}}]}`
		case path == "/sites/"+m365SyncSite+"/lists/l1/items":
			body = `{"value":[{"id":"1","fields":{"Title":"Acme"}}]}`
		case path == "/drives/b!d/root/delta":
			token := r.URL.Query().Get("token")
			switch {
			case token == "latest":
				kind, body = "delta latest", page(nil, strconv.Itoa(len(m.log)))
			case token == "":
				kind = "delta full"
				items := []string{`{"id":"root","root":{},"folder":{}}`}
				for _, id := range slices.Sorted(maps.Keys(m.files)) {
					if !m.files[id].deleted {
						items = append(items, m.item(id))
					}
				}
				body = page(items, strconv.Itoa(len(m.log)))
			case m.expired:
				kind = "delta gone"
				w.WriteHeader(http.StatusGone)
				body = `{"error":{"code":"resyncRequired"}}`
			default:
				kind = "delta changes"
				from, _ := strconv.Atoi(token)
				var items []string
				for _, id := range m.log[from:] {
					items = append(items, m.item(id))
				}
				body = page(items, strconv.Itoa(len(m.log)))
			}
		case path == "/drives/b!d/items/root":
			body = `{"id":"root","root":{}}`
		case path == "/$batch":
			kind, body = m.batch(t, r)
		case strings.HasSuffix(path, "/content"):
			id := strings.Split(path, "/")[4]
			kind, body = "content "+id, m.files[id].text
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		m.asked[kind]++
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	m.url = server.URL
	return server.URL
}

// batch answers a batch of permission reads from each file's perms, and
// of a group's members as /groups/g1/members does: a "batch", or a "batch
// members" when it reads members.
func (m *m365TestTenant) batch(t *testing.T, r *http.Request) (kind, body string) {
	var in struct{ Requests []struct{ ID, URL string } }
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		t.Errorf("batch: %v", err)
	}
	var out []string
	kind = "batch"
	for _, req := range in.Requests {
		if path, _, _ := strings.Cut(req.URL, "?"); path == "/groups/g1/members" {
			kind = "batch members"
			out = append(out, fmt.Sprintf(`{"id":%q,"status":200,"body":{"value":[%s]}}`, req.ID, m365SyncMember))
			continue
		}
		id := strings.Split(req.URL, "/")[4]
		out = append(out, fmt.Sprintf(`{"id":%q,"status":200,"body":{"value":[%s]}}`, req.ID, m.files[id].perms))
	}
	return kind, `{"responses":[` + strings.Join(out, ",") + `]}`
}

func m365SyncFixture(t *testing.T, tenant *m365TestTenant) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "microsoft365",
		`{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001","sites":[],"one_drive":false}`, plan{code: "pro"})
	endpoints := connector.DefaultEndpoints()
	base := tenant.serve(t)
	endpoints.MicrosoftGraph, endpoints.MicrosoftLogin = base+"/v1.0", base+"/login"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

// TestMicrosoft365Syncs runs Microsoft 365 through the syncer on Pro: the
// first sync reads every table in full, keeps a PDF in Files and a Markdown
// file in Text files, and stores who each is shared with; the next follows
// the library's delta link, writing an edit and a deletion and fetching only
// the file that changed; a delta link Graph no longer takes reads every
// table in full again.
func TestMicrosoft365Syncs(t *testing.T) {
	tenant := &m365TestTenant{asked: map[string]int{}, files: map[string]m365TestDoc{
		"i-pdf": {name: "Report.pdf", text: "%PDF-1.7 report", modified: "2026-11-01T00:00:00Z", version: 1, perms: `{"link":{"scope":"anonymous"}}`},
		"i-md":  {name: "notes.md", text: "Two years.", modified: "2026-11-02T00:00:00Z", version: 1, perms: `{"grantedToV2":{"user":{"id":"u1"}}}`},
		"i-png": {name: "logo.png", text: "png", modified: "2026-11-03T00:00:00Z", version: 1},
	}}
	f := m365SyncFixture(t, tenant)

	res := f.run(t, "sync-1")
	names := slices.Sorted(maps.Keys(f.store.tables))
	if res.Mode != model.ConnectorSyncFull || len(names) != 7 || !strings.HasPrefix(names[4], "list_customers__") {
		t.Fatalf("mode = %s, tables = %v", res.Mode, names)
	}
	if took := tenant.took(); took["delta latest"] != 1 || took["delta full"] != 2 || took["content i-pdf"] != 1 || took["content i-md"] != 1 ||
		took["batch"] != 1 || took["batch members"] != 1 || took["/groups/g1/members"] != 0 || took["content i-png"] != 0 {
		t.Fatalf("requests = %v", took)
	}
	pdfs, texts := f.held(t, "files"), f.held(t, "files_text")
	if len(pdfs) != 1 || pdfs["b!d:i-pdf"] != "%PDF-1.7 report" || len(texts) != 1 || !strings.HasSuffix(texts["b!d:i-md"], "\n\nTwo years.\n") {
		t.Fatalf("files = %q, texts = %q", pdfs, texts)
	}
	if set := f.store.setOf("files_text"); set == nil || set.Name != "Text files" {
		t.Fatalf("text set = %+v", set)
	}
	items, people := audiencesText(f.store.audiences["conn-1"])
	if items != "b!d:i-md=ada@contoso.com b!d:i-pdf=everyone" || people != "ada@contoso.com" {
		t.Fatalf("audiences = %s; people = %s", items, people)
	}
	if rows := strings.Join(f.snapshotRows(t, "files"), "\n"); strings.Count(rows, `"file_id"`) != 3 || !strings.Contains(rows, `"path":"/notes.md"`) {
		t.Fatalf("files = %s", rows)
	}
	kept := f.liveID("files", "b!d:i-pdf")

	// The notes change and the logo goes: the change read fetches only the notes.
	tenant.edit("i-md", m365TestDoc{name: "notes.md", text: "Three years.", modified: "2026-11-05T00:00:00Z", perms: `{"grantedToV2":{"user":{"id":"u1"}}}`})
	tenant.edit("i-png", m365TestDoc{deleted: true})
	res = f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges || !slices.Equal(res.Changed, []string{"files"}) {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
	if took := tenant.took(); took["delta changes"] != 1 || took["content i-md"] != 1 || took["content i-pdf"] != 0 || took["delta full"] != 0 {
		t.Fatalf("requests = %v", took)
	}
	if texts := f.held(t, "files_text"); !strings.HasSuffix(texts["b!d:i-md"], "\n\nThree years.\n") || f.liveID("files", "b!d:i-pdf") != kept {
		t.Fatalf("texts = %q", texts)
	}
	if rows := strings.Join(f.snapshotRows(t, "files"), "\n"); strings.Count(rows, `"file_id"`) != 2 || strings.Contains(rows, "logo.png") {
		t.Fatalf("files = %s", rows)
	}

	// Graph no longer takes the link: every table is read in full.
	tenant.mu.Lock()
	tenant.expired = true
	tenant.mu.Unlock()
	if res = f.run(t, "sync-3"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	if took := tenant.took(); took["delta gone"] != 1 || took["delta full"] != 1 || took["delta latest"] != 1 {
		t.Fatalf("requests = %v", took)
	}
}

// TestMicrosoft365LockedLibrary runs a library an admin locks through the
// syncer beside one still readable: the change read that finds it locked
// expires the cursor, and the full read keeps what the files table and the
// sets held of it, so neither its rows nor its documents go, and once it is
// unlocked none is fetched or extracted again.
func TestMicrosoft365LockedLibrary(t *testing.T) {
	tenant := &m365TestTenant{asked: map[string]int{}, second: true, files: map[string]m365TestDoc{
		"i-pdf": {name: "Report.pdf", text: "%PDF-1.7 report", modified: "2026-11-01T00:00:00Z", version: 1},
		"i-md":  {name: "notes.md", text: "Two years.", modified: "2026-11-02T00:00:00Z", version: 1},
	}}
	f := m365SyncFixture(t, tenant)
	f.run(t, "sync-1")
	rows := f.snapshotRows(t, "files")
	pdf, md := f.liveID("files", "b!d:i-pdf"), f.liveID("files_text", "b!d:i-md")
	if len(rows) != 2 || pdf == "" || md == "" {
		t.Fatalf("files = %v, documents %q %q", rows, pdf, md)
	}
	setLocked := func(locked bool) {
		tenant.mu.Lock()
		defer tenant.mu.Unlock()
		tenant.locked = locked
	}

	setLocked(true)
	tenant.took()
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	if took := tenant.took(); took["delta locked"] == 0 || took["delta full"] != 0 {
		t.Fatalf("requests = %v", took)
	}
	if got := f.snapshotRows(t, "files"); !slices.Equal(got, rows) {
		t.Fatalf("files = %v, want %v", got, rows)
	}
	if f.liveID("files", "b!d:i-pdf") != pdf || f.liveID("files_text", "b!d:i-md") != md {
		t.Fatalf("documents = %q, %q", f.held(t, "files"), f.held(t, "files_text"))
	}

	// Unlocked, it is new to the cursor: the full read finds both as held.
	setLocked(false)
	if res := f.run(t, "sync-3"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	if took := tenant.took(); took["delta full"] == 0 || took["content i-pdf"] != 0 || took["content i-md"] != 0 {
		t.Fatalf("requests = %v", took)
	}
	if f.liveID("files", "b!d:i-pdf") != pdf || f.liveID("files_text", "b!d:i-md") != md || !slices.Equal(f.snapshotRows(t, "files"), rows) {
		t.Fatalf("documents = %q, %q", f.held(t, "files"), f.held(t, "files_text"))
	}

	// Locked again under a lower row limit, the rows it keeps take files
	// over the limit: the table fails, and its snapshot stays as it was.
	setLocked(true)
	f.syncer.MaxRows = 1
	_, err := f.syncer.Run(context.Background(), newSync("sync-4"))
	if fl := failure(t, err); !strings.Contains(fl.Message, "table files has more than 1 rows") {
		t.Fatalf("failure = %+v", fl)
	}
	if got := f.snapshotRows(t, "files"); !slices.Equal(got, rows) {
		t.Fatalf("files = %v, want %v", got, rows)
	}
}
