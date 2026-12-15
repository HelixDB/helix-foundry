import type {
  FoundryRolePermissionsResponse,
  SetFoundryRolePermissionsRequest,
} from "../../../shared/wfe";
import { api } from "../../api";

// Settings › Roles' WFE calls: every member reads what each role may do
// (the shell hides what their level hides); owners set it. Not in a local
// build, which has one owner.

const roles = (ws: string) =>
  `/v1/workspaces/${encodeURIComponent(ws)}/foundry/roles`;

/** Every role's level in every area, read as the shell opens a workspace. */
export const rolesQuery = (ws: string) => ({
  queryKey: [ws, "foundry-roles"],
  queryFn: async () =>
    (await api<FoundryRolePermissionsResponse>(roles(ws))).permissions || {},
  // Owners change it rarely: a read of a minute ago is fresh enough, and
  // coming back to the tab reads it again.
  staleTime: 60_000,
});

/** Replaces the workspace's levels (owners only); the cells left out are their defaults. */
export const setRoles = async (
  ws: string,
  body: SetFoundryRolePermissionsRequest,
) =>
  (await api<FoundryRolePermissionsResponse>(roles(ws), body, "PUT"))
    .permissions || {};
