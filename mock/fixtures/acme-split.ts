import type { OntologyPartition } from "../../src/shared/wfe";

/**
 * The sample company's draft (backend/onboarding/sample/acme.json) in three subgraphs
 * with a core: the worked split of the engine contract (3.2). Kept apart
 * from the mock's fixtures, so the stack test imports it without the mock.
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
