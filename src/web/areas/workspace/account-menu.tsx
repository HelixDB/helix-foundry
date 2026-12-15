import { useState } from "react";
import { LogOut, MessageSquare, Settings } from "lucide-react";
import { LOCAL, SELF_HOSTED } from "../../../shared/deployment";
import { signOut } from "../../api";
import { DropdownMenu, MenuHeader, MenuItem, MenuSeparator } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace, type ShellUser, type ShellWorkspace } from "../../ui";
import { initials, roleLabel } from "./people";

// The signed-in user in the sidebar's footer: who they are in the
// workspace, Settings (while it is onboarding too: the plan a database
// connection needs is there) and sign out. A grantee's Settings opens on
// Appearance (Personal is all of Settings it has), and hosted adds
// Connectors › Slack (its install and their own link). Members, the plan,
// this month's usage and the theme are Settings' pages. A local build signs
// no one out.
export function AccountMenu({
  user,
  current,
}: {
  user: ShellUser;
  current: ShellWorkspace;
}) {
  const [leaving, setLeaving] = useState(false),
    { grantee } = useWorkspace();
  return (
    <DropdownMenu
      label="Account"
      side="top"
      className="hf-user"
      triggerClassName="hf-user-trigger"
      trigger={
        <>
          <span className="hf-avatar" aria-hidden data-replay-block>
            {initials(user.name)}
          </span>
          <span className="hf-user-text" data-replay-block>
            <strong>{user.name}</strong>
            <small>{user.email}</small>
          </span>
        </>
      }
    >
      <div data-replay-block>
        <MenuHeader
          title={user.name}
          subtitle={`${roleLabel[current.role]} · ${current.name}`}
        />
      </div>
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
  );
}
