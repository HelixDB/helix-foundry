import { LOCAL, TEAM } from "../../../shared/deployment";
import type { AreaShell } from "../../shell/types";
import { publicLinks } from "../dashboards/public-links";
import { workspacePaths } from "./paths";

// Workspace owns the Settings section. Settings' pages are not
// listed in the sidebar (Settings sits in its footer); the command palette
// finds them by name. Appearance and Answers are every role's, in every
// build, and the audit log every build's (its page tells a member it is
// owners' and admins'). A local build has no Members, Access, Plan & billing,
// People enrichment or Sharing (public dashboard links), and a team build has
// Members alone of them.
// Slack is the Connectors section's (/data/slack).
export const workspaceShell: AreaShell = {
  subnav: {
    settings: [
      { to: workspacePaths.settings(), label: "General", end: true },
      { to: workspacePaths.settings("appearance"), label: "Appearance" },
      { to: workspacePaths.settings("ai"), label: "AI models" },
      { to: workspacePaths.settings("answers"), label: "Answers" },
      { to: workspacePaths.settings("audit"), label: "Audit log" },
      ...(LOCAL
        ? []
        : TEAM
          ? [{ to: workspacePaths.settings("members"), label: "Members" }]
          : [
              { to: workspacePaths.settings("members"), label: "Members" },
              { to: workspacePaths.settings("access"), label: "Access" },
              {
                to: workspacePaths.settings("billing"),
                label: "Plan & billing",
              },
              {
                to: workspacePaths.settings("enrichment"),
                label: "People enrichment",
              },
            ]),
      ...(publicLinks
        ? [{ to: workspacePaths.settings("sharing"), label: "Sharing" }]
        : []),
    ],
  },
};
