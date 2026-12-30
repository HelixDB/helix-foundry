package connector

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
)

// The google_ads kind reads Google Ads accounts through the Google Ads API
// over REST: every table is one GAQL query a customer, sent to
// googleAds:searchStream, whose answer is a JSON array of batches the kind
// decodes as it arrives. It signs in with the customer's own Google
// credential (googleAdsAuth): a service account's JSON key, or the
// authorized-user JSON of their own OAuth client and refresh token. Google
// retired developer tokens on 2026-09-09: the credential's Cloud project
// carries the access level (Explorer or above reads production accounts),
// so the kind sends none.
//
// The accounts read are the settings' customer IDs. A connection made with
// none takes every enabled client account the credential reaches then (the
// clients under the login customer, or the non-manager accounts it is a
// user of) and stores them (Discovery.Settings), so an account it later
// loses fails the sync by its id rather than vanishing with its rows; one
// added to the manager later is read once someone adds it to the settings.
// An account under a manager is reached only through that manager, sent as
// login-customer-id on every call.
//
// Entity tables (customers, campaigns, ad groups, ads, keywords, conversion
// actions and the rest without a day) select no segments, so entities without impressions come back,
// and are read in full at every sync: removed ones stay with status
// REMOVED. Report tables are daily (segments.date in each account's time
// zone) and keyed by their entity and day; Google leaves out a row whose
// metrics are all zero. A full read reads them from history_start, quarter
// by quarter, to tomorrow in UTC.
//
// Google serves daily data for 37 months only (since 2026-06-01). Days
// older than googleAdsFloor are not read: a full read keeps them from the
// table's last snapshot (keepWhere, by month and by day), so they stay as
// they were last read and count toward the table's row limit, and they
// exist only for days an earlier sync read while Google still served them.
// Days before history_start are never kept: moving it later drops them.
//
// An ad's, a keyword's, a Shopping product's, a region's and an
// audience's days, and clicks, are rows per entity per day, far more than
// a campaign's: they hold only the last recent_days days (90 unless the
// settings say otherwise, whatever the history start), so a table of an
// account with thousands of keywords stays under the row limit a sync
// stores, which a followed table read in full for the first time can't go
// over without pausing the whole connector. Days leaving that window
// leave the table at the next full read, as no delete (Table.Windowed).
//
// Columns added to tables that connections already synced (more) never cost
// them a table: a sync reads them where the table with them stays within its
// size limit (fits), and reads the table without them where Google refuses
// them or can't answer them (rows). Their values are then null.
//
// Some reports are served for less than 37 months, and read from their
// own floor (googleAdsTable.served): clicks (click_view, one day a query,
// which Google allows no other way) for 90 days, change events
// (change_event, at most googleAdsEventLimit a query) for 30. Their older
// days are kept as the daily tables keep theirs. A click's GCLID is
// stored only as its SHA-256 digest; a change event keeps no user's email
// and no resource as it was before or after. Budgets (campaign_budgets)
// are a snapshot a day: each read stores today's, keeping earlier days'.
//
// Plans that follow changes read each report table's last
// googleAdsRestatedDays again at every sync (ChangeReader, a cursor of the
// day each was last read), deleting those days first so a row whose
// metrics restated to zero leaves. Conversions may restate up to 90 days
// back: what lies past the re-read days waits for the daily reconcile.
// Syncs are at most hourly (MinInterval): Google refreshes core metrics
// hourly, and every call spends the Cloud project's shared daily quota.
var (
	_ ChangeReader  = (*googleAdsKind)(nil)
	_ IntervalFloor = (*googleAdsKind)(nil)
)

const (
	// googleAdsVersion is the API version read (released 2026-10, sunset
	// 2027-11): a field renamed in a later one is a query Google refuses.
	googleAdsVersion = "v26"
	// googleAdsScope reads every Google Ads object and report; what an
	// account shows depends on the credential's role in it.
	googleAdsScope = "https://www.googleapis.com/auth/adwords"
	// googleAdsMinInterval is the least time between two syncs.
	googleAdsMinInterval = time.Hour
	// googleAdsRestatedDays are the days a change read reads again.
	googleAdsRestatedDays = 30
	// googleAdsRetainedMonths are the months of daily data Google serves.
	googleAdsRetainedMonths = 37
	// googleAdsFloorMargin are days the floor keeps clear of Google's, for
	// accounts whose time zones are ahead of UTC.
	googleAdsFloorMargin = 2
	// googleAdsRecentDays are the days a recent table holds
	// (googleAdsTable.recent) unless the settings' recent_days say otherwise.
	googleAdsRecentDays = 90
	// googleAdsMinRecentDays and googleAdsMaxRecentDays bound recent_days:
	// Google serves 37 months, about 1,130 days.
	googleAdsMinRecentDays, googleAdsMaxRecentDays = 30, 1130
	// googleAdsEventFinest is the shortest range of change events a read
	// splits to: one that still reaches the limit fails its table.
	googleAdsEventFinest = time.Minute
	// googleAdsFollowedDays is how old a change cursor may grow before the
	// change read gives way to a full read.
	googleAdsFollowedDays = 90
	// googleAdsMaxCustomers is the most accounts a connector reads.
	googleAdsMaxCustomers = 50
	// googleAdsMaxAccessible caps the accounts a credential without a
	// login customer may reach for the kind to look through them.
	googleAdsMaxAccessible = 100
	// googleAdsFloorTries is how many later first days a full read tries
	// when Google refuses its first day as older than it serves.
	googleAdsFloorTries = 7
	// googleAdsErrorBytes bounds the body of an answer that failed.
	googleAdsErrorBytes = 1 << 20
	// googleAdsQuotaWait is when a spent quota that names no delay is tried again.
	googleAdsQuotaWait = 15 * time.Minute
)

// googleAdsEventLimit is the most change events one query returns:
// Google's LIMIT for change_event, which a range that reaches it splits.
// A variable so tests can reach it with few rows.
var googleAdsEventLimit = 10000

// googleAdsNow is the clock the kind reads its days from; tests pin it.
var googleAdsNow = time.Now

// googleAdsCustomerRE is a Google Ads customer ID once hyphens and spaces are gone.
var googleAdsCustomerRE = regexp.MustCompile(`^\d{10}$`)

// GoogleAdsSettings are a Google Ads connector's settings; the credential
// JSON is its secret.
type GoogleAdsSettings struct {
	// LoginCustomerID is the manager account the credential reaches the
	// accounts through, 10 digits, sent as login-customer-id; empty when
	// the credential is a user of each account.
	LoginCustomerID string `json:"login_customer_id,omitempty"`
	// CustomerIDs are the client accounts read, 10 digits each, sorted and
	// unique, at most googleAdsMaxCustomers; Discover fills them when empty.
	CustomerIDs []string `json:"customer_ids,omitempty"`
	// HistoryStart is the first day of daily data kept, YYYY-MM-DD; Prepare
	// stores two years before today (UTC) when it is empty, so it never slides.
	HistoryStart string `json:"history_start"`
	// RecentDays are the days a recent table holds, from
	// googleAdsMinRecentDays to googleAdsMaxRecentDays; 0 is
	// googleAdsRecentDays.
	RecentDays int `json:"recent_days,omitempty"`
}

// recentDays are the days s keeps of a recent table.
func (s GoogleAdsSettings) recentDays() int { return cmp.Or(s.RecentDays, googleAdsRecentDays) }

type googleAdsKind struct {
	// base is the Google Ads API's root; tokenURL is Google's token endpoint.
	base, tokenURL string
	http           *http.Client
	// fitted holds the googleAdsFit each connection's table was last counted as (fits).
	fitted sync.Map
}

func (k *googleAdsKind) Name() string        { return "google_ads" }
func (k *googleAdsKind) DisplayName() string { return "Google Ads" }

// googleAdsAuth is the credential a connector signs in with: a service
// account (googleAdsServiceAccount) or an OAuth client's refresh token
// (googleAdsUser).
type googleAdsAuth interface {
	tokenSource(ctx context.Context, tokenURL string) oauth2.TokenSource
	hint() string
}

// googleAdsServiceAccount signs its own assertions with its JSON key.
type googleAdsServiceAccount struct{ key googleKey }

func (a googleAdsServiceAccount) tokenSource(ctx context.Context, tokenURL string) oauth2.TokenSource {
	return (&jwt.Config{Email: a.key.ClientEmail, PrivateKey: []byte(a.key.PrivateKey), PrivateKeyID: a.key.PrivateKeyID,
		Scopes: []string{googleAdsScope}, TokenURL: tokenURL}).TokenSource(ctx)
}

// hint is the service account and the last four characters of its key id,
// as the BigQuery kind shows a key.
func (a googleAdsServiceAccount) hint() string {
	return a.key.ClientEmail + "…" + a.key.PrivateKeyID[max(0, len(a.key.PrivateKeyID)-4):]
}

// googleAdsUser is a person's grant to their own OAuth client: Google's
// authorized-user JSON, as gcloud writes it and the form builds it.
type googleAdsUser struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
}

func (u googleAdsUser) tokenSource(ctx context.Context, tokenURL string) oauth2.TokenSource {
	config := &oauth2.Config{ClientID: u.ClientID, ClientSecret: u.ClientSecret,
		Endpoint: oauth2.Endpoint{TokenURL: tokenURL, AuthStyle: oauth2.AuthStyleInParams}}
	return config.TokenSource(ctx, &oauth2.Token{RefreshToken: u.RefreshToken})
}

// hint names the OAuth client by the last four digits of its number (the
// part of the client ID before its first hyphen); never the refresh token.
func (u googleAdsUser) hint() string {
	number, _, _ := strings.Cut(u.ClientID, "-")
	return "OAuth client …" + number[max(0, len(number)-4):]
}

// parseGoogleAdsAuth reads the secret: a service account's JSON key with a
// PEM RSA key (parseGoogleKey), or authorized-user JSON with its client id,
// secret and refresh token. ok is false for anything else.
func parseGoogleAdsAuth(secret string) (googleAdsAuth, bool) {
	var probe struct {
		Type string `json:"type"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(secret)), &probe) != nil {
		return nil, false
	}
	switch probe.Type {
	case "service_account":
		key, ok := parseGoogleKey(secret)
		return googleAdsServiceAccount{key}, ok
	case "authorized_user":
		var u googleAdsUser
		_ = json.Unmarshal([]byte(strings.TrimSpace(secret)), &u) // it decoded above
		u.ClientID, u.ClientSecret, u.RefreshToken = strings.TrimSpace(u.ClientID), strings.TrimSpace(u.ClientSecret), strings.TrimSpace(u.RefreshToken)
		return u, u.ClientID != "" && u.ClientSecret != "" && u.RefreshToken != ""
	}
	return nil, false
}

const msgGoogleAdsCredential = "paste a service account's JSON key, or the OAuth client ID, client secret and refresh token (authorized-user JSON)"

// Prepare checks the credential's shape and the settings without dialing:
// customer IDs lose their hyphens and spaces, must be 10 digits, and are
// stored sorted, once each; an empty history start is two years before
// today. A start before Google's 37 months is allowed: Discover warns.
func (k *googleAdsKind) Prepare(src Source) (json.RawMessage, error) {
	if _, ok := parseGoogleAdsAuth(src.Secret); !ok {
		return nil, invalid(msgGoogleAdsCredential)
	}
	var s GoogleAdsSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its credential, its login customer ID, its account IDs, the first day of history to keep and the days of detailed reports to keep")
	}
	var err error
	if s.LoginCustomerID, err = googleAdsCustomerID(s.LoginCustomerID, true); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(s.CustomerIDs))
	for _, raw := range s.CustomerIDs {
		id, err := googleAdsCustomerID(raw, false)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	s.CustomerIDs = slices.Compact(ids)
	if len(s.CustomerIDs) > googleAdsMaxCustomers {
		return nil, invalid("choose at most %d Google Ads accounts", googleAdsMaxCustomers)
	}
	today := googleAdsDay(googleAdsNow())
	switch start, err := time.Parse(time.DateOnly, strings.TrimSpace(s.HistoryStart)); {
	case strings.TrimSpace(s.HistoryStart) == "":
		s.HistoryStart = today.AddDate(-2, 0, 0).Format(time.DateOnly)
	case err != nil:
		return nil, invalid("enter the first day of history as YYYY-MM-DD")
	case start.Year() < 2000 || start.After(today):
		return nil, invalid("the first day of history must be between 2000-01-01 and today")
	default:
		s.HistoryStart = start.Format(time.DateOnly)
	}
	switch {
	case s.RecentDays == googleAdsRecentDays:
		s.RecentDays = 0
	case s.RecentDays != 0 && (s.RecentDays < googleAdsMinRecentDays || s.RecentDays > googleAdsMaxRecentDays):
		return nil, invalid("keep between %d and %d days of the detailed reports", googleAdsMinRecentDays, googleAdsMaxRecentDays)
	}
	if len(s.CustomerIDs) == 0 {
		s.CustomerIDs = nil
	}
	return json.Marshal(s)
}

// googleAdsCustomerID is a customer ID as Google takes it: 10 digits,
// without the hyphens Google Ads shows. blank allows none.
func googleAdsCustomerID(raw string, blank bool) (string, error) {
	id := strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(raw))
	switch {
	case id == "" && blank:
		return "", nil
	case !googleAdsCustomerRE.MatchString(id):
		return "", invalid("a Google Ads customer ID is 10 digits, such as 123-456-7890: %q is not one", strings.TrimSpace(raw))
	}
	return id, nil
}

func (k *googleAdsKind) Hint(secret string) string {
	auth, ok := parseGoogleAdsAuth(secret)
	if !ok {
		return "…"
	}
	return auth.hint()
}

// MinInterval holds every connector to hourly syncs.
func (k *googleAdsKind) MinInterval(Source) time.Duration { return googleAdsMinInterval }

// googleAdsSettingsOf decodes prepared settings.
func googleAdsSettingsOf(raw json.RawMessage) (GoogleAdsSettings, time.Time, error) {
	var s GoogleAdsSettings
	if err := json.Unmarshal(orEmpty(raw), &s); err != nil {
		return s, time.Time{}, invalid("the Google Ads settings are not valid")
	}
	start, err := time.Parse(time.DateOnly, s.HistoryStart)
	if err != nil {
		return s, time.Time{}, invalid("the Google Ads settings have no first day of history; edit the connection and save it again")
	}
	return s, start, nil
}

// googleAdsDay is t's UTC day.
func googleAdsDay(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

// googleAdsFloor is the first day a read asks Google for: 37 months before
// today, plus googleAdsFloorMargin days.
func googleAdsFloor(today time.Time) time.Time {
	return today.AddDate(0, -googleAdsRetainedMonths, googleAdsFloorMargin)
}

// googleAdsValue is how a column's value is read from a result.
type googleAdsValue int

const (
	// googleAdsText is a string, null when absent.
	googleAdsText googleAdsValue = iota
	// googleAdsKey is a string that keys the row: absent fails the table's read.
	googleAdsKey
	// googleAdsKeyOrNone is a string that keys the row, "" when absent: a
	// row Google attributes to none (a Shopping row of no product) keys
	// apart from every named one, so it is kept and no row merges with it.
	googleAdsKeyOrNone
	// googleAdsInteger is an int64 (a string in JSON) or int32 (a number), null when absent.
	googleAdsInteger
	// googleAdsNumber is a double, null when absent.
	googleAdsNumber
	// googleAdsBoolean is false when absent, as proto3's JSON leaves false out.
	googleAdsBoolean
	// googleAdsFlag is a boolean Google may leave unset (proto3 optional), null when absent.
	googleAdsFlag
	// googleAdsCount is a metric's int64, 0 when absent.
	googleAdsCount
	// googleAdsAmount is a metric's double, 0 when absent.
	googleAdsAmount
	// googleAdsStrings is a repeated string, [] when absent.
	googleAdsStrings
	// googleAdsAssets are AdTextAssets' texts, [] when absent.
	googleAdsAssets
	// googleAdsResourceID is the id a resource name ends in (after its
	// last / and ~), "" when absent.
	googleAdsResourceID
	// googleAdsDate is a daily table's day: the field's first ten
	// characters, which must be one; absent fails the table's read.
	googleAdsDate
	// googleAdsName is what a resource name holds after its last /, a key:
	// absent fails the table's read.
	googleAdsName
	// googleAdsDigest is a string's SHA-256, in hex, a key: the string
	// itself is never stored, and absent fails the table's read.
	googleAdsDigest
	// googleAdsFieldMask is a FieldMask's paths, [] when absent.
	googleAdsFieldMask
)

// googleAdsColumn is a stored column and the GAQL field it is read from.
type googleAdsColumn struct {
	name, field string
	value       googleAdsValue
}

func (c googleAdsColumn) column() Column {
	switch c.value {
	case googleAdsText:
		return Column{Name: c.name, Type: "string", Nullable: true}
	case googleAdsKey, googleAdsKeyOrNone, googleAdsResourceID, googleAdsDate, googleAdsName, googleAdsDigest:
		return Column{Name: c.name, Type: "string"}
	case googleAdsInteger, googleAdsNumber:
		return Column{Name: c.name, Type: "number", Nullable: true}
	case googleAdsCount, googleAdsAmount:
		return Column{Name: c.name, Type: "number"}
	case googleAdsBoolean:
		return Column{Name: c.name, Type: "boolean"}
	case googleAdsFlag:
		return Column{Name: c.name, Type: "boolean", Nullable: true}
	}
	return Column{Name: c.name}
}

// googleAdsTable is one table: the GAQL resource it reads, a condition
// every query of it adds, its key and its columns after customer_id (and,
// for a daily table, date and month, which every daily table has). A
// recent table is a daily one holding only its last recent days
// (GoogleAdsSettings.recentDays).
type googleAdsTable struct {
	name, from, where string
	key               []string
	columns           []googleAdsColumn
	// more are columns added to a table connections already synced: read
	// where they fit (fits) and Google answers a query of them (rows).
	more          []googleAdsColumn
	daily, recent bool
	// dated is the field a daily table's day is read from (its first ten
	// characters): segments.date when empty.
	dated string
	// served are the days Google serves the table back, past which it is
	// read from no further (0: googleAdsRetainedMonths months).
	served int
	// restated are the days a change read reads again (0: googleAdsRestatedDays).
	restated int
	// eachDay reads one day a query (click_view takes a single day's filter).
	eachDay bool
	// events reads change_event: a range of its times a query, at most
	// googleAdsEventLimit rows each, split while a range reaches it.
	events bool
	// observed is a daily table of entities as they are: its date is the
	// UTC day a read observed them, and a read keeps the earlier days'.
	observed bool
}

// restatedDays are the days a change read of t reads again.
func (t googleAdsTable) restatedDays() int { return cmp.Or(t.restated, googleAdsRestatedDays) }

// floor is the first day a read of t asks Google for.
func (t googleAdsTable) floor(today time.Time) time.Time {
	if t.served > 0 {
		return today.AddDate(0, 0, -t.served+googleAdsFloorMargin)
	}
	return googleAdsFloor(today)
}

// googleAdsImpact is a message Google Ads selects only whole: a query that
// names a field inside it is refused, so its columns' fields are read from
// the message in the answer.
const googleAdsImpact = "recommendation.impact"

// googleAdsMetrics are the metrics of the campaign, ad group, ad and
// keyword days.
var googleAdsMetrics = []googleAdsColumn{
	{"impressions", "metrics.impressions", googleAdsCount}, {"clicks", "metrics.clicks", googleAdsCount},
	{"interactions", "metrics.interactions", googleAdsCount}, {"cost_micros", "metrics.cost_micros", googleAdsCount},
	{"conversions", "metrics.conversions", googleAdsAmount}, {"conversions_value", "metrics.conversions_value", googleAdsAmount},
	{"all_conversions", "metrics.all_conversions", googleAdsAmount}, {"all_conversions_value", "metrics.all_conversions_value", googleAdsAmount},
	{"view_through_conversions", "metrics.view_through_conversions", googleAdsCount},
}

// googleAdsShareMetrics are a campaign day's impression shares, null where Google
// sends none; it reports a share below 0.1 as 0.0999.
var googleAdsShareMetrics = []googleAdsColumn{
	{"search_impression_share", "metrics.search_impression_share", googleAdsNumber},
	{"search_top_impression_share", "metrics.search_top_impression_share", googleAdsNumber},
	{"search_absolute_top_impression_share", "metrics.search_absolute_top_impression_share", googleAdsNumber},
	{"search_budget_lost_impression_share", "metrics.search_budget_lost_impression_share", googleAdsNumber},
	{"search_rank_lost_impression_share", "metrics.search_rank_lost_impression_share", googleAdsNumber},
	{"content_impression_share", "metrics.content_impression_share", googleAdsNumber},
	{"content_budget_lost_impression_share", "metrics.content_budget_lost_impression_share", googleAdsNumber},
	{"content_rank_lost_impression_share", "metrics.content_rank_lost_impression_share", googleAdsNumber},
}

// googleAdsTermMetrics are the metrics of the search term and Shopping
// product days.
var googleAdsTermMetrics = []googleAdsColumn{
	{"impressions", "metrics.impressions", googleAdsCount}, {"clicks", "metrics.clicks", googleAdsCount},
	{"cost_micros", "metrics.cost_micros", googleAdsCount},
	{"conversions", "metrics.conversions", googleAdsAmount}, {"conversions_value", "metrics.conversions_value", googleAdsAmount},
}

// googleAdsTables are the tables in display order.
var googleAdsTables = []googleAdsTable{
	{name: "customers", from: "customer", key: []string{"customer_id"}, columns: []googleAdsColumn{
		{"name", "customer.descriptive_name", googleAdsText}, {"currency_code", "customer.currency_code", googleAdsText},
		{"time_zone", "customer.time_zone", googleAdsText}, {"manager", "customer.manager", googleAdsBoolean},
		{"test_account", "customer.test_account", googleAdsBoolean}, {"status", "customer.status", googleAdsText},
		{"auto_tagging_enabled", "customer.auto_tagging_enabled", googleAdsBoolean},
		// The login customer the account is read through; filled in by the kind.
		{"manager_id", "", googleAdsText},
		{"optimization_score", "customer.optimization_score", googleAdsNumber},
		{"tracking_url_template", "customer.tracking_url_template", googleAdsText},
		{"final_url_suffix", "customer.final_url_suffix", googleAdsText},
	}},
	{name: "campaigns", from: "campaign", key: []string{"campaign_id"}, columns: []googleAdsColumn{
		{"campaign_id", "campaign.id", googleAdsKey}, {"name", "campaign.name", googleAdsText},
		{"status", "campaign.status", googleAdsText}, {"serving_status", "campaign.serving_status", googleAdsText},
		{"primary_status", "campaign.primary_status", googleAdsText},
		{"channel_type", "campaign.advertising_channel_type", googleAdsText},
		{"channel_sub_type", "campaign.advertising_channel_sub_type", googleAdsText},
		{"bidding_strategy_type", "campaign.bidding_strategy_type", googleAdsText},
		{"start_date_time", "campaign.start_date_time", googleAdsText}, {"end_date_time", "campaign.end_date_time", googleAdsText},
		{"budget_id", "campaign.campaign_budget", googleAdsResourceID},
		{"budget_amount_micros", "campaign_budget.amount_micros", googleAdsInteger},
		// Its portfolio bidding strategy ("" for its own), and its own
		// strategy's targets.
		{"bidding_strategy_id", "campaign.bidding_strategy", googleAdsResourceID},
		{"target_cpa_micros", "campaign.target_cpa.target_cpa_micros", googleAdsInteger},
		{"target_roas", "campaign.target_roas.target_roas", googleAdsNumber},
		{"maximize_conversions_target_cpa_micros", "campaign.maximize_conversions.target_cpa_micros", googleAdsInteger},
		{"maximize_conversion_value_target_roas", "campaign.maximize_conversion_value.target_roas", googleAdsNumber},
		{"primary_status_reasons", "campaign.primary_status_reasons", googleAdsStrings},
		{"bidding_strategy_system_status", "campaign.bidding_strategy_system_status", googleAdsText},
		{"ad_serving_optimization_status", "campaign.ad_serving_optimization_status", googleAdsText},
		{"experiment_type", "campaign.experiment_type", googleAdsText},
		{"payment_mode", "campaign.payment_mode", googleAdsText},
		{"optimization_score", "campaign.optimization_score", googleAdsNumber},
		{"tracking_url_template", "campaign.tracking_url_template", googleAdsText},
		{"final_url_suffix", "campaign.final_url_suffix", googleAdsText},
		{"target_google_search", "campaign.network_settings.target_google_search", googleAdsFlag},
		{"target_search_network", "campaign.network_settings.target_search_network", googleAdsFlag},
		{"target_content_network", "campaign.network_settings.target_content_network", googleAdsFlag},
		{"target_partner_search_network", "campaign.network_settings.target_partner_search_network", googleAdsFlag},
	}, more: []googleAdsColumn{
		{"aca_migration_date_time", "campaign.aca_migration_date_time", googleAdsText},
		{"ai_max_setting_bundling_required", "campaign.ai_max_setting.bundling_required", googleAdsText},
		{"ai_max_setting_enable_ai_max", "campaign.ai_max_setting.enable_ai_max", googleAdsFlag},
		{"audience_setting_use_audience_grouped", "campaign.audience_setting.use_audience_grouped", googleAdsFlag},
		{"brand_guidelines_accent_color", "campaign.brand_guidelines.accent_color", googleAdsText},
		{"brand_guidelines_main_color", "campaign.brand_guidelines.main_color", googleAdsText},
		{"brand_guidelines_predefined_font_family", "campaign.brand_guidelines.predefined_font_family", googleAdsText},
		{"brand_guidelines_enabled", "campaign.brand_guidelines_enabled", googleAdsFlag},
		{"broad_match_migration_date_time", "campaign.broad_match_migration_date_time", googleAdsText},
		{"demand_gen_campaign_settings_upgraded_targeting", "campaign.demand_gen_campaign_settings.upgraded_targeting", googleAdsFlag},
		{"dynamic_search_ads_setting_domain_name", "campaign.dynamic_search_ads_setting.domain_name", googleAdsText},
		{"dynamic_search_ads_setting_language_code", "campaign.dynamic_search_ads_setting.language_code", googleAdsText},
		{"dynamic_search_ads_setting_use_supplied_urls_only", "campaign.dynamic_search_ads_setting.use_supplied_urls_only", googleAdsFlag},
		{"fixed_cpm_goal", "campaign.fixed_cpm.goal", googleAdsText},
		{"fixed_cpm_target_frequency_info_target_count", "campaign.fixed_cpm.target_frequency_info.target_count", googleAdsInteger},
		{"fixed_cpm_target_frequency_info_time_unit", "campaign.fixed_cpm.target_frequency_info.time_unit", googleAdsText},
		{"geo_target_type_setting_negative_geo_target_type", "campaign.geo_target_type_setting.negative_geo_target_type", googleAdsText},
		{"geo_target_type_setting_positive_geo_target_type", "campaign.geo_target_type_setting.positive_geo_target_type", googleAdsText},
		{"keyword_match_type", "campaign.keyword_match_type", googleAdsText},
		{"listing_type", "campaign.listing_type", googleAdsText},
		{"manual_cpc_enhanced_cpc_enabled", "campaign.manual_cpc.enhanced_cpc_enabled", googleAdsFlag},
		{"network_settings_target_google_tv_network", "campaign.network_settings.target_google_tv_network", googleAdsFlag},
		{"network_settings_target_youtube", "campaign.network_settings.target_youtube", googleAdsFlag},
		{"percent_cpc_cpc_bid_ceiling_micros", "campaign.percent_cpc.cpc_bid_ceiling_micros", googleAdsInteger},
		{"percent_cpc_enhanced_cpc_enabled", "campaign.percent_cpc.enhanced_cpc_enabled", googleAdsFlag},
		{"performance_max_upgrade_performance_max_campaign", "campaign.performance_max_upgrade.performance_max_campaign", googleAdsText},
		{"performance_max_upgrade_pre_upgrade_campaign", "campaign.performance_max_upgrade.pre_upgrade_campaign", googleAdsText},
		{"performance_max_upgrade_status", "campaign.performance_max_upgrade.status", googleAdsText},
		{"pmax_campaign_settings_brand_targeting_overrides_ignore_exclusions_for_shopping_ads", "campaign.pmax_campaign_settings.brand_targeting_overrides.ignore_exclusions_for_shopping_ads", googleAdsFlag},
		{"pmax_campaign_settings_local_services_enabled", "campaign.pmax_campaign_settings.local_services_enabled", googleAdsFlag},
		{"pmax_campaign_settings_local_services_pmax_campaign_settings_country_code", "campaign.pmax_campaign_settings.local_services_pmax_campaign_settings.country_code", googleAdsText},
		{"pmax_campaign_settings_local_services_pmax_campaign_settings_founding_year", "campaign.pmax_campaign_settings.local_services_pmax_campaign_settings.founding_year", googleAdsInteger},
		{"pmax_campaign_settings_local_services_pmax_campaign_settings_listing_id", "campaign.pmax_campaign_settings.local_services_pmax_campaign_settings.listing_id", googleAdsInteger},
		{"pmax_campaign_settings_local_services_pmax_campaign_settings_navigational_query_leads_enabled", "campaign.pmax_campaign_settings.local_services_pmax_campaign_settings.navigational_query_leads_enabled", googleAdsFlag},
		{"real_time_bidding_setting_opt_in", "campaign.real_time_bidding_setting.opt_in", googleAdsFlag},
		{"shopping_setting_campaign_priority", "campaign.shopping_setting.campaign_priority", googleAdsInteger},
		{"shopping_setting_disable_product_feed", "campaign.shopping_setting.disable_product_feed", googleAdsFlag},
		{"shopping_setting_enable_local", "campaign.shopping_setting.enable_local", googleAdsFlag},
		{"shopping_setting_feed_label", "campaign.shopping_setting.feed_label", googleAdsText},
		{"shopping_setting_ignore_brand_exclusion_in_shopping_ads", "campaign.shopping_setting.ignore_brand_exclusion_in_shopping_ads", googleAdsFlag},
		{"shopping_setting_merchant_id", "campaign.shopping_setting.merchant_id", googleAdsInteger},
		{"shopping_setting_use_vehicle_inventory", "campaign.shopping_setting.use_vehicle_inventory", googleAdsFlag},
		{"target_cpc_target_cpc_micros", "campaign.target_cpc.target_cpc_micros", googleAdsInteger},
		{"target_cpm_target_frequency_goal_target_count", "campaign.target_cpm.target_frequency_goal.target_count", googleAdsInteger},
		{"target_cpm_target_frequency_goal_time_unit", "campaign.target_cpm.target_frequency_goal.time_unit", googleAdsText},
		{"target_impression_share_cpc_bid_ceiling_micros", "campaign.target_impression_share.cpc_bid_ceiling_micros", googleAdsInteger},
		{"target_impression_share_location", "campaign.target_impression_share.location", googleAdsText},
		{"target_impression_share_location_fraction_micros", "campaign.target_impression_share.location_fraction_micros", googleAdsInteger},
		{"target_spend_cpc_bid_ceiling_micros", "campaign.target_spend.cpc_bid_ceiling_micros", googleAdsInteger},
		{"target_spend_target_spend_micros", "campaign.target_spend.target_spend_micros", googleAdsInteger},
		{"tracking_setting_tracking_url", "campaign.tracking_setting.tracking_url", googleAdsText},
		{"video_campaign_settings_booking_details_cancellation_date_time", "campaign.video_campaign_settings.booking_details.cancellation_date_time", googleAdsText},
		{"video_campaign_settings_booking_details_hold_expiration_date_time", "campaign.video_campaign_settings.booking_details.hold_expiration_date_time", googleAdsText},
		{"video_campaign_settings_booking_details_status", "campaign.video_campaign_settings.booking_details.status", googleAdsText},
		{"video_campaign_settings_reservation_ad_category_self_disclosure_alcohol", "campaign.video_campaign_settings.reservation_ad_category_self_disclosure.alcohol", googleAdsFlag},
		{"video_campaign_settings_reservation_ad_category_self_disclosure_gambling", "campaign.video_campaign_settings.reservation_ad_category_self_disclosure.gambling", googleAdsFlag},
		{"video_campaign_settings_reservation_ad_category_self_disclosure_politics", "campaign.video_campaign_settings.reservation_ad_category_self_disclosure.politics", googleAdsFlag},
		{"video_campaign_settings_video_ad_format_control_format_restriction", "campaign.video_campaign_settings.video_ad_format_control.format_restriction", googleAdsText},
		{"video_campaign_settings_video_ad_format_control_non_skippable_in_stream_restrictions_max_duration", "campaign.video_campaign_settings.video_ad_format_control.non_skippable_in_stream_restrictions.max_duration", googleAdsText},
		{"video_campaign_settings_video_ad_format_control_non_skippable_in_stream_restrictions_min_duration", "campaign.video_campaign_settings.video_ad_format_control.non_skippable_in_stream_restrictions.min_duration", googleAdsText},
		{"video_campaign_settings_video_ad_inventory_control_allow_in_feed", "campaign.video_campaign_settings.video_ad_inventory_control.allow_in_feed", googleAdsFlag},
		{"video_campaign_settings_video_ad_inventory_control_allow_in_stream", "campaign.video_campaign_settings.video_ad_inventory_control.allow_in_stream", googleAdsFlag},
		{"video_campaign_settings_video_ad_inventory_control_allow_non_skippable_in_stream", "campaign.video_campaign_settings.video_ad_inventory_control.allow_non_skippable_in_stream", googleAdsFlag},
		{"video_campaign_settings_video_ad_inventory_control_allow_shorts", "campaign.video_campaign_settings.video_ad_inventory_control.allow_shorts", googleAdsFlag},
		{"video_campaign_settings_video_ad_sequence_minimum_duration", "campaign.video_campaign_settings.video_ad_sequence.minimum_duration", googleAdsText},
		{"view_through_conversion_optimization_enabled", "campaign.view_through_conversion_optimization_enabled", googleAdsFlag},
	}},
	{name: "ad_groups", from: "ad_group", key: []string{"ad_group_id"}, columns: []googleAdsColumn{
		{"ad_group_id", "ad_group.id", googleAdsKey}, {"campaign_id", "campaign.id", googleAdsKey},
		{"name", "ad_group.name", googleAdsText}, {"status", "ad_group.status", googleAdsText}, {"type", "ad_group.type", googleAdsText},
		{"cpc_bid_micros", "ad_group.cpc_bid_micros", googleAdsInteger},
		{"primary_status", "ad_group.primary_status", googleAdsText},
		{"primary_status_reasons", "ad_group.primary_status_reasons", googleAdsStrings},
		{"ad_rotation_mode", "ad_group.ad_rotation_mode", googleAdsText},
		{"target_cpa_micros", "ad_group.target_cpa_micros", googleAdsInteger},
		{"target_roas", "ad_group.target_roas", googleAdsNumber},
		{"effective_target_cpa_micros", "ad_group.effective_target_cpa_micros", googleAdsInteger},
		{"effective_target_roas", "ad_group.effective_target_roas", googleAdsNumber},
		{"tracking_url_template", "ad_group.tracking_url_template", googleAdsText},
		{"final_url_suffix", "ad_group.final_url_suffix", googleAdsText},
	}, more: []googleAdsColumn{
		{"ai_max_ad_group_setting_disable_search_term_matching", "ad_group.ai_max_ad_group_setting.disable_search_term_matching", googleAdsFlag},
		{"audience_setting_use_audience_grouped", "ad_group.audience_setting.use_audience_grouped", googleAdsFlag},
		{"cpm_bid_micros", "ad_group.cpm_bid_micros", googleAdsInteger},
		{"cpv_bid_micros", "ad_group.cpv_bid_micros", googleAdsInteger},
		{"demand_gen_ad_group_settings_channel_controls_channel_config", "ad_group.demand_gen_ad_group_settings.channel_controls.channel_config", googleAdsText},
		{"demand_gen_ad_group_settings_channel_controls_channel_strategy", "ad_group.demand_gen_ad_group_settings.channel_controls.channel_strategy", googleAdsText},
		{"demand_gen_ad_group_settings_channel_controls_selected_channels_discover", "ad_group.demand_gen_ad_group_settings.channel_controls.selected_channels.discover", googleAdsFlag},
		{"demand_gen_ad_group_settings_channel_controls_selected_channels_display", "ad_group.demand_gen_ad_group_settings.channel_controls.selected_channels.display", googleAdsFlag},
		{"demand_gen_ad_group_settings_channel_controls_selected_channels_gmail", "ad_group.demand_gen_ad_group_settings.channel_controls.selected_channels.gmail", googleAdsFlag},
		{"demand_gen_ad_group_settings_channel_controls_selected_channels_maps", "ad_group.demand_gen_ad_group_settings.channel_controls.selected_channels.maps", googleAdsFlag},
		{"demand_gen_ad_group_settings_channel_controls_selected_channels_youtube_in_feed", "ad_group.demand_gen_ad_group_settings.channel_controls.selected_channels.youtube_in_feed", googleAdsFlag},
		{"demand_gen_ad_group_settings_channel_controls_selected_channels_youtube_in_stream", "ad_group.demand_gen_ad_group_settings.channel_controls.selected_channels.youtube_in_stream", googleAdsFlag},
		{"demand_gen_ad_group_settings_channel_controls_selected_channels_youtube_shorts", "ad_group.demand_gen_ad_group_settings.channel_controls.selected_channels.youtube_shorts", googleAdsFlag},
		{"display_custom_bid_dimension", "ad_group.display_custom_bid_dimension", googleAdsText},
		{"effective_cpc_bid_micros", "ad_group.effective_cpc_bid_micros", googleAdsInteger},
		{"effective_target_cpa_source", "ad_group.effective_target_cpa_source", googleAdsText},
		{"effective_target_cpc", "ad_group.effective_target_cpc", googleAdsInteger},
		{"effective_target_cpc_source", "ad_group.effective_target_cpc_source", googleAdsText},
		{"effective_target_roas_source", "ad_group.effective_target_roas_source", googleAdsText},
		{"exclude_demographic_expansion", "ad_group.exclude_demographic_expansion", googleAdsFlag},
		{"fixed_cpm_micros", "ad_group.fixed_cpm_micros", googleAdsInteger},
		{"optimized_targeting_enabled", "ad_group.optimized_targeting_enabled", googleAdsFlag},
		{"percent_cpc_bid_micros", "ad_group.percent_cpc_bid_micros", googleAdsInteger},
		{"target_cpc_micros", "ad_group.target_cpc_micros", googleAdsInteger},
		{"target_cpm_micros", "ad_group.target_cpm_micros", googleAdsInteger},
		{"target_cpv_micros", "ad_group.target_cpv_micros", googleAdsInteger},
		{"video_ad_group_settings_video_ad_sequence_step_id", "ad_group.video_ad_group_settings.video_ad_sequence.step_id", googleAdsInteger},
	}},
	// Performance Max's asset groups, which its campaigns have in place of
	// ad groups.
	{name: "asset_groups", from: "asset_group", key: []string{"asset_group_id"}, columns: []googleAdsColumn{
		{"asset_group_id", "asset_group.id", googleAdsKey}, {"campaign_id", "campaign.id", googleAdsKey},
		{"name", "asset_group.name", googleAdsText}, {"status", "asset_group.status", googleAdsText},
		{"primary_status", "asset_group.primary_status", googleAdsText}, {"ad_strength", "asset_group.ad_strength", googleAdsText},
		{"final_urls", "asset_group.final_urls", googleAdsStrings},
	}, more: []googleAdsColumn{
		{"final_url_suffix", "asset_group.final_url_suffix", googleAdsText},
		{"path1", "asset_group.path1", googleAdsText},
		{"path2", "asset_group.path2", googleAdsText},
		{"tracking_url_template", "asset_group.tracking_url_template", googleAdsText},
	}},
	{name: "ads", from: "ad_group_ad", key: []string{"ad_group_id", "ad_id"}, columns: []googleAdsColumn{
		{"ad_group_id", "ad_group.id", googleAdsKey}, {"ad_id", "ad_group_ad.ad.id", googleAdsKey},
		{"campaign_id", "campaign.id", googleAdsKey}, {"type", "ad_group_ad.ad.type", googleAdsText},
		{"name", "ad_group_ad.ad.name", googleAdsText}, {"status", "ad_group_ad.status", googleAdsText},
		{"ad_strength", "ad_group_ad.ad_strength", googleAdsText},
		{"approval_status", "ad_group_ad.policy_summary.approval_status", googleAdsText},
		{"final_urls", "ad_group_ad.ad.final_urls", googleAdsStrings},
		{"headlines", "ad_group_ad.ad.responsive_search_ad.headlines", googleAdsAssets},
		{"descriptions", "ad_group_ad.ad.responsive_search_ad.descriptions", googleAdsAssets},
		{"primary_status", "ad_group_ad.primary_status", googleAdsText},
		{"primary_status_reasons", "ad_group_ad.primary_status_reasons", googleAdsStrings},
	}, more: []googleAdsColumn{
		{"end_date_time", "ad_group_ad.end_date_time", googleAdsText},
		{"start_date_time", "ad_group_ad.start_date_time", googleAdsText},
	}},
	{name: "keywords", from: "ad_group_criterion", where: "ad_group_criterion.type = 'KEYWORD'", key: []string{"ad_group_id", "criterion_id"},
		columns: []googleAdsColumn{
			{"ad_group_id", "ad_group.id", googleAdsKey}, {"criterion_id", "ad_group_criterion.criterion_id", googleAdsKey},
			{"campaign_id", "campaign.id", googleAdsKey}, {"text", "ad_group_criterion.keyword.text", googleAdsText},
			{"match_type", "ad_group_criterion.keyword.match_type", googleAdsText}, {"status", "ad_group_criterion.status", googleAdsText},
			{"negative", "ad_group_criterion.negative", googleAdsBoolean},
			{"cpc_bid_micros", "ad_group_criterion.cpc_bid_micros", googleAdsInteger},
			{"quality_score", "ad_group_criterion.quality_info.quality_score", googleAdsInteger},
			{"system_serving_status", "ad_group_criterion.system_serving_status", googleAdsText},
			{"approval_status", "ad_group_criterion.approval_status", googleAdsText},
			{"disapproval_reasons", "ad_group_criterion.disapproval_reasons", googleAdsStrings},
			{"primary_status", "ad_group_criterion.primary_status", googleAdsText},
			{"primary_status_reasons", "ad_group_criterion.primary_status_reasons", googleAdsStrings},
			{"bid_modifier", "ad_group_criterion.bid_modifier", googleAdsNumber},
			{"effective_cpc_bid_micros", "ad_group_criterion.effective_cpc_bid_micros", googleAdsInteger},
			{"final_urls", "ad_group_criterion.final_urls", googleAdsStrings},
		}, more: []googleAdsColumn{
			{"cpm_bid_micros", "ad_group_criterion.cpm_bid_micros", googleAdsInteger},
			{"cpv_bid_micros", "ad_group_criterion.cpv_bid_micros", googleAdsInteger},
			{"display_name", "ad_group_criterion.display_name", googleAdsText},
			{"effective_cpc_bid_source", "ad_group_criterion.effective_cpc_bid_source", googleAdsText},
			{"effective_cpm_bid_micros", "ad_group_criterion.effective_cpm_bid_micros", googleAdsInteger},
			{"effective_cpm_bid_source", "ad_group_criterion.effective_cpm_bid_source", googleAdsText},
			{"effective_cpv_bid_micros", "ad_group_criterion.effective_cpv_bid_micros", googleAdsInteger},
			{"effective_cpv_bid_source", "ad_group_criterion.effective_cpv_bid_source", googleAdsText},
			{"effective_percent_cpc_bid_micros", "ad_group_criterion.effective_percent_cpc_bid_micros", googleAdsInteger},
			{"effective_percent_cpc_bid_source", "ad_group_criterion.effective_percent_cpc_bid_source", googleAdsText},
			{"final_url_suffix", "ad_group_criterion.final_url_suffix", googleAdsText},
			{"percent_cpc_bid_micros", "ad_group_criterion.percent_cpc_bid_micros", googleAdsInteger},
			{"position_estimates_estimated_add_clicks_at_first_position_cpc", "ad_group_criterion.position_estimates.estimated_add_clicks_at_first_position_cpc", googleAdsInteger},
			{"position_estimates_estimated_add_cost_at_first_position_cpc", "ad_group_criterion.position_estimates.estimated_add_cost_at_first_position_cpc", googleAdsInteger},
			{"position_estimates_first_page_cpc_micros", "ad_group_criterion.position_estimates.first_page_cpc_micros", googleAdsInteger},
			{"position_estimates_first_position_cpc_micros", "ad_group_criterion.position_estimates.first_position_cpc_micros", googleAdsInteger},
			{"position_estimates_top_of_page_cpc_micros", "ad_group_criterion.position_estimates.top_of_page_cpc_micros", googleAdsInteger},
			{"tracking_url_template", "ad_group_criterion.tracking_url_template", googleAdsText},
		}},
	{name: "conversion_actions", from: "conversion_action", key: []string{"conversion_action_id"}, columns: []googleAdsColumn{
		{"conversion_action_id", "conversion_action.id", googleAdsKey}, {"name", "conversion_action.name", googleAdsText},
		{"category", "conversion_action.category", googleAdsText}, {"type", "conversion_action.type", googleAdsText},
		{"status", "conversion_action.status", googleAdsText},
		{"primary_for_goal", "conversion_action.primary_for_goal", googleAdsBoolean},
		{"counting_type", "conversion_action.counting_type", googleAdsText},
		{"click_through_lookback_window_days", "conversion_action.click_through_lookback_window_days", googleAdsInteger},
		{"default_value", "conversion_action.value_settings.default_value", googleAdsNumber},
	}, more: []googleAdsColumn{
		{"include_in_conversions_metric", "conversion_action.include_in_conversions_metric", googleAdsFlag},
		{"attribution_model", "conversion_action.attribution_model_settings.attribution_model", googleAdsText},
		{"view_through_lookback_window_days", "conversion_action.view_through_lookback_window_days", googleAdsInteger},
		{"google_analytics_4_settings_event_name", "conversion_action.google_analytics_4_settings.event_name", googleAdsText},
		{"google_analytics_4_settings_property_id", "conversion_action.google_analytics_4_settings.property_id", googleAdsInteger},
		{"google_analytics_4_settings_property_name", "conversion_action.google_analytics_4_settings.property_name", googleAdsText},
		{"origin", "conversion_action.origin", googleAdsText},
		{"phone_call_duration_seconds", "conversion_action.phone_call_duration_seconds", googleAdsInteger},
	}},
	// The account's labels, then the campaigns, ad groups, ads and keywords
	// each tags, the label named by its resource (a manager's label the
	// account uses has the manager's, and isn't among the account's own).
	{name: "labels", from: "label", key: []string{"label_id"}, columns: []googleAdsColumn{
		{"label_id", "label.id", googleAdsKey}, {"name", "label.name", googleAdsText}, {"status", "label.status", googleAdsText},
		{"description", "label.text_label.description", googleAdsText},
		{"background_color", "label.text_label.background_color", googleAdsText},
	}},
	{name: "campaign_labels", from: "campaign_label", key: []string{"campaign_id", "label_id"}, columns: []googleAdsColumn{
		{"campaign_id", "campaign.id", googleAdsKey}, {"label_id", "campaign_label.label", googleAdsResourceID},
	}},
	{name: "ad_group_labels", from: "ad_group_label", key: []string{"ad_group_id", "label_id"}, columns: []googleAdsColumn{
		{"ad_group_id", "ad_group.id", googleAdsKey}, {"label_id", "ad_group_label.label", googleAdsResourceID},
	}},
	{name: "ad_labels", from: "ad_group_ad_label", key: []string{"ad_group_id", "ad_id", "label_id"}, columns: []googleAdsColumn{
		{"ad_group_id", "ad_group.id", googleAdsKey}, {"ad_id", "ad_group_ad.ad.id", googleAdsKey},
		{"label_id", "ad_group_ad_label.label", googleAdsResourceID},
	}},
	{name: "keyword_labels", from: "ad_group_criterion_label", where: "ad_group_criterion.type = 'KEYWORD'",
		key: []string{"ad_group_id", "criterion_id", "label_id"}, columns: []googleAdsColumn{
			{"ad_group_id", "ad_group.id", googleAdsKey}, {"criterion_id", "ad_group_criterion.criterion_id", googleAdsKey},
			{"label_id", "ad_group_criterion_label.label", googleAdsResourceID},
		}},
	// The account's assets (texts, images, videos, sitelinks), then each
	// campaign's, under each field it serves in.
	{name: "assets", from: "asset", key: []string{"asset_id"}, columns: []googleAdsColumn{
		{"asset_id", "asset.id", googleAdsKey}, {"name", "asset.name", googleAdsText}, {"type", "asset.type", googleAdsText},
		{"text", "asset.text_asset.text", googleAdsText}, {"final_urls", "asset.final_urls", googleAdsStrings},
		{"image_url", "asset.image_asset.full_size.url", googleAdsText},
		{"youtube_video_id", "asset.youtube_video_asset.youtube_video_id", googleAdsText},
	}, more: []googleAdsColumn{
		{"call_asset_call_conversion_action", "asset.call_asset.call_conversion_action", googleAdsText},
		{"call_asset_call_conversion_reporting_state", "asset.call_asset.call_conversion_reporting_state", googleAdsText},
		{"call_asset_country_code", "asset.call_asset.country_code", googleAdsText},
		{"call_to_action_asset_call_to_action", "asset.call_to_action_asset.call_to_action", googleAdsText},
		{"callout_asset_callout_text", "asset.callout_asset.callout_text", googleAdsText},
		{"callout_asset_end_date", "asset.callout_asset.end_date", googleAdsText},
		{"callout_asset_start_date", "asset.callout_asset.start_date", googleAdsText},
		{"demand_gen_carousel_card_asset_call_to_action_text", "asset.demand_gen_carousel_card_asset.call_to_action_text", googleAdsText},
		{"demand_gen_carousel_card_asset_headline", "asset.demand_gen_carousel_card_asset.headline", googleAdsText},
		{"demand_gen_carousel_card_asset_marketing_image_asset", "asset.demand_gen_carousel_card_asset.marketing_image_asset", googleAdsText},
		{"demand_gen_carousel_card_asset_portrait_marketing_image_asset", "asset.demand_gen_carousel_card_asset.portrait_marketing_image_asset", googleAdsText},
		{"demand_gen_carousel_card_asset_square_marketing_image_asset", "asset.demand_gen_carousel_card_asset.square_marketing_image_asset", googleAdsText},
		{"final_url_suffix", "asset.final_url_suffix", googleAdsText},
		{"lead_form_asset_background_image_asset", "asset.lead_form_asset.background_image_asset", googleAdsText},
		{"lead_form_asset_business_name", "asset.lead_form_asset.business_name", googleAdsText},
		{"lead_form_asset_call_to_action_description", "asset.lead_form_asset.call_to_action_description", googleAdsText},
		{"lead_form_asset_call_to_action_type", "asset.lead_form_asset.call_to_action_type", googleAdsText},
		{"lead_form_asset_custom_disclosure", "asset.lead_form_asset.custom_disclosure", googleAdsText},
		{"lead_form_asset_description", "asset.lead_form_asset.description", googleAdsText},
		{"lead_form_asset_desired_intent", "asset.lead_form_asset.desired_intent", googleAdsText},
		{"lead_form_asset_headline", "asset.lead_form_asset.headline", googleAdsText},
		{"lead_form_asset_post_submit_call_to_action_type", "asset.lead_form_asset.post_submit_call_to_action_type", googleAdsText},
		{"lead_form_asset_post_submit_description", "asset.lead_form_asset.post_submit_description", googleAdsText},
		{"lead_form_asset_post_submit_headline", "asset.lead_form_asset.post_submit_headline", googleAdsText},
		{"lead_form_asset_privacy_policy_url", "asset.lead_form_asset.privacy_policy_url", googleAdsText},
		{"location_asset_location_ownership_type", "asset.location_asset.location_ownership_type", googleAdsText},
		{"location_asset_place_id", "asset.location_asset.place_id", googleAdsText},
		{"orientation", "asset.orientation", googleAdsText},
		{"page_feed_asset_page_url", "asset.page_feed_asset.page_url", googleAdsText},
		{"policy_summary_approval_status", "asset.policy_summary.approval_status", googleAdsText},
		{"policy_summary_review_status", "asset.policy_summary.review_status", googleAdsText},
		{"price_asset_language_code", "asset.price_asset.language_code", googleAdsText},
		{"price_asset_price_qualifier", "asset.price_asset.price_qualifier", googleAdsText},
		{"price_asset_type", "asset.price_asset.type", googleAdsText},
		{"promotion_asset_discount_modifier", "asset.promotion_asset.discount_modifier", googleAdsText},
		{"promotion_asset_end_date", "asset.promotion_asset.end_date", googleAdsText},
		{"promotion_asset_external_redeem_info_code_source", "asset.promotion_asset.external_redeem_info.code_source", googleAdsText},
		{"promotion_asset_external_redeem_info_code_type", "asset.promotion_asset.external_redeem_info.code_type", googleAdsText},
		{"promotion_asset_external_redeem_info_partner_promotion_id_int_value", "asset.promotion_asset.external_redeem_info.partner_promotion_id.int_value", googleAdsInteger},
		{"promotion_asset_external_redeem_info_partner_promotion_id_string_value", "asset.promotion_asset.external_redeem_info.partner_promotion_id.string_value", googleAdsText},
		{"promotion_asset_language_code", "asset.promotion_asset.language_code", googleAdsText},
		{"promotion_asset_money_amount_off_amount_micros", "asset.promotion_asset.money_amount_off.amount_micros", googleAdsInteger},
		{"promotion_asset_money_amount_off_currency_code", "asset.promotion_asset.money_amount_off.currency_code", googleAdsText},
		{"promotion_asset_occasion", "asset.promotion_asset.occasion", googleAdsText},
		{"promotion_asset_orders_over_amount_amount_micros", "asset.promotion_asset.orders_over_amount.amount_micros", googleAdsInteger},
		{"promotion_asset_orders_over_amount_currency_code", "asset.promotion_asset.orders_over_amount.currency_code", googleAdsText},
		{"promotion_asset_percent_off", "asset.promotion_asset.percent_off", googleAdsInteger},
		{"promotion_asset_promotion_barcode_info_barcode_content", "asset.promotion_asset.promotion_barcode_info.barcode_content", googleAdsText},
		{"promotion_asset_promotion_barcode_info_type", "asset.promotion_asset.promotion_barcode_info.type", googleAdsText},
		{"promotion_asset_promotion_code", "asset.promotion_asset.promotion_code", googleAdsText},
		{"promotion_asset_promotion_qr_code_info_qr_code_content", "asset.promotion_asset.promotion_qr_code_info.qr_code_content", googleAdsText},
		{"promotion_asset_promotion_target", "asset.promotion_asset.promotion_target", googleAdsText},
		{"promotion_asset_redemption_end_date", "asset.promotion_asset.redemption_end_date", googleAdsText},
		{"promotion_asset_redemption_start_date", "asset.promotion_asset.redemption_start_date", googleAdsText},
		{"promotion_asset_start_date", "asset.promotion_asset.start_date", googleAdsText},
		{"promotion_asset_terms_and_conditions_text", "asset.promotion_asset.terms_and_conditions_text", googleAdsText},
		{"promotion_asset_terms_and_conditions_uri", "asset.promotion_asset.terms_and_conditions_uri", googleAdsText},
		{"sitelink_asset_description1", "asset.sitelink_asset.description1", googleAdsText},
		{"sitelink_asset_description2", "asset.sitelink_asset.description2", googleAdsText},
		{"sitelink_asset_end_date", "asset.sitelink_asset.end_date", googleAdsText},
		{"sitelink_asset_link_text", "asset.sitelink_asset.link_text", googleAdsText},
		{"sitelink_asset_start_date", "asset.sitelink_asset.start_date", googleAdsText},
		{"source", "asset.source", googleAdsText},
		{"structured_snippet_asset_header", "asset.structured_snippet_asset.header", googleAdsText},
		{"synthetic_content_info_advertiser_attestation_source", "asset.synthetic_content_info.advertiser_attestation.source", googleAdsText},
		{"synthetic_content_info_advertiser_attestation_status", "asset.synthetic_content_info.advertiser_attestation.status", googleAdsText},
		{"synthetic_content_info_system_attestation_source", "asset.synthetic_content_info.system_attestation.source", googleAdsText},
		{"synthetic_content_info_system_attestation_status", "asset.synthetic_content_info.system_attestation.status", googleAdsText},
		{"tracking_url_template", "asset.tracking_url_template", googleAdsText},
	}},
	{name: "campaign_assets", from: "campaign_asset", key: []string{"campaign_id", "asset_id", "field_type"}, columns: []googleAdsColumn{
		{"campaign_id", "campaign.id", googleAdsKey}, {"asset_id", "campaign_asset.asset", googleAdsResourceID},
		{"field_type", "campaign_asset.field_type", googleAdsKey}, {"status", "campaign_asset.status", googleAdsText},
	}, more: []googleAdsColumn{
		{"primary_status", "campaign_asset.primary_status", googleAdsText},
		{"source", "campaign_asset.source", googleAdsText},
	}},
	// Portfolio bidding strategies, which campaigns share
	// (campaigns.bidding_strategy_id), with their targets.
	{name: "bidding_strategies", from: "bidding_strategy", key: []string{"bidding_strategy_id"}, columns: []googleAdsColumn{
		{"bidding_strategy_id", "bidding_strategy.id", googleAdsKey}, {"name", "bidding_strategy.name", googleAdsText},
		{"type", "bidding_strategy.type", googleAdsText}, {"status", "bidding_strategy.status", googleAdsText},
		{"campaign_count", "bidding_strategy.campaign_count", googleAdsInteger},
		{"target_cpa_micros", "bidding_strategy.target_cpa.target_cpa_micros", googleAdsInteger},
		{"target_roas", "bidding_strategy.target_roas.target_roas", googleAdsNumber},
		{"maximize_conversions_target_cpa_micros", "bidding_strategy.maximize_conversions.target_cpa_micros", googleAdsInteger},
		{"maximize_conversion_value_target_roas", "bidding_strategy.maximize_conversion_value.target_roas", googleAdsNumber},
	}, more: []googleAdsColumn{
		{"aligned_campaign_budget_id", "bidding_strategy.aligned_campaign_budget_id", googleAdsInteger},
		{"currency_code", "bidding_strategy.currency_code", googleAdsText},
		{"effective_currency_code", "bidding_strategy.effective_currency_code", googleAdsText},
		{"non_removed_campaign_count", "bidding_strategy.non_removed_campaign_count", googleAdsInteger},
		{"target_impression_share_cpc_bid_ceiling_micros", "bidding_strategy.target_impression_share.cpc_bid_ceiling_micros", googleAdsInteger},
		{"target_impression_share_location", "bidding_strategy.target_impression_share.location", googleAdsText},
		{"target_impression_share_location_fraction_micros", "bidding_strategy.target_impression_share.location_fraction_micros", googleAdsInteger},
		{"target_spend_cpc_bid_ceiling_micros", "bidding_strategy.target_spend.cpc_bid_ceiling_micros", googleAdsInteger},
		{"target_spend_target_spend_micros", "bidding_strategy.target_spend.target_spend_micros", googleAdsInteger},
	}},
	// The audiences campaigns target or exclude (user lists, interests,
	// custom and combined audiences), whose days campaign_audience_daily holds.
	{name: "campaign_audiences", from: "campaign_criterion",
		where: "campaign_criterion.type IN ('USER_LIST', 'USER_INTEREST', 'CUSTOM_AUDIENCE', 'COMBINED_AUDIENCE', 'AUDIENCE')",
		key:   []string{"campaign_id", "criterion_id"}, columns: []googleAdsColumn{
			{"campaign_id", "campaign.id", googleAdsKey}, {"criterion_id", "campaign_criterion.criterion_id", googleAdsKey},
			{"type", "campaign_criterion.type", googleAdsText}, {"display_name", "campaign_criterion.display_name", googleAdsText},
			{"status", "campaign_criterion.status", googleAdsText}, {"negative", "campaign_criterion.negative", googleAdsBoolean},
			{"bid_modifier", "campaign_criterion.bid_modifier", googleAdsNumber},
		}, more: []googleAdsColumn{
			{"combined_audience_combined_audience", "campaign_criterion.combined_audience.combined_audience", googleAdsText},
			{"custom_audience_custom_audience", "campaign_criterion.custom_audience.custom_audience", googleAdsText},
			{"user_interest_user_interest_category", "campaign_criterion.user_interest.user_interest_category", googleAdsText},
			{"user_list_user_list", "campaign_criterion.user_list.user_list", googleAdsText},
		}},
	// Google's recommendations as they stand, with what each is expected
	// to change (googleAdsImpact).
	{name: "recommendations", from: "recommendation", key: []string{"recommendation_id"}, columns: []googleAdsColumn{
		{"recommendation_id", "recommendation.resource_name", googleAdsName}, {"type", "recommendation.type", googleAdsText},
		{"campaign_id", "recommendation.campaign", googleAdsResourceID}, {"ad_group_id", "recommendation.ad_group", googleAdsResourceID},
		{"dismissed", "recommendation.dismissed", googleAdsBoolean},
		{"base_impressions", "recommendation.impact.base_metrics.impressions", googleAdsNumber},
		{"potential_impressions", "recommendation.impact.potential_metrics.impressions", googleAdsNumber},
		{"base_clicks", "recommendation.impact.base_metrics.clicks", googleAdsNumber},
		{"potential_clicks", "recommendation.impact.potential_metrics.clicks", googleAdsNumber},
		{"base_cost_micros", "recommendation.impact.base_metrics.cost_micros", googleAdsInteger},
		{"potential_cost_micros", "recommendation.impact.potential_metrics.cost_micros", googleAdsInteger},
		{"base_conversions", "recommendation.impact.base_metrics.conversions", googleAdsNumber},
		{"potential_conversions", "recommendation.impact.potential_metrics.conversions", googleAdsNumber},
		{"base_conversions_value", "recommendation.impact.base_metrics.conversions_value", googleAdsNumber},
		{"potential_conversions_value", "recommendation.impact.potential_metrics.conversions_value", googleAdsNumber},
	}},
	// The budgets as each day's read found them: date is that UTC day, so
	// a change of a budget shows from the first day a read found it.
	{name: "campaign_budgets", from: "campaign_budget", key: []string{"budget_id", "date"}, daily: true, observed: true,
		columns: []googleAdsColumn{
			{"budget_id", "campaign_budget.id", googleAdsKey}, {"name", "campaign_budget.name", googleAdsText},
			{"amount_micros", "campaign_budget.amount_micros", googleAdsInteger},
			{"total_amount_micros", "campaign_budget.total_amount_micros", googleAdsInteger},
			{"delivery_method", "campaign_budget.delivery_method", googleAdsText}, {"period", "campaign_budget.period", googleAdsText},
			{"explicitly_shared", "campaign_budget.explicitly_shared", googleAdsBoolean},
			{"status", "campaign_budget.status", googleAdsText}, {"type", "campaign_budget.type", googleAdsText},
			{"reference_count", "campaign_budget.reference_count", googleAdsInteger},
		}, more: []googleAdsColumn{
			{"has_recommended_budget", "campaign_budget.has_recommended_budget", googleAdsFlag},
			{"recommended_budget_amount_micros", "campaign_budget.recommended_budget_amount_micros", googleAdsInteger},
			{"recommended_budget_estimated_change_weekly_clicks", "campaign_budget.recommended_budget_estimated_change_weekly_clicks", googleAdsInteger},
			{"recommended_budget_estimated_change_weekly_cost_micros", "campaign_budget.recommended_budget_estimated_change_weekly_cost_micros", googleAdsInteger},
			{"aligned_bidding_strategy_id", "campaign_budget.aligned_bidding_strategy_id", googleAdsInteger},
			{"budget_network_eligibility_eligible", "campaign_budget.budget_network_eligibility.eligible", googleAdsFlag},
			{"recommended_budget_estimated_change_weekly_interactions", "campaign_budget.recommended_budget_estimated_change_weekly_interactions", googleAdsInteger},
			{"recommended_budget_estimated_change_weekly_views", "campaign_budget.recommended_budget_estimated_change_weekly_views", googleAdsInteger},
		}},
	{name: "campaign_daily", from: "campaign", key: []string{"campaign_id", "date"}, daily: true,
		columns: slices.Concat([]googleAdsColumn{{"campaign_id", "campaign.id", googleAdsKey}}, googleAdsMetrics, googleAdsShareMetrics),
		more:    googleAdsExtraMetricsOn(googleAdsOnCampaign)},
	// A campaign's days by device: a day's devices add up to the campaign's
	// day.
	{name: "campaign_device_daily", from: "campaign", key: []string{"campaign_id", "device", "date"}, daily: true,
		columns: append([]googleAdsColumn{{"campaign_id", "campaign.id", googleAdsKey}, {"device", "segments.device", googleAdsKey}},
			googleAdsMetrics...)},
	// A campaign's days by the country and region of its users, where they
	// were (LOCATION_OF_PRESENCE) apart from where they showed interest in
	// (AREA_OF_INTEREST); region "" where Google names none.
	{name: "geographic_daily", from: "geographic_view",
		key: []string{"campaign_id", "country_criterion_id", "location_type", "region_criterion_id", "date"}, daily: true, recent: true,
		columns: append([]googleAdsColumn{{"campaign_id", "campaign.id", googleAdsKey},
			{"country_criterion_id", "geographic_view.country_criterion_id", googleAdsKey},
			{"location_type", "geographic_view.location_type", googleAdsKey},
			{"region_criterion_id", "segments.geo_target_region", googleAdsResourceID}}, googleAdsMetrics...)},
	// A campaign's days by the audience it targets (campaign_audiences),
	// counting what reached the audience, never who is in it.
	{name: "campaign_audience_daily", from: "campaign_audience_view", key: []string{"campaign_id", "criterion_id", "date"},
		daily: true, recent: true,
		columns: append([]googleAdsColumn{{"campaign_id", "campaign.id", googleAdsKey},
			{"criterion_id", "campaign_audience_view.resource_name", googleAdsResourceID}}, googleAdsMetrics...)},
	{name: "ad_group_daily", from: "ad_group", key: []string{"ad_group_id", "date"}, daily: true,
		columns: append([]googleAdsColumn{{"ad_group_id", "ad_group.id", googleAdsKey}, {"campaign_id", "campaign.id", googleAdsKey}},
			googleAdsMetrics...),
		more: googleAdsExtraMetricsOn(googleAdsOnAdGroup)},
	// An ad's days, by the ad group it serves in (an ad shared by two ad
	// groups is two ads): an ad group's ads add up to its day.
	{name: "ad_daily", from: "ad_group_ad", key: []string{"ad_group_id", "ad_id", "date"}, daily: true, recent: true,
		columns: append([]googleAdsColumn{{"ad_group_id", "ad_group.id", googleAdsKey}, {"ad_id", "ad_group_ad.ad.id", googleAdsKey},
			{"campaign_id", "campaign.id", googleAdsKey}}, googleAdsMetrics...),
		more: googleAdsExtraMetricsOn(googleAdsOnAd)},
	// A keyword's days; negative keywords serve nothing, so have none.
	{name: "keyword_daily", from: "keyword_view", key: []string{"ad_group_id", "criterion_id", "date"}, daily: true, recent: true,
		columns: append([]googleAdsColumn{{"ad_group_id", "ad_group.id", googleAdsKey},
			{"criterion_id", "ad_group_criterion.criterion_id", googleAdsKey}, {"campaign_id", "campaign.id", googleAdsKey}},
			googleAdsMetrics...),
		more: googleAdsExtraMetricsOn(googleAdsOnKeyword)},
	// Search, Shopping and other keyword campaigns' search terms, by the
	// keyword that matched (none for a dynamic ad's).
	{name: "search_terms_daily", from: "search_term_view",
		key: []string{"ad_group_id", "keyword_criterion_id", "search_term", "match_type", "date"}, daily: true,
		columns: append([]googleAdsColumn{
			{"ad_group_id", "ad_group.id", googleAdsKey}, {"keyword_criterion_id", "segments.keyword.ad_group_criterion", googleAdsResourceID},
			{"search_term", "search_term_view.search_term", googleAdsKey}, {"match_type", "segments.search_term_match_type", googleAdsKey},
			{"campaign_id", "campaign.id", googleAdsKey}, {"keyword_text", "segments.keyword.info.text", googleAdsText},
			{"status", "search_term_view.status", googleAdsText},
		}, googleAdsTermMetrics...)},
	// Performance Max's search terms, which search_term_view leaves out;
	// the filter keeps other campaigns' terms in search_terms_daily alone.
	{name: "pmax_search_terms_daily", from: "campaign_search_term_view", where: "campaign.advertising_channel_type = 'PERFORMANCE_MAX'",
		key: []string{"campaign_id", "search_term", "date"}, daily: true,
		columns: append([]googleAdsColumn{
			{"campaign_id", "campaign.id", googleAdsKey}, {"search_term", "campaign_search_term_view.search_term", googleAdsKey},
		}, googleAdsTermMetrics...)},
	// Shopping and Performance Max results by product (Merchant Center's
	// item id, which Google lowercases), counting the products an ad showed,
	// so its sums may differ from the campaign's days. A Performance Max
	// campaign has no ad group: ad_group_id is "" there, read from the ad
	// group's resource name so its absence keys the row rather than fails it.
	// A row Google attributes to no product (a click it couldn't tie to an
	// item) has product_item_id "": it is kept under that key, apart from
	// every product's, so a campaign's products and its unattributed row add
	// up to what Google served, and no product's row takes its metrics.
	{name: "shopping_product_daily", from: "shopping_performance_view",
		key: []string{"campaign_id", "ad_group_id", "product_item_id", "date"}, daily: true, recent: true,
		columns: append([]googleAdsColumn{
			{"campaign_id", "campaign.id", googleAdsKey}, {"ad_group_id", "ad_group.resource_name", googleAdsResourceID},
			{"product_item_id", "segments.product_item_id", googleAdsKeyOrNone},
		}, googleAdsTermMetrics...)},
	// Conversions by action, dated by the click; conversions_by_conversion_date
	// dates them by the conversion.
	{name: "conversions_daily", from: "campaign", key: []string{"campaign_id", "conversion_action_id", "date"}, daily: true,
		columns: []googleAdsColumn{
			{"campaign_id", "campaign.id", googleAdsKey}, {"conversion_action_id", "segments.conversion_action", googleAdsResourceID},
			{"conversions", "metrics.conversions", googleAdsAmount}, {"conversions_value", "metrics.conversions_value", googleAdsAmount},
			{"all_conversions", "metrics.all_conversions", googleAdsAmount},
			{"all_conversions_value", "metrics.all_conversions_value", googleAdsAmount},
			{"conversions_by_conversion_date", "metrics.conversions_by_conversion_date", googleAdsAmount},
		}},
	// Each click Google tied to a GCLID, by the day it was made, for joining
	// a storefront's landing-page GCLIDs to campaigns: the GCLID is kept as
	// its SHA-256 alone (hash the landing page's the same way). Google
	// serves 90 days, one day a query; clicks don't restate, so a change
	// read reads its last 3 days again.
	{name: "clicks", from: "click_view", key: []string{"gclid_sha256", "date"}, daily: true, recent: true, served: 90, restated: 3, eachDay: true,
		columns: []googleAdsColumn{
			{"gclid_sha256", "click_view.gclid", googleAdsDigest}, {"campaign_id", "campaign.id", googleAdsKey},
			{"ad_group_id", "ad_group.resource_name", googleAdsResourceID}, {"ad_id", "click_view.ad_group_ad", googleAdsResourceID},
			{"keyword_criterion_id", "click_view.keyword", googleAdsResourceID}, {"clicks", "metrics.clicks", googleAdsCount},
		}},
	// What changed in the account, when, through what and on which campaign
	// and ad group, with the fields it changed: never who changed it or the
	// values. Google serves 30 days, so older ones are kept from earlier
	// reads; date is the change's day in the account's time zone.
	{name: "change_events", from: "change_event", key: []string{"event_id", "date"}, daily: true, dated: "change_event.change_date_time",
		served: 30, restated: 2, events: true, columns: []googleAdsColumn{
			{"event_id", "change_event.resource_name", googleAdsName}, {"changed_at", "change_event.change_date_time", googleAdsText},
			{"resource_type", "change_event.change_resource_type", googleAdsText},
			{"resource_id", "change_event.change_resource_name", googleAdsResourceID},
			{"operation", "change_event.resource_change_operation", googleAdsText}, {"client_type", "change_event.client_type", googleAdsText},
			{"campaign_id", "change_event.campaign", googleAdsResourceID}, {"ad_group_id", "change_event.ad_group", googleAdsResourceID},
			{"changed_fields", "change_event.changed_fields", googleAdsFieldMask},
		}},
}

// googleAdsForeignKeys tie every table to its account and its campaign,
// ad group, ad, keyword, label or conversion action. An ad and a keyword
// are keyed by their ad group and their own id, so a key to one is two
// pairs named by the table (googleAdsKeyTo). Search terms name their
// keyword by its criterion alone, with no key to keywords.
var googleAdsForeignKeys = map[string][]ForeignKey{
	"campaigns":          {foreignKey("customer_id", "customers", "customer_id")},
	"ad_groups":          {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id")},
	"asset_groups":       {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id")},
	"ads":                {foreignKey("customer_id", "customers", "customer_id"), foreignKey("ad_group_id", "ad_groups", "ad_group_id")},
	"keywords":           {foreignKey("customer_id", "customers", "customer_id"), foreignKey("ad_group_id", "ad_groups", "ad_group_id")},
	"conversion_actions": {foreignKey("customer_id", "customers", "customer_id")},
	"labels":             {foreignKey("customer_id", "customers", "customer_id")},
	"campaign_labels": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id"),
		foreignKey("label_id", "labels", "label_id")},
	"ad_group_labels": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("ad_group_id", "ad_groups", "ad_group_id"),
		foreignKey("label_id", "labels", "label_id")},
	"ad_labels": append([]ForeignKey{foreignKey("customer_id", "customers", "customer_id")},
		append(googleAdsKeyTo("ads", "ad_group_id", "ad_id"), foreignKey("label_id", "labels", "label_id"))...),
	"keyword_labels": append([]ForeignKey{foreignKey("customer_id", "customers", "customer_id")},
		append(googleAdsKeyTo("keywords", "ad_group_id", "criterion_id"), foreignKey("label_id", "labels", "label_id"))...),
	"campaign_daily": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id")},
	"ad_group_daily": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("ad_group_id", "ad_groups", "ad_group_id")},
	"ad_daily":       append([]ForeignKey{foreignKey("customer_id", "customers", "customer_id")}, googleAdsKeyTo("ads", "ad_group_id", "ad_id")...),
	"keyword_daily": append([]ForeignKey{foreignKey("customer_id", "customers", "customer_id")},
		googleAdsKeyTo("keywords", "ad_group_id", "criterion_id")...),
	"search_terms_daily": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("ad_group_id", "ad_groups", "ad_group_id")},
	"pmax_search_terms_daily": {foreignKey("customer_id", "customers", "customer_id"),
		foreignKey("campaign_id", "campaigns", "campaign_id")},
	"shopping_product_daily": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id"),
		foreignKey("ad_group_id", "ad_groups", "ad_group_id")},
	"conversions_daily": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id"),
		foreignKey("conversion_action_id", "conversion_actions", "conversion_action_id")},
	"assets": {foreignKey("customer_id", "customers", "customer_id")},
	"campaign_assets": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id"),
		foreignKey("asset_id", "assets", "asset_id")},
	"bidding_strategies": {foreignKey("customer_id", "customers", "customer_id")},
	"campaign_audiences": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id")},
	"recommendations":    {foreignKey("customer_id", "customers", "customer_id")},
	"campaign_budgets":   {foreignKey("customer_id", "customers", "customer_id")},
	"campaign_device_daily": {foreignKey("customer_id", "customers", "customer_id"),
		foreignKey("campaign_id", "campaigns", "campaign_id")},
	"geographic_daily": {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id")},
	"campaign_audience_daily": append([]ForeignKey{foreignKey("customer_id", "customers", "customer_id")},
		googleAdsKeyTo("campaign_audiences", "campaign_id", "criterion_id")...),
	"clicks":        {foreignKey("customer_id", "customers", "customer_id"), foreignKey("campaign_id", "campaigns", "campaign_id")},
	"change_events": {foreignKey("customer_id", "customers", "customer_id")},
}

// googleAdsKeyTo is a foreign key over columns to table's columns of the
// same names, one pair a column under the table's name.
func googleAdsKeyTo(table string, columns ...string) []ForeignKey {
	out := make([]ForeignKey, len(columns))
	for i, c := range columns {
		out[i] = ForeignKey{Constraint: table, Column: c, ReferencedTable: table, ReferencedColumn: c}
	}
	return out
}

func googleAdsTableOf(name string) (googleAdsTable, bool) {
	i := slices.IndexFunc(googleAdsTables, func(t googleAdsTable) bool { return t.name == name })
	if i < 0 {
		return googleAdsTable{}, false
	}
	return googleAdsTables[i], true
}

// googleAdsListed is the table a sync's discovery listed as table: without
// its more columns where discovery left them out.
func googleAdsListed(table Table) (googleAdsTable, bool) {
	t, ok := googleAdsTableOf(table.Name)
	if n := len(t.more); n > 0 && len(table.Columns) == len(t.stored())-n {
		t.more = nil
	}
	return t, ok
}

// stored are the table's columns as stored: customer_id first, then a
// daily table's date and month, then its own, more last.
func (t googleAdsTable) stored() []googleAdsColumn {
	out := []googleAdsColumn{{"customer_id", "", googleAdsKey}}
	if t.daily {
		dated := cmp.Or(t.dated, "segments.date")
		if t.observed {
			dated = "" // the day it was read: filled in by row
		}
		out = append(out, googleAdsColumn{"date", dated, googleAdsDate}, googleAdsColumn{"month", "", googleAdsKey})
	}
	return append(append(out, t.columns...), t.more...)
}

// schema is the table as Discover lists it.
func (t googleAdsTable) schema() Table {
	columns := make([]Column, 0, len(t.columns)+len(t.more)+3)
	for _, c := range t.stored() {
		columns = append(columns, c.column())
	}
	return Table{Name: t.name, Columns: columns, PrimaryKey: slices.Clone(t.key), ForeignKeys: slices.Clone(googleAdsForeignKeys[t.name]),
		Dense: true, Windowed: WindowedTable("google_ads", t.name)}
}

// since is the first day of t's history: the history start, or for a
// recent table the later of it and recent days before today.
func (t googleAdsTable) since(start, today time.Time, recent int) time.Time {
	if !t.recent {
		return start
	}
	return slices.MaxFunc([]time.Time{start, today.AddDate(0, 0, -recent)}, time.Time.Compare)
}

// query is the table's GAQL, over the days from from to to when it is
// daily (one day, from's, when it reads each day; for change events the
// times from from to before to), and at most limit rows when limit is
// above 0.
func (t googleAdsTable) query(from, to time.Time, limit int) string {
	var fields []string
	for _, c := range t.stored() {
		field := c.field
		if strings.HasPrefix(field, googleAdsImpact+".") {
			field = googleAdsImpact
		}
		if field != "" && !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	var where []string
	if t.where != "" {
		where = append(where, t.where)
	}
	switch {
	case !t.daily || t.observed:
	case t.eachDay:
		where = append(where, fmt.Sprintf("segments.date = '%s'", from.Format(time.DateOnly)))
	case t.events:
		// from and to are times here (googleAdsClient.events): from from up
		// to, not including, to.
		where = append(where, fmt.Sprintf("%s >= '%s' AND %s < '%s'", t.dated, from.Format(time.DateTime), t.dated, to.Format(time.DateTime)))
		limit = cmp.Or(limit, googleAdsEventLimit)
	default:
		where = append(where, fmt.Sprintf("segments.date BETWEEN '%s' AND '%s'", from.Format(time.DateOnly), to.Format(time.DateOnly)))
	}
	q := "SELECT " + strings.Join(fields, ", ") + " FROM " + t.from
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	if limit > 0 {
		q += " LIMIT " + strconv.Itoa(limit)
	}
	return q
}

// row is one result as the table stores it, for customer. A key Google
// left out, or a value that isn't what its column holds, fails the
// table's read alone (googleAdsRowError): the row can't be told from
// another, and reading it again reads it the same.
func (t googleAdsTable) row(customer string, result map[string]any) (map[string]any, error) {
	row := map[string]any{}
	for _, c := range t.stored() {
		if c.field == "" {
			// The kind's own (manager_id, month), filled in below or by
			// the caller: every row carries every column.
			row[c.name] = nil
			continue
		}
		v, err := googleAdsCell(c, googleAdsLookup(result, c.field))
		if err != nil {
			return nil, googleAdsRowError(t.name, customer, err)
		}
		row[c.name] = v
	}
	row["customer_id"] = customer
	if t.observed {
		row["date"] = googleAdsDay(googleAdsNow()).Format(time.DateOnly)
	}
	if t.daily {
		row["month"] = row["date"].(string)[:7] // a key: googleAdsCell checked it is a day
	}
	return row, nil
}

// googleAdsRowError is a row of table that Google Ads returned for
// customer and the kind can't store (err says why). Google answers the
// same query with the same row, so retrying the sync would fail it again:
// the table fails alone (TableLimitError), keeping what it held, and the
// other tables sync. A change read has the table read in full instead,
// which fails it alone.
func googleAdsRowError(table, customer string, err error) error {
	return tableLimit(err, "table %s keeps what it held: Google Ads returned a row of account %s "+
		"that Helix can't read (%v); it is read again at the next full read", table, googleAdsShown(customer), err)
}

// googleAdsLookup is the value at a GAQL field's path in a result, whose
// JSON names are the field's parts in lowerCamelCase; nil when absent.
func googleAdsLookup(result map[string]any, field string) any {
	var at any = result
	for _, part := range strings.Split(field, ".") {
		object, ok := at.(map[string]any)
		if !ok {
			return nil
		}
		words := strings.Split(part, "_")
		for i := 1; i < len(words); i++ {
			words[i] = strings.ToUpper(words[i][:1]) + words[i][1:]
		}
		at = object[strings.Join(words, "")]
	}
	return at
}

// googleAdsCell reads v as column c stores it.
func googleAdsCell(c googleAdsColumn, v any) (any, error) {
	switch c.value {
	case googleAdsText:
		if v == nil {
			return nil, nil
		}
		return googleAdsString(v), nil
	case googleAdsKey:
		text := googleAdsString(v)
		if v == nil || text == "" {
			return nil, fmt.Errorf("a row has no %s", c.field)
		}
		return text, nil
	case googleAdsDate:
		text := googleAdsString(v)
		if v == nil || text == "" {
			return nil, fmt.Errorf("a row has no %s", c.field)
		}
		if _, err := time.Parse(time.DateOnly, text[:min(len(text), 10)]); err != nil {
			return nil, fmt.Errorf("a row's %s is not a day: %q", c.field, text)
		}
		return text[:10], nil
	case googleAdsName, googleAdsDigest:
		text := googleAdsString(v)
		if v == nil || text == "" {
			return nil, fmt.Errorf("a row has no %s", c.field)
		}
		if c.value == googleAdsDigest {
			sum := sha256.Sum256([]byte(text))
			return hex.EncodeToString(sum[:]), nil
		}
		return text[strings.LastIndex(text, "/")+1:], nil
	case googleAdsFieldMask:
		out := []string{}
		for _, path := range strings.Split(googleAdsString(v), ",") {
			if path = strings.TrimSpace(path); path != "" {
				out = append(out, path)
			}
		}
		return out, nil
	case googleAdsKeyOrNone:
		return googleAdsString(v), nil
	case googleAdsResourceID:
		text := googleAdsString(v)
		return text[strings.LastIndexAny(text, "/~")+1:], nil
	case googleAdsInteger, googleAdsCount:
		switch {
		case v == nil && c.value == googleAdsCount:
			return int64(0), nil
		case v == nil:
			return nil, nil
		}
		n, err := strconv.ParseInt(googleAdsString(v), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s is not an integer: %v", c.field, v)
		}
		return n, nil
	case googleAdsNumber, googleAdsAmount:
		switch {
		case v == nil && c.value == googleAdsAmount:
			return float64(0), nil
		case v == nil:
			return nil, nil
		}
		n, err := strconv.ParseFloat(googleAdsString(v), 64)
		if err != nil {
			return nil, fmt.Errorf("%s is not a number: %v", c.field, v)
		}
		if c.value == googleAdsNumber && (math.IsNaN(n) || math.IsInf(n, 0)) {
			return nil, nil // a ratio of nothing, which JSON can't hold
		}
		return n, nil
	case googleAdsBoolean:
		b, _ := v.(bool) // absent is false
		return b, nil
	case googleAdsFlag:
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return nil, nil
	case googleAdsStrings, googleAdsAssets:
		items, _ := v.([]any)
		out := make([]string, 0, len(items))
		for _, item := range items {
			if c.value == googleAdsAssets {
				item = googleAdsLookup(map[string]any{"a": item}, "a.text")
			}
			if item != nil {
				out = append(out, googleAdsString(item))
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("column %s has no reader", c.name)
}

// googleAdsString is a JSON value as text: a string as it is, a number as
// the decoder kept it (json.Number), anything else as Go prints it.
func googleAdsString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// googleAdsClient calls the API for one source under one token at a time.
type googleAdsClient struct {
	kind  *googleAdsKind
	auth  googleAdsAuth
	login string
	mu    sync.Mutex
	token *oauth2.Token
}

func (k *googleAdsKind) client(src Source) (*googleAdsClient, GoogleAdsSettings, time.Time, error) {
	s, start, err := googleAdsSettingsOf(src.Settings)
	if err != nil {
		return nil, s, start, err
	}
	auth, ok := parseGoogleAdsAuth(src.Secret)
	if !ok {
		return nil, s, start, invalid(msgGoogleAdsCredential)
	}
	return &googleAdsClient{kind: k, auth: auth, login: s.LoginCustomerID}, s, start, nil
}

// accessToken is the token the client holds, or a new one in place of
// rejected, the token Google Ads refused. The exchange is retried on no
// answer, a 429 or a 5xx; a credential Google no longer honours is an
// *AuthError, so the connector pauses rather than publishing nothing.
func (c *googleAdsClient) accessToken(ctx context.Context, rejected string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != nil && c.token.AccessToken != rejected && time.Until(c.token.Expiry) > googleTokenMargin {
		return c.token.AccessToken, nil
	}
	exchange := context.WithValue(ctx, oauth2.HTTPClient, c.kind.http)
	for attempt := 0; ; attempt++ {
		token, err := c.auth.tokenSource(exchange, c.kind.tokenURL).Token()
		if err == nil {
			c.token = token
			return token.AccessToken, nil
		}
		var answer *oauth2.RetrieveError
		answered := errors.As(err, &answer)
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case answered && answer.Response.StatusCode != http.StatusTooManyRequests && answer.Response.StatusCode < 500:
			_, user := c.auth.(googleAdsUser)
			return "", googleAdsTokenRefusal(answer, user)
		}
		retryAfter := ""
		if answered {
			retryAfter = answer.Response.Header.Get("Retry-After")
		}
		if attempt == maxRetries || longWait(ctx, retryAfter) {
			return "", refused(nil, "could not reach Google's token endpoint; try again")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(retryBackoff(attempt, retryAfter)):
		}
	}
}

// googleAdsTokenRefusal says why Google's token endpoint refused the
// credential. A refresh token or service account Google no longer honours,
// and an OAuth client it doesn't know, are the credential rejected (an
// *AuthError, which pauses the connector); a Workspace admin's policy, a
// clock out of step, or anything else, is a refusal the sync retries.
// Neither carries Google's answer: its error code says it.
func googleAdsTokenRefusal(answer *oauth2.RetrieveError, user bool) error {
	var reply struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(answer.Body, &reply) // an answer without them is judged by its status
	code := cmp.Or(reply.Error, answer.ErrorCode)
	description := strings.ToLower(reply.Description + " " + answer.ErrorDescription)
	switch {
	case !user && (code == "invalid_client" || code == "invalid_grant" &&
		(strings.Contains(description, "invalid jwt signature") || strings.Contains(description, "account not found"))):
		return rejectedCredential("Google Ads", nil,
			"Google rejected this service account key: the key, or its service account, was deleted or disabled; create a new JSON key and paste it")
	case user && code == "invalid_grant":
		return rejectedCredential("Google Ads", nil, "Google rejected the refresh token: it was revoked, went unused for six months, "+
			"came from an OAuth app still in Testing (those last 7 days), or ran past a Google Workspace admin's session length "+
			"for Google Cloud services (1 to 24 hours, for a token with the cloud-platform scope); create a new refresh token, "+
			"or use a service account key")
	case user && code == "invalid_client":
		return rejectedCredential("Google Ads", nil, "Google doesn't know this OAuth client ID and secret, or the client was deleted; check them and enter them again")
	case user && code == "unauthorized_client":
		return rejectedCredential("Google Ads", nil, "Google issued this refresh token to another OAuth client; create one with this client")
	case code == "admin_policy_enforced":
		return refused(nil, "a Google Workspace admin's policy blocks this OAuth client or the Google Ads scope; "+
			"ask the admin to trust the app, or use a service account key")
	}
	return refused(nil, "Google refused the credential a token (%s); check it and try again", cmp.Or(code, answer.Response.Status))
}

// GoogleAdsError is an answer Google Ads refused a call with: its HTTP
// status, its codes (each GoogleAdsError's errorCode value, such as
// USER_PERMISSION_DENIED, and a google.rpc.ErrorInfo's reason, such as
// SERVICE_DISABLED), its first message, and how long it asked to wait
// (QuotaErrorDetails' or RetryInfo's retryDelay). It rides in the
// RefusedError that words it for the customer.
type GoogleAdsError struct {
	Status  int
	Codes   []string
	Message string
	Wait    time.Duration
	// Ads is whether the answer held a GoogleAdsFailure, and Retry a
	// RetryInfo: a 429 with neither, and no ErrorInfo reason in Codes, is
	// an answer over Google's 64 MB.
	Ads, Retry bool
	// Query is whether every error of the GoogleAdsFailure is a queryError.
	Query bool
}

func (e *GoogleAdsError) Error() string {
	return fmt.Sprintf("Google Ads %d %s: %s", e.Status, strings.Join(e.Codes, ","), e.Message)
}

func (e *GoogleAdsError) has(codes ...string) bool {
	return slices.ContainsFunc(e.Codes, func(c string) bool { return slices.Contains(codes, c) })
}

// googleAdsStatus is a google.rpc.Status as REST answers it, whole or as a
// searchStream batch's error.
type googleAdsStatus struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
	Details []struct {
		Type       string `json:"@type"`
		Reason     string `json:"reason"`
		RetryDelay string `json:"retryDelay"`
		Errors     []struct {
			ErrorCode map[string]any `json:"errorCode"`
			Message   string         `json:"message"`
			Details   struct {
				QuotaErrorDetails struct {
					RetryDelay string `json:"retryDelay"`
				} `json:"quotaErrorDetails"`
			} `json:"details"`
		} `json:"errors"`
	} `json:"details"`
}

func (s googleAdsStatus) failure(status int) *GoogleAdsError {
	e := &GoogleAdsError{Status: status, Message: s.Message}
	wait := func(text string) {
		if d, err := time.ParseDuration(text); err == nil && d > e.Wait {
			e.Wait = d
		}
	}
	for _, d := range s.Details {
		switch {
		case strings.HasSuffix(d.Type, "GoogleAdsFailure"):
			e.Ads = true
			e.Query = len(d.Errors) > 0
			for _, ae := range d.Errors {
				if _, ok := ae.ErrorCode["queryError"]; !ok {
					e.Query = false
				}
				for _, code := range ae.ErrorCode {
					e.Codes = append(e.Codes, googleAdsString(code))
				}
				if e.Message == "" || e.Message == s.Message && ae.Message != "" {
					e.Message = ae.Message
				}
				wait(ae.Details.QuotaErrorDetails.RetryDelay)
			}
		case strings.HasSuffix(d.Type, "google.rpc.ErrorInfo") && d.Reason != "":
			e.Codes = append(e.Codes, d.Reason)
		case strings.HasSuffix(d.Type, "google.rpc.RetryInfo"):
			e.Retry = true
			wait(d.RetryDelay)
		}
	}
	if e.Message == "" {
		e.Message = s.Status
	}
	return e
}

// googleAdsFailureOf reads an answer that failed; one that isn't JSON is
// said by its first 200 bytes.
func googleAdsFailureOf(status int, body []byte) *GoogleAdsError {
	type wrapper struct {
		Error googleAdsStatus `json:"error"`
	}
	var answer wrapper
	// searchStream wraps its error in an array, as it does its batches.
	var stream []wrapper
	err := json.Unmarshal(body, &answer)
	if json.Unmarshal(body, &stream) == nil && len(stream) > 0 {
		answer, err = stream[0], nil
	}
	if err != nil || answer.Error.Code == 0 && answer.Error.Message == "" {
		return &GoogleAdsError{Status: status, Message: strings.TrimSpace(string(body[:min(len(body), 200)]))}
	}
	return answer.Error.failure(status)
}

// googleAdsTooLarge is an answer over Google's 64 MB: a 429 that names no
// Google Ads failure, no reason and no delay. A Cloud project's rate limit
// names its reason (an ErrorInfo's RATE_LIMIT_EXCEEDED), so it is waited
// out, not split. A read of several days splits them.
type googleAdsTooLarge struct{ err *GoogleAdsError }

func (e *googleAdsTooLarge) Error() string {
	return "google ads: the answer is over Google's 64 MB limit"
}
func (e *googleAdsTooLarge) Unwrap() error { return e.err }

const msgGoogleAdsNoAccounts = "this Google account or service account is a user of no Google Ads account; " +
	"add it under Admin › Access and security in Google Ads"

// googleAdsRefusal words a failed call for the customer, naming the fix,
// for the account the call read.
func (c *googleAdsClient) googleAdsRefusal(e *GoogleAdsError, customer string) error {
	project := "the Google Cloud project of this credential"
	switch {
	case e.has("OAUTH_TOKEN_REVOKED", "OAUTH_TOKEN_DISABLED", "OAUTH_TOKEN_INVALID"):
		return rejectedCredential("Google Ads", e, "Google Ads rejected the credential's access (%s); enter a new credential", e.Codes[0])
	case e.has("ACCESS_TOKEN_SCOPE_INSUFFICIENT"):
		return refused(e, "the credential wasn't granted the Google Ads scope; create a refresh token with %s", googleAdsScope)
	case e.has("SERVICE_DISABLED") || strings.Contains(e.Message, "has not been used in project") || strings.Contains(e.Message, "is disabled"):
		return refused(e, "enable the Google Ads API in %s (APIs & Services › Library › Google Ads API)", project)
	case e.has("PROJECT_DISABLED"):
		return refused(e, "%s may not use the Google Ads API; check the project in Cloud Console", project)
	case e.has("MISSING_TOS"):
		return refused(e, "%s hasn't accepted the Google Ads API Terms of Service; accept them at console.cloud.google.com/google/ads-apis/overview", project)
	case e.has("CLOUD_PROJECT_NOT_APPROVED_FOR_PRODUCTION", "ACTION_NOT_PERMITTED"):
		return refused(e, "%s has Test access to the Google Ads API only; apply for Explorer access on its Google Ads API page in Cloud Console", project)
	case e.has("NOT_ADS_USER"):
		return refused(e, msgGoogleAdsNoAccounts)
	case e.has("USER_PERMISSION_DENIED"):
		return refused(e, "the credential can't read Google Ads account %s; set the manager account (login customer ID) it reaches %s through, or add the credential to the account",
			googleAdsShown(customer), googleAdsShown(customer))
	case e.has("CUSTOMER_NOT_ENABLED"):
		return refused(e, "Google Ads account %s is cancelled or not set up; remove it from the accounts", googleAdsShown(customer))
	case e.has("INVALID_LOGIN_CUSTOMER_ID_SERVING_CUSTOMER_ID_COMBINATION"):
		return refused(e, "Google Ads account %s isn't under manager account %s; check the login customer ID and the account IDs",
			googleAdsShown(customer), googleAdsShown(c.login))
	case e.has("CUSTOMER_NOT_FOUND"):
		return refused(e, "Google Ads has no account %s; check the account IDs", googleAdsShown(customer))
	case e.has("TWO_STEP_VERIFICATION_NOT_ENROLLED", "ADVANCED_PROTECTION_NOT_ENROLLED"):
		return refused(e, "Google Ads account %s requires its users to sign in with 2-Step Verification or Advanced Protection, which the credential's Google account lacks; turn it on, or use a service account key",
			googleAdsShown(customer))
	case e.has("INVALID_DATE", "REQUESTED_DATE_GRANULARITY_NOT_SUPPORTED"):
		return refused(e, "Google Ads refused the days read (%s); Helix will retry", e.Message)
	case e.Status == http.StatusBadRequest:
		return refused(e, "Google Ads refused a query: %s", e.Message)
	case e.Status == http.StatusForbidden:
		return refused(e, "Google Ads refused the credential: %s", e.Message)
	case e.Status == http.StatusNotFound:
		return refused(e, "Google Ads has no account %s; check the account IDs", googleAdsShown(customer))
	case e.Status >= 500:
		return refused(e, "Google Ads failed the request; Helix will retry")
	}
	return refused(e, "Google Ads answered HTTP %d: %s", e.Status, e.Message)
}

// googleAdsShown is a customer ID as Google Ads shows it, 123-456-7890.
func googleAdsShown(id string) string {
	if len(id) != 10 {
		return id
	}
	return id[:3] + "-" + id[3:6] + "-" + id[6:]
}

// call sends one request for customer (the login customer goes with it)
// and returns the answer whose status is 200, its body still to be read,
// or an error. A 401 is sent again once under a new token; a 5xx, a
// connection dropped before the answer (resend), and a quota or rate limit
// Google asks to wait out for no longer than a retry sleeps, are retried; a
// longer one is refused with when it lifts. Every call only reads.
func (c *googleAdsClient) call(ctx context.Context, method, path string, body any, customer string) (*http.Response, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	rejected := ""
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx, rejected)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, c.kind.base+"/"+googleAdsVersion+path, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "helix-foundry")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.login != "" && customer != "" {
			req.Header.Set("login-customer-id", c.login)
		}
		readOnly(req)
		res, err := c.kind.http.Do(req)
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil:
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return nil, refused(err, "could not reach Google Ads; try again")
		case res.StatusCode == http.StatusOK:
			return res, nil
		}
		out, err := io.ReadAll(io.LimitReader(res.Body, googleAdsErrorBytes))
		res.Body.Close()
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return nil, refused(err, "could not read Google Ads' answer; try again")
		}
		e := googleAdsFailureOf(res.StatusCode, out)
		var wait time.Duration
		switch {
		case res.StatusCode == http.StatusUnauthorized && rejected == "":
			rejected = token
			continue
		case res.StatusCode == http.StatusUnauthorized:
			return nil, rejectedCredential("Google Ads", e, "Google Ads rejected the credential's access token; check the credential and enter it again")
		case res.StatusCode == http.StatusTooManyRequests && !e.Ads && !e.Retry && len(e.Codes) == 0:
			return nil, &googleAdsTooLarge{err: e}
		case res.StatusCode == http.StatusTooManyRequests:
			wait = e.Wait
		case res.StatusCode >= 500 && res.StatusCode != http.StatusNotImplemented:
		default:
			return nil, c.googleAdsRefusal(e, customer)
		}
		if attempt >= maxRetries || longWait(ctx, strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10)) {
			if res.StatusCode >= 500 {
				return nil, c.googleAdsRefusal(e, customer)
			}
			until := wait
			if until == 0 {
				until = googleAdsQuotaWait
			}
			return nil, refused(&RateLimitError{Until: time.Now().Add(until)},
				"the Google Cloud project of this credential has used up its Google Ads API rate limit or daily quota; Helix will retry once it lifts")
		}
		sleep := retryBackoff(attempt, "")
		if wait > 0 {
			sleep = wait
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(sleep):
		}
	}
}

// search runs query on customer through searchStream and passes each
// result row to each as the stream arrives. An answer that ends early, or
// a batch that is an error, fails the read: the rows already passed can't
// be taken back, so the caller's whole read fails with it.
func (c *googleAdsClient) search(ctx context.Context, customer, query string, each func(map[string]any) error) error {
	res, err := c.call(ctx, http.MethodPost, "/customers/"+customer+"/googleAds:searchStream", map[string]string{"query": query}, customer)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	decoder := json.NewDecoder(res.Body)
	decoder.UseNumber()
	broken := func(err error) error { return refused(err, "Google Ads' answer broke off; Helix will retry") }
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return broken(fmt.Errorf("google ads: the answer is not an array (%v)", err))
	}
	for decoder.More() {
		var batch struct {
			Results []json.RawMessage `json:"results"`
			Error   *googleAdsStatus  `json:"error"`
		}
		if err := decoder.Decode(&batch); err != nil {
			return broken(err)
		}
		if batch.Error != nil {
			e := batch.Error.failure(batch.Error.Code)
			return c.googleAdsRefusal(e, customer)
		}
		// A batch holds up to 10,000 rows, so each is decoded alone.
		for _, raw := range batch.Results {
			var row map[string]any
			rows := json.NewDecoder(bytes.NewReader(raw))
			rows.UseNumber()
			if err := rows.Decode(&row); err != nil {
				return broken(err)
			}
			if err := each(row); err != nil {
				return err
			}
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
		return broken(fmt.Errorf("google ads: the answer ended early (%v)", err))
	}
	return nil
}

// rows passes t's rows of customer to each, a daily table's of the days from
// from to to. Where Google refuses the query, or its answer is over 64 MB
// with no days left to split, it is asked again without t's more columns,
// which the rows then hold as null: a metric may also be one the credential's
// project has no access to (METRIC_ACCESS_DENIED), and any other refusal
// comes back from the second query. A table still over 64 MB fails alone.
func (c *googleAdsClient) rows(ctx context.Context, t googleAdsTable, customer string, from, to time.Time, limit int, each func(map[string]any) error) error {
	passed := false
	err := c.search(ctx, customer, t.query(from, to, limit), func(r map[string]any) error {
		passed = true
		return each(r)
	})
	var large *googleAdsTooLarge
	var e *GoogleAdsError
	whole := !to.After(from)
	if len(t.more) > 0 && !passed && (whole && errors.As(err, &large) ||
		errors.As(err, &e) && (e.Status == http.StatusBadRequest || e.Status == http.StatusForbidden)) {
		t.more = nil
		err = c.search(ctx, customer, t.query(from, to, limit), each)
	}
	if whole && errors.As(err, &large) {
		return tableLimit(err, "table %s keeps what it held: Google Ads' answer for account %s is over Google's 64 MB limit",
			t.name, googleAdsShown(customer))
	}
	return err
}

// googleAdsFit is whether a table's rows fitted when counted on day.
type googleAdsFit struct {
	day  time.Time
	fits bool
}

// fits says whether t's rows, its more columns among them, stay well within
// what a sync stores of one table (limits): a quarter of it, as a table's
// changes are merged in memory. Rows are counted, one request an account,
// only for a table whose most rows wouldn't fit, and once a day: each spends
// the project's quota. A count that fails says no: t is then read as it was
// before more was added, and counted again at the next sync.
func (c *googleAdsClient) fits(ctx context.Context, t googleAdsTable, s GoogleAdsSettings, start time.Time, limits Limits) bool {
	var width int64 // of a row, about: its columns' names, and 8 bytes for each value and its punctuation
	for _, column := range t.stored() {
		width += int64(len(column.name)) + 8
	}
	if len(t.more) == 0 || width*limits.MaxRows <= limits.MaxBytes {
		return true
	}
	t.more = nil
	today := googleAdsDay(googleAdsNow())
	key := fmt.Sprint(t.name, s, limits)
	if last, ok := c.kind.fitted.Load(key); ok && last.(googleAdsFit).day.Equal(today) {
		return last.(googleAdsFit).fits
	}
	from := slices.MaxFunc([]time.Time{t.since(start, today, s.recentDays()), t.floor(today)}, time.Time.Compare)
	query := t.query(from, today.AddDate(0, 0, 1), 0)
	var total int64
	for _, customer := range s.CustomerIDs {
		res, err := c.call(ctx, http.MethodPost, "/customers/"+customer+"/googleAds:search", map[string]any{"query": query,
			"searchSettings": map[string]bool{"omitResults": true, "returnTotalResultsCount": true}}, customer)
		if err != nil {
			return false
		}
		var answer struct {
			Total int64 `json:"totalResultsCount,string"`
		}
		err = json.NewDecoder(io.LimitReader(res.Body, googleAdsErrorBytes)).Decode(&answer)
		res.Body.Close()
		if err != nil {
			return false
		}
		if total += answer.Total; total*width > limits.MaxBytes/4 {
			break
		}
	}
	fits := total*width <= limits.MaxBytes/4
	c.kind.fitted.Store(key, googleAdsFit{today, fits})
	return fits
}

// accessible are the accounts the credential is a user of, by ID.
func (c *googleAdsClient) accessible(ctx context.Context) ([]string, error) {
	res, err := c.call(ctx, http.MethodGet, "/customers:listAccessibleCustomers", nil, "")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var answer struct {
		ResourceNames []string `json:"resourceNames"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, googleAdsErrorBytes)).Decode(&answer); err != nil {
		return nil, refused(err, "could not read Google Ads' list of accounts; try again")
	}
	ids := make([]string, 0, len(answer.ResourceNames))
	for _, name := range answer.ResourceNames {
		ids = append(ids, strings.TrimPrefix(name, "customers/"))
	}
	slices.Sort(ids)
	return ids, nil
}

// googleAdsAccount is what the kind knows of an account it may read.
type googleAdsAccount struct {
	id              string
	manager, enable bool
}

// clients are the accounts under the login customer (itself included),
// from customer_client, keyed by ID.
func (c *googleAdsClient) clients(ctx context.Context) (map[string]googleAdsAccount, error) {
	out := map[string]googleAdsAccount{}
	err := c.search(ctx, c.login, "SELECT customer_client.id, customer_client.manager, customer_client.status FROM customer_client",
		func(r map[string]any) error {
			id := googleAdsString(googleAdsLookup(r, "customer_client.id"))
			manager, _ := googleAdsLookup(r, "customer_client.manager").(bool)
			out[id] = googleAdsAccount{id: id, manager: manager, enable: googleAdsLookup(r, "customer_client.status") == "ENABLED"}
			return nil
		})
	return out, err
}

// accounts are the accounts the settings read: the chosen ones, each
// checked to be an enabled client account the credential reaches, or,
// with none chosen, every such account (at most googleAdsMaxCustomers).
// Through a login customer they are its clients; without one, the
// accounts the credential is a user of. A sync's discovery checks less:
// that the accounts it read before are still reached.
func (c *googleAdsClient) accounts(ctx context.Context, s GoogleAdsSettings, forSync bool) ([]string, error) {
	accessible, err := c.accessible(ctx)
	if err != nil {
		return nil, err
	}
	if len(accessible) == 0 {
		return nil, refused(nil, msgGoogleAdsNoAccounts)
	}
	if s.LoginCustomerID != "" && !slices.Contains(accessible, s.LoginCustomerID) {
		return nil, refused(nil, "%s is not an account this credential is a user of; use the manager account it was added to",
			googleAdsShown(s.LoginCustomerID))
	}
	var known map[string]googleAdsAccount
	switch {
	case s.LoginCustomerID != "":
		if known, err = c.clients(ctx); err != nil {
			return nil, err
		}
	case len(s.CustomerIDs) > 0 && forSync:
		known = map[string]googleAdsAccount{}
		for _, id := range accessible {
			known[id] = googleAdsAccount{id: id, enable: true}
		}
	case len(accessible) > googleAdsMaxAccessible && len(s.CustomerIDs) == 0:
		return nil, invalid("the credential is a user of %d Google Ads accounts; list the ones to read, at most %d", len(accessible), googleAdsMaxCustomers)
	default:
		if known, err = c.direct(ctx, accessible, s.CustomerIDs); err != nil {
			return nil, err
		}
	}
	if len(s.CustomerIDs) > 0 {
		for _, id := range s.CustomerIDs {
			a, ok := known[id]
			switch {
			case !ok && s.LoginCustomerID != "":
				return nil, refused(nil, "the credential can't reach Google Ads account %s through manager account %s; check the account IDs and the login customer ID",
					googleAdsShown(id), googleAdsShown(s.LoginCustomerID))
			case !ok:
				return nil, refused(nil, "the credential can't read Google Ads account %s; set the manager account (login customer ID) it reaches %s through, or add the credential to the account",
					googleAdsShown(id), googleAdsShown(id))
			case a.manager:
				return nil, invalid("%s is a manager account: set it as the login customer ID and choose the client accounts under it", googleAdsShown(id))
			case !a.enable:
				return nil, refused(nil, "Google Ads account %s is cancelled or not set up; remove it from the accounts", googleAdsShown(id))
			}
		}
		return s.CustomerIDs, nil
	}
	var ids []string
	for id, a := range known {
		if !a.manager && a.enable {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	switch {
	case len(ids) == 0 && s.LoginCustomerID != "":
		return nil, refused(nil, "manager account %s has no enabled client account", googleAdsShown(s.LoginCustomerID))
	case len(ids) == 0:
		return nil, refused(nil, "the credential reaches manager accounts only; set the manager account as the login customer ID")
	case len(ids) > googleAdsMaxCustomers:
		return nil, invalid("the credential reaches %d Google Ads accounts; choose up to %d", len(ids), googleAdsMaxCustomers)
	}
	return ids, nil
}

// direct reads whether each account the credential is a user of is a
// manager, one call each: of the chosen ones, else of every one. An
// account Google says is cancelled or not set up is no candidate.
func (c *googleAdsClient) direct(ctx context.Context, accessible, chosen []string) (map[string]googleAdsAccount, error) {
	known := map[string]googleAdsAccount{}
	for _, id := range accessible {
		if len(chosen) > 0 && !slices.Contains(chosen, id) {
			continue
		}
		a := googleAdsAccount{id: id, enable: true}
		err := c.search(ctx, id, "SELECT customer.id, customer.manager, customer.status FROM customer", func(r map[string]any) error {
			a.manager, _ = googleAdsLookup(r, "customer.manager").(bool)
			a.enable = googleAdsLookup(r, "customer.status") == "ENABLED"
			return nil
		})
		var e *GoogleAdsError
		switch {
		case errors.As(err, &e) && e.has("CUSTOMER_NOT_ENABLED"):
			a.enable = false
		case err != nil:
			return nil, err
		}
		known[id] = a
	}
	return known, nil
}

// Discover proves the credential, settles the accounts read (storing them
// when none were chosen) and lists the tables: all of them, as one scope
// reads everything and access is per account. A test also reads each
// account, which a call it may not make refuses by its id, previews each
// table from the first, and warns of days Google no longer serves and of
// test accounts, which have no metrics.
func (k *googleAdsKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, s, start, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	chosen := len(s.CustomerIDs) > 0
	if s.CustomerIDs, err = c.accounts(ctx, s, src.ForSync); err != nil {
		return Discovery{}, err
	}
	var d Discovery
	if !chosen {
		if d.Settings, err = json.Marshal(s); err != nil {
			return Discovery{}, err
		}
	}
	for _, t := range googleAdsTables {
		if src.ForSync && !c.fits(ctx, t, s, start, src.Limits) {
			t.more = nil
		}
		d.Tables = append(d.Tables, t.schema())
	}
	if src.ForSync {
		return d, nil
	}
	today := googleAdsDay(googleAdsNow())
	if floor := googleAdsFloor(today); start.Before(floor) {
		d.Warnings = append(d.Warnings, fmt.Sprintf("Google Ads keeps daily data for 37 months: days before %s can't be read, "+
			"and are kept only from earlier syncs", floor.Format(time.DateOnly)))
	}
	tests := 0
	for _, id := range s.CustomerIDs {
		t, _ := googleAdsTableOf("customers")
		err := c.search(ctx, id, t.query(time.Time{}, time.Time{}, 0), func(r map[string]any) error {
			if b, _ := googleAdsLookup(r, "customer.test_account").(bool); b {
				tests++
			}
			return nil
		})
		if err != nil {
			return Discovery{}, err
		}
	}
	if tests == len(s.CustomerIDs) {
		d.Warnings = append(d.Warnings, "Google Ads test accounts serve no ads, so their reports have no metrics")
	}
	for i, t := range googleAdsTables {
		preview, err := c.preview(ctx, t, s, today)
		var e *GoogleAdsError
		var unread *TableLimitError
		switch {
		case errors.As(err, &e) && e.Status == http.StatusBadRequest:
			d.Tables[i].Problem = "Google Ads refused the table's query: " + e.Message
		case errors.As(err, &unread):
			d.Tables[i].Problem = "Google Ads returned a row Helix can't read: " + unread.Err.Error()
		case err != nil:
			return Discovery{}, err
		}
		d.Tables[i].Preview = preview
	}
	return d, nil
}

// preview is up to five rows of t from the first account, a daily table's
// from its last 30 days (or as many as Google serves of it), clicks'
// from yesterday.
func (c *googleAdsClient) preview(ctx context.Context, t googleAdsTable, s GoogleAdsSettings, today time.Time) ([]json.RawMessage, error) {
	var out []json.RawMessage
	customer := s.CustomerIDs[0]
	from, to := slices.MaxFunc([]time.Time{today.AddDate(0, 0, -googleAdsRestatedDays), t.floor(today)}, time.Time.Compare), today
	switch {
	case t.eachDay:
		from = today.AddDate(0, 0, -1)
	case t.events:
		to = today.AddDate(0, 0, 1)
	}
	err := c.rows(ctx, t, customer, from, to, 5, func(r map[string]any) error {
		row, err := t.row(customer, r)
		if err != nil {
			return err
		}
		if t.name == "customers" && s.LoginCustomerID != "" {
			row["manager_id"] = s.LoginCustomerID
		}
		raw, err := json.Marshal(row)
		out = append(out, raw)
		return err
	})
	return out, err
}

// Sync writes every row of the table from every account. Customers are
// also the login customer's, the manager its accounts are read through. A
// daily table reads from its first day Google serves (read).
func (k *googleAdsKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	c, s, start, err := k.client(src)
	if err != nil {
		return table, err
	}
	t, ok := googleAdsListed(table)
	switch {
	case !ok:
		return table, invalid("Google Ads has no table %q", table.Name)
	case len(s.CustomerIDs) == 0:
		return table, invalid("this connection names no Google Ads account; test it again to choose them")
	}
	if t.daily {
		return table, googleAdsQueryRefused(t.name, c.read(ctx, t, s, start, w))
	}
	customers := s.CustomerIDs
	if t.name == "customers" && s.LoginCustomerID != "" && !slices.Contains(customers, s.LoginCustomerID) {
		customers = append([]string{s.LoginCustomerID}, customers...)
	}
	for _, customer := range customers {
		err := c.rows(ctx, t, customer, time.Time{}, time.Time{}, 0, func(r map[string]any) error {
			row, err := t.row(customer, r)
			if err != nil {
				return err
			}
			if t.name == "customers" && s.LoginCustomerID != "" && customer != s.LoginCustomerID {
				row["manager_id"] = s.LoginCustomerID
			}
			return w.Write(row)
		})
		if err != nil {
			return table, googleAdsQueryRefused(t.name, err)
		}
	}
	return table, nil
}

// googleAdsQueryRefused makes a query Google rejects (a queryError, such as
// a field it won't select) table's alone: the same query fails every time,
// and the other tables' queries don't hold that field. Credential, quota,
// date and canceled failures come back as they are.
func googleAdsQueryRefused(table string, err error) error {
	var e *GoogleAdsError
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest || !e.Query {
		return err
	}
	return tableLimit(err, "table %s keeps what it held: Google Ads refused its query (%s)", table, e.Message)
}

// read reads a daily table in full: every account's days from the later
// of its history's first day (since) and Google's floor to tomorrow, a
// quarter a query.
// The days from the history start to the floor are kept as the last
// snapshot holds them (keepWhere): whole months by month, the rest by day.
// Google refusing the first day as older than it serves, before any row
// is written, moves it a day later (that day kept instead), a few times.
func (c *googleAdsClient) read(ctx context.Context, t googleAdsTable, s GoogleAdsSettings, start time.Time, w RowWriter) error {
	today := googleAdsDay(googleAdsNow())
	if t.observed {
		return c.observe(ctx, t, s, start, today, w)
	}
	start = t.since(start, today, s.recentDays())
	from := slices.MaxFunc([]time.Time{start, t.floor(today)}, time.Time.Compare)
	if err := googleAdsKeep(w, start, from); err != nil {
		return err
	}
	written := false
	write := func(customer string) func(map[string]any) error {
		return func(r map[string]any) error {
			row, err := t.row(customer, r)
			if err != nil {
				return err
			}
			written = true
			return w.Write(row)
		}
	}
	for tries := 0; ; tries++ {
		err := c.days(ctx, t, s.CustomerIDs[0], from, today.AddDate(0, 0, 1), write(s.CustomerIDs[0]))
		var e *GoogleAdsError
		if written || tries == googleAdsFloorTries || !errors.As(err, &e) || !e.has("INVALID_DATE", "REQUESTED_DATE_GRANULARITY_NOT_SUPPORTED") {
			if err != nil {
				return err
			}
			break
		}
		if !from.Before(start) {
			if err := keepWhere(w, "date", from.Format(time.DateOnly)); err != nil {
				return err
			}
		}
		from = from.AddDate(0, 0, 1)
	}
	for _, customer := range s.CustomerIDs[1:] {
		if err := c.days(ctx, t, customer, from, today.AddDate(0, 0, 1), write(customer)); err != nil {
			return err
		}
	}
	return nil
}

// observe reads an observed table: the stored days from the history
// start to before today are kept, and every account's entities as they
// are now are written as today's.
func (c *googleAdsClient) observe(ctx context.Context, t googleAdsTable, s GoogleAdsSettings, start, today time.Time, w RowWriter) error {
	if err := googleAdsKeep(w, start, today); err != nil {
		return err
	}
	for _, customer := range s.CustomerIDs {
		err := c.rows(ctx, t, customer, time.Time{}, time.Time{}, 0, func(r map[string]any) error {
			row, err := t.row(customer, r)
			if err != nil {
				return err
			}
			return w.Write(row)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// googleAdsKeep keeps a daily table's stored days from start to before
// floor: by month where a whole month lies between them, else by day.
func googleAdsKeep(w RowWriter, start, floor time.Time) error {
	for day := start; day.Before(floor); {
		next := day.AddDate(0, 1, 0)
		if day.Day() == 1 && !next.After(floor) {
			if err := keepWhere(w, "month", day.Format("2006-01")); err != nil {
				return err
			}
			day = next
			continue
		}
		if err := keepWhere(w, "date", day.Format(time.DateOnly)); err != nil {
			return err
		}
		day = day.AddDate(0, 0, 1)
	}
	return nil
}

// days reads t's rows of customer from from's day to to's, a calendar
// quarter a query (a day a query for a table read each day; change events
// by ranges of time, events). A query whose answer is over Google's 64 MB
// splits its days in two, down to one day (rows).
func (c *googleAdsClient) days(ctx context.Context, t googleAdsTable, customer string, from, to time.Time, each func(map[string]any) error) error {
	switch {
	case t.eachDay:
		// No day after today: Google serves clicks of days it has.
		to = slices.MinFunc([]time.Time{to, googleAdsDay(googleAdsNow())}, time.Time.Compare)
		for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
			if err := c.span(ctx, t, customer, day, day, each); err != nil {
				return err
			}
		}
		return nil
	case t.events:
		return c.events(ctx, t, customer, from, to.AddDate(0, 0, 1), each)
	}
	for chunk := from; !chunk.After(to); {
		quarter := time.Date(chunk.Year(), time.Month((int(chunk.Month())-1)/3*3+1), 1, 0, 0, 0, 0, time.UTC)
		end := slices.MinFunc([]time.Time{quarter.AddDate(0, 3, -1), to}, time.Time.Compare)
		if err := c.span(ctx, t, customer, chunk, end, each); err != nil {
			return err
		}
		chunk = end.AddDate(0, 0, 1)
	}
	return nil
}

// events reads t's change events of customer from from up to until. Google
// returns at most googleAdsEventLimit a query and says nothing of more, so
// a range that returns that many is read again as its two halves, down to
// googleAdsEventFinest; one that still does fails the table alone rather
// than store a range with changes left out. A range's rows are passed on
// once it is read whole.
func (c *googleAdsClient) events(ctx context.Context, t googleAdsTable, customer string, from, until time.Time, each func(map[string]any) error) error {
	var rows []map[string]any
	err := c.search(ctx, customer, t.query(from, until, 0), func(r map[string]any) error {
		rows = append(rows, r)
		return nil
	})
	switch {
	case err != nil:
		return err
	case len(rows) >= googleAdsEventLimit && until.Sub(from) <= googleAdsEventFinest:
		return tableLimit(nil, "table %s keeps what it held: Google Ads account %s made more than %d changes from %s to %s, "+
			"more than Google returns of one range; it is read again at the next full read",
			t.name, googleAdsShown(customer), googleAdsEventLimit-1, from.Format(time.DateTime), until.Format(time.DateTime))
	case len(rows) >= googleAdsEventLimit:
		mid := from.Add(until.Sub(from) / 2).Truncate(time.Second)
		if err := c.events(ctx, t, customer, from, mid, each); err != nil {
			return err
		}
		return c.events(ctx, t, customer, mid, until, each)
	}
	for _, r := range rows {
		if err := each(r); err != nil {
			return err
		}
	}
	return nil
}

func (c *googleAdsClient) span(ctx context.Context, t googleAdsTable, customer string, from, to time.Time, each func(map[string]any) error) error {
	err := c.rows(ctx, t, customer, from, to, 0, each)
	var large *googleAdsTooLarge
	if !errors.As(err, &large) || !to.After(from) {
		return err
	}
	mid := from.AddDate(0, 0, int(to.Sub(from).Hours()/24)/2)
	if err := c.span(ctx, t, customer, from, mid, each); err != nil {
		return err
	}
	return c.span(ctx, t, customer, mid.AddDate(0, 0, 1), to, each)
}
