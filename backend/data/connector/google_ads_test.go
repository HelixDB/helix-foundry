package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// googleAdsToday is the day the tests pin the kind's clock to: Google's
// floor is then 2023-11-14, the kind's 2023-11-16.
var googleAdsToday = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func googleAdsPin(t *testing.T) {
	t.Helper()
	saved := googleAdsNow
	googleAdsNow = func() time.Time { return googleAdsToday }
	t.Cleanup(func() { googleAdsNow = saved })
}

// googleAdsUserSecret is authorized-user JSON, its parts built at run
// time so no fixture looks like a real Google secret.
func googleAdsUserSecret() string {
	raw, _ := json.Marshal(map[string]string{"type": "authorized_user", "client_id": "48210-fake.apps.googleusercontent.com",
		"client_secret": "fake-client-" + "secret", "refresh_token": "fake-refresh-" + "token"})
	return string(raw)
}

// googleAdsFake plays the Google Ads API and Google's token endpoint. It
// answers a search from results by customer and FROM resource: a query of
// days the rows of those days, any other the rows without a day, two rows
// a batch.
type googleAdsFake struct {
	t          *testing.T
	mu         sync.Mutex
	accessible []string
	results    map[string]map[string][]string
	// hook answers a search before results when its ok is true.
	hook func(customer, query string) (status int, body string, ok bool)
	// tokenAnswer, when set, answers the token endpoint.
	tokenAnswer func() (int, string)
	// reject answers the first token's first API request with 401.
	reject    bool
	exchanges int
	// asked are the searches, as "customer login: query".
	asked []string
	// listLogins are the login-customer-id headers listAccessibleCustomers got.
	listLogins []string
	// count answers a count of a query's rows; counted are those asked.
	count   func(customer, query string) (status int, body string)
	counted []string
}

var googleAdsBetweenRE = regexp.MustCompile(`segments\.date BETWEEN '([0-9-]+)' AND '([0-9-]+)'`)
var googleAdsFromRE = regexp.MustCompile(` FROM ([a-z_]+)`)
var googleAdsLimitRE = regexp.MustCompile(` LIMIT (\d+)$`)
var googleAdsOneDayRE = regexp.MustCompile(`segments\.date = '([0-9-]+)'`)
var googleAdsChangedRE = regexp.MustCompile(`change_event\.change_date_time >= '([^']+)' AND change_event\.change_date_time < '([^']+)'`)

func (f *googleAdsFake) serve() *googleAdsKind {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		status, body := f.answer(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	f.t.Cleanup(server.Close)
	return kindOf(f.t, NewCatalog(Endpoints{GoogleAds: server.URL, GoogleToken: server.URL + "/token"}, Guard{AllowPrivate: true},
		S3Options{}, EventsOptions{}), "google_ads").(*googleAdsKind)
}

func (f *googleAdsFake) answer(r *http.Request) (int, string) {
	if r.URL.Path == "/token" {
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("token request: %v", err)
		}
		switch r.PostForm.Get("grant_type") {
		case "refresh_token":
			if r.PostForm.Get("refresh_token") != "fake-refresh-token" || r.PostForm.Get("client_secret") != "fake-client-secret" {
				f.t.Errorf("refresh grant = %v", r.PostForm)
			}
		case "urn:ietf:params:oauth:grant-type:jwt-bearer":
			if r.PostForm.Get("assertion") == "" {
				f.t.Errorf("jwt grant = %v", r.PostForm)
			}
		default:
			f.t.Errorf("token grant = %v", r.PostForm)
		}
		if f.tokenAnswer != nil {
			return f.tokenAnswer()
		}
		f.exchanges++
		return http.StatusOK, fmt.Sprintf(`{"access_token":"tok-%d","token_type":"Bearer","expires_in":3599}`, f.exchanges)
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer tok-")
	if !ok {
		f.t.Errorf("request without a token: %s", r.URL)
		return http.StatusUnauthorized, `{}`
	}
	if r.Header.Get("developer-token") != "" {
		f.t.Errorf("a developer token was sent")
	}
	if f.reject && token == "1" {
		f.reject = false
		return http.StatusUnauthorized, `{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}`
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v26/customers:listAccessibleCustomers":
		f.listLogins = append(f.listLogins, r.Header.Get("login-customer-id"))
		names := make([]string, len(f.accessible))
		for i, id := range f.accessible {
			names[i] = fmt.Sprintf("%q", "customers/"+id)
		}
		return http.StatusOK, `{"resourceNames":[` + strings.Join(names, ",") + `]}`
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/googleAds:searchStream"):
		customer := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v26/customers/"), "/googleAds:searchStream")
		var body struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Errorf("search body: %v", err)
		}
		f.asked = append(f.asked, customer+" "+r.Header.Get("login-customer-id")+": "+body.Query)
		// Google selects a recommendation's impact whole, none of its fields.
		if strings.Contains(body.Query, "recommendation.impact.") {
			return http.StatusBadRequest, `[{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Request contains an invalid argument."}}]`
		}
		if f.hook != nil {
			if status, out, ok := f.hook(customer, body.Query); ok {
				return status, out
			}
		}
		return http.StatusOK, f.search(customer, body.Query)
	}
	if customer, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v26/customers/"), "/googleAds:search"); ok && f.count != nil {
		var body struct {
			Query    string `json:"query"`
			Settings struct {
				OmitResults bool `json:"omitResults"`
				Total       bool `json:"returnTotalResultsCount"`
			} `json:"searchSettings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.Settings.OmitResults || !body.Settings.Total {
			f.t.Errorf("count body = %+v, %v", body, err)
		}
		f.counted = append(f.counted, customer+" "+r.Header.Get("login-customer-id")+": "+body.Query)
		return f.count(customer, body.Query)
	}
	f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
	return http.StatusNotFound, `{}`
}

func (f *googleAdsFake) search(customer, query string) string {
	from := googleAdsFromRE.FindStringSubmatch(query)
	if from == nil {
		f.t.Errorf("query without FROM: %s", query)
		return `[]`
	}
	var rows []string
	days := googleAdsBetweenRE.FindStringSubmatch(query)
	if one := googleAdsOneDayRE.FindStringSubmatch(query); one != nil {
		days = []string{one[0], one[1], one[1]}
	}
	changed := googleAdsChangedRE.FindStringSubmatch(query)
	for _, raw := range f.results[customer][from[1]] {
		var r struct {
			Segments struct {
				Date string `json:"date"`
			} `json:"segments"`
			ChangeEvent struct {
				ChangeDateTime string `json:"changeDateTime"`
			} `json:"changeEvent"`
		}
		_ = json.Unmarshal([]byte(raw), &r)
		// A query of days reads rows of those days, one of times the
		// changes of those times; any other, entities.
		switch at := r.ChangeEvent.ChangeDateTime; {
		case changed != nil:
			if at < changed[1] || at >= changed[2] {
				continue
			}
		case days == nil && r.Segments.Date != "" || days != nil && (r.Segments.Date < days[1] || r.Segments.Date > days[2]):
			continue
		}
		rows = append(rows, raw)
	}
	if limit := googleAdsLimitRE.FindStringSubmatch(query); limit != nil {
		n, _ := strconv.Atoi(limit[1])
		rows = rows[:min(n, len(rows))]
	}
	var batches []string
	for len(rows) > 0 {
		n := min(2, len(rows))
		batches = append(batches, `{"results":[`+strings.Join(rows[:n], ",")+`],"fieldMask":"x"}`)
		rows = rows[n:]
	}
	return `[` + strings.Join(batches, ",") + `]`
}

// took are the searches since the last call.
func (f *googleAdsFake) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	asked := f.asked
	f.asked = nil
	return asked
}

// googleAdsAgency is a manager (1111111111) with two enabled clients, a
// cancelled one and a sub-manager; client 2222222222 has a campaign, an
// ad group, an ad, a keyword, a conversion action and their days.
func googleAdsAgency(t *testing.T) *googleAdsFake {
	client := func(id string, manager bool, status string) string {
		return fmt.Sprintf(`{"customerClient":{"id":%q,"manager":%t,"status":%q}}`, id, manager, status)
	}
	customer := func(id, name string, test bool) string {
		return fmt.Sprintf(`{"customer":{"id":%q,"descriptiveName":%q,"currencyCode":"GBP","timeZone":"Europe/London","testAccount":%t,"status":"ENABLED","autoTaggingEnabled":true}}`,
			id, name, test)
	}
	day := func(date string, clicks int) string {
		return fmt.Sprintf(`{"campaign":{"id":"9001"},"segments":{"date":%q,"device":"MOBILE"},"metrics":{"impressions":"100","clicks":"%d","costMicros":"1230000","conversions":1.5}}`,
			date, clicks)
	}
	return &googleAdsFake{t: t, accessible: []string{"1111111111"}, results: map[string]map[string][]string{
		"1111111111": {
			"customer_client": {client("1111111111", true, "ENABLED"), client("3333333333", false, "ENABLED"),
				client("2222222222", false, "ENABLED"), client("4444444444", false, "CANCELED"), client("5555555555", true, "ENABLED")},
			"customer": {`{"customer":{"id":"1111111111","descriptiveName":"Agency","manager":true,"status":"ENABLED"}}`},
		},
		"2222222222": {
			"customer": {customer("2222222222", "Acme Shoes", false)},
			"campaign": {`{"campaign":{"id":"9001","name":"Brand","status":"ENABLED","advertisingChannelType":"SEARCH","campaignBudget":"customers/2222222222/campaignBudgets/77"},"campaignBudget":{"amountMicros":"5000000"}}`,
				day("2023-11-16", 3), day("2026-11-20", 7), day("2026-12-14", 2)},
			"ad_group": {`{"campaign":{"id":"9001"},"adGroup":{"id":"501","name":"Shoes","status":"ENABLED","cpcBidMicros":"900000"}}`},
			"ad_group_ad": {`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"adGroupAd":{"status":"ENABLED","ad":{"id":"7","type":"RESPONSIVE_SEARCH_AD","finalUrls":["https://acme.example/shoes"],"responsiveSearchAd":{"headlines":[{"text":"Shoes"},{"text":"Boots","pinnedField":"HEADLINE_1"}]}}}}`,
				`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"adGroupAd":{"ad":{"id":"7"}},"segments":{"date":"2026-12-01"},"metrics":{"impressions":"60","clicks":"2","costMicros":"800000","conversions":1}}`,
				`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"adGroupAd":{"ad":{"id":"8"}},"segments":{"date":"2026-12-01"},"metrics":{"impressions":"40","clicks":"1","costMicros":"430000"}}`},
			"ad_group_criterion": {`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"adGroupCriterion":{"criterionId":"88","keyword":{"text":"red shoes","matchType":"PHRASE"},"qualityInfo":{"qualityScore":7}}}`},
			"keyword_view":       {`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"adGroupCriterion":{"criterionId":"88"},"segments":{"date":"2026-12-01"},"metrics":{"impressions":"100","clicks":"3","costMicros":"1230000","viewThroughConversions":"2"}}`},
			"conversion_action":  {`{"conversionAction":{"id":"321","name":"Purchase","primaryForGoal":true,"valueSettings":{"defaultValue":12.5},"includeInConversionsMetric":false,"attributionModelSettings":{"attributionModel":"GOOGLE_ADS_LAST_CLICK"},"viewThroughLookbackWindowDays":"7"}}`},
			"asset_group": {`{"campaign":{"id":"9002"},"assetGroup":{"id":"6001","name":"Shoes, all","status":"ENABLED","primaryStatus":"ELIGIBLE","adStrength":"GOOD","finalUrls":["https://acme.example/shoes"]}}`,
				`{"campaign":{"id":"9002"},"assetGroup":{"id":"6002","name":"Boots","status":"PAUSED"}}`},
			"shopping_performance_view": {
				`{"campaign":{"id":"9003"},"adGroup":{"resourceName":"customers/2222222222/adGroups/502"},"segments":{"date":"2026-12-01","productItemId":"sku-red-9"},"metrics":{"impressions":"80","clicks":"4","costMicros":"920000","conversions":1,"conversionsValue":59.9}}`,
				`{"campaign":{"id":"9003"},"adGroup":{"resourceName":"customers/2222222222/adGroups/502"},"segments":{"date":"2026-12-01","productItemId":"sku-red-10"},"metrics":{"impressions":"20"}}`,
				`{"campaign":{"id":"9004"},"segments":{"date":"2026-12-01","productItemId":"sku-red-9"},"metrics":{"impressions":"300","clicks":"9","costMicros":"2100000"}}`,
			},
			"label": {`{"label":{"id":"41","name":"brand","status":"ENABLED","textLabel":{"backgroundColor":"#3367d6","description":"Brand terms"}}}`,
				`{"label":{"id":"42","name":"sale","status":"ENABLED"}}`},
			"campaign_label":           {`{"campaign":{"id":"9001"},"campaignLabel":{"label":"customers/2222222222/labels/41"}}`},
			"ad_group_label":           {`{"adGroup":{"id":"501"},"adGroupLabel":{"label":"customers/2222222222/labels/42"}}`},
			"ad_group_ad_label":        {`{"adGroup":{"id":"501"},"adGroupAd":{"ad":{"id":"7"}},"adGroupAdLabel":{"label":"customers/2222222222/labels/42"}}`},
			"ad_group_criterion_label": {`{"adGroup":{"id":"501"},"adGroupCriterion":{"criterionId":"88"},"adGroupCriterionLabel":{"label":"customers/1111111111/labels/43"}}`},
			"asset": {`{"asset":{"id":"61","type":"SITELINK","name":"Sale","finalUrls":["https://acme.example/sale"]}}`,
				`{"asset":{"id":"62","type":"TEXT","textAsset":{"text":"Free returns"}}}`},
			"campaign_asset": {`{"campaign":{"id":"9001"},"campaignAsset":{"asset":"customers/2222222222/assets/61","fieldType":"SITELINK","status":"ENABLED"}}`,
				`{"campaign":{"id":"9001"},"campaignAsset":{"asset":"customers/2222222222/assets/62","fieldType":"HEADLINE","status":"ENABLED"}}`},
			"bidding_strategy":       {`{"biddingStrategy":{"id":"808","name":"Shoes tCPA","type":"TARGET_CPA","status":"ENABLED","campaignCount":"2","targetCpa":{"targetCpaMicros":"4000000"}}}`},
			"campaign_criterion":     {`{"campaign":{"id":"9001"},"campaignCriterion":{"criterionId":"555","type":"USER_LIST","displayName":"Past buyers","status":"ENABLED","bidModifier":1.2}}`},
			"campaign_audience_view": {`{"campaign":{"id":"9001"},"campaignAudienceView":{"resourceName":"customers/2222222222/campaignAudienceViews/9001~555"},"segments":{"date":"2026-12-01"},"metrics":{"impressions":"30","clicks":"1","costMicros":"400000"}}`},
			"geographic_view": {
				`{"campaign":{"id":"9001"},"geographicView":{"countryCriterionId":"2826","locationType":"LOCATION_OF_PRESENCE"},"segments":{"date":"2026-12-01","geoTargetRegion":"geoTargetConstants/20339"},"metrics":{"impressions":"70","clicks":"2","costMicros":"830000"}}`,
				`{"campaign":{"id":"9001"},"geographicView":{"countryCriterionId":"2826","locationType":"LOCATION_OF_PRESENCE"},"segments":{"date":"2026-12-01"},"metrics":{"impressions":"30","clicks":"1","costMicros":"400000"}}`,
			},
			"recommendation":  {`{"recommendation":{"resourceName":"customers/2222222222/recommendations/4091","type":"KEYWORD","campaign":"customers/2222222222/campaigns/9001","impact":{"baseMetrics":{"clicks":10,"costMicros":"1000000"},"potentialMetrics":{"clicks":14,"costMicros":"1500000"}}}}`},
			"campaign_budget": {`{"campaignBudget":{"id":"77","name":"Brand","amountMicros":"5000000","deliveryMethod":"STANDARD","period":"DAILY","status":"ENABLED","referenceCount":"1","hasRecommendedBudget":true,"recommendedBudgetAmountMicros":"9000000","recommendedBudgetEstimatedChangeWeeklyClicks":"-3","recommendedBudgetEstimatedChangeWeeklyInteractions":"14","recommendedBudgetEstimatedChangeWeeklyViews":"-22"}}`},
			"click_view":      {`{"campaign":{"id":"9001"},"adGroup":{"resourceName":"customers/2222222222/adGroups/501"},"clickView":{"gclid":"fake-gclid-1","adGroupAd":"customers/2222222222/adGroupAds/501~7","keyword":"customers/2222222222/adGroupCriteria/501~88"},"segments":{"date":"2026-12-01"},"metrics":{"clicks":"1"}}`},
			"change_event":    {`{"changeEvent":{"resourceName":"customers/2222222222/changeEvents/1764583200000000~0~0","changeDateTime":"2026-12-01 10:00:00.000000","changeResourceType":"CAMPAIGN_BUDGET","changeResourceName":"customers/2222222222/campaignBudgets/77","resourceChangeOperation":"UPDATE","clientType":"GOOGLE_ADS_WEB_CLIENT","campaign":"customers/2222222222/campaigns/9001","changedFields":"amountMicros, deliveryMethod","userEmail":"someone@acme.example","oldResource":{"campaignBudget":{"amountMicros":"4000000"}},"newResource":{"campaignBudget":{"amountMicros":"5000000"}}}}`},
			"search_term_view": {
				`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"searchTermView":{"searchTerm":"red shoes sale","status":"NONE"},"segments":{"date":"2026-12-01","searchTermMatchType":"PHRASE","keyword":{"adGroupCriterion":"customers/2222222222/adGroupCriteria/501~88","info":{"text":"red shoes"}}},"metrics":{"clicks":"2"}}`,
				`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"searchTermView":{"searchTerm":"shoes near me"},"segments":{"date":"2026-12-01","searchTermMatchType":"NEAR_EXACT"},"metrics":{"impressions":"3"}}`,
			},
		},
		"3333333333": {"customer": {customer("3333333333", "Acme Bags", false)}},
	}}
}

// googleAdsSourceOf is a prepared source of the kind with secret and settings.
func googleAdsSourceOf(t *testing.T, kind Kind, secret, settings string) Source {
	t.Helper()
	prepared, err := kind.Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Settings: prepared, Secret: secret, Captures: everyCapture}
}

func TestGoogleAdsPrepare(t *testing.T) {
	googleAdsPin(t)
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "google_ads")
	key, _ := googleTestKey()
	user := googleAdsUserSecret()
	for name, tc := range map[string]struct {
		secret, settings, want, err string
	}{
		"a service account with defaults": {key, `{}`, `{"history_start":"2024-12-14"}`, ""},
		"authorized-user JSON, ids cleaned, sorted and once each": {user,
			`{"login_customer_id":" 111-111-1111 ","customer_ids":["333-333-3333","2222222222","333 333 3333"],"history_start":"2022-06-01"}`,
			`{"login_customer_id":"1111111111","customer_ids":["2222222222","3333333333"],"history_start":"2022-06-01"}`, ""},
		"history today":                            {user, `{"history_start":"2026-12-14"}`, `{"history_start":"2026-12-14"}`, ""},
		"not JSON":                                 {"not json", `{}`, "", msgGoogleAdsCredential},
		"a key of another type":                    {`{"type":"external_account","audience":"x"}`, `{}`, "", msgGoogleAdsCredential},
		"no refresh token":                         {`{"type":"authorized_user","client_id":"1-x","client_secret":"s"}`, `{}`, "", msgGoogleAdsCredential},
		"a service account without a key":          {`{"type":"service_account","client_email":"a@b","private_key_id":"k"}`, `{}`, "", msgGoogleAdsCredential},
		"a short customer id":                      {user, `{"customer_ids":["123-456"]}`, "", `"123-456" is not one`},
		"a login that is no id":                    {user, `{"login_customer_id":"acme"}`, "", `"acme" is not one`},
		"an unknown setting":                       {user, `{"developer_token":"x"}`, "", "takes only its credential"},
		"a day that isn't one":                     {user, `{"history_start":"2022-13-01"}`, "", "YYYY-MM-DD"},
		"a day after today":                        {user, `{"history_start":"2026-12-15"}`, "", "between 2000-01-01 and today"},
		"a day before 2000":                        {user, `{"history_start":"1999-12-31"}`, "", "between 2000-01-01 and today"},
		"90 days of detailed reports, the default": {user, `{"history_start":"2026-01-01","recent_days":90}`, `{"history_start":"2026-01-01"}`, ""},
		"400 days of detailed reports":             {user, `{"history_start":"2026-01-01","recent_days":400}`, `{"history_start":"2026-01-01","recent_days":400}`, ""},
		"too few days of detailed reports":         {user, `{"recent_days":29}`, "", "keep between 30 and 1130 days"},
		"more days than Google serves":             {user, `{"recent_days":1131}`, "", "keep between 30 and 1130 days"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := kind.Prepare(Source{Secret: tc.secret, Settings: json.RawMessage(tc.settings)})
			var invalidErr *InvalidError
			switch {
			case tc.err == "" && (err != nil || string(got) != tc.want):
				t.Fatalf("Prepare = %s, %v; want %s", got, err, tc.want)
			case tc.err != "" && (!errors.As(err, &invalidErr) || !strings.Contains(err.Error(), tc.err)):
				t.Fatalf("Prepare error = %v; want %q", err, tc.err)
			}
		})
	}
	t.Run("at most 50 accounts", func(t *testing.T) {
		ids := make([]string, 51)
		for i := range ids {
			ids[i] = fmt.Sprintf(`"%010d"`, i+1)
		}
		_, err := kind.Prepare(Source{Secret: user, Settings: json.RawMessage(`{"customer_ids":[` + strings.Join(ids, ",") + `]}`)})
		if err == nil || !strings.Contains(err.Error(), "at most 50") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestGoogleAdsHint(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "google_ads")
	key, _ := googleTestKey()
	if got := kind.Hint(key); got != "foundry@acme.iam.gserviceaccount.com…1a2b" {
		t.Fatalf("service account hint = %q", got)
	}
	if got := kind.Hint(googleAdsUserSecret()); got != "OAuth client …8210" || strings.Contains(got, "fake") {
		t.Fatalf("user hint = %q", got)
	}
	if got := kind.Hint("nonsense"); got != "…" {
		t.Fatalf("hint of nonsense = %q", got)
	}
}

func TestGoogleAdsDiscover(t *testing.T) {
	googleAdsPin(t)
	t.Run("through a manager, takes and stores its enabled client accounts", func(t *testing.T) {
		f := googleAdsAgency(t)
		kind := f.serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), `{"login_customer_id":"111-111-1111","history_start":"2025-01-01"}`)
		d, err := kind.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		if string(d.Settings) != `{"login_customer_id":"1111111111","customer_ids":["2222222222","3333333333"],"history_start":"2025-01-01"}` {
			t.Fatalf("settings = %s", d.Settings)
		}
		want := []string{"customers", "campaigns", "ad_groups", "asset_groups", "ads", "keywords", "conversion_actions",
			"labels", "campaign_labels", "ad_group_labels", "ad_labels", "keyword_labels", "assets", "campaign_assets",
			"bidding_strategies", "campaign_audiences", "recommendations", "campaign_budgets", "campaign_daily",
			"campaign_device_daily", "geographic_daily", "campaign_audience_daily", "ad_group_daily", "ad_daily", "keyword_daily",
			"search_terms_daily", "pmax_search_terms_daily", "shopping_product_daily", "conversions_daily", "clicks", "change_events"}
		if !slices.Equal(tableNames(d), want) || len(d.Unavailable) != 0 || len(d.Warnings) != 0 {
			t.Fatalf("tables = %v, unavailable = %v, warnings = %v", tableNames(d), d.Unavailable, d.Warnings)
		}
		terms := findTable(t, d, "search_terms_daily")
		if !slices.Equal(terms.PrimaryKey, []string{"ad_group_id", "keyword_criterion_id", "search_term", "match_type", "date"}) || !terms.Dense ||
			terms.Columns[0].Name != "customer_id" || terms.Columns[1].Name != "date" || terms.Columns[2].Name != "month" {
			t.Fatalf("search terms = %+v", terms)
		}
		if fks := findTable(t, d, "conversions_daily").ForeignKeys; len(fks) != 3 || fks[2].ReferencedTable != "conversion_actions" {
			t.Fatalf("conversions_daily foreign keys = %v", fks)
		}
		if p := findTable(t, d, "campaigns").Preview; len(p) != 1 ||
			string(p[0]) != `{"aca_migration_date_time":null,"ad_serving_optimization_status":null,"ai_max_setting_bundling_required":null,"ai_max_setting_enable_ai_max":null,"audience_setting_use_audience_grouped":null,"bidding_strategy_id":"","bidding_strategy_system_status":null,"bidding_strategy_type":null,"brand_guidelines_accent_color":null,"brand_guidelines_enabled":null,"brand_guidelines_main_color":null,"brand_guidelines_predefined_font_family":null,"broad_match_migration_date_time":null,"budget_amount_micros":5000000,"budget_id":"77","campaign_id":"9001","channel_sub_type":null,"channel_type":"SEARCH","customer_id":"2222222222","demand_gen_campaign_settings_upgraded_targeting":null,"dynamic_search_ads_setting_domain_name":null,"dynamic_search_ads_setting_language_code":null,"dynamic_search_ads_setting_use_supplied_urls_only":null,"end_date_time":null,"experiment_type":null,"final_url_suffix":null,"fixed_cpm_goal":null,"fixed_cpm_target_frequency_info_target_count":null,"fixed_cpm_target_frequency_info_time_unit":null,"geo_target_type_setting_negative_geo_target_type":null,"geo_target_type_setting_positive_geo_target_type":null,"keyword_match_type":null,"listing_type":null,"manual_cpc_enhanced_cpc_enabled":null,"maximize_conversion_value_target_roas":null,"maximize_conversions_target_cpa_micros":null,"name":"Brand","network_settings_target_google_tv_network":null,"network_settings_target_youtube":null,"optimization_score":null,"payment_mode":null,"percent_cpc_cpc_bid_ceiling_micros":null,"percent_cpc_enhanced_cpc_enabled":null,"performance_max_upgrade_performance_max_campaign":null,"performance_max_upgrade_pre_upgrade_campaign":null,"performance_max_upgrade_status":null,"pmax_campaign_settings_brand_targeting_overrides_ignore_exclusions_for_shopping_ads":null,"pmax_campaign_settings_local_services_enabled":null,"pmax_campaign_settings_local_services_pmax_campaign_settings_country_code":null,"pmax_campaign_settings_local_services_pmax_campaign_settings_founding_year":null,"pmax_campaign_settings_local_services_pmax_campaign_settings_listing_id":null,"pmax_campaign_settings_local_services_pmax_campaign_settings_navigational_query_leads_enabled":null,"primary_status":null,"primary_status_reasons":[],"real_time_bidding_setting_opt_in":null,"serving_status":null,"shopping_setting_campaign_priority":null,"shopping_setting_disable_product_feed":null,"shopping_setting_enable_local":null,"shopping_setting_feed_label":null,"shopping_setting_ignore_brand_exclusion_in_shopping_ads":null,"shopping_setting_merchant_id":null,"shopping_setting_use_vehicle_inventory":null,"start_date_time":null,"status":"ENABLED","target_content_network":null,"target_cpa_micros":null,"target_cpc_target_cpc_micros":null,"target_cpm_target_frequency_goal_target_count":null,"target_cpm_target_frequency_goal_time_unit":null,"target_google_search":null,"target_impression_share_cpc_bid_ceiling_micros":null,"target_impression_share_location":null,"target_impression_share_location_fraction_micros":null,"target_partner_search_network":null,"target_roas":null,"target_search_network":null,"target_spend_cpc_bid_ceiling_micros":null,"target_spend_target_spend_micros":null,"tracking_setting_tracking_url":null,"tracking_url_template":null,"video_campaign_settings_booking_details_cancellation_date_time":null,"video_campaign_settings_booking_details_hold_expiration_date_time":null,"video_campaign_settings_booking_details_status":null,"video_campaign_settings_reservation_ad_category_self_disclosure_alcohol":null,"video_campaign_settings_reservation_ad_category_self_disclosure_gambling":null,"video_campaign_settings_reservation_ad_category_self_disclosure_politics":null,"video_campaign_settings_video_ad_format_control_format_restriction":null,"video_campaign_settings_video_ad_format_control_non_skippable_in_stream_restrictions_max_duration":null,"video_campaign_settings_video_ad_format_control_non_skippable_in_stream_restrictions_min_duration":null,"video_campaign_settings_video_ad_inventory_control_allow_in_feed":null,"video_campaign_settings_video_ad_inventory_control_allow_in_stream":null,"video_campaign_settings_video_ad_inventory_control_allow_non_skippable_in_stream":null,"video_campaign_settings_video_ad_inventory_control_allow_shorts":null,"video_campaign_settings_video_ad_sequence_minimum_duration":null,"view_through_conversion_optimization_enabled":null}` {
			t.Fatalf("campaign preview = %s", p)
		}
		if p := findTable(t, d, "customers").Preview; len(p) != 1 || !strings.Contains(string(p[0]), `"manager_id":"1111111111"`) {
			t.Fatalf("customer preview = %s", p)
		}
		// A daily preview reads the last 30 days: 2026-11-20 and 2026-12-14, not 2023.
		for _, table := range d.Tables {
			if table.Problem != "" {
				t.Fatalf("%s: %s", table.Name, table.Problem)
			}
		}
		if p := findTable(t, d, "change_events").Preview; len(p) != 1 || !strings.Contains(string(p[0]), `"event_id":"1764583200000000~0~0"`) {
			t.Fatalf("change events preview = %s", p)
		}
		if p := findTable(t, d, "campaign_daily").Preview; len(p) != 2 {
			t.Fatalf("campaign_daily preview = %s", p)
		}
		asked := f.took()
		for _, a := range asked {
			if !strings.Contains(a, " 1111111111: ") {
				t.Fatalf("a search without the login customer: %s", a)
			}
		}
		if !slices.Equal(f.listLogins, []string{""}) {
			t.Fatalf("listAccessibleCustomers logins = %v", f.listLogins)
		}
	})

	t.Run("a sync's discovery checks the stored accounts only", func(t *testing.T) {
		f := googleAdsAgency(t)
		kind := f.serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), `{"login_customer_id":"1111111111","customer_ids":["2222222222"]}`)
		src.ForSync = true
		d, err := kind.Discover(context.Background(), src)
		if err != nil || d.Settings != nil || len(d.Tables) != len(googleAdsTables) || d.Tables[0].Preview != nil {
			t.Fatalf("discovery = %+v, %v", d, err)
		}
		if asked := f.took(); len(asked) != 1 || !strings.Contains(asked[0], "FROM customer_client") {
			t.Fatalf("asked = %v", asked)
		}
	})

	t.Run("without a login customer, takes the accounts the credential is a user of that are no managers", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.accessible = []string{"1111111111", "2222222222", "4444444444"}
		f.hook = func(customer, query string) (int, string, bool) {
			if customer == "4444444444" {
				return http.StatusForbidden, googleAdsFailureBody(403, "PERMISSION_DENIED", "authorizationError", "CUSTOMER_NOT_ENABLED", ""), true
			}
			return 0, "", false
		}
		kind := f.serve()
		key, _ := googleTestKey()
		d, err := kind.Discover(context.Background(), googleAdsSourceOf(t, kind, key, `{"history_start":"2025-01-01"}`))
		if err != nil {
			t.Fatal(err)
		}
		if string(d.Settings) != `{"customer_ids":["2222222222"],"history_start":"2025-01-01"}` {
			t.Fatalf("settings = %s", d.Settings)
		}
		for _, a := range f.took() {
			if !strings.Contains(a, " : ") {
				t.Fatalf("a search through a login customer: %s", a)
			}
		}
	})

	t.Run("a credential the API reaches nothing with, or only managers, is refused", func(t *testing.T) {
		for name, tc := range map[string]struct {
			accessible []string
			settings   string
			want       string
		}{
			"no account":                 {nil, `{}`, msgGoogleAdsNoAccounts},
			"only a manager":             {[]string{"1111111111"}, `{}`, "manager accounts only; set the manager account as the login customer ID"},
			"a login it is no user of":   {[]string{"2222222222"}, `{"login_customer_id":"1111111111"}`, "111-111-1111 is not an account this credential is a user of"},
			"an account it can't reach":  {[]string{"1111111111"}, `{"login_customer_id":"1111111111","customer_ids":["6666666666"]}`, "can't reach Google Ads account 666-666-6666 through manager account 111-111-1111"},
			"a cancelled account":        {[]string{"1111111111"}, `{"login_customer_id":"1111111111","customer_ids":["4444444444"]}`, "444-444-4444 is cancelled"},
			"a manager chosen":           {[]string{"1111111111"}, `{"login_customer_id":"1111111111","customer_ids":["5555555555"]}`, "555-555-5555 is a manager account"},
			"an account under a manager": {[]string{"1111111111"}, `{"customer_ids":["2222222222"]}`, "set the manager account (login customer ID) it reaches 222-222-2222 through"},
		} {
			t.Run(name, func(t *testing.T) {
				f := googleAdsAgency(t)
				f.accessible = tc.accessible
				kind := f.serve()
				_, err := kind.Discover(context.Background(), googleAdsSourceOf(t, kind, googleAdsUserSecret(), tc.settings))
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v; want %q", err, tc.want)
				}
			})
		}
	})

	t.Run("an account lost since the connection was made fails the sync by its id", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.accessible = []string{"3333333333"}
		kind := f.serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), `{"customer_ids":["2222222222","3333333333"]}`)
		src.ForSync = true
		if _, err := kind.Discover(context.Background(), src); err == nil || !strings.Contains(err.Error(), "222-222-2222") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("more than 50 accounts to choose from", func(t *testing.T) {
		f := googleAdsAgency(t)
		rows := []string{}
		for i := range 51 {
			rows = append(rows, fmt.Sprintf(`{"customerClient":{"id":"%010d","manager":false,"status":"ENABLED"}}`, 7000000000+i))
		}
		f.results["1111111111"]["customer_client"] = rows
		kind := f.serve()
		_, err := kind.Discover(context.Background(), googleAdsSourceOf(t, kind, googleAdsUserSecret(), `{"login_customer_id":"1111111111"}`))
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(err.Error(), "reaches 51 Google Ads accounts; choose up to 50") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("warns of days Google no longer serves and of test accounts", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.results["2222222222"]["customer"] = []string{`{"customer":{"id":"2222222222","testAccount":true}}`}
		kind := f.serve()
		d, err := kind.Discover(context.Background(), googleAdsSourceOf(t, kind, googleAdsUserSecret(),
			`{"login_customer_id":"1111111111","customer_ids":["2222222222"],"history_start":"2022-06-01"}`))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"Google Ads keeps daily data for 37 months: days before 2023-11-16 can't be read, and are kept only from earlier syncs",
			"Google Ads test accounts serve no ads, so their reports have no metrics"}
		if !slices.Equal(d.Warnings, want) {
			t.Fatalf("warnings = %q", d.Warnings)
		}
	})

	t.Run("a table whose query Google refuses has a problem", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.hook = func(customer, query string) (int, string, bool) {
			if strings.Contains(query, "FROM campaign_search_term_view") {
				return http.StatusBadRequest, googleAdsFailureBody(400, "INVALID_ARGUMENT", "queryError", "PROHIBITED_FIELD_COMBINATION_IN_SELECT_CLAUSE",
					"The following pairs of fields may not be selected together"), true
			}
			return 0, "", false
		}
		kind := f.serve()
		d, err := kind.Discover(context.Background(), googleAdsSourceOf(t, kind, googleAdsUserSecret(),
			`{"login_customer_id":"1111111111","customer_ids":["2222222222"]}`))
		if err != nil {
			t.Fatal(err)
		}
		if p := findTable(t, d, "pmax_search_terms_daily").Problem; p != "Google Ads refused the table's query: The following pairs of fields may not be selected together" {
			t.Fatalf("problem = %q", p)
		}
	})
}

// googleAdsFailureBody is Google Ads' REST error with one GoogleAdsError.
func googleAdsFailureBody(code int, status, family, value, message string) string {
	return fmt.Sprintf(`{"error":{"code":%d,"message":"Request contains an invalid argument.","status":%q,"details":[{"@type":"type.googleapis.com/google.ads.googleads.v26.errors.GoogleAdsFailure","errors":[{"errorCode":{%q:%q},"message":%q}],"requestId":"r1"}]}}`,
		code, status, family, value, message)
}

func TestGoogleAdsConfigurationProjectionKeepsResourceGrain(t *testing.T) {
	for _, tc := range []struct {
		table, resource string
		keys, added     []string
	}{
		{"conversion_actions", "conversion_action", []string{"conversion_action_id"},
			[]string{"include_in_conversions_metric", "attribution_model_settings.attribution_model", "view_through_lookback_window_days"}},
		{"campaign_budgets", "campaign_budget", []string{"budget_id", "date"},
			[]string{"has_recommended_budget", "recommended_budget_amount_micros", "recommended_budget_estimated_change_weekly_clicks", "recommended_budget_estimated_change_weekly_cost_micros", "recommended_budget_estimated_change_weekly_interactions", "recommended_budget_estimated_change_weekly_views"}},
	} {
		table, ok := googleAdsTableOf(tc.table)
		if !ok || !slices.Equal(table.key, tc.keys) {
			t.Fatalf("%s: missing table or changed keys: %v", tc.table, table.key)
		}
		query := table.query(time.Time{}, time.Time{}, 0)
		selects, source, _ := strings.Cut(strings.TrimPrefix(query, "SELECT "), " FROM ")
		if source != tc.resource || strings.Contains(selects, "segments.") {
			t.Fatalf("%s: unexpected resource or segmentation: %s", tc.table, query)
		}
		for _, field := range tc.added {
			if !slices.Contains(strings.Split(selects, ", "), tc.resource+"."+field) {
				t.Errorf("%s: missing SELECT field %s", tc.table, field)
			}
		}
	}
}

func TestGoogleAdsOnlyQueryErrorsFailOneTable(t *testing.T) {
	query := googleAdsFailureBody(400, "INVALID_ARGUMENT", "queryError", "UNRECOGNIZED_FIELD", "x")
	for name, tc := range map[string]struct {
		status int
		body   string
		alone  bool
	}{
		"a refused field":          {400, query, true},
		"a refused field streamed": {400, "[" + query + "]", true},
		"a refused date":           {400, googleAdsFailureBody(400, "INVALID_ARGUMENT", "dateRangeError", "INVALID_DATE", "x"), false},
		"an account":               {400, googleAdsFailureBody(400, "INVALID_ARGUMENT", "authenticationError", "CUSTOMER_NOT_FOUND", "x"), false},
		"a credential":             {401, googleAdsFailureBody(401, "UNAUTHENTICATED", "authenticationError", "OAUTH_TOKEN_REVOKED", "x"), false},
		"a quota":                  {429, googleAdsFailureBody(429, "RESOURCE_EXHAUSTED", "quotaError", "RESOURCE_EXHAUSTED", "x"), false},
		"a query and an account": {400, strings.Replace(query, `"errors":[`,
			`"errors":[{"errorCode":{"authenticationError":"CUSTOMER_NOT_FOUND"}},`, 1), false},
	} {
		err := (&googleAdsClient{}).googleAdsRefusal(googleAdsFailureOf(tc.status, []byte(tc.body)), "2222222222")
		var limit *TableLimitError
		if got := errors.As(googleAdsQueryRefused("campaigns", err), &limit); got != tc.alone {
			t.Errorf("%s: alone = %v", name, got)
		}
	}
	if err := googleAdsQueryRefused("campaigns", context.Canceled); err != context.Canceled {
		t.Errorf("canceled = %v", err)
	}
}

func TestGoogleAdsSync(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	settings := `{"login_customer_id":"1111111111","customer_ids":["2222222222","3333333333"],"history_start":"2023-06-10"}`
	sync := func(t *testing.T, f *googleAdsFake, table string) (*rowSink, error) {
		t.Helper()
		kind := f.serve()
		key, _ := googleTestKey()
		src := googleAdsSourceOf(t, kind, key, settings)
		tbl, _ := googleAdsTableOf(table)
		sink := &rowSink{}
		_, err := kind.Sync(context.Background(), src, tbl.schema(), sink)
		return sink, err
	}
	rowsOf := func(sink *rowSink) []string {
		var out []string
		for _, r := range sink.rows {
			raw, _ := json.Marshal(r)
			out = append(out, string(raw))
		}
		return out
	}

	t.Run("entity tables read every account, every column in every row", func(t *testing.T) {
		sink, err := sync(t, googleAdsAgency(t), "ads")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{`{"ad_group_id":"501","ad_id":"7","ad_strength":null,"approval_status":null,"campaign_id":"9001","customer_id":"2222222222","descriptions":[],"end_date_time":null,"final_urls":["https://acme.example/shoes"],"headlines":["Shoes","Boots"],"name":null,"primary_status":null,"primary_status_reasons":[],"start_date_time":null,"status":"ENABLED","type":"RESPONSIVE_SEARCH_AD"}`}
		if got := rowsOf(sink); !slices.Equal(got, want) {
			t.Fatalf("ads = %v", got)
		}
		sink, err = sync(t, googleAdsAgency(t), "keywords")
		if err != nil || !slices.Equal(rowsOf(sink), []string{`{"ad_group_id":"501","approval_status":null,"bid_modifier":null,"campaign_id":"9001","cpc_bid_micros":null,"cpm_bid_micros":null,"cpv_bid_micros":null,"criterion_id":"88","customer_id":"2222222222","disapproval_reasons":[],"display_name":null,"effective_cpc_bid_micros":null,"effective_cpc_bid_source":null,"effective_cpm_bid_micros":null,"effective_cpm_bid_source":null,"effective_cpv_bid_micros":null,"effective_cpv_bid_source":null,"effective_percent_cpc_bid_micros":null,"effective_percent_cpc_bid_source":null,"final_url_suffix":null,"final_urls":[],"match_type":"PHRASE","negative":false,"percent_cpc_bid_micros":null,"position_estimates_estimated_add_clicks_at_first_position_cpc":null,"position_estimates_estimated_add_cost_at_first_position_cpc":null,"position_estimates_first_page_cpc_micros":null,"position_estimates_first_position_cpc_micros":null,"position_estimates_top_of_page_cpc_micros":null,"primary_status":null,"primary_status_reasons":[],"quality_score":7,"status":null,"system_serving_status":null,"text":"red shoes","tracking_url_template":null}`}) {
			t.Fatalf("keywords = %v, %v", rowsOf(sink), err)
		}
		sink, err = sync(t, googleAdsAgency(t), "conversion_actions")
		if err != nil || !slices.Equal(rowsOf(sink), []string{`{"attribution_model":"GOOGLE_ADS_LAST_CLICK","category":null,"click_through_lookback_window_days":null,"conversion_action_id":"321","counting_type":null,"customer_id":"2222222222","default_value":12.5,"google_analytics_4_settings_event_name":null,"google_analytics_4_settings_property_id":null,"google_analytics_4_settings_property_name":null,"include_in_conversions_metric":false,"name":"Purchase","origin":null,"phone_call_duration_seconds":null,"primary_for_goal":true,"status":null,"type":null,"view_through_lookback_window_days":7}`}) {
			t.Fatalf("conversion actions = %v, %v", rowsOf(sink), err)
		}
	})

	t.Run("customers are the accounts and the manager they are read through", func(t *testing.T) {
		sink, err := sync(t, googleAdsAgency(t), "customers")
		if err != nil {
			t.Fatal(err)
		}
		got := rowsOf(sink)
		if len(got) != 3 || !strings.Contains(got[0], `"customer_id":"1111111111"`) || !strings.Contains(got[0], `"manager":true`) ||
			!strings.Contains(got[0], `"manager_id":null`) || !strings.Contains(got[1], `"manager_id":"1111111111"`) ||
			!strings.Contains(got[1], `"name":"Acme Shoes"`) {
			t.Fatalf("customers = %v", got)
		}
	})

	t.Run("ad and keyword days by their ad group, from the views that report them", func(t *testing.T) {
		f := googleAdsAgency(t)
		sink, err := sync(t, f, "ad_daily")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			`{"ad_group_id":"501","ad_id":"7","all_conversions":0,"all_conversions_value":0,"campaign_id":"9001","clicks":2,"conversions":1,"conversions_value":0,"cost_micros":800000,"customer_id":"2222222222","date":"2026-12-01","impressions":60,"interactions":0,"month":"2026-12","view_through_conversions":0}`,
			`{"ad_group_id":"501","ad_id":"8","all_conversions":0,"all_conversions_value":0,"campaign_id":"9001","clicks":1,"conversions":0,"conversions_value":0,"cost_micros":430000,"customer_id":"2222222222","date":"2026-12-01","impressions":40,"interactions":0,"month":"2026-12","view_through_conversions":0}`,
		}
		if got := googleAdsWithoutExtras(rowsOf(sink)); !slices.Equal(got, want) {
			t.Fatalf("ad days = %v", got)
		}
		sink, err = sync(t, f, "keyword_daily")
		if err != nil || !slices.Equal(googleAdsWithoutExtras(rowsOf(sink)), []string{`{"ad_group_id":"501","all_conversions":0,"all_conversions_value":0,"campaign_id":"9001","clicks":3,"conversions":0,"conversions_value":0,"cost_micros":1230000,"criterion_id":"88","customer_id":"2222222222","date":"2026-12-01","impressions":100,"interactions":0,"month":"2026-12","view_through_conversions":2}`}) {
			t.Fatalf("keyword days = %v, %v", rowsOf(sink), err)
		}
		var queries []string
		for _, a := range f.took() {
			if strings.Contains(a, "2026-10-01") && strings.HasPrefix(a, "2222222222") {
				queries = append(queries, a[strings.Index(a, ": ")+2:])
			}
		}
		want = []string{
			"SELECT segments.date, ad_group.id, ad_group_ad.ad.id, campaign.id, metrics.impressions, metrics.clicks, metrics.interactions, " +
				"metrics.cost_micros, metrics.conversions, metrics.conversions_value, metrics.all_conversions, metrics.all_conversions_value, " +
				"metrics.view_through_conversions" + googleAdsExtraSelect(googleAdsOnAd) + " FROM ad_group_ad WHERE segments.date BETWEEN '2026-10-01' AND '2026-12-15'",
			"SELECT segments.date, ad_group.id, ad_group_criterion.criterion_id, campaign.id, metrics.impressions, metrics.clicks, " +
				"metrics.interactions, metrics.cost_micros, metrics.conversions, metrics.conversions_value, metrics.all_conversions, " +
				"metrics.all_conversions_value, metrics.view_through_conversions" + googleAdsExtraSelect(googleAdsOnKeyword) + " FROM keyword_view WHERE segments.date BETWEEN '2026-10-01' AND '2026-12-15'",
		}
		if !slices.Equal(queries, want) {
			t.Fatalf("queries = %q", queries)
		}
		for table, to := range map[string]string{"ad_daily": "ads", "keyword_daily": "keywords"} {
			d, _ := googleAdsTableOf(table)
			key, _ := googleAdsTableOf(to)
			fks := d.schema().ForeignKeys
			if len(fks) != 3 || fks[1].Constraint != to || fks[2].Constraint != to || fks[1].Column != key.key[0] || fks[2].Column != key.key[1] ||
				fks[2].ReferencedTable != to || fks[2].ReferencedColumn != key.key[1] {
				t.Fatalf("%s foreign keys = %+v", table, fks)
			}
		}
	})

	t.Run("Performance Max asset groups under their campaign, a status read again in place", func(t *testing.T) {
		f := googleAdsAgency(t)
		sink, err := sync(t, f, "asset_groups")
		want := []string{
			`{"ad_strength":"GOOD","asset_group_id":"6001","campaign_id":"9002","customer_id":"2222222222","final_url_suffix":null,"final_urls":["https://acme.example/shoes"],"name":"Shoes, all","path1":null,"path2":null,"primary_status":"ELIGIBLE","status":"ENABLED","tracking_url_template":null}`,
			`{"ad_strength":null,"asset_group_id":"6002","campaign_id":"9002","customer_id":"2222222222","final_url_suffix":null,"final_urls":[],"name":"Boots","path1":null,"path2":null,"primary_status":null,"status":"PAUSED","tracking_url_template":null}`,
		}
		if err != nil || !slices.Equal(rowsOf(sink), want) {
			t.Fatalf("asset groups = %v, %v", rowsOf(sink), err)
		}
		f.results["2222222222"]["asset_group"][1] = `{"campaign":{"id":"9002"},"assetGroup":{"id":"6002","name":"Boots","status":"ENABLED"}}`
		if sink, err = sync(t, f, "asset_groups"); err != nil || len(sink.rows) != 2 || !strings.Contains(rowsOf(sink)[1], `"asset_group_id":"6002"`) ||
			!strings.Contains(rowsOf(sink)[1], `"status":"ENABLED"`) {
			t.Fatalf("asset groups read again = %v, %v", rowsOf(sink), err)
		}
		if q := f.took()[0]; !strings.HasSuffix(q, ": SELECT asset_group.id, campaign.id, asset_group.name, asset_group.status, "+
			"asset_group.primary_status, asset_group.ad_strength, asset_group.final_urls, "+
			"asset_group.final_url_suffix, asset_group.path1, asset_group.path2, asset_group.tracking_url_template FROM asset_group") {
			t.Fatalf("query = %s", q)
		}
	})

	t.Run("labels and what each tags, a renamed label under its id", func(t *testing.T) {
		f := googleAdsAgency(t)
		sink, err := sync(t, f, "labels")
		want := []string{
			`{"background_color":"#3367d6","customer_id":"2222222222","description":"Brand terms","label_id":"41","name":"brand","status":"ENABLED"}`,
			`{"background_color":null,"customer_id":"2222222222","description":null,"label_id":"42","name":"sale","status":"ENABLED"}`,
		}
		if err != nil || !slices.Equal(rowsOf(sink), want) {
			t.Fatalf("labels = %v, %v", rowsOf(sink), err)
		}
		f.results["2222222222"]["label"][1] = `{"label":{"id":"42","name":"summer sale","status":"ENABLED"}}`
		if sink, err = sync(t, f, "labels"); err != nil || !strings.Contains(rowsOf(sink)[1], `"label_id":"42","name":"summer sale"`) {
			t.Fatalf("renamed labels = %v, %v", rowsOf(sink), err)
		}
		for table, row := range map[string]string{
			"campaign_labels": `{"campaign_id":"9001","customer_id":"2222222222","label_id":"41"}`,
			"ad_group_labels": `{"ad_group_id":"501","customer_id":"2222222222","label_id":"42"}`,
			"ad_labels":       `{"ad_group_id":"501","ad_id":"7","customer_id":"2222222222","label_id":"42"}`,
			// A manager's label, named by the manager's resource.
			"keyword_labels": `{"ad_group_id":"501","criterion_id":"88","customer_id":"2222222222","label_id":"43"}`,
		} {
			if sink, err := sync(t, f, table); err != nil || !slices.Equal(rowsOf(sink), []string{row}) {
				t.Fatalf("%s = %v, %v", table, rowsOf(sink), err)
			}
		}
		var queries []string
		for _, a := range f.took() {
			if strings.HasPrefix(a, "2222222222") {
				queries = append(queries, a[strings.Index(a, ": ")+2:])
			}
		}
		if q := "SELECT ad_group.id, ad_group_criterion.criterion_id, ad_group_criterion_label.label FROM ad_group_criterion_label " +
			"WHERE ad_group_criterion.type = 'KEYWORD'"; !slices.Contains(queries, q) {
			t.Fatalf("queries = %q", queries)
		}
	})

	t.Run("Shopping product days by campaign, ad group and item, a Performance Max campaign's with no ad group", func(t *testing.T) {
		f := googleAdsAgency(t)
		sink, err := sync(t, f, "shopping_product_daily")
		want := []string{
			`{"ad_group_id":"502","campaign_id":"9003","clicks":4,"conversions":1,"conversions_value":59.9,"cost_micros":920000,"customer_id":"2222222222","date":"2026-12-01","impressions":80,"month":"2026-12","product_item_id":"sku-red-9"}`,
			`{"ad_group_id":"502","campaign_id":"9003","clicks":0,"conversions":0,"conversions_value":0,"cost_micros":0,"customer_id":"2222222222","date":"2026-12-01","impressions":20,"month":"2026-12","product_item_id":"sku-red-10"}`,
			`{"ad_group_id":"","campaign_id":"9004","clicks":9,"conversions":0,"conversions_value":0,"cost_micros":2100000,"customer_id":"2222222222","date":"2026-12-01","impressions":300,"month":"2026-12","product_item_id":"sku-red-9"}`,
		}
		if err != nil || !slices.Equal(rowsOf(sink), want) {
			t.Fatalf("product days = %v, %v", rowsOf(sink), err)
		}
		q := "SELECT segments.date, campaign.id, ad_group.resource_name, segments.product_item_id, metrics.impressions, metrics.clicks, " +
			"metrics.cost_micros, metrics.conversions, metrics.conversions_value FROM shopping_performance_view " +
			"WHERE segments.date BETWEEN '2026-10-01' AND '2026-12-15'"
		if !slices.Contains(f.took(), "2222222222 1111111111: "+q) {
			t.Fatal("no query of the last quarter's product days")
		}
	})

	// A row Google attributes to no product keys apart from every product's,
	// so the products and it add up to what Google served, and a product
	// named like no other keeps its own row.
	t.Run("a Shopping row of no product is kept under its own key, and the day's totals add up", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.results["2222222222"]["shopping_performance_view"] = []string{
			`{"campaign":{"id":"9003"},"adGroup":{"resourceName":"customers/2222222222/adGroups/502"},"segments":{"date":"2026-12-01","productItemId":"sku-red-9"},"metrics":{"impressions":"80","clicks":"4","costMicros":"920000","conversions":1,"conversionsValue":59.9}}`,
			`{"campaign":{"id":"9003"},"adGroup":{"resourceName":"customers/2222222222/adGroups/502"},"segments":{"date":"2026-12-01"},"metrics":{"impressions":"15","clicks":"1","costMicros":"250000"}}`,
			`{"campaign":{"id":"9004"},"segments":{"date":"2026-12-01"},"metrics":{"impressions":"300","clicks":"9","costMicros":"2100000"}}`,
			`{"campaign":{"id":"9004"},"segments":{"date":"2026-12-01","productItemId":"sku-red-9"},"metrics":{"impressions":"5","clicks":"2","costMicros":"40000"}}`,
		}
		sink, err := sync(t, f, "shopping_product_daily")
		if err != nil {
			t.Fatal(err)
		}
		keys := map[string]bool{}
		var clicks, cost float64
		for _, r := range sink.rows {
			key := fmt.Sprint(r["campaign_id"], "/", r["ad_group_id"], "/", r["product_item_id"], "/", r["date"])
			if keys[key] {
				t.Fatalf("two rows keyed %s", key)
			}
			keys[key] = true
			clicks, cost = clicks+r["clicks"].(float64), cost+r["cost_micros"].(float64)
		}
		want := map[string]bool{"9003/502/sku-red-9/2026-12-01": true, "9003/502//2026-12-01": true, "9004///2026-12-01": true, "9004//sku-red-9/2026-12-01": true}
		if !maps.Equal(keys, want) || clicks != 16 || cost != 3310000 {
			t.Fatalf("keys = %v, clicks = %v, cost = %v", keys, clicks, cost)
		}
	})

	t.Run("a row Helix can't read fails its table alone, naming it and the account", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.results["2222222222"]["shopping_performance_view"] = []string{`{"segments":{"date":"2026-12-01","productItemId":"sku-red-9"},"metrics":{"clicks":"1"}}`}
		_, err := sync(t, f, "shopping_product_daily")
		var limit *TableLimitError
		if !errors.As(err, &limit) || limit.Message != "table shopping_product_daily keeps what it held: Google Ads returned a row of account "+
			"222-222-2222 that Helix can't read (a row has no campaign.id); it is read again at the next full read" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("search terms by the keyword that matched, none for a dynamic ad's", func(t *testing.T) {
		sink, err := sync(t, googleAdsAgency(t), "search_terms_daily")
		if err != nil {
			t.Fatal(err)
		}
		got := rowsOf(sink)
		if len(got) != 2 || !strings.Contains(got[0], `"keyword_criterion_id":"88"`) || !strings.Contains(got[0], `"keyword_text":"red shoes"`) ||
			!strings.Contains(got[0], `"month":"2026-12"`) || !strings.Contains(got[0], `"impressions":0`) ||
			!strings.Contains(got[1], `"keyword_criterion_id":""`) || !strings.Contains(got[1], `"keyword_text":null`) {
			t.Fatalf("search terms = %v", got)
		}
	})

	t.Run("a campaign's days by device add up to its day", func(t *testing.T) {
		f := googleAdsAgency(t)
		device := func(name string, clicks, cost int) string {
			return fmt.Sprintf(`{"campaign":{"id":"9001"},"segments":{"date":"2026-12-01","device":%q},"metrics":{"impressions":"50","clicks":"%d","costMicros":"%d"}}`,
				name, clicks, cost)
		}
		f.results["2222222222"]["campaign"] = append(f.results["2222222222"]["campaign"],
			device("MOBILE", 3, 700001), device("DESKTOP", 2, 529999))
		sink, err := sync(t, f, "campaign_device_daily")
		if err != nil {
			t.Fatal(err)
		}
		var clicks, cost float64
		devices := map[string]bool{}
		for _, r := range sink.rows {
			if r["date"] == "2026-12-01" {
				clicks, cost = clicks+r["clicks"].(float64), cost+r["cost_micros"].(float64)
				devices[r["device"].(string)] = true
			}
		}
		// The campaign's day is 5 clicks and 1,230,000 micros.
		if clicks != 5 || cost != 1230000 || len(devices) != 2 {
			t.Fatalf("devices %v: %v clicks, %v micros", devices, clicks, cost)
		}
		for _, a := range f.took() {
			if strings.Contains(a, "FROM campaign ") && !strings.Contains(a, "segments.device") {
				t.Fatalf("query without the device: %s", a)
			}
		}
	})

	t.Run("audiences, regions, assets and bidding strategies by their ids", func(t *testing.T) {
		for table, want := range map[string]string{
			"campaign_audiences":      `{"bid_modifier":1.2,"campaign_id":"9001","combined_audience_combined_audience":null,"criterion_id":"555","custom_audience_custom_audience":null,"customer_id":"2222222222","display_name":"Past buyers","negative":false,"status":"ENABLED","type":"USER_LIST","user_interest_user_interest_category":null,"user_list_user_list":null}`,
			"campaign_audience_daily": `{"all_conversions":0,"all_conversions_value":0,"campaign_id":"9001","clicks":1,"conversions":0,"conversions_value":0,"cost_micros":400000,"criterion_id":"555","customer_id":"2222222222","date":"2026-12-01","impressions":30,"interactions":0,"month":"2026-12","view_through_conversions":0}`,
			"campaign_assets":         `{"asset_id":"61","campaign_id":"9001","customer_id":"2222222222","field_type":"SITELINK","primary_status":null,"source":null,"status":"ENABLED"}`,
			"assets":                  `{"asset_id":"61","call_asset_call_conversion_action":null,"call_asset_call_conversion_reporting_state":null,"call_asset_country_code":null,"call_to_action_asset_call_to_action":null,"callout_asset_callout_text":null,"callout_asset_end_date":null,"callout_asset_start_date":null,"customer_id":"2222222222","demand_gen_carousel_card_asset_call_to_action_text":null,"demand_gen_carousel_card_asset_headline":null,"demand_gen_carousel_card_asset_marketing_image_asset":null,"demand_gen_carousel_card_asset_portrait_marketing_image_asset":null,"demand_gen_carousel_card_asset_square_marketing_image_asset":null,"final_url_suffix":null,"final_urls":["https://acme.example/sale"],"image_url":null,"lead_form_asset_background_image_asset":null,"lead_form_asset_business_name":null,"lead_form_asset_call_to_action_description":null,"lead_form_asset_call_to_action_type":null,"lead_form_asset_custom_disclosure":null,"lead_form_asset_description":null,"lead_form_asset_desired_intent":null,"lead_form_asset_headline":null,"lead_form_asset_post_submit_call_to_action_type":null,"lead_form_asset_post_submit_description":null,"lead_form_asset_post_submit_headline":null,"lead_form_asset_privacy_policy_url":null,"location_asset_location_ownership_type":null,"location_asset_place_id":null,"name":"Sale","orientation":null,"page_feed_asset_page_url":null,"policy_summary_approval_status":null,"policy_summary_review_status":null,"price_asset_language_code":null,"price_asset_price_qualifier":null,"price_asset_type":null,"promotion_asset_discount_modifier":null,"promotion_asset_end_date":null,"promotion_asset_external_redeem_info_code_source":null,"promotion_asset_external_redeem_info_code_type":null,"promotion_asset_external_redeem_info_partner_promotion_id_int_value":null,"promotion_asset_external_redeem_info_partner_promotion_id_string_value":null,"promotion_asset_language_code":null,"promotion_asset_money_amount_off_amount_micros":null,"promotion_asset_money_amount_off_currency_code":null,"promotion_asset_occasion":null,"promotion_asset_orders_over_amount_amount_micros":null,"promotion_asset_orders_over_amount_currency_code":null,"promotion_asset_percent_off":null,"promotion_asset_promotion_barcode_info_barcode_content":null,"promotion_asset_promotion_barcode_info_type":null,"promotion_asset_promotion_code":null,"promotion_asset_promotion_qr_code_info_qr_code_content":null,"promotion_asset_promotion_target":null,"promotion_asset_redemption_end_date":null,"promotion_asset_redemption_start_date":null,"promotion_asset_start_date":null,"promotion_asset_terms_and_conditions_text":null,"promotion_asset_terms_and_conditions_uri":null,"sitelink_asset_description1":null,"sitelink_asset_description2":null,"sitelink_asset_end_date":null,"sitelink_asset_link_text":null,"sitelink_asset_start_date":null,"source":null,"structured_snippet_asset_header":null,"synthetic_content_info_advertiser_attestation_source":null,"synthetic_content_info_advertiser_attestation_status":null,"synthetic_content_info_system_attestation_source":null,"synthetic_content_info_system_attestation_status":null,"text":null,"tracking_url_template":null,"type":"SITELINK","youtube_video_id":null}`,
			"bidding_strategies":      `{"aligned_campaign_budget_id":null,"bidding_strategy_id":"808","campaign_count":2,"currency_code":null,"customer_id":"2222222222","effective_currency_code":null,"maximize_conversion_value_target_roas":null,"maximize_conversions_target_cpa_micros":null,"name":"Shoes tCPA","non_removed_campaign_count":null,"status":"ENABLED","target_cpa_micros":4000000,"target_impression_share_cpc_bid_ceiling_micros":null,"target_impression_share_location":null,"target_impression_share_location_fraction_micros":null,"target_roas":null,"target_spend_cpc_bid_ceiling_micros":null,"target_spend_target_spend_micros":null,"type":"TARGET_CPA"}`,
			"recommendations":         `{"ad_group_id":"","base_clicks":10,"base_conversions":null,"base_conversions_value":null,"base_cost_micros":1000000,"base_impressions":null,"campaign_id":"9001","customer_id":"2222222222","dismissed":false,"potential_clicks":14,"potential_conversions":null,"potential_conversions_value":null,"potential_cost_micros":1500000,"potential_impressions":null,"recommendation_id":"4091","type":"KEYWORD"}`,
		} {
			sink, err := sync(t, googleAdsAgency(t), table)
			if err != nil || len(sink.rows) == 0 || rowsOf(sink)[0] != want {
				t.Fatalf("%s = %v, %v", table, rowsOf(sink), err)
			}
		}
		sink, err := sync(t, googleAdsAgency(t), "geographic_daily")
		if err != nil {
			t.Fatal(err)
		}
		var regions []string
		for _, r := range sink.rows {
			regions = append(regions, fmt.Sprint(r["country_criterion_id"], "/", r["region_criterion_id"], " ", r["clicks"]))
		}
		// A day Google names no region for is "" apart from the region's.
		if !slices.Equal(regions, []string{"2826/20339 2", "2826/ 1"}) {
			t.Fatalf("regions = %v", regions)
		}
	})

	t.Run("recommendations select their impact once, whole", func(t *testing.T) {
		f := googleAdsAgency(t)
		if _, err := sync(t, f, "recommendations"); err != nil {
			t.Fatal(err)
		}
		if q := f.took()[0]; !strings.HasSuffix(q, ": SELECT recommendation.resource_name, recommendation.type, recommendation.campaign, "+
			"recommendation.ad_group, recommendation.dismissed, recommendation.impact FROM recommendation") {
			t.Fatalf("query = %s", q)
		}
	})

	t.Run("a click keeps its GCLID as its SHA-256 alone, read a day a query from 90 days back", func(t *testing.T) {
		f := googleAdsAgency(t)
		sink, err := sync(t, f, "clicks")
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte("fake-gclid-1"))
		want := `{"ad_group_id":"501","ad_id":"7","campaign_id":"9001","clicks":1,"customer_id":"2222222222","date":"2026-12-01","gclid_sha256":"` +
			hex.EncodeToString(sum[:]) + `","keyword_criterion_id":"88","month":"2026-12"}`
		if got := rowsOf(sink); !slices.Equal(got, []string{want}) {
			t.Fatalf("clicks = %v", got)
		}
		var days []string
		for _, a := range f.took() {
			if !strings.Contains(a, "FROM click_view") || !strings.HasPrefix(a, "2222222222") {
				continue
			}
			m := googleAdsOneDayRE.FindStringSubmatch(a)
			if m == nil || strings.Contains(a, "BETWEEN") {
				t.Fatalf("a click query of more than a day: %s", a)
			}
			days = append(days, m[1])
		}
		// From 88 days back (90 less the floor's margin) to today, none later.
		if len(days) != 89 || days[0] != "2026-09-17" || days[88] != "2026-12-14" {
			t.Fatalf("days = %d: %v ... %v", len(days), days[:1], days[len(days)-1:])
		}
		if len(sink.kept) != 2 || sink.kept[0] != "date=2026-09-15" || sink.kept[1] != "date=2026-09-16" {
			t.Fatalf("kept = %v", sink.kept)
		}
	})

	t.Run("change events keep no email or values, and a range Google fills is read again as its halves", func(t *testing.T) {
		limit := googleAdsEventLimit
		googleAdsEventLimit = 3
		t.Cleanup(func() { googleAdsEventLimit = limit })
		f := googleAdsAgency(t)
		event := func(i int, at string) string {
			return fmt.Sprintf(`{"changeEvent":{"resourceName":"customers/2222222222/changeEvents/%d~0~0","changeDateTime":%q,"changeResourceType":"AD","changeResourceName":"customers/2222222222/adGroupAds/501~7","resourceChangeOperation":"UPDATE","changedFields":"status"}}`, i, at)
		}
		events := f.results["2222222222"]["change_event"]
		for i := range 4 {
			events = append(events, event(i, fmt.Sprintf("2026-12-10 0%d:00:00.000000", i)))
		}
		f.results["2222222222"]["change_event"] = events
		sink, err := sync(t, f, "change_events")
		if err != nil {
			t.Fatal(err)
		}
		got := rowsOf(sink)
		if len(got) != 5 || got[0] != `{"ad_group_id":"","campaign_id":"9001","changed_at":"2026-12-01 10:00:00.000000","changed_fields":["amountMicros","deliveryMethod"],"client_type":"GOOGLE_ADS_WEB_CLIENT","customer_id":"2222222222","date":"2026-12-01","event_id":"1764583200000000~0~0","month":"2026-12","operation":"UPDATE","resource_id":"77","resource_type":"CAMPAIGN_BUDGET"}` {
			t.Fatalf("events = %v", got)
		}
		ids := map[any]bool{}
		for _, r := range sink.rows {
			ids[r["event_id"]] = true
		}
		if len(ids) != 5 || strings.Contains(strings.Join(got, ""), "acme.example") || strings.Contains(strings.Join(got, ""), "4000000") {
			t.Fatalf("events = %v", got)
		}
		var ranges int
		for _, a := range f.took() {
			if !strings.Contains(a, "FROM change_event") || !strings.HasPrefix(a, "2222222222") {
				continue
			}
			ranges++
			if !strings.HasSuffix(a, " LIMIT 3") {
				t.Fatalf("a change query without Google's limit: %s", a)
			}
		}
		if ranges < 3 {
			t.Fatalf("%d ranges: the full one wasn't split", ranges)
		}
		if len(sink.kept) == 0 || sink.kept[len(sink.kept)-1] != "date=2026-11-15" {
			t.Fatalf("kept = %v", sink.kept)
		}
	})

	t.Run("changes past what Google returns of a minute fail their table alone", func(t *testing.T) {
		limit := googleAdsEventLimit
		googleAdsEventLimit = 2
		t.Cleanup(func() { googleAdsEventLimit = limit })
		f := googleAdsAgency(t)
		for i := range 2 {
			f.results["2222222222"]["change_event"] = append(f.results["2222222222"]["change_event"],
				fmt.Sprintf(`{"changeEvent":{"resourceName":"customers/2222222222/changeEvents/%d~0~0","changeDateTime":"2026-12-10 03:00:00.%06d"}}`, i, i))
		}
		_, err := sync(t, f, "change_events")
		var limited *TableLimitError
		if !errors.As(err, &limited) || !strings.Contains(err.Error(), "more than 1 changes") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("budgets are today's as they are now, keeping earlier days", func(t *testing.T) {
		f := googleAdsAgency(t)
		sink, err := sync(t, f, "campaign_budgets")
		if err != nil {
			t.Fatal(err)
		}
		want := `{"aligned_bidding_strategy_id":null,"amount_micros":5000000,"budget_id":"77","budget_network_eligibility_eligible":null,"customer_id":"2222222222","date":"2026-12-14","delivery_method":"STANDARD","explicitly_shared":false,"has_recommended_budget":true,"month":"2026-12","name":"Brand","period":"DAILY","recommended_budget_amount_micros":9000000,"recommended_budget_estimated_change_weekly_clicks":-3,"recommended_budget_estimated_change_weekly_cost_micros":null,"recommended_budget_estimated_change_weekly_interactions":14,"recommended_budget_estimated_change_weekly_views":-22,"reference_count":1,"status":"ENABLED","total_amount_micros":null,"type":null}`
		if got := rowsOf(sink); !slices.Equal(got, []string{want}) {
			t.Fatalf("budgets = %v", got)
		}
		for _, a := range f.took() {
			if strings.Contains(a, "campaign_budget") && strings.Contains(a, "segments.date") {
				t.Fatalf("a budget query of days: %s", a)
			}
		}
		if last := sink.kept[len(sink.kept)-1]; sink.kept[0] != "date=2023-06-10" || last != "date=2026-12-13" {
			t.Fatalf("kept = %v", sink.kept)
		}
	})

	t.Run("a campaign day's impression shares are kept as sent, null where Google sends none", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.results["2222222222"]["campaign"] = []string{
			`{"campaign":{"id":"9001"},"segments":{"date":"2026-12-01"},"metrics":{"searchImpressionShare":0.42,"searchBudgetLostImpressionShare":0.0999}}`}
		sink, err := sync(t, f, "campaign_daily")
		if err != nil {
			t.Fatal(err)
		}
		rows := rowsOf(sink)
		if len(rows) != 1 || !strings.Contains(rows[0], `"search_impression_share":0.42`) ||
			!strings.Contains(rows[0], `"search_budget_lost_impression_share":0.0999`) ||
			!strings.Contains(rows[0], `"content_impression_share":null`) {
			t.Fatalf("rows = %v", rows)
		}
	})

	t.Run("a daily table reads from Google's floor a quarter a query and keeps the days before it", func(t *testing.T) {
		f := googleAdsAgency(t)
		sink, err := sync(t, f, "campaign_daily")
		if err != nil {
			t.Fatal(err)
		}
		if got := googleAdsWithoutExtras(rowsOf(sink)); len(got) != 3 || got[0] != `{"all_conversions":0,"all_conversions_value":0,"campaign_id":"9001","clicks":3,"content_budget_lost_impression_share":null,"content_impression_share":null,"content_rank_lost_impression_share":null,"conversions":1.5,"conversions_value":0,"cost_micros":1230000,"customer_id":"2222222222","date":"2023-11-16","impressions":100,"interactions":0,"month":"2023-11","search_absolute_top_impression_share":null,"search_budget_lost_impression_share":null,"search_impression_share":null,"search_rank_lost_impression_share":null,"search_top_impression_share":null,"view_through_conversions":0}` {
			t.Fatalf("days = %v", got)
		}
		var spans []string
		for _, a := range f.took() {
			if m := googleAdsBetweenRE.FindStringSubmatch(a); m != nil && strings.HasPrefix(a, "2222222222") {
				spans = append(spans, m[1]+".."+m[2])
			}
		}
		want := []string{"2023-11-16..2023-12-31", "2024-01-01..2024-03-31", "2024-04-01..2024-06-30", "2024-07-01..2024-09-30",
			"2024-10-01..2024-12-31", "2025-01-01..2025-03-31", "2025-04-01..2025-06-30", "2025-07-01..2025-09-30",
			"2025-10-01..2025-12-31", "2026-01-01..2026-03-31", "2026-04-01..2026-06-30", "2026-07-01..2026-09-30", "2026-10-01..2026-12-15"}
		if !slices.Equal(spans, want) {
			t.Fatalf("spans = %v", spans)
		}
		var keptMonths, keptDays []string
		for _, k := range sink.kept {
			if month, ok := strings.CutPrefix(k, "month="); ok {
				keptMonths = append(keptMonths, month)
			} else {
				keptDays = append(keptDays, strings.TrimPrefix(k, "date="))
			}
		}
		if !slices.Equal(keptMonths, []string{"2023-07", "2023-08", "2023-09", "2023-10"}) || len(keptDays) != 21+15 ||
			keptDays[0] != "2023-06-10" || keptDays[20] != "2023-06-30" || keptDays[21] != "2023-11-01" || keptDays[35] != "2023-11-15" {
			t.Fatalf("kept months %v, days %v", keptMonths, keptDays)
		}
	})

	t.Run("an ad's, a keyword's and a product's days hold their last 90 days only, keeping none before", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.results["2222222222"]["keyword_view"] = append(f.results["2222222222"]["keyword_view"],
			`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"adGroupCriterion":{"criterionId":"88"},"segments":{"date":"2026-09-14"},"metrics":{"impressions":"5"}}`,
			`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"adGroupCriterion":{"criterionId":"88"},"segments":{"date":"2026-09-15"},"metrics":{"impressions":"6"}}`)
		sink, err := sync(t, f, "keyword_daily")
		if err != nil {
			t.Fatal(err)
		}
		if got := rowsOf(sink); len(got) != 2 || !strings.Contains(got[0], `"date":"2026-09-15"`) || !strings.Contains(got[1], `"date":"2026-12-01"`) ||
			len(sink.kept) != 0 {
			t.Fatalf("keyword days = %v, kept %v", got, sink.kept)
		}
		var spans []string
		for _, a := range f.took() {
			if m := googleAdsBetweenRE.FindStringSubmatch(a); m != nil && strings.HasPrefix(a, "2222222222") {
				spans = append(spans, m[1]+".."+m[2])
			}
		}
		if want := []string{"2026-09-15..2026-09-30", "2026-10-01..2026-12-15"}; !slices.Equal(spans, want) {
			t.Fatalf("spans = %v", spans)
		}
		for _, table := range googleAdsTables {
			recent := slices.Contains([]string{"ad_daily", "keyword_daily", "shopping_product_daily", "geographic_daily", "campaign_audience_daily", "clicks"}, table.name)
			if table.recent != recent || table.schema().Windowed != recent || WindowedTable("google_ads", table.name) != recent {
				t.Fatalf("%s: recent %t, windowed %t", table.name, table.recent, table.schema().Windowed)
			}
		}
		if WindowedTable("google_ads", "foxpro") {
			t.Fatal("an unknown table is windowed")
		}
		// A history start inside the window is the first day, as for any table.
		keyword, _ := googleAdsTableOf("keyword_daily")
		campaign, _ := googleAdsTableOf("campaign_daily")
		today, late, early := googleAdsDay(googleAdsToday), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		if keyword.since(late, today, googleAdsRecentDays) != late || keyword.since(early, today, googleAdsRecentDays) != today.AddDate(0, 0, -googleAdsRecentDays) ||
			keyword.since(early, today, 400) != today.AddDate(0, 0, -400) || campaign.since(early, today, 30) != early {
			t.Fatal("since doesn't take the later of the history start and the window")
		}
	})

	t.Run("a first day Google no longer serves moves a day later, kept instead", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.hook = func(customer, query string) (int, string, bool) {
			if strings.Contains(query, "BETWEEN '2023-11-16'") || strings.Contains(query, "BETWEEN '2023-11-17'") {
				return http.StatusBadRequest, googleAdsFailureBody(400, "INVALID_ARGUMENT", "dateRangeError", "REQUESTED_DATE_GRANULARITY_NOT_SUPPORTED",
					"Metrics with daily, hourly, or weekly segmentation are only available for the last 37 months"), true
			}
			return 0, "", false
		}
		sink, err := sync(t, f, "campaign_daily")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(sink.kept, "date=2023-11-16") || !slices.Contains(sink.kept, "date=2023-11-17") || len(sink.rows) != 2 {
			t.Fatalf("kept %v, rows %d", sink.kept, len(sink.rows))
		}
	})

	t.Run("a day Google refuses once rows are written fails the read", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.hook = func(customer, query string) (int, string, bool) {
			if customer == "3333333333" {
				return http.StatusBadRequest, googleAdsFailureBody(400, "INVALID_ARGUMENT", "dateRangeError", "INVALID_DATE", "bad day"), true
			}
			return 0, "", false
		}
		if _, err := sync(t, f, "campaign_daily"); err == nil || !strings.Contains(err.Error(), "refused the days read") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("an answer over Google's 64 MB splits its days, down to one day", func(t *testing.T) {
		f := googleAdsAgency(t)
		tooLarge := `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`
		f.hook = func(customer, query string) (int, string, bool) {
			if strings.Contains(query, "BETWEEN '2026-10-01' AND '2026-12-15'") || strings.Contains(query, "BETWEEN '2026-10-01' AND '2026-11-07'") {
				return http.StatusTooManyRequests, tooLarge, true
			}
			return 0, "", false
		}
		sink, err := sync(t, f, "campaign_daily")
		if err != nil || len(sink.rows) != 3 {
			t.Fatalf("rows = %d, %v", len(sink.rows), err)
		}
		// Every query of the days to tomorrow is too large, down to tomorrow alone.
		f.hook = func(customer, query string) (int, string, bool) {
			return http.StatusTooManyRequests, tooLarge, strings.Contains(query, "AND '2026-12-15'")
		}
		if _, err := sync(t, f, "campaign_daily"); err == nil || !strings.Contains(err.Error(), "over Google's 64 MB limit") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a Cloud project's rate limit is waited out, not split as too large", func(t *testing.T) {
		f := googleAdsAgency(t)
		limited := `{"error":{"code":429,"message":"Quota exceeded for quota metric 'Requests' of service 'googleads.googleapis.com'.","status":"RESOURCE_EXHAUSTED",` +
			`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","domain":"googleapis.com"}]}}`
		var asked []string
		f.hook = func(customer, query string) (int, string, bool) {
			asked = append(asked, query)
			return http.StatusTooManyRequests, limited, true
		}
		_, err := sync(t, f, "campaign_daily")
		var limit *RateLimitError
		if !errors.As(err, &limit) || strings.Contains(err.Error(), "64 MB") || len(asked) != maxRetries+1 || len(slices.Compact(slices.Clone(asked))) != 1 {
			t.Fatalf("err = %v after %d queries; want the same query retried, then when the limit lifts", err, len(asked))
		}
	})

	t.Run("a broken answer fails the read", func(t *testing.T) {
		for name, body := range map[string]string{
			"an error batch":        `[{"results":[{"campaign":{"id":"9001"}}]},{"error":{"code":500,"message":"Internal error encountered.","status":"INTERNAL"}}]`,
			"cut short":             `[{"results":[{"campaign":{"id":"9001"}}]}`,
			"no array":              `{"results":[]}`,
			"a row without its key": `[{"results":[{"campaign":{"name":"Brand"}}]}]`,
		} {
			t.Run(name, func(t *testing.T) {
				f := googleAdsAgency(t)
				f.hook = func(string, string) (int, string, bool) { return http.StatusOK, body, true }
				if _, err := sync(t, f, "campaigns"); err == nil {
					t.Fatal("the read passed")
				}
			})
		}
	})
}

func TestGoogleAdsErrors(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	settings := `{"login_customer_id":"1111111111","customer_ids":["2222222222"]}`
	read := func(t *testing.T, f *googleAdsFake, secret string) error {
		t.Helper()
		kind := f.serve()
		tbl, _ := googleAdsTableOf("campaigns")
		_, err := kind.Sync(context.Background(), googleAdsSourceOf(t, kind, secret, settings), tbl.schema(), &rowSink{})
		return err
	}
	key, _ := googleTestKey()
	user := googleAdsUserSecret()
	secrets := []string{"fake-client-secret", "fake-refresh-token", "PRIVATE KEY"}
	clean := func(t *testing.T, err error) {
		t.Helper()
		for _, s := range secrets {
			if strings.Contains(err.Error(), s) {
				t.Fatalf("the error holds a secret: %v", err)
			}
		}
	}

	t.Run("a token Google Ads refuses is replaced once", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.reject = true
		if err := read(t, f, user); err != nil || f.exchanges != 2 {
			t.Fatalf("err = %v, exchanges = %d", err, f.exchanges)
		}
	})

	t.Run("a token refused twice is the credential rejected", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.hook = func(string, string) (int, string, bool) {
			return http.StatusUnauthorized, `{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}`, true
		}
		var rejected *AuthError
		if err := read(t, f, user); !errors.As(err, &rejected) || f.exchanges != 2 {
			t.Fatalf("err = %v, exchanges = %d", err, f.exchanges)
		}
	})

	for name, tc := range map[string]struct {
		secret   string
		status   int
		body     string
		want     string
		rejected bool
	}{
		"a refresh token revoked or expired": {user, 400, `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`,
			"session length for Google Cloud services", true},
		"an OAuth client Google doesn't know": {user, 401, `{"error":"invalid_client","error_description":"The OAuth client was not found."}`,
			"doesn't know this OAuth client ID and secret", true},
		"a token of another client":  {user, 400, `{"error":"unauthorized_client","error_description":"Unauthorized"}`, "another OAuth client", true},
		"a Workspace admin's policy": {user, 400, `{"error":"admin_policy_enforced"}`, "Google Workspace admin's policy", false},
		"a deleted service account key": {key, 400, `{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`,
			"was deleted or disabled", true},
		"a clock out of step": {key, 400, `{"error":"invalid_grant","error_description":"Invalid JWT: Token must be a short-lived token"}`,
			"refused the credential a token (invalid_grant)", false},
		"a deleted service account": {key, 401, `{"error":"invalid_client","error_description":"The OAuth client was not found."}`,
			"was deleted or disabled", true},
		"anything else": {key, 400, `{"error":"invalid_scope"}`, "refused the credential a token (invalid_scope)", false},
	} {
		t.Run("token: "+name, func(t *testing.T) {
			f := googleAdsAgency(t)
			f.tokenAnswer = func() (int, string) { return tc.status, tc.body }
			err := read(t, f, tc.secret)
			var rejected *AuthError
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.As(err, &rejected) != tc.rejected {
				t.Fatalf("err = %v; want %q, rejected %t", err, tc.want, tc.rejected)
			}
			clean(t, err)
		})
	}

	for name, tc := range map[string]struct {
		status   int
		body     string
		want     string
		rejected bool
	}{
		"no login customer for a client account": {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authorizationError", "USER_PERMISSION_DENIED", "User doesn't have permission to access customer."),
			"set the manager account (login customer ID) it reaches 222-222-2222 through", false},
		"a cancelled account": {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authorizationError", "CUSTOMER_NOT_ENABLED", "The customer account can't be accessed because it is not yet enabled or has been deactivated."),
			"222-222-2222 is cancelled or not set up", false},
		"a project with Test access": {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authorizationError", "CLOUD_PROJECT_NOT_APPROVED_FOR_PRODUCTION", "x"),
			"apply for Explorer access", false},
		"terms never accepted":               {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authorizationError", "MISSING_TOS", "x"), "Terms of Service", false},
		"a project that may not use the API": {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authorizationError", "PROJECT_DISABLED", "x"), "may not use the Google Ads API", false},
		"a login and account that don't go together": {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authorizationError", "INVALID_LOGIN_CUSTOMER_ID_SERVING_CUSTOMER_ID_COMBINATION", "x"),
			"222-222-2222 isn't under manager account 111-111-1111", false},
		"no account by that id":        {400, googleAdsFailureBody(400, "INVALID_ARGUMENT", "authenticationError", "CUSTOMER_NOT_FOUND", "x"), "has no account 222-222-2222", false},
		"no Ads user":                  {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authenticationError", "NOT_ADS_USER", "x"), msgGoogleAdsNoAccounts, false},
		"2-Step Verification":          {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authenticationError", "TWO_STEP_VERIFICATION_NOT_ENROLLED", "x"), "2-Step Verification", false},
		"a revoked grant":              {401, googleAdsFailureBody(401, "UNAUTHENTICATED", "authenticationError", "OAUTH_TOKEN_REVOKED", "x"), "rejected the credential's access token", true},
		"a revoked grant answered 403": {403, googleAdsFailureBody(403, "PERMISSION_DENIED", "authenticationError", "OAUTH_TOKEN_REVOKED", "x"), "OAUTH_TOKEN_REVOKED", true},
		"the API off in the project": {403, `{"error":{"code":403,"message":"Google Ads API has not been used in project 123 before or it is disabled.","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com"}]}}`,
			"enable the Google Ads API", false},
		"no Google Ads scope": {403, `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`,
			"https://www.googleapis.com/auth/adwords", false},
		"a field a version renamed": {400, googleAdsFailureBody(400, "INVALID_ARGUMENT", "queryError", "UNRECOGNIZED_FIELD", "Unrecognized field in the query: 'campaign.start_date'."),
			"refused a query: Unrecognized field", false},
		"an answer that isn't JSON": {418, `I'm a teapot`, "HTTP 418: I'm a teapot", false},
	} {
		t.Run("api: "+name, func(t *testing.T) {
			f := googleAdsAgency(t)
			f.hook = func(string, string) (int, string, bool) { return tc.status, tc.body, true }
			err := read(t, f, user)
			var rejected *AuthError
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.As(err, &rejected) != tc.rejected {
				t.Fatalf("err = %v; want %q, rejected %t", err, tc.want, tc.rejected)
			}
			clean(t, err)
		})
	}

	quota := func(code, delay string) string {
		details := ""
		if delay != "" {
			details = fmt.Sprintf(`,"details":{"quotaErrorDetails":{"rateScope":"DEVELOPER","rateName":"Number of operations","retryDelay":%q}}`, delay)
		}
		return fmt.Sprintf(`{"error":{"code":429,"message":"Too many requests.","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.ads.googleads.v26.errors.GoogleAdsFailure","errors":[{"errorCode":{"quotaError":%q},"message":"Too many requests."%s}]}]}}`,
			code, details)
	}

	t.Run("a short rate limit and a server error are retried", func(t *testing.T) {
		for _, answer := range []struct {
			status int
			body   string
		}{{429, quota("RESOURCE_TEMPORARILY_EXHAUSTED", "0.001s")}, {429, quota("RESOURCE_EXHAUSTED", "")}, {503, `{"error":{"code":503,"status":"UNAVAILABLE"}}`}} {
			f := googleAdsAgency(t)
			calls := 0
			f.hook = func(string, string) (int, string, bool) {
				calls++
				return answer.status, answer.body, calls == 1
			}
			if err := read(t, f, user); err != nil || calls != 2 {
				t.Fatalf("%d: err = %v, calls = %d", answer.status, err, calls)
			}
		}
	})

	t.Run("a spent daily quota is refused until it lifts, unretried", func(t *testing.T) {
		f := googleAdsAgency(t)
		calls := 0
		f.hook = func(string, string) (int, string, bool) {
			calls++
			return http.StatusTooManyRequests, quota("RESOURCE_EXHAUSTED", "7200s"), true
		}
		err := read(t, f, user)
		var limit *RateLimitError
		if !errors.As(err, &limit) || calls != 1 || time.Until(limit.Until) < 119*time.Minute ||
			!strings.Contains(err.Error(), "Google Ads API rate limit or daily quota") {
			t.Fatalf("err = %v, calls = %d", err, calls)
		}
	})

	t.Run("a rate limit that outlasts the retries is refused", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.hook = func(string, string) (int, string, bool) {
			return http.StatusTooManyRequests, quota("RESOURCE_TEMPORARILY_EXHAUSTED", ""), true
		}
		var limit *RateLimitError
		if err := read(t, f, user); !errors.As(err, &limit) || time.Until(limit.Until) < 14*time.Minute {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a test waits out no long rate limit", func(t *testing.T) {
		f := googleAdsAgency(t)
		calls := 0
		f.hook = func(string, string) (int, string, bool) {
			calls++
			return http.StatusTooManyRequests, quota("RESOURCE_TEMPORARILY_EXHAUSTED", "60s"), true
		}
		kind := f.serve()
		_, err := kind.Discover(Interactive(context.Background()), googleAdsSourceOf(t, kind, user, settings))
		var limit *RateLimitError
		if !errors.As(err, &limit) || calls != 1 {
			t.Fatalf("err = %v, calls = %d", err, calls)
		}
	})
}

// TestGoogleAdsTables holds every table to what a read and a load rely
// on: unique names, a key of stored columns that are never null, each
// field read once, and foreign keys whose columns are stored and whose
// pairs, named or single, are their table's whole primary key.
func TestGoogleAdsTables(t *testing.T) {
	names := map[string]bool{}
	for _, table := range googleAdsTables {
		if names[table.name] {
			t.Fatalf("%s twice", table.name)
		}
		names[table.name] = true
		schema := table.schema()
		columns := map[string]Column{}
		for _, c := range schema.Columns {
			if _, twice := columns[c.Name]; twice {
				t.Errorf("%s: column %s twice", table.name, c.Name)
			}
			columns[c.Name] = c
		}
		for _, k := range table.key {
			if c, ok := columns[k]; !ok || c.Nullable || c.Type != "string" {
				t.Errorf("%s: key column %s is %+v", table.name, k, c)
			}
		}
		if table.daily != slices.Contains(table.key, "date") {
			t.Errorf("%s: daily %t, key %v", table.name, table.daily, table.key)
		}
		named := map[string][]ForeignKey{}
		for _, fk := range schema.ForeignKeys {
			if _, ok := columns[fk.Column]; !ok {
				t.Errorf("%s: foreign key on %s, no column", table.name, fk.Column)
			}
			if fk.Constraint == "" {
				named[fk.Column+">"+fk.ReferencedTable] = []ForeignKey{fk}
			} else {
				named[fk.Constraint] = append(named[fk.Constraint], fk)
			}
		}
		for name, pairs := range named {
			to, ok := googleAdsTableOf(pairs[0].ReferencedTable)
			var referenced []string
			for _, fk := range pairs {
				referenced = append(referenced, fk.ReferencedColumn)
				ok = ok && fk.ReferencedTable == to.name
			}
			if !ok || !slices.Equal(referenced, to.key) {
				t.Errorf("%s: foreign key %s is %+v; %s is keyed by %v", table.name, name, pairs, to.name, to.key)
			}
		}
	}
	for table := range googleAdsForeignKeys {
		if !names[table] {
			t.Errorf("foreign keys of %s, which is no table", table)
		}
	}
}

func TestGoogleAdsIntervalFloor(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "google_ads").(IntervalFloor)
	if got := kind.MinInterval(Source{}); got != time.Hour {
		t.Fatalf("floor = %s", got)
	}
}

func TestGoogleAdsEdges(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	user := googleAdsUserSecret()

	t.Run("a token endpoint that fails for a while is retried", func(t *testing.T) {
		f := googleAdsAgency(t)
		calls := 0
		f.tokenAnswer = func() (int, string) {
			calls++
			if calls < 3 {
				return http.StatusServiceUnavailable, `{"error":"unavailable"}`
			}
			return http.StatusOK, `{"access_token":"tok-1","token_type":"Bearer","expires_in":3599}`
		}
		kind := f.serve()
		tbl, _ := googleAdsTableOf("campaigns")
		sink := &rowSink{}
		if _, err := kind.Sync(context.Background(), googleAdsSourceOf(t, kind, user, `{"customer_ids":["2222222222"]}`), tbl.schema(), sink); err != nil || calls != 3 || len(sink.rows) != 1 {
			t.Fatalf("err = %v, token calls = %d, rows = %d", err, calls, len(sink.rows))
		}
	})

	t.Run("a token endpoint that never answers is refused", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.tokenAnswer = func() (int, string) { return http.StatusBadGateway, `` }
		kind := f.serve()
		_, err := kind.Discover(context.Background(), googleAdsSourceOf(t, kind, user, `{}`))
		var rejected *AuthError
		if err == nil || !strings.Contains(err.Error(), "could not reach Google's token endpoint") || errors.As(err, &rejected) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a credential that is a user of too many accounts to look through", func(t *testing.T) {
		f := googleAdsAgency(t)
		f.accessible = nil
		for i := range googleAdsMaxAccessible + 1 {
			f.accessible = append(f.accessible, fmt.Sprintf("%010d", 7000000000+i))
		}
		kind := f.serve()
		_, err := kind.Discover(context.Background(), googleAdsSourceOf(t, kind, user, `{}`))
		if err == nil || !strings.Contains(err.Error(), "a user of 101 Google Ads accounts; list the ones to read") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a sync of a table the kind has not, or of no account, is refused", func(t *testing.T) {
		kind := googleAdsAgency(t).serve()
		src := googleAdsSourceOf(t, kind, user, `{}`)
		var invalidErr *InvalidError
		if _, err := kind.Sync(context.Background(), src, Table{Name: "foxpro"}, &rowSink{}); !errors.As(err, &invalidErr) {
			t.Fatalf("unknown table: %v", err)
		}
		tbl, _ := googleAdsTableOf("campaigns")
		if _, err := kind.Sync(context.Background(), src, tbl.schema(), &rowSink{}); !errors.As(err, &invalidErr) ||
			!strings.Contains(err.Error(), "names no Google Ads account") {
			t.Fatalf("no account: %v", err)
		}
		if _, err := kind.Sync(context.Background(), Source{Settings: json.RawMessage(`{}`), Secret: user}, tbl.schema(), &rowSink{}); !errors.As(err, &invalidErr) {
			t.Fatalf("settings without a history start: %v", err)
		}
	})

	t.Run("a value that isn't what its column holds fails the read", func(t *testing.T) {
		for _, tc := range []struct {
			column googleAdsColumn
			value  any
		}{
			{googleAdsColumn{"clicks", "metrics.clicks", googleAdsCount}, "many"},
			{googleAdsColumn{"conversions", "metrics.conversions", googleAdsAmount}, "lots"},
			{googleAdsColumn{"date", "segments.date", googleAdsDate}, "yesterday"},
			{googleAdsColumn{"date", "segments.date", googleAdsDate}, nil},
			{googleAdsColumn{"event_id", "change_event.resource_name", googleAdsName}, ""},
			{googleAdsColumn{"gclid_sha256", "click_view.gclid", googleAdsDigest}, nil},
		} {
			if _, err := googleAdsCell(tc.column, tc.value); err == nil {
				t.Fatalf("%s = %v read", tc.column.name, tc.value)
			}
		}
	})

	t.Run("a day is its first ten characters, a name after its last slash, a mask its paths", func(t *testing.T) {
		for _, tc := range []struct {
			column googleAdsColumn
			value  any
			want   string
		}{
			{googleAdsColumn{"date", "change_event.change_date_time", googleAdsDate}, "2026-12-01 10:00:00.5", `"2026-12-01"`},
			{googleAdsColumn{"event_id", "change_event.resource_name", googleAdsName}, "customers/1/changeEvents/9~0~1", `"9~0~1"`},
			{googleAdsColumn{"changed_fields", "change_event.changed_fields", googleAdsFieldMask}, "a, b.c,,", `["a","b.c"]`},
			{googleAdsColumn{"changed_fields", "change_event.changed_fields", googleAdsFieldMask}, nil, `[]`},
			{googleAdsColumn{"gclid_sha256", "click_view.gclid", googleAdsDigest}, "abc",
				`"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"`},
		} {
			got, err := googleAdsCell(tc.column, tc.value)
			raw, _ := json.Marshal(got)
			if err != nil || string(raw) != tc.want {
				t.Fatalf("%s of %v = %s, %v", tc.column.name, tc.value, raw, err)
			}
		}
	})
}

// googleAdsWithoutExtras drops the added metrics the fake doesn't report.
func googleAdsWithoutExtras(rows []string) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		var values map[string]json.RawMessage
		if err := json.Unmarshal([]byte(row), &values); err != nil {
			out[i] = err.Error()
			continue
		}
		for _, m := range googleAdsExtraMetrics {
			if string(values[m.name]) == "null" {
				delete(values, m.name)
			}
		}
		kept, _ := json.Marshal(values)
		out[i] = string(kept)
	}
	return out
}

func googleAdsExtraSelect(resource googleAdsOn) string {
	var fields strings.Builder
	for _, c := range googleAdsExtraMetricsOn(resource) {
		fields.WriteString(", " + c.field)
	}
	return fields.String()
}

func TestGoogleAdsExtraMetricsKeepDailyGrain(t *testing.T) {
	for _, tc := range []struct {
		table, from string
		keys        []string
		on          googleAdsOn
		count       int
		rejected    []string
	}{
		{"campaign_daily", "campaign", []string{"campaign_id", "date"}, googleAdsOnCampaign, 153, []string{
			"average_impression_frequency_per_user", // at most 92 days a query
			"all_conversions_from_interactions_value_per_interaction",
			"benchmark_average_max_cpc",
			"conversions_from_interactions_value_per_interaction",
			"historical_quality_score",
			"mobile_friendly_clicks_percentage",
			"speed_score",
			"valid_accelerated_mobile_pages_clicks_percentage",
		}},
		{"ad_group_daily", "ad_group", []string{"ad_group_id", "date"}, googleAdsOnAdGroup, 115, []string{
			"all_conversions_from_interactions_value_per_interaction",
			"benchmark_average_max_cpc",
			"conversions_from_interactions_value_per_interaction",
			"historical_quality_score",
			"mobile_friendly_clicks_percentage",
			"speed_score",
			"valid_accelerated_mobile_pages_clicks_percentage",
			"current_model_attributed_conversions_from_interactions_rate",
			"current_model_attributed_conversions_from_interactions_value_per_interaction",
			"current_model_attributed_conversions_value_per_cost",
			"search_click_share",
		}},
		{"ad_daily", "ad_group_ad", []string{"ad_group_id", "ad_id", "date"}, googleAdsOnAd, 104, []string{
			"all_conversions_from_interactions_value_per_interaction",
			"conversions_from_interactions_value_per_interaction",
			"current_model_attributed_conversions_from_interactions_rate",
			"current_model_attributed_conversions_from_interactions_value_per_interaction",
			"current_model_attributed_conversions_value_per_cost",
			"phone_calls",
			"phone_impressions",
			"phone_through_rate",
		}},
		{"keyword_daily", "keyword_view", []string{"ad_group_id", "criterion_id", "date"}, googleAdsOnKeyword, 77, []string{
			"current_model_attributed_conversions_from_interactions_rate",
			"current_model_attributed_conversions_from_interactions_value_per_interaction",
			"current_model_attributed_conversions_value_per_cost",
		}},
	} {
		table, _ := googleAdsTableOf(tc.table)
		extra := googleAdsExtraMetricsOn(tc.on)
		if table.from != tc.from || !slices.Equal(table.key, tc.keys) || len(extra) != tc.count {
			t.Fatalf("%s: from %s, keys %v, %d added", tc.table, table.from, table.key, len(extra))
		}
		selects, _, _ := strings.Cut(table.query(time.Time{}, time.Time{}, 0), " FROM ")
		fields := strings.Split(strings.TrimPrefix(selects, "SELECT "), ", ")
		for _, metric := range tc.rejected {
			if slices.Contains(fields, "metrics."+metric) {
				t.Errorf("%s: selects metric Google rejects: %s", tc.table, metric)
			}
		}
		if strings.Count(selects, "segments.") != 1 {
			t.Errorf("%s: a segment besides the date: %s", tc.table, selects)
		}
	}
}
