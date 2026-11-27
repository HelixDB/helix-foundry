// Decisions area URLs, merged into `paths` (src/web/paths.ts). Owned by the
// decisions area; do not import ../../paths here (it imports this file). An
// ontology's findings sit under /decisions/{ontologyId}; a finding, a lead
// included, under it by its fingerprint.
import type { FindingTab } from "./model";

const enc = encodeURIComponent;
const at = (ontologyId: string) => "/decisions/" + enc(ontologyId);

export const decisionsPaths = {
  // The section: opens the ontology last opened.
  decisions: () => "/decisions",
  // An ontology's findings on a tab (Decisions when left out), a hunt
  // goal's leads only with `goalId`, and the findings under No longer holds
  // or Dismissed shown with `view`.
  ontologyDecisions: (
    ontologyId: string,
    opts: { tab?: FindingTab; goalId?: string } = {},
  ) => {
    const q = new URLSearchParams();
    if (opts.tab && opts.tab !== "decisions") q.set("tab", opts.tab);
    if (opts.goalId) q.set("goal", opts.goalId);
    return at(ontologyId) + (q.size ? "?" + q : "");
  },
  // One finding or lead.
  finding: (ontologyId: string, fingerprint: string) =>
    at(ontologyId) + "/" + enc(fingerprint),
};
