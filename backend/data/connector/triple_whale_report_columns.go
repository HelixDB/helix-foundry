package connector

// tripleWhaleExtras are the tables of the reports setting. Each asks for the
// columns its question (issues 871 and 873) needs, all of them in its page of
// Triple Whale's data dictionary, and only for numbers that add up.
var tripleWhaleExtras = []tripleWhaleExtra{
	// The same fixed model and window as daily_spend.
	{name: "ad_delivery", from: "pixel_joined_tvf", keys: "channel account_id campaign_id adset_id ad_id",
		filter: " AND model = 'First Click' AND attribution_window = '1_day' AND COALESCE(ad_id, '') <> ''",
		text:   "campaign_name adset_name ad_name", numbers: "impressions clicks",
	},
	// Triple Whale answers for one asset type at a time.
	{name: "creatives", from: "creatives_table", keys: "asset_type channel ad_id asset_id",
		filter: " AND model = 'Triple Attribution' AND attribution_window = 'lifetime'",
		assets: "image video copy", text: "ad_title", numbers: "spend orders_quantity",
	},
	{name: "keywords", from: "keywords_table", keys: "channel account_id adset_id keyword_id",
		text: "keyword_text", numbers: "spend all_conversions conversion_value",
	},
	{name: "custom_spend", from: "custom_spend_table", keys: "channel category title is_ad_spend", numbers: "amount"},
	// Net sales, which Triple Whale documents as a formula: gross sales less
	// product discounts and refunded sales. Its net_revenue is another figure.
	{name: "summary_metrics", from: "summary_metrics_tvf", keys: "platform",
		numbers: "spend gross_product_sales discount_amount_for_product total_refunded_price",
	},
	{name: "product_analytics", from: "product_analytics_tvf", keys: "entity id", text: "name", numbers: "revenue"},
}
