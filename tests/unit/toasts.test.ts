import { describe, expect, it } from "vitest";
import {
  MAX_SHOWN,
  pushToast,
  readTime,
  shownToasts,
  type ToastItem,
} from "../../src/web/kit/toasts";

let key = 0;
const toast = (
  text: string,
  more: Partial<Omit<ToastItem, "count" | "repeat" | "leaving">> = {},
) => ({
  key: (key += 1),
  id: more.id ?? `info:${text}`,
  text,
  tone: "info" as const,
  duration: 4_000,
  ...more,
});

describe("readTime", () => {
  it("gives a short toast the floor", () => {
    expect(readTime("Saved")).toBe(4_000);
  });

  it("grows with the text, then stops at 10 s", () => {
    const sixty = "x".repeat(60);
    expect(readTime(sixty)).toBe(1_800 + 55 * 60);
    expect(readTime("x".repeat(1_000))).toBe(10_000);
  });

  it("counts characters, not UTF-16 units", () => {
    expect(readTime("🙂".repeat(60))).toBe(readTime("x".repeat(60)));
  });

  it("keeps errors half as long again, up to 15 s", () => {
    expect(readTime("Saved", "error")).toBe(6_000);
    expect(readTime("x".repeat(1_000), "error")).toBe(15_000);
  });

  it("keeps a toast with a button at least 6 s", () => {
    expect(readTime("Saved", "info", true)).toBe(6_000);
    expect(readTime("x".repeat(1_000), "info", true)).toBe(10_000);
  });
});

describe("pushToast", () => {
  it("adds a new toast last, counted once", () => {
    const list = pushToast([], toast("One"));
    const next = pushToast(list, toast("Two"));
    expect(next.map((t) => [t.text, t.count, t.repeat])).toEqual([
      ["One", 1, false],
      ["Two", 1, false],
    ]);
  });

  it("counts a repeat and moves it to the front", () => {
    let list = pushToast([], toast("Copied"));
    list = pushToast(list, toast("Other"));
    list = pushToast(list, toast("Copied"));
    expect(list.map((t) => t.text)).toEqual(["Other", "Copied"]);
    expect(list[1]).toMatchObject({ count: 2, repeat: true });
  });

  it("updates a toast of the same id in place of counting it", () => {
    let list = pushToast([], toast("Approved", { id: "walk" }));
    list = pushToast(list, toast("Rejected", { id: "walk" }));
    expect(list).toHaveLength(1);
    // In place: it takes the old one's spot with no entrance.
    expect(list[0]).toMatchObject({
      text: "Rejected",
      count: 1,
      repeat: true,
    });
  });

  it("enters afresh once the toast it would update has gone", () => {
    const list = pushToast([], toast("Approved", { id: "walk" })).map((t) => ({
      ...t,
      leaving: true,
    }));
    const next = pushToast(list, toast("Rejected", { id: "walk" }));
    expect(next[1]).toMatchObject({ text: "Rejected", repeat: false });
  });

  it("doesn't count a repeat of another tone", () => {
    let list = pushToast([], toast("Done", { id: "x" }));
    list = pushToast(list, toast("Done", { id: "x", tone: "error" }));
    expect(list[0]).toMatchObject({ count: 1, repeat: true, tone: "error" });
  });

  it("never merges into a toast that is leaving", () => {
    const list = pushToast([], toast("Copied")).map((t) => ({
      ...t,
      leaving: true,
    }));
    const next = pushToast(list, toast("Copied"));
    expect(next).toHaveLength(2);
    expect(next[1]).toMatchObject({ count: 1, leaving: false });
  });

  it("never merges undoable toasts", () => {
    const undo = { undo: () => true, commit: () => true, done: "Restored" };
    let list = pushToast([], toast("Dismissed", { undo }));
    list = pushToast(list, toast("Dismissed", { undo }));
    expect(list).toHaveLength(2);
    list = pushToast(list, toast("Dismissed"));
    expect(list).toHaveLength(3);
  });
});

describe("shownToasts", () => {
  it("shows the newest few, front first, leaving ones out", () => {
    let list: ToastItem[] = [];
    for (const text of ["a", "b", "c", "d", "e"])
      list = pushToast(list, toast(text));
    list = list.map((t) => (t.text === "e" ? { ...t, leaving: true } : t));
    expect(shownToasts(list).map((t) => t.text)).toEqual(["d", "c", "b"]);
    expect(shownToasts(list)).toHaveLength(MAX_SHOWN);
  });

  it("doesn't change the list it reads", () => {
    const list = pushToast(pushToast([], toast("a")), toast("b"));
    shownToasts(list);
    expect(list.map((t) => t.text)).toEqual(["a", "b"]);
  });
});
