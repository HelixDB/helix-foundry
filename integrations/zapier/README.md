# Helix Foundry for Zapier

A [Zapier Platform CLI](https://docs.zapier.com/platform/build-cli/overview) app over Foundry's HTTP API (`contract/foundry-integration.openapi.json`). It signs in as a Helix **partner app** (OAuth 2 with PKCE), so a workspace owner or admin approves it and chooses what it reads and writes.

| Zapier                                | Kind              | API                                                                                            |
| ------------------------------------- | ----------------- | ---------------------------------------------------------------------------------------------- |
| New Answered Question                 | Trigger (polling) | `GET /v1/ontologies/{id}/questions`, then `GET …/questions/{questionId}` for each finished one |
| New Document                          | Trigger (polling) | `GET /v1/ontologies/{id}/documents` (uploaded ones)                                            |
| New Ready Load                        | Trigger (polling) | `GET /v1/ontologies/{id}` (its loads that are `ready` or `partial`)                            |
| Ask a Question                        | Action            | `POST /v1/ontologies/{id}/ask`, then `GET` its `Location` while a whole wait fits the step     |
| Send Data to an API Source            | Action            | `POST /v1/sources/{sourceId}/pieces`, one piece                                                |
| Find Entity                           | Search            | `POST /v1/ontologies/{id}/reads`, a `query` read starting from a type's `text` search          |
| Ontologies, API Sources, Entity Types | Hidden triggers   | Dropdowns: `GET /v1/ontologies`, `GET /v1/sources`, `GET /v1/ontologies/{id}/schema`           |

Notes:

- A partner app is a grantee of the sources it was approved for, so New Answered Question sees the questions **this connection** asked (pair it with Ask a Question), not everyone's.
- Ask a Question has Zapier's 30 seconds. The API already waits up to 25 seconds for an answer, so a slower question comes back pending (`done: false`, its `id`), and New Answered Question picks up its answer.
- Send Data's key-value fields are text; numbers, booleans and nested values go in Data (JSON). A field keeps the JSON type it was first sent with.
- Each ask and send has a new `Idempotency-Key`.

## Run the tests

```sh
pnpm install
pnpm test       # node:test + nock, 100% line, branch and function coverage required
pnpm validate   # zapier validate --without-style: the app definition, offline
```

`test/contract.test.js` fails when a route or scope the app uses leaves the contract.

## Environment

| Variable          | What                                                                                                                            |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| `CLIENT_ID`       | The partner app's client id (`helixadm partner-app create`).                                                                    |
| `CLIENT_SECRET`   | Its secret. Sent with HTTP Basic (`client_secret_basic`) on the token endpoint only.                                            |
| `FOUNDRY_API_URL` | The Helix MCP host serving the API and `/apps/oauth/*`. Default `https://mcp.helix-db.com`; dev `https://mcp.dev.helix-db.com`. |

## Register and push

1. Helix registers the partner app with every scope and Zapier's redirect URI:
   `helixadm partner-app create --name Zapier --redirect-uri https://zapier.com/dashboard/auth/oauth/return/App<ID>CLIAPI/ --scope foundry.read --scope foundry.ask --scope foundry.write` (the `<ID>` is the Zapier app's, from step 2; `zapier describe` prints the exact redirect URI).
2. From this directory, signed in to Zapier with a helix-db.com account: `zapier login`, then `zapier register "Helix Foundry"` (writes `.zapierapprc`; commit it).
3. `zapier env:set <version> CLIENT_ID=… CLIENT_SECRET=… FOUNDRY_API_URL=…` (`FOUNDRY_API_URL` only for dev).
4. `zapier push` (builds with pnpm), then test each trigger, action and search in the Zap editor.
5. Bump `version` in `package.json` for each release; `zapier promote <version>` once it is reviewed.

`LISTING.md` holds the submission copy and the reviewer notes.
