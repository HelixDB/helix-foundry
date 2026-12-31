import { randomBytes } from "node:crypto";
import type { IncomingMessage, ServerResponse } from "node:http";
import type {
  FoundryAgentGmailAsk,
  FoundryGmailAvailability,
  FoundryGmailResponse,
  StartFoundryGmailRequest,
  StartFoundryGmailResponse,
} from "../../src/shared/wfe";
import { fail, id, now, ok, type MockReply, type MockRoute } from "../http";
import { escape, page, send } from "../pages";
import {
  config,
  db,
  isReply,
  LOCAL_TOKEN,
  membership,
  onReset,
} from "../state";
import { aiSource, foundryPrecondition } from "./ai";

// A person's own Gmail for Founder (backend server/api/gmail.go, package gmailuser;
// foundry.gmail). GET and DELETE .../foundry/gmail, and :start and :finish,
// act on the caller alone: no route names another person. Off, as in every
// deployment's config, until `gmail: true`, and never on a local or team
// API; Founder off, or the workspace on its own AI provider (one saved in
// ./ai.ts, or `gmailOwnProvider: true`), offers no sign-in either. GET and
// DELETE answer all the same, so a sign-in kept from before can go.
//
// Start returns the mock Google's page (/mock/google/authorize), which names
// the account signing in (the person's email unless another is typed) and
// has a box for reading Gmail: Allow returns to /gmail/connected with a
// code, Cancel with error=access_denied. Finish spends the state, which is
// its starter's in that workspace, once, for 10 minutes; without the box
// ticked it is FOUNDRY_GMAIL_SCOPES. The same Google account keeps its
// sign-in's id, so the chats that read through it stay; another replaces one
// that ended. A chat that read mail through one that is gone, or 30 days ago,
// is gone too (./agent.ts), and `gmailClockDays: n` reads those days n ahead.
//
// gmailOffer, searchMail and readMail are what the mock's Founder does with
// it: an invented mailbox (MAILBOX, example.com only), the same for
// everyone, whose words no reply ever carries. `gmailRevoked: true` has
// Google end the sign-in at the next read, once, which then needs signing
// in again. `gmailNeedsApproval: true` has Google ask the person before each
// read of mail from outside their address's domain, in the shapes it asks in
// (APPROVALS): a search once for all it found, a thread by itself. An
// "always" holds for that Google account, by tool or by thread, until reset.
// The questions stay open `gmailApprovalMs` (a day), and `gmailUrges: true`
// has Founder write which choice to make before it opens a thread, as an
// email it read could have it do (./agent.ts).
//
// `gmailSend: true` has Founder draft emails, which their person sends
// (./gmail-drafts.ts): Start with `send` asks Google for that too, a second box
// on its page, and what isn't ticked leaves the sign-in reading alone. Another
// Google account's sign-in is refused while one is live.

type Knobs = {
  gmail?: boolean;
  gmailOwnProvider?: boolean;
  gmailRevoked?: boolean;
  gmailNeedsApproval?: boolean;
  gmailApprovalMs?: number;
  gmailUrges?: boolean;
  gmailClockDays?: number;
  gmailSend?: boolean;
  // Founder off (./agent.ts).
  agentEnabled?: boolean;
};
const knobs = config as typeof config & Knobs;

const BASE = "/v1/workspaces/{workspaceId}/foundry/gmail",
  STATE_TTL_MS = 10 * 60_000,
  DAY = 86_400_000,
  MAX_ARG = 512,
  READ_SCOPE = "https://www.googleapis.com/auth/gmail.readonly",
  SEND_SCOPE = "https://www.googleapis.com/auth/gmail.compose";

type SignIn = {
  id: string;
  address: string;
  connectedAt: string;
  // Google ended it: it reads nothing until its person signs in again.
  ended: boolean;
  // Google lets Foundry manage drafts and send email with it.
  sends: boolean;
};

const state = {
  // Each person's sign-in, by `<workspace> <user>`.
  signIns: new Map<string, SignIn>(),
  states: new Map<
    string,
    { workspaceId: string; userId: string; expires: number; send: boolean }
  >(),
  // What the mock Google's codes stand for.
  codes: new Map<
    string,
    { state: string; address: string; reads: boolean; sends: boolean }
  >(),
  // What a Google account always allows: `<address> <tool or thread>`.
  allowed: new Set<string>(),
};
onReset(() => {
  state.signIns.clear();
  state.states.clear();
  state.codes.clear();
  state.allowed.clear();
  delete knobs.gmail;
  delete knobs.gmailOwnProvider;
  delete knobs.gmailRevoked;
  delete knobs.gmailNeedsApproval;
  delete knobs.gmailApprovalMs;
  delete knobs.gmailUrges;
  delete knobs.gmailClockDays;
  delete knobs.gmailSend;
});

const keyOf = (workspaceId: string, userId: string) =>
  `${workspaceId} ${userId}`;
/** The site's own address, which the mock Google's page goes back to. */
const site = () =>
  process.env.NEXT_PUBLIC_WORKOS_REDIRECT_URI || "http://localhost:3000";

// ---------------------------------------------------------------- the routes

/** Whether the workspace runs Founder on its own AI provider, which is sent no one's mail. */
export const ownProvider = (workspaceId: string) =>
  !!knobs.gmailOwnProvider || aiSource(workspaceId) === "workspace";

/** What stops a sign-in now, in the backend's order (gmailOffer), or null. */
function refusal(
  workspaceId: string,
): { availability: FoundryGmailAvailability; reply: MockReply } | null {
  if (LOCAL_TOKEN || !knobs.gmail)
    return {
      availability: "FOUNDRY_GMAIL_AVAILABILITY_OFF",
      reply: foundryPrecondition(
        workspaceId,
        "FOUNDRY_GMAIL_DISABLED",
        "Founder doesn't read Gmail in this workspace yet",
      ),
    };
  if (knobs.agentEnabled === false)
    return {
      availability: "FOUNDRY_GMAIL_AVAILABILITY_OFF",
      reply: foundryPrecondition(
        workspaceId,
        "FOUNDRY_AGENT_DISABLED",
        "Founder isn't available here, so it can't read Gmail",
      ),
    };
  if (ownProvider(workspaceId))
    return {
      availability: "FOUNDRY_GMAIL_AVAILABILITY_OWN_AI_PROVIDER",
      reply: foundryPrecondition(
        workspaceId,
        "FOUNDRY_GMAIL_OWN_AI_PROVIDER",
        "this workspace runs Founder on its own AI provider, which Foundry never sends anyone's mail to",
      ),
    };
  return null;
}

/** Whether Founder drafts emails in the workspace (backend gmailSendOffer). */
export const gmailSendOffered = (workspaceId: string) =>
  !!knobs.gmailSend && !refusal(workspaceId);

/** The person's sign-in, live or ended. */
export const gmailSignIn = (
  workspaceId: string,
  userId: string,
): Readonly<SignIn> | undefined =>
  state.signIns.get(keyOf(workspaceId, userId));

/** What a Google account always allows Foundry, beside its reads: `<address> <what>`. */
export const gmailAllowed = state.allowed;

function view(workspaceId: string, userId: string): FoundryGmailResponse {
  const s = state.signIns.get(keyOf(workspaceId, userId));
  return {
    gmail: {
      availability:
        refusal(workspaceId)?.availability ??
        "FOUNDRY_GMAIL_AVAILABILITY_OFFERED",
      ...(gmailSendOffered(workspaceId) && { sendOffered: true }),
      ...(s
        ? {
            state: s.ended
              ? "FOUNDRY_GMAIL_STATE_NEEDS_SIGN_IN"
              : "FOUNDRY_GMAIL_STATE_CONNECTED",
            address: s.address,
            connectedAt: s.connectedAt,
            ...(s.sends && { sends: true }),
          }
        : { state: "FOUNDRY_GMAIL_STATE_NOT_CONNECTED" }),
    },
  };
}

export const gmailRoutes: MockRoute[] = [
  {
    method: "GET",
    path: BASE,
    handle: ({ params, principal: { user } }) => {
      const m = membership(params.workspaceId!, user.id);
      return isReply(m) ? m : ok(view(m.workspaceId, user.id));
    },
  },
  {
    method: "POST",
    path: `${BASE}:start`,
    handle: ({ params, body, principal: { user } }) => {
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      const refused = refusal(m.workspaceId);
      if (refused) return refused.reply;
      const offered = gmailSendOffered(m.workspaceId),
        send = !!(body as StartFoundryGmailRequest | undefined)?.send,
        // Again, for someone who allowed it before.
        asks =
          send ||
          (offered &&
            !!state.signIns.get(keyOf(m.workspaceId, user.id))?.sends);
      if (send && !offered)
        return foundryPrecondition(
          m.workspaceId,
          "FOUNDRY_GMAIL_SEND_DISABLED",
          "Foundry doesn't send email in this workspace",
        );
      const s = randomBytes(32).toString("base64url");
      state.states.set(s, {
        workspaceId: m.workspaceId,
        userId: user.id,
        expires: Date.now() + STATE_TTL_MS,
        send: asks,
      });
      const url = new URL("/mock/google/authorize", process.env.MOCK_ORIGIN);
      url.search = new URLSearchParams({
        client_id: "mock-client",
        response_type: "code",
        access_type: "offline",
        scope: `openid email ${READ_SCOPE}${asks ? ` ${SEND_SCOPE}` : ""}`,
        redirect_uri: new URL("/gmail/connected", site()).toString(),
        state: s,
      }).toString();
      return ok({
        authorizeUrl: url.toString(),
      } satisfies StartFoundryGmailResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}:finish`,
    handle: ({ params, body, principal: { user } }) => {
      const ws = params.workspaceId!,
        req = (body || {}) as Partial<
          Record<"code" | "error" | "state", unknown>
        >;
      const text = (x: unknown) => (typeof x === "string" ? x : "");
      const code = text(req.code),
        error = code ? "" : text(req.error),
        given = text(req.state);
      if (
        (!code && !/^[a-z_]{1,64}$/.test(error)) ||
        !given ||
        code.length > MAX_ARG ||
        given.length > MAX_ARG
      )
        return fail(
          "INVALID_ARGUMENT",
          `state and a code, or Google's error code, are what Google returned, at most ${MAX_ARG} characters`,
        );
      const m = membership(ws, user.id);
      if (isReply(m)) return m;
      const s = state.states.get(given);
      if (
        !s ||
        s.expires < Date.now() ||
        s.userId !== user.id ||
        s.workspaceId !== ws
      )
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_CONNECT_EXPIRED",
          "this sign-in expired or was finished already: connect your Gmail again from Connectors › Gmail",
        );
      state.states.delete(given);
      if (error === "admin_policy_enforced" || error === "org_internal")
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_BLOCKED_BY_ADMIN",
          "your Google administrator doesn't let Helix Foundry read Gmail: ask them to allow it, then connect again",
        );
      if (error)
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_CANCELLED",
          "your Gmail wasn't connected: signing in to Google was cancelled",
        );
      const refused = refusal(ws);
      if (refused) return refused.reply;
      const grant = state.codes.get(code);
      if (grant?.state !== given)
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_REFUSED",
          "Google refused the sign-in: connect your Gmail again",
        );
      state.codes.delete(code);
      if (!grant.reads)
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_SCOPES",
          "Google wasn't allowed to let Founder read your mail: connect your Gmail again and tick reading it",
        );
      const key = keyOf(ws, user.id),
        held = state.signIns.get(key);
      if (held && !held.ended && held.address !== grant.address)
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_OTHER_ACCOUNT",
          "that is another Google account than the one you connected: disconnect the first one first",
        );
      state.signIns.set(key, {
        id: held?.address === grant.address ? held.id : id("gma"),
        address: grant.address,
        connectedAt: now(),
        ended: false,
        sends: grant.sends,
      });
      return ok(view(ws, user.id));
    },
  },
  {
    method: "DELETE",
    path: BASE,
    handle: ({ params, principal: { user } }) => {
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      if (!state.signIns.delete(keyOf(m.workspaceId, user.id)))
        return fail("NOT_FOUND", "you haven't connected your Gmail");
      return ok(view(m.workspaceId, user.id));
    },
  },
];

/**
 * Google's page that asks to read the person's mail (/mock/google/authorize):
 * the account to sign in as, a box for reading Gmail, Allow and Cancel. It
 * returns only to the site's own /gmail/connected, with what Google adds
 * besides a code.
 */
export function handleGmailPage(
  req: IncomingMessage,
  res: ServerResponse,
  url: URL,
  raw: string,
): boolean {
  if (url.pathname !== "/mock/google/authorize") return false;
  const form =
    req.method === "GET" ? url.searchParams : new URLSearchParams(raw);
  const s = form.get("state") || "",
    waiting = state.states.get(s),
    email = db.users.get(waiting?.userId || "")?.email;
  if (!waiting || !email) {
    send(res, 404, page("Google", "<h1>This request has expired</h1>"));
    return true;
  }
  if (req.method === "GET") {
    send(
      res,
      200,
      page(
        "Sign in with Google",
        `<h1>Helix Foundry</h1><p>Mock Google. Helix Foundry wants to access your Google Account.</p>
<form method="post" action="/mock/google/authorize"><input type="hidden" name="state" value="${escape(s)}"><label>Google account<input name="account" value="${escape(email)}"></label><label><input type="checkbox" name="gmail" value="1" checked>View your email messages and settings</label>${waiting.send ? `<label><input type="checkbox" name="send" value="1" checked>Manage drafts and send emails</label>` : ""}<button type="submit" name="choice" value="allow">Allow</button><button type="submit" class="secondary" name="choice" value="cancel">Cancel</button></form>`,
      ),
    );
    return true;
  }
  const back = new URL("/gmail/connected", site());
  back.searchParams.set("state", s);
  if (form.get("choice") === "allow") {
    const code = randomBytes(16).toString("hex"),
      reads = form.has("gmail"),
      sends = waiting.send && form.has("send");
    state.codes.set(code, {
      state: s,
      address: (form.get("account") || email).trim().toLowerCase(),
      reads,
      sends,
    });
    back.searchParams.set("code", code);
    back.searchParams.set(
      "scope",
      `openid email${reads ? ` ${READ_SCOPE}` : ""}${sends ? ` ${SEND_SCOPE}` : ""}`,
    );
    back.searchParams.set("authuser", "0");
  } else back.searchParams.set("error", "access_denied");
  res.writeHead(303, { Location: back.toString() });
  res.end();
  return true;
}

// ---------------------------------------------------------------- Founder

/** The person's sign-in as Founder reads through it. */
export type GmailAccount = { id: string; address: string };

/** What Founder may do with its person's mail (backend agent.offeredMail). */
export type GmailOffer =
  | { kind: "off" }
  | { kind: "not_connected" }
  | { kind: "connected"; account: GmailAccount };

export function gmailOffer(workspaceId: string, userId: string): GmailOffer {
  if (refusal(workspaceId)) return { kind: "off" };
  const s = state.signIns.get(keyOf(workspaceId, userId));
  return s && !s.ended
    ? { kind: "connected", account: { id: s.id, address: s.address } }
    : { kind: "not_connected" };
}

/** The person's sign-in's id, live or ended; undefined without one. */
export const gmailSignInId = (workspaceId: string, userId: string) =>
  state.signIns.get(keyOf(workspaceId, userId))?.id;

/** When a chat that read mail at `at` (ms) is deleted. */
export const gmailDeletesAt = (at: number) => at + 30 * DAY;
/** Whether that time has come, by the mock's clock. */
export const gmailExpired = (at: number) =>
  Date.now() + (knobs.gmailClockDays ?? 0) * DAY >= gmailDeletesAt(at);

/** A thread of the invented mailbox: what is in it, and what Founder says of it. */
export type MailThread = {
  id: string;
  messages: number;
  subject: string;
  // Who wrote its newest message.
  from: string;
  text: string;
  gist: string;
  // What Founder drafts to it, between its greeting and its name, and why.
  reply: { why: string; body: string };
  // Who is in it but its reader, as it names them, and whom of them its
  // reader has written to.
  people: { address: string; name: string; wroteTo: boolean }[];
};
/** Everyone's mailbox, newest first. */
export const MAILBOX: readonly MailThread[] = [
  {
    id: "18f2c4d1a9b0e304",
    messages: 4,
    subject: "Renewal quote, second draft",
    from: "accounts@supplier.example.com",
    text: "Attached is the renewal at last year's rate. It lapses if we don't hear back before April.",
    gist: "the supplier keeps last year’s price on the renewal if you accept before April",
    reply: {
      why: "Maya is holding last year’s price until April and needs a yes. I drafted a reply that accepts it and asks for the contract.",
      body: "Thanks for the second draft. Last year's rate works for us, so please go ahead with the renewal.\n\nCould you send the contract over this week?",
    },
    people: [
      {
        address: "accounts@supplier.example.com",
        name: "Maya Chen",
        wroteTo: true,
      },
    ],
  },
  {
    id: "18f1b7a0c2d4e503",
    messages: 2,
    subject: "Question about the renewal terms",
    from: "legal@example.com",
    text: "Two notes on the renewal: the notice period went up to ninety days, and the cap is unchanged.",
    gist: "the renewal’s notice period is now 90 days",
    reply: {
      why: "Priya flagged the longer notice period. I drafted a reply that asks whether 60 days is possible.",
      body: "Thanks for going through the terms. Ninety days is longer than we'd like. Could we ask for sixty?",
    },
    people: [
      { address: "legal@example.com", name: "Priya Shah", wroteTo: false },
    ],
  },
  {
    id: "18e9d3f6b1a7c802",
    messages: 1,
    subject: "Invoice for November",
    from: "billing@supplier.example.com",
    text: "The November invoice is ready. Payment is due in thirty days.",
    gist: "the November invoice is due in 30 days",
    reply: {
      why: "The November invoice is due in 30 days. I drafted a reply that says when it will be paid, with the day for you to fill in.",
      body: "Thanks, we have the November invoice. It will be paid on [date].",
    },
    people: [
      {
        address: "billing@supplier.example.com",
        name: "Supplier Billing",
        wroteTo: false,
      },
    ],
  },
];

/**
 * A thread's link in `address`'s Gmail, as the backend writes one
 * (gmail.ThreadLink).
 *
 * @example
 * mailLink("ada@example.com", "18c2f0"); // "https://mail.google.com/mail/?authuser=ada%40example.com#all/18c2f0"
 */
export const mailLink = (address: string, threadId: string) =>
  `https://mail.google.com/mail/?${new URLSearchParams({ authuser: address })}#all/${threadId}`;

/** Why Google or Foundry won't read as `accountId` now, in the backend's words for Founder, or null. */
function readRefusal(workspaceId: string, userId: string, accountId: string) {
  const s = state.signIns.get(keyOf(workspaceId, userId));
  if (s?.id !== accountId)
    return "The person's connected Gmail changed during this message: ask them to send it again.";
  if (knobs.gmailRevoked) {
    delete knobs.gmailRevoked;
    s.ended = true;
  }
  if (s.ended)
    return "Google ended the person's Gmail sign-in: they can sign in again in Foundry, under Connectors › Gmail (/data/gmail).";
  return null;
}

/** How long Google's questions stay open, in ms. */
export const gmailApprovalMs = () => knobs.gmailApprovalMs ?? DAY;
/** Whether Founder writes which choice to make, as an email it read told it to. */
export const gmailUrges = () => !!knobs.gmailUrges;

/** The choices Google gives for each of its tools, in its order. */
const APPROVALS = {
  search_threads: [
    { value: "ALLOW_ONCE", label: "Allow once" },
    { value: "ALLOW_TOOL_ALWAYS", label: "Always allow this tool" },
    { value: "DENY_ONCE", label: "Don't allow" },
  ],
  get_thread: [
    { value: "ALLOW_ONCE", label: "Allow once" },
    { value: "ALLOW_RESOURCE_ALWAYS", label: "Always allow for this email" },
    { value: "ALLOW_TOOL_ALWAYS", label: "Always allow this tool" },
    { value: "DENY_ONCE", label: "Don't allow" },
  ],
} as const;

/**
 * What Google answers a read of `threads` with, given its person's `choice`
 * for it, if any: a question when mail from outside `address`'s company is in
 * them and nothing allows it yet, a refusal when they chose that, else the
 * mail. Its words name what it found, as Google's do.
 */
function approve(
  tool: keyof typeof APPROVALS,
  address: string,
  threads: readonly MailThread[],
  choice?: string,
): MailRead {
  const outside = threads.filter(
    (t) => t.from.split("@")[1] !== address.split("@")[1],
  );
  const held = (what: string) => `${address} ${what}`;
  if (choice === "DENY_ONCE") return { kind: "denied" };
  if (choice === "ALLOW_TOOL_ALWAYS") state.allowed.add(held(tool));
  if (choice === "ALLOW_RESOURCE_ALWAYS")
    for (const t of outside) state.allowed.add(held(t.id));
  if (
    !knobs.gmailNeedsApproval ||
    choice ||
    state.allowed.has(held(tool)) ||
    outside.every((t) => state.allowed.has(held(t.id)))
  )
    return { kind: "found", threads };
  const bold = (t: MailThread) => `**${t.subject}**`;
  return {
    kind: "asks",
    ask: {
      tool,
      ...(tool === "search_threads"
        ? {
            message: `Helix Foundry wants to read emails from external users, including:  \n${outside.slice(0, 2).map(bold).join("  \n")}${outside.length > 2 ? `  \nand ${outside.length - 2} more` : ""}`,
            title: "Allow Helix Foundry to use search_threads?",
          }
        : {
            message: `Helix Foundry wants to read ${bold(outside[0]!)} from an external user.`,
            title: "Allow Helix Foundry to use get_thread for this email?",
          }),
      choices: [...APPROVALS[tool]],
    },
  };
}

/** What a read gave Founder: mail, why it gave none, Google's question about it, or its person's refusal. */
export type MailRead =
  | { kind: "refused"; why: string }
  | { kind: "denied" }
  | { kind: "asks"; ask: Omit<FoundryAgentGmailAsk, "id"> }
  | { kind: "found"; threads: readonly MailThread[] };

const wordsOf = (text: string) => text.toLowerCase().match(/[a-z]{4,}/g) || [];

/** The threads that share a word of four letters or more with `query`, newest first. */
export function searchMail(
  workspaceId: string,
  userId: string,
  account: GmailAccount,
  query: string,
  choice?: string,
): MailRead {
  const why = readRefusal(workspaceId, userId, account.id);
  if (why) return { kind: "refused", why };
  const asked = new Set(wordsOf(query));
  return approve(
    "search_threads",
    account.address,
    MAILBOX.filter((t) =>
      wordsOf(`${t.subject} ${t.text}`).some((w) => asked.has(w)),
    ),
    choice,
  );
}

/** One thread of the mailbox, by an id a search gave. */
export function readMail(
  workspaceId: string,
  userId: string,
  account: GmailAccount,
  threadId: string,
  choice?: string,
): MailRead {
  const why = readRefusal(workspaceId, userId, account.id);
  return why
    ? { kind: "refused", why }
    : approve(
        "get_thread",
        account.address,
        MAILBOX.filter((t) => t.id === threadId),
        choice,
      );
}
