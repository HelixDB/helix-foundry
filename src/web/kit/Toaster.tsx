import {
  createContext,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  type PointerEvent as ReactPointerEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import { Check, CircleAlert, X } from "lucide-react";
import {
  pushToast,
  readTime,
  shownToasts,
  type ToastAction,
  type ToastItem,
  type ToastTone,
  type ToastUndo,
} from "./toasts";
import { cx } from "./util";

// The app's notifications: one stack, bottom right (full width on a phone),
// that every area reaches through useToasts().
//
// - At most three show, the newest in front and the older ones 14px behind
//   it, smaller, their text faded; hovering or focusing the stack fans it out.
// - A toast stays as long as its text takes to read (./toasts.ts readTime).
//   Only the front toast's clock runs, and it stops while the stack is
//   hovered, touched or focused from the keyboard and while the tab is
//   hidden; back, at least a second is left.
// - Two live regions are there from the first render, polite and assertive
//   (errors). Each toast's text is added to its tone's as it is asked for,
//   shown yet or waiting behind three, and so is a repeat (×2): each is read
//   once. The toasts themselves sit outside them, reached with F8. A said
//   text is drawn by CSS (.hf-said, attr(data-say)), not a text node: screen
//   readers read generated content, while find in page, a selection and a
//   text query see each toast's words once, in the toast.
// - Undo instead of asking: undoable() shows the action done, with Undo, a
//   ring that drains with its time, and ⌘Z / Ctrl+Z outside fields. It
//   commits when the toast leaves any other way.
// - F8 focuses the newest toast, Escape goes back where focus was, Delete
//   dismisses the one focused. A touch swipes one away to the right.
// - It is a popover in the top layer, moved into the topmost modal dialog
//   while one is open: a modal makes everything outside it inert, so toasts
//   fired from a dialog (Founder's drawer) show and are read above it. It
//   moves as one element React never sees change, so nothing in it remounts.
// - Elements marked data-toast-avoid (a pinned composer) are kept clear:
//   the stack lifts above any it overlaps.

export type ToastOptions = {
  tone?: ToastTone;
  action?: ToastAction;
  // Updates the toast with this id instead of adding another.
  id?: string;
  // ms; by default the time its text takes to read.
  duration?: number;
};
export type UndoOptions = {
  undo: () => void;
  commit: () => void;
  // What the toast says once undone (default "Restored").
  done?: string;
  duration?: number;
};
export type Toasts = {
  notify: (text: string, options?: ToastOptions) => void;
  // Shows an action already done with Undo. The handle's commit() commits
  // it now and closes its toast.
  undoable: (text: string, options: UndoOptions) => { commit: () => void };
  // Says something to screen readers only (a copy button's "Copied").
  announce: (text: string) => void;
  // Closes the toast with this id, if one shows.
  dismiss: (id: string) => void;
};

// Outside a Toaster nothing shows, and an undoable action commits at once.
const ToastContext = createContext<Toasts>({
  notify: () => {},
  undoable: (_, { commit }) => {
    commit();
    return { commit: () => {} };
  },
  announce: () => {},
  dismiss: () => {},
});
export const useToasts = () => useContext(ToastContext);
// What the stack's own buttons and keys use besides.
type Ops = Toasts & {
  close: (key: number) => void;
  undo: (key: number) => void;
};

const PEEK = 14,
  GAP = 10,
  // How long a said text stays in its live region.
  SAID_MS = 5000,
  EXIT_MS = 200,
  // A swipe past this share of the toast's width (or this many px) dismisses it.
  SWIPE_SHARE = 0.35,
  SWIPE_MAX = 80,
  // …and so does a flick faster than this (px per ms).
  FLICK = 0.5;

type Action =
  | { type: "push"; toast: Omit<ToastItem, "count" | "repeat" | "leaving"> }
  | {
      type: "replace";
      key: number;
      toast: Omit<ToastItem, "count" | "repeat" | "leaving">;
    }
  | { type: "leave"; key: number }
  | { type: "drop"; key: number };

function reduce(list: ToastItem[], a: Action): ToastItem[] {
  switch (a.type) {
    case "push":
      return pushToast(list, a.toast);
    case "replace":
      return list.map((t) =>
        t.key === a.key
          ? { ...a.toast, count: 1, repeat: true, leaving: false }
          : t,
      );
    case "leave":
      return list.map((t) =>
        t.key === a.key && !t.leaving ? { ...t, leaving: true } : t,
      );
    case "drop":
      return list.filter((t) => t.key !== a.key);
  }
}

const reducedMotion = () =>
  !!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
const editable = (el: EventTarget | null) =>
  el instanceof HTMLElement &&
  (el.isContentEditable || !!el.closest("input, textarea, select"));
// Focus a keyboard gave (or a script after one), not a click's.
const keyboardFocus = (el: EventTarget) => {
  try {
    return (el as Element).matches(":focus-visible");
  } catch {
    return true;
  }
};

/**
 * The topmost open modal dialog, else <body>: where the stack must live to
 * be seen, reached and read (a modal makes everything outside it inert).
 */
function topHost(): HTMLElement {
  const modal = [...document.querySelectorAll("dialog[open]")]
    .filter((d) => {
      try {
        return d.matches(":modal");
      } catch {
        return false;
      }
    })
    .at(-1);
  return (modal as HTMLElement | undefined) ?? document.body;
}

export function Toaster({ children }: { children: ReactNode }) {
  const [items, dispatch] = useReducer(reduce, []);
  const [said, setSaid] = useState<
    { key: number; text: string; urgent: boolean }[]
  >([]);
  // The stack's one container, moved between <body> and the topmost modal.
  const [host] = useState(() => document.createElement("div"));
  const [heights, setHeights] = useState<Record<number, number>>({});
  const [hover, setHover] = useState(false),
    [focused, setFocused] = useState(false),
    [pressed, setPressed] = useState(false),
    [hidden, setHidden] = useState(false);
  const seq = useRef(0),
    stack = useRef<HTMLElement>(null),
    itemsRef = useRef(items),
    // Where focus was before F8 brought it here.
    returnTo = useRef<HTMLElement | null>(null),
    // The toast an undo put in place of a focused one: it takes the focus.
    refocus = useRef<number | null>(null),
    // A paused toast's time left, by key.
    remaining = useRef(new Map<number, number>()),
    // Where each toast last stood, so one that leaves goes from there.
    lastY = useRef(new Map<number, { y: number; scale: number }>()),
    // Toasts swiped away, which leave the way they were thrown.
    swiped = useRef(new Set<number>()),
    swipe = useRef<{
      key: number;
      el: HTMLElement;
      x: number;
      y: number;
      at: number;
      dx: number;
    } | null>(null);
  itemsRef.current = items;
  const expanded = hover || focused || pressed,
    paused = expanded || hidden;

  // Measures each toast's own content (the box of one behind the front is
  // cut to the front's height), for the fanned-out list.
  const sizes = useMemo(
    () =>
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver((entries) =>
            setHeights((now) => {
              let next = now;
              for (const e of entries) {
                const el = e.target as HTMLElement,
                  key = Number(el.dataset.key),
                  h = Math.round(el.offsetHeight);
                if (next[key] === h) continue;
                if (next === now) next = { ...now };
                next[key] = h;
              }
              return next;
            }),
          ),
    [],
  );

  const ops = useMemo<Ops>(() => {
    // Adds a text to a live region, read once.
    const say = (text: string, urgent = false) => {
      const key = (seq.current += 1);
      setSaid((s) => [...s, { key, text, urgent }]);
      setTimeout(() => setSaid((s) => s.filter((x) => x.key !== key)), SAID_MS);
    };
    // Moves focus off a toast that goes: a keyboard's to the next one, else
    // back where it came from, never to <body>; a click's back where it was.
    const handoff = (key: number) => {
      const root = stack.current,
        active = document.activeElement;
      if (!root || !(active instanceof HTMLElement) || !root.contains(active))
        return;
      const own = root.querySelector(`.hf-toast[data-key="${key}"]`);
      if (own && !own.contains(active)) return;
      const next = active.matches(":focus-visible")
        ? [...root.querySelectorAll<HTMLElement>(".hf-toast")].find(
            (t) => t !== own && !t.dataset.exit && !t.hasAttribute("inert"),
          )
        : undefined;
      const back = returnTo.current?.isConnected ? returnTo.current : null;
      if (next ?? back) (next ?? back)!.focus();
      else active.blur();
    };
    const close = (key: number) => {
      const t = itemsRef.current.find((x) => x.key === key);
      if (t?.leaving) return;
      t?.undo?.commit();
      handoff(key);
      remaining.current.delete(key);
      dispatch({ type: "leave", key });
      setTimeout(
        () => {
          dispatch({ type: "drop", key });
          lastY.current.delete(key);
          swiped.current.delete(key);
        },
        reducedMotion() ? 150 : EXIT_MS,
      );
    };
    const undo = (key: number) => {
      const t = itemsRef.current.find((x) => x.key === key);
      if (!t?.undo || t.leaving) return;
      // Committed already (the page was hidden): nothing to put back.
      if (!t.undo.undo()) return close(key);
      const next = (seq.current += 1);
      if (
        stack.current
          ?.querySelector(`.hf-toast[data-key="${key}"]`)
          ?.contains(document.activeElement)
      )
        refocus.current = next;
      remaining.current.delete(key);
      lastY.current.delete(key);
      say(t.undo.done);
      dispatch({
        type: "replace",
        key,
        toast: {
          key: next,
          id: `done-${key}`,
          text: t.undo.done,
          tone: "success",
          duration: 2400,
        },
      });
    };
    return {
      notify: (text, o = {}) => {
        const tone = o.tone ?? "info";
        say(text, tone === "error");
        dispatch({
          type: "push",
          toast: {
            key: (seq.current += 1),
            id: o.id ?? `${tone}|${text}`,
            text,
            tone,
            action: o.action,
            duration: o.duration ?? readTime(text, tone, !!o.action),
          },
        });
      },
      undoable: (text, o) => {
        let settled = false;
        const settle = (f: () => void) => () => {
          if (settled) return false;
          settled = true;
          f();
          return true;
        };
        const key = (seq.current += 1),
          held: ToastUndo = {
            undo: settle(o.undo),
            commit: settle(o.commit),
            done: o.done ?? "Restored",
          };
        dispatch({
          type: "push",
          toast: {
            key,
            id: `undo-${key}`,
            text,
            tone: "info",
            undo: held,
            duration: o.duration ?? readTime(text, "info", true),
          },
        });
        say(text);
        return {
          commit: () => {
            held.commit();
            close(key);
          },
        };
      },
      announce: (text) => say(text),
      dismiss: (id) => {
        const t = itemsRef.current.find((x) => x.id === id && !x.leaving);
        if (t) close(t.key);
      },
      close,
      undo,
    };
  }, []);
  const { close, undo } = ops;

  // Lives in the topmost modal dialog while one is open, else in <body>,
  // in the top layer above it (a move takes it out: shown again).
  useLayoutEffect(() => {
    const place = () => {
      const to = topHost();
      if (host.parentNode !== to) to.appendChild(host);
      const el = stack.current;
      if (!el?.showPopover || el.matches(":popover-open")) return;
      try {
        el.showPopover();
      } catch {
        // No popover support: it shows in place.
      }
    };
    place();
    const watch = new MutationObserver(place);
    watch.observe(document.body, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["open"],
    });
    return () => {
      watch.disconnect();
      host.remove();
    };
  }, [host]);

  useEffect(() => {
    const seen = () => setHidden(document.hidden);
    seen();
    document.addEventListener("visibilitychange", seen);
    return () => document.removeEventListener("visibilitychange", seen);
  }, []);
  // A touch on the stack holds it open; one anywhere else lets it fold.
  useEffect(() => {
    if (!pressed) return;
    const away = (e: PointerEvent) => {
      if (!stack.current?.contains(e.target as Node)) setPressed(false);
    };
    document.addEventListener("pointerdown", away);
    return () => document.removeEventListener("pointerdown", away);
  }, [pressed]);

  const shown = shownToasts(items),
    front = shown[0];
  // Nothing left to hold open: the next toast starts folded, its clock on.
  useEffect(() => {
    if (!shown.length) setPressed(false);
  }, [shown.length]);
  // An undone toast's replacement takes the focus the old one had.
  useLayoutEffect(() => {
    const key = refocus.current;
    if (key === null) return;
    refocus.current = null;
    stack.current
      ?.querySelector<HTMLElement>(`.hf-toast[data-key="${key}"]`)
      ?.focus();
  });
  // Each new toast's height before it paints, so none behind it is drawn
  // 0px tall while the observer has yet to report.
  useLayoutEffect(() => {
    const missing = items.filter((t) => heights[t.key] === undefined);
    if (!missing.length) return;
    const read = missing.flatMap((t) => {
      const body = stack.current?.querySelector<HTMLElement>(
        `.hf-toast-body[data-key="${t.key}"]`,
      );
      return body ? [[t.key, Math.round(body.offsetHeight)] as const] : [];
    });
    if (read.length)
      setHeights((now) => ({ ...now, ...Object.fromEntries(read) }));
  });
  // A focused toast that went took the focus with it, with no blur.
  useEffect(() => {
    if (focused && !stack.current?.contains(document.activeElement))
      setFocused(false);
  });
  // An undoable action whose toast never closed still commits: on sign-out,
  // and on leaving the page, which closes its toast too, so a page restored
  // from the back/forward cache offers no Undo it can't keep.
  useEffect(() => {
    const leave = () => itemsRef.current.forEach((t) => t.undo && close(t.key));
    window.addEventListener("pagehide", leave);
    return () => {
      window.removeEventListener("pagehide", leave);
      itemsRef.current.forEach((t) => t.undo?.commit());
    };
  }, []);

  // The front toast's clock, and the ring that shows it on an undoable one.
  useEffect(() => {
    if (!front || front.leaving || paused || !Number.isFinite(front.duration))
      return;
    const total = front.duration,
      stored = remaining.current.get(front.key),
      left = stored === undefined ? total : Math.max(stored, 1000),
      started = performance.now();
    const ring = stack.current?.querySelector<SVGCircleElement>(
      `.hf-toast[data-key="${front.key}"] .hf-toast-ring-fill`,
    );
    const drained = (ms: number) =>
      String(Math.min(1, Math.max(0, 1 - ms / total)));
    const run = ring?.animate?.(
      [{ strokeDashoffset: drained(left) }, { strokeDashoffset: "1" }],
      { duration: left, fill: "forwards" },
    );
    const timer = setTimeout(() => close(front.key), left);
    return () => {
      clearTimeout(timer);
      const now = left - (performance.now() - started);
      remaining.current.set(front.key, now);
      run?.cancel();
      if (ring) ring.style.strokeDashoffset = drained(now);
    };
  }, [front?.key, front?.leaving, paused]);

  // ⌘Z undoes the newest undoable toast; F8 reaches the stack.
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.defaultPrevented) return;
      if (
        e.key.toLowerCase() === "z" &&
        (e.metaKey || e.ctrlKey) &&
        !e.shiftKey &&
        !e.altKey &&
        !editable(e.target)
      ) {
        const t = shownToasts(itemsRef.current).find((x) => x.undo);
        if (!t) return;
        e.preventDefault();
        undo(t.key);
        return;
      }
      if (e.key !== "F8" || e.metaKey || e.ctrlKey || e.altKey) return;
      const t = shownToasts(itemsRef.current)[0],
        newest =
          t &&
          stack.current?.querySelector<HTMLElement>(
            `.hf-toast[data-key="${t.key}"]`,
          );
      if (!newest) return;
      e.preventDefault();
      const active = document.activeElement as HTMLElement | null;
      if (!stack.current?.contains(active)) returnTo.current = active;
      newest.focus();
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, []);

  // Clear of anything marked data-toast-avoid at the foot of the screen
  // (a pinned composer); tells the star prompt where the stack ends.
  useLayoutEffect(() => {
    const el = stack.current,
      parent = host.parentElement;
    if (!el || !parent) return;
    const root = parent === document.body ? document : parent;
    const avoided = shown.length
      ? [...root.querySelectorAll<HTMLElement>("[data-toast-avoid]")].filter(
          (a) => !a.closest("[inert]"),
        )
      : [];
    const measure = () => {
      const box = el.getBoundingClientRect(),
        foot = window.innerHeight;
      let lift = 0;
      for (const a of avoided) {
        const r = a.getBoundingClientRect();
        if (!r.width || r.right <= box.left || r.left >= box.right) continue;
        // Only what sits at the foot: within 160px of the screen's bottom.
        if (r.bottom < foot - 160) continue;
        lift = Math.max(lift, foot - r.top);
      }
      el.style.setProperty("--hf-toast-lift", `${Math.round(lift)}px`);
      if (expanded) return;
      // From where the stack settles, not its box: its height and lift may
      // still be moving there. With no toast it is gone (the readers fall
      // back to 0px), leaving <html> no style of its own.
      const root = document.documentElement.style;
      if (!shown.length) root.removeProperty("--hf-toast-clear");
      else
        root.setProperty(
          "--hf-toast-clear",
          `calc(${Math.round(listHeight + lift + 12)}px + var(--hf-toast-edge))`,
        );
    };
    measure();
    const watch =
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver(measure);
    avoided.forEach((a) => watch?.observe(a));
    window.addEventListener("resize", measure);
    return () => {
      watch?.disconnect();
      window.removeEventListener("resize", measure);
    };
  });

  // A touch drags a toast right to dismiss it; the other way only gives a
  // little, like a rubber band.
  const swipeStart = (key: number) => (e: ReactPointerEvent<HTMLElement>) => {
    if (e.pointerType === "mouse") return;
    setPressed(true);
    if ((e.target as HTMLElement).closest("button")) return;
    swipe.current = {
      key,
      el: e.currentTarget,
      x: e.clientX,
      y: e.clientY,
      at: performance.now(),
      dx: 0,
    };
  };
  const swipeMove = (e: ReactPointerEvent<HTMLElement>) => {
    const s = swipe.current;
    if (!s || s.el !== e.currentTarget) return;
    const dx = e.clientX - s.x,
      dy = e.clientY - s.y;
    if (!s.dx && Math.abs(dy) > Math.abs(dx)) {
      swipe.current = null;
      return;
    }
    s.dx = dx > 0 ? dx : -Math.min(24, Math.sqrt(-dx) * 3);
    s.el.setPointerCapture?.(e.pointerId);
    s.el.dataset.swiping = "";
    s.el.style.setProperty("--hf-swipe", `${s.dx}px`);
    s.el.style.opacity = String(
      Math.max(0, 1 - Math.abs(s.dx) / s.el.offsetWidth),
    );
  };
  const swipeEnd = (e: ReactPointerEvent<HTMLElement>) => {
    const s = swipe.current;
    if (!s || s.el !== e.currentTarget) return;
    swipe.current = null;
    delete s.el.dataset.swiping;
    const speed = s.dx / Math.max(1, performance.now() - s.at);
    if (
      s.dx > Math.min(s.el.offsetWidth * SWIPE_SHARE, SWIPE_MAX) ||
      speed > FLICK
    ) {
      swiped.current.add(s.key);
      setPressed(false);
      close(s.key);
      return;
    }
    s.el.style.removeProperty("--hf-swipe");
    s.el.style.opacity = "";
  };

  // Where each toast stands: collapsed, the older ones PEEK px further out
  // and smaller; fanned out, a list GAP px apart.
  const frontH = front ? (heights[front.key] ?? 0) : 0;
  let offset = 0;
  const place = new Map<number, { y: number; scale: number; index: number }>();
  shown.forEach((t, index) => {
    place.set(
      t.key,
      expanded
        ? { y: -offset, scale: 1, index }
        : { y: -PEEK * index, scale: 1 - 0.05 * index, index },
    );
    offset += (heights[t.key] ?? frontH) + GAP;
  });
  const listHeight = !shown.length
    ? 0
    : expanded
      ? offset - GAP
      : frontH + PEEK * (shown.length - 1);

  const render = (t: ToastItem) => {
    const at = place.get(t.key),
      waiting = !at && !t.leaving,
      stood = at ??
        lastY.current.get(t.key) ?? {
          y: -PEEK * shown.length,
          scale: 0.9,
        };
    if (at) lastY.current.set(t.key, at);
    const behind = !!at && at.index > 0 && !expanded;
    const Icon =
      t.tone === "success" ? Check : t.tone === "error" ? CircleAlert : null;
    return (
      <div
        key={t.key}
        className={cx("hf-toast", t.tone === "error" && "is-error")}
        data-key={t.key}
        data-tone={t.tone}
        data-repeat={t.repeat || undefined}
        data-exit={
          t.leaving ? (swiped.current.has(t.key) ? "swipe" : "") : undefined
        }
        data-behind={behind || undefined}
        data-waiting={waiting || undefined}
        aria-hidden={t.leaving || waiting || undefined}
        inert={t.leaving || waiting}
        tabIndex={-1}
        style={{
          transform: `translateY(${stood.y}px) scale(${stood.scale})`,
          zIndex: 10 - (at?.index ?? shown.length),
          height: behind && frontH ? frontH : undefined,
        }}
        onPointerDown={swipeStart(t.key)}
        onPointerMove={swipeMove}
        onPointerUp={swipeEnd}
        onPointerCancel={swipeEnd}
        onKeyDown={(e) => {
          if (e.key === "Delete" && e.target === e.currentTarget) {
            e.preventDefault();
            close(t.key);
          }
        }}
      >
        <div
          className="hf-toast-body"
          data-key={t.key}
          ref={(el) => {
            if (!el || !sizes) return;
            sizes.observe(el);
            return () => sizes.unobserve(el);
          }}
        >
          {Icon && <Icon className="hf-toast-icon" size={16} aria-hidden />}
          <span className="hf-toast-text">
            {t.text}
            {t.count > 1 && (
              <>
                <span className="hf-toast-count" aria-hidden>
                  ×{t.count}
                </span>
                <span className="hf-sr-only"> ({t.count})</span>
              </>
            )}
          </span>
          {t.undo && (
            <button
              type="button"
              className="hf-toast-action"
              onClick={() => undo(t.key)}
            >
              <svg
                className="hf-toast-ring"
                viewBox="0 0 16 16"
                width="14"
                height="14"
                aria-hidden
              >
                <circle cx="8" cy="8" r="6" pathLength={1} />
                <circle
                  className="hf-toast-ring-fill"
                  cx="8"
                  cy="8"
                  r="6"
                  pathLength={1}
                />
              </svg>
              Undo
            </button>
          )}
          {t.action && (
            <button
              type="button"
              className="hf-toast-action"
              onClick={t.action.onClick}
            >
              {t.action.label}
              {t.action.shortcut && <kbd aria-hidden>{t.action.shortcut}</kbd>}
            </button>
          )}
          <button
            type="button"
            className="hf-toast-close"
            aria-label="Dismiss"
            onClick={() => close(t.key)}
          >
            <X size={15} aria-hidden />
          </button>
        </div>
      </div>
    );
  };

  const region = (
    <section
      ref={stack}
      className="hf-toaster"
      popover="manual"
      aria-label="Notifications (F8)"
      data-expanded={expanded || undefined}
      onPointerEnter={(e) => e.pointerType === "mouse" && setHover(true)}
      onPointerLeave={(e) => e.pointerType === "mouse" && setHover(false)}
      onFocus={(e) => setFocused(keyboardFocus(e.target))}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null))
          setFocused(false);
      }}
      onKeyDown={(e) => {
        if (e.key !== "Escape") return;
        // Back where focus was before F8; the dialog it sits in stays open.
        e.preventDefault();
        e.stopPropagation();
        const back = returnTo.current;
        returnTo.current = null;
        if (back?.isConnected) back.focus();
        else (document.activeElement as HTMLElement | null)?.blur();
      }}
    >
      <div className="hf-toast-list" style={{ height: listHeight }}>
        {items.map(render)}
      </div>
      {/* Two live regions, there from the start so what joins them is read:
          errors interrupt, the rest wait their turn. Live by aria-live alone,
          not role=status/alert: they sit in every page (and inside an open
          modal), and the page's own statuses and alerts stay the only ones. */}
      {[false, true].map((urgent) => (
        <div
          key={String(urgent)}
          className="hf-sr-only"
          aria-live={urgent ? "assertive" : "polite"}
          aria-relevant="additions"
          aria-atomic="false"
        >
          {said
            .filter((s) => s.urgent === urgent)
            .map((s) => (
              <span key={s.key} className="hf-said" data-say={s.text} />
            ))}
        </div>
      ))}
    </section>
  );

  return (
    <ToastContext.Provider value={ops}>
      {children}
      {createPortal(region, host)}
    </ToastContext.Provider>
  );
}
