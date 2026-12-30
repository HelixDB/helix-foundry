package connector

// Columns are those each table's page in Triple Whale's data dictionary documents.
var tripleWhaleExtras = []tripleWhaleExtra{
	// Pixel Joined already has one row per ad and day. Keep its delivery
	// counters intact, and use the same fixed model and window as daily_spend.
	{name: "ad_delivery", from: "pixel_joined_tvf", keys: "channel account_id campaign_id adset_id ad_id",
		filter: " AND model = 'First Click' AND attribution_window = '1_day' AND COALESCE(ad_id, '') <> ''",
		text:   "campaign_name adset_name ad_name", numbers: "impressions clicks",
	},
	{name: "creatives", from: "creatives_table", keys: "channel ad_id asset_id",
		filter: " AND model = 'Triple Attribution' AND attribution_window = 'lifetime'",
		text: "creative_id ad_copy ad_image_url ad_title ad_type " +
			"asset_type creative_cta_type creative_distribution_format creative_format video_duration",
		numbers: "channel_reported_conversions spend channel_reported_conversion_value clicks cogs " +
			"impressions new_customer_cogs new_customer_order_revenue new_customer_orders number_of_ads " +
			"one_day_click_comments one_day_click_likes one_day_click_reactions one_day_click_shares one_day_view_conversion_value " +
			"one_day_view_purchases onsite_purchases order_revenue orders_quantity outbound_clicks " +
			"seven_day_click_comments seven_day_click_likes seven_day_click_reactions seven_day_click_shares total_video_view " +
			"video_p100_watched video_p25_watched video_p50_watched video_p75_watched video_p95_watched",
	},
	{name: "keywords", from: "keywords_table", keys: "channel account_id adset_id keyword_id",
		text: "account_name adset_name campaign_id campaign_name currency " +
			"keyword_status keyword_text match_type system_serving_status",
		numbers: "all_conversion_value all_conversions clicks conversion_value cpc_bid " +
			"effective_cpc_bid impressions quality_score search_absolute_top_impressions search_budget_lost_absolute_top_impressions " +
			"search_budget_lost_top_impressions search_impressions search_rank_lost_impressions search_rank_lost_top_impressions search_top_impressions " +
			"spend",
	},
	{name: "search_terms", from: "search_terms_table", keys: "channel account_id keyword_id query",
		numbers: "all_conversion_value all_conversions clicks conversion_value impressions " +
			"position purchases spend",
	},
	{name: "custom_spend", from: "custom_spend_table", keys: "channel category title campaign_id metric rate is_ad_spend is_recurring",
		summed:  true,
		numbers: "amount",
	},
	{name: "web_analytics", from: "web_analytics_table", keys: "landing_page device country",
		summed: true,
		numbers: "add_to_carts arr bounces mrr new_subscriptions " +
			"new_visitors order_revenue orders_quantity session_page_views sessions " +
			"time_on_site visit_sessions",
	},
	{name: "summary_metrics", from: "summary_metrics_tvf", keys: "platform",
		text: "currency marketplace_fulfillment_channel marketplace_fulfillment_status report_type survey_type",
		numbers: "spend active_subscribers active_subscriptions add_to_carts additional_revenue " +
			"affiliate_commissions all_conversion_value all_conversions amazon_fba_gross_product_sales amazon_fba_items " +
			"amazon_fba_marketplace_fees amazon_fba_order_revenue amazon_fba_orders amazon_fba_taxes amazon_fbm_gross_product_sales " +
			"amazon_fbm_items amazon_fbm_marketplace_fees amazon_fbm_order_revenue amazon_fbm_orders amazon_fbm_taxes " +
			"average_pages_per_sessions bounces campaign_conversion_value clicks conversion_value " +
			"conversions cost_of_goods crm_report_days currency_rate custom_ad_spend " +
			"custom_combined_gross_sales custom_combined_net_revenue custom_combined_orders_quantity custom_excl_ad_spend custom_expenses " +
			"custom_gross_profit custom_gross_sales custom_net_revenue custom_orders_quantity custom_total_items_quantity " +
			"customer_returns delivered discount_amount_for_product discount_amount_for_shipping engagements " +
			"estimated_shipping_costs fees flow_conversion_value follows fulfilled_on_time " +
			"gross_product_sales handling_fees impressions live_count live_gmv " +
			"live_orders live_units_sold live_views marketplace_fees marketplace_shipping_costs " +
			"net_revenue new_customer_orders new_customer_revenue new_customers_percent new_visitors " +
			"non_bounced_sessions non_tracked_spend onsite_conversion_value onsite_purchases ordered_revenue " +
			"ordered_units orders orders_custom_expenses orders_fulfilled orders_shipped " +
			"orders_unshipped orders_with_amount outbound_clicks payment_gateway_costs pixel_purchases " +
			"pps_responses product_quantity_sold_in_order reactivated_subscribers received recommended_reviews " +
			"returning_customer_revenue returning_customers_percent reviews sent session_page_views " +
			"sessions sessions_legacy seven_day_click_purchases shipped_revenue shipped_units " +
			"shipping_costs shipping_orders shipping_platform_costs shipping_price subscribed_to_list " +
			"sum_first_response_time sum_rating sum_resolution_time taxes thruplays " +
			"tickets_created tickets_replied time_on_site total_cancelled_subscriptions total_churned_subscribers " +
			"total_new_subscriptions total_refunded_cogs total_refunded_price total_refunded_shipping total_refunded_tax " +
			"total_revenue total_revenue_first_order total_revenue_recurring total_video_view unique_customers " +
			"unsubscribed visit_sessions visits",
		bools: "is_new_customer",
	},
	{name: "product_analytics", from: "product_analytics_tvf", keys: "entity id",
		text: "product_id product_name collection_id collection_name inventory_quantity " +
			"name product_image_url sku variant_id variant_name " +
			"vendor",
		numbers: "added_to_cart_events added_to_cart_items clicks customers fulfillment_costs " +
			"impressions new_customer_fulfillment_costs new_customer_orders new_customer_revenue new_customer_total_items_sold " +
			"new_customer_total_order_value number_of_ads orders repeat_customer returns " +
			"revenue spend total_items_sold total_order_value visits",
		arrays: "product_tags",
	},
	{name: "pixel_keywords", from: "pixel_keywords_joined_tvf", keys: "channel account_id campaign_id adset_id keyword_id country ms_country",
		filter: " AND model = 'Triple Attribution' AND attribution_window = 'lifetime'",
		text: "adset_bid_amount adset_bid_strategy adset_name adset_status campaign_bid_strategy " +
			"campaign_name campaign_status campaign_type keyword_match_type keyword_status " +
			"keyword_system_serving_status keyword_text",
		numbers: "add_to_carts adset_daily_budget adset_lifetime_budget bounces campaign_daily_budget " +
			"campaign_lifetime_budget channel_reported_conversion_value checkouts clicks cogs " +
			"contacts email_signups gross_product_sales impressions keyword_cpc_bid " +
			"keyword_effective_cpc_bid keyword_quality_score new_customer_cogs new_customer_order_revenue new_customer_orders " +
			"new_visitors order_revenue orders_quantity payments product_quantity_sold_in_order " +
			"refund_money session_page_views sessions shipping spend " +
			"time_on_site visit_sessions website_purchases",
	},
}
