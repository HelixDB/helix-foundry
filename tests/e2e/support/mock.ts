import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import {
  expect,
  test as base,
  type Locator,
  type Page,
  type Request,
} from "@playwright/test";
import { e2ePorts } from "../../../mock/env";
import type { PlanKnob } from "../../../mock/routes/billing";
import type {
  FoundryLoadSource,
  WorkspaceGateReason,
} from "../../../src/shared/wfe";

// Talks to the mock WFE's test hooks, and signs in through its fake WorkOS
// page. Every test starts from a freshly seeded mock.

const MOCK = `http://127.0.0.1:${e2ePorts.mock}`;
/** The app's origin, for the Origin header of a request a test makes itself. */
export const APP_ORIGIN = `http://localhost:${e2ePorts.app}`;

export type MockStats = {
  loginStarts: number;
  refreshes: number;
  requests: string[];
};

export type MockEmail = {
  from: string;
  to: string[];
  cc: string[];
  subject: string;
  body: string;
  below: string;
};
export const mock = {
  reset: () => fetch(`${MOCK}/__mock/reset`, { method: "POST" }),
  stats: async (): Promise<MockStats> =>
    (await (await fetch(`${MOCK}/__mock/stats`)).json()).stats,
  /** The mock's settings now: what the knobs below have counted down to. */
  settings: async (): Promise<{ startingQueries?: Record<string, number> }> =>
    (await (await fetch(`${MOCK}/__mock/stats`)).json()).config,
  /** The reminders the mock's door holds (mock/reminders.ts). */
  reminders: async (): Promise<
    {
      email: string;
      timeZone: string;
      consent: string;
      status: "scheduled" | "done" | "stopped";
      nextSendAt: string | null;
      stopReason: "signed_in" | null;
    }[]
  > => (await (await fetch(`${MOCK}/__mock/reminders`)).json()).reminders,
  /** The reset links the mock's forgot emailed, oldest first (mock/routes/auth.ts). */
  passwordResets: async (): Promise<{ email: string; token: string }[]> =>
    (await (await fetch(`${MOCK}/__mock/password-resets`)).json()).resets,
  /** The feedback POST /v1/feedback took (mock/routes/feedback.ts). */
  feedback: async (): Promise<
    {
      category: string;
      message: string;
      page: string;
      workspaceId: string | null;
    }[]
  > => (await (await fetch(`${MOCK}/__mock/feedback`)).json()).feedback,
  /** What the mock Google sent, oldest first, and the drafts it holds (mock/routes/gmail-drafts.ts). */
  gmail: async (): Promise<Record<"sent" | "drafts", MockEmail[]>> =>
    (await fetch(`${MOCK}/__mock/gmail`)).json(),
  /** The pending invitations' emailed links (mock/invited.ts). */
  invitationLinks: async (): Promise<
    { email: string; workspaceId: string; link: string }[]
  > => (await (await fetch(`${MOCK}/__mock/invitations`)).json()).invitations,
  configure: (config: {
    // WorkOS makes an invited account as the invitation is sent, so its
    // link offers a first password (mock/invited.ts).
    invitedAccounts?: boolean;
    // Seeds Customer contracts' demo workflows and 45 days of their runs.
    workflowDemo?: boolean;
    // New reminders the door takes an hour (300), and from one visitor (5).
    remindersPerHour?: number;
    remindersPerClientPerHour?: number;
    accessTokenTtlSeconds?: number;
    allowedRegions?: string[];
    checkoutCardOnFile?: boolean;
    // A cancelled Foundry plan has reached its period end: ended from then
    // where trials are on, else Free.
    foundryPeriodEnded?: boolean;
    // Paid Foundry plans' last invoice is unpaid.
    foundryPastDue?: boolean;
    // Trials are on (mock/routes/billing.ts): a Free workspace gets one of
    // so many days as someone opens it, or none, as its owner or someone at
    // their company had one; and a workspace put in a state by its id.
    foundryTrialDays?: number;
    foundryTrialRefused?: boolean;
    foundryPlans?: Record<string, PlanKnob>;
    allowedEmails?: string[];
    // A generation's queued and running time, and how it ends ("auth": the
    // provider refused the workspace's key).
    ontologyStepMs?: number;
    ontologyOutcome?: "succeed" | "fail" | "retry" | "auth";
    ontologyStopsEarly?: boolean;
    // A new generation's agent asks three questions before it drafts.
    ontologyQuestions?: boolean | "time_zone";
    // A revision measuring rules on a comparable load is over its budget.
    reviseOutcome?: "budget";
    // A load's step, how it ends, and whether reading a document fails.
    loadStepMs?: number;
    // What the engine says in place of a person's resolve (contract 4.22.0).
    nameInPlace?:
      | "written"
      | "not_replayed"
      | "unconfirmed"
      | "bound"
      | "collides"
      | "not_asked";
    loadOutcome?:
      | "succeed"
      | "fail"
      | "sources_changed"
      | "timeout"
      | "budget_exhausted";
    // By table, the days loads cover of it and where it is short of rows.
    loadCoverage?: Record<
      string,
      Pick<FoundryLoadSource, "coveredFrom" | "coveredThrough" | "short">
    >;
    documentOutcome?: "succeed" | "fail" | "store_fail";
    // Seeds a variant of a customer's name linked to that customer this way,
    // with the link's review (off by default).
    documentLinked?: "adjudicated" | "legal_form" | "part_name" | "own_name";
    // Sentences stating a relationship no link covers are "unmatched" reviews.
    documentUnmatched?: boolean;
    // Random labels of earlier held claims in a score band, the reader's own
    // (mock/routes/reviews.ts): `right` of `right + wrong`.
    seedReviewLabels?: {
      band: "0.9" | "0.8" | "0.7" | "0.6" | "low";
      right: number;
      wrong: number;
    };
    // The next n settles are refused: the claim reads differently now.
    settleRefusals?: number;
    // Founder's model's advice on review cards (mock/review-advice.ts): off,
    // no card carries it; a rationale, every advice's, as sent.
    reviewModelAdvice?: boolean;
    reviewModelAdviceRationale?: string;
    // The review cards index is still first being built
    // (mock/routes/review-cards.ts): reviews_waiting workflows fire on none.
    reviewIndexing?: boolean;
    // What the engine would make of a hedged claim (mock/graph/extract.ts).
    documentHeld?:
      | "refused"
      | "legal_form"
      | "part_name"
      | "own_name"
      | "differs"
      | "unverified"
      | "one_end"
      | "no_statement"
      | "conflict";
    // Links every version declares to hold one value, as a test's ontology
    // would: what the site reads, and what loads and settles check.
    oneValuedLinks?: string[];
    // A load's delete fails for good (delete_failed).
    deleteOutcome?: "succeed" | "fail";
    // The next n presigned PUTs fail as a busy bucket does.
    documentUploadFailures?: number;
    // Acme holds more document sets, by these names, as a legacy merge may
    // have left it: past the 20 a create allows, or a name another has.
    legacyDocumentSets?: string[];
    // Helix's billing gates every workspace's queries for this reason: its
    // databases list as paused, and their reads and loads are refused.
    // WORKSPACE_GATE_REASON_NO_SUBSCRIPTION is a lapsed plan, which a new
    // database needs and is not granted again. By default every workspace
    // has a plan: a new workspace gets its free one with its first database.
    helixGate?: WorkspaceGateReason;
    // Ontologies come without their project, tenant and database name, as
    // for a member who can't read the database's project.
    ontologyDatabaseHidden?: boolean;
    // The database with that slug refuses its next n requests with the
    // gateway's 503 tenant_not_provisioned, as a new database does.
    startingQueries?: Record<string, number>;
    // The next n load ingests find an index still building.
    indexesPending?: number;
    // How many customers only Stripe's invoices table states, in a load
    // written from now on: Customer then has two sources.
    invoiceOnlyCustomers?: number;
    // How many rows each load read alone says its tables left out.
    rowsLeftOut?: number;
    readsBusy?: number;
    // A load's reads with rules: parts that fail in entity reads, by pred
    // ("derived:x", or "violations") and code (budget, hub or invalid).
    readErrors?: Record<string, "budget" | "hub" | "invalid">;
    // A question's step, how it ends, markup in its answer, and what the
    // month spent on questions before.
    askStepMs?: number;
    askOutcome?: "answered" | "cannot_answer" | "budget_exhausted" | "failed";
    // With cannot_answer: the decline lacks a property, not a link.
    askGap?: "undeclared_property";
    // With budget_exhausted: the cap it names (steps unless set); null names
    // none, as a result stored before contract 4.41.0.
    askBudgetLimit?: "spend" | "steps" | "wall_time" | "context" | null;
    askMarkup?: boolean;
    // false: answers as a 3.10.0 engine did, without outputs or visuals.
    askVisuals?: boolean;
    // Founder (mock/routes/agent.ts): each event's time, how a turn
    // ends otherwise (or a call a limit kept from running), and how long a
    // card's confirmation lives (5 minutes).
    agentStepMs?: number;
    // How far apart a text's deltas stream (a quarter of agentStepMs).
    agentDeltaMs?: number;
    agentOutcome?: "fail" | "budget_exhausted" | "not_run";
    agentActionTtlMs?: number;
    // false: Founder is off (foundry.agent.enabled): every one of its routes
    // refuses, so /ask is the Analyst's page, its composer and all.
    agentEnabled?: boolean;
    // The provider refuses these models: a turn that picked one fails for
    // good as it starts.
    agentModelsRefused?: string[];
    // Automations (mock/routes/automations.ts): the worker's clock moved
    // this far ahead (a schedule fires without waiting), each step's time,
    // the runs a workspace starts a day, automations off on this stamp,
    // and what the mock Founder answers a yes-or-no or how-many step.
    automationClockMs?: number;
    automationStepMs?: number;
    automationRunsPerDay?: number;
    automationsDisabled?: boolean;
    automationAnswer?: "yes" | "no";
    automationCount?: number;
    // The new automation page's suggestions
    // (mock/routes/automation-suggestions.ts): how long the Assistant
    // takes to write them (0: the first read's), its writing failing, and
    // false: no AI provider, so only the competency questions' ones.
    automationSuggestionsMs?: number;
    automationSuggestionsOutcome?: "fail";
    automationSuggestionsAi?: boolean;
    // false: no public dashboard links, as a stamp with them turned off.
    dashboardsPublic?: boolean;
    // Dashboards' public links read their expiry this many days from now.
    dashboardClockDays?: number;
    // false: the WFE has no foundry-connector role, so S3 offers keys only.
    s3RoleAccess?: boolean;
    // Company research and drafting a goal from it: how long each call
    // takes (600 ms), and every call failing as the model failing, the
    // month's spend out or the hourly cap.
    companyResearchMs?: number;
    companyResearchOutcome?: "fail" | "budget" | "rate_limit";
    // The audit log's scan window for a filtered page (5,000 index
    // entries): lower, a narrow search says Keep searching sooner.
    auditScanWindow?: number;
    // Alan's role in Acme (a member by default).
    alanRole?: "WORKSPACE_ROLE_ADMIN" | "WORKSPACE_ROLE_MEMBER";
    // Helix offers no connected apps; Acme already has Northwind reading
    // its Stripe connector (mock/routes/partner-apps.ts).
    partnerAppsAvailable?: boolean;
    partnerAppInstalled?: boolean;
    // Alan can't query databases: he reads through source grants.
    memberQueryRead?: boolean;
    // Acme's Okta directory synced: Engineering (Ada, Alan) and Finance
    // (Alan, Eve).
    directoryTeams?: boolean;
    // Acme is entitled to directory sync (SSO) with nothing connected yet;
    // what its directory reports; how long a sync asked for runs.
    directoryEntitled?: boolean;
    directorySettingUp?: boolean;
    directoryReadFailures?: number;
    directoryIssues?: { kind: string; displayName?: string; email?: string }[];
    directorySyncMs?: number;
    // People enrichment: a batch of lookups (and the wait for a slot), and
    // how the lookups stop: the credit cap, context.dev, the time limit, or
    // no free slot.
    enrichmentStepMs?: number;
    enrichmentOutcome?:
      | "cap"
      | "provider_credits"
      | "provider"
      | "time"
      | "busy";
    // false: the operators' flag is off (availability DISABLED).
    enrichmentFlag?: boolean;
    // How long an API source's sync takes from the send that queued it
    // (1 s by default), and the caps every table has, to fill one.
    eventSyncMs?: number;
    eventCaps?: { maxRows: number; maxBytes: number };
    // How much of the AI its plan includes every workspace has used, in
    // thousandths (mock/allowance.ts): 1000 is used up, null can't be read.
    aiUsedPermille?: number | null;
    // false: the day what plans include decides hasn't come, and nothing says
    // how much is used.
    aiAllowanceDecides?: boolean;
    // Settings › AI models: how long a save's test takes, and a test that
    // runs out of time.
    aiProbeMs?: number;
    aiProbeOutcome?: "timeout";
    // false: Helix's default has no OpenAI beside it, so Founder offers
    // Claude's models alone.
    aiDefaultExtra?: boolean;
    // The kinds the WFE offers, as a deployment's foundry.ai.kinds.
    aiKinds?: string[];
    // false: no kind connects by signing in (pipes.enabled off).
    signIn?: boolean;
    // Every sign-in runs out now, once, as its 15 minutes would.
    signInsRunOut?: boolean;
    // Breaks these connectors' accounts, as a member leaving does.
    accountBroken?: Record<
      string,
      "member_left" | "access_revoked" | "expired" | "account_missing"
    >;
    // The providers reject every API connector's stored key from now on.
    rejectStoredKeys?: boolean;
    // false: Helix Foundry's GitHub App is installed nowhere, so a signed-in
    // GitHub connector naming no repository reads none until true.
    githubInstalled?: boolean;
    // Suggestions: foundry.heal.enabled off; the current load's audit not
    // complete; an audit superseding a finding as it is dismissed.
    healEnabled?: boolean;
    healRun?: "running" | "failed" | "incomplete" | null;
    healDismiss?: "superseded" | "fails";
    // A finding's Add this link needs a new load rather than moving the
    // load; move_failed: a fill whose move was sent gave up, so the load
    // stays where it is at a set-current.
    healMove?: "needs_load" | "move_failed";
    // A moved load then fills the documents behind the finding.
    healFill?: boolean;
    // The current load's complete audit didn't check its rows.
    healRowsMeasured?: boolean;
    // Subgraphs (mock/routes/ontology.ts): false, the deployment's flag is
    // off (no version may be split, and a partition is refused); seeds
    // "Contracts by area", a split with a moved load; and every revised
    // result carries the draft's one open Lint finding.
    subgraphSplit?: boolean;
    subgraphFixture?: boolean;
    // Subgraph reloads (mock/routes/loads.ts): seeds the fixture's third
    // version, current and loaded in full (splitAndLoad); how the next
    // reloads end; false, moving a load to another version in place is off;
    // per subgraph, the tables synced since its last write, why it can't
    // be reloaded, the open reviews its next reload leaves, and the
    // documents it waits for.
    reloadFixture?: boolean;
    reloadOutcome?:
      | "fail"
      | "interrupted"
      | "not_confined"
      | "outside_selection"
      | "budget_exhausted"
      // Reloads end as they would again.
      | null;
    remapInPlace?: boolean;
    tablesBehind?: Record<string, number>;
    reloadBlocked?: Record<string, string>;
    reloadUnsettled?: Record<string, number>;
    documentsWaiting?: Record<string, number>;
    // The advice on planning suggests planning ("plan", its reason "sales,
    // support and staffing") or one draft (the default) for every goal.
    planAdvice?: "plan" | "one_draft";
    // Subgraph plans (mock/routes/ontology-plans.ts): how long a plan's
    // generations take (else ontologyStepMs); what the next step it builds
    // does, once; its sweep's next driver check fails, once; and every
    // proposed or holding plan expires as it is read.
    planStepMs?: number;
    planOutcome?:
      | "fail"
      | "capped"
      | "exports"
      | "needs_input"
      | "refused"
      | "too_large";
    planDriverGone?: boolean;
    planExpire?: boolean;
    reviseLint?: boolean;
    // Workflow runs' assessments: off (finishing queues none), how long one
    // runs, and one the model refuses or the month's budget skips.
    assessEnabled?: boolean;
    assessMs?: number;
    assessOutcome?: "fail" | "skip";
    // What the engine says of an approval taken back (contract 4.16.0), in
    // place of withdrawn: nothing of it in the load, or a refusal.
    withdrawOutcome?: "not_written" | "differs" | "too_large";
    // The load holds an approved claim's document with other text than a
    // resend sends (contract 4.17.0): refused in place as document_changed.
    documentChanged?: boolean;
    // Helix Foundry for Slack (mock/routes/slack.ts): off where the API
    // runs, the workspace off the install list, the Slack workspace held by
    // another Foundry workspace, and every Slack user's email someone
    // else's.
    slackAvailable?: boolean;
    slackInstallAllowed?: boolean;
    slackTeamTaken?: boolean;
    slackEmailMismatch?: boolean;
    // The Slack data connector on the app (mock/routes/data.ts): off, the
    // install lacking the history scopes, made by someone who isn't a
    // Slack admin, Slack holding back the team's events, a backfill's
    // length, and days published with messages possibly missing.
    slackFeedOff?: boolean;
    slackScopesOld?: boolean;
    slackInstallerMember?: boolean;
    slackEventsLimited?: boolean;
    // The shared bot's key can't answer (mock/routes/slack.ts's bot mode).
    slackBotBroken?: boolean;
    // A member's Slack sign-in for Founder's search: on, the method it
    // searches with, what Slack grants, a token Slack revoked, and the Slack
    // user the sign-in is.
    slackUserSearch?: boolean;
    slackSearchApi?: "search.messages" | "assistant.search.context";
    slackSearchScopes?: string[];
    slackSearchRevoked?: boolean;
    slackConnectUser?: string;
    // A person's own Gmail for Founder: offered, the workspace on its own AI
    // provider, Google ending the sign-in at the next read, Google asking the
    // person before each read of outside mail, how long its questions stay
    // open, Founder writing which choice to make, and how many days ahead a
    // chat's 30 are read (mock/routes/gmail.ts). Then Founder drafting
    // emails: offered, what Google does with a Send, text Gmail puts after the
    // email a reply answers, and how long a lost Send takes to settle
    // (mock/routes/gmail-drafts.ts).
    gmail?: boolean;
    gmailOwnProvider?: boolean;
    gmailRevoked?: boolean;
    gmailNeedsApproval?: boolean;
    gmailApprovalMs?: number;
    gmailUrges?: boolean;
    gmailClockDays?: number;
    gmailSend?: boolean;
    gmailSendOutcome?:
      | "sent"
      | "lost"
      | "lost_late"
      | "lost_unsent"
      | "gone"
      | "away"
      | "blocked"
      | "limit"
      | "asks"
      | "asks_draft";
    gmailAdds?: string;
    gmailCheckMs?: number;
    slackBackfillMs?: number;
    slackLossyDays?: number;
  }) =>
    fetch(`${MOCK}/__mock/config`, {
      method: "POST",
      body: JSON.stringify(config),
    }),
  /**
   * Calls the WFE route `path` (/v1/...) as Ada's agent does through the
   * Helix MCP, with no token: starting and finishing a workflow's runs, and
   * reading and asking under one, which the site never does. Its answer's
   * status and body.
   */
  agent: async (
    method: "GET" | "POST",
    path: string,
    body?: object,
  ): Promise<{ status: number; body: any }> => {
    const res = await fetch(`${MOCK}/__mock/agent${path}`, {
      method,
      ...(body && { body: JSON.stringify(body) }),
    });
    return { status: res.status, body: await res.json() };
  },
  /** Records ended runs of a workflow, each `ago` ms before now: its history. */
  pastRuns: async (
    automationId: string,
    runs: {
      status: "succeeded" | "failed" | "cancelled" | "skipped";
      ago: number;
      usdMicros?: number;
    }[],
  ) => {
    const res = await fetch(
      `${MOCK}/__mock/automations/${encodeURIComponent(automationId)}/past-runs`,
      { method: "POST", body: JSON.stringify({ runs }) },
    );
    if (!res.ok) throw new Error(`past runs: ${res.status}`);
  },
  /** Drops an ended run of a workflow, as the backend's retention does. */
  pruneRun: async (automationId: string, runId: string) => {
    const res = await fetch(
      `${MOCK}/__mock/automations/${encodeURIComponent(automationId)}/runs/${encodeURIComponent(runId)}/prune`,
      { method: "POST" },
    );
    if (!res.ok) throw new Error(`prune run: ${res.status}`);
  },
  /**
   * Helix Foundry's message to a person in Slack: a one-time link token of
   * the workspace's install (Acme's by default) for a Slack user with that
   * email, and the site's /slack/link URL carrying it in its fragment.
   */
  /**
   * A message posted in a channel Helix's Slack app is in (by id or name),
   * which Slack sends the app: the workspace's Slack connection through the
   * app syncs it.
   */
  slackFeed: async (message: {
    channel: string;
    text: string;
    workspaceId?: string;
  }) => {
    const res = await fetch(`${MOCK}/__mock/slack/feed`, {
      method: "POST",
      body: JSON.stringify(message),
    });
    if (!res.ok) throw new Error(`slack feed: ${res.status}`);
  },
  slackLinkToken: async (link: {
    email: string;
    slackUser?: string;
    name?: string;
    handle?: string;
    workspaceId?: string;
    guest?: boolean;
    unconfirmed?: boolean;
  }): Promise<{ token: string; url: string }> => {
    const res = await fetch(`${MOCK}/__mock/slack/link-token`, {
      method: "POST",
      body: JSON.stringify(link),
    });
    if (!res.ok) throw new Error(`slack link token: ${res.status}`);
    return res.json();
  },
  /**
   * Sends pieces to an API source as an agent does through the Helix MCP
   * (the site never sends any): stored whole, or refused whole with the
   * backend's message. Its answer's status and body.
   */
  sendPieces: async (
    connectorId: string,
    send: {
      clientToken?: string;
      pieces: { id: string; occurredAt?: string; data: unknown }[];
    },
  ): Promise<{
    status: number;
    body: { message?: string; replayed?: boolean };
  }> => {
    const res = await fetch(
      `${MOCK}/__mock/event-sources/${encodeURIComponent(connectorId)}/pieces`,
      { method: "POST", body: JSON.stringify(send) },
    );
    return { status: res.status, body: await res.json() };
  },
  /**
   * A Helix Gateway's request to a SharePoint Server connection through the
   * door (the site never pushes): `gateway` (the handshake), `documents`,
   * `documents:delete` or `audiences`, with the protocol's snake_case body
   * (plans/SHAREPOINT_SERVER_PUSH.md). Its answer's status and body.
   */
  pushGateway: async (
    connectorId: string,
    route: "gateway" | "documents" | "documents:delete" | "audiences",
    body: object = {},
  ): Promise<{ status: number; body: Record<string, unknown> }> => {
    const method =
      route === "gateway" ? "GET" : route === "audiences" ? "PUT" : "POST";
    const res = await fetch(
      `${MOCK}/__mock/gateway/${encodeURIComponent(connectorId)}/${route}`,
      { method, ...(method === "GET" ? {} : { body: JSON.stringify(body) }) },
    );
    return { status: res.status, body: await res.json() };
  },
  /**
   * A connected app trading the code /oauth/authorize sent it for tokens
   * at Helix's token endpoint, under the backend's rules
   * (mock/routes/partner-apps.ts): its status and body, tokens or an OAuth
   * error.
   */
  partnerExchange: async (exchange: {
    clientId: string;
    clientSecret: string;
    code: string;
    codeVerifier: string;
  }): Promise<{
    status: number;
    body: {
      accessToken?: string;
      refreshToken?: string;
      scope?: string;
      workspaceId?: string;
      error?: string;
    };
  }> => {
    const res = await fetch(`${MOCK}/__mock/partner-apps/exchange`, {
      method: "POST",
      body: JSON.stringify(exchange),
    });
    return { status: res.status, body: await res.json() };
  },
};

export const test = base.extend<{ fresh: void }>({
  fresh: [
    // Playwright fixtures must destructure their first argument.
    // eslint-disable-next-line no-empty-pattern
    async ({}, use) => {
      await mock.reset();
      await use();
    },
    { auto: true },
  ],
});
export { expect };

/** Signs in from the sign-in page as `email`, waiting to leave sign-in. */
export async function signIn(
  page: Page,
  email = "ada@example.com",
  provider: "Google" | "GitHub" | "Microsoft" = "GitHub",
) {
  if (!new URL(page.url(), "http://x").pathname.startsWith("/login"))
    await page.goto("/login");
  await page.getByRole("button", { name: `Continue with ${provider}` }).click();
  // The sign-in page has an Email field of its own: wait for the mock's.
  await page.waitForURL(/\/mock\/authorize\?/);
  await page.getByLabel("Email").fill(email);
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await page.waitForURL((url) => !url.pathname.startsWith("/login"));
}

/**
 * Signs in as `email`, a user with no workspace yet, and creates `name` from
 * the picker: a new workspace, so on Foundry Free, with no data and no
 * ontology. It opens on its onboarding, Get started (Set up here, Set up
 * with your agent, and the sample company's link), which is all it offers
 * besides Settings until it has an ontology (createFirstOntology).
 */
export async function signInToNewWorkspace(
  page: Page,
  name = "Globex",
  email = "grace@example.com",
) {
  await signIn(page, email);
  await page.getByRole("button", { name: "Create workspace" }).click();
  const create = page.getByRole("dialog", { name: "Create a workspace" });
  await create.getByLabel("Workspace name").fill(name);
  await create.getByRole("button", { name: "Create workspace" }).click();
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(
    page.getByRole("button", { name: `Account and workspace: ${name}` }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { level: 1, name: "Get started" }),
  ).toBeVisible();
}

/**
 * Creates `name` from Acme's account menu: the Create a workspace
 * dialog, which says why when the WFE refuses it.
 */
export async function createWorkspace(page: Page, name: string) {
  await page
    .getByRole("button", { name: "Account and workspace: Acme" })
    .click();
  await page.getByRole("menuitem", { name: "Create workspace" }).click();
  const dialog = page.getByRole("dialog", { name: "Create a workspace" });
  await dialog.getByLabel("Workspace name").fill(name);
  await dialog.getByRole("button", { name: "Create workspace" }).click();
  return dialog;
}

/**
 * Opens /ontology/new and skips its first step, Your company: the sources
 * step shows.
 */
export async function startOntology(page: Page) {
  await page.goto("/ontology/new");
  await page.getByRole("button", { name: "Skip" }).click();
  await expect(page).toHaveURL(/\/ontology\/new\?step=sources$/);
}

/**
 * Confirms a researched company as it stands, one screen each (what it
 * does, then each question), to the last, whose This looks right to me
 * starts the goal's draft and opens the sources step.
 */
export async function finishCompany(page: Page) {
  const count = page.locator(".on-focus-count");
  await expect(count).toHaveText(/^1 of \d+$/);
  const n = Number((await count.textContent())!.match(/of (\d+)/)![1]);
  for (let i = 1; i <= n; i++) {
    await expect(count).toHaveText(`${i} of ${n}`);
    await page.getByRole("button", { name: "This looks right to me" }).click();
  }
  await expect(page).toHaveURL(/\/ontology\/new\?step=sources$/);
}

/**
 * Walks the wizard on from the sources step as it stands (every synced
 * connector unless changed, no document sets) with no goal to the review,
 * and opens its Advanced, naming the ontology `name` when given: the
 * database shows, a new one unless chosen (chooseDatabase).
 */
export async function reviewOntology(page: Page, name?: string) {
  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  await expect(page).toHaveURL(/\/ontology\/new\?step=review$/);
  await openAdvanced(page);
  if (name !== undefined) await page.getByLabel("Ontology name").fill(name);
}

/** Opens the review's Advanced (name and database) unless it is open. */
export async function openAdvanced(page: Page) {
  const advanced = page.locator("details.on-advanced");
  if (!(await advanced.evaluate((d) => (d as HTMLDetailsElement).open)))
    await advanced.getByText("Advanced: name and database").click();
  await expect(page.getByLabel("Ontology name")).toBeVisible();
}

/** Chooses the review's existing database `name` ("orders in Production"). */
export async function chooseDatabase(page: Page, name: string | RegExp) {
  await page.getByRole("radio", { name: "Use an existing one" }).click();
  await page.getByRole("radio", { name }).check();
}

/** Creates the ontology from the review: Create and generate. */
export async function finishOntology(page: Page) {
  await page.getByRole("button", { name: "Create and generate" }).click();
}

/**
 * Opens a new workspace's first ontology from its onboarding, with Set up
 * here, and skips Your company: the sources step shows.
 */
export async function startFirstOntology(page: Page) {
  await page.goto("/ontology/new");
  await page.getByRole("button", { name: "Set up here" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  await expect(page).toHaveURL(/\/ontology\/new\?step=sources$/);
}

/**
 * Where a new ontology's wizard lands, its first generation's page: the
 * ontology's overview path.
 */
export async function createdOntology(page: Page): Promise<string> {
  await expect(page).toHaveURL(/\/ontology\/ont_\w+\/generations\/gen_/);
  return new URL(page.url()).pathname.replace(/\/generations\/.*$/, "");
}

/**
 * Creates a new workspace's first ontology from its onboarding, with Set up
 * here: no company, drafted from one uploaded document (into General), with
 * nothing connected, so named General, on a new database (which brings the
 * workspace its free Helix plan), and made current and loaded once drafted.
 * The workspace then offers every page. The ontology's overview path.
 */
export async function createFirstOntology(page: Page): Promise<string> {
  await startFirstOntology(page);
  const chooser = page.waitForEvent("filechooser");
  await page.getByRole("button", { name: "Upload documents" }).click();
  await (await chooser).setFiles([file("notes.md", "# Notes\n")]);
  await expect(uploadCard(page, "notes.md")).toContainText("Uploaded");
  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  await finishOntology(page);
  return createdOntology(page);
}

/**
 * The seeded contract (mock/fixtures/contract.md): it names Globex and
 * Initech, two Stripe customers, and Umbrella Holdings.
 */
export const CONTRACT = readFileSync(
  new URL("../../../mock/fixtures/contract.md", import.meta.url),
);

/**
 * Seeds Acme's "Contracts by area" split into `core` and `billing`, its
 * third version current and loaded in full, Stripe's invoices table read
 * by both subgraphs (mock/fixtures/subgraphs.ts seedReloadFixture): the
 * ontology and version a subgraph reload starts from.
 */
export async function splitAndLoad() {
  await mock.configure({ reloadFixture: true });
  return { ontologyId: "ont_acme_areas", versionId: "ver_areas_3" };
}

/**
 * Makes Customer contracts' version 3, the contracts draft, current from
 * its page.
 */
export async function makeContractsCurrent(page: Page) {
  await page.goto("/ontology/ont_acme_contracts/versions/ver_seed_3");
  await page.getByRole("button", { name: "Make current" }).click();
  await page
    .getByRole("dialog", { name: "Make version 3 current?" })
    .getByRole("button", { name: "Make current" })
    .click();
  await expect(page.getByText("Version 3 is now current.")).toBeVisible();
}

/**
 * Loads Customer contracts' current version 3 from its Loads page and waits
 * on the load's page (where the overview's "isn’t loaded yet" can't pass
 * for "Loaded") for the end; the load's id.
 */
export async function loadVersion3(page: Page): Promise<string> {
  await page.goto("/ontology/ont_acme_contracts#loads");
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await page
    .getByRole("dialog", { name: "Load version 3 into contracts?" })
    .getByRole("button", { name: "Load" })
    .click();
  await expect(page).toHaveURL(/\/loads\/load_/);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 20_000 });
  return new URL(page.url()).pathname.split("/").pop()!;
}

/** Makes Customer contracts' version 3 current and loads it: Stripe's customers and invoices. */
export async function loadContracts(page: Page) {
  await mock.configure({ loadStepMs: 100 });
  await makeContractsCurrent(page);
  await loadVersion3(page);
}

/**
 * Starts a load of Customer contracts' current version 3 from the
 * overview's "Version 3 isn’t loaded yet" callout, through the Load dialog.
 */
export async function startContractsLoad(page: Page) {
  await page.goto("/ontology/ont_acme_contracts");
  await page
    .getByRole("status")
    .filter({ hasText: "Version 3 isn’t loaded yet" })
    .getByRole("button", { name: "Load data" })
    .click();
  await page
    .getByRole("dialog", { name: "Load version 3 into contracts?" })
    .getByRole("button", { name: "Load" })
    .click();
}

/**
 * A contract beside the seeded one whose load asks people to decide: held
 * claims, a value in conflict with the table (GBP), a name in no row that
 * blocks a claim (Umbrella Holdings), and relationships the ontology lacks.
 */
export const HEDGED =
  "# Hedged deal\n\nUmbrella Holdings was copied. Globex Corporation and Initech may have signed. Globex Corporation supplies Initech. Initech competes with Globex Corporation.\n\n## Billing\n\nGlobex Corporation is billed in GBP.\n";

/**
 * Uploads the seeded contract (and `more` with it) into General, makes
 * Customer contracts' version 3 current and loads it from the overview,
 * waiting on the load's page for the end: its current load reads Stripe's
 * customers and invoices and General.
 */
export async function uploadAndLoadContract(
  page: Page,
  more: ReturnType<typeof file>[] = [],
) {
  await uploadInData(page, [file("contract.md", CONTRACT), ...more]);
  await makeContractsCurrent(page);
  await startContractsLoad(page);
  await expect(page).toHaveURL(/\/loads\/load_/);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 20_000 });
}

/**
 * A kind that signs in opens its form on Connect with <provider>: its key's
 * form is behind the kind's "Use … instead".
 */
export async function chooseKeyForm(form: Locator) {
  await form.getByRole("button", { name: /^Use (a|an) .+ instead$/ }).click();
}

/** A CSRF token for the signed-in page's session. */
export async function csrfToken(page: Page): Promise<string> {
  const res = await page.request.get("/papi/csrf");
  expect(res.status()).toBe(200);
  return (await res.json()).token;
}

/**
 * A POST to the WFE through the BFF, as the app makes it, that must answer
 * 200: its JSON.
 */
export async function postToWfe(page: Page, path: string, data: object) {
  const res = await page.request.post(`/papi${path}`, {
    data,
    headers: {
      origin: new URL(page.url()).origin,
      "x-helix-csrf": await csrfToken(page),
    },
  });
  expect(res.status(), await res.text()).toBe(200);
  return res.json();
}

/**
 * Asks `question` of an ontology's current load through the WFE, as the
 * Analyst's composer did before Founder, and opens its thread on Founder's
 * page, read only (`?thread=`): the question's article.
 */
export async function askAnalyst(
  page: Page,
  question: string,
  ontologyId = "ont_acme_contracts",
) {
  const asked = await postToWfe(
    page,
    `/v1/workspaces/ws_acme/foundry/ontologies/${ontologyId}/questions`,
    { question, clientToken: randomUUID() },
  );
  const thread: string = asked.question.threadId || asked.question.id;
  await page.goto(`/ask/${ontologyId}?thread=${thread}`);
  return page.getByRole("article", { name: `Question: ${question}` });
}

/**
 * Starts one of Ada's threads with Founder through the WFE, as its composer
 * does, sending no page: the thread's id.
 */
export async function startFounderThread(
  page: Page,
  text: string,
): Promise<string> {
  return (
    await postToWfe(page, "/v1/workspaces/ws_acme/foundry/agent/turns", {
      text,
      clientToken: randomUUID(),
    })
  ).thread.id;
}

/**
 * Adds Billing replica, Acme's second PostgreSQL connection, through the
 * BFF as its form does: its id.
 */
export async function addBillingReplica(page: Page): Promise<string> {
  return (
    await postToWfe(page, "/v1/workspaces/ws_acme/foundry/connectors", {
      name: "Billing replica",
      config: {
        postgres: {
          host: "billing.acme.example.com",
          database: "billing",
          user: "ro",
          password: "pw",
        },
      },
    })
  ).connector.id;
}

export const sessionCookie = async (page: Page) =>
  (await page.context().cookies()).find((c) => c.name === "foundry-session");

/**
 * A DataGrid's columns fill its width, or sit at their minimum widths and
 * scroll when those don't fit: never wider, never short of the frame. No
 * cell clips a link or button in it, as a column too narrow for its
 * actions does.
 */
export async function expectGridFits(grid: Locator) {
  const { row, client, columns, clipped } = await grid.evaluate(
    (el: HTMLElement) => ({
      row: el.querySelector(".hf-grid-head")!.getBoundingClientRect().width,
      client: el.clientWidth,
      columns: [
        ...el.style
          .getPropertyValue("--hf-grid-template")
          // A growing column's least width, or a fixed column's width.
          .matchAll(/(\d+)px/g),
      ].reduce((n, m) => n + Number(m[1]), 0),
      clipped: [
        ...el.querySelectorAll<HTMLElement>(".hf-grid-td :is(a, button)"),
      ]
        .filter((c) => {
          const cell = c.closest(".hf-grid-td")!.getBoundingClientRect(),
            r = c.getBoundingClientRect();
          return (
            r.top < cell.top - 0.5 ||
            r.bottom > cell.bottom + 0.5 ||
            r.left < cell.left - 0.5 ||
            r.right > cell.right + 0.5
          );
        })
        .map((c) => c.textContent),
    }),
  );
  expect(columns).toBeGreaterThan(0);
  expect(row).toBeCloseTo(Math.max(client, columns), 0);
  expect(clipped).toEqual([]);
}

/**
 * Picks the option named `option` in a kit Select: opens its list from the
 * trigger (a combobox button, which shows the chosen label) and clicks it.
 */
export async function choose(select: Locator, option: string | RegExp) {
  await select.click();
  await select
    .page()
    .getByRole("listbox")
    .getByRole("option", { name: option, exact: true })
    .click();
}

/** A file for a file chooser: Markdown by its extension, else plain text. */
export const file = (name: string, text: string | Buffer) => ({
  name,
  mimeType: name.endsWith(".md") ? "text/markdown" : "text/plain",
  buffer: Buffer.isBuffer(text) ? text : Buffer.from(text, "utf8"),
});

/**
 * Where data is added: the new-connector pages (the kinds, a kind's form)
 * or, from an ontology's wizard and Generate, their dialog; a dialog over
 * them while one is open.
 */
export const addData = (page: Page) =>
  page.locator("dialog[open], .hf-page .dc-picker, .dc-connect-page").last();
/**
 * Picks a kind to add: a link on the new-connector page, a button in the
 * wizard's dialog.
 */
export const pickKind = (page: Page, name: string) =>
  addData(page)
    .getByRole("link", { name, exact: true })
    .or(addData(page).getByRole("button", { name, exact: true }))
    .click();

/** The Connectors panel, beside every Connectors page. */
export const explorer = (page: Page) =>
  page.getByRole("complementary", { name: "Connectors" });
/** The Documents panel's tree, beside the Documents pages. */
export const dataTree = (page: Page) =>
  explorer(page).getByRole("tree", { name: "Documents" });

/**
 * The card of an upload, in the explorer's or the Data page's uploads
 * (each lists the uploads it started).
 */
export const uploadCard = (page: Page, name: string) =>
  page.getByRole("list", { name: "Uploads" }).getByRole("listitem", { name });

/**
 * Uploads files from the Documents panel: into `set` with its row's button,
 * else with Upload documents (the default set, General), and waits for
 * each to end. Opens /data/documents unless a Documents page is open.
 */
export async function uploadInData(
  page: Page,
  files: ReturnType<typeof file>[],
  set?: string,
) {
  if (!new URL(page.url(), "http://x").pathname.startsWith("/data/documents"))
    await page.goto("/data/documents");
  const chooser = page.waitForEvent("filechooser");
  await (
    set
      ? dataTree(page)
          .getByRole("treeitem", { name: set, exact: true })
          .getByRole("button", { name: `Upload into ${set}` })
      : explorer(page).getByRole("button", { name: "Upload documents" })
  ).click();
  await (await chooser).setFiles(files);
  for (const f of files)
    await expect(uploadCard(page, f.name)).toContainText(
      /Uploaded|Already uploaded/,
    );
}

/**
 * Uploads `n` contracts into General, each naming `name` (a company the
 * Stripe rows don't hold): each is a review of the name in its document,
 * which a link in one of them settles in all.
 */
export async function uploadNaming(page: Page, name: string, n: number) {
  await uploadInData(
    page,
    Array.from({ length: n }, (_, i) =>
      file(
        `naming-${i + 1}.md`,
        `# Order form ${i + 1}\n\n${name} signed order form ${i + 1}.\n`,
      ),
    ),
  );
}

/** A database read's `query_name` (POST /v1/databases:query-read, whose query is base64). */
export function readName(request: Request): string {
  const { queryJson } = request.postDataJSON() as { queryJson: string };
  return JSON.parse(Buffer.from(queryJson, "base64").toString()).query_name;
}
