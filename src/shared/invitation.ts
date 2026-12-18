// An emailed workspace invitation sent from Foundry, as it lands here. The
// email links to the WFE's /invited, which accepts the invitation and sends
// the browser to /invited/complete with the workspace's slug and at most one
// short-lived session: `invitation_session` when the invited email has no
// account yet (a provider's sign-in carries it, so WorkOS signs them up into
// the workspace), `password_setup` when the account exists but has never
// signed in (it may choose a first password). With neither, the invitation
// is accepted and any sign-in opens the workspace.

/** What the WFE's /invited hands /invited/complete, checked. */
export type Invitation = {
  workspace: string;
  session?: { kind: "sign_in" | "password_setup"; id: string };
};

/** What GET /auth/invited answers the invitation page. */
export type InvitationAnswer =
  | { invitation: null }
  | {
      invitation: {
        workspace: string;
        // How the invited person signs in: a provider's sign-in carrying
        // the invitation (`sign_in`), or that or a first password
        // (`password_setup`).
        signIn: "sign_in" | "password_setup";
      };
    };

// The WFE's sessions are random base64url strings (32 bytes: 43
// characters); a slug is Helix's workspace slug.
const SESSION = /^[A-Za-z0-9_-]{32,128}$/,
  SLUG = /^[a-z0-9][a-z0-9_-]{0,62}$/;

/**
 * The invitation /invited/complete's query names, or null when it names no
 * workspace, two of anything, or a session that isn't one.
 *
 * @example
 * readInvitation(new URLSearchParams("workspace=acme")); // { workspace: "acme" }
 * readInvitation(new URLSearchParams("workspace=../x")); // null
 */
export function readInvitation(params: URLSearchParams): Invitation | null {
  const one = (key: string) => {
    const all = params.getAll(key);
    return all.length > 1 ? null : (all[0]?.trim() ?? "");
  };
  const workspace = one("workspace")?.toLowerCase(),
    signIn = one("invitation_session"),
    setup = one("password_setup");
  if (!workspace || !SLUG.test(workspace) || signIn === null || setup === null)
    return null;
  if (signIn && setup) return null;
  const id = signIn || setup;
  if (!id) return { workspace };
  if (!SESSION.test(id)) return null;
  return {
    workspace,
    session: { kind: signIn ? "sign_in" : "password_setup", id },
  };
}

/** Where an invitation's sign-in lands: its workspace (main.tsx's ?workspace=). */
export const invitationReturnPath = (workspace: string) =>
  `/?${new URLSearchParams({ workspace })}`;
