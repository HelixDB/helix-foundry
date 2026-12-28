import roleUses from "../../contract/role-uses.json";
import foundrySwagger from "../../contract/foundry.swagger.json";
import {
  AREAS,
  DEFAULTS,
  LEVELS,
  ROLES,
  choices,
  type AreaKey,
  type ConfigRole,
  type Level,
  type Matrix,
} from "../../src/web/areas/workspace/roles-model";
import type {
  FoundryRolePermissionsResponse,
  SetFoundryRolePermissionsRequest,
} from "../../src/shared/wfe";
import {
  fail,
  now,
  ok,
  type MockReply,
  type MockRequest,
  type MockRoute,
} from "../http";
import { isReply, membership, onReset, type Membership } from "../state";

// Settings › Roles (GET and PUT .../foundry/roles) and what it refuses, as
// the backend serves them (backend/server/api/roles.go): every member reads every
// role's level in every area; only an owner, signed in, sets them, never
// above a role's default. `roled` wraps every Foundry route with the
// backend's check: an admin's or member's call (a grantee's too) is refused
// PERMISSION_DENIED, reason FOUNDRY_ROLE_REFUSED, when their role's levels
// don't admit the use contract/role-uses.json (the backend's golden file)
// gives its method. Owners, and a workspace that set nothing, pass.

type Stored = {
  levels: Partial<Record<ConfigRole, Partial<Record<AreaKey, Level>>>>;
  updatedBy: string;
  updatedAt: string;
};
const stored = new Map<string, Stored>();
onReset(() => stored.clear());

const ROLE_REFUSED = "FOUNDRY_ROLE_REFUSED";

/** A workspace's levels, every cell. */
function matrix(workspaceId: string): Matrix {
  const s = stored.get(workspaceId)?.levels;
  return {
    admin: { ...DEFAULTS.admin, ...s?.admin },
    member: { ...DEFAULTS.member, ...s?.member },
  };
}

/** The role an owner sets, of a membership: none for an owner. */
const configRole = (m: Membership): ConfigRole | undefined =>
  m.role === "WORKSPACE_ROLE_ADMIN"
    ? "admin"
    : m.role === "WORKSPACE_ROLE_MEMBER"
      ? "member"
      : undefined;

/**
 * `m`'s level in `area`, as the backend's areaEditable reads it: Edit for
 * an owner, and in a workspace whose owners set nothing (no row: its routes
 * check as they always did). Routes that answer what a caller may do
 * (dashboards' and agents' can* flags) read it.
 */
export function roleLevel(m: Membership, area: AreaKey): Level {
  const role = configRole(m);
  return role && stored.has(m.workspaceId)
    ? matrix(m.workspaceId)[role][area]
    : "edit";
}

function reply(workspaceId: string, canChange: boolean): MockReply {
  const m = matrix(workspaceId),
    s = stored.get(workspaceId);
  const proto = (l: Level) => LEVELS.find((x) => x.key === l)!.proto;
  return ok({
    permissions: {
      permissions: ROLES.flatMap((r) =>
        AREAS.map((a) => ({
          role: r.proto,
          area: a.proto,
          level: proto(m[r.key][a.key]),
          defaultLevel: proto(DEFAULTS[r.key][a.key]),
        })),
      ),
      canChange,
      updatedByUserId: s?.updatedBy ?? "",
      updatedAt: s?.updatedAt ?? null,
    },
  } satisfies FoundryRolePermissionsResponse);
}

const OWNERS = "only the workspace's owners change what its roles can do";

export const roleRoutes: MockRoute[] = [
  {
    method: "GET",
    path: "/v1/workspaces/{workspaceId}/foundry/roles",
    handle: (req) => {
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      if (isReply(m)) return m;
      return reply(
        m.workspaceId,
        !req.grantee && m.role === "WORKSPACE_ROLE_OWNER",
      );
    },
  },
  {
    method: "PUT",
    path: "/v1/workspaces/{workspaceId}/foundry/roles",
    handle: (req) => {
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      if (isReply(m)) return m;
      if (req.grantee || m.role !== "WORKSPACE_ROLE_OWNER")
        return fail("PERMISSION_DENIED", OWNERS);
      const body = (req.body ??
        {}) as Partial<SetFoundryRolePermissionsRequest>;
      const levels: Stored["levels"] = {},
        named = new Set<string>();
      for (const c of body.permissions || []) {
        const role = ROLES.find((r) => r.proto === c.role)?.key,
          area = AREAS.find((a) => a.proto === c.area)?.key,
          level = LEVELS.find((l) => l.proto === c.level)?.key;
        if (!role || !area || !level)
          return fail(
            "INVALID_ARGUMENT",
            `role ${c.role}, area ${c.area} and level ${c.level} must each be one Foundry knows`,
          );
        if (named.has(`${role} ${area}`))
          return fail("INVALID_ARGUMENT", `${role}s' ${area} is named twice`);
        named.add(`${role} ${area}`);
        if (!choices(role, area).includes(level))
          return fail(
            "INVALID_ARGUMENT",
            `${role}s can be given at most ${DEFAULTS[role][area]} in ${area}`,
          );
        if (level !== DEFAULTS[role][area])
          levels[role] = { ...levels[role], [area]: level };
      }
      // Only cells that aren't their default are rows: none is none.
      if (Object.keys(levels).length)
        stored.set(m.workspaceId, {
          levels,
          updatedBy: m.userId,
          updatedAt: now(),
        });
      else stored.delete(m.workspaceId);
      return reply(m.workspaceId, true);
    },
  },
];

// ---------------------------------------------------------------- The check

type Use = { need: "free" | "view" | "edit"; areas?: string[] };
const USES = roleUses.uses as Record<string, Use>;

/** Each Foundry route's use, by its method and path, through its operation id. */
const ROUTE_USES: Record<string, Use> = Object.fromEntries(
  Object.entries(
    foundrySwagger.paths as Record<
      string,
      Record<string, { operationId?: string }>
    >,
  ).flatMap(([path, ops]) =>
    Object.entries(ops).flatMap(([method, op]) => {
      const use = op.operationId && USES[op.operationId];
      return use ? [[`${method.toUpperCase()} ${path}`, use] as const] : [];
    }),
  ),
);

/** Whether `level` admits `use`'s need of one of its areas. */
const admits = (level: (a: AreaKey) => Level, use: Use) =>
  use.need === "free" ||
  (use.areas || []).some((a) =>
    use.need === "edit"
      ? level(a as AreaKey) === "edit"
      : level(a as AreaKey) !== "hidden",
  );

/**
 * `route` refused, as the backend's checkRole refuses it, to an admin or
 * member whose role's levels don't admit its use. Its workspace is the
 * path's, else the request's `workspaceId` (a body's, as the plan's
 * checkout and Slack's install finish carry it, or the query's).
 */
export function roled(route: MockRoute): MockRoute {
  const use = ROUTE_USES[`${route.method} ${route.path}`];
  if (route.public || !use || use.need === "free") return route;
  return {
    ...route,
    handle: (req: MockRequest) => {
      const workspaceId =
        req.params.workspaceId ||
        (typeof req.body?.workspaceId === "string" && req.body.workspaceId) ||
        req.query.get("workspaceId");
      if (!workspaceId || !stored.has(workspaceId)) return route.handle(req);
      const m = membership(workspaceId, req.principal.user.id);
      if (isReply(m)) return route.handle(req);
      const role = configRole(m);
      if (!role || admits((a) => roleLevel(m, a), use))
        return route.handle(req);
      const area = use.areas![0] as AreaKey,
        level = roleLevel(m, area),
        label = AREAS.find((a) => a.key === area)!.label;
      const reply = fail(
        "PERMISSION_DENIED",
        level === "view"
          ? `${role}s of this workspace can only view ${label}: an owner set it in Settings › Roles`
          : `${role}s of this workspace can't see ${label}: an owner hid it in Settings › Roles`,
      );
      return {
        ...reply,
        body: {
          ...(reply.body as object),
          details: [
            {
              "@type": "type.googleapis.com/google.rpc.ErrorInfo",
              reason: ROLE_REFUSED,
              domain: "foundry.helix-db.com",
              metadata: { workspace_id: workspaceId, role, area, level },
            },
          ],
        },
      };
    },
  };
}
