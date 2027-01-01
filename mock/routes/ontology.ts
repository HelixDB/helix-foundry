import type {
  AgentDraftQuestion,
  AgentBundleDefinition,
  AnswerOntologyGenerationRequest,
  OntologyEdit,
  ReviseOntologyVersionRequest,
  GenerateOntologyRequest,
  ListOntologyGenerationsResponse,
  ListOntologyVersionsResponse,
  OntologyGeneration,
  OntologyGenerationResponse,
  OntologyPartition,
  OntologyVersion,
  OntologyVersionResponse,
  OntologyVersionSubgraph,
  OntologyVersionSubgraphResponse,
  PlanSourceRef,
  PlanEntry,
  PlanStep,
  PlanStepMode,
  PlanWanted,
  ProposeOntologyPlanRequest,
  SetCurrentOntologyVersionRequest,
} from "../../src/shared/wfe";
import {
  mappingSource,
  readAgentBundle,
} from "../../src/web/areas/ontology/model";
import {
  planBaseOf,
  type PlanBase,
} from "../../src/web/areas/ontology/plan-model";
import { versionFinished } from "../../src/web/areas/ontology/finished-base";
import * as subgraphs from "../../src/web/areas/ontology/subgraphs";
// A real ontology-agent result (its bench run on an orders fixture: a shop
// database, a catalogue, returns and a warehouse export), its sources renamed
// to the Shop database's tables as Foundry names them, and its rule and
// constraint given fixture evidence, as a finished draft has (the run
// predates evaluation); and a Definition v1 version on the seeded Stripe
// account.
import { parse as parseToml } from "smol-toml";
import acme from "../../backend/onboarding/sample/acme.json";
import agentBundle from "../fixtures/agent-bundle.json";
// An agent draft for contracts with the Stripe customers, with a Contract
// type that only documents fill: what the graph mock loads (./graph.ts).
import contractsBundle from "../fixtures/agent-bundle-contracts.json";
import foundryDefinition from "../fixtures/foundry-definition.json";
// The Sales graph: public.people, and version 2 enriching its people.
import { PEOPLE, salesGraphBundle } from "../fixtures/sales-graph";
import { toldOntology, viewOf } from "../graph/view";
import { fail, id, now, ok, type MockReply, type MockRoute } from "../http";
import { decisionsFor, pruneDecisions } from "../review-decisions";
import {
  config,
  db,
  displayName,
  onReset,
  LOCAL_TOKEN,
  hostedLimit,
} from "../state";
import { subgraphDigests } from "../subgraph-digests";
import { routedSets } from "../graph/scope";
import { pieceSettings, takesPieces } from "../event-pieces";
import {
  connectionKind,
  deletedConnectionName,
  workspaceConnectors,
} from "./data";
import {
  ACME_GENERAL,
  documentSets,
  readTableFiles,
  setName,
  textDocumentCount,
  uploadedFile,
} from "./documents";
import {
  enrichmentAllowed,
  enrichmentFlagOn,
  enrichmentUnavailable,
  measureClues,
} from "./enrichment";
import {
  isScope,
  ontologyById,
  ontologyOf,
  RENEWALS,
  SALES_ONTOLOGY,
  SEED_ONTOLOGY,
} from "./ontologies";
import {
  draftFromTables,
  draftTitle,
  fileTable,
  proposePlan,
  proposeSplit,
  sourceId,
  type DraftTable,
  type PlanSource,
} from "./ontology-agent";
import {
  PLAN_UNIT_CAP,
  planLive,
  planRuns,
  storeProposedPlan,
} from "./ontology-plans";
import { stepDefinition, wantedOf } from "./plan-steps";

// An ontology's versions and generations, as the backend serves them
// (server/api/ontolog*.go): immutable versions numbered
// per ontology, a compare-and-set current pointer, and one live generation
// per ontology that the mock's agent drafts as an agent_bundle from the Data
// area's synced tables (workspaceConnectors).
//
// A generation drafts from the chosen connectors' tables (none with
// `noConnectors`; never an API source's, which is chosen in `eventSources`
// with a mode: read through mappings as its table once it has rows, or by
// extraction as its own set of pieces once it has a text field and a piece
// there, never named in documentSetIds) and records the workspace's
// document sets it was given, those sets included, oldest first: none when
// none was. Each set's table files that have been
// read are tables of their own, recorded as its `documents`; with no table
// at all, the mock's agent drafts the sets' text as Contracts through one
// route. It needs one source: a synced table, a read table file or a set
// holding text. Every version has a scope,
// the sets its loads read (documentSetIds): a generated version's are its
// generation's sets, a revised one's its parent version's scope plus the
// sets its routes name; storing a version keeps the live ones, once each.
// A generation reads at most 20 sets, any number on an install.
// It is queued for `ontologyStepMs`, runs for as long again, then
// succeeds or fails as `ontologyOutcome` says. "retry" fails the first attempt
// in a way Helix retries, as the worker does: queued again with the error and
// a later nextAttemptAt (one step), then a second attempt that succeeds.
// "fail" is the model declining, and "auth" the provider refusing the key,
// worded as the WFE words them for the provider in force (./ai.ts; use
// "auth" with a workspace's own key: the house's reads as unavailable).
// "provider" has an AI draft's first model call fail, its provider
// unavailable: the turn waits for the model, then stops on the failure and
// continues a step later, its progress noting the call (`failedCall`, worded
// as the WFE's DraftCallFailure) until the model answers. A
// draft records the drafting model in force. Both
// are test knobs, set with POST /__mock/config and reset with the mock, as is
// `reviseOutcome` "budget": a revision measuring rules on a comparable load
// is refused for its budget (./ontology-revise.ts).
//
// `ontologyQuestions: true` (or "time_zone", ZONE_QUESTIONS) has the agent ask before it drafts, as the
// engine's blocking ask_user does (ENGINE_QUESTIONS, as the WFE gives
// them): once it has run, a new generation waits (needs_input) with no
// draft, still the ontology's one live generation, on round 1 of its
// questions, until :answer for that round queues it again (checked as the
// backend's agentquestion.Check checks, words included, ../agent-questions)
// to run and draft as before from then, or :cancel ends it. Answers due `answersDueAt` (askedAt plus
// ANSWER_DAYS) are given the agent's defaults on the next read, as the
// worker does.
//
// An AI draft reports what its agent is doing as the backend's worker does
// (`progress`): while it runs, its phase moves from reading through writing
// to checking, its steps, spend and tables read with it. With
// `ontologyStopsEarly: true`, a new draft stops at its time cap after both
// its continues: its version is a budget_exhausted draft that left its last
// table unchecked, and the generation is `continuable`. A generation
// asked to continue it (`continueGenerationId`) reads what it read, under
// its goal and title, and runs to the end. Any new draft lets earlier
// stopped ones go, as the backend drops their turns.
//
// A version lists the subgraphs its ontology.toml declares (`subgraphs`,
// none for one that declares none), kept with the version as the backend's
// column is, and says whether it can be split (`splitAvailable`): an agent
// version with a generation and a finished draft, read by no grantee, while
// `subgraphSplit` isn't false (the deployment's flag, on in the mock).
// `subgraphFixture: true`, or MOCK_SUBGRAPH_FIXTURES (pnpm dev:mock), seeds
// Acme's "Contracts by area", whose current version is a split of the
// contracts draft (../fixtures/subgraphs.ts): no version of the default
// reset declares a subgraph.
//
// :revise takes `partition` in place of `edits`: the version's subgraphs
// and the home of every type. It is checked as the WFE's handler checks it
// (both or neither, the flag, 1 to 16 subgraphs, 256 KiB), queued as any
// revision, and judged by the mock's engine (./ontology-revise.ts), whose
// refusal ends it failed with the findings. A split stores a version with
// its parent's scope that differs from it in its subgraphs only; its
// revision says `split`, in lists too, and its result is never withheld,
// since it measures no load. `reviseLint: true` has every revised result,
// of edits or of a split, carry one Lint finding, as the engine's does for
// a draft with open lint.
//
// plans:propose (./ontology-plans.ts) queues a planning generation
// (queueProposal): titled "Plan subgraphs", `propose.kind` draft, reading
// what a draft of the same request would. It runs as a draft does, then
// the mock's agent proposes a plan over its sources (./ontology-agent.ts
// proposePlan): its `proposal` (GET of one generation only) is the
// engine's plan_result, and the plan, its agent ids mapped back to the
// sources they name, is stored proposed (`propose.proposedPlanId`). It
// drafts no version. `ontologyOutcome: "fail"` fails it with a failed
// plan_result. A version read alone gives each subgraph its `sources`:
// those its mappings and routes read, by the home of the first type each
// fills, named from the version's generation inputs.
//
// set-current also says what it did with the current load (`loadMove`, the
// L2 contract's 4.4): nothing (null) for an ontology nobody split, for no
// load, or for a load already read at the version; else moved to the version
// in place, when the two differ in their subgraphs only (one is a split of
// the other, however many splits apart: rootOf) and read the same tables,
// table files and live document sets, or kept, with why (./loads.ts
// moveCurrentLoad). Making the current version current again brings along a
// load that fell behind. A call with `fillFinding` is heal's, and answers
// none.

import { aiUsedUp, allowanceRefusal, usedUpWords } from "../allowance";
import {
  aiModel,
  aiRefusal,
  aiSource,
  draftCallFailure,
  draftFailure,
  foundryPrecondition,
} from "./ai";
import { isFoundryPro, stopped } from "./billing";
import {
  currentLoadVersionId,
  liveJob,
  moveCurrentLoad,
  queueLoad,
  reloadRunning,
} from "./loads";
import {
  comparableSchema,
  reviseDefinition,
  splitDefinition,
} from "./ontology-revise";
import { fillFinding } from "./heal-fills";
import { checkAnswers, type CheckedAnswer } from "../agent-questions";
import {
  ENGINE_QUESTIONS,
  ZONE_QUESTIONS,
  wfeQuestion,
} from "../fixtures/generation-questions";

type Outcome = "succeed" | "fail" | "retry" | "auth" | "provider";
type Knobs = {
  ontologyDatabaseHidden?: boolean;
  // A new generation asks ENGINE_QUESTIONS before it drafts; "time_zone"
  // asks ZONE_QUESTIONS instead.
  ontologyQuestions?: boolean | "time_zone";
  ontologyStepMs?: number;
  ontologyOutcome?: Outcome;
  // A new draft stops early at its time cap, continuable.
  ontologyStopsEarly?: boolean;
  // "budget": measuring a revision's rules on a comparable load takes past
  // its budget.
  reviseOutcome?: "budget";
  // Links every version declares to hold one value (`cardinality = "one"`),
  // as a test's ontology would: what the site reads, and what loads and
  // settles check.
  oneValuedLinks?: string[];
  // false: splitting an ontology into subgraphs is off in this deployment.
  subgraphSplit?: boolean;
  // Seeds "Contracts by area" (../fixtures/subgraphs.ts).
  subgraphFixture?: boolean;
  // Seeds "Contracts by area" with a third version, current and loaded in
  // full, whose invoices table two subgraphs read (seedReloadFixture).
  reloadFixture?: boolean;
  // Every revised result carries one Lint finding.
  reviseLint?: boolean;
  // How long a plan's generations (its proposal, its steps) are queued and
  // run; unset, ontologyStepMs.
  planStepMs?: number;
};
const knobs = config as typeof config & Knobs;
// The caps on one draft (an install's are foundry.yaml's), and the
// backend's continues.
const AGENT_CAPS = {
  ...(LOCAL_TOKEN
    ? { maxSteps: 400, maxUsd: 30 }
    : { maxSteps: 200, maxUsd: 10 }),
  maxWallSecs: 2400,
  maxContinues: 2,
};
const STEP_MS = 1500,
  // What a plan step spends a unit (one of its own sources): the backend's
  // default rate, so a step spends what its plan's estimate says.
  STEP_UNIT_USD = 0.25,
  MAX_TABLES = hostedLimit(200),
  MAX_SETS = hostedLimit(20),
  MAX_GOAL = 2000,
  ANSWER_DAYS = 7,
  MAX_PARTITION_BYTES = 256 << 10,
  LIVE_GENERATION =
    "an ontology generation is already queued, running or waiting for answers: answer or cancel it first",
  MODEL = "claude-opus-5-5";

/** When a waiting generation's questions take the agent's defaults. */
const answersDue = (g: OntologyGeneration) =>
  new Date(
    Date.parse(g.askedAt!) + ANSWER_DAYS * 24 * 60 * 60 * 1000,
  ).toISOString();

type StoredVersion = OntologyVersion & {
  workspaceId: string;
  ontologyId: string;
  version: number;
  definition: Record<string, unknown>;
  documentSetIds: string[];
  // What its ontology.toml declares, read once when it is stored.
  subgraphs: OntologyVersionSubgraph[];
};
/** A version before it is stored: `stored` reads its subgraphs. */
export type NewVersion = Omit<StoredVersion, "subgraphs">;
export type StoredGeneration = OntologyGeneration & { ontologyId: string };
type Plan = {
  stepMs: number;
  outcome: Outcome;
  // What it asks once it has run, until answered.
  asks?: false | AgentDraftQuestion[];
  // When its run is timed from: its creation, else when it was answered.
  from?: number;
  // A revision changes its parent by edits or by a partition, never both.
  revision?: {
    dryRun: boolean;
    change:
      | { kind: "edits"; edits: OntologyEdit[]; overBudget: boolean }
      | { kind: "partition"; partition: OntologyPartition };
  };
  // It stops early at its time cap, after its continues.
  stopsEarly?: boolean;
  // A planning generation: a plan's, whose plan, once proposed, loads when
  // done, or a split's of a version.
  propose?: { kind: "draft"; loadWhenDone: boolean } | { kind: "split" };
  // A subgraph plan's step: what its version is made of.
  step?: PlanStepSpec;
  // What a plan step wanted of other subgraphs, once it succeeded
  // (`scoped.wanted`); unset for nothing.
  wanted?: PlanWanted;
};

/**
 * A subgraph plan's step, as ./ontology-plans.ts queues it: the plan's
 * entries, the one it drafts and how, whether the plan was made over no
 * version, and the units (its own sources) its spend is counted by.
 */
export type PlanStepSpec = {
  planId: string;
  entries: PlanEntry[];
  entry: number;
  mode: PlanStepMode;
  fromScratch: boolean;
  units: number;
  // How the step ends, as `planOutcome` asked (./ontology-plans.ts):
  // failed, stopped early at its cap, wanting what its cut added of other
  // subgraphs, or asking its questions first; unset, as `ontologyOutcome`
  // says.
  outcome?: PlanStepOutcome;
  // An exports step's partition of its head (./plan-steps.ts
  // exportsPartition).
  partition?: OntologyPartition;
};

/** How a plan step ends, when a test asks for one (PlanStepSpec.outcome). */
export type PlanStepOutcome = "fail" | "capped" | "exports" | "needs_input";

/** How long a plan's generations are queued and run (`planStepMs`). */
const planPace = () => knobs.planStepMs ?? knobs.ontologyStepMs ?? STEP_MS;

/**
 * A person's verification of a subgraph's digest, as the backend's
 * foundry_ontology_subgraph_reviews keeps it: one per ontology and digest,
 * with the subgraph's name then.
 */
type SubgraphReview = {
  ontologyId: string;
  digest: string;
  nameAt: string;
  versionId: string;
  userId: string;
  at: string;
};

const state = {
  versions: [] as StoredVersion[],
  current: new Map<string, string>(),
  generations: [] as StoredGeneration[],
  plans: new Map<string, Plan>(),
  // Newest first.
  reviews: [] as SubgraphReview[],
};

const at = (iso: string, ms: number) =>
  new Date(Date.parse(iso) + ms).toISOString();

/**
 * A version as it is stored: with the subgraphs its definition declares,
 * each with its digest, as the engine's draft view gives them.
 */
const stored = (v: NewVersion): StoredVersion => {
  if (v.format !== "ONTOLOGY_FORMAT_AGENT_BUNDLE")
    return { ...v, subgraphs: [] };
  const bundle = readAgentBundle(v.definition),
    digests = subgraphDigests(bundle.ontologyToml, bundle.mappingsToml);
  return {
    ...v,
    subgraphs: subgraphs.subgraphsOf(bundle.layout).map((s) => ({
      ...s,
      digest: digests.get(s.name) || "",
    })),
  };
};

/**
 * Adds a fixture's generations and versions to an ontology and makes one of
 * the versions current, for seeds that span areas (../fixtures/subgraphs.ts).
 */
export function seedVersions(
  generations: StoredGeneration[],
  versions: NewVersion[],
  current: { ontologyId: string; versionId: string },
) {
  state.generations.push(...generations);
  state.versions.push(...versions.map(stored));
  state.current.set(current.ontologyId, current.versionId);
}

function seed() {
  const ws = "ws_acme",
    ont = SEED_ONTOLOGY,
    user = "usr_ada";
  // Data seeds Acme's Stripe account and Shop database. The agent draft also
  // read returns and shipments, which the database's newest sync no longer
  // has: a version keeps naming the tables its generation drafted from.
  const stripe = ["customers", "invoices", "subscriptions", "charges"].map(
    (table) => ({ connectorId: "conn_acme_stripe", table }),
  );
  const shop = [
    "accounts",
    "orders",
    "order_items",
    "products",
    "returns",
    "shipments",
  ].map((table) => ({ connectorId: "conn_acme_shop", table }));
  const t0 = "2026-09-28T10:00:00.000Z",
    t1 = "2026-10-02T10:00:00.000Z",
    t2 = "2026-10-09T14:20:00.000Z",
    t3 = "2026-10-16T16:40:00.000Z",
    t4 = "2026-10-17T15:20:00.000Z";
  state.generations = [
    {
      id: "gen_seed_4",
      workspaceId: ws,
      ontologyId: ont,
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      goal: "Contracts with our customers: who we signed with and what they are billed.",
      title: "Customer contracts and billing",
      tables: [stripe[0]!, stripe[1]!],
      // It picked a set deleted since: its version reads General only.
      documentSetIds: [ACME_GENERAL, "set_acme_old_board"],
      baseVersionId: "ver_seed_1",
      attempts: 1,
      resultVersionId: "ver_seed_3",
      model: MODEL,
      requestedByUserId: user,
      createdAt: t4,
      startedAt: at(t4, 3000),
      finishedAt: at(t4, 141000),
      nextAttemptAt: t4,
    },
    {
      id: "gen_seed_3",
      workspaceId: ws,
      ontologyId: ont,
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      goal: "Help customer service trace an order from the customer through its shipments and returns.",
      title: "Order tracing through shipments and returns",
      tables: shop,
      baseVersionId: "ver_seed_1",
      attempts: 1,
      resultVersionId: "ver_seed_2",
      model: MODEL,
      requestedByUserId: user,
      createdAt: t3,
      startedAt: at(t3, 4000),
      finishedAt: at(t3, 460000),
      nextAttemptAt: t3,
    },
    {
      id: "gen_seed_2",
      workspaceId: ws,
      ontologyId: ont,
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      goal: "Which orders ship late, and why?",
      title: "Late order shipments",
      tables: [shop[1]!, shop[5]!],
      baseVersionId: "ver_seed_1",
      attempts: 1,
      error:
        "none of the tables to generate from are synced any more; sync a connector and try again",
      requestedByUserId: user,
      createdAt: t2,
      startedAt: at(t2, 3000),
      finishedAt: at(t2, 9000),
      nextAttemptAt: t2,
    },
    {
      id: "gen_seed_1",
      workspaceId: ws,
      ontologyId: ont,
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      goal: "Customer billing health",
      // From before generations had titles: the pages name it from its goal.
      tables: stripe,
      attempts: 1,
      resultVersionId: "ver_seed_1",
      model: MODEL,
      requestedByUserId: user,
      createdAt: t1,
      startedAt: at(t1, 5000),
      finishedAt: at(t1, 192000),
      nextAttemptAt: t1,
    },
    // Renewals' newest draft failed.
    {
      id: "gen_renewals_2",
      workspaceId: ws,
      ontologyId: RENEWALS,
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      goal: "Which subscriptions renew next quarter, and at what price?",
      title: "Subscription renewals next quarter",
      tables: [stripe[0]!, stripe[2]!],
      documentSetIds: [ACME_GENERAL],
      baseVersionId: "ver_renewals_1",
      attempts: 1,
      error:
        "the agent found no renewal dates in the tables it read; pick a table that holds them and try again",
      requestedByUserId: user,
      createdAt: "2026-10-05T09:15:00.000Z",
      startedAt: "2026-10-05T09:15:03.000Z",
      finishedAt: "2026-10-05T09:16:10.000Z",
      nextAttemptAt: "2026-10-05T09:15:00.000Z",
    },
    {
      id: "gen_renewals_1",
      workspaceId: ws,
      ontologyId: RENEWALS,
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      goal: "Which contracts come up for renewal, and what their customers are billed.",
      title: "Contract renewals",
      tables: [stripe[0]!, stripe[1]!],
      documentSetIds: [ACME_GENERAL],
      attempts: 1,
      resultVersionId: "ver_renewals_1",
      model: MODEL,
      requestedByUserId: user,
      createdAt: t0,
      startedAt: at(t0, 3000),
      finishedAt: at(t0, 120000),
      nextAttemptAt: t0,
    },
  ];
  const versions: NewVersion[] = [
    {
      id: "ver_seed_1",
      workspaceId: ws,
      ontologyId: ont,
      version: 1,
      format: "ONTOLOGY_FORMAT_FOUNDRY_V1",
      definition: structuredClone(foundryDefinition),
      source: "ONTOLOGY_SOURCE_GENERATED",
      generationId: "gen_seed_1",
      createdByUserId: user,
      createdAt: at(t1, 192000),
      documentSetIds: [],
    },
    {
      id: "ver_seed_2",
      workspaceId: ws,
      ontologyId: ont,
      version: 2,
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
      definition: {
        ...structuredClone(agentBundle),
        // Its rule and constraint, both evaluated.
        rules: { count: 2, evaluated: 2 },
      },
      source: "ONTOLOGY_SOURCE_GENERATED",
      generationId: "gen_seed_3",
      createdByUserId: user,
      createdAt: at(t3, 460000),
      documentSetIds: [],
    },
    {
      id: "ver_seed_3",
      workspaceId: ws,
      ontologyId: ont,
      version: 3,
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
      definition: {
        ...structuredClone(contractsBundle),
        // Its four rules and constraint, all evaluated.
        rules: { count: 5, evaluated: 5 },
      },
      source: "ONTOLOGY_SOURCE_GENERATED",
      generationId: "gen_seed_4",
      createdByUserId: user,
      createdAt: at(t4, 141000),
      documentSetIds: [ACME_GENERAL],
    },
    // Renewals reads Acme's General set too, with the same contracts draft:
    // an upload into General fans out to both ontologies once they load.
    {
      id: "ver_renewals_1",
      workspaceId: ws,
      ontologyId: RENEWALS,
      version: 1,
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
      definition: {
        ...structuredClone(contractsBundle),
        rules: { count: 5, evaluated: 5 },
      },
      source: "ONTOLOGY_SOURCE_GENERATED",
      generationId: "gen_renewals_1",
      createdByUserId: user,
      createdAt: at(t0, 120000),
      documentSetIds: [ACME_GENERAL],
    },
  ];
  state.versions = versions.map(stored);
  // The Sales graph: version 1 maps public.people; version 2, current, also
  // looks its people up, as the agent suggested with consent on.
  const people = [{ connectorId: "conn_acme_shop", table: "people" }],
    t5 = "2026-10-01T10:00:00.000Z",
    t6 = "2026-10-08T11:00:00.000Z";
  const sales = (n: 1 | 2, createdAt: string, goal: string, title: string) => ({
    generation: {
      id: `gen_sales_${n}`,
      workspaceId: ws,
      ontologyId: SALES_ONTOLOGY,
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" as const,
      goal,
      title,
      tables: people,
      ...(n === 2 ? { baseVersionId: "ver_sales_1" } : {}),
      attempts: 1,
      resultVersionId: `ver_sales_${n}`,
      model: MODEL,
      requestedByUserId: user,
      createdAt,
      startedAt: at(createdAt, 3000),
      finishedAt: at(createdAt, 95000),
      nextAttemptAt: createdAt,
    },
    version: {
      id: `ver_sales_${n}`,
      workspaceId: ws,
      ontologyId: SALES_ONTOLOGY,
      version: n,
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE" as const,
      definition: salesGraphBundle(
        sourceId("conn_acme_shop", "people"),
        n === 2
          ? measureClues(
              PEOPLE.map((r) => ({
                key: r.contact_id,
                name: r.full_name || "",
                email: r.email,
                linkedin: r.linkedin_url,
              })),
            )
          : undefined,
      ),
      source: "ONTOLOGY_SOURCE_GENERATED" as const,
      generationId: `gen_sales_${n}`,
      createdByUserId: user,
      createdAt: at(createdAt, 95000),
      documentSetIds: [],
    },
  });
  const first = sales(
      1,
      t5,
      "Our contacts and their accounts.",
      "Contacts and accounts",
    ),
    second = sales(
      2,
      t6,
      "Our contacts' current titles and where they worked before.",
      "Contacts' titles and work history",
    );
  state.generations.push(second.generation, first.generation);
  state.versions.push(stored(first.version), stored(second.version));
  state.current = new Map([
    [ont, "ver_seed_1"],
    [SALES_ONTOLOGY, "ver_sales_2"],
    [RENEWALS, "ver_renewals_1"],
  ]);
  state.plans.clear();
  state.reviews = [];
  delete knobs.ontologyQuestions;
  delete knobs.ontologyStepMs;
  delete knobs.ontologyOutcome;
  delete knobs.ontologyStopsEarly;
  delete knobs.reviseOutcome;
  delete knobs.oneValuedLinks;
  delete knobs.subgraphSplit;
  delete knobs.subgraphFixture;
  delete knobs.reloadFixture;
  delete knobs.reviseLint;
  delete knobs.planStepMs;
}
onReset(seed);

/**
 * An ontology's version with its definition, for other mocks, with the
 * links `oneValuedLinks` names holding one value.
 */
export function ontologyVersion(
  ontologyId: string,
  versionId: string,
): StoredVersion | undefined {
  const v = state.versions.find(
    (v) => v.ontologyId === ontologyId && v.id === versionId,
  );
  const toml = v?.definition?.ontology_toml;
  if (!v || !knobs.oneValuedLinks?.length || typeof toml !== "string") return v;
  const one = knobs.oneValuedLinks.reduce(
    (t, link) =>
      t.replace(
        new RegExp(
          `(\\[links\\.${link}\\]\\n(?:[^\\[\\n][^\\n]*\\n|\\n)*?)cardinality = "many"`,
        ),
        '$1cardinality = "one"',
      ),
    toml,
  );
  return { ...v, definition: { ...v.definition, ontology_toml: one } };
}
/**
 * For ./access.ts: what a version's generation drafted from (its tables and
 * table files), as a load of it reads; undefined for a version without one.
 */
export function versionInputs(ontologyId: string, versionId: string) {
  const v = ontologyVersion(ontologyId, versionId),
    g = state.generations.find((x) => x.id === v?.generationId);
  return v && g
    ? {
        tables: g.tables || [],
        documents: (g.documents || []).flatMap((d) => (d.id ? [d.id] : [])),
      }
    : undefined;
}

/**
 * A version's scope as the WFE stores it: the sets given that are live in
 * the workspace, in their order, once each.
 */
const liveScope = (workspaceId: string, ids: readonly string[]) =>
  [...new Set(ids)].filter((id) =>
    documentSets(workspaceId).some((x) => x.id === id),
  );
/** The document sets a version of the ontology reads; none for no version. */
export const versionScope = (ontologyId: string, versionId: string) =>
  ontologyVersion(ontologyId, versionId)?.documentSetIds || [];
/**
 * The version a version is a split of, followed up to the first that is no
 * split: one whose generation is not a revision by partition that created
 * it. At most 64 steps; a missing generation ends the walk there.
 */
function rootOf(ontologyId: string, versionId: string): string {
  let at = versionId;
  for (let step = 0; step < 64; step++) {
    const v = ontologyVersion(ontologyId, at),
      g = state.generations.find((x) => x.id === v?.generationId);
    if (!g?.revision?.split || g.revision.dryRun || !g.revision.parentVersionId)
      break;
    at = g.revision.parentVersionId;
  }
  return at;
}
/**
 * What making a version current does with the ontology's current load: the
 * `loadMove` of set-current's answer (./loads.ts moveCurrentLoad). Two
 * versions differ in their subgraphs only when their roots are one version.
 */
export const moveLoadTo = (ontologyId: string, versionId: string) =>
  moveCurrentLoad(
    ontologyId,
    versionId,
    (a, b) => rootOf(ontologyId, a) === rootOf(ontologyId, b),
  );
/** An ontology's versions, newest first, for other mocks. */
export const ontologyVersions = (ontologyId: string) =>
  state.versions
    .filter((v) => v.ontologyId === ontologyId)
    .sort((a, b) => b.version - a.version);
/** An ontology's current version id, or undefined. */
export const currentVersionOf = (ontologyId: string) =>
  state.current.get(ontologyId);

const live = (g: OntologyGeneration) =>
  g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" ||
  g.status === "ONTOLOGY_GENERATION_STATUS_RUNNING";
// The ontology's one live generation, as the backend's active key holds
// it: live, or waiting for answers.
const holds = (g: OntologyGeneration) =>
  live(g) || g.status === "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT";

/**
 * An ontology's drafts (not revisions) that ended, oldest first, with how:
 * what an automation's generation_finished trigger looks for
 * (./automations.ts). As the backend's, a draft waiting on its questions
 * hasn't ended, one cancelled is no draft that finished, and a planning
 * generation drafts nothing.
 */
export function draftsEnded(ontologyId: string) {
  return state.generations
    .filter((g) => g.ontologyId === ontologyId && !g.revision && !g.propose)
    .map((g) => (advance(g), g))
    .filter(
      (g) =>
        (g.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" ||
          g.status === "ONTOLOGY_GENERATION_STATUS_FAILED") &&
        g.finishedAt,
    )
    .map((g) => ({
      id: g.id,
      at: Date.parse(g.finishedAt!),
      outcome:
        g.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED"
          ? "succeeded"
          : "failed",
    }))
    .sort((a, b) => a.at - b.at);
}

/** An ontology is deleted: its live generation fails, as the backend ends it. */
export function generationsEnded(ontologyId: string) {
  for (const g of state.generations)
    if (g.ontologyId === ontologyId && holds(g)) {
      advance(g);
      if (holds(g))
        Object.assign(g, {
          status: "ONTOLOGY_GENERATION_STATUS_FAILED",
          error: "the ontology was deleted",
          finishedAt: now(),
        });
    }
}

// The sample company's ready-made draft (backend/onboarding/sample/acme.json), which
// a sample generation stores in place of the AI's: its tables, by the names
// its placeholders give, and its title, as the WFE's.
const ACME = JSON.stringify(acme),
  ACME_TABLES = [
    ...new Set([...ACME.matchAll(/\{\{table:([^{}]+)\}\}/g)].map((m) => m[1]!)),
  ],
  ACME_TITLE = "Acme Corp customer accounts, contracts and renewal risk";
/** The sample's draft for the connector tables it drafts from, `set` its documents'. */
function sampleDraft(
  tables: { connectorId?: string; table?: string }[],
  set: string,
): Record<string, unknown> {
  let text = ACME.replaceAll("{{set}}", set);
  for (const t of tables)
    text = text.replaceAll(
      `{{table:${t.table}}}`,
      sourceId(t.connectorId || "", t.table || ""),
    );
  return JSON.parse(text);
}

/** Keeps a waiting generation's answers and queues it to draft on from now. */
function resume(g: StoredGeneration, answers: CheckedAnswer[]) {
  g.questions = (g.questions || []).map((q) => {
    const answer = answers.find((a) => a.questionId === q.id);
    if (!answer) return q;
    return "left" in answer ? { ...q, leftToAgent: true } : { ...q, answer };
  });
  Object.assign(g, {
    status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
    attempts: 0,
    error: "",
    nextAttemptAt: now(),
  });
  Object.assign(state.plans.get(g.id)!, { asks: false, from: Date.now() });
}

// Moves a generation along its plan: queued, running, then done; a retry
// runs a second time after waiting a step. One that asks waits for answers
// after it has run, and is answered with the defaults once they are due.
function advance(g: StoredGeneration) {
  const plan = state.plans.get(g.id);
  if (
    plan &&
    g.status === "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT" &&
    Date.now() >= Date.parse(answersDue(g))
  ) {
    // Every question is left to the agent: nothing to refuse.
    const defaults = checkAnswers(g.questions || [], [], true);
    if (typeof defaults !== "string") resume(g, defaults);
  }
  if (!plan || !live(g)) return;
  // Queued in a workspace whose plan has ended, it waits: its clock starts
  // once it may run.
  if (!g.attempts && stopped(g.workspaceId!)) {
    plan.from = Date.now();
    return;
  }
  const step = plan.stepMs,
    from = plan.from ?? Date.parse(g.createdAt!);
  // Taken from the queue with the workspace's AI used up: a new draft fails,
  // saying so; one that goes on from its answers, and a plan's step, wait as
  // above. The sample's draft and a revision call no model.
  if (
    !g.attempts &&
    !g.sample &&
    !plan.revision &&
    Date.now() >= from + step &&
    aiUsedUp(g.workspaceId!)
  ) {
    if (plan.step || g.questionRound) plan.from = Date.now();
    else
      Object.assign(g, {
        status: "ONTOLOGY_GENERATION_STATUS_FAILED",
        attempts: 1,
        error: usedUpWords(g.workspaceId!),
        finishedAt: now(),
      });
    return;
  }
  const elapsed = Date.now() - from,
    // A time `ms` into its plan.
    stamp = (ms: number) => new Date(from + ms).toISOString();
  // An attempt taken from the queue loses the error the one before left, as
  // the backend's claim clears it.
  const run = (attempts: number, start: number) => {
    if (elapsed >= start && (g.attempts || 0) < attempts)
      Object.assign(g, {
        status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
        attempts,
        error: "",
        startedAt: g.startedAt || stamp(start),
      });
  };
  run(1, step);
  // "provider": the first turn's model call fails, its provider unavailable
  // (HTTP 500), as the agent warns of it: the turn waits for the model, then
  // stops on the model failure and continues a step later (its attempts
  // starting again: `run` takes it up), the note kept until the model
  // answers in the next.
  const provider = plan.outcome === "provider" && !plan.revision && !g.sample,
    note = provider ? draftCallFailure(g.workspaceId!) : "";
  if (provider && elapsed >= 2 * step && elapsed < 3 * step) {
    Object.assign(g, {
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      attempts: 0,
      error: "",
      nextAttemptAt: stamp(3 * step),
      progress: {
        ...AGENT_CAPS,
        ...g.progress,
        continues: 1,
        stopped: "ONTOLOGY_GENERATION_STOP_MODEL",
        failedCall: note,
        updatedAt: now(),
      },
    });
    return;
  }
  // The agent's progress over its run, as the worker writes it every few
  // seconds: waiting for the model a moment, then a share of the run
  // through reading, writing and checking. A provider's first turn never
  // hears from the model.
  if (
    !plan.revision &&
    !g.sample &&
    g.status === "ONTOLOGY_GENERATION_STATUS_RUNNING"
  ) {
    const second = provider && elapsed >= 3 * step,
      from = second ? 3 * step : step,
      share = !step
        ? 1
        : provider && !second
          ? 0
          : Math.min(1, Math.max(0, (elapsed - from) / step)),
      waiting = share < 0.1,
      tables = (g.tables || []).length + (g.documents || []).length;
    g.progress = {
      ...AGENT_CAPS,
      phase: waiting
        ? "ONTOLOGY_GENERATION_PHASE_WAITING"
        : share < 0.3
          ? "ONTOLOGY_GENERATION_PHASE_READING"
          : share < 0.45
            ? "ONTOLOGY_GENERATION_PHASE_CHECKING_KEYS"
            : share < 0.75
              ? "ONTOLOGY_GENERATION_PHASE_WRITING"
              : share < 0.95
                ? "ONTOLOGY_GENERATION_PHASE_DRY_RUN"
                : "ONTOLOGY_GENERATION_PHASE_FINISHING",
      steps: Math.round(share * 60),
      // A plan step spends its estimate: its units at the default rate.
      usd: plan.step
        ? Math.round(share * plan.step.units * STEP_UNIT_USD * 100) / 100
        : Math.round(share * 300) / 100,
      elapsedSecs: Math.round((elapsed - step) / 1000),
      tablesRead: Math.min(tables, Math.ceil(share * 3 * tables)),
      tables,
      continues: g.progress?.continues || 0,
      wrappingUp: share >= 0.9,
      stopped: "ONTOLOGY_GENERATION_STOP_UNSPECIFIED",
      failedCall: second && waiting ? note : "",
      updatedAt: now(),
    };
  }
  if (elapsed < 2 * step) return;
  let end = 2 * step;
  if (provider) {
    if (elapsed < 4 * step) return;
    end = 4 * step;
  }
  if (plan.outcome === "retry") {
    // A revision's engine call that a retry may clear (UNAVAILABLE) leaves
    // no result: the generation stays queued for its next attempt.
    if ((g.attempts || 0) < 2)
      Object.assign(g, {
        status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
        error: plan.revision
          ? "the ontology agent could not finish the revision; Helix will retry"
          : "the ontology agent is unavailable; Helix will retry",
        nextAttemptAt: stamp(3 * step),
      });
    run(2, 3 * step);
    if (elapsed < 4 * step) return;
    end = 4 * step;
  }
  const finishedAt = stamp(end);
  // As the engine's blocking ask_user: the turn ends with questions and no
  // draft, and the generation waits for answers.
  if (plan.asks) {
    Object.assign(g, {
      status: "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT",
      questions: plan.asks.map(wfeQuestion),
      questionRound: (g.questionRound || 0) + 1,
      askedAt: finishedAt,
    });
    return;
  }
  if (plan.outcome === "fail" || plan.outcome === "auth") {
    const error = draftFailure(
      g.workspaceId!,
      plan.outcome === "fail" ? "refused" : "auth",
    );
    Object.assign(g, {
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      error,
      finishedAt,
    });
    // A proposal keeps the engine's failed result, as the backend does.
    if (plan.propose)
      g.proposal = JSON.stringify({
        status: "failed",
        error,
        usage: { input: 0, cache_read: 0, cache_write: 0, output: 0, usd: 0 },
      });
    return;
  }
  if (plan.propose) {
    if (plan.propose.kind === "split") finishSplitProposal(g, finishedAt);
    else finishProposal(g, plan.propose.loadWhenDone, finishedAt);
    return;
  }
  if (plan.step) {
    finishPlanStep(g, plan.step, finishedAt);
    return;
  }
  if (plan.revision && g.revision) {
    const parent = ontologyVersion(g.ontologyId, g.revision.parentVersionId!);
    const loaded = ontologyVersion(
      g.ontologyId,
      currentLoadVersionId(g.ontologyId) || "",
    );
    const { change } = plan.revision;
    // A partition measures nothing, so no load matters to it.
    const result =
      change.kind === "partition"
        ? splitDefinition(
            parent!.definition,
            change.partition,
            !!knobs.reviseLint,
          )
        : reviseDefinition(
            parent!.definition,
            change.edits,
            !loaded || !comparableSchema(parent!.definition, loaded.definition)
              ? "none"
              : change.overBudget
                ? "over_budget"
                : "comparable",
            !!knobs.reviseLint,
          );
    // The backend stores refusal evidence, then fails permanently without retry.
    const definition = result.definition;
    delete result.definition;
    g.revision.resultJson = JSON.stringify(result);
    Object.assign(g, {
      status:
        result.status === "refused"
          ? "ONTOLOGY_GENERATION_STATUS_FAILED"
          : "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      error:
        result.status !== "refused"
          ? ""
          : change.kind === "partition"
            ? "the ontology agent refused this split; see findings"
            : "the ontology agent refused these edits; see findings",
      finishedAt,
    });
    if (result.status === "revised" && !plan.revision.dryRun) {
      const version = stored({
        id: id("ver"),
        workspaceId: g.workspaceId!,
        ontologyId: g.ontologyId,
        version:
          Math.max(
            0,
            ...state.versions
              .filter((v) => v.ontologyId === g.ontologyId)
              .map((v) => v.version),
          ) + 1,
        format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
        definition: { ...definition!, parent_version_id: parent!.id },
        source: "ONTOLOGY_SOURCE_MANUAL",
        generationId: g.id,
        createdByUserId: g.requestedByUserId,
        createdAt: finishedAt,
        // Its parent's scope (the revision's sets) and the sets its revised
        // routes name, the live ones. A split revises no route.
        documentSetIds: liveScope(g.workspaceId!, [
          ...(g.documentSetIds || []),
          ...(change.kind === "partition"
            ? []
            : routedSets(String(definition!.mappings_toml || ""))),
        ]),
      });
      state.versions.push(version);
      g.resultVersionId = version.id;
    }
    return;
  }
  const scope = liveScope(g.workspaceId!, g.documentSetIds || []);
  const { picked, texts } = draftInputs(g.workspaceId!, g, scope);
  // As the WFE's worker: a sample missing a table fails for good.
  if (
    g.sample &&
    ACME_TABLES.some((t) => !(g.tables || []).some((x) => x.table === t))
  ) {
    Object.assign(g, {
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      error: "the sample's database is missing a table: add the sample again",
      finishedAt,
    });
    return;
  }
  // As the agent generator: nothing left to read fails for good.
  if (!picked.length && !texts.length) {
    Object.assign(g, {
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      error: (g.tables || []).length
        ? "none of the tables to generate from are synced any more; sync a connector and try again"
        : "nothing to generate from is left: the files and documents chosen were deleted or moved; choose others and try again",
      finishedAt,
    });
    return;
  }
  const version = stored({
    id: id("ver"),
    workspaceId: g.workspaceId!,
    ontologyId: g.ontologyId,
    version:
      Math.max(
        0,
        ...state.versions
          .filter((v) => v.ontologyId === g.ontologyId)
          .map((v) => v.version),
      ) + 1,
    format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
    // With the operators' flag and the owner's consent, the agent sees
    // People enrichment. A sample's draft is ready-made.
    definition: g.sample
      ? sampleDraft(g.tables || [], scope[0] || "")
      : draftFromTables(
          picked,
          g.goal || "",
          texts,
          enrichmentFlagOn() && enrichmentAllowed(g.workspaceId!),
        ),
    source: "ONTOLOGY_SOURCE_GENERATED",
    generationId: g.id,
    createdByUserId: g.requestedByUserId,
    createdAt: finishedAt,
    documentSetIds: liveScope(g.workspaceId!, g.documentSetIds || []),
  });
  // Stopped early at its time cap, after both its continues: the last
  // complete draft, its last table left unchecked, kept to continue.
  const last = picked.at(-1);
  if (plan.stopsEarly && last) {
    const draft = (
      version.definition.draft as { draft: Record<string, unknown> }
    ).draft;
    version.definition.status = "budget_exhausted";
    draft.left_out = [
      ...((draft.left_out as unknown[]) || []),
      {
        what: last.source ?? sourceId(last.connector.id, last.table.name || ""),
        reason: "Not assessed: the turn’s budget ran out first.",
        because: "not_assessed",
      },
    ];
    g.continuable = true;
  }
  if (g.progress)
    g.progress = {
      ...g.progress,
      phase: "ONTOLOGY_GENERATION_PHASE_FINISHING",
      wrappingUp: false,
      updatedAt: finishedAt,
      ...(plan.stopsEarly && last
        ? {
            elapsedSecs: AGENT_CAPS.maxWallSecs,
            continues: AGENT_CAPS.maxContinues,
            stopped: "ONTOLOGY_GENERATION_STOP_WALL" as const,
          }
        : {}),
    };
  state.versions.push(version);
  Object.assign(g, {
    status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    error: "",
    resultVersionId: version.id,
    model: g.sample ? "" : aiModel(g.workspaceId!, "draft") || MODEL,
    finishedAt,
  });
  // As the WFE's worker: a first draft asked to load (loadWhenReady) is made
  // current and loaded as it is stored, while no version is current. A draft
  // the load refuses (or a spent month) waits for the user, not current; a
  // live load or extract leaves it current with no load.
  const o = ontologyById(g.ontologyId);
  if (!g.loadWhenReady || !o || state.current.get(o.id)) return;
  state.current.set(o.id, version.id);
  pruneDecisions(o.id, version);
  const load = queueLoad(o, version.id, "first-draft:" + g.id);
  if (!("clientToken" in load) && !liveJob(o.id)) state.current.delete(o.id);
}

/**
 * The agent's ids for what a generation read, each with the source it
 * names in a plan: a table's src_ id (an API source's events table read
 * structured), a table file's document id, a set's id (an API source's
 * set of pieces read by extraction).
 */
function sourceRefs(g: StoredGeneration): Map<string, PlanSourceRef> {
  const refs = new Map<string, PlanSourceRef>();
  for (const t of g.tables || [])
    refs.set(
      sourceId(t.connectorId || "", t.table || ""),
      takesPieces(connectionKind(t.connectorId || "") || "")
        ? {
            eventSource: {
              connectorId: t.connectorId || "",
              mode: "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED",
            },
          }
        : { table: { connectorId: t.connectorId || "", table: t.table || "" } },
    );
  for (const d of g.documents || []) if (d.id) refs.set(d.id, { file: d.id });
  const sets = documentSets(g.workspaceId!);
  for (const id of g.documentSetIds || []) {
    const pieces = sets.find((x) => x.id === id)?.connector;
    refs.set(
      id,
      pieces && takesPieces(connectionKind(pieces.connectorId) || "")
        ? {
            eventSource: {
              connectorId: pieces.connectorId,
              mode: "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION",
            },
          }
        : { set: id },
    );
  }
  return refs;
}

/**
 * The tables and texts a draft reads: each table it records that is still
 * synced, each table file it records that is still read in `fileSets`, and
 * each set of `scope` holding text.
 */
function draftInputs(
  workspaceId: string,
  g: Pick<OntologyGeneration, "tables" | "documents">,
  scope: readonly string[],
  fileSets: readonly string[] = scope,
): { picked: DraftTable[]; texts: { id: string; name: string }[] } {
  const connectors = workspaceConnectors(workspaceId);
  const files = readTableFiles(workspaceId, [...fileSets]).filter((f) =>
    (g.documents || []).some((d) => d.id === f.id),
  );
  return {
    picked: [
      ...(g.tables || []).flatMap((t): DraftTable[] => {
        const connector = connectors.find((c) => c.id === t.connectorId),
          table = connector?.tables?.find((x) => x.name === t.table);
        return connector && table ? [{ connector, table }] : [];
      }),
      ...files.map((f) =>
        fileTable({ id: f.setId, name: setName(f.setId) }, f),
      ),
    ],
    texts: scope
      .filter((id) => textDocumentCount(workspaceId, [id]) > 0)
      .map((id) => ({ id, name: setName(id) })),
  };
}

// An API source's own set of pieces, which its extraction reads.
const piecesSetOf = (workspaceId: string, connectorId: string) =>
  documentSets(workspaceId).find(
    (x) =>
      x.connector?.connectorId === connectorId &&
      x.connector.stream === "pieces",
  )?.id;

/**
 * What a plan step's sources are, as its generation records them: tables
 * (an API source read structured is its events table), the table files
 * still read, and the sets (an API source read by extraction is its own).
 */
function stepInputs(workspaceId: string, refs: readonly PlanSourceRef[]) {
  const files = readTableFiles(
    workspaceId,
    documentSets(workspaceId).map((x) => x.id),
  );
  const tables: { connectorId: string; table: string }[] = [],
    documents: { id: string; setId: string }[] = [],
    documentSetIds: string[] = [];
  for (const r of refs) {
    if (r.table) tables.push({ ...r.table });
    else if (r.file) {
      const f = files.find((x) => x.id === r.file);
      if (f) documents.push({ id: f.id, setId: f.setId });
    } else if (r.set) documentSetIds.push(r.set);
    else if (r.eventSource?.mode === "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED")
      tables.push({ connectorId: r.eventSource.connectorId, table: "events" });
    else if (r.eventSource) {
      const own = piecesSetOf(workspaceId, r.eventSource.connectorId);
      if (own) documentSetIds.push(own);
    }
  }
  return {
    tables: tables.filter(
      (t, i) =>
        tables.findIndex(
          (x) => x.connectorId === t.connectorId && x.table === t.table,
        ) === i,
    ),
    documents: documents.filter(
      (d, i) => documents.findIndex((x) => x.id === d.id) === i,
    ),
    documentSetIds: [...new Set(documentSetIds)],
  };
}

/**
 * Why a draft or redraft step of `entry` can't be built now, in the
 * backend's StepInput words, or null: model work the workspace can't run
 * (ai.ResolveFailure's words), then each own source gone or with nothing to
 * read (a table's connection deleted or no longer syncing it, an API
 * source deleted, each named as its row still names it, a set deleted, a
 * file deleted or not read as a table),
 * then sources with no table, file or text to read.
 */
export function planStepRefusal(
  workspaceId: string,
  entry: PlanEntry,
): string | null {
  const settings = "Settings › AI models";
  const source = aiSource(workspaceId);
  if (source === "none")
    return `No AI provider is set up. An owner can choose one in ${settings}.`;
  if (source === "workspace" && !isFoundryPro(workspaceId))
    return `Bringing your own model key needs Foundry Pro. An owner can upgrade, or go back to Helix's Claude in ${settings}.`;
  const { name } = entry,
    other = `give ${name} other sources`;
  const connectors = workspaceConnectors(workspaceId),
    sets = documentSets(workspaceId);
  for (const ref of entry.sources) {
    const { table, eventSource, set } = ref;
    if (table) {
      const c = connectors.find((x) => x.id === table.connectorId);
      if (!c) {
        const gone = deletedConnectionName(workspaceId, table.connectorId);
        return gone === undefined
          ? `${name} read ${table.table} from a connection that was deleted: ${other}`
          : `${name} read ${table.table} from ${JSON.stringify(gone)}, a connection that was deleted: ${other}`;
      }
      if (!c.tables?.some((t) => t.name === table.table))
        return `"${c.name}" no longer syncs ${table.table}: sync it again, or ${other}`;
    } else if (eventSource) {
      if (!connectors.some((x) => x.id === eventSource.connectorId)) {
        const gone = deletedConnectionName(
          workspaceId,
          eventSource.connectorId,
        );
        return gone === undefined
          ? `${name} read an API source that was deleted: ${other}`
          : `${name} read the API source ${JSON.stringify(gone)}, which was deleted: ${other}`;
      }
    } else if (set) {
      if (!sets.some((x) => x.id === set))
        return `document set ${set} not found`;
    } else if (ref.file) {
      const f = uploadedFile(workspaceId, ref.file);
      if (!f) return `${name} read a file, which was deleted: ${other}`;
      if (!f.readAsTable)
        return `the file "${f.name}" of ${name} hasn't been read as a table: wait for its read, or ${other}`;
    }
  }
  const inputs = stepInputs(workspaceId, entry.sources);
  if (
    !inputs.tables.length &&
    !inputs.documents.length &&
    textDocumentCount(workspaceId, inputs.documentSetIds) === 0
  )
    return `${name} has nothing to read yet: its document sets hold no Markdown, MDX, text, transcript or read PDF`;
  return null;
}

const STEP_TITLES: Record<PlanStepMode, (name: string) => string> = {
  draft: (name) => `Draft ${name}`,
  redraft: (name) => `Redraft ${name}`,
  continue: (name) => `Draft ${name}`,
  exports: (name) => `Add exports to ${name}`,
};

/**
 * Queues a subgraph plan's step over `baseVersionId` (its head; "" for
 * none), as the backend's AdvanceOntologyPlan does: a generation of its
 * entry's own sources and what its head's generation read, under the
 * plan's goal, titled by what it does, with `planStep`. The ontology's one live generation: null when another is
 * live (the plan waits).
 */
export function queuePlanStep(
  userId: string,
  workspaceId: string,
  ontologyId: string,
  baseVersionId: string,
  goal: string,
  spec: Omit<PlanStepSpec, "units">,
): StoredGeneration | null {
  const mine = state.generations.filter((g) => g.ontologyId === ontologyId);
  mine.forEach(advance);
  if (mine.some(holds)) return null;
  const entry = spec.entries[spec.entry]!,
    createdAt = now();
  // An exports step is a revision of its head: it reads what the head's
  // generation read, under the head's scope, as the backend's exportsStep.
  const head =
    spec.mode === "exports"
      ? ontologyVersion(ontologyId, baseVersionId)
      : undefined;
  const headInputs = head
    ? state.generations.find((x) => x.id === head.generationId)
    : undefined;
  // A draft or redraft reads its own sources beside what its head's
  // generation read, under its head's scope, as the backend's StepInput
  // unions them: a later step's version still names every subgraph's
  // sources (subgraphSources).
  const base = baseVersionId
      ? ontologyVersion(ontologyId, baseVersionId)
      : undefined,
    baseInputs = base
      ? state.generations.find((x) => x.id === base.generationId)
      : undefined,
    own = stepInputs(workspaceId, entry.sources);
  const tables = [...(baseInputs?.tables || []), ...own.tables],
    documents = [...(baseInputs?.documents || []), ...own.documents];
  const g: StoredGeneration = {
    id: id("gen"),
    workspaceId,
    ontologyId,
    status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
    title: STEP_TITLES[spec.mode](entry.name),
    ...(goal.trim() ? { goal: goal.trim() } : {}),
    ...(head
      ? {
          tables: (headInputs?.tables || []).map((t) => ({ ...t })),
          documents: (headInputs?.documents || []).map((d) => ({ ...d })),
          documentSetIds: [...head.documentSetIds],
          revision: {
            parentVersionId: head.id,
            dryRun: false,
            split: true,
          },
        }
      : {
          tables: tables
            .filter(
              (t, i) =>
                tables.findIndex(
                  (x) => x.connectorId === t.connectorId && x.table === t.table,
                ) === i,
            )
            .map((t) => ({ ...t })),
          documents: documents
            .filter((d, i) => documents.findIndex((x) => x.id === d.id) === i)
            .map((d) => ({ ...d })),
          documentSetIds: [
            ...new Set([
              ...(baseInputs?.documentSetIds || []),
              ...(base?.documentSetIds || []),
              ...own.documentSetIds,
            ]),
          ],
        }),
    baseVersionId,
    attempts: 0,
    requestedByUserId: userId,
    createdAt,
    nextAttemptAt: createdAt,
    planStep: {
      planId: spec.planId,
      entry: spec.entry,
      mode: spec.mode,
      subgraph: entry.name,
    },
  };
  letStoppedGo(ontologyId);
  state.generations.unshift(g);
  state.plans.set(g.id, {
    stepMs: planPace(),
    outcome:
      spec.outcome === "fail" ? "fail" : (knobs.ontologyOutcome ?? "succeed"),
    stopsEarly: spec.outcome === "capped",
    asks: spec.outcome === "needs_input" && ENGINE_QUESTIONS,
    // An exports step revises its head: it spends no units.
    step: { ...spec, units: head ? 0 : entry.sources.length },
  });
  return g;
}

/** What a plan's step wanted of other subgraphs, or null for nothing. */
export const planStepWanted = (generationId: string): PlanWanted | null =>
  state.plans.get(generationId)?.wanted ?? null;

/** The partition an exports step of a plan was queued with, if it was one. */
export const planStepPartition = (generationId: string) =>
  state.plans.get(generationId)?.step?.partition;

/**
 * A plan's steps, oldest first, each brought up to now, as the plan reads
 * them (OntologyPlan.steps): `finished` once its version's draft is done,
 * `spentUsdMicros` once it ended.
 */
export function planStepsOf(planId: string): PlanStep[] {
  return state.generations
    .filter((g) => g.planStep?.planId === planId)
    .map((g) => (advance(g), g))
    .sort(
      (a, b) =>
        Date.parse(a.createdAt!) - Date.parse(b.createdAt!) ||
        state.generations.indexOf(b) - state.generations.indexOf(a),
    )
    .map((g): PlanStep => {
      const version = g.resultVersionId
        ? state.versions.find((v) => v.id === g.resultVersionId)
        : undefined;
      const ended = !holds(g);
      return {
        generationId: g.id,
        entry: g.planStep!.entry ?? 0,
        mode: g.planStep!.mode ?? "draft",
        status: g.status,
        progress: g.progress ? { ...g.progress } : null,
        spentUsdMicros:
          ended && g.progress?.usd
            ? String(Math.round(g.progress.usd * 1e6))
            : "0",
        resultVersionId: g.resultVersionId || "",
        error: g.error || "",
        createdAt: g.createdAt || null,
        finishedAt: g.finishedAt || null,
        answersDueAt:
          g.status === "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT"
            ? answersDue(g)
            : null,
        finished:
          g.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" &&
          !!version &&
          version.definition.status !== "budget_exhausted",
      };
    });
}

/**
 * Whether a generation of the ontology is live (queued, running or waiting
 * for answers), which a plan's confirm and continue wait for.
 */
export const generationLive = (ontologyId: string) =>
  state.generations
    .filter((g) => g.ontologyId === ontologyId)
    .some((g) => (advance(g), holds(g)));

/** Cancels a plan's live step, as cancelling the plan does. */
export function cancelPlanSteps(planId: string) {
  for (const g of state.generations)
    if (g.planStep?.planId === planId && (advance(g), holds(g))) {
      Object.assign(g, {
        status: "ONTOLOGY_GENERATION_STATUS_CANCELLED",
        error: "",
        finishedAt: now(),
      });
      state.plans.delete(g.id);
    }
}

/**
 * A plan step's end: the version its mode makes (./plan-steps.ts) over its
 * base, or its failure for good.
 */
function finishPlanStep(
  g: StoredGeneration,
  step: PlanStepSpec,
  finishedAt: string,
) {
  const head = g.baseVersionId
    ? ontologyVersion(g.ontologyId, g.baseVersionId)
    : undefined;
  const ws = g.workspaceId!;
  const made = stepDefinition({
    head: head && { id: head.id, definition: head.definition },
    entries: step.entries,
    entry: step.entry,
    mode: step.mode,
    fromScratch: step.fromScratch,
    partition: step.partition,
    draft: (entries) => {
      const refs = entries.flatMap((e) => e.sources),
        inputs = stepInputs(ws, refs),
        { picked, texts } = draftInputs(
          ws,
          inputs,
          liveScope(ws, inputs.documentSetIds),
          documentSets(ws).map((x) => x.id),
        );
      return draftFromTables(picked, g.goal || "", texts);
    },
    agentId: (r) =>
      r.table
        ? sourceId(r.table.connectorId, r.table.table)
        : r.file ||
          r.set ||
          (r.eventSource?.mode === "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED"
            ? sourceId(r.eventSource.connectorId, "events")
            : r.eventSource && piecesSetOf(ws, r.eventSource.connectorId)),
  });
  if ("error" in made) {
    Object.assign(g, {
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      error: made.error,
      finishedAt,
    });
    return;
  }
  const version = stored({
    id: id("ver"),
    workspaceId: ws,
    ontologyId: g.ontologyId,
    version:
      Math.max(
        0,
        ...state.versions
          .filter((v) => v.ontologyId === g.ontologyId)
          .map((v) => v.version),
      ) + 1,
    format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
    definition: made.definition,
    source: "ONTOLOGY_SOURCE_GENERATED",
    generationId: g.id,
    createdByUserId: g.requestedByUserId,
    createdAt: finishedAt,
    // Its base's scope and the sets its own entry reads.
    documentSetIds: liveScope(ws, [
      ...(head?.documentSetIds || []),
      ...(g.documentSetIds || []),
    ]),
  });
  // Stopped at its step limit (`planOutcome: "capped"`): a draft that
  // didn't finish, kept to carry on.
  const plan = state.plans.get(g.id);
  if (plan?.stopsEarly) {
    version.definition.status = "budget_exhausted";
    g.continuable = true;
  }
  // `planOutcome: "exports"`: it wanted what its cut added of others.
  const wanted =
    step.outcome === "exports" &&
    wantedOf(
      head?.definition,
      version.definition,
      step.entries[step.entry]!.name,
      step.entries[step.entry]!.uses ?? [],
    );
  if (plan && wanted) plan.wanted = wanted;
  state.versions.push(version);
  if (g.progress)
    g.progress = {
      ...g.progress,
      phase: "ONTOLOGY_GENERATION_PHASE_FINISHING",
      wrappingUp: false,
      updatedAt: finishedAt,
      ...(plan?.stopsEarly
        ? {
            steps: AGENT_CAPS.maxSteps,
            stopped: "ONTOLOGY_GENERATION_STOP_STEPS" as const,
          }
        : {}),
    };
  Object.assign(g, {
    status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    error: "",
    resultVersionId: version.id,
    model: aiModel(ws, "draft") || MODEL,
    finishedAt,
  });
}

/**
 * A done plan's last version made current and loaded, as the backend's
 * sweep does with `load_when_done` (loadPlanHead): a live load or extract
 * leaves it current with no load; a version the load refuses (a draft that
 * didn't finish) stays as it is, for review, and nothing is
 * made current.
 */
export function makeCurrentAndLoad(
  ontologyId: string,
  versionId: string,
  token: string,
) {
  const o = ontologyById(ontologyId),
    version = ontologyVersion(ontologyId, versionId);
  if (!o || !version) return;
  const load = queueLoad(o, version.id, token);
  const queued = "clientToken" in load;
  if (!queued && !liveJob(o.id)) return;
  state.current.set(o.id, version.id);
  pruneDecisions(o.id, version);
  // The load reads the decisions the head takes, as it does in the
  // backend's transaction.
  if (queued) load.decisions = decisionsFor(o.id);
}

/**
 * A planning generation's end, as the backend's: the inventory of what it
 * read (tables grouped by schema, else their connection, with the tables
 * their foreign keys reference; read table files by set; sets holding
 * text), the agent's plan over it, then the plan stored proposed. Nothing
 * left to read, or a plan the checks refuse, fails it for good.
 */
function finishProposal(
  g: StoredGeneration,
  loadWhenDone: boolean,
  finishedAt: string,
) {
  const connectors = workspaceConnectors(g.workspaceId!);
  const scope = liveScope(g.workspaceId!, g.documentSetIds || []);
  const inventory: PlanSource[] = [
    ...(g.tables || []).flatMap((t): PlanSource[] => {
      const c = connectors.find((x) => x.id === t.connectorId),
        table = c?.tables?.find((x) => x.name === t.table);
      if (!c || !table) return [];
      const dot = table.name.indexOf(".");
      return [
        {
          id: sourceId(c.id, table.name),
          kind: "table",
          name: table.name,
          group: dot > 0 ? table.name.slice(0, dot) : c.name || c.id,
          references: (table.foreignKeys || []).map((k) =>
            sourceId(c.id, k.referencedTable),
          ),
        },
      ];
    }),
    ...readTableFiles(g.workspaceId!, scope)
      .filter((f) => (g.documents || []).some((d) => d.id === f.id))
      .map(
        (f): PlanSource => ({
          id: f.id,
          kind: "file",
          name: f.name,
          group: setName(f.setId) || "files",
          references: [],
        }),
      ),
    ...scope
      .filter((id) => textDocumentCount(g.workspaceId!, [id]) > 0)
      .map(
        (id): PlanSource => ({
          id,
          kind: "set",
          name: setName(id),
          group: "documents",
          references: [],
        }),
      ),
  ];
  const failWith = (error: string) =>
    Object.assign(g, {
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      error,
      finishedAt,
    });
  if (!inventory.length) {
    failWith(
      "nothing to plan from is left: the tables, files and documents chosen were deleted or moved; choose others and try again",
    );
    return;
  }
  const result = proposePlan(inventory, PLAN_UNIT_CAP);
  g.proposal = JSON.stringify(result);
  const refs = sourceRefs(g);
  const stored = storeProposedPlan(
    {
      id: g.id,
      workspaceId: g.workspaceId!,
      ontologyId: g.ontologyId,
      by: g.requestedByUserId || "",
    },
    {
      goal: g.goal || "",
      entries: result.draft.subgraphs.map((e) => ({
        name: e.name,
        description: e.description,
        uses: e.uses,
        sources: e.sources.flatMap((s) => {
          const ref = refs.get(s);
          return ref ? [ref] : [];
        }),
        mode: "draft",
      })),
      leftOut: [],
    },
    loadWhenDone,
  );
  if ("error" in stored) {
    failWith(stored.error);
    return;
  }
  g.propose = { ...g.propose, kind: "draft", proposedPlanId: stored.planId };
  Object.assign(g, {
    status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    error: "",
    model: aiModel(g.workspaceId!, "draft") || MODEL,
    finishedAt,
  });
}

/**
 * A version's subgraphs as the WFE answers them: each with its digest and
 * its review (verified when a review of the ontology has its digest, changed
 * when the newest review of its name has another), as the backend's
 * withSubgraphReviews adds them. Neither while the deployment doesn't
 * split, nor for a grantee (`hidden`).
 */
function reviewedSubgraphs(
  v: StoredVersion,
  hidden: boolean,
): OntologyVersionSubgraph[] {
  return v.subgraphs.map((s) => {
    if (hidden || !splitSubgraphsOn())
      return { ...s, digest: "", review: null };
    const reviews = state.reviews.filter((r) => r.ontologyId === v.ontologyId);
    const verified = reviews.find((r) => !!s.digest && r.digest === s.digest),
      r = verified ?? reviews.find((x) => x.nameAt === s.name);
    const user = r && db.users.get(r.userId);
    return {
      ...s,
      review: r
        ? {
            state: verified
              ? "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED"
              : "ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED",
            byName: user ? displayName(user) : "",
            at: r.at,
          }
        : null,
    };
  });
}

/**
 * VerifyOntologySubgraph's checks and write, as the backend's: the
 * version's subgraph by name (NOT_FOUND), with a digest (FAILED_PRECONDITION
 * without one) that is the one the caller read; the review of that digest
 * is written anew, by the caller, now.
 */
export function verifySubgraph(
  ontologyId: string,
  versionId: string,
  name: string,
  digest: unknown,
  userId: string,
): MockReply {
  const v = ontologyVersion(ontologyId, versionId);
  if (!v) return fail("NOT_FOUND", "ontology version not found");
  const s = v.subgraphs.find((x) => x.name === name);
  if (!s)
    return fail(
      "NOT_FOUND",
      `this version has no subgraph called ${JSON.stringify(name)}`,
    );
  if (!s.digest)
    return fail(
      "FAILED_PRECONDITION",
      "Create a new version to verify its subgraphs",
    );
  if (digest !== s.digest)
    return fail(
      "FAILED_PRECONDITION",
      "this subgraph isn't what you verified: reload the version and check it again",
    );
  state.reviews = [
    {
      ontologyId,
      digest: s.digest,
      nameAt: s.name,
      versionId: v.id,
      userId,
      at: now(),
    },
    ...state.reviews.filter(
      (r) => !(r.ontologyId === ontologyId && r.digest === s.digest),
    ),
  ];
  const [subgraph] = reviewedSubgraphs({ ...v, subgraphs: [s] }, false);
  return ok({ subgraph } satisfies OntologyVersionSubgraphResponse);
}

// Lists leave the definition out, as the WFE does.
// Responses carry every field, as the WFE's gateway emits unpopulated ones:
// "" strings, 0, null timestamps and messages. Lists leave the definition out.
const listed = (v: StoredVersion, granted = false): OntologyVersion => ({
  id: v.id,
  workspaceId: v.workspaceId,
  ontologyId: v.ontologyId,
  version: v.version,
  definition: null,
  source: v.source || "ONTOLOGY_SOURCE_UNSPECIFIED",
  generationId: v.generationId || "",
  createdByUserId: v.createdByUserId || "",
  createdAt: v.createdAt || null,
  isCurrent: state.current.get(v.ontologyId) === v.id,
  format: v.format || "ONTOLOGY_FORMAT_UNSPECIFIED",
  documentSetIds: [...v.documentSetIds],
  subgraphs: reviewedSubgraphs(v, granted),
  // Unset in lists.
  splitAvailable: false,
});
/**
 * The deployment's foundry.ontology.split_subgraphs (`subgraphSplit`, on
 * unless false): splitting a version, and choosing where a question of a
 * split one reads (FoundryOntology.subgraphScopes, ./questions.ts).
 */
export const splitSubgraphsOn = () => knobs.subgraphSplit !== false;
/**
 * Whether a version can be split into subgraphs now: the deployment's flag,
 * and what :revise asks of any version, an agent version with a generation
 * and a finished draft.
 */
const splitAvailable = (v: StoredVersion) =>
  splitSubgraphsOn() &&
  v.format === "ONTOLOGY_FORMAT_AGENT_BUNDLE" &&
  state.generations.some((g) => g.id === v.generationId) &&
  v.definition.status === "done" &&
  !!v.definition.draft;
/** The subgraphs an ontology's version declares, for ./ontologies.ts. */
export const versionSubgraphs = (ontologyId: string, versionId: string) =>
  structuredClone(ontologyVersion(ontologyId, versionId)?.subgraphs || []);
/**
 * The sources each subgraph of a version reads, as the WFE resolves them
 * from its generation's inputs: a mapping's source and a route's sets go to
 * the mapping's or route's home. A source its generation no longer names,
 * or one without a home, is left out.
 */
function subgraphSources(v: StoredVersion): Map<string, PlanSourceRef[]> {
  const by = new Map<string, PlanSourceRef[]>();
  const g = state.generations.find((x) => x.id === v.generationId);
  const bundle = readAgentBundle(v.definition);
  if (!g || bundle.layout.kind === "whole") return by;
  const refs = sourceRefs(g),
    homes = bundle.layout.homes;
  const add = (home: string | null | undefined, id: string) => {
    const ref = refs.get(id);
    if (!home || !ref) return;
    const list = by.get(home) || [];
    if (!list.some((r) => JSON.stringify(r) === JSON.stringify(ref)))
      by.set(home, [...list, ref]);
  };
  const mappings = bundle.mappings.ok ? bundle.mappings.value : [];
  for (const m of mappings)
    add(homes.mappings.get(m.name), mappingSource(mappings, m) || "");
  for (const r of bundle.routes.ok ? bundle.routes.value : [])
    for (const id of r.documents.kind === "sets"
      ? r.documents.ids
      : g.documentSetIds || [])
      add(homes.routes.get(r.name), id);
  return by;
}

/**
 * An ontology's newest finished version, for ./ontology-plans.ts: what a plan
 * is made over. A draft that stopped early is no base, as the backend's
 * NewestFinishedOntologyVersion has it; undefined with none finished.
 */
export const newestFinishedVersionOf = (ontologyId: string) =>
  ontologyVersions(ontologyId).find(versionFinished);

/** A version's subgraphs as a plan's base, with the sources each reads. */
export function versionPlanBase(
  ontologyId: string,
  versionId: string,
): PlanBase {
  const v = ontologyVersion(ontologyId, versionId);
  if (!v) return null;
  const sources = subgraphSources(v);
  return planBaseOf(
    readAgentBundle(v.definition).layout,
    v.subgraphs.map((s) => ({ ...s, sources: sources.get(s.name) || [] })),
  );
}

/**
 * A planning generation for an ontology with no version, as the backend's
 * ProposeOntologyPlan queues it: one live generation per ontology, then
 * what a draft of the same request reads, titled "Plan subgraphs".
 */
export function queueProposal(
  userId: string,
  workspaceId: string,
  ontologyId: string,
  body: Partial<ProposeOntologyPlanRequest> & { loadWhenDone: boolean },
): MockReply {
  const mine = state.generations.filter((g) => g.ontologyId === ontologyId);
  mine.forEach(advance);
  if (mine.some(holds)) return fail("ALREADY_EXISTS", LIVE_GENERATION);
  const resolved = draftSources(workspaceId, body);
  if ("status" in resolved) return resolved;
  const createdAt = now(),
    goal = (body.goal || "").trim();
  const g: StoredGeneration = {
    id: id("gen"),
    workspaceId,
    ontologyId,
    status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
    title: "Plan subgraphs",
    ...(goal ? { goal } : {}),
    ...resolved,
    baseVersionId: "",
    attempts: 0,
    requestedByUserId: userId,
    createdAt,
    nextAttemptAt: createdAt,
    propose: { kind: "draft", proposedPlanId: "", versionId: "" },
  };
  letStoppedGo(ontologyId);
  state.generations.unshift(g);
  state.plans.set(g.id, {
    stepMs: planPace(),
    outcome: knobs.ontologyOutcome ?? "succeed",
    propose: { kind: "draft", loadWhenDone: body.loadWhenDone },
  });
  return ok({
    generation: generationOut(g),
  } satisfies OntologyGenerationResponse);
}

/**
 * What refuses a split proposal of a version before it is queued, as the
 * backend's ProposeOntologySubgraphs checks it after the caller and the
 * workspace's AI: the version (NOT_FOUND), one Revise can take (a finished
 * agent draft with a generation), and its generation's inputs, which the
 * proposal reads. Null when none does.
 */
export function splitProposalRefusal(
  ontologyId: string,
  versionId: string,
): MockReply | null {
  const v = ontologyVersion(ontologyId, versionId);
  if (!v) return fail("NOT_FOUND", "ontology version not found");
  if (v.format !== "ONTOLOGY_FORMAT_AGENT_BUNDLE" || !v.generationId)
    return fail(
      "FAILED_PRECONDITION",
      "only an agent version with generation inputs can be revised",
    );
  if (v.definition.status !== "done" || !v.definition.draft)
    return fail(
      "FAILED_PRECONDITION",
      "only a finished agent draft can be revised",
    );
  if (!state.generations.some((g) => g.id === v.generationId))
    return fail(
      "FAILED_PRECONDITION",
      "the version's generation is unavailable",
    );
  return null;
}

/**
 * A planning generation proposing a split of a version (splitProposalRefusal
 * passed), as the backend queues it: the ontology's one live generation,
 * titled "Propose subgraphs", reading the version's generation's tables and
 * files and the version's scope, under its goal. It drafts no version: its
 * success leaves the agent's partition in `proposal`.
 */
export function queueSplitProposal(
  userId: string,
  workspaceId: string,
  ontologyId: string,
  versionId: string,
): MockReply {
  const mine = state.generations.filter((g) => g.ontologyId === ontologyId);
  mine.forEach(advance);
  if (mine.some(holds)) return fail("ALREADY_EXISTS", LIVE_GENERATION);
  const v = ontologyVersion(ontologyId, versionId)!,
    inputs = state.generations.find((g) => g.id === v.generationId)!;
  const createdAt = now();
  const g: StoredGeneration = {
    id: id("gen"),
    workspaceId,
    ontologyId,
    status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
    title: "Propose subgraphs",
    ...(inputs.goal ? { goal: inputs.goal } : {}),
    tables: (inputs.tables || []).map((t) => ({ ...t })),
    documents: (inputs.documents || []).map((d) => ({ ...d })),
    documentSetIds: [...v.documentSetIds],
    baseVersionId: "",
    attempts: 0,
    requestedByUserId: userId,
    createdAt,
    nextAttemptAt: createdAt,
    propose: { kind: "split", proposedPlanId: "", versionId },
  };
  state.generations.unshift(g);
  state.plans.set(g.id, {
    stepMs: planPace(),
    outcome: knobs.ontologyOutcome ?? "succeed",
    propose: { kind: "split" },
  });
  return ok({
    generation: generationOut(g),
  } satisfies OntologyGenerationResponse);
}

/**
 * A split proposal's end: the mock agent's cut of its version (proposeSplit),
 * its types grouped by where their sources sit (a table's schema, else its
 * connection; a file's set; a set or an API source's pieces as documents),
 * kept whole in `proposal`. A version gone since, or one the agent can't
 * cut, fails it.
 */
function finishSplitProposal(g: StoredGeneration, finishedAt: string) {
  const v = ontologyVersion(g.ontologyId, g.propose?.versionId || "");
  const connectors = workspaceConnectors(g.workspaceId!);
  const refs = sourceRefs(g);
  const groupOf = (id: string) => {
    const ref = refs.get(id);
    if (!ref) return undefined;
    const t = ref.table;
    if (t) {
      const dot = t.table.indexOf(".");
      return dot > 0
        ? t.table.slice(0, dot)
        : connectors.find((c) => c.id === t.connectorId)?.name || t.connectorId;
    }
    if (ref.file)
      return (
        setName(
          (g.documents || []).find((d) => d.id === ref.file)?.setId || "",
        ) || "files"
      );
    return "documents";
  };
  const result = v
    ? proposeSplit(readAgentBundle(v.definition), groupOf)
    : ({
        status: "failed",
        error: "the version to split was deleted",
        failure: null,
        usage: { input: 0, cache_read: 0, cache_write: 0, output: 0, usd: 0 },
      } as const);
  g.proposal = JSON.stringify(result);
  Object.assign(g, {
    status:
      result.status === "done"
        ? "ONTOLOGY_GENERATION_STATUS_SUCCEEDED"
        : "ONTOLOGY_GENERATION_STATUS_FAILED",
    error: result.status === "done" ? "" : result.error,
    model: aiModel(g.workspaceId!, "draft") || MODEL,
    finishedAt,
  });
}

// For a caller who can't query the ontology's database (the
// `ontologyDatabaseHidden` knob), a revised version's draft items go without
// their cards, which Revise measured on its load, as the backend answers; a
// grantee's (`granted`) go without any draft's cards, and its definition
// without what drafting found and cost; no grantee can split a version.
const full = (v: StoredVersion, granted = false): OntologyVersion => {
  const definition = structuredClone(v.definition) as AgentBundleDefinition &
    Record<string, unknown>;
  const items = Object.values(definition.draft?.draft?.items || {});
  const hidden =
    granted ||
    (!!knobs.ontologyDatabaseHidden && !!definition.parent_version_id);
  const withheld = hidden && items.some((i) => i.card != null);
  if (hidden) for (const i of items) delete i.card;
  if (granted) {
    for (const i of items) delete (i as Record<string, unknown>).rationale;
    delete definition.summary;
    delete definition.usage;
    delete definition.rules;
    delete definition.parent_version_id;
  }
  const out = listed(v, granted);
  if (!granted) {
    const sources = subgraphSources(v);
    out.subgraphs = out.subgraphs!.map((s) => ({
      ...s,
      sources: sources.get(s.name) || [],
    }));
  }
  return {
    ...out,
    definition,
    splitAvailable: !granted && splitAvailable(v),
    ...(withheld ? { evidenceWithheld: true } : {}),
  };
};
// A revision's result comes with GET .../generations/{id} only, and is
// withheld from a caller who can't query the ontology's database.
const generationOut = (
  g: StoredGeneration,
  { listed = false } = {},
): OntologyGeneration => ({
  id: g.id,
  workspaceId: g.workspaceId || "",
  ontologyId: g.ontologyId,
  status: g.status || "ONTOLOGY_GENERATION_STATUS_UNSPECIFIED",
  goal: g.goal || "",
  title: g.title || "",
  tables: (g.tables || []).map((t) => ({ ...t })),
  baseVersionId: g.baseVersionId || "",
  attempts: g.attempts || 0,
  error: g.error || "",
  resultVersionId: g.resultVersionId || "",
  model: g.model || "",
  requestedByUserId: g.requestedByUserId || "",
  createdAt: g.createdAt || null,
  startedAt: g.startedAt || null,
  finishedAt: g.finishedAt || null,
  nextAttemptAt: g.nextAttemptAt || null,
  questions: structuredClone(g.questions || []),
  questionRound: g.questionRound || 0,
  askedAt: g.askedAt || null,
  answersDueAt:
    g.status === "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT"
      ? answersDue(g)
      : null,
  documentSetIds: [...(g.documentSetIds || [])],
  documents: (g.documents || []).map((d) => ({ ...d })),
  sample: g.sample || "",
  loadWhenReady: !!g.loadWhenReady,
  progress: g.progress ? { ...g.progress } : null,
  continuable: !!g.continuable,
  continuedFromGenerationId: g.continuedFromGenerationId || "",
  planStep: g.planStep
    ? {
        planId: g.planStep.planId || "",
        entry: g.planStep.entry || 0,
        mode: g.planStep.mode || "draft",
        subgraph: g.planStep.subgraph || "",
      }
    : null,
  propose: g.propose
    ? {
        kind: g.propose.kind || "draft",
        proposedPlanId: g.propose.proposedPlanId || "",
        versionId: g.propose.versionId || "",
      }
    : null,
  // A proposal's result comes with GET .../generations/{id} only.
  ...(!listed && g.proposal ? { proposal: g.proposal } : {}),
  revision: g.revision
    ? {
        parentVersionId: g.revision.parentVersionId || "",
        dryRun: !!g.revision.dryRun,
        split: !!g.revision.split,
        // A split's result measures no load: it is never withheld.
        ...(listed || !g.revision.resultJson
          ? {}
          : knobs.ontologyDatabaseHidden && !g.revision.split
            ? { resultWithheld: true }
            : { resultJson: g.revision.resultJson }),
      }
    : null,
});
// A new draft drops the turns earlier stopped ones kept, as the backend's
// enqueue does.
const letStoppedGo = (ontologyId: string) =>
  state.generations
    .filter((x) => x.ontologyId === ontologyId)
    .forEach((x) => (x.continuable = false));

// A generation that goes on from a stopped-early one's draft, as the WFE's
// GenerateOntology with continue_generation_id: what it read, under its goal
// and title, with a fresh budget, once.
function continueDraft(
  userId: string,
  workspaceId: string,
  ontologyId: string,
  body: Partial<GenerateOntologyRequest>,
) {
  if (
    body.goal ||
    body.connectorIds?.length ||
    body.documentSetIds?.length ||
    body.noConnectors ||
    body.eventSources?.length ||
    body.sample
  )
    return fail(
      "INVALID_ARGUMENT",
      "a continue reads what the generation it continues read: leave goal, connectors, sets, event sources and sample unset",
    );
  const mine = state.generations.filter((g) => g.ontologyId === ontologyId);
  mine.forEach(advance);
  if (planRuns(ontologyId)) return planLive(workspaceId);
  if (mine.some(holds)) return fail("ALREADY_EXISTS", LIVE_GENERATION);
  const from = mine.find((g) => g.id === body.continueGenerationId);
  if (!from) return fail("NOT_FOUND", "ontology generation not found");
  if (!from.continuable)
    return fail(
      "FAILED_PRECONDITION",
      "only a draft that stopped early can be continued, once, and only until the ontology's next generation: generate again instead",
    );
  // A plan step's draft goes on only in its plan.
  if (from.planStep)
    return fail(
      "FAILED_PRECONDITION",
      "this draft was a step of a subgraph plan, which only its plan continues: start a new plan or generate again",
    );
  letStoppedGo(ontologyId);
  const createdAt = now(),
    tables = (from.tables || []).length + (from.documents || []).length;
  const g: StoredGeneration = {
    id: id("gen"),
    workspaceId,
    ontologyId,
    status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
    ...(from.goal ? { goal: from.goal } : {}),
    ...(from.title ? { title: from.title } : {}),
    ...(body.loadWhenReady ? { loadWhenReady: true } : {}),
    tables: structuredClone(from.tables || []),
    documentSetIds: [...(from.documentSetIds || [])],
    documents: structuredClone(from.documents || []),
    baseVersionId: from.baseVersionId || "",
    attempts: 0,
    requestedByUserId: userId,
    createdAt,
    nextAttemptAt: createdAt,
    continuedFromGenerationId: from.id,
    // As the store queues it: the tables its draft had read, nothing spent,
    // and no caps until a worker reports (the store knows none).
    progress: {
      maxSteps: 0,
      maxUsd: 0,
      maxWallSecs: 0,
      maxContinues: 0,
      phase: "ONTOLOGY_GENERATION_PHASE_PREPARING",
      steps: 0,
      usd: 0,
      elapsedSecs: 0,
      tablesRead: Math.max(0, tables - 1),
      tables,
      continues: 0,
      wrappingUp: false,
      stopped: "ONTOLOGY_GENERATION_STOP_UNSPECIFIED",
      updatedAt: createdAt,
    },
  };
  state.generations.unshift(g);
  state.plans.set(g.id, {
    stepMs: knobs.ontologyStepMs ?? STEP_MS,
    outcome: knobs.ontologyOutcome ?? "succeed",
  });
  return ok({
    generation: generationOut(g),
  } satisfies OntologyGenerationResponse);
}

/**
 * A request's `partition` as the gateway hands it to the backend: the keys
 * of v1OntologyPartition, strings and lists of strings only, anything else
 * dropped.
 */
function readPartition(value: unknown): OntologyPartition {
  const record = (v: unknown): Record<string, unknown> =>
    v && typeof v === "object" && !Array.isArray(v)
      ? (v as Record<string, unknown>)
      : {};
  const strings = (v: unknown) =>
    Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
  const homes = (v: unknown) =>
    Object.fromEntries(
      Object.entries(record(v)).filter(
        (e): e is [string, string] => typeof e[1] === "string",
      ),
    );
  const given = record(value),
    placed = record(given.homes);
  return {
    subgraphs: Object.fromEntries(
      Object.entries(record(given.subgraphs)).map(([name, s]) => [
        name,
        {
          description:
            typeof record(s).description === "string"
              ? (record(s).description as string)
              : "",
          uses: strings(record(s).uses),
          exports: strings(record(s).exports),
        },
      ]),
    ),
    homes: {
      types: homes(placed.types),
      relations: homes(placed.relations),
      rules: homes(placed.rules),
      constraints: homes(placed.constraints),
    },
  };
}

/**
 * The tables, sets and table files a draft of `body`'s sources reads, as
 * GenerateOntology resolves them (the backend's draftSources, which plans:
 * propose shares): each connector named (every one when none is, none with
 * noConnectors), each API source in its mode, each set, and the read table
 * files of those sets; or the WFE's refusal, in its order of checks. A
 * sample's (`sample`) tables must all be synced.
 */
export function draftSources(
  workspaceId: string,
  body: Partial<GenerateOntologyRequest>,
  sample = "",
):
  | MockReply
  | {
      tables: { connectorId: string; table: string }[];
      documentSetIds: string[];
      documents: { id: string; setId: string }[];
    } {
  const wanted = body.connectorIds || [],
    none = body.noConnectors === true;
  const connectors = workspaceConnectors(workspaceId);
  const unknown = wanted.find((w) => !connectors.some((c) => c.id === w));
  if (unknown) return fail("NOT_FOUND", `connector ${unknown} not found`);
  const named = connectors.find(
    (c) => takesPieces(c.kind) && wanted.includes(c.id),
  );
  if (named)
    return fail(
      "INVALID_ARGUMENT",
      `connector ${named.id} is an API source: choose it in event_sources, with a mode`,
    );
  const tables = connectors
    .filter(
      (c) =>
        !takesPieces(c.kind) &&
        !none &&
        (!wanted.length || wanted.includes(c.id)),
    )
    .flatMap((c) =>
      (c.tables || []).map((t) => ({ connectorId: c.id, table: t.name })),
    );
  // Each API source chosen, once, with a mode: read through mappings,
  // its table joins the tables once it holds rows (an empty table is no
  // proof of data); by extraction, its own set joins the sets once it
  // has a text field and a piece as a document.
  const picks = body.eventSources || [];
  const sets = documentSets(workspaceId),
    extracted: string[] = [];
  for (const [i, pick] of picks.entries()) {
    const c = connectors.find((x) => x.id === pick.connectorId);
    if (!c) return fail("NOT_FOUND", `connector ${pick.connectorId} not found`);
    if (!takesPieces(c.kind))
      return fail(
        "INVALID_ARGUMENT",
        `connector ${c.id} is not an API source: choose it in connector_ids`,
      );
    if (picks.findIndex((x) => x.connectorId === c.id) < i)
      return fail(
        "INVALID_ARGUMENT",
        `event_sources names the API source ${c.id} twice`,
      );
    if (pick.mode === "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION") {
      if (!(c.config && pieceSettings(c.config)?.textField))
        return fail(
          "FAILED_PRECONDITION",
          `the API source ${JSON.stringify(c.name)} has no text field: choose the field that holds each piece's text on its page in Foundry, then wait for its next sync`,
        );
      const own = sets.find(
        (x) =>
          x.connector?.connectorId === c.id && x.connector.stream === "pieces",
      );
      if (!own || !textDocumentCount(workspaceId, [own.id]))
        return fail(
          "FAILED_PRECONDITION",
          `the API source ${JSON.stringify(c.name)} has no pieces as documents yet: send some, and wait for its next sync (about a minute)`,
        );
      extracted.push(own.id);
      continue;
    }
    if (pick.mode !== "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED")
      return fail(
        "INVALID_ARGUMENT",
        `choose how this ontology reads the API source ${c.id}: structured mappings or entity extraction`,
      );
    if (!Number(c.tables?.find((t) => t.name === "events")?.rowCount))
      return fail(
        "FAILED_PRECONDITION",
        `the API source ${JSON.stringify(c.name)} has no pieces in its table yet: send some, and wait for its first sync (about a minute)`,
      );
    tables.push({ connectorId: c.id, table: "events" });
  }
  const wantedSets = body.documentSetIds || [];
  const noSet = wantedSets.find((s) => !sets.some((x) => x.id === s));
  if (noSet) return fail("NOT_FOUND", `document set ${noSet} not found`);
  // An event source's set is read only through its extraction pick.
  const pieces = sets.find(
    (x) =>
      wantedSets.includes(x.id) &&
      x.connector &&
      takesPieces(connectionKind(x.connector.connectorId) || ""),
  );
  if (pieces)
    return fail(
      "INVALID_ARGUMENT",
      `document set ${pieces.id} holds the API source ${pieces.connector!.connectorId}'s pieces: choose that source in event_sources with mode extraction`,
    );
  // As the WFE records them: the sets in their order, with the sets of
  // the API sources picked for extraction; none asked for reads none.
  const documentSetIds = sets
    .filter((x) => wantedSets.includes(x.id) || extracted.includes(x.id))
    .map((x) => x.id);
  if (documentSetIds.length > MAX_SETS)
    return fail(
      "INVALID_ARGUMENT",
      `a generation reads at most ${MAX_SETS} document sets; choose fewer`,
    );
  // Each set's table files that have been read, as the WFE records them.
  const documents = readTableFiles(workspaceId, documentSetIds).map((f) => ({
    id: f.id,
    setId: f.setId,
  }));
  const missing =
    sample && ACME_TABLES.find((t) => !tables.some((x) => x.table === t));
  if (missing)
    return fail(
      "FAILED_PRECONDITION",
      `the sample's table ${missing} isn't synced: wait for its database's first sync`,
    );
  const count = tables.length + documents.length;
  if (!count && !textDocumentCount(workspaceId, documentSetIds))
    return fail(
      "FAILED_PRECONDITION",
      "connect your data or upload documents first: a generation reads at least one synced table, one CSV, TSV, JSON, JSONL or Parquet file that has been read, or one document set holding Markdown, MDX, text, a WebVTT transcript or a PDF whose text has been read",
    );
  if (count > MAX_TABLES)
    return fail(
      "INVALID_ARGUMENT",
      `these connectors and sets have ${count} tables (${tables.length} synced, ${documents.length} files) and one generation covers at most ${MAX_TABLES}; choose fewer connectors or sets`,
    );
  return { tables, documentSetIds, documents };
}

const limitOf = (query: URLSearchParams) => {
  const n = Number(query.get("limit") || 0);
  return Math.min(n > 0 ? n : 20, 100);
};
const BASE = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";

export const ontologyRoutes: MockRoute[] = [
  {
    method: "POST",
    path: `${BASE}/versions/{versionId}:revise`,
    handle: (req) => {
      const scope = ontologyOf(req, true);
      if (!isScope(scope)) return scope;
      const parent = ontologyVersion(scope.o.id, req.params.versionId!);
      if (!parent) return fail("NOT_FOUND", "ontology version not found");
      const inputs = state.generations.find(
        (g) => g.id === parent.generationId,
      );
      if (parent.format !== "ONTOLOGY_FORMAT_AGENT_BUNDLE" || !inputs)
        return fail(
          "FAILED_PRECONDITION",
          "only an agent version with generation inputs can be revised",
        );
      if (parent.definition.status !== "done" || !parent.definition.draft)
        return fail(
          "FAILED_PRECONDITION",
          "only a finished agent draft can be revised",
        );
      const body = (req.body || {}) as Partial<
        Record<keyof ReviseOntologyVersionRequest, unknown>
      >;
      const hasEdits = Array.isArray(body.edits) && body.edits.length > 0,
        hasPartition = body.partition != null;
      if (hasEdits && hasPartition)
        return fail("INVALID_ARGUMENT", "send edits or a partition, not both");
      if (
        (!hasEdits && !hasPartition) ||
        (hasEdits && (body.edits as unknown[]).length > 100) ||
        (body.dryRun !== undefined && typeof body.dryRun !== "boolean")
      )
        return fail("INVALID_ARGUMENT", "provide 1 to 100 edits");
      const dryRun = body.dryRun ?? false;
      // A generation that revises `parent`, queued as the backend queues it.
      const queue = (change: NonNullable<Plan["revision"]>["change"]) => {
        const mine = state.generations.filter(
          (g) => g.ontologyId === scope.o.id,
        );
        mine.forEach(advance);
        if (planRuns(scope.o.id)) return planLive(scope.m.workspaceId);
        if (mine.some(holds)) return fail("ALREADY_EXISTS", LIVE_GENERATION);
        const createdAt = now();
        const g: StoredGeneration = {
          id: id("gen"),
          workspaceId: scope.m.workspaceId,
          ontologyId: scope.o.id,
          status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
          // The backend copies the parent's goal and writes no title; a revision has
          // no base version, its parent is the revision's.
          revision: {
            parentVersionId: parent.id,
            dryRun,
            ...(change.kind === "partition" ? { split: true } : {}),
          },
          goal: inputs.goal,
          tables: structuredClone(inputs.tables || []),
          // A revision reads its parent version's scope, and its table files.
          documentSetIds: [...parent.documentSetIds],
          documents: structuredClone(inputs.documents || []),
          requestedByUserId: req.principal.user.id,
          createdAt,
          nextAttemptAt: createdAt,
        };
        state.generations.unshift(g);
        state.plans.set(g.id, {
          stepMs: knobs.ontologyStepMs ?? STEP_MS,
          outcome: knobs.ontologyOutcome ?? "succeed",
          revision: { dryRun, change },
        });
        return ok({
          generation: generationOut(g),
        } satisfies OntologyGenerationResponse);
      };
      if (hasPartition) {
        if (!splitSubgraphsOn())
          return foundryPrecondition(
            scope.m.workspaceId,
            subgraphs.SPLIT_OFF,
            "splitting an ontology into subgraphs is off in this deployment",
          );
        const partition = readPartition(body.partition);
        const count = Object.keys(partition.subgraphs).length;
        if (!count || count > subgraphs.MAX_SUBGRAPHS)
          return fail(
            "INVALID_ARGUMENT",
            `a partition declares 1 to ${subgraphs.MAX_SUBGRAPHS} subgraphs`,
          );
        if (Buffer.byteLength(JSON.stringify(partition)) > MAX_PARTITION_BYTES)
          return fail("INVALID_ARGUMENT", "the partition exceeds 256 KiB");
        // Everything else is the engine's to judge, in findings.
        return queue({ kind: "partition", partition });
      }
      const given = body.edits as OntologyEdit[];
      // As the backend reads each edit, after protobuf's JSON: a put or a remove (a
      // oneof, with no unknown fields; unset strings are ""), with distinct
      // item ids of at most 256 bytes and at most 1 MiB of TOML.
      const fields = (v: unknown, allowed: string[]) =>
        !!v &&
        typeof v === "object" &&
        !Array.isArray(v) &&
        Object.entries(v).every(
          ([k, x]) => allowed.includes(k) && typeof x === "string",
        );
      if (
        !given.every((e: unknown) => {
          if (!e || typeof e !== "object") return false;
          const set = Object.keys(e);
          const [kind] = set,
            v = (e as Record<string, unknown>)[kind!];
          return (
            set.length === 1 &&
            (kind === "put"
              ? fields(v, ["itemId", "toml"])
              : kind === "remove" && fields(v, ["itemId"]))
          );
        })
      )
        return fail("INVALID_ARGUMENT", "each edit is a put or a remove");
      const edits = given.map(
        (e): OntologyEdit =>
          e.put
            ? { put: { itemId: e.put.itemId || "", toml: e.put.toml || "" } }
            : { remove: { itemId: e.remove.itemId || "" } },
      );
      const ids = edits.map((e) => (e.put ?? e.remove)!.itemId);
      if (
        ids.some((i) => !i.trim() || Buffer.byteLength(i) > 256) ||
        new Set(ids).size !== ids.length
      )
        return fail(
          "INVALID_ARGUMENT",
          "edits require distinct item ids of at most 256 bytes",
        );
      if (
        edits.reduce(
          (bytes, e) => bytes + Buffer.byteLength(e.put?.toml || ""),
          0,
        ) >
        1 << 20
      )
        return fail("INVALID_ARGUMENT", "edit TOML exceeds 1 MiB");
      // The backend's gate: enrichment edits need the operators' flag.
      if (!enrichmentFlagOn() && ids.some((i) => i.startsWith("enrichment.")))
        return enrichmentUnavailable();
      return queue({
        kind: "edits",
        edits,
        overBudget: knobs.reviseOutcome === "budget",
      });
    },
  },
  {
    method: "GET",
    path: `${BASE}/versions`,
    handle: (req) => {
      const scope = ontologyOf(req);
      if (!isScope(scope)) return scope;
      const versions = state.versions
        .filter((v) => v.ontologyId === scope.o.id)
        .sort((a, b) => b.version - a.version)
        .slice(0, limitOf(req.query))
        .map((v) => listed(v, !!req.grantee));
      return ok({ versions } satisfies ListOntologyVersionsResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/versions/{id}`,
    handle: (req) => {
      const scope = ontologyOf(req);
      if (!isScope(scope)) return scope;
      // A grantee reads only its load's version, without what drafting it
      // found and cost.
      const v = ontologyVersion(scope.o.id, req.params.id!);
      if (!v || (req.grantee && v.id !== req.grantee.load?.versionId))
        return fail("NOT_FOUND", "ontology version not found");
      const version = full(v, !!req.grantee);
      // Of a load it holds only some of: the version as its sources fill it,
      // and nothing else of the definition.
      if (req.grantee?.load?.partial) {
        const def = version.definition as Record<string, unknown>;
        // Told of no subgraph, the agent reads the version whole for it.
        const told = req.grantee.subgraphs(scope.o.id);
        // Told of some, it is named no other (Visibility.subgraphs).
        const view = viewOf(
          told.length
            ? { ...req.grantee.visibility(scope.o.id), subgraphs: told }
            : req.grantee.visibility(scope.o.id),
          toldOntology(String(def.ontology_toml || ""), told),
          String(def.mappings_toml || ""),
        );
        version.definition = {
          format: def.format,
          status: def.status,
          ontology_toml: view.ontologyToml,
          mappings_toml: view.mappingsToml,
        };
        version.generationId = "";
        version.documentSetIds = [];
        // Only the subgraphs its subgraph grants give anything of, as the
        // ontology's answer tells them (none with source grants alone), that
        // its view still declares: none once it is whole.
        const declared = (parseToml(view.ontologyToml).subgraphs ||
          {}) as Record<string, unknown>;
        version.subgraphs = (version.subgraphs || []).filter(
          (sg) => told.includes(sg.name || "") && (sg.name || "") in declared,
        );
      }
      return ok({ version } satisfies OntologyVersionResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}:set-current`,
    handle: (req) => {
      const scope = ontologyOf(req, true);
      if (!isScope(scope)) return scope;
      const body = (req.body ||
        {}) as Partial<SetCurrentOntologyVersionRequest>;
      if (!body.versionId)
        return fail("INVALID_ARGUMENT", "version id is required");
      const v = ontologyVersion(scope.o.id, body.versionId);
      if (!v) return fail("NOT_FOUND", "ontology version not found");
      // Compare-and-set: re-choosing the current version is a no-op.
      const current = state.current.get(scope.o.id) || "",
        expected = body.expectedCurrentVersionId || "";
      if (current !== expected)
        return fail(
          "FAILED_PRECONDITION",
          "the current ontology changed since you loaded it; reload and try again",
        );
      // A finding's Add this link moves the current load, which a running
      // subgraph reload of it is writing (L5).
      if (body.fillFinding && reloadRunning(scope.o.id))
        return fail(
          "FAILED_PRECONDITION",
          "a subgraph reload of this load is running; try once it ends",
        );
      state.current.set(scope.o.id, v.id);
      pruneDecisions(scope.o.id, v);
      // A finding's Add this link: the current load moves to the version,
      // by heal's own path, which says nothing of it here.
      if (body.fillFinding) {
        fillFinding(scope.o.id, body.fillFinding, v.id, v.version || 0);
        return ok({
          version: full(v),
          loadMove: null,
        } satisfies OntologyVersionResponse);
      }
      // Else the current load moves in place when the version differs from
      // the load's in its subgraphs only, also when it was current already.
      return ok({
        version: full(v),
        loadMove: moveLoadTo(scope.o.id, v.id),
      } satisfies OntologyVersionResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}:generate`,
    handle: (req) => {
      const scope = ontologyOf(req, true);
      if (!isScope(scope)) return scope;
      const { m, o } = scope;
      const body = (req.body || {}) as Partial<GenerateOntologyRequest>;
      const unset =
        aiRefusal(m.workspaceId) || allowanceRefusal(m.workspaceId, req);
      // The sample's draft is ready-made: no model drafts it.
      if (unset && !body.sample) return unset;
      const goal = (body.goal || "").trim(),
        wanted = body.connectorIds || [],
        none = body.noConnectors === true;
      if ([...goal].length > MAX_GOAL)
        return fail(
          "INVALID_ARGUMENT",
          `goal is longer than ${MAX_GOAL} characters`,
        );
      if (none && wanted.length)
        return fail(
          "INVALID_ARGUMENT",
          "connector_ids must be empty with no_connectors",
        );
      const sample = body.sample || "";
      if (body.loadWhenReady && sample)
        return fail(
          "INVALID_ARGUMENT",
          "a sample's draft is loaded by its tour: leave load_when_ready unset",
        );
      if (body.loadWhenReady && state.current.get(o.id))
        return fail(
          "FAILED_PRECONDITION",
          "load_when_ready drafts an ontology's first version: this one has a current version",
        );
      // As the WFE: a continue's loadWhenReady is checked as a first
      // draft's, before the continue itself.
      if (body.continueGenerationId)
        return continueDraft(req.principal.user.id, m.workspaceId, o.id, body);
      if (sample && sample !== "acme")
        return fail(
          "INVALID_ARGUMENT",
          `no sample is called ${JSON.stringify(sample)}`,
        );
      if (
        sample &&
        (wanted.length !== 1 ||
          (body.documentSetIds || []).length !== 1 ||
          (body.eventSources || []).length)
      )
        return fail(
          "INVALID_ARGUMENT",
          "a sample is drafted from its database and its documents: name its one connector and its one document set, and no event source",
        );
      // As the WFE checks: a running or holding plan, a live generation,
      // the connectors and their tables, then the sets.
      const mine = state.generations.filter((g) => g.ontologyId === o.id);
      mine.forEach(advance);
      if (planRuns(o.id)) return planLive(m.workspaceId);
      if (mine.some(holds)) return fail("ALREADY_EXISTS", LIVE_GENERATION);
      const resolved = draftSources(m.workspaceId, body, sample);
      if ("status" in resolved) return resolved;
      const { tables, documentSetIds, documents } = resolved;
      const createdAt = now();
      const g: StoredGeneration = {
        id: id("gen"),
        workspaceId: m.workspaceId,
        ontologyId: o.id,
        status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
        ...(goal ? { goal, title: draftTitle(goal) } : {}),
        ...(sample ? { sample, title: ACME_TITLE } : {}),
        ...(body.loadWhenReady ? { loadWhenReady: true } : {}),
        tables,
        documentSetIds,
        documents,
        baseVersionId: state.current.get(o.id) || "",
        attempts: 0,
        requestedByUserId: req.principal.user.id,
        createdAt,
        nextAttemptAt: createdAt,
      };
      letStoppedGo(o.id);
      state.generations.unshift(g);
      state.plans.set(g.id, {
        stepMs: knobs.ontologyStepMs ?? STEP_MS,
        outcome: knobs.ontologyOutcome ?? "succeed",
        stopsEarly: !!knobs.ontologyStopsEarly && !sample,
        // The sample's draft is ready-made: no agent asks.
        asks:
          !!knobs.ontologyQuestions &&
          !sample &&
          (knobs.ontologyQuestions === "time_zone"
            ? ZONE_QUESTIONS
            : ENGINE_QUESTIONS),
      });
      return ok({
        generation: generationOut(g),
      } satisfies OntologyGenerationResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/generations`,
    handle: (req) => {
      const scope = ontologyOf(req);
      if (!isScope(scope)) return scope;
      const generations = state.generations
        .filter((g) => g.ontologyId === scope.o.id)
        .slice(0, limitOf(req.query));
      generations.forEach(advance);
      return ok({
        generations: generations.map((g) => generationOut(g, { listed: true })),
      } satisfies ListOntologyGenerationsResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}/generations/{id}:answer`,
    handle: (req) => {
      const scope = ontologyOf(req, true);
      if (!isScope(scope)) return scope;
      const body = (req.body || {}) as Partial<AnswerOntologyGenerationRequest>;
      if (!Number.isInteger(body.round) || body.round! < 1)
        return fail(
          "INVALID_ARGUMENT",
          "round is required: the generation's question_round the answers are for",
        );
      const g = state.generations.find(
        (x) => x.ontologyId === scope.o.id && x.id === req.params.id,
      );
      if (!g) return fail("NOT_FOUND", "ontology generation not found");
      advance(g);
      if (g.status !== "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT")
        return fail(
          "FAILED_PRECONDITION",
          "this generation isn't waiting for answers",
        );
      if (body.round !== g.questionRound)
        return fail(
          "FAILED_PRECONDITION",
          `these answers are for round ${body.round ?? 0} of the agent's questions, and it waits on round ${g.questionRound}: read its questions again`,
        );
      const given = body.answers ?? [];
      // The answers, then an AI provider, as the backend checks them.
      const answers = checkAnswers(
        g.questions || [],
        given,
        body.useDefaults === true,
      );
      if (typeof answers === "string") return fail("INVALID_ARGUMENT", answers);
      const unset =
        aiRefusal(scope.m.workspaceId) ||
        allowanceRefusal(scope.m.workspaceId, req);
      if (unset) return unset;
      resume(g, answers);
      return ok({
        generation: generationOut(g),
      } satisfies OntologyGenerationResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}/generations/{id}:cancel`,
    handle: (req) => {
      const scope = ontologyOf(req, true);
      if (!isScope(scope)) return scope;
      const g = state.generations.find(
        (x) => x.ontologyId === scope.o.id && x.id === req.params.id,
      );
      if (!g) return fail("NOT_FOUND", "ontology generation not found");
      advance(g);
      if (!holds(g))
        return fail("FAILED_PRECONDITION", "this generation already ended");
      // A retry's error said Helix would run it again, which a cancelled
      // one never is: the backend's cancel clears it.
      Object.assign(g, {
        status: "ONTOLOGY_GENERATION_STATUS_CANCELLED",
        error: "",
        finishedAt: now(),
      });
      state.plans.delete(g.id);
      return ok({
        generation: generationOut(g),
      } satisfies OntologyGenerationResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/generations/{id}`,
    handle: (req) => {
      const scope = ontologyOf(req);
      if (!isScope(scope)) return scope;
      const g = state.generations.find(
        (x) => x.ontologyId === scope.o.id && x.id === req.params.id,
      );
      if (!g) return fail("NOT_FOUND", "ontology generation not found");
      advance(g);
      const generation = generationOut(g);
      // Only this read says how many of its workspace's own are ahead of a
      // queued one, as the WFE counts them (CountOntologyGenerationsAhead):
      // those running, and those queued to start earlier, by nextAttemptAt,
      // then id.
      if (g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED") {
        state.generations.forEach(advance);
        const due = (x: StoredGeneration) =>
          Date.parse(x.nextAttemptAt || x.createdAt!);
        generation.queueAhead = state.generations.filter(
          (x) =>
            x.workspaceId === g.workspaceId &&
            x.id !== g.id &&
            (x.status === "ONTOLOGY_GENERATION_STATUS_RUNNING" ||
              (x.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" &&
                (due(x) < due(g) || (due(x) === due(g) && x.id < g.id)))),
        ).length;
      }
      return ok({ generation } satisfies OntologyGenerationResponse);
    },
  },
];
