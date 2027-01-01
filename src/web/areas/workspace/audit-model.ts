// Settings › Security's audit log's rules, pure (in test:coverage): the filters and
// their URL, the request they make, every action's, area's, source's and
// resource type's words, who an event names, where its resource opens, and
// the CSV and JSONL an export writes. The page is ./audit.tsx; its calls
// are ./audit-api.ts.
import type {
  FoundryAuditAction,
  FoundryAuditActor,
  FoundryAuditActorKind,
  FoundryAuditArea,
  FoundryAuditEvent,
  FoundryAuditResourceType,
  FoundryAuditSource,
  FoundryAuditWorker,
  ListFoundryAuditEventsQuery,
} from "../../../shared/wfe";
import { calendarDate } from "../../kit/util";
import { paths } from "../../paths";

/**
 * Free text is sent from this many characters, and cut at MAX_QUERY:
 * characters as the WFE counts them, code points, so an emoji is one.
 */
export const MIN_QUERY = 2;
export const MAX_QUERY = 100;

/**
 * `text` cut at MAX_QUERY characters, never splitting one.
 *
 * @example
 * clipQuery("\u{1F525}".repeat(120)).length; // 200: 100 characters of two UTF-16 units
 */
export const clipQuery = (text: string) =>
  [...text].slice(0, MAX_QUERY).join("");

/** Whether `text`, trimmed, is long enough to search. */
const searchable = (text: string) => [...text.trim()].length >= MIN_QUERY;
/** The most actor ids a search names (the WFE's cap). */
export const MAX_QUERY_ACTORS = 50;
/** A page of the log, and of an export (the WFE's caps). */
export const PAGE_SIZE = 50;
export const EXPORT_PAGE_SIZE = 1000;
/** The most events one export downloads: past it, narrower dates. */
export const EXPORT_MAX = 100_000;

type Known<V extends string> = Exclude<V, `${string}_UNSPECIFIED`>;
export type AuditActorKind = Known<FoundryAuditActorKind>;
export type AuditResourceType = Known<FoundryAuditResourceType>;

/**
 * The page's filters, each one value, as its URL keeps them. An actor
 * filter names one actor (a system worker by its key); a resource filter a
 * type, and maybe one resource of it. `from` and `to` are calendar days
 * (YYYY-MM-DD), both included.
 */
export type AuditFilters = {
  // As typed; sent once it is MIN_QUERY characters or more.
  q: string;
  area?: Known<FoundryAuditArea>;
  action?: Known<FoundryAuditAction>;
  actor?: { kind: AuditActorKind; id: string };
  source?: Known<FoundryAuditSource>;
  resource?: { type: AuditResourceType; id?: string };
  from?: string;
  to?: string;
};
export const NO_FILTERS: AuditFilters = { q: "" };

// ---------------------------------------------------------------- Words

export const AREA_LABELS: Record<FoundryAuditArea, string> = {
  FOUNDRY_AUDIT_AREA_UNSPECIFIED: "Other",
  FOUNDRY_AUDIT_AREA_WORKSPACE: "Workspace",
  FOUNDRY_AUDIT_AREA_BILLING: "Billing",
  FOUNDRY_AUDIT_AREA_CONNECTORS: "Connectors",
  FOUNDRY_AUDIT_AREA_DOCUMENTS: "Documents",
  FOUNDRY_AUDIT_AREA_ONTOLOGY: "Ontologies",
  FOUNDRY_AUDIT_AREA_REVIEWS: "Reviews",
  FOUNDRY_AUDIT_AREA_ANALYST: "Analyst",
  FOUNDRY_AUDIT_AREA_FOUNDER: "Founder",
  FOUNDRY_AUDIT_AREA_DASHBOARDS: "Dashboards",
  FOUNDRY_AUDIT_AREA_AUTOMATIONS: "Agents",
  FOUNDRY_AUDIT_AREA_WORKFLOWS: "Use cases",
  FOUNDRY_AUDIT_AREA_ACCESS: "Access",
  FOUNDRY_AUDIT_AREA_SLACK: "Slack",
  FOUNDRY_AUDIT_AREA_SETTINGS: "Settings",
  FOUNDRY_AUDIT_AREA_AUDIT: "Audit log",
  FOUNDRY_AUDIT_AREA_GMAIL: "Gmail",
};

/** How a change reached Foundry, as the Source filter names it. */
export const SOURCE_LABELS: Record<FoundryAuditSource, string> = {
  FOUNDRY_AUDIT_SOURCE_UNSPECIFIED: "Unknown",
  FOUNDRY_AUDIT_SOURCE_APP: "Foundry app",
  FOUNDRY_AUDIT_SOURCE_MCP: "MCP",
  FOUNDRY_AUDIT_SOURCE_FOUNDER: "Founder",
  FOUNDRY_AUDIT_SOURCE_SLACK: "Slack",
  FOUNDRY_AUDIT_SOURCE_API: "API",
  FOUNDRY_AUDIT_SOURCE_AUTOMATION: "Foundry agent",
  FOUNDRY_AUDIT_SOURCE_WORKER: "Foundry worker",
};

export const ACTOR_KIND_LABELS: Record<FoundryAuditActorKind, string> = {
  FOUNDRY_AUDIT_ACTOR_KIND_UNSPECIFIED: "Unknown",
  FOUNDRY_AUDIT_ACTOR_KIND_USER: "Member",
  FOUNDRY_AUDIT_ACTOR_KIND_AGENT_KEY: "Agent key",
  FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION: "Foundry agent",
  FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM: "System",
};

export const RESOURCE_LABELS: Record<FoundryAuditResourceType, string> = {
  FOUNDRY_AUDIT_RESOURCE_TYPE_UNSPECIFIED: "Other",
  FOUNDRY_AUDIT_RESOURCE_TYPE_WORKSPACE: "Workspace",
  FOUNDRY_AUDIT_RESOURCE_TYPE_PROJECT: "Project",
  FOUNDRY_AUDIT_RESOURCE_TYPE_DATABASE: "Database",
  FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR: "Connection",
  FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR_SIGN_IN: "Connection sign-in",
  FOUNDRY_AUDIT_RESOURCE_TYPE_EVENT_SOURCE_TOKEN: "Send token",
  FOUNDRY_AUDIT_RESOURCE_TYPE_DOCUMENT: "Document",
  FOUNDRY_AUDIT_RESOURCE_TYPE_DOCUMENT_SET: "Document set",
  FOUNDRY_AUDIT_RESOURCE_TYPE_DATA_LAYOUT: "Data layout",
  FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY: "Ontology",
  FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_VERSION: "Ontology version",
  FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_GENERATION: "Generation",
  FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD: "Load",
  FOUNDRY_AUDIT_RESOURCE_TYPE_REVIEW: "Review",
  FOUNDRY_AUDIT_RESOURCE_TYPE_REVIEW_DECISION: "Review decision",
  FOUNDRY_AUDIT_RESOURCE_TYPE_REVIEW_LABEL: "Review label",
  FOUNDRY_AUDIT_RESOURCE_TYPE_HEAL_FINDING: "Finding",
  FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW: "Use case",
  FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW_RUN: "Use case run",
  FOUNDRY_AUDIT_RESOURCE_TYPE_QUESTION: "Question",
  FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_THREAD: "Founder thread",
  FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_TURN: "Founder turn",
  FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_ACTION: "Founder action",
  FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_HOST: "Founder helper",
  FOUNDRY_AUDIT_RESOURCE_TYPE_DASHBOARD: "Dashboard",
  FOUNDRY_AUDIT_RESOURCE_TYPE_AUTOMATION: "Foundry agent",
  FOUNDRY_AUDIT_RESOURCE_TYPE_PRINCIPAL: "Grantee",
  FOUNDRY_AUDIT_RESOURCE_TYPE_MEMBER: "Member",
  FOUNDRY_AUDIT_RESOURCE_TYPE_TEAM: "Team",
  FOUNDRY_AUDIT_RESOURCE_TYPE_INVITATION: "Invitation",
  FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_KEY: "Agent key",
  FOUNDRY_AUDIT_RESOURCE_TYPE_SLACK_INSTALL: "Slack",
  FOUNDRY_AUDIT_RESOURCE_TYPE_SLACK_LINK: "Slack account",
  FOUNDRY_AUDIT_RESOURCE_TYPE_RELAY: "Slack relay",
  FOUNDRY_AUDIT_RESOURCE_TYPE_RELAY_LINK: "Local install’s Slack link",
  FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_PLAN: "Subgraph plan",
  FOUNDRY_AUDIT_RESOURCE_TYPE_GMAIL_ACCOUNT: "Gmail sign-in",
};

/** A system actor's worker; a key this release doesn't know shows as itself. */
export const WORKER_LABELS: Record<FoundryAuditWorker, string> = {
  scheduler: "Scheduler",
  accounts: "Accounts",
  graph: "Graph",
  ontology: "Ontology",
  automations: "Agents",
  slack: "Slack",
  agent_hosts: "Founder helpers",
};

/**
 * Every action's words and area: the backend's English labels
 * (backend/workspace/audit/action.go, which free-text search matches, so a word seen
 * here finds its events), exactly as contract/audit-actions.json has them,
 * in its order.
 * UNSPECIFIED is a newer backend's action: its event still shows.
 */
export const ACTION_LABELS: Record<
  FoundryAuditAction,
  { label: string; area: FoundryAuditArea }
> = {
  FOUNDRY_AUDIT_ACTION_UNSPECIFIED: {
    label: "Unknown action",
    area: "FOUNDRY_AUDIT_AREA_UNSPECIFIED",
  },
  FOUNDRY_AUDIT_ACTION_PLAN_CHECKOUT_STARTED: {
    label: "Started a plan checkout",
    area: "FOUNDRY_AUDIT_AREA_BILLING",
  },
  FOUNDRY_AUDIT_ACTION_PLAN_CANCELLED: {
    label: "Cancelled the plan",
    area: "FOUNDRY_AUDIT_AREA_BILLING",
  },
  FOUNDRY_AUDIT_ACTION_PLAN_RESUMED: {
    label: "Resumed the plan",
    area: "FOUNDRY_AUDIT_AREA_BILLING",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED: {
    label: "Created a connection",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_UPDATED: {
    label: "Updated a connection",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_DELETED: {
    label: "Deleted a connection",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNC_STARTED: {
    label: "Started a sync",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_SIGN_IN_STARTED: {
    label: "Started a connection sign-in",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_SIGN_IN_AUTHORIZED: {
    label: "Authorized a connection sign-in",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_SIGN_IN_FINISHED: {
    label: "Finished a connection sign-in",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_EVENT_SOURCE_TOKEN_CREATED: {
    label: "Created an API source send token",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_EVENT_SOURCE_TOKEN_REVOKED: {
    label: "Revoked an API source send token",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_UPLOAD_STARTED: {
    label: "Started a document upload",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_RENAMED: {
    label: "Renamed a document",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_DELETED: {
    label: "Deleted a document",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_UPLOADED: {
    label: "Uploaded a document",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_MOVED: {
    label: "Moved a document",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_SET_CREATED: {
    label: "Created a document set",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_SET_UPDATED: {
    label: "Updated a document set",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_SET_DELETED: {
    label: "Deleted a document set",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_DATA_LAYOUT_UPDATED: {
    label: "Rearranged the Data explorer",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_CREATED: {
    label: "Created an ontology",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_DELETED: {
    label: "Deleted an ontology",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_UPDATED: {
    label: "Updated an ontology",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_VERSION_CREATED: {
    label: "Created an ontology version",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_VERSION_MADE_CURRENT: {
    label: "Made an ontology version current",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_REVISION_STARTED: {
    label: "Started a revision",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_GENERATION_STARTED: {
    label: "Started a generation",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_GENERATION_ANSWERED: {
    label: "Answered a generation’s questions",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_GENERATION_CANCELLED: {
    label: "Cancelled a generation",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_REVIEW_SETTLED: {
    label: "Settled a review",
    area: "FOUNDRY_AUDIT_AREA_REVIEWS",
  },
  FOUNDRY_AUDIT_ACTION_REVIEWS_SETTLED: {
    label: "Settled reviews",
    area: "FOUNDRY_AUDIT_AREA_REVIEWS",
  },
  FOUNDRY_AUDIT_ACTION_REVIEW_DECISION_DELETED: {
    label: "Removed a review decision",
    area: "FOUNDRY_AUDIT_AREA_REVIEWS",
  },
  FOUNDRY_AUDIT_ACTION_REVIEW_LABEL_SAVED: {
    label: "Labelled a review",
    area: "FOUNDRY_AUDIT_AREA_REVIEWS",
  },
  FOUNDRY_AUDIT_ACTION_REVIEW_SPOT_CHECKS_DRAWN: {
    label: "Drew spot checks",
    area: "FOUNDRY_AUDIT_AREA_REVIEWS",
  },
  FOUNDRY_AUDIT_ACTION_HEAL_FINDING_DISMISSED: {
    label: "Dismissed a finding",
    area: "FOUNDRY_AUDIT_AREA_REVIEWS",
  },
  FOUNDRY_AUDIT_ACTION_WORKFLOW_CREATED: {
    label: "Created a use case",
    area: "FOUNDRY_AUDIT_AREA_WORKFLOWS",
  },
  FOUNDRY_AUDIT_ACTION_WORKFLOW_DELETED: {
    label: "Deleted a use case",
    area: "FOUNDRY_AUDIT_AREA_WORKFLOWS",
  },
  FOUNDRY_AUDIT_ACTION_WORKFLOW_RUN_STARTED: {
    label: "Started a use case run",
    area: "FOUNDRY_AUDIT_AREA_WORKFLOWS",
  },
  FOUNDRY_AUDIT_ACTION_WORKFLOW_RUN_FINISHED: {
    label: "Finished a use case run",
    area: "FOUNDRY_AUDIT_AREA_WORKFLOWS",
  },
  FOUNDRY_AUDIT_ACTION_WORKFLOW_RUN_ASSESSED: {
    label: "Assessed a use case run",
    area: "FOUNDRY_AUDIT_AREA_WORKFLOWS",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_STARTED: {
    label: "Started a load",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_MADE_CURRENT: {
    label: "Made a load current",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_DELETED: {
    label: "Deleted a load",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_CANCELLED: {
    label: "Cancelled a load",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_ENRICHMENT_STOPPED: {
    label: "Stopped a load’s People enrichment",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_QUESTION_ASKED: {
    label: "Asked a question",
    area: "FOUNDRY_AUDIT_AREA_ANALYST",
  },
  FOUNDRY_AUDIT_ACTION_QUESTION_CANCELLED: {
    label: "Cancelled a question",
    area: "FOUNDRY_AUDIT_AREA_ANALYST",
  },
  FOUNDRY_AUDIT_ACTION_QUESTION_RATED: {
    label: "Rated an answer",
    area: "FOUNDRY_AUDIT_AREA_ANALYST",
  },
  FOUNDRY_AUDIT_ACTION_FOUNDER_MESSAGE_SENT: {
    label: "Sent Founder a message",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_FOUNDER_THREAD_DELETED: {
    label: "Deleted a Founder thread",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_FOUNDER_TURN_CANCELLED: {
    label: "Cancelled a Founder turn",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_FOUNDER_TURN_EDITED: {
    label: "Edited a Founder turn",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_FOUNDER_ACTION_EXECUTED: {
    label: "Ran a Founder action",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_FOUNDER_ACTION_REFRESHED: {
    label: "Refreshed a Founder action",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_FOUNDER_ACTION_DISMISSED: {
    label: "Dismissed a Founder action",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_FOUNDER_RUNTIME_UPDATED: {
    label: "Changed where Founder runs",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_AGENT_HOST_PAIRING_CREATED: {
    label: "Started pairing a Founder helper",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_AGENT_HOST_REVOKED: {
    label: "Revoked a Founder helper",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_DASHBOARD_CREATED: {
    label: "Created a dashboard",
    area: "FOUNDRY_AUDIT_AREA_DASHBOARDS",
  },
  FOUNDRY_AUDIT_ACTION_DASHBOARD_UPDATED: {
    label: "Updated a dashboard",
    area: "FOUNDRY_AUDIT_AREA_DASHBOARDS",
  },
  FOUNDRY_AUDIT_ACTION_DASHBOARD_DELETED: {
    label: "Deleted a dashboard",
    area: "FOUNDRY_AUDIT_AREA_DASHBOARDS",
  },
  FOUNDRY_AUDIT_ACTION_DASHBOARD_PINNED: {
    label: "Pinned or unpinned a dashboard",
    area: "FOUNDRY_AUDIT_AREA_DASHBOARDS",
  },
  FOUNDRY_AUDIT_ACTION_DASHBOARD_VISUAL_ADDED: {
    label: "Added an answer’s visual to a dashboard",
    area: "FOUNDRY_AUDIT_AREA_DASHBOARDS",
  },
  FOUNDRY_AUDIT_ACTION_DASHBOARD_PUBLISHED: {
    label: "Published a dashboard link",
    area: "FOUNDRY_AUDIT_AREA_DASHBOARDS",
  },
  FOUNDRY_AUDIT_ACTION_DASHBOARD_UNPUBLISHED: {
    label: "Unpublished a dashboard link",
    area: "FOUNDRY_AUDIT_AREA_DASHBOARDS",
  },
  FOUNDRY_AUDIT_ACTION_PUBLIC_LINKS_UPDATED: {
    label: "Changed public dashboard links",
    area: "FOUNDRY_AUDIT_AREA_SETTINGS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_CREATED: {
    label: "Created an agent",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_UPDATED: {
    label: "Updated an agent",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_DELETED: {
    label: "Deleted an agent",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_APPROVED: {
    label: "Approved an agent",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_PAUSED: {
    label: "Paused an agent",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_RESUMED: {
    label: "Resumed an agent",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_RUN_STARTED: {
    label: "Ran an agent",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_RUN_CANCELLED: {
    label: "Cancelled an agent run",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_ENRICHMENT_UPDATED: {
    label: "Changed People enrichment",
    area: "FOUNDRY_AUDIT_AREA_SETTINGS",
  },
  FOUNDRY_AUDIT_ACTION_AI_SETTINGS_UPDATED: {
    label: "Changed AI models",
    area: "FOUNDRY_AUDIT_AREA_SETTINGS",
  },
  FOUNDRY_AUDIT_ACTION_ANSWER_SETTINGS_UPDATED: {
    label: "Changed how answers read",
    area: "FOUNDRY_AUDIT_AREA_SETTINGS",
  },
  FOUNDRY_AUDIT_ACTION_ACCESS_GRANTS_SET: {
    label: "Changed source grants",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_MEMBER_RESTRICTION_SET: {
    label: "Changed a member’s restriction",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_TEAM_CREATED: {
    label: "Created a team",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_TEAM_UPDATED: {
    label: "Updated a team",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_TEAM_DELETED: {
    label: "Deleted a team",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_INSTALL_STARTED: {
    label: "Started adding Slack",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_INSTALLED: {
    label: "Added Slack",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_DISCONNECTED: {
    label: "Disconnected Slack",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_SETTINGS_UPDATED: {
    label: "Changed Slack settings",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_LINK_CREATED: {
    label: "Linked a Slack account",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_LINK_DELETED: {
    label: "Unlinked a Slack account",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_ACCESS_SET: {
    label: "Changed a Slack account’s access",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_USER_SEARCH_STARTED: {
    label: "Started connecting Slack search",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_USER_SEARCH_CONNECTED: {
    label: "Connected Slack search",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_USER_SEARCH_DISCONNECTED: {
    label: "Disconnected Slack search",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_RELAY_LINK_STARTED: {
    label: "Started linking Slack through Helix",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_RELAY_LINKED: {
    label: "Linked Slack through Helix",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_RELAY_UPDATED: {
    label: "Changed the Slack relay",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_RELAY_UNLINKED: {
    label: "Unlinked the Slack relay",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_RELAY_LINK_AUTHORIZED: {
    label: "Authorized a local install’s Slack link",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_RELAY_LINK_REVOKED: {
    label: "Revoked a local install’s Slack link",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_AUDIT_LOG_EXPORTED: {
    label: "Exported the audit log",
    area: "FOUNDRY_AUDIT_AREA_AUDIT",
  },
  FOUNDRY_AUDIT_ACTION_WORKSPACE_CREATED: {
    label: "Created a workspace",
    area: "FOUNDRY_AUDIT_AREA_WORKSPACE",
  },
  FOUNDRY_AUDIT_ACTION_PROJECT_CREATED: {
    label: "Created a project",
    area: "FOUNDRY_AUDIT_AREA_WORKSPACE",
  },
  FOUNDRY_AUDIT_ACTION_DATABASE_CREATED: {
    label: "Created a database",
    area: "FOUNDRY_AUDIT_AREA_WORKSPACE",
  },
  FOUNDRY_AUDIT_ACTION_AGENT_KEY_CREATED: {
    label: "Created an agent key",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_AGENT_KEY_REVOKED: {
    label: "Revoked an agent key",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_MEMBER_INVITED: {
    label: "Invited a member",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_INVITATION_REVOKED: {
    label: "Revoked an invitation",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_MEMBER_REMOVED: {
    label: "Removed a member",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_MEMBER_ROLE_CHANGED: {
    label: "Changed a member’s role",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNCS_SCHEDULED: {
    label: "Scheduled syncs",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_ACCOUNT_BROKEN: {
    label: "Lost a connection’s sign-in",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_REFRESH_QUEUED: {
    label: "Queued a refresh",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_ENDED: {
    label: "A load ended",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_GENERATION_ENDED: {
    label: "A generation ended",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_RETENTION_DELETED: {
    label: "Let an old load go",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATION_RUN_TRIGGERED: {
    label: "Triggered an agent run",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_AUTOMATIONS_PAUSED_OWNER_LEFT: {
    label: "Paused agents whose owner left",
    area: "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
  },
  FOUNDRY_AUDIT_ACTION_SLACK_UNINSTALLED: {
    label: "Slack was uninstalled",
    area: "FOUNDRY_AUDIT_AREA_SLACK",
  },
  FOUNDRY_AUDIT_ACTION_AGENT_HOST_PAIRED: {
    label: "Paired a Founder helper",
    area: "FOUNDRY_AUDIT_AREA_FOUNDER",
  },
  FOUNDRY_AUDIT_ACTION_AGENT_KEY_UPDATED: {
    label: "Updated an agent key",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_ROLE_PERMISSIONS_SET: {
    label: "Changed what roles can do",
    area: "FOUNDRY_AUDIT_AREA_ACCESS",
  },
  FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNC_CANCELLED: {
    label: "Cancelled a sync",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
  },
  FOUNDRY_AUDIT_ACTION_DOCUMENT_DEEP_READ_STARTED: {
    label: "Read a PDF with AI",
    area: "FOUNDRY_AUDIT_AREA_DOCUMENTS",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_CREATED: {
    label: "Created a subgraph plan",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_UPDATED: {
    label: "Edited a subgraph plan",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_RUN: {
    label: "Confirmed, continued, paused or cancelled a subgraph plan",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_ONTOLOGY_SUBGRAPH_VERIFIED: {
    label: "Verified a subgraph",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_RELOADED: {
    label: "Reloaded subgraphs of a load",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_LOAD_RETRIED: {
    label: "Continued a load",
    area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
  },
  FOUNDRY_AUDIT_ACTION_GMAIL_CONNECT_STARTED: {
    label: "Started connecting Gmail",
    area: "FOUNDRY_AUDIT_AREA_GMAIL",
  },
  FOUNDRY_AUDIT_ACTION_GMAIL_CONNECTED: {
    label: "Connected Gmail",
    area: "FOUNDRY_AUDIT_AREA_GMAIL",
  },
  FOUNDRY_AUDIT_ACTION_GMAIL_DISCONNECTED: {
    label: "Disconnected Gmail",
    area: "FOUNDRY_AUDIT_AREA_GMAIL",
  },
  FOUNDRY_AUDIT_ACTION_GMAIL_SEND_PRESSED: {
    label: "Pressed Send on an email Founder drafted",
    area: "FOUNDRY_AUDIT_AREA_GMAIL",
  },
};

// ---------------------------------------------------------------- Keys

// A value's key is its proto name after the set's prefix, in lower case:
// what the backend stores and contract/audit-actions.json lists.
const PREFIX = {
  action: "FOUNDRY_AUDIT_ACTION_",
  area: "FOUNDRY_AUDIT_AREA_",
  kind: "FOUNDRY_AUDIT_ACTOR_KIND_",
  source: "FOUNDRY_AUDIT_SOURCE_",
  resource: "FOUNDRY_AUDIT_RESOURCE_TYPE_",
} as const;
type KeyedSet = keyof typeof PREFIX;

/**
 * A value's stored key; "unknown" for UNSPECIFIED or none.
 *
 * @example
 * auditKey("action", "FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED"); // "connector_created"
 * auditKey("area", undefined); // "unknown"
 */
export function auditKey(set: KeyedSet, value: string | undefined): string {
  const key = value?.startsWith(PREFIX[set])
    ? value.slice(PREFIX[set].length).toLowerCase()
    : "";
  return key && key !== "unspecified" ? key : "unknown";
}

// The value a key names in `labels`, never UNSPECIFIED; undefined for a key
// the set doesn't have.
function fromKey<V extends string>(
  labels: Record<V, unknown>,
  set: KeyedSet,
  key: string | null | undefined,
): Known<V> | undefined {
  if (!key || !/^[a-z][a-z_]*$/.test(key) || key === "unspecified") return;
  const value = PREFIX[set] + key.toUpperCase();
  return Object.hasOwn(labels, value) ? (value as Known<V>) : undefined;
}

// Every value of a set but UNSPECIFIED, in its Record's order.
const known = <V extends string>(labels: Record<V, unknown>) =>
  (Object.keys(labels) as V[]).filter(
    (v): v is Known<V> => !v.endsWith("_UNSPECIFIED"),
  );
export const AREAS = known(AREA_LABELS);
export const ACTIONS = known(ACTION_LABELS);
export const SOURCES = known(SOURCE_LABELS);
export const RESOURCE_TYPES = known(RESOURCE_LABELS);
export const WORKERS = Object.keys(WORKER_LABELS) as FoundryAuditWorker[];

// ---------------------------------------------------------------- URL

const DAY = /^(\d{4})-(\d{2})-(\d{2})$/;
// A calendar day's local midnight, `plus` days later; undefined for text
// that isn't a real day (2026-02-30).
function dayStart(day: string, plus = 0): Date | undefined {
  const m = DAY.exec(day);
  if (!m) return;
  const [y, mo, d] = [Number(m[1]), Number(m[2]), Number(m[3])];
  const at = calendarDate(y, mo, d);
  if (at.getFullYear() !== y || at.getMonth() !== mo - 1 || at.getDate() !== d)
    return;
  return plus ? calendarDate(y, mo, d + plus) : at;
}

// "<key>:<id>", split at its first colon; the id is never empty.
function keyed(value: string | null): [string, string | undefined] {
  const at = value?.indexOf(":") ?? -1;
  return at < 0
    ? [value || "", undefined]
    : [value!.slice(0, at), value!.slice(at + 1) || undefined];
}

/**
 * The filters a URL names (`?q=&area=&action=&actor=user:<id>&source=
 * &resource=connector:<id>&from=YYYY-MM-DD&to=YYYY-MM-DD`): values a key
 * of its set doesn't name, an actor without an id and days that aren't
 * are left out.
 *
 * @example
 * readFilters(new URLSearchParams("area=connectors&actor=user:u_1"));
 * // { q: "", area: "FOUNDRY_AUDIT_AREA_CONNECTORS", actor: { kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER", id: "u_1" } }
 */
export function readFilters(params: URLSearchParams): AuditFilters {
  const [kindKey, actorId] = keyed(params.get("actor")),
    kind = fromKey(ACTOR_KIND_LABELS, "kind", kindKey);
  const [typeKey, resourceId] = keyed(params.get("resource")),
    type = fromKey(RESOURCE_LABELS, "resource", typeKey);
  const area = fromKey(AREA_LABELS, "area", params.get("area")),
    action = fromKey(ACTION_LABELS, "action", params.get("action")),
    source = fromKey(SOURCE_LABELS, "source", params.get("source")),
    from = params.get("from") || "",
    to = params.get("to") || "";
  return {
    q: clipQuery(params.get("q") || ""),
    ...(area && { area }),
    ...(action && { action }),
    ...(kind && actorId && { actor: { kind, id: actorId } }),
    ...(source && { source }),
    ...(type && {
      resource: { type, ...(resourceId && { id: resourceId }) },
    }),
    ...(dayStart(from) && { from }),
    ...(dayStart(to) && { to }),
  };
}

/** The URL's parameters for `f`, readFilters' inverse; unset ones left out. */
export function writeFilters(f: AuditFilters): URLSearchParams {
  const p = new URLSearchParams();
  if (f.q) p.set("q", f.q);
  if (f.area) p.set("area", auditKey("area", f.area));
  if (f.action) p.set("action", auditKey("action", f.action));
  if (f.actor)
    p.set("actor", `${auditKey("kind", f.actor.kind)}:${f.actor.id}`);
  if (f.source) p.set("source", auditKey("source", f.source));
  if (f.resource)
    p.set(
      "resource",
      auditKey("resource", f.resource.type) +
        (f.resource.id ? ":" + f.resource.id : ""),
    );
  if (f.from) p.set("from", f.from);
  if (f.to) p.set("to", f.to);
  return p;
}

/**
 * `f` with one of its URL parameters set to a filter's choice ("" clears
 * it), read back as readFilters reads a URL: a resource type chosen drops
 * the one resource.
 *
 * @example
 * withParam({ q: "" }, "source", "mcp"); // { q: "", source: "FOUNDRY_AUDIT_SOURCE_MCP" }
 */
export function withParam(
  f: AuditFilters,
  key: "action" | "actor" | "source" | "resource",
  value: string,
): AuditFilters {
  const p = writeFilters(f);
  if (value) p.set(key, value);
  else p.delete(key);
  return readFilters(p);
}

/** Whether any filter is set: Clear is offered then. */
export const filtering = (f: AuditFilters) =>
  !!f.q.trim() || writeFilters({ ...f, q: "" }).size > 0;

// The days in order: a later From than To reads as the other way round.
const span = (f: AuditFilters) =>
  f.from && f.to && f.from > f.to
    ? { from: f.to, to: f.from }
    : { from: f.from, to: f.to };

/**
 * The List and Export request for `f` (without paging): days from local
 * midnight of From to the midnight after To; text, with the actors whose
 * names match it, once it is MIN_QUERY characters.
 *
 * @example
 * listQuery({ q: "acme", area: "FOUNDRY_AUDIT_AREA_CONNECTORS" }, ["u_1"]);
 * // { area: "FOUNDRY_AUDIT_AREA_CONNECTORS", query: "acme", queryActorIds: ["u_1"] }
 */
export function listQuery(
  f: AuditFilters,
  actorIds: readonly string[],
): ListFoundryAuditEventsQuery {
  const q = clipQuery(f.q.trim()),
    { from, to } = span(f),
    start = from && dayStart(from),
    end = to && dayStart(to, 1),
    ids = actorIds.slice(0, MAX_QUERY_ACTORS);
  return {
    ...(f.actor && { actorKind: f.actor.kind, actorId: f.actor.id }),
    ...(f.source && { source: f.source }),
    ...(f.area && { area: f.area }),
    ...(f.action && { action: f.action }),
    ...(f.resource && {
      resourceType: f.resource.type,
      ...(f.resource.id && { resourceId: f.resource.id }),
    }),
    ...(start && { startTime: start.toISOString() }),
    ...(end && { endTime: end.toISOString() }),
    ...(searchable(q) && {
      query: q,
      ...(ids.length && { queryActorIds: ids }),
    }),
  };
}

/**
 * A request's query string: one parameter per field, a list's repeated
 * (`queryActorIds=a&queryActorIds=b`), empty ones left out.
 *
 * @example
 * auditSearch({ pageSize: 50, queryActorIds: ["a", "b"] }); // "pageSize=50&queryActorIds=a&queryActorIds=b"
 */
export function auditSearch(query: ListFoundryAuditEventsQuery): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(query))
    for (const one of Array.isArray(v) ? v : [v])
      if (one !== undefined && one !== "") p.append(k, String(one));
  return p.toString();
}

// ---------------------------------------------------------------- Names

/**
 * What the page knows the workspace's actors by: its members (with their
 * emails, which search matches but never sends), agent keys and
 * automations. Foundry keeps people by id only.
 */
export type AuditNames = {
  people: ReadonlyMap<string, { name: string; email?: string }>;
  keys: ReadonlyMap<string, string>;
  automations: ReadonlyMap<string, string>;
};
export const NO_NAMES: AuditNames = {
  people: new Map(),
  keys: new Map(),
  automations: new Map(),
};

/** An id short enough for a line: its first 8 characters. */
export const shortId = (id: string) =>
  id.length > 10 ? id.slice(0, 8) + "…" : id;

const personName = (names: AuditNames, id: string) => {
  const p = names.people.get(id);
  return p?.name || p?.email || `Former member (${shortId(id)})`;
};
/** A system worker's words; a newer backend's worker shows as its key. */
export const workerLabel = (key: string) =>
  WORKER_LABELS[key as FoundryAuditWorker] ?? key;

// How a person's or key's change reached Foundry, where it wasn't the app.
const VIA: Partial<Record<FoundryAuditSource, string>> = {
  FOUNDRY_AUDIT_SOURCE_MCP: "via MCP",
  FOUNDRY_AUDIT_SOURCE_FOUNDER: "via Founder",
  FOUNDRY_AUDIT_SOURCE_SLACK: "via Slack",
  FOUNDRY_AUDIT_SOURCE_API: "via API",
};

/** Who an event names, and a line under it: how, or for whom. */
export type ActorDisplay = { name: string; detail?: string };

/**
 * An event's actor in words: a member or key by the name the page knows
 * (a former one by its id), an automation with its owner, a worker as
 * System.
 *
 * @example
 * actorDisplay({ kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER", id: "u_9", source: "FOUNDRY_AUDIT_SOURCE_FOUNDER" }, NO_NAMES);
 * // { name: "Former member (u_9)", detail: "via Founder" }
 */
export function actorDisplay(
  actor: FoundryAuditActor | undefined,
  names: AuditNames,
): ActorDisplay {
  const id = actor?.id || "",
    via = VIA[actor?.source || "FOUNDRY_AUDIT_SOURCE_UNSPECIFIED"],
    owner = actor?.onBehalfOfUserId;
  switch (actor?.kind) {
    case "FOUNDRY_AUDIT_ACTOR_KIND_USER":
      return { name: personName(names, id), ...(via && { detail: via }) };
    case "FOUNDRY_AUDIT_ACTOR_KIND_AGENT_KEY":
      return {
        name: names.keys.get(id) || `Deleted agent key (${shortId(id)})`,
        detail: via ? `Agent key ${via}` : "Agent key",
      };
    case "FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION":
      return {
        name:
          names.automations.get(id) || `Deleted Foundry agent (${shortId(id)})`,
        detail: owner
          ? `Foundry agent for ${personName(names, owner)}`
          : "Foundry agent",
      };
    case "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM":
      return {
        name: `System · ${workerLabel(id)}`,
        ...(owner && { detail: `For ${personName(names, owner)}` }),
      };
    case "FOUNDRY_AUDIT_ACTOR_KIND_UNSPECIFIED":
    case undefined:
      return { name: id ? `Unknown actor (${shortId(id)})` : "Unknown actor" };
  }
}

/**
 * The actors whose names (or members' emails) contain the text, ignoring
 * case: what search sends as queryActorIds, as Foundry can't match names it
 * doesn't keep. System workers come first, by the words the grid shows them
 * with ("System · Founder helpers"), so people can't crowd them out. At most
 * MAX_QUERY_ACTORS are sent (the WFE's cap): `more` says others matched,
 * whose changes the search leaves out. None under MIN_QUERY.
 *
 * @example
 * queryActorIds("ada", { ...NO_NAMES, people: new Map([["u_1", { name: "Ada Lovelace" }]]) });
 * // { ids: ["u_1"], more: false }
 */
export function queryActorIds(
  text: string,
  names: AuditNames,
): { ids: string[]; more: boolean } {
  if (!searchable(text)) return { ids: [], more: false };
  const q = text.trim().toLowerCase();
  const has = (s: string | undefined) => !!s && s.toLowerCase().includes(q);
  const all = [
    ...new Set([
      ...WORKERS.filter((w) => has(`System · ${WORKER_LABELS[w]}`)),
      ...[...names.people]
        .filter(([, p]) => has(p.name) || has(p.email))
        .map(([id]) => id),
      ...[...names.keys].filter(([, n]) => has(n)).map(([id]) => id),
      ...[...names.automations].filter(([, n]) => has(n)).map(([id]) => id),
    ]),
  ];
  return {
    ids: all.slice(0, MAX_QUERY_ACTORS),
    more: all.length > MAX_QUERY_ACTORS,
  };
}

// ---------------------------------------------------------------- Options

/** A filter's choice: its URL value ("" for any) and words. */
export type AuditOption = { value: string; label: string; hint?: string };

/**
 * The Actor filter's choices: anyone, then the members, keys and
 * automations the page knows, then each worker; the chosen actor too when
 * it isn't among them (a former member).
 */
export function actorOptions(
  names: AuditNames,
  chosen?: AuditFilters["actor"],
): AuditOption[] {
  const value = (kind: AuditActorKind, id: string) =>
    `${auditKey("kind", kind)}:${id}`;
  const options: AuditOption[] = [
    ...[...names.people].map(([id, p]) => ({
      value: value("FOUNDRY_AUDIT_ACTOR_KIND_USER", id),
      label: p.name || p.email || id,
      hint: "Member",
    })),
    ...[...names.keys].map(([id, n]) => ({
      value: value("FOUNDRY_AUDIT_ACTOR_KIND_AGENT_KEY", id),
      label: n,
      hint: "Agent key",
    })),
    ...[...names.automations].map(([id, n]) => ({
      value: value("FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION", id),
      label: n,
      hint: "Foundry agent",
    })),
    ...WORKERS.map((w) => ({
      value: value("FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM", w),
      label: `System · ${WORKER_LABELS[w]}`,
      hint: "System",
    })),
  ];
  const current = chosen && value(chosen.kind, chosen.id);
  return [
    { value: "", label: "Anyone" },
    ...(current && !options.some((o) => o.value === current)
      ? [
          {
            value: current,
            label: actorDisplay(chosen, names).name,
            hint: ACTOR_KIND_LABELS[chosen.kind],
          },
        ]
      : []),
    ...options,
  ];
}

/** The Action filter's choices: every action of `area`, or every one, by area. */
export function actionOptions(area?: FoundryAuditArea): AuditOption[] {
  const order = (a: Known<FoundryAuditAction>) =>
    AREAS.indexOf(ACTION_LABELS[a].area as Known<FoundryAuditArea>);
  return [
    { value: "", label: "Any action" },
    ...ACTIONS.filter((a) => !area || ACTION_LABELS[a].area === area)
      .sort((a, b) => order(a) - order(b))
      .map((a) => ({
        value: auditKey("action", a),
        label: ACTION_LABELS[a].label,
        ...(!area && { hint: AREA_LABELS[ACTION_LABELS[a].area] }),
      })),
  ];
}

/** Choosing an area keeps the action only when it is the area's. */
export function withArea(
  f: AuditFilters,
  area: Known<FoundryAuditArea> | undefined,
): AuditFilters {
  const next: AuditFilters = { ...f, area };
  if (!area) delete next.area;
  if (area && f.action && ACTION_LABELS[f.action].area !== area)
    delete next.action;
  return next;
}

// ---------------------------------------------------------------- An event

/** An event's action words. */
export const actionLabel = (e: FoundryAuditEvent) =>
  ACTION_LABELS[e.action || "FOUNDRY_AUDIT_ACTION_UNSPECIFIED"].label;
/**
 * An event's resource by its name, else its short id; a workspace-wide
 * setting's (its id the workspace's) is "This workspace".
 */
export const resourceName = (e: FoundryAuditEvent, workspaceId: string) =>
  e.resource?.name ||
  (e.resource?.id === workspaceId
    ? "This workspace"
    : e.resource?.id
      ? shortId(e.resource.id)
      : "");

/**
 * Where an event's resource opens, where it has a page and the change
 * didn't delete it; undefined otherwise. An ontology's own pages need the
 * event's ontology, a workflow run its workflow (`fields.workflow_id`).
 *
 * @example
 * resourcePath({ id: "e", action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED", resource: { type: "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR", id: "c_1" } });
 * // "/data/connections/c_1"
 */
export function resourcePath(e: FoundryAuditEvent): string | undefined {
  const id = e.resource?.id,
    o = e.resource?.ontologyId,
    workflow = e.fields?.workflow_id;
  if (!id || auditKey("action", e.action).endsWith("_deleted")) return;
  switch (e.resource?.type) {
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR":
      return paths.connection(id);
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_DOCUMENT":
      return paths.dataDocument(id);
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY":
      return paths.ontology(id);
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_VERSION":
      return o ? paths.version(o, id) : undefined;
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_GENERATION":
      return o ? paths.generation(o, id) : undefined;
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD":
      return o ? paths.load(o, id) : undefined;
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW":
      return o ? paths.workflow(o, id) : undefined;
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW_RUN":
      return o && workflow ? paths.workflowRun(o, workflow, id) : undefined;
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_DASHBOARD":
      return paths.dashboard(id);
    case "FOUNDRY_AUDIT_RESOURCE_TYPE_AUTOMATION":
      return paths.automation(id);
    default:
      return undefined;
  }
}

/** The automation run an automation's change was a step of, where it has one. */
export const runPath = (actor: FoundryAuditActor | undefined) =>
  actor?.kind === "FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION" &&
  actor.id &&
  actor.automationRunId
    ? paths.automationRun(actor.id, actor.automationRunId)
    : undefined;

// The words of a changed field the backend names by its request field.
const FIELD_WORDS: Record<string, string> = {
  config: "settings",
  spec_json: "steps",
  member_user_ids: "members",
  api_key: "API key",
};
/** A kept field's or changed field's name in words: `document.set_id` is "document set id". */
export const fieldLabel = (path: string) =>
  FIELD_WORDS[path] ?? path.replace(/[._]+/g, " ");

/**
 * The fields a change set, in words; their values are never kept.
 *
 * @example
 * changedText(["name", "config"]); // "Changed: name, settings; values aren’t kept"
 */
export const changedText = (changed: readonly string[] | undefined) =>
  changed?.length
    ? `Changed: ${changed.map(fieldLabel).join(", ")}; values aren’t kept`
    : "";

// ---------------------------------------------------------------- Export

/** An export's two formats. */
export type ExportFormat = "csv" | "jsonl";

const CSV_HEADER = [
  "time",
  "id",
  "action",
  "action_label",
  "area",
  "actor_kind",
  "actor_id",
  "actor_name",
  "source",
  "on_behalf_of_user_id",
  "automation_run_id",
  "resource_type",
  "resource_id",
  "resource_name",
  "ontology_id",
  "fields",
  "changed",
  "count",
  "ids",
] as const;

/**
 * One CSV cell: text a spreadsheet would run as a formula (starting with
 * = + - @, a tab or a carriage return) gets a leading quote mark, and a
 * cell with a comma, quote or line break is quoted.
 *
 * @example
 * csvCell("=SUM(A1)"); // "'=SUM(A1)"
 * csvCell('a "b", c'); // '"a ""b"", c"'
 */
export function csvCell(value: string): string {
  const safe = /^[=+\-@\t\r]/.test(value) ? "'" + value : value;
  return /[",\r\n]/.test(safe) ? `"${safe.replaceAll('"', '""')}"` : safe;
}

/** The events as CSV (RFC 4180, CRLF), a header first, with actors' names. */
export function toCsv(
  events: readonly FoundryAuditEvent[],
  names: AuditNames,
): string {
  const row = (e: FoundryAuditEvent): string[] => [
    e.time || "",
    e.id,
    auditKey("action", e.action),
    actionLabel(e),
    auditKey("area", e.area),
    auditKey("kind", e.actor?.kind),
    e.actor?.id || "",
    actorDisplay(e.actor, names).name,
    auditKey("source", e.actor?.source),
    e.actor?.onBehalfOfUserId || "",
    e.actor?.automationRunId || "",
    auditKey("resource", e.resource?.type),
    e.resource?.id || "",
    e.resource?.name || "",
    e.resource?.ontologyId || "",
    e.fields && Object.keys(e.fields).length ? JSON.stringify(e.fields) : "",
    (e.changed || []).join(";"),
    e.count ? String(e.count) : "",
    (e.ids || []).join(";"),
  ];
  return [CSV_HEADER as readonly string[], ...events.map(row)]
    .map((cells) => cells.map(csvCell).join(",") + "\r\n")
    .join("");
}

/** The events as JSON Lines, one event as the API gave it per line. */
export const toJsonl = (events: readonly FoundryAuditEvent[]) =>
  events.map((e) => JSON.stringify(e) + "\n").join("");

/**
 * An export's file name: the workspace's slug and the days it covers (the
 * first day "start" when none, the last today).
 *
 * @example
 * exportFileName("acme", { q: "", from: "2026-11-01" }, "csv", "2026-12-14"); // "audit-acme-2026-11-01-2026-12-14.csv"
 */
export function exportFileName(
  slug: string,
  f: AuditFilters,
  format: ExportFormat,
  today: string,
): string {
  const { from, to } = span(f),
    name = slug.toLowerCase().replace(/[^a-z0-9-]+/g, "-") || "workspace";
  return `audit-${name}-${from || "start"}-${to || today}.${format}`;
}
