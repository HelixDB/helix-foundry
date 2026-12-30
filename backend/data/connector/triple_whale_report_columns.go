package connector

// Columns are those each table's page in Triple Whale's data dictionary
// documents, limited to the questions issues 871 and 873 name.
var tripleWhaleExtras = []tripleWhaleExtra{
	// Pixel Joined returns finer rows when fewer columns are asked for, so
	// only grouping gives its rows and their count the same grain. Same fixed
	// model and window as daily_spend.
	{name: "ad_delivery", from: "pixel_joined_tvf", keys: "channel account_id campaign_id adset_id ad_id",
		filter: " AND model = 'First Click' AND attribution_window = '1_day' AND COALESCE(ad_id, '') <> ''",
		summed: true, text: "campaign_name adset_name ad_name", numbers: "impressions clicks",
	},
	// Triple Whale answers for one asset type at a time.
	{name: "creatives", from: "creatives_table", keys: "asset_type channel ad_id asset_id",
		filter: " AND model = 'Triple Attribution' AND attribution_window = 'lifetime'",
		assets: "image video copy", text: "creative_id ad_title",
		numbers: "spend impressions clicks orders_quantity order_revenue new_customer_orders new_customer_order_revenue",
	},
	{name: "keywords", from: "keywords_table", keys: "channel account_id adset_id keyword_id",
		text:    "campaign_id campaign_name adset_name currency keyword_status keyword_text match_type",
		numbers: "spend impressions clicks conversion_value all_conversions all_conversion_value cpc_bid quality_score",
	},
	{name: "custom_spend", from: "custom_spend_table", keys: "channel category title campaign_id metric rate is_ad_spend is_recurring",
		summed: true, numbers: "amount",
	},
	// Without its visitor counts, which Triple Whale counts again for each
	// browser and city.
	{name: "web_analytics", from: "web_analytics_table", keys: "landing_page device country",
		summed: true, numbers: "sessions session_page_views bounces time_on_site orders_quantity order_revenue",
	},
	{name: "summary_metrics", from: "summary_metrics_tvf", keys: "platform",
		numbers: "spend custom_ad_spend gross_product_sales net_revenue orders new_customer_orders new_customer_revenue " +
			"total_refunded_price cost_of_goods shipping_costs payment_gateway_costs",
	},
	// Without customers: a day's count changes with the days asked for.
	{name: "product_analytics", from: "product_analytics_tvf", keys: "entity id",
		text: "name",
		numbers: "revenue total_order_value orders total_items_sold new_customer_orders new_customer_revenue " +
			"spend impressions clicks",
	},
}
