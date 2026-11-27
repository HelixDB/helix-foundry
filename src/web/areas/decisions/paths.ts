// Decisions area URLs, merged into `paths` (src/web/paths.ts). Owned by the
// decisions area; do not import ../../paths here (it imports this file). An
// ontology's findings sit under /decisions/{ontologyId}; a finding, a lead
// included, under it by its fingerprint. The view travels in the query:
// `tab` (Decisions when left out), `goal` (a hunt goal's leads only) and
// `dismissed` (the Dismissed group shown).
import type { FindingTab } from "./model";

const enc = encodeURIComponent;
const at = (ontologyId: string) => "/decisions/" + enc(ontologyId);

/** What a page of the area shows of the list around it. */
export type View = { tab?: FindingTab; goalId?: string; dismissed?: boolean };
const query = (v: View) => {
  const q = new URLSearchParams();
  if (v.tab && v.tab !== "decisions") q.set("tab", v.tab);
  if (v.goalId) q.set("goal", v.goalId);
  if (v.dismissed) q.set("dismissed", "1");
  return q.size ? "?" + q : "";
};

export const decisionsPaths = {
  // The section: opens the ontology last opened.
  decisions: () => "/decisions",
  // An ontology's findings.
  ontologyDecisions: (ontologyId: string, view: View = {}) =>
    at(ontologyId) + query(view),
  // One finding or lead, in the view it was opened from.
  finding: (ontologyId: string, fingerprint: string, view: View = {}) =>
    at(ontologyId) + "/" + enc(fingerprint) + query(view),
};
