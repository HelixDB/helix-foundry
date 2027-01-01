import { isDeepStrictEqual } from "node:util";
import type {
  Connector,
  ConnectorAccount,
  ConnectorAccountBroken,
  ConnectorCDCStatus,
  ConnectorConfig,
  ConnectorDiscovery,
  ConnectorKindName,
  ConnectorResponse,
  ConnectorSlackStatus,
  SlackConnectorSetup,
  ConnectorSync,
  ConnectorSyncResponse,
  ConnectorSyncStatus,
  DatabaseConnectorConfig,
  ShopifyConnectorConfig,
  ListConnectorKindsResponse,
  ListConnectorSyncsResponse,
  ListConnectorsResponse,
  SyncConnectorRequest,
  SyncedTable,
  TestConnectorResponse,
} from "../../src/shared/wfe";
import {
  fail,
  id,
  now,
  ok,
  type MockReply,
  type MockRequest,
  type MockRoute,
} from "../http";
import {
  LOCAL_TOKEN,
  PROD_STAMP,
  config,
  db,
  displayName,
  isReply,
  membership,
  onReset,
  type Membership,
} from "../state";
import { isFoundryMax, isFoundryPro, proRequired, stopped } from "./billing";
import {
  dropConnectorDocuments,
  missedDocuments,
  writeConnectorDocuments,
} from "./documents";
import {
  GITHUB_APP_INSTALL_URL,
  MAX_ROWS_PER_TABLE,
  addSlackFeedMessage,
  amazonSecretPair,
  ebaySecretParts,
  ebaySeller,
  discover,
  documentStreams,
  hint,
  kinds,
  mongoURI,
  prepare,
  s3Setup,
  slackAudiences,
  syncTables,
  type MockAudiences,
  type Source,
  type SourceError,
} from "./data-sources";
import {
  eventFields,
  forgetEventSource,
  holdsBatches,
  pieceStreams,
  settleFields,
  syncEventSource,
} from "./event-sources";
import {
  pieceSettings,
  takesPieces,
  type PieceSettings,
} from "../event-pieces";
import { foundryPrecondition } from "./ai";
import {
  forgetGateway,
  gatewayAudiences,
  gatewayStreams,
  syncGateway,
} from "./gateway";
import {
  SLACK_NOTICE_VERSION,
  SLACK_ORPHAN_MS,
  canInstallSlack,
  slackFeedOn,
  slackInstallOf,
  slackRemoved,
} from "./slack";
import { onMemberLeft } from "./workspaces";

// The Data area's WFE routes: connector kinds, connectors (test, create,
// read, edit, delete), their syncs and synced tables. Credentials are kept
// here as the WFE keeps them sealed: never in a response. Responses carry
// unpopulated fields as the WFE's gateway does (null messages, "" strings).
//
// A sync runs on the clock: queued for its first quarter, running until its
// end (RUN_MS), then it writes its tables or fails (see ./data-sources.ts for
// what fails). A kind with documents also writes them into its sets, a set
// per stream (./documents.ts writeConnectorDocuments), and deleting a
// connector deletes its sets and their documents. An API source's sync
// (./event-sources.ts) is queued by the pieces sent to it, or by a change of
// its text field, and takes `eventSyncMs`; it merges every batch waiting,
// then, with a text field, keeps its newest pieces as documents.
//
// The kinds Pipes signs in to (GitHub, Linear, Slack, Notion, PostHog,
// Cal.com, Stripe, Google Workspace, Attio, HubSpot) also connect by signing in at the
// provider (./sign-ins.ts), except in a local build or with `{"signIn":
// false}`: such a connector has an account in place of a key, and only the
// account's member may widen what it reads (widensReach). A signed-in
// PostHog is US Cloud's: Pipes' PostHog has no region. `{"accountBroken": {"<connectorId>":
// "member_left"}}` (or access_revoked, expired, account_missing) breaks its
// account as the WFE does when the member leaves: it needs signing in
// again, its live syncs fail (a running one pauses its schedule, as its next
// attempt fails for good), and Sync now is refused until then.
// `{"rejectStoredKeys": true}` has the providers reject every API
// connector's stored key from then on: its next sync fails for good and
// pauses it, until a new key is saved and the knob is off again.
//
// Slack through Helix's Slack app (where ./slack.ts has the feed on): the
// Slack kind carries its setup (the workspace's install, whether the
// caller may add it, the connection reading it, the notice), and a
// connection made with helixApp is bound to the install as the WFE binds
// it, refused as it refuses (the notice, no install, permissions, no Slack
// admin's install, a Slack workspace read already). It is pushed: no
// schedule, and a sync queued when it is bound and when Slack sends a
// message (POST /__mock/slack/feed {channel, text, workspaceId?}, a
// channel of the app's by id or name). Its history backfill takes
// `slackBackfillMs` (60 s), reading the app's four channels, and says
// about 2.5 days at the start, as Tier 1 would. A token connection edited
// to the app switches in stages: it syncs by its token until the backfill
// ends, then reads through the app (at once with helixApp.now). Its status
// reads the install as ./slack.ts shows it: gone once disconnected (its
// data deleted 7 days later, and its syncs fail), missing permissions with
// `slackScopesOld`, and Slack's limit with `slackEventsLimited`;
// `{"slackLossyDays": n}` has n days published with messages possibly
// missing.

const RUN_MS = 2400,
  EVENT_SYNC_MS = 1000,
  SLACK_BACKFILL_MS = 60_000,
  // The ETA a backfill starts at: Tier 1's 2.5 days for 12 channels.
  SLACK_BACKFILL_ETA_S = 216_000,
  // The mock's channels the app is in (./data-sources.ts).
  SLACK_APP_CHANNELS = 4;

type BreakReason =
  | "member_left"
  | "access_revoked"
  | "expired"
  | "account_missing";
type Knobs = {
  eventSyncMs?: number;
  signIn?: boolean;
  accountBroken?: Record<string, BreakReason>;
  rejectStoredKeys?: boolean;
  slackBackfillMs?: number;
  slackLossyDays?: number;
};
const knobs = config as typeof config & Knobs;

/** The broker's account a signed-in connector reads with (hosted: Pipes'). */
export type StoredAccount = {
  id: string;
  // The member it reads as, and who the provider says signed in.
  userId: string;
  label: string;
  // Bumped by each sign-in, as the WFE's account_generation.
  generation: number;
  connectedAt: string;
  broken?: ConnectorAccountBroken;
  brokenAt?: string;
};

export type StoredConnector = {
  id: string;
  workspaceId: string;
  kind: ConnectorKindName;
  name: string;
  source: Source;
  createdAt: string;
  updatedAt: string;
  // Its sync_every_seconds from create ("-1" manual only), else the
  // plan's interval. The mock never syncs by itself, so it is only shown.
  every?: string;
  // Set when it was connected by signing in.
  account?: StoredAccount;
  // Why its automatic syncs are paused (the schedule's pausedReason): a
  // sync failed for good. A sync that succeeds, or saved settings, clears it.
  paused?: string;
  // Set for a Slack connection bound to Helix's Slack app: the Slack
  // workspace it reads, the storage notice accepted, and when its backfill
  // started. While it switches from its token (`staged`: the settings it
  // reads with once the backfill ends), `source` is still the token's.
  slackApp?: {
    teamId: string;
    teamName: string;
    noticeVersion: number;
    boundAt: number;
    staged?: ConnectorConfig;
  };
  // The tables it leaves out (ConnectorConfig.excludedTables), sorted.
  excluded?: string[];
};

/** The kinds that connect by signing in, where the stamp offers it. */
// Every one Pipes signs in to; prod's stamp (pnpm docs:media) lists GitHub
// and Linear only, as its pipes.kinds starts.
const SIGN_IN_KINDS: readonly ConnectorKindName[] = PROD_STAMP
  ? ["github", "linear"]
  : [
      "github",
      "linear",
      "slack",
      "notion",
      "posthog",
      "calcom",
      "stripe",
      "google",
      "attio",
      "hubspot",
    ];

/**
 * Whether settings `now` let a signed-in connector read more than `was`
 * (both prepared), as the WFE's widensReach decides: GitHub's repositories
 * (none named where some were, or one not named before, case aside; from
 * every repository any list narrows it), PostHog's project changed (its
 * region is US Cloud, fixed), Google's Drive folders as GitHub's
 * repositories (by id), Notion's tables as GitHub's repositories (by name)
 * and its pages from database rows only to every shared page. No other
 * kind's settings reach further.
 */
export function widensReach(
  was: ConnectorConfig,
  now: ConnectorConfig,
): boolean {
  if ("github" in now) {
    const before = ("github" in was && was.github.repos) || [],
      after = now.github.repos || [];
    if (!after.length) return before.length > 0;
    if (!before.length) return false;
    return after.some(
      (r) => !before.some((b) => b.toLowerCase() === r.toLowerCase()),
    );
  }
  if ("posthog" in now) {
    const before = "posthog" in was ? was.posthog : {};
    return (before.projectId || "") !== (now.posthog.projectId || "");
  }
  if ("notion" in now) {
    const before = "notion" in was ? was.notion : {},
      after = now.notion;
    if (
      before.pages === "NOTION_PAGES_DATABASE_ROWS" &&
      after.pages !== "NOTION_PAGES_DATABASE_ROWS"
    )
      return true;
    const had = before.tables || [],
      has = after.tables || [];
    if (!has.length) return had.length > 0;
    return had.length > 0 && has.some((t) => !had.includes(t));
  }
  if ("google" in now) {
    const before = "google" in was ? was.google.driveFolders : undefined,
      after = now.google.driveFolders;
    if (!after) return !!before;
    if (!before) return false;
    return (after.folderIds || []).some(
      (id) => !(before.folderIds || []).includes(id),
    );
  }
  return false;
}
/**
 * Whether `kind` connects by signing in here: hosted, with the switch on
 * (a local API has no broker).
 */
export const signInOffered = (kind: string) =>
  !LOCAL_TOKEN &&
  knobs.signIn !== false &&
  (SIGN_IN_KINDS as readonly string[]).includes(kind);
type StoredSync = {
  id: string;
  connectorId: string;
  workspaceId: string;
  status: Exclude<ConnectorSyncStatus, "CONNECTOR_SYNC_STATUS_UNSPECIFIED">;
  attempts: number;
  error: string;
  rowsSynced: number;
  createdAt: string;
  // How long it takes, from createdAt (or from the end of the sync it
  // follows); queued for the first quarter.
  runMs: number;
  // A follow-up's: the live sync it was asked after. It stays queued until
  // that sync ends, however it ends, and its clock starts there.
  follows?: string;
  // Until when it was held, queued, as its workspace's plan had ended: its
  // clock starts there.
  heldUntil?: number;
  // Whether a person started it (Sync now, an API source's text field
  // change), whose documents it writes even into a paused set
  // (./documents.ts writeConnectorDocuments).
  byPerson: boolean;
  startedAt: string | null;
  finishedAt: string | null;
};

const connectors = new Map<string, StoredConnector>();
// The names of connectors deleted since, by id: the backend keeps a deleted
// connector's row, so what read a source of it still names it.
const deletedNames = new Map<string, { workspaceId: string; name: string }>();
// Newest last.
const syncs: StoredSync[] = [];
// Each connector's synced tables, by name.
const tables = new Map<string, Map<string, SyncedTable>>();
/**
 * What a Slack connector's syncs last read of who its channels are shared
 * with (foundry_source_audiences and its rows), by connector id: the
 * audiences of the newest read that worked and when, and why the newest
 * read since failed, if one did.
 */
type StoredAudiences = Partial<MockAudiences & { readAt: string }> & {
  problem?: { message: string; at: string };
};
const audiences = new Map<string, StoredAudiences>();
/**
 * A connector's audiences as its syncs last read them (for ./access.ts),
 * after bringing its syncs up to now; undefined while none was tried.
 */
export function connectorAudiences(connectorId: string) {
  syncsOf(connectorId);
  return audiences.get(connectorId);
}
/** A workspace's connectors with their synced tables (for other areas' mocks). */
export function workspaceConnectors(workspaceId: string): Connector[] {
  applyBreaks();
  return [...connectors.values()]
    .filter((c) => c.workspaceId === workspaceId)
    .map(toConnector);
}
/** A connector's name, or undefined once it is deleted (for ./documents.ts). */
export const connectionName = (connectorId: string) =>
  connectors.get(connectorId)?.name;
/**
 * The name of a connector of the workspace that was deleted, as the
 * backend's GetConnectorName reads its row (for ./ontology.ts); undefined
 * for one the workspace never had.
 */
export function deletedConnectionName(
  workspaceId: string,
  connectorId: string,
) {
  const gone = deletedNames.get(connectorId);
  return gone?.workspaceId === workspaceId ? gone.name : undefined;
}
/** A connector's kind, or undefined once it is deleted (for ./documents.ts). */
export const connectionKind = (connectorId: string) =>
  connectors.get(connectorId)?.kind;
/**
 * Brings the workspace's syncs up to now, so what a finished one wrote is
 * there (the mock runs syncs when they are next looked at).
 */
export const advanceSyncs = (workspaceId: string) =>
  syncs.filter((s) => s.workspaceId === workspaceId).forEach(advance);

// ---------------------------------------------------------------- Accounts

const BROKEN: Record<BreakReason, ConnectorAccountBroken> = {
  member_left: "CONNECTOR_ACCOUNT_BROKEN_MEMBER_LEFT",
  access_revoked: "CONNECTOR_ACCOUNT_BROKEN_ACCESS_REVOKED",
  expired: "CONNECTOR_ACCOUNT_BROKEN_EXPIRED",
  account_missing: "CONNECTOR_ACCOUNT_BROKEN_ACCOUNT_MISSING",
};
const BROKEN_WHY: Record<ConnectorAccountBroken, string> = {
  CONNECTOR_ACCOUNT_BROKEN_UNSPECIFIED: "its sign-in needs renewing",
  CONNECTOR_ACCOUNT_BROKEN_MEMBER_LEFT:
    "the member who connected it left the workspace",
  CONNECTOR_ACCOUNT_BROKEN_ACCESS_REVOKED:
    "its access was rejected or revoked there",
  CONNECTOR_ACCOUNT_BROKEN_EXPIRED: "its access lapsed and couldn't be renewed",
  CONNECTOR_ACCOUNT_BROKEN_ACCOUNT_MISSING: "its sign-in no longer exists",
};
const kindName = (kind: string) =>
  kinds.find((k) => k.name === kind)?.displayName || kind;

// The kinds whose settings choose their tables (their config has `tables`),
// which the WFE's exclusionAllowed tells to choose fewer instead.
const CHOOSES_TABLES: ReadonlySet<ConnectorKindName> = new Set([
  "postgres",
  "mysql",
  "sqlserver",
  "s3",
  "notion",
  "snowflake",
  "oracle",
  "redshift",
  "databricks",
  "sap_hana",
  "bigquery",
  "clickhouse",
  "mongodb",
  "convex",
  "powerbi",
  "sevdesk",
]);

/**
 * The tables a request's config leaves out, sorted and each once, taken out
 * of config (whose one other field is its kind's); undefined when it sets
 * none, which keeps what is stored.
 */
function takeLeftOut(config: Record<string, any>): string[] | undefined {
  const asked = config.excludedTables as { tables?: unknown } | undefined;
  delete config.excludedTables;
  if (!asked) return undefined;
  const tables = Array.isArray(asked.tables) ? asked.tables.map(String) : [];
  return [...new Set(tables)].sort();
}

/** Whether two sorted lists of tables differ. */
const changedTables = (a: readonly string[], b: readonly string[] = []) =>
  a.length !== b.length || a.some((t, i) => t !== b[i]);

/** The kind a config names (protojson's field: sap_hana's is sapHana). */
const kindOf = (config: Record<string, any>) =>
  kinds.find(
    (k) =>
      config[k.name.replace(/_([a-z])/g, (_, l: string) => l.toUpperCase())] !==
      undefined,
  )?.name;

// The WFE's refusal of tables left out of Slack through Helix's app.
const SLACK_APP_READS_EVERY_TABLE =
  "a Slack connection through Helix's Slack app reads every table; to leave tables out, connect with your own app's token";

/**
 * The WFE's exclusionAllowed: who may leave tables out at all. A config of
 * no kind is the test's to refuse.
 */
function exclusionRefusal(
  kind: ConnectorKindName | undefined,
  config: Record<string, any>,
  leftOut: readonly string[] | undefined,
): MockReply | undefined {
  if (!kind || !leftOut?.length) return undefined;
  if (config.slack?.helixApp)
    return fail("INVALID_ARGUMENT", SLACK_APP_READS_EVERY_TABLE);
  if (takesPieces(kind) || kind === "sharepoint_server")
    return fail(
      "INVALID_ARGUMENT",
      `${kindName(kind)} connections have no tables to leave out`,
    );
  if (CHOOSES_TABLES.has(kind))
    return fail(
      "INVALID_ARGUMENT",
      `${kindName(kind)} chooses the tables it syncs: choose fewer instead of leaving some out`,
    );
  return undefined;
}

/**
 * The WFE's excludedTables: what a connector leaves out once saved, checked
 * against its test's discovery. Unset keeps `stored`; each name is a table
 * the test lists, readable or not, or one stored already; one readable
 * table stays.
 */
function checkLeftOut(
  kind: ConnectorKindName,
  leftOut: string[] | undefined,
  d: ConnectorDiscovery,
  stored: readonly string[] = [],
): string[] | MockReply {
  if (!leftOut) return [...stored];
  if (kind === "rest" && leftOut.length)
    return fail(
      "INVALID_ARGUMENT",
      "REST chooses its related tables in its definition",
    );
  const readable = (d.tables || []).map((t) => t.name),
    listed = new Set([
      ...readable,
      ...(d.unavailable || []).map((u) => u.split(":")[0]!.trim()),
      ...stored,
    ]);
  const unknown = leftOut.find((t) => !listed.has(t));
  if (unknown !== undefined)
    return fail(
      "INVALID_ARGUMENT",
      `${kindName(kind)} has no table ${JSON.stringify(unknown)} to leave out: test the connection to see its tables`,
    );
  if (readable.length && readable.every((t) => leftOut.includes(t)))
    return fail("INVALID_ARGUMENT", "leave at least one table to sync");
  return leftOut;
}

/** The syncer's refusal of a connector whose account is broken. */
export const brokenMessage = (c: StoredConnector) =>
  `${kindName(c.kind)} needs signing in again: ${BROKEN_WHY[c.account!.broken!]}. Its data is frozen as of its last sync. An owner or admin signs it in again from its page.`;

/** FailedPrecondition with an ErrorInfo reason, as the WFE's refusals carry. */
export function refusedFor(reason: string, message: string): MockReply {
  const reply = fail("FAILED_PRECONDITION", message);
  return {
    ...reply,
    body: {
      ...(reply.body as object),
      details: [
        {
          "@type": "type.googleapis.com/google.rpc.ErrorInfo",
          reason,
          domain: "foundry.helix-db.com",
        },
      ],
    },
  };
}

/**
 * Breaks a connector's account for `reason`, once: BreakConnectorAccounts,
 * which also ends the connector's live syncs.
 */
function breakAccount(c: StoredConnector, reason: BreakReason, at: string) {
  if (!c.account || c.account.broken) return;
  c.account.broken = BROKEN[reason];
  c.account.brokenAt = at;
  for (const s of syncs)
    if (s.connectorId === c.id && live(s)) {
      s.status = "CONNECTOR_SYNC_STATUS_FAILED";
      s.error = brokenMessage(c);
      s.finishedAt = at;
      // A running sync's next attempt fails for good on the account
      // (the syncer's accountFailure), which pauses its schedule.
      if (s.startedAt) c.paused = s.error;
    }
}

/** Breaks the accounts `accountBroken` names, once each. */
function applyBreaks() {
  const asked = knobs.accountBroken;
  if (!asked) return;
  delete knobs.accountBroken;
  const at = now();
  for (const [connectorId, reason] of Object.entries(asked)) {
    const c = connectors.get(connectorId);
    if (c && BROKEN[reason]) breakAccount(c, reason, at);
  }
}

// A member who leaves breaks every live connector account they signed in
// to in the workspace (member_left), as the WFE does when it removes them.
onMemberLeft((ws, userId) => {
  const at = now();
  for (const c of connectors.values())
    if (c.workspaceId === ws && c.account?.userId === userId)
      breakAccount(c, "member_left", at);
});

/** The member's name, or "a former member" once they have left. */
function connectedBy(c: StoredConnector, a: StoredAccount) {
  const user = db.users.get(a.userId);
  return user && !isReply(membership(c.workspaceId, a.userId))
    ? displayName(user)
    : "a former member";
}

const toAccount = (c: StoredConnector, a: StoredAccount): ConnectorAccount => ({
  label: a.label,
  state: a.broken
    ? "CONNECTOR_ACCOUNT_STATE_NEEDS_SIGN_IN"
    : "CONNECTOR_ACCOUNT_STATE_CONNECTED",
  broken: a.broken || "CONNECTOR_ACCOUNT_BROKEN_UNSPECIFIED",
  brokenAt: a.brokenAt || null,
  userId: a.userId,
  connectedBy: connectedBy(c, a),
  connectedAt: a.connectedAt,
});

/**
 * Makes the connector a finished sign-in names, reading with `account`, and
 * schedules its first sync at once (the mock has no scheduler: it queues
 * it), as FinishConnectorSignIn does, unless `every` (its
 * sync_every_seconds) is "-1": manual only, nothing queued.
 */
export function addSignedInConnector(
  workspaceId: string,
  name: string,
  source: Source,
  account: StoredAccount,
  every?: string,
): StoredConnector {
  const at = now();
  const c: StoredConnector = {
    id: id("conn"),
    workspaceId,
    kind: source.kind,
    name,
    source,
    createdAt: at,
    updatedAt: at,
    account,
    ...(every ? { every } : {}),
  };
  connectors.set(c.id, c);
  // Due now, as the scheduler's next tick, unless it is manual only.
  if (every !== "-1") queueSync(c, false);
  return c;
}

/**
 * Signs a connector in again with `account`: a new generation, the break
 * cleared, and a sync at once. Whether the provider account changed: both
 * labels known, and different but for case.
 */
export function signConnectorInAgain(
  c: StoredConnector,
  account: Omit<StoredAccount, "generation">,
): boolean {
  const was = c.account?.label || "";
  const changed =
    !!was &&
    !!account.label &&
    was.toLowerCase() !== account.label.toLowerCase();
  c.account = { ...account, generation: (c.account?.generation || 0) + 1 };
  // Signing in again resumes its schedule.
  delete c.paused;
  c.updatedAt = now();
  if (!syncsOf(c.id).some(live)) queueSync(c, false);
  return changed;
}

// ---------------------------------------------------------------- Syncs

const live = (s: StoredSync) =>
  s.status === "CONNECTOR_SYNC_STATUS_QUEUED" ||
  s.status === "CONNECTOR_SYNC_STATUS_RUNNING";

// Moves a sync along the clock; a finished sync writes its tables. A
// follow-up's clock starts once the sync it follows ends.
function advance(s: StoredSync) {
  if (!live(s)) return;
  const followed = s.follows && syncs.find((x) => x.id === s.follows);
  if (followed) advance(followed);
  if (followed && live(followed)) return;
  if (!s.startedAt && stopped(s.workspaceId)) {
    s.heldUntil = Date.now();
    return;
  }
  const from = Math.max(
      s.heldUntil ?? 0,
      Date.parse(followed ? followed.finishedAt || s.createdAt : s.createdAt),
    ),
    age = Date.now() - from,
    queuedMs = s.runMs / 4;
  if (age < queuedMs) return;
  if (!s.startedAt) {
    s.status = "CONNECTOR_SYNC_STATUS_RUNNING";
    s.attempts = 1;
    s.startedAt = new Date(from + queuedMs).toISOString();
  }
  if (age < s.runMs) return;
  s.finishedAt = new Date(from + s.runMs).toISOString();
  const c = connectors.get(s.connectorId);
  if (!c) {
    s.status = "CONNECTOR_SYNC_STATUS_FAILED";
    s.error = "the connector was deleted during the sync";
    return;
  }
  // The tables it leaves out are never read, and what they held goes first,
  // whatever comes of the rest (the syncer's dropExcluded).
  const excluded = new Set(c.excluded),
    held = tables.get(s.connectorId);
  for (const name of excluded) held?.delete(name);
  const gone = c.slackApp && !c.slackApp.staged ? slackAppFailure(c) : "";
  const written = gone
    ? { error: gone, permanent: true }
    : takesPieces(c.kind)
      ? syncEventSource(c.id)
      : c.kind === "sharepoint_server"
        ? syncGateway(c.id)
        : // rejectStoredKeys: the provider now rejects an API connector's
          // stored key, as one revoked at the source.
          syncTables(
            knobs.rejectStoredKeys && !c.source.signIn
              ? { ...c.source, secret: `bad${c.source.secret}` }
              : c.source,
            {
              tables: new Set(held?.keys()),
              // Pro adds cursor capture, and Max the database's log.
              captures: isFoundryMax(c.workspaceId)
                ? ["cursor", "log"]
                : isFoundryPro(c.workspaceId)
                  ? ["cursor"]
                  : [],
            },
          );
  if ("permanent" in written) {
    s.status = "CONNECTOR_SYNC_STATUS_FAILED";
    s.error = written.error;
    // A failure for good pauses its schedule, as the worker's outcome does,
    // until someone changes the connection.
    if (written.permanent) c.paused = written.error;
    return;
  }
  // Tables over a limit fail alone: the sync fails naming them, keeps
  // their tables as they were, and neither retries nor pauses.
  const partial =
      "written" in written && written.failed.some((t) => !excluded.has(t))
        ? written
        : undefined,
    synced = ("written" in written ? written.written : written).filter(
      (t) => !excluded.has(t.name),
    );
  delete c.paused;
  s.status = partial
    ? "CONNECTOR_SYNC_STATUS_FAILED"
    : "CONNECTOR_SYNC_STATUS_SUCCEEDED";
  if (partial) s.error = partial.error;
  // The periods its source gave nothing about, as the syncer's gapLines say.
  else if (
    c.kind === "amazon_seller" &&
    amazonSecretPair(c.source.secret).refreshToken.includes("nodata")
  )
    s.error =
      "fba_returns: Amazon cancelled the report, as it does when it has no data (2026-11-02 to 2026-12-01)";
  // A sync drops the tables it did not write, but those that failed alone.
  const kept = (partial?.failed ?? []).flatMap((name) => held?.get(name) ?? []),
    fresh = synced.map(
      (t): SyncedTable => ({
        name: t.name,
        rowCount: String(t.rows),
        syncedAt: s.finishedAt,
        syncId: s.id,
        columns: (t.columns || []).map((col) => ({
          name: col.name,
          type: col.type || "",
          nullable: !!col.nullable,
        })),
        primaryKey: t.primaryKey || [],
        foreignKeys: t.foreignKeys || [],
      }),
    );
  // The failed tables' kept rows count, as the syncer's keep counts them.
  s.rowsSynced = [...kept, ...fresh].reduce(
    (n, t) => n + Number(t.rowCount),
    0,
  );
  tables.set(
    s.connectorId,
    new Map(
      [...kept, ...fresh]
        .sort((a, b) => a.name.localeCompare(b.name))
        .map((t) => [t.name, t]),
    ),
  );
  writeConnectorDocuments(
    c.workspaceId,
    c.id,
    pieceSettings(c.source.settings)
      ? pieceStreams(c.id, pieceSettings(c.source.settings)!)
      : "sharepointServer" in c.source.settings
        ? gatewayStreams(c.id, c.source.settings.sharepointServer)
        : // A table left out writes no documents: its sets empty.
          documentStreams(c.source, s.finishedAt).map((d) =>
            excluded.has(d.stream.table) ? { ...d, documents: null } : d,
          ),
    s.byPerson,
  );
  // A Slack sync then reads who each channel is shared with, in full, and
  // stores it in place of what was (the syncer's storeAudiences); a read
  // that fails keeps what was, says why, and fails nothing.
  if (c.kind === "slack" || c.kind === "sharepoint_server") {
    const read =
        c.kind === "slack" ? slackAudiences(c.source) : gatewayAudiences(c.id),
      was = audiences.get(c.id) || {};
    audiences.set(
      c.id,
      typeof read === "string"
        ? { ...was, problem: { message: read, at: s.finishedAt } }
        : { ...read, readAt: s.finishedAt },
    );
  }
}

/**
 * A connector's syncs that ended, oldest first, with how and the rows they
 * wrote: what an automation's sync_finished trigger looks for
 * (./automations.ts, the backend's FindFoundryAutomationEnded). A cancelled
 * sync is none: it neither succeeded nor failed.
 */
export const syncsEnded = (connectorId: string) =>
  syncsOf(connectorId)
    .filter(
      (s) =>
        !live(s) &&
        s.finishedAt &&
        s.status !== "CONNECTOR_SYNC_STATUS_CANCELLED",
    )
    .reverse()
    .map((s) => ({
      id: s.id,
      at: Date.parse(s.finishedAt!),
      outcome:
        s.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED" ? "succeeded" : "failed",
      rows: s.rowsSynced,
      error: s.error,
    }));

function syncsOf(connectorId: string) {
  return syncs
    .filter((s) => s.connectorId === connectorId)
    .map((s) => (advance(s), s))
    .reverse();
}

// The syncer writes an attempt's progress at its first row, then at most
// every 30 seconds while it reads (backend syncer.progressEvery).
const PROGRESS_MS = 30_000;

/**
 * When a sync's attempt last read rows, as the syncer writes it: from its
 * start every PROGRESS_MS until it ended, and none while it is queued. A
 * running sync has no next attempt, whose time would only be past.
 */
const toSync = (s: StoredSync): ConnectorSync => {
  const from = Date.parse(s.startedAt || ""),
    to = Date.parse(s.finishedAt || "") || Date.now();
  return {
    id: s.id,
    connectorId: s.connectorId,
    status: s.status,
    attempts: s.attempts,
    error: s.error,
    rowsSynced: String(s.rowsSynced),
    createdAt: s.createdAt,
    startedAt: s.startedAt,
    finishedAt: s.finishedAt,
    nextAttemptAt:
      s.status === "CONNECTOR_SYNC_STATUS_RUNNING" ? null : s.createdAt,
    ...(s.status === "CONNECTOR_SYNC_STATUS_RUNNING"
      ? {
          tablesTotal: 3,
          tablesDone: 1,
          currentTable: "orders",
          rowsRead: "1200",
        }
      : {}),
    lastProgressAt:
      s.status === "CONNECTOR_SYNC_STATUS_QUEUED" || Number.isNaN(from)
        ? null
        : new Date(
            from + Math.floor((to - from) / PROGRESS_MS) * PROGRESS_MS,
          ).toISOString(),
  };
};

function queueSync(
  c: StoredConnector,
  byPerson: boolean,
  createdAt = now(),
): StoredSync {
  const s: StoredSync = {
    id: id("sync"),
    connectorId: c.id,
    workspaceId: c.workspaceId,
    status: "CONNECTOR_SYNC_STATUS_QUEUED",
    attempts: 0,
    error: "",
    rowsSynced: 0,
    createdAt,
    runMs:
      takesPieces(c.kind) || c.kind === "sharepoint_server"
        ? (knobs.eventSyncMs ?? EVENT_SYNC_MS)
        : RUN_MS,
    byPerson,
    startedAt: null,
    finishedAt: null,
  };
  syncs.push(s);
  return s;
}

/**
 * A connector by id alone, with its syncs moved along the clock, so what an
 * API source's sync merged is in its state; undefined once deleted. The
 * sends of ./event-sources.ts name a connector by id alone, as a send
 * token does.
 */
export function storedConnector(id: string): StoredConnector | undefined {
  const c = connectors.get(id);
  if (c) syncsOf(c.id);
  return c;
}

/**
 * Queues an API source's sync, which no person started, unless one is
 * queued or running already.
 */
export function queueEventSync(c: StoredConnector) {
  if (!syncsOf(c.id).some(live)) queueSync(c, false);
}

// ---------------------------------------------------------------- Connectors

// The field of a kind's config that holds its secret, where a kept one goes
// back in on an edit; apiKey for any other kind.
const secretFields: Partial<Record<string, string>> = {
  rest: "credential",
  postgres: "password",
  mysql: "password",
  sqlserver: "password",
  oracle: "password",
  sap_hana: "password",
  clickhouse: "password",
  mongodb: "password",
  github: "token",
  notion: "token",
  slack: "botToken",
  google: "serviceAccountKey",
  bigquery: "serviceAccountKey",
  google_ads: "credentialsJson",
  microsoft_ads: "credentialsJson",
  snowflake: "privateKey",
  salesforce: "consumerSecret",
  atlassian: "apiToken",
  microsoft365: "clientSecret",
  powerbi: "clientSecret",
  dealhub: "clientSecret",
  paypal: "clientSecret",
};

function shopifyResponseConfig(
  settings: ShopifyConnectorConfig,
): ShopifyConnectorConfig {
  return {
    shop: settings.shop || "",
    clientId: settings.clientId || "",
    historyStart: settings.historyStart || "",
    sales: !!settings.sales,
    apiKey: "",
  };
}

// configToProto: the settings with every write-only field empty, and an API
// source's fields, learned from its pieces (none for a test).
function responseConfig(
  settings: ConnectorConfig,
  connectorId = "",
): ConnectorConfig {
  if ("events" in settings)
    return {
      events: {
        description: settings.events.description || "",
        fields: connectorId ? eventFields(connectorId) : [],
        textField: settings.events.textField || "",
        idField: settings.events.idField || "",
      },
    };
  if ("clay" in settings)
    return {
      clay: {
        description: settings.clay.description || "",
        fields: connectorId ? eventFields(connectorId) : [],
        textField: settings.clay.textField || "",
        keyColumn: settings.clay.keyColumn || "",
      },
    };
  if ("sharepointServer" in settings)
    return {
      sharepointServer: {
        description: settings.sharepointServer.description || "",
      },
    };
  if ("mollie" in settings) return { mollie: { apiKey: "" } };
  if ("stripe" in settings) return { stripe: { apiKey: "" } };
  if ("workos" in settings) return { workos: { apiKey: "" } };
  if ("posthog" in settings)
    return {
      posthog: {
        apiKey: "",
        region: settings.posthog.region || "",
        host: settings.posthog.host || "",
        projectId: settings.posthog.projectId || "",
        eventDays: settings.posthog.eventDays || 0,
      },
    };
  if ("github" in settings)
    return {
      github: {
        token: "",
        repos: settings.github.repos || [],
        reviewDays: settings.github.reviewDays || 0,
      },
    };
  if ("linear" in settings) return { linear: { apiKey: "" } };
  if ("calcom" in settings) return { calcom: { apiKey: "" } };
  if ("attio" in settings) return { attio: { apiKey: "" } };
  if ("hubspot" in settings) return { hubspot: { apiKey: "" } };
  if ("sevdesk" in settings)
    return { sevdesk: { apiKey: "", ...settings.sevdesk } };
  if ("dealhub" in settings)
    return {
      dealhub: {
        host: settings.dealhub.host || "",
        clientId: settings.dealhub.clientId || "",
        clientSecret: "",
      },
    };
  if ("apollo" in settings) return { apollo: { apiKey: "" } };
  if ("rest" in settings)
    // Indented, as rest.go's RESTDefinition writes it.
    return {
      rest: {
        definitionJson: JSON.stringify(
          JSON.parse(settings.rest.definitionJson || "{}"),
          null,
          2,
        ),
      },
    };
  if ("convex" in settings)
    return { convex: { apiKey: "", tables: [], ...settings.convex } };
  if ("shopify" in settings)
    return { shopify: shopifyResponseConfig(settings.shopify) };
  if ("tripleWhale" in settings)
    return { tripleWhale: { ...settings.tripleWhale, apiKey: "" } };
  if ("klaviyo" in settings)
    return {
      klaviyo: {
        apiKey: "",
        historyStart: "",
        eventMetricIds: [],
        segmentIds: [],
        conversionMetricId: "",
        predictiveAnalytics: false,
        ...settings.klaviyo,
      },
    };
  if ("microsoftAds" in settings)
    return { microsoftAds: { credentialsJson: "", ...settings.microsoftAds } };
  if ("googleAds" in settings)
    return { googleAds: { credentialsJson: "", ...settings.googleAds } };
  if ("paypal" in settings)
    return { paypal: { ...settings.paypal, clientSecret: "" } };
  if ("amazonSeller" in settings)
    return {
      amazonSeller: {
        marketplaceIds: [],
        ...settings.amazonSeller,
        clientSecret: "",
        refreshToken: "",
      },
    };
  if ("ebay" in settings)
    return {
      ebay: {
        clientId: settings.ebay.clientId || "",
        clientSecret: "",
        refreshToken: "",
        signingPrivateKey: "",
        signingJwe: "",
        historyStart: settings.ebay.historyStart || "",
      },
    };
  if ("salesforce" in settings)
    return {
      salesforce: {
        myDomain: settings.salesforce.myDomain || "",
        consumerKey: settings.salesforce.consumerKey || "",
        consumerSecret: "",
      },
    };
  if ("atlassian" in settings)
    return {
      atlassian: {
        siteUrl: settings.atlassian.siteUrl || "",
        email: settings.atlassian.email || "",
        apiToken: "",
        jira: !!settings.atlassian.jira,
        confluence: !!settings.atlassian.confluence,
        projectKeys: settings.atlassian.projectKeys || [],
        spaceKeys: settings.atlassian.spaceKeys || [],
      },
    };
  if ("granola" in settings)
    return {
      granola: { apiKey: "", transcripts: !!settings.granola.transcripts },
    };
  if ("slack" in settings)
    return settings.slack.helixApp
      ? {
          slack: {
            historyDays: settings.slack.historyDays || 0,
            helixApp: {
              noticeVersion: settings.slack.helixApp.noticeVersion || 0,
              now: false,
            },
          },
        }
      : {
          slack: { botToken: "", historyDays: settings.slack.historyDays || 0 },
        };
  if ("notion" in settings)
    return {
      notion: {
        token: "",
        ...(settings.notion.tables?.length
          ? { tables: settings.notion.tables }
          : {}),
        pages: settings.notion.pages || "NOTION_PAGES_UNSPECIFIED",
      },
    };
  if ("databuddy" in settings)
    return {
      databuddy: {
        apiKey: "",
        websiteIds: settings.databuddy.websiteIds || [],
        historyDays: settings.databuddy.historyDays || 0,
      },
    };
  if ("metaAds" in settings)
    return {
      metaAds: {
        apiKey: "",
        adAccountIds: settings.metaAds.adAccountIds || [],
        historyStart: settings.metaAds.historyStart || "",
        productInsights: !!settings.metaAds.productInsights,
        monthlyInvoices: settings.metaAds.monthlyInvoices,
        ...(settings.metaAds.productMonths
          ? { productMonths: settings.metaAds.productMonths }
          : {}),
        ...(settings.metaAds.breakdowns?.length
          ? { breakdowns: settings.metaAds.breakdowns }
          : {}),
        ...(settings.metaAds.catalogIds?.length
          ? { catalogIds: settings.metaAds.catalogIds }
          : {}),
      },
    };
  if ("powerbi" in settings)
    return {
      powerbi: {
        tenantId: settings.powerbi.tenantId || "",
        clientId: settings.powerbi.clientId || "",
        clientSecret: "",
        workspaces: settings.powerbi.workspaces || [],
        tables: settings.powerbi.tables || [],
      },
    };
  if ("microsoft365" in settings)
    return {
      microsoft365: {
        tenantId: settings.microsoft365.tenantId || "",
        clientId: settings.microsoft365.clientId || "",
        clientSecret: "",
        sites: settings.microsoft365.sites || [],
        oneDrive: !!settings.microsoft365.oneDrive,
        teams: !!settings.microsoft365.teams,
      },
    };
  if ("google" in settings)
    return {
      google: {
        serviceAccountKey: "",
        subject: settings.google.subject || "",
        eventDays: settings.google.eventDays || 0,
        ...(settings.google.driveFolders
          ? { driveFolders: settings.google.driveFolders }
          : {}),
      },
    };
  if ("oracle" in settings)
    return {
      oracle: {
        password: "",
        schemas: [],
        tables: [],
        disableTls: false,
        ca: "",
        serverCertDn: "",
        cursorColumns: {},
        ...settings.oracle,
      },
    };
  if ("databricks" in settings) {
    const d = settings.databricks;
    // The auth oneof: only the member set is emitted, its secret empty.
    return {
      databricks: {
        schemas: [],
        tables: [],
        cursorColumns: {},
        ...d,
        ...("oauth" in d
          ? { oauth: { clientId: d.oauth.clientId || "", clientSecret: "" } }
          : { token: { token: "" } }),
      },
    };
  }
  if ("sapHana" in settings)
    return {
      sapHana: {
        password: "",
        schemas: [],
        tables: [],
        disableTls: false,
        ca: "",
        cursorColumns: {},
        ...settings.sapHana,
      },
    };
  if ("clickhouse" in settings)
    return {
      clickhouse: {
        password: "",
        databases: [],
        tables: [],
        cursorColumns: {},
        keyColumns: {},
        ...settings.clickhouse,
      },
    };
  if ("mongodb" in settings)
    return {
      mongodb: {
        password: "",
        databases: [],
        tables: [],
        cursorFields: {},
        ca: "",
        changeStreams: false,
        ...settings.mongodb,
      },
    };
  if ("snowflake" in settings)
    return {
      snowflake: {
        privateKey: "",
        role: "",
        schemas: [],
        tables: [],
        cursorColumns: {},
        ...settings.snowflake,
      },
    };
  if ("redshift" in settings) {
    const r = settings.redshift;
    return {
      redshift: {
        host: r.host || "",
        port: r.port || 0,
        database: r.database || "",
        schema: r.schema || "",
        tables: r.tables || [],
        cursorColumns: r.cursorColumns || {},
        // The auth oneof: only the member set is emitted, without a password.
        ...("role" in r
          ? { role: { roleArn: r.role.roleArn || "" } }
          : { password: { user: r.password.user || "", password: "" } }),
      },
    };
  }
  if ("bigquery" in settings)
    return {
      bigquery: {
        serviceAccountKey: "",
        datasets: [],
        tables: [],
        cursorColumns: {},
        ...settings.bigquery,
      },
    };
  if ("s3" in settings) {
    const s = settings.s3;
    return {
      s3: {
        bucket: s.bucket || "",
        prefix: s.prefix || "",
        region: s.region || "",
        tables: s.tables || [],
        wholeRecords: !!s.wholeRecords,
        // The auth oneof: only the member set is emitted.
        ...("keys" in s
          ? {
              keys: {
                accessKeyId: s.keys.accessKeyId || "",
                secretAccessKey: "",
                endpoint: s.keys.endpoint || "",
              },
            }
          : { role: { roleArn: s.role.roleArn || "" } }),
      },
    };
  }
  const kind =
      "postgres" in settings
        ? "postgres"
        : "mysql" in settings
          ? "mysql"
          : "sqlserver",
    d =
      "postgres" in settings
        ? settings.postgres
        : "mysql" in settings
          ? settings.mysql
          : settings.sqlserver;
  const db = {
    host: d.host || "",
    port: d.port || 0,
    database: d.database || "",
    user: d.user || "",
    password: "",
    schema: d.schema || "",
    tables: d.tables || [],
    disableTls: !!d.disableTls,
    ca: d.ca || "",
    ...(d.cursorColumns ? { cursorColumns: d.cursorColumns } : {}),
    ...(d.cdc?.enabled ? { cdc: d.cdc } : {}),
  };
  return kind === "postgres"
    ? { postgres: db }
    : kind === "mysql"
      ? { mysql: db }
      : { sqlserver: db };
}

function toConnector(c: StoredConnector): Connector {
  const newest = syncsOf(c.id)[0];
  return {
    id: c.id,
    workspaceId: c.workspaceId,
    kind: c.kind,
    name: c.name,
    // Switching to Helix's Slack app, it says the app's settings.
    config: {
      ...responseConfig(c.slackApp?.staged || c.source.settings, c.id),
      ...(c.excluded?.length ? { excludedTables: { tables: c.excluded } } : {}),
    },
    // A signed-in connector stores no key, nor one through Slack's app.
    secretHint:
      c.account || (c.slackApp && !c.slackApp.staged) ? "" : hint(c.source),
    createdAt: c.createdAt,
    updatedAt: c.updatedAt,
    tables: [...(tables.get(c.id)?.values() || [])].sort((a, b) =>
      a.name.localeCompare(b.name),
    ),
    lastSync: newest ? toSync(newest) : null,
    // The mock never syncs by itself, but reads each connection's schedule
    // as the backend does: "0" the plan's interval, "-1" one made manual
    // only. An API source, which syncs as its pieces arrive, has none.
    // Through Helix's Slack app, Slack's messages queue its syncs: no
    // interval, but a failure for good pauses it as any other.
    schedule: takesPieces(c.kind)
      ? null
      : {
          // A SharePoint Server connection syncs as its gateway pushes, and
          // Slack through Helix's app as Slack sends messages: no interval.
          everySeconds:
            (c.slackApp && !c.slackApp.staged) || c.kind === "sharepoint_server"
              ? "0"
              : c.every || "0",
          effectiveEverySeconds: "0",
          nextSyncAt: null,
          pausedReason: c.paused || "",
        },
    account: c.account ? toAccount(c, c.account) : null,
    slackStatus: c.slackApp ? slackStatusOf(c) : null,
    cdcStatus: cdcStatusOf(c),
    missedDocuments: missedDocuments(c.id),
  };
}

// Where a CDC connection reads from once a sync has succeeded, as the WFE
// reads its change cursor (which a later failure keeps): a PostgreSQL slot, a
// PlanetScale VStream's position per shard, or a MySQL binlog position.
function cdcStatusOf(c: StoredConnector): ConnectorCDCStatus | null {
  const settings = c.source.settings as Record<
    string,
    DatabaseConnectorConfig | undefined
  >;
  const d = settings.postgres || settings.mysql;
  if (
    !d?.cdc?.enabled ||
    !syncsOf(c.id).some((s) => s.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED")
  )
    return null;
  return {
    position: settings.postgres
      ? `helix_foundry_${c.id.toLowerCase()}`
      : /\.psdb\.cloud$/i.test(d.host || "")
        ? `${d.database}/-@MySQL56/7d4a3c2e-5b1f-11ef-9a3d-0a58a9feac02:1-4182`
        : "binlog.000042:157",
  };
}

// ---------------------------------------------------------------- Slack through Helix's app

/**
 * Adding the app to the same Slack workspace again (./slack.ts) resumes its
 * connections through the app, as the WFE's repoint of their feeds does:
 * the pause cleared, and a sync now.
 */
export function resumeSlackConnections(workspaceId: string, teamId: string) {
  for (const c of connectors.values()) {
    if (c.workspaceId !== workspaceId || c.slackApp?.teamId !== teamId)
      continue;
    delete c.paused;
    if (!syncsOf(c.id).some(live)) queueSync(c, false);
  }
}

/** How a Slack connection through the app reads, as the WFE says it. */
function slackStatusOf(c: StoredConnector): ConnectorSlackStatus {
  const a = c.slackApp!,
    install = slackInstallOf(c.workspaceId),
    removed = slackRemoved(c.workspaceId);
  const state: ConnectorSlackStatus["state"] = !install
    ? "SLACK_FEED_STATE_INSTALL_GONE"
    : install.teamId !== a.teamId
      ? "SLACK_FEED_STATE_TEAM_CHANGED"
      : install.missingScopes?.length
        ? "SLACK_FEED_STATE_NEEDS_REINSTALL"
        : "SLACK_FEED_STATE_LIVE";
  const read =
    (Date.now() - a.boundAt) / (knobs.slackBackfillMs ?? SLACK_BACKFILL_MS);
  return {
    teamId: a.teamId,
    teamName: a.teamName,
    state,
    missingScopes:
      state === "SLACK_FEED_STATE_NEEDS_REINSTALL"
        ? install!.missingScopes
        : [],
    backfill:
      read < 1
        ? {
            channels: SLACK_APP_CHANNELS,
            channelsDone: Math.floor(Math.max(read, 0) * SLACK_APP_CHANNELS),
            channelName: "",
            etaSeconds: String(
              Math.ceil((1 - Math.max(read, 0)) * SLACK_BACKFILL_ETA_S),
            ),
            waitingUntil: null,
          }
        : null,
    lastEventAt: null,
    eventsLimitedAt: install?.eventsLimitedAt || null,
    lossyDays: knobs.slackLossyDays || 0,
    switching: !!a.staged,
    deletedAt:
      state === "SLACK_FEED_STATE_INSTALL_GONE" && removed
        ? new Date(removed.at + SLACK_ORPHAN_MS).toISOString()
        : null,
  };
}

/** Why a sync through the app fails: the app removed from Slack. */
function slackAppFailure(c: StoredConnector): string {
  const s = slackStatusOf(c);
  return s.state === "SLACK_FEED_STATE_INSTALL_GONE"
    ? `Helix Foundry was removed from ${s.teamName}: add it again in Connectors › Slack, or switch this connection to a bot token. Its data is frozen as of its last sync and is deleted on ${(s.deletedAt || "").slice(0, 10)}.`
    : "";
}

/**
 * Flips each switch whose backfill has ended: the connection reads through
 * the app from then, with a full read (its sync).
 */
function flipSlackSwitches() {
  const ends = knobs.slackBackfillMs ?? SLACK_BACKFILL_MS;
  for (const c of connectors.values()) {
    const a = c.slackApp;
    if (!a?.staged || Date.now() < a.boundAt + ends) continue;
    c.source = {
      kind: "slack",
      settings: a.staged,
      secret: "",
      workspaceId: c.workspaceId,
    };
    c.slackApp = { ...a, staged: undefined };
    if (!syncsOf(c.id).some(live)) queueSync(c, false);
  }
}

/**
 * The workspace's install a connection binds to, or the WFE's refusal
 * (slackAppInstall): the feed off here, no install, permissions it lacks,
 * no Slack admin or owner's install.
 */
function slackAppInstall(workspaceId: string) {
  if (!slackFeedOn())
    return foundryPrecondition(
      workspaceId,
      "FOUNDRY_SLACK_FEED_DISABLED",
      "Syncing Slack through Helix Foundry's app isn't available here: use your own Slack app's token",
    );
  const install = slackInstallOf(workspaceId);
  if (!install)
    return foundryPrecondition(
      workspaceId,
      "FOUNDRY_SLACK_APP_NOT_INSTALLED",
      "Add Helix Foundry to Slack from Connectors › Slack first",
    );
  if (install.missingScopes?.length)
    return foundryPrecondition(
      workspaceId,
      "FOUNDRY_SLACK_APP_SCOPES",
      "Helix Foundry needs new Slack permissions to sync channels: add it to Slack again from Connectors › Slack",
    );
  if (!install.installerAdmin)
    return foundryPrecondition(
      workspaceId,
      "FOUNDRY_SLACK_APP_ADMIN",
      "A Slack workspace admin or owner must add Helix Foundry to Slack before it can sync channels",
    );
  return { teamId: install.teamId!, teamName: install.teamName! };
}

/** A binding refused for a notice that isn't the current one. */
const noticeRefusal = (workspaceId: string) =>
  foundryPrecondition(
    workspaceId,
    "FOUNDRY_SLACK_APP_NOTICE",
    "Read and accept Helix Foundry's current storage notice to sync Slack through its app",
  );

/** Another connection of the workspace that reads through the app: IN_USE. */
function slackInUse(workspaceId: string, except?: StoredConnector) {
  const other = [...connectors.values()].find(
    (o) => o.workspaceId === workspaceId && o.slackApp && o !== except,
  );
  if (!other) return undefined;
  const reply = foundryPrecondition(
    workspaceId,
    "FOUNDRY_SLACK_APP_IN_USE",
    `${other.name} already reads this Slack workspace`,
  );
  (reply.body.details[0]!.metadata as Record<string, string>).connector_id =
    other.id;
  return reply;
}

/** The Slack kind's setup, for `m`: where the feed is on. */
function slackSetup(m: Membership): SlackConnectorSetup | undefined {
  if (!slackFeedOn()) return undefined;
  const install = slackInstallOf(m.workspaceId);
  return {
    install: install || null,
    canInstall: canInstallSlack(m),
    inUseByConnectorId:
      [...connectors.values()].find(
        (c) => c.workspaceId === m.workspaceId && c.slackApp,
      )?.id || "",
    installerAdmin: !!install?.installerAdmin,
    noticeVersion: SLACK_NOTICE_VERSION,
  };
}

// A create's sync_every_seconds, checked as the backend's scheduleUpdate
// checks it before testing anything: "-1" manual only, "0" the plan's
// interval, else between the plan's shortest and 30 days. A connector its
// source pushes to has none. Answers the choice, undefined for none, or the
// refusal.
function syncEvery(
  workspaceId: string,
  body:
    | { config?: Record<string, any>; syncEverySeconds?: unknown }
    | undefined,
): string | undefined | MockReply {
  const every = body?.syncEverySeconds;
  if (every === undefined || every === null) return undefined;
  const config = body?.config || {};
  if (
    "events" in config ||
    "clay" in config ||
    "sharepointServer" in config ||
    config.slack?.helixApp
  )
    return fail(
      "INVALID_ARGUMENT",
      "this connection syncs as its source sends data: it has no sync interval to set",
    );
  return syncEveryValue(workspaceId, every);
}

/**
 * A sync_every_seconds as scheduleUpdate checks it (CreateConnector's, a
 * sign-in's finish): the choice, undefined for none, or the refusal.
 */
export function syncEveryValue(
  workspaceId: string,
  every: unknown,
): string | undefined | MockReply {
  if (every === undefined || every === null) return undefined;
  const seconds = Number(every);
  // Each plan's shortest, and as Go writes it.
  const [plan, shortest, written] = isFoundryMax(workspaceId)
    ? (["Max", 900, "15m0s"] as const)
    : isFoundryPro(workspaceId)
      ? (["Pro", 3600, "1h0m0s"] as const)
      : (["Free", 86400, "24h0m0s"] as const);
  if (!Number.isInteger(seconds) || seconds < -1 || seconds > 30 * 86400)
    return fail(
      "INVALID_ARGUMENT",
      `sync_every_seconds must be -1, 0 or between ${shortest} and ${30 * 86400}`,
    );
  if (seconds > 0 && seconds < shortest)
    return fail(
      "INVALID_ARGUMENT",
      `Foundry ${plan} syncs at most every ${written}`,
    );
  return String(seconds);
}

/** CreateConnector with helixApp: bound to the install, its first sync queued. */
function createSlackApp(workspaceId: string, name: string, config: any) {
  if (Number(config.slack.helixApp.noticeVersion) !== SLACK_NOTICE_VERSION)
    return noticeRefusal(workspaceId);
  const install = slackAppInstall(workspaceId);
  if ("status" in install) return install;
  const tested = testSource(workspaceId, config);
  if ("status" in tested) return tested;
  const inUse = slackInUse(workspaceId);
  if (inUse) return inUse;
  const at = now();
  const c: StoredConnector = {
    id: id("conn"),
    workspaceId,
    kind: "slack",
    name,
    source: tested.source,
    createdAt: at,
    updatedAt: at,
    slackApp: {
      ...install,
      noticeVersion: SLACK_NOTICE_VERSION,
      boundAt: Date.now(),
    },
  };
  connectors.set(c.id, c);
  queueSync(c, false);
  return ok({
    connector: toConnector(c),
    discovery: discoveryJson(tested.discovery),
  } satisfies ConnectorResponse);
}

/**
 * UpdateConnector of a Slack connection through the app, or switching to
 * it (updateSlackConnector): back to a token; a token's switch, staged;
 * staged, its settings, or the flip with helixApp.now; through the app,
 * its settings (another Slack workspace binds again, with the notice).
 * What to store, or the WFE's refusal.
 */
function updateSlackApp(
  c: StoredConnector,
  config: any,
):
  | {
      source: Source;
      slackApp: StoredConnector["slackApp"] | null;
      discovery?: ConnectorDiscovery;
    }
  | MockReply {
  const ws = c.workspaceId,
    sl = config.slack || {},
    token = String(sl.botToken || "").trim(),
    app = sl.helixApp as { noticeVersion?: number; now?: boolean } | undefined;
  const busy = () =>
    syncsOf(c.id).some(live)
      ? fail(
          "FAILED_PRECONDITION",
          "a sync of this connector is queued or running; change its settings once the sync ends",
        )
      : undefined;
  if (!app && token) {
    const tested = testSource(ws, {
      slack: { botToken: token, historyDays: sl.historyDays },
    });
    if ("status" in tested) return tested;
    return (
      busy() || {
        source: tested.source,
        slackApp: null,
        discovery: tested.discovery,
      }
    );
  }
  if (app && Number(app.noticeVersion) !== SLACK_NOTICE_VERSION)
    return noticeRefusal(ws);
  const install = slackAppInstall(ws);
  if ("status" in install) return install;
  const rebind = !c.slackApp || c.slackApp.teamId !== install.teamId;
  if (rebind && !app) return noticeRefusal(ws);
  const tested = testSource(ws, {
    slack: {
      historyDays: sl.historyDays,
      helixApp: {
        noticeVersion: app?.noticeVersion || c.slackApp!.noticeVersion,
      },
    },
  });
  if ("status" in tested) return tested;
  const inUse = rebind && slackInUse(ws, c);
  if (inUse) return inUse;
  const bound = rebind
    ? { ...install, noticeVersion: SLACK_NOTICE_VERSION, boundAt: Date.now() }
    : c.slackApp!;
  // From a token, or still switching: it syncs by its token until the flip.
  if ((!c.slackApp || c.slackApp.staged) && !app?.now)
    return (
      busy() || {
        source: c.source,
        slackApp: { ...bound, staged: tested.source.settings },
        discovery: tested.discovery,
      }
    );
  const changed =
    JSON.stringify(tested.source.settings) !==
    JSON.stringify(c.source.settings);
  return (
    (changed && busy()) || {
      source: tested.source,
      slackApp: { ...bound, staged: undefined },
      discovery: tested.discovery,
    }
  );
}

/**
 * A message Slack sends the workspace's app (POST /__mock/slack/feed): kept
 * for its Slack connection through the app, which syncs it.
 */
export function slackFeedPost(body: {
  channel?: string;
  text?: string;
  workspaceId?: string;
}): MockReply {
  const ws = body.workspaceId || "ws_acme";
  flipSlackSwitches();
  const c = [...connectors.values()].find(
    (x) => x.workspaceId === ws && x.slackApp && !x.slackApp.staged,
  );
  if (!c)
    return fail(
      "FAILED_PRECONDITION",
      "no Slack connection reads through the app here",
    );
  const channel = addSlackFeedMessage(ws, body.channel || "", body.text || "");
  if (!channel)
    return fail("INVALID_ARGUMENT", "the app is in no such channel");
  if (!syncsOf(c.id).some(live)) queueSync(c, false);
  return ok({ channel });
}

// A test's or a save's discovery, its tables the connector leaves out
// marked (the WFE's markExcluded).
const discoveryJson = (
  d: ConnectorDiscovery,
  excluded: readonly string[] = [],
): ConnectorDiscovery => ({
  tables: (d.tables || []).map((t) => ({
    name: t.name,
    columns: (t.columns || []).map((col) => ({
      name: col.name,
      type: col.type || "",
      nullable: !!col.nullable,
    })),
    primaryKey: t.primaryKey || [],
    foreignKeys: t.foreignKeys || [],
    format: t.format || "",
    fileCount: t.fileCount || 0,
    bytes: t.bytes || "0",
    preview: t.preview || [],
    problem: t.problem || "",
    ...(t.estimatedRows === undefined
      ? {}
      : { estimatedRows: t.estimatedRows }),
    ...(excluded.includes(t.name) ? { excluded: true } : {}),
  })),
  unavailable: d.unavailable || [],
  maxBytes: d.maxBytes || "0",
  warnings: d.warnings || [],
  maxRows: String(MAX_ROWS_PER_TABLE),
});

const sourceFailure = (e: SourceError) => fail(e.code, e.message);

// testSource: the settings check, then discovery. A
// signed-in connector's (`signIn`) reads with the broker's token.
export function testSource(
  workspaceId: string,
  config: unknown,
  signIn = false,
): { source: Source; discovery: ConnectorDiscovery } | MockReply {
  const prepared = prepare(config, workspaceId, signIn);
  if ("code" in prepared) return sourceFailure(prepared);
  // The WFE's requireLogCapture: CDC reads the log, which only Max allows.
  const settings = prepared.settings as Record<
    string,
    { cdc?: { enabled?: boolean } } | undefined
  >;
  if (
    (settings.postgres?.cdc?.enabled || settings.mysql?.cdc?.enabled) &&
    !isFoundryMax(workspaceId)
  )
    return proRequired(workspaceId, "change data capture needs Foundry Max");
  const found = discover(prepared);
  if ("code" in found) return sourceFailure(found);
  return {
    source: { ...prepared, settings: found.settings },
    discovery: found.discovery,
  };
}

// CreateEventSource's checks, which a rename passes too: a workspace's API
// sources have names of their own, compared as the WFE's column compares
// them (MySQL's default collation, blind to case and accents), and it has at
// most MAX_EVENT_SOURCES. The oldest source with the name is the one named.
const MAX_EVENT_SOURCES = 20;
const sameName = (a: string, b: string) =>
  a.localeCompare(b, "en", { sensitivity: "base" }) === 0;
function eventSourceRefusal(
  workspaceId: string,
  name: string,
  renamed?: StoredConnector,
): MockReply | undefined {
  const others = [...connectors.values()].filter(
    (c) =>
      c.workspaceId === workspaceId && takesPieces(c.kind) && c !== renamed,
  );
  const same = others.find((c) => sameName(c.name, name));
  if (same)
    return fail(
      "ALREADY_EXISTS",
      `the API source ${same.id} already has this name; choose another${renamed ? "" : ", or send to that source"}`,
    );
  if (!renamed && others.length >= MAX_EVENT_SOURCES)
    return fail(
      "RESOURCE_EXHAUSTED",
      `a workspace has at most ${MAX_EVENT_SOURCES} API sources: delete one first`,
    );
  return undefined;
}

function connectorName(raw: unknown): string | MockReply {
  const name = String(raw ?? "").trim();
  return name && name.length <= 120
    ? name
    : fail("INVALID_ARGUMENT", "name must be 1 to 120 characters");
}

// Reading needs membership; changing needs owner or admin.
export function access(
  req: MockRequest,
  manage: boolean,
): MockReply | undefined {
  applyBreaks();
  flipSlackSwitches();
  const m = membership(req.params.workspaceId!, req.principal.user.id);
  if (isReply(m)) return m;
  if (manage && m.role === "WORKSPACE_ROLE_MEMBER")
    return fail("PERMISSION_DENIED", "permission denied");
  return undefined;
}

export function load(
  req: MockRequest,
  id: string,
): StoredConnector | MockReply {
  const c = connectors.get(id);
  return c && c.workspaceId === req.params.workspaceId
    ? c
    : fail("NOT_FOUND", "connector not found");
}
export const isConnector = (
  x: StoredConnector | MockReply,
): x is StoredConnector => "source" in x;

const BASE = "/v1/workspaces/{workspaceId}/foundry" as const;

export const dataRoutes: MockRoute[] = [
  {
    method: "GET",
    path: `${BASE}/connector-kinds`,
    handle: (req) => {
      const denied = access(req, false);
      if (denied) return denied;
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      const slack = isReply(m) ? undefined : slackSetup(m);
      return ok({
        kinds: kinds.map((k) => ({
          kind: k.name,
          displayName: k.displayName,
          signIn: signInOffered(k.name),
          // The setup oneof: set for s3 (and redshift, whose roles trust
          // the same principal) where role access is configured,
          // and for GitHub where it signs in.
          ...((k.name === "s3" || k.name === "redshift") &&
          s3Setup(req.params.workspaceId!)
            ? { s3: s3Setup(req.params.workspaceId!) }
            : {}),
          ...(k.name === "github" && signInOffered(k.name)
            ? { github: { installUrl: GITHUB_APP_INSTALL_URL } }
            : {}),
          // And for Slack where a connection may read through Helix's app.
          ...(k.name === "slack" && slack ? { slack } : {}),
        })),
      } satisfies ListConnectorKindsResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}/connectors:test`,
    handle: (req) => {
      const denied = access(req, true);
      if (denied) return denied;
      const config = structuredClone(req.body?.config ?? {}),
        leftOut = takeLeftOut(config),
        refused = exclusionRefusal(kindOf(config), config, leftOut);
      if (refused) return refused;
      // Through Helix's Slack app, the workspace's install is tested.
      if (config.slack?.helixApp) {
        const install = slackAppInstall(req.params.workspaceId!);
        if ("status" in install) return install;
      }
      const tested = testSource(req.params.workspaceId!, config);
      if ("status" in tested) return tested;
      // A test only marks what it would leave out: names are checked once
      // saved, against the connector's own.
      return ok({
        discovery: discoveryJson(tested.discovery, leftOut),
        config: {
          ...responseConfig(tested.source.settings),
          ...(leftOut?.length ? { excludedTables: { tables: leftOut } } : {}),
        },
      } satisfies TestConnectorResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/connectors`,
    // needsSignIn: only those whose account needs signing in again,
    // without their tables or syncs.
    handle: (req) =>
      access(req, false) ||
      ok({
        connectors:
          req.query.get("needsSignIn") === "true"
            ? [...connectors.values()]
                .filter(
                  (c) =>
                    c.workspaceId === req.params.workspaceId &&
                    !!c.account?.broken,
                )
                .map((c) => ({ ...toConnector(c), tables: [], lastSync: null }))
            : workspaceConnectors(req.params.workspaceId!),
      } satisfies ListConnectorsResponse),
  },
  {
    method: "POST",
    path: `${BASE}/connectors`,
    handle: (req) => {
      const denied = access(req, true);
      if (denied) return denied;
      const name = connectorName(req.body?.name);
      if (typeof name !== "string") return name;
      const config = structuredClone(req.body?.config ?? {}),
        leftOut = takeLeftOut(config),
        cannot = exclusionRefusal(kindOf(config), config, leftOut);
      if (cannot) return cannot;
      const every = syncEvery(req.params.workspaceId!, req.body);
      if (typeof every !== "string" && every) return every;
      if (config.slack?.helixApp)
        return createSlackApp(req.params.workspaceId!, name, config);
      const tested = testSource(req.params.workspaceId!, config);
      if ("status" in tested) return tested;
      const refused =
        takesPieces(tested.source.kind) &&
        eventSourceRefusal(req.params.workspaceId!, name);
      if (refused) return refused;
      const excluded = checkLeftOut(
        tested.source.kind,
        leftOut,
        tested.discovery,
      );
      if (!Array.isArray(excluded)) return excluded;
      // An API source's declared fields are its schema, and its text field
      // is locked as a string in it, from the start.
      const connectorId = id("conn"),
        settings = pieceSettings(tested.source.settings),
        lock =
          settings &&
          settleFields(connectorId, {
            fields: config.events?.fields,
            textField: settings.textField,
          });
      if (lock && typeof lock !== "function") return lock;
      const at = now();
      const c: StoredConnector = {
        id: connectorId,
        workspaceId: req.params.workspaceId!,
        kind: tested.source.kind,
        name,
        source: tested.source,
        createdAt: at,
        updatedAt: at,
        ...(excluded.length ? { excluded } : {}),
        ...(every ? { every } : {}),
      };
      connectors.set(c.id, c);
      lock?.();
      return ok({
        connector: toConnector(c),
        discovery: discoveryJson(tested.discovery, excluded),
      } satisfies ConnectorResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/connectors/{id}`,
    handle: (req) => {
      const c = access(req, false) || load(req, req.params.id!);
      return isConnector(c)
        ? ok({ connector: toConnector(c), discovery: null })
        : c;
    },
  },
  {
    method: "PATCH",
    path: `${BASE}/connectors/{id}`,
    handle: (req) => {
      const c = access(req, true) || load(req, req.params.id!);
      if (!isConnector(c)) return c;
      const body = (req.body || {}) as { name?: unknown; config?: unknown };
      let name: string | undefined, discovery: ConnectorDiscovery | undefined;
      if (body.name !== undefined) {
        const checked = connectorName(body.name);
        if (typeof checked !== "string") return checked;
        name = checked;
      }
      let source: Source | undefined,
        // An API source's new text field: its lock, stored with the rest.
        textChanged = false,
        lock: (() => void) | undefined,
        // Slack through Helix's app: its binding to store (null: none).
        slackApp: StoredConnector["slackApp"] | null | undefined,
        // The tables it leaves out: as asked (undefined keeps them), then
        // as stored once checked against its test.
        leftOut: string[] | undefined,
        excluded = [...(c.excluded ?? [])];
      if (body.config !== undefined && body.config !== null) {
        // A blank credential keeps the stored one.
        const config = structuredClone(body.config) as Record<string, any>;
        leftOut = takeLeftOut(config);
        const cannot = exclusionRefusal(c.kind, config, leftOut);
        if (cannot) return cannot;
        // protojson's field: sap_hana's is sapHana.
        const key = c.kind.replace(/_([a-z])/g, (_, l: string) =>
          l.toUpperCase(),
        );
        const kind = Object.keys(config)[0];
        if (kind && kind !== key)
          return fail(
            "INVALID_ARGUMENT",
            "a connector's kind cannot change; create a new connector",
          );
        // Notion's pages mode left out keeps the stored one, as the WFE's
        // keepUnset does: an older client never widens it unasked. Nor does
        // one that doesn't know Google's PDF set per folder, or how Amazon
        // S3 reads a JSON file that is one object, change it.
        if (
          c.kind === "notion" &&
          config.notion &&
          config.notion.pages === undefined &&
          "notion" in c.source.settings
        )
          config.notion.pages =
            c.source.settings.notion.pages || "NOTION_PAGES_UNSPECIFIED";
        if (
          c.kind === "google" &&
          config.google?.driveFolders &&
          config.google.driveFolders.pdfSetPerFolder === undefined &&
          "google" in c.source.settings
        )
          config.google.driveFolders.pdfSetPerFolder =
            c.source.settings.google.driveFolders?.pdfSetPerFolder;
        if (
          c.kind === "s3" &&
          config.s3 &&
          config.s3.wholeRecords === undefined &&
          "s3" in c.source.settings
        )
          config.s3.wholeRecords = !!c.source.settings.s3.wholeRecords;
        if (takesPieces(c.kind)) {
          // UpdateEventSource, under the lock sends take: the description
          // and the text field, each only when sent, and an update that
          // sets neither, nor a name, is refused. A description alone is
          // never barred by a live sync, and tests or queues nothing. A
          // text field that changes is locked as a string and queues one
          // full sync, which re-renders the newest pieces; it waits for a
          // live sync to end. Its fields' other types, cursor and next sync
          // are never written.
          const prepared = prepare(config, c.workspaceId);
          if ("code" in prepared) return sourceFailure(prepared);
          const held: PieceSettings = pieceSettings(c.source.settings) || {},
            asked: PieceSettings =
              (prepared.kind === c.kind && pieceSettings(prepared.settings)) ||
              {};
          textChanged =
            asked.textField !== undefined &&
            asked.textField !== (held.textField || "");
          if (textChanged && syncsOf(c.id).some(live))
            return fail(
              "FAILED_PRECONDITION",
              "a sync of this API source is running; change its text field in a minute",
            );
          const settled = settleFields(c.id, {
            fields: config.events?.fields,
            held: held.textField,
            textField: textChanged ? asked.textField : undefined,
          });
          if (typeof settled !== "function") return settled;
          lock = settled;
          if (
            asked.description !== undefined ||
            asked.textField !== undefined ||
            asked.keyColumn !== undefined ||
            asked.idField !== undefined ||
            config.events?.fields?.length
          )
            source = {
              ...c.source,
              settings:
                c.kind === "clay"
                  ? { clay: { ...held, ...asked } }
                  : { events: { ...held, ...asked } },
            };
        } else if (
          c.kind === "slack" &&
          (c.slackApp || config.slack?.helixApp)
        ) {
          // Back to a token it leaves out what the save says, checked
          // against the token's test; through the app, or switching to
          // it, it reads every table (updateSlackConnector).
          const toToken =
            !config.slack?.helixApp &&
            !!String(config.slack?.botToken || "").trim();
          if (!toToken && leftOut?.length)
            return fail("INVALID_ARGUMENT", SLACK_APP_READS_EVERY_TABLE);
          const updated = updateSlackApp(c, config);
          if ("status" in updated) return updated;
          if (toToken) {
            const checked = checkLeftOut(
              "slack",
              leftOut,
              updated.discovery!,
              c.excluded,
            );
            if (!Array.isArray(checked)) return checked;
            excluded = checked;
          } else excluded = [];
          source = updated.source;
          slackApp = updated.slackApp;
          discovery = updated.discovery;
        } else if (c.account) {
          // Signed in: no key to change, the broker's token re-tests it,
          // and only the account's member widens what it reads.
          const part = config[c.kind] || (config[c.kind] = {});
          if (
            part.token ||
            part.apiKey ||
            part.botToken ||
            part.serviceAccountKey
          )
            return fail(
              "FAILED_PRECONDITION",
              `this connector signs in with ${kindName(c.kind)}: sign it in again instead`,
            );
          if (c.account.broken)
            return refusedFor("ACCOUNT_NEEDS_SIGN_IN", brokenMessage(c));
          const prepared = prepare(config, c.workspaceId, true);
          if ("code" in prepared) return sourceFailure(prepared);
          if (
            widensReach(c.source.settings, prepared.settings) &&
            req.principal.user.id !== c.account.userId
          )
            return refusedFor(
              "ACCOUNT_OWNER_ONLY",
              c.kind === "posthog"
                ? `Only ${connectedBy(c, c.account)} can change its project: ${c.name} reads with their ${kindName(c.kind)} access`
                : c.kind === "notion"
                  ? `Only ${connectedBy(c, c.account)} can add tables, sync every table or read every shared page: ${c.name} reads with their ${kindName(c.kind)} access. You can narrow them`
                  : `Only ${connectedBy(c, c.account)} can ${c.kind === "google" ? "add Drive folders" : "add repositories"}, or read every one: ${c.name} reads with their ${kindName(c.kind)} access. You can narrow them`,
            );
          const tested = testSource(c.workspaceId, config, true);
          if ("status" in tested) return tested;
          const checked = checkLeftOut(
            c.kind,
            leftOut,
            tested.discovery,
            c.excluded,
          );
          if (!Array.isArray(checked)) return checked;
          // Syncing a table left out again reads more with the member's
          // access, which only they may do.
          if (
            req.principal.user.id !== c.account.userId &&
            (c.excluded ?? []).some((t) => !checked.includes(t))
          )
            return refusedFor(
              "ACCOUNT_OWNER_ONLY",
              `Only ${connectedBy(c, c.account)} can sync a table ${c.name} leaves out: it reads with their ${kindName(c.kind)} access. You can leave more out`,
            );
          excluded = checked;
          if (
            (JSON.stringify(tested.source.settings) !==
              JSON.stringify(c.source.settings) ||
              changedTables(excluded, c.excluded)) &&
            syncsOf(c.id).some(live)
          )
            return fail(
              "FAILED_PRECONDITION",
              "a sync of this connector is queued or running; change its settings once the sync ends",
            );
          source = tested.source;
          discovery = tested.discovery;
        } else {
          const part = config[key] || (config[key] = {});
          let kept = false;
          // S3 keeps it only in key mode: a role stores no secret, so moving
          // to one drops the old key.
          if (c.kind === "s3") {
            if (part.keys && !part.keys.secretAccessKey)
              part.keys.secretAccessKey = c.source.secret;
          } else if (c.kind === "redshift") {
            // As S3: a role stores no password, so moving to one drops it.
            kept = !!part.password && !part.password.password;
            if (kept) part.password.password = c.source.secret;
          } else if (c.kind === "amazon_seller") {
            // Both blank keep the stored pair; one alone is refused.
            kept = !part.clientSecret && !part.refreshToken;
            if (kept) Object.assign(part, amazonSecretPair(c.source.secret));
          } else if (c.kind === "ebay") {
            // Every secret blank keeps the stored one; any typed replaces
            // it whole, as EbaySecret seals them together.
            kept =
              !part.clientSecret &&
              !part.refreshToken &&
              !part.signingPrivateKey &&
              !part.signingJwe;
            if (kept) Object.assign(part, ebaySecretParts(c.source.secret));
          } else if (c.kind === "databricks") {
            // The secret sits in the auth the request chose: an OAuth
            // secret or a token.
            const auth = part.oauth || part.token,
              field = part.oauth ? "clientSecret" : "token";
            kept = !!auth && !auth[field];
            if (kept) auth[field] = c.source.secret;
          } else {
            const field = secretFields[c.kind] ?? "apiKey";
            // A MongoDB password may come in its connection string.
            kept =
              !part[field] &&
              !(
                c.kind === "mongodb" &&
                mongoURI(part.connectionString || "")?.password
              );
            if (kept) part[field] = c.source.secret;
          }
          const tested = testSource(c.workspaceId, config);
          if ("status" in tested) return tested;
          // As the backend's connector.Targeted: a kept credential goes only
          // to the server it was entered for (a database's host, port, TLS
          // and CA (Oracle's certificate DN too), PostHog's region and host, a Snowflake account,
          // Salesforce's org and app, an Atlassian site, Microsoft 365's
          // and Power BI's tenant and app, a Databricks workspace and who signs in to it, a MongoDB deployment's hosts and CA, a Convex deployment,
          // a Shopify store and its app's Client ID, an Amazon seller's region and app).
          const target = (settings: ConnectorConfig) => {
            const s: Record<string, any> = Object.values(settings)[0] || {};
            // DealHub's token goes to its host alone, whatever its client ID.
            if ("dealhub" in settings) return JSON.stringify([s.host]);
            if ("rest" in settings) {
              const { url, auth } = JSON.parse(s.definitionJson);
              return JSON.stringify([new URL(url).origin, auth]);
            }
            if ("microsoftAds" in settings)
              return JSON.stringify([s.customerId, s.accountId]);
            return JSON.stringify([
              s.workspaceUrl,
              s.deploymentUrl,
              s.oauth?.clientId,
              !!s.token,
              s.host,
              s.port,
              s.disableTls,
              s.ca,
              s.serverCertDn,
              s.region,
              s.account,
              s.myDomain,
              s.consumerKey,
              s.shop,
              s.siteUrl,
              s.tenantId,
              s.clientId,
              typeof s.connectionString === "string"
                ? mongoURI(s.connectionString)?.hosts
                : undefined,
            ]);
          };
          if ("rest" in tested.source.settings && "rest" in c.source.settings) {
            // Only what doesn't change a row (RESTWindowChanged).
            const [next, previous] = [tested.source, c.source].map((source) => {
              const { window, ...rest } = JSON.parse(
                (source.settings as { rest: { definitionJson: string } }).rest
                  .definitionJson,
              );
              return {
                windowed: !!window,
                rows: {
                  ...rest,
                  request_limit: 0,
                  allow_empty: false,
                  window: { ...window, days: 0 },
                },
              };
            });
            if (
              (next!.windowed || previous!.windowed) &&
              !isDeepStrictEqual(next, previous)
            )
              return fail(
                "INVALID_ARGUMENT",
                "a REST definition with a window can change only its request_limit, its allow_empty and the window's days; create a new REST connection for anything else",
              );
          }
          if (
            c.kind === "microsoft_ads" &&
            target(tested.source.settings) !== target(c.source.settings)
          )
            return fail(
              "INVALID_ARGUMENT",
              "create a new connection to change the Microsoft Ads account",
            );
          if (
            kept &&
            target(tested.source.settings) !== target(c.source.settings)
          )
            return fail(
              "INVALID_ARGUMENT",
              "these settings connect to a different server; enter the credential again",
            );
          if (
            c.kind === "ebay" &&
            ebaySeller(tested.source.secret) !== ebaySeller(c.source.secret)
          )
            return fail(
              "INVALID_ARGUMENT",
              "this refresh token reads another eBay seller; create a new connection for that seller",
            );
          const checked = checkLeftOut(
            c.kind,
            leftOut,
            tested.discovery,
            c.excluded,
          );
          if (!Array.isArray(checked)) return checked;
          excluded = checked;
          if (
            (JSON.stringify(tested.source.settings) !==
              JSON.stringify(c.source.settings) ||
              changedTables(excluded, c.excluded)) &&
            syncsOf(c.id).some(live)
          )
            return fail(
              "FAILED_PRECONDITION",
              "a sync of this connector is queued or running; change its settings once the sync ends",
            );
          source = tested.source;
          discovery = tested.discovery;
        }
      }
      if (name === undefined && !source)
        return fail(
          "INVALID_ARGUMENT",
          c.kind === "clay"
            ? "set a name, description, text field or key column to update"
            : takesPieces(c.kind)
              ? "set a name, description, text field, id field or fields to update"
              : "set a name or config to update",
        );
      const refused =
        takesPieces(c.kind) &&
        name !== undefined &&
        eventSourceRefusal(c.workspaceId, name, c);
      if (refused) return refused;
      // A staged switch to Slack's app syncs by its token on its schedule,
      // whatever it stops leaving out.
      const moved =
        !takesPieces(c.kind) &&
        !!source &&
        (JSON.stringify(source.settings) !==
          JSON.stringify(c.source.settings) ||
          (changedTables(excluded, c.excluded) && !slackApp?.staged));
      if (name !== undefined) c.name = name;
      // Saving settings or a credential clears a pause, and resumes the
      // connector at once (its next sync due now), as the WFE does.
      const resumed = !!source && !!c.paused;
      if (source) {
        c.source = source;
        delete c.paused;
      }
      if (excluded.length) c.excluded = excluded;
      else delete c.excluded;
      if (slackApp !== undefined) c.slackApp = slackApp || undefined;
      lock?.();
      c.updatedAt = now();
      // Settings that point elsewhere queue a sync, as does a resumed pause
      // and an API source's new text field: its one full sync, no other
      // being live.
      if (((moved || resumed) && !syncsOf(c.id).some(live)) || textChanged)
        queueSync(c, true);
      return ok({
        connector: toConnector(c),
        discovery: discovery ? discoveryJson(discovery, excluded) : null,
      } satisfies ConnectorResponse);
    },
  },
  {
    method: "DELETE",
    path: `${BASE}/connectors/{id}`,
    handle: (req) => {
      const c = access(req, true) || load(req, req.params.id!);
      if (!isConnector(c)) return c;
      if (syncsOf(c.id).some(live))
        return fail(
          "FAILED_PRECONDITION",
          "a sync of this connector is queued or running; delete it once the sync ends",
        );
      connectors.delete(c.id);
      deletedNames.set(c.id, { workspaceId: c.workspaceId, name: c.name });
      tables.delete(c.id);
      dropConnectorDocuments(c.id);
      if (takesPieces(c.kind)) forgetEventSource(c.id);
      if (c.kind === "sharepoint_server") forgetGateway(c.id);
      return ok({});
    },
  },
  {
    method: "POST",
    path: `${BASE}/connectors/{id}:sync`,
    handle: (req) => {
      const c = access(req, true) || load(req, req.params.id!);
      if (!isConnector(c)) return c;
      const { followUp } = (req.body ?? {}) as SyncConnectorRequest;
      if (c.account?.broken)
        return refusedFor("ACCOUNT_NEEDS_SIGN_IN", brokenMessage(c));
      if (takesPieces(c.kind) && followUp)
        return fail(
          "FAILED_PRECONDITION",
          "this source syncs when pieces arrive; it takes no follow-up sync",
        );
      if (takesPieces(c.kind) && !holdsBatches(c.id))
        return fail(
          "FAILED_PRECONDITION",
          "this source syncs when pieces arrive; send some first",
        );
      // A follow-up is the one sync that reads the source no earlier than
      // the request: the live sync while it has never started, else the
      // follow-up every request shares, queued until the live sync ends.
      // The mock reads every table on every sync, so `full` changes nothing.
      const liveSyncs = syncsOf(c.id).filter(live),
        current = liveSyncs.find(
          (s) => !s.follows || !liveSyncs.some((x) => x.id === s.follows),
        );
      if (followUp && current) {
        const next = !current.startedAt
          ? current
          : (liveSyncs.find((s) => s.follows === current.id) ??
            Object.assign(queueSync(c, true), { follows: current.id }));
        return ok({ sync: toSync(next) } satisfies ConnectorSyncResponse);
      }
      if (current)
        return fail(
          "ALREADY_EXISTS",
          "a sync of this connector is already queued or running",
        );
      return ok({
        sync: toSync(queueSync(c, true)),
      } satisfies ConnectorSyncResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/connectors/{connectorId}/syncs`,
    handle: (req) => {
      const c = access(req, false) || load(req, req.params.connectorId!);
      if (!isConnector(c)) return c;
      const asked = Number(req.query.get("limit") || 0),
        limit = Math.min(asked > 0 ? asked : 20, 100);
      return ok({
        syncs: syncsOf(c.id).slice(0, limit).map(toSync),
      } satisfies ListConnectorSyncsResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/connector-syncs/{id}`,
    handle: (req) => {
      const denied = access(req, false);
      if (denied) return denied;
      const s = syncs.find(
        (x) =>
          x.id === req.params.id && x.workspaceId === req.params.workspaceId,
      );
      if (!s) return fail("NOT_FOUND", "sync not found");
      advance(s);
      return ok({ sync: toSync(s) } satisfies ConnectorSyncResponse);
    },
  },
  {
    // The backend's CancelConnectorSync: a live sync ends cancelled at once,
    // writing nothing (the mock writes a sync's tables when it ends), and a
    // follow-up waiting on it starts its clock, as after any end. A second
    // cancel returns it; one that ended otherwise, or a pushed connection's
    // (an API source, a SharePoint Server connection, Slack read through
    // Helix's app), is refused.
    method: "POST",
    path: `${BASE}/connector-syncs/{id}:cancel`,
    handle: (req) => {
      const denied = access(req, true);
      if (denied) return denied;
      const s = syncs.find(
        (x) =>
          x.id === req.params.id && x.workspaceId === req.params.workspaceId,
      );
      if (!s) return fail("NOT_FOUND", "sync not found");
      advance(s);
      const c = connectors.get(s.connectorId);
      if (
        takesPieces(c?.kind || "") ||
        c?.kind === "sharepoint_server" ||
        (c?.slackApp && !c.slackApp.staged)
      )
        return fail(
          "FAILED_PRECONDITION",
          "this connection syncs as its data arrives; its syncs can't be cancelled",
        );
      if (s.status === "CONNECTOR_SYNC_STATUS_CANCELLED")
        return ok({ sync: toSync(s) } satisfies ConnectorSyncResponse);
      if (!live(s))
        return fail("FAILED_PRECONDITION", "the sync has already ended");
      s.status = "CONNECTOR_SYNC_STATUS_CANCELLED";
      s.finishedAt = now();
      return ok({ sync: toSync(s) } satisfies ConnectorSyncResponse);
    },
  },
];

// Acme (on Pro from the billing mock's seed, which runs first) starts with a
// synced Stripe account and a PostgreSQL database, so dev:mock opens on a
// populated Data page.
const SEED_TIME = "2026-10-01T09:00:00.000Z";
function seed() {
  connectors.clear();
  deletedNames.clear();
  syncs.length = 0;
  tables.clear();
  audiences.clear();
  delete knobs.eventSyncMs;
  delete knobs.signIn;
  delete knobs.accountBroken;
  delete knobs.rejectStoredKeys;
  delete knobs.slackBackfillMs;
  delete knobs.slackLossyDays;
  const sources: [string, string, unknown][] = [
    [
      "conn_acme_stripe",
      "Stripe",
      { stripe: { apiKey: "sk_test_51AcmeMockKey4f2a" } },
    ],
    [
      "conn_acme_shop",
      "Shop database",
      {
        postgres: {
          host: "db.acme.example.com",
          database: "shop",
          user: "foundry_readonly",
          password: "mock-only",
        },
      },
    ],
  ];
  for (const [connectorId, name, config] of sources) {
    const tested = testSource("ws_acme", config);
    if ("status" in tested) throw new Error(`mock seed: ${name}`);
    const c: StoredConnector = {
      id: connectorId,
      workspaceId: "ws_acme",
      kind: tested.source.kind,
      name,
      source: tested.source,
      createdAt: SEED_TIME,
      updatedAt: SEED_TIME,
    };
    connectors.set(c.id, c);
    advance(queueSync(c, false, SEED_TIME));
  }
}
onReset(seed);
