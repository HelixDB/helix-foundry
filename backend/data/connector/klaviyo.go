package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata" // the accounts' time zones, wherever Helix runs

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"golang.org/x/sync/errgroup"
	"golang.org/x/time/rate"
)

// The klaviyo kind reads a Klaviyo account with a private API key (pk_…):
// its account, profiles, lists and their members, segments and the members
// of chosen ones, campaigns (their audiences, messages and variations),
// flows, live and archived (their actions and messages), metrics, the
// events of chosen metrics (Placed Order by default), coupons and their
// codes, and reports by day, month or message from a history start:
// campaign message statistics, flow message statistics by day, segment
// membership by day, every metric's count, value and uniques by day, the
// chosen and conversion metrics' by day and the channel Klaviyo
// attributes them to, and Klaviyo's own message metrics (and the
// conversion metric, by the message it is attributed to) by message and
// calendar month. A report and an aggregate are read page by page.
//
// Objects are followed by their last change (klaviyo_changes.go). Klaviyo
// lists no deletes, so a deleted profile, campaign or flow, and a profile
// that leaves a list or segment, stays until the next full read (the
// daily reconcile on Pro and Max). Events and reports are read again for
// the last 30 days on every change read, the three reports of Klaviyo's
// Reporting API at most every six hours: those allow an account 225 calls
// a day, shared with its other integrations. Klaviyo keeps segment reports
// from 2023-06-01 only, so segment_daily starts there at the earliest.
//
// Coupons, their codes and the aggregates by channel and by message
// (klaviyoExtras) grow with an account past what the rest does, and
// Klaviyo filters coupons by no change: each is read whole, no oftener than
// its own interval, after every other table, within its own allowance of
// requests, and one that can't be read fails alone.
var (
	_ PassKind       = (*klaviyoKind)(nil)
	_ FullReadSpacer = (*klaviyoKind)(nil)
)

// klaviyoRevision is the dated revision of Klaviyo's API every request
// names. Requests opt out of falling forward to a newer revision once it
// retires (2028-10-15), so a retired revision fails loudly (410) rather
// than change the shapes read.
const klaviyoRevision = "2026-10-15"

const (
	// klaviyoPreviewRows are the rows a test shows of each object's table.
	klaviyoPreviewRows = 5
	// klaviyoRecent are the days a change read reads events and reports again.
	klaviyoRecent = 30
	// klaviyoReportEvery is the least time between two change reads of a
	// Reporting API table (klaviyoReportTables).
	klaviyoReportEvery = 6 * time.Hour
	// klaviyoMaxSegments are the segments a connector may choose: one
	// segment report's filter names at most 100.
	klaviyoMaxSegments = 100
	// klaviyoProfileRanges are the ranges of creation time a full read of
	// profiles pages at once.
	klaviyoProfileRanges = 4
	// klaviyoGroupsAtOnce are the lists or segments whose members are read at
	// once. Their pages take about 0.6 seconds each, so one at a time reaches
	// a seventh of the pace Klaviyo allows.
	klaviyoGroupsAtOnce = 8
	// klaviyoSeriesDays are the days one daily series report reads: Klaviyo
	// reads at most 60.
	klaviyoSeriesDays = 59
	// klaviyoAggregateDays are the days one metric aggregate reads: Klaviyo
	// reads at most a year.
	klaviyoAggregateDays = 365
	// klaviyoGroups are the groups one page of a metric aggregate holds.
	klaviyoGroups = 500
	// klaviyoMessageMonths are the whole months before this one that
	// metric_message_monthly reads: a full read keeps the older ones it holds.
	klaviyoMessageMonths = 24
	// klaviyoAggregateMonths are the months one aggregate by month reads:
	// twelve pass Klaviyo's year when they hold a 29 February.
	klaviyoAggregateMonths = 11
	// klaviyoBatchSpan is the most days between the first and last sends of
	// one campaign report's messages, whose timeframe, from the day before
	// the first, stays within Klaviyo's year.
	klaviyoBatchSpan = 330
	// klaviyoBatch are the messages one campaign report names (Klaviyo's most).
	klaviyoBatch = 100
)

var (
	// klaviyoFirstDay is the earliest history start: Klaviyo began in 2012.
	klaviyoFirstDay = time.Date(2012, 1, 1, 0, 0, 0, 0, time.UTC)
	// klaviyoSegmentDataFrom is the first day Klaviyo keeps segment reports of.
	klaviyoSegmentDataFrom = time.Date(2023, 6, 1, 0, 0, 0, 0, time.UTC)
	// klaviyoNow is the clock a read dates its days and reports by. Tests set it.
	klaviyoNow = time.Now
)

// klaviyoPageCap bounds every page a read asks for below Klaviyo's own
// most; the live test lowers it to page a small account.
var klaviyoPageCap = 1000

// klaviyoKeyRE is a private API key: pk_ and its secret. Klaviyo publishes
// no format; keys made in 2026 are the account's public key, an
// underscore and 34 hex digits (pk_AbC123_0f…).
var klaviyoKeyRE = regexp.MustCompile(`^pk_[0-9A-Za-z_]{16,64}$`)

// klaviyoIDRE is a metric's or a segment's id.
var klaviyoIDRE = regexp.MustCompile(`^[0-9A-Za-z]{1,64}$`)

// klaviyoScope is a read scope of a private key.
type klaviyoScope int

const (
	klaviyoAccounts klaviyoScope = iota
	klaviyoProfiles
	klaviyoLists
	klaviyoSegments
	klaviyoCampaigns
	klaviyoFlows
	klaviyoMetrics
	klaviyoEvents
	klaviyoTemplates
	klaviyoCoupons
	klaviyoCouponCodes
	klaviyoForms
	klaviyoTrackingSettings
)

// klaviyoScopes are each scope's name in Klaviyo's key settings and its
// scope string.
var klaviyoScopes = [...]struct{ name, scope string }{
	klaviyoAccounts:  {"Accounts", "accounts:read"},
	klaviyoProfiles:  {"Profiles", "profiles:read"},
	klaviyoLists:     {"Lists", "lists:read"},
	klaviyoSegments:  {"Segments", "segments:read"},
	klaviyoCampaigns: {"Campaigns", "campaigns:read"},
	klaviyoFlows:     {"Flows", "flows:read"},
	klaviyoMetrics:   {"Metrics", "metrics:read"},
	klaviyoEvents:    {"Events", "events:read"},
	klaviyoTemplates: {"Templates", "templates:read"},
	klaviyoCoupons:   {"Coupons", "coupons:read"},
	// Klaviyo's key settings call it Coupon Codes.
	klaviyoCouponCodes:      {"Coupon Codes", "coupon-codes:read"},
	klaviyoForms:            {"Forms", "forms:read"},
	klaviyoTrackingSettings: {"Tracking Settings", "tracking-settings:read"},
}

// klaviyoAccess words scopes as Read access to them: "Lists and Profiles
// (lists:read, profiles:read)".
func klaviyoAccess(scopes []klaviyoScope) string {
	names, strs := make([]string, len(scopes)), make([]string, len(scopes))
	for i, s := range scopes {
		names[i], strs[i] = klaviyoScopes[s].name, klaviyoScopes[s].scope
	}
	return strings.Join(names, " and ") + " (" + strings.Join(strs, ", ") + ")"
}

// klaviyoFamily is a family of endpoints that share a rate limit, each
// paced at 90% of Klaviyo's steady rate for it.
type klaviyoFamily int

const (
	klaviyoAccountCalls klaviyoFamily = iota
	klaviyoObjectCalls
	klaviyoCampaignCalls
	klaviyoFlowCalls
	klaviyoMetricCalls
	klaviyoEventCalls
	klaviyoCouponCalls
	klaviyoAggregateCalls
	klaviyoDefinitionCalls
	// The Reporting API's, which share the account's 225 reports a day, are
	// last (do).
	klaviyoCampaignReports
	klaviyoFlowReports
	klaviyoSegmentReports
	klaviyoFormReports
	klaviyoFamilies
)

// klaviyoPaces space one read's requests of each family: accounts 15 a
// minute; profiles, lists, segments and their members 750; campaigns and
// their messages, and metrics, 150; flows, their actions and messages, and
// metric aggregates, 60; events 3,500 a minute (latency bounds a read
// first); coupons and a coupon's codes 750; forms, custom and mapped metrics
// and tracking settings 60; each Reporting API endpoint 2 a minute. Every private key of an
// account shares its quota, so the account's other tools spend it too, and
// a 429 is retried. Tests lift them.
var klaviyoPaces = [klaviyoFamilies]rate.Limit{
	klaviyoAccountCalls:    rate.Limit(0.9 * 15 / 60),
	klaviyoObjectCalls:     rate.Limit(0.9 * 750 / 60),
	klaviyoCampaignCalls:   rate.Limit(0.9 * 150 / 60),
	klaviyoFlowCalls:       rate.Limit(0.9 * 60 / 60),
	klaviyoMetricCalls:     rate.Limit(0.9 * 150 / 60),
	klaviyoEventCalls:      rate.Limit(50),
	klaviyoCouponCalls:     rate.Limit(0.9 * 750 / 60),
	klaviyoAggregateCalls:  rate.Limit(0.9 * 60 / 60),
	klaviyoDefinitionCalls: rate.Limit(0.9 * 60 / 60),
	klaviyoCampaignReports: rate.Limit(0.9 * 2 / 60),
	klaviyoFlowReports:     rate.Limit(0.9 * 2 / 60),
	klaviyoSegmentReports:  rate.Limit(0.9 * 2 / 60),
	klaviyoFormReports:     rate.Limit(0.9 * 2 / 60),
}

// klaviyoRoute is what a path needs: the scopes that read it and the
// family whose limit it spends.
func klaviyoRoute(path string) ([]klaviyoScope, klaviyoFamily) {
	parts := strings.Split(strings.TrimPrefix(path, "/api/"), "/")
	members := len(parts) == 3 && parts[2] == "profiles"
	switch parts[0] {
	case "accounts":
		return []klaviyoScope{klaviyoAccounts}, klaviyoAccountCalls
	case "profiles":
		return []klaviyoScope{klaviyoProfiles}, klaviyoObjectCalls
	case "lists":
		if members {
			return []klaviyoScope{klaviyoLists, klaviyoProfiles}, klaviyoObjectCalls
		}
		return []klaviyoScope{klaviyoLists}, klaviyoObjectCalls
	case "segments":
		if members {
			return []klaviyoScope{klaviyoSegments, klaviyoProfiles}, klaviyoObjectCalls
		}
		return []klaviyoScope{klaviyoSegments}, klaviyoObjectCalls
	case "segment-series-reports":
		return []klaviyoScope{klaviyoSegments}, klaviyoSegmentReports
	case "campaigns", "campaign-messages":
		return []klaviyoScope{klaviyoCampaigns}, klaviyoCampaignCalls
	case "campaign-values-reports":
		return []klaviyoScope{klaviyoCampaigns}, klaviyoCampaignReports
	case "flows", "flow-actions", "flow-messages":
		return []klaviyoScope{klaviyoFlows}, klaviyoFlowCalls
	case "flow-series-reports":
		return []klaviyoScope{klaviyoFlows}, klaviyoFlowReports
	case "flow-values-reports":
		return []klaviyoScope{klaviyoFlows}, klaviyoFlowReports
	case "metrics":
		return []klaviyoScope{klaviyoMetrics}, klaviyoMetricCalls
	case "metric-aggregates":
		return []klaviyoScope{klaviyoMetrics}, klaviyoAggregateCalls
	case "events":
		return []klaviyoScope{klaviyoEvents}, klaviyoEventCalls
	case "templates":
		return []klaviyoScope{klaviyoTemplates}, klaviyoObjectCalls
	case "forms":
		return []klaviyoScope{klaviyoForms}, klaviyoDefinitionCalls
	case "form-series-reports":
		return []klaviyoScope{klaviyoForms}, klaviyoFormReports
	case "custom-metrics", "mapped-metrics":
		return []klaviyoScope{klaviyoMetrics}, klaviyoDefinitionCalls
	case "tracking-settings":
		return []klaviyoScope{klaviyoTrackingSettings}, klaviyoDefinitionCalls
	case "coupons":
		if len(parts) == 3 && parts[2] == "coupon-codes" {
			return []klaviyoScope{klaviyoCouponCodes}, klaviyoCouponCalls
		}
		return []klaviyoScope{klaviyoCoupons}, klaviyoCouponCalls
	case "coupon-codes":
		return []klaviyoScope{klaviyoCouponCodes}, klaviyoCouponCalls
	}
	panic("connector: klaviyo has no route " + path)
}

// klaviyoTable is one table: its key and columns, the scopes that read it,
// and its foreign keys, each kept only while its other end is readable.
type klaviyoTable struct {
	name    string
	key     []string
	columns []Column
	needs   []klaviyoScope
	refs    []ForeignKey
}

// klaviyoColumns are a table's columns: its key's, strings never null,
// then the rest, all nullable, each "name" (a string), "name:type", or
// "name:" (JSON of any shape).
func klaviyoColumns(key []string, rest ...string) []Column {
	columns := make([]Column, 0, len(key)+len(rest))
	for _, k := range key {
		columns = append(columns, Column{Name: k, Type: "string"})
	}
	for _, spec := range rest {
		name, typ, typed := strings.Cut(spec, ":")
		if !typed {
			typ = "string"
		}
		columns = append(columns, Column{Name: name, Type: typ, Nullable: true})
	}
	return columns
}

// klaviyoStatistics are the statistics campaign and flow reports read, in
// their tables' columns; every rate is a fraction from 0 to 1.
var klaviyoStatistics = []string{"recipients", "delivered", "bounced", "failed", "opens", "opens_unique", "clicks", "clicks_unique",
	"conversions", "conversion_uniques", "conversion_value", "unsubscribes", "spam_complaints", "open_rate", "click_rate",
	"conversion_rate", "revenue_per_recipient", "average_order_value",
	"unsubscribe_uniques", "unsubscribe_rate", "message_segment_count_sum"}

// klaviyoAddedStatistics are those of klaviyoStatistics a report goes on
// without once Klaviyo refuses it with them (messageReport).
var klaviyoAddedStatistics = []string{"unsubscribe_uniques", "unsubscribe_rate", "message_segment_count_sum"}

// klaviyoVariationDetails are the definition details campaign_variations
// holds as columns of the same name ("name:type", empty type for JSON).
var klaviyoVariationDetails = []string{"reply_to_email", "cc_email", "bcc_email", "cost:number",
	"add_info_link:boolean", "add_opt_out_language:boolean", "add_org_prefix:boolean", "include_contact_card:boolean",
	"shorten_links:boolean", "send_to_inbox:boolean", "send_to_primary:boolean", "content_available:boolean",
	"mutable_content:boolean", "use_personalized_content:boolean", "badge:boolean", "sound:boolean",
	"badge_config", "badge_value", "sound_file_name", "title", "text_message_type", "push_type",
	"push_platform_target:number", "open_action:number", "inbox_ttl_seconds:number", "android_deep_link", "ios_deep_link",
	"web_url", "fallback_title", "fallback_body", "dynamic_media_template", "mms_dynamic_image_template",
	"mms_static_image_asset_id:number", "mms_static_media_asset_id", "static_asset_id:number", "static_media_asset_id",
	"video_asset_id", "action_buttons:", "carousel_cards:", "message_hierarchy:", "kv_pairs:"}

// klaviyoTextStatistics are the campaign report's text message costs;
// Klaviyo has them only from 2025-10-01.
var klaviyoTextStatistics = []string{"text_message_spend", "text_message_credit_usage_amount"}

// klaviyoSegmentStatistics are segment_daily's statistics.
var klaviyoSegmentStatistics = []string{"members_added", "members_removed", "net_members_changed", "total_members"}

// klaviyoFormStatistics are form_daily's statistics, in its columns.
var klaviyoFormStatistics = []string{"viewed_form", "viewed_form_uniques", "viewed_form_step", "viewed_form_step_uniques",
	"submitted_form_step", "submitted_form_step_uniques", "submits", "submit_rate", "qualified_form", "qualified_form_uniques",
	"closed_form", "closed_form_uniques"}

// klaviyoMeasurements are metric_daily's measurements.
var klaviyoMeasurements = []string{"count", "sum_value", "unique"}

// klaviyoNumbers are names as number columns.
func klaviyoNumbers(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = n + ":number"
	}
	return out
}

// klaviyoTables are the tables in display order.
var klaviyoTables = func() []klaviyoTable {
	id := []string{"id"}
	needs := func(s ...klaviyoScope) []klaviyoScope { return s }
	stats := append(klaviyoNumbers(klaviyoStatistics), klaviyoNumbers(klaviyoTextStatistics)...)
	return []klaviyoTable{
		{"account", id, klaviyoColumns(id, "organization_name", "timezone", "preferred_currency", "industry", "locale",
			"test_account:boolean"), needs(klaviyoAccounts), nil},
		{"profiles", id, klaviyoColumns(id, "email", "phone_number", "external_id", "first_name", "last_name", "organization",
			"title", "locale", "created", "updated", "last_event_date", "city", "region", "country", "zip", "timezone",
			"email_consent", "email_consent_timestamp", "email_double_optin:boolean", "can_receive_email_marketing:boolean", "email_suppression_reason",
			"email_suppression_timestamp", "sms_consent", "sms_consent_timestamp", "can_receive_sms_marketing:boolean",
			"properties:", "historic_clv:number", "predicted_clv:number", "total_clv:number", "historic_number_of_orders:number",
			"predicted_number_of_orders:number", "average_order_value:number", "average_days_between_orders:number",
			"churn_probability:number", "expected_date_of_next_order"), needs(klaviyoProfiles), nil},
		{"lists", id, klaviyoColumns(id, "name", "opt_in_process", "created", "updated"), needs(klaviyoLists), nil},
		{"list_members", []string{"list_id", "profile_id"}, klaviyoColumns([]string{"list_id", "profile_id"}, "joined_group_at"),
			needs(klaviyoLists, klaviyoProfiles),
			[]ForeignKey{foreignKey("list_id", "lists", "id"), foreignKey("profile_id", "profiles", "id")}},
		{"segments", id, klaviyoColumns(id, "name", "is_active:boolean", "is_processing:boolean", "is_starred:boolean", "created",
			"updated", "definition:"), needs(klaviyoSegments), nil},
		{"segment_members", []string{"segment_id", "profile_id"},
			klaviyoColumns([]string{"segment_id", "profile_id"}, "joined_group_at"), needs(klaviyoSegments, klaviyoProfiles),
			[]ForeignKey{foreignKey("segment_id", "segments", "id"), foreignKey("profile_id", "profiles", "id")}},
		{"campaigns", id, klaviyoColumns(id, "name", "builder", "archived:boolean", "send_strategy", "send_timezone",
			"exit_condition_enabled:boolean", "exit_condition_conversion_metric_id", "created_at", "updated_at", "description"),
			needs(klaviyoCampaigns), nil},
		{"campaign_audiences", id, klaviyoColumns(id, "campaign_id", "name", "priority:number", "included:", "excluded:",
			"created", "updated"), needs(klaviyoCampaigns), []ForeignKey{foreignKey("campaign_id", "campaigns", "id")}},
		{"campaign_messages", id, klaviyoColumns(id, "campaign_id", "audience_id", "name", "status", "send_time",
			"send_strategy", "is_tracking_opens:boolean", "is_tracking_clicks:boolean", "is_add_utm:boolean", "created", "updated", "recipient_percentage:number", "send_times:", "is_ignoring_unsubscribes:boolean",
			"tracking_params:", "ab_test_winner_metric", "ab_test_winner_percentage:number", "ab_test_winner_wait_hours:number"),
			needs(klaviyoCampaigns),
			[]ForeignKey{foreignKey("campaign_id", "campaigns", "id"), foreignKey("audience_id", "campaign_audiences", "id")}},
		{"campaign_variations", id, klaviyoColumns(id, append([]string{"message_id", "name", "channel", "subject", "preview_text",
			"from_email", "from_label", "template_id", "body", "created", "updated"}, klaviyoVariationDetails...)...), needs(klaviyoCampaigns),
			[]ForeignKey{foreignKey("message_id", "campaign_messages", "id")}},
		{"campaign_message_stats", []string{"campaign_message_id", "send_channel"},
			klaviyoColumns([]string{"campaign_message_id", "send_channel"}, append([]string{"campaign_id"}, stats...)...),
			needs(klaviyoCampaigns), []ForeignKey{foreignKey("campaign_message_id", "campaign_messages", "id")}},
		{"flows", id, klaviyoColumns(id, "name", "status", "archived:boolean", "trigger_type", "created", "updated"),
			needs(klaviyoFlows), nil},
		{"flow_actions", id, klaviyoColumns(id, "flow_id", "action_type", "status", "definition:", "created", "updated"),
			needs(klaviyoFlows), []ForeignKey{foreignKey("flow_id", "flows", "id")}},
		{"flow_messages", id, klaviyoColumns(id, "flow_action_id", "flow_id", "name", "channel", "subject", "preview_text",
			"from_email", "from_label", "template_id", "created", "updated"), needs(klaviyoFlows),
			[]ForeignKey{foreignKey("flow_action_id", "flow_actions", "id")}},
		{"flow_message_daily", []string{"flow_message_id", "send_channel", "date"},
			klaviyoColumns([]string{"flow_message_id", "send_channel", "date"}, append([]string{"flow_id"},
				klaviyoNumbers(klaviyoStatistics)...)...), needs(klaviyoFlows),
			[]ForeignKey{foreignKey("flow_message_id", "flow_messages", "id")}},
		// The Flow Values report by calendar month in the account's time zone,
		// each row with the window Klaviyo computed it over: a window's
		// uniques are its own, never a sum of flow_message_daily's.
		{"flow_message_monthly", []string{"flow_message_id", "send_channel", "month"},
			klaviyoColumns([]string{"flow_message_id", "send_channel", "month"}, append([]string{"flow_id", "window_start",
				"window_end", "conversion_metric_id"}, klaviyoNumbers(klaviyoStatistics)...)...), needs(klaviyoFlows),
			[]ForeignKey{foreignKey("flow_message_id", "flow_messages", "id")}},
		{"metrics", id, klaviyoColumns(id, "name", "integration_name", "integration_category", "metric_type", "created",
			"updated"), needs(klaviyoMetrics), nil},
		{"events", id, klaviyoColumns(id, "metric_id", "profile_id", "datetime", "uuid", "value:number", "event_id",
			"attributed_campaign_id", "attributed_campaign_message_id", "attributed_flow_id", "attributed_flow_message_id",
			"properties:"), needs(klaviyoEvents, klaviyoMetrics),
			[]ForeignKey{foreignKey("metric_id", "metrics", "id"), foreignKey("profile_id", "profiles", "id"),
				foreignKey("attributed_campaign_id", "campaign_messages", "id"),
				foreignKey("attributed_flow_message_id", "flow_messages", "id")}},
		{"metric_daily", []string{"metric_id", "date"}, klaviyoColumns([]string{"metric_id", "date"},
			klaviyoNumbers(klaviyoMeasurements)...), needs(klaviyoMetrics), []ForeignKey{foreignKey("metric_id", "metrics", "id")}},
		// The chosen and conversion metrics by day and the channel Klaviyo
		// attributes each event to: what metric_daily holds beyond them is
		// attributed to none.
		{"metric_channel_daily", []string{"metric_id", "date", "channel"}, klaviyoColumns([]string{"metric_id", "date", "channel"},
			klaviyoNumbers(klaviyoMeasurements)...), needs(klaviyoMetrics), []ForeignKey{foreignKey("metric_id", "metrics", "id")}},
		// Klaviyo's own metrics by the message an event names ($message), and
		// the conversion metric by the message it is attributed to
		// ($attributed_message), by calendar month in the account's time zone:
		// a month's uniques are its own, never a sum of shorter windows'. A
		// message_id of "" holds the month's events no message names.
		// metric_month, the metric and the month, is what a full read keeps
		// the months before its window by: a metric's id is its account's
		// alone, so a key of another account keeps none of them.
		{"metric_message_monthly", []string{"metric_id", "message_id", "month"},
			klaviyoColumns([]string{"metric_id", "message_id", "month", "metric_month"}, append([]string{"grouping"}, klaviyoNumbers(klaviyoMeasurements)...)...),
			needs(klaviyoMetrics), []ForeignKey{foreignKey("metric_id", "metrics", "id")}},
		{"segment_daily", []string{"segment_id", "date"}, klaviyoColumns([]string{"segment_id", "date"},
			klaviyoNumbers(klaviyoSegmentStatistics)...), needs(klaviyoSegments), []ForeignKey{foreignKey("segment_id", "segments", "id")}},
		{"coupons", id, klaviyoColumns(id, "external_id", "description", "used_assignment", "unused_expired_assignment",
			"monitor_configuration:"), needs(klaviyoCoupons), nil},
		// A code's id is its code and its coupon's id joined by a dash.
		{"coupon_codes", id, klaviyoColumns(id, "coupon_id", "unique_code", "status", "expires_at", "profile_id"),
			needs(klaviyoCoupons, klaviyoCouponCodes),
			[]ForeignKey{foreignKey("coupon_id", "coupons", "id"), foreignKey("profile_id", "profiles", "id")}},
		{"templates", id, klaviyoColumns(id, "html", "text", "name", "created", "updated"), needs(klaviyoTemplates), nil},
		{"forms", id, klaviyoColumns(id, "name", "status", "ab_test:boolean", "created_at", "updated_at"), needs(klaviyoForms), nil},
		{"form_versions", id, klaviyoColumns(id, "form_id", "form_type", "variation_name", "status", "ab_test_variation_name",
			"created_at", "updated_at"), needs(klaviyoForms), []ForeignKey{foreignKey("form_id", "forms", "id")}},
		{"form_daily", []string{"date", "form_id", "form_version_id"},
			klaviyoColumns([]string{"date", "form_id", "form_version_id"}, klaviyoNumbers(klaviyoFormStatistics)...), needs(klaviyoForms),
			[]ForeignKey{foreignKey("form_id", "forms", "id"), foreignKey("form_version_id", "form_versions", "id")}},
		{"custom_metrics", id, klaviyoColumns(id, "name", "created", "updated", "aggregation_method", "metric_groups:"),
			needs(klaviyoMetrics), nil},
		{"mapped_metrics", id, klaviyoColumns(id, "updated", "metric_id", "custom_metric_id"), needs(klaviyoMetrics),
			[]ForeignKey{foreignKey("metric_id", "metrics", "id"), foreignKey("custom_metric_id", "custom_metrics", "id")}},
		{"tracking_settings", id, klaviyoColumns(id, "auto_add_parameters:boolean", "utm_source:", "utm_medium:", "utm_campaign:",
			"utm_id:", "utm_term:", "custom_parameters:"), needs(klaviyoTrackingSettings), nil},
	}
}()

func klaviyoTableOf(name string) (klaviyoTable, bool) {
	i := slices.IndexFunc(klaviyoTables, func(t klaviyoTable) bool { return t.name == name })
	if i < 0 {
		return klaviyoTable{}, false
	}
	return klaviyoTables[i], true
}

// KlaviyoSettings are a Klaviyo connector's settings; the key is the secret.
type KlaviyoSettings struct {
	// HistoryStart is the first day (YYYY-MM-DD) events and reports hold.
	// Prepare stores an empty one as the day two years back, so it never
	// moves.
	HistoryStart string `json:"history_start"`
	// EventMetricIDs are the metrics whose events the events table holds;
	// Discover fills an empty list with the account's Placed Order metrics.
	EventMetricIDs []string `json:"event_metric_ids,omitempty"`
	// SegmentIDs are the segments whose members segment_members holds, at
	// most 100; none holds none. segment_daily reads them, or every
	// segment when none is chosen.
	SegmentIDs []string `json:"segment_ids,omitempty"`
	// ConversionMetricID is the campaign and flow reports' conversion
	// metric; Discover fills an empty one with Placed Order.
	ConversionMetricID string `json:"conversion_metric_id,omitempty"`
	// PredictiveAnalytics reads profiles with Klaviyo's predictions, which
	// Klaviyo serves at a fifth of the pace.
	PredictiveAnalytics bool `json:"predictive_analytics,omitempty"`
}

// start is the first day of history, as a UTC midnight.
func (s KlaviyoSettings) start() time.Time {
	day, _ := time.Parse(time.DateOnly, s.HistoryStart)
	return day
}

type klaviyoKind struct {
	base string
	http *http.Client
}

func (k *klaviyoKind) Name() string        { return "klaviyo" }
func (k *klaviyoKind) DisplayName() string { return "Klaviyo" }

func (k *klaviyoKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 1) }

// Prepare takes a private API key (pk_…) and the settings: a history start
// from 2012-01-01 to today (empty: two years back), and the metric and
// segment ids chosen, each trimmed, deduplicated and sorted.
func (k *klaviyoKind) Prepare(src Source) (json.RawMessage, error) {
	if !klaviyoKeyRE.MatchString(strings.TrimSpace(src.Secret)) {
		return nil, invalid("enter a Klaviyo private API key (pk_…)")
	}
	var s KlaviyoSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its key, a history start, its event metrics, segments and conversion metric, and whether to read predictive analytics")
	}
	today := klaviyoNow().UTC().Truncate(24 * time.Hour)
	s.HistoryStart = strings.TrimSpace(s.HistoryStart)
	if s.HistoryStart == "" {
		s.HistoryStart = today.AddDate(-2, 0, 0).Format(time.DateOnly)
	}
	if day, err := time.Parse(time.DateOnly, s.HistoryStart); err != nil || day.Before(klaviyoFirstDay) || day.After(today) {
		return nil, invalid("the history start must be a date from 2012-01-01 to today, like 2022-06-01")
	}
	var err error
	if s.EventMetricIDs, err = klaviyoIDs(s.EventMetricIDs, "metric"); err != nil {
		return nil, err
	}
	if s.SegmentIDs, err = klaviyoIDs(s.SegmentIDs, "segment"); err != nil {
		return nil, err
	}
	if len(s.SegmentIDs) > klaviyoMaxSegments {
		return nil, invalid("choose at most %d segments", klaviyoMaxSegments)
	}
	if s.ConversionMetricID = strings.TrimSpace(s.ConversionMetricID); s.ConversionMetricID != "" && !klaviyoIDRE.MatchString(s.ConversionMetricID) {
		return nil, invalid("%q is not a Klaviyo metric id", s.ConversionMetricID)
	}
	return json.Marshal(s)
}

// klaviyoIDs are ids trimmed, without blanks or repeats, sorted; one that
// isn't an id of what is refused.
func klaviyoIDs(ids []string, what string) ([]string, error) {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		switch id = strings.TrimSpace(id); {
		case id == "":
		case !klaviyoIDRE.MatchString(id):
			return nil, invalid("%q is not a Klaviyo %s id", id, what)
		default:
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// klaviyoSettingsOf decodes prepared settings. A history start Prepare
// never stored (a test's) is two years back.
func klaviyoSettingsOf(raw json.RawMessage) (KlaviyoSettings, error) {
	var s KlaviyoSettings
	if err := json.Unmarshal(orEmpty(raw), &s); err != nil {
		return s, invalid("the Klaviyo settings are not valid")
	}
	if s.HistoryStart == "" {
		s.HistoryStart = klaviyoNow().UTC().AddDate(-2, 0, 0).Format(time.DateOnly)
	}
	if _, err := time.Parse(time.DateOnly, s.HistoryStart); err != nil {
		return s, invalid("the history start must be a date from 2012-01-01 to today, like 2022-06-01")
	}
	return s, nil
}

// klaviyoAccount is the account a key reads.
type klaviyoAccount struct {
	ID       string
	Name     string
	Timezone string
	row      map[string]any
}

const klaviyoTemplatePath = "/api/templates"

var klaviyoTemplateFields = url.Values{"fields[template]": {"html,text,name,created,updated"}}

// klaviyoProbes are the listings Discover asks for a page of, by the scope
// each proves.
var klaviyoProbes = map[klaviyoScope]string{
	klaviyoTemplates:        klaviyoTemplatePath + "?" + klaviyoTemplateFields.Encode(),
	klaviyoForms:            "/api/forms",
	klaviyoTrackingSettings: "/api/tracking-settings",
	klaviyoProfiles:         "/api/profiles",
	klaviyoLists:            "/api/lists",
	klaviyoSegments:         "/api/segments",
	klaviyoCampaigns:        "/api/campaigns",
	klaviyoFlows:            "/api/flows",
	klaviyoMetrics:          "/api/metrics",
	klaviyoEvents:           "/api/events",
	klaviyoCoupons:          "/api/coupons",
	// Klaviyo lists codes only of coupons or profiles named: a coupon that
	// can't exist (a word: Klaviyo refuses an id that isn't one) proves the
	// scope with an empty page.
	klaviyoCouponCodes: "/api/coupon-codes?" + url.Values{"filter": {`any(coupon.id,["HelixProbe"])`}}.Encode(),
}

// klaviyoPreviewOf builds a probed scope's table preview from its first
// page, by the table that holds its rows.
var klaviyoPreviewOf = map[klaviyoScope]struct {
	table string
	row   func(r klaviyoResource) map[string]any
}{
	klaviyoProfiles:         {"profiles", klaviyoProfileRow},
	klaviyoLists:            {"lists", klaviyoListRow},
	klaviyoSegments:         {"segments", klaviyoSegmentRow},
	klaviyoCampaigns:        {"campaigns", klaviyoCampaignRow},
	klaviyoFlows:            {"flows", klaviyoFlowRow},
	klaviyoMetrics:          {"metrics", klaviyoMetricRow},
	klaviyoCoupons:          {"coupons", klaviyoCouponRow},
	klaviyoTemplates:        {"templates", klaviyoTemplateRow},
	klaviyoForms:            {"forms", klaviyoFormRow},
	klaviyoTrackingSettings: {"tracking_settings", klaviyoTrackingRow},
}

// Discover proves the key with the account it reads, then asks each
// listing for a page: one Klaviyo refuses the key (403) makes the tables
// that need its scope unavailable, naming it. It fills empty event and
// conversion metrics with the account's Placed Order metrics, and checks
// that the metrics and segments chosen are the account's. A test (not a
// sync) shows the first rows of each object's table, and none of a
// report's: a test never spends the account's 225 reports a day. A listing
// that only extra tables need and that gives no answer (oneTables) makes
// those unavailable for now, rather than fail the test or the sync.
func (k *klaviyoKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, err := klaviyoSettingsOf(src.Settings)
	if err != nil {
		return Discovery{}, err
	}
	c := k.client(src)
	acct, err := c.account(ctx)
	if err != nil {
		return Discovery{}, err
	}
	size := 1
	if !src.ForSync {
		size = klaviyoPreviewRows
	}
	var (
		mu       sync.Mutex
		readable = map[klaviyoScope]bool{klaviyoAccounts: true}
		pages    = map[klaviyoScope]klaviyoPage{}
		// failed are why the listings only extra tables need gave no answer.
		failed = map[klaviyoScope]string{}
	)
	g, gctx := errgroup.WithContext(ctx)
	for scope, path := range klaviyoProbes {
		g.Go(func() error {
			target := path
			if scope != klaviyoMetrics { // metrics take no page size
				sep := "?"
				if strings.Contains(target, "?") {
					sep = "&"
				}
				n := size
				if scope == klaviyoTrackingSettings { // Klaviyo pages them one at a time
					n = 1
				}
				target += sep + url.Values{"page[size]": {fmt.Sprint(n)}}.Encode()
			}
			page, err := c.page(gctx, target)
			if errors.Is(err, errKlaviyoDenied) {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				why, alone := oneTables(gctx, err)
				if !slices.Contains(klaviyoExtraScopes, scope) || !alone {
					return err
				}
				failed[scope] = why
				return nil
			}
			readable[scope], pages[scope] = true, page
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return Discovery{}, err
	}
	if !slices.ContainsFunc(slices.Collect(maps.Keys(klaviyoProbes)), func(s klaviyoScope) bool { return readable[s] }) {
		return Discovery{}, refused(nil, "this Klaviyo key reads none of profiles, lists, segments, campaigns, flows, metrics, events, coupons, templates, forms or tracking settings; create a Read-Only private API key")
	}
	chosen := s
	if readable[klaviyoMetrics] {
		if s, err = c.fillMetrics(ctx, s); err != nil {
			return Discovery{}, err
		}
	}
	if readable[klaviyoSegments] && len(s.SegmentIDs) > 0 {
		ids, err := c.segmentIDs(ctx)
		if err != nil {
			return Discovery{}, err
		}
		if i := slices.IndexFunc(s.SegmentIDs, func(id string) bool { return !slices.Contains(ids, id) }); i >= 0 {
			return Discovery{}, refused(nil, "Klaviyo has no segment %s; choose segments this account has", s.SegmentIDs[i])
		}
	}
	var d Discovery
	reasons := klaviyoReasons(readable, s)
	for _, t := range klaviyoTables {
		for _, scope := range t.needs {
			if why := failed[scope]; why != "" && !slices.Contains(d.Passing, t.name) {
				reasons[t.name], d.Passing = why, append(d.Passing, t.name)
			}
		}
	}
	for _, t := range klaviyoTables {
		if why := reasons[t.name]; why != "" {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.name, Reason: why})
			continue
		}
		table := Table{Name: t.name, Columns: slices.Clone(t.columns), PrimaryKey: slices.Clone(t.key), Dense: true}
		for _, fk := range t.refs {
			if reasons[fk.ReferencedTable] == "" {
				table.ForeignKeys = append(table.ForeignKeys, fk)
			}
		}
		d.Tables = append(d.Tables, table)
	}
	if !src.ForSync {
		previews := map[string][]json.RawMessage{"account": {encodeJSON(acct.row)}}
		for scope, p := range klaviyoPreviewOf {
			for _, r := range pages[scope].Data {
				previews[p.table] = append(previews[p.table], encodeJSON(p.row(r)))
			}
		}
		for i, t := range d.Tables {
			d.Tables[i].Preview = previews[t.Name]
		}
	}
	if !slices.Equal(s.EventMetricIDs, chosen.EventMetricIDs) || s.ConversionMetricID != chosen.ConversionMetricID {
		d.Settings = encodeJSON(s)
	}
	return d, nil
}

// klaviyoExtraScopes are the scopes only extra tables need.
var klaviyoExtraScopes = []klaviyoScope{klaviyoCoupons, klaviyoCouponCodes, klaviyoTemplates, klaviyoForms, klaviyoTrackingSettings}

// klaviyoConversionTables are the reports that need a conversion metric.
var klaviyoConversionTables = []string{"campaign_message_stats", "flow_message_daily", "flow_message_monthly"}

// klaviyoReasons are why tables can't be read, by name: a scope the key
// lacks, or a choice the settings need.
func klaviyoReasons(readable map[klaviyoScope]bool, s KlaviyoSettings) map[string]string {
	out := map[string]string{}
	for _, t := range klaviyoTables {
		missing := slices.DeleteFunc(slices.Clone(t.needs), func(s klaviyoScope) bool { return readable[s] })
		switch {
		case t.name == "events" && slices.Equal(missing, []klaviyoScope{klaviyoMetrics}):
			out[t.name] = "the key lacks Read access to Metrics (metrics:read), which picks the events to read"
		case len(missing) > 0:
			out[t.name] = "the key lacks Read access to " + klaviyoAccess(missing)
		case t.name == "segment_members" && len(s.SegmentIDs) == 0:
			out[t.name] = "choose the segments whose members to read in the connection's settings"
		case t.name == "events" && len(s.EventMetricIDs) == 0,
			t.name == "metric_channel_daily" && len(klaviyoChannelMetrics(s)) == 0:
			out[t.name] = "this account has no Placed Order metric; choose the metrics whose events to read in the connection's settings"
		case (slices.Contains(klaviyoConversionTables, t.name)) && s.ConversionMetricID == "" && !readable[klaviyoMetrics]:
			out[t.name] = "the key lacks Read access to Metrics (metrics:read), which finds the reports' conversion metric"
		case (slices.Contains(klaviyoConversionTables, t.name)) && s.ConversionMetricID == "":
			out[t.name] = "this account has no Placed Order metric; choose a conversion metric in the connection's settings"
		}
	}
	return out
}

// fillMetrics lists the account's metrics, refuses a chosen one it lacks,
// and fills empty event metrics with its Placed Order metrics and an empty
// conversion metric with the first of them, an ecommerce integration's
// first.
func (c *klaviyoClient) fillMetrics(ctx context.Context, s KlaviyoSettings) (KlaviyoSettings, error) {
	var ids, placed []string
	ecommerce := map[string]bool{}
	err := c.list(ctx, "/api/metrics", nil, func(p klaviyoPage) error {
		for _, r := range p.Data {
			ids = append(ids, r.ID)
			if klaviyoString(r.Attributes, "name") == "Placed Order" {
				placed = append(placed, r.ID)
				ecommerce[r.ID] = klaviyoString(r.Attributes, "integration", "category") == "ecommerce"
			}
		}
		return nil
	})
	if err != nil {
		return s, err
	}
	for _, id := range append(slices.Clone(s.EventMetricIDs), s.ConversionMetricID) {
		if id != "" && !slices.Contains(ids, id) {
			return s, refused(nil, "Klaviyo has no metric %s; choose metrics this account has", id)
		}
	}
	slices.Sort(placed)
	if len(s.EventMetricIDs) == 0 {
		s.EventMetricIDs = placed
	}
	if s.ConversionMetricID == "" && len(placed) > 0 {
		s.ConversionMetricID = placed[max(slices.IndexFunc(placed, func(id string) bool { return ecommerce[id] }), 0)]
	}
	return s, nil
}

// segmentIDs lists the account's segments' ids.
func (c *klaviyoClient) segmentIDs(ctx context.Context) ([]string, error) {
	var ids []string
	err := c.list(ctx, "/api/segments", nil, func(p klaviyoPage) error {
		for _, r := range p.Data {
			ids = append(ids, r.ID)
		}
		return nil
	})
	return ids, err
}

// Streams: Klaviyo writes no documents.
func (k *klaviyoKind) Streams(Source) []Stream { return nil }

// Sync and SyncDocuments read one table through SyncPass. The syncer reads
// a PassKind's tables in one pass and calls neither.
func (k *klaviyoKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *klaviyoKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return written[0], err
}

// klaviyoListing is the listing a table's full read pages: tables of one
// listing (a campaign and its audiences, a flow, its actions and messages)
// are read together.
func klaviyoListing(table string) string {
	switch table {
	case "campaign_audiences":
		return "campaigns"
	case "campaign_variations":
		return "campaign_messages"
	case "flow_actions", "flow_messages":
		return "flows"
	}
	return table
}

// klaviyoExtra is a table a connection can do without, whose read grows
// with the account past what one sync should spend on it. It is read whole
// or not at all: no change read follows it (CaptureFull), a sync that reads
// changes keeps it until every has passed since its last full read (one that
// failed too: FullReadTry), and a read that would take more than requests,
// or that Klaviyo refuses, fails the table alone (tableAlone).
type klaviyoExtra struct {
	name     string
	every    time.Duration
	requests int
}

// klaviyoMonths are the months flow_message_monthly and form_daily read, the
// latest ones: at two reports a minute a longer history would not fit a sync
// attempt, and every attempt starts over at its first month; and form_daily's
// would take the account's daily reports from the tables every sync needs.
const klaviyoMonths = 36

// klaviyoExtras are those tables, in the order they are read, after every
// other. At the pace Klaviyo allows, the aggregates' 1,000 requests take 19
// minutes each and the coupons' 3,000, of 100 records, under 5. Tests lower
// their allowances.
var klaviyoExtras = []klaviyoExtra{
	{"metric_channel_daily", klaviyoReportEvery, 1000},
	{"metric_message_monthly", klaviyoReportEvery, 1000},
	// One report a month (klaviyoMonths), of the account's 225 a day.
	{"flow_message_monthly", 24 * time.Hour, 100},
	{"coupons", klaviyoReportEvery, 3000},
	{"coupon_codes", 24 * time.Hour, 3000},
	{"templates", klaviyoReportEvery, 1000},
	{"forms", klaviyoReportEvery, 100},
	{"form_versions", klaviyoReportEvery, 1000},
	// A report every klaviyoSeriesDays, of the account's 225 a day.
	{"form_daily", 24 * time.Hour, 100},
	{"custom_metrics", klaviyoReportEvery, 100},
	{"mapped_metrics", klaviyoReportEvery, 100},
	{"tracking_settings", klaviyoReportEvery, 100},
}

func klaviyoExtraOf(table string) (klaviyoExtra, bool) {
	i := slices.IndexFunc(klaviyoExtras, func(e klaviyoExtra) bool { return e.name == table })
	if i < 0 {
		return klaviyoExtra{}, false
	}
	return klaviyoExtras[i], true
}

// klaviyoAllowance is what one read of an extra table may still spend: its
// requests, and the time it must end by (zero: none). Every other table's
// is nil, and unlimited.
type klaviyoAllowance struct {
	extra klaviyoExtra
	left  int
	until time.Time
}

// spend takes one request, or refuses it for good once the table has had
// its share.
func (a *klaviyoAllowance) spend() error {
	switch {
	case a == nil:
		return nil
	case !a.until.IsZero() && time.Now().After(a.until):
		return a.late()
	case a.left == 0:
		return tableLimit(nil, "table %s can't be synced: reading it takes more than %d requests to Klaviyo, the most one sync spends on it; leave it out in the connection's settings if you don't need it", a.extra.name, a.extra.requests)
	}
	a.left--
	return nil
}

// late is the refusal of a read whose time is up. The other tables take
// less another time, a first full read most of all, so it may pass.
func (a *klaviyoAllowance) late() error {
	return &TableLimitError{Passing: true, Message: fmt.Sprintf("table %s can't be synced: reading it takes longer than a sync has left after the other tables; leave it out in the connection's settings if you don't need it", a.extra.name)}
}

// SyncPass writes every row of each table: an object's every record, a
// group's every member, the events of the chosen metrics and every report
// from the history start, paging each listing once however many of its
// tables are asked for. A page Klaviyo refuses fails the read, so a part is
// never published. The extra tables (klaviyoExtras) come last, sharing at
// most half the time the attempt has left, which leaves the rest to publish
// what was read, and one that fails, fails alone (TableFailer).
func (k *klaviyoKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, _ DocumentWriter) ([]Table, error) {
	s, err := klaviyoSettingsOf(src.Settings)
	if err != nil {
		return tables, err
	}
	r := klaviyoRead{c: k.client(src), s: s, now: klaviyoNow().UTC(), write: map[string]func(map[string]any) error{}, rows: rows,
		listed: map[string]bool{}, reported: map[string]string{}}
	for _, t := range tables {
		if _, ok := klaviyoTableOf(t.Name); !ok {
			return tables, invalid("Klaviyo has no table %q", t.Name)
		}
		if w := rows[t.Name]; w != nil {
			r.write[t.Name] = w.Write
		}
	}
	read := map[string]bool{}
	for _, t := range tables {
		if _, extra := klaviyoExtraOf(t.Name); extra || r.write[t.Name] == nil || read[klaviyoListing(t.Name)] {
			continue
		}
		read[klaviyoListing(t.Name)] = true
		if err := r.full(ctx, t.Name); err != nil {
			return tables, err
		}
	}
	if err := r.unlistedMessages(ctx); err != nil {
		return tables, err
	}
	return tables, r.extras(ctx)
}

// extras reads each extra table r writes. One that can't be read is told to
// its writer, and the others go on; an attempt that ended, a rejected key,
// and a writer that takes no failure of its own stop the read.
func (r klaviyoRead) extras(ctx context.Context) error {
	var until time.Time
	spare, cancel := ctx, func() {}
	if end, ok := ctx.Deadline(); ok {
		now := time.Now()
		until = now.Add(end.Sub(now) / 2)
		spare, cancel = context.WithDeadline(ctx, until)
	}
	defer cancel()
	for _, extra := range klaviyoExtras {
		if r.write[extra.name] == nil {
			continue
		}
		r.allowance = &klaviyoAllowance{extra: extra, left: extra.requests, until: until}
		err := r.full(spare, extra.name)
		if err != nil && ctx.Err() == nil && (spare.Err() != nil || errors.Is(err, errOutOfTime)) {
			err = r.allowance.late()
		}
		if err = tableAlone(ctx, extra.name, err); err == nil {
			continue
		}
		var limit *TableLimitError
		writer, ok := r.rows[extra.name].(TableFailer)
		if !ok || !errors.As(err, &limit) {
			return err
		}
		if err := writer.FailTable(limit); err != nil {
			return err
		}
	}
	return nil
}

// klaviyoRead is one read of some tables: its settings, its moment, each
// table's writer (a table without one isn't written); in a full read, the
// writers themselves, which keep stored rows, and what the extra table
// being read may spend; and in a change read, where its deletes go.
type klaviyoRead struct {
	c         *klaviyoClient
	s         KlaviyoSettings
	now       time.Time
	write     map[string]func(map[string]any) error
	rows      map[string]RowWriter
	allowance *klaviyoAllowance
	changes   ChangeWriter
	// listed are the flow messages this read wrote from their actions'
	// listings, reported those the flow report names, with their flows.
	listed   map[string]bool
	reported map[string]string
}

// put writes row to table when the read writes it.
func (r klaviyoRead) put(table string, row map[string]any) error {
	if write := r.write[table]; write != nil {
		return write(row)
	}
	return nil
}

// days are the first day and the day after the last of a report read from
// from: to the day after tomorrow in UTC, so every time zone's today is
// in.
func (r klaviyoRead) days(from time.Time) (time.Time, time.Time) {
	return from.UTC().Truncate(24 * time.Hour), r.now.Truncate(24*time.Hour).AddDate(0, 0, 2)
}

// covers tells table's writer that r asked for its days from from to today.
func (r klaviyoRead) covers(table string, from time.Time) {
	if r.changes != nil {
		coversChanges(r.changes, table, from, r.now)
		return
	}
	covers(r.rows[table], from, r.now)
}

// full reads table whole, writing it and any other table r writes that the
// same listing holds.
func (r klaviyoRead) full(ctx context.Context, table string) error {
	switch table {
	case "account":
		acct, err := r.c.account(ctx)
		if err != nil {
			return err
		}
		return r.put("account", acct.row)
	case "profiles":
		return r.c.allProfiles(ctx, r.s, func(row map[string]any) error { return r.put("profiles", row) })
	case "lists":
		return r.c.objects(ctx, "/api/lists", nil, klaviyoListRow, r.write["lists"])
	case "segments":
		return r.c.objects(ctx, "/api/segments", nil, klaviyoSegmentRow, r.write["segments"])
	case "metrics":
		return r.c.objects(ctx, "/api/metrics", nil, klaviyoMetricRow, r.write["metrics"])
	case "list_members":
		return r.listMembers(ctx, time.Time{})
	case "segment_members":
		return r.segmentMembers(ctx, time.Time{})
	case "campaigns", "campaign_audiences":
		return r.campaigns(ctx, "", false)
	case "campaign_messages", "campaign_variations":
		return r.campaignMessages(ctx, "", false)
	case "flows", "flow_actions", "flow_messages":
		return r.flows(ctx, "", false)
	case "events":
		return r.events(ctx, r.s.start(), true)
	case "metric_daily":
		return r.metricDaily(ctx, r.s.start())
	case "metric_channel_daily":
		return r.metricChannelDaily(ctx)
	case "metric_message_monthly":
		return r.messageMonthly(ctx)
	case "flow_message_monthly":
		return r.flowMonthly(ctx)
	case "coupons":
		return r.coupons(ctx, func(c klaviyoResource) error { return r.put("coupons", klaviyoCouponRow(c)) })
	case "coupon_codes":
		return r.couponCodes(ctx)
	case "templates":
		return r.templates(ctx)
	case "forms":
		return r.listing(ctx, table, "/api/forms", url.Values{"page[size]": {"100"}}, klaviyoFormRow)
	case "form_versions":
		return r.formVersions(ctx)
	case "form_daily":
		return r.formDaily(ctx, klaviyoLater(r.s.start(), r.now.AddDate(0, -klaviyoMonths, 0)))
	case "custom_metrics":
		return r.listing(ctx, table, "/api/custom-metrics", nil, klaviyoCustomMetricRow)
	case "mapped_metrics":
		return r.listing(ctx, table, "/api/mapped-metrics", url.Values{"include": {"custom-metric,metric"}}, klaviyoMappedMetricRow)
	case "tracking_settings":
		return r.listing(ctx, table, "/api/tracking-settings", nil, klaviyoTrackingRow)
	case "campaign_message_stats":
		return r.campaignStats(ctx, r.s.start())
	case "flow_message_daily":
		return r.flowDaily(ctx, r.s.start())
	case "segment_daily":
		return r.segmentDaily(ctx, r.s.start())
	}
	return invalid("Klaviyo has no table %q", table)
}

// templates writes the templates Klaviyo lists. The list leaves out some that
// a flow message or a campaign variation names and that Klaviyo serves by id,
// so no table declares its template_id a foreign key.
func (r klaviyoRead) templates(ctx context.Context) error {
	query := url.Values{"fields[template]": klaviyoTemplateFields["fields[template]"], "page[size]": {fmt.Sprint(min(10, klaviyoPageCap))}}
	return r.c.list(ctx, klaviyoTemplatePath, query, func(p klaviyoPage) error {
		if err := r.allowance.spend(); err != nil {
			return err
		}
		for _, template := range p.Data {
			if err := r.put("templates", klaviyoTemplateRow(template)); err != nil {
				return err
			}
		}
		return nil
	})
}

func klaviyoTemplateRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "html": a["html"], "text": a["text"], "name": a["name"], "created": a["created"], "updated": a["updated"]}
}

// listing writes each resource of an extra table's listing, a page against
// its allowance.
func (r klaviyoRead) listing(ctx context.Context, table, path string, query url.Values, row func(klaviyoResource) map[string]any) error {
	return r.c.list(ctx, path, query, func(p klaviyoPage) error {
		if err := r.allowance.spend(); err != nil {
			return err
		}
		for _, res := range p.Data {
			if err := r.put(table, row(res)); err != nil {
				return err
			}
		}
		return nil
	})
}

// formVersions writes every form's versions; a form gone at its first page
// is skipped, one gone at a later page fails the table.
func (r klaviyoRead) formVersions(ctx context.Context) error {
	var forms []string
	err := r.c.list(ctx, "/api/forms", url.Values{"page[size]": {"100"}}, func(p klaviyoPage) error {
		for _, res := range p.Data {
			forms = append(forms, res.ID)
		}
		return r.allowance.spend()
	})
	if err != nil {
		return err
	}
	for _, id := range forms {
		pages := 0
		err := r.c.list(ctx, "/api/forms/"+url.PathEscape(id)+"/form-versions", url.Values{"page[size]": {"100"}}, func(p klaviyoPage) error {
			pages++
			if err := r.allowance.spend(); err != nil {
				return err
			}
			for _, v := range p.Data {
				a := v.Attributes
				if err := r.put("form_versions", map[string]any{"id": v.ID, "form_id": id, "form_type": a["form_type"],
					"variation_name": a["variation_name"], "status": a["status"],
					"ab_test_variation_name": klaviyoValue(a, "ab_test", "variation_name"),
					"created_at":             a["created_at"], "updated_at": a["updated_at"]}); err != nil {
					return err
				}
			}
			return nil
		})
		if errors.Is(err, errKlaviyoNotFound) {
			if pages == 0 {
				continue
			}
			return refused(nil, "Klaviyo stopped listing the versions of form %s partway; Helix will read them again", id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// formDaily writes each form version's statistics by day from from's day, 59
// days a report. A day with nothing is left out.
func (r klaviyoRead) formDaily(ctx context.Context, from time.Time) error {
	first, end := r.days(from)
	r.covers("form_daily", first)
	for day := first; day.Before(end); day = day.AddDate(0, 0, klaviyoSeriesDays) {
		last := klaviyoEarlier(day.AddDate(0, 0, klaviyoSeriesDays), end)
		attributes := map[string]any{"statistics": klaviyoFormStatistics, "interval": "daily",
			"timeframe": map[string]string{"start": klaviyoDay(day), "end": klaviyoDay(last)},
			"group_by":  []string{"form_id", "form_version_id"}}
		err := r.c.report(ctx, "/api/form-series-reports", "form-series-report", attributes, func(out klaviyoReport) error {
			if err := r.allowance.spend(); err != nil {
				return err
			}
			for _, result := range out.Data.Attributes.Results {
				for i, at := range out.Data.Attributes.DateTimes {
					date, ok := klaviyoDate(at, day, last)
					if !ok {
						continue
					}
					row := map[string]any{"date": date, "form_id": klaviyoText(result.Groupings["form_id"]),
						"form_version_id": klaviyoText(result.Groupings["form_version_id"])}
					if !klaviyoFill(row, klaviyoFormStatistics, func(name string) any { return klaviyoAt(klaviyoSeries(result.Statistics[name]), i) }) {
						continue
					}
					if err := r.put("form_daily", row); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func klaviyoFormRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "name": a["name"], "status": a["status"], "ab_test": a["ab_test"],
		"created_at": a["created_at"], "updated_at": a["updated_at"]}
}

func klaviyoCustomMetricRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "name": a["name"], "created": a["created"], "updated": a["updated"],
		"aggregation_method": klaviyoValue(a, "definition", "aggregation_method"),
		"metric_groups":      klaviyoValue(a, "definition", "metric_groups")}
}

func klaviyoMappedMetricRow(r klaviyoResource) map[string]any {
	return map[string]any{"id": r.ID, "updated": r.Attributes["updated"], "metric_id": nilIfEmpty(r.one("metric")),
		"custom_metric_id": nilIfEmpty(r.one("custom-metric"))}
}

func klaviyoTrackingRow(r klaviyoResource) map[string]any {
	row := map[string]any{"id": r.ID}
	for _, name := range []string{"auto_add_parameters", "utm_source", "utm_medium", "utm_campaign", "utm_id", "utm_term", "custom_parameters"} {
		row[name] = r.Attributes[name]
	}
	return row
}

// listMembers writes every list's members who joined after since (zero:
// all of them). A list deleted while it is read is skipped: its rows
// leave with the read.
func (r klaviyoRead) listMembers(ctx context.Context, since time.Time) error {
	var lists []string
	err := r.c.list(ctx, "/api/lists", nil, func(p klaviyoPage) error {
		for _, res := range p.Data {
			lists = append(lists, res.ID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return r.groupMembers(ctx, "lists", "list_members", lists, since, func(string) error { return nil })
}

// segmentMembers writes the chosen segments' members who joined after
// since (zero: all of them). A chosen segment that is gone fails the read:
// its rows would leave as if it had none.
func (r klaviyoRead) segmentMembers(ctx context.Context, since time.Time) error {
	return r.groupMembers(ctx, "segments", "segment_members", r.s.SegmentIDs, since, func(id string) error {
		return refused(nil, "Klaviyo has no segment %s; choose segments this account has", id)
	})
}

// groupMembers writes to table the members of the lists or segments ids
// names, klaviyoGroupsAtOnce of them at once under their shared pace. gone is
// what one that no longer exists ends the read with, nil to skip it.
func (r klaviyoRead) groupMembers(ctx context.Context, group, table string, ids []string, since time.Time, gone func(id string) error) error {
	write := r.locked(table)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(klaviyoGroupsAtOnce)
	for _, id := range ids {
		g.Go(func() error {
			err := r.c.members(gctx, group, id, since, write)
			if errors.Is(err, errKlaviyoNotFound) {
				return gone(id)
			}
			return err
		})
	}
	return g.Wait()
}

// campaigns writes the campaigns filter names (empty: all of them) and
// their audiences; changed replaces each campaign's audiences in a change
// read.
func (r klaviyoRead) campaigns(ctx context.Context, filter string, changed bool) error {
	query := url.Values{"include": {"campaign-audiences"}, "page[size]": {fmt.Sprint(min(100, klaviyoPageCap))}}
	if filter != "" {
		query.Set("filter", filter)
	}
	return r.c.list(ctx, "/api/campaigns", query, func(p klaviyoPage) error {
		audiences := p.included("campaign-audience")
		for _, campaign := range p.Data {
			if err := r.put("campaigns", klaviyoCampaignRow(campaign)); err != nil {
				return err
			}
			if changed {
				if err := r.deleteWhere("campaign_audiences", "campaign_id", campaign.ID); err != nil {
					return err
				}
			}
			for _, id := range campaign.many("campaign-audiences") {
				if a, ok := audiences[id]; ok {
					if err := r.put("campaign_audiences", klaviyoAudienceRow(campaign.ID, a)); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// campaignMessages writes the campaign messages filter names (empty: all
// of them) and their variations; changed replaces each message's
// variations in a change read.
func (r klaviyoRead) campaignMessages(ctx context.Context, filter string, changed bool) error {
	query := url.Values{"include": {"campaign-variations"}, "page[size]": {fmt.Sprint(min(100, klaviyoPageCap))}}
	if filter != "" {
		query.Set("filter", filter)
	}
	return r.c.list(ctx, "/api/campaign-messages", query, func(p klaviyoPage) error {
		variations := p.included("campaign-variation")
		for _, m := range p.Data {
			if err := r.put("campaign_messages", klaviyoMessageRow(m)); err != nil {
				return err
			}
			if changed {
				if err := r.deleteWhere("campaign_variations", "message_id", m.ID); err != nil {
					return err
				}
			}
			for _, id := range m.many("campaign-variations") {
				if v, ok := variations[id]; ok {
					if err := r.put("campaign_variations", klaviyoVariationRow(m.ID, v)); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// klaviyoSendActions are the flow actions that send a message: only they
// have flow messages.
var klaviyoSendActions = []string{"send-email", "send-sms", "send-mobile-push", "send-webhook", "send-internal-alert", "send-whatsapp"}

// flows writes the flows filter names (empty: all of them), live and
// archived (Klaviyo lists archived flows only when asked for them), their
// actions and their send actions' messages (one listing an action, only
// when r writes flow_messages); changed replaces each flow's actions in a
// change read, and keeps its messages: daily statistics still name those
// no listing gives any more. A flow's actions come included with it; one
// whose actions aren't all included has them listed on their own.
func (r klaviyoRead) flows(ctx context.Context, filter string, changed bool) error {
	type send struct{ action, flow string }
	var sends []send
	// writeActions writes a flow's actions and keeps its sends.
	writeActions := func(flow string, actions []klaviyoResource) error {
		for _, a := range actions {
			row := klaviyoActionRow(flow, a)
			if err := r.put("flow_actions", row); err != nil {
				return err
			}
			if slices.Contains(klaviyoSendActions, klaviyoText(row["action_type"])) {
				sends = append(sends, send{a.ID, flow})
			}
		}
		return nil
	}
	for _, archived := range []bool{false, true} {
		query := url.Values{"include": {"flow-actions"}, "page[size]": {fmt.Sprint(min(50, klaviyoPageCap))}}
		var terms []string
		if archived {
			terms = append(terms, "equals(archived,true)")
		}
		if filter != "" {
			// Klaviyo refuses a date filter on flows unless the sort is by
			// the same field ("sort field must also match or be omitted",
			// though omitting it is refused too).
			terms = append(terms, filter)
			query.Set("sort", "updated")
		}
		if len(terms) > 0 {
			query.Set("filter", strings.Join(terms, ","))
		}
		var partial []string
		err := r.c.list(ctx, "/api/flows", query, func(p klaviyoPage) error {
			included := p.included("flow-action")
			for _, flow := range p.Data {
				if err := r.put("flows", klaviyoFlowRow(flow)); err != nil {
					return err
				}
				if changed {
					if err := r.deleteWhere("flow_actions", "flow_id", flow.ID); err != nil {
						return err
					}
				}
				ids := flow.many("flow-actions")
				actions := make([]klaviyoResource, 0, len(ids))
				for _, id := range ids {
					if a, ok := included[id]; ok {
						actions = append(actions, a)
					}
				}
				if len(actions) < len(ids) {
					partial = append(partial, flow.ID)
					continue
				}
				if err := writeActions(flow.ID, actions); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, flow := range partial {
			var actions []klaviyoResource
			err := r.c.list(ctx, "/api/flows/"+url.PathEscape(flow)+"/flow-actions",
				url.Values{"page[size]": {fmt.Sprint(min(50, klaviyoPageCap))}}, func(p klaviyoPage) error {
					actions = append(actions, p.Data...)
					return nil
				})
			if errors.Is(err, errKlaviyoNotFound) {
				continue // the flow was deleted since it was listed
			}
			if err != nil {
				return err
			}
			if err := writeActions(flow, actions); err != nil {
				return err
			}
		}
	}
	if r.write["flow_messages"] == nil {
		return nil
	}
	for _, s := range sends {
		err := r.c.list(ctx, "/api/flow-actions/"+url.PathEscape(s.action)+"/flow-messages",
			url.Values{"page[size]": {fmt.Sprint(min(50, klaviyoPageCap))}}, func(p klaviyoPage) error {
				for _, m := range p.Data {
					if err := r.put("flow_messages", klaviyoFlowMessageRow(s.action, s.flow, m)); err != nil {
						return err
					}
					r.listed[m.ID] = true
				}
				return nil
			})
		if errors.Is(err, errKlaviyoNotFound) {
			continue // the action was deleted since its flow was listed
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// unlistedMessages writes, read by ID, the flow messages the flow report
// named that no send action listed. One Klaviyo no longer has stays out.
// A change read's report covers 30 days: older rows stored without their
// message get it at the next full read, not by spending reports on one now.
func (r klaviyoRead) unlistedMessages(ctx context.Context) error {
	if r.write["flow_messages"] == nil {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(r.reported)) {
		if r.listed[id] {
			continue
		}
		var out struct {
			Data klaviyoResource `json:"data"`
		}
		path := "/api/flow-messages/" + url.PathEscape(id)
		raw, err := r.c.do(ctx, http.MethodGet, path+"?include=flow-action", nil)
		if errors.Is(err, errKlaviyoNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("decode klaviyo %s: %w", path, err)
		}
		row := klaviyoFlowMessageRow(out.Data.one("flow-action"), r.reported[id], out.Data)
		if err := r.put("flow_messages", row); err != nil {
			return err
		}
	}
	return nil
}

// deleteWhere removes table's rows whose column holds value, in a change
// read that writes table.
func (r klaviyoRead) deleteWhere(table, column, value string) error {
	if r.changes == nil || r.write[table] == nil {
		return nil
	}
	return r.changes.DeleteWhere(table, column, value)
}

// events writes the chosen metrics' events from from to now, each metric
// read in klaviyoProfileRanges ranges at once when whole is set (a full
// read), else as one (a change read's last days).
func (r klaviyoRead) events(ctx context.Context, from time.Time, whole bool) error {
	r.covers("events", from)
	write := r.locked("events")
	for _, metric := range r.s.EventMetricIDs {
		ranges := [][2]time.Time{{from, r.now.Add(time.Minute)}}
		if whole {
			ranges = klaviyoSplit(from, r.now.Add(time.Minute), klaviyoProfileRanges)
		}
		g, gctx := errgroup.WithContext(ctx)
		for _, span := range ranges {
			g.Go(func() error {
				filter := fmt.Sprintf(`equals(metric_id,"%s"),greater-or-equal(datetime,%s),less-than(datetime,%s)`,
					metric, klaviyoTime(span[0]), klaviyoTime(span[1]))
				query := url.Values{"filter": {filter}, "include": {"attributions"}, "page[size]": {fmt.Sprint(min(1000, klaviyoPageCap))}}
				return r.c.list(gctx, "/api/events", query, func(p klaviyoPage) error {
					attributions := map[string]klaviyoResource{}
					for _, a := range p.Included {
						if a.Type == "attribution" {
							if event := a.one("event"); event != "" && attributions[event].ID == "" {
								attributions[event] = a
							}
						}
					}
					for _, e := range p.Data {
						if err := write(klaviyoEventRow(metric, e, attributions[e.ID])); err != nil {
							return err
						}
					}
					return nil
				})
			})
		}
		if err := g.Wait(); err != nil {
			return err
		}
	}
	return nil
}

// locked is table's writer, safe for reads that page at once.
func (r klaviyoRead) locked(table string) func(map[string]any) error {
	var mu sync.Mutex
	return func(row map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		return r.put(table, row)
	}
}

// klaviyoSplit splits [from, to) into n ranges of equal length, the last
// ending at to.
func klaviyoSplit(from, to time.Time, n int) [][2]time.Time {
	step := to.Sub(from) / time.Duration(n)
	if step < time.Second {
		return [][2]time.Time{{from, to}}
	}
	out := make([][2]time.Time, n)
	for i := range out {
		out[i] = [2]time.Time{from.Add(step * time.Duration(i)).Truncate(time.Second), from.Add(step * time.Duration(i+1)).Truncate(time.Second)}
	}
	out[0][0], out[n-1][1] = from, to
	return out
}

// klaviyoTime is a time as Klaviyo's filters take it, in UTC to the second.
func klaviyoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// klaviyoDay is a day as a report's timeframe or an aggregate's filter
// takes it: its midnight, read in the account's time zone.
func klaviyoDay(day time.Time) string { return day.Format("2006-01-02T00:00:00") }

// klaviyoLater is the later of a and b.
func klaviyoLater(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// klaviyoZone is the account's time zone, which Klaviyo reads its days and
// months in (UTC when it names none Go knows).
func klaviyoZone(acct klaviyoAccount) (string, *time.Location) {
	name := cmp.Or(acct.Timezone, "UTC")
	zone, err := time.LoadLocation(name)
	if err != nil {
		return name, time.UTC
	}
	return name, zone
}

// klaviyoAggregate is one page of a metric aggregate's answer: its dates,
// each group's dimensions (the values of the by it was asked by) and series
// of measurements, and the next page's link, which Klaviyo's reference
// leaves out of the answer it describes and its API gives at the top.
type klaviyoAggregate struct {
	Data struct {
		Attributes struct {
			Dates []string `json:"dates"`
			Data  []struct {
				Dimensions   []string         `json:"dimensions"`
				Measurements map[string][]any `json:"measurements"`
			} `json:"data"`
		} `json:"attributes"`
		Links klaviyoLinks `json:"links"`
	} `json:"data"`
	Links klaviyoLinks `json:"links"`
}

// aggregate reads metric's count, value and uniques from the midnight of
// from to that of to (days, read in the account's time zone), by interval
// ("day" or "month") and by the dimensions by names (none: one group),
// handing each to each: the group's dimensions ("" for each it lacks), the
// date of its interval's first day in the zone (YYYY-MM-DD, from to to),
// and each measurement's value. A date with nothing is left out. Each page
// is a request of allowance.
func (c *klaviyoClient) aggregate(ctx context.Context, allowance *klaviyoAllowance, metric string, by []string, interval string, from, to time.Time,
	each func(dims []string, date string, values map[string]any) error) error {
	acct, err := c.account(ctx)
	if err != nil {
		return err
	}
	name, zone := klaviyoZone(acct)
	attributes := map[string]any{"metric_id": metric, "measurements": klaviyoMeasurements, "interval": interval,
		"filter":   []string{"greater-or-equal(datetime," + klaviyoDay(from) + ")", "less-than(datetime," + klaviyoDay(to) + ")"},
		"timezone": name, "page_size": klaviyoGroups}
	if len(by) > 0 {
		attributes["by"] = by
	}
	return c.aggregatePages(ctx, allowance, attributes, func(page klaviyoAggregate) error {
		return page.each(len(by), from, to, zone, each)
	})
}

// each hands on every group's values at each of the page's dates from from
// to to, as aggregate says, a group naming dimensions of them.
func (a klaviyoAggregate) each(dimensions int, from, to time.Time, zone *time.Location,
	each func(dims []string, date string, values map[string]any) error) error {
	for _, group := range a.Data.Attributes.Data {
		dims := make([]string, dimensions)
		copy(dims, group.Dimensions)
		for i, at := range a.Data.Attributes.Dates {
			// Klaviyo names each interval by its first midnight in the zone
			// asked for, as a UTC time (London's 1 September is
			// 2026-08-31T23:00:00+00:00).
			midnight, err := time.Parse(time.RFC3339, at)
			if err != nil {
				continue
			}
			date, ok := klaviyoDate(midnight.In(zone).Format(time.DateOnly), from, to)
			if !ok {
				continue
			}
			values := map[string]any{}
			if !klaviyoFill(values, klaviyoMeasurements, func(name string) any { return klaviyoAt(group.Measurements[name], i) }) {
				continue
			}
			if err := each(dims, date, values); err != nil {
				return err
			}
		}
	}
	return nil
}

// aggregatePages hands every page of a metric aggregate to each: the same
// request with the cursor its next page's link names (page_cursor). A page
// without dates shares those of the page before it.
//
// A full first page that names no next one either holds every group or
// hides the rest. The answer says nothing of which, so the first such page
// a client meets is asked for again a group smaller: a next page then shows
// that Klaviyo names one when there is one, and that the full page was the
// whole answer. An answer that hides groups is refused, never read in part.
func (c *klaviyoClient) aggregatePages(ctx context.Context, allowance *klaviyoAllowance, attributes map[string]any, each func(klaviyoAggregate) error) error {
	read := func(attributes map[string]any) (klaviyoAggregate, string, error) {
		var page klaviyoAggregate
		if err := allowance.spend(); err != nil {
			return page, "", err
		}
		if err := c.post(ctx, "/api/metric-aggregates", "metric-aggregate", attributes, &page); err != nil {
			return page, "", err
		}
		next, err := c.cursor(cmp.Or(page.Links.Next, page.Data.Links.Next))
		if next != "" {
			c.named.Store(true)
		}
		return page, next, err
	}
	var (
		dates  []string
		cursor string
	)
	attributes = maps.Clone(attributes)
	for {
		page, next, err := read(attributes)
		if err != nil {
			return err
		}
		if next == "" && len(page.Data.Attributes.Data) >= klaviyoGroups && !c.named.Load() {
			smaller := maps.Clone(attributes)
			smaller["page_size"] = klaviyoGroups - 1
			_, more, err := read(smaller)
			if err != nil {
				return err
			}
			if more == "" {
				return refused(nil, "Klaviyo answered %d groups of a metric and didn't say whether it holds more; nothing of it was written", klaviyoGroups)
			}
		}
		if len(page.Data.Attributes.Dates) == 0 {
			page.Data.Attributes.Dates = dates
		}
		dates = page.Data.Attributes.Dates
		if err := each(page); err != nil {
			return err
		}
		switch next {
		case "":
			return nil
		case cursor:
			return refused(nil, "Klaviyo named the same page of a metric twice; nothing of it was written")
		}
		cursor, attributes["page_cursor"] = next, next
	}
}

// cursor is the page cursor a next page's link names, "" without a link.
func (c *klaviyoClient) cursor(link string) (string, error) {
	target, err := c.next(link)
	if err != nil || target == "" {
		return "", err
	}
	next, err := url.Parse(target)
	if err != nil {
		return "", refused(err, "Klaviyo sent a page link Helix can't read")
	}
	cursor := cmp.Or(next.Query().Get("page[cursor]"), next.Query().Get("page_cursor"))
	if cursor == "" {
		return "", refused(nil, "Klaviyo sent a page link without a cursor")
	}
	return cursor, nil
}

// metricDaily writes every metric's count, value and uniques by day, from
// from's day, a year a request, in the account's time zone. A day with
// nothing is left out.
func (r klaviyoRead) metricDaily(ctx context.Context, from time.Time) error {
	var metrics []string
	err := r.c.list(ctx, "/api/metrics", nil, func(p klaviyoPage) error {
		for _, m := range p.Data {
			metrics = append(metrics, m.ID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	first, _ := r.days(from)
	r.covers("metric_daily", first)
	return r.daily(ctx, from, metrics, nil, func(metric string, _ []string, date string, row map[string]any) error {
		row["metric_id"], row["date"] = metric, date
		return r.put("metric_daily", row)
	})
}

// klaviyoChannelMetrics are the metrics metric_channel_daily reads: the
// chosen event metrics and the conversion metric.
func klaviyoChannelMetrics(s KlaviyoSettings) []string {
	metrics := slices.Clone(s.EventMetricIDs)
	if s.ConversionMetricID != "" && !slices.Contains(metrics, s.ConversionMetricID) {
		metrics = append(metrics, s.ConversionMetricID)
	}
	slices.Sort(metrics)
	return metrics
}

// metricChannelDaily writes the chosen and conversion metrics' count, value
// and uniques by day and by the channel Klaviyo attributes each event to
// ($attributed_channel: email, sms, push…), from the history start, a year
// a request. Klaviyo groups no unattributed event there, so a day's rows sum
// to its attributed part of metric_daily.
func (r klaviyoRead) metricChannelDaily(ctx context.Context) error {
	r.covers("metric_channel_daily", r.s.start())
	return r.daily(ctx, r.s.start(), klaviyoChannelMetrics(r.s), []string{"$attributed_channel"},
		func(metric string, dims []string, date string, row map[string]any) error {
			row["metric_id"], row["date"], row["channel"] = metric, date, dims[0]
			return r.put("metric_channel_daily", row)
		})
}

// daily reads each of metrics by day from from's day to the report's end,
// a year a request, by the dimensions by names, writing each group's day
// as write makes its row of the measurements.
func (r klaviyoRead) daily(ctx context.Context, from time.Time, metrics, by []string,
	write func(metric string, dims []string, date string, row map[string]any) error) error {
	first, end := r.days(from)
	for _, metric := range metrics {
		for day := first; day.Before(end); day = day.AddDate(0, 0, klaviyoAggregateDays) {
			last := klaviyoEarlier(day.AddDate(0, 0, klaviyoAggregateDays), end)
			err := r.c.aggregate(ctx, r.allowance, metric, by, "day", day, last, func(dims []string, date string, values map[string]any) error {
				return write(metric, dims, date, values)
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// klaviyoFirstMonth is the first whole month from day: its month when day
// is the first, else the next. A monthly row never counts part of a month.
func klaviyoFirstMonth(day time.Time) time.Time {
	month := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	if day.Day() != 1 {
		month = month.AddDate(0, 1, 0)
	}
	return month
}

// messageMonthly writes, by message and calendar month in the account's
// time zone, the count, value and uniques of each of Klaviyo's own metrics
// (Received, Opened, Clicked Email and the rest) by the message an event
// names ($message), and of the conversion metric, when it isn't one of
// them, by the message Klaviyo attributes it to ($attributed_message). It
// reads this month, whose rows are its days so far, and the
// klaviyoMessageMonths before it, from the history start's first whole
// month on: up to klaviyoAggregateMonths a request, however far back the
// history goes. Older months stay as the table holds them (keepWhere); a
// connection or a conversion metric new to Foundry has none.
func (r klaviyoRead) messageMonthly(ctx context.Context) error {
	type read struct{ metric, by string }
	var reads []read
	err := r.c.list(ctx, "/api/metrics", nil, func(p klaviyoPage) error {
		for _, m := range p.Data {
			if klaviyoString(m.Attributes, "integration", "name") == "Klaviyo" {
				reads = append(reads, read{m.ID, "$message"})
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if conversion := r.s.ConversionMetricID; conversion != "" && !slices.ContainsFunc(reads, func(x read) bool { return x.metric == conversion }) {
		reads = append(reads, read{conversion, "$attributed_message"})
	}
	acct, err := r.c.account(ctx)
	if err != nil {
		return err
	}
	_, zone := klaviyoZone(acct)
	now := r.now.In(zone)
	this := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	first, end := this.AddDate(0, -klaviyoMessageMonths, 0), this.AddDate(0, 1, 0)
	start := klaviyoFirstMonth(r.s.start())
	if start.After(first) {
		first = start
	}
	coversKeeping(r.rows["metric_message_monthly"], first, now, start)
	for _, x := range reads {
		for m := start; m.Before(first); m = m.AddDate(0, 1, 0) {
			if err := keepWhere(r.rows["metric_message_monthly"], "metric_month", x.metric+":"+m.Format("2006-01")); err != nil {
				return err
			}
		}
		for m := first; m.Before(end); m = m.AddDate(0, klaviyoAggregateMonths, 0) {
			err := r.c.aggregate(ctx, r.allowance, x.metric, []string{x.by}, "month", m, klaviyoEarlier(m.AddDate(0, klaviyoAggregateMonths, 0), end),
				func(dims []string, date string, row map[string]any) error {
					month := date[:7]
					row["metric_id"], row["message_id"], row["month"], row["grouping"] = x.metric, dims[0], month, x.by
					row["metric_month"] = x.metric + ":" + month
					return r.put("metric_message_monthly", row)
				})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// coupons hands every coupon to each. Each page is a request of the read's
// allowance.
func (r klaviyoRead) coupons(ctx context.Context, each func(klaviyoResource) error) error {
	return r.c.list(ctx, "/api/coupons", url.Values{"page[size]": {fmt.Sprint(min(100, klaviyoPageCap))}}, func(p klaviyoPage) error {
		if err := r.allowance.spend(); err != nil {
			return err
		}
		for _, c := range p.Data {
			if err := each(c); err != nil {
				return err
			}
		}
		return nil
	})
}

// couponCodes writes every coupon's codes. Klaviyo lists codes a coupon at
// a time, neither sorted nor counted, so only reading them says how many
// there are: each page is a request of the read's allowance. A coupon
// deleted while it is read is skipped: its codes leave with the read.
func (r klaviyoRead) couponCodes(ctx context.Context) error {
	var ids []string
	if err := r.coupons(ctx, func(c klaviyoResource) error {
		ids = append(ids, c.ID)
		return nil
	}); err != nil {
		return err
	}
	for _, id := range ids {
		err := r.c.list(ctx, "/api/coupons/"+url.PathEscape(id)+"/coupon-codes",
			url.Values{"page[size]": {fmt.Sprint(min(100, klaviyoPageCap))}}, func(p klaviyoPage) error {
				if err := r.allowance.spend(); err != nil {
					return err
				}
				for _, code := range p.Data {
					if err := r.put("coupon_codes", klaviyoCouponCodeRow(id, code)); err != nil {
						return err
					}
				}
				return nil
			})
		if errors.Is(err, errKlaviyoNotFound) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// klaviyoEarlier is the earlier of a and b.
func klaviyoEarlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// klaviyoDate is the day a report names at, YYYY-MM-DD in the account's
// time zone, when it falls in [from, to). A series report names each day
// by its date in the account's zone, written as a UTC midnight.
func klaviyoDate(at string, from, to time.Time) (string, bool) {
	if len(at) < 10 {
		return "", false
	}
	date := at[:10]
	day, err := time.Parse(time.DateOnly, date)
	return date, err == nil && !day.Before(from) && day.Before(to)
}

// klaviyoAt is the i-th value of a series, nil past its end.
func klaviyoAt(series []any, i int) any {
	if i < len(series) {
		return series[i]
	}
	return nil
}

// klaviyoFill sets row's names to value's, and says whether any is a
// number other than zero: a report's row of nothing isn't kept.
func klaviyoFill(row map[string]any, names []string, value func(string) any) bool {
	kept := false
	for _, name := range names {
		v := value(name)
		row[name] = v
		if n, ok := v.(float64); ok && n != 0 {
			kept = true
		}
	}
	return kept
}

// klaviyoReport is one page of a report's answer: each group's statistics
// (a value, or a series by date_times), the series' dates, and the next
// page's link.
type klaviyoReport struct {
	Data struct {
		Attributes struct {
			Results []struct {
				Groupings  map[string]any `json:"groupings"`
				Statistics map[string]any `json:"statistics"`
			} `json:"results"`
			DateTimes []string `json:"date_times"`
		} `json:"attributes"`
	} `json:"data"`
	Links klaviyoLinks `json:"links"`
}

// klaviyoMessagesUndated counts the campaign messages a read left out of
// campaign_message_stats for want of a send time it reads (campaignStats).
var klaviyoMessagesUndated = promauto.NewCounter(prometheus.CounterOpts{
	Name: "foundry_connector_klaviyo_messages_undated_total",
	Help: "Klaviyo campaign messages sent or being sent that a read left out of campaign_message_stats because Klaviyo gave no send time Helix reads.",
})

// klaviyoSentStatuses are the statuses of campaign messages that may have
// reached recipients: one cancelled while it was sent did too.
var klaviyoSentStatuses = []string{"sent", "sending", "cancelled"}

// klaviyoDating is how klaviyoSentAt dates a campaign message.
type klaviyoDating int

const (
	// klaviyoDated is a message dated by a send time.
	klaviyoDated klaviyoDating = iota
	// klaviyoNeverSent is a cancelled message with no send time, cancelled
	// before it was scheduled.
	klaviyoNeverSent
	// klaviyoUndated is any other message without a send time Helix reads.
	klaviyoUndated
)

// klaviyoSentAt is when a campaign message was sent: its send time, else
// the first of its variations' send times (send_times, keyed by variation
// id, each a time or a send-time object's datetime: an A/B send-time test
// or send-time optimization has no one send time). A message with neither
// is never dated by a guess that would leave its sends out of its report:
// a cancelled one is klaviyoNeverSent, any other klaviyoUndated, with why.
func klaviyoSentAt(m klaviyoResource) (at time.Time, dating klaviyoDating, why string) {
	if sent, err := time.Parse(time.RFC3339, klaviyoString(m.Attributes, "definition", "send_options", "send_time")); err == nil {
		return sent, klaviyoDated, ""
	}
	times, _ := klaviyoValue(m.Attributes, "definition", "send_options", "send_times").(map[string]any)
	for _, v := range times {
		if v == nil { // a variation not scheduled
			continue
		}
		text := klaviyoText(v)
		if object, isObject := v.(map[string]any); isObject {
			text = klaviyoText(object["datetime"])
		}
		t, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return time.Time{}, klaviyoUndated, fmt.Sprintf("a send time Helix can't read (%v)", v)
		}
		if at.IsZero() || t.Before(at) {
			at = t
		}
	}
	switch {
	case !at.IsZero():
		return at, klaviyoDated, ""
	case klaviyoString(m.Attributes, "definition", "status") == "cancelled":
		return time.Time{}, klaviyoNeverSent, ""
	}
	return time.Time{}, klaviyoUndated, "no send time"
}

// campaignStats writes each campaign message's statistics by channel, of
// messages sent, being sent or cancelled from from's day to the report's
// end (klaviyoSentAt). A message Helix can't date (klaviyoUndated) is in
// no report: it is left out of the table alone, logged and counted
// (klaviyoMessagesUndated), so one shape Helix doesn't read never stops
// the rest of the account's sync.
// Messages are read in batches of up to 100 sent within klaviyoBatchSpan
// days, each batch one report whose year starts the day before its first
// send, so every message is in exactly one report however Klaviyo dates
// its sends. A row's campaign_id is its message's campaign relationship,
// null when the message has none: a report filtered by message gives the
// message's id as its campaign_id grouping too.
func (r klaviyoRead) campaignStats(ctx context.Context, from time.Time) error {
	first, end := r.days(from)
	r.covers("campaign_message_stats", first)
	type sent struct {
		id string
		at time.Time
	}
	var messages []sent
	// campaignByMessage is each message listed and its campaign ("" for
	// none); a message whose status moved mid-read is listed twice.
	campaignByMessage := map[string]string{}
	var undated []string
	for _, status := range klaviyoSentStatuses {
		query := url.Values{"filter": {`equals(status,"` + status + `")`}, "page[size]": {fmt.Sprint(min(100, klaviyoPageCap))}}
		err := r.c.list(ctx, "/api/campaign-messages", query, func(p klaviyoPage) error {
			for _, m := range p.Data {
				if _, seen := campaignByMessage[m.ID]; seen {
					continue
				}
				at, dating, why := klaviyoSentAt(m)
				switch {
				case dating == klaviyoUndated:
					campaignByMessage[m.ID] = m.one("campaign")
					undated = append(undated, m.ID+": "+why)
				// A message dated past the report's end, a cancelled one
				// that was scheduled ahead, has no statistics yet.
				case dating == klaviyoDated && !at.Before(first) && !at.After(end):
					campaignByMessage[m.ID] = m.one("campaign")
					messages = append(messages, sent{m.ID, at})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if len(undated) > 0 {
		klaviyoMessagesUndated.Add(float64(len(undated)))
		log.From(ctx).Warn("klaviyo: campaign messages without a send time Helix reads are left out of campaign_message_stats",
			"skipped", len(undated), "messages", undated[:min(len(undated), 10)])
	}
	slices.SortFunc(messages, func(a, b sent) int { return cmp.Or(a.at.Compare(b.at), strings.Compare(a.id, b.id)) })
	for len(messages) > 0 {
		n := 1
		for n < len(messages) && n < klaviyoBatch && messages[n].at.Sub(messages[0].at) < klaviyoBatchSpan*24*time.Hour {
			n++
		}
		ids := make([]string, n)
		for i := range ids {
			ids[i] = messages[i].id
		}
		start := messages[0].at.UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
		attributes := map[string]any{"statistics": append(slices.Clone(klaviyoStatistics), klaviyoTextStatistics...),
			"timeframe":            map[string]string{"start": klaviyoDay(start), "end": klaviyoDay(klaviyoEarlier(start.AddDate(0, 0, 364), end))},
			"conversion_metric_id": r.s.ConversionMetricID,
			"filter":               "contains-any(campaign_message_id," + string(encodeJSON(ids)) + ")"}
		err := r.c.messageReport(ctx, "/api/campaign-values-reports", "campaign-values-report", attributes, func(out klaviyoReport) error {
			for _, result := range out.Data.Attributes.Results {
				messageID := klaviyoText(result.Groupings["campaign_message_id"])
				row := map[string]any{"campaign_message_id": messageID, "campaign_id": nilIfEmpty(campaignByMessage[messageID]),
					"send_channel": klaviyoText(result.Groupings["send_channel"])}
				klaviyoFill(row, append(slices.Clone(klaviyoStatistics), klaviyoTextStatistics...), func(name string) any { return result.Statistics[name] })
				if err := r.put("campaign_message_stats", row); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		messages = messages[n:]
	}
	return nil
}

// flowMonthly writes each flow message's statistics by channel and calendar
// month in the account's time zone, from the history start to this month but
// no more than klaviyoMonths: a report a month, as Klaviyo counts uniques
// within the window asked for. A first window in the history start's month
// starts on its day.
func (r klaviyoRead) flowMonthly(ctx context.Context) error {
	acct, err := r.c.account(ctx)
	if err != nil {
		return err
	}
	_, zone := klaviyoZone(acct)
	now := r.now.In(zone)
	_, end := r.days(r.s.start())
	start := klaviyoLater(r.s.start(), time.Date(now.Year(), now.Month()-klaviyoMonths+1, 1, 0, 0, 0, 0, time.UTC))
	r.covers("flow_message_monthly", start)
	for m := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC); ; m = m.AddDate(0, 1, 0) {
		month := m.Format("2006-01")
		if month > now.Format("2006-01") {
			return nil
		}
		// Klaviyo reads a window's end up to the end of its hour, so one
		// ending at the next month's midnight would hold that month's first hour.
		from := klaviyoDay(klaviyoLater(m, start))
		to := klaviyoEarlier(m.AddDate(0, 1, 0), end).Add(-time.Second).Format("2006-01-02T15:04:05")
		attributes := map[string]any{"statistics": klaviyoStatistics,
			"timeframe":            map[string]string{"start": from, "end": to},
			"conversion_metric_id": r.s.ConversionMetricID}
		err := r.c.messageReport(ctx, "/api/flow-values-reports", "flow-values-report", attributes, func(out klaviyoReport) error {
			if err := r.allowance.spend(); err != nil {
				return err
			}
			for _, result := range out.Data.Attributes.Results {
				row := map[string]any{"flow_message_id": klaviyoText(result.Groupings["flow_message_id"]),
					"send_channel": klaviyoText(result.Groupings["send_channel"]), "month": month,
					"flow_id": klaviyoNull(result.Groupings["flow_id"]), "window_start": from, "window_end": to,
					"conversion_metric_id": r.s.ConversionMetricID}
				klaviyoFill(row, klaviyoStatistics, func(name string) any { return result.Statistics[name] })
				if err := r.put("flow_message_monthly", row); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
}

// flowDaily writes each flow message's statistics by channel and day, from
// from's day, 59 days a report. A day with nothing is left out.
func (r klaviyoRead) flowDaily(ctx context.Context, from time.Time) error {
	first, end := r.days(from)
	r.covers("flow_message_daily", first)
	for day := first; day.Before(end); day = day.AddDate(0, 0, klaviyoSeriesDays) {
		last := klaviyoEarlier(day.AddDate(0, 0, klaviyoSeriesDays), end)
		attributes := map[string]any{"statistics": klaviyoStatistics, "interval": "daily",
			"timeframe":            map[string]string{"start": klaviyoDay(day), "end": klaviyoDay(last)},
			"conversion_metric_id": r.s.ConversionMetricID}
		err := r.c.messageReport(ctx, "/api/flow-series-reports", "flow-series-report", attributes, func(out klaviyoReport) error {
			for _, result := range out.Data.Attributes.Results {
				for i, at := range out.Data.Attributes.DateTimes {
					date, ok := klaviyoDate(at, day, last)
					if !ok {
						continue
					}
					row := map[string]any{"flow_message_id": klaviyoText(result.Groupings["flow_message_id"]),
						"send_channel": klaviyoText(result.Groupings["send_channel"]), "date": date,
						"flow_id": klaviyoNull(result.Groupings["flow_id"])}
					if !klaviyoFill(row, klaviyoStatistics, func(name string) any { return klaviyoAt(klaviyoSeries(result.Statistics[name]), i) }) {
						continue
					}
					if err := r.put("flow_message_daily", row); err != nil {
						return err
					}
					if id := klaviyoText(result.Groupings["flow_message_id"]); id != "" {
						r.reported[id] = klaviyoText(result.Groupings["flow_id"])
					}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// segmentDaily writes the chosen segments' (none chosen: every segment's)
// membership by day, from from's day but never before Klaviyo keeps
// segment reports, 59 days and 100 segments a report. A day with nothing
// is left out.
func (r klaviyoRead) segmentDaily(ctx context.Context, from time.Time) error {
	if from.Before(klaviyoSegmentDataFrom) {
		from = klaviyoSegmentDataFrom
	}
	segments := r.s.SegmentIDs
	if len(segments) == 0 {
		var err error
		if segments, err = r.c.segmentIDs(ctx); err != nil {
			return err
		}
	}
	first, end := r.days(from)
	r.covers("segment_daily", first)
	for chunk := range slices.Chunk(segments, klaviyoMaxSegments) {
		for day := first; day.Before(end); day = day.AddDate(0, 0, klaviyoSeriesDays) {
			last := klaviyoEarlier(day.AddDate(0, 0, klaviyoSeriesDays), end)
			attributes := map[string]any{"statistics": klaviyoSegmentStatistics, "interval": "daily",
				"timeframe": map[string]string{"start": klaviyoDay(day), "end": klaviyoDay(last)},
				"filter":    "any(segment_id," + string(encodeJSON(chunk)) + ")"}
			err := r.c.report(ctx, "/api/segment-series-reports", "segment-series-report", attributes, func(out klaviyoReport) error {
				for _, result := range out.Data.Attributes.Results {
					for i, at := range out.Data.Attributes.DateTimes {
						date, ok := klaviyoDate(at, day, last)
						if !ok {
							continue
						}
						row := map[string]any{"segment_id": klaviyoText(result.Groupings["segment_id"]), "date": date}
						if !klaviyoFill(row, klaviyoSegmentStatistics, func(name string) any { return klaviyoAt(klaviyoSeries(result.Statistics[name]), i) }) {
							continue
						}
						if err := r.put("segment_daily", row); err != nil {
							return err
						}
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// klaviyoSeries is a statistic's series, none when it isn't one.
func klaviyoSeries(v any) []any {
	series, _ := v.([]any)
	return series
}

// klaviyoClient is one read's requests, paced under Klaviyo's limits, and
// the account it learned once.
type klaviyoClient struct {
	k    *klaviyoKind
	key  string
	pace [klaviyoFamilies]*rate.Limiter
	mu   sync.Mutex
	acct *klaviyoAccount
	// named says an aggregate's answer has named a next page (aggregatePages).
	named atomic.Bool
	// unadded are the report paths that refused klaviyoAddedStatistics.
	unadded map[string]bool
}

func (k *klaviyoKind) client(src Source) *klaviyoClient {
	c := &klaviyoClient{k: k, key: strings.TrimSpace(src.Secret), unadded: map[string]bool{}}
	for f := range c.pace {
		c.pace[f] = rate.NewLimiter(klaviyoPaces[f], 1)
	}
	return c
}

// errKlaviyoDenied is Klaviyo refusing the key a read (403): it lacks a
// scope. errKlaviyoNotFound is a resource that is gone (404), and
// errKlaviyoInvalid a request Klaviyo doesn't take as it is (400).
var (
	errKlaviyoDenied   = errors.New("klaviyo denied the key the read")
	errKlaviyoNotFound = errors.New("klaviyo has no such resource")
	errKlaviyoInvalid  = errors.New("klaviyo takes no such request")
)

// do sends one request: a GET of target (a path and query) or, with body,
// a POST of it, which only reads. Rate limits and outages are retried
// (fetchWithHeader); a rate limit that outlasts the retries is refused
// with when it lifts, the Reporting API's daily 225 with its own words. A
// rejected key, a scope it lacks, a retired revision and any other refusal
// are refused here, in Klaviyo's words where it gives them.
func (c *klaviyoClient) do(ctx context.Context, method, target string, body any) ([]byte, error) {
	path, _, _ := strings.Cut(target, "?")
	scopes, family := klaviyoRoute(path)
	var payload []byte
	if body != nil {
		payload = encodeJSON(body)
	}
	status, header, out, err := fetchWithHeader(ctx, c.k.http, func() (*http.Request, error) {
		if err := awaitTurn(ctx, c.pace[family]); err != nil {
			return nil, err
		}
		req, err := http.NewRequest(method, c.k.base+target, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header = http.Header{"Authorization": {"Klaviyo-API-Key " + c.key}, "Revision": {klaviyoRevision},
			"Accept": {"application/vnd.api+json"}, "X-Klaviyo-Revision-Fall-Forward-Opt-Out": {"1"}}
		if body != nil {
			req.Header.Set("Content-Type", "application/vnd.api+json")
			readOnly(req) // every POST here reads a report
		}
		return req, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, errOutOfTime) {
			return nil, err
		}
		return nil, refused(err, "could not reach Klaviyo; try again")
	}
	switch {
	case status == http.StatusUnauthorized:
		return nil, rejectedCredential("Klaviyo", nil, "Klaviyo rejected this private API key; check it and enter it again")
	case status == http.StatusTooManyRequests && family >= klaviyoCampaignReports && longWait(ctx, header.Get("Retry-After")):
		return nil, refused(rateLimitOf(header), "this Klaviyo account has used its 225 reports for today, shared with its other integrations; Helix will read the reports again when the limit resets")
	case status == http.StatusTooManyRequests:
		return nil, refused(rateLimitOf(header), "Klaviyo's rate limit for this account is used up; Helix will retry when it lifts")
	case status == http.StatusForbidden && path == "/api/accounts":
		return nil, refused(errKlaviyoDenied, "this Klaviyo key can't read the account; create a Read-Only key, or give a Custom key Read access to Accounts")
	case status == http.StatusForbidden:
		return nil, refused(errKlaviyoDenied, "this Klaviyo key lost Read access to %s; give it back or create a new Read-Only key", klaviyoAccess(scopes))
	case status == http.StatusNotFound:
		return nil, refused(errKlaviyoNotFound, "Klaviyo has nothing at %s", path)
	case status == http.StatusGone:
		return nil, refused(nil, "Klaviyo retired the API revision Helix reads (%s); update Helix", klaviyoRevision)
	case status >= 300:
		return nil, klaviyoRefusal(status, out, path)
	}
	return out, nil
}

// klaviyoRefusal words a refused request with Klaviyo's own details: its
// error body is {errors: [{status, code, title, detail}]}.
func klaviyoRefusal(status int, body []byte, path string) error {
	var e struct {
		Errors []struct {
			Detail string `json:"detail"`
			Title  string `json:"title"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(body, &e)
	var details []string
	for _, item := range e.Errors {
		if why := strings.TrimSpace(cmp.Or(item.Detail, item.Title)); why != "" {
			details = append(details, why)
		}
	}
	switch {
	case status == http.StatusBadRequest && len(details) > 0:
		return refused(errKlaviyoInvalid, "Klaviyo refused Helix's request for %s: %s", path, strings.Join(details, "; "))
	case len(details) > 0:
		return refused(nil, "Klaviyo returned HTTP %d for %s: %s; try again", status, path, strings.Join(details, "; "))
	}
	return refused(nil, "Klaviyo returned HTTP %d for %s; try again", status, path)
}

// klaviyoResource is one JSON:API resource of Klaviyo's.
type klaviyoResource struct {
	Type          string         `json:"type"`
	ID            string         `json:"id"`
	Attributes    map[string]any `json:"attributes"`
	Relationships map[string]struct {
		Data json.RawMessage `json:"data"`
	} `json:"relationships"`
}

// one is the id of the resource a to-one relationship names, "" for none.
func (r klaviyoResource) one(name string) string {
	var ref struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(r.Relationships[name].Data, &ref)
	return ref.ID
}

// many are the ids of the resources a to-many relationship names.
func (r klaviyoResource) many(name string) []string {
	var refs []struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(r.Relationships[name].Data, &refs)
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.ID
	}
	return ids
}

// klaviyoLinks are an answer's links: the next page's, "" on the last.
type klaviyoLinks struct {
	Next string `json:"next"`
}

// klaviyoPage is one page of a listing.
type klaviyoPage struct {
	Data     []klaviyoResource `json:"data"`
	Included []klaviyoResource `json:"included"`
	Links    klaviyoLinks      `json:"links"`
}

// included are the page's included resources of type typ, by id.
func (p klaviyoPage) included(typ string) map[string]klaviyoResource {
	out := map[string]klaviyoResource{}
	for _, r := range p.Included {
		if r.Type == typ {
			out[r.ID] = r
		}
	}
	return out
}

// page reads one page of target.
func (c *klaviyoClient) page(ctx context.Context, target string) (klaviyoPage, error) {
	raw, err := c.do(ctx, http.MethodGet, target, nil)
	if err != nil {
		return klaviyoPage{}, err
	}
	var p klaviyoPage
	if err := json.Unmarshal(raw, &p); err != nil {
		return klaviyoPage{}, fmt.Errorf("decode klaviyo %s: %w", target, err)
	}
	if p.Data == nil {
		return klaviyoPage{}, fmt.Errorf("klaviyo %s: the page has no data", target)
	}
	return p, nil
}

// list reads every page of path with query, following each page's next
// link: only one to Klaviyo's own host, so the key never goes elsewhere.
func (c *klaviyoClient) list(ctx context.Context, path string, query url.Values, each func(klaviyoPage) error) error {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	for target != "" {
		p, err := c.page(ctx, target)
		// An events page can time out after hours of paging. Retry that page
		// once while the sync still has time, keeping its cursor and pacing.
		if path == "/api/events" && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryBackoff(0, "")):
			}
			p, err = c.page(ctx, target)
		}
		if err != nil {
			return err
		}
		if err := each(p); err != nil {
			return err
		}
		if target, err = c.next(p.Links.Next); err != nil {
			return err
		}
	}
	return nil
}

// next is the target of a next page's link, "" after the last page: only
// a link to Klaviyo's own host, so the key never goes elsewhere.
func (c *klaviyoClient) next(link string) (string, error) {
	if link == "" {
		return "", nil
	}
	base, err := url.Parse(c.k.base)
	if err != nil {
		return "", err
	}
	next, err := url.Parse(link)
	if err != nil || next.Scheme != base.Scheme || next.Host != base.Host {
		return "", refused(nil, "Klaviyo sent a page link to another host")
	}
	return next.RequestURI(), nil
}

// report reads every page of a Reporting API report of path, handing each
// to each: a page with a next link is followed by the same request to it
// (its page_cursor), which spends the report's pace and the account's
// daily reports as the first page does. A page without date_times shares
// the series dates of the page before it.
func (c *klaviyoClient) report(ctx context.Context, path, typ string, attributes map[string]any, each func(klaviyoReport) error) error {
	body := map[string]any{"data": map[string]any{"type": typ, "attributes": attributes}}
	var dates []string
	for target := path; target != ""; {
		raw, err := c.do(ctx, http.MethodPost, target, body)
		if err != nil {
			return err
		}
		var page klaviyoReport
		if err := json.Unmarshal(raw, &page); err != nil {
			return fmt.Errorf("decode klaviyo %s: %w", path, err)
		}
		if len(page.Data.Attributes.DateTimes) == 0 {
			page.Data.Attributes.DateTimes = dates
		}
		dates = page.Data.Attributes.DateTimes
		if err := each(page); err != nil {
			return err
		}
		if target, err = c.next(page.Links.Next); err != nil {
			return err
		}
		if next, _, _ := strings.Cut(target, "?"); target != "" && strings.TrimSuffix(next, "/") != path {
			return refused(nil, "Klaviyo sent a page link of %s to another report", path)
		}
	}
	return nil
}

// messageReport is report for a campaign or flow report, attributes asking
// for klaviyoStatistics. Once Klaviyo refuses a path's first page with
// klaviyoAddedStatistics, the client asks that path without them, so the
// refusal spends one of the account's daily reports, not one a window; their
// columns are then null.
func (c *klaviyoClient) messageReport(ctx context.Context, path, typ string, attributes map[string]any, each func(klaviyoReport) error) error {
	if !c.unadded[path] {
		answered := false
		err := c.report(ctx, path, typ, attributes, func(page klaviyoReport) error {
			answered = true
			return each(page)
		})
		if answered || !errors.Is(err, errKlaviyoInvalid) {
			return err
		}
		log.From(ctx).Warn("klaviyo: a report refused the added statistics; reading it without them", "path", path, "error", err)
		c.unadded[path] = true
	}
	attributes = maps.Clone(attributes)
	attributes["statistics"] = slices.DeleteFunc(slices.Clone(attributes["statistics"].([]string)),
		func(name string) bool { return slices.Contains(klaviyoAddedStatistics, name) })
	return c.report(ctx, path, typ, attributes, each)
}

// post reads one page of path, a POST that only reads, into out.
func (c *klaviyoClient) post(ctx context.Context, path, typ string, attributes map[string]any, out any) error {
	raw, err := c.do(ctx, http.MethodPost, path, map[string]any{"data": map[string]any{"type": typ, "attributes": attributes}})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode klaviyo %s: %w", path, err)
	}
	return nil
}

// objects writes every resource of path with query as row makes it.
func (c *klaviyoClient) objects(ctx context.Context, path string, query url.Values, row func(klaviyoResource) map[string]any,
	write func(map[string]any) error) error {
	return c.list(ctx, path, query, func(p klaviyoPage) error {
		for _, r := range p.Data {
			if err := write(row(r)); err != nil {
				return err
			}
		}
		return nil
	})
}

// account reads the account once. Klaviyo answers one account for a key.
func (c *klaviyoClient) account(ctx context.Context) (klaviyoAccount, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acct != nil {
		return *c.acct, nil
	}
	p, err := c.page(ctx, "/api/accounts")
	if err != nil {
		return klaviyoAccount{}, err
	}
	if len(p.Data) != 1 || p.Data[0].ID == "" {
		return klaviyoAccount{}, fmt.Errorf("klaviyo accounts: %d accounts, want 1", len(p.Data))
	}
	r := p.Data[0]
	acct := klaviyoAccount{ID: r.ID, Name: klaviyoString(r.Attributes, "contact_information", "organization_name"),
		Timezone: klaviyoString(r.Attributes, "timezone"), row: map[string]any{"id": r.ID,
			"organization_name": klaviyoValue(r.Attributes, "contact_information", "organization_name"),
			"timezone":          klaviyoValue(r.Attributes, "timezone"), "preferred_currency": klaviyoValue(r.Attributes, "preferred_currency"),
			"industry": klaviyoValue(r.Attributes, "industry"), "locale": klaviyoValue(r.Attributes, "locale"),
			"test_account": klaviyoValue(r.Attributes, "test_account")}}
	c.acct = &acct
	return acct, nil
}

// klaviyoProfileFields are the additional fields every profile is read with.
func klaviyoProfileFields(s KlaviyoSettings) string {
	if s.PredictiveAnalytics {
		return "subscriptions,predictive_analytics"
	}
	return "subscriptions"
}

// allProfiles writes every profile: klaviyoProfileRanges ranges of
// creation time paged at once. Klaviyo's created filter is strict on both
// ends, so each range but the first starts a second before its bound and
// leaves out what it reads from before the bound, which the range before
// it read.
func (c *klaviyoClient) allProfiles(ctx context.Context, s KlaviyoSettings, write func(map[string]any) error) error {
	oldest, err := c.page(ctx, "/api/profiles?"+url.Values{"sort": {"created"}, "page[size]": {"1"}}.Encode())
	if err != nil || len(oldest.Data) == 0 {
		return err
	}
	from, err := time.Parse(time.RFC3339, klaviyoString(oldest.Data[0].Attributes, "created"))
	if err != nil {
		return fmt.Errorf("klaviyo profiles: the oldest has no readable created time: %w", err)
	}
	var mu sync.Mutex
	locked := func(row map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		return write(row)
	}
	ranges := klaviyoSplit(from.UTC().Truncate(time.Second), klaviyoNow().UTC().Add(time.Minute), klaviyoProfileRanges)
	g, gctx := errgroup.WithContext(ctx)
	for i, span := range ranges {
		var filters []string
		if i > 0 {
			filters = append(filters, "greater-than(created,"+klaviyoTime(span[0].Add(-time.Second))+")")
		}
		if i < len(ranges)-1 {
			filters = append(filters, "less-than(created,"+klaviyoTime(span[1])+")")
		}
		g.Go(func() error {
			return c.profiles(gctx, s, strings.Join(filters, ","), func(row map[string]any) error {
				if created, err := time.Parse(time.RFC3339, klaviyoText(row["created"])); i > 0 && err == nil && created.Before(span[0]) {
					return nil
				}
				return locked(row)
			})
		})
	}
	return g.Wait()
}

// profiles writes the profiles filter names (empty: every profile).
func (c *klaviyoClient) profiles(ctx context.Context, s KlaviyoSettings, filter string, write func(map[string]any) error) error {
	query := url.Values{"additional-fields[profile]": {klaviyoProfileFields(s)}, "page[size]": {fmt.Sprint(min(100, klaviyoPageCap))}}
	if filter != "" {
		query.Set("filter", filter)
	}
	return c.objects(ctx, "/api/profiles", query, klaviyoProfileRow, write)
}

// members writes the members of a list or segment (group "lists" or
// "segments") who joined after since (zero: every member), keyed by the
// group and the profile.
func (c *klaviyoClient) members(ctx context.Context, group, id string, since time.Time, write func(map[string]any) error) error {
	column := map[string]string{"lists": "list_id", "segments": "segment_id"}[group]
	query := url.Values{"fields[profile]": {"joined_group_at"}, "page[size]": {fmt.Sprint(min(100, klaviyoPageCap))}}
	if !since.IsZero() {
		query.Set("filter", "greater-than(joined_group_at,"+klaviyoTime(since)+")")
	}
	return c.list(ctx, "/api/"+group+"/"+url.PathEscape(id)+"/profiles", query, func(p klaviyoPage) error {
		for _, m := range p.Data {
			if err := write(map[string]any{column: id, "profile_id": m.ID, "joined_group_at": klaviyoValue(m.Attributes, "joined_group_at")}); err != nil {
				return err
			}
		}
		return nil
	})
}

// klaviyoValue is the value at path in attributes, nil when absent.
func klaviyoValue(attributes map[string]any, path ...string) any {
	var v any = attributes
	for _, key := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[key]
	}
	return v
}

// klaviyoString is the string at path in attributes, "" when absent.
func klaviyoString(attributes map[string]any, path ...string) string {
	s, _ := klaviyoValue(attributes, path...).(string)
	return s
}

// klaviyoText is a value as text: a string as it is, nil as "".
func klaviyoText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// klaviyoNull is a grouping's value as text, nil when absent.
func klaviyoNull(v any) any {
	if v == nil {
		return nil
	}
	return klaviyoText(v)
}

func klaviyoProfileRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	emailMarketing, _ := klaviyoValue(a, "subscriptions", "email", "marketing").(map[string]any)
	var suppression map[string]any
	if list, ok := emailMarketing["suppression"].([]any); ok && len(list) > 0 {
		suppression, _ = list[0].(map[string]any)
	}
	row := map[string]any{"id": r.ID, "email": a["email"], "phone_number": a["phone_number"], "external_id": a["external_id"],
		"first_name": a["first_name"], "last_name": a["last_name"], "organization": a["organization"], "title": a["title"],
		"locale": a["locale"], "created": a["created"], "updated": a["updated"], "last_event_date": a["last_event_date"],
		"city": klaviyoValue(a, "location", "city"), "region": klaviyoValue(a, "location", "region"),
		"country": klaviyoValue(a, "location", "country"), "zip": klaviyoValue(a, "location", "zip"),
		"timezone": klaviyoValue(a, "location", "timezone"), "email_consent": klaviyoValue(emailMarketing, "consent"),
		"email_consent_timestamp":     klaviyoValue(emailMarketing, "consent_timestamp"),
		"can_receive_email_marketing": klaviyoValue(emailMarketing, "can_receive_email_marketing"),
		"email_suppression_reason":    klaviyoValue(suppression, "reason"), "email_suppression_timestamp": klaviyoValue(suppression, "timestamp"),
		"sms_consent": klaviyoValue(a, "subscriptions", "sms", "marketing", "consent"), "properties": a["properties"],
		"sms_consent_timestamp":     klaviyoValue(a, "subscriptions", "sms", "marketing", "consent_timestamp"),
		"can_receive_sms_marketing": klaviyoValue(a, "subscriptions", "sms", "marketing", "can_receive_sms_marketing")}
	// Keep the column visible in dense rows even when the provider omits it.
	row["email_double_optin"] = nil
	if doubleOptin, ok := emailMarketing["double_optin"].(bool); ok {
		row["email_double_optin"] = doubleOptin
	}
	for _, name := range []string{"historic_clv", "predicted_clv", "total_clv", "historic_number_of_orders", "predicted_number_of_orders",
		"average_order_value", "average_days_between_orders", "churn_probability", "expected_date_of_next_order"} {
		row[name] = klaviyoValue(a, "predictive_analytics", name)
	}
	return row
}

func klaviyoListRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "name": a["name"], "opt_in_process": a["opt_in_process"], "created": a["created"], "updated": a["updated"]}
}

func klaviyoSegmentRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "name": a["name"], "is_active": a["is_active"], "is_processing": a["is_processing"],
		"is_starred": a["is_starred"], "created": a["created"], "updated": a["updated"], "definition": a["definition"]}
}

func klaviyoMetricRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "name": a["name"], "integration_name": klaviyoValue(a, "integration", "name"),
		"integration_category": klaviyoValue(a, "integration", "category"), "metric_type": a["metric_type"],
		"created": a["created"], "updated": a["updated"]}
}

func klaviyoCouponRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "external_id": a["external_id"], "description": a["description"],
		"used_assignment":           klaviyoValue(a, "assigner_configuration", "used"),
		"unused_expired_assignment": klaviyoValue(a, "assigner_configuration", "unused_expired"),
		"monitor_configuration":     a["monitor_configuration"]}
}

// klaviyoCouponCodeRow is a code of coupon, with the profile it was given
// to, if any.
func klaviyoCouponCodeRow(coupon string, r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "coupon_id": coupon, "unique_code": a["unique_code"], "status": a["status"],
		"expires_at": a["expires_at"], "profile_id": nilIfEmpty(r.one("profile"))}
}

func klaviyoCampaignRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "name": klaviyoValue(a, "definition", "name"), "builder": klaviyoValue(a, "definition", "builder"),
		"archived":                            klaviyoValue(a, "definition", "archived"),
		"send_strategy":                       klaviyoValue(a, "definition", "send_settings", "send_strategy"),
		"send_timezone":                       klaviyoValue(a, "definition", "send_settings", "send_timezone"),
		"exit_condition_enabled":              klaviyoValue(a, "definition", "send_settings", "exit_condition_enabled"),
		"exit_condition_conversion_metric_id": klaviyoValue(a, "definition", "send_settings", "exit_condition_conversion_metric_id"),
		"created_at":                          a["created_at"], "updated_at": a["updated_at"],
		"description": klaviyoValue(a, "definition", "description")}
}

func klaviyoAudienceRow(campaign string, r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "campaign_id": campaign, "name": klaviyoValue(a, "definition", "name"),
		"priority": klaviyoValue(a, "definition", "priority"), "included": klaviyoValue(a, "definition", "included"),
		"excluded": klaviyoValue(a, "definition", "excluded"), "created": a["created"], "updated": a["updated"]}
}

func klaviyoMessageRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "campaign_id": nilIfEmpty(r.one("campaign")),
		"audience_id": nilIfEmpty(r.one("campaign-audience")), "name": klaviyoValue(a, "definition", "name"),
		"status": klaviyoValue(a, "definition", "status"), "send_time": klaviyoValue(a, "definition", "send_options", "send_time"),
		"send_strategy":      klaviyoValue(a, "definition", "send_options", "send_strategy"),
		"is_tracking_opens":  klaviyoValue(a, "definition", "tracking_options", "is_tracking_opens"),
		"is_tracking_clicks": klaviyoValue(a, "definition", "tracking_options", "is_tracking_clicks"),
		"is_add_utm":         klaviyoValue(a, "definition", "tracking_options", "is_add_utm"),
		"created":            a["created"], "updated": a["updated"],
		"recipient_percentage":      klaviyoValue(a, "definition", "send_options", "recipient_percentage"),
		"send_times":                klaviyoValue(a, "definition", "send_options", "send_times"),
		"is_ignoring_unsubscribes":  klaviyoValue(a, "definition", "send_options", "is_ignoring_unsubscribes"),
		"tracking_params":           klaviyoValue(a, "definition", "tracking_options", "tracking_params"),
		"ab_test_winner_metric":     klaviyoValue(a, "definition", "ab_test", "winner_metric"),
		"ab_test_winner_percentage": klaviyoValue(a, "definition", "ab_test", "winner_percentage"),
		"ab_test_winner_wait_hours": klaviyoValue(a, "definition", "ab_test", "winner_wait_hours")}
}

func klaviyoVariationRow(message string, r klaviyoResource) map[string]any {
	a := r.Attributes
	detail := func(name string) any { return klaviyoValue(a, "definition", "details", name) }
	row := map[string]any{"id": r.ID, "message_id": message, "name": klaviyoValue(a, "definition", "name"), "channel": detail("channel"),
		"subject": detail("subject"), "preview_text": detail("preview_text"), "from_email": detail("from_email"),
		"from_label": detail("from_label"), "template_id": detail("template_id"), "body": detail("body"),
		"created": a["created"], "updated": a["updated"]}
	for _, spec := range klaviyoVariationDetails {
		name, _, _ := strings.Cut(spec, ":")
		row[name] = detail(name)
	}
	return row
}

func klaviyoFlowRow(r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "name": a["name"], "status": a["status"], "archived": a["archived"],
		"trigger_type": a["trigger_type"], "created": a["created"], "updated": a["updated"]}
}

func klaviyoActionRow(flow string, r klaviyoResource) map[string]any {
	a := r.Attributes
	return map[string]any{"id": r.ID, "flow_id": flow, "action_type": klaviyoValue(a, "definition", "type"),
		"status": klaviyoValue(a, "definition", "data", "status"), "definition": a["definition"],
		"created": a["created"], "updated": a["updated"]}
}

func klaviyoFlowMessageRow(action, flow string, r klaviyoResource) map[string]any {
	a := r.Attributes
	field := func(name string) any { return klaviyoValue(a, "definition", name) }
	return map[string]any{"id": r.ID, "flow_action_id": action, "flow_id": flow, "name": field("name"), "channel": a["channel"],
		"subject": field("subject_line"), "preview_text": field("preview_text"), "from_email": field("from_email"),
		"from_label": field("from_label"), "template_id": field("template_id"), "created": a["created"], "updated": a["updated"]}
}

// klaviyoEventRow is an event of metric, attributed to the campaign or
// flow message attribution names, with its top-level scalar properties:
// a Placed Order's item lists are left to the store's own connector.
func klaviyoEventRow(metric string, r klaviyoResource, attribution klaviyoResource) map[string]any {
	a := r.Attributes
	props, _ := a["event_properties"].(map[string]any)
	scalars := map[string]any{}
	for name, v := range props {
		switch v.(type) {
		case map[string]any, []any:
		default:
			scalars[name] = v
		}
	}
	return map[string]any{"id": r.ID, "metric_id": metric, "profile_id": nilIfEmpty(r.one("profile")), "datetime": a["datetime"],
		"uuid": a["uuid"], "value": props["$value"], "event_id": props["$event_id"],
		"attributed_campaign_id":         nilIfEmpty(attribution.one("campaign")),
		"attributed_campaign_message_id": nilIfEmpty(attribution.one("campaign-message")),
		"attributed_flow_id":             nilIfEmpty(attribution.one("flow")),
		"attributed_flow_message_id":     nilIfEmpty(attribution.one("flow-message")),
		"properties":                     scalars}
}
