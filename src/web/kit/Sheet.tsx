import {
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type PointerEvent,
  type ReactNode,
} from "react";
import {
  RETURN,
  enterEasing,
  glide,
  project,
  reducedMotion,
  rubber,
  velocity,
} from "./motion";
import { cx } from "./util";

/** Where an open sheet rests: its visible height, a share of its container's. */
export const SHEET_RESTS = [0.5, 0.92] as const;

/**
 * Which of `stops` (offsets in px, as a sheet's translate) a sheet let go
 * at `offset` while moving at `v` px/s comes to rest at: the one nearest
 * where momentum would carry it, so a short flick down closes it and a
 * flick up from half reaches full, while the same distance slowly doesn't.
 *
 * @example
 * sheetStop(300, 1500, [0, 300, 600]) // 2: a flick down from the middle
 * sheetStop(330, 0, [0, 300, 600]) // 1: a slow nudge stays
 */
export function sheetStop(offset: number, v: number, stops: readonly number[]) {
  const to = offset + project(v);
  return stops.reduce(
    (best, s, i) => (Math.abs(s - to) < Math.abs(stops[best] - to) ? i : best),
    0,
  );
}

type Drag = {
  id: number;
  y0: number;
  from: number;
  pos: number;
  // Its height at full, for the rubber band past it.
  h: number;
  live: boolean;
  samples: [number, number][];
};

// The keys a field keeps for itself, Escape among them.
const FIELD =
  'input, textarea, select, [contenteditable]:not([contenteditable="false"])';

/**
 * A panel over the bottom of its container (the nearest positioned
 * ancestor, which should clip what overflows it), over a scrim: it slides
 * up from the edge to rest at half the container's height, and a finger or
 * pointer on its grabber (or `handle`) moves it 1:1 to nearly full height,
 * back to half, or away. Let go, it goes where its momentum points (a flick
 * down closes it) at the speed it was let go, rubber-banding past full, and
 * it can be caught again mid-flight. The grabber is a button: a press steps
 * between the rests, ↑ and ↓ step, and Escape closes it. Under reduced
 * motion it fades instead of sliding. Closed, it slides back down before
 * it unmounts, keeping what it last showed.
 */
export function Sheet({
  open,
  label,
  onClose,
  closeLabel = "Close",
  resizeLabel = "Resize",
  handle,
  className,
  children,
}: {
  open: boolean;
  // Accessible name of the panel.
  label: string;
  onClose: () => void;
  // The scrim's name (it is out of the Tab order).
  closeLabel?: string;
  // The grabber's name.
  resizeLabel?: string;
  // A selector for more of the sheet that starts a drag (its header): it
  // gets `touch-action: none` from its caller's CSS, so lists keep scrolling.
  handle?: string;
  className?: string;
  children: ReactNode;
}) {
  const kept = useRef(children),
    shownLabel = useRef(label);
  if (open) {
    kept.current = children;
    shownLabel.current = label;
  }
  const [shown, setShown] = useState(open);
  if (open && !shown) setShown(true);
  const el = useRef<HTMLElement>(null),
    veil = useRef<HTMLButtonElement>(null),
    // The rest it is at or headed for: 0 half, 1 full, -1 closed.
    target = useRef(-1),
    moves = useRef<Animation[]>([]),
    drag = useRef<Drag | null>(null),
    dragged = useRef(false);

  // Geometry, in px of translate from where it sits at full height.
  const room = () =>
    (el.current!.offsetParent as HTMLElement | null)?.clientHeight ??
    innerHeight;
  const stops = () => {
    const h = room(),
      full = SHEET_RESTS[1] * h;
    return { full, offsets: [full, full - SHEET_RESTS[0] * h, 0] as const };
  };
  const opacityAt = (offset: number) => {
    const h = room();
    return Math.min(
      1,
      Math.max(0, (SHEET_RESTS[1] * h - offset) / (SHEET_RESTS[0] * h)),
    );
  };
  // While it moves it is full height, pushed down by translate; at rest it
  // is its rest's height, so its lists end where it ends.
  const place = (offset: number) => {
    const s = el.current!;
    s.style.height = `${SHEET_RESTS[1] * 100}%`;
    s.style.translate = `0 ${offset}px`;
    s.dataset.moving = "";
    if (veil.current) veil.current.style.opacity = String(opacityAt(offset));
  };
  const settle = (i: 0 | 1) => {
    const s = el.current!;
    s.style.height = `${SHEET_RESTS[i] * 100}%`;
    s.style.translate = "";
    s.style.opacity = "";
    delete s.dataset.moving;
    s.dataset.rest = i ? "full" : "half";
    if (veil.current) veil.current.style.opacity = "";
  };
  // Stops every move where it is on screen, and says where that is.
  const stop = () => {
    const s = el.current!;
    let at = stops().offsets[target.current === 1 ? 2 : 1];
    if (moves.current.length) {
      const y = /\S+\s+(-?[\d.]+)px/.exec(getComputedStyle(s).translate);
      at = y ? +y[1] : 0;
      moves.current.forEach((a) => {
        a.onfinish = null;
        a.cancel();
      });
      moves.current = [];
    }
    s.style.opacity = "";
    return at;
  };
  // Moves from `from` to rest `to` (-1 closed): leaving at the speed it was
  // let go (`v`), on the spring when it opens, quicker on the way out.
  const go = (from: number, to: -1 | 0 | 1, v: number, how?: "in" | "out") => {
    const s = el.current!,
      { offsets } = stops(),
      end = offsets[to + 1],
      done = () => {
        moves.current = [];
        if (to === -1) setShown(false);
        else settle(to);
      };
    target.current = to;
    // Leaving, its scrim lets a click through to what is under it.
    veil.current?.toggleAttribute("data-leaving", to < 0);
    place(from);
    if (reducedMotion()) {
      // It dissolves where it is and appears where it lands.
      const out = s.animate(
        { opacity: [1, 0] },
        { duration: from === end || how === "in" ? 0 : 75, fill: "forwards" },
      );
      moves.current = [out];
      out.onfinish = () => {
        out.cancel();
        place(end);
        if (to < 0) return done();
        const back = s.animate({ opacity: [0, 1] }, { duration: 75 });
        moves.current = [back];
        back.onfinish = done;
      };
      return;
    }
    const g = glide(end - from, v),
      d = Math.max(
        240,
        Math.min(520, 160 + 7 * Math.sqrt(Math.abs(end - from))),
      ),
      { duration, easing } =
        how === "in"
          ? { duration: d, easing: enterEasing() }
          : how === "out"
            ? { duration: Math.round(d * 0.7), easing: RETURN }
            : g;
    if (!duration) return done();
    s.style.translate = `0 ${end}px`;
    const slide = s.animate(
      { translate: [`0 ${from}px`, `0 ${end}px`] },
      { duration, easing },
    );
    moves.current = [slide];
    if (veil.current) {
      veil.current.style.opacity = String(opacityAt(end));
      moves.current.push(
        veil.current.animate(
          { opacity: [opacityAt(from), opacityAt(end)] },
          { duration, easing },
        ),
      );
    }
    slide.onfinish = done;
  };

  useLayoutEffect(() => {
    if (!shown || !el.current) return;
    if (open && target.current < 0) {
      // Opens from the bottom edge, or back from where a close left it.
      go(moves.current.length ? stop() : stops().full, 0, 0, "in");
    } else if (!open && target.current >= 0) go(stop(), -1, 0, "out");
  }, [open, shown]);
  useLayoutEffect(
    () => () => {
      moves.current.forEach((a) => (a.onfinish = null));
    },
    [],
  );

  // A sheet already on its way out closes once: its exit runs on as it is.
  const close = (from: number, v: number) => {
    if (target.current < 0) return;
    go(from, -1, v);
    onClose();
  };
  const step = (to: -1 | 0 | 1) => {
    if (target.current < 0) return;
    if (to < 0) close(stop(), 0);
    else go(stop(), to, 0);
  };

  const down = (e: PointerEvent<HTMLElement>) => {
    dragged.current = false;
    if (!e.isPrimary || (e.pointerType === "mouse" && e.button !== 0)) return;
    if (
      target.current < 0 ||
      !(e.target as Element).closest(
        handle ? `.hf-sheet-grab, ${handle}` : ".hf-sheet-grab",
      )
    )
      return;
    // Caught mid-flight, it stops where it is and follows from there.
    const from = stop();
    place(from);
    drag.current = {
      id: e.pointerId,
      y0: e.clientY,
      from,
      pos: from,
      h: stops().full,
      live: false,
      samples: [[e.timeStamp, e.clientY]],
    };
  };
  const move = (e: PointerEvent<HTMLElement>) => {
    const g = drag.current;
    if (!g || e.pointerId !== g.id) return;
    const dy = e.clientY - g.y0;
    if (!g.live && Math.abs(dy) > 4) {
      // Captured only once it moves, so a tap still clicks what it hit.
      g.live = true;
      e.currentTarget.setPointerCapture(g.id);
      e.currentTarget.dataset.dragging = "";
    }
    dragged.current ||= Math.abs(dy) > 6;
    const points = e.nativeEvent.getCoalescedEvents?.() ?? [];
    g.samples = [
      ...g.samples.filter(([t]) => e.timeStamp - t <= 100),
      ...(points.length ? points : [e]).map(
        (p) => [p.timeStamp, p.clientY] as [number, number],
      ),
    ];
    const raw = g.from + dy;
    // Past full height it gives less and less.
    g.pos = raw >= 0 ? raw : rubber(raw, g.h);
    place(g.pos);
  };
  const up = (e: PointerEvent<HTMLElement>) => {
    const g = drag.current;
    if (!g || e.pointerId !== g.id) return;
    drag.current = null;
    delete e.currentTarget.dataset.dragging;
    const v = e.type === "pointerup" ? velocity(g.samples, e.timeStamp) : 0,
      to = (sheetStop(g.pos, v, stops().offsets) - 1) as -1 | 0 | 1;
    if (to < 0) close(g.pos, v);
    else go(g.pos, to, v);
  };
  const key = (e: KeyboardEvent<HTMLElement>) => {
    if (e.defaultPrevented) return;
    if (e.key === "Escape" && !(e.target as Element).closest(FIELD)) {
      e.preventDefault();
      step(-1);
    } else if (
      (e.key === "ArrowUp" || e.key === "ArrowDown") &&
      (e.target as Element).closest(".hf-sheet-grab")
    ) {
      e.preventDefault();
      step(
        e.key === "ArrowUp" ? 1 : ((Math.max(0, target.current) - 1) as -1 | 0),
      );
    }
  };

  if (!shown) return null;
  return (
    <>
      <button
        ref={veil}
        type="button"
        aria-label={closeLabel}
        tabIndex={-1}
        onClick={() => step(-1)}
        className="hf-sheet-scrim"
      />
      <aside
        ref={el}
        aria-label={shownLabel.current}
        aria-hidden={!open || undefined}
        inert={!open}
        className={cx("hf-sheet", className)}
        onPointerDown={down}
        onPointerMove={move}
        onPointerUp={up}
        onPointerCancel={up}
        onKeyDown={key}
        onClickCapture={(e) => {
          // A drag that started on a button isn't its click.
          if (!dragged.current) return;
          dragged.current = false;
          e.preventDefault();
          e.stopPropagation();
        }}
      >
        <button
          type="button"
          className="hf-sheet-grab"
          aria-label={resizeLabel}
          title="Drag, or press, to resize"
          onClick={() => step(target.current === 1 ? 0 : 1)}
        />
        {kept.current}
      </aside>
    </>
  );
}
