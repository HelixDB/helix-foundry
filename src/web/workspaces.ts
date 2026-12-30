import type {
  CreateWorkspaceRequest,
  ListWorkspacesResponse,
  WhoamiResponse,
  Workspace,
  WorkspaceRole as WfeRole,
} from "../shared/wfe";
import { useQuery } from "@tanstack/react-query";
import { SELF_HOSTED } from "../shared/deployment";
import { ApiError, api } from "./api";
import { storedSignupAttribution } from "./first-touch";
import { readStorage, writeStorage } from "./kit";
import type { ShellUser, ShellWorkspace, WorkspaceRole } from "./ui";

// The signed-in user and their workspaces: GET /v1/whoami (memberships and
// roles) joined with GET /v1/workspaces (names). The open workspace is
// remembered per browser, as in helix-foundry.

const KEY = "foundry.workspace";

export const whoamiQuery = {
  queryKey: ["whoami"],
  queryFn: () =>
    api<WhoamiResponse>("/v1/whoami", undefined, "GET", undefined, {
      signIn: false,
    }),
  retry: false,
} as const;
/**
 * Whether this Foundry sends email: hosted always does; a standalone or team
 * install only once its owner set up SMTP (`local.mail`), which its
 * directory's whoami says (`sendsEmail`, the backend's `Host.SendsMail`, the
 * value its notify worker and the automations list's `email` read too).
 * Every member reads whoami, and the shell doesn't open until it is read, so
 * this reads it from the cache only: no page asks for it again.
 */
export function useSendsEmail(): boolean {
  const me = useQuery({ ...whoamiQuery, enabled: false });
  return !SELF_HOSTED || !!me.data?.sendsEmail;
}

// Every page of them: the WFE answers at most 200 a page, newest first.
// `signIn: false` reports a 401 to the caller instead of leaving for
// sign-in (api.ts).
async function listWorkspaces(signIn = true): Promise<ListWorkspacesResponse> {
  const workspaces: Workspace[] = [];
  let token = "";
  do {
    const q = new URLSearchParams({ "page.size": "200" });
    if (token) q.set("page.token", token);
    const page = await api<ListWorkspacesResponse>(
      `/v1/workspaces?${q}`,
      undefined,
      "GET",
      undefined,
      { signIn },
    );
    workspaces.push(...(page.workspaces || []));
    token = page.nextPageToken || "";
  } while (token);
  return { workspaces };
}

export const workspacesQuery = {
  queryKey: ["workspaces"],
  queryFn: () => listWorkspaces(),
} as const;

/**
 * The same read, started beside whoami before anyone knows the session is
 * good: a 401 is whoami's to answer (a client-side redirect to sign-in),
 * never this one's (a full page load of it).
 */
export const workspacesBesideWhoami = {
  queryKey: workspacesQuery.queryKey,
  queryFn: () => listWorkspaces(false),
} as const;

export const shellRoles: Record<WfeRole, WorkspaceRole> = {
  WORKSPACE_ROLE_OWNER: "owner",
  WORKSPACE_ROLE_ADMIN: "admin",
  WORKSPACE_ROLE_MEMBER: "member",
  WORKSPACE_ROLE_UNSPECIFIED: "member",
};

export function shellUser({ user }: WhoamiResponse): ShellUser {
  const email = user.email || "";
  return { id: user.id, email, name: user.displayName || email || "You" };
}

/** The user's workspaces with their role in each, in the WFE's order. */
export function shellWorkspaces(
  me: WhoamiResponse,
  list: Workspace[],
): ShellWorkspace[] {
  const memberships = new Map(
    (me.workspaces || []).map((m) => [m.workspaceId, m]),
  );
  return list
    .filter((w) => w.status !== "RESOURCE_STATUS_DELETED")
    .map((w) => {
      const m = memberships.get(w.id),
        role = shellRoles[m?.role || "WORKSPACE_ROLE_UNSPECIFIED"] ?? "member";
      // A member's query access, when the WFE says it; unset reads as none.
      const access = role === "member" ? m?.projectAccess : undefined;
      return {
        id: w.id,
        slug: w.slug || w.id,
        name: w.displayName || w.slug || w.id,
        role,
        ...(access ? { queryRead: access.queryRead || {} } : {}),
      };
    });
}

export const chosenWorkspace = () => readStorage(KEY);

/**
 * The workspace a visit most likely opens, before the list of them says: of
 * those the user belongs to, the one its link names (`linked`,
 * `?workspace=`), else the one this browser last chose, else the only one.
 * Only for reading ahead: nothing is chosen by it.
 */
export function likelyWorkspace(
  me: WhoamiResponse,
  linked: string | null,
): string | undefined {
  const ids = (me.workspaces || []).map((m) => m.workspaceId);
  return (
    [linked, chosenWorkspace()].find((w) => ids.includes(w!)) ||
    (ids.length === 1 ? ids[0] : undefined)
  );
}

/**
 * Opens a workspace. Switching is client-side today: a Foundry session works
 * on every workspace the user belongs to. When sessions become scoped to one
 * workspace, the token swap goes here,
 * before the new workspace is remembered.
 */
export function chooseWorkspace(id: string) {
  writeStorage(KEY, id);
}

/** A workspace slug from its name: "Acme Inc." becomes "acme-inc". */
export function slugify(name: string) {
  return name
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[̀-ͯ]/g, "")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 64)
    .replace(/-+$/, "");
}

/**
 * Creates a workspace in the stamp's default region, with this browser's
 * first touch, which the WFE keeps as the person's signup source when it is
 * the first workspace they own. Its slug comes from the name and is unique
 * across Helix, so when it is taken (ALREADY_EXISTS) or reserved, the
 * workspace is created once more with a short random suffix: "acme" becomes
 * "acme-7k2f", and the name stays as typed.
 */
export async function createWorkspace(name: string) {
  const attribution = storedSignupAttribution();
  const create = (slug: string) =>
    api<Workspace>("/v1/workspaces", {
      slug,
      displayName: name.trim(),
      region: process.env.NEXT_PUBLIC_DEFAULT_WORKSPACE_REGION || "us-east-2",
      ...(attribution && { attribution }),
    } satisfies CreateWorkspaceRequest);
  const slug = slugify(name);
  try {
    return await create(slug);
  } catch (e) {
    const unusable =
      e instanceof ApiError &&
      (e.status === 409 || (e.status === 400 && /is reserved/.test(e.message)));
    if (!unusable) throw e;
    const suffix = Array.from(
      crypto.getRandomValues(new Uint8Array(4)),
      (b) => "abcdefghijklmnopqrstuvwxyz0123456789"[b % 36],
    ).join("");
    return create(`${slug.slice(0, 59).replace(/[-_]+$/, "")}-${suffix}`);
  }
}
