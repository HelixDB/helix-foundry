import type { FoundryAgentTurn } from "../../../shared/wfe";
import { isRecord } from "../../../shared/json";
import { isLiveTurn, type AgentStep } from "./model";

// Google's own questions before Founder reads some of a person's Gmail
// (backend agent/mail_approval.go), as pure functions: what they ask, read
// without trust, what each answer allows, how a turn's questions stand, and
// which of Founder's words wait while Google's do.

/** One of Google's questions, about one call: its words are untrusted. */
export type GmailAsk = {
  id: string;
  tool: "search_threads" | "get_thread";
  // Markdown, and plain text.
  message: string;
  title: string;
  choices: { value: string; label: string }[];
};

/** The choice that refuses, on every question. */
export const DENY = "DENY_ONCE";

/**
 * Google's questions of a turn, read without trust: undefined when any can't
 * be shown whole (a call that isn't a read of mail, no words, a choice
 * without a value or a label or given twice, or no way to refuse or to
 * allow), so no question is answered half seen. None for a closed one.
 *
 * @example
 * readGmailAsks([]); // []
 * readGmailAsks([{ id: "t1", tool: "send_email" }]); // undefined
 */
export function readGmailAsks(asks: unknown): GmailAsk[] | undefined {
  if (asks === undefined || asks === null) return [];
  if (!Array.isArray(asks)) return undefined;
  const text = (x: unknown) => (typeof x === "string" ? x : "");
  const out = asks.map((a): GmailAsk | undefined => {
    if (!isRecord(a) || !Array.isArray(a.choices)) return undefined;
    const choices = a.choices.map((c) => ({
        value: isRecord(c) ? text(c.value) : "",
        label: isRecord(c) ? text(c.label).trim() : "",
      })),
      values = new Set(choices.map((c) => c.value)),
      id = text(a.id),
      message = text(a.message),
      title = text(a.title);
    return id &&
      (a.tool === "search_threads" || a.tool === "get_thread") &&
      (message.trim() || title.trim()) &&
      choices.length > 1 &&
      choices.every((c) => c.value && c.label) &&
      values.size === choices.length &&
      values.has(DENY)
      ? { id, tool: a.tool, message, title, choices }
      : undefined;
  });
  return out.every((a) => !!a) &&
    new Set(out.map((a) => a.id)).size === out.length
    ? out
    : undefined;
}

/** What Founder wants to do, in Foundry's words: never Google's. */
export const ASK_TOOL: Record<GmailAsk["tool"], string> = {
  search_threads: "Search your email",
  get_thread: "Open an email thread",
};

const REMOVE =
  "Remove it in Google Workspace Studio › Settings › Permissions › Non-Google. Your admin may have turned that page off.";

/**
 * What choosing `value` allows beyond this one read, and how to take it
 * back; undefined for a choice that allows no more.
 *
 * @example
 * approvalCovers("get_thread", "ALLOW_ONCE"); // undefined
 */
export function approvalCovers(
  tool: GmailAsk["tool"],
  value: string,
): string | undefined {
  switch (value) {
    case "ALLOW_TOOL_ALWAYS":
      return `Founder can then ${
        tool === "search_threads"
          ? "search all your email, outside mail included,"
          : "open any email from outside your company"
      } without asking: in every chat, in every Foundry workspace that uses this Gmail account, for up to 90 days, even if you disconnect Gmail here. ${REMOVE}`;
    case "ALLOW_RESOURCE_ALWAYS":
      return `Founder can then read these emails again without asking, for up to 90 days. ${REMOVE}`;
    case "ALLOW_OWNER_ALWAYS":
      return `Founder can then do this with anything from the same owners without asking, for up to 90 days. ${REMOVE}`;
    case "ALLOW_AUDIENCE_ALWAYS":
      return `Google will remember this for the same people, for up to 90 days. ${REMOVE}`;
    default:
      return undefined;
  }
}

/**
 * How the questions a turn asked its person stand: `open` (answered here:
 * the thread's newest turn, done, and, for Google's, with questions still to
 * answer), `answered` by a later turn, or `passed` (the conversation went
 * on, or Google's ran out).
 */
export type AskedState = "no" | "open" | "answered" | "passed";

/**
 * How the `i`th turn's questions stand, among the turns the conversation
 * shows (conversationTurns).
 *
 * @example
 * askedState([{ id: "t1", status: "done", asked: { gmail: {} } }], 0); // "passed"
 * askedState([{ id: "t1", status: "done", asked: { gmail: { asks: [{ id: "c" }] } } }], 0); // "open"
 */
export function askedState(
  turns: readonly FoundryAgentTurn[],
  i: number,
): AskedState {
  const t = turns[i];
  if (!t?.asked) return "no";
  if (
    i === turns.length - 1 &&
    t.status === "done" &&
    (!t.asked.gmail || !!t.asked.gmail.asks?.length)
  )
    return "open";
  return turns.some((x) => x.answers?.turnId === t.id) ? "answered" : "passed";
}

/**
 * The turns whose words of Founder's don't show: while Google's question is
 * open, or an answer to one is being gone on from, every turn that answers
 * the same message. An email Founder read could have it write which choice
 * to make, right above the choices. Read from the thread alone, so a reload
 * shows the same; the words are back once the message is answered, or the
 * question closed. `asking` are the turns whose email, which Founder drafted,
 * Google asks about: the same goes for them and what they go on from.
 *
 * @example
 * concealedTurns([{ id: "t1", status: "done", asked: { gmail: { asks: [{ id: "c" }] } } }]); // Set { "t1" }
 */
export function concealedTurns(
  turns: readonly FoundryAgentTurn[],
  asking: ReadonlySet<string> = new Set(),
): ReadonlySet<string> {
  const out = new Set<string>(),
    last = turns.at(-1);
  for (let t of turns.filter((x) => asking.has(x.id)))
    for (; t && !out.has(t.id); t = answeredBy(turns, t)!) out.add(t.id);
  if (!last) return out;
  if (last.asked?.gmail && askedState(turns, turns.length - 1) === "open")
    out.add(last.id);
  else if (!isLiveTurn(last)) return out;
  for (
    let asking = answeredBy(turns, last);
    asking?.asked?.gmail && !out.has(asking.id);
    asking = answeredBy(turns, asking)
  )
    out.add(asking.id);
  return out;
}
const answeredBy = (turns: readonly FoundryAgentTurn[], t: FoundryAgentTurn) =>
  t.answers ? turns.find((x) => x.id === t.answers!.turnId) : undefined;

/**
 * An answer whose send may have arrived though the page heard nothing: the
 * choices by their questions' ids, and as Google words them. Its key is the
 * send's, so the same choices sent again are the same one.
 */
export type SentAnswer = {
  key: string;
  picked: Readonly<Record<string, string>>;
  words: string;
};

/**
 * What to say once Google's question is answered, of the answers that may
 * have gone though the page heard nothing, where one that may have isn't what
 * the card holds now: an "always" the person took back must be told. Only
 * Google has the answer that went, so when several may have, each is named.
 *
 * @example
 * sentInstead([{ key: "1", picked: { c: "ALLOW_ONCE" }, words: "“Allow once”" }], { c: "DENY_ONCE" });
 * // "Your earlier answer, “Allow once”, had already been sent."
 */
export function sentInstead(
  unsure: readonly SentAnswer[],
  picked: Readonly<Record<string, string>>,
): string | undefined {
  const other = (s: SentAnswer) =>
      Object.entries(s.picked).some(([id, value]) => picked[id] !== value),
    words = [...new Set(unsure.map((s) => s.words))];
  if (!unsure.some(other)) return undefined;
  return words.length === 1
    ? `Your earlier answer, ${words[0]}, had already been sent.`
    : `One of your earlier answers had already been sent, and Foundry can’t tell which: ${words.join(", or ")}.`;
}

/** Whether a step is a read Google asked its person about first. */
export const askedFirst = (step: AgentStep) =>
  step.result?.kind === "not_run" && step.result.reason === "approval";

/**
 * Whether a step is a read of mail Google wanted its person's approval for
 * and didn't have: no failure. Whether they refused it isn't kept.
 */
export const unapproved = (step: AgentStep) =>
  step.result?.kind === "not_run" && step.result.reason === "unapproved";
