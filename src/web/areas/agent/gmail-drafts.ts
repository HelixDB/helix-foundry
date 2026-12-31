import {
  isGmailFolderLink,
  isGmailThreadLink,
} from "../../../shared/gmail-link";
import type {
  FoundryGmailDraft,
  FoundryGmailDraftRefusal,
  FoundryGmailEmail,
} from "../../../shared/wfe";
import { ApiError } from "../../api";
import { DENY } from "./gmail-asks";

// An email Founder drafted for its person (backend gmail/gmaildraft), as pure
// functions: the draft read without trust, its fields as they are typed and
// whether they can go, and what its card says: its title, what to check, what
// Founder changed, why nothing was sent, and Google's question.

/** An email whole: what the card shows, and what a Send carries. */
export type Email = Required<FoundryGmailEmail>;
/** An email as its card's fields hold it: To and Cc as they are typed. */
export type Fields = Record<"to" | "cc" | "subject" | "body", string>;

/** Why the last Send sent nothing, in a word: the page's words, and analytics'. */
export type Refusal =
  | "denied"
  | "blocked"
  | "limit"
  | "refused"
  | "away"
  | "below"
  | "large"
  | "differs"
  | "sender"
  | "gone"
  | "signed_out"
  | "approval"
  | "cleaned";
/** Why a Send didn't go: Google's or Foundry's word, or that it never got there. */
export type MailNotSent =
  | Refusal
  | "needs_permission"
  | "needs_sign_in"
  | "off"
  | "changed"
  | "question_closed"
  | "error";

/** What Google asks before it lets a Send go on; its words are untrusted. */
export type MailQuestion = {
  id: string;
  // It asks of the email's copy in their drafts, not of sending it.
  saving: boolean;
  message: string;
  title: string;
  // Empty when any couldn't be read, so none is answered half seen.
  choices: { value: string; label: string }[];
};

export type MailLine = {
  text: string;
  warning: boolean;
  about:
    | { kind: "email" }
    // An earlier version of it may have been sent.
    | { kind: "maybe_sent" }
    | { kind: "address"; address: string }
    | { kind: "host"; host: string };
};

/** A draft as its card shows it. */
export type MailDraft = {
  id: string;
  threadId: string;
  // The turn that shows its card.
  turnId: string;
  revision: number;
  reply: boolean;
  email: Email;
  // Text Gmail puts under the body, which goes too.
  below: string;
  why: string;
  // The version its person had, while Founder has changed it since.
  before?: Email;
  // Who is in the thread a reply answers, by address in lower case.
  people: ReadonlyMap<string, string>;
  lines: readonly MailLine[];
  copies: boolean;
  // The address it is sent from.
  address: string;
  sending: "ready" | "needs_permission" | "needs_sign_in" | "off";
  draftsUrl?: string;
  sentUrl?: string;
  updatedAt: number;
  state:
    | { kind: "open"; refusal?: Refusal }
    | { kind: "asking"; question: MailQuestion }
    | { kind: "sending" }
    | { kind: "sent"; threadUrl?: string }
    | { kind: "done" };
};

const REFUSALS: Record<FoundryGmailDraftRefusal, Refusal | undefined> = {
  FOUNDRY_GMAIL_DRAFT_REFUSAL_UNSPECIFIED: undefined,
  FOUNDRY_GMAIL_DRAFT_REFUSAL_DENIED: "denied",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_BLOCKED: "blocked",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_LIMIT: "limit",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_REFUSED: "refused",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_AWAY: "away",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_BELOW: "below",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_LARGE: "large",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_DIFFERS: "differs",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_SENDER: "sender",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_GONE: "gone",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_SIGNED_OUT: "signed_out",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_APPROVAL: "approval",
  FOUNDRY_GMAIL_DRAFT_REFUSAL_CLEANED: "cleaned",
};

const text = (x: unknown) => (typeof x === "string" ? x : "");
const lines = (x: unknown) =>
  Array.isArray(x) ? x.filter((a): a is string => typeof a === "string") : [];
const emailOf = (e: FoundryGmailEmail | null | undefined): Email => ({
  to: lines(e?.to),
  cc: lines(e?.cc),
  subject: text(e?.subject),
  body: text(e?.body),
});

/**
 * The draft the WFE answers with, read without trust: undefined for one
 * without its ids, its revision or a status this build knows, which is never
 * shown as something it may not be. A link that isn't one Foundry makes is
 * left out, and a question any choice of which can't be read has none.
 *
 * @example
 * readMailDraft({ id: "gmd_1", status: "FOUNDRY_GMAIL_DRAFT_STATUS_UNSPECIFIED" }); // undefined
 */
export function readMailDraft(
  d: FoundryGmailDraft | null | undefined,
): MailDraft | undefined {
  const state = d && stateOf(d);
  if (
    !state ||
    !d.id ||
    !d.threadId ||
    !d.turnId ||
    !Number.isSafeInteger(d.revision)
  )
    return undefined;
  return {
    id: d.id,
    threadId: d.threadId,
    turnId: d.turnId,
    revision: d.revision!,
    reply: !!d.reply,
    email: emailOf(d.email),
    below: text(d.below),
    why: text(d.why).trim(),
    ...(d.before ? { before: emailOf(d.before) } : {}),
    people: new Map(
      (d.people || []).map((p) => [
        text(p.address).toLowerCase(),
        text(p.name).trim(),
      ]),
    ),
    lines: (d.lines || []).flatMap((l): MailLine[] =>
      l.text
        ? [
            {
              text: l.text,
              warning: !!l.warning,
              about: l.address
                ? { kind: "address", address: l.address }
                : l.host
                  ? { kind: "host", host: l.host }
                  : l.kind === "FOUNDRY_GMAIL_DRAFT_LINE_KIND_MAYBE_SENT"
                    ? { kind: "maybe_sent" }
                    : { kind: "email" },
            },
          ]
        : [],
    ),
    copies: !!d.copies,
    address: text(d.address),
    sending:
      d.sending === "FOUNDRY_GMAIL_SENDING_READY"
        ? "ready"
        : d.sending === "FOUNDRY_GMAIL_SENDING_NEEDS_PERMISSION"
          ? "needs_permission"
          : d.sending === "FOUNDRY_GMAIL_SENDING_NEEDS_SIGN_IN"
            ? "needs_sign_in"
            : "off",
    ...(isGmailFolderLink(text(d.draftsUrl), "drafts")
      ? { draftsUrl: d.draftsUrl }
      : {}),
    ...(isGmailFolderLink(text(d.sentUrl), "sent")
      ? { sentUrl: d.sentUrl }
      : {}),
    updatedAt: Date.parse(d.updatedAt || "") || 0,
    state,
  };
}

function stateOf(d: FoundryGmailDraft): MailDraft["state"] | undefined {
  switch (d.status) {
    case "FOUNDRY_GMAIL_DRAFT_STATUS_OPEN": {
      const refusal = d.refusal && REFUSALS[d.refusal];
      return { kind: "open", ...(refusal ? { refusal } : {}) };
    }
    case "FOUNDRY_GMAIL_DRAFT_STATUS_ASKING": {
      const q = d.question,
        choices = (q?.choices || []).map((c) => ({
          value: text(c.value),
          label: text(c.label).trim(),
        })),
        values = new Set(choices.map((c) => c.value));
      return {
        kind: "asking",
        question: {
          id: text(q?.id),
          saving: q?.tool !== "send_message",
          message: text(q?.message),
          title: text(q?.title),
          choices:
            q?.id &&
            (text(q.message).trim() || text(q.title).trim()) &&
            choices.length > 1 &&
            choices.every((c) => c.value && c.label) &&
            values.size === choices.length &&
            values.has(DENY)
              ? choices
              : [],
        },
      };
    }
    case "FOUNDRY_GMAIL_DRAFT_STATUS_SENDING":
      return { kind: "sending" };
    case "FOUNDRY_GMAIL_DRAFT_STATUS_SENT":
      return {
        kind: "sent",
        ...(isGmailThreadLink(text(d.threadUrl))
          ? { threadUrl: d.threadUrl }
          : {}),
      };
    case "FOUNDRY_GMAIL_DRAFT_STATUS_DONE":
      return { kind: "done" };
    default:
      return undefined;
  }
}

// ---------------------------------------------------------------- the fields

/**
 * An email as its fields hold it.
 *
 * @example
 * fieldsOf({ to: ["a@example.com", "b@example.com"], cc: [], subject: "Hi", body: "Hello" }).to; // "a@example.com, b@example.com"
 */
export const fieldsOf = (e: Email): Fields => ({
  to: e.to.join(", "),
  cc: e.cc.join(", "),
  subject: e.subject,
  body: e.body,
});

/**
 * The addresses a To or Cc field holds, by commas, semicolons or lines, a
 * name beside one left out ("Maya Chen <maya@example.com>"). What isn't an
 * address stays as it was typed.
 *
 * @example
 * addressesIn('"Chen, Maya" <maya@example.com>; ada@example.com, sam'); // ["maya@example.com", "ada@example.com", "sam"]
 */
export const addressesIn = (typed: string): string[] =>
  (typed.match(/(?:"[^"]*"|<[^>]*>|[^,;\n"<]|["<])+/g) || []).flatMap(
    (part) => {
      const one = (/<([^<>]*)>\s*$/.exec(part)?.[1] ?? part).trim();
      return one ? [one] : [];
    },
  );

/**
 * The email the fields hold: a reply keeps its thread's subject, which its
 * card doesn't offer.
 */
export const emailIn = (d: MailDraft, f: Fields): Email => ({
  to: addressesIn(f.to),
  cc: addressesIn(f.cc),
  subject: d.reply ? d.email.subject : f.subject,
  body: f.body,
});

const ATOM = "[A-Za-z0-9!#$%&'*+/=?^_`{|}~-]+",
  // As the backend's (gmaildraft.IsAddress): ASCII, under a named domain.
  ADDRESS = new RegExp(
    `^${ATOM}(\\.${ATOM})*@([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\\.)+([A-Za-z]{2,63}|xn--[A-Za-z0-9-]{1,59})$`,
  );

/**
 * Whether a Send may go to it.
 *
 * @example
 * isAddress("maya.chen@example.com"); // true
 * isAddress("maya@localhost"); // false
 */
export const isAddress = (a: string) =>
  a.length <= 254 && a.indexOf("@") <= 64 && ADDRESS.test(a);

/** The backend's caps (gmaildraft): recipients in all, and characters. */
export const MAX_RECIPIENTS = 25,
  MAX_SUBJECT = 200,
  MAX_BODY = 10_000;

/**
 * Why the email can't go yet; undefined when it can. `shown` is what the card
 * says over its buttons: a field left empty is plain to see, so only its
 * Send says that.
 *
 * @example
 * unsendable({ to: ["maya"], cc: [], subject: "", body: "Hi" }); // { why: "“maya” isn’t an email address.", shown: true }
 * unsendable({ to: [], cc: [], subject: "", body: "Hi" }); // { why: "Add who it goes to.", shown: false }
 */
export function unsendable(
  e: Email,
): { why: string; shown: boolean } | undefined {
  const all = [...e.to, ...e.cc],
    wrong = all.find((a) => !isAddress(a)),
    twice = all.find((a, i) =>
      all.slice(0, i).some((b) => b.toLowerCase() === a.toLowerCase()),
    );
  const why = wrong
    ? `“${wrong}” isn’t an email address.`
    : twice
      ? `${twice} is there twice.`
      : all.length > MAX_RECIPIENTS
        ? `An email goes to at most ${MAX_RECIPIENTS} people from here.`
        : [...e.subject].length > MAX_SUBJECT
          ? `The subject is over ${MAX_SUBJECT} characters.`
          : [...e.body].length > MAX_BODY
            ? `The email is over ${MAX_BODY.toLocaleString("en-US")} characters.`
            : "";
  if (why) return { why, shown: true };
  return !e.to.length
    ? { why: "Add who it goes to.", shown: false }
    : !e.body.trim()
      ? { why: "Write the email first.", shown: false }
      : undefined;
}

/**
 * What a person has changed on a card and not sent, kept in their tab: made
 * on `revision` of the draft. Once Founder changes the draft it is the
 * person's version, which Undo brings back; an edit of the newer one keeps
 * it as `mine`.
 */
export type Kept = { revision: number; fields: Fields; mine?: Fields };

/**
 * Google's question as the card may ask it: of the email it was sent as,
 * which is the one a yes sends. While the person's edits since differ from
 * that, the card holds theirs in its place, to be sent anew.
 *
 * @example
 * // An unsent edit of the revision Google asks about:
 * askedOf(asking, { revision: asking.revision, fields: edited }); // null
 */
export function askedOf(
  d: MailDraft,
  kept: Kept | undefined,
): MailQuestion | null {
  if (d.state.kind !== "asking") return null;
  const now = emailIn(d, heldBy(d, kept).fields);
  return JSON.stringify(now) === JSON.stringify(emailIn(d, fieldsOf(d.email)))
    ? d.state.question
    : null;
}

/** What the card holds: its fields, whether edited, and the person's own version if Founder changed it. */
export function heldBy(
  d: MailDraft,
  kept: Kept | undefined,
): { fields: Fields; edited: boolean; mine?: Fields } {
  const before = d.before && fieldsOf(d.before);
  if (kept?.revision === d.revision)
    return { fields: kept.fields, edited: true, mine: kept.mine ?? before };
  return {
    fields: fieldsOf(d.email),
    edited: false,
    mine: kept?.fields ?? before,
  };
}

// ----------------------------------------------------------------- the words

const lower = (all: readonly string[]) => all.map((a) => a.toLowerCase());

/**
 * What to check about the email as its card holds it: the recipients, under
 * To, and the email itself, under the body. One about an address or a link
 * goes with it, and while Gmail's quote of the email a reply answers goes
 * too, each recipient who isn't in the thread is said to get that.
 */
export function mailLines(
  d: MailDraft,
  e: Email,
): Record<"recipients" | "email", MailLine[]> {
  const to = [...new Set(lower([...e.to, ...e.cc]))];
  return {
    recipients: to.flatMap((a) => [
      ...d.lines.filter(
        ({ about }) =>
          about.kind === "address" && about.address.toLowerCase() === a,
      ),
      ...(d.reply &&
      d.below.trim() &&
      isAddress(a) &&
      !d.people.has(a) &&
      a !== d.address.toLowerCase()
        ? [
            {
              text: `${a} would also get the email you answer, shown below.`,
              warning: true,
              about: { kind: "address" as const, address: a },
            },
          ]
        : []),
    ]),
    email: d.lines.filter(
      ({ about }) =>
        about.kind === "email" ||
        about.kind === "maybe_sent" ||
        (about.kind === "host" && holdsHost(e.body, about.host)),
    ),
  };
}

/**
 * Whether a body still links to `host`, which is in ASCII: a warning is
 * dropped only when it surely doesn't, so an address in other letters counts
 * while the body holds any.
 *
 * @example
 * holdsHost("Pay at https://Acme-Billing.co/x", "acme-billing.co"); // true
 * holdsHost("Pay at \u0430cme.com", "xn--cme-7cd.com"); // true
 */
export function holdsHost(body: string, host: string): boolean {
  const said = body
    .normalize("NFKC")
    .replace(/\u3002/g, ".")
    .toLowerCase();
  return (
    said.includes(host.toLowerCase()) ||
    (host.includes("xn--") && /[^\p{ASCII}]/u.test(said))
  );
}

/**
 * What the card is of: "Reply to Maya about “CFO summary”", from the thread's
 * own facts. A recipient the card warns about, or whose name isn't known, goes
 * by address, since anyone can sign with any name.
 */
export function mailTitle(d: MailDraft, e: Email): string {
  const to = e.to[0] ?? "",
    warned = mailLines(d, e).recipients.some(
      (l) =>
        l.warning &&
        l.about.kind === "address" &&
        l.about.address.toLowerCase() === to.toLowerCase(),
    ),
    name = d.people.get(to.toLowerCase()) ?? "",
    who = warned || !name ? to : firstName(name) || to;
  if (!d.reply) return warned && to ? `New email to ${to}` : "New email";
  const about = d.email.subject
    .replace(/^(?:\s*(?:re|fwd?)\s*:)+/i, "")
    .replace(/\s+/g, " ")
    .trim();
  return `Reply${who ? ` to ${who}` : ""}${about ? ` about “${about}”` : ""}`;
}

/**
 * The name to call someone by: the first word of one written first name
 * first, else the whole.
 *
 * @example
 * firstName("Maya Chen"); // "Maya"
 * firstName("Chen, Maya"); // "Chen, Maya"
 * firstName("maya@example.com"); // ""
 */
export const firstName = (name: string): string =>
  name.includes("@")
    ? ""
    : name.includes(",")
      ? name
      : (name.trim().split(/\s+/)[0] ?? "");

/**
 * What Founder changed of the version its person had, while their card shows
 * it as Founder left it: who it goes to, in full, and the words.
 *
 * @example
 * const e = { to: ["a@example.com"], cc: [], subject: "", body: "Hi" };
 * founderChanged(e, { ...e, cc: ["b@example.com"] }); // { people: "Founder added b@example.com.", text: false }
 */
export function founderChanged(
  mine: Email,
  now: Email,
): { people: string; text: boolean } {
  const was = [...mine.to, ...mine.cc],
    is = [...now.to, ...now.cc],
    less = (all: string[], than: string[]) =>
      all.filter((a) => !lower(than).includes(a.toLowerCase())),
    added = less(is, was),
    removed = less(was, is),
    said = [
      added.length ? `added ${added.join(", ")}` : "",
      removed.length ? `removed ${removed.join(", ")}` : "",
    ].filter(Boolean);
  return {
    people: said.length
      ? `Founder ${said.join(" and ")}.`
      : lower(mine.to).join() !== lower(now.to).join()
        ? "Founder changed who is in To and in Cc."
        : "",
    text: mine.body !== now.body || mine.subject !== now.subject,
  };
}

/**
 * What Founder left for the person to fill in, in square brackets, each once.
 *
 * @example
 * placeholders("See you on [date] at [time]. [date]?"); // ["[date]", "[time]"]
 * placeholders("As in note [1]."); // []
 */
export const placeholders = (body: string): string[] => [
  ...new Set(body.match(/\[(?=[^\]]*\p{L})[^[\]\n]{1,60}\]/gu) || []),
];

/** "[date]", "[date] and [time]", "[date], [time] and 2 more". */
export const someOf = (all: readonly string[]): string =>
  all.length > 3
    ? `${all.slice(0, 2).join(", ")} and ${all.length - 2} more`
    : all.length > 1
      ? `${all.slice(0, -1).join(", ")} and ${all.at(-1)}`
      : (all[0] ?? "");

/** Why nothing was sent, in Foundry's words: only `gone` may have been. */
export const REFUSAL_TEXT: Record<Refusal, string> = {
  denied: "You told Google not to allow it. Nothing was sent.",
  blocked:
    "Your Google admin doesn’t let Foundry send email. Nothing was sent.",
  limit:
    "Google isn’t taking more email from you or Foundry right now. Try again later. Nothing was sent.",
  refused: "Google refused this email. Check the addresses. Nothing was sent.",
  away: "Google couldn’t be reached. Try again. Nothing was sent.",
  below:
    "Gmail adds the text below. Read it and press Send again. Nothing was sent.",
  large:
    "Reply to this one in Gmail: it is too long to send from here. Nothing was sent.",
  differs:
    "The copy in your Gmail drafts was changed there. Press Send again to send this one. Nothing was sent.",
  sender:
    "Gmail would send this from another of your addresses. Make the one you connected your default in Gmail, then press Send again. Nothing was sent.",
  gone: "The copy in your Gmail drafts is gone: it was sent, or you deleted it. Check your Sent mail before you press Send again, which sends a new one.",
  signed_out: "Google ended your sign-in. Sign in again. Nothing was sent.",
  approval: "Google still wants approval. Nothing was sent.",
  cleaned:
    "Foundry removed hidden characters. Check it and press Send again. Nothing was sent.",
};

/**
 * What an "always" choice allows beyond this email; undefined for a choice
 * that allows no more, and one Foundry can't explain.
 */
export function sendingCovers(
  q: Pick<MailQuestion, "saving">,
  value: string,
): string | undefined {
  switch (value) {
    case "ALLOW_AUDIENCE_ALWAYS":
      return "Google won’t ask when you send to these same people from Foundry, for up to 90 days.";
    case "ALLOW_TOOL_ALWAYS":
      return q.saving
        ? "Google won’t ask when Foundry saves a draft in your Gmail, for up to 90 days."
        : "Google won’t ask about any email you send from Foundry, to anyone, for up to 90 days.";
    default:
      return undefined;
  }
}

/** Google's choice that allows this one email, and no more. */
export const ALLOW_ONCE = "ALLOW_ONCE";

const REASONS: Record<string, MailNotSent> = {
  FOUNDRY_GMAIL_DRAFT_CHANGED: "changed",
  FOUNDRY_GMAIL_QUESTION_CLOSED: "question_closed",
  FOUNDRY_GMAIL_NEEDS_SENDING: "needs_permission",
  FOUNDRY_GMAIL_NEEDS_SIGN_IN: "needs_sign_in",
  FOUNDRY_GMAIL_SEND_DISABLED: "off",
  FOUNDRY_GMAIL_DISABLED: "off",
  FOUNDRY_AGENT_DISABLED: "off",
};

/**
 * Why a Send was refused before anything of it was done (its ErrorInfo), in
 * a word; "error" for a failure that says no more, after which the draft is
 * read again, never sent again.
 *
 * @example
 * sendFailure(new ApiError("read it again", 400, 9, [{ reason: "FOUNDRY_GMAIL_DRAFT_CHANGED" }])); // "changed"
 * sendFailure(new TypeError("Failed to fetch")); // "error"
 */
export function sendFailure(error: unknown): MailNotSent {
  if (error instanceof ApiError)
    for (const d of error.details ?? []) {
      const reason = (d as { reason?: unknown } | null)?.reason;
      if (typeof reason === "string" && Object.hasOwn(REASONS, reason))
        return REASONS[reason]!;
    }
  return "error";
}

/** How long a Send takes at most, twice over: from then the WFE asks Google again. */
export const SETTLES_MS = 120_000;
