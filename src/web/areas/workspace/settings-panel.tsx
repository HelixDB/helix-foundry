// The Settings section's panel beside the sidebar. The shell loads it apart
// from the Settings pages, so it brings their styles itself.
import "./workspace.css";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { SELF_HOSTED } from "../../../shared/deployment";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { useAreaLevels } from "./roles-access";
import { areaOfPath } from "./roles-model";
import { settingsGroups } from "./settings-pages";
import { saysAiUsed, usageQuery } from "./usage";

// Settings' pages in their groups (Personal, Workspace, Billing &
// usage), the role's only, and Personal alone for a grantee
// (settings-pages.ts), less those whose area the role has Hidden
// (Settings › Roles) and Usage while there is none; the page open is marked
// (aria-current="page"). It reads the URL, so it sits outside the page's
// routes; `onNavigate` runs on every link it follows (a phone's drawer
// closes on it).
export function SettingsPanel({ onNavigate }: { onNavigate?: () => void }) {
  const { pathname } = useLocation(),
    { id, role, grantee } = useWorkspace(),
    levels = useAreaLevels(),
    // No Usage while it has nothing to say (saysAiUsed).
    usage = useQuery({
      ...usageQuery(id),
      enabled: !SELF_HOSTED && !grantee,
    }).data,
    groups = settingsGroups(role, grantee)
      .map((g) => ({
        ...g,
        pages: g.pages.filter(
          (p) =>
            levels(areaOfPath(paths.settings(p.tab))) !== "hidden" &&
            (p.tab !== "usage" || saysAiUsed(usage)),
        ),
      }))
      .filter((g) => g.pages.length);
  return (
    <nav className="wk-side" aria-label="Settings pages">
      {groups.map((g) => (
        <section key={g.label} className="wk-side-group">
          <h3>{g.label}</h3>
          <ul>
            {g.pages.map((p) => {
              const to = paths.settings(p.tab);
              return (
                <li key={to}>
                  <Link
                    to={to}
                    className="wk-side-link"
                    aria-current={pathname === to ? "page" : undefined}
                    onClick={onNavigate}
                  >
                    <p.icon size={16} aria-hidden />
                    <span>{p.label}</span>
                  </Link>
                </li>
              );
            })}
          </ul>
        </section>
      ))}
    </nav>
  );
}
