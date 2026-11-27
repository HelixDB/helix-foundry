import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { LayoutDashboard } from "lucide-react";
import { Button, ButtonLink, Dialog, Select, SkeletonText } from "../../kit";
import { sentence } from "../../api";
import { useWorkspace } from "../../ui";
import { dashboardRefusal, parseSpec, tileTitle } from "../dashboards/model";
import { dashboardPaths } from "../dashboards/paths";
import {
  dashboardQueries,
  keepDashboard,
  updateDashboard,
} from "../dashboards/queries";
import { useOntology } from "../ontology/scope";
import { withTile, type Evidence } from "./model";
import { fromReadAnswer } from "./model";

// "Add to dashboard" on a finding: an evidence's typed query as a tile of its
// own, last, on a dashboard the person may change. Every evidence read of
// the engine is a typed query, so it reads the load that is current when the
// dashboard opens, as an Analyst answer's pinned tile does. A dashboard
// changed meanwhile is read again and the tile added to it as it is now.

export function AddToDashboard({
  evidence,
  title,
}: {
  evidence: readonly Evidence[];
  title: string;
}) {
  const { id: ws, grantee } = useWorkspace();
  const [open, setOpen] = useState(false);
  const queries = evidence.filter(
    (e) => e.at.k !== "history" && !!fromReadAnswer(e),
  );
  if (grantee || !queries.length) return null;
  return (
    <>
      <Button icon={LayoutDashboard} onClick={() => setOpen(true)}>
        Add to dashboard
      </Button>
      {open && (
        <AddDialog
          ws={ws}
          evidence={queries}
          title={title}
          onClose={() => setOpen(false)}
        />
      )}
    </>
  );
}

function AddDialog({
  ws,
  evidence,
  title,
  onClose,
}: {
  ws: string;
  evidence: Evidence[];
  title: string;
  onClose: () => void;
}) {
  const qc = useQueryClient(),
    { id: o } = useOntology();
  const list = useQuery(dashboardQueries.list(ws));
  const editable = (list.data?.dashboards || [])
    .filter((d) => d.canEdit)
    .sort(
      (a, b) =>
        Number(!!a.pinned) - Number(!!b.pinned) ||
        (b.updatedAt || "").localeCompare(a.updatedAt || ""),
    );
  const [chosen, setChosen] = useState(""),
    [which, setWhich] = useState(evidence[0]!.id),
    [name, setName] = useState(title.slice(0, 80)),
    [pending, setPending] = useState(false),
    [error, setError] = useState(""),
    [done, setDone] = useState<{ id: string; name: string } | null>(null);
  const target =
    chosen || editable.find((d) => !d.pinned)?.id || editable[0]?.id || "";
  const add = async () => {
    setPending(true);
    setError("");
    try {
      const ev = evidence.find((e) => e.id === which)!;
      const read = fromReadAnswer(ev)!;
      const put = async (id: string) => {
        const d = (
          await qc.fetchQuery({
            ...dashboardQueries.dashboard(ws, id),
            staleTime: 0,
          })
        ).dashboard;
        const spec = parseSpec(d.specJson || "");
        const next =
          spec &&
          withTile(spec, {
            ontologyId: o,
            evidenceId: which,
            title: name,
            query: read.query,
          });
        if (!next)
          throw new Error(
            "That dashboard has no room for another tile, or the title isn’t one.",
          );
        return updateDashboard(ws, id, {
          expectedRevision: d.revision || "",
          spec: next,
        });
      };
      const added = await put(target).catch(async (e: unknown) => {
        if (dashboardRefusal(e) !== "FOUNDRY_DASHBOARD_CHANGED") throw e;
        return put(target);
      });
      keepDashboard(qc, ws, added);
      setDone({ id: added.id, name: added.name || added.id });
    } catch (e) {
      setError(sentence((e as Error).message));
    } finally {
      setPending(false);
    }
  };
  if (done)
    return (
      <Dialog title="Added to a dashboard" size="sm" onClose={onClose}>
        <p>
          “{name}” is a tile of {done.name} now.
        </p>
        <div className="hf-form-actions">
          <Button onClick={onClose}>Done</Button>
          <ButtonLink
            variant="primary"
            to={dashboardPaths.dashboard(done.id)}
            onClick={onClose}
          >
            Open {done.name}
          </ButtonLink>
        </div>
      </Dialog>
    );
  return (
    <Dialog
      title="Add to a dashboard"
      description="The read becomes a tile of its own, last on the dashboard."
      size="sm"
      onClose={onClose}
    >
      {list.isPending ? (
        <SkeletonText lines={3} />
      ) : !editable.length ? (
        <p>
          You can’t change any dashboard yet. Ask an owner or admin, or make one
          from the Analyst.
        </p>
      ) : (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            void add();
          }}
        >
          <div className="hf-field">
            <span>Dashboard</span>
            <Select
              label="Dashboard"
              value={target}
              onChange={setChosen}
              options={editable.map((d) => ({
                value: d.id,
                label: d.name || d.id,
                ...(d.pinned ? { hint: "Pinned for everyone" } : {}),
              }))}
            />
          </div>
          {evidence.length > 1 && (
            <div className="hf-field">
              <span>Read</span>
              <Select
                label="Read"
                value={which}
                onChange={setWhich}
                options={evidence.map((e, i) => ({
                  value: e.id,
                  label: `Read ${i + 1}`,
                }))}
              />
            </div>
          )}
          <label className="hf-field">
            <span>Title of the tile</span>
            <input
              required
              maxLength={80}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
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
              disabled={!tileTitle(name)}
            >
              Add
            </Button>
          </div>
        </form>
      )}
    </Dialog>
  );
}
