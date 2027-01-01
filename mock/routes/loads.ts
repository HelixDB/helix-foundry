import { createHash } from "node:crypto";
import {
  parseAgentEnrichments,
  parseAgentMappings,
  parseAgentOntology,
  readAgentBundle,
  ruleEvaluationRefusal,
  type AgentBinding,
} from "../../src/web/areas/ontology/model";
import { CREDITS_PER_PROFILE } from "../../src/web/areas/ontology/enrichment-fields";
import {
  decisions as saved,
  decisionsFor,
  inheritDocuments,
  holdsOne,
} from "../review-decisions";
import { FOUNDRY_NODES as N } from "../../src/shared/foundry-labels";
import { parse } from "smol-toml";
import type {
  DecisionApplied,
  FoundryEnrichmentStop,
  FoundryLoadEnrichment,
  FoundryLoadEnrichmentStatus,
  FoundryReviewDecision,
  CancelLoadResponse,
  CreateLoadRequest,
  DocumentReadOutcome,
  FoundryLoad,
  FoundryLoadConnector,
  FoundryLoadMove,
  FoundryLoadSource,
  FoundryLoadSubgraph,
  FoundryOntology,
  GraphJob,
  JobKind,
  JobPhase,
  JobStatus,
  ListLoadsResponse,
  LoadResponse,
  LoadOrigin,
  LoadStatus,
  ReadFoundryGraphRequest,
  ReadFoundryGraphResponse,
  ReloadFoundryLoadRequest,
  RetryLoadRequest,
} from "../../src/shared/wfe";
import { andList } from "../../src/web/areas/documents/model";
import { subgraphName } from "../../src/web/areas/ontology/subgraphs";
import { versionFormat } from "../../src/web/areas/ontology/format";
import {
  reextractRoutes,
  rereadSetIds,
} from "../../src/web/areas/ontology/reload-model";
import { reloadReads, type ReloadReads } from "../subgraph-reads";
import { HelixDateTime, type Value } from "../graph/store";
import stripeRows from "../fixtures/stripe-rows.json";
import { PEOPLE, type PersonRow } from "../fixtures/sales-graph";
import {
  MODEL,
  VERIFIER,
  applyProfiles,
  decideValue,
  extractDocument,
  ingestChunk,
  joinKey,
  markLoad,
  releaseReview,
  withdrawRelease,
  type EnrichmentBinding,
  type ExtractOntology,
  type ProfileRow,
  type ReleaseWrite,
  type Row,
  type UndoableLink,
  type WeakLink,
} from "../graph/extract";
import {
  answer,
  compile,
  evaluate,
  readsOf,
  sweepViolations,
} from "../graph/rules";
import { isRouted, scopeFor } from "../graph/scope";
import { toldOntology, viewOf, type View } from "../graph/view";
import {
  fail,
  id,
  now,
  ok,
  type MockReply,
  type MockRequest,
  type MockRoute,
} from "../http";
import { PROD_STAMP, config, onReset, LOCAL_TOKEN } from "../state";
import { tracked } from "./workflows";
import { aiUsedUp, allowanceRefusal, usedUpWords } from "../allowance";
import { aiModel } from "./ai";
import { isFoundryPro, stopped } from "./billing";
import { connectionName, storedConnector, workspaceConnectors } from "./data";
import { slackTableRows } from "./data-sources";
import {
  beforeRead,
  gatedQueries,
  startingRefuses,
  tenantGraph,
} from "./databases";
import {
  documentSets,
  dropExtractions,
  joinLoad,
  loadDocumentSets,
  countRelease,
  countWithdraw,
  loadDocuments,
  setExtraction,
  loadModelReads,
  uploadedIn,
  wakeReads,
} from "./documents";
import {
  charge,
  enrichmentAllowed,
  enrichmentFlagOn,
  enrichmentKnobs,
  fakeEnrich,
  headroom,
  lastTurnedOff,
  planLookups,
  previousResults,
  publishResults,
  reserve,
  type Lookup,
  type Person,
  type Result,
} from "./enrichment";
import {
  isScope,
  ontologyById,
  ontologyOf,
  type StoredOntology,
} from "./ontologies";
import {
  currentVersionOf,
  generationsEnded,
  ontologyVersion,
  splitSubgraphsOn,
  versionInputs,
  versionScope,
} from "./ontology";
import { fillGivenUp, fillMoving } from "./heal-fills";
import { sourceId } from "./ontology-agent";

// An ontology's loads, as the backend's foundry-graph-worker runs them. A
// load is one write of a version
// into the ontology's database: its id is its load job's, and everything it
// writes carries that id as `foundry_load` (../graph/store.ts LoadGraph), so
// several loads, of one version or several, sit side by side.
//
// Jobs, one live per ontology:
// - load: ingests the version's mapped tables, then reads its documents
//   (the uploaded documents of the version's scope, ./documents.ts
//   joinLoad), then finishes, after reading any that joined meanwhile. It ends the load ready (and current), partial
//   (current only when nothing else is) or failed.
// - extract: reads documents the current load hasn't read, queued by an
//   upload or move into a set its version reads (documentArrived), by a
//   connector's sync writing one, or by making a load current. An API
//   source's documents (a set with an allowance) never join a load a
//   person's job is writing: its end owes the extract that reads them.
// - either, with the workspace's AI used up (../allowance.ts): it stops with
//   what it has, budget_exhausted, its load partial, and goes on by itself
//   once there is more (wakeForAllowance). A person who asks for a load that
//   would read documents is refused.
// - delete: removes one load that is deleting, oldest first, once nothing
//   else runs; a new load stops it and it runs again after.
// When a job ends: retention (the current load, one to roll back to and the
// newest others, five in all, keep; the rest start deleting), then an
// extract owed to the current load (an upload or set-current while a job
// ran), else a delete.
//
// The tables load a fixed set of Acme's Stripe rows (64 customers and 65
// invoices: the three the seeded contract can name, then
// fixtures/stripe-rows.json) for mappings that read Stripe's customers and
// invoices (a datetime prop its mapping parses from a column, such as
// `created`, as Helix's DateTime, as the agent writes every datetime);
// other tables load nothing. A PDF is read as plain text, the
// text its read gave; one whose read failed (a scanned PDF has no text) is
// recorded failed with the read's code, for good, without a model call, and
// one still being read waits for its read (./documents.ts wakeReads). Each
// phase takes `loadStepMs` (one step per document). Test knobs through POST /__mock/config: `loadOutcome` "fail"
// (the ingest fails), "sources_changed" (the tables were re-synced while the
// load ran), "timeout" (its attempts run out once its tables are in, so it
// can be continued) or "budget_exhausted" (the spending cap stops it after
// one document), `documentOutcome` "fail" (the model fails every document on
// the provider's quota: the load fails, none read) or "store_fail" (the
// database fails to store each, retryably: the load is ready),
// `documentUnmatched` (a sentence stating a relationship no link covers,
// such as "supplies", is an "unmatched" review), `documentLinked` (a name no
// row holds exactly links to its first candidate that way, "adjudicated",
// "legal_form", "part_name" or "own_name", with that link's review),
// `documentHeld` (what becomes of a hedged claim, ../graph/extract.ts) and
// `deleteOutcome` "fail" (a delete fails for good: delete_failed). A
// database still starting (`startingQueries` in ./databases.ts) refuses an
// ingest's first write: the attempt fails, and the load waits, queued with
// the worker's words, to try again three steps later. `indexesPending` n
// has the next n ingests find an index still building, which waits so too.
// `rowsLeftOut` n has a load read alone say its tables left n rows out.
//
// A load of a version with an [enrichments] item looks people up at its
// first step: it plans from the people the mappings
// read (the Shop database's public.people, fixtures/sales-graph.ts), carrying
// forward what the ontology's newest results found; with nobody to look up,
// or lookups not allowed (the operators' flag off, no Pro, no credits), it
// goes on with what it carried. Otherwise the job parks, queued, while
// ./enrichment.ts's fake worker waits a step for a slot, then looks people
// up a batch a step (`enrichmentStepMs`), and wakes it with the profiles to
// apply. The tables load with them: each binds its person by email or
// LinkedIn URL. Without consent the step is `off`, and applies nothing.
// Stopping a queued step ends it at once, a running one after its batch.
//
// A load or extract that wrote ends with a sweep of the version's
// constraints (../graph/rules.ts), which brings the load's FoundryViolation
// records up to date. POST .../loads/{loadId}:read answers the engine's
// reads over the load with the version's rules evaluated, refusing reads
// that don't fit the engine's schema; `readErrors` ({"derived:covers":
// "budget"}, or "violations") fails that part of entity reads with that
// code (budget, hub or invalid).
//
// Making a version current may move the current load to it in place
// (moveCurrentLoad, the L2 contract's 4.4): when the two versions differ in
// their subgraphs only, the load is read at the new version from then on,
// with no job and nothing written to the graph. The graph's marker still
// records the version the load was written at, so the load keeps that
// (`markerVersionId`) and every later write into it carries that version's
// label (engineLabel), as the backend sends the marker's; what people see
// (a load's `version` and `versionId`) is the version it is read at.

type Outcome =
  | "succeed"
  | "fail"
  | "sources_changed"
  | "timeout"
  | "budget_exhausted";
/**
 * How the next reloads end (`reloadOutcome`): `fail`, refused before
 * writing (untouched: nothing follows); `interrupted`, stopped after it may
 * have written, so a full refresh load of its version is queued; a remap's
 * `not_confined` or `outside_selection`, the engine's refusals (untouched);
 * `budget_exhausted`, its documents stopped by the job's cap.
 */
type ReloadOutcome =
  | "fail"
  | "interrupted"
  | "not_confined"
  | "outside_selection"
  | "budget_exhausted";
type Knobs = {
  loadStepMs?: number;
  loadOutcome?: Outcome;
  documentOutcome?: "succeed" | "fail" | "store_fail";
  // A name no row holds exactly links to its first candidate this way, with
  // that link's review.
  documentLinked?: UndoableLink;
  // Sentences stating a relationship no link covers are "unmatched" reviews.
  documentUnmatched?: boolean;
  documentHeld?:
    | "refused"
    | WeakLink
    | "differs"
    | "unverified"
    | "one_end"
    | "no_statement"
    | "conflict";
  deleteOutcome?: "succeed" | "fail";
  // What the engine says of an approval taken back (contract 4.16.0) in
  // place of `withdrawn`: `not_written` (the load holds nothing it wrote,
  // and nothing changes), or a refusal (`differs`, `too_large`: what it
  // wrote stays).
  withdrawOutcome?: "not_written" | "differs" | "too_large";
  // The load holds each approved claim's document with other text than the
  // one a resend sends (contract 4.17.0): the engine refuses an approval in
  // place as `document_changed`. A new load reads the text afresh.
  documentChanged?: boolean;
  // What the engine says, in place, of a person's resolve of a name of a
  // document the load holds (contract 4.22.0): `not_replayed`, the default,
  // as for every load read before names could be settled in place (prompt
  // 9), so the next load applies it; `written`, which takes away the
  // document's reviews asking about the name, and, for a chosen record, the
  // other documents' too; `unconfirmed`, its job failing before it said
  // (`job_failed`); or another refusal.
  nameInPlace?:
    | "written"
    | "not_replayed"
    | "unconfirmed"
    | "bound"
    | "collides"
    | "not_asked";
  readErrors?: Record<string, "budget" | "hub" | "invalid">;
  // The next n reads find every read slot taken.
  readsBusy?: number;
  // The next n ingests find an index still building.
  indexesPending?: number;
  // ./ontologies.ts: the caller can't read the ontology's database.
  ontologyDatabaseHidden?: boolean;
  // How many customers only Stripe's invoices table states: a load written
  // with it set bills them, and its version's invoices mapping creates them
  // (`missing = "create"`), so Customer has two sources.
  invoiceOnlyCustomers?: number;
  // How many rows each load's tables left out, as a load read alone says:
  // repeats of the first mapping's key, equal once trimmed.
  rowsLeftOut?: number;
  // Subgraph reloads (the Subgraph reloads section below). How reloads
  // queued from now on end; false: foundry.graph.remap_in_place off (no
  // `remapVersionId`, and a reload with a `versionId` is refused); by
  // subgraph, tables synced since the load's snapshots and documents its
  // routes wait for (a reload of it that writes clears the first, one that
  // succeeds the second), why it can't be reloaded (refused too), and rows
  // the next reload of it leaves waiting for entities another subgraph
  // removed.
  reloadOutcome?: ReloadOutcome;
  remapInPlace?: boolean;
  tablesBehind?: Record<string, number>;
  documentsWaiting?: Record<string, number>;
  reloadBlocked?: Record<string, string>;
  reloadUnsettled?: Record<string, number>;
  // By table, the days loads cover of it and the periods it is short of rows
  // in, as the backend's connectors record them; unknown for any other.
  loadCoverage?: Record<
    string,
    Pick<FoundryLoadSource, "coveredFrom" | "coveredThrough" | "short">
  >;
};
const knobs = config as typeof config & Knobs;
const STEP_MS = 1200,
  DOCUMENT_USD_MICROS = 18_400,
  // A load's cap (foundry.graph.max_job_usd): dev's $20, or prod's $10; an
  // install's $100.
  LOAD_CAP_MICROS = LOCAL_TOKEN
    ? 100_000_000
    : PROD_STAMP
      ? 10_000_000
      : 20_000_000,
  // The current load, one to roll back to and the newest others, in all
  // (foundry.graph.retain_loads).
  RETAIN_LOADS = 5,
  // The attempts a job gets at a failure a retry may fix
  // (foundry.graph.max_attempts).
  MAX_ATTEMPTS = 5;

/** A foundry_loads row; a deleted one stays for the month's spend. */
type StoredLoad = {
  id: string;
  workspaceId: string;
  ontologyId: string;
  tenantId: string;
  // The version it is read at.
  versionId: string;
  // The version the graph's marker records, set exactly while it differs
  // from `versionId`: a set-current moved the load in place since.
  markerVersionId?: string;
  clientToken: string;
  // user, or staged: written beside the current load and never made current
  // by its end; :set-current makes it user. The mock's only refresh is the
  // full load a reload that may have written queues in its place.
  origin: LoadOrigin;
  status: LoadStatus | "deleted";
  createdAt: string;
  finishedAt: string | null;
  // The ontology's decisions when it was created: what every document read
  // into it applies.
  decisions: FoundryReviewDecision[];
  // Its People enrichment step, once its job planned one.
  enrichment?: StoredEnrichment;
  // The snapshot (a table's syncedAt) it holds of each connector table it
  // read, by pinKey: what its load job read, then what reloads brought up
  // to date. Empty for a load that recorded none (foundry_load_sources).
  pins: Map<string, string>;
};

/** How a step ends: done, partial for a reason, or cancelled (publishing nothing). */
type StepEnd =
  | { status: "done" | "cancelled" }
  | { status: "partial"; stoppedBy: FoundryEnrichmentStop };
/** Where a step is: live, or how it ended. Only a partial step has a reason. */
type StepState =
  | { status: Exclude<FoundryLoadEnrichmentStatus, StepEnd["status"]> }
  | StepEnd;

/**
 * A load's People enrichment step: what the WFE says of it (its int64
 * counts as numbers here), and the worker's state.
 */
type StoredEnrichment = {
  state: StepState;
  counts: Record<
    Exclude<
      keyof FoundryLoadEnrichment,
      "status" | "stoppedBy" | "credits" | "publishedAt"
    >,
    number
  >;
  credits: number;
  publishedAt: string | null;
  item: EnrichmentBinding;
  // Whom it still looks up, and the results: those carried first.
  queue: Lookup[];
  results: Result[];
  carriedResults: number;
  // The profiles the load applies, once published.
  profiles: ProfileRow[];
  // When the worker next acts, when an unclaimed step gives up (ms), and
  // the credits it holds back.
  at: number;
  claimBy: number;
  reserved: number;
  stop: boolean;
  stepMs: number;
  outcome?: (typeof enrichmentKnobs)["enrichmentOutcome"];
};

/**
 * Whose work a job is (its requested_by_user_id): a person's (a load, a
 * load's delete, or the extract an upload, a move or making a load current
 * queues), or no one's (the extract a job's end owes, a connector sync's, a
 * load without profiles, a delete a job's end chains).
 */
type RequestedBy = "person" | "system";
/**
 * Whose work a document's arrival is (model.FoundryDocumentFanOut): a
 * person's upload, move or read ("person"), a connector sync's ("sync"), or
 * a sync's of a set with an allowance ("allowance": SystemOnly), which is
 * no one's either and never joins a load a person's job is writing.
 */
export type Arrival = "person" | "sync" | "allowance";

type StoredJob = {
  id: string;
  loadId: string;
  workspaceId: string;
  ontologyId: string;
  tenantId: string;
  kind: JobKind;
  requestedBy: RequestedBy;
  versionId: string;
  status: JobStatus;
  phase: JobPhase;
  // When the current step started, in ms.
  at: number;
  chunksDone: number;
  documentsDone: number;
  documentsTotal: number;
  queue: string[];
  usdMicros: number;
  error: string;
  // The attempts Helix's billing gate turned away (./databases.ts helixGate).
  gated: number;
  createdAt: string;
  startedAt: string | null;
  finishedAt: string | null;
  plan: {
    stepMs: number;
    outcome: Outcome;
    documentOutcome: "succeed" | "fail" | "store_fail";
    deleteOutcome: "succeed" | "fail";
  };
  // The client token of the :retry that queued it; unset on every other job.
  retryToken?: string;
  // A load job that failed for a reason that may pass: its load can be
  // continued.
  continuable?: boolean;
  // It stopped for the workspace's AI, used up, with documents to read.
  awaitsAllowance?: boolean;
  // A reload's: what it asked and pinned (StoredReload); unset on every
  // other kind.
  reload?: StoredReload;
};

/**
 * A reload job's request and plan: its selection (sorted), the version a
 * remap moves the load from, its client token, the snapshots it pins of
 * the tables its selection reads (by pinKey), how it ends, and the rows it
 * left waiting for entities another subgraph removed, by subgraph.
 */
type StoredReload = {
  subgraphs: string[];
  from?: string;
  clientToken: string;
  fresh: Map<string, string>;
  outcome?: ReloadOutcome;
  unsettled: Record<string, number>;
};

const state = {
  loads: [] as StoredLoad[],
  jobs: [] as StoredJob[],
  // The current load of each ontology, by ontology id.
  current: new Map<string, string>(),
  // Ontologies owed an extract of their current load once the live job ends.
  owed: new Set<string>(),
  // Ontologies owed a load without profiles (consent was turned off).
  purgesOwed: new Set<string>(),
  // What became of each release decision in each load, by load and decision
  // id (appliedKey), and the approvals waiting to be applied.
  applied: new Map<string, DecisionApplied>(),
  resends: [] as { loadId: string; decisionId: string; due: number }[],
  // What each approval a load wrote put in its graph, by load and decision
  // id (appliedKey), which taking it back undoes.
  written: new Map<string, ReleaseWrite>(),
  // The loads that owe the engine their value decisions again: a resend job
  // sends them. What each property held before a value was decided in place
  // (`was`, by load and property), and the properties whose decision a load
  // no longer sends (`withdrawn`, by load). The id of the decision the
  // engine keeps for each property a job sent it (`kept`, by load and
  // property): it keeps a decision once, by its id.
  valuesOwed: new Set<string>(),
  was: new Map<string, { value?: Value }>(),
  withdrawn: new Map<string, Chosen[]>(),
  kept: new Map<string, string>(),
  // The documents of each load a remap owes a read again (its `remap`
  // resends), by load id: they count as waiting until a job reads them.
  rereads: new Map<string, Set<string>>(),
  // The full refresh load a reload's failure queued, by the reload's job id.
  refreshes: new Map<string, string>(),
};
onReset(() => {
  state.loads = [];
  state.jobs = [];
  state.applied.clear();
  state.resends = [];
  state.written.clear();
  state.valuesOwed.clear();
  state.was.clear();
  state.withdrawn.clear();
  state.kept.clear();
  state.current.clear();
  state.owed.clear();
  state.purgesOwed.clear();
  state.rereads.clear();
  state.refreshes.clear();
  delete knobs.reloadOutcome;
  delete knobs.remapInPlace;
  delete knobs.tablesBehind;
  delete knobs.documentsWaiting;
  delete knobs.reloadBlocked;
  delete knobs.reloadUnsettled;
  delete knobs.loadCoverage;
  delete knobs.loadStepMs;
  delete knobs.loadOutcome;
  delete knobs.documentOutcome;
  delete knobs.documentLinked;
  delete knobs.documentHeld;
  delete knobs.documentUnmatched;
  delete knobs.deleteOutcome;
  delete knobs.withdrawOutcome;
  delete knobs.documentChanged;
  delete knobs.readErrors;
  delete knobs.readsBusy;
  delete knobs.indexesPending;
  delete knobs.invoiceOnlyCustomers;
  delete knobs.rowsLeftOut;
  delete knobs.nameInPlace;
});

const live = (j: StoredJob) => j.status === "queued" || j.status === "running";
const iso = (ms: number) => new Date(ms).toISOString();
const loadsOf = (ontologyId: string) =>
  state.loads.filter(
    (l) => l.ontologyId === ontologyId && l.status !== "deleted",
  );
const jobsOf = (ontologyId: string) =>
  state.jobs.filter((j) => j.ontologyId === ontologyId);
const loadById = (loadId: string) =>
  state.loads.find((l) => l.id === loadId && l.status !== "deleted");
/** The version a load of any status but deleted writes. */
export const loadVersionId = (loadId: string) => loadById(loadId)?.versionId;
/** The newest job that wrote a load: its first, or one that continued it. */
const loadJob = (l: StoredLoad) =>
  state.jobs.find((j) => j.loadId === l.id && j.kind === "load");
/**
 * As the backend's FoundryLoad.Superseded: a newer current load took the
 * place of `l`, a person's. A staged load's end replaces nothing.
 */
const superseded = (l: StoredLoad) => {
  const loads = loadsOf(l.ontologyId),
    current = loads.findIndex((x) => x.id === currentLoadId(l.ontologyId));
  return l.origin !== "staged" && current >= 0 && current < loads.indexOf(l);
};
/** As the backend's FoundryLoad.Continuable: whether :retry may take it. */
const continuable = (l: StoredLoad) =>
  l.status === "failed"
    ? !!loadJob(l)?.continuable && !superseded(l)
    : l.status === "partial" &&
      !state.jobs.some((j) => j.loadId === l.id && live(j));
/** A staged load still waiting to be made current or discarded. */
const pendingStaged = (l: StoredLoad) =>
  l.origin === "staged" &&
  (l.status === "writing" || l.status === "ready" || l.status === "partial");
/**
 * The ontology's staged load that is writing, ready or partial, if any: the
 * review summary's and the review pages' (./review-cards.ts).
 */
export const stagedLoad = (ontologyId: string) => {
  advanceLoads(ontologyId);
  return loadsOf(ontologyId).find(pendingStaged);
};
const versionName = (j: { ontologyId: string; versionId: string }) =>
  `foundry-v${ontologyVersion(j.ontologyId, j.versionId)?.version ?? 0}`;
/**
 * The label every write into a load carries, which its marker in the graph
 * must hold (../graph/extract.ts markLoad): the version it was written at,
 * which a move in place leaves behind the version it is read at.
 */
const engineLabel = (l: Pick<StoredLoad, "ontologyId" | "versionId" | "id">) =>
  versionName({
    ontologyId: l.ontologyId,
    versionId: loadById(l.id)?.markerVersionId ?? l.versionId,
  });
/** A job's load, as engineLabel takes it: its own id is its job's. */
const loadOf = (j: StoredJob) => ({ ...j, id: j.loadId });
/**
 * Adds to a load the documents its version's scope holds now, or only
 * `documentId` of them.
 */
const joinScope = (l: StoredLoad, documentId?: string) =>
  joinLoad(
    l.id,
    l.workspaceId,
    versionScope(l.ontologyId, l.versionId),
    documentId,
  );

/** A load of the ontology that isn't deleted, as it stands now. */
export const ontologyLoad = (ontologyId: string, loadId: string) => {
  advanceLoads(ontologyId);
  return loadById(loadId)?.ontologyId === ontologyId
    ? loadById(loadId)
    : undefined;
};

/**
 * An ontology's loads that ended, oldest first, with their status: what a
 * workflow's load_ready trigger looks for (./automations.ts).
 */
export function loadsEnded(ontologyId: string) {
  advanceLoads(ontologyId);
  return state.loads
    .filter((l) => l.ontologyId === ontologyId && l.finishedAt)
    .map((l) => ({
      id: l.id,
      at: Date.parse(l.finishedAt!),
      outcome: l.status,
    }))
    .sort((a, b) => a.at - b.at);
}

/** An ontology's current load's id, if it has one. */
export const currentLoadId = (ontologyId: string) =>
  state.current.get(ontologyId);

// A person's approval of a held claim applies to the current load at once,
// as the backend's resend job does (store/foundry_resends.go): the decision joins the
// load's own list, waits a job's step, then the review is written as its
// fact, or stays held for a reason. What became of each decision is kept by
// load and decision id. The mock applies only what is settled on the current
// load: an approval saved while another load was being written is not
// carried to it, so its card offers to approve it again. Removing an
// approval the current load wrote takes it back (contract 4.16.0): its copy
// becomes a withdraw, which a job's step later undoes what the release wrote
// (withdrawRelease), so the claim is held again, unless `withdrawOutcome`
// says otherwise.

type Release = Extract<FoundryReviewDecision, { kind: "release" }>;
type Resolve = Extract<FoundryReviewDecision, { kind: "resolve" }>;

/**
 * Joins a resolve decision just settled to the ontology's current load, in
 * place of any the load holds of its name in its document, to be settled in
 * place a job's step from now (contract 4.22.0).
 */
export function owePendingResolve(ontologyId: string, d: Resolve) {
  const l = loadById(currentLoadId(ontologyId) || "");
  if (!l) return;
  l.decisions = [
    ...l.decisions.filter(
      (x) =>
        !(
          x.kind === "resolve" &&
          x.type === d.type &&
          x.docId === d.docId &&
          x.normName === d.normName
        ),
    ),
    d,
  ];
  state.applied.set(appliedKey(l.id, d.id), { status: "pending" });
  state.resends.push({
    loadId: l.id,
    decisionId: d.id,
    due: Date.now() + (knobs.loadStepMs ?? STEP_MS),
  });
}

/**
 * Drops a removed resolve's copy from the current load while it waits, as
 * the backend does: it is never settled.
 */
export function forgetResolve(ontologyId: string, decisionId: string) {
  const l = loadById(currentLoadId(ontologyId) || "");
  if (
    !l ||
    !l.decisions.some((x) => x.kind === "resolve" && x.id === decisionId) ||
    state.applied.get(appliedKey(l.id, decisionId))?.status !== "pending"
  )
    return;
  l.decisions = l.decisions.filter(
    (x) => !(x.kind === "resolve" && x.id === decisionId),
  );
  state.applied.delete(appliedKey(l.id, decisionId));
}

/**
 * Settles a resolve in place, as the engine does by replaying the document's
 * saved model work (`nameInPlace`): written takes away the reviews asking
 * about the name, in its document and, for a chosen record (an alias), in
 * every other document of the load. The facts the name held back are the
 * next load's here: the mock reads no document again in place.
 */
function settleName(l: StoredLoad, d: Resolve, at: number) {
  const said = knobs.nameInPlace ?? "not_replayed";
  if (said === "unconfirmed") {
    state.applied.set(appliedKey(l.id, d.id), {
      status: "unconfirmed",
      reason: "job_failed",
    });
    return;
  }
  if (said !== "written") {
    state.applied.set(appliedKey(l.id, d.id), {
      status: "refused",
      reason: said,
      at: iso(at),
    });
    return;
  }
  const g = tenantGraph(l.tenantId).view(l.id);
  for (const n of [...g.nodes()].filter(
    (n) =>
      n.label === N.Review &&
      n.props.type === d.type &&
      n.props.norm_name === d.normName &&
      ["unresolved", "ambiguous", "collision", "identifier_conflict"].includes(
        String(n.props.reason),
      ) &&
      (n.props.doc_id === d.docId || d.entityKey !== undefined),
  ))
    g.graph.removeNode(n.id);
  state.applied.set(appliedKey(l.id, d.id), {
    status: "written",
    at: iso(at),
  });
}
type Withdraw = Extract<FoundryReviewDecision, { kind: "withdraw" }>;
/** A release decision's review in a load's graph, if the load holds it. */
function heldReview(l: StoredLoad, d: Release) {
  const g = tenantGraph(l.tenantId).view(l.id);
  const at = [...g.nodes()].filter(
    (n) =>
      n.label === N.Review &&
      n.props.doc_id === d.docId &&
      n.props.section === d.claimSection &&
      n.props.start === d.claimStart &&
      n.props.end === d.claimEnd &&
      typeof n.props.statement === "string",
  );
  // By its key, or, as the engine binds a release whose key names no review
  // of its document (contract 4.14.0), by the statement it read there.
  return (
    at.find((n) => n.props.claim_key === d.claimKey) ??
    (g.find(N.Review, "claim_key", d.claimKey)
      ? undefined
      : at.find(
          (n) =>
            createHash("sha256")
              .update(`${n.props.suggested_link}\u001f${n.props.statement}`)
              .digest("hex") === d.statementHash,
        ))
  );
}

/**
 * Why the engine would keep an approved claim held, from what the mock was
 * told to make of hedged claims (`documentHeld`), or, applied in place
 * (`inPlace`), of the text a resend sends (`documentChanged`): none when it
 * writes it. A new load reads the text afresh.
 */
const refusal = (inPlace = false) => {
  if (inPlace && knobs.documentChanged) return "document_changed";
  switch (knobs.documentHeld) {
    case "refused":
      return "conflict";
    // The engine's word for a name linked on less than a name is the link's.
    case "legal_form":
    case "part_name":
    case "own_name":
    case "differs":
      return knobs.documentHeld;
    default:
      return undefined;
  }
};

const appliedKey = (loadId: string, decisionId: string) =>
  `${loadId}\u001f${decisionId}`;

/**
 * Says what a load made of a release decision of a document it just read:
 * written when no review of it is left, refused when one is.
 */
function recordRelease(l: StoredLoad, d: Release, at: number, inPlace = false) {
  state.applied.set(appliedKey(l.id, d.id), {
    ...(heldReview(l, d)
      ? { status: "refused", reason: refusal(inPlace) ?? "changed" }
      : { status: "written" }),
    at: iso(at),
  });
}

/**
 * Joins a release decision just settled to the ontology's current load, to
 * be applied a job's step from now.
 */
export function owePendingRelease(ontologyId: string, d: Release) {
  const l = loadById(currentLoadId(ontologyId) || "");
  if (!l) return;
  l.decisions = [...l.decisions.filter((x) => x.id !== d.id), d];
  state.applied.set(appliedKey(l.id, d.id), { status: "pending" });
  state.resends.push({
    loadId: l.id,
    decisionId: d.id,
    due: Date.now() + (knobs.loadStepMs ?? STEP_MS),
  });
}

/** Applies the approvals whose step has passed, each to the load it joined. */
function applyReleases(ontologyId: string, now = Date.now()) {
  // A deleted load's are dropped with whichever ontology is read next.
  const due = state.resends.filter(
    (r) =>
      r.due <= now &&
      (loadById(r.loadId)?.ontologyId ?? ontologyId) === ontologyId,
  );
  if (!due.length) return;
  state.resends = state.resends.filter((r) => !due.includes(r));
  for (const r of due) {
    const l = loadById(r.loadId);
    const d = l?.decisions.find(
      (x): x is Release | Withdraw | Resolve =>
        x.id === r.decisionId &&
        (x.kind === "release" || x.kind === "withdraw" || x.kind === "resolve"),
    );
    // Taken back, or its load deleted, before it was applied.
    if (!l || !d) continue;
    if (d.kind === "resolve") {
      settleName(l, d, r.due);
      continue;
    }
    if (d.kind === "withdraw") {
      takeBack(l, d, r.due);
      continue;
    }
    const review = heldReview(l, d);
    if (review && !refusal(true)) {
      const def = ontologyVersion(l.ontologyId, l.versionId)?.definition;
      const w = releaseReview(
        tenantGraph(l.tenantId).view(l.id),
        review.id,
        engineLabel(l),
        holdsOne(def, String(review.props.suggested_link)) ? d : undefined,
      );
      if (w) state.written.set(appliedKey(l.id, d.id), w);
      countRelease(l.id, d.docId);
    }
    recordRelease(l, d, r.due, true);
  }
}

/**
 * Carries out a withdraw, as the engine does before it reads any document:
 * what the approval wrote is undone and its claim held again (`withdrawn`);
 * with nothing it wrote in the load, `not_written`; `withdrawOutcome` may
 * refuse it instead, and then what it wrote stays.
 */
function takeBack(l: StoredLoad, d: Withdraw, at: number) {
  const key = appliedKey(l.id, d.id),
    w = state.written.get(key),
    forced = knobs.withdrawOutcome;
  let applied: DecisionApplied;
  if (forced === "differs" || forced === "too_large")
    applied = { status: "refused", reason: forced };
  else if (!w || forced === "not_written") applied = { status: "not_written" };
  else {
    withdrawRelease(tenantGraph(l.tenantId).view(l.id), w);
    state.written.delete(key);
    countWithdraw(l.id, d.docId);
    applied = { status: "withdrawn" };
  }
  state.applied.set(key, { ...applied, at: iso(at) });
}

/**
 * What became of a decision in the ontology's current load: unset for one
 * that load's list doesn't hold, and for a reject; a resolve the load read
 * when it was made has the empty status.
 */
export function appliedOf(ontologyId: string, d: FoundryReviewDecision) {
  const l = loadById(currentLoadId(ontologyId) || "");
  if (d.kind === "reject" || !l?.decisions.some((x) => x.id === d.id))
    return undefined;
  const applied = state.applied.get(appliedKey(l.id, d.id)) ?? {
    status: "" as const,
  };
  // The mock writes an approval only in a job's step it records, so it may
  // have written one exactly when it says so (the backend's takes_back).
  return d.kind === "release" && applied.status === "written"
    ? { ...applied, takesBack: true }
    : applied;
}

/**
 * Takes a removed release decision back from the current load's list. One
 * that load wrote becomes a withdraw (contract 4.16.0), carried out a job's
 * step from now; any other leaves the list, as nothing of it is in the load,
 * and a later approval of its document must not send it again.
 */
export function forgetRelease(ontologyId: string, decisionId: string) {
  const l = loadById(currentLoadId(ontologyId) || "");
  if (!l?.decisions.some((x) => x.id === decisionId && x.kind === "release"))
    return;
  const key = appliedKey(l.id, decisionId);
  if (state.applied.get(key)?.status === "written") {
    l.decisions = l.decisions.map((x) =>
      x.id === decisionId && x.kind === "release"
        ? { ...x, kind: "withdraw" }
        : x,
    );
    state.applied.set(key, { status: "pending" });
    state.resends.push({
      loadId: l.id,
      decisionId,
      due: Date.now() + (knobs.loadStepMs ?? STEP_MS),
    });
    return;
  }
  l.decisions = l.decisions.filter((x) => x.id !== decisionId);
  state.applied.delete(key);
}

/**
 * The current load's withdraws, which the decisions list shows with what
 * became of each while that load is current.
 */
export function currentWithdraws(ontologyId: string): Withdraw[] {
  const l = loadById(currentLoadId(ontologyId) || "");
  return (l?.decisions ?? []).filter(
    (x): x is Withdraw => x.kind === "withdraw",
  );
}
// A value a person chose applies to the current load at once, as the
// backend's does (store/foundry_resends.go): the decision joins the load's
// own list as pending, and a resend job sends the load its decisions. The
// job takes two steps; with another job live it waits for that job's end.
// When it ends, each decided property holds its value, each property whose
// decision was removed goes back to what it held, and the decisions that
// waited are applied. A job that fails (`loadOutcome` "fail") leaves them
// unconfirmed. A property review stays in the load: it was written when its
// document was read. A decision made, changed or removed while another load
// was current reaches a load when it becomes current by a job's end. As the
// engine does, the job keeps a decision once, by its id: one sent again
// under an id it holds sets nothing, whatever its value, which is why a
// changed value is a new decision (`mock/routes/reviews.ts` `save`).

type Chosen = Extract<FoundryReviewDecision, { kind: "prop" }>;
/** A property a value decision decides. */
type Decided = Pick<Chosen, "type" | "entityKey" | "prop">;
const sameProperty = (a: Decided, b: Decided) =>
  a.type === b.type && a.entityKey === b.entityKey && a.prop === b.prop;
const propertyKey = (loadId: string, d: Decided) =>
  [loadId, d.type, d.entityKey, d.prop].join("\u001f");

/**
 * The load's copies of a property's decision: the one it sends and those
 * taken back it still holds the value of.
 */
const propertyCopies = (l: StoredLoad, d: Decided): Chosen[] =>
  [
    ...l.decisions.filter((x): x is Chosen => x.kind === "prop"),
    ...(state.withdrawn.get(l.id) || []),
  ].filter((x) => sameProperty(x, d));

/** Has a load owe its decisions, and queues the resend when nothing is in its way. */
function oweValues(l: StoredLoad) {
  state.valuesOwed.add(l.id);
  if (currentLoadId(l.ontologyId) !== l.id) return;
  // A live job's end queues it; a queued resend sends the list as it then is.
  if (jobsOf(l.ontologyId).some(live)) return;
  create(l.ontologyId, l, "resend", "person");
}

/**
 * Joins a value decision just settled to the ontology's current load, in
 * place of any the load holds for its property, to be sent by a resend job.
 * It is decided from what those were too (SettleFoundryValue): the
 * property's decision it replaces or stands as (`prior`), and the load's
 * copies of the property, one taken back that the load still holds included.
 */
export function owePendingValue(ontologyId: string, d: Chosen, prior?: string) {
  const l = loadById(currentLoadId(ontologyId) || "");
  inheritDocuments(d.id, [
    ...(prior ? [prior] : []),
    ...(l ? propertyCopies(l, d).map((x) => x.id) : []),
  ]);
  if (!l) return;
  l.decisions = [
    ...l.decisions.filter((x) => !(x.kind === "prop" && sameProperty(x, d))),
    d,
  ];
  state.applied.set(appliedKey(l.id, d.id), { status: "pending" });
  oweValues(l);
}

/**
 * Takes a removed value decision out of every load's list, under its id or
 * the one its property's decision had before its value changed: each owes
 * the engine its decisions again, and the current one is sent them at once.
 */
export function forgetValue(ontologyId: string, decisionId: string) {
  const removed = (saved.get(ontologyId) || []).find(
    (x): x is Chosen => x.id === decisionId && x.kind === "prop",
  );
  if (!removed) return;
  for (const l of loadsOf(ontologyId)) {
    const d = l.decisions.find(
      (x): x is Chosen => x.kind === "prop" && sameProperty(x, removed),
    );
    if (!d) continue;
    l.decisions = l.decisions.filter((x) => x !== d);
    state.applied.delete(appliedKey(l.id, d.id));
    state.withdrawn.set(l.id, [...(state.withdrawn.get(l.id) || []), d]);
    oweValues(l);
  }
}

/**
 * Brings the ontology's current load the value decisions saved while another
 * load was current: each it lacks, or holds under the id its property's
 * decision had before a person chose another value, joins its list as
 * pending, and the load owes its decisions.
 */
function carryValues(ontologyId: string) {
  const l = loadById(currentLoadId(ontologyId) || "");
  if (!l) return;
  for (const d of saved.get(ontologyId) || []) {
    if (d.kind !== "prop") continue;
    // What the load's copies of its property were decided from, as
    // carryFoundryValues gives the decision that replaces them.
    inheritDocuments(
      d.id,
      propertyCopies(l, d).map((x) => x.id),
    );
    const held = l.decisions.find(
      (x) => x.kind === "prop" && sameProperty(x, d),
    );
    if (held?.id === d.id) continue;
    l.decisions = [...l.decisions.filter((x) => x !== held), d];
    state.applied.set(appliedKey(l.id, d.id), { status: "pending" });
    state.valuesOwed.add(l.id);
  }
}

/** What a resend job does when it ends: the load's decisions, sent. */
function sendValues(l: StoredLoad, at: number) {
  state.valuesOwed.delete(l.id);
  const g = tenantGraph(l.tenantId).view(l.id);
  const { datetimes } = ontologyOfVersion(
    (ontologyVersion(l.ontologyId, l.versionId)?.definition ||
      {}) as Definition,
  );
  const entity = (d: Decided) =>
    [...g.nodes()].find(
      (n) =>
        n.label === d.type &&
        (n.props.entity_key ?? n.props.norm_name) === d.entityKey,
    );
  // A decision the load no longer sends is withdrawn: its property holds
  // what it held before, or what its evidence gives.
  for (const d of state.withdrawn.get(l.id) || []) {
    if (l.decisions.some((x) => x.kind === "prop" && sameProperty(x, d)))
      continue;
    const was = state.was.get(propertyKey(l.id, d)),
      node = entity(d);
    state.was.delete(propertyKey(l.id, d));
    state.kept.delete(propertyKey(l.id, d));
    if (node && was?.value !== undefined) node.props[d.prop] = was.value;
    else
      decideValue(
        g,
        d.type,
        d.entityKey,
        d.prop,
        l.decisions,
        datetimes.has(`${d.type}.${d.prop}`),
      );
  }
  state.withdrawn.delete(l.id);
  for (const d of l.decisions) {
    if (d.kind !== "prop") continue;
    const waits =
      state.applied.get(appliedKey(l.id, d.id))?.status === "pending" ||
      state.applied.get(appliedKey(l.id, d.id))?.status === "unconfirmed";
    if (!waits) continue;
    const node = entity(d),
      key = propertyKey(l.id, d);
    // A decision under an id the engine holds is not news: nothing is set.
    if (state.kept.get(key) !== d.id) {
      if (node && !state.was.has(key))
        state.was.set(
          key,
          d.prop in node.props ? { value: node.props[d.prop]! } : {},
        );
      decideValue(
        g,
        d.type,
        d.entityKey,
        d.prop,
        l.decisions,
        datetimes.has(`${d.type}.${d.prop}`),
      );
      state.kept.set(key, d.id);
    }
    state.applied.set(appliedKey(l.id, d.id), {
      status: "applied",
      at: iso(at),
    });
  }
}

/** A resend job that failed: what waited for it is not confirmed as sent. */
function failValues(l: StoredLoad) {
  state.valuesOwed.delete(l.id);
  for (const d of l.decisions)
    if (
      d.kind === "prop" &&
      state.applied.get(appliedKey(l.id, d.id))?.status === "pending"
    )
      state.applied.set(appliedKey(l.id, d.id), {
        status: "unconfirmed",
        reason: "job_failed",
      });
}

/** The version of an ontology's current load, if it has one. */
export const currentLoadVersionId = (ontologyId: string) =>
  loadById(currentLoadId(ontologyId) || "")?.versionId;

/**
 * What making version `to` current does with the ontology's current load
 * (the L2 contract's 4.4, steps 3 to 6). Nothing to say (null) with no
 * current load, with the load already read at the version, or when neither
 * version declares subgraphs: an ontology nobody split answers as it always
 * did. Else the load is kept where it is, with the first reason that holds
 * (its status, a heal fill moving it, a fill's move given up, versions that
 * differ in more than their subgraphs by `sameRoot`, other tables, table
 * files or live document sets), or moved: it and its queued and running
 * jobs are at `to` from now on, with no job queued and nothing written to
 * the graph, whose marker keeps the version the load was written at.
 */
export function moveCurrentLoad(
  ontologyId: string,
  to: string,
  // Whether two versions differ in their subgraphs only: one is the other's
  // split, however many splits apart (./ontology.ts).
  sameRoot: (a: string, b: string) => boolean,
): FoundryLoadMove | null {
  advanceLoads(ontologyId);
  const l = loadById(currentLoadId(ontologyId) || ""),
    target = ontologyVersion(ontologyId, to);
  if (!l || !target || l.versionId === to) return null;
  const from = l.versionId,
    was = ontologyVersion(ontologyId, from);
  if (!was?.subgraphs.length && !target.subgraphs.length) return null;
  const m = target.version;
  const kept = (
    reason: "NEEDS_LOAD" | "BUSY",
    message: string,
  ): FoundryLoadMove => ({
    loadId: l.id,
    fromVersionId: from,
    kept: { reason: `FOUNDRY_LOAD_KEPT_REASON_${reason}`, message },
  });
  // A reload writes the load at the version its job names, which a move
  // would change under it.
  if (reloadRunning(ontologyId))
    return kept(
      "BUSY",
      "Kept the current load as it is: a subgraph reload of it is running",
    );
  if (l.status !== "ready" && l.status !== "partial")
    return kept(
      "NEEDS_LOAD",
      `the current load is ${l.status}: load version ${m}`,
    );
  if (fillMoving(ontologyId))
    return kept(
      "BUSY",
      `the current load is moving to another version: make version ${m} current again once it has`,
    );
  if (fillGivenUp(ontologyId))
    return kept(
      "NEEDS_LOAD",
      `the current load's last move in place failed: load version ${m}`,
    );
  if (!sameRoot(from, to))
    return kept(
      "NEEDS_LOAD",
      `the current load is version ${was?.version ?? 0}, which differs from version ${m} in more than its subgraphs: load version ${m}`,
    );
  // What each reads: its generation's tables and table files, and the sets
  // of its scope the workspace still has. A version stores the sets live
  // when it was stored, so a split made after one was deleted has a smaller
  // stored scope, which must not stop the move, or the move back.
  const sets = new Set(documentSets(l.workspaceId).map((x) => x.id));
  const reads = (versionId: string) =>
    JSON.stringify([
      versionInputs(ontologyId, versionId),
      versionScope(ontologyId, versionId)
        .filter((id) => sets.has(id))
        .sort(),
    ]);
  if (reads(from) !== reads(to))
    return kept(
      "NEEDS_LOAD",
      `version ${m} reads other document sets or tables than the current load: load version ${m}`,
    );
  const marker = l.markerVersionId ?? from;
  l.versionId = to;
  for (const j of state.jobs)
    if (j.loadId === l.id && live(j)) j.versionId = to;
  if (to === marker) delete l.markerVersionId;
  else l.markerVersionId = marker;
  return { loadId: l.id, fromVersionId: from, moved: {} };
}

/**
 * For ./access.ts: an ontology's current load when it can be read (ready or
 * partial), and whether it applied People enrichment's profiles: every load
 * of a version that enriches has a step.
 */
export function servableLoad(ontologyId: string) {
  advanceLoads(ontologyId);
  const l = loadById(currentLoadId(ontologyId) || "");
  return l && (l.status === "ready" || l.status === "partial")
    ? { loadId: l.id, versionId: l.versionId, enrichment: !!l.enrichment }
    : undefined;
}

/**
 * A load's value decisions as its list holds them (foundry_load_decisions'
 * prop rows): those it sends, and those taken back that it still holds the
 * value of until its request ends, ordered by type and prop.
 */
export const loadPropDecisions = (loadId: string) => {
  const l = loadById(loadId);
  return [
    ...(l?.decisions || []).filter((d): d is Chosen => d.kind === "prop"),
    ...(state.withdrawn.get(loadId) || []),
  ]
    .map((d) => ({ id: d.id, type: d.type, prop: d.prop }))
    .sort(
      (a, b) =>
        (a.type < b.type ? -1 : a.type > b.type ? 1 : 0) ||
        (a.prop < b.prop ? -1 : a.prop > b.prop ? 1 : 0),
    );
};

/** The ontology's live job, of any kind. */
export const liveJob = (ontologyId: string) => {
  advanceLoads(ontologyId);
  return jobsOf(ontologyId).find(live);
};

/** What GET ontologies says of its loads. */
export function ontologyLoads(
  ontologyId: string,
): Pick<FoundryOntology, "currentLoad" | "lastLoad" | "activeJob"> {
  advanceLoads(ontologyId);
  const current = loadById(currentLoadId(ontologyId) || ""),
    last = jobsOf(ontologyId).find((j) => j.kind === "load"),
    active = jobsOf(ontologyId).find(live);
  return {
    currentLoad: current
      ? {
          id: current.id,
          version: versionName(current),
          finishedAt: current.finishedAt,
          versionId: current.versionId,
        }
      : null,
    lastLoad: last
      ? {
          jobId: last.loadId,
          status: last.status,
          finishedAt: last.finishedAt,
        }
      : null,
    activeJob: active
      ? {
          kind: active.kind,
          loadId: active.loadId,
          phase: active.phase,
          progress: progressOf(active),
        }
      : null,
  };
}

// Acme's Stripe rows, as the customers and invoices tables hold them.
const STRIPE = "conn_acme_stripe";
// The `datetime` props the version's invoices mapping fills from a column of
// the table with `parse = "datetime"` (RFC 3339, as the WFE's Stripe sync
// writes `created`), by prop: the column each reads.
function invoiceInstants(mappingsToml: string): [string, string][] {
  const parsed = parseAgentMappings(mappingsToml);
  if (!parsed.ok) return [];
  const m = parsed.value.find(
    (x) =>
      x.rows.kind === "source" &&
      x.rows.source === sourceId(STRIPE, "invoices"),
  );
  return (m?.bindings.find((b) => b.type === "Invoice")?.props || []).flatMap(
    ([prop, f]): [string, string][] =>
      f.parse === "datetime" && !f.transform.length ? [[prop, f.field]] : [],
  );
}
const customers = [
  ["cus_GLOBEX01", "Globex Corporation", "ap@globex.example", "usd"],
  ["cus_INITECH2", "Initech LLC", "billing@initech.example", "eur"],
  ["cus_HOOLI003", "Hooli Inc", "finance@hooli.example", "usd"],
  ...(stripeRows.customers as [string, string, string, string][]),
];
// Each invoice: its id, customer, amount due, status and `created`, as the
// WFE's Stripe sync writes it (RFC 3339, to the millisecond).
const invoices = [
  ["in_1001", "cus_GLOBEX01", 1200000, "paid", "2026-01-05T09:00:00.000Z"],
  ["in_1002", "cus_GLOBEX01", 1200000, "open", "2026-01-06T16:00:00.000Z"],
  ["in_1003", "cus_INITECH2", 104200, "paid", "2026-01-07T23:00:00.000Z"],
  ["in_1004", "cus_HOOLI003", 54000, "void", "2026-01-09T06:00:00.000Z"],
  ...(stripeRows.invoices as [string, string, number, string, string][]),
] as const;

type Definition = { ontology_toml?: unknown; mappings_toml?: unknown };
function ontologyOfVersion(def: Definition): ExtractOntology & {
  links: Map<string, { from: string; to: string }>;
  datetimes: Set<string>;
} {
  let doc: {
    types?: Record<
      string,
      {
        names?: string[];
        identifiers?: Record<string, string>;
        props?: Record<string, unknown>;
      }
    >;
    links?: Record<
      string,
      { from?: string; to?: string; cardinality?: string }
    >;
  } = {};
  try {
    doc = parse(String(def.ontology_toml || "")) as typeof doc;
  } catch {
    // An unreadable draft loads nothing.
  }
  const types = doc.types || {};
  return {
    types: new Set(Object.keys(types)),
    datetimes: new Set(
      Object.entries(types).flatMap(([t, v]) =>
        Object.entries(v.props || {}).flatMap(([p, ty]) =>
          ty === "datetime" ? [`${t}.${p}`] : [],
        ),
      ),
    ),
    names: new Map(
      Object.entries(types).flatMap(([t, v]) =>
        v.names?.length ? [[t, v.names[0]!] as const] : [],
      ),
    ),
    identifiers: new Map(
      Object.entries(types).map(([t, v]) => [t, v.identifiers || {}]),
    ),
    links: new Map(
      Object.entries(doc.links || {}).map(([l, v]) => [
        l,
        { from: String(v.from || ""), to: String(v.to || "") },
      ]),
    ),
    oneValued: new Set(
      Object.entries(doc.links || {})
        .filter(([, v]) => v.cardinality === "one")
        .map(([l]) => l),
    ),
  };
}

/**
 * The customers only the invoices table states, as the `invoiceOnlyCustomers`
 * knob asks, each with an invoice billing it. Their ids sort before the
 * customers table's, so they come first in a read of Customer.
 */
const invoiceOnlyRows = (n: number) =>
  Array.from({ length: n }, (_, i) => {
    const no = String(i + 1).padStart(4, "0");
    return { customer: `cus_0${no}`, invoice: `in_0${no}` };
  });

function ingest(j: StoredJob) {
  const def = (ontologyVersion(j.ontologyId, j.versionId)?.definition ||
    {}) as Definition;
  const extra = invoiceOnlyRows(knobs.invoiceOnlyCustomers || 0);
  if (extra.length)
    def.mappings_toml = String(def.mappings_toml || "").replace(
      /(\[mappings\.invoices\.bind\.customer\][^[]*missing = )"report"/,
      '$1"create"',
    );
  const mappings = String(def.mappings_toml || "");
  const { names, identifiers } = ontologyOfVersion(def);
  const stripe = workspaceConnectors(j.workspaceId).find(
    (c) => c.id === STRIPE,
  );
  const table = (name: string) => {
    const synced = stripe?.tables?.find((t) => t.name === name);
    const source = sourceId(STRIPE, name);
    return synced && mappings.includes(source)
      ? { source, snapshot: synced.syncedAt || j.createdAt }
      : undefined;
  };
  const g = tenantGraph(j.tenantId).view(j.loadId),
    ontologyVersionName = engineLabel(loadOf(j));
  const people = table("customers"),
    bills = table("invoices"),
    instants = invoiceInstants(mappings);
  const chunk = (
    t: { source: string; snapshot: string },
    mapping: string,
    rows: Row[],
  ) => {
    if (
      ingestChunk(
        g,
        { ...t, mapping, ontologyVersion: ontologyVersionName },
        rows,
      )
    )
      j.chunksDone += 1;
  };
  if (people)
    chunk(
      people,
      "customers",
      customers.map(([key, name, email, currency]) => ({
        type: "Customer",
        key,
        name,
        props: { customer_id: key, company_name: name, email, currency },
        names: names.has("Customer") ? [names.get("Customer")!] : [],
        identifiers: identifiers?.get("Customer"),
      })),
    );
  if (bills)
    chunk(bills, "invoices", [
      ...extra.map(({ customer }) => ({
        type: "Customer",
        key: customer,
        name: customer,
        props: { customer_id: customer },
      })),
      ...invoices.map(([key, customer, amount, status, created]) => ({
        type: "Invoice",
        key,
        name: key,
        props: {
          invoice_id: key,
          amount_due: amount,
          status,
          // The table's only datetime column; text that isn't an instant
          // loads nothing (the agent reports the row).
          ...Object.fromEntries(
            instants.flatMap(([prop, field]) => {
              const at =
                field === "created" ? HelixDateTime.parse(created) : undefined;
              return at ? [[prop, at]] : [];
            }),
          ),
        },
        links: [{ link: "billed_to", toType: "Customer", toKey: customer }],
      })),
      ...extra.map(({ customer, invoice }) => ({
        type: "Invoice",
        key: invoice,
        name: invoice,
        props: { invoice_id: invoice, amount_due: 1000, status: "open" },
        links: [{ link: "billed_to", toType: "Customer", toKey: customer }],
      })),
    ]);
  // public.people, through the mapping that reads it: each binding's
  // entities, the ends of its links first.
  const m = peopleMapping(mappings),
    synced = workspaceConnectors(j.workspaceId)
      .find((c) => c.id === SHOP)
      ?.tables?.find((t) => t.name === "people");
  if (m && synced) {
    const ends = new Set(m.links.map((l) => l.to));
    const rowOf = (b: AgentBinding, r: PersonRow): Row | undefined => {
      const key = bindingKey(b, r);
      if (key === undefined || b.identify.kind !== "key") return undefined;
      const props = Object.fromEntries(
        [...b.identify.fields, ...b.props].flatMap(([prop, f]) => {
          const v = column(r, f.field, f.transform);
          return v === undefined ? [] : [[prop, v]];
        }),
      );
      const named = names.get(b.type);
      return {
        type: b.type,
        key,
        name: String((named && props[named]) || key),
        props,
        names: named ? [named] : [],
        identifiers: identifiers?.get(b.type),
      };
    };
    const rows: Row[] = [];
    for (const b of m.bindings.filter((b) => ends.has(b.alias)))
      for (const r of PEOPLE) {
        const x = rowOf(b, r);
        if (x && !rows.some((y) => y.type === x.type && y.key === x.key))
          rows.push(x);
      }
    for (const b of m.bindings.filter((b) => !ends.has(b.alias)))
      for (const r of PEOPLE) {
        const x = rowOf(b, r);
        if (!x) continue;
        x.links = m.links
          .filter((l) => l.from === b.alias)
          .flatMap((l) => {
            const to = m.bindings.find((t) => t.alias === l.to),
              y = to && rowOf(to, r);
            return y ? [{ link: l.link, toType: y.type, toKey: y.key }] : [];
          });
        rows.push(x);
      }
    chunk(
      {
        source: sourceId(SHOP, "people"),
        snapshot: synced.syncedAt || j.createdAt,
      },
      m.name,
      rows,
    );
  }
  // Slack's tables, through the mappings that read them, the tables others
  // link to first: each row as its last sync wrote it, its key as the engine
  // stores it (its mapping's row_key, else the table's primary key).
  for (const c of workspaceConnectors(j.workspaceId)) {
    const src = c.kind === "slack" ? storedConnector(c.id)?.source : undefined;
    if (!src) continue;
    const parsed = parseAgentMappings(mappings);
    for (const table of SLACK_TABLE_ORDER) {
      const synced = c.tables?.find((t) => t.name === table),
        m = parsed.ok
          ? parsed.value.find(
              (x) =>
                x.rows.kind === "source" &&
                x.rows.source === sourceId(c.id, table),
            )
          : undefined;
      if (!synced?.syncedAt || !m) continue;
      const keyFields = m.rowKey.length ? m.rowKey : synced.primaryKey || [];
      const text = (r: Record<string, unknown>, f: { field: string }) => {
        const v = r[f.field];
        return v === null || v === undefined || v === "" ? undefined : v;
      };
      const keyOf = (b: AgentBinding, r: Record<string, unknown>) => {
        if (b.identify.kind !== "key") return undefined;
        const parts = b.identify.fields.map(([, f]) => text(r, f));
        return parts.every((p) => p !== undefined)
          ? parts.map(String).join("/")
          : undefined;
      };
      const rows = slackTableRows(src, synced.syncedAt)[table]!.flatMap(
        (r): Row[] =>
          m.bindings
            .filter((b) => b.missing === "create")
            .flatMap((b) => {
              const key = keyOf(b, r);
              if (key === undefined || b.identify.kind !== "key") return [];
              const props = Object.fromEntries(
                [...b.identify.fields, ...b.props].flatMap(([prop, f]) => {
                  const v = text(r, f);
                  return v === undefined ? [] : [[prop, v as Value]];
                }),
              );
              return [
                {
                  type: b.type,
                  key,
                  rowKey: joinKey(
                    keyFields.map((f) => String(r[f] ?? "").trim()),
                  ),
                  name: key,
                  props,
                  links: m.links
                    .filter((l) => l.from === b.alias)
                    .flatMap((l) => {
                      const to = m.bindings.find((t) => t.alias === l.to),
                        toKey = to && keyOf(to, r);
                      return !to || toKey === undefined
                        ? []
                        : [{ link: l.link, toType: to.type, toKey }];
                    }),
                },
              ];
            }),
      );
      chunk(
        {
          source: sourceId(c.id, table),
          snapshot: synced.syncedAt,
        },
        m.name,
        rows,
      );
    }
  }
  // The profiles its enrichment step published, beside the tables.
  const e = loadById(j.loadId)?.enrichment;
  if (e?.profiles.length) {
    const applied = applyProfiles(
      g,
      { ontologyVersion: ontologyVersionName },
      e.item,
      e.profiles,
    );
    if (applied) Object.assign(e.counts, applied);
  }
}

// ---------------------------------------------------------------- People enrichment

const SHOP = "conn_acme_shop";
/** Slack's tables in the order a load ingests them: those others link to first. */
const SLACK_TABLE_ORDER = [
  "users",
  "channels",
  "channel_days",
  "messages",
  "channel_members",
];

/** The version's mapping of public.people, if it has one. */
function peopleMapping(mappingsToml: string) {
  const parsed = parseAgentMappings(mappingsToml);
  return parsed.ok
    ? parsed.value.find(
        (m) =>
          m.rows.kind === "source" &&
          m.rows.source === sourceId(SHOP, "people"),
      )
    : undefined;
}
/** A row's value of a column, transformed; undefined for none. */
function column(r: PersonRow, field: string, transform: string[] = []) {
  const v = r[field as keyof PersonRow];
  if (v === null || v === undefined || v === "") return undefined;
  return transform.includes("lower") ? v.toLowerCase() : v;
}
/** The key a binding gives a row's entity, or undefined without one. */
function bindingKey(b: AgentBinding, r: PersonRow) {
  if (b.identify.kind !== "key") return undefined;
  const parts = b.identify.fields.map(([, f]) =>
    column(r, f.field, f.transform),
  );
  return parts.every((p) => p !== undefined) ? parts.join("/") : undefined;
}

/**
 * Plans a load's People enrichment step, as the graph worker's prepare
 * does; undefined for a version without an [enrichments] item. Ends at once
 * (and the load goes on) without consent, with nobody to look up, off Pro or
 * without credits; otherwise it is queued for the worker.
 */
function prepareEnrichment(
  j: StoredJob,
  l: StoredLoad,
  due: number,
): StoredEnrichment | undefined {
  const def = (ontologyVersion(j.ontologyId, j.versionId)?.definition ||
    {}) as Definition;
  const items = parseAgentEnrichments(String(def.mappings_toml || "")),
    ontology = parseAgentOntology(String(def.ontology_toml || ""));
  const item = items.ok ? items.value[0] : undefined;
  const type =
    item && ontology.ok
      ? ontology.value.types.find((t) => t.name === item.type)
      : undefined;
  if (!item || !type || !ontology.ok) return undefined;
  const link = ontology.value.links.find(
      (x) => x.name === item.workHistory?.link,
    ),
    to = ontology.value.types.find((t) => t.name === link?.to);
  const e: StoredEnrichment = {
    state: { status: "off" },
    counts: {
      people: 0,
      noName: 0,
      noClue: 0,
      shared: 0,
      skipped: 0,
      carried: 0,
      toLookUp: 0,
      lookedUp: 0,
      found: 0,
      held: 0,
      notFound: 0,
      uncertain: 0,
      applied: 0,
      unmatched: 0,
    },
    credits: 0,
    publishedAt: null,
    item: {
      type: type.name,
      names: type.names,
      clues: item.clues,
      props: item.props,
      workHistory:
        item.workHistory && link && to
          ? {
              link: link.name,
              to: to.name,
              match: item.workHistory.match,
              key: to.key.length === 1 && to.key[0] === item.workHistory.match,
              props: item.workHistory.props,
            }
          : undefined,
    },
    queue: [],
    results: [],
    carriedResults: 0,
    profiles: [],
    at: due,
    claimBy: due,
    reserved: 0,
    stop: false,
    stepMs: enrichmentKnobs.enrichmentStepMs ?? STEP_MS,
    outcome: enrichmentKnobs.enrichmentOutcome,
  };
  if (!enrichmentAllowed(j.workspaceId)) {
    e.publishedAt = iso(due);
    return e;
  }
  // Who the mappings make a person of the type, with their clues.
  const m = peopleMapping(String(def.mappings_toml || ""));
  const own = m?.bindings.find(
    (b) =>
      b.type === type.name &&
      b.missing === "create" &&
      b.identify.kind === "key",
  );
  const fieldOf = (prop?: string) =>
    prop
      ? [
          ...(own?.identify.kind === "key" ? own.identify.fields : []),
          ...(own?.props || []),
        ].find(([p]) => p === prop)?.[1]
      : undefined;
  const people: Person[] = own
    ? PEOPLE.flatMap((r) => {
        const key = bindingKey(own, r),
          value = (prop?: string) => {
            const f = fieldOf(prop);
            return f ? column(r, f.field, f.transform) : undefined;
          };
        return key === undefined
          ? []
          : [
              {
                key,
                name: type.names
                  .map((n) => value(n) || "")
                  .join(" ")
                  .trim(),
                email: value(item.clues.email),
                linkedin: value(item.clues.linkedinUrl),
              },
            ];
      })
    : [];
  const plan = planLookups(people, previousResults(j.ontologyId), due);
  Object.assign(e.counts, plan.counts, { toLookUp: plan.calls.length });
  e.results = plan.carried;
  e.carriedResults = plan.carried.length;
  e.queue = plan.calls;
  const end: StepEnd | undefined = !plan.calls.length
    ? { status: "done" }
    : !enrichmentFlagOn()
      ? { status: "partial", stoppedBy: "flag" }
      : !isFoundryPro(j.workspaceId)
        ? { status: "partial", stoppedBy: "pro" }
        : headroom(j.workspaceId, l.id) < CREDITS_PER_PROFILE
          ? { status: "partial", stoppedBy: "cap" }
          : undefined;
  if (end) {
    endEnrichment(j, l, e, due, end);
    return e;
  }
  Object.assign(e, {
    state: { status: "queued" },
    at: due + e.stepMs,
    claimBy: due + 3 * e.stepMs,
  });
  return e;
}

const enrichmentLive = (e?: StoredEnrichment) =>
  e?.state.status === "queued" || e?.state.status === "running";

/**
 * Ends a step: publishes its results (done or partial; cancelled publishes
 * nothing), lets its credits go and wakes the load's job at `at`. A parked
 * job stays queued, due at `at`, until the graph worker picks it up again,
 * as the WFE's wake leaves it.
 */
function endEnrichment(
  j: StoredJob | undefined,
  l: StoredLoad,
  e: StoredEnrichment,
  at: number,
  end: StepEnd,
) {
  if (end.status === "cancelled") {
    Object.assign(e, { state: end, queue: [], profiles: [] });
  } else {
    e.state = end;
    e.profiles = publishResults(l.ontologyId, e.results);
    // Duplicates publish held: count again. Every earlier result reused is
    // carried, a no match too.
    const own = e.results.slice(e.carriedResults),
      count = (outcome: string) =>
        own.filter((r) => r.outcome === outcome).length;
    Object.assign(e.counts, {
      carried: e.carriedResults,
      found: count("accepted"),
      held: count("held"),
      notFound: count("not_found"),
      uncertain: count("uncertain"),
    });
  }
  e.publishedAt = iso(at);
  e.reserved = 0;
  reserve(l.workspaceId, l.id, 0);
  if (j && live(j)) j.at = at;
}

/**
 * The enrichment worker's clock for a parked load: claims the step after a
 * step's wait (never with "busy", which gives up at `claimBy`), then looks
 * up a batch a step, within the credits it reserved. True once it woke the
 * job.
 */
function lookUp(j: StoredJob, l: StoredLoad, e: StoredEnrichment): boolean {
  const BATCH = 2;
  while (enrichmentLive(e)) {
    if (Date.now() < e.at) return false;
    const at = e.at;
    e.at += e.stepMs;
    if (e.stop) {
      endEnrichment(j, l, e, at, { status: "partial", stoppedBy: "stopped" });
      break;
    }
    if (e.state.status === "queued") {
      if (e.outcome === "busy") {
        if (at >= e.claimBy)
          endEnrichment(j, l, e, at, { status: "partial", stoppedBy: "busy" });
        continue;
      }
      // The worker checks the flag and Pro again as it claims the step.
      if (!enrichmentFlagOn()) {
        endEnrichment(j, l, e, at, { status: "partial", stoppedBy: "flag" });
        break;
      }
      if (!isFoundryPro(l.workspaceId)) {
        endEnrichment(j, l, e, at, { status: "partial", stoppedBy: "pro" });
        break;
      }
      e.state = { status: "running" };
      e.reserved = Math.min(
        e.queue.length * CREDITS_PER_PROFILE,
        headroom(l.workspaceId, l.id),
      );
      reserve(l.workspaceId, l.id, e.reserved);
      continue;
    }
    const n = Math.min(
      BATCH,
      e.queue.length,
      Math.floor(e.reserved / CREDITS_PER_PROFILE),
    );
    if (!n) {
      endEnrichment(j, l, e, at, { status: "partial", stoppedBy: "cap" });
      break;
    }
    let credits = 0;
    for (const person of e.queue.splice(0, n)) {
      const { credits: spent, ...result } = fakeEnrich(person);
      credits += spent;
      e.results.push({ ...result, checkedAt: iso(at) });
      e.counts.lookedUp += 1;
      if (result.outcome === "accepted") e.counts.found += 1;
    }
    charge(l.workspaceId, l.id, credits);
    e.credits += credits;
    e.reserved -= n * CREDITS_PER_PROFILE;
    reserve(l.workspaceId, l.id, e.reserved);
    if (e.outcome && e.outcome !== "busy" && e.queue.length) {
      endEnrichment(j, l, e, at, { status: "partial", stoppedBy: e.outcome });
      break;
    }
    if (!e.queue.length) endEnrichment(j, l, e, at, { status: "done" });
  }
  return true;
}

/**
 * Stops a load's lookups, as the WFE does: a queued step ends at once, a
 * running one after its batch, and an ended one stays as it is. The load, or
 * undefined for a load with no step.
 */
export function stopLoadEnrichment(
  ontologyId: string,
  loadId: string,
): FoundryLoad | undefined {
  advanceLoads(ontologyId);
  const l = loadById(loadId);
  const e = l?.ontologyId === ontologyId ? l.enrichment : undefined;
  if (!l || !e) return undefined;
  if (!enrichmentLive(e)) return toLoad(l);
  e.stop = true;
  if (e.state.status === "queued")
    endEnrichment(
      jobsOf(ontologyId).find((j) => j.loadId === l.id && live(j)),
      l,
      e,
      Date.now(),
      { status: "partial", stoppedBy: "stopped" },
    );
  return toLoad(l);
}

/** Consent was turned off: the workspace's live steps end, publishing nothing. */
export function cancelEnrichment(workspaceId: string) {
  for (const l of state.loads.filter(
    (x) => x.workspaceId === workspaceId && enrichmentLive(x.enrichment),
  )) {
    advanceLoads(l.ontologyId);
    if (enrichmentLive(l.enrichment))
      endEnrichment(
        jobsOf(l.ontologyId).find((j) => j.loadId === l.id && live(j)),
        l,
        l.enrichment!,
        Date.now(),
        { status: "cancelled" },
      );
  }
}

/**
 * Whether a load of the ontology that isn't deleting, current or not,
 * applied profiles, or will once its tables load (its step published some):
 * turning consent off purges it, as the WFE does for every load with an
 * applied file. A live step's profiles don't count: turning consent off
 * cancels it first.
 */
export function ontologyHasProfiles(ontologyId: string) {
  advanceLoads(ontologyId);
  return loadsOf(ontologyId).some(
    (l) => l.status !== "deleting" && !!l.enrichment?.profiles.length,
  );
}

/**
 * Whether a load holds profiles its workspace has since withdrawn: it
 * published some, and consent was turned off after it was created (the
 * WFE's purged step). It can't be made current, and is deleted once a clean
 * load is current.
 */
function purgedProfiles(l: StoredLoad) {
  const off = lastTurnedOff(l.workspaceId);
  return !!off && l.createdAt < off && !!l.enrichment?.profiles.length;
}

/**
 * Whether the ontology's purge is done: it is gone, or no purge is owed and
 * its current load (if any) holds no withdrawn profiles.
 */
export function purgeLoaded(ontologyId: string) {
  advanceLoads(ontologyId);
  const current = loadById(currentLoadId(ontologyId) || "");
  return (
    !ontologyById(ontologyId) ||
    (!state.purgesOwed.has(ontologyId) && !(current && purgedProfiles(current)))
  );
}

/**
 * Purges the ontology's withdrawn profiles as the WFE's sweeper does, now
 * or once its live job ends (which may make a load holding some current):
 * a current load holding them is loaded again without them, and the other
 * loads holding them are deleted once a clean load is current. A purge
 * isn't refused for the month's spend.
 */
export function queuePurgeLoad(ontologyId: string) {
  advanceLoads(ontologyId);
  state.purgesOwed.add(ontologyId);
  if (jobsOf(ontologyId).some(live)) return;
  retain(ontologyId);
  chain(ontologyId, Date.now());
}
/** Loads the current version again without profiles if the current load holds withdrawn ones; true if it did. */
function purge(ontologyId: string, at: number) {
  const current = loadById(currentLoadId(ontologyId) || "");
  if (!current || !purgedProfiles(current)) return false;
  const l: StoredLoad = {
    ...current,
    id: id("load"),
    clientToken: id("purge"),
    origin: "user",
    status: "writing",
    createdAt: iso(at),
    finishedAt: null,
    decisions: decisionsFor(ontologyId),
    enrichment: undefined,
    // A new load, written at the version this one is read at.
    markerVersionId: undefined,
    pins: new Map(),
  };
  state.loads.unshift(l);
  joinScope(l);
  create(ontologyId, l, "load", "system", at);
  return true;
}

function read(j: StoredJob, documentId: string, at: string) {
  const doc = loadDocuments(j.loadId).find((d) => d.id === documentId);
  if (!doc) return;
  const empty = {
    sections: 0,
    entities: 0,
    mentions: 0,
    facts: 0,
    attributes: 0,
    reviews: 0,
  };
  // Never sent to the engine: the stage records a PDF whose text couldn't
  // be read with its read's code, for good (the read says why).
  if (doc.refused) {
    setExtraction(j.loadId, doc.id, {
      status: "failed",
      error: { code: doc.refused, retryable: false },
      ...empty,
      usdMicros: "0",
      finishedAt: at,
    });
    return;
  }
  if (j.plan.documentOutcome !== "succeed") {
    // "fail" as on 2026-11-14: the provider's quota ran out, and every call
    // fails. "store_fail": the database refused what was read.
    setExtraction(j.loadId, doc.id, {
      status: "failed",
      error:
        j.plan.documentOutcome === "fail"
          ? { code: "model", retryable: true, modelFailure: "quota" }
          : { code: "store", retryable: true },
      ...empty,
      usdMicros: "0",
      finishedAt: at,
    });
    return;
  }
  const def = (ontologyVersion(j.ontologyId, j.versionId)?.definition ||
    {}) as Definition;
  const ontology = ontologyOfVersion(def);
  // What the version's routes let the set it joined the load with fill.
  const scope = scopeFor(
    String(def.mappings_toml || ""),
    doc.setId,
    ontology.links,
  );
  const outcome = extractDocument(
    tenantGraph(j.tenantId).view(j.loadId),
    {
      id: doc.id,
      name: doc.name,
      text: doc.text,
      markdown: doc.markdown,
      ontologyVersion: engineLabel(loadOf(j)),
    },
    ontology,
    scope,
    loadById(j.loadId)?.decisions || [],
    knobs.documentLinked,
    knobs.documentHeld,
    {
      model: aiModel(j.workspaceId, "extract") || MODEL,
      verifier: aiModel(j.workspaceId, "verify") || VERIFIER,
    },
    knobs.documentUnmatched,
  );
  if (outcome.kind === "already_ingested") return;
  if (outcome.kind === "duplicate") {
    setExtraction(j.loadId, doc.id, {
      status: "duplicate",
      duplicateOf: outcome.of,
      ...empty,
      usdMicros: "0",
      finishedAt: at,
    });
    return;
  }
  // The names it matched to no record are no part of a document's row.
  const { unresolved, ...counts } = outcome.counts;
  // Stored, not read: no model call, nothing spent.
  if (outcome.kind === "out_of_scope") {
    setExtraction(j.loadId, doc.id, {
      status: "out_of_scope",
      ...counts,
      usdMicros: "0",
      finishedAt: at,
    });
    return;
  }
  // What the load made of each approval it copied of this document.
  const l = loadById(j.loadId);
  for (const d of l?.decisions || [])
    if (d.kind === "release" && d.docId === doc.id)
      recordRelease(l!, d, Date.parse(at));
  j.usdMicros += DOCUMENT_USD_MICROS;
  setExtraction(
    j.loadId,
    doc.id,
    {
      status: "extracted",
      ...counts,
      // What it made of the name decisions it met (contract 4.22.0), as
      // the backend keeps them on the document's row: none, left out.
      ...(outcome.kind === "ingested" && outcome.carried
        ? { resolvedCarried: outcome.carried }
        : {}),
      ...(outcome.kind === "ingested" && outcome.names.length
        ? { names: outcome.names }
        : {}),
      usdMicros: String(DOCUMENT_USD_MICROS),
      finishedAt: at,
    },
    unresolved,
  );
}

/**
 * Documents a load hasn't read: never read into it, or failed in a way a
 * load retries (the WFE's waiting(L)).
 */
const waiting = (loadId: string) => [
  ...loadDocuments(loadId)
    .filter(
      (d) =>
        !d.extraction ||
        (d.extraction.status === "failed" && d.extraction.error?.retryable),
    )
    .map((d) => d.id),
  // A remap's re-reads wait as documents never read do (the backend's
  // queueFoundryExtract counts its owed `remap` rows).
  ...(state.rereads.get(loadId) ?? []),
];
// Documents uploaded while a job ran, which it reads before it finishes.
const unread = (j: StoredJob) =>
  loadDocuments(j.loadId)
    .filter((d) => !d.extraction)
    .map((d) => d.id);

/** What the workspace's jobs created this UTC month spent, in µ$. */
export const monthSpend = (workspaceId: string) => {
  const month = new Date().toISOString().slice(0, 7);
  return state.jobs
    .filter(
      (j) => j.workspaceId === workspaceId && j.createdAt.startsWith(month),
    )
    .reduce((n, j) => n + j.usdMicros, 0);
};

/** monthSpend by the UTC day (YYYY-MM-DD) each job was created on. */
export const monthSpendDays = (workspaceId: string) => {
  const month = new Date().toISOString().slice(0, 7),
    days = new Map<string, number>();
  for (const j of state.jobs)
    if (j.workspaceId === workspaceId && j.createdAt.startsWith(month))
      days.set(
        j.createdAt.slice(0, 10),
        (days.get(j.createdAt.slice(0, 10)) || 0) + j.usdMicros,
      );
  return days;
};

/**
 * Retention: the current load, one load set-current takes (ready or partial,
 * holding no withdrawn profiles) to roll back to (`replaced`, the one a job
 * just replaced as current, else the newest), and the newest others keep;
 * the rest delete. Once a clean load is current (or none is), the loads
 * holding withdrawn profiles delete too.
 */
function retain(ontologyId: string, replaced?: string) {
  const kept = new Set<string>();
  const current = loadById(currentLoadId(ontologyId) || "");
  if (current) kept.add(current.id);
  const finished = loadsOf(ontologyId).filter((l) =>
    ["ready", "partial", "failed"].includes(l.status),
  );
  const clean = !current || !purgedProfiles(current);
  // A staged load waiting to be made current is kept outside the count,
  // and is never the rollback (the store's retainFoundryLoads).
  const staged = (l: StoredLoad) =>
    l.origin === "staged" && (l.status === "ready" || l.status === "partial");
  const selectable = (l: StoredLoad) =>
    l !== current &&
    !staged(l) &&
    (l.status === "ready" || l.status === "partial") &&
    !purgedProfiles(l);
  // Mirrors the store's keep >= 2 (RETAIN_LOADS is 5).
  if (RETAIN_LOADS >= 2) {
    const rollback =
      (replaced && finished.find((l) => l.id === replaced && selectable(l))) ||
      finished.find(selectable);
    if (rollback) kept.add(rollback.id);
  }
  for (const l of finished)
    if (!staged(l) && kept.size < RETAIN_LOADS) kept.add(l.id);
  for (const l of finished) if (staged(l)) kept.add(l.id);
  const targeted = new Set(
    jobsOf(ontologyId)
      .filter(live)
      .map((j) => j.loadId),
  );
  for (const l of finished)
    if (
      (!kept.has(l.id) || (clean && l !== current && purgedProfiles(l))) &&
      !targeted.has(l.id)
    )
      l.status = "deleting";
}

/**
 * Once no job is live: the extract owed to the current load, else a delete
 * of the oldest load that is deleting. Jobs start at `at`, the moment the
 * one before ended.
 */
function chain(ontologyId: string, at: number) {
  if (jobsOf(ontologyId).some(live)) return;
  if (state.purgesOwed.delete(ontologyId) && purge(ontologyId, at)) return;
  const o = ontologyById(ontologyId);
  const owed = state.owed.delete(ontologyId);
  const current = loadById(currentLoadId(ontologyId) || "");
  if (owed && current) joinScope(current);
  // Documents that wait for more AI are read once there is some
  // (wakeForAllowance).
  if (
    o &&
    owed &&
    current &&
    waiting(current.id).length &&
    !awaitsAllowance(ontologyId)
  ) {
    create(ontologyId, current, "extract", "system", at);
    return;
  }
  // The value decisions the current load has yet to be sent.
  carryValues(ontologyId);
  if (current && state.valuesOwed.has(current.id)) {
    create(ontologyId, current, "resend", "system", at);
    return;
  }
  const deleting = loadsOf(ontologyId)
    .filter((l) => l.status === "deleting")
    .at(-1);
  if (deleting) create(ontologyId, deleting, "delete", "system", at);
}

/** The model of a load's version's rules over what the load holds. */
function rulesOf(
  l: Pick<StoredLoad, "ontologyId" | "versionId" | "tenantId" | "id">,
  view?: View,
) {
  const def = (ontologyVersion(l.ontologyId, l.versionId)?.definition ||
    {}) as Definition;
  return evaluate(
    tenantGraph(l.tenantId).view(l.id),
    compile(view ? view.ontologyToml : String(def.ontology_toml || "")),
  );
}

/**
 * Ends a job: its load's status, retention, and what runs next. A load job
 * the model left documents unread of ends partial, or failed when it read
 * none, saying how many and why, as the graph worker's does.
 */
function finish(
  j: StoredJob,
  status: JobStatus,
  at: number,
  error = "",
  continuable = false,
) {
  // A load the model left documents unread of: a person's replaces the
  // current load (FoundryGraphJobOutcome.ModelUnread).
  let modelUnread = false;
  if (j.kind === "load" && status === "succeeded") {
    const u = loadModelReads(j.loadId);
    const n = [...u.failed.values()].reduce((n, c) => n + c, 0);
    if (n) {
      const f = unreadFailure(u.failed),
        why = unreadWhy(f);
      modelUnread = true;
      if (u.read === 0) {
        status = "failed";
        continuable = true;
        error = `none of the load's documents could be read (${n} ${n === 1 ? "document" : "documents"}): ${why}; continue this load to read them`;
      } else {
        status = "budget_exhausted";
        error = `${n} ${n === 1 ? "document wasn't" : "documents weren't"} read: ${why}; ${REREADS.has(f) ? "Helix reads them again on its own while the load is current" : "the next load reads them"}`;
      }
    }
  }
  Object.assign(j, { status, error, finishedAt: iso(at) });
  if (j.kind === "load" && status === "failed") j.continuable = continuable;
  // What it wrote is swept: the load's violation records come up to date.
  if (j.kind !== "delete" && status !== "failed") {
    sweepViolations(rulesOf(loadOf(j)), "draft");
    markLoad(tenantGraph(j.tenantId).view(j.loadId), engineLabel(loadOf(j)));
  }
  const wasCurrent = loadById(currentLoadId(j.ontologyId) || "")?.id;
  const l = loadById(j.loadId);
  if (l && j.kind === "load" && l.origin === "staged") {
    // A staged load's end never makes it current: the current load keeps
    // serving until a person makes this one current.
    l.finishedAt = iso(at);
    l.status =
      status === "succeeded"
        ? "ready"
        : status === "budget_exhausted"
          ? "partial"
          : "failed";
  } else if (l && j.kind === "load") {
    l.finishedAt = iso(at);
    if (status === "succeeded") {
      l.status = "ready";
      state.current.set(j.ontologyId, l.id);
    } else if (status === "budget_exhausted") {
      l.status = "partial";
      if (modelUnread || !wasCurrent) state.current.set(j.ontologyId, l.id);
    } else l.status = "failed";
  }
  // A partial load whose last documents an extract read is ready, as the
  // backend's completeFoundryLoad makes it.
  if (
    l?.status === "partial" &&
    j.kind === "extract" &&
    status === "succeeded" &&
    !waiting(l.id).length
  )
    l.status = "ready";
  if (l && j.kind === "reload") endReload(j, l, status);
  const nowCurrent = currentLoadId(j.ontologyId);
  const replaced =
    wasCurrent && wasCurrent !== nowCurrent ? wasCurrent : undefined;
  retain(j.ontologyId, replaced);
  chain(j.ontologyId, at);
}

// Moves a job along the clock, a step at a time.
function advance(j: StoredJob) {
  const step = j.plan.stepMs;
  // Queued in a workspace whose plan has ended, it waits, but for a delete.
  if (j.status === "queued" && j.kind !== "delete" && stopped(j.workspaceId)) {
    j.at = Date.now();
    return;
  }
  while (live(j)) {
    // Parked while the enrichment worker looks people up.
    const l = j.kind === "load" ? loadById(j.loadId) : undefined;
    if (l?.enrichment && enrichmentLive(l.enrichment)) {
      if (!lookUp(j, l, l.enrichment)) return;
      continue;
    }
    const due = j.at + step;
    if (j.status === "running" && j.phase === "documents" && !j.queue.length) {
      j.phase = "finishing";
      continue;
    }
    if (Date.now() < due) return;
    j.at = due;
    switch (j.status === "queued" ? "queued" : j.phase) {
      case "queued": {
        // Every attempt binds the database first, which a gated one refuses
        // in the gate's words: the job waits to try again, until its
        // MAX_ATTEMPTS-th such attempt fails it (a delete leaves its load
        // delete_failed), as the worker retries a FAILED_PRECONDITION.
        const gated = gatedQueries();
        if (gated) {
          j.gated += 1;
          if (j.gated < MAX_ATTEMPTS) {
            Object.assign(j, { error: gated, at: due + 2 * step });
            break;
          }
          const l = loadById(j.loadId);
          if (j.kind === "delete" && l) l.status = "delete_failed";
          return finish(
            j,
            "failed",
            due,
            `${gated} (gave up after ${MAX_ATTEMPTS} attempts)`,
            true,
          );
        }
        // A job picked up again keeps when it first started, and loses the
        // error its last attempt left, as the backend's claim clears it.
        Object.assign(j, {
          status: "running",
          error: "",
          startedAt: j.startedAt || iso(due),
        });
        // One that continues a load whose tables are in starts there too.
        if (
          j.kind === "extract" ||
          (j.kind === "load" && j.phase === "documents")
        ) {
          j.queue = waiting(j.loadId);
          j.documentsTotal = j.queue.length;
        }
        break;
      }
      case "provisioning": {
        // A version with People enrichment plans its step, and parks when
        // there are people to look up.
        const l = loadById(j.loadId);
        if (j.kind === "load" && l && !l.enrichment) {
          l.enrichment = prepareEnrichment(j, l, due);
          if (l.enrichment?.state.status === "queued") {
            j.status = "queued";
            break;
          }
        }
        j.phase = "ingest";
        break;
      }
      case "ingest":
        if (startingRefuses(j.tenantId)) {
          Object.assign(j, {
            status: "queued",
            error: "the database refused a write; Helix will retry",
            at: due + 2 * step,
          });
          break;
        }
        if (knobs.indexesPending) {
          knobs.indexesPending -= 1;
          Object.assign(j, {
            status: "queued",
            error: "the database is still indexing its data; Helix will retry",
            at: due + 2 * step,
          });
          break;
        }
        if (j.kind === "reload") {
          if (reloadIngest(j, due)) return;
        } else {
          if (j.plan.outcome === "fail")
            return finish(
              j,
              "failed",
              due,
              "the version's mappings don't fit its tables: customers has no column id",
            );
          if (j.plan.outcome === "sources_changed")
            return finish(
              j,
              "failed",
              due,
              "the tables were synced again while this load was written; start a new load",
            );
          markLoad(
            tenantGraph(j.tenantId).view(j.loadId),
            engineLabel(loadOf(j)),
          );
          ingest(j);
          recordPins(j);
          if (j.plan.outcome === "timeout") {
            j.phase = "documents";
            return finish(
              j,
              "failed",
              due,
              `the agent took too long (gave up after ${MAX_ATTEMPTS} attempts)`,
              true,
            );
          }
        }
        j.queue = waiting(j.loadId);
        j.documentsTotal = j.queue.length;
        j.phase = "documents";
        break;
      case "documents": {
        // It stops with what it has, and goes on by itself once there is
        // more (wakeForAllowance).
        if (aiUsedUp(j.workspaceId)) {
          j.awaitsAllowance = true;
          return finish(j, "budget_exhausted", due, usedUpWords(j.workspaceId));
        }
        readOrReread(j, j.queue.shift()!, iso(due));
        markLoad(
          tenantGraph(j.tenantId).view(j.loadId),
          engineLabel(loadOf(j)),
        );
        j.documentsDone += 1;
        const spent =
          j.usdMicros >= LOAD_CAP_MICROS ||
          (j.plan.outcome === "budget_exhausted" && j.queue.length > 0);
        if (spent)
          return finish(
            j,
            "budget_exhausted",
            due,
            `the load spent its $${(LOAD_CAP_MICROS / 1e6).toFixed(2)} cap`,
          );
        break;
      }
      case "finishing": {
        // A resend sends what its load holds, and reads no new document.
        if (j.kind === "resend") {
          const l = loadById(j.loadId);
          if (j.plan.outcome === "fail") {
            if (l) failValues(l);
            return finish(j, "failed", due, "the agent stopped answering");
          }
          if (l) sendValues(l, due);
          return finish(j, "succeeded", due);
        }
        // Documents uploaded while it ran are read into the load before it
        // finishes, when that load is (or now becomes) current.
        const current =
          j.kind === "load" || currentLoadId(j.ontologyId) === j.loadId;
        const late = current ? unread(j) : [];
        if (late.length) {
          j.queue = late;
          j.documentsTotal += late.length;
          j.phase = "documents";
          break;
        }
        // A reload stopped by its cap (`reloadOutcome`), whatever it read.
        if (j.reload?.outcome === "budget_exhausted")
          return finish(
            j,
            "budget_exhausted",
            due,
            `the load spent its $${(LOAD_CAP_MICROS / 1e6).toFixed(2)} cap`,
          );
        return finish(j, "succeeded", due);
      }
      case "deleting": {
        const l = loadById(j.loadId);
        if (j.plan.deleteOutcome === "fail") {
          if (l) l.status = "delete_failed";
          return finish(
            j,
            "failed",
            due,
            "the database refused the delete; try again",
          );
        }
        tenantGraph(j.tenantId).dropLoad(j.loadId);
        dropExtractions(j.loadId);
        if (l) l.status = "deleted";
        return finish(j, "succeeded", due);
      }
    }
  }
}

/**
 * The newest job that writes documents, when it stopped for the workspace's
 * AI with some of its load's left to read, and no newer load took that one's
 * place.
 */
function awaitsAllowance(ontologyId: string) {
  const job = jobsOf(ontologyId).find(
      (j) => j.kind !== "delete" && j.kind !== "resend",
    ),
    load = job?.awaitsAllowance ? loadById(job.loadId) : undefined;
  return job &&
    (load?.status === "ready" || load?.status === "partial") &&
    waiting(load.id).length &&
    !superseded(load)
    ? { job, load }
    : undefined;
}

/**
 * Goes on with the load that waits for AI, once there is some: an extract
 * into the current load, or a load job for one that isn't current yet, which
 * its end makes current as it would have (QueueFoundryAllowanceWake).
 */
function wakeForAllowance(ontologyId: string) {
  const stop = awaitsAllowance(ontologyId);
  if (!stop || jobsOf(ontologyId).some(live)) return;
  const { job, load } = stop;
  if (aiUsedUp(load.workspaceId)) return;
  if (currentLoadId(ontologyId) === load.id) {
    create(ontologyId, load, "extract", job.requestedBy);
    return;
  }
  Object.assign(load, { status: "writing", finishedAt: null });
  create(ontologyId, load, "load", job.requestedBy).phase = "documents";
}

/** Brings an ontology's jobs up to now, chained ones included. */
export function advanceLoads(ontologyId: string) {
  // PDFs read since: their sets' readers read them now.
  wakeReads();
  applyReleases(ontologyId);
  wakeForAllowance(ontologyId);
  for (let seen = -1; seen !== state.jobs.length; ) {
    seen = state.jobs.length;
    jobsOf(ontologyId).forEach(advance);
  }
}
beforeRead.push((tenantId) => {
  const ontologies = new Set(
    state.jobs.filter((j) => j.tenantId === tenantId).map((j) => j.ontologyId),
  );
  ontologies.forEach(advanceLoads);
});

function create(
  ontologyId: string,
  load: StoredLoad,
  kind: JobKind,
  requestedBy: RequestedBy,
  at = Date.now(),
): StoredJob {
  const j: StoredJob = {
    // A load's first job has its id; one that continues it has its own.
    id: kind === "load" && !loadJob(load) ? load.id : id(kind),
    loadId: load.id,
    workspaceId: load.workspaceId,
    ontologyId,
    tenantId: load.tenantId,
    kind,
    requestedBy,
    versionId: load.versionId,
    status: "queued",
    phase:
      kind === "extract" || kind === "resend"
        ? "documents"
        : kind === "delete"
          ? "deleting"
          : "provisioning",
    at,
    chunksDone: 0,
    documentsDone: 0,
    documentsTotal: 0,
    queue: [],
    usdMicros: 0,
    error: "",
    gated: 0,
    createdAt: iso(at),
    startedAt: null,
    finishedAt: null,
    plan: {
      stepMs: knobs.loadStepMs ?? STEP_MS,
      outcome: knobs.loadOutcome ?? "succeed",
      documentOutcome: knobs.documentOutcome ?? "succeed",
      deleteOutcome: knobs.deleteOutcome ?? "succeed",
    },
  };
  state.jobs.unshift(j);
  return j;
}

/**
 * A document finished uploading into a set, moved into one or was written
 * by a connector's sync, `by` saying whose work that is: what the ontology
 * does about it, as the WFE's fan-out does, or undefined when neither its
 * live job's load nor its current load reads the set (their versions'
 * scopes don't name it). It alone joins the first of those loads, when
 * that one reads the set; a live job reads it, or its end queues the
 * extract that does (OWED); with none live, an extract of the current load
 * reads it (QUEUED, the requester's work) unless that load holds it already
 * (HELD). A document of a set
 * with an allowance never joins a load a person's job is writing: that
 * person never pays for it, and the job's end owes the extract that reads
 * it, no one's work. A PDF whose text is still being read (`reading`) only
 * joins (READING): the read's end has it read (./documents.ts wakeReads). A
 * caller who may not write the ontology's database changes nothing
 * (SKIPPED).
 */
export function documentArrived(
  ontologyId: string,
  documentId: string,
  setId: string,
  canWrite: boolean,
  reading = false,
  by: Arrival = "person",
): DocumentReadOutcome | undefined {
  advanceLoads(ontologyId);
  const o = ontologyById(ontologyId);
  if (!o) return undefined;
  const running = jobsOf(ontologyId).find(live);
  const readers = [
    running && running.kind !== "delete" ? loadById(running.loadId) : undefined,
    loadById(currentLoadId(ontologyId) || ""),
  ].filter((l): l is StoredLoad => !!l);
  if (
    !readers.some((l) =>
      versionScope(l.ontologyId, l.versionId).includes(setId),
    )
  )
    return undefined;
  if (!canWrite) return "FOUNDRY_DOCUMENT_READ_OUTCOME_SKIPPED";
  const personWrites =
    running?.kind !== "delete" && running?.requestedBy === "person";
  if (!(by === "allowance" && personWrites)) joinScope(readers[0]!, documentId);
  if (reading) return "FOUNDRY_DOCUMENT_READ_OUTCOME_READING";
  if (running) {
    state.owed.add(ontologyId);
    return "FOUNDRY_DOCUMENT_READ_OUTCOME_OWED";
  }
  const current = readers[0]!;
  if (!waiting(current.id).includes(documentId))
    return "FOUNDRY_DOCUMENT_READ_OUTCOME_HELD";
  create(ontologyId, current, "extract", by === "person" ? "person" : "system");
  return "FOUNDRY_DOCUMENT_READ_OUTCOME_QUEUED";
}

/**
 * An ontology is deleted: its live job and generation stop, nothing is
 * current, and every load is deleted from the database (at once here; the WFE drains them
 * with delete jobs).
 */
export function ontologyDeleted(ontologyId: string) {
  advanceLoads(ontologyId);
  generationsEnded(ontologyId);
  for (const l of loadsOf(ontologyId))
    if (enrichmentLive(l.enrichment))
      endEnrichment(undefined, l, l.enrichment!, Date.now(), {
        status: "cancelled",
      });
  state.purgesOwed.delete(ontologyId);
  for (const j of jobsOf(ontologyId).filter(live))
    Object.assign(j, {
      status: "cancelled",
      error: "the ontology was deleted",
      finishedAt: now(),
    });
  state.current.delete(ontologyId);
  state.owed.delete(ontologyId);
  for (const l of loadsOf(ontologyId)) {
    tenantGraph(l.tenantId).dropLoad(l.id);
    dropExtractions(l.id);
    l.status = "deleted";
  }
}

// ---------------------------------------------------------------- Subgraph reloads
// POST .../loads/{id}:reload, as the WFE's ReloadFoundryLoad and the graph
// worker's reload job (the L5 contract): on a version with subgraphs, the
// current load's tables that the selected subgraphs' mappings read are
// brought up to their newest snapshots in place, every other table as the
// load holds it, then the documents the load waits for are read; no new
// load is written. With `versionId`, the ontology's current version (the
// load's `remapVersionId`), the load also moves to it in place (a remap):
// its version becomes that one, documents of sets only that version reads
// join it, and the documents the selection's routes read are owed a read
// again (state.rereads). A reload that may have written and then failed
// (`reloadOutcome: "interrupted"`) queues a full refresh load of its
// version, its client token `reload-refresh:<job id>`. A reload moving the
// load keeps a set-current from moving it (moveCurrentLoad) and refuses a
// finding's Add this link (reloadRunning). The mock writes no rows for a
// reload (its Stripe rows never change), only what it pins.
//
// The current load's `subgraphs` say where each stands (loadSubgraphs), by
// the newest job that covers it: RELOADING while a live load or reload of
// the load does; else FAILED when that job failed, PARTIAL while documents
// of its routes wait, READY once none does. Never for a grantee, nor while
// the deployment doesn't split ontologies (`subgraphSplit: false`, which
// refuses :reload too).

/** A connector table's key among a load's snapshots. */
const pinKey = (t: { connectorId: string; table: string }) =>
  `${t.connectorId}\u0000${t.table}`;

/** A connector table as people read it: "<connector> / <table>". */
const tableName = (t: { connectorId: string; table: string }) =>
  `${connectionName(t.connectorId) ?? t.connectorId} / ${t.table}`;

/** Each connector table's newest snapshot (its syncedAt), by pinKey. */
function newestSnapshots(workspaceId: string) {
  return new Map(
    workspaceConnectors(workspaceId).flatMap((c) =>
      (c.tables || []).flatMap((t) =>
        t.syncedAt
          ? [
              [pinKey({ connectorId: c.id, table: t.name }), t.syncedAt] as [
                string,
                string,
              ],
            ]
          : [],
      ),
    ),
  );
}

/**
 * What a version of the ontology reads by subgraph (../subgraph-reads.ts),
 * from its files, its generation's tables and its scope.
 */
function subgraphReadsOf(ontologyId: string, versionId: string): ReloadReads {
  const v = ontologyVersion(ontologyId, versionId);
  const inputs = versionInputs(ontologyId, versionId);
  return reloadReads(
    v?.version ?? 0,
    v?.definition,
    (inputs?.tables || []).map((t) => ({
      connectorId: t.connectorId || "",
      table: t.table || "",
      source: sourceId(t.connectorId || "", t.table || ""),
    })),
    inputs?.documents || [],
    versionScope(ontologyId, versionId),
  );
}

/**
 * What a load job read: the snapshot of each table its version's
 * generation names that is synced (foundry_load_sources), else of each
 * synced table its mappings name.
 */
function recordPins(j: StoredJob) {
  const l = loadById(j.loadId);
  if (!l) return;
  const mappings = String(
    (ontologyVersion(j.ontologyId, j.versionId)?.definition as Definition)
      ?.mappings_toml || "",
  );
  const named = new Set(
    (versionInputs(j.ontologyId, j.versionId)?.tables || []).map((t) =>
      pinKey({ connectorId: t.connectorId || "", table: t.table || "" }),
    ),
  );
  for (const c of workspaceConnectors(j.workspaceId))
    for (const t of c.tables || []) {
      const key = pinKey({ connectorId: c.id, table: t.name });
      if (
        t.syncedAt &&
        (named.has(key) || mappings.includes(sourceId(c.id, t.name)))
      )
        l.pins.set(key, t.syncedAt);
    }
}

/** Whether a reload of the ontology's current load is queued or running. */
export function reloadRunning(ontologyId: string) {
  advanceLoads(ontologyId);
  const current = currentLoadId(ontologyId);
  return jobsOf(ontologyId).some(
    (j) => live(j) && j.kind === "reload" && j.loadId === current,
  );
}

/**
 * Reads one document of a job's queue: a remap's re-read costs a read and
 * leaves what the load made of it as it is (the mock's documents say the
 * same whatever version reads them); any other is read as a load reads it.
 */
function readOrReread(j: StoredJob, documentId: string, at: string) {
  const owed = state.rereads.get(j.loadId);
  if (!owed?.delete(documentId)) return read(j, documentId, at);
  if (!owed.size) state.rereads.delete(j.loadId);
  j.usdMicros += DOCUMENT_USD_MICROS;
}

/** Joins names as the backend's refusals quote them: "`a` and `b`". */
const quoted = (names: readonly string[]) =>
  andList(names.map((n) => `\`${n}\``));

/**
 * A reload's Ingest step: true once it ended the job. A marker a set-current
 * left behind is folded to the load's version first. Then it ends as
 * `reloadOutcome` says, or writes: the selection's tables at their newest
 * snapshots and, for a remap, the load at its new version, the documents
 * of sets only that version reads joined, and the selection's routes'
 * documents owed a read again.
 */
function reloadIngest(j: StoredJob, due: number): boolean {
  const l = loadById(j.loadId),
    r = j.reload;
  if (!l || !r) {
    finish(j, "failed", due, "load not found");
    return true;
  }
  const view = tenantGraph(j.tenantId).view(j.loadId);
  if (l.markerVersionId) {
    delete l.markerVersionId;
    markLoad(view, engineLabel(l));
  }
  const to = ontologyVersion(j.ontologyId, j.versionId)?.version ?? 0;
  const remap = r.from !== undefined;
  if (r.outcome === "fail") {
    finish(
      j,
      "failed",
      due,
      "this load can't be reloaded in place: its tables' positions don't match what it holds; load it again in full",
    );
    return true;
  }
  if (remap && r.outcome === "not_confined") {
    finish(
      j,
      "failed",
      due,
      `v${to} changes the ontology in a way the load can't take in place: \`Invoice.amount_due\` changed type; load v${to} in full`,
    );
    return true;
  }
  if (remap && r.outcome === "outside_selection") {
    const others = subgraphReadsOf(j.ontologyId, j.versionId)
      .subgraphs.map((s) => s.name)
      .filter((n) => !r.subgraphs.includes(n));
    const outside = others.slice(0, 1);
    finish(
      j,
      "failed",
      due,
      `v${to} also changes ${quoted(outside.length ? outside : ["core"])}; reload ${quoted([...r.subgraphs, ...(outside.length ? outside : ["core"])].sort())} together, or load v${to} in full`,
    );
    return true;
  }
  if (r.outcome === "interrupted") {
    // It may have written: a full load of its version replaces it, whether
    // or not the ontology refreshes on its own.
    const refresh: StoredLoad = {
      ...l,
      id: id("load"),
      versionId: j.versionId,
      markerVersionId: undefined,
      clientToken: `reload-refresh:${j.id}`,
      origin: "refresh",
      status: "writing",
      createdAt: iso(due),
      finishedAt: null,
      decisions: decisionsFor(j.ontologyId),
      enrichment: undefined,
      pins: new Map(),
    };
    state.loads.unshift(refresh);
    joinScope(refresh);
    create(j.ontologyId, refresh, "load", "system", due);
    state.refreshes.set(j.id, refresh.id);
    finish(
      j,
      "failed",
      due,
      `the reload stopped part way; Helix is loading v${to} again in full`,
    );
    return true;
  }
  for (const [key, snapshot] of r.fresh) l.pins.set(key, snapshot);
  j.chunksDone += r.fresh.size;
  if (remap) {
    // The routes the engine reads again (its marker_moved's
    // reextract_routes), by their sets in either version, as the graph
    // worker's remapReread owes them: every document of the load for a
    // route of every set.
    const bundle = (versionId: string) => {
      const v = ontologyVersion(j.ontologyId, versionId);
      return v && versionFormat(v) === "agent_bundle"
        ? readAgentBundle(v.definition)
        : undefined;
    };
    const base = bundle(r.from!),
      next = bundle(j.versionId);
    l.versionId = j.versionId;
    for (const other of state.jobs)
      if (other.loadId === l.id && live(other)) other.versionId = j.versionId;
    joinScope(l);
    const held = loadDocuments(l.id),
      sets = new Set(
        base && next
          ? rereadSetIds(
              reextractRoutes(base, next),
              next,
              base,
              held.map((d) => d.setId),
            )
          : [],
      );
    const owed = held
      .filter((d) => d.extraction && sets.has(d.setId))
      .map((d) => d.id);
    if (owed.length)
      state.rereads.set(
        l.id,
        new Set([...(state.rereads.get(l.id) ?? []), ...owed]),
      );
  }
  for (const name of r.subgraphs) {
    const n = knobs.reloadUnsettled?.[name];
    if (n) r.unsettled[name] = n;
  }
  markLoad(view, engineLabel(loadOf(j)));
  return false;
}

/**
 * What a reload's end does besides any job's: once it wrote, the tables
 * synced since (`tablesBehind`) are no longer behind for its selection and,
 * when it succeeded, their documents no longer wait (`documentsWaiting`),
 * and a partial load with nothing waiting is ready; a cap that stopped it
 * with documents waiting owes the extract that reads them.
 */
function endReload(j: StoredJob, l: StoredLoad, status: JobStatus) {
  if (status === "failed" || status === "cancelled" || !j.reload) return;
  for (const name of j.reload.subgraphs) {
    if (knobs.tablesBehind) delete knobs.tablesBehind[name];
    if (status === "succeeded" && knobs.documentsWaiting)
      delete knobs.documentsWaiting[name];
  }
  if (waiting(l.id).length) {
    if (status === "budget_exhausted") state.owed.add(j.ontologyId);
  } else if (status === "succeeded" && l.status === "partial")
    l.status = "ready";
}

/**
 * Where each subgraph of a load stands (`subgraphs`), and the version a
 * remap would move it to (`remapVersionId`): only on the current load whose
 * version declares subgraphs, while the deployment splits ontologies.
 */
function loadSubgraphs(
  l: StoredLoad,
): Pick<FoundryLoad, "subgraphs" | "remapVersionId"> {
  if (!splitSubgraphsOn() || currentLoadId(l.ontologyId) !== l.id) return {};
  const reads = subgraphReadsOf(l.ontologyId, l.versionId);
  if (!reads.subgraphs.length) return {};
  const blocked =
    reads.enriches ??
    reads.unnamed ??
    (l.pins.size
      ? undefined
      : "this load was written before Helix recorded its tables' snapshots; load it again in full once, then reload its subgraphs");
  const newest = newestSnapshots(l.workspaceId);
  const jobs = state.jobs.filter((j) => j.loadId === l.id);
  const waitingIds = new Set(waiting(l.id)),
    docs = loadDocuments(l.id).filter((d) => waitingIds.has(d.id));
  const covers = (j: StoredJob, name: string) =>
    j.kind === "load" ||
    (j.kind === "reload" && !!j.reload?.subgraphs.includes(name));
  const subgraphs = reads.subgraphs.map((s): FoundryLoadSubgraph => {
    // The knob says how many of its tables a sync changed: never more
    // than it reads.
    const knob = knobs.tablesBehind?.[s.name];
    const behind =
      knob !== undefined
        ? Math.min(Math.max(knob, 0), s.tables.length)
        : s.tables.filter((t) => {
            const at = newest.get(pinKey(t));
            return at !== undefined && at !== l.pins.get(pinKey(t));
          }).length;
    const waitingHere =
      docs.filter((d) => s.allSets || s.sets.includes(d.setId)).length +
      (knobs.documentsWaiting?.[s.name] ?? 0);
    const running = jobs.find((j) => live(j) && covers(j, s.name));
    // The newest ended job that covers it: jobs are newest first, and a
    // cancelled one covers nothing.
    const covering = jobs.find(
      (j) => !live(j) && j.status !== "cancelled" && covers(j, s.name),
    );
    const row: FoundryLoadSubgraph = {
      name: s.name,
      tables: s.tables.length,
      tablesBehind: behind,
      documentsWaiting: waitingHere,
      sharedWith: s.sharedWith,
      unsettled: String(covering?.reload?.unsettled[s.name] ?? 0),
    };
    const why = knobs.reloadBlocked?.[s.name] ?? blocked;
    if (why) row.blocked = why;
    if (running)
      return {
        ...row,
        status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING",
        jobId: running.id,
        jobKind: running.kind as "load" | "reload",
      };
    const by = covering
      ? {
          jobId: covering.id,
          jobKind: covering.kind as "load" | "reload",
          at: covering.finishedAt,
        }
      : // A load whose load job is gone reads as its row says.
        { jobId: l.id, jobKind: "load" as const, at: l.finishedAt };
    if (covering?.status === "failed") {
      const refresh = state.refreshes.get(covering.id);
      return {
        ...row,
        status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED",
        jobId: by.jobId,
        jobKind: by.jobKind,
        error: covering.error,
        ...(refresh ? { refreshLoadId: refresh } : {}),
      };
    }
    return {
      ...row,
      status: waitingHere
        ? "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL"
        : "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
      jobId: by.jobId,
      jobKind: by.jobKind,
      loadedAt: by.at,
    };
  });
  const current = currentVersionOf(l.ontologyId);
  const remap =
    knobs.remapInPlace !== false &&
    current &&
    current !== l.versionId &&
    subgraphReadsOf(l.ontologyId, current).subgraphs.length > 0
      ? current
      : undefined;
  return remap ? { subgraphs, remapVersionId: remap } : { subgraphs };
}

const MAX_RELOAD_TOKEN = 64;
const SELECTION = "subgraphs: name 1 to 16 different subgraphs";

/** A request's selection, sorted, or undefined when it isn't 1 to 16 distinct valid names. */
function selectionOf(given: unknown): string[] | undefined {
  if (!Array.isArray(given)) return undefined;
  const names = given.filter((n): n is string => typeof n === "string");
  const sorted = [...names].sort();
  return names.length === given.length &&
    sorted.length >= 1 &&
    sorted.length <= 16 &&
    new Set(sorted).size === sorted.length &&
    sorted.every((n) => subgraphName(n))
    ? sorted
    : undefined;
}

/**
 * The :reload route's answer for `o`'s load `loadId`, once its token and
 * selection read, the deployment splits ontologies and the caller manages
 * the workspace: as the WFE's store checks a request, in its order, the
 * load and a replayed token, the load's state, a remap's version, the
 * month, a live job, a finding's move, the version's subgraphs, the load's
 * snapshots, and each table it pins.
 */
function queueReload(
  o: StoredOntology,
  loadId: string,
  clientToken: string,
  subgraphs: string[],
  versionId: string | undefined,
  req: MockRequest,
): MockReply {
  advanceLoads(o.id);
  const l = loadById(loadId);
  if (!l || l.ontologyId !== o.id) return fail("NOT_FOUND", "load not found");
  // A client token is one job's, whatever its kind: the same reload of
  // this load returns the load; anything else is refused. What was asked is
  // the held job's, never the load's version now, which the job's own move
  // may have changed: a remap is the one naming its target; a reload at the
  // load's version names none, or its own version or the load's.
  const reused = fail(
    "INVALID_ARGUMENT",
    "client_token was already used for another job",
  );
  if (
    loadsOf(o.id).some((x) => x.clientToken === clientToken) ||
    jobsOf(o.id).some((j) => j.retryToken === clientToken)
  )
    return reused;
  const held = jobsOf(o.id).find((j) => j.reload?.clientToken === clientToken);
  if (held)
    return held.loadId === l.id &&
      held.reload!.subgraphs.join() === subgraphs.join() &&
      (held.reload!.from !== undefined
        ? versionId === held.versionId
        : versionId === undefined ||
          versionId === held.versionId ||
          versionId === l.versionId)
      ? ok({ load: toLoad(l) } satisfies LoadResponse)
      : reused;
  const remapTo =
    versionId && versionId !== l.versionId ? versionId : undefined;
  if (currentLoadId(o.id) !== l.id)
    return fail(
      "FAILED_PRECONDITION",
      "only the current load can be reloaded; make this load current first",
    );
  if (l.status !== "ready" && l.status !== "partial")
    return fail(
      "FAILED_PRECONDITION",
      `this load is ${l.status === "writing" ? "being written" : l.status === "deleting" ? "being deleted" : l.status === "delete_failed" ? "failing to be deleted" : l.status}; a subgraph can be reloaded only into a ready or partial load`,
    );
  const from = ontologyVersion(o.id, l.versionId);
  let target = from;
  if (remapTo !== undefined) {
    target = ontologyVersion(o.id, remapTo);
    if (!target) return fail("NOT_FOUND", "ontology version not found");
    if (knobs.remapInPlace === false)
      return fail(
        "FAILED_PRECONDITION",
        `moving the load to another version in place is off on this deployment; load v${target.version} in full`,
      );
    const current = ontologyVersion(o.id, currentVersionOf(o.id) || "");
    if (!current)
      return fail(
        "FAILED_PRECONDITION",
        "the ontology has no current version to reload into its current load",
      );
    if (current.id !== target.id)
      return fail(
        "FAILED_PRECONDITION",
        `only the ontology's current version, v${current.version}, can be reloaded into its current load`,
      );
    const def = target.definition as { format?: string; status?: string };
    if (def.format !== "agent_bundle")
      return fail(
        "FAILED_PRECONDITION",
        "only an ontology agent draft can be loaded; generate one",
      );
    if (def.status !== "done")
      return fail(
        "FAILED_PRECONDITION",
        `this draft ended as ${def.status}; only a finished draft can be loaded`,
      );
  }
  if (!target || !from) return fail("NOT_FOUND", "ontology version not found");
  if (remapTo !== undefined) {
    const used = loadRefusal(o, remapTo, req);
    if (used) return used;
  }
  if (jobsOf(o.id).some(live))
    return fail(
      "FAILED_PRECONDITION",
      "a load or job of this ontology is queued or running; reload once it ends",
    );
  if (fillMoving(o.id) || fillGivenUp(o.id))
    return fail(
      "FAILED_PRECONDITION",
      "a suggested link is being added to this load; reload once it ends, or load it again in full",
    );
  const reads = subgraphReadsOf(o.id, target.id);
  const n = target.version;
  if (!reads.subgraphs.length)
    return fail(
      "FAILED_PRECONDITION",
      `v${n} declares no subgraphs; load it again in full`,
    );
  if (remapTo !== undefined && !subgraphReadsOf(o.id, from.id).subgraphs.length)
    return fail(
      "FAILED_PRECONDITION",
      `the current load's v${from.version} declares no subgraphs; load v${n} in full`,
    );
  const unknown = subgraphs.find(
    (name) => !reads.subgraphs.some((s) => s.name === name),
  );
  if (unknown)
    return fail(
      "INVALID_ARGUMENT",
      `v${n} declares no subgraph \`${unknown}\``,
    );
  if (reads.enriches) return fail("FAILED_PRECONDITION", reads.enriches);
  const blocked = subgraphs.find((name) => knobs.reloadBlocked?.[name]);
  if (blocked)
    return fail("FAILED_PRECONDITION", knobs.reloadBlocked![blocked]!);
  if (!l.pins.size)
    return fail(
      "FAILED_PRECONDITION",
      "this load was written before Helix recorded its tables' snapshots; load it again in full once, then reload its subgraphs",
    );
  if (reads.unnamed) return fail("FAILED_PRECONDITION", reads.unnamed);
  // Each table the version maps: the selection's at its newest snapshot,
  // every other where the load holds it, which it must.
  const newest = newestSnapshots(o.workspaceId);
  const fresh = new Map<string, string>();
  for (const t of reads.mapped) {
    const key = pinKey(t);
    const mine = t.by.find((by) => subgraphs.includes(by));
    if (mine) {
      const at = newest.get(key);
      if (!at)
        return fail(
          "FAILED_PRECONDITION",
          `${tableName(t)} has no synced data yet; sync it, then reload \`${mine}\``,
        );
      fresh.set(key, at);
    } else if (!l.pins.has(key) || connectionName(t.connectorId) === undefined)
      return fail(
        "FAILED_PRECONDITION",
        t.by[0]
          ? `the load holds no snapshot of ${tableName(t)}, which \`${t.by[0]}\` reads; load it again in full`
          : `the load holds no snapshot of ${tableName(t)}; load it again in full`,
      );
  }
  const j = create(o.id, l, "reload", "person");
  j.versionId = target.id;
  j.reload = {
    subgraphs,
    ...(remapTo !== undefined ? { from: from.id } : {}),
    clientToken,
    fresh,
    ...(knobs.reloadOutcome ? { outcome: knobs.reloadOutcome } : {}),
    unsettled: {},
  };
  if (knobs.reloadOutcome === "budget_exhausted")
    j.plan.outcome = "budget_exhausted";
  return ok({ load: toLoad(l) } satisfies LoadResponse);
}

const progressOf = (j: StoredJob) => ({
  chunksDone: j.chunksDone,
  documentsDone: j.documentsDone,
  documentsTotal: j.documentsTotal,
});

const toJob = (j: StoredJob): GraphJob => ({
  id: j.id,
  kind: j.kind,
  loadId: j.loadId,
  versionId: j.versionId,
  status: j.status,
  phase: j.phase,
  progress: progressOf(j),
  usdMicros: String(j.usdMicros),
  error: j.error,
  createdAt: j.createdAt,
  startedAt: j.startedAt,
  finishedAt: j.finishedAt,
  ...(j.reload ? { subgraphs: [...j.reload.subgraphs] } : {}),
});

// As the WFE: the newest 20 jobs, with the count and spend of every job.
export const LISTED_JOBS = 20;
// The few words for a model failure class, as the WFE's ai.UnreadReason.
const UNREAD_REASONS: Record<string, string> = {
  quota: "provider quota",
  auth: "provider account",
  permission: "provider account",
  not_found: "provider account",
  private_host: "provider account",
  model_changed: "provider account",
  unavailable: "provider busy",
  rate_limited: "provider busy",
  timeout: "provider busy",
  context_too_long: "too long for the model",
  truncated: "too long for the model",
  refused: "model declined",
  "": "model failed",
};
const unreadReason = (f: string) => UNREAD_REASONS[f] ?? "model error";
// Why, as the WFE's ai.UnreadMessage says it.
const unreadWhy = (f: string) =>
  ({
    "provider quota": "the model provider's quota or credit ran out",
    "provider account": "the model provider refused the account or its models",
    "provider busy": "the model provider was busy",
    "too long for the model": "they were too long for the model",
    "model declined": "the model declined them",
    "model error": "the model rejected the request",
  })[unreadReason(f)] || "the model failed";
// The class a load's unread documents are told by, as the WFE's
// ai.UnreadFailure: the most common of those Helix re-reads (ai.Rereads),
// else the most common; a tie to the first by name.
const REREADS = new Set([
  "",
  "quota",
  "auth",
  "permission",
  "not_found",
  "unavailable",
  "rate_limited",
  "timeout",
]);
const unreadFailure = (failed: Map<string, number>) =>
  [...failed].sort(
    (a, b) =>
      Number(REREADS.has(b[0])) - Number(REREADS.has(a[0])) ||
      b[1] - a[1] ||
      a[0].localeCompare(b[0]),
  )[0]?.[0] || "";

/**
 * A load's documents the model left unread, as the WFE answers it: none
 * when it failed none; with a re-read 15 minutes after the load ended for a
 * current ready or partial load whose provider is to blame.
 */
function loadUnread(l: StoredLoad, current: boolean) {
  const u = loadModelReads(l.id);
  const failed = [...u.failed.values()].reduce((n, c) => n + c, 0);
  if (!failed) return undefined;
  const live = state.jobs.some(
    (j) =>
      j.loadId === l.id && (j.status === "queued" || j.status === "running"),
  );
  const f = unreadFailure(u.failed),
    reason = unreadReason(f);
  const passes = [...u.failed.keys()].some((c) => REREADS.has(c));
  return {
    documents: failed + (live ? 0 : u.unrecorded),
    modelFailure: f,
    reason,
    rereadAt:
      passes &&
      current &&
      !live &&
      l.finishedAt &&
      (l.status === "ready" || l.status === "partial")
        ? iso(Date.parse(l.finishedAt) + 15 * 60_000)
        : null,
  };
}

const toLoad = (l: StoredLoad): FoundryLoad => {
  const jobs = state.jobs.filter((j) => j.loadId === l.id);
  const current = currentLoadId(l.ontologyId) === l.id;
  return {
    unread: loadUnread(l, current),
    id: l.id,
    versionId: l.versionId,
    version: versionName(l),
    status: l.status as LoadStatus,
    current: currentLoadId(l.ontologyId) === l.id,
    origin: l.origin,
    createdAt: l.createdAt,
    finishedAt: l.finishedAt,
    jobs: jobs.slice(0, LISTED_JOBS).map(toJob),
    jobCount: jobs.length,
    usdMicros: String(jobs.reduce((n, j) => n + j.usdMicros, 0)),
    // As protojson writes it: int64 counts as strings, stoppedBy (proto3
    // optional) only on a partial step, and no step for a version that
    // enriches no one.
    enrichment: l.enrichment
      ? {
          ...l.enrichment.state,
          ...Object.fromEntries(
            Object.entries(l.enrichment.counts).map(([k, v]) => [k, String(v)]),
          ),
          credits: String(l.enrichment.credits),
          publishedAt: l.enrichment.publishedAt,
        }
      : null,
    ...loadSubgraphs(l),
    ...(continuable(l) ? { continuable: true } : {}),
  };
};

/**
 * A load read alone, as the WFE answers GetFoundryLoad: with what it made
 * of its documents, by set, when it holds any. The list has none, and nor
 * has the answer to a call that changes a load.
 */
const toLoadAlone = (l: StoredLoad): FoundryLoad => {
  const mappings = String(
    (
      ontologyVersion(l.ontologyId, l.versionId)?.definition as
        | Definition
        | undefined
    )?.mappings_toml || "",
  );
  const documentSets = loadDocumentSets(l.id, (setId) =>
    isRouted(mappings, setId),
  );
  const count = knobs.rowsLeftOut || 0,
    mapping = /^\[mappings\.(\w+)\]/m.exec(mappings)?.[1];
  return {
    ...toLoad(l),
    ...(documentSets.length ? { documentSets } : {}),
    ...(count && mapping && l.status !== "writing"
      ? {
          rowsLeftOut: {
            count: String(count),
            mappings: [
              {
                mapping,
                count: String(count),
                examples: Array.from(
                  { length: Math.min(count, 3) },
                  (_, i) =>
                    `mapping \`${mapping}\`, row \`A${i + 1}\`, row_key: an earlier row has the same row key, equal after trimming surrounding whitespace: the source holds "A${i + 1}" and "A${i + 1} "`,
                ),
              },
            ],
          },
        }
      : {}),
  };
};

/**
 * The load a grantee reads, as it may see it: which version it holds, when
 * it was written and the tables it reads of it (`tables`), without its
 * jobs, their spend, its People enrichment step or what it made of its
 * documents.
 */
const granteeLoad = (
  l: StoredLoad,
  tables: readonly LoadTable[],
): FoundryLoad => {
  const out: FoundryLoad = {
    ...toLoad(l),
    current: true,
    jobs: [],
    jobCount: 0,
    usdMicros: "0",
    enrichment: null,
    // A shortfall counted on a table it can't read keeps its period alone.
    sources: loadSources(l, tables).map((s) => ({
      ...s,
      ...(s.short && {
        short: s.short.map((x) =>
          tables.some(
            (t) =>
              t.connectorId === s.connectorId && t.table === x.countedTable,
          )
            ? x
            : { period: x.period },
        ),
      }),
    })),
  };
  // Never a grantee's: where each subgraph stands, or a remap.
  delete out.subgraphs;
  delete out.remapVersionId;
  // Nor may one continue it.
  delete out.continuable;
  return out;
};

type LoadTable = { connectorId: string; table: string };

/** The tables a load reads: its version's generation's connector tables. */
const loadTables = (l: StoredLoad): LoadTable[] =>
  (versionInputs(l.ontologyId, l.versionId)?.tables || []).flatMap((t) =>
    t.connectorId && t.table
      ? [{ connectorId: t.connectorId, table: t.table }]
      : [],
  );

/**
 * The snapshot a load holds of each of `tables`: the mock keeps no pins, so
 * a table's newest snapshot, as its connector lists it, when the load was
 * written after it (else no sync is recorded).
 */
function loadSources(
  l: StoredLoad,
  tables: readonly LoadTable[],
): FoundryLoadSource[] {
  const synced = new Map(
    workspaceConnectors(l.workspaceId).flatMap((c) =>
      (c.tables || []).map((t) => [`${c.id}\u001f${t.name}`, t] as const),
    ),
  );
  return tables.map((t) => {
    const snapshot = synced.get(`${t.connectorId}\u001f${t.table}`);
    const held =
      snapshot?.syncedAt && snapshot.syncedAt <= l.createdAt
        ? { syncId: snapshot.syncId || "", syncedAt: snapshot.syncedAt }
        : {};
    return {
      connectorId: t.connectorId,
      table: t.table,
      ...held,
      ...knobs.loadCoverage?.[t.table],
    };
  });
}

/**
 * How fresh each connector `sources` names is, as GetFoundryLoad answers
 * (FoundryLoadConnector): the oldest newest-snapshot of the tables named,
 * its newest sync and what keeps it from syncing (connectorProblem), never
 * its settings or a sync's own words. A deleted connector has none.
 */
function loadConnectors(
  workspaceId: string,
  sources: readonly FoundryLoadSource[],
): FoundryLoadConnector[] {
  const live = new Map(workspaceConnectors(workspaceId).map((c) => [c.id, c]));
  const named = [...new Set(sources.map((s) => s.connectorId || ""))];
  return named.flatMap((id) => {
    const c = live.get(id);
    if (!c) return [];
    const tables = sources.filter((s) => s.connectorId === id);
    const times = (c.tables || [])
      .filter((t) => tables.some((s) => s.table === t.name) && t.syncedAt)
      .map((t) => t.syncedAt!)
      .sort();
    const last = c.lastSync;
    // An API source has no schedule; SharePoint Server and Slack through
    // Helix's app sync as their sources send.
    const pushed =
      !c.schedule || c.kind === "sharepoint_server" || !!c.slackStatus;
    const problem: FoundryLoadConnector["problem"] = c.account?.broken
      ? "needs_sign_in"
      : c.schedule?.pausedReason
        ? "paused"
        : last?.status === "CONNECTOR_SYNC_STATUS_FAILED"
          ? "failed"
          : last?.status === "CONNECTOR_SYNC_STATUS_QUEUED" &&
              (last.attempts || 0) > 0 &&
              last.error
            ? "retrying"
            : "";
    return [
      {
        connectorId: c.id,
        name: c.name,
        kind: c.kind,
        syncedAt: times[0] ?? null,
        ...(last
          ? {
              lastSyncId: last.id,
              lastSyncStatus: last.status,
              lastSyncFinishedAt: last.finishedAt ?? null,
            }
          : {}),
        problem,
        nextSyncAt: c.schedule?.nextSyncAt ?? null,
        syncEverySeconds: pushed
          ? "0"
          : c.schedule?.effectiveEverySeconds || "0",
        pushed,
      },
    ];
  });
}

const BASE =
  "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}/loads" as const;

/**
 * A load of `versionId` written at once, whatever the knobs pace loads at:
 * ready and current before the next read, for a fixture that starts loaded
 * (../fixtures/subgraphs.ts).
 */
export function loadNow(o: StoredOntology, versionId: string): StoredLoad {
  const l = queueLoad(o, versionId, `seed:${o.id}:${versionId}`);
  if (!("clientToken" in l))
    throw new Error(`version ${versionId} of ${o.id} can't be loaded`);
  const job = state.jobs.find((j) => j.id === l.id)!;
  job.plan = {
    stepMs: 0,
    outcome: "succeed",
    documentOutcome: "succeed",
    deleteOutcome: "succeed",
  };
  advanceLoads(o.id);
  return l;
}

const tokenReused = () =>
  fail("INVALID_ARGUMENT", "client_token was already used for another request");

/**
 * Why a load of `versionId` that `req`'s caller asks is refused once the
 * workspace's AI is used up (requireLoadAllowance): it would read documents.
 * One that only writes tables is never refused.
 */
function loadRefusal(
  o: StoredOntology,
  versionId: string,
  req: MockRequest,
): MockReply | undefined {
  const mappings = String(
      ontologyVersion(o.id, versionId)?.definition.mappings_toml || "",
    ),
    read = versionScope(o.id, versionId).filter((s) => isRouted(mappings, s));
  return uploadedIn(o.workspaceId, read)
    ? allowanceRefusal(o.workspaceId, req)
    : undefined;
}

/**
 * Makes way for a load's job, or refuses it while a load or extract is live.
 * A delete stops: its load stays deleting and its delete runs again once the
 * job ends.
 */
function clearWay(ontologyId: string): MockReply | undefined {
  const running = jobsOf(ontologyId).find(live);
  if (running && running.kind !== "delete")
    return fail(
      "FAILED_PRECONDITION",
      "a load or extract of this ontology is already queued or running",
    );
  if (running)
    Object.assign(running, {
      status: "cancelled",
      error: "stopped for a new load; it runs again after",
      finishedAt: now(),
    });
  return undefined;
}

/**
 * Continues a load that failed or stopped at its budget, as the WFE's
 * RetryFoundryLoad: a job of its own writes on in the same load, from its
 * documents once its tables are in; a partial load's reads the documents
 * left while it serves. The same token returns the load.
 */
function continueLoad(
  o: StoredOntology,
  loadId: string,
  clientToken: string,
  req: MockRequest,
): MockReply {
  advanceLoads(o.id);
  const l = loadsOf(o.id).find((x) => x.id === loadId);
  const again = jobsOf(o.id).find((j) => j.retryToken === clientToken);
  if (again)
    return again.loadId === loadId && l
      ? ok({ load: toLoad(l) } satisfies LoadResponse)
      : tokenReused();
  if (
    state.loads.some(
      (x) => x.ontologyId === o.id && x.clientToken === clientToken,
    ) ||
    jobsOf(o.id).some((j) => j.reload?.clientToken === clientToken)
  )
    return tokenReused();
  if (!l) return fail("NOT_FOUND", "load not found");
  const used = loadRefusal(o, l.versionId, req);
  if (used) return used;
  const refuse = (message: string) => fail("FAILED_PRECONDITION", message);
  if (l.status === "deleting")
    return refuse("this load is being deleted already");
  if (l.status !== "failed" && l.status !== "partial")
    return refuse("only a failed or partial load can be continued");
  if (purgedProfiles(l))
    return refuse(
      "this load holds People enrichment profiles the workspace no longer allows; load the version again",
    );
  const last = loadJob(l);
  if (l.status === "failed") {
    if (!last?.continuable)
      return refuse(
        `this load can't be continued; start a new load${last?.error ? `. It failed with: ${last.error}` : ""}`,
      );
    if (superseded(l))
      return refuse(
        "a newer load is current, so this one can't be continued; start a new load",
      );
    if (l.origin === "staged" && loadsOf(o.id).some(pendingStaged))
      return refuse(
        "a staged load is already waiting; make it current or discard it first",
      );
  }
  const busy = clearWay(o.id);
  if (busy) return busy;
  joinScope(l);
  if (l.status === "partial") {
    if (!waiting(l.id).length)
      return refuse(
        "every document of this load has been read; there is nothing to continue",
      );
    create(o.id, l, "extract", "person").retryToken = clientToken;
  } else {
    l.status = "writing";
    l.finishedAt = null;
    const j = create(o.id, l, "load", "person");
    j.retryToken = clientToken;
    if (last?.phase === "documents") j.phase = "documents";
  }
  return ok({ load: toLoad(l) } satisfies LoadResponse);
}

/**
 * Queues a load of `versionId` on `o` with `clientToken`, as the WFE's
 * create-load does once the request is read: the same token returns its
 * load; a version that is missing or can't be loaded, a live load or
 * extract is refused, and, when `asked` is a person's or an agent's request
 * for it, one that would read documents once the workspace's AI is used up
 * (loadRefusal). A person's work. The new ontology
 * worker's first draft (loadWhenReady) queues its load this way too.
 * `staged` writes it beside the current load, never made current by its
 * end: refused without a current load, or while another staged load is
 * writing, ready or partial; the same token for another version, or staged
 * differently while the load shows it, is refused. The backend's order: the
 * replay, the version, the workspace's AI, the staged checks, then a live
 * job.
 */
export function queueLoad(
  o: StoredOntology,
  versionId: string,
  clientToken: string,
  staged = false,
  asked?: MockRequest,
): StoredLoad | MockReply {
  advanceLoads(o.id);
  const again = state.loads.find(
    (l) => l.ontologyId === o.id && l.clientToken === clientToken,
  );
  if (again)
    return again.versionId !== versionId
      ? fail(
          "INVALID_ARGUMENT",
          "client_token was already used for another version",
        )
      : (again.origin === "staged" && !staged) ||
          (again.origin === "user" &&
            staged &&
            (again.status === "writing" || again.status === "failed"))
        ? fail(
            "INVALID_ARGUMENT",
            "client_token was already used for a load staged differently",
          )
        : again;
  if (jobsOf(o.id).some((j) => j.retryToken === clientToken))
    return tokenReused();
  const v = ontologyVersion(o.id, versionId);
  if (!v) return fail("NOT_FOUND", "ontology version not found");
  const def = v.definition as { format?: string; status?: string };
  if (def.format !== "agent_bundle")
    return fail(
      "FAILED_PRECONDITION",
      "only an ontology agent draft can be loaded; generate one",
    );
  if (def.status !== "done")
    return fail(
      "FAILED_PRECONDITION",
      `this draft ended as ${def.status}; only a finished draft can be loaded`,
    );
  const evaluation = ruleEvaluationRefusal(v.definition);
  if (evaluation) return fail("FAILED_PRECONDITION", evaluation);
  const used = asked && loadRefusal(o, v.id, asked);
  if (used) return used;
  if (staged && !currentLoadId(o.id))
    return fail(
      "FAILED_PRECONDITION",
      "a staged load keeps the current load serving; load the ontology first",
    );
  if (staged && loadsOf(o.id).some(pendingStaged))
    return fail(
      "FAILED_PRECONDITION",
      "a staged load is already waiting; make it current or discard it first",
    );
  const busy = clearWay(o.id);
  if (busy) return busy;
  const l: StoredLoad = {
    id: id("load"),
    workspaceId: o.workspaceId,
    ontologyId: o.id,
    tenantId: o.tenantId,
    versionId: v.id,
    clientToken,
    origin: staged ? "staged" : "user",
    status: "writing",
    createdAt: now(),
    finishedAt: null,
    decisions: decisionsFor(o.id),
    pins: new Map(),
  };
  state.loads.unshift(l);
  joinScope(l);
  create(o.id, l, "load", "person");
  return l;
}

/**
 * The :read route's answer, for req's caller (a grantee through its grants),
 * of readsJson over the load req.params names (workspaceId, ontologyId,
 * loadId): what the dashboards' preview and publish read too.
 */
/**
 * Why a day to answer or read as of is refused, as the backend's
 * engine.ParseValidAt words it, or undefined for a day it takes: a
 * calendar date, YYYY-MM-DD, not after today (UTC).
 */
export function validAtRefusal(day: string): string | undefined {
  const at = /^\d{4}-\d{2}-\d{2}$/.test(day)
    ? new Date(`${day}T00:00:00Z`)
    : undefined;
  if (
    !at ||
    Number.isNaN(at.getTime()) ||
    at.toISOString().slice(0, 10) !== day
  )
    return `valid_at "${day}" is not a date, YYYY-MM-DD`;
  const today = now().slice(0, 10);
  return day > today
    ? `valid_at ${day} is after today (${today}, UTC): no load records the future`
    : undefined;
}

// What can only show the load as it is now, by read kind: under a valid_at
// every read but view and evidence fails current_only, as the engine's do.
const CURRENT_ONLY: Record<string, string> = {
  entity: "an entity read gives what rules derive now",
  pattern: "a pattern reads facts and rules as they hold now",
  explain: "a proof is of what rules derive now",
  violations: "violation records are as the load holds them now",
  query: "a query reads the load as it is now",
};

export function readLoad(req: MockRequest, readsJson: unknown): MockReply {
  const s = ontologyOf(req);
  if (!isScope(s)) return s;
  // A grantee reads its granted load whatever the database's project.
  if (knobs.ontologyDatabaseHidden && !req.grantee)
    return fail("PERMISSION_DENIED", "permission denied");
  if (req.grantee && req.params.loadId !== req.grantee.load?.loadId)
    return fail("NOT_FOUND", "load not found");
  const reads = readsOf(readsJson);
  if (typeof reads === "string") return fail("INVALID_ARGUMENT", reads);
  const validAt = (req.body as { validAt?: string } | undefined)?.validAt || "";
  const dayRefusal = validAt ? validAtRefusal(validAt) : undefined;
  if (dayRefusal) return fail("INVALID_ARGUMENT", dayRefusal);
  advanceLoads(s.o.id);
  const l = loadsOf(s.o.id).find((x) => x.id === req.params.loadId);
  if (!l) return fail("NOT_FOUND", "load not found");
  if (l.status === "deleting" || l.status === "delete_failed")
    return fail("FAILED_PRECONDITION", "the load is being deleted");
  if (knobs.readsBusy) {
    knobs.readsBusy -= 1;
    return fail(
      "RESOURCE_EXHAUSTED",
      "the workspace already runs 4 graph reads; try again when one ends",
    );
  }
  // A gated database's reads are refused in the gate's words.
  const gated = gatedQueries();
  if (gated) return fail("FAILED_PRECONDITION", gated);
  // A database still starting reaches the WFE only as a failed read.
  if (startingRefuses(l.tenantId))
    return fail("UNAVAILABLE", "the graph reader failed; try again");
  // Of a load it holds only some of, a grantee reads what its sources
  // fill (../graph/view.ts).
  const def = (ontologyVersion(l.ontologyId, l.versionId)?.definition ||
    {}) as Definition;
  // Told of the subgraphs its subgraph grants give: none, it reads the
  // version whole; some, the engine names no other.
  const told = req.grantee?.load?.partial ? req.grantee.subgraphs(s.o.id) : [];
  const view = req.grantee?.load?.partial
    ? viewOf(
        told.length
          ? { ...req.grantee.visibility(s.o.id), subgraphs: told }
          : req.grantee.visibility(s.o.id),
        toldOntology(String(def.ontology_toml || ""), told),
        String(def.mappings_toml || ""),
      )
    : undefined;
  const model = rulesOf(l, view);
  return ok({
    resultJson: JSON.stringify({
      asked_at: now().slice(0, 10),
      ...(validAt ? { valid_at: validAt } : {}),
      results: reads.map((r) => {
        const kind = Object.keys(r)[0] || "";
        return validAt && CURRENT_ONLY[kind]
          ? {
              error: {
                code: "current_only",
                message: `${CURRENT_ONLY[kind]}, so it can't answer as of ${validAt} (valid_at)`,
              },
            }
          : answer(model, r, { errors: knobs.readErrors, view });
      }),
      stats: { instances: model.facts.size, wall_ms: 1 },
    }),
  } satisfies ReadFoundryGraphResponse);
}

export const loadRoutes: MockRoute[] = [
  {
    method: "POST",
    path: BASE,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      const body = (req.body || {}) as Partial<CreateLoadRequest>;
      const clientToken = body.clientToken || "";
      if (!clientToken || clientToken.length > 128)
        return fail(
          "INVALID_ARGUMENT",
          "clientToken must be 1 to 128 characters",
        );
      const l = queueLoad(
        s.o,
        body.versionId || "",
        clientToken,
        body.staged === true,
        req,
      );
      return "clientToken" in l
        ? ok({ load: toLoad(l) } satisfies LoadResponse)
        : l;
    },
  },
  {
    method: "GET",
    path: BASE,
    handle: (req) => {
      const s = ontologyOf(req);
      if (!isScope(s)) return s;
      advanceLoads(s.o.id);
      const granted = req.grantee?.load?.loadId;
      return ok({
        loads: granted
          ? loadsOf(s.o.id)
              .filter((l) => l.id === granted)
              .map((l) => granteeLoad(l, req.grantee!.seen(s.o.id).tables))
          : loadsOf(s.o.id).map(toLoad),
      } satisfies ListLoadsResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/{id}`,
    handle: (req) => {
      const s = ontologyOf(req);
      if (!isScope(s)) return s;
      advanceLoads(s.o.id);
      const granted = req.grantee?.load?.loadId;
      const l = loadsOf(s.o.id).find((x) => x.id === req.params.id);
      if (!l || (granted && l.id !== granted))
        return fail("NOT_FOUND", "load not found");
      const load = granted
        ? granteeLoad(l, req.grantee!.seen(s.o.id).tables)
        : { ...toLoadAlone(l), sources: loadSources(l, loadTables(l)) };
      return ok({
        load: {
          ...load,
          connectors: loadConnectors(s.o.workspaceId, load.sources || []),
        },
      } satisfies LoadResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}/{id}:set-current`,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      advanceLoads(s.o.id);
      const l = loadsOf(s.o.id).find((x) => x.id === req.params.id);
      if (!l) return fail("NOT_FOUND", "load not found");
      if (l.status !== "ready" && l.status !== "partial")
        return fail(
          "FAILED_PRECONDITION",
          "only a ready or partial load can be made current",
        );
      // Its profiles were deleted when People enrichment was turned off
      // (the WFE's FoundryLoadPurged).
      if (purgedProfiles(l))
        return fail(
          "FAILED_PRECONDITION",
          "this load holds People enrichment profiles the workspace no longer allows; load the version again",
        );
      state.current.set(s.o.id, l.id);
      // A staged load made current is the person's load from now on.
      l.origin = "user";
      // The documents its scope holds that it misses are read into it: now,
      // or after the live job.
      joinScope(l);
      if (waiting(l.id).length) {
        if (jobsOf(s.o.id).some(live)) state.owed.add(s.o.id);
        else create(s.o.id, l, "extract", "person");
      }
      return ok({ load: toLoad(l) } satisfies LoadResponse);
    },
  },
  {
    // As the WFE's ReloadFoundryLoad: the selected subgraphs of the current
    // load reloaded in place by a job of kind reload (queueReload).
    method: "POST",
    path: `${BASE}/{id}:reload`,
    handle: (req) => {
      const body = (req.body || {}) as Partial<ReloadFoundryLoadRequest>;
      const clientToken =
        typeof body.clientToken === "string" ? body.clientToken : "";
      if (!clientToken || clientToken.length > MAX_RELOAD_TOKEN)
        return fail(
          "INVALID_ARGUMENT",
          `client_token is required, at most ${MAX_RELOAD_TOKEN} characters`,
        );
      const subgraphs = selectionOf(body.subgraphs);
      if (!subgraphs) return fail("INVALID_ARGUMENT", SELECTION);
      const seen = ontologyOf(req);
      if (!isScope(seen)) return seen;
      if (!splitSubgraphsOn())
        return fail(
          "FAILED_PRECONDITION",
          "reloading a subgraph is off on this deployment",
        );
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      return queueReload(
        s.o,
        req.params.id!,
        clientToken,
        subgraphs,
        typeof body.versionId === "string" ? body.versionId : undefined,
        req,
      );
    },
  },
  {
    // As the WFE's RetryFoundryLoad: a failed or partial load goes on in
    // the same load (continueLoad).
    method: "POST",
    path: `${BASE}/{id}:retry`,
    handle: (req) => {
      const { clientToken } = (req.body || {}) as Partial<RetryLoadRequest>;
      if (typeof clientToken !== "string" || !clientToken)
        return fail("INVALID_ARGUMENT", "client_token is required");
      const s = ontologyOf(req, true);
      return isScope(s)
        ? continueLoad(s.o, req.params.id!, clientToken, req)
        : s;
    },
  },
  {
    // As the WFE's CancelFoundryLoad: the live load job is cancelled, its
    // load deleting (never current), its People enrichment step cancelled,
    // and a delete removes what it wrote; its end runs what was owed.
    method: "POST",
    path: `${BASE}/{id}:cancel`,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      advanceLoads(s.o.id);
      const l = loadsOf(s.o.id).find((x) => x.id === req.params.id);
      if (!l) return fail("NOT_FOUND", "load not found");
      if (currentLoadId(s.o.id) === l.id)
        return fail(
          "FAILED_PRECONDITION",
          "the current load can't be cancelled; it keeps serving",
        );
      const job = jobsOf(s.o.id).find(
        (j) => live(j) && j.kind === "load" && j.loadId === l.id,
      );
      if (!job) {
        if (l.status !== "deleting")
          return fail(
            "FAILED_PRECONDITION",
            "only a load being written can be cancelled",
          );
        // A second cancel changes nothing.
        return loadJob(l)?.status === "cancelled"
          ? ok({ load: toLoad(l) } satisfies CancelLoadResponse)
          : fail("FAILED_PRECONDITION", "this load is being deleted already");
      }
      Object.assign(job, {
        status: "cancelled",
        error: "the load was cancelled",
        finishedAt: now(),
      });
      l.status = "deleting";
      l.finishedAt ??= now();
      if (enrichmentLive(l.enrichment))
        endEnrichment(undefined, l, l.enrichment!, Date.now(), {
          status: "cancelled",
        });
      const oldest = loadsOf(s.o.id)
        .filter((x) => x.status === "deleting")
        .at(-1)!;
      create(s.o.id, oldest, "delete", "system");
      return ok({ load: toLoad(l) } satisfies CancelLoadResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}/{loadId}:read`,
    handle: (req) =>
      tracked(
        req,
        req.params.ontologyId,
        (): MockReply =>
          readLoad(
            req,
            (req.body as Partial<ReadFoundryGraphRequest> | undefined)
              ?.readsJson,
          ),
        (body) => ({
          read: {
            loadId: req.params.loadId!,
            readsJson: String(
              (req.body as Partial<ReadFoundryGraphRequest>).readsJson,
            ),
            resultJson: (body as ReadFoundryGraphResponse).resultJson || "",
          },
        }),
      ),
  },
  {
    method: "DELETE",
    path: `${BASE}/{id}`,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      advanceLoads(s.o.id);
      const l = loadsOf(s.o.id).find((x) => x.id === req.params.id);
      if (!l) return fail("NOT_FOUND", "load not found");
      if (currentLoadId(s.o.id) === l.id)
        return fail(
          "FAILED_PRECONDITION",
          "the current load can't be deleted; make another load current first",
        );
      if (
        l.status === "writing" ||
        jobsOf(s.o.id).some((j) => live(j) && j.loadId === l.id)
      )
        return fail(
          "FAILED_PRECONDITION",
          "a job is writing this load; delete it once the job ends",
        );
      if (l.status !== "deleting") l.status = "deleting";
      if (!jobsOf(s.o.id).some(live)) create(s.o.id, l, "delete", "person");
      return ok({ load: toLoad(l) } satisfies LoadResponse);
    },
  },
];
