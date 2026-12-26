// Data area URLs, merged into `paths` (src/web/paths.ts). Owned by the data
// area; do not import ../../paths here (it imports this file).
import type { ConnectorCategory } from "./model";

const enc = encodeURIComponent;
export const dataPaths = {
  // The Connectors overview: every connection, and the kinds to add.
  data: () => "/data",
  // One Connectors page's connections: Databases, Applications or Slack
  // (with Founder in Slack).
  dataCategory: (category: ConnectorCategory) => "/data/" + category,
  // The caller's own Gmail, which Founder reads for them alone (hosted).
  dataGmail: () => "/data/gmail",
  // The document sets, and each set's documents in the section's panel.
  dataDocuments: () => "/data/documents",
  // The new-connector page, or one kind's form (bound to the sign-in an
  // agent started with `signIn`). The Helix MCP's links (/data?add=<kind>
  // &sign_in=<id>, ?add=1) redirect here.
  newConnector: (kind?: string, signIn?: string | null) =>
    "/data/new" +
    (kind ? "/" + enc(kind) : "") +
    (kind && signIn ? "?sign_in=" + enc(signIn) : ""),
  connection: (connectorId: string) => "/data/connections/" + enc(connectorId),
  syncedTable: (connectorId: string, table: string) =>
    "/data/connections/" + enc(connectorId) + "/tables/" + enc(table),
  // A document of the workspace: its text, its set and the ontologies that
  // read it.
  dataDocument: (documentId: string) => "/data/documents/" + enc(documentId),
};
