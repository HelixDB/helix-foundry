// Data area: route components lazy-loaded by main.tsx. Documents share
// their cards, text and lists with the Ontology area's views of them, and
// the callouts and stacks of the Ontology area's pages.
import "../ontology/ontology.css";
import "../documents/documents.css";
import "./data.css";
import {
  Navigate,
  Route,
  Routes,
  useParams,
  useSearchParams,
} from "react-router-dom";
import { CLAY, SELF_HOSTED, TEAM } from "../../../shared/deployment";
import { paths } from "../../paths";
import { NotFound } from "../../shell/ErrorBoundary";
import { ConnectCallbackPage } from "./connect-callback";
import { ConnectGitHubPage } from "./github-install-step";
import { ConnectionDetail } from "./connection";
import { DataDocumentPage } from "./document";
import { DocumentsPage } from "./documents-page";
import { GmailConnectedPage } from "./gmail-connected";
import { GmailPage } from "./gmail-page";
import { NewConnectionPage, NewConnectorPage } from "./new-connector";
import { catalogEntry } from "./model";
import { ConnectorsPage } from "./overview";
import { SlackPage } from "./slack-page";
import { SyncedTablePage } from "./table";

// /data: every connection. The Helix MCP's connector links (?add=<kind>,
// with the sign-in an agent started: &sign_in=<id>; add=teams, Microsoft
// 365's form with Teams on; add=<provider>, a hosted database's; add=clay, a Clay source's, only
// where the build offers Clay (CLAY); ?add=1, or a kind this build doesn't know, for
// any kind) open the new-connector pages in its place.
export function DataHome() {
  const [params] = useSearchParams(),
    add = params.get("add"),
    entry = add ? catalogEntry(add) : undefined;
  if (add)
    return (
      <Navigate
        to={
          entry && !(entry.kind === "clay" && !CLAY)
            ? paths.newConnector(add, params.get("sign_in"))
            : paths.newConnector()
        }
        replace
      />
    );
  return <ConnectorsPage />;
}
// /data/connections/:connectorId
export function ConnectionPage() {
  const { connectorId = "" } = useParams();
  return <ConnectionDetail key={connectorId} connectorId={connectorId} />;
}
// /data/connections/:connectorId/tables/:table
export function TablePage() {
  const { connectorId = "", table = "" } = useParams();
  return (
    <SyncedTablePage
      key={connectorId + "/" + table}
      connectorId={connectorId}
      table={table}
    />
  );
}
// /data/documents/:documentId
export function DocumentPage() {
  const { documentId = "" } = useParams();
  return <DataDocumentPage key={documentId} documentId={documentId} />;
}
// /connect/callback: where a provider returns from connecting a source by
// signing in, outside /data so the onboarding offers it too (main.tsx).
export function ConnectCallback() {
  return <ConnectCallbackPage />;
}
// /connect/github: where GitHub returns once Helix Foundry's GitHub App is
// installed (its Setup URL), outside /data for the same reason.
export function ConnectGitHub() {
  return <ConnectGitHubPage />;
}
// /gmail/connected: where Google returns from the caller's own Gmail
// sign-in, outside /data so a workspace being onboarded finishes it too.
export function GmailConnected() {
  return <GmailConnectedPage />;
}
// /data/*: the Data area's route table (main.tsx delegates the whole
// prefix). The section's panel (./panel.tsx) sits beside the sidebar,
// outside these routes.
export function DataRoutes() {
  return (
    <Routes>
      <Route index element={<DataHome />} />
      <Route
        path="databases"
        element={<ConnectorsPage key="databases" category="databases" />}
      />
      <Route
        path="applications"
        element={<ConnectorsPage key="applications" category="applications" />}
      />
      {/* A team install has no Slack: Slack's app is Helix's. */}
      <Route
        path="slack"
        element={TEAM ? <Navigate to={paths.data()} replace /> : <SlackPage />}
      />
      {/* Reading Gmail is Helix's own Google app's: hosted only. */}
      {!SELF_HOSTED && <Route path="gmail" element={<GmailPage />} />}
      <Route path="new" element={<NewConnectorPage />} />
      <Route path="new/:kind" element={<NewConnectionPage />} />
      <Route path="connections/:connectorId" element={<ConnectionPage />} />
      <Route
        path="connections/:connectorId/tables/:table"
        element={<TablePage />}
      />
      <Route path="documents" element={<DocumentsPage />} />
      <Route path="documents/:documentId" element={<DocumentPage />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
