import {
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import { Link } from "react-router-dom";
import { GitMerge, Maximize, Minus, Plus } from "lucide-react";
import {
  IconButton,
  Skeleton,
  cx,
  plural,
  sourceMark,
  usePreview,
} from "../../kit";
import { band, damp, reducedMotion, unband, velocity } from "../../kit/motion";
import { useCurrentTheme } from "../../shell/theme";
import { arrange, type Arrangement } from "./schema-arrange";
import {
  ENTRANCE,
  PAD,
  TOOLBAR,
  ZOOM,
  clamp,
  entrance,
  fit,
  limits,
  pans,
  reveal,
  zoomAt,
  type Point,
  type Size,
  type View,
} from "./schema-view";
import "./suggested-ontology.css";

// helix-foundry's suggested-ontology schema (apps/web/src/suggested-ontology.tsx)
// in its read-only form, the look of the published ontology: cards laid out
// around the most-linked type, links drawn between them with their names on
// pills, on a canvas that fits the whole schema and pans and zooms
// (SchemaFrame), whatever its size. The layout (./schema-arrange.ts for the
// cards' cells, layoutSchema here for the drawing) weighs what foundry's
// does, and is drawn as wide as the page allows readable cards; the cards show a version's types (key, description, the tables they come
// from) and the pills its links, with no editing.

type MemberId = {
  // Unique within a card: the table, and the records in it when nested.
  id: string;
  // The synced table itself, which several members may share.
  tableId: string;
};
/** A table a type's rows come from. `source` is the connector's logo key. */
export type SchemaMember = MemberId & {
  source: string;
  table: string;
  label: string;
};
/** One whose name and connector are still being read: its row's place. */
export type PendingMember = MemberId & { pending: true };
export type SchemaEntity = {
  id: string;
  name: string;
  description: string;
  // The key, as shown: "order_number, line_no".
  key: string;
  // Its line under the name, in place of its key: a card that isn't a type
  // ("3 types · exports Account").
  meta?: string;
  // Rows in the tables it comes from, when known; 0 otherwise.
  rows: number;
  members: (SchemaMember | PendingMember)[];
  properties: string[];
} & (
  | { kind: "record" }
  // Drawn dashed, as foundry draws an activity stream: here a type the
  // schema shown only reaches, with where it lives as its tag ("In core").
  | { kind: "activity"; tag: string }
);
/** What a schema's cards are, for its own words: a version's types, or its subgraphs. */
type Cards = "types" | "subgraphs";
const WORDS: Record<
  Cards,
  { heading: string; links: string; legend: string; link: string }
> = {
  types: {
    heading: "Types",
    links: "Links between types",
    legend: "Open a type to see its properties and where it comes from.",
    link: "Link",
  },
  subgraphs: {
    heading: "Subgraphs",
    links: "Bridges between subgraphs",
    legend: "Open a subgraph to see its types and links.",
    link: "Bridge",
  },
};
export type SchemaLink = {
  id: string;
  // As written ("placed_by"); shown as words.
  name: string;
  from: string;
  to: string;
  // One line under the name: "one · required", "many to one".
  facts: string;
  description?: string;
  // How it joins, in code: "Invoice.customer = Customer.id".
  code?: string;
};

function SourceLogo({ source }: { source: string }) {
  const { url, wordmark, Icon } = sourceMark(source, useCurrentTheme());
  return (
    <span className={`so-logo${wordmark ? " is-wordmark" : ""}`}>
      {url ? <img src={url} alt="" /> : <Icon size={11} aria-hidden />}
    </span>
  );
}

// Card heights are fixed so the schema lays out without measuring the DOM;
// the CSS sizes every row of a card to match (a name may take two lines).
const cardHeight = (e: SchemaEntity, lines: number) =>
  138 +
  22 * (lines - 1) +
  20 * e.members.length +
  (e.members.length > 1 || e.kind === "activity" ? 26 : 0);
const VW = 1000;
// A column of the drawn schema, in px at 100%, its card cardShare() of it:
// as wide as the page allows between these, so a schema that fits the page
// at a readable size is drawn at 100%, and a larger one is zoomed out.
const COLUMN_PX = { min: 270, max: 360 };
const named = (e: SchemaEntity) =>
  e.members.filter((m): m is SchemaMember => !("pending" in m));
const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);
// Lines a card's name needs at this card width, from average glyph widths.
function nameLines(name: string, e: SchemaEntity, cardPx: number) {
  const room =
    cardPx -
    32 -
    40 -
    24 -
    (e.members.length > 1 ? 13 + 11 * e.members.length : 0);
  return name.length * 8.4 > room ? 2 : 1;
}
type Side = "top" | "bottom" | "left" | "right";
type Box = { x: number; y: number; w: number; h: number };

type Route = {
  link: SchemaLink;
  index: number;
  sides: [Side, Side];
  desired: [number, number];
};
const gridOf = (a: Arrangement) => {
  const cols = a.cells.map((c) => c.col);
  return Math.max(Math.max(...cols) - Math.min(...cols) + 1, 3);
};
const cardShare = (grid: number) => (grid > 3 ? 0.8 : 0.74);

function layoutSchema(
  entities: SchemaEntity[],
  links: SchemaLink[],
  { hub, order, cells }: Arrangement,
  canvasPx: number,
  nameOf: (e: SchemaEntity) => string,
) {
  const ROW_GAP = 84,
    PAD_Y = 28;
  const minCol = Math.min(...cells.map((c) => c.col)),
    minRow = Math.min(...cells.map((c) => c.row));
  const used = cells.map((c) => ({ col: c.col - minCol, row: c.row - minRow }));
  const cols = Math.max(0, ...used.map((c) => c.col)) + 1,
    rows = Math.max(0, ...used.map((c) => c.row)) + 1;
  const grid = Math.max(cols, 3),
    colW = VW / grid,
    x0 = ((grid - cols) * colW) / 2,
    cardW = colW * cardShare(grid),
    cardPx = (cardW * canvasPx) / VW;
  const lines = entities.map((e) => nameLines(nameOf(e), e, cardPx));
  const heightOf = (i: number) => cardHeight(entities[i], lines[i]);
  // A row with fewer cards than columns is centred, so the schema stays balanced.
  const shift = [...Array(rows)].map((_, r) => {
    const taken = used.filter((c) => c.row === r).map((c) => c.col);
    const lo = Math.min(...taken),
      hi = Math.max(...taken);
    return taken.length === hi - lo + 1 ? (cols - 1 - lo - hi) / 2 : 0;
  });
  const rowH = [...Array(rows)].map((_, r) =>
    Math.max(
      0,
      ...entities.map((_, i) => (used[i].row === r ? heightOf(i) : 0)),
    ),
  );
  const rowTop = rowH.map(
    (_, r) => PAD_Y + rowH.slice(0, r).reduce((sum, h) => sum + h + ROW_GAP, 0),
  );
  const height = rowTop[rows - 1] + rowH[rows - 1] + PAD_Y;
  const boxes = new Map<
    string,
    Box & { col: number; row: number; at: number; lines: number }
  >();
  entities.forEach((e, i) => {
    const { col, row } = used[i],
      h = heightOf(i),
      at = col + shift[row];
    boxes.set(e.id, {
      col,
      row,
      at,
      lines: lines[i],
      x: x0 + at * colW + (colW - cardW) / 2,
      y: rowTop[row] + (rowH[row] - h) / 2,
      w: cardW,
      h,
    });
  });
  const occupied = new Set(used.map((c) => `${c.col}:${c.row}`));
  const routes: Route[] = [];
  links.forEach((link, index) => {
    const a = boxes.get(link.from),
      b = boxes.get(link.to);
    if (!a || !b) return;
    if (link.from === link.to) {
      routes.push({
        link,
        index,
        sides: ["right", "right"],
        desired: [0.3, 0.7],
      });
      return;
    }
    const dc = b.col - a.col,
      dr = b.row - a.row,
      toward = (d: number) => (d === 0 ? 0.5 : d < 0 ? 0.24 : 0.76);
    if (dr !== 0)
      routes.push({
        link,
        index,
        sides: dr > 0 ? ["bottom", "top"] : ["top", "bottom"],
        desired: [toward(b.at - a.at), toward(a.at - b.at)],
      });
    else {
      const blocked = [...Array(Math.abs(dc) - 1)].some((_, k) =>
        occupied.has(`${a.col + Math.sign(dc) * (k + 1)}:${a.row}`),
      );
      routes.push({
        link,
        index,
        sides: blocked
          ? ["top", "top"]
          : dc > 0
            ? ["right", "left"]
            : ["left", "right"],
        desired: blocked ? [toward(dc), toward(-dc)] : [0.5, 0.5],
      });
    }
  });
  // Spread the links that share a card side so they meet it at distinct ports.
  const ports = new Map<string, number>();
  const bySide = new Map<
    string,
    { key: string; desired: number; other: number; index: number }[]
  >();
  for (const r of routes)
    ([0, 1] as const).forEach((end) => {
      const own = end ? r.link.to : r.link.from,
        other = boxes.get(end ? r.link.from : r.link.to)!,
        side = r.sides[end],
        list = bySide.get(`${own}|${side}`) || [];
      list.push({
        key: `${r.index}:${end}`,
        desired: r.desired[end],
        other:
          side === "top" || side === "bottom"
            ? other.x + other.w / 2
            : other.y + other.h / 2,
        index: r.index,
      });
      bySide.set(`${own}|${side}`, list);
    });
  for (const [key, list] of bySide) {
    const vertical = /\|(left|right)$/.test(key),
      sep = vertical ? 0.22 : 0.17,
      lo = vertical ? 0.25 : 0.14,
      hi = 1 - lo;
    list.sort(
      (a, b) => a.other - b.other || a.desired - b.desired || a.index - b.index,
    );
    const t = list.map((p) => p.desired);
    if (list.length > 1 && (list.length - 1) * sep > hi - lo)
      t.forEach((_, i) => (t[i] = lo + ((hi - lo) * i) / (list.length - 1)));
    else {
      for (let i = 1; i < t.length; i++) t[i] = Math.max(t[i], t[i - 1] + sep);
      t[t.length - 1] = Math.min(t[t.length - 1], hi);
      for (let i = t.length - 2; i >= 0; i--)
        t[i] = Math.min(t[i], t[i + 1] - sep);
      t[0] = Math.max(t[0], lo);
    }
    list.forEach((p, i) => ports.set(p.key, t[i]));
  }
  const at = (b: Box, side: Side, t: number): Point =>
    side === "top"
      ? [b.x + b.w * t, b.y]
      : side === "bottom"
        ? [b.x + b.w * t, b.y + b.h]
        : side === "left"
          ? [b.x, b.y + b.h * t]
          : [b.x + b.w, b.y + b.h * t];
  const bezier = (p: Point[], t: number): Point => {
    const u = 1 - t;
    return [0, 1].map(
      (k) =>
        u * u * u * p[0][k] +
        3 * u * u * t * p[1][k] +
        3 * u * t * t * p[2][k] +
        t * t * t * p[3][k],
    ) as Point;
  };
  const pills: Box[] = [];
  const cards = [...boxes.values()];
  const reveal = new Map(order.map((i, k) => [entities[i].id, k]));
  const edges = routes.map((r) => {
    const a = boxes.get(r.link.from)!,
      b = boxes.get(r.link.to)!,
      start = at(a, r.sides[0], ports.get(`${r.index}:0`)!),
      tip = at(b, r.sides[1], ports.get(`${r.index}:1`)!),
      arrow = 7,
      step: Point =
        r.sides[1] === "top"
          ? [0, -arrow]
          : r.sides[1] === "bottom"
            ? [0, arrow]
            : r.sides[1] === "left"
              ? [-arrow, 0]
              : [arrow, 0],
      end: Point = [tip[0] + step[0], tip[1] + step[1]];
    const self = r.link.from === r.link.to;
    let c1: Point, c2: Point;
    if (self) {
      c1 = [start[0] + 52, start[1]];
      c2 = [end[0] + 45, end[1]];
    } else if (r.sides[0] === "top" && r.sides[1] === "top") {
      const lift = ROW_GAP * 0.55;
      c1 = [start[0], start[1] - lift];
      c2 = [end[0], end[1] - lift];
    } else if (r.sides[0] === "left" || r.sides[0] === "right") {
      const half = (end[0] - start[0]) / 2;
      c1 = [start[0] + half, start[1]];
      c2 = [end[0] - half, end[1]];
    } else {
      const half = (end[1] - start[1]) / 2;
      c1 = [start[0], start[1] + half];
      c2 = [end[0], end[1] - half];
    }
    const curve = [start, c1, c2, end];
    let length = 0;
    for (let k = 1; k <= 16; k++) {
      const p = bezier(curve, (k - 1) / 16),
        q = bezier(curve, k / 16);
      length += Math.hypot(q[0] - p[0], q[1] - p[1]);
    }
    // Nudge the label along the curve when it would sit on another label or card.
    const pw = ((r.link.name.length * 6.3 + 22) * VW) / canvasPx,
      ph = 22;
    const overlaps = (p: Point) =>
      [...pills, ...cards].some(
        (o) =>
          p[0] - pw / 2 < o.x + o.w + 4 &&
          p[0] + pw / 2 > o.x - 4 &&
          p[1] - ph / 2 < o.y + o.h + 4 &&
          p[1] + ph / 2 > o.y - 4,
      );
    // Parallel links share a corridor, so also try beside the line, not just along it.
    const across: Point =
      self || r.sides[0] === "top" || r.sides[0] === "bottom"
        ? [pw / 2 + 6, 0]
        : [0, ph / 2 + 5];
    const mid =
      [
        [0.5, 0],
        [0.4, 0],
        [0.6, 0],
        [0.5, 1],
        [0.5, -1],
        [0.32, 0],
        [0.68, 0],
        [0.4, 1],
        [0.6, -1],
      ]
        .map(([t, k]): Point => {
          const p = bezier(curve, t);
          return [p[0] + across[0] * k, p[1] + across[1] * k];
        })
        .find((p) => !overlaps(p)) || bezier(curve, 0.5);
    pills.push({ x: mid[0] - pw / 2, y: mid[1] - ph / 2, w: pw, h: ph });
    const [s1, s2] =
      Math.abs(step[0]) > 0
        ? [
            [0, 4.5],
            [0, -4.5],
          ]
        : [
            [4.5, 0],
            [-4.5, 0],
          ];
    return {
      link: r.link,
      path: `M${start.join(" ")}C${c1.join(" ")} ${c2.join(" ")} ${end.join(" ")}`,
      arrow: `M${end[0] + s1[0]} ${end[1] + s1[1]}L${tip.join(" ")}L${end[0] + s2[0]} ${end[1] + s2[1]}Z`,
      mid,
      length: Math.ceil(length * 1.4 + 20),
      // Once the later of its two cards is on its way.
      at: entrance(
        Math.max(reveal.get(r.link.from)!, reveal.get(r.link.to)!),
        order.length,
      ),
    };
  });
  return {
    height,
    hub: entities[hub]?.id,
    boxes,
    edges,
    cardPx,
  };
}

const words = (s: string) => s.replace(/_/g, " ");

// How tall the frame may grow: the viewport less the page's head, within
// bounds. The viewport is `--hf-viewport-height` where it is a length (a page
// preview's virtual page), else the window (its `100dvh`), as ontology.css's
// tour frame has it.
const frameMax = (el: Element) => {
  const token = getComputedStyle(el)
    .getPropertyValue("--hf-viewport-height")
    .trim();
  const viewport = token.endsWith("px")
    ? parseFloat(token)
    : window.innerHeight;
  return Math.max(320, Math.min(900, viewport - 200));
};
// A button's or key's zoom step, about the frame's centre.
const STEP = 1.25;
// How the schema moves on its own (.agents/skills/drag-physics): a
// critically damped spring of .36 s for a glide or a snap back, and a
// throw's momentum losing 0.2% of itself each millisecond.
const OMEGA = (2 * Math.PI) / 0.36,
  RATE = 0.998;

type Gesture = {
  // The view the drag started from (unbanded) and the pointers' centre then.
  start: View;
  from: Point;
  spread?: number;
  // Past 4px: the click it ends with is swallowed.
  moved: boolean;
  // The centre's path, for the release's velocity: [ms, x, y].
  samples: [number, number, number][];
};

/**
 * The schema's frame: the drawn schema (`size` at 100%) fitted in it, then
 * moved by dragging (a card or pill too: a drag never opens one), scrolling
 * and the arrow keys, and zoomed by pinching, Ctrl or ⌘ and scrolling, its
 * buttons and + and -. It fills the frame, fitted, until the reader moves
 * it; Fit (or 0), and any change of the frame's size (the window's), fit it
 * again. A scroll it can't move by (the schema's edge is in view) scrolls
 * the page, and so does a finger along an axis it can't move on. The frame
 * is as tall as the schema fitted to its width, at most the window less the
 * page's head, and keeps the zoom toolbar's strip clear at rest.
 *
 * A drag follows the finger 1:1 and rubber-bands past the schema's limits;
 * let go, it glides on its momentum and springs back inside. Buttons, keys
 * and focus glide too. Each motion is drawn straight onto the stage, frame
 * by frame, and can be caught mid-flight; the view is kept in state only
 * where it comes to rest.
 */
function SchemaFrame({ size, children }: { size: Size; children: ReactNode }) {
  const frame = useRef<HTMLDivElement>(null),
    stage = useRef<HTMLDivElement>(null),
    preview = usePreview();
  const [port, setPort] = useState<Size | null>(null),
    lastPort = useRef<Size | null>(null);
  // Where the schema rests: null while fitted.
  const [moved, setMoved] = useState<View | null>(null);
  const view = port
    ? moved
      ? clamp(moved, size, port)
      : fit(size, port)
    : null;
  const live = useRef({ view, port });
  useLayoutEffect(() => {
    live.current = { view, port };
  });
  // What is on screen, and whether a drag or a motion is moving it (then
  // it, not a render, draws the stage).
  const drawn = useRef<View | null>(null),
    motion = useRef(0),
    owned = useRef(false);
  const paint = (v: View) => {
    drawn.current = v;
    const s = stage.current,
      f = frame.current;
    // Whole device pixels: a stage at a fractional offset draws its cards'
    // text between pixels, soft wherever the browser composites them.
    const px = (n: number) =>
      Math.round(n * devicePixelRatio) / devicePixelRatio;
    if (s)
      s.style.transform = `translate(${px(v.x)}px, ${px(v.y)}px) scale(${v.k})`;
    if (f) {
      f.style.backgroundPosition = `${v.x}px ${v.y}px`;
      f.style.backgroundSize = `${20 * v.k}px ${20 * v.k}px`;
    }
  };
  useLayoutEffect(() => {
    if (view && !owned.current) paint(view);
  }, [view?.x, view?.y, view?.k]);
  // Stops whatever moves the schema, where it is now.
  const stop = () => {
    cancelAnimationFrame(motion.current);
    motion.current = 0;
    owned.current = false;
    return drawn.current;
  };
  // Comes to rest at `v` (null: fitted), drawn at once.
  const settle = (v: View | null) => {
    const { port } = live.current;
    stop();
    setMoved(v);
    if (port) paint(v ? clamp(v, size, port) : fit(size, port));
  };
  // Runs `step` each frame (it says whether to go on), then rests where
  // `rest` says once it has stopped.
  const animate = (step: (dt: number) => boolean, rest: () => View | null) => {
    stop();
    owned.current = true;
    let last = performance.now();
    const tick = (now: number) => {
      const dt = Math.min(64, now - last);
      last = now;
      if (step(dt)) motion.current = requestAnimationFrame(tick);
      else settle(rest());
    };
    motion.current = requestAnimationFrame(tick);
  };
  // Under reduced motion a move past what the drag showed doesn't travel:
  // it fades out where it is and in where it lands.
  const dissolve = (rest: View | null) => {
    const s = stage.current;
    if (!s) return settle(rest);
    owned.current = true;
    s.animate({ opacity: [1, 0] }, { duration: 75 }).onfinish = () => {
      settle(rest);
      s.animate({ opacity: [0, 1] }, { duration: 75 });
    };
  };
  // Glides to `rest` (null: fitted) from wherever the schema is.
  const glideTo = (rest: View | null) => {
    const { port } = live.current,
      from = stop();
    if (!port) return;
    const to = rest ? clamp(rest, size, port) : fit(size, port);
    if (preview || !from || reducedMotion()) return settle(rest);
    // The toolbar's zoom names where it goes.
    setMoved(rest);
    const at = { ...from },
      speed = { x: 0, y: 0, k: 0 };
    animate(
      (dt) => {
        for (const p of ["x", "y", "k"] as const)
          [at[p], speed[p]] = damp(at[p], speed[p], to[p], dt, OMEGA);
        paint(at);
        return (
          Math.abs(at.x - to.x) + Math.abs(at.y - to.y) > 0.3 ||
          Math.abs(at.k - to.k) > 0.0005
        );
      },
      () => rest,
    );
  };
  // Where a glide in flight is going, else where the schema rests: a
  // second press goes on from the first.
  const aim = () => live.current.view;
  const go = (next: View) => {
    const { port } = live.current;
    if (port) glideTo(clamp(next, size, port));
  };
  const zoomBy = (r: number) => {
    const view = aim(),
      { port } = live.current;
    if (view && port) go(zoomAt(view, view.k * r, [port.w / 2, port.h / 2]));
  };
  // Let go at `from`, moving at `v` px/s: on its momentum while inside its
  // limits, springing back inside once past them, then at rest.
  const release = (from: View, v: Point) => {
    const { port } = live.current;
    if (!port) return;
    const rest = clamp(from, size, port);
    if (preview) return settle(rest);
    if (reducedMotion())
      return rest.x === from.x && rest.y === from.y
        ? settle(rest)
        : dissolve(rest);
    const at = { ...from },
      speed = { x: v[0], y: v[1] },
      lim = limits(from.k, size, port);
    // Where its momentum carries it, inside its limits: what a key or a
    // button pressed mid-glide goes on from (aim).
    const carry = -1 / Math.log(RATE) / 1000;
    setMoved(
      clamp(
        { x: from.x + v[0] * carry, y: from.y + v[1] * carry, k: from.k },
        size,
        port,
      ),
    );
    animate(
      (dt) => {
        let going = false;
        for (const p of ["x", "y"] as const) {
          const [lo, hi] = lim[p];
          if (at[p] < lo || at[p] > hi)
            [at[p], speed[p]] = damp(
              at[p],
              speed[p],
              at[p] < lo ? lo : hi,
              dt,
              OMEGA,
            );
          else {
            speed[p] *= RATE ** dt;
            at[p] += (speed[p] * dt) / 1000;
          }
          going ||=
            Math.abs(speed[p]) > 8 || at[p] < lo - 0.3 || at[p] > hi + 0.3;
        }
        paint(at);
        return going;
      },
      // Where it came to rest, read once it has.
      () => clamp(at, size, port),
    );
  };
  useEffect(() => () => cancelAnimationFrame(motion.current), []);

  useLayoutEffect(() => {
    const el = frame.current;
    if (!el) return;
    const measure = () => {
      const w = el.clientWidth,
        k = Math.min(ZOOM.max, (w - 2 * PAD) / size.w),
        next = {
          w,
          h: Math.min(frameMax(el), Math.ceil(size.h * k + 2 * PAD + TOOLBAR)),
        },
        last = lastPort.current;
      // The same size changes nothing: a page preview measures it again each
      // time it shows the page (../../shell/page-preview.tsx).
      if (last && last.w === next.w && last.h === next.h) return;
      // A frame of another size fits the schema again, moved or not.
      if (last) {
        stop();
        setMoved(null);
      }
      lastPort.current = next;
      setPort(next);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    window.addEventListener("resize", measure);
    return () => {
      observer.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, [size.w, size.h]);
  // Scrolls pan, or with Ctrl or ⌘ (a trackpad's pinch too) zoom. A native
  // listener: React's wheel listeners are passive, so can't keep the page
  // from scrolling.
  useEffect(() => {
    const el = frame.current;
    if (!el) return;
    const wheel = (e: WheelEvent) => {
      const { port } = live.current,
        // A scroll catches a glide, or a press that caught one, where it is.
        view = (owned.current && drawn.current) || live.current.view;
      // A drag holds the schema; a press that hasn't moved yet doesn't.
      if (!view || !port || gesture.current?.moved) return;
      const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? port.h : 1;
      if (e.ctrlKey || e.metaKey) {
        e.preventDefault();
        const box = el.getBoundingClientRect(),
          dy = Math.max(-100, Math.min(100, e.deltaY * unit));
        settle(
          zoomAt(view, view.k * Math.exp(-dy * 0.005), [
            e.clientX - box.left,
            e.clientY - box.top,
          ]),
        );
        // A press still held drags on from here.
        if (gesture.current) begin();
        return;
      }
      const next = clamp(
        { x: view.x - e.deltaX * unit, y: view.y - e.deltaY * unit, k: view.k },
        size,
        port,
      );
      if (next.x === view.x && next.y === view.y) return;
      e.preventDefault();
      settle(next);
      if (gesture.current) begin();
    };
    // A second finger's touches are the frame's pinch: the browser takes
    // none of them for a pan, whichever ways one finger may scroll the page.
    const touch = (e: TouchEvent) => {
      if (e.touches.length > 1 && e.cancelable) e.preventDefault();
    };
    el.addEventListener("wheel", wheel, { passive: false });
    el.addEventListener("touchstart", touch, { passive: false });
    el.addEventListener("touchmove", touch, { passive: false });
    return () => {
      el.removeEventListener("wheel", wheel);
      el.removeEventListener("touchstart", touch);
      el.removeEventListener("touchmove", touch);
    };
  }, [size.w, size.h]);

  // One pointer drags, two pinch; a drag past 4px swallows the click it
  // ends with. The frame is measured once a gesture, never per move.
  const pointers = useRef(new Map<number, Point>()),
    gesture = useRef<Gesture | null>(null),
    origin = useRef<Point>([0, 0]),
    // The gesture caught the schema moving: it rests where it was caught.
    caught = useRef(false),
    dragged = useRef(false),
    [panning, setPanning] = useState(false);
  const at = (e: { clientX: number; clientY: number }): Point => [
    e.clientX - origin.current[0],
    e.clientY - origin.current[1],
  ];
  const centre = (): Point => {
    const ps = [...pointers.current.values()];
    return [
      ps.reduce((s, p) => s + p[0], 0) / ps.length,
      ps.reduce((s, p) => s + p[1], 0) / ps.length,
    ];
  };
  // What a drag shows at `v`: rubber-banded past the schema's limits.
  const banded = (v: View): View => {
    const { port } = live.current;
    if (!port) return v;
    const { x, y } = limits(v.k, size, port);
    return {
      x: band(v.x, x[0], x[1], port.w),
      y: band(v.y, y[0], y[1], port.h),
      k: v.k,
    };
  };
  // A gesture starts, or goes on with another number of pointers, from
  // where the schema is drawn: a glide is caught where it is.
  const begin = () => {
    const ps = [...pointers.current.values()],
      { port } = live.current,
      shown = stop() ?? live.current.view;
    if (!shown || !port || !ps.length) return (gesture.current = null);
    owned.current = true;
    const { x, y } = limits(shown.k, size, port),
      from = centre();
    gesture.current = {
      start: {
        x: unband(shown.x, x[0], x[1], port.w),
        y: unband(shown.y, y[0], y[1], port.h),
        k: shown.k,
      },
      from,
      spread:
        ps.length > 1
          ? Math.hypot(ps[0][0] - ps[1][0], ps[0][1] - ps[1][1])
          : undefined,
      moved: gesture.current?.moved ?? false,
      samples: ps.length > 1 ? [] : [[performance.now(), ...from]],
    };
  };
  // A pointer lifts, is cancelled, or loses its capture (then like a
  // cancel: no momentum, and back inside the limits).
  const end = (e: { pointerId: number; type: string }) => {
    if (!pointers.current.delete(e.pointerId)) return;
    const g = gesture.current;
    dragged.current = !!g?.moved;
    if (pointers.current.size) return begin();
    gesture.current = null;
    setPanning(false);
    const shown = drawn.current;
    // A click moved nothing.
    if (!g || !shown || (!g.moved && !caught.current))
      return void (owned.current = false);
    // A finger the browser took for the page's scroll, or a pinch, leaves
    // no momentum; nor does a drag let go past a limit: it springs back.
    const { port } = live.current,
      now = performance.now(),
      past =
        !!port &&
        (() => {
          const r = clamp(shown, size, port);
          return r.x !== shown.x || r.y !== shown.y;
        })(),
      v: Point =
        e.type !== "pointerup" || past || g.samples.length < 2
          ? [0, 0]
          : [
              velocity(
                g.samples.map(([t, x]) => [t, x]),
                now,
              ),
              velocity(
                g.samples.map(([t, , y]) => [t, y]),
                now,
              ),
            ];
    release(shown, v);
  };
  // A press let go outside the frame before it became a drag (nothing has
  // captured it yet) ends there too, so no gesture is left held.
  useEffect(() => {
    const up = (e: PointerEvent) => {
      if (pointers.current.has(e.pointerId)) end(e);
    };
    window.addEventListener("pointerup", up);
    window.addEventListener("pointercancel", up);
    return () => {
      window.removeEventListener("pointerup", up);
      window.removeEventListener("pointercancel", up);
    };
  }, [size.w, size.h]);
  // Which ways a finger moves the schema: along any other, the page scrolls
  // (touch-action, read as a touch starts).
  const can = view && port ? pans(view.k, size, port) : null;

  return (
    <div
      ref={frame}
      className={cx(
        "so-frame",
        panning && "is-panning",
        can?.x && "is-pan-x",
        can?.y && "is-pan-y",
      )}
      style={port ? { height: port.h } : undefined}
      role="group"
      aria-label="Schema: drag to move, pinch or Ctrl and scroll to zoom"
      tabIndex={0}
      onPointerDown={(e) => {
        if (e.pointerType === "mouse" && e.button !== 0) return;
        if ((e.target as HTMLElement).closest(".so-toolbar")) return;
        dragged.current = false;
        // A new gesture: drop pointers released outside the frame.
        if (e.isPrimary) {
          caught.current = owned.current;
          pointers.current.clear();
          gesture.current = null;
          const box = frame.current!.getBoundingClientRect();
          origin.current = [box.left, box.top];
        }
        pointers.current.set(e.pointerId, at(e));
        begin();
      }}
      onPointerMove={(e) => {
        const g = gesture.current;
        if (!g || !pointers.current.has(e.pointerId)) return;
        pointers.current.set(e.pointerId, at(e));
        const ps = [...pointers.current.values()],
          c = centre();
        if (ps.length < 2) {
          g.samples.push([e.timeStamp || performance.now(), ...c]);
          if (g.samples.length > 24) g.samples.shift();
        }
        // Under 4px it is still a click on a card or pill; past it, a drag,
        // which moves from where it crossed, so nothing jumps.
        if (!g.moved) {
          if (
            ps.length < 2 &&
            Math.hypot(c[0] - g.from[0], c[1] - g.from[1]) < 4
          )
            return;
          g.moved = true;
          g.from = c;
          setPanning(true);
        }
        if (!frame.current!.hasPointerCapture(e.pointerId))
          frame.current!.setPointerCapture(e.pointerId);
        const panned = {
          x: g.start.x + c[0] - g.from[0],
          y: g.start.y + c[1] - g.from[1],
          k: g.start.k,
        };
        paint(
          banded(
            g.spread && ps.length > 1
              ? zoomAt(
                  panned,
                  g.start.k *
                    (Math.hypot(ps[0][0] - ps[1][0], ps[0][1] - ps[1][1]) /
                      g.spread),
                  c,
                )
              : panned,
          ),
        );
      }}
      onPointerUp={end}
      onPointerCancel={end}
      // The frame's own capture only: a touch's implicit capture by the
      // card it pressed is lost as the frame takes it.
      onLostPointerCapture={(e) => {
        if (e.target === e.currentTarget) end(e);
      }}
      onClickCapture={(e) => {
        if (!dragged.current) return;
        dragged.current = false;
        e.preventDefault();
        e.stopPropagation();
      }}
      onDragStart={(e) => e.preventDefault()}
      onFocus={(e) => {
        // A card or pill the keyboard reaches comes into view.
        const view = aim(),
          { port } = live.current,
          shown = drawn.current,
          target = e.target as HTMLElement;
        if (!view || !port || !shown || target === frame.current) return;
        if (!target.matches(":focus-visible")) return;
        const el = target.closest<HTMLElement>(".so-node") ?? target,
          box = el.getBoundingClientRect(),
          on = stage.current!.getBoundingClientRect();
        const next = reveal(
          view,
          {
            x: (box.left - on.left) / shown.k,
            y: (box.top - on.top) / shown.k,
            w: box.width / shown.k,
            h: box.height / shown.k,
          },
          port,
        );
        if (next.x !== view.x || next.y !== view.y) go(next);
      }}
      onKeyDown={(e) => {
        if (e.target !== e.currentTarget || e.metaKey || e.ctrlKey || e.altKey)
          return;
        const view = aim();
        if (!view) return;
        const pan: Record<string, Point> = {
          ArrowLeft: [60, 0],
          ArrowRight: [-60, 0],
          ArrowUp: [0, 60],
          ArrowDown: [0, -60],
        };
        if (e.key === "+" || e.key === "=") zoomBy(STEP);
        else if (e.key === "-") zoomBy(1 / STEP);
        else if (e.key === "0") glideTo(null);
        else if (pan[e.key])
          go({ ...view, x: view.x + pan[e.key][0], y: view.y + pan[e.key][1] });
        else return;
        e.preventDefault();
      }}
    >
      <div
        ref={stage}
        className="so-stage"
        style={{
          width: size.w,
          height: size.h,
          ...(view ? {} : { visibility: "hidden" }),
        }}
      >
        {children}
      </div>
      {view && (
        <div className="so-toolbar" role="toolbar" aria-label="Zoom">
          <IconButton
            size="sm"
            icon={Minus}
            label="Zoom out"
            disabled={view.k <= ZOOM.min}
            onClick={() => zoomBy(1 / STEP)}
          />
          <span className="so-zoom" aria-live="polite">
            {Math.round(view.k * 100)}%
          </span>
          <IconButton
            size="sm"
            icon={Plus}
            label="Zoom in"
            disabled={view.k >= ZOOM.max}
            onClick={() => zoomBy(STEP)}
          />
          <span className="so-toolbar-sep" aria-hidden />
          <IconButton
            size="sm"
            icon={Maximize}
            label="Fit the schema in view"
            disabled={!moved}
            onClick={() => glideTo(null)}
          />
        </div>
      )}
    </div>
  );
}

export function OntologySchema({
  entities,
  links,
  entityHref,
  onOpen,
  cards = "types",
}: {
  entities: SchemaEntity[];
  links: SchemaLink[];
  entityHref?: (e: SchemaEntity) => string | undefined;
  // A card's link was followed.
  onOpen?: (e: SchemaEntity) => void;
  // Subgraphs: the cards' own words, and no line of tables and sources.
  cards?: Cards;
}) {
  const uid = useId();
  // The page's width, which the drawn schema takes when its cards stay readable.
  const root = useRef<HTMLDivElement>(null),
    [room, setRoom] = useState(0);
  useLayoutEffect(() => {
    const el = root.current;
    if (!el) return;
    const measure = () => setRoom(el.clientWidth);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  // The cards' cells follow the schema's structure alone: the same cards and
  // links, whatever has since been read about them, are never arranged again.
  const structure = JSON.stringify([
    entities.map((e) => [e.id, e.kind]),
    links.map((l) => [l.from, l.to]),
  ]);
  const arrangement = useMemo(
    () => (entities.length ? arrange(entities, links) : null),
    [structure],
  );
  const drawn = useMemo(() => {
    if (!arrangement || !room) return null;
    const grid = gridOf(arrangement),
      width = Math.max(
        grid * COLUMN_PX.min,
        Math.min(grid * COLUMN_PX.max, room - 2 * PAD),
      );
    return {
      width,
      order: arrangement.order.map((i) => entities[i].id),
      ...layoutSchema(entities, links, arrangement, width, (e) => e.name),
    };
  }, [arrangement, entities, links, room]);
  // Hub first, then outward: the order cards are revealed and read.
  const order = drawn?.order ?? [];
  const entity = new Map(entities.map((e) => [e.id, e]));
  const nameOf = (id: string) => entity.get(id)?.name || id;
  // The card or link hovered or focused (its tip goes with the pointer).
  // Marked on the elements themselves (data-hot on what lights up, data-lit
  // on the layers whose other links dim), not in state: no pointer move
  // renders the schema again, however large it is.
  const nodes = useRef<HTMLUListElement>(null),
    edges = useRef<SVGSVGElement>(null),
    pills = useRef<HTMLDivElement>(null),
    active = useRef<{ card: string } | { link: string } | null>(null);
  const light = (next: typeof active.current) => {
    active.current = next;
    if (!drawn || !nodes.current || !edges.current || !pills.current) return;
    const card = next && "card" in next ? next.card : undefined,
      link = next && "link" in next ? next.link : undefined,
      ends = new Set(card === undefined ? [] : [card]);
    // Each layer's children are drawn.edges (or drawn.order), in order.
    for (const [i, { link: l }] of drawn.edges.entries()) {
      const hot = l.id === link || l.from === card || l.to === card;
      edges.current.children[i].toggleAttribute("data-hot", hot);
      pills.current.children[i].toggleAttribute("data-hot", hot);
      if (l.id === link) ends.add(l.from).add(l.to);
    }
    for (const [i, id] of drawn.order.entries())
      nodes.current.children[i].toggleAttribute("data-hot", ends.has(id));
    for (const layer of [edges.current, pills.current])
      layer.toggleAttribute("data-lit", next !== null);
  };
  // What is drawn anew under a resting pointer lights as it did, unless it
  // is no longer drawn (a subgraph's card, opened): it says nothing as it goes.
  useLayoutEffect(() => {
    const was = active.current;
    light(
      was &&
        drawn &&
        !("card" in was
          ? drawn.order.includes(was.card)
          : drawn.edges.some((e) => e.link.id === was.link))
        ? null
        : was,
    );
  }, [drawn]);
  const tables = new Set(
    entities.flatMap((e) => e.members.map((m) => m.tableId)),
  ).size;
  const sources = [
      ...new Set(entities.flatMap((e) => named(e).map((m) => m.source))),
    ],
    pending = entities.some((e) => named(e).length < e.members.length);
  const copy = WORDS[cards];

  return (
    <div ref={root} className="so-view is-readonly">
      {cards === "types" && (
        <div className="so-stats">
          <span className="so-stack" aria-hidden>
            {pending ? (
              <Skeleton width={24} height={24} />
            ) : (
              sources.map((s) => <SourceLogo key={s} source={s} />)
            )}
          </span>
          <span>
            {tables > 0 && (
              <>
                {plural(tables, "table")} from{" "}
                {pending ? (
                  <>
                    <Skeleton width="4em" />
                    <span className="so-sr">sources</span>
                  </>
                ) : (
                  plural(sources.length, "source")
                )}
                , condensed into{" "}
              </>
            )}
            <strong>
              {plural(
                // A type only reached isn't one of the schema's own.
                entities.filter((e) => e.kind === "record").length,
                "type",
              )}
            </strong>
            {links.length > 0 && ` and ${plural(links.length, "link")}`}
          </span>
        </div>
      )}

      {drawn && (
        <section
          className="so-canvas"
          aria-labelledby={`${uid}-schema`}
          style={
            {
              "--so-card": `${ENTRANCE.card}ms`,
              "--so-line-in": `${ENTRANCE.line}ms`,
              "--so-arrow": `${ENTRANCE.arrow}ms`,
              "--so-pill": `${ENTRANCE.pill}ms`,
            } as CSSProperties
          }
        >
          <h2 id={`${uid}-schema`} className="so-sr">
            {copy.heading}
          </h2>
          <SchemaFrame size={{ w: drawn.width, h: drawn.height }}>
            <svg
              ref={edges}
              className="so-edges"
              viewBox={`0 0 ${VW} ${drawn.height}`}
              preserveAspectRatio="none"
              aria-hidden
            >
              {drawn.edges.map((e) => (
                <g
                  key={e.link.id}
                  className="so-edge"
                  style={
                    {
                      "--len": e.length,
                      "--at-line": `${e.at.line}ms`,
                      "--at-arrow": `${e.at.arrow}ms`,
                    } as CSSProperties
                  }
                >
                  <path
                    className="so-line"
                    d={e.path}
                    vectorEffect="non-scaling-stroke"
                  />
                  <path className="so-arrow" d={e.arrow} />
                </g>
              ))}
            </svg>
            <ul ref={nodes} className="so-nodes">
              {order.map((id, index) => {
                const e = entity.get(id)!,
                  box = drawn.boxes.get(id)!,
                  isMerged = e.members.length > 1,
                  href = entityHref?.(e),
                  known = named(e);
                return (
                  <li
                    key={id}
                    className={[
                      "so-node",
                      isMerged ? "is-merged" : "",
                      e.kind === "activity" ? "is-activity" : "",
                      id === order[0] ? "is-hub" : "",
                      box.x + box.w / 2 > VW * 0.6 ? "is-right" : "",
                    ].join(" ")}
                    style={
                      {
                        left: `${box.x / 10}%`,
                        top: box.y,
                        width: `${box.w / 10}%`,
                        height: box.h,
                        "--lines": box.lines,
                        "--at": `${entrance(index, order.length).card}ms`,
                      } as CSSProperties
                    }
                    onMouseEnter={() => light({ card: id })}
                    onMouseLeave={() => light(null)}
                    onFocus={() => light({ card: id })}
                    onBlur={() => light(null)}
                  >
                    <div className="so-node-head">
                      <h3>
                        {href ? (
                          <Link
                            className="so-name"
                            to={href}
                            onClick={onOpen && (() => onOpen(e))}
                          >
                            <span title={e.name}>{e.name}</span>
                          </Link>
                        ) : (
                          <span className="so-name">
                            <span title={e.name}>{e.name}</span>
                          </span>
                        )}
                      </h3>
                      {isMerged && (
                        <span
                          className="so-stack so-node-stack"
                          title={
                            known.length === e.members.length
                              ? `From ${known.map((m) => m.label).join(", ")}`
                              : undefined
                          }
                          aria-hidden
                        >
                          {[...new Set(known.map((m) => m.source))].map((s) => (
                            <SourceLogo key={s} source={s} />
                          ))}
                        </span>
                      )}
                    </div>
                    <p className="so-meta">
                      {e.rows > 0 && <>{plural(e.rows, "row")} · </>}
                      {e.meta !== undefined ? (
                        <span title={e.meta}>{e.meta}</span>
                      ) : e.key ? (
                        <>
                          key <code>{e.key}</code>
                        </>
                      ) : (
                        "identified by its name"
                      )}
                    </p>
                    <p className="so-desc" title={e.description || undefined}>
                      {e.description || (
                        <span className="so-fields">
                          {e.properties.slice(0, 6).join(", ")}
                        </span>
                      )}
                    </p>
                    <div className="so-members">
                      {e.kind === "activity" && (
                        <div className="so-tags">
                          <span className="so-kind">{e.tag}</span>
                        </div>
                      )}
                      {isMerged && (
                        <div className="so-tags">
                          <span className="so-merged">
                            <GitMerge size={12} aria-hidden /> Merged from{" "}
                            {e.members.length} tables
                          </span>
                        </div>
                      )}
                      <ul aria-label={`${e.name} sources`}>
                        {e.members.map((m) =>
                          "pending" in m ? (
                            <li key={m.id}>
                              <span className="so-sr">Loading its name</span>
                              <Skeleton width={16} height={16} />
                              <Skeleton width="45%" />
                            </li>
                          ) : (
                            <li key={m.id}>
                              <SourceLogo source={m.source} />
                              <span className="so-table">{m.table}</span>
                              <span className="so-source" title={m.label}>
                                {m.label}
                              </span>
                            </li>
                          ),
                        )}
                      </ul>
                    </div>
                  </li>
                );
              })}
            </ul>
            <div
              ref={pills}
              className="so-pills"
              role="group"
              aria-label={copy.links}
            >
              {drawn.edges.map((e) => {
                const l = e.link,
                  from = nameOf(l.from),
                  to = nameOf(l.to);
                return (
                  <button
                    type="button"
                    key={l.id}
                    className="so-pill"
                    style={
                      {
                        left: `${e.mid[0] / 10}%`,
                        top: e.mid[1],
                        "--at": `${e.at.pill}ms`,
                      } as CSSProperties
                    }
                    aria-label={`${from} ${words(l.name)} ${to}`}
                    aria-describedby={`${uid}-l-${l.id}`}
                    onMouseEnter={() => light({ link: l.id })}
                    onMouseLeave={() => light(null)}
                    onFocus={() => light({ link: l.id })}
                    onBlur={() => light(null)}
                  >
                    {sentence(words(l.name))}
                    <span
                      className="so-tip"
                      role="tooltip"
                      id={`${uid}-l-${l.id}`}
                    >
                      <strong>
                        {from} → {to}
                      </strong>{" "}
                      <span>{l.facts}</span> {l.code && <code>{l.code}</code>}{" "}
                      {l.description && <small>{l.description}</small>}
                    </span>
                  </button>
                );
              })}
            </div>
          </SchemaFrame>
          <div className="so-legend">
            <span>
              {copy.legend} Drag to move; pinch, or hold Ctrl and scroll, to
              zoom.
            </span>
            <span className="so-keys" aria-hidden>
              <span>
                <i className="so-key-line" /> {copy.link}
              </span>
              {cards === "types" && (
                <span>
                  <i className="so-key-merge" /> Merged across tables
                </span>
              )}
            </span>
          </div>
        </section>
      )}
    </div>
  );
}

/**
 * The schema's place while it is read: its line of counts, and a frame as
 * tall as most schemas' (SchemaFrame, frameMax), so what stands below hardly
 * moves as the schema arrives.
 */
export function SchemaSkeleton() {
  return (
    <div className="so-view is-readonly" role="status" aria-label="Loading">
      <div className="so-stats">
        <Skeleton width={24} height={24} />
        <Skeleton width={240} />
      </div>
      <div className="so-canvas">
        <div className="so-frame is-loading" />
        <div className="so-legend">
          <Skeleton width={280} />
        </div>
      </div>
    </div>
  );
}
