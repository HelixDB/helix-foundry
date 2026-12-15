# Zapier listing: Helix Foundry

The copy and answers for Zapier's integration submission
([publishing requirements](https://docs.zapier.com/platform/publish/integration-publishing-requirements)).

## Basics

- **Name:** Helix Foundry
- **Description (≤140 characters):** Helix Foundry is a business knowledge graph that turns your company's data and documents into answers with sources.
- **Homepage:** https://foundry.helix-db.com
- **Logo:** 256×256 PNG of the Foundry mark, square, transparent background (from the site's brand assets).
- **Category:** AI Tools (secondary: Databases)
- **Role:** Helix (HelixDB) owns and builds this integration; the Zapier team account's admin has a helix-db.com email.
- **Audience:** Public.

## API documentation

- Foundry HTTP API and partner OAuth: https://docs.helix-db.com/foundry (the OpenAPI document is `contract/foundry-integration.openapi.json` in https://github.com/HelixDB/helix-foundry).

## What it does (help doc)

Helix Foundry connects your company's tools and documents, builds an ontology of your business from them, and answers questions about it with sources.

With Zapier you can:

- **Ask a Question:** ask an ontology a question in plain English from any Zap, such as a new deal or ticket, and use its answer in the next step.
- **Send Data to an API Source:** send records from any app (deals, tickets, form responses, notes) to a Foundry API source. The ontologies that read it take them into their graph.
- **Find Entity:** look up a customer, person or anything else the ontology knows by name, key or email.
- **New Answered Question, New Document, New Ready Load:** start Zaps when an answer is ready, when an ontology gets a new document, or when a load of new data finishes.

Connecting: a workspace owner or admin signs in to Helix, picks the workspace, approves the permissions and chooses which sources Zapier may read and write (everything by default). They can disconnect Zapier in Foundry under Settings › Connected apps.

Before sending data, make an API source in Foundry: Connectors › New connector › API source.

## Reviewer test account

- **Email:** integration-testing@zapier.com. Foundry has no password sign-in (only its sign-in providers), so the reviewer signs in with Google as that address: confirm with Zapier that the mailbox is a Google account, or invite it through a provider it can use.
- **Workspace:** "Zapier review", on the Foundry Pro plan, with the sample company (Acme Corp) loaded so questions have answers, and an API source named "Zapier".
- **Expiry:** none.
- **Role:** admin of that workspace only; no Helix staff access.

## Before submitting

- At least three people's Zaps using the integration are on and have each run successfully (Zapier checks this).
- Every trigger has had a real sample pulled, and every action and the search have run once against the review workspace.
