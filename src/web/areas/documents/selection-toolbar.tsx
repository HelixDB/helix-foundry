import { useEffect, useRef, type KeyboardEvent, type RefObject } from "react";
import { Sparkles } from "lucide-react";
import { Button, CopyButton, usePreview } from "../../kit";
import { useShell } from "../../shell/context";
import { passagePrompt, toolbarPlace } from "./passage";

const REDUCED = "(prefers-reduced-motion: reduce)";
// A keyboard selection shows the toolbar once it has held this long.
const KEYBOARD_IDLE = 300;

/**
 * The toolbar over a passage selected in a document's text (`host`): Ask
 * Founder about this, which opens Founder's dock on a new thread whose
 * composer quotes the passage (sent only when the person sends it), and
 * Copy. One element, mounted once, in the top layer: it shows when the
 * pointer comes up on a selection (never during the drag), or once a
 * keyboard selection holds still, above the selection's first line in view
 * and centred on it (toolbarPlace), and glides as the selection changes.
 * Its buttons keep the selection. It is a toolbar with one Tab stop and the
 * arrow keys, reached with Alt+F10; Escape goes back to the text with the
 * selection as it was. Nothing where Founder isn't, or in a page preview.
 */
export function SelectionToolbar({
  host,
  name,
}: {
  host: RefObject<HTMLElement | null>;
  // The document's name, as Founder is told it.
  name: string;
}) {
  const shell = useShell(),
    preview = usePreview(),
    on = shell.assistant.available && !preview;
  const bar = useRef<HTMLDivElement>(null),
    // The passage the buttons act on, and where focus was before Alt+F10.
    passage = useRef(""),
    range = useRef<Range | null>(null),
    before = useRef<HTMLElement | null>(null),
    hideRef = useRef<() => void>(() => {});
  useEffect(() => {
    const text = host.current,
      el = bar.current;
    if (!on || !text || !el) return;
    let down = false,
      shown = false,
      idle = 0,
      frame = 0,
      leaving: Animation | null = null;
    const still = () => !!window.matchMedia?.(REDUCED).matches;
    const selected = () => {
      const sel = window.getSelection();
      if (!sel || sel.isCollapsed || !sel.rangeCount) return null;
      const r = sel.getRangeAt(0);
      if (!text.contains(r.commonAncestorContainer)) return null;
      const t = sel.toString().trim();
      return t ? { r, t } : null;
    };
    const place = (glide: boolean) => {
      const s = selected();
      if (!s) return hide();
      passage.current = s.t;
      range.current = s.r.cloneRange();
      const at = toolbarPlace(
        [...s.r.getClientRects()].filter((r) => r.width > 0),
        text.getBoundingClientRect(),
        { width: el.offsetWidth, height: el.offsetHeight },
        { width: window.innerWidth, height: window.innerHeight },
        !!window.matchMedia?.("(hover: none)").matches,
      );
      el.style.transition = glide && !still() ? "" : "none";
      el.style.translate = `${at.x}px ${at.y}px`;
    };
    const show = () => {
      if (!selected()) return hide();
      if (shown) return place(true);
      shown = true;
      leaving?.cancel();
      leaving = null;
      try {
        el.showPopover?.();
      } catch {
        /* already shown, or no Popover API: position: fixed still applies */
      }
      el.dataset.open = "";
      place(false);
      if (!still())
        el.animate(
          [
            { opacity: 0, transform: "translateY(4px)" },
            { opacity: 1, transform: "none" },
          ],
          { duration: 160, easing: "cubic-bezier(0.2, 0, 0, 1)" },
        );
    };
    const hide = () => {
      clearTimeout(idle);
      if (!shown) return;
      shown = false;
      if (el.contains(document.activeElement)) before.current?.focus();
      const gone = () => {
        delete el.dataset.open;
        try {
          el.hidePopover?.();
        } catch {
          /* already hidden */
        }
      };
      if (still()) return gone();
      leaving = el.animate([{ opacity: 1 }, { opacity: 0 }], {
        duration: 120,
        easing: "cubic-bezier(0.2, 0, 0, 1)",
      });
      leaving.onfinish = () => {
        leaving = null;
        if (!shown) gone();
      };
    };
    hideRef.current = hide;
    // A drag in the text: nothing until the pointer comes up.
    const pointerDown = () => {
      down = true;
      hide();
    };
    const pointerUp = () => {
      if (!down) return;
      down = false;
      // The selection settles after the event (a double click's word).
      setTimeout(show);
    };
    // A long press that selects ends here, not in pointerup: the browser
    // takes the gesture. Its selection shows once it holds still, as a
    // keyboard's does (its handles may still be moving it).
    const pointerCancel = () => {
      if (!down) return;
      down = false;
      clearTimeout(idle);
      idle = window.setTimeout(show, KEYBOARD_IDLE);
    };
    const selectionChange = () => {
      if (down) return;
      clearTimeout(idle);
      if (!selected()) return hide();
      if (shown) place(true);
      else idle = window.setTimeout(show, KEYBOARD_IDLE);
    };
    const keyDown = (e: globalThis.KeyboardEvent) => {
      if (e.altKey && e.key === "F10" && selected()) {
        e.preventDefault();
        before.current =
          document.activeElement instanceof HTMLElement
            ? document.activeElement
            : null;
        show();
        el.querySelector<HTMLElement>("button")?.focus();
      } else if (e.key === "Escape" && shown && !el.contains(e.target as Node))
        hide();
    };
    const moved = () => {
      if (!shown) return;
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => place(false));
    };
    text.addEventListener("pointerdown", pointerDown);
    document.addEventListener("pointerup", pointerUp);
    document.addEventListener("pointercancel", pointerCancel);
    document.addEventListener("selectionchange", selectionChange);
    document.addEventListener("keydown", keyDown);
    window.addEventListener("scroll", moved, true);
    window.addEventListener("resize", moved);
    return () => {
      clearTimeout(idle);
      cancelAnimationFrame(frame);
      text.removeEventListener("pointerdown", pointerDown);
      document.removeEventListener("pointerup", pointerUp);
      document.removeEventListener("pointercancel", pointerCancel);
      document.removeEventListener("selectionchange", selectionChange);
      document.removeEventListener("keydown", keyDown);
      window.removeEventListener("scroll", moved, true);
      window.removeEventListener("resize", moved);
      try {
        el.hidePopover?.();
      } catch {
        /* already hidden */
      }
    };
  }, [on, host]);
  if (!on) return null;
  // The arrow keys between its buttons; Escape back to the text, the
  // selection as it was.
  const keys = (e: KeyboardEvent<HTMLDivElement>) => {
    const buttons = [...e.currentTarget.querySelectorAll("button")],
      i = buttons.indexOf(document.activeElement as HTMLButtonElement);
    if (e.key === "ArrowRight" || e.key === "ArrowLeft") {
      e.preventDefault();
      const step = e.key === "ArrowRight" ? 1 : -1;
      buttons[(i + step + buttons.length) % buttons.length]?.focus();
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      const r = range.current;
      hideRef.current();
      if (r) {
        const sel = window.getSelection();
        sel?.removeAllRanges();
        sel?.addRange(r);
      }
    }
  };
  return (
    <div
      ref={bar}
      role="toolbar"
      aria-label="Selected text"
      popover="manual"
      className="dc-select-bar"
      onKeyDown={keys}
      // A press on it keeps the selection (and the focus where it is).
      onPointerDown={(e) => e.preventDefault()}
      onMouseDown={(e) => e.preventDefault()}
    >
      <Button
        size="sm"
        variant="ghost"
        icon={Sparkles}
        onClick={() => {
          shell.assistant.compose(
            passagePrompt(passage.current, name),
            "document",
          );
          hideRef.current();
        }}
      >
        Ask Founder about this
      </Button>
      <CopyButton
        size="sm"
        variant="ghost"
        tabIndex={-1}
        text={() => passage.current}
        what="the passage"
      >
        Copy
      </CopyButton>
    </div>
  );
}
