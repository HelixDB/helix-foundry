import {
  createContext,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
  type PointerEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import { X } from "lucide-react";
import { Button } from "./Button";
import { FOCUSABLE, focusVisit, pressedControl, rememberFocus } from "./focus";
import { usePreview } from "./hooks";
import {
  boxOf,
  enterEasing,
  glide,
  grownFrom,
  onScreen,
  project,
  reducedMotion,
  RETURN,
  rubber,
  travel,
  velocity,
} from "./motion";
import { cx } from "./util";

// Closes the dialog it is inside the way the dialog's own controls do, with
// its exit; null outside one.
const Dismiss = createContext<(() => void) | null>(null);
export const useDialogDismiss = () => useContext(Dismiss);

// The fields a dialog opens on before any other control.
const FIELD =
  'input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"]):not(:disabled):not([readonly]), textarea:not(:disabled):not([readonly]), select:not(:disabled), [role="combobox"]:not(:disabled)';

// How a drawer was let go: how far toward its edge it was (px), and how fast
// it was going that way (px/s).
type Release = { pos: number; v: number };

// A drawer being dragged: where the pointer went down, how far toward the
// edge the card was then, its width, the pointer's recent positions, and the
// backdrop's opacity, which follows the distance.
type Drag = {
  id: number;
  x0: number;
  y0: number;
  start: number;
  w: number;
  pos: number;
  live: boolean;
  samples: [number, number][];
  backdrop?: Animation;
};

// Native modal <dialog>: the page inert behind it, Escape and backdrop close.
// It opens on its first [data-autofocus] element, else its first field, else
// its first control that isn't Close, else its heading (`initialFocus`
// "heading" for one that is there to read). A dialog a press opened grows out
// of the control pressed; one nothing opened scales in at the centre; a
// drawer slides in from its edge and closes on a flick toward it. Its own
// closes (Escape, the backdrop, Close, a flick, ConfirmDialog's Cancel) call
// onClose at once and run an exit back into where it came from, on a copy, so
// it can open again before that lands; focus goes back to what opened it as
// the exit starts (rememberFocus: the next row's control
// when the row went, `returnFocus` when the caller knows better). A close
// the caller makes (a save) unmounts it at once. Under reduced motion every
// move is a fade.
// A caller that can't close yet (work under way whose result it must show)
// says so in `beforeClose`: every one of the dialog's own closes asks it
// first, and on false nothing has moved, nor onClose run.
// Rendered into <body>, so it inherits no text styles from where it is opened
// (a grid cell's nowrap, a muted color). React events still bubble to the
// component that renders it. A page preview (usePreview) shows none: it
// would leave the preview for the top layer and take the focus.
export function Dialog({
  title,
  description,
  onClose,
  beforeClose,
  footer,
  size = "md",
  variant = "center",
  side = "right",
  initialFocus = "auto",
  returnFocus,
  className,
  hideTitle,
  replayBlock,
  children,
}: {
  title: string;
  description?: ReactNode;
  // The dialog is leaving: the caller must unmount it. To keep it open,
  // refuse in `beforeClose`; ignoring this leaves it mounted and gone.
  onClose: () => void;
  // Asked before each of the dialog's own closes: false keeps it open.
  beforeClose?: () => boolean;
  footer?: ReactNode;
  size?: "sm" | "md" | "lg" | "xl";
  // "drawer" fills the height at an edge of the window, `side`.
  variant?: "center" | "drawer";
  side?: "left" | "right";
  // "heading": a dialog to read opens on its title rather than a control.
  initialFocus?: "auto" | "heading";
  // Where focus goes on close when what opened it is gone, before the next
  // row's control or the region's heading.
  returnFocus?: () => HTMLElement | null;
  className?: string;
  // Keeps the title for screen readers only and drops the built-in close
  // button: the content must render its own visible close control.
  hideTitle?: boolean;
  // Leaves the whole dialog, title included, out of session replay
  // (data-replay-block): for one naming a person, as its page's lists are.
  replayBlock?: boolean;
  children?: ReactNode;
}) {
  const preview = usePreview(),
    ref = useRef<HTMLDialogElement>(null),
    close = useRef(onClose),
    ask = useRef(beforeClose),
    fallback = useRef(returnFocus),
    // Where the last press began: a text selection that starts in a field
    // and ends over the backdrop keeps the dialog (and what was typed).
    pressed = useRef<EventTarget | null>(null),
    // Calls onClose and runs the exit, unless beforeClose refuses, which it
    // answers with false; a second call hurries the exit.
    leave = useRef<(release?: Release) => boolean>(() => true),
    // The dialog's own moves (its enter, a drag's settle, its exit, and the
    // backdrop's), never what its content animates (a spinner, a skeleton).
    motion = useRef<Animation[]>([]),
    drag = useRef<Drag | null>(null),
    // A drag past a few pixels isn't a click on what it started on.
    dragged = useRef(false);
  close.current = onClose;
  ask.current = beforeClose;
  fallback.current = returnFocus;
  const drawer = variant === "drawer",
    sign = side === "left" ? -1 : 1,
    moving = () =>
      motion.current.filter(
        (a) => a.playState === "running" || a.playState === "paused",
      ),
    moved = (...a: (Animation | undefined)[]) =>
      void (motion.current = [
        ...moving(),
        ...a.filter((m): m is Animation => !!m),
      ]);
  useLayoutEffect(() => {
    if (preview) return;
    const el = ref.current!,
      card = el.firstElementChild as HTMLElement,
      back = rememberFocus(el, () => fallback.current?.() ?? null),
      red = reducedMotion(),
      head = card.querySelector(".hf-dialog-head"),
      shown = (c: Element) => c.getClientRects().length > 0;
    el.showModal();
    focusVisit(
      card.querySelector<HTMLElement>("[data-autofocus]") ??
        (initialFocus === "heading"
          ? null
          : ([...card.querySelectorAll<HTMLElement>(FIELD)].find(shown) ??
            [...card.querySelectorAll<HTMLElement>(FOCUSABLE)].find(
              (c) =>
                shown(c) &&
                !head?.contains(c) &&
                !/^close\b/i.test(c.getAttribute("aria-label") ?? ""),
            ))) ??
        card.querySelector("h2")!,
    );

    // The enter: from the control pressed, from the edge, or at the centre.
    const T = boxOf(card),
      from =
        !drawer && pressedControl() && back.trigger
          ? boxOf(back.trigger)
          : null,
      grows = from !== null && onScreen(from),
      D = red
        ? 150
        : drawer
          ? travel(T, { ...T, left: T.left + sign * T.width })
          : grows
            ? travel(from, T)
            : 200,
      easing = red ? "linear" : enterEasing(),
      edge = `${sign * 100}% 0`,
      r = T.r ?? 0;
    const frames: Keyframe[] = red
      ? [{ opacity: 0 }, { opacity: 1 }]
      : drawer
        ? [{ translate: edge }, { translate: "0 0" }]
        : grows
          ? [
              { ...grownFrom(from, T), transformOrigin: "0 0", opacity: 0 },
              { opacity: 1, offset: 0.25 },
              {
                translate: "0px 0px",
                scale: "1",
                transformOrigin: "0 0",
                clipPath: `inset(0px round ${r}px)`,
                offset: 0.995,
              },
              // Past its shadow, so nothing snaps when the clip is dropped.
              {
                transformOrigin: "0 0",
                clipPath: `inset(-64px round ${r + 64}px)`,
              },
            ]
          : [
              { scale: 0.96, opacity: 0 },
              { opacity: 1, offset: 0.6 },
              { scale: 1 },
            ];
    const enter = card.animate(frames, { duration: D, easing });
    moved(enter, fadeBackdrop(el, [0, 1], D, easing));

    let leaving = false;
    const hurry = () => moving().forEach((a) => a.finish());
    const now = (e: KeyboardEvent) => {
      if (e.key === "Escape") hurry();
    };
    leave.current = (release) => {
      if (leaving) {
        hurry();
        return true;
      }
      if (ask.current?.() === false) return false;
      leaving = true;
      const behind = getComputedStyle(el, "::backdrop").opacity,
        shade = behind ? +behind : 1,
        // Caught mid-enter, it turns back from where it is, the way it came.
        entering = !release && enter.playState === "running",
        // A drawer caught mid-settle leaves from where it is.
        pos =
          release?.pos ??
          (card.getBoundingClientRect().left -
            el.getBoundingClientRect().left) *
            sign;
      moving().forEach((a) => a !== enter && a.cancel());
      if (!entering) enter.cancel();
      // Where it is now: content that loaded, or an error shown, since it
      // opened changed its height.
      const T = boxOf(card),
        r = T.r ?? 0;
      if (drawer && pos && !entering)
        card.style.translate = `${pos * sign}px 0`;
      // Out of the modal top layer, so the page wakes and focus goes back
      // now, and onClose runs now, so the caller can open it again while it
      // leaves. The exit plays on a copy of the card, in the top layer as a
      // manual popover, so a nested dialog leaves over the one under it
      // (without the Popover API, kit.css's [data-closing] keeps it over the
      // page), taking neither focus nor a click. Hidden, it has no name
      // either, so nothing finds a field by a label the leaving dialog's
      // title contains.
      el.close();
      const ghost = el.cloneNode() as HTMLDialogElement,
        shadow = card.cloneNode(true) as HTMLElement;
      ghost.append(shadow);
      ghost.dataset.closing = "";
      ghost.inert = true;
      ghost.setAttribute("aria-hidden", "true");
      ghost.removeAttribute("aria-label");
      // Ids stay the live dialog's alone: one opened again while this leaves
      // takes the same ones, and a label or description must find it.
      for (const node of [ghost, ...ghost.querySelectorAll("[id]")])
        node.removeAttribute("id");
      document.body.append(ghost);
      try {
        ghost.popover = "manual";
        ghost.showPopover();
      } catch {
        /* no Popover API */
      }
      back.restore();
      const to = back.trigger && boxOf(back.trigger),
        into = !drawer && !!to && onScreen(to),
        D = red
          ? 100
          : drawer
            ? Math.round(
                travel(T, { ...T, left: T.left + sign * T.width }) *
                  0.7 *
                  Math.min(1, Math.max(0.2, 1 - pos / T.width)),
              )
            : into
              ? Math.round(travel(to, T) * 0.7)
              : 140,
        thrown =
          drawer && release && !red && glide(T.width - release.pos, release.v),
        // Turning back takes 0.7 of the time it had run.
        timing = entering
          ? {
              duration: Math.round(Number(enter.currentTime) * 0.7),
              easing: "linear",
            }
          : thrown || { duration: D, easing: red ? "linear" : RETURN },
        exit: Keyframe[] = red
          ? [{ opacity: 1 }, { opacity: 0 }]
          : drawer
            ? [
                { translate: card.style.translate || "0 0" },
                { translate: edge },
              ]
            : into
              ? [
                  {
                    transformOrigin: "0 0",
                    clipPath: `inset(-64px round ${r + 64}px)`,
                  },
                  {
                    transformOrigin: "0 0",
                    clipPath: `inset(0px round ${r}px)`,
                    offset: 0.005,
                  },
                  { opacity: 1, offset: 0.6 },
                  { ...grownFrom(to, T), transformOrigin: "0 0", opacity: 0 },
                ]
              : [{}, { scale: 0.96, opacity: 0 }];
      // Turning back, the copy runs the enter backward from where it was,
      // held at its start once back there.
      const turn = entering
        ? shadow.animate(frames, {
            ...enter.effect?.getTiming(),
            fill: "both",
          })
        : null;
      if (turn) {
        turn.currentTime = enter.currentTime;
        turn.playbackRate = -1 / 0.7;
        enter.cancel();
      }
      const out = [
        turn ?? shadow.animate(exit, { ...timing, fill: "forwards" }),
        ghost.animate([{ opacity: shade }, { opacity: 0 }], {
          ...timing,
          fill: "forwards",
          pseudoElement: "::before",
        }),
      ];
      moved(...out);
      document.addEventListener("keydown", now);
      void Promise.allSettled(out.map((a) => a.finished)).then(() => {
        document.removeEventListener("keydown", now);
        ghost.remove();
      });
      close.current();
      return true;
    };
    let focused: Element | null = null;
    const cancel = (e: Event) => {
      e.preventDefault();
      focused = document.activeElement;
      leave.current();
    };
    // Refused once, a second Escape with nothing pressed between closes it
    // whatever `cancel` says (the browser's guard against a page that traps
    // its reader): it opens again as it was, since only `leave` closes it.
    const closed = () => {
      if (leaving || el.open) return;
      el.showModal();
      if (focused instanceof HTMLElement && el.contains(focused))
        focused.focus();
    };
    el.addEventListener("cancel", cancel);
    el.addEventListener("close", closed);
    return () => {
      el.removeEventListener("cancel", cancel);
      el.removeEventListener("close", closed);
      if (!leaving) {
        el.close();
        back.restore();
      }
      // Once this commit has removed what it removes (the row the trigger
      // was in), focus that fell to <body> goes back again.
      queueMicrotask(() => {
        if (!document.activeElement || document.activeElement === document.body)
          back.restore();
      });
    };
  }, [preview]);

  // A drawer follows a finger or pen toward its edge 1:1 (rubber-banded the
  // other way) and closes when where momentum would carry it passes half
  // its width; else it settles back. A vertical move scrolls instead, as
  // does a drag that starts in a field or in something that scrolls
  // sideways. A mouse selects text, as anywhere else.
  const grab = (e: PointerEvent<HTMLDivElement>) => {
    dragged.current = false;
    if (!drawer || e.pointerType === "mouse" || !e.isPrimary) return;
    const card = e.currentTarget,
      target = e.target as HTMLElement;
    if (
      target.closest(
        'input, textarea, select, [contenteditable]:not([contenteditable="false"])',
      )
    )
      return;
    for (
      let n: HTMLElement | null = target;
      n && n !== card;
      n = n.parentElement
    )
      if (
        n.scrollWidth > n.clientWidth &&
        /auto|scroll/.test(getComputedStyle(n).overflowX)
      )
        return;
    const el = ref.current!,
      flying = moving(),
      start =
        (card.getBoundingClientRect().left - el.getBoundingClientRect().left) *
        sign;
    // Caught mid-flight: it stops where it is and follows from there.
    flying.forEach((a) => a.cancel());
    card.style.translate = start ? `${start * sign}px 0` : "";
    drag.current = {
      id: e.pointerId,
      x0: e.clientX,
      y0: e.clientY,
      start,
      w: card.offsetWidth,
      pos: start,
      live: flying.length > 0,
      samples: [[e.timeStamp, e.clientX * sign]],
    };
    if (flying.length) follow(card, drag.current);
  };
  const follow = (card: HTMLElement, g: Drag) => {
    g.live = true;
    card.setPointerCapture(g.id);
    card.dataset.dragging = "";
    g.backdrop = fadeBackdrop(ref.current!, [1, 0], 1000, "linear");
    g.backdrop?.pause();
    moved(g.backdrop);
  };
  const move = (e: PointerEvent<HTMLDivElement>) => {
    const g = drag.current;
    if (!g || e.pointerId !== g.id) return;
    const dx = e.clientX - g.x0,
      dy = e.clientY - g.y0;
    if (!g.live) {
      if (Math.hypot(dx, dy) < 6) return;
      if (Math.abs(dy) > Math.abs(dx)) return void (drag.current = null);
      follow(e.currentTarget, g);
    }
    dragged.current ||= Math.abs(dx) > 6;
    g.samples = [
      ...g.samples.filter(([t]) => e.timeStamp - t <= 100),
      [e.timeStamp, e.clientX * sign],
    ];
    const raw = g.start + dx * sign;
    g.pos = raw >= 0 ? raw : rubber(raw, g.w);
    e.currentTarget.style.translate = `${g.pos * sign}px 0`;
    if (g.backdrop)
      g.backdrop.currentTime = Math.min(1, Math.max(0, g.pos / g.w)) * 1000;
  };
  const release = (e: PointerEvent<HTMLDivElement>) => {
    const g = drag.current;
    if (!g || e.pointerId !== g.id) return;
    drag.current = null;
    if (!g.live) return;
    const card = e.currentTarget,
      v = e.type === "pointerup" ? velocity(g.samples, e.timeStamp) : 0;
    delete card.dataset.dragging;
    if (
      e.type === "pointerup" &&
      g.pos + project(v) > g.w / 2 &&
      leave.current({ pos: g.pos, v })
    )
      return;
    g.backdrop?.cancel();
    const back = reducedMotion()
      ? { duration: 0, easing: "linear" }
      : glide(-g.pos, v);
    card.style.translate = "";
    moved(
      card.animate({ translate: [`${g.pos * sign}px 0`, "0 0"] }, back),
      fadeBackdrop(
        ref.current!,
        [1 - Math.min(1, Math.max(0, g.pos / g.w)), 1],
        back.duration,
        back.easing,
      ),
    );
  };

  if (preview) return null;
  return createPortal(
    <dialog
      ref={ref}
      aria-label={title}
      data-replay-block={replayBlock || undefined}
      data-side={drawer ? side : undefined}
      className={cx(
        "hf-dialog",
        `hf-dialog--${size}`,
        `hf-dialog--${variant}`,
        className,
      )}
      onMouseDown={(e) => (pressed.current = e.target)}
      onClick={(e) => {
        if (e.target === e.currentTarget && pressed.current === e.target)
          leave.current();
      }}
    >
      <div
        className="hf-dialog-card"
        onPointerDown={grab}
        onPointerMove={move}
        onPointerUp={release}
        onPointerCancel={release}
        onClickCapture={(e) => {
          if (!dragged.current) return;
          dragged.current = false;
          e.preventDefault();
          e.stopPropagation();
        }}
      >
        <Dismiss.Provider value={() => leave.current()}>
          {hideTitle ? (
            <h2 className="hf-sr-only">{title}</h2>
          ) : (
            <div className="hf-dialog-head">
              <div>
                <h2>{title}</h2>
                {description && <p>{description}</p>}
              </div>
              <button
                type="button"
                className="hf-btn hf-btn--ghost hf-btn--md hf-btn--icon"
                aria-label="Close"
                onClick={() => leave.current()}
              >
                <X size={16} aria-hidden />
              </button>
            </div>
          )}
          <div className="hf-dialog-body">{children}</div>
          {footer && <div className="hf-dialog-foot">{footer}</div>}
        </Dismiss.Provider>
      </div>
    </dialog>,
    document.body,
  );
}

// Fades a modal dialog's backdrop: it never scales or slides, and dims the
// page while the card moves, not after. Where ::backdrop can't be animated it
// is simply there.
function fadeBackdrop(
  el: HTMLDialogElement,
  opacity: [number, number],
  duration: number,
  easing: string,
) {
  try {
    return el.animate(
      { opacity },
      { duration, easing, pseudoElement: "::backdrop" },
    );
  } catch {
    return undefined;
  }
}

// ConfirmDialog's Cancel: it closes as the dialog's own controls do.
function CancelButton({
  label,
  autoFocus,
  onCancel,
}: {
  label: string;
  autoFocus: boolean;
  onCancel: () => void;
}) {
  const dismiss = useDialogDismiss();
  return (
    <Button
      onClick={dismiss ?? onCancel}
      data-autofocus={autoFocus ? "" : undefined}
    >
      {label}
    </Button>
  );
}

export function ConfirmDialog({
  title,
  description,
  confirmLabel,
  cancelLabel = "Cancel",
  tone = "default",
  permanent,
  pending,
  requireText,
  replayBlock,
  returnFocus,
  onConfirm,
  onCancel,
  children,
}: {
  title: string;
  description?: ReactNode;
  // What confirming does, the title's verb and its thing ("Delete thread"),
  // never "Confirm" or "OK".
  confirmLabel: string;
  cancelLabel?: string;
  // "danger" styles the confirm button red, for destructive actions.
  tone?: "default" | "danger";
  // Ends the description with "You can’t undo this.", on a line of its own.
  permanent?: boolean;
  pending?: boolean;
  // When set, the user must type this text before confirming.
  requireText?: string;
  // As Dialog's: left out of session replay whole.
  replayBlock?: boolean;
  // As Dialog's: where focus goes when what opened it is gone.
  returnFocus?: () => HTMLElement | null;
  onConfirm: () => void | Promise<void>;
  onCancel: () => void;
  children?: ReactNode;
}) {
  const [typed, setTyped] = useState("");
  const blocked = !!requireText && typed.trim() !== requireText;
  return (
    <Dialog
      title={title}
      description={
        permanent ? (
          <>
            {description}
            <span className="hf-dialog-permanent">You can’t undo this.</span>
          </>
        ) : (
          description
        )
      }
      onClose={onCancel}
      size="sm"
      replayBlock={replayBlock}
      returnFocus={returnFocus}
      footer={
        <>
          <CancelButton
            label={cancelLabel}
            autoFocus={tone === "danger"}
            onCancel={onCancel}
          />
          <Button
            variant={tone === "danger" ? "danger" : "primary"}
            pending={pending}
            disabled={blocked}
            onClick={() => void onConfirm()}
          >
            {confirmLabel}
          </Button>
        </>
      }
    >
      {children}
      {requireText && (
        <label className="hf-field">
          <span>
            Type <strong>{requireText}</strong> to confirm
          </span>
          <input
            value={typed}
            onChange={(e) => setTyped(e.target.value)}
            autoComplete="off"
          />
        </label>
      )}
    </Dialog>
  );
}
