import { createHash, randomBytes } from "node:crypto";
import contractActions from "../../contract/audit-actions.json";
import type {
  FoundryAuditAction,
  FoundryAuditActorKind,
  FoundryAuditArea,
  FoundryAuditEvent,
  FoundryAuditResourceType,
  FoundryAuditSource,
  FoundryAuditWorker,
  ListFoundryAuditEventsResponse,
} from "../../src/shared/wfe";
import { fail, ok, type MockRequest, type MockRoute } from "../http";
import { LOCAL_TOKEN, config, isReply, membership, onReset } from "../state";
import { isFoundryPro, proRequired } from "./billing";
import { connectionName } from "./data";
import { storedDashboard } from "./dashboards";
import { liveKey } from "./access";
import { invitations, manages } from "./workspaces";
import { gmailSignInId } from "./gmail";

// The workspace audit log, as the backend's ListFoundryAuditEvents and
// ExportFoundryAuditEvents serve it (backend/server/api/audit_list.go over
// backend/store/foundry_audit.go): owners and admins only (PERMISSION_DENIED
// for members; a grantee is refused before, as ./access.ts's RULES don't
// name either route), newest first, each filter a single value, free text
// over the resource's name (ignoring case and accents), its exact id, the
// actions whose key or English label hold it, the system workers whose key
// does and `queryActorIds`. Paging is keyset on the event's ULID with the
// filter's hash in the token (another filter's token is INVALID_ARGUMENT).
// A filtered page reads a window of the index it would use (5,000 entries,
// `POST /__mock/config {"auditScanWindow": n}` lowers it) and, stopping
// short, says how far back it searched (`scannedTo`) and resumes there.
// Free shows the last 30 days (`historyStartsAt`) and refuses Export with
// FOUNDRY_PRO_REQUIRED; a local or team install has everything. Export
// pages hold up to 1,000 events ending a minute ago, and its first page is
// recorded itself.
//
// Acme starts with 96 events over the last 60 days in a local or team
// install's mock and 95 hosted (seedAcme): hosted, the project and database
// a local directory made are Helix's (LOCAL_ONLY), and an agent key's
// update is the WFE's alone (HOSTED_ONLY), which records it, as it records
// its members, invitations and other agent key changes: every area (hosted, all but Workspace), actor kind and
// source, Ada, Alan, Grace (a former member), the
// Support agent key, an automation's run, the scheduler's coalesced syncs and
// the graph worker's ended loads, and one action a newer backend wrote,
// which reads as UNSPECIFIED. A new workspace starts with none. A few of the
// site's own changes are recorded live, as the signed-in user from the app
// (RECORDED, applied to every route by `audited` in ./index.ts).

// ---------------------------------------------------------------- vocabulary

type KeyOf<T extends string, P extends string> = T extends `${P}${infer K}`
  ? K extends "UNSPECIFIED"
    ? never
    : Lowercase<K>
  : never;
/** An action's stored key: every FoundryAuditAction but UNSPECIFIED. */
type ActionKey = KeyOf<FoundryAuditAction, "FOUNDRY_AUDIT_ACTION_">;
type AreaKey = KeyOf<FoundryAuditArea, "FOUNDRY_AUDIT_AREA_">;
type ResourceKey = KeyOf<
  FoundryAuditResourceType,
  "FOUNDRY_AUDIT_RESOURCE_TYPE_"
>;
type ActorKindKey = KeyOf<FoundryAuditActorKind, "FOUNDRY_AUDIT_ACTOR_KIND_">;
type SourceKey = KeyOf<FoundryAuditSource, "FOUNDRY_AUDIT_SOURCE_">;

/** Each action's key, area and English label: the backend's golden file. */
const ACTIONS = contractActions as {
  key: string;
  area: string;
  label: string;
}[];
/**
 * Each action's English label, as backend/workspace/audit/action.go has it: free text
 * matches them.
 */
const LABELS = Object.fromEntries(
  ACTIONS.map((a) => [a.key, a.label]),
) as Record<ActionKey, string>;
/** Each action's area, from contract/audit-actions.json (the backend's golden file). */
const AREA_OF = new Map(ACTIONS.map((a) => [a.key, a.area]));
const AREAS: Record<AreaKey, true> = {
  workspace: true,
  billing: true,
  connectors: true,
  documents: true,
  ontology: true,
  reviews: true,
  analyst: true,
  founder: true,
  dashboards: true,
  automations: true,
  workflows: true,
  access: true,
  slack: true,
  settings: true,
  audit: true,
  gmail: true,
};
const RESOURCES: Record<ResourceKey, true> = {
  workspace: true,
  project: true,
  database: true,
  connector: true,
  connector_sign_in: true,
  event_source_token: true,
  document: true,
  document_set: true,
  data_layout: true,
  ontology: true,
  ontology_version: true,
  ontology_generation: true,
  load: true,
  review: true,
  review_decision: true,
  review_label: true,
  heal_finding: true,
  workflow: true,
  workflow_run: true,
  question: true,
  agent_thread: true,
  agent_turn: true,
  agent_action: true,
  agent_host: true,
  dashboard: true,
  automation: true,
  principal: true,
  member: true,
  team: true,
  invitation: true,
  agent_key: true,
  slack_install: true,
  slack_link: true,
  relay: true,
  relay_link: true,
  ontology_plan: true,
  gmail_account: true,
};
const ACTOR_KINDS: Record<ActorKindKey, true> = {
  user: true,
  agent_key: true,
  automation: true,
  system: true,
};
const SOURCES: Record<SourceKey, true> = {
  app: true,
  mcp: true,
  founder: true,
  slack: true,
  api: true,
  automation: true,
  worker: true,
};
/** Each worker's English label, as backend/workspace/audit/actor.go has it: free text matches them. */
const WORKERS: Record<FoundryAuditWorker, string> = {
  scheduler: "Scheduler",
  accounts: "Accounts",
  graph: "Graph",
  ontology: "Ontology",
  automations: "Agents",
  slack: "Slack",
  agent_hosts: "Founder helpers",
};
/** Folds the apostrophes text may be typed with into the labels' ’, as backend/workspace/audit does. */
const apostrophes = (text: string) => text.replace(/['‘ʼ]/g, "’");

/**
 * Who made a change, as backend/workspace/audit's sealed Actor: a person or an agent
 * key from one of the sources each may use, an automation's run for its
 * owner, or a worker on its own (for whoever asked for the job).
 */
type Actor =
  | { kind: "user"; id: string; source: "app" | "mcp" | "founder" | "slack" }
  | {
      kind: "agent_key";
      id: string;
      source: "mcp" | "api" | "founder" | "slack";
    }
  | { kind: "automation"; id: string; runId: string; ownerUserId: string }
  | { kind: "system"; worker: FoundryAuditWorker; onBehalfOf?: string };

/** An actor's stored columns (audit.Columns). */
function columns(a: Actor) {
  switch (a.kind) {
    case "user":
    case "agent_key":
      return { kind: a.kind, id: a.id, source: a.source };
    case "automation":
      return {
        kind: a.kind,
        id: a.id,
        source: "automation",
        onBehalfOf: a.ownerUserId,
        runId: a.runId,
      };
    case "system":
      return {
        kind: a.kind,
        id: a.worker,
        source: "worker",
        onBehalfOf: a.onBehalfOf,
      };
  }
}

/**
 * A row of foundry_audit_events. `action` and `area` are stored keys, which
 * may be a newer backend's (they read as UNSPECIFIED).
 */
type Row = {
  id: string;
  action: string;
  area: string;
  actor: Actor;
  resourceType: ResourceKey;
  resourceId: string;
  resourceName?: string;
  ontologyId?: string;
  fields?: Record<string, string>;
  changed?: string[];
  count?: number;
  ids?: string[];
};
/** What a change records, beside its id and area. */
type Change = Omit<Row, "id" | "area" | "action"> & { action: ActionKey };

// ---------------------------------------------------------------- ULIDs

// Event ids are ULIDs, minted when the event is written: their time is the
// event's, and they sort by it (the backend's oklog/ulid, monotonic within a
// millisecond).
const B32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
const encodeTime = (ms: number) => {
  let out = "";
  for (let i = 0; i < 10; i++, ms = Math.floor(ms / 32))
    out = B32[ms % 32] + out;
  return out;
};
const timeOf = (ulid: string) =>
  [...ulid.slice(0, 10)].reduce((ms, c) => ms * 32 + B32.indexOf(c), 0);
/** id.Floor: the least ULID of a time, the bound of a date filter. */
const floorOf = (ms: number) => encodeTime(ms) + "0".repeat(16);
const ULID = /^[0-7][0-9A-HJKMNP-TV-Z]{25}$/;
let minted = { ms: -1, random: "" };
/** A new ULID at `ms`: one more than the last when it is the same millisecond. */
function ulid(ms: number): string {
  let random: string;
  if (ms === minted.ms) {
    const digits = [...minted.random];
    let i = digits.length - 1;
    while (digits[i] === "Z") digits[i--] = "0";
    if (i < 0) throw new Error("ulid: the millisecond's ids ran out");
    digits[i] = B32[B32.indexOf(digits[i]!) + 1]!;
    random = digits.join("");
  } else random = Array.from(randomBytes(16), (b) => B32[b & 31]).join("");
  minted = { ms, random };
  return encodeTime(ms) + random;
}
const isoOf = (ms: number) => new Date(ms).toISOString();

// ---------------------------------------------------------------- state

/** Each workspace's log, oldest first (ascending id). */
const logs = new Map<string, Row[]>();
const knobs = config as typeof config & { auditScanWindow?: number };
const WINDOW = 5000,
  DAY = 86_400_000,
  FREE_DAYS = 30,
  EXPORT_LAG_MS = 60_000,
  MAX_ACTOR_IDS = 50;

/** Writes a row into the workspace's log, keeping it in id order. */
function insert(workspaceId: string, row: Row) {
  const log = logs.get(workspaceId) ?? [];
  log.push(row);
  if (log.length > 1 && log.at(-2)!.id > row.id)
    log.sort((a, b) => (a.id < b.id ? -1 : 1));
  logs.set(workspaceId, log);
}
/** Writes a change into the workspace's log at `ms` (now, unless seeding). */
const append = (workspaceId: string, c: Change, ms = Date.now()) =>
  insert(workspaceId, { ...c, id: ulid(ms), area: AREA_OF.get(c.action)! });

/** Records a change made through the API as the signed-in user, from the app. */
export const recordChange = (
  workspaceId: string,
  userId: string,
  c: Omit<Change, "actor">,
) =>
  append(workspaceId, {
    ...c,
    actor: { kind: "user", id: userId, source: "app" },
  });

onReset(() => {
  logs.clear();
  delete knobs.auditScanWindow;
  seedAcme();
});

// ---------------------------------------------------------------- the seed

const ADA = "usr_ada",
  ALAN = "usr_alan",
  // A member who has since left Acme: the site names her a former member.
  GRACE = "usr_grace",
  KEY = "sc_acme_support",
  AUTOMATION = "aut_acme_digest",
  CONTRACTS = "ont_acme_contracts",
  SALES = "ont_acme_sales";
const user = (
  id: string,
  source: "app" | "mcp" | "founder" | "slack" = "app",
): Actor => ({
  kind: "user",
  id,
  source,
});
const key = (source: "mcp" | "api" | "founder" | "slack"): Actor => ({
  kind: "agent_key",
  id: KEY,
  source,
});
const system = (worker: FoundryAuditWorker, onBehalfOf?: string): Actor => ({
  kind: "system",
  worker,
  ...(onBehalfOf ? { onBehalfOf } : {}),
});
const run = (n: number): Actor => ({
  kind: "automation",
  id: AUTOMATION,
  runId: `run_acme_digest_${n}`,
  ownerUserId: ADA,
});
const ws = { resourceType: "workspace", resourceId: "ws_acme" } as const;

/**
 * The actions only a local or team install's directory records (the
 * backend's DirectoryService entries). Hosted, workspaces, projects and
 * databases are Helix's, which the log doesn't hold; its members,
 * invitations and agent keys the WFE records (api.RecordHostChange).
 */
const LOCAL_ONLY = new Set<string>([
  "workspace_created",
  "project_created",
  "database_created",
]);

/**
 * The actions only hosted's WFE records: a local directory has no route for
 * them (audit.Action.Host).
 */
const HOSTED_ONLY = new Set<string>(["agent_key_updated"]);

/**
 * Acme's history: the hand-written changes below, newest last by days ago,
 * and the scheduler's syncs every other day; a local directory's own only
 * in a local or team install's mock (LOCAL_ONLY), and the WFE's own only
 * hosted (HOSTED_ONLY).
 */
function seedAcme() {
  const at = Date.now();
  const changes: [daysAgo: number, change: Change][] = [
    [
      59.8,
      {
        action: "project_created",
        actor: user(ADA),
        resourceType: "project",
        resourceId: "proj_acme_production",
        resourceName: "Production",
      },
    ],
    [
      59.7,
      {
        action: "database_created",
        actor: user(ADA),
        resourceType: "database",
        resourceId: "ten_acme_contracts",
        resourceName: "contracts",
        fields: { "tenant.project_id": "proj_acme_production" },
      },
    ],
    [
      59.5,
      {
        action: "connector_created",
        actor: user(ADA),
        resourceType: "connector",
        resourceId: "conn_acme_stripe",
        resourceName: "Stripe",
        fields: { "config.kind": "stripe" },
      },
    ],
    [
      59.4,
      {
        action: "connector_created",
        actor: user(ADA),
        resourceType: "connector",
        resourceId: "conn_acme_shop",
        resourceName: "Shop database",
        fields: { "config.kind": "postgres" },
      },
    ],
    [
      58.9,
      {
        action: "plan_checkout_started",
        actor: user(ADA),
        ...ws,
        fields: { tier: "FOUNDRY_TIER_PRO" },
      },
    ],
    [
      58,
      {
        action: "ontology_created",
        actor: user(ADA),
        resourceType: "ontology",
        resourceId: CONTRACTS,
        resourceName: "Customer contracts",
        ontologyId: CONTRACTS,
        fields: {
          "ontology.tenant_id": "ten_acme_contracts",
          "ontology.project_id": "proj_acme_production",
        },
      },
    ],
    [
      57.9,
      {
        action: "ontology_generation_started",
        actor: user(ADA),
        resourceType: "ontology_generation",
        resourceId: "gen_acme_contracts_1",
        resourceName: "Contracts and their customers",
        ontologyId: CONTRACTS,
        fields: {
          no_connectors: "false",
          load_when_ready: "true",
          sample: "false",
        },
      },
    ],
    [
      57.5,
      {
        action: "generation_ended",
        actor: system("ontology", ADA),
        resourceType: "ontology_generation",
        resourceId: "gen_acme_contracts_0",
        ontologyId: CONTRACTS,
        fields: { status: "failed" },
      },
    ],
    [
      57,
      {
        action: "member_invited",
        actor: user(ADA),
        resourceType: "invitation",
        resourceId: "inv_acme_alan",
        resourceName: "alan@example.com",
        fields: { role: "WORKSPACE_ROLE_MEMBER" },
      },
    ],
    [
      56,
      {
        action: "member_invited",
        actor: user(ADA),
        resourceType: "invitation",
        resourceId: "inv_acme_grace",
        resourceName: "grace@example.com",
        fields: { role: "WORKSPACE_ROLE_ADMIN" },
      },
    ],
    [
      55,
      {
        action: "document_set_created",
        actor: user(ADA),
        resourceType: "document_set",
        resourceId: "set_acme_general",
        resourceName: "General",
      },
    ],
    [
      54.5,
      {
        action: "document_uploaded",
        actor: user(GRACE),
        resourceType: "document",
        resourceId: "doc_acme_contract",
        resourceName: "contract.md",
        fields: {
          "document.set_id": "set_acme_general",
          "document.media_type": "text/markdown",
          "document.size_bytes": "4210",
        },
        count: 2,
      },
    ],
    [
      54,
      {
        action: "load_started",
        actor: user(ADA),
        resourceType: "load",
        resourceId: "load_acme_contracts_1",
        ontologyId: CONTRACTS,
        fields: { version_id: "ver_acme_contracts_3", "load.version": "3" },
      },
    ],
    [
      53.9,
      {
        action: "load_ended",
        actor: system("graph", ADA),
        resourceType: "load",
        resourceId: "load_acme_contracts_1",
        ontologyId: CONTRACTS,
        fields: { status: "partial", origin: "user" },
      },
    ],
    [
      52,
      {
        action: "agent_key_created",
        actor: user(ADA),
        resourceType: "agent_key",
        resourceId: KEY,
        resourceName: "Support agent",
        count: 1,
      },
    ],
    [
      51.5,
      {
        action: "agent_key_updated",
        actor: user(ADA),
        resourceType: "agent_key",
        resourceId: KEY,
        resourceName: "Support agent",
        changed: ["grants"],
      },
    ],
    [
      51,
      {
        action: "access_grants_set",
        actor: user(GRACE),
        resourceType: "principal",
        resourceId: "usr_eve",
        fields: { "principal.kind": "KIND_USER" },
        count: 1,
      },
    ],
    [
      50.5,
      {
        action: "member_restriction_set",
        actor: user(GRACE),
        resourceType: "member",
        resourceId: "usr_eve",
        fields: { restricted: "true" },
      },
    ],
    [
      50,
      {
        action: "team_created",
        actor: user(ADA),
        resourceType: "team",
        resourceId: "team_acme_finance",
        resourceName: "Finance",
        count: 2,
      },
    ],
    [
      48,
      {
        action: "ai_settings_updated",
        actor: user(ADA),
        ...ws,
        fields: { choice: "provider", "provider.kind": "anthropic" },
        changed: ["api_key", "models"],
      },
    ],
    [
      47,
      {
        action: "enrichment_updated",
        actor: user(ADA),
        ...ws,
        fields: {
          enabled: "true",
          monthly_credit_cap: "1000",
          notice_version: "1",
        },
      },
    ],
    [
      46,
      {
        action: "slack_install_started",
        actor: user(ADA),
        resourceType: "slack_install",
        resourceId: "ws_acme",
      },
    ],
    [
      45.9,
      {
        action: "slack_installed",
        actor: user(ADA),
        resourceType: "slack_install",
        resourceId: "ws_acme",
      },
    ],
    [
      45.5,
      {
        action: "slack_link_created",
        actor: user(ALAN),
        resourceType: "slack_link",
        resourceId: "U0ALAN",
        fields: { "link.user_id": ALAN },
      },
    ],
    [
      45,
      {
        action: "slack_settings_updated",
        actor: user(ADA),
        resourceType: "slack_install",
        resourceId: "ws_acme",
        fields: { identity_mode: "FOUNDRY_SLACK_IDENTITY_MODE_PERSON" },
      },
    ],
    [
      44,
      {
        action: "question_asked",
        actor: user(ALAN),
        resourceType: "question",
        resourceId: "q_acme_renewals",
        ontologyId: CONTRACTS,
        fields: { load_id: "load_acme_contracts_1" },
      },
    ],
    [
      43.5,
      {
        action: "question_rated",
        actor: user(ALAN),
        resourceType: "question",
        resourceId: "q_acme_renewals",
        ontologyId: CONTRACTS,
        fields: { rating: "FOUNDRY_QUESTION_RATING_UP" },
      },
    ],
    [
      42,
      {
        action: "dashboard_created",
        actor: user(ADA),
        resourceType: "dashboard",
        resourceId: "dash_acme_revenue",
        resourceName: "Revenue",
      },
    ],
    [
      41.5,
      {
        action: "dashboard_published",
        actor: user(ADA),
        resourceType: "dashboard",
        resourceId: "dash_acme_revenue",
        resourceName: "Revenue",
        fields: { expiry: "FOUNDRY_DASHBOARD_LINK_EXPIRY_30_DAYS" },
      },
    ],
    [
      41,
      {
        action: "public_links_updated",
        actor: user(ADA),
        ...ws,
        fields: { public_links: "true" },
      },
    ],
    [
      40,
      {
        action: "automation_created",
        actor: user(ADA),
        resourceType: "automation",
        resourceId: AUTOMATION,
        resourceName: "Weekly renewals digest",
        fields: {
          "automation.trigger_kind": "FOUNDRY_AUTOMATION_TRIGGER_KIND_SCHEDULE",
        },
      },
    ],
    [
      39.9,
      {
        action: "automation_approved",
        actor: user(ADA),
        resourceType: "automation",
        resourceId: AUTOMATION,
        resourceName: "Weekly renewals digest",
        fields: { "automation.approved_spec_revision": "1" },
      },
    ],
    [
      39,
      {
        action: "automation_run_triggered",
        actor: system("automations", ADA),
        resourceType: "automation",
        resourceId: AUTOMATION,
        resourceName: "Weekly renewals digest",
        fields: { trigger_kind: "schedule", status: "queued" },
      },
    ],
    [
      38.99,
      {
        action: "question_asked",
        actor: run(1),
        resourceType: "question",
        resourceId: "q_acme_digest_1",
        ontologyId: CONTRACTS,
        fields: { load_id: "load_acme_contracts_1" },
      },
    ],
    [
      38,
      {
        action: "workflow_created",
        actor: key("mcp"),
        resourceType: "workflow",
        resourceId: "wf_acme_triage",
        resourceName: "Support triage",
        ontologyId: CONTRACTS,
      },
    ],
    [
      37.5,
      {
        action: "workflow_run_started",
        actor: key("mcp"),
        resourceType: "workflow_run",
        resourceId: "wfr_acme_1",
        ontologyId: CONTRACTS,
        fields: { workflow_id: "wf_acme_triage" },
      },
    ],
    [
      37.4,
      {
        action: "workflow_run_finished",
        actor: key("mcp"),
        resourceType: "workflow_run",
        resourceId: "wfr_acme_1",
        ontologyId: CONTRACTS,
        fields: {
          workflow_id: "wf_acme_triage",
          "run.status": "FOUNDRY_WORKFLOW_RUN_STATUS_SUCCEEDED",
        },
      },
    ],
    [
      36,
      {
        action: "document_uploaded",
        actor: key("api"),
        resourceType: "document",
        resourceId: "doc_acme_renewals_csv",
        resourceName: "renewals.csv",
        fields: {
          "document.set_id": "set_acme_general",
          "document.media_type": "text/csv",
          "document.size_bytes": "1830",
        },
        count: 2,
      },
    ],
    [
      35,
      {
        action: "founder_message_sent",
        actor: user(ADA, "founder"),
        resourceType: "agent_thread",
        resourceId: "thr_acme_1",
        fields: {
          "turn.id": "turn_acme_1",
          surface: "FOUNDRY_AGENT_SURFACE_WEB",
        },
      },
    ],
    [
      34.9,
      {
        action: "dashboard_created",
        actor: user(ADA, "founder"),
        resourceType: "dashboard",
        resourceId: "dash_acme_pipeline",
        resourceName: "Pipeline",
      },
    ],
    [
      34.5,
      {
        action: "founder_action_executed",
        actor: key("founder"),
        resourceType: "agent_action",
        resourceId: "act_acme_1",
        fields: {
          "action.operation": "sync_connector",
          "action.status": "FOUNDRY_AGENT_ACTION_STATUS_DONE",
          "action.thread_id": "thr_acme_1",
        },
      },
    ],
    [
      34.4,
      {
        action: "connector_sync_started",
        actor: key("founder"),
        resourceType: "connector",
        resourceId: "conn_acme_stripe",
        resourceName: "Stripe",
        fields: { full: "false" },
      },
    ],
    [
      33,
      {
        action: "founder_message_sent",
        actor: user(ALAN, "slack"),
        resourceType: "agent_thread",
        resourceId: "thr_acme_slack",
        fields: {
          "turn.id": "turn_acme_2",
          surface: "FOUNDRY_AGENT_SURFACE_SLACK",
        },
      },
    ],
    [
      32.9,
      {
        action: "question_asked",
        actor: key("slack"),
        resourceType: "question",
        resourceId: "q_acme_slack",
        ontologyId: CONTRACTS,
        fields: { load_id: "load_acme_contracts_1" },
      },
    ],
    [
      32,
      {
        action: "member_removed",
        actor: user(ADA),
        resourceType: "member",
        resourceId: GRACE,
      },
    ],
    [
      31.5,
      {
        action: "automations_paused_owner_left",
        actor: system("automations"),
        resourceType: "member",
        resourceId: GRACE,
        count: 0,
      },
    ],
    [
      29,
      {
        action: "connector_updated",
        actor: user(ADA, "mcp"),
        resourceType: "connector",
        resourceId: "conn_acme_shop",
        resourceName: "Shop database",
        fields: { "config.kind": "postgres", sync_every_seconds: "3600" },
        changed: ["sync_every_seconds"],
      },
    ],
    [
      28,
      {
        action: "ontology_created",
        actor: user(ADA, "mcp"),
        resourceType: "ontology",
        resourceId: SALES,
        resourceName: "Sales graph",
        ontologyId: SALES,
      },
    ],
    [
      27.9,
      {
        action: "ontology_generation_started",
        actor: user(ADA, "mcp"),
        resourceType: "ontology_generation",
        resourceId: "gen_acme_sales_1",
        resourceName: "People in the Shop database",
        ontologyId: SALES,
        fields: {
          no_connectors: "false",
          load_when_ready: "false",
          sample: "false",
        },
      },
    ],
    [
      27,
      {
        action: "ontology_version_made_current",
        actor: user(ADA),
        resourceType: "ontology_version",
        resourceId: "ver_acme_sales_2",
        ontologyId: SALES,
        fields: { "version.version": "2" },
      },
    ],
    [
      26,
      {
        action: "review_settled",
        actor: user(ADA),
        resourceType: "review",
        resourceId: "rev_acme_umbrella",
        ontologyId: CONTRACTS,
        fields: { decision: "resolve", drawn: "false" },
      },
    ],
    [
      25.5,
      {
        action: "reviews_settled",
        actor: user(ADA),
        resourceType: "load",
        resourceId: "load_acme_contracts_1",
        ontologyId: CONTRACTS,
        fields: { expect_open: "true" },
        count: 12,
      },
    ],
    [
      25,
      {
        action: "heal_finding_dismissed",
        actor: user(ALAN),
        resourceType: "heal_finding",
        resourceId: "fp_acme_missing_currency",
        ontologyId: CONTRACTS,
        fields: { "finding.kind": "missing_prop" },
      },
    ],
    [
      24,
      {
        action: "ontology_refresh_queued",
        actor: system("scheduler"),
        resourceType: "load",
        resourceId: "load_acme_contracts_2",
        ontologyId: CONTRACTS,
      },
    ],
    [
      23.9,
      {
        action: "load_ended",
        actor: system("graph"),
        resourceType: "load",
        resourceId: "load_acme_contracts_2",
        ontologyId: CONTRACTS,
        fields: { status: "ready", origin: "refresh" },
      },
    ],
    [
      23,
      {
        action: "load_made_current",
        actor: user(ADA),
        resourceType: "load",
        resourceId: "load_acme_contracts_2",
        ontologyId: CONTRACTS,
        fields: { "load.version": "3" },
      },
    ],
    [
      22.5,
      {
        action: "load_retention_deleted",
        actor: system("graph"),
        resourceType: "load",
        resourceId: "load_acme_contracts_0",
        ontologyId: CONTRACTS,
        fields: { version: "2" },
      },
    ],
    [
      22,
      {
        action: "connector_account_broken",
        actor: system("accounts"),
        resourceType: "connector",
        resourceId: "conn_acme_stripe",
        resourceName: "Stripe",
        fields: { reason: "revoked" },
      },
    ],
    [
      21.9,
      {
        action: "connector_updated",
        actor: user(ADA),
        resourceType: "connector",
        resourceId: "conn_acme_stripe",
        resourceName: "Stripe",
        fields: { "config.kind": "stripe", sync_every_seconds: "0" },
        changed: ["config"],
      },
    ],
    [
      20,
      {
        action: "team_updated",
        actor: user(ALAN, "mcp"),
        resourceType: "team",
        resourceId: "team_acme_finance",
        resourceName: "Finance",
        count: 3,
        changed: ["member_user_ids"],
      },
    ],
    [
      19,
      {
        action: "dashboard_pinned",
        actor: user(ADA),
        resourceType: "dashboard",
        resourceId: "dash_acme_revenue",
        resourceName: "Revenue",
        fields: { pinned: "true" },
      },
    ],
    [
      18,
      {
        action: "automation_paused",
        actor: user(ADA),
        resourceType: "automation",
        resourceId: AUTOMATION,
        resourceName: "Weekly renewals digest",
      },
    ],
    [
      17.5,
      {
        action: "automation_resumed",
        actor: user(ADA),
        resourceType: "automation",
        resourceId: AUTOMATION,
        resourceName: "Weekly renewals digest",
      },
    ],
    [
      16,
      {
        action: "automation_run_triggered",
        actor: system("automations", ADA),
        resourceType: "automation",
        resourceId: AUTOMATION,
        resourceName: "Weekly renewals digest",
        fields: { trigger_kind: "schedule", status: "queued" },
      },
    ],
    [
      15.99,
      {
        action: "dashboard_visual_added",
        actor: run(2),
        resourceType: "dashboard",
        resourceId: "dash_acme_pipeline",
        resourceName: "Pipeline",
        fields: { question_id: "q_acme_digest_2", pin_load: "false" },
      },
    ],
    [
      15,
      {
        action: "document_set_created",
        actor: user(ADA),
        resourceType: "document_set",
        resourceId: "set_acme_board",
        resourceName: "Board minutes",
      },
    ],
    [
      14.9,
      {
        action: "document_moved",
        actor: user(ADA),
        resourceType: "document",
        resourceId: "doc_acme_minutes",
        resourceName: "q3-minutes.pdf",
        fields: { set_id: "set_acme_board" },
      },
    ],
    [
      14,
      {
        action: "document_set_deleted",
        actor: user(ADA),
        resourceType: "document_set",
        resourceId: "set_acme_old_board",
        resourceName: "Old board",
      },
    ],
    [
      11,
      {
        action: "event_source_token_created",
        actor: user(ADA),
        resourceType: "event_source_token",
        resourceId: "tok_acme_crm",
        fields: { connector_id: "conn_acme_crm" },
      },
    ],
    [
      10,
      {
        action: "relay_link_started",
        actor: user(ADA),
        resourceType: "relay",
        resourceId: "ws_acme",
      },
    ],
    [9, { action: "agent_host_pairing_created", actor: user(ADA), ...ws }],
    [
      8.9,
      {
        action: "agent_host_paired",
        actor: system("agent_hosts", ADA),
        resourceType: "agent_host",
        resourceId: "host_acme_laptop",
        fields: { name: "Ada's laptop" },
      },
    ],
    [
      8,
      {
        action: "founder_runtime_updated",
        actor: user(ADA),
        ...ws,
        fields: { runtime: "FOUNDRY_AGENT_RUNTIME_HOST" },
      },
    ],
    [
      7,
      {
        action: "data_layout_updated",
        actor: user(ALAN),
        resourceType: "data_layout",
        resourceId: "ws_acme",
        fields: { revision: "4" },
      },
    ],
    [
      6,
      {
        action: "connector_deleted",
        actor: user(ADA),
        resourceType: "connector",
        resourceId: "conn_acme_legacy_crm",
        resourceName: "Legacy CRM",
      },
    ],
    [
      5,
      {
        action: "audit_log_exported",
        actor: user(ADA),
        ...ws,
        fields: { area: "FOUNDRY_AUDIT_AREA_ACCESS" },
      },
    ],
    [
      4,
      {
        action: "member_role_changed",
        actor: user(ADA),
        resourceType: "member",
        resourceId: ALAN,
        fields: { role: "WORKSPACE_ROLE_MEMBER" },
      },
    ],
    [
      3,
      {
        action: "agent_key_revoked",
        actor: user(ADA),
        resourceType: "agent_key",
        resourceId: "sc_acme_old",
        resourceName: "Old import script",
      },
    ],
    [
      2,
      {
        action: "question_asked",
        actor: user(ADA, "founder"),
        resourceType: "question",
        resourceId: "q_acme_founder",
        ontologyId: CONTRACTS,
        fields: { load_id: "load_acme_contracts_2" },
      },
    ],
    [
      1,
      {
        action: "load_started",
        actor: user(ADA),
        resourceType: "load",
        resourceId: "load_acme_contracts_3",
        ontologyId: CONTRACTS,
        fields: { version_id: "ver_acme_contracts_3", "load.version": "3" },
      },
    ],
    [
      0.9,
      {
        action: "load_ended",
        actor: system("graph", ADA),
        resourceType: "load",
        resourceId: "load_acme_contracts_3",
        ontologyId: CONTRACTS,
        fields: { status: "failed", origin: "user" },
      },
    ],
  ];
  for (const [days, c] of changes)
    if (LOCAL_TOKEN ? !HOSTED_ONLY.has(c.action) : !LOCAL_ONLY.has(c.action))
      append("ws_acme", c, at - days * DAY);
  // An action a newer backend wrote, which this release reads as UNSPECIFIED.
  insert("ws_acme", {
    id: ulid(at - 12 * DAY),
    action: "ontology_version_branched",
    area: "ontology",
    actor: user(ADA),
    resourceType: "ontology_version",
    resourceId: "ver_acme_contracts_4",
    ontologyId: CONTRACTS,
  });
  // The scheduler's syncs, coalesced: one event a run, naming what it queued.
  for (let day = 60; day >= 4; day -= 4)
    append(
      "ws_acme",
      {
        action: "connector_syncs_scheduled",
        actor: system("scheduler"),
        ...ws,
        count: 2,
        ids: ["conn_acme_stripe", "conn_acme_shop"],
      },
      at - day * DAY + 3 * 3_600_000,
    );
}

// ---------------------------------------------------------------- reading

const fold = (s: string) =>
  s.normalize("NFD").replace(/\p{M}/gu, "").toLowerCase();
const keyMatches = (key: string, text: string) =>
  key.includes(text) || key.replaceAll("_", " ").includes(text);

/** A request's read of the log (audit.Query), or why it isn't one. */
type Query = {
  actorKind?: ActorKindKey;
  actorId?: string;
  source?: SourceKey;
  area?: AreaKey;
  action?: ActionKey;
  resourceType?: ResourceKey;
  resourceId?: string;
  startMs?: number;
  endMs?: number;
  text?: string;
  textActorIds: string[];
};

/** A request the backend refuses with INVALID_ARGUMENT, and why. */
class Invalid extends Error {}

/** An enum's value, by name, as its stored key: undefined for UNSPECIFIED or unset. */
function enumKey<K extends string>(
  q: URLSearchParams,
  param: string,
  prefix: string,
  known: Record<K, unknown>,
): K | undefined {
  const v = q.get(param);
  if (!v || v === `${prefix}UNSPECIFIED`) return undefined;
  const k = v.startsWith(prefix) ? v.slice(prefix.length).toLowerCase() : "";
  if (!(k in known))
    throw new Invalid(`invalid value for enum field ${param}: "${v}"`);
  return k as K;
}

/** A time parameter in milliseconds, or undefined when unset. */
function timeParam(q: URLSearchParams, param: string) {
  const v = q.get(param);
  if (!v) return undefined;
  const ms = Date.parse(v);
  if (Number.isNaN(ms)) throw new Invalid(`invalid ${param}: "${v}"`);
  return ms;
}

/** The request's read of the log, as the API maps it (throws Invalid). */
function parseQuery(q: URLSearchParams): Query {
  const actorKind = enumKey(
      q,
      "actorKind",
      "FOUNDRY_AUDIT_ACTOR_KIND_",
      ACTOR_KINDS,
    ),
    resourceType = enumKey(
      q,
      "resourceType",
      "FOUNDRY_AUDIT_RESOURCE_TYPE_",
      RESOURCES,
    ),
    actorId = q.get("actorId") || undefined,
    resourceId = q.get("resourceId") || undefined,
    startMs = timeParam(q, "startTime"),
    endMs = timeParam(q, "endTime"),
    text = (q.get("query") || "").trim(),
    asked = q.getAll("queryActorIds"),
    // Sorted and without repeats, as the API keys a page token's filter.
    ids = [...new Set(asked)].sort();
  if (actorId && !actorKind)
    throw new Invalid("an actor id needs its actor kind");
  if (resourceId && !resourceType)
    throw new Invalid("a resource id needs its resource type");
  if (startMs !== undefined && endMs !== undefined && startMs >= endMs)
    throw new Invalid("the start time must be before the end time");
  if (text && ([...text].length < 2 || [...text].length > 100))
    throw new Invalid("a search is 2 to 100 characters");
  if (!text && asked.length) throw new Invalid("query actor ids need a query");
  if (asked.length > MAX_ACTOR_IDS)
    throw new Invalid(`at most ${MAX_ACTOR_IDS} query actor ids`);
  if (ids.includes("")) throw new Invalid("query actor ids hold an empty id");
  if (Number(q.get("pageSize") || 0) < 0)
    throw new Invalid("the page size is negative");
  return {
    actorKind,
    actorId,
    source: enumKey(q, "source", "FOUNDRY_AUDIT_SOURCE_", SOURCES),
    area: enumKey(q, "area", "FOUNDRY_AUDIT_AREA_", AREAS),
    action: enumKey(q, "action", "FOUNDRY_AUDIT_ACTION_", LABELS),
    resourceType,
    resourceId,
    startMs,
    endMs,
    text: text || undefined,
    // The site's names for the text, and the system workers it names.
    textActorIds: text
      ? [
          ...ids,
          ...(Object.entries(WORKERS) as [FoundryAuditWorker, string][])
            .filter(
              ([w, label]) =>
                keyMatches(w, text.toLowerCase()) ||
                label.toLowerCase().includes(text.toLowerCase()),
            )
            .map(([w]) => w),
        ]
      : [],
  };
}

/** The filter's hash, which a page token carries so another filter can't use it. */
const filterHash = (q: Query) =>
  createHash("sha256").update(JSON.stringify(q)).digest("hex").slice(0, 16);
const token = (before: string, q: Query) =>
  Buffer.from(JSON.stringify({ v: 1, before, f: filterHash(q) })).toString(
    "base64url",
  );
/** The id a page token's page starts below (throws Invalid). */
function before(t: string, q: Query): string {
  let p: { v?: number; before?: string; f?: string };
  try {
    p = JSON.parse(Buffer.from(t, "base64url").toString());
  } catch {
    throw new Invalid("invalid page token");
  }
  if (p.v !== 1 || typeof p.before !== "string" || !ULID.test(p.before))
    throw new Invalid("invalid page token");
  if (p.f !== filterHash(q))
    throw new Invalid("the page token is for another filter");
  return p.before;
}

type Pred = (r: Row) => boolean;
/**
 * The page below `upper` and at or above `floor`, as the store reads it: the
 * first equality set (resource, actor, action, area) picks the index, and
 * every other filter is residual, checked only inside a window of that
 * index's entries. Its outcome is the store's: a full page goes on below
 * its last event; a short one after a full window goes on below the window
 * (and says how far back it searched); otherwise it is the end.
 */
function readPage(
  log: Row[],
  q: Query,
  upper: string,
  floor: string,
  limit: number,
) {
  const eq: Pred[] = [],
    residual: Pred[] = [];
  const kindOf = (r: Row) => columns(r.actor).kind,
    actorIdOf = (r: Row) => columns(r.actor).id;
  if (q.resourceId) {
    eq.push(
      (r) => r.resourceType === q.resourceType && r.resourceId === q.resourceId,
    );
  } else if (q.resourceType) {
    const t = q.resourceType;
    residual.push((r) => r.resourceType === t);
  }
  if (q.actorId && !q.resourceId) {
    eq.push((r) => kindOf(r) === q.actorKind && actorIdOf(r) === q.actorId);
  } else if (q.actorKind) {
    residual.push(
      (r) =>
        kindOf(r) === q.actorKind && (!q.actorId || actorIdOf(r) === q.actorId),
    );
  }
  const index = q.resourceId
    ? "resource"
    : q.actorId
      ? "actor"
      : q.action
        ? "action"
        : q.area
          ? "area"
          : "primary";
  if (q.action)
    (index === "action" ? eq : residual).push((r) => r.action === q.action);
  if (q.area) (index === "area" ? eq : residual).push((r) => r.area === q.area);
  if (q.source) residual.push((r) => columns(r.actor).source === q.source);
  if (q.text) {
    const text = q.text,
      folded = fold(text),
      lower = text.toLowerCase(),
      actions = new Set(
        (Object.entries(LABELS) as [ActionKey, string][])
          .filter(
            ([k, label]) =>
              keyMatches(k, lower) ||
              apostrophes(label.toLowerCase()).includes(apostrophes(lower)),
          )
          .map(([k]) => k as string),
      ),
      actors = new Set(q.textActorIds);
    residual.push((r) => {
      const a = columns(r.actor);
      return (
        fold(r.resourceName ?? "").includes(folded) ||
        r.resourceId === text ||
        actions.has(r.action) ||
        actors.has(a.id) ||
        (!!a.onBehalfOf && actors.has(a.onBehalfOf))
      );
    });
  }
  const range = log
    .filter(
      (r) =>
        (!upper || r.id < upper) &&
        (!floor || r.id >= floor) &&
        eq.every((p) => p(r)),
    )
    .reverse();
  let from = floor,
    windowFloor = "";
  if (residual.length) {
    windowFloor = range[(knobs.auditScanWindow ?? WINDOW) - 1]?.id ?? "";
    if (windowFloor > from) from = windowFloor;
  }
  const events = range
    .filter((r) => r.id >= from && residual.every((p) => p(r)))
    .slice(0, limit + 1);
  if (events.length > limit)
    return { events: events.slice(0, limit), next: events[limit - 1]!.id };
  if (!windowFloor || windowFloor === floor) return { events };
  if (events.length === limit) return { events, next: windowFloor };
  return { events, next: windowFloor, scannedTo: windowFloor };
}

/** A row as FoundryAuditEvent: a key this release doesn't know reads as UNSPECIFIED. */
function eventOut(r: Row): FoundryAuditEvent {
  const a = columns(r.actor);
  return {
    id: r.id,
    time: isoOf(timeOf(r.id)),
    action: (r.action in LABELS
      ? `FOUNDRY_AUDIT_ACTION_${r.action.toUpperCase()}`
      : "FOUNDRY_AUDIT_ACTION_UNSPECIFIED") as FoundryAuditAction,
    area: (r.area in AREAS
      ? `FOUNDRY_AUDIT_AREA_${r.area.toUpperCase()}`
      : "FOUNDRY_AUDIT_AREA_UNSPECIFIED") as FoundryAuditArea,
    actor: {
      kind: `FOUNDRY_AUDIT_ACTOR_KIND_${a.kind.toUpperCase()}` as FoundryAuditActorKind,
      id: a.id,
      source:
        `FOUNDRY_AUDIT_SOURCE_${a.source.toUpperCase()}` as FoundryAuditSource,
      ...(a.onBehalfOf ? { onBehalfOfUserId: a.onBehalfOf } : {}),
      ...("runId" in a ? { automationRunId: a.runId } : {}),
    },
    resource: {
      type: `FOUNDRY_AUDIT_RESOURCE_TYPE_${r.resourceType.toUpperCase()}` as FoundryAuditResourceType,
      id: r.resourceId,
      ...(r.resourceName ? { name: r.resourceName } : {}),
      ...(r.ontologyId ? { ontologyId: r.ontologyId } : {}),
    },
    ...(r.fields && Object.keys(r.fields).length
      ? { fields: { ...r.fields } }
      : {}),
    ...(r.changed?.length ? { changed: [...r.changed] } : {}),
    ...(r.count ? { count: r.count } : {}),
    ...(r.ids?.length ? { ids: [...r.ids] } : {}),
  };
}

/** Timestamps in a kept field: RFC 3339, UTC, as Go writes them. */
const rfc3339 = (ms: number) => isoOf(ms).replace(/\.000Z$/, "Z");

/** List and Export: the same read, Export's bigger, a minute behind and Pro only. */
function listRoute(exporting: boolean): MockRoute["handle"] {
  return ({ params, query, principal }) => {
    const m = membership(params.workspaceId!, principal.user.id);
    if (isReply(m)) return m;
    if (!manages(m)) return fail("PERMISSION_DENIED", "permission denied");
    const limited = !isFoundryPro(m.workspaceId);
    if (exporting && limited)
      return proRequired(
        m.workspaceId,
        "Exporting the audit log needs Foundry Pro",
      );
    let q: Query, below: string;
    const pageToken = query.get("pageToken") || "";
    try {
      q = parseQuery(query);
      below = pageToken ? before(pageToken, q) : "";
    } catch (e) {
      if (e instanceof Invalid) return fail("INVALID_ARGUMENT", e.message);
      throw e;
    }
    const size = Number(query.get("pageSize") || 0),
      most = exporting ? 1000 : 100,
      limit = size > 0 ? Math.min(size, most) : exporting ? most : 50;
    const at = Date.now(),
      historyStarts = at - FREE_DAYS * DAY;
    let floor = q.startMs !== undefined ? floorOf(q.startMs) : "",
      upper = below;
    // Free's floor holds on every page, so a token never widens it.
    if (limited && floorOf(historyStarts) > floor)
      floor = floorOf(historyStarts);
    const ceilings = [
      q.endMs !== undefined ? floorOf(q.endMs) : "",
      exporting ? floorOf(at - EXPORT_LAG_MS) : "",
    ];
    for (const c of ceilings) if (c && (!upper || c < upper)) upper = c;
    const page = readPage(
      logs.get(m.workspaceId) ?? [],
      q,
      upper,
      floor,
      limit,
    );
    if (exporting && !pageToken)
      recordChange(m.workspaceId, principal.user.id, {
        action: "audit_log_exported",
        resourceType: "workspace",
        resourceId: m.workspaceId,
        fields: Object.fromEntries(
          [
            ["area", query.get("area")],
            ["action", query.get("action")],
            ["actor_kind", query.get("actorKind")],
            ["source", query.get("source")],
            ["resource_type", query.get("resourceType")],
            ["start_time", q.startMs !== undefined ? rfc3339(q.startMs) : ""],
            ["end_time", q.endMs !== undefined ? rfc3339(q.endMs) : ""],
          ].filter(([, v]) => v && !v.endsWith("_UNSPECIFIED")) as [
            string,
            string,
          ][],
        ),
      });
    return ok({
      events: page.events.map(eventOut),
      ...(page.next ? { nextPageToken: token(page.next, q) } : {}),
      ...(page.scannedTo ? { scannedTo: isoOf(timeOf(page.scannedTo)) } : {}),
      ...(limited ? { historyStartsAt: isoOf(historyStarts) } : {}),
    } satisfies ListFoundryAuditEventsResponse);
  };
}

const W = "/v1/workspaces/{workspaceId}/foundry";
export const auditRoutes: MockRoute[] = [
  { method: "GET", path: `${W}/audit-events`, handle: listRoute(false) },
  { method: "GET", path: `${W}/audit-events:export`, handle: listRoute(true) },
];

// ---------------------------------------------------------------- live changes

/** A oneof's set member, by its proto name, from its JSON object. */
const oneofCase = (o: unknown, members?: string[]) => {
  const k = Object.keys((o ?? {}) as object).find(
    (k) => !members || members.includes(k),
  );
  return k ? k.replace(/[A-Z]/g, (c) => `_${c.toLowerCase()}`) : undefined;
};
/** A plan's revision as a kept field: proto3 leaves 0 unset, so it drops. */
const revisionOf = (revision: unknown) =>
  typeof revision === "number" && revision !== 0 ? String(revision) : undefined;
/** Drops the fields a change left unset. */
const kept = (fields: Record<string, string | undefined>) =>
  Object.fromEntries(
    Object.entries(fields).filter(([, v]) => v !== undefined && v !== ""),
  ) as Record<string, string>;

/**
 * The changes the mock records as they happen, as the backend's catalog
 * records them (backend/server/api/audit_catalog.go): by route, what to read before
 * the call (a deleted thing's name) and what to record from its answer.
 */
const RECORDED: Record<
  string,
  (req: MockRequest) => (body: any) => Omit<Change, "actor">
> = {
  [`POST ${W}/connectors`]: (req) => (body) => ({
    action: "connector_created",
    resourceType: "connector",
    resourceId: body.connector.id,
    resourceName: body.connector.name,
    fields: kept({ "config.kind": oneofCase(req.body?.config) }),
  }),
  [`DELETE ${W}/connectors/{id}`]: (req) => {
    const name = connectionName(req.params.id!);
    return () => ({
      action: "connector_deleted",
      resourceType: "connector",
      resourceId: req.params.id!,
      resourceName: name,
    });
  },
  [`POST ${W}/documents/{id}:deep-read`]: (req) => (body) => ({
    action: "document_deep_read_started",
    resourceType: "document",
    resourceId: req.params.id!,
    resourceName: body.document?.name,
    fields: kept({ "document.set_id": body.document?.setId }),
  }),
  [`POST ${W}/access/teams`]: (req) => (body) => ({
    action: "team_created",
    resourceType: "team",
    resourceId: body.team.id,
    resourceName: body.team.name,
    count: (req.body?.memberUserIds ?? []).length,
  }),
  [`PUT ${W}/access/grants`]: (req) => () => ({
    action: "access_grants_set",
    resourceType: "principal",
    resourceId: req.body.principal.id,
    fields: kept({
      "principal.kind": req.body.principal.kind,
      workflows:
        typeof req.body.workflows === "boolean"
          ? String(req.body.workflows)
          : undefined,
      sync_status:
        typeof req.body.syncStatus === "boolean"
          ? String(req.body.syncStatus)
          : undefined,
      "ontology_limit.limit": Object.keys(req.body.ontologyLimit ?? {})[0],
    }),
    count: (req.body.targets ?? []).length,
    // That it set them, never the subgraphs' names or the ontologies.
    changed: [
      ...(req.body.subgraphGrants ? ["subgraph_grants"] : []),
      ...(req.body.ontologyLimit ? ["ontology_limit"] : []),
    ],
  }),
  [`POST ${W}/dashboards/{id}:publish`]: (req) => {
    const name = storedDashboard(req.params.workspaceId!, req.params.id!)?.name;
    return () => ({
      action: "dashboard_published",
      resourceType: "dashboard",
      resourceId: req.params.id!,
      resourceName: name,
      fields: kept({
        expiry: req.body?.expiry?.endsWith("_UNSPECIFIED")
          ? undefined
          : req.body?.expiry,
      }),
    });
  },
  [`POST ${W}/dashboards/{id}:unpublish`]: (req) => {
    const name = storedDashboard(req.params.workspaceId!, req.params.id!)?.name;
    return () => ({
      action: "dashboard_unpublished",
      resourceType: "dashboard",
      resourceId: req.params.id!,
      resourceName: name,
    });
  },
  [`POST /v1/workspaces/{workspaceId}/members:invite`]: (req) => () => {
    const email = String(req.body?.email ?? "")
      .trim()
      .toLowerCase();
    return {
      action: "member_invited",
      resourceType: "invitation",
      resourceId:
        invitations.find(
          (i) => i.workspaceId === req.params.workspaceId && i.email === email,
        )?.id ?? email,
      resourceName: email,
      fields: kept({ role: req.body?.role }),
    };
  },
  [`DELETE /v1/workspaces/{workspaceId}/invitations/{invitationId}`]: (req) => {
    const email = invitations.find(
      (i) =>
        i.workspaceId === req.params.workspaceId &&
        i.id === req.params.invitationId,
    )?.email;
    return () => ({
      action: "invitation_revoked",
      resourceType: "invitation",
      resourceId: req.params.invitationId!,
      resourceName: email,
    });
  },
  [`PATCH /v1/workspaces/{workspaceId}/members/{userId}`]: (req) => () => ({
    action: "member_role_changed",
    resourceType: "member",
    resourceId: req.params.userId!,
    fields: kept({ role: req.body?.role }),
  }),
  [`DELETE /v1/workspaces/{workspaceId}/members/{userId}`]: (req) => () => ({
    action: "member_removed",
    resourceType: "member",
    resourceId: req.params.userId!,
  }),
  [`POST /v1/workspaces/{workspaceId}/service-credentials`]:
    (req) => (body) => ({
      action: "agent_key_created",
      resourceType: "agent_key",
      resourceId: body.credential.id,
      resourceName: body.credential.name,
      count: (req.body?.grants ?? []).length,
    }),
  [`DELETE /v1/workspaces/{workspaceId}/service-credentials/{id}`]: (req) => {
    const name = liveKey(req.params.workspaceId!, req.params.id!)?.name;
    return () => ({
      action: "agent_key_revoked",
      resourceType: "agent_key",
      resourceId: req.params.id!,
      resourceName: name,
    });
  },
  // A person's own Gmail: by its sign-in's id, never its address.
  [`POST ${W}/gmail:finish`]: (req) => () => ({
    action: "gmail_connected",
    resourceType: "gmail_account",
    resourceId: gmailSignInId(req.params.workspaceId!, req.principal.user.id)!,
  }),
  [`DELETE ${W}/gmail`]: (req) => {
    const was = gmailSignInId(req.params.workspaceId!, req.principal.user.id);
    return () => ({
      action: "gmail_disconnected",
      resourceType: "gmail_account",
      resourceId: was!,
    });
  },
  [`POST ${W}/document-sets`]: () => (body) => ({
    action: "document_set_created",
    resourceType: "document_set",
    resourceId: body.set.id,
    resourceName: body.set.name,
  }),
  // Subgraph plans: a person's plan, its edits and its run's actions, and
  // a subgraph's verification. A plan records no name.
  [`POST ${W}/ontologies/{ontologyId}/plans`]: (req) => (body) => ({
    action: "ontology_plan_created",
    resourceType: "ontology_plan",
    resourceId: body.plan.id,
    ontologyId: req.params.ontologyId!,
    count: (req.body?.plan?.entries ?? []).length,
  }),
  [`PATCH ${W}/ontologies/{ontologyId}/plans/{planId}`]: (req) => () => ({
    action: "ontology_plan_updated",
    resourceType: "ontology_plan",
    resourceId: req.params.planId!,
    ontologyId: req.params.ontologyId!,
    fields: kept({ revision: revisionOf(req.body?.revision) }),
    count: (req.body?.plan?.entries ?? []).length,
  }),
  [`POST ${W}/ontologies/{ontologyId}/plans/{planId}:run`]: (req) => () => ({
    action: "ontology_plan_run",
    resourceType: "ontology_plan",
    resourceId: req.params.planId!,
    ontologyId: req.params.ontologyId!,
    fields: kept({
      action: oneofCase(req.body, ["confirm", "continue", "pause", "cancel"]),
      revision: revisionOf(req.body?.revision),
    }),
  }),
  [`POST ${W}/ontologies/{ontologyId}/versions/{versionId}/subgraphs/{name}:verify`]:
    (req) => () => ({
      action: "ontology_subgraph_verified",
      resourceType: "ontology_version",
      resourceId: req.params.versionId!,
      ontologyId: req.params.ontologyId!,
      fields: kept({
        name: req.params.name,
        digest:
          typeof req.body?.digest === "string" ? req.body.digest : undefined,
      }),
    }),
  [`PUT ${W}/ai`]: (req) => () => ({
    action: "ai_settings_updated",
    resourceType: "workspace",
    resourceId: req.params.workspaceId!,
    fields: kept({
      choice: oneofCase(req.body, ["useDefault", "provider"]),
      "provider.kind": oneofCase(req.body?.provider),
    }),
    changed: [
      ...(req.body?.apiKey ? ["api_key"] : []),
      ...(req.body?.models ? ["models"] : []),
    ],
  }),
  [`PUT ${W}/roles`]: (req) => () => ({
    action: "role_permissions_set",
    resourceType: "workspace",
    resourceId: req.params.workspaceId!,
    count: Array.isArray(req.body?.permissions)
      ? req.body.permissions.length
      : 0,
  }),
};

/**
 * `route`, recording its change once it succeeds when RECORDED names it, as
 * the signed-in user from the app.
 */
export function audited(route: MockRoute): MockRoute {
  const record = RECORDED[`${route.method} ${route.path}`];
  if (!record) return route;
  return {
    ...route,
    handle: async (req) => {
      const after = record(req);
      const reply = await route.handle(req);
      if (reply.status === 200)
        recordChange(
          req.params.workspaceId!,
          req.principal.user.id,
          after(reply.body),
        );
      return reply;
    },
  };
}
