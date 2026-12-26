import type * as wfe from "../../../shared/wfe";
import { versionFormat } from "./format";

// The version a new subgraph plan builds on. Kept apart from plan-forms.ts so
// queries.ts, which the shell loads, doesn't load the plan forms' models.

/**
 * What a new plan of an ontology is made over, as the backend takes it: its
 * newest finished version, read alone (null for none), whatever version is
 * current, and the newer ones whose drafts stopped before they finished,
 * newest first, which no plan builds on.
 */
export type FinishedBase = {
  version: wfe.OntologyVersion | null;
  stopped: wfe.OntologyVersion[];
};

/**
 * Whether a version, read alone, is finished: a hand-written one always, an
 * agent's draft once it ended done (one that ran out of its budget is stored
 * for review).
 *
 * @example
 * versionFinished({ id: "v" }); // true
 * versionFinished({ id: "v", format: "ONTOLOGY_FORMAT_AGENT_BUNDLE", definition: { status: "budget_exhausted" } }); // false
 */
export const versionFinished = (v: wfe.OntologyVersion): boolean =>
  versionFormat(v) !== "agent_bundle" || v.definition?.status === "done";

/**
 * An ontology's FinishedBase, from its listed versions in any order. A list
 * leaves out how a draft ended, so `read` reads each version alone, newest
 * first, until one is finished: nearly always the first.
 */
export async function finishedBase(
  versions: readonly wfe.OntologyVersion[],
  read: (id: string) => Promise<wfe.OntologyVersion>,
): Promise<FinishedBase> {
  const stopped: wfe.OntologyVersion[] = [];
  for (const { id } of [...versions].sort(
    (a, b) => (b.version || 0) - (a.version || 0),
  )) {
    const version = await read(id);
    if (versionFinished(version)) return { version, stopped };
    stopped.push(version);
  }
  return { version: null, stopped };
}
