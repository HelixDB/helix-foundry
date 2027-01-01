package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

// The meta_ads kind reads Meta (Facebook and Instagram) ad accounts through
// the Marketing API with a system user's access token (ads_read): the
// accounts, their campaigns, ad sets, ads and the ads' creatives, and daily
// ad-level insights, also by age and gender, by country and by placement,
// and each ad's actions by type, from the connector's history start on.
//
// Insights are read with Meta's asynchronous reports, filtered on every
// ad.effective_status, so archived and deleted ads keep their days (Meta
// leaves them out otherwise). Their values follow each ad set's attribution
// setting, as Ads Manager shows them: Meta ignores
// use_unified_attribution_setting since 2025-06-10, so it isn't sent.
// Purchases are omni_purchase, Meta's count across web, app and offline.
//
// Meta serves insights for the last 37 months only. A read starts at the
// first whole month it still serves (metaAdsServedFrom), and a full read
// keeps the stored rows of every earlier month from the history start's
// with KeepWhere on account_month, so a day Foundry read stays once Meta
// stops serving it. What it never read (before the connector existed, or
// a month that aged out before a first full read) can't be read, and a
// table that loses its snapshot (its connector made again) starts from
// what Meta serves then. Moving the history start later drops whole
// months before its month; the days of its own month before it stay. The
// hourly breakdown is served for 13 months only, and a report that starts
// earlier comes back empty, its later days too, so ad_insights_hourly does
// the same from its own first whole month (metaAdsReport.servedFrom).
//
// ad_insights_daily holds no ad's day with nothing in it: no spend,
// impressions, clicks, reach or other number but zero, and no action or
// action value of any type. Meta returns such days or leaves them out as it
// likes, so a day with no row is one without delivery and actions, and who
// counts days of no spend counts them against the ads or a calendar. The
// first full read of a table that holds such rows, stored before they were
// left out, removes them, once. A day without delivery can still hold
// conversions, and Meta leaves such a day out at times too: a full read
// keeps a stored one no report returned, as a change read does, while a
// report that has the day replaces or removes it. A row that had spend,
// impressions, clicks or reach is never kept so. The other reports are
// stored as Meta returns them.
//
// A full read of the reports may take longer than an attempt. One that fails
// says which table and days it was at, and leaves what it read of the table
// (metaAdsPart): the sync's next attempt reads the rest.
//
// Object tables are small and read in full every sync. Insights tables are
// followed by date (meta_ads_changes.go): every change read reads the last
// 30 days again, since Meta updates a day for 28. Nothing else is deleted
// between full reads; Meta doesn't change a day after 28 days.
//
// Catalog product insights (ad_insights_product_daily, a row per ad, day
// and product_id as Meta writes it) are opt-in (product_insights): a
// product breakdown is the heaviest report Meta builds, so it reads only
// this month and the one before (metaAdsProductMonths), keeping the months
// before as stored as the other reports keep what Meta no longer serves,
// one day a report; a connector may choose a deeper window, up to the 37
// months Meta serves (product_months), each day of which every daily full
// read builds again. A change read never reads it: the daily reconcile's
// full read reads its whole window again, so it is as fresh as that read.
// A connector that didn't sync for longer than that window never reads
// the days between its last sync and the window's first: they stay as
// stored (none). Meta returns at most product_id_limit products for an ad
// (metaAdsProductLimit); reading one day a report makes that a limit on
// an ad's day whichever way Meta counts it, and a day where an ad reaches
// it fails the table alone (TableLimitError) rather than store the day as
// whole: it keeps what it held, and the other tables sync. product_id is
// kept as Meta writes it; product_item_id is its leading id, which joins
// product_items when the connector names its catalogs.
//
// More breakdowns are opt-in (breakdowns: region, device_platform,
// impression_device, hourly), one table each, read and followed as the
// default ones are: each is one more report per 92 days of every account
// at every full read, and region and hourly build many more rows a day.
// Meta restricts which breakdowns combine, so each is a report of its own.
//
// The account's own objects (images, videos, pixels with their last 7 days
// of event stats, labels, promoted pages, Instagram accounts) are small
// object tables read in full. Each is probed for every account a read
// covers: one the token may not read is listed as unavailable with Meta's
// reason, so the rest sync. Product catalogs and their items are read only
// for the catalogs the connector names (catalog_ids), which need the
// catalog_management permission and the catalog assigned to the system
// user.
var (
	_ Kind            = (*metaAdsKind)(nil)
	_ ChangeReader    = (*metaAdsKind)(nil)
	_ FullReadResumer = (*metaAdsKind)(nil)
)

// metaAdsVersion is the Graph API version every path names.
const metaAdsVersion = "v27.0"

// metaAdsTokenRE is a system user access token: Meta publishes no format,
// only opaque letters and digits.
var metaAdsTokenRE = regexp.MustCompile(`^[A-Za-z0-9]{32,512}$`)

// metaAdsAccountRE is an ad account id without its act_ prefix.
var metaAdsAccountRE = regexp.MustCompile(`^[0-9]{1,20}$`)

// metaAdsEarliest is the earliest history start taken: Meta keeps nothing
// older that the Marketing API serves.
var metaAdsEarliest = time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)

const (
	// metaAdsServedMonths is how far back Meta serves insights (error 3018
	// past it), and metaAdsServedMargin the days a read stays inside it:
	// Meta doesn't say in which time zone it counts.
	metaAdsServedMonths = 37
	metaAdsServedMargin = 3
	// metaAdsHourlyMonths is how far back Meta serves the hourly breakdown.
	// Its 13 months of unique counts by any breakdown limit no report here:
	// only ad_insights_daily, which has no breakdown, asks for any.
	metaAdsHourlyMonths = 13
	// metaAdsDefaultYears is the history a connector keeps when its
	// history start is left empty.
	metaAdsDefaultYears = 2
	// metaAdsPreviewRows are the rows a test shows of each object's table.
	metaAdsPreviewRows = 5
	// metaAdsJobsAtOnce are the reports of one table run together.
	metaAdsJobsAtOnce = 3
	// metaAdsCreativePage are the ads a page of creatives asks for: each
	// brings its creative's specs whole, as the 50 creatives one read by
	// ids did.
	metaAdsCreativePage = 50
	// metaAdsProductMonths are the months a read of catalog product
	// insights asks for: today's and the one before, from 28 to 61 days
	// back, so the daily full read reads each day again until the end of
	// the month after it, at least 28 days, as long as Meta updates one.
	metaAdsProductMonths = 2
	// metaAdsPixelStatsDays are the days of a pixel's event stats a read
	// keeps: ads_pixel_stats reads those days again at every sync.
	metaAdsPixelStatsDays = 7
	// metaAdsShortPage is about as short as a page Meta finds too heavy is cut.
	metaAdsShortPage = 25
)

var (
	// metaAdsPage is the rows a page asks for; the live test lowers it to
	// page a small account.
	metaAdsPage = 500
	// metaAdsPace spaces one read's requests. Meta limits an app's calls
	// to an ad account by the hour (its business use case limits, which
	// grow with the account's active ads), not by the second, and says in
	// every answer how much of them is used: a read starts at this pace and
	// slows as they fill (metaAdsPaceOf). Tests lift it.
	metaAdsPace = rate.Limit(20)
	// metaAdsChunkDays are the days one report asks for; one Meta finds
	// too large, or can't build, is halved. metaAdsPoll is the first wait
	// between polls of a report, doubling to metaAdsPollMost. Tests shorten
	// them.
	metaAdsChunkDays = 92
	metaAdsPoll      = 2 * time.Second
	metaAdsPollMost  = 15 * time.Second
	// metaAdsReportWait is the longest one report is polled.
	metaAdsReportWait = time.Hour
	// metaAdsInteractiveTimeout bounds a request a person waits on: the
	// site gives up on the answer after 60 seconds. Tests shorten it.
	metaAdsInteractiveTimeout = 30 * time.Second
	// metaAdsThrottleWait is the wait of a throttle that names none.
	metaAdsThrottleWait = time.Minute
	// metaAdsNow is the clock a read dates its days by. Tests set it.
	metaAdsNow = time.Now
	// metaAdsProductLimit is the product_id_limit a product report sends:
	// the most products Meta returns for one ad. Tests lower it.
	metaAdsProductLimit = 1000
)

// MetaAdsSettings are a Meta Ads connector's settings: the ad accounts it
// reads, by id without act_ (none is every account the system user is
// assigned), the first day of insights it keeps, YYYY-MM-DD, whether it
// reads catalog product insights (ad_insights_product_daily) and how many
// months of them (none is metaAdsProductMonths), the more breakdowns it
// reads (metaAdsBreakdownOptions, in that order), and the product catalogs
// it reads, by id.
type MetaAdsSettings struct {
	AdAccountIDs    []string `json:"ad_account_ids,omitempty"`
	HistoryStart    string   `json:"history_start"`
	ProductInsights bool     `json:"product_insights,omitempty"`
	ProductMonths   int      `json:"product_months,omitempty"`
	Breakdowns      []string `json:"breakdowns,omitempty"`
	CatalogIDs      []string `json:"catalog_ids,omitempty"`
	MonthlyInvoices bool     `json:"monthly_invoices,omitempty"`
}

// metaAdsBreakdownOptions are the breakdowns a connector may choose, each
// a report of its own, with the name the form gives it.
var metaAdsBreakdownOptions = []struct{ option, label string }{
	{"region", "Region"}, {"device_platform", "Device platform"}, {"impression_device", "Impression device"}, {"hourly", "Hour of day"},
}

// metaAdsCatalogRE is a product catalog id: digits.
var metaAdsCatalogRE = regexp.MustCompile(`^[0-9]{1,20}$`)

// metaAdsColumn is a column of an object's table and the Meta field it
// reads, dotted for a nested one (business.id), or !account or !catalog
// for the id of the ad account or catalog that listed it; typ is "string",
// "number" (Meta's strings of digits too), "money" (a number Meta sends in
// the currency's minor unit, stored in its major unit as insights' spend
// is) or "" for JSON as Meta sends it.
type metaAdsColumn struct{ name, field, typ string }

// metaAdsObject is an object table: the edge of an ad account it lists
// (none for ad_accounts, ad_creatives, the pixels' stats and the catalogs'
// tables), the fields it asks for, the effective statuses it lists (every
// one Meta lists from an edge: a deleted object is listed by no edge; none
// for an edge that takes no such filter), its columns, its key (its first
// column when nil), whether a read probes it first (probed: an account
// whose edge the token may not read makes it unavailable, so the rest
// sync), and whether it is read only for chosen catalogs (catalog).
type metaAdsObject struct {
	name, edge, fields string
	// newer are the fields asked for since, each after a comma: Meta may
	// refuse one an account or app may not read, and the table is then read
	// without them (metaAdsClient.get), their columns null.
	newer           string
	statuses        []string
	columns         []metaAdsColumn
	key             []string
	probed, catalog bool
}

// primaryKey is the object table's key.
func (o metaAdsObject) primaryKey() []string {
	if o.key != nil {
		return o.key
	}
	return []string{o.columns[0].name}
}

// metaAdsAccountFields are the stable account fields shared by discovery and dependent tables.
const metaAdsAccountFields = "account_id,name,currency,timezone_name,timezone_offset_hours_utc,account_status,disable_reason,business{id,name},amount_spent,spend_cap,created_time,balance,min_daily_budget"

var metaAdsObjects = []metaAdsObject{
	{name: "ad_accounts", fields: metaAdsAccountFields,
		newer: ",brand_safety_content_filter_levels,business_city,business_country_code,business_state,business_street,business_street2,business_zip,default_dsa_beneficiary,default_dsa_payor,existing_customers,failed_delivery_checks,is_personal,is_prepay_account,is_tax_id_required,min_campaign_group_spend_cap,opportunity_score,opportunity_score_weight,tax_id_status,tax_id_type",
		columns: []metaAdsColumn{{"account_id", "account_id", "string"}, {"name", "name", "string"}, {"currency", "currency", "string"},
			{"timezone_name", "timezone_name", "string"}, {"timezone_offset_hours_utc", "timezone_offset_hours_utc", "number"},
			{"account_status", "account_status", "number"}, {"disable_reason", "disable_reason", "number"},
			{"business_id", "business.id", "string"}, {"business_name", "business.name", "string"},
			{"amount_spent", "amount_spent", "money"}, {"spend_cap", "spend_cap", "money"}, {"created_time", "created_time", "string"},
			{"balance", "balance", "money"}, {"min_daily_budget", "min_daily_budget", "money"},
			{"brand_safety_content_filter_levels", "brand_safety_content_filter_levels", ""}, {"business_city", "business_city", "string"}, {"business_country_code", "business_country_code", "string"},
			{"business_state", "business_state", "string"}, {"business_street", "business_street", "string"}, {"business_street2", "business_street2", "string"},
			{"business_zip", "business_zip", "string"}, {"default_dsa_beneficiary", "default_dsa_beneficiary", "string"}, {"default_dsa_payor", "default_dsa_payor", "string"},
			{"existing_customers", "existing_customers", ""}, {"failed_delivery_checks", "failed_delivery_checks", ""}, {"is_personal", "is_personal", "number"},
			{"is_prepay_account", "is_prepay_account", ""}, {"is_tax_id_required", "is_tax_id_required", ""}, {"min_campaign_group_spend_cap", "min_campaign_group_spend_cap", "money"},
			{"opportunity_score", "opportunity_score", "number"}, {"opportunity_score_weight", "opportunity_score_weight", "number"}, {"tax_id_status", "tax_id_status", "number"},
			{"tax_id_type", "tax_id_type", "string"}}},
	{name: "campaigns", edge: "campaigns",
		fields:   "id,account_id,name,objective,status,configured_status,effective_status,buying_type,bid_strategy,daily_budget,lifetime_budget,budget_remaining,spend_cap,special_ad_categories,start_time,stop_time,created_time,updated_time,special_ad_category,smart_promotion_type,source_campaign_id,pacing_type,issues_info",
		newer:    ",adlabels,advantage_state_info,boosted_object_id,is_adset_budget_sharing_enabled,is_budget_schedule_enabled,last_budget_toggling_time,promoted_object,special_ad_category_country",
		statuses: []string{"ACTIVE", "PAUSED", "ARCHIVED", "IN_PROCESS", "WITH_ISSUES"},
		columns: []metaAdsColumn{{"campaign_id", "id", "string"}, {"account_id", "account_id", "string"}, {"name", "name", "string"},
			{"objective", "objective", "string"}, {"status", "status", "string"}, {"configured_status", "configured_status", "string"},
			{"effective_status", "effective_status", "string"}, {"buying_type", "buying_type", "string"}, {"bid_strategy", "bid_strategy", "string"},
			{"daily_budget", "daily_budget", "money"}, {"lifetime_budget", "lifetime_budget", "money"}, {"budget_remaining", "budget_remaining", "money"},
			{"spend_cap", "spend_cap", "money"}, {"special_ad_categories", "special_ad_categories", ""}, {"start_time", "start_time", "string"},
			{"stop_time", "stop_time", "string"}, {"created_time", "created_time", "string"}, {"updated_time", "updated_time", "string"},
			{"special_ad_category", "special_ad_category", "string"}, {"smart_promotion_type", "smart_promotion_type", "string"}, {"source_campaign_id", "source_campaign_id", "string"}, {"pacing_type", "pacing_type", ""}, {"issues_info", "issues_info", ""},
			{"adlabels", "adlabels", ""}, {"advantage_state_info", "advantage_state_info", ""}, {"boosted_object_id", "boosted_object_id", "string"},
			{"is_adset_budget_sharing_enabled", "is_adset_budget_sharing_enabled", ""}, {"is_budget_schedule_enabled", "is_budget_schedule_enabled", ""}, {"last_budget_toggling_time", "last_budget_toggling_time", "string"},
			{"promoted_object", "promoted_object", ""}, {"special_ad_category_country", "special_ad_category_country", ""}}},
	{name: "ad_sets", edge: "adsets",
		fields:   "id,campaign_id,account_id,name,status,effective_status,optimization_goal,billing_event,bid_strategy,bid_amount,daily_budget,lifetime_budget,destination_type,attribution_spec,promoted_object,targeting,start_time,end_time,created_time,updated_time,configured_status,budget_remaining,daily_min_spend_target,daily_spend_cap,lifetime_min_spend_target,lifetime_spend_cap,is_dynamic_creative,pacing_type,learning_stage_info,issues_info",
		newer:    ",ad_set_goal,adlabels,adset_schedule,anchor_event_attribution_window_days,asset_feed_id,attribution_count_type,automatic_manual_state,bid_adjustments,bid_constraints,bid_info,brand_safety_config,creative_diversity_label,creative_diversity_score,dsa_beneficiary,dsa_payor,existing_customer_budget_percentage,frequency_control_specs,instagram_user_id,is_budget_schedule_enabled,is_incremental_attribution_enabled,low_creative_reach,max_budget_spend_percentage,min_budget_spend_percentage,multi_event_conversion_attribution_window_seconds,multi_optimization_goal_weight,optimization_sub_event,placement_soft_opt_out,recommendations,recurring_budget_semantics,regional_regulated_categories,regional_regulation_identities,review_feedback,source_adset_id,targeting_optimization_types,value_rule_set_id,value_rules_applied",
		statuses: []string{"ACTIVE", "PAUSED", "CAMPAIGN_PAUSED", "ARCHIVED", "IN_PROCESS", "WITH_ISSUES"},
		columns: []metaAdsColumn{{"ad_set_id", "id", "string"}, {"campaign_id", "campaign_id", "string"}, {"account_id", "account_id", "string"},
			{"name", "name", "string"}, {"status", "status", "string"}, {"effective_status", "effective_status", "string"},
			{"optimization_goal", "optimization_goal", "string"}, {"billing_event", "billing_event", "string"}, {"bid_strategy", "bid_strategy", "string"},
			{"bid_amount", "bid_amount", "money"}, {"daily_budget", "daily_budget", "money"}, {"lifetime_budget", "lifetime_budget", "money"},
			{"destination_type", "destination_type", "string"}, {"attribution_spec", "attribution_spec", ""}, {"promoted_object", "promoted_object", ""},
			{"targeting", "targeting", ""}, {"start_time", "start_time", "string"}, {"end_time", "end_time", "string"},
			{"created_time", "created_time", "string"}, {"updated_time", "updated_time", "string"},
			{"configured_status", "configured_status", "string"}, {"budget_remaining", "budget_remaining", "money"}, {"daily_min_spend_target", "daily_min_spend_target", "money"}, {"daily_spend_cap", "daily_spend_cap", "money"}, {"lifetime_min_spend_target", "lifetime_min_spend_target", "money"}, {"lifetime_spend_cap", "lifetime_spend_cap", "money"}, {"is_dynamic_creative", "is_dynamic_creative", ""}, {"pacing_type", "pacing_type", ""}, {"learning_stage_info", "learning_stage_info", ""}, {"issues_info", "issues_info", ""},
			{"ad_set_goal", "ad_set_goal", ""}, {"adlabels", "adlabels", ""}, {"adset_schedule", "adset_schedule", ""},
			{"anchor_event_attribution_window_days", "anchor_event_attribution_window_days", "number"}, {"asset_feed_id", "asset_feed_id", "string"}, {"attribution_count_type", "attribution_count_type", "string"},
			{"automatic_manual_state", "automatic_manual_state", "string"}, {"bid_adjustments", "bid_adjustments", ""}, {"bid_constraints", "bid_constraints", ""},
			{"bid_info", "bid_info", ""}, {"brand_safety_config", "brand_safety_config", ""}, {"creative_diversity_label", "creative_diversity_label", ""},
			{"creative_diversity_score", "creative_diversity_score", ""}, {"dsa_beneficiary", "dsa_beneficiary", "string"}, {"dsa_payor", "dsa_payor", "string"},
			{"existing_customer_budget_percentage", "existing_customer_budget_percentage", "number"}, {"frequency_control_specs", "frequency_control_specs", ""}, {"instagram_user_id", "instagram_user_id", "string"},
			{"is_budget_schedule_enabled", "is_budget_schedule_enabled", ""}, {"is_incremental_attribution_enabled", "is_incremental_attribution_enabled", ""}, {"low_creative_reach", "low_creative_reach", ""},
			{"max_budget_spend_percentage", "max_budget_spend_percentage", "string"}, {"min_budget_spend_percentage", "min_budget_spend_percentage", "string"}, {"multi_event_conversion_attribution_window_seconds", "multi_event_conversion_attribution_window_seconds", "number"},
			{"multi_optimization_goal_weight", "multi_optimization_goal_weight", "string"}, {"optimization_sub_event", "optimization_sub_event", "string"}, {"placement_soft_opt_out", "placement_soft_opt_out", ""},
			{"recommendations", "recommendations", ""}, {"recurring_budget_semantics", "recurring_budget_semantics", ""}, {"regional_regulated_categories", "regional_regulated_categories", ""},
			{"regional_regulation_identities", "regional_regulation_identities", ""}, {"review_feedback", "review_feedback", "string"}, {"source_adset_id", "source_adset_id", "string"},
			{"targeting_optimization_types", "targeting_optimization_types", ""}, {"value_rule_set_id", "value_rule_set_id", "string"}, {"value_rules_applied", "value_rules_applied", ""}}},
	{name: "ads", edge: "ads",
		fields: "id,adset_id,campaign_id,account_id,creative{id},name,status,configured_status,effective_status,created_time,updated_time,bid_amount,conversion_domain,source_ad_id,preview_shareable_link,ad_review_feedback,issues_info",
		newer:  ",ad_active_time,ad_schedule_end_time,ad_schedule_start_time,adlabels,bid_info,bid_type,conversion_specs,creative_asset_groups_spec,creative_automation_spec,failed_delivery_checks,recommendations,tracking_specs",
		statuses: []string{"ACTIVE", "PAUSED", "PENDING_REVIEW", "DISAPPROVED", "PREAPPROVED", "PENDING_BILLING_INFO", "CAMPAIGN_PAUSED",
			"ARCHIVED", "ADSET_PAUSED", "IN_PROCESS", "WITH_ISSUES"},
		columns: []metaAdsColumn{{"ad_id", "id", "string"}, {"ad_set_id", "adset_id", "string"}, {"campaign_id", "campaign_id", "string"},
			{"account_id", "account_id", "string"}, {"creative_id", "creative.id", "string"}, {"name", "name", "string"},
			{"status", "status", "string"}, {"configured_status", "configured_status", "string"}, {"effective_status", "effective_status", "string"},
			{"created_time", "created_time", "string"}, {"updated_time", "updated_time", "string"},
			{"bid_amount", "bid_amount", "money"}, {"conversion_domain", "conversion_domain", "string"}, {"source_ad_id", "source_ad_id", "string"}, {"preview_shareable_link", "preview_shareable_link", "string"}, {"ad_review_feedback", "ad_review_feedback", ""}, {"issues_info", "issues_info", ""},
			{"ad_active_time", "ad_active_time", "string"}, {"ad_schedule_end_time", "ad_schedule_end_time", "string"}, {"ad_schedule_start_time", "ad_schedule_start_time", "string"},
			{"adlabels", "adlabels", ""}, {"bid_info", "bid_info", ""}, {"bid_type", "bid_type", ""},
			{"conversion_specs", "conversion_specs", ""}, {"creative_asset_groups_spec", "creative_asset_groups_spec", ""}, {"creative_automation_spec", "creative_automation_spec", ""},
			{"failed_delivery_checks", "failed_delivery_checks", ""}, {"recommendations", "recommendations", ""}, {"tracking_specs", "tracking_specs", ""}}},
	{name: "ad_creatives",
		fields: "id,account_id,name,title,body,object_type,call_to_action_type,link_url,url_tags,image_url,image_hash,thumbnail_url,video_id,product_set_id,effective_object_story_id,instagram_permalink_url,status,object_story_spec,asset_feed_spec",
		newer:  ",actor_id,ad_disclaimer_spec,adlabels,authorization_category,branded_content,branded_content_sponsor_page_id,bundle_folder_id,call_to_action,categorization_criteria,category_media_source,contextual_multi_ads,creative_sourcing_spec,degrees_of_freedom_spec,destination_spec,effective_authorization_category,effective_instagram_media_id,existing_post_title,facebook_branded_content,format_transformation_spec,generative_asset_spec,image_crops,instagram_user_id,interactive_components_spec,link_destination_display_url,link_og_id,media_sourcing_spec,object_id,object_story_id,object_url,platform_customizations,portrait_customizations,product_data,product_suggestion_settings,recommender_settings,source_facebook_post_id,source_instagram_media_id,template_url,template_url_spec,thumbnail_id",
		columns: []metaAdsColumn{{"creative_id", "id", "string"}, {"account_id", "account_id", "string"}, {"name", "name", "string"},
			{"title", "title", "string"}, {"body", "body", "string"}, {"object_type", "object_type", "string"},
			{"call_to_action_type", "call_to_action_type", "string"}, {"link_url", "link_url", "string"}, {"url_tags", "url_tags", "string"},
			{"image_url", "image_url", "string"}, {"image_hash", "image_hash", "string"}, {"thumbnail_url", "thumbnail_url", "string"}, {"video_id", "video_id", "string"}, {"product_set_id", "product_set_id", "string"},
			{"effective_object_story_id", "effective_object_story_id", "string"}, {"instagram_permalink_url", "instagram_permalink_url", "string"},
			{"status", "status", "string"}, {"object_story_spec", "object_story_spec", ""}, {"asset_feed_spec", "asset_feed_spec", ""},
			{"actor_id", "actor_id", "string"}, {"ad_disclaimer_spec", "ad_disclaimer_spec", ""}, {"adlabels", "adlabels", ""},
			{"authorization_category", "authorization_category", "string"}, {"branded_content", "branded_content", ""}, {"branded_content_sponsor_page_id", "branded_content_sponsor_page_id", "string"},
			{"bundle_folder_id", "bundle_folder_id", "string"}, {"call_to_action", "call_to_action", ""}, {"categorization_criteria", "categorization_criteria", "string"},
			{"category_media_source", "category_media_source", "string"}, {"contextual_multi_ads", "contextual_multi_ads", ""}, {"creative_sourcing_spec", "creative_sourcing_spec", ""},
			{"degrees_of_freedom_spec", "degrees_of_freedom_spec", ""}, {"destination_spec", "destination_spec", ""}, {"effective_authorization_category", "effective_authorization_category", "string"},
			{"effective_instagram_media_id", "effective_instagram_media_id", "string"}, {"existing_post_title", "existing_post_title", "string"}, {"facebook_branded_content", "facebook_branded_content", ""},
			{"format_transformation_spec", "format_transformation_spec", ""}, {"generative_asset_spec", "generative_asset_spec", ""}, {"image_crops", "image_crops", ""},
			{"instagram_user_id", "instagram_user_id", "string"}, {"interactive_components_spec", "interactive_components_spec", ""}, {"link_destination_display_url", "link_destination_display_url", "string"},
			{"link_og_id", "link_og_id", "string"}, {"media_sourcing_spec", "media_sourcing_spec", ""}, {"object_id", "object_id", "string"},
			{"object_story_id", "object_story_id", "string"}, {"object_url", "object_url", "string"}, {"platform_customizations", "platform_customizations", ""},
			{"portrait_customizations", "portrait_customizations", ""}, {"product_data", "product_data", ""}, {"product_suggestion_settings", "product_suggestion_settings", ""},
			{"recommender_settings", "recommender_settings", ""}, {"source_facebook_post_id", "source_facebook_post_id", "string"}, {"source_instagram_media_id", "source_instagram_media_id", "string"},
			{"template_url", "template_url", "string"}, {"template_url_spec", "template_url_spec", ""}, {"thumbnail_id", "thumbnail_id", "string"}}},
	// An image's id is its account's and its hash: one hash in two accounts
	// is two images.
	{name: "ad_images", edge: "adimages", probed: true,
		fields: "id,account_id,hash,name,width,height,url_128,permalink_url,status,created_time,updated_time",
		newer:  ",creatives,is_associated_creatives_in_adgroups,original_height,original_width",
		columns: []metaAdsColumn{{"image_id", "id", "string"}, {"account_id", "account_id", "string"}, {"hash", "hash", "string"},
			{"name", "name", "string"}, {"width", "width", "number"}, {"height", "height", "number"}, {"url_128", "url_128", "string"},
			{"permalink_url", "permalink_url", "string"}, {"status", "status", "string"}, {"created_time", "created_time", "string"},
			{"updated_time", "updated_time", "string"},
			{"creatives", "creatives", ""}, {"is_associated_creatives_in_adgroups", "is_associated_creatives_in_adgroups", ""}, {"original_height", "original_height", "number"},
			{"original_width", "original_width", "number"}}},
	// A video, pixel, page or Instagram account may be shared with several
	// ad accounts: each lists it, so its rows are keyed by the account too.
	{name: "ad_videos", edge: "advideos", probed: true, key: []string{"account_id", "video_id"},
		fields: "id,title,length,status,created_time,updated_time",
		newer:  ",description",
		columns: []metaAdsColumn{{"account_id", "!account", "string"}, {"video_id", "id", "string"}, {"title", "title", "string"},
			{"length", "length", "number"}, {"video_status", "status.video_status", "string"}, {"created_time", "created_time", "string"},
			{"updated_time", "updated_time", "string"},
			{"description", "description", "string"}}},
	{name: "ads_pixels", edge: "adspixels", probed: true, key: []string{"account_id", "pixel_id"},
		fields: "id,name,creation_time,last_fired_time,is_unavailable",
		newer:  ",automatic_matching_fields,data_use_setting,description,duplicate_entries,enable_automatic_matching,event_stats,event_time_max,event_time_min,first_party_cookie_status,has_1p_pixel_event,is_consolidated_container,last_upload_app,last_upload_app_changed_time,match_rate_approx,matched_entries,valid_entries",
		columns: []metaAdsColumn{{"account_id", "!account", "string"}, {"pixel_id", "id", "string"}, {"name", "name", "string"},
			{"creation_time", "creation_time", "string"}, {"last_fired_time", "last_fired_time", "string"},
			{"is_unavailable", "is_unavailable", ""},
			{"automatic_matching_fields", "automatic_matching_fields", ""}, {"data_use_setting", "data_use_setting", "string"}, {"description", "description", "string"},
			{"duplicate_entries", "duplicate_entries", "number"}, {"enable_automatic_matching", "enable_automatic_matching", ""}, {"event_stats", "event_stats", "string"},
			{"event_time_max", "event_time_max", "number"}, {"event_time_min", "event_time_min", "number"}, {"first_party_cookie_status", "first_party_cookie_status", "string"},
			{"has_1p_pixel_event", "has_1p_pixel_event", ""}, {"is_consolidated_container", "is_consolidated_container", ""}, {"last_upload_app", "last_upload_app", "string"},
			{"last_upload_app_changed_time", "last_upload_app_changed_time", "number"}, {"match_rate_approx", "match_rate_approx", "number"}, {"matched_entries", "matched_entries", "number"},
			{"valid_entries", "valid_entries", "number"}}},
	// A pixel's events by hour. Refresh the served window once per pixel,
	// however many accounts list it, and retain older hours.
	{name: "ads_pixel_stats", probed: true, key: []string{"pixel_id", "aggregation", "start_time", "value"},
		columns: []metaAdsColumn{{"pixel_id", "", "string"}, {"aggregation", "", "string"}, {"start_time", "", "string"},
			{"value", "", "string"}, {"count", "", "number"}}},
	{name: "ad_labels", edge: "adlabels", probed: true,
		fields: "id,name,created_time,updated_time",
		columns: []metaAdsColumn{{"label_id", "id", "string"}, {"account_id", "!account", "string"}, {"name", "name", "string"},
			{"created_time", "created_time", "string"}, {"updated_time", "updated_time", "string"}}},
	{name: "promoted_pages", edge: "promote_pages", probed: true, key: []string{"account_id", "page_id"},
		fields: "id,name,category,is_published,link",
		columns: []metaAdsColumn{{"account_id", "!account", "string"}, {"page_id", "id", "string"}, {"name", "name", "string"},
			{"category", "category", "string"}, {"is_published", "is_published", ""}, {"link", "link", "string"}}},
	{name: "instagram_accounts", edge: "instagram_accounts", probed: true, key: []string{"account_id", "instagram_account_id"},
		fields: "id,username,is_published,media_count",
		columns: []metaAdsColumn{{"account_id", "!account", "string"}, {"instagram_account_id", "id", "string"},
			{"username", "username", "string"}, {"is_published", "is_published", ""}, {"media_count", "media_count", "number"}}},
	// The chosen catalogs, and each one's items: retailer_id is the
	// shop's own id of the item (a variant's SKU or id).
	{name: "product_catalogs", catalog: true,
		fields: "id,name,vertical,product_count,business{id,name}",
		columns: []metaAdsColumn{{"catalog_id", "id", "string"}, {"name", "name", "string"}, {"vertical", "vertical", "string"},
			{"product_count", "product_count", "number"}, {"business_id", "business.id", "string"}, {"business_name", "business.name", "string"}}},
	{name: "product_items", edge: "products", catalog: true,
		fields: "id,retailer_id,retailer_product_group_id,name,brand,availability,condition,visibility,currency,price,sale_price,url,image_url",
		columns: []metaAdsColumn{{"product_id", "id", "string"}, {"catalog_id", "!catalog", "string"}, {"retailer_id", "retailer_id", "string"},
			{"retailer_product_group_id", "retailer_product_group_id", "string"}, {"name", "name", "string"}, {"brand", "brand", "string"},
			{"availability", "availability", "string"}, {"condition", "condition", "string"}, {"visibility", "visibility", "string"},
			{"currency", "currency", "string"}, {"price", "price", "string"}, {"sale_price", "sale_price", "string"},
			{"url", "url", "string"}, {"image_url", "image_url", "string"}}},
}

// metaAdsEveryStatus is every ad.effective_status: an insights report
// filtered on all of them keeps archived and deleted ads' days, which it
// leaves out by default.
var metaAdsEveryStatus = []string{"ACTIVE", "PAUSED", "DELETED", "PENDING_REVIEW", "DISAPPROVED", "PREAPPROVED", "PENDING_BILLING_INFO",
	"CAMPAIGN_PAUSED", "ARCHIVED", "ADSET_PAUSED", "IN_PROCESS", "WITH_ISSUES"}

// metaAdsWindows are the attribution windows Meta still serves (7d_view
// and 28d_view ended 2026-01-12), each an action's count_<window> and
// value_<window> column.
var metaAdsWindows = []string{"1d_click", "7d_click", "28d_click", "1d_view"}

// metaAdsReport is an insights table: one report per ad and day, by its
// breakdowns, which key it after ad_id and date. actions is
// ad_actions_daily's, a row per action type of each ad's day; products is
// ad_insights_product_daily's, a connector's choice (product_insights),
// which also carries the ad set's attribution setting; a report with
// breakdowns carries each metaAdsFromActions metric by attribution window,
// as it has no ad_actions_daily rows; option names the
// breakdowns choice that reads the report, "" for one every connector
// reads; months is how far back Meta serves it, metaAdsServedMonths when 0.
type metaAdsReport struct {
	name       string
	breakdowns []string
	actions    bool
	products   bool
	option     string
	months     int
}

// chosen says s reads the report.
func (r metaAdsReport) chosen(s MetaAdsSettings) bool {
	switch {
	case r.products:
		return s.ProductInsights
	case r.option != "":
		return slices.Contains(s.Breakdowns, r.option)
	}
	return true
}

// metaAdsFlat are the metrics every report but actions carries, from
// Meta's field of the same name; metaAdsFromActions those it takes from an
// action type (purchases are omni_purchase: web, app and offline).
var (
	metaAdsFlat        = []string{"impressions", "clicks", "inline_link_clicks", "spend", "cpm", "cpc", "ctr"}
	metaAdsFromActions = []struct{ column, list, actionType string }{
		{"purchases", "actions", "omni_purchase"}, {"purchase_value", "action_values", "omni_purchase"},
		{"add_to_cart", "actions", "omni_add_to_cart"}, {"initiate_checkout", "actions", "omni_initiated_checkout"},
		{"landing_page_views", "actions", "landing_page_view"},
	}
	// metaAdsDailyOnly are the metrics only ad_insights_daily carries:
	// unique counts with a breakdown are limited to 13 months, and video
	// watches by an action list each (video_avg_time_watched in seconds).
	metaAdsDailyOnly = []struct{ column, field, actionType string }{
		{"reach", "reach", ""}, {"frequency", "frequency", ""}, {"outbound_clicks", "outbound_clicks", "outbound_click"},
		{"video_p25_watched", "video_p25_watched_actions", "video_view"}, {"video_p50_watched", "video_p50_watched_actions", "video_view"},
		{"video_p75_watched", "video_p75_watched_actions", "video_view"}, {"video_p95_watched", "video_p95_watched_actions", "video_view"},
		{"video_p100_watched", "video_p100_watched_actions", "video_view"},
		{"video_thruplay_watched", "video_thruplay_watched_actions", "video_view"},
		{"video_avg_time_watched", "video_avg_time_watched_actions", "video_view"},
		{"unique_clicks", "unique_clicks", ""}, {"unique_inline_link_clicks", "unique_inline_link_clicks", ""}, {"social_spend", "social_spend", ""}, {"inline_post_engagement", "inline_post_engagement", ""},
	}
	// metaAdsNames are the names ad_insights_daily carries, so a deleted
	// ad, which no object table lists, still reads by name.
	metaAdsNames = []struct{ column, field string }{{"ad_name", "ad_name"}, {"ad_set_name", "adset_name"}, {"campaign_name", "campaign_name"},
		{"objective", "objective"}, {"optimization_goal", "optimization_goal"}, {"attribution_setting", "attribution_setting"},
		{"quality_ranking", "quality_ranking"}, {"engagement_rate_ranking", "engagement_rate_ranking"}, {"conversion_rate_ranking", "conversion_rate_ranking"}}
)

var metaAdsReports = []metaAdsReport{
	{name: metaAdsDailyTable},
	{name: "ad_insights_age_gender_daily", breakdowns: []string{"age", "gender"}},
	{name: "ad_insights_country_daily", breakdowns: []string{"country"}},
	{name: "ad_insights_placement_daily", breakdowns: []string{"publisher_platform", "platform_position"}},
	{name: "ad_actions_daily", actions: true},
	{name: "ad_insights_product_daily", breakdowns: []string{"product_id"}, products: true},
	{name: "ad_insights_region_daily", breakdowns: []string{"region"}, option: "region"},
	{name: "ad_insights_device_platform_daily", breakdowns: []string{"device_platform"}, option: "device_platform"},
	{name: "ad_insights_impression_device_daily", breakdowns: []string{"impression_device"}, option: "impression_device"},
	// An ad's day by the hour of the account's time zone it was shown in,
	// as Meta writes it ("09:00:00 - 09:59:59").
	{name: "ad_insights_hourly", breakdowns: []string{"hourly_stats_aggregated_by_advertiser_time_zone"}, option: "hourly", months: metaAdsHourlyMonths},
}

func metaAdsReportOf(name string) (metaAdsReport, bool) {
	i := slices.IndexFunc(metaAdsReports, func(r metaAdsReport) bool { return r.name == name })
	if i < 0 {
		return metaAdsReport{}, false
	}
	return metaAdsReports[i], true
}

// metaAdsIDColumns start every report's row: who and which day, with
// account_month, the account and the day's month, by which a full read
// keeps a month Meta no longer serves.
var metaAdsIDColumns = []Column{{Name: "account_id", Type: "string"}, {Name: "account_month", Type: "string"}, {Name: "date", Type: "string"},
	{Name: "ad_id", Type: "string"}, {Name: "ad_set_id", Type: "string", Nullable: true}, {Name: "campaign_id", Type: "string", Nullable: true}}

// key is the report's primary key.
func (r metaAdsReport) key() []string {
	key := append([]string{"ad_id", "date"}, r.breakdowns...)
	if r.actions {
		key = append(key, "action_type")
	}
	return key
}

// columns are the report's columns, in the order rows carry them.
func (r metaAdsReport) columns() []Column {
	columns := slices.Clone(metaAdsIDColumns)
	number := func(name string) Column { return Column{Name: name, Type: "number", Nullable: true} }
	if r.actions {
		columns = append(columns, Column{Name: "action_type", Type: "string"}, number("count"), number("value"))
		for _, w := range metaAdsWindows {
			columns = append(columns, number("count_"+w))
		}
		for _, w := range metaAdsWindows {
			columns = append(columns, number("value_"+w))
		}
		return columns
	}
	for _, b := range r.breakdowns {
		columns = append(columns, Column{Name: b, Type: "string"})
	}
	if r.products {
		columns = append(columns, Column{Name: "product_item_id", Type: "string", Nullable: true},
			Column{Name: "attribution_setting", Type: "string", Nullable: true})
	}
	if len(r.breakdowns) == 0 {
		for _, n := range metaAdsNames {
			columns = append(columns, Column{Name: n.column, Type: "string", Nullable: true})
		}
	}
	columns = append(columns, Column{Name: "account_currency", Type: "string", Nullable: true})
	for _, m := range metaAdsFlat {
		columns = append(columns, number(m))
	}
	for _, a := range metaAdsFromActions {
		columns = append(columns, number(a.column))
	}
	if len(r.breakdowns) > 0 {
		for _, a := range metaAdsFromActions {
			for _, w := range metaAdsWindows {
				columns = append(columns, number(a.column+"_"+w))
			}
		}
	}
	if len(r.breakdowns) == 0 {
		for _, m := range metaAdsDailyOnly {
			columns = append(columns, number(m.column))
		}
	}
	return columns
}

// insightFields are the Meta fields the report asks for.
func (r metaAdsReport) insightFields() []string {
	fields := []string{"account_id", "campaign_id", "adset_id", "ad_id"}
	if r.actions {
		return append(fields, "actions", "action_values")
	}
	fields = append(fields, "account_currency")
	if r.products {
		fields = append(fields, "attribution_setting")
	}
	if len(r.breakdowns) == 0 {
		for _, n := range metaAdsNames {
			fields = append(fields, n.field)
		}
		for _, m := range metaAdsDailyOnly {
			fields = append(fields, m.field)
		}
	}
	return append(append(fields, metaAdsFlat...), "actions", "action_values")
}

// metaAdsForeignKeys tie each table to the tables its ids name. An insights
// row of a deleted ad names an ad no table holds: Meta lists deleted ads
// from no edge.
var metaAdsForeignKeys = func() map[string][]ForeignKey {
	account := foreignKey("account_id", "ad_accounts", "account_id")
	out := map[string][]ForeignKey{
		"campaigns":    {account},
		"ad_sets":      {foreignKey("campaign_id", "campaigns", "campaign_id"), account},
		"ads":          {foreignKey("ad_set_id", "ad_sets", "ad_set_id"), foreignKey("campaign_id", "campaigns", "campaign_id"), foreignKey("creative_id", "ad_creatives", "creative_id"), account},
		"ad_creatives": {account},
		"ad_images":    {account}, "ad_videos": {account}, "ads_pixels": {account}, "ad_labels": {account},
		"promoted_pages": {account}, "instagram_accounts": {account},
		"product_items": {foreignKey("catalog_id", "product_catalogs", "catalog_id")},
	}
	for _, r := range metaAdsReports {
		out[r.name] = []ForeignKey{foreignKey("ad_id", "ads", "ad_id"), foreignKey("ad_set_id", "ad_sets", "ad_set_id"),
			foreignKey("campaign_id", "campaigns", "campaign_id"), account}
	}
	return out
}()

type metaAdsKind struct {
	base string
	http *http.Client
}

func (k *metaAdsKind) Name() string        { return "meta_ads" }
func (k *metaAdsKind) DisplayName() string { return "Meta Ads" }

// Prepare takes a system user access token and the settings: ad account
// ids as act_<digits> or <digits>, stored as digits, sorted and once each,
// a history start, YYYY-MM-DD from 2010-01-01 to today (UTC), stored as two
// years before today when it is left empty, so the history grows from a
// fixed day, the more breakdowns, stored once each in
// metaAdsBreakdownOptions' order, the catalog product insights' months,
// 2 to 37 (stored only past 2, and only with product insights), and
// product catalog ids, stored sorted and once each.
func (k *metaAdsKind) Prepare(src Source) (json.RawMessage, error) {
	if !metaAdsTokenRE.MatchString(strings.TrimSpace(src.Secret)) {
		return nil, invalid("enter a Meta system user access token")
	}
	var s MetaAdsSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its token, its ad accounts, its history start, its breakdowns, " +
			"whether it reads catalog product insights and how many months, its product catalogs, and whether it reads monthly invoices")
	}
	ids := make([]string, 0, len(s.AdAccountIDs))
	for _, id := range s.AdAccountIDs {
		digits := strings.TrimPrefix(strings.TrimSpace(id), "act_")
		if !metaAdsAccountRE.MatchString(digits) {
			return nil, invalid("an ad account id is act_ and its digits, or the digits alone: %q is neither", strings.TrimSpace(id))
		}
		ids = append(ids, digits)
	}
	slices.Sort(ids)
	s.AdAccountIDs = slices.Compact(ids)
	var breakdowns []string
	for _, b := range s.Breakdowns {
		b = strings.TrimSpace(b)
		if !slices.ContainsFunc(metaAdsBreakdownOptions, func(o struct{ option, label string }) bool { return o.option == b }) {
			return nil, invalid("%q is no breakdown this connector reads: choose region, device_platform, impression_device or hourly", b)
		}
		breakdowns = append(breakdowns, b)
	}
	s.Breakdowns = nil
	for _, o := range metaAdsBreakdownOptions {
		if slices.Contains(breakdowns, o.option) {
			s.Breakdowns = append(s.Breakdowns, o.option)
		}
	}
	switch {
	case !s.ProductInsights || s.ProductMonths == metaAdsProductMonths:
		s.ProductMonths = 0
	case s.ProductMonths != 0 && (s.ProductMonths < metaAdsProductMonths || s.ProductMonths > metaAdsServedMonths):
		return nil, invalid("catalog product insights read 2 to 37 months")
	}
	catalogs := make([]string, 0, len(s.CatalogIDs))
	for _, id := range s.CatalogIDs {
		if id = strings.TrimSpace(id); !metaAdsCatalogRE.MatchString(id) {
			return nil, invalid("a product catalog id is its digits: %q isn't", id)
		}
		catalogs = append(catalogs, id)
	}
	slices.Sort(catalogs)
	s.CatalogIDs = slices.Compact(catalogs)
	today := metaAdsDay(metaAdsNow())
	s.HistoryStart = strings.TrimSpace(s.HistoryStart)
	if s.HistoryStart == "" {
		s.HistoryStart = today.AddDate(-metaAdsDefaultYears, 0, 0).Format(time.DateOnly)
	}
	start, err := time.Parse(time.DateOnly, s.HistoryStart)
	switch {
	case err != nil:
		return nil, invalid("the history start is a date, YYYY-MM-DD")
	case start.Before(metaAdsEarliest) || start.After(today):
		return nil, invalid("the history start is a day from 2010-01-01 to today")
	}
	return json.Marshal(s)
}

func (k *metaAdsKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }

// metaAdsSettingsOf decodes prepared settings.
func metaAdsSettingsOf(raw json.RawMessage) (MetaAdsSettings, time.Time, error) {
	var s MetaAdsSettings
	if err := json.Unmarshal(orEmpty(raw), &s); err != nil {
		return s, time.Time{}, invalid("the Meta Ads settings are not valid")
	}
	start, err := time.Parse(time.DateOnly, s.HistoryStart)
	if err != nil {
		return s, time.Time{}, invalid("the Meta Ads settings are not valid")
	}
	return s, start, nil
}

// metaAdsDay is t's UTC day.
func metaAdsDay(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

// metaAdsServedFrom is the first day a read asks Meta for, on today: the
// first of the first whole month Meta still serves (months back, less
// metaAdsServedMargin days). A month that starts later is read; one before
// it is kept as stored. Reading whole months only keeps the two apart at
// any time zone: account_month says which.
func metaAdsServedFrom(today time.Time, months int) time.Time {
	oldest := today.AddDate(0, -months, metaAdsServedMargin)
	first := time.Date(oldest.Year(), oldest.Month(), 1, 0, 0, 0, 0, time.UTC)
	if first.Before(oldest) {
		first = first.AddDate(0, 1, 0)
	}
	return first
}

// servedFrom is the first day of r a read asks Meta for, on today: the
// first whole month Meta serves of it (metaAdsServedFrom), and for catalog
// product insights no earlier than the first of the month s's months
// (product_months, else metaAdsProductMonths) start with, today's the
// last. Either is a month's first day, so a full read keeps every month
// before it whole (metaAdsKeptMonths).
func (r metaAdsReport) servedFrom(today time.Time, s MetaAdsSettings) time.Time {
	served := metaAdsServedFrom(today, cmp.Or(r.months, metaAdsServedMonths))
	if !r.products {
		return served
	}
	months := cmp.Or(s.ProductMonths, metaAdsProductMonths)
	window := time.Date(today.Year(), today.Month()-time.Month(months-1), 1, 0, 0, 0, 0, time.UTC)
	return slices.MaxFunc([]time.Time{served, window}, time.Time.Compare)
}

// metaAdsKeptMonths are the months, YYYY-MM, a full read keeps as stored:
// from the history start's month to the month before served, the first
// day it reads.
func metaAdsKeptMonths(start, served time.Time) []string {
	var months []string
	for m := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC); m.Before(served); m = m.AddDate(0, 1, 0) {
		months = append(months, m.Format("2006-01"))
	}
	return months
}

// Discover proves the token (the system user it is, and that it holds
// ads_read or ads_management), lists the ad accounts it reads (the chosen
// ones, each of which must answer, else every one it is assigned, at least
// one) and asks each for a day of insights: an account it can't read
// insights of is refused rather than left out, which would publish its
// days as gone. Each probed object table (an account's images, videos,
// pixels and their stats, labels, pages and Instagram accounts) is asked
// for one object of every account, and is unavailable, with Meta's reason,
// when the token may not read it for one: the rest sync. Each chosen
// product catalog must answer. A test also asks for a day of each report
// the connector chose, and shows the first rows of the object tables.
func (k *metaAdsKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, start, err := metaAdsSettingsOf(src.Settings)
	if err != nil {
		return Discovery{}, err
	}
	c := k.client(src)
	var me struct{ ID, Name string }
	if err := c.get(ctx, "/me", url.Values{"fields": {"id,name"}}, &me); err != nil {
		return Discovery{}, c.refusal(err, "the access token")
	}
	var permissions struct {
		Data []struct{ Permission, Status string }
	}
	if err := c.get(ctx, "/me/permissions", nil, &permissions); err != nil {
		return Discovery{}, c.refusal(err, "the token's permissions")
	}
	if !slices.ContainsFunc(permissions.Data, func(p struct{ Permission, Status string }) bool {
		return p.Status == "granted" && (p.Permission == "ads_read" || p.Permission == "ads_management")
	}) {
		return Discovery{}, refused(nil, "this access token lacks the ads_read permission; generate a new system user token with ads_read")
	}
	accounts, err := c.accounts(ctx, s, metaAdsAccountFields)
	if err != nil {
		return Discovery{}, err
	}
	for _, a := range accounts {
		var probe json.RawMessage
		err := c.get(ctx, "/act_"+a.id+"/insights", url.Values{"date_preset": {"yesterday"}, "limit": {"1"}, "fields": {"impressions"}}, &probe)
		if err != nil {
			return Discovery{}, c.accountRefusal(err, a.id, "the insights of ")
		}
		if src.ForSync {
			continue
		}
		// A test also asks for a day of each chosen report as a sync asks,
		// so a breakdown or field Meta refuses says so now, not at a sync.
		// Meta builds a synchronous answer whole before it pages it, so a
		// large account's day may be too much to answer at once: Meta
		// accepted the breakdown and fields by then, and a sync's
		// asynchronous reports build it, so that passes.
		for _, r := range metaAdsReports {
			if !r.chosen(s) || !r.products && r.option == "" {
				continue
			}
			query := r.form()
			query.Set("date_preset", "yesterday")
			query.Set("limit", "1")
			if err := c.get(ctx, "/act_"+a.id+"/insights", query, &probe); err != nil && !metaAdsTooMuchAtOnce(err) {
				return Discovery{}, c.optionRefusal(err, a.id, r)
			}
		}
	}
	unavailable, err := c.probe(ctx, accounts)
	if err != nil {
		return Discovery{}, err
	}
	catalogs, err := c.catalogs(ctx, s)
	if err != nil {
		return Discovery{}, err
	}
	d := Discovery{Unavailable: unavailable}
	for _, o := range metaAdsObjects {
		if o.catalog && len(s.CatalogIDs) == 0 || slices.ContainsFunc(unavailable, func(u Unavailable) bool { return u.Name == o.name }) {
			continue
		}
		key := o.primaryKey()
		t := Table{Name: o.name, PrimaryKey: key, ForeignKeys: metaAdsForeignKeys[o.name], Dense: true}
		for _, col := range o.columns {
			typ := col.typ
			if typ == "money" {
				typ = "number"
			}
			t.Columns = append(t.Columns, Column{Name: col.name, Type: typ, Nullable: !slices.Contains(key, col.name)})
		}
		d.Tables = append(d.Tables, t)
	}
	for _, r := range metaAdsReports {
		if !r.chosen(s) {
			continue
		}
		keys := metaAdsForeignKeys[r.name]
		if r.products && len(s.CatalogIDs) > 0 {
			keys = append(slices.Clone(keys), foreignKey("product_item_id", "product_items", "product_id"))
		}
		d.Tables = append(d.Tables, Table{Name: r.name, Columns: r.columns(), PrimaryKey: r.key(), ForeignKeys: keys, Dense: true})
	}
	today := metaAdsDay(metaAdsNow())
	if served := metaAdsServedFrom(today, metaAdsServedMonths); start.Before(served) {
		d.Warnings = append(d.Warnings, fmt.Sprintf("Meta serves insights only from %s on, so Foundry never reads the days before it; "+
			"each day Foundry reads stays once Meta no longer serves it", served.Format(time.DateOnly)))
	}
	if hourly, _ := metaAdsReportOf("ad_insights_hourly"); hourly.chosen(s) && start.Before(hourly.servedFrom(today, s)) {
		d.Warnings = append(d.Warnings, fmt.Sprintf("Meta serves insights by hour of day only from %s on, so ad_insights_hourly never reads "+
			"the days before it; each day Foundry reads stays once Meta no longer serves it", hourly.servedFrom(today, s).Format(time.DateOnly)))
	}
	if products, _ := metaAdsReportOf("ad_insights_product_daily"); s.ProductInsights && s.ProductMonths > metaAdsProductMonths {
		from := slices.MaxFunc([]time.Time{start, products.servedFrom(today, s)}, time.Time.Compare)
		d.Warnings = append(d.Warnings, fmt.Sprintf("catalog product insights read %d months, one report a day: every daily full read "+
			"builds %d reports for each ad account again, which can take hours; fewer months read faster",
			s.ProductMonths, int(today.Sub(from).Hours()/24)+1))
	}
	if c.tier == "development_access" {
		d.Warnings = append(d.Warnings, "this app has Meta's development access tier, whose low rate limit makes large accounts sync slowly; "+
			"ask for standard access in the app's Marketing API settings")
	}
	if s.MonthlyInvoices {
		table := metaAdsInvoiceTable()
		// Discovery can't tell whether the invoices are wanted, so they get
		// one try and little time: retries would spend the sync's deadline.
		probeCtx, cancel := context.WithTimeout(ctx, metaAdsInvoiceProbe)
		defer cancel()
		c.once = true
		err := c.invoices(probeCtx, accounts, start, true, func(row map[string]any) error {
			if src.ForSync || len(table.Preview) >= metaAdsPreviewRows {
				return nil
			}
			data, err := json.Marshal(row)
			if err == nil {
				table.Preview = append(table.Preview, data)
			}
			return err
		})
		c.once = false
		if err != nil {
			var graph *metaAdsError
			reason := c.refusal(err, "the monthly invoices")
			denied := errors.Is(err, errMetaAdsNoInvoiceBusiness) || (errors.As(err, &graph) && graph.denied())
			if !denied && !metaAdsTableAlone(ctx, err) {
				return Discovery{}, reason
			}
			// A sync keeps a table whose probe only failed for now: its read
			// fails it alone, so even a first sync reports it.
			if !denied && src.ForSync {
				d.Tables = append(d.Tables, table)
			} else {
				d.Unavailable = append(d.Unavailable, Unavailable{Name: table.Name, Reason: reason.Error()})
			}
		} else {
			d.Tables = append(d.Tables, table)
			if !src.ForSync {
				d.Warnings = append(d.Warnings, "monthly invoices without account IDs or with any unselected account are omitted; their totals cannot be allocated safely")
			}
		}
	}
	if src.ForSync || len(accounts) == 0 {
		return d, nil
	}
	for i, t := range d.Tables {
		var preview []json.RawMessage
		add := func(row map[string]any) error {
			if len(preview) == metaAdsPreviewRows {
				return errMetaAdsEnough
			}
			b, err := json.Marshal(row)
			preview = append(preview, b)
			return err
		}
		switch o := metaAdsObjectOf(t.Name); {
		case o == nil, o.name == "ad_creatives", o.name == "ads_pixel_stats":
			continue
		case o.name == "ad_accounts":
			for _, a := range accounts {
				_ = add(metaAdsRow(*o, a.fields, a.fields))
			}
		case o.name == "product_catalogs":
			for _, raw := range catalogs {
				_ = add(metaAdsRow(*o, raw, nil))
			}
		case o.name == "product_items":
			catalog := map[string]any{"catalog_id": s.CatalogIDs[0]}
			if err := c.list(ctx, "/"+s.CatalogIDs[0]+"/"+o.edge, o.query(metaAdsPreviewRows), func(raw map[string]any) error {
				return add(metaAdsRow(*o, raw, catalog))
			}); err != nil && !errors.Is(err, errMetaAdsEnough) {
				return Discovery{}, c.catalogRefusal(err, s.CatalogIDs[0])
			}
		default:
			if err := c.list(ctx, "/act_"+accounts[0].id+"/"+o.edge, o.query(metaAdsPreviewRows), func(raw map[string]any) error {
				return add(metaAdsRow(*o, raw, accounts[0].fields))
			}); err != nil && !errors.Is(err, errMetaAdsEnough) {
				return Discovery{}, c.accountRefusal(err, accounts[0].id, "the "+strings.ReplaceAll(o.name, "_", " ")+" of ")
			}
		}
		d.Tables[i].Preview = preview
	}
	return d, nil
}

// probe asks every account for one object of each probed edge, and the
// stats of the first pixel each lists: the tables the token may not read
// for some account (a permission Meta denies or a capability the app lacks,
// or an edge or field it refuses or deprecated), with Meta's reason. The
// pixels' stats are unavailable with the pixels. A rejected token, a blocked
// app or any other refusal fails the read.
func (c *metaAdsClient) probe(ctx context.Context, accounts []metaAdsAccount) ([]Unavailable, error) {
	var out []Unavailable
	has := func(name string) bool {
		return slices.ContainsFunc(out, func(u Unavailable) bool { return u.Name == name })
	}
	lacks := func(name, account string, err error) error {
		var e *metaAdsError
		what := "the " + strings.ReplaceAll(name, "_", " ") + " of "
		if !errors.As(err, &e) || e.rejected() || e.Code == 368 || !e.denied() && !slices.Contains([]int{3, 12, 100}, e.Code) {
			return c.accountRefusal(err, account, what)
		}
		if !has(name) {
			out = append(out, Unavailable{Name: name, Reason: fmt.Sprintf("Meta refused reading %sad account act_%s: %s", what, account,
				cmp.Or(e.Message, "no reason given"))})
		}
		return nil
	}
	now := metaAdsNow().UTC().Truncate(time.Hour)
	for _, a := range accounts {
		for _, o := range metaAdsObjects {
			if !o.probed || o.edge == "" || has(o.name) {
				continue
			}
			var page struct {
				Data []map[string]any `json:"data"`
			}
			if err := c.get(ctx, "/act_"+a.id+"/"+o.edge, o.query(1), &page); err != nil {
				if err := lacks(o.name, a.id, err); err != nil {
					return nil, err
				}
				continue
			}
			if o.name != "ads_pixels" || len(page.Data) == 0 || has("ads_pixel_stats") {
				continue
			}
			var stats json.RawMessage
			pixel := metaAdsText(page.Data[0]["id"])
			if err := c.get(ctx, "/"+url.PathEscape(pixel)+"/stats", metaAdsStatsQuery(now.Add(-time.Hour), now), &stats); err != nil {
				if err := lacks("ads_pixel_stats", a.id, err); err != nil {
					return nil, err
				}
			}
		}
	}
	if i := slices.IndexFunc(out, func(u Unavailable) bool { return u.Name == "ads_pixels" }); i >= 0 && !has("ads_pixel_stats") {
		out = append(out, Unavailable{Name: "ads_pixel_stats", Reason: "it reads the ads pixels: " + out[i].Reason})
	}
	return out, nil
}

// metaAdsStatsQuery asks a pixel's stats edge for its events by hour from
// from to to.
func metaAdsStatsQuery(from, to time.Time) url.Values {
	return url.Values{"aggregation": {"event"}, "start_time": {strconv.FormatInt(from.Unix(), 10)},
		"end_time": {strconv.FormatInt(to.Unix(), 10)}}
}

// catalogs reads each chosen product catalog: one the token can't read is
// refused, as reading the others alone would publish its items as gone.
func (c *metaAdsClient) catalogs(ctx context.Context, s MetaAdsSettings) ([]map[string]any, error) {
	fields := metaAdsObjectOf("product_catalogs").fields
	out := make([]map[string]any, 0, len(s.CatalogIDs))
	for _, id := range s.CatalogIDs {
		var raw map[string]any
		if err := c.get(ctx, "/"+id, url.Values{"fields": {fields}}, &raw); err != nil {
			return nil, c.catalogRefusal(err, id)
		}
		if got := metaAdsText(raw["id"]); got != id {
			return nil, fmt.Errorf("meta ads: product catalog %s answered as %q", id, got)
		}
		out = append(out, raw)
	}
	return out, nil
}

// errMetaAdsEnough stops a listing once a preview has its rows.
var errMetaAdsEnough = errors.New("meta ads: enough rows")

func metaAdsObjectOf(name string) *metaAdsObject {
	i := slices.IndexFunc(metaAdsObjects, func(o metaAdsObject) bool { return o.name == name })
	if i < 0 {
		return nil
	}
	return &metaAdsObjects[i]
}

// query is an edge's listing: its fields, its statuses and its page.
func (o metaAdsObject) query(limit int) url.Values {
	query := url.Values{"fields": {o.fields + o.newer}, "limit": {strconv.Itoa(limit)}}
	if len(o.statuses) > 0 {
		statuses, _ := json.Marshal(o.statuses)
		query.Set("effective_status", string(statuses))
	}
	return query
}

// Sync writes every row of a table: an object's for each account, or a
// report's from the first day read (the history start, or the first whole
// month Meta serves) to today, keeping the stored months before it
// (metaAdsKeptMonths) of each account read.
func (k *metaAdsKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	s, start, err := metaAdsSettingsOf(src.Settings)
	if err != nil {
		return table, err
	}
	c := k.client(src)
	fields := metaAdsAccountFields
	if table.Name == "ad_accounts" {
		fields += metaAdsObjectOf(table.Name).newer
	}
	accounts, err := c.accounts(ctx, s, fields)
	if err != nil {
		return table, err
	}
	if r, ok := metaAdsReportOf(table.Name); ok {
		today := metaAdsDay(metaAdsNow())
		served := r.servedFrom(today, s)
		from := slices.MaxFunc([]time.Time{start, served}, time.Time.Compare)
		coversKeeping(w, from, today, start)
		if err := c.readReport(ctx, accounts, r, from, today, w); err != nil {
			return table, err
		}
		for _, a := range accounts {
			for _, month := range metaAdsKeptMonths(start, served) {
				if err := keepWhere(w, "account_month", a.id+":"+month); err != nil {
					return table, err
				}
			}
		}
		return table, nil
	}
	if table.Name == metaAdsInvoiceTableName {
		if !s.MonthlyInvoices {
			return table, invalid("enable monthly invoices before syncing %q", table.Name)
		}
		if err := c.invoices(ctx, accounts, start, false, w.Write); err != nil {
			refusal := c.refusal(err, "the monthly invoices")
			if !metaAdsTableAlone(ctx, err) {
				return table, refusal
			}
			var graph *metaAdsError
			return table, &TableLimitError{Err: refusal, Passing: !errors.As(err, &graph) || !graph.denied(),
				Message: fmt.Sprintf("table %s can't be synced: %s", table.Name, refusal)}
		}
		covers(w, start, metaAdsDay(metaAdsNow()))
		return table, nil
	}
	o := metaAdsObjectOf(table.Name)
	switch {
	case o == nil:
		return table, invalid("Meta Ads has no table %q", table.Name)
	case o.name == "ads_pixel_stats":
		return table, c.pixelStats(ctx, accounts, metaAdsNow().UTC().Truncate(time.Hour), w)
	case o.name == "product_catalogs":
		catalogs, err := c.catalogs(ctx, s)
		for _, raw := range catalogs {
			if err := w.Write(metaAdsRow(*o, raw, nil)); err != nil {
				return table, err
			}
		}
		return table, err
	case o.catalog:
		for _, id := range s.CatalogIDs {
			catalog := map[string]any{"catalog_id": id}
			if err := c.list(ctx, "/"+id+"/"+o.edge, o.query(metaAdsPage), func(raw map[string]any) error {
				return w.Write(metaAdsRow(*o, raw, catalog))
			}); err != nil {
				return table, c.catalogRefusal(err, id)
			}
		}
		return table, nil
	}
	for _, a := range accounts {
		// An image's id names its account, so each account's are written
		// once it is read, never every account's held at once.
		images := map[string]map[string]any{}
		write := func(raw map[string]any) error { return w.Write(metaAdsRow(*o, raw, a.fields)) }
		if o.name == "ad_images" {
			write = func(raw map[string]any) error {
				row := metaAdsRow(*o, raw, a.fields)
				id := metaAdsText(row["image_id"])
				if id == "" {
					return w.Write(row)
				}
				previous, exists := images[id]
				account, hash := metaAdsText(row["account_id"]), metaAdsText(row["hash"])
				if !exists || (account != "" && hash != "" && account == previous["account_id"] && hash == previous["hash"] && metaAdsImageNewer(row, previous)) {
					images[id] = row
				}
				return nil
			}
		}
		switch o.name {
		case "ad_accounts":
			err = write(a.fields)
		case "ad_creatives":
			err = c.creatives(ctx, a.id, write)
		default:
			err = c.list(ctx, "/act_"+a.id+"/"+o.edge, o.query(metaAdsPage), write)
		}
		if err != nil {
			return table, c.accountRefusal(err, a.id, "the "+strings.ReplaceAll(o.name, "_", " ")+" of ")
		}
		for _, id := range slices.Sorted(maps.Keys(images)) {
			if err := w.Write(images[id]); err != nil {
				return table, err
			}
		}
	}
	return table, nil
}

func metaAdsImageNewer(candidate, previous map[string]any) bool {
	parse := func(row map[string]any) (time.Time, error) {
		value := metaAdsText(row["created_time"])
		t, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			t, err = time.Parse("2006-01-02T15:04:05-0700", value)
		}
		return t, err
	}
	old, oldErr := parse(previous)
	next, nextErr := parse(candidate)
	return oldErr == nil && nextErr == nil && next.After(old)
}

// creatives writes the creatives of an account's ads, each once, read with
// the ads that use them (field expansion), a page of metaAdsCreativePage
// ads a request: an account's creative listing stops at 50,000, Graph reads
// no objects by ids since v26.0, and a read per creative would spend an
// hour's calls of a large account at every sync. A page Graph refuses to
// expand (100, as for a creative it no longer has, or 1, asked for too much)
// is read again with its creatives' ids alone. A creative that comes back as
// its id alone is read by itself, and left out when Meta no longer has it
// (100/33). A page too heavy for Meta is asked for again, half as long, then
// without the newer fields (get), before it is read by ids.
func (c *metaAdsClient) creatives(ctx context.Context, account string, write func(map[string]any) error) error {
	o := metaAdsObjectOf("ad_creatives")
	fields := o.fields + o.newer
	path := "/act_" + account + "/ads"
	expanded := metaAdsObjectOf("ads").query(min(metaAdsPage, metaAdsCreativePage))
	expanded.Set("fields", "creative{"+fields+"}")
	bare := maps.Clone(expanded)
	bare.Set("fields", "creative{id}")
	seen := map[string]bool{}
	for after := ""; ; {
		ads, next, err := c.page(ctx, path, expanded, after)
		if limit, _ := strconv.Atoi(expanded.Get("limit")); metaAdsTooMuchAtOnce(err) && limit > metaAdsShortPage {
			expanded.Set("limit", strconv.Itoa(limit/2))
			continue
		}
		if e := (*metaAdsError)(nil); errors.As(err, &e) && (e.Code == 100 || e.Code == 1) {
			ads, next, err = c.page(ctx, path, bare, after)
		}
		if err != nil {
			return err
		}
		for _, ad := range ads {
			creative := metaAdsMap(ad["creative"])
			id := metaAdsText(creative["id"])
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			if len(creative) == 1 {
				if err := c.get(ctx, "/"+url.PathEscape(id), url.Values{"fields": {fields}}, &creative); err != nil {
					if e := (*metaAdsError)(nil); errors.As(err, &e) && e.Code == 100 && e.Subcode == 33 {
						continue
					}
					return err
				}
			}
			if err := write(creative); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		after = next
	}
}

// pixelStats refreshes the requested hours for each visible pixel once,
// and retains older hours only for those same pixels.
func (c *metaAdsClient) pixelStats(ctx context.Context, accounts []metaAdsAccount, to time.Time, w RowWriter) error {
	o := metaAdsObjectOf("ads_pixels")
	seen := map[string]bool{}
	var pixels []string
	for _, a := range accounts {
		if err := c.list(ctx, "/act_"+a.id+"/"+o.edge, o.query(metaAdsPage), func(raw map[string]any) error {
			if id := metaAdsText(raw["id"]); id != "" && !seen[id] {
				seen[id] = true
				pixels = append(pixels, id)
			}
			return nil
		}); err != nil {
			return c.accountRefusal(err, a.id, "the ads pixels of ")
		}
	}
	// Meta's rolling lookback is relative to when it serves each request.
	floor := func() time.Time {
		return metaAdsNow().UTC().Truncate(time.Hour).AddDate(0, 0, -metaAdsPixelStatsDays).Add(time.Hour)
	}
	cutoffs := make(map[string]time.Time, len(pixels))
	if keeper, ok := w.(interface {
		KeepUnwrittenBeforeFor(string, string, map[string]time.Time) error
	}); ok {
		if err := keeper.KeepUnwrittenBeforeFor("start_time", "pixel_id", cutoffs); err != nil {
			return err
		}
	}
	for _, pixel := range pixels {
		from := floor()
		cutoff := from
		if !from.Before(to) {
			cutoffs[pixel] = to
			continue
		}
		err := c.list(ctx, "/"+url.PathEscape(pixel)+"/stats", metaAdsStatsQuery(from, to), func(raw map[string]any) error {
			if now := floor(); now.After(cutoff) {
				cutoff = now
			}
			start, aggregation := metaAdsText(raw["start_time"]), metaAdsText(raw["aggregation"])
			if start == "" {
				return fmt.Errorf("meta ads: the stats of pixel %s have an hour without its start_time", pixel)
			}
			// Keep the original query on cursor pages. A response can arrive
			// after its oldest requested hour has become partial.
			if cutoff.After(from) {
				at, err := ParseRowTime(start)
				if err != nil {
					return err
				}
				if at.Before(cutoff) {
					return nil
				}
			}
			entries, _ := raw["data"].([]any)
			for _, e := range entries {
				m := metaAdsMap(e)
				row := map[string]any{"pixel_id": pixel, "aggregation": cmp.Or(aggregation, "event"), "start_time": start,
					"value": metaAdsText(m["value"]), "count": metaAdsNumber(m["count"])}
				if err := w.Write(row); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return c.refusal(err, "the stats of pixel "+pixel)
		}
		if now := floor(); now.After(cutoff) {
			cutoff = now
		}
		if cutoff.After(to) {
			cutoff = to
		}
		cutoffs[pixel] = cutoff
	}
	return nil
}

// metaAdsRow is an object listed by the ad account (or catalog) whose
// fields are of as its table stores it: a !account or !catalog column
// takes its account_id or catalog_id, money its currency.
func metaAdsRow(o metaAdsObject, raw, of map[string]any) map[string]any {
	row := make(map[string]any, len(o.columns))
	for _, col := range o.columns {
		v := metaAdsField(raw, col.field)
		if by, ok := strings.CutPrefix(col.field, "!"); ok {
			v = of[by+"_id"]
		}
		switch col.typ {
		case "string":
			row[col.name] = metaAdsTextOrNil(v)
		case "number":
			row[col.name] = metaAdsNumber(v)
		case "money":
			row[col.name] = metaAdsMoney(v, metaAdsText(of["currency"]))
		default:
			row[col.name] = v
		}
	}
	return row
}

// metaAdsField is the value at a dotted path of a Meta object; nil when any
// part is absent.
func metaAdsField(raw map[string]any, path string) any {
	var v any = raw
	for _, part := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[part]
	}
	return v
}

// metaAdsText is a JSON value as text: a string as it is, a number as Meta wrote it.
func metaAdsText(v any) string {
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

func metaAdsTextOrNil(v any) any {
	if v == nil {
		return nil
	}
	return metaAdsText(v)
}

// metaAdsNumber is a metric as a JSON number: Meta writes most of them as
// strings of digits. Anything that isn't a number is nil.
func metaAdsNumber(v any) any {
	text := strings.TrimSpace(metaAdsText(v))
	if _, err := strconv.ParseFloat(text, 64); err != nil {
		return nil
	}
	return json.Number(text)
}

// metaAdsWholeCurrencies are the currencies whose amounts Meta sends in
// whole units (offset 1); every other's are hundredths (offset 100).
var metaAdsWholeCurrencies = []string{"CLP", "COP", "CRC", "HUF", "IDR", "ISK", "JPY", "KRW", "PYG", "TWD", "VND"}

// metaAdsMoney is an amount Meta sends in currency's minor unit (5000 is
// 50.00 euros) in its major unit, as insights' spend is, exactly; nil
// when it isn't a number.
func metaAdsMoney(v any, currency string) any {
	n, ok := metaAdsNumber(v).(json.Number)
	if !ok {
		return nil
	}
	if slices.Contains(metaAdsWholeCurrencies, strings.ToUpper(currency)) {
		return n
	}
	r, ok := new(big.Rat).SetString(n.String())
	if !ok {
		return nil
	}
	_, fraction, _ := strings.Cut(n.String(), ".")
	return json.Number(r.Quo(r, big.NewRat(100, 1)).FloatString(2 + len(fraction)))
}

// metaAdsAccount is an ad account a read covers: its digits and fields.
type metaAdsAccount struct {
	id     string
	fields map[string]any
}

// accounts are the ad accounts s reads, by id: the chosen ones, each of
// which must answer (reading the others alone would publish its rows as
// gone), else every account the system user is assigned, of which there
// must be one.
func (c *metaAdsClient) accounts(ctx context.Context, s MetaAdsSettings, fields string) ([]metaAdsAccount, error) {
	var out []metaAdsAccount
	add := func(raw map[string]any) error {
		id := metaAdsText(raw["account_id"])
		if !metaAdsAccountRE.MatchString(id) {
			return fmt.Errorf("meta ads: an ad account has no account_id (%v)", raw["account_id"])
		}
		out = append(out, metaAdsAccount{id: id, fields: raw})
		return nil
	}
	if len(s.AdAccountIDs) == 0 {
		if err := c.list(ctx, "/me/adaccounts", url.Values{"fields": {fields}, "limit": {strconv.Itoa(metaAdsPage)}}, add); err != nil {
			return nil, c.refusal(err, "the system user's ad accounts")
		}
		if len(out) == 0 {
			return nil, refused(nil, "the system user is assigned no ad account; assign one in Business settings › Accounts › Ad accounts")
		}
		slices.SortFunc(out, func(a, b metaAdsAccount) int { return cmp.Compare(a.id, b.id) })
		return out, nil
	}
	for _, id := range s.AdAccountIDs {
		var raw map[string]any
		if err := c.get(ctx, "/act_"+id, url.Values{"fields": {fields}}, &raw); err != nil {
			return nil, c.accountRefusal(err, id, "")
		}
		if err := add(raw); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// metaAdsJob is one asynchronous insights report of an account over the
// days from to to, its run once started, and whether it is a second try.
type metaAdsJob struct {
	from, to time.Time
	run      string
	retried  bool
}

// of names job's report in a failure.
func (j *metaAdsJob) of(account string, r metaAdsReport) string {
	return fmt.Sprintf("%s of ad account act_%s, %s to %s", r.name, account, j.from.Format(time.DateOnly), j.to.Format(time.DateOnly))
}

// report gives sink each row of report r of an account for the days from to
// to (UTC days, which Meta reads as the account's own), through Meta's
// asynchronous reports, metaAdsChunkDays a report and metaAdsJobsAtOnce at
// once. A report that couldn't start or finish is split in two when Meta
// found it too large or didn't finish it in time, and when it failed or
// expired started again once, then split (retry). Its rows are read only
// once it completed, and a page that fails fails the read: reading a report
// again would write its rows twice. A row of a day outside the report's days
// fails it too: a full read keeps the days before from as stored. A product
// report asks for one day a report, and fails on an ad that reaches
// metaAdsProductLimit products that day: Meta may have left the rest of its
// products out. A read whose sync runs out of time fails naming the report
// it was at.
func (c *metaAdsClient) report(ctx context.Context, account string, r metaAdsReport, from, to time.Time, sink metaAdsSink) (err error) {
	var at *metaAdsJob
	defer func() {
		if err != nil && at != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = refused(err, "the sync ran out of time reading %s; Helix will retry", at.of(account, r))
		}
	}()
	chunk := metaAdsChunkDays
	if r.products {
		chunk = 1
	}
	var queue []*metaAdsJob
	for day := from; !day.After(to); day = day.AddDate(0, 0, chunk) {
		queue = append(queue, &metaAdsJob{from: day, to: slices.MinFunc([]time.Time{day.AddDate(0, 0, chunk-1), to}, time.Time.Compare)})
	}
	for len(queue) > 0 {
		batch := queue[:min(len(queue), metaAdsJobsAtOnce)]
		queue = queue[len(batch):]
		failed := make([]error, len(batch))
		for i, job := range batch {
			failed[i] = c.start(ctx, account, r, job)
		}
		var again []*metaAdsJob
		for i, job := range batch {
			at = job
			err := failed[i]
			if err == nil {
				waited := reportWait(ctx)
				err = c.await(ctx, account, r, job)
				waited()
			}
			if err != nil {
				jobs, err := c.retry(r, job, err, account)
				if err != nil {
					return err
				}
				again = append(again, jobs...)
				continue
			}
			products := map[string]map[string]bool{} // an ad's products in the report
			err = c.list(ctx, "/"+job.run+"/insights", url.Values{"limit": {strconv.Itoa(metaAdsPage)}}, func(raw map[string]any) error {
				if r.products {
					if err := metaAdsProductCount(products, raw, account); err != nil {
						return err
					}
				}
				return metaAdsReportRows(r, raw, job.from, job.to, sink)
			})
			switch {
			case err != nil && (r.products || r.option != ""):
				return c.optionRefusal(err, account, r)
			case err != nil:
				return c.accountRefusal(err, account, "the insights of ")
			}
			if sink.whole != nil {
				if err := sink.whole(job.from, job.to); err != nil {
					return err
				}
			}
		}
		queue = append(again, queue...)
	}
	return nil
}

// errMetaAdsUnfinished is a report Meta didn't finish in metaAdsReportWait.
var errMetaAdsUnfinished = errors.New("meta ads: the report did not finish")

// retry is what follows a report of r that couldn't start or finish with
// err: its halves when Meta found it too large or didn't finish it in time,
// itself once more when it failed, expired or met a passing error, then its
// halves too when Meta couldn't build it, since it says so of a report that
// is too much for it as well, else the refusal. A refusal of the token, the
// app or what is asked for is never halved, nor an outage. A product report
// is one day, which can't be split: Meta finding it too large is a limit of
// that table alone (TableLimitError).
func (c *metaAdsClient) retry(r metaAdsReport, job *metaAdsJob, err error, account string) ([]*metaAdsJob, error) {
	var e *metaAdsError
	graph := errors.As(err, &e)
	heavy := errors.Is(err, errMetaAdsUnfinished) || graph && (e.tooLarge() ||
		job.retried && (e.failedJob || e.Code == 1) && !e.rejected() && e.Code != 368 && !e.ofFields())
	switch {
	case heavy && job.to.After(job.from):
		days := int(job.to.Sub(job.from).Hours()/24) + 1
		middle := job.from.AddDate(0, 0, days/2)
		return []*metaAdsJob{{from: job.from, to: middle.AddDate(0, 0, -1)}, {from: middle, to: job.to}}, nil
	case !graph:
		return nil, err
	case !job.retried && (e.failedJob || e.transient()):
		return []*metaAdsJob{{from: job.from, to: job.to, retried: true}}, nil
	case r.products && e.tooLarge():
		return nil, tableLimit(err, "table %s keeps what it held: Meta found ad account act_%s's catalog product insights of %s "+
			"too large to build; it is read again at the next daily full read, or turn off Catalog product insights to stop reading it",
			r.name, account, job.from.Format(time.DateOnly))
	case r.products, r.option != "":
		return nil, c.optionRefusal(err, account, r)
	case e.failedJob:
		return nil, refused(err, "Meta could not build the report of %s: %s", job.of(account, r), e.Message)
	}
	return nil, c.accountRefusal(err, account, "the insights of ")
}

// metaAdsProductCount counts a product report's row among its ad's
// products, and fails once an ad has metaAdsProductLimit of them: Meta
// returns no more, so it may have left some out. A row Meta ties to no
// product (off-Meta web conversions, which Meta returns without the
// breakdown's value) counts as none.
func metaAdsProductCount(products map[string]map[string]bool, raw map[string]any, account string) error {
	const table = "ad_insights_product_daily"
	ad, product := metaAdsText(raw["ad_id"]), metaAdsText(raw["product_id"])
	if product == "" {
		return nil
	}
	if products[ad] == nil {
		products[ad] = map[string]bool{}
	}
	products[ad][product] = true
	if len(products[ad]) >= metaAdsProductLimit {
		return tableLimit(nil, "table %s keeps what it held: Meta returned %d catalog products for ad %s of ad account act_%s on %s, "+
			"the most it returns for one ad, so that day may be missing some; it is read again at the next daily full read, "+
			"or turn off Catalog product insights to stop reading it",
			table, metaAdsProductLimit, ad, account, metaAdsText(raw["date_start"]))
	}
	return nil
}

// form is a report's parameters but its days: every ad's day, archived and
// deleted ads included, by r's breakdowns, with each attribution window.
func (r metaAdsReport) form() url.Values {
	filter, _ := json.Marshal([]map[string]any{{"field": "ad.effective_status", "operator": "IN", "value": metaAdsEveryStatus}})
	windows, _ := json.Marshal(metaAdsWindows)
	form := url.Values{"level": {"ad"}, "time_increment": {"1"}, "filtering": {string(filter)},
		"fields": {strings.Join(r.insightFields(), ",")}, "action_attribution_windows": {string(windows)}}
	if len(r.breakdowns) > 0 {
		form.Set("breakdowns", strings.Join(r.breakdowns, ","))
	}
	if r.products {
		form.Set("product_id_limit", strconv.Itoa(metaAdsProductLimit))
	}
	return form
}

// start starts job's report and records its run.
func (c *metaAdsClient) start(ctx context.Context, account string, r metaAdsReport, job *metaAdsJob) error {
	span, _ := json.Marshal(map[string]string{"since": job.from.Format(time.DateOnly), "until": job.to.Format(time.DateOnly)})
	form := r.form()
	form.Set("time_range", string(span))
	var started struct {
		ReportRunID string `json:"report_run_id"`
	}
	if err := c.call(ctx, http.MethodPost, "/act_"+account+"/insights", form, &started); err != nil {
		return err
	}
	if started.ReportRunID == "" {
		return fmt.Errorf("meta ads: a report of act_%s started with no report_run_id", account)
	}
	job.run = started.ReportRunID
	return nil
}

// await polls the run of job, report r of account, until it completes: an
// error for one that failed or expired, with Meta's reason.
func (c *metaAdsClient) await(ctx context.Context, account string, r metaAdsReport, job *metaAdsJob) error {
	wait := metaAdsPoll
	deadline := time.Now().Add(metaAdsReportWait)
	for {
		var run struct {
			Status       string      `json:"async_status"`
			Percent      json.Number `json:"async_percent_completion"`
			ErrorCode    int         `json:"error_code"`
			ErrorSubcode int         `json:"error_subcode"`
			ErrorMessage string      `json:"error_message"`
		}
		if err := c.get(ctx, "/"+job.run, url.Values{"fields": {"async_status,async_percent_completion,error_code,error_subcode,error_message"}}, &run); err != nil {
			return err
		}
		switch run.Status {
		case "Job Completed":
			if run.Percent.String() == "100" {
				return nil
			}
		case "Job Failed", "Job Skipped":
			return &metaAdsError{Code: run.ErrorCode, Subcode: run.ErrorSubcode, Message: cmp.Or(run.ErrorMessage, run.Status), failedJob: true}
		}
		if time.Now().After(deadline) {
			slog.WarnContext(ctx, "meta ads report did not finish", "report_run_id", job.run, "status", run.Status,
				"percent", run.Percent.String(), "waited", metaAdsReportWait)
			return refused(errMetaAdsUnfinished, "Meta did not finish the report of %s, within %s (%s, %s%%); Helix will retry",
				job.of(account, r), metaAdsReportWait, run.Status, cmp.Or(run.Percent.String(), "0"))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, metaAdsPollMost)
	}
}

// metaAdsReportRows gives sink the rows of one report row of Meta's: itself
// as its table stores it, or, for actions, a row per action type.
func metaAdsReportRows(r metaAdsReport, raw map[string]any, from, to time.Time, sink metaAdsSink) error {
	date := metaAdsText(raw["date_start"])
	day, err := time.Parse(time.DateOnly, date)
	account, ad := metaAdsText(raw["account_id"]), metaAdsText(raw["ad_id"])
	switch {
	case err != nil || account == "" || ad == "":
		return fmt.Errorf("meta ads %s: a row has no day, account or ad (%v, %v, %v)", r.name, raw["date_start"], raw["account_id"], raw["ad_id"])
	case day.Before(from) || day.After(to):
		return fmt.Errorf("meta ads %s: a row of %s is outside the days asked for, %s to %s", r.name, date,
			from.Format(time.DateOnly), to.Format(time.DateOnly))
	}
	row := map[string]any{"account_id": account, "account_month": account + ":" + date[:7], "date": date, "ad_id": ad,
		"ad_set_id": metaAdsTextOrNil(raw["adset_id"]), "campaign_id": metaAdsTextOrNil(raw["campaign_id"])}
	if r.actions {
		return metaAdsActionRows(row, raw, sink.write)
	}
	for _, b := range r.breakdowns {
		row[b] = metaAdsText(raw[b])
	}
	if r.products {
		row["product_item_id"] = metaAdsProductItem(raw["product_id"])
		row["attribution_setting"] = metaAdsTextOrNil(raw["attribution_setting"])
	}
	if len(r.breakdowns) > 0 {
		for _, a := range metaAdsFromActions {
			for _, w := range metaAdsWindows {
				row[a.column+"_"+w] = metaAdsActionOf(raw[a.list], a.actionType, w)
			}
		}
	}
	if len(r.breakdowns) == 0 {
		for _, n := range metaAdsNames {
			row[n.column] = metaAdsTextOrNil(raw[n.field])
		}
		for _, m := range metaAdsDailyOnly {
			if m.actionType == "" {
				row[m.column] = metaAdsNumber(raw[m.field])
			} else {
				row[m.column] = metaAdsActionOf(raw[m.field], m.actionType, "value")
			}
		}
	}
	row["account_currency"] = metaAdsTextOrNil(raw["account_currency"])
	for _, m := range metaAdsFlat {
		row[m] = metaAdsNumber(raw[m])
	}
	for _, a := range metaAdsFromActions {
		row[a.column] = metaAdsActionOf(raw[a.list], a.actionType, "value")
	}
	if r.name == metaAdsDailyTable && sink.nothing != nil && metaAdsNothing(row, raw) {
		return sink.nothing(row)
	}
	return sink.write(row)
}

// metaAdsActionRows writes a row per action type an ad's day has in actions
// or action_values: its count and value as the ad set's attribution setting
// counts them, then by each window.
func metaAdsActionRows(ids, raw map[string]any, write func(map[string]any) error) error {
	var types []string
	for _, list := range []string{"actions", "action_values"} {
		entries, _ := raw[list].([]any)
		for _, e := range entries {
			if t := metaAdsText(metaAdsField(metaAdsMap(e), "action_type")); t != "" {
				types = append(types, t)
			}
		}
	}
	slices.Sort(types)
	for _, t := range slices.Compact(types) {
		row := make(map[string]any, len(ids)+11)
		for k, v := range ids {
			row[k] = v
		}
		row["action_type"] = t
		row["count"] = metaAdsActionOf(raw["actions"], t, "value")
		row["value"] = metaAdsActionOf(raw["action_values"], t, "value")
		for _, w := range metaAdsWindows {
			row["count_"+w] = metaAdsActionOf(raw["actions"], t, w)
			row["value_"+w] = metaAdsActionOf(raw["action_values"], t, w)
		}
		if err := write(row); err != nil {
			return err
		}
	}
	return nil
}

// metaAdsProductItem is the catalog item id a product_id breakdown names:
// its leading digits, whether Meta writes the id alone or the id and the
// item's name after a comma; nil for anything else.
func metaAdsProductItem(v any) any {
	id, _, _ := strings.Cut(metaAdsText(v), ",")
	if id = strings.TrimSpace(id); !metaAdsCatalogRE.MatchString(id) {
		return nil
	}
	return id
}

func metaAdsMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// metaAdsActionOf is the number an action list (actions, action_values, a
// video watch's) holds for actionType in key (value, or a window); nil
// when it holds none.
func metaAdsActionOf(list any, actionType, key string) any {
	entries, _ := list.([]any)
	for _, e := range entries {
		if m := metaAdsMap(e); metaAdsText(m["action_type"]) == actionType {
			return metaAdsNumber(m[key])
		}
	}
	return nil
}

type metaAdsClient struct {
	k     *metaAdsKind
	token string
	pace  *rate.Limiter
	// tier is the app's Marketing API access tier, as Meta last said it.
	tier string
	// once sends each request once: a probe that must not wait out retries.
	once bool
	// refused are the newer fields Meta refused this read, by table: the
	// rest of the read doesn't ask for them.
	refused []string
}

func (k *metaAdsKind) client(src Source) *metaAdsClient {
	return &metaAdsClient{k: k, token: strings.TrimSpace(src.Secret), pace: rate.NewLimiter(metaAdsPace, 1)}
}

// metaAdsError is an error Meta answered: {"error": {message, code,
// error_subcode}}, or a report's failure (failedJob).
type metaAdsError struct {
	Status        int
	Code, Subcode int
	Message       string
	failedJob     bool
}

func (e *metaAdsError) Error() string {
	return fmt.Sprintf("meta ads: error %d/%d (HTTP %d): %s", e.Code, e.Subcode, e.Status, e.Message)
}

// tooLarge says Meta found a report's days too much to build or answer at
// once: a smaller range may pass.
func (e *metaAdsError) tooLarge() bool {
	switch {
	case e.Code == -3 && e.Subcode == 1504045, e.Code == 100 && e.Subcode == 1487534,
		e.Code == 100 && e.Subcode == 1504018, e.Code == 2 && e.Subcode == 1504038:
		return true
	}
	return false
}

// transient is a failure Meta words as passing: an unknown or temporary
// error, a report that failed to build, an outage.
func (e *metaAdsError) transient() bool {
	return e.Code == 1 || e.Code == 2 || e.Code == -2 || e.Status >= 500 && e.Code == 0
}

// metaAdsRejected is a token error: 190 (expired, revoked, a password
// changed, its system user removed) or 102 (a session).
func (e *metaAdsError) rejected() bool { return e.Code == 190 || e.Code == 102 }

// throttled is a rate limit: the app's (4), the user's (17), the page's
// (32), an action's (613), a BUC's (80000, 80004), an app's of an ad
// account (341).
func (e *metaAdsError) throttled() bool {
	return slices.Contains([]int{4, 17, 32, 341, 613, 80000, 80003, 80004, 80014}, e.Code)
}

// denied is a permission Meta refuses: 10 and 200 to 299, 100/3191001 (an
// insights permission), 100/33 (an object the token can't see) and 270
// (a development app's token for an account its user doesn't admin).
func (e *metaAdsError) denied() bool {
	return e.Code == 10 || e.Code >= 200 && e.Code <= 299 || e.Code == 270 ||
		e.Code == 100 && (e.Subcode == 3191001 || e.Subcode == 33)
}

// ofFields is a refusal the fields asked for may be the reason of: one Meta
// doesn't give (100) or has deprecated (12), or a permission (denied) or a
// capability (3) it needs.
func (e *metaAdsError) ofFields() bool {
	return e.Status < 500 && !e.tooLarge() && (e.denied() || slices.Contains([]int{3, 12, 100}, e.Code))
}

// refusal words an error of reading what: a rejected token pauses the
// connector, a block or a refusal gives Meta's reason.
func (c *metaAdsClient) refusal(err error, what string) error {
	var e *metaAdsError
	switch {
	case !errors.As(err, &e):
		return err
	case e.rejected():
		return rejectedCredential("Meta Ads", err,
			"Meta rejected this access token (expired, revoked, or its system user was removed); generate a new one and enter it again")
	case e.Code == 368:
		return refused(err, "Meta has blocked this app for now: %s", e.Message)
	case e.denied():
		return refused(err, "Meta refused this access token %s: %s", what, e.Message)
	}
	return refused(err, "Meta refused reading %s: %s", what, cmp.Or(e.Message, "no reason given"))
}

const metaAdsInvoiceProbe = 30 * time.Second

// metaAdsTableAlone says an error of one table's own endpoint leaves the
// other tables readable: not a rejected token, a blocked app or a sync that
// is over.
func metaAdsTableAlone(ctx context.Context, err error) bool {
	var e *metaAdsError
	return ctx.Err() == nil && (!errors.As(err, &e) || !e.rejected() && e.Code != 368)
}

// metaAdsTooMuchAtOnce is Meta refusing a synchronous read as too much to
// answer at once: a too-large range, or its unknown error (1), which Meta
// also answers so ("Please reduce the amount of data you're asking for").
func metaAdsTooMuchAtOnce(err error) bool {
	var e *metaAdsError
	return errors.As(err, &e) && (e.tooLarge() || e.Code == 1)
}

// productRefusal words an error of reading an ad account's catalog
// product insights, which the account's other insights read through: a
// rejected token or a blocked app as any read, anything else as Meta's
// reason with the way to read the rest without them.
func (c *metaAdsClient) productRefusal(err error, account string) error {
	var e *metaAdsError
	if !errors.As(err, &e) || e.rejected() || e.Code == 368 {
		return c.refusal(err, "the catalog product insights of ad account act_"+account)
	}
	return refused(err, "Meta refused reading the catalog product insights of ad account act_%s: %s; "+
		"turn off Catalog product insights to read the rest without them", account, cmp.Or(e.Message, "no reason given"))
}

// optionRefusal words an error of reading a report the connector chose:
// catalog product insights as productRefusal words them, a breakdown with
// the way to read the rest without it.
func (c *metaAdsClient) optionRefusal(err error, account string, r metaAdsReport) error {
	if r.products {
		return c.productRefusal(err, account)
	}
	i := slices.IndexFunc(metaAdsBreakdownOptions, func(o struct{ option, label string }) bool { return o.option == r.option })
	label := metaAdsBreakdownOptions[i].label
	what := "the insights by " + strings.ToLower(label) + " of ad account act_" + account
	var e *metaAdsError
	if !errors.As(err, &e) || e.rejected() || e.Code == 368 {
		return c.refusal(err, what)
	}
	return refused(err, "Meta refused reading %s: %s; untick %s under Breakdowns to read the rest without them", what,
		cmp.Or(e.Message, "no reason given"), label)
}

// catalogRefusal words an error of reading a product catalog: one the
// token may not read says how to give it the catalog.
func (c *metaAdsClient) catalogRefusal(err error, catalog string) error {
	var e *metaAdsError
	if errors.As(err, &e) && e.denied() {
		return refused(err, "the system user can't read product catalog %s; assign it the catalog in Business settings › Data sources › "+
			"Catalogs and generate its token with the catalog_management permission, or remove the catalog from this connector", catalog)
	}
	return c.refusal(err, "product catalog "+catalog)
}

// accountRefusal words an error of reading what of an ad account: one it
// may not read says how to assign it.
func (c *metaAdsClient) accountRefusal(err error, account, what string) error {
	var e *metaAdsError
	if errors.As(err, &e) && e.denied() {
		return refused(err, "the system user can't read %sad account act_%s; assign it the account with View performance or Full control "+
			"in Business settings › Accounts › Ad accounts", what, account)
	}
	return c.refusal(err, what+"ad account act_"+account)
}

// get reads one answer of a GET of path into out. One Meta refuses for its
// fields, or still finds too heavy at a listing's shortest page or for one
// object, is asked for again without its table's newer fields, and its answer
// to that is the read's: a table that synced before them syncs without them.
func (c *metaAdsClient) get(ctx context.Context, path string, query url.Values, out any) error {
	fields := query.Get("fields")
	// matched whole: a table's newer fields alone may be some of another's
	i := slices.IndexFunc(metaAdsObjects, func(o metaAdsObject) bool { return o.newer != "" && strings.Contains(fields, o.fields+o.newer) })
	if i < 0 {
		return c.call(ctx, http.MethodGet, path, query, out)
	}
	newer := metaAdsObjects[i].newer
	var refusal *metaAdsError
	if !slices.Contains(c.refused, newer) {
		err := c.call(ctx, http.MethodGet, path, query, out)
		limit, _ := strconv.Atoi(query.Get("limit"))
		if !errors.As(err, &refusal) || !refusal.ofFields() && (limit > metaAdsShortPage || !metaAdsTooMuchAtOnce(err)) {
			return err
		}
	}
	query = maps.Clone(query)
	query.Set("fields", strings.Replace(fields, newer, "", 1))
	err := c.call(ctx, http.MethodGet, path, query, out)
	if err == nil && refusal != nil {
		slog.WarnContext(ctx, "meta ads refused a table's newer fields; it is read without them", "path", path, "err", refusal)
		c.refused = append(c.refused, newer)
	}
	return err
}

// call sends one request (a GET with query, or a POST of it as a form) and
// reads its answer into out, numbers as Meta wrote them.
func (c *metaAdsClient) call(ctx context.Context, method, path string, query url.Values, out any) error {
	body, err := c.do(ctx, method, path, query)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("decode meta ads %s: %w", path, err)
	}
	return nil
}

// list writes each object of every page of a listing.
func (c *metaAdsClient) list(ctx context.Context, path string, query url.Values, each func(map[string]any) error) error {
	for after := ""; ; {
		rows, next, err := c.page(ctx, path, query, after)
		if metaAdsTooMuchAtOnce(err) {
			// A page too heavy for Meta is asked for again, half as long.
			if limit, _ := strconv.Atoi(query.Get("limit")); limit > metaAdsShortPage {
				query = maps.Clone(query)
				query.Set("limit", strconv.Itoa(limit/2))
				continue
			}
		}
		if err != nil {
			return err
		}
		for _, raw := range rows {
			if err := each(raw); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		after = next
	}
}

// page reads one page of a listing from the cursor after ("" for its
// first) and returns its objects and the cursor to the next page
// (paging.cursors.after), "" when Meta names none.
func (c *metaAdsClient) page(ctx context.Context, path string, query url.Values, after string) ([]map[string]any, string, error) {
	query = maps.Clone(query)
	if query == nil {
		query = url.Values{}
	}
	if after != "" {
		query.Set("after", after)
	}
	var page struct {
		Data   []map[string]any `json:"data"`
		Paging struct {
			Cursors struct {
				After string `json:"after"`
			} `json:"cursors"`
			Next string `json:"next"`
		} `json:"paging"`
	}
	if err := c.get(ctx, path, query, &page); err != nil {
		return nil, "", err
	}
	switch {
	case page.Paging.Next == "":
		return page.Data, "", nil
	case page.Paging.Cursors.After == "" || page.Paging.Cursors.After == after:
		return nil, "", fmt.Errorf("meta ads %s: a page names a next page but no new cursor to it", path)
	}
	return page.Data, page.Paging.Cursors.After, nil
}

// do sends one request with the token in its header, never its URL, and
// returns a 2xx answer's body; a Meta error otherwise. A rate limit Meta
// names (in the body: it says no status) is waited out for as long as it
// asks (X-Business-Use-Case-Usage's estimated_time_to_regain_access), else
// metaAdsThrottleWait, and refused with when it lifts once that is longer
// than a retry sleeps (longWait); a passing error and an outage are retried
// (retryBackoff), as is a GET whose connection dropped or, in a sync, that
// timed out, all within maxRetries; a rejected token, a refusal and anything
// else come back at once. A POST so lost isn't sent again: Meta may have
// started its report, whose run only the lost answer named.
func (c *metaAdsClient) do(ctx context.Context, method, path string, query url.Values) ([]byte, error) {
	target := c.k.base + "/" + metaAdsVersion + path
	if method == http.MethodGet && len(query) > 0 {
		target += "?" + query.Encode()
	}
	client := c.k.http
	_, waiting := ctx.Value(interactiveKey{}).(time.Time)
	if waiting {
		short := *client
		short.Timeout = metaAdsInteractiveTimeout
		client = &short
	}
	for attempt := 0; ; attempt++ {
		if err := c.pace.Wait(ctx); err != nil {
			// It refuses at once a wait that would pass ctx's deadline.
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var body io.Reader
		if method != http.MethodGet {
			body = strings.NewReader(query.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, target, body)
		if err != nil {
			return nil, err
		}
		req.Header = http.Header{"Authorization": {"Bearer " + c.token}, "Accept": {"application/json"}}
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		// one slow page or lost connection must not end a read of hours
		again := func(err *error, wait string) bool {
			var timeout net.Error
			slow := errors.As(*err, &timeout) && timeout.Timeout()
			if c.once || method != http.MethodGet || attempt >= maxRetries || ctx.Err() != nil ||
				!(slow && !waiting) && !dropped(*err) {
				return false
			}
			select {
			case <-ctx.Done():
				*err = ctx.Err()
				return false
			case <-time.After(retryBackoff(attempt, wait)):
				return true
			}
		}
		res, err := client.Do(req)
		if err != nil {
			if again(&err, "") {
				continue
			}
			return nil, refused(err, "could not reach Meta; try again")
		}
		regain := c.observe(res.Header)
		limited := func() error {
			return refused(&RateLimitError{Until: time.Now().Add(max(regain, metaAdsThrottleWait))},
				"Meta is rate limiting this app's reads of the ad account; Helix will retry")
		}
		out, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
		res.Body.Close()
		if err != nil {
			// the headers may name a limit the lost body would have
			var wait string
			if regain > 0 {
				wait = strconv.Itoa(int(regain.Seconds()))
				if longWait(ctx, wait) {
					return nil, limited()
				}
			}
			if again(&err, wait) {
				continue
			}
			return nil, refused(err, "could not read Meta's answer; try again")
		}
		if res.StatusCode < 300 {
			return out, nil
		}
		e := metaAdsErrorOf(res.StatusCode, out)
		var wait string
		switch {
		case e.throttled():
			wait = strconv.Itoa(int(max(regain, metaAdsThrottleWait).Seconds()))
			if c.once || attempt >= maxRetries || longWait(ctx, wait) {
				return nil, limited()
			}
		case e.transient() && !c.once && attempt < maxRetries:
		default:
			return nil, e
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryBackoff(attempt, wait)):
		}
	}
}

// metaAdsErrorOf reads Meta's error body; one it can't read keeps the status.
func metaAdsErrorOf(status int, body []byte) *metaAdsError {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
			Subcode int    `json:"error_subcode"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return &metaAdsError{Status: status, Code: e.Error.Code, Subcode: e.Error.Subcode, Message: strings.TrimSpace(e.Error.Message)}
}

// observe reads how much of its limits an answer says the app has used
// (X-Business-Use-Case-Usage per business, x-fb-ads-insights-throttle),
// paces the read by it (metaAdsPaceOf), records the access tier, and
// returns how long Meta says a throttled limit lasts.
func (c *metaAdsClient) observe(h http.Header) time.Duration {
	var used float64
	var regain time.Duration
	var buc map[string][]struct {
		CallCount   float64 `json:"call_count"`
		CPUTime     float64 `json:"total_cputime"`
		TotalTime   float64 `json:"total_time"`
		RegainAfter float64 `json:"estimated_time_to_regain_access"`
		Tier        string  `json:"ads_api_access_tier"`
	}
	if json.Unmarshal([]byte(h.Get("X-Business-Use-Case-Usage")), &buc) == nil {
		for _, uses := range buc {
			for _, u := range uses {
				used = max(used, u.CallCount, u.CPUTime, u.TotalTime)
				regain = max(regain, time.Duration(u.RegainAfter*float64(time.Minute)))
				c.tier = cmp.Or(u.Tier, c.tier)
			}
		}
	}
	var insights struct {
		App     float64 `json:"app_id_util_pct"`
		Account float64 `json:"acc_id_util_pct"`
		Tier    string  `json:"ads_api_access_tier"`
	}
	if json.Unmarshal([]byte(h.Get("X-Fb-Ads-Insights-Throttle")), &insights) == nil {
		used = max(used, insights.App, insights.Account)
		c.tier = cmp.Or(insights.Tier, c.tier)
	}
	c.pace.SetLimit(metaAdsPaceOf(used))
	return regain
}

// metaAdsPaceOf is the pace a read keeps with used percent of a limit
// spent: full pace below 75, half below 90, an eighth past it, leaving the
// rest to the ad account's other apps.
func metaAdsPaceOf(used float64) rate.Limit {
	switch {
	case used >= 90:
		return metaAdsPace / 8
	case used >= 75:
		return metaAdsPace / 2
	}
	return metaAdsPace
}
