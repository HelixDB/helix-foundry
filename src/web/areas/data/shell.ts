import { lazy } from "react";
import { Cable, FileText, Table2 } from "lucide-react";
import { connectorLabel, plural } from "../../kit";
import { SELF_HOSTED, TEAM } from "../../../shared/deployment";
import type { AreaShell } from "../../shell/types";
import { paths } from "../../paths";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import { formatBytes } from "../documents/model";
import { connectorsQuery } from "./data-api";
import { gmailQuery, showsGmail } from "./gmail-api";

// The Connectors panel and command palette groups for the Data area
// (Connectors in the sidebar). The panel lists the section's pages beside
// the sidebar, and on the Documents pages the documents' tree; the palette
// finds those pages, connections and synced tables from one connector list
// each, and documents from the documents and sets lists.
const connectors = (workspaceId: string) =>
  connectorsQuery(workspaceId)
    .queryFn()
    .then((r) => r.connectors || []);

// The Connectors panel: the section's panel beside the sidebar, loaded with
// Data.
const ConnectorsPanel = lazy(() =>
  import("./panel").then((m) => ({ default: m.ConnectorsPanel })),
);

export const dataShell: AreaShell = {
  panel: {
    data: {
      kind: "component",
      label: "Connectors",
      title: "Connectors",
      component: ConnectorsPanel,
    },
  },
  palette: [
    {
      id: "connector-pages",
      label: "Connectors",
      icon: Cable,
      load: async (workspaceId) =>
        [
          [
            "Databases",
            paths.dataCategory("databases"),
            "Databases, warehouses and files",
          ],
          [
            "Applications",
            paths.dataCategory("applications"),
            "Apps and API sources",
          ],
          // A team install has no Slack: Slack's app is Helix's.
          ...(TEAM
            ? []
            : [
                [
                  "Slack",
                  paths.dataCategory("slack"),
                  "Slack’s connections and Founder in Slack",
                ],
              ]),
          // The caller's own, where the workspace offers it (hosted). A read
          // of it that fails takes no other page with it.
          ...(!SELF_HOSTED &&
          showsGmail(
            await gmailQuery(workspaceId)
              .queryFn()
              .catch(() => undefined),
          )
            ? [["Gmail", paths.dataGmail(), "Your own email, for Founder"]]
            : []),
          ["Documents", paths.dataDocuments(), "Document sets and uploads"],
        ].map(([title, href, subtitle]) => ({
          id: href!,
          title: title!,
          subtitle,
          href: href!,
        })),
    },
    {
      id: "connections",
      label: "Connections",
      icon: Cable,
      load: async (workspaceId) =>
        (await connectors(workspaceId)).map((c) => ({
          id: c.id,
          title: c.name || connectorLabel(c.kind),
          subtitle: [
            connectorLabel(c.kind),
            `${(c.tables || []).length} tables`,
          ].join(" · "),
          href: paths.connection(c.id),
        })),
    },
    {
      id: "tables",
      label: "Tables",
      icon: Table2,
      load: async (workspaceId) =>
        (await connectors(workspaceId)).flatMap((c) =>
          (c.tables || []).map((t) => ({
            id: c.id + "/" + t.name,
            title: t.name,
            subtitle: [
              c.name || connectorLabel(c.kind),
              plural(Number(t.rowCount || 0), "row"),
            ].join(" · "),
            description: (t.columns || []).map((col) => col.name).join(" "),
            href: paths.syncedTable(c.id, t.name),
          })),
        ),
    },
    {
      id: "documents",
      label: "Documents",
      icon: FileText,
      load: async (workspaceId) => {
        const [documents, sets] = await Promise.all([
          documentQueries.workspace(workspaceId).queryFn(),
          documentSetQueries.list(workspaceId).queryFn(),
        ]);
        const setName = new Map(sets.map((s) => [s.id, s.name || s.id]));
        return documents.map((d) => ({
          id: d.id,
          title: d.name || d.id,
          subtitle: [setName.get(d.setId || ""), formatBytes(d.sizeBytes)]
            .filter(Boolean)
            .join(" · "),
          href: paths.dataDocument(d.id),
        }));
      },
    },
  ],
};
