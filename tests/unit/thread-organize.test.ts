import { describe, expect, it } from "vitest";
import type { FoundryAgentThread } from "@/shared/wfe";
import {
  AUTO_SETTLE_CHOICES,
  AUTO_SETTLE_MS,
  applyThreadChange,
  autoSettleOf,
  groupNameProblem,
  isSettled,
  moveTo,
  organizeThreads,
  patchThread,
  placeOf,
} from "@/web/areas/ontology/thread-organize";

// How Founder's threads are kept in the sidebar
// (src/web/areas/ontology/thread-organize.ts): when a thread reads settled,
// where each sits, what a drop or menu choice asks the WFE, and the cached
// list once a change is made, as the WFE makes it.

const NOW = Date.parse("2026-12-15T12:00:00Z");
const ago = (hours: number) => new Date(NOW - hours * 3_600_000).toISOString();
const DAY = "FOUNDRY_THREAD_AUTO_SETTLE_DAY" as const,
  OFF = "FOUNDRY_THREAD_AUTO_SETTLE_OFF" as const,
  HOUR = "FOUNDRY_THREAD_AUTO_SETTLE_HOUR" as const,
  WEEK = "FOUNDRY_THREAD_AUTO_SETTLE_WEEK" as const,
  SETTLED = "FOUNDRY_THREAD_SETTLE_SETTLED" as const,
  KEPT = "FOUNDRY_THREAD_SETTLE_KEPT" as const;

describe("the auto-settle setting", () => {
  it("does as its examples say", () => {
    expect(autoSettleOf(undefined)).toBe(DAY);
    expect(autoSettleOf("FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED")).toBe(DAY);
    expect(autoSettleOf(WEEK)).toBe(WEEK);
  });

  it("offers Off, an hour, a day, three days and a week, a day when never set", () => {
    expect(AUTO_SETTLE_CHOICES.map((c) => c.label)).toEqual([
      "Off",
      "1 hour",
      "1 day",
      "3 days",
      "1 week",
    ]);
    expect(AUTO_SETTLE_MS.FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED).toBe(
      AUTO_SETTLE_MS[DAY],
    );
    expect(AUTO_SETTLE_MS[OFF]).toBeNull();
    expect(AUTO_SETTLE_MS.FOUNDRY_THREAD_AUTO_SETTLE_THREE_DAYS).toBe(
      3 * 86_400_000,
    );
    // One the page doesn't know reads as a day.
    expect(autoSettleOf("FOUNDRY_THREAD_AUTO_SETTLE_YEAR" as never)).toBe(DAY);
  });
});

describe("whether a thread reads settled", () => {
  it("does as its examples say", () => {
    const t = { id: "t1", updatedAt: "2026-12-13T12:00:00Z" };
    expect(isSettled(t, DAY, NOW)).toBe(true);
    expect(isSettled(t, WEEK, NOW)).toBe(false);
    expect(isSettled(t, OFF, NOW)).toBe(false);
    expect(
      isSettled({ ...t, pinnedAt: "2026-12-14T12:00:00Z" }, HOUR, NOW),
    ).toBe(false);
    expect(
      isSettled(
        { ...t, settleMark: KEPT, settleMarkedAt: "2026-12-15T11:00:00Z" },
        DAY,
        NOW,
      ),
    ).toBe(false);
  });

  it("settles only once idle longer than the setting, a day when unset", () => {
    const at = (h: number) => ({ id: "t", updatedAt: ago(h) });
    expect(isSettled(at(24), DAY, NOW)).toBe(false); // exactly a day: not yet
    expect(isSettled(at(24.01), DAY, NOW)).toBe(true);
    expect(isSettled(at(24.01), undefined, NOW)).toBe(true);
    expect(
      isSettled(at(24.01), "FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED", NOW),
    ).toBe(true);
    expect(isSettled(at(1.5), HOUR, NOW)).toBe(true);
    expect(isSettled(at(0.5), HOUR, NOW)).toBe(false);
    expect(isSettled(at(24 * 365), OFF, NOW)).toBe(false);
  });

  it("dates a thread by its start when it has no activity, and never settles one with no time", () => {
    expect(isSettled({ id: "t", createdAt: ago(48) }, DAY, NOW)).toBe(true);
    expect(isSettled({ id: "t" }, HOUR, NOW)).toBe(false);
    expect(isSettled({ id: "t", updatedAt: "not a time" }, HOUR, NOW)).toBe(
      false,
    );
  });

  it("never settles a pinned or working thread, even marked settled", () => {
    const old = { id: "t", updatedAt: ago(500) };
    expect(isSettled({ ...old, live: true }, HOUR, NOW)).toBe(false);
    expect(
      isSettled(
        { ...old, live: true, settleMark: SETTLED, settleMarkedAt: ago(1) },
        HOUR,
        NOW,
      ),
    ).toBe(false);
    expect(
      isSettled(
        {
          ...old,
          pinnedAt: ago(2),
          settleMark: SETTLED,
          settleMarkedAt: ago(1),
        },
        HOUR,
        NOW,
      ),
    ).toBe(false);
  });

  it("keeps a thread settled by hand until it changes after the mark, whatever the setting", () => {
    const t = { id: "t", updatedAt: ago(2), settleMark: SETTLED };
    expect(isSettled({ ...t, settleMarkedAt: ago(1) }, OFF, NOW)).toBe(true);
    // Marked at the moment of its last activity still holds.
    expect(isSettled({ ...t, settleMarkedAt: ago(2) }, OFF, NOW)).toBe(true);
    // New activity after the mark unsettles it, until the setting settles it again.
    expect(isSettled({ ...t, settleMarkedAt: ago(3) }, OFF, NOW)).toBe(false);
    expect(isSettled({ ...t, settleMarkedAt: ago(3) }, HOUR, NOW)).toBe(true);
    // A mark without a time counts for nothing.
    expect(isSettled({ ...t, settleMarkedAt: null }, OFF, NOW)).toBe(false);
    expect(isSettled({ ...t, settleMarkedAt: null }, HOUR, NOW)).toBe(true);
    // A thread with no time of its own marked settled is settled.
    expect(
      isSettled(
        { id: "t", settleMark: SETTLED, settleMarkedAt: ago(1) },
        OFF,
        NOW,
      ),
    ).toBe(true);
  });

  it("starts the idle clock again from Unsettle (KEPT), or later activity", () => {
    const old = { id: "t", updatedAt: ago(100), settleMark: KEPT };
    expect(isSettled({ ...old, settleMarkedAt: ago(2) }, DAY, NOW)).toBe(false);
    expect(isSettled({ ...old, settleMarkedAt: ago(25) }, DAY, NOW)).toBe(true);
    expect(isSettled({ ...old, settleMarkedAt: ago(2) }, HOUR, NOW)).toBe(true);
    // Activity after the mark is the clock.
    expect(
      isSettled(
        {
          id: "t",
          updatedAt: ago(0.5),
          settleMark: KEPT,
          settleMarkedAt: ago(50),
        },
        HOUR,
        NOW,
      ),
    ).toBe(false);
    // A KEPT mark without a time leaves the activity as the clock, and one
    // on a thread with no time of its own is the clock.
    expect(isSettled({ ...old, settleMarkedAt: null }, DAY, NOW)).toBe(true);
    expect(
      isSettled(
        { id: "t", settleMark: KEPT, settleMarkedAt: ago(30) },
        DAY,
        NOW,
      ),
    ).toBe(true);
  });
});

describe("where a thread sits", () => {
  const groups = [{ id: "g1", name: "Pricing" }];

  it("does as its examples say", () => {
    expect(
      placeOf({ id: "t1", live: true, groupId: "g1" }, groups, undefined, 0),
    ).toEqual({ kind: "group", id: "g1" });
    expect(
      placeOf({ id: "t1", live: true, groupId: "gone" }, groups, undefined, 0),
    ).toEqual({ kind: "ungrouped" });
  });

  it("puts Pinned over Settled over its group", () => {
    const t = { id: "t", updatedAt: ago(48), groupId: "g1" };
    expect(placeOf(t, groups, DAY, NOW)).toEqual({ kind: "settled" });
    expect(placeOf({ ...t, pinnedAt: ago(1) }, groups, DAY, NOW)).toEqual({
      kind: "pinned",
    });
    expect(placeOf(t, groups, OFF, NOW)).toEqual({ kind: "group", id: "g1" });
  });
});

describe("the sidebar's threads, laid out", () => {
  it("does as its example says", () => {
    const a = { id: "a", updatedAt: "2026-12-15T11:00:00Z", groupId: "g1" },
      b = {
        id: "b",
        updatedAt: "2026-12-15T10:00:00Z",
        pinnedAt: "2026-12-15T10:30:00Z",
      },
      c = { id: "c", updatedAt: "2026-12-15T11:30:00Z" },
      d = { id: "d", updatedAt: "2026-12-01T09:00:00Z", groupId: "g1" },
      g1 = { id: "g1", name: "Pricing" };
    expect(organizeThreads([a, b, c, d], [g1], DAY, NOW)).toEqual({
      pinned: [b],
      groups: [{ group: g1, threads: [a] }],
      ungrouped: [c],
      settled: [d],
    });
  });

  it("orders pins by pin, the rest by activity, newest first and undated last, and keeps every group in the order made", () => {
    const g1 = { id: "g1", name: "B" },
      g2 = { id: "g2", name: "A" };
    const ts: FoundryAgentThread[] = [
      { id: "p-old-pin", updatedAt: ago(0.1), pinnedAt: ago(5) },
      { id: "p-new-pin", updatedAt: ago(3), pinnedAt: ago(1) },
      { id: "u-undated" },
      { id: "u-old", updatedAt: ago(5) },
      { id: "u-new", createdAt: ago(10), updatedAt: ago(0.2) },
      { id: "u-started", createdAt: ago(2) },
      { id: "g1-a", updatedAt: ago(4), groupId: "g1" },
      { id: "g1-b", updatedAt: ago(2), groupId: "g1" },
      { id: "gone", updatedAt: ago(6), groupId: "g3" },
      { id: "s-old", updatedAt: ago(90), groupId: "g1" },
      {
        id: "s-hand",
        updatedAt: ago(1),
        settleMark: SETTLED,
        settleMarkedAt: ago(0.5),
      },
      { id: "live", updatedAt: ago(90), live: true },
    ];
    const laid = organizeThreads(ts, [g1, g2], DAY, NOW);
    const ids = (xs: FoundryAgentThread[]) => xs.map((t) => t.id);
    expect(ids(laid.pinned)).toEqual(["p-new-pin", "p-old-pin"]);
    expect(laid.groups.map((g) => [g.group.id, ids(g.threads)])).toEqual([
      ["g1", ["g1-b", "g1-a"]],
      ["g2", []],
    ]);
    expect(ids(laid.ungrouped)).toEqual([
      "u-new",
      "u-started",
      "u-old",
      "gone",
      "live",
      "u-undated",
    ]);
    expect(ids(laid.settled)).toEqual(["s-hand", "s-old"]);
  });

  it("ties by id, so the order holds between reads", () => {
    const at = ago(1);
    const laid = organizeThreads(
      [
        { id: "b", updatedAt: at },
        { id: "a", updatedAt: at },
      ],
      [],
      DAY,
      NOW,
    );
    expect(laid.ungrouped.map((t) => t.id)).toEqual(["a", "b"]);
  });

  it("lays out nothing as nothing", () => {
    expect(organizeThreads([], [], undefined, NOW)).toEqual({
      pinned: [],
      groups: [],
      ungrouped: [],
      settled: [],
    });
  });
});

describe("what a drop or a menu choice asks", () => {
  const groups = [
    { id: "g1", name: "Pricing" },
    { id: "g2", name: "Renewals" },
  ];

  it("does as its examples say", () => {
    const t = { id: "t1", updatedAt: "2026-12-15T11:00:00Z" };
    expect(moveTo(t, { kind: "group", id: "g1" }, [], undefined, NOW)).toEqual({
      groupId: "g1",
    });
    expect(moveTo(t, { kind: "pinned" }, [], undefined, NOW)).toEqual({
      pinned: true,
    });
    expect(moveTo(t, { kind: "settled" }, [], undefined, NOW)).toEqual({
      settle: SETTLED,
    });
    expect(moveTo(t, { kind: "ungrouped" }, [], undefined, NOW)).toBeNull();
  });

  it("asks nothing where the thread already is", () => {
    const pinned = { id: "t", updatedAt: ago(1), pinnedAt: ago(1) },
      grouped = { id: "t", updatedAt: ago(1), groupId: "g1" },
      settled = { id: "t", updatedAt: ago(48) };
    expect(moveTo(pinned, { kind: "pinned" }, groups, DAY, NOW)).toBeNull();
    expect(
      moveTo(grouped, { kind: "group", id: "g1" }, groups, DAY, NOW),
    ).toBeNull();
    expect(moveTo(settled, { kind: "settled" }, groups, DAY, NOW)).toBeNull();
  });

  it("moves between groups, and out of one", () => {
    const t = { id: "t", updatedAt: ago(1), groupId: "g1" };
    expect(moveTo(t, { kind: "group", id: "g2" }, groups, DAY, NOW)).toEqual({
      groupId: "g2",
    });
    expect(moveTo(t, { kind: "ungrouped" }, groups, DAY, NOW)).toEqual({
      groupId: "",
    });
    // A group that is gone is no group: ungrouped already.
    expect(
      moveTo(
        { ...t, groupId: "gone" },
        { kind: "ungrouped" },
        groups,
        DAY,
        NOW,
      ),
    ).toBeNull();
  });

  it("unpins a pinned thread put in a group, the ungrouped or Settled", () => {
    const t = { id: "t", updatedAt: ago(1), pinnedAt: ago(1), groupId: "g1" };
    expect(moveTo(t, { kind: "group", id: "g1" }, groups, DAY, NOW)).toEqual({
      pinned: false,
    });
    expect(moveTo(t, { kind: "group", id: "g2" }, groups, DAY, NOW)).toEqual({
      pinned: false,
      groupId: "g2",
    });
    expect(moveTo(t, { kind: "ungrouped" }, groups, DAY, NOW)).toEqual({
      pinned: false,
      groupId: "",
    });
    expect(moveTo(t, { kind: "settled" }, groups, DAY, NOW)).toEqual({
      pinned: false,
      settle: SETTLED,
    });
  });

  it("keeps a settled thread out of Settled when put in a group or the ungrouped, and pins it as it is", () => {
    const t = { id: "t", updatedAt: ago(48), groupId: "g1" };
    expect(moveTo(t, { kind: "group", id: "g1" }, groups, DAY, NOW)).toEqual({
      settle: KEPT,
    });
    expect(moveTo(t, { kind: "ungrouped" }, groups, DAY, NOW)).toEqual({
      groupId: "",
      settle: KEPT,
    });
    expect(moveTo(t, { kind: "pinned" }, groups, DAY, NOW)).toEqual({
      pinned: true,
    });
  });

  it("never settles a working thread", () => {
    expect(
      moveTo({ id: "t", live: true }, { kind: "settled" }, groups, DAY, NOW),
    ).toBeNull();
  });
});

describe("a thread once the WFE makes a change", () => {
  const AT = "2026-12-15T12:00:00Z";

  it("does as its example says", () => {
    expect(
      patchThread(
        {
          id: "t1",
          settleMark: SETTLED,
          settleMarkedAt: "2026-12-14T09:00:00Z",
        },
        { pinned: true, groupId: "g1" },
        AT,
      ),
    ).toEqual({ id: "t1", pinnedAt: AT, groupId: "g1" });
  });

  it("changes only what the patch names, and never its activity", () => {
    const t: FoundryAgentThread = {
      id: "t",
      title: "Unpaid invoices",
      updatedAt: ago(5),
      pinnedAt: ago(3),
      groupId: "g1",
      settleMark: KEPT,
      settleMarkedAt: ago(2),
    };
    expect(patchThread(t, {}, AT)).toEqual(t);
    expect(patchThread(t, { groupId: "g2" }, AT)).toEqual({
      ...t,
      groupId: "g2",
    });
  });

  it("keeps a pin's time when pinned again, and drops it when unpinned", () => {
    const t = { id: "t", pinnedAt: ago(3) };
    expect(patchThread(t, { pinned: true }, AT)).toEqual(t);
    expect(patchThread(t, { pinned: false }, AT)).toEqual({ id: "t" });
  });

  it("marks, re-marks and clears settling at the change's time", () => {
    const t = { id: "t", settleMark: KEPT, settleMarkedAt: ago(3) } as const;
    expect(patchThread({ id: "t" }, { settle: SETTLED }, AT)).toEqual({
      id: "t",
      settleMark: SETTLED,
      settleMarkedAt: AT,
    });
    expect(patchThread(t, { settle: KEPT }, AT)).toEqual({
      id: "t",
      settleMark: KEPT,
      settleMarkedAt: AT,
    });
    expect(
      patchThread(t, { settle: "FOUNDRY_THREAD_SETTLE_UNSPECIFIED" }, AT),
    ).toEqual({ id: "t" });
  });

  it("clears a SETTLED mark on pinning, but keeps a KEPT one", () => {
    expect(
      patchThread({ id: "t" }, { pinned: true, settle: SETTLED }, AT),
    ).toEqual({ id: "t", pinnedAt: AT });
    expect(
      patchThread(
        { id: "t", settleMark: KEPT, settleMarkedAt: ago(1) },
        { pinned: true },
        AT,
      ),
    ).toEqual({
      id: "t",
      pinnedAt: AT,
      settleMark: KEPT,
      settleMarkedAt: ago(1),
    });
    // Unpinning leaves a mark as it is.
    expect(
      patchThread(
        { id: "t", pinnedAt: ago(2), settleMark: KEPT, settleMarkedAt: ago(1) },
        { pinned: false },
        AT,
      ),
    ).toEqual({ id: "t", settleMark: KEPT, settleMarkedAt: ago(1) });
  });
});

describe("the cached list once a change is made", () => {
  const AT = "2026-12-15T12:00:00Z";

  it("does as its example says", () => {
    expect(
      applyThreadChange(
        {
          threads: [{ id: "t1", groupId: "g1" }],
          groups: [{ id: "g1", name: "Pricing" }],
        },
        { kind: "deleteGroup", id: "g1" },
        AT,
      ),
    ).toEqual({ threads: [{ id: "t1" }], groups: [] });
  });

  it("patches one thread, renames one group and sets the setting, leaving the rest", () => {
    const list = {
      threads: [{ id: "t1" }, { id: "t2", groupId: "g2" }],
      groups: [
        { id: "g1", name: "Pricing" },
        { id: "g2", name: "Renewals" },
      ],
      nextPageToken: "50",
    };
    expect(
      applyThreadChange(
        list,
        { kind: "thread", id: "t1", patch: { pinned: true } },
        AT,
      ),
    ).toEqual({
      ...list,
      threads: [
        { id: "t1", pinnedAt: AT },
        { id: "t2", groupId: "g2" },
      ],
    });
    expect(
      applyThreadChange(list, { kind: "renameGroup", id: "g1", name: "Q1" }, AT)
        .groups,
    ).toEqual([
      { id: "g1", name: "Q1" },
      { id: "g2", name: "Renewals" },
    ]);
    expect(
      applyThreadChange(list, { kind: "deleteGroup", id: "g1" }, AT),
    ).toEqual({ ...list, groups: [{ id: "g2", name: "Renewals" }] });
    expect(
      applyThreadChange(list, { kind: "autoSettle", autoSettle: WEEK }, AT),
    ).toEqual({ ...list, autoSettle: WEEK });
  });

  it("reads a list with none of its parts as empty", () => {
    expect(
      applyThreadChange({}, { kind: "thread", id: "t", patch: {} }, AT),
    ).toEqual({ threads: [] });
    expect(applyThreadChange({}, { kind: "deleteGroup", id: "g" }, AT)).toEqual(
      { groups: [], threads: [] },
    );
  });
});

describe("a group's name", () => {
  const groups = [{ id: "g1", name: "Pricing" }];

  it("does as its examples say", () => {
    expect(groupNameProblem("  ", groups)).toBe("Name the group.");
    expect(groupNameProblem("pricing", groups)).toBe(
      "You already have a group called “Pricing”.",
    );
    expect(groupNameProblem("PRICING", groups, "g1")).toBeUndefined();
    expect(groupNameProblem("Renewals", groups)).toBeUndefined();
  });

  it("takes 80 characters, trimmed, counting each emoji as one", () => {
    expect(groupNameProblem(` ${"x".repeat(80)} `, [])).toBeUndefined();
    expect(groupNameProblem("x".repeat(81), [])).toBe(
      "A group’s name is at most 80 characters.",
    );
    expect(groupNameProblem("📈".repeat(80), [])).toBeUndefined();
    expect(groupNameProblem("  Pricing  ", groups)).toBe(
      "You already have a group called “Pricing”.",
    );
  });
});
