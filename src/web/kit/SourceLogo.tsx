import {
  Braces,
  ChartColumnBig,
  Cloud,
  CloudCog,
  Database,
  DatabaseZap,
  FileUp,
  Globe2,
  Megaphone,
  MessagesSquare,
  Orbit,
  ShoppingBag,
  ShoppingCart,
  ReceiptText,
  Workflow,
  type LucideIcon,
  Waypoints,
  ServerCog,
  Warehouse,
} from "lucide-react";
import type { Theme } from "../../shared/theme";
import { useCurrentTheme } from "../shell/theme";
import { cx } from "./util";

// Same logo files and names the onboarding connector cards use.
const logoFiles: Record<string, string> = {
  planetscale: "planetscale",
  workos: "workos",
  posthog: "posthog",
  github: "github",
  linear: "linear",
  calcom: "calcom",
  granola: "granola",
  slack: "slack",
  notion: "notion",
  google: "google",
  databuddy: "databuddy",
  attio: "attio",
  hubspot: "hubspot",
  stripe: "stripe",
  s3: "s3",
  postgres: "postgresql",
  mysql: "mysql-wordmark",
  neon: "neon",
  supabase: "supabase",
  sqlserver: "sqlserver",
  snowflake: "snowflake",
  databricks: "databricks",
  bigquery: "bigquery",
  clickhouse: "clickhouse",
  mongodb: "mongodb",
  salesforce: "salesforce",
  atlassian: "atlassian",
  microsoft365: "microsoft365",
  sharepoint_server: "sharepoint",
};
const labels: Record<string, string> = {
  planetscale: "PlanetScale",
  workos: "WorkOS",
  posthog: "PostHog",
  github: "GitHub",
  linear: "Linear",
  calcom: "Cal.com",
  granola: "Granola",
  slack: "Slack",
  notion: "Notion",
  google: "Google Workspace",
  databuddy: "Databuddy",
  attio: "Attio",
  hubspot: "HubSpot",
  stripe: "Stripe",
  s3: "Amazon S3",
  events: "API source",
  postgres: "PostgreSQL",
  mysql: "MySQL",
  neo4j: "Neo4j",
  neon: "Neon",
  supabase: "Supabase",
  upload: "Files",
  rest: "REST API",
  api: "Ingestion API",
  pipeline: "Pipeline output",
  sqlserver: "SQL Server",
  snowflake: "Snowflake",
  databricks: "Databricks",
  bigquery: "BigQuery",
  clickhouse: "ClickHouse",
  mongodb: "MongoDB",
  convex: "Convex",
  shopify: "Shopify",
  klaviyo: "Klaviyo",
  meta_ads: "Meta Ads",
  google_ads: "Google Ads",
  amazon_seller: "Amazon Seller Central",
  sevdesk: "sevdesk",
  salesforce: "Salesforce",
  atlassian: "Atlassian",
  microsoft365: "Microsoft 365",
  powerbi: "Power BI",
  sharepoint_server: "SharePoint Server",
  oracle: "Oracle",
  redshift: "Amazon Redshift",
  sap_hana: "SAP HANA",
  rds: "Amazon RDS and Aurora",
  cloudsql: "Google Cloud SQL",
  azure: "Azure Database",
  // No kind: a Microsoft 365 connection with Teams on (the Data area's
  // catalog has an entry of its own for it).
  teams: "Microsoft Teams",
};
// Kinds without a logo file draw these.
const generic: Record<string, LucideIcon> = {
  events: Braces,
  neo4j: Waypoints,
  upload: FileUp,
  rest: Globe2,
  api: Braces,
  pipeline: Workflow,
  teams: MessagesSquare,
  // Microsoft's Power BI mark isn't vendored (public/connectors/README.md):
  // a column chart stands for the reports' models.
  powerbi: ChartColumnBig,
  // Oracle licenses its logos to its partners only (public/connectors/README.md),
  // so a database stands for it.
  oracle: Database,
  // Amazon's Redshift mark isn't vendored either (public/connectors/README.md):
  // a warehouse stands for it.
  redshift: Warehouse,
  // SAP licenses its logo to partners only (public/connectors/README.md),
  // so an in-memory database stands for SAP HANA.
  sap_hana: DatabaseZap,
  // Convex's mark isn't vendored (public/connectors/README.md): an orbit
  // stands for its reactive database.
  convex: Orbit,
  // Shopify's mark isn't vendored (public/connectors/README.md): a
  // shopping bag stands for the store.
  shopify: ShoppingBag,
  // Klaviyo's mark isn't vendored (public/connectors/README.md): a
  // megaphone stands for its marketing.
  klaviyo: Megaphone,
  // Meta's marks need Meta's permission (public/connectors/README.md): a
  // megaphone stands for its ads.
  meta_ads: Megaphone,
  // Google's brand terms license the Google Ads mark case by case
  // (public/connectors/README.md): a megaphone stands for the ads.
  google_ads: Megaphone,
  // Amazon licenses its marks case by case (public/connectors/README.md):
  // a cart stands for Seller Central.
  amazon_seller: ShoppingCart,
  // sevdesk's mark isn't vendored (public/connectors/README.md): a receipt
  // stands for its bookkeeping.
  sevdesk: ReceiptText,
  // Hosted databases whose marks aren't vendored (AWS's, Google Cloud's
  // and Microsoft's trademark terms license them case by case): a
  // generic icon each (public/connectors/README.md), RDS's a managed
  // server, so it isn't SAP HANA's.
  rds: ServerCog,
  cloudsql: CloudCog,
  azure: Cloud,
};
const aliases: Record<string, string> = {
  postgresql: "postgres",
  "amazon s3": "s3",
  "blob storage": "s3",
  files: "upload",
  file: "upload",
  "rest api": "rest",
  "ingestion api": "api",
  "microsoft sql server": "sqlserver",
  mssql: "sqlserver",
  "oracle database": "oracle",
  redshift: "redshift",
  hana: "sap_hana",
  "sap hana cloud": "sap_hana",
  "google bigquery": "bigquery",
  "mongodb atlas": "mongodb",
  mongo: "mongodb",
  "power bi": "powerbi",
};

// Logos drawn for light backgrounds that have a variant for dark ones,
// <file>-dark.svg, whose dark parts are light (public/connectors/README.md).
const darkLogos = new Set([
  "planetscale",
  "mysql-wordmark",
  "posthog",
  "github",
  "calcom",
  "granola",
  "slack",
  "notion",
  "databuddy",
  "attio",
  "atlassian",
  "clickhouse",
]);
/** The URL of a logo file in public/connectors, in the page's theme. */
const logoUrl = (file: string, theme: Theme) =>
  `/connectors/${file}${theme === "dark" && darkLogos.has(file) ? "-dark" : ""}.svg`;

// Normalises connector names and kinds ("PostgreSQL", "Stripe") to a key.
export function connectorKey(...candidates: unknown[]): string {
  for (const c of candidates) {
    if (typeof c !== "string" || !c) continue;
    const k = c.toLowerCase();
    if (aliases[k]) return aliases[k];
    if (labels[k]) return k;
    const byLabel = Object.keys(labels).find(
      (key) => labels[key].toLowerCase() === k,
    );
    if (byLabel) return byLabel;
  }
  const first = candidates.find((c) => typeof c === "string" && c);
  return typeof first === "string" ? first.toLowerCase() : "upload";
}
export const connectorLabel = (key: string) =>
  labels[connectorKey(key)] || key.charAt(0).toUpperCase() + key.slice(1);

/** A source's mark in the page's theme: its logo's URL when it has one (a
 *  wordmark for MySQL), else the generic icon that stands for it. Every
 *  logo the site draws comes from here. */
export function sourceMark(source: string, theme: Theme) {
  const key = connectorKey(source),
    file = logoFiles[key];
  return {
    key,
    url: file ? logoUrl(file, theme) : undefined,
    wordmark: key === "mysql",
    Icon: generic[key] || Database,
  };
}

export function SourceLogo({
  source,
  size = 20,
  showLabel = false,
  className,
}: {
  // Connector key or name: "stripe", "postgres", "PostgreSQL", "upload"...
  source: string;
  size?: number;
  showLabel?: boolean;
  className?: string;
}) {
  const { key, url, wordmark, Icon } = sourceMark(source, useCurrentTheme()),
    label = connectorLabel(key);
  const logo = (
    <span
      className={cx(
        "hf-logo",
        wordmark && "is-wordmark",
        !url && "is-generic",
        !showLabel && className,
      )}
      style={{ width: size, height: size }}
      title={showLabel ? undefined : label}
      role={showLabel ? undefined : "img"}
      aria-label={showLabel ? undefined : label}
    >
      {url ? (
        <img src={url} alt="" />
      ) : (
        <Icon size={Math.round(size * 0.6)} aria-hidden />
      )}
    </span>
  );
  return showLabel ? (
    <span className={cx("hf-logo-label", className)}>
      {logo}
      <span>{label}</span>
    </span>
  ) : (
    logo
  );
}
