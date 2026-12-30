package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
)

// convexKey is the fake deploy key; built here, so no scanner takes it for
// a real one.
var convexKey = "prod:" + "happy-otter-123|" + "fake-test-key-0000abcd"

// convexSyncCall is one data sync request the fake took.
type convexSyncCall struct {
	Cursor    *string        `json:"cursor"`
	Selection map[string]any `json:"selection"`
}

// convexFake is a Convex deployment: its identity, its table shapes, and a
// data sync answered by sync, which gets the cursor sent ("" for none) and
// the tables selected.
type convexFake struct {
	t       *testing.T
	info    string
	schemas string
	sync    func(cursor string, tables []string) (int, string)
	mu      sync.Mutex
	calls   []convexSyncCall
	// gets counts each GET path.
	gets map[string]int
}

func newConvexFake(t *testing.T) *convexFake {
	return &convexFake{t: t, gets: map[string]int{},
		info:    `{"kind":"cloud","teamId":1,"projectId":2,"id":3,"deploymentType":"prod"}`,
		schemas: convexSchemasFixture,
	}
}

// convexSchemasFixture is json_schemas' answer for an app with users,
// messages (each from a user) and an empty table, and a component's table.
const convexSchemasFixture = `{
  "": {
    "users": {"type":"object","additionalProperties":false,"documentCount":2,
      "properties":{"_id":{"$description":"Id(users)","type":"string"},"_creationTime":{"type":"number"},
        "name":{"type":"string"},"age":{"$description":"int64","type":"number"},
        "score":{"anyOf":[{"$description":"int64","type":"number"},{"type":"number"}]},
        "avatar":{"type":"object","$description":"base64 bytes","properties":{"$bytes":{"type":"string"}}},
        "tags":{"type":"array","items":{"type":"string"}},"admin":{"type":"boolean"},
        "nickname":{"anyOf":[{"type":"string"},{"type":"null"}]},
        "extra":{}},
      "required":["_creationTime","_id","admin","age","name","score","tags","nickname"]},
    "messages": {"type":"object","properties":{"_id":{"$description":"Id(messages)","type":"string"},
        "_creationTime":{"type":"number"},"author":{"$description":"Id(users)","type":"string"},
        "body":{"anyOf":[{"type":"string"},{"type":"number"}]},
        "ratio":{"$description":"float64","anyOf":[{"type":"number"},{"type":"object","properties":{"$float":{"type":"string"}}}]},
        "meta":{"type":"object","properties":{}},"ghost":{"$description":"Id(_storage)","type":"string"}},
      "required":["_creationTime","_id","author","body"]},
    "empty": {"type":"object","properties":{"_id":{"type":"string"},"_creationTime":{"type":"number"}},"required":["_id","_creationTime"]}
  },
  "rateLimiter": {"rateLimits": {"type":"object","properties":{}}}
}`

func (f *convexFake) serve() string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Convex "+convexKey {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"code":"BadDeployKey","message":"The provided deploy key was invalid for deployment 'happy-otter-123'."}`)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/deployment_info":
			f.gets[r.URL.Path]++
			if f.info == "" {
				http.NotFound(w, r)
				return
			}
			if strings.HasPrefix(f.info, "!") {
				status, body, _ := strings.Cut(f.info[1:], " ")
				var code int
				_, _ = fmt.Sscan(status, &code)
				w.WriteHeader(code)
				_, _ = io.WriteString(w, body)
				return
			}
			_, _ = io.WriteString(w, f.info)
		case r.Method == http.MethodGet && r.URL.Path == "/api/json_schemas":
			f.gets[r.URL.Path]++
			q := r.URL.Query()
			if q.Get("format") != "export_json" || q.Get("byComponent") != "true" || q.Get("includeExportSizes") != "true" {
				f.t.Errorf("json_schemas query = %s", r.URL.RawQuery)
			}
			if strings.HasPrefix(f.schemas, "!") {
				status, body, _ := strings.Cut(f.schemas[1:], " ")
				var code int
				_, _ = fmt.Sscan(status, &code)
				w.WriteHeader(code)
				_, _ = io.WriteString(w, body)
				return
			}
			_, _ = io.WriteString(w, f.schemas)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/data/sync":
			var call convexSyncCall
			if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
				f.t.Errorf("data sync body: %v", err)
			}
			f.calls = append(f.calls, call)
			cursor := ""
			if call.Cursor != nil {
				cursor = *call.Cursor
			}
			status, body := f.sync(cursor, convexSelected(f.t, call.Selection))
			switch status {
			case convexCutOff:
				// The answer says it is longer than it is, so the client's
				// read of it breaks off.
				w.Header().Set("Content-Length", fmt.Sprint(len(body)))
				_, _ = io.WriteString(w, body[:len(body)/2])
			case convexCutOffError:
				w.Header().Set("Content-Length", fmt.Sprint(len(body)))
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, body[:len(body)/2])
			case convexHangUp:
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					f.t.Errorf("hijack: %v", err)
					return
				}
				_ = conn.Close()
			default:
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}
		default:
			f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	f.t.Cleanup(server.Close)
	return server.URL
}

// convexCutOff, convexHangUp and convexCutOffError are statuses the fake's
// sync returns for an answer that breaks off halfway through its body, a
// connection closed unanswered, and a 503 that breaks off so.
const (
	convexCutOff      = -1
	convexHangUp      = -2
	convexCutOffError = -3
)

// convexSelected is the root tables a selection includes; it must exclude
// every other component and table.
func convexSelected(t *testing.T, selection map[string]any) []string {
	t.Helper()
	root, ok := selection[""].(map[string]any)
	if selection["_other"] != "excluded" || !ok || root["_other"] != "excluded" || len(selection) != 2 {
		t.Errorf("selection = %v", selection)
		return nil
	}
	var tables []string
	for name, v := range root {
		if name == "_other" {
			continue
		}
		if m, ok := v.(map[string]any); !ok || m["_other"] != "included" || len(m) != 1 {
			t.Errorf("selection of %s = %v", name, v)
		}
		tables = append(tables, name)
	}
	slices.Sort(tables)
	return tables
}

func (f *convexFake) syncCalls() []convexSyncCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// convexPageJSON is one data sync page.
func convexPageJSON(status, next string, truncates []string, values ...string) string {
	var ts []string
	for _, t := range truncates {
		ts = append(ts, fmt.Sprintf(`{"component":"","table":%q}`, t))
	}
	statusJSON := fmt.Sprintf(`{"type":%q}`, status)
	if status != "snapshotting" {
		statusJSON = fmt.Sprintf(`{"type":%q,"snapshotTs":42}`, status)
	}
	return fmt.Sprintf(`{"truncates":[%s],"values":[%s],"syncId":"sync1","status":%s,"pagination":{"hasMore":true,"nextCursor":%q}}`,
		strings.Join(ts, ","), strings.Join(values, ","), statusJSON, next)
}

// convexDoc is a document's revision in table; fields are its JSON fields after _id.
func convexDoc(table, id, fields string) string {
	value := fmt.Sprintf(`{"_id":%q,"_creationTime":1700000000000.5`, id)
	if fields != "" {
		value += "," + fields
	}
	return fmt.Sprintf(`{"component":"","table":%q,"ts":7,"deleted":false,"value":%s}`, table, value+"}")
}

// convexGone is a document's tombstone.
func convexGone(table, id string) string {
	return fmt.Sprintf(`{"component":"","table":%q,"ts":8,"deleted":true,"value":{"_id":%q}}`, table, id)
}

func convexCatalog(t *testing.T, url string, guard Guard) *convexKind {
	return kindOf(t, NewCatalog(Endpoints{Convex: url}, guard, S3Options{}, EventsOptions{}), "convex").(*convexKind)
}

func convexSource(t *testing.T, k *convexKind, settings string) Source {
	t.Helper()
	prepared, err := k.Prepare(Source{Settings: json.RawMessage(settings), Secret: convexKey})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Settings: prepared, Secret: convexKey}
}

func convexRows(t *testing.T, sink *rowSink) []string {
	t.Helper()
	var out []string
	for _, row := range sink.rows {
		b, _ := json.Marshal(row)
		out = append(out, string(b))
	}
	return out
}

// noConvexSecret fails when err's words carry the deploy key.
func noConvexSecret(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "fake-test-key") {
		t.Fatalf("error carries the key: %v", err)
	}
}

func TestConvexPrepare(t *testing.T) {
	k := convexCatalog(t, "", Guard{})
	ok := []struct{ settings, key, want string }{
		{`{"url":"https://happy-otter-123.convex.cloud"}`, convexKey, `{"url":"https://happy-otter-123.convex.cloud"}`},
		{`{"url":" HAPPY-OTTER-123.convex.cloud/ ","tables":[" users","users","",  "messages"]}`, " " + convexKey + "\n",
			`{"url":"https://happy-otter-123.convex.cloud","tables":["users","messages"]}`},
		// A self-hosted deployment on its own domain and port; its key names no Cloud deployment.
		{`{"url":"https://convex.example.com:8443"}`, "convex-self-hosted|0123abcd", `{"url":"https://convex.example.com:8443"}`},
		// The URL decides where a named key goes only on Convex Cloud.
		{`{"url":"https://api.example.com"}`, convexKey, `{"url":"https://api.example.com"}`},
		// Preview keys and team tokens name no deployment.
		{`{"url":"https://sad-cat-9.convex.cloud"}`, "preview:team:project|eyJ0b2tlbiI", `{"url":"https://sad-cat-9.convex.cloud"}`},
		{`{"url":"https://sad-cat-9.convex.cloud"}`, "eyJ0ZWFtVG9rZW4", `{"url":"https://sad-cat-9.convex.cloud"}`},
	}
	for _, c := range ok {
		got, err := k.Prepare(Source{Settings: json.RawMessage(c.settings), Secret: c.key})
		if err != nil || string(got) != c.want {
			t.Errorf("Prepare(%s) = (%s, %v), want %s", c.settings, got, err, c.want)
		}
	}
	bad := []struct{ settings, key, want string }{
		{`{"url":"http://happy-otter-123.convex.cloud"}`, convexKey, "HTTPS only"},
		{`{"url":"https://happy-otter-123.convex.site"}`, convexKey, "not its HTTP actions URL (.convex.site)"},
		{`{"url":"https://happy-otter-123.convex.cloud/api"}`, convexKey, "such as https://happy-otter-123.convex.cloud"},
		{`{"url":"https://happy-otter-123.convex.cloud?x=1"}`, convexKey, "such as"},
		{`{"url":"https://user:pw@happy-otter-123.convex.cloud"}`, convexKey, "such as"},
		{`{"url":""}`, convexKey, "such as"},
		{`{}`, convexKey, "such as"},
		{`{"url":"https://happy-otter-123.convex.cloud"}`, "", "enter a deploy key"},
		{`{"url":"https://happy-otter-123.convex.cloud"}`, "prod:x|has space", "enter a deploy key"},
		{`{"url":"https://happy-otter-123.convex.cloud"}`, strings.Repeat("k", convexMaxKey+1), "enter a deploy key"},
		{`{"url":"https://sad-cat-9.convex.cloud"}`, convexKey, "for deployment happy-otter-123, not sad-cat-9"},
		{`{"url":"https://sad-cat-9.convex.cloud"}`, "dev:other-dog-1|abcdefgh", "for deployment other-dog-1, not sad-cat-9"},
		{`{"url":"https://happy-otter-123.convex.cloud","api_key":"x"}`, convexKey, "takes only"},
		{`not json`, convexKey, "takes only"},
	}
	for _, c := range bad {
		_, err := k.Prepare(Source{Settings: json.RawMessage(c.settings), Secret: c.key})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Prepare(%s, %q) = %v, want %q", c.settings, c.key, err, c.want)
		}
		noConvexSecret(t, err)
	}
}

func TestConvexHintTargetCapture(t *testing.T) {
	k := convexCatalog(t, "", Guard{})
	for key, want := range map[string]string{
		convexKey:                           "prod:happy-otter-123|…abcd",
		" " + convexKey + "\n":              "prod:happy-otter-123|…abcd",
		"eyJ0ZWFtVG9rZW4xMjM0":              "…MjM0",
		"short":                             "…",
		"prod:happy-otter-123|abc":          "…|abc",
		"preview:team:project|eyJ0b2tlbiIx": "preview:team:project|…biIx",
	} {
		if got := k.Hint(key); got != want {
			t.Errorf("Hint(%q) = %q, want %q", key, got, want)
		}
	}
	target, err := k.Target(json.RawMessage(`{"url":"https://happy-otter-123.convex.cloud","tables":["users"]}`))
	if err != nil || target != "https://happy-otter-123.convex.cloud" {
		t.Fatalf("Target = (%q, %v)", target, err)
	}
	if _, err := k.Target(json.RawMessage(`[`)); err == nil {
		t.Fatal("Target read malformed settings")
	}
	if c := k.Capture(Source{Captures: []Capture{CaptureFull, CaptureCursor, CaptureEvents}}, "users"); c != CaptureEvents {
		t.Fatalf("Capture on Pro = %s", c)
	}
	if c := k.Capture(Source{Captures: []Capture{CaptureFull}}, "users"); c != CaptureFull {
		t.Fatalf("Capture on Free = %s", c)
	}
}

func TestConvexDiscover(t *testing.T) {
	f := newConvexFake(t)
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud","tables":["users","gone"]}`)
	d, err := k.Discover(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if got := tableNames(d); !slices.Equal(got, []string{"empty", "messages", "users"}) {
		t.Fatalf("tables = %v", got)
	}
	users := findTable(t, d, "users")
	if !slices.Equal(users.PrimaryKey, []string{"_id"}) || users.EstimatedRows == nil || *users.EstimatedRows != 2 || len(users.ForeignKeys) != 0 {
		t.Fatalf("users = %+v", users)
	}
	wantUsers := []Column{{Name: "_id", Type: "id"}, {Name: "_creationTime", Type: "float64"},
		{Name: "admin", Type: "boolean"}, {Name: "age", Type: "int64"}, {Name: "avatar", Type: "bytes", Nullable: true},
		{Name: "extra", Type: "any", Nullable: true}, {Name: "name", Type: "string"}, {Name: "nickname", Type: "string", Nullable: true},
		{Name: "score", Type: "float64"}, {Name: "tags", Type: "array"}}
	if !reflect.DeepEqual(users.Columns, wantUsers) {
		t.Fatalf("users columns = %+v", users.Columns)
	}
	messages := findTable(t, d, "messages")
	wantMessages := []Column{{Name: "_id", Type: "id"}, {Name: "_creationTime", Type: "float64"},
		{Name: "author", Type: "id"}, {Name: "body", Type: "any"}, {Name: "ghost", Type: "id", Nullable: true},
		{Name: "meta", Type: "object", Nullable: true}, {Name: "ratio", Type: "float64", Nullable: true}}
	if !reflect.DeepEqual(messages.Columns, wantMessages) || messages.EstimatedRows != nil {
		t.Fatalf("messages columns = %+v", messages.Columns)
	}
	// An id of a system table (_storage) is no foreign key.
	if !slices.Equal(messages.ForeignKeys, []ForeignKey{{Column: "author", ReferencedTable: "users", ReferencedColumn: "_id"}}) {
		t.Fatalf("messages foreign keys = %+v", messages.ForeignKeys)
	}
	if empty := findTable(t, d, "empty"); len(empty.Columns) != 2 {
		t.Fatalf("empty = %+v", empty)
	}
	want := []Unavailable{
		{Name: "rateLimiter/rateLimits", Reason: "a table of the rateLimiter component; Helix reads the app's own tables"},
		{Name: "gone", Reason: "the deployment has no table gone; choose the tables again"},
	}
	if !slices.Equal(d.Unavailable, want) {
		t.Fatalf("unavailable = %+v", d.Unavailable)
	}
	if len(f.syncCalls()) != 0 {
		t.Fatal("Discover ran a data sync")
	}
}

// A deployment older than deployment_info, or one that ignores byComponent,
// still lists its tables.
func TestConvexDiscoverOlderDeployment(t *testing.T) {
	f := newConvexFake(t)
	f.info = ""
	f.schemas = `{"users":{"type":"object","properties":{"_id":{"type":"string"},"name":{"type":"string"}},"required":["_id","name"]}}`
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	d, err := k.Discover(context.Background(), convexSource(t, k, `{"url":"https://convex.example.com"}`))
	if err != nil || !slices.Equal(tableNames(d), []string{"users"}) || len(d.Unavailable) != 0 {
		t.Fatalf("discover = (%v, %+v, %v)", tableNames(d), d.Unavailable, err)
	}
	// A self-hosted deployment says so.
	f.info = `{"kind":"selfHosted"}`
	if _, err := k.Discover(context.Background(), convexSource(t, k, `{"url":"https://convex.example.com"}`)); err != nil {
		t.Fatal(err)
	}
}

// A deployment that won't tell the key its identity (data:view alone), or
// is of a kind Helix doesn't know, is named by its URL, which a change
// read's cursor then carries.
func TestConvexIdentityByURL(t *testing.T) {
	for _, info := range []string{
		`!403 {"code":"OperationNotPermitted","message":"You do not have permission to perform this operation."}`,
		`!403 {"code":"Forbidden","message":"no"}`,
		`{"kind":"local"}`,
		`{"kind":"cloud","teamId":1}`,
		`{"hello":"world"}`,
	} {
		f := newConvexFake(t)
		f.info = info
		f.sync = func(string, []string) (int, string) {
			return http.StatusOK, convexPageJSON("upToDate", "s1", nil, convexDoc("users", "u1", ""))
		}
		k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
		src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
		if _, err := k.Discover(context.Background(), src); err != nil {
			t.Fatalf("Discover with %s: %v", info, err)
		}
		start, err := k.Start(context.Background(), src, []Table{{Name: "users"}})
		if err != nil {
			t.Fatalf("Start with %s: %v", info, err)
		}
		start.Close()
		if want := `{"deployment":"url:https://happy-otter-123.convex.cloud","tables":["users"],"cursor":"s1"}`; string(start.Cursor) != want {
			t.Fatalf("cursor with %s = %s", info, start.Cursor)
		}
	}
}

func TestConvexDiscoverRefusals(t *testing.T) {
	for _, c := range []struct {
		name, info, schemas string
		key                 string
		want                string
		auth                bool
	}{
		{name: "a rejected key", key: "prod:happy-otter-123|wrong-key-0000", want: "Convex rejected the deploy key", auth: true},
		{name: "a key that may not read data", schemas: `!403 {"code":"OperationNotPermitted","message":"You do not have permission to perform this operation (deployment:data:view)."}`,
			want: "make one with the deployment:data:view permission"},
		{name: "no streaming export", schemas: `!403 {"code":"StreamingExportNotEnabled","message":"Streaming export is not available on your current subscription."}`,
			want: "on its Pro plan only"},
		{name: "an unauthenticated answer", schemas: `!401 {"code":"Unauthenticated","message":"no"}`, want: "Convex rejected the deploy key", auth: true},
		{name: "a legacy admin key", schemas: `!401 {"code":"LegacyAdminKeyDisabled","message":"disabled"}`, want: "Convex rejected the deploy key", auth: true},
		{name: "no deployment API", schemas: `!404 not found`, want: "no Convex deployment API answered at https://happy-otter-123.convex.cloud"},
		{name: "no tables", schemas: `{"":{}}`, want: "has no tables of its own yet"},
		{name: "only components", schemas: `{"auth":{"sessions":{"type":"object"}}}`, want: "has no tables of its own yet"},
		{name: "a broken listing", schemas: `{"":[1]}`, want: "table shapes couldn't be read"},
		{name: "a broken identity", info: `<html>`, want: "doesn't answer as a Convex deployment"},
		{name: "a null identity", info: `null`, want: "doesn't answer as a Convex deployment"},
		{name: "a key the identity rejects", info: `!403 {"code":"BadDeployKey","message":"invalid"}`, want: "Convex rejected the deploy key", auth: true},
		{name: "a refused request", schemas: `!400 {"code":"BadFormat","message":"format param must be one of"}`, want: "refused a request (format param must be one of)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newConvexFake(t)
			if c.info != "" {
				f.info = c.info
			}
			if c.schemas != "" {
				f.schemas = c.schemas
			}
			k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
			src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
			if c.key != "" {
				src.Secret = c.key
			}
			_, err := k.Discover(context.Background(), src)
			var refusedErr *RefusedError
			var authErr *AuthError
			if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, c.want) || errors.As(err, &authErr) != c.auth {
				t.Fatalf("Discover = %v, want %q (auth %v)", err, c.want, c.auth)
			}
			noConvexSecret(t, err)
		})
	}
}

// Every deployment is dialed through the guard: one on a private address
// is refused before the key is sent.
func TestConvexDiscoverPrivateAddress(t *testing.T) {
	f := newConvexFake(t)
	k := convexCatalog(t, f.serve(), Guard{})
	_, err := k.Discover(context.Background(), convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`))
	var invalidErr *InvalidError
	if !errors.As(err, &invalidErr) || !strings.Contains(err.Error(), "not on the public internet") {
		t.Fatalf("Discover = %v", err)
	}
	if f.gets["/api/v1/deployment_info"] != 0 {
		t.Fatal("the private deployment was reached")
	}
}

func TestConvexType(t *testing.T) {
	for raw, want := range map[string]string{
		`{"type":"string"}`:                                      "string false",
		`{"$description":"Id(users)","type":"string"}`:           "id users false",
		`{"$description":"int64","type":"number"}`:               "int64 false",
		`{"type":"number"}`:                                      "float64 false",
		`{"$description":"float64","anyOf":[{"type":"number"}]}`: "float64 false",
		`{"type":"boolean"}`:                                     "boolean false",
		`{"type":"object","$description":"base64 bytes"}`:        "bytes false",
		`{"type":"object","properties":{}}`:                      "object false",
		`{"type":"array","items":{}}`:                            "array false",
		`{"type":"null"}`:                                        "null true",
		`{}`:                                                     "any true",
		`false`:                                                  "any true",
		`{"anyOf":[{"type":"null"}]}`:                            "null true",
		`{"anyOf":[{"$description":"Id(users)","type":"string"},{"type":"null"}]}`:               "id users true",
		`{"anyOf":[{"$description":"int64","type":"number"},{"type":"number"},{"type":"null"}]}`: "float64 true",
		`{"anyOf":[{"type":"string"},{"type":"boolean"}]}`:                                       "any false",
		`{"anyOf":[{"type":"string"},{"type":"string"}]}`:                                        "string false",
	} {
		typ, ref, nullable := convexType(json.RawMessage(raw))
		got := typ
		if ref != "" {
			got += " " + ref
		}
		if got += fmt.Sprint(" ", nullable); got != want {
			t.Errorf("convexType(%s) = %q, want %q", raw, got, want)
		}
	}
}

// A full read of one table runs a data sync of it alone from no cursor,
// through snapshotting and stale pages until one is up to date. A document
// sent again at a newer revision keeps that one, a tombstone drops it, and
// a truncate drops everything the read held of its table before it.
func TestConvexSync(t *testing.T) {
	f := newConvexFake(t)
	f.sync = func(cursor string, tables []string) (int, string) {
		if !slices.Equal(tables, []string{"users"}) {
			t.Errorf("tables = %v", tables)
		}
		switch cursor {
		case "":
			return http.StatusOK, convexPageJSON("snapshotting", "c1", []string{"users"},
				convexDoc("users", "u1", `"name":"Ada"`), convexDoc("users", "u2", `"name":"Bea"`), convexDoc("users", "u0", `"name":"Old"`))
		case "c1":
			// The whole table again (an import replaced it), then its documents.
			return http.StatusOK, convexPageJSON("snapshotting", "c2", []string{"users"},
				convexDoc("users", "u1", `"name":"Ada"`), convexDoc("users", "u2", `"name":"Bea"`), convexDoc("users", "u3", `"name":"Cy"`))
		case "c2":
			return http.StatusOK, convexPageJSON("stale", "c3", nil,
				convexDoc("users", "u1", `"name":"Ada L."`), convexGone("users", "u2"), convexGone("users", "nobody"))
		case "c3":
			return http.StatusOK, convexPageJSON("upToDate", "c4", nil, convexDoc("users", "u4", `"name":"Di","n":{"$float":"AAAAAAAA+H8="}`))
		}
		t.Errorf("cursor %q", cursor)
		return http.StatusBadRequest, `{}`
	}
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
	sink := &rowSink{}
	table := Table{Name: "users", PrimaryKey: []string{"_id"}}
	got, err := k.Sync(context.Background(), src, table, sink)
	if err != nil || got.Name != "users" {
		t.Fatalf("Sync = (%+v, %v)", got, err)
	}
	want := []string{
		`{"_creationTime":1700000000000.5,"_id":"u3","name":"Cy"}`,
		`{"_creationTime":1700000000000.5,"_id":"u1","name":"Ada L."}`,
		`{"_creationTime":1700000000000.5,"_id":"u4","n":{"$float":"AAAAAAAA+H8="},"name":"Di"}`,
	}
	if rows := convexRows(t, sink); !slices.Equal(rows, want) {
		t.Fatalf("rows = %v", rows)
	}
	calls := f.syncCalls()
	if len(calls) != 4 || calls[0].Cursor != nil || *calls[3].Cursor != "c3" {
		t.Fatalf("calls = %+v", calls)
	}
}

// Start reads every followed table in one data sync and binds the read to
// its Source, so the full read after it reads nothing more; its cursor
// starts the change read, which writes upserts and deletes in Convex's
// order, Resets a table a page truncates and skips its values, and returns
// the cursor after an up-to-date page.
func TestConvexStartAndChanges(t *testing.T) {
	f := newConvexFake(t)
	f.sync = func(cursor string, tables []string) (int, string) {
		switch cursor {
		case "":
			if !slices.Equal(tables, []string{"messages", "users"}) {
				t.Errorf("start tables = %v", tables)
			}
			return http.StatusOK, convexPageJSON("upToDate", "s1", []string{"messages", "users"},
				convexDoc("users", "u1", `"name":"Ada"`), convexDoc("messages", "m1", `"author":"u1","body":"hi"`),
				`{"component":"rateLimiter","table":"users","ts":1,"deleted":false,"value":{"_id":"x"}}`)
		case "s1":
			return http.StatusOK, convexPageJSON("stale", "s2", nil,
				convexDoc("users", "u2", `"name":"Bea"`), convexGone("users", "u1"), convexDoc("users", "u2", `"name":"Bea B."`))
		case "s2":
			return http.StatusOK, convexPageJSON("upToDate", "s3", []string{"messages"},
				convexDoc("messages", "m2", `"body":"again"`), convexDoc("users", "u3", `"name":"Cy"`))
		}
		t.Errorf("cursor %q", cursor)
		return http.StatusBadRequest, `{}`
	}
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
	src.Captures = []Capture{CaptureFull, CaptureEvents}
	tables := []Table{{Name: "users", PrimaryKey: []string{"_id"}}, {Name: "messages", PrimaryKey: []string{"_id"}}}
	start, err := k.Start(context.Background(), src, tables)
	if err != nil {
		t.Fatal(err)
	}
	if string(start.Cursor) != `{"deployment":"cloud:1:2:3","tables":["messages","users"],"cursor":"s1"}` || start.Source == nil || start.Close == nil {
		t.Fatalf("start = %s %+v", start.Cursor, start)
	}
	for name, want := range map[string]string{
		"users":    `{"_creationTime":1700000000000.5,"_id":"u1","name":"Ada"}`,
		"messages": `{"_creationTime":1700000000000.5,"_id":"m1","author":"u1","body":"hi"}`,
	} {
		sink := &rowSink{}
		if _, err := k.Sync(context.Background(), *start.Source, Table{Name: name}, sink); err != nil {
			t.Fatal(err)
		}
		if rows := convexRows(t, sink); !slices.Equal(rows, []string{want}) {
			t.Fatalf("%s rows = %v", name, rows)
		}
	}
	if n := len(f.syncCalls()); n != 1 {
		t.Fatalf("the bound full read ran %d data syncs", n)
	}
	start.Close()

	w := &convexChanges{}
	next, err := k.Changes(context.Background(), src, tables, start.Cursor, w)
	if err != nil {
		t.Fatal(err)
	}
	if string(next) != `{"deployment":"cloud:1:2:3","tables":["messages","users"],"cursor":"s3"}` {
		t.Fatalf("next = %s", next)
	}
	wantOps := []string{"upsert users u2", "delete users u1", "upsert users u2", "upsert users u3"}
	if !slices.Equal(w.ops, wantOps) || !slices.Equal(w.resets, []string{"messages"}) {
		t.Fatalf("ops = %v, resets = %v", w.ops, w.resets)
	}
	calls := f.syncCalls()
	if *calls[1].Cursor != "s1" || *calls[2].Cursor != "s2" {
		t.Fatalf("calls = %+v", calls)
	}
}

// convexChanges records a change read's writes.
type convexChanges struct {
	noDocuments
	ops    []string
	resets []string
}

func (c *convexChanges) Upsert(table string, row map[string]any) error {
	return fmt.Errorf("unexpected decoded upsert to %s", table)
}

func (c *convexChanges) UpsertJSON(table string, row []byte) error {
	var doc struct {
		ID string `json:"_id"`
	}
	if err := json.Unmarshal(row, &doc); err != nil {
		return err
	}
	c.ops = append(c.ops, "upsert "+table+" "+doc.ID)
	return nil
}

func (c *convexChanges) Delete(table string, key map[string]any) error {
	if len(key) != 1 {
		return fmt.Errorf("delete key %v", key)
	}
	c.ops = append(c.ops, fmt.Sprintf("delete %s %v", table, key["_id"]))
	return nil
}

func (c *convexChanges) DeleteWhere(table, column string, _ any) error {
	return fmt.Errorf("unexpected delete where %s.%s", table, column)
}

func (c *convexChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

// A table the cursor didn't select is selected now and Reset: the stream
// starts it from scratch, so its values are the syncer's full read's.
func TestConvexChangesNewTable(t *testing.T) {
	f := newConvexFake(t)
	f.sync = func(cursor string, tables []string) (int, string) {
		if cursor != "s1" || !slices.Equal(tables, []string{"messages", "users"}) {
			t.Errorf("cursor %q, tables %v", cursor, tables)
		}
		return http.StatusOK, convexPageJSON("upToDate", "s2", []string{"messages"},
			convexDoc("messages", "m1", ""), convexDoc("users", "u1", ""))
	}
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
	w := &convexChanges{}
	next, err := k.Changes(context.Background(), src, []Table{{Name: "users"}, {Name: "messages"}},
		json.RawMessage(`{"deployment":"cloud:1:2:3","tables":["users"],"cursor":"s1"}`), w)
	if err != nil || string(next) != `{"deployment":"cloud:1:2:3","tables":["messages","users"],"cursor":"s2"}` {
		t.Fatalf("Changes = (%s, %v)", next, err)
	}
	if !slices.Equal(w.ops, []string{"upsert users u1"}) || !slices.Equal(w.resets, []string{"messages"}) {
		t.Fatalf("ops = %v, resets = %v", w.ops, w.resets)
	}
}

// A cursor that can't be read, of another deployment, or one Convex no
// longer resumes asks for a full read.
func TestConvexChangesExpire(t *testing.T) {
	f := newConvexFake(t)
	f.sync = func(cursor string, _ []string) (int, string) {
		switch cursor {
		case "invalid":
			return http.StatusBadRequest, `{"code":"InvalidDataSyncCursor","message":"Could not parse the data sync cursor"}`
		case "unknown":
			// Words Convex hasn't documented still end the cursor.
			return http.StatusBadRequest, `{"code":"SomethingNew","message":"no"}`
		case "gone":
			return http.StatusGone, `not json`
		}
		return http.StatusBadRequest, `{"code":"DataSyncCursorExpired","message":"The cursor is outside the deployment's data retention window"}`
	}
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
	tables := []Table{{Name: "users"}}
	for _, cursor := range []string{
		`not json`, `{"deployment":"cloud:1:2:3","tables":["users"]}`,
		`{"deployment":"cloud:9:9:9","tables":["users"],"cursor":"s1"}`,
		`{"deployment":"cloud:1:2:3","tables":["users"],"cursor":"old"}`,
		`{"deployment":"cloud:1:2:3","tables":["users"],"cursor":"invalid"}`,
		`{"deployment":"cloud:1:2:3","tables":["users"],"cursor":"unknown"}`,
		`{"deployment":"cloud:1:2:3","tables":["users"],"cursor":"gone"}`,
	} {
		if _, err := k.Changes(context.Background(), src, tables, json.RawMessage(cursor), &convexChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Errorf("Changes(%s) = %v", cursor, err)
		}
	}
	if n := len(f.syncCalls()); n != 4 {
		t.Fatalf("data syncs = %d, want only the four cursors of this deployment", n)
	}
}

// A cursor's request refused for the key, its permission, or a rate limit
// is no expired cursor: a full read would be refused the same.
func TestConvexChangesRefusedNotExpired(t *testing.T) {
	noBackoff(t)
	for _, c := range []struct {
		answer string
		auth   bool
	}{
		{answer: `401 {"code":"Unauthenticated","message":"bad"}`, auth: true},
		{answer: `400 {"code":"BadDeployKey","message":"bad"}`, auth: true},
		{answer: `403 {"code":"OperationNotPermitted","message":"no"}`},
		{answer: `403 {"code":"StreamingExportNotEnabled","message":"upgrade"}`},
		{answer: `429 {"code":"RateLimited","message":"slow down"}`},
	} {
		f := newConvexFake(t)
		f.sync = func(string, []string) (int, string) {
			status, body, _ := strings.Cut(c.answer, " ")
			var code int
			_, _ = fmt.Sscan(status, &code)
			return code, body
		}
		k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
		src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
		_, err := k.Changes(context.Background(), src, []Table{{Name: "users"}},
			json.RawMessage(`{"deployment":"cloud:1:2:3","tables":["users"],"cursor":"s1"}`), &convexChanges{})
		var refusedErr *RefusedError
		var authErr *AuthError
		if errors.Is(err, ErrCursorExpired) || !errors.As(err, &refusedErr) || errors.As(err, &authErr) != c.auth {
			t.Fatalf("Changes with %s = %v", c.answer, err)
		}
	}
}

// A rate limit and a server error are retried; a rejected key is not, and
// is an AuthError; a page that breaks off, has no cursor or no known status
// is refused, and nothing of it is applied.
func TestConvexPageRetriesAndRefusals(t *testing.T) {
	noBackoff(t)
	for _, c := range []struct {
		name    string
		answers []string // "status body"
		want    string
		auth    bool
	}{
		{name: "a rate limit", answers: []string{`429 {"code":"RateLimited","message":"slow down"}`, "200 " + convexPageJSON("upToDate", "n", nil, convexDoc("users", "u1", ""))}},
		{name: "a server error", answers: []string{`503 {"code":"Overloaded","message":"busy"}`, "200 " + convexPageJSON("upToDate", "n", nil, convexDoc("users", "u1", ""))}},
		{name: "a rejected key", answers: []string{`401 {"code":"Unauthenticated","message":"bad"}`}, want: "Convex rejected the deploy key", auth: true},
		{name: "no streaming export", answers: []string{`403 {"code":"StreamingExportNotEnabled","message":"upgrade"}`}, want: "on its Pro plan only"},
		{name: "a page that breaks off", answers: []string{`200 {"truncates":[],"values":[{"component":"","table":"users","ts":1,"deleted":false,"value":{"_id":"u1"}},`}, want: "couldn't be read"},
		{name: "a page without a cursor", answers: []string{`200 {"truncates":[],"values":[],"status":{"type":"upToDate"},"pagination":{"hasMore":true,"nextCursor":null}}`}, want: "couldn't be read"},
		{name: "a page of an unknown status", answers: []string{`200 {"truncates":[],"values":[],"status":{"type":"done"},"pagination":{"hasMore":true,"nextCursor":"n"}}`}, want: "couldn't be read"},
		{name: "a value without an id", answers: []string{"200 " + convexPageJSON("upToDate", "n", nil, `{"component":"","table":"users","ts":1,"deleted":false,"value":{"name":"x"}}`)}, want: "without its _id"},
		{name: "values that are no list", answers: []string{`200 {"values":{}}`}, want: "couldn't be read"},
		{name: "a page that is no object", answers: []string{`200 []`}, want: "couldn't be read"},
		{name: "a refused request", answers: []string{`400 {"code":"BadSelection","message":"no such component"}`}, want: "refused a request (no such component)"},
		{name: "an answer that breaks off", answers: []string{"-1 " + convexPageJSON("upToDate", "n", nil, convexDoc("users", "u1", "")),
			"200 " + convexPageJSON("upToDate", "n", nil, convexDoc("users", "u1", ""))}},
		{name: "a connection closed unanswered", answers: []string{"-2 ", "200 " + convexPageJSON("upToDate", "n", nil, convexDoc("users", "u1", ""))}},
		{name: "a server error that breaks off", answers: []string{`-3 {"code":"Overloaded","message":"busy"}`, "200 " + convexPageJSON("upToDate", "n", nil, convexDoc("users", "u1", ""))}},
		{name: "server errors that keep breaking off", answers: []string{`-3 {"code":"Overloaded","message":"busy"}`}, want: "could not reach the Convex deployment"},
		{name: "answers that keep breaking off", answers: []string{"-1 " + convexPageJSON("upToDate", "n", nil, convexDoc("users", "u1", ""))},
			want: "couldn't be read"},
		{name: "connections that keep closing", answers: []string{"-2 "}, want: "could not reach the Convex deployment"},
		{name: "rate limits that don't lift", answers: slices.Repeat([]string{`429 {"code":"RateLimited","message":"slow down"}`}, maxRetries+1), want: "limited Helix's requests"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newConvexFake(t)
			n := 0
			f.sync = func(string, []string) (int, string) {
				answer := c.answers[min(n, len(c.answers)-1)]
				n++
				status, body, _ := strings.Cut(answer, " ")
				var code int
				_, _ = fmt.Sscan(status, &code)
				return code, body
			}
			k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
			src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
			sink := &rowSink{}
			_, err := k.Sync(context.Background(), src, Table{Name: "users"}, sink)
			if c.want == "" {
				if err != nil || len(sink.rows) != 1 || n != 2 {
					t.Fatalf("Sync = %v, rows %d, requests %d", err, len(sink.rows), n)
				}
				return
			}
			var refusedErr *RefusedError
			var authErr *AuthError
			if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, c.want) || errors.As(err, &authErr) != c.auth || len(sink.rows) != 0 {
				t.Fatalf("Sync = %v, rows %d; want %q (auth %v)", err, len(sink.rows), c.want, c.auth)
			}
			noConvexSecret(t, err)
		})
	}
}

// A data sync that never reaches upToDate stops at convexMaxPages.
func TestConvexSyncNeverUpToDate(t *testing.T) {
	f := newConvexFake(t)
	n := 0
	f.sync = func(string, []string) (int, string) {
		n++
		return http.StatusOK, convexPageJSON("stale", fmt.Sprint("c", n), nil)
	}
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	saved := convexMaxPages
	convexMaxPages = 3
	t.Cleanup(func() { convexMaxPages = saved })
	_, err := k.Sync(context.Background(), convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`), Table{Name: "users"}, &rowSink{})
	if err == nil || !strings.Contains(err.Error(), "wasn't up to date after 3 pages") || n != 3 {
		t.Fatalf("Sync = %v after %d pages", err, n)
	}
}

// A table with more documents than a table may hold is over the row limit,
// whatever revisions of the ones it holds arrive, without a limit set
// (the defaults) as with one.
func TestConvexSyncTooManyDocuments(t *testing.T) {
	saved := convexDefaultLimits
	convexDefaultLimits.MaxRows = 2
	t.Cleanup(func() { convexDefaultLimits = saved })
	f := newConvexFake(t)
	f.sync = func(cursor string, _ []string) (int, string) {
		if cursor == "" {
			return http.StatusOK, convexPageJSON("stale", "c1", nil,
				convexDoc("users", "u1", ""), convexDoc("users", "u2", ""), convexDoc("users", "u2", `"v":2`), convexGone("users", "u1"))
		}
		return http.StatusOK, convexPageJSON("upToDate", "c2", nil, convexDoc("users", "u3", ""), convexDoc("users", "u4", ""))
	}
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
	sink := &rowSink{}
	if _, err := k.Sync(context.Background(), src, Table{Name: "users"}, sink); !errors.Is(err, snapshot.ErrRowLimit) || len(sink.rows) != 0 {
		t.Fatalf("Sync = %v, rows %d", err, len(sink.rows))
	}
	src.Limits = Limits{MaxRows: 3, MaxBytes: 1 << 20}
	if _, err := k.Sync(context.Background(), src, Table{Name: "users"}, sink); err != nil || len(sink.rows) != 3 {
		t.Fatalf("Sync with a limit of 3 = %v, rows %d", err, len(sink.rows))
	}
}

// A table past a limit in Start's read fails alone, in its Sync: the
// others are written from the one data sync, and a truncate of the table
// over its limit gives it another chance. A table that would take the read
// past them is let go and read alone, from a data sync of its own.
func TestConvexStartLimits(t *testing.T) {
	f := newConvexFake(t)
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
	src.Captures = []Capture{CaptureFull, CaptureEvents}
	// A table holds 2 documents and 200 bytes; its spool twice that.
	src.Limits = Limits{MaxRows: 2, MaxBytes: 200, TempDir: t.TempDir()}
	f.sync = func(cursor string, tables []string) (int, string) {
		switch {
		case cursor == "" && len(tables) == 5:
			// users goes over 2 documents, big over 400 bytes, and renewed
			// over 2 documents, until Convex replaces it whole.
			return http.StatusOK, convexPageJSON("stale", "s1", nil,
				convexDoc("users", "u1", ""), convexDoc("users", "u2", ""), convexDoc("users", "u3", ""),
				convexDoc("big", "b1", `"blob":"`+strings.Repeat("x", 400)+`"`),
				convexDoc("renewed", "r0", ""), convexDoc("renewed", "r00", ""), convexDoc("renewed", "r000", ""))
		case cursor == "s1":
			// channels takes the read past 2 documents, so it is let go.
			return http.StatusOK, convexPageJSON("upToDate", "s2", []string{"renewed"},
				convexDoc("renewed", "r1", ""), convexDoc("messages", "m1", ""), convexDoc("channels", "c1", ""),
				convexGone("messages", "m1"), convexDoc("messages", "m2", ""))
		case cursor == "" && slices.Equal(tables, []string{"channels"}):
			return http.StatusOK, convexPageJSON("upToDate", "x1", nil, convexDoc("channels", "c1", ""), convexDoc("channels", "c2", ""))
		}
		t.Errorf("cursor %q, tables %v", cursor, tables)
		return http.StatusBadRequest, `{}`
	}
	start, err := k.Start(context.Background(), src, []Table{{Name: "users"}, {Name: "big"}, {Name: "messages"}, {Name: "renewed"}, {Name: "channels"}})
	if err != nil {
		t.Fatal(err)
	}
	if entries, _ := filepath.Glob(filepath.Join(src.Limits.TempDir, "foundry-convex-*")); len(entries) != 1 {
		t.Fatalf("the read's files in its TempDir = %v", entries)
	}
	for name, want := range map[string]error{"users": snapshot.ErrRowLimit, "big": snapshot.ErrByteLimit} {
		if _, err := k.Sync(context.Background(), *start.Source, Table{Name: name}, &rowSink{}); !errors.Is(err, want) {
			t.Fatalf("Sync %s = %v, want %v", name, err, want)
		}
	}
	if n := len(f.syncCalls()); n != 2 {
		t.Fatalf("the read ran %d data sync requests, want 2", n)
	}
	for name, want := range map[string][]string{
		"renewed":  {`{"_creationTime":1700000000000.5,"_id":"r1"}`},
		"messages": {`{"_creationTime":1700000000000.5,"_id":"m2"}`},
		"channels": {`{"_creationTime":1700000000000.5,"_id":"c1"}`, `{"_creationTime":1700000000000.5,"_id":"c2"}`},
	} {
		sink := &rowSink{}
		if _, err := k.Sync(context.Background(), *start.Source, Table{Name: name}, sink); err != nil {
			t.Fatalf("Sync %s: %v", name, err)
		}
		if rows := convexRows(t, sink); !slices.Equal(rows, want) {
			t.Fatalf("%s rows = %v", name, rows)
		}
	}
	calls := f.syncCalls()
	if len(calls) != 3 || calls[2].Cursor != nil {
		t.Fatalf("calls = %+v, want channels read alone after the read", calls)
	}
	start.Close()
	if entries, _ := os.ReadDir(src.Limits.TempDir); len(entries) != 0 {
		t.Fatalf("Close left %v", entries)
	}
}

// A Start whose data sync is refused holds nothing and says why; a canceled
// read is the context's error, not a refusal.
func TestConvexStartRefused(t *testing.T) {
	f := newConvexFake(t)
	f.sync = func(string, []string) (int, string) {
		return http.StatusForbidden, `{"code":"StreamingExportNotEnabled","message":"upgrade"}`
	}
	k := convexCatalog(t, f.serve(), Guard{AllowPrivate: true})
	src := convexSource(t, k, `{"url":"https://happy-otter-123.convex.cloud"}`)
	var refusedErr *RefusedError
	if _, err := k.Start(context.Background(), src, []Table{{Name: "users"}}); !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "Pro plan only") {
		t.Fatalf("Start = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := k.Start(ctx, src, []Table{{Name: "users"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start canceled = %v", err)
	}
	if _, err := k.Start(context.Background(), Source{Settings: json.RawMessage(`{}`), Secret: convexKey}, nil); err == nil {
		t.Fatal("Start read settings without a URL")
	}
}
