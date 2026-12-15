import { lazy } from "react";
import { Zap } from "lucide-react";
import type { AreaShell } from "../../shell/types";
import { automationPaths as paths } from "./paths";
import { automationQueries } from "./queries";

// The Agents section's list in the sidebar, under the sections, on every
// /agents page: the agents and their runs, the way between them (the
// shell puts the threads under it); and the command palette's group.

const AutomationList = lazy(() =>
  import("./sidebar").then((m) => ({ default: m.AutomationList })),
);

const STATUS: Record<string, string> = {
  active: "Live",
  paused: "Paused",
  needs_approval: "Needs approval",
};

export const automationsShell: AreaShell = {
  sidebar: {
    automations: {
      label: "Agents",
      component: AutomationList,
    },
  },
  palette: [
    {
      id: "automations",
      label: "Agents",
      icon: Zap,
      load: async (ws) =>
        ((await automationQueries.list(ws).queryFn()).automations || []).map(
          (a) => ({
            id: a.id,
            title: a.name || a.id,
            subtitle: STATUS[a.status || ""],
            description: a.description || undefined,
            href: paths.automation(a.id),
          }),
        ),
    },
  ],
};
