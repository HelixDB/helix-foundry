import { useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { SELF_HOSTED } from "../../../shared/deployment";
import type { FoundryAccessChange } from "../../../shared/wfe";
import { ConfirmDialog, connectorLabel } from "../../kit";
import { canManage, useWorkspace } from "../../ui";
import { connectorsQuery } from "../data/data-api";
import { documentSetQueries } from "../documents/documents-api";
import { setLabel } from "../documents/model";
import { ontologyQueries } from "../ontology/queries";
import { accessQuery, keysQuery, previewChange } from "./access-api";
import { gainLines, lossLines } from "./access-model";
import { membersQuery } from "./members";

// Before a change that can take away what someone reads through source
// grants (loading or making current a version, deleting a connection,
// moving a document), owners and admins are told who stops reading which
// ontology, or keeps only part of it, and whom a subgraph grant would give
// more (a version made current that moves a table into a subgraph gives it
// to every holder of that subgraph, workspace-wide), and choose to go on.
// Hosted, and only once the workspace grants anything: a workspace without
// grants loses nothing. Someone who can make the change but not manage
// members (who can't read who holds what) is told only that it widens what
// people granted a subgraph read.

/** What the confirm lists: who stops reading, and who reads more. */
type Asking = {
  // What the button that asked does.
  action: string;
  lines: string[];
  gains: string[];
  // A caller who can't read the grants: no names, only that it widens.
  unnamed: boolean;
  answer: (go: boolean) => void;
};

/** What a caller who doesn't manage members is told of a change's gains. */
export const GAINS_UNNAMED =
  "This changes what people granted a subgraph read. An owner or admin can review it in Settings › Access.";

// What the dialog's title asks and its button does, when the caller names
// none: the change's own words.
const ACTION = {
  loadVersion: "Load this version",
  deleteConnector: "Delete connection",
  moveDocument: "Move document",
} as const;

/**
 * `check(change, action)` resolves true to go on: nothing would be lost or
 * gained, or there is nothing to ask (a local build, a workspace without
 * grants, a preview that couldn't be read: the warning is advice, never a
 * gate); else it shows `dialog` and resolves with the choice. `action` is
 * what the button that asked does ("Make v3 current", "Delete connection"):
 * the dialog's title asks it and its button repeats it. Render `dialog`
 * where the action is.
 */
export function useAccessCheck(): {
  check: (change: FoundryAccessChange, action?: string) => Promise<boolean>;
  dialog: ReactNode;
} {
  const { id, role } = useWorkspace(),
    qc = useQueryClient();
  const [asking, setAsking] = useState<Asking | null>(null);
  const check = async (change: FoundryAccessChange, action?: string) => {
    if (SELF_HOSTED) return true;
    const ask = (a: Pick<Asking, "lines" | "gains" | "unnamed">) =>
      new Promise<boolean>((resolve) =>
        setAsking({
          ...a,
          action:
            action ||
            ACTION[
              "loadVersion" in change
                ? "loadVersion"
                : "deleteConnector" in change
                  ? "deleteConnector"
                  : "moveDocument"
            ],
          answer: (go) => {
            setAsking(null);
            resolve(go);
          },
        }),
      );
    if (!canManage(role)) {
      // Preview needs only the right to make the change; the grants list
      // needs the right to manage members, so no one is named.
      try {
        const { gains } = await previewChange(id, change);
        if (!gains.length) return true;
      } catch {
        return true;
      }
      return ask({ lines: [], gains: [], unnamed: true });
    }
    let lines: string[], gains: string[];
    try {
      const access = await qc.fetchQuery({
        ...accessQuery(id),
        staleTime: 30_000,
      });
      if (!access.grants?.length && !access.subgraphGrants?.length) return true;
      const preview = await previewChange(id, change);
      if (!preview.losses.length && !preview.gains.length) return true;
      // Names: every member, the agents' keys, the teams, ontologies,
      // connections and sets.
      const [members, keys, ontologies, connectors, sets] = await Promise.all([
        qc.fetchInfiniteQuery({ ...membersQuery(id), pages: 20 }),
        qc.fetchQuery(keysQuery(id)),
        qc.fetchQuery(ontologyQueries.list(id)),
        preview.gains.length
          ? qc.fetchQuery(connectorsQuery(id))
          : { connectors: [] },
        preview.gains.length ? qc.fetchQuery(documentSetQueries.list(id)) : [],
      ]);
      const name = new Map<string, string>([
        ...members.pages
          .flatMap((p) => p.members || [])
          .map(
            (m) =>
              [
                `KIND_USER:${m.user?.id}`,
                m.user?.displayName || m.user?.email || "A member",
              ] as const,
          ),
        ...keys.map(
          (k) =>
            [`KIND_SERVICE_CREDENTIAL:${k.id}`, k.name || "An agent"] as const,
        ),
        ...(access.teams || []).map(
          (t) => [`KIND_TEAM:${t.id}`, t.name || "A team"] as const,
        ),
      ]);
      const ontology = new Map(
        (ontologies.ontologies || []).map((o) => [o.id, o.name || o.id]),
      );
      const principalName = (p: { kind?: string; id?: string }) =>
          name.get(`${p.kind}:${p.id}`) || "Someone",
        ontologyName = (o: string) => ontology.get(o) || "An ontology";
      lines = lossLines(preview.losses, principalName, ontologyName);
      gains = gainLines(preview.gains, principalName, ontologyName, {
        connection: (c) => {
          const x = connectors.connectors?.find((x) => x.id === c);
          return x ? x.name || connectorLabel(x.kind) : "A deleted connection";
        },
        set: (s) => {
          const x = sets.find((x) => x.id === s);
          return x ? setLabel(x) : "A deleted set";
        },
      });
    } catch {
      return true;
    }
    return ask({ lines, gains, unnamed: false });
  };
  const dialog = asking && (
    <ConfirmDialog
      title={`${asking.action}? Some people ${asking.lines.length ? "stop reading" : "read more"}`}
      description={
        asking.unnamed
          ? GAINS_UNNAMED
          : asking.lines.length
            ? "Their sources won’t cover what these ontologies read after this. They lose them, or keep only the part their sources hold:"
            : "What these subgraphs read grows, so whoever holds them reads more, wherever it’s read:"
      }
      confirmLabel={asking.action}
      onConfirm={() => asking.answer(true)}
      onCancel={() => asking.answer(false)}
    >
      {asking.lines.length > 0 && (
        <ul aria-label="Who stops reading" data-replay-block>
          {asking.lines.map((line) => (
            <li key={line}>{line}</li>
          ))}
        </ul>
      )}
      {asking.gains.length > 0 && (
        <>
          {asking.lines.length > 0 && (
            <p>
              What these subgraphs read grows, so whoever holds them reads more,
              wherever it’s read:
            </p>
          )}
          <ul aria-label="Who reads more" data-replay-block>
            {asking.gains.map((line) => (
              <li key={line}>{line}</li>
            ))}
          </ul>
        </>
      )}
    </ConfirmDialog>
  );
  return { check, dialog };
}
