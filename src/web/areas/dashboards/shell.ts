import { LayoutDashboard } from "lucide-react";
import type { AreaShell } from "../../shell/types";
import { dashboardPaths as paths } from "./paths";
import { dashboardQueries } from "./queries";

// The command palette's group of dashboards (pinned ones said so). The
// section has no list in the sidebar: its library page lists them, and the
// sidebar shows Ask's threads there.

export const dashboardsShell: AreaShell = {
  palette: [
    {
      id: "dashboards",
      label: "Dashboards",
      icon: LayoutDashboard,
      load: async (ws) =>
        ((await dashboardQueries.list(ws).queryFn()).dashboards || []).map(
          (d) => ({
            id: d.id,
            title: d.name || d.id,
            subtitle: d.pinned ? "Pinned" : undefined,
            description: d.description || undefined,
            href: paths.dashboard(d.id),
          }),
        ),
    },
  ],
};
