# Helix Foundry on your machine

One owner, no sign-in, no team and no billing: every connector and feature is on. Needs Docker with Compose v2. Nothing to set up first:

```sh
docker compose up -d --wait  # from the repository's root, or from local/
open http://localhost:3000   # that name: the site answers no other host
```

It opens in your first workspace, **My workspace**, made as the install first starts. Rather not run Docker? [Helix Cloud](https://foundry.helix-db.com/login?return_to=%2Fontology%2Fsample&utm_source=github&utm_medium=readme&utm_campaign=local-guide) runs the same build, hosted, with a sample company to try first.

**Secrets.** The first start writes this install's secrets (the site's token, the store's secret, MySQL's password and the connector key) into the Compose volume `secrets`, and every start reads them from there; nothing is printed or written to the checkout. Keep that volume: the connector key seals every database password and API key you give Foundry, is never made again once written, and losing it makes them unreadable. `docker compose down -v` deletes it with the data. Back it up with the data: [Back up and restore](#back-up-and-restore).

**Usage analytics.** The site and the bundled HelixDB tell Helix, anonymously, how Foundry is used, and send nothing of what Foundry holds. To turn it off, set `FOUNDRY_TELEMETRY=off` (or `DO_NOT_TRACK=1`) in `local/.env`: [Usage analytics](#usage-analytics) says what is sent.

**Slack.** Off until you link this install to Helix in Connectors › Slack; nothing reaches Helix for it before. [Slack (through Helix)](#slack-through-helix) says what passes through Helix once you do.

**An install set up with `setup.sh`** (before 0.1.1) keeps its `local/.env`: its first start of this version copies the `FOUNDRY_*` secrets there into the volume, so MySQL's password and the key that sealed its credentials still match. Keep running it from `local/` if its `.env` sets `COMPOSE_PROFILES` or `COMPOSE_FILE` (Ollama in Docker, the GPU file): Compose reads those from the project's own `.env` only.

**Overrides** are optional, in `local/.env` (copy [`.env.example`](.env.example)): Compose reads it for this file whether it runs from the root or from here. Each is below.

## What runs

| Service          | What it is                                                                                      |
| ---------------- | ----------------------------------------------------------------------------------------------- |
| `site`           | The Foundry app, on 127.0.0.1:3000. The browser interface.                                      |
| `foundry`        | Foundry's API and MCP, its directory and workers, in one process.                               |
| `ontology-agent` | Drafts ontologies, reads documents and answers questions, on the AI provider you choose.        |
| `storage`        | S3-compatible store (SeaweedFS) for synced tables and documents, on 127.0.0.1:8333 for uploads. |
| `mysql`          | Foundry's database.                                                                             |
| `helix`          | HelixDB (the public helix-db image): one database every ontology's loads share.                 |
| `helix-ready`    | Waits, each start, until HelixDB answers ready, then exits; `foundry` starts after it.          |
| `acme-db`        | PostgreSQL holding Acme Corp, the made-up sample company Use the sample connects to; no volume. |
| `ollama`         | Ollama, and `ollama-pull`, which downloads its model: with the `ollama` profile only.           |
| `init-secrets`   | Writes the install's secrets into the `secrets` volume once, then exits, before the rest start. |

Data lives in the Compose volumes `mysql`, `storage`, `helix` and `work`, its secrets in `secrets` (and Ollama's models in `ollama`). `docker compose down` keeps them; `docker compose down -v` deletes everything, the connector key with it. [Back up and restore](#back-up-and-restore) copies them.

## AI

Drafting ontologies, reading documents and answering questions run on an AI provider. With none named, Foundry picks one as it starts, and looks again whenever **Settings › AI models** opens, so a model pulled or a server started later is used without a restart. It takes the first of:

1. **Claude**, with the `ANTHROPIC_API_KEY` in `local/.env` or the shell that ran `docker compose up` (Compose passes it to Foundry; it is never stored or logged). Put it in `local/.env` (`ANTHROPIC_API_KEY=sk-ant-…`) so every start finds it, whichever shell runs it; one the shell exports wins.
2. **OpenAI**, with the `OPENAI_API_KEY` of `local/.env` or that shell.
3. **Ollama**: the bundled one (below), else Ollama on this computer, with a model that calls tools and loads drafting's 65,536-token window; the most capable such model runs every task. Pull one first (`ollama pull qwen3.5:4b`).
4. **LM Studio** on this computer serving a model, at `http://host.docker.internal:1234/v1`: the model it has loaded, on every task.

With both `ANTHROPIC_API_KEY` and `OPENAI_API_KEY`, Claude is the default and OpenAI is Founder's extra: a Founder turn on the default may pick OpenAI's models too, run on that key. Nothing else runs on it.

Otherwise none yet: data, connectors and Explore work, and drafting, uploading documents and asking wait for a provider, with a link to Settings › AI models. That page says which default was found and why ("Using qwen3.5:4b from Ollama on this computer"), and shows the power of the rest: Ollama (bundled, on this computer or another server, choosing among the models the server has, with their sizes, or one not pulled yet), Claude, OpenAI, Azure OpenAI, Amazon Bedrock or Cohere with a key, or an OpenAI-compatible server, each tested before Foundry uses it, or back to the install's default. A key entered there is stored sealed with the connector key, never in `.env`.

To name the install's default instead, set `FOUNDRY_AI_PROVIDER` (in the shell or `local/.env`) and the fields its kind takes, then run `docker compose up -d` again; `none` is no provider and no search. An empty `FOUNDRY_AI_PROVIDER` passes none of the other `FOUNDRY_AI_*`. Switching provider, set each task's model (`FOUNDRY_AI_DRAFT_MODEL`, `FOUNDRY_AI_ASK_MODEL`, `FOUNDRY_AI_EXTRACT_MODEL` and `FOUNDRY_AI_VERIFY_MODEL`, each of which wins over `FOUNDRY_AI_MODEL`) to the new provider's, or delete them. Beside a named provider, `FOUNDRY_AI_EXTRA_ANTHROPIC_API_KEY` or `FOUNDRY_AI_EXTRA_OPENAI_API_KEY` is a Claude or OpenAI key for a kind the provider isn't, used only by Founder's turns on the default, which may then pick that provider's models too; one of the default's own kind, or a key too long, is left out: the provider still runs without it, and Settings › AI models and the log say why.

- **Claude or OpenAI:** `anthropic` or `openai`, `FOUNDRY_AI_API_KEY`, and each task's model (Claude's are `claude-opus-5-5` to draft, `claude-sonnet-5-5` to ask and verify, `claude-haiku-5-5` to extract).
- **Ollama:** `ollama`, `FOUNDRY_AI_BASE_URL` (`http://127.0.0.1:11434` for the bundled one, `http://host.docker.internal:11434` for this computer's) and `FOUNDRY_AI_MODEL`; `FOUNDRY_AI_CONTEXT_TOKENS` is the window it loads models with, 65,536 when empty, up to 1,048,576.
- **An OpenAI-compatible server** (LM Studio, vLLM, Ollama's `/v1` or a gateway such as LiteLLM): `openai_compatible`, `FOUNDRY_AI_BASE_URL` including `/v1`, `FOUNDRY_AI_API` (`chat_completions`, which most servers speak and the default, or `responses`), `FOUNDRY_AI_MODEL` as the server names it, and `FOUNDRY_AI_API_KEY` if it takes one. Every task runs on that model, with no cost counted. The model must call tools and answer in structured JSON (vLLM needs `--enable-auto-tool-choice` and its model's `--tool-call-parser`); small local models may stop drafts early.
- **Azure OpenAI:** `azure_openai`, `FOUNDRY_AI_ENDPOINT`, `FOUNDRY_AI_API_KEY` (the resource's key 1 or 2) and each task's deployment as its model. Settings › AI models' Azure OpenAI card is the easier way: it reads the deployment from a pasted URL, prices each deployment as the model it runs, and says why a test failed in Azure's words. See [Azure OpenAI](#azure-openai) below.
- **Amazon Bedrock:** `bedrock`, `FOUNDRY_AI_REGION`, a long-term Bedrock API key as `FOUNDRY_AI_API_KEY`, and a model or inference-profile ID that supports tool use per task. Claude through Bedrock's global inference profiles (`global.anthropic.claude-sonnet-5-5`) may run requests in any AWS commercial region; a geography's (`eu.anthropic.claude-sonnet-5-5`) stays within it, and GovCloud has none.

**Review suggestions.** Where the review walk's rules can't suggest a choice (a name between candidates, a value documents disagree on), the verify model suggests one from the quotes, shown as "Founder's model · Not measured" for a person to take or not. It runs on the install's model and key; a local build doesn't show that spend, so your provider's console is where to see it. It never runs on Ollama or on a server taking one call at a time. `FOUNDRY_REVIEW_ADVICE=false` turns it off.

### Azure OpenAI

Use the Azure OpenAI card in Settings › AI models. Paste any of these from the Azure or Foundry portal into Endpoint, and Foundry calls the resource's v1 API, `https://<resource>.openai.azure.com/openai/v1`:

- the resource's endpoint: `https://<resource>.openai.azure.com`, `https://<resource>.cognitiveservices.azure.com` or `https://<resource>.services.ai.azure.com`, with or without `/openai` or `/openai/v1`;
- a deployment's Target URI, such as `https://<resource>.openai.azure.com/openai/deployments/<deployment>/chat/completions?api-version=...`, which also fills in the deployment;
- a Foundry project's endpoint (`.../api/projects/<project>`) or `.../models`.

It can't call an API Management gateway (`*.azure-api.net`), a serverless model endpoint (`*.models.ai.azure.com`, `*.inference.ml.azure.com`), or Azure Government or China (`*.azure.us`, `*.azure.cn`); the card says which. The resource must take keys (not Entra ID sign-in only) and accept calls from this computer's network.

With `FOUNDRY_AI_PROVIDER=azure_openai`, a deployment named as a model in Helix's price table is priced as that model; any other deployment name is priced as the dearest OpenAI model in the table, so each run's spending cap counts high, never low: choose it in the card to price it as the model it runs. A default `.env` names that Foundry can't use (a wrong endpoint, a field its kind doesn't take) doesn't stop Foundry: it starts without a provider and Settings › AI models says why, naming the `.env` variable to fix. Foundry tests the `.env`'s default once as it starts: Settings › AI models says what failed and what the provider said (as does `docker compose logs foundry`), and drafts still run on it.

An Azure resource can also be used as a custom OpenAI-compatible server: base URL `https://<resource>.openai.azure.com/openai/v1`, its key, and each deployment as the model. Price its models at the deployment's rates on the card; through `.env` (`openai_compatible`) its use counts no cost, so no run's spending cap stops it.

Cohere is chosen in Settings › AI models only, never as the install's default: Helix has no prices for its models, so each one's are entered there.

Foundry runs in Docker, so a server on this computer is `host.docker.internal`, not `localhost`, and must answer on that address: turn on LM Studio's "Serve on Local Network". **On Linux, start Ollama with `OLLAMA_HOST=172.17.0.1`**, Docker's bridge address, which `host.docker.internal` is (`ip -4 addr show docker0` shows it if yours differs), so Docker can reach it and your network can't. That address exists once Docker runs, so start Ollama after it, and give the `ollama` command the same `OLLAMA_HOST`. `OLLAMA_HOST=0.0.0.0` works too, but opens Ollama, which takes no key, to every machine that can reach this one: use it only behind a firewall.

### Ollama in Docker

`docker compose --profile ollama up -d --wait` runs Ollama next to Foundry: nothing it is sent leaves this machine. The first start downloads its model in the background (`docker compose logs -f ollama-pull` shows it); once it is there, Foundry finds it (open Settings › AI models, or start again). The model is `qwen3.5:4b` for now, a candidate until a real draft on a GPU picks the smallest model that finishes one. It takes 5.7 GB of memory with drafting's 65,536-token window, so give Docker at least 10 GB; `qwen3.5:9b` takes 8.8 GB. Small models pass Foundry's test but may stop a draft early.

- **GPU.** On a machine with an NVIDIA GPU and the NVIDIA Container Toolkit, `compose.gpu.yaml` gives Ollama the GPUs: from local/, `docker compose -f compose.yaml -f compose.gpu.yaml --profile ollama up -d`. On a Mac, Docker has no GPU: Ollama on this computer uses Apple's.
- **The model.** `FOUNDRY_OLLAMA_MODEL`, pinned by `FOUNDRY_OLLAMA_DIGEST` when set: `ollama-pull` fetches it only when the volume lacks it, and stops with an error when it isn't that digest. It never changes by itself. To update it, run `docker compose exec ollama ollama pull <model>`: with a digest set, the next start's `ollama-pull` stops, naming the new digest to set (or empty it). To use another model, set `FOUNDRY_OLLAMA_MODEL` and run `docker compose --profile ollama up -d`, then choose it in Settings › AI models.
- **Memory.** Ollama loads one model at a time, runs one call at a time, and keeps the model loaded for 10 minutes after the last call. When memory runs out, Ollama is the first process killed, so a model call fails and HelixDB and MySQL keep running. A larger context window takes more memory: Ollama loads models with `FOUNDRY_AI_CONTEXT_TOKENS`, drafting's 65,536 when empty.
- **Only Foundry reaches it.** Ollama's API takes no key, so it listens on the agent's loopback alone: no other container, and nothing outside Docker, can reach it.

## Questions

Each read of the graph a question makes may run 150 s and read 1,000,000 matches into memory, and each of its Helix requests ends at 150 s; the whole question has 299 s, the most the ontology agent allows. That answers reads over one type of a 500,000-entity load (50,000 orders of a 300,000-order load took 6 to 8 s a read), where the hosted caps, the agent's own 5 s and 20,000, stop them. Higher caps don't answer everything: a read's time grows with every row of its type, not only the month's, so a larger load reaches them again, and no read counts the entities linked more than once (how many customers ordered twice, say), whatever the caps. A `helix_query` read, which the agent writes in Helix's own query language, runs inside Helix and only the Helix timeout and the question's time bound it.

Ask as many as you like: there is no hourly or monthly limit. Four run at once, and more wait their turn. On a model with a price, a question stops at `FOUNDRY_ASK_MAX_USD` ([Limits](#limits)); on Ollama or an OpenAI-compatible server, whose models count no cost, only its steps, reads and time stop it.

A read stopped at a cap fails its step, which says which cap and its value, and the agent then reads narrower or answers that it can't:

| The step says                                                                                                 | Its setting                                                  |
| ------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------ |
| `too slow: the read ran past limits.read.wall_ms, 150000 ms`                                                  | `FOUNDRY_ASK_READ_WALL_MS`, in milliseconds, at most 299,000 |
| `too broad: the query would read … matches into memory, more than limits.read.scan_entities, 1000000, allows` | `FOUNDRY_ASK_READ_SCAN_ENTITIES`                             |
| `the store did not answer within 150s: each graph request ends at helix.timeout_secs`                         | `FOUNDRY_ASK_HELIX_TIMEOUT_SECS`                             |

To change one, set its variable in `local/.env` (`local/.env.example` lists them) and run `docker compose up -d` again. A read's wall time past the Helix timeout helps only a read of several requests, so change both together. The question's lease, `FOUNDRY_ASK_LEASE` (5 minutes), must stay at least twice the Helix timeout, or foundry won't start: past 150 s, raise it too. More matches take more memory, and the answer to one Helix request is at most 32 MiB. These caps need `foundry` 0.1.2 and `ontology-agent` 0.1.1 or newer: older images read every question with the agent's own caps.

The same caps bound every other read of a load: a typed read through the MCP's `helix_foundry_read_graph` or HTTP read, a dashboard's tile and the site's pages (Records, an entity's page), each Helix request of one ending at the read's wall time or `FOUNDRY_ASK_HELIX_TIMEOUT_SECS`, whichever is sooner. Images before this change read those with the agent's own 5 s and 20,000.

## Loads

Each request a load sends HelixDB ends at `FOUNDRY_GRAPH_HELIX_TIMEOUT_SECS` (60 s). On a large load, or a machine where HelixDB answers slowly, a request can run past it; the attempt then stops and Helix retries it, and the load's error says which part timed out:

| The load says                                                                                                                       | What timed out                                                                                                                                                                                 |
| ----------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `the rows were written, but the constraint sweep after the write timed out (the store did not answer within 60s); Helix will retry` | The check of the version's rules over the entities the load created, which reads them and records their rule breaks, after the rows landed: it didn't finish. See below for which fix applies. |
| `the rows were written, but the constraint sweep after the write could not reach the database; Helix will retry`                    | The same check, failing otherwise (a connection refused or reset, an error answer): a longer timeout doesn't help.                                                                             |
| `a write may not have landed; Helix will retry once the database settles`                                                           | A write itself: the retry waits until it has landed or not.                                                                                                                                    |

A timeout has two fixes. Loads at once share one HelixDB, which writes one at a time, and each request's deadline: if the attempt that timed out ran beside other loads, set `FOUNDRY_LOADS_AT_ONCE=1` first ([Limits](#limits)) and let Helix retry it alone. If a load times out running alone, give each request longer.

To give each request longer, set `FOUNDRY_GRAPH_HELIX_TIMEOUT_SECS` in `local/.env` and raise `FOUNDRY_GRAPH_LEASE` and `FOUNDRY_GRAPH_RETRY_BACKOFF` (2 minutes each) to at least twice it, then run `docker compose up -d` again. Under twice the timeout, foundry won't start, and `docker compose logs foundry` says which to raise and to what: the lease is how long a load's attempt stays its own without a renewal (an attempt stops writing a timeout before it could lapse), and the backoff the first retry's wait, doubling after (a write that timed out has landed or not before the retry reads). The same timeout bounds each Helix request of a revision (the ontology worker's) and of a self-healing audit (the heal worker's), so a longer one lets those wait longer too. The review cards index reads through the same timeout, and holds a claim of the documents it reads for twice it once that is over 2 minutes, so a slow read still stores its cards.

Text keys are read without the whitespace around them, so two rows whose keys differ only there (`A1` and `A1 `) are one row: the load keeps the first it reads and leaves the other out. A load's page, and `get_load` over MCP, say how many rows were left out, whole or in part, with a few of the reasons. To load both rows, make their keys differ by more than whitespace at the source, then sync and load again.

## Limits

Foundry is free to run and has no usage limits: any number of ontologies, documents, questions, chats and agents, on your machine and your model key. What is left protects one run from going on forever, or the machine from running out of memory or disk. Each setting below goes in `local/.env` (`local/.env.example` lists them with their defaults); run `docker compose up -d` again after a change.

**One run**, in US dollars on the install's model key: `FOUNDRY_LOAD_MAX_USD` (100) one load, `FOUNDRY_DRAFT_MAX_USD` (30) one draft, `FOUNDRY_ASK_MAX_USD` (2) one question, `FOUNDRY_ASSISTANT_MAX_USD` (2) one Founder turn and `FOUNDRY_WORKFLOWS_MAX_USD` (2) one Founder step of an agent. A draft takes at most `FOUNDRY_DRAFT_MAX_STEPS` (400) steps and `FOUNDRY_DRAFT_MAX_SECS` (2400) seconds, and a Founder turn or step `FOUNDRY_ASSISTANT_MAX_STEPS` (40) and `FOUNDRY_ASSISTANT_MAX_SECS` (600). A local build doesn't show spend: your provider's console does. A draft that stops short (its conversation too long, say) carries on by itself up to twice, within the same caps in all, which its page shows. Continue on a draft that stopped early starts it again with fresh ones. A load that reaches its cap keeps what it read, and the next one reads the rest.

**A month:** Foundry sets no limit; you may set one on your own key, in US dollars: `FOUNDRY_MONTHLY_USD` for loads (drafts don't count), `FOUNDRY_ASK_MONTHLY_USD` for questions, `FOUNDRY_ASSISTANT_MONTHLY_USD` for Founder's turns, `FOUNDRY_WORKFLOWS_MONTHLY_USD` for agents' Founder steps and `FOUNDRY_REVIEW_ADVICE_MONTHLY_USD` for review suggestions. Empty, the default, is no limit, and 0 spends nothing. A question, turn or step starts only while its month has room for the most it may spend, so set that low beside a small month.

**At once:**

| Variable                         | Default | What it is                                                                                                                                                                                                                                                      |
| -------------------------------- | ------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `FOUNDRY_LOADS_AT_ONCE`          | 3       | Loads at once, each of another ontology: a second load of one ontology waits for the first. They share one HelixDB and its deadline for each request: on a load timeout, see [Loads](#loads) for when to set it to 1.                                           |
| `FOUNDRY_LOAD_DOCUMENTS_AT_ONCE` | 12      | Documents one load reads at once. On a model server taking one call at a time (Ollama), lower it and loads.                                                                                                                                                     |
| `FOUNDRY_AGENT_TURNS`            | 8       | The ontology agent's drafting turns and load calls at once: at least loads at once plus 4, for two drafts at once, a revision and an enrichment measure.                                                                                                        |
| `FOUNDRY_SYNCS_AT_ONCE`          | 3       | Syncs at once, all of them of the one workspace if need be.                                                                                                                                                                                                     |
| `FOUNDRY_MODEL_CALLS`            | 36      | Calls in flight to one model (its endpoint and key), shared by every load, draft and question: at least loads at once times documents at once, or loads beside each other read fewer. Your provider's rate limit (Azure's tokens a minute) is the real ceiling. |
| `FOUNDRY_LOAD_TIMEOUT`           | 6h      | How long one attempt of a load may run before it is retried. Loads at once share one HelixDB, which writes one at a time.                                                                                                                                       |
| `FOUNDRY_SYNC_TIMEOUT`           | 6h      | How long one attempt of a sync may run. A PostgreSQL table is read in one query, so a dropped connection (a Neon database suspending, say) restarts its read.                                                                                                   |

A call the agent is too busy for is tried again about 10 s later, without counting against the load's attempts.

**Sizes:** `FOUNDRY_WORK_MAX_BYTES` (100 GiB) is the tables one load or draft unpacks into the `work` volume. Loads share their files, as drafts share theirs, so a table several ontologies read is unpacked once. Files nothing uses stay for the next load or draft up to `FOUNDRY_WORK_KEEP_BYTES` (4 GiB each for loads and drafts), the least recently used going first: every sync replaces its tables' files, so the old ones never fill the disk. The volume holds what the loads and drafts running use, at most `FOUNDRY_WORK_MAX_BYTES` each, or those 4 GiB if more. `FOUNDRY_SYNC_MAX_ROWS` (100,000,000) and `FOUNDRY_SYNC_MAX_TABLE_BYTES` (4 GiB, the most a table may be) cap one synced table. A document's text is at most 1 MiB, and a PDF 1,000 pages; a connection keeps the newest 1,000 documents of each of its sets.

A question makes at most 24 reads of the graph (searching and reading documents isn't counted) and 40 steps, then answers with what it read, so the agent can't keep reading a large load until the question's time runs out. Set them in `local/.env` (`local/.env.example`): `FOUNDRY_ASK_MAX_READS`, `FOUNDRY_ASK_MAX_STEPS` and `FOUNDRY_ASK_READ_SCAN_ENTITIES` (the matches a read may hold, above), then run `docker compose up -d` again; unset, each is `foundry.yaml`'s. The reads cap needs an `ontology-agent` that takes `limits.max_reads` (contract 4.39.0); an older one refuses every question while it is sent.

## Images

`docker compose up` pulls Foundry's release images: `foundry-site` 0.1.16, `foundry` 0.1.15 and `ontology-agent` 0.1.11, with HelixDB v0.0.23. `foundry` and `ontology-agent` are released as a pair, on one agent contract: the Foundry image workflow (`.github/workflows/foundry-image.yml`) releases a `foundry` only beside an agent that speaks the contract it was built with, and CI's required check (`.github/workflows/ci.yml`) checks the pair `local/compose.yaml` pins on every change to that file. Each, and HelixDB, is pinned by its tag and digest, so a tag pushed again never changes what runs. To run the site and the backend built from this checkout instead, set `FOUNDRY_SITE_IMAGE=helix-foundry/site:local` and `FOUNDRY_IMAGE=helix-foundry/foundry:local` in `local/.env` and run `docker compose build` first: without both set, the build fails with `build tag cannot contain a digest`. A backend built from this checkout can speak a newer agent contract (`backend/pb/proto/ontology_agent/v1/schema/VERSION`) than the pinned release's agent; `foundry` then logs `ontology agent: speaks another contract`. Set `FOUNDRY_AGENT_IMAGE` to an `ontology-agent` that speaks the checkout's contract too: the one `local/beta.env` names, on `dev`. A `FOUNDRY_*IMAGE` override runs as given, a plain tag too.

Upgrading from HelixDB v0.0.16 (`foundry` 0.1.4 and earlier) changes the stored data, once, on the first start: HelixDB rewrites its label index and turns stored RFC 3339 strings into typed datetimes in the background (a property under a text or vector index keeps its strings), and Foundry then loads every ontology's current load again, so its datetimes are written as the new agent writes them. Date filters may miss until that reload finishes. An install can't go back to v0.0.16 or older images afterwards: back up the volumes first if you might need to.

Upgrading from HelixDB v0.0.18 is one way. On its first start, HelixDB v0.0.23 moves the `helix` volume to storage version 8 (`docker compose logs helix` says `index storage admits dropped-generation entries`) and deletes the index queues already drained (`deleted drained index operation queues`, when it finds any). It rewrites no node or edge, so it is quick, and every ontology reads its loads as before, with no reload. v0.0.18 and older then refuse the volume (`Unsupported index storage version 8; this binary supports 7`) and restart until you stop them, so the only way back is a backup. Take it before you update this checkout, while `docker compose` still names v0.0.18:

1. In the checkout you run now, run the **Back up** block in [Back up and restore](#back-up-and-restore). It stops the stack, archives all five volumes, `helix` with them, and starts the old images again.
2. Update the checkout (`git pull`), then run `docker compose up -d --wait`. Compose pulls v0.0.23 and starts it on the volume.
3. Check `docker compose logs helix` for `index storage admits dropped-generation entries` (and `deleted drained index operation queues` when it found any) and no `ERROR`.

To go back, restore that backup with the checkout it came from (its `images.txt` lists v0.0.18). Never set `FOUNDRY_HELIX_IMAGE` to v0.0.18 or older on an upgraded volume.

An older `FOUNDRY_IMAGE` or `FOUNDRY_AGENT_IMAGE` left in `local/.env` still starts, and then fails every draft, load and question with a contract mismatch (`the ontology agent speaks contract 4.35.0, not 4.38.0`). `foundry` checks this once at start and logs `ontology agent: speaks another contract` with both versions (`docker compose logs foundry`). Remove the override, or set both to one release's images, and run `docker compose up -d` again.

### The beta

Once `dev` has had no merge for two hours, what it holds is published as `ghcr.io/helixdb/foundry:beta` and `ghcr.io/helixdb/foundry-site:beta` (`.github/workflows/beta-images.yml`), before the next release. To try it, from the repository's root:

```sh
docker compose stop          # an install already running here: they share ports
docker pull ghcr.io/helixdb/foundry:beta
git fetch origin dev
git checkout --detach "$(docker image inspect ghcr.io/helixdb/foundry:beta --format '{{index .Config.Labels "org.opencontainers.image.revision"}}')"
docker compose --env-file local/beta.env up -d --wait --pull always
```

Run the last four lines again to update. They check out the commit the beta was built from, which names the `ontology-agent` it needs (`local/beta.env`).

- **Its data is its own.** The beta is a separate project, `helix-foundry-beta`, with its own volumes, and starts empty. Your install's data stays as it is.
- **Its MCP is on port 8082,** not 8081: use `http://localhost:8082/mcp` wherever this README or a prompt Foundry gives you says 8081. If your install has a Founder's helper, don't pair one with the beta: a computer keeps one pairing, and the new one replaces it.
- **It is less tested than a release.** The images are built and started before they are published, but other tests may still be running or failing. A beta's database can't go back to an older image, and may need to be deleted.
- **To stop it:** `docker compose -p helix-foundry-beta stop`; `docker compose -p helix-foundry-beta down -v` also deletes its data. Then `git checkout main` and `docker compose up -d --wait` start your install again.
- **To run one beta and stay on it,** name its images as you start it, on the commit it was built from:

  ```sh
  beta=beta-$(git rev-parse HEAD | cut -c1-12)
  FOUNDRY_SITE_IMAGE=ghcr.io/helixdb/foundry-site:$beta FOUNDRY_IMAGE=ghcr.io/helixdb/foundry:$beta \
    docker compose --env-file local/beta.env up -d --wait
  ```

A company's install can try it as well: `ghcr.io/helixdb/foundry-site-team:beta` is the team build of the site.

## Back up and restore

**What a backup is.** The volumes `mysql`, `storage`, `helix`, `work` and `secrets`, all five copied together with the stack stopped, and the images that wrote them. The store, the files and the graph refer to each other: volumes copied at different times, or while Foundry runs, may not match. `acme-db` keeps nothing, and Ollama's models (`ollama`) download again.

**Secrets.** `secrets` holds the site's token, the store's secret, MySQL's password and the connector key. Without it the restored data doesn't open: MySQL keeps the password it was first started with, and the connector key seals every database password and API key in the store. Whoever has it and the rest can read every one of them, so keep `secrets.tar.gz` encrypted, or apart from the other archives, and your `local/.env`, if you made one, with it.

**Back up** from where you run Foundry: the repository's root, or `local/` for a `setup.sh` install that must run from there (above). `docker compose down` stops everything first, giving a load or question in flight up to two minutes to finish or be handed back, and the archives go into a folder only you can read. The block stops at the first step that fails, and the stack stays stopped until it runs to the end:

```sh
backup=~/foundry-backup-$(date +%F-%H%M)
(
  set -eu -o pipefail
  mkdir -m 700 "$backup"
  docker compose config --images | sort -u > "$backup/images.txt"
  docker compose down
  for v in mysql storage helix work secrets; do
    docker volume inspect "helix-foundry_$v" > /dev/null
    docker run --rm -v "helix-foundry_$v:/volume:ro" alpine:3.22 tar -czf - -C /volume . > "$backup/$v.tar.gz"
    gzip -t "$backup/$v.tar.gz"
  done
  docker compose up -d --wait
)
```

**Restore** onto the images the backup lists: the same release of this repository, with the same `local/.env`, run from the same place. If you keep `secrets.tar.gz` apart or encrypted, put it back in the backup's folder, decrypted, first. Then check the backup. This changes nothing, and prints `backup ok` only when the images match and every archive is whole:

```sh
backup=~/foundry-backup-2026-11-02-1413
(
  set -eu -o pipefail
  docker compose config --images | sort -u | diff - "$backup/images.txt"
  for v in mysql storage helix work secrets; do gzip -t "$backup/$v.tar.gz"; done
  echo backup ok
)
```

A backup taken before these images were pinned by digest lists them by tag alone: a `diff` whose only difference is `@sha256:…` on the same tags is expected, and the images are the same.

Every volume goes back under its own name before the stack first starts, so on a machine with an install, `docker compose down -v` deletes that first, once the check passes. Then restore, in the same shell (it reads `$backup`); it stops at the first step that fails. A start before the restore writes new secrets and an empty store: `docker compose down -v`, and restore again.

```sh
(
  set -eu -o pipefail
  docker compose create
  for v in mysql storage helix work secrets; do
    docker run --rm -i -v "helix-foundry_$v:/volume" alpine:3.22 tar -xzf - -C /volume < "$backup/$v.tar.gz"
  done
  docker compose up -d --wait
)
```

**Check it**, after a restore and in a rehearsal on another machine now and then:

- `docker compose logs init-secrets` says `kept` for each of the four secrets, and `wrote` none.
- The site opens on your workspaces, with their connections, documents and ontologies. Sync a connection: it syncs only if the restored connector key opens its credential.
- A document opens, and the Explorer shows what each ontology loaded.

**Upgrades.** Back up before you upgrade (a new release, or another `FOUNDRY_*IMAGE`): its first start migrates the store, and migrations only go forward, so the release before must not run on it again. Restore a backup only onto the images it lists, then upgrade again if you need to. A release whose engine writes the graph differently reloads each ontology's current load at its first start, in the background, at no model cost (each document's saved reading is replayed); until a reload ends, its ontology reads the load it replaces. A reload held back by another job runs once that job ends, and one that fails is tried again, up to three times. If a filter misses after one, load the ontology again.

## Usage analytics

The site tells Helix, anonymously, how Foundry is used, so we know what to fix: which pages are opened (their paths, with every id taken out) and the steps people take, such as an ontology generated, a load ready, a question answered, or why one failed, as fixed words. It sends nothing of what Foundry holds: no data, documents, questions, answers, names or emails, and no recording of the screen. Your browser hands it to the site, which sends it on to Databuddy (databuddy.cc); no script of theirs runs in your browser.

The bundled HelixDB tells Helix how its queries run: each query's shape with every value taken out, how long it took and whether it failed, marked as Foundry's. It sends no data, parameters or results.

To turn both off, set `FOUNDRY_TELEMETRY=off` (or `DO_NOT_TRACK=1`) in `local/.env` and run `docker compose up -d`. A browser with Do Not Track or Global Privacy Control on sends nothing from the site either way.

## Email

Foundry sends no email until you give it an SMTP server. Then it emails you only what you asked for: that an ontology's first draft is loaded and ready to ask (or waits on its agent's questions), and what an agent's email step found, or that the agent paused. It never sends Helix's own follow-ups or reminders, and its emails are signed Foundry. Nothing goes to Helix.

Set these in `local/.env` and run `docker compose up -d`:

```sh
FOUNDRY_SMTP_HOST=smtp.example.com
FOUNDRY_SMTP_USERNAME=foundry@example.com
FOUNDRY_SMTP_PASSWORD=your-app-password
FOUNDRY_SMTP_FROM="Foundry <foundry@example.com>"
FOUNDRY_SMTP_TO=you@example.com
```

- **`FOUNDRY_SMTP_TO`** is required: this install's owner has no email address of its own (Foundry calls it `owner@localhost`). Every email goes there.
- **`FOUNDRY_SMTP_TLS`** is `starttls` (the default, port 587), `tls` (TLS from the first byte, port 465) or `none`. Foundry refuses a server that doesn't offer STARTTLS rather than send in the clear, and checks its certificate. `none` is for a relay you trust on your own network (port 25), and takes no username or password. `FOUNDRY_SMTP_PORT` sets another port.
- **The password** never reaches Foundry's environment: the first service writes it into the `secrets` volume (`smtp-password`), replaces it when you change it (`docker compose up -d` runs it again; Foundry reads the file at every send, so it uses the new one without a restart), and keeps it when you remove the line. Use an app password where your provider has them (Gmail, Microsoft 365, Fastmail).

Foundry won't start with a setting it can't use (a sender or address that isn't one, a username without a password, a password over `none`), and says why in `docker compose logs foundry`. As it starts it checks it can sign in to the server and logs whether it could; it starts either way. Links in the emails open this install's site, `http://localhost:3000`, so they work on this computer. To turn email off, unset `FOUNDRY_SMTP_HOST`.

## Slack (through Helix)

Founder answers in Slack through Helix's own Slack app, Helix Foundry. Slack can't reach a computer behind your router, so Helix holds the app's install and relays between Slack and this install. It needs a Helix account that owns or administers a Helix workspace, and `foundry` 0.1.5 and `foundry-site` 0.1.6 or newer. It is off until you link: unlinked, Foundry only checks its own database for a link, and nothing reaches Helix. `FOUNDRY_TELEMETRY` doesn't control it.

1. **Link.** Connectors › Slack, **Link to Helix**, opens Helix's site, where you sign in and link this install, by this machine's name, to a workspace you own or administer. Helix sends the link back to this computer only, at `http://localhost:3000/settings/slack`.
2. **Add to Slack.** Slack's page adds the app to a Slack workspace; Helix finishes it and sends you back here. Each of this install's workspaces can have its own Slack workspace.
3. **Your Slack account.** Message the bot from the Slack account that added it: it answers with a link that opens on this computer, and **Link** there makes that account yours. The bot answers it as you, the owner.
4. **Other people.** Anyone else who messages the bot is told once that you haven't let them use it, and shows under Connectors › Slack, where **Allow** lets them read and ask, as you, without changing anything, and **Remove** takes it back.

Links in the bot's answers open this install's site, so they work on this computer only. Guests, people from other organisations and channels shared with them are refused, as on Helix. Slack-born threads are deleted 30 days after their last message.

**What leaves this machine once linked:** this machine's name; the bot's replies, which are built from your data and the questions people ask it; and the Slack calls they need (posting and updating messages, looking up who wrote), through Helix to Slack. Each call names the Slack workspace and channel. While linked, this install keeps a request open to Helix for new messages, renewed every 20 seconds or so.

**What Helix keeps:** the link (this machine's name, the Helix account that linked it, when this install last called and from which address), the Slack install and its bot token, which never reach this machine, the Slack ids of the channels and people it relayed in the last 30 days (the only ones this install may name), and daily counts. It keeps what people send the bot only until this install takes it, at most 10 minutes: while this install is offline, they are told so, and a message it never takes is dropped, saying it wasn't delivered. A Slack data connection through the app isn't offered yet; once it is, Helix holds your channels' new messages until this install takes them, at most 24 hours, and passes its history reads to Slack.

**What Helix can do:** Helix's relay vouches for who clicked in Slack: a linked install runs what your Slack account approves through it. Turn off **Approve changes from Slack** in Connectors › Slack to make the relay read and ask only: Founder's cards then run only in Foundry, and your own turns in Slack only read and ask too.

**Unlink** in Connectors › Slack: Helix revokes the link and removes the app from those Slack workspaces, and this install forgets its token. An owner or admin of the Helix workspace can do the same from Helix's Connectors › Slack (**Revoke**). To turn Slack off altogether, add `HELIX_FOUNDRY__SLACK__ENABLED: "false"` to foundry's `environment` in `local/compose.yaml` and run `docker compose up -d`.

## Starring on GitHub

After a few questions, the site asks once whether you'd like to star helixdb/helix-foundry. If the shell that ran `docker compose up` has `GH_TOKEN` or `GITHUB_TOKEN`, Compose passes it to the site, which uses it only to check and add that star when you click Star on GitHub. Without one, the button opens the repository on GitHub.

## Connecting databases

Foundry connects from inside Docker: a database on this machine is `host.docker.internal`. Private addresses are allowed.

## Start a sync from your own pipeline

When another job publishes into a database Foundry reads, sync after the publication commits instead of on a clock: a scheduled sync can start before it ends and read the previous state, which an ontology that refreshes by itself (`autoRefresh`) then loads. With the owner token loaded as in [Connect your agent](#connect-your-agent), and the IDs from `GET /v1/workspaces` and `GET /v1/workspaces/WORKSPACE_ID/foundry/connectors`, turn the connection's automatic syncs off once:

```sh
curl --fail-with-body -X PATCH http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/connectors/CONNECTOR_ID \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"syncEverySeconds":"-1"}'
```

Its `schedule.everySeconds` then reads `-1` (`0` returns to the default interval). Give the publisher a key of its own that may sync this connection and nothing else: create a [scoped credential](#scoped-credentials-for-agents), then grant it the connection with its Syncs permission:

```sh
curl --fail-with-body -X PUT http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/access/grants \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"principal":{"kind":"KIND_SERVICE_CREDENTIAL","id":"CREDENTIAL_ID"},"targets":[{"kind":"KIND_CONNECTOR","connectorId":"CONNECTOR_ID"}],"workflows":false,"syncs":true}'
```

Then make this the publisher's last step, with that key's token in `FOUNDRY_SYNC_TOKEN`, run only once its transaction has committed (a systemd `OnSuccess=` unit, a CI job's next step). `followUp` is never refused while a sync is queued or running: it answers the one sync that reads the database after the request, which is a new sync when none is live, the live sync while it has not started reading, or else a follow-up that is queued once the live sync ends, however it ends, and that every later request shares. The step waits for that sync to end:

```sh
api=http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry
auth="Authorization: Bearer $FOUNDRY_SYNC_TOKEN"
sync=$(curl --fail-with-body -sS -X POST "$api/connectors/CONNECTOR_ID:sync" \
  -H "$auth" -H 'Content-Type: application/json' -d '{"full":true,"followUp":true}' | jq -r .sync.id)
while :; do
  status=$(curl -fsS "$api/connector-syncs/$sync" -H "$auth" | jq -r .sync.status)
  case $status in
    CONNECTOR_SYNC_STATUS_SUCCEEDED) break ;;
    CONNECTOR_SYNC_STATUS_FAILED) echo "sync $sync failed" >&2; exit 1 ;;
  esac
  sleep 5
done
```

A sync whose attempt failed stays `CONNECTOR_SYNC_STATUS_QUEUED` and retries by itself (its `attempts`, `error` and `nextAttemptAt` say why and when); `FAILED` is final. `"full":true` reads every table in full; without it, a sync reads only what changed where the connection can tell. Without `followUp`, a request while a sync is queued or running is refused with 409 (`ALREADY_EXISTS`). The key may start a sync of a connection its grants hold in full (a `KIND_CONNECTOR` or `KIND_WORKSPACE` target, on a connection that doesn't limit its items to their readers, as Slack does) and read that connection's syncs; any other connection's sync is 404, and the list of syncs is refused. The owner token may do the same without a key.

### Watch syncs without starting any

A key that only reports on syncs, such as a monitor's, takes the Sync status permission in place of Syncs. Turn it on in Settings › Access, in the key's Sources, or send `"syncStatus":true` with its grants:

```sh
curl --fail-with-body -X PUT http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/access/grants \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"principal":{"kind":"KIND_SERVICE_CREDENTIAL","id":"CREDENTIAL_ID"},"targets":[{"kind":"KIND_CONNECTOR","connectorId":"CONNECTOR_ID"}],"workflows":false,"syncStatus":true}'
```

With its own token the key then lists the connections its grants hold in full (as for Syncs), each with its name, kind and newest sync, and reads their syncs: status, times, rows, what changed in each table and why one failed, in the words the connection's page shows, which may name the table, folder or schema at fault.

```sh
curl --fail-with-body "http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/connectors" -H "Authorization: Bearer $FOUNDRY_STATUS_TOKEN"
curl --fail-with-body "http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/connectors/CONNECTOR_ID/syncs?limit=20" -H "Authorization: Bearer $FOUNDRY_STATUS_TOKEN"
```

It never sees a connection's settings, credential or account, or who asked for a sync, and starting, cancelling or changing anything is refused with 403. Any other connection is 404. A save without `syncStatus` or `syncs` leaves that permission as it is.

## Delete a workspace

A workspace made to try a connector can be deleted with what it connected, leaving the install's other workspaces as they are. Only the owner token deletes one; an agent's key is refused with 403, whichever workspace it belongs to. With the owner token loaded as in [Connect your agent](#connect-your-agent), and the ID from `GET /v1/workspaces`:

```sh
curl --fail-with-body -X DELETE http://localhost:8081/v1/workspaces/WORKSPACE_ID \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN"
```

It answers the workspace with `"status":"RESOURCE_STATUS_DELETED"`. From then on the workspace is gone from every list and page, every call that names it is refused with 403 (its connectors' syncs too), and its agents' keys sign in no more. Its connectors are deleted with their tables and the documents their syncs wrote, whose files the sync worker removes from the store; its agents are paused, its own AI keys and public dashboard links dropped, and its Slack ended (the Helix Foundry app added through Helix answers for it no more, and its link to Helix is revoked: unlink it in Connectors › Slack first to tell Helix too). Its projects and databases are deleted with it. Its slug, and its databases' slugs, are free for new ones. Nothing else is deleted: documents uploaded to it stay in the store, out of reach.

The delete is refused (400, `FAILED_PRECONDITION`, saying why) and changes nothing while:

- the workspace has ontologies: delete each first (its page's Delete, or `DELETE /v1/workspaces/WORKSPACE_ID/foundry/ontologies/ONTOLOGY_ID`), which deletes what its loads wrote to the database, then delete the workspace once that is done (it is refused until then, and each refusal tries again what failed of those deletes);
- a sync of one of its connectors is queued or running: delete it again once the sync ends.

A sync that started just as the delete began is waited for a few seconds; if it is still running the call answers 409 (`ABORTED`), the workspace stays out of the lists, every call that names it is refused and none of its connectors syncs again, and the same request finishes the delete once the sync ends. A delete refused once it had begun (an ontology made just as it began) leaves the workspace as it was, so the ontology can be deleted first. A team install has one workspace and refuses the call.

## Hold an ontology's refreshes

An ontology refreshes by itself (`autoRefresh`, on by default): when a sync changes a table its current load reads, it loads the current version again. To change a connection without that reaching the current load (say, drop a table and generate a version that no longer maps it), turn one ontology's refresh off first, with the owner token loaded as in [Connect your agent](#connect-your-agent) and the IDs from `GET /v1/workspaces` and `GET /v1/workspaces/WORKSPACE_ID/foundry/ontologies`:

```sh
curl --fail-with-body -X PATCH http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/ontologies/ONTOLOGY_ID \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"autoRefresh":false}'
```

Its `autoRefresh` then reads `false` and a refresh it owed is forgotten (`refreshDueAt` is unset); later syncs owe it none, while other ontologies refresh as before. A refresh already queued or running still runs: once due, a refresh is queued within moments of the sync that owed it, so turn refresh off before the sync. To stop one that is still being written, cancel its load (the Loads page's Cancel load, or the call below with its id from `GET .../loads`): what it wrote is deleted and the current load keeps serving. Loads you start yourself still run, and so does the one full reload a release may owe every current load at its first start. `{"autoRefresh":true}` turns it back on: the next sync that changes a table it reads owes a refresh again. An agent's key may not change it.

```sh
curl --fail-with-body -X POST http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/ontologies/ONTOLOGY_ID/loads/LOAD_ID:cancel \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN"
```

## Ports

The site must stay on `http://localhost:3000` and the store on `http://localhost:8333`: the site refuses any other host, and documents upload to the address Foundry signs. To move them, edit `local/compose.yaml`:

- **The site:** the host side of its port, `FOUNDRY_ORIGIN`, `HELIX_LOCAL__SITE_ORIGIN` under foundry's `environment` (the links agents are given start there), and the store's `-s3.allowedOrigins`, which lets the site's page upload.
- **The store:** the `pod`'s port, the store's `-s3.port` and its health check's `nc -z 127.0.0.1 <port>`, and `HELIX_LOCAL__S3__ENDPOINT: http://localhost:<port>` under foundry's `environment` (its config is in the image; `HELIX_*` variables override it).

Foundry's MCP, HTTP Ask and the Assistant's helper reach it on `127.0.0.1:8081`, published by default. If `docker compose up` fails because 8081 is taken here (`port is already allocated`, `address already in use`), set `FOUNDRY_MCP_PORT` in `local/.env` to a free port and run it again: the helper's pair command then names that port, and an agent's setup takes it in place of 8081.

## Connect your agent

These need `foundry` 0.1.2 and `foundry-site` 0.1.3 or newer, the images `docker compose up` pulls: older ones have no MCP and no **Set up with your agent**. `docker compose exec -T foundry curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8081/mcp` prints 401 where the MCP is served, and 404 where it isn't: don't run an image that prints 404 with this compose file, which publishes that port, where such an image serves its probes and metrics without a token.

Foundry's MCP and HTTP Ask are published on this computer's loopback, `127.0.0.1:8081`, and nowhere else. If 8081 is taken here, set `FOUNDRY_MCP_PORT` in `local/.env` to a free port before `docker compose up -d --wait`, and use that port wherever an agent's setup or this page says 8081: the site's prompt names 8081, fixed when its image is built, and says this too.

The local MCP is `http://localhost:8081/mcp`. It and HTTP Ask answer only for `localhost`, `127.0.0.1`, `::1`, `host.docker.internal` and the host of `HELIX_LOCAL__SITE_ORIGIN`. It supports Foundry end to end: discovery, connectors, documents, ontology generation and revision, loading, graph reads and Ask. API sources and cloud administration are unavailable locally. The site’s **Set up with your agent** prompt carries your workspace and current setup into the agent.

Use the install’s owner token as a bearer, kept in the client’s own MCP settings, so a new terminal, a restart of the client or a reboot keeps the connection. Run these once, from the repository root; each reads the token from Foundry’s secrets volume without printing it. Then restart the client.

**Claude Code** (every project, in `~/.claude.json`):

```sh
claude mcp add --scope user --transport http foundry http://localhost:8081/mcp \
  --header "Authorization: Bearer $(docker compose exec -T foundry cat /secrets/site-token)"
```

**Codex** (`~/.codex/config.toml`):

```sh
cat >> ~/.codex/config.toml <<EOF

[mcp_servers.foundry]
url = "http://localhost:8081/mcp"
http_headers = { Authorization = "Bearer $(docker compose exec -T foundry cat /secrets/site-token)" }
EOF
```

**Claude Desktop** reaches a local MCP through a bridge (its Connectors can't reach this computer’s loopback). Copy the token (`docker compose exec -T foundry cat /secrets/site-token | pbcopy` on a Mac), then add this to `claude_desktop_config.json` (Settings › Developer › Edit Config), pasting the token after `Bearer `:

```json
{
  "mcpServers": {
    "foundry": {
      "command": "npx",
      "args": [
        "-y",
        "mcp-remote",
        "http://localhost:8081/mcp",
        "--header",
        "Authorization:${FOUNDRY_AUTH}"
      ],
      "env": { "FOUNDRY_AUTH": "Bearer <token>" }
    }
  }
}
```

The token is then stored in that client’s config file, in plain text, and acts as the owner of every local workspace: keep it out of prompts, shared dotfiles and browser code, and give an agent that needs less a [scoped credential](#scoped-credentials-for-agents) instead. It lasts as long as the install’s `secrets` volume. No OAuth sign-in is required. The API port is published only on loopback; tools run on this computer.

Changes use `helix_foundry_prepare_operation` followed by `helix_foundry_execute_operation` after confirmation. The confirmation lasts five minutes, binds the exact operation and payload, and can be consumed once: one that has expired or doesn't match fails with `failed_precondition`, so prepare it again. After a lost response or an already-consumed confirmation, read the current state before retrying: token consumption does not prove the operation finished.

## Scoped credentials for agents

Use a service credential instead of the owner token when an agent should read only selected document sets. Each credential belongs to one workspace, starts with no source grants, and never gets raw database access or permission to change the install, except to start syncs of the connections it holds in full once its Syncs permission is on (`"syncs":true` with its grants; see [Start a sync from your own pipeline](#start-a-sync-from-your-own-pipeline)), or only to read how they went with Sync status ([Watch syncs without starting any](#watch-syncs-without-starting-any)). Both MCP and HTTP Ask accept it as a bearer. The owner token remains unrestricted.

Load the owner token into this shell, without printing it, then create a credential through the local REST API:

```sh
export FOUNDRY_LOCAL_TOKEN="$(docker compose exec -T foundry cat /secrets/site-token)"
curl --fail-with-body http://localhost:8081/v1/workspaces/WORKSPACE_ID/service-credentials \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"Read-only agent"}'
```

The response contains `credential.id` and `token`. Save the token in the agent's environment: it is returned only once. You may include an optional future RFC 3339 `expiresAt` in the request. Do not send database or project grants; local credentials use Foundry source grants instead.

Grant the chosen document sets using the owner's bearer and the credential's ID:

```sh
curl --fail-with-body -X PUT http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/access/grants \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"principal":{"kind":"KIND_SERVICE_CREDENTIAL","id":"CREDENTIAL_ID"},"targets":[{"kind":"KIND_DOCUMENT_SET","documentSetId":"DOCUMENT_SET_ID"}],"workflows":false}'
```

This replaces the credential's source grants; list every set it should retain. To give it one part of a split ontology instead, send that ontology's subgraphs: it then reads what each subgraph reads in the version of the ontology's current load, following the load as it changes. Adding one needs splitting on (`HELIX_FOUNDRY__ONTOLOGY__SPLIT_SUBGRAPHS=true` in the `foundry` service's environment, which `local/compose.yaml` doesn't set); grants already held keep working with it off. `GET /v1/workspaces/WORKSPACE_ID/foundry/access` lists each grant's `state`:

```sh
curl --fail-with-body -X PUT http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/access/grants \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"principal":{"kind":"KIND_SERVICE_CREDENTIAL","id":"CREDENTIAL_ID"},"subgraphGrants":{"refs":[{"ontologyId":"ONTOLOGY_ID","subgraph":"billing"}]},"workflows":false}'
```

To keep a credential to chosen ontologies whatever its sources give, limit it to them in Settings › Access (its Sources, under Permissions), or send `ontologyLimit` with its grants:

```sh
curl --fail-with-body -X PUT http://localhost:8081/v1/workspaces/WORKSPACE_ID/foundry/access/grants \
  -H "Authorization: Bearer $FOUNDRY_LOCAL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"principal":{"kind":"KIND_SERVICE_CREDENTIAL","id":"CREDENTIAL_ID"},"targets":[{"kind":"KIND_WORKSPACE"}],"ontologyLimit":{"only":{"ontologyIds":["ONTOLOGY_ID"]}},"workflows":false}'
```

The limit only takes away: the credential reads the ontologies it names that its sources also give, and any other answers 404 as if it didn't exist, over MCP and HTTP alike. An ontology made later isn't in it, and once every ontology it names is deleted the credential reads none. A save without `ontologyLimit` leaves it as it is, and `"ontologyLimit":{"none":{}}` lifts it.

A save without `subgraphGrants` leaves them as they are; `"subgraphGrants":{"refs":[]}` removes them. A table two subgraphs write is read only with both. Set `workflows:false` for a read-and-ask-only agent; otherwise the workspace's Usage default applies (on for a new credential). A `KIND_WORKSPACE` target grants all sources in this workspace, including future ones. Source restrictions apply to graph reads, questions and document text, including reads by a known document ID. Ontology reads require a current load that the grants cover; restricted credentials cannot browse the owner's workspaces or create or upload documents. Listing ontologies (`helix_foundry_list_ontologies`, `GET /v1/ontologies`) gives such a credential no `documents` count, even when its grants cover the whole load: absent means unknown, not none. Where it is given, it counts the documents in the sets the ontology's version reads, not those a load extracted.

List credentials with `GET /v1/workspaces/WORKSPACE_ID/service-credentials`. Revoke one with `DELETE /v1/workspaces/WORKSPACE_ID/service-credentials/CREDENTIAL_ID`, using the owner's bearer. Revocation, expiration and source-grant changes are checked on subsequent calls; removing every grant does not restore owner access. No restart is needed.

## Reach the MCP from another container only

To let an agent in another container on this machine call the MCP without reaching the site, the store or anything else of Foundry's, put a small proxy between them. Foundry's MCP answers only for the names above, so a container calling `pod:8081/mcp` is refused, and joining the `pod`'s network would also reach the store on 8333. The proxy forwards `/mcp` alone to the `pod`, as `localhost`, and answers 404 to everything else; the agent's network holds only the proxy. Bearers pass through unchanged, so the agent still needs one: give it a [scoped credential](#scoped-credentials-for-agents) rather than the owner token.

Add a `compose.override.yaml` at the repository's root (Compose reads it beside `compose.yaml`, so run `docker compose` from the root; it needs Compose 2.23.1 or newer for `configs.content`):

```yaml
services:
  mcp-proxy:
    image: caddy:2-alpine
    configs: [{ source: mcp-proxy, target: /etc/caddy/Caddyfile }]
    networks: [default, foundry-mcp]
    depends_on:
      foundry: { condition: service_healthy }
    restart: unless-stopped

networks:
  # The agent's side: no route out, and nothing on it but the proxy.
  foundry-mcp:
    name: foundry-mcp
    internal: true

configs:
  mcp-proxy:
    content: |
      :8081 {
        handle /mcp {
          reverse_proxy pod:8081 {
            header_up Host localhost
          }
        }
        handle {
          respond 404
        }
      }
```

Then `docker compose up -d --wait`. In the agent's own compose project, join it to that network and point it at the proxy:

```yaml
services:
  agent:
    image: your-agent
    environment:
      FOUNDRY_MCP_URL: http://mcp-proxy:8081/mcp
      FOUNDRY_TOKEN: ${FOUNDRY_TOKEN} # a scoped credential
    networks: [foundry-mcp]

networks:
  foundry-mcp:
    external: true
```

An internal network has no route out: if the agent needs one (to reach its model, say), give it a second network of its own, never one Foundry's services are on. The MCP refuses a request whose `Origin` header names another host, as a browser's would; MCP clients outside a browser send none.

## The Assistant on your Claude or ChatGPT subscription

Foundry's Assistant runs on the install's AI provider. It can instead run on the Claude Code or Codex you're signed in to on this computer, counting against your own Claude or ChatGPT plan's limits instead of the install's provider: a small helper, outside Docker (your CLIs' logins are this computer's), takes each turn and drives your own `claude` or `codex app-server`, with a token for that turn alone.

1. In Foundry, Settings › AI models, choose your Claude subscription or your ChatGPT subscription (Codex). Codex runs with your own Codex setup (its MCP servers and plugins), so choosing it the first time says what it runs with, and you confirm that once. The choice applies once the page sees a helper running that CLI, on its first hello (this browser keeps the choice if you leave the page; come back to it to apply it); until then new threads run on the install's provider. Pair a helper shows a one-time code, good for ten minutes, and the command that pairs a helper with it:

   ```sh
   npx -y @helixdb/foundry-agent-host@0.1.1 pair hxp_…
   ```

   Run it here, with Node 24 and Claude Code (`claude`, then `/login`) or Codex 0.169.0 or later (`codex login`, with ChatGPT) installed and signed in. The helper keeps its token in `~/.config/helix-foundry/agent-host.json`, readable by you alone; Foundry keeps only its hash.

2. `npx -y @helixdb/foundry-agent-host@0.1.1 install` keeps it running, now and at every login (a launchd agent on macOS, a systemd user unit on Linux), or `… run` runs it in a terminal. `… doctor` says what stands in the way.
3. New threads of that workspace run on that CLI from then on; a thread keeps where it started while its helper runs. While no helper has called Foundry for 30 seconds, or its Codex is older than 0.169.0, the Assistant says so instead of sending, and offers to run new threads on the install's provider in one click: once they do, a thread whose helper isn't running goes on there too, from its next message, and leaves its CLI session behind.

Claude Code can call nothing but Foundry's tools. Codex runs with your own setup, its shell, sub-agents, web search and image viewer off, read-only, and the helper declines every command or file change it asks for, and any tool call of your servers that asks for approval; one that doesn't ask can run. A managed Codex configuration that turns any of that back on stops its turns. [The helper's README](../agent-host/README.md#codex) says exactly what holds, and how it was tested.

The helper reaches Foundry at `http://127.0.0.1:8081`, or the port `FOUNDRY_MCP_PORT` sets, which the pair command Foundry shows names (`--foundry`). Revoke it in Settings › AI models: its token, and those of the turns it runs, stop at once, and it deletes the sessions it kept.

Each CLI keeps a thread's session on this computer (Claude Code under `~/.claude/projects/`, Codex in its `CODEX_HOME`), and it holds what Foundry's tools answered in that thread: graph reads, document text, reviews. The helper deletes a thread's sessions once the thread is deleted in Foundry (it asks as it starts, then hourly), and every one when it is revoked. Your plan's terms decide whether you may use your subscription this way.

## Ask over HTTP

Use `POST http://localhost:8081/v1/ontologies/<ontology-id>/ask` with the same bearer, `Content-Type: application/json`, an `Idempotency-Key` of at most 64 bytes of UTF-8, compared exactly, and `{"question":"What is in the data?"}`. The ontology must have a ready or partial current load and an AI provider configured.

A request waits up to 25 seconds. A terminal question returns 200; a pending question returns 202 and a relative `Location`. GET that location with the same bearer until `done` is true. Inspect `status`, including `cannot_answer`, `failed` and `cancelled`. Reuse the idempotency key after a lost POST response; it returns the original question and load. Disconnecting stops the wait, not the durable question.

Answers and citations use the same compact result as MCP, without query output rows; an integer past 2^53 comes as a string of its digits, which JSON numbers would round. GET the question with `?include_outputs=true` for the rows its answer's visuals showed, as recorded when it was answered (`visual_outputs`, up to 512 KiB). Posting a query of the answer to `/reads` again is a fresh read of the load as it is now, which later writes to that load (a sync applied in place, a document's extract) may have changed.

A citation of a table row (`target.row`) names the row by its `source`, `mapping` and `row_key`, not its values. Its `evidence_id` is the step that showed the row, and `queries` lists only typed queries, so it may not have that id. To see what the row set, read the entity it is about, which the answer's entity citations usually name, on the question's `load_id`. POST to `/reads`, or give `helix_foundry_read_graph` the same `load_id` and `reads`:

```json
{
  "load_id": "<the question's load_id>",
  "reads": [
    {
      "evidence": {
        "entity": { "type": "Receipt", "key": "TEST-1" },
        "prop": "gross_amount",
        "limit": 100
      }
    },
    {
      "query": {
        "start": { "type": "Receipt", "keys": ["TEST-1"] },
        "return": {
          "rows": { "columns": [{ "at": 0, "prop": "gross_amount" }] }
        }
      }
    }
  ]
}
```

The first lists the rows that set the property, then the document quotes that state it: the cited row is the one with the same `source`, `mapping` and `row_key`. The second gives the property's value in the load, which another of those rows may have set. Name the entity by its key's plain value, as here, or by the `id` a citation gives it (`"id"` in the first, `"ids"` in the second). For a row cited for a link, read `{"evidence": {"fact": {"link", "subject", "object"}}}`. A People enrichment row is cited with an empty `row_key`. Both reads show the load as it is now. A credential on source grants reads only the rows it holds, and only of the ontology's current load: once another load is current, it can't look the row up in the question's.

See [the HTTP contract](../contract/foundry-integration.openapi.json) and [the Python tool example](../examples/ask_tool.py). Hosted, only the development stamp serves these routes for now, on `https://mcp.dev.helix-db.com`, with an existing service credential granted query-read access to the ontology’s project; `https://mcp.helix-db.com` doesn't serve them yet.
