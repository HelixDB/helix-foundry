// The Connectors section's panel beside the sidebar. The shell loads it
// apart from the Data pages, so it brings their styles itself.
import "../ontology/ontology.css";
import "../documents/documents.css";
import "./data.css";
import { Link, matchPath, useLocation } from "react-router-dom";
import { SELF_HOSTED, TEAM } from "../../../shared/deployment";
import { useQuery } from "@tanstack/react-query";
import {
  AppWindow,
  Cable,
  Database,
  FileText,
  Mail,
  Slack,
  type LucideIcon,
} from "lucide-react";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { documentSetQueries } from "../documents/documents-api";
import { connectorsQuery } from "./data-api";
import { gmailQuery, showsGmail } from "./gmail-api";
import { DocumentsTree } from "./documents-tree";
import {
  categoryCounts,
  connectorCategory,
  type ConnectorCategory,
} from "./model";

// The Connectors panel: a list of the section's pages, each with how many
// it holds: All connectors, Databases, Applications, Slack, Gmail (the
// caller's own, where the workspace offers it) and Documents.
// The page open is marked: its own entry (aria-current="page"), or, for a
// connection's page or a kind's form, its category's (aria-current="true"). On the Documents
// pages the panel is the documents' tree instead (./documents-tree.tsx),
// with a way back to this list. It reads the URL and the query cache, so it
// sits outside the page's routes; `onNavigate` runs on every link it
// follows (a phone's drawer closes on it).

type Entry = {
  to: string;
  label: string;
  icon: LucideIcon;
  count?: number;
  // The page itself, or the category of the page's connection or kind.
  current?: "page" | "true";
};

export function ConnectorsPanel({ onNavigate }: { onNavigate?: () => void }) {
  const { pathname } = useLocation();
  if (pathname === "/data/documents" || pathname.startsWith("/data/documents/"))
    return <DocumentsTree onNavigate={onNavigate} />;
  return <ConnectorsNav pathname={pathname} onNavigate={onNavigate} />;
}

function ConnectorsNav({
  pathname,
  onNavigate,
}: {
  pathname: string;
  onNavigate?: () => void;
}) {
  const { id, grantee } = useWorkspace(),
    // A grantee reads Founder in Slack and its own Gmail alone: no
    // connections or documents.
    connectors = useQuery({ ...connectorsQuery(id), enabled: !grantee }).data
      ?.connectors,
    sets = useQuery({ ...documentSetQueries.list(id), enabled: !grantee }).data,
    gmail = useQuery({ ...gmailQuery(id), enabled: !SELF_HOSTED }).data;
  const counts = connectors && categoryCounts(connectors),
    // The category of the connection or kind the page is about.
    connectorId = matchPath("/data/connections/:connectorId/*", pathname)
      ?.params.connectorId,
    kind =
      matchPath("/data/new/:kind", pathname)?.params.kind ??
      connectors?.find((c) => c.id === connectorId)?.kind,
    page = matchPath("/data/:category", pathname)?.params.category,
    // A category's own page, else the category of what the page is about.
    current = (c: ConnectorCategory) =>
      page === c
        ? ("page" as const)
        : kind && connectorCategory(kind) === c
          ? ("true" as const)
          : undefined;
  const category = (
    c: ConnectorCategory,
    label: string,
    icon: LucideIcon,
  ): Entry => ({
    to: paths.dataCategory(c),
    label,
    icon,
    count: counts?.[c],
    current: current(c),
  });
  const entries: Entry[] = [
    {
      to: paths.data(),
      label: "All connectors",
      icon: Cable,
      count: connectors?.length,
      current: pathname === paths.data() ? "page" : undefined,
    },
    category("databases", "Databases", Database),
    category("applications", "Applications", AppWindow),
    // A team install has no Slack: Slack's app is Helix's.
    ...(TEAM ? [] : [category("slack", "Slack", Slack)]),
    ...(showsGmail(gmail)
      ? [
          {
            to: paths.dataGmail(),
            label: "Gmail",
            icon: Mail,
            current:
              pathname === paths.dataGmail() ? ("page" as const) : undefined,
          },
        ]
      : []),
    {
      to: paths.dataDocuments(),
      label: "Documents",
      icon: FileText,
      count: sets?.reduce((n, s) => n + (s.documents || 0), 0),
    },
  ];
  return (
    <nav className="dp-nav" aria-label="Connectors pages">
      <ul>
        {entries
          .filter(
            (e) =>
              !grantee ||
              e.to === paths.dataCategory("slack") ||
              e.to === paths.dataGmail(),
          )
          .map((e) => (
            <li key={e.to}>
              <Link
                to={e.to}
                className="dp-link"
                aria-current={e.current}
                onClick={onNavigate}
              >
                <e.icon size={16} aria-hidden />
                <span className="dp-label">{e.label}</span>
                {e.count !== undefined && (
                  <span className="dp-count">{e.count}</span>
                )}
              </Link>
            </li>
          ))}
      </ul>
    </nav>
  );
}
