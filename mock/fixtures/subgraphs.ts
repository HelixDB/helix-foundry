import type { OntologyPartition } from "../../src/shared/wfe";
import { canonicalOntology } from "../../src/web/areas/ontology/subgraphs";
import { seedTenant } from "../routes/databases";
import { ACME_GENERAL } from "../routes/documents";
import { ontologyById, seedOntology } from "../routes/ontologies";
import { loadNow } from "../routes/loads";
import { moveLoadTo, ontologyVersion, seedVersions } from "../routes/ontology";
import { splitDefinition } from "../routes/ontology-revise";
import { db } from "../state";
import contractsBundle from "./agent-bundle-contracts.json";

// Partitions (a version's subgraphs and the home of every type) for the
// mock and its tests, and "Contracts by area": an Acme ontology whose
// current version is the contracts draft split in two, with a ready load
// written at the unsplit draft and moved to the split. The default reset
// seeds none of it, so every other ontology reads as it did before
// subgraphs; `{"subgraphFixture": true}` or MOCK_SUBGRAPH_FIXTURES
// (pnpm dev:mock) asks for it.

/**
 * The contracts draft (./agent-bundle-contracts.json) in two subgraphs:
 * `core` holds the customers and their contracts and exports both, and
 * `billing` holds the invoices and uses it. No relation, rule or constraint
 * is named: placement puts `co_signers` and `co_signed` in core, and
 * `contract_invoices`, `invoiced`, `under_contract` and
 * `invoice_under_contract` in billing.
 */
export const CONTRACTS_SPLIT: OntologyPartition = {
  subgraphs: {
    core: {
      description: "Customers and the contracts signed with them.",
      exports: ["Contract", "Customer"],
    },
    billing: {
      description: "The invoices customers are billed.",
      uses: ["core"],
    },
  },
  homes: {
    types: { Contract: "core", Customer: "core", Invoice: "billing" },
  },
};

/**
 * The sample company's draft (backend/sample/acme.json) in three subgraphs
 * with a core: the worked split of the engine contract (3.2).
 */
export const ACME_SPLIT: OntologyPartition = {
  subgraphs: {
    core: {
      description:
        "Accounts, their contacts and tickets, and what was said and promised to them.",
      exports: ["Account"],
    },
    billing: {
      description: "Plans, subscriptions and invoices.",
      uses: ["core"],
    },
    usage: {
      description: "Each account's monthly product usage.",
      uses: ["core"],
    },
  },
  homes: {
    types: {
      Account: "core",
      Contact: "core",
      Ticket: "core",
      Conversation: "core",
      Commitment: "core",
      Plan: "billing",
      Subscription: "billing",
      Invoice: "billing",
      MonthlyUsage: "usage",
    },
  },
};

/**
 * A cut of the sample's draft that membership can't make valid (the engine
 * contract's 1.4 and 3.4): links end at types `core` doesn't export, one
 * mapping creates another subgraph's type, and the document route writes
 * into two subgraphs.
 */
export const ACME_REFUSED: OntologyPartition = {
  subgraphs: {
    core: {
      description: "Accounts, their contacts and the plans they buy.",
      exports: ["Account"],
    },
    billing: {
      description: "Subscriptions, invoices and monthly usage.",
      uses: ["core"],
    },
    support: {
      description: "Tickets, conversations and commitments.",
      uses: ["core"],
    },
  },
  homes: {
    types: {
      Account: "core",
      Contact: "core",
      Plan: "core",
      Subscription: "billing",
      Invoice: "billing",
      MonthlyUsage: "billing",
      Ticket: "support",
      Conversation: "support",
      Commitment: "support",
    },
  },
};

/** "Contracts by area": its ontology, and the versions it starts with. */
export const AREAS_ONTOLOGY = "ont_acme_areas",
  AREAS_WHOLE = "ver_areas_1",
  AREAS_SPLIT = "ver_areas_2",
  // seedReloadFixture's version: the split with a table both subgraphs read.
  AREAS_SHARED = "ver_areas_3";

/**
 * A mapping of `core` that reads Stripe's invoices table, which billing's
 * `invoices` mapping reads too: it creates the customer an invoice names.
 */
export const INVOICE_CUSTOMERS = `
[mappings.invoice_customers]
source = "src_07e1ecea14a36bd9"

[mappings.invoice_customers.bind.customer]
type = "Customer"
key = { customer_id = "customer_id" }
missing = "create"
`;

// Its file as the engine stores a draft's, with its four rules and
// constraint all evaluated; `mappings` added to its mappings.toml.
function contractsWhole(mappings = "") {
  const ontology_toml = canonicalOntology(contractsBundle.ontology_toml);
  const mappings_toml = contractsBundle.mappings_toml + mappings;
  return {
    ...structuredClone(contractsBundle),
    ontology_toml,
    mappings_toml,
    draft: {
      ...structuredClone(contractsBundle.draft),
      ontology_toml,
      mappings_toml,
    },
    rules: { count: 5, evaluated: 5 },
  };
}
const AREAS_TABLES = ["customers", "invoices"].map((table) => ({
  connectorId: "conn_acme_stripe",
  table,
}));
const AREAS_GOAL =
  "Contracts with our customers: who we signed with and what they are billed.";

/**
 * Seeds Acme's "Contracts by area", once: on its own database (`areas`),
 * older than every other ontology, so it is never the one `/ontology`
 * opens. Version 1 is the contracts draft; version 2, current, is its
 * split by CONTRACTS_SPLIT, differing in its subgraphs only. Its load was
 * written at version 1 and moved to version 2 when that was made current,
 * as a set-current moves one: read at version 2, its marker at version 1.
 */
export function seedSubgraphFixture() {
  if (ontologyById(AREAS_ONTOLOGY) || !db.workspaces.has("ws_acme")) return;
  const ws = "ws_acme",
    user = "usr_ada",
    drafted = "2026-09-22T10:00:00.000Z",
    cut = "2026-09-23T10:00:00.000Z";
  seedTenant("ten_acme_areas", "areas", "2026-09-20T09:00:00.000Z");
  seedOntology({
    id: AREAS_ONTOLOGY,
    workspaceId: ws,
    name: "Contracts by area",
    projectId: "prj_acme_prod",
    tenantId: "ten_acme_areas",
    databaseName: "areas",
    clientToken: "seed-areas",
    createdAt: "2026-09-21T09:30:00.000Z",
    deletedAt: null,
  });
  const whole = contractsWhole();
  // As the mock's Revise stores a split of it.
  const revised = splitDefinition(whole, CONTRACTS_SPLIT);
  if (revised.status !== "revised" || !revised.definition)
    throw new Error("the contracts draft no longer takes CONTRACTS_SPLIT");
  seedVersions(
    [
      {
        id: "gen_areas_2",
        workspaceId: ws,
        ontologyId: AREAS_ONTOLOGY,
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        // A revision copies its parent's goal, tables and scope. Its
        // result is a split's: nothing found, and its parent's rule counts.
        revision: {
          parentVersionId: AREAS_WHOLE,
          dryRun: false,
          split: true,
          resultJson: JSON.stringify({
            status: "revised",
            findings: [],
            cards: [],
            rules: whole.rules,
          }),
        },
        goal: AREAS_GOAL,
        tables: AREAS_TABLES,
        documentSetIds: [ACME_GENERAL],
        attempts: 1,
        resultVersionId: AREAS_SPLIT,
        requestedByUserId: user,
        createdAt: cut,
        startedAt: cut,
        finishedAt: cut,
        nextAttemptAt: cut,
      },
      {
        id: "gen_areas_1",
        workspaceId: ws,
        ontologyId: AREAS_ONTOLOGY,
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        goal: AREAS_GOAL,
        title: "Customer contracts and billing",
        tables: AREAS_TABLES,
        documentSetIds: [ACME_GENERAL],
        attempts: 1,
        resultVersionId: AREAS_WHOLE,
        model: "claude-opus-5-5",
        requestedByUserId: user,
        createdAt: drafted,
        startedAt: drafted,
        finishedAt: drafted,
        nextAttemptAt: drafted,
      },
    ],
    [
      {
        id: AREAS_WHOLE,
        workspaceId: ws,
        ontologyId: AREAS_ONTOLOGY,
        version: 1,
        format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
        definition: whole,
        source: "ONTOLOGY_SOURCE_GENERATED",
        generationId: "gen_areas_1",
        createdByUserId: user,
        createdAt: drafted,
        documentSetIds: [ACME_GENERAL],
      },
      {
        id: AREAS_SPLIT,
        workspaceId: ws,
        ontologyId: AREAS_ONTOLOGY,
        version: 2,
        format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
        definition: { ...revised.definition, parent_version_id: AREAS_WHOLE },
        source: "ONTOLOGY_SOURCE_MANUAL",
        generationId: "gen_areas_2",
        createdByUserId: user,
        createdAt: cut,
        documentSetIds: [ACME_GENERAL],
      },
    ],
    { ontologyId: AREAS_ONTOLOGY, versionId: AREAS_SPLIT },
  );
  loadNow(ontologyById(AREAS_ONTOLOGY)!, AREAS_WHOLE);
  if (!moveLoadTo(AREAS_ONTOLOGY, AREAS_SPLIT)?.moved)
    throw new Error("the fixture's load did not move to its split");
}

/**
 * Seeds "Contracts by area" (seedSubgraphFixture) with a third version,
 * current and loaded in full, for subgraph reloads: version 2 with
 * INVOICE_CUSTOMERS added, so Stripe's invoices table is read by both
 * `core` and `billing`. Its load is written at version 3 (no move), so it
 * records the snapshot of every table it maps. Once, like the fixture.
 */
export function seedReloadFixture() {
  seedSubgraphFixture();
  if (ontologyVersion(AREAS_ONTOLOGY, AREAS_SHARED)) return;
  const ws = "ws_acme",
    user = "usr_ada",
    at = "2026-09-24T10:00:00.000Z";
  const revised = splitDefinition(
    contractsWhole(INVOICE_CUSTOMERS),
    CONTRACTS_SPLIT,
  );
  if (revised.status !== "revised" || !revised.definition)
    throw new Error(
      "the shared contracts draft no longer takes CONTRACTS_SPLIT",
    );
  seedVersions(
    [
      {
        id: "gen_areas_3",
        workspaceId: ws,
        ontologyId: AREAS_ONTOLOGY,
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        // An edit of version 2 (no split): it reads what version 2 reads.
        revision: {
          parentVersionId: AREAS_SPLIT,
          dryRun: false,
          resultJson: JSON.stringify({
            status: "revised",
            findings: [],
            cards: [],
            rules: { count: 5, evaluated: 5 },
          }),
        },
        goal: AREAS_GOAL,
        tables: AREAS_TABLES,
        documentSetIds: [ACME_GENERAL],
        attempts: 1,
        resultVersionId: AREAS_SHARED,
        requestedByUserId: user,
        createdAt: at,
        startedAt: at,
        finishedAt: at,
        nextAttemptAt: at,
      },
    ],
    [
      {
        id: AREAS_SHARED,
        workspaceId: ws,
        ontologyId: AREAS_ONTOLOGY,
        version: 3,
        format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
        definition: { ...revised.definition, parent_version_id: AREAS_SPLIT },
        source: "ONTOLOGY_SOURCE_MANUAL",
        generationId: "gen_areas_3",
        createdByUserId: user,
        createdAt: at,
        documentSetIds: [ACME_GENERAL],
      },
    ],
    { ontologyId: AREAS_ONTOLOGY, versionId: AREAS_SHARED },
  );
  loadNow(ontologyById(AREAS_ONTOLOGY)!, AREAS_SHARED);
}
