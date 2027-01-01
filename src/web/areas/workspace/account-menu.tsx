import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import {
  ChevronsUpDown,
  LayoutGrid,
  LogOut,
  Mail,
  MessageSquare,
  Plus,
  Settings,
} from "lucide-react";
import { LOCAL, SELF_HOSTED, TEAM } from "../../../shared/deployment";
import { signOut } from "../../api";
import {
  DropdownMenu,
  MenuHeader,
  MenuItem,
  MenuLabel,
  MenuSeparator,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace, type ShellUser, type ShellWorkspace } from "../../ui";
import { gmailQuery, showsGmail } from "../data/gmail-api";
import { CreateWorkspaceDialog } from "./create-workspace";
import { initials, roleLabel } from "./people";

// The signed-in user and the open workspace in the sidebar's footer: the
// trigger names them both. Its menu says who they are and their role there,
// switches workspace (the workspaces they belong to, All workspaces and,
// but on a team install, Create workspace), then Settings (while it is
// onboarding too: the plan a database connection needs is there) and sign
// out. A grantee's Settings opens on Appearance (Personal is all of
// Settings it has), and hosted adds Connectors › Slack (its install and
// their own link) and, where offered, their own Gmail. Members, the plan, this month's usage and the theme are
// Settings' pages. A local build signs no one out.
export function AccountMenu({
  user,
  current,
  workspaces,
  onSwitch,
}: {
  user: ShellUser;
  current: ShellWorkspace;
  workspaces: ShellWorkspace[];
  onSwitch: (id: string) => void;
}) {
  const [leaving, setLeaving] = useState(false),
    [creating, setCreating] = useState(false),
    { grantee } = useWorkspace(),
    navigate = useNavigate();
  // A grantee's way to theirs: everyone else has Connectors.
  const gmail = useQuery({
    ...gmailQuery(current.id),
    enabled: !SELF_HOSTED && grantee,
  }).data;
  const open = (id: string) => {
    onSwitch(id);
    navigate(paths.home());
  };
  return (
    <>
      <DropdownMenu
        label={`Account and workspace: ${current.name}`}
        side="top"
        className="hf-user"
        triggerClassName="hf-user-trigger"
        trigger={
          <>
            <span className="hf-avatar" aria-hidden data-replay-block>
              {initials(user.name)}
            </span>
            <span className="hf-user-text">
              <strong data-replay-block>{user.name}</strong>
              <small>{current.name}</small>
            </span>
            <ChevronsUpDown size={14} className="hf-user-chevron" aria-hidden />
          </>
        }
      >
        <div data-replay-block>
          <MenuHeader
            title={user.name}
            subtitle={`${roleLabel[current.role]} · ${user.email}`}
          />
        </div>
        <MenuSeparator />
        <MenuLabel>Workspaces</MenuLabel>
        {workspaces.map((w) => (
          <MenuItem
            key={w.id}
            checked={w.id === current.id}
            onSelect={() => {
              if (w.id !== current.id) open(w.id);
            }}
          >
            {w.name}
          </MenuItem>
        ))}
        <MenuItem icon={LayoutGrid} to={paths.workspaces()}>
          All workspaces
        </MenuItem>
        {/* A team install has its one workspace. */}
        {!TEAM && (
          <MenuItem icon={Plus} onSelect={() => setCreating(true)}>
            Create workspace
          </MenuItem>
        )}
        <MenuSeparator />
        <MenuItem
          icon={Settings}
          to={paths.settings(grantee ? "appearance" : undefined)}
        >
          Settings
        </MenuItem>
        {!SELF_HOSTED && grantee && (
          <MenuItem icon={MessageSquare} to={paths.dataCategory("slack")}>
            Slack
          </MenuItem>
        )}
        {showsGmail(gmail) && (
          <MenuItem icon={Mail} to={paths.dataGmail()}>
            Gmail
          </MenuItem>
        )}
        {!LOCAL && (
          <>
            <MenuSeparator />
            <MenuItem
              icon={LogOut}
              disabled={leaving}
              onSelect={() => {
                setLeaving(true);
                void signOut();
              }}
            >
              Sign out
            </MenuItem>
          </>
        )}
      </DropdownMenu>
      {creating && (
        <CreateWorkspaceDialog
          onClose={() => setCreating(false)}
          onCreated={(id) => {
            setCreating(false);
            open(id);
          }}
        />
      )}
    </>
  );
}
