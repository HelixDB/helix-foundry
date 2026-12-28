package syncer

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// hubspotAPIVersion is the dated version the kind's paths name.
const hubspotAPIVersion = "2026-09"

// hubspotPortal is a HubSpot account a test edits between syncs: its
// contacts and notes by id, each with its last change, the ids its recycle
// bin holds, and the searches it was sent. The token reads contacts and
// notes only: HubSpot refuses it every other object, owners, pipelines and
// custom objects.
type hubspotPortal struct {
	mu       sync.Mutex
	contacts map[string]hubspotFake
	notes    map[string]hubspotFake
	archived map[string]string
	searches int
}

// hubspotFake is a record: a contact's first name or a note's HTML body,
// and its last change.
type hubspotFake struct {
	value   string
	changed time.Time
}

func (p *hubspotPortal) serve(t *testing.T) string {
	t.Helper()
	api := func(parts ...string) string {
		return "/crm/" + parts[0] + "/" + hubspotAPIVersion + "/" + strings.Join(parts[1:], "/")
	}
	record := func(object, id string, f hubspotFake) map[string]any {
		props := map[string]any{"hs_object_id": id, "hs_lastmodifieddate": f.changed.UTC().Format(time.RFC3339Nano)}
		if object == "contacts" {
			props = map[string]any{"hs_object_id": id, "firstname": f.value, "lastmodifieddate": f.changed.UTC().Format(time.RFC3339Nano)}
		} else {
			props["hs_note_body"], props["hs_timestamp"] = f.value, f.changed.UTC().Format(time.RFC3339Nano)
		}
		return map[string]any{"id": id, "properties": props, "createdAt": "2026-01-01T00:00:00Z", "updatedAt": "2026-01-01T00:00:00Z"}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer sk_test_abc" {
			t.Errorf("%s: Authorization = %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		objects := map[string]map[string]hubspotFake{"contacts": p.contacts, "notes": p.notes}
		var body struct {
			Inputs []struct {
				ID string `json:"id"`
			} `json:"inputs"`
			FilterGroups []struct {
				Filters []struct {
					Value string `json:"value"`
				} `json:"filters"`
			} `json:"filterGroups"`
		}
		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("%s: %s", r.URL.Path, raw)
			}
		}
		answer := func(v any) {
			b, _ := json.Marshal(v)
			_, _ = w.Write(b)
		}
		path := r.URL.Path
		switch {
		case path == "/account-info/"+hubspotAPIVersion+"/details":
			_, _ = w.Write([]byte(`{"portalId":4242,"uiDomain":"app.hubspot.com"}`))
		case path == api("properties", "contacts"):
			_, _ = w.Write([]byte(`{"results":[{"name":"firstname","type":"string"},{"name":"lastmodifieddate","type":"datetime"}]}`))
		case path == api("properties", "notes"):
			_, _ = w.Write([]byte(`{"results":[{"name":"hs_note_body","type":"string"},{"name":"hs_timestamp","type":"datetime"}]}`))
		case path == api("objects", "contacts"), path == api("objects", "notes"):
			object := strings.TrimPrefix(path, api("objects", ""))
			results := []any{}
			if r.URL.Query().Get("archived") == "true" {
				for _, id := range slices.Sorted(maps.Keys(p.archived)) {
					if p.archived[id] == object {
						results = append(results, map[string]any{"id": id, "archivedAt": time.Now().UTC().Format(time.RFC3339Nano)})
					}
				}
			} else {
				for _, id := range slices.Sorted(maps.Keys(objects[object])) {
					results = append(results, map[string]any{"id": id})
				}
			}
			answer(map[string]any{"results": results})
		case strings.HasSuffix(path, "/batch/read") && strings.HasPrefix(path, api("objects", "")):
			object := strings.TrimSuffix(strings.TrimPrefix(path, api("objects", "")), "/batch/read")
			results := []any{}
			for _, in := range body.Inputs {
				if f, ok := objects[object][in.ID]; ok {
					results = append(results, record(object, in.ID, f))
				}
			}
			answer(map[string]any{"results": results})
		case strings.HasSuffix(path, "/search"):
			p.searches++
			object := strings.TrimSuffix(strings.TrimPrefix(path, api("objects", "")), "/search")
			since, _ := strconv.ParseInt(body.FilterGroups[0].Filters[0].Value, 10, 64)
			results := []any{}
			for _, id := range slices.Sorted(maps.Keys(objects[object])) {
				if f := objects[object][id]; f.changed.UnixMilli() >= since {
					results = append(results, record(object, id, f))
				}
			}
			answer(map[string]any{"total": len(results), "results": results})
		case path == api("associations", "notes", "contacts", "batch", "read"):
			results := []any{}
			for _, in := range body.Inputs {
				results = append(results, map[string]any{"from": map[string]any{"id": in.ID},
					"to": []any{map[string]any{"toObjectId": 101, "associationTypes": []any{map[string]any{"category": "HUBSPOT_DEFINED", "typeId": 202}}}}})
			}
			answer(map[string]any{"results": results})
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"status":"error","category":"MISSING_SCOPES","message":"This app hasn't been granted all required scopes to make this call."}`))
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func hubspotFixture(t *testing.T, code string, portal *hubspotPortal) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "hubspot", "{}", plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.HubSpot = portal.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

// TestHubSpotSyncs runs HubSpot through the syncer on each plan. Free reads
// every table in full on every sync. Pro reads in full first, then follows
// each object by its last change and its recycle bin: a changed contact is
// replaced, a new one joins and a deleted one leaves, and a changed note's
// document is replaced.
func TestHubSpotSyncs(t *testing.T) {
	long := time.Now().Add(-48 * time.Hour)
	portal := func() *hubspotPortal {
		return &hubspotPortal{
			contacts: map[string]hubspotFake{"101": {"Ada", long}, "102": {"Grace", long}},
			notes:    map[string]hubspotFake{"401": {"<p>Renewal in <b>May</b></p>", long}},
			archived: map[string]string{},
		}
	}
	firstNames := func(t *testing.T, f fixture) []string {
		var names []string
		for _, row := range f.snapshotRows(t, "contacts") {
			var c struct {
				ID        string `json:"id"`
				FirstName string `json:"firstname"`
			}
			if err := json.Unmarshal([]byte(row), &c); err != nil {
				t.Fatal(err)
			}
			names = append(names, c.ID+" "+c.FirstName)
		}
		return names
	}
	t.Run("free reads every table in full on every sync", func(t *testing.T) {
		p := portal()
		f := hubspotFixture(t, "free", p)
		for _, id := range []string{"sync-1", "sync-2"} {
			if res := f.run(t, id); res.Mode != model.ConnectorSyncFull {
				t.Fatalf("%s: mode = %s", id, res.Mode)
			}
		}
		if p.searches != 0 || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), []string{"contacts", "note_contacts", "notes"}) {
			t.Fatalf("searches = %d, tables = %v", p.searches, slices.Sorted(maps.Keys(f.store.tables)))
		}
		if names := firstNames(t, f); !slices.Equal(names, []string{"101 Ada", "102 Grace"}) {
			t.Fatalf("contacts = %v", names)
		}
		if rows := f.snapshotRows(t, "note_contacts"); len(rows) != 1 || rows[0] != `{"category":"HUBSPOT_DEFINED","contact_id":"101","label":null,"note_id":"401","type_id":202}` {
			t.Fatalf("note_contacts = %v", rows)
		}
		docs := f.held(t, "notes")
		if !strings.Contains(docs["401"], "- Contacts: [Ada](https://app.hubspot.com/contacts/4242/record/0-1/101)") ||
			!strings.HasSuffix(docs["401"], "\n\nRenewal in **May**\n") {
			t.Fatalf("documents = %q", docs)
		}
	})
	t.Run("pro follows changes and deletes between full reads", func(t *testing.T) {
		p := portal()
		f := hubspotFixture(t, "pro", p)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
			t.Fatalf("mode = %s", res.Mode)
		}
		if f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatal("the full read stored no change cursor")
		}
		p.mu.Lock()
		p.contacts["101"] = hubspotFake{"Ada L.", time.Now()}
		p.contacts["103"] = hubspotFake{"Alan", time.Now()}
		delete(p.contacts, "102")
		p.archived["102"] = "contacts"
		p.notes["401"] = hubspotFake{"<p>Renewal moved to June</p>", time.Now()}
		p.mu.Unlock()
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "contacts") || p.searches == 0 {
			t.Fatalf("mode = %s, changed = %v, searches = %d", res.Mode, res.Changed, p.searches)
		}
		if names := firstNames(t, f); !slices.Equal(names, []string{"101 Ada L.", "103 Alan"}) {
			t.Fatalf("contacts = %v", names)
		}
		if docs := f.held(t, "notes"); !strings.HasSuffix(docs["401"], "\n\nRenewal moved to June\n") {
			t.Fatalf("documents = %q", docs)
		}
		if fmt.Sprint(f.snapshotRows(t, "note_contacts")) == "[]" {
			t.Fatal("lost the note's association")
		}
	})
}

// TestHubSpotLiveSyncs runs the real account of FOUNDRY_LIVE_HUBSPOT
// (connector's TestHubSpotLive says its JSON) through the syncer on Pro: a
// full read stores every table and the activities' documents, then a
// contact whose job title the test changes (and restores) is followed by a
// change read. That contact is the highest by id but the merged result:
// connector's TestHubSpotLive, which go test may run at once, edits the
// lowest and the merged result.
func TestHubSpotLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_HUBSPOT")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_HUBSPOT is not set")
	}
	var account struct {
		Token   string         `json:"token"`
		Seeded  map[string]int `json:"seeded"`
		Details struct {
			Merged struct {
				ResultID string `json:"result_id"`
			} `json:"merged"`
		} `json:"seeded_details"`
	}
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Token == "" {
		t.Fatalf("FOUNDRY_LIVE_HUBSPOT: %v", err)
	}
	f := newFixture(t, "http://unused", "hubspot", "{}", plan{code: "pro"})
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes, f.syncer.MaxDocumentBytes = 100_000, 256<<20, 1<<20
	conn := f.store.connectors["conn-1"]
	var err error
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(account.Token), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	// api sends one request, retrying HubSpot's 10-second rate limit,
	// which the connector's live test may have spent.
	api := func(method, path string, body any, out any) {
		t.Helper()
		encoded, _ := json.Marshal(body)
		var res *http.Response
		var got []byte
		for attempt := 0; ; attempt++ {
			req, _ := http.NewRequest(method, connector.DefaultEndpoints().HubSpot+path, bytes.NewReader(encoded))
			req.Header.Set("Authorization", "Bearer "+account.Token)
			req.Header.Set("Content-Type", "application/json")
			var err error
			if res, err = http.DefaultClient.Do(req); err != nil {
				t.Fatal(err)
			}
			got, _ = io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusTooManyRequests || attempt == 5 {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if res.StatusCode >= 300 {
			t.Fatalf("%s %s: HTTP %d: %s", method, path, res.StatusCode, got)
		}
		if out != nil {
			if err := json.Unmarshal(got, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	jobTitles := func(t *testing.T) map[string]string {
		out := map[string]string{}
		for _, row := range f.snapshotRows(t, "contacts") {
			var c struct {
				ID       string `json:"id"`
				JobTitle string `json:"jobtitle"`
			}
			if err := json.Unmarshal([]byte(row), &c); err != nil {
				t.Fatal(err)
			}
			out[c.ID] = c.JobTitle
		}
		return out
	}

	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatalf("mode = %s, cursor = %v", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
	}
	for table, least := range account.Seeded {
		if rows := f.snapshotRows(t, table); len(rows) < least {
			t.Errorf("%s: %d rows stored, want at least %d", table, len(rows), least)
		}
	}
	for _, stream := range []string{"notes", "emails", "calls", "meetings"} {
		t.Logf("%s: %d documents held", stream, len(f.held(t, stream)))
		if len(f.held(t, stream)) == 0 {
			t.Errorf("no %s documents", stream)
		}
	}
	t.Logf("full read: %d rows in %d tables", res.Rows, len(f.store.tables))

	titles := jobTitles(t)
	ids := slices.DeleteFunc(slices.Collect(maps.Keys(titles)), func(id string) bool { return id == account.Details.Merged.ResultID })
	contact := slices.MaxFunc(ids, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b)) })
	tag := fmt.Sprintf("Foundry syncer %d", time.Now().UnixNano())
	path := "/crm/objects/" + hubspotAPIVersion + "/contacts/" + contact
	api(http.MethodPatch, path, map[string]any{"properties": map[string]string{"jobtitle": tag}}, nil)
	t.Cleanup(func() {
		api(http.MethodPatch, path, map[string]any{"properties": map[string]string{"jobtitle": titles[contact]}}, nil)
	})
	deadline := time.Now().Add(4 * time.Minute)
	for n := 2; ; n++ {
		res := f.run(t, fmt.Sprintf("sync-%d", n))
		if res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("sync-%d: mode = %s", n, res.Mode)
		}
		if jobTitles(t)[contact] == tag {
			t.Logf("sync-%d followed the change: changed %v", n, res.Changed)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the change never showed; contact %s = %q", contact, jobTitles(t)[contact])
		}
		time.Sleep(10 * time.Second)
	}
}
