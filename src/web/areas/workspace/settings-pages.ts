import {
  Activity,
  AppWindow,
  Building2,
  CreditCard,
  Gauge,
  KeyRound,
  MessagesSquare,
  Palette,
  Ruler,
  UserCog,
  ShieldCheck,
  Sparkles,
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
// build has is decided here, once: Appearance, Threads, General, Security,
// AI models and Observability are every build's; a team build adds
// Members; hosted adds Access and Connected apps (where the build offers
// them) and Billing & usage (Plan, Usage, Limits). Access and Connected
// apps, Roles (a team or hosted build's) and Security (the audit log)
// are owners' and admins' (`manage`);
// every other page is every role's. General holds the public dashboard
// links switch (where the build has public links) and, hosted, People
// enrichment. A grantee (a member restricted to what source
// grants give) has Personal alone, and Threads only where it holds
// Founder's auto-settle (its Answers section is the workspace's).

/** One page of Settings: `tab` undefined is General, /settings itself. */
export type SettingsPage = {
  tab: SettingsTab | undefined;
  label: string;
  icon: LucideIcon;
  // Also searched by the palette, never shown.
  terms: string;
  // Owners' and admins' only.
  manage?: true;
  // Left out for a grantee, in a group a grantee sees.
  grantee?: false;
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
      // Founder's auto-settle (a grantee's too), then the workspace's
      // Answers.
      {
        tab: "threads",
        label: "Threads",
        icon: MessagesSquare,
        terms: FOUNDER
          ? "chats settle auto-settle answers tone style language"
          : "answers tone style language",
        ...(FOUNDER ? {} : { grantee: false as const }),
      },
    ],
  },
  {
    label: "Workspace",
    pages: [
      {
        tab: undefined,
        label: "General",
        icon: Building2,
        terms: [
          "workspace name region",
          publicLinks && "public links dashboards sharing",
          HOSTED && "people enrichment profiles credits",
        ]
          .filter(Boolean)
          .join(" "),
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
              icon: UserCog,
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
      // The audit log: owners' and admins'.
      {
        tab: "security",
        label: "Security",
        icon: ShieldCheck,
        terms: "audit log history events who changed export",
        manage: true,
      },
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
      {
        tab: "ai",
        label: "AI models",
        icon: Sparkles,
        terms: "provider key claude openai model",
      },
      {
        tab: "observability",
        label: "Observability",
        icon: Activity,
        terms: "runs agents loads dashboards activity",
      },
    ],
  },
  {
    label: "Billing & usage",
    pages: HOSTED
      ? [
          // /settings/billing: where Stripe Checkout returns.
          {
            tab: "billing",
            label: "Plan",
            icon: CreditCard,
            terms: "pro max upgrade plan subscription billing",
          },
          {
            tab: "usage",
            label: "Usage",
            icon: Gauge,
            terms: "ai used percent reset questions loads agents",
          },
          {
            tab: "limits",
            label: "Limits",
            icon: Ruler,
            terms: "caps documents sets tables questions",
          },
        ]
      : [],
  },
];

/**
 * The groups `role` sees: owners' and admins' pages (`manage`) are left
 * out for a member, every group but Personal for a grantee (and its pages
 * marked `grantee: false`), and a group with no page left too.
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
      pages: g.pages.filter(
        (p) =>
          (!p.manage || canManage(role)) && (!grantee || p.grantee !== false),
      ),
    }))
    .filter((g) => g.pages.length);
