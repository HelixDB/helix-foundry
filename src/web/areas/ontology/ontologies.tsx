import { useEffect, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Shapes, Trash2 } from "lucide-react";
import type { ListOntologiesResponse } from "../../../shared/wfe";
import {
  Button,
  ConfirmDialog,
  EmptyState,
  IconButton,
  Page,
  PageHeader,
  SkeletonText,
  usePreview,
} from "../../kit";
import { errorText } from "../../api";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { readAccess } from "../workspace/access-model";
import { deleteOntology, ontologyQueries } from "./queries";
import { lastOntology } from "./last-ontology";
import { ontologyName, useOntology } from "./scope";

// /ontology opens an ontology (OpenOntology), as /explore and /ask do: the
// workspace's ontologies are the section's panel (./ontologies-panel.tsx),
// each bound to one Helix database; /ontology/new creates one
// (./new-ontology.tsx). Deleting an ontology deletes its loads from its
// database and leaves the rest.

/**
 * /ontology, /explore and /ask: the section's page of the ontology last
 * opened in this browser while it still exists, else of the workspace's
 * first ontology (in the list's order). It replaces its own entry, so Back
 * skips it, and only while the address is still its own: a link followed
 * while the list loads isn't taken back. A workspace without one is
 * onboarding, which main.tsx sends to /ontology/new, as this does while the
 * routes catch up. A grantee with nothing shared is told so instead.
 * `reads` (Ask and the Explorer) opens only an ontology the user reads
 * (../workspace/access-model.ts readAccess): a member who can't query its
 * database reads only those their source grants cover. `keepQuery` (Ask)
 * carries the link's query to the ontology's page (a Founder thread's
 * `?chat=`).
 */
export function OpenOntology({
  title,
  to,
  reads = false,
  keepQuery = false,
}: {
  title: string;
  to: (ontologyId: string) => string;
  reads?: boolean;
  keepQuery?: boolean;
}) {
  const me = useWorkspace(),
    { id: ws, grantee } = me;
  const list = useQuery(ontologyQueries.list(ws));
  const ontologies = (list.data?.ontologies || []).filter(
      (o) => !reads || readAccess(me, o) !== "none",
    ),
    last = lastOntology(ws);
  const open = ontologies.find((o) => o.id === last) ?? ontologies[0];
  const { pathname, search } = useLocation(),
    navigate = useNavigate(),
    preview = usePreview();
  const target = open
    ? to(open.id) + (keepQuery ? search : "")
    : list.data && !grantee && !list.data.ontologies?.length
      ? paths.newOntology()
      : null;
  // The router renders a followed link's route in a transition, so this page
  // can still render after the address has moved on: compare the address.
  // A page preview has its own address, which only its navigate moves.
  useEffect(() => {
    if (target && (preview || window.location.pathname === pathname))
      navigate(target, { replace: true });
  }, [target, pathname, navigate, preview]);
  if (target) return null;
  return (
    <Page>
      <PageHeader title={title} />
      {list.data ? (
        <EmptyState
          illustration="shared-with-you"
          size="lg"
          title="Nothing shared with you yet"
          text="An owner or admin of this workspace chooses what you can read. The ontologies they share with you show here."
        />
      ) : list.error ? (
        <EmptyState
          icon={Shapes}
          title="Couldn’t load the ontologies"
          text={errorText(list.error)}
          action={<Button onClick={() => void list.refetch()}>Retry</Button>}
        />
      ) : (
        <SkeletonText lines={4} />
      )}
    </Page>
  );
}

/**
 * Delete in an ontology's header, for owners and admins: Foundry's rows,
 * and what its loads wrote into the database (removed in the background);
 * the database's other data stays.
 */
export function DeleteOntology() {
  const { id, role, notify } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    navigate = useNavigate(),
    qc = useQueryClient();
  const [confirming, setConfirming] = useState(false),
    [pending, setPending] = useState(false);
  if (!canManage(role)) return null;
  const run = async () => {
    setPending(true);
    try {
      await deleteOntology(id, o);
      notify(
        `${ontologyName(ontology)} is deleted. Its loads are leaving the database; your own data stays.`,
      );
      setConfirming(false);
      // /ontology opens the list's first, which mustn't be this one, even
      // from a read that was under way.
      await qc.cancelQueries({ queryKey: [id, "ontologies"] });
      qc.setQueryData<ListOntologiesResponse>(
        ontologyQueries.list(id).queryKey,
        (l) => l && { ontologies: l.ontologies?.filter((x) => x.id !== o) },
      );
      navigate(paths.ontologies());
      await qc.invalidateQueries({ queryKey: [id, "ontologies"] });
      qc.removeQueries({ queryKey: [id, "ontology", o] });
    } catch (e) {
      notify(errorText(e), true);
      setConfirming(false);
    } finally {
      setPending(false);
    }
  };
  return (
    <>
      <IconButton
        label="Delete ontology"
        icon={Trash2}
        onClick={() => setConfirming(true)}
      />
      {confirming && (
        <ConfirmDialog
          title={`Delete “${ontologyName(ontology)}”?`}
          description={`Deletes this ontology, its versions, generations and loads, and the data its loads wrote to ${ontology.databaseName || "its database"}. Edges attached to those nodes are also deleted. The database, your other data and documents in Connectors are kept.`}
          confirmLabel="Delete ontology"
          permanent
          tone="danger"
          pending={pending}
          onConfirm={run}
          onCancel={() => setConfirming(false)}
        />
      )}
    </>
  );
}
