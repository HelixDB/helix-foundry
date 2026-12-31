import type { Fields, Kept } from "./gmail-drafts";

// What a person has changed on the emails Founder drafted and not sent yet:
// in their tab alone (sessionStorage, so a reload or a trip to Google keeps
// it), until it goes with a Send or a message, or its chat does. One person's
// at a time: another never sees them, and their first edit drops them. And
// which draft Steer is about, for the composer, which no reload keeps. Its
// hooks are gmail-draft-api.ts's: signing out (api.ts) clears it, and the
// server reads api.ts too, so it imports nothing.

const KEY = "foundry.gmail.drafts.v1";

type Entry = Kept & { workspaceId: string; threadId: string };
type Held = { userId: string; drafts: Readonly<Record<string, Entry>> };

const listeners = new Set<() => void>();
/** Calls `fn` at each change of what is kept or steered, until its answer is called. */
export const subscribeEdits = (fn: () => void) => {
  listeners.add(fn);
  return () => void listeners.delete(fn);
};
const changed = () => listeners.forEach((fn) => fn());

let held: Held | undefined;

const isText = (x: unknown): x is string => typeof x === "string";
const record = (x: unknown) => (x && typeof x === "object" ? x : {}) as object;
function readFields(x: unknown): Fields | undefined {
  const { to, cc, subject, body } = record(x) as Partial<Fields>;
  return isText(to) && isText(cc) && isText(subject) && isText(body)
    ? { to, cc, subject, body }
    : undefined;
}
function readEntry(x: unknown): Entry | undefined {
  const e = record(x) as Partial<Entry>,
    fields = readFields(e.fields),
    mine = readFields(e.mine);
  return fields &&
    Number.isSafeInteger(e.revision) &&
    isText(e.workspaceId) &&
    isText(e.threadId)
    ? {
        revision: e.revision!,
        workspaceId: e.workspaceId,
        threadId: e.threadId,
        fields,
        ...(mine ? { mine } : {}),
      }
    : undefined;
}

/** What the tab holds, read once, then kept in memory. */
function current(): Held {
  if (held) return held;
  let stored: Partial<Held> = {};
  try {
    stored = record(JSON.parse(sessionStorage.getItem(KEY) || "null"));
  } catch {
    // Storage blocked, or something else's: nothing was kept.
  }
  return (held = {
    userId: isText(stored.userId) ? stored.userId : "",
    drafts: Object.fromEntries(
      Object.entries(record(stored.drafts)).flatMap(([id, x]) => {
        const e = readEntry(x);
        return e ? [[id, e]] : [];
      }),
    ),
  });
}
const of = (userId: string): Held["drafts"] =>
  current().userId === userId ? current().drafts : NONE;
const NONE: Held["drafts"] = {};

function write(next: Held) {
  held = next;
  try {
    if (Object.keys(next.drafts).length)
      sessionStorage.setItem(KEY, JSON.stringify(next));
    else sessionStorage.removeItem(KEY);
  } catch {
    // Storage full or blocked: this page still has it.
  }
  changed();
}

/** The person's unsent edit of a draft. */
export const keptEdit = (userId: string, id: string): Kept | undefined =>
  of(userId)[id];

/** Every unsent edit of a chat's drafts, by the draft's id. */
export const keptIn = (userId: string, threadId: string): [string, Kept][] =>
  Object.entries(of(userId)).filter(([, e]) => e.threadId === threadId);

/** Each draft of a workspace with an unsent edit, and its chat. */
export const keptOf = (
  userId: string,
  workspaceId: string,
): { id: string; threadId: string }[] =>
  Object.entries(of(userId)).flatMap(([id, e]) =>
    e.workspaceId === workspaceId ? [{ id, threadId: e.threadId }] : [],
  );

/** Keeps the person's edit of a draft, in place of any before. */
export function keepEdit(
  userId: string,
  id: string,
  at: { workspaceId: string; threadId: string },
  edit: Kept,
) {
  write({ userId, drafts: { ...of(userId), [id]: { ...edit, ...at } } });
}

/** Drops the edits of the drafts, chat or workspace named; all without one. */
export function forgetEdits(
  which: {
    ids?: readonly string[];
    threadId?: string;
    workspaceId?: string;
  } = {},
) {
  const { userId, drafts } = current();
  const kept = Object.entries(drafts).filter(
    ([id, e]) =>
      (which.ids && !which.ids.includes(id)) ||
      (which.threadId && e.threadId !== which.threadId) ||
      (which.workspaceId && e.workspaceId !== which.workspaceId),
  );
  if (kept.length !== Object.keys(drafts).length)
    write({ userId, drafts: Object.fromEntries(kept) });
}

/** The draft a message is to be about, once its person pressed Steer. */
export type Steer = { threadId: string; draftId: string; placeholder: string };
let steering: Steer | undefined;

/** Points the chat's composer at a draft, or, without one, at none. */
export function steer(at: Steer | undefined) {
  steering = at;
  changed();
}

/** What the chat's composer is steering, if anything. */
export const steeredIn = (threadId: string): Steer | undefined =>
  steering?.threadId === threadId ? steering : undefined;
