// Workspace area URLs, merged into `paths` (src/web/paths.ts). Owned by the
// workspace area; do not import ../../paths here (it imports this file).

// /settings is General; the others are pages of their own (the Settings
// panel lists them), as the WFE's Foundry billing return URL is
// https://<host>/settings/billing.
export type SettingsTab =
  | "appearance"
  | "threads"
  | "ai"
  | "members"
  | "roles"
  | "access"
  | "security"
  | "apps"
  | "billing"
  | "usage"
  | "limits"
  | "observability";

export const workspacePaths = {
  settings: (tab?: SettingsTab) => "/settings" + (tab ? "/" + tab : ""),
  // Settings › Access with an agent's key's sources open
  // (?principal=service_credential:<id>, read by access-model's keyParam).
  keySources: (credentialId: string) =>
    "/settings/access?principal=service_credential:" +
    encodeURIComponent(credentialId),
  // General's People enrichment setting (hosted), which GeneralTab scrolls
  // to.
  peopleEnrichment: () => "/settings#people-enrichment",
  // Choose or create a workspace.
  workspaces: () => "/workspaces",
};
