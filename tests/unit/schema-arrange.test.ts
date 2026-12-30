import { describe, expect, it } from "vitest";
import {
  arrange,
  type ArrangeCard,
  type ArrangeLink,
  type Arrangement,
} from "@/web/areas/ontology/schema-arrange";

// The schema canvas's cells (schema-arrange.ts): every card in one of its
// own, the same for the same structure, with few links crossing or passing
// through cards, at any size.

const cards = (n: number): ArrangeCard[] =>
  Array.from({ length: n }, (_, i) => ({ id: `t${i}`, kind: "record" }));
const link = (a: number, b: number): ArrangeLink => ({
  from: `t${a}`,
  to: `t${b}`,
});
/** A schema of `n` types, a few of them hubs, as drafts have. */
function schema(n: number, seed: number) {
  const random = () => {
    seed = (Math.imul(seed, 1103515245) + 12345) & 0x7fffffff;
    return seed / 0x7fffffff;
  };
  const links = Array.from({ length: n - 1 }, (_, i) =>
    link(i + 1, Math.floor(random() ** 2 * (i + 1))),
  );
  for (let k = 0; k < n / 3; k++)
    links.push(link(Math.floor(random() * n), Math.floor(random() * n)));
  return { cards: cards(n), links };
}
/** Where two links cross, and where one passes over a third card's middle. */
function faults({ cells }: Arrangement, links: ArrangeLink[]) {
  const at = (id: string) => cells[Number(id.slice(1))]!,
    side = (
      a: { col: number; row: number },
      b: { col: number; row: number },
      c: { col: number; row: number },
    ) =>
      Math.sign(
        (b.col - a.col) * (c.row - a.row) - (b.row - a.row) * (c.col - a.col),
      );
  const joined = links.filter((l) => l.from !== l.to);
  let crossings = 0,
    through = 0;
  joined.forEach((l, i) => {
    const a = at(l.from),
      b = at(l.to);
    for (const m of joined.slice(i + 1)) {
      const c = at(m.from),
        d = at(m.to);
      if ([l.from, l.to].some((id) => id === m.from || id === m.to)) continue;
      if (
        side(a, b, c) * side(a, b, d) < 0 &&
        side(c, d, a) * side(c, d, b) < 0
      )
        crossings++;
    }
    for (const c of cells)
      if (
        c !== a &&
        c !== b &&
        side(a, b, c) === 0 &&
        c.col >= Math.min(a.col, b.col) &&
        c.col <= Math.max(a.col, b.col) &&
        c.row >= Math.min(a.row, b.row) &&
        c.row <= Math.max(a.row, b.row)
      )
        through++;
  });
  return { crossings, through };
}

describe("arrange", () => {
  it("gives its documented example", () => {
    expect(
      arrange(
        [
          { id: "a", kind: "record" },
          { id: "b", kind: "record" },
        ],
        [{ from: "a", to: "b" }],
      ),
    ).toEqual({
      hub: 0,
      order: [0, 1],
      cells: [
        { col: 1, row: 0 },
        { col: 0, row: 0 },
      ],
    });
  });

  it("gives every card a cell of its own, and reads each once from the hub", () => {
    for (const n of [1, 2, 3, 4, 9, 10, 16, 17, 40, 60, 200]) {
      const { cards, links } = schema(n, n);
      const { hub, order, cells } = arrange(cards, links);
      expect(new Set(cells.map((c) => `${c.col}:${c.row}`)).size).toBe(n);
      expect(order[0]).toBe(hub);
      expect([...order].sort((a, b) => a - b)).toEqual(cards.map((_, i) => i));
    }
  });

  it("puts the most-linked card first, and one only reached after its equals", () => {
    const links = [link(2, 0), link(2, 1), link(2, 3)];
    expect(arrange(cards(4), links).hub).toBe(2);
    expect(
      arrange(
        [
          { id: "t0", kind: "activity" },
          { id: "t1", kind: "record" },
        ],
        [link(0, 1)],
      ).hub,
    ).toBe(1);
  });

  it("reveals outward along the links, cards joined to nothing last", () => {
    // 0 - 1 - 2 - 3, and 4 alone; 1 and 2 are both hubs, the first wins.
    const { order } = arrange(cards(5), [link(0, 1), link(1, 2), link(2, 3)]);
    expect(order).toEqual([1, 2, 0, 3, 4]);
  });

  it("is the same every time, and reads the cards and links alone", () => {
    const { cards, links } = schema(30, 7);
    const named = cards.map((c, i) => ({ ...c, rows: i * 100, name: "x" }));
    expect(arrange(named, links)).toEqual(arrange(cards, links));
  });

  it("leaves out links to themselves and to cards it wasn't given", () => {
    const links = [link(0, 1), link(1, 2)];
    expect(arrange(cards(3), [...links, link(0, 0), link(2, 9)])).toEqual(
      arrange(cards(3), links),
    );
  });

  it("draws a tree of types without a crossing or a link through a card", () => {
    // Three hubs of three around one.
    const links = [1, 2, 3].flatMap((h) => [
      link(0, h),
      ...[1, 2, 3].map((k) => link(h, 3 * h + k)),
    ]);
    expect(faults(arrange(cards(13), links), links)).toEqual({
      crossings: 0,
      through: 0,
    });
  });

  it("still searches at sizes it once gave up on", () => {
    const { cards, links } = schema(60, 60);
    const found = arrange(cards, links),
      hub = found.cells[found.hub]!;
    // As it was: the same cells taken nearest the hub first, in order.
    const near = [...found.cells].sort(
        (a, b) =>
          Math.hypot(a.col - hub.col, (a.row - hub.row) * 0.62) -
          Math.hypot(b.col - hub.col, (b.row - hub.row) * 0.62),
      ),
      cells = [...near];
    found.order.forEach((i, k) => (cells[i] = near[k]!));
    const now = faults(found, links),
      before = faults({ ...found, cells }, links);
    expect(now.through).toBeLessThan(before.through);
    expect(now.crossings + now.through).toBeLessThan(
      (before.crossings + before.through) / 3,
    );
  });
});
