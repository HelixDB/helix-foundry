# REST API connector

Use **Connectors → REST API** when there is no dedicated connector for a JSON
API. On the Foundry API, send `config.rest.definitionJson` (the JSON below
as a string) and `config.rest.credential` separately. Set `auth` to `bearer`
for a token or `basic` for `username:password`. Use a credential that can only
read; it is encrypted and not returned. Do not put credentials in the
definition, query, or body. Changing the origin or authentication mode requires
entering the credential again. The connector uses public HTTPS only, blocks
private destinations even in local mode, and never follows redirects.

## Tickets and messages

```json
{
  "url": "https://helpdesk.example",
  "auth": "bearer",
  "root": {
    "name": "tickets",
    "path": "/tickets",
    "rows": "data",
    "key": ["id"],
    "cursor_path": "pagination.next",
    "cursor_param": "page"
  },
  "child": {
    "name": "messages",
    "path": "/tickets/{id}/messages",
    "rows": "data",
    "key": ["id"]
  }
}
```

- A connection has one root table and, optionally, one child table. Paths use
  literal segments; the child path has a whole-segment placeholder for each
  root key column, used exactly once. The child key is prefixed by the
  generated `parent_<key>` columns, which also link to the root. Child
  responses must not use those reserved names. A complete read removes
  missing children; IDs may repeat under different parents.
- `rows` is a dot-separated path through JSON objects, or an empty string
  for a top-level array. Rows are objects unless `columns` names the values
  of each positional array in order. Keys may be composite; each value is
  a non-empty string or integer and the full key must be unique.
- Add a `query` object for fixed string query values. Specify both cursor
  fields for cursor pagination; the response must give a string or integer
  cursor at the named path, and explicit JSON `null` on the final page.
  Missing or repeated cursors, duplicate keys, partial HTTP responses,
  invalid rows, and exhausted budgets fail the read. Without cursor
  settings the endpoint must return the entire result in one response.

## Read-only report

```json
{
  "url": "https://analytics.example",
  "auth": "basic",
  "root": {
    "name": "daily_visits",
    "path": "/report",
    "method": "REPORT_POST",
    "rows": "results",
    "columns": ["date", "source", "visits"],
    "key": ["date", "source"],
    "body": {
      "metrics": ["visits"],
      "date_range": ["{from}", "{to}"]
    }
  },
  "window": { "days": 7, "column": "date" }
}
```

GET is the default. Use `REPORT_POST` only for documented query-only root
endpoints, with a read-only credential: Foundry cannot infer the semantics
of an arbitrary server's POST. It sends a fixed JSON object, not scripts
or executable expressions. No other methods, OAuth, or request signing
are supported.

A configured window rereads the last 1–366 UTC days including today, even
on a manual full sync. Its bounds are inclusive `{from}` and exclusive
`{to}` (tomorrow), as whole values in query parameters or JSON strings.
The configured row date column must contain a UTC date or an RFC 3339
timestamp in the requested window. Foundry replaces rows in the window and
keeps previously stored rows outside it. There is no automatic history
backfill. A window with a child requires a single-column parent key. To
change a windowed definition or use a different upstream account, create a
new connection: an older snapshot may still hold rows from the original
scope. Rotate credentials in place only for the same read scope.

Connection testing requests the first root page and at most one child page.
A sync uses one request per root page and each child page for every parent
(up to 1,000 pages total, excluding Foundry's existing retries). Native
sync status reports rate limits and failed reads. A page failure leaves
both prior snapshots in place; only a complete read reaches publication.
