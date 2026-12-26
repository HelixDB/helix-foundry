import {
  useEffect,
  useState,
  type ButtonHTMLAttributes,
  type ReactNode,
} from "react";
import { Check, Copy, type LucideIcon } from "lucide-react";
import type { ButtonSize, ButtonVariant } from "./Button";
import { useToasts } from "./Toaster";
import { cx } from "./util";

/**
 * Copies text to the clipboard and says how it went: `Copied the answer`
 * (success, or only to screen readers when `quiet`: the control confirmed
 * it in place), or why it couldn't. `what` names the thing, article
 * included ("the answer", "ontology.toml"). Resolves true once copied.
 */
export function useCopy() {
  const toasts = useToasts();
  return async (text: string, what: string, quiet = false) => {
    try {
      if (!navigator.clipboard?.writeText) throw new Error("no clipboard");
      await navigator.clipboard.writeText(text);
    } catch {
      toasts.notify(
        `Couldn’t copy ${what}: allow this site to use the clipboard, then try again.`,
        { tone: "error" },
      );
      return false;
    }
    if (quiet) toasts.announce(`Copied ${what}`);
    else toasts.notify(`Copied ${what}`, { tone: "success" });
    return true;
  };
}

// How long the done state holds before the button is back at rest.
const HOLD_MS = 1100;

/**
 * A button that copies, and answers in place: its icon turns into a check
 * and its label into "Copied" for a moment, in the same grid cell so the
 * wider of the two sets the width and nothing beside it moves. The done
 * label is aria-hidden (the name stays the same); screen readers are told
 * "Copied <what>". A failure says so in an error toast. With no children it
 * is icon only, named by its aria-label.
 */
export function CopyButton({
  text,
  what,
  variant = "secondary",
  size = "md",
  icon: Icon = Copy,
  onCopied,
  className,
  children,
  ...rest
}: {
  // What to copy, or a function that makes it at the click.
  text: string | (() => string);
  what: string;
  variant?: ButtonVariant;
  size?: ButtonSize;
  icon?: LucideIcon;
  onCopied?: () => void;
  children?: ReactNode;
} & Omit<ButtonHTMLAttributes<HTMLButtonElement>, "onClick" | "children">) {
  const copy = useCopy(),
    [done, setDone] = useState(0);
  useEffect(() => {
    if (!done) return;
    const t = setTimeout(() => setDone(0), HOLD_MS);
    return () => clearTimeout(t);
  }, [done]);
  const px = size === "sm" ? 14 : 16;
  return (
    <button
      type="button"
      className={cx(
        "hf-btn",
        `hf-btn--${variant}`,
        `hf-btn--${size}`,
        !children && "hf-btn--icon",
        "hf-copy",
        className,
      )}
      data-copied={done ? "" : undefined}
      {...rest}
      onClick={async () => {
        if (await copy(typeof text === "string" ? text : text(), what, true)) {
          setDone((n) => n + 1);
          onCopied?.();
        }
      }}
    >
      <span className="hf-copy-swap">
        <span className="hf-copy-rest">
          <Icon size={px} aria-hidden />
          {children}
        </span>
        <span className="hf-copy-done" aria-hidden>
          <Check size={px} aria-hidden />
          {children && "Copied"}
        </span>
      </span>
    </button>
  );
}
