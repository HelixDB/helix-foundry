import {
  createContext,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
} from "react";
import { Link } from "react-router-dom";
import { Check, ChevronDown, type LucideIcon } from "lucide-react";
import { enterEasing, originIn, reducedMotion, RETURN } from "./motion";
import { cx } from "./util";
import { Kbd } from "./Kbd";
import { ariaKeys } from "./keys";

const MenuClose = createContext<() => void>(() => {});

const GAP = 6,
  EDGE = 8;
// Shows `pop` in the top layer at a fixed position next to `anchor`, flipping
// to the other side when it would leave the viewport, kept inside it, and
// follows the anchor while the page scrolls or resizes. It grows from the
// point nearest the anchor's centre (kit.css hf-surface-in), wherever it was
// placed: from its top edge below the anchor, from its bottom edge above it.
export function usePlacement(
  open: boolean,
  anchor: RefObject<HTMLElement | null>,
  pop: RefObject<HTMLElement | null>,
  align: "start" | "center" | "end",
  side: "bottom" | "top",
) {
  useLayoutEffect(() => {
    if (!open) return;
    // A Select in a FilterSelect drops from the whole pill.
    const el = pop.current!,
      trigger =
        anchor.current!.closest<HTMLElement>(".hf-filter-select") ??
        anchor.current!;
    try {
      el.showPopover?.();
    } catch {
      /* already shown, or no Popover API: position: fixed still applies */
    }
    const place = () => {
      const r = trigger.getBoundingClientRect(),
        vw = window.innerWidth,
        vh = window.innerHeight;
      el.style.setProperty("--hf-menu-trigger-width", `${r.width}px`);
      const w = el.offsetWidth,
        h = el.offsetHeight;
      const above = r.top - GAP - h,
        below = r.bottom + GAP;
      let top = side === "top" ? above : below;
      if (side === "bottom" && below + h > vh - EDGE && above >= EDGE)
        top = above;
      if (side === "top" && above < EDGE && below + h <= vh - EDGE) top = below;
      const left =
        align === "end"
          ? r.right - w
          : align === "center"
            ? r.left + (r.width - w) / 2
            : r.left;
      const x = Math.max(EDGE, Math.min(left, vw - w - EDGE)),
        y = Math.max(EDGE, Math.min(top, vh - h - EDGE));
      el.style.top = `${y}px`;
      el.style.left = `${x}px`;
      el.style.transformOrigin = originIn(r, {
        left: x,
        top: y,
        width: w,
        height: h,
      });
    };
    place();
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
      try {
        el.hidePopover?.();
      } catch {
        /* already hidden */
      }
    };
  }, [open, anchor, pop, align, side]);
}

// Stops a menu's own moves where they are on screen: its opacity and scale,
// and how far open that is (by its scale, by its opacity under reduced
// motion), so a move that interrupts another starts from there.
function stop(el: HTMLElement, red: boolean) {
  const now = getComputedStyle(el),
    opacity = +now.opacity,
    scale = parseFloat(now.scale) || 1;
  el.getAnimations().forEach((a) => a.cancel());
  return {
    opacity,
    scale,
    open: Math.min(1, Math.max(0, red ? opacity : (scale - 0.96) / 0.04)),
  };
}

// A closing menu's exit, before it unmounts: a fade and a shrink toward .96
// at its origin, quicker than it opened (a fade alone under reduced motion),
// from where it is, in the share of the time it had opened (at least a
// fifth). While it leaves it takes neither focus nor a click.
function leave(el: HTMLElement) {
  const red = reducedMotion(),
    { opacity, scale, open } = stop(el, red);
  el.inert = true;
  el.setAttribute("aria-hidden", "true");
  return el.animate(
    red
      ? { opacity: [opacity, 0] }
      : { opacity: [opacity, 0], scale: [scale, 0.96] },
    {
      duration: (red ? 100 : 140) * Math.max(0.2, open),
      easing: RETURN,
      fill: "forwards",
    },
  );
}

// Whether a menu `open` says is shut is still on screen: it stays mounted
// until its exit lands, and opening it again meanwhile opens it from where
// it is, so a double click never flashes. Any top-layer surface of the kit
// opens and leaves with it (DateRangeFilter.tsx).
export function useShown(open: boolean, pop: RefObject<HTMLElement | null>) {
  const [was, setWas] = useState(open),
    [leaving, setLeaving] = useState(false),
    exit = useRef<Animation | null>(null);
  if (was !== open) {
    setWas(open);
    setLeaving(!open);
  }
  useLayoutEffect(() => {
    const el = pop.current,
      out = exit.current;
    if (open && out && el) {
      exit.current = null;
      out.onfinish = null;
      el.inert = false;
      el.removeAttribute("aria-hidden");
      const red = reducedMotion(),
        at = stop(el, red);
      el.animate(
        red
          ? { opacity: [at.opacity, 1] }
          : { opacity: [at.opacity, 1], scale: [at.scale, 1] },
        {
          duration: (red ? 150 : 200) * Math.max(0.2, 1 - at.open),
          easing: red ? "linear" : enterEasing(),
        },
      );
    } else if (!open && leaving && el && !out) {
      exit.current = leave(el);
      exit.current.onfinish = () => {
        exit.current = null;
        setLeaving(false);
      };
    }
  }, [open, leaving]);
  return open || leaving;
}

// The keys an open list answers, as a menu's do: Escape closes it and gives
// the focus back, Tab closes it, the arrows move through its items (round
// from the last to the first), Home and End go to its ends. Whether it
// answered the key.
function listKey(
  e: KeyboardEvent,
  list: HTMLElement[],
  close: (refocus?: boolean) => void,
) {
  const i = list.indexOf(document.activeElement as HTMLElement);
  if (e.key === "Escape") {
    e.preventDefault();
    e.stopPropagation();
    close();
  } else if (e.key === "Tab") close(false);
  else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    e.preventDefault();
    const step = e.key === "ArrowDown" ? 1 : -1;
    list[(i + step + list.length) % list.length]?.focus();
  } else if (e.key === "Home" || e.key === "End") {
    e.preventDefault();
    (e.key === "Home" ? list[0] : list[list.length - 1])?.focus();
  } else return false;
  return true;
}

// Button that opens a menu; closes on outside click, Escape, Tab or selection.
// The menu sits in the top layer at a fixed position next to its trigger, so
// overflow on any ancestor (sidebar, table, dialog) cannot clip it.
export function DropdownMenu({
  label,
  trigger,
  children,
  align = "start",
  side = "bottom",
  className,
  triggerClassName,
}: {
  // Accessible name of the trigger button.
  label: string;
  trigger: ReactNode;
  children: ReactNode;
  align?: "start" | "end";
  side?: "bottom" | "top";
  className?: string;
  triggerClassName?: string;
}) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null),
    button = useRef<HTMLButtonElement>(null),
    menu = useRef<HTMLDivElement>(null);
  const id = useId();
  const items = () => [
    ...(menu.current?.querySelectorAll<HTMLElement>(
      '[role^="menuitem"]:not([aria-disabled="true"])',
    ) || []),
  ];
  const shown = useShown(open, menu);
  usePlacement(shown, button, menu, align, side);
  useEffect(() => {
    if (!open) return;
    items()[0]?.focus();
    const outside = (e: PointerEvent) => {
      if (!root.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", outside);
    return () => document.removeEventListener("pointerdown", outside);
  }, [open]);
  const close = (refocus = true) => {
    setOpen(false);
    if (refocus) button.current?.focus();
  };
  const onKey = (e: KeyboardEvent) => void listKey(e, items(), close);
  return (
    <div ref={root} className={cx("hf-menu", className)}>
      <button
        ref={button}
        type="button"
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        className={cx("hf-menu-trigger", triggerClassName)}
        onClick={() => setOpen((v) => !v)}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown" && !open) {
            e.preventDefault();
            setOpen(true);
          }
        }}
      >
        {trigger}
      </button>
      {shown && (
        <div
          ref={menu}
          id={id}
          role="menu"
          popover="manual"
          aria-label={open ? label : undefined}
          className={cx("hf-menu-popover", `is-${align}`, `is-${side}`)}
          onKeyDown={onKey}
        >
          <MenuClose.Provider value={() => close()}>
            {children}
          </MenuClose.Provider>
        </div>
      )}
    </div>
  );
}

/** Where a context menu opens, and the element it was opened on. */
export type ContextMenuAt = { x: number; y: number; from: HTMLElement };

/**
 * The handlers that open a context menu on an element: a right-click opens
 * it at the pointer, the ContextMenu key or Shift+F10 at the element's
 * lower left (as does a contextmenu event the keyboard sent, which has no
 * pointer).
 */
export function contextMenuTrigger(open: (at: ContextMenuAt) => void) {
  const atElement = (el: HTMLElement): ContextMenuAt => {
    const r = el.getBoundingClientRect();
    return { x: r.left + 8, y: r.bottom, from: el };
  };
  return {
    onContextMenu: (e: MouseEvent<HTMLElement>) => {
      e.preventDefault();
      open(
        e.clientX || e.clientY
          ? { x: e.clientX, y: e.clientY, from: e.currentTarget }
          : atElement(e.currentTarget),
      );
    },
    onKeyDown: (e: KeyboardEvent<HTMLElement>) => {
      if (e.key !== "ContextMenu" && !(e.shiftKey && e.key === "F10")) return;
      e.preventDefault();
      open(atElement(e.currentTarget));
    },
  };
}

// A context menu's corner at the point, moved to its other side where it
// would leave the viewport, and kept inside it.
function placeAt(el: HTMLElement, x: number, y: number) {
  const vw = window.innerWidth,
    vh = window.innerHeight,
    w = el.offsetWidth,
    h = el.offsetHeight;
  const left = Math.max(
      EDGE,
      Math.min(x + w > vw - EDGE ? x - w : x, vw - w - EDGE),
    ),
    top = Math.max(
      EDGE,
      Math.min(y + h > vh - EDGE ? y - h : y, vh - h - EDGE),
    );
  el.style.left = `${left}px`;
  el.style.top = `${top}px`;
  // It grows from the corner at the point, flipped with it.
  el.style.transformOrigin = originIn(
    { left: x, top: y, width: 0, height: 0 },
    { left, top, width: w, height: h },
  );
}

/**
 * A menu opened at a point (`at`, from contextMenuTrigger), as DropdownMenu's
 * list: in the top layer, its first item focused, the arrow keys, Home and
 * End moving through its items, Escape closing it and giving the focus back
 * to the element it was opened on, as choosing an item does; Tab, a click
 * outside it, the window resizing or a scroll that moves that element
 * close it. The
 * caller holds whether it is open, and `onClose` closes it.
 */
export function ContextMenu({
  label,
  at,
  onClose,
  children,
}: {
  // Accessible name of the menu.
  label: string;
  at: ContextMenuAt;
  onClose: () => void;
  children: ReactNode;
}) {
  const menu = useRef<HTMLDivElement>(null),
    exit = useRef<Animation | null>(null);
  const items = () => [
    ...(menu.current?.querySelectorAll<HTMLElement>(
      '[role^="menuitem"]:not([aria-disabled="true"])',
    ) || []),
  ];
  // Focus goes back as the exit starts; onClose once it has landed, unless
  // it unmounted first. Leaving, it closes once.
  const close = (refocus = true) => {
    if (exit.current) return;
    if (refocus && at.from.isConnected) at.from.focus();
    exit.current = leave(menu.current!);
    exit.current.onfinish = onClose;
  };
  useEffect(
    () => () => {
      if (exit.current) exit.current.onfinish = null;
    },
    [],
  );
  useLayoutEffect(() => {
    const el = menu.current!;
    // Opened somewhere else while it was leaving: it comes back from there.
    if (exit.current) {
      exit.current.onfinish = null;
      exit.current.cancel();
      exit.current = null;
      el.inert = false;
      el.removeAttribute("aria-hidden");
      el.style.animation = "none";
      void el.offsetWidth;
      el.style.animation = "";
    }
    try {
      el.showPopover?.();
    } catch {
      /* already shown, or no Popover API: position: fixed still applies */
    }
    placeAt(el, at.x, at.y);
    items()[0]?.focus();
    const outside = (e: PointerEvent) => {
      if (!el.contains(e.target as Node)) close(false);
    };
    // Only a scroll that moves the element it was opened on.
    const away = (e: Event) => {
      if (e.type === "resize" || (e.target as Node).contains?.(at.from))
        close(false);
    };
    document.addEventListener("pointerdown", outside);
    window.addEventListener("resize", away);
    window.addEventListener("scroll", away, true);
    return () => {
      document.removeEventListener("pointerdown", outside);
      window.removeEventListener("resize", away);
      window.removeEventListener("scroll", away, true);
      try {
        el.hidePopover?.();
      } catch {
        /* already hidden */
      }
    };
  }, [at]);
  return (
    <div
      ref={menu}
      role="menu"
      popover="manual"
      aria-label={label}
      className="hf-menu-popover"
      onKeyDown={(e) => void listKey(e, items(), close)}
      onContextMenu={(e) => e.preventDefault()}
    >
      <MenuClose.Provider value={() => close()}>{children}</MenuClose.Provider>
    </div>
  );
}

export function MenuItem({
  icon: Icon,
  children,
  hint,
  to,
  href,
  onSelect,
  danger,
  disabled,
  checked,
  external,
  keys,
}: {
  icon?: LucideIcon;
  children: ReactNode;
  // Trailing text, e.g. a role.
  hint?: ReactNode;
  // A shortcut that does the same ("mod+K", kit/keys.ts): shown as a chip
  // where the hint goes, and said with the item (aria-keyshortcuts).
  keys?: string;
  // Router path; renders a Link.
  to?: string;
  // Plain URL (docs, downloads).
  href?: string;
  onSelect?: () => void;
  danger?: boolean;
  disabled?: boolean;
  // Renders a checkable item (menuitemradio) with a check mark.
  checked?: boolean;
  external?: boolean;
}) {
  const close = useContext(MenuClose);
  const role = checked === undefined ? "menuitem" : "menuitemradio";
  const content = (
    <>
      {checked !== undefined && (
        <Check
          size={14}
          aria-hidden
          className={cx("hf-menu-check", !checked && "is-hidden")}
        />
      )}
      {Icon && <Icon size={15} aria-hidden />}
      <span className="hf-menu-label">{children}</span>
      {(hint || keys) && (
        <span className="hf-menu-hint">
          {hint}
          {keys && <Kbd combo={keys} />}
        </span>
      )}
    </>
  );
  const props = {
    role,
    tabIndex: -1,
    "aria-keyshortcuts": keys ? ariaKeys(keys) : undefined,
    "aria-disabled": disabled || undefined,
    "aria-checked": checked,
    className: cx("hf-menu-item", danger && "is-danger"),
  } as const;
  if (to && !disabled)
    return (
      <Link {...props} to={to} onClick={() => (onSelect?.(), close())}>
        {content}
      </Link>
    );
  if (href && !disabled)
    return (
      <a
        {...props}
        href={href}
        target={external ? "_blank" : undefined}
        rel={external ? "noreferrer" : undefined}
        onClick={() => close()}
      >
        {content}
      </a>
    );
  return (
    <button
      {...props}
      type="button"
      disabled={disabled}
      onClick={() => {
        onSelect?.();
        close();
      }}
    >
      {content}
    </button>
  );
}
export const MenuSeparator = () => (
  <div role="separator" className="hf-menu-separator" />
);
export const MenuLabel = ({ children }: { children: ReactNode }) => (
  <div className="hf-menu-group-label" role="presentation">
    {children}
  </div>
);
// A heading row in normal case, e.g. the signed-in user and their role.
export const MenuHeader = ({
  title,
  subtitle,
}: {
  title: ReactNode;
  subtitle?: ReactNode;
}) => (
  <div className="hf-menu-header" role="presentation">
    <strong>{title}</strong>
    {subtitle && <small>{subtitle}</small>}
  </div>
);

export type SelectOption<V extends string = string> = {
  value: V;
  label: string;
  // Trailing text in the list, e.g. what a role can do.
  hint?: string;
  disabled?: boolean;
};

// Single-choice field in place of a native <select>, whose OS popup ignores
// the theme: the trigger shows the chosen option and opens a listbox in the
// menu popover. onChange fires only for a different, enabled option. Inside
// a <label> the label's text opens it too; options are buttons, so a click
// on one never reaches the label's control.
export function Select<V extends string>({
  label,
  value,
  onChange,
  options,
  placeholder = "Choose…",
  disabled,
  autoFocus,
  className,
  align = "start",
}: {
  // Accessible name of the trigger and the open list (a list leaving after
  // it closed has none, so the name finds the trigger alone).
  label: string;
  value: V;
  onChange: (value: V) => void;
  options: readonly SelectOption<V>[];
  // Shown when no option has `value`.
  placeholder?: string;
  disabled?: boolean;
  // Focused first when its Dialog opens.
  autoFocus?: boolean;
  className?: string;
  // Which edge of the trigger the list lines up with: "end" for a field at
  // the right of its row, so a list wider than it stays over the row.
  align?: "start" | "end";
}) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null),
    button = useRef<HTMLButtonElement>(null),
    list = useRef<HTMLDivElement>(null),
    typed = useRef({ text: "", at: 0 });
  const id = useId();
  const chosen = options.find((o) => o.value === value);
  // Enabled options, in the order of `enabled` below.
  const items = () => [
    ...(list.current?.querySelectorAll<HTMLElement>(
      '[role="option"]:not([aria-disabled="true"])',
    ) || []),
  ];
  const enabled = options.filter((o) => !o.disabled);
  const shown = useShown(open, list);
  usePlacement(shown, button, list, align, "bottom");
  useEffect(() => {
    if (!open) return;
    (
      list.current?.querySelector<HTMLElement>(
        '[aria-selected="true"]:not([aria-disabled="true"])',
      ) ?? items()[0]
    )?.focus();
    // A wrapping label is inside: its click toggles the trigger itself.
    const outside = (e: PointerEvent) => {
      const at = e.target as Node;
      if (
        !root.current?.contains(at) &&
        ![...(button.current?.labels ?? [])].some((l) => l.contains(at))
      )
        setOpen(false);
    };
    document.addEventListener("pointerdown", outside);
    return () => document.removeEventListener("pointerdown", outside);
  }, [open]);
  const close = (refocus = true) => {
    setOpen(false);
    if (refocus) button.current?.focus();
  };
  const onKey = (e: KeyboardEvent) => {
    const all = items(),
      i = all.indexOf(document.activeElement as HTMLElement);
    if (listKey(e, all, close)) return;
    if (
      e.key.length === 1 &&
      e.key !== " " &&
      !e.ctrlKey &&
      !e.metaKey &&
      !e.altKey
    ) {
      // Typeahead: a run of keys finds the option starting with them; one
      // key again moves on to the next option with that letter.
      const prev = typed.current,
        text =
          (e.timeStamp - prev.at < 700 ? prev.text : "") + e.key.toLowerCase();
      typed.current = { text, at: e.timeStamp };
      const from = text.length === 1 ? i + 1 : Math.max(i, 0),
        order = [...enabled.slice(from), ...enabled.slice(0, from)],
        hit = order.find((o) => o.label.toLowerCase().startsWith(text));
      if (hit) all[enabled.indexOf(hit)]?.focus();
    }
  };
  return (
    <div ref={root} className={cx("hf-select", className)}>
      <button
        ref={button}
        type="button"
        role="combobox"
        aria-label={label}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        disabled={disabled}
        data-autofocus={autoFocus ? "" : undefined}
        className="hf-select-trigger"
        onClick={() => setOpen((v) => !v)}
        onKeyDown={(e) => {
          if ((e.key === "ArrowDown" || e.key === "ArrowUp") && !open) {
            e.preventDefault();
            setOpen(true);
          }
        }}
      >
        <span className={cx("hf-select-value", !chosen && "is-placeholder")}>
          {chosen?.label ?? placeholder}
        </span>
        <ChevronDown size={15} aria-hidden />
      </button>
      {shown && (
        <div
          ref={list}
          id={id}
          role="listbox"
          popover="manual"
          aria-label={open ? label : undefined}
          className={cx(
            "hf-menu-popover",
            "hf-select-popover",
            `is-${align}`,
            "is-bottom",
          )}
          onKeyDown={onKey}
        >
          {options.map((o) => (
            <button
              key={o.value}
              type="button"
              role="option"
              tabIndex={-1}
              aria-selected={o.value === value}
              aria-disabled={o.disabled || undefined}
              className="hf-menu-item"
              onClick={() => {
                if (o.disabled) return;
                if (o.value !== value) onChange(o.value);
                close();
              }}
            >
              <Check
                size={14}
                aria-hidden
                className={cx(
                  "hf-menu-check",
                  o.value !== value && "is-hidden",
                )}
              />
              <span className="hf-menu-label">{o.label}</span>
              {o.hint && <span className="hf-menu-hint">{o.hint}</span>}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
