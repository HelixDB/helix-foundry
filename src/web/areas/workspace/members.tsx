import { useState } from "react";
import {
  infiniteQueryOptions,
  useInfiniteQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";
import { Mail, UserPlus, Users } from "lucide-react";
import { TEAM } from "../../../shared/deployment";
import type {
  InviteWorkspaceMemberRequest,
  ListWorkspaceInvitationsResponse,
  ListWorkspaceMembersResponse,
  ResendWorkspaceInvitationResponse,
  UpdateMemberRoleRequest,
  UpdateMemberRoleResponse,
  WorkspaceInvitation,
  WorkspaceMember,
  WorkspaceRole as WfeRole,
} from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { api, sentence } from "../../api";
import {
  Button,
  ConfirmDialog,
  Dialog,
  EmptyState,
  Panel,
  Select,
  SkeletonText,
  Tag,
  formatDate,
} from "../../kit";
import { canManage, useWorkspace, type WorkspaceRole } from "../../ui";
import { shellRoles } from "../../workspaces";
import {
  aRole,
  givableRoles,
  lowers,
  memberActions,
  wfeRoles,
} from "./members-model";
import { initials, roleLabel } from "./people";

// Settings › Members: who is in the workspace. Owners and admins invite
// people, change roles, remove people (members-model.ts says whom) and
// resend or revoke pending invitations; members read the list. Hosted, the
// WFE sends an invitation from WorkOS by email, and owners and admins may
// change their own role or leave (a member may do neither). A team build (src/shared/deployment.ts) has no Helix
// dashboard or email: an invitation is a role given to an email, which that
// person gets the first time they sign in with the company's SSO, and no
// one changes themselves.

const ws = (id: string) => `/v1/workspaces/${encodeURIComponent(id)}`;
const page = (token: string) =>
  token ? "&page.token=" + encodeURIComponent(token) : "";

const PAGE_SIZE = 50;
/** The workspace's members, a page at a time. */
export const membersQuery = (workspaceId: string) =>
  infiniteQueryOptions({
    queryKey: [workspaceId, "members"],
    initialPageParam: "",
    queryFn: ({ pageParam }) =>
      api<ListWorkspaceMembersResponse>(
        `${ws(workspaceId)}/members?page.size=${PAGE_SIZE}${page(pageParam)}`,
      ),
    getNextPageParam: (last) => last.nextPageToken || undefined,
  });

/**
 * The pending invitations (owners and admins), a page at a time: hosted, a
 * page of WorkOS's holds only its pending ones, so it may hold none and
 * still have a next.
 */
export const invitationsQuery = (workspaceId: string) =>
  infiniteQueryOptions({
    queryKey: [workspaceId, "invitations"],
    initialPageParam: "",
    queryFn: ({ pageParam }) =>
      api<ListWorkspaceInvitationsResponse>(
        `${ws(workspaceId)}/invitations?page.size=100${page(pageParam)}`,
      ),
    getNextPageParam: (last) => last.nextPageToken || undefined,
  });

// A role this build does not know reads as the least privileged one.
export const roleOf = (m: { role?: WfeRole }) =>
  shellRoles[m.role || "WORKSPACE_ROLE_UNSPECIFIED"] ?? "member";
// The Helix dashboard of this stamp (next.config.ts).
export const DASHBOARD_URL =
  process.env.NEXT_PUBLIC_HELIX_DASHBOARD_URL || "https://dev.app.helix-db.com";
const rank = { owner: 0, admin: 1, member: 2 };

/**
 * Owners first, then admins, then members, each by name; pages load in the
 * API's order, so a later page can add to any group.
 */
export const byRank = (a: WorkspaceMember, b: WorkspaceMember) =>
  rank[roleOf(a)] - rank[roleOf(b)] ||
  (a.user?.displayName || a.user?.email || "").localeCompare(
    b.user?.displayName || b.user?.email || "",
  );

// What each build says. Hosted, people are invited by email; a team
// install gives a role to an email instead.
const COPY = TEAM
  ? {
      invite: "Add people",
      inviteTitle: (name: string) => `Add people to ${name}`,
      inviteText:
        "They get this role the first time they sign in with your company’s SSO. No email is sent: tell them where Foundry is.",
      send: "Add",
      sent: (email: string, role: WorkspaceRole) =>
        `${email} gets the ${roleLabel[role]} role.`,
      roleHint: {
        member: "Asks questions and explores every ontology.",
        admin: "Also connects data, builds ontologies and manages people.",
        owner: "Also chooses where AI runs and gives the owner role.",
      },
      subtitle: (name: string) =>
        `People in ${name} share its data and ontologies. They sign in with your company’s SSO.`,
      empty: "People join the first time they sign in.",
      removeText:
        "They’re signed out at once, and can’t sign in again until someone adds them back.",
      pending: "Waiting to sign in",
      pendingText: "Roles given to people who haven’t signed in yet.",
      pendingEmpty:
        "No one. Anyone your company’s SSO lets in joins as a member; add people here to give them another role.",
      waiting: (i: WorkspaceInvitation, role: WorkspaceRole) =>
        `${roleLabel[role]} once they sign in` +
        (i.timestamps?.createdAt
          ? ` · Added ${formatDate(i.timestamps.createdAt, false)}`
          : ""),
      revokeTitle: (email: string) => `Revoke ${email}’s role?`,
      revokeText: "They join as a member if they sign in.",
      revokeAction: "Revoke role",
      revoked: (email: string) => `${email} no longer gets a role.`,
      note: (manager: boolean) =>
        manager
          ? "Owners named when Foundry was installed stay owners: change them in its installation."
          : "Only owners and admins add people or change roles.",
    }
  : {
      invite: "Invite people",
      inviteTitle: (name: string) => `Invite to ${name}`,
      inviteText: "They’ll get an email from Helix with a link to join.",
      send: "Send invitation",
      sent: (email: string) => `Invitation sent to ${email}`,
      roleHint: {
        member: "Sees everything in the workspace.",
        admin: "Also connects data, invites people and manages billing.",
        owner: "Also manages owners and can delete the workspace.",
      },
      subtitle: (name: string) =>
        `People in ${name} share its data, ontology and plan.`,
      empty: "Invite the people you work with.",
      removeText:
        "They lose access at once. Connections they signed in to need someone to sign in again. Invite them to bring them back.",
      pending: "Pending invitations",
      pendingText: "Sent and not yet accepted.",
      pendingEmpty: "None. An invitation shows here until it’s accepted.",
      waiting: (i: WorkspaceInvitation, role: WorkspaceRole) =>
        [
          roleLabel[role],
          i.timestamps?.createdAt &&
            `Invited ${formatDate(i.timestamps.createdAt, false)}`,
          i.expiresAt && `Expires ${formatDate(i.expiresAt, false)}`,
        ]
          .filter(Boolean)
          .join(" · "),
      revokeTitle: (email: string) => `Revoke the invitation to ${email}?`,
      revokeText: "The link in their email stops working.",
      revokeAction: "Revoke invitation",
      revoked: (email: string) => `Invitation to ${email} revoked`,
      note: (manager: boolean) =>
        manager ? "" : "Only owners and admins invite people or change roles.",
    };

function InviteDialog({ onClose }: { onClose: () => void }) {
  const { id, name, role: mine, notify } = useWorkspace(),
    qc = useQueryClient();
  const roles = givableRoles(mine);
  const [email, setEmail] = useState(""),
    [role, setRole] = useState<WorkspaceRole>("member"),
    [error, setError] = useState(""),
    [pending, setPending] = useState(false);
  return (
    <Dialog
      title={COPY.inviteTitle(name)}
      description={COPY.inviteText}
      size="sm"
      onClose={onClose}
    >
      <form
        data-replay-block
        onSubmit={async (e) => {
          e.preventDefault();
          setPending(true);
          setError("");
          const to = email.trim();
          try {
            await api(`${ws(id)}/members:invite`, {
              email: to,
              role: wfeRoles[role],
            } satisfies InviteWorkspaceMemberRequest);
            trackEvent("workspace_member_invited", { role });
            await Promise.all([
              qc.invalidateQueries({ queryKey: [id, "invitations"] }),
              qc.invalidateQueries({ queryKey: [id, "members"] }),
            ]);
            notify(COPY.sent(to, role));
            onClose();
          } catch (err) {
            setError(sentence((err as Error).message));
          } finally {
            setPending(false);
          }
        }}
      >
        <label className="hf-field">
          <span>Email</span>
          <input
            type="email"
            required
            data-autofocus
            autoComplete="off"
            placeholder="name@company.com"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
          />
        </label>
        <label className="hf-field">
          <span>Role</span>
          <Select
            label="Role"
            value={role}
            onChange={setRole}
            options={roles.map((r) => ({ value: r, label: roleLabel[r] }))}
          />
          <small>{COPY.roleHint[role]}</small>
        </label>
        {error && (
          <p role="alert" className="hf-form-error">
            {error}
          </p>
        )}
        <div className="hf-form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button
            type="submit"
            variant="primary"
            pending={pending}
            disabled={!email.trim()}
          >
            {COPY.send}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

// What a row is asking to confirm: removing the person (leaving, for
// oneself), or giving oneself a role with fewer rights.
type Confirm = { kind: "remove" } | { kind: "role"; role: WorkspaceRole };

function MemberRow({
  member,
  owners,
}: {
  member: WorkspaceMember;
  owners?: number;
}) {
  const { id, name: workspace, role: mine, user: me, notify } = useWorkspace(),
    qc = useQueryClient(),
    navigate = useNavigate();
  const user = member.user,
    email = user?.email || "",
    display = user?.displayName || email || "Unknown user",
    role = roleOf(member),
    joined = member.timestamps?.createdAt,
    self = user?.id === me.id;
  const actions = memberActions(
    mine,
    {
      role,
      self,
      directory: member.directoryProvider
        ? { by: member.directoryProvider, role: !!member.directoryRole }
        : undefined,
    },
    { owners, team: TEAM },
  );
  const [pending, setPending] = useState(false),
    [confirm, setConfirm] = useState<Confirm | null>(null),
    // A refusal of what the open confirm asked, said in it.
    [error, setError] = useState("");
  const target = `${ws(id)}/members/${encodeURIComponent(user?.id || "")}`;
  const refresh = () => qc.invalidateQueries({ queryKey: [id, "members"] });
  // Runs a change, then reads the list again, and the signed-in user's own
  // role when it was theirs. A refusal is said in the confirm that asked
  // (a toast would sit behind its backdrop), which reads the list again
  // once closed, since the row may have changed meanwhile; without one it
  // is a toast, and the list is read again at once.
  const run = async (call: () => Promise<string>) => {
    setPending(true);
    setError("");
    try {
      const done = await call();
      setConfirm(null);
      notify(done);
    } catch (err) {
      const why = sentence((err as Error).message);
      if (confirm) setError(why);
      else {
        notify(why, true);
        void refresh();
      }
    } finally {
      setPending(false);
    }
  };
  const close = () => {
    setConfirm(null);
    if (!error) return;
    setError("");
    void refresh();
  };
  const refusal = error && (
    <p role="alert" className="hf-form-error">
      {error}
    </p>
  );
  const changeRole = (next: WorkspaceRole) =>
    run(async () => {
      await api<UpdateMemberRoleResponse>(
        target,
        { role: wfeRoles[next] } satisfies UpdateMemberRoleRequest,
        "PATCH",
      );
      trackEvent("workspace_member_role_changed", { role: next });
      await Promise.all([
        refresh(),
        self && qc.invalidateQueries({ queryKey: ["whoami"] }),
      ]);
      return self
        ? `You’re now ${aRole(next)}.`
        : `${display} is now ${aRole(next)}.`;
    });
  const remove = () =>
    run(async () => {
      await api(target, undefined, "DELETE");
      if (self) {
        trackEvent("workspace_left");
        await Promise.all([
          qc.invalidateQueries({ queryKey: ["whoami"] }),
          qc.invalidateQueries({ queryKey: ["workspaces"] }),
        ]);
        navigate("/");
        return `You left ${workspace}.`;
      }
      trackEvent("workspace_member_removed");
      await refresh();
      return `${display} was removed.`;
    });
  const manage = actions.kind === "manage" ? actions : null;
  return (
    <li className="wk-member">
      <span className="hf-avatar" aria-hidden>
        {initials(display)}
      </span>
      <div className="wk-member-text">
        <strong>
          {display}
          {self && <Tag>You</Tag>}
        </strong>
        {email && email !== display && <small>{email}</small>}
        {manage?.why && <small className="wk-member-why">{manage.why}</small>}
      </div>
      {joined && (
        <small className="wk-member-joined">
          Joined {formatDate(joined, false)}
        </small>
      )}
      {manage && (manage.roles.length > 0 || manage.remove) ? (
        <div className="wk-member-actions">
          {manage.roles.length ? (
            <Select
              label={`Role of ${display}`}
              value={role}
              align="end"
              disabled={pending}
              onChange={(next) =>
                self && lowers(role, next)
                  ? setConfirm({ kind: "role", role: next })
                  : void changeRole(next)
              }
              options={manage.roles.map((r) => ({
                value: r,
                label: roleLabel[r],
              }))}
            />
          ) : (
            <Tag tone={role === "member" ? "neutral" : "accent"}>
              {roleLabel[role]}
            </Tag>
          )}
          {manage.remove && (
            <Button
              size="sm"
              variant="ghost"
              disabled={pending}
              aria-label={self ? `Leave ${workspace}` : `Remove ${display}`}
              onClick={() => setConfirm({ kind: "remove" })}
            >
              {self ? "Leave" : "Remove"}
            </Button>
          )}
        </div>
      ) : (
        <Tag tone={role === "member" ? "neutral" : "accent"}>
          {roleLabel[role]}
        </Tag>
      )}
      {confirm?.kind === "remove" &&
        (self ? (
          <ConfirmDialog
            title={`Leave ${workspace}?`}
            description="You lose access to its data, ontologies and threads at once, until someone invites you again."
            confirmLabel="Leave"
            tone="danger"
            pending={pending}
            onCancel={close}
            onConfirm={remove}
          >
            {refusal}
          </ConfirmDialog>
        ) : (
          <ConfirmDialog
            title={`Remove ${display}?`}
            description={COPY.removeText}
            confirmLabel="Remove member"
            tone="danger"
            pending={pending}
            replayBlock
            onCancel={close}
            onConfirm={remove}
          >
            {refusal}
          </ConfirmDialog>
        ))}
      {confirm?.kind === "role" && (
        <ConfirmDialog
          title={`Make yourself ${aRole(confirm.role)}?`}
          description={
            confirm.role === "member"
              ? "You won’t manage people, data or billing here any more, until an owner or admin gives a role back."
              : "You won’t manage owners or delete the workspace any more, until an owner gives the role back."
          }
          confirmLabel="Change my role"
          tone="danger"
          pending={pending}
          onCancel={close}
          onConfirm={() => changeRole(confirm.role)}
        >
          {refusal}
        </ConfirmDialog>
      )}
    </li>
  );
}

function InvitationRow({ invitation }: { invitation: WorkspaceInvitation }) {
  const { id, notify, role: mine } = useWorkspace(),
    qc = useQueryClient();
  const [pending, setPending] = useState<"resend" | "revoke" | null>(null),
    [revoking, setRevoking] = useState(false),
    // A refusal of the revoke the open confirm asked, said in it.
    [error, setError] = useState("");
  const email = invitation.email || "Unknown email",
    role = roleOf(invitation);
  const target = `${ws(id)}/invitations/${encodeURIComponent(invitation.id)}`;
  // Only an owner resends or revokes an invitation that gives owner.
  const mayAct = role !== "owner" || mine === "owner";
  const refresh = () => qc.invalidateQueries({ queryKey: [id, "invitations"] });
  // A refusal (accepted, expired or gone meanwhile) reads the list again,
  // which says so: at once after a resend, with a toast; once the revoke's
  // confirm is closed, which says why itself (a toast would sit behind its
  // backdrop).
  const run = async (
    kind: "resend" | "revoke",
    call: () => Promise<string>,
  ) => {
    setPending(kind);
    setError("");
    try {
      const done = await call();
      setRevoking(false);
      notify(done);
    } catch (err) {
      const why = sentence((err as Error).message);
      if (kind === "revoke") setError(why);
      else {
        notify(why, true);
        await refresh();
      }
    } finally {
      setPending(null);
    }
  };
  return (
    <li className="wk-member">
      <span className="hf-avatar" aria-hidden>
        <Mail size={14} />
      </span>
      <div className="wk-member-text">
        <strong>{email}</strong>
        <small>{COPY.waiting(invitation, role)}</small>
        {!mayAct && (
          <small className="wk-member-why">
            Only an owner resends or revokes an owner’s invitation.
          </small>
        )}
      </div>
      {mayAct && (
        <div className="wk-member-actions">
          {!TEAM && (
            <Button
              size="sm"
              variant="ghost"
              pending={pending === "resend"}
              disabled={!!pending}
              aria-label={`Resend the invitation to ${email}`}
              onClick={() =>
                run("resend", async () => {
                  await api<ResendWorkspaceInvitationResponse>(
                    `${target}:resend`,
                    {},
                  );
                  trackEvent("workspace_invitation_resent");
                  await refresh();
                  return `Invitation sent to ${email} again`;
                })
              }
            >
              Resend
            </Button>
          )}
          <Button
            size="sm"
            variant="ghost"
            disabled={!!pending}
            aria-label={`Revoke ${email}`}
            onClick={() => setRevoking(true)}
          >
            Revoke
          </Button>
        </div>
      )}
      {revoking && (
        <ConfirmDialog
          title={COPY.revokeTitle(email)}
          description={COPY.revokeText}
          confirmLabel={COPY.revokeAction}
          tone="danger"
          pending={pending === "revoke"}
          replayBlock
          onCancel={() => {
            setRevoking(false);
            if (!error) return;
            setError("");
            void refresh();
          }}
          onConfirm={() =>
            run("revoke", async () => {
              await api(target, undefined, "DELETE");
              trackEvent("workspace_invitation_revoked");
              await refresh();
              return COPY.revoked(email);
            })
          }
        >
          {error && (
            <p role="alert" className="hf-form-error">
              {error}
            </p>
          )}
        </ConfirmDialog>
      )}
    </li>
  );
}

function Invitations() {
  const { id } = useWorkspace();
  const invitations = useInfiniteQuery(invitationsQuery(id));
  const waiting = (invitations.data?.pages || []).flatMap(
    (p) => p.invitations || [],
  );
  return (
    <Panel
      title={COPY.pending}
      subtitle={COPY.pendingText}
      padded={false}
      footer={
        invitations.hasNextPage && (
          <Button
            size="sm"
            variant="ghost"
            pending={invitations.isFetchingNextPage}
            onClick={() => void invitations.fetchNextPage()}
          >
            Show more
          </Button>
        )
      }
    >
      {invitations.isPending ? (
        <div className="wk-pad">
          <SkeletonText lines={2} />
        </div>
      ) : invitations.error ? (
        <div className="wk-pad">
          <p role="alert" className="hf-form-error">
            {sentence(invitations.error.message)}
          </p>
          <Button size="sm" onClick={() => void invitations.refetch()}>
            Retry
          </Button>
        </div>
      ) : waiting.length ? (
        <ul className="wk-members" aria-label={COPY.pending} data-replay-block>
          {waiting.map((inv) => (
            <InvitationRow key={inv.id} invitation={inv} />
          ))}
        </ul>
      ) : (
        <p className="wk-pad wk-note">{COPY.pendingEmpty}</p>
      )}
    </Panel>
  );
}

export function MembersTab() {
  const { id, name, role } = useWorkspace(),
    [inviting, setInviting] = useState(false);
  const members = useInfiniteQuery(membersQuery(id));
  const list = (members.data?.pages || [])
    .flatMap((p) => p.members || [])
    .sort(byRank);
  const manager = canManage(role);
  // Known once every page is read; until then the API decides.
  const owners = members.hasNextPage
    ? undefined
    : list.filter((m) => roleOf(m) === "owner").length;
  const note = COPY.note(manager);
  return (
    <>
      <Panel
        title="Members"
        subtitle={COPY.subtitle(name)}
        actions={
          manager && (
            <Button
              variant="primary"
              size="sm"
              icon={UserPlus}
              onClick={() => setInviting(true)}
            >
              {COPY.invite}
            </Button>
          )
        }
        padded={false}
        footer={
          members.hasNextPage && (
            <Button
              size="sm"
              variant="ghost"
              pending={members.isFetchingNextPage}
              onClick={() => void members.fetchNextPage()}
            >
              Show more
            </Button>
          )
        }
      >
        {members.isPending ? (
          <div className="wk-pad">
            <SkeletonText lines={3} />
          </div>
        ) : members.error ? (
          <div className="wk-pad">
            <p role="alert" className="hf-form-error">
              {sentence(members.error.message)}
            </p>
            <Button size="sm" onClick={() => void members.refetch()}>
              Retry
            </Button>
          </div>
        ) : list.length ? (
          <ul className="wk-members" aria-label="Members" data-replay-block>
            {list.map((m, i) => (
              <MemberRow
                key={m.id || m.user?.id || i}
                member={m}
                owners={owners}
              />
            ))}
          </ul>
        ) : (
          <EmptyState
            size="sm"
            icon={Users}
            title="No members yet"
            text={COPY.empty}
          />
        )}
      </Panel>
      {manager && <Invitations />}
      {note && <p className="wk-note">{note}</p>}
      {inviting && <InviteDialog onClose={() => setInviting(false)} />}
    </>
  );
}
