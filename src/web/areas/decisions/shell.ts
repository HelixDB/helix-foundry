import { lazy } from "react";
import { Scale } from "lucide-react";
import type { AreaShell } from "../../shell/types";
import { lastOntology } from "../ontology/scope";
import { findingsPage } from "./api";
import { findingTitle, KIND_LABELS, OPEN_STATUSES, statusLabel } from "./model";
import { decisionsPaths as paths } from "./paths";

// The Decisions section's list in the sidebar, under the sections (an
// ontology's findings by where they stand: New, Kept, No longer holds, and
// Dismissed behind a toggle), and the command palette's group: the open
// findings of the ontology last opened, one list call.

const DecisionsList = lazy(() =>
  import("./sidebar").then((m) => ({ default: m.DecisionsList })),
);

export const decisionsShell: AreaShell = {
  sidebar: {
    decisions: { label: "Decisions", component: DecisionsList },
  },
  palette: [
    {
      id: "decisions",
      label: "Decisions",
      icon: Scale,
      load: async (ws) => {
        const o = lastOntology(ws);
        if (!o) return [];
        const page = await findingsPage(ws, o, { status: OPEN_STATUSES });
        return page.findings.map((f) => ({
          id: f.base.fingerprint,
          title: findingTitle(f),
          subtitle: `${KIND_LABELS[f.kind]} · ${statusLabel(f)}`,
          href: paths.finding(o, f.base.fingerprint),
        }));
      },
    },
  ],
};
