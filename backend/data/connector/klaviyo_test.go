package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"golang.org/x/time/rate"
)

// klaviyoTestKey is built at run time, so no literal in the repository
// looks like a private key.
var klaviyoTestKey = "pk_" + strings.Repeat("Fake0", 5)

// klaviyoNoPace lifts the kind's pacing and the retries' backoff.
func klaviyoNoPace(t *testing.T) {
	t.Helper()
	noBackoff(t)
	saved := klaviyoPaces
	for f := range klaviyoPaces {
		klaviyoPaces[f] = rate.Inf
	}
	t.Cleanup(func() { klaviyoPaces = saved })
}

// klaviyoFake is a Klaviyo account a test serves and edits: each listing's
// resources and the resources included with it, the paths that refuse the
// key (403) or answer a status of the test's, each report's answer (which
// reads the page asked for from cursor), and what it was asked.
type klaviyoFake struct {
	t        *testing.T
	mu       sync.Mutex
	url      string
	listings map[string][]klaviyoResource
	included map[string][]klaviyoResource
	singles  map[string]klaviyoResource
	denied   []string
	statuses map[string][]int
	headers  map[string]http.Header
	reports  map[string]func(attributes map[string]any) any
	// refusedStatistics is a statistic each report path refuses (400).
	refusedStatistics map[string]string
	nextHost          string
	cursor            string
	gets              []string
	posts             map[string][]map[string]any
}

// klaviyoRes is a resource with attributes and relationships, each a
// to-one id or to-many ids.
func klaviyoRes(typ, id string, attributes map[string]any, relationships map[string]any) klaviyoResource {
	r := klaviyoResource{Type: typ, ID: id, Attributes: attributes}
	if len(relationships) > 0 {
		r.Relationships = map[string]struct {
			Data json.RawMessage `json:"data"`
		}{}
	}
	for name, ref := range relationships {
		var data any
		switch ref := ref.(type) {
		case string:
			data = map[string]string{"type": name, "id": ref}
		case []string:
			list := []any{}
			for _, id := range ref {
				list = append(list, map[string]string{"type": name, "id": id})
			}
			data = list
		}
		r.Relationships[name] = struct {
			Data json.RawMessage `json:"data"`
		}{encodeJSON(data)}
	}
	return r
}

func newKlaviyoFake(t *testing.T) *klaviyoFake {
	t.Helper()
	klaviyoNoPace(t)
	f := &klaviyoFake{t: t, listings: map[string][]klaviyoResource{}, included: map[string][]klaviyoResource{},
		singles: map[string]klaviyoResource{}, statuses: map[string][]int{}, headers: map[string]http.Header{}, reports: map[string]func(map[string]any) any{},
		posts: map[string][]map[string]any{}}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	f.url = server.URL
	f.listings["/api/accounts"] = []klaviyoResource{klaviyoRes("account", "ACCT1", map[string]any{
		"contact_information": map[string]any{"organization_name": "Acme Shop"}, "timezone": "America/New_York",
		"preferred_currency": "USD", "industry": "Apparel", "locale": "en-US", "test_account": false}, nil)}
	for _, path := range []string{"/api/profiles", "/api/lists", "/api/segments", "/api/campaigns", "/api/campaign-messages",
		"/api/flows", "/api/metrics", "/api/events", "/api/coupons", "/api/coupon-codes", "/api/templates",
		"/api/forms", "/api/custom-metrics", "/api/mapped-metrics", "/api/tracking-settings"} {
		f.listings[path] = []klaviyoResource{}
	}
	return f
}

func (f *klaviyoFake) kind() *klaviyoKind {
	return kindOf(f.t, NewCatalog(Endpoints{Klaviyo: f.url}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "klaviyo").(*klaviyoKind)
}

func (f *klaviyoFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.t
	if got := r.Header.Get("Authorization"); got != "Klaviyo-API-Key "+klaviyoTestKey {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"status":401,"code":"not_authenticated","title":"Authentication credentials were not provided.","detail":"Missing or invalid private key."}]}`))
		return
	}
	if r.Header.Get("Revision") != klaviyoRevision || r.Header.Get("X-Klaviyo-Revision-Fall-Forward-Opt-Out") != "1" {
		t.Errorf("%s: revision %q, opt-out %q", r.URL.Path, r.Header.Get("Revision"), r.Header.Get("X-Klaviyo-Revision-Fall-Forward-Opt-Out"))
	}
	status := 0
	if statuses := f.statuses[r.URL.Path]; len(statuses) > 0 {
		status, f.statuses[r.URL.Path] = statuses[0], statuses[1:]
	}
	// A queued 0 answers that request as usual.
	if status != 0 {
		for k, v := range f.headers[r.URL.Path] {
			w.Header()[k] = v
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"errors":[{"status":` + strconv.Itoa(status) + `,"code":"x","title":"Refused","detail":"the test refused it"}]}`))
		return
	}
	if slices.ContainsFunc(f.denied, func(p string) bool { return strings.HasPrefix(r.URL.Path, p) }) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":[{"status":403,"code":"permission_denied","title":"You do not have permission to perform this action.","detail":"You do not have permission to perform this action."}]}`))
		return
	}
	if r.Method == http.MethodPost {
		var body struct {
			Data struct {
				Type       string         `json:"type"`
				Attributes map[string]any `json:"attributes"`
			} `json:"data"`
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil || r.Header.Get("Content-Type") != "application/vnd.api+json" {
			t.Errorf("%s: %s (%s)", r.URL.Path, raw, r.Header.Get("Content-Type"))
		}
		path := strings.TrimSuffix(r.URL.Path, "/") // Klaviyo's page links end in a slash
		f.posts[path] = append(f.posts[path], body.Data.Attributes)
		f.cursor = r.URL.Query().Get("page_cursor")
		if asked, _ := body.Data.Attributes["statistics"].([]any); f.refusedStatistics[path] != "" && slices.Contains(asked, any(f.refusedStatistics[path])) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errors":[{"status":400,"code":"invalid","title":"Invalid input.","detail":"'` + f.refusedStatistics[path] + `' is not a valid statistic."}]}`))
			return
		}
		answer, ok := f.reports[path]
		if !ok {
			t.Errorf("unexpected POST %s", path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(encodeJSON(answer(body.Data.Attributes)))
		return
	}
	f.gets = append(f.gets, r.URL.Path+"?"+r.URL.RawQuery)
	q := r.URL.Query()
	if res, ok := f.singles[r.URL.Path]; ok {
		_, _ = w.Write(encodeJSON(map[string]any{"data": res}))
		return
	}
	listing, ok := f.listings[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":[{"status":404,"code":"not_found","title":"Not found.","detail":"Not found."}]}`))
		return
	}
	// Klaviyo refuses a flows date filter unless the sort names its field.
	if filter := q.Get("filter"); r.URL.Path == "/api/flows" && strings.Contains(filter, "(updated,") && q.Get("sort") != "updated" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errors":[{"status":400,"code":"invalid","title":"Invalid input.","detail":"If a date filter is provided, sort field must also match or be omitted.","source":{"pointer":"sort"}}]}`))
		return
	}
	var matched []klaviyoResource
	for _, res := range listing {
		// Klaviyo lists archived flows only when the filter asks for them.
		hidden := r.URL.Path == "/api/flows" && res.Attributes["archived"] == true && !strings.Contains(q.Get("filter"), "(archived,")
		if !hidden && klaviyoFakeMatch(q.Get("filter"), res) {
			matched = append(matched, res)
		}
	}
	if q.Get("sort") == "created" {
		slices.SortStableFunc(matched, func(a, b klaviyoResource) int {
			return strings.Compare(klaviyoString(a.Attributes, "created"), klaviyoString(b.Attributes, "created"))
		})
	}
	size := len(matched) + 1
	if s := q.Get("page[size]"); s != "" {
		size, _ = strconv.Atoi(s)
	}
	from, _ := strconv.Atoi(q.Get("page[cursor]"))
	to := min(from+size, len(matched))
	page := map[string]any{"data": append([]klaviyoResource{}, matched[min(from, len(matched)):to]...), "links": map[string]any{}}
	if included := f.included[r.URL.Path]; q.Get("include") != "" && len(included) > 0 {
		page["included"] = included
	}
	if to < len(matched) {
		q.Set("page[cursor]", strconv.Itoa(to))
		host := cmp.Or(f.nextHost, f.url)
		page["links"] = map[string]any{"next": host + r.URL.Path + "?" + q.Encode()}
	}
	_, _ = w.Write(encodeJSON(page))
}

// klaviyoFakeMatch reads a filter as Klaviyo's GET filters are written,
// terms joined by commas, each op(field,value), and says whether res
// passes every one: metric_id is its metric, status a campaign message's,
// and every other field its attribute's (a list's first item's).
func klaviyoFakeMatch(filter string, res klaviyoResource) bool {
	for _, term := range klaviyoFakeTerms(filter) {
		op, rest, _ := strings.Cut(strings.TrimSuffix(term, ")"), "(")
		field, value, _ := strings.Cut(rest, ",")
		var got any
		switch field {
		case "metric_id":
			got = res.one("metric")
		case "status":
			got = klaviyoValue(res.Attributes, "definition", "status")
		default:
			var v any = res.Attributes
			for _, key := range strings.Split(field, ".") {
				if list, ok := v.([]any); ok && len(list) > 0 {
					v = list[0]
				}
				m, _ := v.(map[string]any)
				v = m[key]
			}
			got = v
		}
		text := klaviyoText(got)
		if op == "equals" {
			if text != strings.Trim(value, `"`) {
				return false
			}
			continue
		}
		at, err1 := time.Parse(time.RFC3339, text)
		bound, err2 := time.Parse(time.RFC3339, value)
		if err1 != nil || err2 != nil {
			return false
		}
		if ok := map[string]bool{"greater-than": at.After(bound), "less-than": at.Before(bound),
			"greater-or-equal": !at.Before(bound)}[op]; !ok {
			return false
		}
	}
	return true
}

// klaviyoFakeTerms splits a filter at its top-level commas.
func klaviyoFakeTerms(filter string) []string {
	var terms []string
	depth, start := 0, 0
	for i, r := range filter {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				terms = append(terms, filter[start:i])
				start = i + 1
			}
		}
	}
	if filter != "" {
		terms = append(terms, filter[start:])
	}
	return terms
}

// seed fills the account with one of each: profiles, a list and a segment
// with members, a campaign with an audience, a sent message and a
// variation, a flow with a send action and a delay and the send's
// message, metrics (two named Placed Order, one an ecommerce
// integration's) and events.
func (f *klaviyoFake) seed() {
	f.listings["/api/profiles"] = []klaviyoResource{
		klaviyoRes("profile", "P1", map[string]any{"email": "ada@example.com", "first_name": "Ada", "created": "2024-01-02T10:00:00+00:00",
			"updated": "2024-02-01T00:00:00+00:00", "location": map[string]any{"city": "London", "country": "GB"},
			"properties": map[string]any{"vip": true},
			"subscriptions": map[string]any{"email": map[string]any{"marketing": map[string]any{"consent": "SUBSCRIBED",
				"can_receive_email_marketing": true, "double_optin": true, "suppression": []any{map[string]any{"reason": "HARD_BOUNCE", "timestamp": "2024-03-01T00:00:00+00:00"}}}},
				"sms": map[string]any{"marketing": map[string]any{"consent": "NEVER_SUBSCRIBED", "can_receive_sms_marketing": false}}}}, nil),
		klaviyoRes("profile", "P2", map[string]any{"email": "grace@example.com", "created": "2025-06-01T10:00:00+00:00",
			"updated": "2025-06-02T00:00:00+00:00"}, nil),
		klaviyoRes("profile", "P3", map[string]any{"email": "alan@example.com", "created": "2026-01-01T10:00:00+00:00",
			"updated":       "2026-01-02T00:00:00+00:00",
			"subscriptions": map[string]any{"email": map[string]any{"marketing": map[string]any{"double_optin": false}}}}, nil),
	}
	f.listings["/api/lists"] = []klaviyoResource{klaviyoRes("list", "L1", map[string]any{"name": "Newsletter", "opt_in_process": "double_opt_in",
		"created": "2023-01-01T00:00:00+00:00", "updated": "2024-01-01T00:00:00+00:00"}, nil)}
	f.listings["/api/lists/L1/profiles"] = []klaviyoResource{
		klaviyoRes("profile", "P1", map[string]any{"joined_group_at": "2024-01-03T00:00:00+00:00"}, nil),
		klaviyoRes("profile", "P2", map[string]any{"joined_group_at": "2025-06-03T00:00:00+00:00"}, nil)}
	f.listings["/api/segments"] = []klaviyoResource{klaviyoRes("segment", "S1", map[string]any{"name": "VIPs", "is_active": true,
		"is_processing": false, "is_starred": true, "created": "2023-01-01T00:00:00+00:00", "updated": "2024-01-01T00:00:00+00:00",
		"definition": map[string]any{"condition_groups": []any{}}}, nil)}
	f.listings["/api/segments/S1/profiles"] = []klaviyoResource{
		klaviyoRes("profile", "P1", map[string]any{"joined_group_at": "2024-05-01T00:00:00+00:00"}, nil)}
	f.listings["/api/campaigns"] = []klaviyoResource{klaviyoRes("campaign", "C1", map[string]any{"created_at": "2025-01-01T00:00:00+00:00",
		"updated_at": "2025-01-02T00:00:00+00:00", "definition": map[string]any{"name": "Spring sale", "builder": "omnichannel", "description": "Seasonal",
			"archived": false, "send_settings": map[string]any{"send_strategy": "simple", "send_timezone": "UTC"}}},
		map[string]any{"campaign-audiences": []string{"A1"}})}
	f.included["/api/campaigns"] = []klaviyoResource{klaviyoRes("campaign-audience", "A1", map[string]any{"created": "2025-01-01T00:00:00+00:00",
		"definition": map[string]any{"name": "Everyone", "included": []any{"L1"}, "excluded": []any{}, "priority": 1}}, nil)}
	f.listings["/api/campaign-messages"] = []klaviyoResource{klaviyoRes("campaign-message", "M1", map[string]any{
		"created": "2025-01-01T00:00:00+00:00", "updated": "2025-01-02T00:00:00+00:00", "definition": map[string]any{"name": "Spring email",
			"status": "sent", "send_options": map[string]any{"send_time": "2025-03-01T15:00:00+00:00", "send_strategy": "static",
				"recipient_percentage": 80, "send_times": map[string]any{"a": "b"}, "is_ignoring_unsubscribes": false},
			"ab_test":          map[string]any{"winner_metric": "open_rate", "winner_percentage": 20, "winner_wait_hours": 4},
			"tracking_options": map[string]any{"is_tracking_opens": true, "is_tracking_clicks": true, "is_add_utm": false, "tracking_params": []any{}}}},
		map[string]any{"campaign": "C1", "campaign-audience": "A1", "campaign-variations": []string{"V1"}})}
	f.included["/api/campaign-messages"] = []klaviyoResource{klaviyoRes("campaign-variation", "V1", map[string]any{
		"created": "2025-01-01T00:00:00+00:00", "definition": map[string]any{"name": "A", "details": map[string]any{"channel": "email",
			"subject": "Spring is here", "from_email": "shop@example.com", "template_id": "T1", "reply_to_email": "reply@example.com",
			"cost": 0.5, "shorten_links": false, "action_buttons": []any{map[string]any{"label": "Buy"}}}}}, nil)}
	f.listings["/api/flows"] = []klaviyoResource{klaviyoRes("flow", "F1", map[string]any{"name": "Welcome", "status": "live",
		"archived": false, "trigger_type": "Added to List", "created": "2024-01-01T00:00:00+00:00", "updated": "2024-02-01T00:00:00+00:00"},
		map[string]any{"flow-actions": []string{"FA1", "FA2"}})}
	f.included["/api/flows"] = []klaviyoResource{
		klaviyoRes("flow-action", "FA1", map[string]any{"created": "2024-01-01T00:00:00+00:00", "definition": map[string]any{"type": "send-email",
			"data": map[string]any{"status": "live", "message": map[string]any{"name": "Welcome 1"}}}}, nil),
		klaviyoRes("flow-action", "FA2", map[string]any{"definition": map[string]any{"type": "time-delay"}}, nil)}
	f.listings["/api/flow-actions/FA1/flow-messages"] = []klaviyoResource{klaviyoRes("flow-message", "FM1", map[string]any{
		"channel": "email", "created": "2024-01-01T00:00:00+00:00", "definition": map[string]any{"name": "Welcome 1",
			"subject_line": "Welcome!", "from_email": "shop@example.com"}}, nil)}
	f.listings["/api/metrics"] = []klaviyoResource{
		klaviyoRes("metric", "MAPI", map[string]any{"name": "Placed Order", "metric_type": "Profile", "integration": map[string]any{"name": "API", "category": "api"}}, nil),
		klaviyoRes("metric", "MSHOP", map[string]any{"name": "Placed Order", "metric_type": "Profile",
			"integration": map[string]any{"name": "Shopify", "category": "ecommerce"}}, nil),
		klaviyoRes("metric", "MOPEN", map[string]any{"name": "Opened Email", "metric_type": "Profile"}, nil),
	}
	recent := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	f.listings["/api/events"] = []klaviyoResource{
		klaviyoRes("event", "E1", map[string]any{"datetime": "2025-03-02T10:00:00+00:00", "uuid": "u1",
			"event_properties": map[string]any{"$value": 42.5, "$event_id": "1001", "Items": []any{"a"}, "Source": "web"}},
			map[string]any{"metric": "MSHOP", "profile": "P1", "attributions": []string{"AT1"}}),
		klaviyoRes("event", "E2", map[string]any{"datetime": recent, "event_properties": map[string]any{"$value": 10.0}},
			map[string]any{"metric": "MSHOP", "profile": "P2"}),
		klaviyoRes("event", "E3", map[string]any{"datetime": recent}, map[string]any{"metric": "MOPEN", "profile": "P2"}),
	}
	f.included["/api/events"] = []klaviyoResource{klaviyoRes("attribution", "AT1", nil, map[string]any{"event": "E1",
		"campaign": "M1", "campaign-message": "X1"})}
}

func klaviyoSource(settings string) Source {
	return Source{Secret: "  " + klaviyoTestKey + "\n", Settings: json.RawMessage(settings)}
}

func TestKlaviyoPrepare(t *testing.T) {
	k := &klaviyoKind{}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	t.Run("stores the history start two years back and the ids sorted", func(t *testing.T) {
		got, err := k.Prepare(klaviyoSource(`{"event_metric_ids":[" MB ","MA","MB",""],"segment_ids":["S2","S1"],"conversion_metric_id":" MA "}`))
		if err != nil {
			t.Fatal(err)
		}
		want := `{"history_start":"` + today.AddDate(-2, 0, 0).Format(time.DateOnly) + `","event_metric_ids":["MA","MB"],"segment_ids":["S1","S2"],"conversion_metric_id":"MA"}`
		if string(got) != want {
			t.Fatalf("settings = %s, want %s", got, want)
		}
	})
	t.Run("takes a key as Klaviyo makes them: the public key, then 34 hex digits", func(t *testing.T) {
		if _, err := k.Prepare(Source{Secret: "pk_AbC123_" + strings.Repeat("0f", 17), Settings: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("keeps a history start and predictive analytics", func(t *testing.T) {
		got, err := k.Prepare(klaviyoSource(`{"history_start":"2022-06-01","predictive_analytics":true}`))
		if err != nil || string(got) != `{"history_start":"2022-06-01","predictive_analytics":true}` {
			t.Fatalf("settings = %s, %v", got, err)
		}
	})
	segments := make([]string, klaviyoMaxSegments+1)
	for i := range segments {
		segments[i] = fmt.Sprintf("S%d", i)
	}
	for name, c := range map[string]struct{ secret, settings, want string }{
		"not a private key":       {"sk_" + strings.Repeat("Fake0", 5), `{}`, "enter a Klaviyo private API key (pk_…)"},
		"a public key":            {"AbC123", `{}`, "enter a Klaviyo private API key (pk_…)"},
		"an unknown setting":      {klaviyoTestKey, `{"websites":[]}`, "this connector takes only its key, a history start, its event metrics, segments and conversion metric, and whether to read predictive analytics"},
		"a history in the future": {klaviyoTestKey, `{"history_start":"` + today.AddDate(0, 0, 1).Format(time.DateOnly) + `"}`, "the history start must be a date from 2012-01-01 to today, like 2022-06-01"},
		"a history before 2012":   {klaviyoTestKey, `{"history_start":"2011-12-31"}`, "the history start must be a date from 2012-01-01 to today, like 2022-06-01"},
		"a history not a date":    {klaviyoTestKey, `{"history_start":"June 2022"}`, "the history start must be a date from 2012-01-01 to today, like 2022-06-01"},
		"a metric id":             {klaviyoTestKey, `{"event_metric_ids":["a b"]}`, `"a b" is not a Klaviyo metric id`},
		"a segment id":            {klaviyoTestKey, `{"segment_ids":["x/y"]}`, `"x/y" is not a Klaviyo segment id`},
		"a conversion metric id":  {klaviyoTestKey, `{"conversion_metric_id":"x'"}`, `"x'" is not a Klaviyo metric id`},
		"too many segments":       {klaviyoTestKey, `{"segment_ids":` + string(encodeJSON(segments)) + `}`, "choose at most 100 segments"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := k.Prepare(Source{Secret: c.secret, Settings: json.RawMessage(c.settings)})
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) || invalidErr.Message != c.want {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	t.Run("hints the key without revealing it", func(t *testing.T) {
		if got := k.Hint(" " + klaviyoTestKey + " "); got != "pk…ake0" {
			t.Fatalf("hint = %q", got)
		}
	})
}

func TestKlaviyoDiscover(t *testing.T) {
	ctx := context.Background()
	t.Run("lists every table, previews, fills Placed Order and keeps foreign keys", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		d, err := f.kind().Discover(ctx, klaviyoSource(`{"history_start":"2025-01-01"}`))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"account", "profiles", "lists", "list_members", "segments", "campaigns", "campaign_audiences", "campaign_messages",
			"campaign_variations", "campaign_message_stats", "flows", "flow_actions", "flow_messages", "flow_message_daily", "flow_message_monthly",
			"metrics",
			"events", "metric_daily", "metric_channel_daily", "metric_message_monthly", "segment_daily", "coupons", "coupon_codes", "templates",
			"forms", "form_versions", "form_daily", "custom_metrics", "mapped_metrics", "tracking_settings"}
		if got := tableNames(d); !slices.Equal(got, want) {
			t.Fatalf("tables = %v", got)
		}
		if len(d.Unavailable) != 1 || d.Unavailable[0] != (Unavailable{Name: "segment_members",
			Reason: "choose the segments whose members to read in the connection's settings"}) {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
		if string(d.Settings) != `{"history_start":"2025-01-01","event_metric_ids":["MAPI","MSHOP"],"conversion_metric_id":"MSHOP"}` {
			t.Fatalf("settings = %s", d.Settings)
		}
		events := findTable(t, d, "events")
		if !events.Dense || !slices.Equal(events.PrimaryKey, []string{"id"}) || len(events.ForeignKeys) != 4 || events.Preview != nil ||
			// Klaviyo names the campaign message under "campaign".
			!slices.Contains(events.ForeignKeys, foreignKey("attributed_campaign_id", "campaign_messages", "id")) {
			t.Fatalf("events = %+v", events)
		}
		for _, name := range []string{"campaign_variations", "flow_messages"} {
			if slices.ContainsFunc(findTable(t, d, name).ForeignKeys, func(k ForeignKey) bool { return k.ReferencedTable == "templates" }) {
				t.Fatalf("%s links templates, whose list leaves some out", name)
			}
		}
		if m := findTable(t, d, "list_members"); !slices.Equal(m.PrimaryKey, []string{"list_id", "profile_id"}) || len(m.ForeignKeys) != 2 {
			t.Fatalf("list_members = %+v", m)
		}
		if p := findTable(t, d, "profiles").Preview; len(p) != 3 || !strings.Contains(string(p[0]), `"email":"ada@example.com"`) {
			t.Fatalf("profiles preview = %s", p)
		}
		if p := findTable(t, d, "account").Preview; len(p) != 1 || !strings.Contains(string(p[0]), `"organization_name":"Acme Shop"`) {
			t.Fatalf("account preview = %s", p)
		}
		if p := findTable(t, d, "campaign_message_stats").Preview; p != nil {
			t.Fatalf("a report's preview = %s", p)
		}
		if f.posts["/api/campaign-values-reports"] != nil || len(f.posts) != 0 {
			t.Fatalf("a test read a report: %v", f.posts)
		}
	})
	t.Run("a sync's discovery asks for a row and shows none", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		src := klaviyoSource(`{"history_start":"2025-01-01","segment_ids":["S1"],"event_metric_ids":["MOPEN"],"conversion_metric_id":"MAPI"}`)
		src.ForSync = true
		d, err := f.kind().Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		if d.Settings != nil || len(d.Unavailable) != 0 || len(d.Tables) != len(klaviyoTables) {
			t.Fatalf("settings = %s, unavailable = %v, tables = %v", d.Settings, d.Unavailable, tableNames(d))
		}
		for _, table := range d.Tables {
			if table.Preview != nil {
				t.Fatalf("%s has a preview", table.Name)
			}
		}
		for _, get := range f.gets {
			if strings.HasPrefix(get, "/api/profiles?") && get != "/api/profiles?page%5Bsize%5D=1" {
				t.Fatalf("profiles probe = %s", get)
			}
		}
	})
	t.Run("a key without a scope leaves its tables out, naming it", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.denied = []string{"/api/profiles", "/api/metrics"}
		d, err := f.kind().Discover(ctx, klaviyoSource(`{"history_start":"2025-01-01","segment_ids":["S1"]}`))
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"profiles":               "the key lacks Read access to Profiles (profiles:read)",
			"list_members":           "the key lacks Read access to Profiles (profiles:read)",
			"segment_members":        "the key lacks Read access to Profiles (profiles:read)",
			"campaign_message_stats": "the key lacks Read access to Metrics (metrics:read), which finds the reports' conversion metric",
			"flow_message_daily":     "the key lacks Read access to Metrics (metrics:read), which finds the reports' conversion metric",
			"flow_message_monthly":   "the key lacks Read access to Metrics (metrics:read), which finds the reports' conversion metric",
			"metrics":                "the key lacks Read access to Metrics (metrics:read)",
			"events":                 "the key lacks Read access to Metrics (metrics:read), which picks the events to read",
			"metric_daily":           "the key lacks Read access to Metrics (metrics:read)",
			"metric_channel_daily":   "the key lacks Read access to Metrics (metrics:read)",
			"metric_message_monthly": "the key lacks Read access to Metrics (metrics:read)",
			"custom_metrics":         "the key lacks Read access to Metrics (metrics:read)",
			"mapped_metrics":         "the key lacks Read access to Metrics (metrics:read)",
		}
		got := map[string]string{}
		for _, u := range d.Unavailable {
			got[u.Name] = u.Reason
		}
		if !maps.Equal(got, want) {
			t.Fatalf("unavailable = %v", got)
		}
		if d.Settings != nil {
			t.Fatalf("settings = %s", d.Settings)
		}
	})
	t.Run("names both scopes a member table lacks", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.denied = []string{"/api/profiles", "/api/lists", "/api/events"}
		d, err := f.kind().Discover(ctx, klaviyoSource(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, u := range d.Unavailable {
			got[u.Name] = u.Reason
		}
		if got["list_members"] != "the key lacks Read access to Lists and Profiles (lists:read, profiles:read)" ||
			got["events"] != "the key lacks Read access to Events (events:read)" ||
			got["campaign_message_stats"] != "this account has no Placed Order metric; choose a conversion metric in the connection's settings" {
			t.Fatalf("unavailable = %v", got)
		}
	})
	t.Run("a key without Coupon Codes leaves the codes out, and one without Coupons both", func(t *testing.T) {
		for denied, want := range map[string]map[string]string{
			"/api/coupon-codes": {"coupon_codes": "the key lacks Read access to Coupon Codes (coupon-codes:read)"},
			"/api/coupons": {"coupons": "the key lacks Read access to Coupons (coupons:read)",
				"coupon_codes": "the key lacks Read access to Coupons (coupons:read)"},
		} {
			f := newKlaviyoFake(t)
			f.seed()
			f.denied = []string{denied}
			d, err := f.kind().Discover(ctx, klaviyoSource(`{"segment_ids":["S1"]}`))
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, u := range d.Unavailable {
				got[u.Name] = u.Reason
			}
			if !maps.Equal(got, want) {
				t.Fatalf("%s denied: unavailable = %v", denied, got)
			}
		}
	})
	t.Run("an account without Placed Order asks for metrics", func(t *testing.T) {
		f := newKlaviyoFake(t)
		d, err := f.kind().Discover(ctx, klaviyoSource(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, u := range d.Unavailable {
			got[u.Name] = u.Reason
		}
		if got["events"] != "this account has no Placed Order metric; choose the metrics whose events to read in the connection's settings" ||
			got["metric_channel_daily"] != got["events"] ||
			got["flow_message_daily"] != "this account has no Placed Order metric; choose a conversion metric in the connection's settings" {
			t.Fatalf("unavailable = %v", got)
		}
		if got["flow_message_monthly"] != got["flow_message_daily"] {
			t.Fatalf("unavailable = %v", got)
		}
	})
	for name, c := range map[string]struct {
		settings string
		denied   []string
		want     string
	}{
		"a metric the account lacks":   {`{"event_metric_ids":["NOPE"]}`, nil, "Klaviyo has no metric NOPE; choose metrics this account has"},
		"a conversion metric it lacks": {`{"conversion_metric_id":"NOPE"}`, nil, "Klaviyo has no metric NOPE; choose metrics this account has"},
		"a segment it lacks":           {`{"segment_ids":["NOPE"]}`, nil, "Klaviyo has no segment NOPE; choose segments this account has"},
		"a key that reads nothing": {`{}`, []string{"/api/profiles", "/api/lists", "/api/segments", "/api/campaigns", "/api/flows", "/api/metrics",
			"/api/events", "/api/coupons", "/api/coupon-codes", "/api/templates", "/api/forms", "/api/tracking-settings"},
			"this Klaviyo key reads none of profiles, lists, segments, campaigns, flows, metrics, events, coupons, templates, forms or tracking settings; create a Read-Only private API key"},
		"a key that can't read the account": {`{}`, []string{"/api/accounts"},
			"this Klaviyo key can't read the account; create a Read-Only key, or give a Custom key Read access to Accounts"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			f := newKlaviyoFake(t)
			f.seed()
			f.denied = c.denied
			_, err := f.kind().Discover(ctx, klaviyoSource(c.settings))
			var refusal *RefusedError
			if !errors.As(err, &refusal) || refusal.Message != c.want {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	t.Run("a rejected key is an AuthError that never names the key", func(t *testing.T) {
		f := newKlaviyoFake(t)
		_, err := f.kind().Discover(ctx, Source{Secret: "pk_" + strings.Repeat("Wrong", 4), Settings: json.RawMessage(`{}`)})
		var authErr *AuthError
		var refusal *RefusedError
		if !errors.As(err, &authErr) || !errors.As(err, &refusal) ||
			refusal.Message != "Klaviyo rejected this private API key; check it and enter it again" || strings.Contains(err.Error(), "Wrong") {
			t.Fatalf("err = %v", err)
		}
	})
}

// klaviyoUnlisted serves a flow report naming FM1, which the flow lists,
// FM2, which only a read by ID gives, and GONE, which Klaviyo deleted.
func klaviyoUnlisted(f *klaviyoFake, day string) {
	f.singles["/api/flow-messages/FM2"] = klaviyoRes("flow-message", "FM2", map[string]any{"channel": "email",
		"definition": map[string]any{"name": "Removed step"}}, map[string]any{"flow-action": "FA9"})
	f.reports["/api/flow-series-reports"] = func(map[string]any) any {
		var results []any
		for _, id := range []string{"FM1", "FM2", "GONE"} {
			results = append(results, map[string]any{"groupings": map[string]any{"flow_id": "F1", "flow_message_id": id,
				"send_channel": "email"}, "statistics": map[string]any{"opens": []any{1.0}}})
		}
		return map[string]any{"data": map[string]any{"attributes": map[string]any{"date_times": []string{day + "T00:00:00+00:00"},
			"results": results}}}
	}
}

func TestKlaviyoUnlistedFlowMessages(t *testing.T) {
	f := newKlaviyoFake(t)
	f.seed()
	klaviyoPin(t, time.Date(2025, 1, 20, 12, 0, 0, 0, time.UTC))
	klaviyoUnlisted(f, "2025-01-10")
	sinks, rows := map[string]*rowSink{}, map[string]RowWriter{}
	var tables []Table
	for _, name := range []string{"flows", "flow_actions", "flow_messages", "flow_message_daily"} {
		sinks[name] = &rowSink{}
		rows[name] = sinks[name]
		tables = append(tables, Table{Name: name})
	}
	source := klaviyoSource(`{"history_start":"2025-01-01","conversion_metric_id":"MSHOP"}`)
	if _, err := f.kind().SyncPass(context.Background(), source, tables, rows, noDocuments{}); err != nil {
		t.Fatal(err)
	}
	got := klaviyoIDsOf(sinks["flow_messages"].rows, "flow_id", "flow_action_id", "id", "name")
	if !slices.Equal(got, []string{"F1/FA1/FM1/Welcome 1", "F1/FA9/FM2/Removed step"}) {
		t.Fatalf("flow messages = %v", got)
	}
	var singles []string
	for _, get := range f.gets {
		if strings.HasPrefix(get, "/api/flow-messages/") {
			singles = append(singles, get)
		}
	}
	if !slices.Equal(singles, []string{"/api/flow-messages/FM2?include=flow-action", "/api/flow-messages/GONE?include=flow-action"}) {
		t.Fatalf("read by ID %v, want FM2 and GONE once each", singles)
	}

	f.statuses["/api/flow-messages/FM2"] = []int{http.StatusForbidden}
	if _, err := f.kind().SyncPass(context.Background(), source, tables, rows, noDocuments{}); err == nil {
		t.Fatal("a refused read of a message published the tables")
	}
}

// klaviyoSync syncs table with settings and returns its rows.
func klaviyoSync(t *testing.T, f *klaviyoFake, settings, table string) ([]map[string]any, error) {
	t.Helper()
	sink := &rowSink{}
	_, err := f.kind().Sync(context.Background(), klaviyoSource(settings), Table{Name: table}, sink)
	return sink.rows, err
}

func klaviyoIDsOf(rows []map[string]any, columns ...string) []string {
	var out []string
	for _, row := range rows {
		var parts []string
		for _, c := range columns {
			parts = append(parts, klaviyoText(row[c]))
		}
		out = append(out, strings.Join(parts, "/"))
	}
	slices.Sort(out)
	return out
}

func TestKlaviyoProfileDoubleOptin(t *testing.T) {
	for _, tc := range []struct {
		name      string
		marketing map[string]any
		want      any
	}{
		{"true", map[string]any{"double_optin": true}, true},
		{"false", map[string]any{"double_optin": false}, false},
		{"missing", map[string]any{}, nil},
		{"null", map[string]any{"double_optin": nil}, nil},
		{"wrong type", map[string]any{"double_optin": "true"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := klaviyoProfileRow(klaviyoRes("profile", "P1", map[string]any{
				"subscriptions": map[string]any{"email": map[string]any{"marketing": tc.marketing}},
			}, nil))
			got, exists := row["email_double_optin"]
			if !exists || got != tc.want {
				t.Errorf("email_double_optin = %v (present: %t), want %v (present)", got, exists, tc.want)
			}
		})
	}
}

func TestKlaviyoSync(t *testing.T) {
	settings := `{"history_start":"2025-01-01","event_metric_ids":["MSHOP"],"segment_ids":["S1"],"conversion_metric_id":"MSHOP"}`
	t.Run("a pass pages each listing once, however many of its tables it reads", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		names := []string{"campaigns", "campaign_audiences", "flows", "flow_actions", "flow_messages"}
		sinks, rows := map[string]*rowSink{}, map[string]RowWriter{}
		var tables []Table
		for _, name := range names {
			sinks[name] = &rowSink{}
			rows[name] = sinks[name]
			tables = append(tables, Table{Name: name})
		}
		if _, err := f.kind().SyncPass(context.Background(), klaviyoSource(settings), tables, rows, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		listed := map[string]int{}
		for _, get := range f.gets {
			path, _, _ := strings.Cut(get, "?")
			listed[path]++
		}
		// Flows are listed twice: live, then archived.
		if listed["/api/campaigns"] != 1 || listed["/api/flows"] != 2 {
			t.Fatalf("listings = %v", listed)
		}
		for _, name := range []string{"campaigns", "campaign_audiences", "flows"} {
			if len(sinks[name].rows) == 0 {
				t.Errorf("%s has no rows", name)
			}
		}
	})
	t.Run("objects, members and their children", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		for table, want := range map[string]string{
			"account":             `{"id":"ACCT1","industry":"Apparel","locale":"en-US","organization_name":"Acme Shop","preferred_currency":"USD","test_account":false,"timezone":"America/New_York"}`,
			"lists":               `{"created":"2023-01-01T00:00:00+00:00","id":"L1","name":"Newsletter","opt_in_process":"double_opt_in","updated":"2024-01-01T00:00:00+00:00"}`,
			"list_members":        `{"joined_group_at":"2024-01-03T00:00:00+00:00","list_id":"L1","profile_id":"P1"}`,
			"segment_members":     `{"joined_group_at":"2024-05-01T00:00:00+00:00","profile_id":"P1","segment_id":"S1"}`,
			"campaigns":           `{"archived":false,"builder":"omnichannel","created_at":"2025-01-01T00:00:00+00:00","description":"Seasonal","exit_condition_conversion_metric_id":null,"exit_condition_enabled":null,"id":"C1","name":"Spring sale","send_strategy":"simple","send_timezone":"UTC","updated_at":"2025-01-02T00:00:00+00:00"}`,
			"campaign_audiences":  `{"campaign_id":"C1","created":"2025-01-01T00:00:00+00:00","excluded":[],"id":"A1","included":["L1"],"name":"Everyone","priority":1,"updated":null}`,
			"campaign_messages":   `{"ab_test_winner_metric":"open_rate","ab_test_winner_percentage":20,"ab_test_winner_wait_hours":4,"audience_id":"A1","campaign_id":"C1","created":"2025-01-01T00:00:00+00:00","id":"M1","is_add_utm":false,"is_ignoring_unsubscribes":false,"is_tracking_clicks":true,"is_tracking_opens":true,"name":"Spring email","recipient_percentage":80,"send_strategy":"static","send_time":"2025-03-01T15:00:00+00:00","send_times":{"a":"b"},"status":"sent","tracking_params":[],"updated":"2025-01-02T00:00:00+00:00"}`,
			"campaign_variations": `{"action_buttons":[{"label":"Buy"}],"add_info_link":null,"add_opt_out_language":null,"add_org_prefix":null,"android_deep_link":null,"badge":null,"badge_config":null,"badge_value":null,"bcc_email":null,"body":null,"carousel_cards":null,"cc_email":null,"channel":"email","content_available":null,"cost":0.5,"created":"2025-01-01T00:00:00+00:00","dynamic_media_template":null,"fallback_body":null,"fallback_title":null,"from_email":"shop@example.com","from_label":null,"id":"V1","inbox_ttl_seconds":null,"include_contact_card":null,"ios_deep_link":null,"kv_pairs":null,"message_hierarchy":null,"message_id":"M1","mms_dynamic_image_template":null,"mms_static_image_asset_id":null,"mms_static_media_asset_id":null,"mutable_content":null,"name":"A","open_action":null,"preview_text":null,"push_platform_target":null,"push_type":null,"reply_to_email":"reply@example.com","send_to_inbox":null,"send_to_primary":null,"shorten_links":false,"sound":null,"sound_file_name":null,"static_asset_id":null,"static_media_asset_id":null,"subject":"Spring is here","template_id":"T1","text_message_type":null,"title":null,"updated":null,"use_personalized_content":null,"video_asset_id":null,"web_url":null}`,
			"flows":               `{"archived":false,"created":"2024-01-01T00:00:00+00:00","id":"F1","name":"Welcome","status":"live","trigger_type":"Added to List","updated":"2024-02-01T00:00:00+00:00"}`,
			"flow_messages":       `{"channel":"email","created":"2024-01-01T00:00:00+00:00","flow_action_id":"FA1","flow_id":"F1","from_email":"shop@example.com","from_label":null,"id":"FM1","name":"Welcome 1","preview_text":null,"subject":"Welcome!","template_id":null,"updated":null}`,
		} {
			rows, err := klaviyoSync(t, f, settings, table)
			if err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			if len(rows) == 0 || string(encodeJSON(rows[0])) != want {
				t.Errorf("%s: rows = %s", table, encodeJSON(rows))
			}
		}
		actions, err := klaviyoSync(t, f, settings, "flow_actions")
		if err != nil || len(actions) != 2 || actions[0]["action_type"] != "send-email" || actions[0]["status"] != "live" ||
			actions[1]["action_type"] != "time-delay" || actions[1]["status"] != nil || actions[1]["flow_id"] != "F1" {
			t.Fatalf("flow actions = %v, %v", actions, err)
		}
		if members, _ := klaviyoSync(t, f, settings, "list_members"); !slices.Equal(klaviyoIDsOf(members, "list_id", "profile_id"), []string{"L1/P1", "L1/P2"}) {
			t.Fatalf("list members = %v", members)
		}
		if !slices.Contains(f.gets, "/api/lists/L1/profiles?fields%5Bprofile%5D=joined_group_at&page%5Bsize%5D=100") {
			t.Fatalf("gets = %v", f.gets)
		}
	})
	t.Run("profiles in ranges of creation, each read once, across pages", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		saved := klaviyoPageCap
		klaviyoPageCap = 1
		t.Cleanup(func() { klaviyoPageCap = saved })
		rows, err := klaviyoSync(t, f, settings, "profiles")
		if err != nil {
			t.Fatal(err)
		}
		if got := klaviyoIDsOf(rows, "id"); !slices.Equal(got, []string{"P1", "P2", "P3"}) {
			t.Fatalf("profiles = %v", got)
		}
		ada := rows[slices.IndexFunc(rows, func(r map[string]any) bool { return r["id"] == "P1" })]
		if ada["city"] != "London" || ada["email_consent"] != "SUBSCRIBED" || ada["can_receive_email_marketing"] != true ||
			ada["email_suppression_reason"] != "HARD_BOUNCE" || ada["sms_consent"] != "NEVER_SUBSCRIBED" ||
			fmt.Sprint(ada["properties"]) != "map[vip:true]" || ada["total_clv"] != nil {
			t.Fatalf("Ada = %v", ada)
		}
		for _, row := range rows {
			want := map[any]any{"P1": true, "P2": nil, "P3": false}[row["id"]]
			if row["email_double_optin"] != want {
				t.Errorf("profile %v: double opt-in = %v, want %v", row["id"], row["email_double_optin"], want)
			}
			if _, ok := row["subscriptions"]; ok {
				t.Error("profile row should not contain raw subscriptions")
			}
		}
		var ranged int
		for _, get := range f.gets {
			if strings.Contains(get, "created") && strings.Contains(get, "filter") {
				ranged++
			}
		}
		if ranged < klaviyoProfileRanges {
			t.Fatalf("gets = %v", f.gets)
		}
	})
	t.Run("a profile on a range's bound is read once", func(t *testing.T) {
		f := newKlaviyoFake(t)
		created := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		var profiles []klaviyoResource
		// One a second from the oldest to now would be too many: put one on
		// each bound the split makes and one a second before it.
		ranges := klaviyoSplit(created, time.Now().UTC().Add(time.Minute), klaviyoProfileRanges)
		profiles = append(profiles, klaviyoRes("profile", "first", map[string]any{"created": created.Format(time.RFC3339)}, nil))
		for i, span := range ranges[1:] {
			profiles = append(profiles,
				klaviyoRes("profile", fmt.Sprintf("on%d", i), map[string]any{"created": span[0].Format(time.RFC3339)}, nil),
				klaviyoRes("profile", fmt.Sprintf("before%d", i), map[string]any{"created": span[0].Add(-time.Second).Format(time.RFC3339)}, nil),
				klaviyoRes("profile", fmt.Sprintf("between%d", i), map[string]any{"created": span[0].Add(-500 * time.Millisecond).Format(time.RFC3339Nano)}, nil))
		}
		f.listings["/api/profiles"] = profiles
		rows, err := klaviyoSync(t, f, `{}`, "profiles")
		if err != nil {
			t.Fatal(err)
		}
		got := klaviyoIDsOf(rows, "id")
		if len(got) != len(profiles) || len(slices.Compact(slices.Clone(got))) != len(got) {
			t.Fatalf("profiles = %v, want each of %d once", got, len(profiles))
		}
	})
	t.Run("an account without profiles has none", func(t *testing.T) {
		f := newKlaviyoFake(t)
		if rows, err := klaviyoSync(t, f, `{}`, "profiles"); err != nil || len(rows) != 0 {
			t.Fatalf("rows = %v, %v", rows, err)
		}
	})
	t.Run("predictive analytics come when asked", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.listings["/api/profiles"] = []klaviyoResource{klaviyoRes("profile", "P1", map[string]any{"created": "2024-01-01T00:00:00+00:00",
			"predictive_analytics": map[string]any{"total_clv": 120.5, "churn_probability": 0.2}}, nil)}
		rows, err := klaviyoSync(t, f, `{"predictive_analytics":true}`, "profiles")
		if err != nil || len(rows) != 1 || rows[0]["total_clv"] != 120.5 || rows[0]["churn_probability"] != 0.2 {
			t.Fatalf("rows = %v, %v", rows, err)
		}
		if !slices.ContainsFunc(f.gets, func(g string) bool {
			return strings.Contains(g, "additional-fields%5Bprofile%5D=subscriptions%2Cpredictive_analytics")
		}) {
			t.Fatalf("gets = %v", f.gets)
		}
	})
	t.Run("events of the chosen metrics from the history start, with attributions", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		rows, err := klaviyoSync(t, f, settings, "events")
		if err != nil {
			t.Fatal(err)
		}
		if got := klaviyoIDsOf(rows, "id"); !slices.Equal(got, []string{"E1", "E2"}) {
			t.Fatalf("events = %v", got)
		}
		e1 := rows[slices.IndexFunc(rows, func(r map[string]any) bool { return r["id"] == "E1" })]
		if string(encodeJSON(e1)) != `{"attributed_campaign_id":"M1","attributed_campaign_message_id":"X1","attributed_flow_id":null,"attributed_flow_message_id":null,"datetime":"2025-03-02T10:00:00+00:00","event_id":"1001","id":"E1","metric_id":"MSHOP","profile_id":"P1","properties":{"$event_id":"1001","$value":42.5,"Source":"web"},"uuid":"u1","value":42.5}` {
			t.Fatalf("E1 = %s", encodeJSON(e1))
		}
		for _, get := range f.gets {
			if strings.HasPrefix(get, "/api/events?") && !strings.Contains(get, url.QueryEscape(`equals(metric_id,"MSHOP"),greater-or-equal(datetime,`)) {
				t.Fatalf("events read = %s", get)
			}
		}
	})
	// Klaviyo names each day of an aggregate by its midnight in the zone
	// asked for, as a UTC time: east of UTC, the day before's date.
	for _, zone := range []string{"America/New_York", "Asia/Tokyo"} {
		t.Run("metric aggregates by day in the account's time zone, days with nothing left out, in "+zone, func(t *testing.T) {
			f := newKlaviyoFake(t)
			f.seed()
			f.listings["/api/accounts"][0].Attributes["timezone"] = zone
			loc, err := time.LoadLocation(zone)
			if err != nil {
				t.Fatal(err)
			}
			f.reports["/api/metric-aggregates"] = func(attributes map[string]any) any {
				filters := attributes["filter"].([]any)
				start := strings.TrimSuffix(strings.TrimPrefix(filters[0].(string), "greater-or-equal(datetime,"), ")")
				var dates []string
				var counts []any
				for day, _ := time.ParseInLocation("2006-01-02T15:04:05", start, loc); len(dates) < 3; day = day.AddDate(0, 0, 1) {
					dates = append(dates, day.UTC().Format("2006-01-02T15:04:05+00:00"))
					counts = append(counts, map[bool]any{true: 2.0, false: 0.0}[attributes["metric_id"] == "MSHOP" && len(dates) == 2])
				}
				return map[string]any{"data": map[string]any{"attributes": map[string]any{"dates": dates,
					"data": []any{map[string]any{"dimensions": []any{}, "measurements": map[string]any{"count": counts, "sum_value": counts, "unique": counts}}}}}}
			}
			klaviyoPin(t, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
			rows, err := klaviyoSync(t, f, settings, "metric_daily")
			if err != nil {
				t.Fatal(err)
			}
			posts := f.posts["/api/metric-aggregates"]
			if len(rows) != 2 || rows[0]["metric_id"] != "MSHOP" || rows[0]["date"] != "2025-01-02" || rows[0]["count"] != 2.0 || len(posts) != 6 {
				t.Fatalf("rows = %v, posts = %d", rows, len(posts))
			}
			if posts[0]["timezone"] != zone || posts[0]["interval"] != "day" ||
				fmt.Sprint(posts[0]["filter"]) != "[greater-or-equal(datetime,2025-01-01T00:00:00) less-than(datetime,2026-01-01T00:00:00)]" {
				t.Fatalf("first post = %v", posts[0])
			}
		})
	}
	t.Run("the chosen and conversion metrics by day and attributed channel", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.reports["/api/metric-aggregates"] = func(attributes map[string]any) any {
			// Klaviyo answers a group of nothing for the unattributed.
			return map[string]any{"data": map[string]any{"attributes": map[string]any{
				"dates": []string{"2025-01-02T05:00:00+00:00", "2025-01-03T05:00:00+00:00"},
				"data": []any{
					map[string]any{"dimensions": []any{""}, "measurements": map[string]any{"count": []any{0.0}, "sum_value": []any{0.0}, "unique": []any{0.0}}},
					map[string]any{"dimensions": []any{"email"}, "measurements": map[string]any{"count": []any{3.0, 0.0}, "sum_value": []any{90.0, 0.0}, "unique": []any{2.0, 0.0}}},
					map[string]any{"dimensions": []any{"sms"}, "measurements": map[string]any{"count": []any{0.0, 1.0}, "sum_value": []any{0.0, 15.0}, "unique": []any{0.0, 1.0}}},
				}}}}
		}
		klaviyoPin(t, time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC))
		rows, err := klaviyoSync(t, f, `{"history_start":"2025-01-01","event_metric_ids":["MOPEN"],"conversion_metric_id":"MSHOP"}`, "metric_channel_daily")
		if err != nil {
			t.Fatal(err)
		}
		if got := klaviyoIDsOf(rows, "metric_id", "date", "channel"); !slices.Equal(got, []string{"MOPEN/2025-01-02/email",
			"MOPEN/2025-01-03/sms", "MSHOP/2025-01-02/email", "MSHOP/2025-01-03/sms"}) {
			t.Fatalf("rows = %v", got)
		}
		if row := rows[0]; row["count"] != 3.0 || row["sum_value"] != 90.0 || row["unique"] != 2.0 {
			t.Fatalf("row = %v", row)
		}
		posts := f.posts["/api/metric-aggregates"]
		if len(posts) != 2 || posts[0]["metric_id"] != "MOPEN" || posts[1]["metric_id"] != "MSHOP" ||
			fmt.Sprint(posts[0]["by"]) != "[$attributed_channel]" || posts[0]["interval"] != "day" ||
			fmt.Sprint(posts[0]["filter"]) != "[greater-or-equal(datetime,2025-01-01T00:00:00) less-than(datetime,2025-06-17T00:00:00)]" {
			t.Fatalf("posts = %v", posts)
		}
	})
	t.Run("Klaviyo's message metrics and the attributed conversions by message and whole month, months a request", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.listings["/api/accounts"][0].Attributes["timezone"] = "Europe/London"
		f.listings["/api/metrics"] = append(f.listings["/api/metrics"], klaviyoRes("metric", "MRECV", map[string]any{"name": "Received Email",
			"integration": map[string]any{"name": "Klaviyo", "category": "Internal"}}, nil))
		f.reports["/api/metric-aggregates"] = func(attributes map[string]any) any {
			filters := attributes["filter"].([]any)
			start := strings.TrimSuffix(strings.TrimPrefix(filters[0].(string), "greater-or-equal(datetime,"), ")")
			first, _ := time.ParseInLocation("2006-01-02T15:04:05", start, time.FixedZone("BST", 3600))
			if !strings.HasSuffix(start, "-01T00:00:00") {
				t.Errorf("a month from %s", start)
			}
			// Each month a different number of uniques, so none is a sum.
			var dates []string
			var counts, sums, uniques []any
			for m := first; m.Before(first.AddDate(0, 3, 0)); m = m.AddDate(0, 1, 0) {
				dates = append(dates, m.UTC().Format("2006-01-02T15:04:05+00:00"))
				counts, sums, uniques = append(counts, float64(m.Month())*2), append(sums, 0.0), append(uniques, float64(m.Month()))
			}
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"dates": dates,
				"data": []any{map[string]any{"dimensions": []any{"M1"}, "measurements": map[string]any{"count": counts, "sum_value": sums,
					"unique": uniques}}}}}}
		}
		klaviyoPin(t, time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC))
		rows, err := klaviyoSync(t, f, `{"history_start":"2025-03-15","conversion_metric_id":"MSHOP"}`, "metric_message_monthly")
		if err != nil {
			t.Fatal(err)
		}
		// From April, the first whole month, to June, this month so far.
		if got := klaviyoIDsOf(rows, "metric_id", "message_id", "month", "grouping", "unique"); !slices.Equal(got, []string{
			"MRECV/M1/2025-04/$message/4", "MRECV/M1/2025-05/$message/5", "MRECV/M1/2025-06/$message/6",
			"MSHOP/M1/2025-04/$attributed_message/4", "MSHOP/M1/2025-05/$attributed_message/5", "MSHOP/M1/2025-06/$attributed_message/6"}) {
			t.Fatalf("rows = %v", got)
		}
		posts := f.posts["/api/metric-aggregates"]
		if len(posts) != 2 || posts[0]["interval"] != "month" || posts[0]["timezone"] != "Europe/London" ||
			fmt.Sprint(posts[0]["filter"]) != "[greater-or-equal(datetime,2025-04-01T00:00:00) less-than(datetime,2025-07-01T00:00:00)]" {
			t.Fatalf("posts = %v", posts)
		}
	})
	t.Run("coupons and their codes, a deleted coupon's left out", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.listings["/api/coupons"] = []klaviyoResource{
			klaviyoRes("coupon", "SPRING", map[string]any{"external_id": "SPRING", "description": "10% off",
				"assigner_configuration": map[string]any{"used": "NEVER_ASSIGN", "unused_expired": "ALWAYS_ASSIGN"}}, nil),
			klaviyoRes("coupon", "GONE", map[string]any{"external_id": "GONE"}, nil),
		}
		f.listings["/api/coupons/SPRING/coupon-codes"] = []klaviyoResource{
			klaviyoRes("coupon-code", "ABC-SPRING", map[string]any{"unique_code": "ABC", "status": "USED", "expires_at": "2026-01-01T00:00:00+00:00"},
				map[string]any{"coupon": "SPRING", "profile": "P1"}),
			klaviyoRes("coupon-code", "DEF-SPRING", map[string]any{"unique_code": "DEF", "status": "UNASSIGNED"}, map[string]any{"coupon": "SPRING"}),
		}
		saved := klaviyoPageCap
		klaviyoPageCap = 1
		t.Cleanup(func() { klaviyoPageCap = saved })
		sinks := map[string]*rowSink{"coupons": {}, "coupon_codes": {}}
		if _, err := f.kind().SyncPass(context.Background(), klaviyoSource(`{}`), []Table{{Name: "coupons"}, {Name: "coupon_codes"}},
			map[string]RowWriter{"coupons": sinks["coupons"], "coupon_codes": sinks["coupon_codes"]}, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		if got := string(encodeJSON(sinks["coupons"].rows[0])); got != `{"description":"10% off","external_id":"SPRING","id":"SPRING","monitor_configuration":null,"unused_expired_assignment":"ALWAYS_ASSIGN","used_assignment":"NEVER_ASSIGN"}` {
			t.Fatalf("coupon = %s", got)
		}
		codes := sinks["coupon_codes"].rows
		if got := klaviyoIDsOf(codes, "id", "coupon_id", "profile_id", "status"); !slices.Equal(got, []string{"ABC-SPRING/SPRING/P1/USED", "DEF-SPRING/SPRING//UNASSIGNED"}) {
			t.Fatalf("codes = %v", got)
		}
		listed := 0
		for _, get := range f.gets {
			if strings.HasPrefix(get, "/api/coupons?") {
				listed++
			}
		}
		if listed != 4 { // a page a coupon, for each of the two tables
			t.Fatalf("gets = %v", f.gets)
		}
	})
	t.Run("campaign statistics by message, a report a batch of sends", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		sent := func(id, at string) klaviyoResource {
			return klaviyoRes("campaign-message", id, map[string]any{"definition": map[string]any{"status": "sent",
				"send_options": map[string]any{"send_time": at}}}, nil)
		}
		f.listings["/api/campaign-messages"] = append(f.listings["/api/campaign-messages"], sent("M3", "2026-03-01T00:00:00+00:00"),
			sent("M2", "2025-04-01T00:00:00+00:00"), sent("OLD", "2024-12-31T00:00:00+00:00"),
			klaviyoRes("campaign-message", "DRAFT", map[string]any{"definition": map[string]any{"status": "draft"}}, nil))
		f.reports["/api/campaign-values-reports"] = func(attributes map[string]any) any {
			var results []any
			filter := attributes["filter"].(string)
			for _, id := range []string{"M1", "M2", "M3"} {
				if strings.Contains(filter, `"`+id+`"`) {
					results = append(results, map[string]any{"groupings": map[string]any{"campaign_id": id, "campaign_message_id": id,
						"send_channel": "email"}, "statistics": map[string]any{"recipients": 100.0, "opens": 40.0, "open_rate": 0.4,
						"unsubscribe_uniques": 2.0, "unsubscribe_rate": 0.02, "message_segment_count_sum": 0.0}})
				}
			}
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"results": results}}}
		}
		klaviyoPin(t, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
		rows, err := klaviyoSync(t, f, settings, "campaign_message_stats")
		if err != nil {
			t.Fatal(err)
		}
		if got := klaviyoIDsOf(rows, "campaign_message_id", "send_channel"); !slices.Equal(got, []string{"M1/email", "M2/email", "M3/email"}) {
			t.Fatalf("rows = %v", got)
		}
		if rows[0]["recipients"] != 100.0 || rows[0]["campaign_id"] != "C1" || rows[0]["clicks"] != nil {
			t.Fatalf("row = %v", rows[0])
		}
		if rows[0]["unsubscribe_uniques"] != 2.0 || rows[0]["unsubscribe_rate"] != 0.02 || rows[0]["message_segment_count_sum"] != 0.0 ||
			!strings.Contains(fmt.Sprint(f.posts["/api/campaign-values-reports"][0]["statistics"]), "unsubscribe_uniques unsubscribe_rate message_segment_count_sum") {
			t.Fatalf("row = %v", rows[0])
		}
		if rows[1]["campaign_id"] != nil {
			t.Fatalf("M2 has no campaign relationship, got %v", rows[1]["campaign_id"])
		}
		posts := f.posts["/api/campaign-values-reports"]
		if len(posts) != 2 || posts[0]["filter"] != `contains-any(campaign_message_id,["M1","M2"])` ||
			fmt.Sprint(posts[0]["timeframe"]) != "map[end:2026-02-27T00:00:00 start:2025-02-28T00:00:00]" ||
			fmt.Sprint(posts[1]["timeframe"]) != "map[end:2026-06-17T00:00:00 start:2026-02-28T00:00:00]" ||
			posts[0]["conversion_metric_id"] != "MSHOP" || posts[1]["filter"] != `contains-any(campaign_message_id,["M3"])` {
			t.Fatalf("posts = %v", posts)
		}
	})
	t.Run("flow statistics by day, 59 days a report, days with nothing left out", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.reports["/api/flow-series-reports"] = func(attributes map[string]any) any {
			frame := attributes["timeframe"].(map[string]any)
			start, _ := time.Parse("2006-01-02T15:04:05", frame["start"].(string))
			end, _ := time.Parse("2006-01-02T15:04:05", frame["end"].(string))
			var dates []string
			var opens []any
			// One day past the end, as an inclusive end might answer: it
			// belongs to the next report.
			for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
				dates = append(dates, day.Format("2006-01-02T15:04:05+00:00"))
				opens = append(opens, map[bool]any{true: 3.0, false: 0.0}[day.Format(time.DateOnly) == "2025-03-01"])
			}
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"date_times": dates, "results": []any{
				map[string]any{"groupings": map[string]any{"flow_id": "F1", "flow_message_id": "FM1", "send_channel": "email"},
					"statistics": map[string]any{"opens": opens}}}}}}
		}
		rows, err := klaviyoSync(t, f, settings, "flow_message_daily")
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0]["date"] != "2025-03-01" || rows[0]["opens"] != 3.0 || rows[0]["flow_id"] != "F1" {
			t.Fatalf("rows = %v", rows)
		}
		posts := f.posts["/api/flow-series-reports"]
		if fmt.Sprint(posts[0]["timeframe"]) != "map[end:2025-03-01T00:00:00 start:2025-01-01T00:00:00]" || posts[0]["interval"] != "daily" {
			t.Fatalf("first post = %v", posts[0])
		}
	})
	t.Run("segment membership by day from 2023-06-01 at the earliest, 100 segments a report", func(t *testing.T) {
		f := newKlaviyoFake(t)
		var segments []klaviyoResource
		for i := range 101 {
			segments = append(segments, klaviyoRes("segment", fmt.Sprintf("S%03d", i), nil, nil))
		}
		f.listings["/api/segments"] = segments
		f.reports["/api/segment-series-reports"] = func(attributes map[string]any) any {
			start := attributes["timeframe"].(map[string]any)["start"].(string)
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"date_times": []string{start[:10] + "T00:00:00+00:00"},
				"results": []any{map[string]any{"groupings": map[string]any{"segment_id": "S000"},
					"statistics": map[string]any{"total_members": []any{5.0}, "members_added": []any{0.0}}}}}}}
		}
		rows, err := klaviyoSync(t, f, `{"history_start":"2022-06-01"}`, "segment_daily")
		if err != nil {
			t.Fatal(err)
		}
		posts := f.posts["/api/segment-series-reports"]
		if len(rows) == 0 || rows[0]["date"] != "2023-06-01" || rows[0]["total_members"] != 5.0 {
			t.Fatalf("rows = %v", rows[:min(len(rows), 2)])
		}
		if fmt.Sprint(posts[0]["timeframe"]) != "map[end:2023-07-30T00:00:00 start:2023-06-01T00:00:00]" ||
			!strings.HasPrefix(posts[0]["filter"].(string), `any(segment_id,["S000",`) || strings.Contains(posts[0]["filter"].(string), "S100") {
			t.Fatalf("first post = %v", posts[0])
		}
		if last := posts[len(posts)-1]["filter"]; last != `any(segment_id,["S100"])` {
			t.Fatalf("last post's filter = %v", last)
		}
	})
	t.Run("a chosen segment that is gone fails its members", func(t *testing.T) {
		f := newKlaviyoFake(t)
		_, err := klaviyoSync(t, f, `{"segment_ids":["GONE"]}`, "segment_members")
		var refusal *RefusedError
		if !errors.As(err, &refusal) || refusal.Message != "Klaviyo has no segment GONE; choose segments this account has" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a flow action deleted mid-read is skipped", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		delete(f.listings, "/api/flow-actions/FA1/flow-messages")
		if rows, err := klaviyoSync(t, f, settings, "flow_messages"); err != nil || len(rows) != 0 {
			t.Fatalf("rows = %v, %v", rows, err)
		}
	})
	t.Run("flows live and archived, with the actions their listing left out, and every reported message", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		send := func(id, typ string) klaviyoResource {
			return klaviyoRes("flow-action", id, map[string]any{"definition": map[string]any{"type": typ}}, nil)
		}
		message := func(id string) klaviyoResource {
			return klaviyoRes("flow-message", id, map[string]any{"channel": "email", "definition": map[string]any{"name": id}}, nil)
		}
		// F1 names FA4, which its listing doesn't include; F2 is archived.
		f.listings["/api/flows"] = []klaviyoResource{
			klaviyoRes("flow", "F1", map[string]any{"name": "Welcome", "archived": false}, map[string]any{"flow-actions": []string{"FA1", "FA2", "FA4"}}),
			klaviyoRes("flow", "F2", map[string]any{"name": "Old welcome", "archived": true}, map[string]any{"flow-actions": []string{"FA3"}}),
		}
		f.included["/api/flows"] = append(f.included["/api/flows"], send("FA3", "send-email"))
		f.listings["/api/flows/F1/flow-actions"] = append(slices.Clone(f.included["/api/flows"][:2]), send("FA4", "send-sms"))
		f.listings["/api/flow-actions/FA3/flow-messages"] = []klaviyoResource{message("FM3")}
		f.listings["/api/flow-actions/FA4/flow-messages"] = []klaviyoResource{message("FM4")}
		f.reports["/api/flow-series-reports"] = func(attributes map[string]any) any {
			start := attributes["timeframe"].(map[string]any)["start"].(string)
			var results []any
			for _, m := range [][2]string{{"F1", "FM1"}, {"F2", "FM3"}, {"F1", "FM4"}} {
				results = append(results, map[string]any{"groupings": map[string]any{"flow_id": m[0], "flow_message_id": m[1], "send_channel": "email"},
					"statistics": map[string]any{"opens": []any{1.0}}})
			}
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"date_times": []string{start[:10] + "T00:00:00+00:00"},
				"results": results}}}
		}
		klaviyoPin(t, time.Date(2025, 1, 20, 12, 0, 0, 0, time.UTC))
		names := []string{"flows", "flow_actions", "flow_messages", "flow_message_daily"}
		sinks, rows := map[string]*rowSink{}, map[string]RowWriter{}
		var tables []Table
		for _, name := range names {
			sinks[name] = &rowSink{}
			rows[name] = sinks[name]
			tables = append(tables, Table{Name: name})
		}
		if _, err := f.kind().SyncPass(context.Background(), klaviyoSource(settings), tables, rows, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		if got := klaviyoIDsOf(sinks["flows"].rows, "id", "archived"); !slices.Equal(got, []string{"F1/false", "F2/true"}) {
			t.Fatalf("flows = %v", got)
		}
		if got := klaviyoIDsOf(sinks["flow_actions"].rows, "flow_id", "id"); !slices.Equal(got, []string{"F1/FA1", "F1/FA2", "F1/FA4", "F2/FA3"}) {
			t.Fatalf("flow actions = %v", got)
		}
		messages := klaviyoIDsOf(sinks["flow_messages"].rows, "id")
		if got := klaviyoIDsOf(sinks["flow_messages"].rows, "flow_id", "flow_action_id", "id"); !slices.Equal(got,
			[]string{"F1/FA1/FM1", "F1/FA4/FM4", "F2/FA3/FM3"}) {
			t.Fatalf("flow messages = %v", got)
		}
		for _, row := range sinks["flow_message_daily"].rows {
			if !slices.Contains(messages, klaviyoText(row["flow_message_id"])) {
				t.Errorf("flow_message_daily names %v, which flow_messages lacks", row["flow_message_id"])
			}
		}
		if len(sinks["flow_message_daily"].rows) != 3 {
			t.Fatalf("flow message daily = %v", sinks["flow_message_daily"].rows)
		}
		if !slices.ContainsFunc(f.gets, func(get string) bool {
			return strings.HasPrefix(get, "/api/flows?") && strings.Contains(get, url.QueryEscape("equals(archived,true)"))
		}) {
			t.Fatalf("archived flows never asked for: %v", f.gets)
		}
	})
	t.Run("a flow deleted before its actions are listed is skipped", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.listings["/api/flows"][0].Relationships = klaviyoRes("flow", "F1", nil, map[string]any{"flow-actions": []string{"FA1", "GONE"}}).Relationships
		flows, err := klaviyoSync(t, f, settings, "flows")
		if err != nil || len(flows) != 1 {
			t.Fatalf("flows = %v, %v", flows, err)
		}
		if actions, err := klaviyoSync(t, f, settings, "flow_actions"); err != nil || len(actions) != 0 {
			t.Fatalf("actions = %v, %v", actions, err)
		}
	})
	t.Run("campaign statistics of A/B send-time tests, messages being sent and cancelled ones", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		message := func(id, status string, attributes map[string]any) klaviyoResource {
			attributes["definition"].(map[string]any)["status"] = status
			return klaviyoRes("campaign-message", id, attributes, nil)
		}
		f.listings["/api/campaign-messages"] = []klaviyoResource{
			message("SENT", "sent", map[string]any{"definition": map[string]any{"send_options": map[string]any{"send_time": "2025-03-01T15:00:00+00:00"}}}),
			// An A/B send-time test: send times keyed by variation id, as
			// times or send-time objects, and one not scheduled; dated by
			// the first.
			message("AB", "sent", map[string]any{"definition": map[string]any{"send_options": map[string]any{"send_strategy": "ab_send_time_test",
				"send_time": nil, "send_times": map[string]any{"V2": "2025-02-10T09:00:00+00:00",
					"V1": map[string]any{"datetime": "2025-02-09T21:00:00+00:00", "is_local": false}, "V3": nil}}}}),
			message("SENDING", "sending", map[string]any{"definition": map[string]any{"send_options": map[string]any{"send_time": "2025-04-01T00:00:00+00:00"}}}),
			message("CANCELLED", "cancelled", map[string]any{"definition": map[string]any{"send_options": map[string]any{"send_time": "2025-05-01T00:00:00+00:00"}}}),
			// Cancelled before it was scheduled, or while scheduled ahead:
			// never sent, so in no report.
			message("UNTIMED", "cancelled", map[string]any{"created": "2025-06-01T00:00:00+00:00", "definition": map[string]any{}}),
			message("AHEAD", "cancelled", map[string]any{"definition": map[string]any{"send_options": map[string]any{"send_time": "2027-01-10T00:00:00+00:00"}}}),
			message("BEFORE", "sent", map[string]any{"definition": map[string]any{"send_options": map[string]any{"send_time": "2024-12-30T00:00:00+00:00"}}}),
			message("DRAFT", "draft", map[string]any{"definition": map[string]any{}}),
		}
		f.reports["/api/campaign-values-reports"] = func(attributes map[string]any) any {
			var results []any
			for _, id := range []string{"SENT", "AB", "SENDING", "CANCELLED", "UNTIMED", "AHEAD", "BEFORE", "DRAFT"} {
				if strings.Contains(attributes["filter"].(string), `"`+id+`"`) {
					results = append(results, map[string]any{"groupings": map[string]any{"campaign_message_id": id, "send_channel": "email"},
						"statistics": map[string]any{"recipients": 10.0}})
				}
			}
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"results": results}}}
		}
		klaviyoPin(t, time.Date(2025, 7, 1, 12, 0, 0, 0, time.UTC))
		rows, err := klaviyoSync(t, f, settings, "campaign_message_stats")
		if err != nil {
			t.Fatal(err)
		}
		if got := klaviyoIDsOf(rows, "campaign_message_id"); !slices.Equal(got, []string{"AB", "CANCELLED", "SENDING", "SENT"}) {
			t.Fatalf("rows = %v", got)
		}
		posts := f.posts["/api/campaign-values-reports"]
		if len(posts) != 1 || posts[0]["filter"] != `contains-any(campaign_message_id,["AB","SENT","SENDING","CANCELLED"])` ||
			fmt.Sprint(posts[0]["timeframe"]) != "map[end:2025-07-03T00:00:00 start:2025-02-08T00:00:00]" {
			t.Fatalf("posts = %v", posts)
		}
	})
	t.Run("a campaign message with no readable send time is left out alone, and the pass's other tables are read", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		undated := func(id, status string, options map[string]any) klaviyoResource {
			return klaviyoRes("campaign-message", id,
				map[string]any{"created": "2025-01-01T00:00:00+00:00", "definition": map[string]any{"status": status, "send_options": options}}, nil)
		}
		f.listings["/api/campaign-messages"] = []klaviyoResource{
			undated("EMPTY", "sent", map[string]any{"send_times": map[string]any{}}),
			undated("UNSCHEDULED", "sending", map[string]any{"send_times": map[string]any{"V1": nil}}),
			undated("SOON", "cancelled", map[string]any{"send_times": map[string]any{"V1": map[string]any{"datetime": "soon"}}}),
			undated("ARRAY", "sent", map[string]any{"send_times": []any{"2025-02-01T00:00:00+00:00"}}),
			klaviyoRes("campaign-message", "SENT", map[string]any{"definition": map[string]any{"status": "sent",
				"send_options": map[string]any{"send_time": "2025-03-01T15:00:00+00:00"}}}, nil),
		}
		f.reports["/api/campaign-values-reports"] = func(attributes map[string]any) any {
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"results": []any{
				map[string]any{"groupings": map[string]any{"campaign_message_id": "SENT", "send_channel": "email"},
					"statistics": map[string]any{"recipients": 10.0}}}}}}
		}
		klaviyoPin(t, time.Date(2025, 7, 1, 12, 0, 0, 0, time.UTC))
		before := testutil.ToFloat64(klaviyoMessagesUndated)
		names := []string{"metrics", "campaign_message_stats"}
		sinks, rows := map[string]*rowSink{}, map[string]RowWriter{}
		var tables []Table
		for _, name := range names {
			sinks[name] = &rowSink{}
			rows[name] = sinks[name]
			tables = append(tables, Table{Name: name})
		}
		if _, err := f.kind().SyncPass(context.Background(), klaviyoSource(settings), tables, rows, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		if got := klaviyoIDsOf(sinks["campaign_message_stats"].rows, "campaign_message_id"); !slices.Equal(got, []string{"SENT"}) {
			t.Fatalf("campaign message stats = %v", got)
		}
		if len(sinks["metrics"].rows) == 0 {
			t.Fatal("the pass's metrics weren't written")
		}
		if posts := f.posts["/api/campaign-values-reports"]; len(posts) != 1 || posts[0]["filter"] != `contains-any(campaign_message_id,["SENT"])` {
			t.Fatalf("posts = %v", posts)
		}
		if got := testutil.ToFloat64(klaviyoMessagesUndated) - before; got != 4 {
			t.Fatalf("undated messages counted = %v, want 4", got)
		}
	})
	t.Run("klaviyoSentAt says why a message has no date", func(t *testing.T) {
		for _, c := range []struct {
			status  string
			options any
			dating  klaviyoDating
			why     string
		}{
			{"sent", map[string]any{"send_times": map[string]any{}}, klaviyoUndated, "no send time"},
			{"sending", map[string]any{"send_times": map[string]any{"V1": nil}}, klaviyoUndated, "no send time"},
			{"sent", map[string]any{"send_time": "2025-03-01"}, klaviyoUndated, "no send time"},
			{"cancelled", map[string]any{"send_times": map[string]any{"V1": map[string]any{"datetime": "soon"}}}, klaviyoUndated,
				"a send time Helix can't read (map[datetime:soon])"},
			{"sent", map[string]any{"send_times": map[string]any{"V1": 7.0}}, klaviyoUndated, "a send time Helix can't read (7)"},
			{"cancelled", map[string]any{}, klaviyoNeverSent, ""},
			{"cancelled", nil, klaviyoNeverSent, ""},
		} {
			m := klaviyoRes("campaign-message", "M", map[string]any{"definition": map[string]any{"status": c.status, "send_options": c.options}}, nil)
			if at, dating, why := klaviyoSentAt(m); !at.IsZero() || dating != c.dating || why != c.why {
				t.Errorf("%s %v: %v, %v, %q", c.status, c.options, at, dating, why)
			}
		}
	})
	t.Run("a cancelled message scheduled past the report's end is in no report", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.listings["/api/campaign-messages"] = []klaviyoResource{klaviyoRes("campaign-message", "AHEAD",
			map[string]any{"definition": map[string]any{"status": "cancelled", "send_options": map[string]any{"send_time": "2025-07-10T00:00:00+00:00"}}}, nil)}
		klaviyoPin(t, time.Date(2025, 7, 1, 12, 0, 0, 0, time.UTC))
		rows, err := klaviyoSync(t, f, settings, "campaign_message_stats")
		if err != nil || len(rows) != 0 || len(f.posts["/api/campaign-values-reports"]) != 0 {
			t.Fatalf("rows = %v, %v, posts = %v", rows, err, f.posts)
		}
	})
	t.Run("every page of a report is read, the same request to its next link", func(t *testing.T) {
		start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
		klaviyoPin(t, start.AddDate(0, 0, 10))
		for _, c := range []struct {
			path, table, settings, group string
			columns                      []string
		}{
			{"/api/flow-series-reports", "flow_message_daily", settings, "flow_message_id", []string{"flow_message_id", "date"}},
			{"/api/segment-series-reports", "segment_daily", `{"history_start":"2025-01-01","segment_ids":["S1"]}`, "segment_id", []string{"segment_id", "date"}},
			{"/api/campaign-values-reports", "campaign_message_stats", settings, "campaign_message_id", []string{"campaign_message_id"}},
			{"/api/flow-values-reports", "flow_message_monthly", settings, "flow_message_id", []string{"flow_message_id"}},
		} {
			t.Run(c.table, func(t *testing.T) {
				f := newKlaviyoFake(t)
				f.listings["/api/campaign-messages"] = []klaviyoResource{klaviyoRes("campaign-message", "M1",
					map[string]any{"definition": map[string]any{"status": "sent", "send_options": map[string]any{"send_time": "2025-01-02T00:00:00+00:00"}}}, nil)}
				f.reports[c.path] = func(map[string]any) any {
					// Page 1 holds G1 and G2 and links page 2, which holds G3
					// and, as a continuation may, no dates of its own.
					result := func(id string) any {
						return map[string]any{"groupings": map[string]any{c.group: id, "send_channel": "email"},
							"statistics": map[string]any{"recipients": 1.0, "opens": []any{1.0}, "total_members": []any{1.0}}}
					}
					if f.cursor == "" {
						return map[string]any{"data": map[string]any{"attributes": map[string]any{"date_times": []string{"2025-01-02T00:00:00+00:00"},
							"results": []any{result("G1"), result("G2")}}}, "links": map[string]any{"next": f.url + c.path + "/?page_cursor=p2"}}
					}
					if f.cursor != "p2" {
						t.Errorf("page cursor %q", f.cursor)
					}
					return map[string]any{"data": map[string]any{"attributes": map[string]any{"results": []any{result("G3")}}}, "links": map[string]any{}}
				}
				rows, err := klaviyoSync(t, f, c.settings, c.table)
				if err != nil {
					t.Fatal(err)
				}
				want := []string{"G1", "G2", "G3"}
				if len(c.columns) == 2 {
					want = []string{"G1/2025-01-02", "G2/2025-01-02", "G3/2025-01-02"}
				}
				if got := klaviyoIDsOf(rows, c.columns...); !slices.Equal(got, want) {
					t.Fatalf("rows = %v", got)
				}
				if posts := f.posts[c.path]; len(posts) != 2 || fmt.Sprint(posts[0]) != fmt.Sprint(posts[1]) {
					t.Fatalf("posts = %v", posts)
				}
			})
		}
	})
}

func TestKlaviyoEventsPageTimeout(t *testing.T) {
	klaviyoNoPace(t)
	for _, tc := range []struct {
		name      string
		timeouts  int32 // How many requests of the second page time out.
		endsAt    int32 // The request of the second page the sync ends during, 0 for none.
		wantIDs   []string
		wantCalls int32
		wantErr   error
	}{
		{"resumes the same page", 1, 0, []string{"first", "second"}, 2, nil},
		{"resumes after every retry but the last timed out", maxRetries, 0, []string{"first", "second"}, maxRetries + 1, nil},
		{"stops when the retries are spent", maxRetries + 1, 0, []string{"first"}, maxRetries + 1, context.DeadlineExceeded},
		{"stops when the sync ends", maxRetries + 1, 2, []string{"first"}, 2, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, end := context.WithCancel(t.Context())
			defer end()
			const first = "/api/events?include=attributions"
			const second = "/api/events?include=attributions&page%5Bcursor%5D=next"
			var firstCalls, secondCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case first:
					firstCalls.Add(1)
					fmt.Fprintf(w, `{"data":[{"type":"event","id":"first"}],"links":{"next":%q}}`, "http://"+r.Host+second)
				case second:
					call := secondCalls.Add(1)
					if call == tc.endsAt {
						end()
					}
					if call <= tc.timeouts {
						<-r.Context().Done() // The client times out waiting for headers.
						return
					}
					fmt.Fprint(w, `{"data":[{"type":"event","id":"second"}]}`)
				default:
					t.Errorf("unexpected request: %s", r.URL.RequestURI())
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			transport := server.Client().Transport.(*http.Transport).Clone()
			transport.ResponseHeaderTimeout = 250 * time.Millisecond
			defer transport.CloseIdleConnections()
			k := &klaviyoKind{base: server.URL, http: &http.Client{Transport: transport}}

			var ids []string
			err := k.client(Source{Secret: klaviyoTestKey}).list(ctx, "/api/events",
				url.Values{"include": {"attributions"}}, func(page klaviyoPage) error {
					ids = append(ids, page.Data[0].ID)
					return nil
				})
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("list error = %v, want %v", err, tc.wantErr)
			}
			if !slices.Equal(ids, tc.wantIDs) || firstCalls.Load() != 1 || secondCalls.Load() != tc.wantCalls {
				t.Errorf("ids = %v, first page requests = %d, second page requests = %d", ids, firstCalls.Load(), secondCalls.Load())
			}
		})
	}
}

func TestKlaviyoErrors(t *testing.T) {
	settings := `{"history_start":"2025-01-01","event_metric_ids":["MSHOP"],"conversion_metric_id":"MSHOP"}`
	refusal := func(t *testing.T, err error, want string) {
		t.Helper()
		var r *RefusedError
		if !errors.As(err, &r) || r.Message != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
		if strings.Contains(err.Error(), klaviyoTestKey) {
			t.Fatalf("the error names the key: %v", err)
		}
	}
	t.Run("a rate limit and an outage are retried", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.statuses["/api/lists"] = []int{http.StatusTooManyRequests, http.StatusServiceUnavailable}
		f.headers["/api/lists"] = http.Header{"Retry-After": {"1"}}
		if rows, err := klaviyoSync(t, f, settings, "lists"); err != nil || len(rows) != 1 {
			t.Fatalf("rows = %v, %v", rows, err)
		}
	})
	t.Run("a report's server error is retried: the POST only reads", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.statuses["/api/flow-series-reports"] = []int{http.StatusBadGateway}
		f.reports["/api/flow-series-reports"] = func(map[string]any) any { return map[string]any{"data": map[string]any{}} }
		if _, err := klaviyoSync(t, f, `{"history_start":"2026-11-01","conversion_metric_id":"MSHOP"}`, "flow_message_daily"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a rate limit past the retries is refused with when it lifts", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.statuses["/api/lists"] = slices.Repeat([]int{http.StatusTooManyRequests}, maxRetries+1)
		f.headers["/api/lists"] = http.Header{"Retry-After": {"30"}}
		_, err := klaviyoSync(t, f, settings, "lists")
		refusal(t, err, "Klaviyo's rate limit for this account is used up; Helix will retry when it lifts")
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Until(limit.Until) < 20*time.Second {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("the day's reports used up are refused, not waited for", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.statuses["/api/flow-series-reports"] = []int{http.StatusTooManyRequests}
		f.headers["/api/flow-series-reports"] = http.Header{"Retry-After": {"36000"}}
		_, err := klaviyoSync(t, f, `{"history_start":"2026-11-01","conversion_metric_id":"MSHOP"}`, "flow_message_daily")
		refusal(t, err, "this Klaviyo account has used its 225 reports for today, shared with its other integrations; Helix will read the reports again when the limit resets")
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Until(limit.Until) < 9*time.Hour || len(f.posts["/api/flow-series-reports"]) != 0 {
			t.Fatalf("err = %v, posts = %d", err, len(f.posts["/api/flow-series-reports"]))
		}
	})
	t.Run("a scope lost mid-sync fails the table, naming it", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.denied = []string{"/api/lists/L1/profiles"}
		_, err := klaviyoSync(t, f, settings, "list_members")
		refusal(t, err, "this Klaviyo key lost Read access to Lists and Profiles (lists:read, profiles:read); give it back or create a new Read-Only key")
	})
	t.Run("a rejected key fails the sync as an AuthError", func(t *testing.T) {
		f := newKlaviyoFake(t)
		sink := &rowSink{}
		_, err := f.kind().Sync(context.Background(), Source{Secret: "pk_" + strings.Repeat("Wrong", 4)}, Table{Name: "lists"}, sink)
		var authErr *AuthError
		if !errors.As(err, &authErr) || len(sink.rows) != 0 {
			t.Fatalf("err = %v, rows = %v", err, sink.rows)
		}
	})
	for name, c := range map[string]struct {
		status int
		want   string
	}{
		"a retired revision": {http.StatusGone, "Klaviyo retired the API revision Helix reads (2026-10-15); update Helix"},
		"a bad request":      {http.StatusBadRequest, "Klaviyo refused Helix's request for /api/lists: the test refused it"},
		"another status":     {http.StatusConflict, "Klaviyo returned HTTP 409 for /api/lists: the test refused it; try again"},
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			f := newKlaviyoFake(t)
			f.statuses["/api/lists"] = []int{c.status}
			_, err := klaviyoSync(t, f, settings, "lists")
			refusal(t, err, c.want)
		})
	}
	t.Run("a page link to another host is never followed", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.listings["/api/lists"] = append(f.listings["/api/lists"], klaviyoRes("list", "L2", nil, nil))
		f.nextHost = "https://elsewhere.example"
		saved := klaviyoPageCap
		klaviyoPageCap = 1
		t.Cleanup(func() { klaviyoPageCap = saved })
		_, err := klaviyoSync(t, f, settings, "list_members")
		refusal(t, err, "Klaviyo sent a page link to another host")
	})
	for name, c := range map[string]struct {
		host, path, want string
	}{
		"to another host":   {"https://elsewhere.example", "/api/flow-series-reports", "Klaviyo sent a page link to another host"},
		"to another report": {"", "/api/campaign-values-reports", "Klaviyo sent a page link of /api/flow-series-reports to another report"},
	} {
		t.Run("a report's page link "+name+" is never followed", func(t *testing.T) {
			f := newKlaviyoFake(t)
			f.reports["/api/flow-series-reports"] = func(map[string]any) any {
				return map[string]any{"data": map[string]any{}, "links": map[string]any{"next": cmp.Or(c.host, f.url) + c.path + "?page_cursor=p2"}}
			}
			_, err := klaviyoSync(t, f, `{"history_start":"2026-11-01","conversion_metric_id":"MSHOP"}`, "flow_message_daily")
			refusal(t, err, c.want)
			if len(f.posts["/api/flow-series-reports"]) != 1 || len(f.posts["/api/campaign-values-reports"]) != 0 {
				t.Fatalf("posts = %v", f.posts)
			}
		})
	}
	t.Run("a metric aggregate's page link to another host is never followed", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		f.reports["/api/metric-aggregates"] = func(map[string]any) any {
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"dates": []string{}, "data": []any{}}},
				"links": map[string]any{"next": "https://elsewhere.example/api/metric-aggregates?page_cursor=p2"}}
		}
		_, err := klaviyoSync(t, f, settings, "metric_daily")
		refusal(t, err, "Klaviyo sent a page link to another host")
	})
	t.Run("a page without data fails the read", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.mu.Lock()
		delete(f.listings, "/api/lists")
		f.mu.Unlock()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"links":{}}`))
		}))
		t.Cleanup(server.Close)
		k := kindOf(t, NewCatalog(Endpoints{Klaviyo: server.URL}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "klaviyo")
		_, err := k.Sync(context.Background(), klaviyoSource(`{}`), Table{Name: "lists"}, &rowSink{})
		if err == nil || !strings.Contains(err.Error(), "the page has no data") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("an unknown table is refused", func(t *testing.T) {
		f := newKlaviyoFake(t)
		if _, err := klaviyoSync(t, f, settings, "orders"); err == nil {
			t.Fatal("synced a table Klaviyo has none of")
		}
	})
}

// TestKlaviyoAddedStatistics reads the reports of an account Klaviyo gives
// the statistics before klaviyoAddedStatistics and refuses one of those.
func TestKlaviyoAddedStatistics(t *testing.T) {
	klaviyoPin(t, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	const settings = `{"history_start":"2025-01-01","conversion_metric_id":"MSHOP"}`
	paths := map[string]string{
		"campaign_message_stats": "/api/campaign-values-reports",
		"flow_message_daily":     "/api/flow-series-reports",
		"flow_message_monthly":   "/api/flow-values-reports",
	}
	account := func(t *testing.T) *klaviyoFake {
		f := newKlaviyoFake(t)
		f.listings["/api/campaign-messages"] = nil
		for id, day := range map[string]string{"M1": "2025-01-10", "M2": "2026-06-01"} { // a report each
			f.listings["/api/campaign-messages"] = append(f.listings["/api/campaign-messages"], klaviyoRes("campaign-message", id,
				map[string]any{"definition": map[string]any{"status": "sent", "send_options": map[string]any{"send_time": day + "T15:00:00+00:00"}}}, nil))
		}
		for _, path := range paths {
			f.reports[path] = func(attributes map[string]any) any {
				start := attributes["timeframe"].(map[string]any)["start"].(string)
				statistics := map[string]any{}
				for _, name := range attributes["statistics"].([]any) {
					statistics[name.(string)] = 3.0
					if path == "/api/flow-series-reports" {
						statistics[name.(string)] = []any{3.0}
					}
				}
				return map[string]any{"data": map[string]any{"attributes": map[string]any{"date_times": []string{start + "+00:00"},
					"results": []any{map[string]any{"groupings": map[string]any{"campaign_message_id": "M" + start, "flow_message_id": "FM1",
						"flow_id": "F1", "send_channel": "email"}, "statistics": statistics}}}}}
			}
		}
		return f
	}
	asksAdded := func(attributes map[string]any) bool {
		return slices.ContainsFunc(attributes["statistics"].([]any), func(name any) bool {
			return slices.Contains([]string{"unsubscribe_uniques", "unsubscribe_rate", "message_segment_count_sum"}, name.(string))
		})
	}
	for _, refused := range []string{"unsubscribe_uniques", "unsubscribe_rate", "message_segment_count_sum"} {
		t.Run("a pass goes on without them once a report refuses "+refused, func(t *testing.T) {
			for table, path := range paths {
				want, err := klaviyoSync(t, account(t), settings, table)
				if err != nil || len(want) < 2 {
					t.Fatalf("%s: %d rows, %v", table, len(want), err)
				}
				f := account(t)
				f.refusedStatistics = map[string]string{path: refused}
				rows, err := klaviyoSync(t, f, settings, table)
				if err != nil || len(rows) != len(want) {
					t.Fatalf("%s: %d rows, want %d: %v", table, len(rows), len(want), err)
				}
				for i, row := range rows {
					for _, name := range []string{"unsubscribe_uniques", "unsubscribe_rate", "message_segment_count_sum"} {
						if v, ok := row[name]; !ok || v != nil {
							t.Fatalf("%s: %s = %v (present: %t)", table, name, v, ok)
						}
						want[i][name] = nil
					}
				}
				if string(encodeJSON(rows)) != string(encodeJSON(want)) {
					t.Fatalf("%s: rows = %s, want %s", table, encodeJSON(rows), encodeJSON(want))
				}
				// One report refused, then one a window.
				posts := f.posts[path]
				if len(posts) != len(want)+1 || !asksAdded(posts[0]) || slices.ContainsFunc(posts[1:], asksAdded) {
					t.Fatalf("%s: %d reports for %d windows", table, len(posts), len(want))
				}
			}
		})
	}
	t.Run("another report still asks for them", func(t *testing.T) {
		f := account(t)
		f.refusedStatistics = map[string]string{paths["campaign_message_stats"]: "unsubscribe_rate"}
		campaigns, flows := &rowSink{}, &rowSink{}
		if _, err := f.kind().SyncPass(context.Background(), klaviyoSource(settings), []Table{{Name: "campaign_message_stats"}, {Name: "flow_message_daily"}},
			map[string]RowWriter{"campaign_message_stats": campaigns, "flow_message_daily": flows}, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		if campaigns.rows[0]["unsubscribe_rate"] != nil || flows.rows[0]["unsubscribe_rate"] != 3.0 {
			t.Fatalf("campaigns = %v, flows = %v", campaigns.rows[0], flows.rows[0])
		}
	})
	t.Run("a refusal of the others too fails the read", func(t *testing.T) {
		f := account(t)
		f.refusedStatistics = map[string]string{"/api/flow-series-reports": "opens"}
		_, err := klaviyoSync(t, f, settings, "flow_message_daily")
		var r *RefusedError
		if !errors.As(err, &r) || r.Message != "Klaviyo refused Helix's request for /api/flow-series-reports: 'opens' is not a valid statistic." ||
			len(f.posts["/api/flow-series-reports"]) != 2 {
			t.Fatalf("%d reports, %v", len(f.posts["/api/flow-series-reports"]), err)
		}
	})
	t.Run("any other refusal is never asked again", func(t *testing.T) {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusTooManyRequests, http.StatusNotImplemented} {
			f := account(t)
			f.statuses["/api/flow-series-reports"] = []int{status}
			f.headers["/api/flow-series-reports"] = http.Header{"Retry-After": {"36000"}}
			if _, err := klaviyoSync(t, f, settings, "flow_message_daily"); err == nil || len(f.posts["/api/flow-series-reports"]) != 0 {
				t.Errorf("HTTP %d: %d more reports, %v", status, len(f.posts["/api/flow-series-reports"]), err)
			}
		}
	})
	t.Run("a refused later page is not the statistics'", func(t *testing.T) {
		f := account(t)
		answer := f.reports["/api/flow-series-reports"]
		f.reports["/api/flow-series-reports"] = func(attributes map[string]any) any {
			page := answer(attributes).(map[string]any)
			page["links"] = map[string]any{"next": f.url + "/api/flow-series-reports?page_cursor=p2"}
			return page
		}
		f.statuses["/api/flow-series-reports"] = []int{0, http.StatusBadRequest}
		if _, err := klaviyoSync(t, f, settings, "flow_message_daily"); err == nil || len(f.posts["/api/flow-series-reports"]) != 1 {
			t.Fatalf("%d reports, %v", len(f.posts["/api/flow-series-reports"]), err)
		}
	})
}

// TestKlaviyoDefinitionLimits: only a report spends the day's reports.
func TestKlaviyoDefinitionLimits(t *testing.T) {
	for table, c := range map[string]struct{ path, want string }{
		"forms":             {"/api/forms", "Klaviyo's rate limit for this account is used up"},
		"custom_metrics":    {"/api/custom-metrics", "Klaviyo's rate limit for this account is used up"},
		"mapped_metrics":    {"/api/mapped-metrics", "Klaviyo's rate limit for this account is used up"},
		"tracking_settings": {"/api/tracking-settings", "Klaviyo's rate limit for this account is used up"},
		"form_daily":        {"/api/form-series-reports", "this Klaviyo account has used its 225 reports for today"},
	} {
		f := newKlaviyoFake(t)
		f.statuses[c.path] = []int{http.StatusTooManyRequests}
		f.headers[c.path] = http.Header{"Retry-After": {"36000"}}
		if _, err := klaviyoSync(t, f, `{"history_start":"2025-01-01"}`, table); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", table, err)
		}
	}
}

func TestKlaviyoTemplates(t *testing.T) {
	ctx := context.Background()
	src := klaviyoSource(`{}`)
	t.Run("pages and replays template content", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.listings["/api/templates"] = []klaviyoResource{
			klaviyoRes("template", "T1", map[string]any{"text": "Hello", "html": "<p>Hello</p>", "name": "Promo", "created": "2025-01-01T00:00:00+00:00", "updated": "2025-01-02T00:00:00+00:00"}, nil),
			klaviyoRes("template", "T2", map[string]any{"text": "", "html": nil}, nil),
		}
		saved := klaviyoPageCap
		klaviyoPageCap = 1
		t.Cleanup(func() { klaviyoPageCap = saved })
		for range 2 {
			sink := &rowSink{}
			if _, err := f.kind().Sync(ctx, src, Table{Name: "templates"}, sink); err != nil {
				t.Fatal(err)
			}
			want := `[{"created":"2025-01-01T00:00:00+00:00","html":"<p>Hello</p>","id":"T1","name":"Promo","text":"Hello","updated":"2025-01-02T00:00:00+00:00"},{"created":null,"html":null,"id":"T2","name":null,"text":"","updated":null}]`
			var expected any
			if err := json.Unmarshal([]byte(want), &expected); err != nil {
				t.Fatal(err)
			}
			if string(encodeJSON(sink.rows)) != string(encodeJSON(expected)) {
				t.Fatalf("rows: %s", encodeJSON(sink.rows))
			}
		}
		if len(f.gets) != 4 || !strings.Contains(f.gets[1], "page%5Bcursor%5D=1") ||
			!strings.Contains(f.gets[0], "fields%5Btemplate%5D=html%2Ctext%2Cname%2Ccreated%2Cupdated") {
			t.Fatalf("requests: %v", f.gets)
		}
	})
	t.Run("an empty template list writes no rows", func(t *testing.T) {
		f := newKlaviyoFake(t)
		sink := &rowSink{}
		if _, err := f.kind().Sync(ctx, src, Table{Name: "templates"}, sink); err != nil || len(sink.rows) != 0 {
			t.Fatalf("rows: %v, err: %v", sink.rows, err)
		}
	})
	t.Run("missing scope leaves other tables available", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.denied = []string{"/api/templates"}
		d, err := f.kind().Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool {
			return u.Name == "templates" && strings.Contains(u.Reason, "templates:read")
		}) || !slices.ContainsFunc(d.Tables, func(table Table) bool { return table.Name == "lists" }) {
			t.Fatalf("unavailable: %v", d.Unavailable)
		}
	})
}

func TestKlaviyoFormsAndDefinitions(t *testing.T) {
	ctx := context.Background()
	src := klaviyoSource(`{"history_start":"2025-01-01"}`)
	f := newKlaviyoFake(t)
	f.listings["/api/forms"] = []klaviyoResource{
		klaviyoRes("form", "F1", map[string]any{"name": "Popup", "status": "live", "ab_test": false}, nil),
		klaviyoRes("form", "GONE", map[string]any{}, nil),
	}
	f.listings["/api/forms/F1/form-versions"] = []klaviyoResource{
		klaviyoRes("form-version", "7", map[string]any{"form_type": "popup", "ab_test": map[string]any{"variation_name": "B"}}, nil),
	}
	f.listings["/api/custom-metrics"] = []klaviyoResource{klaviyoRes("custom-metric", "C1", map[string]any{"name": "Revenue",
		"definition": map[string]any{"aggregation_method": "value", "metric_groups": []any{}}}, nil)}
	f.listings["/api/mapped-metrics"] = []klaviyoResource{klaviyoRes("mapped-metric", "revenue", map[string]any{},
		map[string]any{"custom-metric": "C1", "metric": "M9"})}
	f.listings["/api/tracking-settings"] = []klaviyoResource{klaviyoRes("tracking-setting", "S", map[string]any{"auto_add_parameters": true}, nil)}
	f.reports["/api/form-series-reports"] = func(attributes map[string]any) any {
		start := attributes["timeframe"].(map[string]any)["start"].(string)[:10]
		results := []any{}
		if start == "2025-03-01" { // the second window of 59 days
			results = []any{map[string]any{"groupings": map[string]any{"form_id": "F1", "form_version_id": "7"},
				"statistics": map[string]any{"viewed_form": []any{9, 0}}}}
		}
		if start == "2025-01-01" {
			results = []any{map[string]any{"groupings": map[string]any{"form_id": "F1", "form_version_id": "7"},
				"statistics": map[string]any{"viewed_form": []any{3, 0}, "submit_rate": []any{0.5, 0}}}}
		}
		return map[string]any{"data": map[string]any{"attributes": map[string]any{
			"date_times": []string{start + "T00:00:00+00:00", "2025-01-02T00:00:00+00:00"}, "results": results}}}
	}
	read := func(table string) string {
		sink := &rowSink{}
		if _, err := f.kind().Sync(ctx, src, Table{Name: table}, sink); err != nil {
			t.Fatal(table, err)
		}
		return string(encodeJSON(sink.rows))
	}
	for table, want := range map[string][]string{
		"forms":             {`"id":"F1"`, `"status":"live"`, `"ab_test":false`},
		"form_versions":     {`"form_id":"F1"`, `"ab_test_variation_name":"B"`, `"form_type":"popup"`},
		"form_daily":        {`"date":"2025-01-01"`, `"form_version_id":"7"`, `"submit_rate":0.5`, `"viewed_form":3`, `"date":"2025-03-01"`, `"viewed_form":9`},
		"custom_metrics":    {`"aggregation_method":"value"`, `"metric_groups":[]`},
		"mapped_metrics":    {`"custom_metric_id":"C1"`, `"metric_id":"M9"`},
		"tracking_settings": {`"auto_add_parameters":true`},
	} {
		got := read(table)
		for _, part := range want {
			if !strings.Contains(got, part) {
				t.Errorf("%s: no %s in %s", table, part, got)
			}
		}
		if table == "form_daily" && strings.Contains(got, "2025-01-02") {
			t.Errorf("a day of nothing is kept: %s", got)
		}
	}
	if !slices.Contains(f.gets, "/api/mapped-metrics?include=custom-metric%2Cmetric") {
		t.Errorf("mapped metrics asked without their linkage: %v", f.gets)
	}
	// A long history reads its latest 36 months: every 59 days are a report of
	// the account's 225 a day, which the other tables' reports share.
	klaviyoPin(t, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	f.posts["/api/form-series-reports"] = nil
	if _, err := klaviyoSync(t, f, `{"history_start":"2012-01-01"}`, "form_daily"); err != nil {
		t.Fatal(err)
	}
	if posts := f.posts["/api/form-series-reports"]; len(posts) != 19 || fmt.Sprint(posts[0]["timeframe"]) != "map[end:2023-08-13T00:00:00 start:2023-06-15T00:00:00]" {
		t.Errorf("%d reports, the first of %v", len(posts), posts[0]["timeframe"])
	}
	// A 404 on a form's first page is a form gone (GONE above); one on a later
	// page fails the table rather than keep part of a form's versions.
	many := []klaviyoResource{}
	for i := range 101 {
		many = append(many, klaviyoRes("form-version", strconv.Itoa(1000+i), map[string]any{}, nil))
	}
	f.listings["/api/forms/F1/form-versions"] = many
	f.statuses["/api/forms/F1/form-versions"] = []int{0, http.StatusNotFound}
	if _, err := f.kind().Sync(ctx, src, Table{Name: "form_versions"}, &rowSink{}); err == nil {
		t.Error("form_versions: a later page's 404 passed as a whole read")
	}
	f.denied = []string{"/api/forms", "/api/tracking-settings"}
	d, err := f.kind().Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	for table, scope := range map[string]string{"forms": "forms:read", "form_daily": "forms:read", "tracking_settings": "tracking-settings:read"} {
		if !slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool { return u.Name == table && strings.Contains(u.Reason, scope) }) {
			t.Errorf("%s: %v", table, d.Unavailable)
		}
	}
}

func TestKlaviyoRoutes(t *testing.T) {
	for _, path := range []string{"/api/accounts", "/api/profiles", "/api/lists", "/api/lists/L1/profiles", "/api/segments",
		"/api/segments/S1/profiles", "/api/segment-series-reports", "/api/campaigns", "/api/campaign-messages",
		"/api/campaign-values-reports", "/api/flows", "/api/flow-actions/FA1/flow-messages", "/api/flow-messages/FM1", "/api/flow-series-reports",
		"/api/metrics", "/api/metric-aggregates", "/api/events", "/api/coupons", "/api/coupons/SPRING/coupon-codes", "/api/coupon-codes", "/api/templates",
		"/api/forms", "/api/forms/F1/form-versions", "/api/form-series-reports", "/api/custom-metrics", "/api/mapped-metrics",
		"/api/tracking-settings"} {
		if scopes, family := klaviyoRoute(path); len(scopes) == 0 || family >= klaviyoFamilies || klaviyoPaces[family] <= 0 {
			t.Errorf("%s: scopes %v, family %d", path, scopes, family)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("an unknown path has a route")
		}
	}()
	klaviyoRoute("/api/unknown")
}

func TestKlaviyoCouponRoutes(t *testing.T) {
	if scopes, _ := klaviyoRoute("/api/coupons/SPRING/coupon-codes"); !slices.Equal(scopes, []klaviyoScope{klaviyoCouponCodes}) {
		t.Fatalf("a coupon's codes need %v", scopes)
	}
	if scopes, _ := klaviyoRoute("/api/coupons"); !slices.Equal(scopes, []klaviyoScope{klaviyoCoupons}) {
		t.Fatalf("coupons need %v", scopes)
	}
}

func TestKlaviyoSplit(t *testing.T) {
	from := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(100 * time.Hour)
	got := klaviyoSplit(from, to, 4)
	if len(got) != 4 || !got[0][0].Equal(from) || !got[3][1].Equal(to) {
		t.Fatalf("ranges = %v", got)
	}
	for i := 1; i < len(got); i++ {
		if !got[i][0].Equal(got[i-1][1]) {
			t.Fatalf("ranges %d and %d leave a gap: %v", i-1, i, got)
		}
	}
	if short := klaviyoSplit(from, from.Add(time.Second), 4); len(short) != 1 {
		t.Fatalf("a second's ranges = %v", short)
	}
}

// klaviyoPin sets the clock Klaviyo's reads date their days by to now,
// until the test ends: a test's windows then don't move with the day.
func klaviyoPin(t *testing.T, now time.Time) {
	t.Helper()
	saved := klaviyoNow
	klaviyoNow = func() time.Time { return now }
	t.Cleanup(func() { klaviyoNow = saved })
}
