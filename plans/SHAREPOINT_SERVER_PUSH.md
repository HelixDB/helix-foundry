# SharePoint Server push protocol

The contract between a customer's **Helix Gateway** (the on-premises service
beside SharePoint Server 2016, 2019 or Subscription Edition) and Foundry's
connector kind `sharepoint_server` ("SharePoint Server"). The gateway reads the
farm with its own service account, converts each file to Markdown on premises,
and **pushes** documents, deletions and who-sees-what to Foundry over outbound
HTTPS. Foundry never dials the farm, and the customer opens no inbound port.

Foundry keeps what is pushed in MySQL until the connector's next sync writes it
into the connection's document set (one stream, `documents`), as an API
source's sends wait for theirs. The sync also reads the latest audience
snapshot as the connection's source permissions (`connector.Audienced`,
`plans/SOURCE_ACLS.md`).

## Transport

- **Host**: the `foundry-events` door, the same one API sources send to:
  `https://ingest.helix-db.com` (prod), `https://ingest.dev.helix-db.com`
  (dev); the site names it `NEXT_PUBLIC_HELIX_EVENTS_URL`. A local Foundry
  build has no door, so it offers no SharePoint Server connection.
- **Auth**: `Authorization: Bearer hx_ev_…`, a send token of the SharePoint
  Server connection, made on its page in Foundry (the same token routes as an
  API source's, `.../connectors/{connectorId}/tokens`, at most 10 live). A
  token sends only to its own connection; a revoked token is refused at once.
- **Paths** all start `/v1/sources/{connector_id}`, where `connector_id` is the
  token's connection: any other is `404 not_found`.
- **Bodies** are `Content-Type: application/json` in UTF-8, no
  `Content-Encoding`, at most the door's `max_body_bytes` (2 MiB).
- **Answers**: `200` with the JSON below, or `{"error": {"code", "message",
"reason"?}}` with the door's codes, which API sources already get:

| Status | `code`                                | When                                                      | Gateway does                               |
| ------ | ------------------------------------- | --------------------------------------------------------- | ------------------------------------------ |
| 400    | `invalid_arguments`                   | A rule below; `message` says which                        | Fix and send a new request                 |
| 401    | `unauthorized` / `invalid_token`      | No bearer, or a malformed, unknown or revoked token       | Stop; an admin makes a new token           |
| 404    | `not_found`                           | Not the token's connection, or the connection was deleted | Stop                                       |
| 408    | `request_timeout`                     | The body took over 15 s to arrive                         | Retry the same request                     |
| 409    | `failed_precondition`                 | A state rule; `reason` below                              | See the reason                             |
| 413    | `payload_too_large`                   | Body over `max_body_bytes`                                | Split the batch                            |
| 415    | `unsupported_media_type`              | Not `application/json`                                    | Fix                                        |
| 429    | `rate_limited` / `resource_exhausted` | A rate below                                              | Retry after `Retry-After`                  |
| 503    | `backend_unavailable`                 | Foundry can't answer now                                  | Retry the same request after `Retry-After` |
| 500    | `internal`                            | Anything else                                             | Retry the same request with backoff        |

`reason`s of 409:

| `reason`                         | Meaning                                                                                                           |
| -------------------------------- | ----------------------------------------------------------------------------------------------------------------- |
| `FOUNDRY_NOT_GATEWAY_SOURCE`     | The token's connection is not a SharePoint Server connection                                                      |
| `FOUNDRY_GATEWAY_PAUSED`         | A failed sync paused the connection; an owner resumes it in Foundry                                               |
| `FOUNDRY_GATEWAY_FULL`           | The upsert would hold more live documents than the connection keeps (1,000): delete some, or narrow the libraries |
| `FOUNDRY_GATEWAY_STALE_SNAPSHOT` | An audience snapshot whose `generation` is not above the last complete one                                        |

## Idempotency

Every write carries `client_token`: 16 to 64 printable ASCII characters, no
space, new and random for each request (a UUID). A retry of the same request
with the same token is answered as the first was, with `"replayed": true`, and
changes nothing; the same token with another body is `400`. Tokens are kept 7
days. Retry a `408`, `429`, `5xx` or a dropped connection with the **same**
token and body.

Writes are also idempotent by content: pushing a version Foundry holds changes
nothing, and deleting a document Foundry doesn't hold is no error.

## Endpoints

### `GET /v1/sources/{id}/gateway`: the handshake

What Foundry holds, so a restarted gateway resumes instead of pushing
everything again. Call it at start and after any answer you can't place.

```json
{
  "seq": 812,
  "documents": [{ "external_id": "spdoc:2f9c…", "version": "3.0|0x8…" }],
  "audiences": { "generation": 41, "received_at": "2026-12-04T09:00:00Z" },
  "limits": {
    "max_documents": 1000,
    "max_batch_documents": 100,
    "max_text_bytes": 1048576,
    "max_body_bytes": 2097152,
    "max_delete_ids": 1000,
    "max_audience_parts": 16,
    "max_people": 100000,
    "max_items": 1000
  }
}
```

- `seq` is the number of the last write Foundry took (0 for none).
- `documents` are every live document at the version Foundry holds: written to
  the set, or pushed and waiting for the next sync. A document missing here is
  one Foundry doesn't have (never pushed, deleted, or dropped by a lowered
  cap): push it again if the farm still has it, and delete what Foundry holds
  that the farm doesn't.
- `audiences` is the last complete snapshot, or `null` for none.

### `POST /v1/sources/{id}/documents`: upsert a batch

```json
{
  "client_token": "6f1d0a4e-…",
  "documents": [
    {
      "external_id": "spdoc:2f9c…",
      "version": "3.0|0x8D9…",
      "library": "Shared Documents",
      "title": "Q3 plan.docx",
      "url": "https://sp.corp.example/sites/finance/Shared%20Documents/Q3%20plan.docx",
      "modified_at": "2026-11-30T14:02:11Z",
      "item": "scope:7b1e…",
      "text": "# Q3 plan\n\n…"
    }
  ]
}
```

| Field         | Rule                                                                                                                                                                         |
| ------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --- |
| `external_id` | 1–255 printable ASCII, no space; stable for the file across renames and moves (its `UniqueId`)                                                                               |
| `version`     | 1–128 printable ASCII; changes whenever `text` may, including the gateway's converter (prefix a converter revision, `md2                                                     | …`) |
| `library`     | 1–255 characters: the document library, with its site if you like (`Finance / Shared Documents`)                                                                             |
| `title`       | 1–255 characters, usually the file name                                                                                                                                      |
| `url`         | Absolute `https` URL of the file in the farm, at most 2,048 bytes; anything else is stored as none                                                                           |
| `modified_at` | RFC 3339; the file's last change at the farm; years 1000–9999                                                                                                                |
| `item`        | 1–255 printable ASCII: the **permission scope** the file inherits from, the nearest web, list, folder or item with unique role assignments; an item of the audience snapshot |
| `text`        | The Markdown, converted on premises; UTF-8, non-empty, at most 1 MiB                                                                                                         |

A batch holds 1 to 100 documents, each `external_id` once. It is all or
nothing: a rule one document breaks refuses the batch, naming it
(`documents[i]`). A document whose `text` and every other field (its `item`
above all) equal what Foundry holds changes nothing; any other replaces what
Foundry holds of its `external_id`, so a file moved to another permission
scope takes it even under the same `version`. A batch that would leave more
than 1,000 live documents (`foundry.documents.max_per_stream`) is
`409 FOUNDRY_GATEWAY_FULL`, and stores nothing. A document whose text a sync
published and that its set has since dropped is not held: the handshake leaves
it out, it counts toward no cap, and pushing it again stores its text.

```json
{ "seq": 813, "stored": 3, "unchanged": 1, "documents": 412, "replayed": false }
```

`documents` is how many live documents the connection holds after it.

### `POST /v1/sources/{id}/documents:delete`: tombstones

```json
{ "client_token": "…", "external_ids": ["spdoc:2f9c…", "spdoc:77aa…"] }
```

1 to 1,000 ids. Each id Foundry holds is deleted at the next sync, from the
set and from every ontology load that refreshes; an id it doesn't hold is
counted `absent`.

```json
{ "seq": 814, "deleted": 1, "absent": 1, "documents": 411, "replayed": false }
```

### `PUT /v1/sources/{id}/audiences`: who sees what

A full snapshot, sent in 1 to 16 parts that each fit a body. Send one at
least every 24 hours, and whenever permissions change: a snapshot over 24
hours old is a problem on the connection, and a day after that
(`access.MaxFailingAudienceAge`) Foundry shows its documents to full readers
only until a new one arrives.

```json
{
  "client_token": "…",
  "generation": 42,
  "part": 1,
  "parts": 2,
  "people": [
    { "email": "ada@corp.example" },
    { "email": "partner@other.example", "guest": true }
  ],
  "items": [
    { "id": "scope:root", "everyone": true },
    {
      "id": "scope:7b1e…",
      "members": ["ada@corp.example", "grace@corp.example"]
    }
  ]
}
```

- `generation` is a number the gateway raises for each snapshot; one not above
  the last complete snapshot's is `409 FOUNDRY_GATEWAY_STALE_SNAPSHOT`. A part
  of a newer generation discards the unfinished parts of older ones.
- `part` counts from 1 to `parts`, which every part of a generation repeats.
  The snapshot replaces the last one when its last missing part arrives.
- `people` are the farm's accounts with an email, lowercased by Foundry; at
  most 100,000 in a snapshot. A person reads an `everyone` item only when
  `people` lists them, so list every account the Everyone claims grant, not
  only those member lists name. `guest` marks an external account: it reads only
  the items that list it, never an `everyone` one.
- `items` are permission scopes, each in one part only, at most 1,000 in a
  snapshot (`access.MaxHeldItems`; the connection holds at most 1,000
  documents, so no more scopes matter). An item is `everyone` (the
  Everyone / All Authenticated Users claims) or lists its `members` by email
  after the gateway has expanded SharePoint and AD groups and kept only the
  roles that grant View Items and Open Items. An email a member list names
  must be one of `people`.

```json
{
  "generation": 42,
  "received": 1,
  "parts": 2,
  "complete": false,
  "replayed": false
}
```

## Limits

| What                          | Limit                                                                                                                                                                                                |
| ----------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Body                          | 2 MiB (`foundry.events.endpoint.max_body_bytes`)                                                                                                                                                     |
| Documents per upsert          | 100                                                                                                                                                                                                  |
| Text per document             | 1 MiB of UTF-8 (`foundry.documents.max_bytes`)                                                                                                                                                       |
| Live documents per connection | 1,000 (`foundry.documents.max_per_stream`)                                                                                                                                                           |
| Ids per delete                | 1,000                                                                                                                                                                                                |
| Audience parts                | 16; 100,000 people, 1,000 items and 15 MiB of JSON a snapshot                                                                                                                                        |
| Rate                          | An API source's: 5 requests a second per connection (burst 20) and 20 per workspace (burst 50), `foundry.events` `source_sends_*` and `workspace_sends_*`; the door's per-address bounds before them |
| Send tokens                   | 10 live per connection                                                                                                                                                                               |

## What Foundry does with it

- **Sync.** A write schedules the connection's sync a minute later, as an API
  source's send does (`foundry.events.sync_after`). A sync reads every write
  after its cursor in `seq` order: an upsert becomes a row of the `documents`
  table (`external_id`, `version`, `library`, `title`, `url`, `modified_at`,
  `item`) and its Markdown a document of the set **Documents**, named by its
  title, with its URL and time at the source; a tombstone deletes both. A full
  read writes every live document. Once a sync has published a document,
  Foundry drops its pending text: the set holds it.
- **Permissions.** A sync reads the last complete snapshot as the
  connection's audiences once it is newer than the last read (the snapshot's
  arrival schedules that sync), and otherwise at most hourly; a document
  belongs to its `item`. A connection syncs only when its gateway writes, so
  the sync worker's sweep schedules one for a connection whose snapshot is
  over 24 hours old: its read records the stale snapshot as a problem. Owners,
  admins and unrestricted members read everything; restricted members, teams
  with grants and agent keys read a document only when its item's audience
  includes them (`plans/SOURCE_ACLS.md`). The `documents` table tells no row's
  item, so only full readers read it.
- **Delete.** Deleting the connection refuses its tokens at once and removes
  what it pushed.

## Stored data

| Table                            | Holds                                                                                                                                |
| -------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| `foundry_gateway_sources`        | Per connection: the last write's `seq`, and the last complete audience snapshot with its `generation` and time                       |
| `foundry_gateway_audience_parts` | Parts of a snapshot still arriving                                                                                                   |
| `foundry_gateway_documents`      | Per connection and `external_id`: the pushed metadata, its `seq`, `deleted_at` for a tombstone, and `text` until a sync publishes it |
| `foundry_gateway_writes`         | Each write's `client_token`, kind and request hash, 7 days, for replays                                                              |
