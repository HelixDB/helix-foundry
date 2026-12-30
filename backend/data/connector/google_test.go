package connector

import (
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/helixdb/helix-foundry/backend/data/transcript"
)

const googleSubject = "ada@acme.com"

var googleSettings = json.RawMessage(`{"subject":"ada@acme.com","event_days":90}`)

// googleTestKey is a service account's JSON key, made once for the tests,
// and its private key, whose public half checks what the kind signs.
var googleTestKey = sync.OnceValues(func() (string, *rsa.PrivateKey) {
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		panic(err)
	}
	key, err := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "acme-foundry", "private_key_id": "5c1e0d9f8a7b6c5d4e3f1a2b",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "foundry@acme.iam.gserviceaccount.com", "client_id": "104593021840982370921",
		"token_uri": "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		panic(err)
	}
	return string(key), private
})

func googleSource() Source {
	key, _ := googleTestKey()
	return Source{Secret: key, Settings: googleSettings}
}

// googleWorkspace plays Google for a test. Its token endpoint checks each
// assertion's signature and claims, then answers tokens[scope] when set,
// else a token for the scope. Every API request must carry the token of
// its API's scope; routes answer them by path.
type googleWorkspace struct {
	// subject is the user each assertion must act as: googleSubject unless set.
	subject string
	tokens  map[string]func() (int, string)
	routes  map[string]func(*http.Request) (int, string)

	mu        sync.Mutex
	exchanged []string // the scopes of the token requests
	asked     []string // the API requests, as path?query
	// looked are the folders looked up for folder paths that no route
	// answers: Drive's My Drive folder, "root" (as googleMyDrive), and any
	// other, which Drive doesn't show the user (404). Neither is in asked.
	looked []string
}

// googleMyDrive is My Drive's own folder, as Drive shows it by "root".
const googleMyDrive = `{"id":"myroot","name":"My Drive"}`

// googleAt serves w and returns the google kind reading from it, unpaced. A
// status of 0 is no answer: the connection closes.
func googleAt(t *testing.T, w *googleWorkspace) *googleKind {
	t.Helper()
	saved := googleInterval
	googleInterval = 0
	t.Cleanup(func() { googleInterval = saved })
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		status, body := w.serve(t, r)
		if status == 0 {
			conn, _, err := rw.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		rw.WriteHeader(status)
		_, _ = rw.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return kindOf(t, NewCatalog(Endpoints{Google: server.URL, GoogleToken: server.URL + "/token"}, Guard{}, S3Options{}, EventsOptions{}),
		"google").(*googleKind)
}

func (w *googleWorkspace) serve(t *testing.T, r *http.Request) (int, string) {
	if r.URL.Path == "/token" {
		return w.exchange(t, r, "http://"+r.Host+"/token")
	}
	scope := map[string]string{"admin": googleDirectory.scope, "drive": googleDrive.scope, "calendar": googleCalendar.scope}[strings.Split(r.URL.Path, "/")[1]]
	if got := r.Header.Get("Authorization"); got != "Bearer token for "+scope {
		t.Errorf("%s: Authorization = %q", r.URL.Path, got)
	}
	w.mu.Lock()
	handler, ok := w.routes[r.URL.Path]
	if id, lookup := strings.CutPrefix(r.URL.Path, "/drive/v3/files/"); !ok && lookup && !strings.Contains(id, "/") &&
		(id == "root" && r.URL.Query().Get("fields") == "id,name" || r.URL.Query().Get("fields") == "id,name,mimeType,parents") {
		w.looked = append(w.looked, id)
		w.mu.Unlock()
		if id == "root" {
			return http.StatusOK, googleMyDrive
		}
		return googleFailure(http.StatusNotFound, "File not found: "+id, "notFound")(r)
	}
	w.asked = append(w.asked, r.URL.Path+"?"+r.URL.RawQuery)
	w.mu.Unlock()
	if !ok {
		t.Errorf("unexpected request %s", r.URL)
		return http.StatusNotFound, `{}`
	}
	return handler(r)
}

// exchange checks a token request as Google does: a JWT bearer grant whose
// assertion the key signed, from the key's service account acting as the
// settings' user, for this endpoint.
func (w *googleWorkspace) exchange(t *testing.T, r *http.Request, tokenURL string) (int, string) {
	_, private := googleTestKey()
	if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
		t.Errorf("token request = %v, %v", r.PostForm, err)
	}
	parts := strings.Split(r.PostForm.Get("assertion"), ".")
	if len(parts) != 3 {
		t.Errorf("assertion = %q", r.PostForm.Get("assertion"))
		return http.StatusBadRequest, `{"error":"invalid_request"}`
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if err := rsa.VerifyPKCS1v15(&private.PublicKey, crypto.SHA256, digest[:], signature); err != nil {
		t.Errorf("assertion signature: %v", err)
	}
	type header struct{ Alg, Typ, Kid string }
	var (
		h      header
		claims struct {
			Iss, Sub, Scope, Aud string
			Iat, Exp             int64
		}
	)
	for i, into := range []any{&h, &claims} {
		raw, _ := base64.RawURLEncoding.DecodeString(parts[i])
		if err := json.Unmarshal(raw, into); err != nil {
			t.Errorf("assertion part %d: %v", i, err)
		}
	}
	if h != (header{"RS256", "JWT", "5c1e0d9f8a7b6c5d4e3f1a2b"}) || claims.Iss != "foundry@acme.iam.gserviceaccount.com" ||
		claims.Sub != cmp.Or(w.subject, googleSubject) || claims.Aud != tokenURL || claims.Exp-claims.Iat != 3600 {
		t.Errorf("assertion header = %+v, claims = %+v", h, claims)
	}
	w.mu.Lock()
	w.exchanged = append(w.exchanged, claims.Scope)
	answer := w.tokens[claims.Scope]
	w.mu.Unlock()
	if answer != nil {
		return answer()
	}
	return http.StatusOK, fmt.Sprintf(`{"access_token":%q,"token_type":"Bearer","expires_in":3599}`, "token for "+claims.Scope)
}

// exchanges counts the token requests of scope.
func (w *googleWorkspace) exchanges(scope string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(w.exchanged), func(s string) bool { return s != scope }))
}

// requested are the API requests whose path?query starts with prefix.
func (w *googleWorkspace) requested(prefix string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(w.asked), func(asked string) bool { return !strings.HasPrefix(asked, prefix) })
}

// googleProbed are routes answering each API's probe with an empty page.
func googleProbed(t *testing.T) map[string]func(*http.Request) (int, string) {
	probe := func(api googleAPI, page string) func(*http.Request) (int, string) {
		return func(r *http.Request) (int, string) {
			if got := r.URL.Path + "?" + r.URL.RawQuery; got != api.probe {
				t.Errorf("probe %s, want %s", got, api.probe)
			}
			return http.StatusOK, page
		}
	}
	return map[string]func(*http.Request) (int, string){
		"/admin/directory/v1/users":          probe(googleDirectory, `{"kind":"admin#directory#users"}`),
		"/drive/v3/files":                    probe(googleDrive, `{"files":[]}`),
		"/calendar/v3/users/me/calendarList": probe(googleCalendar, `{"kind":"calendar#calendarList","items":[]}`),
	}
}

// googleFailure answers with a Google API's error of status, its reason in errors[].
func googleFailure(status int, message, reason string) func(*http.Request) (int, string) {
	return func(*http.Request) (int, string) {
		return status, fmt.Sprintf(`{"error":{"code":%d,"message":%q,"errors":[{"message":%q,"domain":"global","reason":%q}]}}`,
			status, message, message, reason)
	}
}

// refusalOf is err's message for the customer when it is a refusal.
func refusalOf(err error) string {
	var refusedErr *RefusedError
	if !errors.As(err, &refusedErr) {
		return ""
	}
	return refusedErr.Message
}

func TestGoogleConnector(t *testing.T) {
	ctx := context.Background()
	key, private := googleTestKey()
	kind := kindOf(t, catalogFor("http://unused"), "google")
	t.Run("rejects what is not a service account's JSON key", func(t *testing.T) {
		with := func(field, value string) string {
			var fields map[string]string
			_ = json.Unmarshal([]byte(key), &fields)
			fields[field] = value
			out, _ := json.Marshal(fields)
			return string(out)
		}
		ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		ecDER, _ := x509.MarshalPKCS8PrivateKey(ec)
		for name, secret := range map[string]string{
			"nothing": "", "text": "not a key", "a list": "[]", "null": "null",
			"another type of key":     with("type", "authorized_user"),
			"no service account":      with("client_email", ""),
			"no key id":               with("private_key_id", ""),
			"a private key not PEM":   with("private_key", "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC"),
			"a private key not RSA":   with("private_key", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER}))),
			"a private key not a key": with("private_key", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("junk")}))),
		} {
			_, err := kind.Prepare(Source{Secret: secret, Settings: googleSettings})
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) || invalidErr.Message != "paste the service account's JSON key" {
				t.Errorf("%s: Prepare error = %v, want InvalidError", name, err)
			}
			if hint := kind.Hint(secret); hint != "…" {
				t.Errorf("%s: Hint = %q", name, hint)
			}
		}
		// A key Google never makes, but whose PKCS #1 RSA key the token exchange signs with.
		pkcs1 := with("private_key", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(private)})))
		if _, err := kind.Prepare(Source{Secret: pkcs1, Settings: googleSettings}); err != nil {
			t.Errorf("Prepare(PKCS #1) = %v", err)
		}
	})
	t.Run("stores the user in lower case, and 90 days of events unless chosen", func(t *testing.T) {
		for raw, want := range map[string]string{
			`{"subject":" Ada@Acme.COM "}`:                `{"subject":"ada@acme.com","event_days":90}`,
			`{"subject":"ada@acme.com","event_days":0}`:   `{"subject":"ada@acme.com","event_days":90}`,
			`{"subject":"ada@acme.com","event_days":1}`:   `{"subject":"ada@acme.com","event_days":1}`,
			`{"subject":"ada@acme.com","event_days":365}`: `{"subject":"ada@acme.com","event_days":365}`,
		} {
			settings, err := kind.Prepare(Source{Secret: " " + key + "\n", Settings: json.RawMessage(raw)})
			if err != nil || string(settings) != want {
				t.Errorf("Prepare(%s) = (%s, %v), want %s", raw, settings, err, want)
			}
		}
	})
	t.Run("rejects a user that is not one email", func(t *testing.T) {
		for _, subject := range []string{"", "ada", "ada@", "@acme.com", "Ada <ada@acme.com>", "ada@acme.com, grace@acme.com",
			"ada@acme.com@acme.com", `"ada@home"@acme.com`} {
			raw, _ := json.Marshal(GoogleSettings{Subject: subject})
			_, err := kind.Prepare(Source{Secret: key, Settings: raw})
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) || invalidErr.Message != "enter the email of the Workspace user Foundry acts as" {
				t.Errorf("Prepare(%s) error = %v, want InvalidError", raw, err)
			}
		}
		if _, err := kind.Prepare(Source{Secret: key}); err == nil {
			t.Error("Prepare took no settings, so no user")
		}
	})
	t.Run("keeps 1 to 365 days of past events", func(t *testing.T) {
		for _, days := range []int{-1, 366} {
			raw, _ := json.Marshal(GoogleSettings{Subject: googleSubject, EventDays: days})
			_, err := kind.Prepare(Source{Secret: key, Settings: raw})
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) || invalidErr.Message != "keep 1 to 365 days of past events" {
				t.Errorf("Prepare(%s) error = %v, want InvalidError", raw, err)
			}
		}
	})
	t.Run("takes only its key, the user and the days of events", func(t *testing.T) {
		for _, raw := range []string{`{"subject":"ada@acme.com","tables":["users"]}`, `{"subject":"ada@acme.com","event_days":"30"}`, `[]`} {
			_, err := kind.Prepare(Source{Secret: key, Settings: json.RawMessage(raw)})
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) ||
				invalidErr.Message != "this connector takes only its key, the user it acts as, how many days of past events to keep and which Drive folders to read" {
				t.Errorf("Prepare(%s) error = %v, want InvalidError", raw, err)
			}
		}
	})
	t.Run("hints at a key by its service account and key id", func(t *testing.T) {
		if hint := kind.Hint(key); hint != "foundry@acme.iam.gserviceaccount.com…1a2b" || kind.DisplayName() != "Google Workspace" {
			t.Fatalf("Hint = %q, DisplayName = %q", hint, kind.DisplayName())
		}
	})
	t.Run("keeps every Doc, transcript, PDF and office file in sets of the files table", func(t *testing.T) {
		streams := kind.(DocumentKind).Streams(Source{Settings: googleSettings})
		if len(streams) != 5 || streams[0].Name != "docs" || streams[0].Table != "files" || streams[0].Title != "Docs" ||
			streams[0].Format != Markdown || streams[0].Keep != (Keep{}) || streams[0].Problem() != "" {
			t.Fatalf("streams = %+v", streams)
		}
		if s := streams[1]; s.Name != "transcripts" || s.Table != "files" || s.Title != "Transcripts" || s.Format != WebVTT ||
			s.Format.MediaType() != "text/vtt" || s.Keep != (Keep{}) || s.Problem() != "" {
			t.Fatalf("streams[1] = %+v", s)
		}
		if s := streams[2]; s.Name != "pdfs" || s.Table != "files" || s.Title != "PDFs" || s.Format != PDF ||
			s.Format.MediaType() != "application/pdf" || s.Keep != (Keep{}) || s.Problem() != "" {
			t.Fatalf("streams[2] = %+v", s)
		}
		if s := streams[3]; s.Name != "office" || s.Table != "files" || s.Format != Markdown || s.Problem() != "" {
			t.Fatalf("streams[3] = %+v", s)
		}
		if s := streams[4]; s.Name != "text" || s.Table != "files" || s.Format != PlainText || s.Problem() != "" {
			t.Fatalf("streams[4] = %+v", s)
		}
	})

	t.Run("lists every object, with keys, foreign keys and windows", func(t *testing.T) {
		w := &googleWorkspace{routes: googleProbed(t)}
		d, err := googleAt(t, w).Discover(ctx, Source{Secret: key, Settings: googleSettings, ForSync: true})
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(d); !slices.Equal(names, []string{"users", "files", "calendars", "calendar_events", "event_attendees"}) || len(d.Unavailable) != 0 {
			t.Fatalf("tables = %v, unavailable = %v", names, d.Unavailable)
		}
		want := map[string]Table{
			"users":     {Name: "users", PrimaryKey: []string{"user_id"}},
			"files":     {Name: "files", PrimaryKey: []string{"file_id"}},
			"calendars": {Name: "calendars", PrimaryKey: []string{"calendar_id"}},
			"calendar_events": {Name: "calendar_events", PrimaryKey: []string{"event_id"}, Windowed: true,
				ForeignKeys: []ForeignKey{{Column: "calendar_id", ReferencedTable: "calendars", ReferencedColumn: "calendar_id"}}},
			"event_attendees": {Name: "event_attendees", PrimaryKey: []string{"event_id", "email"}, Windowed: true,
				ForeignKeys: []ForeignKey{{Column: "event_id", ReferencedTable: "calendar_events", ReferencedColumn: "event_id"}}},
		}
		for name, table := range want {
			if got := findTable(t, d, name); fmt.Sprint(got) != fmt.Sprint(table) {
				t.Errorf("%s = %+v, want %+v", name, got, table)
			}
		}
		// One token per scope, each exchanged once.
		scopes := []string{googleDirectory.scope, googleCalendar.scope, googleDrive.scope}
		if got := slices.Sorted(slices.Values(w.exchanged)); !slices.Equal(got, scopes) {
			t.Fatalf("exchanged = %v", got)
		}
	})
	// Google answers a scope the client isn't delegated with unauthorized_client.
	for _, tc := range []struct {
		api    googleAPI
		tables []string
	}{
		{googleDirectory, []string{"users"}},
		{googleDrive, []string{"files"}},
		{googleCalendar, []string{"calendars", "calendar_events", "event_attendees"}},
	} {
		t.Run("makes the tables of a scope the admin didn't delegate unavailable: "+tc.api.name, func(t *testing.T) {
			w := &googleWorkspace{routes: googleProbed(t), tokens: map[string]func() (int, string){tc.api.scope: func() (int, string) {
				return http.StatusUnauthorized, `{"error":"unauthorized_client","error_description":"Client is unauthorized to retrieve access tokens ` +
					`using this method, or client not authorized for any of the scopes requested."}`
			}}}
			d, err := googleAt(t, w).Discover(ctx, googleSource())
			if err != nil {
				t.Fatal(err)
			}
			reason := "allow the scope " + tc.api.scope + " for the service account's client ID in the Admin console's domain-wide delegation"
			var want []Unavailable
			for _, name := range tc.tables {
				want = append(want, Unavailable{Name: name, Reason: reason})
			}
			if !slices.Equal(d.Unavailable, want) || len(d.Tables) != 5-len(tc.tables) {
				t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
			}
			if probes := w.requested(strings.Split(tc.api.probe, "?")[0]); len(probes) != 0 {
				t.Fatalf("probed %v without a token", probes)
			}
		})
	}
	// Older APIs give the reason in errors[], newer ones in details[].
	t.Run("makes an API the project hasn't enabled unavailable", func(t *testing.T) {
		routes := googleProbed(t)
		routes["/drive/v3/files"] = googleFailure(http.StatusForbidden,
			"Google Drive API has not been used in project 1234 before or it is disabled.", "accessNotConfigured")
		routes["/calendar/v3/users/me/calendarList"] = func(*http.Request) (int, string) {
			return http.StatusForbidden, `{"error":{"code":403,"message":"Google Calendar API has not been used in project 1234 before or it is disabled.",
				"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED",
				"domain":"googleapis.com"}]}}`
		}
		d, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, googleSource())
		if err != nil {
			t.Fatal(err)
		}
		calendar := "enable the Google Calendar API in the service account's Google Cloud project"
		want := []Unavailable{{"files", "enable the Drive API in the service account's Google Cloud project"},
			{"calendars", calendar}, {"calendar_events", calendar}, {"event_attendees", calendar}}
		if !slices.Equal(d.Unavailable, want) || !slices.Equal(tableNames(d), []string{"users"}) {
			t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
		}
	})
	t.Run("says a user who is not an admin can't read the Directory's users", func(t *testing.T) {
		routes := googleProbed(t)
		routes["/admin/directory/v1/users"] = googleFailure(http.StatusForbidden, "Not Authorized to access this resource/api", "forbidden")
		d, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, googleSource())
		if err != nil {
			t.Fatal(err)
		}
		if want := []Unavailable{{"users", "ada@acme.com is not an admin, so the Directory's users can't be read"}}; !slices.Equal(d.Unavailable, want) {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
	})
	// A service account that reads a shared drive as itself, with no
	// domain-wide delegation, belongs to no customer: Google answers the
	// Directory's probe of my_customer 400 invalid, and Drive and Calendar
	// as the service account.
	t.Run("makes the Directory unavailable for a user in no Workspace", func(t *testing.T) {
		const itself = "foundry@acme.iam.gserviceaccount.com"
		routes := googleProbed(t)
		routes["/admin/directory/v1/users"] = googleFailure(http.StatusBadRequest, "Invalid Input", "invalid")
		routes["/drive/v3/files/drv1"] = googleFolderRoute(t, `,"driveId":"drv1"`)
		key, _ := googleTestKey()
		kind := googleAt(t, &googleWorkspace{subject: itself, routes: routes})
		settings, err := kind.Prepare(Source{Secret: key, Settings: json.RawMessage(`{"subject":"` + itself + `","drive_folders":{"folder_ids":["drv1"]}}`)})
		if err != nil {
			t.Fatal(err)
		}
		for _, forSync := range []bool{false, true} {
			d, err := kind.Discover(ctx, Source{Secret: key, Settings: settings, ForSync: forSync})
			if err != nil {
				t.Fatalf("Discover(ForSync %v) = %v", forSync, err)
			}
			want := []Unavailable{{"users", itself + " is in no Google Workspace, so the Directory's users can't be read; " +
				"to read them, act as a Workspace admin through domain-wide delegation"}}
			if !slices.Equal(d.Unavailable, want) ||
				!slices.Equal(tableNames(d), []string{"files", "calendars", "calendar_events", "event_attendees"}) {
				t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
			}
		}
	})
	// Only the Directory's probe answering invalid means that: any other 400 is a request Google refused.
	t.Run("fails on any other 400", func(t *testing.T) {
		for name, tc := range map[string]struct{ path, reason, message string }{
			"from the Directory": {"/admin/directory/v1/users", "badRequest", "Google returned HTTP 400 for /admin/directory/v1/users"},
			"from Drive":         {"/drive/v3/files", "invalid", "Google returned HTTP 400 for /drive/v3/files"},
			"from Calendar":      {"/calendar/v3/users/me/calendarList", "invalid", "Google returned HTTP 400 for /calendar/v3/users/me/calendarList"},
		} {
			routes := googleProbed(t)
			routes[tc.path] = googleFailure(http.StatusBadRequest, "Invalid Input", tc.reason)
			if _, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, googleSource()); refusalOf(err) != tc.message {
				t.Errorf("%s: Discover error = %v, want %q", name, err, tc.message)
			}
		}
		invalid := []byte(`{"error":{"code":400,"message":"Invalid Input","errors":[{"message":"Invalid Input","domain":"global","reason":"invalid"}]}}`)
		c := &googleClient{settings: GoogleSettings{Subject: googleSubject}}
		// A page of the users' listing is no probe: its query is the sync's.
		err := c.status(http.StatusBadRequest, invalid, googleDirectory, "/admin/directory/v1/users?customer=my_customer&maxResults=500")
		if errors.Is(err, errUnreadable) || refusalOf(err) != "Google returned HTTP 400 for /admin/directory/v1/users" {
			t.Fatalf("status = %v", err)
		}
		c.signIn = true
		err = c.status(http.StatusBadRequest, invalid, googleDirectory, googleDirectory.probe)
		if !errors.Is(err, errUnreadable) || refusalOf(err) != "the signed-in user is in no Google Workspace, so the Directory's users can't be read" {
			t.Fatalf("status = %v", err)
		}
	})
	// Only the Directory's words mean the user is no admin; a 403 or 404 otherwise is no reason Google gives.
	t.Run("reports what the user can't read without a reason", func(t *testing.T) {
		routes := googleProbed(t)
		routes["/admin/directory/v1/users"] = googleFailure(http.StatusForbidden, "Forbidden", "forbidden")
		routes["/drive/v3/files"] = googleFailure(http.StatusForbidden, "Not Authorized to access this resource/api", "forbidden")
		// Google leaves an empty list out.
		routes["/calendar/v3/users/me/calendarList"] = func(*http.Request) (int, string) { return http.StatusOK, `{}` }
		d, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, googleSource())
		if err != nil {
			t.Fatal(err)
		}
		if want := []Unavailable{{Name: "users"}, {Name: "files"}}; !slices.Equal(d.Unavailable, want) {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
		routes["/calendar/v3/users/me/calendarList"] = googleFailure(http.StatusNotFound, "Not Found", "notFound")
		_, err = googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, googleSource())
		if want := "the service account cannot read Drive, Calendar or the Directory as ada@acme.com; " +
			"check its domain-wide delegation and test again"; refusalOf(err) != want {
			t.Fatalf("Discover error = %v, want a refusal", err)
		}
	})
	t.Run("refuses when no scope is delegated", func(t *testing.T) {
		notDelegated := func() (int, string) { return http.StatusUnauthorized, `{"error":"unauthorized_client"}` }
		w := &googleWorkspace{routes: googleProbed(t), tokens: map[string]func() (int, string){
			googleDirectory.scope: notDelegated, googleDrive.scope: notDelegated, googleCalendar.scope: notDelegated,
		}}
		_, err := googleAt(t, w).Discover(ctx, googleSource())
		if !strings.HasPrefix(refusalOf(err), "the service account cannot read Drive, Calendar or the Directory as ada@acme.com") ||
			len(w.requested("/")) != 0 {
			t.Fatalf("Discover error = %v after %v, want a refusal", err, w.requested("/"))
		}
	})
	// What the token endpoint says of the user or the key is the same for every scope.
	// Only a key Google rejects is an AuthError, which a sync fails for good.
	for name, tc := range map[string]struct {
		status        int
		answer, words string
		rejected      bool
	}{
		// A 429 or a 5xx is retried, then refused.
		"an unknown user": {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Invalid email or User ID"}`,
			"Google has no user ada@acme.com, or the service account may not act as them; check the email", false},
		"a user the grant names": {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Not a valid user: Ada@Acme.com"}`,
			"Google has no user ada@acme.com, or the service account may not act as them; check the email", false},
		"a deleted key": {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`,
			"Google rejected this service account key; check it and paste it again", true},
		"a deleted service account": {http.StatusUnauthorized, `{"error":"invalid_client","error_description":"The OAuth client was not found."}`,
			"Google rejected this service account key; check it and paste it again", true},
		"a clock out of step": {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Invalid JWT: Token must be a short-lived token (60 minutes) and in a reasonable timeframe. Check your iat and exp values in the JWT claim."}`,
			"Google refused the service account a token (invalid_grant); check its key and domain-wide delegation", false},
		"another refusal": {http.StatusBadRequest, `{"error":"access_denied","error_description":"Requested client not authorized."}`,
			"Google refused the service account a token (access_denied); check its key and domain-wide delegation", false},
		"a refusal that is not JSON": {http.StatusBadRequest, `<html>Bad request</html>`,
			"Google refused the service account a token (400 Bad Request); check its key and domain-wide delegation", false},
		"an outage":    {http.StatusServiceUnavailable, `{}`, "could not reach Google; try again", false},
		"a rate limit": {http.StatusTooManyRequests, `{"error":"rate_limit_exceeded"}`, "could not reach Google; try again", false},
	} {
		t.Run("refuses "+name+" at the token endpoint", func(t *testing.T) {
			noBackoff(t)
			answer := func() (int, string) { return tc.status, tc.answer }
			w := &googleWorkspace{routes: googleProbed(t), tokens: map[string]func() (int, string){
				googleDirectory.scope: answer, googleDrive.scope: answer, googleCalendar.scope: answer,
			}}
			_, err := googleAt(t, w).Discover(ctx, googleSource())
			if refusalOf(err) != tc.words {
				t.Fatalf("Discover error = %v, want %q", err, tc.words)
			}
			var rejected *AuthError
			if errors.As(err, &rejected) != tc.rejected {
				t.Fatalf("Discover error = %v, AuthError %t, want %t", err, !tc.rejected, tc.rejected)
			}
			exchanges := 1
			if tc.status == http.StatusTooManyRequests || tc.status >= 500 {
				exchanges = 1 + maxRetries
			}
			if got := w.exchanges(googleDrive.scope); got != exchanges {
				t.Fatalf("exchanged %d times, want %d", got, exchanges)
			}
		})
	}
	t.Run("refuses when Google's token endpoint can't be reached", func(t *testing.T) {
		noBackoff(t)
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		kind := googleAt(t, &googleWorkspace{routes: googleProbed(t)})
		kind.tokenURL = closed.URL
		if _, err := kind.Discover(ctx, googleSource()); refusalOf(err) != "could not reach Google; try again" {
			t.Fatalf("Discover error = %v, want a refusal", err)
		}
	})
	// A rate limit or an outage says nothing about the API, so it must not
	// make its tables unavailable: a sync would then fail them for good.
	for name, tc := range map[string]struct {
		answer func(*http.Request) (int, string)
		words  string
	}{
		// The token endpoint took the key, so a 401 is the token's.
		"a refused token": {func(*http.Request) (int, string) { return http.StatusUnauthorized, `{}` },
			"Google refused the Drive API's access token for ada@acme.com; try again"},
		"429 after retries": {func(*http.Request) (int, string) { return http.StatusTooManyRequests, `{}` },
			"this service account has used up its Google rate limit; try again in a few minutes"},
		"a rate limit Drive answers 403": {googleFailure(http.StatusForbidden, "User Rate Limit Exceeded", "userRateLimitExceeded"),
			"this service account has used up its Google rate limit; try again in a few minutes"},
		"a quota Calendar answers 403": {googleFailure(http.StatusForbidden, "Calendar usage limits exceeded.", "quotaExceeded"),
			"this service account has used up its Google rate limit; try again in a few minutes"},
		"a daily limit": {googleFailure(http.StatusForbidden, "Daily Limit Exceeded", "dailyLimitExceeded"),
			"this service account has used up its Google rate limit; try again in a few minutes"},
		"502 after retries":  {func(*http.Request) (int, string) { return http.StatusBadGateway, `` }, "could not reach Google; try again"},
		"another error code": {googleFailure(http.StatusBadRequest, "Invalid Value", "invalid"), "Google returned HTTP 400 for /drive/v3/files"},
	} {
		t.Run("refuses a probe answered with "+name, func(t *testing.T) {
			noBackoff(t)
			routes := googleProbed(t)
			routes["/drive/v3/files"] = tc.answer
			w := &googleWorkspace{routes: routes}
			if _, err := googleAt(t, w).Discover(ctx, googleSource()); refusalOf(err) != tc.words {
				t.Fatalf("Discover error = %v, want %q", err, tc.words)
			}
			// A rate limit or an outage is retried; a 401 once, under a new token.
			probes, exchanges := 1+maxRetries, 1
			switch name {
			case "a refused token":
				probes, exchanges = 2, 2
			case "another error code":
				probes = 1
			}
			if got := len(w.requested("/drive/v3/files")); got != probes {
				t.Fatalf("probed %d times, want %d", got, probes)
			}
			if got := w.exchanges(googleDrive.scope); got != exchanges {
				t.Fatalf("exchanged %d tokens, want %d", got, exchanges)
			}
		})
	}
	// Without a user the assertion names none, and the service account would read as itself.
	t.Run("refuses a stored setting without a user", func(t *testing.T) {
		w := &googleWorkspace{routes: googleProbed(t)}
		kind := googleAt(t, w)
		src := Source{Secret: key, Settings: json.RawMessage(`{"subject":"","event_days":90}`)}
		var invalidErr *InvalidError
		if _, err := kind.Discover(ctx, src); !errors.As(err, &invalidErr) || invalidErr.Message != "enter the email of the Workspace user Foundry acts as" {
			t.Fatalf("Discover error = %v, want InvalidError", err)
		}
		if _, err := kind.Sync(ctx, src, Table{Name: "users"}, &rowSink{}); !errors.As(err, &invalidErr) {
			t.Fatalf("Sync error = %v, want InvalidError", err)
		}
		if len(w.exchanged) != 0 || len(w.requested("/")) != 0 {
			t.Fatalf("exchanged %v, asked %v", w.exchanged, w.requested("/"))
		}
	})
	t.Run("refuses settings and keys Prepare never stores", func(t *testing.T) {
		kind := googleAt(t, &googleWorkspace{})
		var invalidErr *InvalidError
		if _, err := kind.Discover(ctx, Source{Secret: "{}", Settings: googleSettings}); !errors.As(err, &invalidErr) ||
			invalidErr.Message != "paste the service account's JSON key" {
			t.Fatalf("Discover error = %v, want InvalidError", err)
		}
		if _, err := kind.Discover(ctx, Source{Secret: key, Settings: json.RawMessage(`[]`)}); !errors.As(err, &invalidErr) ||
			invalidErr.Message != "Google Workspace settings are malformed" {
			t.Fatalf("Discover error = %v, want InvalidError", err)
		}
	})
}

// googleUsers are two pages of the Directory's users: Ada's on both, as a
// list that changes while it is paged may show, and Alan's.
var googleUsers = map[string]string{
	"": `{"kind":"admin#directory#users","users":[{"kind":"admin#directory#user","id":"1001","primaryEmail":"Ada@Acme.com",
		"name":{"givenName":"Ada","familyName":"Lovelace","fullName":"Ada Lovelace"},"isAdmin":true,"suspended":false,"archived":false,
		"orgUnitPath":"/Engineering","organizations":[{"title":"CTO","department":"Engineering","primary":true},{"title":"Advisor"}],
		"relations":[{"value":"board@acme.com","type":"partner"},{"value":"Grace@acme.com","type":"manager"},{"value":"other@acme.com","type":"manager"}],
		"creationTime":"2020-01-02T03:04:05.000Z","lastLoginTime":"2026-10-28T09:00:00.000Z"}],"nextPageToken":"u1"}`,
	"u1": `{"users":[{"id":"1001","primaryEmail":"ada@acme.com"},{"id":"1002","primaryEmail":"alan@acme.com","name":{"fullName":"Alan Turing"},
		"suspended":true,"archived":true,"creationTime":"2021-05-06T07:08:09+02:00","lastLoginTime":"1970-01-01T00:00:00.000Z"}]}`,
}

// googleFiles are Drive's files by corpus: the user's, a Doc, a folder, a
// shared drive's PDF shared with them and a Sheet; then each shared drive's,
// drv1's that PDF again and a deck, and drv2, which they left since the
// drives were listed.
var googleFiles = map[string]func(*http.Request) (int, string){
	"user": func(*http.Request) (int, string) {
		return http.StatusOK, `{"files":[
	{"id":"doc1","name":"Q3  plan","mimeType":"application/vnd.google-apps.document","parents":["fold1"],"owners":[{"emailAddress":"Ada@acme.com"}],
		"lastModifyingUser":{"emailAddress":"grace@acme.com"},"createdTime":"2026-09-01T10:00:00.000Z","modifiedTime":"2026-10-20T15:30:00.250Z",
		"webViewLink":"https://docs.google.com/document/d/doc1/edit","shared":true,"starred":false,"version":"42"},
	{"id":"fold1","name":"Plans","mimeType":"application/vnd.google-apps.folder","parents":["myroot"],"owners":[{"emailAddress":"ada@acme.com"}],
		"createdTime":"2026-09-01T09:00:00Z","modifiedTime":"2026-09-01T09:00:00Z","webViewLink":"https://drive.google.com/drive/folders/fold1",
		"starred":true,"version":"1"},
	` + googlePDF + `,
	{"id":"sheet1","name":"Budget","mimeType":"application/vnd.google-apps.drawing","owners":[{"emailAddress":"ada@acme.com"}],
		"createdTime":"2026-09-02T10:00:00Z","modifiedTime":"2026-10-27T10:00:00Z","webViewLink":"https://docs.google.com/spreadsheets/d/sheet1/edit",
		"version":"9"}],"incompleteSearch":false}`
	},
	"drv1": func(*http.Request) (int, string) {
		return http.StatusOK, `{"files":[` + googlePDF + `,
	{"id":"deck1","name":"Pitch","mimeType":"application/vnd.google-apps.drawing","driveId":"drv1","parents":["drv1"],
		"createdTime":"2026-10-01T10:00:00Z","modifiedTime":"2026-10-02T10:00:00Z","webViewLink":"https://docs.google.com/presentation/d/deck1/edit",
		"version":"5"}]}`
	},
	"drv2": googleFailure(http.StatusNotFound, "Shared drive not found: drv2", "notFound"),
}

const googlePDF = `{"id":"pdf1","name":"contract.pdf","mimeType":"application/pdf","driveId":"drv1","parents":["drv1"],
		"lastModifyingUser":{"emailAddress":"alan@acme.com"},"createdTime":"2026-08-01T10:00:00+01:00","modifiedTime":"2026-08-02T10:00:00Z",
		"size":"52341","md5Checksum":"5f2b9c1d0e8a7b6c4d3e2f1a0b9c8d7e","webViewLink":"https://drive.google.com/file/d/pdf1/view","shared":false,"version":"3"}`

// googleDrives lists the shared drives the user is in, in two pages.
var googleDrives = map[string]string{"": `{"drives":[{"id":"drv1","name":"Legal"}],"nextPageToken":"d1"}`, "d1": `{"drives":[{"id":"drv2"}]}`}

// googleFilesRoute serves files by corpus, checking each listing's query.
func googleFilesRoute(t *testing.T, files map[string]func(*http.Request) (int, string)) func(*http.Request) (int, string) {
	return func(r *http.Request) (int, string) {
		q := r.URL.Query()
		corpus := q.Get("corpora")
		if corpus == "drive" {
			corpus = q.Get("driveId")
		} else if q.Has("driveId") {
			t.Errorf("files query = %s", r.URL.RawQuery)
		}
		// A read of all of Drive lists its folders first, for their paths (index).
		index := q.Get("q") == googleFolderIndex && q.Get("fields") == googleFolderIndexFields
		if !index && (q.Get("q") != "trashed=false" || q.Get("fields") != googleFileFields) || q.Get("includeItemsFromAllDrives") != "true" ||
			q.Get("supportsAllDrives") != "true" || q.Get("pageSize") != "1000" || files[corpus] == nil {
			t.Errorf("files query = %s", r.URL.RawQuery)
			return http.StatusBadRequest, `{}`
		}
		return files[corpus](r)
	}
}

// googleDrivesRoute serves drives, a page of them by page token.
func googleDrivesRoute(t *testing.T, drives map[string]string) func(*http.Request) (int, string) {
	return func(r *http.Request) (int, string) {
		if q := r.URL.Query(); q.Get("pageSize") != "100" || q.Get("fields") != "nextPageToken,drives(id,name)" {
			t.Errorf("drives query = %s", r.URL.RawQuery)
		}
		return http.StatusOK, drives[r.URL.Query().Get("pageToken")]
	}
}

// googleCalendars is the calendar list: Ada's own, a holiday calendar whose
// id needs escaping, Grace's, of which she sees only the free/busy, and
// one she unsubscribed from since.
const googleCalendars = `{"kind":"calendar#calendarList","items":[
	{"id":"ada@acme.com","summary":"Ada Lovelace","timeZone":"Europe/London","accessRole":"owner","primary":true},
	{"id":"en.uk#holiday@group.v.calendar.google.com","summary":"Holidays in the UK","description":"Public holidays",
		"timeZone":"Europe/London","accessRole":"reader"},
	{"id":"grace@acme.com","summary":"Grace Hopper","accessRole":"freeBusyReader"},
	{"id":"gone@acme.com","summary":"Gone","accessRole":"reader"}]}`

// googleEvents are each calendar's events by page token: Ada's in two pages,
// the second with an event whose attendees Google left out.
var googleEvents = map[string]map[string]string{
	"ada@acme.com": {
		"": `{"items":[{"id":"ev1","status":"confirmed","htmlLink":"https://www.google.com/calendar/event?eid=ev1","created":"2026-10-01T09:00:00.000Z",
			"updated":"2026-10-02T09:00:00.000Z","summary":"Roadmap","description":"Q4 plans","location":"Room 1","iCalUID":"ev1@google.com",
			"creator":{"email":"Ada@acme.com"},"organizer":{"email":"ada@acme.com","self":true},
			"start":{"dateTime":"2026-10-30T10:00:00+01:00","timeZone":"Europe/London"},"end":{"dateTime":"2026-10-30T11:00:00+01:00"},
			"attendees":[{"email":"ada@acme.com","displayName":"Ada Lovelace","organizer":true,"self":true,"responseStatus":"accepted"},
				{"email":"Grace@Acme.com","optional":true,"responseStatus":"needsAction"},
				{"email":"room-1@resource.calendar.google.com","displayName":"Room 1","resource":true,"responseStatus":"accepted"},
				{"email":"ADA@acme.com","responseStatus":"declined"},{"displayName":"No email"}]}],"nextPageToken":"e1"}`,
		"e1": `{"items":[{"id":"ev2","status":"cancelled"},{"id":"ev3_20261101T090000Z","status":"tentative","recurringEventId":"ev3",
			"iCalUID":"ev3@google.com","organizer":{"email":"grace@acme.com"},"attendeesOmitted":true,"start":{"dateTime":"2026-11-01T09:00:00Z"},
			"end":{"dateTime":"2026-11-01T09:30:00Z"}}]}`,
	},
	"en.uk#holiday@group.v.calendar.google.com": {
		"": `{"items":[{"id":"hol1","status":"confirmed","summary":"Christmas Day","start":{"date":"2026-12-25"},"end":{"date":"2026-12-26"},
			"organizer":{"email":"en.uk#holiday@group.v.calendar.google.com","displayName":"Holidays in the UK"}}]}`,
	},
}

// googleRoutes serves googleUsers, googleFiles, googleDrives,
// googleCalendars and googleEvents, checking each list's query; events must ask for days of
// the past. A calendar id's # unescaped would cut its events' path short.
func googleRoutes(t *testing.T, days int) map[string]func(*http.Request) (int, string) {
	routes := map[string]func(*http.Request) (int, string){
		"/admin/directory/v1/users": func(r *http.Request) (int, string) {
			if q := r.URL.Query(); q.Get("customer") != "my_customer" || q.Get("maxResults") != "500" {
				t.Errorf("users query = %s", r.URL.RawQuery)
			}
			return http.StatusOK, googleUsers[r.URL.Query().Get("pageToken")]
		},
		"/drive/v3/files":  googleFilesRoute(t, googleFiles),
		"/drive/v3/drives": googleDrivesRoute(t, googleDrives),
		"/calendar/v3/users/me/calendarList": func(r *http.Request) (int, string) {
			if r.URL.Query().Get("maxResults") != "250" {
				t.Errorf("calendar list query = %s", r.URL.RawQuery)
			}
			return http.StatusOK, googleCalendars
		},
		"/calendar/v3/calendars/grace@acme.com/events": googleFailure(http.StatusForbidden, "Forbidden", "forbidden"),
		"/calendar/v3/calendars/gone@acme.com/events":  googleFailure(http.StatusNotFound, "Not Found", "notFound"),
	}
	for calendar, pages := range googleEvents {
		routes["/calendar/v3/calendars/"+calendar+"/events"] = func(r *http.Request) (int, string) {
			q := r.URL.Query()
			from, errFrom := time.Parse(time.RFC3339, q.Get("timeMin"))
			to, errTo := time.Parse(time.RFC3339, q.Get("timeMax"))
			now := time.Now().UTC()
			if errFrom != nil || errTo != nil || now.AddDate(0, 0, -days).Sub(from).Abs() > time.Minute || now.AddDate(0, 0, 30).Sub(to).Abs() > time.Minute ||
				q.Get("singleEvents") != "true" || q.Get("showDeleted") != "false" || q.Get("maxResults") != "2500" {
				t.Errorf("events query = %s", r.URL.RawQuery)
			}
			return http.StatusOK, pages[q.Get("pageToken")]
		}
	}
	return routes
}

func TestGoogleSync(t *testing.T) {
	ctx := context.Background()
	read := func(t *testing.T, kind *googleKind, src Source, table string) ([]map[string]any, error) {
		t.Helper()
		sink := &rowSink{}
		_, err := kind.Sync(ctx, src, Table{Name: table}, sink)
		return sink.rows, err
	}
	// rowsOf reads table from googleRoutes, failing the test on an error.
	rowsOf := func(t *testing.T, table string) []map[string]any {
		t.Helper()
		rows, err := read(t, googleAt(t, &googleWorkspace{routes: googleRoutes(t, 90)}), googleSource(), table)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}

	// Pages follow pageToken, and a user listed twice is written once.
	t.Run("pages the Directory's users and writes each once", func(t *testing.T) {
		want := []map[string]any{
			{"user_id": "1001", "primary_email": "ada@acme.com", "full_name": "Ada Lovelace", "given_name": "Ada", "family_name": "Lovelace",
				"is_admin": true, "suspended": false, "archived": false, "org_unit_path": "/Engineering", "title": "CTO", "department": "Engineering",
				"manager_email": "grace@acme.com", "created_at": "2020-01-02T03:04:05Z", "last_login_at": "2026-10-28T09:00:00Z"},
			// Google's never-signed-in time is no time.
			{"user_id": "1002", "primary_email": "alan@acme.com", "full_name": "Alan Turing", "given_name": nil, "family_name": nil,
				"is_admin": false, "suspended": true, "archived": true, "org_unit_path": nil, "title": nil, "department": nil,
				"manager_email": nil, "created_at": "2021-05-06T05:08:09Z", "last_login_at": nil},
		}
		if rows := rowsOf(t, "users"); fmt.Sprint(rows) != fmt.Sprint(want) {
			t.Fatalf("rows = %v", rows)
		}
	})
	// My Drive and what is shared with the user, then each shared drive.
	t.Run("lists every file, folders and shared drives' included, each once", func(t *testing.T) {
		// Each row's folder_path goes up to its drive: My Drive, or the
		// shared drive by its name.
		want := []map[string]any{
			{"file_id": "doc1", "name": "Q3  plan", "mime_type": "application/vnd.google-apps.document", "drive_id": nil, "parent_id": "fold1",
				"folder_path": "My Drive/Plans", "owner_email": "ada@acme.com", "last_modifying_user_email": "grace@acme.com",
				"created_at": "2026-09-01T10:00:00Z", "modified_at": "2026-10-20T15:30:00Z", "size": nil, "md5_checksum": nil, "document_exclusion": nil,
				"web_view_link": "https://docs.google.com/document/d/doc1/edit", "shared": true, "starred": false},
			{"file_id": "fold1", "name": "Plans", "mime_type": "application/vnd.google-apps.folder", "drive_id": nil, "parent_id": "myroot",
				"folder_path": "My Drive", "owner_email": "ada@acme.com", "last_modifying_user_email": nil, "created_at": "2026-09-01T09:00:00Z",
				"modified_at": "2026-09-01T09:00:00Z", "size": nil, "md5_checksum": nil, "document_exclusion": nil, "web_view_link": "https://drive.google.com/drive/folders/fold1",
				"shared": false, "starred": true},
			// A shared drive's file has no owner; a file with bytes of its own has Drive's MD5 of them.
			{"file_id": "pdf1", "name": "contract.pdf", "mime_type": "application/pdf", "drive_id": "drv1", "parent_id": "drv1",
				"folder_path": "Legal", "owner_email": nil, "last_modifying_user_email": "alan@acme.com", "created_at": "2026-08-01T09:00:00Z",
				"modified_at": "2026-08-02T10:00:00Z", "size": "52341", "md5_checksum": "5f2b9c1d0e8a7b6c4d3e2f1a0b9c8d7e", "document_exclusion": nil,
				"web_view_link": "https://drive.google.com/file/d/pdf1/view", "shared": false, "starred": false},
			// No parent, no folder_path.
			{"file_id": "sheet1", "name": "Budget", "mime_type": "application/vnd.google-apps.drawing", "drive_id": nil, "parent_id": nil,
				"folder_path": nil, "owner_email": "ada@acme.com", "last_modifying_user_email": nil, "created_at": "2026-09-02T10:00:00Z",
				"modified_at": "2026-10-27T10:00:00Z", "size": nil, "md5_checksum": nil, "document_exclusion": nil, "web_view_link": "https://docs.google.com/spreadsheets/d/sheet1/edit",
				"shared": false, "starred": false},
			// drv1's PDF was listed with the user's files; its deck is drv1's alone.
			{"file_id": "deck1", "name": "Pitch", "mime_type": "application/vnd.google-apps.drawing", "drive_id": "drv1", "parent_id": "drv1",
				"folder_path": "Legal", "owner_email": nil, "last_modifying_user_email": nil, "created_at": "2026-10-01T10:00:00Z",
				"modified_at": "2026-10-02T10:00:00Z", "size": nil, "md5_checksum": nil, "document_exclusion": nil, "web_view_link": "https://docs.google.com/presentation/d/deck1/edit",
				"shared": false, "starred": false},
		}
		w := &googleWorkspace{routes: googleRoutes(t, 90)}
		rows, err := read(t, googleAt(t, w), googleSource(), "files")
		if err != nil || fmt.Sprint(rows) != fmt.Sprint(want) {
			t.Fatalf("Sync = (%v, %v)", rows, err)
		}
		// Never allDrives, which Drive may search only part of. Each corpus's
		// folders are listed first, and My Drive's own folder looked up once.
		lists := w.requested("/drive/v3/files?")
		if len(lists) != 6 || slices.ContainsFunc(lists, func(l string) bool { return strings.Contains(l, "allDrives") }) ||
			len(slices.DeleteFunc(slices.Clone(lists), func(l string) bool { return !strings.Contains(l, url.QueryEscape(googleFolderIndexFields)) })) != 3 ||
			!slices.Equal(w.looked, []string{"root"}) {
			t.Fatalf("listed %v, looked up %v", lists, w.looked)
		}
	})
	t.Run("lists the user's calendars", func(t *testing.T) {
		want := []map[string]any{
			{"calendar_id": "ada@acme.com", "summary": "Ada Lovelace", "description": nil, "time_zone": "Europe/London", "access_role": "owner", "primary": true},
			{"calendar_id": "en.uk#holiday@group.v.calendar.google.com", "summary": "Holidays in the UK", "description": "Public holidays",
				"time_zone": "Europe/London", "access_role": "reader", "primary": false},
			{"calendar_id": "grace@acme.com", "summary": "Grace Hopper", "description": nil, "time_zone": nil, "access_role": "freeBusyReader", "primary": false},
			{"calendar_id": "gone@acme.com", "summary": "Gone", "description": nil, "time_zone": nil, "access_role": "reader", "primary": false},
		}
		w := &googleWorkspace{routes: googleRoutes(t, 90)}
		rows, err := read(t, googleAt(t, w), googleSource(), "calendars")
		if err != nil || fmt.Sprint(rows) != fmt.Sprint(want) {
			t.Fatalf("Sync = (%v, %v)", rows, err)
		}
		if events := w.requested("/calendar/v3/calendars/"); len(events) != 0 {
			t.Fatalf("listed events %v for the calendars table", events)
		}
	})
	// Cancelled events are left out; a calendar whose first page is refused is skipped.
	t.Run("lists each calendar's events in the window", func(t *testing.T) {
		want := []map[string]any{
			{"event_id": "ada@acme.com:ev1", "calendar_id": "ada@acme.com", "ical_uid": "ev1@google.com", "summary": "Roadmap",
				"description": "Q4 plans", "location": "Room 1", "status": "confirmed", "start_at": "2026-10-30T09:00:00Z", "end_at": "2026-10-30T10:00:00Z",
				"all_day": false, "organizer_email": "ada@acme.com", "creator_email": "ada@acme.com", "recurring_event_id": nil,
				"html_link": "https://www.google.com/calendar/event?eid=ev1", "created_at": "2026-10-01T09:00:00Z", "updated_at": "2026-10-02T09:00:00Z",
				"attendee_count": 2, "attendees_omitted": false},
			{"event_id": "ada@acme.com:ev3_20261101T090000Z", "calendar_id": "ada@acme.com", "ical_uid": "ev3@google.com", "summary": nil,
				"description": nil, "location": nil, "status": "tentative", "start_at": "2026-11-01T09:00:00Z", "end_at": "2026-11-01T09:30:00Z",
				"all_day": false, "organizer_email": "grace@acme.com", "creator_email": nil, "recurring_event_id": "ev3",
				"html_link": nil, "created_at": nil, "updated_at": nil, "attendee_count": 0, "attendees_omitted": true},
			// An all-day event keeps its dates.
			{"event_id": "en.uk#holiday@group.v.calendar.google.com:hol1", "calendar_id": "en.uk#holiday@group.v.calendar.google.com", "ical_uid": nil,
				"summary": "Christmas Day", "description": nil, "location": nil, "status": "confirmed", "start_at": "2026-12-25", "end_at": "2026-12-26",
				"all_day": true, "organizer_email": "en.uk#holiday@group.v.calendar.google.com", "creator_email": nil, "recurring_event_id": nil,
				"html_link": nil, "created_at": nil, "updated_at": nil, "attendee_count": 0, "attendees_omitted": false},
		}
		w := &googleWorkspace{routes: googleRoutes(t, 90)}
		rows, err := read(t, googleAt(t, w), googleSource(), "calendar_events")
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(rows, func(a, b map[string]any) int { return strings.Compare(a["event_id"].(string), b["event_id"].(string)) })
		if fmt.Sprint(rows) != fmt.Sprint(want) {
			t.Fatalf("rows = %v", rows)
		}
		if listed := w.requested("/calendar/v3/calendars/"); len(listed) != 5 {
			t.Fatalf("event lists = %v; want each calendar's, Ada's in two pages", listed)
		}
	})
	t.Run("follows the settings' days of past events", func(t *testing.T) {
		kind := googleAt(t, &googleWorkspace{routes: googleRoutes(t, 7)})
		src := googleSource()
		src.Settings = json.RawMessage(`{"subject":"ada@acme.com","event_days":7}`)
		if _, err := read(t, kind, src, "calendar_events"); err != nil {
			t.Fatal(err)
		}
	})
	// Rooms and other resources are no attendees, and a person invited twice is one row.
	t.Run("writes each person an event invites once by email", func(t *testing.T) {
		want := []map[string]any{
			{"event_id": "ada@acme.com:ev1", "email": "ada@acme.com", "display_name": "Ada Lovelace", "response_status": "accepted",
				"optional": false, "organizer": true, "is_self": true},
			{"event_id": "ada@acme.com:ev1", "email": "grace@acme.com", "display_name": nil, "response_status": "needsAction",
				"optional": true, "organizer": false, "is_self": false},
		}
		if rows := rowsOf(t, "event_attendees"); fmt.Sprint(rows) != fmt.Sprint(want) {
			t.Fatalf("rows = %v", rows)
		}
	})
	// Ending early on an incomplete page would replace the snapshot with part of the table.
	for name, page := range map[string]string{
		"is not JSON":                        `<html>Bad gateway</html>`,
		"is null":                            `null`,
		"has a list that is not one":         `{"users":{"id":"1001"}}`,
		"lists a user that is not an object": `{"users":["1001"]}`,
		"lists a user without an id":         `{"users":[{"primaryEmail":"ada@acme.com"}]}`,
		"lists null":                         `{"users":[null]}`,
		"has a token that is not a string":   `{"users":[],"nextPageToken":7}`,
		"gives back the token it was asked":  `{"users":[],"nextPageToken":"u1"}`,
		"has an incompleteSearch not a flag": `{"users":[],"incompleteSearch":"yes"}`,
	} {
		t.Run("fails a page that "+name, func(t *testing.T) {
			kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
				"/admin/directory/v1/users": func(*http.Request) (int, string) { return http.StatusOK, page },
			}})
			if rows, err := read(t, kind, googleSource(), "users"); err == nil || len(rows) != 0 {
				t.Fatalf("Sync = (%v, %v); want a failure before any row", rows, err)
			}
		})
	}
	// Drive may search only some of the shared drives a user is in.
	t.Run("refuses a listing Drive says is incomplete", func(t *testing.T) {
		kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/drive/v3/files":  func(*http.Request) (int, string) { return http.StatusOK, `{"files":[],"incompleteSearch":true}` },
			"/drive/v3/drives": googleDrivesRoute(t, googleDrives),
		}})
		_, err := read(t, kind, googleSource(), "files")
		if refusalOf(err) != "Drive searched only part of what ada@acme.com can read; try again later" {
			t.Fatalf("Sync error = %v, want a refusal", err)
		}
	})
	// Only a shared drive's own first page refused skips it.
	for name, tc := range map[string]struct {
		routes func(map[string]func(*http.Request) (int, string))
		words  string
	}{
		"the drives refused": {func(routes map[string]func(*http.Request) (int, string)) {
			routes["/drive/v3/drives"] = googleFailure(http.StatusForbidden, "Forbidden", "forbidden")
		}, "this service account cannot read /drive/v3/drives as ada@acme.com; check its access and test again"},
		"a drive refused after its first page": {func(routes map[string]func(*http.Request) (int, string)) {
			files := maps.Clone(googleFiles)
			files["drv2"] = func(r *http.Request) (int, string) {
				if r.URL.Query().Get("pageToken") == "" {
					return http.StatusOK, `{"files":[],"nextPageToken":"p1"}`
				}
				return googleFailure(http.StatusNotFound, "Shared drive not found: drv2", "notFound")(r)
			}
			routes["/drive/v3/files"] = googleFilesRoute(t, files)
		}, "Google stopped listing /drive/v3/files as ada@acme.com part way through; try again"},
	} {
		t.Run("fails the files on "+name, func(t *testing.T) {
			routes := googleRoutes(t, 90)
			tc.routes(routes)
			if _, err := read(t, googleAt(t, &googleWorkspace{routes: routes}), googleSource(), "files"); refusalOf(err) != tc.words {
				t.Fatalf("Sync error = %v, want %q", err, tc.words)
			}
		})
	}
	t.Run("stops a list that never ends", func(t *testing.T) {
		var mu sync.Mutex
		pages := 0
		kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/admin/directory/v1/users": func(*http.Request) (int, string) {
				mu.Lock()
				defer mu.Unlock()
				pages++
				return http.StatusOK, fmt.Sprintf(`{"users":[],"nextPageToken":"p%d"}`, pages)
			},
		}})
		_, err := read(t, kind, googleSource(), "users")
		mu.Lock()
		defer mu.Unlock()
		if err == nil || !strings.Contains(err.Error(), "more than 10000 pages") || pages != maxGooglePages {
			t.Fatalf("Sync error = %v after %d pages", err, pages)
		}
	})
	t.Run("refuses a list the user can no longer read", func(t *testing.T) {
		kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/admin/directory/v1/users": googleFailure(http.StatusForbidden, "Forbidden", "forbidden"),
		}})
		_, err := read(t, kind, googleSource(), "users")
		if want := "this service account cannot read /admin/directory/v1/users as ada@acme.com; check its access and test again"; refusalOf(err) != want {
			t.Fatalf("Sync error = %v, want %q", err, want)
		}
	})
	// Only a calendar's own refusal skips it: a disabled API, a revoked key
	// or an outage fails the read rather than leaving events out.
	for name, tc := range map[string]struct {
		calendars, events func(*http.Request) (int, string)
		words             string
	}{
		"the calendar list failing": {calendars: func(*http.Request) (int, string) { return http.StatusInternalServerError, `{}` },
			words: "could not reach Google; try again"},
		"events of a disabled API": {events: googleFailure(http.StatusForbidden, "Calendar API is disabled", "accessNotConfigured"),
			words: "enable the Google Calendar API in the service account's Google Cloud project"},
		"events over a quota": {events: googleFailure(http.StatusForbidden, "Calendar usage limits exceeded.", "quotaExceeded"),
			words: "this service account has used up its Google rate limit; try again in a few minutes"},
		"events refused the token": {events: func(*http.Request) (int, string) { return http.StatusUnauthorized, `{}` },
			words: "Google refused the Google Calendar API's access token for ada@acme.com; try again"},
	} {
		t.Run("fails the event tables on "+name, func(t *testing.T) {
			noBackoff(t)
			routes := googleRoutes(t, 90)
			if tc.calendars != nil {
				routes["/calendar/v3/users/me/calendarList"] = tc.calendars
			}
			if tc.events != nil {
				routes["/calendar/v3/calendars/ada@acme.com/events"] = tc.events
			}
			for _, table := range []string{"calendars", "calendar_events", "event_attendees"} {
				if tc.calendars == nil && table == "calendars" {
					continue
				}
				if _, err := read(t, googleAt(t, &googleWorkspace{routes: routes}), googleSource(), table); refusalOf(err) != tc.words {
					t.Fatalf("%s: Sync error = %v, want %q", table, err, tc.words)
				}
			}
		})
	}
	// A calendar listed in part would publish as whole: only its first page refused skips it.
	for name, answer := range map[string]func(*http.Request) (int, string){
		"404":   googleFailure(http.StatusNotFound, "Not Found", "notFound"),
		"403":   googleFailure(http.StatusForbidden, "Forbidden", "forbidden"),
		"quota": googleFailure(http.StatusForbidden, "Calendar usage limits exceeded.", "quotaExceeded"),
	} {
		t.Run("fails a calendar whose later page is refused: "+name, func(t *testing.T) {
			noBackoff(t)
			routes := googleRoutes(t, 90)
			first := routes["/calendar/v3/calendars/ada@acme.com/events"]
			routes["/calendar/v3/calendars/ada@acme.com/events"] = func(r *http.Request) (int, string) {
				if r.URL.Query().Get("pageToken") == "" {
					return first(r)
				}
				return answer(r)
			}
			words := "Google stopped listing /calendar/v3/calendars/ada@acme.com/events as ada@acme.com part way through; try again"
			if name == "quota" {
				words = "this service account has used up its Google rate limit; try again in a few minutes"
			}
			for _, table := range []string{"calendar_events", "event_attendees"} {
				if _, err := read(t, googleAt(t, &googleWorkspace{routes: routes}), googleSource(), table); refusalOf(err) != words {
					t.Fatalf("%s: Sync error = %v, want %q", table, err, words)
				}
			}
		})
	}
	t.Run("retries a rate limit", func(t *testing.T) {
		noBackoff(t)
		var mu sync.Mutex
		calls := 0
		kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/calendar/v3/users/me/calendarList": func(*http.Request) (int, string) {
				mu.Lock()
				defer mu.Unlock()
				calls++
				if calls == 1 {
					return http.StatusTooManyRequests, `{}`
				}
				return http.StatusOK, `{"items":[{"id":"ada@acme.com"}]}`
			},
		}})
		if rows, err := read(t, kind, googleSource(), "calendars"); err != nil || len(rows) != 1 || calls != 2 {
			t.Fatalf("Sync = (%v, %v) after %d calls", rows, err, calls)
		}
	})
	// Google sends a 403 rate limit or quota without Retry-After.
	for reason, answer := range map[string]func(*http.Request) (int, string){
		"userRateLimitExceeded": googleFailure(http.StatusForbidden, "User Rate Limit Exceeded", "userRateLimitExceeded"),
		"rateLimitExceeded":     googleFailure(http.StatusForbidden, "Rate Limit Exceeded", "rateLimitExceeded"),
		"quotaExceeded":         googleFailure(http.StatusForbidden, "Calendar usage limits exceeded.", "quotaExceeded"),
		"dailyLimitExceeded":    googleFailure(http.StatusForbidden, "Daily Limit Exceeded", "dailyLimitExceeded"),
		"usageLimits":           googleFailure(http.StatusForbidden, "Usage limits exceeded", "usageLimits"),
		"RATE_LIMIT_EXCEEDED": func(*http.Request) (int, string) {
			return http.StatusForbidden, `{"error":{"code":403,"message":"Quota exceeded","status":"PERMISSION_DENIED",
				"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"}]}}`
		},
	} {
		t.Run("retries a 403 that is a rate limit or quota: "+reason, func(t *testing.T) {
			noBackoff(t)
			var mu sync.Mutex
			calls := 0
			kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
				"/calendar/v3/users/me/calendarList": func(r *http.Request) (int, string) {
					mu.Lock()
					defer mu.Unlock()
					if calls++; calls < 3 {
						return answer(r)
					}
					return http.StatusOK, `{"items":[{"id":"ada@acme.com"}]}`
				},
			}})
			if rows, err := read(t, kind, googleSource(), "calendars"); err != nil || len(rows) != 1 || calls != 3 {
				t.Fatalf("Sync = (%v, %v) after %d calls", rows, err, calls)
			}
		})
	}
	// A request and its retries may outlast a token near its end.
	t.Run("gets a token for each attempt, and a new one with under five minutes left", func(t *testing.T) {
		noBackoff(t)
		calls := 0
		w := &googleWorkspace{
			tokens: map[string]func() (int, string){googleDirectory.scope: func() (int, string) {
				return http.StatusOK, `{"access_token":"token for ` + googleDirectory.scope + `","token_type":"Bearer","expires_in":299}`
			}},
			routes: map[string]func(*http.Request) (int, string){
				"/admin/directory/v1/users": func(r *http.Request) (int, string) {
					if calls++; calls == 1 {
						return http.StatusServiceUnavailable, `{}`
					}
					return http.StatusOK, googleUsers[r.URL.Query().Get("pageToken")]
				},
			},
		}
		if rows, err := read(t, googleAt(t, w), googleSource(), "users"); err != nil || len(rows) != 2 {
			t.Fatalf("Sync = (%v, %v)", rows, err)
		}
		if exchanges := w.exchanges(googleDirectory.scope); calls != 3 || exchanges != 3 {
			t.Fatalf("%d requests under %d tokens, want a token each", calls, exchanges)
		}
	})
	t.Run("retries the token exchange on no answer, a 429 or a 5xx", func(t *testing.T) {
		noBackoff(t)
		answers := []int{http.StatusServiceUnavailable, 0, http.StatusTooManyRequests}
		w := &googleWorkspace{routes: googleRoutes(t, 90), tokens: map[string]func() (int, string){googleCalendar.scope: func() (int, string) {
			if len(answers) == 0 {
				return http.StatusOK, `{"access_token":"token for ` + googleCalendar.scope + `","token_type":"Bearer","expires_in":3599}`
			}
			status := answers[0]
			answers = answers[1:]
			return status, `{"error":"internal_failure"}`
		}}}
		if rows, err := read(t, googleAt(t, w), googleSource(), "calendars"); err != nil || len(rows) != 4 {
			t.Fatalf("Sync = (%v, %v)", rows, err)
		}
		if exchanges := w.exchanges(googleCalendar.scope); exchanges != 4 {
			t.Fatalf("exchanged %d times, want 4", exchanges)
		}
	})
	t.Run("retries a 401 once under a new token", func(t *testing.T) {
		calls := 0
		w := &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/calendar/v3/users/me/calendarList": func(*http.Request) (int, string) {
				if calls++; calls == 1 {
					return http.StatusUnauthorized, `{"error":{"code":401,"message":"Invalid Credentials","errors":[{"reason":"authError"}]}}`
				}
				return http.StatusOK, `{"items":[{"id":"ada@acme.com"}]}`
			},
		}}
		if rows, err := read(t, googleAt(t, w), googleSource(), "calendars"); err != nil || len(rows) != 1 {
			t.Fatalf("Sync = (%v, %v)", rows, err)
		}
		if exchanges := w.exchanges(googleCalendar.scope); calls != 2 || exchanges != 2 {
			t.Fatalf("%d requests under %d tokens", calls, exchanges)
		}
	})
	// A limit that outlasts the retries fails the attempt with a message the syncer retries on.
	t.Run("refuses a rate limit that outlasts the retries, saying when to try again", func(t *testing.T) {
		noBackoff(t)
		kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){}})
		limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		t.Cleanup(limited.Close)
		kind.base = limited.URL
		before := time.Now()
		_, err := read(t, kind, googleSource(), "users")
		after := time.Now()
		const prefix = "this service account has used up its Google rate limit; try again after "
		if !strings.HasPrefix(refusalOf(err), prefix) {
			t.Fatalf("Sync error = %v, want a rate limit with its time", err)
		}
		at := strings.TrimPrefix(refusalOf(err), prefix)
		if early, late := before.Add(2*time.Minute).UTC().Format("15:04 UTC"), after.Add(2*time.Minute).UTC().Format("15:04 UTC"); at != early && at != late {
			t.Fatalf("retry at %q, want %s", at, early)
		}
		liftsIn(t, err, 2*time.Minute)
	})
	t.Run("paces requests to every API together", func(t *testing.T) {
		if googleInterval < 100*time.Millisecond {
			t.Fatalf("googleInterval = %s, more than 10 requests a second", googleInterval)
		}
		var mu sync.Mutex
		var at []time.Time
		kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/admin/directory/v1/users": func(r *http.Request) (int, string) {
				mu.Lock()
				defer mu.Unlock()
				at = append(at, time.Now())
				if len(at) < 3 {
					return http.StatusOK, fmt.Sprintf(`{"users":[],"nextPageToken":"p%d"}`, len(at))
				}
				return http.StatusOK, `{"users":[]}`
			},
		}})
		googleInterval = 50 * time.Millisecond
		if _, err := read(t, kind, googleSource(), "users"); err != nil {
			t.Fatal(err)
		}
		for i := 1; i < len(at); i++ {
			if gap := at[i].Sub(at[i-1]); gap < 40*time.Millisecond {
				t.Fatalf("request %d came %s after the one before", i, gap)
			}
		}
	})
	t.Run("refuses a read Google could not be reached for", func(t *testing.T) {
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		kind := googleAt(t, &googleWorkspace{})
		kind.base = closed.URL
		if _, err := read(t, kind, googleSource(), "files"); refusalOf(err) != "could not reach Google; try again" {
			t.Fatalf("Sync error = %v, want a refusal", err)
		}
	})
	t.Run("stops when the read is cancelled", func(t *testing.T) {
		kind := googleAt(t, &googleWorkspace{routes: googleRoutes(t, 90)})
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := kind.Sync(cancelled, googleSource(), Table{Name: "users"}, &rowSink{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("Sync error = %v, want context.Canceled", err)
		}
	})
	// A snapshot over its row limit stops the read with the writer's error, which the syncer reports.
	t.Run("stops at the writer's error", func(t *testing.T) {
		full := errors.New("row limit")
		kind := googleAt(t, &googleWorkspace{routes: googleRoutes(t, 90)})
		for _, table := range []string{"users", "files", "calendars", "calendar_events", "event_attendees"} {
			if _, err := kind.Sync(ctx, googleSource(), Table{Name: table}, refusingSink{full}); !errors.Is(err, full) {
				t.Fatalf("%s: Sync error = %v, want the writer's", table, err)
			}
		}
	})
	t.Run("has no object it does not list", func(t *testing.T) {
		_, err := read(t, googleAt(t, &googleWorkspace{}), googleSource(), "groups")
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Fatalf("Sync error = %v, want InvalidError", err)
		}
		if _, err := read(t, googleAt(t, &googleWorkspace{}), Source{Secret: "{}", Settings: googleSettings}, "users"); !errors.As(err, &invalidErr) {
			t.Fatalf("Sync error = %v, want InvalidError", err)
		}
	})
}

// googleDocFiles are two pages of Drive's files with three Docs: doc1 with
// its owner, a shared drive's untitled doc2, the newest, and doc3, listed
// in another time zone, on the second page; and a Sheet, which is rows only.
var googleDocFiles = map[string]string{
	"": `{"files":[{"id":"doc1","name":"Q3  plan","mimeType":"application/vnd.google-apps.document","owners":[{"emailAddress":"Ada@acme.com"}],
		"modifiedTime":"2026-10-20T15:30:00.250Z","webViewLink":"https://docs.google.com/document/d/doc1/edit","version":"42"},
		{"id":"sheet1","name":"Budget","mimeType":"application/vnd.google-apps.drawing","modifiedTime":"2026-10-28T10:00:00Z","version":"9"},
		{"id":"doc2","name":"","mimeType":"application/vnd.google-apps.document","driveId":"drv1","modifiedTime":"2026-10-25T08:00:00Z",
		"webViewLink":"https://docs.google.com/document/d/doc2/edit","version":"7"}],"nextPageToken":"f1"}`,
	"f1": `{"files":[{"id":"doc3","name":"Notes","mimeType":"application/vnd.google-apps.document","owners":[{"emailAddress":"grace@acme.com"}],
		"modifiedTime":"2026-10-22T09:00:00+01:00","webViewLink":"http://docs.google.com/document/d/doc3/edit"}]}`,
}

// googleExports are the Docs' Markdown exports: doc2 is empty, and doc3 is not UTF-8.
var googleExports = map[string]string{"doc1": "## Goals\n\nShip it.\n\n", "doc2": "", "doc3": "caf\xe9"}

func TestGoogleDocuments(t *testing.T) {
	ctx := context.Background()
	allTables := []Table{{Name: "users"}, {Name: "files"}, {Name: "calendars"}, {Name: "calendar_events"}, {Name: "event_attendees"}}
	// docRoutes serve googleDocFiles and the exports, or what exports has for a Doc.
	docRoutes := func(t *testing.T, exports map[string]func(*http.Request) (int, string)) map[string]func(*http.Request) (int, string) {
		routes := map[string]func(*http.Request) (int, string){
			"/drive/v3/files": func(r *http.Request) (int, string) {
				return http.StatusOK, googleDocFiles[r.URL.Query().Get("pageToken")]
			},
			"/drive/v3/drives": googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`}),
		}
		for id, text := range googleExports {
			routes["/drive/v3/files/"+id+"/export"] = func(r *http.Request) (int, string) {
				if r.URL.RawQuery != "mimeType=text%2Fmarkdown" && r.URL.RawQuery != "mimeType=text%2Fplain" {
					t.Errorf("export query = %s", r.URL.RawQuery)
				}
				if answer := exports[id]; answer != nil {
					return answer(r)
				}
				return http.StatusOK, text
			}
		}
		return routes
	}
	// pass reads tables in one SyncPass, into a sink per table.
	pass := func(t *testing.T, kind *googleKind, tables []Table, docs DocumentWriter) (map[string]*rowSink, error) {
		t.Helper()
		sinks, rows := map[string]*rowSink{}, map[string]RowWriter{}
		for _, table := range tables {
			sinks[table.Name] = &rowSink{}
			rows[table.Name] = sinks[table.Name]
		}
		written, err := kind.SyncPass(ctx, googleSource(), tables, rows, docs)
		if fmt.Sprint(written) != fmt.Sprint(tables) {
			t.Errorf("SyncPass wrote %v, want %v", written, tables)
		}
		return sinks, err
	}
	// A version is a render revision, the modified time, Drive's version and
	// a digest of the title, owner and link.
	offers := []string{"docs doc2 1|2026-10-25T08:00:00Z|7|8430dcdfb5160d84", "docs doc3 1|2026-10-22T09:00:00+01:00||ccacfd0c71e8f746",
		"docs doc1 1|2026-10-20T15:30:00.250Z|42|bbec1dadc8dd09af"}

	// The syncer keeps the first documents offered up to its cap, so the newest come first.
	t.Run("offers each Doc once the listing is whole, newest first, and writes what it wants", func(t *testing.T) {
		w := &googleWorkspace{routes: docRoutes(t, nil)}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		sinks, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(docs.offers, offers) || len(sinks["files"].rows) != 4 {
			t.Fatalf("offers = %q, rows = %d", docs.offers, len(sinks["files"].rows))
		}
		want := []Document{
			{ExternalID: "doc2", Version: "1|2026-10-25T08:00:00Z|7|8430dcdfb5160d84", At: time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC),
				URL: "https://docs.google.com/document/d/doc2/edit", Text: []byte("# Untitled document\n\nLast modified: 2026-10-25 08:00 UTC\nFile id: doc2\n")},
			{ExternalID: "doc3", Version: "1|2026-10-22T09:00:00+01:00||ccacfd0c71e8f746", At: time.Date(2026, 10, 22, 8, 0, 0, 0, time.UTC), Title: "Notes",
				URL:  "http://docs.google.com/document/d/doc3/edit",
				Text: []byte("# Notes\n\nOwner: grace@acme.com\nLast modified: 2026-10-22 08:00 UTC\nFile id: doc3\n\ncaf\uFFFD\n")},
			{ExternalID: "doc1", Version: "1|2026-10-20T15:30:00.250Z|42|bbec1dadc8dd09af", At: time.Date(2026, 10, 20, 15, 30, 0, 25e7, time.UTC), Title: "Q3 plan",
				URL:  "https://docs.google.com/document/d/doc1/edit",
				Text: []byte("# Q3 plan\n\nOwner: ada@acme.com\nLast modified: 2026-10-20 15:30 UTC\nFile id: doc1\n\n## Goals\n\nShip it.\n")},
		}
		if len(docs.puts) != len(want) {
			t.Fatalf("puts = %v", docs.putNames())
		}
		for i, p := range docs.puts {
			if p.stream != "docs" || !p.doc.At.Equal(want[i].At) || string(p.doc.Text) != string(want[i].Text) ||
				fmt.Sprint(p.doc.ExternalID, p.doc.Version, p.doc.Title, p.doc.URL) != fmt.Sprint(want[i].ExternalID, want[i].Version, want[i].Title, want[i].URL) {
				t.Errorf("put %d = %s %+v\n%s\nwant %+v\n%s", i, p.stream, p.doc, p.doc.Text, want[i], want[i].Text)
			}
		}
	})
	// A Doc the stream holds at this version is not exported again.
	t.Run("exports only the Docs it wants", func(t *testing.T) {
		w := &googleWorkspace{routes: docRoutes(t, nil)}
		docs := &granolaDocs{}
		if _, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs); err != nil {
			t.Fatal(err)
		}
		if exports := w.requested("/drive/v3/files/"); !slices.Equal(docs.offers, offers) || len(docs.puts) != 0 || len(exports) != 0 {
			t.Fatalf("offers = %q, puts = %v, exports = %v", docs.offers, docs.putNames(), exports)
		}
	})
	// What the text shows beside the export may change without the Doc: an owner's email renamed.
	t.Run("versions a Doc by its title, owner and link too", func(t *testing.T) {
		for _, edit := range []func(string) string{
			func(page string) string { return strings.Replace(page, "Ada@acme.com", "ada.lovelace@acme.com", 1) },
			func(page string) string { return strings.Replace(page, `"Q3  plan"`, `"Q3 plans"`, 1) },
			func(page string) string {
				return strings.Replace(page, "document/d/doc1/edit", "document/d/doc1/view", 1)
			},
		} {
			routes := docRoutes(t, nil)
			routes["/drive/v3/files"] = func(r *http.Request) (int, string) {
				return http.StatusOK, edit(googleDocFiles[r.URL.Query().Get("pageToken")])
			}
			docs := &granolaDocs{}
			if _, err := pass(t, googleAt(t, &googleWorkspace{routes: routes}), []Table{{Name: "files"}}, docs); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(docs.offers[:2], offers[:2]) || !strings.HasPrefix(docs.offers[2], "docs doc1 1|2026-10-20T15:30:00.250Z|42|") ||
				docs.offers[2] == offers[2] {
				t.Fatalf("offers = %q", docs.offers)
			}
		}
	})
	// Drive writes each image's bytes into the Markdown as a data URI.
	t.Run("leaves images out of a Doc's text, keeping their alt text", func(t *testing.T) {
		const markdown = "## Goals\n\n![][image1]\n\nShip it. ![Q3 chart][image2] See [the plan][plan] and ![a link][plan].\n\n" +
			"[plan]: https://example.com/plan\n[image1]: <data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGNgYGBgAAAABQABpfZFQAAAAABJRU5ErkJggg==>\n\n" +
			"[image2]: <data:image/jpeg;base64,/9j/4AAQSkZJRgABAQ==>"
		w := &googleWorkspace{routes: docRoutes(t, map[string]func(*http.Request) (int, string){
			"doc1": func(*http.Request) (int, string) { return http.StatusOK, markdown },
		})}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		if _, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs); err != nil || len(docs.puts) != 3 {
			t.Fatalf("SyncPass = %v, puts = %v", err, docs.putNames())
		}
		want := "# Q3 plan\n\nOwner: ada@acme.com\nLast modified: 2026-10-20 15:30 UTC\nFile id: doc1\n\n" +
			"## Goals\n\n\n\nShip it. Q3 chart See [the plan][plan] and ![a link][plan].\n\n[plan]: https://example.com/plan\n"
		if text := string(docs.puts[2].doc.Text); text != want {
			t.Fatalf("text = %q, want %q", text, want)
		}
	})
	// Images count toward Drive's 10 MB export limit, and plain text has none.
	t.Run("exports a Doc over the limit as plain text", func(t *testing.T) {
		w := &googleWorkspace{routes: docRoutes(t, map[string]func(*http.Request) (int, string){
			"doc1": func(r *http.Request) (int, string) {
				if r.URL.Query().Get("mimeType") == "text/markdown" {
					return googleFailure(http.StatusForbidden, "This file is too large to be exported.", "exportSizeLimitExceeded")(r)
				}
				return http.StatusOK, "\uFEFFGoals\r\n\r\nShip it.\r\n"
			},
		})}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		if _, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs); err != nil || len(docs.puts) != 3 {
			t.Fatalf("SyncPass = %v, puts = %v", err, docs.putNames())
		}
		want := "# Q3 plan\n\nOwner: ada@acme.com\nLast modified: 2026-10-20 15:30 UTC\nFile id: doc1\n\nGoals\n\nShip it.\n"
		if text := string(docs.puts[2].doc.Text); text != want {
			t.Fatalf("text = %q, want %q", text, want)
		}
		if exports := w.requested("/drive/v3/files/doc1/export"); fmt.Sprint(exports) !=
			"[/drive/v3/files/doc1/export?mimeType=text%2Fmarkdown /drive/v3/files/doc1/export?mimeType=text%2Fplain]" {
			t.Fatalf("exports = %v", exports)
		}
	})
	// A Doc its owner keeps viewers from exporting, one over the limit even
	// as plain text, and one gone since the listing can't be documents now.
	t.Run("drops a Doc Drive won't export to the user", func(t *testing.T) {
		w := &googleWorkspace{routes: docRoutes(t, map[string]func(*http.Request) (int, string){
			"doc1": googleFailure(http.StatusForbidden, "This file is too large to be exported.", "exportSizeLimitExceeded"),
			"doc2": googleFailure(http.StatusNotFound, "File not found: doc2.", "notFound"),
			"doc3": googleFailure(http.StatusForbidden, "This file cannot be exported by the user.", "cannotExportFile"),
		})}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		sinks, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs)
		if err != nil || len(docs.offers) != 3 || len(docs.puts) != 0 || len(sinks["files"].rows) != 4 ||
			fmt.Sprint(docs.drops) != "[docs doc2 docs doc3 docs doc1]" {
			t.Fatalf("SyncPass = %v, offers = %q, puts = %v, drops = %v", err, docs.offers, docs.putNames(), docs.drops)
		}
	})
	// Drive lists whether the user may download a Doc, which exporting it is:
	// one they may not is never offered, so a full read removes what the stream holds of it.
	t.Run("offers no Doc the user may not download", func(t *testing.T) {
		w := &googleWorkspace{routes: docRoutes(t, nil)}
		w.routes["/drive/v3/files"] = func(r *http.Request) (int, string) {
			page := googleDocFiles[r.URL.Query().Get("pageToken")]
			return http.StatusOK, strings.Replace(page, `"version":"42"`, `"version":"42","capabilities":{"canDownload":false}`, 1)
		}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		sinks, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs)
		if err != nil || !slices.Equal(docs.offers, offers[:2]) || len(sinks["files"].rows) != 4 || len(w.requested("/drive/v3/files/doc1/")) != 0 {
			t.Fatalf("SyncPass = %v, offers = %q, exports = %v", err, docs.offers, w.requested("/drive/v3/files/"))
		}
	})
	// One Doc that won't export must not fail every sync at the same point.
	t.Run("skips a Doc Drive fails to export, counting it", func(t *testing.T) {
		noBackoff(t)
		before := testutil.ToFloat64(googleDocsSkipped)
		w := &googleWorkspace{routes: docRoutes(t, map[string]func(*http.Request) (int, string){
			"doc2": func(*http.Request) (int, string) { return http.StatusBadGateway, `` },
			"doc3": func(*http.Request) (int, string) { return 0, `` },
		})}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		if _, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs); err != nil || fmt.Sprint(docs.putNames()) != "[docs doc1]" || len(docs.drops) != 0 {
			t.Fatalf("SyncPass = %v, puts = %v, drops = %v", err, docs.putNames(), docs.drops)
		}
		if skipped := testutil.ToFloat64(googleDocsSkipped) - before; skipped != 2 {
			t.Fatalf("counted %v skipped", skipped)
		}
		if want := map[string]MissReason{"doc2": MissUnanswered, "doc3": MissUnanswered}; !maps.Equal(docs.missed, want) {
			t.Fatalf("missed %v, want %v", docs.missed, want)
		}
		if exports := len(w.requested("/drive/v3/files/doc2/export")); exports != 1+maxRetries {
			t.Fatalf("exported doc2 %d times, want it retried", exports)
		}
	})
	// That many in a row is Drive failing, not the Docs.
	t.Run("fails when Drive fails to export three Docs in a row", func(t *testing.T) {
		noBackoff(t)
		outage := func(*http.Request) (int, string) { return http.StatusServiceUnavailable, `{}` }
		w := &googleWorkspace{routes: docRoutes(t, map[string]func(*http.Request) (int, string){"doc1": outage, "doc2": outage, "doc3": outage})}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		if _, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs); refusalOf(err) != "could not reach Google; try again" || len(docs.puts) != 0 {
			t.Fatalf("SyncPass error = %v after %v, want a refusal", err, docs.putNames())
		}
	})
	t.Run("gives an export longer than a list's request", func(t *testing.T) {
		kind := googleAt(t, &googleWorkspace{})
		c, err := kind.client(googleSource())
		if err != nil || c.exports.Timeout != 2*time.Minute || kind.http.Timeout != 30*time.Second || c.exports.Transport != kind.http.Transport {
			t.Fatalf("client = %v, export timeout = %s, the kind's %s", err, c.exports.Timeout, kind.http.Timeout)
		}
	})
	for name, tc := range map[string]struct {
		answer func(*http.Request) (int, string)
		words  string
	}{
		"a refused token": {func(*http.Request) (int, string) { return http.StatusUnauthorized, `{}` },
			"Google refused the Drive API's access token for ada@acme.com; try again"},
		"a rate limit": {googleFailure(http.StatusForbidden, "Rate Limit Exceeded", "rateLimitExceeded"),
			"this service account has used up its Google rate limit; try again in a few minutes"},
		"a disabled API": {googleFailure(http.StatusForbidden, "Drive API is disabled", "accessNotConfigured"),
			"enable the Drive API in the service account's Google Cloud project"},
		"another error code": {googleFailure(http.StatusBadRequest, "Invalid Value", "invalid"),
			"Google returned HTTP 400 for /drive/v3/files/doc2/export"},
	} {
		t.Run("fails an export answered with "+name, func(t *testing.T) {
			noBackoff(t)
			w := &googleWorkspace{routes: docRoutes(t, map[string]func(*http.Request) (int, string){"doc2": tc.answer})}
			docs := &granolaDocs{want: map[string]bool{"docs": true}}
			if _, err := pass(t, googleAt(t, w), []Table{{Name: "files"}}, docs); refusalOf(err) != tc.words || len(docs.puts) != 0 {
				t.Fatalf("SyncPass error = %v after %v, want %q", err, docs.putNames(), tc.words)
			}
		})
	}
	t.Run("fails a Doc listed without its modified time", func(t *testing.T) {
		kind := googleAt(t, &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/drive/v3/drives": googleDrivesRoute(t, map[string]string{"": `{}`}),
			"/drive/v3/files": func(*http.Request) (int, string) {
				return http.StatusOK, `{"files":[{"id":"doc1","name":"Q3 plan","mimeType":"application/vnd.google-apps.document"}]}`
			},
		}})
		_, err := pass(t, kind, []Table{{Name: "files"}}, &granolaDocs{})
		if err == nil || !strings.Contains(err.Error(), "Doc doc1 is listed without its modifiedTime") {
			t.Fatalf("SyncPass error = %v, want the listing refused", err)
		}
	})
	t.Run("stops at Put's error", func(t *testing.T) {
		failed := errors.New("store down")
		docs := &granolaDocs{want: map[string]bool{"docs": true}, fail: failed}
		if _, err := pass(t, googleAt(t, &googleWorkspace{routes: docRoutes(t, nil)}), []Table{{Name: "files"}}, docs); !errors.Is(err, failed) ||
			len(docs.puts) != 1 {
			t.Fatalf("SyncPass error = %v after %d puts, want Put's at once", err, len(docs.puts))
		}
	})
	// One pass lists each API once for all its tables.
	t.Run("reads every table in one pass", func(t *testing.T) {
		routes := googleRoutes(t, 90)
		for path, route := range docRoutes(t, nil) {
			routes[path] = route
		}
		w := &googleWorkspace{routes: routes}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		sinks, err := pass(t, googleAt(t, w), allTables, docs)
		if err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		for name, sink := range sinks {
			counts[name] = len(sink.rows)
		}
		want := map[string]int{"users": 2, "files": 4, "calendars": 4, "calendar_events": 3, "event_attendees": 2}
		if fmt.Sprint(counts) != fmt.Sprint(want) || len(docs.puts) != 3 {
			t.Fatalf("rows = %v, puts = %v", counts, docs.putNames())
		}
		// The files' two pages, after their folders' two (for folder paths).
		if lists := len(w.requested("/admin/")) + len(w.requested("/drive/v3/files?")) + len(w.requested("/calendar/v3/users/")); lists != 7 {
			t.Fatalf("listed %v", w.requested("/"))
		}
	})
	// Sync has nowhere to Put documents, so it wants none and exports none.
	t.Run("reads the files through Sync without documents", func(t *testing.T) {
		w := &googleWorkspace{routes: docRoutes(t, nil)}
		kind := googleAt(t, w)
		sink := &rowSink{}
		if _, err := kind.Sync(ctx, googleSource(), Table{Name: "files"}, sink); err != nil || len(sink.rows) != 4 || len(w.requested("/drive/v3/files/")) != 0 {
			t.Fatalf("Sync = %v, rows = %v, exports = %v", err, sink.rows, w.requested("/drive/v3/files/"))
		}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		if _, err := kind.SyncDocuments(ctx, googleSource(), Table{Name: "files"}, &rowSink{}, docs); err != nil || len(docs.puts) != 3 {
			t.Fatalf("SyncDocuments = %v, puts = %v", err, docs.putNames())
		}
	})
}

// googleTranscriptFiles are Drive's files with transcripts: call1, a WebVTT
// file Drive types as one; call2, the newest, a .VTT it typed by its bytes,
// in a shared drive and with no owner; fake, a .vtt that holds no WebVTT;
// big, past googleTranscriptMaxBytes; locked, which its owner keeps viewers
// from downloading; and a Sheet named .vtt, which is no transcript.
const googleTranscriptFiles = `{"files":[
	{"id":"call1","name":"Weekly  sync.vtt","mimeType":"text/vtt","owners":[{"emailAddress":"Ada@acme.com"}],"size":"190",
		"modifiedTime":"2026-11-03T10:00:00Z","webViewLink":"https://drive.google.com/file/d/call1/view","version":"5"},
	{"id":"call2","name":"Board call.VTT","mimeType":"application/octet-stream","driveId":"drv1","size":"120",
		"modifiedTime":"2026-11-05T09:30:00Z","webViewLink":"https://drive.google.com/file/d/call2/view","version":"2"},
	{"id":"fake","name":"notes.vtt","mimeType":"text/vtt","size":"9","modifiedTime":"2026-11-04T08:00:00Z","version":"1"},
	{"id":"big","name":"all-hands.vtt","mimeType":"text/vtt","size":"20000000","modifiedTime":"2026-11-06T08:00:00Z","version":"1"},
	{"id":"locked","name":"1-1.vtt","mimeType":"text/vtt","size":"90","modifiedTime":"2026-11-07T08:00:00Z","version":"1",
		"capabilities":{"canDownload":false}},
	{"id":"sheet1","name":"Budget.vtt","mimeType":"application/vnd.google-apps.drawing","modifiedTime":"2026-11-08T10:00:00Z","version":"9"}]}`

// googleTranscriptBodies are what downloading each transcript gives.
var googleTranscriptBodies = map[string]string{
	"call1": "WEBVTT\r\n\r\n00:00:01.000 --> 00:00:03.000\r\n<v Ada Lovelace>Globex wants three years.\r\n",
	"call2": "WEBVTT\n\n1\n00:00:02.000 --> 00:00:04.000\n<v Grace Hopper>Initech renews in March.\n",
	"fake":  "not vtt\n",
}

func TestGoogleTranscripts(t *testing.T) {
	ctx := context.Background()
	routes := func(t *testing.T, answers map[string]func(*http.Request) (int, string)) map[string]func(*http.Request) (int, string) {
		routes := map[string]func(*http.Request) (int, string){
			"/drive/v3/files":  func(*http.Request) (int, string) { return http.StatusOK, googleTranscriptFiles },
			"/drive/v3/drives": googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`}),
		}
		for id, body := range googleTranscriptBodies {
			routes["/drive/v3/files/"+id] = func(r *http.Request) (int, string) {
				if r.URL.RawQuery != "alt=media&supportsAllDrives=true" {
					t.Errorf("download query = %s", r.URL.RawQuery)
				}
				if answer := answers[id]; answer != nil {
					return answer(r)
				}
				return http.StatusOK, body
			}
		}
		return routes
	}
	pass := func(t *testing.T, w *googleWorkspace, docs DocumentWriter) (*rowSink, error) {
		t.Helper()
		sink := &rowSink{}
		_, err := googleAt(t, w).SyncPass(ctx, googleSource(), []Table{{Name: "files"}}, map[string]RowWriter{"files": sink}, docs)
		return sink, err
	}

	t.Run("downloads each transcript it wants, newest first, with a note of where it is", func(t *testing.T) {
		w := &googleWorkspace{routes: routes(t, nil)}
		docs := &granolaDocs{want: map[string]bool{"transcripts": true}}
		sink, err := pass(t, w, docs)
		if err != nil || len(sink.rows) != 6 {
			t.Fatalf("SyncPass = %v, rows = %d", err, len(sink.rows))
		}
		for _, row := range sink.rows {
			var want any
			if row["file_id"] == "big" {
				want = "too_large"
			}
			if row["document_exclusion"] != want {
				t.Fatalf("exclusion of %v = %v", row["file_id"], row["document_exclusion"])
			}
		}
		if fmt.Sprint(docs.offers) != "[transcripts call2 1|2026-11-05T09:30:00Z|2|482284250ee8a251 "+
			"transcripts fake 1|2026-11-04T08:00:00Z|1|bfe0d4797327ff7f transcripts call1 1|2026-11-03T10:00:00Z|5|454f1a88afac850f]" {
			t.Fatalf("offers = %q", docs.offers)
		}
		if fmt.Sprint(docs.drops) != "[transcripts fake]" || fmt.Sprint(docs.putNames()) != "[transcripts call2 transcripts call1]" {
			t.Fatalf("drops = %v, puts = %v", docs.drops, docs.putNames())
		}
		call2, call1 := docs.puts[0].doc, docs.puts[1].doc
		if string(call2.Text) != "WEBVTT\n\nNOTE\nBoard call.VTT\nLast modified: 2026-11-05 09:30 UTC\nFile id: call2\n\n"+
			"1\n00:00:02.000 --> 00:00:04.000\n<v Grace Hopper>Initech renews in March.\n" ||
			call2.Title != "Board call.VTT" || call2.URL != "https://drive.google.com/file/d/call2/view" ||
			!call2.At.Equal(time.Date(2026, 11, 5, 9, 30, 0, 0, time.UTC)) {
			t.Fatalf("call2 = %+v\n%s", call2, call2.Text)
		}
		if got := string(transcript.Text(call1.Text)); got != "Weekly sync.vtt\nOwner: ada@acme.com\nLast modified: 2026-11-03 10:00 UTC\n"+
			"File id: call1\n\n[00:00:01] Ada Lovelace: Globex wants three years.\n" || call1.Title != "Weekly sync.vtt" {
			t.Fatalf("call1 reads as %q", got)
		}
		if asked := w.requested("/drive/v3/files/"); fmt.Sprint(asked) != "[/drive/v3/files/call2?alt=media&supportsAllDrives=true "+
			"/drive/v3/files/fake?alt=media&supportsAllDrives=true /drive/v3/files/call1?alt=media&supportsAllDrives=true]" {
			t.Fatalf("downloads = %v", asked)
		}
	})
	t.Run("downloads only the transcripts it wants", func(t *testing.T) {
		w := &googleWorkspace{routes: routes(t, nil)}
		docs := &granolaDocs{want: map[string]bool{"docs": true}}
		if _, err := pass(t, w, docs); err != nil || len(docs.offers) != 3 || len(docs.puts) != 0 || len(w.requested("/drive/v3/files/")) != 0 {
			t.Fatalf("SyncPass = %v, offers = %q, downloads = %v", err, docs.offers, w.requested("/drive/v3/files/"))
		}
	})
	t.Run("drops a transcript Drive won't give the user, and skips one it fails to", func(t *testing.T) {
		noBackoff(t)
		before := testutil.ToFloat64(googleDocsSkipped)
		w := &googleWorkspace{routes: routes(t, map[string]func(*http.Request) (int, string){
			"call1": googleFailure(http.StatusForbidden, "The user has not granted the app read access to the file.", "cannotDownloadFile"),
			"call2": func(*http.Request) (int, string) { return http.StatusBadGateway, `` },
		})}
		docs := &granolaDocs{want: map[string]bool{"transcripts": true}}
		if _, err := pass(t, w, docs); err != nil || len(docs.puts) != 0 || fmt.Sprint(docs.drops) != "[transcripts fake transcripts call1]" {
			t.Fatalf("SyncPass = %v, puts = %v, drops = %v", err, docs.putNames(), docs.drops)
		}
		if skipped := testutil.ToFloat64(googleDocsSkipped) - before; skipped != 1 {
			t.Fatalf("skipped %v, want call2", skipped)
		}
	})
	t.Run("fails a transcript listed without its modified time", func(t *testing.T) {
		w := &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/drive/v3/drives": googleDrivesRoute(t, map[string]string{"": `{}`}),
			"/drive/v3/files": func(*http.Request) (int, string) {
				return http.StatusOK, `{"files":[{"id":"call1","name":"Sync.vtt","mimeType":"text/vtt"}]}`
			},
		}}
		if _, err := pass(t, w, &granolaDocs{}); err == nil || !strings.Contains(err.Error(), "transcript call1 is listed without its modifiedTime") {
			t.Fatalf("SyncPass error = %v, want the listing refused", err)
		}
	})
}

// googlePDFFiles are Drive's PDFs: contract, a shared drive's scan, the
// newest, one Drive refuses to give since the listing, and four withheld:
// one its owner keeps viewers from downloading, one listed with no size,
// one over googlePDFMaxBytes, and one named .vtt that is a PDF. A .pdf name
// on another type is no PDF.
const googlePDFFiles = `{"files":[
	{"id":"contract","name":"Globex  MSA.pdf","mimeType":"application/pdf","owners":[{"emailAddress":"Ada@acme.com"}],"size":"21",
		"modifiedTime":"2026-11-03T10:00:00Z","webViewLink":"https://drive.google.com/file/d/contract/view","version":"5"},
	{"id":"scan","name":"Signed order.pdf","mimeType":"application/pdf","driveId":"drv1","size":"14",
		"modifiedTime":"2026-11-05T09:30:00Z","webViewLink":"https://drive.google.com/file/d/scan/view","version":"2"},
	{"id":"gone","name":"Old.pdf","mimeType":"application/pdf","size":"9","modifiedTime":"2026-11-04T08:00:00Z","version":"1"},
	{"id":"locked","name":"Board.pdf","mimeType":"application/pdf","size":"90","modifiedTime":"2026-11-07T08:00:00Z","version":"1",
		"capabilities":{"canDownload":false}},
	{"id":"nosize","name":"Shortcut.pdf","mimeType":"application/pdf","modifiedTime":"2026-11-07T08:00:00Z","version":"1"},
	{"id":"big","name":"Annual report.pdf","mimeType":"application/pdf","size":"3145729","modifiedTime":"2026-11-07T08:00:00Z","version":"1"},
	{"id":"misnamed","name":"call.vtt","mimeType":"application/pdf","size":"21","modifiedTime":"2026-11-01T08:00:00Z","version":"1"},
	{"id":"notpdf","name":"Notes.pdf","mimeType":"application/vnd.google-apps.document","modifiedTime":"2026-10-01T08:00:00Z","version":"1"}]}`

// googlePDFBodies are what downloading each PDF gives: bytes that are no
// UTF-8, as a PDF's are.
var googlePDFBodies = map[string]string{
	"contract": "%PDF-1.7\n\xe2\xe3\xcf\xd3 Globex",
	"scan":     "%PDF-1.4\n\x00\xff scan",
	"misnamed": "%PDF-1.7\n\xe2\xe3\xcf\xd3 Globex",
}

func TestGooglePDFs(t *testing.T) {
	ctx := context.Background()
	routes := func(t *testing.T, answers map[string]func(*http.Request) (int, string)) map[string]func(*http.Request) (int, string) {
		routes := map[string]func(*http.Request) (int, string){
			"/drive/v3/files":      func(*http.Request) (int, string) { return http.StatusOK, googlePDFFiles },
			"/drive/v3/drives":     googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`}),
			"/drive/v3/files/gone": googleFailure(http.StatusNotFound, "File not found: gone.", "notFound"),
		}
		for id, body := range googlePDFBodies {
			routes["/drive/v3/files/"+id] = func(r *http.Request) (int, string) {
				if r.URL.RawQuery != "alt=media&supportsAllDrives=true" {
					t.Errorf("download query = %s", r.URL.RawQuery)
				}
				if answer := answers[id]; answer != nil {
					return answer(r)
				}
				return http.StatusOK, body
			}
		}
		return routes
	}
	pass := func(t *testing.T, w *googleWorkspace, docs DocumentWriter) (*rowSink, error) {
		t.Helper()
		sink := &rowSink{}
		_, err := googleAt(t, w).SyncPass(ctx, googleSource(), []Table{{Name: "files"}}, map[string]RowWriter{"files": sink}, docs)
		return sink, err
	}
	// offered are the offers' stream and id, without their versions.
	offered := func(docs *granolaDocs) []string {
		var out []string
		for _, offer := range docs.offers {
			out = append(out, strings.Join(strings.Fields(offer)[:2], " "))
		}
		return out
	}

	t.Run("downloads each PDF it wants, newest first, and puts its bytes as they are", func(t *testing.T) {
		w := &googleWorkspace{routes: routes(t, nil)}
		docs := &granolaDocs{want: map[string]bool{"pdfs": true}}
		sink, err := pass(t, w, docs)
		if err != nil || len(sink.rows) != 8 {
			t.Fatalf("SyncPass = %v, rows = %d", err, len(sink.rows))
		}
		// The withheld are not offered, so a full read removes what the stream holds of them.
		if got := offered(docs); fmt.Sprint(got) != "[pdfs scan pdfs gone pdfs contract pdfs misnamed docs notpdf]" {
			t.Fatalf("offers = %q", docs.offers)
		}
		if !strings.HasPrefix(docs.offers[2], "pdfs contract 1|2026-11-03T10:00:00Z|5|") {
			t.Fatalf("contract's version = %q", docs.offers[2])
		}
		if fmt.Sprint(docs.drops) != "[pdfs gone]" || fmt.Sprint(docs.putNames()) != "[pdfs scan pdfs contract pdfs misnamed]" {
			t.Fatalf("drops = %v, puts = %v", docs.drops, docs.putNames())
		}
		contract := docs.puts[1].doc
		if string(contract.Text) != googlePDFBodies["contract"] || contract.Title != "Globex MSA.pdf" ||
			contract.URL != "https://drive.google.com/file/d/contract/view" || !contract.At.Equal(time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)) {
			t.Fatalf("contract = %+v", contract)
		}
		if string(docs.puts[0].doc.Text) != googlePDFBodies["scan"] {
			t.Fatalf("scan = %q", docs.puts[0].doc.Text)
		}
		// Only the file over the cap says why its row has no document.
		excluded := map[any]any{}
		for _, row := range sink.rows {
			if row["document_exclusion"] != nil {
				excluded[row["file_id"]] = row["document_exclusion"]
			}
		}
		if fmt.Sprint(excluded) != "map[big:too_large]" {
			t.Fatalf("exclusions = %v", excluded)
		}
		for _, id := range []string{"locked", "nosize", "big"} {
			if asked := w.requested("/drive/v3/files/" + id); len(asked) != 0 {
				t.Fatalf("downloaded withheld %s: %v", id, asked)
			}
		}
	})
	t.Run("downloads only the PDFs it wants", func(t *testing.T) {
		w := &googleWorkspace{routes: routes(t, nil)}
		docs := &granolaDocs{want: map[string]bool{"transcripts": true}}
		if _, err := pass(t, w, docs); err != nil || len(docs.offers) != 5 || len(docs.puts) != 0 || len(w.requested("/drive/v3/files/")) != 0 {
			t.Fatalf("SyncPass = %v, offers = %q, downloads = %v", err, docs.offers, w.requested("/drive/v3/files/"))
		}
	})
	t.Run("versions a PDF by its name, owner and link too, which its bytes don't show", func(t *testing.T) {
		renamed := func(*http.Request) (int, string) {
			return http.StatusOK, strings.Replace(googlePDFFiles, `"Globex  MSA.pdf"`, `"Globex MSA (signed).pdf"`, 1)
		}
		before, after := &granolaDocs{}, &granolaDocs{}
		if _, err := pass(t, &googleWorkspace{routes: routes(t, nil)}, before); err != nil {
			t.Fatal(err)
		}
		w := &googleWorkspace{routes: routes(t, nil)}
		w.routes["/drive/v3/files"] = renamed
		if _, err := pass(t, w, after); err != nil {
			t.Fatal(err)
		}
		if before.offers[2] == after.offers[2] || before.offers[1] != after.offers[1] {
			t.Fatalf("offers before = %q, after = %q", before.offers, after.offers)
		}
	})
	t.Run("skips a PDF Drive fails to give, keeping what its stream holds", func(t *testing.T) {
		noBackoff(t)
		before := testutil.ToFloat64(googleDocsSkipped)
		w := &googleWorkspace{routes: routes(t, map[string]func(*http.Request) (int, string){
			"contract": func(*http.Request) (int, string) { return http.StatusBadGateway, `` },
		})}
		docs := &granolaDocs{want: map[string]bool{"pdfs": true}}
		if _, err := pass(t, w, docs); err != nil || fmt.Sprint(docs.putNames()) != "[pdfs scan pdfs misnamed]" ||
			fmt.Sprint(docs.drops) != "[pdfs gone]" {
			t.Fatalf("SyncPass = %v, puts = %v, drops = %v", err, docs.putNames(), docs.drops)
		}
		if skipped := testutil.ToFloat64(googleDocsSkipped) - before; skipped != 1 {
			t.Fatalf("skipped %v, want contract", skipped)
		}
	})
	t.Run("fails a PDF listed without its modified time", func(t *testing.T) {
		w := &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
			"/drive/v3/drives": googleDrivesRoute(t, map[string]string{"": `{}`}),
			"/drive/v3/files": func(*http.Request) (int, string) {
				return http.StatusOK, `{"files":[{"id":"p1","name":"a.pdf","mimeType":"application/pdf","size":"10"}]}`
			},
		}}
		if _, err := pass(t, w, &granolaDocs{}); err == nil || !strings.Contains(err.Error(), "PDF p1 is listed without its modifiedTime") {
			t.Fatalf("SyncPass error = %v, want the listing refused", err)
		}
	})
}

// googleTree is a Drive by corpus: in the user's, My Drive (0Amy) holds Top,
// with Sub and Deep under it, and Other; a folder shared with the user
// whose parent they can't read (Lone); a Doc in Top, a PDF in Deep, a Doc
// in Other and a Sheet in Lone. Shared drive drv1 holds Legal, with
// Contracts under it, a Sheet in Contracts and a deck at its top.
var googleTree = map[string][]string{
	"user": {
		`{"id":"top","name":"Top","mimeType":"` + googleFolderType + `","parents":["0Amy"]}`,
		`{"id":"sub","name":"Sub","mimeType":"` + googleFolderType + `","parents":["top"]}`,
		`{"id":"deep","name":"Deep","mimeType":"` + googleFolderType + `","parents":["sub"]}`,
		`{"id":"other","name":"Other","mimeType":"` + googleFolderType + `","parents":["0Amy"]}`,
		`{"id":"lone","name":"Lone","mimeType":"` + googleFolderType + `"}`,
		`{"id":"docTop","name":"Plan","mimeType":"` + googleDocType + `","parents":["top"],"modifiedTime":"2026-10-20T10:00:00Z","version":"4"}`,
		`{"id":"pdfDeep","name":"terms.pdf","mimeType":"application/pdf","parents":["deep"],"modifiedTime":"2026-10-21T10:00:00Z","size":"9","version":"2"}`,
		`{"id":"docOther","name":"Diary","mimeType":"` + googleDocType + `","parents":["other"],"modifiedTime":"2026-10-22T10:00:00Z","version":"8"}`,
		`{"id":"sheetLone","name":"Budget","mimeType":"application/vnd.google-apps.drawing","parents":["lone"]}`,
	},
	"drv1": {
		`{"id":"legal","name":"Legal","mimeType":"` + googleFolderType + `","driveId":"drv1","parents":["drv1"]}`,
		`{"id":"contracts","name":"Contracts","mimeType":"` + googleFolderType + `","driveId":"drv1","parents":["legal"]}`,
		`{"id":"sheetC","name":"Renewals","mimeType":"application/vnd.google-apps.drawing","driveId":"drv1","parents":["contracts"]}`,
		`{"id":"deckD","name":"Pitch","mimeType":"application/vnd.google-apps.drawing","driveId":"drv1","parents":["drv1"]}`,
	},
}

// googleInParents is a folder a Drive query lists the children of.
var googleInParents = regexp.MustCompile(`'([^']+)' in parents`)

// googleTreeRoute serves files's listings by corpus, as Drive filters them
// by q: every file for trashed=false, else the children of the folders it
// names, the folders among them alone when it asks for folders. A corpus
// files lacks is a shared drive the user is not in.
func googleTreeRoute(t *testing.T, files map[string][]string) func(*http.Request) (int, string) {
	return func(r *http.Request) (int, string) {
		q := r.URL.Query()
		corpus := q.Get("corpora")
		if corpus == "drive" {
			corpus = q.Get("driveId")
		}
		if _, ok := files[corpus]; !ok {
			return googleFailure(http.StatusNotFound, "Shared drive not found: "+corpus, "notFound")(r)
		}
		query, fields := q.Get("q"), googleFileFields
		rest, folders := strings.CutPrefix(query, "mimeType='"+googleFolderType+"' and ")
		switch {
		case query == googleFolderIndex:
			fields, rest = googleFolderIndexFields, "trashed=false"
		case folders:
			fields = "nextPageToken,incompleteSearch,files(id,mimeType)"
		}
		parents := googleInParents.FindAllStringSubmatch(rest, -1)
		if rest != "trashed=false" && (!strings.HasPrefix(rest, "trashed=false and (") || len(parents) == 0 || len(parents) > googleParentsPerQuery) ||
			q.Get("fields") != fields || q.Get("includeItemsFromAllDrives") != "true" || q.Get("supportsAllDrives") != "true" {
			t.Errorf("files query = %s", r.URL.RawQuery)
		}
		var listed []string
		for _, f := range files[corpus] {
			var file struct {
				MimeType string
				Parents  []string
			}
			if err := json.Unmarshal([]byte(f), &file); err != nil {
				t.Fatal(err)
			}
			if rest != "trashed=false" && !slices.ContainsFunc(parents, func(m []string) bool { return slices.Contains(file.Parents, m[1]) }) ||
				folders && file.MimeType != googleFolderType {
				continue
			}
			listed = append(listed, f)
		}
		return http.StatusOK, `{"files":[` + strings.Join(listed, ",") + `]}`
	}
}

// googleTreeRoutes serve googleTree's listings and each of its folders,
// drv1's top folder included, as Drive shows one by its id.
func googleTreeRoutes(t *testing.T) map[string]func(*http.Request) (int, string) {
	routes := map[string]func(*http.Request) (int, string){"/drive/v3/files": googleTreeRoute(t, googleTree)}
	folders := []string{`{"id":"drv1","name":"Legal team","mimeType":"` + googleFolderType + `","driveId":"drv1"}`}
	for _, f := range slices.Concat(googleTree["user"], googleTree["drv1"]) {
		if strings.Contains(f, `"mimeType":"`+googleFolderType+`"`) {
			folders = append(folders, f)
		}
	}
	for _, f := range folders {
		var folder struct{ ID string }
		_ = json.Unmarshal([]byte(f), &folder)
		routes["/drive/v3/files/"+folder.ID] = googleFolderRoute(t, f)
	}
	return routes
}

// googleScoped is googleSource reading only folders.
func googleScoped(folders ...string) Source {
	src := googleSource()
	ids, _ := json.Marshal(folders)
	src.Settings = json.RawMessage(`{"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":` + string(ids) + `}}`)
	return src
}

// googleFolderRoute answers a chosen folder's metadata, as Drive shows it:
// a folder the user can read, file, unless it is one of Drive's answers.
func googleFolderRoute(t *testing.T, file string) func(*http.Request) (int, string) {
	return func(r *http.Request) (int, string) {
		// A chosen folder, or one a change read looks up for its name.
		if q := r.URL.Query(); q.Get("supportsAllDrives") != "true" ||
			q.Get("fields") != googleFileFieldList+",trashed" && q.Get("fields") != "id,name,mimeType,parents" {
			t.Errorf("folder query = %s", r.URL.RawQuery)
		}
		if strings.HasPrefix(file, "{") {
			return http.StatusOK, file
		}
		return http.StatusOK, `{"id":"` + path.Base(r.URL.Path) + `","mimeType":"` + googleFolderType + `"` + file + `}`
	}
}

func TestGoogleFolders(t *testing.T) {
	ctx := context.Background()
	key, _ := googleTestKey()
	kind := kindOf(t, catalogFor("http://unused"), "google")
	prepare := func(folders string) (string, error) {
		settings, err := kind.Prepare(Source{Secret: key, Settings: json.RawMessage(`{"subject":"ada@acme.com","drive_folders":` + folders + `}`)})
		return string(settings), err
	}

	t.Run("stores the folders trimmed, each once, in the order given", func(t *testing.T) {
		got, err := prepare(`{"folder_ids":[" 1AbC_d-9 ","0ADrv1","1AbC_d-9"]}`)
		if want := `{"subject":"ada@acme.com","event_days":90,"drive_folders":{"folder_ids":["1AbC_d-9","0ADrv1"]}}`; err != nil || got != want {
			t.Fatalf("Prepare = (%s, %v), want %s", got, err, want)
		}
		// Without folders it reads every file, and stores none.
		if got, err := kind.Prepare(Source{Secret: key, Settings: googleSettings}); err != nil || strings.Contains(string(got), "drive_folders") {
			t.Fatalf("Prepare = (%s, %v)", got, err)
		}
	})
	t.Run("refuses an empty scope, never reading it as every folder", func(t *testing.T) {
		for _, folders := range []string{`{}`, `{"folder_ids":[]}`, `{"folder_ids":null}`} {
			var invalidErr *InvalidError
			if _, err := prepare(folders); !errors.As(err, &invalidErr) ||
				invalidErr.Message != "choose at least one Drive folder, or leave the folders out to read every file the user can open" {
				t.Errorf("Prepare(%s) error = %v", folders, err)
			}
		}
	})
	t.Run("refuses what is no Drive id, and more than 50 folders", func(t *testing.T) {
		for folders, message := range map[string]string{
			`{"folder_ids":["https://drive.google.com/drive/folders/1AbC"]}`: `a Drive folder is named by its id, the part of its link after /folders/: "https://drive.google.com/drive/folders/1AbC" is not one`,
			`{"folder_ids":["1AbC"," "]}`:                                    `a Drive folder is named by its id, the part of its link after /folders/: "" is not one`,
			`{"folder_ids":["it's"]}`:                                        `a Drive folder is named by its id, the part of its link after /folders/: "it's" is not one`,
			`{"folder_ids":["` + strings.Repeat("a", 129) + `"]}`:            `a Drive folder is named by its id, the part of its link after /folders/: "` + strings.Repeat("a", 129) + `" is not one`,
			`{"folder_ids":["f1"],"tables":[]}`:                              "this connector takes only its key, the user it acts as, how many days of past events to keep and which Drive folders to read",
			`{"folder_ids":"f1"}`:                                            "this connector takes only its key, the user it acts as, how many days of past events to keep and which Drive folders to read",
		} {
			var invalidErr *InvalidError
			if _, err := prepare(folders); !errors.As(err, &invalidErr) || invalidErr.Message != message {
				t.Errorf("Prepare(%s) error = %v, want %q", folders, err, message)
			}
		}
		ids := make([]string, 51)
		for i := range ids {
			ids[i] = fmt.Sprintf("f%d", i)
		}
		raw, _ := json.Marshal(ids)
		var invalidErr *InvalidError
		if _, err := prepare(`{"folder_ids":` + string(raw) + `}`); !errors.As(err, &invalidErr) || invalidErr.Message != "choose at most 50 Drive folders" {
			t.Fatalf("Prepare(51 folders) error = %v", err)
		}
		// 50, a repeat among them, are fine.
		raw, _ = json.Marshal(append(ids[:50], "f0"))
		if _, err := prepare(`{"folder_ids":` + string(raw) + `}`); err != nil {
			t.Fatalf("Prepare(50 folders) = %v", err)
		}
	})

	t.Run("tests that the user can read each folder, a shared drive's included", func(t *testing.T) {
		routes := googleProbed(t)
		routes["/drive/v3/files/top"] = googleFolderRoute(t, `,"trashed":false`)
		routes["/drive/v3/files/drv1"] = googleFolderRoute(t, `,"driveId":"drv1"`)
		w := &googleWorkspace{routes: routes}
		if _, err := googleAt(t, w).Discover(ctx, googleScoped("top", "drv1")); err != nil {
			t.Fatal(err)
		}
		if asked := w.requested("/drive/v3/files/"); len(asked) != 2 {
			t.Fatalf("asked %v", asked)
		}
		// Without folders, none is asked.
		w = &googleWorkspace{routes: googleProbed(t)}
		if _, err := googleAt(t, w).Discover(ctx, googleSource()); err != nil || len(w.requested("/drive/v3/files/")) != 0 {
			t.Fatalf("Discover = %v after %v", err, w.requested("/drive/v3/files/"))
		}
	})
	t.Run("refuses a folder the user can't read, saying which", func(t *testing.T) {
		for name, tc := range map[string]struct {
			route   func(*http.Request) (int, string)
			message string
		}{
			"not found": {googleFailure(http.StatusNotFound, "File not found: gone.", "notFound"),
				"this service account cannot read Drive folder gone as ada@acme.com; check its id and that it is shared with them"},
			"forbidden": {googleFailure(http.StatusForbidden, "The user does not have sufficient permissions", "insufficientFilePermissions"),
				"this service account cannot read Drive folder gone as ada@acme.com; check its id and that it is shared with them"},
			"a file": {func(*http.Request) (int, string) { return http.StatusOK, `{"id":"gone","mimeType":"application/pdf"}` },
				"Drive file gone is not a folder; name a folder by the part of its link after /folders/"},
			"no file": {func(*http.Request) (int, string) { return http.StatusOK, `null` },
				"Drive file gone is not a folder; name a folder by the part of its link after /folders/"},
			"in the trash": {googleFolderRoute(t, `,"trashed":true`),
				"Drive folder gone is in the trash; restore it, or leave it out of the folders"},
		} {
			routes := googleProbed(t)
			routes["/drive/v3/files/top"] = googleFolderRoute(t, "")
			routes["/drive/v3/files/gone"] = tc.route
			if _, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, googleScoped("top", "gone")); refusalOf(err) != tc.message {
				t.Errorf("%s: Discover error = %v, want %q", name, err, tc.message)
			}
		}
		// Drive's other failures are said as Google says them.
		for name, route := range map[string]func(*http.Request) (int, string){
			"no JSON":   func(*http.Request) (int, string) { return http.StatusOK, `not json` },
			"a failure": googleFailure(http.StatusBadRequest, "Invalid Value", "invalid"),
		} {
			routes := googleProbed(t)
			routes["/drive/v3/files/top"] = route
			if _, err := googleAt(t, &googleWorkspace{routes: routes}).Discover(ctx, googleScoped("top")); err == nil {
				t.Errorf("%s: Discover took the folder", name)
			}
		}
	})
	// A sync reads the folders it can (files), and Calendar and the
	// Directory with them: a folder gone since a test fails none of it.
	t.Run("asks for no folder in a sync's discovery", func(t *testing.T) {
		w := &googleWorkspace{routes: googleProbed(t)}
		src := googleScoped("gone")
		src.ForSync = true
		d, err := googleAt(t, w).Discover(ctx, src)
		if err != nil || !slices.Contains(tableNames(d), "files") || len(w.requested("/drive/v3/files/")) != 0 {
			t.Fatalf("Discover = (%v, %v) after %v", tableNames(d), err, w.requested("/drive/v3/files/"))
		}
	})
	// A Drive the user can't read has no files table: nothing to scope.
	t.Run("asks for no folder when Drive is unreadable", func(t *testing.T) {
		w := &googleWorkspace{routes: googleProbed(t), tokens: map[string]func() (int, string){googleDrive.scope: func() (int, string) {
			return http.StatusUnauthorized, `{"error":"unauthorized_client","error_description":"Client is unauthorized to retrieve access tokens using this method."}`
		}}}
		d, err := googleAt(t, w).Discover(ctx, googleScoped("top"))
		if err != nil || slices.Contains(tableNames(d), "files") || len(w.requested("/drive/")) != 0 {
			t.Fatalf("Discover = (%v, %v) after %v", tableNames(d), err, w.requested("/drive/"))
		}
	})

	// read reads the files table and its documents under src from routes,
	// googleTree's when nil.
	read := func(t *testing.T, src Source, routes map[string]func(*http.Request) (int, string)) ([]string, *googleDocs, *googleWorkspace) {
		t.Helper()
		if routes == nil {
			routes = googleTreeRoutes(t)
		}
		maps.Copy(routes, map[string]func(*http.Request) (int, string){
			"/drive/v3/files/docTop/export":   func(*http.Request) (int, string) { return http.StatusOK, "Plan." },
			"/drive/v3/files/docOther/export": func(*http.Request) (int, string) { return http.StatusOK, "Diary." },
			"/drive/v3/files/pdfDeep":         func(*http.Request) (int, string) { return http.StatusOK, "%PDF-1.7" },
		})
		w := &googleWorkspace{routes: routes}
		sink, docs := &rowSink{}, &googleDocs{}
		if _, err := googleAt(t, w).SyncPass(ctx, src, []Table{{Name: "files"}}, map[string]RowWriter{"files": sink}, docs); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, row := range sink.rows {
			ids = append(ids, fmt.Sprint(row["file_id"]))
		}
		return ids, docs, w
	}
	putIDs := func(docs *googleDocs) []string {
		var ids []string
		for _, p := range docs.puts {
			ids = append(ids, p.ExternalID)
		}
		return ids
	}
	// listings are the queries of the files listings w was asked.
	listings := func(w *googleWorkspace) []string {
		var qs []string
		for _, a := range w.requested("/drive/v3/files?") {
			u, _ := url.Parse(a)
			qs = append(qs, u.Query().Get("corpora")+u.Query().Get("driveId")+": "+u.Query().Get("q"))
		}
		return qs
	}
	t.Run("lists only what the folders hold, a level at a time", func(t *testing.T) {
		rows, docs, w := read(t, googleScoped("top"), nil)
		if fmt.Sprint(rows) != "[top sub docTop deep pdfDeep]" || fmt.Sprint(putIDs(docs)) != "[pdfDeep docTop]" {
			t.Fatalf("rows = %v, puts = %v", rows, putIDs(docs))
		}
		// Nothing outside the folders is listed, nor the shared drives.
		if got := listings(w); !slices.Equal(got, []string{
			"user: trashed=false and ('top' in parents)",
			"user: trashed=false and ('sub' in parents)",
			"user: trashed=false and ('deep' in parents)",
		}) || len(w.requested("/drive/v3/drives")) != 0 {
			t.Fatalf("listed %q, asked %v", got, w.requested("/drive/"))
		}
		if exported := w.requested("/drive/v3/files/docOther"); len(exported) != 0 {
			t.Fatalf("exported %v", exported)
		}
	})
	t.Run("reads a folder of a shared drive, and a whole shared drive by its id", func(t *testing.T) {
		rows, docs, w := read(t, googleScoped("legal"), nil)
		if fmt.Sprint(rows) != "[legal contracts sheetC]" || len(docs.puts) != 0 ||
			!slices.Equal(listings(w)[:1], []string{"drivedrv1: trashed=false and ('legal' in parents)"}) {
			t.Fatalf("legal: rows = %v, puts = %v, listed %q", rows, putIDs(docs), listings(w))
		}
		// A shared drive's top folder has no row, as no listing shows it.
		if rows, _, _ := read(t, googleScoped("drv1"), nil); fmt.Sprint(rows) != "[legal deckD contracts sheetC]" {
			t.Fatalf("drv1: rows = %v", rows)
		}
		if rows, _, w := read(t, googleScoped("deep", "lone"), nil); fmt.Sprint(rows) != "[deep lone pdfDeep sheetLone]" ||
			!slices.Equal(listings(w), []string{"user: trashed=false and ('deep' in parents or 'lone' in parents)"}) {
			t.Fatalf("deep and lone: rows = %v, listed %q", rows, listings(w))
		}
	})
	t.Run("walks a folder chosen inside another once", func(t *testing.T) {
		rows, _, w := read(t, googleScoped("top", "sub"), nil)
		if fmt.Sprint(rows) != "[top sub deep docTop pdfDeep]" || !slices.Equal(listings(w), []string{
			"user: trashed=false and ('top' in parents or 'sub' in parents)",
			"user: trashed=false and ('deep' in parents)",
		}) {
			t.Fatalf("rows = %v, listed %q", rows, listings(w))
		}
	})
	t.Run("lists the children of 25 folders at most at a time", func(t *testing.T) {
		var tree []string
		var ids []string
		routes := map[string]func(*http.Request) (int, string){}
		for i := range 30 {
			id := fmt.Sprintf("f%d", i)
			ids = append(ids, id)
			folder := `{"id":"` + id + `","name":"F","mimeType":"` + googleFolderType + `","parents":["0Amy"]}`
			tree = append(tree, folder, `{"id":"s`+id+`","name":"S","mimeType":"application/vnd.google-apps.drawing","parents":["`+id+`"]}`)
			routes["/drive/v3/files/"+id] = googleFolderRoute(t, folder)
		}
		routes["/drive/v3/files"] = googleTreeRoute(t, map[string][]string{"user": tree})
		rows, _, w := read(t, googleScoped(ids...), routes)
		if len(rows) != 60 || len(listings(w)) != 2 || strings.Count(listings(w)[0], " in parents") != 25 {
			t.Fatalf("rows = %v, listed %q", rows, listings(w))
		}
	})
	// A folder a test would refuse, gone since, takes its files out, and
	// leaves the others to read; with none left, nothing is read.
	t.Run("leaves out a folder Drive doesn't show", func(t *testing.T) {
		routes := googleTreeRoutes(t)
		routes["/drive/v3/files/gone"] = googleFailure(http.StatusNotFound, "File not found: gone.", "notFound")
		routes["/drive/v3/files/sub"] = googleFolderRoute(t, `,"trashed":true`)
		rows, docs, w := read(t, googleScoped("gone", "sub", "lone"), routes)
		if fmt.Sprint(rows) != "[lone sheetLone]" || len(docs.puts) != 0 || len(listings(w)) != 1 {
			t.Fatalf("rows = %v, listed %q", rows, listings(w))
		}
		routes = googleTreeRoutes(t)
		routes["/drive/v3/files/gone"] = googleFailure(http.StatusNotFound, "File not found: gone.", "notFound")
		if rows, docs, w := read(t, googleScoped("gone"), routes); len(rows) != 0 || len(docs.offers) != 0 || len(listings(w)) != 0 {
			t.Fatalf("rows = %v, offers = %v, listed %q", rows, docs.offers, listings(w))
		}
	})
	// As a read without folders skips a shared drive whose listing is refused.
	t.Run("skips a folder of a shared drive the user is not in", func(t *testing.T) {
		routes := googleTreeRoutes(t)
		routes["/drive/v3/files/far"] = googleFolderRoute(t, `,"driveId":"drv2"`)
		if rows, _, _ := read(t, googleScoped("far", "deep"), routes); fmt.Sprint(rows) != "[far deep pdfDeep]" {
			t.Fatalf("rows = %v", rows)
		}
	})
	t.Run("reads every file without folders", func(t *testing.T) {
		rows, _, w := read(t, googleSource(), map[string]func(*http.Request) (int, string){
			"/drive/v3/files":  googleTreeRoute(t, googleTree),
			"/drive/v3/drives": googleDrivesRoute(t, map[string]string{"": `{"drives":[{"id":"drv1"}]}`}),
		})
		if len(rows) != len(googleTree["user"])+len(googleTree["drv1"]) ||
			!slices.Equal(listings(w), []string{"user: " + googleFolderIndex, "drivedrv1: " + googleFolderIndex, "user: trashed=false", "drivedrv1: trashed=false"}) {
			t.Fatalf("rows = %v, listed %q", rows, listings(w))
		}
	})
	t.Run("fails a listing Drive refuses, or stops part way", func(t *testing.T) {
		routes := googleTreeRoutes(t)
		routes["/drive/v3/files"] = googleFailure(http.StatusBadRequest, "Invalid Value", "invalid")
		if _, err := googleAt(t, &googleWorkspace{routes: routes}).Sync(ctx, googleScoped("top"), Table{Name: "files"}, &rowSink{}); err == nil {
			t.Fatal("Sync took a refused listing")
		}
		routes = googleTreeRoutes(t)
		listing := routes["/drive/v3/files"]
		routes["/drive/v3/files"] = func(r *http.Request) (int, string) {
			if strings.Contains(r.URL.Query().Get("q"), "'sub' in parents") {
				return googleFailure(http.StatusNotFound, "File not found: sub.", "notFound")(r)
			}
			return listing(r)
		}
		_, err := googleAt(t, &googleWorkspace{routes: routes}).Sync(ctx, googleScoped("top"), Table{Name: "files"}, &rowSink{})
		if refusalOf(err) != "Google stopped listing the Drive folders as ada@acme.com part way through; try again" {
			t.Fatalf("Sync error = %v", err)
		}
		// A folder Drive answers with no JSON fails the read.
		routes = googleTreeRoutes(t)
		routes["/drive/v3/files/top"] = func(*http.Request) (int, string) { return http.StatusOK, `not json` }
		if _, err := googleAt(t, &googleWorkspace{routes: routes}).Sync(ctx, googleScoped("top"), Table{Name: "files"}, &rowSink{}); err == nil {
			t.Fatal("Sync took a folder Drive answered with no JSON")
		}
	})
}

// Drive's queries quote ids in single quotes, a backslash escaping.
func TestGoogleQuoted(t *testing.T) {
	if got := googleQuoted.Replace(`a'b\c`); got != `a\'b\\c` {
		t.Fatalf("googleQuoted = %s", got)
	}
}
