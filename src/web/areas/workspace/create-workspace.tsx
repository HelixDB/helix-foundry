import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { LOCAL } from "../../../shared/deployment";
import { Button, Dialog } from "../../kit";
import { firstTouch, trackEvent } from "../../analytics";
import { createWorkspace, slugify } from "../../workspaces";
import { errorText } from "../../api";

// Creates a workspace in the stamp's default region and opens it.
export function CreateWorkspaceDialog({
  onClose,
  onCreated,
}: {
  onClose: () => void;
  onCreated: (id: string) => void;
}) {
  const [name, setName] = useState(""),
    [error, setError] = useState(""),
    [pending, setPending] = useState(false);
  const qc = useQueryClient(),
    slug = slugify(name);
  return (
    <Dialog
      title="Create a workspace"
      description={
        LOCAL
          ? "A new workspace starts with its own data and ontology."
          : "A new workspace starts with its own data, ontology and team."
      }
      size="sm"
      onClose={onClose}
    >
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          setPending(true);
          setError("");
          try {
            const w = await createWorkspace(name);
            trackEvent("workspace_created", firstTouch());
            await qc.invalidateQueries({ queryKey: ["whoami"] });
            await qc.invalidateQueries({ queryKey: ["workspaces"] });
            onCreated(w.id);
          } catch (err) {
            setError(errorText(err));
          } finally {
            setPending(false);
          }
        }}
      >
        <label className="hf-field">
          <span>Workspace name</span>
          <input
            required
            data-autofocus
            maxLength={100}
            placeholder="e.g. Acme"
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          {name.trim() && (
            <small>
              {slug ? (
                <>
                  Its address will be <code>{slug}</code>, with a short suffix
                  if that’s taken.
                </>
              ) : (
                "Use at least one letter or number."
              )}
            </small>
          )}
        </label>
        {error && (
          <p role="alert" className="hf-form-error">
            {error}
          </p>
        )}
        <div className="hf-form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button
            type="submit"
            variant="primary"
            pending={pending}
            disabled={!slug}
          >
            Create workspace
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
