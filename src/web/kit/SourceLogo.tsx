import {
  Braces,
  ChartNoAxesCombined,
  ChartNoAxesColumn,
  Database,
  FileUp,
  Globe2,
  ReceiptText,
  Rocket,
  Sheet,
  Store,
  Workflow,
  type LucideIcon,
  Waypoints,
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
  amazon_seller: "amazon",
  shopify: "shopify",
  sap_hana: "sap",
  sevdesk: "sevdesk",
  convex: "convex",
  rds: "rds",
  redshift: "redshift",
  oracle: "oracle",
  google_ads: "google-ads",
  powerbi: "powerbi",
  azure: "azure",
  meta_ads: "meta",
  klaviyo: "klaviyo",
  cloudsql: "cloudsql",
  teams: "teams",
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
  microsoft_ads: "Microsoft Ads",
  amazon_seller: "Amazon Seller Central",
  triple_whale: "Triple Whale",
  paypal: "PayPal",
  mollie: "Mollie",
  sevdesk: "sevdesk",
  dealhub: "DealHub",
  apollo: "Apollo",
  ebay: "eBay",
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
  // A Clay source: an event source a Clay table's HTTP API column sends to.
  clay: "Clay",
};
// Kinds without a logo file draw these. Clay grants no licence to its logo
// for others' products, so its tile draws a sheet, as DealHub's and Apollo's
// draw generic marks (public/connectors/README.md).
const generic: Record<string, LucideIcon> = {
  events: Braces,
  clay: Sheet,
  neo4j: Waypoints,
  upload: FileUp,
  rest: Globe2,
  api: Braces,
  pipeline: Workflow,
  // No licensed Triple Whale logo is vendored (public/connectors/README.md).
  triple_whale: ChartNoAxesCombined,
  // DealHub publishes no logo or brand terms for its marks
  // (public/connectors/README.md).
  dealhub: ReceiptText,
  paypal: ReceiptText,
  mollie: ReceiptText,
  // Apollo licenses no logo file: a generic rocket stands for it.
  apollo: Rocket,
  microsoft_ads: ChartNoAxesColumn,
  // eBay allows its logo only under a written licence
  // (public/connectors/README.md): a generic storefront stands for it.
  ebay: Store,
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
  "klaviyo",
  "amazon",
]);
// Logos that are a square tile of their own (AWS's service icons): they fill
// their box, which then draws no border or padding around them.
const tileLogos = new Set(["redshift", "rds", "s3"]);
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
    tile: tileLogos.has(key),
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
  const { key, url, wordmark, tile, Icon } = sourceMark(
      source,
      useCurrentTheme(),
    ),
    label = connectorLabel(key);
  const logo = (
    <span
      className={cx(
        "hf-logo",
        wordmark && "is-wordmark",
        tile && "is-tile",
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
