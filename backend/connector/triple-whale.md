# Triple Whale reports

Use a key allowed to read the shop's [Data Out SQL API](https://triplewhale.readme.io/reference/data-out-execute-custom-sql-query), the shop ID, an explicit reporting currency and the shop's IANA time zone. Match that time zone to the shop in Triple Whale. Foundry sends the currency with every query; it does not convert values itself or label converted revenue with the original order currency.

- `daily_spend`: one row per shop, account, channel and shop day, on the Pixel Joined report (First Click, 1-day attribution, purchase-date basis). The amount is vendor-reported spend.
- `order_attribution`: one row per shop, order and model from Pixel Orders (First Click and Last Click, lifetime attribution). The model is part of the key; never sum the two models together. The amount is vendor-reported order revenue attributed to the row's channel. No buyer fields are read.

Only the previous 14 **completed shop days** are supported. Each sync rereads that whole window, with no change cursor. Corrections and removals within it replace old rows; older days age out of the snapshot. A later sync can recover a table blocked by a Foundry limit without waiting for reconcile, provided the affected days still fall in the rolling window. Longer outages, older history, other models, campaign detail and traffic are outside this slice.

Each selected report reads one day at a time with a separate row-count control (including explicit zero) and rejects malformed rows and duplicate keys. Missing controls, mismatches, HTTP errors or truncated/oversize responses fail before snapshot publication. The accepted response is a bare JSON array; the documented success envelope is not accepted. The connector does not silently omit invalid rows or treat them as attributed orders. Compare the results independently before relying on them for reporting. Source limits are 10,000 rows and less than 1 MiB per reply, and 16 MiB per pass. A Foundry snapshot limit is a separate per-table failure: the failed table keeps its old snapshot, and the other table may advance.

A complete read takes 84 report requests per shop before retries (six per day), paced at eight starts per second per pass; a table-limit retry may reread the remaining table. Testing a connection reads one completed day. No caller-supplied SQL or write endpoint is supported.

Not live-tested.
