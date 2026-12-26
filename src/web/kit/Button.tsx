import {
  useEffect,
  useId,
  useRef,
  useState,
  type AnchorHTMLAttributes,
  type ButtonHTMLAttributes,
  type MouseEvent,
  type ReactNode,
} from "react";
import { Link, type LinkProps } from "react-router-dom";
import { LoaderCircle, type LucideIcon } from "lucide-react";
import { usePlacement } from "./Menu";
import { cx } from "./util";

export type ButtonVariant =
  | "primary"
  | "secondary"
  | "ghost"
  | "accent"
  | "danger";
export type ButtonSize = "sm" | "md" | "lg";
type Common = {
  variant?: ButtonVariant;
  size?: ButtonSize;
  icon?: LucideIcon;
  iconRight?: LucideIcon;
  children?: ReactNode;
};
const classes = (
  variant: ButtonVariant,
  size: ButtonSize,
  extra?: string,
  iconOnly?: boolean,
) =>
  cx(
    "hf-btn",
    `hf-btn--${variant}`,
    `hf-btn--${size}`,
    iconOnly && "hf-btn--icon",
    extra,
  );
const iconSize = (size: ButtonSize) => (size === "sm" ? 14 : 16);

/** A spinner shows only once the work has taken this long… */
export const SPINNER_DELAY_MS = 100;
/** …and, once shown, stays at least this long, so it never flashes. */
export const SPINNER_MIN_MS = 500;
/**
 * How long until a busy button's spinner should next change, given whether
 * the work is pending and when the spinner was shown (null: not shown);
 * null when it stays as it is.
 *
 * ```ts
 * spinnerWait(true, null, 0); // 100: show it after the delay
 * spinnerWait(false, 1000, 1200); // 300: keep it to its minimum
 * spinnerWait(false, null, 0); // null: never shown, nothing to hide
 * ```
 */
export function spinnerWait(
  pending: boolean,
  shownAt: number | null,
  now: number,
): number | null {
  if (pending) return shownAt === null ? SPINNER_DELAY_MS : null;
  return shownAt === null ? null : Math.max(0, shownAt + SPINNER_MIN_MS - now);
}

// While busy or off for a reason a button stays focusable (aria-disabled,
// never `disabled`, which sends the focus to <body>) and takes no click: a
// click is cancelled, so a submit button doesn't submit its form either.
// One off for a reason takes the focus on a tap, so its reason shows.
const inert = (why: boolean) => (e: MouseEvent<HTMLButtonElement>) => {
  e.preventDefault();
  e.stopPropagation();
  if (why) e.currentTarget.focus();
};

/** How long a pointer rests on an off button before its reason shows. */
const WHY_HOVER_MS = 400;
type Own = ButtonHTMLAttributes<HTMLButtonElement>;
/**
 * Why a button is off: the props its button takes in place of the caller's
 * own (`rest`, whose handlers still run) and the tooltip it holds. The
 * reason is the button's accessible description (`aria-describedby`,
 * beside any the caller gave) and shows under it after 400 ms of hover and
 * at once on focus (a tap or a click focuses it), until Escape, blur or
 * the pointer leaves. The tooltip is in the top layer, placed from the
 * button's rect, so no clipping container cuts it off and the button's
 * dimming doesn't fade it; it stays out of the button's name.
 */
function useWhy(why: string | undefined, rest: Own) {
  const id = useId(),
    anchor = useRef<HTMLButtonElement>(null),
    pop = useRef<HTMLSpanElement>(null),
    timer = useRef<ReturnType<typeof setTimeout>>(undefined),
    [hovered, setHovered] = useState(false),
    [focused, setFocused] = useState(false),
    open = !!why && (hovered || focused);
  usePlacement(open, anchor, pop, "center", "bottom");
  useEffect(() => () => clearTimeout(timer.current), []);
  const hide = () => {
    clearTimeout(timer.current);
    setHovered(false);
    setFocused(false);
  };
  const props: Own & { ref: typeof anchor } = {
    ...rest,
    ref: anchor,
    "aria-describedby": cx(rest["aria-describedby"], why && id) || undefined,
    onPointerEnter: (e) => {
      rest.onPointerEnter?.(e);
      if (!why || e.pointerType !== "mouse") return;
      clearTimeout(timer.current);
      timer.current = setTimeout(() => setHovered(true), WHY_HOVER_MS);
    },
    onPointerLeave: (e) => {
      rest.onPointerLeave?.(e);
      clearTimeout(timer.current);
      setHovered(false);
    },
    onFocus: (e) => {
      rest.onFocus?.(e);
      if (why) setFocused(true);
    },
    onBlur: (e) => {
      rest.onBlur?.(e);
      hide();
    },
    onKeyDown: (e) => {
      rest.onKeyDown?.(e);
      // Escape closes the reason first, not the dialog it sits in.
      if (e.key !== "Escape" || !open) return;
      e.preventDefault();
      e.stopPropagation();
      hide();
    },
  };
  return {
    props,
    tooltip: why && (
      <span
        ref={pop}
        id={id}
        popover="manual"
        aria-hidden
        className={cx("hf-btn-why", open && "is-open")}
      >
        {why}
      </span>
    ),
  };
}

/**
 * A button. `pending` keeps its width, place and focus while its work runs:
 * it is busy and takes no clicks at once, and shows a spinner (over its
 * icon, else over its label) after 100 ms, for at least 500 ms.
 * `disabledReason` turns it off and says why, on hover, focus and tap,
 * and as its accessible description; plain `disabled` is for a button
 * whose reason is on screen.
 */
export function Button({
  variant = "secondary",
  size = "md",
  icon: Icon,
  iconRight: IconRight,
  pending = false,
  disabledReason,
  className,
  children,
  type = "button",
  disabled,
  onClick,
  ...rest
}: Common &
  ButtonHTMLAttributes<HTMLButtonElement> & {
    pending?: boolean;
    disabledReason?: string;
  }) {
  const [shownAt, setShownAt] = useState<number | null>(null);
  useEffect(() => {
    const wait = spinnerWait(pending, shownAt, Date.now());
    if (wait === null) return;
    const timer = setTimeout(
      () => setShownAt(pending ? Date.now() : null),
      wait,
    );
    return () => clearTimeout(timer);
  }, [pending, shownAt]);
  const spinning = shownAt !== null,
    busy = pending || spinning,
    off = busy || !!disabledReason,
    spinner = (
      <LoaderCircle size={iconSize(size)} className="hf-spin" aria-hidden />
    ),
    why = useWhy(busy ? undefined : disabledReason, rest);
  return (
    <button
      {...why.props}
      type={type}
      className={cx(
        classes(variant, size, className, !children),
        spinning && !Icon && "is-spinning",
      )}
      disabled={(disabled && !off) || undefined}
      aria-disabled={off || undefined}
      aria-busy={busy || undefined}
      onClick={off ? inert(!busy) : onClick}
    >
      {spinning && Icon ? (
        <span className="hf-btn-spinner is-inline">{spinner}</span>
      ) : (
        Icon && <Icon size={iconSize(size)} aria-hidden />
      )}
      {children}
      {IconRight && <IconRight size={iconSize(size)} aria-hidden />}
      {spinning && !Icon && <span className="hf-btn-spinner">{spinner}</span>}
      {why.tooltip}
    </button>
  );
}
// A router link styled as a button.
export function ButtonLink({
  variant = "secondary",
  size = "md",
  icon: Icon,
  iconRight: IconRight,
  className,
  children,
  ...rest
}: Common & LinkProps) {
  return (
    <Link className={classes(variant, size, className, !children)} {...rest}>
      {Icon && <Icon size={iconSize(size)} aria-hidden />}
      {children}
      {IconRight && <IconRight size={iconSize(size)} aria-hidden />}
    </Link>
  );
}
// An external or download link styled as a button.
export function ButtonAnchor({
  variant = "secondary",
  size = "md",
  icon: Icon,
  className,
  children,
  ...rest
}: Common & AnchorHTMLAttributes<HTMLAnchorElement>) {
  return (
    <a className={classes(variant, size, className, !children)} {...rest}>
      {Icon && <Icon size={iconSize(size)} aria-hidden />}
      {children}
    </a>
  );
}
// Icon-only button; `label` is its accessible name and tooltip (unless
// `title` says more), and `disabledReason`, as Button's, turns it off and
// is its tooltip instead.
export function IconButton({
  label,
  icon: Icon,
  variant = "ghost",
  size = "md",
  className,
  type = "button",
  disabledReason,
  disabled,
  onClick,
  title = label,
  ...rest
}: {
  label: string;
  icon: LucideIcon;
  variant?: ButtonVariant;
  size?: ButtonSize;
  disabledReason?: string;
} & Omit<ButtonHTMLAttributes<HTMLButtonElement>, "children">) {
  const why = useWhy(disabledReason, rest);
  return (
    <button
      {...why.props}
      type={type}
      aria-label={label}
      title={disabledReason ? undefined : title}
      className={classes(variant, size, className, true)}
      disabled={(disabled && !disabledReason) || undefined}
      aria-disabled={!!disabledReason || undefined}
      onClick={disabledReason ? inert(true) : onClick}
    >
      <Icon size={iconSize(size)} aria-hidden />
      {why.tooltip}
    </button>
  );
}
