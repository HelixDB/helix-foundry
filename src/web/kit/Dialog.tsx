import { useEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { X } from "lucide-react";
import { Button } from "./Button";
import { usePreview } from "./hooks";
import { cx } from "./util";

// Native modal <dialog>: focus trap, Escape and backdrop close, focus restore.
// Opening focuses the first [data-autofocus] element, else the first control.
// Rendered into <body>, so it inherits no text styles from where it is opened
// (a grid cell's nowrap, a muted color). React events still bubble to the
// component that renders it. A page preview (usePreview) shows none: it
// would leave the preview for the top layer and take the focus.
export function Dialog({
  title,
  description,
  onClose,
  footer,
  size = "md",
  variant = "center",
  className,
  hideTitle,
  replayBlock,
  children,
}: {
  title: string;
  description?: ReactNode;
  onClose: () => void;
  footer?: ReactNode;
  size?: "sm" | "md" | "lg" | "xl";
  // "drawer" slides in from the right edge.
  variant?: "center" | "drawer";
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
    // Where the last press began: a text selection that starts in a field
    // and ends over the backdrop keeps the dialog (and what was typed).
    pressed = useRef<EventTarget | null>(null);
  close.current = onClose;
  useEffect(() => {
    if (preview) return;
    const el = ref.current!,
      previous = document.activeElement as HTMLElement | null;
    el.showModal();
    el.querySelector<HTMLElement>("[data-autofocus]")?.focus();
    const cancel = (e: Event) => {
      e.preventDefault();
      close.current();
    };
    el.addEventListener("cancel", cancel);
    return () => {
      el.removeEventListener("cancel", cancel);
      el.close();
      previous?.focus();
    };
  }, [preview]);
  if (preview) return null;
  return createPortal(
    <dialog
      ref={ref}
      aria-label={title}
      data-replay-block={replayBlock || undefined}
      className={cx(
        "hf-dialog",
        `hf-dialog--${size}`,
        `hf-dialog--${variant}`,
        className,
      )}
      onMouseDown={(e) => (pressed.current = e.target)}
      onClick={(e) => {
        if (e.target === e.currentTarget && pressed.current === e.target)
          onClose();
      }}
    >
      <div className="hf-dialog-card">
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
              onClick={onClose}
            >
              <X size={16} aria-hidden />
            </button>
          </div>
        )}
        <div className="hf-dialog-body">{children}</div>
        {footer && <div className="hf-dialog-foot">{footer}</div>}
      </div>
    </dialog>,
    document.body,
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
      footer={
        <>
          <Button
            onClick={onCancel}
            data-autofocus={tone === "danger" ? "" : undefined}
          >
            {cancelLabel}
          </Button>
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
