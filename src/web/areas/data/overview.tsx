import { useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Cable, MessageSquarePlus, Plus, SearchX, Upload } from "lucide-react";
import type { Connector } from "../../../shared/wfe";
import { number, errorText } from "../../api";
import { paths } from "../../paths";
import { RefreshFailed, canManage, useWorkspace } from "../../ui";
import {
  Button,
  ButtonLink,
  DataGrid,
  EmptyState,
  Page,
  PageHeader,
  RelativeTime,
  SearchInput,
  Section,
  Skeleton,
  SourceLogo,
  StatusBadge,
  connectorLabel,
  plural,
  NoValue,
  useIntentPrefetch,
} from "../../kit";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import { KindTile, useAddableKinds, useKindCounts } from "./connect-data";
import {
  connectorQuery,
  connectorSyncsQuery,
  connectorsQuery,
} from "./data-api";
import {
  catalogSlug,
  catalogTitle,
  connectionsIn,
  connectorBadge,
  featuredFirst,
  lastSyncedAt,
  rowTotal,
  type ConnectorCategory,
} from "./model";
import { RequestConnectorDialog } from "./request-connector";
import { useDataUpload } from "./upload";

// The Connectors pages: /data, every connection, and /data/databases and
// /data/applications, one category's (model.ts connectorCategory). Each has
// its totals, a search over its connections' names, kinds and tables, its
// connections in a grid (a row opens its connection), and under them the
// kinds to add (Add more data sources: a tile each, to its form's page).
// Owners and admins add a connection (New connector, /data/new) and, on
// the overview, upload documents into the default set (./upload.tsx); the
// sets themselves are the Documents page's (./documents-page.tsx). Anyone
// may request a connector Foundry lacks (./request-connector.tsx). One
// list each, so it stays light.

type ConnectionRow = Connector & {
  nameText: string;
  kindText: string;
  statusText: string;
  tableCount: number;
  records: number;
  syncedAt: string;
};

// Slack's page is its own (./slack-page.tsx).
type ListedCategory = Exclude<ConnectorCategory, "slack">;
const TITLES: Record<ListedCategory, [string, string]> = {
  databases: [
    "Databases",
    "Databases, warehouses and files Foundry reads tables from.",
  ],
  applications: [
    "Applications",
    "The apps your team works in, and the API sources your agents send to.",
  ],
};

export function ConnectorsPage({ category }: { category?: ListedCategory }) {
  const { id, role } = useWorkspace(),
    manage = canManage(role),
    navigate = useNavigate();
  const connectors = useQuery(connectorsQuery(id)),
    // The overview counts the documents too.
    documents = useQuery({
      ...documentQueries.workspace(id),
      enabled: !category,
    }),
    sets = useQuery({ ...documentSetQueries.list(id), enabled: !category });
  const files = useDataUpload(),
    [term, setTerm] = useState(""),
    [requesting, setRequesting] = useState(false),
    { kinds } = useAddableKinds({ category }),
    count = useKindCounts();
  const all = connectionsIn(connectors.data?.connectors || [], {
      category,
      label: connectorLabel,
    }),
    shown = term ? connectionsIn(all, { term, label: connectorLabel }) : all;
  const rows = shown.map(connectionRow);
  // The documents list is the uploads: the connections' count by set.
  const documentCount =
    (documents.data?.length || 0) +
    (sets.data || []).reduce(
      (n, s) => n + (s.connector ? s.documents || 0 : 0),
      0,
    );
  // A failed refetch keeps the page it had; the error state is for no data.
  const failed = !connectors.data && !!connectors.error;
  const [title, subtitle] = category
    ? TITLES[category]
    : [
        "Connectors",
        "Where your data comes from, what it holds and how it stays up to date.",
      ];
  const newConnector = manage && (
    <ButtonLink variant="primary" icon={Plus} to={paths.newConnector()}>
      New connector
    </ButtonLink>
  );
  return (
    <Page>
      <PageHeader
        breadcrumbs={
          category && [
            { label: "Connectors", to: paths.data() },
            { label: title },
          ]
        }
        title={title}
        subtitle={subtitle}
        meta={
          // Held while the totals load, so the grid never moves down.
          !connectors.data ? (
            <Skeleton width={180} />
          ) : (
            <>
              <span>{plural(all.length, "connection")}</span>
              <span>
                {plural(
                  all.reduce((n, c) => n + (c.tables || []).length, 0),
                  "table",
                )}
              </span>
              <span>
                {plural(
                  all.reduce((n, c) => n + rowTotal(c), 0),
                  "record",
                )}
              </span>
              {documents.data && sets.data && (
                <span>{plural(documentCount, "document")}</span>
              )}
            </>
          )
        }
        actions={
          manage && (
            <>
              {!category && (
                <Button
                  icon={Upload}
                  disabled={!files.ready}
                  onClick={() => files.choose()}
                >
                  Upload documents
                </Button>
              )}
              {newConnector}
            </>
          )
        }
      />
      {files.chooser}
      {connectors.data && <RefreshFailed query={connectors} />}
      {files.list}
      <Section
        title="Connections"
        id="dt-connections"
        actions={
          <Button
            variant="ghost"
            size="sm"
            icon={MessageSquarePlus}
            onClick={() => setRequesting(true)}
          >
            Request a connector
          </Button>
        }
      >
        {failed ? (
          <EmptyState
            icon={Cable}
            title="Couldn’t load your connections"
            text={errorText(connectors.error)}
            action={
              <Button onClick={() => void connectors.refetch()}>Retry</Button>
            }
          />
        ) : connectors.data && !all.length ? (
          <EmptyState
            illustration="no-connections"
            title={
              category
                ? `No ${title.toLowerCase()} connected`
                : "No data connected"
            }
            text={
              manage
                ? "Connect one from the sources below."
                : "An owner or admin can connect one."
            }
          />
        ) : (
          <>
            <SearchInput
              className="dc-search"
              value={term}
              onChange={setTerm}
              label="Search connections"
              placeholder="Search connections"
            />
            {connectors.data && !rows.length ? (
              <EmptyState
                size="sm"
                icon={SearchX}
                title={`No connection matches “${term.trim()}”`}
                action={
                  <Button size="sm" onClick={() => setTerm("")}>
                    Clear search
                  </Button>
                }
              />
            ) : (
              <ConnectionsGrid
                rows={rows}
                loading={connectors.isPending}
                onOpen={(c) => navigate(paths.connection(c.id))}
              />
            )}
          </>
        )}
      </Section>
      {manage && kinds.length > 0 && (
        <Section
          title="Add more data sources"
          id="dt-add"
          actions={
            <ButtonLink
              variant="ghost"
              size="sm"
              to={paths.newConnector()}
              aria-label={`Browse all ${plural(kinds.length, "kind")}`}
            >
              Browse all
              {!category && kinds.length > 8 && (
                <span className="hf-num dt-browse-count"> {kinds.length}</span>
              )}
            </ButtonLink>
          }
        >
          <div
            className={`dc-tiles dc-tiles--compact${category ? "" : " dc-tiles--short"}`}
            role="list"
          >
            {/* Every kind, featured first; a phone shows the first eight of
                the overview's, Browse all the rest. A category's page is its
                catalog, so keeps them all. */}
            {(category ? kinds : featuredFirst(kinds)).map((k) => (
              <div role="listitem" key={catalogSlug(k)}>
                <KindTile
                  entry={k}
                  count={count(k)}
                  compact
                  to={paths.newConnector(catalogSlug(k))}
                />
              </div>
            ))}
          </div>
        </Section>
      )}
      {requesting && (
        <RequestConnectorDialog onClose={() => setRequesting(false)} />
      )}
    </Page>
  );
}

/** Connections in the kit's grid: a row opens its connection. */
export function ConnectionsGrid({
  rows,
  loading = false,
  onOpen,
}: {
  rows: ConnectionRow[];
  loading?: boolean;
  onOpen: (c: Connector) => void;
}) {
  const { id, grantee } = useWorkspace(),
    qc = useQueryClient(),
    // A connection's page and its syncs are read while the pointer rests on
    // its name (a grantee reads no connection's page).
    intent = useIntentPrefetch(),
    prefetch = (c: Connector) => () => {
      if (grantee) return;
      void qc.prefetchQuery(connectorQuery(id, c.id));
      void qc.prefetchQuery(connectorSyncsQuery(id, c.id));
    };
  return (
    <DataGrid<ConnectionRow>
      label="Connections"
      loading={loading}
      rows={rows}
      getRowKey={(c) => c.id}
      rowHeight={44}
      maxHeight={520}
      onRowClick={onOpen}
      typeIcons={false}
      // On a phone the name stays put while the rest scroll under it, and
      // the columns it can do without (Kind, Tables, Created) give way.
      pinFirst
      columns={[
        {
          key: "nameText",
          label: "Name",
          width: 190,
          grow: true,
          render: (c) => (
            <span className="dt-grid-name">
              <SourceLogo source={c.kind} size={24} />
              <Link
                to={paths.connection(c.id)}
                className="on-row-link hf-grid-text"
                {...intent(prefetch(c))}
              >
                {c.nameText}
              </Link>
            </span>
          ),
        },
        { key: "kindText", label: "Kind", width: 120, hideBelow: 720 },
        {
          key: "statusText",
          label: "Status",
          width: 110,
          render: (c) => {
            const b = connectorBadge(c);
            return (
              <span
                title={
                  c.lastSync?.status === "CONNECTOR_SYNC_STATUS_FAILED"
                    ? c.lastSync.error
                    : undefined
                }
              >
                <StatusBadge status={b.status} label={b.label} size="sm" />
              </span>
            );
          },
        },
        {
          key: "tableCount",
          label: "Tables",
          width: 90,
          type: "integer",
          hideBelow: 560,
        },
        {
          key: "records",
          label: "Records",
          width: 100,
          type: "integer",
          render: (c) => number(c.records),
        },
        {
          key: "syncedAt",
          label: "Last synced",
          width: 120,
          type: "timestamp",
          render: (c) =>
            c.syncedAt ? <RelativeTime value={c.syncedAt} /> : <NoValue />,
        },
        {
          key: "createdAt",
          label: "Created",
          width: 110,
          type: "timestamp",
          hideBelow: 800,
          render: (c) =>
            c.createdAt ? <RelativeTime value={c.createdAt} /> : <NoValue />,
        },
      ]}
    />
  );
}

/** A connection as the grids show it. */
export const connectionRow = (c: Connector): ConnectionRow => ({
  ...c,
  nameText: c.name || connectorLabel(c.kind),
  kindText: catalogTitle(c.kind) || connectorLabel(c.kind),
  statusText: connectorBadge(c).label,
  tableCount: (c.tables || []).length,
  records: rowTotal(c),
  syncedAt: lastSyncedAt(c) || "",
});
