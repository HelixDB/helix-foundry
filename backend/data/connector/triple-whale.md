# Triple Whale reports

The connector reads one shop through Triple Whale's read-only [SQL API](https://triplewhale.readme.io/reference/data-out-execute-custom-sql-query) with four settings beside its API key: the shop ID (the `shop-id` in Triple Whale's address, such as `example.myshopify.com`), the currency amounts are reported in, the shop's IANA time zone, and the first shop day to keep (`history_start`, a year before setup when empty). Any active key works, whatever its scopes; keys expire after 90 days unless made otherwise. Reads end with yesterday, in the shop's time zone.

**Not tested against a real shop.** Everything here follows Triple Whale's documentation. Before relying on the data, compare counts and amounts with Triple Whale's own pages in a shop you may read.

## Tables

Independent options, off by default, add full-history reports after the base reports. Each uses one count and one initial page per nonempty month, with extra requests for day splits, paging and retries; `creatives` uses three of each, and `order_costs` one more a sync to ask whether the account has `refund_money`. The tables of `reports` share half the time the sync has left when it reaches them. Failure of an optional report keeps that table's last snapshot.

- `order_costs`: one row per `shop_id` and `order_id`; Triple Attribution's order discounts, fees, payment gateway costs, additional revenue, currency rate, `custom_*` values and refunds, with per-product discount and unit cost arrays, without touch dimensions. `cost_of_goods` is left out: Triple Whale can return several for the same order. The report still rejects repeated order keys. If Triple Whale refuses the query (HTTP 400) or answers an order twice, the rest of the sync reads the table with only its discounts, fees and product discounts. The other columns are then empty and `products_single_product_cost` is `[]`: unknown, not zero. Any other failure keeps the table's last snapshot.
- `ad_bids`: one row per shop, account, channel, day, ad set and ad with a bid. `ad_bid_amount` and `adset_bid_amount` are each the day's highest, so where a bid changed within the day they need not have applied together. Bids are in the smallest unit of the ad account's currency, such as cents, and Triple Whale does not convert them to `currency` as it does spend.

- `daily_spend`: what each ad account of a channel spent on a shop day (`amount`), from [Pixel Joined](https://triplewhale.readme.io/docs/pixel-joined-table). Keyed by `shop_id`, `account_id`, `channel` and `day`. An account or channel Triple Whale leaves out is `(none)`; a row of no account and no spend, such as Direct's, isn't kept.
- `order_attribution`: one row per touch an order is attributed to, by shop, day, order and model, from [Pixel Orders](https://triplewhale.readme.io/docs/pixel-orders-table) with the lifetime window. Keyed by `shop_id`, `day`, `order_id`, `model` and `touch_key`. No buyer field is read.

With `reports` set, these tables are read too, one row per shop and:

- `ad_delivery`: day, channel, account_id, campaign_id, adset_id, ad_id; impressions and clicks. Rows without an ad ID aren't kept, so totals can be below Triple Whale's.
- `creatives`: day, asset_type, channel, ad_id, asset_id; spend, delivery and attributed orders.
- `keywords`: day, channel, account_id, adset_id, keyword_id; spend, delivery and conversions.
- `custom_spend`: day, channel, category, title, campaign_id, metric, rate, is_ad_spend, is_recurring; amount.
- `web_analytics`: day, landing_page, device, country; sessions, page views, bounces and orders.
- `summary_metrics`: day, platform; spend, sales, refunds and costs.
- `product_analytics`: day, entity, id; revenue, orders, items sold and ad delivery.

`ad_delivery`, `custom_spend` and `web_analytics` are grouped to that grain: their numbers add up, and a name that changed within the day is the highest in alphabetical order. The others are read as they are: rows that repeat a key fail that table alone, and the other tables go on. `ad_delivery` is First Click with the one-day window, `creatives` Triple Attribution with the lifetime window. Triple Whale answers for one asset type at a time, so `creatives` takes three times the requests, one set each for images, videos and copy. `web_analytics` leaves out visitors: Triple Whale counts them again for each browser and city, so they don't add up. `product_analytics` leaves out customers: a day's count changes with the days asked for. A report's own `currency` is `source_currency`.

A connection test doesn't read these tables. One this account can't read fails alone at the sync.

`currency` is the currency of every amount but the bids in `ad_bids`, which are in the ad account's; `order_currency` only names the one the order was paid in.

## What the revenue columns mean

The models are four views of the same orders: filter to one `model`, and never add two together.

| Model | Rows an order has | `attributed_revenue`, `attributed_orders` | `full_order_revenue` |
| --- | --- | --- | --- |
| First Click, Last Click | one | the whole order; add up | empty |
| Linear All | one per touch | the touch's share, as Triple Whale scales it; add up to the order | empty |
| Triple Attribution | one per touch | empty | the whole order, repeated on every row; never add it up over an order's rows |

Grouping Triple Attribution's `full_order_revenue` by channel gives each channel the full value of the orders it touched, so the channels add up to more than the shop's revenue. Order revenue is before refunds. No amount is multiplied by a weight: Triple Whale has already applied each model.

## Touch keys

Triple Whale gives a touch no ID. `touch_key` is the day, order, channel, campaign, ad set and ad (by name where there is no ID), click time, new-customer flag and order currency, then a number that tells touches alike in all of these apart, so none replaces another. The same rows get the same keys at every read; the key isn't an ID of Triple Whale's.

## How it reads

Each report is read a calendar month at a time: one query counts its rows per day, another reads them. A window of more than 10,000 rows is split down to single days, and a larger day is read in pages, in a fixed order, each starting on the last row of the one before. Rows that don't match their counts, because something changed in between or the reply was cut short, are read again up to four times; then the read fails and the next sync tries again. A query that takes over two minutes is sent once more before the read fails, without reading earlier windows again; a connection test gives each query 30 seconds and one try. A read that fails stores nothing. Two years are 240 requests before splits and pages, at most eight a second.

A sync runs at most once an hour. A plan that doesn't follow changes has both tables read in full every time. On one that does, a table is followed once the connector has read all of it and seen that it fits (below): each sync then replaces at least the last 90 days, and the daily full read catches what changed further back. So the sync after a full one reads everything twice, once to measure it and once to store it. It is measured again after 30 days, or when a longer outage ends. Other settings read everything again.

## Large shops

A table holds at most 2,000,000 rows and 2 GiB on Helix Cloud. `order_attribution` has at least four rows an order, more with several touches, so a year of about 1,300 orders a day can pass it. A test says about how many rows each table would have, unless Triple Whale is too slow to count them.

On a plan that follows changes, a table over a limit at the first sync stops the connector: nothing is stored, and syncs pause until a later first day is chosen or the table is left out. Otherwise such a table fails alone and keeps what it held, while the other goes on. Foundry stores where a sync got to even then, so changes merged into the old rows could leave days missing between them. The connector therefore doesn't follow a table that doesn't fit, with a hundredth to spare: it is measured again once a day and read in full at every sync, up to the limit, until it does. A followed table is replaced from 90 days before the day it was measured, not from the last sync, so days a failed sync left out come back with the next that works.

The optional `campaign_daily` report reads spend, impressions, clicks and source rows by shop day, channel, account and campaign at the base Ads grain. Meta account IDs omit `act_`. Do not add its spend to `daily_spend`. The independent `campaign_days` control includes explicit zero days. Counts must match exactly; spend may differ by the greater of 0.000000001 and a billionth of the control, the rounding of summed floats. These checks do not detect accounts missing from both Ads queries. Two requests per day, also when only one of the two tables is selected; a day reaching the row cap fails closed. These queries were live-verified with campaigns on. The tables are off unless `campaigns` is set. They are read in full at every sync; a refused, slow or disagreeing report leaves `campaign_daily` as it was and marks every day `rejected` in `campaign_days` (with `campaign_daily` left out, `campaign_days` keeps its last rows and reports the reason); spend and attribution go on. That holds for a rate limit and an outage too: only a rejected key fails the whole sync. A day whose campaigns disagree with its total is read again, up to four times.
