import type { ReactNode } from "react";
import {
  Navigate,
  Route,
  Routes,
  matchPath,
  useLocation,
} from "react-router-dom";
import { SELF_HOSTED } from "../shared/deployment";
import { partnerApps } from "./areas/workspace/partner-apps";
import { granteeRedirect } from "./areas/workspace/access-model";
import { useAreaLevels } from "./areas/workspace/roles-access";
import { areaOfPath, areaOfSection } from "./areas/workspace/roles-model";
import { PlanEndedPage, usePlanEnded } from "./areas/workspace/plan-ended";
import { primaryNav } from "./shell/nav";
import { paths } from "./paths";
import { NotFound } from "./shell/ErrorBoundary";
import {
  automations,
  dashboards,
  data,
  lazyFrom,
  ontology,
  workspace,
} from "./area-loaders";

// The workspace's route table: every page of the shell.

// Each area's index.tsx exports its route components; this file owns the
// table, which main.tsx renders as the page and the sidebar's page previews
// (shell/page-preview.tsx) render in miniature.
const SettingsRoutes = lazyFrom(workspace, "SettingsRoutes"),
  // Slack's return from adding Helix Foundry, and its link to a person.
  SlackRoutes = lazyFrom(workspace, "SlackRoutes"),
  // Helix's page that links a local install to a workspace (hosted).
  RelayRoutes = lazyFrom(workspace, "RelayRoutes"),
  // A partner app's request to read a workspace (hosted, where offered).
  OAuthRoutes = lazyFrom(workspace, "OAuthRoutes");
// Data, Ontology, Dashboards and Automations (Agents, at /agents) own
// their whole URL prefix, and the
// Ontology area also the Explorer's and Ask's: each *Routes component holds
// its nested route table.
const DataRoutes = lazyFrom(data, "DataRoutes"),
  OntologyRoutes = lazyFrom(ontology, "OntologyRoutes"),
  ExploreRoutes = lazyFrom(ontology, "ExploreRoutes"),
  AskRoutes = lazyFrom(ontology, "AskRoutes"),
  DashboardsRoutes = lazyFrom(dashboards, "DashboardsRoutes"),
  AutomationsRoutes = lazyFrom(automations, "AutomationsRoutes");
// Where a provider returns from connecting a source by signing in, and where
// GitHub returns once Helix Foundry's GitHub App is installed: the Data
// area's.
const ConnectCallback = lazyFrom(data, "ConnectCallback"),
  ConnectGitHub = lazyFrom(data, "ConnectGitHub"),
  // Google's return from the caller's own Gmail sign-in (hosted).
  GmailConnected = lazyFrom(data, "GmailConnected");

// The onboarding's wizard, in place of a page it doesn't offer. The Helix
// MCP's connector links (/data?add=<kind>, with the sign-in an agent
// started: &sign_in=<id>) and the new-connector pages (/data/new,
// /data/new/<kind>) open their form on it, and its API source token links
// (/data/connections/<id>?token=new) the source's send panel
// (?event_source=<id>&token=new); a link's workspace is kept.
function ToOnboarding() {
  const { pathname, search } = useLocation(),
    params = new URLSearchParams(search),
    add =
      (pathname === "/data" && params.get("add")) ||
      matchPath("/data/new/:kind", pathname)?.params.kind ||
      (pathname === "/data/new" && "1"),
    signIn = add && params.get("sign_in"),
    source =
      params.get("token") === "new" &&
      matchPath("/data/connections/:connectorId", pathname)?.params.connectorId;
  const q = new URLSearchParams();
  if (add) q.set("add", add);
  if (signIn) q.set("sign_in", signIn);
  if (source) {
    q.set("event_source", source);
    q.set("token", "new");
  }
  const workspace = params.get("workspace");
  if (workspace) q.set("workspace", workspace);
  return (
    <Navigate to={paths.newOntology() + (q.size ? "?" + q : "")} replace />
  );
}
// /workflows/* and /automations/*, the section's addresses before it was
// Agents: old links (notify emails, Slack messages, the Helix MCP's and
// agents', the backend's before the rename) keep their query and hash.
function ToAgents() {
  const { pathname, search, hash } = useLocation();
  return (
    <Navigate
      to={{
        pathname: pathname.replace(
          /^\/(?:workflows|automations)(?=\/|$)/,
          "/agents",
        ),
        search,
        hash,
      }}
      replace
    />
  );
}
// The pages that do nothing but start work: once the workspace's plan has
// ended they say so instead, so nobody fills one in to be refused. A new
// agent's page is one until it holds a conversation (?thread=).
const WORK_PAGES = [
  "/ontology/new",
  "/ontology/sample",
  "/ontology/:ontologyId/generate",
  "/data/new",
  "/data/new/:kind",
  "/agents/new",
];
// / is Ask, on the ontology last opened (else the newest); a link's query
// goes with it. While the workspace has no ontology (`onboarding`), it
// offers only the new-ontology wizard, which connects data and uploads
// documents in place, the pages of the ontology it creates (they open
// before the list has it), Settings, for the plan a database connection
// needs, the callback of a sign-in started from the wizard, Founder in
// Slack (/data/slack) and Slack's return and link pages (hosted), the
// caller's own Gmail (/data/gmail) and Google's return from it (hosted), and a
// partner app's request to read the
// workspace (/oauth/authorize, where offered). One table either way, so a page open as
// the first ontology arrives stays mounted. A grantee (restricted to what
// source grants give) is never onboarding, and stays on Ask, its
// ontologies' overviews, Slack's link page, Founder in Slack and its Gmail
// (granteeRedirect). Where the user's role has Ask Hidden (Settings ›
// Roles), / opens the first section it has.
export function WorkspaceRoutes({
  onboarding,
  grantee,
  workflows,
}: {
  onboarding: boolean;
  grantee: boolean;
  workflows: boolean;
}) {
  const { pathname, search } = useLocation(),
    levels = useAreaLevels(),
    ended = usePlanEnded();
  // While setting up its first ontology, the wizard alone; once the plan has
  // ended that wizard can't run, so what it connected is opened instead, to
  // read or delete.
  const offered = (page: ReactNode) => (onboarding ? <ToOnboarding /> : page);
  const away = grantee ? granteeRedirect(pathname, workflows) : undefined;
  if (away) return <Navigate to={away} replace />;
  const home =
    pathname === "/" &&
    levels(areaOfPath(pathname)) === "hidden" &&
    primaryNav.find((n) => levels(areaOfSection(n.id)) !== "hidden");
  if (home) return <Navigate to={home.to} replace />;
  if (
    ended &&
    WORK_PAGES.some((path) => matchPath(path, pathname)) &&
    !new URLSearchParams(search).has("thread")
  )
    return <PlanEndedPage why={ended} />;
  return (
    <Routes>
      <Route
        path="/"
        element={offered(
          <Navigate to={{ pathname: "/ask", search }} replace />,
        )}
      />
      <Route
        path="/data/*"
        element={
          ended || pathname === "/data/slack" || pathname === "/data/gmail" ? (
            <DataRoutes />
          ) : (
            offered(<DataRoutes />)
          )
        }
      />
      {onboarding && <Route path="/ontology" element={<ToOnboarding />} />}
      <Route path="/ontology/*" element={<OntologyRoutes />} />
      <Route path="/explore/*" element={offered(<ExploreRoutes />)} />
      <Route path="/ask/*" element={offered(<AskRoutes />)} />
      <Route path="/dashboards/*" element={offered(<DashboardsRoutes />)} />
      <Route path="/agents/*" element={offered(<AutomationsRoutes />)} />
      <Route path="/workflows/*" element={<ToAgents />} />
      <Route path="/automations/*" element={<ToAgents />} />
      <Route path="/settings/*" element={<SettingsRoutes />} />
      <Route path="/slack/*" element={<SlackRoutes />} />
      {!SELF_HOSTED && (
        <Route path="/gmail/connected" element={<GmailConnected />} />
      )}
      {!SELF_HOSTED && <Route path="/relay/*" element={<RelayRoutes />} />}
      {partnerApps && <Route path="/oauth/*" element={<OAuthRoutes />} />}
      <Route path="/connect/callback" element={<ConnectCallback />} />
      <Route path="/connect/github" element={<ConnectGitHub />} />
      <Route path="*" element={offered(<NotFound />)} />
    </Routes>
  );
}
