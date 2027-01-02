<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/assets/logo-dark.svg">
    <img src=".github/assets/logo-light.svg" alt="Helix Foundry" width="320">
  </picture>
</h1>

<p align="center">
  <strong>Your company's data, connected into one ontology.</strong>
</p>

<p align="center">
  <a href="https://foundry.helix-db.com/login?return_to=%2Fontology%2Fsample&utm_source=github&utm_medium=readme&utm_campaign=nav">Try it on Helix Cloud</a> ·
  <a href="https://docs.helix-db.com/foundry">Docs</a> ·
  <a href="#run-it-on-your-computer">Run it on your computer</a> ·
  <a href="LICENSE">Apache 2.0</a>
</p>

Connect your databases, tools and documents, let an agent draft an ontology over them, and load it into [HelixDB](https://docs.helix-db.com) as one connected graph. Explore it, follow every value back to the row or quote it came from, and ask questions with cited answers. Use it hosted at [foundry.helix-db.com](https://foundry.helix-db.com/login?utm_source=github&utm_medium=readme&utm_campaign=intro), or run it on your own computer with one command.

<p align="center">
  <a href="https://foundry.helix-db.com/login?return_to=%2Fontology%2Fsample&utm_source=github&utm_medium=readme&utm_campaign=button"><img src="https://img.shields.io/badge/Try_it_on_Helix_Cloud-no_install-FF5C01?style=for-the-badge" alt="Try it on Helix Cloud, no install"></a>
</p>

<p align="center"><sub>Opens a sample company's data, ontology and Analyst, free. Connect your own when you're ready.</sub></p>

<p align="center">
  <img src=".github/assets/explorer.png" width="800" alt="The Helix Foundry Explorer: customers, invoices and contracts as one connected graph, with the selected customer's properties and relationships beside it">
</p>

## What it's for

Helix Foundry is an open-source AI knowledge graph builder. It turns a company's databases, SaaS tools and documents into one ontology that people and AI agents can query, with every fact traced back to where it came from.

- **A company brain for AI agents.** Agents work off the same connected graph your team explores, through the Helix MCP or the Analyst, instead of searching each tool on its own.
- **An open-source alternative to Palantir Foundry's ontology.** Build an ontology over your own data and run it on Helix Cloud or on your own computer, under Apache 2.0.
- **A self-hosted knowledge graph with access control.** Role-based access control (RBAC) and directory sync on Helix Cloud, in your own cloud and on-prem, and a fact in the ontology is only visible to people who can see the source it came from. See [Access control](#access-control).
- **Your data and your model.** Run it locally with Docker and the AI provider you choose, including a local model in Ollama or LM Studio.

## Get started with your coding agent

**On Helix Cloud.** Paste this into Claude Code, Codex, Cursor or any agent that can run commands:

```text
Set up Helix Foundry with me: https://foundry.new
```

The agent adds the Helix MCP, signs you up through it if you don't have an account yet, and builds your first ontology with you. You never need the Helix dashboard: the agent sends you a link only to sign in or to enter a password or key.

**On your computer.** With [Docker](https://docs.docker.com/get-started/get-docker/) running, paste this into your agent:

```text
Set up Helix Foundry on this computer.

Clone https://github.com/helixdb/helix-foundry.git (or use the copy I
already have), then follow its README.md and local/README.md to start it
with Docker Compose and check that it is up. Ask me before deleting data,
removing Docker volumes or stopping anything that is already running.
When it is ready, give me the URL and tell me what to do next.
```

Approve its `git` and `docker` commands one at a time rather than all `docker` commands up front. You enter API keys and database passwords in Foundry, in your browser: your agent never needs them.

## Run it on your computer

You need Docker with Compose v2, ports 3000 and 8333 free, and room for a few GB of images on the first start. Rather not install anything? [Helix Cloud](https://foundry.helix-db.com/login?return_to=%2Fontology%2Fsample&utm_source=github&utm_medium=readme&utm_campaign=local) runs the same build, with a sample company to try first.

```sh
git clone https://github.com/helixdb/helix-foundry.git
cd helix-foundry
docker compose up -d --wait
```

Open **http://localhost:3000**. Foundry creates **My workspace** for you. No sign-in is required. It is free, with no usage limits: you bring the machine and the model key.

**AI:** Foundry uses the `ANTHROPIC_API_KEY` or `OPENAI_API_KEY` of the shell that ran `docker compose up`, else a local model in Ollama or LM Studio (`docker compose --profile ollama up -d` runs Ollama beside Foundry). Open **Settings › AI models** to see the selected provider or choose another. Until there is one, drafting, uploading documents and asking wait for it.

See the [local setup guide](local/README.md) for what runs, where data lives, AI providers, ports and connecting to databases on your computer.

**What you do next**

1. No data to hand? Under Get started’s two cards, click **Or look around a sample company first**: Acme Corp, a made-up software company, as a PostgreSQL database (customers, subscriptions, invoices, support tickets, usage) and documents (contracts, call notes, an incident report). It walks you through the data, the goal, a ready-made ontology, its load and a question, in about a minute, once Foundry has an AI provider.
2. Otherwise, connect your data or upload documents, say what you want to know, and let the ontology agent draft the ontology.
3. Review the draft, make it current and load it into HelixDB.
4. Explore the graph and its records, or ask the **Analyst**.

<p align="center">
  <img src=".github/assets/analyst.png" width="800" alt="The Analyst answering a question about a customer contract, with a chart of the largest invoices and numbered sources for every claim">
</p>

## What you get

- **Connectors** for PostgreSQL, MySQL, SQL Server, Oracle, SAP HANA, MongoDB, Snowflake, BigQuery, Amazon Redshift, Databricks, ClickHouse, Convex, [REST API](docs/rest-connector.md), Amazon S3, Stripe, PayPal, Mollie, PostHog, WorkOS, GitHub, Linear, Granola, Cal.com, Slack, Notion, Google Workspace, Databuddy, Attio, HubSpot, Shopify, Klaviyo, Meta Ads, Google Ads, Microsoft Ads, Amazon Seller Central, eBay, [Triple Whale](backend/data/connector/triple-whale.md), sevdesk, DealHub, Apollo, Salesforce, Atlassian (Jira and Confluence), Microsoft 365 (SharePoint and OneDrive) and Power BI (semantic models), documents (Markdown, text, PDF) and table files (CSV, TSV, JSON, JSON Lines, Parquet). On Helix Cloud, API sources also take records your apps and agents send, and the rows a Clay table sends from an HTTP API column. Apollo runs on your own installs; Helix Cloud offers it once Apollo confirms its terms allow a customer's own API key to be used this way (they route integrations that act for other companies to Apollo's partner program).
- **Syncs that read only what changed:** PostgreSQL and MySQL change capture where the database allows it, and incremental reads from every other connector.
- **An ontology agent** that drafts types, links, rules, and the tables and documents each comes from, from your data and your goal. You review it, edit it and make a version current.
- **Loads into HelixDB** that keep where every value came from: a table row, or a quote in a document. Values documents disagree on wait for your review.
- **The Explorer:** the graph and its records, each entity's page, and two loads compared side by side.
- **The Analyst:** questions answered from a load, with charts, the queries it ran and a source for every claim.
- **Your choice of AI:** on Helix Cloud, Helix's Claude or, on Foundry Pro, your own key; on your computer, Claude, OpenAI, Azure OpenAI, Amazon Bedrock, Cohere, Ollama, LM Studio or any OpenAI-compatible server.

## Everyday commands

Run these from the repository.

```sh
docker compose ps                         # status
docker compose logs -f site foundry       # follow logs (Ctrl+C to stop)
docker compose stop                       # stop
docker compose up -d --wait               # start again
git pull && docker compose up -d --wait   # upgrade to the latest release
```

Foundry starts again with Docker unless you stopped it. Your data lives in Compose volumes, which `docker compose down` keeps. **Never run `docker compose down -v`** unless you mean to delete everything: it removes your data and the key that seals every password and API key you gave Foundry.

## Access control

Every multi-user Foundry deployment has role-based access control (RBAC) and directory sync: Helix Cloud, your own cloud (bring your own cloud) and on-prem. The local install below is the exception: it is for one person on their own computer and has no sign-in.

- **Roles.** A workspace has owners, admins and members. Owners and admins decide who can see which data.
- **Directory sync.** Users and teams come from your identity provider, so access follows the groups you already manage instead of being re-entered by hand.
- **Grants on sources.** Owners and admins grant a member, a team or an agent's key access to the whole workspace, one connector, one table or one document set.
- **Access that follows the source.** Every fact and relationship in the ontology is traced back to the row or document it came from. A person or agent reads only the part of an ontology that their own and their teams' grants cover, so a fact grounded in a source they cannot see stays hidden from them, including from the Analyst and the Helix MCP.
- **Agents get their own keys.** An agent's key carries its own grants, so an agent sees no more than you gave it.

This is Foundry's access control. The HelixDB database underneath partitions tenants but has no per-user permissions of its own.

## Security model of the local install

The local install is for one person on their own computer. There is no sign-in, so anyone who can reach it controls it. For more than one person, with roles and access that follows each source, use Helix Cloud or deploy Foundry in your own cloud or on-prem ([Access control](#access-control)).

- The site listens on `127.0.0.1:3000` only and answers only `localhost:3000`. Never expose it through a reverse proxy, tunnel or port forward.
- The store listens on `127.0.0.1:8333`, for the uploads Foundry signs.
- The first start writes the install's secrets into the `secrets` volume; nothing is printed or written to the checkout. Every credential you enter is sealed with its connector key.
- Ollama in Docker listens on the ontology agent's loopback only, so no other container and nothing outside Docker can reach it.
- The site and the bundled HelixDB tell Helix, anonymously, how Foundry is used, and send nothing of what Foundry holds. To turn it off, set `FOUNDRY_TELEMETRY=off` (or `DO_NOT_TRACK=1`) in `local/.env`: [Usage analytics](local/README.md#usage-analytics).

## Documentation

| Document                                                | What it covers                                                                               |
| ------------------------------------------------------- | -------------------------------------------------------------------------------------------- |
| [Helix Foundry docs](https://docs.helix-db.com/foundry) | Using Foundry, hosted or on your computer                                                    |
| [local/README.md](local/README.md)                      | The local install: what runs, AI providers, Ollama, images, ports, databases on this machine |
| [AGENTS.md](AGENTS.md)                                  | The repository's guide for contributors and coding agents: layout, rules, each area          |
| [backend/README.md](backend/README.md)                  | Foundry's Go backend: build, test and run it                                                 |

## Develop

The site, the Foundry app and its same-origin API proxy (Next.js), is at the root. It needs Node 24 and pnpm.

```sh
pnpm install
pnpm dev:mock        # the hosted site against a mock API, on http://localhost:3000
pnpm dev:mock:local  # the local build against the mock
pnpm dev:mock:team   # the team build (a company's own install) against the mock
```

The mock stands in for the API and sign-in, so no account or secret is needed. Before sending a change, run `pnpm typecheck`, `pnpm lint`, `pnpm test` and `pnpm e2e` (Playwright; needs `pnpm exec playwright install chromium`). [AGENTS.md](AGENTS.md) describes the layout and the rules.

[`backend/`](backend) is Foundry's backend, the Go module `github.com/helixdb/helix-foundry/backend`: the API, the workers that sync data, draft ontologies, load them into HelixDB and answer questions, and their MySQL store. [backend/README.md](backend/README.md) says how to build, test and run it. Hosted Helix runs the same code as a library.

## License

Everything in this repository, the site and the backend, is [Apache 2.0](LICENSE), and so are Foundry's three images: `foundry-site` and `foundry`, built from it, and `ontology-agent`, the ontology agent's. HelixDB, which `local/compose.yaml` runs beside them, is [Apache 2.0](https://github.com/HelixDB/helix-db) too.
