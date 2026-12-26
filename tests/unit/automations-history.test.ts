import { describe, expect, it } from "vitest";
import {
  HISTORY,
  eachKept,
  emptyHistory,
  record,
  redo,
  undo,
  type Kept,
  type Moved,
} from "@/web/areas/automations/history";

// The Workflows editor's undo and redo: what each keeps, merges, gives back
// and carries along.

type K = Kept<string, number>;
const kept = (
  draft: string | null,
  base?: number,
  where: K["where"] = "steps",
): K => ({ draft, base, where });

describe("undo and redo", () => {
  it("keeps the draft before each change, and forgets what was undone once something changes", () => {
    let h = record(emptyHistory<K>(), kept(null), false);
    h = record(h, kept("a", 1), false);
    expect(h.past.map((k) => k.draft)).toEqual([null, "a"]);
    const back = undo(h, { draft: "b", base: 1 })!;
    expect(back.to.draft).toBe("a");
    expect(back.history.future).toEqual([kept("b", 1)]);
    // A new change leaves nothing to redo.
    expect(record(back.history, kept("a", 1), false).future).toEqual([]);
  });

  it("merges typing on into the entry already kept", () => {
    const h = record(
      record(emptyHistory<K>(), kept(null), false),
      kept("a"),
      true,
    );
    expect(h.past).toEqual([kept(null)]);
    // With nothing kept yet, it keeps the first.
    expect(record(emptyHistory<K>(), kept(null), true).past).toEqual([
      kept(null),
    ]);
  });

  it("keeps the newest HISTORY entries", () => {
    const h = Array.from({ length: HISTORY + 5 }, (_, i) => i).reduce(
      (h, i) => record(h, kept(String(i)), false),
      emptyHistory<K>(),
    );
    expect(h.past).toHaveLength(HISTORY);
    expect(h.past[0]!.draft).toBe("5");
  });

  it("goes back and forward with each draft's base, and nothing past either end", () => {
    const h = record(emptyHistory<K>(), kept("old", 1), false);
    const back = undo(h, { draft: "new", base: 2 })!;
    // The draft goes back with the revision it was built on, never today's.
    expect(back.to).toEqual(kept("old", 1));
    const again = redo(back.history, { draft: "old", base: 1 })!;
    expect(again.to).toEqual(kept("new", 2));
    expect(again.history).toEqual(h);
    expect(undo(emptyHistory<K>(), { draft: null })).toBeUndefined();
    expect(redo(emptyHistory<K>(), { draft: null })).toBeUndefined();
  });

  it("says where the change undone or redone was made", () => {
    const h = record(emptyHistory<K>(), kept("a", 1, "settings"), false);
    const back = undo(h, { draft: "b", base: 1 })!;
    expect(back.to.where).toBe("settings");
    expect(back.history.future[0]!.where).toBe("settings");
    expect(redo(back.history, { draft: "a", base: 1 })!.to.where).toBe(
      "settings",
    );
  });

  it("changes every kept entry alike", () => {
    const h = { past: [kept("a", 1), kept(null)], future: [kept("c", 2)] };
    expect(
      eachKept(h, (k) => (k.draft ? { ...k, draft: k.draft + "!" } : k)),
    ).toEqual({
      past: [kept("a!", 1), kept(null)],
      future: [kept("c!", 2)],
    });
  });

  it("keeps a move beside the drafts: undone, it goes back to where its steps were, and forward again", () => {
    type E = K | Moved<Record<string, { x: number; y: number }>>;
    const was: E = { places: { a: { x: 0, y: 0 } }, where: "steps" };
    const h = record<E>(
      record<E>(emptyHistory<E>(), kept(null), false),
      was,
      false,
    );
    // Undo hands back where the steps were, keeping where they are now.
    const back = undo<E>(h, { places: { a: { x: 40, y: 0 } } })!;
    expect(back.to).toEqual(was);
    expect(back.history.future).toEqual([
      { places: { a: { x: 40, y: 0 } }, where: "steps" },
    ]);
    const again = redo<E>(back.history, { places: { a: { x: 0, y: 0 } } })!;
    expect(again.to).toEqual({
      places: { a: { x: 40, y: 0 } },
      where: "steps",
    });
    expect(again.history).toEqual(h);
  });
});
