import { useState } from "react";
import { createRoot } from "react-dom/client";
import { Dialog, useDialogDismiss } from "../../../src/web/kit/Dialog";

// The kit's Dialog on its own (dialog.spec.ts): opened by a button, as a
// centred dialog or, where the root says so, a drawer; while Busy is
// ticked its caller refuses to close it, and counts what it was asked.

function Cancel() {
  const dismiss = useDialogDismiss();
  return (
    <button type="button" onClick={() => dismiss?.()}>
      Cancel
    </button>
  );
}

function Host({ variant }: { variant: "center" | "drawer" }) {
  const [open, setOpen] = useState(false),
    [busy, setBusy] = useState(true),
    [asked, setAsked] = useState(0),
    [closed, setClosed] = useState(0);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open
      </button>
      <output>{closed} closed</output>
      {open && (
        <Dialog
          title="Sending"
          size="sm"
          variant={variant}
          beforeClose={() => {
            if (!busy) return true;
            setAsked((n) => n + 1);
            return false;
          }}
          onClose={() => {
            setOpen(false);
            setClosed((n) => n + 1);
          }}
          footer={<Cancel />}
        >
          <p role="status">{asked} refused</p>
          <label>
            <input
              type="checkbox"
              checked={busy}
              onChange={(e) => setBusy(e.target.checked)}
            />
            Busy
          </label>
        </Dialog>
      )}
    </>
  );
}

const root = document.getElementById("root")!;
createRoot(root).render(
  <Host variant={root.dataset.variant === "drawer" ? "drawer" : "center"} />,
);
