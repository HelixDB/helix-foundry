package connector

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The live test reads a real HubSpot account as Foundry does, and edits a
// few records of it to follow their changes. It runs only when
// FOUNDRY_LIVE_HUBSPOT holds the account as JSON (other fields are
// ignored):
//
//	{"portal_id": "12345678", "hublet": "eu1", "token": "pat-eu1-…",
//	 "limited_token": "pat-eu1-…",
//	 "seeded": {"contacts": 20, "companies": 5, "notes": 10},
//	 "seeded_details": {"created": {"notes": 10}, "archived": {"contacts": ["…"]},
//	   "merged": {"contacts": ["…", "…"], "result_id": "…"}, "custom_object": null}}
//
// token is a service key (or private app token) with every scope the
// site's guide lists, plus write access to contacts, companies and notes
// (the test updates a contact, then restores it, and adds a note and a
// company, which it archives); limited_token, optional, one with
// crm.objects.contacts.read alone. hublet is the account's data centre
// (na1 when empty), whose pages the documents link. seeded is the least
// rows each table holds; seeded_details what the account was seeded with:
// the activities created (each with a body, so each a document), the
// records archived and merged (none of which a full read may hold), and
// its custom object, if its plan has them.
type hubspotLiveAccount struct {
	PortalID     string         `json:"portal_id"`
	Hublet       string         `json:"hublet"`
	Token        string         `json:"token"`
	LimitedToken string         `json:"limited_token"`
	Seeded       map[string]int `json:"seeded"`
	Details      struct {
		Created  map[string]int      `json:"created"`
		Archived map[string][]string `json:"archived"`
		Merged   struct {
			Contacts []string `json:"contacts"`
			ResultID string   `json:"result_id"`
		} `json:"merged"`
		CustomObject json.RawMessage `json:"custom_object"`
	} `json:"seeded_details"`
}

// uiHost is the host the account's pages are on.
func (a hubspotLiveAccount) uiHost() string {
	if a.Hublet == "" || a.Hublet == "na1" {
		return "app.hubspot.com"
	}
	return "app-" + a.Hublet + ".hubspot.com"
}

// hubspotLiveDocs is a DocumentWriter that wants every document and keeps
// them by stream.
type hubspotLiveDocs struct{ puts map[string][]Document }

func (d *hubspotLiveDocs) Want(string, string, string) bool { return true }
func (d *hubspotLiveDocs) Put(_ context.Context, stream string, doc Document) error {
	d.puts[stream] = append(d.puts[stream], doc)
	return nil
}
func (d *hubspotLiveDocs) Drop(string, string) error          { return nil }
func (d *hubspotLiveDocs) Held(string, string) (string, bool) { return "", false }
func (d *hubspotLiveDocs) Paused(string) bool                 { return false }

// hubspotLiveAPI sends one request to HubSpot as the test, to edit the
// account between reads: a JSON body, and the answer read into out.
type hubspotLiveAPI struct {
	base, token string
}

func (a hubspotLiveAPI) do(t *testing.T, method, path string, body, out any) {
	t.Helper()
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.base+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	for attempt := 0; ; attempt++ {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode == http.StatusTooManyRequests && attempt < 5 {
			time.Sleep(2 * time.Second)
			if body != nil {
				encoded, _ := json.Marshal(body)
				req.Body = io.NopCloser(bytes.NewReader(encoded))
			}
			continue
		}
		if res.StatusCode >= 300 {
			t.Fatalf("%s %s: HTTP %d: %s", method, path, res.StatusCode, raw)
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
		}
		return
	}
}

// hubspotLiveLink is a Markdown link's target.
var hubspotLiveLink = regexp.MustCompile(`\]\((https?://[^)\s]+)\)`)

func TestHubSpotLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_HUBSPOT")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_HUBSPOT is not set")
	}
	var account hubspotLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Token == "" || account.PortalID == "" {
		t.Fatalf("FOUNDRY_LIVE_HUBSPOT: %v (a token and portal_id are needed)", err)
	}
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "hubspot").(*hubspotKind)
	api := hubspotLiveAPI{base: k.base, token: account.Token}
	src := Source{Secret: account.Token, Settings: json.RawMessage(`{}`)}
	if _, err := k.Prepare(src); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	t.Run("names the account", func(t *testing.T) {
		label, id, err := k.Identity(ctx, src)
		if err != nil || id != account.PortalID || strings.TrimSpace(label) == "" || strings.HasPrefix(label, "HubSpot account ") {
			t.Fatalf("Identity = %q, %q, %v", label, id, err)
		}
		acct, err := k.client(src).account(ctx)
		if err != nil || acct.uiDomain != account.uiHost() {
			t.Fatalf("account = %+v, %v; want pages on %s", acct, err, account.uiHost())
		}
		t.Logf("account %q (%s), pages on %s", label, id, acct.uiDomain)
	})

	// The fixed tables every account with every scope has.
	var fixed []string
	for _, o := range hubspotObjects {
		fixed = append(fixed, o.table)
	}
	fixed = append(fixed, "owners", "pipelines", "pipeline_stages")
	for _, p := range (hubspotListing{}).fixedPairs() {
		fixed = append(fixed, p.table)
	}
	t.Run("tests and discovers every table, previewing rows", func(t *testing.T) {
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		names := tableNames(d)
		t.Logf("%d tables, unavailable %v", len(names), d.Unavailable)
		for _, name := range fixed {
			if !slices.Contains(names, name) {
				t.Errorf("no table %s", name)
			}
		}
		if len(d.Unavailable) > 0 {
			t.Errorf("unavailable = %v, want none with every scope", d.Unavailable)
		}
		custom := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(fixed, n) })
		if seededCustom := len(account.Details.CustomObject) > 0 && string(account.Details.CustomObject) != "null"; seededCustom != (len(custom) > 0) {
			t.Errorf("custom object tables = %v, seeded custom object %s", custom, account.Details.CustomObject)
		}
		for _, o := range hubspotObjects {
			if least := account.Seeded[o.table]; least > 0 && len(findTable(t, d, o.table).Preview) != min(least, hubspotPreviewRows) {
				t.Errorf("%s: %d preview rows", o.table, len(findTable(t, d, o.table).Preview))
			}
		}
		contacts := findTable(t, d, "contacts")
		types := map[string]string{}
		for _, c := range contacts.Columns {
			types[c.Name] = c.Type
		}
		if types["foundry_seats"] != "number" || types["foundry_renewal_date"] != "string" || types["foundry_interests"] != "string" ||
			types["num_notes"] != "number" {
			t.Errorf("contacts' custom property columns = %q %q %q", types["foundry_seats"], types["foundry_renewal_date"], types["foundry_interests"])
		}
		if pair := findTable(t, d, "deal_contacts"); !slices.Equal(pair.PrimaryKey, []string{"deal_id", "contact_id", "category", "type_id"}) {
			t.Errorf("deal_contacts key = %v", pair.PrimaryKey)
		}
	})

	sync := src
	sync.ForSync = true
	d, err := k.Discover(ctx, sync)
	if err != nil {
		t.Fatal(err)
	}
	// Every table read in one pass, as the syncer reads them.
	sinks := map[string]RowWriter{}
	rowsOf := map[string]*rowSink{}
	for _, table := range d.Tables {
		rowsOf[table.Name] = &rowSink{}
		sinks[table.Name] = rowsOf[table.Name]
	}
	docs := &hubspotLiveDocs{puts: map[string][]Document{}}
	start := time.Now()
	if _, err := k.SyncPass(ctx, sync, d.Tables, sinks, docs); err != nil {
		t.Fatalf("SyncPass: %v", err)
	}
	t.Logf("read %d tables in one pass in %s", len(d.Tables), time.Since(start).Round(time.Second))
	ids := func(table, col string) []string {
		var out []string
		for _, row := range rowsOf[table].rows {
			out = append(out, fmt.Sprint(row[col]))
		}
		return out
	}

	t.Run("reads every table in full", func(t *testing.T) {
		var counts []string
		for _, table := range d.Tables {
			n := len(rowsOf[table.Name].rows)
			counts = append(counts, fmt.Sprintf("%s=%d", table.Name, n))
			if least := account.Seeded[table.Name]; n < least {
				t.Errorf("%s: %d rows, want at least %d", table.Name, n, least)
			}
			key := map[string]bool{}
			for _, row := range rowsOf[table.Name].rows {
				var parts []string
				for _, col := range table.PrimaryKey {
					parts = append(parts, fmt.Sprint(row[col]))
				}
				if k := strings.Join(parts, "|"); key[k] {
					t.Errorf("%s: two rows share the key %s", table.Name, k)
				} else {
					key[k] = true
				}
			}
		}
		t.Logf("rows: %s", strings.Join(counts, " "))
		for table, gone := range account.Details.Archived {
			for _, id := range gone {
				if slices.Contains(ids(table, "id"), id) {
					t.Errorf("%s: archived record %s was read", table, id)
				}
			}
		}
		for _, id := range account.Details.Merged.Contacts {
			if slices.Contains(ids("contacts", "id"), id) {
				t.Errorf("contacts: merged record %s was read", id)
			}
		}
		if r := account.Details.Merged.ResultID; r != "" && !slices.Contains(ids("contacts", "id"), r) {
			t.Errorf("contacts: no merged record %s", r)
		}
		labelled := 0
		for _, row := range rowsOf["deal_contacts"].rows {
			if row["category"] == "USER_DEFINED" && row["label"] != nil {
				labelled++
			}
		}
		if labelled < 6 {
			t.Errorf("deal_contacts: %d rows with a label of the account's own, want 6", labelled)
		}
		if !slices.ContainsFunc(rowsOf["company_companies"].rows, func(r map[string]any) bool {
			return slices.Contains([]string{"13", "14"}, fmt.Sprint(r["type_id"]))
		}) {
			t.Errorf("company_companies holds no parent or child: %v", rowsOf["company_companies"].rows)
		}
		var renewals int
		for _, row := range rowsOf["pipeline_stages"].rows {
			if row["object_type"] == "deals" && row["pipeline_id"] == "4453934290" {
				renewals++
			}
		}
		if !slices.Contains(ids("pipelines", "pipeline_id"), "4453934290") || renewals != 5 {
			t.Errorf("pipelines = %v, %d Enterprise Renewals stages", ids("pipelines", "pipeline_id"), renewals)
		}
		if len(rowsOf["owners"].rows) == 0 {
			t.Error("no owners")
		}
	})

	t.Run("writes notes, emails, calls and meetings as documents linking the account's pages", func(t *testing.T) {
		recordPath := "/contacts/" + account.PortalID + "/record/"
		for _, s := range hubspotStreams {
			puts := docs.puts[s.Name]
			if least := account.Details.Created[s.Table]; len(puts) < least {
				t.Errorf("%s: %d documents, want at least %d", s.Name, len(puts), least)
			}
			if len(puts) > 0 {
				t.Logf("%s: %d documents; first:\n%s", s.Name, len(puts), puts[0].Text)
			}
			for _, doc := range puts {
				text := string(doc.Text)
				if doc.At.IsZero() || !strings.HasPrefix(doc.Version, "1|") || !strings.HasPrefix(text, "# ") ||
					!strings.Contains(text, "\n- When: ") || doc.ExternalID == "" || doc.Title == "" || strings.Count(doc.Title, "**")%2 != 0 {
					t.Errorf("%s %s: document = %+v", s.Name, doc.ExternalID, doc)
				}
				for _, tag := range []string{"<p>", "<br", "<b>", "<strong>", "<ul>", "<li>", "<div", "&nbsp;", "&amp;"} {
					if strings.Contains(text, tag) {
						t.Errorf("%s %s: markup %s left in:\n%s", s.Name, doc.ExternalID, tag, text)
					}
				}
				links := []string{doc.URL}
				for _, m := range hubspotLiveLink.FindAllStringSubmatch(text, -1) {
					if strings.Contains(m[1], "hubspot.com") {
						links = append(links, m[1])
					}
				}
				for _, link := range links {
					if link == "" {
						continue
					}
					u, err := url.Parse(link)
					if err != nil || u.Scheme != "https" || u.Host != account.uiHost() || !strings.HasPrefix(u.Path, recordPath) {
						t.Errorf("%s %s: link %q, want https://%s%s…", s.Name, doc.ExternalID, link, account.uiHost(), recordPath)
					}
				}
			}
		}
		all := func(stream, sub string) bool {
			return slices.ContainsFunc(docs.puts[stream], func(d Document) bool { return strings.Contains(string(d.Text), sub) })
		}
		for _, want := range [][2]string{{"notes", "**"}, {"notes", "- Contacts: ["}, {"notes", "- Deals: ["}, {"emails", "- Direction: "},
			{"emails", "- From: "}, {"calls", "- Length: "}, {"meetings", "## Internal notes"}, {"meetings", "- Start: "}} {
			if !all(want[0], want[1]) {
				t.Errorf("no %s document holds %q", want[0], want[1])
			}
		}
	})

	t.Run("refuses an object the token has no scope for, naming the scope", func(t *testing.T) {
		if account.LimitedToken != "" {
			d, err := k.Discover(ctx, Source{Secret: account.LimitedToken, Settings: json.RawMessage(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			if len(d.Unavailable) == 0 || !strings.Contains(d.Unavailable[0].Reason, "scope") {
				t.Fatalf("unavailable = %v", d.Unavailable)
			}
		}
		// Leads need crm.objects.leads.read, which no token of the guide's
		// has: HubSpot refuses their properties with a bare message and
		// their records with MISSING_SCOPES naming the scope.
		leads := hubspotObject{table: "leads", api: "leads", typeID: "0-136", singular: "lead", scope: "crm.objects.leads.read",
			modified: "hs_lastmodifieddate"}
		c := k.client(src)
		if _, why, err := c.objectTable(ctx, leads, 1); err != nil || why != "the token lacks the crm.objects.leads.read scope" {
			t.Fatalf("objectTable(leads) = %q, %v", why, err)
		}
		err := c.list(ctx, leads, false, 1, func(hubspotRecord) error { return nil })
		var denied *hubspotDenied
		if !errors.As(err, &denied) || !slices.Contains(denied.scopes, "crm.objects.leads.read") {
			t.Fatalf("list(leads) = %v", err)
		}
	})

	t.Run("rejects a revoked token", func(t *testing.T) {
		bad := Source{Secret: account.Token[:len(account.Token)-4] + "0000", Settings: json.RawMessage(`{}`)}
		_, err := k.Discover(ctx, bad)
		var authErr *AuthError
		if !errors.As(err, &authErr) {
			t.Fatalf("Discover = %v", err)
		}
		if _, _, err := k.Identity(ctx, bad); !errors.As(err, &authErr) {
			t.Fatalf("Identity = %v", err)
		}
	})

	// changes reads tables' changes from cursor until done says it has
	// what it waits for: HubSpot's search finds a change some seconds
	// after it is made.
	changes := func(t *testing.T, tables []Table, cursor json.RawMessage, done func(*hsChanges) bool) (*hsChanges, json.RawMessage) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Minute)
		for {
			ch := newHSChanges()
			next, err := k.Changes(ctx, sync, tables, cursor, ch)
			if err != nil {
				t.Fatal(err)
			}
			if done(ch) {
				return ch, next
			}
			if time.Now().After(deadline) {
				t.Fatalf("changes never showed: ops %v, resets %v", ch.ops, ch.resets)
			}
			time.Sleep(10 * time.Second)
		}
	}
	// has says ch holds each op: an association's upsert names its ids
	// (sorted by column) and then its type's id.
	has := func(ch *hsChanges, ops ...string) bool {
		for _, want := range ops {
			if !slices.ContainsFunc(ch.ops, func(op string) bool { return op == want || strings.HasPrefix(op, want+"/") }) {
				return false
			}
		}
		return true
	}

	t.Run("reads changes of every table", func(t *testing.T) {
		begin, err := k.Start(ctx, sync, d.Tables)
		if err != nil {
			t.Fatal(err)
		}
		ch := newHSChanges()
		raw, err := k.Changes(ctx, sync, d.Tables, begin.Cursor, ch)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ch.resets, []string{"owners", "pipelines", "pipeline_stages"}) {
			t.Errorf("resets = %v, want the tables read in full only", ch.resets)
		}
		var next hubspotCursor
		if err := json.Unmarshal(raw, &next); err != nil || len(next.Tables) != len(d.Tables) {
			t.Fatalf("cursor = %s", raw)
		}
		// HubSpot can't list archived meetings: their deletes wait for
		// the full reads.
		t.Logf("%d ops; recycle bins left to full reads: %v", len(ch.ops), next.ArchivedOver)
	})

	t.Run("follows a changed contact, a new note and an archived company", func(t *testing.T) {
		tables := []Table{findTable(t, d, "contacts"), findTable(t, d, "companies"), findTable(t, d, "notes"),
			findTable(t, d, "contact_companies"), findTable(t, d, "note_contacts")}
		begin, err := k.Start(ctx, sync, tables)
		if err != nil {
			t.Fatal(err)
		}
		var cursor hubspotCursor
		if err := json.Unmarshal(begin.Cursor, &cursor); err != nil || cursor.Portal != account.PortalID || len(cursor.Tables) != len(tables) {
			t.Fatalf("cursor = %s", begin.Cursor)
		}
		nonce := make([]byte, 4)
		_, _ = rand.Read(nonce)
		tag := hex.EncodeToString(nonce)
		// A contact neither merged nor seeded as merged's result, whose
		// job title the test sets and then restores.
		contact := ""
		for _, id := range ids("contacts", "id") {
			if id != account.Details.Merged.ResultID {
				contact = id
				break
			}
		}
		var before struct {
			Properties map[string]*string `json:"properties"`
		}
		api.do(t, http.MethodGet, "/crm/objects/"+hubspotVersion+"/contacts/"+contact+"?properties=jobtitle", nil, &before)
		t.Cleanup(func() {
			old := ""
			if v := before.Properties["jobtitle"]; v != nil {
				old = *v
			}
			api.do(t, http.MethodPatch, "/crm/objects/"+hubspotVersion+"/contacts/"+contact,
				map[string]any{"properties": map[string]string{"jobtitle": old}}, nil)
		})
		api.do(t, http.MethodPatch, "/crm/objects/"+hubspotVersion+"/contacts/"+contact,
			map[string]any{"properties": map[string]string{"jobtitle": "Foundry live " + tag}}, nil)
		var note, company struct {
			ID string `json:"id"`
		}
		api.do(t, http.MethodPost, "/crm/objects/"+hubspotVersion+"/notes", map[string]any{
			"properties": map[string]string{"hs_timestamp": time.Now().UTC().Format(time.RFC3339),
				"hs_note_body": "<p>Foundry live test <strong>" + tag + "</strong></p><ul><li>Renewal call booked</li></ul>"},
			"associations": []any{map[string]any{"to": map[string]string{"id": contact},
				"types": []any{map[string]any{"associationCategory": "HUBSPOT_DEFINED", "associationTypeId": 202}}}},
		}, &note)
		t.Cleanup(func() { api.do(t, http.MethodDelete, "/crm/objects/"+hubspotVersion+"/notes/"+note.ID, nil, nil) })
		api.do(t, http.MethodPost, "/crm/objects/"+hubspotVersion+"/companies", map[string]any{
			"properties": map[string]string{"name": "Foundry live " + tag, "domain": "foundry-live-" + tag + ".example.com"},
			"associations": []any{map[string]any{"to": map[string]string{"id": contact},
				"types": []any{map[string]any{"associationCategory": "HUBSPOT_DEFINED", "associationTypeId": 280}}}},
		}, &company)
		archived := false
		t.Cleanup(func() {
			if !archived {
				api.do(t, http.MethodDelete, "/crm/objects/"+hubspotVersion+"/companies/"+company.ID, nil, nil)
			}
		})
		t.Logf("updated contact %s, added note %s and company %s", contact, note.ID, company.ID)

		ch, next := changes(t, tables, begin.Cursor, func(ch *hsChanges) bool {
			return has(ch, "upsert contacts "+contact, "upsert notes "+note.ID, "upsert companies "+company.ID,
				"upsert note_contacts "+contact+"/"+note.ID, "upsert contact_companies "+company.ID+"/"+contact)
		})
		t.Logf("first change read: %d ops, resets %v", len(ch.ops), ch.resets)
		if len(ch.resets) > 0 {
			t.Errorf("resets = %v", ch.resets)
		}
		i := slices.IndexFunc(ch.puts, func(d Document) bool { return d.ExternalID == note.ID })
		if i < 0 || !strings.Contains(string(ch.puts[i].Text), "**"+tag+"**") || !strings.Contains(string(ch.puts[i].Text), "- Renewal call booked") ||
			!strings.Contains(ch.puts[i].URL, account.uiHost()+"/contacts/"+account.PortalID+"/record/0-1/"+contact) {
			t.Errorf("note document = %+v", ch.puts)
		}

		api.do(t, http.MethodDelete, "/crm/objects/"+hubspotVersion+"/companies/"+company.ID, nil, nil)
		archived = true
		ch, _ = changes(t, tables, next, func(ch *hsChanges) bool {
			return has(ch, "delete companies "+company.ID, "delete contact_companies where company_id = "+company.ID)
		})
		if slices.Contains(ch.ops, "upsert companies "+company.ID) {
			t.Errorf("the archived company was upserted: %v", ch.ops)
		}
		t.Logf("second change read: %d ops, resets %v", len(ch.ops), ch.resets)
	})

	t.Run("deletes records merged into one that changed", func(t *testing.T) {
		result := account.Details.Merged.ResultID
		if result == "" || len(account.Details.Merged.Contacts) == 0 {
			t.Skip("the account was seeded with no merged contacts")
		}
		var merged struct {
			UpdatedAt time.Time `json:"updatedAt"`
		}
		api.do(t, http.MethodGet, "/crm/objects/"+hubspotVersion+"/contacts/"+result, nil, &merged)
		since := merged.UpdatedAt.Add(-time.Second)
		if time.Since(since) > hubspotDeletedWindow-24*time.Hour {
			t.Skipf("the merged contact last changed %s, past what a change cursor follows", merged.UpdatedAt)
		}
		tables := []Table{findTable(t, d, "contacts"), findTable(t, d, "contact_companies")}
		cursor := json.RawMessage(encode(t, hubspotCursor{Portal: account.PortalID,
			Tables: map[string]time.Time{"contacts": since, "contact_companies": since}}))
		var want []string
		for _, id := range account.Details.Merged.Contacts {
			want = append(want, "delete contacts "+id, "delete contact_companies where contact_id = "+id)
		}
		want = append(want, "upsert contacts "+result)
		changes(t, tables, cursor, func(ch *hsChanges) bool { return has(ch, want...) })
	})
}
