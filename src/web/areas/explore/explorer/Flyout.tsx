import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { RETURN, enterEasing, reducedMotion } from "../../../kit/motion";
import { cn } from "./ui";

// A flyout is about 320px wide: it travels that far (kit/motion travel()).
const IN_MS = 280,
  OUT_MS = 200;

/**
 * A panel over the canvas at its left or right edge (a tablet's labels or
 * inspector), over a scrim unless it has none. It slides in from its edge
 * (explore.css) and, closed, slides back out to it, quicker, from wherever
 * it is, before it unmounts; opened again meanwhile, it comes back from
 * there. Under reduced motion it only fades.
 */
export function Flyout({
  open,
  side,
  label,
  scrim,
  closeLabel,
  onClose,
  afterStrip = false,
  children,
}: {
  open: boolean;
  side: "left" | "right";
  label: string;
  // "clear" catches a click outside without dimming the canvas.
  scrim?: "dim" | "clear";
  closeLabel?: string;
  onClose?: () => void;
  // Beside the labels strip (a laptop), which it slides out from under.
  afterStrip?: boolean;
  children: ReactNode;
}) {
  const [shown, setShown] = useState(open);
  if (open && !shown) setShown(true);
  const panel = useRef<HTMLElement>(null),
    veil = useRef<HTMLButtonElement>(null),
    // Its own moves, and whether they take it out.
    moves = useRef<Animation[]>([]),
    leaving = useRef(false);

  useLayoutEffect(() => {
    const el = panel.current;
    // A fresh one comes in by its CSS; only a close, or an open that
    // interrupts one, moves here.
    if (!shown || !el || open !== leaving.current) return;
    leaving.current = !open;
    // Leaving, its scrim lets a click through to the canvas.
    veil.current?.toggleAttribute("data-leaving", !open);
    const parts = [el, veil.current].filter((p) => p !== null),
      // Read before its moves stop: a computed style is live.
      now = parts.map((p) => {
        const { opacity, translate } = getComputedStyle(p);
        return { opacity, translate };
      }),
      red = reducedMotion();
    parts.forEach((p) => p.getAnimations().forEach((a) => a.cancel()));
    moves.current = parts.map((p, i) =>
      p.animate(
        red || i
          ? { opacity: [now[i].opacity, open ? "1" : "0"] }
          : {
              translate: [
                now[i].translate,
                open ? "0 0" : side === "left" ? "-100% 0" : "100% 0",
              ],
            },
        {
          duration: red ? (open ? 150 : 100) : open ? IN_MS : OUT_MS,
          easing: red ? "linear" : open ? enterEasing() : RETURN,
          fill: "forwards",
        },
      ),
    );
    moves.current[0].onfinish = () => {
      if (!open) {
        leaving.current = false;
        return setShown(false);
      }
      moves.current.forEach((a) => a.cancel());
      moves.current = [];
    };
  }, [open, shown, side]);
  useLayoutEffect(
    () => () => moves.current.forEach((a) => (a.onfinish = null)),
    [],
  );

  if (!shown) return null;
  return (
    <>
      {scrim && (
        <button
          ref={veil}
          type="button"
          aria-label={closeLabel}
          tabIndex={-1}
          onClick={onClose}
          className={cn(
            "ex-scrim",
            scrim === "clear" && "is-clear",
            afterStrip && "is-after-strip",
          )}
        />
      )}
      <aside
        ref={panel}
        aria-label={label}
        aria-hidden={!open || undefined}
        inert={!open}
        className={cn(
          "ex-flyout",
          `is-${side}`,
          afterStrip && "is-after-strip",
        )}
      >
        {children}
      </aside>
    </>
  );
}
