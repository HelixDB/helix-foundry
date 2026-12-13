import { useState } from "react";
import {
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { Mail, UserPlus, Users } from "lucide-react";
import type {
  InviteWorkspaceMemberRequest,
  ListWorkspaceInvitationsResponse,
  UpdateMemberRoleRequest,
  WorkspaceInvitation,
  WorkspaceMember,
} from "../../../shared/wfe";
import { api } from "../../api";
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
import { byRank, membersQuery, roleOf } from "./members";
import { aRole, givableRoles, memberActions, wfeRoles } from "./members-model";
import { initials, roleLabel } from "./people";

// Settings › Members in a team build (src/shared/deployment.ts): a company's
// own install has no Helix dashboard, so its people are managed here. Owners
// and admins change roles and remove people (members-model.ts says whom), and
// give a role to an email before that person's first sign-in with the
// company's SSO; no email is sent. Members read the list.

const ws = (id: string) => `/v1/workspaces/${encodeURIComponent(id)}`;

/** The roles given to emails that haven't signed in yet. */
export const invitationsQuery = (workspaceId: string) => ({
  queryKey: [workspaceId, "invitations"],
  queryFn: () =>
    api<ListWorkspaceInvitationsResponse>(
      `${ws(workspaceId)}/invitations?page.size=200`,
    ),
});

const roleHint: Record<WorkspaceRole, string> = {
  member: "Asks questions and explores every ontology.",
  admin: "Also connects data, builds ontologies and manages people.",
  owner: "Also chooses where AI runs and gives the owner role.",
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
      title={`Add people to ${name}`}
      description="They get this role the first time they sign in with your company’s SSO. No email is sent: tell them where Foundry is."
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
            await Promise.all([
              qc.invalidateQueries({ queryKey: [id, "invitations"] }),
              qc.invalidateQueries({ queryKey: [id, "members"] }),
            ]);
            notify(`${to} gets the ${roleLabel[role]} role.`);
            onClose();
          } catch (err) {
            setError((err as Error).message);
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
          <small>{roleHint[role]}</small>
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
            Add
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

function MemberRow({ member }: { member: WorkspaceMember }) {
  const { id, role: mine, user: me, notify } = useWorkspace(),
    qc = useQueryClient();
  const user = member.user,
    email = user?.email || "",
    display = user?.displayName || email || "Unknown user",
    role = roleOf(member),
    joined = member.timestamps?.createdAt,
    self = user?.id === me.id;
  const actions = memberActions(mine, role, self);
  const [pending, setPending] = useState(false),
    [removing, setRemoving] = useState(false);
  const target = `${ws(id)}/members/${encodeURIComponent(user?.id || "")}`;
  const changeRole = async (next: WorkspaceRole) => {
    if (next === role) return;
    setPending(true);
    try {
      await api(
        target,
        { role: wfeRoles[next] } satisfies UpdateMemberRoleRequest,
        "PATCH",
      );
      await qc.invalidateQueries({ queryKey: [id, "members"] });
      notify(`${display} is now ${aRole(next)}.`);
    } catch (err) {
      notify((err as Error).message, true);
    } finally {
      setPending(false);
    }
  };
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
      </div>
      {joined && (
        <small className="wk-member-joined">
          Joined {formatDate(joined, false)}
        </small>
      )}
      {actions.roles.length ? (
        <div className="wk-member-actions">
          <Select
            label={`Role of ${display}`}
            value={role}
            align="end"
            disabled={pending}
            onChange={(next) => void changeRole(next)}
            options={actions.roles.map((r) => ({
              value: r,
              label: roleLabel[r],
            }))}
          />
          {actions.remove && (
            <Button
              size="sm"
              variant="ghost"
              disabled={pending}
              aria-label={`Remove ${display}`}
              onClick={() => setRemoving(true)}
            >
              Remove
            </Button>
          )}
        </div>
      ) : (
        <Tag tone={role === "member" ? "neutral" : "accent"}>
          {roleLabel[role]}
        </Tag>
      )}
      {removing && (
        <ConfirmDialog
          title={`Remove ${display}?`}
          description="They’re signed out at once, and can’t sign in again until someone adds them back."
          confirmLabel="Remove"
          tone="danger"
          pending={pending}
          onCancel={() => setRemoving(false)}
          onConfirm={async () => {
            setPending(true);
            try {
              await api(target, undefined, "DELETE");
              await qc.invalidateQueries({ queryKey: [id, "members"] });
              notify(`${display} was removed.`);
              setRemoving(false);
            } catch (err) {
              notify((err as Error).message, true);
            } finally {
              setPending(false);
            }
          }}
        />
      )}
    </li>
  );
}

function InvitationRow({ invitation }: { invitation: WorkspaceInvitation }) {
  const { id, notify, role: viewer } = useWorkspace(),
    qc = useQueryClient();
  const [pending, setPending] = useState(false);
  const email = invitation.email || "Unknown email",
    role = roleOf(invitation),
    at = invitation.timestamps?.createdAt;
  // Only an owner revokes an invitation that gives owner, as the API says.
  const revocable = role !== "owner" || viewer === "owner";
  return (
    <li className="wk-member">
      <span className="hf-avatar" aria-hidden>
        <Mail size={14} />
      </span>
      <div className="wk-member-text">
        <strong>{email}</strong>
        <small>
          {roleLabel[role]} once they sign in
          {at ? ` · Added ${formatDate(at, false)}` : ""}
        </small>
      </div>
      {revocable && (
        <Button
          size="sm"
          variant="ghost"
          pending={pending}
          aria-label={`Revoke ${email}`}
          onClick={async () => {
            setPending(true);
            try {
              await api(
                `${ws(id)}/invitations/${encodeURIComponent(invitation.id)}`,
                undefined,
                "DELETE",
              );
              await qc.invalidateQueries({ queryKey: [id, "invitations"] });
              notify(`${email} no longer gets a role.`);
            } catch (err) {
              notify((err as Error).message, true);
              setPending(false);
            }
          }}
        >
          Revoke
        </Button>
      )}
    </li>
  );
}

export function TeamMembersTab() {
  const { id, name, role } = useWorkspace(),
    [adding, setAdding] = useState(false);
  const manager = canManage(role);
  const members = useInfiniteQuery(membersQuery(id)),
    invitations = useQuery({ ...invitationsQuery(id), enabled: manager });
  const list = (members.data?.pages || [])
    .flatMap((p) => p.members || [])
    .sort(byRank);
  const waiting = invitations.data?.invitations || [];
  return (
    <>
      <Panel
        title="Members"
        subtitle={`People in ${name} share its data and ontologies. They sign in with your company’s SSO.`}
        actions={
          manager && (
            <Button
              variant="primary"
              size="sm"
              icon={UserPlus}
              onClick={() => setAdding(true)}
            >
              Add people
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
              {members.error.message}
            </p>
            <Button size="sm" onClick={() => void members.refetch()}>
              Retry
            </Button>
          </div>
        ) : list.length ? (
          <ul className="wk-members" aria-label="Members" data-replay-block>
            {list.map((m, i) => (
              <MemberRow key={m.id || m.user?.id || i} member={m} />
            ))}
          </ul>
        ) : (
          <EmptyState
            size="sm"
            icon={Users}
            title="No members yet"
            text="People join the first time they sign in."
          />
        )}
      </Panel>
      {manager && (
        <Panel
          title="Waiting to sign in"
          subtitle="Roles given to people who haven’t signed in yet."
          padded={false}
        >
          {invitations.isPending ? (
            <div className="wk-pad">
              <SkeletonText lines={2} />
            </div>
          ) : invitations.error ? (
            <div className="wk-pad">
              <p role="alert" className="hf-form-error">
                {invitations.error.message}
              </p>
              <Button size="sm" onClick={() => void invitations.refetch()}>
                Retry
              </Button>
            </div>
          ) : waiting.length ? (
            <ul
              className="wk-members"
              aria-label="Waiting to sign in"
              data-replay-block
            >
              {waiting.map((inv) => (
                <InvitationRow key={inv.id} invitation={inv} />
              ))}
            </ul>
          ) : (
            <p className="wk-pad wk-note">
              No one. Anyone your company’s SSO lets in joins as a member; add
              people here to give them another role.
            </p>
          )}
        </Panel>
      )}
      <p className="wk-note">
        {manager
          ? "Owners named when Foundry was installed stay owners: change them in its installation."
          : "Only owners and admins add people or change roles."}
      </p>
      {adding && <InviteDialog onClose={() => setAdding(false)} />}
    </>
  );
}
