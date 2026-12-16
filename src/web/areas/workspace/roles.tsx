import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Button,
  ConfirmDialog,
  Panel,
  Select,
  SkeletonText,
  formatDate,
} from "../../kit";
import { useWorkspace } from "../../ui";
import { rolesQuery, setRoles } from "./roles-api";
import {
  AREAS,
  DEFAULTS,
  LEVELS,
  ROLES,
  changes,
  choices,
  isDefault,
  matrixOf,
  toRequest,
  type Matrix,
} from "./roles-model";

// Settings › Roles: what admins and members may do in each area, a row per
// area and a column per role. Owners may do everything, so their column is
// fixed. Owners set the others, never above what the role could do before
// Roles (roles-model.ts DEFAULTS), and confirm what a save changes; admins
// read it. Members don't see the page (settings-pages.ts `manage`). Not in
// a local build, which has one owner.

const levelLabel = (l: string) => LEVELS.find((x) => x.key === l)!.label;

export function RolesTab() {
  const { id } = useWorkspace(),
    query = useQuery(rolesQuery(id));
  const title = "What each role can do",
    subtitle =
      "Hidden takes an area out of the sidebar and refuses its pages; View lets people look but change nothing; Edit is everything the role can do.";
  if (query.isPending)
    return (
      <Panel title={title} subtitle={subtitle}>
        <SkeletonText lines={8} />
      </Panel>
    );
  if (!query.data)
    return (
      <Panel title={title} subtitle={subtitle}>
        <p role="alert" className="hf-form-error">
          Couldn’t read the roles. {query.error?.message}
        </p>
        <Button size="sm" onClick={() => void query.refetch()}>
          Retry
        </Button>
      </Panel>
    );
  const p = query.data;
  return (
    <Panel title={title} subtitle={subtitle}>
      {/* A save starts the form again from what was stored. */}
      <RolesForm
        key={p.updatedAt ?? ""}
        stored={matrixOf(p)}
        canChange={!!p.canChange}
      />
      {p.updatedAt && (
        <p className="wk-note">
          Last changed on {formatDate(p.updatedAt, false)}.
        </p>
      )}
    </Panel>
  );
}

function RolesForm({
  stored,
  canChange,
}: {
  stored: Matrix;
  canChange: boolean;
}) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient();
  const [draft, setDraft] = useState(stored),
    [confirming, setConfirming] = useState(false),
    [pending, setPending] = useState(false),
    [error, setError] = useState("");
  const diff = changes(stored, draft);
  const save = async () => {
    setPending(true);
    setError("");
    try {
      qc.setQueryData(
        rolesQuery(id).queryKey,
        await setRoles(id, toRequest(draft)),
      );
      setConfirming(false);
      notify("Roles saved");
    } catch (e) {
      setConfirming(false);
      setError((e as Error).message);
    } finally {
      setPending(false);
    }
  };
  return (
    <>
      <div className="table-scroll wk-roles">
        <table>
          <thead>
            <tr>
              <th scope="col">Area</th>
              <th scope="col">Owner</th>
              {ROLES.map((r) => (
                <th key={r.key} scope="col">
                  {r.label}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {AREAS.map((a) => (
              <tr key={a.key}>
                <th scope="row">
                  {a.label}
                  <small>{a.covers}</small>
                </th>
                <td>
                  <span className="wk-roles-fixed">Edit</span>
                </td>
                {ROLES.map((r) => (
                  <td key={r.key}>
                    <Select
                      label={`${r.label}s: ${a.label}`}
                      value={draft[r.key][a.key]}
                      disabled={!canChange || pending}
                      options={choices(r.key, a.key).map((l) => ({
                        value: l,
                        label: levelLabel(l),
                      }))}
                      onChange={(l) =>
                        setDraft((d) => ({
                          ...d,
                          [r.key]: { ...d[r.key], [a.key]: l },
                        }))
                      }
                    />
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <p className="wk-note">
        A role never gets more than it had before Roles: members only view
        ontologies, connectors, usage and settings.
      </p>
      {error && (
        <p role="alert" className="hf-form-error">
          {error}
        </p>
      )}
      {canChange ? (
        <div className="hf-form-actions">
          <Button
            variant="primary"
            disabled={!diff.length}
            onClick={() => setConfirming(true)}
          >
            Save
          </Button>
          <Button
            disabled={isDefault(draft) || pending}
            onClick={() => setDraft(DEFAULTS)}
          >
            Reset to defaults
          </Button>
        </div>
      ) : (
        <p className="wk-note">Only owners change what roles can do.</p>
      )}
      {confirming && (
        <ConfirmDialog
          title="Change what roles can do?"
          description="People in these roles see the change on their next page:"
          confirmLabel="Save"
          pending={pending}
          onConfirm={() => void save()}
          onCancel={() => setConfirming(false)}
        >
          <ul aria-label="What changes">
            {diff.map((line) => (
              <li key={line}>{line}</li>
            ))}
          </ul>
        </ConfirmDialog>
      )}
    </>
  );
}
