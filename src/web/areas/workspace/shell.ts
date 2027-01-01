import { lazy } from "react";
import { Settings } from "lucide-react";
import { SELF_HOSTED } from "../../../shared/deployment";
import type { AreaShell } from "../../shell/types";
import { workspacePaths } from "./paths";
import { SETTINGS_GROUPS } from "./settings-pages";
import { saysAiUsed, usageQuery } from "./usage";

// Workspace owns the Settings section: its panel beside the sidebar lists
// Settings' pages in their groups (settings-pages.ts says which a build and
// a role have), and the command palette finds every page the build has.
// Slack is the Connectors section's (/data/slack).

// The Settings panel, loaded with Settings.
const SettingsPanel = lazy(() =>
  import("./settings-panel").then((m) => ({ default: m.SettingsPanel })),
);

export const workspaceShell: AreaShell = {
  panel: {
    settings: {
      kind: "component",
      label: "Settings",
      title: "Settings",
      component: SettingsPanel,
    },
  },
  palette: [
    {
      id: "settings",
      label: "Settings",
      icon: Settings,
      load: async (workspaceId) => {
        // No Usage while it has nothing to say (saysAiUsed).
        const usage =
          !SELF_HOSTED &&
          saysAiUsed(
            await usageQuery(workspaceId)
              .queryFn()
              .catch(() => undefined),
          );
        return SETTINGS_GROUPS.flatMap((g) =>
          g.pages
            .filter((p) => p.tab !== "usage" || usage)
            .map((p) => ({
              id: "settings:" + (p.tab ?? "general"),
              title: p.label,
              subtitle: `Settings › ${g.label}`,
              description: p.terms,
              href: workspacePaths.settings(p.tab),
            })),
        );
      },
    },
  ],
};
