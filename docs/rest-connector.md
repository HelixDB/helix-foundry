# REST API connector

Use **Connectors → REST API** when there is no dedicated connector for a JSON
API. On the Foundry API, send `config.rest.definitionJson` (the JSON below
as a string) and `config.rest.credential` separately. Set `auth` to `bearer`
for a token, `basic` for `username:password`, `oauth2` (see
[OAuth 2](#oauth-2)) or `hmac_sha256` (see
[Signed requests](#signed-requests)). Use a credential that can only
read; it is encrypted and not returned. Do not put credentials in the
definition, query, or body. Changing the origin, authentication mode or OAuth
token path or grant requires entering the credential again. The connector uses public HTTPS only, blocks
private destinations even in local mode, and never follows redirects.

## Tickets and messages

```json
{
  "url": "https://helpdesk.example",
  "auth": "bearer",
  "request_limit": 10000,
  "root": {
    "name": "tickets",
    "path": "/api/v1/tickets",
    "rows": "data",
    "key": ["id"],
    "query": { "limit": "100" },
    "pagination": {
      "cursor_params": {
        "cursor": "pagination.next_cursor.cursor",
        "cursor_id": "pagination.next_cursor.cursor_id"
      },
      "has_more": "pagination.has_more",
      "allow_boundary_overlap": true
    }
  },
  "child": {
    "name": "messages",
    "path": "/api/v1/tickets/{id}/messages",
    "rows": "data",
    "key": ["id"],
    "skip_missing": true
  }
}
```

- A connection has one root table and, optionally, one child table. Their
  names hold letters, digits and underscores (at most 255) and must differ by
  more than upper and lower case. Paths use
  literal segments; the child path has a whole-segment placeholder for each
  root key column, used exactly once. The child key is prefixed by the
  generated `parent_<key>` columns, which also link to the root. Child
  responses must not use those reserved names. A complete read removes
  missing children; IDs may repeat under different parents.
- Renaming a table, by upper and lower case alone too, makes it a new one:
  the next sync adds the new name and drops the old, so revise an ontology
  version that maps the old name before its next load. A connection with a
  `window` takes no rename (below).
- `rows` selects the result array, or is empty for a top-level array. Rows
  are objects, which may leave fields out (an ontology can map a field only a
  few rows hold, and what is inside it when it is an object), unless
  `columns` names the values of a positional array in order
  or `project` maps output columns to paths inside each row. Paths are
  dot-separated object fields or zero-based array indices, at most 16 steps
  in each, here and below. A missing projected value fails the read; an
  explicit JSON `null` is preserved.
  A table names at most 200 columns. Without `columns` or `project` its
  columns are the fields its rows held, at most 1,000 different ones, each
  name at most 255 bytes.
  Each key value is a non-empty string or integer. A grouped report may name
  an empty bucket with `""`: list that key column in the table's `empty_keys`,
  as `"key": ["date", "page"], "empty_keys": ["page"]`, to keep it as its own
  row. It needs a composite key (a child's includes its parent's), and `null`
  or a missing value still fails the read. A parent key that fills a child's
  path cannot be empty.
- Values are stored as the source writes them, but for what a load can't
  read: half an emoji (a lone surrogate) or bytes that aren't UTF-8 become
  `�`, in field names too, and a number beyond a 64-bit float's range becomes
  text. Integers keep every digit. A value nested more than 64 levels deep,
  the row itself being the first, fails the read: use `project` to leave it
  out.
- Set fixed string query values with `query`. For one-token cursors use
  `cursor_path` and `cursor_param`; the final page must give explicit JSON
  `null`. For one or more cursor fields, `pagination.cursor_params` maps
  up to 8 query names to response paths. All values are required when the
  `pagination.has_more` path returns `true`; `false` ends the read.
  Repeated cursors and duplicate keys fail. For APIs with inclusive
  cursors, `allow_boundary_overlap` skips identical leading rows that match
  the end of the last page with rows in the same order. Changed rows
  and repeats after the first new row fail.
- For numbered pages set `pagination.page_param`, `page_path`, and
  `total_pages`. Foundry requests pages starting at 1. The response must
  echo the page number and report a stable total page count. Without
  pagination settings the endpoint must return the whole result at once.
- For offset pages set `pagination.offset_param` and `total_rows`; the
  offset is the number of rows read so far. Set the page size in `query`.
  A `REPORT_POST` API that takes the offset in its JSON body uses
  `pagination.offset_body_path` instead, the dotted path of the field, such as
  `pagination.offset`, with the page size in `body`. Objects missing on the
  way are added; the field must not be set in `body`, and the path must run
  through objects only. The first page's body has no offset.
- For linked pages set `pagination.next_link` to the response path of the next
  page's URL, or of a list of `{"rel", "href"}` links, of which the one whose
  `rel` is `next`, or a list holding `next`, in upper or lower case, is
  followed. A `rel` that is neither text nor a list of texts fails the read.
  A missing, empty or `null` link ends the read (a `next` entry in a list must
  have a non-empty `href`), so a mistyped `next_link`
  path ends it after the first page and counts as success unless `total_rows`
  is set. Testing the connection warns when a table's first page has no field
  there and `total_rows` isn't set: ignore it if that page is the only one.
  The link must stay on the same origin and path; only its query is
  followed. A link that gives a parameter of the definition's `query`
  another value fails the read.
- `total_rows` optionally reads a response path containing the exact
  integer count for the whole result, not the current page; Foundry checks
  it against the unique rows read. A single page with fewer rows than its
  total fails too: its pagination is missing or wrong. Partial HTTP responses, invalid rows,
  inconsistent metadata and exhausted budgets fail the read.
- A root that comes back with no rows is refused, and the last read kept,
  since some APIs answer a credential that lost its scope this way. It is
  taken when `total_rows` reads 0, or when the definition sets `allow_empty`
  to `true` (beside `url`), which says no rows is a real answer. Children may
  always be empty.
- Enable `skip_missing` only if a child endpoint's first-page HTTP 404
  means the collection is gone. Foundry keeps the parent and treats the
  child membership as empty, replacing any previous children for that
  parent. A root or later-page 404 still fails. A wrong child path that
  returns 404 is indistinguishable from a missing collection.

The ticket and message shapes above follow the
[Resolvia API (2025-05-01)](https://resolvia.ai/api/v1/openapi.json).
Configure numbered returns in a separate connection:

```json
{
  "url": "https://helpdesk.example",
  "auth": "bearer",
  "request_limit": 10000,
  "root": {
    "name": "returns",
    "path": "/api/v1/returns",
    "rows": "data",
    "key": ["id"],
    "query": { "limit": "100" },
    "pagination": {
      "page_param": "page",
      "page_path": "pagination.page",
      "total_pages": "pagination.total_pages"
    },
    "total_rows": "pagination.total"
  },
  "child": {
    "name": "return_items",
    "path": "/api/v1/returns/{id}/items",
    "rows": "data",
    "key": ["id"],
    "skip_missing": true
  }
}
```

## Read-only report

```json
{
  "url": "https://analytics.example",
  "auth": "bearer",
  "root": {
    "name": "daily_visits",
    "path": "/api/v2/query",
    "method": "REPORT_POST",
    "rows": "results",
    "project": {
      "date": "dimensions.0",
      "visits": "metrics.0"
    },
    "key": ["date"],
    "total_rows": "meta.total_rows",
    "body": {
      "site_id": "site.example",
      "dimensions": ["time:day"],
      "metrics": ["visits"],
      "date_range": ["{from}", "{through}"],
      "include": { "total_rows": true },
      "pagination": { "limit": 10000 }
    },
    "pagination": { "offset_body_path": "pagination.offset" }
  },
  "window": {
    "days": 7,
    "column": "date",
    "timezone": "Europe/Berlin",
    "completed_days": true
  }
}
```

GET is the default. Use `REPORT_POST` only for documented query-only root
endpoints, with a read-only credential: Foundry cannot infer the semantics
of an arbitrary server's POST. It sends a fixed JSON object, not scripts
or executable expressions. No other methods are supported.

This report follows [Plausible Stats API v2](https://plausible.io/docs/stats-api).
Set `timezone` to the site's reporting timezone. Use one connection per
site and report. For a breakdown, add its dimension to the request and its
output column to the projection and key. Plausible may omit buckets with no
data. A report over the provider's 10,000 rows is read in further pages, with
the number of rows read so far at `pagination.offset` of the body. The read
fails if the total changes between pages or a page repeats rows. Rows that
tie in the report's order can change places between pages, so a breakdown
read in pages needs an `order_by` over every dimension, such as
`[["time:day", "asc"], ["visit:source", "asc"]]`.

A window rereads the last 1–366 calendar days, even on a manual full sync.
It defaults to UTC including today. Set `completed_days` to omit the current
day. The lower bound is `{from}`; set the upper bound as exclusive `{to}`
or inclusive `{through}`; only a list that takes no upper bound leaves it out
([below](#lists-that-take-only-a-start-date)). Bounds must occupy whole query values or JSON
strings. The configured output date must be in the requested window. With
an explicit IANA `timezone`, use date-only output (YYYY-MM-DD); the default
UTC mode also accepts RFC 3339 timestamps.

For an API that takes date-times only, set `format` to `"rfc3339"`: `{from}`
and `{to}` become midnight in the window's timezone
(`2026-01-01T00:00:00+01:00`), and `{through}` the second before `{to}`. The
output date may then also be an RFC 3339 timestamp in any timezone setting,
with or without the colon in its offset. Across a change to winter time a part
is an hour longer than `days` days, so keep `days` below a provider's limit.

Foundry keeps older rows outside
the window. A window with a child requires a single-column parent key.

For a history, set `history_start` (`"2023-01-01"`) in the window. Every sync
then reads from that date on in requests of at most `days` days, and replaces
the tables only once it has read them all; rows the source no longer returns
are gone. The window column must be part of `root.key`. Lower `days` if one
request's answer is over the provider's row limit. A single empty part is
taken as no rows for those days; a read without any row is refused, as above.
A child whose request holds both bounds is asked once per part for every
parent, so it needs as many requests as parents times parts; a row it gives in
two parts fails the read. With one bound it is asked once, from
`history_start` or through the last day.

Where one sync can't read the whole history, set `backfill_from` instead of
`history_start`. Use a stable date such as creation date, not a modification
date. Each sync reads the recent window and at most one earlier slice of up
to `days` days, even if it is empty. No sync asks for a date before
`backfill_from`. All configured tables must be selected.
Size `days` so both windows and their child requests fit in `request_limit`.
If a single day cannot fit, this definition cannot backfill it. If an outage
leaves a gap before the recent window, the sync refuses; temporarily raise
`days` to cover it. The day of a sync isn't over yet and is read again, so
without `completed_days` `days` must be at least 2.

The cursor advances only after both tables publish. A failed read leaves both
unchanged. If publication fails after one table, that table can show newer
rows than the other until a later sync succeeds. That sync reads the same
recent dates again, also on a later day and in requests of at most `days` days;
the older slice follows with the sync after it. After the
floor is reached, only the recent window is read. Updates and deletions to
older rows are not seen. The child's request can't hold window bounds.
Saving changed settings or a new credential starts the backfill again from the
newest slice; the stored rows stay.

### Lists that take only a start date

Many APIs give the rows changed or created since a time and take no end
(`updated_after=`). Leave `{to}` and `{through}` out of the request and set
`backfill_from`:

```json
{
  "url": "https://helpdesk.example",
  "auth": "bearer",
  "request_limit": 5000,
  "root": {
    "name": "tickets",
    "path": "/api/v1/tickets",
    "rows": "data",
    "key": ["id"],
    "query": {
      "updated_after": "{from}",
      "sort": "updated_at",
      "order": "asc",
      "limit": "100"
    },
    "cursor_path": "next",
    "cursor_param": "cursor"
  },
  "child": {
    "name": "messages",
    "path": "/api/v1/tickets/{id}/messages",
    "rows": "data",
    "key": ["id"]
  },
  "window": {
    "days": 7,
    "column": "updated_at",
    "format": "rfc3339",
    "backfill_from": "2024-01-01"
  }
}
```

- The list must come ordered by the window's `column`, oldest first; ask for
  that order in `query`. A row dated before the one above it fails the read,
  and so does one without a time. Foundry checks only the rows it reads, so be
  sure the API keeps to that order. A modification time works as well as a
  creation date: a row that changes later comes again and replaces the stored
  one.
- Each sync reads one slice, oldest first, of as many rows as `request_limit`
  reads with all their children. The next goes on from the time of the first
  row left out, and reads the rows of that time again. New rows show once the
  slices reach them.
- Once nothing older than the last `days` days is left, a sync reads those
  days only, as above, and they must fit in `request_limit`. Rows from before
  them stay. Set `allow_empty` if they may hold no rows. After an outage longer
  than `days`, slices go on from the last day read.
- `{from}` is a second before the time to go on from, or a day before it
  without `format`, for APIs that leave out the exact time they are asked for.
  It is never before `backfill_from`.
- Rows of one time that take more requests than `request_limit`, children
  included, stop the backfill with an error that says so. So do more than 64 MB
  of children under one row.
- Page with a cursor or `next_link`, or leave paging out if one answer holds
  every row. A cursor or link must go on after the last row given: one that
  counts rows, as numbered and offset pages do, skips a row when an earlier one
  changes or is deleted, so `page_param`, `offset_param` and `offset_body_path` are refused here.
- An answer with no next page is taken as the end of the list, and later syncs
  don't look before the recent window again. If the API stops at a number of
  rows without saying so, set `total_rows` where it gives a total, so a short
  list fails.
- `completed_days` needs an upper bound and is refused too.
- Slices keep stored rows the source no longer returns; only the last `days`
  days drop them. Testing the connection reads the first page from
  `backfill_from` on. Saving changed settings or a new credential starts again
  from there, and the stored rows stay.

Testing a history looks for its newest rows part by part, back from today, in
at most 24 requests and about 30 seconds. If it has read back to
`history_start` without a row, the connection is refused unless `allow_empty`
is set. If it stopped before that, or the API limited its rate part way, the connection is taken with a warning, whatever
`allow_empty` says, since the rows may be older: the first sync reads the whole
history, checks its rows and the child table only then, and still refuses one
without a row unless `allow_empty` is set. Raise `days` for a test to look
further back. A history of more parts than `request_limit` is refused, since no
sync could finish it.

Editing a connection shows its definition indented, its fields in the order
used here; a report body's own keys may come back in another order and its
decimals written another way (`1.50` as `1.5`), which changes nothing. An
edit of a windowed connection can change only `request_limit`, `allow_empty`
and the window's `days`: any other change would mix new rows with the older
ones it keeps, so create a new connection for it, as for a different upstream
account. Rotate credentials in place only for the same read scope.

## Limits and failures

A definition holds at most 64 KiB, its indentation and line breaks aside; `<`,
`>` and `&` count six bytes each. Shorten the longest lists of one that is over.
A report `body` nests at most 98 levels of objects and lists, itself included,
and holds no number past what a 64-bit float does (about 1.8e308).

Connection testing requests the first root page and at most one child page; with
`history_start` it asks for the first page of up to 24 parts (above).
A sync reads every page of the root, then the children of up to four parents
at once. If a child request hits a rate limit, all child requests wait for
it to lift, then continue one at a time for the rest of the read. Under
`history_start`, a child with both window bounds is always read sequentially.
The sync replaces the tables only once it has read them all. It counts one logical
request per root page and per child page across all parents, including
configured 404s (1,000 by default, `request_limit` up to 10,000), and stops
before any child when there are more parents than requests left. Native HTTP
retries are additional and bounded. A page holds at most 64 MB, and so do the
columns projected out of it.

Every sync reads everything again, so scheduled syncs run at most once an hour
whatever the plan; **Sync now** runs at once.

A failed read leaves the last one in place. What happens next depends on why:

- **Helix reads it again** when the source answered badly or changed while it
  was read: a rate limit, an HTTP error, a page that is cut short, too large or
  not JSON, a response without what the definition names (`rows`,
  `total_rows`, the pagination paths), as when an error comes with HTTP 200, a
  repeated key or cursor, a total or page count that changed or doesn't match,
  a wrong page number, a date outside the window, or no rows.
- **Automatic syncs pause until you change the connection** when only an edit
  fixes it: a rejected credential, a row without its key, projected column or
  window date, a list with only a start date that is out of order, a value
  nested too deep, or a `request_limit` the read outgrew.

A table over the size limit (the most rows or bytes one table may hold) keeps
its last read, and the sync's failure names it and the limit. The other table
still syncs, except the child of a windowed root, which keeps its older rows by
the root's and so fails with it. When no table synced, automatic syncs pause
until you change the connection.

Testing or saving a connection reads by its definition first and refuses one
that doesn't match the response, so a later mismatch is taken for the source's.
If a sync keeps failing with the same mismatch, the API has changed, or the
test met no parent row to read the child table by: correct the definition.

Errors name the field of the definition to fix, never the values it or the
source holds.

## OAuth 2

For APIs that issue short-lived access tokens, set `auth` to `oauth2` and
name the token endpoint, which must be on the origin in `url` (its `path` may
end in a slash, which is kept):

```json
"auth": "oauth2",
"token": { "path": "/v1/token", "grant": "client_credentials", "scope": "orders returns" }
```

The credential is `client_id:client_secret` for `client_credentials` and
`client_id:client_secret:refresh_token` for `refresh_token`; the client ID and
secret must not contain a colon. The client is sent
in the form body, or as HTTP basic authentication with `"client_auth": "basic"`.
A sync renews the token before it expires, and once when a read answers 401.
Interactive consent is not part of the connector: obtain the refresh token
from the provider. A refresh token that expires has to be entered again.

Providers that replace the refresh token on every use are not supported: Helix
stores the one you enter and never a replacement. It can tell only from the
provider's answer, so testing the connection has used the token by the time it
is refused, and it may no longer work anywhere else. Get a new one from the
provider for whatever else needs it, and never share one refresh token between
Helix and another tool: whichever uses it first can end it for the other.

## Signed requests

For APIs that take an HMAC-SHA256 signature of each request, set `auth` to
`hmac_sha256`, enter the credential as `key:secret` and name the headers:

```json
"auth": "hmac_sha256",
"signature": {
  "key_header": "Shop-Client-Key",
  "timestamp_header": "Shop-Timestamp",
  "signature_header": "Shop-Signature"
}
```

The signature is the hex HMAC-SHA256, keyed by the secret, of the method, the
full URL, the body (empty for GET) and the Unix time in seconds, joined by
newlines, as the
[Kaufland Seller API](https://sellerapi.kaufland.com/?page=rest-api) defines
it. Other signing schemes are not supported.
