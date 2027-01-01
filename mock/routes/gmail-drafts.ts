import type {
  CloseFoundryGmailDraftRequest,
  FoundryGmailDraft,
  FoundryGmailDraftEdit,
  FoundryGmailDraftLine,
  FoundryGmailDraftQuestion,
  FoundryGmailDraftRefusal,
  FoundryGmailEmail,
  SendFoundryGmailDraftRequest,
} from "../../src/shared/wfe";
import { fail, id, ok, type MockReply, type MockRoute } from "../http";
import { config, isReply, membership, onReset } from "../state";
import { mailChat, type MailChat } from "./agent";
import { foundryPrecondition } from "./ai";
import { recordChange } from "./audit";
import {
  gmailAllowed,
  gmailExpired,
  gmailSendOffered,
  gmailSignIn,
  mailLink,
  type MailThread,
} from "./gmail";

// The emails Founder drafts for a person to send (backend gmail/gmaildraft,
// server/api/gmail_drafts.go): GET .../agent/gmail-drafts/{id} and its :send
// and :close, on the site alone, for the person whose chat it is, as long as
// the chat and its Gmail sign-in are there. Founder's side is ./agent.ts.
//
// A Send saves the email in the mock Google's drafts, then sends it from there,
// once; `mock.sentMail()` and `mock.gmailDrafts()` say what each holds.
// `gmailSendOutcome` is what Google does with one: "sent"; "away", "blocked" or
// "limit", which send nothing; "asks", the person's OK before it is sent, or
// "asks_draft", before it is saved, each until they always allow it; "lost",
// once, a Send whose answer never comes, and whose copy is seen gone right
// after; "lost_late" and "lost_unsent", once, one that leaves later or never
// does, which a read settles after `gmailCheckMs` (2 minutes, which the draft's
// time says it is whatever the knob); "gone", once, finds its copy in their
// Gmail gone. Gmail quotes the email a reply answers under it, whose text its
// card shows from the start. `gmailAdds: "<text>"` has Gmail put that after
// the quote too, which the card shows before anything is sent.

export type MailSendOutcome =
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
type Knobs = {
  gmailSendOutcome?: MailSendOutcome;
  gmailAdds?: string;
  gmailCheckMs?: number;
};
const knobs = config as typeof config & Knobs;
const SETTLES_MS = 120_000,
  checkMs = () => knobs.gmailCheckMs ?? SETTLES_MS,
  MAX_OPEN = 3;

type Email = Required<FoundryGmailEmail>;
type Tool = "create_draft" | "send_message";
type RefusalWord =
  FoundryGmailDraftRefusal extends `FOUNDRY_GMAIL_DRAFT_REFUSAL_${infer W}`
    ? W
    : never;

export type StoredMailDraft = {
  id: string;
  workspaceId: string;
  userId: string;
  // The chat, its turn that last wrote it, and the sign-in it was written
  // through.
  threadId: string;
  turnId: string;
  signInId: string;
  revision: number;
  email: Email;
  // The thread it answers; none for a new email.
  answers: MailThread | null;
  why: string;
  // The text its card shows under the body: of a reply, the email it answers,
  // until Gmail puts something else there.
  below: string;
  before: Email | null;
  // The addresses its person put on its card.
  typed: string[];
  // Every address, and every host linked to, Founder ever put in it.
  wrote: { addresses: string[]; hosts: string[] };
  // A copy of it left their Gmail drafts, sent or deleted.
  maybeSent: boolean;
  // Its copy in their Gmail, by id, and that an earlier one may be there.
  google: string;
  copies: boolean;
  state:
    | { kind: "OPEN"; refusal?: RefusalWord }
    | { kind: "ASKING"; tool: Tool; question: FoundryGmailDraftQuestion }
    // Whether it leaves, which the mock knows and Google hasn't said.
    | { kind: "SENDING"; at: number; left: boolean }
    | { kind: "SENT"; threadUrl: string }
    | { kind: "DONE" };
  updatedAt: number;
};
export type SentMail = Email & { from: string; below: string };

const state = {
  drafts: [] as StoredMailDraft[],
  // The mock Google's: what was sent, and the drafts it holds.
  sent: [] as SentMail[],
  google: new Map<string, SentMail>(),
};
onReset(() => {
  state.drafts.length = 0;
  state.sent.length = 0;
  state.google.clear();
  delete knobs.gmailSendOutcome;
  delete knobs.gmailAdds;
  delete knobs.gmailCheckMs;
});

/** Every email the mock Google sent, oldest first. */
export const sentMail = (): readonly SentMail[] => state.sent;
/** The drafts the mock Google holds. */
export const googleDrafts = (): SentMail[] => [...state.google.values()];

const lower = (all: readonly string[]) => all.map((a) => a.toLowerCase());
const recipients = (e: Email) => [...e.to, ...e.cc];
const same = (a: Email, b: Email) => JSON.stringify(a) === JSON.stringify(b);
const ADDRESS = /[a-z0-9.!#$%&'*+/=?^_`{|}~-]+@(?:[a-z0-9-]+\.)+[a-z]{2,63}/gi,
  isAddress = (a: string) => a.replace(ADDRESS, "") === "" && a !== "";
/** The addresses a person typed in these words. */
const typedIn = (words: readonly string[]) =>
  words.flatMap((w) => lower(w.match(ADDRESS) || []));
/** The hosts these words link to. */
const hostsIn = (words: string) => [
  ...new Set(
    [
      ...words
        .replace(ADDRESS, " ")
        .matchAll(/(?:https?:\/\/)?((?:[a-z0-9-]+\.)+[a-z]{2,24})\b/gi),
    ].map((m) => m[1]!.toLowerCase().replace(/^www\./, "")),
  ),
];
// What Foundry takes out of an email: characters nobody sees.
const clean = (s: string) =>
  s.replace(/[\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/g, "");

// ---------------------------------------------------------------- Founder's

/**
 * The open drafts of a chat, oldest first: one Google asks about is, until
 * its person answers.
 */
export const openDrafts = (threadId: string): readonly StoredMailDraft[] =>
  state.drafts.filter((d) => d.threadId === threadId && isOpen(d));
const isOpen = (d: StoredMailDraft) =>
  d.state.kind === "OPEN" || d.state.kind === "ASKING";

/**
 * Founder's tool: the open draft `at.id` changed, else a new one of that id;
 * undefined once three aren't sent or closed.
 */
export function writeDraft(
  at: Pick<
    StoredMailDraft,
    | "id"
    | "workspaceId"
    | "userId"
    | "threadId"
    | "turnId"
    | "signInId"
    | "answers"
    | "why"
  >,
  email: Email,
): { draft_id: string; revision: number } | undefined {
  const now = Date.now(),
    held = openDrafts(at.threadId).find((x) => x.id === at.id),
    wrote = {
      addresses: [
        ...new Set([
          ...(held?.wrote.addresses ?? []),
          ...lower(recipients(email)),
        ]),
      ],
      hosts: [
        ...new Set([...(held?.wrote.hosts ?? []), ...hostsIn(email.body)]),
      ],
    };
  if (held) {
    const d = held;
    // What its person had, until they answer it, however often Founder does.
    const had = d.before ?? d.email;
    Object.assign(d, {
      before: same(had, email) ? null : had,
      ...changed(d, email),
      revision: d.revision + 1,
      turnId: at.turnId,
      why: at.why,
      wrote,
      state: { kind: "OPEN" },
      updatedAt: now,
    } satisfies Partial<StoredMailDraft>);
    return { draft_id: d.id, revision: d.revision };
  }
  if (
    state.drafts.filter(
      (x) =>
        x.threadId === at.threadId && (isOpen(x) || x.state.kind === "SENDING"),
    ).length >= MAX_OPEN
  )
    return undefined;
  const d: StoredMailDraft = {
    ...at,
    revision: 1,
    email,
    below: at.answers?.text ?? "",
    before: null,
    typed: [],
    wrote,
    maybeSent: false,
    google: "",
    copies: false,
    state: { kind: "OPEN" },
    updatedAt: now,
  };
  state.drafts.push(d);
  return { draft_id: d.id, revision: d.revision };
}

/** What becomes of a draft whose email is now `email`: another needs another copy in Gmail. */
const changed = (d: StoredMailDraft, email: Email) =>
  same(d.email, email)
    ? { email }
    : { email, google: "", copies: d.copies || !!d.google };

/**
 * `d`, open, once its person sent `email` with a message, a Send or Done
 * (gmaildraft.Took): what Founder wrote stays Founder's, and another email is
 * open, with nothing asked or said of it.
 */
function took(d: StoredMailDraft, email: Email) {
  const ours = [
      ...d.wrote.addresses,
      ...lower([
        ...recipients(d.email),
        ...(d.before ? recipients(d.before) : []),
      ]),
    ],
    another = !same(d.email, email);
  Object.assign(d, {
    typed: [
      ...new Set([
        ...d.typed,
        ...lower(recipients(email)).filter((a) => !ours.includes(a)),
      ]),
    ],
    before: null,
    ...changed(d, email),
    ...(another && {
      revision: d.revision + 1,
      state: { kind: "OPEN" },
      updatedAt: Date.now(),
    }),
  } satisfies Partial<StoredMailDraft>);
}

const emailOf = (
  d: StoredMailDraft,
  e: FoundryGmailEmail | undefined,
): Email => ({
  to: (e?.to || []).map((a) => a.trim()).filter(Boolean),
  cc: (e?.cc || []).map((a) => a.trim()).filter(Boolean),
  subject: d.answers ? d.email.subject : (e?.subject ?? ""),
  body: e?.body ?? "",
});

/**
 * The open drafts a message brings, as its person left them: why it is
 * refused, or how they are saved once it is taken.
 */
export function bringDrafts(
  workspaceId: string,
  userId: string,
  threadId: string | undefined,
  edits: readonly FoundryGmailDraftEdit[],
): MockReply | { save: () => void } {
  if (!edits.length) return { save: () => undefined };
  if (!threadId || edits.length > MAX_OPEN)
    return fail(
      "INVALID_ARGUMENT",
      `gmail_drafts comes with the text of a message to a thread, on Foundry's site, at most ${MAX_OPEN}`,
    );
  const saves: [StoredMailDraft, Email][] = [];
  for (const e of edits) {
    const d = state.drafts.find(
      (x) =>
        x.id === e.id &&
        x.workspaceId === workspaceId &&
        x.userId === userId &&
        x.threadId === threadId,
    );
    if (!d) return fail("NOT_FOUND", "email draft not found");
    if (!isOpen(d)) continue;
    if (d.revision !== e.revision) return stale(workspaceId);
    saves.push([d, emailOf(d, e.email)]);
  }
  return { save: () => saves.forEach(([d, email]) => took(d, email)) };
}
const stale = (ws: string, then = "press Send") =>
  foundryPrecondition(
    ws,
    "FOUNDRY_GMAIL_DRAFT_CHANGED",
    `the email changed since you read it: read it again, then ${then}`,
  );

// ----------------------------------------------------------------- a Send

const CHOICES: Record<Tool, FoundryGmailDraftQuestion["choices"]> = {
  create_draft: [
    { value: "ALLOW_ONCE", label: "Allow once" },
    { value: "ALLOW_TOOL_ALWAYS", label: "Always allow this tool" },
    { value: "DENY_ONCE", label: "Don't allow" },
  ],
  send_message: [
    { value: "ALLOW_ONCE", label: "Allow once" },
    {
      value: "ALLOW_AUDIENCE_ALWAYS",
      label: "Always allow for these recipients",
    },
    { value: "ALLOW_TOOL_ALWAYS", label: "Always allow this tool" },
    { value: "DENY_ONCE", label: "Don't allow" },
  ],
};
const audience = (address: string, d: StoredMailDraft) =>
  `${address} send ${lower(recipients(d.email)).sort().join()}`;

/** The email a reply answers as Gmail quotes it under one. */
const quoted = ({ people, from, text }: MailThread) =>
  `On Mon, Nov 16, 2026 9:12 AM, ${people[0]!.name} <\n${from}> wrote:\n\n> ${text.replace(/\n/g, "\n> ")}\n>`;

/** Carries a Send on as the mock Google has it, `allowed` the call its person just did. */
function carryOn(d: StoredMailDraft, address: string, allowed?: Tool) {
  const outcome = knobs.gmailSendOutcome ?? "sent",
    open = (refusal: RefusalWord) => {
      d.state = { kind: "OPEN", refusal };
    },
    asks = (tool: Tool) => {
      const to = recipients(d.email).join(", ");
      d.state = {
        kind: "ASKING",
        tool,
        question: {
          id: id("gmq"),
          tool,
          message:
            tool === "create_draft"
              ? `Helix Foundry wants to save a draft of **${d.email.subject}** in your Gmail.`
              : `Helix Foundry wants to send **${d.email.subject}** to:  \n**${to}**`,
          title: `Allow Helix Foundry to use ${tool}?`,
          choices: CHOICES[tool],
        },
      };
    },
    wants = (tool: Tool) =>
      allowed !== tool && !gmailAllowed.has(`${address} ${tool}`);
  if (outcome === "away") return open("AWAY");
  if (outcome === "gone") {
    delete knobs.gmailSendOutcome;
    state.google.delete(d.google);
    return gone(d);
  }
  if (!d.google) {
    if (outcome === "asks_draft" && wants("create_draft"))
      return asks("create_draft");
    d.google = id("r");
    state.google.set(d.google, {
      ...d.email,
      from: address,
      below: d.answers
        ? [quoted(d.answers), knobs.gmailAdds].filter(Boolean).join("\n\n")
        : "",
    });
  }
  // What its card shows, as Gmail writes it.
  const { below } = state.google.get(d.google)!,
    shown = d.below === d.answers?.text ? quoted(d.answers) : d.below;
  if (below !== shown) {
    d.below = below;
    d.updatedAt = Date.now();
    // Its person is to read this before another Send.
    d.revision++;
    return open("BELOW");
  }
  if (outcome === "blocked") return open("BLOCKED");
  if (outcome === "limit") return open("LIMIT");
  if (
    outcome === "asks" &&
    wants("send_message") &&
    !gmailAllowed.has(audience(address, d))
  )
    return asks("send_message");
  const left = outcome !== "lost_unsent";
  if (left) {
    state.sent.push(state.google.get(d.google)!);
    state.google.delete(d.google);
  }
  if (outcome.startsWith("lost")) delete knobs.gmailSendOutcome;
  if (outcome === "lost_late" || outcome === "lost_unsent")
    d.state = { kind: "SENDING", at: Date.now(), left };
  else
    sent(
      d,
      d.answers && outcome !== "lost" ? mailLink(address, d.answers.id) : "",
    );
}
/** Its copy in their Gmail is gone: sent, or deleted, which no one can tell. */
function gone(d: StoredMailDraft) {
  Object.assign(d, {
    google: "",
    maybeSent: true,
    revision: d.revision + 1,
    state: { kind: "OPEN", refusal: "GONE" },
  } satisfies Partial<StoredMailDraft>);
}
function sent(d: StoredMailDraft, threadUrl: string) {
  Object.assign(d, {
    state: { kind: "SENT", threadUrl },
    google: "",
    maybeSent: false,
    why: "",
    below: "",
    before: null,
    email: { ...d.email, body: "" },
    updatedAt: Date.now(),
  } satisfies Partial<StoredMailDraft>);
}

/** What a card points out (gmaildraft.Lines), the first that fits of each recipient. */
function linesOf(
  d: StoredMailDraft,
  own: string,
  { words, read, workspace }: MailChat,
): FoundryGmailDraftLine[] {
  // One of its addresses or links shows only while the card holds it, so what
  // Founder once wrote counts too: Undo may bring it back.
  const versions = [d.email, ...(d.before ? [d.before] : [])],
    typed = new Set([...d.typed, ...typedIn(words), own]),
    known = hostsIn(words.join("\n")),
    others = read.filter((t) => t !== d.answers?.id).length,
    also = [
      ...(others
        ? [
            `${others} ${d.answers ? "other " : ""}email thread${others === 1 ? "" : "s"}`,
          ]
        : []),
      ...(workspace ? ["workspace data"] : []),
    ],
    people = d.answers?.people ?? [],
    seen = versions.flatMap(recipients),
    all = [
      ...new Set(seen),
      ...d.wrote.addresses.filter((a) => !lower(seen).includes(a)),
    ];
  const kind = (k: string) =>
    `FOUNDRY_GMAIL_DRAFT_LINE_KIND_${k}` as FoundryGmailDraftLine["kind"];
  return [
    ...all.flatMap((address): FoundryGmailDraftLine[] => {
      if (!isAddress(address) || typed.has(address.toLowerCase())) return [];
      if (!d.answers)
        return [
          {
            kind: kind("FOUND"),
            warning: true,
            address,
            text: `Founder found ${address}; you didn’t write it. Check it before you send.`,
          },
        ];
      const p = people.find(
        (x) => x.address.toLowerCase() === address.toLowerCase(),
      );
      if (!p)
        return [
          {
            kind: kind("OUTSIDER"),
            warning: true,
            address,
            text: `${address} isn’t in this email thread, and you didn’t write it. Check it before you send.`,
          },
        ];
      if (p.wroteTo || address.split("@")[1] === own.split("@")[1]) return [];
      return [
        people.some((x) => x.wroteTo)
          ? {
              kind: kind("NEW_IN_THREAD"),
              warning: true,
              address,
              text: `${address} is new in this thread. Check it before you send.`,
            }
          : {
              kind: kind("FIRST_TIME"),
              ...(also.length && { warning: true }),
              address,
              text: `You haven’t written to ${address} in this thread before.`,
            },
      ];
    }),
    ...[
      ...new Set([
        ...versions.flatMap((e) => hostsIn(e.body)),
        ...d.wrote.hosts,
      ]),
    ]
      .filter((h) => !known.includes(h))
      .map((host) => ({
        kind: kind("LINK"),
        warning: true,
        host,
        text: `Founder added a link to ${host}. Check it before you send.`,
      })),
    ...(also.length
      ? [
          {
            kind: kind("OTHER_READS"),
            warning: true,
            text: `Founder also read ${also.join(" and ")} in this chat. Check that nothing from there is in here.`,
          },
        ]
      : []),
    ...(state.drafts.some(
      (x) =>
        x.threadId === d.threadId &&
        (x.maybeSent || (x !== d && x.state.kind === "SENDING")),
    )
      ? [
          {
            kind: kind("MAYBE_SENT"),
            warning: true,
            text: "An earlier version may already have been sent.",
          },
        ]
      : []),
  ];
}

function toDraft(d: StoredMailDraft, chat: MailChat): FoundryGmailDraft {
  const s = gmailSignIn(d.workspaceId, d.userId)!,
    link = (folder: string) =>
      `https://mail.google.com/mail/?${new URLSearchParams({ authuser: s.address })}#${folder}`,
    { state: at } = d,
    open = at.kind === "OPEN" || at.kind === "ASKING";
  return {
    id: d.id,
    threadId: d.threadId,
    turnId: d.turnId,
    status: `FOUNDRY_GMAIL_DRAFT_STATUS_${at.kind}`,
    revision: d.revision,
    email: d.email,
    ...(d.answers && { reply: true }),
    ...(d.below && { below: d.below }),
    ...(d.why && { why: d.why }),
    ...(d.before && { before: d.before }),
    ...(open && {
      people: (d.answers?.people ?? []).map(({ address, name }) => ({
        address,
        name,
      })),
      lines: linesOf(d, s.address, chat),
    }),
    ...(at.kind === "ASKING" && { question: at.question }),
    ...(at.kind === "OPEN" &&
      at.refusal && {
        refusal: `FOUNDRY_GMAIL_DRAFT_REFUSAL_${at.refusal}` as const,
      }),
    ...((d.copies || (at.kind !== "SENT" && !!d.google)) && { copies: true }),
    address: s.address,
    sending: !gmailSendOffered(d.workspaceId)
      ? "FOUNDRY_GMAIL_SENDING_OFF"
      : s.ended
        ? "FOUNDRY_GMAIL_SENDING_NEEDS_SIGN_IN"
        : s.sends
          ? "FOUNDRY_GMAIL_SENDING_READY"
          : "FOUNDRY_GMAIL_SENDING_NEEDS_PERMISSION",
    draftsUrl: link("drafts"),
    sentUrl: link("sent"),
    ...(at.kind === "SENT" && at.threadUrl && { threadUrl: at.threadUrl }),
    updatedAt: new Date(
      // One being sent says since when: two minutes on the page's clock are
      // `gmailCheckMs` here.
      at.kind === "SENDING" ? at.at - (SETTLES_MS - checkMs()) : d.updatedAt,
    ).toISOString(),
  };
}

// --------------------------------------------------------------- the routes

const BASE =
  "/v1/workspaces/{workspaceId}/foundry/agent/gmail-drafts/{id}" as const;

/** The caller's draft, and the chat it was drafted in, or why not. */
function draftOf(
  req: Parameters<MockRoute["handle"]>[0],
): { d: StoredMailDraft; chat: MailChat } | MockReply {
  const ws = req.params.workspaceId!,
    userId = req.principal.user.id,
    m = membership(ws, userId);
  if (isReply(m)) return m;
  // Their own agent's calls are theirs by name alone.
  if (req.principal.sessionId === "agent")
    return fail(
      "PERMISSION_DENIED",
      "an email Founder drafted is its person's alone, on Foundry's site",
    );
  const d = state.drafts.find(
      (x) =>
        x.id === req.params.id && x.workspaceId === ws && x.userId === userId,
    ),
    chat = d && mailChat(ws, userId, d.threadId, req.grantee);
  if (
    !d ||
    !chat ||
    gmailExpired(d.updatedAt) ||
    gmailSignIn(ws, userId)?.id !== d.signInId
  )
    return fail("NOT_FOUND", "email draft not found");
  if (d.state.kind === "SENDING" && Date.now() - d.state.at >= checkMs()) {
    if (d.state.left) gone(d);
    else d.state = { kind: "OPEN", refusal: "AWAY" };
  }
  return { d, chat };
}

export const gmailDraftRoutes: MockRoute[] = [
  {
    method: "GET",
    path: BASE,
    handle: (req) => {
      const at = draftOf(req);
      return "status" in at ? at : ok({ draft: toDraft(at.d, at.chat) });
    },
  },
  {
    method: "POST",
    path: `${BASE}:close`,
    handle: (req) => {
      const at = draftOf(req);
      if ("status" in at) return at;
      const { d, chat } = at,
        { revision, email } = (req.body ||
          {}) as Partial<CloseFoundryGmailDraftRequest>;
      if (isOpen(d)) {
        if (email && revision !== d.revision)
          return stale(d.workspaceId, "press Done");
        if (email) took(d, emailOf(d, email));
        Object.assign(d, {
          state: { kind: "DONE" },
          maybeSent: false,
          copies: d.copies || !!d.google,
          google: "",
          below: "",
          updatedAt: Date.now(),
        } satisfies Partial<StoredMailDraft>);
      }
      return ok({ draft: toDraft(d, chat) });
    },
  },
  {
    method: "POST",
    path: `${BASE}:send`,
    handle: (req) => {
      const at = draftOf(req);
      if ("status" in at) return at;
      const { d, chat } = at,
        ws = d.workspaceId,
        body = (req.body || {}) as Partial<
          SendFoundryGmailDraftRequest & {
            email: FoundryGmailEmail;
            answer: { questionId: string; value: string };
          }
        >,
        shown = () => ok({ draft: toDraft(d, chat) });
      if (!body.email === !body.answer)
        return fail("INVALID_ARGUMENT", "email or answer, one of them");
      // Pressed twice, or finished with: as it stands.
      if (!isOpen(d)) return shown();
      const signIn = gmailSignIn(ws, d.userId)!;
      if (!gmailSendOffered(ws))
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_SEND_DISABLED",
          "Foundry doesn't send email in this workspace",
        );
      if (signIn.ended)
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_NEEDS_SIGN_IN",
          "Google ended your sign-in: sign in again",
        );
      if (!signIn.sends)
        return foundryPrecondition(
          ws,
          "FOUNDRY_GMAIL_NEEDS_SENDING",
          "Google hasn't been asked to let Foundry send your email",
        );
      if (body.revision !== d.revision) return stale(ws);
      let allowed: Tool | undefined;
      if (body.answer) {
        const { questionId, value } = body.answer,
          asked = d.state.kind === "ASKING" ? d.state : undefined;
        if (!asked || asked.question.id !== questionId)
          return foundryPrecondition(
            ws,
            "FOUNDRY_GMAIL_QUESTION_CLOSED",
            "Google's question is closed: press Send again",
          );
        if (!asked.question.choices!.some((c) => c.value === value))
          return fail(
            "INVALID_ARGUMENT",
            "Google's question is answered with one of the values it offers",
          );
        if (value === "DENY_ONCE") {
          d.state = { kind: "OPEN", refusal: "DENIED" };
          return shown();
        }
        if (value === "ALLOW_TOOL_ALWAYS")
          gmailAllowed.add(`${signIn.address} ${asked.tool}`);
        if (value === "ALLOW_AUDIENCE_ALWAYS")
          gmailAllowed.add(audience(signIn.address, d));
        allowed = asked.tool;
      } else {
        if (d.answers && (body.email!.subject ?? "") !== d.email.subject)
          return fail("INVALID_ARGUMENT", "a reply keeps its thread's subject");
        const email = emailOf(d, body.email),
          all = lower(recipients(email)),
          cleaned: Email = {
            to: email.to.map(clean),
            cc: email.cc.map(clean),
            subject: clean(email.subject),
            body: clean(email.body),
          };
        if (!same(email, cleaned))
          return ok({
            draft: {
              ...toDraft(d, chat),
              email: cleaned,
              refusal: "FOUNDRY_GMAIL_DRAFT_REFUSAL_CLEANED",
            } satisfies FoundryGmailDraft,
          });
        if (
          !email.to.length ||
          !email.body.trim() ||
          all.length > 25 ||
          [...email.body].length > 10_000 ||
          [...email.subject].length > 200 ||
          !all.every(isAddress) ||
          new Set(all).size !== all.length
        )
          return fail(
            "INVALID_ARGUMENT",
            "an email needs a body and someone in To, at most 25 plain addresses, each once",
          );
        took(d, email);
      }
      recordChange(ws, d.userId, {
        action: "gmail_send_pressed",
        resourceType: "gmail_account",
        resourceId: d.signInId,
      });
      carryOn(d, signIn.address, allowed);
      return shown();
    },
  },
];
