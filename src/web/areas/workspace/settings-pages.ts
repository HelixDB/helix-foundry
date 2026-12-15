import {
  Activity,
  AppWindow,
  Building2,
  CreditCard,
  Gauge,
  KeyRound,
  MessageSquareText,
  MessagesSquare,
  Palette,
  ScrollText,
  Share2,
  ShieldCheck,
  Sparkles,
  UserSearch,
  Users,
  type LucideIcon,
} from "lucide-react";
import { FOUNDER, LOCAL, SELF_HOSTED } from "../../../shared/deployment";
import { canManage, type WorkspaceRole } from "../../ui";
import { publicLinks } from "../dashboards/public-links";
import { partnerApps } from "./partner-apps";
import type { SettingsTab } from "./paths";

// Settings' pages, in the Settings panel's groups (settings-panel.tsx), the
// one list the panel, the page's title and the command palette read. What a
// build has is decided here, once: Appearance, General, AI models, Answers
// and Observability are every build's; Threads is a Founder build's; a team
// build adds Members and Roles; hosted adds Access, Connected apps (where
// the build offers them), People enrichment, Plan & billing and Usage, and
// Sharing where public dashboard links exist. Access, Roles and Connected
// apps are owners' and admins' (`manage`); every other page is every
// role's. A grantee (a member restricted to what source grants give) has
// Personal alone.

/** One page of Settings: `tab` undefined is General, /settings itself. */
export type SettingsPage = {
  tab: SettingsTab | undefined;
  label: string;
  icon: LucideIcon;
  // Also searched by the palette, never shown.
  terms: string;
  // Owners' and admins' only.
  manage?: true;
};
export type SettingsGroup = {
  label: string;
  pages: SettingsPage[];
  // A grantee's too.
  grantee?: true;
};

const HOSTED = !SELF_HOSTED;

/** Every group and page this build has, for any role. */
export const SETTINGS_GROUPS: SettingsGroup[] = [
  {
    label: "Personal",
    grantee: true,
    pages: [
      {
        tab: "appearance",
        label: "Appearance",
        icon: Palette,
        terms: "theme dark light font",
      },
      ...(FOUNDER
        ? [
            {
              tab: "threads" as const,
              label: "Threads",
              icon: MessagesSquare,
              terms: "chats settle auto-settle",
            },
          ]
        : []),
    ],
  },
  {
    label: "Workspace",
    pages: [
      {
        tab: undefined,
        label: "General",
        icon: Building2,
        terms: "workspace name region",
      },
      ...(LOCAL
        ? []
        : [
            {
              tab: "members" as const,
              label: "Members",
              icon: Users,
              terms: "people team invite",
            },
            // What admins and members may do in each area: owners set it,
            // admins read it.
            {
              tab: "roles" as const,
              label: "Roles",
              icon: ShieldCheck,
              terms: "permissions hidden view edit areas admin member",
              manage: true as const,
            },
          ]),
      ...(HOSTED
        ? [
            {
              tab: "access" as const,
              label: "Access",
              icon: KeyRound,
              terms: "grants sources keys teams",
              manage: true as const,
            },
          ]
        : []),
      // Who changed what: every build's, owners' and admins'.
      {
        tab: "audit",
        label: "Audit log",
        icon: ScrollText,
        terms: "history events who changed export",
        manage: true,
      },
      ...(publicLinks
        ? [
            {
              tab: "sharing" as const,
              label: "Sharing",
              icon: Share2,
              terms: "public links dashboards",
            },
          ]
        : []),
      ...(partnerApps
        ? [
            {
              tab: "apps" as const,
              label: "Connected apps",
              icon: AppWindow,
              terms: "partner oauth integrations",
              manage: true as const,
            },
          ]
        : []),
    ],
  },
  {
    label: "AI",
    pages: [
      {
        tab: "ai",
        label: "AI models",
        icon: Sparkles,
        terms: "provider key claude openai model",
      },
      {
        tab: "answers",
        label: "Answers",
        icon: MessageSquareText,
        terms: "tone style",
      },
      ...(HOSTED
        ? [
            {
              tab: "enrichment" as const,
              label: "People enrichment",
              icon: UserSearch,
              terms: "profiles credits",
            },
          ]
        : []),
    ],
  },
  {
    label: "Billing & usage",
    pages: [
      ...(HOSTED
        ? [
            {
              tab: "billing" as const,
              label: "Plan & billing",
              icon: CreditCard,
              terms: "pro max upgrade plan subscription",
            },
            {
              tab: "usage" as const,
              label: "Usage",
              icon: Gauge,
              terms: "spend cost caps this month",
            },
          ]
        : []),
      {
        tab: "observability",
        label: "Observability",
        icon: Activity,
        terms: "runs agents loads dashboards activity",
      },
    ],
  },
];

/**
 * The groups `role` sees: Access and Connected apps are left out for a
 * member, every group but Personal for a grantee, and a group with no page
 * left too.
 *
 * @example
 * settingsGroups("member", false).find((g) => g.label === "Workspace")?.pages
 *   .some((p) => p.tab === "access"); // false
 */
export const settingsGroups = (
  role: WorkspaceRole,
  grantee: boolean,
): SettingsGroup[] =>
  SETTINGS_GROUPS.filter((g) => !grantee || g.grantee)
    .map((g) => ({
      ...g,
      pages: g.pages.filter((p) => !p.manage || canManage(role)),
    }))
    .filter((g) => g.pages.length);
