// WFE REST payloads, written by hand from the contracts (each type names its
// swagger definition): Foundry's own routes, /v1/foundry and
// /v1/workspaces/{workspaceId}/foundry (the Data and Ontology areas, the
// Foundry plan, usage, enrichment and AI models), from
// contract/foundry.swagger.json, and the rest from contract/wfe.swagger.json.
// grpc-gateway JSON: camelCase fields, enums as their names, int64 as strings,
// timestamps as RFC 3339 strings, and a field at its default value may be left
// out, so every field is optional unless the WFE always sets it. Every WFE
// type the app uses lives in this one module: areas add theirs under a
// heading of their own.

// The engine's entity ref, which its Ask JSON shares with its Read JSON.
import type { EntityRef } from "./foundry-read";

// ---------------------------------------------------------------- Common

/** rpcStatus: the body of every non-2xx WFE response. `code` is a gRPC code. */
export type RpcStatus = {
  code?: number;
  message?: string;
  details?: unknown[];
};

/** v1Timestamps */
export type Timestamps = {
  createdAt?: string;
  updatedAt?: string;
  deletedAt?: string;
  startedAt?: string;
  finishedAt?: string;
};

/** v1Page: list requests send it as `page.size` and `page.token` query params. */
export type Page = { size?: number; token?: string };

/** v1ResourceStatus */
export type ResourceStatus =
  | "RESOURCE_STATUS_UNSPECIFIED"
  | "RESOURCE_STATUS_PENDING"
  | "RESOURCE_STATUS_PROVISIONING"
  | "RESOURCE_STATUS_ACTIVE"
  | "RESOURCE_STATUS_DELETING"
  | "RESOURCE_STATUS_DELETED"
  | "RESOURCE_STATUS_FAILED";

// ---------------------------------------------------------------- Auth

/** v1AuthApplication. Foundry always signs in as AUTH_APPLICATION_FOUNDRY. */
export type AuthApplication =
  | "AUTH_APPLICATION_UNSPECIFIED"
  | "AUTH_APPLICATION_HELIX"
  | "AUTH_APPLICATION_FOUNDRY";
export const FOUNDRY_APPLICATION: AuthApplication = "AUTH_APPLICATION_FOUNDRY";

/** v1AuthProvider */
export type AuthProvider =
  | "AUTH_PROVIDER_UNSPECIFIED"
  | "AUTH_PROVIDER_GITHUB"
  | "AUTH_PROVIDER_GOOGLE"
  | "AUTH_PROVIDER_MICROSOFT"
  | "AUTH_PROVIDER_SSO";

/** v1StartLoginRequest: POST /v1/auth/login:start */
export type StartLoginRequest = {
  redirectUri: string;
  provider: AuthProvider;
  application: AuthApplication;
  invitationSession?: string;
  // Required for AUTH_PROVIDER_SSO, which routes by its domain.
  email?: string;
};
/** v1StartLoginResponse: the WorkOS authorize URL and the pending login. */
export type StartLoginResponse = { url?: string; sessionId?: string };

/** v1ExchangeAuthCodeRequest: POST /v1/auth/exchange */
export type ExchangeAuthCodeRequest = {
  sessionId: string;
  code: string;
  state: string;
};
/**
 * v1ExchangeAuthCodeResponse. Tokens, or no tokens and one of: the code
 * WorkOS emailed to `email` is needed (emailVerificationRequired: VerifyEmail
 * under the same sessionId), or the email's company requires its single
 * sign-on (ssoRequired: a new login with AUTH_PROVIDER_SSO and `email`).
 */
export type ExchangeAuthCodeResponse = {
  accessToken?: string;
  refreshToken?: string;
  expiresAt?: string;
  email?: string;
  emailVerificationRequired?: boolean;
  workspaceId?: string;
  invitationOnboarding?: boolean;
  ssoRequired?: boolean;
};

/** v1VerifyEmailRequest: POST /v1/auth/verify-email, under the exchange's sessionId. */
export type VerifyEmailRequest = { sessionId: string; code: string };
/**
 * v1VerifyEmailResponse: tokens, or ssoRequired as an exchange answers it.
 * A wrong code is INVALID_ARGUMENT and keeps the session for another try;
 * an expired or unknown one is UNAUTHENTICATED.
 */
export type VerifyEmailResponse = {
  accessToken?: string;
  refreshToken?: string;
  expiresAt?: string;
  email?: string;
  workspaceId?: string;
  invitationOnboarding?: boolean;
  ssoRequired?: boolean;
};

/** v1SignInWithPasswordRequest: POST /v1/auth/password:sign-in */
export type SignInWithPasswordRequest = {
  email: string;
  password: string;
  application: AuthApplication;
};
/**
 * v1SignUpWithPasswordRequest: POST /v1/auth/password:sign-up. WorkOS makes
 * the user, then it signs in as SignInWithPassword does. An email with an
 * account is ALREADY_EXISTS, a password WorkOS refuses INVALID_ARGUMENT with
 * its reasons.
 */
export type SignUpWithPasswordRequest = {
  email: string;
  password: string;
  firstName?: string;
  lastName?: string;
  application: AuthApplication;
};
/**
 * v1CompleteInvitationSignUpRequest: POST
 * /v1/auth/password:complete-invitation. Sets the first password of an
 * invited account that has never signed in, with the `password_setup`
 * session the WFE's /invited landing handed the site, then signs in as
 * SignInWithPassword does. A session that ran out or was used is
 * FAILED_PRECONDITION or UNAUTHENTICATED, a password WorkOS refuses
 * INVALID_ARGUMENT with its reasons.
 */
export type CompleteInvitationSignUpRequest = {
  session: string;
  password: string;
  firstName?: string;
  lastName?: string;
  application: AuthApplication;
};
/**
 * v1PasswordAuthResponse, both password calls' answer: tokens, or none and
 * one of an exchange's two detours. emailVerificationRequired comes with the
 * `sessionId` VerifyEmail takes the emailed code under.
 */
export type PasswordAuthResponse = {
  accessToken?: string;
  refreshToken?: string;
  expiresAt?: string;
  email?: string;
  emailVerificationRequired?: boolean;
  sessionId?: string;
  workspaceId?: string;
  invitationOnboarding?: boolean;
  ssoRequired?: boolean;
};
/**
 * v1RequestPasswordResetRequest: POST /v1/auth/password:forgot. WorkOS emails
 * a link to the application's reset page (Foundry's /reset-password?token=),
 * and answers the same for an address without an account.
 */
export type RequestPasswordResetRequest = {
  email: string;
  application: AuthApplication;
};
/** v1ResetPasswordRequest: POST /v1/auth/password:reset, the emailed link's token. */
export type ResetPasswordRequest = { token: string; newPassword: string };

/** v1RefreshSessionRequest: POST /v1/auth/refresh (the BFF refreshes through WorkOS). */
export type RefreshSessionRequest = {
  refreshToken: string;
  application: AuthApplication;
};
/** v1RefreshSessionResponse */
export type RefreshSessionResponse = {
  accessToken?: string;
  refreshToken?: string;
  expiresAt?: string;
};

// ---------------------------------------------------------------- Identity

/** v1User: a Helix user. `id` is the Helix user ID, not the WorkOS one. */
export type User = {
  id: string;
  email?: string;
  displayName?: string;
  timestamps?: Timestamps;
};

/** v1WorkspaceRole */
export type WorkspaceRole =
  | "WORKSPACE_ROLE_UNSPECIFIED"
  | "WORKSPACE_ROLE_ADMIN"
  | "WORKSPACE_ROLE_MEMBER"
  | "WORKSPACE_ROLE_OWNER";

/**
 * v1ResourceScope: which projects a scope reaches. `mode` is "all", "none"
 * or "selected" (then `projectIds` names them); unset reads as none.
 */
export type ResourceScope = { mode?: string; projectIds?: string[] };

/**
 * v1ProjectAccess: a member's effective project policy. `write`, `queryRead`
 * or `queryWrite` reaching any project lets them read databases outside
 * Foundry, so they can't be restricted to source grants.
 */
export type ProjectAccess = {
  version?: string;
  read?: ResourceScope;
  write?: ResourceScope;
  queryRead?: ResourceScope;
  queryWrite?: ResourceScope;
};

/**
 * v1WorkspaceMember. `directoryProvider` names the directory managing the
 * member ("Okta", or "your directory"), empty when none does: such a member
 * is removed there. `directoryRole`: their role comes from its groups, so it
 * can't be changed here.
 */
export type WorkspaceMember = {
  id?: string;
  workspaceId: string;
  user?: User;
  role?: WorkspaceRole;
  timestamps?: Timestamps;
  projectAccess?: ProjectAccess;
  directoryProvider?: string;
  directoryRole?: boolean;
};

/**
 * v1WhoamiResponse: GET /v1/whoami. `workspaces` are the user's memberships.
 * `sendsEmail` is a standalone or team install's directory's alone
 * (contract/directory.swagger.json): whether it emails (local.mail, the
 * backend's `Host.SendsMail`). Hosted's WFE sends none, as hosted always
 * emails.
 */
export type WhoamiResponse = {
  user: User;
  workspaces?: WorkspaceMember[];
  sendsEmail?: boolean;
};

// ---------------------------------------------------------------- Workspaces

/** v1WorkspaceSettings */
export type WorkspaceSettings = { aiInsightsEnabled?: boolean };

/** v1Workspace. Network fields (cidr, vpcId, subnets, tofuStateKey) are left out. */
export type Workspace = {
  id: string;
  slug?: string;
  displayName?: string;
  region?: string;
  status?: ResourceStatus;
  iconUrl?: string;
  settings?: WorkspaceSettings;
  timestamps?: Timestamps;
};

/** helixwfev1ListWorkspacesResponse: GET /v1/workspaces (the caller's workspaces). */
export type ListWorkspacesResponse = {
  workspaces?: Workspace[];
  nextPageToken?: string;
};

/**
 * helixwfev1CreateWorkspaceRequest: POST /v1/workspaces. `region` is
 * required; `slug` is lowercase letters, numbers, "-" and "_", starting with a
 * letter or number, at most 64 characters.
 */
export type CreateWorkspaceRequest = {
  slug: string;
  region: string;
  displayName?: string;
  /** Kept as the person's signup source if it is the first workspace they own. */
  attribution?: SignupAttribution;
};

/**
 * v1SignupAttribution: the site's first touch (src/web/first-touch.ts), its
 * utm_ tags and referring host, each a tag of lowercase [a-z0-9._-], at most
 * 40 characters. The WFE keeps only that much of any value.
 */
export type SignupAttribution = {
  utmSource?: string;
  utmMedium?: string;
  utmCampaign?: string;
  referrerDomain?: string;
};

/** helixwfev1ListWorkspaceMembersResponse: GET /v1/workspaces/{workspaceId}/members */
export type ListWorkspaceMembersResponse = {
  members?: WorkspaceMember[];
  nextPageToken?: string;
};

/**
 * WfeServiceInviteWorkspaceMemberBody: POST
 * /v1/workspaces/{workspaceId}/members:invite, answered with `{}`. Needs
 * workspace.members.manage (owners and admins); inviting an owner needs
 * ownership management. A member or a pending invitation with the same email
 * is ALREADY_EXISTS.
 */
export type InviteWorkspaceMemberRequest = {
  email: string;
  role: WorkspaceRole;
};

// ---------------------------------------------------------------- Members

// Role changes, removal and pending invitations (Settings › Members). Each
// needs workspace.members.manage (owners and admins); an owner's role, an
// owner's removal and an invitation that gives owner also need
// workspace.ownership.manage (owners). Hosted, these are the WFE's: its
// invitations are WorkOS's, sent by email. In a team build they are the
// install's directory's (contract/directory.swagger.json), in the same
// shapes: an invitation is a role given to an email, sent nowhere, which
// that person gets the first time they sign in with the company's SSO, and
// inviting someone already in changes their role.

/**
 * v1WorkspaceInvitation: a pending invitation. Hosted, it lapses at
 * `expiresAt`; a team install's never expire (`expiresAt` empty).
 */
export type WorkspaceInvitation = {
  id: string;
  workspaceId?: string;
  email?: string;
  role?: WorkspaceRole;
  expiresAt?: string;
  timestamps?: Timestamps;
};

/**
 * v1ListWorkspaceInvitationsResponse: GET
 * /v1/workspaces/{workspaceId}/invitations?page.size=&page.token=, the
 * pending ones only. Hosted, a page is 50 by default and at most 100.
 */
export type ListWorkspaceInvitationsResponse = {
  invitations?: WorkspaceInvitation[];
  nextPageToken?: string;
};

/**
 * WfeServiceUpdateMemberRoleBody: PATCH
 * /v1/workspaces/{workspaceId}/members/{userId}. Owners set any role;
 * admins only admin or member, never on an owner. The last owner can't be
 * moved down (FAILED_PRECONDITION), nor, hosted, a member whose role comes
 * from their directory's groups, nor, in a team install, oneself or an
 * owner the install names. Hosted, `projectAccess` is a member's whole
 * policy: left out, a role change gives the role's default.
 */
export type UpdateMemberRoleRequest = {
  role: WorkspaceRole;
  projectAccess?: ProjectAccess;
};
/** v1UpdateMemberRoleResponse */
export type UpdateMemberRoleResponse = { member?: WorkspaceMember };
// DELETE /v1/workspaces/{workspaceId}/members/{userId} answers {}, with the
// owners' rules of a role change. Hosted, a member a directory manages is
// removed there (FAILED_PRECONDITION), and people may remove themselves; a
// team install's removed person is signed out at once and can't sign in
// again until invited again, and no one removes themselves.

// DELETE /v1/workspaces/{workspaceId}/invitations/{invitationId} answers {}:
// revoking one already revoked too; hosted, an accepted or expired one is
// FAILED_PRECONDITION ("invitation is accepted").

/**
 * v1ResendWorkspaceInvitationResponse: POST
 * /v1/workspaces/{workspaceId}/invitations/{invitationId}:resend with `{}`
 * (hosted only): the same invitation, emailed again. One no longer pending
 * is FAILED_PRECONDITION.
 */
export type ResendWorkspaceInvitationResponse = {
  invitation?: WorkspaceInvitation;
};

// ---------------------------------------------------------------- Directory sync

/**
 * v1WorkspaceDirectory: GET /v1/workspaces/{workspaceId}/directory, the
 * workspace's directory (SCIM through WorkOS) as its last sync saw it. Needs
 * workspace.members.manage (owners and admins). A workspace without the SSO
 * entitlement answers `{workspaceId}` alone (`entitled` false); `directory`
 * is unset until an IT admin connects one in the Admin Portal. Roles from
 * groups stay in the Helix dashboard: Foundry reads `groups` only to count
 * them.
 */
export type WorkspaceDirectory = {
  workspaceId?: string;
  entitled?: boolean;
  directory?: DirectoryConnection;
  rolesFromDirectory?: boolean;
  groups?: DirectoryGroup[];
  issues?: DirectoryIssue[];
  syncState?: DirectorySyncState;
  syncError?: string;
  lastSyncedAt?: string;
  userCount?: number;
  managedMemberCount?: number;
};

/** v1DirectoryConnection: `provider` is the name people know ("Okta"), or empty. */
export type DirectoryConnection = {
  id?: string;
  type?: string;
  provider?: string;
  name?: string;
  state?: DirectoryState;
};

export type DirectoryState =
  | "DIRECTORY_STATE_UNSPECIFIED"
  | "DIRECTORY_STATE_LINKED"
  | "DIRECTORY_STATE_VALIDATING"
  | "DIRECTORY_STATE_INVALID_CREDENTIALS"
  | "DIRECTORY_STATE_UNLINKED"
  | "DIRECTORY_STATE_DELETING";

export type DirectorySyncState =
  | "DIRECTORY_SYNC_STATE_UNSPECIFIED"
  | "DIRECTORY_SYNC_STATE_IDLE"
  | "DIRECTORY_SYNC_STATE_PENDING"
  | "DIRECTORY_SYNC_STATE_FAILED";

/** v1DirectoryGroup: `foundryTeamId` is the team it syncs to. */
export type DirectoryGroup = {
  id?: string;
  name?: string;
  memberCount?: number;
  role?: WorkspaceRole;
  foundryTeamId?: string;
};

/** v1DirectoryIssue: about a person (email, userId, displayName) or a group. */
export type DirectoryIssue = {
  kind?: DirectoryIssueKind;
  email?: string;
  userId?: string;
  displayName?: string;
  groupId?: string;
  groupName?: string;
};

export type DirectoryIssueKind =
  | "DIRECTORY_ISSUE_KIND_UNSPECIFIED"
  | "DIRECTORY_ISSUE_KIND_NO_EMAIL"
  | "DIRECTORY_ISSUE_KIND_NOT_PROVISIONED"
  | "DIRECTORY_ISSUE_KIND_PENDING_INVITATION"
  | "DIRECTORY_ISSUE_KIND_OWNER_KEPT"
  | "DIRECTORY_ISSUE_KIND_TOO_MANY_GROUPS"
  | "DIRECTORY_ISSUE_KIND_GROUP_TOO_LARGE"
  | "DIRECTORY_ISSUE_KIND_LEFT_OUT_RAW_ACCESS";

/**
 * WfeServiceCreateDirectoryPortalLinkBody: POST
 * /v1/workspaces/{workspaceId}/directory/portal-link. Needs
 * workspace.sso.manage (owners) and the entitlement (else
 * FAILED_PRECONDITION). `returnUrl`, an http(s) URL, is where the portal's
 * back link goes.
 */
export type CreateDirectoryPortalLinkRequest = { returnUrl?: string };

/** v1CreateDirectoryPortalLinkResponse: a single-use link, valid for minutes. */
export type CreateDirectoryPortalLinkResponse = { link?: string };

/**
 * POST /v1/workspaces/{workspaceId}/directory:sync with `{}`: asks for a sync
 * now (owners), answered with the WorkspaceDirectory. FAILED_PRECONDITION
 * when no directory is connected.
 */
export type SyncWorkspaceDirectoryRequest = Record<string, never>;

// ---------------------------------------------------------------- Plan and billing

/**
 * v1FoundryTier: Free is the absence of a paid plan. Pro and Max are Autumn's
 * foundry-pro and foundry-max, one group, so a workspace holds at most one;
 * Max grants everything Pro grants.
 */
export type FoundryTier =
  | "FOUNDRY_TIER_UNSPECIFIED"
  | "FOUNDRY_TIER_FREE"
  | "FOUNDRY_TIER_PRO"
  | "FOUNDRY_TIER_MAX";
/** The tiers checkout sells. */
export type FoundryPaidTier = Extract<
  FoundryTier,
  "FOUNDRY_TIER_PRO" | "FOUNDRY_TIER_MAX"
>;

/**
 * v1FoundryTrial: a trial of a paid plan. While `startsAt` is ahead it is
 * scheduled, and the plan beside it is still the one the workspace has.
 */
export type FoundryTrial = { startsAt?: string; endsAt?: string };

/** v1FoundryPlanEndedWhy */
export type FoundryPlanEndedWhy =
  | "FOUNDRY_PLAN_ENDED_WHY_UNSPECIFIED"
  | "FOUNDRY_PLAN_ENDED_WHY_TRIAL_OVER"
  | "FOUNDRY_PLAN_ENDED_WHY_PAID_OVER"
  // No trial was given: the workspace's owner had one in another workspace.
  | "FOUNDRY_PLAN_ENDED_WHY_PERSON_HAD_TRIAL";
/**
 * v1FoundryPlanEnded: a workspace that may start no new work. What it holds
 * stays readable; buying a plan starts it again.
 */
export type FoundryPlanEnded = {
  at?: string;
  why?: FoundryPlanEndedWhy;
};

/** v1FoundryPlan: where a workspace stands with its Foundry plan now. */
export type FoundryPlan = {
  tier?: FoundryTier;
  // A paid plan with an unpaid invoice.
  pastDue?: boolean;
  // End of the paid period; unset while nothing is paid.
  currentPeriodEnd?: string;
  // The paid plan ends at currentPeriodEnd unless resumed.
  cancelAtPeriodEnd?: boolean;
  // The code of the plan a paid one is followed by if it isn't renewed: one
  // the workspace is switching to, or free; unset when Foundry then stops
  // working on new data.
  nextPlanCode?: string;
  // At most one (proto oneof state): neither while the workspace pays, or is
  // on the plan nobody buys.
  trial?: FoundryTrial | null;
  ended?: FoundryPlanEnded | null;
};

/**
 * helixwfev1FoundryPlanResponse: GET /v1/foundry/plan?workspaceId=, and the
 * answer of plan:cancel and plan:resume.
 */
export type FoundryPlanResponse = { plan?: FoundryPlan };

/**
 * helixwfev1CreateFoundryProCheckoutRequest: POST /v1/foundry/plan:checkout.
 * `clientToken` is per click: two calls with the same token are one purchase.
 * `tier` is the plan to buy, Pro when unset. Asking for the tier already held
 * attaches nothing and returns the plan; asking for the other one switches.
 */
export type CreateFoundryProCheckoutRequest = {
  workspaceId: string;
  clientToken: string;
  promoCode?: string;
  tier?: FoundryPaidTier;
};
/**
 * helixwfev1CreateFoundryProCheckoutResponse. `checkoutUrl` is the Stripe
 * Checkout page, empty when a card on file was charged; `plan` can read FREE
 * for a moment after a charge.
 */
export type CreateFoundryProCheckoutResponse = {
  checkoutUrl?: string;
  plan?: FoundryPlan;
};

/**
 * helixwfev1CancelFoundryProRequest and helixwfev1ResumeFoundryProRequest:
 * they act on whichever paid plan the workspace holds.
 */
export type FoundryPlanChangeRequest = { workspaceId: string };

/**
 * helixwfev1OpenBillingPortalRequest: POST /v1/billing/portal, the hosted
 * portal of the workspace's billing customer (invoices, payment methods).
 */
export type OpenBillingPortalRequest = { workspaceId: string };
/** helixwfev1OpenBillingPortalResponse */
export type OpenBillingPortalResponse = { portalUrl?: string };

/**
 * google.rpc.ErrorInfo in RpcStatus.details. A Pro-only action on a Free
 * workspace is FAILED_PRECONDITION with reason FOUNDRY_PRO_REQUIRED; Max
 * passes every Pro gate. Work asked for in a workspace whose plan has ended
 * (contract/plan-work.json) is FAILED_PRECONDITION with reason
 * FOUNDRY_PLAN_ENDED and a message for whoever reads it. Work a model does
 * asked for once the workspace has used the AI its plan includes is the same
 * with reason FOUNDRY_AI_ALLOWANCE_USED, and its metadata's `resets_at` is
 * when it starts over, left out when nothing says it will.
 */
export type ErrorInfo = {
  "@type": "type.googleapis.com/google.rpc.ErrorInfo";
  reason?: string;
  domain?: string;
  metadata?: Record<string, string>;
};
export const FOUNDRY_PRO_REQUIRED = "FOUNDRY_PRO_REQUIRED";
export const FOUNDRY_PLAN_ENDED = "FOUNDRY_PLAN_ENDED";
export const FOUNDRY_AI_ALLOWANCE_USED = "FOUNDRY_AI_ALLOWANCE_USED";

// ---------------------------------------------------------------- Usage
// GET /v1/workspaces/{workspaceId}/foundry/usage: the fixed limits every
// workspace has, and how much of the AI its plan includes it has used. Any
// member reads it. (The WFE also sends what the month's AI work cost by
// task, which no page shows.)

/**
 * v1FoundryLimits: the fixed limits the deployment holds every workspace
 * to. Bytes and rows are int64 strings; counts are numbers. A zero
 * `generationTables` is no limit.
 */
export type FoundryLimits = {
  textDocumentMaxBytes?: string;
  tableDocumentMaxBytes?: string;
  pdfDocumentMaxBytes?: string;
  pdfMaxPages?: number;
  uploadedDocuments?: number;
  documentSets?: number;
  connectorSetDocuments?: number;
  syncedTableMaxRows?: string;
  syncedTableMaxBytes?: string;
  syncsRunning?: number;
  apiSources?: number;
  apiSourceTokens?: number;
  generationTables?: number;
  generationsPerHour?: number;
  loadsKept?: number;
  questionsPerHour?: number;
  questionsRunning?: number;
  granteeQuestionsPerHour?: number;
};

/** helixwfev1FoundryUsageResponse */
export type FoundryUsageResponse = {
  limits?: FoundryLimits;
  ai?: FoundryAIAllowance | null;
  // The workspace's plan couldn't be read, so how much is used isn't known;
  // nothing is stopped by it.
  aiUnread?: boolean;
};

/**
 * v1FoundryAIAllowance: how much of the AI the workspace's plan includes is
 * used, as a share of it; no amount is ever sent. Unset where nothing limits
 * it (on an install, before the day allowances decide), for a workspace whose
 * plan ended before it had any, and while its plan can't be read
 * (`aiUnread`). What running work still holds isn't in it.
 */
export type FoundryAIAllowance = {
  // 0 to 1000, and 1000 only once it is used up.
  usedPermille?: number;
  // Unset when nothing says it starts over, as in a trial.
  resetsAt?: string | null;
  period?: FoundryAIPeriod;
  // New work on Helix's key is refused (FOUNDRY_AI_ALLOWANCE_USED).
  usedUp?: boolean;
  // Largest first, adding up to usedPermille: a kind of work that spent
  // anything, were it under a thousandth.
  shares?: FoundryAIShare[];
  // New work runs on a key of the workspace's own, neither counted nor
  // refused.
  ownKey?: boolean;
};

/** v1FoundryAIPeriod: UNSPECIFIED is never sent. */
export type FoundryAIPeriod =
  | "FOUNDRY_AI_PERIOD_UNSPECIFIED"
  | "FOUNDRY_AI_PERIOD_TRIAL"
  | "FOUNDRY_AI_PERIOD_BILLING"
  | "FOUNDRY_AI_PERIOD_MONTH";

/** v1FoundryAIShare: the part of the whole allowance one kind of work used. */
export type FoundryAIShare = {
  work?: FoundryAIWork;
  usedPermille?: number;
};

/** v1FoundryAIWork: agents' own questions are AGENTS, scanned PDFs LOADS,
 * company research FOUNDER, and assessments and review suggestions CHECKS. */
export type FoundryAIWork =
  | "FOUNDRY_AI_WORK_UNSPECIFIED"
  | "FOUNDRY_AI_WORK_QUESTIONS"
  | "FOUNDRY_AI_WORK_FOUNDER"
  | "FOUNDRY_AI_WORK_AGENTS"
  | "FOUNDRY_AI_WORK_LOADS"
  | "FOUNDRY_AI_WORK_DRAFTS"
  | "FOUNDRY_AI_WORK_CHECKS";

// ---------------------------------------------------------------- Workspace: audit log
// GET /v1/workspaces/{workspaceId}/foundry/audit-events (Settings ›
// Security) and .../audit-events:export, owners and admins only: who changed what
// in the workspace, newest first. One event per change made through
// Foundry's API (or a local install's directory), and per change a worker
// made on its own. Both take ListFoundryAuditEventsQuery and answer
// ListFoundryAuditEventsResponse. A filtered page reads at most a window of
// the log: one that stops short says how far back it searched (`scannedTo`)
// and resumes from there with `nextPageToken`, which carries the filter (a
// token sent with another filter is INVALID_ARGUMENT). On Free, history
// starts 30 days ago (`historyStartsAt`) and Export is FAILED_PRECONDITION
// with reason FOUNDRY_PRO_REQUIRED. Export pages hold up to 1,000 events,
// never later than a minute ago, and its first page is itself recorded.
// contract/audit-actions.json lists every action's key with its area, so
// the site's labels are checked against all of them.

/** v1FoundryAuditActorKind: who made a change. */
export type FoundryAuditActorKind =
  | "FOUNDRY_AUDIT_ACTOR_KIND_UNSPECIFIED"
  // A person.
  | "FOUNDRY_AUDIT_ACTOR_KIND_USER"
  // A workspace agent key (a service credential).
  | "FOUNDRY_AUDIT_ACTOR_KIND_AGENT_KEY"
  // An automation's run, for its owner.
  | "FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION"
  // A Foundry worker on its own.
  | "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM";

/**
 * v1FoundryAuditSource: how a change reached Foundry. A user's is APP, MCP,
 * FOUNDER or SLACK; an agent key's MCP, API, FOUNDER or SLACK; an
 * automation's AUTOMATION; a system event's WORKER.
 */
export type FoundryAuditSource =
  | "FOUNDRY_AUDIT_SOURCE_UNSPECIFIED"
  // The Foundry site, or a direct call with a user's session.
  | "FOUNDRY_AUDIT_SOURCE_APP"
  // An agent through the Helix MCP.
  | "FOUNDRY_AUDIT_SOURCE_MCP"
  // A Founder turn on the site.
  | "FOUNDRY_AUDIT_SOURCE_FOUNDER"
  // Founder in Slack.
  | "FOUNDRY_AUDIT_SOURCE_SLACK"
  // A key's own API calls: a partner app, Zapier or an agent key.
  | "FOUNDRY_AUDIT_SOURCE_API"
  // An automation's run.
  | "FOUNDRY_AUDIT_SOURCE_AUTOMATION"
  // A Foundry worker.
  | "FOUNDRY_AUDIT_SOURCE_WORKER";

/** v1FoundryAuditArea: the part of Foundry an action belongs to; each action has one. */
export type FoundryAuditArea =
  | "FOUNDRY_AUDIT_AREA_UNSPECIFIED"
  | "FOUNDRY_AUDIT_AREA_WORKSPACE"
  | "FOUNDRY_AUDIT_AREA_BILLING"
  | "FOUNDRY_AUDIT_AREA_CONNECTORS"
  | "FOUNDRY_AUDIT_AREA_DOCUMENTS"
  | "FOUNDRY_AUDIT_AREA_ONTOLOGY"
  | "FOUNDRY_AUDIT_AREA_REVIEWS"
  | "FOUNDRY_AUDIT_AREA_ANALYST"
  | "FOUNDRY_AUDIT_AREA_FOUNDER"
  | "FOUNDRY_AUDIT_AREA_DASHBOARDS"
  | "FOUNDRY_AUDIT_AREA_AUTOMATIONS"
  | "FOUNDRY_AUDIT_AREA_WORKFLOWS"
  | "FOUNDRY_AUDIT_AREA_ACCESS"
  | "FOUNDRY_AUDIT_AREA_SLACK"
  | "FOUNDRY_AUDIT_AREA_SETTINGS"
  | "FOUNDRY_AUDIT_AREA_AUDIT"
  | "FOUNDRY_AUDIT_AREA_GMAIL";

/**
 * v1FoundryAuditResourceType: the kind of thing an event changed. A
 * workspace-wide setting's resource is the workspace.
 */
export type FoundryAuditResourceType =
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_UNSPECIFIED"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKSPACE"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_PROJECT"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_DATABASE"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR_SIGN_IN"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_EVENT_SOURCE_TOKEN"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_DOCUMENT"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_DOCUMENT_SET"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_DATA_LAYOUT"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_VERSION"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_GENERATION"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_REVIEW"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_REVIEW_DECISION"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_REVIEW_LABEL"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_HEAL_FINDING"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW_RUN"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_QUESTION"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_THREAD"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_TURN"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_ACTION"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_HOST"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_DASHBOARD"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_AUTOMATION"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_PRINCIPAL"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_MEMBER"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_TEAM"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_INVITATION"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_AGENT_KEY"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_SLACK_INSTALL"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_SLACK_LINK"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_RELAY"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_RELAY_LINK"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_PLAN"
  | "FOUNDRY_AUDIT_RESOURCE_TYPE_GMAIL_ACCOUNT";

/**
 * v1FoundryAuditAction: what a change did, one value per action in
 * contract/audit-actions.json, in its order; never renumbered or renamed.
 * UNSPECIFIED is an action this release doesn't know (a newer backend's):
 * its event is still listed. The ten before ROLE_PERMISSIONS_SET are system
 * actions, a worker's (actor kind SYSTEM); the rest are made through the API.
 */
export type FoundryAuditAction =
  | "FOUNDRY_AUDIT_ACTION_UNSPECIFIED"
  | "FOUNDRY_AUDIT_ACTION_PLAN_CHECKOUT_STARTED"
  | "FOUNDRY_AUDIT_ACTION_PLAN_CANCELLED"
  | "FOUNDRY_AUDIT_ACTION_PLAN_RESUMED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_DELETED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNC_STARTED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_SIGN_IN_STARTED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_SIGN_IN_AUTHORIZED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_SIGN_IN_FINISHED"
  | "FOUNDRY_AUDIT_ACTION_EVENT_SOURCE_TOKEN_CREATED"
  | "FOUNDRY_AUDIT_ACTION_EVENT_SOURCE_TOKEN_REVOKED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_UPLOAD_STARTED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_RENAMED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_DELETED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_UPLOADED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_MOVED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_SET_CREATED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_SET_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_SET_DELETED"
  | "FOUNDRY_AUDIT_ACTION_DATA_LAYOUT_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_CREATED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_DELETED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_VERSION_CREATED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_VERSION_MADE_CURRENT"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_REVISION_STARTED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_GENERATION_STARTED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_GENERATION_ANSWERED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_GENERATION_CANCELLED"
  | "FOUNDRY_AUDIT_ACTION_REVIEW_SETTLED"
  | "FOUNDRY_AUDIT_ACTION_REVIEWS_SETTLED"
  | "FOUNDRY_AUDIT_ACTION_REVIEW_DECISION_DELETED"
  | "FOUNDRY_AUDIT_ACTION_REVIEW_LABEL_SAVED"
  | "FOUNDRY_AUDIT_ACTION_REVIEW_SPOT_CHECKS_DRAWN"
  | "FOUNDRY_AUDIT_ACTION_HEAL_FINDING_DISMISSED"
  | "FOUNDRY_AUDIT_ACTION_WORKFLOW_CREATED"
  | "FOUNDRY_AUDIT_ACTION_WORKFLOW_DELETED"
  | "FOUNDRY_AUDIT_ACTION_WORKFLOW_RUN_STARTED"
  | "FOUNDRY_AUDIT_ACTION_WORKFLOW_RUN_FINISHED"
  | "FOUNDRY_AUDIT_ACTION_WORKFLOW_RUN_ASSESSED"
  | "FOUNDRY_AUDIT_ACTION_LOAD_STARTED"
  | "FOUNDRY_AUDIT_ACTION_LOAD_MADE_CURRENT"
  | "FOUNDRY_AUDIT_ACTION_LOAD_DELETED"
  | "FOUNDRY_AUDIT_ACTION_LOAD_CANCELLED"
  | "FOUNDRY_AUDIT_ACTION_LOAD_ENRICHMENT_STOPPED"
  | "FOUNDRY_AUDIT_ACTION_QUESTION_ASKED"
  | "FOUNDRY_AUDIT_ACTION_QUESTION_CANCELLED"
  | "FOUNDRY_AUDIT_ACTION_QUESTION_RATED"
  | "FOUNDRY_AUDIT_ACTION_FOUNDER_MESSAGE_SENT"
  | "FOUNDRY_AUDIT_ACTION_FOUNDER_THREAD_DELETED"
  | "FOUNDRY_AUDIT_ACTION_FOUNDER_TURN_CANCELLED"
  | "FOUNDRY_AUDIT_ACTION_FOUNDER_TURN_EDITED"
  | "FOUNDRY_AUDIT_ACTION_FOUNDER_ACTION_EXECUTED"
  | "FOUNDRY_AUDIT_ACTION_FOUNDER_ACTION_REFRESHED"
  | "FOUNDRY_AUDIT_ACTION_FOUNDER_ACTION_DISMISSED"
  | "FOUNDRY_AUDIT_ACTION_FOUNDER_RUNTIME_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_AGENT_HOST_PAIRING_CREATED"
  | "FOUNDRY_AUDIT_ACTION_AGENT_HOST_REVOKED"
  | "FOUNDRY_AUDIT_ACTION_DASHBOARD_CREATED"
  | "FOUNDRY_AUDIT_ACTION_DASHBOARD_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_DASHBOARD_DELETED"
  | "FOUNDRY_AUDIT_ACTION_DASHBOARD_PINNED"
  | "FOUNDRY_AUDIT_ACTION_DASHBOARD_VISUAL_ADDED"
  | "FOUNDRY_AUDIT_ACTION_DASHBOARD_PUBLISHED"
  | "FOUNDRY_AUDIT_ACTION_DASHBOARD_UNPUBLISHED"
  | "FOUNDRY_AUDIT_ACTION_PUBLIC_LINKS_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_CREATED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_DELETED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_APPROVED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_PAUSED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_RESUMED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_RUN_STARTED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_RUN_CANCELLED"
  | "FOUNDRY_AUDIT_ACTION_ENRICHMENT_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_AI_SETTINGS_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_ANSWER_SETTINGS_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_ACCESS_GRANTS_SET"
  | "FOUNDRY_AUDIT_ACTION_MEMBER_RESTRICTION_SET"
  | "FOUNDRY_AUDIT_ACTION_TEAM_CREATED"
  | "FOUNDRY_AUDIT_ACTION_TEAM_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_TEAM_DELETED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_INSTALL_STARTED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_INSTALLED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_DISCONNECTED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_SETTINGS_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_LINK_CREATED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_LINK_DELETED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_ACCESS_SET"
  | "FOUNDRY_AUDIT_ACTION_SLACK_USER_SEARCH_STARTED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_USER_SEARCH_CONNECTED"
  | "FOUNDRY_AUDIT_ACTION_SLACK_USER_SEARCH_DISCONNECTED"
  | "FOUNDRY_AUDIT_ACTION_RELAY_LINK_STARTED"
  | "FOUNDRY_AUDIT_ACTION_RELAY_LINKED"
  | "FOUNDRY_AUDIT_ACTION_RELAY_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_RELAY_UNLINKED"
  | "FOUNDRY_AUDIT_ACTION_RELAY_LINK_AUTHORIZED"
  | "FOUNDRY_AUDIT_ACTION_RELAY_LINK_REVOKED"
  | "FOUNDRY_AUDIT_ACTION_AUDIT_LOG_EXPORTED"
  | "FOUNDRY_AUDIT_ACTION_WORKSPACE_CREATED"
  | "FOUNDRY_AUDIT_ACTION_PROJECT_CREATED"
  | "FOUNDRY_AUDIT_ACTION_DATABASE_CREATED"
  | "FOUNDRY_AUDIT_ACTION_AGENT_KEY_CREATED"
  | "FOUNDRY_AUDIT_ACTION_AGENT_KEY_REVOKED"
  | "FOUNDRY_AUDIT_ACTION_MEMBER_INVITED"
  | "FOUNDRY_AUDIT_ACTION_INVITATION_REVOKED"
  | "FOUNDRY_AUDIT_ACTION_MEMBER_REMOVED"
  | "FOUNDRY_AUDIT_ACTION_MEMBER_ROLE_CHANGED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNCS_SCHEDULED"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_ACCOUNT_BROKEN"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_REFRESH_QUEUED"
  | "FOUNDRY_AUDIT_ACTION_LOAD_ENDED"
  | "FOUNDRY_AUDIT_ACTION_GENERATION_ENDED"
  | "FOUNDRY_AUDIT_ACTION_LOAD_RETENTION_DELETED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATION_RUN_TRIGGERED"
  | "FOUNDRY_AUDIT_ACTION_AUTOMATIONS_PAUSED_OWNER_LEFT"
  | "FOUNDRY_AUDIT_ACTION_SLACK_UNINSTALLED"
  | "FOUNDRY_AUDIT_ACTION_AGENT_HOST_PAIRED"
  | "FOUNDRY_AUDIT_ACTION_AGENT_KEY_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_ROLE_PERMISSIONS_SET"
  | "FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNC_CANCELLED"
  | "FOUNDRY_AUDIT_ACTION_DOCUMENT_DEEP_READ_STARTED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_CREATED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_UPDATED"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_RUN"
  | "FOUNDRY_AUDIT_ACTION_ONTOLOGY_SUBGRAPH_VERIFIED"
  | "FOUNDRY_AUDIT_ACTION_LOAD_RELOADED"
  | "FOUNDRY_AUDIT_ACTION_LOAD_RETRIED"
  | "FOUNDRY_AUDIT_ACTION_GMAIL_CONNECT_STARTED"
  | "FOUNDRY_AUDIT_ACTION_GMAIL_CONNECTED"
  | "FOUNDRY_AUDIT_ACTION_GMAIL_DISCONNECTED"
  | "FOUNDRY_AUDIT_ACTION_GMAIL_SEND_PRESSED";

/**
 * A system actor's id: its worker's key (foundry.proto's FoundryAuditWorker,
 * which no message names, so it isn't in the swagger: the value's name after
 * FOUNDRY_AUDIT_WORKER_, in lower case). Another key is a newer backend's
 * worker.
 */
export type FoundryAuditWorker =
  | "scheduler"
  | "accounts"
  | "graph"
  | "ontology"
  | "automations"
  | "slack"
  | "agent_hosts";

/**
 * v1FoundryAuditActor: who made a change and how it reached Foundry. `id` is
 * the user's, agent key's or automation's id, or the system worker's key
 * (FoundryAuditWorker). `onBehalfOfUserId` is an automation's owner, or the
 * person who asked for a system job; `automationRunId` the automation run
 * the change was a step of.
 */
export type FoundryAuditActor = {
  kind?: FoundryAuditActorKind;
  id?: string;
  source?: FoundryAuditSource;
  onBehalfOfUserId?: string;
  automationRunId?: string;
};

/**
 * v1FoundryAuditResource: what a change was made to. `name` is its name when
 * the change was made, empty where it has none; `ontologyId` the ontology it
 * belongs to, for links to its pages.
 */
export type FoundryAuditResource = {
  type?: FoundryAuditResourceType;
  id?: string;
  name?: string;
  ontologyId?: string;
};

/**
 * v1FoundryAuditEvent: one change. It keeps ids, names, a few allowlisted
 * values and the names of the fields a change set: never a request's body,
 * content or secret. People are kept by id; the site names them.
 */
export type FoundryAuditEvent = {
  id: string;
  // When it happened: its id's time.
  time?: string;
  // UNSPECIFIED for an action this release doesn't know.
  action?: FoundryAuditAction;
  area?: FoundryAuditArea;
  actor?: FoundryAuditActor;
  resource?: FoundryAuditResource;
  // Allowlisted values of the change, by field path.
  fields?: Record<string, string>;
  // The fields the change set, by name; their values aren't kept.
  changed?: string[];
  // How many things a change covered (a batch's items, a grant's targets).
  count?: number;
  // Up to 50 of the ids it covered, where a change covered several.
  ids?: string[];
};

/**
 * ListFoundryAuditEvents' and ExportFoundryAuditEvents' query parameters,
 * each filter a single value. `actorId` needs `actorKind`, and `resourceId`
 * `resourceType` (INVALID_ARGUMENT otherwise). `startTime` (inclusive) and
 * `endTime` (exclusive) are RFC 3339, start before end. `query` is free
 * text, 2 to 100 characters: an event matches when its resource's name
 * contains it, its resource id is it, its action's name contains it, or its
 * actor is one of `queryActorIds`, at most 50: the members, keys and
 * automations whose names match it, as the site resolved them (Foundry
 * stores people by id only), repeated (`queryActorIds=a&queryActorIds=b`).
 * `pageSize`: List 50 when unset, at most 100; Export at most 1,000.
 */
export type ListFoundryAuditEventsQuery = {
  pageToken?: string;
  pageSize?: number;
  actorKind?: FoundryAuditActorKind;
  actorId?: string;
  source?: FoundryAuditSource;
  area?: FoundryAuditArea;
  action?: FoundryAuditAction;
  resourceType?: FoundryAuditResourceType;
  resourceId?: string;
  startTime?: string;
  endTime?: string;
  query?: string;
  queryActorIds?: readonly string[];
};

/**
 * v1ListFoundryAuditEventsResponse: newest first. `scannedTo` is set when a
 * filtered page stopped at its scan window (the log was searched back to
 * there, and `nextPageToken` searches on); `historyStartsAt` when the plan
 * limits history (Free: 30 days).
 */
export type ListFoundryAuditEventsResponse = {
  events?: FoundryAuditEvent[];
  nextPageToken?: string;
  scannedTo?: string;
  historyStartsAt?: string;
};

// ---------------------------------------------------------------- Workspace: roles

// What a workspace's admins and members may do in each area (Settings ›
// Roles; GET and PUT /v1/workspaces/{workspaceId}/foundry/roles). Owners
// may do everything, and are no row. A level is never above its role's
// default, which is what the role could do before Roles.
export type FoundryRole =
  | "FOUNDRY_ROLE_UNSPECIFIED"
  | "FOUNDRY_ROLE_ADMIN"
  | "FOUNDRY_ROLE_MEMBER";
export type FoundryArea =
  | "FOUNDRY_AREA_UNSPECIFIED"
  | "FOUNDRY_AREA_ANALYST"
  | "FOUNDRY_AREA_FOUNDER"
  | "FOUNDRY_AREA_DASHBOARDS"
  | "FOUNDRY_AREA_AGENTS"
  | "FOUNDRY_AREA_ONTOLOGIES"
  | "FOUNDRY_AREA_CONNECTORS"
  | "FOUNDRY_AREA_USAGE"
  | "FOUNDRY_AREA_SETTINGS";
export type FoundryAreaLevel =
  | "FOUNDRY_AREA_LEVEL_UNSPECIFIED"
  | "FOUNDRY_AREA_LEVEL_HIDDEN"
  | "FOUNDRY_AREA_LEVEL_VIEW"
  | "FOUNDRY_AREA_LEVEL_EDIT";
/** One cell: a role's level in an area, and its default (its ceiling). */
export type FoundryRolePermission = {
  role?: FoundryRole;
  area?: FoundryArea;
  level?: FoundryAreaLevel;
  defaultLevel?: FoundryAreaLevel;
};
/** Every cell (admins' first), and whether the caller (an owner) may change them. */
export type FoundryRolePermissions = {
  permissions?: FoundryRolePermission[];
  canChange?: boolean;
  updatedByUserId?: string;
  updatedAt?: string | null;
};
export type FoundryRolePermissionsResponse = {
  permissions?: FoundryRolePermissions;
};
/** PUT's body: the cells to set; any left out are their defaults. */
export type SetFoundryRolePermissionsRequest = {
  permissions: {
    role: FoundryRole;
    area: FoundryArea;
    level: FoundryAreaLevel;
  }[];
};

// ---------------------------------------------------------------- Feedback

/**
 * v1FeedbackCategory: what feedback is about. The site sends bug, missing
 * capability (an idea), confusing result and other from its Feedback
 * button, and connector request from Request a connector.
 */
export type FeedbackCategory =
  | "FEEDBACK_CATEGORY_BUG"
  | "FEEDBACK_CATEGORY_MISSING_CAPABILITY"
  | "FEEDBACK_CATEGORY_CONFUSING_RESULT"
  | "FEEDBACK_CATEGORY_OTHER"
  | "FEEDBACK_CATEGORY_CONNECTOR_REQUEST";

/**
 * v1SendFeedbackRequest (POST /v1/feedback): a person's feedback, which the
 * WFE stores and tells Helix's team of. `message` is 1 to 4096 bytes of
 * UTF-8; `workspaceId`, when set, is one the caller belongs to; `page` is
 * the path they were on (at most 255 bytes, starting "/").
 */
export type SendFeedbackRequest = {
  category: FeedbackCategory;
  message: string;
  workspaceId?: string;
  page?: string;
};

/** v1SendFeedbackResponse */
export type SendFeedbackResponse = { id?: string };

// ---------------------------------------------------------------- Data: connectors and syncs
// Routes under /v1/workspaces/{workspaceId}/foundry/connectors....
// Credentials are
// write-only: requests carry them, responses never do. The WFE's gateway
// emits unpopulated fields, so an unset message or timestamp arrives as null
// and a write-only string as "".

/** The connector kinds the WFE's catalog holds (`v1Connector.kind`). */
export type ConnectorKindName =
  | "stripe"
  | "workos"
  | "posthog"
  | "github"
  | "linear"
  | "calcom"
  | "granola"
  | "slack"
  | "notion"
  | "google"
  | "databuddy"
  | "attio"
  | "postgres"
  | "mysql"
  | "s3"
  | "sqlserver"
  | "snowflake"
  | "bigquery"
  | "clickhouse"
  | "mongodb"
  | "events"
  | "salesforce"
  | "atlassian"
  | "microsoft365"
  | "powerbi"
  | "hubspot"
  | "sharepoint_server"
  | "oracle"
  | "redshift"
  | "databricks"
  | "sap_hana"
  | "convex"
  | "shopify"
  | "klaviyo"
  | "triple_whale"
  | "meta_ads"
  | "google_ads"
  | "microsoft_ads"
  | "amazon_seller"
  | "paypal"
  | "mollie"
  | "sevdesk"
  | "dealhub"
  | "apollo"
  | "rest"
  | "ebay"
  | "clay";

/** v1S3ConnectorSetup: what a customer's IAM role must trust. */
export type S3ConnectorSetup = {
  // Helix's foundry-connector role.
  principalArn?: string;
  // This workspace's; required by the trust policy.
  externalId?: string;
};
/**
 * v1GitHubConnectorSetup: Helix Foundry's GitHub App, which a signed-in
 * GitHub connector reads private repositories through, where it is
 * installed.
 */
export type GitHubConnectorSetup = { installUrl?: string };
/**
 * v1SlackConnectorSetup: what a Slack connection through Helix's Slack app
 * needs, where the stamp offers it (foundry.slack.feed): the workspace's
 * install, made by a Slack admin or owner with the permissions channel
 * history needs, and the storage notice the owner or admin binding it
 * accepts.
 */
export type SlackConnectorSetup = {
  // The workspace's install; unset while it has none.
  install?: FoundrySlackInstall | null;
  // The caller may add the app, or add it again for new permissions.
  canInstall?: boolean;
  // The connection that reads the install already; a Slack workspace is
  // read by one connection.
  inUseByConnectorId?: string;
  // False: a Slack workspace admin or owner must add the app again first.
  installerAdmin?: boolean;
  // The storage notice to show, and send back (SlackAppCredential).
  noticeVersion?: number;
};
/** v1ConnectorKind: GET .../foundry/connector-kinds, in display order. */
export type ConnectorKind = {
  kind: string;
  displayName?: string;
  // s3 only, and only where role access is configured (proto oneof setup).
  s3?: S3ConnectorSetup | null;
  // github only, where it connects by signing in (the same oneof).
  github?: GitHubConnectorSetup | null;
  // slack only, where a connection may read through Helix's Slack app (the
  // same oneof).
  slack?: SlackConnectorSetup | null;
  // True when the caller can connect the kind by signing in at its
  // provider (StartConnectorSignIn) instead of entering a key: hosted, the
  // kinds Pipes signs in to that the stamp lists (GitHub, Linear, Slack,
  // Notion, PostHog, Cal.com, Stripe, Google Workspace, Attio, HubSpot), for a member
  // of the workspace's WorkOS organization.
  signIn?: boolean;
};
/** helixwfev1ListConnectorKindsResponse */
export type ListConnectorKindsResponse = { kinds?: ConnectorKind[] };

/** v1StripeConnectorConfig: a secret (sk_) or restricted (rk_) key. */
export type StripeConnectorConfig = { apiKey?: string };
/** v1WorkOSConnectorConfig */
export type WorkOSConnectorConfig = { apiKey?: string };
/** v1PostHogConnectorConfig. `region` is us (default), eu or custom. */
export type PostHogConnectorConfig = {
  apiKey?: string;
  region?: string;
  // HTTPS origin of a self-hosted PostHog; custom region only.
  host?: string;
  // Filled in by a test when the key sees exactly one project.
  projectId?: string;
  // 1 to 365; 0 means 30.
  eventDays?: number;
};
/** v1GitHubConnectorConfig: a fine-grained (github_pat_) or classic (ghp_) token. */
export type GitHubConnectorConfig = {
  token?: string;
  // owner/name, at most 100; empty syncs every repository the token reads,
  // of more than 100 the ones pushed to last.
  repos?: string[];
  // Reviews of pull requests updated in this many days; 1 to 365, 0 means 90.
  reviewDays?: number;
};
/** v1LinearConnectorConfig: a personal API key (lin_api_). */
export type LinearConnectorConfig = { apiKey?: string };
/** v1CalcomConnectorConfig: a Cal.com API key (cal_live_… or cal_…), cloud only. */
export type CalcomConnectorConfig = { apiKey?: string };
/** v1GranolaConnectorConfig: a Granola personal or workspace API key (grn_…). */
export type GranolaConnectorConfig = {
  apiKey?: string;
  // Also keep each note's transcript as a document, in the connection's
  // Transcripts set beside its Notes. Off by default.
  transcripts?: boolean;
};
/**
 * v1SlackAppCredential: read through the workspace's install of Helix's
 * Slack app (Connectors › Slack). noticeVersion is the storage notice the
 * owner or admin binding it accepted (SlackConnectorSetup.noticeVersion),
 * required to bind; a response carries the one accepted. now, on an update
 * of a connection switching from its token (slackStatus.switching): read
 * through the app at once, before it has read the history. Creating, or
 * switching to, one is FAILED_PRECONDITION by reason:
 * FOUNDRY_SLACK_FEED_DISABLED, FOUNDRY_SLACK_APP_NOT_INSTALLED,
 * FOUNDRY_SLACK_APP_SCOPES, FOUNDRY_SLACK_APP_ADMIN,
 * FOUNDRY_SLACK_APP_BOT_UNKNOWN, FOUNDRY_SLACK_APP_IN_USE and
 * FOUNDRY_SLACK_APP_ENTERPRISE (metadata connector_id: the connection in
 * the way, when it is this workspace's), FOUNDRY_SLACK_APP_NOTICE.
 */
export type SlackAppCredential = { noticeVersion?: number; now?: boolean };
/**
 * v1SlackConnectorConfig: the channels a Slack app was added to, read with
 * the bot token (xoxb-…) of the customer's own app, or through Helix's
 * Slack app (helixApp; proto oneof credential). Neither on an update, or an
 * empty botToken, keeps the current credential; a response sets helixApp
 * for a connection through the app and an empty botToken for one with a
 * token.
 */
export type SlackConnectorConfig = {
  // Days of channel history to keep: 1 to 365 with a token, 1 to 90
  // through the app; 0 means 90.
  historyDays?: number;
} & (
  | {
      // Write-only.
      botToken?: string;
      helixApp?: never;
    }
  | { helixApp: SlackAppCredential; botToken?: never }
);
/**
 * v1NotionConnectorConfig: an internal integration's secret (ntn_… or
 * secret_…), the tables it syncs and which pages it reads.
 */
export type NotionConnectorConfig = {
  // Write-only.
  token?: string;
  // As a test names them (users, pages and a table per shared data
  // source); empty means every table.
  tables?: string[];
  // Which pages the pages table and its documents hold. An update that
  // leaves it out keeps the stored choice; a response always sets it.
  pages?: NotionPages;
};
/**
 * v1NotionPages: every page shared with the integration, or the chosen
 * databases' rows alone (every database's when no table is chosen), with
 * pages and a database's table among the chosen tables.
 */
export type NotionPages =
  | "NOTION_PAGES_UNSPECIFIED"
  | "NOTION_PAGES_DATABASE_ROWS";
/**
 * v1GoogleWorkspaceConnectorConfig: Drive, Calendar and the Directory, read
 * as one Workspace user through a service account with domain-wide
 * delegation.
 */
export type GoogleWorkspaceConnectorConfig = {
  // The service account's JSON key; write-only.
  serviceAccountKey?: string;
  // The Workspace user it acts as; an admin, to read the Directory's users.
  subject?: string;
  // Days of past calendar events to keep, 1 to 365; 0 means 90.
  eventDays?: number;
  // The Drive folders whose files (and the documents made of them) are read, with every folder under them; unset reads every file
  // the user can open. Set, it names 1 to 50: empty is refused.
  driveFolders?: GoogleDriveFolders;
};
/** v1GoogleDriveFolders: Drive folder ids, a shared drive's id being its top folder's. */
export type GoogleDriveFolders = {
  folderIds?: string[];
  // Each folder's PDFs are a document set of their own, each with its own
  // limit, instead of one set for them all: at most 16 folders. Unset, an
  // update keeps the stored choice.
  pdfSetPerFolder?: boolean;
};
/** v1DatabuddyConnectorConfig: a Databuddy API key (dbdy_…) with the read:data scope. */
export type DatabuddyConnectorConfig = {
  // Write-only.
  apiKey?: string;
  // Website ids; empty reads every website the key reads.
  websiteIds?: string[];
  // Days of history to keep, 1 to 365; 0 means 90.
  historyDays?: number;
};
/**
 * v1AttioConnectorConfig: an Attio access token (64 characters); the
 * connector reads everything its scopes allow.
 */
export type AttioConnectorConfig = {
  // Write-only.
  apiKey?: string;
};
/**
 * v1HubSpotConnectorConfig: a HubSpot service key or private app access
 * token (pat-<region>-…); the connector reads everything its scopes allow.
 */
export type HubSpotConnectorConfig = {
  // Write-only.
  apiKey?: string;
};
/**
 * v1TripleWhaleConnectorConfig: one Triple Whale shop's daily ad spend and
 * order attribution, read with an API key through its SQL API up to
 * yesterday, by the shop's own days.
 */
export type TripleWhaleConnectorConfig = {
  // Write-only: any active API key made under Data › APIs.
  apiKey?: string;
  // The shop-id in Triple Whale's address, such as example.myshopify.com.
  shopId?: string;
  // ISO 4217 currency amounts are reported in, such as USD.
  currency?: string;
  // The shop's IANA time zone.
  timezone?: string;
  // First day kept, YYYY-MM-DD, from 2000-01-01; empty is a year before the
  // connector was made.
  historyStart?: string;
  // Also read spend, impressions and clicks by campaign and day.
  campaigns?: boolean;
  orderCosts?: boolean;
  adBids?: boolean;
  reports?: boolean;
};
/**
 * v1SevdeskConnectorConfig: a sevdesk account's bookkeeping, read with an
 * API token (32 hexadecimal characters, from Erweiterungen › API); the
 * connector reads the chosen tables (empty is every table) the token's
 * user may read, and asks sevdesk for no other list.
 */
export type SevdeskConnectorConfig = {
  // Write-only.
  apiKey?: string;
  tables?: string[];
  // Also read the PDF of each voucher and each sent invoice as a document.
  files?: boolean;
};
/**
 * v1DealhubConnectorConfig: a DealHub CPQ instance: quotes with their line
 * items, playbook answers and approvals, users, versions, the active
 * version's products, and submitted quotes' PDFs.
 */
export type DealhubConnectorConfig = {
  // The host its API answers on: service-us2.dealhub.io (US),
  // service-eu2.dealhub.io (EU), api.dealhub.io, or another
  // <name>.dealhub.io host, such as a sandbox's.
  host?: string;
  // The API token's client ID; empty for a token that is one secret.
  clientId?: string;
  // The token's client secret (or the whole token, without a client ID).
  // Write-only.
  clientSecret?: string;
};
/**
 * v1ApolloConnectorConfig: an Apollo.io team's CRM and engagement data:
 * contacts, accounts and deals with their stages, lists and who is on
 * each, users, sequences and who is in each, outreach emails (no bodies),
 * tasks and custom field definitions. It calls only endpoints that spend
 * no credits, never enrichment or Apollo's people database.
 */
export type ApolloConnectorConfig = {
  // Write-only: a scoped (non-master) key from Settings › Integrations › API Keys.
  apiKey?: string;
};
/**
 * v1SalesforceConnectorConfig: a Salesforce org, signed in with the client
 * credentials flow of an External Client App; the app's Run As user decides
 * what it reads.
 */
export type SalesforceConnectorConfig = {
  // The org's My Domain URL, https://<name>.my.salesforce.com.
  myDomain?: string;
  // The External Client App's consumer key.
  consumerKey?: string;
  // Write-only.
  consumerSecret?: string;
};
/**
 * v1AtlassianConnectorConfig: an Atlassian Cloud site read as one account,
 * its email and API token: Jira, Confluence or both (at least one on).
 */
export type AtlassianConnectorConfig = {
  // https://<site>.atlassian.net
  siteUrl?: string;
  email?: string;
  // Write-only.
  apiToken?: string;
  jira?: boolean;
  confluence?: boolean;
  // With Jira on; empty reads every project the account can browse.
  projectKeys?: string[];
  // With Confluence on; empty reads every space the account can view.
  spaceKeys?: string[];
};
/**
 * v1Microsoft365ConnectorConfig: the customer's own Entra app registration,
 * which reads the tenant through Microsoft Graph under its application
 * permissions, and, with Teams on, the teams its Teams package was added to
 * under that package's resource-specific consent.
 */
export type Microsoft365ConnectorConfig = {
  // The directory (tenant) ID, or one of the tenant's domains.
  tenantId?: string;
  // The application (client) ID.
  clientId?: string;
  // A client secret's value. Write-only.
  clientSecret?: string;
  // Site addresses or Graph site ids; empty reads every site the app may.
  sites?: string[];
  // Read every user's OneDrive too.
  oneDrive?: boolean;
  // Read Microsoft Teams too: each channel's messages and replies, a
  // Markdown document per channel and UTC day ("Teams conversations").
  // Changing it syncs in full; off empties that set but keeps it.
  teams?: boolean;
};
/** v1DatabaseConnectorConfig: PostgreSQL, MySQL and SQL Server. */
export type DatabaseConnectorConfig = {
  host?: string;
  // 0 means the database's default port.
  port?: number;
  database?: string;
  user?: string;
  password?: string;
  // PostgreSQL and SQL Server only; empty means public (PostgreSQL) or dbo
  // (SQL Server).
  schema?: string;
  // Tables to sync; empty means every table.
  tables?: string[];
  disableTls?: boolean;
  // PEM bundle trusted besides the system roots.
  ca?: string;
  // Table to the column its application updates on every write; a change
  // sync reads only rows past the column's last value.
  cursorColumns?: Record<string, string>;
  // Change data capture (PostgreSQL and MySQL): syncs read the database's
  // log, or a PlanetScale database's VStream, on plans with log capture (Max).
  cdc?: DatabaseCDCConfig | null;
};
/** v1DatabaseCDCConfig: change data capture from a database's log. */
export type DatabaseCDCConfig = {
  enabled?: boolean;
  // PostgreSQL: the publication the customer created; empty means helix_foundry.
  publication?: string;
  // MySQL: the replica server id; 0 derives one from the connector.
  serverId?: number;
};
/**
 * v1SnowflakeConnectorConfig: one database's tables through the SQL API, as
 * a user signing in with an RSA key pair, on the warehouse named.
 */
export type SnowflakeConnectorConfig = {
  // orgname-accountname, or a locator with its region (xy12345.us-east-2.aws).
  account?: string;
  user?: string;
  // Write-only: unencrypted PKCS#8 PEM.
  privateKey?: string;
  // Empty uses the user's default role.
  role?: string;
  warehouse?: string;
  database?: string;
  // Empty reads every schema the role can see.
  schemas?: string[];
  // SCHEMA.TABLE; empty means every table.
  tables?: string[];
  // SCHEMA.TABLE to the column its application updates on every write.
  cursorColumns?: Record<string, string>;
};
/**
 * v1OracleConnectorConfig: an Oracle Database's tables over Oracle Net, as a
 * user signing in with a password, TCPS unless disableTls.
 */
export type OracleConnectorConfig = {
  host?: string;
  // 0 means 1521.
  port?: number;
  // FREEPDB1, ORCLPDB1, or an Autonomous Database's <name>_low.adb.oraclecloud.com.
  serviceName?: string;
  user?: string;
  // Write-only.
  password?: string;
  // Empty reads every schema the user can read tables of, but Oracle's own.
  schemas?: string[];
  // SCHEMA.TABLE; empty means every table.
  tables?: string[];
  disableTls?: boolean;
  // PEM bundle trusted besides the system roots.
  ca?: string;
  // The certificate's subject, checked in place of the host name.
  serverCertDn?: string;
  // SCHEMA.TABLE to the column its application updates on every write.
  cursorColumns?: Record<string, string>;
};
/** v1DatabricksOAuth: a service principal, OAuth machine-to-machine. */
export type DatabricksOAuth = {
  // The service principal's client ID (its application ID), a UUID.
  clientId?: string;
  // Write-only: an OAuth secret with the sql scope.
  clientSecret?: string;
};
/** v1DatabricksTokenAuth: a personal access token. */
export type DatabricksTokenAuth = {
  // Write-only.
  token?: string;
};
/**
 * v1DatabricksConnectorConfig: Unity Catalog tables through a SQL
 * warehouse's Statement Execution API, on the warehouse named. Names are
 * folded to lower case. `oauth` and `token` are a proto oneof (auth), so
 * exactly one is set.
 */
export type DatabricksConnectorConfig = {
  // https://<workspace>.cloud.databricks.com, adb-….azuredatabricks.net or
  // ….gcp.databricks.com; comes back as https:// and its host.
  workspaceUrl?: string;
  // The warehouse's ID; its HTTP path is taken too.
  warehouseId?: string;
  // At least one, at most 10.
  catalogs?: string[];
  // CATALOG.SCHEMA (SCHEMA alone with one catalog); a catalog none is named
  // in is read whole.
  schemas?: string[];
  // CATALOG.SCHEMA.TABLE; empty means every table.
  tables?: string[];
  // CATALOG.SCHEMA.TABLE to the column its application updates on every write.
  cursorColumns?: Record<string, string>;
} & ({ oauth: DatabricksOAuth } | { token: DatabricksTokenAuth });
/**
 * v1SapHanaConnectorConfig: SAP HANA or SAP HANA Cloud tables over SQL, as a
 * database user with a password.
 */
export type SapHanaConnectorConfig = {
  // The SQL endpoint's host; SAP HANA Cloud Central's host:443 is taken too.
  host?: string;
  // 0 or unset means 443, SAP HANA Cloud's.
  port?: number;
  user?: string;
  // Write-only.
  password?: string;
  // Empty reads every schema with a table the user can read, but SAP's own.
  schemas?: string[];
  // SCHEMA.TABLE; empty means every table.
  tables?: string[];
  // Refused for SAP HANA Cloud, which requires TLS.
  disableTls?: boolean;
  // PEM bundle trusted besides the system roots.
  ca?: string;
  // SCHEMA.TABLE to the column its application updates on every write.
  cursorColumns?: Record<string, string>;
};
/**
 * v1BigQueryConnectorConfig: tables of one Google Cloud project's BigQuery
 * datasets, read as a service account with query jobs billed to the project.
 */
export type BigQueryConnectorConfig = {
  // Write-only: the service account's JSON key.
  serviceAccountKey?: string;
  // Empty takes the key's project_id.
  project?: string;
  // Dataset IDs; empty reads every dataset the account can see.
  datasets?: string[];
  // DATASET.TABLE; empty means every table.
  tables?: string[];
  // DATASET.TABLE to the column its application sets on every write.
  cursorColumns?: Record<string, string>;
};
/**
 * v1ClickHouseConnectorConfig: tables of a ClickHouse server (self-hosted or
 * ClickHouse Cloud) over its HTTP interface. A table whose engine merges
 * rows by key (ReplacingMergeTree, …) is read with FINAL and keyed by its
 * sorting and partition key columns; any other has a key only when
 * `keyColumns` names one.
 */
export type ClickHouseConnectorConfig = {
  // Host name, or its URL (https://<service>.clickhouse.cloud:8443).
  host?: string;
  // 0: 8443 with TLS, 8123 without.
  port?: number;
  user?: string;
  // Write-only.
  password?: string;
  // Empty reads every database the user can see but ClickHouse's own.
  databases?: string[];
  // DATABASE.TABLE; empty means every table.
  tables?: string[];
  disableTls?: boolean;
  // PEM bundle trusted besides the system roots.
  ca?: string;
  // DATABASE.TABLE to the column its application sets on every write.
  cursorColumns?: Record<string, string>;
  // DATABASE.TABLE to the columns that tell its rows apart.
  keyColumns?: Record<string, { columns?: string[] }>;
};
/**
 * v1MongoDBConnectorConfig: a MongoDB deployment's collections (self-hosted
 * or Atlas), each DATABASE.COLLECTION a table keyed by _id whose columns
 * are the top-level fields of a sample of its documents.
 */
export type MongoDBConnectorConfig = {
  // mongodb:// or mongodb+srv://. A password in it is taken out and kept as
  // the password: it comes back without one.
  connectionString?: string;
  // Write-only. Empty takes the connection string's, or keeps the stored one.
  password?: string;
  // Empty reads the string's database when it names one, else every
  // database the user may read.
  databases?: string[];
  // DATABASE.COLLECTION; empty means every collection.
  tables?: string[];
  // DATABASE.COLLECTION to a top-level field its application sets on every
  // write (dates, timestamps or integers).
  cursorFields?: Record<string, string>;
  // Documents a collection's columns are inferred from; 0 means 1,000.
  sampleSize?: number;
  // PEM bundle trusted besides the system roots; needs TLS.
  ca?: string;
  // Output only: change streams follow the collections on plans with log
  // capture.
  changeStreams?: boolean;
};
/**
 * v1ConvexConnectorConfig: the tables of a Convex deployment's app, on
 * Convex Cloud or self-hosted, read through Convex's Data Sync API
 * (streaming export, which Convex Cloud offers on its Pro plan), each table
 * keyed by _id.
 */
export type ConvexConnectorConfig = {
  // https://<name>.convex.cloud, or a self-hosted deployment's HTTPS origin;
  // comes back as https:// and its host.
  deploymentUrl?: string;
  // Write-only: a deploy key with the deployment:data:view permission.
  apiKey?: string;
  // Empty means every table.
  tables?: string[];
};
/**
 * v1ShopifyConnectorConfig: one Shopify store, read through the GraphQL
 * Admin API with an app the merchant made: a Dev Dashboard app's Client ID
 * and secret, or a custom app's Admin API access token.
 */
export type ShopifyConnectorConfig = {
  // The store's permanent domain, <name>.myshopify.com (its bare name or an
  // admin URL is taken too); comes back as the domain, in lower case.
  shop?: string;
  // A Dev Dashboard app's Client ID; empty for a custom app's access token.
  clientId?: string;
  // Write-only: the app's Client secret, or the custom app's Admin API
  // access token.
  apiKey?: string;
  // First day of the ShopifyQL reports in the store's time zone, YYYY-MM-DD. Blank defaults to two years back.
  historyStart?: string;
  // Also sync sales: one row per sale of every order's agreements.
  sales?: boolean;
};
/**
 * v1KlaviyoConnectorConfig: a Klaviyo account read with a private API key
 * (pk_…), best a Read-Only key: profiles, lists, segments' members,
 * campaigns, flows, metrics, the chosen metrics' events, and daily
 * statistics from the Reporting API.
 */
export type KlaviyoConnectorConfig = {
  // Write-only.
  apiKey?: string;
  // YYYY-MM-DD, the first day of events and reports. Empty: two years
  // before the connection is made, stored as that date.
  historyStart?: string;
  // Metrics whose events are read; empty: the account's Placed Order.
  eventMetricIds?: string[];
  // Segments whose members are read, at most 100; empty: none.
  segmentIds?: string[];
  // The reports' conversion metric; empty: Placed Order.
  conversionMetricId?: string;
  // Read profiles with Klaviyo's predictive analytics.
  predictiveAnalytics?: boolean;
};
/**
 * v1MetaAdsConnectorConfig: Meta (Facebook and Instagram) ad accounts read
 * through the Marketing API with a system user's access token: the
 * accounts, campaigns, ad sets, ads and creatives, and daily ad-level
 * insights from historyStart on (archived and deleted ads included), also
 * by age and gender, country and placement, the ads' actions by type, and,
 * when chosen, by catalog product. Values follow each ad set's attribution
 * setting; every sync reads the last 30 days again.
 */
export type MetaAdsConnectorConfig = {
  // Write-only: a system user access token with ads_read.
  apiKey?: string;
  // Ad account ids, act_<digits> or <digits>; come back as digits, sorted.
  // Empty reads every ad account the system user is assigned.
  adAccountIds?: string[];
  // First day of insights to keep, YYYY-MM-DD; empty is two years before
  // the connector was made. Meta serves only the last 37 months: earlier
  // days are never read, and days that age past them are kept as read.
  historyStart?: string;
  // Also read catalog product insights (ad_insights_product_daily): each
  // ad's day by product_id, for this month and the one before.
  productInsights?: boolean;
  monthlyInvoices?: boolean;
  // Months of catalog product insights to read, 2 to 37; 0 or absent is 2.
  // Each day is one report every daily full read builds again.
  productMonths?: number;
  // More breakdowns, each a table of its own: region, device_platform,
  // impression_device and hourly (by the hour of the account's time zone).
  breakdowns?: string[];
  // Product catalog ids (digits), read into product_catalogs and
  // product_items; needs catalog_management.
  catalogIds?: string[];
};
type MicrosoftAdsConnectorConfig = {
  clientId?: string;
  customerId?: string;
  accountId?: string;
  historyStart?: string;
  /** Write only. */
  credentialsJson?: string;
};

/**
 * v1GoogleAdsConnectorConfig: Google Ads accounts read through the Google
 * Ads API with the customer's own Google credential (no developer token):
 * the accounts, campaigns, ad groups, ads, keywords, conversion actions,
 * assets, bidding strategies, audiences, recommendations and a daily
 * snapshot of budgets, and their daily metrics (by campaign, device,
 * region and audience), search terms and conversions from
 * `historyStart`, with each click's GCLID as its SHA-256 and the
 * account's change events. Google serves daily data for 37 months, clicks
 * for 90 days and change events for 30, so older days are kept only from
 * earlier syncs; plans that follow changes read the last 30 days again at
 * every sync.
 */
export type GoogleAdsConnectorConfig = {
  // Write-only: a service account's JSON key, or authorized-user JSON
  // (client_id, client_secret, refresh_token).
  credentialsJson?: string;
  // The manager account the credential reaches the accounts through, 10
  // digits; empty when the credential is a user of each account.
  loginCustomerId?: string;
  // The accounts to read, 10 digits each, at most 50; empty takes every
  // enabled client account the credential reaches when the connection is
  // made, and the WFE stores them.
  customerIds?: string[];
  // YYYY-MM-DD; empty is two years before the connection is made.
  historyStart?: string;
  // The days the detailed reports (ads', keywords', products', regions',
  // audiences' days and clicks) keep, 30 to 1130; unset is 90.
  recentDays?: number;
};
/**
 * v1AmazonSellerConnectorConfig: a seller's Seller Central data in one
 * region, read through the Selling Partner API by a private app the seller
 * self-authorized. Orders carry no buyer's name, address, city or postal
 * code.
 */
export type AmazonSellerConnectorConfig = {
  // "na", "eu" or "fe".
  region?: string;
  // Empty means every marketplace the seller sells in in the region.
  marketplaceIds?: string[];
  // The app's LWA client identifier (amzn1.application-oa2-client.…).
  clientId?: string;
  // Write-only: the app's LWA client secret. Sent with refreshToken, or
  // neither to keep the stored pair.
  clientSecret?: string;
  // Write-only: the refresh token of the app's self-authorization (Atzr|…).
  refreshToken?: string;
  // YYYY-MM-DD, the first day read; comes back filled (two years before
  // the connection was made when left empty).
  historyStart?: string;
  // Optional tables, none by default (transaction_breakdowns and the
  // report streams); each report stream adds reports to every full read.
  extraTables?: string[];
  // Months a dated report stream's full read asks for, 1 to 18 (unset is 3;
  // vat_transactions always reads at least 2).
  reportMonths?: number;
};
// PayPal merchant reporting; clientSecret is write-only.
export type PayPalConnectorConfig = {
  clientId?: string;
  clientSecret?: string;
  startDate?: string;
  endDate?: string;
};
/**
 * v1EbayConnectorConfig: an eBay seller account read through the seller's
 * own production keyset: orders with their line items and shipping
 * fulfillments, payment disputes, Finances transactions with their fees,
 * payouts, the seller's funds, returns, cancellations and item-not-received
 * inquiries with their line items, and the feedback the seller received. No
 * buyer's name, address, email or username is stored.
 */
export type EbayConnectorConfig = {
  // The keyset's App ID (Client ID), a production one (no -SBX-).
  clientId?: string;
  // Write-only: the keyset's Cert ID (Client Secret). Sent with
  // refreshToken, or neither to keep the stored pair.
  clientSecret?: string;
  // Write-only: the user refresh token the seller's consent gave the
  // keyset (v^1.1#…). It lasts 18 months.
  refreshToken?: string;
  // Write-only: a Key Management API signing key's private key, for
  // Finances of sellers in the EU or the UK. Sent with signingJwe, or
  // neither.
  signingPrivateKey?: string;
  // Write-only: the signing key's JWE.
  signingJwe?: string;
  // YYYY-MM-DD, the first day read; comes back filled (two years before
  // the connection was made when left empty).
  historyStart?: string;
};
/** v1S3RoleAuth: an IAM role Helix assumes with the workspace's external ID. */
export type S3RoleAuth = { roleArn?: string };
/** v1S3KeyAuth: an access key; the only way to reach S3-compatible stores. */
export type S3KeyAuth = {
  accessKeyId?: string;
  // Write-only.
  secretAccessKey?: string;
  // HTTPS origin of an S3-compatible store; empty means AWS.
  endpoint?: string;
};
/**
 * v1S3ConnectorConfig: Parquet, JSON, JSON Lines and CSV files in a bucket.
 * `role` and `keys` are a proto oneof (auth), so exactly one is set.
 */
export type S3ConnectorConfig = {
  bucket?: string;
  // Folder; empty reads the whole bucket; ends with "/" once prepared.
  prefix?: string;
  // A test fills it in when empty; optional with an endpoint.
  region?: string;
  // Tables to sync; empty means every table.
  tables?: string[];
  // Whether a JSON file that is one object is one record (unless it is an
  // API's answer), or the list in it alone, as connections from before the
  // choice read it. Unset is true in a new connection, and keeps an update's.
  wholeRecords?: boolean;
} & ({ role: S3RoleAuth } | { keys: S3KeyAuth });
/** v1RedshiftPasswordAuth: a database user; the password is write-only. */
export type RedshiftPasswordAuth = { user?: string; password?: string };
/**
 * v1RedshiftRoleAuth: an IAM role Helix assumes with the workspace's
 * external ID (the kind's `s3` setup), signing in as IAMR:<role name>.
 */
export type RedshiftRoleAuth = { roleArn?: string };
/**
 * v1RedshiftConnectorConfig: one schema of an Amazon Redshift database, a
 * cluster's or a Serverless workgroup's, over TLS verified against Amazon's
 * CAs. `password` and `role` are a proto oneof (auth), so exactly one is set.
 */
export type RedshiftConnectorConfig = {
  // The endpoint, without its port or database; a role needs Amazon's own
  // (….redshift.amazonaws.com or ….redshift-serverless.amazonaws.com).
  host?: string;
  // 0 means 5439.
  port?: number;
  database?: string;
  // Empty means public.
  schema?: string;
  // Tables to sync; empty means every table.
  tables?: string[];
  // Table to the column its application updates on every write.
  cursorColumns?: Record<string, string>;
} & ({ password: RedshiftPasswordAuth } | { role: RedshiftRoleAuth });
/** v1EventSourceField: one top-level field of an API source's pieces. */
export type EventSourceField = {
  name: string;
  // string, number, boolean, object or array; null while it has only been
  // null. A field keeps the type it first had.
  type?: string;
};
/**
 * v1EventsConnectorConfig: an API source (kind events), which people and
 * their agents send pieces of data to: JSON objects with an id. It has no
 * credential.
 */
export type EventsConnectorConfig = {
  // What each piece is; at most 1000 characters. Left out of an update, it
  // stays as it is.
  description?: string;
  // Its fields, by byte order of name: those declared here and those its
  // pieces have carried. A create may declare them, so a piece that holds one
  // as another type is refused from the first; an update replaces the
  // declared ones until something is sent, then is FAILED_PRECONDITION.
  fields?: EventSourceField[];
  // The top-level field holding each piece's text: the body of the piece's
  // document in the source's own set ("Pieces"), which entity extraction
  // reads. It names a field the pieces have carried as a string (or only as
  // null), or one they haven't carried yet, and locks it as a string, so
  // later pieces must send it as one. Left out of an update, it stays; ""
  // clears it, and the source then has no documents and no extraction.
  // Changing it queues one full sync, which re-renders the newest pieces,
  // and is FAILED_PRECONDITION while a sync of the source is live.
  textField?: string;
  // The field of its maker's records whose value is each piece's id, for the
  // code its page writes; "id" for one beside the data. Left out of an
  // update, it stays; "" clears it. No Clay source has one.
  idField?: string;
};
/**
 * v1ClayConnectorConfig: a Clay source (kind clay), an event source a Clay
 * table's HTTP API column sends each row to as a piece, keyed by one of its
 * columns. It shares an API source's machinery: send tokens, the
 * foundry-events door, its one table `events` and, with a text field, its
 * Pieces set. It has no credential.
 */
export type ClayConnectorConfig = Omit<EventsConnectorConfig, "idField"> & {
  // The Clay column whose value is each row's piece id, as the source's send
  // steps write it into the body Clay sends; at most 100 characters. Foundry
  // reads a piece's id from the piece, never by this name. Left out of an
  // update, it stays; "" clears it.
  keyColumn?: string;
};
/**
 * v1PowerBIConnectorConfig: Power BI semantic models, read as the customer's
 * own Entra app registration (a service principal) from the workspaces it
 * was added to.
 */
export type PowerBIConnectorConfig = {
  // The directory (tenant) ID, or one of the tenant's domains.
  tenantId?: string;
  // The application (client) ID.
  clientId?: string;
  // A client secret's value. Write-only.
  clientSecret?: string;
  // Workspace IDs (or addresses); empty reads every workspace the app is in.
  workspaces?: string[];
  // Tables to sync (<model>__<id>.<table>, semantic_models, measures); empty
  // means every table.
  tables?: string[];
};
/**
 * v1SharePointServerConnectorConfig: on-premises SharePoint (2016, 2019,
 * Subscription Edition) that the customer's Helix Gateway pushes to Foundry
 * through the foundry-events door with the connection's send tokens
 * (plans/SHAREPOINT_SERVER_PUSH.md). It has no credential.
 */
export type SharePointServerConnectorConfig = {
  // What its documents are: its set's description; at most 1000 characters.
  description?: string;
};
/**
 * v1EventSourceCapacity: how full an API source's table is, against the caps
 * every table has. int64 counts; rows and bytes include the pieces no sync
 * has read yet (a resent id counts again).
 */
export type EventSourceCapacity = {
  rows?: string;
  maxRows?: string;
  bytes?: string;
  maxBytes?: string;
};
/**
 * v1ConnectorExcludedTables: the tables a connector leaves out, never read
 * nor stored, for a kind whose settings don't choose tables (not an API
 * source, a SharePoint Server connection or Slack through Helix's app). On
 * an update, left out keeps what is stored; set, even empty, replaces it.
 */
export type ConnectorExcludedTables = { tables?: string[] };
/**
 * v1ConnectorConfig: a proto oneof, so exactly one kind is set, beside the
 * tables it leaves out. Responses rebuild it from stored settings, so
 * write-only fields come back empty.
 */
export type ConnectorConfig = (
  | { stripe: StripeConnectorConfig }
  | { workos: WorkOSConnectorConfig }
  | { posthog: PostHogConnectorConfig }
  | { github: GitHubConnectorConfig }
  | { linear: LinearConnectorConfig }
  | { calcom: CalcomConnectorConfig }
  | { granola: GranolaConnectorConfig }
  | { slack: SlackConnectorConfig }
  | { notion: NotionConnectorConfig }
  | { google: GoogleWorkspaceConnectorConfig }
  | { databuddy: DatabuddyConnectorConfig }
  | { attio: AttioConnectorConfig }
  | { postgres: DatabaseConnectorConfig }
  | { mysql: DatabaseConnectorConfig }
  | { s3: S3ConnectorConfig }
  | { sqlserver: DatabaseConnectorConfig }
  | { snowflake: SnowflakeConnectorConfig }
  | { bigquery: BigQueryConnectorConfig }
  | { clickhouse: ClickHouseConnectorConfig }
  | { mongodb: MongoDBConnectorConfig }
  | { events: EventsConnectorConfig }
  | { salesforce: SalesforceConnectorConfig }
  | { atlassian: AtlassianConnectorConfig }
  | { microsoft365: Microsoft365ConnectorConfig }
  | { powerbi: PowerBIConnectorConfig }
  | { hubspot: HubSpotConnectorConfig }
  | { sharepointServer: SharePointServerConnectorConfig }
  | { oracle: OracleConnectorConfig }
  | { redshift: RedshiftConnectorConfig }
  | { databricks: DatabricksConnectorConfig }
  | { sapHana: SapHanaConnectorConfig }
  | { rest: { definitionJson?: string; credential?: string } }
  | { convex: ConvexConnectorConfig }
  | { shopify: ShopifyConnectorConfig }
  | { klaviyo: KlaviyoConnectorConfig }
  | { tripleWhale: TripleWhaleConnectorConfig }
  | { metaAds: MetaAdsConnectorConfig }
  | { googleAds: GoogleAdsConnectorConfig }
  | { microsoftAds: MicrosoftAdsConnectorConfig }
  | { amazonSeller: AmazonSellerConnectorConfig }
  | { paypal: PayPalConnectorConfig }
  | { mollie: { apiKey?: string } }
  | { sevdesk: SevdeskConnectorConfig }
  | { dealhub: DealhubConnectorConfig }
  | { apollo: ApolloConnectorConfig }
  | { clay: ClayConnectorConfig }
  | { ebay: EbayConnectorConfig }
) & { excludedTables?: ConnectorExcludedTables };

/** v1ConnectorColumn. App connectors (Stripe, PostHog…) have names only. */
export type ConnectorColumn = {
  name: string;
  type?: string;
  nullable?: boolean;
};
/** v1ConnectorForeignKey */
export type ConnectorForeignKey = {
  column: string;
  referencedTable: string;
  referencedColumn: string;
};
/** v1ConnectorTable: a table a test discovered. */
export type ConnectorTable = {
  name: string;
  // Empty for app connectors until their first sync.
  columns?: ConnectorColumn[];
  primaryKey?: string[];
  foreignKeys?: ConnectorForeignKey[];
  // File sources only, from here down. parquet, json or csv.
  format?: string;
  fileCount?: number;
  // int64: the stored bytes of the table's files.
  bytes?: string;
  // At most 5 rows, each one JSON object (none for Parquet).
  preview?: string[];
  // Why a sample could not be read; the sync fails until it is fixed.
  problem?: string;
  // int64, database tests only: the database's own estimate of the table's
  // rows, a hint that may be well off; missing when it keeps none.
  estimatedRows?: string;
  // The connector leaves it out (ConnectorConfig.excludedTables).
  excluded?: boolean;
};
/** v1ConnectorDiscovery: what a source exposes to the credential. */
export type ConnectorDiscovery = {
  tables?: ConnectorTable[];
  // Objects the source has but the credential cannot read: "name" or
  // "name: reason".
  unavailable?: string[];
  // int64, file sources: the stored-byte limit across the tables synced.
  maxBytes?: string;
  // Settings that work but cost the customer, each worded with its fix.
  warnings?: string[];
  // int64: the most rows one table may hold; a sync fails at a table past
  // it (compare estimatedRows).
  maxRows?: string;
};

/** v1SyncedTable: one table's newest snapshot. */
export type SyncedTable = {
  name: string;
  rowCount?: string;
  syncedAt?: string | null;
  syncId?: string;
  columns?: ConnectorColumn[];
  primaryKey?: string[];
  foreignKeys?: ConnectorForeignKey[];
};

/** v1ConnectorSyncStatus */
export type ConnectorSyncStatus =
  | "CONNECTOR_SYNC_STATUS_UNSPECIFIED"
  | "CONNECTOR_SYNC_STATUS_QUEUED"
  | "CONNECTOR_SYNC_STATUS_RUNNING"
  | "CONNECTOR_SYNC_STATUS_SUCCEEDED"
  | "CONNECTOR_SYNC_STATUS_FAILED"
  // Stopped by CancelConnectorSync before it ended. Nothing is rolled back,
  // as after a failed sync: the tables it finished keep what it wrote, and
  // a change cursor it stored stays.
  | "CONNECTOR_SYNC_STATUS_CANCELLED";

/** v1ConnectorSync: one run copying a connector's tables into snapshots. */
export type ConnectorSync = {
  id: string;
  connectorId?: string;
  status?: ConnectorSyncStatus;
  attempts?: number;
  // Why the last attempt failed, written for the customer: on a queued sync,
  // why it waits to be tried again. Unset while an attempt claimed from the
  // queue runs. On a succeeded sync, the periods its source gave nothing
  // about, a line for each table.
  error?: string;
  // The rows the connector's tables held once the sync ended (the sum of
  // their snapshots), not the rows it changed.
  rowsSynced?: string;
  createdAt?: string | null;
  startedAt?: string | null;
  finishedAt?: string | null;
  // When a queued sync runs next; later than now while a retry waits.
  // Unset while it runs.
  nextAttemptAt?: string | null;
  // When its latest attempt last read rows from the source, written at
  // most every 30 seconds while it reads: unset until the attempt reads a
  // row, and while it is queued.
  lastProgressAt?: string | null;
  tablesTotal?: number;
  tablesDone?: number;
  currentTable?: string;
  rowsRead?: string;
  waitingOnReport?: boolean;
};

/** v1ConnectorAccountState */
export type ConnectorAccountState =
  | "CONNECTOR_ACCOUNT_STATE_UNSPECIFIED"
  | "CONNECTOR_ACCOUNT_STATE_CONNECTED"
  // It doesn't sync until an owner or admin signs it in again; its tables
  // keep what the last sync read.
  | "CONNECTOR_ACCOUNT_STATE_NEEDS_SIGN_IN";
/** v1ConnectorAccountBroken: why an account needs signing in again. */
export type ConnectorAccountBroken =
  | "CONNECTOR_ACCOUNT_BROKEN_UNSPECIFIED"
  // The member it reads as left the workspace.
  | "CONNECTOR_ACCOUNT_BROKEN_MEMBER_LEFT"
  // The provider rejected its access, or it was revoked there.
  | "CONNECTOR_ACCOUNT_BROKEN_ACCESS_REVOKED"
  // Its access lapsed and couldn't be renewed.
  | "CONNECTOR_ACCOUNT_BROKEN_EXPIRED"
  // The broker (hosted: WorkOS Pipes) no longer has the account.
  | "CONNECTOR_ACCOUNT_BROKEN_ACCOUNT_MISSING";
/**
 * v1ConnectorAccount: the provider account a connector connected by
 * signing in reads with, in place of a stored key. The credential stays
 * with the broker; the connector asks it for a token each time it reads.
 */
export type ConnectorAccount = {
  // Who the provider says signed in: a GitHub login; a Linear user and
  // workspace.
  label?: string;
  state?: ConnectorAccountState;
  // Unspecified while connected.
  broken?: ConnectorAccountBroken;
  brokenAt?: string | null;
  // The member whose access it reads with, and their name: "a former
  // member" once they have left the workspace.
  userId?: string;
  connectedBy?: string;
  connectedAt?: string | null;
};

/** v1Connector */
export type Connector = {
  id: string;
  workspaceId?: string;
  kind: string;
  name?: string;
  config?: ConnectorConfig | null;
  // Identifies the stored credential without revealing it: "sk_live…4f2a".
  secretHint?: string;
  createdAt?: string | null;
  updatedAt?: string | null;
  // Tables the last syncs copied, by name, each at its newest snapshot.
  tables?: SyncedTable[];
  // The newest sync, if any.
  lastSync?: ConnectorSync | null;
  // When it syncs by itself; unset for an API source, which syncs as its
  // pieces arrive.
  schedule?: ConnectorSchedule | null;
  // Set when it was connected by signing in at its provider; its
  // `secretHint` is then empty.
  account?: ConnectorAccount | null;
  // Set for a Slack connection through Helix's Slack app, or switching to it.
  slackStatus?: ConnectorSlackStatus | null;
  // Where change data capture reads from; set once a CDC sync has run.
  cdcStatus?: ConnectorCDCStatus | null;
  // Documents its last syncs could not read, until one does.
  missedDocuments?: ConnectorMissedDocuments[];
};

/**
 * v1ConnectorMissedDocuments: how many of one stream's documents a
 * connector's syncs could not read, for one reason.
 */
export type ConnectorMissedDocuments = {
  // As in FoundryDocumentSetConnector.stream.
  stream?: string;
  count?: number;
  // In words that follow "couldn't be read: ".
  reason?: string;
};

/** v1ConnectorCDCStatus: a CDC connector's place in its database's log. */
export type ConnectorCDCStatus = {
  // The PostgreSQL slot, the MySQL binlog position, or a PlanetScale
  // VStream's position per shard.
  position?: string;
  // Bytes of WAL the slot holds on the customer's database; PostgreSQL only. int64.
  retainedBytes?: string;
  lastResetAt?: string | null;
  // Why the last sync read a table, or every table, in full.
  lastReset?: string;
};

/** v1SlackFeedState: whether a Slack connection through Helix's Slack app can read. */
export type SlackFeedState =
  | "SLACK_FEED_STATE_UNSPECIFIED"
  // It reads.
  | "SLACK_FEED_STATE_LIVE"
  // The install lacks permissions (missingScopes): an owner or admin adds
  // the app again.
  | "SLACK_FEED_STATE_NEEDS_REINSTALL"
  // The app was removed from the Slack workspace: its data is frozen, and
  // deleted at deletedAt unless the app is added again.
  | "SLACK_FEED_STATE_INSTALL_GONE"
  // The workspace's install is of another Slack workspace: edit the
  // connection to read it, or delete it.
  | "SLACK_FEED_STATE_TEAM_CHANGED";

/**
 * v1SlackBackfill: what Helix's Slack app has left to read of a
 * connection's history, which Slack allows it a page a minute.
 */
export type SlackBackfill = {
  channels?: number;
  channelsDone?: number;
  // Reserved; not set yet.
  channelName?: string;
  // int64: about how long it has left; "0" when it can't tell.
  etaSeconds?: string;
  // Slack asked it to wait until then; unset when it doesn't wait.
  waitingUntil?: string | null;
};

/** v1ConnectorSlackStatus: how a Slack connection through Helix's Slack app reads its Slack workspace. */
export type ConnectorSlackStatus = {
  teamId?: string;
  teamName?: string;
  state?: SlackFeedState;
  // The permissions the install lacks (NEEDS_REINSTALL).
  missingScopes?: string[];
  // Unset when nothing is left to read.
  backfill?: SlackBackfill | null;
  // Reserved; not set yet.
  lastEventAt?: string | null;
  // When Slack last dropped the team's events, past its 30,000 an hour;
  // set only within the last 24 hours.
  eventsLimitedAt?: string | null;
  // Days published with messages possibly missing.
  lossyDays?: number;
  // Switching from its token: it syncs by its token until the app has read
  // the history.
  switching?: boolean;
  // INSTALL_GONE: when the connection and its data are deleted.
  deletedAt?: string | null;
};

/**
 * v1ConnectorSchedule: when a connector syncs by itself. A sync's end sets
 * the next one, its finish plus the interval. int64 seconds.
 */
export type ConnectorSchedule = {
  // The owner's choice: "0" the plan's interval, "-1" manual only.
  everySeconds?: string;
  // The interval in force, after the plan's limits; "0" when manual only.
  effectiveEverySeconds?: string;
  nextSyncAt?: string | null;
  // Why automatic syncs stopped, for the customer: a failure that comes
  // back until someone changes the connection (a rejected key, a table over
  // the row limit). Empty while they run; a sync that succeeds, or saved
  // settings or a new key, clears it.
  pausedReason?: string;
};

/**
 * helixwfev1ListConnectorsResponse: GET .../foundry/connectors. With
 * `?needsSignIn=true` (ListConnectorsQuery), only the connectors whose
 * account needs signing in again, without their tables or syncs: the cheap
 * read the shell's notice of them makes.
 */
export type ListConnectorsResponse = { connectors?: Connector[] };
/** ListConnectors' query parameters. */
export type ListConnectorsQuery = { needsSignIn?: boolean };
/**
 * helixwfev1ConnectorResponse: create, get and update. `discovery` is set
 * only when the call tested the credential.
 */
export type ConnectorResponse = {
  connector: Connector;
  discovery?: ConnectorDiscovery | null;
};

/** v1WfeServiceTestConnectorBody: POST .../foundry/connectors:test */
export type TestConnectorRequest = { config: ConnectorConfig };
/** helixwfev1TestConnectorResponse: the settings as they would be stored. */
export type TestConnectorResponse = {
  discovery?: ConnectorDiscovery | null;
  config?: ConnectorConfig | null;
};
/**
 * v1WfeServiceCreateConnectorBody: POST .../foundry/connectors (tests
 * first). `syncEverySeconds` (int64) is set with the connector: "-1"
 * manual only, so nothing syncs until someone asks; unset, "0" (the plan's
 * interval) or a positive interval first syncs at the scheduler's next
 * tick. A connector its source pushes to refuses it.
 */
export type CreateConnectorRequest = {
  name: string;
  config: ConnectorConfig;
  syncEverySeconds?: string;
};
/**
 * v1WfeServiceUpdateConnectorBody: PATCH .../foundry/connectors/{id}. A
 * config replaces settings and credential together, tested first; a blank
 * credential keeps the stored one.
 */
export type UpdateConnectorRequest = {
  name?: string;
  config?: ConnectorConfig;
};

/**
 * v1WfeServiceSyncConnectorBody: POST .../foundry/connectors/{id}:sync.
 * `full` reads every table in full. Without `followUp` a connector with a
 * live sync is ALREADY_EXISTS. With it, never: it answers the one sync that
 * reads the source no earlier than the request (a new sync when none is
 * live, the live sync while it is queued and has never started reading,
 * else the connector's follow-up, shared by every later request and queued
 * once the live sync ends). An API source refuses `followUp`
 * (FAILED_PRECONDITION).
 */
export type SyncConnectorRequest = { full?: boolean; followUp?: boolean };

/** helixwfev1ConnectorSyncResponse: POST ...:sync and GET .../connector-syncs/{id} */
export type ConnectorSyncResponse = { sync: ConnectorSync };
/** helixwfev1ListConnectorSyncsResponse: newest first; `limit` 1 to 100, 0 means 20. */
export type ListConnectorSyncsResponse = { syncs?: ConnectorSync[] };

// API sources (connectors of kind events) are made, changed and deleted
// through the connector routes, with `config.events`. Their send tokens and
// sends have routes of their own; no route sends pieces: agents do, through
// the Helix MCP.

/** v1FoundryEventSourceToken: a send-only credential of one API source. */
export type FoundryEventSourceToken = {
  id: string;
  connectorId?: string;
  // hx_ev_ and the next 6 characters, to tell tokens apart.
  prefix?: string;
  createdByUserId?: string;
  createdAt?: string | null;
  revokedAt?: string | null;
  lastUsedAt?: string | null;
};
/**
 * helixwfev1CreateFoundryEventSourceTokenResponse: POST .../connectors/{connectorId}/tokens
 * (owners and admins; at most 10 live per source).
 */
export type CreateFoundryEventSourceTokenResponse = {
  token: FoundryEventSourceToken;
  // hx_ev_ and 64 hex digits: returned this once and never stored.
  secret: string;
};
/** helixwfev1ListFoundryEventSourceTokensResponse: newest first, revoked included, at most 50. */
export type ListFoundryEventSourceTokensResponse = {
  tokens?: FoundryEventSourceToken[];
};
/** helixwfev1FoundryEventSourceTokenResponse: POST .../tokens/{id}:revoke (twice is no error). */
export type FoundryEventSourceTokenResponse = {
  token?: FoundryEventSourceToken | null;
};

/** v1FoundryEventBatch: one send's pieces. */
export type FoundryEventBatch = {
  id: string;
  // int64: the send's number in its source, from 1.
  seq?: string;
  pieces?: number;
  // int64: its pieces' lines, uncompressed.
  bytes?: string;
  // The earliest and latest piece time: its occurred_at, else when it arrived.
  firstAt?: string | null;
  lastAt?: string | null;
  createdAt?: string | null;
  // A sync has read it: its pieces are in the source's table.
  synced?: boolean;
};
/**
 * helixwfev1ListFoundryEventBatchesResponse: GET .../connectors/{connectorId}/event-batches,
 * newest first; `limit` at most 100, 0 means 20.
 */
export type ListFoundryEventBatchesResponse = {
  batches?: FoundryEventBatch[];
  // int64: pieces in batches no sync has read yet.
  pendingPieces?: string;
  capacity?: EventSourceCapacity | null;
};

// Connecting a source by signing in at its provider (hosted: through
// WorkOS Pipes) instead of entering a key: routes under
// /v1/workspaces/{workspaceId}/foundry/sign-ins. A user, or their agent,
// starts a sign-in with the connector's settings; that user authorizes it in
// their browser, which the provider sends back to the site's
// /connect/callback, which finishes it: the connector is made (or signed in
// again) and its first sync scheduled. Only its starter may authorize or
// finish it. No provider text is returned: failures are codes.

/** v1ConnectorSignInStatus */
export type ConnectorSignInStatus =
  | "CONNECTOR_SIGN_IN_STATUS_UNSPECIFIED"
  // Started; its link not yet followed.
  | "CONNECTOR_SIGN_IN_STATUS_PENDING"
  // Sent to the provider to authorize.
  | "CONNECTOR_SIGN_IN_STATUS_AUTHORIZING"
  // Its callback arrived and is being finished.
  | "CONNECTOR_SIGN_IN_STATUS_FINISHING"
  | "CONNECTOR_SIGN_IN_STATUS_CONNECTED"
  // The user declined at the provider. Authorizing again retries it.
  | "CONNECTOR_SIGN_IN_STATUS_DECLINED"
  // See `failure`. Authorizing again retries it.
  | "CONNECTOR_SIGN_IN_STATUS_FAILED"
  // 15 minutes passed since it started or was last authorized.
  | "CONNECTOR_SIGN_IN_STATUS_EXPIRED";
/** v1ConnectorSignInFailure: why a sign-in failed, for the site to word. */
export type ConnectorSignInFailure =
  | "CONNECTOR_SIGN_IN_FAILURE_UNSPECIFIED"
  // The provider or the broker answered with an error.
  | "CONNECTOR_SIGN_IN_FAILURE_PROVIDER_ERROR"
  // The callback's code had lapsed or was already used.
  | "CONNECTOR_SIGN_IN_FAILURE_CODE_EXPIRED"
  // The account isn't this workspace's, or wasn't made by its starter.
  | "CONNECTOR_SIGN_IN_FAILURE_NOT_THIS_WORKSPACE"
  // The provider refused the token it issued.
  | "CONNECTOR_SIGN_IN_FAILURE_TOKEN_REJECTED"
  // The connector's settings were refused.
  | "CONNECTOR_SIGN_IN_FAILURE_SETTINGS_INVALID"
  // The broker couldn't be reached.
  | "CONNECTOR_SIGN_IN_FAILURE_UNAVAILABLE";
/** v1ConnectorSignIn */
export type ConnectorSignIn = {
  id: string;
  kind?: string;
  name?: string;
  status?: ConnectorSignInStatus;
  // Set with CONNECTOR_SIGN_IN_STATUS_FAILED.
  failure?: ConnectorSignInFailure;
  // The connector it made, or signs in again.
  connectorId?: string;
  // Set when the connector was made but can't read all it names, in
  // Foundry's words: a repository the GitHub App can't see, say.
  discoveryProblem?: string;
  // Signing in again changed the provider account the connector reads with.
  identityChanged?: boolean;
  // The caller started it: only they can authorize and finish it.
  mine?: boolean;
  createdAt?: string | null;
  expiresAt?: string | null;
  // The connector's settings, chosen before signing in; never a credential.
  config?: ConnectorConfig | null;
};
/**
 * FoundryServiceStartConnectorSignInBody: POST .../foundry/sign-ins (owners
 * and admins, for a kind with `signIn`). `config` holds the settings with
 * every credential field empty; `connectorId` signs that connector in
 * again instead of making one. The same `clientToken` returns the sign-in
 * the first call started.
 */
export type StartConnectorSignInRequest = {
  kind: string;
  name?: string;
  config?: ConnectorConfig;
  connectorId?: string;
  clientToken?: string;
};
/** v1ConnectorSignInResponse: start, get and finish. */
export type ConnectorSignInResponse = { signIn: ConnectorSignIn };
/**
 * FoundryServiceAuthorizeConnectorSignInBody: POST .../sign-ins/{id}:authorize,
 * by its starter, until it connects: again after a decline or a failure.
 * `returnTo` is the site's callback, which the WFE must list.
 */
export type AuthorizeConnectorSignInRequest = { returnTo: string };
/** v1AuthorizeConnectorSignInResponse: the provider's page to send the browser to. */
export type AuthorizeConnectorSignInResponse = { url: string };
/**
 * FoundryServiceFinishConnectorSignInBody: POST .../sign-ins/{id}:finish,
 * from the callback: its `connectCode`, or its `error` when it came back
 * without one (access_denied: declined). A repeat returns the sign-in as it
 * stands. `syncEverySeconds` (int64) is the new connector's schedule, as
 * CreateConnectorRequest's ("-1" manual only, so nothing syncs until
 * someone asks), checked before the code is spent; a sign-in that signs a
 * connector in again refuses it.
 */
export type FinishConnectorSignInRequest = (
  | { connectCode: string }
  | { error: string }
) & { syncEverySeconds?: string };

// ---------------------------------------------------------------- Ontology: versions and generations

/** v1OntologySource */
export type OntologySource =
  | "ONTOLOGY_SOURCE_UNSPECIFIED"
  | "ONTOLOGY_SOURCE_MANUAL"
  | "ONTOLOGY_SOURCE_GENERATED";

/**
 * v1OntologyFormat: what a version's definition holds. A version without it
 * (a WFE from before the field) is FOUNDRY_V1.
 */
export type OntologyFormat =
  | "ONTOLOGY_FORMAT_UNSPECIFIED"
  | "ONTOLOGY_FORMAT_FOUNDRY_V1"
  | "ONTOLOGY_FORMAT_AGENT_BUNDLE";

/**
 * v1OntologyVersion: one immutable version of an ontology. `definition` is
 * left out of lists; its shape is FoundryDefinition or AgentBundleDefinition,
 * as `format` says.
 */
export type OntologyVersion = {
  id: string;
  workspaceId?: string;
  ontologyId?: string;
  version?: number;
  definition?: Record<string, unknown> | null;
  source?: OntologySource;
  generationId?: string;
  createdByUserId?: string;
  createdAt?: string | null;
  isCurrent?: boolean;
  format?: OntologyFormat;
  // Its scope: the document sets its loads read (a generated version's are
  // its generation's picks, a revised one's its parent's plus the sets its
  // revised routes name); empty reads none.
  documentSetIds?: string[];
  // A revised version's draft items came without their evidence cards: they
  // measure the ontology's load, and the caller can't query its database
  // (database.query.read on its project). Get, current and set-current only.
  evidenceWithheld?: boolean;
  // The subgraphs it declares, in name order; empty, null or missing for a
  // version without any. Lists have it too. A caller who holds only part of
  // its load gets those of the projected file.
  subgraphs?: OntologyVersionSubgraph[] | null;
  // Whether it can be split into subgraphs now: the deployment's flag is on,
  // the caller is no grantee, and it is an agent version with a generation
  // and a finished draft. Unset in lists.
  splitAvailable?: boolean;
};

/**
 * v1OntologyVersionSubgraph: a subgraph a version declares, how many types
 * it holds and, beside the deployment's flag (subgraph plans), whether a
 * person verified what it holds. None of `digest`, `sources` and `review` is
 * set for a grantee.
 */
export type OntologyVersionSubgraph = {
  name: string;
  description?: string;
  types?: number;
  // "sha256:<hex>" of what it holds and the exports it uses, its name left
  // out: the same digest in two versions is the same subgraph. Empty for a
  // version whose engine reported none, which can't be verified.
  digest?: string;
  // The sources its mappings and routes read, as a plan names them; only a
  // version read alone (GET .../versions/{id}) has them. A source its
  // generation no longer resolves is left out.
  sources?: PlanSourceRef[];
  // Its verification, by digest; null or missing when none applies.
  review?: OntologySubgraphReview | null;
};

/** v1OntologySubgraphReviewState */
export type OntologySubgraphReviewState =
  | "ONTOLOGY_SUBGRAPH_REVIEW_STATE_UNSPECIFIED"
  // A person verified its digest, in this version or another of the
  // ontology.
  | "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED"
  // The newest verification of its name was of another digest.
  | "ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED";

/**
 * v1OntologySubgraphReview: whether a subgraph is verified. `byName` and
 * `at` are the verification of its digest, or with CHANGED its name's
 * newest.
 */
export type OntologySubgraphReview = {
  state?: OntologySubgraphReviewState;
  byName?: string;
  at?: string | null;
};

/**
 * v1FoundryLoadMove: what a set-current did with the current load. `moved`:
 * the load is now read at the version, with nothing written to the graph
 * (the version and `fromVersionId` differ in their subgraphs only). `kept`:
 * the load stays at `fromVersionId`, and `message` says why and what to do
 * (load the version, or make it current again shortly).
 */
export type FoundryLoadMove = { loadId: string; fromVersionId?: string } & (
  | { moved: Record<string, never>; kept?: never }
  | {
      kept: {
        reason?:
          | "FOUNDRY_LOAD_KEPT_REASON_NEEDS_LOAD"
          | "FOUNDRY_LOAD_KEPT_REASON_BUSY";
        message?: string;
      };
      moved?: never;
    }
);

/**
 * helixwfev1OntologyVersionResponse: GET .../ontologies/{ontologyId}/versions/{id}
 * and POST .../ontologies/{ontologyId}:set-current. The current version's id
 * is the ontology's `currentVersionId`. Only set-current answers `loadMove`,
 * and none (null or missing) when there is no current load, it is already
 * read at the version, or neither version declares subgraphs.
 */
export type OntologyVersionResponse = {
  version?: OntologyVersion | null;
  loadMove?: FoundryLoadMove | null;
};

/** helixwfev1ListOntologyVersionsResponse: newest first; `limit` at most 100. */
export type ListOntologyVersionsResponse = { versions?: OntologyVersion[] };

/** v1WfeServiceSetCurrentOntologyVersionBody: a stale expectation is FAILED_PRECONDITION. */
export type SetCurrentOntologyVersionRequest = {
  versionId: string;
  // The version the caller saw as current; empty for none.
  expectedCurrentVersionId?: string;
  // A self-healing finding's fingerprint, from its card's Add this link:
  // the current load then moves in place to the version, when the version
  // only adds what none of its documents was asked (contract 4.33.0).
  fillFinding?: string;
};

/** v1OntologyGenerationStatus */
export type OntologyGenerationStatus =
  | "ONTOLOGY_GENERATION_STATUS_UNSPECIFIED"
  | "ONTOLOGY_GENERATION_STATUS_QUEUED"
  | "ONTOLOGY_GENERATION_STATUS_RUNNING"
  | "ONTOLOGY_GENERATION_STATUS_SUCCEEDED"
  | "ONTOLOGY_GENERATION_STATUS_FAILED"
  // The agent asked questions only a person can answer: the generation
  // waits, still the ontology's one live generation, until they are
  // answered (:answer), it is cancelled (:cancel), or answersDueAt passes
  // and Helix answers each with the agent's default.
  | "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT"
  // Cancelled (:cancel) before it stored a draft.
  | "ONTOLOGY_GENERATION_STATUS_CANCELLED";

/** v1AgentQuestionOption: one answer a question offers. */
export type AgentQuestionOption = {
  label: string;
  // One line on what choosing it means; may be empty.
  description?: string;
};

/**
 * v1AgentQuestion: a question an agent asks the person: the ontology agent
 * of a generation that needs input, or the Assistant (FoundryAgentAsked).
 * With no options it takes an answer in words; with options (2 to 20,
 * labels unique) the person picks one, or one or more when `multiple`, and
 * may always answer in their own words instead (one) or as well (multiple).
 * Its header, text, options and recommended answer are the agent's words
 * and may quote the data: plain text only, never markup.
 */
export type AgentQuestion = {
  id: string;
  // A few words naming it, for a progress strip; may be empty.
  header?: string;
  text?: string;
  // Empty for an answer in words.
  options?: AgentQuestionOption[];
  // The person may pick several options; false without options.
  multiple?: boolean;
  // The answer the agent recommends, which a question left to it takes: an
  // option's label (shown first, marked), or, without options, its words;
  // empty for none.
  recommended?: string;
  // A blocking question needs an answer; another may be left to the agent.
  blocking?: boolean;
};

/**
 * v1AgentQuestionAnswer: the person's answer to an AgentQuestion: the
 * labels of the options chosen and their own words, at least one of the
 * two. To a question without options, text alone; to one of one option,
 * one option or text, not both; to one of several, one or more options
 * with text or without, or text alone. Text is 1 to 2000 characters once
 * trimmed. Anything else is INVALID_ARGUMENT.
 */
export type AgentQuestionAnswer = {
  questionId: string;
  options?: string[];
  text?: string;
};

/**
 * v1OntologyGenerationQuestion: a question the ontology agent asked about
 * its draft, the draft items it is about, and its answer once given, or
 * that it was left to the agent.
 */
export type OntologyGenerationQuestion = AgentQuestion & {
  // The draft items it is about ("type.Customer"); may be empty.
  items?: string[];
  // Unset while it waits, or when it was left to the agent.
  answer?: AgentQuestionAnswer | null;
  // Left to the agent (by the person, or the automatic answers once due),
  // which took its recommended answer, or decided, as its own choice.
  leftToAgent?: boolean;
};

/** v1OntologyGenerationTable: one synced table a generation drafts from. */
export type OntologyGenerationTable = { connectorId?: string; table?: string };

/**
 * v1OntologyGenerationDocument: a table file a generation drafts from, and
 * the set it was in then. Its mappings name it by its document id.
 */
export type OntologyGenerationDocument = { id?: string; setId?: string };

/** v1OntologyGeneration: one request to draft an ontology version. */
export type OntologyGeneration = {
  id: string;
  workspaceId?: string;
  ontologyId?: string;
  status?: OntologyGenerationStatus;
  goal?: string;
  // One line of plain text, at most 60 characters, describing the goal; set
  // when the generation is created. Older generations have none.
  title?: string;
  tables?: OntologyGenerationTable[];
  // The version that was current when it was requested; the draft extends
  // it. Unset for a revision, whose parent is revision.parentVersionId.
  baseVersionId?: string;
  attempts?: number;
  // Why the last attempt failed, written for the customer: on a queued
  // generation, why it waits to be tried again. Unset while an attempt
  // claimed from the queue runs.
  error?: string;
  // The draft it stored, once succeeded; it is not made current.
  resultVersionId?: string;
  model?: string;
  requestedByUserId?: string;
  createdAt?: string | null;
  startedAt?: string | null;
  finishedAt?: string | null;
  // When a queued generation runs next; later than now while a retry waits.
  nextAttemptAt?: string | null;
  // How many of the workspace's other generations and revisions the worker
  // takes before this one: those running and those queued to start earlier.
  // Only the GET of one generation sets it, while it is queued.
  queueAhead?: number;
  // The document sets it drafts from, its version's scope; empty: none.
  documentSetIds?: string[];
  // The table files of those sets it drafts from beside the tables, each a
  // table of its own; a revision's are its parent's.
  documents?: OntologyGenerationDocument[];
  // Set exactly for a revision of a version (ReviseOntologyVersion).
  revision?: OntologyRevision | null;
  // The sample it drafts from in place of the AI ("acme"); "" for an AI
  // draft.
  sample?: string;
  // Asked for with GenerateOntologyRequest's loadWhenReady: its draft is
  // made current and loaded once stored, if no version is current by then.
  loadWhenReady?: boolean;
  // The questions the agent's last turn asked, in its order: those a
  // needs_input generation waits on, then, once answered, with their
  // answers. Empty when it asked nothing. A draft's own non-blocking
  // questions are in its version's definition.
  questions?: OntologyGenerationQuestion[];
  // Which round of questions they are, from 1: an answer names it, since
  // the agent may ask again (reusing ids) once answered.
  questionRound?: number;
  // When they were asked; unset without questions.
  askedAt?: string | null;
  // While needs_input: when Helix answers each with the agent's default
  // and carries on (foundry.ontology.answer_days after askedAt, 7 days by
  // default).
  answersDueAt?: string | null;
  // What an AI draft's agent has done so far, written every few seconds
  // while it runs and kept once it ends; unset for a sample, a revision
  // and a generation from before progress.
  progress?: OntologyGenerationProgress | null;
  // Its draft stopped early (progress.stopped) and the agent's turn is kept:
  // GenerateOntologyRequest.continueGenerationId may name it, once, until
  // the ontology's next generation.
  continuable?: boolean;
  // The stopped-early generation this one goes on from; "" otherwise.
  continuedFromGenerationId?: string;
  // Set exactly for a step of a subgraph plan: its version, once it
  // succeeds, is the plan's next base.
  planStep?: OntologyGenerationPlanStep | null;
  // Set exactly for a planning generation (a plan or split proposal), which
  // drafts no version: it succeeds without a resultVersionId.
  propose?: OntologyGenerationPropose | null;
  // A planning generation's result once it ended: the ontology agent's
  // plan_result JSON (AgentPlanResult), as the engine wrote it. Only the
  // GET of one generation has it.
  proposal?: string;
};

/** v1OntologyGenerationPlanStep: a plan step's place in its plan. */
export type OntologyGenerationPlanStep = {
  planId?: string;
  // The plan entry it drafts, from 0 (missing is 0).
  entry?: number;
  mode?: PlanStepMode;
  // The subgraph it drafts.
  subgraph?: string;
};

/**
 * v1OntologyGenerationPropose: what a planning generation proposes. `draft`:
 * a plan for an ontology with no version, which its success stores
 * (`proposedPlanId`, empty until then). `split`: a split of `versionId`
 * into subgraphs, its result's `partition`, which the split editor starts
 * from.
 */
export type OntologyGenerationPropose = {
  kind?: "draft" | "split";
  proposedPlanId?: string;
  versionId?: string;
};

/** v1OntologyGenerationPhase: what the agent is doing, from its last tool. */
export type OntologyGenerationPhase =
  | "ONTOLOGY_GENERATION_PHASE_UNSPECIFIED"
  | "ONTOLOGY_GENERATION_PHASE_PREPARING"
  | "ONTOLOGY_GENERATION_PHASE_READING"
  | "ONTOLOGY_GENERATION_PHASE_CHECKING_KEYS"
  | "ONTOLOGY_GENERATION_PHASE_WRITING"
  | "ONTOLOGY_GENERATION_PHASE_DRY_RUN"
  | "ONTOLOGY_GENERATION_PHASE_PREVIEWING"
  | "ONTOLOGY_GENERATION_PHASE_EVALUATING"
  | "ONTOLOGY_GENERATION_PHASE_CHECKING"
  | "ONTOLOGY_GENERATION_PHASE_FINISHING"
  // The agent's turn has started and waits for the model's first answer.
  | "ONTOLOGY_GENERATION_PHASE_WAITING";

/** v1OntologyGenerationStop: why a draft stopped early. */
export type OntologyGenerationStop =
  | "ONTOLOGY_GENERATION_STOP_UNSPECIFIED"
  // Its turns ran out of time.
  | "ONTOLOGY_GENERATION_STOP_WALL"
  // It made maxSteps model calls.
  | "ONTOLOGY_GENERATION_STOP_STEPS"
  // It spent maxUsd.
  | "ONTOLOGY_GENERATION_STOP_USD"
  // The conversation grew past the model's context.
  | "ONTOLOGY_GENERATION_STOP_CONTEXT"
  // Evidence for its rules was still being gathered.
  | "ONTOLOGY_GENERATION_STOP_PENDING"
  // The model failed in a way another try may clear.
  | "ONTOLOGY_GENERATION_STOP_MODEL"
  // The model stopped before its draft accounted for every source.
  | "ONTOLOGY_GENERATION_STOP_UNFINISHED";

/**
 * v1OntologyGenerationProgress: what a draft's agent turn has done against
 * its caps, which the generation's turns share. A turn that stops for the
 * model's context, evidence still being gathered, an unfinished draft or a
 * model failure another try may clear goes on by itself, up to
 * maxContinues times, while a tenth of the generation's spend, steps and
 * time is left. A turn stopped by its spend, steps or time has used what
 * the generation had left, so it doesn't.
 */
export type OntologyGenerationProgress = {
  phase?: OntologyGenerationPhase;
  // Model calls made, of at most maxSteps.
  steps?: number;
  maxSteps?: number;
  // What the model calls cost, in US dollars, of at most maxUsd.
  usd?: number;
  maxUsd?: number;
  // Seconds the generation's turns have run, the current one's so far
  // included, of at most maxWallSecs, which its turns share.
  elapsedSecs?: number;
  maxWallSecs?: number;
  // The tables (synced and table files) the agent has looked at.
  tablesRead?: number;
  tables?: number;
  continues?: number;
  maxContinues?: number;
  // Near a cap and finishing what it has.
  wrappingUp?: boolean;
  // Why the draft stopped early; unspecified while it runs or when it
  // finished. A stopped draft lists what it left out in its definition.
  stopped?: OntologyGenerationStop;
  updatedAt?: string | null;
  // The turn's last model call that failed, in Helix's words (the provider,
  // what went wrong and its HTTP status, never what it wrote; whether Helix
  // retries); "" while none has and once the model has answered since. A
  // new attempt keeps the one before's until its model answers.
  failedCall?: string;
};

/**
 * v1OntologyRevision: what a revision generation revises, and what came of
 * it. Once it ended, GET .../generations/{id} has its result, `resultJson`
 * (OntologyReviseResult, without the definition, refusals included), or,
 * for a caller who can't query the ontology's database (database.query.read
 * on its project), `resultWithheld`: the result measures its load. Lists
 * have neither.
 */
export type OntologyRevision = {
  // The version it revises.
  parentVersionId?: string;
  // A preview: it stores no version.
  dryRun?: boolean;
  // It splits the version into subgraphs (a `partition`), and changes
  // nothing else. Lists have it too.
  split?: boolean;
} & (
  | { resultJson?: string; resultWithheld?: never }
  | { resultWithheld: true; resultJson?: never }
);

/** helixwfev1OntologyGenerationResponse */
export type OntologyGenerationResponse = {
  generation?: OntologyGeneration | null;
};

/** helixwfev1ListOntologyGenerationsResponse: newest first; `limit` at most 100. */
export type ListOntologyGenerationsResponse = {
  generations?: OntologyGeneration[];
};

/**
 * v1FoundryEventSourceMode: how a generation reads an API source. The site
 * never sends UNSPECIFIED, which the WFE refuses.
 */
export type FoundryEventSourceMode =
  // Its table, through mappings: pieces reach the graph when the ontology
  // refreshes.
  | "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED"
  // Its pieces as text documents of its own set, extracted as they arrive.
  | "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION";
/** v1FoundryEventSourcePick: an API source a generation drafts from, and how. */
export type FoundryEventSourcePick = {
  connectorId: string;
  mode: FoundryEventSourceMode;
};

/**
 * v1WfeServiceGenerateOntologyBody: POST .../ontologies/{ontologyId}:generate.
 * Drafts from every synced table of the chosen connectors (all when empty,
 * none with `noConnectors`) and the chosen document sets: each set's table
 * files that have been read are tables of their own (files still being read
 * are left out), and its Markdown, MDX, text, WebVTT and PDFs whose text is
 * read may be routed. It needs one source of either kind: a synced table, a
 * table file, or a set holding text (FAILED_PRECONDITION without one); tables and table files together count
 * toward the stamp's cap. A goal is at most 2000 characters; one live
 * generation per ontology (ALREADY_EXISTS).
 */
export type GenerateOntologyRequest = {
  goal?: string;
  connectorIds?: string[];
  // The document sets the draft reads and may route, which become its
  // version's scope: the agent reads the newest few documents of each.
  // Empty means none; hosted, at most 20 (INVALID_ARGUMENT past that).
  documentSetIds?: string[];
  // Draft from the sets alone, even when the workspace has connectors;
  // connectorIds must then be empty (INVALID_ARGUMENT otherwise).
  noConnectors?: boolean;
  // API sources to draft from, each once, with how this ontology reads it.
  // connectorIds names no API source, and its empty default never includes
  // one; noConnectors governs connectorIds only. A structured source counts
  // as one table, once its table has rows (FAILED_PRECONDITION before). An
  // extraction source reads its own document set, one of those sets, and
  // needs a textField and a synced piece (FAILED_PRECONDITION without
  // either); documentSetIds never names that set (INVALID_ARGUMENT).
  eventSources?: FoundryEventSourcePick[];
  // Foundry's sample company ("acme", the only one) to draft from in
  // place of the AI: the generation stores its ready-made draft, mapped to
  // this workspace's connection to the sample's database, with no model
  // call. It needs exactly that connector in connectorIds and the set of
  // the sample's documents in documentSetIds, with no eventSources
  // (INVALID_ARGUMENT otherwise), and each of the sample's tables synced
  // (FAILED_PRECONDITION until then).
  sample?: string;
  // Once the draft is stored, while the ontology still has no current
  // version, make it current and load it, as set-current then create-load
  // would, and email the requester when that load ends. The new-ontology
  // wizard's first ontology sets it. Not with `sample`.
  loadWhenReady?: boolean;
  // A stopped-early generation of this ontology (`continuable`) to go on
  // from, with a fresh budget, reading what it read toward its goal. Every
  // other field but loadWhenReady must be unset (INVALID_ARGUMENT); one
  // that isn't continuable is FAILED_PRECONDITION.
  continueGenerationId?: string;
};

/**
 * FoundryServiceAnswerOntologyGenerationBody: POST
 * .../generations/{id}:answer answers the round of questions a needs_input
 * generation waits on and queues it to carry on. Each answer names a
 * question asked, at most once, as AgentQuestionAnswer says. With
 * useDefaults, every question left out is left to the agent (leftToAgent),
 * which takes its recommended answer, or decides, as its own choice;
 * without, every blocking question must be answered, and one that isn't may
 * be left open (INVALID_ARGUMENT otherwise, and for a round below 1). A
 * generation not waiting, or waiting on another round than `round`, is
 * FAILED_PRECONDITION. It needs what :generate needs (managing
 * the ontology, an AI provider). POST .../generations/{id}:cancel (body
 * `{}`) ends a queued, running or waiting generation as cancelled; one that
 * ended is FAILED_PRECONDITION. Both answer OntologyGenerationResponse.
 */
export type AnswerOntologyGenerationRequest = {
  answers: AgentQuestionAnswer[];
  useDefaults?: boolean;
  round: number;
};

/**
 * v1OntologyEdit: one edit of a version's draft, put an item or remove one.
 * `put` (v1OntologyPut) is the item's whole TOML snippet, replacing the item
 * if the draft has it; an item id is at most 256 bytes, and a revision's
 * snippets add up to at most 1 MiB.
 */
export type OntologyEdit =
  | { put: { itemId: string; toml: string }; remove?: never }
  | { remove: { itemId: string }; put?: never };
/**
 * v1OntologyPartition: a version's subgraphs and the home of every type, as
 * the engine's Revise `partition` (contract 4.47.0, revise_request.json's
 * `Plan`). `homes.types` names every type; a relation, rule or constraint
 * left out keeps its home or is placed with what must share it.
 */
export type OntologyPartition = {
  subgraphs: Record<
    string,
    { description: string; uses?: string[]; exports?: string[] }
  >;
  homes: {
    types: Record<string, string>;
    relations?: Record<string, string>;
    rules?: Record<string, string>;
    constraints?: Record<string, string>;
  };
};
/**
 * WfeServiceReviseOntologyVersionBody; returns OntologyGenerationResponse.
 * One revision carries edits or a partition, never both; a partition while
 * the deployment's flag is off is FAILED_PRECONDITION with reason
 * FOUNDRY_SUBGRAPH_SPLIT_OFF.
 */
export type ReviseOntologyVersionRequest = (
  | { edits: OntologyEdit[]; partition?: never }
  | { partition: OntologyPartition; edits?: never }
) & { dryRun?: boolean };
/**
 * revise_result.json's `Boundary` (contract 4.47.0): which rule of an
 * ontology's subgraphs a finding is about. The site matches on it, never on
 * a finding's words.
 */
export type BoundaryCode =
  | "subgraph_name"
  | "too_many_subgraphs"
  | "subgraph_description_empty"
  | "subgraph_description_too_long"
  | "unknown_use"
  | "uses_itself"
  | "uses_cycle"
  | "export_not_type"
  | "export_elsewhere"
  | "unknown_subgraph"
  | "subgraph_without_subgraphs"
  | "no_subgraph"
  | "link_unbridged"
  | "end_not_exported"
  | "implies_across"
  | "relation_across"
  | "chain_step_hidden"
  | "rule_reads_hidden"
  | "rule_reads_private"
  | "rule_shares_predicate"
  | "rule_foreign_head"
  | "mapping_spans_subgraphs"
  | "mapping_creates_foreign"
  | "mapping_resolves_hidden"
  | "route_spans_subgraphs"
  | "route_resolves_hidden"
  | "enrichment_spans_subgraphs"
  | "plan_unknown_item"
  | "plan_unplaced"
  | "more";
/**
 * The engine's Revise JSON (engine 3.7.0's revise_result.json, as the backend stores it in
 * `revision.resultJson`, with no definition). `budget`: measuring on the load
 * needed more than its budget, a refusal with that one finding and no cards.
 */
export type AgentRuleCounts = { count: number; evaluated: number };
export type OntologyReviseFinding = {
  code:
    | "EditNotAllowed"
    | "InvalidDefinition"
    | "InvalidEdit"
    | "Validation"
    | "Evaluation"
    | "Lint"
    | "no_comparable_load"
    | "budget";
  item_id: string | null;
  message: string;
  // Set on a finding about the ontology's subgraphs; left out otherwise.
  boundary?: BoundaryCode | null;
};
export type OntologyReviseCard = {
  item: string;
  verdict: "rule" | "warn" | "refused";
  card: AgentEvidenceCard;
};
/** Worker reports omit the definition; only revised results have rule counts. */
export type OntologyReviseResult = {
  findings: OntologyReviseFinding[];
  cards: OntologyReviseCard[];
} & (
  | { status: "revised"; rules: AgentRuleCounts }
  | { status: "refused"; rules?: never }
);

// A version's `definition`, in either format. These are stored JSON, not
// swagger messages: the keys are snake_case as written.

/** Definition v1 (the backend's ontology package). */
export type FoundryDefinition = {
  entities?: {
    name: string;
    description?: string;
    source?: { connector_id?: string; table?: string };
    primary_key?: string;
    properties?: { name: string; type?: string; description?: string }[];
  }[];
  relationships?: {
    name: string;
    from: string;
    to: string;
    from_property?: string;
    to_property?: string;
    // one_to_one, one_to_many, many_to_one or many_to_many
    cardinality?: string;
  }[];
  rules?: {
    name: string;
    description?: string;
    entity?: string;
    // A SQL boolean expression.
    expression?: string;
  }[];
  constraints?: {
    name: string;
    entity?: string;
    // unique, not_null, reference or check
    kind?: string;
    properties?: string[];
    expression?: string;
  }[];
};

/** How an agent turn ended (ontology-agent TurnResult status). */
export type AgentTurnStatus = "done" | "needs_input" | "budget_exhausted";

/**
 * A question the agent asked about its draft (turn_result's Question): no
 * options for an answer in words, else 2 or more, one or (`multiple`)
 * several chosen; `default` is the answer it recommends, an option's label
 * or, without options, its words.
 */
export type AgentDraftQuestion = {
  id: string;
  // Draft items it is about: "type.Order", "mapping.orders"...
  items: string[];
  text: string;
  header?: string | null;
  options?: { label: string; description?: string | null }[];
  multiple?: boolean;
  default?: string | null;
  blocking: boolean;
};

/** The engine's EvidenceCard (ontology-agent turn_result schema); source text is untrusted. */
export type AgentEvidenceCard = {
  rev: number;
  sample: string;
  instances: number;
  confirmed: number;
  added: number;
  contradicted: number;
  unmeasurable: boolean;
  precision: number | null;
  failure_rate_bound: number | null;
  violations: {
    constraint: string;
    severity: "block" | "warn" | "info";
    before: number;
    after: number;
  }[];
  subjects: number;
  violation_rate: number | null;
  review_facts: number;
  unrepresentable: number;
  counterexamples: {
    fact: string;
    proof: string[];
    // The source and mapping behind the premises; a card never names rows.
    rows: { source: string; mapping: string }[];
  }[];
  reason: string;
  // What the counts leave out: rows the item needs missing from the dry
  // run's sample (`rows`: a mapping that can fill it or, for a rule, rows
  // stating a head it derived), the document preview (`documents`), both, a
  // comparable load (Revise had none), or entities of the load over the read
  // budget.
  // Counts are never a full-data estimate.
  unmeasured?:
    | "rows"
    | "documents"
    | "rows, documents"
    | "load"
    | "entities"
    | null;
};

/** One item of the agent's draft, its snippet as canonical TOML. */
export type AgentDraftItem = {
  toml: string;
  status?: "proposed" | "user_edited" | "approved";
  rationale?: string;
  serves?: string[];
  evidence_ids?: string[];
  basis?: string | null;
  pending?: string | null;
  verdict?: "rule" | "warn" | "refused" | null;
  card?: AgentEvidenceCard | null;
  // An `enrichment.*` item's measure of its clues, when the agent drafted
  // it; Revise drops it when an edit changes the item or its type.
  clues?: AgentEnrichmentClues | null;
};

/** The agent's DraftView: the draft with its rendered files. */
export type AgentDraftView = {
  ontology_toml?: string;
  mappings_toml?: string;
  draft?: {
    rev?: number;
    base_version?: string | null;
    items?: Record<string, AgentDraftItem>;
    // `because` (contract 4.19.0): "not_assessed", {user_asked: {said}} or
    // {documents_state: {route, item}}; readAgentBundle reads it.
    left_out?: { what: string; reason: string; because?: unknown }[];
    questions?: AgentDraftQuestion[];
  };
};

/**
 * agent_bundle (the backend's engine Definition):
 * the ontology agent's draft as its start turn rendered it.
 */
export type AgentBundleDefinition = {
  format: "agent_bundle";
  parent_version_id?: string;
  rules?: AgentRuleCounts | null;
  status?: AgentTurnStatus;
  ontology_toml?: string;
  mappings_toml?: string;
  draft?: AgentDraftView;
  questions?: AgentDraftQuestion[];
  summary?: string | null;
  usage?: {
    input?: number;
    cache_read?: number;
    cache_write?: number;
    output?: number;
    usd?: number;
  };
};

// ---------------------------------------------------------------- Ontology: ontologies
// Routes under /v1/workspaces/{workspaceId}/foundry/ontologies...: a
// workspace holds ontologies, each bound to one Helix database (a GA tenant)
// in one of the workspace's projects, and one ontology per database. Its
// generations, versions, current version and loads belong to it; documents
// are the workspace's, read by the sets its versions' scopes name. Deleting
// an ontology removes Foundry's rows only, never the database, and leaves
// the workspace's documents.

/** v1FoundryOntology */
export type FoundryOntology = {
  id: string;
  name?: string;
  // projectId, tenantId and databaseName are empty for a member who can't
  // read the project's databases.
  projectId?: string;
  tenantId?: string;
  // The database's name, as the tenant names it.
  databaseName?: string;
  // How often the database may be read, by the workspace's Helix plan,
  // whoever reads it. Absent when unknown.
  queryLimit?: { requestsPerSecond: number; burst: number };
  // Unset (or "") while no version is current.
  currentVersionId?: string;
  createdAt?: string | null;
  // The load reads go to: the newest that finished writing, unless another
  // was made current since. Unset before any load finished.
  currentLoad?: {
    id: string;
    // "foundry-v<n>", n the number of the version the load is read at.
    version?: string;
    finishedAt?: string | null;
    // The version the load is read at: the one it was written with, until a
    // set-current moved it to a version that differs in its subgraphs only.
    versionId?: string;
  } | null;
  // Its current version's subgraphs, in name order; empty, null or missing
  // when it declares none, and for a caller who holds only part of its load.
  subgraphs?: OntologyVersionSubgraph[] | null;
  // The newest load job (kind "load"), live or finished; jobId is its load's
  // id, also once the load was continued.
  lastLoad?: {
    jobId?: string;
    status?: JobStatus;
    finishedAt?: string | null;
  } | null;
  // The job running or queued now, of any kind; pages poll while it is set.
  activeJob?: {
    kind?: JobKind;
    loadId?: string;
    phase?: JobPhase;
    progress?: JobProgress | null;
  } | null;
  // The uploaded documents its reading version's scope holds (the current
  // load's version, else the current version); 0 with neither.
  counts?: { documents?: number } | null;
  // Whether a changed table it reads loads its current version again by
  // itself (a load of origin refresh), at most once per the plan's interval.
  autoRefresh?: boolean;
  // A caller who reads through source grants holds only some of what its
  // current load holds, and reads that part.
  partialAccess?: boolean;
  // With autoRefresh: when the refresh it owes may start, since a table its
  // current load reads changed or a connector's document it read was
  // replaced or removed; unset when it owes none.
  refreshDueAt?: string | null;
  // Why an owed refresh waits: "busy" (a job is live); empty otherwise.
  refreshWaiting?: string;
  // Whether a question of a version with subgraphs may choose where it reads
  // (AskQuestionRequest.scope): the deployment's
  // foundry.ontology.split_subgraphs. Off (or missing), every question reads
  // every subgraph, and a pick is FAILED_PRECONDITION.
  subgraphScopes?: boolean;
  // Its live subgraph plan (proposed, running or holding); null or missing
  // with none, and for a grantee. Shown whatever the deployment's flag says:
  // with it off, the plan can still be read, paused and cancelled.
  livePlan?: FoundryOntologyLivePlan | null;
};

/**
 * v1WfeServiceCreateFoundryOntologyBody: POST .../foundry/ontologies. The
 * tenant must be a live database of the workspace the caller may write to,
 * and not bound to another ontology (ALREADY_EXISTS). The same
 * `clientToken` returns the same ontology.
 */
export type CreateOntologyRequest = {
  name: string;
  tenantId: string;
  clientToken: string;
};

/** helixwfev1FoundryOntologyResponse: create, get and delete. */
export type OntologyResponse = { ontology: FoundryOntology };

/** helixwfev1ListFoundryOntologiesResponse: newest first. */
export type ListOntologiesResponse = {
  ontologies?: FoundryOntology[];
  nextPageToken?: string;
  // Whether the deployment drafts subgraphs (plans, proposals, advice):
  // foundry.ontology.split_subgraphs, for pages shown before any version.
  // Missing for a grantee.
  subgraphPlans?: boolean;
};

// ---------------------------------------------------------------- Ontology: subgraphs
// Subgraph plans (contract 4.49.0), while the deployment drafts subgraphs
// (foundry.ontology.split_subgraphs: ListOntologiesResponse.subgraphPlans):
// an ordered list of subgraphs drafted one at a time as scoped generations,
// each step's version the next one's base, every other subgraph frozen.
// Routes under /v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}:
// - POST .../plans:propose (ProposeOntologyPlanRequest): the agent proposes
//   a plan for an ontology with no finished version. It answers its
//   planning generation (OntologyGenerationResponse, `propose.kind` draft),
//   whose success stores the plan, proposed (`propose.proposedPlanId`).
// - POST .../versions/{versionId}/subgraphs:propose (body {}): the agent
//   proposes a split of a version; its generation's `proposal` holds the
//   partition, which the split editor starts from.
// - POST .../plans (CreateOntologyPlanRequest): a person's plan over the
//   newest finished version, which must be split (Add or Redraft a
//   subgraph). It replaces a proposed plan.
// - GET and PATCH .../plans/{planId} (UpdateOntologyPlanRequest, proposed
//   only) and POST .../plans/{planId}:run (RunOntologyPlanRequest): each
//   answers OntologyPlanResponse.
// - POST .../versions/{versionId}/subgraphs/{name}:verify
//   (VerifyOntologySubgraphRequest): answers
//   OntologyVersionSubgraphResponse.
// And POST /v1/workspaces/{workspaceId}/foundry/ontology-plans:advise
// (AdviseOntologyPlanRequest): PlanAdvice.
// Every route is FAILED_PRECONDITION, reason FOUNDRY_SUBGRAPH_SPLIT_OFF,
// while the deployment doesn't split. Writes need an owner or admin; a
// grantee is refused every route. Amounts are millionths of a US dollar
// (int64 strings), durations seconds.

/**
 * The ErrorInfo reasons a plan's refusals carry (FAILED_PRECONDITION),
 * which the site reads, never the words. `PLAN_LIVE`: a plan of the
 * ontology runs or holds, which refuses Generate, Revise, a new version, a
 * proposal and a new plan ("a subgraph plan is running on this ontology:
 * pause or cancel it first"). `BASE_UNSPLIT`: the newest finished
 * version isn't split (propose, create). `BASE_SPLIT`: a proposal for an
 * ontology whose newest finished version is split, which gets subgraphs
 * added or redrafted by hand.
 * `PLAN_STALE`: the plan moved on from the revision sent.
 */
export type OntologyPlanReason =
  | "FOUNDRY_SUBGRAPH_SPLIT_OFF"
  | "FOUNDRY_SUBGRAPH_PLAN_LIVE"
  | "FOUNDRY_SUBGRAPH_BASE_UNSPLIT"
  | "FOUNDRY_SUBGRAPH_BASE_SPLIT"
  | "FOUNDRY_SUBGRAPH_PLAN_STALE";

/**
 * v1OntologyPlanSource (PlanSourceRef): one source of a plan's subgraph,
 * exactly one of: a connector's synced table, a table file (its document
 * id), a document set (never an API source's set of pieces, which is
 * `eventSource` read as extraction), or an API source read as its mode
 * says. A source may sit in several subgraphs.
 */
export type PlanSourceRef =
  | {
      table: { connectorId: string; table: string };
      file?: never;
      set?: never;
      eventSource?: never;
    }
  | { file: string; table?: never; set?: never; eventSource?: never }
  | { set: string; table?: never; file?: never; eventSource?: never }
  | {
      eventSource: FoundryEventSourcePick;
      table?: never;
      file?: never;
      set?: never;
    };

/** v1OntologyPlanEntry's `mode`: a subgraph the base doesn't declare, or one it does. */
export type PlanEntryMode = "draft" | "redraft";

/**
 * v1OntologyPlanStep's `mode`: an entry's draft or redraft, `exports` (a
 * revision of the head adding the exports and uses a step wanted), or
 * `continue` (a step that stopped early, carried on).
 */
export type PlanStepMode = PlanEntryMode | "exports" | "continue";

/** v1OntologyPlanEntry: one subgraph of a plan, drafted in its turn. */
export type PlanEntry = {
  // An ASCII identifier of at most 64 bytes, not reserved (subgraphName).
  name: string;
  // What it holds, 1 to 240 bytes.
  description: string;
  // Earlier entries, or subgraphs the base declares, by name.
  uses?: string[];
  // Its own sources, 1 to the plan's unitCap.
  sources: PlanSourceRef[];
  mode: PlanEntryMode;
};

/** v1OntologyPlanLeftOut: a source the plan leaves out, and why. */
export type PlanLeftOut = { source: PlanSourceRef; reason?: string };

/** v1OntologyPlanDraft (DraftPlan): a plan's subgraphs, drafted in their order. */
export type DraftPlan = {
  // What the run serves, at most 2000 characters: each step's goal.
  goal?: string;
  // 1 to 16.
  entries: PlanEntry[];
  leftOut?: PlanLeftOut[];
  // After a redraft of a subgraph, redraft every subgraph of the base that
  // uses it, so they may use what it adds; added to entries when stored.
  includeDependents?: boolean;
};

/** v1OntologyPlanEntryEstimate: one entry's share of a PlanEstimate. */
export type PlanEntryEstimate = {
  // Its own sources.
  units?: number;
  usdMicros?: string;
  secs?: string;
};

/**
 * v1OntologyPlanEstimate (PlanEstimate): what a plan is expected to cost and
 * take, entry by entry, at a plan step's rates: the workspace's own subgraph
 * drafts' once 3 measure them (`measured`), else its whole drafts' with
 * their spend scaled up for a subgraph draft (`measured` false, 3 or more
 * `samples`), else the defaults (fewer).
 */
export type PlanEstimate = {
  entries?: PlanEntryEstimate[];
  usdMicros?: string;
  secs?: string;
  // The ceiling a confirm proposes: 1.5 times usdMicros.
  ceilingUsdMicros?: string;
  usdMicrosPerUnit?: string;
  secsPerUnit?: string;
  // The drafts the rates were measured from: subgraph drafts when
  // measured, else whole drafts.
  samples?: number;
  measured?: boolean;
};

/** v1OntologyPlanStep (PlanStep): one generation of a plan. */
export type PlanStep = {
  generationId: string;
  // The plan entry it drafts, from 0 (missing is 0).
  entry?: number;
  mode?: PlanStepMode;
  status?: OntologyGenerationStatus;
  // Its newest attempt's.
  progress?: OntologyGenerationProgress | null;
  // Every attempt's.
  spentUsdMicros?: string;
  resultVersionId?: string;
  error?: string;
  createdAt?: string | null;
  finishedAt?: string | null;
  // While it waits for answers (NEEDS_INPUT), when Helix answers them
  // itself.
  answersDueAt?: string | null;
  // Whether its version's draft finished (a capped step's didn't).
  finished?: boolean;
};

/**
 * v1OntologyPlanWanted: what a step wanted of other subgraphs: types they
 * should export, and subgraphs its own should use.
 */
export type PlanWanted = {
  exports?: { subgraph: string; type: string }[];
  uses?: string[];
};

/** v1OntologyPlan's `state`. */
export type PlanState =
  | "proposed"
  | "running"
  | "holding"
  | "done"
  | "cancelled"
  | "expired";

/**
 * Why a plan holds (HoldReason): the run stops for a person, who continues
 * it (RunOntologyPlanRequest's `continue`). `review`: its first entry is
 * drafted (reviewAfterFirst). `failed`: a step failed (`holdDetail` its
 * error). `capped`: a step stopped at its step limit. `exports_wanted`: a
 * step wanted exports or uses (`wanted`). `ceiling`: the run reached
 * maxUsdMicros. `driver_gone`: the person driving it can no longer manage
 * it. `refused`: the next step can't be built (`holdDetail` the WFE's
 * words). `too_large`: the ontology is too large for one more scoped step.
 * `paused`: someone paused it. `allowance`: the workspace has used the AI its
 * plan includes (`holdDetail` the WFE's words); the one hold that waits for no
 * one, since the run goes on by itself once there is more.
 */
export type HoldReason =
  | "review"
  | "failed"
  | "capped"
  | "exports_wanted"
  | "ceiling"
  | "driver_gone"
  | "refused"
  | "too_large"
  | "paused"
  | "allowance";

/**
 * v1OntologyPlan (OntologyPlan): a subgraph plan of an ontology. A hold
 * exists exactly while it is `holding`: its reason, the entry it is about
 * and what to say (which may be empty), and with `exports_wanted` what the
 * step wanted. Every other state leaves those empty.
 */
export type OntologyPlan = {
  id: string;
  ontologyId?: string;
  // Every write moves it on; writes name the one their caller read.
  revision?: number;
  plan?: DraftPlan | null;
  // The newest finished version when the plan was made; empty for none. A
  // confirm is refused once a newer one finished.
  baseVersionId?: string;
  // The proposal that made it; empty for a plan a person wrote.
  proposedByGenerationId?: string;
  reviewAfterFirst?: boolean;
  pauseRequested?: boolean;
  // The ceiling on its spend, set at confirm.
  maxUsdMicros?: string;
  loadWhenDone?: boolean;
  estimate?: PlanEstimate | null;
  // Who drives it: the person who confirmed or last continued it.
  driverUserId?: string;
  createdByUserId?: string;
  confirmedAt?: string | null;
  // While proposed (7 days) or holding (14 days), when it expires.
  expiresAt?: string | null;
  createdAt?: string | null;
  updatedAt?: string | null;
  // Its steps, oldest first.
  steps?: PlanStep[];
  // What its steps spent, every attempt.
  spentUsdMicros?: string;
  // The version its next step builds on: its newest step's that finished,
  // else its base; empty for none.
  headVersionId?: string;
  // The most own sources one entry drafts in a step, and the tables and
  // files a run reads together (0 for no cap), which the plan is checked
  // against.
  unitCap?: number;
  maxTables?: number;
} & (
  | {
      state: "holding";
      holdReason: HoldReason;
      // Missing is 0.
      holdEntry?: number;
      holdDetail?: string;
      // Set only with exports_wanted.
      wanted?: PlanWanted | null;
    }
  | {
      state: Exclude<PlanState, "holding">;
      holdReason?: "";
      holdEntry?: 0;
      holdDetail?: "";
      wanted?: null;
    }
);

/**
 * v1FoundryOntologyLivePlan: an ontology's live plan, on its
 * FoundryOntology. `entryName`: the subgraph the hold is about, or the
 * newest step's while running.
 */
export type FoundryOntologyLivePlan = { id: string; entryName?: string } & (
  | { state: "holding"; holdReason: HoldReason }
  | { state: "proposed" | "running"; holdReason?: "" }
);

/** OntologyPlanResponse: create, get, update and run. */
export type OntologyPlanResponse = { plan?: OntologyPlan | null };

/**
 * FoundryServiceProposeOntologyPlanBody: Generate's sources and goal (as
 * GenerateOntologyRequest), and `loadWhenDone`: once the run is done, make
 * its last version current and load it, which needs the write scope
 * loadWhenReady needs (PERMISSION_DENIED otherwise). It needs the
 * workspace's AI, and counts against the hourly drafts.
 */
export type ProposeOntologyPlanRequest = Pick<
  GenerateOntologyRequest,
  "goal" | "connectorIds" | "documentSetIds" | "noConnectors" | "eventSources"
> & { loadWhenDone?: boolean };

/** FoundryServiceProposeOntologySubgraphsBody: empty. */
export type ProposeOntologySubgraphsRequest = Record<string, never>;

/**
 * FoundryServiceCreateOntologyPlanBody: a plan over the newest finished
 * version, validated (INVALID_ARGUMENT in the backend's words, e.g.
 * "support uses billing, which comes later in the plan: move billing
 * first") and estimated.
 */
export type CreateOntologyPlanRequest = { plan: DraftPlan };

/** FoundryServiceUpdateOntologyPlanBody: a proposed plan's new plan, at the revision read. */
export type UpdateOntologyPlanRequest = { revision: number; plan: DraftPlan };

/**
 * v1OntologyPlanConfirm: start a proposed plan; its first step is queued
 * (RESOURCE_EXHAUSTED on a full hour). Refused while a generation of the
 * ontology is live, or once a version newer than its base exists; it then
 * stays proposed. `reviewAfterFirst` unset is true; `maxUsdMicros` unset
 * is the estimate's ceiling.
 */
export type PlanConfirm = {
  reviewAfterFirst?: boolean;
  maxUsdMicros?: string;
  loadWhenDone?: boolean;
};

/**
 * v1OntologyPlanContinue: clear a hold and run on. `exports` answers an
 * exports_wanted hold: APPLY adds what the step wanted to the version and
 * redrafts its subgraph over it (once a subgraph), SKIP goes on without.
 * A ceiling hold needs `maxUsdMicros` above what the run spent.
 */
export type PlanContinue = {
  exports?: "ONTOLOGY_PLAN_EXPORTS_APPLY" | "ONTOLOGY_PLAN_EXPORTS_SKIP";
  maxUsdMicros?: string;
};

/**
 * FoundryServiceRunOntologyPlanBody: one action at the revision read
 * (FOUNDRY_SUBGRAPH_PLAN_STALE when the plan moved on). `confirm`
 * (proposed), `continue` (holding), `pause` (running: it holds once its
 * live step ends) or `cancel` (proposed, running or holding: its live step
 * is cancelled; the versions its steps made stay).
 */
export type RunOntologyPlanRequest = { revision: number } & (
  | { confirm: PlanConfirm; continue?: never; pause?: never; cancel?: never }
  | { continue: PlanContinue; confirm?: never; pause?: never; cancel?: never }
  | {
      pause: Record<string, never>;
      confirm?: never;
      continue?: never;
      cancel?: never;
    }
  | {
      cancel: Record<string, never>;
      confirm?: never;
      continue?: never;
      pause?: never;
    }
);

/**
 * FoundryServiceVerifyOntologySubgraphBody: the subgraph's digest the
 * caller read (FAILED_PRECONDITION when the version's is another, or it
 * has none).
 */
export type VerifyOntologySubgraphRequest = { digest: string };

/** v1OntologyVersionSubgraphResponse: the subgraph as verified. */
export type OntologyVersionSubgraphResponse = {
  subgraph?: OntologyVersionSubgraph | null;
};

/**
 * FoundryServiceAdviseOntologyPlanBody: a goal (required, at most 2000
 * characters: INVALID_ARGUMENT otherwise) and the sources it would draft
 * from. Its own hourly and monthly caps, apart from company research.
 */
export type AdviseOntologyPlanRequest = {
  goal: string;
  connectorIds?: string[];
  documentSetIds?: string[];
  eventSources?: FoundryEventSourcePick[];
};

/**
 * v1AdviseOntologyPlanResponse (PlanAdvice): whether to plan subgraphs first.
 * PLAN with `reason`, the domains the goal spans in a few words; else one
 * draft with no reason, which is also the answer whenever the advice
 * couldn't be had (no model, a cap, a failure).
 */
export type PlanAdvice =
  | { suggest: "ONTOLOGY_PLAN_SUGGESTION_PLAN"; reason: string }
  | {
      suggest?:
        | "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT"
        | "ONTOLOGY_PLAN_SUGGESTION_UNSPECIFIED";
      reason?: "";
    };

// A planning generation's `proposal`: the engine's plan_result.json
// (contract/ontology_agent), snake_case as written. Source ids are those
// the backend sent in its inventory: a table's `src_…` (TableSourceID), a
// table file's document id, a set's id.

/** plan_result.json's Entry: one subgraph of a proposed plan, in drafting order. */
export type AgentPlanEntry = {
  name: string;
  description: string;
  uses: string[];
  sources: string[];
};

/** plan_result.json's DraftPlan: a plan for an ontology with no version. */
export type AgentDraftPlan = {
  // Draft in parts, or whole (the cut is still returned).
  suggest: "plan" | "one_draft";
  // Why, in a sentence or two.
  reason: string;
  // 1 to 16.
  subgraphs: AgentPlanEntry[];
  // `reason` is the model's, or "not placed".
  left_out: { source: string; reason: string }[];
};

/** plan_result.json's Finding: what the fit changed of what the model proposed. */
export type AgentPlanFinding =
  | { kind: "merged_cycle"; subgraphs: string[]; into: string }
  | { kind: "over_cap_split"; subgraph: string; into: string[]; units: number }
  | { kind: "unplaced_source"; sources: string[] }
  | { kind: "unknown_source"; count: number }
  | { kind: "homeless_item"; items: string[]; into: string }
  | { kind: "too_many_subgraphs"; subgraph: string; into: string }
  | { kind: "core_formed"; subgraphs: string[] }
  | { kind: "unknown_type"; count: number }
  | {
      kind: "merged_crossing";
      subgraphs: string[];
      into: string;
      item?: string | null;
    };

/**
 * plan_result.json (AgentPlanResult): a draft plan or a split's partition
 * once done, or why there is none; `usage` either way (the engine's Usage,
 * AskUsage's shape).
 */
export type AgentPlanResult = { usage: AskUsage } & (
  | {
      status: "done";
      findings: AgentPlanFinding[];
      draft: AgentDraftPlan;
      partition?: never;
    }
  | {
      status: "done";
      findings: AgentPlanFinding[];
      partition: OntologyPartition;
      draft?: never;
    }
  | { status: "failed"; error: string; failure?: AgentModelFailure | null }
);

// ---------------------------------------------------------------- Data: documents
// Routes under /v1/workspaces/{workspaceId}/foundry/documents...: files of
// the workspace (Markdown, MDX, text, JSON, CSV, TSV, JSONL, Parquet, PDF
// and WebVTT), each in one of its document sets (folders of the Data tree). Text
// holds 1 byte to 1 MiB (foundry.documents.max_bytes), a table file or a PDF
// 3 MiB (max_table_bytes, max_pdf_bytes). The bytes go straight to storage
// through a presigned PUT, never through /papi. Statuses are lowercase
// names. How ontologies read a document is its `read.kind`:
// - text (Markdown, MDX, text, WebVTT): a load reads the documents of the
//   sets its version's scope names (OntologyVersion.documentSetIds), for
//   what its routes say they fill; MDX as Markdown, its code blanked to
//   spaces of the same length, never compiled or run; a WebVTT transcript as
//   its turns, a line each with its start, speaker and words
//   (src/shared/transcript.ts).
// - table (CSV, TSV, JSON, JSONL, Parquet): read once, when its upload
//   completes, as a table of its own that a version's mappings name by the
//   document's id. Never extracted, it joins no load's documents.
// - pdf: read once, when its upload completes: its text extracted in
//   reading order, its pages separated by a form feed (`\f`). Once that read
//   is READY, loads and generations read the text as plain text, and
//   :content serves it. A PDF with no text layer (scanned), or one that is
//   damaged, locked or too long, fails its read (`error` says why), and a
//   load records it as failed with the read's code.
// Completing an upload or moving a document has every ontology whose live
// or current load reads its set read it (text and PDFs only; a PDF once its
// text is read, READING until then), and says what happened for each
// (`reads`).
// A connector's syncs also write documents: the text of each row of one of
// its tables (a Granola note), into the connector's own sets (see Data:
// document sets). Such a document has a `source`, is only uploaded or
// deleted (once replaced or removed at the source), and is the connector's:
// renaming, moving or deleting it is FAILED_PRECONDITION ("this document
// belongs to the <name> connection; change its settings there"). The 200
// documents a workspace holds, the same-bytes answer of a create and the
// workspace's list without `setId` or `ids` count uploads only.

/**
 * v1WfeServiceCreateFoundryDocumentBody.mediaType, mapped from the file's
 * extension: .md and .markdown, .mdx, .txt, .json, .csv, .tsv, .jsonl and
 * .ndjson, .parquet, .pdf, .vtt. A rename may change the extension; the type stays.
 */
export type DocumentMediaType =
  | "text/markdown"
  | "text/mdx"
  | "text/plain"
  | "application/json"
  | "text/csv"
  | "text/tab-separated-values"
  | "application/x-ndjson"
  | "application/vnd.apache.parquet"
  | "application/pdf"
  | "text/vtt";

/** v1FoundryDocument.status: the upload lifecycle. */
export type DocumentStatus = "pending_upload" | "uploaded" | "deleted";

/**
 * v1FoundryDocumentExtraction.status. No extraction means not read yet;
 * out_of_scope: the load's version routes its set nowhere, so it was stored
 * with its sections and nothing was read from it.
 */
export type ExtractionStatus =
  | "extracted"
  | "duplicate"
  | "failed"
  | "out_of_scope";

/**
 * v1FoundryExtractionError: why reading a document failed. `unsupported` or
 * `too_large` for a PDF: its read failed so (FoundryFileRead.error says why).
 * `too_large` for any document is also more than one Extract takes (its text,
 * its sections or what the model read from it, or the decisions it carries);
 * only the code is recorded, not which limit it passed.
 */
export type ExtractionError = {
  code?: "too_large" | "unsupported" | "model" | "store";
  // The next load tries again.
  retryable?: boolean;
  // How the model failed it, when code is model: quota, rate_limited,
  // unavailable, timeout, auth, ... (AgentModelFailure). Unset for every
  // other code, and for a failure recorded before Foundry kept the class.
  modelFailure?: string;
};

/** v1FoundryDocumentExtraction: what an ontology's current load read from it. */
export type DocumentExtraction = {
  status?: ExtractionStatus;
  // The document with the same text, for a duplicate.
  duplicateOf?: string;
  error?: ExtractionError | null;
  sections?: number;
  entities?: number;
  mentions?: number;
  facts?: number;
  // Values written: property values it stated that were written as evidence.
  attributes?: number;
  reviews?: number;
  // int64: what reading it cost, in millionths of a dollar.
  usdMicros?: string;
  finishedAt?: string | null;
  // Names linked by a person's choice for them in another document
  // (contract 4.22.0: an alias carried from a settled resolve).
  resolvedCarried?: number;
  // What the load made of each name decision it met here: the document's
  // own resolves, and the choices carried from other documents.
  names?: DocumentNameOutcome[];
};

/**
 * v1FoundryDocumentNameOutcome (contract 4.22.0): a name decision the load
 * met in a document. `decision` "resolve" is the document's own choice,
 * "alias" one carried from another document; `outcome` "written",
 * "not_asked" (nothing in the load waited on it), "not_named" (the document
 * doesn't name it) or "refused", with `reason` saying why. Each is an open
 * set: a newer engine may send others.
 */
export type DocumentNameOutcome = {
  decision?: string;
  type?: string;
  normName?: string;
  decisionId?: string;
  outcome?: string;
  reason?: string;
};

/**
 * v1FoundryDocumentOntology: one ontology a document is associated with:
 * its current load holds the document, or its reading version (the current
 * load's, else the current version) has the document's set in scope.
 */
export type DocumentOntology = {
  ontologyId?: string;
  // The reading version's routes name the document's set: it is read for
  // what it holds, not only stored.
  routed?: boolean;
  // What its current load made of it; unset until that load read it.
  extraction?: DocumentExtraction | null;
};

/** v1FoundryReadKind: how ontologies read a type of document. */
export type FoundryReadKind =
  | "FOUNDRY_READ_KIND_UNSPECIFIED"
  | "FOUNDRY_READ_KIND_TEXT"
  | "FOUNDRY_READ_KIND_TABLE"
  | "FOUNDRY_READ_KIND_PDF";

/**
 * v1FoundryFileReadState: what reading a document has come to. READY:
 * ontologies can read it (text, or a file whose read succeeded: a PDF's text
 * is then on :content); READING: being read, or waiting to be (a generation
 * started now leaves it out; a load waits for a PDF and reads it once its
 * read ends); FAILED: it can't be read, `error` says why (a scanned PDF: no
 * text to read), and a load records a PDF failed with the same code.
 */
export type FoundryFileReadState =
  | "FOUNDRY_FILE_READ_STATE_UNSPECIFIED"
  | "FOUNDRY_FILE_READ_STATE_READY"
  | "FOUNDRY_FILE_READ_STATE_READING"
  | "FOUNDRY_FILE_READ_STATE_FAILED";

/** v1FoundryFileReadMode: how deeply a table file or a PDF was read. */
export type FoundryFileReadMode =
  | "FOUNDRY_FILE_READ_MODE_UNSPECIFIED"
  | "FOUNDRY_FILE_READ_MODE_STANDARD"
  | "FOUNDRY_FILE_READ_MODE_DEEP";

/**
 * v1FoundryFileRead: how ontologies read a document, and what reading it
 * has come to; unset until its upload completes, and once deleted.
 */
export type FoundryFileRead = {
  kind?: FoundryReadKind;
  state?: FoundryFileReadState;
  // int64: a table file's rows, once read.
  rows?: string;
  // A PDF's pages, once read.
  pages?: number;
  // The read shown, for a table file or a PDF; unset for text.
  mode?: FoundryFileReadMode;
  // Why it can't be read, exactly when FAILED.
  error?: {
    // too_large (past a reading limit: a PDF of more pages than are read
    // here, 150 hosted, or whose text is past 1 MiB) or unsupported (not
    // what its type says; a PDF that is damaged, encrypted, or scanned with
    // no text, whose message is "Scanned PDF: no text to read").
    code?: string;
    // What to fix, for the user.
    message?: string;
  } | null;
  // A READING read that failed for a reason that isn't the file's (such as
  // storage) and waits to be read again.
  retrying?: boolean;
  // A PDF whose standard read found no text (a scan, "Scanned PDF: no text
  // to read"): a deep read reads it with AI. Set on its deep read too.
  scanned?: boolean;
  // int64: what a deep read spent, in millionths of a US dollar.
  usdMicros?: string;
};

/**
 * v1FoundryDeepReadUnavailable: why a PDF can't be read with AI now.
 * DISABLED: off here; NOT_SCANNED: only a scan is; NO_MODEL: no model reads
 * the workspace's documents (`detail` says why); PROVIDER: the workspace's
 * provider sends no pictures (an OpenAI-compatible server, Cohere, Ollama);
 * BUDGET: the month's deep read budget has less left than its worst case.
 */
export type FoundryDeepReadUnavailable =
  | "FOUNDRY_DEEP_READ_UNAVAILABLE_UNSPECIFIED"
  | "FOUNDRY_DEEP_READ_UNAVAILABLE_DISABLED"
  | "FOUNDRY_DEEP_READ_UNAVAILABLE_NOT_SCANNED"
  | "FOUNDRY_DEEP_READ_UNAVAILABLE_NO_MODEL"
  | "FOUNDRY_DEEP_READ_UNAVAILABLE_PROVIDER"
  | "FOUNDRY_DEEP_READ_UNAVAILABLE_BUDGET";

/**
 * v1FoundryDeepReadQuote: whether a PDF can be read with AI, and what it
 * would cost: its pages at the extraction model's prices. An estimate; the
 * worst case is what a month's budget, where one is set, holds back while it
 * runs.
 */
export type FoundryDeepReadQuote = {
  available?: boolean;
  unavailable?: FoundryDeepReadUnavailable;
  // Why not, in words, for NO_MODEL.
  detail?: string;
  // The scan's pages; 0 where its read counted none.
  pages?: number;
  // int64, millionths of a US dollar: typical pages, and at most.
  estimateUsdMicros?: string;
  maxUsdMicros?: string;
  // int64: what the month's budget has left after live deep reads; nothing
  // where unmetered.
  monthLeftUsdMicros?: string;
  // No month's budget binds deep reads.
  unmetered?: boolean;
  // The workspace's extraction model, which reads it.
  model?: string;
  // The deep read already there: READING, READY or FAILED.
  existing?: FoundryFileReadState;
};

/** helixwfev1GetFoundryDeepReadQuoteResponse. */
export type GetFoundryDeepReadQuoteResponse = { quote?: FoundryDeepReadQuote };

/**
 * v1FoundryDocumentSource: the row of a connector's table a document is the
 * text of. New text at the source is a new document that replaces it; a new
 * version with the same text changes it in place.
 */
export type FoundryDocumentSource = {
  // The row's key at the source (a Granola note's id), unique among its
  // set's documents that are not deleted.
  externalId?: string;
  // The source's version of the row's text.
  version?: string;
  // The item's page at the source, an absolute https URL; empty when none.
  url?: string;
  // The item's own time at the source (a note's creation), which orders the
  // set's documents, newest first.
  at?: string | null;
};

/** v1FoundryDocument */
export type FoundryDocument = {
  id: string;
  name?: string;
  mediaType?: string;
  // int64
  sizeBytes?: string;
  // Lowercase hex SHA-256 of the bytes.
  sha256?: string;
  status?: DocumentStatus;
  createdAt?: string | null;
  // The document set it is in.
  setId?: string;
  // Read through an ontology's routes: what its current load made of it.
  // Unset on the workspace's routes, and until that load read it.
  extraction?: DocumentExtraction | null;
  // The ontologies associated with it, on the workspace's GET only.
  ontologies?: DocumentOntology[];
  // How ontologies read it; unset until its upload completes.
  read?: FoundryFileRead | null;
  // Where a connector's document comes from; unset for an upload.
  source?: FoundryDocumentSource | null;
};

/**
 * v1WfeServiceCreateFoundryDocumentBody: POST .../foundry/documents. At most
 * its type's cap (1 MiB of text, 3 MiB for a table file or a PDF) and 200
 * documents a workspace. The same `clientToken`, or the same
 * bytes (by `sha256`) anywhere in the workspace, return the document already
 * there (`existing`), in the set it is in, which may not be `setId`.
 */
export type CreateDocumentRequest = {
  name: string;
  mediaType: DocumentMediaType;
  // int64, sent as a string.
  sizeBytes: string;
  sha256: string;
  clientToken: string;
  // A live set of the workspace (NOT_FOUND otherwise).
  setId: string;
};

/**
 * v1FoundryDocumentUpload: a presigned PUT of the bytes. Every header must be
 * sent as given (they are signed, with the size and the SHA-256).
 */
export type DocumentUpload = {
  url: string;
  method?: string;
  headers?: Record<string, string>;
  expiresAt?: string | null;
};

/**
 * helixwfev1CreateFoundryDocumentResponse. No upload once the document is
 * uploaded. `existing`: the workspace had it already (the same client token,
 * or the same bytes), in `document.setId`.
 */
export type CreateDocumentResponse = {
  document: FoundryDocument;
  upload?: DocumentUpload | null;
  existing?: boolean;
};

/** helixwfev1FoundryDocumentResponse: get, rename and delete. */
export type DocumentResponse = { document: FoundryDocument };

/**
 * v1FoundryDocumentReadOutcome: what completing or moving a document did for
 * one ontology whose live or current load reads its set. QUEUED: an extract
 * into the current load; OWED: a live job reads it, or queues the extract
 * that does; NO_BUDGET: this month's budget is spent, the next load or
 * extract reads it; HELD: the current load holds it already (a move) and
 * keeps what it read until the next load; SKIPPED: the caller may not write
 * the ontology's database; READING: a PDF whose text is still being read:
 * the load holds it, and the read's end has the ontology read it (queued,
 * or owed by a live job).
 */
export type DocumentReadOutcome =
  | "FOUNDRY_DOCUMENT_READ_OUTCOME_UNSPECIFIED"
  | "FOUNDRY_DOCUMENT_READ_OUTCOME_QUEUED"
  | "FOUNDRY_DOCUMENT_READ_OUTCOME_OWED"
  | "FOUNDRY_DOCUMENT_READ_OUTCOME_NO_BUDGET"
  | "FOUNDRY_DOCUMENT_READ_OUTCOME_HELD"
  | "FOUNDRY_DOCUMENT_READ_OUTCOME_SKIPPED"
  | "FOUNDRY_DOCUMENT_READ_OUTCOME_READING";

/** v1FoundryDocumentRead: the outcome for one ontology. */
export type DocumentRead = {
  ontologyId?: string;
  outcome?: DocumentReadOutcome;
};

/**
 * helixwfev1FoundryDocumentReadsResponse: POST .../documents/{id}:complete
 * and :move. `reads` has one entry per ontology whose live or current load
 * reads the document's set; none when no ontology does. Completing twice
 * reads nothing again.
 */
export type DocumentReadsResponse = {
  document: FoundryDocument;
  reads?: DocumentRead[];
};

/**
 * GET .../documents, one of three lists: the workspace's uploads (no query),
 * one set's documents (`setId`, uploads or a connector's), or these documents
 * (`ids`). Each is newest first (a connector's document by its `source.at`),
 * without deleted documents, 50 a page (`pageToken`; `pageSize` asks for up to
 * 200), but `ids`: at most 100, repeated (`ids=a&ids=b`), of either origin,
 * deleted included, in the order asked, on one page, with no `setId`,
 * `pageToken` or `pageSize` (INVALID_ARGUMENT otherwise). An id the workspace
 * has no document for is left out.
 */
export type ListDocumentsQuery =
  | { setId?: string; pageToken?: string; pageSize?: string }
  | { ids: readonly string[] };

/** helixwfev1ListFoundryDocumentsResponse: newest first, a page of them. */
export type ListDocumentsResponse = {
  documents?: FoundryDocument[];
  nextPageToken?: string;
};

/**
 * v1WfeServiceMoveFoundryDocumentBody: POST .../documents/{id}:move, to
 * another live set of the workspace. A load keeps what it read: the move
 * applies to it from the next load. Answers DocumentReadsResponse.
 */
export type MoveDocumentRequest = { setId: string };

/**
 * v1WfeServiceUpdateFoundryDocumentBody: PATCH .../documents/{id}. The name
 * as an upload's: 1 to 255 characters once trimmed, with no slash,
 * backslash or control character; its extension may change.
 */
export type UpdateDocumentRequest = { name: string };

/**
 * helixwfev1GetFoundryDocumentContentResponse: GET .../documents/{id}:content,
 * an uploaded text document's text (Markdown, MDX, text, JSON, CSV, TSV,
 * JSONL or WebVTT, as uploaded, at most its type's cap; bytes that are not
 * UTF-8 read as U+FFFD),
 * and a PDF's text once its read is READY, its pages separated by a form
 * feed (`\f`), at most 1 MiB. FAILED_PRECONDITION for a document that isn't
 * uploaded, a PDF whose read isn't READY ("the PDF's text is still being
 * read; try again shortly", "the PDF's text can't be read: <why>"), and
 * Parquet: "<format> documents have no text; use :bytes".
 */
export type DocumentContentResponse = { text?: string };

/**
 * helixwfev1GetFoundryDocumentBytesResponse: GET .../documents/{id}:bytes, an
 * uploaded document's bytes, of any type, at most its type's cap; read access, as
 * :content. `data` is base64 (grpc-gateway's JSON for bytes).
 * FAILED_PRECONDITION for a document that isn't uploaded.
 */
export type DocumentBytesResponse = { mediaType?: string; data?: string };

/**
 * GET .../ontologies/{ontologyId}/documents?status=: what the ontology reads
 * (its current load's documents, and the uploaded documents of its reading
 * version's scope), each with its extraction in the current load, kept to
 * those the current load holds so: waiting (not read yet), extracted, review
 * (extracted, with reviews), duplicate, failed or out_of_scope.
 */
export type OntologyDocumentStatus =
  | "waiting"
  | "extracted"
  | "review"
  | "duplicate"
  | "failed"
  | "out_of_scope";

// ---------------------------------------------------------------- Data: document sets
// Routes under /v1/workspaces/{workspaceId}/foundry/document-sets...: the
// workspace's documents are grouped in sets, each document in exactly one.
// A version reads the sets of its scope, and its routes (mappings.toml
// [extractions.*]) name the sets whose documents they read for what they
// hold; a document in a set of the scope no route names is stored, not read
// (out_of_scope). Names are unique in the workspace, case and accents aside
// (ALREADY_EXISTS); a workspace creates up to 20 sets hosted, any number on
// a self-hosted install; a set is deleted only when it holds no document
// (FAILED_PRECONDITION).
// A connector's syncs make a set of their own per stream (`connector`): one
// per connector and stream for as long as the connector lives, named by the
// stream ("Notes"). It takes no place among the 20 or their names, and is
// the connector's: changing or deleting it, and uploading or moving a
// document into it, is FAILED_PRECONDITION ("this set belongs to the <name>
// connection; change its settings there"). Deleting the connector deletes
// it. A generation's pick of sets counts it. An API source with a text field
// has one ("Pieces", stream `pieces`): a Markdown document per piece, the
// newest `maxDocuments` by receipt, which a generation reads only through
// the source's extraction pick.

/** v1FoundryDocumentSetReader: an ontology whose reading version has the set in scope. */
export type DocumentSetReader = {
  ontologyId?: string;
  // Its reading version's routes name the set.
  routed?: boolean;
};

/**
 * v1FoundryDocumentSetConnector: the connector and stream whose documents a
 * set holds. The user calls the set "<connectorName> / <name>".
 */
export type DocumentSetConnector = {
  connectorId?: string;
  // The kind's name for what the set holds (notes); it never changes.
  stream?: string;
  // The most documents a sync of everything keeps: the newest at the source.
  // A sync of changes may add past it until the next one, except in an API
  // source's set, which never holds more.
  maxDocuments?: number;
  // int64: documents offered past the limit on the stream's last full read.
  overCap?: string;
  // The connector's name when the set was read.
  connectorName?: string;
  // The connector's kind (granola, events); it never changes.
  connectorKind?: string;
  // Whether an API source's set's syncs write no documents now: it holds
  // some, and work no person started has no AI left to extract it with. The
  // graph keeps the pieces it extracted; the newest wait until it goes on,
  // and a sync a person starts (a text field's change) still writes them.
  // False for any other kind's set.
  paused?: boolean;
};

/** v1FoundryDocumentSet */
export type FoundryDocumentSet = {
  id: string;
  // 1 to 120 characters.
  name?: string;
  // What its documents hold, in the user's words; the ontology agent reads
  // it. At most 1000 characters.
  description?: string;
  // Its documents that are not deleted.
  documents?: number;
  createdAt?: string | null;
  // On lists: the ontologies whose reading version (the current load's,
  // else the current version) has it in scope.
  readBy?: DocumentSetReader[];
  // The connector whose syncs write it; unset for a set a person made.
  connector?: DocumentSetConnector | null;
};

/** helixwfev1ListFoundryDocumentSetsResponse: oldest first. */
export type ListDocumentSetsResponse = { sets?: FoundryDocumentSet[] };

/** v1WfeServiceCreateFoundryDocumentSetBody: POST .../document-sets. */
export type CreateDocumentSetRequest = { name: string; description?: string };

/**
 * v1WfeServiceUpdateFoundryDocumentSetBody: PATCH .../document-sets/{setId}.
 * Each field sent is set; one left out stays.
 */
export type UpdateDocumentSetRequest = { name?: string; description?: string };

/** helixwfev1FoundryDocumentSetResponse: create and update. */
export type DocumentSetResponse = { set: FoundryDocumentSet };

/** helixwfev1DeleteFoundryDocumentSetResponse: empty. */
export type DeleteDocumentSetResponse = Record<string, never>;

// ---------------------------------------------------------------- Ontology: company research
// POST /v1/workspaces/{workspaceId}/foundry/company-research reads a
// company's public site (its homepage and up to 3 pages of it about the
// company, never a private address) and has the workspace's extract model
// sum it up and ask at most 5 questions a site can't answer, each with a best
// guess. POST .../company-research/{researchId}:draft-goal writes a
// generation goal and an ontology name from that research, the answers and
// the client's inventory of the chosen data. Both are synchronous (about 45 s
// at most), for owners and admins, charged to the workspace's AI as any model
// work: FOUNDRY_AI_NOT_CONFIGURED and FOUNDRY_PRO_REQUIRED as generating,
// RESOURCE_EXHAUSTED past the hourly cap per user, FAILED_PRECONDITION reason
// FOUNDRY_RESEARCH_BUDGET past the workspace's monthly spend, UNAVAILABLE
// reason FOUNDRY_RESEARCH_FAILED when the model failed. A free-mail or
// malformed domain is INVALID_ARGUMENT, in a sentence the page shows.

/** v1FoundryResearchQuestion: one thing only the company can say. */
export type FoundryResearchQuestion = {
  // "q1".."q5".
  id: string;
  question?: string;
  // What the site suggests: the answer field starts with it.
  bestGuess?: string;
  // Up to 4 short answers to pick from.
  options?: string[];
};

/** v1FoundryCompanyResearch */
export type FoundryCompanyResearch = {
  id: string;
  // The registrable domain read: "globex.com" for "https://www.globex.com/x".
  domain?: string;
  companyName?: string;
  // At most 600 characters.
  summary?: string;
  // An ontology name, at most 60 characters: "Globex operations".
  suggestedName?: string;
  questions?: FoundryResearchQuestion[];
  // The pages read, as URLs.
  sources?: string[];
  // False when no page could be read: the summary and guesses come from the
  // domain alone.
  fetched?: boolean;
  createdAt?: string | null;
};

/** FoundryServiceResearchFoundryCompanyBody: POST .../company-research. */
export type ResearchCompanyRequest = { domain: string };

/** v1ResearchFoundryCompanyResponse */
export type ResearchCompanyResponse = { research?: FoundryCompanyResearch };

/** v1FoundryResearchAnswer */
export type FoundryResearchAnswer = { questionId: string; answer: string };

/**
 * FoundryServiceDraftFoundryGoalBody: POST
 * .../company-research/{researchId}:draft-goal. Each answer at most 500
 * characters, naming a question of the research (else INVALID_ARGUMENT);
 * `data` the chosen data in plain text, at most 12,000 characters; `summary`
 * at most 600. An
 * unknown research, or another workspace's, is NOT_FOUND.
 */
export type DraftGoalRequest = {
  answers: FoundryResearchAnswer[];
  data: string;
  // What the company does, as the person corrected the research's summary:
  // at most 600 characters. Left out (or blank), the research's is used.
  summary?: string;
};

/** v1DraftFoundryGoalResponse: a goal of at most 2,000 characters and a name of at most 60. */
export type DraftGoalResponse = { goal?: string; name?: string };

// ---------------------------------------------------------------- Ontology: loads
// Routes under .../ontologies/{ontologyId}/loads...: a load is one write of a
// version into the ontology's database. Its id is the id of the job that
// creates it, and every node and edge it writes carries that id as
// `foundry_load`, so loads of different versions sit side by side. The
// current load serves reads; a document uploaded later is read into it by an
// extract job. Foundry keeps the current load, one ready or partial load to
// roll back to (at the end of the job that made a new load current, the one
// it replaced; at any other job's end, the newest) and the newest others
// (five in all) and deletes the rest in the background, with delete jobs.

/** v1FoundryLoad.status */
export type LoadStatus =
  | "writing"
  | "ready"
  | "partial"
  | "failed"
  | "deleting"
  | "delete_failed";

/**
 * v1FoundryGraphJob.status. Cancelled: a delete a new load went before (it
 * runs again after), or any job of a deleted ontology.
 */
export type JobStatus =
  | "queued"
  | "running"
  | "succeeded"
  | "budget_exhausted"
  | "failed"
  | "cancelled";

/** v1FoundryGraphJob.phase; a delete job only ever deletes. */
export type JobPhase =
  | "provisioning"
  | "ingest"
  | "documents"
  | "finishing"
  | "deleting";

/**
 * v1FoundryGraphJob.kind: a load job writes a version's tables, then reads
 * the documents; an extract, queued by an upload or a change of current load,
 * only reads documents into its load; a delete removes a load.
 */
// A resend applies a person's decisions to its load: approved claims'
// documents, sent again from their saved extractions, and its chosen values.
// An apply brings the current load's tables up to their newest snapshots in
// place (a refresh a sync owed); a reload does the same for the tables some
// subgraphs read (ReloadFoundryLoad), every other table as the load holds
// it. Neither writes a new load.
export type JobKind =
  | "load"
  | "extract"
  | "delete"
  | "resend"
  | "apply"
  | "reload";

/** v1FoundryGraphJob.progress */
export type JobProgress = {
  // Chunks of rows written; a delete's nodes and edges removed, over every
  // attempt.
  chunksDone?: number;
  documentsDone?: number;
  documentsTotal?: number;
};

/** v1FoundryGraphJob: one job of a load. */
export type GraphJob = {
  id: string;
  kind?: JobKind;
  // The load it writes or deletes, and that load's version.
  loadId?: string;
  versionId?: string;
  status?: JobStatus;
  phase?: JobPhase;
  progress?: JobProgress | null;
  // int64: what reading documents has cost, in millionths of a dollar.
  usdMicros?: string;
  // Why the last attempt failed, written for the customer: on a queued job,
  // why it waits to be tried again. Unset while an attempt claimed from the
  // queue runs.
  error?: string;
  createdAt?: string | null;
  startedAt?: string | null;
  finishedAt?: string | null;
  // A reload's selection, in name order; unset on every other kind.
  subgraphs?: string[];
};

/** Why a load was written: see `FoundryLoad.origin`. */
export type LoadOrigin = "user" | "refresh" | "staged";

/** v1FoundryLoad: one write of a version, with its newest jobs. */
export type FoundryLoad = {
  id: string;
  versionId?: string;
  // The version it writes, as the graph records it: "foundry-v<number>".
  version?: string;
  status?: LoadStatus;
  current?: boolean;
  // user, refresh when a changed table queued it, or staged: written beside
  // the current load and not made current yet (it becomes user once it is).
  origin?: LoadOrigin;
  createdAt?: string | null;
  finishedAt?: string | null;
  // Its newest jobs, newest first: at most 20.
  jobs?: GraphJob[];
  // How many jobs it has had, and (int64) what all of them spent, in
  // millionths of a dollar: a current load gains an extract per upload.
  jobCount?: number;
  usdMicros?: string;
  // (uint64) The violation records its tables left open, as the ingest
  // counted them; unset while it writes them, or when a retried ingest
  // couldn't count every chunk. Extraction changes the live records.
  ingestViolations?: string;
  // The rows, or parts of rows, its tables' ingest couldn't write. Only
  // GetFoundryLoad fills it, never for a grantee; unset until its tables are
  // in, and when their rows weren't counted.
  rowsLeftOut?: FoundryLoadRowsLeftOut | null;
  // Its People enrichment step; unset when its version enriches no one.
  enrichment?: FoundryLoadEnrichment | null;
  // What it made of its documents, by document set, in set id order. Only
  // GetFoundryLoad fills it (not the list, nor the answer to a change of a
  // load); unset for a load that holds no documents, for one made before
  // Foundry recorded a load's documents, and for a grantee. A few seconds
  // old at most while a job of the load runs.
  documentSets?: FoundryLoadDocumentSet[];
  // Its documents the model failed to read; unset when it failed none.
  unread?: FoundryLoadUnread | null;
  // The snapshot of each table it holds; a grantee's names only the tables
  // it reads. Empty for a load written before Helix recorded them.
  sources?: FoundryLoadSource[];
  // How fresh each connector its sources name is, in the order they first
  // name it. Only GetFoundryLoad fills it; a deleted connector has none.
  connectors?: FoundryLoadConnector[];
  // The current load's subgraphs when its version declares them and the
  // deployment splits ontologies, in name order: where each stands and
  // whether it can be reloaded. Unset (or empty) on every other load, while
  // the deployment doesn't split ontologies, and for a grantee. A site
  // offers Reload only on a load that carries them, which a backend without
  // reloads never sends.
  subgraphs?: FoundryLoadSubgraph[];
  // The ontology's current version, when this is the current load, its
  // version differs, both declare subgraphs and moving a load in place is
  // on: ReloadFoundryLoad with it as `versionId` remaps the load. Unset
  // otherwise, and for a grantee.
  remapVersionId?: string;
  // Whether :retry may continue it: it failed for a reason that may pass and
  // no other load took its place, or it is partial with no job of its own
  // queued or running. Never for a grantee.
  continuable?: boolean;
};

/** v1FoundryLoadSource: the snapshot of one table a load holds. */
export type FoundryLoadSource = {
  connectorId?: string;
  table?: string;
  // The sync that wrote it, and when it finished; unset when not recorded.
  syncId?: string;
  syncedAt?: string | null;
  // The first and last days (YYYY-MM-DD, both included) Helix asked the
  // source for, not a promise that the source had delivered everything by
  // then. Both empty when unknown.
  coveredFrom?: string;
  coveredThrough?: string;
  // The periods its source counted more rows of than Helix read.
  short?: FoundryLoadShortfall[];
};

/** v1FoundryLoadShortfall: a period a table is short of rows in. */
export type FoundryLoadShortfall = {
  // "2026-10", or "before 2026-10".
  period?: string;
  // The table whose rows were counted, and (int64) how many the source has
  // and Helix read; all unset for a grantee who can't read that table.
  countedTable?: string;
  sourceCount?: string;
  readCount?: string;
};

/**
 * v1FoundryLoadConnector: how fresh one connector behind a load's tables
 * is, as anyone who reads the load may know it (a grantee too): never its
 * settings, credential or a sync's own words.
 */
export type FoundryLoadConnector = {
  connectorId?: string;
  name?: string;
  kind?: string;
  // When its tables the load reads were last synced, the oldest of them;
  // unset while none of them is synced.
  syncedAt?: string | null;
  // Its newest sync; unset before its first.
  lastSyncId?: string;
  lastSyncStatus?: ConnectorSyncStatus;
  lastSyncFinishedAt?: string | null;
  // What keeps it from syncing as it should; empty for nothing.
  problem?: "" | "failed" | "retrying" | "paused" | "needs_sign_in";
  nextSyncAt?: string | null;
  // (int64) Its interval after the plan's limits; 0 when manual or pushed.
  syncEverySeconds?: string;
  pushed?: boolean;
};

/**
 * v1FoundryLoadSubgraphStatus: where one subgraph of the current load
 * stands, by the newest job that covers it (a reload selecting it, or a
 * load or apply job, which covers every subgraph). RELOADING while a live
 * job of the load covers it; else FAILED when that job failed, PARTIAL
 * while documents of its routes still wait, READY once none does.
 */
export type FoundryLoadSubgraphStatus =
  | "FOUNDRY_LOAD_SUBGRAPH_STATUS_UNSPECIFIED"
  | "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY"
  | "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL"
  | "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED"
  | "FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING";

/** v1FoundryLoadSubgraph: one subgraph of the current load. */
export type FoundryLoadSubgraph = {
  name: string;
  status?: FoundryLoadSubgraphStatus;
  // The covering job (for RELOADING, the live one), and its kind.
  jobId?: string;
  jobKind?: Extract<JobKind, "load" | "apply" | "reload">;
  // READY and PARTIAL: when the covering job ended.
  loadedAt?: string | null;
  // FAILED only: the covering job's error, for the customer.
  error?: string;
  // The connector tables its mappings read, and how many of them have a
  // newer snapshot than the load holds.
  tables?: number;
  tablesBehind?: number;
  // Its routes' documents the load waits for: never read, or owed a read
  // again by a remap.
  documentsWaiting?: number;
  // The other subgraphs whose mappings read one of its tables: a reload of
  // it diffs their streams of those too.
  sharedWith?: string[];
  // Why it can't be reloaded now, in words; unset when it can.
  blocked?: string;
  // (uint64) Rows the covering job's Ingest left waiting for entities
  // another subgraph removed; "0" or unset for none.
  unsettled?: string;
  // FAILED after the reload may have written: the full load Helix queued
  // in its place (its status is the loads list's).
  refreshLoadId?: string;
};

/**
 * The rows a load left out, whole or in part (`count`, uint64), by the table
 * mapping they are of, the most first: a key another row has, a value that
 * doesn't fit its property, a lookup that finds nothing. `examples` say why
 * for at most 3 of a mapping's, each naming its row, quoted from the tables:
 * none for a caller who can't query the ontology's database.
 */
export type FoundryLoadRowsLeftOut = {
  count?: string;
  mappings?: { mapping?: string; count?: string; examples?: string[] }[];
};

/**
 * v1FoundryLoadUnread: a load's documents the model failed. None of their
 * names or facts are in the load, so it is never complete with them: a
 * ready or partial load reads "ready, N documents not read (reason)".
 */
export type FoundryLoadUnread = {
  // How many: those the model failed, and once no job writes the load,
  // those no job reached.
  documents?: number;
  // The model failure class most of them failed with; unset when unknown.
  modelFailure?: string;
  // A few words for why: "provider quota", "provider busy", ...
  reason?: string;
  // When Helix reads them again on its own; unset when the next job into
  // the load or a new load reads them.
  rereadAt?: string | null;
};

/**
 * v1FoundryLoadDocumentSet: what a load made of one document set's
 * documents (its uploaded text documents and PDFs that joined the load).
 * `documents` is read + duplicate + failed + notRead + waiting.
 */
export type FoundryLoadDocumentSet = {
  setId?: string;
  // An extraction route of the load's version reads the set: what the
  // version routes, not what came of it (`read` says that). Unset (false):
  // the load stores its documents, which stay searchable, and no model
  // reads them, so they add nothing to the graph.
  routed?: boolean;
  documents?: number;
  // Those a model read for the names and facts they hold.
  read?: number;
  duplicate?: number;
  failed?: number;
  // Those no route of the load's version reads (out_of_scope).
  notRead?: number;
  // Those the load has not extracted yet.
  waiting?: number;
  // (int64) Its documents' fact writes: a fact counts once for each
  // document that created it or added evidence to it.
  facts?: string;
  // (int64) Its documents' values written: property values each stated
  // that were written as evidence, a value counting once for each document.
  attributes?: string;
  // (int64) The reviews its documents left when the load last wrote each,
  // of every kind. Not the open reviews: one settled since stays counted
  // until the load writes the decision, and a disputed value's once chosen.
  reviews?: string;
  // (int64) The names matched to no one record (none, several, or
  // identifiers that disagree). Nearly every one left a review too.
  unresolved?: string;
};

/**
 * v1WfeServiceCreateFoundryLoadBody: POST .../loads, for an agent draft whose
 * status is done. FAILED_PRECONDITION while a load or extract is live; a live
 * delete gives way. The same `clientToken` returns the same load.
 *
 * `staged`: written beside the current load and never made current by its
 * end; :set-current promotes it, DELETE (or :cancel while it is written)
 * discards it. FAILED_PRECONDITION without a current load, or while another
 * staged load is writing, ready or partial. The same `clientToken` with
 * `staged` set differently is INVALID_ARGUMENT while the load shows it.
 */
export type CreateLoadRequest = {
  versionId: string;
  clientToken: string;
  staged?: boolean;
};

/**
 * FoundryServiceRetryFoundryLoadBody: POST .../loads/{id}:retry. Continues a
 * load that stopped (`continuable`), in the same load: what it wrote stays,
 * and a new job, with a budget of its own, writes the rest. A failed load
 * reads the synced tables it started from and becomes current as any load
 * does; a partial one reads the documents its budget left. The same
 * `clientToken` returns the same load. FAILED_PRECONDITION says why a load
 * can't be continued, and while a load or extract is live.
 */
export type RetryLoadRequest = { clientToken: string };

/**
 * FoundryServiceReloadFoundryLoadBody: POST .../loads/{id}:reload, on the
 * ontology's current load (behind foundry.ontology.split_subgraphs). Queues
 * a reload job that brings the tables 1 to 16 distinct subgraphs' mappings
 * read up to their newest snapshots in place, every other table as the load
 * holds it, then reads the documents the load waits for. `versionId`, the
 * ontology's current version (its `remapVersionId`), also moves the load in
 * place to it (a remap, behind foundry.graph.remap_in_place); unset, or the
 * load's own, reloads at the load's version. It answers the load. The same
 * `clientToken` (1 to 64 characters) with the same load, selection and
 * version returns the same reload; with anything else, or used by another
 * kind of job, INVALID_ARGUMENT. FAILED_PRECONDITION, in words for the
 * person: the flag off, a load that isn't current or isn't ready or
 * partial, a live job, a version that can't be reloaded, a table never
 * synced, a snapshot the load doesn't hold, the month spent.
 * INVALID_ARGUMENT for a selection of no subgraphs, more than 16, one named
 * twice, or one the version doesn't declare.
 */
export type ReloadFoundryLoadRequest = {
  subgraphs: string[];
  versionId?: string;
  clientToken: string;
};

/**
 * helixwfev1FoundryLoadResponse: create, get, :set-current (ready or partial
 * loads only), :cancel (below) and delete (not the current load, nor one
 * being written: then FAILED_PRECONDITION). Deleting a load also deletes the
 * edges anyone added to its nodes.
 */
export type LoadResponse = { load: FoundryLoad };

/**
 * FoundryServiceCancelFoundryLoadBody: POST .../loads/{id}:cancel, `{}`. Stops
 * a load a job is writing (queued or writing) and deletes what it wrote in
 * the background: it answers the load `deleting`, which never becomes
 * current. The current load and version stay as they are. Cancelling it
 * again while it is deleting answers the same; the current load, a load no
 * job is writing, or one deleted after its job ended is FAILED_PRECONDITION.
 */
export type CancelLoadResponse = LoadResponse;

/** helixwfev1ListFoundryLoadsResponse: newest first, every load not deleted yet. */
export type ListLoadsResponse = { loads?: FoundryLoad[] };

/**
 * v1WfeServiceReadFoundryGraphBody: POST .../loads/{loadId}:read. The
 * ontology agent's reads as JSON (src/shared/foundry-read.ts): 1 to 20, run
 * with the load's version's rules evaluated as they are read. The WFE
 * refuses malformed reads (INVALID_ARGUMENT), a load of another ontology or
 * one deleted (NOT_FOUND), one being deleted (FAILED_PRECONDITION), and more
 * reads at once than the workspace may run (RESOURCE_EXHAUSTED).
 */
export type ReadFoundryGraphRequest = {
  readsJson: string;
  // The day to read as of, YYYY-MM-DD, not after today (UTC); missing for
  // now (contract 4.28.0). Every read but view and evidence then fails
  // `current_only`, and evidence leaves out quotes of documents dated after
  // it and flags an undated document's quote `undated`.
  validAt?: string;
};

/** helixwfev1ReadFoundryGraphResponse: the engine's ReadResult as JSON. */
export type ReadFoundryGraphResponse = { resultJson?: string };

// ---------------------------------------------------------------- Ontology: questions
// Routes under .../ontologies/{ontologyId}/questions...: a question about
// one load, answered by the ontology agent's read-only query agent (the
// engine's `Ask` RPC) in the backend's foundry-ask-worker. A question
// is queued, claimed with its cap reserved once the workspace runs fewer
// questions than it may and the month can hold it, and streams events the
// page polls by `afterSeq`; its result is the engine's JSON as stored.
// Questions of one thread share `threadId` (the first question's id), and
// the worker sends the thread's last five answers as history. On a version
// with subgraphs, a question sent no `scope` reads where its thread last
// did (the worker resolves it at each attempt; ask-model.ts threadScope
// mirrors it), and every question reads them all while choosing them is off.

/** v1FoundryQuestion.status: the backend's lifecycle, not the engine's result status. */
export type QuestionStatus =
  | "queued"
  | "running"
  | "answered"
  | "cannot_answer"
  | "failed"
  | "cancelled";

/**
 * v1FoundryQuestionScope: where a question of a version with subgraphs
 * reads, one of three. `auto`: the Analyst routes, opening the subgraphs the
 * question needs and widening on a miss. `pick`: only these subgraphs (and
 * those they use), 1 to 16 of the version's, each once. `all`: every
 * subgraph. A version without subgraphs reads everything whatever is sent.
 */
export type FoundryQuestionScope =
  | { auto: Record<string, never> }
  | { pick: { subgraphs: string[] } }
  | { all: Record<string, never> };

/** v1FoundryQuestion */
export type FoundryQuestion = {
  id: string;
  loadId?: string;
  // The load's version, whose definition the agent was given.
  versionId?: string;
  // The first question's id; a new thread's first question is its own.
  threadId?: string;
  question?: string;
  // What "Ask about this" asked about: an EntityRef as JSON, empty for none.
  focusJson?: string;
  // The day it is answered as of, YYYY-MM-DD; missing for when it was asked.
  validAt?: string;
  status?: QuestionStatus;
  // The engine's AskResult JSON (snake_case): set once answered or
  // cannot_answer, and for a failed question whose agent sent one.
  resultJson?: string;
  // Why it failed, or on a queued one why it waits: to be retried, or,
  // starting "waiting: ", the workspace limit that holds it back. For the
  // user (lowercase, no period). Unset while an attempt claimed from the
  // queue runs.
  error?: string;
  // Attempts claimed so far: a queued question with attempts above 0 is
  // waiting to be retried, and `error` says why (unless it starts
  // "waiting: ", a limit holding it back); so is one with an `error`
  // and attempts 0, whose attempt was given back: its worker stopped, or the
  // agent was too busy, before the agent began. Every other attempt is
  // counted, so each attempt that is charged is.
  attempts?: number;
  // int64 millionths of a dollar: what its attempts were charged (an attempt
  // that began and stopped before its result its cap, since what it spent is
  // unknown, so this can be more than the result's usage), and what a
  // running question holds back of the month's budget (its cap).
  usdMicros?: string;
  reservedMicros?: string;
  // The seq of its newest event; 0 (left out) before any.
  lastSeq?: number;
  askedByUserId?: string;
  createdAt?: string | null;
  startedAt?: string | null;
  finishedAt?: string | null;
  // The signed-in person's own rating of its answer; missing until they rate
  // it.
  myRating?: QuestionRating | null;
  // The scope it was asked with, as sent; missing when none was, so it read
  // where its thread did. Where it read is its result's `scope`.
  scope?: FoundryQuestionScope | null;
};

/**
 * v1FoundryQuestionRating: one person's grade of an answer, 1 (poor) to 5
 * (excellent), with an optional note. RateFoundryQuestion (`:rate`, with
 * `{rating, note}`) sets the caller's, replacing the one before, on an
 * answered or cannot_answer question.
 */
export type QuestionRating = {
  rating?: number;
  note?: string;
  ratedAt?: string | null;
};

/** RateFoundryQuestion's body: 1 to 5, and a note of at most 2,000 characters. */
export type RateQuestionRequest = { rating: number; note?: string };

/**
 * v1FoundryQuestionBudget: what bounds the workspace's questions: its month's
 * budget (separate from loads'), where it has one, and the caps every
 * question runs under. Ask is refused once what the month spent plus a
 * question's cap passes the budget; a queued question waits while running
 * questions' reservations leave too little. `unmetered`: no month's budget
 * binds its questions (the deployment sets none, as a self-hosted install
 * doesn't, or they run on a model priced free), so the page names no month's
 * dollars.
 */
export type QuestionBudget = {
  unmetered?: boolean;
  // int64 millionths of a dollar, this calendar month (UTC). 0 on a metered
  // budget: nothing may be spent, or the caller is a grantee with no budget of
  // its own and the workspace's month binds, which it isn't told.
  monthlyUsdMicros?: string;
  spentUsdMicros?: string;
  reservedUsdMicros?: string;
  // Per question.
  questionUsdMicros?: string;
  maxSteps?: number;
  maxWallSecs?: number;
  // Per workspace; hourlyLimit is unset where questions an hour aren't limited.
  concurrentLimit?: number;
  hourlyLimit?: number;
};

/**
 * v1WfeServiceAskFoundryQuestionBody: POST .../questions. A question is at
 * most 4,000 characters, `focusJson` an EntityRef as JSON of at most 4 KiB,
 * and `clientToken` at most 64 characters (INVALID_ARGUMENT otherwise; also
 * for a token used for another question). FAILED_PRECONDITION for a load
 * that isn't ready or partial, or once the workspace has spent this month's
 * questions budget; RESOURCE_EXHAUSTED past its questions an hour. Each
 * refusal's message is written for the user. The same `clientToken` returns
 * the question it queued.
 */
export type AskQuestionRequest = {
  // Empty asks the current load.
  loadId?: string;
  // The first question of the thread to continue; empty starts one.
  threadId?: string;
  question: string;
  focusJson?: string;
  clientToken: string;
  // The day to answer as of, YYYY-MM-DD, not after today (UTC); missing
  // for now. Entities are read as they were then and documents dated after
  // it left out; reads that can only show the load now aren't offered.
  // INVALID_ARGUMENT for a day that isn't one, is later, or isn't its thread's;
  // FAILED_PRECONDITION for anyone who reads the load through grants.
  validAt?: string;
  // Where it reads, on a version with subgraphs. Missing keeps the thread's
  // (a new thread routes); a sent `auto` starts routing afresh. A pick names
  // subgraphs of the asked load's version: FAILED_PRECONDITION where
  // choosing them is off (FoundryOntology.subgraphScopes), INVALID_ARGUMENT
  // on a version without subgraphs, for a name it lacks, and from one who
  // reads part of the load through grants.
  scope?: FoundryQuestionScope;
};

/**
 * helixwfev1FoundryQuestionResponse: ask, get and :cancel. Cancel ends a
 * queued or running question (a running one is charged what it reserved);
 * one that ended otherwise is FAILED_PRECONDITION.
 */
export type QuestionResponse = { question: FoundryQuestion };

/**
 * helixwfev1ListFoundryQuestionsResponse: GET .../questions?threadId&pageToken,
 * newest first, 50 a page, with the workspace's budget this month.
 */
export type ListQuestionsResponse = {
  questions?: FoundryQuestion[];
  nextPageToken?: string;
  budget?: QuestionBudget | null;
};

/** v1FoundryQuestionEvent: one stored event; `eventJson` is an AskEvent. */
export type QuestionEvent = {
  seq: number;
  eventJson: string;
  createdAt?: string | null;
};

/**
 * helixwfev1ListFoundryQuestionEventsResponse: GET
 * .../questions/{id}/events?afterSeq, up to 200 in seq order, with the
 * question's status read first: once it is neither queued nor running and
 * the events reach `lastSeq`, none follows. A retried question's events go
 * on from its last attempt's, from a new `started`.
 */
export type ListQuestionEventsResponse = {
  events?: QuestionEvent[];
  status?: QuestionStatus;
  lastSeq?: number;
};

// The engine's Ask JSON (contract/ontology_agent/ask_event.json and
// ask_result.json), stored as written: snake_case.
// Every value is model or document text: the page parses it without trust.
// The mock emits exactly these shapes, checked against the schemas.

/** A `where` condition; values are typed by the prop, plus "today±Nd". */
export type QueryWhere = {
  prop: string;
  op:
    | "="
    | "!="
    | "<"
    | "<="
    | ">"
    | ">="
    | "contains"
    | "starts_with"
    | "is_null"
    | "not_null";
  value?: unknown;
};

/**
 * A number computed from two props of one entity (contract 4.26.0): days
 * from one date or datetime to another, a difference, or a ratio. An entity
 * missing either prop (or dividing by zero) has none.
 */
export type QueryExpr =
  | { days_between: [string, string] }
  | { diff: [string, string] }
  | { ratio: [string, string] };

/**
 * A calendar period a date or datetime groups by (contract 4.38.0), named as
 * its groups' values are: "2026-03-14", "2026-W11", "2026-03", "2026-Q1",
 * "2026". A date coarser than the bucket keeps its own period. Or, cyclic
 * (contract 4.46.0), whatever the date: a datetime's hour of day ("00:00" to
 * "23:00"; a date has none) or a date's or datetime's day of week ("Mon" to
 * "Sun"; a date to the month or year has none), every group kept in that
 * order. UTC unless a `time_zone` says otherwise (QueryPeriods).
 */
export type QueryBucket =
  | "day"
  | "week"
  | "month"
  | "quarter"
  | "year"
  | "hour_of_day"
  | "day_of_week";

/**
 * What a `group_count` or a `group_by` groups a date or datetime by: no
 * bucket (its values), or a bucket read in an IANA `time_zone`
 * ("Europe/Berlin"; UTC when left out), never a zone without a bucket
 * (contract 4.46.0). A date is its own day in any zone; `where` and `today`
 * stay UTC.
 */
export type QueryPeriods =
  | { bucket?: never; time_zone?: never }
  | { bucket: QueryBucket; time_zone?: string };

/**
 * What a column, an order or an aggregate reads of each entity: one prop,
 * or a number computed from two (`expr`); never both.
 */
export type QueryMeasure =
  | { prop: string; expr?: never }
  | { expr: QueryExpr; prop?: never };

/**
 * A typed ontology query (extraction::query::typed): the `query` tool's
 * input as the model wrote it (defaults left out), a query read, and a
 * result's `queries` (every field written, entity ids resolved).
 */
export type OntologyQuery = {
  start: {
    type: string;
    where?: QueryWhere[];
    ids?: string[] | null;
    // Keys' plain values (contract 4.27.0): the value alone for a key of one
    // property, or an object of each key property's value.
    keys?: (string | number | Record<string, string | number>)[] | null;
    text?: string | null;
    // Which of `text`'s matches it starts from (contract 4.39.0): only the
    // best tier there is (exact, else prefix, else shared words), or every
    // one, as when left out.
    text_match?: "best" | "any";
  };
  steps?: {
    via: string;
    dir: "out" | "in";
    to: string;
    where?: QueryWhere[];
  }[];
  // `at` is a position: 0 the start, n the n-th step's end.
  filters?: ({ at: number } & (
    | { holds: string }
    | { not_holds: string }
    | { violates: string }
  ))[];
  return:
    | {
        rows: {
          // A prop (or `name`) of the entity at `at`, or a number computed
          // from two of its props; the entity if neither.
          columns: { at: number; prop?: string | null; expr?: QueryExpr }[];
          order_by?: ({ at: number; desc?: boolean } & QueryMeasure) | null;
          limit?: number;
          // Rows, in order, to pass over first; at most 10,000.
          offset?: number;
        };
      }
    // The last position when `distinct_at` is null or left out.
    | { count: { distinct_at?: number | null } }
    // `bucket` (contract 4.38.0) groups a date or datetime by its calendar
    // period, in UTC: groups are then period labels in time order.
    | {
        group_count: {
          at: number;
          prop: string;
          limit?: number;
        } & QueryPeriods;
      }
    | {
        aggregate: {
          fn: "sum" | "avg" | "min" | "max";
          at: number;
          group_by?: ({ at: number; prop: string } & QueryPeriods) | null;
          limit?: number;
        } & QueryMeasure;
      };
};

/**
 * One event of an Ask stream (ask_event.json), `started` first and
 * `finished` last. A call's `tool_result` has `evidence_id` for a read
 * recorded as evidence, `error` for a call that failed or was refused, and
 * neither for the `answer` or `cannot_answer` call that ended the question.
 * The engine's `spent` events (contract 4.52.0) are the worker's alone: none
 * is stored, so none is served.
 */
export type AskEvent =
  // `provider` is the kind that serves `model` (contract 4.0.0); an engine
  // before it named none.
  | { event: "started"; model: string; provider?: AgentProviderKind }
  | { event: "tool_call"; call_id: string; tool: string; input: unknown }
  | ({ event: "tool_result"; call_id: string; summary: string } & (
      | { evidence_id: string; error?: never }
      | { error: string; evidence_id?: never }
      | { evidence_id?: never; error?: never }
    ))
  | { event: "finished" };

/** An answer's block: plain text with [cN] markers, no links, images or HTML. */
export type AskBlock = { para: string } | { list: string[] };

/**
 * What a recorded version is of: an entity, one of its props, a stated fact,
 * or a violation record (open or not), by its constraint and key.
 */
export type VersionOf =
  | { entity: EntityRef }
  | { prop: { entity: EntityRef; prop: string } }
  | { fact: { link: string; subject: EntityRef; object: EntityRef } }
  | { record: { constraint: string; key: string } };

/** What a citation points at; quote offsets are UTF-8 bytes into a section. */
export type CitationTarget =
  | { entity: EntityRef }
  | { fact: { link: string; subject: EntityRef; object: EntityRef } }
  | { derived: { pred: string; args: EntityRef[] } }
  // row_key is empty for a People enrichment row (`foundry_enrichment`,
  // contract 3.12.0), whose key is the provider's profile id, and only then.
  | { row: { source: string; mapping: string; row_key: string } }
  | { quote: { doc_id: string; section: number; start: number; end: number } }
  // A stored violation record, by its constraint and key.
  | { violation: { constraint: string; key: string } }
  // A tool result as a whole, such as a count.
  | { result: { evidence_id: string } }
  // A past state the load recorded: its transaction (an opaque ULID), when
  // it committed (RFC 3339), and what it is a state of.
  | {
      version: {
        tx: string;
        at: string;
        of: VersionOf;
        // When the state held in the world (contract 4.7.0), distinct from
        // at: from `from` until `to`. `day` is a source's day with no time
        // of day, whose `from` is the next midnight UTC.
        valid?: { from: string; to?: string; day?: string };
      };
    };

/** A citation: its marker ("c1" for [c1]), the tool result it came from, and its target. */
export type AskCitation = {
  marker: string;
  evidence_id: string;
  target: CitationTarget;
};

/**
 * A query's output as a question records it (ask_result.json RecordedOutput:
 * the Read call's query answer, by `kind`), before the engine cut it for
 * the model: at most 200 rows or 100 groups, every string at most 1,000
 * characters, and `cut` saying what the question's 512 KiB bound left out
 * ("12 rows left out"). A row's cell is the entity at a column without a
 * prop (`{type, id, name}`) or the prop's value, null when absent; a value
 * a document gave is `{"untrusted": text}`. Every group's value but null is
 * `{"untrusted": text}` too, a number's as JSON writes it, whatever gave
 * it: a group is many entities'. Every value is data, shown only as text.
 */
export type QueryOutput = (
  | {
      kind: "rows";
      rows: { cells: unknown[]; edges: unknown[] }[];
      // How many distinct rows there are in all.
      total: number;
    }
  | { kind: "count"; count: number }
  | {
      kind: "group_count";
      // Most first, then by value, the entities without one last (`null`);
      // by a `bucket`, in time order, absent last.
      groups: { value: unknown; count: number }[];
      total_groups: number;
    }
  // `value` is null for a mean, least or greatest of no values, and a
  // string for the least or greatest of a date or datetime (contract
  // 4.38.0), the time as written: a date at its precision, a datetime in
  // RFC 3339 UTC. `skipped` (contract 4.26.0) counts the entities a
  // computed measure had no value for; left out when none were.
  | {
      kind: "aggregate";
      value: number | string | null;
      values: number;
      skipped?: number;
    }
  | {
      kind: "grouped_aggregate";
      // Greatest first, then by value, the entities without one last; by a
      // `bucket`, in time order, absent last. `aggregate` is as an
      // aggregate's `value`.
      groups: {
        value: unknown;
        aggregate: number | string | null;
        values: number;
        skipped?: number;
      }[];
      total_groups: number;
    }
) & { cut?: string | null };

/** How a visual asks to be shown: a hint, a table when the output doesn't suit it. */
export type VisualKind = "table" | "bar" | "line" | "figure";

/**
 * A query result an answer shows as a table or chart (ask_result.json
 * Visual): the result's evidence id (one visual per result), the block it
 * follows (`after`, from 0; after the last when left out), how to show it
 * (left out: as its output's shape suits) and a plain-text title of at most
 * 80 characters. What it shows is the query's recorded output, never text
 * the model wrote.
 */
export type AskVisual = {
  evidence_id: string;
  after?: number | null;
  kind?: VisualKind | null;
  title?: string | null;
};

/**
 * Why a question failed (ask_result.json Failure). A model call that failed
 * for good says how, as AgentModelFailure does, prefixed `model_` (contract
 * 4.0.0); one the provider was unavailable for is `model_failed`.
 */
export type AskFailure =
  | "model_failed"
  | "model_refused"
  | "model_auth"
  | "model_permission"
  | "model_not_found"
  | "model_rate_limited"
  | "model_quota"
  | "model_unsupported"
  | "model_truncated"
  | "model_malformed"
  | "model_timeout"
  | "model_changed"
  | "model_private_host"
  | "no_answer"
  | "load_unknown"
  | "load_mismatch"
  | "store_failed";

/** What a question spent: tokens by kind, and US dollars. */
export type AskUsage = {
  input: number;
  cache_read: number;
  cache_write: number;
  output: number;
  usd: number;
};

/**
 * The cap that ended a budget_exhausted question (contract 4.41.0): its
 * spend (`max_usd`), its steps (`max_steps`), its wall time
 * (`max_wall_secs`) or the model's context window. Of caps reached at once
 * the engine names the wall time, then the spend, then the steps.
 */
export type AskLimit = "spend" | "steps" | "wall_time" | "context";

/**
 * Contract 4.7.0's classification of why a question cannot be answered;
 * `not_opened` (4.48.0): not found in what it read, only of a version with
 * subgraphs asked to route or to read only some.
 */
export type CannotAnswerKind =
  | "uncovered"
  | "after_as_of"
  | "undeclared_relation"
  | "undeclared_property"
  | "absent"
  | "not_opened";

/**
 * Why a routed question opened a subgraph (ask_result.json RouteBy): every
 * other subgraph uses it (`base`), the request's start hints named it, it
 * holds the focused entity's type, the question's own words or an id it
 * gives name it, so the engine opened it before the first step
 * (`question`), the model opened it from the index (`route`), or after a
 * search of every type found something there (`widen`).
 */
export type AskRouteBy =
  | "base"
  | "start"
  | "focus"
  | "question"
  | "route"
  | "widen";
/** Why a question asked to read only some subgraphs read one (PinBy). */
export type AskPinBy = "base" | "pinned";
/** Why a question asked of every subgraph read one (AllBy). */
export type AskAllBy = "base" | "all";

/**
 * Where a question of a version with subgraphs read (ask_result.json
 * ScopeRecord, contract 4.48.0), by the scope it was asked with: what it
 * opened and why, each mode's reasons its own, and what it never opened.
 * `opened` lists the base first, by name, then the rest in the order they
 * were opened; `unopened` is in name order; together they are every
 * subgraph the asker reads, each once. `ignored`: start hints that named no
 * subgraph the asker reads, as written.
 */
export type AskScopeRecord =
  | {
      mode: "route";
      opened: { subgraph: string; by: AskRouteBy }[];
      unopened: string[];
      ignored: string[];
    }
  | {
      mode: "only";
      opened: { subgraph: string; by: AskPinBy }[];
      unopened: string[];
    }
  | { mode: "all"; opened: { subgraph: string; by: AskAllBy }[] };

/**
 * The end of an Ask (ask_result.json), by `status`: an answer with its
 * citations; why the ontology can't answer and what it lacks (`gap`); a
 * cap reached first; or a failure's reason. Every query it ran and what it
 * spent come with each.
 */
export type AskResult = (
  | {
      status: "answered";
      // At most 4 visuals (contract 3.11.0); none before it.
      answer: { blocks: AskBlock[]; visuals?: AskVisual[] };
      citations: AskCitation[];
    }
  | {
      status: "cannot_answer";
      reason: string;
      gap: string;
      kind?: CannotAnswerKind;
    }
  | {
      status: "budget_exhausted";
      // Absent in a result stored before contract 4.41.0.
      limit?: AskLimit;
    }
  | { status: "failed"; reason: AskFailure }
) & {
  // Every query it ran, by the evidence id of its result, with its output
  // (contract 3.11.0) unless the 512 KiB bound dropped it. Question lists
  // leave outputs out: GET of one question carries them.
  queries: {
    evidence_id: string;
    query: OntologyQuery;
    output?: QueryOutput | null;
  }[];
  usage: AskUsage;
  // Where it read, on every outcome of a question of a version with
  // subgraphs (contract 4.48.0); missing for a version without them and
  // from an earlier contract.
  scope?: AskScopeRecord;
};
export type AskResultStatus = AskResult["status"];

// ---------------------------------------------------------------- Agent
// Routes under /v1/workspaces/{workspaceId}/foundry/agent/...: the
// Assistant, a conversation with a model over Foundry's own tools that acts
// as its person (backend/agent). Threads are private to their user: another
// user's thread, turn or action answers NOT_FOUND. A person's message queues
// a turn the foundry-agent-worker runs; its events are polled by `afterSeq`,
// as a question's are. What would change the workspace the model only
// prepares: an action its person runs (Execute, with the payload's hash they
// were shown), dismisses, or refreshes once its confirmation expired. A run
// action queues a continuation turn (kind action_result) the agent goes on
// from. Grantees are denied every route; a caller that isn't a person signed
// in is PERMISSION_DENIED. Refusals carry an ErrorInfo reason
// (AGENT_REFUSALS); the user's hourly messages are RESOURCE_EXHAUSTED.

/**
 * v1FoundryAgentTurn.status. held: a message sent while the thread had a
 * live turn (or a running action), waiting its turn; the oldest becomes
 * queued once the thread is free. A held turn can be edited (:edit) or
 * removed (:cancel); at most 5 wait in a thread (FOUNDRY_AGENT_QUEUE_FULL).
 */
export type FoundryAgentTurnStatus =
  | "held"
  | "queued"
  | "running"
  | "done"
  | "failed"
  | "cancelled";

/** v1FoundryAgentAction.status, as read: a prepared action past its expiry reads expired, one executing for over 2 minutes unknown. */
export type AgentActionStatus =
  | "prepared"
  | "executing"
  | "succeeded"
  | "failed"
  | "unknown"
  | "expired"
  | "dismissed";

/** v1FoundryAgentPageContext: what the person was looking at, ids only. */
export type AgentPageContext = {
  ontologyId?: string;
  loadId?: string;
  // The dashboard open, if any.
  dashboardId?: string;
  // The person is on the page that starts a new automation.
  newAutomation?: boolean;
  // The IANA time zone the person's browser names (America/New_York): the
  // Assistant's default for a schedule. One the WFE can't read is dropped.
  timeZone?: string;
  // The review card open in the review walk (64 lowercase hex), of
  // ontologyId's current load: Founder reads its review.
  reviewCardId?: string;
};

/**
 * Who runs a thread's turns: Foundry's own worker on the workspace's model
 * (api), or a helper on a local install's owner's computer driving the
 * Claude Code or Codex CLI they signed in to, on their subscription, at no
 * cost to the workspace. A thread keeps the runtime it started with.
 */
export type AgentRuntime = "api" | "claude_code" | "codex";

/**
 * v1FoundryAgentSurface: where a turn's person reads it: Foundry's site
 * (UNSPECIFIED, also when missing) or a Slack thread, through Helix
 * Foundry's Slack app. A Slack-born thread is deleted 30 days after its
 * last activity.
 */
export type FoundryAgentSurface =
  | "FOUNDRY_AGENT_SURFACE_UNSPECIFIED"
  | "FOUNDRY_AGENT_SURFACE_SLACK";

/** v1FoundryAgentThread */
export type FoundryAgentThread = {
  id: string;
  // A short title a small model writes once the first turn ends; until
  // then (or when no model can), the first message's start.
  title?: string;
  runtime?: AgentRuntime;
  createdAt?: string | null;
  // Its last activity: a turn sent, or a turn ending.
  updatedAt?: string | null;
  // A turn of it is queued or running (held ones don't count).
  live?: boolean;
  // Where it was started: its first turn's surface.
  surface?: FoundryAgentSurface;
  // Its person pinned it (when): pinned threads list first, newest pin
  // first, and never settle.
  pinnedAt?: string | null;
  // The person's group it is in (FoundryAgentThreadGroup.id); unset: none.
  groupId?: string;
  // How its person last marked it: SETTLED, or KEPT once taken back out of
  // Settled (unset: never marked). Whether it reads settled is the site's
  // to work out from this, updatedAt and the auto-settle setting.
  settleMark?: "FOUNDRY_THREAD_SETTLE_SETTLED" | "FOUNDRY_THREAD_SETTLE_KEPT";
  settleMarkedAt?: string | null;
  // When Foundry deletes it: set only on a thread that read its person's
  // Gmail, which reads nothing but their mail from then on.
  deletesAt?: string | null;
};

/**
 * v1FoundryThreadSettle: a settle mark to set. SETTLED: settled until the
 * thread changes after it; KEPT: out of Settled, its idle clock starting
 * again; UNSPECIFIED clears the mark.
 */
export type FoundryThreadSettle =
  | "FOUNDRY_THREAD_SETTLE_UNSPECIFIED"
  | "FOUNDRY_THREAD_SETTLE_SETTLED"
  | "FOUNDRY_THREAD_SETTLE_KEPT";

/**
 * v1FoundryThreadAutoSettle: how long a thread that isn't working stays
 * unchanged before it reads settled, per user and workspace. UNSPECIFIED
 * (never set) is a day.
 */
export type FoundryThreadAutoSettle =
  | "FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED"
  | "FOUNDRY_THREAD_AUTO_SETTLE_OFF"
  | "FOUNDRY_THREAD_AUTO_SETTLE_HOUR"
  | "FOUNDRY_THREAD_AUTO_SETTLE_DAY"
  | "FOUNDRY_THREAD_AUTO_SETTLE_THREE_DAYS"
  | "FOUNDRY_THREAD_AUTO_SETTLE_WEEK";

/** v1FoundryAgentThreadGroup: a person's named group of their threads. */
export type FoundryAgentThreadGroup = {
  id: string;
  name: string;
  createdAt?: string | null;
};

/** v1FoundryAgentTurn */
export type FoundryAgentTurn = {
  id: string;
  threadId?: string;
  // automation: an automation's Assistant step, in its run's thread (a
  // thread of the run's owner's, out of their list of threads); answers:
  // the person's answers to the questions the turn before asked.
  kind?: "message" | "action_result" | "answers" | "automation";
  // The person's text; empty for any turn but a message.
  text?: string;
  // The action an action_result turn goes on from.
  actionId?: string;
  pageContext?: AgentPageContext | null;
  status?: FoundryAgentTurnStatus;
  error?: string;
  // int64 millionths of a dollar.
  usdMicros?: string;
  steps?: number;
  lastSeq?: number;
  // A queued turn with attempts above 0 is retrying.
  attempts?: number;
  createdAt?: string | null;
  startedAt?: string | null;
  finishedAt?: string | null;
  // What the turn asked its person (helix_foundry_ask_person), which it
  // ended waiting on; unset when it asked nothing. Answerable (send with
  // answers) while it is the thread's newest turn and done.
  asked?: FoundryAgentAsked | null;
  // An answers turn's: the turn it answers, and the person's answers.
  answers?: FoundryAgentAnswers | null;
  // Where its person reads it; a continuation (an action's result, answers)
  // keeps its turn's.
  surface?: FoundryAgentSurface;
  // The model its person picked (FoundryAgentModel.id); missing for none:
  // the setting's ask model, or the helper's default. An action's result
  // keeps its action's turn's; the thread's newest turn's pick is the
  // composer's next.
  model?: string;
  // The effort its person picked; missing or UNSPECIFIED for none.
  effort?: FoundryAgentEffort;
};

/**
 * v1FoundryAgentEffort: how hard a turn's model reasons, as its person
 * picked it. UNSPECIFIED (also when missing) is the model's default:
 * Foundry's worker runs Claude without thinking or, by the model, at low
 * (Sonnet 5.5, Opus 5 and those that always think), and the OpenAI wires at
 * low; a helper, its CLI's default.
 */
export type FoundryAgentEffort =
  | "FOUNDRY_AGENT_EFFORT_UNSPECIFIED"
  | "FOUNDRY_AGENT_EFFORT_LOW"
  | "FOUNDRY_AGENT_EFFORT_MEDIUM"
  | "FOUNDRY_AGENT_EFFORT_HIGH";

/**
 * v1FoundryAgentModel: a model a Founder turn may run on, and the efforts
 * it may run at: Foundry's worker's on the workspace's AI setting
 * (FoundryAi.agentModels), or a helper's CLI's on its subscription
 * (FoundryAgentHostAccount.models).
 */
export type FoundryAgentModel = {
  // What SendAgentMessageRequest.model names: the provider's model name, or
  // the CLI's.
  id: string;
  // How to show it: the id for Foundry's worker, the CLI's display name for
  // a helper's.
  label?: string;
  // Low to high; missing or empty when it takes no pick.
  efforts?: FoundryAgentEffort[];
  // The model a turn runs on with no pick; at most one of a list.
  default?: boolean;
  // The provider Foundry's worker runs it on: the setting's kind, or that of
  // a provider beside the deployment's default (Helix's OpenAI beside its
  // Claude). Missing for a helper's.
  kind?: FoundryAiKind;
};

/**
 * v1FoundryAgentAsked: what a turn asked its person: 1 to 4 questions of
 * the Assistant's own (ids q1, q2, ...), or a generation's waiting round,
 * relayed as its agent wrote it, under its own ids (`generation` set). Or
 * Google asked them, before it lets their mail be read (`gmail` set, and no
 * questions).
 */
export type FoundryAgentAsked = {
  questions?: AgentQuestion[];
  generation?: FoundryAgentAskedGeneration | null;
  gmail?: FoundryAgentGmailApproval | null;
};
/**
 * v1FoundryAgentGmailApproval: what Google asks a person before it lets
 * Founder read some of their Gmail. Only a thread's own read (GET
 * threads/{id}) fills `asks`, for its person, while they can be answered (a
 * day at most, until the thread goes on): there, none is closed. Every other
 * answer's are always missing.
 */
export type FoundryAgentGmailApproval = {
  asks?: FoundryAgentGmailAsk[];
};
/**
 * v1FoundryAgentGmailAsk: one of Google's questions, about one call of the
 * turn (`id`, its tool_use_id). `message` (Markdown) and `title` are
 * Google's words, holding what someone wrote in an email: untrusted, and
 * never kept or sent on. All of a turn's are answered at once, each with
 * `id` as questionId and one choice's value as its one option.
 */
export type FoundryAgentGmailAsk = {
  id?: string;
  // Google's name for the call: search_threads or get_thread.
  tool?: string;
  message?: string;
  title?: string;
  // Google's, in its order; DENY_ONCE refuses.
  choices?: { value?: string; label?: string }[];
};
/**
 * v1FoundryAgentAskedGeneration: the generation whose round of questions a
 * turn relayed: sending the answers sends them to it, as the person, while
 * it still waits on that round (else FOUNDRY_AGENT_QUESTIONS_CLOSED).
 */
export type FoundryAgentAskedGeneration = {
  ontologyId?: string;
  generationId?: string;
  round?: number;
};
/**
 * v1FoundryAgentAnswers: the person's answers to the questions `turnId`
 * asked, one per question at most; a question left out (only one that isn't
 * blocking) is left to the Assistant. Google's (FoundryAgentGmailApproval)
 * are all answered, and kept nowhere: a turn read back has none, so other
 * choices take a client token of their own.
 */
export type FoundryAgentAnswers = {
  turnId: string;
  answers: AgentQuestionAnswer[];
};

/** v1FoundryAgentAction: what the agent prepared, which only its person runs. */
export type FoundryAgentAction = {
  id: string;
  turnId?: string;
  threadId?: string;
  // As the MCP's prepare names them: create_load, ontology:<workspace>/<ontology>.
  operation?: string;
  target?: string;
  // The canonical payload, and the hash Execute sends back.
  payloadJson?: string;
  payloadHash?: string;
  // The names Foundry resolved: AgentActionDisplay as JSON.
  displayJson?: string;
  // False when the target's ids never appeared in the person's messages or page.
  targetNamedByUser?: boolean;
  status?: AgentActionStatus;
  // The operation's output once it ran (FoundryOperationOutput, untrusted).
  resultJson?: string;
  error?: string;
  expiresAt?: string | null;
  decidedByUserId?: string;
  decidedAt?: string | null;
  createdAt?: string | null;
};

// What a card names (backend/agent display.go), resolved by Foundry from
// the workspace when the action is prepared, never the model's words: one
// shape per operation, read by the action's operation, snake_case. A name
// that couldn't be read (gone since, or never there) is missing, its id kept.

/** One thing of the workspace: its id and its name. */
export type AgentRef = { id: string; name?: string };
/**
 * A connector, with its kind (postgres, stripe, ...); `sample` when it reads
 * the made-up sample company's database.
 */
export type AgentConnectorRef = AgentRef & { kind?: string; sample?: true };
/** An ontology version by its number (v3). */
export type AgentVersionRef = { id: string; number?: number };
/**
 * A kind of what a version defines (the backend's
 * engine.DefinitionKind), in the order lists keep them.
 */
export type DefinitionKind =
  | "type"
  | "prop"
  | "link"
  | "relation"
  | "mapping"
  | "route"
  | "enrichment"
  | "rule"
  | "constraint";
/** One thing a version defines, by name: a property's is "Type.prop". */
export type DefinitionItem = { kind: DefinitionKind; name: string };
/** A load: the version it wrote, its status and when it started. */
export type AgentLoadRef = {
  id: string;
  version: AgentVersionRef;
  status?: string;
  created_at?: string;
};
/** How settle_review settles a review (the MCP's `settle`). */
export type AgentReviewSettle =
  | "resolve"
  | "prop"
  | "release"
  | "stale"
  | "none";
/**
 * A review the current load holds, as helix_foundry_list_reviews gives it
 * (integration.FoundryReviewOutput): its quote, values and statement are a
 * document's words, untrusted.
 */
export type AgentReview = {
  review_key: string;
  reason: string;
  settle: AgentReviewSettle;
  type?: string;
  doc_id?: string;
  quote?: string;
  section?: number;
  start?: number;
  end?: number;
  norm_name?: string;
  candidates?: string[];
  entity_key?: string;
  prop?: string;
  values?: { value: unknown; doc_id?: string; quote?: string }[];
  link?: string;
  // JSON text {subject: {type, name}, object: {type, name}, props}.
  statement?: string;
  statement_hash?: string;
  confidence?: number;
  // The entities it concerns as the load holds them: its candidates, its
  // property's entity.
  entities?: AgentReviewEntity[];
  // Why no approval of a held statement is taken: `two_readings` when
  // another held statement shares its claim and place (a reject is, and
  // rejects every statement there).
  not_approvable?: string;
  // Set for a review of a table row, which no decision settles: its reason
  // starts `row_`. Its values are the source's, untrusted.
  row?: AgentReviewRow;
};
/**
 * What a table row's review says of its row
 * (integration.FoundryReviewRowOutput): its table by the id mappings read it
 * by, its mapping and key, the entity whose arrival or change lets a later
 * load write it, and a fact's link and ends or a property and the value the
 * row gave.
 */
export type AgentReviewRow = {
  kind?: string;
  source_id?: string;
  mapping?: string;
  row_key?: string;
  waits_for?: AgentReviewEntity;
  link?: string;
  subject?: AgentReviewEntity;
  object?: AgentReviewEntity;
  prop?: string;
  value?: unknown;
};
/**
 * An entity a review concerns, by the stored identity its candidates and
 * entity_key name it by (a type without a key's normalized name), with its
 * stored name: untrusted.
 */
export type AgentReviewEntity = { type: string; name?: string } & (
  | { entity_key: string }
  | { norm_name: string }
);
/** A value settle_review sets: exactly one arm. */
export type AgentDecisionValue =
  | { text: string }
  | { integer: string }
  | { number: number }
  | { boolean: boolean };
/** What a settle_review decides (DecisionDisplay): a closed set. */
export type AgentDecision =
  // The name is entity_key; `candidate` false when the review didn't offer it.
  | { kind: "link"; entity_key: string; candidate: boolean }
  | { kind: "not_in_data" }
  | { kind: "set_value"; value: AgentDecisionValue }
  | { kind: "remove_value" }
  | { kind: "approve" }
  | { kind: "reject" };

/** Each operation's display, by operation. */
export type AgentActionDisplays = {
  // Exactly one of database (an existing one) and new_database.
  create_ontology: { name: string } & (
    | { database: AgentRef }
    | {
        new_database: {
          name: string;
          slug: string;
        } & ({ project_id: string } | { new_project: string });
      }
  );
  generate_ontology: {
    ontology: AgentRef;
    goal?: string;
    // every: connectors lists the workspace's, as they are now (API
    // sources only when named in event_sources); none: documents alone.
    connectors_read: "every" | "none" | "chosen";
    connectors: AgentConnectorRef[];
    document_sets: AgentRef[];
    event_sources?: { connector: AgentConnectorRef; mode: string }[];
    // "acme": the sample company's ready-made draft.
    sample?: string;
  };
  // current: the version current now; missing when none is. removes: what
  // current defines and the version doesn't, which new loads stop writing;
  // missing when it lacks nothing or the two can't be compared.
  set_current_version: {
    ontology: AgentRef;
    version: AgentVersionRef;
    current?: AgentVersionRef;
    removes?: DefinitionItem[];
  };
  // staged: written beside the current load, which keeps serving until
  // this one is made current.
  create_load: { ontology: AgentRef; version: AgentVersionRef; staged?: true };
  delete_load: { ontology: AgentRef; load: AgentLoadRef };
  set_current_load: {
    ontology: AgentRef;
    load: AgentLoadRef;
    current?: AgentLoadRef;
  };
  revise_version: {
    ontology: AgentRef;
    version: AgentVersionRef;
    edits: { kind: "put" | "remove"; item_id: string }[];
    dry_run: boolean;
  };
  sync_connector: { connector: AgentConnectorRef };
  add_sample_data: { ontology: AgentRef };
  create_document_set: {
    ontology: AgentRef;
    name: string;
    description?: string;
  };
  // set: as it is named now; a field left out stays, "" clears the description.
  update_document_set: {
    ontology: AgentRef;
    set: AgentRef;
    name?: string;
    description?: string;
  };
  move_document: {
    ontology: AgentRef;
    document: AgentRef;
    from: AgentRef;
    to: AgentRef;
  };
  settle_review: {
    ontology: AgentRef;
    load_id: string;
    review: AgentReview;
    document?: AgentRef;
    decision: AgentDecision;
  };
  // A local install's only. Where the workspace's new threads run after it
  // (runtime) and before (current), and whether a helper that runs runtime
  // is online (always, for api).
  set_assistant_runtime: {
    runtime: AgentRuntime;
    current: AgentRuntime;
    online: boolean;
  };
  // A local install's only: the helper, what it runs, whether it is online.
  revoke_assistant_helper: {
    host: AgentRef;
    runtimes: AgentHelperRuntime[];
    online: boolean;
  };
  // A dashboard's name and description as the Assistant wrote them.
  create_dashboard: {
    name: string;
    description?: string;
    spec: AgentSpecDisplay;
  };
  // What changes; a field missing stays as it is, "" clears the description.
  update_dashboard: {
    dashboard: AgentDashboardRef;
    name?: string;
    description?: string;
    spec?: AgentSpecDisplay;
  };
  delete_dashboard: { dashboard: AgentDashboardRef };
  // pinned: whether it pins the dashboard (else unpins it).
  pin_dashboard: { dashboard: AgentDashboardRef; pinned: boolean };
  // expires_in_days: when the link ends, in days from the publish (0 never);
  // missing keeps a live link's own, and a new link never ends.
  publish_dashboard: { dashboard: AgentDashboardRef; expires_in_days?: number };
  unpublish_dashboard: { dashboard: AgentDashboardRef };
  // Its name as the Assistant wrote it; its steps are the payload's spec.
  create_workflow: { name: string };
  // steps: whether the edit carries steps (the payload's spec), which the
  // person's click approves; without, it approves nothing.
  update_workflow: {
    automation: AgentAutomationRef;
    name?: string;
    steps: boolean;
  };
  pause_workflow: { automation: AgentAutomationRef };
  resume_workflow: { automation: AgentAutomationRef };
  delete_workflow: { automation: AgentAutomationRef };
  run_workflow: { automation: AgentAutomationRef };
};
/** An automation as it was when the action was prepared, with its status. */
export type AgentAutomationRef = AgentRef & { status?: AutomationStatus };
/** A dashboard as it was when the action was prepared. */
export type AgentDashboardRef = AgentRef & { pinned?: true; published?: true };
/**
 * A spec's tiles as a card names them: each tile's title, the ontology
 * whose load it reads, and its visual's kind (missing: as the result suits).
 */
export type AgentSpecDisplay = {
  tiles: { title: string; ontology: AgentRef; visual?: string }[];
};
/** The operations the Assistant may prepare (backend agent.Operations). */
export type AgentOperation = keyof AgentActionDisplays;

// Where a local install's Assistant runs, and its helpers: GET and PATCH
// .../agent/runtime, POST .../agent/host-pairings and
// .../agent/hosts/{id}:revoke. The owner's only (PERMISSION_DENIED
// otherwise); hosted Helix answers FAILED_PRECONDITION, reason
// FOUNDRY_AGENT_HOSTS_LOCAL_ONLY.

/** A runtime a helper runs: a CLI on its owner's subscription. */
export type AgentHelperRuntime = Exclude<AgentRuntime, "api">;

/**
 * v1FoundryAgentHostAccount: what one of a helper's CLIs is signed in to,
 * as the helper last found it.
 */
export type FoundryAgentHostAccount = {
  runtime?: AgentHelperRuntime;
  // signed_in; signed_out (its turns fail until the person signs in); or
  // unknown (the CLI didn't start).
  state?: "signed_in" | "signed_out" | "unknown";
  // The plan as the CLI names it (pro, max, team, plus, ...), only when
  // signed in on a subscription; missing for a CLI signed in some other way,
  // whose turns don't bill a subscription.
  subscription?: string;
  // The CLI's version as it says it (Codex's).
  version?: string;
  // A Codex older than FoundryAgentRuntime.codexMinVersion (or of no version
  // the helper could read): it runs no turn until updated.
  outdated?: boolean;
  // The models its subscription offers, which a message to a thread of this
  // runtime may pick; missing or empty from a helper that doesn't list them:
  // no pick, and a message picking one is refused.
  models?: FoundryAgentModel[];
};

/** v1FoundryAgentHost: a helper paired with the install (install-wide, not per workspace). */
export type FoundryAgentHost = {
  id: string;
  // The machine's name, as the helper gave it.
  name?: string;
  // What it runs, as of its last call: an outdated Codex isn't listed (its
  // account says outdated).
  runtimes?: AgentHelperRuntime[];
  // What their CLIs are signed in to, as of its last call; empty until its
  // first call after pairing.
  accounts?: FoundryAgentHostAccount[];
  version?: string;
  // darwin-arm64, linux-x64, ...
  platform?: string;
  createdAt?: string | null;
  // Its last call; missing until its first after pairing, which starts
  // nothing (it runs once its run or install does).
  lastSeenAt?: string | null;
  // Seen within 30 seconds.
  online?: boolean;
  revokedAt?: string | null;
};
/** v1FoundryAgentRuntime */
export type FoundryAgentRuntime = {
  // Where the workspace's new threads run.
  runtime?: AgentRuntime;
  // Not revoked, newest first.
  hosts?: FoundryAgentHost[];
  // The helper runtimes an online helper runs now, sorted.
  online?: AgentHelperRuntime[];
  // When the owner confirmed, once, what codex runs with: their own Codex
  // setup (its MCP servers and plugins), its shell off and every command or
  // file change declined, on their ChatGPT plan. Missing until then.
  codexConfirmedAt?: string | null;
  // The oldest Codex a helper runs it on (x.y.z).
  codexMinVersion?: string;
};
/** GET and PATCH .../agent/runtime */
export type FoundryAgentRuntimeResponse = { runtime?: FoundryAgentRuntime };
/**
 * PATCH .../agent/runtime: a helper need not be online to be chosen. codex
 * needs confirmCodex once (it is kept), else FAILED_PRECONDITION, reason
 * FOUNDRY_AGENT_CODEX_UNCONFIRMED.
 */
export type UpdateFoundryAgentRuntimeRequest = {
  runtime: AgentRuntime;
  confirmCodex?: boolean;
};
/** POST .../agent/host-pairings: a one-time code, ten minutes, shown once. */
export type FoundryAgentHostPairingResponse = {
  // hxp_ and 43 characters.
  code?: string;
  expiresAt?: string | null;
  // npx -y @helixdb/foundry-agent-host@<version> pair <code>
  command?: string;
};
/** POST .../agent/hosts/{id}:revoke */
export type FoundryAgentHostResponse = { host?: FoundryAgentHost };

/**
 * POST .../agent/turns: a message (in a new thread when `threadId` is
 * empty), or the person's answers to the questions their thread's newest
 * turn asked: that turn must be done, having asked, with nothing after it
 * (FAILED_PRECONDITION, FOUNDRY_AGENT_QUESTIONS_CLOSED, otherwise); the
 * answers are checked as AgentQuestionAnswer says, every blocking question
 * answered (INVALID_ARGUMENT otherwise).
 */
export type SendAgentMessageRequest = {
  pageContext?: AgentPageContext;
  // At most 64 characters: the same token returns the turn it queued, and
  // must pick the same model and effort.
  clientToken: string;
  // A model the thread's runtime offers (FoundryAi.agentModels, or the
  // helper account's models), at most 128 characters; INVALID_ARGUMENT
  // otherwise. Missing: the setting's ask model, or the helper's default.
  model?: string;
  // An effort the model offers; INVALID_ARGUMENT otherwise. Missing: the
  // model's default.
  effort?: FoundryAgentEffort;
} & (
  | {
      // Empty: a new thread.
      threadId?: string;
      // At most 4,000 characters.
      text: string;
      answers?: never;
      // The thread's open emails Founder drafted, as their person left them
      // on the page: at most 3, to an existing thread. A thread that can't
      // take the message now refuses it (FOUNDRY_AGENT_THREAD_BUSY) rather
      // than hold it, and one Founder changed since is
      // FOUNDRY_GMAIL_DRAFT_CHANGED.
      gmailDrafts?: FoundryGmailDraftEdit[];
    }
  | {
      threadId: string;
      answers: FoundryAgentAnswers;
      text?: never;
      gmailDrafts?: never;
    }
);
/**
 * POST .../agent/turns/{turnId}:edit: a held turn's new text (at most
 * 4,000 characters). A turn that isn't held is FAILED_PRECONDITION,
 * reason FOUNDRY_AGENT_TURN_NOT_HELD.
 */
export type EditAgentTurnRequest = { text: string };
/** v1FoundryAgentTurnResponse: POST turns, turns/{id}:cancel and turns/{id}:edit. */
export type AgentTurnResponse = {
  turn: FoundryAgentTurn;
  thread: FoundryAgentThread;
};
/**
 * GET .../agent/threads: the caller's, newest first, 50 a page, with their
 * groups (in the order made) and auto-settle setting.
 */
export type ListAgentThreadsResponse = {
  threads?: FoundryAgentThread[];
  nextPageToken?: string;
  groups?: FoundryAgentThreadGroup[];
  autoSettle?: FoundryThreadAutoSettle;
};
/**
 * PATCH .../agent/threads/{id}: what a field names changes, what is left out
 * stays. Pinning clears a SETTLED mark; groupId "" takes it out of its
 * group, and any other must be one of the caller's (else
 * INVALID_ARGUMENT). It isn't activity: updatedAt stays.
 */
export type UpdateAgentThreadRequest = {
  pinned?: boolean;
  groupId?: string;
  settle?: FoundryThreadSettle;
};
/** PATCH .../agent/threads/{id} */
export type AgentThreadUpdateResponse = { thread: FoundryAgentThread };
/**
 * POST .../agent/thread-groups (the same clientToken, the same group) and
 * PATCH .../agent/thread-groups/{id} ({name}): a name is trimmed, 1 to 80
 * characters and unique among the caller's groups whatever its case
 * (ALREADY_EXISTS); at most 50 groups (FAILED_PRECONDITION). DELETE
 * .../agent/thread-groups/{id} leaves its threads in no group.
 */
export type CreateAgentThreadGroupRequest = {
  name: string;
  clientToken: string;
};
export type UpdateAgentThreadGroupRequest = { name: string };
export type AgentThreadGroupResponse = { group: FoundryAgentThreadGroup };
/** PUT .../agent/thread-settings, and its answer. */
export type AgentThreadSettings = { autoSettle: FoundryThreadAutoSettle };
/** GET .../agent/threads/{id}: its newest 100 turns, oldest first, and every action prepared in it. */
export type AgentThreadResponse = {
  thread: FoundryAgentThread;
  turns?: FoundryAgentTurn[];
  actions?: FoundryAgentAction[];
};
/** v1FoundryAgentEvent: one event a turn shows, as JSON (AgentEvent). */
export type FoundryAgentEvent = {
  seq: number;
  eventJson: string;
  createdAt?: string | null;
};
/**
 * GET .../agent/turns/{id}/events?afterSeq=: once `status` is not queued or
 * running and the events reach `lastSeq`, none follows.
 */
export type ListAgentTurnEventsResponse = {
  events?: FoundryAgentEvent[];
  status?: FoundryAgentTurnStatus;
  lastSeq?: number;
};
/** POST .../agent/actions/{id}:execute */
export type ExecuteAgentActionRequest = { payloadHash: string };
/** v1FoundryAgentActionResponse: execute, refresh and dismiss. */
export type AgentActionResponse = {
  action: FoundryAgentAction;
  // The turn the agent goes on from the action's result in; unset unless it ran.
  continuation?: FoundryAgentTurn | null;
};

/** ErrorInfo reasons of the Assistant's FAILED_PRECONDITION refusals. */
export const AGENT_REFUSALS = [
  // foundry.agent.enabled is off.
  "FOUNDRY_AGENT_DISABLED",
  // The thread has a live turn, or an action of it is running.
  "FOUNDRY_AGENT_THREAD_BUSY",
  // The month's Assistant budget is spent.
  "FOUNDRY_AGENT_BUDGET",
  // 3 actions already wait in the thread.
  "FOUNDRY_AGENT_TOO_MANY_ACTIONS",
  // Execute or refresh of an action that isn't waiting.
  "FOUNDRY_AGENT_ACTION_NOT_PREPARED",
  // The payload shown isn't the one prepared.
  "FOUNDRY_AGENT_ACTION_CHANGED",
  // The confirmation expired: refresh it.
  "FOUNDRY_AGENT_ACTION_EXPIRED",
  // A thread a helper runs (claude_code, codex) while no helper that runs
  // it has called in the last 30 seconds: nothing is queued.
  "FOUNDRY_AGENT_HOST_OFFLINE",
  // The runtime routes on a host without helpers (hosted Helix).
  "FOUNDRY_AGENT_HOSTS_LOCAL_ONLY",
  // codex, chosen before the owner confirmed what it runs with.
  "FOUNDRY_AGENT_CODEX_UNCONFIRMED",
  // Answers to questions no longer open: answered already, or the
  // conversation went on.
  "FOUNDRY_AGENT_QUESTIONS_CLOSED",
  // 5 messages already wait (held) in the thread.
  "FOUNDRY_AGENT_QUEUE_FULL",
  // A message bringing an email Founder has changed since: read it again.
  "FOUNDRY_GMAIL_DRAFT_CHANGED",
  // An edit of a turn that is no longer held.
  "FOUNDRY_AGENT_TURN_NOT_HELD",
] as const;
export type AgentRefusalReason = (typeof AGENT_REFUSALS)[number];

/**
 * Why a turn ended (backend/agent StopReason): the model finished, it asked
 * its person (their answers come as the next turn), it drafted an email,
 * which its card shows them, a cap (steps, wall time, budget, its answer's
 * length, its window), it declined, or it failed.
 */
export type AgentStopReason =
  | "answered"
  | "asked"
  | "drafted"
  | "max_steps"
  | "wall_time"
  | "budget"
  | "max_tokens"
  | "refusal"
  | "context"
  | "failed";

/**
 * Why a call the model wrote never ran (agent.NotRunReason): a reply's
 * calls past its first 8, a turn's asks past its 3, a call after the turn's
 * time ran out, one the reply was writing at its length limit, one whose
 * input isn't JSON, one after the turn asked its person, a turn's Slack
 * searches past its 5, or a prepare or Analyst question after the turn
 * searched Slack; `mail_read`, any call but those that read Gmail, draft an
 * email or ask its person in a thread that read their mail; `mail_calls`, a turn's searches of Gmail
 * past its 5 or thread reads past its 10; `approval`, a read of Gmail that
 * Google asks the person about first (and a question of the turn's own beside
 * one); `unapproved`, one Google wanted their approval for and didn't have,
 * whatever they chose.
 */
export type AgentNotRunReason =
  | "calls"
  | "asks"
  | "time"
  | "length"
  | "input"
  | "asked"
  | "searches"
  | "searched"
  | "mail_read"
  | "mail_calls"
  | "approval"
  | "unapproved";
/**
 * A turn's events (FoundryAgentEvent.eventJson), each with its `type`: a
 * closed set the page parses without trust. Text is the model's, shown as
 * plain text; a tool's output is untrusted data, at most 16 KiB.
 */
export type AgentEvent =
  | { type: "started"; model: string; attempt: number }
  // `step` counts a turn's model calls across its attempts, from 1. A
  // step's text, final once its call ended: one or more, which supersede
  // its deltas (the server drops them as it writes the text).
  | { type: "text"; step: number; text: string }
  // Text the step's call is writing, every 250 ms: appended in seq order.
  // Deltas no text follows (the stream broke) end at the next other event.
  | { type: "text_delta"; step: number; text: string }
  | {
      type: "tool_call";
      tool_use_id: string;
      name: string;
      title: string;
      input: unknown;
    }
  | {
      type: "tool_result";
      tool_use_id: string;
      name: string;
      is_error: boolean;
      error?: string;
      output?: unknown;
      truncated?: boolean;
      // Why the call never ran, which the page words (no `error`).
      not_run?: AgentNotRunReason;
      // The Analyst question a helix_foundry_ask or helix_foundry_get_question
      // call returned, kept whatever the output's size (`truncated` too).
      question?: {
        ontology_id: string;
        id: string;
        load_id?: string;
        thread_id?: string;
        status?: string;
      };
    }
  | {
      type: "action_card";
      action_id: string;
      operation: string;
      target: string;
      payload: unknown;
      payload_hash: string;
      // AgentActionDisplays[operation], parsed by the page.
      display: unknown;
      target_named_by_user: boolean;
      expires_at: string;
      // It ran at once, without a click: a new dashboard the person's own
      // message asked for, which the dock offers to undo.
      auto?: boolean;
    }
  | {
      // The first event of an action_result turn: how the person's click ended.
      type: "action_result";
      action_id: string;
      operation: string;
      status: AgentActionStatus;
      result?: unknown;
      error?: string;
      // How an action that ran at once ended (its card's `auto`), in the
      // turn that prepared it.
      auto?: boolean;
    }
  | {
      // The questions the turn asks its person (helix_foundry_ask_person),
      // which it ends waiting on: the Assistant's own, or a generation's
      // round, relayed as its agent wrote it (`generation` set).
      type: "questions";
      questions: AgentQuestion[];
      generation?: {
        ontology_id: string;
        ontology_name: string;
        generation_id: string;
        generation_title?: string;
        round: number;
      };
    }
  | {
      // The first event of an answers turn: the person's answers, as checked.
      type: "answers";
      turn_id: string;
      answers: { question_id: string; options: string[]; text?: string }[];
    }
  | {
      // An automation's step's report (its newest is the step's output):
      // untrusted, the model's words; answer true for yes.
      type: "automation_report";
      summary: string;
      answer?: boolean;
      count?: number;
    }
  | {
      type: "finished";
      status: "done" | "failed";
      reason: AgentStopReason;
      error?: string;
    };

// ---------------------------------------------------------------- Dashboards
// Routes under /v1/workspaces/{workspaceId}/foundry/dashboards...
// (backend/server/api/dashboards.go, backend/dashboard): tiles of typed queries over
// ontologies' loads, shown as tables and charts. A dashboard holds queries,
// never data: the viewer reads each tile through the tile's load's :read
// (POST .../ontologies/{ontologyId}/loads/{loadId}:read, a tile's
// `{"query": …}` as one read; the tiles of one load in one call), so it shows
// no one more than they may read. Every member lists and reads every
// dashboard, so its page (/dashboards/{id}) is how it is shared inside the
// workspace; a grantee of source grants only the pinned ones. A member
// creates dashboards and edits and deletes their own while unpinned; owners
// and admins edit and delete any, pin them in every member's sidebar, and,
// hosted only, publish a snapshot at a public link for people outside the
// workspace (canPublish; publishBlock says why not), which may expire and
// which an owner may turn off for the whole workspace
// (.../foundry/dashboard-settings). An edit and
// a publish name the revision read (int64, as a string): another is
// FAILED_PRECONDITION FOUNDRY_DASHBOARD_CHANGED. Refusals carry an ErrorInfo
// reason (DASHBOARD_REFUSALS); a change the caller may not make is
// PERMISSION_DENIED.

/** The ErrorInfo reasons of the dashboards' FAILED_PRECONDITION refusals. */
export const DASHBOARD_REFUSALS = [
  // An edit or publish of a revision another write has passed: read it again.
  "FOUNDRY_DASHBOARD_CHANGED",
  // The workspace's 200 dashboards, or 20 pinned ones.
  "FOUNDRY_DASHBOARD_LIMIT",
  // A tile reads the current load of an ontology that has none.
  "FOUNDRY_DASHBOARD_NOT_LOADED",
  // Publishing: a tile that can't be read (the message names it and why),
  // a dashboard with no tile, a snapshot past 512 KiB a tile or 2 MiB in all.
  "FOUNDRY_DASHBOARD_TILE_FAILED",
  "FOUNDRY_DASHBOARD_EMPTY",
  "FOUNDRY_DASHBOARD_TOO_LARGE",
  // Publishing or unpublishing as neither an owner nor an admin; publishing
  // where the stamp or build has no public links, or in a workspace whose
  // owner turned them off.
  "FOUNDRY_DASHBOARD_PUBLIC_ADMIN_ONLY",
  "FOUNDRY_DASHBOARD_PUBLIC_UNAVAILABLE",
  "FOUNDRY_DASHBOARD_PUBLIC_OFF",
  // Publishing an expired link again without choosing when the new one ends.
  "FOUNDRY_DASHBOARD_LINK_EXPIRED",
] as const;
export type DashboardRefusal = (typeof DASHBOARD_REFUSALS)[number];

/** A tile's load: whichever is current when it is read, or one pinned. */
export type DashboardTileLoad =
  | { kind: "current" }
  | { kind: "pinned"; load_id: string };

/**
 * One tile of a spec (backend/dashboard): a typed query of one ontology's
 * load and how to show it. The spec is the backend's JSON, in snake_case.
 * id: 1 to 32 of a-z, 0-9, - and _, starting with a letter or digit, unique;
 * title: 1 to 80 characters, no control characters; query: at most 3 KiB,
 * the read contract's Query (at most 200 rows, 100 groups); visual.kind left
 * out: as the output's shape suits, as an Analyst visual's.
 */
export type DashboardTile = {
  id: string;
  title: string;
  ontology_id: string;
  load: DashboardTileLoad;
  query: OntologyQuery;
  visual: { kind?: VisualKind };
};

/** A dashboard's spec: at most 20 tiles, each in exactly one row of 1 to 3. */
export type DashboardSpec = {
  v: 1;
  tiles: DashboardTile[];
  layout: { rows: string[][] };
};

/** v1FoundryDashboardShareStatus: whether a public link shows its snapshot now; only LIVE does. */
export type DashboardShareStatus =
  | "FOUNDRY_DASHBOARD_SHARE_STATUS_UNSPECIFIED"
  | "FOUNDRY_DASHBOARD_SHARE_STATUS_LIVE"
  // Past its expiresAt: publishing again makes a new link.
  | "FOUNDRY_DASHBOARD_SHARE_STATUS_EXPIRED"
  // An owner turned public links off for the workspace: back when turned on.
  | "FOUNDRY_DASHBOARD_SHARE_STATUS_WORKSPACE_OFF"
  // The stamp has public links off.
  | "FOUNDRY_DASHBOARD_SHARE_STATUS_UNAVAILABLE";

/** v1FoundryDashboardPublishBlock: why the caller may not publish; UNSPECIFIED when they may. */
export type DashboardPublishBlock =
  | "FOUNDRY_DASHBOARD_PUBLISH_BLOCK_UNSPECIFIED"
  | "FOUNDRY_DASHBOARD_PUBLISH_BLOCK_ADMIN_ONLY"
  | "FOUNDRY_DASHBOARD_PUBLISH_BLOCK_WORKSPACE_OFF"
  | "FOUNDRY_DASHBOARD_PUBLISH_BLOCK_UNAVAILABLE";

/** v1FoundryDashboardLinkExpiry: when a publish ends its link; UNSPECIFIED keeps a live link's own. */
export type DashboardLinkExpiry =
  | "FOUNDRY_DASHBOARD_LINK_EXPIRY_UNSPECIFIED"
  | "FOUNDRY_DASHBOARD_LINK_EXPIRY_NEVER"
  | "FOUNDRY_DASHBOARD_LINK_EXPIRY_DAYS_7"
  | "FOUNDRY_DASHBOARD_LINK_EXPIRY_DAYS_30"
  | "FOUNDRY_DASHBOARD_LINK_EXPIRY_DAYS_90";

/** v1FoundryDashboardShare: a dashboard's public snapshot. */
export type FoundryDashboardShare = {
  // The link's token, for owners and admins only, and not once it expired:
  // the page is /share/<token>.
  token?: string;
  // int64: the revision it shows, older than the dashboard's after an edit.
  specRevision?: string;
  publishedAt?: string | null;
  firstPublishedAt?: string | null;
  publishedByUserId?: string;
  // When the link stops showing the snapshot; missing: never.
  expiresAt?: string | null;
  status?: DashboardShareStatus;
};

/** v1FoundryDashboard */
export type FoundryDashboard = {
  id: string;
  name?: string;
  description?: string;
  // DashboardSpec as JSON; empty in a list.
  specJson?: string;
  // int64, from 1: what an edit or a publish names.
  revision?: string;
  createdByUserId?: string;
  updatedByUserId?: string;
  pinned?: boolean;
  pinnedAt?: string | null;
  pinnedByUserId?: string;
  createdAt?: string | null;
  updatedAt?: string | null;
  share?: FoundryDashboardShare | null;
  // What the caller may do: change its name, description and tiles; pin or
  // unpin it; publish and republish it (false wherever public links are off);
  // delete it (an owner or admin only while it is published); unpublish it
  // (an owner or admin while it is published, links on or off).
  canEdit?: boolean;
  canPin?: boolean;
  canPublish?: boolean;
  canDelete?: boolean;
  canUnpublish?: boolean;
  // Why the caller may not publish it; missing or UNSPECIFIED when they may.
  publishBlock?: DashboardPublishBlock;
};

/** GET .../dashboards: every one (at most 200), pinned first, without specs. */
export type ListDashboardsResponse = {
  dashboards?: FoundryDashboard[];
  canCreate?: boolean;
};
/** v1FoundryDashboardResponse: every dashboard route but list, delete and preview. */
export type DashboardResponse = { dashboard: FoundryDashboard };
/** POST .../dashboards: unpinned; the same clientToken returns the one made. */
export type CreateDashboardRequest = {
  // 1 to 120 characters.
  name: string;
  // At most 1,000 characters.
  description?: string;
  // DashboardSpec as JSON; empty for no tiles yet.
  specJson?: string;
  // 1 to 64 characters.
  clientToken: string;
};
/** PATCH .../dashboards/{id}: each field set is changed, at least one. */
export type UpdateDashboardRequest = {
  expectedRevision: string;
  name?: string;
  description?: string;
  specJson?: string;
};
/**
 * POST .../dashboards/{id}:pin, owners and admins: at the revision read
 * (another is FOUNDRY_DASHBOARD_CHANGED), so what is pinned is what was seen.
 */
export type PinDashboardRequest = { pinned: boolean; expectedRevision: string };
/**
 * POST .../dashboards/{id}:add-question-visual: an answered question's query
 * result (evidenceId, such as e2) as a tile of its own row, last, with its
 * visual's kind and title (else the question's words). pinLoad reads the
 * question's load rather than the current one.
 */
export type AddDashboardQuestionVisualRequest = {
  expectedRevision: string;
  ontologyId: string;
  questionId: string;
  evidenceId: string;
  pinLoad?: boolean;
};
/** POST .../dashboards:preview-tile: a tile checked and read once, as the caller. */
export type PreviewDashboardTileRequest = { tileJson: string };
export type PreviewDashboardTileResponse = {
  // The tile as a spec keeps it.
  tileJson?: string;
  // The load it read: the current one, or the one it pins.
  loadId?: string;
  // {"ok": QueryOutput} or {"error": why it has none}, as :read gives it.
  outcomeJson?: string;
  asOf?: string;
};
/** POST .../dashboards/{id}:publish, owners and admins, hosted only, while the workspace has public links on. */
export type PublishDashboardRequest = {
  expectedRevision: string;
  // When the link ends, from now; missing keeps a live link's own (a first
  // one never ends; one that expired is refused FOUNDRY_DASHBOARD_LINK_EXPIRED).
  expiry?: DashboardLinkExpiry;
};

/** v1FoundryDashboardSettings: a workspace's dashboard settings. */
export type FoundryDashboardSettings = {
  // Whether its dashboards may be published at public links: on until an
  // owner turns them off; off, no link of the workspace shows.
  publicLinks?: boolean;
  // Whether the stamp offers public links at all.
  available?: boolean;
  // Owners only.
  canChange?: boolean;
  updatedByUserId?: string;
  updatedAt?: string | null;
};
/** GET and PATCH .../foundry/dashboard-settings. */
export type FoundryDashboardSettingsResponse = {
  settings?: FoundryDashboardSettings;
};
/** PATCH .../foundry/dashboard-settings, owners only. */
export type UpdateDashboardSettingsRequest = { publicLinks: boolean };

/**
 * A published dashboard as its public link shows it, from the
 * foundry-events door's GET /v1/shared-dashboards/{token} (NEXT_PUBLIC_HELIX_EVENTS_URL),
 * with no session: no workspace's, ontology's, load's or person's id. Each
 * tile's output is its query's answer as :read gave its publisher, strings
 * cut to 1,000 characters, a row's entities as {type, name} only (no id),
 * and each row's edges empty; its query only its shape (the type at each
 * position, each step's link and what it returns), never a value it tested
 * (start.ids, start.text, where, filters).
 */
export type DashboardSnapshot = {
  v: 1;
  name: string;
  description: string;
  published_at: string;
  layout: { rows: string[][] };
  tiles: {
    id: string;
    title: string;
    visual: { kind?: VisualKind };
    query: {
      start: { type: string };
      steps: { via: string; dir: "out" | "in"; to: string }[];
      return: OntologyQuery["return"];
    };
    as_of: string;
    output: QueryOutput;
  }[];
};

// ---------------------------------------------------------------- Automations
// Routes under /v1/workspaces/{workspaceId}/foundry/automations...
// (backend/server/api/automations.go, backend/automation): a person's graph of
// steps Foundry runs as them, its owner, when its trigger fires. Every member
// lists and reads every automation and creates their own; only its owner
// edits, approves, resumes and runs one; its owner or an owner or admin
// pauses, deletes and cancels a run. It runs only once its owner approved its
// spec here (:approve, never through an agent): new, and after every spec
// edit, it is needs_approval. An edit or an approval names the revision read
// (int64, as a string): another is FAILED_PRECONDITION
// FOUNDRY_AUTOMATION_CHANGED. Refusals carry an ErrorInfo reason
// (AUTOMATION_REFUSALS); one the caller may not make is PERMISSION_DENIED,
// and past the workspace's runs of the day RESOURCE_EXHAUSTED. "Workflows"
// are another thing: an outside agent's recorded runs.

/** The ErrorInfo reasons of the automations' FAILED_PRECONDITION refusals. */
export const AUTOMATION_REFUSALS = [
  // Automations are off on this stamp or build.
  "FOUNDRY_AUTOMATIONS_DISABLED",
  // An edit or approval of a revision another write has passed: read it again.
  "FOUNDRY_AUTOMATION_CHANGED",
  // The workspace's 50 automations.
  "FOUNDRY_AUTOMATION_LIMIT",
  // Resume or Run now while its spec waits for its owner's approval.
  "FOUNDRY_AUTOMATION_UNAPPROVED",
  // Run now while a run of it is live.
  "FOUNDRY_AUTOMATION_BUSY",
  // Pause while it waits for approval: it isn't running.
  "FOUNDRY_AUTOMATION_NOT_ACTIVE",
  // Cancel of a run that already ended.
  "FOUNDRY_AUTOMATION_RUN_ENDED",
] as const;
export type AutomationRefusal = (typeof AUTOMATION_REFUSALS)[number];

/**
 * An automation's trigger (backend/automation, snake_case): a schedule in an
 * IANA zone (every hour at minute 0 to 59, every day at "HH:MM", every week
 * on a day at "HH:MM"), work that ended on one target, or by hand only.
 */
export type AutomationTrigger =
  | { kind: "schedule"; every: "hour"; minute: number; time_zone: string }
  | { kind: "schedule"; every: "day"; at: string; time_zone: string }
  | {
      kind: "schedule";
      every: "week";
      weekday:
        | "monday"
        | "tuesday"
        | "wednesday"
        | "thursday"
        | "friday"
        | "saturday"
        | "sunday";
      at: string;
      time_zone: string;
    }
  | {
      kind: "sync_finished";
      connector_id: string;
      outcome: "succeeded" | "failed" | "any";
    }
  | { kind: "load_ready"; ontology_id: string }
  | { kind: "document_arrived"; set_id: string }
  | {
      kind: "generation_finished";
      ontology_id: string;
      outcome: "succeeded" | "failed" | "any";
    }
  // The ontology's current load has at least at_least (1 to 10,000) review
  // cards open, once its reviews are sorted; again for a new load, or after
  // the count fell below and rose past it.
  | { kind: "reviews_waiting"; ontology_id: string; at_least: number }
  | { kind: "manual" };

/**
 * An action, as an action step runs it and an Assistant step's allow
 * approves it: one operation on one fixed target. create_load loads the
 * ontology's current version; publish_dashboard refreshes its snapshot.
 */
export type AutomationAction =
  | { operation: "sync_connector"; connector_id: string }
  | { operation: "create_load"; ontology_id: string }
  | { operation: "publish_dashboard"; dashboard_id: string };

/** A node's kind and config. */
export type AutomationNodeConfig =
  | { kind: "trigger"; config: AutomationTrigger }
  // instruction: 1 to 2,000 characters; allow: at most 10, each once.
  | {
      kind: "assistant";
      config: { instruction: string; allow?: AutomationAction[] };
    }
  | { kind: "action"; config: AutomationAction }
  // answer: the Assistant step before it said yes or no; count: its count,
  // or a document_arrived, sync_finished or reviews_waiting trigger's.
  | {
      kind: "condition";
      config:
        | { check: "answer"; equals: "yes" | "no" }
        | {
            check: "count";
            op: "at_least" | "at_most" | "equals";
            value: number;
          };
    }
  // message: at most 500 characters.
  | { kind: "notify"; config: { message: string } };

/** One node of a spec: id 1 to 32 of a-z, 0-9, - and _, unique; position is the canvas's only. */
export type AutomationNode = AutomationNodeConfig & {
  id: string;
  position: { x: number; y: number };
};

/** An edge; branch exactly on an edge out of a condition, each at most once. */
export type AutomationEdge = {
  from: string;
  to: string;
  branch?: "true" | "false";
};

/**
 * An automation's spec: exactly one trigger with no edge in, every node
 * reached from it with no cycle, at most 50 nodes and 100 edges; a condition
 * has exactly one edge in.
 */
export type AutomationSpec = {
  v: 1;
  nodes: AutomationNode[];
  edges: AutomationEdge[];
};

export type AutomationStatus = "needs_approval" | "active" | "paused";
export type AutomationPausedReason =
  | "person"
  | "failures"
  | "owner_lost_access";
export type AutomationRunStatus =
  | "queued"
  | "running"
  | "succeeded"
  | "failed"
  | "cancelled"
  | "skipped";
export type AutomationNodeStatus =
  | "running"
  | "succeeded"
  | "failed"
  | "skipped"
  | "blocked";

/** What a step gave (outputJson): untrusted text from the workspace. */
export type AutomationNodeOutput = {
  summary?: string;
  // An Assistant step's yes (true) or no.
  answer?: boolean;
  count?: number;
  // The branch a condition took.
  branch?: boolean;
  // An action's result, as the MCP's tools return it.
  result?: unknown;
  // Actions an Assistant step left for the owner, as cards in the run's thread.
  pending?: number;
};

/** What fired a run (triggerEventJson). */
export type AutomationTriggerEvent = {
  kind: AutomationTrigger["kind"];
  at: string;
  sync_id?: string;
  load_id?: string;
  generation_id?: string;
  document_ids?: string[];
  outcome?: string;
  // How many ended or arrived; reviews_waiting: the cards to review.
  count?: number;
  rows?: number;
  by_user_id?: string;
  // The automations whose runs started the work that fired it, and those that
  // set them off; how many automation runs led to that work.
  caused_by_automations?: string[];
  chain_depth?: number;
};

/** v1FoundryAutomationRunNode: a step that started. */
export type FoundryAutomationRunNode = {
  nodeId: string;
  status?: AutomationNodeStatus;
  // outputJson and error: for its automation's owner, and owners and admins,
  // alone; another member sees how far the run went.
  outputJson?: string;
  error?: string;
  // An Assistant step's turn, in the run's thread (threadId): its owner's alone.
  turnId?: string;
  // int64.
  usdMicros?: string;
  startedAt?: string | null;
  finishedAt?: string | null;
  // An Assistant step's turn as it recorded it, on a run got alone, for
  // whoever sees its output: the model its first attempt ran on, the tools
  // it called, and the tokens its settled attempts read and wrote (int64; a
  // live turn's lag). Missing for any other step.
  model?: string;
  calls?: number;
  inputTokens?: string;
  outputTokens?: string;
};

/** v1FoundryAutomationRun */
export type FoundryAutomationRun = {
  id: string;
  automationId?: string;
  status?: AutomationRunStatus;
  // Why it failed, was cancelled or skipped, or why a queued one retries
  // (unset while an attempt claimed from the queue runs): for its owner, and
  // owners and admins, alone.
  error?: string;
  triggerEventJson?: string;
  // int64.
  specRevision?: string;
  // AutomationSpec as JSON, on a run got alone; none on a skipped run.
  specJson?: string;
  // The owner's Assistant thread its Assistant steps ran in: theirs alone.
  threadId?: string;
  // int64.
  usdMicros?: string;
  attempts?: number;
  createdAt?: string | null;
  startedAt?: string | null;
  finishedAt?: string | null;
  // Its steps that started, on a run got alone.
  nodes?: FoundryAutomationRunNode[];
  canCancel?: boolean;
  // The ontologies it used, by name, each with the workflow run that
  // records it and its verdict: on a run got alone.
  ontologies?: FoundryAutomationRunOntology[];
};

/**
 * v1FoundryAutomationRunOntology: an ontology one run of an automation used,
 * and how much it helped: the run of the automation's workflow of it.
 */
export type FoundryAutomationRunOntology = {
  ontologyId: string;
  ontologyName?: string;
  workflowId: string;
  workflowRunId: string;
  // open while the automation's run is live, then finished.
  status?: string;
  // queued, running, done, failed or skipped; missing before it is queued,
  // and for a run finished unassessed (cancelled).
  assessmentStatus?: string;
  // Once done: essential, helpful, marginal, unused or misleading.
  verdict?: string;
  // Finished without a read or question of the ontology: not assessed, so
  // no assessmentStatus or verdict.
  neverCalled?: boolean;
};

/**
 * v1FoundryAutomationOntology: an ontology an automation's runs use, the
 * workflow Foundry records them in (made at the first run that uses it, or
 * when its owner approves steps that name it), with its runs and verdicts,
 * or why Foundry records none (`untracked`).
 */
export type FoundryAutomationOntology = {
  ontologyId: string;
  ontologyName?: string;
  // Missing when untracked.
  workflowId?: string;
  // int64 as strings.
  runs?: string;
  finishedRuns?: string;
  // Of finishedRuns, those with no read or question of it: not assessed.
  neverCalledRuns?: string;
  lastRunAt?: string | null;
  verdicts?: FoundryWorkflowVerdictCount[];
  // What the ontology lacked, as the newest assessed run named it, at most
  // 5: on an automation got alone. Untrusted text.
  gaps?: string[];
  // workflows_full: the ontology holds 100 workflows, so Foundry couldn't
  // make the automation's.
  untracked?: "workflows_full";
  untrackedAt?: string | null;
};

/** v1FoundryAutomation */
export type FoundryAutomation = {
  id: string;
  name?: string;
  description?: string;
  // AutomationSpec as JSON; empty in a list.
  specJson?: string;
  // int64, from 1: what an edit or an approval names.
  revision?: string;
  // int64.
  specRevision?: string;
  ownerUserId?: string;
  status?: AutomationStatus;
  pausedReason?: AutomationPausedReason;
  pausedByUserId?: string;
  pausedAt?: string | null;
  // int64; missing or "0": never approved.
  approvedSpecRevision?: string;
  approvedAt?: string | null;
  triggerKind?: AutomationTrigger["kind"];
  triggerTarget?: string;
  // An active schedule's next time.
  nextRunAt?: string | null;
  failures?: number;
  backoffUntil?: string | null;
  lastRun?: FoundryAutomationRun | null;
  createdAt?: string | null;
  updatedAt?: string | null;
  canEdit?: boolean;
  canApprove?: boolean;
  canPause?: boolean;
  canResume?: boolean;
  canRun?: boolean;
  canDelete?: boolean;
  // When its newest failed run started: a list's only.
  lastFailedAt?: string | null;
  // Its runs of the days a list asked for (statsDays).
  stats?: AutomationRunCounts | null;
  // The ontologies its runs use, and how much each helped them.
  ontologies?: FoundryAutomationOntology[];
};

/**
 * v1FoundryAutomationRunCounts: runs started within some days, every one
 * (live, cancelled and skipped too), those that succeeded and failed, what
 * they spent (int64), and the actions their Assistant steps prepared that
 * still wait for the owner (counted for its owner, and owners and admins,
 * only; 0 for another member).
 */
export type AutomationRunCounts = {
  runs?: number;
  succeeded?: number;
  failed?: number;
  usdMicros?: string;
  waiting?: number;
};
/** v1FoundryAutomationRunDay: a day's runs in the list's time zone; other neither succeeded nor failed. */
export type AutomationRunDay = {
  // YYYY-MM-DD.
  date?: string;
  succeeded?: number;
  failed?: number;
  other?: number;
};
/** v1FoundryAutomationRunSummary: the workspace's runs of the last days, each day listed, oldest first. */
export type AutomationRunSummary = {
  days?: number;
  totals?: AutomationRunCounts;
  byDay?: AutomationRunDay[];
};

/**
 * GET .../automations[?statsDays=&timeZone=]: every one (at most 50), each
 * with its newest run and newest failure, without specs. statsDays (1 to
 * 30) counts each one's runs of that many days, today the last, by the days
 * of timeZone (IANA; UTC when empty), and sums them in summary.
 */
export type ListAutomationsResponse = {
  automations?: FoundryAutomation[];
  canCreate?: boolean;
  // Whether a notify step emails here: false on a standalone or team install
  // without SMTP (the backend's Host.SendsMail, whoami's sendsEmail too).
  email?: boolean;
  summary?: AutomationRunSummary | null;
};
/** v1FoundryAutomationResponse: get, create, update, approve, pause and resume. */
export type AutomationResponse = { automation: FoundryAutomation };
/** POST .../automations: needs_approval; the same clientToken returns the one made. */
export type CreateAutomationRequest = {
  // 1 to 120 characters.
  name: string;
  // At most 1,000 characters.
  description?: string;
  // AutomationSpec as JSON.
  specJson: string;
  // 1 to 64 characters.
  clientToken: string;
};
/** PATCH .../automations/{id}: each field set is changed, at least one. */
export type UpdateAutomationRequest = {
  expectedRevision: string;
  name?: string;
  description?: string;
  specJson?: string;
};
/** POST .../automations/{id}:approve: its owner's click on the revision read. */
export type ApproveAutomationRequest = { expectedRevision: string };
/** POST .../automations/{id}:run: the same clientToken returns the run it queued. */
export type RunAutomationRequest = { clientToken: string };
/** GET .../automations/{automationId}/runs: newest first, 50 a page. */
export type ListAutomationRunsResponse = {
  runs?: FoundryAutomationRun[];
  nextPageToken?: string;
};
/** v1FoundryAutomationRunResponse: run, get run and cancel. */
export type AutomationRunResponse = { run: FoundryAutomationRun };

/** v1FoundryAutomationSuggestionIcon: the kind of thing a suggestion does. */
export type FoundryAutomationSuggestionIcon =
  | "FOUNDRY_AUTOMATION_SUGGESTION_ICON_UNSPECIFIED"
  | "FOUNDRY_AUTOMATION_SUGGESTION_ICON_BRIEFING"
  | "FOUNDRY_AUTOMATION_SUGGESTION_ICON_WATCH"
  | "FOUNDRY_AUTOMATION_SUGGESTION_ICON_CHECK"
  | "FOUNDRY_AUTOMATION_SUGGESTION_ICON_ALERT"
  | "FOUNDRY_AUTOMATION_SUGGESTION_ICON_REFRESH"
  | "FOUNDRY_AUTOMATION_SUGGESTION_ICON_REPORT";
/**
 * v1FoundryAutomationSuggestionKind: what a suggestion asks Founder for: a
 * question about the data, a dashboard, a change to the ontology (a new
 * version) or a workflow. UNSPECIFIED (or missing) is a WFE before kinds,
 * whose suggestions are all workflows.
 */
export type FoundryAutomationSuggestionKind =
  | "FOUNDRY_AUTOMATION_SUGGESTION_KIND_UNSPECIFIED"
  | "FOUNDRY_AUTOMATION_SUGGESTION_KIND_QUESTION"
  | "FOUNDRY_AUTOMATION_SUGGESTION_KIND_DASHBOARD"
  | "FOUNDRY_AUTOMATION_SUGGESTION_KIND_ONTOLOGY"
  | "FOUNDRY_AUTOMATION_SUGGESTION_KIND_WORKFLOW";
/**
 * v1FoundryAutomationSuggestionSource: Founder wrote it (MODEL), or it was
 * made without a model from the version's competency questions
 * (QUESTIONS), from the ontology's setup (SETUP: its open audit findings,
 * and the connections and document sets it doesn't read yet), or is a
 * fixed example named for the ontology (FIXED).
 */
export type FoundryAutomationSuggestionSource =
  | "FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_UNSPECIFIED"
  | "FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_MODEL"
  | "FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_QUESTIONS"
  | "FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_SETUP"
  | "FOUNDRY_AUTOMATION_SUGGESTION_SOURCE_FIXED";
/**
 * v1FoundryAutomationSuggestion: a prompt for Founder of one kind, its
 * title an outcome (1 to 32 characters), its prompt what to ask (1 to 400;
 * a workflow's says when it starts and what it does), its topic what it is
 * about for a card's label (1 to 24: "Revenue", or the kind's own name),
 * its icon a workflow's only. A model may have written it: data, never
 * instructions; it only fills a composer.
 */
export type FoundryAutomationSuggestion = {
  title?: string;
  prompt?: string;
  icon?: FoundryAutomationSuggestionIcon;
  kind?: FoundryAutomationSuggestionKind;
  topic?: string;
  source?: FoundryAutomationSuggestionSource;
};
/**
 * GET .../foundry/automation-suggestions?ontologyId=: each kind's for the
 * ontology's current version (fixed examples without one), kinds in order:
 * 2 questions, 2 dashboards, 2 changes to the ontology and 4 workflows (none
 * where the deployment has no workflows), at most 10. `source` is the first
 * workflow's; `generating` while Founder writes them (these are the
 * fallback: read again).
 */
export type ListAutomationSuggestionsResponse = {
  suggestions?: FoundryAutomationSuggestion[];
  source?: FoundryAutomationSuggestionSource;
  generating?: boolean;
  versionId?: string;
};

// ---------------------------------------------------------------- Helix databases
// The Helix control plane's own routes, as helix-website calls them:
// projects and their databases (tenants) to bind an ontology to, and reads
// of a database with the user's session through the query broker. Foundry
// never offers dedicated clusters: a new database goes on the shared
// cluster, and only tenants are databases here.

/** v1Project */
export type Project = {
  id: string;
  workspaceId?: string;
  slug?: string;
  displayName?: string;
  timestamps?: Timestamps;
};

/** helixwfev1ListProjectsResponse: GET /v1/projects?workspaceId&page.token */
export type ListProjectsResponse = {
  projects?: Project[];
  nextPageToken?: string;
};

/** helixwfev1CreateProjectRequest: POST /v1/projects. */
export type CreateProjectRequest = {
  workspaceId: string;
  slug: string;
  displayName: string;
};

/** v1WorkspaceGateReason: why a disabled database's queries are paused. */
export type WorkspaceGateReason =
  | "WORKSPACE_GATE_REASON_UNSPECIFIED"
  | "WORKSPACE_GATE_REASON_NO_SUBSCRIPTION"
  | "WORKSPACE_GATE_REASON_SUBSCRIPTION_UNPAID"
  | "WORKSPACE_GATE_REASON_QUOTA_EXHAUSTED"
  | "WORKSPACE_GATE_REASON_CREDIT_EXHAUSTED"
  | "WORKSPACE_GATE_REASON_WORKSPACE_DELINQUENT"
  | "WORKSPACE_GATE_REASON_WORKSPACE_OVER_LIMIT";

/** v1Tenant: a database on a cluster, owned by a project. */
export type Tenant = {
  id: string;
  clusterId?: string;
  workspaceId?: string;
  projectId?: string;
  name?: string;
  slug?: string;
  status?: ResourceStatus;
  timestamps?: Timestamps;
  queryState?:
    | "TENANT_QUERY_STATE_UNSPECIFIED"
    | "TENANT_QUERY_STATE_ENABLED"
    | "TENANT_QUERY_STATE_DISABLED";
  gateReason?: WorkspaceGateReason;
};

/** helixwfev1ListTenantsResponse: GET /v1/tenants?projectId&page.token, newest first. */
export type ListTenantsResponse = {
  tenants?: Tenant[];
  nextPageToken?: string;
};

/**
 * helixwfev1CreateTenantRequest: POST /v1/tenants. Without a clusterId the
 * WFE places it on the shared cluster, which needs the workspace's Helix
 * subscription: FAILED_PRECONDITION with reason NO_WORKSPACE_SUBSCRIPTION.
 */
export type CreateTenantRequest = {
  projectId: string;
  name: string;
  slug: string;
};

/**
 * helixwfev1CreateTenantResponse. `token` is the database's first key, shown
 * once by the dashboard; Foundry never reads or keeps it.
 */
export type CreateTenantResponse = { tenant?: Tenant };

/** The ErrorInfo reason of a CreateTenant refused for want of a subscription. */
export const NO_WORKSPACE_SUBSCRIPTION = "NO_WORKSPACE_SUBSCRIPTION";

/**
 * The WFE's words for a query Helix's billing gate pauses: helixgateway's
 * GatedQueryMessage ("queries … are paused…") or "tenant queries are
 * disabled". It sends no reason code, so the words are the contract; a
 * load's job keeps them as its error.
 */
export const PAUSED_QUERIES =
  /queries (for this database )?are paused|tenant queries are disabled/i;

/** v1DatabaseReference: a tenant (Foundry never sends a cluster). */
export type DatabaseReference = { tenantId: string };

/**
 * helixwfev1ExecuteDatabaseQueryRequest: POST /v1/databases:query-read.
 * `queryJson` is base64 of the UTF-8 v3 dynamic query request.
 */
export type ExecuteDatabaseQueryRequest = {
  database: DatabaseReference;
  queryJson: string;
};

/**
 * helixwfev1ExecuteDatabaseQueryResponse: the database's own answer to
 * POST /v2/query. `responseJson` is base64 of its body.
 */
export type ExecuteDatabaseQueryResponse = {
  responseJson?: string | null;
  statusCode: number;
  contentType?: string | null;
};

// ---------------------------------------------------------------- Ontology: review decisions
// The WFE proto: identity is derived from the current load's review by the
// backend. The browser sends only a choice, never an entity's identity.

type PropValueArms = {
  null: null;
  // A string, date (YYYY, YYYY-MM or YYYY-MM-DD) or RFC 3339 datetime.
  text: string;
  // An int64 as its decimal digits, so one past 2^53 keeps every digit.
  integer: string;
  number: number;
  boolean: boolean;
};
/**
 * v1FoundryPropValue: a prop decision's value, exactly one arm. `null`
 * removes the property; any other must be of the JSON kind the property's
 * type takes (no coercion): text for string, date and datetime, integer
 * for integer, integer or number for float. A decision reads back a whole
 * number within int64 as integer, even a float property's.
 */
export type FoundryPropValue = {
  [K in keyof PropValueArms]: Pick<PropValueArms, K> & {
    [Other in Exclude<keyof PropValueArms, K>]?: never;
  };
}[keyof PropValueArms];
export type FoundryReviewChoice =
  | {
      resolve:
        | { entityKey: string; notInData?: never }
        | { notInData: true; entityKey?: never };
      prop?: never;
      release?: never;
      reject?: never;
    }
  | { prop: FoundryPropValue; resolve?: never; release?: never; reject?: never }
  | {
      release: { statementHash: string };
      resolve?: never;
      prop?: never;
      reject?: never;
    }
  // A held claim a person says is wrong, bound to what they read as a release
  // is: nothing is written, and its card leaves Needs review.
  | {
      reject: { statementHash: string };
      resolve?: never;
      prop?: never;
      release?: never;
    };
export type ReviewDecision =
  | {
      kind: "resolve";
      type: string;
      docId: string;
      normName: string;
      entityKey?: string;
    }
  | {
      kind: "prop";
      type: string;
      entityKey: string;
      prop: string;
      value: FoundryPropValue;
    }
  // A person's word on one review of a document holding a claim back: by its
  // claim's key and its quote's place. Its `type` is always empty: the engine
  // reads what it states from the document.
  | {
      kind: "release";
      type: "";
      docId: string;
      claimKey: string;
      claimSection: number;
      claimStart: number;
      claimEnd: number;
      // What the person read, hashed (reviews/model.ts statementHash).
      statementHash: string;
    }
  // A person's word that one review's held claim is wrong, named as a release
  // names its review. No load is told: pages leave the claim's card out
  // (reviews/model.ts unrejected) until the decision is removed.
  | {
      kind: "reject";
      type: "";
      docId: string;
      claimKey: string;
      claimSection: number;
      claimStart: number;
      claimEnd: number;
      statementHash: string;
    }
  // An approval taken back from the current load after it may have written
  // it (contract 4.16.0): the release as it was sent, under its id. It is no
  // saved decision: the list shows it, with what became of it (`applied`),
  // while that load is current, and it can't be removed.
  | {
      kind: "withdraw";
      type: "";
      docId: string;
      claimKey: string;
      claimSection: number;
      claimStart: number;
      claimEnd: number;
      statementHash: string;
    };
/**
 * What became of a release, a resolve (contract 4.22.0: its word on its own
 * document; `refused` with `not_replayed` for a load read before names could
 * be settled in place, which the next load applies) or a prop decision in
 * the ontology's current load:
 * `pending` while a job has yet to apply it, `written` once a release's claim
 * is a fact, `refused` when it stays held (`reason` says why, in the engine's
 * word or the backend's, and may be one this site doesn't know), `missed`
 * when that load holds no review at its place, `applied` once the load was
 * sent a prop decision's value and the job that sent it succeeded (the
 * engine says nothing more of a value: a document dated after the decision
 * still beats it), `unconfirmed` when the job that applies it failed before
 * saying what became of it (it may or may not be written or sent, and no job
 * is coming; approving it again finishes it while its review is still in the
 * load, and if the claim was written there is no review left to approve,
 * only the fact; choosing a value again finishes a value, as the end of the
 * ontology's next job does), and empty when the load read it as it was
 * created and no job has said what became of it. A withdraw is `pending`
 * until the engine takes the approval back, then `withdrawn` (the claim is
 * held again, or, held for a conflict with a document since removed, stays
 * written as its document's own statement), `not_written` (the load held
 * nothing the approval wrote), `refused` (what it wrote stays: `differs`,
 * `too_large`, or a backend reason), or `unconfirmed`: no word came, with
 * `job_failed` (the ontology's next job sends it again), `document_failed`
 * (the next approval or take-back in its document does) or `not_replayed`
 * (its document's saved reading can't be reused: no word can come while the
 * load is current, and the next load won't write the approval).
 */
export type DecisionApplied = {
  status?:
    | "pending"
    | "written"
    | "refused"
    | "missed"
    | "applied"
    | "unconfirmed"
    | "withdrawn"
    | "not_written"
    | "";
  reason?: string;
  at?: string | null;
  // Of a release: removing it takes it back from the current load, which may
  // have written it (the backend's one rule); otherwise removing only drops it.
  takesBack?: boolean;
};
export type FoundryReviewDecision = ReviewDecision & {
  id: string;
  decidedByUserId?: string;
  decidedAt?: string | null;
  // Unset for a decision the current load's list doesn't hold.
  applied?: DecisionApplied | null;
  // How the review queue showed the card it was made on; unset (or empty)
  // for a decision made anywhere else.
  drawn?: ReviewDrawn | "";
};
/**
 * How the review queue showed a card: in its order of the facts each
 * decision writes, or drawn at random from a score band, which measures
 * precision.
 */
export type ReviewDrawn = "ranked" | "random";
export type SettleReviewRequest = {
  decision: FoundryReviewChoice;
  // A held claim's decision drawn at random is kept as a label of the claim
  // too, with the score it was read at.
  drawn?: ReviewDrawn;
};
export type ReviewDecisionResponse = { decision: FoundryReviewDecision };
// POST .../ontologies/{ontologyId}/reviews:batchSettle: up to 100 reviews of
// the current load (`loadId`) settled in one transaction, each as :settle
// settles one, ranked. Invalid fields, two items deciding one thing, another
// current load or a graph that can't be read refuse the whole batch; any
// other refusal is its item's. With `expectOpen`, an item whose card another
// person decided is refused (DECIDED), never replacing their decision.
export type FoundryReviewSettleItem = {
  reviewId: string;
  decision: FoundryReviewChoice;
};
export type BatchSettleReviewsRequest = {
  loadId: string;
  items: FoundryReviewSettleItem[];
  expectOpen?: boolean;
};
/**
 * Why an item was refused: the load or the review reads differently now
 * (STALE: read the cards again), another person decided it (DECIDED), the
 * ontology holds the most value decisions a load takes (FULL), the choice
 * can't settle the review (INVALID), or the load holds no such review
 * (NOT_FOUND: read the cards again).
 */
export type ReviewSettleRefusalReason =
  | "STALE"
  | "DECIDED"
  | "FULL"
  | "INVALID"
  | "NOT_FOUND";
export type FoundryReviewSettleRefusal = {
  reason?: `FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_${ReviewSettleRefusalReason | "UNSPECIFIED"}`;
  // A sentence for people; never parsed.
  message?: string;
  // DECIDED only: the decision that decided it.
  decided?: FoundryReviewDecision;
};
// One an item, in the items' order: the decision saved, or why not.
export type FoundryReviewSettleResult = {
  reviewId: string;
  decision?: FoundryReviewDecision;
  refused?: FoundryReviewSettleRefusal;
};
export type BatchSettleReviewsResponse = {
  results?: FoundryReviewSettleResult[];
};
// Making a version current drops the decisions it doesn't take, but keeps a
// resolve of a type it keeps whose entityKey its key no longer reads: the
// next load reviews that name again, and settling it replaces the decision.
export type ListReviewDecisionsResponse = {
  decisions?: FoundryReviewDecision[];
  nextPageToken?: string;
};
export type DeleteReviewDecisionResponse = Record<string, never>;
// POST and GET .../ontologies/{ontologyId}/review-labels: a person's word on
// a claim at its place, kept to measure precision and read into nothing
// else. A held claim's (claimKey and statementHash) is kept as its decision
// of the queue's random slice is saved; an accepted fact's quote (factKey)
// is labelled here. A re-check is a second person's word on a decision of a
// held claim or on someone else's label of a fact: `against` is the verdict
// it checks. One label per person and claim: saying it again replaces it.
export type ReviewVerdict = "right" | "wrong";
export type FoundryReviewLabel = {
  id: string;
  drawn: "random" | "recheck";
  docId: string;
  claimSection?: number;
  claimStart?: number;
  claimEnd?: number;
  claimKey?: string;
  statementHash?: string;
  factKey?: string;
  link?: string;
  // The verifier's score as the claim was read; unset when it had none.
  confidence?: number;
  verdict: ReviewVerdict;
  decisionId?: string;
  against?: ReviewVerdict;
  loadId?: string;
  decidedByUserId?: string;
  decidedAt?: string | null;
};
/** An accepted fact's quote in the current load, as its evidence holds it. */
export type LabelFact = {
  docId: string;
  section: number;
  start: number;
  end: number;
  factKey: string;
};
// A claim drawn at random (a fact's quote, or a held claim of the current
// load by its review), or a second person's re-check of a decision on a
// held claim or of another's label drawn at random.
export type SettleReviewLabelRequest = { verdict: ReviewVerdict } & (
  | { fact: LabelFact; drawn: "random" }
  | { reviewId: string; drawn: "random" }
  | { decisionId: string; drawn: "recheck" }
  | { labelId: string; drawn: "recheck" }
);
export type ReviewLabelResponse = { label: FoundryReviewLabel };
export type ListReviewLabelsResponse = {
  labels?: FoundryReviewLabel[];
  nextPageToken?: string;
};

// ---------------------------------------------------------------- Ontology: review cards
// The review walk's cards, kept by the graph worker's index of each live
// load (backend/ontology/reviewcards): one card a decision, its reviews read from the
// load by key. A card is open while no decision decides it and no spot
// check drew it.

/**
 * GET .../foundry/review-summary: each current load's open cards to decide,
 * and each staged load's (writing, ready or partial; one being written is
 * indexing).
 */
export type FoundryReviewSummary = {
  ontologyId: string;
  loadId: string;
  // Open cards to decide, at most 10,000; `more` says there are more.
  open?: number;
  more?: boolean;
  // The index is still being built: `open` may be too low.
  indexing?: boolean;
};
// A restricted member gets none.
export type GetFoundryReviewSummaryResponse = {
  ontologies?: FoundryReviewSummary[];
  staged?: FoundryReviewSummary[];
};
export type FoundryReviewLane =
  | "FOUNDRY_REVIEW_LANE_UNSPECIFIED"
  | "FOUNDRY_REVIEW_LANE_DECIDE"
  | "FOUNDRY_REVIEW_LANE_FYI";
export type FoundryReviewCardKind =
  | "FOUNDRY_REVIEW_CARD_KIND_NAME"
  | "FOUNDRY_REVIEW_CARD_KIND_CLAIM"
  | "FOUNDRY_REVIEW_CARD_KIND_VALUE";
/** A held claim, approved or rejected on its own. */
export type FoundryReviewClaimCard = {
  reviewKey: string;
  // 0.9, 0.8, 0.7, 0.6, low or none.
  band: string;
  // The saved decisions at its place, none of which decides it.
  decisions?: FoundryReviewDecision[];
};
/** A name of a document: every review of it shares one resolve decision. */
export type FoundryReviewNameCard = {
  // The review its choice settles.
  reviewKey: string;
  // The settling review first, then up to 199 more in document order.
  reviewKeys?: string[];
  // Every review of the name in the document.
  reviewCount?: number;
  // Accepted claims it blocks.
  blocked?: number;
  // Open held claims that wait on it.
  held?: FoundryReviewClaimCard[];
  type: string;
  normName: string;
};
export type FoundryReviewValueCard = { reviewKey: string };
export type FoundryReviewCard = {
  // The SHA-256 of its decision's identity, in hexadecimal.
  cardId: string;
  lane?: FoundryReviewLane;
  docId: string;
  // The facts its decisions write.
  facts?: number;
  // Founder's model's suggestion, on a name or value card the rules leave
  // undecided; shown only while the card offers what it was offered.
  modelAdvice?: FoundryReviewModelAdvice;
} & (
  | { name: FoundryReviewNameCard; claim?: never; value?: never }
  | { claim: FoundryReviewClaimCard; name?: never; value?: never }
  | { value: FoundryReviewValueCard; name?: never; claim?: never }
);
/** The resolve decisions of one name across the ontology's documents. */
export type FoundryReviewNameDecisions = {
  type: string;
  normName: string;
  total?: number;
  // How many different choices (an entity each, or not in the data).
  choices?: number;
  // The newest, at most 20, with what became of each in the current load.
  newest?: FoundryReviewDecision[];
};
export type FoundryReviewPrecision = {
  bands?: { band: string; right?: number; total?: number }[];
  rechecksAgreed?: number;
  rechecksTotal?: number;
};
// GET .../ontologies/{ontologyId}/review-cards: 50 open cards a page in the
// walk's order; FAILED_PRECONDITION without a current load, or for a token
// of another load.
export type ListFoundryReviewCardsResponse = {
  loadId: string;
  // More cards may come, and the walk isn't done when it runs out.
  indexing?: boolean;
  cards?: FoundryReviewCard[];
  names?: FoundryReviewNameDecisions[];
  // The first page only.
  precision?: FoundryReviewPrecision;
  nextPageToken?: string;
};
/**
 * v1FoundryReviewModelAdvice: Founder's model's pick of one of a card's
 * choices, with a plain-text rationale (at most 300 characters, sanitized)
 * and the quotes it cites. Unmeasured and never batched; `offered` are the
 * card's choices when it was written.
 */
export type FoundryReviewModelAdvice = {
  choice?: FoundryReviewChoice;
  rationale?: string;
  cites?: FoundryReviewCite[];
  offered?: FoundryReviewChoice[];
};
/** v1FoundryReviewCite: a place in a document a suggestion cites. */
export type FoundryReviewCite = { docId?: string; span?: FoundryReviewSpan };
/** A place in a document: int64s, as strings. */
export type FoundryReviewSpan = {
  section?: string;
  start?: string;
  end?: string;
};
/** A spot check of a load, at its place: a held claim or a fact's quote. */
export type FoundryReviewDraw = {
  seq: string;
  band: string;
  docId: string;
  span?: FoundryReviewSpan;
  link?: string;
  confidence?: number;
  // Someone labelled its place at random, in any load.
  done?: boolean;
} & (
  | {
      held: {
        claimKey: string;
        statementHash: string;
        // Empty once its card is gone (its approval written).
        reviewKey?: string;
      };
      quote?: never;
    }
  | { quote: { factKey: string }; held?: never }
);
export type FoundryReviewRecheck =
  | { decision: FoundryReviewDecision; label?: never }
  | { label: FoundryReviewLabel; decision?: never };
// GET .../review-spot-checks (read only) and POST .../review-spot-checks:draw
// ({loadId}, the current load's; tops the draws up to five undone).
export type FoundryReviewSpotChecksResponse = {
  loadId: string;
  draws?: FoundryReviewDraw[];
  // Someone else's decisions and labels the caller may re-check.
  rechecks?: FoundryReviewRecheck[];
  // The decisions and labels at the drawn places, any load's labels.
  decisions?: FoundryReviewDecision[];
  labels?: FoundryReviewLabel[];
};
export type DrawFoundryReviewSpotChecksRequest = { loadId: string };

// ---------------------------------------------------------------- Ontology: suggestions
// GET .../ontologies/{ontologyId}/heal-findings and POST
// .../heal-findings/{fingerprint}:dismiss: what audits of the ontology's
// current load found its ontology and mappings lack (self-healing), as the
// backend's foundry-heal-worker stored them. The list is the top 20 open
// ones by support; a dismissal holds until an audit finds twice the support,
// or a spelling it wasn't dismissed with.

/**
 * v1FoundryHealFinding. `findingJson` is the ontology agent's Finding
 * (audit_result.json `$defs/Finding`), its backing summed over the load:
 * parse it without trust (areas/suggestions/model.ts). `kind` and `status`
 * are the engine's and the backend's words; a later contract adds kinds.
 */
export type FoundryHealFinding = {
  fingerprint: string;
  // unmatched, unresolved, clash, row_errors, source_drift, or a later kind.
  kind: string;
  // open, dismissed or superseded.
  status: string;
  // int64 as strings: reviews (a row finding's rows), and documents.
  support?: string;
  sources?: string;
  loadId?: string;
  baseVersionId?: string;
  findingJson: string;
  dismissedByUserId?: string;
  supportAtDismissal?: string;
  // Where its Add this link stands in the current load; unset for a finding
  // that names no relationship to add.
  state?: FoundryHealFindingState;
};
/** v1FoundryHealVersion: a version, by id and number (int64 as a string). */
export type FoundryHealVersion = { versionId?: string; version?: string };
/** v1FoundryFoldWhy: what needs a new load, as the engine or Foundry says it. */
export type FoundryFoldWhy = { kind?: string; item?: string };
/**
 * v1FoundryHealFill: the fill of the documents behind a finding's reviews
 * with the link the load gained (int64s as strings, dollars as numbers).
 */
export type FoundryHealFill = FoundryHealVersion & {
  linksAdded?: string[];
  docsOwed?: string;
  docsDone?: string;
  docsLeft?: string;
  reviewsResolved?: string;
  factsAdded?: string;
  spentUsd?: number;
  capUsd?: number;
  // When a paused fill resumes.
  pausedUntil?: string;
  // stopped's reason: cap_reached, model_unavailable, dismissed or
  // load_replaced.
  stopReason?: string;
  // Of docsDone, those refused, which kept their reviews.
  docsRefused?: string;
};
/**
 * v1FoundryHealFindingState: one of open (nothing done), covered (a version
 * adds the link and isn't current), moving (the current load moves to it),
 * moved (it did, gaining linksAdded), needsLoad (it can't, for why), and
 * the fill after a move: applying, fixed and stopped.
 */
export type FoundryHealFindingState = {
  open?: Record<string, never>;
  covered?: FoundryHealVersion;
  moving?: FoundryHealVersion;
  // fillPending: self-healing fills the reviewed documents next.
  moved?: FoundryHealVersion & { linksAdded?: string[]; fillPending?: boolean };
  needsLoad?: FoundryHealVersion & { why?: FoundryFoldWhy[] };
  applying?: FoundryHealFill;
  fixed?: FoundryHealFill;
  stopped?: FoundryHealFill;
};
/** v1FoundryHealRun: one audit of a load. */
export type FoundryHealRun = {
  id: string;
  loadId?: string;
  // running, complete, incomplete (even a page of one document ran out of
  // time, the run did, or a graph job changed the load: nothing was stored,
  // and a later run audits again) or failed.
  status: string;
  pages?: number;
  cuts?: number;
  startedAt?: string;
  finishedAt?: string;
  // Whether it audited the load's rows: a complete run does when the load's
  // report holds them.
  rowsMeasured?: boolean;
};
export type ListHealFindingsResponse = {
  findings?: FoundryHealFinding[];
  lastRun?: FoundryHealRun;
  // The newest complete audit, of whichever load.
  lastCompleteRun?: FoundryHealRun;
  // Whether this Foundry audits loads (foundry.heal.enabled); false or unset,
  // no audit runs.
  enabled?: boolean;
};
export type HealFindingResponse = { finding: FoundryHealFinding };

// ---------------------------------------------------------------- Ontology: workflows
// .../ontologies/{ontologyId}/workflows: an agent's task over the ontology.
// Each run of one (started by the agent's MCP or HTTP calls, never by the
// site) records the agent's request (input), every read, question, send and
// upload it makes with the run's id, and its answer (output). The site
// creates, lists and deletes workflows and reads their runs.

/** v1FoundryWorkflow. */
export type FoundryWorkflow = {
  id: string;
  ontologyId?: string;
  name: string;
  description?: string;
  createdByUserId?: string;
  createdAt?: string;
  // int64 as strings: its runs kept (the newest 1,000), and of those the
  // finished ones.
  runs?: string;
  finishedRuns?: string;
  // When its newest run started; absent before any.
  lastRunAt?: string;
  // Its runs' assessments that are done, by verdict; a verdict no run has
  // is absent.
  verdicts?: FoundryWorkflowVerdictCount[];
  // The automation whose runs it records, for a workflow Foundry made (one
  // of each ontology an automation uses): only Foundry starts and finishes
  // its runs, and it is deleted only once the automation is. Missing for a
  // person's workflow.
  automation?: FoundryWorkflowAutomation | null;
};
/** v1FoundryWorkflowAutomation: the automation a workflow Foundry made records the runs of. */
export type FoundryWorkflowAutomation = {
  automationId: string;
  // Its name, as the workflow keeps it.
  name?: string;
  // Deleted since: the workflow keeps its runs as history.
  deleted?: boolean;
};
/** v1FoundryWorkflowVerdictCount. */
export type FoundryWorkflowVerdictCount = {
  verdict: string;
  // int64 as a string.
  runs?: string;
};
/**
 * v1FoundryWorkflowAssessment: a finished run's assessment by the ontology
 * agent's Assess (contract 4.15.0). `assessmentJson` is the engine's
 * Assessment (assess_result.json `$defs/Assessment`): parse it without trust
 * (areas/workflows/model.ts).
 */
export type FoundryWorkflowAssessment = {
  // queued, running, done, failed or skipped (the month's budget spent, or
  // a run queued before ones without a call went unassessed).
  status: string;
  // Once done: essential, helpful, marginal, unused or misleading.
  verdict?: string;
  assessmentJson?: string;
  // The calls whose results were left out to fit the model.
  leftOut?: number[];
  // Failed, skipped, or queued for a retry: why, for a person.
  error?: string;
  // int64 as a string, in millionths of a US dollar.
  usdMicros?: string;
  queuedAt?: string;
  finishedAt?: string;
};
/** v1FoundryWorkflowRunCounts: what a run recorded, at most 1,000 calls. */
export type FoundryWorkflowRunCounts = {
  accesses?: number;
  reads?: number;
  questions?: number;
  sends?: number;
  uploads?: number;
  // The pieces its sends carried.
  pieces?: number;
  // Reads stored without their result (over 256 KiB, or past the run's
  // 4 MiB).
  resultsOmitted?: number;
};
/** v1FoundryWorkflowRun. */
export type FoundryWorkflowRun = {
  id: string;
  workflowId?: string;
  // open (it records calls made with its id) or finished.
  status: string;
  // The request: empty until sent. The answer: empty while open.
  input?: string;
  output?: string;
  startedByUserId?: string;
  startedByServiceCredentialId?: string;
  startedAt?: string;
  finishedAt?: string;
  counts?: FoundryWorkflowRunCounts;
  // Once it finished, where assessments are on.
  assessment?: FoundryWorkflowAssessment;
  // The automation's run it records, for a run Foundry started (its
  // workflow's `automation` names the automation; started by its owner).
  automationRunId?: string;
};
/** v1FoundryWorkflowRead: a read of a load and what it returned. */
export type FoundryWorkflowRead = {
  loadId?: string;
  // The reads asked (read_request.json `reads` items), as sent.
  readsJson?: string;
  // The result returned (read_result.json); empty when left out.
  resultJson?: string;
  resultOmitted?: boolean;
};
/** v1FoundryWorkflowQuestion: its answer and steps are the question's. */
export type FoundryWorkflowQuestion = { loadId?: string; questionId?: string };
/** v1FoundryWorkflowSend: a send to an API source. */
export type FoundryWorkflowSend = {
  connectorId?: string;
  // int64 as a string: the send's number in its source.
  seq?: string;
  pieceIds?: string[];
};
/** v1FoundryWorkflowUpload: a document whose upload completed. */
export type FoundryWorkflowUpload = { documentId?: string; setId?: string };
/**
 * v1FoundryWorkflowInsightTotals: what a window's runs came to. `helped`
 * counts essential and helpful verdicts, `used` runs with a call to the
 * ontology; claims are done assessments'. Counts are int32 (numbers);
 * `assessmentUsdMicros` is int64 (a string).
 */
export type FoundryWorkflowInsightTotals = {
  runs?: number;
  open?: number;
  finished?: number;
  assessed?: number;
  helped?: number;
  used?: number;
  verdicts?: FoundryWorkflowVerdictCount[];
  claimsSupported?: number;
  claimsUnsupported?: number;
  claimsContradicted?: number;
  reads?: number;
  questions?: number;
  sends?: number;
  uploads?: number;
  assessmentUsdMicros?: string;
  gapKinds?: { kind?: string; runs?: number }[];
  // Finished runs that made no call to the ontology: counted here alone,
  // not in assessed, helped, verdicts, claims or gapKinds.
  neverCalled?: number;
};
/** v1FoundryWorkflowInsightDay: one UTC day, YYYY-MM-DD. */
export type FoundryWorkflowInsightDay = {
  date?: string;
  totals?: FoundryWorkflowInsightTotals;
};
/**
 * v1FoundryWorkflowInsightFunnel: each step the runs of the one before that
 * went on: started, finished, used (called the ontology), assessed, helped.
 */
export type FoundryWorkflowInsightFunnel = {
  started?: number;
  finished?: number;
  used?: number;
  assessed?: number;
  helped?: number;
};
/** v1FoundryWorkflowInsightIssue: a recurring gap (with its kind) or suggestion. */
export type FoundryWorkflowInsightIssue = {
  kind?: string;
  text?: string;
  runs?: number;
  lastRunId?: string;
  lastWorkflowId?: string;
  lastAt?: string;
  workflowIds?: string[];
};
/** v1FoundryWorkflowInsightSegment: one who started runs, or one workflow. */
export type FoundryWorkflowInsightSegment = {
  principal?: FoundryPrincipal;
  workflowId?: string;
  totals?: FoundryWorkflowInsightTotals;
  dailyRuns?: number[];
  lastRunAt?: string;
  topGap?: string;
  // Of who started runs: the automation Foundry started them for (its owner
  // is `principal`), counted apart from what its owner started themselves;
  // `workflowId` is its workflow, which filters to them.
  automation?: FoundryWorkflowAutomation | null;
};
/**
 * v1FoundryWorkflowInsights: GET .../ontologies/{ontologyId}/workflows:insights
 * ?days=&workflowId=&startedBy.kind=&startedBy.id=. The window's runs by the
 * day they started (`from`, YYYY-MM-DD, and `days`), the window before it,
 * the funnel, recurring gaps and suggestions, and the same by who started
 * them and by workflow (the latter only without `workflowId`).
 */
export type FoundryWorkflowInsights = {
  from?: string;
  days?: number;
  totals?: FoundryWorkflowInsightTotals;
  previous?: FoundryWorkflowInsightTotals;
  series?: FoundryWorkflowInsightDay[];
  funnel?: FoundryWorkflowInsightFunnel;
  gaps?: FoundryWorkflowInsightIssue[];
  suggestions?: FoundryWorkflowInsightIssue[];
  agents?: FoundryWorkflowInsightSegment[];
  workflows?: FoundryWorkflowInsightSegment[];
  truncated?: boolean;
};

/**
 * v1FoundryWorkflowAccess: one call a run recorded, by its place in the run;
 * exactly one of read, question, send and upload (the proto's oneof).
 */
export type FoundryWorkflowAccess = {
  seq: number;
  at?: string;
  read?: FoundryWorkflowRead;
  question?: FoundryWorkflowQuestion;
  send?: FoundryWorkflowSend;
  upload?: FoundryWorkflowUpload;
};
export type CreateFoundryWorkflowRequest = {
  name: string;
  description?: string;
  clientToken?: string;
};
export type FoundryWorkflowResponse = { workflow: FoundryWorkflow };
export type ListFoundryWorkflowsResponse = {
  workflows?: FoundryWorkflow[];
  nextPageToken?: string;
};
export type StartFoundryWorkflowRunRequest = {
  input?: string;
  clientToken?: string;
};
export type FinishFoundryWorkflowRunRequest = {
  input?: string;
  output: string;
};
export type FoundryWorkflowRunResponse = { run: FoundryWorkflowRun };
export type ListFoundryWorkflowRunsResponse = {
  runs?: FoundryWorkflowRun[];
  nextPageToken?: string;
};
export type ListFoundryWorkflowRunAccessesResponse = {
  accesses?: FoundryWorkflowAccess[];
  // Whether accesses follow the last one returned (after_seq pages them).
  more?: boolean;
};

// ---------------------------------------------------------------- People enrichment
// GET and PATCH /v1/workspaces/{workspaceId}/foundry/enrichment and POST
// .../ontologies/{ontologyId}/loads/{id}:stop-enrichment. An owner allows
// People enrichment for the workspace with a monthly credit cap; a load of a
// version whose mappings.toml has an [enrichments] item then looks the
// people of one type up on context.dev before its tables load, and applies
// the profiles found with them.

/**
 * v1FoundryEnrichmentAvailability: DISABLED while Helix has lookups off for
 * the stamp (loads still apply profiles found before), PRO_REQUIRED on Free,
 * UNSPECIFIED (or unset) while Helix can't read the workspace's plan
 * (turning it off still works).
 */
export type FoundryEnrichmentAvailability =
  | "FOUNDRY_ENRICHMENT_AVAILABILITY_UNSPECIFIED"
  | "FOUNDRY_ENRICHMENT_AVAILABILITY_DISABLED"
  | "FOUNDRY_ENRICHMENT_AVAILABILITY_PRO_REQUIRED"
  | "FOUNDRY_ENRICHMENT_AVAILABILITY_AVAILABLE";

/** v1FoundryEnrichment: the workspace's setting and this month's credits. */
export type FoundryEnrichment = {
  availability?: FoundryEnrichmentAvailability;
  // The owner's consent: without it loads look nobody up and apply no
  // profiles, and the ontology agent never proposes enrichment.
  enabled?: boolean;
  // int64 credits in the calendar month (UTC): the cap (0 until an owner
  // sets it), what was charged (unanswered calls included), and what a
  // running load holds back.
  monthlyCreditCap?: string;
  creditsUsed?: string;
  creditsReserved?: string;
  // When the month's charges start again from 0: the first of next month.
  capResetsAt?: string | null;
  // The Helix user ID of the owner who turned it on, and when; unset while
  // it is off.
  enabledBy?: string;
  enabledAt?: string | null;
  // int32: ontologies whose enriched values a clean load has still to
  // remove since the owner turned it off; Helix starts those loads.
  purgesPending?: number;
};

/** helixwfev1FoundryEnrichmentResponse: GET, and PATCH's answer. */
export type FoundryEnrichmentResponse = { enrichment?: FoundryEnrichment };

/**
 * v1WfeServiceUpdateFoundryEnrichmentBody: PATCH, owners only. Every change
 * is kept with the notice the owner was shown (`noticeVersion`, required, at
 * most 32 characters). Turning it on needs Helix's flag (FAILED_PRECONDITION)
 * and Foundry Pro (FAILED_PRECONDITION, reason FOUNDRY_PRO_REQUIRED); turning
 * it off is always allowed, cancels running lookups, deletes the stored
 * profiles and loads each ontology that applied some again without them.
 */
export type UpdateFoundryEnrichmentRequest = {
  enabled: boolean;
  // int64, at most 100,000.
  monthlyCreditCap: string;
  noticeVersion: string;
};

/**
 * v1FoundryLoadEnrichment.status: preparing while the load finds its people,
 * queued until the enrichment worker claims it (a lookup slot), running
 * while it looks people up, then how it ended. `off`: the workspace's consent
 * was off, so no profiles apply; `failed`: the profiles found before apply;
 * `cancelled`: consent was turned off or the ontology deleted meanwhile, and
 * nothing was published.
 */
export type FoundryLoadEnrichmentStatus =
  | "preparing"
  | "queued"
  | "running"
  | "done"
  | "partial"
  | "off"
  | "failed"
  | "cancelled";

/**
 * v1FoundryLoadEnrichment.stoppedBy, set on a `partial` step only: the credit
 * cap, context.dev (out of credits, or not answering), its time limit, no
 * free lookup slot, someone stopped it (the WFE doesn't say who), the
 * workspace left Pro, or Helix paused lookups. The rest are looked up on the
 * next load.
 */
export type FoundryEnrichmentStop =
  | "cap"
  | "provider_credits"
  | "provider"
  | "time"
  | "busy"
  | "stopped"
  | "pro"
  | "flag";

/**
 * v1FoundryLoadEnrichment: a load's People enrichment step. Every count is
 * int64: `people` = `skipped` + `carried` + `toLookUp`.
 */
export type FoundryLoadEnrichment = {
  status?: FoundryLoadEnrichmentStatus;
  stoppedBy?: FoundryEnrichmentStop;
  // Everyone of the enriched type the tables hold; those left out
  // (`skipped`: no full name, or no usable email or LinkedIn URL); and those
  // who lost a clue another person holds too.
  people?: string;
  noName?: string;
  noClue?: string;
  skipped?: string;
  shared?: string;
  // Reused from an earlier load, at no cost.
  carried?: string;
  // To be looked up this load, and how far it got: matches found, held back
  // by the checks, not found, and unanswered (charged, not resent). A step
  // that published after its load stopped waiting for it (past its deadline
  // and the grace) counts what it found then, though the load applied only
  // the profiles found before: `applied` and `unmatched` say what it applied.
  toLookUp?: string;
  lookedUp?: string;
  found?: string;
  held?: string;
  notFound?: string;
  uncertain?: string;
  // Credits charged, unanswered calls included.
  credits?: string;
  // The profiles the load applied that bound their person, and those that
  // bound no one (the person changed since the lookup); 0 until its tables
  // are in.
  applied?: string;
  unmatched?: string;
  publishedAt?: string | null;
};

/** WfeServiceStopFoundryLoadEnrichmentBody's answer: the load, stopping. */
export type StopLoadEnrichmentResponse = LoadResponse;

/**
 * The agent's measure of an enrichment item's clues over the tables it
 * drafted from (stored JSON, snake_case): people of the type, those with a
 * usable email or LinkedIn URL, each clue's count, those without a full name,
 * and values two people share or one person has two of.
 */
export type AgentEnrichmentClues = {
  people: number;
  usable: number;
  email: number;
  linkedin_url: number;
  no_name: number;
  shared: number;
  conflicting: number;
};

// ---------------------------------------------------------------- AI models
// GET and PUT /v1/workspaces/{workspaceId}/foundry/ai: where a workspace's
// model calls go (drafting ontologies, reading documents, answering
// questions, naming generations). Unset `active` is the deployment's
// default: Helix's Claude when hosted, the install's provider (or none)
// locally: the one its .env names (FOUNDRY_AI_PROVIDER), else the one it
// found on its machine (`detected`). An owner's save is tested before it is
// used (`pending`); the setting in force stays until the test passes.
// Hosted, bringing a key needs Foundry Pro or Max (FAILED_PRECONDITION,
// reason FOUNDRY_PRO_REQUIRED); a local install always may. Model work while
// the setting resolves to none (a local install without a default) is
// FAILED_PRECONDITION with reason FOUNDRY_AI_NOT_CONFIGURED: generating,
// asking and completing an upload.
// A local install's only (FAILED_PRECONDITION elsewhere):
// - POST .../foundry/ai/detect, body {}: looks again for the install's
//   default, answering as GET does; FAILED_PRECONDITION too where its .env
//   names its default.
// - GET .../foundry/ai/ollama-models?baseUrl=<url>: the models an Ollama
//   server has; INVALID_ARGUMENT for an address a save would refuse.

/**
 * v1FoundryAIKind: every kind is declared; a deployment offers those its
 * agent implements (FoundryAi.offered).
 */
export type FoundryAiKind =
  | "FOUNDRY_AI_KIND_UNSPECIFIED"
  | "FOUNDRY_AI_KIND_ANTHROPIC"
  | "FOUNDRY_AI_KIND_OPENAI"
  | "FOUNDRY_AI_KIND_AZURE_OPENAI"
  | "FOUNDRY_AI_KIND_BEDROCK"
  | "FOUNDRY_AI_KIND_OLLAMA"
  | "FOUNDRY_AI_KIND_OPENAI_COMPATIBLE"
  | "FOUNDRY_AI_KIND_COHERE";
/** The kinds a provider can be: every FoundryAiKind but UNSPECIFIED. */
export type FoundryAiProviderKind = Exclude<
  FoundryAiKind,
  "FOUNDRY_AI_KIND_UNSPECIFIED"
>;

/** v1FoundryAICompatAPI: the API an OpenAI-compatible server speaks. */
export type FoundryAiCompatApi =
  | "FOUNDRY_AI_COMPAT_API_UNSPECIFIED"
  | "FOUNDRY_AI_COMPAT_API_CHAT_COMPLETIONS"
  | "FOUNDRY_AI_COMPAT_API_RESPONSES";

/**
 * v1FoundryAIProvider: one message per kind, holding that kind's endpoint
 * settings and never a key. Exactly one is set. int64 fields are strings.
 */
export type FoundryAiProvider = {
  anthropic?: Record<string, never>;
  openai?: Record<string, never>;
  // https://<resource>.openai.azure.com, normalized to .../openai/v1.
  azureOpenai?: { endpoint?: string };
  // An AWS region, like us-east-1.
  bedrock?: { region?: string; fips?: boolean };
  // Cohere's API, through its OpenAI-compatible Chat Completions.
  cohere?: Record<string, never>;
  // The context window models load with; "0" or unset is 65536.
  ollama?: { baseUrl?: string; contextTokens?: string };
  // baseUrl includes its /v1. maxCallsInFlight is a uint32, so a JSON number
  // (the swagger's int64 format is how it writes every uint32); 0 or unset
  // is 4.
  openaiCompatible?: {
    baseUrl?: string;
    api?: FoundryAiCompatApi;
    maxCallsInFlight?: number;
  };
};

/**
 * v1FoundryAIRates: US dollars per million tokens, as decimal strings with
 * at most three decimals ("0.075"); cached input empty when not priced apart.
 */
export type FoundryAiRates = {
  inputUsdPerMtok?: string;
  outputUsdPerMtok?: string;
  cachedInputUsdPerMtok?: string;
};

/**
 * v1FoundryAIModel's price, one of: Helix's price table for the model
 * (FAILED_PRECONDITION, reason FOUNDRY_AI_PRICE_REQUIRED, when it has none),
 * the table's row for another model of the kind (an Azure deployment's
 * underlying model, a Bedrock inference profile's), the owner's own rates,
 * or no cost counted (Ollama and OpenAI-compatible servers only).
 */
export type FoundryAiPrice =
  | { table: Record<string, never> }
  | { tableAs: string }
  | { rates: FoundryAiRates }
  | { free: Record<string, never> };

/** v1FoundryAIModel as the WFE answers it: a price left out is the table. */
export type FoundryAiModel = {
  name?: string;
  table?: Record<string, never>;
  tableAs?: string;
  rates?: FoundryAiRates;
  free?: Record<string, never>;
};

/**
 * v1FoundryAIModels: a model per task: drafting ontologies, answering
 * questions, reading documents and checking the facts read.
 */
export type FoundryAiModels = {
  draft?: FoundryAiModel;
  ask?: FoundryAiModel;
  extract?: FoundryAiModel;
  verify?: FoundryAiModel;
};
/** The tasks a workspace's models are chosen for. */
export type FoundryAiRole = keyof FoundryAiModels;

/** v1FoundryAIProbeState: where a saved provider is in its test. */
export type FoundryAiProbeState =
  | "FOUNDRY_AI_PROBE_STATE_UNSPECIFIED"
  | "FOUNDRY_AI_PROBE_STATE_QUEUED"
  | "FOUNDRY_AI_PROBE_STATE_RUNNING"
  | "FOUNDRY_AI_PROBE_STATE_PASSED"
  | "FOUNDRY_AI_PROBE_STATE_FAILED"
  // Replaced by a newer save, or by going back to the default, first.
  | "FOUNDRY_AI_PROBE_STATE_SUPERSEDED";

/** v1FoundryAIKey: whether a kind's calls carry an API key (Ollama's take none). */
export type FoundryAiKey =
  | "FOUNDRY_AI_KEY_UNSPECIFIED"
  | "FOUNDRY_AI_KEY_REQUIRED"
  | "FOUNDRY_AI_KEY_OPTIONAL"
  | "FOUNDRY_AI_KEY_NONE";

/** v1FoundryAIConfig: a provider an owner saved. */
export type FoundryAiConfig = {
  id: string;
  kind?: FoundryAiKind;
  provider?: FoundryAiProvider;
  models?: FoundryAiModels;
  // Which key it was saved with, e.g. sk-ant…4f2a; empty for none.
  keyHint?: string;
  // Whether the key is still stored: only the setting's and a pending one's are.
  hasKey?: boolean;
  probeState?: FoundryAiProbeState;
  // Why a failed test failed: an agent ModelFailure (AgentModelFailure) and
  // its check's ProbeDetail (AgentProbeDetail).
  probeFailure?: string;
  probeDetail?: string;
  // The task whose check failed first (draft, ask, extract, verify or
  // title), and what its provider said (at most 400 characters, never the
  // key); empty when unknown or when it said nothing.
  probeRole?: string;
  probeMessage?: string;
  createdAt?: string;
  createdByName?: string;
  // The provider as failure copy names it: "Claude", or a custom server's host.
  label?: string;
  // Whether the Assistant can run on it (its ask model's tool check, run once
  // the test passed while the Assistant is on). A failed check never fails
  // the setting; the Assistant refuses its turns, saying why.
  assistantCheck?: FoundryAiAssistantCheck;
};

/** v1FoundryAIAssistantCheck: what the Assistant's tool check of a setting found. */
export type FoundryAiAssistantCheck =
  // Not checked: the Assistant is off, the check couldn't run, or the test
  // hasn't passed. The Assistant runs on it.
  | "FOUNDRY_AI_ASSISTANT_CHECK_UNSPECIFIED"
  | "FOUNDRY_AI_ASSISTANT_CHECK_PASSED"
  // The provider refused the key on the Assistant's calls.
  | "FOUNDRY_AI_ASSISTANT_CHECK_AUTH"
  // The provider refused the request: a model it lacks there, or tools.
  | "FOUNDRY_AI_ASSISTANT_CHECK_REFUSED"
  // The model answered without calling the tool.
  | "FOUNDRY_AI_ASSISTANT_CHECK_NO_TOOL_CALL";

/** v1FoundryAIDefault: the deployment's provider. */
export type FoundryAiDefault = {
  kind?: FoundryAiKind;
  models?: FoundryAiModels;
  label?: string;
  // A local install's configured default (local/.env), tested once as
  // foundry starts, when that test failed: as FoundryAiConfig's probe*
  // say it. Empty when it passed, hasn't ended, or didn't run; it still runs.
  probeRole?: string;
  probeFailure?: string;
  probeDetail?: string;
  probeMessage?: string;
};

/**
 * v1FoundryAIOffer: a kind an owner may choose, with the models a save of it
 * gets where it names none (unset for a kind whose owner names every model).
 */
export type FoundryAiOffer = {
  kind?: FoundryAiKind;
  suggested?: FoundryAiModels;
  key?: FoundryAiKey;
};

/**
 * v1FoundryAIDetected: how a local install that names no default found one
 * on its machine, looking for an ANTHROPIC_API_KEY, then an OPENAI_API_KEY,
 * where it was started; an Ollama it reaches (the bundled one, then this
 * computer's) with a model that calls tools; LM Studio on this computer
 * serving a model.
 */
export type FoundryAiDetected = {
  // For the owner: what is used and why (with a `default`), or what was
  // looked for and how to set a provider up (without). Never a key.
  summary?: string;
  detectedAt?: string;
};

/** v1FoundryAI: a workspace's AI setting. */
export type FoundryAi = {
  // The provider in force; unset is the default.
  active?: FoundryAiConfig;
  // The deployment's provider; unset is none, which only a local install has.
  default?: FoundryAiDefault;
  // A save waiting for or in its test.
  pending?: FoundryAiConfig;
  // The newest save, when its test failed after the setting last changed.
  lastFailed?: FoundryAiConfig;
  offered?: FoundryAiOffer[];
  // Endpoints may be http and private addresses: a local install.
  privateHostsAllowed?: boolean;
  // Hosted, on a plan without own keys: saving one is refused
  // (FOUNDRY_PRO_REQUIRED) until the workspace is on Foundry Pro or Max.
  // Going back to the default never is.
  proRequired?: boolean;
  // A local install that names no default: how it found `default`, or that
  // it found none. Unset hosted, and where the install's .env names one.
  detected?: FoundryAiDetected;
  // Why a local install's named default (its .env's FOUNDRY_AI_PROVIDER)
  // can't be used, so `default` is unset. With `default` set, why the
  // extras beside it (FOUNDRY_AI_EXTRA_*_API_KEY) can't be, which it runs
  // without. Empty when all can, and hosted.
  defaultProblem?: string;
  // The models Founder's own worker may run a message on, on the setting in
  // force, the ask model first and default: the setting's models, and on
  // Claude, OpenAI and Amazon Bedrock the price table's other models of the
  // kind (Bedrock's under the ask model's inference profile); then, on the
  // deployment's default, the price table's models of each provider beside
  // it, each with its `kind`. Missing while the setting can't run model
  // work. A helper's thread offers its account's models instead.
  agentModels?: FoundryAgentModel[];
};

/** v1FoundryAIResponse: GET, PUT's and detect's answer. */
export type FoundryAiResponse = { ai?: FoundryAi };

/** v1FoundryOllamaModel: a model an Ollama server has pulled. */
export type FoundryOllamaModel = {
  name?: string;
  // Its size on disk, int64 as a string.
  sizeBytes?: string;
  // Like "4.0B"; empty when the server doesn't say.
  parameterSize?: string;
  // For the owner: why Foundry can't run on it, as a sentence; empty when
  // it can, or when the server can't say.
  unusable?: string;
};

/**
 * v1FoundryOllamaServer: what an Ollama server has, its models usable ones
 * first, the most capable first, then the rest by name.
 */
export type FoundryOllamaServer = {
  // Empty when it didn't answer.
  version?: string;
  // For the owner: why its models can't be listed, or can't be told apart
  // (a server too old to say which call tools), and how to fix it, as a
  // sentence; empty when they can.
  problem?: string;
  models?: FoundryOllamaModel[];
};

/** v1ListFoundryOllamaModelsResponse */
export type ListFoundryOllamaModelsResponse = { server?: FoundryOllamaServer };

/**
 * v1WfeServiceUpdateFoundryAIBody: PUT, owners only. Back to the default at
 * once, or a provider saved and tested before it is used. Unset models get
 * the kind's suggestions; a blank key keeps the setting's where it still
 * belongs to the endpoint. A model Helix can't price needs rates
 * (FOUNDRY_AI_PRICE_REQUIRED); saves are capped per hour (RESOURCE_EXHAUSTED).
 */
export type UpdateFoundryAiBody =
  | { useDefault: Record<string, never> }
  | {
      provider: FoundryAiProvider;
      models?: { [R in FoundryAiRole]?: { name: string } & FoundryAiPrice };
      apiKey?: string;
    };

/** ErrorInfo reasons of the AI routes and the model work they gate. */
export const FOUNDRY_AI_NOT_CONFIGURED = "FOUNDRY_AI_NOT_CONFIGURED";
export const FOUNDRY_AI_PRICE_REQUIRED = "FOUNDRY_AI_PRICE_REQUIRED";

// The engine's words for model failures (contract/ontology_agent
// probe_result.json), which a failed test's probeFailure and probeDetail
// carry, and the provider kinds its Ask events name.

/** ModelFailure: why a model call failed for good. */
export type AgentModelFailure =
  | "refused"
  | "unavailable"
  | "auth"
  | "permission"
  | "not_found"
  | "rate_limited"
  | "quota"
  | "context_too_long"
  | "unsupported"
  | "truncated"
  | "malformed"
  | "timeout"
  | "model_changed"
  | "private_host";

/** ProbeDetail: what a failed check saw. */
export type AgentProbeDetail =
  | "tools_rejected"
  | "tool_call_missing"
  | "schema_rejected"
  | "json_invalid"
  | "text_missing"
  | "context_too_small"
  | "unpriced"
  | "key_auth_disabled"
  | "network_restricted"
  | "api_unsupported"
  | "output_too_large"
  | "tpm_too_low"
  | "none";

/** ProviderKind: which API a model is reached through. */
export type AgentProviderKind =
  | "anthropic"
  | "openai"
  | "azure_openai"
  | "bedrock"
  | "ollama"
  | "openai_compatible";

// ---------------------------------------------------------------- Answers
// GET and PATCH /v1/workspaces/{workspaceId}/foundry/answer-settings: how a
// workspace's answers read. The ontology agent writes every answer of the
// workspace (the Analyst's, Founder's and agents' through the MCP) in its
// language, length and style note, read at each attempt of a question;
// agents' answer cards (the MCP App) draw compactly with compactWidgets, and
// agents connecting through the MCP are told the style in its instructions,
// when they next connect. It shapes how answers read, never what they say or
// cite. Every member, grantee and key reads it; only owners and admins
// change it (PERMISSION_DENIED otherwise). A PATCH writes the whole setting:
// language a BCP 47 tag of a known language (stored canonical, "fr-ca" as
// "fr-CA") or "", instruction one line of at most 300 characters once
// trimmed, without control characters, or ""; anything else is
// INVALID_ARGUMENT.

/** v1FoundryAnswerLength. UNSPECIFIED is standard, and never answered. */
export type FoundryAnswerLength =
  | "FOUNDRY_ANSWER_LENGTH_UNSPECIFIED"
  | "FOUNDRY_ANSWER_LENGTH_SHORT"
  | "FOUNDRY_ANSWER_LENGTH_STANDARD"
  | "FOUNDRY_ANSWER_LENGTH_DETAILED";

/** v1FoundryAnswerSettings: how a workspace's answers read. */
export type FoundryAnswerSettings = {
  // A canonical BCP 47 tag to answer in; missing or "" is the question's own.
  language?: string;
  length?: FoundryAnswerLength;
  // A note on style in the workspace's own words; missing or "" is none.
  instruction?: string;
  compactWidgets?: boolean;
  // Owners and admins.
  canChange?: boolean;
  // Unset until someone changed it.
  updatedByUserId?: string;
  updatedAt?: string | null;
};
/** GET and PATCH .../foundry/answer-settings. */
export type FoundryAnswerSettingsResponse = {
  settings?: FoundryAnswerSettings;
};
/** PATCH .../foundry/answer-settings, owners and admins: the whole setting. */
export type UpdateAnswerSettingsRequest = {
  language: string;
  length: FoundryAnswerLength;
  instruction: string;
  compactWidgets: boolean;
};

// ---------------------------------------------------------------- Access
// Routes under /v1/workspaces/{workspaceId}/foundry/access... (Foundry's
// source grants) and /v1/workspaces/{workspaceId}/service-credentials (the
// WFE's agents' keys). Owners and admins grant a principal (a member, a team
// or an agent's key) sources: a connector (its tables now and later, and the
// document sets it owns), one table, a document set, or People enrichment. A
// grantee reads the part of an ontology's current load its sources hold (all
// of it while every source that load holds is granted to it), and changes
// nothing: a restricted member (on every
// Foundry call while their role is member), a member without database query
// access on Ask's and the graph's reads, or an agent's key with grants.
// A workspace that grants nothing behaves as before. A member given sources,
// or on a team given any, is restricted to them, and stays so once they're
// taken away, until someone lifts it.

/** v1FoundryPrincipalKind */
export type FoundryPrincipalKind =
  | "KIND_UNSPECIFIED"
  | "KIND_USER"
  | "KIND_SERVICE_CREDENTIAL"
  | "KIND_TEAM";

/** v1FoundryPrincipal: who a grant is for. `id` is a user's, a key's or a team's. */
export type FoundryPrincipal = { kind?: FoundryPrincipalKind; id?: string };

/** v1FoundryAccessTargetKind */
export type FoundryAccessTargetKind =
  | "KIND_UNSPECIFIED"
  | "KIND_CONNECTOR"
  | "KIND_TABLE"
  | "KIND_DOCUMENT_SET"
  | "KIND_ENRICHMENT"
  | "KIND_WORKSPACE";

/**
 * v1FoundryAccessTarget: what one grant gives. A connector names
 * `connectorId`, a table `connectorId` and `table`, a set `documentSetId`,
 * and People enrichment and everything in the workspace (every connector,
 * table and document set, now and later, each as far as its source shares;
 * never People enrichment) nothing.
 */
export type FoundryAccessTarget = {
  kind?: FoundryAccessTargetKind;
  connectorId?: string;
  table?: string;
  documentSetId?: string;
};

/** v1FoundryAccessGrant */
export type FoundryAccessGrant = {
  id?: string;
  principal?: FoundryPrincipal;
  target?: FoundryAccessTarget;
  createdByUserId?: string;
  createdAt?: string;
};

/** FoundryLoadAccessInputsTable */
export type FoundryLoadAccessTable = { connectorId?: string; table?: string };
/**
 * FoundryLoadAccessInputsDocumentSet: a set the load's documents, table
 * files or review decisions' documents are in now, with the connector that
 * owns it, if one does. An empty `documentSetId` is a document in no set,
 * which nothing covers.
 */
export type FoundryLoadAccessSet = {
  documentSetId?: string;
  connectorId?: string;
};

/**
 * v1FoundryLoadAccessInputs: what a load holds, as far as grants go.
 * `uncoverable`: it was made before grants, or applies a review decision
 * whose documents weren't recorded; loading again makes it shareable.
 */
export type FoundryLoadAccessInputs = {
  tables?: FoundryLoadAccessTable[];
  documentSets?: FoundryLoadAccessSet[];
  enrichment?: boolean;
  uncoverable?: boolean;
};

/**
 * v1FoundryOntologyAccess: a live ontology's current load as grants see it,
 * and the principals whose own grants cover it (a team's members read it
 * through the team; they aren't listed).
 */
export type FoundryOntologyAccess = {
  ontologyId?: string;
  loadId?: string;
  inputs?: FoundryLoadAccessInputs;
  readers?: FoundryPrincipal[];
  // Those whose own grants hold only some of it, who read that part.
  partialReaders?: FoundryPrincipal[];
  // The subgraphs of the version the current load is read at, in name
  // order, as subgraph grants read them; none for a version that declares
  // none, or whose subgraphs can't be read.
  subgraphs?: FoundryOntologySubgraphAccess[];
  // The current version declares subgraphs and the current load isn't at
  // it: its label ("v4"), which a load makes grantable by subgraph.
  splitVersion?: string;
  // The current load's version applies People enrichment, whose profiles no
  // subgraph gives: they stay behind their own grant. Set only for a
  // version that declares subgraphs.
  enrichesPeople?: boolean;
};

/**
 * v1FoundryOntologySubgraphAccess: one subgraph of an ontology's current
 * load, as a grant of it reads. `targets` are the tables and document sets
 * it alone reads; `shared` those it reads with other subgraphs, which a
 * grant gives only with every subgraph that reads them. `uses` as its
 * version declares them; `types` the names of its types.
 */
export type FoundryOntologySubgraphAccess = {
  name?: string;
  description?: string;
  uses?: string[];
  targets?: FoundryAccessTarget[];
  shared?: FoundrySharedSource[];
  types?: string[];
};

/** v1FoundrySharedSource: a source several subgraphs read; `subgraphs` sorted. */
export type FoundrySharedSource = {
  target?: FoundryAccessTarget;
  subgraphs?: string[];
};

/** v1FoundrySubgraphRef: one subgraph of one ontology. */
export type FoundrySubgraphRef = { ontologyId?: string; subgraph?: string };

/**
 * v1FoundrySubgraphGrantState: what a subgraph grant gives at its
 * ontology's current load. Only ACTIVE and UNRESOLVED (some of its sources
 * gone, `unresolvedSources` of them) give anything; the others give nothing,
 * never everything. NOT_IN_VERSION applies again once a version declaring
 * the subgraph is current.
 */
export type FoundrySubgraphGrantState =
  | "FOUNDRY_SUBGRAPH_GRANT_STATE_UNSPECIFIED"
  | "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE"
  | "FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD"
  | "FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION"
  | "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED"
  | "FOUNDRY_SUBGRAPH_GRANT_STATE_UNREADABLE";

/**
 * v1FoundrySubgraphGrant: one subgraph an owner or admin granted a
 * principal. Each read expands it into the tables and document sets the
 * subgraph reads in the version of the ontology's current load; it is never
 * stored as source grants.
 */
export type FoundrySubgraphGrant = {
  id?: string;
  principal?: FoundryPrincipal;
  ontologyId?: string;
  subgraph?: string;
  createdByUserId?: string;
  createdAt?: string;
  state?: FoundrySubgraphGrantState;
  // UNRESOLVED only: how many of its sources are gone.
  unresolvedSources?: number;
};

/**
 * v1FoundryTeam: members hold the team's grants. Names are unique, 1 to 120
 * characters. `directory` is set on a team synced from a directory group:
 * its name and members are the group's, and only its grants change here.
 */
export type FoundryTeam = {
  id?: string;
  name?: string;
  memberUserIds?: string[];
  createdByUserId?: string;
  createdAt?: string;
  directory?: FoundryTeamDirectory;
};

/**
 * v1FoundryTeamDirectory: the directory group a synced team follows.
 * `provider` names the directory as people know it ("Okta"); `leftOutUserIds`
 * are the group's members the team leaves out while it holds grants (plain
 * members with raw access, whom its grants can't confine).
 */
export type FoundryTeamDirectory = {
  directoryId?: string;
  groupId?: string;
  provider?: string;
  leftOutUserIds?: string[];
};

/**
 * v1ListFoundryAccessResponse: GET .../foundry/access, owners and admins.
 * Grants oldest first; ontologies those with a current load; teams by name.
 */
export type ListFoundryAccessResponse = {
  grants?: FoundryAccessGrant[];
  ontologies?: FoundryOntologyAccess[];
  teams?: FoundryTeam[];
  restrictedUserIds?: string[];
  // The principals whose Usage permission is off; every other one has it
  // on. A member is refused it while they or any of their teams has it off.
  workflowsOff?: FoundryPrincipal[];
  // The service credentials whose Syncs permission is on; off for every
  // other principal.
  syncsOn?: FoundryPrincipal[];
  // The service credentials whose Sync status permission is on; off for
  // every other principal.
  syncStatusOn?: FoundryPrincipal[];
  // The principals limited to some ontologies; every other one reads
  // whatever ontology its grants give.
  ontologyLimits?: FoundryAccessOntologyLimit[];
  // Every subgraph grant, oldest first, with what each gives now; listed
  // also where granting by subgraph is off.
  subgraphGrants?: FoundrySubgraphGrant[];
  // Granting by subgraph is on (foundry.ontology.split_subgraphs): a save
  // may add subgraph grants. Off, those held still give and can be removed.
  subgraphGrantsOn?: boolean;
};

/**
 * v1FoundryAccessOntologyLimit: a principal limited to some ontologies, and
 * their ids, those deleted since included: one that names none, or only
 * deleted ones, reads none.
 */
export type FoundryAccessOntologyLimit = {
  principal?: FoundryPrincipal;
  ontologyIds?: string[];
};
/** v1FoundryOntologyLimit: the ontologies to limit a principal to, or that none limits it. */
export type FoundryOntologyLimit =
  | { none: Record<string, never> }
  | { only: { ontologyIds: string[] } };

/**
 * FoundryServiceSetFoundryAccessGrantsBody: PUT .../foundry/access/grants
 * replaces the principal's grants (none takes them all away); a connector or
 * set not in the workspace is NOT_FOUND. `workflows` sets its Usage
 * permission (left out, it stays as it is: on unless turned off): the
 * use cases of the ontologies it reads, its own runs, and every run of one it
 * reads all of. Answers the principal's grants and permission now.
 */
export type SetFoundryAccessGrantsRequest = {
  principal: FoundryPrincipal;
  targets: FoundryAccessTarget[];
  workflows?: boolean;
  // Its Syncs permission, a service credential's only (INVALID_ARGUMENT
  // turning it on for anyone else): it may sync a connector its grants hold
  // in full and read that connector's syncs. Left out, it stays (off unless
  // turned on).
  syncs?: boolean;
  // Its Sync status permission, a service credential's only, as Syncs: it
  // lists the connectors its grants hold in full (never their settings) and
  // reads their syncs without who asked for each; it starts, cancels and
  // changes nothing. Left out, it stays (off unless turned on).
  syncStatus?: boolean;
  // The ontologies it is limited to: of those its grants give it reads only
  // these, and any other is NOT_FOUND. A service credential's or a
  // restricted member's, never a team's (INVALID_ARGUMENT); at most 200,
  // and one added must be live (NOT_FOUND). Left out, it stays (none
  // unless set).
  ontologyLimit?: FoundryOntologyLimit;
  // Its subgraph grants, which replace those it holds (none takes them all
  // away); left out, they stay as they are. At most 100, each once. A new
  // one must be of a live ontology (NOT_FOUND "the ontology was not found")
  // whose current load's version declares it (FAILED_PRECONDITION
  // FOUNDRY_SUBGRAPH_NOT_LOADED), where granting by subgraph is on
  // (FOUNDRY_SUBGRAPH_SPLIT_OFF); one held already is kept as it is.
  subgraphGrants?: { refs: FoundrySubgraphRef[] };
};
/** v1SetFoundryAccessGrantsResponse */
export type SetFoundryAccessGrantsResponse = {
  grants?: FoundryAccessGrant[];
  workflows?: boolean;
  syncs?: boolean;
  syncStatus?: boolean;
  // Its limit now; unset while none limits it.
  ontologyLimit?: FoundryAccessOntologyLimit;
  // Its subgraph grants now, with what each gives.
  subgraphGrants?: FoundrySubgraphGrant[];
};
/** Why a save of subgraph grants is refused (ErrorInfo.reason, FAILED_PRECONDITION). */
export type FoundrySubgraphGrantReason =
  | "FOUNDRY_SUBGRAPH_SPLIT_OFF"
  | "FOUNDRY_SUBGRAPH_NOT_LOADED";

/**
 * v1FoundryAccessChange: one change the site warns about, exactly one of a
 * load of a version (or making it current), deleting a connector, or moving
 * a document to another set.
 */
export type FoundryAccessChange =
  | { loadVersion: { ontologyId: string; versionId: string } }
  | { deleteConnector: string }
  | { moveDocument: { documentId: string; documentSetId: string } };

/** FoundryServicePreviewFoundryAccessChangeBody: POST .../foundry/access:preview */
export type PreviewFoundryAccessChangeRequest = { change: FoundryAccessChange };
/** v1FoundryAccessLoss: a principal that would stop reading an ontology through grants. */
export type FoundryAccessLoss = {
  principal?: FoundryPrincipal;
  ontologyId?: string;
  // It would still read the part its grants hold.
  keepsPart?: boolean;
  // Set when what stops is a subgraph grant: the version the change makes
  // current lacks the subgraph, or its subgraphs can't be read.
  subgraph?: FoundrySubgraphRef;
};
/**
 * v1FoundryAccessGain: a subgraph grant a change would give more, as what
 * its subgraph reads grows: `added`, the targets its principal would newly
 * read through it, workspace-wide.
 */
export type FoundryAccessGain = {
  principal?: FoundryPrincipal;
  subgraph?: FoundrySubgraphRef;
  added?: FoundryAccessTarget[];
};
/** v1PreviewFoundryAccessChangeResponse */
export type PreviewFoundryAccessChangeResponse = {
  losses?: FoundryAccessLoss[];
  gains?: FoundryAccessGain[];
};

/**
 * v1GetMyFoundryAccessResponse: GET .../foundry/access/me, any member.
 * `grantee`: this caller reads only through grants (a restricted member);
 * `hasGrants`: it holds a grant of either kind, a subgraph grant counting
 * while it gives nothing; `ontologyIds`: the live ontologies whose current loads its grants hold any
 * of, `partialOntologyIds` those of them it holds only some of; `workflows`:
 * it may use those ontologies' use cases (always, for a caller that isn't a
 * grantee), seeing only the runs it started of one it holds only some of.
 * `readsWorkspace`: a Slack shared bot whose scope is the workspace, never
 * a person.
 */
export type GetMyFoundryAccessResponse = {
  grantee?: boolean;
  hasGrants?: boolean;
  ontologyIds?: string[];
  partialOntologyIds?: string[];
  workflows?: boolean;
  readsWorkspace?: boolean;
  /**
   * A grantee's: the channels its sources share with it now, sorted, and a
   * source's directory of people (Slack's users) as the item `*directory`
   * while it has a non-guest account for them.
   */
  sourceItems?: FoundrySourceItem[];
  // A grantee's own subgraph grants and its teams', each with its principal
  // and what it gives now; none for anyone else.
  subgraphGrants?: FoundrySubgraphGrant[];
};

/** v1FoundrySourceItem: one item of a connection's source (a Slack channel). */
export type FoundrySourceItem = { connectorId?: string; itemKey?: string };

/** v1FoundrySourceAudienceProblem: why the latest read failed, and when. */
export type FoundrySourceAudienceProblem = { message?: string; at?: string };

/**
 * v1FoundrySourceAudience: who one connection's source shares its items
 * with (a Slack connection's channels), as its last sync read it. A grantee
 * reads only the items shared with their verified email: their documents,
 * and the rows of its tables that are of them. `stale`: never read, or last
 * read more than 7 days ago (a day, once a read since failed), so its
 * documents and tables go to full readers only. `problem`:
 * why the latest read failed, while none has worked since. `everyoneItems`
 * are shared with everyone the source has an account for but guests (public
 * channels), `membersItems` only with the people they list (private
 * channels). `grantees` counts the people it narrows (restricted members and
 * the members of teams with grants); `unmatchedUserIds` are those it has no
 * account for by their email (they read none of its items) and
 * `guestUserIds` those it knows as guests.
 */
export type FoundrySourceAudience = {
  connectorId?: string;
  kind?: string;
  readAt?: string;
  stale?: boolean;
  problem?: FoundrySourceAudienceProblem;
  everyoneItems?: number;
  membersItems?: number;
  grantees?: number;
  unmatchedUserIds?: string[];
  guestUserIds?: string[];
};

/**
 * v1ListFoundrySourceAudiencesResponse: GET .../foundry/access/sources,
 * owners and admins. Each live connection whose kind follows its source's
 * permissions, oldest first, read or not.
 */
export type ListFoundrySourceAudiencesResponse = {
  sources?: FoundrySourceAudience[];
};

/**
 * FoundryServiceSetFoundryMemberRestrictedBody: PUT
 * .../foundry/access/members/{userId}. Only a plain member without project
 * write or query access can be restricted (FAILED_PRECONDITION otherwise).
 */
export type SetFoundryMemberRestrictedRequest = { restricted: boolean };
/** v1SetFoundryMemberRestrictedResponse */
export type SetFoundryMemberRestrictedResponse = { restricted?: boolean };

/**
 * FoundryServiceCreateFoundryTeamBody and FoundryServiceUpdateFoundryTeamBody:
 * POST .../foundry/access/teams, PUT .../teams/{teamId} (renames and
 * replaces its members). A taken name is ALREADY_EXISTS; at most 100 teams
 * and 1,000 members a team.
 */
export type FoundryTeamRequest = { name: string; memberUserIds: string[] };
/** v1FoundryTeamResponse */
export type FoundryTeamResponse = { team?: FoundryTeam };

/** v1ServiceCredentialPermission: a key's project grant. */
export type ServiceCredentialPermission =
  | "SERVICE_CREDENTIAL_PERMISSION_UNSPECIFIED"
  | "SERVICE_CREDENTIAL_PERMISSION_PROJECT_READ"
  | "SERVICE_CREDENTIAL_PERMISSION_PROJECT_WRITE"
  | "SERVICE_CREDENTIAL_PERMISSION_DATABASE_QUERY_READ"
  | "SERVICE_CREDENTIAL_PERMISSION_DATABASE_QUERY_WRITE";

/** v1ServiceCredentialGrant: what a key may do in one project. */
export type ServiceCredentialGrant = {
  projectId?: string;
  permissions?: ServiceCredentialPermission[];
};

/**
 * v1ServiceCredential: a workspace's key, an agent's. Its token is shown
 * once, when it is made; `tokenPrefix` names it after. `legacyReportOwner`
 * is left out: Foundry lists workspace keys only.
 */
export type ServiceCredential = {
  id: string;
  name?: string;
  tokenPrefix?: string;
  workspaceOwner?: { workspaceId?: string };
  grants?: ServiceCredentialGrant[];
  createdBy?: string;
  expiresAt?: string | null;
  revokedAt?: string | null;
  lastUsedAt?: string | null;
  timestamps?: Timestamps;
};

/** helixwfev1ListServiceCredentialsResponse: GET /v1/workspaces/{workspaceId}/service-credentials */
export type ListServiceCredentialsResponse = {
  credentials?: ServiceCredential[];
};

/**
 * v1WfeServiceCreateServiceCredentialBody: POST
 * /v1/workspaces/{workspaceId}/service-credentials. Foundry makes keys with
 * no project grants: they reach Foundry only through source grants.
 */
export type CreateServiceCredentialRequest = {
  name: string;
  grants?: ServiceCredentialGrant[];
};
/** helixwfev1CreateServiceCredentialResponse: `token` is shown once. */
export type CreateServiceCredentialResponse = {
  credential?: ServiceCredential;
  token?: string;
};

// ---------------------------------------------------------------- Slack
// Routes under /v1/workspaces/{workspaceId}/foundry/slack... and POST
// /v1/foundry/slack:finish-install (the state names the workspace): Helix's
// own Slack app, Helix Foundry, which answers people in one Slack workspace
// as Founder, each linked Slack user as their own Foundry user. Owners and
// admins add it by Slack's OAuth (start, then finish once Slack returns to
// /slack/installed) and disconnect it; each person links their Slack account
// from the one-time link the app sends them in Slack (/slack/link, its token
// in the fragment). Hosted only: a local install refuses every route. Where
// foundry.slack is off, every route is FAILED_PRECONDITION, reason
// FOUNDRY_SLACK_DISABLED; other refusals carry the reasons below.

/** v1FoundrySlackInstall: a Slack workspace's install of the app. */
export type FoundrySlackInstall = {
  // The Slack workspace (team) and, inside an Enterprise Grid org, the org.
  teamId?: string;
  teamName?: string;
  enterpriseId?: string;
  // The app's bot user there, which people message.
  botUserId?: string;
  // Who installed it, last: the Foundry user and their name.
  installedByUserId?: string;
  installedByName?: string;
  // When it was first installed, and last installed again.
  createdAt?: string;
  updatedAt?: string;
  // The permissions it lacks that what Helix offers here needs (a Slack
  // connection through the app, follow-ups without a mention): adding the
  // app again (start-install) asks for them. Empty while those are off.
  missingScopes?: string[];
  // A Slack workspace admin or owner installed it: a connection reads
  // through it only then.
  installerAdmin?: boolean;
  // When Slack last dropped the team's events, past its 30,000 an hour;
  // set only within the last 24 hours.
  eventsLimitedAt?: string;
  // Whom its bot acts as; the shared bot is set in BOT mode only.
  identityMode?: FoundrySlackIdentityMode;
  bot?: FoundrySlackBot | null;
};

/**
 * v1FoundrySlackIdentityMode: whom an install's bot acts as. PER_PERSON:
 * each linked Slack user as their own Foundry user. BOT: one shared bot,
 * which anyone in the Slack workspace may ask, reading what its scope says;
 * owners and admins run what it proposes as themselves.
 */
export type FoundrySlackIdentityMode =
  | "FOUNDRY_SLACK_IDENTITY_MODE_UNSPECIFIED"
  | "FOUNDRY_SLACK_IDENTITY_MODE_PER_PERSON"
  | "FOUNDRY_SLACK_IDENTITY_MODE_BOT";

/**
 * v1FoundrySlackBot: an install's shared bot, the workspace service
 * credential it acts as. scope: what it reads, WORKSPACE (everything an
 * unrestricted member reads; a new bot's) or SOURCES (only what Settings ›
 * Access gives it, as principal service_credential:<credentialId>).
 * credentialName is empty when Helix can't read it. broken: the key was
 * revoked, deleted, expired or given database permissions, and the bot's
 * turns fail until bot mode is turned off and on again.
 */
export type FoundrySlackBot = {
  credentialId?: string;
  credentialName?: string;
  broken?: boolean;
  scope?: FoundrySlackBotScope;
};

/** v1FoundrySlackBotScope: what an install's shared bot reads. */
export type FoundrySlackBotScope =
  | "FOUNDRY_SLACK_BOT_SCOPE_UNSPECIFIED"
  | "FOUNDRY_SLACK_BOT_SCOPE_WORKSPACE"
  | "FOUNDRY_SLACK_BOT_SCOPE_SOURCES";

/**
 * v1FoundrySlackLink: a Slack user who acts as a Foundry user: the bot
 * answers them, in Slack, as that user.
 */
export type FoundrySlackLink = {
  slackUserId?: string;
  userId?: string;
  // The Foundry user's name, as Foundry shows it.
  userName?: string;
  createdAt?: string;
  // FULL on Helix, and for a local install's owner (the app's installer);
  // READ for a Slack user the owner allowed to read and ask as them.
  access?: FoundrySlackLinkAccess;
};

/**
 * v1FoundrySlackLinkAccess: what a linked Slack user may do. FULL: act as
 * their Foundry user. READ: read and ask as a local install's owner,
 * changing nothing. NONE: only SetFoundrySlackAccess's, removing them.
 */
export type FoundrySlackLinkAccess =
  | "FOUNDRY_SLACK_LINK_ACCESS_UNSPECIFIED"
  | "FOUNDRY_SLACK_LINK_ACCESS_FULL"
  | "FOUNDRY_SLACK_LINK_ACCESS_READ"
  | "FOUNDRY_SLACK_LINK_ACCESS_NONE";

/** v1FoundrySlackAccessRequest: a Slack user who asked to use a local install. */
export type FoundrySlackAccessRequest = {
  slackUserId?: string;
  // Their name in Slack.
  slackName?: string;
  createdAt?: string;
};

/** v1FoundrySlack: a workspace's Slack. */
export type FoundrySlack = {
  workspaceId?: string;
  // The workspace may add the app: Helix offers it to every workspace, or
  // this one is on the list Helix offers it to until Slack's Marketplace
  // review (foundry.slack.install_allowlist).
  installAllowed?: boolean;
  // The caller is an owner or admin: they add and disconnect the app and
  // see who is linked.
  canManage?: boolean;
  // The workspace's install, and the caller's own Slack account in it;
  // unset while there is none.
  install?: FoundrySlackInstall | null;
  myLink?: FoundrySlackLink | null;
};

/**
 * v1FoundrySlackResponse: GET .../foundry/slack, and the answer of
 * :finish-install, :disconnect and PATCH .../foundry/slack.
 */
export type FoundrySlackResponse = {
  slack?: FoundrySlack;
  // :finish-install's: the site path the install was started from
  // (StartFoundrySlackInstallRequest.returnPath); empty for Connectors › Slack.
  returnPath?: string;
  // :finish-install's, for an install a linked local install started: its
  // own Connectors › Slack, an http://localhost or 127.0.0.1 URL, where the
  // site sends the browser instead.
  returnTo?: string;
};

/**
 * v1StartFoundrySlackInstallRequest: the body of :start-install. returnPath
 * is where the site goes once the install is finished: /settings/slack (or
 * empty), /data?add=slack or /data/connections/{id}; any other is
 * INVALID_ARGUMENT.
 */
export type StartFoundrySlackInstallRequest = { returnPath?: string };

/**
 * v1StartFoundrySlackInstallResponse: POST .../foundry/slack:start-install
 * (body StartFoundrySlackInstallRequest), owners and admins: Slack's page
 * that asks to add the app, returning to the site's /slack/installed with a
 * code and the state, which is bound to the caller, the workspace and the
 * return path for ten minutes, once. An install lacking permissions
 * (missingScopes) is added again, asking for them. FAILED_PRECONDITION:
 * FOUNDRY_SLACK_NOT_OFFERED (not on the install list),
 * FOUNDRY_SLACK_INSTALLED (it has an install lacking nothing),
 * FOUNDRY_AGENT_DISABLED (Founder is off).
 */
export type StartFoundrySlackInstallResponse = { authorizeUrl?: string };

/**
 * v1FinishFoundrySlackInstallRequest: POST /v1/foundry/slack:finish-install,
 * what Slack returned: the state with a code, or with Slack's error code
 * (the person cancelled), which spends the state and is refused
 * FOUNDRY_SLACK_CANCELLED. The state must be the caller's, unexpired and
 * unspent (FOUNDRY_SLACK_INSTALL_EXPIRED), and the caller still an owner or
 * admin. FAILED_PRECONDITION: FOUNDRY_SLACK_ENTERPRISE_INSTALL,
 * FOUNDRY_SLACK_SCOPES, FOUNDRY_SLACK_REFUSED, FOUNDRY_SLACK_TEAM_TAKEN,
 * FOUNDRY_SLACK_DISCONNECTING, FOUNDRY_SLACK_INSTALLED. Every refusal past
 * the state of an install a linked local install started carries that
 * install's Connectors › Slack as its ErrorInfo's metadata `return_to` (one
 * of no reason of its own: FOUNDRY_SLACK_INSTALL_FAILED). The same Slack
 * workspace again is a reinstall, which keeps its links.
 */
export type FinishFoundrySlackInstallRequest =
  | { code: string; state: string }
  | { error: string; state: string };

/**
 * FoundryServiceUpdateFoundrySlackBody: PATCH .../foundry/slack, owners and
 * admins (answers FoundrySlackResponse). BOT makes the shared bot's key,
 * reading botScope (WORKSPACE when left out), and sets a bot's botScope;
 * PER_PERSON revokes it and deletes the bot's threads, and takes no
 * botScope; the mode the install has changes nothing. NOT_FOUND without an
 * install; FAILED_PRECONDITION FOUNDRY_SLACK_BOT_HOSTED_ONLY where the host
 * makes no bot keys.
 */
export type UpdateFoundrySlackRequest = {
  identityMode: Exclude<
    FoundrySlackIdentityMode,
    "FOUNDRY_SLACK_IDENTITY_MODE_UNSPECIFIED"
  >;
  botScope?: Exclude<
    FoundrySlackBotScope,
    "FOUNDRY_SLACK_BOT_SCOPE_UNSPECIFIED"
  >;
};

/**
 * v1ListFoundrySlackLinksResponse: GET .../foundry/slack/links, owners and
 * admins; oldest first. requests: a local install's Slack users who asked
 * to use it.
 */
export type ListFoundrySlackLinksResponse = {
  links?: FoundrySlackLink[];
  requests?: FoundrySlackAccessRequest[];
};

/**
 * FoundryServicePreviewFoundrySlackLinkBody and
 * FoundryServiceCreateFoundrySlackLinkBody: POST
 * .../foundry/slack/links:preview and POST .../foundry/slack/links, the
 * token the app's link carries in its fragment (#t=). A token not live in
 * the workspace's install is FAILED_PRECONDITION FOUNDRY_SLACK_LINK_EXPIRED.
 */
export type FoundrySlackLinkTokenRequest = { token: string };

/**
 * v1FoundrySlackLinkRefusal: why a Slack user can't be linked to the
 * caller. UNSPECIFIED: they can be. EMAIL_MISMATCH: their Slack email isn't
 * the caller's, or Slack hides it. EMAIL_UNCONFIRMED: Slack hasn't confirmed
 * it. NOT_A_MEMBER: a guest, a bot, a deactivated account, or someone of
 * another organisation or workspace.
 */
export type FoundrySlackLinkRefusal =
  | "FOUNDRY_SLACK_LINK_REFUSAL_UNSPECIFIED"
  | "FOUNDRY_SLACK_LINK_REFUSAL_EMAIL_MISMATCH"
  | "FOUNDRY_SLACK_LINK_REFUSAL_EMAIL_UNCONFIRMED"
  | "FOUNDRY_SLACK_LINK_REFUSAL_NOT_A_MEMBER";

/**
 * v1PreviewFoundrySlackLinkResponse: what linking the token's Slack user to
 * the caller would do, before it is spent.
 */
export type PreviewFoundrySlackLinkResponse = {
  // The installed Slack workspace.
  teamName?: string;
  // The Slack user: their name and handle, and their email with all but
  // its first character and its domain hidden ("a•••@acme.com").
  slackUserId?: string;
  slackName?: string;
  slackHandle?: string;
  slackEmailMasked?: string;
  // They may be linked to the caller; else `refusal` says why.
  matchesYou?: boolean;
  refusal?: FoundrySlackLinkRefusal;
};

/**
 * v1FoundrySlackLinkResponse: POST .../foundry/slack/links. It replaces the
 * Slack user's earlier link, and the caller's; a refused one is
 * FAILED_PRECONDITION FOUNDRY_SLACK_LINK_REFUSED, the refusal's name in its
 * metadata (`refusal`). DELETE .../foundry/slack/links/{slackUserId}
 * unlinks the caller's own, or, for an owner or admin, anyone's.
 */
export type FoundrySlackLinkResponse = { link?: FoundrySlackLink };

/**
 * v1FoundrySlackConversationType: a kind of Slack conversation a member's
 * sign-in lets Founder search. With search.messages (the deployment's
 * `foundry.slack.user_search`) search:read covers all of them; with Real-time
 * Search each is behind a user scope of its own: PUBLIC_CHANNEL
 * (search:read.public), PRIVATE_CHANNEL (search:read.private, those they are
 * in), GROUP_DM (search:read.mpim), DIRECT_MESSAGE (search:read.im). A
 * sign-in to the other method's scopes has none: the member connects again.
 */
export type FoundrySlackConversationType =
  | "FOUNDRY_SLACK_CONVERSATION_TYPE_UNSPECIFIED"
  | "FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL"
  | "FOUNDRY_SLACK_CONVERSATION_TYPE_PRIVATE_CHANNEL"
  | "FOUNDRY_SLACK_CONVERSATION_TYPE_GROUP_DM"
  | "FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE";

/**
 * v1FoundrySlackUserSearch: a member's own Slack sign-in
 * (foundry.slack.user_search, hosted only), which Founder searches Slack
 * with as them, live, in their own threads (on the web, and in Slack only in
 * direct messages and its agent view), keeping no message text.
 */
export type FoundrySlackUserSearch = {
  // The workspace offers a sign-in now: the flag is on, Founder is, and the
  // workspace has an install of its own.
  available?: boolean;
  // The caller has signed in; the rest is unset while not.
  connected?: boolean;
  slackUserId?: string;
  // Their name in Slack; empty when Slack can't say just now.
  slackName?: string;
  // The user scopes Slack granted, which may be fewer than asked.
  scopes?: string[];
  // The kinds of conversation those scopes let Founder search.
  conversationTypes?: FoundrySlackConversationType[];
  connectedAt?: string;
};

/**
 * v1FoundrySlackUserSearchResponse: GET and DELETE
 * .../foundry/slack/user-search, and POST .../slack/user-search:finish, every
 * member for themselves. GET and DELETE answer while the flag is off (a
 * sign-in kept from before shows and can be removed); DELETE asks Slack to
 * revoke the token, deletes it whatever Slack says and keeps the caller's
 * link, NOT_FOUND without one.
 */
export type FoundrySlackUserSearchResponse = {
  search?: FoundrySlackUserSearch;
};

/**
 * v1StartFoundrySlackUserSearchResponse: POST .../slack/user-search:start
 * (body {}): Slack's page asking for the user scopes search needs, in the
 * installed Slack workspace, returning to the site's /slack/connected with
 * a code and the state, which is bound to the caller and the workspace for
 * ten minutes, once. FAILED_PRECONDITION: FOUNDRY_SLACK_USER_SEARCH_DISABLED,
 * FOUNDRY_SLACK_APP_NOT_INSTALLED, FOUNDRY_AGENT_DISABLED.
 */
export type StartFoundrySlackUserSearchResponse = { authorizeUrl?: string };

/**
 * FoundryServiceFinishFoundrySlackUserSearchBody: POST
 * .../slack/user-search:finish, what Slack returned to /slack/connected: the
 * state with a code, or with Slack's error (spends the state,
 * FOUNDRY_SLACK_CANCELLED). FAILED_PRECONDITION, besides Start's:
 * FOUNDRY_SLACK_CONNECT_EXPIRED, FOUNDRY_SLACK_REFUSED,
 * FOUNDRY_SLACK_CONNECT_TEAM, FOUNDRY_SLACK_CONNECT_NOT_A_MEMBER,
 * FOUNDRY_SLACK_SCOPES, FOUNDRY_SLACK_USER_TAKEN,
 * FOUNDRY_SLACK_LINKED_ELSEWHERE. With no link it links the Slack user to
 * the caller.
 */
export type FinishFoundrySlackUserSearchRequest =
  | { code: string; state: string }
  | { error: string; state: string };

/**
 * v1FoundryGmailAvailability: whether a member may sign in to Gmail now, and
 * Founder read as them. OFF: foundry.gmail doesn't list the workspace, Founder
 * is off, or this is a standalone install. OWN_AI_PROVIDER: the workspace runs
 * Founder on its own AI provider, which mail is never sent to.
 */
export type FoundryGmailAvailability =
  | "FOUNDRY_GMAIL_AVAILABILITY_UNSPECIFIED"
  | "FOUNDRY_GMAIL_AVAILABILITY_OFFERED"
  | "FOUNDRY_GMAIL_AVAILABILITY_OFF"
  | "FOUNDRY_GMAIL_AVAILABILITY_OWN_AI_PROVIDER";

/**
 * v1FoundryGmailState: where a person's sign-in stands. NEEDS_SIGN_IN: Google
 * ended it; not signed in to again within 7 days, it is deleted with the
 * threads that read mail through it.
 */
export type FoundryGmailState =
  | "FOUNDRY_GMAIL_STATE_UNSPECIFIED"
  | "FOUNDRY_GMAIL_STATE_NOT_CONNECTED"
  | "FOUNDRY_GMAIL_STATE_CONNECTED"
  | "FOUNDRY_GMAIL_STATE_NEEDS_SIGN_IN";

/**
 * v1FoundryGmail: a person's own Gmail sign-in (foundry.gmail, hosted only),
 * which Founder reads their mail with as them, live, in their own threads,
 * keeping none of it. No one else's is ever answered, to owners and admins
 * either.
 */
export type FoundryGmail = {
  availability?: FoundryGmailAvailability;
  state?: FoundryGmailState;
  // The address Founder reads; empty when not connected.
  address?: string;
  connectedAt?: string | null;
  // Google lets Foundry manage drafts and send email as them, which it does
  // only when they press Send.
  sends?: boolean;
  // Founder drafts emails in this workspace, and its people may send them.
  sendOffered?: boolean;
};

/**
 * v1FoundryGmailResponse: GET and DELETE .../foundry/gmail, and POST
 * .../foundry/gmail:finish, every member for themselves. GET and DELETE answer
 * while Gmail is off, so a sign-in kept from before shows and can be removed;
 * DELETE deletes the threads that read mail too, NOT_FOUND without a sign-in.
 */
export type FoundryGmailResponse = { gmail?: FoundryGmail };

/**
 * FoundryServiceStartFoundryGmailBody: `send` asks Google to let Foundry
 * manage drafts and send email as them too.
 */
export type StartFoundryGmailRequest = { send?: boolean };

/**
 * v1StartFoundryGmailResponse: POST .../foundry/gmail:start: Google's
 * page asking to read their mail, returning to the site's /gmail/connected with
 * a code and the state, which is bound to the caller and the workspace for ten
 * minutes, once. FAILED_PRECONDITION: FOUNDRY_GMAIL_DISABLED,
 * FOUNDRY_AGENT_DISABLED, FOUNDRY_GMAIL_OWN_AI_PROVIDER.
 */
export type StartFoundryGmailResponse = { authorizeUrl?: string };

/**
 * FoundryServiceFinishFoundryGmailBody: POST .../foundry/gmail:finish, what
 * Google returned to /gmail/connected: the state with a code, or with Google's
 * error (spends the state: FOUNDRY_GMAIL_CANCELLED, or
 * FOUNDRY_GMAIL_BLOCKED_BY_ADMIN when their Google administrator refuses the
 * app). FAILED_PRECONDITION, besides Start's: FOUNDRY_GMAIL_CONNECT_EXPIRED,
 * FOUNDRY_GMAIL_REFUSED, FOUNDRY_GMAIL_SCOPES (reading mail wasn't ticked),
 * FOUNDRY_GMAIL_OTHER_ACCOUNT (another Google account than the one signed in
 * to: they disconnect that one first). Once Google ended a sign-in, another
 * account's deletes the threads that read the old one's mail.
 */
export type FinishFoundryGmailRequest =
  | { code: string; state: string }
  | { error: string; state: string };

/**
 * v1FoundryGmailEmail: what a person sends: plain addresses (25 at most, To
 * and Cc together) and plain text (a subject of 200 characters, a body of
 * 10,000).
 */
export type FoundryGmailEmail = {
  to?: string[];
  cc?: string[];
  subject?: string;
  body?: string;
};

/**
 * v1FoundryGmailDraftStatus. OPEN: it may be changed, sent or closed.
 * SENDING: a Send holds it. ASKING: Google asks its person first; it may still
 * be changed, sent or closed. SENT (Google took it: a bounce arrives in their
 * inbox) and DONE (closed, unsent) are final.
 */
export type FoundryGmailDraftStatus =
  | "FOUNDRY_GMAIL_DRAFT_STATUS_UNSPECIFIED"
  | "FOUNDRY_GMAIL_DRAFT_STATUS_OPEN"
  | "FOUNDRY_GMAIL_DRAFT_STATUS_SENDING"
  | "FOUNDRY_GMAIL_DRAFT_STATUS_ASKING"
  | "FOUNDRY_GMAIL_DRAFT_STATUS_SENT"
  | "FOUNDRY_GMAIL_DRAFT_STATUS_DONE";

/**
 * v1FoundryGmailDraftRefusal: why the last Send sent nothing. GONE alone may
 * have been sent: its copy in their Gmail drafts is gone. CLEANED comes in
 * the answer to that Send alone, with the email Foundry took hidden
 * characters out of, unsaved.
 */
export type FoundryGmailDraftRefusal =
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_UNSPECIFIED"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_DENIED"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_BLOCKED"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_LIMIT"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_REFUSED"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_AWAY"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_BELOW"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_LARGE"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_DIFFERS"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_SENDER"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_GONE"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_SIGNED_OUT"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_APPROVAL"
  | "FOUNDRY_GMAIL_DRAFT_REFUSAL_CLEANED";

/**
 * v1FoundryGmailDraftLineKind: what a line points out: an address another in
 * the thread shares its name with, one that isn't in the thread, one Founder
 * found for a new email, one the person never wrote to in a thread they wrote
 * in, or in one they never did; what else Founder read; a link Founder added;
 * an earlier version, of this draft or another of the chat, may have been sent.
 */
export type FoundryGmailDraftLineKind =
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_UNSPECIFIED"
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_SAME_NAME"
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_OUTSIDER"
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_FOUND"
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_NEW_IN_THREAD"
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_FIRST_TIME"
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_OTHER_READS"
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_LINK"
  | "FOUNDRY_GMAIL_DRAFT_LINE_KIND_MAYBE_SENT";

/**
 * v1FoundryGmailDraftLine: one thing its person should check, in Foundry's
 * words. One with an address shows while that is in To or Cc, and one with a
 * host while the body holds it.
 */
export type FoundryGmailDraftLine = {
  kind?: FoundryGmailDraftLineKind;
  text?: string;
  // Else a quiet note.
  warning?: boolean;
  address?: string;
  host?: string;
};

/**
 * v1FoundryGmailSending: whether Google lets Foundry send a person's email
 * now. NEEDS_PERMISSION and NEEDS_SIGN_IN: gmail:start with send. OFF: Foundry
 * doesn't send in this workspace.
 */
export type FoundryGmailSending =
  | "FOUNDRY_GMAIL_SENDING_UNSPECIFIED"
  | "FOUNDRY_GMAIL_SENDING_READY"
  | "FOUNDRY_GMAIL_SENDING_NEEDS_PERMISSION"
  | "FOUNDRY_GMAIL_SENDING_NEEDS_SIGN_IN"
  | "FOUNDRY_GMAIL_SENDING_OFF";

/**
 * v1FoundryGmailDraftQuestion: what Google asks before it lets a Send go on:
 * of create_draft or send_message (`tool`). `message` (Markdown) and `title`
 * are Google's words, holding what the email says: untrusted.
 */
export type FoundryGmailDraftQuestion = {
  id?: string;
  tool?: string;
  message?: string;
  title?: string;
  // Google's, in its order; DENY_ONCE refuses.
  choices?: { value?: string; label?: string }[];
};

/**
 * v1FoundryGmailDraft: an email Founder drafted for a person, whom alone it is
 * answered to. Every text of it is untrusted: Founder's, or from an email.
 */
export type FoundryGmailDraft = {
  id?: string;
  // Founder's thread, and the turn that last drafted it, which shows its card.
  threadId?: string;
  turnId?: string;
  status?: FoundryGmailDraftStatus;
  // Up by one at every change of the email, and once a Send found something
  // to read before another (BELOW, GONE).
  revision?: number;
  // Without a body once sent.
  email?: FoundryGmailEmail;
  // It answers a message, whose thread gives its subject.
  reply?: boolean;
  // Text Gmail puts under the body, which goes too: of a reply, the email it
  // answers, until a Send finds something else there (BELOW), then all of that.
  below?: string;
  // Founder's word on it.
  why?: string;
  // The person's last version, while Founder has changed it since.
  before?: FoundryGmailEmail | null;
  // Who is in the thread a reply answers, named as the thread names them,
  // which anyone may forge. Only while OPEN or ASKING, as the lines.
  people?: { address?: string; name?: string }[];
  lines?: FoundryGmailDraftLine[];
  // Set exactly while ASKING.
  question?: FoundryGmailDraftQuestion | null;
  refusal?: FoundryGmailDraftRefusal;
  // An earlier draft of it stayed, or may have, in their Gmail.
  copies?: boolean;
  // The address it is sent from.
  address?: string;
  sending?: FoundryGmailSending;
  // Their Gmail's drafts and sent mail, and the thread it was sent in when
  // Google said.
  draftsUrl?: string;
  sentUrl?: string;
  threadUrl?: string;
  // Its email's last change; while SENDING, when that Send began.
  updatedAt?: string | null;
};

/** v1FoundryGmailDraftResponse: GET .../agent/gmail-drafts/{id}, and its :send and :close. */
export type FoundryGmailDraftResponse = { draft?: FoundryGmailDraft };

/**
 * FoundryServiceSendFoundryGmailDraftBody: the revision shown, with the whole
 * email exactly as the page shows it, or the person's answer to Google's
 * question. FAILED_PRECONDITION: FOUNDRY_GMAIL_DRAFT_CHANGED (read it again),
 * FOUNDRY_GMAIL_QUESTION_CLOSED, FOUNDRY_GMAIL_NEEDS_SENDING,
 * FOUNDRY_GMAIL_NEEDS_SIGN_IN, FOUNDRY_GMAIL_SEND_DISABLED.
 */
export type SendFoundryGmailDraftRequest = { revision: number } & (
  | { email: Required<FoundryGmailEmail> }
  | { answer: { questionId: string; value: string } }
);

/**
 * FoundryServiceCloseFoundryGmailDraftBody: the revision shown and the email
 * as the page shows it, which the closed draft keeps.
 * FOUNDRY_GMAIL_DRAFT_CHANGED on another revision.
 */
export type CloseFoundryGmailDraftRequest = {
  revision: number;
  email: Required<FoundryGmailEmail>;
};

/** v1FoundryGmailDraftEdit: an open draft as its person left it, which a message brings. */
export type FoundryGmailDraftEdit = {
  id: string;
  revision: number;
  email: Required<FoundryGmailEmail>;
  // The message is about this draft.
  steer?: boolean;
};

/**
 * helix_foundry_gmail_draft's call and output as the events keep them: ids
 * alone, never a word of the email.
 */
export type AgentMailDraftOutput = { draft_id: string; revision: number };

/**
 * helix_foundry_gmail_search's output as the ToolReturned event keeps it
 * (backend agent.MailSearchSummary): how many threads it found and their links
 * in the person's Gmail, never a subject, an address or a word of the mail.
 * Parsed without trust.
 */
export type AgentMailSearchSummary = { found: number; links?: string[] };

/**
 * helix_foundry_gmail_read_thread's output as the ToolReturned event keeps it
 * (backend agent.MailThreadSummary): how many messages it read and the thread's
 * link. Parsed without trust.
 */
export type AgentMailThreadSummary = { messages: number; links?: string[] };

/**
 * helix_foundry_slack_search's output as the ToolReturned event keeps it
 * (backend agent.SlackSearchSummary): how many messages it found, their
 * channels by name (direct messages by none) and their permalinks, never a
 * message's words or author. Parsed without trust.
 */
export type AgentSlackSearchSummary = {
  found: number;
  channels?: string[];
  permalinks?: string[];
};

// ---------------------------------------------------------------- Slack relay
// Helix's Slack relay (foundry.slack.relay): a local Foundry install linked
// to a Helix workspace, through which Slack reaches it. Helix's side
// (owners and admins; a local install refuses it): POST
// .../foundry/relay-links:authorize, GET .../foundry/relay-links and POST
// .../foundry/relay-links/{linkId}:revoke; where the relay is off,
// FAILED_PRECONDITION FOUNDRY_RELAY_DISABLED. The local install's side (its
// owner; Helix refuses it, FOUNDRY_RELAY_LOCAL_ONLY): GET, PATCH
// .../foundry/relay, POST .../foundry/relay:start-link, :complete-link and
// :unlink, and PUT .../foundry/slack/links/{slackUserId}/access (Helix:
// FOUNDRY_SLACK_LOCAL_ONLY).

/**
 * FoundryServiceAuthorizeFoundryRelayLinkBody: POST
 * .../foundry/relay-links:authorize, from Helix's /relay/link page. state is
 * the install's own (16 to 256 URL-safe characters), codeChallenge its PKCE
 * S256 challenge, redirectUri its Connectors › Slack
 * (http://localhost[:port]/settings/slack or http://127.0.0.1[:port]/...),
 * name its name (1 to 128 bytes). FAILED_PRECONDITION
 * FOUNDRY_SLACK_NOT_OFFERED off the install list.
 */
export type AuthorizeFoundryRelayLinkRequest = {
  state: string;
  codeChallenge: string;
  redirectUri: string;
  name: string;
};

/**
 * v1AuthorizeFoundryRelayLinkResponse: redirectUri with the one-time code
 * (ten minutes) and the state, where the site sends the browser.
 */
export type AuthorizeFoundryRelayLinkResponse = { redirectUrl?: string };

/** v1FoundryRelayLinkInstall: a Slack workspace a linked install serves. */
export type FoundryRelayLinkInstall = {
  teamId?: string;
  teamName?: string;
  createdAt?: string;
};

/**
 * v1FoundryRelayLink: a local install linked to the workspace, with today's
 * counts (UTC; int64 strings): Slack's requests held for it, its calls to
 * Slack made and refused, and channel messages held.
 */
export type FoundryRelayLink = {
  id?: string;
  name?: string;
  createdByUserId?: string;
  createdByName?: string;
  createdAt?: string;
  // Its last claim or call, written at most once a minute.
  lastSeenAt?: string;
  installs?: FoundryRelayLinkInstall[];
  deliveriesToday?: string;
  callsToday?: string;
  refusedToday?: string;
  feedRowsToday?: string;
};

/** v1ListFoundryRelayLinksResponse: GET .../foundry/relay-links, newest first. */
export type ListFoundryRelayLinksResponse = { links?: FoundryRelayLink[] };

/**
 * v1FoundryRelay: a local install's link to Helix; the rest is unset while
 * not linked. slackApprovals: its owner's Slack account may approve changes
 * through Slack (off: the relay only reads and asks).
 */
export type FoundryRelay = {
  linked?: boolean;
  hostedOrigin?: string;
  accountEmail?: string;
  linkedAt?: string;
  // When Helix last answered its claim.
  lastOkAt?: string;
  slackApprovals?: boolean;
};

/**
 * v1FoundryRelayResponse: GET and PATCH .../foundry/relay, and the answer of
 * :complete-link and :unlink.
 */
export type FoundryRelayResponse = { relay?: FoundryRelay };

/** v1StartFoundryRelayLinkResponse: POST .../foundry/relay:start-link: Helix's /relay/link page. */
export type StartFoundryRelayLinkResponse = { authorizeUrl?: string };

/**
 * FoundryServiceCompleteFoundryRelayLinkBody: what Helix handed back to
 * Connectors › Slack. FAILED_PRECONDITION FOUNDRY_RELAY_LINK_EXPIRED for a
 * state unknown, spent or expired.
 */
export type CompleteFoundryRelayLinkRequest = { code: string; state: string };

/** FoundryServiceUpdateFoundryRelayBody: PATCH .../foundry/relay. NOT_FOUND while unlinked. */
export type UpdateFoundryRelayRequest = { slackApprovals: boolean };

/**
 * FoundryServiceSetFoundrySlackAccessBody: PUT
 * .../foundry/slack/links/{slackUserId}/access, a local install's owner.
 * READ lets a Slack user who asked read and ask as the owner; NONE removes
 * them or drops their request. The owner's own link is
 * FAILED_PRECONDITION FOUNDRY_SLACK_OWNER_LINK; a Slack user who never asked
 * is NOT_FOUND.
 */
export type SetFoundrySlackAccessRequest = {
  access: Extract<
    FoundrySlackLinkAccess,
    "FOUNDRY_SLACK_LINK_ACCESS_READ" | "FOUNDRY_SLACK_LINK_ACCESS_NONE"
  >;
};

/** v1FoundrySlackAccessResponse: the Slack user's link once READ; unset once NONE. */
export type FoundrySlackAccessResponse = { link?: FoundrySlackLink | null };

// ---------------------------------------------------------------- Workspace: connected apps
// Partner apps (the WFE's partner_apps.go): other companies' integrations
// Helix registered, which read a workspace's Foundry through the HTTP API on
// the MCP host with OAuth tokens. GET /v1/partner-apps/authorization reads
// one app's request on the site's /oauth/authorize (any signed-in user);
// owners and admins approve it (POST
// /v1/workspaces/{workspaceId}/partner-apps/authorization:approve), and list
// and revoke a workspace's installs (GET and DELETE
// .../partner-apps/installs). An install's sources are its credential's
// Foundry source grants (Access, above), changed through the access routes.
// Where Helix offers no connected apps, FAILED_PRECONDITION "Connected apps
// aren't offered here".

/** v1PublicPartnerApp: what a customer sees of a registered app. */
export type PublicPartnerApp = {
  clientId: string;
  name: string;
  publisher: string;
  homepageUrl?: string;
  verified?: boolean;
};

/**
 * v1GetPartnerAppAuthorizationResponse: GET /v1/partner-apps/authorization
 * ?clientId=&redirectUri=&scope=&state=. `scopes` is what the app asks for,
 * in canonical order (foundry.read, foundry.ask); `redirectOrigin` the
 * redirect URI's scheme and host; `denyUrl` the redirect URI with
 * error=access_denied, the state and iss, where Cancel goes (denying records
 * nothing). INVALID_ARGUMENT "This app isn't registered with Helix" for an
 * unknown or disabled app, "redirect_uri is not registered for this app",
 * "scope …" or "state is too long".
 */
export type GetPartnerAppAuthorizationResponse = {
  app?: PublicPartnerApp;
  scopes?: string[];
  redirectOrigin?: string;
  denyUrl?: string;
};

/**
 * typesv1FoundrySourceTarget: one source an install reads, as Foundry's
 * FoundryAccessTarget names it (the same JSON).
 */
export type FoundrySourceTarget = FoundryAccessTarget;

/**
 * WfeServiceApprovePartnerAppAuthorizationBody: POST
 * .../partner-apps/authorization:approve, owners and admins on the Foundry
 * site. `scopes` is what the person allowed, a non-empty subset of the
 * app's; `targets` 1 to 1000 sources (everything in the workspace,
 * KIND_WORKSPACE, counts as one). It stores a one-time code (5 minutes)
 * the app trades for tokens; NOT_FOUND "One of the sources you chose was
 * deleted".
 */
export type ApprovePartnerAppAuthorizationRequest = {
  clientId: string;
  redirectUri: string;
  state: string;
  codeChallenge: string;
  scopes: string[];
  targets: FoundrySourceTarget[];
};

/** v1ApprovePartnerAppAuthorizationResponse: the redirect URI with ?code=hlxpa_…&state=…&iss=…. */
export type ApprovePartnerAppAuthorizationResponse = { redirectUrl?: string };

/**
 * v1PartnerAppInstallView: one app's live access to the workspace: a
 * service credential nobody holds the token of, reading only its source
 * grants. `appDisabled` while Helix suspended the app.
 */
export type PartnerAppInstall = {
  id: string;
  app?: PublicPartnerApp;
  credentialId: string;
  scopes?: string[];
  approvedByUserId?: string;
  createdAt?: string;
  approvedAt?: string;
  lastUsedAt?: string | null;
  appDisabled?: boolean;
};

/** v1ListPartnerAppInstallsResponse: GET .../partner-apps/installs, the most recently used first. */
export type ListPartnerAppInstallsResponse = { installs?: PartnerAppInstall[] };
