import type {
  AmazonSellerConnectorConfig,
  EbayConnectorConfig,
  PayPalConnectorConfig,
  AtlassianConnectorConfig,
  ClickHouseConnectorConfig,
  Connector,
  ConnectorConfig,
  CreateConnectorRequest,
  ConnectorForeignKey,
  ConnectorKindName,
  ConnectorMissedDocuments,
  ConnectorSync,
  ConnectorTable,
  ConvexConnectorConfig,
  GoogleAdsConnectorConfig,
  DatabaseConnectorConfig,
  DatabricksConnectorConfig,
  DatabuddyConnectorConfig,
  DealhubConnectorConfig,
  DocumentSetConnector,
  EventSourceCapacity,
  EventSourceField,
  EventsConnectorConfig,
  FoundryDocument,
  FoundryDocumentSet,
  GitHubConnectorConfig,
  GoogleWorkspaceConnectorConfig,
  Microsoft365ConnectorConfig,
  MetaAdsConnectorConfig,
  TripleWhaleConnectorConfig,
  MongoDBConnectorConfig,
  NotionConnectorConfig,
  GranolaConnectorConfig,
  KlaviyoConnectorConfig,
  ListFoundryEventBatchesResponse,
  PostHogConnectorConfig,
  RedshiftConnectorConfig,
  S3ConnectorConfig,
  S3ConnectorSetup,
  ConnectorSlackStatus,
  SlackConnectorConfig,
  SlackConnectorSetup,
  SnowflakeConnectorConfig,
  OracleConnectorConfig,
  SapHanaConnectorConfig,
  BigQueryConnectorConfig,
  SyncedTable,
  SalesforceConnectorConfig,
  SevdeskConnectorConfig,
  PowerBIConnectorConfig,
  ShopifyConnectorConfig,
  ClayConnectorConfig,
} from "../../../shared/wfe";
import type { Status } from "../../kit";
import {
  formatCompact,
  formatNumber,
  formatRelative,
  plural,
} from "../../kit/util";
import { isRecord } from "../../../shared/json";

// The Data area's logic, kept apart from its components so it is tested on
// its own: connector kinds, the Connectors pages' catalog and categories,
// the trees of connectors and of the documents' sets, the credential
// forms and the configs they send, sync states, API sources' states,
// capacity, text fields and documents, how synced tables link to each
// other, and S3's policies, sizes and previews.

/** The WFE's connector kinds, in its catalog's order: API sources last. */
export const KINDS: readonly ConnectorKindName[] = [
  "stripe",
  "workos",
  "posthog",
  "github",
  "linear",
  "calcom",
  "granola",
  "slack",
  "notion",
  "google",
  "databuddy",
  "attio",
  "postgres",
  "mysql",
  "s3",
  "sqlserver",
  "snowflake",
  "bigquery",
  "clickhouse",
  "mongodb",
  "oracle",
  "redshift",
  "databricks",
  "sap_hana",
  "salesforce",
  "atlassian",
  "microsoft365",
  "powerbi",
  "hubspot",
  "convex",
  "shopify",
  "klaviyo",
  "meta_ads",
  "google_ads",
  "microsoft_ads",
  "amazon_seller",
  "triple_whale",
  "paypal",
  "mollie",
  "sevdesk",
  "dealhub",
  "apollo",
  "rest",
  "ebay",
  "clay",
  "events",
  "sharepoint_server",
];
/**
 * A kind connected through a credential form (connection-form.tsx): every
 * kind but the event sources (`isEventSource`: events, an API source, and
 * clay, a Clay source) and sharepoint_server, whose gateway pushes: none
 * has a credential.
 */
export type CredentialKind = ConnectionForm["kind"];
export const isKnownKind = (kind: string): kind is ConnectorKindName =>
  (KINDS as readonly string[]).includes(kind);
/**
 * The label of the database form's Encryption option that turns TLS off:
 * SQL Server still encrypts its login, and Oracle never sends the password
 * (O5LOGON), so their options say so. The form, the connection page and
 * `tlsHint` all name it from here.
 *
 * ```ts
 * noTlsLabel("postgres"); // "No TLS"
 * noTlsLabel("sqlserver"); // "No TLS but the login’s, unverified"
 * noTlsLabel("oracle"); // "No TLS (the password stays encrypted)"
 * noTlsLabel("clickhouse"); // "No TLS (port 8123)"
 * ```
 */
export const noTlsLabel = (
  kind: DatabaseKind | "oracle" | "sap_hana" | "clickhouse",
): string =>
  kind === "sqlserver"
    ? "No TLS but the login’s, unverified"
    : kind === "oracle"
      ? "No TLS (the password stays encrypted)"
      : kind === "clickhouse"
        ? "No TLS (port 8123)"
        : "No TLS";
/**
 * What to try when a database's test fails TLS verification: the backend's
 * words name the CA and server name, but not that a database with no
 * certificate (a self-hosted or sample one) connects with TLS off
 * (`noTlsLabel`), which sits under Connection options. Undefined for any
 * other failure.
 *
 * ```ts
 * tlsHint("TLS verification failed; check the CA certificate and server name, then test again", "postgres");
 * // "If the database has no certificate Helix can verify, paste its CA certificate, or choose No TLS, both under Connection options › Encryption."
 * tlsHint("TLS verification failed; …", "sqlserver");
 * // "… or choose No TLS but the login’s, unverified, both under Connection options › Encryption."
 * tlsHint("authentication failed; …", "postgres"); // undefined
 * ```
 */
export const tlsHint = (
  message: string,
  kind: DatabaseKind | "oracle" | "sap_hana" | "clickhouse",
): string | undefined =>
  /^TLS verification failed/i.test(message)
    ? `If the database has no certificate Helix can verify, paste its CA certificate, or choose ${noTlsLabel(kind)}, both under Connection options › Encryption.`
    : undefined;

/**
 * An event source: a source people push pieces of data to, which keeps them
 * in one table, `events`. An API source (kind events) takes them from
 * people and their agents, a Clay source (kind clay) from a Clay table's
 * HTTP API column; both share the same send tokens, sends, syncs and Pieces
 * set (the backend's model.TakesPieces). It has no credential, test or
 * schedule: it syncs when pieces arrive.
 *
 * @example
 * isEventSource("events"); // true
 * isEventSource("clay"); // true
 * isEventSource("stripe"); // false
 */
export const isEventSource = (kind: string): kind is "events" | "clay" =>
  kind === "events" || kind === "clay";
/**
 * A SharePoint Server connection (kind sharepoint_server): the customer's
 * Helix Gateway pushes its document libraries through the foundry-events
 * door with the connection's send tokens (plans/SHAREPOINT_SERVER_PUSH.md).
 * It has no credential or test, and syncs when documents arrive.
 */
export const isGatewaySource = (kind: string): kind is "sharepoint_server" =>
  kind === "sharepoint_server";
/**
 * A SharePoint Server connection's settings: what its documents are.
 *
 * ```ts
 * sharepointConfig({ id: "c", kind: "sharepoint_server", config: { sharepointServer: { description: "Finance" } } });
 * // { description: "Finance" }
 * ```
 */
export const sharepointConfig = (c: Connector) =>
  (c.config && "sharepointServer" in c.config && c.config.sharepointServer) ||
  {};
/**
 * What a Helix Gateway is told to push to a connection, as the gateway reads
 * it: `config` is the `foundry` key of its config.json (the door's origin
 * and the connection), `secrets` the line of its secrets.env its send
 * token goes in, and `host` the door's host, which the gateway's network
 * must let it reach (empty without a door).
 *
 * ```ts
 * gatewaySettings("https://ingest.helix-db.com/", "conn_1");
 * // {
 * //   config: '{\n  "foundry": {\n    "url": "https://ingest.helix-db.com",\n    "connection": "conn_1"\n  }\n}',
 * //   secrets: "SP_MCP_FOUNDRY_TOKEN=<API key>",
 * //   host: "ingest.helix-db.com",
 * // }
 * ```
 */
export const gatewaySettings = (url: string, connectorId: string) => ({
  config: JSON.stringify(
    { foundry: { url: url.replace(/\/+$/, ""), connection: connectorId } },
    null,
    2,
  ),
  secrets: "SP_MCP_FOUNDRY_TOKEN=<API key>",
  host: url.replace(/^[a-z]+:\/\//i, "").replace(/[/?#].*$/, ""),
});
/** The kinds that share the database form and config (host, port, password). */
export type DatabaseKind = "postgres" | "mysql" | "sqlserver";
export const isDatabase = (kind: string): kind is DatabaseKind =>
  kind === "postgres" || kind === "mysql" || kind === "sqlserver";
/** A database's default port and schema (none: the database is the scope). */
export const DATABASE_DEFAULTS: Record<
  DatabaseKind,
  { port: string; schema?: string }
> = {
  postgres: { port: "5432", schema: "public" },
  mysql: { port: "3306" },
  sqlserver: { port: "1433", schema: "dbo" },
};
/**
 * A hosted PostgreSQL or MySQL service the picker offers a card for: no kind
 * of its own, but the postgres or mysql form preset for it, with its own
 * guide. Which one a connection is comes from its host (detectProvider), else
 * from the card it was opened from.
 */
export type DatabaseProvider =
  | "supabase"
  | "neon"
  | "rds"
  | "cloudsql"
  | "azure"
  | "planetscale";

type ProviderPlaceholders = Partial<
  Record<"host" | "database" | "user", string>
>;

/**
 * One engine a hosted database's card offers: the kind its connection is
 * (`kind`), its label in the form's Engine choice, and its placeholders where
 * they differ from the provider's. A provider without `engines` offers its
 * kinds as themselves.
 */
export type ProviderEngine = {
  value: string;
  kind: "postgres" | "mysql";
  label: string;
  placeholders?: ProviderPlaceholders;
};
export const DATABASE_PROVIDERS: Record<
  DatabaseProvider,
  {
    title: string;
    // What a connection's suggested name says of it.
    name: string;
    // What its catalog entry says it reads.
    description: string;
    // The engines it runs, the first its card opens with.
    kinds: readonly ("postgres" | "mysql")[];
    // The form's placeholders, where they differ from a plain database's.
    placeholders: ProviderPlaceholders;
    // Engines of the same kind told apart (PlanetScale's Postgres and Neki).
    engines?: readonly ProviderEngine[];
  }
> = {
  supabase: {
    name: "Supabase",
    title: "Supabase",
    description: "Tables from a Supabase project’s Postgres",
    kinds: ["postgres"],
    placeholders: {
      host: "aws-0-us-east-1.pooler.supabase.com",
      database: "postgres",
      user: "foundry_readonly.abcdefghijklmnopqrst",
    },
  },
  neon: {
    name: "Neon",
    title: "Neon",
    description: "Tables from a Neon branch",
    kinds: ["postgres"],
    placeholders: {
      host: "ep-cool-darkness-123456.us-east-2.aws.neon.tech",
      database: "neondb",
    },
  },
  rds: {
    name: "Amazon RDS",
    title: "Amazon RDS and Aurora",
    description: "Tables from RDS or Aurora, PostgreSQL or MySQL",
    kinds: ["postgres", "mysql"],
    placeholders: {
      host: "app.c7tj4example.us-east-1.rds.amazonaws.com",
    },
  },
  cloudsql: {
    name: "Cloud SQL",
    title: "Google Cloud SQL",
    description: "Tables from Cloud SQL, PostgreSQL or MySQL",
    kinds: ["postgres", "mysql"],
    placeholders: { host: "The instance’s public IP address" },
  },
  azure: {
    name: "Azure",
    title: "Azure Database",
    description: "Tables from an Azure PostgreSQL or MySQL flexible server",
    kinds: ["postgres", "mysql"],
    placeholders: { host: "app.postgres.database.azure.com" },
  },
  // Postgres and Neki (its sharded Postgres, in preview) connect as
  // PostgreSQL, Vitess as MySQL (whose change data capture follows
  // PlanetScale's VStream).
  planetscale: {
    name: "PlanetScale",
    title: "PlanetScale",
    description: "Tables from PlanetScale Postgres, Neki or MySQL (Vitess)",
    kinds: ["postgres", "mysql"],
    placeholders: {},
    engines: [
      {
        value: "postgres",
        kind: "postgres",
        label: "Postgres",
        placeholders: {
          host: "abcdefghij-useast1-1.horizon.psdb.cloud",
          user: "foundry.abcdefghijkl",
        },
      },
      {
        value: "neki",
        kind: "postgres",
        label: "Neki",
        placeholders: { database: "postgres" },
      },
      {
        value: "mysql",
        kind: "mysql",
        label: "MySQL (Vitess)",
        placeholders: { host: "aws.connect.psdb.cloud" },
      },
    ],
  },
};

/**
 * The engines `provider`'s card offers, in order: its own `engines`, else
 * each of its kinds by its name.
 *
 * ```ts
 * providerEngines("rds").map((e) => e.label); // ["PostgreSQL", "MySQL"]
 * providerEngines("planetscale").map((e) => e.value); // ["postgres", "neki", "mysql"]
 * ```
 */
export const providerEngines = (
  provider: DatabaseProvider,
): readonly ProviderEngine[] =>
  DATABASE_PROVIDERS[provider].engines ??
  DATABASE_PROVIDERS[provider].kinds.map((kind) => ({
    value: kind,
    kind,
    label: kind === "postgres" ? "PostgreSQL" : "MySQL",
  }));

/**
 * The placeholders of `provider`'s form, its `engine`'s over its own.
 *
 * ```ts
 * providerPlaceholders("planetscale", "neki").database; // "postgres"
 * ```
 */
export const providerPlaceholders = (
  provider: DatabaseProvider,
  engine?: string,
): ProviderPlaceholders => ({
  ...DATABASE_PROVIDERS[provider].placeholders,
  ...DATABASE_PROVIDERS[provider].engines?.find((e) => e.value === engine)
    ?.placeholders,
});
export const isDatabaseProvider = (v: string): v is DatabaseProvider =>
  Object.hasOwn(DATABASE_PROVIDERS, v);

/**
 * The hosted service a database host belongs to, by the names each gives its
 * hosts; undefined for any other host, an IP address among them (a Cloud SQL
 * instance's public IP says nothing).
 *
 * ```ts
 * detectProvider("aws-0-eu-west-2.pooler.supabase.com"); // "supabase"
 * detectProvider("ep-x-123.us-east-2.aws.neon.tech"); // "neon"
 * detectProvider("db.example.com"); // undefined
 * ```
 */
export function detectProvider(host: string): DatabaseProvider | undefined {
  const h = host.trim().toLowerCase().replace(/\.$/, "");
  if (/\.supabase\.(co|com)$/.test(h)) return "supabase";
  if (/\.neon\.tech$/.test(h)) return "neon";
  if (/\.rds\.amazonaws\.com(\.cn)?$/.test(h)) return "rds";
  if (/\.sql\.goog$/.test(h)) return "cloudsql";
  if (/\.psdb\.cloud$/.test(h)) return "planetscale";
  if (
    /\.(postgres|mysql)\.database\.(azure\.com|usgovcloudapi\.net|chinacloudapi\.cn)$/.test(
      h,
    )
  )
    return "azure";
  return undefined;
}

/**
 * The hosted service a PostgreSQL or MySQL connection reads, by its host (a
 * Cloud SQL instance reached by IP is none).
 *
 * ```ts
 * connectorProvider({ id: "c", kind: "postgres", config: { postgres: { host: "ep-x.us-east-2.aws.neon.tech" } } });
 * // "neon"
 * ```
 */
export function connectorProvider(
  c: Pick<Connector, "kind" | "config">,
): DatabaseProvider | undefined {
  const host =
    c.config && "postgres" in c.config
      ? c.config.postgres.host
      : c.config && "mysql" in c.config
        ? c.config.mysql.host
        : undefined;
  const provider = host ? detectProvider(host) : undefined;
  return provider &&
    (DATABASE_PROVIDERS[provider].kinds as readonly string[]).includes(c.kind)
    ? provider
    : undefined;
}

/**
 * The URL of the RDS CA bundle for an RDS or Aurora host's region (GovCloud's
 * from its own trust store), else the global bundle that holds every
 * commercial region's.
 *
 * ```ts
 * rdsBundleUrl("app.c7tj4example.eu-west-2.rds.amazonaws.com");
 * // "https://truststore.pki.rds.amazonaws.com/eu-west-2/eu-west-2-bundle.pem"
 * ```
 */
export function rdsBundleUrl(host: string): string {
  const region = /\.([a-z]{2}(?:-gov)?-[a-z]+-\d+)\.rds\.amazonaws\.com$/.exec(
    host.trim().toLowerCase(),
  )?.[1];
  if (!region)
    return "https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem";
  const store = region.includes("-gov-")
    ? "truststore.pki.us-gov-west-1.rds.amazonaws.com"
    : "truststore.pki.rds.amazonaws.com";
  return `https://${store}/${region}/${region}-bundle.pem`;
}

/**
 * What a database form's host says about it: a provider's quirks that its
 * test would only report as a failed connection, as sentences to show under
 * the fields. `provider` is the guide shown (the host's, else the card's).
 *
 * ```ts
 * providerHints(
 *   { ...emptyForm("postgres"), host: "aws-0-us-east-1.pooler.supabase.com", port: "6543" },
 *   "supabase",
 * );
 * // ["Port 6543 is Supabase’s transaction pooler, …"]
 * ```
 */
export function providerHints(
  f: ConnectionForm,
  provider: DatabaseProvider | undefined,
): string[] {
  const form =
    f.kind === "postgres" || f.kind === "mysql" || f.kind === "sqlserver"
      ? f
      : undefined;
  if (!provider || !form) return [];
  const host = form.host.trim().toLowerCase(),
    user = form.user.trim(),
    { title, kinds } = DATABASE_PROVIDERS[provider],
    hints: string[] = [];
  const engine = (kind: DatabaseKind) =>
    kind === "postgres" ? "PostgreSQL" : "MySQL";
  // A host whose name says its engine (Azure's), or a provider of one engine.
  const azureEngine = /\.(postgres|mysql)\.database\./.exec(host)?.[1],
    wants =
      provider === "azure" && azureEngine
        ? azureEngine === "postgres"
          ? "postgres"
          : "mysql"
        : kinds.length === 1
          ? kinds[0]
          : undefined;
  if (wants && wants !== form.kind) {
    hints.push(
      `This is ${provider === "azure" ? `an Azure Database for ${engine(wants)} server` : `${title}, which runs ${engine(wants)}`}: connect it as ${engine(wants)}.`,
    );
    return hints;
  }
  if (provider === "supabase") {
    const direct = /^db\.([a-z0-9]+)\.supabase\.co$/.exec(host)?.[1],
      pooler = host.endsWith(".pooler.supabase.com");
    if (direct)
      hints.push(
        "Supabase’s direct host answers over IPv6 only, unless the project has the IPv4 add-on. If the test can’t connect, use the Session pooler’s host from Supabase’s Connect dialog, on port 5432.",
      );
    if (direct && user.endsWith(`.${direct}`))
      hints.push(
        `The direct host takes the role alone: ${user.slice(0, -direct.length - 1)}, without .${direct}.`,
      );
    if (pooler && form.port.trim() === "6543")
      hints.push(
        "Port 6543 is Supabase’s transaction pooler, which doesn’t keep the prepared statements a sync reads with: use port 5432, the session pooler.",
      );
    if (pooler && user && !user.includes("."))
      hints.push(
        `On Supabase’s pooler the username is the role, a dot and the project ref: ${user}.<project-ref>. Without it the pooler answers “Tenant or user not found”.`,
      );
  }
  if (provider === "planetscale") {
    if (form.kind === "mysql" && host.endsWith(".horizon.psdb.cloud"))
      hints.push(
        "This is a PlanetScale Postgres host: choose Postgres as the engine.",
      );
    if (form.kind === "postgres" && form.port.trim() === "6432")
      hints.push(
        "Port 6432 is PlanetScale’s PgBouncer, in transaction mode, which doesn’t keep the prepared statements a sync reads with: use port 5432.",
      );
  }
  if (provider === "neon" && /^ep-[^.]+-pooler\./.test(host))
    hints.push(
      "This is Neon’s pooled host. A sync reads each table in one long transaction, which Neon advises a direct connection for: remove -pooler from the host.",
    );
  if (
    provider === "cloudsql" &&
    form.tls === "verify" &&
    /^\d{1,3}(\.\d{1,3}){3}$/.test(host)
  )
    hints.push(
      "Cloud SQL’s certificates name the instance, not its IP address, so Helix can’t verify one reached by IP: see the guide’s Encryption step.",
    );
  // Once a host is typed: before, the guide says it.
  if (host && form.tls === "verify" && !form.ca.trim()) {
    if (provider === "supabase")
      hints.push(
        "Supabase signs its certificates with its own CA: paste it under Connection options › CA certificate (Database Settings › SSL Configuration › Download certificate).",
      );
    if (provider === "rds" && !/\.proxy-[^.]+\./.test(host))
      hints.push(
        "RDS signs its certificates with Amazon’s RDS CA: paste the region’s bundle under Connection options › CA certificate.",
      );
  }
  return hints;
}

const TABLE_CHOICE_KINDS = [
  "s3",
  "notion",
  "snowflake",
  "oracle",
  "redshift",
  "databricks",
  "sap_hana",
  "bigquery",
  "clickhouse",
  "mongodb",
  "convex",
  "powerbi",
  "sevdesk",
] as const;
/**
 * Kinds whose test lists tables to choose from: the databases, S3, the
 * warehouses, MongoDB's collections, Convex's tables, Power BI's semantic
 * models, Notion's databases and sevdesk's lists.
 */
export const hasTableChoice = (
  kind: string,
): kind is DatabaseKind | (typeof TABLE_CHOICE_KINDS)[number] =>
  isDatabase(kind) || (TABLE_CHOICE_KINDS as readonly string[]).includes(kind);
/**
 * Kinds whose connections may leave tables out (ConnectorConfig.excludedTables):
 * every kind Helix reads whose settings don't choose tables. An API or Clay
 * source and a SharePoint Server connection are sent their rows; Slack through
 * Helix's app reads every table (the form leaves it out).
 *
 * @example
 * canLeaveTablesOut("klaviyo"); // true
 * canLeaveTablesOut("postgres"); // false: it chooses its tables
 * canLeaveTablesOut("events"); // false
 * canLeaveTablesOut("clay"); // false
 * canLeaveTablesOut("apollo"); // true
 */
export const canLeaveTablesOut = (kind: string) =>
  isKnownKind(kind) &&
  !hasTableChoice(kind) &&
  !isEventSource(kind) &&
  kind !== "sharepoint_server" &&
  kind !== "rest";

/**
 * The tables a connection leaves out, sorted.
 *
 * @example
 * leftOutTables({ klaviyo: {}, excludedTables: { tables: ["profiles", "list_members"] } }); // ["list_members", "profiles"]
 * leftOutTables(undefined); // []
 */
export const leftOutTables = (config: ConnectorConfig | null | undefined) =>
  [...(config?.excludedTables?.tables || [])].sort();

/**
 * The tables to tick or leave out, sorted and each once: a test's (`tested`),
 * else, before one, those the connection's syncs hold; with those it leaves
 * out already either way, which a test may no longer list.
 *
 * @example
 * exclusionChoices(["orders", "customers"], ["orders"], ["profiles"]); // ["customers", "orders", "profiles"]
 * exclusionChoices(null, ["orders"], ["profiles"]); // ["orders", "profiles"]
 */
export function exclusionChoices(
  tested: readonly string[] | null,
  synced: readonly string[],
  leftOut: readonly string[],
): string[] {
  return [...new Set([...(tested ?? synced), ...leftOut])].sort();
}

/**
 * Why tables left out can't be saved, as the WFE refuses them: every table
 * the test lists left out; "" when they can.
 *
 * @example
 * exclusionProblem(["orders", "profiles"], new Set(["orders", "profiles"])); // "Keep at least one table syncing."
 * exclusionProblem(["orders", "profiles"], new Set(["profiles"])); // ""
 * exclusionProblem([], new Set()); // ""
 */
export function exclusionProblem(
  tested: readonly string[],
  leftOut: ReadonlySet<string>,
): string {
  return tested.length && tested.every((t) => leftOut.has(t))
    ? "Keep at least one table syncing."
    : "";
}

/**
 * config with the tables it leaves out, sorted: set even when empty, so an
 * edit that ticks every table again syncs them all.
 *
 * @example
 * withLeftOut({ klaviyo: {} }, new Set(["profiles"])); // { klaviyo: {}, excludedTables: { tables: ["profiles"] } }
 */
export function withLeftOut<C extends ConnectorConfig>(
  config: C,
  leftOut: ReadonlySet<string>,
): C {
  return { ...config, excludedTables: { tables: [...leftOut].sort() } };
}

/**
 * sevdesk's tables, in sevdesk.go's sevdeskTables order. They never change,
 * so the form offers them before a test, which then asks sevdesk for the
 * chosen lists alone.
 */
export const SEVDESK_TABLES = [
  "contacts",
  "contact_addresses",
  "communication_ways",
  "communication_way_keys",
  "accounting_contacts",
  "contact_custom_field_settings",
  "contact_custom_fields",
  "categories",
  "invoices",
  "invoice_positions",
  "credit_notes",
  "credit_note_positions",
  "orders",
  "order_positions",
  "vouchers",
  "voucher_positions",
  "documents",
  "check_accounts",
  "check_account_balances",
  "check_account_transactions",
  "transaction_bookings",
  "private_transaction_rules",
  "accounts",
  "datev_accounts",
  "accounting_types",
  "tax_rules",
  "parts",
  "tags",
  "tag_relations",
  "tenant",
] as const;
/**
 * The tables a kind's form offers before a test: sevdesk's, which are
 * fixed; none for a kind whose test finds its tables.
 */
export const fixedTables = (kind: string): readonly string[] | undefined =>
  kind === "sevdesk" ? SEVDESK_TABLES : undefined;
/**
 * The tables a test sends: a kind with fixed tables tests the chosen ones
 * alone (every one: [], none: "none", which isn't tested); any other kind
 * tests every table, to list them.
 */
export function testTables(
  kind: string,
  chosen: ReadonlySet<string>,
): string[] | "none" {
  const fixed = fixedTables(kind);
  return fixed ? tableSelection([...fixed], chosen) : [];
}
/**
 * A Notion form's tables and pages, as its config sends them: the pages
 * always, so an edit says what it chose rather than keeping the stored
 * choice.
 */
function notionChoice(
  form: Extract<ConnectionForm, { kind: "notion" }>,
  tables: string[],
): NotionConnectorConfig {
  return {
    ...(tables.length ? { tables } : {}),
    pages: form.rowsOnly
      ? "NOTION_PAGES_DATABASE_ROWS"
      : "NOTION_PAGES_UNSPECIFIED",
  };
}

/**
 * Why a Notion choice can't be saved under Database rows only, as the
 * WFE refuses it: the chosen tables (empty is every table) must hold the
 * pages table and a database's; "" when it can.
 *
 * @example
 * notionRowsProblem(true, ["accounts"]); // "Database rows only keeps the pages table: choose it too."
 * notionRowsProblem(true, ["users", "pages"]); // "Database rows only keeps the rows of the chosen databases: choose a database’s table too."
 * notionRowsProblem(true, []); // ""
 * notionRowsProblem(false, ["accounts"]); // ""
 */
export function notionRowsProblem(
  rowsOnly: boolean,
  tables: readonly string[],
): string {
  if (!rowsOnly || !tables.length) return "";
  if (!tables.includes("pages"))
    return "Database rows only keeps the pages table: choose it too.";
  if (!tables.some((t) => t !== "users" && t !== "pages"))
    return "Database rows only keeps the rows of the chosen databases: choose a database’s table too.";
  return "";
}

/** Oracle's listener port unless the form names another. */
export const ORACLE_PORT = "1521";
/** SAP HANA Cloud's SQL port, the SAP HANA form's default. */
export const SAP_HANA_PORT = "443";
/**
 * An SAP HANA Cloud instance's SQL endpoint, which takes TLS only: the WFE
 * refuses No TLS for it.
 *
 * @example
 * isHanaCloudHost("abc.hana.prod-eu10.hanacloud.ondemand.com:443"); // true
 */
export const isHanaCloudHost = (host: string) =>
  /\.hanacloud\.ondemand\.com(:\d+)?$/i.test(host.trim());

// ---------------------------------------------------------------- Syncs

export const isLiveSync = (s?: ConnectorSync | null) =>
  s?.status === "CONNECTOR_SYNC_STATUS_QUEUED" ||
  s?.status === "CONNECTOR_SYNC_STATUS_RUNNING";

/**
 * A connection's live syncs, newest first, each once: its last sync (the
 * polled copy, which is newer) and those of its history. Cancel sync stops
 * them in this order, so a follow-up waiting behind the running sync goes
 * first and stopping the running one queues nothing next.
 *
 * @example
 * liveSyncs(running, [followUp, running, done]); // [followUp, running]
 */
export const liveSyncs = (
  current: ConnectorSync | null | undefined,
  history: ConnectorSync[],
): ConnectorSync[] =>
  [...(current ? [current] : []), ...history]
    .filter((s, i, all) => all.findIndex((x) => x.id === s.id) === i)
    .filter(isLiveSync)
    .sort((a, b) => (b.createdAt || "").localeCompare(a.createdAt || ""));

/**
 * How long a finished sync ran, from when it started (else was queued) to
 * when it finished; "—" while either is unknown.
 *
 * @example
 * syncDuration({ id: "s", startedAt: "2026-12-01T10:00:00Z", finishedAt: "2026-12-01T10:02:05Z" }); // "2m 5s"
 * syncDuration({ id: "s", startedAt: "2026-12-01T10:00:00Z" }); // "—"
 */
export function syncDuration(
  s: Pick<ConnectorSync, "startedAt" | "createdAt" | "finishedAt">,
) {
  const from = Date.parse(s.startedAt || s.createdAt || ""),
    to = Date.parse(s.finishedAt || "");
  if (Number.isNaN(from) || Number.isNaN(to)) return "—";
  const secs = Math.max(0, Math.round((to - from) / 1000));
  return secs < 60
    ? `${secs}s`
    : secs < 3600
      ? `${Math.floor(secs / 60)}m ${secs % 60}s`
      : `${Math.floor(secs / 3600)}h ${Math.floor((secs % 3600) / 60)}m`;
}

/**
 * What a running sync has read lately, since one reading millions of rows
 * can run for hours and look no different from a stuck one: when its
 * attempt last read rows (written at most every 30 seconds while it
 * reads), or that it has read none yet; "" for a sync that isn't running.
 *
 * @example
 * syncProgress({ id: "s", status: "CONNECTOR_SYNC_STATUS_RUNNING", lastProgressAt: "2026-12-01T10:00:00Z" }, Date.parse("2026-12-01T10:02:00Z")); // "Last progress 2m ago"
 * syncProgress({ id: "s", status: "CONNECTOR_SYNC_STATUS_RUNNING" }); // "No rows read yet"
 * syncProgress({ id: "s", status: "CONNECTOR_SYNC_STATUS_SUCCEEDED" }); // ""
 */
export function syncProgress(
  s: Pick<
    ConnectorSync,
    | "status"
    | "lastProgressAt"
    | "tablesTotal"
    | "tablesDone"
    | "currentTable"
    | "rowsRead"
    | "waitingOnReport"
  >,
  now = Date.now(),
) {
  if (s.status !== "CONNECTOR_SYNC_STATUS_RUNNING") return "";
  const ago = s.lastProgressAt ? formatRelative(s.lastProgressAt, now) : "";
  return [
    s.tablesTotal ? `${s.tablesDone || 0} of ${s.tablesTotal} tables done` : "",
    s.currentTable ? `reading ${s.currentTable}` : "",
    Number(s.rowsRead) ? `${formatNumber(s.rowsRead!)} rows read` : "",
    s.waitingOnReport ? "waiting for a report" : "",
    ago ? `Last progress ${ago}` : "No rows read yet",
  ]
    .filter(Boolean)
    .join(" · ");
}

/**
 * What Cancel sync does, said in its confirm: a cancelled sync ends as a
 * failed one does, nothing rolled back (the backend's CancelConnectorSync).
 */
export const CANCEL_SYNC_TEXT =
  "It stops now. Tables it has already read keep their new data, as after a failed sync; the rest keep what they had.";

/** What a cancelled sync that ran kept, in its details and its row. */
export const CANCELLED_SYNC_NOTE = "Tables it finished keep their new data";

/** What a sync cancelled while queued, before any attempt ran, kept. */
export const CANCELLED_UNRUN_NOTE = "Cancelled before it ran; no table changed";

/**
 * What a sync kept, said once it was cancelled: tables an attempt of it
 * finished keep their new data, unless none started (`startedAt` is its
 * first attempt's, kept across retries); undefined for any other sync.
 *
 * @example
 * cancelledNote({ id: "s", status: "CONNECTOR_SYNC_STATUS_CANCELLED" }); // "Cancelled before it ran; no table changed"
 * cancelledNote({ id: "s", status: "CONNECTOR_SYNC_STATUS_FAILED" }); // undefined
 */
export const cancelledNote = (
  s: Pick<ConnectorSync, "status" | "startedAt">,
) =>
  s.status !== "CONNECTOR_SYNC_STATUS_CANCELLED"
    ? undefined
    : s.startedAt
      ? CANCELLED_SYNC_NOTE
      : CANCELLED_UNRUN_NOTE;

/**
 * A sync's Recent syncs details: a cancelled one says what it kept (an
 * earlier attempt's error is in its details; one that never ran only
 * that), a failed or waiting one why its last attempt failed, any other
 * how long it took, its attempts and whether its source left periods unread
 * (its details list them); "—" for none.
 *
 * @example
 * syncSummary({ id: "s", status: "CONNECTOR_SYNC_STATUS_CANCELLED", startedAt: "2026-12-01T10:00:00Z" }); // "Tables it finished keep their new data"
 * syncSummary({ id: "s", error: "bad key" }); // "bad key"
 * syncSummary({ id: "s", status: "CONNECTOR_SYNC_STATUS_SUCCEEDED", error: "orders: …" }); // "Some periods not read"
 */
export function syncSummary(s: ConnectorSync) {
  const cancelled = cancelledNote(s),
    succeeded = s.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED";
  if (s.error && !cancelled && !succeeded) return s.error;
  if (cancelled === CANCELLED_UNRUN_NOTE) return cancelled;
  return (
    [
      cancelled,
      s.finishedAt && `Took ${syncDuration(s)}`,
      (s.attempts || 0) > 1 && `${s.attempts} attempts`,
      succeeded && s.error && "Some periods not read",
    ]
      .filter(Boolean)
      .join(" · ") || "—"
  );
}

/**
 * A sync as a status badge. A queued sync that has already run and waits
 * for its next attempt is retrying; a connector with no sync is not synced.
 *
 * @example
 * syncBadge(null); // { status: "draft", label: "Not synced" }
 */
export function syncBadge(
  s: ConnectorSync | null | undefined,
  now = Date.now(),
): { status: Status; label: string } {
  switch (s?.status) {
    case "CONNECTOR_SYNC_STATUS_QUEUED":
      return (s.attempts || 0) > 0 && Date.parse(s.nextAttemptAt || "") > now
        ? { status: "queued", label: "Retrying" }
        : { status: "queued", label: "Queued" };
    case "CONNECTOR_SYNC_STATUS_RUNNING":
      return { status: "running", label: "Syncing" };
    case "CONNECTOR_SYNC_STATUS_SUCCEEDED":
      return { status: "succeeded", label: "Synced" };
    case "CONNECTOR_SYNC_STATUS_FAILED":
      return { status: "failed", label: "Failed" };
    case "CONNECTOR_SYNC_STATUS_CANCELLED":
      return { status: "canceled", label: "Cancelled" };
    default:
      return { status: "draft", label: "Not synced" };
  }
}

/**
 * Why a connector's automatic syncs are paused (its schedule's
 * `pausedReason`: a failure that comes back until someone changes the
 * connection), or "" while they run or a sync of it is live, which may
 * clear it.
 *
 * @example
 * pausedReason({ schedule: { pausedReason: "GitHub rejected this token" } }); // "GitHub rejected this token"
 */
export const pausedReason = (c: Pick<Connector, "schedule" | "lastSync">) =>
  isLiveSync(c.lastSync) ? "" : c.schedule?.pausedReason || "";

/**
 * Whether a connector is manual only (its schedule's `everySeconds` "-1"):
 * nothing reads its source until someone presses Sync now, so nothing
 * Foundry does on its own (GitHub's install return included) syncs it.
 *
 * @example
 * manualOnly({ schedule: { everySeconds: "-1" } }); // true
 * manualOnly({ schedule: { everySeconds: "0" } }); // false
 */
export const manualOnly = (c: Pick<Connector, "schedule">) =>
  c.schedule?.everySeconds === "-1";

/**
 * A connector as a status badge: its newest sync's (syncBadge), unless its
 * account needs signing in again, which stops every sync until it is, or
 * its automatic syncs are paused until someone fixes it (pausedReason). A
 * Slack connection through Helix's Slack app (not switching to it) says
 * how it reads (slackBadge).
 *
 * @example
 * connectorBadge({ account: { state: "CONNECTOR_ACCOUNT_STATE_NEEDS_SIGN_IN" } });
 * // { status: "stale", label: "Needs signing in again" }
 */
export function connectorBadge(
  c: Pick<Connector, "lastSync" | "account" | "slackStatus" | "schedule">,
  now = Date.now(),
): { status: Status; label: string } {
  return c.account?.state === "CONNECTOR_ACCOUNT_STATE_NEEDS_SIGN_IN"
    ? { status: "stale", label: "Needs signing in again" }
    : readsThroughApp(c)
      ? slackBadge(c.slackStatus!, c.lastSync, now)
      : pausedReason(c)
        ? { status: "stale", label: "Paused" }
        : syncBadge(c.lastSync, now);
}

// ---------------------------------------------------------------- Slack through Helix's app

/**
 * What a Slack connection reads with: Helix's Slack app, through the
 * workspace's install of it ("app"), or the customer's own app's bot token
 * ("token").
 */
export type SlackCredential = "app" | "token";

/** The most days of history a Slack connection through Helix's app keeps. */
export const SLACK_APP_HISTORY_DAYS = 90;

// The storage notices an owner or admin accepts to bind a Slack connection
// to Helix's Slack app, by the version the WFE asks for
// (SlackConnectorSetup.noticeVersion; backend server/api/slack_connector.go
// slackFeedNotice): what Helix keeps, for how long, where, and when it is
// deleted. A new wording takes the next version, here and there.
const SLACK_NOTICES: Record<number, string> = {
  1:
    "Helix keeps a copy of the messages, thread replies and channel details of the channels Helix Foundry is in, public or private, " +
    "for the days of history chosen (at most 90), in this workspace’s Foundry storage on Helix Cloud, and reads them into its ontologies. " +
    "It never reads direct messages or channels shared with other organisations, and never trains AI models on them. " +
    "If Helix Foundry is removed from Slack, the copy stops updating and is deleted 7 days later; deleting the connection deletes it at once.",
};

/**
 * The storage notice of `version`, or null for one this build doesn't
 * know (a newer WFE's): it can't be shown, so it can't be accepted.
 *
 * @example
 * slackNotice(1)?.startsWith("Helix keeps a copy"); // true
 * slackNotice(2); // null
 */
export const slackNotice = (version?: number): string | null =>
  (version && SLACK_NOTICES[version]) || null;

/**
 * Whether a connector reads through Helix's Slack app now: a Slack
 * connection with a Slack status that isn't switching to it (which syncs by
 * its token until the flip). Such a connection is pushed: Slack sends its
 * messages, so it has no schedule and no Sync.
 *
 * @example
 * readsThroughApp({ slackStatus: { state: "SLACK_FEED_STATE_LIVE" } }); // true
 * readsThroughApp({ slackStatus: { switching: true } }); // false
 */
export const readsThroughApp = (c: Pick<Connector, "slackStatus">) =>
  !!c.slackStatus && !c.slackStatus.switching;

/**
 * What the app side of a Slack connection's form shows, from the kind's
 * setup: add the app (an owner or admin may: `canInstall`), add it again
 * for the permissions history needs (`scopes`) or because no Slack admin
 * or owner added it (`admin`), the connection that reads the Slack
 * workspace already (a Slack workspace is read by one), or its Slack
 * workspace, ready to bind. `connectorId` is the connection being edited,
 * which may read it.
 *
 * @example
 * slackAppStep({ canInstall: true }); // { kind: "install", canInstall: true }
 * slackAppStep({ install: { teamName: "Acme" }, installerAdmin: true }); // { kind: "ready", team: "Acme" }
 */
export function slackAppStep(
  setup: SlackConnectorSetup,
  connectorId?: string,
):
  | { kind: "install"; canInstall: boolean }
  | { kind: "reinstall"; why: "scopes" | "admin"; canInstall: boolean }
  | { kind: "in_use"; connectorId: string }
  | { kind: "ready"; team: string } {
  const canInstall = !!setup.canInstall,
    install = setup.install;
  if (!install) return { kind: "install", canInstall };
  if (install.missingScopes?.length)
    return { kind: "reinstall", why: "scopes", canInstall };
  if (!setup.installerAdmin)
    return { kind: "reinstall", why: "admin", canInstall };
  const other = setup.inUseByConnectorId;
  if (other && other !== connectorId)
    return { kind: "in_use", connectorId: other };
  return { kind: "ready", team: install.teamName || install.teamId || "Slack" };
}

/**
 * About how long a backfill has left, from its ETA in seconds (an int64
 * string): minutes under two hours, hours under two days, else days, each
 * rounded up; null when it can't tell ("0", unset, not a number).
 *
 * @example
 * slackEta("90"); // "about 2 minutes"
 * slackEta("216000"); // "about 3 days"
 * slackEta("0"); // null
 */
export function slackEta(seconds?: string): string | null {
  const s = Number(seconds || 0);
  if (!Number.isFinite(s) || s <= 0) return null;
  const minutes = Math.ceil(s / 60);
  return minutes < 120
    ? `about ${plural(minutes, "minute")}`
    : minutes < 48 * 60
      ? `about ${plural(Math.ceil(minutes / 60), "hour")}`
      : `about ${plural(Math.ceil(minutes / 1440), "day")}`;
}

/**
 * How a Slack connection through Helix's Slack app reads, in a line: why it
 * can't (permissions missing, the app removed, the workspace's Slack
 * changed), Slack's pause on its history reads, how far a switch from its
 * token has come, what its backfill has left, else Live. `timeZone` is for
 * tests; the viewer's zone otherwise.
 *
 * @example
 * slackStatusLine({ state: "SLACK_FEED_STATE_LIVE" }); // "Live"
 * slackStatusLine({ state: "SLACK_FEED_STATE_LIVE", backfill: { channels: 4, channelsDone: 1, etaSeconds: "7200" } });
 * // "Reading history: 1 of 4 channels, about 2 hours left"
 * slackStatusLine({ switching: true, backfill: { channels: 4, channelsDone: 3 } });
 * // "Switching from your token: 3 of 4 channels read"
 */
export function slackStatusLine(
  s: ConnectorSlackStatus,
  now = Date.now(),
  timeZone?: "UTC",
): string {
  switch (s.state) {
    case "SLACK_FEED_STATE_NEEDS_REINSTALL":
      return "Needs new Slack permissions";
    case "SLACK_FEED_STATE_INSTALL_GONE":
      return "Helix Foundry was removed from Slack";
    case "SLACK_FEED_STATE_TEAM_CHANGED":
      return "Reads a Slack workspace no longer connected";
  }
  const b = s.backfill,
    waiting = Date.parse(b?.waitingUntil || "");
  if (b && waiting > now)
    return `Waiting for Slack until ${new Date(waiting).toLocaleTimeString(
      undefined,
      { hour: "2-digit", minute: "2-digit", timeZone },
    )}`;
  if (!b) return s.switching ? "Switching from your token" : "Live";
  const read = `${b.channelsDone || 0} of ${plural(b.channels || 0, "channel")}`;
  if (s.switching) return `Switching from your token: ${read} read`;
  const eta = slackEta(b.etaSeconds);
  return `Reading history: ${read}${eta ? `, ${eta} left` : ""}`;
}

/**
 * A Slack connection through Helix's Slack app as a status badge: why it
 * can't read, else its newest sync's failure, else reading its history,
 * else live.
 *
 * @example
 * slackBadge({ state: "SLACK_FEED_STATE_LIVE" }, null); // { status: "healthy", label: "Live" }
 */
export function slackBadge(
  s: ConnectorSlackStatus,
  last: ConnectorSync | null | undefined,
  now = Date.now(),
): { status: Status; label: string } {
  switch (s.state) {
    case "SLACK_FEED_STATE_NEEDS_REINSTALL":
      return { status: "stale", label: "Needs new Slack permissions" };
    case "SLACK_FEED_STATE_INSTALL_GONE":
      return { status: "paused", label: "Removed from Slack" };
    case "SLACK_FEED_STATE_TEAM_CHANGED":
      return { status: "stale", label: "Slack workspace changed" };
  }
  if (last?.status === "CONNECTOR_SYNC_STATUS_FAILED")
    return syncBadge(last, now);
  return s.backfill
    ? { status: "syncing", label: "Reading history" }
    : { status: "healthy", label: "Live" };
}

/** When the connector's tables were last refreshed: its newest table snapshot. */
export function lastSyncedAt(c: Pick<Connector, "tables">): string | undefined {
  return (c.tables || [])
    .map((t) => t.syncedAt || "")
    .filter(Boolean)
    .sort()
    .at(-1);
}

export const rowTotal = (c: Connector) =>
  (c.tables || []).reduce((n, t) => n + Number(t.rowCount || 0), 0);

// ---------------------------------------------------------------- API sources

/**
 * An event source's settings as the WFE returns them (an API source's
 * `events` or a Clay source's `clay`): its description, text field, a Clay
 * source's key column, an API source's id field, and the fields its pieces
 * have carried, each with the JSON type it keeps. Empty for any other kind, or a config the WFE
 * left out.
 *
 * @example
 * eventsConfig({ id: "c", kind: "events", config: { events: { description: "Orders" } } });
 * // { description: "Orders" }
 * eventsConfig({ id: "c", kind: "clay", config: { clay: { keyColumn: "Domain" } } });
 * // { keyColumn: "Domain" }
 */
export const eventsConfig = (
  c: Connector,
): EventsConnectorConfig & ClayConnectorConfig =>
  (c.config &&
    (("events" in c.config && c.config.events) ||
      ("clay" in c.config && c.config.clay))) ||
  {};

/** An API source's one table, `events`, once a sync has written it. */
export const eventsTable = (c: Connector): SyncedTable | undefined =>
  c.tables?.find((t) => t.name === "events");

/**
 * Where an API source's pieces are, from its connector and its newest
 * sends (`event-batches`):
 * - `empty`: nothing was ever sent to it;
 * - `received`: pieces arrived, and none is in its table yet;
 * - `synced`: its table holds `rows` pieces (one per id), as of `syncedAt`,
 *   and `arriving` more wait for its next sync.
 */
export type EventSourceState =
  | { type: "empty" }
  | { type: "received"; pieces: number }
  | { type: "synced"; rows: number; syncedAt?: string; arriving: number };

/**
 * An API source's state. Its connector and its sends are read apart, so a
 * connector read before a sync ended may show no rows when no piece is
 * pending any more: the pieces sent count as received until it is read
 * again.
 *
 * @example
 * eventSourceState({ id: "c", kind: "events" }, { batches: [], pendingPieces: "0" });
 * // { type: "empty" }
 */
export function eventSourceState(
  c: Connector,
  sends: ListFoundryEventBatchesResponse,
): EventSourceState {
  const table = eventsTable(c),
    rows = Number(table?.rowCount || 0),
    pending = Number(sends.pendingPieces || 0);
  if (rows > 0)
    return {
      type: "synced",
      rows,
      ...(table?.syncedAt ? { syncedAt: table.syncedAt } : {}),
      arriving: pending,
    };
  const sent =
    pending || (sends.batches || []).reduce((n, b) => n + (b.pieces || 0), 0);
  return sent ? { type: "received", pieces: sent } : { type: "empty" };
}

/**
 * An API source's state in a line, the same wherever it shows.
 *
 * @example
 * eventSourceLine({ type: "received", pieces: 3 });
 * // "3 pieces received; its first sync is about a minute away"
 * eventSourceLine({ type: "synced", rows: 1200, syncedAt: "2026-10-23T10:00:00Z", arriving: 5 }, Date.parse("2026-10-23T10:05:00Z"));
 * // "1,200 pieces, synced 5m ago, 5 more arriving"
 */
export function eventSourceLine(s: EventSourceState, now = Date.now()) {
  switch (s.type) {
    case "empty":
      return "Waiting for its first records";
    case "received":
      return `${plural(s.pieces, "record")} received; its first sync is about a minute away`;
    case "synced":
      return [
        plural(s.rows, "record"),
        s.syncedAt && `synced ${formatRelative(s.syncedAt, now)}`,
        s.arriving > 0 && `${formatNumber(s.arriving)} more arriving`,
      ]
        .filter(Boolean)
        .join(", ");
  }
}

/**
 * Whether an API source waits for pieces to reach its table: its table has
 * no rows yet, or pieces were sent since its last sync. A page showing a
 * source that waits polls its sends and its connector, so its state moves on
 * without a reload. Before its sends are read, only its rows tell.
 *
 * @example
 * eventSourceWaiting({ id: "c", kind: "events" }); // true
 */
export const eventSourceWaiting = (
  c: Connector,
  sends?: ListFoundryEventBatchesResponse,
) =>
  Number(eventsTable(c)?.rowCount || 0) === 0 ||
  Number(sends?.pendingPieces || 0) > 0;

/** From this share of either cap a source's capacity shows as a warning. */
export const EVENT_CAPACITY_WARNING = 80;
const SIZE_UNITS = ["bytes", "KiB", "MiB", "GiB", "TiB"];

/**
 * How full an API source is against the caps every table has: `percent`,
 * the larger of its pieces' and its bytes' share of their cap in whole
 * percent rounded down (as the WFE's warning counts it), `warn` from 80%,
 * and a line saying both, its bytes in the unit of their cap. Undefined
 * without both caps.
 *
 * @example
 * eventCapacity({ rows: "240000", maxRows: "2000000", bytes: "268435456", maxBytes: "2147483648" });
 * // { percent: 12, warn: false, text: "12% full: 240,000 of 2,000,000 pieces, 0.3 of 2 GiB" }
 */
export function eventCapacity(
  c?: EventSourceCapacity | null,
): { percent: number; warn: boolean; text: string } | undefined {
  const rows = Number(c?.rows || 0),
    maxRows = Number(c?.maxRows || 0),
    bytes = Number(c?.bytes || 0),
    maxBytes = Number(c?.maxBytes || 0);
  if (!(maxRows > 0) || !(maxBytes > 0)) return undefined;
  const percent = Math.max(
    Math.floor((rows * 100) / maxRows),
    Math.floor((bytes * 100) / maxBytes),
  );
  const unit = Math.min(
      SIZE_UNITS.length - 1,
      Math.floor(Math.log2(maxBytes) / 10),
    ),
    size = (n: number) => String(Math.round((n / 1024 ** unit) * 10) / 10);
  return {
    percent,
    warn: percent >= EVENT_CAPACITY_WARNING,
    text: `${percent}% full: ${formatNumber(rows)} of ${formatNumber(maxRows)} records, ${size(bytes)} of ${size(maxBytes)} ${SIZE_UNITS[unit]}`,
  };
}

// ---------------------------------------------------------------- API sources' documents

/**
 * The most pieces an API source's set keeps as documents, and the most (µ$)
 * work no person started may spend extracting them in a UTC month:
 * foundry.events' max_extracted and max_system_usd_per_source_month, the
 * same on every plan. A set says its own (its connector's maxDocuments and
 * maxMonthSystemUsdMicros); these stand in before a source has one.
 */
export const EVENT_SET_DEFAULTS = {
  maxDocuments: 500,
  maxMonthUsdMicros: 5_000_000,
} as const;

/**
 * An API source's own set (stream `pieces`): its newest pieces as Markdown
 * documents, which its first sync with a text field makes. Clearing the
 * text field empties it; it stays.
 *
 * @example
 * piecesSet([{ id: "s", connector: { connectorId: "c", stream: "pieces" } }], "c")?.id; // "s"
 */
export const piecesSet = (
  sets: readonly FoundryDocumentSet[] | undefined,
  connectorId: string,
) =>
  sets?.find(
    (s) =>
      s.connector?.connectorId === connectorId &&
      s.connector.stream === "pieces",
  );

/**
 * The fields an API source's text field is chosen from: those its pieces
 * have carried as a string or only as null (no type is null so far), in the
 * WFE's order (byte order of name), with its text field first should its
 * fields not list it. Another name may be typed: textFieldProblem checks it.
 *
 * @example
 * textFieldChoices({ fields: [{ name: "amount", type: "number" }, { name: "reply", type: "string" }] });
 * // ["reply"]
 */
export function textFieldChoices(config: EventsConnectorConfig): string[] {
  const held = config.textField || "",
    names = (config.fields || [])
      .filter((f) => !f.type || f.type === "string" || f.type === "null")
      .map((f) => f.name);
  return held && !names.includes(held) ? [held, ...names] : names;
}

/** The columns every piece's row has beside its data's fields. */
const PIECE_COLUMNS = ["id", "received_at", "occurred_at"];
/** The longest name a piece's top-level field may have, in UTF-8 bytes. */
const MAX_FIELD_NAME_BYTES = 64;

/**
 * Why `name` can't be a field of a record, or undefined when it can,
 * checked as the WFE checks it (events.ValidFieldName): 1 to 64 bytes of
 * UTF-8, no control character or backtick, and not a column every record
 * has (id, received_at, occurred_at).
 *
 * @example
 * fieldNameProblem("a`b"); // "A field’s name has no backticks."
 */
export function fieldNameProblem(name: string): string | undefined {
  const size = utf8.encode(name).length;
  if (size < 1 || size > MAX_FIELD_NAME_BYTES)
    return `A field’s name is 1 to ${MAX_FIELD_NAME_BYTES} bytes; this one is ${size}.`;
  // Go's unicode.IsControl: C0, DEL and C1.
  if (/\p{Cc}/u.test(name)) return "A field’s name has no control characters.";
  if (name.includes("`")) return "A field’s name has no backticks.";
  return PIECE_COLUMNS.includes(name)
    ? `${name} is a column of every record, not a field of its data.`
    : undefined;
}

/**
 * Why `name` can't be an API source's text field, or undefined when it can,
 * checked as the WFE checks it: a field's name (fieldNameProblem), and
 * (Schema.WithText) not one `fields` hold as anything but a string or null.
 * A field
 * no piece has carried yet is one, which it then locks as a string. The WFE
 * alone refuses a new field past the 200 a source may have. "" is no name:
 * choosing none clears the text field, and is never checked.
 *
 * @example
 * textFieldProblem("amount", [{ name: "amount", type: "number" }]);
 * // "A text field holds strings; this API source holds amount as a number."
 */
export function textFieldProblem(
  name: string,
  fields: readonly EventSourceField[] = [],
): string | undefined {
  const held = fields.find((f) => f.name === name)?.type,
    problem = fieldNameProblem(name);
  if (problem) return problem;
  return held && held !== "string" && held !== "null"
    ? `A text field holds strings; this API source holds ${name} as ${/^[aeiou]/.test(held) ? "an" : "a"} ${held}.`
    : undefined;
}

/**
 * What saving `next` as an API source's text field does, as its confirm
 * says it, `held` being the one it has: setting or changing it re-reads the
 * newest pieces its set keeps, and extracting them comes out of the set's
 * allowance for the month; clearing it removes their documents at its next
 * sync. Either names `readers`, the ontologies that read its set. `set` is
 * its own (piecesSet), whose numbers win over EVENT_SET_DEFAULTS. The
 * re-read is a sync a person started, which writes its documents even while
 * the set is paused (setSpend's `paused` at `now`); extracting them then
 * waits for the 1st of next month, or for a load a person starts, and until
 * then the graph keeps what it read from the old field's text.
 *
 * @example
 * textFieldConfirm("", "reply", undefined, ["Support"]).text;
 * // "Foundry re-reads this API source’s newest 500 pieces. Extracting them comes out of its $5 for the month. Support reads them."
 */
export function textFieldConfirm(
  held: string,
  next: string,
  set: FoundryDocumentSet | undefined,
  readers: readonly string[],
  now = Date.now(),
): { title: string; text: string; action: string } {
  const max = formatNumber(
      set?.connector?.maxDocuments || EVENT_SET_DEFAULTS.maxDocuments,
    ),
    micros = Number(
      set?.connector?.maxMonthSystemUsdMicros ||
        EVENT_SET_DEFAULTS.maxMonthUsdMicros,
    ),
    usd = Number.isInteger(micros / 1e6)
      ? `$${micros / 1e6}`
      : `$${(micros / 1e6).toFixed(2)}`,
    spend = setSpend(set?.connector, now),
    read = readers.length
      ? ` ${new Intl.ListFormat("en", { style: "long", type: "conjunction" }).format(readers)} ${readers.length === 1 ? "reads" : "read"} them.`
      : "";
  if (!next)
    return {
      title: `Stop using ${held} as the text field?`,
      text: `Foundry removes this API source’s records as documents at its next sync.${read}`,
      action: "Clear text field",
    };
  return {
    title: `Use ${next} as the text field?`,
    text:
      spend?.level === "paused"
        ? `Foundry re-reads this API source’s newest ${max} records. Its extraction is paused until ${spend.until}, so ontologies read the new text from then, or from a load a person starts.${read}`
        : `Foundry re-reads this API source’s newest ${max} records. Extracting them comes out of its ${usd} for the month.${read}`,
    action: "Save text field",
  };
}

/**
 * A set's spend against its allowance this UTC month: `text` says how much
 * of how much; `warn` from 80% (EVENT_CAPACITY_WARNING); `paused` while the
 * WFE says the set is (its `paused`: it holds documents, and its allowance,
 * the workspace's for all its API sources, or the month's share for work no
 * person started is spent), when its syncs write no documents `until` the
 * 1st of next month (UTC), as "November 1".
 */
export type SetSpend =
  | { level: "room" | "warn"; text: string }
  | { level: "paused"; text: string; until: string };

/**
 * What work no person started has spent extracting a set's documents this
 * UTC month, of its allowance: "$1.20 of $5.00 this month". Undefined for a
 * set without an allowance (only an API source's has one). Cents are
 * rounded down, so it never says more was spent than was. A set may be
 * paused with some of its own allowance left (the workspace's is spent), and
 * not paused with none left (it holds no documents, so a sync writes them).
 *
 * @example
 * setSpend({ monthSystemUsdMicros: "1200000", maxMonthSystemUsdMicros: "5000000" });
 * // { level: "room", text: "$1.20 of $5.00 this month" }
 */
export function setSpend(
  c: DocumentSetConnector | null | undefined,
  now = Date.now(),
): SetSpend | undefined {
  const spent = Math.max(0, Number(c?.monthSystemUsdMicros) || 0),
    max = Number(c?.maxMonthSystemUsdMicros || 0);
  if (!(max > 0)) return undefined;
  const usd = (micros: number) =>
      `$${(Math.floor(micros / 10_000) / 100).toFixed(2)}`,
    text = `${usd(spent)} of ${usd(max)} this month`;
  if (c?.paused) {
    const at = new Date(now);
    return {
      level: "paused",
      text,
      until: new Date(
        Date.UTC(at.getUTCFullYear(), at.getUTCMonth() + 1, 1),
      ).toLocaleDateString("en-US", {
        month: "long",
        day: "numeric",
        timeZone: "UTC",
      }),
    };
  }
  return {
    level: spent * 100 >= max * EVENT_CAPACITY_WARNING ? "warn" : "room",
    text,
  };
}

/**
 * How many documents a connector's set holds of the most it keeps, "120 of
 * 500", or just how many when it says no most.
 *
 * @example
 * setHolding({ id: "s", documents: 120, connector: { maxDocuments: 500 } }); // "120 of 500"
 */
export function setHolding(s: FoundryDocumentSet) {
  const held = formatNumber(s.documents || 0),
    max = s.connector?.maxDocuments || 0;
  return max ? `${held} of ${formatNumber(max)}` : held;
}

/** A change sync can take a set past its limit without dropping anything.
 * Only the last full read can say how many documents it left out. */
export function setLimitNotice(s: FoundryDocumentSet, held = s.documents || 0) {
  const over = Number(s.connector?.overCap || 0),
    max = s.connector?.maxDocuments;
  if (over > 0) {
    const limit = max ? ` (current limit ${formatNumber(max)})` : "";
    return `Last full sync left out ${plural(over, "document")}${limit}`;
  }
  return max && held >= max ? `Keeps the newest ${formatNumber(max)}` : "";
}

/**
 * How many documents of a connection's set its syncs couldn't read and why,
 * the most common reason first; "" when they read them all.
 *
 * @example
 * missedNotice([{ stream: "notes", count: 2, reason: "Granola didn't answer" }], "notes"); // "2 documents couldn’t be read: Granola didn't answer"
 */
export function missedNotice(
  missed: readonly ConnectorMissedDocuments[] | undefined,
  stream: string | undefined,
) {
  const reasons = (missed || [])
    .filter((m) => m.stream === stream && m.count)
    .sort((a, b) => b.count! - a.count!);
  if (!reasons.length) return "";
  const total = reasons.reduce((n, m) => n + m.count!, 0),
    why =
      reasons.length === 1
        ? reasons[0]!.reason
        : reasons
            .map((m) => `${m.reason} (${formatNumber(m.count!)})`)
            .join(", ");
  return `${plural(total, "document")} couldn’t be read: ${why}`;
}

// ---------------------------------------------------------------- Catalog

/**
 * The Connectors pages a connection is listed on: Databases (databases,
 * warehouses, BI models and files: PostgreSQL, MySQL, SQL Server, Oracle,
 * SAP HANA, MongoDB, Snowflake, BigQuery, Amazon Redshift, Databricks,
 * ClickHouse, Power BI, Amazon S3, SharePoint Server), Slack, and
 * Applications (every other kind, the SaaS apps and API sources).
 */
export type ConnectorCategory = "databases" | "applications" | "slack";
/** Where a kind sits on the new-connector page, in this order. */
export type ConnectorGroup =
  | "enterprise"
  | "databases"
  | "applications"
  | "agent";
/**
 * A kind the new-connector page offers: what it is called and reads.
 * `teams` is Microsoft Teams, no kind of its own but a Microsoft 365
 * connection with Teams on, which has an entry of its own (`catalogSlug`).
 * `provider` is a hosted PostgreSQL or MySQL service (DATABASE_PROVIDERS),
 * no kind of its own either: its entry opens its first engine's form (its
 * `kind`) with the service's guide, a service of both engines with a
 * choice of engine.
 */
export type CatalogEntry = {
  kind: ConnectorKindName;
  title: string;
  description: string;
  group: ConnectorGroup;
  teams?: true;
  provider?: DatabaseProvider;
};

const DATABASE_KINDS: ReadonlySet<string> = new Set([
  "postgres",
  "mysql",
  "sqlserver",
  "oracle",
  "sap_hana",
  "mongodb",
  "snowflake",
  "bigquery",
  "redshift",
  "databricks",
  "clickhouse",
  "convex",
  "powerbi",
  "s3",
  "sharepoint_server",
]);

/**
 * The Connectors page a connection of `kind` is listed on; a kind this
 * build doesn't know is an application.
 *
 * @example
 * connectorCategory("snowflake"); // "databases"
 * connectorCategory("slack"); // "slack"
 * connectorCategory("events"); // "applications"
 */
export const connectorCategory = (kind: string): ConnectorCategory =>
  kind === "slack"
    ? "slack"
    : DATABASE_KINDS.has(kind)
      ? "databases"
      : "applications";

/**
 * Every kind a connection can be made of, enterprise systems first, then
 * databases (the hosted PostgreSQL and MySQL services after the engines),
 * applications (Clay, an event source a Clay table sends rows to, among
 * them) and, last, API sources: the order of the new-connector page and of
 * the tiles of kinds to add. Microsoft Teams follows Microsoft 365, whose
 * form it opens with Teams on. The API
 * source's description is the one for a stamp that takes pieces over the
 * Helix MCP only; `catalogDescription` words it for one that takes HTTP
 * too.
 */
export const CATALOG: readonly CatalogEntry[] = [
  [
    "salesforce",
    "Salesforce",
    "CRM: accounts, contacts, opportunities, cases and custom objects",
    "enterprise",
  ],
  [
    "microsoft365",
    "Microsoft 365",
    "SharePoint and OneDrive files, lists, people and groups",
    "enterprise",
  ],
  ["snowflake", "Snowflake", "Tables from a Snowflake database", "enterprise"],
  [
    "sqlserver",
    "SQL Server",
    "Tables from SQL Server or Azure SQL",
    "enterprise",
  ],
  [
    "oracle",
    "Oracle",
    "Tables from Oracle or Autonomous Database",
    "enterprise",
  ],
  [
    "sap_hana",
    "SAP HANA",
    "Tables from SAP HANA or SAP HANA Cloud",
    "enterprise",
  ],
  [
    "databricks",
    "Databricks",
    "Unity Catalog tables through a SQL warehouse",
    "enterprise",
  ],
  ["powerbi", "Power BI", "Tables from Power BI semantic models", "enterprise"],
  ["atlassian", "Atlassian", "Jira issues and Confluence pages", "enterprise"],
  [
    "google",
    "Google Workspace",
    "Drive docs, calendars and people",
    "enterprise",
  ],
  ["slack", "Slack", "Channels, messages and people", "enterprise"],
  ["notion", "Notion", "Pages and databases", "enterprise"],
  [
    "sharepoint_server",
    "SharePoint Server",
    "Document libraries on your own servers, pushed by your Helix Gateway",
    "enterprise",
  ],
  ["postgres", "PostgreSQL", "Tables from your database", "databases"],
  ["mysql", "MySQL", "Tables from your database", "databases"],
  [
    "mongodb",
    "MongoDB",
    "Collections from MongoDB or MongoDB Atlas",
    "databases",
  ],
  ["bigquery", "BigQuery", "Tables from BigQuery datasets", "databases"],
  [
    "redshift",
    "Amazon Redshift",
    "Tables from a Redshift cluster or Serverless workgroup",
    "databases",
  ],
  [
    "clickhouse",
    "ClickHouse",
    "Tables from ClickHouse or ClickHouse Cloud",
    "databases",
  ],
  [
    "convex",
    "Convex",
    "Tables from a Convex deployment, Cloud or self-hosted",
    "databases",
  ],
  ["s3", "Amazon S3", "Parquet, JSON and CSV files in a bucket", "databases"],
  ["stripe", "Stripe", "Customers and payments", "applications"],
  ["workos", "WorkOS", "Users and organizations", "applications"],
  ["github", "GitHub", "Issues and pull requests", "applications"],
  ["linear", "Linear", "Issues, projects and cycles", "applications"],
  ["posthog", "PostHog", "Product usage and events", "applications"],
  ["calcom", "Cal.com", "Bookings and event types", "applications"],
  ["granola", "Granola", "Meeting notes and attendees", "applications"],
  [
    "databuddy",
    "Databuddy",
    "Web analytics: sessions, pages, visitors and events",
    "applications",
  ],
  [
    "attio",
    "Attio",
    "CRM: people, companies, deals, lists, notes and tasks",
    "applications",
  ],
  [
    "hubspot",
    "HubSpot",
    "CRM: contacts, companies, deals, tickets, activities and custom objects",
    "applications",
  ],
  [
    "apollo",
    "Apollo",
    "Sales engagement: contacts, accounts, deals, lists, sequences, outreach emails and tasks",
    "applications",
  ],
  ["rest", "REST API", "Read JSON from a public HTTPS API", "applications"],
  [
    "shopify",
    "Shopify",
    "Store orders, customers, products, inventory and payouts",
    "applications",
  ],
  [
    "klaviyo",
    "Klaviyo",
    "Email and SMS marketing: profiles, campaigns, flows, events, coupons and their statistics",
    "applications",
  ],
  [
    "meta_ads",
    "Meta Ads",
    "Facebook and Instagram ads: campaigns, creatives, spend and daily results by region, device, hour and catalog product",
    "applications",
  ],
  [
    "google_ads",
    "Google Ads",
    "Campaigns, ads, keywords, audiences and their daily metrics, search terms, clicks and changes",
    "applications",
  ],
  [
    "microsoft_ads",
    "Microsoft Ads",
    "Daily campaign performance, spend and conversions for a Microsoft Advertising account",
    "applications",
  ],
  [
    "amazon_seller",
    "Amazon Seller Central",
    "Orders, finances and fees, inventory, listings, returns, reimbursements and sales and traffic",
    "applications",
  ],
  [
    "triple_whale",
    "Triple Whale",
    "Daily advertising spend and order attribution by model",
    "applications",
  ],
  [
    "paypal",
    "PayPal",
    "Merchant transactions, balances, seller disputes and reconciliation reports",
    "applications",
  ],
  [
    "mollie",
    "Mollie",
    "Payments, settlements and balance transactions",
    "applications",
  ],
  [
    "ebay",
    "eBay",
    "Orders, finances, payouts, disputes, returns, cancellations and feedback",
    "applications",
  ],
  [
    "sevdesk",
    "sevdesk",
    "Bookkeeping: contacts, invoices, vouchers, bank balances and transactions, and accounts",
    "applications",
  ],
  [
    "dealhub",
    "DealHub",
    "CPQ: quotes with their line items, answers and approvals, the product catalog and quote PDFs",
    "applications",
  ],
  [
    "clay",
    "Clay",
    "Rows of your Clay tables, sent by an HTTP API column as they’re enriched",
    "applications",
  ],
  [
    "events",
    "API source",
    "Push records from your agent, over the Helix MCP.",
    "agent",
  ],
].flatMap(([kind, title, description, group]): CatalogEntry[] => {
  const entry = {
    kind: kind as ConnectorKindName,
    title: title!,
    description: description!,
    group: group as ConnectorGroup,
  };
  if (kind === "microsoft365")
    return [
      entry,
      {
        ...entry,
        title: "Microsoft Teams",
        description:
          "Channels, messages and replies of the teams you add the app to",
        teams: true,
      },
    ];
  // The hosted services follow the engines' own entries, before S3.
  if (kind === "s3")
    return [
      ...(Object.keys(DATABASE_PROVIDERS) as DatabaseProvider[]).map(
        (provider): CatalogEntry => ({
          kind: DATABASE_PROVIDERS[provider].kinds[0]!,
          title: DATABASE_PROVIDERS[provider].title,
          description: DATABASE_PROVIDERS[provider].description,
          group: "databases",
          provider,
        }),
      ),
      entry,
    ];
  return [entry];
});

/**
 * An entry's path segment on the new-connector pages (/data/new/<slug>,
 * /data?add=<slug>) and its key: its kind, `teams` for Microsoft Teams, or
 * a hosted database's provider (`rds`).
 *
 * @example
 * CATALOG.filter((e) => e.kind === "microsoft365").map(catalogSlug);
 * // ["microsoft365", "teams"]
 * CATALOG.filter((e) => e.provider === "rds").map(catalogSlug); // ["rds"]
 */
export const catalogSlug = (entry: CatalogEntry) =>
  entry.teams ? "teams" : (entry.provider ?? entry.kind);

/**
 * The catalog's entry for a slug (`catalogSlug`), if any.
 *
 * @example
 * catalogEntry("teams")?.kind; // "microsoft365"
 * catalogEntry("clay")?.kind; // "clay"
 * catalogEntry("nope"); // undefined
 */
export const catalogEntry = (slug: string) =>
  CATALOG.find((e) => catalogSlug(e) === slug);

/**
 * Whether a connection is one its catalog entry adds: a hosted database's by
 * its host, whichever its engine, and Microsoft Teams a Microsoft 365
 * connection that reads Teams.
 *
 * @example
 * isOfEntry(catalogEntry("stripe")!, { kind: "stripe" }); // true
 * isOfEntry(catalogEntry("teams")!, { kind: "microsoft365" }); // false
 */
export const isOfEntry = (
  entry: CatalogEntry,
  c: Pick<Connector, "kind" | "config">,
): boolean =>
  entry.provider
    ? connectorProvider(c) === entry.provider
    : c.kind === entry.kind &&
      (!entry.teams ||
        (!!c.config &&
          "microsoft365" in c.config &&
          !!c.config.microsoft365.teams));

/** The new-connector page's groups, in order, with their headings. */
export const CATALOG_GROUPS: readonly {
  group: ConnectorGroup;
  label: string;
}[] = [
  { group: "enterprise", label: "Enterprise" },
  { group: "databases", label: "Databases" },
  { group: "applications", label: "Applications" },
  { group: "agent", label: "From your agent" },
];

/**
 * A kind's title on the Connectors pages, by its slug (`catalogSlug`).
 *
 * @example
 * catalogTitle("events"); // "API source"
 * catalogTitle("teams"); // "Microsoft Teams"
 */
export const catalogTitle = (slug: string) => catalogEntry(slug)?.title;

/**
 * What a kind reads, as its tile says it. An API source takes records over
 * HTTP too where the stamp has an events URL (`overHttp`).
 *
 * @example
 * catalogDescription(CATALOG.find((e) => e.kind === "events")!, true);
 * // "Push JSON from your own app into Foundry, over HTTP."
 */
export const catalogDescription = (entry: CatalogEntry, overHttp: boolean) =>
  // events-only: a Clay source's tile says Clay sends it, never HTTP.
  entry.kind === "events" && overHttp
    ? "Push JSON from your own app into Foundry, over HTTP."
    : entry.description;

/** A kind the workspace may add: its catalog entry, and whether its plan includes it. */
export type Addable = CatalogEntry & { available: boolean };

/**
 * The kinds the WFE offers (`offered`, its connector kinds: a local build's
 * query drops API sources), in the catalog's order, with whether the
 * workspace's plan includes each (`available: false` opens the Pro gate).
 * A hosted database is offered while either of its engines is, as the
 * first of them offered, and available while either is. SharePoint Server
 * needs the stamp's foundry-events door (`gateway`), and Clay a build that
 * offers it (`clay`, deployment.ts CLAY); a kind the catalog
 * doesn't hold is left out. `category` keeps one
 * Connectors page's kinds; a search `term` (any case) keeps those whose
 * title or description holds it.
 *
 * @example
 * addableKinds(
 *   [{ kind: "stripe" }, { kind: "snowflake", available: false }, { kind: "sharepoint_server" }],
 *   { gateway: false },
 * ).map((k) => [k.kind, k.available]);
 * // [["snowflake", false], ["stripe", true]]
 * addableKinds([{ kind: "mysql" }], { gateway: false }).map(catalogSlug);
 * // ["mysql", "rds", "cloudsql", "azure", "planetscale"]
 * addableKinds([{ kind: "events" }, { kind: "clay" }], { gateway: true, overHttp: true, clay: true }).map(catalogSlug);
 * // ["clay", "events"]
 * addableKinds([{ kind: "events" }, { kind: "clay" }], { gateway: true, overHttp: true }).map(catalogSlug);
 * // ["events"]
 */
export function addableKinds(
  offered: readonly { kind: string; available?: boolean }[],
  {
    gateway,
    category,
    term = "",
    overHttp = false,
    clay = false,
  }: {
    gateway: boolean;
    category?: ConnectorCategory;
    term?: string;
    overHttp?: boolean;
    clay?: boolean;
  },
): Addable[] {
  const kinds = new Map(offered.map((k) => [k.kind, k])),
    wanted = term.trim().toLowerCase();
  return CATALOG.flatMap((entry): Addable[] => {
    const engines = (
      entry.provider ? DATABASE_PROVIDERS[entry.provider].kinds : [entry.kind]
    ).flatMap((kind) => kinds.get(kind) ?? []);
    const first = engines[0];
    if (!first || (isGatewaySource(entry.kind) && !gateway)) return [];
    if (entry.kind === "clay" && !clay) return [];
    if (category && connectorCategory(entry.kind) !== category) return [];
    if (
      wanted &&
      !`${entry.title}\n${catalogDescription(entry, overHttp)}`
        .toLowerCase()
        .includes(wanted)
    )
      return [];
    return [
      {
        ...entry,
        kind: first.kind as ConnectorKindName,
        available: engines.some((k) => k.available !== false),
      },
    ];
  });
}

// The kinds most teams start with: the overview's first tiles, all a phone
// shows of them before Browse all.
const FEATURED = [
  "postgres",
  "stripe",
  "hubspot",
  "salesforce",
  "slack",
  "notion",
  "google",
  "github",
];

/**
 * The Connectors overview's kinds to add: the featured kinds this build
 * offers, in that order, then the rest in the catalog's, so the first eight a
 * phone shows are the ones most teams start with. A category page keeps the
 * catalog's order.
 *
 * @example
 * featuredFirst(addableKinds([{ kind: "snowflake" }, { kind: "stripe" }], { gateway: false }))
 *   .map(catalogSlug);
 * // ["stripe", "snowflake"]
 */
export function featuredFirst(kinds: readonly Addable[]) {
  const featured = FEATURED.flatMap(
    (slug) => kinds.find((k) => catalogSlug(k) === slug) ?? [],
  );
  return [...featured, ...kinds.filter((k) => !featured.includes(k))];
}

/**
 * `kinds` by the new-connector page's groups, in their order, leaving out
 * the groups none falls in.
 *
 * @example
 * catalogGroups(addableKinds([{ kind: "events" }, { kind: "stripe" }], { gateway: true }))
 *   .map((g) => [g.label, g.kinds.map((k) => k.kind)]);
 * // [["Applications", ["stripe"]], ["From your agent", ["events"]]]
 */
export function catalogGroups(kinds: readonly Addable[]) {
  return CATALOG_GROUPS.map(({ group, label }) => ({
    group,
    label,
    kinds: kinds.filter((k) => k.group === group),
  })).filter((g) => g.kinds.length);
}

/**
 * The connections a Connectors page lists: those of `category` (all
 * without one) whose name, kind's label or table names hold a search `term`
 * (any case), in the WFE's order. A connection without a name is called by
 * its kind's `label`, as the pages call it.
 *
 * @example
 * connectionsIn(
 *   [{ id: "a", kind: "postgres", name: "Shop" }, { id: "b", kind: "stripe" }],
 *   { category: "databases" },
 * ).map((c) => c.id);
 * // ["a"]
 */
export function connectionsIn(
  connectors: readonly Connector[],
  {
    category,
    term = "",
    label = (kind: string) => kind,
  }: {
    category?: ConnectorCategory;
    term?: string;
    label?: (kind: string) => string;
  },
): Connector[] {
  const wanted = term.trim().toLowerCase();
  return connectors.filter(
    (c) =>
      (!category || connectorCategory(c.kind) === category) &&
      (!wanted ||
        [
          c.name || label(c.kind),
          label(c.kind),
          ...(c.tables || []).map((t) => t.name),
        ]
          .join("\n")
          .toLowerCase()
          .includes(wanted)),
  );
}

/**
 * How many connections each Connectors page lists.
 *
 * @example
 * categoryCounts([{ id: "a", kind: "postgres" }, { id: "b", kind: "slack" }, { id: "c", kind: "s3" }]);
 * // { databases: 2, applications: 0, slack: 1 }
 */
export function categoryCounts(
  connectors: readonly Pick<Connector, "kind">[],
): Record<ConnectorCategory, number> {
  const counts = { databases: 0, applications: 0, slack: 0 };
  for (const c of connectors) counts[connectorCategory(c.kind)]++;
  return counts;
}

// ---------------------------------------------------------------- Tree

/**
 * A connector in a picker's tree (Generate's) with what it lists: its
 * tables, then its own document sets (FoundryDocumentSet.connector), or
 * with a search those the search found it by (none when its name or kind
 * matched).
 */
export type TreeItem = {
  connector: Connector;
  tables: SyncedTable[];
  sets: FoundryDocumentSet[];
};
/** A folder of the tree: one connector kind and its connectors. */
export type KindFolder = { kind: string; items: TreeItem[] };

/**
 * A picker's tree of connectors: a folder per kind that has a connector, in
 * `kinds`' order (the WFE's connector kinds), then any kind it doesn't list, in the
 * order of its first connector. Each folder keeps its connectors in the
 * order the WFE lists them (as created), each with its tables and the sets
 * of `sets` it owns. A search `term` (any case) keeps a connector its name
 * or kind's `label` matches (listing nothing), else one with tables or sets
 * whose names match (those), and drops the folders it empties. A connector
 * without a name is called by its kind's label, as the pages call it.
 *
 * @example
 * kindFolders(
 *   [
 *     { id: "a", kind: "postgres", name: "Shop" },
 *     { id: "b", kind: "stripe" },
 *     { id: "c", kind: "postgres", name: "Billing" },
 *   ],
 *   ["stripe", "postgres"],
 * ).map((f) => [f.kind, f.items.map((i) => i.connector.id)]);
 * // [["stripe", ["b"]], ["postgres", ["a", "c"]]]
 */
export function kindFolders(
  connectors: readonly Connector[],
  kinds: readonly string[],
  term = "",
  label: (kind: string) => string = (kind) => kind,
  sets: readonly FoundryDocumentSet[] = [],
): KindFolder[] {
  const wanted = term.trim().toLowerCase(),
    matches = (text = "") => text.toLowerCase().includes(wanted);
  const items = connectors.flatMap((connector): TreeItem[] => {
    const kind = label(connector.kind),
      tables = connector.tables || [],
      own = sets.filter((s) => s.connector?.connectorId === connector.id);
    if (!wanted) return [{ connector, tables, sets: own }];
    if (matches(`${connector.name || kind} ${kind}`))
      return [{ connector, tables: [], sets: [] }];
    const found = {
      connector,
      tables: tables.filter((t) => matches(t.name)),
      sets: own.filter((s) => matches(s.name)),
    };
    return found.tables.length || found.sets.length ? [found] : [];
  });
  const order = [...new Set([...kinds, ...connectors.map((c) => c.kind)])];
  return order
    .map((kind) => ({
      kind,
      items: items.filter((i) => i.connector.kind === kind),
    }))
    .filter((f) => f.items.length);
}

/** A folder of the documents tree: one set and the documents it holds. */
export type SetFolder = {
  set: FoundryDocumentSet;
  documents: FoundryDocument[];
};

/**
 * A folder per set in the order the WFE lists them (oldest first), each
 * holding those of `documents` in it in the order they were uploaded
 * (oldest first), so new ones go to the end: the Documents panel's tree, a
 * picker's sets, and an ontology's documents. A document whose set isn't listed (lists read at
 * different times) waits for the next read. The workspace's list is its
 * uploads, so a connector's set finds none in it.
 * Without a search every set shows, empty ones too. A search `term` (any
 * case) keeps a set its name matches, with all its documents, else one with
 * documents whose names match (those documents).
 *
 * @example
 * setFolders(
 *   [{ id: "g", name: "General" }, { id: "b", name: "Board" }],
 *   [{ id: "d1", name: "minutes.md", setId: "b", createdAt: "2026-10-01" }],
 *   "minutes",
 * ).map((f) => [f.set.id, f.documents.map((d) => d.id)]);
 * // [["b", ["d1"]]]
 */
export function setFolders(
  sets: readonly FoundryDocumentSet[],
  documents: readonly FoundryDocument[],
  term = "",
): SetFolder[] {
  const wanted = term.trim().toLowerCase(),
    matches = (text = "") => text.toLowerCase().includes(wanted);
  const byAge = [...documents].sort(
    (a, b) =>
      (a.createdAt || "").localeCompare(b.createdAt || "") ||
      a.id.localeCompare(b.id),
  );
  return sets.flatMap((set) => {
    const held = byAge.filter((d) => d.setId === set.id);
    if (!wanted || matches(set.name)) return [{ set, documents: held }];
    const found = held.filter((d) => matches(d.name));
    return found.length ? [{ set, documents: found }] : [];
  });
}

/**
 * The Documents panel's folders: the sets people made, with their uploads
 * (setFolders, a search keeping a set its name matches, else the documents
 * it matches), then the connections' own sets (a search keeping those its
 * name matches), whose documents the tree pages in itself.
 *
 * @example
 * documentFolders(
 *   [{ id: "n", name: "Notes", connector: { connectorId: "c", stream: "notes" } }, { id: "g", name: "General" }],
 *   [{ id: "d", name: "a.md", setId: "g", createdAt: "2026-10-01" }],
 * ).map((f) => [f.set.id, f.documents.length]);
 * // [["g", 1], ["n", 0]]
 */
export function documentFolders(
  sets: readonly FoundryDocumentSet[],
  documents: readonly FoundryDocument[],
  term = "",
): SetFolder[] {
  const wanted = term.trim().toLowerCase();
  return [
    ...setFolders(
      sets.filter((s) => !s.connector),
      documents,
      term,
    ),
    ...sets
      .filter(
        (s) =>
          s.connector &&
          (!wanted ||
            `${s.connector.connectorName || ""} ${s.name || ""}`
              .toLowerCase()
              .includes(wanted)),
      )
      .map((set) => ({ set, documents: [] })),
  ];
}

/**
 * A row of a tree, in the order shown: a set (`set:<id>`) or a document
 * (`d:<id>`) of the Documents panel's. A folder is open or closed;
 * documents are leaves.
 */
export type TreeRow = {
  key: string;
  // 1 at the root.
  level: number;
  state: "open" | "closed" | "leaf";
};

/**
 * The Documents panel's rows as shown: each set and, while it is open
 * (`isOpen`, by key), its documents: a set people made those its folder
 * holds, a connection's those `documentsOf` it has read so far.
 *
 * @example
 * treeRows(
 *   [{ set: { id: "g", name: "General" }, documents: [{ id: "d", name: "a.md" }] }, { set: { id: "b", name: "Board" }, documents: [] }],
 *   (key) => key !== "set:b",
 * );
 * // [{ key: "set:g", level: 1, state: "open" },
 * //  { key: "d:d", level: 2, state: "leaf" },
 * //  { key: "set:b", level: 1, state: "closed" }]
 */
export function treeRows(
  folders: readonly SetFolder[],
  isOpen: (key: string) => boolean,
  documentsOf: (setId: string) => readonly FoundryDocument[] = () => [],
): TreeRow[] {
  return folders.flatMap(({ set, documents }): TreeRow[] => {
    const key = `set:${set.id}`;
    if (!isOpen(key)) return [{ key, level: 1, state: "closed" }];
    return [
      { key, level: 1, state: "open" },
      ...(set.connector ? documentsOf(set.id) : documents).map(
        (d): TreeRow => ({ key: `d:${d.id}`, level: 2, state: "leaf" }),
      ),
    ];
  });
}

/** What a key pressed on a tree's row does, to that row or another. */
export type RowKeyAction = {
  type: "focus" | "toggle" | "open" | "rename";
  key: string;
};

/**
 * What the key `pressed` (a KeyboardEvent's `key`) does on the row `key`,
 * as in a tree: Down and Up move to the next or previous row, Home and End
 * to the first or last; Right opens a closed folder or moves into an open
 * one, Left closes an open one or moves to the row's folder; Enter opens
 * the row (a folder opens or closes) and F2 renames it. Null for any other
 * key, a move past either end, or a row `rows` don't hold.
 *
 * @example
 * const rows: TreeRow[] = [
 *   { key: "set:g", level: 1, state: "open" },
 *   { key: "d:a", level: 2, state: "leaf" },
 * ];
 * rowKeyAction(rows, "d:a", "ArrowLeft"); // { type: "focus", key: "set:g" }
 * rowKeyAction(rows, "set:g", "ArrowLeft"); // { type: "toggle", key: "set:g" }
 * rowKeyAction(rows, "d:a", "ArrowDown"); // null
 */
export function rowKeyAction(
  rows: readonly TreeRow[],
  key: string,
  pressed: string,
): RowKeyAction | null {
  const at = rows.findIndex((r) => r.key === key),
    row = rows[at];
  if (!row) return null;
  const focus = (to: TreeRow | undefined): RowKeyAction | null =>
    to ? { type: "focus", key: to.key } : null;
  const child =
    rows[at + 1]?.level === row.level + 1 ? rows[at + 1] : undefined;
  switch (pressed) {
    case "ArrowDown":
      return focus(rows[at + 1]);
    case "ArrowUp":
      return focus(rows[at - 1]);
    case "Home":
      return focus(rows[0]);
    case "End":
      return focus(rows.at(-1));
    case "ArrowRight":
      if (row.state === "closed") return { type: "toggle", key };
      return row.state === "open" ? focus(child) : null;
    case "ArrowLeft":
      if (row.state === "open") return { type: "toggle", key };
      return focus(rows.slice(0, at).findLast((r) => r.level < row.level));
    case "Enter":
      return { type: "open", key };
    case "F2":
      return { type: "rename", key };
    default:
      return null;
  }
}

/**
 * The document a Data page's URL opens (/data/documents/:id), else null.
 *
 * @example
 * documentOf("/data/documents/doc%201"); // "doc 1"
 * documentOf("/data/documents"); // null
 */
export function documentOf(pathname: string): string | null {
  const m = /^\/data\/documents\/([^/]+)\/?$/.exec(pathname);
  if (!m) return null;
  try {
    return decodeURIComponent(m[1]!);
  } catch {
    return null;
  }
}

/** How much of a group is picked. */
export type Picked = "all" | "some" | "none";

/**
 * How much of a group `ids` the `selected` ids pick: an empty group picks
 * none.
 *
 * @example
 * picked(["a", "b"], new Set(["a"])); // "some"
 */
export function picked(
  ids: readonly string[],
  selected: ReadonlySet<string>,
): Picked {
  const n = ids.filter((id) => selected.has(id)).length;
  return n === 0 ? "none" : n === ids.length ? "all" : "some";
}

// ---------------------------------------------------------------- Forms

/** The credential form of one kind. Every field is text as typed. */
export type ConnectionForm =
  | {
      kind:
        | "stripe"
        | "workos"
        | "linear"
        | "calcom"
        | "attio"
        | "hubspot"
        | "mollie"
        | "apollo";
      apiKey: string;
    }
  | {
      kind: "sevdesk";
      apiKey: string;
      // Also read the vouchers' and invoices' PDFs as documents.
      files?: boolean;
    }
  | {
      kind: "triple_whale";
      apiKey: string;
      // The shop-id in Triple Whale's address, such as example.myshopify.com.
      shopId: string;
      // ISO 4217, such as USD.
      currency: string;
      // IANA, such as America/New_York.
      timezone: string;
      // YYYY-MM-DD; blank is a year before the connection is made.
      historyStart: string;
      campaigns: boolean;
      orderCosts: boolean;
      adBids: boolean;
      reports: boolean;
    }
  | {
      kind: "granola";
      apiKey: string;
      // Each note's transcript as a document too, in a Transcripts set
      // beside Notes.
      transcripts: boolean;
    }
  | {
      kind: "slack";
      // What it reads with: Helix's Slack app, through the workspace's
      // install of it, or the customer's own app's bot token.
      credential: SlackCredential;
      botToken: string;
      historyDays: string;
      // The storage notice accepted for the app
      // (SlackConnectorSetup.noticeVersion); 0 while none is, which sends
      // no credential and keeps the current one.
      noticeVersion: number;
    }
  | {
      kind: "notion";
      token: string;
      // The pages table holds the chosen databases' rows alone, and no
      // other page is read (NOTION_PAGES_DATABASE_ROWS).
      rowsOnly: boolean;
    }
  | {
      kind: "google";
      // The service account's JSON key, as pasted.
      serviceAccountKey: string;
      // The Workspace user's email the service account acts as.
      subject: string;
      eventDays: string;
      // Only these Drive folders, and every folder under them: their ids or
      // links, one per line or comma-separated (driveFolderIds). Null reads
      // every file the user can open; a blank list is sent as one, which
      // the WFE refuses, never as every file.
      folders: string | null;
      // Each of those folders' PDFs are a set of their own
      // (pdfSetPerFolder), as a new connection starts; one from before the
      // choice keeps its one PDFs set until someone turns it on.
      pdfSets: boolean;
    }
  | {
      kind: "databuddy";
      apiKey: string;
      // Website ids, one per line or comma-separated; blank reads every
      // website the key reads.
      websiteIds: string;
      historyDays: string;
    }
  | {
      kind: "klaviyo";
      apiKey: string;
      // YYYY-MM-DD; blank is two years before the connection is made.
      historyStart: string;
      // Metric ids, one per line or comma-separated; blank reads Placed
      // Order's events.
      eventMetricIds: string;
      // Segment ids, one per line or comma-separated; blank reads no
      // segment's members.
      segmentIds: string;
      // Blank is Placed Order.
      conversionMetricId: string;
      predictiveAnalytics: boolean;
    }
  | {
      kind: "meta_ads";
      // A system user access token.
      apiKey: string;
      // Ad account ids (act_… or digits), one per line or comma-separated;
      // blank reads every ad account the system user is assigned.
      adAccountIds: string;
      // YYYY-MM-DD; blank is two years before the connection is made.
      historyStart: string;
      // Read catalog product insights too, and how many months of them
      // (blank is 2).
      productInsights: boolean;
      monthlyInvoices: boolean;
      productMonths: string;
      // More breakdowns, of META_ADS_BREAKDOWNS.
      breakdowns: string[];
      // Product catalog ids, one per line or comma-separated.
      catalogIds: string;
    }
  | {
      kind: "github";
      token: string;
      // owner/name or repository URLs, one per line or comma-separated;
      // blank reads every repository the token can.
      repos: string;
      reviewDays: string;
    }
  | {
      kind: "posthog";
      apiKey: string;
      region: "us" | "eu" | "custom";
      host: string;
      projectId: string;
      eventDays: string;
    }
  | {
      kind: DatabaseKind;
      host: string;
      port: string;
      database: string;
      user: string;
      password: string;
      schema: string;
      tls: "verify" | "disable";
      ca: string;
      // "TABLE COLUMN", one per line; SQL Server only.
      cursorColumns: string;
      // Change data capture; PostgreSQL and MySQL only (cdcMethod).
      cdc: boolean;
      // PostgreSQL's publication; blank means helix_foundry.
      publication: string;
      // MySQL's replica server id, set only through the API; 0 derives one.
      // Kept so an edit doesn't change it.
      serverId: number;
    }
  | {
      kind: "dealhub";
      // The instance's datacenter, or "other" for a host typed in `host`
      // (a sandbox's); "" until chosen: Foundry assumes none.
      instance: DealhubInstance | "";
      host: string;
      // Empty for a token that is one secret.
      clientId: string;
      clientSecret: string;
    }
  | {
      kind: "atlassian";
      // The Cloud site: https://<site>.atlassian.net, its bare name, or any
      // URL on it.
      site: string;
      email: string;
      apiToken: string;
      jira: boolean;
      confluence: boolean;
      // Keys one per line or comma-separated; blank reads every project or
      // space the account can see.
      projects: string;
      spaces: string;
    }
  | {
      kind: "s3";
      bucket: string;
      // The folder; blank reads the whole bucket.
      prefix: string;
      // Blank lets the test detect it.
      region: string;
      // Both credentials stay in the form; `access` says which is sent.
      access: "role" | "keys";
      roleArn: string;
      accessKeyId: string;
      secretAccessKey: string;
      // Blank for AWS; an S3-compatible store's HTTPS origin otherwise.
      endpoint: string;
    }
  | {
      kind: "snowflake";
      account: string;
      user: string;
      privateKey: string;
      role: string;
      warehouse: string;
      database: string;
      // One per line or comma-separated; blank reads every schema.
      schemas: string;
      // "SCHEMA.TABLE COLUMN", one per line.
      cursorColumns: string;
    }
  | {
      kind: "oracle";
      host: string;
      port: string;
      serviceName: string;
      user: string;
      password: string;
      // One per line or comma-separated; blank reads every schema the user
      // can read tables of.
      schemas: string;
      tls: "verify" | "disable";
      ca: string;
      // The certificate's subject DN, checked in place of the host name.
      serverCertDn: string;
      // "SCHEMA.TABLE COLUMN", one per line.
      cursorColumns: string;
    }
  | {
      kind: "redshift";
      // The endpoint, without its port or database (a pasted endpoint is
      // split into the three by splitRedshiftEndpoint).
      host: string;
      // Blank is 5439.
      port: string;
      database: string;
      // Blank is public.
      schema: string;
      // Both credentials stay in the form; `access` says which is sent.
      access: "password" | "role";
      user: string;
      password: string;
      roleArn: string;
      // "TABLE COLUMN", one per line.
      cursorColumns: string;
    }
  | {
      kind: "databricks";
      // The workspace's URL, or its host.
      workspaceUrl: string;
      // The SQL warehouse's ID, or its HTTP path.
      warehouseId: string;
      // Both credentials stay in the form; `auth` says which is sent.
      auth: "oauth" | "token";
      clientId: string;
      clientSecret: string;
      token: string;
      // One per line or comma-separated; at least one.
      catalogs: string;
      // CATALOG.SCHEMA (SCHEMA alone with one catalog), one per line or
      // comma-separated; blank reads the catalogs whole.
      schemas: string;
      // "CATALOG.SCHEMA.TABLE COLUMN", one per line.
      cursorColumns: string;
    }
  | {
      kind: "sap_hana";
      // The SQL endpoint's host; host:port as SAP HANA Cloud Central copies
      // it is taken too.
      host: string;
      port: string;
      user: string;
      password: string;
      // One per line or comma-separated; blank reads every schema.
      schemas: string;
      tls: "verify" | "disable";
      ca: string;
      // "SCHEMA.TABLE COLUMN", one per line.
      cursorColumns: string;
    }
  | {
      kind: "bigquery";
      serviceAccountKey: string;
      // Blank takes the key's project.
      project: string;
      // One per line or comma-separated; blank reads every dataset.
      datasets: string;
      // "DATASET.TABLE COLUMN", one per line.
      cursorColumns: string;
    }
  | {
      kind: "clickhouse";
      // A host name, or the URL ClickHouse Cloud's Connect shows.
      host: string;
      // Blank: 8443 with TLS, 8123 without.
      port: string;
      user: string;
      password: string;
      // One per line or comma-separated; blank reads every database.
      databases: string;
      tls: "verify" | "disable";
      ca: string;
      // "DATABASE.TABLE COLUMN", one per line.
      cursorColumns: string;
      // "DATABASE.TABLE COLUMN, COLUMN", one per line.
      keyColumns: string;
    }
  | {
      kind: "mongodb";
      // mongodb:// or mongodb+srv://, perhaps with the password in it.
      connectionString: string;
      password: string;
      // One per line or comma-separated; blank reads every database.
      databases: string;
      // "DATABASE.COLLECTION FIELD", one per line.
      cursorFields: string;
      // Blank for the WFE's 1,000.
      sampleSize: string;
      ca: string;
    }
  | {
      kind: "rest";
      definitionJson: string;
      apiKey: string;
    }
  | {
      kind: "convex";
      // https://<name>.convex.cloud, a bare host, or a self-hosted origin.
      deploymentUrl: string;
      // A deploy key with the Read data permission.
      apiKey: string;
    }
  | {
      kind: "shopify";
      // The store's myshopify.com domain, its name, or its admin's URL.
      shop: string;
      // A Dev Dashboard app's Client ID; blank for a custom app's token.
      clientId: string;
      // The app's Client secret, or the custom app's access token.
      apiKey: string;
      historyStart: string;
      // The sales table too: every order agreement's sales.
      sales: boolean;
    }
  | {
      kind: "microsoft_ads";
      clientId: string;
      customerId: string;
      accountId: string;
      historyStart: string;
      clientSecret: string;
      refreshToken: string;
      developerToken: string;
    }
  | {
      kind: "google_ads";
      // Both credentials stay in the form; `auth` says which is sent: a
      // JSON key (a service account's, or authorized-user JSON) or the
      // three parts of a person's grant to their own OAuth client.
      auth: "key" | "oauth";
      credentialsJson: string;
      clientId: string;
      clientSecret: string;
      refreshToken: string;
      // The manager account (MCC), 10 digits, hyphens allowed; blank when
      // the credential is a user of each account.
      loginCustomerId: string;
      // One per line or comma-separated; blank takes every enabled
      // account the credential reaches, which the WFE stores.
      customerIds: string;
      // YYYY-MM-DD; blank is two years before the connection is made.
      historyStart: string;
      // Days the detailed reports keep, 30 to 1130 (90 by default).
      recentDays: string;
    }
  | {
      kind: "paypal";
      clientId: string;
      clientSecret: string;
      startDate: string;
      endDate: string;
    }
  | {
      kind: "amazon_seller";
      region: AmazonRegion;
      // Marketplace ids of the region; none reads every one the seller
      // sells in there.
      marketplaces: string[];
      // The app's LWA client identifier (amzn1.application-oa2-client.…).
      clientId: string;
      // Entered together, or both left blank to keep the stored pair.
      clientSecret: string;
      refreshToken: string;
      // The optional tables chosen (AMAZON_OPTIONAL_TABLES), and how many
      // months a dated report stream reads ("" is 3).
      extraTables: string[];
      reportMonths: string;
      // YYYY-MM-DD; blank is two years back.
      historyStart: string;
    }
  | {
      kind: "ebay";
      // The keyset's App ID (Client ID).
      clientId: string;
      // The Cert ID and the refresh token are entered together, or both
      // left blank to keep the stored pair.
      clientSecret: string;
      refreshToken: string;
      // A Key Management signing key's private key and JWE, together or
      // neither; only EU and UK sellers' Finances need them.
      signingKey: string;
      signingJwe: string;
      // YYYY-MM-DD; blank is two years back.
      historyStart: string;
    }
  | {
      kind: "salesforce";
      // The org's My Domain URL, or its host.
      myDomain: string;
      consumerKey: string;
      consumerSecret: string;
    }
  | {
      kind: "microsoft365";
      // The customer's own Entra app registration.
      tenantId: string;
      clientId: string;
      clientSecret: string;
      // Site addresses or Graph site ids, one per line (a site id holds
      // commas); blank reads every site the app may.
      sites: string;
      // Every user's OneDrive too.
      oneDrive: boolean;
      // Microsoft Teams too, through the app's Teams package.
      teams: boolean;
    }
  | {
      kind: "powerbi";
      // The customer's own Entra app registration, a Power BI service principal.
      tenantId: string;
      clientId: string;
      clientSecret: string;
      // Workspace IDs or addresses, one per line or comma-separated; blank
      // reads every workspace the app is in.
      workspaces: string;
    };

type PayPalForm = Extract<ConnectionForm, { kind: "paypal" }>;

const emptyPaypalForm = (): PayPalForm => ({
  kind: "paypal",
  clientId: "",
  clientSecret: "",
  startDate: "",
  endDate: "",
});

function paypalForm(form: ConnectionForm, config: object): ConnectionForm {
  if (!("paypal" in config)) return form;
  const p = config.paypal as PayPalConnectorConfig;
  return {
    ...form,
    clientId: p.clientId || "",
    startDate: p.startDate || "",
    endDate: p.endDate || "",
  } as PayPalForm;
}

const paypalConfig = (form: PayPalForm) => ({
  paypal: {
    clientId: form.clientId.trim(),
    clientSecret: form.clientSecret.trim(),
    startDate: form.startDate.trim(),
    endDate: form.endDate.trim(),
  },
});

export function emptyForm(kind: CredentialKind): ConnectionForm {
  switch (kind) {
    case "stripe":
    case "workos":
    case "linear":
    case "calcom":
    case "attio":
    case "hubspot":
    case "mollie":
    case "sevdesk":
    case "apollo":
      return { kind, apiKey: "" };
    case "triple_whale":
      return {
        kind,
        apiKey: "",
        shopId: "",
        currency: "",
        timezone: "",
        historyStart: "",
        campaigns: false,
        orderCosts: false,
        adBids: false,
        reports: false,
      };
    case "granola":
      return { kind, apiKey: "", transcripts: false };
    case "slack":
      return {
        kind,
        credential: "token",
        botToken: "",
        historyDays: "90",
        noticeVersion: 0,
      };
    case "notion":
      return { kind, token: "", rowsOnly: false };
    case "google":
      return {
        kind,
        serviceAccountKey: "",
        subject: "",
        eventDays: "90",
        folders: null,
        pdfSets: true,
      };
    case "github":
      return { kind, token: "", repos: "", reviewDays: "90" };
    case "databuddy":
      return { kind, apiKey: "", websiteIds: "", historyDays: "90" };
    case "klaviyo":
      return {
        kind,
        apiKey: "",
        historyStart: "",
        eventMetricIds: "",
        segmentIds: "",
        conversionMetricId: "",
        predictiveAnalytics: false,
      };
    case "meta_ads":
      return {
        kind,
        apiKey: "",
        adAccountIds: "",
        historyStart: "",
        productInsights: false,
        monthlyInvoices: false,
        productMonths: "",
        breakdowns: [],
        catalogIds: "",
      };
    case "posthog":
      return {
        kind,
        apiKey: "",
        region: "us",
        host: "",
        projectId: "",
        eventDays: "30",
      };
    case "postgres":
    case "mysql":
    case "sqlserver":
      return {
        kind,
        host: "",
        port: DATABASE_DEFAULTS[kind].port,
        database: "",
        user: "",
        password: "",
        schema: "",
        tls: "verify",
        ca: "",
        cursorColumns: "",
        cdc: false,
        publication: "",
        serverId: 0,
      };
    case "snowflake":
      return {
        kind,
        account: "",
        user: "",
        privateKey: "",
        role: "",
        warehouse: "",
        database: "",
        schemas: "",
        cursorColumns: "",
      };
    case "oracle":
      return {
        kind,
        host: "",
        port: ORACLE_PORT,
        serviceName: "",
        user: "",
        password: "",
        schemas: "",
        tls: "verify",
        ca: "",
        serverCertDn: "",
        cursorColumns: "",
      };
    case "databricks":
      return {
        kind,
        workspaceUrl: "",
        warehouseId: "",
        auth: "oauth",
        clientId: "",
        clientSecret: "",
        token: "",
        catalogs: "",
        schemas: "",
        cursorColumns: "",
      };
    case "sap_hana":
      return {
        kind,
        host: "",
        port: SAP_HANA_PORT,
        user: "",
        password: "",
        schemas: "",
        tls: "verify",
        ca: "",
        cursorColumns: "",
      };
    case "bigquery":
      return {
        kind,
        serviceAccountKey: "",
        project: "",
        datasets: "",
        cursorColumns: "",
      };
    case "clickhouse":
      return {
        kind,
        host: "",
        port: "",
        user: "",
        password: "",
        databases: "",
        tls: "verify",
        ca: "",
        cursorColumns: "",
        keyColumns: "",
      };
    case "mongodb":
      return {
        kind,
        connectionString: "",
        password: "",
        databases: "",
        cursorFields: "",
        sampleSize: "",
        ca: "",
      };
    case "rest":
      return { kind, definitionJson: "", apiKey: "" };
    case "convex":
      return { kind, deploymentUrl: "", apiKey: "" };
    case "shopify":
      return {
        kind,
        shop: "",
        clientId: "",
        apiKey: "",
        historyStart: "",
        sales: false,
      };
    case "microsoft_ads":
      return {
        kind,
        clientId: "",
        customerId: "",
        accountId: "",
        historyStart: "",
        clientSecret: "",
        refreshToken: "",
        developerToken: "",
      };
    case "google_ads":
      return {
        kind,
        auth: "key",
        credentialsJson: "",
        clientId: "",
        clientSecret: "",
        refreshToken: "",
        loginCustomerId: "",
        customerIds: "",
        historyStart: "",
        recentDays: "90",
      };
    case "dealhub":
      return { kind, instance: "", host: "", clientId: "", clientSecret: "" };
    case "atlassian":
      return {
        kind,
        site: "",
        email: "",
        apiToken: "",
        jira: true,
        confluence: true,
        projects: "",
        spaces: "",
      };
    case "s3":
      return {
        kind,
        bucket: "",
        prefix: "",
        region: "",
        access: "role",
        roleArn: "",
        accessKeyId: "",
        secretAccessKey: "",
        endpoint: "",
      };
    case "redshift":
      return {
        kind,
        host: "",
        port: "",
        database: "",
        schema: "",
        access: "password",
        user: "",
        password: "",
        roleArn: "",
        cursorColumns: "",
      };
    case "salesforce":
      return { kind, myDomain: "", consumerKey: "", consumerSecret: "" };
    case "paypal":
      return emptyPaypalForm();
    case "amazon_seller":
      return {
        kind,
        region: "na",
        marketplaces: [],
        clientId: "",
        clientSecret: "",
        refreshToken: "",
        extraTables: [],
        reportMonths: "",
        historyStart: "",
      };
    case "ebay":
      return {
        kind,
        clientId: "",
        clientSecret: "",
        refreshToken: "",
        signingKey: "",
        signingJwe: "",
        historyStart: "",
      };
    case "microsoft365":
      return {
        kind,
        tenantId: "",
        clientId: "",
        clientSecret: "",
        sites: "",
        oneDrive: false,
        teams: false,
      };
    case "powerbi":
      return {
        kind,
        tenantId: "",
        clientId: "",
        clientSecret: "",
        workspaces: "",
      };
  }
}

/** The kind a config sets, or undefined for an empty or unknown config. */
export function configKind(
  config?: ConnectorConfig | null,
): ConnectorKindName | undefined {
  return config ? KINDS.find((k) => configKey(k) in config) : undefined;
}
/**
 * How change data capture reads a database form's server: PostgreSQL's
 * write-ahead log, MySQL's binary log, or a PlanetScale MySQL database's
 * VStream (its hosts end in .psdb.cloud). Null for a kind without it.
 *
 * @example
 * cdcMethod({ ...emptyForm("mysql"), host: "aws.connect.psdb.cloud" }); // "vstream"
 * cdcMethod(emptyForm("sqlserver")); // null
 */
export function cdcMethod(
  form: ConnectionForm,
): "wal" | "binlog" | "vstream" | null {
  switch (form.kind) {
    case "postgres":
      return "wal";
    case "mysql":
      return /\.psdb\.cloud\.?$/i.test(form.host.trim()) ? "vstream" : "binlog";
    default:
      return null;
  }
}

/**
 * A CDC connection's line on its page: that it follows the log, and where it
 * reads from and why it last read in full, for its tooltip. Null without CDC.
 *
 * @example
 * cdcLine({ id: "c", kind: "mysql", config: { mysql: { cdc: { enabled: true } } } });
 * // { label: "Change data capture", detail: "" }
 */
export function cdcLine(
  c: Connector,
): { label: string; detail: string } | null {
  const d = c.config ? databaseOf(c.config) : undefined;
  if (!d?.cdc?.enabled) return null;
  const s = c.cdcStatus;
  return {
    label: "Change data capture",
    detail: [
      s?.position && `Reading from ${s.position}`,
      s?.lastReset && `Last read in full: ${s.lastReset}`,
    ]
      .filter(Boolean)
      .join("\n"),
  };
}

/**
 * A kind's field in a config, as protojson names it: sap_hana's is sapHana.
 *
 * @example
 * configKey("sharepoint_server"); // "sharepointServer"
 */
export const configKey = (kind: ConnectorKindName) =>
  kind.replace(/_([a-z])/g, (_, c: string) => c.toUpperCase());
function databaseOf(
  config: ConnectorConfig,
): DatabaseConnectorConfig | undefined {
  return "postgres" in config
    ? config.postgres
    : "mysql" in config
      ? config.mysql
      : "sqlserver" in config
        ? config.sqlserver
        : undefined;
}

function shopifyFormFromConfig(
  form: Extract<ConnectionForm, { kind: "shopify" }>,
  settings: ShopifyConnectorConfig,
): ConnectionForm {
  return {
    ...form,
    shop: settings.shop || "",
    clientId: settings.clientId || "",
    historyStart: settings.historyStart || "",
    sales: !!settings.sales,
  };
}

/**
 * A stored connector's settings as its form, for editing. The credential
 * never comes back from the WFE, so it starts blank: left blank, the WFE keeps
 * the stored one.
 */
export function formFromConfig(
  kind: CredentialKind,
  config?: ConnectorConfig | null,
  secretHint?: string,
): ConnectionForm {
  const form = emptyForm(kind);
  if (!config || configKind(config) !== kind) return form;
  switch (form.kind) {
    case "posthog": {
      const p = (config as { posthog: PostHogConnectorConfig }).posthog;
      return {
        ...form,
        region: p.region === "eu" || p.region === "custom" ? p.region : "us",
        host: p.host || "",
        projectId: p.projectId || "",
        eventDays: String(p.eventDays || 30),
      };
    }
    case "notion":
      return {
        ...form,
        rowsOnly:
          (config as { notion: NotionConnectorConfig }).notion.pages ===
          "NOTION_PAGES_DATABASE_ROWS",
      };
    case "github": {
      const g = (config as { github: GitHubConnectorConfig }).github;
      return {
        ...form,
        repos: (g.repos || []).join("\n"),
        reviewDays: String(g.reviewDays || 90),
      };
    }
    case "databuddy": {
      const d = (config as { databuddy: DatabuddyConnectorConfig }).databuddy;
      return {
        ...form,
        websiteIds: (d.websiteIds || []).join("\n"),
        historyDays: String(d.historyDays || 90),
      };
    }
    case "triple_whale": {
      const tw = (config as { tripleWhale: TripleWhaleConnectorConfig })
        .tripleWhale;
      return {
        ...form,
        shopId: tw.shopId || "",
        currency: tw.currency || "",
        timezone: tw.timezone || "",
        historyStart: tw.historyStart || "",
        campaigns: !!tw.campaigns,
        orderCosts: !!tw.orderCosts,
        adBids: !!tw.adBids,
        reports: !!tw.reports,
      };
    }
    case "klaviyo": {
      const k = (config as { klaviyo: KlaviyoConnectorConfig }).klaviyo;
      return {
        ...form,
        historyStart: k.historyStart || "",
        eventMetricIds: (k.eventMetricIds || []).join("\n"),
        segmentIds: (k.segmentIds || []).join("\n"),
        conversionMetricId: k.conversionMetricId || "",
        predictiveAnalytics: !!k.predictiveAnalytics,
      };
    }
    case "meta_ads": {
      const m = (config as { metaAds: MetaAdsConnectorConfig }).metaAds;
      return {
        ...form,
        adAccountIds: (m.adAccountIds || []).join("\n"),
        historyStart: m.historyStart || "",
        productInsights: !!m.productInsights,
        monthlyInvoices: !!m.monthlyInvoices,
        productMonths: m.productMonths ? String(m.productMonths) : "",
        breakdowns: m.breakdowns || [],
        catalogIds: (m.catalogIds || []).join("\n"),
      };
    }
    case "sevdesk": {
      const sv = (config as { sevdesk: SevdeskConnectorConfig }).sevdesk;
      return sv.files ? { ...form, files: true } : form;
    }
    case "granola":
      return {
        ...form,
        transcripts: !!(config as { granola: GranolaConnectorConfig }).granola
          .transcripts,
      };
    case "slack": {
      const sl = (config as { slack: SlackConnectorConfig }).slack;
      return {
        ...form,
        credential: sl.helixApp ? "app" : "token",
        historyDays: String(sl.historyDays || 90),
      };
    }
    case "google": {
      const g = (config as { google: GoogleWorkspaceConnectorConfig }).google;
      return {
        ...form,
        subject: g.subject || "",
        eventDays: String(g.eventDays || 90),
        folders: g.driveFolders
          ? (g.driveFolders.folderIds || []).join("\n")
          : null,
        pdfSets: !!g.driveFolders?.pdfSetPerFolder,
      };
    }
    case "postgres":
    case "mysql":
    case "sqlserver": {
      const d = databaseOf(config)!;
      return {
        ...form,
        host: d.host || "",
        port: d.port ? String(d.port) : form.port,
        database: d.database || "",
        user: d.user || "",
        schema: DATABASE_DEFAULTS[form.kind].schema ? d.schema || "" : "",
        tls: d.disableTls ? "disable" : "verify",
        ca: d.ca || "",
        cursorColumns: Object.entries(d.cursorColumns || {})
          .map(([table, column]) => `${table} ${column}`)
          .join("\n"),
        cdc: !!d.cdc?.enabled,
        publication: d.cdc?.publication || "",
        serverId: Number(d.cdc?.serverId) || 0,
      };
    }
    case "snowflake": {
      const s = (config as { snowflake: SnowflakeConnectorConfig }).snowflake;
      return {
        ...form,
        account: s.account || "",
        user: s.user || "",
        role: s.role || "",
        warehouse: s.warehouse || "",
        database: s.database || "",
        schemas: (s.schemas || []).join("\n"),
        cursorColumns: Object.entries(s.cursorColumns || {})
          .map(([table, column]) => `${table} ${column}`)
          .join("\n"),
      };
    }
    case "oracle": {
      const o = (config as { oracle: OracleConnectorConfig }).oracle;
      return {
        ...form,
        host: o.host || "",
        port: o.port ? String(o.port) : form.port,
        serviceName: o.serviceName || "",
        user: o.user || "",
        schemas: (o.schemas || []).join("\n"),
        tls: o.disableTls ? "disable" : "verify",
        ca: o.ca || "",
        serverCertDn: o.serverCertDn || "",
        cursorColumns: Object.entries(o.cursorColumns || {})
          .map(([table, column]) => `${table} ${column}`)
          .join("\n"),
      };
    }
    case "redshift": {
      const r = (config as { redshift: RedshiftConnectorConfig }).redshift;
      return {
        ...form,
        host: r.host || "",
        port: r.port ? String(r.port) : "",
        database: r.database || "",
        schema: r.schema || "",
        access: "role" in r ? "role" : "password",
        user: ("password" in r && r.password?.user) || "",
        roleArn: ("role" in r && r.role?.roleArn) || "",
        cursorColumns: Object.entries(r.cursorColumns || {})
          .map(([table, column]) => `${table} ${column}`)
          .join("\n"),
      };
    }
    case "databricks": {
      const d = (config as { databricks: DatabricksConnectorConfig })
        .databricks;
      return {
        ...form,
        workspaceUrl: d.workspaceUrl || "",
        warehouseId: d.warehouseId || "",
        auth: "token" in d ? "token" : "oauth",
        clientId: ("oauth" in d && d.oauth.clientId) || "",
        catalogs: (d.catalogs || []).join("\n"),
        schemas: (d.schemas || []).join("\n"),
        cursorColumns: Object.entries(d.cursorColumns || {})
          .map(([table, column]) => `${table} ${column}`)
          .join("\n"),
      };
    }
    case "sap_hana": {
      const h = (config as { sapHana: SapHanaConnectorConfig }).sapHana;
      return {
        ...form,
        host: h.host || "",
        port: h.port ? String(h.port) : form.port,
        user: h.user || "",
        schemas: (h.schemas || []).join("\n"),
        tls: h.disableTls ? "disable" : "verify",
        ca: h.ca || "",
        cursorColumns: Object.entries(h.cursorColumns || {})
          .map(([table, column]) => `${table} ${column}`)
          .join("\n"),
      };
    }
    case "bigquery": {
      const b = (config as { bigquery: BigQueryConnectorConfig }).bigquery;
      return {
        ...form,
        project: b.project || "",
        datasets: (b.datasets || []).join("\n"),
        cursorColumns: Object.entries(b.cursorColumns || {})
          .map(([table, column]) => `${table} ${column}`)
          .join("\n"),
      };
    }
    case "clickhouse": {
      const c = (config as { clickhouse: ClickHouseConnectorConfig })
        .clickhouse;
      return {
        ...form,
        host: c.host || "",
        port: c.port ? String(c.port) : "",
        user: c.user || "",
        databases: (c.databases || []).join("\n"),
        tls: c.disableTls ? "disable" : "verify",
        ca: c.ca || "",
        cursorColumns: Object.entries(c.cursorColumns || {})
          .map(([table, column]) => `${table} ${column}`)
          .join("\n"),
        keyColumns: Object.entries(c.keyColumns || {})
          .map(([table, key]) => `${table} ${(key.columns || []).join(", ")}`)
          .join("\n"),
      };
    }
    case "mongodb": {
      const m = (config as { mongodb: MongoDBConnectorConfig }).mongodb;
      return {
        ...form,
        connectionString: m.connectionString || "",
        databases: (m.databases || []).join("\n"),
        cursorFields: Object.entries(m.cursorFields || {})
          .map(([table, field]) => `${table} ${field}`)
          .join("\n"),
        sampleSize: m.sampleSize ? String(m.sampleSize) : "",
        ca: m.ca || "",
      };
    }
    case "rest":
      return {
        ...form,
        definitionJson:
          "rest" in config ? config.rest.definitionJson || "" : "",
      };
    case "convex": {
      const c = (config as { convex: ConvexConnectorConfig }).convex;
      return { ...form, deploymentUrl: c.deploymentUrl || "" };
    }
    case "shopify":
      return shopifyFormFromConfig(
        form,
        (config as { shopify: ShopifyConnectorConfig }).shopify,
      );
    case "microsoft_ads": {
      if (!("microsoftAds" in config)) return form;
      const {
        clientId = "",
        customerId = "",
        accountId = "",
        historyStart = "",
      } = config.microsoftAds;
      return { ...form, clientId, customerId, accountId, historyStart };
    }
    case "google_ads": {
      const g = (config as { googleAds: GoogleAdsConnectorConfig }).googleAds;
      return {
        ...form,
        // The config never says how it signs in; the WFE's hint names an
        // OAuth client ("OAuth client …1234") and a key by its account.
        auth: secretHint?.startsWith("OAuth client") ? "oauth" : "key",
        loginCustomerId: g.loginCustomerId
          ? googleAdsCustomer(g.loginCustomerId)
          : "",
        customerIds: (g.customerIds || []).map(googleAdsCustomer).join("\n"),
        historyStart: g.historyStart || "",
        recentDays: String(g.recentDays || 90),
      };
    }
    case "s3": {
      const s = (config as { s3: S3ConnectorConfig }).s3,
        keys = "keys" in s ? s.keys : undefined;
      return {
        ...form,
        bucket: s.bucket || "",
        prefix: s.prefix || "",
        region: s.region || "",
        access: keys ? "keys" : "role",
        roleArn: ("role" in s && s.role?.roleArn) || "",
        accessKeyId: keys?.accessKeyId || "",
        endpoint: keys?.endpoint || "",
      };
    }
    case "paypal":
      return paypalForm(form, config);
    case "amazon_seller": {
      const a = (config as { amazonSeller: AmazonSellerConnectorConfig })
        .amazonSeller;
      return {
        ...form,
        region: isAmazonRegion(a.region) ? a.region : "na",
        marketplaces: a.marketplaceIds || [],
        clientId: a.clientId || "",
        extraTables: a.extraTables || [],
        reportMonths: a.reportMonths ? String(a.reportMonths) : "",
        historyStart: a.historyStart || "",
      };
    }
    case "ebay": {
      const e = (config as { ebay: EbayConnectorConfig }).ebay;
      return {
        ...form,
        clientId: e.clientId || "",
        historyStart: e.historyStart || "",
      };
    }
    case "salesforce": {
      const sf = (config as { salesforce: SalesforceConnectorConfig })
        .salesforce;
      return {
        ...form,
        myDomain: sf.myDomain || "",
        consumerKey: sf.consumerKey || "",
      };
    }
    case "dealhub": {
      const d = (config as { dealhub: DealhubConnectorConfig }).dealhub,
        instance = dealhubInstanceOf(d.host || "");
      return {
        ...form,
        instance,
        host: instance === "other" ? d.host || "" : "",
        clientId: d.clientId || "",
      };
    }
    case "atlassian": {
      const a = (config as { atlassian: AtlassianConnectorConfig }).atlassian;
      return {
        ...form,
        site: a.siteUrl || "",
        email: a.email || "",
        jira: !!a.jira,
        confluence: !!a.confluence,
        projects: (a.projectKeys || []).join("\n"),
        spaces: (a.spaceKeys || []).join("\n"),
      };
    }
    case "microsoft365": {
      const m = (config as { microsoft365: Microsoft365ConnectorConfig })
        .microsoft365;
      return {
        ...form,
        tenantId: m.tenantId || "",
        clientId: m.clientId || "",
        sites: (m.sites || []).join("\n"),
        oneDrive: !!m.oneDrive,
        teams: !!m.teams,
      };
    }
    case "powerbi": {
      const p = (config as { powerbi: PowerBIConnectorConfig }).powerbi;
      return {
        ...form,
        tenantId: p.tenantId || "",
        clientId: p.clientId || "",
        workspaces: (p.workspaces || []).join("\n"),
      };
    }
    default:
      return form;
  }
}

/**
 * The repositories a GitHub form names, as owner/name in the order typed:
 * one per line or comma-separated, a pasted github.com URL read as its
 * repository. The WFE checks each and drops repeats.
 *
 * @example
 * githubRepos("acme/api\nhttps://github.com/acme/web.git, "); // ["acme/api", "acme/web"]
 */
export function githubRepos(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .filter(Boolean)
    .map((r) =>
      r
        .replace(/^(?:https?:\/\/)?(?:www\.)?github\.com\//i, "")
        .replace(/(?:\.git)?\/*$/, ""),
    );
}

/**
 * The Drive folder ids a Google Workspace form names, in the order typed,
 * each once: one per line or comma-separated, each a folder's id or its
 * link (…/folders/<id>, as Drive's address bar and Share give it, or
 * …?id=<id>). Anything else is kept as typed, for the WFE to refuse.
 *
 * @example
 * driveFolderIds("https://drive.google.com/drive/u/0/folders/1AbC?usp=sharing\n1AbC, 0ADrv"); // ["1AbC", "0ADrv"]
 */
export function driveFolderIds(text: string): string[] {
  const ids = text
    .split(/[\s,]+/)
    .filter(Boolean)
    .map(
      (entry) =>
        /\/folders\/([\w-]+)/.exec(entry)?.[1] ??
        /[?&]id=([\w-]+)/.exec(entry)?.[1] ??
        entry,
    );
  return [...new Set(ids)];
}

/**
 * A Google Workspace config's Drive folders from a form's: none when it
 * reads every file, else the ids it names, even none, which the WFE
 * refuses rather than reading every file, and whether each has a PDF set of
 * its own.
 *
 * @example
 * driveFolders({ folders: null, pdfSets: true }); // {}
 * driveFolders({ folders: "1AbC", pdfSets: true }); // { driveFolders: { folderIds: ["1AbC"], pdfSetPerFolder: true } }
 */
export function driveFolders({
  folders,
  pdfSets,
}: {
  folders: string | null;
  pdfSets: boolean;
}): { driveFolders?: { folderIds: string[]; pdfSetPerFolder: boolean } } {
  return folders === null
    ? {}
    : {
        driveFolders: {
          folderIds: driveFolderIds(folders),
          pdfSetPerFolder: pdfSets,
        },
      };
}

/**
 * The most Drive folders that may have a PDF set each (the WFE's
 * maxGooglePDFSets): with the connection's other sets, what one ontology
 * can read.
 */
export const MAX_DRIVE_PDF_SETS = 16;

/**
 * The website ids a Databuddy form names, in the order typed: one per line
 * or comma-separated. The WFE drops repeats.
 *
 * @example
 * databuddyWebsites("web_a\n web_b, "); // ["web_a", "web_b"]
 */
export function databuddyWebsites(text: string): string[] {
  return text.split(/[\s,]+/).filter(Boolean);
}

/**
 * The cursor columns a Snowflake, Oracle, Databricks, SAP HANA, SQL Server or
 * ClickHouse form names, or a MongoDB form's cursor fields: a line per table
 * (Snowflake's, Oracle's and SAP HANA's SCHEMA.TABLE, Databricks'
 * CATALOG.SCHEMA.TABLE, SQL Server's table in the schema, ClickHouse's
 * DATABASE.TABLE, MongoDB's DATABASE.COLLECTION, BigQuery's DATASET.TABLE or
 * PROJECT:DATASET.TABLE) and then the column, apart by spaces, a colon or an
 * equals sign; the table's name may hold spaces and colons, the column's
 * none. A line without both is left out; the WFE checks the rest.
 *
 * @example
 * parseCursorColumns("SALES.ORDERS UPDATED_AT\nsales.Line Items: id\nnope");
 * // { "SALES.ORDERS": "UPDATED_AT", "sales.Line Items": "id" }
 */
export function parseCursorColumns(text: string): Record<string, string> {
  return Object.fromEntries(
    text
      .split("\n")
      .map((line) => line.trim().match(/^(.+?)\s*(?:[:=]\s*|\s+)([^\s:=]+)$/))
      .filter((m) => m !== null)
      .map((m) => [m[1], m[2]]),
  );
}

/**
 * The project a pasted service account JSON key belongs to, which a
 * BigQuery connection reads when its form names none; "" for anything else.
 *
 * @example
 * keyProject('{"type":"service_account","project_id":"acme"}'); // "acme"
 */
export function keyProject(key: string): string {
  try {
    const parsed: unknown = JSON.parse(key);
    return isRecord(parsed) && typeof parsed.project_id === "string"
      ? parsed.project_id.trim()
      : "";
  } catch {
    return "";
  }
}

/**
 * The key columns a ClickHouse form names: a line per DATABASE.TABLE and
 * its columns, the table apart from them by spaces, a colon or an equals
 * sign, the columns by commas or spaces. A line without both is left out;
 * the WFE checks the rest.
 *
 * @example
 * parseKeyColumns("shop.events: id, at\nshop.orders id\nnope");
 * // { "shop.events": { columns: ["id", "at"] }, "shop.orders": { columns: ["id"] } }
 */
export function parseKeyColumns(
  text: string,
): Record<string, { columns: string[] }> {
  return Object.fromEntries(
    text
      .split("\n")
      .map((line) => /^\s*([^\s:=]+)\s*[:=]?\s*(.*)$/.exec(line))
      .map(
        (m) =>
          [
            m?.[1] || "",
            (m?.[2] || "").split(/[\s,]+/).filter(Boolean),
          ] as const,
      )
      .filter(([table, columns]) => table && columns.length)
      .map(([table, columns]) => [table, { columns }]),
  );
}

/**
 * Who a MongoDB connection string signs in as: no one (a server without
 * sign-in), a user whose password is entered apart, or a user with the
 * password in the string (user:password before the last @ ahead of its
 * options).
 *
 * @example
 * mongodbSignIn("mongodb+srv://ada:s3cret@cluster0.abcde.mongodb.net/"); // "password"
 * mongodbSignIn("mongodb://ada@db.example.com/"); // "user"
 * mongodbSignIn("mongodb://db.example.com/shop"); // "none"
 */
export function mongodbSignIn(text: string): "none" | "user" | "password" {
  const userinfo = /^mongodb(?:\+srv)?:\/\/([^?]*)@/i.exec(text.trim())?.[1];
  if (!userinfo || userinfo.includes("/")) return "none";
  return /^[^:]+:./.test(userinfo) ? "password" : "user";
}

/**
 * The host a MongoDB connection string names first, for a connection's
 * name: its first host without the port, or a mongodb+srv:// name; "" for
 * anything else.
 *
 * @example
 * mongodbHost("mongodb+srv://ada:pw@cluster0.abcde.mongodb.net/?appName=x"); // "cluster0.abcde.mongodb.net"
 * mongodbHost("mongodb://a.example.com:27018,b.example.com/shop"); // "a.example.com"
 */
export function mongodbHost(text: string): string {
  const m = /^mongodb(?:\+srv)?:\/\/([^/?]*)/i.exec(text.trim());
  if (!m) return "";
  const hosts = m[1]!.slice(m[1]!.lastIndexOf("@") + 1),
    first = hosts.split(",")[0]!;
  return first.startsWith("[")
    ? first.slice(0, first.indexOf("]") + 1)
    : first.replace(/:\d*$/, "").toLowerCase();
}

/** Amazon's selling regions, as the Selling Partner API names them. */
// META_ADS_BREAKDOWNS are the more insights breakdowns a Meta Ads
// connection may read, each a table of its own, in the backend's order.
export const META_ADS_BREAKDOWNS = [
  { value: "region", label: "Region", table: "ad_insights_region_daily" },
  {
    value: "device_platform",
    label: "Device platform",
    table: "ad_insights_device_platform_daily",
  },
  {
    value: "impression_device",
    label: "Impression device",
    table: "ad_insights_impression_device_daily",
  },
  { value: "hourly", label: "Hour of day", table: "ad_insights_hourly" },
] as const;

export const AMAZON_REGIONS = {
  na: "North America and Brazil",
  eu: "Europe, Middle East, India and Africa",
  fe: "Far East",
} as const;
export type AmazonRegion = keyof typeof AMAZON_REGIONS;
export const isAmazonRegion = (r?: string): r is AmazonRegion =>
  !!r && Object.hasOwn(AMAZON_REGIONS, r);

/**
 * Each region's marketplaces, `[id, country]`, as the backend's table and
 * Amazon's marketplace-ids page list them.
 */
export const AMAZON_MARKETPLACES: Record<
  AmazonRegion,
  readonly (readonly [string, string])[]
> = {
  na: [
    ["ATVPDKIKX0DER", "United States"],
    ["A2EUQ1WTGCTBG2", "Canada"],
    ["A1AM78C64UM0Y8", "Mexico"],
    ["A2Q3Y263D00KWC", "Brazil"],
  ],
  eu: [
    ["A1F83G8C2ARO7P", "United Kingdom"],
    ["A1PA6795UKMFR9", "Germany"],
    ["A13V1IB3VIYZZH", "France"],
    ["APJ6JRA9NG5V4", "Italy"],
    ["A1RKKUPIHCS9HS", "Spain"],
    ["A1805IZSGTT6HS", "Netherlands"],
    ["AMEN7PMS3EDWL", "Belgium"],
    ["A28R8C7NBKEWEA", "Ireland"],
    ["A2NODRKZP88ZB9", "Sweden"],
    ["A1C3SOZRARQ6R3", "Poland"],
    ["A33AVAJ2PDY3EV", "Turkey"],
    ["A2VIGQ35RCS4UG", "United Arab Emirates"],
    ["A17E79C6D8DWNP", "Saudi Arabia"],
    ["ARBP9OOSHTCHU", "Egypt"],
    ["A21TJRUUN4KGV", "India"],
    ["AE08WJ6YKNBMC", "South Africa"],
  ],
  fe: [
    ["A1VC38T7YXB528", "Japan"],
    ["A39IBJ37TRP1C6", "Australia"],
    ["A19VAU5U5O7RUS", "Singapore"],
  ],
};

/**
 * An Amazon seller connection in a line: its region and marketplaces by
 * country, or every one.
 *
 * @example
 * amazonSummary({ region: "eu", marketplaceIds: ["A1PA6795UKMFR9"] }); // "EU · Germany"
 * amazonSummary({ region: "na" }); // "NA · every marketplace"
 */
export function amazonSummary(a: AmazonSellerConnectorConfig): string {
  const region = isAmazonRegion(a.region) ? a.region : undefined,
    ids = a.marketplaceIds || [],
    names = ids.map(
      (id) =>
        (region && AMAZON_MARKETPLACES[region].find(([m]) => m === id)?.[1]) ||
        id,
    );
  return [
    (a.region || "").toUpperCase(),
    names.length > 3
      ? `${names.length} marketplaces`
      : names.join(", ") || "every marketplace",
  ]
    .filter(Boolean)
    .join(" · ");
}

/**
 * The Amazon tables an owner may add (amazon_seller.go's optional tables),
 * in its order: each its name, its words, and how a report stream covers
 * time (dated: a report a month of its last report months; snapshot: what
 * Amazon reports now; none: no report).
 */
export const AMAZON_OPTIONAL_TABLES = [
  [
    "transaction_breakdowns",
    "Fee breakdowns",
    "Each transaction's fees and charges, a row each",
    "none",
  ],
  [
    "fba_fee_estimates",
    "FBA fee estimates",
    "Each SKU's estimated referral and fulfilment fees",
    "snapshot",
  ],
  [
    "fba_inventory_ledger",
    "FBA inventory ledger",
    "Each day's stock and movements by country, SKU and disposition",
    "dated",
  ],
  [
    "storage_fees",
    "Storage fees",
    "Monthly storage fees by FNSKU and fulfilment centre",
    "dated",
  ],
  [
    "long_term_storage_fees",
    "Long-term storage fees",
    "Aged inventory surcharges by SKU and month",
    "dated",
  ],
  [
    "storage_overage_fees",
    "Storage overage fees",
    "Fees for storage over the account's limit",
    "dated",
  ],
  [
    "reimbursements",
    "Reimbursements",
    "Lost, damaged and refunded inventory Amazon paid for",
    "dated",
  ],
  [
    "removal_orders",
    "Removal orders",
    "Removal and disposal orders, by SKU",
    "dated",
  ],
  [
    "removal_shipments",
    "Removal shipments",
    "What removal orders shipped, with tracking",
    "dated",
  ],
  [
    "stranded_inventory",
    "Stranded inventory",
    "Inventory without an active offer",
    "snapshot",
  ],
  [
    "replacements",
    "Replacements",
    "Replacement shipments (North America and India only)",
    "dated",
  ],
  [
    "seller_feedback",
    "Seller feedback",
    "Buyers' ratings and comments",
    "dated",
  ],
  [
    "seller_performance",
    "Seller performance",
    "Order defect, late shipment and cancellation rates, A-to-z claims and chargebacks",
    "snapshot",
  ],
  [
    "vat_transactions",
    "VAT transactions",
    "Each movement's tax country, VAT rate and invoice number, for all your stores in Europe, the UK, Saudi Arabia and the UAE, whichever marketplaces you choose",
    "dated",
  ],
] as const;

/**
 * Whether an optional Amazon table is a dated report stream, which reads a
 * report a month.
 *
 * @example
 * amazonDated("storage_fees"); // true
 * amazonDated("seller_performance"); // false
 */
export function amazonDated(table: string): boolean {
  return AMAZON_OPTIONAL_TABLES.some(
    ([t, , , span]) => t === table && span === "dated",
  );
}

/**
 * A Google Ads customer ID as Google Ads shows it, 123-456-7890; anything
 * that isn't 10 digits stays as it was.
 *
 * @example
 * googleAdsCustomer("1234567890"); // "123-456-7890"
 * googleAdsCustomer("12-34"); // "12-34"
 */
export function googleAdsCustomer(id: string): string {
  return id.replace(/^(\d{3})(\d{3})(\d{4})$/, "$1-$2-$3");
}

/**
 * A Convex deployment URL's host, in lower case, for a connection's name and
 * line; "" for none.
 *
 * @example
 * convexHost(" https://Happy-Otter-123.convex.cloud/ "); // "happy-otter-123.convex.cloud"
 * convexHost("convex.example.com:8443"); // "convex.example.com:8443"
 */
export function convexHost(text: string): string {
  return (
    /^(?:https?:\/\/)?([^/?#@\s]+)/i.exec(text.trim())?.[1]?.toLowerCase() || ""
  );
}

/**
 * A Shopify store's name, from what a person typed: its bare name, its
 * myshopify.com domain, or a URL of it or of its admin
 * (admin.shopify.com/store/<name>); "" for anything else, such as a custom
 * domain. The WFE checks it again.
 *
 * @example
 * shopifyStore(" Acme "); // "acme"
 * shopifyStore("https://acme.myshopify.com/admin"); // "acme"
 * shopifyStore("admin.shopify.com/store/acme/orders"); // "acme"
 * shopifyStore("shop.acme.com"); // ""
 */
export function shopifyStore(text: string): string {
  const typed = text.trim().toLowerCase(),
    host = /^(?:https:\/\/)?([^/?#\s]+)(\/[^?#\s]*)?/.exec(typed),
    name =
      !host || /[@:]/.test(host[1]!)
        ? ""
        : host[1] === "admin.shopify.com"
          ? (/^\/store\/([^/]+)/.exec(host[2] || "")?.[1] ?? "")
          : host[1]!.includes(".")
            ? (/^(.+)\.myshopify\.com$/.exec(host[1]!)?.[1] ?? "")
            : host[1]!;
  return /^[a-z0-9][a-z0-9-]{0,61}$/.test(name) ? name : "";
}

/** DealHub's datacenters' hosts, as its support names them. */
export const DEALHUB_HOSTS = {
  us: "service-us2.dealhub.io",
  eu: "service-eu2.dealhub.io",
  api: "api.dealhub.io",
} as const;
export type DealhubInstance = keyof typeof DEALHUB_HOSTS | "other";

/**
 * A DealHub host, from what a person typed: a <name>.dealhub.io host or
 * any https URL on it, a bare name taken as one under dealhub.io; "" for
 * anything else. The WFE checks it again (dealhub.go's dealhubHost).
 *
 * @example
 * dealhubHost("https://Acme-Sandbox.dealhub.io/quotes"); // "acme-sandbox.dealhub.io"
 * dealhubHost("dealhub.example.com"); // ""
 * dealhubHost("api.dealhub.io:443"); // ""
 */
export function dealhubHost(text: string): string {
  let typed = text.trim().toLowerCase();
  if (!typed) return "";
  if (!typed.includes("://")) typed = "https://" + typed;
  // A typed port, even https's own 443, which URL drops, as dealhub.go refuses it.
  if (/^[^:]*:\/\/[^/?#]*:\d*(?:[/?#]|$)/.test(typed)) return "";
  try {
    const u = new URL(typed);
    return u.protocol === "https:" &&
      !u.username &&
      !u.port &&
      /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.dealhub\.io$/.test(u.hostname)
      ? u.hostname
      : "";
  } catch {
    return "";
  }
}

/**
 * The instance a stored host is: one of DealHub's datacenters, else
 * "other".
 *
 * @example
 * dealhubInstanceOf("service-eu2.dealhub.io"); // "eu"
 * dealhubInstanceOf("acme-sandbox.dealhub.io"); // "other"
 */
export function dealhubInstanceOf(host: string): DealhubInstance {
  return (
    (Object.keys(DEALHUB_HOSTS) as (keyof typeof DEALHUB_HOSTS)[]).find(
      (k) => DEALHUB_HOSTS[k] === host,
    ) ?? "other"
  );
}

/**
 * An Atlassian site's name, from what a person typed: its bare name, its
 * host, or any URL on it; "" for anything that is no Cloud site. The WFE
 * checks it again.
 *
 * @example
 * atlassianSite("https://Acme.atlassian.net/jira/software"); // "acme"
 */
export function atlassianSite(text: string): string {
  const typed = text.trim().toLowerCase();
  const host = typed.includes("://")
    ? typed.replace(/^[a-z]+:\/\//, "").split(/[/?#]/)[0]!
    : typed.split(/[/?#]/)[0]!;
  return (
    /^([a-z0-9][a-z0-9-]{0,62})(?:\.atlassian\.net)?$/.exec(host)?.[1] || ""
  );
}

/**
 * A new connection's create request. Off `automatic`, it is manual only from
 * the start (sync_every_seconds -1): no scheduled sync comes before someone
 * presses Sync now, and the form starts none.
 *
 * @example
 * newConnection("Billing", { stripe: { apiKey: "sk_test_1" } }, false);
 * // { name: "Billing", config: { stripe: … }, syncEverySeconds: "-1" }
 */
export const newConnection = (
  name: string,
  config: ConnectorConfig,
  automatic: boolean,
): CreateConnectorRequest => ({
  name,
  config,
  ...(automatic ? {} : { syncEverySeconds: "-1" }),
});

/**
 * The config a form sends to test, create or update a connector. `tables`
 * is the database or S3 sync selection; empty means every table. Blank
 * optional fields are left for the WFE's defaults.
 *
 * @example
 * toConfig({ kind: "stripe", apiKey: " sk_test_1 " }); // { stripe: { apiKey: "sk_test_1" } }
 */
export function toConfig(
  form: ConnectionForm,
  tables: string[] = [],
): ConnectorConfig {
  switch (form.kind) {
    case "stripe":
      return { stripe: { apiKey: form.apiKey.trim() } };
    case "mollie":
      return { mollie: { apiKey: form.apiKey.trim() } };
    case "workos":
      return { workos: { apiKey: form.apiKey.trim() } };
    case "linear":
      return { linear: { apiKey: form.apiKey.trim() } };
    case "calcom":
      return { calcom: { apiKey: form.apiKey.trim() } };
    case "attio":
      return { attio: { apiKey: form.apiKey.trim() } };
    case "hubspot":
      return { hubspot: { apiKey: form.apiKey.trim() } };
    case "shopify":
      return {
        shopify: {
          shop: form.shop.trim(),
          clientId: form.clientId.trim(),
          apiKey: form.apiKey.trim(),
          historyStart: form.historyStart.trim(),
          sales: form.sales,
        },
      };
    case "klaviyo":
      return {
        klaviyo: {
          apiKey: form.apiKey.trim(),
          historyStart: form.historyStart.trim(),
          eventMetricIds: form.eventMetricIds.split(/[\s,]+/).filter(Boolean),
          segmentIds: form.segmentIds.split(/[\s,]+/).filter(Boolean),
          conversionMetricId: form.conversionMetricId.trim(),
          predictiveAnalytics: form.predictiveAnalytics,
        },
      };
    case "triple_whale":
      return {
        tripleWhale: {
          apiKey: form.apiKey.trim(),
          shopId: form.shopId.trim(),
          currency: form.currency.trim().toUpperCase(),
          timezone: form.timezone.trim(),
          ...(form.historyStart ? { historyStart: form.historyStart } : {}),
          ...(form.campaigns ? { campaigns: true } : {}),
          ...(form.orderCosts ? { orderCosts: true } : {}),
          ...(form.adBids ? { adBids: true } : {}),
          ...(form.reports ? { reports: true } : {}),
        },
      };
    case "sevdesk":
      return {
        sevdesk: {
          apiKey: form.apiKey.trim(),
          ...(tables.length ? { tables } : {}),
          ...(form.files ? { files: true } : {}),
        },
      };
    case "dealhub":
      return {
        dealhub: {
          host:
            form.instance === "other"
              ? form.host.trim()
              : form.instance
                ? DEALHUB_HOSTS[form.instance]
                : "",
          clientId: form.clientId.trim(),
          clientSecret: form.clientSecret.trim(),
        },
      };
    case "apollo":
      return { apollo: { apiKey: form.apiKey.trim() } };
    case "rest":
      return {
        rest: {
          definitionJson: form.definitionJson.trim(),
          credential: form.apiKey,
        },
      };
    case "granola":
      return {
        granola: {
          apiKey: form.apiKey.trim(),
          transcripts: form.transcripts,
        },
      };
    case "slack": {
      const historyDays = Number(form.historyDays) || 0;
      return form.credential === "token"
        ? { slack: { botToken: form.botToken.trim(), historyDays } }
        : form.noticeVersion
          ? {
              slack: {
                historyDays,
                helixApp: { noticeVersion: form.noticeVersion },
              },
            }
          : { slack: { historyDays } };
    }
    case "notion":
      return {
        notion: { token: form.token.trim(), ...notionChoice(form, tables) },
      };
    case "google":
      return {
        google: {
          serviceAccountKey: form.serviceAccountKey.trim(),
          subject: form.subject.trim(),
          eventDays: Number(form.eventDays) || 0,
          ...driveFolders(form),
        },
      };
    case "atlassian":
      return {
        atlassian: {
          siteUrl: form.site.trim(),
          email: form.email.trim(),
          apiToken: form.apiToken.trim(),
          jira: form.jira,
          confluence: form.confluence,
          // Keys only for a product that is on: the WFE refuses the others.
          ...(form.jira
            ? { projectKeys: form.projects.split(/[\s,]+/).filter(Boolean) }
            : {}),
          ...(form.confluence
            ? { spaceKeys: form.spaces.split(/[\s,]+/).filter(Boolean) }
            : {}),
        },
      };
    case "databuddy":
      return {
        databuddy: {
          apiKey: form.apiKey.trim(),
          websiteIds: databuddyWebsites(form.websiteIds),
          historyDays: Number(form.historyDays) || 0,
        },
      };
    case "meta_ads": {
      const historyStart = form.historyStart.trim();
      return {
        metaAds: {
          apiKey: form.apiKey.trim(),
          adAccountIds: form.adAccountIds.split(/[\s,]+/).filter(Boolean),
          ...(historyStart ? { historyStart } : {}),
          ...(form.productInsights ? { productInsights: true } : {}),
          monthlyInvoices: form.monthlyInvoices,
          ...(form.productInsights && Number(form.productMonths) > 2
            ? { productMonths: Number(form.productMonths) }
            : {}),
          ...(form.breakdowns.length
            ? {
                breakdowns: META_ADS_BREAKDOWNS.map((b) => b.value).filter(
                  (b) => form.breakdowns.includes(b),
                ),
              }
            : {}),
          catalogIds: form.catalogIds.split(/[\s,]+/).filter(Boolean),
        },
      };
    }
    case "github":
      return {
        github: {
          token: form.token.trim(),
          repos: githubRepos(form.repos),
          reviewDays: Number(form.reviewDays) || 0,
        },
      };
    case "posthog":
      return {
        posthog: {
          apiKey: form.apiKey.trim(),
          region: form.region,
          ...(form.region === "custom" ? { host: form.host.trim() } : {}),
          ...(form.projectId.trim()
            ? { projectId: form.projectId.trim() }
            : {}),
          eventDays: Number(form.eventDays) || 0,
        },
      };
    case "postgres":
    case "mysql":
    case "sqlserver": {
      const cursorColumns =
        form.kind === "sqlserver" ? parseCursorColumns(form.cursorColumns) : {};
      const db: DatabaseConnectorConfig = {
        host: form.host.trim(),
        port: Number(form.port) || 0,
        database: form.database.trim(),
        user: form.user.trim(),
        // Sent byte for byte: a password may start or end with spaces.
        password: form.password,
        ...(DATABASE_DEFAULTS[form.kind].schema && form.schema.trim()
          ? { schema: form.schema.trim() }
          : {}),
        ...(tables.length ? { tables } : {}),
        ...(form.tls === "disable" ? { disableTls: true } : {}),
        ...(form.ca.trim() ? { ca: form.ca } : {}),
        ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
        ...(form.cdc && cdcMethod(form)
          ? {
              cdc: {
                enabled: true,
                ...(form.kind === "postgres" && form.publication.trim()
                  ? { publication: form.publication.trim() }
                  : {}),
                ...(form.kind === "mysql" && form.serverId
                  ? { serverId: form.serverId }
                  : {}),
              },
            }
          : {}),
      };
      return form.kind === "postgres"
        ? { postgres: db }
        : form.kind === "mysql"
          ? { mysql: db }
          : { sqlserver: db };
    }
    case "snowflake": {
      const schemas = form.schemas.split(/[\s,]+/).filter(Boolean),
        cursorColumns = parseCursorColumns(form.cursorColumns),
        role = form.role.trim();
      return {
        snowflake: {
          account: form.account.trim(),
          user: form.user.trim(),
          privateKey: form.privateKey.trim(),
          ...(role ? { role } : {}),
          warehouse: form.warehouse.trim(),
          database: form.database.trim(),
          ...(schemas.length ? { schemas } : {}),
          ...(tables.length ? { tables } : {}),
          ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
        },
      };
    }
    case "oracle": {
      const schemas = form.schemas.split(/[\s,]+/).filter(Boolean),
        cursorColumns = parseCursorColumns(form.cursorColumns),
        verify = form.tls === "verify";
      return {
        oracle: {
          host: form.host.trim(),
          port: Number(form.port) || 0,
          serviceName: form.serviceName.trim(),
          user: form.user.trim(),
          // Sent byte for byte: a password may start or end with spaces.
          password: form.password,
          ...(schemas.length ? { schemas } : {}),
          ...(tables.length ? { tables } : {}),
          ...(verify ? {} : { disableTls: true }),
          ...(verify && form.ca.trim() ? { ca: form.ca } : {}),
          ...(verify && form.serverCertDn.trim()
            ? { serverCertDn: form.serverCertDn.trim() }
            : {}),
          ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
        },
      };
    }
    case "redshift": {
      const schema = form.schema.trim(),
        cursorColumns = parseCursorColumns(form.cursorColumns);
      const redshift: RedshiftConnectorConfig = {
        host: form.host.trim(),
        port: Number(form.port) || 0,
        database: form.database.trim(),
        ...(schema ? { schema } : {}),
        ...(tables.length ? { tables } : {}),
        ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
        ...(form.access === "role"
          ? { role: { roleArn: form.roleArn.trim() } }
          : // Sent byte for byte: a password may start or end with spaces.
            { password: { user: form.user.trim(), password: form.password } }),
      };
      return { redshift };
    }
    case "databricks": {
      const list = (text: string) => text.split(/[\s,]+/).filter(Boolean),
        catalogs = list(form.catalogs),
        schemas = list(form.schemas),
        cursorColumns = parseCursorColumns(form.cursorColumns);
      const databricks: DatabricksConnectorConfig = {
        workspaceUrl: form.workspaceUrl.trim(),
        warehouseId: form.warehouseId.trim(),
        catalogs,
        ...(schemas.length ? { schemas } : {}),
        ...(tables.length ? { tables } : {}),
        ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
        ...(form.auth === "oauth"
          ? {
              oauth: {
                clientId: form.clientId.trim(),
                clientSecret: form.clientSecret.trim(),
              },
            }
          : { token: { token: form.token.trim() } }),
      };
      return { databricks };
    }
    case "sap_hana": {
      const schemas = form.schemas.split(/[\s,]+/).filter(Boolean),
        cursorColumns = parseCursorColumns(form.cursorColumns),
        disableTls = form.tls === "disable";
      return {
        sapHana: {
          host: form.host.trim(),
          port: Number(form.port) || 0,
          user: form.user.trim(),
          // Sent byte for byte: a password may start or end with spaces.
          password: form.password,
          ...(schemas.length ? { schemas } : {}),
          ...(tables.length ? { tables } : {}),
          ...(disableTls ? { disableTls } : {}),
          ...(!disableTls && form.ca.trim() ? { ca: form.ca } : {}),
          ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
        },
      };
    }
    case "bigquery": {
      const datasets = form.datasets.split(/[\s,]+/).filter(Boolean),
        cursorColumns = parseCursorColumns(form.cursorColumns),
        project = form.project.trim();
      return {
        bigquery: {
          serviceAccountKey: form.serviceAccountKey.trim(),
          ...(project ? { project } : {}),
          ...(datasets.length ? { datasets } : {}),
          ...(tables.length ? { tables } : {}),
          ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
        },
      };
    }
    case "clickhouse": {
      const databases = form.databases.split(/[\s,]+/).filter(Boolean),
        cursorColumns = parseCursorColumns(form.cursorColumns),
        keyColumns = parseKeyColumns(form.keyColumns);
      return {
        clickhouse: {
          host: form.host.trim(),
          port: Number(form.port) || 0,
          user: form.user.trim(),
          // Sent byte for byte: a password may start or end with spaces.
          password: form.password,
          ...(databases.length ? { databases } : {}),
          ...(tables.length ? { tables } : {}),
          ...(form.tls === "disable" ? { disableTls: true } : {}),
          ...(form.tls === "verify" && form.ca.trim() ? { ca: form.ca } : {}),
          ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
          ...(Object.keys(keyColumns).length ? { keyColumns } : {}),
        },
      };
    }
    case "mongodb": {
      // A password is kept byte for byte, as a database's.
      const databases = form.databases.split(/[\s,]+/).filter(Boolean),
        cursorFields = parseCursorColumns(form.cursorFields),
        sampleSize = Number(form.sampleSize) || 0,
        ca = form.ca.trim();
      return {
        mongodb: {
          connectionString: form.connectionString.trim(),
          ...(form.password ? { password: form.password } : {}),
          ...(databases.length ? { databases } : {}),
          ...(tables.length ? { tables } : {}),
          ...(Object.keys(cursorFields).length ? { cursorFields } : {}),
          ...(sampleSize ? { sampleSize } : {}),
          ...(ca ? { ca } : {}),
        },
      };
    }
    case "convex":
      return {
        convex: {
          deploymentUrl: form.deploymentUrl.trim(),
          apiKey: form.apiKey.trim(),
          ...(tables.length ? { tables } : {}),
        },
      };
    case "microsoft_ads": {
      const client_secret = form.clientSecret.trim(),
        refresh_token = form.refreshToken.trim(),
        developer_token = form.developerToken.trim();
      return {
        microsoftAds: {
          clientId: form.clientId.trim(),
          customerId: form.customerId.trim(),
          accountId: form.accountId.trim(),
          ...(form.historyStart ? { historyStart: form.historyStart } : {}),
          ...(client_secret || refresh_token || developer_token
            ? {
                credentialsJson: JSON.stringify({
                  client_secret,
                  refresh_token,
                  developer_token,
                }),
              }
            : {}),
        },
      };
    }
    case "google_ads": {
      // An OAuth grant is sent whole or not at all: a blank one keeps the
      // stored credential, and the form requires every part once one is set.
      const grant = [form.clientId, form.clientSecret, form.refreshToken].map(
          (part) => part.trim(),
        ),
        credentialsJson =
          form.auth === "key"
            ? form.credentialsJson.trim()
            : grant.every(Boolean)
              ? JSON.stringify({
                  type: "authorized_user",
                  client_id: grant[0],
                  client_secret: grant[1],
                  refresh_token: grant[2],
                })
              : "",
        loginCustomerId = form.loginCustomerId.trim(),
        customerIds = form.customerIds.split(/[\s,]+/).filter(Boolean),
        historyStart = form.historyStart.trim(),
        // 90 is the WFE's default, sent as none.
        recentDays = Number(form.recentDays) || 90;
      return {
        googleAds: {
          ...(credentialsJson ? { credentialsJson } : {}),
          ...(loginCustomerId ? { loginCustomerId } : {}),
          ...(customerIds.length ? { customerIds } : {}),
          ...(historyStart ? { historyStart } : {}),
          ...(recentDays !== 90 ? { recentDays } : {}),
        },
      };
    }
    case "s3": {
      const prefix = form.prefix.trim(),
        region = form.region.trim(),
        endpoint = form.endpoint.trim();
      const s3: S3ConnectorConfig = {
        bucket: form.bucket.trim(),
        ...(prefix ? { prefix } : {}),
        ...(region ? { region } : {}),
        ...(tables.length ? { tables } : {}),
        ...(form.access === "role"
          ? { role: { roleArn: form.roleArn.trim() } }
          : {
              keys: {
                accessKeyId: form.accessKeyId.trim(),
                secretAccessKey: form.secretAccessKey.trim(),
                ...(endpoint ? { endpoint } : {}),
              },
            }),
      };
      return { s3 };
    }
    case "paypal":
      return paypalConfig(form);
    case "amazon_seller":
      return {
        amazonSeller: {
          region: form.region,
          marketplaceIds: form.marketplaces,
          clientId: form.clientId.trim(),
          clientSecret: form.clientSecret.trim(),
          refreshToken: form.refreshToken.trim(),
          historyStart: form.historyStart.trim(),
          ...(form.extraTables.length
            ? {
                extraTables: AMAZON_OPTIONAL_TABLES.map(([t]) => t).filter(
                  (t) => form.extraTables.includes(t),
                ),
              }
            : {}),
          ...(Number(form.reportMonths.trim()) &&
          form.extraTables.some((t) => amazonDated(t))
            ? { reportMonths: Number(form.reportMonths.trim()) }
            : {}),
        },
      };
    case "ebay":
      return {
        ebay: {
          clientId: form.clientId.trim(),
          clientSecret: form.clientSecret.trim(),
          refreshToken: form.refreshToken.trim(),
          signingPrivateKey: form.signingKey.trim(),
          signingJwe: form.signingJwe.trim(),
          historyStart: form.historyStart.trim(),
        },
      };
    case "salesforce":
      return {
        salesforce: {
          myDomain: form.myDomain.trim(),
          consumerKey: form.consumerKey.trim(),
          consumerSecret: form.consumerSecret.trim(),
        },
      };
    case "microsoft365":
      return {
        microsoft365: {
          tenantId: form.tenantId.trim(),
          clientId: form.clientId.trim(),
          clientSecret: form.clientSecret.trim(),
          sites: form.sites.split(/\s+/).filter(Boolean),
          oneDrive: form.oneDrive,
          teams: form.teams,
        },
      };
    case "powerbi":
      return {
        powerbi: {
          tenantId: form.tenantId.trim(),
          clientId: form.clientId.trim(),
          clientSecret: form.clientSecret.trim(),
          workspaces: form.workspaces.split(/[\s,]+/).filter(Boolean),
          ...(tables.length ? { tables } : {}),
        },
      };
  }
}

/**
 * The settings a kind that signs in sends without its credential, to start
 * a sign-in or to change a signed-in connector: what the provider's
 * sign-in can't stand for. GitHub's repositories and review history,
 * Slack's history, PostHog's project and event history (US Cloud only: EU
 * Cloud and self-hosted keep their key), Google's event history and Drive
 * folders (it reads as the person who signs in, with no service account or
 * subject); Notion's tables (`tables`, empty for every one) and pages;
 * nothing for Linear, Cal.com, Stripe, Attio and HubSpot. Undefined for a
 * kind that can't.
 *
 * @example
 * signInConfig({ kind: "slack", credential: "token", botToken: "", historyDays: "30", noticeVersion: 0 }); // { slack: { historyDays: 30 } }
 */
export function signInConfig(
  form: ConnectionForm,
  tables: string[] = [],
): ConnectorConfig | undefined {
  switch (form.kind) {
    case "github":
      return {
        github: {
          repos: githubRepos(form.repos),
          reviewDays: Number(form.reviewDays) || 0,
        },
      };
    case "slack":
      return { slack: { historyDays: Number(form.historyDays) || 0 } };
    case "posthog":
      // Pipes' PostHog signs in to US Cloud only.
      return form.region === "us"
        ? {
            posthog: {
              region: "us",
              ...(form.projectId.trim()
                ? { projectId: form.projectId.trim() }
                : {}),
              eventDays: Number(form.eventDays) || 0,
            },
          }
        : undefined;
    case "google":
      return {
        google: {
          eventDays: Number(form.eventDays) || 0,
          ...driveFolders(form),
        },
      };
    case "linear":
      return { linear: {} };
    case "notion":
      return { notion: notionChoice(form, tables) };
    case "calcom":
      return { calcom: {} };
    case "stripe":
      return { stripe: {} };
    case "attio":
      return { attio: {} };
    case "hubspot":
      return { hubspot: {} };
    default:
      return undefined;
  }
}

/**
 * The credential an edit leaves blank and must enter again to test, so it
 * can change which tables sync, as its field is labelled.
 *
 * @example
 * credentialName(emptyForm("bigquery")); // "the service account JSON key"
 * credentialName(emptyForm("oracle")); // "the password"
 */
export function credentialName(form: ConnectionForm): string {
  switch (form.kind) {
    case "snowflake":
      return "the private key";
    case "databricks":
      return form.auth === "oauth"
        ? "the OAuth secret"
        : "the personal access token";
    case "bigquery":
      return "the service account JSON key";
    case "powerbi":
      return "the client secret's value";
    case "s3":
      return "the secret access key";
    case "rest":
      return "the read-only credential";
    case "convex":
      return "the deploy key";
    case "notion":
      return "the integration secret";
    case "shopify":
      return form.clientId.trim() ? "the client secret" : "the access token";
    case "microsoft_ads":
      return "the client secret, refresh token and developer token";
    case "google_ads":
      return form.auth === "oauth"
        ? "the client secret and refresh token"
        : "the JSON key";
    case "paypal":
      return "the client secret";
    case "amazon_seller":
      return "the client secret and the refresh token";
    case "ebay":
      return "the Cert ID and the refresh token";
    default:
      return "the password";
  }
}

/**
 * Whether the form holds a credential (an edit may leave it blank): an S3
 * role needs its ARN, an S3 key its secret.
 */
export function hasCredential(form: ConnectionForm) {
  switch (form.kind) {
    case "postgres":
    case "mysql":
    case "sqlserver":
    case "oracle":
    case "sap_hana":
    case "clickhouse":
      return !!form.password;
    case "snowflake":
      return !!form.privateKey.trim();
    case "redshift":
      return form.access === "role" ? !!form.roleArn.trim() : !!form.password;
    case "databricks":
      return form.auth === "oauth"
        ? !!form.clientSecret.trim()
        : !!form.token.trim();
    case "bigquery":
      return !!form.serviceAccountKey.trim();
    case "microsoft_ads":
      return [form.clientSecret, form.refreshToken, form.developerToken].every(
        (part) => part.trim(),
      );
    case "google_ads":
      return form.auth === "oauth"
        ? [form.clientId, form.clientSecret, form.refreshToken].every((part) =>
            part.trim(),
          )
        : !!form.credentialsJson.trim();
    case "mongodb":
      // A password in the string is one too, and a server without sign-in
      // needs none.
      return !!form.password || mongodbSignIn(form.connectionString) !== "user";
    case "s3":
      return form.access === "role"
        ? !!form.roleArn.trim()
        : !!form.secretAccessKey.trim();
    case "github":
    case "notion":
      return !!form.token.trim();
    case "slack":
      // Through the app, the workspace's install is the credential.
      return form.credential === "app" || !!form.botToken.trim();
    case "google":
      return !!form.serviceAccountKey.trim();
    case "salesforce":
      return !!form.consumerSecret.trim();
    case "paypal":
      return !!form.clientSecret.trim();
    case "amazon_seller":
    case "ebay":
      return !!form.clientSecret.trim() && !!form.refreshToken.trim();
    case "atlassian":
      return !!form.apiToken.trim();
    case "dealhub":
      return !!form.clientSecret.trim();
    case "microsoft365":
    case "powerbi":
      return !!form.clientSecret.trim();
    default:
      return !!form.apiKey.trim();
  }
}

/** The longest connection name the WFE stores, in UTF-8 bytes. */
export const MAX_NAME_BYTES = 120;
const utf8 = new TextEncoder();

/**
 * The name a new connection gets when none is typed: the database's name,
 * the bucket and folder, a GitHub connection's one repository, or the app
 * with a Stripe key's mode. A bucket and
 * folder too long to store keep the bucket and the folder's last segments
 * ("acme/…/daily/2026"), or are cut short, within MAX_NAME_BYTES.
 *
 * @example
 * suggestedName({ kind: "stripe", apiKey: "rk_live_abc" }); // "Stripe (live)"
 */
export function suggestedName(
  form: ConnectionForm,
  provider?: DatabaseProvider,
) {
  switch (form.kind) {
    case "stripe": {
      const mode = /^(?:sk|rk)_(live|test)_/.exec(form.apiKey.trim())?.[1];
      return mode ? `Stripe (${mode})` : "Stripe";
    }
    case "workos":
      return "WorkOS";
    case "posthog":
      return "PostHog";
    case "github": {
      const repos = githubRepos(form.repos);
      return repos.length === 1 ? repos[0]! : "GitHub";
    }
    case "linear":
      return "Linear";
    case "calcom":
      return "Cal.com";
    case "granola":
      return "Granola";
    case "databuddy":
      return "Databuddy";
    case "meta_ads": {
      const accounts = form.adAccountIds.split(/[\s,]+/).filter(Boolean);
      return accounts.length === 1
        ? `Meta Ads act_${accounts[0]!.replace(/^act_/, "")}`
        : "Meta Ads";
    }
    case "attio":
      return "Attio";
    case "hubspot":
      return "HubSpot";
    case "shopify": {
      const store = shopifyStore(form.shop);
      return store ? `${store} (Shopify)` : "Shopify";
    }
    case "klaviyo":
      return "Klaviyo";
    case "microsoft_ads":
      return form.accountId.trim()
        ? `Microsoft Ads (${form.accountId.trim()})`
        : "Microsoft Ads";
    case "google_ads": {
      const ids = form.customerIds.split(/[\s,]+/).filter(Boolean);
      return ids.length === 1
        ? `${googleAdsCustomer(ids[0]!)} (Google Ads)`
        : "Google Ads";
    }
    case "triple_whale":
      return form.shopId.trim()
        ? `${form.shopId.trim()} (Triple Whale)`
        : "Triple Whale";
    case "mollie":
      return "Mollie";
    case "sevdesk":
      return "sevdesk";
    case "dealhub": {
      const host = form.instance === "other" ? dealhubHost(form.host) : "";
      return host
        ? `DealHub (${host.replace(/\.dealhub\.io$/, "")})`
        : "DealHub";
    }
    case "apollo":
      return "Apollo";
    case "rest":
      return "REST API";
    case "slack":
      return "Slack";
    case "notion":
      return "Notion";
    case "google":
      return "Google Workspace";
    case "atlassian": {
      const product =
        form.jira && form.confluence
          ? "Jira and Confluence"
          : form.confluence
            ? "Confluence"
            : "Jira";
      const site = atlassianSite(form.site);
      return site ? `${product} (${site})` : product;
    }
    case "postgres":
    case "mysql": {
      const database = form.database.trim(),
        on = provider && DATABASE_PROVIDERS[provider].name;
      return on
        ? database
          ? `${database} (${on})`
          : on
        : database || (form.kind === "postgres" ? "PostgreSQL" : "MySQL");
    }
    case "sqlserver":
      return form.database.trim() || "SQL Server";
    case "snowflake":
      return form.database.trim() || "Snowflake";
    case "oracle":
      return form.serviceName.trim() || "Oracle";
    case "redshift":
      return form.database.trim() || "Amazon Redshift";
    case "databricks": {
      const catalogs = form.catalogs.split(/[\s,]+/).filter(Boolean);
      return catalogs.length === 1
        ? `${catalogs[0]!.replace(/`/g, "")} (Databricks)`
        : "Databricks";
    }
    case "sap_hana": {
      const schemas = form.schemas.split(/[\s,]+/).filter(Boolean);
      return schemas.length === 1 ? schemas[0]! : "SAP HANA";
    }
    case "bigquery": {
      const datasets = form.datasets.split(/[\s,]+/).filter(Boolean);
      return datasets.length === 1
        ? datasets[0]
        : form.project.trim() ||
            keyProject(form.serviceAccountKey) ||
            "BigQuery";
    }
    case "clickhouse": {
      const databases = form.databases.split(/[\s,]+/).filter(Boolean);
      return databases.length === 1 ? databases[0]! : "ClickHouse";
    }
    case "mongodb": {
      const databases = form.databases.split(/[\s,]+/).filter(Boolean);
      return databases.length === 1
        ? databases[0]!
        : mongodbHost(form.connectionString) || "MongoDB";
    }
    case "convex": {
      const host = convexHost(form.deploymentUrl);
      return host
        ? `${host.replace(/\.convex\.cloud$/, "")} (Convex)`
        : "Convex";
    }
    case "s3": {
      const bucket = form.bucket.trim(),
        folder = form.prefix.trim().replace(/^\/+|\/+$/g, ""),
        full = [bucket, folder].filter(Boolean).join("/");
      const fits = (name: string) => utf8.encode(name).length <= MAX_NAME_BYTES;
      if (!bucket) return "Amazon S3";
      if (fits(full)) return full;
      // Shorter tails fit first, so the scan stops at the longest that does.
      const segments = folder.split("/"),
        tail = (from: number) =>
          [bucket, "…", ...segments.slice(from)].join("/");
      let from = segments.length;
      while (from > 1 && fits(tail(from - 1))) from--;
      if (from < segments.length) return tail(from);
      // Even the last segment is too long: cut by characters, never mid one.
      let cut = "";
      for (const ch of full) {
        if (!fits(cut + ch + "…")) break;
        cut += ch;
      }
      return cut + "…";
    }
    case "salesforce":
      return "Salesforce";
    case "paypal":
      return "PayPal";
    case "amazon_seller":
      return `Amazon Seller Central (${form.region.toUpperCase()})`;
    case "ebay":
      return "eBay";
    case "microsoft365":
      return "Microsoft 365";
    case "powerbi":
      return "Power BI";
  }
}

export function restTarget(
  definition: string,
): { origin: string; auth: string } | undefined {
  try {
    const { url, auth } = JSON.parse(definition);
    const origin = new URL(url).origin;
    return { origin, auth };
  } catch {
    return undefined;
  }
}

/** Whether a REST definition keeps rows older than a rolling window. */
export function restWindowed(definition: string): boolean {
  try {
    return !!JSON.parse(definition).window;
  } catch {
    return false;
  }
}

/**
 * Where a connector reads from, in a line: "foundry@db.example.com:5432/app",
 * "s3://acme-exports/foundry/" or a GitHub connection's repositories. Never
 * includes a credential.
 */
export function sourceSummary(c: Connector): string {
  const config = c.config;
  if (!config) return c.secretHint || "";
  if ("s3" in config)
    return `s3://${config.s3.bucket || ""}/${config.s3.prefix || ""}`;
  const d = databaseOf(config);
  if (d) {
    const where = `${d.host}${d.port ? ":" + d.port : ""}/${d.database}`;
    return (d.user ? d.user + "@" : "") + where;
  }
  if ("snowflake" in config) {
    const s = config.snowflake;
    return `${s.user ? s.user + "@" : ""}${s.account}/${s.database}`;
  }
  if ("oracle" in config) {
    const o = config.oracle;
    return `${o.user ? o.user + "@" : ""}${o.host}${o.port ? ":" + o.port : ""}/${o.serviceName}`;
  }
  if ("redshift" in config) {
    const r = config.redshift,
      where = `${r.host}${r.port ? ":" + r.port : ""}/${r.database}`;
    return "role" in r
      ? `${where} · IAM role`
      : `${r.password?.user ? r.password.user + "@" : ""}${where}`;
  }
  if ("rest" in config)
    return restTarget(config.rest.definitionJson || "")?.origin || "";
  if ("convex" in config) return convexHost(config.convex.deploymentUrl || "");
  if ("shopify" in config) return config.shopify.shop || "";
  if ("microsoftAds" in config) {
    return config.microsoftAds.accountId
      ? `Account ${config.microsoftAds.accountId}`
      : "";
  }
  if ("googleAds" in config) {
    const g = config.googleAds,
      ids = g.customerIds || [];
    return [
      ids.length > 2
        ? `${ids.length} accounts`
        : ids.map(googleAdsCustomer).join(", "),
      g.loginCustomerId &&
        `through manager ${googleAdsCustomer(g.loginCustomerId)}`,
    ]
      .filter(Boolean)
      .join(" · ");
  }
  if ("paypal" in config) return "PayPal";
  if ("amazonSeller" in config) return amazonSummary(config.amazonSeller);
  if ("tripleWhale" in config) return config.tripleWhale.shopId || "";
  if ("ebay" in config)
    return config.ebay.historyStart ? `From ${config.ebay.historyStart}` : "";
  if ("databricks" in config) {
    const d = config.databricks;
    return [
      (d.workspaceUrl || "").replace(/^https:\/\//, ""),
      (d.catalogs || []).join(", "),
    ]
      .filter(Boolean)
      .join(" · ");
  }
  if ("sapHana" in config) {
    const h = config.sapHana,
      schemas = h.schemas || [];
    return `${h.user ? h.user + "@" : ""}${h.host}${h.port ? ":" + h.port : ""}${
      schemas.length > 2
        ? ` · ${schemas.length} schemas`
        : schemas.length
          ? " · " + schemas.join(", ")
          : ""
    }`;
  }
  if ("bigquery" in config) {
    const b = config.bigquery,
      datasets = b.datasets || [];
    return datasets.length === 1
      ? `${b.project}.${datasets[0]}`
      : b.project || "";
  }
  if ("clickhouse" in config) {
    const c = config.clickhouse,
      databases = c.databases || [];
    return `${c.user ? c.user + "@" : ""}${c.host}${c.port ? ":" + c.port : ""}${
      databases.length ? "/" + databases.join(", ") : ""
    }`;
  }
  if ("mongodb" in config) {
    // The stored string holds no password: its user and hosts.
    const m = config.mongodb,
      dbs = m.databases || [],
      where = /^mongodb(?:\+srv)?:\/\/([^/?]*)/.exec(m.connectionString || "");
    return [
      where?.[1],
      dbs.length > 2 ? `${dbs.length} databases` : dbs.join(", "),
    ]
      .filter(Boolean)
      .join(" · ");
  }
  if ("posthog" in config) {
    const p = config.posthog,
      host =
        p.region === "custom"
          ? (p.host || "").replace(/^https:\/\//, "")
          : `${p.region === "eu" ? "EU" : "US"} Cloud`;
    return [host, p.projectId && `project ${p.projectId}`]
      .filter(Boolean)
      .join(" · ");
  }
  if ("github" in config) {
    const repos = config.github.repos || [];
    return repos.length > 2
      ? `${repos.length} repositories`
      : repos.join(", ") || "Every repository";
  }
  if ("klaviyo" in config) {
    const k = config.klaviyo,
      segments = k.segmentIds?.length || 0;
    return [
      k.historyStart && `From ${k.historyStart}`,
      segments && `${segments} segment${segments === 1 ? "" : "s"}`,
    ]
      .filter(Boolean)
      .join(" · ");
  }
  if ("databuddy" in config) {
    const sites = config.databuddy.websiteIds || [];
    return sites.length > 2
      ? `${sites.length} websites`
      : sites.join(", ") || "Every website";
  }
  if ("metaAds" in config) {
    const accounts = config.metaAds.adAccountIds || [];
    return [
      accounts.length > 2
        ? `${accounts.length} ad accounts`
        : accounts.map((id) => `act_${id}`).join(", ") || "Every ad account",
      config.metaAds.historyStart && `from ${config.metaAds.historyStart}`,
      config.metaAds.productInsights && "by product",
      config.metaAds.breakdowns?.length &&
        `by ${config.metaAds.breakdowns
          .map(
            (b) =>
              META_ADS_BREAKDOWNS.find(
                (o) => o.value === b,
              )?.label.toLowerCase() || b,
          )
          .join(", ")}`,
      config.metaAds.catalogIds?.length &&
        (config.metaAds.catalogIds.length === 1
          ? "1 catalog"
          : `${config.metaAds.catalogIds.length} catalogs`),
    ]
      .filter(Boolean)
      .join(" · ");
  }
  if ("salesforce" in config)
    return (config.salesforce.myDomain || "").replace(/^https:\/\//, "");
  if ("dealhub" in config) return config.dealhub.host || "";
  if ("atlassian" in config) {
    const a = config.atlassian,
      keys = (list: string[] | undefined, one: string, every: string) =>
        !list?.length
          ? every
          : list.length > 2
            ? `${list.length} ${one}s`
            : list.join(", ");
    return [
      (a.siteUrl || "").replace(/^https:\/\//, ""),
      a.jira && `Jira: ${keys(a.projectKeys, "project", "every project")}`,
      a.confluence &&
        `Confluence: ${keys(a.spaceKeys, "space", "every space")}`,
    ]
      .filter(Boolean)
      .join(" · ");
  }
  if ("microsoft365" in config) {
    const m = config.microsoft365,
      sites = m.sites || [];
    return [
      sites.length > 2
        ? `${sites.length} sites`
        : sites.join(", ") || "Every site",
      m.oneDrive && "OneDrive",
      m.teams && "Teams",
    ]
      .filter(Boolean)
      .join(" · ");
  }
  if ("powerbi" in config) {
    const workspaces = config.powerbi.workspaces || [];
    return workspaces.length === 1
      ? "1 workspace"
      : workspaces.length
        ? `${workspaces.length} workspaces`
        : "Every workspace";
  }
  return c.secretHint || "";
}

/**
 * The tables a selection syncs: none chosen sends nothing to sync,
 * every table sends [] (every table, including ones added later), otherwise
 * the chosen names in discovery order.
 */
export function tableSelection(
  all: string[],
  chosen: ReadonlySet<string>,
): string[] | "none" {
  const picked = all.filter((t) => chosen.has(t));
  if (!picked.length) return "none";
  return picked.length === all.length ? [] : picked;
}

// ---------------------------------------------------------------- Keys

type Keyed = Pick<ConnectorTable, "name" | "foreignKeys">;

/** Tables linked to the chosen ones by a foreign key, not chosen themselves. */
export function relatedTables(
  tables: Keyed[],
  chosen: ReadonlySet<string>,
): Set<string> {
  const related = new Set<string>();
  for (const t of tables)
    for (const fk of t.foreignKeys || []) {
      if (chosen.has(t.name)) related.add(fk.referencedTable);
      if (chosen.has(fk.referencedTable)) related.add(t.name);
    }
  for (const name of chosen) related.delete(name);
  return related;
}

/** The foreign keys in other tables that point at `table`. */
export function referencesTo(
  tables: Keyed[],
  table: string,
): (ConnectorForeignKey & { table: string })[] {
  return tables.flatMap((t) =>
    (t.foreignKeys || [])
      .filter((fk) => fk.referencedTable === table)
      .map((fk) => ({ ...fk, table: t.name })),
  );
}

/**
 * A table's primary key in a few words.
 *
 * @example
 * keyLabel({ primaryKey: ["order_id", "line"] }); // "Key order_id, line"
 * keyLabel({}); // "No primary key"
 */
export function keyLabel(t: Pick<ConnectorTable, "primaryKey">) {
  const key = t.primaryKey || [];
  return key.length ? `Key ${key.join(", ")}` : "No primary key";
}

/**
 * A table's keys in a line: its primary key, then its links if it has any.
 *
 * @example
 * keySummary({ primaryKey: ["id"], foreignKeys: [] }); // "Key id"
 * keySummary({ primaryKey: ["order_id", "line"], foreignKeys: [toAccounts, toUsers] });
 * // "Key order_id, line · 2 links"
 */
export function keySummary(
  t: Pick<ConnectorTable, "primaryKey" | "foreignKeys">,
) {
  const links = (t.foreignKeys || []).length;
  return [
    keyLabel(t),
    links ? `${links} ${links === 1 ? "link" : "links"}` : "",
  ]
    .filter(Boolean)
    .join(" · ");
}

/**
 * A database table's row estimate at a test, held against the most rows a
 * table may hold (the discovery's `maxRows`): over it, a sync that includes
 * the table fails. `text` is a clause for the table's summary line, or,
 * over the limit, a warning of its own. Undefined without an estimate.
 *
 * @example
 * tableRows({ estimatedRows: "3100000" }, "2000000");
 * // { text: "About 3.1M rows, over the 2,000,000 limit", over: true }
 */
export function tableRows(
  t: Pick<ConnectorTable, "estimatedRows">,
  maxRows?: string,
): { text: string; over: boolean } | undefined {
  if (t.estimatedRows === undefined) return undefined;
  const rows = Number(t.estimatedRows),
    max = Number(maxRows || 0),
    over = max > 0 && rows > max;
  return {
    text: over
      ? `About ${formatCompact(rows)} rows, over the ${formatNumber(max)} limit`
      : `about ${formatCompact(rows)} ${rows === 1 ? "row" : "rows"}`,
    over,
  };
}

// ---------------------------------------------------------------- S3

/**
 * A pasted s3:// URI as bucket and folder, or null for anything else.
 *
 * @example
 * parseS3Uri("s3://acme-exports/foundry/"); // { bucket: "acme-exports", prefix: "foundry/" }
 */
export function parseS3Uri(
  value: string,
): { bucket: string; prefix: string } | null {
  const m = /^s3:\/\/([^/]*)\/?(.*)$/i.exec(value.trim());
  return m ? { bucket: m[1]!, prefix: m[2]! } : null;
}

// AWS policies as the S3 guide shows them: two-space JSON.
const policy = (statements: object[]) =>
  JSON.stringify({ Version: "2012-10-17", Statement: statements }, null, 2);

/**
 * The trust policy a customer's role needs: Helix's connector role may
 * assume it (and tag the session) only with the workspace's external ID.
 */
export function s3TrustPolicy(setup: S3ConnectorSetup) {
  return policy([
    {
      Effect: "Allow",
      Principal: { AWS: setup.principalArn || "" },
      Action: ["sts:AssumeRole", "sts:TagSession"],
      Condition: { StringEquals: { "sts:ExternalId": setup.externalId || "" } },
    },
  ]);
}

/**
 * The permissions a role or key needs: list the folder and read its files.
 * The folder is normalised as the WFE stores it ("foundry" reads
 * "foundry/"); without one, the whole bucket.
 */
export function s3PermissionsPolicy(bucket: string, prefix: string) {
  const b = bucket.trim(),
    trimmed = prefix.trim().replace(/^\//, ""),
    folder = trimmed && !trimmed.endsWith("/") ? trimmed + "/" : trimmed;
  return policy([
    {
      Sid: "List",
      Effect: "Allow",
      Action: "s3:ListBucket",
      Resource: `arn:aws:s3:::${b}`,
      ...(folder
        ? { Condition: { StringLike: { "s3:prefix": [`${folder}*`] } } }
        : {}),
    },
    {
      Sid: "Read",
      Effect: "Allow",
      Action: "s3:GetObject",
      Resource: `arn:aws:s3:::${b}/${folder}*`,
    },
  ]);
}

/**
 * A Redshift endpoint pasted whole, as the console shows it
 * (host:5439/dev) or as a JDBC URL, split into its host, port and
 * database; null for a host alone. The WFE splits it again.
 *
 * @example
 * splitRedshiftEndpoint("jdbc:redshift://default.123456789012.us-east-1.redshift-serverless.amazonaws.com:5439/dev");
 * // { host: "default.123456789012.us-east-1.redshift-serverless.amazonaws.com", port: "5439", database: "dev" }
 */
export function splitRedshiftEndpoint(
  value: string,
): { host: string; port: string; database: string } | null {
  const m =
    /^(?:[a-z:]+:\/\/)?([^:/?\s]+)(?::(\d+))?(?:\/([^?\s]*))?(?:\?.*)?$/i.exec(
      value.trim(),
    );
  if (!m || (!m[2] && m[3] === undefined && !/:\/\//.test(value))) return null;
  return {
    host: m[1]!.toLowerCase(),
    port: m[2] || "",
    database: (m[3] || "").replace(/\/+$/, ""),
  };
}

/**
 * What a Redshift endpoint names, as the WFE reads it: a cluster
 * (<cluster>.<id>.<region>.redshift.amazonaws.com) or a Serverless
 * workgroup (<workgroup>.<account>.<region>.redshift-serverless.amazonaws.com);
 * null for any other host, such as a custom domain, which an IAM role
 * can't sign in to.
 *
 * @example
 * redshiftEndpoint("sales.c1abc2.us-west-2.redshift.amazonaws.com");
 * // { serverless: false, name: "sales", region: "us-west-2", account: "" }
 */
export function redshiftEndpoint(host: string): {
  serverless: boolean;
  name: string;
  region: string;
  account: string;
} | null {
  const h = host.trim().toLowerCase(),
    cluster =
      /^([a-z][a-z0-9-]{0,62})\.[a-z0-9]+\.([a-z]{2}(?:-[a-z]+)+-\d{1,2})\.redshift\.amazonaws\.com$/.exec(
        h,
      ),
    workgroup =
      /^([a-z0-9-]{3,64})\.(\d{12})\.([a-z]{2}(?:-[a-z]+)+-\d{1,2})\.redshift-serverless\.amazonaws\.com$/.exec(
        h,
      );
  if (cluster)
    return {
      serverless: false,
      name: cluster[1]!,
      region: cluster[2]!,
      account: "",
    };
  if (workgroup)
    return {
      serverless: true,
      name: workgroup[1]!,
      account: workgroup[2]!,
      region: workgroup[3]!,
    };
  return null;
}

/**
 * The database user Redshift maps an IAM role to, IAMR:<role name>, quoted
 * as a GRANT names it; a placeholder until the ARN names a role in IAM's
 * characters (letters, digits and +=,.@_-), so no quote ends the name.
 *
 * @example
 * redshiftRoleUser("arn:aws:iam::123456789012:role/helix-foundry"); // '"IAMR:helix-foundry"'
 */
export function redshiftRoleUser(roleArn: string) {
  const name = /^arn:aws:iam::\d{12}:role\/(?:.*\/)?([\w+=,.@-]+)$/.exec(
    roleArn.trim(),
  )?.[1];
  return `"IAMR:${name || "<role name>"}"`;
}

/**
 * The permissions a Redshift role needs: temporary credentials for the
 * cluster's database (GetClusterCredentialsWithIAM) or the workgroup's
 * (GetCredentials), as narrow as the endpoint and role say; what they
 * don't name is a wildcard. A workgroup's ARN ends in its id, which no
 * endpoint names.
 */
export function redshiftPermissionsPolicy(
  host: string,
  database: string,
  roleArn: string,
) {
  const ep = redshiftEndpoint(host),
    db = database.trim() || "*",
    account =
      ep?.account || /^arn:aws:iam::(\d{12}):/.exec(roleArn.trim())?.[1] || "*",
    region = ep?.region || "*";
  return policy(
    ep && !ep.serverless
      ? [
          {
            Effect: "Allow",
            Action: "redshift:GetClusterCredentialsWithIAM",
            Resource: `arn:aws:redshift:${region}:${account}:dbname:${ep.name}/${db}`,
          },
        ]
      : ep
        ? [
            {
              Effect: "Allow",
              Action: "redshift-serverless:GetCredentials",
              Resource: `arn:aws:redshift-serverless:${region}:${account}:workgroup/*`,
            },
          ]
        : [
            {
              Effect: "Allow",
              Action: "redshift:GetClusterCredentialsWithIAM",
              Resource: `arn:aws:redshift:${region}:${account}:dbname:*/${db}`,
            },
            {
              Effect: "Allow",
              Action: "redshift-serverless:GetCredentials",
              Resource: `arn:aws:redshift-serverless:${region}:${account}:workgroup/*`,
            },
          ],
  );
}

const BYTE_UNITS = ["B", "KB", "MB", "GB", "TB", "PB"];
/**
 * An int64 byte count in binary units, as the WFE's limits are written:
 * "20 GB" for 20 GiB. Anything unreadable is "0 B".
 *
 * @example
 * formatBytes("1288490189"); // "1.2 GB"
 */
export function formatBytes(bytes?: string) {
  let n = Math.max(0, Number(bytes) || 0),
    unit = 0;
  while (unit < BYTE_UNITS.length - 1 && Math.round(n * 10) / 10 >= 1024) {
    n /= 1024;
    unit++;
  }
  return `${Math.round(n * 10) / 10} ${BYTE_UNITS[unit]}`;
}

/** A preview cell's longest text, in characters. */
export const PREVIEW_CELL_CHARS = 80;

// One JSON token and the space before it: a string, a structural character,
// or a literal (a number, true, false or null).
const JSON_TOKEN = /\s*("(?:[^"\\]|\\.)*"|[{}[\],:]|[^\s{}[\],:"]+)/gy;

/**
 * A JSON object's members as their source text, so a number keeps its exact
 * digits: JSON.parse rounds 9223372036854775807 and drops 12.30's zero. `text`
 * must already parse as an object; a repeated key keeps its last value, as
 * JSON.parse does.
 */
function rawMembers(text: string): Map<string, string> {
  const members = new Map<string, string>();
  let depth = 0,
    key: string | undefined,
    from = 0;
  for (const m of text.matchAll(JSON_TOKEN)) {
    const token = m[1]!;
    // The object's own members are at depth 1: a key, ":", one value token
    // (a nested value's inner tokens are deeper), then "," or "}".
    if (depth === 1) {
      if (token === "," || token === "}") {
        if (key !== undefined) members.set(key, text.slice(from, m.index));
        key = undefined;
      } else if (key === undefined) {
        key = JSON.parse(token) as string;
        continue;
      } else if (token !== ":") from = m.index + m[0].length - token.length;
    }
    if (token === "{" || token === "[") depth++;
    else if (token === "}" || token === "]") depth--;
  }
  return members;
}

/**
 * A tested table's preview rows as a grid: the table's columns (or the rows'
 * keys when it has none), then each row's cells as text cut to 80
 * characters, null for a null or missing value. Values other than strings
 * show as the WFE wrote them, so numbers keep every digit. A row that is not
 * a JSON object is left out: nothing trusts the shape.
 */
export function previewGrid(t: Pick<ConnectorTable, "columns" | "preview">): {
  columns: string[];
  rows: (string | null)[][];
} {
  const records = (t.preview || []).flatMap((row) => {
    try {
      const v: unknown = JSON.parse(row);
      return isRecord(v) ? [rawMembers(row)] : [];
    } catch {
      return [];
    }
  });
  const columns = (t.columns || []).map((c) => c.name);
  for (const r of records)
    for (const k of r.keys()) if (!columns.includes(k)) columns.push(k);
  const cell = (raw?: string) => {
    if (raw === undefined || raw === "null") return null;
    const text = [...(raw.startsWith('"') ? (JSON.parse(raw) as string) : raw)];
    return text.length > PREVIEW_CELL_CHARS
      ? text.slice(0, PREVIEW_CELL_CHARS - 1).join("") + "…"
      : text.join("");
  };
  return {
    columns,
    rows: records.map((r) => columns.map((k) => cell(r.get(k)))),
  };
}
