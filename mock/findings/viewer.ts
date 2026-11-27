import type { MockReply, MockRequest } from "../http";
import { fail } from "../http";
import { currentLoadId, currentLoadVersionId } from "../routes/loads";
import { isScope, ontologyOf, type StoredOntology } from "../routes/ontologies";
import { manages, queryReads } from "../routes/workspaces";
import type { Membership } from "../state";
import type { Finding } from "./types";
import {
  current,
  knobs,
  settingsOf,
  type Item,
  type OntologyFindings,
} from "./store";

/**
 * Who asks, as the backend's viewer: an owner or admin manages; a grantee
 * reaches only what its grants cover, partly (`partial`) unless it holds the
 * whole load, and sees the counts of the whole load only when it does not
 * (api/findings_access.go). `findingsGrantee` forces either reach.
 */
export type Viewer = {
  userId: string;
  manager: boolean;
  grantee: boolean;
  partial: boolean;
};
export const whole = (v: Viewer) => !v.partial;

export function viewerOf(
  req: MockRequest,
  m: Membership,
  ontologyId: string,
): Viewer {
  const grantee = !!req.grantee;
  const covered = req.grantee?.covered.get(ontologyId);
  return {
    userId: m.userId,
    manager: manages(m),
    grantee,
    partial: grantee
      ? knobs.findingsGrantee
        ? knobs.findingsGrantee === "partial"
        : !!covered?.partial
      : false,
  };
}

export type Scope = {
  m: Membership;
  o: StoredOntology;
  v: Viewer;
  enabled: boolean;
  loadId?: string;
  versionId?: string;
  st?: OntologyFindings;
};

/** Whether findings run here: the deployment's switch and the workspace's. */
export const findingsOn = (workspaceId: string) =>
  knobs.findingsEnabled !== false && settingsOf(workspaceId).enabled;

/**
 * The ontology a findings route names, its viewer and its findings as its
 * current load has them (run first when a knob moved), or the refusal.
 */
export function scopeOf(req: MockRequest): Scope | MockReply {
  const s = ontologyOf(req, false);
  if (!isScope(s)) return s;
  const v = viewerOf(req, s.m, s.o.id);
  const enabled = findingsOn(s.o.workspaceId);
  const loadId = currentLoadId(s.o.id),
    versionId = currentLoadVersionId(s.o.id);
  const set = settingsOf(s.o.workspaceId);
  // A grantee reads the load its grants hold.
  const held = req.grantee?.covered.get(s.o.id);
  const st = enabled
    ? current(
        s.o.id,
        held?.loadId ?? loadId,
        held?.versionId ?? versionId,
        set.agentEnabled,
      )
    : undefined;
  return { ...s, v, enabled, loadId, versionId, st };
}
export const isReplied = (x: Scope | MockReply): x is MockReply =>
  "status" in x;

/** The decision routes' owner-or-admin check, in the backend's words. */
export const managerOnly = (s: Scope): MockReply | undefined =>
  s.v.manager
    ? undefined
    : fail(
        "PERMISSION_DENIED",
        "only the workspace's owners and admins decide findings and goals",
      );

/** Whether a viewer may see a finding: a partial grantee only those whose reads are whole. */
export const visible = (v: Viewer, i: Item, muted: string[]) =>
  !muted.includes(i.finding.family) && (!v.partial || i.seedAdmit === "whole");

export const queryGated = (m: Membership) => !queryReads(m);
export type { Finding };
