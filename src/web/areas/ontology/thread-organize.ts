import type {
  FoundryAgentThread,
  FoundryAgentThreadGroup,
  FoundryThreadAutoSettle,
  ListAgentThreadsResponse,
  UpdateAgentThreadRequest,
} from "../../../shared/wfe";

// How Founder's threads are kept in the sidebar (founder-threads.tsx), as
// pure functions: Pinned (newest pin first), the person's groups (in the
// order made), the rest by recency, and Settled. A thread reads settled
// when its person settled it and nothing happened since, or when it hasn't
// worked or changed for longer than their auto-settle setting (T3 Code's
// way); pinned and working threads never do. The WFE stores the marks
// (pinnedAt, groupId, settleMark) and the setting; what settled means is
// worked out here, so a thread settles on its own with no write. Also the
// changes the sidebar and Settings › Threads make, applied to the cached
// list as the WFE applies them, so they show at once.

const HOUR = 3_600_000,
  DAY = 24 * HOUR;

/**
 * How long a thread stays idle before it settles, by setting; null never.
 * UNSPECIFIED, a setting never made, is a day.
 */
export const AUTO_SETTLE_MS: Record<FoundryThreadAutoSettle, number | null> = {
  FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED: DAY,
  FOUNDRY_THREAD_AUTO_SETTLE_OFF: null,
  FOUNDRY_THREAD_AUTO_SETTLE_HOUR: HOUR,
  FOUNDRY_THREAD_AUTO_SETTLE_DAY: DAY,
  FOUNDRY_THREAD_AUTO_SETTLE_THREE_DAYS: 3 * DAY,
  FOUNDRY_THREAD_AUTO_SETTLE_WEEK: 7 * DAY,
};

/** The choices Settings › Threads offers, in order (UNSPECIFIED reads as a day). */
export const AUTO_SETTLE_CHOICES = [
  { value: "FOUNDRY_THREAD_AUTO_SETTLE_OFF", label: "Off" },
  { value: "FOUNDRY_THREAD_AUTO_SETTLE_HOUR", label: "1 hour" },
  { value: "FOUNDRY_THREAD_AUTO_SETTLE_DAY", label: "1 day" },
  { value: "FOUNDRY_THREAD_AUTO_SETTLE_THREE_DAYS", label: "3 days" },
  { value: "FOUNDRY_THREAD_AUTO_SETTLE_WEEK", label: "1 week" },
] as const satisfies readonly {
  value: FoundryThreadAutoSettle;
  label: string;
}[];

/**
 * The setting as Settings › Threads shows it: never set, or one the page
 * doesn't know, is a day.
 *
 * @example
 * autoSettleOf(undefined); // "FOUNDRY_THREAD_AUTO_SETTLE_DAY"
 * autoSettleOf("FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED"); // "FOUNDRY_THREAD_AUTO_SETTLE_DAY"
 * autoSettleOf("FOUNDRY_THREAD_AUTO_SETTLE_WEEK"); // "FOUNDRY_THREAD_AUTO_SETTLE_WEEK"
 */
export const autoSettleOf = (
  s: FoundryThreadAutoSettle | undefined,
): (typeof AUTO_SETTLE_CHOICES)[number]["value"] =>
  AUTO_SETTLE_CHOICES.find((c) => c.value === s)?.value ??
  "FOUNDRY_THREAD_AUTO_SETTLE_DAY";

/** A time as milliseconds; NaN for none or one that isn't a time. */
const ms = (at: string | null | undefined) => (at ? Date.parse(at) : NaN);

/**
 * What decides whether a thread reads settled, from its fields: pinned and
 * working threads never settle, one marked settled with nothing since is,
 * and any other settles once idle for the setting from `since` (its last
 * activity, or a later KEPT mark; NaN when it has no time at all, which
 * never settles).
 */
type SettleClock =
  | { kind: "pinned" }
  | { kind: "live" }
  | { kind: "marked" }
  | { kind: "idle"; since: number };

function clockOf(t: FoundryAgentThread): SettleClock {
  if (t.pinnedAt) return { kind: "pinned" };
  if (t.live) return { kind: "live" };
  const last = ms(t.updatedAt || t.createdAt),
    marked = ms(t.settleMarkedAt);
  // Activity after the mark unsettles it; a mark without a time counts for
  // nothing.
  if (
    t.settleMark === "FOUNDRY_THREAD_SETTLE_SETTLED" &&
    Number.isFinite(marked) &&
    !(marked < last)
  )
    return { kind: "marked" };
  const times = [
    last,
    t.settleMark === "FOUNDRY_THREAD_SETTLE_KEPT" ? marked : NaN,
  ].filter(Number.isFinite);
  return { kind: "idle", since: times.length ? Math.max(...times) : NaN };
}

/**
 * Whether a thread reads settled at `now` (milliseconds) under the
 * person's auto-settle setting: never while pinned or working; when
 * settled by hand and unchanged since; else once idle longer than the
 * setting (Off: never), its idle clock starting at its last activity or a
 * later KEPT mark (Unsettle).
 *
 * @example
 * const now = Date.parse("2026-12-15T12:00:00Z");
 * const t = { id: "t1", updatedAt: "2026-12-13T12:00:00Z" };
 * isSettled(t, "FOUNDRY_THREAD_AUTO_SETTLE_DAY", now); // true
 * isSettled(t, "FOUNDRY_THREAD_AUTO_SETTLE_WEEK", now); // false
 * isSettled(t, "FOUNDRY_THREAD_AUTO_SETTLE_OFF", now); // false
 * isSettled({ ...t, pinnedAt: "2026-12-14T12:00:00Z" }, "FOUNDRY_THREAD_AUTO_SETTLE_HOUR", now); // false
 * isSettled({ ...t, settleMark: "FOUNDRY_THREAD_SETTLE_KEPT", settleMarkedAt: "2026-12-15T11:00:00Z" }, "FOUNDRY_THREAD_AUTO_SETTLE_DAY", now); // false
 */
export function isSettled(
  t: FoundryAgentThread,
  autoSettle: FoundryThreadAutoSettle | undefined,
  now: number,
): boolean {
  const clock = clockOf(t);
  if (clock.kind !== "idle") return clock.kind === "marked";
  const limit =
    AUTO_SETTLE_MS[autoSettle ?? "FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED"];
  return limit != null && now - clock.since > limit;
}

/** Where a thread sits in the sidebar, and where one can be put. */
export type ThreadPlace =
  | { kind: "pinned" }
  | { kind: "group"; id: string }
  | { kind: "ungrouped" }
  | { kind: "settled" };

/**
 * Where a thread sits: Pinned, else Settled, else its group, else with the
 * ungrouped (also when its group is gone).
 *
 * @example
 * const groups = [{ id: "g1", name: "Pricing" }];
 * placeOf({ id: "t1", live: true, groupId: "g1" }, groups, undefined, 0); // { kind: "group", id: "g1" }
 * placeOf({ id: "t1", live: true, groupId: "gone" }, groups, undefined, 0); // { kind: "ungrouped" }
 */
export function placeOf(
  t: FoundryAgentThread,
  groups: readonly FoundryAgentThreadGroup[],
  autoSettle: FoundryThreadAutoSettle | undefined,
  now: number,
): ThreadPlace {
  if (t.pinnedAt) return { kind: "pinned" };
  if (isSettled(t, autoSettle, now)) return { kind: "settled" };
  return t.groupId && groups.some((g) => g.id === t.groupId)
    ? { kind: "group", id: t.groupId }
    : { kind: "ungrouped" };
}

/** The sidebar's threads, as organizeThreads lays them out. */
export type OrganizedThreads<T extends FoundryAgentThread> = {
  pinned: T[];
  groups: { group: FoundryAgentThreadGroup; threads: T[] }[];
  ungrouped: T[];
  settled: T[];
};

/**
 * The threads as the sidebar lays them out: Pinned by pin (newest first),
 * every group in the order made (empty ones too, to drop threads on) with
 * its threads, the ungrouped, and Settled; all but Pinned by last activity,
 * newest first (undated last). A pinned or settled thread shows only there,
 * whatever its group.
 *
 * @example
 * const now = Date.parse("2026-12-15T12:00:00Z");
 * organizeThreads(
 *   [
 *     { id: "a", updatedAt: "2026-12-15T11:00:00Z", groupId: "g1" },
 *     { id: "b", updatedAt: "2026-12-15T10:00:00Z", pinnedAt: "2026-12-15T10:30:00Z" },
 *     { id: "c", updatedAt: "2026-12-15T11:30:00Z" },
 *     { id: "d", updatedAt: "2026-12-01T09:00:00Z", groupId: "g1" },
 *   ],
 *   [{ id: "g1", name: "Pricing" }],
 *   "FOUNDRY_THREAD_AUTO_SETTLE_DAY",
 *   now,
 * );
 * // { pinned: [b], groups: [{ group: g1, threads: [a] }], ungrouped: [c], settled: [d] }
 */
export function organizeThreads<T extends FoundryAgentThread>(
  threads: readonly T[],
  groups: readonly FoundryAgentThreadGroup[],
  autoSettle: FoundryThreadAutoSettle | undefined,
  now: number,
): OrganizedThreads<T> {
  const by = (at: (t: T) => string | null | undefined) => (a: T, b: T) =>
    (ms(at(b)) || 0) - (ms(at(a)) || 0) || a.id.localeCompare(b.id);
  const recent = by((t) => t.updatedAt || t.createdAt);
  const placed = threads.map((t) => ({
    t,
    place: placeOf(t, groups, autoSettle, now),
  }));
  const where = (kind: ThreadPlace["kind"], group?: string) =>
    placed
      .filter(
        ({ place }) =>
          place.kind === kind && (place.kind !== "group" || place.id === group),
      )
      .map(({ t }) => t);
  return {
    pinned: where("pinned").sort(by((t) => t.pinnedAt)),
    groups: groups.map((group) => ({
      group,
      threads: where("group", group.id).sort(recent),
    })),
    ungrouped: where("ungrouped").sort(recent),
    settled: where("settled").sort(recent),
  };
}

/**
 * What putting a thread in `to` (a drop, or its menu) asks the WFE to
 * change, only what changes; null when nothing would. Into Pinned pins it;
 * into a group or the ungrouped unpins it, sets its group and, when it is
 * settled, keeps it out of Settled; into Settled settles it, unpinned. A
 * working thread can't be settled.
 *
 * @example
 * const now = Date.parse("2026-12-15T12:00:00Z");
 * const t = { id: "t1", updatedAt: "2026-12-15T11:00:00Z" };
 * moveTo(t, { kind: "group", id: "g1" }, [], undefined, now); // { groupId: "g1" }
 * moveTo(t, { kind: "pinned" }, [], undefined, now); // { pinned: true }
 * moveTo(t, { kind: "settled" }, [], undefined, now); // { settle: "FOUNDRY_THREAD_SETTLE_SETTLED" }
 * moveTo(t, { kind: "ungrouped" }, [], undefined, now); // null
 */
export function moveTo(
  t: FoundryAgentThread,
  to: ThreadPlace,
  groups: readonly FoundryAgentThreadGroup[],
  autoSettle: FoundryThreadAutoSettle | undefined,
  now: number,
): UpdateAgentThreadRequest | null {
  const from = placeOf(t, groups, autoSettle, now);
  if (
    from.kind === to.kind &&
    (to.kind !== "group" || (from.kind === "group" && from.id === to.id))
  )
    return null;
  const unpin = from.kind === "pinned" ? { pinned: false } : {};
  const patch: UpdateAgentThreadRequest =
    to.kind === "pinned"
      ? { pinned: true }
      : to.kind === "settled"
        ? t.live
          ? {}
          : { ...unpin, settle: "FOUNDRY_THREAD_SETTLE_SETTLED" }
        : {
            ...unpin,
            ...((t.groupId || "") !== (to.kind === "group" ? to.id : "") && {
              groupId: to.kind === "group" ? to.id : "",
            }),
            ...(from.kind === "settled" && {
              settle: "FOUNDRY_THREAD_SETTLE_KEPT" as const,
            }),
          };
  return Object.keys(patch).length ? patch : null;
}

/**
 * A thread once the WFE makes `patch` at `at` (ISO): its settle mark set
 * (or cleared) at that time, then its pin (a new pin clears a SETTLED mark;
 * one already pinned keeps its time), then its group ("" none). Its
 * updatedAt stays: keeping threads isn't activity.
 *
 * @example
 * patchThread(
 *   { id: "t1", settleMark: "FOUNDRY_THREAD_SETTLE_SETTLED", settleMarkedAt: "2026-12-14T09:00:00Z" },
 *   { pinned: true, groupId: "g1" },
 *   "2026-12-15T12:00:00Z",
 * );
 * // { id: "t1", pinnedAt: "2026-12-15T12:00:00Z", groupId: "g1" }
 */
export function patchThread(
  t: FoundryAgentThread,
  patch: UpdateAgentThreadRequest,
  at: string,
): FoundryAgentThread {
  const {
    settleMark,
    settleMarkedAt,
    pinnedAt,
    groupId,
    ...rest
  }: FoundryAgentThread = t;
  const settle =
    patch.settle === undefined
      ? settleMark && { settleMark, settleMarkedAt }
      : patch.settle !== "FOUNDRY_THREAD_SETTLE_UNSPECIFIED" && {
          settleMark: patch.settle,
          settleMarkedAt: at,
        };
  const pinned =
    patch.pinned === undefined
      ? pinnedAt
      : patch.pinned
        ? pinnedAt || at
        : null;
  const group = patch.groupId === undefined ? groupId : patch.groupId;
  return {
    ...rest,
    ...(pinned && { pinnedAt: pinned }),
    ...(group && { groupId: group }),
    ...(settle &&
      !(
        patch.pinned && settle.settleMark === "FOUNDRY_THREAD_SETTLE_SETTLED"
      ) &&
      settle),
  };
}

/**
 * One change to how the person keeps their threads, as the sidebar and
 * Settings › Threads make it: each is one WFE call (agent/queries.ts
 * changeThreads) and applies to the cached list at once.
 */
export type ThreadChange =
  | { kind: "thread"; id: string; patch: UpdateAgentThreadRequest }
  | { kind: "renameGroup"; id: string; name: string }
  | { kind: "deleteGroup"; id: string }
  | { kind: "autoSettle"; autoSettle: FoundryThreadAutoSettle };

/**
 * The threads list once `c` is made at `at` (ISO), as the WFE makes it: a
 * deleted group's threads lose it.
 *
 * @example
 * applyThreadChange(
 *   { threads: [{ id: "t1", groupId: "g1" }], groups: [{ id: "g1", name: "Pricing" }] },
 *   { kind: "deleteGroup", id: "g1" },
 *   "2026-12-15T12:00:00Z",
 * );
 * // { threads: [{ id: "t1" }], groups: [] }
 */
export function applyThreadChange(
  list: ListAgentThreadsResponse,
  c: ThreadChange,
  at: string,
): ListAgentThreadsResponse {
  const threads = list.threads || [],
    groups = list.groups || [];
  switch (c.kind) {
    case "thread":
      return {
        ...list,
        threads: threads.map((t) =>
          t.id === c.id ? patchThread(t, c.patch, at) : t,
        ),
      };
    case "renameGroup":
      return {
        ...list,
        groups: groups.map((g) => (g.id === c.id ? { ...g, name: c.name } : g)),
      };
    case "deleteGroup":
      return {
        ...list,
        groups: groups.filter((g) => g.id !== c.id),
        threads: threads.map((t) =>
          t.groupId === c.id ? patchThread(t, { groupId: "" }, at) : t,
        ),
      };
    case "autoSettle":
      return { ...list, autoSettle: c.autoSettle };
  }
}

/** The longest group name the WFE keeps. */
export const GROUP_NAME_MAX = 80;
/** How many groups a person may have in a workspace. */
export const GROUPS_MAX = 50;

/**
 * Why a group name can't be used, as the WFE would refuse it, or undefined:
 * it is trimmed, 1 to 80 characters, and unique among the person's other
 * groups whatever its case (`except` is the group being renamed).
 *
 * @example
 * const groups = [{ id: "g1", name: "Pricing" }];
 * groupNameProblem("  ", groups); // "Name the group."
 * groupNameProblem("pricing", groups); // "You already have a group called “Pricing”."
 * groupNameProblem("PRICING", groups, "g1"); // undefined
 * groupNameProblem("Renewals", groups); // undefined
 */
export function groupNameProblem(
  name: string,
  groups: readonly FoundryAgentThreadGroup[],
  except?: string,
): string | undefined {
  const n = name.trim();
  if (!n) return "Name the group.";
  if ([...n].length > GROUP_NAME_MAX)
    return `A group’s name is at most ${GROUP_NAME_MAX} characters.`;
  const taken = groups.find(
    (g) =>
      g.id !== except &&
      g.name.trim().toLocaleLowerCase() === n.toLocaleLowerCase(),
  );
  return taken ? `You already have a group called “${taken.name}”.` : undefined;
}
