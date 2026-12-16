import { randomBytes } from "node:crypto";
import type { IncomingMessage, ServerResponse } from "node:http";
import type {
  CreateDirectoryPortalLinkRequest,
  CreateServiceCredentialRequest,
  DirectoryIssue,
  CreateServiceCredentialResponse,
  FoundryAccessChange,
  FoundryAccessGrant,
  FoundryAccessTarget,
  FoundryLoadAccessInputs,
  FoundryOntologyAccess,
  FoundryPrincipal,
  FoundryPrincipalKind,
  FoundryTeam,
  FoundryTeamRequest,
  FoundryTeamResponse,
  GetMyFoundryAccessResponse,
  ListFoundryAccessResponse,
  ListFoundrySourceAudiencesResponse,
  ListServiceCredentialsResponse,
  PreviewFoundryAccessChangeResponse,
  ServiceCredential,
  SetFoundryAccessGrantsRequest,
  SetFoundryAccessGrantsResponse,
  SetFoundryMemberRestrictedResponse,
  WorkspaceDirectory,
} from "../../src/shared/wfe";
import { parseAgentEnrichments } from "../../src/web/areas/ontology/model";
import type { HeldRows, Visibility } from "../graph/view";
import { escape, page, send } from "../pages";
import {
  fail,
  id,
  now,
  ok,
  type MockGrantee,
  type MockGranteeLoad,
  type MockSeen,
  type MockReply,
  type MockRequest,
  type MockRoute,
} from "../http";
import {
  config,
  db,
  isReply,
  membership,
  onReset,
  type Membership,
} from "../state";
import { connectorAudiences, workspaceConnectors } from "./data";
import { gatewayItem } from "./gateway";
import {
  ACME_GENERAL,
  documentSet,
  documentSets,
  documentSource,
  loadDocumentIds,
  setConnector,
} from "./documents";
import { loadPropDecisions, servableLoad } from "./loads";
import { ontologyById, workspaceOntologies } from "./ontologies";
import { sourceId } from "./ontology-agent";
import { ontologyVersion, versionInputs, versionScope } from "./ontology";
import {
  manages,
  memberDirectory,
  onMemberLeft,
  queryReads,
  rawAccess,
} from "./workspaces";

// Foundry's source grants (backend/access, backend/api/access*.go) and the
// WFE's agents' keys (service credentials), with the backend's rules and
// messages.
//
// Owners and admins grant a principal (a member, a team, or an agent's key)
// sources: a connector (its tables now and later, and the sets it owns), one
// table, a document set, or People enrichment. A load holds its version's
// generation's tables and table files, the sets its documents and table
// files are in now, and People enrichment when it applied profiles; one
// whose version has no generation holds what nothing covers (uncoverable).
// The mock's review decisions come from the load's own documents, so they
// add no set. A grantee reads the part of an ontology's current load its
// grants (its own and its teams') hold, all of it while they cover all of it,
// and nothing of a load whose inputs can't be told.
//
// Who is a grantee (`guarded`, the backend's authorize, run on every
// Foundry route): a member restricted in the request's workspace, on every
// Foundry call while their role is member (Founder shows them only the
// threads whose grants they still hold: `targets`, `holdsAll`); and a member without
// database query access (./workspaces.ts queryReads) on the routes the WFE
// gates on it (reading a load's graph, questions, review decisions), which
// the WFE sends on as a grantee. Founder's routes aren't gated on it: the
// WFE admits every member there, so only a restricted member talks to
// Founder as a grantee, read only (./agent.ts). A grantee gets
// PERMISSION_DENIED from every route the rules don't admit, NOT_FOUND for an
// ontology its grants hold nothing of (a member who is only missing query
// access gets the WFE's own 403, since it may see the ontology), and
// handlers answer only what it holds (MockRequest.grantee): its ontologies, their current loads and versions (as ../graph/view.ts projects
// them, of a load it holds only some of), its own questions, and the
// documents those loads hold in sets it holds (their text, never their
// bytes). The mock's agents' keys authenticate nothing, so no call comes as
// one.
//
// Sources are the limit (the store and SetFoundryAccessGrants): a member given
// any, or on a team given any, is restricted to them and stays so once they
// go, until someone lifts it, which holding any refuses. An owner, an admin or
// a member with raw access is given none, nor can one with raw access join a
// team holding some.
//
// A team synced from a directory group (the host's directory sync, SCIM
// through WorkOS; the store's SyncFoundryDirectoryTeams) has the group's name
// and members, so updating or deleting it is refused, and it doesn't count
// toward the workspace's 100 teams. Grants given to one leave out its plain
// members with raw access, whom they can't confine, instead of refusing, and
// restrict the rest. `POST /__mock/config {"directoryTeams": true}` syncs
// Acme's Okta directory until the next reset: Engineering (Ada and Alan) and
// Finance (Alan and Eve), so giving either sources leaves Alan out.
//
// A source's own permissions narrow what grants give (see "sharing" below):
// a grantee given a Slack connection, or a set it writes, reads only its
// Conversations documents of the channels Slack shares with their email,
// its tables only while that is every channel, and none of it while its
// channels are unknown; `GET .../access/sources` says, for owners and
// admins, what each Slack connection's last sync read of them.
//
// Acme starts with Eve restricted, holding the General set, and one agent's
// key holding nothing. A key's token is shown once, when it is made, and
// accepted nowhere; revoking a key deletes its grants, deleting a team its
// grants, and a grant of a connector or set that is gone is dropped.

type Principal = { kind: FoundryPrincipalKind; id: string };
type StoredGrant = {
  id: string;
  workspaceId: string;
  principal: Principal;
  target: FoundryAccessTarget;
  createdByUserId: string;
  createdAt: string;
};
type StoredTeam = {
  id: string;
  workspaceId: string;
  name: string;
  memberUserIds: string[];
  createdByUserId: string;
  createdAt: string;
  // Set on a team synced from a directory group.
  directory?: {
    directoryId: string;
    groupId: string;
    provider: string;
    leftOutUserIds: string[];
  };
};
type StoredCredential = ServiceCredential & { workspaceId: string };
/** What a load holds, as far as grants go (access.Inputs). */
type Inputs = {
  tables: { connectorId: string; table: string }[];
  sets: { setId: string; connectorId: string }[];
  enrichment: boolean;
  uncoverable: boolean;
};

const state = {
  grants: [] as StoredGrant[],
  teams: [] as StoredTeam[],
  // Restricted members, as `${workspaceId}\u001f${userId}`.
  restricted: new Set<string>(),
  credentials: [] as StoredCredential[],
  // Principals whose Usage permission (workflows on the wire) is off, as
  // `${workspaceId}\u001f${principalKey}`; on for everyone else.
  workflowsOff: new Set<string>(),
  // Service credentials whose Syncs permission is on, as
  // `${workspaceId}\u001f${principalKey}`, in the order it was turned on;
  // off for every other principal.
  syncsOn: new Set<string>(),
};
const restrictedKey = (ws: string, userId: string) => `${ws}\u001f${userId}`;
const restrict = (ws: string, userIds: string[]) =>
  userIds.forEach((u) => state.restricted.add(restrictedKey(ws, u)));
const RAW_ACCESS =
  "this member can write a project or query its databases outside Foundry; take that access away in the Helix dashboard first";
const TEAM_RAW_ACCESS =
  "a member of this team can write a project or query its databases outside Foundry; take that access away in the Helix dashboard, or take them off the team, first";
/** A member's refusal to be confined to grants (restrictable), if any. */
const unconfinable = (ws: string, userId: string) => {
  const member = db.memberships.find(
    (x) => x.workspaceId === ws && x.userId === userId,
  );
  if (!member) return fail("NOT_FOUND", "member not found");
  if (member.role !== "WORKSPACE_ROLE_MEMBER")
    return fail(
      "FAILED_PRECONDITION",
      "only a member can be restricted: owners and admins see everything",
    );
  return rawAccess(member)
    ? fail("FAILED_PRECONDITION", RAW_ACCESS)
    : undefined;
};
/** These team members' plain members with raw access (unconfinable). */
const rawMembers = (ws: string, userIds: string[]) =>
  db.memberships
    .filter(
      (x) =>
        x.workspaceId === ws &&
        userIds.includes(x.userId) &&
        x.role === "WORKSPACE_ROLE_MEMBER" &&
        rawAccess(x),
    )
    .map((x) => x.userId);
/** Whether any of these team members has raw access (teamRestrictable). */
const anyRaw = (ws: string, userIds: string[]) =>
  rawMembers(ws, userIds).length > 0;
/** A synced team's refusal of a change to its name or members (notSynced). */
const synced = (t: StoredTeam) =>
  t.directory &&
  fail(
    "FAILED_PRECONDITION",
    `this team is synced from ${t.directory.provider || "your directory"}: change its name and members there`,
  );

const knobs = config as typeof config & {
  directoryTeams?: boolean;
  directoryEntitled?: boolean;
  directorySettingUp?: boolean;
  directoryReadFailures?: number;
  directoryIssues?: DirectoryIssue[];
  directorySyncMs?: number;
  directoryRoles?: boolean;
};
// Whether Acme's directory has been synced since the reset, when last, and
// until when a sync asked for now runs.
let directorySynced = false,
  directorySyncedAt: string | undefined,
  directoryPendingUntil = 0;
// Where each workspace's Admin Portal link goes back to.
const portalReturns = new Map<string, string>();
/**
 * SyncFoundryDirectoryTeams: the workspace's teams of the directory become
 * its groups, a team per group, named as it is, or "Name (provider)", then
 * "Name (2)"…, when another team has the name; a team of a group that is
 * gone goes with its grants. A team holding grants leaves out its group's
 * unconfinable members and restricts the rest.
 */
function syncDirectory(
  ws: string,
  directoryId: string,
  provider: string,
  groups: { groupId: string; name: string; members: string[] }[],
) {
  const holds = (teamId: string) =>
    state.grants.some(
      (g) => g.principal.kind === "KIND_TEAM" && g.principal.id === teamId,
    );
  const gone = state.teams.filter(
    (t) =>
      t.workspaceId === ws &&
      t.directory?.directoryId === directoryId &&
      !groups.some((g) => g.groupId === t.directory!.groupId),
  );
  state.teams = state.teams.filter((t) => !gone.includes(t));
  state.grants = state.grants.filter(
    (g) =>
      !(
        g.principal.kind === "KIND_TEAM" &&
        gone.some((t) => t.id === g.principal.id)
      ),
  );
  for (const t of gone)
    state.workflowsOff.delete(
      `${ws}\u001f${principalKey({ kind: "KIND_TEAM", id: t.id })}`,
    );
  for (const g of groups) {
    let t = state.teams.find(
      (x) => x.workspaceId === ws && x.directory?.groupId === g.groupId,
    );
    const free = (name: string) => !nameTaken(ws, name, t?.id);
    let name = g.name;
    if (!free(name)) name = `${g.name} (${provider})`;
    for (let i = 2; !free(name); i++) name = `${g.name} (${i})`;
    if (!t) {
      t = {
        id: id("team"),
        workspaceId: ws,
        name,
        memberUserIds: [],
        createdByUserId: "",
        createdAt: now(),
      };
      state.teams.push(t);
    }
    const held = holds(t.id),
      left = held ? rawMembers(ws, g.members) : [];
    Object.assign(t, {
      name,
      memberUserIds: g.members.filter((u) => !left.includes(u)),
      directory: {
        directoryId,
        groupId: g.groupId,
        provider,
        leftOutUserIds: left,
      },
    });
    if (held) restrict(ws, t.memberUserIds);
  }
}
// Acme's Okta directory: its groups and their members.
const ACME_GROUPS = [
  {
    groupId: "grp_engineering",
    name: "Engineering",
    members: ["usr_ada", "usr_alan"],
  },
  {
    groupId: "grp_finance",
    name: "Finance",
    members: ["usr_alan", "usr_eve"],
  },
];
/** Connects Acme's Okta directory, as its Admin Portal does, and syncs it. */
function connectAcmeDirectory() {
  directorySynced = true;
  directorySyncedAt = now();
  syncDirectory("ws_acme", "directory_acme_okta", "Okta", ACME_GROUPS);
}
/** Syncs Acme's Okta directory once `directoryTeams` is set. */
function syncDirectoryIfAsked() {
  if (!knobs.directoryTeams || directorySynced || !db.workspaces.has("ws_acme"))
    return;
  connectAcmeDirectory();
}

// The host's directory sync as the WFE serves it (GET .../directory,
// .../directory/portal-link, .../directory:sync). Only Acme can have one:
// it is entitled (directory sync on) with `directoryEntitled`,
// `directorySettingUp` or `directoryTeams`, and connected once
// `directoryTeams` syncs it or its Admin Portal (/mock/directory-portal)
// connects Okta. `directorySettingUp` has a directory chosen in the setup
// guide that never linked, as the WFE reports one: unlinked, idle, never
// synced. `directoryReadFailures` refuses the next n reads with 429.
// `directoryIssues` is what the directory reports, and a sync asked
// for runs `directorySyncMs` (1500).
const directoryEntitled = (ws: string) =>
  ws === "ws_acme" &&
  (!!knobs.directoryEntitled ||
    !!knobs.directorySettingUp ||
    !!knobs.directoryTeams ||
    directorySynced);

function directoryOf(ws: string): WorkspaceDirectory {
  syncDirectoryIfAsked();
  if (!directoryEntitled(ws)) return { workspaceId: ws };
  if (!directorySynced && knobs.directorySettingUp)
    return {
      workspaceId: ws,
      entitled: true,
      directory: {
        id: "directory_acme_scim",
        type: "generic scim v2.0",
        provider: "your directory",
        name: db.workspaces.get(ws)?.displayName || "",
        state: "DIRECTORY_STATE_UNLINKED",
      },
      rolesFromDirectory: false,
      groups: [],
      issues: [],
      syncState: "DIRECTORY_SYNC_STATE_IDLE",
      userCount: 0,
      managedMemberCount: 0,
    };
  if (!directorySynced) return { workspaceId: ws, entitled: true };
  if (directoryPendingUntil && Date.now() >= directoryPendingUntil) {
    directoryPendingUntil = 0;
    directorySyncedAt = now();
  }
  const teams = state.teams.filter((t) => t.workspaceId === ws && t.directory);
  const people = new Set(ACME_GROUPS.flatMap((g) => g.members));
  return {
    workspaceId: ws,
    entitled: true,
    directory: {
      id: "directory_acme_okta",
      type: "okta scim v2.0",
      provider: "Okta",
      name: db.workspaces.get(ws)?.displayName || "",
      state: "DIRECTORY_STATE_LINKED",
    },
    rolesFromDirectory: !!knobs.directoryRoles,
    groups: ACME_GROUPS.map((g) => ({
      id: g.groupId,
      name: g.name,
      memberCount: g.members.length,
      foundryTeamId: teams.find((t) => t.directory?.groupId === g.groupId)?.id,
    })),
    issues: knobs.directoryIssues || [],
    syncState: directoryPendingUntil
      ? "DIRECTORY_SYNC_STATE_PENDING"
      : "DIRECTORY_SYNC_STATE_IDLE",
    lastSyncedAt: directorySyncedAt,
    userCount: people.size,
    managedMemberCount: people.size,
  };
}

/**
 * The directory managing a member, as the WFE names it, once Acme's Okta is
 * synced: everyone its groups hold. Their roles come from those groups with
 * `{"directoryRoles": true}` (owners keep theirs).
 */
function directoryOfMember(
  m: Membership,
): { provider: string; roles: boolean } | undefined {
  syncDirectoryIfAsked();
  return m.workspaceId === "ws_acme" &&
    directorySynced &&
    ACME_GROUPS.some((g) => g.members.includes(m.userId))
    ? { provider: "Okta", roles: !!knobs.directoryRoles }
    : undefined;
}

memberDirectory.of = directoryOfMember;

// A member who leaves takes what grants gave them: their own grants and
// their teams (RemoveFoundryAccessMember). Their restriction stays, so one
// let back in is still restricted, with no grants.
onMemberLeft((ws, userId) => {
  state.grants = state.grants.filter(
    (g) =>
      !(
        g.workspaceId === ws &&
        g.principal.kind === "KIND_USER" &&
        g.principal.id === userId
      ),
  );
  for (const t of state.teams.filter((t) => t.workspaceId === ws)) {
    t.memberUserIds = t.memberUserIds.filter((u) => u !== userId);
    if (t.directory)
      t.directory.leftOutUserIds = t.directory.leftOutUserIds.filter(
        (u) => u !== userId,
      );
  }
});

const notEntitled = () =>
  fail(
    "FAILED_PRECONDITION",
    "directory sync is not enabled for this workspace; contact Helix support",
  );

export const directoryRoutes: MockRoute[] = [
  {
    method: "GET",
    path: "/v1/workspaces/{workspaceId}/directory",
    handle: ({ params, principal }) => {
      const m = membership(params.workspaceId!, principal.user.id);
      if (isReply(m)) return m;
      if (!manages(m)) return fail("PERMISSION_DENIED", "permission denied");
      // `directoryReadFailures`: the next n reads are refused as busy (429).
      if (knobs.directoryReadFailures) {
        knobs.directoryReadFailures -= 1;
        return fail(
          "RESOURCE_EXHAUSTED",
          "too many requests; try again shortly",
        );
      }
      return ok(directoryOf(m.workspaceId));
    },
  },
  {
    method: "POST",
    path: "/v1/workspaces/{workspaceId}/directory/portal-link",
    handle: ({ params, body, principal }) => {
      const m = membership(params.workspaceId!, principal.user.id);
      if (isReply(m)) return m;
      if (m.role !== "WORKSPACE_ROLE_OWNER")
        return fail("PERMISSION_DENIED", "permission denied");
      if (!directoryEntitled(m.workspaceId)) return notEntitled();
      const back = String(
        (body as CreateDirectoryPortalLinkRequest | undefined)?.returnUrl || "",
      ).trim();
      if (back && !/^https?:\/\/[^/]/.test(back))
        return fail("INVALID_ARGUMENT", "return_url must be an http(s) URL");
      portalReturns.set(m.workspaceId, back);
      const url = new URL("/mock/directory-portal", process.env.MOCK_ORIGIN);
      url.searchParams.set("workspace", m.workspaceId);
      return ok({ link: url.toString() });
    },
  },
  {
    method: "POST",
    path: "/v1/workspaces/{workspaceId}/directory:sync",
    handle: ({ params, principal }) => {
      const m = membership(params.workspaceId!, principal.user.id);
      if (isReply(m)) return m;
      if (m.role !== "WORKSPACE_ROLE_OWNER")
        return fail("PERMISSION_DENIED", "permission denied");
      if (!directoryEntitled(m.workspaceId)) return notEntitled();
      if (!directorySynced)
        return fail(
          "FAILED_PRECONDITION",
          "no directory is connected; connect one in the setup guide",
        );
      directoryPendingUntil = Date.now() + (knobs.directorySyncMs ?? 1500);
      return ok(directoryOf(m.workspaceId));
    },
  },
];

/**
 * WorkOS's Admin Portal for directory sync (/mock/directory-portal), which
 * a portal link opens: Connect Okta connects Acme's directory and syncs it.
 * False if the path is another.
 */
export function handleDirectoryPage(
  req: IncomingMessage,
  res: ServerResponse,
  url: URL,
): boolean {
  if (url.pathname !== "/mock/directory-portal") return false;
  const ws = url.searchParams.get("workspace") || "",
    workspace = db.workspaces.get(ws),
    back = portalReturns.get(ws),
    home = back ? `<a href="${escape(back)}">Return to Helix Foundry</a>` : "";
  if (!workspace || !directoryEntitled(ws)) {
    send(res, 404, page("Admin Portal", "<h1>This link has expired</h1>"));
    return true;
  }
  if (req.method === "POST") connectAcmeDirectory();
  send(
    res,
    200,
    page(
      "Admin Portal",
      directorySynced
        ? `<h1>Okta is connected</h1><p>Directory sync for ${escape(workspace.displayName || ws)} is set up. You can close this tab.</p>${home}`
        : `<h1>Set up directory sync</h1><p>Mock WorkOS Admin Portal for ${escape(workspace.displayName || ws)}. Choose your provider.</p>
<form method="post" action="/mock/directory-portal?workspace=${escape(enc(ws))}"><button type="submit">Connect Okta</button></form>${home}`,
    ),
  );
  return true;
}
const enc = encodeURIComponent;
export const ACME_AGENT_KEY = "sc_acme_support";
onReset(() => {
  const at = "2026-10-03T10:00:00.000Z";
  delete knobs.directoryTeams;
  delete knobs.directoryEntitled;
  delete knobs.directorySettingUp;
  delete knobs.directoryReadFailures;
  delete knobs.directoryIssues;
  delete knobs.directorySyncMs;
  delete knobs.directoryRoles;
  directorySynced = false;
  directorySyncedAt = undefined;
  directoryPendingUntil = 0;
  portalReturns.clear();
  state.teams = [];
  state.workflowsOff = new Set();
  state.syncsOn = new Set();
  state.restricted = new Set([restrictedKey("ws_acme", "usr_eve")]);
  state.grants = [
    {
      id: "grant_acme_eve_general",
      workspaceId: "ws_acme",
      principal: { kind: "KIND_USER", id: "usr_eve" },
      target: { kind: "KIND_DOCUMENT_SET", documentSetId: ACME_GENERAL },
      createdByUserId: "usr_ada",
      createdAt: at,
    },
  ];
  state.credentials = [
    {
      id: ACME_AGENT_KEY,
      workspaceId: "ws_acme",
      name: "Support agent",
      tokenPrefix: "hlxs_7f3a9c",
      workspaceOwner: { workspaceId: "ws_acme" },
      grants: [],
      createdBy: "usr_ada",
      expiresAt: null,
      revokedAt: null,
      lastUsedAt: null,
      timestamps: { createdAt: at, updatedAt: at },
    },
  ];
});

const principalKey = (p: Principal) => `${p.kind}:${p.id}`;
const NOT_GRANTED = "source grants don't allow this call";

// ---------------------------------------------------------------- coverage

/** A target as a key, to tell two apart. */
const targetKey = (t: FoundryAccessTarget) =>
  [t.kind, t.connectorId || "", t.table || "", t.documentSetId || ""].join(
    "\u001f",
  );

/**
 * Whether targets give `set`, whatever its source shares (Grants.givesSet):
 * everything in the workspace gives every set, a document in no set aside.
 */
function givesSet(
  targets: readonly FoundryAccessTarget[],
  set: { setId: string; connectorId: string },
) {
  return (
    !!set.setId &&
    targets.some(
      (t) =>
        t.kind === "KIND_WORKSPACE" ||
        (t.kind === "KIND_DOCUMENT_SET" && t.documentSetId === set.setId) ||
        (t.kind === "KIND_CONNECTOR" &&
          !!set.connectorId &&
          t.connectorId === set.connectorId),
    )
  );
}

/** Whether targets give a table, by its own grant, its connector's or everything's. */
const givesTable = (
  targets: readonly FoundryAccessTarget[],
  x: { connectorId: string; table: string },
) =>
  targets.some(
    (t) =>
      t.kind === "KIND_WORKSPACE" ||
      (t.kind === "KIND_CONNECTOR" && t.connectorId === x.connectorId) ||
      (t.kind === "KIND_TABLE" &&
        t.connectorId === x.connectorId &&
        t.table === x.table),
  );

/**
 * Whether targets give at least every one of `wanted` (Grants.Holds), as
 * given, whatever their sources share: a table by its own grant, its
 * connector's or everything's, a connector or a set by its own or
 * everything's, everything else (everything itself, People enrichment) by
 * its own.
 */
export function holdsAll(
  targets: readonly FoundryAccessTarget[],
  wanted: readonly FoundryAccessTarget[],
) {
  const everything = targets.some((t) => t.kind === "KIND_WORKSPACE");
  return wanted.every((w) =>
    w.kind === "KIND_TABLE"
      ? givesTable(targets, {
          connectorId: w.connectorId || "",
          table: w.table || "",
        })
      : (everything &&
          (w.kind === "KIND_CONNECTOR" || w.kind === "KIND_DOCUMENT_SET")) ||
        targets.some((t) => targetKey(t) === targetKey(w)),
  );
}

// ---------------------------------------------------------------- sharing
//
// A source's own permissions narrow what grants give (plans/SOURCE_ACLS.md,
// backend/access/sharing.go, backend/sourceaccess): a Slack connector's
// syncs read who each channel is shared with (./data.ts
// connectorAudiences), and a reader, matched by their verified email,
// reads of it only the channels shared with them: a public one while Slack
// has an account for them by that email that isn't a guest's, a private one
// when it lists them. A member Slack has no account for reads none of its
// channels; a key or a team is no one in any source, and reads public
// channels only. Its Conversations documents are read per channel and its
// tables' rows by the channel in their key (SLACK_ROWS), so a load holding
// any is always read in part; Slack's users go to a person Slack has an
// account for that isn't a guest's. A connector whose channels were never
// read, or were read over 7 days ago (a day, once a read since failed),
// reads as unknown: only full readers (anyone not a grantee) read any of it.

/** How old a read of a source's audiences may be and still count (access.MaxAudienceAge). */
const MAX_AUDIENCE_AGE_MS = 7 * 86_400_000;
/** And once a read since failed (access.MaxFailingAudienceAge). */
const MAX_FAILING_AUDIENCE_AGE_MS = 86_400_000;

/** Whether a connector's last read of its audiences still counts (access.AudiencesFresh). */
function audiencesFresh(a: ReturnType<typeof connectorAudiences>) {
  if (!a?.readAt) return false;
  const read = Date.parse(a.readAt),
    failing = !!a.problem && Date.parse(a.problem.at) > read;
  return (
    Date.now() - read <=
    (failing ? MAX_FAILING_AUDIENCE_AGE_MS : MAX_AUDIENCE_AGE_MS)
  );
}

/**
 * What one reader reads of one audienced connector (access.SourceReach):
 * its items are unknown, or the items the source shares with the reader,
 * and whether the source has an account for them that isn't a guest's
 * (`member`: its directory is theirs).
 */
type Reach =
  | { known: false }
  | { known: true; items: ReadonlySet<string>; member: boolean };

/**
 * How a Slack table tells its rows' channel (slack.go's slackTableRows,
 * access.RowRule): by a row-key field that is the channel, or starts with
 * it and a separator; users is Slack's directory.
 */
type RowRule =
  | { match: "item"; field: string }
  | { match: "prefix"; field: string; separator: string }
  | { match: "directory" };
const SLACK_ROWS: Record<string, RowRule> = {
  users: { match: "directory" },
  channels: { match: "item", field: "channel_id" },
  channel_members: { match: "item", field: "channel_id" },
  messages: { match: "prefix", field: "message_id", separator: ":" },
  channel_days: { match: "prefix", field: "channel_day_id", separator: ":" },
};
/**
 * The kinds whose sources report their permissions (connector.Audienced):
 * Slack's channels, and SharePoint Server's permission scopes, which its
 * Helix Gateway pushes (./gateway.ts). SharePoint Server's documents table
 * tells no row's scope (no SLACK_ROWS entry), so only full readers read it.
 */
const AUDIENCED = new Set(["slack", "sharepoint_server"]);
/** The most channels whose rows a reader may hold (access.MaxHeldItems). */
const MAX_HELD_ITEMS = 1_000;

/** An item of an audienced source the reader read (access.ItemRef). */
type Item = { connectorId: string; item: string };
/**
 * The item a source's directory of people is (access.DirectoryItem): shared
 * with a reader the source has a non-guest account for, told with their
 * items, and one of what read it, so that goes once they are a guest.
 */
const DIRECTORY_ITEM = "*directory";

/**
 * A principal's grants as it reads them (access.Grants with its Sharing):
 * the targets, and its reach of each of the workspace's audienced
 * connectors, by id; a connector `sharing` doesn't name is narrowed by
 * grants alone.
 */
type Reader = {
  targets: readonly FoundryAccessTarget[];
  sharing: ReadonlyMap<string, Reach>;
};

/** A user's verified email in the form sources match it by; "" for none. */
const userEmail = (userId: string) => {
  const user = db.users.get(userId);
  return user && !user.emailUnverified ? user.email.trim().toLowerCase() : "";
};

/**
 * `targets` as `principal` reads them in the workspace (sourceaccess.Of): a
 * user as their verified email, trimmed and lowercased; a key or a team as
 * no one.
 */
function readerOf(
  workspaceId: string,
  principal: Principal,
  targets: readonly FoundryAccessTarget[],
): Reader {
  const person = principal.kind === "KIND_USER",
    email = person ? userEmail(principal.id) : "";
  const sharing = new Map<string, Reach>();
  // Slack and SharePoint Server are the kinds whose sources report their
  // permissions (AUDIENCED).
  for (const c of workspaceConnectors(workspaceId)) {
    if (!AUDIENCED.has(c.kind)) continue;
    const a = connectorAudiences(c.id);
    if (!audiencesFresh(a)) {
      sharing.set(c.id, { known: false });
      continue;
    }
    const account = email
        ? a?.people?.find((p) => p.email === email)
        : undefined,
      member = person && !!account && !account.guest,
      public_ = person ? member : true,
      items = new Set(
        (a?.items || [])
          .filter((i) =>
            i.members === "everyone"
              ? public_
              : !!email && i.members.includes(email),
          )
          .map((i) => i.key),
      );
    sharing.set(c.id, { known: true, items, member });
  }
  return { targets, sharing };
}

/** Whether the reader reads any item of a connector (Sharing.some). */
function some(r: Reader, connectorId: string) {
  const reach = r.sharing.get(connectorId);
  return !reach || (reach.known && reach.items.size > 0);
}

/**
 * Whether the reader's grants cover every document in `set`
 * (Grants.CoversSet): never a set of an audienced connector, whose
 * documents may be of channels the last read didn't list.
 */
const coversSet = (r: Reader, set: { setId: string; connectorId: string }) =>
  givesSet(r.targets, set) && !r.sharing.has(set.connectorId);

/** Whether they give some documents of `set` (Grants.ReachesSet). */
const reachesSet = (r: Reader, set: { setId: string; connectorId: string }) =>
  givesSet(r.targets, set) && some(r, set.connectorId);

/**
 * Whether the reader's grants cover a table (Grants.CoversTable): never an
 * audienced connector's whole, whose rows may be of channels the last read
 * didn't list.
 */
const coversTable = (r: Reader, x: { connectorId: string; table: string }) =>
  givesTable(r.targets, x) && !r.sharing.has(x.connectorId);

/**
 * What the reader holds of a table (Grants.table): all of it (covered, or
 * Slack's directory for one of its people), the rows of the channels Slack
 * shares with it (1 to MAX_HELD_ITEMS of them, sorted), or nothing.
 */
function tableHold(
  r: Reader,
  x: { connectorId: string; table: string },
):
  | { kind: "none" }
  | { kind: "whole" }
  | {
      kind: "rows";
      rule: Exclude<RowRule, { match: "directory" }>;
      items: string[];
    } {
  if (!givesTable(r.targets, x)) return { kind: "none" };
  const reach = r.sharing.get(x.connectorId),
    rule = SLACK_ROWS[x.table];
  if (!reach) return { kind: "whole" };
  if (!reach.known || !rule) return { kind: "none" };
  if (rule.match === "directory")
    return reach.member ? { kind: "whole" } : { kind: "none" };
  return reach.items.size > 0 && reach.items.size <= MAX_HELD_ITEMS
    ? { kind: "rows", rule, items: [...reach.items].sort() }
    : { kind: "none" };
}
/** Whether the reader reads anything of a table (Grants.ReadsTable). */
const readsTable = (r: Reader, x: { connectorId: string; table: string }) =>
  tableHold(r, x).kind !== "none";

/**
 * The item of an audienced connector's document (Sharing.item), if any: a
 * Conversations day's channel, or the permission scope a SharePoint Server
 * document was pushed with.
 */
function itemOf(r: Reader, documentId: string): Item | undefined {
  const set = documentSet(documentId);
  if (!r.sharing.has(set.connectorId)) return undefined;
  const source = documentSource(documentId);
  if (source?.stream === "documents") {
    const item = gatewayItem(set.connectorId, source.externalId);
    return item ? { connectorId: set.connectorId, item } : undefined;
  }
  const [channel, day] = source?.externalId.split(":") || [];
  return source?.stream === "conversations" && channel && day
    ? { connectorId: set.connectorId, item: channel }
    : undefined;
}

/**
 * Whether the source of `i`'s connector shares it with the reader now: its
 * directory while it has a non-guest account for them.
 */
function sees(r: Reader, i: Item) {
  const reach = r.sharing.get(i.connectorId);
  if (!reach?.known) return false;
  return i.item === DIRECTORY_ITEM ? reach.member : reach.items.has(i.item);
}

/**
 * Whether the reader reads a document (Grants.Reads): its set is given, and
 * the source of an audienced connector that owns the set shares its item
 * (a Conversations document's channel, before its external id's colon)
 * with the reader. One of no item, or of a connector whose items are
 * unknown, it doesn't.
 */
function readsDocument(r: Reader, documentId: string) {
  const set = documentSet(documentId);
  if (!givesSet(r.targets, set)) return false;
  if (!r.sharing.has(set.connectorId)) return true;
  const i = itemOf(r, documentId);
  return !!i && sees(r, i);
}

/**
 * The items every audienced source shares with the reader, its directory
 * among them while it is one of the source's people, sorted
 * (Grants.VisibleItems).
 */
const visibleItems = (r: Reader): Item[] =>
  r.targets.length
    ? [...r.sharing]
        .sort(([a], [b]) => a.localeCompare(b))
        .flatMap(([connectorId, reach]) =>
          reach.known
            ? [...(reach.member ? [DIRECTORY_ITEM] : []), ...reach.items]
                .sort()
                .map((item) => ({ connectorId, item }))
            : [],
        )
    : [];

/** Whether the reader's grants cover all a load holds (Grants.Covers). */
function covers(r: Reader, inputs: Inputs) {
  return (
    !inputs.uncoverable &&
    (!inputs.enrichment ||
      r.targets.some((t) => t.kind === "KIND_ENRICHMENT")) &&
    inputs.tables.every((x) => coversTable(r, x)) &&
    inputs.sets.every((s) => coversSet(r, s))
  );
}

/**
 * Whether the reader's grants hold anything of what a load holds
 * (Grants.Reaches): a covered table, a set they give (of an audienced
 * connector, while its source shares an item with the reader) or People
 * enrichment. A load whose inputs can't be told isn't read at all.
 */
function reaches(r: Reader, inputs: Inputs) {
  return (
    !inputs.uncoverable &&
    ((inputs.enrichment &&
      r.targets.some((t) => t.kind === "KIND_ENRICHMENT")) ||
      inputs.tables.some((x) => readsTable(r, x)) ||
      inputs.sets.some((s) => reachesSet(r, s)))
  );
}

/**
 * Whether a reader that read `seen`, part of a load, may still read what it
 * said (Grants.Keeps): as covers, but a set counts while it reaches it, and
 * every channel its documents were of must still be shared with them.
 */
function keeps(r: Reader, seen: MockSeen) {
  return (
    (seen.tables.length + seen.sets.length > 0 || seen.enrichment) &&
    seen.sets.every((s) => reachesSet(r, s)) &&
    seen.tables.every((t) => readsTable(r, t)) &&
    (!seen.enrichment || r.targets.some((t) => t.kind === "KIND_ENRICHMENT")) &&
    !seen.uncoverable &&
    seen.items.every((i) => sees(r, i))
  );
}

const withSet = (
  sets: Inputs["sets"],
  set: { setId: string; connectorId: string },
) =>
  sets.some((s) => s.setId === set.setId && s.connectorId === set.connectorId)
    ? sets
    : [...sets, set];

/**
 * What each live ontology's servable current load holds, by ontology id
 * (ListFoundryCurrentLoadInputs).
 */
function currentInputs(workspaceId: string) {
  const out = new Map<
    string,
    { loadId: string; versionId: string; inputs: Inputs }
  >();
  for (const o of workspaceOntologies(workspaceId)) {
    const load = servableLoad(o.id);
    if (!load) continue;
    const drafted = versionInputs(o.id, load.versionId);
    const sets = [
      ...loadDocumentIds(load.loadId),
      ...(drafted?.documents || []),
    ].map(documentSet);
    out.set(o.id, {
      loadId: load.loadId,
      versionId: load.versionId,
      inputs: {
        tables: (drafted?.tables || []).map((t) => ({
          connectorId: t.connectorId || "",
          table: t.table || "",
        })),
        sets: sets.reduce(withSet, [] as Inputs["sets"]),
        enrichment: load.enrichment,
        uncoverable: !drafted,
      },
    });
  }
  return out;
}

/**
 * What a new load of the ontology's version would hold
 * (FoundryVersionInputs): its generation's tables and table files, the sets
 * of its scope, and People enrichment when its mappings enrich (or can't be
 * read: a load fails on them, so say it would).
 */
function versionAccessInputs(
  workspaceId: string,
  ontologyId: string,
  versionId: string,
): Inputs | MockReply {
  const v = ontologyVersion(ontologyId, versionId);
  if (!v) return fail("NOT_FOUND", "version not found");
  const drafted = versionInputs(ontologyId, versionId);
  if (!drafted)
    return { tables: [], sets: [], enrichment: false, uncoverable: true };
  const live = new Set(documentSets(workspaceId).map((s) => s.id));
  const sets = [
    ...versionScope(ontologyId, versionId)
      .filter((setId) => live.has(setId))
      .map((setId) => ({ setId, connectorId: setConnector(setId) })),
    ...drafted.documents.map(documentSet),
  ].reduce(withSet, [] as Inputs["sets"]);
  const enrichments = parseAgentEnrichments(
    String(v.definition.mappings_toml || ""),
  );
  return {
    tables: drafted.tables.map((t) => ({
      connectorId: t.connectorId || "",
      table: t.table || "",
    })),
    sets,
    enrichment: !enrichments.ok || enrichments.value.length > 0,
    uncoverable: false,
  };
}

const inputsOut = (i: Inputs): FoundryLoadAccessInputs => ({
  tables: i.tables,
  documentSets: i.sets.map((s) => ({
    documentSetId: s.setId,
    connectorId: s.connectorId,
  })),
  enrichment: i.enrichment,
  uncoverable: i.uncoverable,
});

/**
 * The workspace's grants, oldest first, without those of a connector or set
 * that is gone (the store deletes them with it); everything in the
 * workspace and People enrichment name neither, so stay.
 */
function grantsOf(workspaceId: string) {
  const connectors = new Set(workspaceConnectors(workspaceId).map((c) => c.id)),
    sets = new Set(documentSets(workspaceId).map((s) => s.id));
  state.grants = state.grants.filter(
    (g) =>
      g.workspaceId !== workspaceId ||
      (g.target.kind === "KIND_DOCUMENT_SET"
        ? sets.has(g.target.documentSetId || "")
        : g.target.kind === "KIND_ENRICHMENT" ||
          g.target.kind === "KIND_WORKSPACE" ||
          connectors.has(g.target.connectorId || "")),
  );
  return state.grants.filter((g) => g.workspaceId === workspaceId);
}

const teamsOf = (workspaceId: string, userId: string) =>
  state.teams
    .filter((t) => t.workspaceId === workspaceId)
    .filter((t) => t.memberUserIds.includes(userId))
    .map((t) => t.id);

/** The targets a user holds in the workspace: their own, then their teams'. */
/**
 * Whether a member's Usage permission is on: neither they nor any of
 * their teams has it off (the backend's workflowsOn).
 */
export function workflowsOn(workspaceId: string, userId: string) {
  return ![
    principalKey({ kind: "KIND_USER", id: userId }),
    ...teamsOf(workspaceId, userId).map((id) =>
      principalKey({ kind: "KIND_TEAM", id }),
    ),
  ].some((k) => state.workflowsOff.has(`${workspaceId}\u001f${k}`));
}

function userTargets(workspaceId: string, userId: string) {
  const held = new Set([
    principalKey({ kind: "KIND_USER", id: userId }),
    ...teamsOf(workspaceId, userId).map((id) =>
      principalKey({ kind: "KIND_TEAM", id }),
    ),
  ]);
  return grantsOf(workspaceId)
    .filter((g) => held.has(principalKey(g.principal)))
    .map((g) => g.target);
}

/**
 * The current loads a reader's grants hold anything of, by ontology
 * (granteeLoads): one they hold only some of, or whose sources share only
 * some of it with the reader, is partial.
 */
function heldLoads(workspaceId: string, r: Reader) {
  const out = new Map<string, MockGranteeLoad>();
  if (!r.targets.length) return out;
  for (const [ontologyId, l] of currentInputs(workspaceId))
    if (reaches(r, l.inputs))
      out.set(ontologyId, {
        loadId: l.loadId,
        versionId: l.versionId,
        partial: !covers(r, l.inputs),
      });
  return out;
}

/**
 * What a reader holds of an ontology's current load, as the agent is told it
 * (Grants.Part and ontologyagent.VisibilityOf): its tables, whole or by the
 * rows of the channels it reads, and table files, the documents it reads (by
 * the set each is in now, and the item its source shares), and the
 * properties decided while it doesn't hold them all.
 */
function visibilityOf(ontologyId: string, r: Reader): Visibility {
  const load = servableLoad(ontologyId);
  const drafted = load && versionInputs(ontologyId, load.versionId);
  const documents = load ? loadDocumentIds(load.loadId) : [];
  const held = documents.filter((d) => readsDocument(r, d)),
    files = (drafted?.documents || []).filter((d) => readsDocument(r, d));
  const all = held.length === documents.length;
  const tables = (drafted?.tables || []).map((t) => {
    const x = { connectorId: t.connectorId || "", table: t.table || "" };
    return { source: sourceId(x.connectorId, x.table), hold: tableHold(r, x) };
  });
  const rows = tables.flatMap(({ source, hold }): HeldRows[] => {
    if (hold.kind !== "rows") return [];
    const { rule, items } = hold,
      separator = rule.match === "prefix" ? rule.separator : undefined;
    return separator === undefined
      ? [{ source, field: rule.field, values: items }]
      : [
          {
            source,
            field: rule.field,
            prefixes: items.map((i) => i + separator),
          },
        ];
  });
  return {
    sources: [
      ...tables.filter((t) => t.hold.kind === "whole").map((t) => t.source),
      ...files,
    ],
    // An engine before 4.32.0 refuses rows: none are sent while none are held.
    ...(rows.length ? { rows } : {}),
    documents: all ? "all" : { only: held },
    sets: [...new Set([...held, ...files].map((d) => documentSet(d).setId))],
    enrichment:
      !!load?.enrichment && r.targets.some((t) => t.kind === "KIND_ENRICHMENT"),
    withheld: all ? [] : load ? loadPropDecisions(load.loadId) : [],
  };
}

/**
 * Whether an ontology's load holds a document: as one of its documents, or
 * a table file its version drafted from (ListFoundryOntologiesHoldingDocument).
 */
const holds = (
  ontologyId: string,
  loadId: string,
  versionId: string,
  documentId: string,
) =>
  loadDocumentIds(loadId).includes(documentId) ||
  !!versionInputs(ontologyId, versionId)?.documents.includes(documentId);

// ---------------------------------------------------------------- the check

type Rule = "workspace" | "ontology" | "workflows";
const W = "/v1/workspaces/{workspaceId}/foundry",
  O = `${W}/ontologies/{ontologyId}`;
/**
 * What each of Foundry's routes lets a grantee do (access.Rules); a route
 * not named refuses it. A grantee only reads, asks, cancels and rates its own
 * questions, talks to Founder in its own threads (Founder only reads and
 * asks for it), and, with its Usage permission, reads use cases and
 * starts and finishes its own runs ("workflows": as "ontology", while the
 * permission is on).
 */
const RULES: Record<string, Rule> = {
  [`GET ${W}/access/me`]: "workspace",
  [`GET ${W}/ontologies`]: "workspace",
  [`GET ${O}`]: "ontology",
  [`GET ${O}/versions/{id}`]: "ontology",
  [`GET ${O}/loads`]: "ontology",
  [`GET ${O}/loads/{id}`]: "ontology",
  [`POST ${O}/loads/{loadId}:read`]: "ontology",
  [`POST ${O}/questions`]: "ontology",
  [`GET ${O}/questions`]: "ontology",
  [`GET ${O}/questions/{id}`]: "ontology",
  [`GET ${O}/questions/{id}/events`]: "ontology",
  [`POST ${O}/questions/{id}:cancel`]: "ontology",
  [`POST ${O}/questions/{id}:rate`]: "ontology",
  [`GET ${W}/documents`]: "workspace",
  [`GET ${W}/documents/{id}:content`]: "workspace",
  [`GET ${O}/documents`]: "ontology",
  [`GET ${O}/documents/{id}`]: "ontology",
  [`GET ${O}/workflows`]: "workflows",
  [`GET ${O}/workflows:insights`]: "workflows",
  [`GET ${O}/workflows/{id}`]: "workflows",
  [`POST ${O}/workflows/{workflowId}/runs`]: "workflows",
  [`GET ${O}/workflows/{workflowId}/runs`]: "workflows",
  [`GET ${O}/workflows/{workflowId}/runs/{id}`]: "workflows",
  [`POST ${O}/workflows/{workflowId}/runs/{id}:finish`]: "workflows",
  [`GET ${O}/workflows/{workflowId}/runs/{id}/accesses`]: "workflows",
  // Review cards: the summary answers a grantee with none
  // (./review-cards.ts); the cards and spot checks refuse one.
  [`GET ${W}/review-summary`]: "workspace",
  // Dashboards: a grantee sees the pinned ones (./dashboards.ts).
  [`GET ${W}/dashboards`]: "workspace",
  [`GET ${W}/dashboards/{id}`]: "workspace",
  // Founder: a grantee's own threads, read and ask only (no cards, runtime
  // or helpers).
  [`POST ${W}/agent/turns`]: "workspace",
  [`GET ${W}/agent/threads`]: "workspace",
  [`GET ${W}/agent/threads/{id}`]: "workspace",
  [`DELETE ${W}/agent/threads/{id}`]: "workspace",
  [`GET ${W}/agent/turns/{id}/events`]: "workspace",
  [`POST ${W}/agent/turns/{id}:cancel`]: "workspace",
  // How it keeps its own threads: pins, groups, settle marks and the
  // auto-settle setting are each person's, a grantee's too.
  [`PATCH ${W}/agent/threads/{id}`]: "workspace",
  [`POST ${W}/agent/thread-groups`]: "workspace",
  [`PATCH ${W}/agent/thread-groups/{id}`]: "workspace",
  [`DELETE ${W}/agent/thread-groups/{id}`]: "workspace",
  [`PUT ${W}/agent/thread-settings`]: "workspace",
  // Slack: a grantee sees the install and links (and unlinks) its own Slack
  // account; its Slack turns are then read-only Founder, as here.
  // How the workspace's answers read: a grantee reads them, and its
  // answers follow them.
  [`GET ${W}/answer-settings`]: "workspace",
  // What each role may do: a grantee reads it, so its shell hides what
  // its role's levels hide.
  [`GET ${W}/roles`]: "workspace",
  [`GET ${W}/slack`]: "workspace",
  [`POST ${W}/slack/links:preview`]: "workspace",
  [`POST ${W}/slack/links`]: "workspace",
  [`DELETE ${W}/slack/links/{slackUserId}`]: "workspace",
};
/**
 * The Foundry routes the WFE gates on reading the ontology's database: a
 * member without query access calls them as a grantee.
 */
const QUERY_GATED = new Set([
  `POST ${O}/loads/{loadId}:read`,
  `POST ${O}/questions`,
  `GET ${O}/questions`,
  `GET ${O}/questions/{id}`,
  `GET ${O}/questions/{id}/events`,
  `POST ${O}/questions/{id}:cancel`,
  `POST ${O}/questions/{id}:rate`,
  `GET ${O}/review-decisions`,
]);
const isFoundry = (path: string) =>
  /^\/v1\/(foundry(\/|$|:)|workspaces\/\{workspaceId\}\/foundry(\/|$|:))/.test(
    path,
  );

/** The workspace a call is for: its path's, query's or body's. */
const workspaceOf = (req: MockRequest): string =>
  req.params.workspaceId ||
  req.query.get("workspaceId") ||
  (typeof req.body?.workspaceId === "string" ? req.body.workspaceId : "");

/**
 * The member a call comes from as a grantee, if it does (granteeOf): one
 * restricted in the request's workspace while their role is member, or a
 * member without query access on a route the WFE gates on it.
 */
function granteeMember(req: MockRequest, route: string) {
  const ws = workspaceOf(req),
    user = req.principal.user.id;
  const m = db.memberships.find(
    (x) => x.workspaceId === ws && x.userId === user,
  );
  if (!m || m.role !== "WORKSPACE_ROLE_MEMBER") return undefined;
  return state.restricted.has(restrictedKey(ws, user)) ||
    (QUERY_GATED.has(route) && !queryReads(m))
    ? m
    : undefined;
}

/**
 * Whether a member reads only through source grants on every Foundry route:
 * restricted in the workspace while their role is member (granteeOf's
 * restricted case, as GetMyFoundryAccess says it).
 */
export function restrictedMember(workspaceId: string, userId: string) {
  return (
    state.restricted.has(restrictedKey(workspaceId, userId)) &&
    db.memberships.some(
      (x) =>
        x.workspaceId === workspaceId &&
        x.userId === userId &&
        x.role === "WORKSPACE_ROLE_MEMBER",
    )
  );
}

/**
 * `route` with the backend's access check run first: a grantee is refused
 * a route its rule doesn't admit (PERMISSION_DENIED), an ontology its grants
 * don't cover (NOT_FOUND), and is handed on as MockRequest.grantee.
 */
export function guarded(route: MockRoute): MockRoute {
  if (route.public || !isFoundry(route.path)) return route;
  const key = `${route.method} ${route.path}`,
    rule = RULES[key];
  return {
    ...route,
    handle: (req) => {
      syncDirectoryIfAsked();
      const m = granteeMember(req, key);
      if (!m) return route.handle(req);
      // The WFE's own refusal: this member isn't restricted, and sees the
      // ontology. It sends the call on only with grants that cover it.
      const denied = state.restricted.has(
        restrictedKey(m.workspaceId, m.userId),
      )
        ? null
        : fail("PERMISSION_DENIED", "permission denied");
      if (!rule) return denied || fail("PERMISSION_DENIED", NOT_GRANTED);
      const targets = userTargets(m.workspaceId, m.userId),
        reader = readerOf(
          m.workspaceId,
          { kind: "KIND_USER", id: m.userId },
          targets,
        );
      const grantee: MockGrantee = {
        principal: principalKey({ kind: "KIND_USER", id: m.userId }),
        targets,
        holdsAll: (wanted) => holdsAll(targets, wanted),
        items: () => visibleItems(reader),
        seesItems: (items) => items.every((i) => sees(reader, i)),
        covered: heldLoads(m.workspaceId, reader),
        reads: (documentId) => readsDocument(reader, documentId),
        holds: (documentId, ontologyId) =>
          readsDocument(reader, documentId) &&
          [...grantee.covered].some(
            ([o, l]) =>
              (!ontologyId || o === ontologyId) &&
              holds(o, l.loadId, l.versionId, documentId),
          ),
        visibility: (ontologyId) => visibilityOf(ontologyId, reader),
        seen: (ontologyId) => {
          const current = currentInputs(m.workspaceId).get(ontologyId)!,
            l = current.inputs,
            read = loadDocumentIds(current.loadId).filter((d) =>
              readsDocument(reader, d),
            ),
            items = new Map(
              read.flatMap((d) => {
                const i = itemOf(reader, d);
                return i
                  ? [[`${i.connectorId}\u001f${i.item}`, i] as const]
                  : [];
              }),
            );
          // The channels whose rows of its tables it reads, too, and the
          // directory of a source whose directory it reads.
          for (const t of l.tables) {
            const hold = tableHold(reader, t);
            if (hold.kind === "whole" && reader.sharing.has(t.connectorId))
              items.set(`${t.connectorId}\u001f${DIRECTORY_ITEM}`, {
                connectorId: t.connectorId,
                item: DIRECTORY_ITEM,
              });
            if (hold.kind === "rows")
              for (const item of hold.items)
                items.set(`${t.connectorId}\u001f${item}`, {
                  connectorId: t.connectorId,
                  item,
                });
          }
          return {
            tables: l.tables.filter((t) => readsTable(reader, t)),
            sets: l.sets.filter((s) => reachesSet(reader, s)),
            enrichment:
              l.enrichment && targets.some((t) => t.kind === "KIND_ENRICHMENT"),
            uncoverable: false,
            items: [...items.values()].sort(
              (a, b) =>
                a.connectorId.localeCompare(b.connectorId) ||
                a.item.localeCompare(b.item),
            ),
          };
        },
        stillSees: (seen) => keeps(reader, seen),
      };
      if (rule === "workflows" && !workflowsOn(m.workspaceId, m.userId))
        return denied || fail("PERMISSION_DENIED", WORKFLOWS_OFF);
      if (rule === "ontology" || rule === "workflows") {
        grantee.load = grantee.covered.get(req.params.ontologyId || "");
        if (!grantee.load)
          return denied || fail("NOT_FOUND", "ontology not found");
      }
      return route.handle({ ...req, grantee });
    },
  };
}

/** The backend's refusal of a grantee whose Usage permission is off. */
export const WORKFLOWS_OFF =
  "use cases are off for this member or key: an owner or admin turns them on with its sources in Settings › Access";

// ---------------------------------------------------------------- routes

/** The caller's membership when it manages the workspace's members. */
function manager(req: MockRequest): Membership | MockReply {
  const m = membership(req.params.workspaceId!, req.principal.user.id);
  if (isReply(m)) return m;
  return manages(m) ? m : fail("PERMISSION_DENIED", "permission denied");
}

const grantOut = (g: StoredGrant): FoundryAccessGrant => ({
  id: g.id,
  principal: g.principal,
  target: {
    kind: g.target.kind,
    connectorId: g.target.connectorId || "",
    table: g.target.table || "",
    documentSetId: g.target.documentSetId || "",
  },
  createdByUserId: g.createdByUserId,
  createdAt: g.createdAt,
});
const teamOut = (t: StoredTeam): FoundryTeam => ({
  id: t.id,
  name: t.name,
  memberUserIds: [...t.memberUserIds],
  createdByUserId: t.createdByUserId,
  createdAt: t.createdAt,
  ...(t.directory
    ? {
        directory: {
          ...t.directory,
          leftOutUserIds: [...t.directory.leftOutUserIds],
        },
      }
    : {}),
});
const credentialOut = ({
  workspaceId: _,
  ...c
}: StoredCredential): ServiceCredential => structuredClone(c);

// What else ends with a key: a partner app's install ends with its key
// (./partner-apps.ts), as the host's RevokeServiceCredential revokes it.
const keyRevoked: ((workspaceId: string, credentialId: string) => void)[] = [];
/** Registers what runs whenever a key is revoked, from any route. */
export const onKeyRevoked = (
  run: (workspaceId: string, credentialId: string) => void,
) => keyRevoked.push(run);

/**
 * Revokes a key, as the host does: its grants and its Usage and Syncs
 * permissions go with it (DeleteFoundryAccessPrincipal), and so does a
 * partner app's install.
 */
function revoke(c: StoredCredential) {
  c.revokedAt = now();
  for (const run of keyRevoked) run(c.workspaceId, c.id);
  state.grants = state.grants.filter(
    (g) =>
      !(
        g.principal.kind === "KIND_SERVICE_CREDENTIAL" &&
        g.principal.id === c.id
      ),
  );
  const key = `${c.workspaceId}\u001f${principalKey({ kind: "KIND_SERVICE_CREDENTIAL", id: c.id })}`;
  state.workflowsOff.delete(key);
  state.syncsOn.delete(key);
}

/**
 * A Slack install's shared bot's key (./slack.ts's bot mode), as hosted's
 * BotCredentials makes it: a workspace key whose token no one holds, with
 * no database grants. Its id.
 */
export function makeBotKey(
  workspaceId: string,
  name: string,
  userId: string,
): string {
  const at = now();
  const c: StoredCredential = {
    id: id("sc"),
    workspaceId,
    name,
    tokenPrefix: `hlxs_${randomBytes(3).toString("hex")}`,
    workspaceOwner: { workspaceId },
    grants: [],
    createdBy: userId,
    expiresAt: null,
    revokedAt: null,
    lastUsedAt: null,
    timestamps: { createdAt: at, updatedAt: at },
  };
  state.credentials.push(c);
  return c.id;
}

/**
 * A partner app's install's key, as the backend's exchange makes it: a
 * workspace key nobody holds the token of, with no database grants
 * ("hlxs_partner"), named "App · <app>". Its id.
 */
export function makeAppKey(
  workspaceId: string,
  appName: string,
  userId: string,
): string {
  const at = now();
  const c: StoredCredential = {
    id: id("sc"),
    workspaceId,
    name: [...`App · ${appName}`].slice(0, 64).join(""),
    tokenPrefix: "hlxs_partner",
    workspaceOwner: { workspaceId },
    grants: [],
    createdBy: userId,
    expiresAt: null,
    revokedAt: null,
    lastUsedAt: null,
    timestamps: { createdAt: at, updatedAt: at },
  };
  state.credentials.push(c);
  return c.id;
}

/**
 * Whether every target names a source live in the workspace: its connector
 * or set (everything in the workspace and People enrichment name none, so
 * always are).
 */
export function sourcesLive(
  workspaceId: string,
  targets: readonly FoundryAccessTarget[],
): boolean {
  const connectors = new Set(workspaceConnectors(workspaceId).map((c) => c.id)),
    sets = new Set(documentSets(workspaceId).map((s) => s.id));
  return targets.every((t) =>
    t.kind === "KIND_DOCUMENT_SET"
      ? sets.has(t.documentSetId!)
      : t.kind === "KIND_ENRICHMENT" ||
        t.kind === "KIND_WORKSPACE" ||
        connectors.has(t.connectorId!),
  );
}

/**
 * Replaces a key's grants with `targets` (parsed, once each, live: see
 * sourcesLive) and turns its Usage permission off, as a partner app's
 * exchange does through Foundry's store. Grants kept keep their id.
 */
export function setAppKeyGrants(
  workspaceId: string,
  credentialId: string,
  targets: readonly FoundryAccessTarget[],
  userId: string,
) {
  const principal: Principal = {
      kind: "KIND_SERVICE_CREDENTIAL",
      id: credentialId,
    },
    k = principalKey(principal),
    mine = (g: StoredGrant) =>
      g.workspaceId === workspaceId && principalKey(g.principal) === k;
  const kept = state.grants.filter(
    (g) => mine(g) && targets.some((t) => targetKey(t) === targetKey(g.target)),
  );
  const added = targets
    .filter((t) => !kept.some((g) => targetKey(g.target) === targetKey(t)))
    .map(
      (target): StoredGrant => ({
        id: id("grant"),
        workspaceId,
        principal,
        target: { ...target },
        createdByUserId: userId,
        createdAt: now(),
      }),
    );
  state.grants = [
    ...state.grants.filter((g) => !mine(g) || kept.includes(g)),
    ...added,
  ];
  state.workflowsOff.add(`${workspaceId}\u001f${k}`);
}

/** The workspace's live key `credentialId`, if it is one. */
export const liveKey = (workspaceId: string, credentialId: string) =>
  state.credentials.find(
    (c) =>
      c.workspaceId === workspaceId && c.id === credentialId && !c.revokedAt,
  );

/** Revokes the workspace's key `credentialId`, if it is live. */
export function revokeKey(workspaceId: string, credentialId: string) {
  const c = liveKey(workspaceId, credentialId);
  if (c) revoke(c);
}

const PRINCIPAL_KINDS = new Set<FoundryPrincipalKind>([
  "KIND_USER",
  "KIND_SERVICE_CREDENTIAL",
  "KIND_TEAM",
]);
const KIND_NAMES: Partial<Record<string, string>> = {
  KIND_CONNECTOR: "connector",
  KIND_TABLE: "table",
  KIND_DOCUMENT_SET: "document_set",
  KIND_ENRICHMENT: "enrichment",
  KIND_WORKSPACE: "workspace",
};

/** A target as ParseTarget reads it: each kind names exactly what it needs. */
export function parseTarget(
  t: FoundryAccessTarget,
): FoundryAccessTarget | string {
  const kind = t.kind || "",
    c = t.connectorId || "",
    table = t.table || "",
    set = t.documentSetId || "";
  const name = KIND_NAMES[kind];
  if (!name) return `access: unknown grant target kind ""`;
  const fits =
    kind === "KIND_CONNECTOR"
      ? !!c && !table && !set
      : kind === "KIND_TABLE"
        ? !!c && !!table && !set
        : kind === "KIND_DOCUMENT_SET"
          ? !c && !table && !!set
          : !c && !table && !set;
  return fits
    ? {
        kind: t.kind,
        ...(c ? { connectorId: c } : {}),
        ...(table ? { table } : {}),
        ...(set ? { documentSetId: set } : {}),
      }
    : `access: a ${name} grant can't name connector "${c}", table "${table}" and set "${set}"`;
}

const MAX_GRANTS = 1000,
  MAX_TEAMS = 100,
  MAX_TEAM_MEMBERS = 1000,
  MAX_TEAM_NAME = 120;

/** A team's trimmed name and its members, once each, or the WFE's refusal. */
function teamOf(
  workspaceId: string,
  body: Partial<FoundryTeamRequest> | undefined,
): { name: string; members: string[] } | MockReply {
  const name = (body?.name || "").trim(),
    members = body?.memberUserIds || [];
  if (!name || [...name].length > MAX_TEAM_NAME)
    return fail(
      "INVALID_ARGUMENT",
      `a team's name is 1 to ${MAX_TEAM_NAME} characters`,
    );
  if (members.length > MAX_TEAM_MEMBERS)
    return fail(
      "INVALID_ARGUMENT",
      `a team has at most ${MAX_TEAM_MEMBERS} members`,
    );
  for (const userId of members)
    if (
      !db.memberships.some(
        (m) => m.workspaceId === workspaceId && m.userId === userId,
      )
    )
      return fail(
        "INVALID_ARGUMENT",
        `${userId} is not a member of the workspace`,
      );
  return { name, members: [...new Set(members)] };
}
const nameTaken = (workspaceId: string, name: string, except = "") =>
  state.teams.some(
    (t) =>
      t.workspaceId === workspaceId &&
      t.id !== except &&
      t.name.toLowerCase() === name.toLowerCase(),
  );

const A = `${W}/access` as const;
/** A change's oneof as optional fields, as a request may carry any of them. */
type UnionToFields<U> = {
  [K in U extends unknown ? keyof U : never]: U extends Record<K, infer V>
    ? V
    : never;
};

export const accessRoutes: MockRoute[] = [
  {
    method: "GET",
    path: A,
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const grants = grantsOf(m.workspaceId);
      // Each principal's targets, in the order its first grant was made.
      const held = new Map<
        string,
        Principal & { targets: FoundryAccessTarget[] }
      >();
      for (const g of grants) {
        const k = principalKey(g.principal);
        held.set(k, held.get(k) || { ...g.principal, targets: [] });
        held.get(k)!.targets.push(g.target);
      }
      // Each as it reads them: a team as no one in any source, since each
      // member reads as themselves.
      const readers = [...held.values()].map((p) => ({
        p,
        r: readerOf(m.workspaceId, p, p.targets),
      }));
      // The principals a permission's set names in this workspace.
      const principalsIn = (keys: Set<string>) =>
        [...keys]
          .map((k) => k.split("\u001f"))
          .filter(([ws]) => ws === m.workspaceId)
          .map(([, key]) => {
            const [kind, ...id] = key!.split(":");
            return { kind, id: id.join(":") } as FoundryPrincipal;
          });
      const ontologies: FoundryOntologyAccess[] = [
        ...currentInputs(m.workspaceId),
      ]
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([ontologyId, l]) => ({
          ontologyId,
          loadId: l.loadId,
          inputs: inputsOut(l.inputs),
          readers: readers
            .filter(({ r }) => covers(r, l.inputs))
            .map(({ p }): FoundryPrincipal => ({ kind: p.kind, id: p.id })),
          partialReaders: readers
            .filter(({ r }) => !covers(r, l.inputs) && reaches(r, l.inputs))
            .map(({ p }): FoundryPrincipal => ({ kind: p.kind, id: p.id })),
        }));
      return ok({
        grants: grants.map(grantOut),
        ontologies,
        teams: state.teams
          .filter((t) => t.workspaceId === m.workspaceId)
          .sort((a, b) => a.name.localeCompare(b.name))
          .map(teamOut),
        restrictedUserIds: [...state.restricted]
          .map((k) => k.split("\u001f"))
          .filter(([ws]) => ws === m.workspaceId)
          .map(([, userId]) => userId!),
        workflowsOff: principalsIn(state.workflowsOff),
        syncsOn: principalsIn(state.syncsOn),
      } satisfies ListFoundryAccessResponse);
    },
  },
  {
    method: "PUT",
    path: `${A}/grants`,
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const body = (req.body || {}) as Partial<SetFoundryAccessGrantsRequest>;
      const p = body.principal;
      if (!p?.kind || !PRINCIPAL_KINDS.has(p.kind) || !p.id)
        return fail(
          "INVALID_ARGUMENT",
          "name a principal: a user, a service credential or a team, and its id",
        );
      const principal: Principal = { kind: p.kind, id: p.id };
      if (body.syncs && principal.kind !== "KIND_SERVICE_CREDENTIAL")
        return fail(
          "INVALID_ARGUMENT",
          "only a service credential may have the Syncs permission",
        );
      if ((body.targets || []).length > MAX_GRANTS)
        return fail(
          "INVALID_ARGUMENT",
          `a principal holds at most ${MAX_GRANTS} grants`,
        );
      const targets: FoundryAccessTarget[] = [];
      for (const t of body.targets || []) {
        const parsed = parseTarget(t);
        if (typeof parsed === "string") return fail("INVALID_ARGUMENT", parsed);
        if (!targets.some((x) => targetKey(x) === targetKey(parsed)))
          targets.push(parsed);
      }
      // Sources restrict whoever they reach, so they go only to whom they can confine.
      const team =
        principal.kind === "KIND_TEAM"
          ? state.teams.find(
              (t) => t.workspaceId === m.workspaceId && t.id === principal.id,
            )
          : undefined;
      // Only what's new has to confine them: taking some away is always allowed.
      let leaveOut: string[] = [];
      const holding = state.grants.filter(
        (g) =>
          g.workspaceId === m.workspaceId &&
          principalKey(g.principal) === principalKey(principal),
      );
      if (
        !holdsAll(
          holding.map((g) => g.target),
          targets,
        )
      ) {
        if (principal.kind === "KIND_USER") {
          const refused = unconfinable(m.workspaceId, principal.id);
          if (refused) return refused;
        }
        if (principal.kind === "KIND_TEAM") {
          if (!team) return fail("NOT_FOUND", "the workspace has no such team");
          // A synced team's members are its group's: it leaves out whom
          // its grants can't confine instead of refusing them.
          if (team.directory)
            leaveOut = rawMembers(m.workspaceId, team.memberUserIds);
          else if (anyRaw(m.workspaceId, team.memberUserIds))
            return fail("FAILED_PRECONDITION", TEAM_RAW_ACCESS);
        }
      }
      const connectors = new Set(
          workspaceConnectors(m.workspaceId).map((c) => c.id),
        ),
        sets = new Set(documentSets(m.workspaceId).map((s) => s.id));
      if (
        targets.some((t) =>
          t.kind === "KIND_DOCUMENT_SET"
            ? !sets.has(t.documentSetId!)
            : t.kind !== "KIND_ENRICHMENT" &&
              t.kind !== "KIND_WORKSPACE" &&
              !connectors.has(t.connectorId!),
        )
      )
        return fail(
          "NOT_FOUND",
          "a connector or document set to grant is not in the workspace",
        );
      // Grants kept keep their id and creation.
      const k = principalKey(principal),
        mine = (g: StoredGrant) =>
          g.workspaceId === m.workspaceId && principalKey(g.principal) === k;
      const kept = state.grants.filter(
        (g) =>
          mine(g) && targets.some((t) => targetKey(t) === targetKey(g.target)),
      );
      const added = targets
        .filter((t) => !kept.some((g) => targetKey(g.target) === targetKey(t)))
        .map(
          (target): StoredGrant => ({
            id: id("grant"),
            workspaceId: m.workspaceId,
            principal,
            target,
            createdByUserId: req.principal.user.id,
            createdAt: now(),
          }),
        );
      state.grants = [
        ...state.grants.filter((g) => !mine(g) || kept.includes(g)),
        ...added,
      ];
      if (team?.directory && leaveOut.length) {
        team.memberUserIds = team.memberUserIds.filter(
          (u) => !leaveOut.includes(u),
        );
        team.directory.leftOutUserIds = [
          ...new Set([...team.directory.leftOutUserIds, ...leaveOut]),
        ].sort();
      }
      if (targets.length > 0) {
        if (principal.kind === "KIND_USER")
          restrict(m.workspaceId, [principal.id]);
        if (team) restrict(m.workspaceId, team.memberUserIds);
      }
      const off = `${m.workspaceId}\u001f${principalKey(principal)}`;
      if (body.workflows === true) state.workflowsOff.delete(off);
      if (body.workflows === false) state.workflowsOff.add(off);
      if (body.syncs === true) state.syncsOn.add(off);
      if (body.syncs === false) state.syncsOn.delete(off);
      return ok({
        grants: grantsOf(m.workspaceId).filter(mine).map(grantOut),
        workflows: !state.workflowsOff.has(off),
        syncs: state.syncsOn.has(off),
      } satisfies SetFoundryAccessGrantsResponse);
    },
  },
  {
    method: "POST",
    path: `${A}:preview`,
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const ws = m.workspaceId,
        change = (req.body?.change || {}) as Partial<
          UnionToFields<FoundryAccessChange>
        >;
      const grants = grantsOf(ws);
      if (!grants.length)
        return ok({} satisfies PreviewFoundryAccessChangeResponse);
      const before = currentInputs(ws);
      const after = new Map<string, Inputs>();
      let keep = (_: StoredGrant) => true;
      if (change.loadVersion) {
        const { ontologyId, versionId } = change.loadVersion;
        const o = ontologyById(ontologyId);
        if (!o || o.workspaceId !== ws)
          return fail("NOT_FOUND", "ontology not found");
        const inputs = versionAccessInputs(ws, o.id, versionId);
        if ("status" in inputs) return inputs;
        after.set(o.id, inputs);
      } else if (change.deleteConnector) {
        const connectorId = change.deleteConnector;
        if (!workspaceConnectors(ws).some((c) => c.id === connectorId))
          return fail("NOT_FOUND", "connector not found");
        const owned = documentSets(ws)
          .filter((s) => s.connector?.connectorId === connectorId)
          .map((s) => s.id);
        // Deleting a connector deletes its grants and its sets' grants.
        keep = (g) =>
          g.target.connectorId !== connectorId &&
          !owned.includes(g.target.documentSetId || "");
        for (const [o, l] of before) after.set(o, l.inputs);
      } else if (change.moveDocument) {
        const { documentId, documentSetId } = change.moveDocument;
        if (!documentSets(ws).some((s) => s.id === documentSetId))
          return fail("NOT_FOUND", "document set not found");
        // The document's old set may stay for its others; only the new one
        // can take a load away.
        const moved = {
          setId: documentSetId,
          connectorId: setConnector(documentSetId),
        };
        for (const [o, l] of before)
          if (holds(o, l.loadId, l.versionId, documentId))
            after.set(o, { ...l.inputs, sets: [...l.inputs.sets, moved] });
      } else return fail("INVALID_ARGUMENT", "name a change");
      const held = new Map<
        string,
        {
          p: Principal;
          now: FoundryAccessTarget[];
          then: FoundryAccessTarget[];
        }
      >();
      for (const g of grants) {
        const k = principalKey(g.principal),
          h = held.get(k) || { p: g.principal, now: [], then: [] };
        h.now.push(g.target);
        if (keep(g)) h.then.push(g.target);
        held.set(k, h);
      }
      const narrowed = [...held.values()].map((h) => ({
        p: h.p,
        now: readerOf(ws, h.p, h.now),
        then: readerOf(ws, h.p, h.then),
      }));
      const losses = [...after.keys()].sort().flatMap((ontologyId) => {
        const was = before.get(ontologyId);
        return narrowed
          .filter(
            (h) =>
              was &&
              covers(h.now, was.inputs) &&
              !covers(h.then, after.get(ontologyId)!),
          )
          .map((h) => ({
            principal: h.p,
            ontologyId,
            keepsPart: reaches(h.then, after.get(ontologyId)!),
          }));
      });
      return ok({ losses } satisfies PreviewFoundryAccessChangeResponse);
    },
  },
  {
    method: "GET",
    path: `${A}/me`,
    handle: (req) => {
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      if (isReply(m)) return m;
      const targets = userTargets(m.workspaceId, m.userId),
        reader = readerOf(
          m.workspaceId,
          { kind: "KIND_USER", id: m.userId },
          targets,
        ),
        loads = heldLoads(m.workspaceId, reader);
      return ok({
        grantee: !!req.grantee,
        hasGrants: targets.length > 0,
        workflows: !req.grantee || workflowsOn(m.workspaceId, m.userId),
        ontologyIds: [...loads.keys()].sort(),
        partialOntologyIds: [...loads]
          .filter(([, l]) => l.partial)
          .map(([o]) => o)
          .sort(),
        // What Founder records a restricted member's thread read under;
        // left out when none, as the WFE's JSON leaves an empty list out.
        ...(req.grantee &&
          visibleItems(reader).length > 0 && {
            sourceItems: visibleItems(reader).map((i) => ({
              connectorId: i.connectorId,
              itemKey: i.item,
            })),
          }),
      } satisfies GetMyFoundryAccessResponse);
    },
  },
  {
    // The connections whose sources' own permissions narrow grants (owners
    // and admins; a grantee is refused, as RULES names it not): each live
    // Slack connector, oldest first, with its last read's channel counts,
    // stale while never read or no longer fresh, and whom of the people it
    // narrows (restricted members, and the members of teams with grants) it
    // has no account for or knows as a guest. Slack's directory stays here.
    method: "GET",
    path: `${A}/sources`,
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const ws = m.workspaceId,
        granted = new Set(
          grantsOf(ws)
            .filter((g) => g.principal.kind === "KIND_TEAM")
            .map((g) => g.principal.id),
        ),
        narrowed = [
          ...new Set([
            ...[...state.restricted].flatMap((k) => {
              const [w, userId] = k.split("\u001f");
              return w === ws ? [userId!] : [];
            }),
            ...state.teams
              .filter((t) => t.workspaceId === ws && granted.has(t.id))
              .flatMap((t) => t.memberUserIds),
          ]),
        ].sort();
      return ok({
        sources: workspaceConnectors(ws)
          .filter((c) => AUDIENCED.has(c.kind))
          .map((c) => {
            const a = connectorAudiences(c.id),
              items = a?.items || [],
              account = (userId: string) => {
                const email = userEmail(userId);
                return email
                  ? a?.people?.find((p) => p.email === email)
                  : undefined;
              };
            return {
              connectorId: c.id,
              kind: c.kind,
              readAt: a?.readAt,
              stale: !audiencesFresh(a),
              // Why the newest read failed: a read that works clears it.
              problem: a?.problem,
              everyoneItems: items.filter((i) => i.members === "everyone")
                .length,
              membersItems: items.filter((i) => i.members !== "everyone")
                .length,
              grantees: narrowed.length,
              unmatchedUserIds: narrowed.filter((u) => !account(u)),
              guestUserIds: narrowed.filter((u) => account(u)?.guest),
            };
          }),
      } satisfies ListFoundrySourceAudiencesResponse);
    },
  },
  {
    method: "PUT",
    path: `${A}/members/{userId}`,
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const restricted = !!req.body?.restricted,
        userId = req.params.userId!;
      if (restricted) {
        const refused = unconfinable(m.workspaceId, userId);
        if (refused) return refused;
        restrict(m.workspaceId, [userId]);
      } else {
        const principals = new Set([
          principalKey({ kind: "KIND_USER", id: userId }),
          ...state.teams
            .filter(
              (t) =>
                t.workspaceId === m.workspaceId &&
                t.memberUserIds.includes(userId),
            )
            .map((t) => principalKey({ kind: "KIND_TEAM", id: t.id })),
        ]);
        if (
          state.grants.some(
            (g) =>
              g.workspaceId === m.workspaceId &&
              principals.has(principalKey(g.principal)),
          )
        )
          return fail(
            "FAILED_PRECONDITION",
            "this member holds sources, their own or a team's; take those away first",
          );
        state.restricted.delete(restrictedKey(m.workspaceId, userId));
      }
      return ok({ restricted } satisfies SetFoundryMemberRestrictedResponse);
    },
  },
  {
    method: "POST",
    path: `${A}/teams`,
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const team = teamOf(m.workspaceId, req.body);
      if ("status" in team) return team;
      if (
        state.teams.filter(
          (t) => t.workspaceId === m.workspaceId && !t.directory,
        ).length >= MAX_TEAMS
      )
        return fail(
          "FAILED_PRECONDITION",
          `a workspace has at most ${MAX_TEAMS} teams`,
        );
      if (nameTaken(m.workspaceId, team.name))
        return fail("ALREADY_EXISTS", "the workspace has a team of that name");
      const t: StoredTeam = {
        id: id("team"),
        workspaceId: m.workspaceId,
        name: team.name,
        memberUserIds: team.members,
        createdByUserId: req.principal.user.id,
        createdAt: now(),
      };
      state.teams.push(t);
      return ok({ team: teamOut(t) } satisfies FoundryTeamResponse);
    },
  },
  {
    method: "PUT",
    path: `${A}/teams/{teamId}`,
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const team = teamOf(m.workspaceId, req.body);
      if ("status" in team) return team;
      const t = state.teams.find(
        (x) => x.workspaceId === m.workspaceId && x.id === req.params.teamId,
      );
      if (!t) return fail("NOT_FOUND", "team not found");
      const refused = synced(t);
      if (refused) return refused;
      if (nameTaken(m.workspaceId, team.name, t.id))
        return fail("ALREADY_EXISTS", "the workspace has a team of that name");
      const holds = state.grants.some(
        (g) => g.principal.kind === "KIND_TEAM" && g.principal.id === t.id,
      );
      // Only who joins: someone given raw access since doesn't stop a rename.
      if (
        holds &&
        anyRaw(
          m.workspaceId,
          team.members.filter((u) => !t.memberUserIds.includes(u)),
        )
      )
        return fail("FAILED_PRECONDITION", TEAM_RAW_ACCESS);
      Object.assign(t, { name: team.name, memberUserIds: team.members });
      if (holds) restrict(m.workspaceId, t.memberUserIds);
      return ok({ team: teamOut(t) } satisfies FoundryTeamResponse);
    },
  },
  {
    method: "DELETE",
    path: `${A}/teams/{teamId}`,
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const teamId = req.params.teamId!;
      const t = state.teams.find(
        (x) => x.workspaceId === m.workspaceId && x.id === teamId,
      );
      const refused = t && synced(t);
      if (refused) return refused;
      if (!t) return fail("NOT_FOUND", "team not found");
      state.teams = state.teams.filter((t) => t.id !== teamId);
      state.grants = state.grants.filter(
        (g) => !(g.principal.kind === "KIND_TEAM" && g.principal.id === teamId),
      );
      state.workflowsOff.delete(
        `${m.workspaceId}\u001f${principalKey({ kind: "KIND_TEAM", id: teamId })}`,
      );
      return ok({});
    },
  },

  // The WFE's agents' keys: listed (revoked ones too, with revokedAt), made
  // with their token shown once, and revoked, by owners and admins.
  {
    method: "GET",
    path: "/v1/workspaces/{workspaceId}/service-credentials",
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      return ok({
        credentials: state.credentials
          .filter((c) => c.workspaceId === m.workspaceId)
          .map(credentialOut),
      } satisfies ListServiceCredentialsResponse);
    },
  },
  {
    method: "POST",
    path: "/v1/workspaces/{workspaceId}/service-credentials",
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const body = (req.body || {}) as Partial<CreateServiceCredentialRequest>;
      const name = (body.name || "").trim();
      if (!name || [...name].length > 100)
        return fail("INVALID_ARGUMENT", "name must be 1 to 100 characters");
      const token = `hlxs_${randomBytes(24).toString("hex")}`,
        at = now();
      const c: StoredCredential = {
        id: id("sc"),
        workspaceId: m.workspaceId,
        name,
        tokenPrefix: token.slice(0, 11),
        workspaceOwner: { workspaceId: m.workspaceId },
        grants: structuredClone(body.grants || []),
        createdBy: req.principal.user.id,
        expiresAt: null,
        revokedAt: null,
        lastUsedAt: null,
        timestamps: { createdAt: at, updatedAt: at },
      };
      state.credentials.push(c);
      return ok({
        credential: credentialOut(c),
        token,
      } satisfies CreateServiceCredentialResponse);
    },
  },
  {
    method: "DELETE",
    path: "/v1/workspaces/{workspaceId}/service-credentials/{id}",
    handle: (req) => {
      const m = manager(req);
      if (isReply(m)) return m;
      const c = state.credentials.find(
        (x) =>
          x.workspaceId === m.workspaceId &&
          x.id === req.params.id &&
          !x.revokedAt,
      );
      if (!c) return fail("NOT_FOUND", "service credential not found");
      revoke(c);
      return ok({});
    },
  },
];
