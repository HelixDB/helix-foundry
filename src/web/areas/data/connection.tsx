import { useEffect, useState } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Cable,
  CirclePause,
  CircleStop,
  Folder,
  KeyRound,
  MoreHorizontal,
  Pencil,
  RefreshCw,
  Table2,
  Trash2,
  TriangleAlert,
} from "lucide-react";
import { SELF_HOSTED } from "../../../shared/deployment";
import type {
  Connector,
  ConnectorResponse,
  ConnectorSync,
  ConnectorSyncResponse,
  ListConnectorSyncsResponse,
  ListConnectorsResponse,
} from "../../../shared/wfe";
import { ApiError, sentence, errorText } from "../../api";
import { paths } from "../../paths";
import {
  Loading,
  RefreshFailed,
  canManage,
  useAction,
  useWorkspace,
} from "../../ui";
import {
  Button,
  ButtonLink,
  ConfirmDialog,
  DataGrid,
  Dialog,
  DropdownMenu,
  EmptyState,
  KeyValue,
  MenuItem,
  Page,
  PageHeader,
  Panel,
  RelativeTime,
  Section,
  Skeleton,
  SkeletonText,
  SourceLogo,
  StatusBadge,
  Tag,
  connectorLabel,
  formatDate,
  formatNumber,
  formatRelative,
  plural,
  useNow,
  type KeyValueItem,
  NoValue,
} from "../../kit";
import { documentSetQueries } from "../documents/documents-api";
import { readersText } from "../documents/model";
import { useOntologyNames } from "../documents/sets";
import { mapsTablesText } from "../ontology/model";
import { Callout } from "../ontology/parts";
import { ProGate } from "../workspace/pro-gate";
import { ConnectionForm } from "./connection-form";
import { EventSourcePage } from "./event-source-page";
import { GatewaySetup, GatewaySourceForm } from "./gateway-source";
import { GitHubInstallStep } from "./github-install-step";
import {
  inWorkspace,
  installStorage,
  needsGitHubInstall,
  rememberInstall,
} from "./github-install";
import {
  cancelSyncs,
  connectorKindsQuery,
  connectorQuery,
  connectorSyncQuery,
  connectorSyncsQuery,
  connectorsQuery,
  deleteConnector,
  syncConnector,
} from "./data-api";
import {
  DATABASE_DEFAULTS,
  amazonSummary,
  AMAZON_OPTIONAL_TABLES,
  amazonDated,
  CANCEL_SYNC_TEXT,
  cdcLine,
  connectorBadge,
  googleAdsCustomer,
  isDatabase,
  isEventSource,
  isGatewaySource,
  isKnownKind,
  isLiveSync,
  keyLabel,
  lastSyncedAt,
  liveSyncs,
  manualOnly,
  META_ADS_BREAKDOWNS,
  noTlsLabel,
  pausedReason,
  readsThroughApp,
  missedNotice,
  setLimitNotice,
  sourceSummary,
  syncBadge,
  syncProgress,
  syncSummary,
} from "./model";
import { SlackNotices, SlackStatusLine } from "./slack-status";
import { SyncDetailDialog } from "./sync-detail";
import { useTableMappings } from "./mapped-tables";
import { useAccessCheck } from "../workspace/access-guard";
import {
  AccountNotices,
  SignInAgainButton,
  useSignInStart,
  type SignedInArrival,
} from "./sign-in";
import { accountLine, needsSignIn } from "./sign-ins";

const crumbs = [{ label: "Connectors", to: paths.data() }];
// The sync history's columns; Details takes what the panel has left.
const COL = 108;

const readOrNot = (on?: boolean) => (on ? "Read" : "Not read");

// What a connector's settings say, never its credential: one connected by
// signing in says whose access it reads with instead, and for GitHub where
// Helix Foundry reads (`installUrl`, the app's install page). `onInstall`
// (owners and admins) installs it in this tab, coming back here to sync;
// anyone else's link opens GitHub beside the page.
function details(
  c: Connector,
  installUrl?: string,
  onInstall?: () => void,
): KeyValueItem[] {
  const config = c.config,
    items: KeyValueItem[] = [
      { label: "Connector", value: connectorLabel(c.kind) },
      c.account
        ? { label: "Access", value: accountLine(c) }
        : readsThroughApp(c)
          ? {
              label: "Access",
              value: `Helix Foundry’s Slack app in ${c.slackStatus!.teamName || "Slack"}`,
            }
          : { label: "Credential", value: c.secretHint, mono: true },
    ];
  if (manualOnly(c))
    items.push({ label: "Syncs", value: "Only when you press Sync now" });
  if (c.account && c.kind === "github")
    items.push({
      label: "GitHub App",
      value: installUrl ? (
        <>
          Reads where Helix Foundry is installed, and only the repositories
          chosen there.{" "}
          {onInstall ? (
            <a href={installUrl} onClick={onInstall}>
              Install it or change its repositories
            </a>
          ) : (
            <a href={installUrl} target="_blank" rel="noopener noreferrer">
              Install it on an organization
            </a>
          )}
        </>
      ) : (
        "Reads where Helix Foundry is installed"
      ),
    });
  if (config && "posthog" in config) {
    const p = config.posthog;
    items.push(
      {
        label: "Region",
        value:
          p.region === "custom"
            ? p.host
            : p.region === "eu"
              ? "EU Cloud"
              : "US Cloud",
      },
      { label: "Project", value: p.projectId, mono: true },
      { label: "Event history", value: plural(p.eventDays || 30, "day") },
    );
  }
  if (config && "notion" in config) {
    const n = config.notion;
    items.push(
      {
        label: "Tables",
        value: n.tables?.length ? n.tables.join(", ") : "Every table",
      },
      {
        label: "Pages",
        value:
          n.pages === "NOTION_PAGES_DATABASE_ROWS"
            ? n.tables?.length
              ? "Rows of the chosen databases only"
              : "Database rows only"
            : "Every shared page",
      },
    );
  }
  if (config && "sevdesk" in config && config.sevdesk.files)
    items.push({ label: "Documents", value: "Receipt and invoice PDFs" });
  if (config && "granola" in config)
    items.push({
      label: "Documents",
      value: config.granola.transcripts ? "Notes and transcripts" : "Notes",
    });
  if (config && "slack" in config)
    items.push(
      {
        label: "Message history",
        value: plural(config.slack.historyDays || 90, "day"),
      },
      // Hosted, a grant of it gives someone restricted only the channels
      // they're in (Settings › Access › Source permissions).
      ...(SELF_HOSTED
        ? []
        : [
            {
              label: "Permissions",
              value: "Follows channel membership in Slack",
            },
          ]),
    );
  if (config && "databuddy" in config)
    items.push(
      {
        label: "Websites",
        value:
          (config.databuddy.websiteIds || []).join(", ") || "Every website",
        mono: !!config.databuddy.websiteIds?.length,
      },
      {
        label: "History",
        value: plural(config.databuddy.historyDays || 90, "day"),
      },
    );
  if (config && "metaAds" in config)
    items.push(
      {
        label: "Ad accounts",
        value:
          (config.metaAds.adAccountIds || [])
            .map((id) => `act_${id}`)
            .join(", ") || "Every ad account",
        mono: !!config.metaAds.adAccountIds?.length,
      },
      // Prepare always stores one; an older answer may lack it.
      ...(config.metaAds.historyStart
        ? [{ label: "History from", value: config.metaAds.historyStart }]
        : []),
      {
        label: "Catalog products",
        value: !config.metaAds.productInsights
          ? "Not read"
          : (config.metaAds.productMonths ?? 0) > 2
            ? `Read for the last ${config.metaAds.productMonths} months; earlier months kept`
            : "Read for this month and the one before; earlier months kept",
      },
      {
        label: "Monthly invoices",
        value: readOrNot(config.metaAds.monthlyInvoices),
      },
      {
        label: "Breakdowns",
        value:
          (config.metaAds.breakdowns || [])
            .map(
              (b) => META_ADS_BREAKDOWNS.find((o) => o.value === b)?.label || b,
            )
            .join(", ") || "None",
      },
      {
        label: "Product catalogs",
        value: (config.metaAds.catalogIds || []).join(", ") || "None",
        mono: !!config.metaAds.catalogIds?.length,
      },
    );
  if (config && "powerbi" in config)
    items.push(
      { label: "Tenant", value: config.powerbi.tenantId, mono: true },
      { label: "App", value: config.powerbi.clientId, mono: true },
      {
        label: "Workspaces",
        value:
          (config.powerbi.workspaces || []).join(", ") || "Every workspace",
        mono: !!config.powerbi.workspaces?.length,
      },
    );
  if (config && "shopify" in config)
    items.push(
      { label: "Store", value: config.shopify.shop || "", mono: true },
      {
        label: "App",
        value: config.shopify.clientId || "A custom app’s access token",
        mono: !!config.shopify.clientId,
      },
      ...(config.shopify.sales
        ? [{ label: "Optional tables", value: "Sales" }]
        : []),
    );
  if (config && "salesforce" in config)
    items.push(
      {
        label: "My Domain",
        value: config.salesforce.myDomain || "",
        mono: true,
      },
      {
        label: "Consumer key",
        value: config.salesforce.consumerKey || "",
        mono: true,
      },
    );
  if (config && "atlassian" in config)
    items.push(
      { label: "Site", value: config.atlassian.siteUrl || "", mono: true },
      { label: "Account", value: config.atlassian.email || "", mono: true },
      ...(config.atlassian.jira
        ? [
            {
              label: "Jira projects",
              value:
                (config.atlassian.projectKeys || []).join(", ") ||
                "Every project",
              mono: !!config.atlassian.projectKeys?.length,
            },
          ]
        : []),
      ...(config.atlassian.confluence
        ? [
            {
              label: "Confluence spaces",
              value:
                (config.atlassian.spaceKeys || []).join(", ") || "Every space",
              mono: !!config.atlassian.spaceKeys?.length,
            },
          ]
        : []),
    );
  if (config && "microsoft365" in config)
    items.push(
      { label: "Tenant", value: config.microsoft365.tenantId, mono: true },
      { label: "App", value: config.microsoft365.clientId, mono: true },
      {
        label: "Sites",
        value: (config.microsoft365.sites || []).join(", ") || "Every site",
        mono: !!config.microsoft365.sites?.length,
      },
      {
        label: "OneDrive",
        value: config.microsoft365.oneDrive ? "Every user’s" : "Not read",
      },
      {
        label: "Teams",
        value: config.microsoft365.teams
          ? "The teams the app was added to"
          : "Not read",
      },
      // Hosted, a grant of it gives someone restricted only the files,
      // teams and channels shared with them (Settings › Access › Source
      // permissions).
      ...(SELF_HOSTED
        ? []
        : [
            {
              label: "Permissions",
              value: config.microsoft365.teams
                ? "Follows file sharing and team and channel membership in Microsoft 365"
                : "Follows file sharing in Microsoft 365",
            },
          ]),
    );
  if (config && "google" in config)
    items.push(
      // Signed in, it reads as the person who signed in (Access).
      ...(c.account
        ? []
        : [{ label: "Acts as", value: config.google.subject, mono: true }]),
      {
        label: "Event history",
        value: plural(config.google.eventDays || 90, "day"),
      },
      {
        label: "Drive folders",
        value: config.google.driveFolders
          ? (config.google.driveFolders.folderIds || []).join(", ")
          : "Every folder",
        mono: !!config.google.driveFolders,
      },
      ...(config.google.driveFolders?.pdfSetPerFolder
        ? [{ label: "PDF sets", value: "One for each Drive folder" }]
        : []),
    );
  if (config && "github" in config) {
    const g = config.github;
    items.push(
      {
        label: "Repositories",
        value: g.repos?.length
          ? g.repos.join(", ")
          : c.account
            ? "Every repository Helix Foundry is installed on that it can see (of more than 100, the 100 pushed to last)"
            : "Every repository the token reads (of more than 100, the 100 pushed to last)",
      },
      { label: "Review history", value: plural(g.reviewDays || 90, "day") },
    );
  }
  if (config && "s3" in config) {
    const s = config.s3;
    items.push(
      { label: "Bucket", value: s.bucket, mono: true },
      { label: "Folder", value: s.prefix || "Whole bucket", mono: !!s.prefix },
      { label: "Region", value: s.region, mono: true },
      ...("keys" in s
        ? [
            { label: "Access key ID", value: s.keys.accessKeyId, mono: true },
            ...(s.keys.endpoint
              ? [{ label: "Endpoint", value: s.keys.endpoint, mono: true }]
              : []),
          ]
        : "role" in s
          ? [{ label: "Role ARN", value: s.role?.roleArn, mono: true }]
          : []),
      {
        label: "Tables",
        value: s.tables?.length ? s.tables.join(", ") : "Every table",
      },
    );
  }
  const d =
    config && "postgres" in config
      ? config.postgres
      : config && "mysql" in config
        ? config.mysql
        : config && "sqlserver" in config
          ? config.sqlserver
          : undefined;
  if (d)
    items.push(
      {
        label: "Host",
        value: `${d.host}${d.port ? ":" + d.port : ""}`,
        mono: true,
      },
      { label: "Database", value: d.database, mono: true },
      { label: "User", value: d.user, mono: true },
      ...(isDatabase(c.kind) && DATABASE_DEFAULTS[c.kind].schema
        ? [
            {
              label: "Schema",
              value: d.schema || DATABASE_DEFAULTS[c.kind].schema,
              mono: true,
            },
          ]
        : []),
      {
        label: "Tables",
        value: d.tables?.length ? d.tables.join(", ") : "Every table",
      },
      {
        label: "Encryption",
        value:
          d.disableTls && isDatabase(c.kind)
            ? noTlsLabel(c.kind)
            : d.ca
              ? "TLS, verified with your CA"
              : "TLS, verified",
      },
      ...(c.kind === "sqlserver" || Object.keys(d.cursorColumns || {}).length
        ? [
            {
              label: "Cursor columns",
              value: Object.entries(d.cursorColumns || {}).length
                ? Object.entries(d.cursorColumns || {})
                    .map(([t, col]) => `${t}.${col}`)
                    .join(", ")
                : "None: every sync reads every table",
            },
          ]
        : []),
    );
  if (config && "snowflake" in config) {
    const s = config.snowflake,
      cursors = Object.entries(s.cursorColumns || {});
    items.push(
      { label: "Account", value: s.account, mono: true },
      { label: "User", value: s.user, mono: true },
      { label: "Role", value: s.role || "The user’s default", mono: !!s.role },
      { label: "Warehouse", value: s.warehouse, mono: true },
      { label: "Database", value: s.database, mono: true },
      {
        label: "Schemas",
        value: s.schemas?.length ? s.schemas.join(", ") : "Every schema",
      },
      {
        label: "Tables",
        value: s.tables?.length ? s.tables.join(", ") : "Every table",
      },
      {
        label: "Cursor columns",
        value: cursors.length
          ? cursors.map(([t, col]) => `${t}.${col}`).join(", ")
          : "None: every sync reads every table",
      },
    );
  }
  if (config && "oracle" in config) {
    const o = config.oracle,
      cursors = Object.entries(o.cursorColumns || {});
    items.push(
      {
        label: "Host",
        value: `${o.host}${o.port ? ":" + o.port : ""}`,
        mono: true,
      },
      { label: "Service", value: o.serviceName, mono: true },
      { label: "User", value: o.user, mono: true },
      {
        label: "Schemas",
        value: o.schemas?.length
          ? o.schemas.join(", ")
          : "Every schema the user can read",
      },
      {
        label: "Tables",
        value: o.tables?.length ? o.tables.join(", ") : "Every table",
      },
      {
        label: "Encryption",
        value: o.disableTls
          ? noTlsLabel("oracle")
          : o.serverCertDn
            ? `TCPS, verified as ${o.serverCertDn}`
            : o.ca
              ? "TCPS, verified with your CA"
              : "TCPS, verified",
      },
      {
        label: "Cursor columns",
        value: cursors.length
          ? cursors.map(([t, col]) => `${t}.${col}`).join(", ")
          : "None: every sync reads every table",
      },
    );
  }
  if (config && "redshift" in config) {
    const r = config.redshift,
      cursors = Object.entries(r.cursorColumns || {});
    items.push(
      { label: "Endpoint", value: r.host, mono: true },
      { label: "Port", value: String(r.port || 5439), mono: true },
      { label: "Database", value: r.database, mono: true },
      { label: "Schema", value: r.schema || "public", mono: true },
      "role" in r
        ? { label: "IAM role", value: r.role.roleArn, mono: true }
        : { label: "User", value: r.password.user, mono: true },
      {
        label: "Tables",
        value: r.tables?.length ? r.tables.join(", ") : "Every table",
      },
      {
        label: "Cursor columns",
        value: cursors.length
          ? cursors.map(([t, col]) => `${t}.${col}`).join(", ")
          : "None: every sync reads every table",
      },
      { label: "Encryption", value: "TLS, verified against Amazon’s CAs" },
    );
  }
  if (config && "databricks" in config) {
    const d = config.databricks,
      cursors = Object.entries(d.cursorColumns || {});
    items.push(
      {
        label: "Workspace",
        value: (d.workspaceUrl || "").replace(/^https:\/\//, ""),
        mono: true,
      },
      { label: "SQL warehouse", value: d.warehouseId, mono: true },
      {
        label: "Signs in as",
        value:
          "oauth" in d
            ? `Service principal ${d.oauth.clientId || ""}`
            : "A personal access token",
      },
      { label: "Catalogs", value: (d.catalogs || []).join(", "), mono: true },
      {
        label: "Schemas",
        value: d.schemas?.length
          ? d.schemas.join(", ")
          : "Every schema of the catalogs",
      },
      {
        label: "Tables",
        value: d.tables?.length ? d.tables.join(", ") : "Every table",
      },
      {
        label: "Cursor columns",
        value: cursors.length
          ? cursors.map(([t, col]) => `${t}.${col}`).join(", ")
          : "None: every sync reads every table",
      },
    );
  }
  if (config && "convex" in config) {
    const c = config.convex;
    items.push(
      {
        label: "Deployment",
        value: (c.deploymentUrl || "").replace(/^https:\/\//, ""),
        mono: true,
      },
      {
        label: "Tables",
        value: c.tables?.length ? c.tables.join(", ") : "Every table",
      },
    );
  }
  if (config && "tripleWhale" in config) {
    const tw = config.tripleWhale;
    items.push(
      { label: "Shop", value: tw.shopId || "", mono: true },
      { label: "Reporting currency", value: tw.currency || "" },
      { label: "Shop time zone", value: tw.timezone || "" },
      ...(tw.historyStart
        ? [{ label: "History from", value: tw.historyStart }]
        : []),
      { label: "Campaigns by day", value: tw.campaigns ? "Read" : "Not read" },
      {
        label: "Order discounts, fees, refunds and cost of goods",
        value: tw.orderCosts ? "Read" : "Not read",
      },
      { label: "Ad bids by day", value: tw.adBids ? "Read" : "Not read" },
      {
        label: "Marketing and sales reports",
        value: tw.reports ? "Read" : "Not read",
      },
    );
  }
  if (config && "klaviyo" in config) {
    const k = config.klaviyo;
    items.push(
      { label: "History from", value: k.historyStart || "Two years back" },
      {
        label: "Event metrics",
        value: k.eventMetricIds?.length
          ? k.eventMetricIds.join(", ")
          : "Placed Order",
        mono: !!k.eventMetricIds?.length,
      },
      {
        label: "Conversion metric",
        value: k.conversionMetricId || "Placed Order",
        mono: !!k.conversionMetricId,
      },
      {
        label: "Segments",
        value: k.segmentIds?.length ? k.segmentIds.join(", ") : "None",
        mono: !!k.segmentIds?.length,
      },
      {
        label: "Predictive analytics",
        value: k.predictiveAnalytics ? "Read" : "Not read",
      },
    );
  }
  if (config && "microsoftAds" in config) {
    const m = config.microsoftAds;
    items.push(
      { label: "Manager customer ID", value: m.customerId || "", mono: true },
      { label: "Advertiser account ID", value: m.accountId || "", mono: true },
      {
        label: "History from",
        value: m.historyStart || "Last 90 settled days",
      },
    );
  }
  if (config && "googleAds" in config) {
    const g = config.googleAds;
    items.push(
      {
        label: "Accounts",
        value: (g.customerIds || []).map(googleAdsCustomer).join(", "),
        mono: true,
      },
      {
        label: "Manager account",
        value: g.loginCustomerId
          ? googleAdsCustomer(g.loginCustomerId)
          : "None: the credential is a user of each account",
      },
      { label: "History from", value: g.historyStart || "" },
    );
  }
  if (config && "amazonSeller" in config) {
    const a = config.amazonSeller;
    items.push(
      { label: "App", value: a.clientId || "", mono: true },
      { label: "Marketplaces", value: amazonSummary(a) },
      { label: "History from", value: a.historyStart || "" },
    );
    if (a.extraTables?.length)
      items.push({
        label: "Optional tables",
        value: AMAZON_OPTIONAL_TABLES.filter(([t]) =>
          a.extraTables!.includes(t),
        )
          .map(([, label]) => label)
          .join(", "),
      });
    if (a.extraTables?.some((t) => amazonDated(t)))
      items.push({
        label: "Monthly reports",
        value: `Last ${a.reportMonths || 3} months each full read`,
      });
  }
  if (config && "ebay" in config) {
    const e = config.ebay;
    items.push(
      { label: "App ID", value: e.clientId || "", mono: true },
      { label: "History from", value: e.historyStart || "" },
    );
  }
  if (config && "sapHana" in config) {
    const h = config.sapHana,
      cursors = Object.entries(h.cursorColumns || {});
    items.push(
      {
        label: "Host",
        value: `${h.host}${h.port ? ":" + h.port : ""}`,
        mono: true,
      },
      { label: "User", value: h.user, mono: true },
      {
        label: "Schemas",
        value: h.schemas?.length ? h.schemas.join(", ") : "Every schema",
      },
      {
        label: "Tables",
        value: h.tables?.length ? h.tables.join(", ") : "Every table",
      },
      {
        label: "Encryption",
        value: h.disableTls
          ? "No TLS"
          : h.ca
            ? "TLS, verified with your CA"
            : "TLS, verified",
      },
      {
        label: "Cursor columns",
        value: cursors.length
          ? cursors.map(([t, col]) => `${t}.${col}`).join(", ")
          : "None: every sync reads every table",
      },
    );
  }
  if (config && "bigquery" in config) {
    const b = config.bigquery,
      cursors = Object.entries(b.cursorColumns || {});
    items.push(
      { label: "Project", value: b.project, mono: true },
      {
        label: "Datasets",
        value: b.datasets?.length
          ? b.datasets.join(", ")
          : "Every dataset it can read",
      },
      {
        label: "Tables",
        value: b.tables?.length ? b.tables.join(", ") : "Every table",
      },
      {
        label: "Cursor columns",
        value: cursors.length
          ? cursors.map(([t, col]) => `${t}.${col}`).join(", ")
          : "None: every sync reads every table",
      },
    );
  }
  if (config && "clickhouse" in config) {
    const ch = config.clickhouse,
      cursors = Object.entries(ch.cursorColumns || {}),
      keys = Object.entries(ch.keyColumns || {});
    items.push(
      {
        label: "Server",
        value: `${ch.host}${ch.port ? ":" + ch.port : ""}`,
        mono: true,
      },
      { label: "User", value: ch.user, mono: true },
      {
        label: "Encryption",
        value: ch.disableTls ? "No TLS" : "TLS, certificate verified",
      },
      {
        label: "Databases",
        value: ch.databases?.length
          ? ch.databases.join(", ")
          : "Every database",
      },
      {
        label: "Tables",
        value: ch.tables?.length ? ch.tables.join(", ") : "Every table",
      },
      {
        label: "Key columns",
        value: keys.length
          ? keys
              .map(([t, k]) => `${t} (${(k.columns || []).join(", ")})`)
              .join(", ")
          : "Merging engines’ sorting keys only",
      },
      {
        label: "Cursor columns",
        value: cursors.length
          ? cursors.map(([t, col]) => `${t}.${col}`).join(", ")
          : "None: every sync reads every table",
      },
    );
  }
  if (config && "mongodb" in config) {
    const m = config.mongodb,
      fields = Object.entries(m.cursorFields || {});
    items.push(
      // Stored without its password.
      { label: "Connection string", value: m.connectionString, mono: true },
      {
        label: "Databases",
        value: m.databases?.length
          ? m.databases.join(", ")
          : "Every database the user can read",
      },
      {
        label: "Collections",
        value: m.tables?.length ? m.tables.join(", ") : "Every collection",
      },
      {
        label: "Changes",
        value: m.changeStreams
          ? "Change streams, where the plan reads a database’s log"
          : fields.length
            ? `Cursor fields: ${fields.map(([t, f]) => `${t}.${f}`).join(", ")}`
            : "None: every sync reads every collection",
      },
      {
        label: "Sample",
        value: `${(m.sampleSize || 1000).toLocaleString("en")} documents per collection`,
      },
      ...(m.ca
        ? [{ label: "Encryption", value: "TLS, verified with your CA" }]
        : []),
    );
  }
  items.push({
    label: "Created",
    value: c.createdAt && formatDate(c.createdAt),
  });
  return items;
}

// /data/connections/:connectorId: a connection's syncs, settings and tables
// (helix-foundry's areas/data/connection.tsx), and the sets of documents its
// syncs write (a Granola note each), with how many each holds, whether it
// is at its cap and which ontologies read it. While a sync is queued or
// running, its status is polled until it ends, then everything refreshes.
// An API source has a page of its own (./event-source-page.tsx).
export function ConnectionDetail({ connectorId }: { connectorId: string }) {
  const { id, role, notify } = useWorkspace(),
    action = useAction(),
    qc = useQueryClient(),
    navigate = useNavigate(),
    arrival = (useLocation().state || {}) as SignedInArrival,
    signIn = useSignInStart(),
    manage = canManage(role),
    // A stuck sync's poll returns the same sync, which renders nothing:
    // the clock ages its "Last progress" instead.
    now = useNow(15_000);
  // The list that linked here holds this connection already: the page
  // renders from its row while the GET reads it fresh.
  const listed = qc
    .getQueryData<ListConnectorsResponse>(connectorsQuery(id).queryKey)
    ?.connectors?.find((c) => c.id === connectorId);
  const connector = useQuery({
      ...connectorQuery(id, connectorId),
      placeholderData: listed && { connector: listed },
      // Through Helix's Slack app, its backfill moves on by itself.
      refetchInterval: (q) =>
        q.state.data?.connector.slackStatus?.backfill ? 15_000 : false,
    }),
    syncs = useQuery(connectorSyncsQuery(id, connectorId)),
    kinds = useQuery(connectorKindsQuery(id)),
    sets = useQuery(documentSetQueries.list(id)),
    ontologyName = useOntologyNames();
  const last = connector.data?.connector.lastSync;
  const polled = useQuery({
    ...connectorSyncQuery(id, last?.id || ""),
    enabled: isLiveSync(last),
  });
  // The polled sync is newer than the connector's copy of it.
  const current: ConnectorSync | null | undefined =
    polled.data && polled.data.sync.id === last?.id ? polled.data.sync : last;
  const live = isLiveSync(current);
  // A sync as the WFE just answered it goes into the connection (as its
  // last sync, when it is that one or `latest`), its history and its own
  // read at once, so Sync now and Cancel sync show without waiting for
  // those to be read again.
  const showSync = (sync: ConnectorSync, latest: boolean) => {
    qc.setQueryData<ConnectorResponse>(
      connectorQuery(id, connectorId).queryKey,
      (d) =>
        d && (latest || d.connector.lastSync?.id === sync.id)
          ? { ...d, connector: { ...d.connector, lastSync: sync } }
          : d,
    );
    qc.setQueryData<ListConnectorSyncsResponse>(
      connectorSyncsQuery(id, connectorId).queryKey,
      (d) => {
        if (!d) return d;
        const syncs = d.syncs || [];
        return {
          ...d,
          syncs: syncs.some((x) => x.id === sync.id)
            ? syncs.map((x) => (x.id === sync.id ? sync : x))
            : [sync, ...syncs],
        };
      },
    );
    qc.setQueryData<ConnectorSyncResponse>(
      connectorSyncQuery(id, sync.id).queryKey,
      { sync },
    );
  };
  const syncNow = () =>
    action.run(async () => {
      const r = await syncConnector(id, connectorId, "connection");
      showSync(r.sync, true);
      return r;
    }, "Sync queued");
  // Each polled status change refreshes the history; the end of the sync
  // refreshes the connector, its tables and its sets too.
  const polledStatus = polled.data?.sync.status;
  useEffect(() => {
    if (!polledStatus) return;
    const ended = !isLiveSync(polled.data!.sync);
    void qc.invalidateQueries({
      queryKey: ended
        ? [id, "connectors"]
        : [id, "connectors", connectorId, "syncs"],
    });
    if (ended) void qc.invalidateQueries({ queryKey: [id, "document-sets"] });
  }, [polledStatus]);
  // Editing its settings, or to enter another key (the fix of a pause).
  const [editing, setEditing] = useState<"settings" | "credential" | null>(
      null,
    ),
    [deleting, setDeleting] = useState<"confirm" | "pending" | null>(null),
    // Cancel sync's confirm is open on the syncs live when it opened.
    [cancelling, setCancelling] = useState<string[] | null>(null),
    // The sync whose details are open (a Recent syncs row, or the failure's
    // Details), read live from the history or the polled sync.
    [shownSync, setShownSync] = useState<string | null>(null);
  // Of the syncs the confirm opened on, those still live: it cancels only
  // these, and closes once none is (a sync that ended meanwhile has nothing
  // left to cancel), unless its own cancel is under way.
  const toCancel = cancelling
    ? liveSyncs(current, syncs.data?.syncs || [])
        .map((s) => s.id)
        .filter((s) => cancelling.includes(s))
    : [];
  useEffect(() => {
    if (cancelling && !toCancel.length && !action.pending) setCancelling(null);
  }, [cancelling, toCancel.length, action.pending]);
  // Who would stop reading through source grants, asked before it goes.
  const access = useAccessCheck();
  // The ontologies whose current versions map its tables, read once its
  // delete is asked for: their loads fail until they stop mapping them.
  const mappedBy = useTableMappings(
    connectorId,
    deleting
      ? (connector.data?.connector.tables || []).flatMap((t) =>
          t.name ? [t.name] : [],
        )
      : [],
    ontologyName,
  );
  useEffect(() => {
    if (signIn.error) notify(errorText(signIn.error), true);
  }, [signIn.error]);
  // Leaves the page before the deleted connection is refetched as missing.
  const remove = async () => {
    setDeleting("pending");
    if (!(await access.check({ deleteConnector: connectorId })))
      return setDeleting("confirm");
    try {
      await deleteConnector(id, connectorId);
      navigate(paths.data());
      qc.removeQueries({ queryKey: [id, "connectors", connectorId] });
      // Its sets and their documents went with it.
      await Promise.all(
        ["connectors", "document-sets", "documents"].map((key) =>
          qc.invalidateQueries({ queryKey: [id, key] }),
        ),
      );
      notify("Connection deleted");
    } catch (e) {
      setDeleting("confirm");
      notify(errorText(e), true);
    }
  };
  if (connector.isPending)
    return (
      <Page>
        <PageHeader
          breadcrumbs={crumbs}
          icon={<Skeleton width={42} height={42} radius={8} />}
          loading={{ subtitle: 1, meta: true, actions: manage }}
        />
        <SkeletonText lines={4} />
      </Page>
    );
  if (!connector.data)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title="Connection unavailable" />
        {connector.error instanceof ApiError &&
        connector.error.status === 404 ? (
          <EmptyState
            icon={Cable}
            title="This connection no longer exists"
            text={errorText(connector.error)}
            action={<ButtonLink to={paths.data()}>All data</ButtonLink>}
          />
        ) : (
          <EmptyState
            icon={Cable}
            title="Couldn’t load this connection"
            text={errorText(connector.error)}
            action={
              <Button onClick={() => void connector.refetch()}>Retry</Button>
            }
          />
        )}
      </Page>
    );
  const c = connector.data.connector;
  if (isEventSource(c.kind)) return <EventSourcePage source={c} />;
  const shown =
    shownSync === current?.id
      ? current
      : syncs.data?.syncs?.find((r) => r.id === shownSync);
  const name = c.name || connectorLabel(c.kind),
    // Nothing syncs while its account needs signing in again.
    broken = needsSignIn(c),
    // Through Helix's Slack app, Slack sends its messages: no Sync.
    pushed = readsThroughApp(c),
    badge = connectorBadge({ ...c, lastSync: current }),
    // Automatic syncs stopped on a failure that comes back until someone
    // changes the connection: Sync now would only fail again.
    paused = pausedReason({ ...c, lastSync: current }),
    refreshed = lastSyncedAt(c),
    // A long sync that reads says so, unlike one that is stuck.
    progress = current ? syncProgress(current, now) : "",
    tables = c.tables || [],
    own = (sets.data || []).filter((s) => s.connector?.connectorId === c.id),
    kind = kinds.data?.kinds?.find((k) => k.kind === c.kind),
    // A Pro connection on a workspace that left Pro: the WFE refuses its
    // syncs until it upgrades again.
    gated = kind?.available === false,
    installUrl = kind?.github?.installUrl,
    // Installing Helix Foundry's GitHub App from here comes back here.
    install = {
      workspaceId: id,
      connectorId: c.id,
      to: inWorkspace(paths.connection(c.id), id),
    },
    // A signed-in GitHub connector's last sync read nothing for want of
    // the app's install: owners and admins get the install step, unless
    // the sign-in that just made it shows it already.
    installAfterSync =
      manage &&
      !!installUrl &&
      c.kind === "github" &&
      !!c.account &&
      current?.status === "CONNECTOR_SYNC_STATUS_FAILED" &&
      needsGitHubInstall(current.error),
    installShown =
      installAfterSync && needsGitHubInstall(arrival.discoveryProblem),
    // Paused, editing the connection is the fix, unless another is: signing
    // in again, adding Helix's Slack app again (its notices say how), a
    // plan's gate or GitHub's install step.
    fixByEdit =
      !!paused &&
      !broken &&
      !pushed &&
      !gated &&
      !installAfterSync &&
      isKnownKind(c.kind);
  const cdc = cdcLine(c);
  return (
    <Page>
      <PageHeader
        breadcrumbs={[...crumbs, { label: name }]}
        icon={<SourceLogo source={c.kind} size={42} />}
        title={name}
        subtitle={[connectorLabel(c.kind), sourceSummary(c)]
          .filter(Boolean)
          .join(" · ")}
        meta={
          <>
            <StatusBadge status={badge.status} label={badge.label} />
            <SlackStatusLine connector={c} />
            {cdc && <span title={cdc.detail || undefined}>{cdc.label}</span>}
            {progress && <span>{progress}</span>}
            {refreshed && <RelativeTime value={refreshed} prefix="Synced " />}
            {current?.status === "CONNECTOR_SYNC_STATUS_FAILED" &&
              current.finishedAt && (
                <RelativeTime value={current.finishedAt} prefix="Failed " />
              )}
          </>
        }
        actions={
          manage && (
            <>
              {/* Stopped until someone fixes it, its fix takes Sync now's
                  place: signing in again, or editing the connection with
                  its key field focused. A plan's gate has its own way. */}
              {!pushed &&
                (broken ? (
                  <SignInAgainButton connector={c} size="md" />
                ) : fixByEdit ? (
                  <Button
                    variant="primary"
                    icon={Pencil}
                    onClick={() => setEditing("credential")}
                  >
                    Edit connection
                  </Button>
                ) : (
                  <Button
                    icon={RefreshCw}
                    pending={action.pending}
                    disabled={live || gated}
                    // A gateway pushes on its own schedule: this syncs
                    // what it has sent, and never asks it for more.
                    title={
                      isGatewaySource(c.kind)
                        ? "Syncs what the gateway has already sent; it doesn’t make the gateway push"
                        : undefined
                    }
                    onClick={() => void syncNow()}
                  >
                    {live ? "Syncing…" : "Sync now"}
                  </Button>
                ))}
              <DropdownMenu
                label="Connection actions"
                align="end"
                trigger={<MoreHorizontal size={16} aria-hidden />}
              >
                {isKnownKind(c.kind) && !isEventSource(c.kind) && (
                  <MenuItem
                    icon={Pencil}
                    onSelect={() => setEditing("settings")}
                  >
                    Edit connection
                  </MenuItem>
                )}
                {/* Paused, a sync once it's fixed at the source. */}
                {fixByEdit && (
                  <MenuItem
                    icon={RefreshCw}
                    disabled={action.pending}
                    onSelect={() => void syncNow()}
                  >
                    Sync now
                  </MenuItem>
                )}
                {/* A sync someone doesn't want to wait for: it ends at
                    once, with a follow-up waiting behind it, after a
                    confirm that says what it keeps. A gateway's syncs,
                    like Slack's through the app, merge what it pushed:
                    the WFE refuses to cancel them. */}
                {live && !pushed && !isGatewaySource(c.kind) && (
                  <MenuItem
                    icon={CircleStop}
                    disabled={action.pending}
                    onSelect={() =>
                      setCancelling(
                        liveSyncs(current, syncs.data?.syncs || []).map(
                          (s) => s.id,
                        ),
                      )
                    }
                  >
                    Cancel sync
                  </MenuItem>
                )}
                {/* Signed in: anyone who manages it may sign it in again
                    as themselves. */}
                {c.account && (
                  <MenuItem
                    icon={KeyRound}
                    disabled={signIn.pending}
                    onSelect={() =>
                      void signIn.go({ kind: c.kind, connectorId: c.id })
                    }
                  >
                    Sign in again
                  </MenuItem>
                )}
                <MenuItem
                  icon={Trash2}
                  danger
                  onSelect={() => setDeleting("confirm")}
                >
                  Delete connection
                </MenuItem>
              </DropdownMenu>
            </>
          )
        }
      />
      <RefreshFailed query={connector} />
      <AccountNotices
        connector={c}
        arrival={arrival}
        installUrl={kind?.github?.installUrl}
      />
      <SlackNotices connector={c} current={current} setup={kind?.slack} />
      {/* Its Helix Gateway pushes with the connection's send tokens. */}
      {isGatewaySource(c.kind) && <GatewaySetup source={c} />}
      {gated && (
        <ProGate
          feature={`${connectorLabel(c.kind)} connections`}
          className="dc-pro-gate"
        />
      )}
      {installAfterSync && !installShown && (
        <GitHubInstallStep
          problem={current!.error!}
          installUrl={installUrl!}
          install={install}
        />
      )}
      {fixByEdit && (
        <Callout
          icon={CirclePause}
          tone="danger"
          title="Automatic syncs are paused until this is fixed"
          text={`${sentence(paused)} Its tables keep what its last sync read. ${manage ? "Edit the connection to fix it: saving it syncs again." : "Ask an owner or admin to fix it."}`}
        />
      )}
      {current?.status === "CONNECTOR_SYNC_STATUS_FAILED" &&
        current.error &&
        !fixByEdit &&
        !broken &&
        !installAfterSync &&
        // What keeps Slack's app from reading says it already.
        !(pushed && c.slackStatus?.state !== "SLACK_FEED_STATE_LIVE") && (
          <div className="dc-sync-failed">
            <Callout
              icon={TriangleAlert}
              tone="danger"
              title={`The last sync failed${current.finishedAt ? ` ${formatRelative(current.finishedAt)}` : ""}`}
              text={<span className="dc-error-text">{current.error}</span>}
            >
              <span className="dc-callout-actions">
                {manage && !pushed && !gated && (
                  <Button
                    size="sm"
                    icon={RefreshCw}
                    pending={action.pending}
                    disabled={live}
                    onClick={() => void syncNow()}
                  >
                    Sync now
                  </Button>
                )}
                {manage && isKnownKind(c.kind) && (
                  <Button
                    size="sm"
                    icon={Pencil}
                    onClick={() => setEditing("settings")}
                  >
                    Edit connection
                  </Button>
                )}
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => setShownSync(current.id)}
                >
                  Sync details
                </Button>
              </span>
            </Callout>
          </div>
        )}
      <div className="dc-connection-grid">
        <Panel title="Recent syncs" padded={false}>
          <DataGrid
            label="Recent syncs"
            loading={syncs.isPending}
            rows={syncs.data?.syncs || []}
            getRowKey={(r) => r.id}
            onRowClick={(r) => setShownSync(r.id)}
            maxHeight={360}
            emptyText="No syncs yet."
            typeIcons={false}
            columns={[
              {
                key: "status",
                label: "Status",
                width: COL,
                render: (r) => {
                  const b = syncBadge(r.id === current?.id ? current : r);
                  return (
                    <StatusBadge status={b.status} label={b.label} size="sm" />
                  );
                },
                sortValue: (r) => r.status,
              },
              {
                key: "createdAt",
                label: "Started",
                type: "timestamp",
                width: COL,
                render: (r) => (
                  <span className="dc-clip">
                    {r.createdAt ? (
                      <RelativeTime value={r.createdAt} />
                    ) : (
                      <NoValue />
                    )}
                  </span>
                ),
              },
              // rowsSynced is the rows the tables held once the sync
              // ended, the snapshot's size, not the rows it changed: a
              // sync of one new row reads as the whole table.
              {
                key: "rowsSynced",
                label: "Total rows",
                type: "integer",
                width: COL,
                render: (r) =>
                  r.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED" ? (
                    <span title="Rows its tables held after this sync, not only those it changed">
                      {formatNumber(r.rowsSynced)}
                    </span>
                  ) : (
                    <NoValue />
                  ),
              },
              {
                key: "error",
                label: "Details",
                width: COL,
                grow: true,
                // On a phone a sync's row opens its details.
                hideBelow: 480,
                sortable: false,
                render: (r) => {
                  const shown = r.id === current?.id ? current : r;
                  const text = syncProgress(shown, now) || syncSummary(shown);
                  return text;
                },
              },
            ]}
          />
        </Panel>
        <Panel title="Details">
          <KeyValue
            items={details(
              c,
              installUrl,
              manage
                ? () => rememberInstall(installStorage(), install)
                : undefined,
            )}
          />
        </Panel>
      </div>
      <Section
        title="Tables"
        description="Each table’s newest snapshot, with its columns and keys."
      >
        {tables.length ? (
          <ul className="dc-dataset-list" aria-label="Synced tables">
            {tables.map((t) => {
              const key = keyLabel(t),
                links = (t.foreignKeys || []).length;
              return (
                <li key={t.name}>
                  <Link to={paths.syncedTable(c.id, t.name)}>
                    <Table2 size={15} aria-hidden />
                    <strong className="ds-name" title={t.name}>
                      {t.name}
                    </strong>
                    <span className="dc-dataset-meta">
                      {plural(Number(t.rowCount || 0), "row")} ·{" "}
                      {plural((t.columns || []).length, "column")}
                    </span>
                    <span className="dc-dataset-meta dc-dataset-keys">
                      <span className="ds-name" title={key}>
                        {key}
                      </span>
                      {links > 0 && (
                        <span className="ds-tag">{plural(links, "link")}</span>
                      )}
                    </span>
                  </Link>
                </li>
              );
            })}
          </ul>
        ) : (
          <EmptyState
            size="sm"
            icon={Table2}
            title="No tables yet"
            text={
              live
                ? "Tables appear when this sync finishes."
                : "Tables appear after the first sync finishes."
            }
          />
        )}
      </Section>
      {own.length > 0 && (
        <Section
          title="Documents"
          id="dc-documents"
          description="What its syncs write as documents, a set each, newest first at the source. A generation reads them as it reads any set, and extracting them draws on the month’s budget."
        >
          <ul className="dt-sets" aria-label="Document sets">
            {own.map((s) => {
              const label = s.name || s.id,
                held = s.documents || 0,
                missed = missedNotice(c.missedDocuments, s.connector?.stream),
                readers = s.readBy || [];
              return (
                <li key={s.id} aria-label={label}>
                  <Folder size={16} className="dt-icon" aria-hidden />
                  <span className="dt-set-text">
                    <strong>{label}</strong>
                    <span>
                      {[
                        plural(held, "document"),
                        setLimitNotice(s),
                        readersText(label, readers, ontologyName),
                      ]
                        .filter(Boolean)
                        .join(" · ")}
                    </span>
                    {missed && <span title={missed}>{missed}</span>}
                  </span>
                  <Tag tone={readers.length ? "success" : "neutral"}>
                    {readers.length
                      ? `Read by ${readers.length === 1 ? ontologyName(readers[0]!.ontologyId) : plural(readers.length, "ontology", "ontologies")}`
                      : "Not read"}
                  </Tag>
                </li>
              );
            })}
          </ul>
        </Section>
      )}
      {editing && isGatewaySource(c.kind) && (
        <Dialog
          title={`Edit ${name}`}
          size="lg"
          onClose={() => setEditing(null)}
        >
          <div className="dc-connect-form">
            <GatewaySourceForm
              connector={c}
              onDone={async (_, message) => {
                await qc.invalidateQueries({ queryKey: [id, "connectors"] });
                setEditing(null);
                notify(message);
              }}
            />
          </div>
        </Dialog>
      )}
      {editing &&
        isKnownKind(c.kind) &&
        !isEventSource(c.kind) &&
        !isGatewaySource(c.kind) && (
          <Dialog
            title={`Edit ${name}`}
            size="lg"
            onClose={() => setEditing(null)}
          >
            <div className="dc-connect-form">
              {/* The kind's S3 setup decides the form's access choices (S3's
                and Redshift's), and Slack's whether it may read through
                Helix's app, so those forms wait for the kinds. */}
              {(c.kind !== "s3" &&
                c.kind !== "redshift" &&
                c.kind !== "slack") ||
              kinds.data ? (
                <ConnectionForm
                  kind={c.kind}
                  connector={c}
                  setup={kind?.s3}
                  slack={kind?.slack}
                  focusCredential={editing === "credential"}
                  onDone={async (_, message) => {
                    await qc.invalidateQueries({
                      queryKey: [id, "connectors"],
                    });
                    setEditing(null);
                    notify(message);
                  }}
                />
              ) : kinds.error ? (
                <p role="alert" className="error-box">
                  {errorText(kinds.error)}
                </p>
              ) : (
                <Loading />
              )}
            </div>
          </Dialog>
        )}
      {shown && (
        <SyncDetailDialog sync={shown} onClose={() => setShownSync(null)} />
      )}
      {cancelling && (toCancel.length > 0 || action.pending) && (
        <ConfirmDialog
          title="Cancel this sync?"
          description={CANCEL_SYNC_TEXT}
          confirmLabel="Cancel sync"
          cancelLabel="Keep syncing"
          pending={action.pending}
          onCancel={() => setCancelling(null)}
          onConfirm={async () => {
            await action.run(async () => {
              for (const sync of await cancelSyncs(id, c.kind || "", toCancel))
                showSync(sync, false);
            }, "Sync cancelled");
            setCancelling(null);
          }}
        />
      )}
      {deleting && (
        <ConfirmDialog
          title={`Delete “${name}”?`}
          description={`Foundry stops syncing it, and its tables${own.length ? " and documents" : ""} leave this workspace’s data. The source itself is not changed.${mappedBy.length ? ` ${mapsTablesText(mappedBy)}: ${mappedBy.length === 1 ? "its" : "their"} loads and automatic refreshes then fail, naming the tables, until ${mappedBy.length === 1 ? "the version is" : "the versions are"} revised to stop mapping them; the current load serves on meanwhile.` : ""}`}
          confirmLabel="Delete connection"
          permanent
          tone="danger"
          pending={deleting === "pending"}
          onCancel={() => setDeleting(null)}
          onConfirm={remove}
        />
      )}
      {access.dialog}
    </Page>
  );
}
