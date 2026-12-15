// Workspace area: route components lazy-loaded by main.tsx.
import "./workspace.css";
import { useEffect } from "react";
import { Navigate, Route, Routes, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { FOUNDER, SELF_HOSTED, TEAM } from "../../../shared/deployment";
import type { Workspace } from "../../../shared/wfe";
import { api } from "../../api";
import {
  KeyValue,
  Page,
  PageHeader,
  Panel,
  Section,
  SkeletonText,
  formatDate,
} from "../../kit";
import { paths } from "../../paths";
import { NotFound } from "../../shell/ErrorBoundary";
import { useWorkspace } from "../../ui";
import { publicLinks } from "../dashboards/public-links";
import { AccessTab } from "./access";
import { AiTab } from "./ai";
import { AnswersTab } from "./answers";
import { AppearanceTab } from "./appearance";
import { AuditTab } from "./audit";
import { BillingTab } from "./billing";
import { EnrichmentTab } from "./enrichment";
import { ThreadSettings } from "../ontology/thread-settings";
import { LimitsPage } from "./limits-page";
import { SharingTab } from "./sharing";
import { SlackConnectedPage } from "./slack-connected";
import { SlackInstalledPage } from "./slack-installed";
import { SlackLinkPage } from "./slack-link";
import { RelayLinkPage } from "./relay-link";
import { PartnerAppsTab } from "./partner-apps-tab";
import { PartnerAuthorizePage } from "./partner-authorize";
import { DASHBOARD_URL, MembersTab } from "./members";
import { TeamMembersTab } from "./members-team";
import type { SettingsTab } from "./paths";
import { ObservabilityPage } from "./observability";
import { roleLabel } from "./people";
import { SETTINGS_GROUPS } from "./settings-pages";
import { UsagePage } from "./usage-page";

// /settings: the workspace itself, read-only (renaming and deleting stay in
// the Helix dashboard), and hosted, People enrichment's setting, which
// paths.peopleEnrichment() opens: scrolled to once the workspace above it
// has its height.
function GeneralTab() {
  const { id, role } = useWorkspace(),
    { hash } = useLocation();
  const workspace = useQuery({
    queryKey: [id, "workspace"],
    queryFn: () => api<Workspace>(`/v1/workspaces/${encodeURIComponent(id)}`),
  });
  const w = workspace.data;
  useEffect(() => {
    if (hash === "#people-enrichment" && !workspace.isPending)
      document
        .getElementById("people-enrichment")
        ?.scrollIntoView({ block: "start" });
  }, [hash, workspace.isPending]);
  return (
    <>
      <Panel title="Workspace">
        {workspace.isPending ? (
          <SkeletonText lines={4} />
        ) : workspace.error ? (
          <p role="alert" className="hf-form-error">
            Couldn’t load the workspace. {workspace.error.message}
          </p>
        ) : (
          <KeyValue
            columns={2}
            items={[
              { label: "Name", value: w?.displayName || w?.slug },
              { label: "Address", value: w?.slug, mono: true },
              { label: "Region", value: w?.region, mono: true },
              { label: "Your role", value: roleLabel[role] },
              {
                label: "Created",
                value:
                  w?.timestamps?.createdAt &&
                  formatDate(w.timestamps.createdAt, false),
              },
              { label: "Workspace ID", value: w?.id, mono: true },
            ]}
          />
        )}
      </Panel>
      {!SELF_HOSTED && (
        <p className="wk-note">
          Workspaces are shared with Helix Cloud. Rename or delete this one in
          the{" "}
          <a href={DASHBOARD_URL} target="_blank" rel="noreferrer">
            Helix dashboard
          </a>
          .
        </p>
      )}
      {!SELF_HOSTED && (
        <div id="people-enrichment" className="wk-anchor">
          <EnrichmentTab />
        </div>
      )}
    </>
  );
}

// /settings/threads: how your Founder threads settle (a grantee's too),
// then how the workspace's answers read, which a grantee doesn't see.
// Without Founder a grantee, who has no Answers, is told there are no
// threads to settle.
function ThreadsTab() {
  const { grantee } = useWorkspace();
  return (
    <>
      {(FOUNDER || grantee) && <ThreadSettings />}
      {!grantee && (
        <Section
          id="answers"
          title="Answers"
          description="The workspace’s, for everyone in it: owners and admins change them."
        >
          <AnswersTab />
        </Section>
      )}
    </>
  );
}

// /settings/security: whether dashboards may be published at public links,
// where the build has them, and the audit log, which tells a member it is
// owners' and admins' only (where the build has no public links the page is
// theirs alone).
function SecurityTab() {
  return (
    <>
      {publicLinks && <SharingTab />}
      <AuditTab />
    </>
  );
}

// One Settings page: its title, the workspace's name under it, and the page.
// The Settings panel beside the sidebar lists the pages (shell.ts).
function SettingsPage({
  tab,
  label,
}: {
  tab: SettingsTab | undefined;
  label: string;
}) {
  const { name } = useWorkspace();
  return (
    <Page>
      <PageHeader title={label} subtitle={name} />
      <div className="wk-settings">
        {tab === undefined ? (
          <GeneralTab />
        ) : tab === "appearance" ? (
          <AppearanceTab />
        ) : tab === "threads" ? (
          <ThreadsTab />
        ) : tab === "ai" ? (
          <AiTab />
        ) : tab === "members" ? (
          TEAM ? (
            <TeamMembersTab />
          ) : (
            <MembersTab />
          )
        ) : tab === "access" ? (
          <AccessTab />
        ) : tab === "security" ? (
          <SecurityTab />
        ) : tab === "apps" ? (
          <PartnerAppsTab />
        ) : tab === "billing" ? (
          <BillingTab />
        ) : tab === "usage" ? (
          <UsagePage />
        ) : tab === "limits" ? (
          <LimitsPage />
        ) : (
          <ObservabilityPage />
        )}
      </div>
    </Page>
  );
}

// /settings (General) and a page for each other page settings-pages.ts
// gives the build: /settings/billing is where Stripe Checkout returns.
// /settings/slack, where Helix sends a local install back from linking it
// (the relay's redirect, which hosted Helix checks) and Slack's install
// returns without a return path, is Founder in Slack's page, /data/slack.
export function SettingsRoutes() {
  return (
    <Routes>
      {SETTINGS_GROUPS.flatMap((g) => g.pages).map((p) =>
        p.tab ? (
          <Route
            key={p.tab}
            path={p.tab}
            element={<SettingsPage tab={p.tab} label={p.label} />}
          />
        ) : (
          <Route
            key="general"
            index
            element={<SettingsPage tab={undefined} label={p.label} />}
          />
        ),
      )}
      <Route
        path="slack"
        element={<Navigate to={paths.dataCategory("slack")} replace />}
      />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}

// /slack/installed, where Slack returns from adding Helix Foundry (hosted:
// Helix finishes a local install's), /slack/connected, where it returns
// from a person's sign-in for Founder's search (hosted), and /slack/link,
// the link it sends a person in Slack.
export function SlackRoutes() {
  return (
    <Routes>
      {!SELF_HOSTED && (
        <Route path="installed" element={<SlackInstalledPage />} />
      )}
      {!SELF_HOSTED && (
        <Route path="connected" element={<SlackConnectedPage />} />
      )}
      <Route path="link" element={<SlackLinkPage />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}

// /relay/link (hosted): a local Foundry install asks to be linked to one of
// the caller's workspaces (main.tsx mounts it outside a local build).
export function RelayRoutes() {
  return (
    <Routes>
      <Route path="link" element={<RelayLinkPage />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}

// /oauth/authorize (hosted, where the build offers connected apps): a
// partner app asks to read one of the caller's workspaces (main.tsx mounts
// it, while onboarding too).
export function OAuthRoutes() {
  return (
    <Routes>
      <Route path="authorize" element={<PartnerAuthorizePage />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
