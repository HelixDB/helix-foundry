import { useEffect, useState } from "react";
import { Navigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { signInStarted, trackEvent } from "./analytics";
import { Button, ButtonLink } from "./kit";
import { InvitationPassword } from "./password";
import {
  GatePage,
  loginPath,
  ProviderLogo,
  providers,
  Terms,
  type Provider,
} from "./sign-in";
import { Loading } from "./ui";
import { whoamiQuery } from "./workspaces";
import {
  invitationReturnPath,
  type InvitationAnswer,
} from "../shared/invitation";

// /login/invited: an emailed invitation sent from Foundry, once the WFE has
// accepted it and /invited/complete kept its session in a cookie
// (src/server/invitation.ts). Someone new signs in with a provider, which
// carries the invitation so WorkOS signs them up into its workspace (a
// password can't: WorkOS takes the invitation only on a provider's
// sign-in). An account that has never signed in may also choose its first
// password. Either way it lands on the workspace. Signed in already, the
// workspace opens at once; a browser that no longer holds the invitation (it
// ran out, or another tab used it) is told to open the email's link again.

type Answer = InvitationAnswer["invitation"];

const invitationQuery = {
  queryKey: ["auth", "invited"],
  queryFn: async (): Promise<Answer> => {
    const res = await fetch("/auth/invited", { cache: "no-store" });
    if (!res.ok) throw new Error(`invitation ${res.status}`);
    const body = (await res.json()) as Partial<InvitationAnswer>;
    return body.invitation ?? null;
  },
  retry: 1,
  staleTime: Infinity,
};

export function InvitedPage() {
  const me = useQuery({ ...whoamiQuery, retry: false });
  const held = useQuery(invitationQuery);
  const [pending, setPending] = useState<Provider["id"] | null>(null);
  const shown = held.isSuccess
    ? (held.data?.signIn ?? "gone")
    : held.isError
      ? "gone"
      : null;
  useEffect(() => {
    if (shown) trackEvent("invitation_shown", { sign_in: shown });
  }, [shown]);
  if (me.isPending || held.isPending)
    return (
      <GatePage title="Joining a workspace">
        <Loading />
      </GatePage>
    );
  const invitation = held.data;
  if (me.data)
    return (
      <Navigate
        to={invitation ? invitationReturnPath(invitation.workspace) : "/"}
        replace
      />
    );
  if (!invitation)
    return (
      <GatePage
        title="That invitation link ran out"
        lede="Open it again from the email: a link works for 10 minutes once opened. Already have an account? Sign in."
      >
        <div className="hf-gate-body">
          <ButtonLink to="/login" variant="primary" size="lg">
            Sign in
          </ButtonLink>
        </div>
      </GatePage>
    );
  const returnTo = invitationReturnPath(invitation.workspace),
    carries = invitation.signIn === "sign_in";
  const start = async (id: Provider["id"]) => {
    setPending(id);
    await signInStarted(id);
    window.location.assign(loginPath(id, returnTo, carries));
  };
  return (
    <GatePage
      title="Join your team on Helix Foundry"
      lede={
        <>
          You’re invited to the <strong>{invitation.workspace}</strong>{" "}
          workspace. Sign in with the email the invitation was sent to.
        </>
      }
    >
      <div className="hf-gate-body">
        {providers.map((p) => (
          <Button
            key={p.id}
            size="lg"
            variant={p.id === "google" ? "primary" : "secondary"}
            className="hf-provider-button"
            pending={pending === p.id}
            disabled={!!pending}
            onClick={() => void start(p.id)}
          >
            {pending !== p.id && <ProviderLogo id={p.id} />}
            <span>Continue with {p.label}</span>
          </Button>
        ))}
      </div>
      {invitation.signIn === "password_setup" && (
        <>
          <p className="hf-gate-or" aria-hidden>
            <span>or set a password</span>
          </p>
          <InvitationPassword disabled={!!pending} />
        </>
      )}
      <Terms />
    </GatePage>
  );
}
