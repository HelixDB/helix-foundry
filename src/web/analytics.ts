import {
  clearProfile,
  getProfileId,
  getTracker,
  identify,
  isTrackerAvailable,
  setGlobalProperties,
  track,
  trackError,
} from "@databuddy/sdk";
import type {
  AgentRuntime,
  BoundaryCode,
  FoundryAgentTurnStatus,
  CannotAnswerKind,
  ConnectorKindName,
  ConnectorSyncStatus,
  DocumentMediaType,
  FoundryAiProviderKind,
  FoundryFileReadState,
  HoldReason,
  JobStatus,
  LoadStatus,
  OntologyGenerationStatus,
  PlanState,
  PlanStepMode,
  QuestionStatus,
} from "../shared/wfe";
import { PAUSED_QUERIES } from "../shared/wfe";
import type { AskedWork } from "./areas/workspace/usage";
import { cannotAnswerKind } from "../shared/foundry-ask";
import { LOCAL } from "../shared/deployment";
import type { WizardStepId } from "./areas/ontology/model";
import type { ScopeChoice } from "./areas/ontology/ask-model";
import { sampleAnswerTiming, sampleLoadTiming } from "./areas/ontology/sample";
import type { AgentOperation } from "./areas/agent/model";
import type { TemplateId } from "./areas/automations/model";
import type { Decidable, RuleId } from "./areas/reviews/advice";
import type { SectionId } from "./shell/types";
import type { PaidTier } from "./areas/workspace/plan";
import type {
  SlackConnectFailure,
  SlackInstallFailure,
  SlackLinkFailure,
} from "./areas/workspace/slack-api";
import type {
  RelayLinkFailure,
  RelayLinkRefusal,
} from "./areas/workspace/relay-api";
import type { MailNotSent } from "./areas/agent/gmail-drafts";
import type { GmailFailure } from "./areas/data/gmail-api";
import type { FeedbackKind } from "./feedback";
import type { SignInError } from "./sign-in";
import { inAppBrowser, type InApp, type InAppBrowser } from "./in-app-browser";
import type { ShellWorkspace, WorkspaceRole } from "./ui";
import type { SignInFailureCode } from "./areas/data/sign-ins";
import type { ScopesEvent } from "./areas/workspace/partner-apps-model";
import * as localUsage from "./local-usage";
import { storedFirstTouch, type FirstTouchProperties } from "./first-touch";

// Product analytics, in Databuddy. next.config.ts sets the client id only in
// a build for a stamp's own origin (the hosted site, whose pages load the
// tracker: ./telemetry.tsx), or a local install's image ("Foundry Local",
// whose pages post their events to its site: ./local-usage.ts), so the mock,
// e2e and `pnpm dev` have none: nothing here sends.
export const DATABUDDY_CLIENT_ID =
  process.env.NEXT_PUBLIC_DATABUDDY_CLIENT_ID || "";

// Set once ./telemetry.tsx finds this browser may not send (one of Helix's
// own, or a local install whose owner turned it off): nothing is sent or kept
// from then on. Until it knows, calls wait in the SDK's queue (a local
// build's in ./local-usage.ts).
let stopped = false;
const sending = () => !!DATABUDDY_CLIENT_ID && !stopped;

/** This browser sends nothing: stop sending (./telemetry.tsx). */
export function stopSending() {
  stopped = true;
  localUsage.stop();
}

/** Where a generation's draft comes from: the ontology agent, or the sample's ready-made one. */
export type GenerationSource = "ai" | "sample";

/** A revision of a version's edits: a preview (a dry run), or one that saves them as a version. */
export type RevisionMode = "preview" | "save";

/**
 * Where a sync was queued: a connection's page, the ontology's source
 * picker, an API source's page, the first sync a new
 * connection starts with, the sample's database, or GitHub's return once
 * Helix Foundry's GitHub App is installed.
 */
export type SyncFrom =
  | "connection"
  | "setup"
  | "api_source"
  | "created"
  | "sample"
  | "install";

/**
 * The section open when the person used the Assistant (shell/nav.ts), none
 * outside them; an action's operation, "other" for one this page doesn't
 * know.
 */
export type AgentSection = SectionId | "none";
export type AgentOperationName = AgentOperation | "other";

/** A dashboard call that may be refused (src/web/areas/dashboards/queries.ts). */
export type DashboardAction =
  | "create"
  | "edit"
  | "delete"
  | "pin"
  | "add_visual"
  | "publish"
  | "unpublish";

/** An agent (automation) call that may be refused (src/web/areas/automations/queries.ts). */
export type AutomationCall =
  | "create"
  | "edit"
  | "approve"
  | "pause"
  | "resume"
  | "run"
  | "delete"
  | "cancel";

/**
 * How long a step of the sample company's tour took, in whole seconds: the
 * step's own time (`seconds`), for its load the wait for a worker to pick the
 * load up (`queued_seconds`), and the sample's whole time to the step's end
 * from its database's connection (`total_seconds`), all from Helix's times:
 * none it didn't give.
 */
export type SampleTiming = {
  seconds?: number;
  queued_seconds?: number;
  total_seconds?: number;
};

/**
 * How the WFE refused a call (src/web/api.ts refusalOf): too many at once,
 * refused as asked (a 4xx: a cap, a plan, a precondition), or it failed.
 */
export type Refusal = "rate_limit" | "refused" | "error";

/** How many subgraph grants a save leaves, in buckets. */
export type SubgraphCount = "1" | "2-5" | "6+";
/**
 * The bucket of `n`, at least 1.
 *
 * @example
 * subgraphCount(3); // "2-5"
 */
export const subgraphCount = (n: number): SubgraphCount =>
  n <= 1 ? "1" : n <= 5 ? "2-5" : "6+";

/** A count in buckets: events carry no exact sizes. */
export type SizeBucket = "0" | "1" | "2-9" | "10-49" | "50-199" | "200+";
/**
 * The bucket of `n`.
 *
 * @example
 * sizeBucket(12); // "10-49"
 */
export const sizeBucket = (n: number): SizeBucket =>
  (
    [
      [0, "0"],
      [1, "1"],
      [9, "2-9"],
      [49, "10-49"],
      [199, "50-199"],
    ] as const
  ).find(([max]) => n <= max)?.[1] ?? "200+";

/**
 * Foundry's custom events, in one place so their names stay stable in
 * Databuddy, and named as helix-db.com's are (helix-website-landing's
 * src/lib/analytics.ts) where they mean the same. Goals and funnels match
 * event names only, so every step of the funnel is an event of its own.
 * Properties are a fixed vocabulary: never a person's or resource's name or
 * id, an email, a question, a goal or a file name. Every event also carries
 * the workspace open and the signed-in user's email (`globals`). The sign-up
 * funnel's events also carry the first touch (./first-touch.ts): campaign
 * tags, a referring host and a masked path.
 */
export type AnalyticsEvents = {
  // Sign-in (src/web/sign-in.tsx, main.tsx), each with the app whose
  // built-in browser it ran in (./in-app-browser.ts), else "none".
  sign_in_started: {
    method:
      | "github"
      | "google"
      | "microsoft"
      | "password"
      | "password_sign_up"
      | "password_invitation";
    in_app: InApp | "none";
  } & FirstTouchProperties;
  sign_in_failed: { reason: SignInError };
  // The sign-in page in an app's built-in browser (./in-app-browser.ts):
  // shown (`failed` when a sign-in came back failed), and left for Google's
  // sign-in in the phone's browser by Chrome's intent, Safari's scheme or a
  // copied link.
  in_app_browser_shown: { app: InApp; os: InAppBrowser["os"]; failed: boolean };
  in_app_browser_left: {
    app: InApp;
    os: InAppBrowser["os"];
    via: "chrome" | "safari" | "copy_link";
  };
  // The sign-in page on a phone (./remind.tsx): a reminder to try Foundry on
  // a computer set up (again: the address already had them), or why it
  // wasn't, with the app whose built-in browser asked. Never the address.
  reminder_requested: { again: boolean; in_app: InApp | "none" };
  reminder_refused: {
    reason: "invalid" | "rate_limit" | "error";
    in_app: InApp | "none";
  };
  // WorkOS emailed a code before it signs the address in (/login/verify):
  // shown, a code refused or not checked, and a right one.
  email_verification_shown: undefined;
  email_verification_failed: { reason: "code" | "unavailable" };
  email_verified: undefined;
  // Email and password (src/web/password.tsx): a form the WFE refused, and a
  // reset link asked for and used.
  password_refused: {
    form: "sign-in" | "sign-up" | "forgot" | "reset" | "complete-invitation";
    reason: "credentials" | "exists" | "denied" | "unavailable" | "refused";
  };
  // An emailed invitation's page (src/web/invited.tsx): how its person may
  // sign in (src/shared/invitation.ts), or that this browser no longer
  // holds it.
  invitation_shown: { sign_in: "sign_in" | "password_setup" | "gone" };
  password_reset_requested: undefined;
  password_reset: undefined;
  login_completed: {
    destination: "workspace" | "onboarding";
    in_app: InApp | "none";
  } & FirstTouchProperties;
  workspace_created: FirstTouchProperties;
  // A workspace with no ontology shows only the new-ontology wizard, which
  // first asks how to start: Set up here (the wizard) or with their agent,
  // the sample a link below (sample_clicked).
  onboarding_shown: undefined;
  onboarding_own_data_clicked: undefined;
  // A link to a setup Helix prepared for a company opened the wizard filled
  // in, or found nothing. Never whose it was.
  prepared_setup_opened: { outcome: "found" | "missing" | "failed" };
  // The new-ontology wizard's step on screen (a workspace's first ontology
  // of its own, or another), and why creating it failed.
  ontology_step_shown: { step: WizardStepId; first: boolean };
  ontology_create_failed: { reason: "no_subscription" | Refusal };
  // Its review found the workspace's databases paused, so it offered no new
  // one.
  ontology_database_paused: undefined;
  // Its company step: a site researched, with whether a page could be read
  // and how many questions came back, or why not; then a goal drafted from
  // it, or why not. Never the domain, the answers or the goal.
  company_research_started: undefined;
  company_research_done: { fetched: boolean; questions: number };
  company_research_failed: { reason: Refusal };
  goal_drafted: undefined;
  goal_draft_failed: { reason: Refusal };

  // The sample company: Use the sample, then its tour reaching each step,
  // with how long each took: its data (by the page's clock), its draft made
  // into a version, and its load (by Helix's). Its load and its first
  // question are jobs: each ends once per ontology, reported by whichever
  // read in this browser sees it first (jobSeen), the tour open or not.
  sample_clicked: undefined;
  sample_data_ready: SampleTiming;
  sample_ontology_ready: SampleTiming;
  sample_loaded: SampleTiming;
  sample_ask_opened: undefined;
  // A question typed or picked while the load ran, held until it is ready.
  sample_question_held: undefined;
  // The tour's first question answered (or found it couldn't be), then
  // Connect your own data.
  sample_answered: SampleTiming;
  sample_own_data_clicked: undefined;

  // The workspace's own data.
  connector_test_failed: { kind: ConnectorKindName };
  connector_created: { kind: ConnectorKindName };
  connector_sync_started: { from: SyncFrom };
  connector_synced: { kind: ConnectorKindName | "other" };
  connector_sync_failed: { kind: ConnectorKindName | "other" };
  // Someone stopped a connection's live syncs (Cancel sync).
  connector_sync_cancelled: { kind: ConnectorKindName | "other" };
  document_uploaded: { format: DocumentMediaType };
  document_upload_failed: { reason: "refused" | "error" };
  document_read_failed: {
    format?: DocumentMediaType;
    reason: "too_large" | "unsupported" | "error";
  };
  document_moved: undefined;
  // A scanned PDF read with AI: asked for, or refused (the month's budget,
  // no model that reads pictures).
  document_deep_read_started: undefined;
  document_deep_read_refused: { reason: Refusal };
  document_set_created: undefined;
  // Connecting a source by signing in at the provider: its button, as the
  // page leaves for the provider (to a new connection or signing one in
  // again), or why it couldn't; then how the callback found the sign-in
  // ended, a failure with its code.
  connector_sign_in_started: { kind: ConnectorKindName };
  connector_sign_in_refused: { kind: ConnectorKindName; reason: Refusal };
  connector_sign_in_finished: {
    kind: ConnectorKindName;
    outcome: "connected" | "declined" | "failed" | "expired";
    reason?: SignInFailureCode;
  };

  // Jobs: reported when they start and, by whichever read of them sees it
  // first, when they end (jobStarted, jobSeen); `*_refused` when the WFE
  // won't start one.
  generation_started: { source: GenerationSource };
  generation_succeeded: { source: GenerationSource };
  generation_failed: { source: GenerationSource };
  generation_refused: { reason: Refusal };
  // The agent asked questions only a person answers: the generation waits
  // (seen like an end), then is answered (`with` its answers, some or all
  // of the agent's defaults) or cancelled.
  generation_needs_input: { source: GenerationSource };
  generation_answered: { with: "answers" | "some_defaults" | "defaults" };
  generation_answer_refused: { reason: Refusal };
  generation_cancelled: undefined;
  // staged: written beside the current load, made current by a person.
  load_started: { staged: boolean };
  load_ready: { status: "ready" | "partial" };
  load_failed: {
    reason: "budget" | "sources_changed" | "billing_paused" | "error";
  };
  load_refused: { reason: Refusal };
  // A failed or partial load continued in place; the WFE refusing it.
  load_continued: { status: "failed" | "partial" };
  load_continue_refused: { reason: Refusal };
  // Some subgraphs of the current load reloaded in place (Reload subgraphs,
  // areas/ontology/loads.tsx): how many, and whether at the load's version
  // (`same`) or moving it to the current one (`remap`); how the job ended,
  // as a read of the loads sees it; the WFE refusing it. Never a name.
  subgraph_reload_started: { subgraphs: number; mode: "same" | "remap" };
  subgraph_reload_ended: {
    status: "succeeded" | "failed" | "budget_exhausted" | "cancelled";
  };
  subgraph_reload_refused: { reason: Refusal };
  // A question, `via` the site (asked here) or Founder (its ask in a turn
  // this browser started). Ended (question_ended) is the funnel's step: an
  // answer, or the engine saying it can't answer from the load; answered
  // and unanswered (a cannot_answer with its gap's kind, or failed) split it.
  // A question of a version with subgraphs sent a `scope` says which kind
  // (never the subgraphs it names); one sent none, which reads where its
  // thread did, has no `scope`.
  question_asked: { via: QuestionVia; scope?: ScopeMode };
  question_ended: { status: "answered" | "cannot_answer"; via: QuestionVia };
  question_answered: { via: QuestionVia };
  question_unanswered: {
    status: "cannot_answer" | "failed";
    kind?: CannotAnswerKind;
    via: QuestionVia;
  };
  question_refused: { reason: Refusal };
  question_cancelled: undefined;
  // A person graded an answer 1 (poor) to 5 (excellent), with a note or
  // not (never its text); a new grade of the same answer replaces it.
  answer_rated: { rating: number; note: boolean };
  // A suggested question asked with one click once a load is ready (the
  // setup's Explore or ask step, the current load's page, a first draft's
  // generation page once its load is ready, or Founder's new chat while the
  // ontology has no question), and where the suggestions came from: the
  // version's competency questions, or its schema.
  start_question_asked: {
    where: "setup" | "load" | "generation" | "founder";
    source: "competency" | "schema";
  };
  // Add <property or link> to the ontology, under a question it couldn't
  // answer for want of one: Generate opened with a goal saying what's missing.
  gap_draft_opened: { kind: "undeclared_property" | "undeclared_relation" };
  revision_started: { mode: RevisionMode };
  revision_succeeded: { mode: RevisionMode };
  revision_failed: { mode: RevisionMode };
  revision_refused: { reason: Refusal };
  // A version split into subgraphs (areas/ontology/split-editor.tsx): the
  // editor opened, on a version without subgraphs or to cut one again; its
  // Check (`preview`) and Create (`save`), a job of its own with how many
  // subgraphs the cut has (a cut the engine refuses is a Check that
  // failed); the WFE refusing to start one (`off`: splitting is off in the
  // deployment); and a fix the page made to the cut, for the rule it broke
  // (`all`: Fix all, with how many fixes it made).
  split_opened: { from: "whole" | "split" };
  split_started: { mode: RevisionMode; subgraphs: SizeBucket };
  split_succeeded: { mode: RevisionMode; subgraphs: SizeBucket };
  split_failed: { mode: RevisionMode; subgraphs: SizeBucket };
  split_refused: { reason: Refusal | "off" };
  split_fix_applied: { boundary: BoundaryCode | "all"; fixes: SizeBucket };
  // Subgraph plans: the agent asked to propose one, from the new-ontology
  // wizard or Generate (`split`: the split editor's proposal); a person's
  // plan of one subgraph made on Generate (Add or Redraft); the WFE
  // refusing either (`plan_live`, `base_unsplit`, `base_split`, `off`:
  // its plan reasons); and the advice on planning shown for a goal, by
  // what it suggests.
  plan_proposed: { source: "wizard" | "generate" | "split" };
  plan_created: { mode: "add" | "redraft"; dependents: boolean };
  plan_refused: {
    reason: Refusal | "plan_live" | "base_unsplit" | "base_split" | "off";
  };
  plan_advice_shown: { suggest: "plan" | "one_draft" };
  // How a proposal this browser asked for ended (`plan`: a subgraph plan
  // for an ontology with no version; `split`: a split of a version).
  plan_proposal_ended: {
    kind: "plan" | "split";
    status: "succeeded" | "failed";
  };
  // A subgraph plan's run (areas/ontology/plan.tsx): confirmed, with how
  // many subgraphs and whether it stops for review after its first; a hold
  // a read in this browser saw first, of a run it confirmed or continued,
  // by its reason; continued past a hold, by the hold's reason (a capped
  // or failed step, a ceiling raised, a driver taking over); paused; done
  // (seen as for a hold); cancelled (`subgraph_plan_cancelled`: billing's
  // plan_cancelled is a Foundry plan's). A step this browser's confirm or
  // continue queued reports how it ended, by its mode.
  plan_confirmed: { subgraphs: SizeBucket; review_after_first: boolean };
  plan_held: { reason: HoldReason };
  plan_continued: { reason: HoldReason };
  plan_paused: undefined;
  plan_done: undefined;
  subgraph_plan_cancelled: { state: "proposed" | "running" | "holding" };
  plan_step_ended: {
    mode: PlanStepMode;
    status: "succeeded" | "failed" | "needs_input";
  };
  // A subgraph of a version verified (its Subgraphs tab's Mark verified).
  subgraph_verified: undefined;
  // A principal's subgraph grants saved from Settings › Access (the grants
  // editor's By subgraph), when the save changed them and leaves some: how
  // many it holds, and whether "Also grant the subgraphs it uses" was
  // ticked on any. Never a name or an id.
  subgraph_access_saved: { count: SubgraphCount; uses_ticked: boolean };
  // A split ontology read by one subgraph (`?subgraph=`), from the
  // Ontologies panel, the filter above a version, a card of its graph or a
  // row of the Subgraphs tab.
  subgraph_opened: { from: "panel" | "filter" | "graph" | "tab" };
  // The Analyst's scope control (areas/ontology/ask.tsx): the asker chose
  // another scope for the next question, by its kind, never its subgraphs;
  // and Search the rest asked a question again of every subgraph, from a
  // question not found in what it read (`primary`) or an answer that left
  // subgraphs unopened (`secondary`), once the WFE took it.
  analyst_scope_chosen: { scope: ScopeMode };
  question_searched_rest: { placement: "primary" | "secondary" };

  // The Assistant (src/web/areas/agent): the dock opened, a message's turn
  // started and ended (its runtime, the section it was sent from, how it
  // ended and its tool calls), or why it was refused; an action the agent
  // prepared, then run (how it ended), dismissed or refused, with whether
  // the person named its target. Never the text, a name or a payload.
  agent_dock_opened: {
    from:
      | "shortcut"
      | "button"
      | "palette"
      | "new_dashboard"
      | "review"
      | "document";
  };
  agent_turn_started: { section: AgentSection };
  agent_turn_ended: {
    runtime: AgentRuntime;
    section: AgentSection;
    status: Exclude<FoundryAgentTurnStatus, "queued" | "running">;
    steps: number;
  };
  agent_turn_refused: { reason: Refusal };
  // A message sent while its thread was busy, which waits held in the
  // composer's queue; then the person editing or removing one, and how
  // that went (`started`: it no longer waited).
  agent_message_queued: { section: AgentSection };
  agent_queued_message_edited: { outcome: "saved" | "started" | "error" };
  agent_queued_message_removed: { outcome: "removed" | "started" | "error" };
  agent_action_prepared: {
    operation: AgentOperationName;
    target_named_by_user: boolean;
  };
  agent_action_executed: {
    operation: AgentOperationName;
    outcome: "succeeded" | "failed" | "unknown";
    target_named_by_user: boolean;
  };
  agent_action_dismissed: {
    operation: AgentOperationName;
    target_named_by_user: boolean;
  };
  agent_action_refused: { reason: Refusal };
  // An action that ran at once, without a card's click (a new dashboard the
  // person's message asked for), and how it ended; then the person's Undo.
  agent_action_auto_ran: {
    operation: AgentOperationName;
    outcome: "succeeded" | "failed" | "unknown";
  };
  agent_action_undone: { operation: AgentOperationName };
  // A suggestion card of Founder's new chat put in its composer: its kind
  // and where it came from, never its prompt.
  agent_suggestion_picked: {
    kind: "question" | "dashboard" | "ontology" | "workflow";
    source: "model" | "questions" | "setup" | "fixed";
  };
  // Where a local install's Assistant runs (Settings › AI models): the
  // runtime chosen, a pairing code made, a helper seen paired after one, a
  // helper revoked.
  agent_runtime_set: { runtime: AgentRuntime };
  agent_helper_pairing_made: undefined;
  agent_helper_paired: undefined;
  agent_helper_revoked: undefined;

  // Dashboards (src/web/areas/dashboards): made (from the Dashboards page or
  // an Analyst answer), edited (its tiles, or only its name or
  // description), deleted, pinned and unpinned, given an Analyst answer's
  // visual (reading the current load or the question's), published (the
  // first time, or again for a new snapshot), unpublished, its public link
  // copied, its in-app link copied (from its page or its card in the
  // library), public links turned on or off for the workspace, or why a
  // call was refused. Never a name, a title or a query.
  dashboard_created: { from: "analyst" };
  dashboard_edited: { tiles: boolean };
  dashboard_deleted: undefined;
  dashboard_pinned: undefined;
  dashboard_unpinned: undefined;
  dashboard_visual_added: { load: "current" | "pinned" };
  dashboard_published: { first: boolean };
  dashboard_unpublished: undefined;
  dashboard_link_copied: undefined;
  dashboard_workspace_link_copied: { from: "page" | "card" };
  dashboard_public_links_set: { on: boolean };
  dashboard_refused: { action: DashboardAction; reason: Refusal };

  // Agents (src/web/areas/automations, once Automations, then Workflows;
  // the events keep their automation_ names): made (from which template, or
  // the Assistant's card, which agent_action_executed reports), edited (its
  // steps, or only its name or description), approved by its owner,
  // paused, resumed, run by hand, deleted, a run cancelled, or why a call
  // was refused. Never a name, an instruction or a target.
  automation_created: { template: TemplateId };
  automation_edited: { steps: boolean };
  automation_approved: undefined;
  automation_paused: undefined;
  automation_resumed: undefined;
  automation_run_started: undefined;
  automation_deleted: undefined;
  automation_run_cancelled: undefined;
  automation_refused: { action: AutomationCall; reason: Refusal };
  // How much an ontology helped it: its use case opened from the
  // agent's page, or a run's use case run from the run's.
  automation_ontology_opened: { from: "automation" | "run" };

  // An ontology's versions, loads and reviews.
  version_made_current: undefined;
  // What making a version current did with the current load, when the WFE
  // says (only for an ontology split into subgraphs): moved to the version
  // in place, or kept, to be loaded or tried again.
  load_move: { outcome: "moved" | "needs_load" | "busy" };
  load_made_current: undefined;
  load_cancelled: undefined;
  // A staged load made current, or deleted (cancelled while written).
  load_promoted: undefined;
  load_discarded: undefined;
  review_settled: { kind: "resolve" | "prop" | "release" | "reject" };
  review_decision_removed: undefined;
  // The review walkthrough (areas/reviews/walkthrough.tsx): a card decided
  // (Founder's suggestion accepted, or another choice), with the rule that
  // suggested one; a batch of one rule's measured or repeated suggestions;
  // a choice or batch taken back; and the walk's end, by how many it decided.
  review_decided: {
    how: "accepted" | "chosen";
    kind: Decidable["kind"];
    rule: RuleId | "none";
  };
  review_batch_accepted: { size_bucket: SizeBucket; rule: RuleId };
  review_undone: { kind: "choice" | "batch" };
  review_walk_finished: { size_bucket: SizeBucket };
  // The sidebar's nudge to an owner or admin (areas/reviews/nudge.tsx): shown
  // for a load with cards to decide, and Start pressed, by how many.
  review_nudge_shown: { size_bucket: SizeBucket };
  review_nudge_started: { size_bucket: SizeBucket };
  graph_exported: undefined;
  // Use cases (the Usage pages; the events keep their workflow_ names): an
  // agent's task, and the prompt that has an agent run it.
  workflow_created: undefined;
  workflow_deleted: undefined;
  workflow_prompt_copied: undefined;

  // Settings and the account.
  ai_provider_saved: { kind: FoundryAiProviderKind | "default" };
  // From where the workspace stands: a paid plan it switches from, or Free,
  // a trial scheduled or running, or an ended plan.
  upgrade_clicked: {
    tier: PaidTier;
    from: PaidTier | "free" | "scheduled" | "trial" | "ended";
  };
  plan_cancelled: undefined;
  plan_resumed: undefined;
  billing_portal_opened: undefined;
  // Settings › Members: an invitation sent (the role it gives), resent or
  // revoked, a role changed (the role given), someone removed, and the
  // signed-in user leaving.
  workspace_member_invited: { role: "member" | "admin" | "owner" };
  workspace_invitation_resent: undefined;
  workspace_invitation_revoked: undefined;
  workspace_member_role_changed: { role: "member" | "admin" | "owner" };
  workspace_member_removed: undefined;
  workspace_left: undefined;
  people_enrichment_enabled: undefined;
  people_enrichment_disabled: undefined;
  // Slack (areas/workspace/slack-api.ts): adding Helix's Slack app (leaving
  // for Slack, then back with it added or why not), a person linking their
  // Slack account or why they couldn't, and disconnecting it.
  slack_install_started: undefined;
  slack_installed: undefined;
  slack_install_failed: { reason: SlackInstallFailure };
  slack_linked: undefined;
  slack_link_refused: { reason: SlackLinkFailure };
  slack_disconnected: undefined;
  // A person's own Slack sign-in for Founder's search (Founder in Slack,
  // /slack/connected): leaving for Slack, back signed in (to every kind of
  // conversation, or some) or why not, and signing out.
  slack_search_connect_started: undefined;
  slack_search_connected: { conversations: "all" | "some" };
  slack_search_connect_failed: { reason: SlackConnectFailure };
  slack_search_disconnected: undefined;
  // A person's own Gmail for Founder (Connectors › Gmail,
  // /gmail/connected): leaving for Google, back signed in or why not, and
  // signing out. Never an address, a count or what was searched for.
  gmail_connect_started: undefined;
  gmail_connected: undefined;
  gmail_connect_failed: { reason: GmailFailure };
  gmail_disconnected: undefined;
  // An email Founder drafted (areas/agent/gmail-draft.tsx): its card shown,
  // once a page load, a Send Google took, one that sent nothing and why, and
  // one its person finished with. Never who it is to, or a word of it.
  gmail_draft_shown: undefined;
  gmail_draft_sent: { kind: "reply" | "new" };
  gmail_draft_not_sent: { reason: MailNotSent };
  gmail_draft_closed: undefined;
  // Connectors › Slack's mode: each linked person as themselves, or the
  // shared bot (turned on or off by an owner or admin).
  slack_mode_changed: { mode: "per_person" | "bot" };
  // What the shared bot reads: the whole workspace, or the sources chosen.
  slack_bot_scope_changed: { scope: "workspace" | "sources" };
  // A Slack connection (areas/data): through Helix's Slack app or a bot
  // token, chosen on its form; its history backfill shown on its page; and
  // a switch from its token to the app made at once.
  slack_connector_mode_chosen: { mode: "app" | "token" };
  slack_backfill_shown: undefined;
  slack_switch_now: undefined;
  // Helix's Slack relay (areas/workspace/relay-api.ts). On a local
  // install: linking it to Helix started, finished or why not, unlinked,
  // approving changes from Slack turned on or off, and a Slack user who
  // asked allowed to read and ask, or removed. On the hosted site: a local
  // install's link authorized (before leaving for it) or why not, and a
  // linked install revoked.
  relay_link_started: undefined;
  relay_linked: undefined;
  relay_link_failed: { reason: RelayLinkFailure };
  relay_unlinked: undefined;
  slack_approvals_changed: { approvals: "on" | "off" };
  slack_access_changed: { access: "read" | "none" };
  relay_link_authorized: undefined;
  relay_link_refused: { reason: RelayLinkRefusal };
  relay_link_revoked: undefined;
  // Connected apps (areas/workspace/partner-authorize.tsx,
  // partner-apps-tab.tsx): an app's consent page shown, approved with what
  // it allowed and whether it reads everything in the workspace or sources
  // chosen one by one (before leaving for the app) or why Helix refused it,
  // cancelled (before leaving), and an install's sources saved (the same
  // `sources`) or the install revoked. Never the app's name or id.
  partner_app_consent_shown: undefined;
  partner_app_approved: {
    scopes: ScopesEvent;
    sources: "everything" | "chosen";
  };
  partner_app_denied: undefined;
  partner_app_approve_refused: { reason: Refusal };
  partner_app_sources_saved: { sources: "everything" | "chosen" };
  partner_app_revoked: undefined;
  signed_out: undefined;

  // The GitHub star prompt (src/web/shell/star-prompt.tsx): shown, with how
  // its button stars; then starred in place, GitHub opened, or dismissed.
  star_prompt_shown: { via: "in_place" | "on_github" };
  star_prompt_clicked: { outcome: "starred" | "opened_github" };
  star_prompt_dismissed: undefined;

  // Feedback (src/web/feedback.ts): sent from the Feedback button, by its
  // kind, and a connector requested from the Data area. Never its words.
  feedback_sent: { kind: FeedbackKind };
  connector_requested: undefined;

  // Where the app stood in the way: a Pro-only feature (its gate's label,
  // which names the feature, never data), AI work refused because the
  // workspace has used what its plan includes (the kind of work asked for,
  // never how much), the banner that says so, or a page that crashed.
  pro_gate_shown: { feature: string };
  ai_allowance_refused: { work: AskedWork };
  ai_allowance_banner_shown: undefined;

  // Settings › Security's audit log (areas/workspace/audit.tsx): an export downloaded,
  // by its format. Never its filters.
  audit_log_exported: { format: "csv" | "jsonl" };
  page_crashed: { cause: "stale_build" | "error" };

  // A local install's page views (pageViewed), its path masked: the hosted
  // tracker records its own.
  page_viewed: undefined;
};

export type AnalyticsEventName = keyof AnalyticsEvents;

type EventArgs<Name extends AnalyticsEventName> =
  AnalyticsEvents[Name] extends undefined
    ? []
    : [properties: AnalyticsEvents[Name]];

/**
 * Sends a custom event. Databuddy queues calls made before its tracker loads,
 * so this is safe from any handler; without a client id it does nothing.
 */
export function trackEvent<Name extends AnalyticsEventName>(
  name: Name,
  ...[properties]: EventArgs<Name>
): void {
  // Without a client id the tracker never loads, and queued calls would only
  // expire into console warnings.
  if (!sending()) return;
  // A local page loads no tracker: its site forwards the event, with the
  // global properties the tracker would add.
  if (LOCAL)
    return localUsage.report(
      name,
      { ...globals, ...properties },
      location.pathname,
    );
  track(name, properties);
}

/**
 * The SPA's page changed (main.tsx): a local install's page view, which no
 * tracker records there. The hosted tracker records its own.
 */
export function pageViewed() {
  if (LOCAL) trackEvent("page_viewed");
}

// How long a page about to leave waits for the tracker to load.
const LEAVE_WAIT_MS = 1000;
// Databuddy's custom events API (www.databuddy.cc/docs/api/events).
const TRACK_URL = "https://basket.databuddy.cc/track";

/**
 * Sends an event before the page may leave (for WorkOS, Stripe, a
 * provider's sign-in). The tracker holds custom events for up to 5 s and
 * loses what it still holds when the page unloads (its build of Oct 2026),
 * and a call made before it loads waits in the SDK's queue, which the
 * navigation drops. So this waits for the tracker, at most a second, then
 * sends the event at once with a beacon to the events API, under the
 * running tracker's visitor and session so it joins the same funnel. The
 * tracker has none while the visitor opts out (Do Not Track, Global Privacy
 * Control, databuddyOptOut()), and the SDK would read a stored one before
 * the tracker loads: without the tracker's, or a beacon, the event goes
 * through the tracker, which honours the opt-out. The event's path is the page's,
 * unmasked: only for pages whose path names nothing (else
 * trackBeforeLeavingAt).
 */
export function trackBeforeLeaving<Name extends AnalyticsEventName>(
  name: Name,
  ...properties: EventArgs<Name>
): Promise<void> {
  return trackBeforeLeavingAt(
    typeof location === "undefined" ? "/" : location.pathname,
    name,
    ...properties,
  );
}

/**
 * trackBeforeLeaving, under a fixed `path` in place of the page's: for a
 * button on pages whose paths name ids (a connector's, an ontology's), which
 * a beacon's path wouldn't mask.
 */
export async function trackBeforeLeavingAt<Name extends AnalyticsEventName>(
  path: string,
  name: Name,
  ...properties: EventArgs<Name>
): Promise<void> {
  if (!sending()) return;
  // A local page's event goes to its own site at once, which outlives the
  // page leaving (keepalive).
  if (LOCAL) {
    localUsage.report(name, { ...globals, ...properties[0] }, path);
    return localUsage.flush();
  }
  for (
    const end = Date.now() + LEAVE_WAIT_MS;
    !isTrackerAvailable() && Date.now() < end;

  )
    await new Promise((resolve) => setTimeout(resolve, 50));
  const ids = getTracker()?.getTrackingIds?.();
  const anonymousId = ids?.anonId,
    event = {
      eventId: crypto.randomUUID(),
      name,
      // The tracker merges its global properties (the workspace and the
      // user) into its own events' properties; a beacon has to.
      properties: { ...globals, ...properties[0] },
      anonymousId,
      sessionId: ids?.sessionId,
      // As the tracker's own events: the signed-in user (identifyUser).
      profileId: getProfileId() ?? undefined,
      // As the tracker sends its own: the visitor id is hashed on arrival.
      anonymizeVisitorIds: true,
      path: location.origin + path,
      source: "browser",
      websiteId: DATABUDDY_CLIENT_ID,
    };
  const sent =
    !!anonymousId &&
    typeof navigator.sendBeacon === "function" &&
    navigator.sendBeacon(
      `${TRACK_URL}?website_id=${encodeURIComponent(DATABUDDY_CLIENT_ID)}`,
      // text/plain, as the tracker's beacons: a beacon of JSON would need a
      // preflight it can't make.
      new Blob([JSON.stringify(event)], { type: "text/plain;charset=UTF-8" }),
    );
  if (!sent) trackEvent(name, ...properties);
}

// ---------------------------------------------------------------- sign-in

// sessionStorage outlives the sign-in's trip through WorkOS in the same tab.
const SIGNING_IN = "foundry.analytics.signing-in";

/**
 * The first touch's properties (./first-touch.ts), for the sign-up funnel's
 * events: none in a local build, which keeps none.
 */
export const firstTouch = (): FirstTouchProperties =>
  LOCAL ? {} : storedFirstTouch();

/** The app whose built-in browser this tab is in, for the sign-in's events. */
const inApp = (): InApp | "none" =>
  inAppBrowser(navigator.userAgent)?.app ?? "none";

/**
 * The sign-in page's provider button, before the page leaves for WorkOS:
 * remembered until the user is signed in. Resolves once it may leave.
 */
export async function signInStarted(
  method: AnalyticsEvents["sign_in_started"]["method"],
): Promise<void> {
  if (!sending()) return;
  try {
    sessionStorage.setItem(SIGNING_IN, "1");
  } catch {
    // Storage blocked: login_completed goes unreported.
  }
  await trackBeforeLeaving("sign_in_started", {
    method,
    in_app: inApp(),
    ...firstTouch(),
  });
}

/** The app signed in, with its workspaces read: reports a sign-in this tab started, once. */
export function signedIn(
  destination: AnalyticsEvents["login_completed"]["destination"],
) {
  try {
    if (!sessionStorage.getItem(SIGNING_IN)) return;
    sessionStorage.removeItem(SIGNING_IN);
  } catch {
    return;
  }
  trackEvent("login_completed", {
    destination,
    in_app: inApp(),
    ...firstTouch(),
  });
}

// Helix's own people: a browser signed in with a company email, or marked
// by opening any page with ?internal=1 (?internal=0 undoes it), sends
// nothing, so funnels, replays and reports count customers only.
const INTERNAL = "foundry.analytics.internal";
const INTERNAL_DOMAINS = ["helix-db.com"];

/**
 * Whether this browser may load the tracker (./telemetry.tsx): not one of
 * Helix's own. Keeps a ?internal= mark first; undoing one also undoes the
 * tracker's own opt-out, which marking it set (markInternal).
 *
 * @example
 * trackingAllowed("?internal=1"); // false, and on every later page
 * trackingAllowed("?internal=0"); // true
 */
export function trackingAllowed(search: string): boolean {
  const mark = new URLSearchParams(search).get("internal");
  try {
    if (mark === "1") localStorage.setItem(INTERNAL, "1");
    if (mark === "0")
      for (const key of [INTERNAL, "databuddy_opt_out", "databuddy_disabled"])
        localStorage.removeItem(key);
    return localStorage.getItem(INTERNAL) !== "1";
  } catch {
    return true;
  }
}

/** Marks this browser as Helix's own, and stops the tracker and replay running now. */
function markInternal() {
  try {
    localStorage.setItem(INTERNAL, "1");
  } catch {
    // Storage blocked: the next page loads the tracker, and is marked again.
  }
  window.databuddyOptOut?.();
}

/**
 * The signed-in user, by the backend's user id, with their email and name on
 * the profile (Databuddy's own fields, so replays and profiles can be found
 * by email): every event and replay from here on, in any session of this
 * browser, is theirs. Safe on every page load; with details, the tracker
 * sends it on each. One of Helix's own is never identified: their browser
 * is marked and stops sending.
 */
export function identifyUser(
  id: string,
  { email, name }: { email?: string; name?: string } = {},
) {
  // A local install's owner stays anonymous.
  if (!sending() || !id || LOCAL) return;
  const domain = email?.split("@").pop()?.toLowerCase();
  if (domain && INTERNAL_DOMAINS.includes(domain)) return markInternal();
  identify(id, { ...(email && { email }), ...(name && { name }) });
  // Databuddy's queries don't read a profile's email: events carry it, so
  // the team's dashboard can say who did what.
  if (email) setGlobals({ user_email: email });
}

/**
 * What every event and page view carries besides its own properties (the
 * tracker's global properties): the workspace open and the signed-in user's
 * email.
 */
let globals: {
  workspace_id?: string;
  workspace_slug?: string;
  workspace_name?: string;
  workspace_role?: WorkspaceRole;
  // "<slug> <email>" while the open workspace's owner is the one signed in:
  // Databuddy's queries can't pair two properties, so the team's dashboard
  // reads each workspace's owner from this one.
  workspace_owner?: string;
  user_email?: string;
} = {};
const setGlobals = (more: Omit<typeof globals, "workspace_owner">) => {
  const next = { ...globals, ...more };
  next.workspace_owner =
    next.workspace_role === "owner" && next.workspace_slug && next.user_email
      ? `${next.workspace_slug} ${next.user_email}`
      : undefined;
  globals = next;
  // A local page loads no tracker: trackEvent adds them itself.
  if (!LOCAL)
    setGlobalProperties({ ...more, workspace_owner: next.workspace_owner });
};

/**
 * The workspace open (and again on a switch): every event and page view
 * from here on carries its id, slug, name and the user's role in it (the
 * tracker's global properties), so each is the workspace's, and
 * per-account retention counts workspaces (`workspace_id`).
 */
export function workspaceOpened({ id, slug, name, role }: ShellWorkspace) {
  if (!sending()) return;
  // A local install's workspace is its owner's: its id only.
  setGlobals(
    LOCAL
      ? { workspace_id: id }
      : {
          workspace_id: id,
          workspace_slug: slug,
          workspace_name: name,
          workspace_role: role,
        },
  );
}

/** Sign-out, before the page leaves: reports it as the user, then forgets them and their workspace. */
export async function signedOut(): Promise<void> {
  if (!sending()) return;
  await trackBeforeLeaving("signed_out");
  clearProfile();
  globals = {};
  setGlobalProperties({
    workspace_id: undefined,
    workspace_slug: undefined,
    workspace_name: undefined,
    workspace_role: undefined,
    workspace_owner: undefined,
    user_email: undefined,
  });
}

/**
 * A page that crashed (src/web/shell/ErrorBoundary.tsx): the tracker reports
 * uncaught errors itself, but not those a boundary catches.
 */
export function pageCrashed(error: Error, staleBuild: boolean) {
  if (!sending()) return;
  trackEvent("page_crashed", { cause: staleBuild ? "stale_build" : "error" });
  // A local install sends no errors: a message may quote its data.
  if (!LOCAL)
    trackError(error.message, { error_type: error.name, stack: error.stack });
}

// ---------------------------------------------------------------- jobs

/** A job this browser started, by kind, with what its events say of it. */
export type Started =
  | { job: "generation"; source: GenerationSource }
  | { job: "revision"; mode: RevisionMode }
  // A revision that splits a version into subgraphs: how many.
  | { job: "split"; mode: RevisionMode; subgraphs: SizeBucket }
  // A subgraph plan's or a split's proposal (plan_proposed reports its
  // start); a plan's run, confirmed or continued here (their own events
  // report those), until a read sees it hold or end; and a step its
  // confirm or continue queued.
  | { job: "proposal"; kind: "plan" | "split" }
  | { job: "plan" }
  | { job: "step"; mode: PlanStepMode }
  | { job: "sync"; from: SyncFrom }
  // An uploaded table file or PDF that Foundry reads.
  | { job: "read" }
  // The sample's tour's load and first question carry `sample`, with when
  // its database was connected, so their ends also report sample_loaded and
  // sample_answered. A question Founder asked carries `via`.
  | { job: "load"; sample?: SampleJob; staged?: true }
  // A reload job of some subgraphs (its id is the job's, not the load's).
  | { job: "reload"; mode: "same" | "remap"; subgraphs: number }
  | { job: "question"; sample?: SampleJob; via?: "founder"; scope?: ScopeMode }
  // A message to the Assistant, from the section it was sent in, and where
  // its thread runs. One sent to a busy thread waits `held`: its start is
  // reported once a read sees it queued or running, and one removed from
  // the queue before it started is forgotten unreported.
  | {
      job: "agent_turn";
      section: AgentSection;
      runtime: AgentRuntime;
      held?: true;
    }
  // The turn the agent goes on in after a card this browser ran: no
  // message, so neither its start nor its end is a message's turn's event,
  // but the questions it asks are this browser's (founderAsked).
  | { job: "agent_turn"; continued: true };
type Job = Started["job"];
/** The sample's job: `since`, when its database was connected (Helix's time). */
export type SampleJob = { since?: string };
/** Who asked a question: the site, or Founder in a turn this browser started. */
export type QuestionVia = "site" | "founder";
/** A question's scope by its kind: routed (auto), only some subgraphs (pick), or every one. */
export type ScopeMode = ScopeChoice["kind"];

/** What a read of each job gives: its status, and what its end reports. */
type Seen = {
  // A first draft that queues its load (loadWhenReady) names its version.
  generation: {
    id?: string;
    status?: OntologyGenerationStatus;
    loadWhenReady?: boolean;
    resultVersionId?: string;
    finishedAt?: string | null;
  };
  revision: { id?: string; status?: OntologyGenerationStatus };
  split: { id?: string; status?: OntologyGenerationStatus };
  proposal: { id?: string; status?: OntologyGenerationStatus };
  // A plan's state as its status, with its hold's reason.
  plan: { id?: string; status?: PlanState; holdReason?: HoldReason | "" };
  step: { id?: string; status?: OntologyGenerationStatus };
  // A connector's newest sync, with the connector's kind.
  sync: {
    id?: string;
    status?: ConnectorSyncStatus;
    kind: ConnectorKindName | "other";
  };
  // An uploaded file's read, with its format and the code it failed with.
  read: {
    id?: string;
    status?: FoundryFileReadState;
    format?: DocumentMediaType;
    code?: string;
  };
  load: {
    id?: string;
    versionId?: string;
    status?: LoadStatus;
    createdAt?: string | null;
    finishedAt?: string | null;
    jobs?: readonly {
      kind?: string;
      status?: JobStatus;
      error?: string;
      createdAt?: string | null;
      startedAt?: string | null;
    }[];
  };
  // A load's job, as the loads list gives it.
  reload: { id?: string; status?: JobStatus };
  question: {
    id?: string;
    status?: QuestionStatus;
    resultJson?: string;
    createdAt?: string | null;
    finishedAt?: string | null;
  };
  agent_turn: {
    id?: string;
    status?: FoundryAgentTurnStatus;
    steps?: number;
    startedAt?: string | null;
  };
};
type Status = { [J in Job]: NonNullable<Seen[J]["status"]> };

/**
 * A job this browser started, until a read of it sees it end. An agent turn
 * also lists the questions its helix_foundry_ask calls asked (`asked`, by
 * founderAsked), so a second read of its events counts none twice.
 */
type Pending = Started & { at: number; asked?: string[] };
/**
 * An agent turn this browser started that a read saw end, with the
 * questions it asked, for a day: its events may be read after its end (the
 * tab left mid-turn), and an ask they hold is still this browser's.
 */
type EndedTurn = { job: "ended_turn"; asked: string[]; at: number };
const ENDED_TURN_MS = 24 * 60 * 60 * 1000;
/**
 * The load a first draft this browser started queued once it was stored,
 * under the key "first-draft:<generation id>" (the backend's client token
 * for it, which reads of loads don't carry): until a read of loads names
 * it, by its version and its creation with the draft (`finishedAt`, the
 * generation's: the backend stores both at once). A draft the backend
 * queued no load for (one a load refuses, a spent month) leaves loads of
 * its version made later, which aren't this browser's.
 */
type FirstDraftLoad = {
  job: "first_draft_load";
  versionId: string;
  finishedAt: string;
  at: number;
};
type Entry = Pending | EndedTurn | FirstDraftLoad;
const FIRST_DRAFT = "first-draft:";
const FIRST_DRAFT_MS = 2 * 60 * 1000;

// Read back from storage, so `source` and `mode` are checked, not trusted.
const sourceOf = (p: Pending): GenerationSource =>
  "source" in p && p.source === "sample" ? "sample" : "ai";
// The sample's job, or undefined for any other.
const sampleOf = (p: Pending): SampleJob | undefined => {
  if (!("sample" in p) || !p.sample || typeof p.sample !== "object") return;
  const since: unknown = p.sample.since;
  return typeof since === "string" ? { since } : {};
};
const viaOf = (p: Pending): QuestionVia =>
  "via" in p && p.via === "founder" ? "founder" : "site";
const modeOf = (p: Pending): RevisionMode =>
  "mode" in p && p.mode === "preview" ? "preview" : "save";
const BUCKETS: readonly SizeBucket[] = [
  "0",
  "1",
  "2-9",
  "10-49",
  "50-199",
  "200+",
];
const subgraphsOf = (p: Pending): SizeBucket =>
  BUCKETS.find((b) => "subgraphs" in p && p.subgraphs === b) ?? "0";
const proposalKindOf = (p: Pending): "plan" | "split" =>
  "kind" in p && p.kind === "split" ? "split" : "plan";
const STEP_MODES: readonly PlanStepMode[] = [
  "draft",
  "redraft",
  "exports",
  "continue",
];
const stepModeOf = (p: Pending): PlanStepMode =>
  STEP_MODES.find((m) => "mode" in p && p.mode === m) ?? "draft";
const SECTIONS: readonly AgentSection[] = [
  "data",
  "ontology",
  "explore",
  "ask",
  "settings",
  "none",
];
const sectionOf = (p: Pending): AgentSection =>
  SECTIONS.find((s) => "section" in p && p.section === s) ?? "none";
const RUNTIMES: readonly AgentRuntime[] = ["api", "claude_code", "codex"];
const runtimeOf = (p: Pending): AgentRuntime =>
  RUNTIMES.find((r) => "runtime" in p && p.runtime === r) ?? "api";

/** What a job reports when it starts; a read's upload reports itself. */
function reportStart(s: Started) {
  switch (s.job) {
    case "generation":
      return trackEvent("generation_started", { source: s.source });
    case "revision":
      return trackEvent("revision_started", { mode: s.mode });
    case "split":
      return trackEvent("split_started", {
        mode: s.mode,
        subgraphs: s.subgraphs,
      });
    case "proposal":
    case "plan":
    case "step":
      // Their calls report them (plan_proposed, plan_confirmed,
      // plan_continued): a step starts as its plan moves.
      return;
    case "sync":
      return trackEvent("connector_sync_started", { from: s.from });
    case "read":
      return;
    case "load":
      return trackEvent("load_started", { staged: s.staged === true });
    case "reload":
      return trackEvent("subgraph_reload_started", {
        subgraphs: s.subgraphs,
        mode: s.mode,
      });
    case "question":
      return trackEvent("question_asked", {
        via: s.via === "founder" ? "founder" : "site",
        ...(s.scope && { scope: s.scope }),
      });
    case "agent_turn":
      return "continued" in s
        ? undefined
        : trackEvent("agent_turn_started", { section: s.section });
  }
}

function agentTurnEnded(
  p: Pending,
  t: Seen["agent_turn"],
  status: AnalyticsEvents["agent_turn_ended"]["status"],
): Record<string, EndedTurn> | void {
  if (!("continued" in p && p.continued === true))
    trackEvent("agent_turn_ended", {
      runtime: runtimeOf(p),
      section: sectionOf(p),
      status,
      steps: t.steps || 0,
    });
  if (t.id)
    return {
      [t.id]: {
        job: "ended_turn",
        asked: Array.isArray(p.asked) ? p.asked : [],
        at: Date.now(),
      },
    };
}

function loadReady(p: Pending, l: Seen["load"], status: "ready" | "partial") {
  trackEvent("load_ready", { status });
  const sample = sampleOf(p);
  if (sample) trackEvent("sample_loaded", sampleLoadTiming(l, sample.since));
}

function sampleAnswered(p: Pending, q: Seen["question"]) {
  const sample = sampleOf(p);
  if (sample)
    trackEvent("sample_answered", sampleAnswerTiming(q, sample.since));
}

/**
 * What each job's statuses report once it has ended: an event, or nothing
 * (null), and what to follow next (a first draft's load). A status not
 * listed is a job still running.
 */
type End<J extends Job> = (
  p: Pending,
  seen: Seen[J],
) => Record<string, Entry> | void;
const ENDS: { [J in Job]: Partial<Record<Status[J], End<J> | null>> } = {
  generation: {
    ONTOLOGY_GENERATION_STATUS_SUCCEEDED: (p, g) => {
      trackEvent("generation_succeeded", { source: sourceOf(p) });
      if (g.loadWhenReady && g.id && g.resultVersionId && g.finishedAt)
        return {
          [FIRST_DRAFT + g.id]: {
            job: "first_draft_load",
            versionId: g.resultVersionId,
            finishedAt: g.finishedAt,
            at: Date.now(),
          },
        };
    },
    ONTOLOGY_GENERATION_STATUS_FAILED: (p) =>
      trackEvent("generation_failed", { source: sourceOf(p) }),
    // Answering it starts reporting it again (answerGeneration).
    ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT: (p) =>
      trackEvent("generation_needs_input", { source: sourceOf(p) }),
    ONTOLOGY_GENERATION_STATUS_CANCELLED: null,
  },
  revision: {
    ONTOLOGY_GENERATION_STATUS_SUCCEEDED: (p) =>
      trackEvent("revision_succeeded", { mode: modeOf(p) }),
    ONTOLOGY_GENERATION_STATUS_FAILED: (p) =>
      trackEvent("revision_failed", { mode: modeOf(p) }),
    ONTOLOGY_GENERATION_STATUS_CANCELLED: null,
  },
  split: {
    ONTOLOGY_GENERATION_STATUS_SUCCEEDED: (p) =>
      trackEvent("split_succeeded", {
        mode: modeOf(p),
        subgraphs: subgraphsOf(p),
      }),
    // A cut the engine refused ends its Check failed.
    ONTOLOGY_GENERATION_STATUS_FAILED: (p) =>
      trackEvent("split_failed", {
        mode: modeOf(p),
        subgraphs: subgraphsOf(p),
      }),
    ONTOLOGY_GENERATION_STATUS_CANCELLED: null,
  },
  proposal: {
    ONTOLOGY_GENERATION_STATUS_SUCCEEDED: (p) =>
      trackEvent("plan_proposal_ended", {
        kind: proposalKindOf(p),
        status: "succeeded",
      }),
    ONTOLOGY_GENERATION_STATUS_FAILED: (p) =>
      trackEvent("plan_proposal_ended", {
        kind: proposalKindOf(p),
        status: "failed",
      }),
    ONTOLOGY_GENERATION_STATUS_CANCELLED: null,
  },
  plan: {
    // Continuing it here follows it again (runOntologyPlan).
    holding: (_, plan) =>
      plan.holdReason
        ? trackEvent("plan_held", { reason: plan.holdReason })
        : undefined,
    done: () => trackEvent("plan_done"),
    // Cancelling reports itself, and only a hold expires, which a read
    // reported as it held.
    cancelled: null,
    expired: null,
  },
  step: {
    ONTOLOGY_GENERATION_STATUS_SUCCEEDED: (p) =>
      trackEvent("plan_step_ended", {
        mode: stepModeOf(p),
        status: "succeeded",
      }),
    ONTOLOGY_GENERATION_STATUS_FAILED: (p) =>
      trackEvent("plan_step_ended", { mode: stepModeOf(p), status: "failed" }),
    ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT: (p) =>
      trackEvent("plan_step_ended", {
        mode: stepModeOf(p),
        status: "needs_input",
      }),
    ONTOLOGY_GENERATION_STATUS_CANCELLED: null,
  },
  sync: {
    CONNECTOR_SYNC_STATUS_SUCCEEDED: (_, s) =>
      trackEvent("connector_synced", { kind: s.kind }),
    CONNECTOR_SYNC_STATUS_FAILED: (_, s) =>
      trackEvent("connector_sync_failed", { kind: s.kind }),
    CONNECTOR_SYNC_STATUS_CANCELLED: null,
  },
  read: {
    FOUNDRY_FILE_READ_STATE_READY: null,
    FOUNDRY_FILE_READ_STATE_FAILED: (_, s) =>
      trackEvent("document_read_failed", {
        ...(s.format && { format: s.format }),
        reason:
          s.code === "too_large" || s.code === "unsupported" ? s.code : "error",
      }),
  },
  load: {
    ready: (p, l) => loadReady(p, l, "ready"),
    partial: (p, l) => loadReady(p, l, "partial"),
    // Its newest job says why: a spending cap, its tables synced again
    // while it ran, its database's queries paused
    // (the WFE's words, PAUSED_QUERIES, as loadPaused reads them), or else.
    failed: (_, l) => {
      const job = l.jobs?.[0];
      trackEvent("load_failed", {
        reason:
          job?.status === "budget_exhausted"
            ? "budget"
            : /synced again while this load was written/i.test(job?.error || "")
              ? "sources_changed"
              : PAUSED_QUERIES.test(job?.error || "")
                ? "billing_paused"
                : "error",
      });
    },
    // Cancelled while it was written (load_cancelled said so): no end.
    deleting: null,
  },
  reload: {
    succeeded: () =>
      trackEvent("subgraph_reload_ended", { status: "succeeded" }),
    failed: () => trackEvent("subgraph_reload_ended", { status: "failed" }),
    budget_exhausted: () =>
      trackEvent("subgraph_reload_ended", { status: "budget_exhausted" }),
    cancelled: () =>
      trackEvent("subgraph_reload_ended", { status: "cancelled" }),
  },
  question: {
    answered: (p, q) => {
      trackEvent("question_ended", { status: "answered", via: viaOf(p) });
      trackEvent("question_answered", { via: viaOf(p) });
      sampleAnswered(p, q);
    },
    cannot_answer: (p, q) => {
      let kind: CannotAnswerKind | undefined;
      try {
        const result: unknown = JSON.parse(q.resultJson || "");
        if (
          result &&
          typeof result === "object" &&
          "status" in result &&
          result.status === "cannot_answer" &&
          "kind" in result
        )
          kind = cannotAnswerKind(result.kind);
      } catch {
        // Older or unreadable results carry no classification.
      }
      trackEvent("question_ended", { status: "cannot_answer", via: viaOf(p) });
      trackEvent("question_unanswered", {
        status: "cannot_answer",
        ...(kind ? { kind } : {}),
        via: viaOf(p),
      });
      sampleAnswered(p, q);
    },
    failed: (p) =>
      trackEvent("question_unanswered", { status: "failed", via: viaOf(p) }),
    cancelled: null,
  },
  agent_turn: {
    done: (p, t) => agentTurnEnded(p, t, "done"),
    failed: (p, t) => agentTurnEnded(p, t, "failed"),
    cancelled: (p, t) => agentTurnEnded(p, t, "cancelled"),
  },
};

// localStorage, so a job that ends after a reload, or in another tab, is
// still reported once. Entries a week old are dropped unreported: a job
// never seen to end (deleted, or never opened again) mustn't pile up.
const PENDING = "foundry.analytics.pending.v1";
const KEEP_MS = 7 * 24 * 60 * 60 * 1000;

/** What storage holds, but entries that aren't jobs or are too old. */
function readPending(): Record<string, Entry> {
  try {
    const value: unknown = JSON.parse(localStorage.getItem(PENDING) || "{}");
    if (!value || typeof value !== "object") return {};
    const now = Date.now();
    return Object.fromEntries(
      Object.entries(value as Record<string, Entry>).filter(
        ([, p]) =>
          typeof p?.at === "number" &&
          now - p.at < (p.job === "ended_turn" ? ENDED_TURN_MS : KEEP_MS),
      ),
    );
  } catch {
    return {};
  }
}

function writePending(kept: Record<string, Entry>) {
  try {
    if (Object.keys(kept).length)
      localStorage.setItem(PENDING, JSON.stringify(kept));
    else localStorage.removeItem(PENDING);
  } catch {
    // Storage blocked or full: its end goes unreported.
  }
}

/**
 * A job started here: reports its start once per job (a retry with the same
 * client token returns the same one) and remembers it for jobSeen. A job
 * carried on (`report` false: a generation answered) is only remembered.
 * Nothing is kept without a client id.
 */
export function jobStarted(
  started: Started,
  id: string | undefined,
  report = true,
) {
  if (!sending() || !id) return;
  const pending = readPending();
  if (pending[id]) return;
  writePending({ ...pending, [id]: { ...started, at: Date.now() } });
  if (report) reportStart(started);
}

/**
 * A Founder turn's ask: a question of its own (`via` founder), whose end the
 * question's read reports, but only in a turn this browser started (still
 * pending, or seen to end within the day) and once per turn: a reload, or a
 * read of its events from the start again, lists the ask again. An old
 * thread's asks aren't this browser's, or ended long ago.
 */
export function founderAsked(turnId: string, questionId: string) {
  if (!sending()) return;
  const pending = readPending(),
    turn = pending[turnId];
  if (turn?.job !== "agent_turn" && turn?.job !== "ended_turn") return;
  // Read back from storage: a list that isn't one asked nothing yet.
  const asked = Array.isArray(turn.asked) ? turn.asked : [];
  if (asked.includes(questionId)) return;
  writePending({
    ...pending,
    [turnId]: { ...turn, asked: [...asked, questionId] },
  });
  jobStarted({ job: "question", via: "founder" }, questionId);
}

/**
 * A read of jobs: reports how each one this browser started has ended, the
 * first time a read sees it, and forgets it. A read of loads first takes up
 * the load a first draft queued (FirstDraftLoad): the oldest of its
 * version's made with the draft, whose start is reported then; a read
 * holding its version's loads but none made with it drops the entry (the
 * backend queued none).
 */
export function jobSeen<J extends Job>(
  job: J,
  seen: readonly (Seen[J] | null | undefined)[],
): void {
  if (!sending()) return;
  const pending = readPending();
  let changed = false;
  if (job === "load")
    for (const [key, entry] of Object.entries(pending)) {
      // Read back from storage: an entry that isn't one is no draft's.
      if (
        entry?.job !== "first_draft_load" ||
        typeof entry.versionId !== "string"
      )
        continue;
      const finished = Date.parse(entry.finishedAt),
        ofVersion = (
          seen as readonly (Seen["load"] | null | undefined)[]
        ).filter((l) => l?.id && l.versionId === entry.versionId);
      if (!ofVersion.length) continue;
      const load = ofVersion
        .filter(
          (l) =>
            Math.abs(Date.parse(l?.createdAt || "") - finished) <=
            FIRST_DRAFT_MS,
        )
        .at(-1);
      delete pending[key];
      changed = true;
      if (!load?.id || pending[load.id]) continue;
      pending[load.id] = { job: "load", at: Date.now() };
      reportStart({ job: "load" });
    }
  if (job === "agent_turn")
    for (const t of seen as readonly (
      | Seen["agent_turn"]
      | null
      | undefined
    )[]) {
      const entry = t?.id ? pending[t.id] : undefined;
      // Read back from storage: only a held message's entry says held.
      if (
        !t?.id ||
        entry?.job !== "agent_turn" ||
        !("held" in entry) ||
        entry.held !== true ||
        !t.status ||
        t.status === "held"
      )
        continue;
      const { held: _, ...started } = entry;
      changed = true;
      if (t.status === "queued" || t.status === "running" || t.startedAt) {
        pending[t.id] = started;
        reportStart({
          job: "agent_turn",
          section: sectionOf(entry),
          runtime: runtimeOf(entry),
        });
      } else delete pending[t.id];
    }
  const ends = ENDS[job] as Partial<Record<Status[J], End<J> | null>>;
  const ended = seen.filter(
    (s): s is Seen[J] & { id: string; status: Status[J] } =>
      !!s?.id && pending[s.id]?.job === job && !!s.status && s.status in ends,
  );
  for (const s of ended) {
    const next = ends[s.status]?.(pending[s.id] as Pending, s);
    delete pending[s.id];
    Object.assign(pending, next);
  }
  if (changed || ended.length) writePending(pending);
}
