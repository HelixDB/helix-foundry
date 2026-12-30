package connector

// googleAdsOn are the resources Google's v26 field reference lists a metric
// selectable with, together with segments.date.
type googleAdsOn int

const (
	googleAdsOnCampaign googleAdsOn = 1 << iota
	googleAdsOnAdGroup
	googleAdsOnAd
	googleAdsOnKeyword
)

// Limit each daily SELECT to combinations accepted by the v26 API. A metric
// Google serves for a limited range of days, as
// average_impression_frequency_per_user (92), is left out: a full read asks
// for every day it serves.
var googleAdsExtraMetrics = []struct {
	name string
	kind googleAdsValue
	on   googleAdsOn
}{
	{"absolute_top_impression_percentage", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"active_view_audibility_invalid_givt_measurable_impressions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audibility_invalid_measurable_impressions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audibility_measurable_impressions", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audibility_measurable_impressions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_impressions", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_impressions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_quartile_p100_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_quartile_p25_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_quartile_p50_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_quartile_p75_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_thirty_seconds_impressions", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_thirty_seconds_impressions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_two_seconds_impressions", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_audible_two_seconds_impressions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"active_view_cpm", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"active_view_ctr", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"active_view_impressions", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"active_view_measurability", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"active_view_measurable_cost_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"active_view_measurable_impressions", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"active_view_viewability", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_average_cart_size", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_average_order_value_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_conversions_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_conversions_from_click_to_call", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_directions", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_interactions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_conversions_from_interactions_value_per_interaction", googleAdsNumber, googleAdsOnKeyword},
	{"all_conversions_from_location_asset_click_to_call", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_location_asset_directions", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_location_asset_menu", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_location_asset_order", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_location_asset_other_engagement", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_location_asset_store_visits", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_location_asset_website", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_menu", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_order", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_other_engagement", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_store_visit", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_from_store_website", googleAdsNumber, googleAdsOnCampaign},
	{"all_conversions_value_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_cost_of_goods_sold_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_cross_sell_cost_of_goods_sold_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_cross_sell_gross_profit_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_cross_sell_revenue_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_cross_sell_units_sold", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_gross_profit_margin", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_gross_profit_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_lead_cost_of_goods_sold_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_lead_gross_profit_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_lead_revenue_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_lead_units_sold", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_new_customer_lifetime_value", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"all_orders", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_revenue_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"all_units_sold", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"average_cart_size", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"average_cpe", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"average_order_value_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"average_page_views", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"average_target_cpa_micros", googleAdsInteger, googleAdsOnCampaign},
	{"average_target_roas", googleAdsNumber, googleAdsOnCampaign},
	{"average_time_on_site", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"average_video_watch_time_duration_millis", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},

	{"bounce_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"clicks_unique_query_clusters", googleAdsInteger, googleAdsOnCampaign},
	{"conversions_from_interactions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},

	{"conversions_unique_query_clusters", googleAdsInteger, googleAdsOnCampaign},
	{"conversions_value_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"cost_converted_currency_per_platform_comparable_conversion", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"cost_of_goods_sold_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"cost_per_current_model_attributed_conversion", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"cost_per_platform_comparable_conversion", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"cross_device_conversions", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"cross_device_conversions_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup},
	{"cross_device_conversions_value_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup},
	{"cross_device_conversions_value_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"cross_sell_cost_of_goods_sold_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"cross_sell_gross_profit_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"cross_sell_revenue_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"cross_sell_units_sold", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"current_model_attributed_conversions", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"current_model_attributed_conversions_from_interactions_rate", googleAdsNumber, googleAdsOnCampaign},
	{"current_model_attributed_conversions_from_interactions_value_per_interaction", googleAdsNumber, googleAdsOnCampaign},
	{"current_model_attributed_conversions_value", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"current_model_attributed_conversions_value_per_cost", googleAdsNumber, googleAdsOnCampaign},
	{"eligible_impressions_from_location_asset_store_reach", googleAdsInteger, googleAdsOnCampaign},
	{"engagement_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"engagements", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"general_invalid_click_rate", googleAdsNumber, googleAdsOnCampaign},
	{"general_invalid_clicks", googleAdsInteger, googleAdsOnCampaign},
	{"gross_profit_margin", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"gross_profit_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"historical_quality_score", googleAdsInteger, googleAdsOnKeyword},
	{"impressions_unique_query_clusters", googleAdsInteger, googleAdsOnCampaign},
	{"invalid_click_rate", googleAdsNumber, googleAdsOnCampaign},
	{"invalid_clicks", googleAdsInteger, googleAdsOnCampaign},
	{"lead_cost_of_goods_sold_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"lead_gross_profit_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"lead_revenue_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"lead_units_sold", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},

	{"new_customer_lifetime_value", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"orders", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"original_conversion_value", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"percent_new_visitors", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"phone_calls", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnKeyword},
	{"phone_impressions", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup},
	{"phone_through_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup},
	{"platform_comparable_conversions", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"platform_comparable_conversions_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"platform_comparable_conversions_from_interactions_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"platform_comparable_conversions_from_interactions_value_per_interaction", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"platform_comparable_conversions_value", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"platform_comparable_conversions_value_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"platform_comparable_conversions_value_per_cost", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"publisher_organic_clicks", googleAdsInteger, googleAdsOnCampaign},
	{"publisher_purchased_clicks", googleAdsInteger, googleAdsOnCampaign},
	{"publisher_unknown_clicks", googleAdsInteger, googleAdsOnCampaign},
	{"relative_ctr", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup},
	{"revenue_micros", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"search_budget_lost_absolute_top_impression_share", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnKeyword},
	{"search_budget_lost_top_impression_share", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnKeyword},
	{"search_click_share", googleAdsNumber, googleAdsOnCampaign | googleAdsOnKeyword},
	{"search_exact_match_impression_share", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnKeyword},
	{"search_rank_lost_absolute_top_impression_share", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnKeyword},
	{"search_rank_lost_top_impression_share", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnKeyword},

	{"top_impression_percentage", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"trueview_average_cpv", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"units_sold", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},

	{"value_per_all_conversions_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"value_per_conversions_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"value_per_current_model_attributed_conversion", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"value_per_platform_comparable_conversion", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"value_per_platform_comparable_conversions_by_conversion_date", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"video_quartile_p100_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"video_quartile_p25_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"video_quartile_p50_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"video_quartile_p75_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"video_trueview_view_rate", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"video_trueview_view_rate_in_feed", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"video_trueview_view_rate_in_stream", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"video_trueview_view_rate_shorts", googleAdsNumber, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"video_trueview_views", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd | googleAdsOnKeyword},
	{"video_watch_time_duration_millis", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"view_through_conversions_from_location_asset_click_to_call", googleAdsNumber, googleAdsOnCampaign},
	{"view_through_conversions_from_location_asset_directions", googleAdsNumber, googleAdsOnCampaign},
	{"view_through_conversions_from_location_asset_menu", googleAdsNumber, googleAdsOnCampaign},
	{"view_through_conversions_from_location_asset_order", googleAdsNumber, googleAdsOnCampaign},
	{"view_through_conversions_from_location_asset_other_engagement", googleAdsNumber, googleAdsOnCampaign},
	{"view_through_conversions_from_location_asset_store_visits", googleAdsNumber, googleAdsOnCampaign},
	{"view_through_conversions_from_location_asset_website", googleAdsNumber, googleAdsOnCampaign},
	{"youtube_comments", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"youtube_likes", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
	{"youtube_shares", googleAdsInteger, googleAdsOnCampaign | googleAdsOnAdGroup | googleAdsOnAd},
}

func googleAdsExtraMetricsOn(resource googleAdsOn) []googleAdsColumn {
	var columns []googleAdsColumn
	for _, m := range googleAdsExtraMetrics {
		if m.on&resource != 0 {
			columns = append(columns, googleAdsColumn{m.name, "metrics." + m.name, m.kind})
		}
	}
	return columns
}
