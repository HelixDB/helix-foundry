// Where each card of the schema canvas (suggested-ontology.tsx) goes: a cell
// of a small grid. Pure, and read from the schema's structure alone (which
// cards there are and which links join them), so names, sources and counts
// arriving later never move a card.

/** A card to place; an "activity" is one the schema shown only reaches. */
export type ArrangeCard = { id: string; kind: "record" | "activity" };
export type ArrangeLink = { from: string; to: string };
export type Arrangement = {
  // The most-linked card's index.
  hub: number;
  // Every card's index, the hub first, then outward along the links: the
  // order cards are revealed and read in.
  order: number[];
  // Each card's cell, by index.
  cells: { col: number; row: number }[];
};

// Deterministic PRNG so the search's random steps are the same every time.
function seeded(seed: number) {
  return () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// Rows are shorter than columns are wide, in column units.
const RH = 0.62;
// What the search weighs, in column widths of line: a link that isn't
// straight, each cell a link reaches past its neighbour, a link through a
// card, two links crossing, a referenced ("one") side below the referencing
// one, and a card's distance from the hub.
const BENT = 0.3,
  LONG = 2.5,
  THROUGH = 30,
  CROSSING = 8,
  DOWN = 0.12,
  AWAY = 0.06;
// Moves are taken only past rounding.
const EPS = 1e-9;
// The search's bounds: how many times it starts again from the best so far,
// how many cards trade places at random as it does, and its whole work, in
// links looked at. The work is what ends it from about 16 types up (some
// 15 ms on a laptop), so a schema of any size lays out at once, and always
// the same way: nothing here reads a clock.
const KICKS = 100,
  SHAKE = 3,
  WORK = 1.2e6;

// Whether the segment from the origin to (dx, dy) passes through the
// card-sized box centred on (cx, cy) (Liang-Barsky).
function hitsBox(dx: number, dy: number, cx: number, cy: number) {
  const d = [-dx, dx, -dy, dy],
    room = [0.37 - cx, cx + 0.37, 0.27 - cy, cy + 0.27];
  let t0 = 0,
    t1 = 1;
  for (let k = 0; k < 4; k++) {
    if (d[k] === 0) {
      if (room[k]! < 0) return false;
    } else if (d[k]! < 0) t0 = Math.max(t0, room[k]! / d[k]!);
    else t1 = Math.min(t1, room[k]! / d[k]!);
    if (t0 > t1) return false;
  }
  return true;
}

/**
 * Places cards on a small grid around the most-linked one, searching for the
 * arrangement with short links, no links through cards and few crossings.
 * The same cards and links always give the same arrangement.
 *
 * The search moves one card at a time (into a free cell, or trading places)
 * and weighs only what the move changes: the moved cards' own links, what
 * they cross, and which links pass through the cells they leave and take.
 *
 * @example
 * arrange([{ id: "a", kind: "record" }, { id: "b", kind: "record" }], [{ from: "a", to: "b" }]);
 * // { hub: 0, order: [0, 1], cells: [{ col: 1, row: 0 }, { col: 0, row: 0 }] }
 */
export function arrange(
  cards: readonly ArrangeCard[],
  links: readonly ArrangeLink[],
): Arrangement {
  const n = cards.length,
    index = new Map(cards.map((c, i) => [c.id, i]));
  // Each two cards linked, once, in the order first linked: `net`, how many
  // more links go from `a` to `b` than back.
  const pairs = [
    ...links
      .reduce((m, l) => {
        const from = index.get(l.from),
          to = index.get(l.to);
        if (from === undefined || to === undefined || from === to) return m;
        const a = Math.min(from, to),
          b = Math.max(from, to),
          at = `${a}:${b}`,
          pair = m.get(at) ?? { a, b, net: 0 };
        pair.net += from === a ? 1 : -1;
        return m.set(at, pair);
      }, new Map<string, { a: number; b: number; net: number }>())
      .values(),
  ];
  const A = Int32Array.from(pairs, (p) => p.a),
    B = Int32Array.from(pairs, (p) => p.b),
    NET = Int32Array.from(pairs, (p) => p.net),
    P = pairs.length;
  // Each card's links, by index into `pairs`, and the cards they join it to.
  const own: number[][] = cards.map(() => []),
    beside: number[][] = cards.map(() => []);
  pairs.forEach(({ a, b }, k) => {
    own[a]!.push(k);
    own[b]!.push(k);
    beside[a]!.push(b);
    beside[b]!.push(a);
  });
  const rank = cards
    .map((_, i) => i)
    .sort(
      (a, b) =>
        own[b]!.length - own[a]!.length ||
        Number(cards[a]!.kind === "activity") -
          Number(cards[b]!.kind === "activity") ||
        a - b,
    );
  const hub = rank[0] ?? 0;
  // Breadth-first from the hub gives the greedy start and the reveal order.
  const order = [hub],
    reached = new Set(order);
  for (let k = 0; k < order.length || order.length < n; k++) {
    if (k >= order.length) {
      const next = rank.find((i) => !reached.has(i))!;
      reached.add(next);
      order.push(next);
    }
    const next = beside[order[k]!]!;
    for (const i of rank)
      if (!reached.has(i) && next.includes(i)) {
        reached.add(i);
        order.push(i);
      }
  }

  // About as wide as tall once drawn, since rows are shorter than columns.
  const cols =
      n <= 9 ? 3 : n <= 16 ? 4 : Math.max(5, Math.round(Math.sqrt(n * 1.2))),
    rows = n <= 3 ? 1 : Math.ceil((n + 1) / cols),
    slots = rows * cols,
    hubSlot = Math.floor((rows - 1) / 2) * cols + Math.floor((cols - 1) / 2);
  const C = Int32Array.from({ length: slots }, (_, s) => s % cols),
    R = Int32Array.from({ length: slots }, (_, s) => Math.floor(s / cols));
  // What depends only on where one slot is from another, by that offset:
  // a link's own cost, and the slots it passes through on its way (as steps
  // from its start; never its two ends).
  const spanC = 2 * cols - 1,
    offset = (s: number, t: number) =>
      (R[t]! - R[s]! + rows - 1) * spanC + (C[t]! - C[s]! + cols - 1);
  const reach: number[] = [],
    through: number[][] = [];
  for (let dr = 1 - rows; dr < rows; dr++)
    for (let dc = 1 - cols; dc < cols; dc++) {
      const w = Math.abs(dc),
        h = Math.abs(dr),
        on: number[] = [];
      reach.push(
        Math.hypot(w, h * RH) +
          (w && h ? BENT : 0) +
          Math.max(0, Math.max(w, h) - 1) * LONG,
      );
      for (let r = 0; r <= h; r++)
        for (let c = 0; c <= w; c++) {
          if ((!r && !c) || (r === h && c === w)) continue;
          const x = Math.sign(dc) * c,
            y = Math.sign(dr) * r;
          if (hitsBox(dc, dr * RH, x, y * RH)) on.push(y * cols + x);
        }
      through.push(on);
    }
  const away = Array.from(
    { length: slots },
    (_, s) =>
      AWAY * Math.hypot(C[s]! - C[hubSlot]!, (R[s]! - R[hubSlot]!) * RH),
  );

  // The search itself runs in place, over typed arrays and loops rather than
  // copies: it tries tens of thousands of moves while the page waits.
  // Where each card is (-1: not yet placed), the card in each slot, how many
  // links pass through each slot, and how many others each link crosses.
  const pos = new Int32Array(n).fill(-1),
    at = new Int32Array(slots).fill(-1),
    passing = new Int32Array(slots),
    crossed = new Int32Array(P);
  // The links a move moves: listed, and marked.
  const mine: number[] = [],
    moving = new Uint8Array(P);
  // Links looked at so far, toward WORK.
  let work = 0;
  // How many links link `p` crosses, leaving out those moving that come
  // after it (so that two of them that cross count once); `by`, added to
  // both of each two's `crossed`.
  const crossings = (p: number, by = 0) => {
    const a = pos[A[p]!]!,
      b = pos[B[p]!]!;
    if (a < 0 || b < 0) return 0;
    work += P;
    const ax = C[a]!,
      ay = R[a]!,
      bx = C[b]!,
      bY = R[b]!;
    let sum = 0;
    for (let q = 0; q < P; q++) {
      if (moving[q] && q >= p) continue;
      const c = pos[A[q]!]!,
        d = pos[B[q]!]!;
      if (c < 0 || d < 0 || a === c || a === d || b === c || b === d) continue;
      const cx = C[c]!,
        cy = R[c]!,
        dx = C[d]!,
        dy = R[d]!;
      // Apart, as most are.
      if (
        (cx < ax && cx < bx && dx < ax && dx < bx) ||
        (cx > ax && cx > bx && dx > ax && dx > bx) ||
        (cy < ay && cy < bY && dy < ay && dy < bY) ||
        (cy > ay && cy > bY && dy > ay && dy > bY)
      )
        continue;
      // Each one's ends are on opposite sides of the other.
      const c1 = (bx - ax) * (cy - ay) - (bY - ay) * (cx - ax),
        d1 = (bx - ax) * (dy - ay) - (bY - ay) * (dx - ax),
        a1 = (dx - cx) * (ay - cy) - (dy - cy) * (ax - cx),
        b1 = (dx - cx) * (bY - cy) - (dy - cy) * (bx - cx);
      if (c1 * d1 < 0 && a1 * b1 < 0) {
        sum++;
        crossed[p]! += by;
        crossed[q]! += by;
      }
    }
    return sum;
  };
  // A link's cost where its cards are, crossings aside.
  const alone = (p: number) => {
    const a = pos[A[p]!]!,
      b = pos[B[p]!]!;
    if (a < 0 || b < 0) return 0;
    const by = offset(a, b);
    let cost = reach[by]! + NET[p]! * Math.sign(R[b]! - R[a]!) * DOWN;
    for (const step of through[by]!) if (at[a + step]! >= 0) cost += THROUGH;
    return cost;
  };
  const passes = (p: number, slot: number) => {
    const a = pos[A[p]!]!,
      b = pos[B[p]!]!;
    return a >= 0 && b >= 0 && through[offset(a, b)]!.includes(slot - a);
  };
  // Puts card `i` in slot `s` (-1: nowhere), the card there, if any, where
  // `i` was.
  const put = (i: number, s: number) => {
    const from = pos[i]!,
      j = s < 0 ? -1 : at[s]!;
    if (from >= 0) at[from] = j;
    if (j >= 0) pos[j] = from;
    if (s >= 0) at[s] = i;
    pos[i] = s;
  };
  // Lists the links a move of `i` to `s` moves: its own, and those of the
  // card it trades places with.
  const lift = (i: number, s: number) => {
    mine.length = 0;
    const j = at[s]!;
    for (const p of own[i]!) mine.push(p);
    if (j >= 0)
      for (const p of own[j]!) if (A[p] !== i && B[p] !== i) mine.push(p);
    for (const p of mine) moving[p] = 1;
  };
  const drop = () => {
    for (const p of mine) moving[p] = 0;
  };
  // What each card's links cost where they are, with room for which way they
  // point, until a card moves (NaN: to work out).
  const held = new Float64Array(n).fill(NaN);
  const holds = (i: number) => {
    if (Number.isNaN(held[i])) {
      let sum = pos[i]! < 0 ? 0 : away[pos[i]!]!;
      for (const p of own[i]!)
        sum += alone(p) + CROSSING * crossed[p]! + Math.abs(NET[p]!) * DOWN;
      held[i] = sum;
    }
    return held[i]!;
  };
  // Whether a move of `i` to `s` could gain more than `floor`: all its links
  // cost now, less only how far they would reach. Most moves end here.
  const might = (i: number, s: number, floor: number) => {
    const from = pos[i]!,
      j = at[s]!;
    let most = holds(i) - away[s]! + (j < 0 ? 0 : holds(j) - away[from]!);
    if (j < 0) {
      if (from >= 0) most += THROUGH * passing[from]!;
      if (passing[s]) {
        most -= THROUGH * passing[s];
        for (const p of own[i]!) if (passes(p, s)) most += THROUGH;
      }
    }
    for (const o of beside[i]!)
      if (pos[o]! >= 0) most -= reach[offset(s, o === j ? from : pos[o]!)]!;
    if (j >= 0)
      for (const o of beside[j]!)
        if (pos[o]! >= 0 && o !== i) most -= reach[offset(from, pos[o]!)]!;
    work += 1;
    return most > floor;
  };
  /**
   * How much moving card `i` to slot `s` would lower the cost, or null when
   * it isn't more than `floor`. Moves nothing.
   */
  const gain = (i: number, s: number, floor: number) => {
    if (!might(i, s, floor)) return null;
    const from = pos[i]!,
      free = at[s]! < 0;
    lift(i, s);
    // At most: a crossing between two of the links moved counts twice here.
    let most = free ? (from < 0 ? 0 : away[from]!) - away[s]! : 0,
      crossing = 0;
    for (const p of mine) {
      most += alone(p) + CROSSING * crossed[p]!;
      crossing += crossed[p]!;
    }
    // Trading places leaves the same slots full; in a free one, the card
    // stands in the way of other links, and no longer where it was.
    if (free) {
      if (from >= 0) most += THROUGH * passing[from]!;
      most -= THROUGH * passing[s]!;
      for (const p of mine) if (passes(p, s)) most += THROUGH;
    }
    put(i, s);
    for (const p of mine) most -= alone(p);
    work += 4 * mine.length;
    // Its crossings only take from it: counted while it can still pass.
    for (let k = 0; k < mine.length && most > floor; k++)
      most -= CROSSING * crossings(mine[k]!);
    put(i, from);
    if (most > floor && crossing) {
      let once = 0;
      for (const p of mine) if (crossed[p]) once += crossings(p);
      most -= CROSSING * (crossing - once);
    }
    drop();
    return most > floor ? most : null;
  };
  const take = (i: number, s: number) => {
    lift(i, s);
    const count = (by: 1 | -1) => {
      for (const p of mine) {
        crossings(p, by);
        const a = pos[A[p]!]!,
          b = pos[B[p]!]!;
        if (a >= 0 && b >= 0)
          for (const step of through[offset(a, b)]!) passing[a + step]! += by;
      }
    };
    count(-1);
    put(i, s);
    count(1);
    drop();
    held.fill(NaN);
  };
  // The cards whose best slot may have changed: those moved, and those
  // linked to them.
  const stale = new Uint8Array(n).fill(1);
  const moves = (i: number, s: number) => {
    for (const k of at[s]! < 0 ? [i] : [i, at[s]!]) {
      stale[k] = 1;
      for (const o of beside[k]!) stale[o] = 1;
    }
    take(i, s);
  };
  // Moves cards while any move lowers the cost; the cost it settles at.
  const improve = () => {
    for (
      let i = stale.indexOf(1);
      i >= 0 && work < WORK;
      i = stale.indexOf(1)
    ) {
      stale[i] = 0;
      for (let s = 0; i !== hub && s < slots; s++)
        if (s !== pos[i] && s !== hubSlot && gain(i, s, EPS) !== null)
          moves(i, s);
    }
    let cost = 0;
    for (let p = 0; p < P; p++) cost += alone(p) + (CROSSING * crossed[p]!) / 2;
    for (let i = 0; i < n; i++) cost += away[pos[i]!]!;
    return cost;
  };

  // From the hub outward, each card where it adds least; once the search's
  // work is spent, in the free slot nearest the hub.
  const near = [...away.keys()].sort((a, b) => away[a]! - away[b]! || a - b);
  put(hub, hubSlot);
  for (const i of order.slice(1)) {
    let slot = near.find((s) => at[s]! < 0)!,
      best = -Infinity;
    if (work < WORK)
      for (let s = 0; s < slots; s++) {
        const g = at[s]! < 0 ? gain(i, s, best) : null;
        if (g !== null) [slot, best] = [s, g];
      }
    take(i, slot);
  }
  // Then from the best so far, a few cards trading places at random, and
  // back to it unless that led somewhere better.
  let least = improve(),
    found = pos.slice();
  const random = seeded(n * 7919 + P),
    any = (k: number) => Math.floor(random() * k);
  for (let kick = 0; kick < KICKS && n > 2 && work < WORK; kick++) {
    for (let k = 0; k < SHAKE; k++) {
      const i = any(n),
        s = any(slots);
      if (i !== hub && s !== hubSlot && s !== pos[i]) moves(i, s);
    }
    const cost = improve();
    if (cost < least - EPS) [least, found] = [cost, pos.slice()];
    else found.forEach((s, i) => s !== pos[i] && take(i, s));
    stale.fill(0);
  }
  return {
    hub,
    order,
    cells: Array.from(found, (s) => ({ col: C[s]!, row: R[s]! })),
  };
}
