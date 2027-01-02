import type {
  AtlassianConnectorConfig,
  ConnectorColumn,
  ConnectorConfig,
  ConnectorDiscovery,
  ConnectorForeignKey,
  ConnectorKindName,
  ConnectorTable,
  DatabaseConnectorConfig,
  DatabricksConnectorConfig,
  ClayConnectorConfig,
  EventsConnectorConfig,
  GitHubConnectorConfig,
  GoogleDriveFolders,
  PostHogConnectorConfig,
  RedshiftConnectorConfig,
  PowerBIConnectorConfig,
  S3ConnectorConfig,
  S3ConnectorSetup,
  SnowflakeConnectorConfig,
  OracleConnectorConfig,
  SapHanaConnectorConfig,
  BigQueryConnectorConfig,
  ClickHouseConnectorConfig,
  MongoDBConnectorConfig,
  ConvexConnectorConfig,
  NotionConnectorConfig,
  KlaviyoConnectorConfig,
  ShopifyConnectorConfig,
  MetaAdsConnectorConfig,
  PayPalConnectorConfig,
  TripleWhaleConnectorConfig,
  GoogleAdsConnectorConfig,
  AmazonSellerConnectorConfig,
  EbayConnectorConfig,
  DealhubConnectorConfig,
} from "../../src/shared/wfe";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { columnsOf, takesPieces, textFieldProblem } from "../event-pieces";
import { textPdf } from "../pdf-text";
import { PEOPLE, PEOPLE_COLUMNS } from "../fixtures/sales-graph";
import { config, onReset } from "../state";
import { layout, type Listed } from "./data-files";

// The mock's stand-ins for the WFE's connector kinds
// (the backend's connector package): the same objects,
// keys, settings checks and customer messages, with fake sources behind them.
// Nothing is dialed. Mock-only behaviour, so tests and dev:mock can reach
// every path:
//
// - API keys: a key containing "bad" is rejected by the source;
//   a Stripe restricted key (rk_) cannot read payouts, balance transactions
//   or disputes. A PostHog key containing "multi" sees two projects. A GitHub
//   token containing "nopr" cannot read pull requests or their reviews, and
//   a repository named missing (acme/missing) is one the token can't read.
//   Signed in, a GitHub connector reads where Helix Foundry's GitHub App is
//   installed: `POST /__mock/config {"githubInstalled": false}` has it
//   installed nowhere, so one naming no repository reads none until true.
//   A Cal.com key containing "solo" belongs to an account with no teams, so
//   teams and team memberships can't be read, and one containing "member"
//   is warned that it isn't a team admin; a Granola key containing
//   "personal" cannot read spaces. A Slack token containing "noscope"
//   lacks channels:history and groups:history (messages and channel_days
//   can't be read, and nothing is a document), one containing "lonely"
//   is in no channels, so the test warns and syncs read no history, and one
//   containing "noemail" lacks users:read.email, so each sync's read of who
//   its channels are shared with fails (`slackAudiences`). A
//   Notion secret containing "nousers" can't read users, and one containing
//   "empty" has nothing shared with it. A Google Workspace key is rejected
//   when its JSON contains "bad"; a subject containing "member" is no
//   admin (users can't be read), one equal to the key's client_email is
//   the service account reading as itself, in no Workspace (users can't be
//   read; Drive and Calendar as it), one containing "nobody" is no user, and a
//   key whose client_email contains "nocalendar" wasn't delegated
//   Calendar's scope (calendars and their events can't be read). Its Drive
//   holds the folders Sales (Deals under it) and Board in My Drive and the
//   shared drive Legal (`googleFolders`): Only these Drive folders keeps
//   the files of the folders named and those under them, and a folder id
//   containing "denied" is one the user can't read, which fails the test
//   (a sync leaves it out and reads the rest, as google.go's does). A
//   Databuddy key reads the websites web_acme and web_docs; one containing
//   "nocustom" lacks website permission, so custom_events,
//   custom_events_daily, custom_event_occurrences and profiles can't be
//   read, and a chosen website it doesn't read fails the test.
//   An Attio access token is 64 characters; one containing "noscope" lacks
//   the note:read and task:read scopes, so notes, tasks, task_assignees and
//   task_records can't be read (each saying which scope it lacks) and
//   nothing is a document.
//   A HubSpot token is pat-, its region and 36 characters
//   (`pat-na1-` then a UUID); one containing "noscope" lacks the tickets',
//   emails' and custom schemas' scopes, so tickets, emails, custom objects
//   and their associations can't be read, each saying which scope.
//   A Klaviyo key is a private key (pk_ and 16 to 64 letters, digits or
//   underscores: the public key, an underscore and 34 hex digits).
//   Its account has the metrics Placed Order (UZf8Rk, the events' and the
//   reports' default), Ordered Product (WqA9yd) and Opened Email (SbXc3N),
//   and the segments Xv7PqL and Hn2TzM; a metric or segment it lacks fails
//   the test, and segment_members waits for chosen segments. A key
//   containing "noprofiles" lacks profiles:read (profiles, list_members and
//   segment_members can't be read); one containing "noorders" is an account
//   without Placed Order, so events, metric_channel_daily and the campaign
//   and flow statistics wait for metrics chosen in the settings.
//   A Meta Ads token is 32 to 512 letters and digits, and is assigned the
//   ad accounts act_1234567890 and act_2345678901; a named account it
//   lacks fails the test. One containing "bad" is rejected, "noperm" lacks
//   ads_read, "noaccount" is assigned no ad account (when none is named),
//   and "devtier" warns of the development access tier; a history start
//   before the first whole month Meta still serves (37 months; 13 by hour) warns. One
//   containing "nopixels" may not read the accounts' pixels (ads_pixels
//   and ads_pixel_stats unavailable), and a chosen product catalog other
//   than 4567890123456789 fails the test.
//   An Amazon seller (amazon_seller.go) sells in the US and Canada (na),
//   the UK, Germany, France, Italy and Spain (eu) and Japan (fe); a chosen
//   marketplace of the region it doesn't sell in fails the test. A refresh
//   token containing "bad" is rejected, as is a client secret containing
//   "expired" (Amazon's 180-day rotation); a refresh token containing
//   "nofinance" lacks the Finance and Accounting role (transactions,
//   financial_event_groups and settlement_lines can't be read), one
//   containing "nobrand" the Brand Analytics role (sales_traffic_daily and
//   sales_traffic_asin_daily), one containing "noinsights" the Selling
//   Partner Insights role (seller_feedback and seller_performance), one
//   containing "notax" the Tax Invoicing role (vat_transactions), and
//   with one containing "nodata" Amazon cancels a returns report (a sync
//   succeeds and names its period). The optional tables (extraTables) are
//   listed only once chosen; replacements is unavailable outside North
//   America and India, and vat_transactions outside the stores Amazon
//   reports VAT for. A history start over two years back, or a first read
//   longer than a sync attempt, is warned of as the backend warns.
//   A Triple Whale shop (triple_whale.go) is any shop ID; one containing
//   "missing" is a store the key's account hasn't connected (HTTP 500) and
//   "refused" one Triple Whale won't take (403), and a key containing
//   "limited" is past its rate limit: each fails the test. "bad" is
//   rejected as above. Both tables' tests carry their rows.
//   An eBay seller (ebay.go) reads through a production keyset: an App ID
//   with -SBX-, a Cert ID starting SBX- or an Auth'n'Auth token (AgAAAA…)
//   is refused as the backend refuses them. A refresh token containing
//   "bad" is rejected, as is a Cert ID containing "bad"; a refresh token
//   containing "nofinance" lacks sell.finances (transactions,
//   transaction_fees, payouts and seller_funds), "noreturns"
//   sell.return.read (returns and return_line_items), and "euseller" a seller
//   in the EU, whose Finances tables need a signing key; one containing
//   "otherseller" reads another seller, which an edit refuses. A signing key
//   containing "bad" isn't one eBay made. A history start over two years
//   back is warned of as the backend warns.
//   A sevdesk API token is 32 hexadecimal characters, so its trigger
//   words are hexadecimal too ("bad" rejected as above): one containing
//   "fee" is on a tariff without API access (the test fails), "decade" an
//   account on bookkeeping system 1.0 (accounts and tax_rules unavailable,
//   with a warning), "face" a user who isn't an administrator (the bank
//   accounts, their balances, transactions and bookings unavailable),
//   "dead" an account sevdesk no longer serves the unpublished lists for
//   (transaction_bookings, accounting_types, tax_rules, documents,
//   datev_accounts, categories and tenant unavailable), and "beef" one
//   whose files sevdesk refuses all but the first of (missedDocuments).
//   A DealHub instance (dealhub.go) answers on its host, a name under
//   dealhub.io. A client secret containing "bad" is rejected; one
//   containing "member" is a token DealHub doesn't let read users or
//   versions (users, versions and products unavailable), "noversion" an
//   instance with no active version (products unavailable) and "nothing"
//   one that reads no quote, user or version (the test fails). A host
//   containing "toomany" has more quotes than DealHub's API lists: a test
//   passes and every sync fails, retried. Submitted and won quotes have a
//   PDF each, in Quote documents.
//   An Apollo key (apollo.go) is any 12 to 200 printable ASCII characters
//   without a space; one containing "bad" is rejected, "deactivated" is
//   of a workspace Apollo turned off (the test fails), "noplan" a team
//   whose plan Apollo serves no sequences or emails through its API (both
//   unavailable),
//   "noscope" a key that lacks the tasks and outreach emails endpoints
//   (tasks and emails unavailable, naming each), "big" a team with more
//   contacts than one search shows (contacts, contact_lists and
//   sequence_contacts unavailable), and "lowbudget" one with 40 of the
//   day's 600 requests left (the test warns).
//   A Salesforce org is its My Domain (https://<name>.my.salesforce.com,
//   as salesforce.go takes it), read with an External Client App's
//   consumer key and secret. A secret containing "bad" is rejected, as is
//   a consumer key containing "norunas" (the app has no Run As user); a
//   secret containing "minimal" is a Run As user that reads accounts,
//   contacts and leads only (the other objects are unavailable, saying
//   why), and one containing "limit" finds the org's daily API requests
//   nearly spent, which a sync retries. Quotes are never enabled, so Quote
//   is always unavailable.
//   An Atlassian site holds the Jira projects ENG, OPS and SALES and the
//   Confluence spaces DOCS, ENG and HR; a project or space key it lacks is
//   unavailable. A token containing "nousers" lacks Browse users and groups
//   (users can't be read), and one containing "nojira" or "noconfluence"
//   reaches no Jira or no Confluence on the site (both: the test fails).
//   A Google Ads credential (google_ads.go) is a service account's JSON
//   key or authorized-user JSON. It is a user of the manager account
//   111-111-1111 and of the account 222-222-2222; the manager's clients
//   are 333-333-3333 and 444-444-4444, and 555-555-5555, which is
//   cancelled. A credential whose JSON contains "bad" is rejected, one
//   containing "testaccess" is of a project with Test access only, one
//   containing "apioff" of a project without the Google Ads API, one
//   containing "noaccounts" is a user of no account, and one containing
//   "sandbox" reads test accounts, which the test warns of. A first day of
//   history before Google's 37 months is warned of too.
//   A Power BI app (powerbi.go) is in the workspaces Finance and Sales:
//   Finance holds the semantic models Revenue (Customers, Invoices) and
//   Payroll, which has row-level security and is unavailable; Sales holds
//   Pipeline (Accounts, Opportunities). A client secret containing "bad"
//   is rejected, one containing "nosp" is an app the tenant settings don't
//   let use Power BI's APIs, and one containing "viewer" is a Viewer
//   without Build permission, which may query no model (the test fails);
//   a workspace the app isn't in fails the test too.
//   A Shopify store (shopify.go) is its myshopify.com domain, read with a
//   Dev Dashboard app's Client ID and secret or a custom app's Admin API
//   access token. A secret containing "bad" is refused, a store named
//   missing doesn't exist, and a Client secret containing "notinstalled"
//   is an app not installed on the store. A secret containing "noall"
//   lacks read_all_orders (the test warns that Shopify gives only the
//   last 60 days of orders), "nobulk" is an app Shopify refuses bulk
//   queries (the test fails), "noscope"
//   lacks read_returns, read_inventory and read_shopify_payments_payouts,
//   "noprotected" isn't approved for protected customer data (the order
//   tables and customers can't be read), "nopayments" is a store without
//   Shopify Payments (balances, payouts, balance transactions and disputes can't be
//   read), "hidden" reads customers without their names (the test warns),
//   and "nothing" has none of the scopes Helix reads with (the test fails).
//   Its sales table is read only with `sales` on.
// - Databases: the password "wrong" fails authentication, a host ending in
//   ".invalid" cannot be reached, a host containing "selfsigned" fails TLS
//   verification unless the form asks for No TLS, and private or loopback hosts are refused
//   as the connector guard refuses them. Supabase (*.supabase.co/com) and
//   RDS (*.rds.amazonaws.com, not an RDS Proxy's .proxy- host) hosts fail
//   TLS verification until a CA certificate is pasted, as their own CAs
//   do, and Supabase's pooler (*.pooler.supabase.com) can't connect a user
//   without its .<project-ref>, as Supavisor's "Tenant or user not found"
//   reads. Every database holds the same small
//   shop schema (in `public` for PostgreSQL); other schemas are empty. But
//   the database named acme, the sample company's (a local stack's
//   acme-db or a stamp's RDS), holds Acme Corp's tables as
//   local/acme/acme.sql creates them.
// - Syncs: PostHog with more than 90 event days fails its events table on the row limit.
// - Documents (`documentStreams`): a Granola sync reads each of its 418
//   notes into a Notes set, and its transcript into a Transcripts set when
//   `transcripts` is on. A note whose title holds "edited" (the third
//   newest) is edited before every sync: a new version with new text. A
//   Slack sync reads each day with messages of the channels the app is in
//   (two of every three of the history_days before the sync's, in each of
//   five channels, private #leadership among them) into Conversations, a Notion sync its 60 pages with a
//   body into Pages, an Attio sync its 23 notes with a body into Notes, a
//   HubSpot sync its 2 notes with a body, 2 emails, a call and a meeting
//   into Notes, Emails, Calls and Meetings, an
//   Atlassian sync its Confluence spaces' 40 pages with a body into Pages,
//   and a Google Workspace sync its 14 Docs into Docs and
//   its 4 meeting transcripts (.vtt files in Drive, as WebVTT with
//   google.go's note of where each is) into Transcripts, and 3 of its 4
//   PDFs into PDFs, as the files themselves, which the document worker
//   reads as it reads an upload: an order form, pricing terms edited before
//   every sync (a new version each time, so each sync reads it again), and
//   a scan with no text, whose read fails. The fourth, a board pack its
//   owner keeps viewers from downloading, is left out.
// - S3: every bucket holds the plan's V1 fixture folder (./data-files.ts
//   lays it out as the WFE does): tables api, customers, events, orders and
//   products, in eu-west-2, with notes.xlsx and an archived archive/old.csv,
//   which makes the table archive unavailable. A role ARN containing "untrusted" can't be assumed, one
//   containing "open" doesn't require the external ID, and a secret
//   containing "bad" is rejected. The bucket missing-bucket doesn't exist,
//   denied-bucket can't be listed, empty-bucket holds nothing readable, and
//   in bad-records a sample of events is malformed, so its syncs fail.
//   `{"s3RoleAccess": false}` turns role access off, as a WFE without the
//   foundry-connector role has it.
// - Amazon Redshift: the Shop database's tables in schema public,
//   with Redshift's column types; another schema holds none the user can
//   see. A password containing "bad" or "wrong" is refused (the credential,
//   for good), a database containing "missing" doesn't exist, and a host
//   containing "closed" doesn't answer (not publicly accessible, or its
//   security group). An IAM role takes the s3 kind's setup: one containing
//   "untrusted" can't be assumed, "open" doesn't require the external ID,
//   and "nocreds" may not get the database's credentials.
// - API sources (events): no credential and nothing to dial.
//   Their pieces, fields and syncs are ./event-sources.ts's.
// - SharePoint Server: no credential and nothing to dial;
//   its Helix Gateway pushes (./gateway.ts), and a description is all it
//   takes.

/** A connector's stored settings and its credential, as the WFE splits them. */
export type Source = {
  kind: ConnectorKindName;
  // The kind's config with the credential removed and defaults applied.
  settings: ConnectorConfig;
  secret: string;
  // Never from settings: the S3 kind derives its external ID from it.
  workspaceId: string;
  // Connected by signing in at the provider (GitHub, Linear): it reads with
  // a token the broker vends for each use, never stored, so `secret` is
  // empty and no key format is checked.
  signIn?: boolean;
};

// Helix Foundry's GitHub App (the dev stamp's), which a signed-in GitHub
// connector reads private repositories through, where it is installed.
export const GITHUB_APP_INSTALL_URL =
  "https://github.com/apps/helix-foundry-dev/installations/new";

/** Why a source was refused: a setting to fix, or the source saying no. */
export type Refusal = { code: "INVALID_ARGUMENT" | "FAILED_PRECONDITION" };
// `rejected`: the provider rejected the credential itself (the backend's
// connector.AuthError), which a sync stops on for good.
export type SourceError = Refusal & { message: string; rejected?: true };

export type MockKind = {
  name: ConnectorKindName;
  displayName: string;
};
// The WFE's catalog, in display order.
export const kinds: MockKind[] = [
  { name: "stripe", displayName: "Stripe" },
  { name: "workos", displayName: "WorkOS" },
  { name: "posthog", displayName: "PostHog" },
  { name: "github", displayName: "GitHub" },
  { name: "linear", displayName: "Linear" },
  { name: "calcom", displayName: "Cal.com" },
  { name: "granola", displayName: "Granola" },
  { name: "slack", displayName: "Slack" },
  { name: "notion", displayName: "Notion" },
  { name: "google", displayName: "Google Workspace" },
  { name: "databuddy", displayName: "Databuddy" },
  { name: "attio", displayName: "Attio" },
  { name: "postgres", displayName: "PostgreSQL" },
  { name: "mysql", displayName: "MySQL" },
  { name: "s3", displayName: "Amazon S3" },
  { name: "sqlserver", displayName: "SQL Server" },
  { name: "snowflake", displayName: "Snowflake" },
  { name: "bigquery", displayName: "BigQuery" },
  { name: "clickhouse", displayName: "ClickHouse" },
  { name: "mongodb", displayName: "MongoDB" },
  { name: "oracle", displayName: "Oracle" },
  { name: "redshift", displayName: "Amazon Redshift" },
  { name: "databricks", displayName: "Databricks" },
  { name: "sap_hana", displayName: "SAP HANA" },
  { name: "salesforce", displayName: "Salesforce" },
  { name: "atlassian", displayName: "Atlassian" },
  { name: "microsoft365", displayName: "Microsoft 365" },
  { name: "powerbi", displayName: "Power BI" },
  { name: "hubspot", displayName: "HubSpot" },
  { name: "convex", displayName: "Convex" },
  { name: "shopify", displayName: "Shopify" },
  { name: "klaviyo", displayName: "Klaviyo" },
  { name: "meta_ads", displayName: "Meta Ads" },
  { name: "google_ads", displayName: "Google Ads" },
  { name: "microsoft_ads", displayName: "Microsoft Ads" },
  {
    name: "amazon_seller",
    displayName: "Amazon Seller Central",
  },
  { name: "triple_whale", displayName: "Triple Whale" },
  { name: "paypal", displayName: "PayPal" },
  { name: "mollie", displayName: "Mollie" },
  { name: "sevdesk", displayName: "sevdesk" },
  { name: "dealhub", displayName: "DealHub" },
  { name: "apollo", displayName: "Apollo" },
  { name: "rest", displayName: "REST API" },
  { name: "ebay", displayName: "eBay" },
  { name: "clay", displayName: "Clay" },
  { name: "events", displayName: "API source" },
  {
    name: "sharepoint_server",
    displayName: "SharePoint Server",
  },
];
/** An API source's description, in characters. */
export const MAX_EVENT_DESCRIPTION = 1000;
/** The longest key column a Clay source stores, in characters. */
const MAX_CLAY_KEY_COLUMN = 100;

const invalid = (message: string): SourceError => ({
  code: "INVALID_ARGUMENT",
  message,
});
const refused = (message: string): SourceError => ({
  code: "FAILED_PRECONDITION",
  message,
});

// ---------------------------------------------------------------- API sources

type ApiObject = {
  name: string;
  key: string[];
  // Columns the first sync finds in the rows (names only).
  columns: string[];
  rows: number;
};

// Foreign keys reference the object that owns the column as its key, as
// connector.go's referencedBy does.
function referencedBy(
  objects: ApiObject[],
  columns: Record<string, string[]>,
): Record<string, ConnectorForeignKey[]> {
  const owner = new Map<string, string>();
  for (const o of objects)
    if (o.key.length === 1 && !owner.has(o.key[0]!))
      owner.set(o.key[0]!, o.name);
  return Object.fromEntries(
    Object.entries(columns).map(([table, cols]) => [
      table,
      cols.map((column) => ({
        column,
        referencedTable: owner.get(column)!,
        referencedColumn: column,
      })),
    ]),
  );
}

const object = (
  name: string,
  key: string | string[],
  columns: string[],
  rows: number,
): ApiObject => ({
  name,
  key: typeof key === "string" ? [key] : key,
  columns,
  rows,
});

const microsoftAdsObjects = [
  object(
    "campaign_daily",
    ["account_id", "campaign_id", "date"],
    [
      "account_id",
      "campaign_id",
      "campaign_name",
      "date",
      "currency_code",
      "spend",
      "impressions",
      "clicks",
      "conversions",
      "all_conversions_qualified",
    ],
    90,
  ),
];

const mollieScopes = new Map([
  ["settlements", "settlements.read"],
  ["current_settlements", "settlements.read"],
  ["settlement_payments", "settlements.read payments.read profiles.read"],
  ["settlement_captures", "settlements.read payments.read"],
  ["settlement_refunds", "settlements.read refunds.read"],
  ["settlement_chargebacks", "settlements.read payments.read"],
  ["payments", "payments.read profiles.read"],
  ["captures", "payments.read profiles.read"],
  ["refunds", "refunds.read profiles.read"],
  ["chargebacks", "payments.read profiles.read"],
  ["balances", "balances.read"],
  ["balance_transactions", "balances.read"],
  ["invoices", "invoices.read"],
  ["disputes", "disputes.read"],
  ["payouts", "payouts.read"],
  ["unmatched_credit_transfers", "unmatched-credit-transfers.read"],
]);
const mollieLinks: Record<string, string[]> = {
  settlements: ["balance_id", "invoice_id"],
  payments: ["settlement_id"],
  settlement_payments: ["settlement_id", "payment_id"],
  settlement_captures: ["settlement_id", "payment_id"],
  settlement_refunds: ["settlement_id", "payment_id"],
  settlement_chargebacks: ["settlement_id", "payment_id"],
  captures: ["payment_id"],
  refunds: ["payment_id", "settlement_id"],
  chargebacks: ["payment_id", "settlement_id"],
  balance_transactions: ["balance_id"],
  disputes: ["payment_id"],
  payouts: ["balance_id"],
};
const mollieObjects: ApiObject[] = Array.from(mollieScopes.keys(), (name) => ({
  name,
  key: ["id"],
  columns: [
    "id",
    "status",
    "amount_value",
    "amount_currency",
    ...new Set([
      ...(mollieLinks[name] ?? []),
      ...(name === "current_settlements" ? ["observation"] : []),
      ...(name === "settlement_captures" ? ["method"] : []),
    ]),
  ],
  rows: 2,
}));
const mollieForeignKeys = Object.fromEntries(
  Object.entries(mollieLinks).map(([table, columns]) => [
    table,
    columns.map((column) => ({
      column,
      referencedTable: (
        {
          balance_id: "balances",
          invoice_id: "invoices",
          settlement_id: "settlements",
          payment_id: "payments",
        } as Record<string, string>
      )[column]!,
      referencedColumn: "id",
    })),
  ]),
);

function prepareMollie(
  raw: { apiKey?: string },
  workspaceId: string,
): Source | SourceError {
  const key = String(raw.apiKey || "").trim();
  if (!key) return invalid("enter a Mollie advanced access token");
  return {
    kind: "mollie",
    settings: { mollie: {} },
    secret: key,
    workspaceId,
  };
}

function discoverMollie(s: { mollie: { apiKey?: string } }, secret: string) {
  const readable = (name: string) =>
    !secret.includes("settlements-only") ||
    name === "settlements" ||
    name === "current_settlements";
  return {
    discovery: apiDiscovery(
      mollieObjects,
      mollieForeignKeys,
      readable,
      (name) =>
        "Mollie token needs " +
        mollieScopes
          .get(name)!
          .split(" ")
          .filter((scope) => scope !== "settlements.read")
          .join(", "),
    ),
    settings: s,
  };
}

const stripeObjects = [
  object(
    "customers",
    "customer_id",
    ["customer_id", "email", "name", "currency", "created", "livemode"],
    1284,
  ),
  object(
    "products",
    "product_id",
    ["product_id", "name", "active", "price_id", "created"],
    12,
  ),
  object(
    "prices",
    "price_id",
    ["price_id", "product_id", "currency", "unit_amount", "recurring"],
    24,
  ),
  object(
    "coupons",
    "coupon_id",
    ["coupon_id", "name", "percent_off", "duration"],
    6,
  ),
  object(
    "promotion_codes",
    "promotion_code_id",
    ["promotion_code_id", "code", "coupon_id", "customer_id", "active"],
    9,
  ),
  object(
    "subscriptions",
    "subscription_id",
    ["subscription_id", "customer_id", "invoice_id", "status", "created"],
    842,
  ),
  object(
    "subscription_items",
    "subscription_item_id",
    ["subscription_item_id", "subscription_id", "price_id", "quantity"],
    911,
  ),
  object(
    "invoices",
    "invoice_id",
    [
      "invoice_id",
      "customer_id",
      "subscription_id",
      "charge_id",
      "payment_intent_id",
      "status",
      "amount_due",
      "created",
    ],
    6120,
  ),
  object(
    "invoice_line_items",
    "line_item_id",
    [
      "line_item_id",
      "invoice_id",
      "price_id",
      "subscription_id",
      "subscription_item_id",
      "amount",
    ],
    7034,
  ),
  object(
    "charges",
    "charge_id",
    [
      "charge_id",
      "customer_id",
      "invoice_id",
      "payment_intent_id",
      "balance_transaction_id",
      "amount",
      "status",
    ],
    5980,
  ),
  object(
    "payment_intents",
    "payment_intent_id",
    ["payment_intent_id", "customer_id", "invoice_id", "charge_id", "amount"],
    6012,
  ),
  object(
    "refunds",
    "refund_id",
    [
      "refund_id",
      "charge_id",
      "payment_intent_id",
      "balance_transaction_id",
      "amount",
    ],
    143,
  ),
  object(
    "disputes",
    "dispute_id",
    ["dispute_id", "charge_id", "payment_intent_id", "reason", "status"],
    11,
  ),
  object(
    "payouts",
    "payout_id",
    ["payout_id", "balance_transaction_id", "amount", "arrival_date"],
    96,
  ),
  object(
    "balance_transactions",
    "balance_transaction_id",
    ["balance_transaction_id", "type", "amount", "fee", "net", "created"],
    12650,
  ),
];
const stripeForeignKeys = referencedBy(stripeObjects, {
  products: ["price_id"],
  prices: ["product_id"],
  promotion_codes: ["coupon_id", "customer_id"],
  subscriptions: ["customer_id", "invoice_id"],
  subscription_items: ["subscription_id", "price_id"],
  invoices: [
    "customer_id",
    "subscription_id",
    "charge_id",
    "payment_intent_id",
  ],
  invoice_line_items: [
    "invoice_id",
    "price_id",
    "subscription_id",
    "subscription_item_id",
  ],
  charges: [
    "customer_id",
    "invoice_id",
    "payment_intent_id",
    "balance_transaction_id",
  ],
  payment_intents: ["customer_id", "invoice_id", "charge_id"],
  refunds: ["charge_id", "payment_intent_id", "balance_transaction_id"],
  disputes: ["charge_id", "payment_intent_id"],
  payouts: ["balance_transaction_id"],
});
// What a restricted key is not granted in the mock.
const stripeRestricted = new Set([
  "payouts",
  "balance_transactions",
  "disputes",
]);

const workosObjects = [
  object(
    "organizations",
    "organization_id",
    ["organization_id", "name", "domains", "created_at"],
    58,
  ),
  object(
    "users",
    "user_id",
    ["user_id", "email", "first_name", "last_name", "created_at"],
    740,
  ),
  object(
    "organization_memberships",
    "organization_membership_id",
    ["organization_membership_id", "organization_id", "user_id", "role"],
    812,
  ),
  object(
    "invitations",
    "invitation_id",
    ["invitation_id", "organization_id", "email", "state"],
    37,
  ),
  object(
    "sso_connections",
    "connection_id",
    ["connection_id", "organization_id", "connection_type", "state"],
    14,
  ),
  object(
    "directories",
    "directory_id",
    ["directory_id", "organization_id", "type", "state"],
    9,
  ),
  object(
    "directory_users",
    "directory_user_id",
    ["directory_user_id", "directory_id", "organization_id", "email"],
    322,
  ),
  object(
    "directory_groups",
    "directory_group_id",
    ["directory_group_id", "directory_id", "organization_id", "name"],
    41,
  ),
  object(
    "directory_group_members",
    ["directory_group_id", "directory_user_id"],
    ["directory_group_id", "directory_user_id"],
    530,
  ),
];
const workosForeignKeys = referencedBy(workosObjects, {
  organization_memberships: ["organization_id", "user_id"],
  invitations: ["organization_id"],
  sso_connections: ["organization_id"],
  directories: ["organization_id"],
  directory_users: ["directory_id", "organization_id"],
  directory_groups: ["directory_id", "organization_id"],
  directory_group_members: ["directory_group_id", "directory_user_id"],
});

const posthogObjects = [
  object(
    "persons",
    "person_id",
    ["person_id", "email", "name", "created_at", "properties"],
    3120,
  ),
  object(
    "person_distinct_ids",
    "distinct_id",
    ["distinct_id", "person_id"],
    4410,
  ),
  object(
    "groups",
    ["group_type", "group_key"],
    ["group_type", "group_key", "properties"],
    58,
  ),
  object(
    "events",
    "event_id",
    [
      "event_id",
      "event",
      "timestamp",
      "distinct_id",
      "person_id",
      "session_id",
      "current_url",
    ],
    184_220,
  ),
  object(
    "daily_event_counts",
    ["day", "event", "person_id"],
    ["day", "event", "person_id", "count"],
    21_430,
  ),
];
const posthogForeignKeys = referencedBy(posthogObjects, {
  person_distinct_ids: ["person_id"],
  events: ["person_id", "distinct_id"],
  daily_event_counts: ["person_id"],
});
const posthogRowLimitDays = 90;

const githubObjects = [
  object(
    "repositories",
    "repository_id",
    ["repository_id", "full_name", "private", "default_branch", "created_at"],
    3,
  ),
  object("users", "user_id", ["user_id", "login", "type", "site_admin"], 24),
  object(
    "labels",
    "label_id",
    ["label_id", "repository_id", "name", "color", "description"],
    41,
  ),
  object(
    "milestones",
    "milestone_id",
    ["milestone_id", "repository_id", "number", "title", "state", "due_on"],
    9,
  ),
  object(
    "issues",
    "issue_key",
    [
      "issue_key",
      "repository_id",
      "number",
      "title",
      "state",
      "user_id",
      "user_login",
      "milestone_id",
      "label_ids",
      "is_pull_request",
      "created_at",
      "closed_at",
    ],
    1630,
  ),
  object(
    "pull_requests",
    "issue_key",
    [
      "issue_key",
      "repository_id",
      "number",
      "title",
      "state",
      "user_id",
      "milestone_id",
      "head_ref",
      "base_ref",
      "merged_at",
    ],
    912,
  ),
  object(
    "issue_comments",
    "comment_id",
    ["comment_id", "issue_key", "repository_id", "user_id", "body"],
    5208,
  ),
  object(
    "pull_request_reviews",
    "review_id",
    ["review_id", "issue_key", "repository_id", "user_id", "state"],
    1377,
  ),
];
const githubForeignKeys = referencedBy(githubObjects, {
  labels: ["repository_id"],
  milestones: ["repository_id"],
  issues: ["repository_id", "milestone_id", "user_id"],
  pull_requests: ["issue_key", "repository_id", "milestone_id", "user_id"],
  issue_comments: ["issue_key", "repository_id", "user_id"],
  pull_request_reviews: ["issue_key", "repository_id", "user_id"],
});
// What a token without Pull requests cannot read.
const githubPullRequests = new Set(["pull_requests", "pull_request_reviews"]);
const maxGitHubRepos = 100;

const linearObjects = [
  object("teams", "team_id", ["team_id", "key", "name", "parent_id"], 4),
  object("users", "user_id", ["user_id", "name", "email", "active"], 18),
  object(
    "projects",
    "project_id",
    [
      "project_id",
      "name",
      "status_name",
      "status_type",
      "lead_id",
      "creator_id",
    ],
    22,
  ),
  object("cycles", "cycle_id", ["cycle_id", "number", "team_id"], 36),
  object(
    "workflow_states",
    "workflow_state_id",
    ["workflow_state_id", "name", "type", "team_id"],
    24,
  ),
  object(
    "issue_labels",
    "label_id",
    ["label_id", "name", "team_id", "parent_id", "creator_id"],
    31,
  ),
  object(
    "issues",
    "issue_id",
    [
      "issue_id",
      "identifier",
      "title",
      "priority",
      "team_id",
      "workflow_state_id",
      "assignee_id",
      "project_id",
      "cycle_id",
      "creator_id",
      "parent_id",
      "label_ids",
    ],
    2410,
  ),
  object(
    "comments",
    "comment_id",
    ["comment_id", "issue_id", "user_id", "parent_id", "body"],
    6120,
  ),
];
// linear.go's linearForeignKeys: a nested object's column names its table.
const fk = (column: string, table: string, referenced = column) => ({
  column,
  referencedTable: table,
  referencedColumn: referenced,
});
const linearForeignKeys: Record<string, ConnectorForeignKey[]> = {
  teams: [fk("parent_id", "teams", "team_id")],
  projects: [
    fk("lead_id", "users", "user_id"),
    fk("creator_id", "users", "user_id"),
  ],
  cycles: [fk("team_id", "teams")],
  workflow_states: [fk("team_id", "teams")],
  issue_labels: [
    fk("team_id", "teams"),
    fk("parent_id", "issue_labels", "label_id"),
    fk("creator_id", "users", "user_id"),
  ],
  issues: [
    fk("team_id", "teams"),
    fk("workflow_state_id", "workflow_states"),
    fk("assignee_id", "users", "user_id"),
    fk("creator_id", "users", "user_id"),
    fk("project_id", "projects"),
    fk("cycle_id", "cycles"),
    fk("parent_id", "issues", "issue_id"),
  ],
  comments: [
    fk("issue_id", "issues"),
    fk("user_id", "users"),
    fk("parent_id", "comments", "comment_id"),
  ],
};

// Cal.com's API v2 (api.cal.com), as calcom.go reads it: the key's user, its
// teams and their members, event types, schedules, and bookings with their
// attendees and hosts. A booking is keyed by its uid, which a reschedule
// replaces; an organization is a team.
const calcomObjects = [
  object(
    "users",
    "user_id",
    [
      "user_id",
      "email",
      "name",
      "username",
      "time_zone",
      "default_schedule_id",
      "organization_id",
    ],
    14,
  ),
  object(
    "teams",
    "team_id",
    ["team_id", "name", "slug", "parent_id", "is_organization"],
    3,
  ),
  object(
    "team_memberships",
    "membership_id",
    ["membership_id", "team_id", "user_id", "role", "accepted"],
    16,
  ),
  object(
    "event_types",
    "event_type_id",
    [
      "event_type_id",
      "title",
      "slug",
      "length_in_minutes",
      "owner_id",
      "team_id",
      "parent_event_type_id",
      "schedule_id",
      "hidden",
    ],
    11,
  ),
  object(
    "schedules",
    "schedule_id",
    ["schedule_id", "owner_id", "name", "time_zone", "is_default"],
    8,
  ),
  object(
    "bookings",
    "booking_uid",
    [
      "booking_uid",
      "booking_id",
      "title",
      "status",
      "start",
      "end",
      "event_type_id",
      "rescheduled_from_uid",
      "rescheduled_to_uid",
      "created_at",
      "updated_at",
    ],
    864,
  ),
  object(
    "booking_attendees",
    ["booking_uid", "email"],
    ["booking_uid", "email", "name", "time_zone", "absent"],
    1237,
  ),
  object(
    "booking_hosts",
    ["booking_uid", "user_id"],
    ["booking_uid", "user_id", "email", "name"],
    871,
  ),
];
const calcomForeignKeys: Record<string, ConnectorForeignKey[]> = {
  users: [
    fk("default_schedule_id", "schedules", "schedule_id"),
    fk("organization_id", "teams", "team_id"),
  ],
  teams: [fk("parent_id", "teams", "team_id")],
  team_memberships: [fk("team_id", "teams"), fk("user_id", "users")],
  event_types: [
    fk("owner_id", "users", "user_id"),
    fk("team_id", "teams"),
    fk("parent_event_type_id", "event_types", "event_type_id"),
    fk("schedule_id", "schedules"),
  ],
  schedules: [fk("owner_id", "users", "user_id")],
  bookings: [
    fk("event_type_id", "event_types"),
    fk("rescheduled_from_uid", "bookings", "booking_uid"),
    fk("rescheduled_to_uid", "bookings", "booking_uid"),
  ],
  booking_attendees: [fk("booking_uid", "bookings")],
  booking_hosts: [fk("booking_uid", "bookings"), fk("user_id", "users")],
};
// What a key of an account without teams cannot read.
const calcomTeams = new Set(["teams", "team_memberships"]);

// Databuddy's query API (api.databuddy.cc), as databuddy.go reads it: the
// key's websites, and per website its query types over history_days. Every
// row but a website's carries its website_id and is keyed within its website.
const databuddyObjects = [
  object(
    "websites",
    "website_id",
    ["website_id", "name", "domain", "is_public", "created_at"],
    2,
  ),
  object(
    "daily_metrics",
    ["website_id", "date"],
    [
      "website_id",
      "date",
      "pageviews",
      "visitors",
      "sessions",
      "bounce_rate",
      "avg_session_duration",
    ],
    180,
  ),
  object(
    "pages",
    ["website_id", "path"],
    ["website_id", "path", "pageviews", "visitors", "percentage"],
    146,
  ),
  object(
    "referrers",
    ["website_id", "referrer"],
    ["website_id", "referrer", "pageviews", "visitors", "percentage"],
    38,
  ),
  object(
    "custom_events",
    ["website_id", "event_name"],
    [
      "website_id",
      "event_name",
      "total_events",
      "unique_users",
      "unique_sessions",
      "first_occurrence",
      "last_occurrence",
    ],
    9,
  ),
  object(
    "custom_events_daily",
    ["website_id", "event_name", "date"],
    ["website_id", "event_name", "date", "bucket_start", "total_events"],
    640,
  ),
  // One row an occurrence, keyed by a hash of its fields (Databuddy gives
  // none an id), its properties an object.
  object(
    "custom_event_occurrences",
    ["website_id", "event_id"],
    [
      "website_id",
      "event_id",
      "event_name",
      "timestamp",
      "date",
      "namespace",
      "path",
      "source",
      "anonymous_id",
      "session_id",
      "properties",
    ],
    5210,
  ),
  object(
    "sessions",
    ["website_id", "session_id"],
    [
      "session_id",
      "website_id",
      "visitor_id",
      "first_visit",
      "last_visit",
      "duration",
      "page_views",
      "country",
      "referrer",
      "device_type",
      "browser_name",
    ],
    4210,
  ),
  object(
    "profiles",
    ["website_id", "visitor_id"],
    [
      "visitor_id",
      "website_id",
      "profile_id",
      "first_visit",
      "last_visit",
      "session_count",
      "total_events",
      "country",
    ],
    2875,
  ),
];
const databuddyForeignKeys: Record<string, ConnectorForeignKey[]> =
  Object.fromEntries(
    databuddyObjects
      .slice(1)
      .map((o) => [o.name, [fk("website_id", "websites")]]),
  );
// The websites every mock Databuddy key reads, and what a key without
// website permission can't query.
const databuddySites = ["web_acme", "web_docs"];
const databuddyPermitted = new Set([
  "custom_events",
  "custom_events_daily",
  "custom_event_occurrences",
  "profiles",
]);

// Granola's public API (public-api.granola.ai), as granola.go reads it: the
// notes the key's scopes read with their owner, calendar event and summary,
// one row per person a note lists as an attendee or its event invited, the
// folders notes sit in, and the spaces folders sit in. Attachments are not
// synced; each note's summary, and its transcript when the connection says
// so, are documents (`documentStreams`).
const granolaObjects = [
  object(
    "notes",
    "note_id",
    [
      "note_id",
      "title",
      "owner_name",
      "owner_email",
      "created_at",
      "updated_at",
      "web_url",
      "calendar_event_id",
      "calendar_event_title",
      "organiser_email",
      "scheduled_start_time",
      "scheduled_end_time",
      "summary_text",
      "summary_markdown",
    ],
    418,
  ),
  object(
    "note_attendees",
    ["note_id", "email"],
    ["note_id", "email", "name", "attended", "invited"],
    1306,
  ),
  object(
    "note_folders",
    ["note_id", "folder_id"],
    ["note_id", "folder_id"],
    377,
  ),
  object(
    "folders",
    "folder_id",
    ["folder_id", "name", "parent_folder_id", "space_id"],
    12,
  ),
  object("spaces", "space_id", ["space_id", "name"], 3),
];
const granolaForeignKeys: Record<string, ConnectorForeignKey[]> = {
  note_attendees: [fk("note_id", "notes")],
  note_folders: [fk("note_id", "notes"), fk("folder_id", "folders")],
  folders: [
    fk("parent_folder_id", "folders", "folder_id"),
    fk("space_id", "spaces"),
  ],
};

const SLACK_TEAM = "T0MOCKACME",
  // The mock app's bot user, which the no-channels warning names.
  SLACK_BOT = "Foundry",
  SLACK_BOT_ID = "U0MOCKBOT";
// The workspace's people, as users.list lists them: the mock's Foundry
// members (Ada, Alan and Eve) by the emails they sign in with, the people
// who write its messages, a guest from a partner (is_restricted), and the
// app's bot, which has no email.
const slackUsers: {
  id: string;
  name: string;
  email?: string;
  guest?: true;
}[] = [
  { id: "U0MOCKADA", name: "Ada Lovelace", email: "ada@example.com" },
  { id: "U0MOCKALN", name: "Alan Turing", email: "alan@example.com" },
  { id: "U0MOCKEVE", name: "Eve Adler", email: "eve@example.com" },
  { id: "U0MOCKHDY", name: "Hedy Lamarr", email: "hedy@example.com" },
  { id: "U0MOCKMGT", name: "Margaret Hamilton", email: "margaret@example.com" },
  {
    id: "U0MOCKGST",
    name: "Grace Hopper",
    email: "Grace.Hopper@Partner.example",
    guest: true,
  },
  { id: SLACK_BOT_ID, name: SLACK_BOT },
];
// The workspace's channels and their members, by user id: the app is in
// each its bot is a member of (all but #random), unless its token contains
// "lonely" (in none). #leadership is private, without Eve; the guest is in
// #support only. Each channel the app is in says one of its lines a day.
const slackChannels: {
  id: string;
  name: string;
  private?: true;
  members: string[];
  lines: string[];
}[] = [
  {
    id: "C0MOCKGEN",
    name: "general",
    members: [
      "U0MOCKADA",
      "U0MOCKALN",
      "U0MOCKEVE",
      "U0MOCKHDY",
      "U0MOCKMGT",
      SLACK_BOT_ID,
    ],
    lines: [
      "Morning all: the weekly metrics are in Notion.",
      "Reminder that the all-hands moves to Thursday this week.",
      "Welcome Margaret, who joins the platform team today!",
      "The office is closed on Friday for the move.",
      "The Q4 planning doc is ready for comments.",
    ],
  },
  {
    id: "C0MOCKSAL",
    name: "sales",
    members: ["U0MOCKADA", "U0MOCKALN", "U0MOCKEVE", "U0MOCKMGT", SLACK_BOT_ID],
    lines: [
      "The Globex renewal is on track for the end of the month.",
      "Initech asked for a revised quote for 40 seats.",
      "Umbrella Holdings wants a call about the Enterprise plan.",
      "Closed the Hooli expansion: 25 more seats from November.",
      "Pipeline review moved to 3pm.",
    ],
  },
  {
    id: "C0MOCKSUP",
    name: "support",
    members: ["U0MOCKADA", "U0MOCKEVE", "U0MOCKHDY", "U0MOCKGST", SLACK_BOT_ID],
    lines: [
      "Globex reported slow CSV exports again; the ticket is with engineering.",
      "Initech can't reset passwords for two users, looking now.",
      "The queue is clear, nice work everyone.",
      "Umbrella Holdings asked how to rotate their API key.",
      "The new macro for refund requests is live.",
    ],
  },
  {
    id: "C0MOCKENG",
    name: "engineering",
    members: ["U0MOCKALN", "U0MOCKHDY", "U0MOCKMGT", SLACK_BOT_ID],
    lines: [
      "The billing webhooks fix is deployed.",
      "The Postgres upgrade is scheduled for Saturday 06:00 UTC.",
      "The flaky export test is quarantined until Monday.",
      "Code freeze starts Wednesday for the release.",
      "Error rates are back to normal after the rollback.",
    ],
  },
  {
    id: "C0MOCKRND",
    name: "random",
    members: ["U0MOCKADA", "U0MOCKALN", "U0MOCKEVE", "U0MOCKHDY", "U0MOCKMGT"],
    lines: [],
  },
  {
    id: "C0MOCKLDR",
    name: "leadership",
    private: true,
    members: ["U0MOCKADA", "U0MOCKALN", "U0MOCKHDY", SLACK_BOT_ID],
    lines: [
      "The board pack for Thursday is in the shared drive.",
      "Hiring plan: two more engineers in Q1.",
      "The Hooli acquisition talks are paused until January.",
      "The compensation review closes on Friday.",
      "Next year's draft budget is ready for comments.",
    ],
  },
];
/** The channels the app is in: its bot is a member, and its token isn't "lonely". */
const slackChannelsIn = (src: Source) =>
  src.secret.includes("lonely")
    ? []
    : slackChannels.filter((c) => c.members.includes(SLACK_BOT_ID));

// Slack's Web API (slack.com/api), as slack.go reads it with a bot token:
// the workspace's people, its channels, and the members and the messages
// of the channels the app is in, over the last history_days. A message is
// keyed by its channel and ts, and is one conversations.history lists: a
// thread's replies show only in its day's document. channel_days holds one
// row per channel and day with messages, each a document
// (`documentStreams`). Messages and days need the history scope of the
// channels the app is in (channels:history for public ones, groups:history
// for private); without it they are unavailable, saying which scope to add.
const slackObjects = [
  object(
    "users",
    "user_id",
    [
      "user_id",
      "team_id",
      "name",
      "real_name",
      "display_name",
      "email",
      "title",
      "is_bot",
      "is_admin",
      "is_owner",
      "is_restricted",
      "is_ultra_restricted",
      "deleted",
      "tz",
      "updated_at",
    ],
    slackUsers.length,
  ),
  object(
    "channels",
    "channel_id",
    [
      "channel_id",
      "name",
      "is_private",
      "is_archived",
      "is_member",
      "topic",
      "purpose",
      "creator_id",
      "created_at",
      "num_members",
    ],
    slackChannels.length,
  ),
  object(
    "channel_members",
    ["channel_id", "user_id"],
    ["channel_id", "user_id"],
    // conversations.members of each channel the app is in.
    slackChannels
      .filter((c) => c.members.includes(SLACK_BOT_ID))
      .reduce((n, c) => n + c.members.length, 0),
  ),
  object(
    "messages",
    "message_id",
    [
      "message_id",
      "channel_id",
      "day",
      "channel_day_id",
      "ts",
      "thread_ts",
      "user_id",
      "bot_id",
      "subtype",
      "text",
      "attached_text",
      "sent_at",
      "edited_at",
      "reply_count",
      "reply_users_count",
      "latest_reply_at",
    ],
    0,
  ),
  object(
    "channel_days",
    "channel_day_id",
    [
      "channel_day_id",
      "channel_id",
      "day",
      "message_count",
      "first_message_at",
      "last_message_at",
    ],
    0,
  ),
];
const slackForeignKeys: Record<string, ConnectorForeignKey[]> = {
  channels: [fk("creator_id", "users", "user_id")],
  channel_members: [fk("channel_id", "channels"), fk("user_id", "users")],
  messages: [
    fk("channel_id", "channels"),
    fk("user_id", "users"),
    fk("channel_day_id", "channel_days"),
  ],
  channel_days: [fk("channel_id", "channels")],
};
// The scope each table needs of the mock's public channels; a token
// containing "noscope" lacks channels:history and groups:history, so no
// channel's history can be read.
const slackScopes: Record<string, string> = {
  users: "users:read",
  channels: "channels:read",
  channel_members: "channels:read",
  messages: "channels:history",
  channel_days: "channels:history",
};
// The mock's people in Slack, Notion and Google Workspace.
const PEOPLE_AT_WORK = [
  "Ada Lovelace",
  "Alan Turing",
  "Hedy Lamarr",
  "Margaret Hamilton",
];
const SLACK_REPLIES = [
  "Thanks, on it.",
  "Great news!",
  "Can you add it to the tracker?",
  "I'll follow up this afternoon.",
  "Noted, thanks for the heads-up.",
];

// Notion's API (api.notion.com), as notion.go reads it with an internal
// integration's secret: the workspace's people, the pages shared with it
// (every shared database's rows among them), and each shared database
// (data source) as a table of its own, named by its title in snake_case
// and keyed by its pages' ids, with page_id, url, created_at,
// last_edited_at and a column per property in name order (a date's end
// too), typed by the JSON it holds. The kind gives a name two would take
// to the oldest, and the others, or a title that is users or pages, take
// it with "__" and their id's suffix; the mock's titles and properties
// take none. A test shows the first rows of each of the oldest 20
// databases. Each shared page with a body is a document.
type NotionTable = {
  name: string;
  columns: [name: string, type: string, nullable?: true][];
  preview: Record<string, unknown>[];
  rows: number;
};
const notionUsers = Object.fromEntries(
  PEOPLE_AT_WORK.map((name, i) => [
    name,
    `6f1c${String(i + 1).padStart(4, "0")}-2b3a-4c5d-9e8f-1a2b3c4d5e6f`,
  ]),
);
const notionRow = (n: number, title: string, row: Record<string, unknown>) => {
  const id = `1b7e${String(n).padStart(4, "0")}-3c2d-4e5f-8a9b-0c1d2e3f4a5b`;
  return {
    page_id: id,
    url: `https://www.notion.so/${title.replace(/\W+/g, "-")}-${id.replaceAll("-", "")}`,
    created_at: `2026-0${(n % 9) + 1}-12T10:00:00Z`,
    last_edited_at: `2026-10-${String((n % 27) + 1).padStart(2, "0")}T16:30:00Z`,
    ...row,
  };
};
const notionRowColumns: NotionTable["columns"] = [
  ["page_id", "string"],
  ["url", "string", true],
  ["created_at", "string"],
  ["last_edited_at", "string"],
];
const notionTables: NotionTable[] = [
  {
    name: "users",
    columns: [
      ["user_id", "string"],
      ["type", "string"],
      ["name", "string", true],
      ["email", "string", true],
    ],
    preview: [],
    rows: 12,
  },
  {
    // 74 pages outside a database, 60 of them with a body, and the 59 rows
    // of the two databases below.
    name: "pages",
    columns: [
      ["page_id", "string"],
      ["title", "string", true],
      ["url", "string", true],
      ["parent_type", "string", true],
      ["parent_id", "string", true],
      ["data_source_id", "string", true],
      ["created_at", "string"],
      ["last_edited_at", "string"],
      ["created_by_id", "string", true],
      ["last_edited_by_id", "string", true],
    ],
    preview: [],
    rows: 74 + 38 + 21,
  },
  {
    // "Customer Accounts": ARR, Active, Name, Owner, Renewal date, Stage.
    name: "customer_accounts",
    columns: [
      ...notionRowColumns,
      ["arr", "number", true],
      ["active", "boolean", true],
      ["name", "string", true],
      ["owner", "array", true],
      ["renewal_date", "string", true],
      ["renewal_date_end", "string", true],
      ["stage", "string", true],
    ],
    preview: (
      [
        ["Globex", "Customer", 48000, "2026-11-30", "Ada Lovelace", true],
        ["Initech", "Customer", 31200, "2027-01-15", "Alan Turing", true],
        ["Umbrella Holdings", "Prospect", null, null, "Ada Lovelace", true],
        ["Hooli", "Customer", 60000, "2027-03-01", "Hedy Lamarr", true],
        ["Vandelay Industries", "Churned", 0, null, "Alan Turing", false],
      ] as const
    ).map(([name, stage, arr, renewal, owner, active], i) =>
      notionRow(i + 1, name, {
        arr,
        active,
        name,
        owner: [notionUsers[owner]],
        renewal_date: renewal,
        renewal_date_end: null,
        stage,
      }),
    ),
    rows: 38,
  },
  {
    // "Projects": Due, Lead, Name, Status, Tags.
    name: "projects",
    columns: [
      ...notionRowColumns,
      ["due", "string", true],
      ["due_end", "string", true],
      ["lead", "array", true],
      ["name", "string", true],
      ["status", "string", true],
      ["tags", "array", true],
    ],
    preview: (
      [
        ["Self-serve onboarding", "In progress", "Hedy Lamarr", "2026-11-14"],
        ["Billing migration", "Done", "Alan Turing", "2026-09-30"],
        ["SSO for Enterprise", "Not started", "Margaret Hamilton", null],
        ["Data export API", "In progress", "Ada Lovelace", "2026-12-05"],
        ["Q4 launch", "Planned", "Ada Lovelace", "2026-12-15"],
      ] as const
    ).map(([name, status, lead, due], i) =>
      notionRow(i + 101, name, {
        due,
        due_end: null,
        lead: [notionUsers[lead]],
        name,
        status,
        tags: i % 2 ? ["platform"] : ["growth", "q4"],
      }),
    ),
    rows: 21,
  },
];
const notionForeignKeys: Record<string, ConnectorForeignKey[]> = {
  pages: [
    fk("created_by_id", "users", "user_id"),
    fk("last_edited_by_id", "users", "user_id"),
  ],
};
const NOTION_PAGE_TITLES = [
  "Onboarding playbook",
  "Globex account plan",
  "Incident runbook",
  "Pricing FAQ",
  "Hiring process",
  "Weekly metrics",
  "Roadmap 2027",
  "Security policy",
  "Support escalation guide",
  "Engineering principles",
];
// How often notion.go reads a page's document again though it shows no
// edit, in seconds.
const NOTION_REREAD = 7 * 24 * 3600;
// The pages with a body, newest edit first: each a document.
const notionPages = Array.from({ length: 60 }, (_, i) => {
  const title = NOTION_PAGE_TITLES[i % NOTION_PAGE_TITLES.length]!,
    id = `2a1f${String(i + 1).padStart(4, "0")}-6c3b-4d2e-9f1a-7b8c9d0e1f2a`;
  return {
    id,
    title,
    url: `https://www.notion.so/${title.replace(/\W+/g, "-")}-${id.replaceAll("-", "")}`,
    editedAt: new Date(
      Date.parse("2026-10-27T14:05:00.000Z") - i * 29 * 3_600_000,
    ).toISOString(),
    owner: PEOPLE_AT_WORK[i % PEOPLE_AT_WORK.length]!,
  };
});

// Google Workspace's APIs (googleapis.com), as google.go reads them as one
// user through a service account's domain-wide delegation: the Directory's
// users (an admin's), the Drive files the user can open (My Drive and what
// is shared with them, then each shared drive), their calendars, and the
// events of the last event_days (and the next 30) with their attendees,
// saying when Google left them out. Each Google Doc the user may download
// is a document, exported as Markdown without its images. A scope the
// admin didn't delegate makes its API's tables unavailable.
const googleObjects = [
  object(
    "users",
    "user_id",
    [
      "user_id",
      "primary_email",
      "full_name",
      "given_name",
      "family_name",
      "is_admin",
      "suspended",
      "archived",
      "org_unit_path",
      "title",
      "department",
      "manager_email",
      "created_at",
      "last_login_at",
    ],
    26,
  ),
  object(
    "files",
    "file_id",
    [
      "file_id",
      "name",
      "mime_type",
      "drive_id",
      "parent_id",
      "folder_path",
      "owner_email",
      "last_modifying_user_email",
      "created_at",
      "modified_at",
      "size",
      "md5_checksum",
      "web_view_link",
      "shared",
      "starred",
      "document_exclusion",
    ],
    312,
  ),
  object(
    "calendars",
    "calendar_id",
    [
      "calendar_id",
      "summary",
      "description",
      "time_zone",
      "access_role",
      "primary",
    ],
    6,
  ),
  object(
    "calendar_events",
    "event_id",
    [
      "event_id",
      "calendar_id",
      "ical_uid",
      "summary",
      "description",
      "location",
      "status",
      "start_at",
      "end_at",
      "all_day",
      "organizer_email",
      "creator_email",
      "recurring_event_id",
      "html_link",
      "created_at",
      "updated_at",
      "attendee_count",
      "attendees_omitted",
    ],
    684,
  ),
  object(
    "event_attendees",
    ["event_id", "email"],
    [
      "event_id",
      "email",
      "display_name",
      "response_status",
      "optional",
      "organizer",
      "is_self",
    ],
    2140,
  ),
];
const googleForeignKeys: Record<string, ConnectorForeignKey[]> = {
  calendar_events: [fk("calendar_id", "calendars")],
  event_attendees: [fk("event_id", "calendar_events")],
};
// The scope each table's API needs; a key whose client_email contains
// "nocalendar" wasn't delegated Calendar's.
const googleScopes: Record<string, string> = {
  users: "admin.directory.user.readonly",
  files: "drive.readonly",
  calendars: "calendar.readonly",
  calendar_events: "calendar.readonly",
  event_attendees: "calendar.readonly",
};
const GOOGLE_DOC_NAMES = [
  "Q4 planning",
  "Globex renewal brief",
  "Board update: October",
  "Customer onboarding checklist",
  "Security review",
  "Sales playbook",
  "Initech proposal",
  "Hiring plan 2027",
  "Support escalation guide",
  "Product roadmap",
  "Team offsite notes",
  "Pricing proposal",
  "Umbrella Holdings call notes",
  "Engineering principles",
];
// The Drive folders the mock's files are in, by id, with each one's parent:
// in My Drive, Sales, with Deals under it, and Board; and the shared drive
// Legal, whose id is its top folder's. The Docs are in Sales, Deals and
// Board in turn, the transcripts in Deals and the PDFs at Legal's top.
const GOOGLE_SALES = "1mockFolderSalesaBcDeFgHiJkLmNoPq",
  GOOGLE_DEALS = "1mockFolderDealsaBcDeFgHiJkLmNoPq",
  GOOGLE_BOARD = "1mockFolderBoardaBcDeFgHiJkLmNoPq",
  GOOGLE_LEGAL = "0AmockDriveLegalUk9PVA";
const googleFolders: Record<string, string> = {
  [GOOGLE_SALES]: "",
  [GOOGLE_DEALS]: GOOGLE_SALES,
  [GOOGLE_BOARD]: "",
};
const googleFolderNames: Record<string, string> = {
  [GOOGLE_SALES]: "Sales",
  [GOOGLE_DEALS]: "Deals",
  [GOOGLE_BOARD]: "Board",
  [GOOGLE_LEGAL]: "Legal",
};

/**
 * Whether a Google Workspace connection reads the files of `folder`: every
 * folder without a folder scope, else a chosen one and every folder under
 * one, as google.go's scope keeps them.
 */
function googleKeeps(s: { driveFolders?: { folderIds?: string[] } }) {
  const chosen = s.driveFolders && new Set(s.driveFolders.folderIds || []);
  return (folder: string) =>
    chosen ? googleNearest(folder, chosen) !== "" : folder !== "";
}

/**
 * The nearest folder of `chosen` that holds what is in `folder`: itself, or
 * the first chosen one above it; "" for none.
 */
function googleNearest(folder: string, chosen: ReadonlySet<string>) {
  let at = folder;
  while (at && !chosen.has(at)) at = googleFolders[at] || "";
  return at;
}

// The Docs in Drive, newest change first, each owned by one of the people
// ("ada@example.com").
const googleDocs = GOOGLE_DOC_NAMES.map((name, i) => {
  const id = `1mockDoc${String(i + 1).padStart(4, "0")}aBcDeFgHiJkLmNoPq`;
  return {
    id,
    name,
    folder: [GOOGLE_SALES, GOOGLE_DEALS, GOOGLE_BOARD][i % 3]!,
    // Its webViewLink.
    link: `https://docs.google.com/document/d/${id}/edit?usp=drivesdk`,
    owner: `${PEOPLE_AT_WORK[i % PEOPLE_AT_WORK.length]!.split(" ")[0]!.toLowerCase()}@example.com`,
    modifiedAt: new Date(
      Date.parse("2026-10-27T16:20:00.000Z") - i * 61 * 3_600_000,
    ).toISOString(),
    // Drive's version of the file.
    driveVersion: String(40 + i * 3),
  };
});

// The meeting transcripts in Drive (.vtt files), newest first: who spoke
// and what they said, naming Acme's Stripe customers.
const googleTranscripts = [
  {
    name: "Globex renewal call.vtt",
    turns: [
      [
        "Ada Lovelace",
        "Globex wants a three year renewal starting in January.",
      ],
      ["Grace Hopper", "They asked for the same discount Initech has."],
      ["Ada Lovelace", "I'll send Globex the order form today."],
    ],
  },
  {
    name: "Weekly pipeline review.vtt",
    turns: [
      ["Grace Hopper", "Initech signed the expansion on Monday."],
      ["Alan Turing", "Umbrella Holdings is still waiting on legal."],
    ],
  },
  {
    name: "Initech kickoff.vtt",
    turns: [
      ["Katherine Johnson", "Initech's rollout starts with the finance team."],
      ["Ada Lovelace", "Their invoices go to the new billing contact."],
    ],
  },
  {
    name: "Board prep.vtt",
    turns: [
      ["Ada Lovelace", "Revenue from Globex and Initech grew this quarter."],
    ],
  },
].map((t, i) => {
  const id = `1mockVtt${String(i + 1).padStart(4, "0")}aBcDeFgHiJkLmNoPq`;
  return {
    ...t,
    id,
    folder: GOOGLE_DEALS,
    link: `https://drive.google.com/file/d/${id}/view?usp=drivesdk`,
    owner: "ada@example.com",
    modifiedAt: new Date(
      Date.parse("2026-11-06T15:00:00.000Z") - i * 49 * 3_600_000,
    ).toISOString(),
    driveVersion: String(3 + i),
  };
});

// The PDFs in Drive, newest first: pages of text naming Acme's Stripe
// customers, a scan with none, and one its owner keeps viewers from
// downloading, which google.go withholds, so it is never a document. The
// pricing terms are edited before every sync: their modified time is the
// sync's, and their text says so.
const googlePdfs = [
  {
    name: "Globex order form.pdf",
    pages: [
      [
        "Order form",
        "Customer: Globex",
        "Term: three years from 1 January 2027.",
      ],
      ["Signed by Ada Lovelace for Acme."],
    ],
  },
  {
    name: "Pricing terms (edited).pdf",
    pages: [["Pricing terms", "Initech pays annually in advance."]],
  },
  { name: "Signed MSA (scan).pdf", pages: [[]] },
  {
    name: "Board pack.pdf",
    pages: [["Board pack", "Revenue by customer."]],
    withheld: true,
  },
].map((p, i) => {
  const id = `1mockPdf${String(i + 1).padStart(4, "0")}aBcDeFgHiJkLmNoPq`;
  return {
    ...p,
    id,
    folder: GOOGLE_LEGAL,
    link: `https://drive.google.com/file/d/${id}/view?usp=drivesdk`,
    owner: "ada@example.com",
    modifiedAt: new Date(
      Date.parse("2026-11-05T12:00:00.000Z") - i * 53 * 3_600_000,
    ).toISOString(),
    driveVersion: String(7 + i),
  };
});

// The Sheets and Office files in Drive, as google.go writes their text.
const googleOfficeFiles = [
  {
    name: "Supplier terms.xlsx",
    content: "## Terms\n\nSupplier | Payment days\nGlobex | 14",
  },
  {
    name: "Delivery terms.docx",
    content: "Globex delivers within 14 days.",
  },
].map((f, i) => ({
  ...f,
  id: `1mockOffice${String(i + 1).padStart(4, "0")}aBcDeFgHiJkLmNoPq`,
  folder: GOOGLE_LEGAL,
  owner: "ada@example.com",
  modifiedAt: new Date(
    Date.parse("2026-11-04T09:00:00.000Z") - i * 41 * 3_600_000,
  ).toISOString(),
  driveVersion: String(2 + i),
}));

// The Slides and text files in Drive, as google.go writes their text.
const googleTextFiles = [
  { name: "Kickoff deck", content: "Globex kickoff\nStart in January." },
  { name: "Price list.csv", content: "product,price\nStarter,49" },
].map((f, i) => ({
  ...f,
  id: `1mockText${String(i + 1).padStart(4, "0")}aBcDeFgHiJkLmNoPq`,
  folder: GOOGLE_LEGAL,
  owner: "ada@example.com",
  modifiedAt: new Date(
    Date.parse("2026-11-03T09:00:00.000Z") - i * 37 * 3_600_000,
  ).toISOString(),
  driveVersion: String(2 + i),
}));

// ---------------------------------------------------------------- Documents

/**
 * A stream: one kind of document a table's rows carry, kept per connector in
 * a set of its own (connector.Stream). `name` never changes; `title` names
 * the set.
 */
export type MockStream = {
  name: string;
  table: string;
  title: string;
  description: string;
  mediaType: "text/markdown" | "text/plain" | "text/vtt" | "application/pdf";
  // connector.KeepNewest(n): the set never holds more than the newest n by
  // their time, at every sync, and a document offered again with the same
  // text and a newer time moves up in place. Left out, the set keeps
  // foundry.documents.max_per_stream, as a sync of everything trims it.
  keepNewest?: number;
};
/**
 * The body of one row of a stream's table, as the source has it now: text,
 * or a PDF stream's file (connector.Document.Text).
 */
export type MockSourceDocument = {
  externalId: string;
  version: string;
  // The item's time at the source: it orders the stream, newest first.
  at: string;
  title: string;
  url: string;
  text: string | Buffer;
  // Why the source gives no file, in connector.MissReason's words: the set
  // keeps what it holds of the row.
  missed?: string;
};

const granolaStreams: MockStream[] = [
  {
    name: "notes",
    table: "notes",
    title: "Notes",
    description:
      "Each Granola meeting note as Markdown: its title, date, attendees and note id, then the summary Granola wrote.",
    mediaType: "text/markdown",
  },
  {
    name: "transcripts",
    table: "notes",
    title: "Transcripts",
    description:
      "Each Granola meeting's transcript as plain text: its title, date, attendees and note id, then one " +
      '"Speaker: words" line per thing said, naming the speaker when Granola knows them, else Me (the note\'s owner) or Them.',
    mediaType: "text/plain",
  },
];

// Granola's notes, one per row of the notes table, newest first. Note 3 is
// edited at the source before every sync: its title says "edited", and each
// sync reads a new updated_at and new text.
const NOTE_TITLES = [
  "Weekly pipeline review",
  "Globex renewal call",
  "Design crit: onboarding",
  "Hiring sync",
  "Initech kickoff",
  "1:1 Ada and Alan",
  "Roadmap planning",
  "Incident retro: billing webhooks",
];
const NOTE_PEOPLE = [
  ["Ada Lovelace", "ada@example.com"],
  ["Alan Turing", "alan@example.com"],
  ["Grace Hopper", "grace@globex.example.com"],
  ["Katherine Johnson", "katherine@initech.example.com"],
] as const;
const granolaNotes = Array.from({ length: 418 }, (_, i) => {
  const created = Date.parse("2026-10-20T15:00:00.000Z") - i * 17 * 3_600_000;
  return {
    id: `not_mock${String(i + 1).padStart(4, "0")}`,
    title:
      i === 2
        ? "Pricing review (edited)"
        : NOTE_TITLES[i % NOTE_TITLES.length]!,
    createdAt: new Date(created).toISOString(),
    updatedAt: new Date(created + 3_600_000).toISOString(),
    attendees: [NOTE_PEOPLE[i % 4]!, NOTE_PEOPLE[(i + 1) % 4]!] as const,
  };
});

const slackStream: MockStream = {
  name: "conversations",
  table: "channel_days",
  title: "Conversations",
  description:
    "Each day of one Slack channel the app is in, as Markdown: a heading with the channel and the UTC day, " +
    'the channel\'s name and id, then each message posted that day in time order as "**Name** HH:MM: text", in UTC, ' +
    "with the replies of a thread it started listed beneath it, dated when sent on a later day. Replies show only here, " +
    "so replies to a thread started before the kept days are left out, and a reply edited later reads as first written " +
    "until its day changes again. A day too long for one document keeps its earliest messages. People are named " +
    "by their Slack real name, else their handle, and mentions read @Name and #channel.",
  mediaType: "text/markdown",
};
const notionStream: MockStream = {
  name: "pages",
  table: "pages",
  title: "Pages",
  description:
    "Each Notion page shared with the integration, database rows included, as Markdown: its title and " +
    "page id, then the page's content as Notion exports it.",
  mediaType: "text/markdown",
};
// The same set under database rows only, as notion.go's notionRowsStream.
const notionRowsStream: MockStream = {
  ...notionStream,
  description:
    "Each row of the Notion databases the connection syncs, as Markdown: its title and page id, then the " +
    "row's page content as Notion exports it. Pages outside those databases are not read.",
};
// Whether a Notion connection reads only its databases' rows.
const notionRowsOnly = (n: NotionConnectorConfig) =>
  n.pages === "NOTION_PAGES_DATABASE_ROWS";
// The databases whose rows a Notion connection's pages hold under database
// rows only: the chosen ones, else every shared one.
const notionRowTables = (n: NotionConnectorConfig) =>
  notionTables.filter(
    (t) =>
      t.name !== "users" &&
      t.name !== "pages" &&
      (!n.tables?.length || n.tables.includes(t.name)),
  );
// A database's rows as pages: the first as its preview names them, the rest
// numbered, each with notionRow's id and url.
const notionRowPages = (t: NotionTable) => {
  const first = t.name === "projects" ? 101 : 1;
  return Array.from({ length: t.rows }, (_, i) => {
    const title = String(t.preview[i]?.name ?? `${t.name} ${i + 1}`),
      row = notionRow(first + i, title, {});
    return {
      id: row.page_id,
      title,
      url: row.url,
      editedAt: new Date(row.last_edited_at).toISOString(),
      owner: PEOPLE_AT_WORK[i % PEOPLE_AT_WORK.length]!,
    };
  });
};
const googleStream: MockStream = {
  name: "docs",
  table: "files",
  title: "Docs",
  description:
    "Each Google Doc the connection's user can open and download in Drive, as Markdown: its title, owner, last " +
    "modified time and file id, then the Doc's text as Drive exports it, with its headings, lists, tables and links; its " +
    "images are left out, keeping their alt text, and a Doc whose export is over Drive's 10 MB limit is its plain text.",
  mediaType: "text/markdown",
};
const googleTranscriptStream: MockStream = {
  name: "transcripts",
  table: "files",
  title: "Transcripts",
  description:
    "Each WebVTT transcript (.vtt file) of a meeting or call that the connection's user can open and download in " +
    "Drive, as its recording exported it: a note of its file name, owner, last modified time and file id, then its cues, " +
    "which are read as one line per turn with its start, its speaker when the file names them, and the words said.",
  mediaType: "text/vtt",
};
const googlePdfStream: MockStream = {
  name: "pdfs",
  table: "files",
  title: "PDFs",
  description:
    "Each PDF of at most 3 MiB that the connection's user can open and download in Drive, as the file itself: " +
    "its text is read once, page by page, as an uploaded PDF's is. A scan with no text layer, or an " +
    "encrypted or damaged PDF, is kept but has no text to read. A larger PDF gets no document, and its files row " +
    "says too_large in document_exclusion.",
  mediaType: "application/pdf",
};
/**
 * The streams of a Google Workspace connection's PDFs, each with the chosen
 * folder it holds the PDFs of: one for them all ("" is every folder), or
 * one per folder when each has a set of its own, as google_pdf_sets.go
 * names and titles them.
 */
function googlePdfStreams(
  chosen: GoogleDriveFolders | undefined,
): { stream: MockStream; folder: string }[] {
  if (!chosen?.pdfSetPerFolder)
    return [{ stream: googlePdfStream, folder: "" }];
  return (chosen.folderIds || []).map((folder) => {
    const name = googleFolderNames[folder] || `folder …${folder.slice(-6)}`;
    return {
      folder,
      stream: {
        ...googlePdfStream,
        name: `pdfs_${sha(folder, 26)}`,
        title: `PDFs in ${name}`,
        description:
          `The PDFs of the Drive folder ${name} (id ${folder}) and of the folders under it, but those ` +
          `with a set of their own. ${googlePdfStream.description}`,
      },
    };
  });
}
const googleOfficeStream: MockStream = {
  name: "office",
  table: "files",
  title: "Sheets and Office files",
  description:
    "Each Google Sheet, Excel (.xlsx) and Word (.docx) file that the connection's user can open and download " +
    "in Drive, as text: every sheet's cells row by row, or the document's paragraphs and table rows, without headers, " +
    "footnotes or images. A file over 10 MiB, a .xls or .doc file, or a damaged or protected one says that its " +
    "content was not read.",
  mediaType: "text/markdown",
};
const googleTextStream: MockStream = {
  name: "text",
  table: "files",
  title: "Slides and text files",
  description:
    "Each Google Slides presentation and plain text, CSV or XML file that the connection's user can open and " +
    "download in Drive, as plain text: its name, owner, last modified time and file id, then its text. A CSV or XML " +
    "file is its text as written, not typed rows. A file over 10 MiB or not in UTF-8 says that its content was not read.",
  mediaType: "text/plain",
};

const clock = (at: number) => new Date(at).toISOString().slice(11, 16);
/** The first `digits` hex digits of `text`'s SHA-256. */
const sha = (text: string, digits: number) =>
  createHash("sha256").update(text).digest("hex").slice(0, digits);
/**
 * The channel days a Slack sync at `syncedAt` reads, most recently active
 * first: each of the history_days before the sync's (the mock's channels
 * say nothing on the sync's own day) that a channel the app is in has
 * messages on (two of every three), each with a message, a reply in its
 * thread (every other day in the afternoon, after the day's last message)
 * and a later message. A day's messages are the same at every sync. Its
 * time is its latest activity, as slack.go's: its last message, or a
 * thread's latest reply when later.
 */
function slackDays(src: Source, syncedAt: string) {
  if (!("slack" in src.settings)) return [];
  const days = src.settings.slack.historyDays || 90,
    channels = slackChannelsIn(src),
    today = Date.parse(syncedAt.slice(0, 10));
  // Through Helix's Slack app, the messages Slack sent today
  // (POST /__mock/slack/feed): a day of their own per channel.
  const fed = src.settings.slack.helixApp
    ? slackChannels.flatMap((channel) => {
        const messages = (slackFeed.get(src.workspaceId) || [])
          .filter(
            (m) =>
              m.channel === channel.id &&
              m.at >= today &&
              m.at <= Date.parse(syncedAt),
          )
          .map((m) => ({ ...m, replies: [] }));
        return messages.length
          ? [
              {
                channel,
                day: syncedAt.slice(0, 10),
                messages,
                active: Math.max(...messages.map((m) => m.at)),
              },
            ]
          : [];
      })
    : [];
  return Array.from({ length: days }, (_, i) => today - (i + 1) * 86_400_000)
    .flatMap((midnight) => {
      const n = midnight / 86_400_000;
      return channels.flatMap((c, j) => {
        if ((n + j) % 3 === 0) return [];
        const minute = ((n * 7 + j * 11) % 40) + 5,
          at = (h: number, m: number) => midnight + (h * 60 + m) * 60_000,
          who = (k: number) =>
            PEOPLE_AT_WORK[(n + j + k) % PEOPLE_AT_WORK.length]!;
        const first = {
          at: at(9, minute),
          who: who(0),
          text: c.lines[n % c.lines.length]!,
          replies: [
            {
              at: at((n + j) % 2 ? 16 : 9, minute + 12),
              who: who(1),
              text: SLACK_REPLIES[(n + j) % SLACK_REPLIES.length]!,
            },
          ],
        };
        const second = {
          at: at(14, ((n * 5 + j * 13) % 50) + 5),
          who: who(2),
          text: c.lines[(n + 3) % c.lines.length]!,
          replies: [],
        };
        const messages = [first, second];
        return [
          {
            channel: c,
            day: new Date(midnight).toISOString().slice(0, 10),
            messages,
            active: Math.max(
              ...messages.flatMap((m) => [m.at, ...m.replies.map((r) => r.at)]),
            ),
          },
        ];
      });
    })
    .concat(fed)
    .sort(
      (a, b) =>
        b.active - a.active ||
        `${a.channel.id}:${a.day}`.localeCompare(`${b.channel.id}:${b.day}`),
    );
}

/**
 * The rows a Slack sync at `syncedAt` writes of each of its tables, as
 * slack.go writes them (keyed as `slackObjects` says): the people, the
 * channels, the members of each channel the app is in, each day a channel
 * has messages on, and each message history lists, keyed "<channel>:<ts>"
 * (a day "<channel>:<day>"), its author the user of that name.
 */
export function slackTableRows(
  src: Source,
  syncedAt: string,
): Record<string, Record<string, unknown>[]> {
  const userOf = (name: string) => slackUsers.find((u) => u.name === name)?.id;
  const days = slackDays(src, syncedAt);
  return {
    users: slackUsers.map((u) => ({
      user_id: u.id,
      team_id: SLACK_TEAM,
      name: u.name.split(" ")[0]!.toLowerCase(),
      real_name: u.name,
      email: u.email ?? null,
      is_bot: u.id === SLACK_BOT_ID,
      is_restricted: !!u.guest,
    })),
    channels: slackChannels.map((c) => ({
      channel_id: c.id,
      name: c.name,
      is_private: !!c.private,
      is_member: c.members.includes(SLACK_BOT_ID),
    })),
    channel_members: slackChannelsIn(src).flatMap((c) =>
      c.members.map((user_id) => ({ channel_id: c.id, user_id })),
    ),
    channel_days: days.map((d) => ({
      channel_day_id: `${d.channel.id}:${d.day}`,
      channel_id: d.channel.id,
      day: d.day,
      message_count: d.messages.length,
    })),
    messages: days.flatMap((d) =>
      d.messages.map((m) => {
        const ts = (m.at / 1000).toFixed(6);
        return {
          message_id: `${d.channel.id}:${ts}`,
          channel_id: d.channel.id,
          day: d.day,
          channel_day_id: `${d.channel.id}:${d.day}`,
          ts,
          user_id: userOf(m.who) ?? null,
          text: m.text,
          sent_at: new Date(m.at).toISOString(),
        };
      }),
    ),
  };
}

// Messages Slack sent Helix's Slack app, by Foundry workspace
// (POST /__mock/slack/feed): a Slack connection through the app reads
// them at its next sync, as the feed's change read does.
const slackFeed = new Map<
  string,
  { channel: string; who: string; text: string; at: number }[]
>();

/**
 * A message posted in a channel the app is in (by its id or name), which
 * Slack sends the workspace's app: its id, or null for no such channel.
 */
export function addSlackFeedMessage(
  workspaceId: string,
  channel: string,
  text: string,
): string | null {
  const found = slackChannels.find(
    (c) => c.lines.length && (c.id === channel || c.name === channel),
  );
  if (!found) return null;
  slackFeed.set(workspaceId, [
    ...(slackFeed.get(workspaceId) || []),
    { channel: found.id, who: PEOPLE_AT_WORK[0]!, text, at: Date.now() },
  ]);
  return found.id;
}

// Attio's REST API (api.attio.com/v2), as attio.go reads it with an access
// token: the workspace's members, its objects and lists, a table per object
// of its records and per list of its entries, its notes and its tasks with
// their assignees and the records they link. An object's table is named by
// its api_slug in snake_case, a list's by "list_" and its api_slug, keyed by
// record_id or entry_id, with record_id, created_at and web_url (a list's
// entry_id, parent_object, parent_record_id and created_at), then a column
// per attribute but created_at, which those hold (created_by, who made it,
// is one), holding its active value flattened as attio.go flattens it:
// a multiselect attribute a JSON array, never null, a currency's code in
// <slug>_currency, a single record reference's object in <slug>_object, a
// personal name's parts in <slug>_first_name and <slug>_last_name, an
// interaction's type in <slug>_type and a location the JSON object of its
// fields. Each table needs the scopes Attio's endpoints ask for; a token
// without them can't read it, and the table says which it lacks. A test
// shows the first rows of each object's and list's table. Each note with a
// body is a document in Notes, linking its record's page at the path the
// record's web_url gives its object (person, company, deal). Attio's API
// reads nothing changed since a time, so every sync reads every table in
// full.
type AttioTable = {
  name: string;
  key: string[];
  // As attio.go types them: "" for a column of no one JSON type.
  columns: [name: string, type: string, nullable?: true][];
  // The token scopes the table's reads need, as Attio's endpoints list them.
  scopes: string[];
  preview: Record<string, unknown>[];
  rows: number;
};
const ATTIO_WORKSPACE = "acme";
/** A UUID-shaped Attio id, one series per prefix (four hex digits). */
const attioId = (prefix: string, n: number) =>
  `${prefix}${String(n).padStart(4, "0")}-5e6f-4a7b-8c9d-0e1f2a3b4c5d`;
const attioAt = (n: number) =>
  new Date(Date.parse("2026-03-02T09:00:00.000Z") + n * 86_400_000)
    .toISOString()
    .replace(/Z$/, "000000Z");
const ATTIO_MEMBERS = [
  ["Ada", "Lovelace", "ada@example.com", "admin"],
  ["Alan", "Turing", "alan@example.com", "member"],
  ["Hedy", "Lamarr", "hedy@example.com", "member"],
  ["Margaret", "Hamilton", "margaret@example.com", "member"],
] as const;
const attioMember = (n: number) => attioId("3e3b", n + 1);
const ATTIO_COMPANIES = [
  ["Globex", "globex.example.com", "51-250", "London", "GB"],
  ["Initech", "initech.example.com", "251-1K", "Austin", "US"],
  ["Umbrella Holdings", "umbrella.example.com", "1K-5K", "Raccoon City", "US"],
  ["Hooli", "hooli.example.com", "5K-10K", "Palo Alto", "US"],
  ["Vandelay Industries", "vandelay.example.com", "11-50", "New York", "US"],
] as const;
const ATTIO_PEOPLE = [
  ["Grace", "Hopper", "Head of Operations", 0, "email"],
  ["Katherine", "Johnson", "VP Engineering", 1, "meeting"],
  ["Barbara", "Liskov", "CTO", 2, "calendar-event"],
  ["Frances", "Allen", "Procurement lead", 3, "email"],
  ["Radia", "Perlman", "Founder", 4, "meeting"],
] as const;
const attioCompany = (n: number) => attioId("c0a1", n + 1);
const attioPerson = (n: number) => attioId("a771", n + 1);
const attioDeal = (n: number) => attioId("dea1", n + 1);
const attioRecord = (
  prefix: string,
  noun: string,
  n: number,
  values: Record<string, unknown>,
) => {
  const id = attioId(prefix, n + 1);
  return {
    record_id: id,
    created_at: attioAt(n),
    web_url: `https://app.attio.com/${ATTIO_WORKSPACE}/${noun}/${id}`,
    ...values,
  };
};
const attioRecordColumns: AttioTable["columns"] = [
  ["record_id", "string"],
  ["created_at", "string", true],
  ["web_url", "string", true],
];
const attioEntryColumns: AttioTable["columns"] = [
  ["entry_id", "string"],
  ["parent_object", "string", true],
  ["parent_record_id", "string", true],
  ["created_at", "string", true],
];
const ATTIO_RECORDS = ["record_permission:read", "object_configuration:read"];
const ATTIO_TASKS = [
  "task:read",
  "object_configuration:read",
  "record_permission:read",
  "user_management:read",
];
const attioTables: AttioTable[] = [
  {
    name: "workspace_members",
    key: ["workspace_member_id"],
    columns: [
      ["workspace_member_id", "string"],
      ["first_name", "string", true],
      ["last_name", "string", true],
      ["email_address", "string", true],
      ["access_level", "string", true],
      ["created_at", "string", true],
    ],
    scopes: ["user_management:read"],
    preview: [],
    rows: ATTIO_MEMBERS.length,
  },
  {
    name: "objects",
    key: ["object_id"],
    columns: [
      ["object_id", "string"],
      ["api_slug", "string", true],
      ["singular_noun", "string", true],
      ["plural_noun", "string", true],
      ["created_at", "string", true],
    ],
    scopes: ["object_configuration:read"],
    preview: [],
    rows: 3,
  },
  {
    // The standard People object: Name (personal-name), Email addresses
    // (email-address, multiselect), Job title (text), Company
    // (record-reference), Primary location (location) and Last interaction
    // (interaction).
    name: "people",
    key: ["record_id"],
    columns: [
      ...attioRecordColumns,
      ["name", "string", true],
      ["name_first_name", "string", true],
      ["name_last_name", "string", true],
      ["email_addresses", "array"],
      ["job_title", "string", true],
      ["company", "string", true],
      ["company_object", "string", true],
      ["primary_location", "object", true],
      ["last_interaction", "string", true],
      ["last_interaction_type", "string", true],
      ["created_by", "string", true],
    ],
    scopes: ATTIO_RECORDS,
    preview: ATTIO_PEOPLE.map(([first, last, title, company, met], i) =>
      attioRecord("a771", "person", i, {
        name: `${first} ${last}`,
        name_first_name: first,
        name_last_name: last,
        email_addresses: [
          `${first.toLowerCase()}@${ATTIO_COMPANIES[company][1]}`,
        ],
        job_title: title,
        company: attioCompany(company),
        company_object: "companies",
        primary_location: {
          locality: ATTIO_COMPANIES[company][3],
          country_code: ATTIO_COMPANIES[company][4],
        },
        last_interaction: attioAt(220 - i * 3),
        last_interaction_type: met,
        created_by: attioMember(i % ATTIO_MEMBERS.length),
      }),
    ),
    rows: 240,
  },
  {
    // The standard Companies object: Name (text), Domains (domain,
    // multiselect), Description (text), Categories (select, multiselect),
    // Employee range (select), Primary location (location) and Team
    // (record-reference to people, multiselect).
    name: "companies",
    key: ["record_id"],
    columns: [
      ...attioRecordColumns,
      ["name", "string", true],
      ["domains", "array"],
      ["description", "string", true],
      ["categories", "array"],
      ["employee_range", "string", true],
      ["primary_location", "object", true],
      ["team", "array"],
      ["created_by", "string", true],
    ],
    scopes: ATTIO_RECORDS,
    preview: ATTIO_COMPANIES.map(([name, domain, range, city, country], i) =>
      attioRecord("c0a1", "company", i, {
        name,
        domains: [domain],
        description: i === 4 ? null : `${name} buys from Acme.`,
        categories: i % 2 ? ["SaaS"] : ["B2B", "Enterprise"],
        employee_range: range,
        primary_location: { locality: city, country_code: country },
        team: i === 4 ? [] : [attioPerson(i)],
        created_by: attioMember(0),
      }),
    ),
    rows: 85,
  },
  {
    // The standard Deals object: Deal name (text), Deal stage (status),
    // Deal owner (actor-reference), Deal value (currency), Associated
    // company (record-reference) and Associated people (record-reference,
    // multiselect).
    name: "deals",
    key: ["record_id"],
    columns: [
      ...attioRecordColumns,
      ["name", "string", true],
      ["stage", "string", true],
      ["owner", "string", true],
      ["value", "number", true],
      ["value_currency", "string", true],
      ["associated_company", "string", true],
      ["associated_company_object", "string", true],
      ["associated_people", "array"],
      ["created_by", "string", true],
    ],
    scopes: ATTIO_RECORDS,
    preview: (
      [
        ["Globex renewal", "Won", 48000, 0],
        ["Initech expansion", "In progress", 31200, 1],
        ["Umbrella pilot", "Lead", null, 2],
        ["Hooli platform deal", "In progress", 60000, 3],
        ["Vandelay win-back", "Lost", 0, 4],
      ] as const
    ).map(([name, stage, value, company], i) =>
      attioRecord("dea1", "deal", i, {
        name,
        stage,
        owner: attioMember(i % ATTIO_MEMBERS.length),
        value,
        value_currency: value === null ? null : "USD",
        associated_company: attioCompany(company),
        associated_company_object: "companies",
        associated_people: [attioPerson(company)],
        created_by: attioMember(i % ATTIO_MEMBERS.length),
      }),
    ),
    rows: 64,
  },
  {
    name: "lists",
    key: ["list_id"],
    columns: [
      ["list_id", "string"],
      ["api_slug", "string", true],
      ["name", "string", true],
      ["parent_object", "", true],
      ["created_at", "string", true],
    ],
    scopes: ["list_configuration:read"],
    preview: [],
    rows: 1,
  },
  {
    // The "Sales pipeline" list of companies: Stage (status), Owner
    // (actor-reference), Priority (select), Deal value (currency) and Next
    // step (text).
    name: "list_sales_pipeline",
    key: ["entry_id"],
    columns: [
      ...attioEntryColumns,
      ["stage", "string", true],
      ["owner", "string", true],
      ["priority", "string", true],
      ["deal_value", "number", true],
      ["deal_value_currency", "string", true],
      ["next_step", "string", true],
      ["created_by", "string", true],
    ],
    scopes: ["list_entry:read", "list_configuration:read"],
    preview: (
      [
        ["Closed won", "High", 48000, "Send the renewal order form"],
        ["Negotiation", "High", 31200, "Security review with their CTO"],
        ["Qualification", "Medium", null, null],
        ["Proposal", "Medium", 60000, "Pricing call on Thursday"],
        ["Closed lost", "Low", 0, null],
      ] as const
    ).map(([stage, priority, value, next], i) => ({
      entry_id: attioId("e471", i + 1),
      parent_object: "companies",
      parent_record_id: attioCompany(i),
      created_at: attioAt(40 + i),
      stage,
      owner: attioMember((i + 1) % ATTIO_MEMBERS.length),
      priority,
      deal_value: value,
      deal_value_currency: value === null ? null : "USD",
      next_step: next,
      created_by: attioMember((i + 1) % ATTIO_MEMBERS.length),
    })),
    rows: 48,
  },
  {
    // A note's body is its document, not a column.
    name: "notes",
    key: ["note_id"],
    columns: [
      ["note_id", "string"],
      ["parent_object", "string", true],
      ["parent_record_id", "string", true],
      ["title", "string", true],
      ["meeting_id", "string", true],
      ["created_by_type", "string", true],
      ["created_by_id", "string", true],
      ["created_at", "string"],
    ],
    scopes: [
      "note:read",
      "object_configuration:read",
      "record_permission:read",
    ],
    preview: [],
    rows: 24,
  },
  {
    name: "tasks",
    key: ["task_id"],
    columns: [
      ["task_id", "string"],
      ["content", "string", true],
      ["deadline_at", "string", true],
      ["is_completed", "boolean"],
      ["completed_at", "string", true],
      ["created_by_type", "string", true],
      ["created_by_id", "string", true],
      ["created_at", "string", true],
    ],
    scopes: ATTIO_TASKS,
    preview: [],
    rows: 37,
  },
  {
    // One row per person or team a task is assigned to.
    name: "task_assignees",
    key: ["task_id", "assignee_type", "assignee_id"],
    columns: [
      ["task_id", "string"],
      ["assignee_type", "string"],
      ["assignee_id", "string"],
    ],
    scopes: ATTIO_TASKS,
    preview: [],
    rows: 41,
  },
  {
    // One row per record a task links, its object by api_slug.
    name: "task_records",
    key: ["task_id", "target_object", "target_record_id"],
    columns: [
      ["task_id", "string"],
      ["target_object", "string"],
      ["target_record_id", "string"],
    ],
    scopes: ATTIO_TASKS,
    preview: [],
    rows: 52,
  },
];
// A task's assignees and linked records hang off it; record references are
// polymorphic (any object), so nothing else links.
const attioForeignKeys: Record<string, ConnectorForeignKey[]> = {
  task_assignees: [fk("task_id", "tasks")],
  task_records: [fk("task_id", "tasks")],
};
/**
 * The scopes a mock Attio token holds: every read scope, but one containing
 * "noscope" lacks note:read and task:read.
 */
const attioScopes = (secret: string) =>
  new Set(
    [
      "user_management:read",
      "object_configuration:read",
      "record_permission:read",
      "list_configuration:read",
      "list_entry:read",
      "note:read",
      "task:read",
    ].filter(
      (s) =>
        !secret.includes("noscope") || (s !== "note:read" && s !== "task:read"),
    ),
  );

const attioNotesStream: MockStream = {
  name: "notes",
  table: "notes",
  title: "Notes",
  description:
    "Notes written in Attio on its records, one document each: the note's title as a heading, then its " +
    "Markdown body. The notes table names the record each is on (parent_object, parent_record_id), its meeting " +
    "and who wrote it.",
  mediaType: "text/markdown",
};
const ATTIO_NOTES = [
  [
    "Discovery call",
    "## Context\n\n- {who} runs operations and owns the budget.\n- They track renewals in spreadsheets today.\n\n## Next steps\n\n1. Send the **security overview**.\n2. Book a demo with the wider team.",
  ],
  [
    "Pricing follow-up",
    "{who} asked for annual pricing with a *volume discount*. We offered 12% off for a two-year term.",
  ],
  [
    "Renewal check-in",
    "## Summary\n\n- Renewal is on track for next quarter.\n- {who} wants SSO before signing.\n\nSee [the renewal terms](https://example.com/terms).",
  ],
  [
    "Security review",
    "- SOC 2 report sent to {who}.\n- ~~Pen test summary~~ replaced by the 2026 report.\n- Open question: data residency in the EU.",
  ],
  ["", "Quick note: {who} is out until Monday; follow up then."],
  [
    "QBR prep",
    "### Agenda\n\n- Usage this quarter\n- ==Expansion== into the support team\n- Roadmap preview",
  ],
] as const;
const ATTIO_PARENTS = ["people", "companies", "deals"] as const;
/** Each object's segment of its records' web_url paths. */
const ATTIO_PATHS = { people: "person", companies: "company", deals: "deal" };
// The workspace's notes, newest first: one on each object in turn, the
// fifth of each six without a title, and the last with no body, which is
// no document.
const attioNotes = Array.from({ length: 24 }, (_, i) => {
  const [title, body] = ATTIO_NOTES[i % ATTIO_NOTES.length]!,
    parent = ATTIO_PARENTS[i % ATTIO_PARENTS.length]!,
    n = i % 5,
    who = `${ATTIO_PEOPLE[n][0]} ${ATTIO_PEOPLE[n][1]}`;
  return {
    id: attioId("a0be", i + 1),
    title,
    parentObject: parent,
    parentRecordId:
      parent === "people"
        ? attioPerson(n)
        : parent === "companies"
          ? attioCompany(n)
          : attioDeal(n),
    createdAt: new Date(
      Date.parse("2026-10-21T09:30:00.000Z") - i * 31 * 3_600_000,
    ).toISOString(),
    markdown: i === 23 ? "" : body.replaceAll("{who}", who),
  };
});

// ---------------------------------------------------------------- HubSpot

// A HubSpot account, as hubspot.go reads it with a service key or private
// app token (pat-<region>-…): portal 4242 on app.hubspot.com, each CRM
// object a table (id, created_at, updated_at, then its properties), one
// custom object (Subscriptions, schema 2-1001), its owners, its deal and
// ticket pipelines and their stages, and a table per association (its
// singular, then the other object's table: contact_companies, note_deals).
// Each object needs a read scope; a token containing "noscope" lacks the
// tickets', the emails' and the custom schemas' scopes, so tickets, emails,
// custom objects and every association with tickets or emails can't be
// read (the pipelines still read the deals'), and emails are no
// documents.
const HUBSPOT_PORTAL = "4242";
type HubSpotObject = {
  table: string;
  singular: string;
  typeId: string;
  scope: string;
  columns: string[];
  rows: number;
};
const hubspotObject = (
  table: string,
  singular: string,
  typeId: string,
  scope: string,
  columns: string[],
  rows: number,
): HubSpotObject => ({
  table,
  singular,
  typeId,
  scope,
  columns: ["id", "created_at", "updated_at", ...[...columns].sort()],
  rows,
});
const hubspotObjects: HubSpotObject[] = [
  hubspotObject(
    "contacts",
    "contact",
    "0-1",
    "crm.objects.contacts.read",
    ["email", "firstname", "lastname", "lifecyclestage", "hubspot_owner_id"],
    240,
  ),
  hubspotObject(
    "companies",
    "company",
    "0-2",
    "crm.objects.companies.read",
    ["name", "domain", "industry", "hubspot_owner_id"],
    60,
  ),
  hubspotObject(
    "deals",
    "deal",
    "0-3",
    "crm.objects.deals.read",
    [
      "dealname",
      "amount",
      "closedate",
      "dealstage",
      "pipeline",
      "hubspot_owner_id",
    ],
    85,
  ),
  hubspotObject(
    "tickets",
    "ticket",
    "0-5",
    "crm.objects.tickets.read",
    ["subject", "hs_pipeline", "hs_pipeline_stage", "hubspot_owner_id"],
    40,
  ),
  hubspotObject(
    "tasks",
    "task",
    "0-27",
    "crm.objects.contacts.read",
    ["hs_task_subject", "hs_task_status", "hs_timestamp", "hubspot_owner_id"],
    120,
  ),
  hubspotObject(
    "notes",
    "note",
    "0-46",
    "crm.objects.contacts.read",
    ["hs_note_body", "hs_timestamp", "hubspot_owner_id"],
    3,
  ),
  hubspotObject(
    "emails",
    "email",
    "0-49",
    "sales-email-read",
    ["hs_email_subject", "hs_email_text", "hs_email_direction", "hs_timestamp"],
    2,
  ),
  hubspotObject(
    "calls",
    "call",
    "0-48",
    "crm.objects.contacts.read",
    ["hs_call_title", "hs_call_body", "hs_call_duration", "hs_timestamp"],
    1,
  ),
  hubspotObject(
    "meetings",
    "meeting",
    "0-47",
    "crm.objects.contacts.read",
    ["hs_meeting_title", "hs_meeting_body", "hs_meeting_start_time"],
    1,
  ),
  hubspotObject(
    "products",
    "product",
    "0-7",
    "crm.objects.products.read",
    ["name", "price", "hs_sku"],
    12,
  ),
  hubspotObject(
    "line_items",
    "line_item",
    "0-8",
    "crm.objects.line_items.read",
    ["name", "quantity", "amount", "hs_product_id"],
    140,
  ),
  hubspotObject(
    "quotes",
    "quote",
    "0-14",
    "crm.objects.quotes.read",
    ["hs_title", "hs_status", "hs_expiration_date"],
    18,
  ),
  hubspotObject(
    "subscriptions",
    "subscription",
    "2-1001",
    "crm.objects.custom.read",
    ["plan", "seats", "renews_on"],
    30,
  ),
];
/** hubspot.go's hubspotPairs: an association's two tables, from and to. */
const hubspotPairs: [string, string][] = [
  ["contacts", "companies"],
  ["deals", "contacts"],
  ["deals", "companies"],
  ["tickets", "contacts"],
  ["tickets", "companies"],
  ["tickets", "deals"],
  ["deals", "line_items"],
  ["quotes", "deals"],
  ["quotes", "line_items"],
  ["quotes", "contacts"],
  ["quotes", "companies"],
  ["companies", "companies"],
  ...["tasks", "notes", "emails", "calls", "meetings"].flatMap((from) =>
    ["contacts", "companies", "deals", "tickets"].map(
      (to): [string, string] => [from, to],
    ),
  ),
  ["subscriptions", "companies"],
];
/** The scopes a mock HubSpot token lacks. */
const hubspotLacks = (secret: string) =>
  new Set(
    secret.includes("noscope")
      ? [
          "crm.objects.tickets.read",
          "sales-email-read",
          "crm.schemas.custom.read",
        ]
      : [],
  );
/** Each association table: its name, columns and key, as hubspot.go names them. */
const hubspotPairTables = hubspotPairs.map(([from, to]) => {
  const f = hubspotObjects.find((o) => o.table === from)!,
    t = hubspotObjects.find((o) => o.table === to)!,
    fromCol = `${f.singular}_id`,
    toCol = from === to ? `associated_${t.singular}_id` : `${t.singular}_id`;
  return {
    from: f,
    to: t,
    object: object(
      `${f.singular}_${to}`,
      [fromCol, toCol, "category", "type_id"],
      [fromCol, toCol, "type_id", "category", "label"],
      from === to ? 4 : Math.min(f.rows, t.rows) * 2,
    ),
  };
});
const hubspotFixedTables = [
  object(
    "owners",
    "id",
    [
      "id",
      "email",
      "first_name",
      "last_name",
      "user_id",
      "archived",
      "teams",
      "created_at",
      "updated_at",
    ],
    4,
  ),
  object(
    "pipelines",
    ["object_type", "pipeline_id"],
    [
      "object_type",
      "pipeline_id",
      "label",
      "display_order",
      "archived",
      "created_at",
      "updated_at",
    ],
    3,
  ),
  object(
    "pipeline_stages",
    ["object_type", "pipeline_id", "stage_id"],
    [
      "object_type",
      "pipeline_id",
      "stage_id",
      "label",
      "display_order",
      "probability",
      "is_closed",
      "ticket_state",
      "archived",
      "created_at",
      "updated_at",
    ],
    17,
  ),
];
/** Every table a HubSpot account may hold, for syncTables. */
const hubspotTables = (): ApiObject[] => [
  ...hubspotObjects.map((o) => object(o.table, "id", o.columns, o.rows)),
  ...hubspotFixedTables,
  ...hubspotPairTables.map((p) => p.object),
];

// hubspot.go's Discover: the objects (the custom ones last), the owners,
// the pipelines and their stages, then the associations; an object whose
// scope the token lacks is unavailable, naming it, and so is an
// association with an unreadable end. Custom objects are listed from their
// schemas: without the schemas' scope, none is, and "custom objects" says
// why.
function discoverHubSpot(secret: string): ConnectorDiscovery {
  const lacks = hubspotLacks(secret),
    custom = !lacks.has("crm.schemas.custom.read"),
    objects = hubspotObjects.filter(
      (o) => custom || !o.typeId.startsWith("2-"),
    ),
    why = (o: HubSpotObject) =>
      lacks.has(o.scope) ? `the token lacks the ${o.scope} scope` : "",
    readable = new Set(objects.filter((o) => !why(o)).map((o) => o.table));
  const tables: ConnectorTable[] = [],
    unavailable: string[] = [];
  const add = (
    t: ApiObject,
    reason: string,
    foreignKeys: ConnectorForeignKey[] = [],
  ) => {
    if (reason) unavailable.push(`${t.name}: ${reason}`);
    else tables.push({ name: t.name, primaryKey: t.key, foreignKeys });
  };
  for (const o of objects)
    add(object(o.table, "id", o.columns, o.rows), why(o), [
      ...(o.columns.includes("hubspot_owner_id")
        ? [fk("hubspot_owner_id", "owners", "id")]
        : []),
      ...(o.table === "line_items" && readable.has("products")
        ? [fk("hs_product_id", "products", "id")]
        : []),
    ]);
  if (!custom)
    unavailable.push(
      "custom objects: the token lacks the crm.schemas.custom.read scope, or the account's plan has no custom objects",
    );
  for (const t of hubspotFixedTables) add(t, "");
  for (const p of hubspotPairTables) {
    if (!objects.includes(p.from) || !objects.includes(p.to)) continue;
    const end = [p.from, p.to].find((o) => why(o));
    add(
      p.object,
      end ? `the ${end.table} table can't be read: ${why(end)}` : "",
      [
        fk(p.object.key[0]!, p.from.table, "id"),
        fk(p.object.key[1]!, p.to.table, "id"),
      ],
    );
  }
  return unavailable.length ? { tables, unavailable } : { tables };
}

// The activities' streams, as hubspot.go's hubspotStreams name and describe
// them.
const hubspotStreams: MockStream[] = [
  {
    name: "notes",
    table: "notes",
    title: "Notes",
    description:
      "Notes logged in HubSpot on its records, one document each: a heading from the note's first line, when " +
      "it was logged, its owner and the contacts, companies, deals and tickets it is on, then its body. The notes " +
      "table holds each note's properties, and note_contacts, note_companies, note_deals and note_tickets its records.",
    mediaType: "text/markdown",
  },
  {
    name: "emails",
    table: "emails",
    title: "Emails",
    description:
      "Emails logged in HubSpot, one document each: the subject as a heading, when it was sent, its owner, " +
      "direction, status, sender and recipients, and the contacts, companies, deals and tickets it is on, then its " +
      "text. The emails table holds each email's properties, and email_contacts, email_companies, email_deals and " +
      "email_tickets its records.",
    mediaType: "text/markdown",
  },
  {
    name: "calls",
    table: "calls",
    title: "Calls",
    description:
      "Calls logged in HubSpot, one document each: the call's title as a heading, when it was, its owner, " +
      "direction, status, length and numbers, and the contacts, companies, deals and tickets it is on, then its " +
      "notes. The calls table holds each call's properties, and call_contacts, call_companies, call_deals and " +
      "call_tickets its records.",
    mediaType: "text/markdown",
  },
  {
    name: "meetings",
    table: "meetings",
    title: "Meetings",
    description:
      "Meetings logged in HubSpot, one document each: the meeting's title as a heading, when it was, its " +
      "owner, start, end, location and outcome, and the contacts, companies, deals and tickets it is on, then its " +
      "description and internal notes. The meetings table holds each meeting's properties, and meeting_contacts, " +
      "meeting_companies, meeting_deals and meeting_tickets its records.",
    mediaType: "text/markdown",
  },
];
/** A record an activity is on: its object's type id, its id and name. */
type HubSpotRecord = [typeId: string, id: string, name: string];
const hubspotGlobex: HubSpotRecord = ["0-2", "201", "Globex"],
  hubspotInitech: HubSpotRecord = ["0-2", "202", "Initech"],
  hubspotAda: HubSpotRecord = ["0-1", "101", "Ada Lovelace"],
  hubspotGrace: HubSpotRecord = ["0-1", "102", "Grace Hopper"],
  hubspotRenewal: HubSpotRecord = ["0-3", "301", "Globex renewal"];
/**
 * The account's activities, newest first, each with what its document
 * shows: its title, owner, its stream's details, the records it is on
 * (contacts, companies, deals, tickets, in that order) and its body. The
 * oldest note has no body, so it is no document.
 */
const hubspotActivities: {
  stream: string;
  id: string;
  at: string;
  title: string;
  owner: string;
  details: [string, string][];
  related: HubSpotRecord[];
  body: string;
}[] = [
  {
    stream: "meetings",
    id: "701",
    at: "2026-10-20T15:00:00.000Z",
    title: "Globex QBR",
    owner: "Ada Lovelace",
    details: [
      ["Start", "2026-10-20 15:00 UTC"],
      ["End", "2026-10-20 15:45 UTC"],
      ["Location", "Zoom"],
      ["Outcome", "Completed"],
    ],
    related: [hubspotAda, hubspotGlobex, hubspotRenewal],
    body: "Usage is up 40% this quarter.\n\n## Internal notes\n\nThey want SSO before the renewal.",
  },
  {
    stream: "calls",
    id: "601",
    at: "2026-10-18T10:30:00.000Z",
    title: "Pricing call",
    owner: "Grace Hopper",
    details: [
      ["Direction", "Outbound"],
      ["Status", "Completed"],
      ["Length", "12:04"],
    ],
    related: [hubspotGrace, hubspotInitech],
    body: "Initech asked for annual pricing with a **volume discount**.",
  },
  {
    stream: "emails",
    id: "501",
    at: "2026-10-16T09:12:00.000Z",
    title: "Renewal terms",
    owner: "Ada Lovelace",
    details: [
      ["Direction", "Sent"],
      ["Status", "Sent"],
      ["From", "Ada Lovelace <ada@example.com>"],
      ["To", "buyer@globex.example"],
    ],
    related: [hubspotGlobex, hubspotRenewal],
    body: "Hi,\n\nThe renewal terms are attached: two years at 12% off.\n\nAda",
  },
  {
    stream: "emails",
    id: "502",
    at: "2026-10-14T17:40:00.000Z",
    title: "Re: Security review",
    owner: "Ada Lovelace",
    details: [
      ["Direction", "Received"],
      ["Status", "Sent"],
      ["From", "buyer@globex.example"],
      ["To", "ada@example.com"],
    ],
    related: [hubspotAda, hubspotGlobex],
    body: "Thanks, the SOC 2 report answers our questions.",
  },
  {
    stream: "notes",
    id: "401",
    at: "2026-10-12T11:00:00.000Z",
    title: "Renewal is on track for next quarter.",
    owner: "Ada Lovelace",
    details: [],
    related: [hubspotAda, hubspotGlobex, hubspotRenewal],
    body: "Renewal is on track for next quarter.\n\n- Wants SSO before signing.\n- Budget is approved.",
  },
  {
    stream: "notes",
    id: "402",
    at: "2026-10-08T13:20:00.000Z",
    title: "Initech is evaluating a second team.",
    owner: "Grace Hopper",
    details: [],
    related: [hubspotInitech],
    body: "Initech is evaluating a second team.",
  },
  {
    stream: "notes",
    id: "403",
    at: "2026-10-01T08:00:00.000Z",
    title: "Note",
    owner: "Grace Hopper",
    details: [],
    related: [hubspotGrace],
    body: "",
  },
];
/** hubspot.go's link to a record: its object's type id and its id. */
const hubspotUrl = ([typeId, id]: HubSpotRecord) =>
  `https://app.hubspot.com/contacts/${HUBSPOT_PORTAL}/record/${typeId}/${id}`;
/**
 * hubspot.go's document of an activity: its title as a heading, then when,
 * its owner, its stream's details and the records it is on by object, then
 * its body; it links the first record it is on.
 */
const hubspotDocument = (
  a: (typeof hubspotActivities)[number],
): MockSourceDocument => {
  const words: [string, string][] = [
    ["0-1", "Contacts"],
    ["0-2", "Companies"],
    ["0-3", "Deals"],
    ["0-5", "Tickets"],
  ];
  const lines: [string, string][] = [
    ["When", `${a.at.slice(0, 10)} ${a.at.slice(11, 16)} UTC`],
    ["Owner", a.owner],
    ...a.details,
    ...words
      .map(([typeId, word]): [string, string] => [
        word,
        a.related
          .filter((r) => r[0] === typeId)
          .map((r) => `[${r[2]}](${hubspotUrl(r)})`)
          .join(", "),
      ])
      .filter(([, v]) => v),
  ];
  const text =
    `# ${a.title}\n\n` +
    lines.map(([k, v]) => `- ${k}: ${v}\n`).join("") +
    `\n${a.body}\n`;
  const first = words
    .flatMap(([typeId]) => a.related.filter((r) => r[0] === typeId))
    .at(0);
  return {
    externalId: a.id,
    version: `1|${sha(text, 32)}`,
    at: a.at,
    title: a.title,
    url: first ? hubspotUrl(first) : "",
    text,
  };
};

// ---------------------------------------------------------------- Microsoft 365

// A Microsoft 365 tenant, as microsoft365.go reads it through Graph with the
// customer's own Entra app: the Sales site, its Documents library and its
// Customers list, the directory's users and groups, and Ada's OneDrive. The
// app's client secret is the credential; its tenant and client IDs are
// settings. A secret containing "nousers" lacks User.Read.All, one
// containing "nogroups" GroupMember.Read.All, and one containing
// "selected" was granted Sites.Selected only, so it lists no site unless
// the settings name some; a site whose address contains "missing" can't be
// read, and a tenant containing "missing" doesn't exist.
const M365_SITE =
  "contoso.sharepoint.com,7d4f1c2a-3b5e-4f60-8a71-92b3c4d5e6f7,1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d";
// The list's table, named as microsoft365.go names it: its slug, two
// underscores and 4 bytes of the SHA-256 of its site's and its own id.
const M365_LIST = `list_customers__${createHash("sha256")
  .update(`${M365_SITE}/b1f2c3d4-0000-4000-8000-00000000c001`)
  .digest("hex")
  .slice(0, 8)}`;
const m365Objects = [
  object(
    "sites",
    "site_id",
    [
      "site_id",
      "name",
      "display_name",
      "web_url",
      "description",
      "created_at",
      "modified_at",
    ],
    3,
  ),
  object(
    "drives",
    "drive_id",
    [
      "drive_id",
      "site_id",
      "name",
      "drive_type",
      "web_url",
      "created_at",
      "modified_at",
      "owner_user_id",
      "owner_email",
      "owner_group_id",
    ],
    5,
  ),
  object(
    "files",
    "file_id",
    [
      "file_id",
      "drive_id",
      "item_id",
      "site_id",
      "parent_id",
      "path",
      "name",
      "is_folder",
      "size",
      "mime_type",
      "web_url",
      "created_at",
      "created_by_email",
      "created_by_name",
      "modified_at",
      "modified_by_email",
      "modified_by_name",
    ],
    486,
  ),
  object(
    "users",
    "user_id",
    [
      "user_id",
      "display_name",
      "email",
      "user_principal_name",
      "given_name",
      "surname",
      "job_title",
      "department",
      "office_location",
      "account_enabled",
      "user_type",
      "created_at",
    ],
    41,
  ),
  object(
    "groups",
    "group_id",
    [
      "group_id",
      "display_name",
      "description",
      "mail",
      "mail_enabled",
      "security_enabled",
      "group_types",
      "visibility",
      "created_at",
    ],
    9,
  ),
  object(
    "group_members",
    ["group_id", "member_id"],
    ["group_id", "member_id", "member_type", "display_name", "email"],
    87,
  ),
  object(
    M365_LIST,
    "item_id",
    [
      "item_id",
      "site_id",
      "list_id",
      "web_url",
      "created_at",
      "created_by_email",
      "modified_at",
      "modified_by_email",
      "title",
      "region",
      "annual_revenue",
      "account_owner",
    ],
    24,
  ),
];
const m365ForeignKeys: Record<string, ConnectorForeignKey[]> = {
  drives: [fk("site_id", "sites")],
  files: [fk("drive_id", "drives"), fk("site_id", "sites")],
  group_members: [fk("group_id", "groups")],
  [M365_LIST]: [fk("site_id", "sites")],
};
// The application permission each table needs, by what the secret lacks.
const m365Needs: Record<string, [lacks: string, permission: string]> = {
  users: ["nousers", "User.Read.All"],
  groups: ["nogroups", "GroupMember.Read.All"],
  group_members: ["nogroups", "GroupMember.Read.All"],
};
const m365Streams: MockStream[] = [
  {
    name: "files",
    table: "files",
    title: "Files",
    description:
      "Each PDF and Office document (Word, PowerPoint, Excel, RTF and OpenDocument) in the SharePoint sites' document " +
      "libraries, as a PDF: a PDF as it is stored, of at most 3 MiB, and an Office file of at most 50 MiB as Microsoft 365 " +
      "converts it. Its text is read once, page by page, as an uploaded PDF's is.",
    mediaType: "application/pdf",
  },
  {
    name: "files_text",
    table: "files",
    title: "Text files",
    description:
      "Each Markdown (.md) and plain text (.txt) file in the SharePoint sites' document libraries: its name, path, " +
      "last modified time and editor, then its text.",
    mediaType: "text/markdown",
  },
  {
    name: "onedrive",
    table: "files",
    title: "OneDrive",
    description:
      "Each PDF and Office document in the users' OneDrives, as a PDF: a PDF as it is stored, of at most 3 MiB, and an " +
      "Office file of at most 50 MiB as Microsoft 365 converts it. Its text is read once, page by page, as an uploaded PDF's is.",
    mediaType: "application/pdf",
  },
  {
    name: "onedrive_text",
    table: "files",
    title: "OneDrive text files",
    description:
      "Each Markdown (.md) and plain text (.txt) file in the users' OneDrives: its name, path, last modified time and " +
      "editor, then its text.",
    mediaType: "text/markdown",
  },
];
// The documents of each stream, newest first: Office files as the PDFs
// Graph converts them to, PDFs as stored, and text files with
// microsoft365.go's head.
const m365Files: {
  stream: string;
  drive: string;
  path: string;
  editor: string;
  modifiedAt: string;
  pages?: string[][];
  text?: string;
}[] = [
  {
    stream: "files",
    drive: "b!mockSalesDocuments",
    path: "/Contracts/Globex MSA.docx",
    editor: "ada@example.com",
    modifiedAt: "2026-11-04T10:00:00Z",
    pages: [
      [
        "Master services agreement",
        "Customer: Globex",
        "Term: three years from 1 January 2027.",
      ],
    ],
  },
  {
    stream: "files",
    drive: "b!mockSalesDocuments",
    path: "/Pipeline/Q4 forecast.xlsx",
    editor: "grace@example.com",
    modifiedAt: "2026-11-02T16:30:00Z",
    pages: [
      [
        "Q4 forecast",
        "Initech: renewal, 120,000 USD",
        "Umbrella Holdings: new, 45,000 USD",
      ],
    ],
  },
  {
    stream: "files",
    drive: "b!mockSalesDocuments",
    path: "/Contracts/Initech order form.pdf",
    editor: "alan@example.com",
    modifiedAt: "2026-10-28T09:15:00Z",
    pages: [["Order form", "Customer: Initech", "Pays annually in advance."]],
  },
  {
    stream: "files_text",
    drive: "b!mockSalesDocuments",
    path: "/Notes/Globex renewal.md",
    editor: "ada@example.com",
    modifiedAt: "2026-11-03T12:00:00Z",
    text: "## Renewal\n\n- Globex wants a three year renewal.\n- Same discount as Initech.",
  },
  {
    stream: "files_text",
    drive: "b!mockSalesDocuments",
    path: "/Notes/Initech call.txt",
    editor: "grace@example.com",
    modifiedAt: "2026-10-30T15:45:00Z",
    text: "Initech signed the expansion on Monday.",
  },
  {
    stream: "onedrive",
    drive: "b!mockAdaOneDrive",
    path: "/Board/Board pack.pptx",
    editor: "ada@example.com",
    modifiedAt: "2026-11-05T08:00:00Z",
    pages: [
      ["Board pack", "Revenue from Globex and Initech grew this quarter."],
    ],
  },
  {
    stream: "onedrive_text",
    drive: "b!mockAdaOneDrive",
    path: "/To do.md",
    editor: "ada@example.com",
    modifiedAt: "2026-11-05T18:20:00Z",
    text: "- Send Globex the order form",
  },
];

// Microsoft Teams, which a Microsoft 365 connection reads with Teams on, as
// microsoft365_teams.go reads it: the Sales team (General, and Deals, a
// private channel the app was added to) and the Support team (General),
// each channel's threads on some of the 90 days before the sync's, and the
// directory's people writing them. A client secret containing "noteams"
// lacks Team.ReadBasic.All, so a test with Teams on fails; one containing
// "noinstall" is the app of a Teams package that was never added to
// Support nor to Deals: the test warns of both, and syncs read neither.
const M365_TEAMS = [
  { id: "7a1c2b3d-0000-4000-8000-00000000a001", name: "Sales" },
  { id: "7a1c2b3d-0000-4000-8000-00000000a002", name: "Support" },
];
const m365Channels = [
  {
    id: "19:mock-sales-general@thread.tacv2",
    team: M365_TEAMS[0]!,
    name: "General",
    type: "standard",
    lines: [
      "Globex wants the renewal draft by Friday.",
      "Initech signed the expansion this morning.",
      "Pipeline review moved to Thursday.",
      "Umbrella Holdings asked for a security questionnaire.",
    ],
  },
  {
    id: "19:mock-sales-deals@thread.tacv2",
    team: M365_TEAMS[0]!,
    name: "Deals",
    type: "private",
    lines: [
      "Globex discount approved at 12%.",
      "Initech's order form is out for signature.",
      "Umbrella Holdings needs legal review first.",
    ],
  },
  {
    id: "19:mock-support-general@thread.tacv2",
    team: M365_TEAMS[1]!,
    name: "General",
    type: "standard",
    lines: [
      "Globex reported slow exports; fix is rolling out.",
      "Initech can't reach the API from their VPN.",
      "Ticket backlog is under 20 for the first time.",
    ],
  },
];
const M365_TEAMS_REPLIES = ["Thanks, on it.", "Agreed.", "Done."];
const m365TeamsObjects = [
  object(
    "teams",
    "team_id",
    [
      "team_id",
      "display_name",
      "description",
      "visibility",
      "web_url",
      "created_at",
      "is_archived",
    ],
    2,
  ),
  object(
    "team_members",
    ["team_id", "user_id"],
    ["team_id", "user_id", "display_name", "email", "roles", "tenant_id"],
    7,
  ),
  object(
    "channels",
    "channel_id",
    [
      "channel_id",
      "team_id",
      "display_name",
      "description",
      "membership_type",
      "web_url",
      "email",
      "created_at",
    ],
    3,
  ),
  object(
    "channel_members",
    ["channel_id", "user_id"],
    ["channel_id", "user_id", "display_name", "email", "roles", "tenant_id"],
    2,
  ),
  object(
    "messages",
    "message_id",
    [
      "message_id",
      "channel_id",
      "team_id",
      "channel_day_id",
      "parent_id",
      "from_user_id",
      "from_name",
      "created_at",
      "modified_at",
      "subject",
      "text",
      "importance",
      "web_url",
    ],
    0,
  ),
  object(
    "channel_days",
    "channel_day_id",
    [
      "channel_day_id",
      "channel_id",
      "team_id",
      "day",
      "thread_count",
      "message_count",
      "first_message_at",
      "last_message_at",
    ],
    0,
  ),
];
const m365TeamsForeignKeys: Record<string, ConnectorForeignKey[]> = {
  team_members: [fk("team_id", "teams"), fk("user_id", "users")],
  channels: [fk("team_id", "teams")],
  channel_members: [fk("channel_id", "channels"), fk("user_id", "users")],
  messages: [
    fk("channel_id", "channels"),
    fk("team_id", "teams"),
    fk("channel_day_id", "channel_days"),
    fk("from_user_id", "users", "user_id"),
  ],
  channel_days: [fk("channel_id", "channels"), fk("team_id", "teams")],
};
const m365TeamsStream: MockStream = {
  name: "teams",
  table: "channel_days",
  title: "Teams conversations",
  description:
    "Each finished UTC day of one Microsoft Teams channel the app reads, as Markdown: a heading with the team, the " +
    'channel and the day, then each thread started that day in time order as "**Name** HH:MM: text", in UTC, with ' +
    "its subject in brackets when it has one and its replies listed beneath it, dated when sent on a later day. A day " +
    "is as of its last message or reply. Mentions read @Name; images, files and cards are left out (a channel's files " +
    "are in its team's SharePoint site). Threads started before the kept days are left out, replies to them included. " +
    "A day too long for one document keeps its earliest threads.",
  mediaType: "text/markdown",
};

/**
 * The channel days a Teams read at `syncedAt` finds, most recently active
 * first: each of the 90 days before the sync's that a channel the app reads
 * has a thread on (one of every three, offset per channel), a thread at
 * 09:xx with a reply 12 minutes later, and on every other one of those days
 * a second at 14:xx.
 */
function m365TeamsDays(src: Source, syncedAt: string) {
  if (!("microsoft365" in src.settings) || !src.settings.microsoft365.teams)
    return [];
  const noinstall = src.secret.includes("noinstall"),
    today = Date.parse(syncedAt.slice(0, 10));
  return Array.from({ length: 90 }, (_, i) => today - (i + 1) * 86_400_000)
    .flatMap((midnight) => {
      const n = midnight / 86_400_000;
      return m365Channels.flatMap((c, j) => {
        if ((n + j) % 3 !== 0) return [];
        if (noinstall && (c.type !== "standard" || c.team.name === "Support"))
          return [];
        const minute = ((n * 7 + j * 11) % 40) + 5,
          at = (h: number, m: number) => midnight + (h * 60 + m) * 60_000,
          who = (k: number) =>
            PEOPLE_AT_WORK[(n + j + k) % PEOPLE_AT_WORK.length]!;
        const threads = [
          {
            at: at(9, minute),
            who: who(0),
            text: c.lines[n % c.lines.length]!,
            replies: [
              {
                at: at(9, minute + 12),
                who: who(1),
                text: M365_TEAMS_REPLIES[(n + j) % M365_TEAMS_REPLIES.length]!,
              },
            ],
          },
          ...(n % 2
            ? [
                {
                  at: at(14, ((n * 5 + j * 13) % 50) + 5),
                  who: who(2),
                  text: c.lines[(n + 1) % c.lines.length]!,
                  replies: [],
                },
              ]
            : []),
        ];
        return [
          {
            channel: c,
            day: new Date(midnight).toISOString().slice(0, 10),
            threads,
            active: Math.max(
              ...threads.flatMap((t) => [t.at, ...t.replies.map((r) => r.at)]),
            ),
          },
        ];
      });
    })
    .sort(
      (a, b) =>
        b.active - a.active ||
        `${a.channel.id}|${a.day}`.localeCompare(`${b.channel.id}|${b.day}`),
    );
}

/** The Teams conversations of a sync at `syncedAt`, as microsoft365_teams.go writes them. */
function m365TeamsDocuments(
  src: Source,
  syncedAt: string,
): MockSourceDocument[] {
  return m365TeamsDays(src, syncedAt).map(
    ({ channel, day, threads, active }) => {
      const line = (m: { at: number; who: string; text: string }) =>
        `**${m.who}** ${clock(m.at)}: ${m.text}\n`;
      const text =
        `# ${channel.team.name} › #${channel.name}, ${day}\n\nTeam: ${channel.team.name}\n` +
        `Channel: #${channel.name} (${channel.type})\n` +
        threads
          .map(
            (t) =>
              "\n" + line(t) + t.replies.map((r) => "  - " + line(r)).join(""),
          )
          .join("");
      return {
        externalId: `${channel.id}|${day}`,
        // microsoft365_teams.go's "1|" and 40 hex digits of its text's SHA-256.
        version: `1|${sha(text, 40)}`,
        at: new Date(active).toISOString(),
        title: `${channel.team.name} › #${channel.name}, ${day}`,
        url: `https://teams.microsoft.com/l/channel/${encodeURIComponent(channel.id)}/${channel.name}`,
        text,
      };
    },
  );
}

/** The Microsoft 365 documents of a sync's streams, by stream name. */
function m365Documents(
  src: Source,
  syncedAt: string,
): { stream: MockStream; documents: MockSourceDocument[] | null }[] {
  const oneDrive =
    "microsoft365" in src.settings && !!src.settings.microsoft365.oneDrive;
  const teams =
    "microsoft365" in src.settings && !!src.settings.microsoft365.teams;
  const files = m365Streams
    .filter((stream) => oneDrive || !stream.name.startsWith("onedrive"))
    .map((stream) => ({
      stream,
      documents: m365Files
        .filter((f) => f.stream === stream.name)
        .map((f, i) => {
          const name = f.path.split("/").at(-1)!,
            item = `01MOCK${sha(f.path, 26).toUpperCase()}`,
            link = `https://contoso.sharepoint.com/${f.drive === "b!mockAdaOneDrive" ? "personal/ada" : "sites/sales"}${f.path}`;
          return {
            externalId: `${f.drive}:${item}`,
            // microsoft365.go's version: "1|" ("2|" for a text file), the
            // item's eTag, its modified time, then 16 hex digits of a hash
            // of what a text document shows beside its bytes.
            version: `${f.pages ? 1 : 2}|"{${item}},${i + 2}"|${f.modifiedAt}|${sha(`${name}\0${f.path}\0${f.editor}\0${link}`, 16)}`,
            at: f.modifiedAt,
            title: name,
            url: link,
            text: f.pages
              ? textPdf(f.pages)
              : [
                  `# ${name}`,
                  "",
                  `Path: ${f.path}`,
                  `Last modified by: ${f.editor}`,
                  `Last modified: ${f.modifiedAt.slice(0, 16).replace("T", " ")} UTC`,
                  "",
                  f.text,
                  "",
                ].join("\n"),
          };
        }),
    }));
  return teams
    ? [
        ...files,
        {
          stream: m365TeamsStream,
          documents: m365TeamsDocuments(src, syncedAt),
        },
      ]
    : files;
}

/**
 * A source's permissions at one read (connector.Audiences): its people by
 * email, trimmed and lowercased, with its guests, and each item by key with
 * the emails it is shared with, or `everyone` (any reader but a guest).
 */
export type MockAudiences = {
  people: { email: string; guest: boolean }[];
  items: { key: string; members: string[] | "everyone" }[];
};

/**
 * Who a Slack connection's channels are shared with, as slack.go's
 * Audiences reads them, or why it can't: the people of users.list with an
 * email (the bot left out), each public channel shared with everyone, and
 * each private one the app is in with its members that have an email. A
 * token containing "noemail" lacks users:read.email, so no one can be
 * matched and the read is refused with the scope to add.
 */
export function slackAudiences(src: Source): MockAudiences | string {
  if (src.secret.includes("noemail"))
    return "add the users:read.email scope to the app and reinstall it, so Foundry can follow who each channel is shared with";
  const emails = new Map(
    slackUsers.flatMap((u) =>
      u.email ? [[u.id, u.email.trim().toLowerCase()] as const] : [],
    ),
  );
  const inChannel = new Set(slackChannelsIn(src).map((c) => c.id));
  return {
    people: slackUsers
      .flatMap((u) =>
        u.email ? [{ email: emails.get(u.id)!, guest: !!u.guest }] : [],
      )
      .sort((a, b) => a.email.localeCompare(b.email)),
    items: slackChannels.flatMap((c): MockAudiences["items"] =>
      !c.private
        ? [{ key: c.id, members: "everyone" }]
        : inChannel.has(c.id)
          ? [
              {
                key: c.id,
                members: c.members.flatMap((id) => {
                  const email = emails.get(id);
                  return email ? [email] : [];
                }),
              },
            ]
          : [],
    ),
  };
}

// Drive's files, as google.go reads them.
function googleFileStreams(
  s: { driveFolders?: GoogleDriveFolders },
  syncedAt: string,
) {
  const keeps = googleKeeps(s),
    named = new Set(s.driveFolders?.folderIds || []);
  // Office files are Markdown, under a heading, and Slides and text files plain text.
  const asText = (files: typeof googleOfficeFiles, heading: string) =>
    files
      .filter((f) => keeps(f.folder))
      .map((f) => {
        const url = `https://drive.google.com/file/d/${f.id}/view?usp=drivesdk`;
        return {
          externalId: f.id,
          version: `1|${f.modifiedAt}|${f.driveVersion}|${sha(`${f.name}\0${f.owner}\0${url}`, 16)}`,
          at: f.modifiedAt,
          title: f.name,
          url,
          text: [
            `${heading}${f.name}`,
            "",
            `Owner: ${f.owner}`,
            `Last modified: ${f.modifiedAt.slice(0, 16).replace("T", " ")} UTC`,
            `File id: ${f.id}`,
            "",
            f.content,
            "",
          ].join("\n"),
        };
      });
  return [
    { stream: googleOfficeStream, documents: asText(googleOfficeFiles, "# ") },
    { stream: googleTextStream, documents: asText(googleTextFiles, "") },
    ...googlePdfStreams(s.driveFolders).map(({ stream, folder }) => ({
      stream,
      documents: googlePdfs
        .filter(
          (p) =>
            !p.withheld &&
            keeps(p.folder) &&
            (!folder || googleNearest(p.folder, named) === folder),
        )
        .map((p) => {
          const edited = p.name.includes("edited"),
            at = edited ? syncedAt : p.modifiedAt;
          return {
            externalId: p.id,
            // As a Doc's: "1|", the file's modified time, Drive's version
            // and a hash of its name, owner and link.
            version: `1|${at}|${p.driveVersion}|${sha(`${p.name}\0${p.owner}\0${p.link}`, 16)}`,
            at,
            title: p.name,
            url: p.link,
            // The file as Drive holds it.
            text: textPdf(
              edited
                ? p.pages.map((page) => [...page, `Edited at ${at}.`])
                : p.pages,
            ),
          };
        }),
    })),
  ];
}

/**
 * The streams `src`'s kind has, each with the documents a sync at `syncedAt`
 * reads into it, newest first, or null when its settings turn it off, or
 * its table can't be read. A kind without documents has none. A
 * document's version is a render revision and what changes it at the
 * source, as the kinds write it: a Granola note's "1|" and updated_at (an
 * edited one's is the sync's time), a channel day's "2|" and hashes of its
 * messages and of the names they show, a Notion page's "2|", last edit and
 * week of its weekly re-read, an Attio note's "1|" and 32 hex digits of
 * a hash of its title and body, a HubSpot activity's "1|" and 32 of a hash
 * of its text, and a Drive file's (a Doc, a transcript or a
 * PDF) "1|", modified time, Drive's version and a hash of its name, owner
 * and link. A PDF's body is the file itself.
 */
export function documentStreams(
  src: Source,
  syncedAt: string,
): { stream: MockStream; documents: MockSourceDocument[] | null }[] {
  const s = src.settings;
  if ("slack" in s)
    return [
      {
        stream: slackStream,
        documents: src.secret.includes("noscope")
          ? null
          : slackDays(src, syncedAt).map(
              ({ channel, day, messages, active }) => {
                // slack.go's document: each message after a blank line, its
                // thread's replies listed beneath it.
                const line = (m: { at: number; who: string; text: string }) =>
                  `**${m.who}** ${clock(m.at)}: ${m.text}\n`;
                const text =
                  `# #${channel.name}, ${day}\n\nChannel: #${channel.name} (${channel.id})\n` +
                  messages
                    .map(
                      (m) =>
                        "\n" +
                        line(m) +
                        m.replies.map((r) => "  - " + line(r)).join(""),
                    )
                    .join("");
                return {
                  externalId: `${channel.id}:${day}`,
                  // slack.go's "2|<content>|<people>": 40 hex digits of a hash
                  // of the channel's name and what history says of each
                  // message (its time, text, author, reply count and latest
                  // reply), then 16 of the names they show. A reply's edit,
                  // or the name of who wrote it, changes neither.
                  version: `2|${sha(
                    [
                      channel.name,
                      ...messages.flatMap((m) => [
                        m.at,
                        m.text,
                        m.who,
                        m.replies.length,
                        m.replies.at(-1)?.at ?? "",
                      ]),
                    ].join("\0"),
                    40,
                  )}|${sha([...new Set(messages.map((m) => m.who))].sort().join("\0"), 16)}`,
                  at: new Date(active).toISOString(),
                  title: `#${channel.name}, ${day}`,
                  url: `https://app.slack.com/client/${SLACK_TEAM}/${channel.id}`,
                  text,
                };
              },
            ),
      },
    ];
  if ("notion" in s)
    return [
      {
        stream: notionRowsOnly(s.notion) ? notionRowsStream : notionStream,
        // A choice without the pages table syncs no stream of it, so the
        // syncer's prune empties its set.
        documents:
          (s.notion.tables?.length && !s.notion.tables.includes("pages")
            ? null
            : notionRowsOnly(s.notion)
              ? notionRowTables(s.notion).flatMap(notionRowPages)
              : notionPages
          )?.map((p) => ({
            externalId: p.id,
            // notion.go's version: "2|", the page's last edit in RFC 3339
            // (Go's, no trailing zeros) and the week of its weekly re-read,
            // offset by its id so pages aren't all read again in one sync. A
            // page read again unchanged is updated in place.
            version: `2|${p.editedAt.replace(/\.?0+Z$/, "Z")}|${Math.floor(
              (Math.floor(Date.parse(syncedAt) / 1000) +
                Number(
                  createHash("sha256").update(p.id).digest().readBigUInt64BE() %
                    BigInt(NOTION_REREAD),
                )) /
                NOTION_REREAD,
            )}`,
            at: p.editedAt,
            title: p.title,
            url: p.url,
            // Its title and id, then its body; its last edit is its time.
            text: [
              `# ${p.title}`,
              "",
              `Page id: ${p.id}`,
              "",
              "## Overview",
              "",
              `${p.owner} keeps this page up to date.`,
              "",
              "- Status: in use",
              `- Owner: ${p.owner}`,
              "",
            ].join("\n"),
          })) ?? null,
      },
    ];
  if ("google" in s) {
    const keeps = googleKeeps(s.google);
    return [
      {
        stream: googleStream,
        documents: googleDocs
          .filter((d) => keeps(d.folder))
          .map((d) => ({
            externalId: d.id,
            // google.go's version: "1|", the Doc's modified time as Drive
            // gives it, Drive's version, then 16 hex digits of a hash of what
            // the document shows beside the export (its name, owner and link).
            version: `1|${d.modifiedAt}|${d.driveVersion}|${sha(`${d.name}\0${d.owner}\0${d.link}`, 16)}`,
            at: d.modifiedAt,
            title: d.name,
            url: d.link,
            text: [
              `# ${d.name}`,
              "",
              `Owner: ${d.owner}`,
              `Last modified: ${d.modifiedAt.slice(0, 16).replace("T", " ")} UTC`,
              `File id: ${d.id}`,
              "",
              "## Summary",
              "",
              "Written for the team, to read before the next review.",
              "",
              "## Next steps",
              "",
              "- Review by Friday",
              "- Share with the account owners",
              "",
            ].join("\n"),
          })),
      },
      {
        stream: googleTranscriptStream,
        documents: googleTranscripts
          .filter((t) => keeps(t.folder))
          .map((t) => ({
            externalId: t.id,
            // As a Doc's: "1|", the file's modified time, Drive's version and
            // a hash of its name, owner and link.
            version: `1|${t.modifiedAt}|${t.driveVersion}|${sha(`${t.name}\0${t.owner}\0${t.link}`, 16)}`,
            at: t.modifiedAt,
            title: t.name,
            url: t.link,
            // The file as Drive holds it, with google.go's note
            // (transcript.WithNote) after its header.
            text: [
              "WEBVTT",
              "",
              "NOTE",
              t.name,
              `Owner: ${t.owner}`,
              `Last modified: ${t.modifiedAt.slice(0, 16).replace("T", " ")} UTC`,
              `File id: ${t.id}`,
              "",
              ...t.turns.flatMap(([speaker, words], j) => [
                `${j + 1}`,
                `00:00:${String(j * 7 + 2).padStart(2, "0")}.000 --> 00:00:${String(j * 7 + 8).padStart(2, "0")}.000`,
                `<v ${speaker}>${words}</v>`,
                "",
              ]),
            ].join("\n"),
          })),
      },
      ...googleFileStreams(s.google, syncedAt),
    ];
  }
  if ("dealhub" in s)
    return [
      {
        stream: dealhubStream,
        // dealhub.go's dealhubDocOf: a submitted or won quote's PDF, at its
        // win, else its submission, versioned by "1|" and 32 hex digits of
        // a hash of its status and both times.
        documents: dealhubQuotes
          .filter((q) => q.status === "Submitted" || q.status === "Won")
          .map((q) => ({
            externalId: q.id,
            version: `1|${sha(`${q.status}\0${q.submitted}\0${q.won}`, 32)}`,
            at: q.won || q.submitted,
            title: `${q.name} (${q.number})`,
            url: `https://${s.dealhub.host}/quote/${q.id}`,
            text: textPdf([
              [
                `Quote ${q.number}: ${q.name}`,
                `Status: ${q.status}`,
                `Total: USD ${q.total.toLocaleString("en-US")}`,
              ],
            ]),
          })),
      },
    ];
  if ("attio" in s) {
    const held = attioScopes(src.secret);
    return [
      {
        stream: attioNotesStream,
        documents: attioTables
          .find((t) => t.name === attioNotesStream.table)!
          .scopes.every((scope) => held.has(scope))
          ? attioNotes
              .filter((n) => n.markdown)
              .map((n) => ({
                externalId: n.id,
                // attio.go's version: "1|" and 32 hex digits of the SHA-256
                // of the title and body, which Attio dates no edit of.
                version: `1|${sha(`${n.title}\0${n.markdown}`, 32)}`,
                at: n.createdAt,
                title: n.title || "Untitled note",
                // attio.go's link: the path the object's records' web_url
                // give it, then the record's id.
                url: `https://app.attio.com/${ATTIO_WORKSPACE}/${ATTIO_PATHS[n.parentObject]}/${n.parentRecordId}`,
                text: `# ${n.title || "Untitled note"}\n\n${n.markdown}`,
              }))
          : null,
      },
    ];
  }
  if ("hubspot" in s)
    return hubspotStreams.map((stream) => ({
      stream,
      documents: hubspotLacks(src.secret).has(
        hubspotObjects.find((o) => o.table === stream.table)!.scope,
      )
        ? null
        : hubspotActivities
            .filter((a) => a.stream === stream.name && a.body)
            .map(hubspotDocument),
    }));
  if ("atlassian" in s) {
    const spaces = atlassianSpaces(s.atlassian);
    return s.atlassian.confluence && !src.secret.includes("noconfluence")
      ? [
          {
            stream: atlassianStream,
            documents: atlassianPages
              .filter((p) => spaces.includes(p.space))
              .map((p) => ({
                externalId: p.id,
                // atlassian_confluence.go's version: "3|" and the page's version number.
                version: `3|${p.version}`,
                at: p.modifiedAt,
                title: p.title,
                url: `${s.atlassian.siteUrl}/wiki/spaces/${p.space}/pages/${p.id}`,
                text: [
                  `# ${p.title}`,
                  "",
                  `## Overview`,
                  "",
                  `${p.owner} keeps this page up to date.`,
                  "",
                  "> **Note**",
                  ">",
                  "> Ask in #help before changing it.",
                  "",
                ].join("\n"),
              })),
          },
        ]
      : [];
  }
  if (!("granola" in s)) return fileDocuments(src, syncedAt);
  const transcripts = !!s.granola.transcripts;
  return granolaStreams.map((stream) => ({
    stream,
    documents:
      stream.name === "transcripts" && !transcripts
        ? null
        : granolaNotes.map((n) => {
            const updated = n.title.includes("edited") ? syncedAt : n.updatedAt;
            const [[a], [b]] = n.attendees;
            const head = [
              `# ${n.title}`,
              "",
              `Date: ${n.createdAt.slice(0, 16).replace("T", " ")} UTC`,
              `Attendees: ${n.attendees.map(([name, email]) => `${name} <${email}>`).join(", ")}`,
              `Note id: ${n.id}`,
              "",
            ];
            const body =
              stream.name === "notes"
                ? [
                    "## Summary",
                    "",
                    `- ${a} walked through where ${n.title.toLowerCase()} stands.`,
                    `- ${b} owns the follow-ups, due within the week.`,
                    ...(n.title.includes("edited")
                      ? [`- Edited at ${updated}.`]
                      : []),
                  ]
                : [
                    `${a}: Let's start with ${n.title.toLowerCase()}.`,
                    `${b}: Sure. I'll share my screen.`,
                    ...(n.title.includes("edited")
                      ? [`${a}: Edited at ${updated}.`]
                      : []),
                  ];
            return {
              externalId: n.id,
              // RFC3339Nano, as Go writes it: no trailing zeros.
              version: `1|${updated.replace(/\.?0+Z$/, "Z")}`,
              at: n.createdAt,
              title: n.title,
              url: `https://notes.granola.ai/d/${n.id}`,
              text: [...head, ...body, ""].join("\n"),
            };
          }),
  }));
}

// A Salesforce org, as salesforce.go reads it with its Run As user: the
// standard objects it reads that the org has, then each custom object
// (…__c), keyed by Id, a column per field (compound addresses as one
// object) and a foreign key per lookup to one other table it reads.
type SalesforceObject = {
  name: string;
  rows: number;
  // [name, type ("" for anyType), nullable]; lookups end in Id (or __c)
  // and name their table.
  columns: [string, string, boolean][];
  lookups?: Record<string, string>;
};
const sfColumns = (
  ...fields: (string | [string, string])[]
): SalesforceObject["columns"] => [
  ["Id", "string", false],
  ...fields.map((f): [string, string, boolean] =>
    typeof f === "string" ? [f, "string", true] : [f[0], f[1], true],
  ),
  ["CreatedDate", "string", false],
  ["SystemModstamp", "string", false],
];
const salesforceObjects: SalesforceObject[] = [
  {
    name: "Account",
    rows: 412,
    columns: sfColumns(
      "Name",
      "Industry",
      "Type",
      ["AnnualRevenue", "number"],
      ["NumberOfEmployees", "number"],
      ["BillingAddress", "object"],
      "Website",
      "OwnerId",
    ),
    lookups: { OwnerId: "User" },
  },
  {
    name: "Contact",
    rows: 1630,
    columns: sfColumns("AccountId", "FirstName", "LastName", "Email", "Title"),
    lookups: { AccountId: "Account" },
  },
  {
    name: "Lead",
    rows: 2210,
    columns: sfColumns("Company", "FirstName", "LastName", "Email", "Status"),
  },
  {
    name: "Opportunity",
    rows: 690,
    columns: sfColumns(
      "AccountId",
      "Name",
      "StageName",
      ["Amount", "number"],
      "CloseDate",
      ["IsWon", "boolean"],
      "OwnerId",
    ),
    lookups: { AccountId: "Account", OwnerId: "User" },
  },
  {
    name: "OpportunityContactRole",
    rows: 920,
    columns: sfColumns("OpportunityId", "ContactId", "Role"),
    lookups: { OpportunityId: "Opportunity", ContactId: "Contact" },
  },
  {
    name: "OpportunityLineItem",
    rows: 1870,
    columns: sfColumns(
      "OpportunityId",
      "PricebookEntryId",
      ["Quantity", "number"],
      ["TotalPrice", "number"],
    ),
    lookups: {
      OpportunityId: "Opportunity",
      PricebookEntryId: "PricebookEntry",
    },
  },
  {
    name: "Case",
    rows: 1340,
    columns: sfColumns("AccountId", "ContactId", "Subject", "Status"),
    lookups: { AccountId: "Account", ContactId: "Contact" },
  },
  {
    name: "CaseComment",
    rows: 3105,
    columns: sfColumns("ParentId", "CommentBody", ["IsPublished", "boolean"]),
    lookups: { ParentId: "Case" },
  },
  { name: "User", rows: 38, columns: sfColumns("Name", "Email", "Title") },
  {
    name: "Campaign",
    rows: 24,
    columns: sfColumns("Name", "Type", "Status", "StartDate"),
  },
  {
    name: "CampaignMember",
    rows: 2890,
    columns: sfColumns("CampaignId", "ContactId", "LeadId", "Status"),
    lookups: { CampaignId: "Campaign", ContactId: "Contact", LeadId: "Lead" },
  },
  // WhoId may be a contact or a lead, so it is no foreign key.
  {
    name: "Task",
    rows: 8420,
    columns: sfColumns("WhoId", "WhatId", "Subject", "Status", "ActivityDate"),
  },
  {
    name: "Event",
    rows: 2650,
    columns: sfColumns("WhoId", "WhatId", "Subject", "StartDateTime"),
  },
  {
    name: "Contract",
    rows: 205,
    columns: sfColumns("AccountId", "StartDate", ["ContractTerm", "number"]),
    lookups: { AccountId: "Account" },
  },
  {
    name: "Order",
    rows: 540,
    columns: sfColumns("AccountId", "ContractId", "Status", "EffectiveDate"),
    lookups: { AccountId: "Account", ContractId: "Contract" },
  },
  {
    name: "OrderItem",
    rows: 1720,
    columns: sfColumns("OrderId", "Product2Id", ["Quantity", "number"]),
    lookups: { OrderId: "Order", Product2Id: "Product2" },
  },
  {
    name: "Product2",
    rows: 36,
    columns: sfColumns("Name", "ProductCode", ["IsActive", "boolean"]),
  },
  {
    name: "Pricebook2",
    rows: 3,
    columns: sfColumns("Name", ["IsStandard", "boolean"]),
  },
  {
    name: "PricebookEntry",
    rows: 108,
    columns: sfColumns("Pricebook2Id", "Product2Id", ["UnitPrice", "number"]),
    lookups: { Pricebook2Id: "Pricebook2", Product2Id: "Product2" },
  },
  {
    name: "Invoice__c",
    rows: 1150,
    columns: sfColumns("Account__c", ["Amount__c", "number"], "Status__c"),
    lookups: { Account__c: "Account" },
  },
];
// A Power BI tenant, as powerbi.go reads it: its workspaces, their
// semantic models (Payroll with row-level security), and each model's
// tables, typed as INFO.VIEW.COLUMNS types them, named
// <model slug>__<the model id's first 8>.<table>, with the relationships'
// one sides as keys and their many sides as foreign keys.
const POWERBI_WORKSPACES = [
  { id: "aaaaaaaa-1111-4111-8111-000000000001", name: "Finance" },
  { id: "aaaaaaaa-1111-4111-8111-000000000002", name: "Sales" },
];
type PowerBIModel = {
  id: string;
  name: string;
  workspace: string;
  rls?: true;
  tables: {
    name: string;
    columns: [string, string][];
    key: string;
    rows: number;
    references?: [column: string, table: string];
  }[];
  measures: number;
};
const powerbiModels: PowerBIModel[] = [
  {
    id: "3f2a1b9c-5d6e-4f70-8a91-b2c3d4e5f601",
    name: "Revenue",
    workspace: POWERBI_WORKSPACES[0].id,
    measures: 2,
    tables: [
      {
        name: "Customers",
        columns: [
          ["CustomerID", "Int64"],
          ["Name", "String"],
          ["Country", "String"],
        ],
        key: "CustomerID",
        rows: 48,
      },
      {
        name: "Invoices",
        columns: [
          ["InvoiceID", "Int64"],
          ["CustomerID", "Int64"],
          ["Amount", "Decimal"],
          ["IssuedAt", "DateTime"],
          ["Paid", "Boolean"],
        ],
        key: "InvoiceID",
        rows: 1240,
        references: ["CustomerID", "Customers"],
      },
    ],
  },
  {
    id: "5b6c7d8e-9f0a-4b1c-8d2e-3f4a5b6c7d03",
    name: "Payroll",
    workspace: POWERBI_WORKSPACES[0].id,
    rls: true,
    measures: 0,
    tables: [],
  },
  {
    id: "7c8d9e0f-1a2b-4c3d-8e4f-5a6b7c8d9e02",
    name: "Pipeline",
    workspace: POWERBI_WORKSPACES[1].id,
    measures: 1,
    tables: [
      {
        name: "Accounts",
        columns: [
          ["AccountID", "Int64"],
          ["Name", "String"],
          ["Industry", "String"],
        ],
        key: "AccountID",
        rows: 32,
      },
      {
        name: "Opportunities",
        columns: [
          ["OpportunityID", "String"],
          ["AccountID", "Int64"],
          ["Stage", "String"],
          ["Value", "Double"],
          ["CloseDate", "DateTime"],
        ],
        key: "OpportunityID",
        rows: 210,
        references: ["AccountID", "Accounts"],
      },
    ],
  },
];
// powerbi.go's powerbiModelColumns and powerbiMeasureColumns.
const POWERBI_MODEL_COLUMNS: ConnectorColumn[] = [
  ["id", "string"],
  ["name", "string"],
  ["workspace_id", "string"],
  ["workspace", "string"],
  ["web_url", "string", true],
  ["configured_by", "string", true],
  ["created_at", "string", true],
  ["storage_mode", "string", true],
  ["refreshable", "boolean"],
  ["row_level_security", "boolean"],
  ["table_prefix", "string"],
].map(([name, type, nullable]) => ({
  name: name as string,
  type: type as string,
  ...(nullable ? { nullable: true } : {}),
}));
const POWERBI_MEASURE_COLUMNS: ConnectorColumn[] = [
  ["model_id", "string"],
  ["table", "string"],
  ["name", "string"],
  ["expression", "string", true],
  ["description", "string", true],
  ["format_string", "string", true],
  ["display_folder", "string", true],
  ["data_type", "string", true],
  ["hidden", "boolean", true],
  ["state", "string", true],
].map(([name, type, nullable]) => ({
  name: name as string,
  type: type as string,
  ...(nullable ? { nullable: true } : {}),
}));
const powerbiPrefix = (m: PowerBIModel) =>
  `${m.name.toLowerCase().replace(/[^a-z0-9]+/g, "_")}__${m.id.slice(0, 8)}`;
const powerbiLabel = (m: PowerBIModel) =>
  `${POWERBI_WORKSPACES.find((w) => w.id === m.workspace)!.name} / ${m.name}`;
// Every table a Power BI connection may hold, as syncTables writes them.
const powerbiObjects = (): ApiObject[] => [
  {
    name: "semantic_models",
    key: ["id"],
    columns: [],
    rows: powerbiModels.length,
  },
  {
    name: "measures",
    key: ["model_id", "table", "name"],
    columns: [],
    rows: powerbiModels.reduce((n, m) => n + m.measures, 0),
  },
  ...powerbiModels.flatMap((m) =>
    m.tables.map((t) => ({
      name: `${powerbiPrefix(m)}.${t.name}`,
      key: [t.key],
      columns: t.columns.map(([name]) => name),
      rows: t.rows,
    })),
  ),
];

// powerbi.go's Discover: the app's workspaces (or the ones named), their
// models' tables, and the models and measures tables.
function discoverPowerBI(
  p: PowerBIConnectorConfig,
  secret: string,
): ConnectorDiscovery | SourceError {
  if (secret.includes("nosp"))
    return refused(
      'Power BI won\'t let the app read the workspaces (PowerBINotAuthorizedException): a Fabric administrator must turn on "Service principals can call Fabric public APIs" for it in the tenant settings',
    );
  const missing = (p.workspaces || []).find(
    (id) => !POWERBI_WORKSPACES.some((w) => w.id === id),
  );
  if (missing)
    return refused(
      `the app isn't in workspace ${missing}: add it as a Contributor (Manage access in the workspace), and check the ID`,
    );
  const read = powerbiModels.filter(
    (m) => !p.workspaces?.length || p.workspaces.includes(m.workspace),
  );
  const unavailable = read
    .filter((m) => m.rls)
    .map(
      (m) =>
        `${powerbiLabel(m)}: it has row-level security, under which Power BI lets no app query a model`,
    );
  if (secret.includes("viewer")) {
    const first = read.find((m) => !m.rls)!;
    return refused(
      `the app can read no semantic model: Power BI won't let the app read semantic model ${powerbiLabel(first)} (the app has no Build permission on it): add it to the workspace as a Contributor, and have a Fabric administrator turn on "Semantic Model Execute Queries REST API"`,
    );
  }
  const data: ConnectorTable[] = read.flatMap((m) =>
    m.tables.map((t) => ({
      name: `${powerbiPrefix(m)}.${t.name}`,
      estimatedRows: String(t.rows),
      columns: t.columns.map(([name, type]) => ({
        name,
        type,
        ...(name === t.key ? {} : { nullable: true }),
      })),
      primaryKey: [t.key],
      foreignKeys: t.references
        ? [
            {
              column: t.references[0],
              referencedTable: `${powerbiPrefix(m)}.${t.references[1]}`,
              referencedColumn: t.references[0],
            },
          ]
        : [],
    })),
  );
  if (!data.length)
    return refused(
      "the app's workspaces hold no semantic model with a table to read",
    );
  const tables: ConnectorTable[] = [
    {
      name: "semantic_models",
      columns: POWERBI_MODEL_COLUMNS,
      primaryKey: ["id"],
    },
    {
      name: "measures",
      columns: POWERBI_MEASURE_COLUMNS,
      primaryKey: ["model_id", "table", "name"],
      foreignKeys: [
        {
          column: "model_id",
          referencedTable: "semantic_models",
          referencedColumn: "id",
        },
      ],
    },
    ...data.sort((a, b) => a.name!.localeCompare(b.name!)),
  ];
  const chosen = (p.tables || []).find(
    (t) => !tables.some((x) => x.name === t),
  );
  if (chosen)
    return invalid(
      `table "${chosen}" is not in the semantic models the app can read`,
    );
  return unavailable.length ? { tables, unavailable } : { tables };
}

// What a Run As user with minimal access reads.
const salesforceMinimal = new Set(["Account", "Contact", "Lead"]);

function discoverSalesforce(secret: string): ConnectorDiscovery {
  const readable = salesforceObjects.filter(
    (o) => !secret.includes("minimal") || salesforceMinimal.has(o.name),
  );
  const names = new Set(readable.map((o) => o.name));
  const tables = readable.map(
    (o, i): ConnectorTable => ({
      name: o.name,
      columns: o.columns.map(([name, type, nullable]) => ({
        name,
        ...(type ? { type } : {}),
        ...(nullable ? { nullable } : {}),
      })),
      primaryKey: ["Id"],
      foreignKeys: Object.entries(o.lookups || {})
        .filter(([, table]) => names.has(table))
        .map(([column, table]) => fk(column, table, "Id")),
      estimatedRows: String(o.rows),
      ...(i === 0
        ? {
            preview: [
              JSON.stringify({
                Id: "0015g00000AcmeAAA",
                Name: "Acme Corp",
                Industry: "Manufacturing",
                AnnualRevenue: 12500000,
                BillingAddress: { city: "Leeds", country: "United Kingdom" },
              }),
            ],
          }
        : {}),
    }),
  );
  const why =
    "the org doesn't have this object, or the Run As user may not read it; give the user Read access to it in a permission set";
  const unavailable = [
    ...salesforceObjects
      .filter((o) => !names.has(o.name))
      .map((o) => `${o.name}: ${why}`),
    `Quote: ${why}`,
  ];
  return { tables, unavailable };
}

// An Atlassian Cloud site (atlassian.go): Jira's projects, issues,
// comments, links and users, and Confluence's spaces and pages, as one
// account reads them with its email and API token. Issues, comments and
// links count per project read, pages per space read.
const ATLASSIAN_PROJECTS = ["ENG", "OPS", "SALES"];
const ATLASSIAN_SPACES = ["DOCS", "ENG", "HR"];
const atlassianObjects = (projects: number, spaces: string[]) => ({
  jira: [
    object(
      "projects",
      "project_id",
      [
        "project_id",
        "key",
        "name",
        "type",
        "style",
        "category",
        "lead_id",
        "description",
        "private",
        "url",
      ],
      projects,
    ),
    object(
      "issues",
      "issue_id",
      [
        "issue_id",
        "key",
        "project_id",
        "project_key",
        "type",
        "status",
        "status_category",
        "priority",
        "summary",
        "description",
        "assignee_id",
        "reporter_id",
        "creator_id",
        "labels",
        "components",
        "fix_versions",
        "parent_id",
        "parent_key",
        "resolution",
        "created_at",
        "updated_at",
        "resolved_at",
        "due_date",
        "url",
        "story_points",
        "sprint",
      ],
      137 * projects,
    ),
    object(
      "issue_comments",
      "comment_id",
      [
        "comment_id",
        "issue_id",
        "author_id",
        "body",
        "created_at",
        "updated_at",
      ],
      393 * projects,
    ),
    object(
      "issue_links",
      "link_id",
      [
        "link_id",
        "type",
        "outward",
        "inward",
        "from_issue_id",
        "from_issue_key",
        "to_issue_id",
        "to_issue_key",
      ],
      32 * projects,
    ),
    object(
      "users",
      "account_id",
      ["account_id", "account_type", "display_name", "email", "active"],
      18,
    ),
  ],
  confluence: [
    object(
      "spaces",
      "space_id",
      [
        "space_id",
        "key",
        "name",
        "type",
        "status",
        "author_id",
        "homepage_id",
        "created_at",
        "url",
      ],
      spaces.length,
    ),
    object(
      "pages",
      "page_id",
      [
        "page_id",
        "space_id",
        "title",
        "parent_id",
        "parent_type",
        "status",
        "author_id",
        "owner_id",
        "created_at",
        "version",
        "modified_at",
        "modified_by_id",
        "url",
      ],
      atlassianPages.filter((p) => spaces.includes(p.space)).length +
        7 * spaces.length,
    ),
  ],
});
const atlassianForeignKeys: Record<string, ConnectorForeignKey[]> = {
  projects: [fk("lead_id", "users", "account_id")],
  issues: [
    fk("project_id", "projects", "project_id"),
    fk("assignee_id", "users", "account_id"),
    fk("reporter_id", "users", "account_id"),
    fk("creator_id", "users", "account_id"),
    fk("parent_id", "issues", "issue_id"),
  ],
  issue_comments: [
    fk("issue_id", "issues", "issue_id"),
    fk("author_id", "users", "account_id"),
  ],
  issue_links: [
    fk("from_issue_id", "issues", "issue_id"),
    fk("to_issue_id", "issues", "issue_id"),
  ],
  pages: [
    fk("space_id", "spaces", "space_id"),
    fk("parent_id", "pages", "page_id"),
    fk("author_id", "users", "account_id"),
    fk("owner_id", "users", "account_id"),
  ],
};
const atlassianStream: MockStream = {
  name: "pages",
  table: "pages",
  title: "Pages",
  description:
    "Each current Confluence page the account can view, as Markdown: its title as a heading, then its body, " +
    "with code macros as code blocks and info, note, warning and tip panels as quotes.",
  mediaType: "text/markdown",
};
const ATLASSIAN_PAGE_TITLES = [
  "Runbook",
  "Onboarding",
  "Release process",
  "On-call guide",
  "Architecture",
];
// The pages with a body, newest edit first, spread over the spaces.
const atlassianPages = Array.from({ length: 40 }, (_, i) => ({
  id: String(98000 + i),
  title: `${ATLASSIAN_PAGE_TITLES[i % ATLASSIAN_PAGE_TITLES.length]} ${Math.floor(i / 5) + 1}`,
  space: ATLASSIAN_SPACES[i % ATLASSIAN_SPACES.length]!,
  version: (i % 4) + 1,
  modifiedAt: new Date(
    Date.parse("2026-10-28T09:00:00.000Z") - i * 31 * 3_600_000,
  ).toISOString(),
  owner: PEOPLE_AT_WORK[i % PEOPLE_AT_WORK.length]!,
}));
/** The spaces an Atlassian connector reads that the site holds. */
const atlassianSpaces = (a: AtlassianConnectorConfig) =>
  a.spaceKeys?.length
    ? ATLASSIAN_SPACES.filter((k) => a.spaceKeys!.includes(k))
    : ATLASSIAN_SPACES;

/**
 * An Atlassian site's name from what was typed, or why it is none, as
 * atlassian.go's atlassianSite reads it: its bare name, its host or any
 * https URL on it.
 */
function atlassianSiteOf(typed: string): string | SourceError {
  let t = typed.trim().toLowerCase();
  if (!t.includes("://")) {
    if (!t.includes(".") && !t.includes("/")) t += ".atlassian.net";
    t = "https://" + t;
  }
  let u: URL;
  try {
    u = new URL(t);
  } catch {
    return invalid(
      "enter your Atlassian Cloud site, such as https://acme.atlassian.net",
    );
  }
  if (u.protocol !== "https:" || u.username || u.password || u.port)
    return invalid(
      "enter your Atlassian Cloud site, such as https://acme.atlassian.net",
    );
  const m = /^([a-z0-9][a-z0-9-]{0,62})\.atlassian\.net$/.exec(u.hostname);
  if (!m || m[1]!.endsWith("-"))
    return invalid(
      "enter your Atlassian Cloud site, such as https://acme.atlassian.net: Foundry reads Cloud sites only",
    );
  return m[1]!;
}

/** atlassian.go's Prepare, from the WFE's config (sourceFromProto's checks first). */
function prepareAtlassian(
  raw: AtlassianConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const jira = !!raw.jira,
    confluence = !!raw.confluence;
  if (!jira && raw.projectKeys?.length)
    return invalid("project keys need Jira on");
  if (!confluence && raw.spaceKeys?.length)
    return invalid("space keys need Confluence on");
  const token = String(raw.apiToken || "").trim();
  if (!/^[\x21-\x7e]{16,1000}$/.test(token))
    return invalid(
      "enter an Atlassian API token, made at id.atlassian.com › Security › API tokens",
    );
  const site = atlassianSiteOf(String(raw.siteUrl || ""));
  if (typeof site !== "string") return site;
  const email = String(raw.email || "").trim();
  if (!/^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/.test(email))
    return invalid(
      "enter the email of the Atlassian account the API token belongs to",
    );
  if (!jira && !confluence) return invalid("turn on Jira, Confluence or both");
  const keys = (
    list: string[] | undefined,
    upper: boolean,
    re: RegExp,
    what: string,
  ) => {
    const out: string[] = [];
    for (const typed of list || []) {
      const key = upper ? typed.trim().toUpperCase() : typed.trim();
      if (!re.test(key)) return invalid(`"${key}" is not a ${what} key`);
      if (!out.includes(key)) out.push(key);
    }
    return out.length > 100
      ? invalid(`name at most 100 ${what} keys, or none to read every one`)
      : out;
  };
  const projectKeys = keys(
      raw.projectKeys,
      true,
      /^[A-Z][A-Z0-9_]{0,254}$/,
      "Jira project",
    ),
    spaceKeys = keys(
      raw.spaceKeys,
      false,
      /^~?[A-Za-z0-9_:-]{1,255}$/,
      "Confluence space",
    );
  if (!Array.isArray(projectKeys)) return projectKeys;
  if (!Array.isArray(spaceKeys)) return spaceKeys;
  return {
    kind: "atlassian",
    settings: {
      atlassian: {
        siteUrl: `https://${site}.atlassian.net`,
        email,
        jira,
        confluence,
        ...(projectKeys.length ? { projectKeys } : {}),
        ...(spaceKeys.length ? { spaceKeys } : {}),
      },
    },
    secret: token,
    workspaceId,
  };
}

/** atlassian.go's Discover over the mock site. */
function discoverAtlassian(
  src: Source,
  a: AtlassianConnectorConfig,
): ConnectorDiscovery | SourceError {
  if (src.secret.includes("bad"))
    return {
      ...refused(
        `Atlassian rejected this email and API token for ${a.siteUrl}; check both and enter the token again`,
      ),
      rejected: true,
    };
  const jira = a.jira && !src.secret.includes("nojira"),
    confluence = a.confluence && !src.secret.includes("noconfluence");
  if (!jira && !confluence)
    return refused(
      `this account can read neither Jira nor Confluence on ${a.siteUrl}; check its product access and test again`,
    );
  const projects = a.projectKeys?.length
      ? ATLASSIAN_PROJECTS.filter((k) => a.projectKeys!.includes(k))
      : ATLASSIAN_PROJECTS,
    spaces = atlassianSpaces(a),
    objects = atlassianObjects(projects.length, spaces);
  const readable = new Set([
    ...(jira
      ? objects.jira
          .map((o) => o.name)
          .filter((n) => n !== "users" || !src.secret.includes("nousers"))
      : []),
    ...(confluence ? objects.confluence.map((o) => o.name) : []),
  ]);
  const d = apiDiscovery(
    [
      ...(a.jira ? objects.jira : []),
      ...(a.confluence ? objects.confluence : []),
    ],
    atlassianForeignKeys,
    (name) => readable.has(name),
    (name) =>
      name === "users" && jira
        ? "give the account the Browse users and groups global permission"
        : `this account has no access to ${objects.jira.some((o) => o.name === name) ? "Jira" : "Confluence"} on this site`,
  );
  const missing = [
    ...(a.jira
      ? (a.projectKeys || []).filter((k) => !ATLASSIAN_PROJECTS.includes(k))
      : []
    ).map(
      (k) =>
        `Jira project ${k}: the account can't browse it, or no project has this key`,
    ),
    ...(a.confluence
      ? (a.spaceKeys || []).filter((k) => !ATLASSIAN_SPACES.includes(k))
      : []
    ).map(
      (k) =>
        `Confluence space ${k}: the account can't view it, or no space has this key`,
    ),
  ];
  const unavailable = [...missing, ...(d.unavailable || [])];
  return unavailable.length
    ? { tables: d.tables, unavailable }
    : { tables: d.tables };
}

// An unreadable object is listed by name, or "name: reason" where the
// source says why.
function apiDiscovery(
  objects: ApiObject[],
  foreignKeys: Record<string, ConnectorForeignKey[]>,
  readable: (name: string) => boolean,
  reason: (name: string) => string = () => "",
): ConnectorDiscovery {
  const tables: ConnectorTable[] = objects
    .filter((o) => readable(o.name))
    .map((o) => ({
      name: o.name,
      primaryKey: o.key,
      foreignKeys: (foreignKeys[o.name] || []).filter((fk) =>
        readable(fk.referencedTable),
      ),
    }));
  const unavailable = objects
    .filter((o) => !readable(o.name))
    .map((o) => (reason(o.name) ? `${o.name}: ${reason(o.name)}` : o.name));
  return unavailable.length ? { tables, unavailable } : { tables };
}

// ---------------------------------------------------------------- Databases

type DbTable = {
  name: string;
  columns: [name: string, postgres: string, mysql: string, nullable?: true][];
  primaryKey: string[];
  foreignKeys: [column: string, table: string, referenced: string][];
  rows: number;
};
const shop: DbTable[] = [
  {
    name: "accounts",
    columns: [
      ["id", "uuid", "char(36)"],
      ["name", "text", "varchar(255)"],
      ["plan", "text", "varchar(32)"],
      ["created_at", "timestamp with time zone", "datetime"],
    ],
    primaryKey: ["id"],
    foreignKeys: [],
    rows: 412,
  },
  {
    name: "users",
    columns: [
      ["id", "uuid", "char(36)"],
      ["account_id", "uuid", "char(36)"],
      ["email", "text", "varchar(255)"],
      ["name", "text", "varchar(255)", true],
      ["created_at", "timestamp with time zone", "datetime"],
    ],
    primaryKey: ["id"],
    foreignKeys: [["account_id", "accounts", "id"]],
    rows: 2318,
  },
  {
    name: "products",
    columns: [
      ["id", "integer", "int"],
      ["sku", "text", "varchar(64)"],
      ["name", "text", "varchar(255)"],
      ["price", "numeric(10,2)", "decimal(10,2)"],
    ],
    primaryKey: ["id"],
    foreignKeys: [],
    rows: 86,
  },
  {
    name: "orders",
    columns: [
      ["id", "bigint", "bigint"],
      ["account_id", "uuid", "char(36)"],
      ["user_id", "uuid", "char(36)", true],
      ["status", "text", "varchar(32)"],
      ["total", "numeric(12,2)", "decimal(12,2)"],
      ["placed_at", "timestamp with time zone", "datetime"],
    ],
    primaryKey: ["id"],
    foreignKeys: [
      ["account_id", "accounts", "id"],
      ["user_id", "users", "id"],
    ],
    rows: 9604,
  },
  {
    name: "order_items",
    columns: [
      ["order_id", "bigint", "bigint"],
      ["line", "integer", "int"],
      ["product_id", "integer", "int"],
      ["quantity", "integer", "int"],
      ["unit_price", "numeric(10,2)", "decimal(10,2)"],
    ],
    primaryKey: ["order_id", "line"],
    foreignKeys: [
      ["order_id", "orders", "id"],
      ["product_id", "products", "id"],
    ],
    rows: 22417,
  },
  // The sales team's contacts: the people the Sales graph enriches.
  {
    name: "people",
    columns: PEOPLE_COLUMNS,
    primaryKey: ["contact_id"],
    foreignKeys: [],
    rows: PEOPLE.length,
  },
];

// The sample company's database name, wherever it runs
// (src/web/areas/ontology/sample.ts).
const ACME_DATABASE = "acme";
// Acme Corp's tables, as local/acme/acme.sql creates and fills them:
// "  name type[ NOT NULL]" columns, its keys, and a row per value line.
const acme: DbTable[] = (() => {
  const sql = readFileSync(
    new URL("../../local/acme/acme.sql", import.meta.url),
    "utf8",
  );
  return [...sql.matchAll(/CREATE TABLE (\w+) \(\n([\s\S]*?)\n\);/g)].map(
    ([, name, body]) => {
      const lines = body!.split(",\n").map((l) => l.trim());
      const values = sql
        .slice(sql.indexOf(`INSERT INTO ${name} `))
        .split(";")[0]!;
      return {
        name: name!,
        columns: lines
          .filter((l) => !/^(PRIMARY|FOREIGN) KEY/.test(l))
          .map((l): DbTable["columns"][number] => {
            const [column, type] = l.split(" ");
            return l.endsWith("NOT NULL")
              ? [column!, type!, type!]
              : [column!, type!, type!, true];
          }),
        primaryKey: /PRIMARY KEY \(([^)]+)\)/.exec(body!)![1]!.split(", "),
        foreignKeys: [
          ...body!.matchAll(
            /FOREIGN KEY \((\w+)\) REFERENCES (\w+) \((\w+)\)/g,
          ),
        ].map(([, column, table, referenced]) => [
          column!,
          table!,
          referenced!,
        ]),
        rows: values.split("\n").filter((l) => l.startsWith("  (")).length,
      };
    },
  );
})();

// A database whose name contains "big" is the Shop database grown past the
// row limit: its orders hold about 3.1M rows.
const bigShop: DbTable[] = shop.map((t) =>
  t.name === "orders" ? { ...t, rows: 3_100_000 } : t,
);
/** The tables a database's settings name. */
const databaseTables = (db: DatabaseConnectorConfig) =>
  db.database === ACME_DATABASE
    ? acme
    : db.database?.includes("big")
      ? bigShop
      : shop;

/** The kinds that read a database's tables with DatabaseConnectorConfig. */
type DatabaseKind = "postgres" | "mysql" | "sqlserver";
const databaseKinds: DatabaseKind[] = ["postgres", "mysql", "sqlserver"];
const databaseOf = (s: ConnectorConfig) =>
  "postgres" in s
    ? s.postgres
    : "mysql" in s
      ? s.mysql
      : "sqlserver" in s
        ? s.sqlserver
        : undefined;

// A PostgreSQL column type as SQL Server's INFORMATION_SCHEMA names it.
const sqlserverType = (pg: string) =>
  ({
    uuid: "uniqueidentifier",
    text: "nvarchar",
    integer: "int",
    bigint: "bigint",
    boolean: "bit",
    date: "date",
    "timestamp with time zone": "datetimeoffset",
    "timestamp without time zone": "datetime2",
  })[pg] || (/^numeric/.test(pg) ? "decimal" : pg);

// A PostgreSQL column type as Snowflake's INFORMATION_SCHEMA names it, a
// NUMBER with its precision and scale (connector/snowflake.go).
const snowflakeType = (pg: string) => {
  const numeric = /^numeric\((\d+),(\d+)\)/.exec(pg);
  return numeric
    ? `NUMBER(${numeric[1]},${numeric[2]})`
    : {
        integer: "NUMBER(38,0)",
        bigint: "NUMBER(38,0)",
        boolean: "BOOLEAN",
        date: "DATE",
        "timestamp with time zone": "TIMESTAMP_TZ",
        "timestamp without time zone": "TIMESTAMP_NTZ",
      }[pg] || "TEXT";
};

// A PostgreSQL column type as Redshift's svv_columns writes it, a string
// with its length and a decimal with its precision and scale
// (connector/redshift.go's redshiftType): Redshift has no uuid, and its
// text is VARCHAR(256).
const redshiftType = (pg: string) =>
  ({
    uuid: "character(36)",
    text: "character varying(256)",
  })[pg] || pg;

// The Shop database as a Snowflake database holds it: its tables in the
// SALES schema, named SCHEMA.TABLE, in upper case.
const snowflakeShop: DbTable[] = shop.map((t) => ({
  ...t,
  name: "SALES." + t.name.toUpperCase(),
  columns: t.columns.map(([name, ...rest]) => [name.toUpperCase(), ...rest]),
  primaryKey: t.primaryKey.map((k) => k.toUpperCase()),
  foreignKeys: t.foreignKeys.map(([column, table, referenced]) => [
    column.toUpperCase(),
    "SALES." + table.toUpperCase(),
    referenced.toUpperCase(),
  ]),
}));

// A PostgreSQL column type as Oracle's ALL_TAB_COLUMNS names it, a NUMBER
// with its precision and scale (connector/oracle.go's oracleColumnType).
const oracleType = (pg: string) => {
  const numeric = /^numeric\((\d+),(\d+)\)/.exec(pg);
  return numeric
    ? `NUMBER(${numeric[1]},${numeric[2]})`
    : {
        integer: "NUMBER(10,0)",
        bigint: "NUMBER(19,0)",
        boolean: "NUMBER(1,0)",
        date: "DATE",
        "timestamp with time zone": "TIMESTAMP(6) WITH TIME ZONE",
        "timestamp without time zone": "TIMESTAMP(6)",
      }[pg] || "VARCHAR2";
};

// A PostgreSQL column type as Unity Catalog's information_schema names it
// (full_data_type, which connector/databricks.go reads in upper case).
const databricksType = (pg: string) => {
  const numeric = /^numeric\((\d+),(\d+)\)/.exec(pg);
  return numeric
    ? `DECIMAL(${numeric[1]},${numeric[2]})`
    : {
        integer: "INT",
        bigint: "BIGINT",
        boolean: "BOOLEAN",
        date: "DATE",
        "timestamp with time zone": "TIMESTAMP",
        "timestamp without time zone": "TIMESTAMP_NTZ",
      }[pg] || "STRING";
};

// The Shop database as a Unity Catalog catalog holds it: its tables in the
// sales schema of the connection's first catalog, named
// CATALOG.SCHEMA.TABLE, in lower case.
const databricksShop = (catalog: string): DbTable[] => [
  ...shop.map(
    (t): DbTable => ({
      ...t,
      name: `${catalog}.sales.${t.name}`,
      foreignKeys: t.foreignKeys.map(([column, table, referenced]) => [
        column,
        `${catalog}.sales.${table}`,
        referenced,
      ]),
    }),
  ),
  ...(catalog.includes("metrics") ? databricksMetrics : []),
];

// The definitions of a catalog's metric views, as
// connector/databricks_metrics.go lists them: one view of three measures and
// two dimensions.
const databricksMetricPart = (
  name: string,
  rows: number,
  extra: string[] = [],
): DbTable => ({
  name,
  primaryKey: ["metric_view", "name"],
  foreignKeys: [["metric_view", "metric_views", "name"]],
  rows,
  columns: [
    ["metric_view", "text", "text"],
    ["name", "text", "text"],
    ...[
      "expression",
      "description",
      "display_name",
      "synonyms",
      "data_type",
      "format",
      ...extra,
    ].map((c): DbTable["columns"][number] => [c, "text", "text", true]),
  ],
});
const databricksMetrics: DbTable[] = [
  {
    name: "metric_views",
    primaryKey: ["name"],
    foreignKeys: [],
    rows: 1,
    columns: [
      ["name", "text", "text"],
      ...[
        "comment",
        "owner",
        "source",
        "filter",
        "joins",
        "yaml_version",
        "definition",
      ].map((c): DbTable["columns"][number] => [c, "text", "text", true]),
      ["last_altered", "timestamp with time zone", "datetime", true],
      ["last_altered_by", "text", "text", true],
      ["problem", "text", "text", true],
    ],
  },
  databricksMetricPart("metric_view_measures", 3, ["window", "partition"]),
  databricksMetricPart("metric_view_dimensions", 2),
];
const databricksMetricTable = (name: string) =>
  databricksMetrics.some((t) => t.name === name);

// A column's type as SAP HANA's SYS.TABLE_COLUMNS names it, from its
// PostgreSQL and MySQL types (connector/sap_hana.go): a DECIMAL with its
// precision and scale, and text an NVARCHAR with its length (the MySQL
// type's, else 5000), which tells an ABAP DATS date, NVARCHAR(8), apart.
const sapHanaType = (pg: string, my: string) => {
  const numeric = /^numeric\((\d+),(\d+)\)/.exec(pg);
  const length = /^(?:var)?char\((\d+)\)$/.exec(my)?.[1] ?? "5000";
  return numeric
    ? `DECIMAL(${numeric[1]},${numeric[2]})`
    : {
        integer: "INTEGER",
        bigint: "BIGINT",
        boolean: "BOOLEAN",
        date: "DATE",
        "timestamp with time zone": "TIMESTAMP",
        "timestamp without time zone": "TIMESTAMP",
      }[pg] || `NVARCHAR(${length})`;
};

// The Shop database as an SAP HANA database holds it: its tables in the
// SALES schema, named SCHEMA.TABLE, in upper case, its orders with the
// day each was last changed as an ABAP DATS (AEDAT, YYYYMMDD).
const sapHanaShop: DbTable[] = snowflakeShop.map(
  (t): DbTable =>
    t.name === "SALES.ORDERS"
      ? { ...t, columns: [...t.columns, ["AEDAT", "text", "char(8)"]] }
      : t,
);

// A PostgreSQL column type as BigQuery's INFORMATION_SCHEMA.COLUMNS names it
// (connector/bigquery.go).
const bigqueryType = (pg: string) => {
  const numeric = /^numeric\((\d+),(\d+)\)/.exec(pg);
  return numeric
    ? `NUMERIC(${numeric[1]}, ${numeric[2]})`
    : {
        integer: "INT64",
        bigint: "INT64",
        boolean: "BOOL",
        date: "DATE",
        "timestamp with time zone": "TIMESTAMP",
        "timestamp without time zone": "DATETIME",
      }[pg] || "STRING";
};

// The Shop database as a BigQuery dataset holds it: its tables in the sales
// dataset, named DATASET.TABLE.
const bigqueryShop: DbTable[] = shop.map((t) => ({
  ...t,
  name: "sales." + t.name,
  foreignKeys: t.foreignKeys.map(([column, table, referenced]) => [
    column,
    "sales." + table,
    referenced,
  ]),
}));

// A table as a test lists it, with the database's estimate of its rows: none
// for an empty one, as neither database's 0 is an estimate. Unity Catalog's
// information_schema keeps no estimate.
// Each kind's name for a column's PostgreSQL and MySQL types, as its
// catalog writes it.
type ColumnKind =
  | "postgres"
  | "sqlserver"
  | "snowflake"
  | "oracle"
  | "redshift"
  | "databricks"
  | "sap_hana"
  | "bigquery";
const columnTypes: Record<ColumnKind, (pg: string, my: string) => string> = {
  postgres: (pg: string) => pg,
  sqlserver: sqlserverType,
  snowflake: snowflakeType,
  oracle: oracleType,
  redshift: redshiftType,
  databricks: databricksType,
  sap_hana: sapHanaType,
  bigquery: bigqueryType,
};
function dbTable(t: DbTable, kind: ColumnKind | "mysql"): ConnectorTable {
  return {
    name: t.name,
    ...(t.rows > 0 && kind !== "databricks"
      ? { estimatedRows: String(t.rows) }
      : {}),
    columns: t.columns.map(
      ([name, pg, my, nullable]): ConnectorColumn => ({
        name,
        type: kind === "mysql" ? my : columnTypes[kind](pg, my),
        ...(nullable ? { nullable } : {}),
      }),
    ),
    primaryKey: t.primaryKey,
    foreignKeys: t.foreignKeys.map(([column, table, referenced]) => ({
      column,
      referencedTable: table,
      referencedColumn: referenced,
    })),
  };
}

// The guard refuses loopback, private, link-local, CGNAT and reserved hosts.
const PRIVATE_HOST =
  /^(localhost|.*\.localhost|127\.|10\.|192\.168\.|169\.254\.|172\.(1[6-9]|2\d|3[01])\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|0\.|\[?::1\]?$|\[?f[cd])/i;

// Each kind's default port and schema (none: the database is the scope).
const DATABASE_DEFAULTS: Record<DatabaseKind, [port: number, schema?: string]> =
  { postgres: [5432, "public"], mysql: [3306], sqlserver: [1433, "dbo"] };

function prepareDatabase(
  kind: DatabaseKind,
  c: DatabaseConnectorConfig,
): DatabaseConnectorConfig | SourceError {
  const host = (c.host || "").trim(),
    database = (c.database || "").trim(),
    user = (c.user || "").trim(),
    [defaultPort, defaultSchema] = DATABASE_DEFAULTS[kind];
  if (!host || /[/\s]/.test(host))
    return invalid("enter the database server's host name or IP address");
  if (!database) return invalid("enter the database name");
  if (!user) return invalid("enter the database user");
  if (!c.password) return invalid("enter the database password");
  if (kind === "sqlserver" && host.includes("\\"))
    return invalid(
      "enter the server's host name without an instance name (host\\instance); give a named instance's TCP port instead",
    );
  const port = c.port || defaultPort;
  if (port < 1 || port > 65535)
    return invalid("the database port must be between 1 and 65535");
  const schema = (c.schema || "").trim();
  if (!defaultSchema && schema)
    return invalid(
      "this database has no schema setting; use the database name",
    );
  const tables = [
    ...new Set((c.tables || []).map((t) => t.trim()).filter(Boolean)),
  ];
  if (c.ca && !c.ca.includes("-----BEGIN CERTIFICATE-----"))
    return invalid("the CA certificate is not a PEM certificate");
  // The WFE checks cursor columns as Snowflake's.
  const cursorColumns: Record<string, string> = {};
  for (const [table, column] of Object.entries(c.cursorColumns || {})) {
    const [t, col] = [table.trim(), column.trim()];
    if (!t || !col) continue;
    if (tables.length && !tables.includes(t))
      return invalid(
        `cursor column ${col} names table ${t}, which is not chosen`,
      );
    cursorColumns[t] = col;
  }
  return {
    host,
    port,
    database,
    user,
    ...(defaultSchema ? { schema: schema || defaultSchema } : {}),
    ...(tables.length ? { tables } : {}),
    ...(c.disableTls ? { disableTls: true } : {}),
    ...(c.ca ? { ca: c.ca } : {}),
    ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
    // As the WFE stores it: off is no setting, and PostgreSQL's publication
    // defaults to helix_foundry. SQL Server has no log capture.
    ...(c.cdc?.enabled && kind !== "sqlserver"
      ? {
          cdc: {
            enabled: true,
            ...(kind === "postgres"
              ? { publication: c.cdc.publication?.trim() || "helix_foundry" }
              : c.cdc.serverId
                ? { serverId: c.cdc.serverId }
                : {}),
          },
        }
      : {}),
  };
}

function discoverDatabase(
  kind: DatabaseKind,
  s: DatabaseConnectorConfig,
  password: string,
): ConnectorDiscovery | SourceError {
  if (PRIVATE_HOST.test(s.host!))
    return invalid(
      "that host is not on the public internet; Helix can only reach public database hosts",
    );
  if (s.host!.endsWith(".invalid"))
    return refused(
      "could not connect; check the host, port and connection settings, then test again",
    );
  // SQL Server's own words (connector/sqlserver.go): a refused login is the
  // credential itself; a database the login can't open is not.
  if (kind === "sqlserver") {
    if (password === "wrong" || password.includes("bad"))
      return {
        ...refused(
          "SQL Server refused the login; check the user and password, then test again",
        ),
        rejected: true,
      };
    if (s.database!.includes("noaccess"))
      return refused(
        `the login can't open database ${s.database}; check its name and that the user is mapped to it`,
      );
  }
  if (password === "wrong")
    return refused(
      "authentication failed; check the username, password and read permissions, then test again",
    );
  // Supabase's pooler knows a user only as <role>.<project-ref>: its
  // "Tenant or user not found" has none of the words connectFailure reads as
  // a refused login.
  const host = s.host!.toLowerCase();
  if (host.endsWith(".pooler.supabase.com") && !s.user!.includes("."))
    return refused(
      "could not connect; check the host, port and connection settings, then test again",
    );
  // Supabase and RDS (not RDS Proxy) sign with CAs of their own, which
  // verify only once pasted.
  const ownCa =
    /\.supabase\.(co|com)$/.test(host) ||
    (/\.rds\.amazonaws\.com$/.test(host) && !/\.proxy-/.test(host));
  if ((host.includes("selfsigned") || (ownCa && !s.ca)) && !s.disableTls)
    return refused(
      "TLS verification failed; check the CA certificate and server name, then test again",
    );
  // Only the default schema holds tables, and a schema without one is refused
  // (connector/postgres.go, sqlserver.go): never read as an empty source.
  if (s.schema !== DATABASE_DEFAULTS[kind][1])
    return refused(
      kind === "sqlserver"
        ? `schema ${s.schema} has no table the user may SELECT from; check its name and grant the user SELECT on it (GRANT SELECT ON SCHEMA::[${s.schema}] TO [${s.user}]), then test again`
        : `schema ${/^[a-z_][a-z0-9_]*$/.test(s.schema!) ? s.schema : `"${s.schema}"`} has no tables; check the schema's name, then test again`,
    );
  const listed = databaseTables(s)
    .map((t) => dbTable(t, kind))
    .sort((a, b) => a.name.localeCompare(b.name));
  // A SQL Server database whose name contains "partial" lets the login see
  // orders but not SELECT from it.
  const partial = kind === "sqlserver" && s.database!.includes("partial"),
    all = partial ? listed.filter((t) => t.name !== "orders") : listed;
  const missing = (s.tables || []).find((t) => !all.some((x) => x.name === t));
  if (missing)
    return invalid(
      `table "${missing}" is not in this database, or the user cannot read it`,
    );
  return partial
    ? {
        tables: all,
        unavailable: ["orders: the user may not SELECT from it"],
      }
    : { tables: all };
}

// Snowflake's words (connector/snowflake.go): a key containing "bad" is a
// key pair it rejects, a database whose name contains "noaccess" one the role
// can't use, a schema other than SALES holds no table the role can read, and
// a test warns of the tables read in full on every sync.
function discoverSnowflake(
  s: SnowflakeConnectorConfig,
  key: string,
): ConnectorDiscovery | SourceError {
  if (key.includes("bad"))
    return {
      ...refused(
        "Snowflake rejected the key pair; check the account identifier, the user, and that the user's RSA_PUBLIC_KEY matches this private key",
      ),
      rejected: true,
    };
  if (s.database!.toLowerCase().includes("noaccess"))
    return refused(
      `Snowflake: SQL compilation error: Database '${s.database}' does not exist or not authorized; grant the role USAGE on the database and schemas and SELECT on the tables`,
    );
  const schemas = s.schemas?.length ? s.schemas : ["SALES"],
    tables = schemas.includes("SALES")
      ? snowflakeShop.map((t) => dbTable(t, "snowflake"))
      : [];
  const missing = (s.tables || []).find(
    (t) => !tables.some((x) => x.name === t),
  );
  if (missing)
    return invalid(
      `table "${missing}" is not in this database, or the user cannot read it`,
    );
  const full = tables.filter(
    (t) =>
      (!s.tables?.length || s.tables.includes(t.name)) &&
      !s.cursorColumns?.[t.name],
  ).length;
  const unavailable = schemas
    .filter((schema) => schema !== "SALES")
    .map(
      (schema) =>
        `${schema}: no table the role can read; grant it USAGE on the schema and SELECT on its tables`,
    );
  return {
    tables,
    ...(unavailable.length ? { unavailable } : {}),
    ...(full
      ? {
          warnings: [
            `${full} tables have no cursor column, so every sync reads them in full on the warehouse, at most every 6h0m0s: give the large ones a cursor column (a timestamp the application sets on every write) to read only their changes`,
          ],
        }
      : {}),
  };
}

// ---------------------------------------------------------------- Oracle

/**
 * A name as Oracle stores it (connector/oracle.go's oracleName): one in
 * double quotes as it is, one SQL reads unquoted in upper case, any other as
 * typed.
 */
const oracleName = (name: string) =>
  name.length >= 2 && name.startsWith('"') && name.endsWith('"')
    ? name.slice(1, -1)
    : /^[A-Za-z][A-Za-z0-9_$#]*$/.test(name)
      ? name.toUpperCase()
      : name;
/** SCHEMA.TABLE with both parts folded; a name without its dot as it is. */
const oracleTable = (table: string) => {
  const dot = table.indexOf(".");
  return dot < 0
    ? table
    : oracleName(table.slice(0, dot)) + "." + oracleName(table.slice(dot + 1));
};

/** connector/oracle.go's Prepare, its checks and words. */
function prepareOracle(
  raw: OracleConnectorConfig,
  password: string,
): OracleConnectorConfig | SourceError {
  const text = (v: unknown) => String(v || "").trim(),
    host = text(raw.host),
    serviceName = text(raw.serviceName),
    user = text(raw.user),
    folded = (names: string[] | undefined, fold: (n: string) => string) => [
      ...new Set((names || []).map((n) => fold(text(n))).filter(Boolean)),
    ];
  const ip = /^[\d.]+$|:/.test(host) && /^[\d.]+$|^[\da-f:]+$/i.test(host);
  if (!ip && !/^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$/.test(host))
    return invalid(
      /^[^:\s]+:\d+$/.test(host)
        ? "enter the host alone; its port has a field of its own"
        : "enter the database server's host name or IP address",
    );
  if (!serviceName)
    return invalid("enter the database's service name, such as FREEPDB1");
  if (!/^[A-Za-z0-9_$#][A-Za-z0-9_$#.-]*$/.test(serviceName))
    return invalid(
      "enter the service name alone (letters, digits and . _ - $ #), not a connect descriptor or EZConnect string",
    );
  if (!user) return invalid("enter the database user");
  if (user.replace(/"/g, "").toUpperCase() === "SYS")
    return invalid(
      "sign in as a user made for Helix, not SYS: the connection guide's user can only read",
    );
  if (!password) return invalid("enter the database password");
  const port = raw.port || 1521;
  if (port < 1 || port > 65535)
    return invalid("the database port must be between 1 and 65535");
  const tls = !raw.disableTls,
    ca = tls ? raw.ca || "" : "",
    serverCertDn = tls ? text(raw.serverCertDn) : "";
  if (ca && !ca.includes("-----BEGIN CERTIFICATE-----"))
    return invalid("the CA certificate is not a PEM certificate");
  if (
    serverCertDn &&
    serverCertDn.split(/[,;]/).some((part) => !/^\s*\w+\s*=\s*\S/.test(part))
  )
    return invalid(
      "the server certificate DN must read as CN=…,O=…: each part is TYPE=value",
    );
  const schemas = folded(raw.schemas, oracleName),
    tables = folded(raw.tables, oracleTable);
  for (const t of tables) {
    const [schema, name] = [t.split(".")[0], t.slice(t.indexOf(".") + 1)];
    if (!t.includes(".") || !schema || !name)
      return invalid(`name table ${t} as SCHEMA.TABLE`);
    if (schemas.length && !schemas.includes(schema))
      return invalid(`table ${t} is in schema ${schema}, which is not chosen`);
  }
  const cursorColumns: Record<string, string> = {};
  for (const [rawTable, rawColumn] of Object.entries(raw.cursorColumns || {})) {
    const table = oracleTable(text(rawTable)),
      column = oracleName(text(rawColumn));
    if (!table || !column) continue;
    if (!table.includes("."))
      return invalid(
        `name cursor column ${column}'s table ${table} as SCHEMA.TABLE`,
      );
    if (tables.length && !tables.includes(table))
      return invalid(
        `cursor column ${column} names table ${table}, which is not chosen`,
      );
    cursorColumns[table] = column;
  }
  return {
    host,
    port,
    serviceName,
    user,
    ...(schemas.length ? { schemas } : {}),
    ...(tables.length ? { tables } : {}),
    ...(tls ? {} : { disableTls: true }),
    ...(ca ? { ca } : {}),
    ...(serverCertDn ? { serverCertDn } : {}),
    ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
  };
}

// Oracle's words (connector/oracle.go): a password containing "bad" (or
// "wrong") is the credential refused (ORA-01017), a user containing
// "locked" a locked account (ORA-28000, the credential too), a service
// containing "nosuch" one the listener doesn't know (ORA-12514), a host
// containing "selfsigned" has a certificate that names no host, so TCPS
// verifies it only by its DN, a schema other than SALES holds no table the
// user can read, and a cursor column no index starts with is warned of.
function discoverOracle(
  s: OracleConnectorConfig,
  password: string,
): ConnectorDiscovery | SourceError {
  if (PRIVATE_HOST.test(s.host!))
    return invalid(
      "that host is not on the public internet; Helix can only reach public database hosts",
    );
  if (s.host!.endsWith(".invalid"))
    return refused(
      "could not connect; check the host, port and connection settings, then test again",
    );
  if (s.serviceName!.toLowerCase().includes("nosuch"))
    return refused(
      `the listener doesn't know service ${s.serviceName} (ORA-12514); check the service name (lsnrctl services lists them, an Autonomous Database's are under Database connection), then test again`,
    );
  if (s.host!.includes("selfsigned") && !s.disableTls && !s.serverCertDn)
    return refused(
      `TLS verification failed: the server's certificate isn't for host ${s.host}; enter the host name it names, or, for one that names no host (as orapki makes them), its DN as Server certificate DN`,
    );
  if (password === "wrong" || password.includes("bad"))
    return {
      ...refused(
        "Oracle refused the user name or password (ORA-01017); check them, then test again",
      ),
      rejected: true,
    };
  if (s.user!.toLowerCase().includes("locked"))
    return {
      ...refused(
        `the account ${s.user} is locked (ORA-28000); unlock it with ALTER USER ${s.user} ACCOUNT UNLOCK, then test again`,
      ),
      rejected: true,
    };
  const schemas = s.schemas?.length ? s.schemas : ["SALES"],
    tables = schemas.includes("SALES")
      ? snowflakeShop.map((t) => dbTable(t, "oracle"))
      : [];
  if (!tables.length)
    return refused(
      `${s.user} can read no table Helix syncs; check the schemas' names, and grant the user SELECT on their tables, then test again`,
    );
  for (const [table, column] of Object.entries(s.cursorColumns || {})) {
    const t = tables.find((x) => x.name === table),
      type = t?.columns?.find((c) => c.name === column)?.type;
    if (!t)
      return invalid(
        `cursor column ${column} names table ${table}, which is not in the schemas read`,
      );
    if (!type)
      return invalid(
        `table ${table} has no column ${column} to use as its cursor`,
      );
    if (!/^(DATE|TIMESTAMP|NUMBER|FLOAT)/.test(type))
      return invalid(
        `cursor column ${column} of table ${table} is ${type}; choose a DATE, TIMESTAMP or NUMBER column`,
      );
  }
  const missing = (s.tables || []).find(
    (t) => !tables.some((x) => x.name === t),
  );
  if (missing)
    return invalid(
      `table "${missing}" is not in this database, or the user cannot read it`,
    );
  const unavailable = schemas
    .filter((schema) => schema !== "SALES")
    .map(
      (schema) =>
        `${schema}: no table the user can read; check the schema's name, and grant the user SELECT on its tables`,
    );
  // Only the primary keys are indexed.
  const warnings = Object.entries(s.cursorColumns || {})
    .filter(
      ([table, column]) =>
        tables.find((t) => t.name === table)?.primaryKey?.[0] !== column,
    )
    .map(([table, column]) => {
      const [schema, name] = table.split(".");
      return `no index starts with cursor column ${table}.${column}, so every change read scans the whole table: CREATE INDEX "${name}_${column}_HELIX" ON "${schema}"."${name}" ("${column}")`;
    });
  return {
    tables,
    ...(unavailable.length ? { unavailable } : {}),
    ...(warnings.length ? { warnings } : {}),
  };
}

// ---------------------------------------------------------------- Redshift

const REDSHIFT_CLUSTER =
  /^([a-z][a-z0-9-]{0,62})\.[a-z0-9]+\.([a-z]{2}(?:-[a-z]+)+-\d{1,2})\.redshift\.amazonaws\.com$/;
const REDSHIFT_WORKGROUP =
  /^([a-z0-9-]{3,64})\.(\d{12})\.([a-z]{2}(?:-[a-z]+)+-\d{1,2})\.redshift-serverless\.amazonaws\.com$/;
// A name as Redshift stores it: quoted, as typed; read unquoted, in lower case.
const redshiftName = (name: string) =>
  /^".*"$/.test(name) && name.length >= 2
    ? name.slice(1, -1).replaceAll('""', '"')
    : /^[A-Za-z_][A-Za-z0-9_$]*$/.test(name)
      ? name.toLowerCase()
      : name;

// connector/redshift.go's Prepare: a pasted endpoint gives its port and
// database, names fold as Redshift folds them, and exactly one of a
// password and a role, a role only for Amazon's own endpoints.
function prepareRedshift(
  raw: Record<string, any>,
  workspaceId: string,
): Source | SourceError {
  let rest = String(raw.host || "").trim();
  if (rest.includes("://")) rest = rest.slice(rest.indexOf("://") + 3);
  rest = rest.split("?")[0]!;
  const [hostPort = "", ...db] = rest.split("/"),
    pastedDatabase = db.join("/").replace(/\/+$/, "").trim(),
    [hostPart = "", portPart] = hostPort.split(":");
  if (portPart !== undefined && !/^\d+$/.test(portPart))
    return invalid("the endpoint's port must be a number, like 5439");
  const host = hostPart.trim().toLowerCase(),
    pastedPort = portPart ? Number(portPart) : 0,
    given = Number(raw.port) || 0,
    typedDatabase = String(raw.database || "").trim();
  if (!host || /[\s/]/.test(host))
    return invalid(
      "enter the endpoint, like examplecluster.abc123xyz789.us-west-2.redshift.amazonaws.com",
    );
  if (pastedPort && given && pastedPort !== given)
    return invalid(
      `the endpoint names port ${pastedPort} but the port is ${given}; keep one`,
    );
  if (pastedDatabase && typedDatabase && pastedDatabase !== typedDatabase)
    return invalid(
      `the endpoint names database ${pastedDatabase} but the database is ${typedDatabase}; keep one`,
    );
  const port = given || pastedPort || 5439,
    database = typedDatabase || pastedDatabase;
  if (port < 1 || port > 65535)
    return invalid("the port must be between 1 and 65535");
  if (!database) return invalid("enter the database name, like dev");
  const schema = redshiftName(String(raw.schema || "").trim()) || "public";
  if (!raw.password === !raw.role)
    return invalid("choose a database user with a password, or an IAM role");
  const tables = [
    ...new Set(
      ((raw.tables || []) as unknown[])
        .map((t) => redshiftName(String(t).trim()))
        .filter(Boolean),
    ),
  ];
  const cursorColumns: Record<string, string> = {};
  for (const [table, column] of Object.entries(raw.cursorColumns || {})) {
    const [t, col] = [
      redshiftName(table.trim()),
      redshiftName(String(column).trim()),
    ];
    if (!t || !col) continue;
    if (tables.length && !tables.includes(t))
      return invalid(
        `cursor column ${col} names table ${t}, which is not chosen`,
      );
    cursorColumns[t] = col;
  }
  const base = {
    host,
    port,
    database,
    schema,
    ...(tables.length ? { tables } : {}),
    ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
  };
  if (raw.password) {
    const user = String(raw.password.user || "").trim(),
      password = String(raw.password.password || "");
    if (!user) return invalid("enter the database user");
    if (!password) return invalid("enter the database user's password");
    return {
      kind: "redshift",
      settings: { redshift: { ...base, password: { user } } },
      secret: password,
      workspaceId,
    };
  }
  const roleArn = String(raw.role.roleArn || "").trim(),
    account = ROLE_ARN.exec(roleArn)?.[1],
    region = (REDSHIFT_CLUSTER.exec(host)?.[2] ||
      REDSHIFT_WORKGROUP.exec(host)?.[3]) as string | undefined;
  if (!account || account === S3_ACCOUNT)
    return invalid(
      "enter the role ARN from your AWS account, like arn:aws:iam::123456789012:role/helix-foundry",
    );
  if (!region)
    return invalid(
      "an IAM role needs the cluster's or workgroup's own endpoint, ending .redshift.amazonaws.com or .redshift-serverless.amazonaws.com, which names it and its region; a custom domain signs in with a password",
    );
  if (/^(cn-|us-gov-|us-iso)/.test(region))
    return invalid(
      `IAM role sign-in isn't available in ${region}; sign in with a password`,
    );
  if (!s3Setup(workspaceId))
    return invalid(
      "IAM role sign-in is not available here; sign in with a database user and password",
    );
  return {
    kind: "redshift",
    settings: { redshift: { ...base, role: { roleArn } } },
    secret: "",
    workspaceId,
  };
}

// connector/redshift.go's Discover, in its words.
function discoverRedshift(
  src: Source,
  s: RedshiftConnectorConfig,
): ConnectorDiscovery | SourceError {
  if (PRIVATE_HOST.test(s.host!))
    return invalid(
      "that host is not on the public internet; Helix can only reach a publicly accessible cluster or workgroup",
    );
  const user =
    "role" in s
      ? `"IAMR:${(s.role.roleArn || "").split("/").at(-1)}"`
      : `"${s.password.user}"`;
  if ("role" in s) {
    const setup = s3Setup(src.workspaceId),
      arn = s.role.roleArn || "",
      cluster = REDSHIFT_CLUSTER.exec(s.host!),
      workgroup = REDSHIFT_WORKGROUP.exec(s.host!),
      account = ROLE_ARN.exec(arn)?.[1] || "*";
    if (!setup)
      return invalid(
        "IAM role sign-in is not available here; sign in with a database user and password",
      );
    if (arn.includes("untrusted"))
      return {
        ...refused(
          `Helix could not assume the role; check its trust policy names ${setup.principalArn} and requires external ID ${setup.externalId}`,
        ),
        rejected: true,
      };
    if (arn.includes("open"))
      return invalid(
        `your role's trust policy must require external ID ${setup.externalId}; Helix won't use a role that doesn't`,
      );
    if (arn.includes("nocreds"))
      return {
        ...refused(
          cluster
            ? `the role may not get database credentials; allow redshift:GetClusterCredentialsWithIAM on arn:aws:redshift:${cluster[2]}:${account}:dbname:${cluster[1]}/${s.database}`
            : `the role may not get database credentials; allow redshift-serverless:GetCredentials on arn:aws:redshift-serverless:${workgroup?.[3]}:${workgroup?.[2]}:workgroup/*`,
        ),
        rejected: true,
      };
  }
  if (s.host!.includes("closed"))
    return refused(
      `could not connect to ${s.host}:${s.port}; check the endpoint and port, that the cluster or workgroup is publicly accessible, and that its security group allows Helix's address`,
    );
  if (src.secret.includes("bad") || src.secret === "wrong")
    return {
      ...refused(
        "Redshift refused the sign-in; check the user and password, then test again",
      ),
      rejected: true,
    };
  if (s.database!.includes("missing"))
    return refused(
      `database ${s.database} does not exist on this cluster or workgroup; check its name`,
    );
  if (s.schema !== "public")
    return refused(
      `schema ${s.schema} has no tables ${user} can see; check the schema's name, then GRANT USAGE ON SCHEMA "${s.schema}" TO ${user}`,
    );
  const tables = shop
    .map((t) => dbTable(t, "redshift"))
    .sort((a, b) => a.name.localeCompare(b.name));
  const missing = (s.tables || []).find(
    (t) => !tables.some((x) => x.name === t),
  );
  if (missing)
    return invalid(
      `table "${missing}" is not in this database, or the user cannot read it`,
    );
  for (const [table, column] of Object.entries(s.cursorColumns || {})) {
    const t = tables.find((x) => x.name === table);
    const typ = t?.columns?.find((c) => c.name === column)?.type;
    if (!t)
      return invalid(
        `cursor column ${column} names table ${table}, which is not in this schema or the user can't read`,
      );
    if (!typ)
      return invalid(
        `table ${table} has no column ${column} to use as its cursor`,
      );
    if (
      ![
        "timestamp without time zone",
        "timestamp with time zone",
        "date",
        "smallint",
        "integer",
        "bigint",
      ].includes(typ)
    )
      return invalid(
        `cursor column ${column} of table ${table} is ${typ}; choose a timestamp, date or integer column`,
      );
  }
  return { tables };
}

// Databricks' words (connector/databricks.go): a secret containing "bad"
// is one Databricks rejects, a warehouse ID containing "nouse" one the
// principal hasn't Can use on, a catalog containing "noaccess" one it hasn't
// USE CATALOG on; the shop's tables are in the first catalog's sales schema,
// another catalog or schema holds no table the principal can read, a catalog
// containing "metrics" has metric views too, and a test warns of the tables
// read in full on every sync.
function discoverDatabricks(
  s: DatabricksConnectorConfig,
  secret: string,
): ConnectorDiscovery | SourceError {
  const oauth = "oauth" in s;
  if (secret.includes("bad"))
    return {
      ...refused(
        oauth
          ? "Databricks rejected the client ID or OAuth secret; check both, and that the service principal is added to this workspace"
          : "Databricks rejected the personal access token; it may have expired or been revoked: generate a new one",
      ),
      rejected: true,
    };
  if (s.warehouseId!.toLowerCase().includes("nouse"))
    return refused(
      "Databricks refused the warehouse (You do not have permission to use the SQL warehouse); give the principal Can use on it (SQL Warehouses › the warehouse › Permissions)",
    );
  const catalogs = s.catalogs || [],
    denied = catalogs.find((c) => c.includes("noaccess"));
  if (denied)
    return refused(
      `Databricks: [INSUFFICIENT_PERMISSIONS] Insufficient privileges: User does not have USE CATALOG on Catalog '${denied}'; grant the principal USE CATALOG on the catalog, USE SCHEMA on its schemas and SELECT on the tables`,
    );
  const first = catalogs[0]!,
    schemasOf = (catalog: string) =>
      (s.schemas || []).filter((x) => x.startsWith(catalog + "."));
  const shopRead =
      !schemasOf(first).length || schemasOf(first).includes(`${first}.sales`),
    tables = shopRead
      ? databricksShop(first).map((t) => dbTable(t, "databricks"))
      : [];
  const missing = (s.tables || []).find(
    (t) => !tables.some((x) => x.name === t),
  );
  if (missing)
    return invalid(
      `table "${missing}" is not in this database, or the user cannot read it`,
    );
  const full = tables.filter(
    (t) =>
      !databricksMetricTable(t.name) &&
      (!s.tables?.length || s.tables.includes(t.name)) &&
      !s.cursorColumns?.[t.name],
  ).length;
  const unavailable = [
    ...(s.schemas || [])
      .filter((schema) => schema !== `${first}.sales`)
      .map(
        (schema) =>
          `${schema}: no table the principal can read; grant it USE SCHEMA on the schema and SELECT on its tables`,
      ),
    ...catalogs
      .slice(1)
      .filter((c) => !schemasOf(c).length)
      .map(
        (c) =>
          `${c}: no table the principal can read; grant it USE CATALOG, USE SCHEMA and SELECT`,
      ),
  ];
  return {
    tables,
    ...(unavailable.length ? { unavailable } : {}),
    ...(full
      ? {
          warnings: [
            `${full} tables have no cursor column, so every sync reads them in full on the warehouse, at most every 6h0m0s: give the large ones a cursor column (a timestamp the application sets on every write) to read only their changes`,
          ],
        }
      : {}),
  };
}

// As connector/databricks.go's Prepare: the workspace may be pasted as its
// URL (under a Databricks domain, not the account console), the warehouse
// as its HTTP path; names fold to lower case, and with one catalog a schema
// or table may leave it out.
const DATABRICKS_DOMAINS = [
  ".cloud.databricks.com",
  ".cloud.databricks.us",
  ".gcp.databricks.com",
  ".azuredatabricks.net",
  ".databricks.azure.us",
  ".databricks.azure.cn",
];
function prepareDatabricks(
  raw: Record<string, any>,
  workspaceId: string,
): Source | SourceError {
  const text = (v: unknown) => String(v || "").trim(),
    typed = text(raw.workspaceUrl).toLowerCase(),
    host = typed
      .replace(/^https?:\/\//, "")
      .split(/[/?#:]/)[0]!
      .replace(/\.$/, "");
  if (!host)
    return invalid(
      "enter the workspace URL, such as https://dbc-a1b2c3d4-e5f6.cloud.databricks.com",
    );
  if (
    !/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/.test(
      host,
    ) ||
    !DATABRICKS_DOMAINS.some((d) => host.endsWith(d))
  )
    return invalid(
      `${host} is no Databricks workspace URL: copy it from your browser's address bar in the workspace, such as https://dbc-a1b2c3d4-e5f6.cloud.databricks.com or https://adb-1234567890123456.7.azuredatabricks.net`,
    );
  if (host.startsWith("accounts."))
    return invalid(
      `${host} is the account console; enter the URL of the workspace whose SQL warehouse runs the reads`,
    );
  let warehouse = text(raw.warehouseId);
  const at = warehouse.lastIndexOf("/warehouses/");
  if (at >= 0)
    warehouse = warehouse.slice(at + "/warehouses/".length).replace(/\/+$/, "");
  if (!/^[A-Za-z0-9]{6,64}$/.test(warehouse))
    return invalid(
      "enter the SQL warehouse's ID, the end of its HTTP path (SQL Warehouses › the warehouse › Connection details)",
    );
  const oauth = raw.oauth as { clientId?: string; clientSecret?: string },
    token = raw.token as { token?: string };
  if (!oauth === !token)
    return invalid("choose how Helix signs in to Databricks: oauth or token");
  const clientId = text(oauth?.clientId).toLowerCase(),
    secret = text(oauth ? oauth.clientSecret : token.token);
  if (
    oauth &&
    !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(
      clientId,
    )
  )
    return invalid(
      "enter the service principal's client ID, a UUID (Settings › Identity and access › Service principals)",
    );
  if (!secret)
    return invalid(
      oauth
        ? "paste the service principal's OAuth secret"
        : "paste the personal access token",
    );
  if (secret.length < 16 || /\s/.test(secret))
    return invalid(
      "the secret doesn't look like a Databricks OAuth secret or token; copy it again",
    );
  const names = (v: unknown) => [
    ...new Set(
      ((v as string[]) || [])
        .map((n) => text(n).replace(/`/g, "").toLowerCase())
        .filter(Boolean),
    ),
  ];
  const catalogs = names(raw.catalogs);
  if (!catalogs.length) return invalid("enter at least one catalog to read");
  if (catalogs.length > 10)
    return invalid("a connection reads at most 10 catalogs");
  if (catalogs.includes("hive_metastore"))
    return invalid(
      "hive_metastore has no information_schema to read; upgrade its tables to Unity Catalog, or choose a Unity Catalog catalog",
    );
  const within = (list: string[], parts: number) =>
    list.map((n) =>
      catalogs.length === 1 && n.split(".").length === parts - 1
        ? `${catalogs[0]}.${n}`
        : n,
    );
  const schemas = within(names(raw.schemas), 2);
  for (const schema of schemas) {
    const parts = schema.split(".");
    if (parts.length !== 2 || parts.some((p) => !p))
      return invalid(`name ${schema} as CATALOG.SCHEMA`);
    if (!catalogs.includes(parts[0]!))
      return invalid(
        `schema ${schema} is in catalog ${parts[0]}, which is not chosen`,
      );
  }
  const covers = (table: string) => {
    const [catalog, schema] = table.split(".");
    if (!catalogs.includes(catalog!))
      return `table ${table} is in catalog ${catalog}, which is not chosen`;
    if (
      schemas.some((x) => x.startsWith(catalog + ".")) &&
      !schemas.includes(`${catalog}.${schema}`)
    )
      return `table ${table} is in schema ${catalog}.${schema}, which is not chosen`;
  };
  const chosen = names(raw.tables),
    named = within(
      chosen.filter((t) => !databricksMetricTable(t)),
      3,
    );
  for (const t of named) {
    if (t.split(".").length !== 3 || t.split(".").some((p) => !p))
      return invalid(`name ${t} as CATALOG.SCHEMA.TABLE`);
    const outside = covers(t);
    if (outside) return invalid(outside);
  }
  const tables = [...named, ...chosen.filter(databricksMetricTable).sort()];
  const cursorColumns: Record<string, string> = {};
  for (const [typedTable, column] of Object.entries(
    (raw.cursorColumns || {}) as Record<string, string>,
  )) {
    const [table] = within(names([typedTable]), 3),
      col = text(column).replace(/^`|`$/g, "");
    if (!table || !col) continue;
    if (table.split(".").length !== 3)
      return invalid(`name ${table} as CATALOG.SCHEMA.TABLE`);
    if (tables.length && !tables.includes(table))
      return invalid(
        `cursor column ${col} names table ${table}, which is not chosen`,
      );
    const outside = covers(table);
    if (outside) return invalid(outside);
    cursorColumns[table] = col;
  }
  return {
    kind: "databricks",
    settings: {
      databricks: {
        workspaceUrl: "https://" + host,
        warehouseId: warehouse,
        catalogs,
        ...(schemas.length ? { schemas } : {}),
        ...(tables.length ? { tables } : {}),
        ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
        ...(oauth ? { oauth: { clientId } } : { token: {} }),
      },
    },
    secret,
    workspaceId,
  };
}

// SAP HANA's words (connector/sap_hana.go): a password containing "bad" or
// "wrong" is a login it refuses (the credential itself), a user containing
// "fresh" one whose password must change first (rejected too), an SAP HANA Cloud
// host containing "closed" an instance whose allowed connections leave
// Helix out, a host containing "selfsigned" a certificate that doesn't
// verify, and a schema other than SALES holds no table the user can read
// (with none, the test fails).
// A cursor column is checked as Discover checks it.
function discoverSapHana(
  s: SapHanaConnectorConfig,
  password: string,
): ConnectorDiscovery | SourceError {
  const host = s.host!;
  if (PRIVATE_HOST.test(host))
    return invalid(
      "that host is not on the public internet; Helix can only reach public database hosts",
    );
  if (host.includes("selfsigned") && !s.disableTls)
    return refused(
      "TLS verification failed; check the CA certificate and server name, then test again",
    );
  if (/\.hanacloud\.ondemand\.com$/i.test(host) && host.includes("closed"))
    return refused(
      "could not connect to the SAP HANA Cloud instance; check that it is running and that its allowed connections include Helix's outbound address (SAP HANA Cloud Central › the instance › Manage Configuration › Connections), then test again",
    );
  if (host.endsWith(".invalid"))
    return refused(
      "could not connect; check the host and the tenant database's SQL port, and that the server is running and reachable, then test again",
    );
  if (password.includes("bad") || password.includes("wrong"))
    return {
      ...refused(
        "SAP HANA refused the login; check the user and password, then test again",
      ),
      rejected: true,
    };
  if (s.user!.toLowerCase().includes("fresh"))
    return {
      ...refused(
        "SAP HANA wants the user's password changed first (a new user's, or one past its lifetime); set a new one with ALTER USER … PASSWORD … NO FORCE_FIRST_PASSWORD_CHANGE and DISABLE PASSWORD LIFETIME, then enter it here",
      ),
      rejected: true,
    };
  const schemas = s.schemas || [],
    tables = (
      !schemas.length || schemas.includes("SALES")
        ? sapHanaShop.map((t) => dbTable(t, "sap_hana"))
        : []
    ).sort((a, b) => a.name.localeCompare(b.name));
  if (!tables.length)
    return refused(
      "the user can read no table in the schemas chosen; GRANT SELECT ON SCHEMA … TO the user, then test again",
    );
  for (const [table, column] of Object.entries(s.cursorColumns || {})) {
    const t = tables.find((x) => x.name === table),
      type = t?.columns?.find((c) => c.name === column)?.type;
    if (!t)
      return invalid(
        `cursor column ${column} names table ${table}, which is not in the schemas read`,
      );
    if (!type)
      return invalid(
        `table ${table} has no column ${column} to use as its cursor`,
      );
    if (
      ![
        "TIMESTAMP",
        "SECONDDATE",
        "DATE",
        "TINYINT",
        "SMALLINT",
        "INTEGER",
        "BIGINT",
        "NVARCHAR(8)",
        "VARCHAR(8)",
      ].includes(type) &&
      !/^DECIMAL\(\d+,\d+\)$/.test(type)
    )
      return invalid(
        `cursor column ${column} of table ${table} is ${type}; choose a TIMESTAMP, SECONDDATE, DATE, integer or DECIMAL column, or an NVARCHAR(8) date (YYYYMMDD)`,
      );
    if (!t.primaryKey?.length)
      return invalid(
        `table ${table} has no primary key, so its changes can't be followed: add one (ALTER TABLE … ADD PRIMARY KEY) or remove its cursor column`,
      );
  }
  const missing = (s.tables || []).find(
    (t) => !tables.some((x) => x.name === t),
  );
  if (missing)
    return invalid(
      `table "${missing}" is not in this database, or the user cannot read it`,
    );
  const unavailable = schemas
    .filter((schema) => schema !== "SALES")
    .map(
      (schema) =>
        `${schema}: no table the user can read; GRANT SELECT ON SCHEMA "${schema}" TO the user, or check the name's case`,
    );
  return { tables, ...(unavailable.length ? { unavailable } : {}) };
}

// The bytes a mock BigQuery table's columns hold: 128 a row, as the backend's
// dry run would say a full read scans.
const bigqueryBytes = (t: DbTable) => t.rows * 128;

/** connector.FormatBytes: binary units named KB, MB, GB and TB, one decimal at most. */
function formatBytes(n: number) {
  if (n < 1024) return `${n} bytes`;
  let value = n,
    unit = "";
  for (const u of ["KB", "MB", "GB", "TB"]) {
    if (value < 1024 && unit) break;
    value /= 1024;
    unit = u;
  }
  return `${value.toFixed(1).replace(/\.0$/, "")} ${unit}`;
}

// BigQuery's words (connector/bigquery.go): a key containing "bad" is one
// Google rejects (deleted or disabled); a key whose service account's email
// contains "nojobs" may not run queries in the project (no BigQuery Job
// User); every dataset it can see is sales, holding the Shop tables; a
// chosen dataset whose name contains "private" it may not read, and any
// other but sales isn't in the project. A test warns of the tables read in
// full on every sync, with what a full read scans, and of the cursor
// columns a change read can't prune by: no mock table is partitioned.
function discoverBigQuery(
  s: BigQueryConnectorConfig,
  key: string,
): ConnectorDiscovery | SourceError {
  if (key.includes("bad"))
    return {
      ...refused(
        "Google rejected this service account key: the key, or its service account, was deleted or disabled; create a new JSON key and paste it",
      ),
      rejected: true,
    };
  const project = s.project!;
  if (serviceAccount(key)?.client_email.includes("nojobs"))
    return refused(
      `the service account may not run queries in project ${project}: grant it BigQuery Job User (roles/bigquery.jobUser) on the project`,
    );
  const datasets = s.datasets?.length ? s.datasets : ["sales"],
    tables = datasets.includes("sales")
      ? bigqueryShop.map((t) => dbTable(t, "bigquery"))
      : [];
  const missing = (s.tables || []).find(
    (t) => !tables.some((x) => x.name === t),
  );
  if (missing)
    return invalid(
      `table "${missing}" is not in this database, or the user cannot read it`,
    );
  for (const [table, column] of Object.entries(s.cursorColumns || {})) {
    const t = bigqueryShop.find((x) => x.name === table);
    if (!t || !tables.length)
      return invalid(
        `cursor column ${column} names table ${table}, which is not in the datasets read`,
      );
    const col = t.columns.find(
      ([name]) => name.toLowerCase() === column.toLowerCase(),
    );
    if (!col)
      return invalid(
        `table ${table} has no column ${column} to use as its cursor`,
      );
    const typ = bigqueryType(col[1]);
    if (!["TIMESTAMP", "DATETIME", "DATE", "INT64"].includes(typ))
      return invalid(
        `cursor column ${column} of table ${table} is ${typ}; choose a TIMESTAMP, DATETIME, DATE or INT64 column`,
      );
    if (!t.primaryKey.length)
      return invalid(
        `table ${table} has no primary key, so its changes can't be followed: declare one (ALTER TABLE … ADD PRIMARY KEY (…) NOT ENFORCED) or remove its cursor column`,
      );
  }
  const unavailable = datasets
    .filter((d) => d !== "sales")
    .map((d) =>
      d.includes("private")
        ? `${d}: BigQuery: Access Denied: Dataset ${project}:${d}: Permission bigquery.tables.list denied on dataset ${project}:${d}; grant the service account BigQuery Data Viewer (roles/bigquery.dataViewer) on the dataset`
        : `${d}: BigQuery: Not found: Dataset ${project}:${d} was not found in location US; check the project ID and the dataset and table names, and that the service account may read them`,
    );
  const chosen = bigqueryShop.filter(
      (t) => tables.length && (!s.tables?.length || s.tables.includes(t.name)),
    ),
    full = chosen.filter((t) => !s.cursorColumns?.[t.name]),
    bytes = full.reduce((sum, t) => sum + bigqueryBytes(t), 0);
  const warnings = [
    ...(full.length
      ? [
          (full.length === 1
            ? "1 table has no cursor column, so every sync reads it in full, at most every 6h0m0s"
            : `${full.length} tables have no cursor column, so every sync reads them in full, at most every 6h0m0s`) +
            (bytes > 0
              ? `, and each full read scans about ${formatBytes(bytes)} in project ${project} (on-demand: $6.25 per TiB)`
              : "") +
            ": give the large ones a cursor column (a timestamp the application sets on every write) to read only their changes",
        ]
      : []),
    ...chosen
      .filter((t) => s.cursorColumns?.[t.name])
      .map(
        (t) =>
          `table ${t.name} isn't partitioned by its cursor column ${s.cursorColumns![t.name]}, so each change read scans the whole table's columns` +
          (bigqueryBytes(t) > 0
            ? ` (about ${formatBytes(bigqueryBytes(t))})`
            : "") +
          ": partition it by that column, so a change read scans only its recent partitions",
      ),
  ];
  return {
    tables,
    ...(unavailable.length ? { unavailable } : {}),
    ...(warnings.length ? { warnings } : {}),
  };
}

// ---------------------------------------------------------------- ClickHouse

// A PostgreSQL column type as ClickHouse's system.columns names it.
const clickhouseType = (pg: string, nullable?: true) => {
  const numeric = /^numeric\((\d+),(\d+)\)/.exec(pg),
    base = numeric
      ? `Decimal(${numeric[1]}, ${numeric[2]})`
      : {
          uuid: "UUID",
          integer: "Int32",
          bigint: "Int64",
          boolean: "Bool",
          date: "Date",
          "timestamp with time zone": "DateTime64(3, 'UTC')",
          "timestamp without time zone": "DateTime64(3)",
        }[pg] || "String";
  return nullable ? `Nullable(${base})` : base;
};

// The Shop database as ClickHouse holds it, in database shop: each table a
// ReplacingMergeTree ordered by its key (connector/clickhouse.go reads it
// with FINAL and keys it by its sorting key), without foreign keys, which
// ClickHouse has none of; and a materialized view with a TO table, which
// it doesn't read.
const clickhouseShop: DbTable[] = shop.map((t) => ({
  ...t,
  name: "shop." + t.name,
  foreignKeys: [],
}));
const CLICKHOUSE_UNREADABLE = [
  "shop.daily_orders: a materialized view whose rows are in its TO table, which Helix reads, or in an inner table this user can't see",
];

// ClickHouse's words (connector/clickhouse.go): a password containing "bad"
// or "wrong" is rejected (the credential itself), a user containing
// "locked" has readonly = 1, a host containing "idle" is a Cloud service
// still waking (retried), a database other than shop holds no table the
// user can see, and a cursor column off a table's key is warned of.
function discoverClickHouse(
  s: ClickHouseConnectorConfig,
  password: string,
): ConnectorDiscovery | SourceError {
  const host = s.host || "";
  if (PRIVATE_HOST.test(host))
    return invalid(
      "that host is not on the public internet; Helix can only reach public database hosts",
    );
  if (host.endsWith(".invalid"))
    return refused(
      "could not connect; check the host, port and connection settings, then test again",
    );
  if (host.includes("idle"))
    return refused(
      "ClickHouse is unavailable (HTTP 503); an idle ClickHouse Cloud service takes a minute to wake. Helix will retry",
    );
  if (host.includes("selfsigned") && !s.disableTls)
    return refused(
      "TLS verification failed; check the CA certificate and server name, then test again",
    );
  if (password.includes("bad") || password.includes("wrong"))
    return {
      ...refused(
        "ClickHouse rejected the user and password; check them, then test again",
      ),
      rejected: true,
    };
  if ((s.user || "").includes("locked"))
    return refused(
      "the ClickHouse user has readonly = 1, which refuses the output settings Helix sends; set it to 2 (ALTER USER … SETTINGS readonly = 2), then test again",
    );
  const databases = s.databases?.length ? s.databases : ["shop"],
    tables = databases.includes("shop")
      ? clickhouseShop.map((t) => ({
          ...dbTable(t, "postgres"),
          columns: t.columns.map(([name, pg, , nullable]) => ({
            name,
            type: clickhouseType(pg, nullable),
            ...(nullable ? { nullable } : {}),
          })),
        }))
      : [];
  for (const [table, key] of Object.entries(s.keyColumns || {})) {
    const t = tables.find((x) => x.name === table);
    if (!t)
      return invalid(
        `key columns name table ${table}, which is not in the databases read, or the user can't read it`,
      );
    const missing = (key.columns || []).find(
      (c) => !t.columns!.some((x) => x.name === c),
    );
    if (missing)
      return invalid(
        `table ${table} has no column ${missing} to use in its key`,
      );
    t.primaryKey = key.columns || [];
  }
  const warnings: string[] = [];
  for (const [table, column] of Object.entries(s.cursorColumns || {})) {
    const t = tables.find((x) => x.name === table),
      typ = t?.columns!.find((x) => x.name === column)?.type;
    if (!t)
      return invalid(
        `cursor column ${column} names table ${table}, which is not in the databases read, or the user can't read it`,
      );
    if (!typ)
      return invalid(
        `table ${table} has no column ${column} to use as its cursor`,
      );
    if (
      !/^(Nullable\()?(DateTime|DateTime64\(.*\)|Date|Date32|U?Int(8|16|32|64|128|256))\)?$/.test(
        typ,
      )
    )
      return invalid(
        `cursor column ${column} of table ${table} is ${typ}; choose a DateTime, DateTime64, Date or integer column`,
      );
    if (!t.primaryKey?.includes(column))
      warnings.push(
        `cursor column ${column} of table ${table} is in neither its sorting key nor its partition key, so each change read scans the whole table`,
      );
  }
  const missing = (s.tables || []).find(
    (t) => !tables.some((x) => x.name === t),
  );
  if (missing)
    return invalid(
      `table "${missing}" is not in this database, or the user cannot read it`,
    );
  const unavailable = [
    ...(databases.includes("shop") ? CLICKHOUSE_UNREADABLE : []),
    ...databases
      .filter((db) => db !== "shop")
      .map(
        (db) =>
          `${db}: no table the user can see; check its name and grant the user SELECT on it (GRANT SELECT ON \`${db}\`.* TO …)`,
      ),
  ];
  return {
    tables,
    ...(unavailable.length ? { unavailable } : {}),
    ...(warnings.length ? { warnings } : {}),
  };
}

// ---------------------------------------------------------------- MongoDB

// The Shop database as MongoDB holds it (connector/mongodb.go): collections
// keyed by _id, their columns a sample's top-level fields typed by
// MongoDB's $type names, orders' status widened to text, and a view the
// kind doesn't read.
type MongoCollection = {
  name: string;
  columns: ConnectorColumn[];
  rows: number;
  preview: Record<string, unknown>[];
};
const mongoShop: MongoCollection[] = [
  {
    name: "customers",
    columns: [
      { name: "_id", type: "objectId" },
      { name: "name", type: "string" },
      { name: "email", type: "string" },
      { name: "plan", type: "string" },
      { name: "address", type: "object", nullable: true },
      { name: "tags", type: "array", nullable: true },
      { name: "createdAt", type: "date" },
      { name: "updatedAt", type: "date" },
    ],
    rows: 412,
    preview: [
      {
        _id: "65f0c0ffee0000000000a001",
        name: "Globex",
        email: "billing@globex.example",
        plan: "pro",
        address: { city: "Springfield", country: "US" },
        tags: ["b2b"],
        createdAt: "2026-03-02T10:15:00.000Z",
        updatedAt: "2026-11-30T08:00:00.000Z",
      },
    ],
  },
  {
    name: "orders",
    columns: [
      { name: "_id", type: "objectId" },
      { name: "customerId", type: "objectId" },
      { name: "status", type: "string" },
      { name: "total", type: "decimal" },
      { name: "items", type: "array" },
      { name: "placedAt", type: "date" },
      { name: "updatedAt", type: "date" },
    ],
    rows: 9604,
    preview: [
      {
        _id: "65f0c0ffee0000000000b001",
        customerId: "65f0c0ffee0000000000a001",
        status: "paid",
        total: "1200.50",
        items: [{ sku: "W-1", quantity: 2 }],
        placedAt: "2026-11-28T14:02:11.000Z",
        updatedAt: "2026-11-28T14:05:00.000Z",
      },
    ],
  },
  {
    name: "events",
    columns: [
      { name: "_id", type: "objectId" },
      { name: "type", type: "string" },
      { name: "customerId", type: "objectId" },
      { name: "at", type: "date" },
      { name: "payload", type: "object", nullable: true },
    ],
    rows: 22417,
    preview: [
      {
        _id: "65f0c0ffee0000000000c001",
        type: "login",
        customerId: "65f0c0ffee0000000000a001",
        at: "2026-12-01T09:00:00.000Z",
        payload: { ip: "203.0.113.7" },
      },
    ],
  },
];

/**
 * A MongoDB connection string's parts as connector/mongodb.go reads them:
 * SRV or not, its user, password (from user:password@ before the last @
 * ahead of the options) and hosts, its database and options.
 */
export function mongoURI(text: string) {
  const m = /^(mongodb(?:\+srv)?):\/\/([^?]*?)(?:\?(.*))?$/i.exec(text.trim());
  if (!m) return undefined;
  const [, scheme, rest, query = ""] = m;
  const at = rest!.lastIndexOf("@"),
    userinfo =
      at >= 0 && !rest!.slice(0, at).split(":")[0]!.includes("/")
        ? rest!.slice(0, at)
        : "",
    hostPath = userinfo ? rest!.slice(at + 1) : rest!,
    [hosts = "", database = ""] = hostPath.split(/\/(.*)/s),
    colon = userinfo.indexOf(":");
  return {
    srv: scheme!.toLowerCase() === "mongodb+srv",
    user: decodeURIComponent(colon >= 0 ? userinfo.slice(0, colon) : userinfo),
    password: colon >= 0 ? decodeURIComponent(userinfo.slice(colon + 1)) : "",
    hosts: hosts
      .toLowerCase()
      .split(",")
      .filter(Boolean)
      .map((h) =>
        scheme!.toLowerCase() === "mongodb" && !/:\d+$/.test(h)
          ? h + ":27017"
          : h,
      ),
    database,
    options: new URLSearchParams(query),
  };
}

// The options Foundry keeps, and those it refuses with why.
const MONGO_KEPT = [
  "authSource",
  "authMechanism",
  "replicaSet",
  "tls",
  "directConnection",
  "loadBalanced",
  "srvServiceName",
  "readPreference",
  "readPreferenceTags",
];
const MONGO_REFUSED: Record<string, string> = {
  tlsinsecure:
    "Helix always verifies the server's certificate; paste its CA certificate instead of tlsInsecure",
  tlsallowinvalidcertificates:
    "Helix always verifies the server's certificate; paste its CA certificate instead of tlsAllowInvalidCertificates",
  tlscafile:
    "Helix can't read files; paste the CA certificate in the CA field instead of tlsCAFile",
};

// The read preference modes, as the driver spells them.
const MONGO_READ_MODES = [
  "primary",
  "primaryPreferred",
  "secondary",
  "secondaryPreferred",
  "nearest",
];

function prepareMongoDB(
  raw: MongoDBConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const u = mongoURI(raw.connectionString || "");
  if (!u)
    return invalid(
      "enter the connection string, starting mongodb:// or mongodb+srv://",
    );
  if (/^<[^<>]*password[^<>]*>$/.test(u.password))
    return invalid(
      `replace ${u.password} in the connection string with the user's password, or take it out and enter the password below`,
    );
  if (!u.hosts.length) return invalid("the connection string names no host");
  if (u.srv && (u.hosts.length > 1 || /:\d+$/.test(u.hosts[0]!)))
    return invalid(
      "a mongodb+srv:// host takes no port; its DNS records name them",
    );
  for (const [key, value] of u.options) {
    if (MONGO_REFUSED[key.toLowerCase()])
      return invalid(MONGO_REFUSED[key.toLowerCase()]!);
    if (
      key.toLowerCase() === "authmechanism" &&
      !["SCRAM-SHA-1", "SCRAM-SHA-256", "PLAIN"].includes(value.toUpperCase())
    )
      return invalid(
        `Helix signs in with a user and password (SCRAM, or PLAIN for LDAP); authMechanism ${value} isn't supported`,
      );
  }
  // The read preference is stored in its canonical spelling, each tag set
  // as trimmed name:value pairs; tags choose among secondaries.
  let mode: string | undefined;
  const tagSets: string[] = [];
  for (const [key, value] of u.options) {
    if (key.toLowerCase() === "readpreference") {
      mode = MONGO_READ_MODES.find(
        (m) => m.toLowerCase() === value.toLowerCase(),
      );
      if (!mode)
        return invalid(
          `the connection string's readPreference ${value} isn't primary, primaryPreferred, secondary, secondaryPreferred or nearest`,
        );
    }
    if (key.toLowerCase() !== "readpreferencetags") continue;
    const pairs = value === "" ? [] : value.split(",");
    for (const pair of pairs) {
      const at = pair.indexOf(":");
      if (at < 0 || !pair.slice(0, at).trim())
        return invalid(
          `the connection string's readPreferenceTags ${JSON.stringify(value)} is malformed; write name:value pairs joined by commas`,
        );
    }
    tagSets.push(
      pairs
        .map((p) => {
          const at = p.indexOf(":");
          return `${p.slice(0, at).trim()}:${p.slice(at + 1).trim()}`;
        })
        .join(","),
    );
  }
  if (tagSets.length && (!mode || mode === "primary"))
    return invalid(
      "readPreferenceTags choose among secondaries; add readPreference=secondaryPreferred (or another mode than primary)",
    );
  // The password field wins over the string's.
  const secret = raw.password || u.password;
  if (u.user && !secret) return invalid(`enter the password of user ${u.user}`);
  if (!u.user && secret)
    return invalid(
      "add the user to the connection string, as mongodb://user@host, or leave the password blank for a server without sign-in",
    );
  const list = (v?: string[]) => [
    ...new Set((v || []).map((x) => x.trim()).filter(Boolean)),
  ];
  let databases = list(raw.databases);
  if (!databases.length && u.database) databases = [u.database];
  const tables = list(raw.tables);
  for (const t of tables) {
    const [db, coll] = [t.split(".")[0]!, t.slice(t.indexOf(".") + 1)];
    if (!t.includes(".") || !coll)
      return invalid(`name collection ${t} as DATABASE.COLLECTION`);
    if (databases.length && !databases.includes(db))
      return invalid(
        `collection ${t} is in database ${db}, which is not chosen`,
      );
  }
  const cursorFields: Record<string, string> = {};
  for (const [table, field] of Object.entries(raw.cursorFields || {})) {
    const t = table.trim(),
      f = field.trim();
    if (!t || !f) continue;
    if (tables.length && !tables.includes(t))
      return invalid(
        `cursor field ${f} names collection ${t}, which is not chosen`,
      );
    if (/[.$]/.test(f))
      return invalid(`cursor field ${f} of ${t}: name a top-level field`);
    cursorFields[t] = f;
  }
  const sampleSize = raw.sampleSize || 1000;
  if (sampleSize < 100 || sampleSize > 10000)
    return invalid("the sample size must be between 100 and 10000 documents");
  const tls = u.options.get("tls") ?? u.options.get("ssl");
  const tlsOn = tls === "true" || (u.srv && tls !== "false");
  if (raw.ca?.trim() && !tlsOn)
    return invalid(
      "a CA certificate needs TLS; add tls=true to the connection string",
    );
  const mechanism = [...u.options].find(
    ([key]) => key.toLowerCase() === "authmechanism",
  )?.[1];
  if (mechanism?.toUpperCase() === "PLAIN" && !tlsOn)
    return invalid(
      "authMechanism=PLAIN sends the password in clear text; add tls=true to the connection string",
    );
  // Stored without the password, with only the options Foundry reads.
  // Each readPreferenceTags is one tag set, so every one is kept.
  const kept = new URLSearchParams(
    MONGO_KEPT.flatMap((k) => {
      const vs = [...u.options]
        .filter(([key]) => key.toLowerCase() === k.toLowerCase())
        .map(([, v]) => v);
      if (k === "readPreferenceTags")
        return tagSets.map((v) => [k, v] as [string, string]);
      if (k === "readPreference")
        return mode ? [[k, mode] as [string, string]] : [];
      return vs.slice(-1).map((v) => [k, v] as [string, string]);
    }),
  ).toString();
  const connectionString = `${u.srv ? "mongodb+srv" : "mongodb"}://${u.user ? encodeURIComponent(u.user) + "@" : ""}${u.hosts.join(",")}/${u.database}${kept ? "?" + kept : ""}`;
  return {
    kind: "mongodb",
    settings: {
      mongodb: {
        connectionString,
        ...(databases.length ? { databases } : {}),
        ...(tables.length ? { tables } : {}),
        ...(Object.keys(cursorFields).length ? { cursorFields } : {}),
        sampleSize,
        ...(raw.ca?.trim() ? { ca: raw.ca.trim() } : {}),
      },
    },
    secret,
    workspaceId,
  };
}

// MongoDB's words (connector/mongodb.go): a password containing "bad" is a
// sign-in it refuses, one containing "noread" may not read orders and events,
// a private host is refused, a host containing "standalone" is a server
// without change streams, a database other than shop holds nothing the user
// can read, and orders' status holds strings and numbers, read as text.
function discoverMongoDB(
  s: MongoDBConnectorConfig,
  secret: string,
): ConnectorDiscovery | SourceError {
  const u = mongoURI(s.connectionString || "")!;
  if (u.hosts.some((h) => PRIVATE_HOST.test(h)))
    return invalid(
      "a host of this deployment is not on the public internet; Helix can only reach public hosts (Atlas: use the public connection string, not a private endpoint's)",
    );
  if (secret.includes("bad"))
    return {
      ...refused(
        "MongoDB refused the sign-in; check the user, the password and the authSource (the database the user was made in, usually admin), then test again",
      ),
      rejected: true,
    };
  const databases = s.databases?.length ? [...s.databases].sort() : ["shop"],
    noread = secret.includes("noread"),
    unavailable: string[] = [];
  const tables: ConnectorTable[] = [];
  for (const db of databases) {
    if (db !== "shop") {
      unavailable.push(
        `${db}: no collection the user can read; check the database's name and that the user has the read role on it`,
      );
      continue;
    }
    for (const c of mongoShop) {
      const name = `shop.${c.name}`;
      if (s.tables?.length && !s.tables.includes(name)) continue;
      if (noread && c.name !== "customers") {
        unavailable.push(
          `${name}: the user may not read it; grant it the read role on shop`,
        );
        continue;
      }
      tables.push({
        name,
        columns: c.columns,
        primaryKey: ["_id"],
        estimatedRows: String(c.rows),
        preview: c.preview.map((r) => JSON.stringify(r)),
      });
    }
    if (!s.tables?.length || s.tables.includes("shop.big_customers"))
      unavailable.push(
        "shop.big_customers: a view; Helix reads collections, so choose the ones it is built on",
      );
  }
  for (const t of s.tables || [])
    if (
      !tables.some((x) => x.name === t) &&
      !unavailable.some((x) => x.startsWith(t + ":"))
    )
      return invalid(
        `collection "${t}" is not in this deployment, or the user cannot read it`,
      );
  for (const [t, f] of Object.entries(s.cursorFields || {})) {
    const table = tables.find((x) => x.name === t);
    if (!table) {
      if (unavailable.some((x) => x.startsWith(t + ":"))) continue;
      return invalid(
        `cursor field ${f} names collection ${t}, which is not in this deployment`,
      );
    }
    const type = table.columns?.find((c) => c.name === f)?.type;
    if (!type)
      return invalid(
        `collection ${t} has no field ${f} in its sample to use as its cursor`,
      );
    if (!["date", "timestamp", "int", "long"].includes(type))
      return invalid(
        `cursor field ${f} of ${t} holds ${type}; choose a field holding dates, timestamps or integers`,
      );
  }
  const standalone = u.hosts.some((h) => h.includes("standalone")),
    warnings: string[] = [];
  if (tables.some((t) => t.name === "shop.orders"))
    warnings.push(
      `in the ${s.sampleSize || 1000} documents sampled per collection, shop.orders.status holds string, int; such a field is read as text`,
    );
  const unfollowed = tables.filter((t) => !s.cursorFields?.[t.name]).length;
  if (standalone && unfollowed)
    warnings.push(
      `this is a standalone server, which has no change streams, so ${unfollowed} collections without a cursor field are read in full on every sync: run it as a replica set, or give large collections a cursor field`,
    );
  return {
    tables,
    ...(unavailable.length ? { unavailable } : {}),
    ...(warnings.length ? { warnings } : {}),
  };
}

// ---------------------------------------------------------------- S3

// The mock stamp's foundry-connector role: the one principal customers'
// roles trust. It sits in the mock's own account.
export const S3_PRINCIPAL =
  "arn:aws:iam::000000000000:role/helix-mock-foundry-connector";
const S3_ACCOUNT = "000000000000";
// Helix's own buckets, refused as sources.
const S3_RESERVED = ["helix-mock-foundry-data"];
// Where the fixture bucket lives, as a test detects it.
const S3_REGION = "eu-west-2";
// foundry.sync.max_connector_bytes: 20 GiB.
const S3_MAX_BYTES = 20 * 2 ** 30;

const knobs = config as typeof config & {
  s3RoleAccess?: boolean;
  githubInstalled?: boolean;
};
onReset(() => {
  delete knobs.s3RoleAccess;
  delete knobs.githubInstalled;
  slackFeed.clear();
});

/** What a customer's role must trust; undefined where role access is off. */
export function s3Setup(workspaceId: string): S3ConnectorSetup | undefined {
  return knobs.s3RoleAccess === false
    ? undefined
    : {
        principalArn: S3_PRINCIPAL,
        externalId: `helix-foundry-${workspaceId}`,
      };
}

const BUCKET = /^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/;
const REGION = /^[a-z]{2}(-[a-z]+)+-\d{1,3}$/;
const ROLE_ARN = /^arn:aws:iam::(\d{12}):role\/[\w+=,.@/-]{1,512}$/;
const M9 =
  "Helix can only reach public storage outside Helix; check the endpoint";

// S3's Prepare: settings checked and normalised, the secret split off.
function prepareS3(
  raw: Record<string, any>,
  workspaceId: string,
): Source | SourceError {
  const bucket = String(raw.bucket || "").trim();
  if (
    !BUCKET.test(bucket) ||
    bucket.includes("..") ||
    /^\d+\.\d+\.\d+\.\d+$/.test(bucket)
  )
    return invalid("enter the bucket name, like acme-exports");
  if (S3_RESERVED.includes(bucket))
    return invalid(`${bucket} is a Helix bucket`);
  const trimmed = String(raw.prefix || "")
      .trim()
      .replace(/^\//, ""),
    prefix = trimmed && !trimmed.endsWith("/") ? trimmed + "/" : trimmed;
  const region = String(raw.region || "").trim();
  if (region && (!REGION.test(region) || /^(cn-|us-gov-|us-iso)/.test(region)))
    return invalid("enter the bucket's region, like eu-west-2");
  const tables = [
    ...new Set(
      ((raw.tables || []) as unknown[])
        .map((t) => String(t).trim())
        .filter(Boolean),
    ),
  ];
  if (!raw.role === !raw.keys)
    return invalid("choose IAM role or access key access");
  // Unset is a new connection's: an update's keeps the stored choice first.
  const wholeRecords = raw.wholeRecords !== false,
    base = { bucket, prefix, region, tables, wholeRecords };
  if (raw.role) {
    if (!s3Setup(workspaceId))
      return invalid(
        "IAM role access is not available here; use an access key",
      );
    const roleArn = String(raw.role.roleArn || "").trim(),
      account = ROLE_ARN.exec(roleArn)?.[1];
    if (!account || account === S3_ACCOUNT)
      return invalid(
        "enter the role ARN from your AWS account, like arn:aws:iam::123456789012:role/helix-foundry",
      );
    return {
      kind: "s3",
      settings: { s3: { ...base, role: { roleArn } } },
      secret: "",
      workspaceId,
    };
  }
  const accessKeyId = String(raw.keys.accessKeyId || "").trim(),
    secret = String(raw.keys.secretAccessKey || "").trim(),
    typed = String(raw.keys.endpoint || "").trim();
  if (
    accessKeyId.length < 3 ||
    accessKeyId.length > 128 ||
    /\s/.test(accessKeyId)
  )
    return invalid("enter the access key ID");
  let endpoint = "";
  if (typed) {
    let url: URL | undefined;
    try {
      url = new URL(typed);
    } catch {
      url = undefined;
    }
    if (
      !url ||
      url.protocol !== "https:" ||
      !url.hostname ||
      url.username ||
      url.password ||
      url.pathname !== "/" ||
      /[?#]/.test(typed)
    )
      return invalid(
        "enter the HTTPS address of your S3-compatible storage, without a path",
      );
    const host = url.hostname.toLowerCase();
    if (host.endsWith("amazonaws.com") || host.endsWith("amazonaws.com.cn"))
      return invalid("for AWS, leave the endpoint empty");
    if (host === "helix-db.com" || host.endsWith(".helix-db.com"))
      return invalid(M9);
    endpoint = url.origin;
  }
  if (!endpoint && accessKeyId.startsWith("ASIA"))
    return invalid(
      "temporary keys (ASIA…) expire; use an IAM user's key or a role",
    );
  if (!secret) return invalid("enter the secret access key");
  return {
    kind: "s3",
    settings: { s3: { ...base, keys: { accessKeyId, endpoint } } },
    secret,
    workspaceId,
  };
}

// The plan's V1 fixture folder, as S3 lists it: keys relative to the
// connector's folder, in key order.
const s3Fixture: Listed[] = [
  { key: "_SUCCESS", size: 0 },
  { key: "api/invoices.json", size: 47_312 },
  { key: "archive/old.csv", size: 2_048, archived: true },
  { key: "customers.csv", size: 86_016 },
  { key: "events/2026-10-01.jsonl.gz", size: 3_250_585 },
  { key: "events/2026-10-02.jsonl.zst", size: 3_041_870 },
  { key: "notes.xlsx", size: 12_288 },
  {
    key: "orders/dt=2026-10-01/part-00000-3f1e9c2a-7b4d-4e1f-9a2b-1c3d5e7f9a0b-c000.snappy.parquet",
    size: 644_245_094,
  },
  {
    key: "orders/dt=2026-10-02/part-00000-8c2d4e6f-1a3b-4c5d-8e7f-9a0b1c2d3e4f-c000.zstd.parquet",
    size: 644_245_095,
  },
  { key: "products.json", size: 18_944 },
];
// The bad-records bucket's malformed sample (filesource.Error's words).
const BAD_RECORD = "events/2026-10-02.jsonl.zst record 12: not a JSON object";

type FileTable = {
  // Sampled at a test; exact after a sync.
  columns: [name: string, type: string, nullable?: true][];
  // The first sampled rows; Parquet samples read the footer only.
  preview: object[];
  // The key a test guesses from its sample, then the one a sync measures.
  guess: string[];
  key: string[];
  rows: number;
};
const invoice = (n: number, status: string) => ({
  id: `in_${1000 + n}`,
  object: "invoice",
  customer: `cus_${200 + n}`,
  amount_due: 4900 * n,
  currency: "gbp",
  status,
  created: 1759309200 + n * 86400,
  lines: { object: "list", data: [{ price: "price_team", quantity: n }] },
});
const s3Tables: Record<string, FileTable> = {
  api: {
    columns: [
      ["id", "string"],
      ["object", "string"],
      ["customer", "string"],
      ["amount_due", "integer"],
      ["currency", "string"],
      ["status", "string"],
      ["created", "integer"],
      ["lines", "json"],
    ],
    preview: [1, 2, 3, 4, 5].map((n) => invoice(n, n === 4 ? "open" : "paid")),
    guess: ["id"],
    key: ["id"],
    rows: 120,
  },
  customers: {
    columns: [
      ["id", "integer"],
      ["name", "string"],
      ["email", "string"],
      ["country", "string"],
      ["signed_up", "string"],
    ],
    preview: [
      ["Ada Lovelace", "GB"],
      ["Grace Hopper", "US"],
      ["Alan Turing", "GB"],
      ["Katherine Johnson", "US"],
      ["Hedy Lamarr", "AT"],
    ].map(([name, country], i) => ({
      id: i + 1,
      name,
      email: `${name!.split(" ")[0]!.toLowerCase()}@example.com`,
      country,
      signed_up: `2026-0${i + 1}-04`,
    })),
    guess: ["id"],
    key: ["id"],
    rows: 1000,
  },
  events: {
    columns: [
      ["event_id", "string"],
      ["type", "string"],
      ["customer_id", "integer"],
      ["at", "string"],
      ["properties", "json"],
      // Only the newer file has it.
      ["session_id", "string", true],
    ],
    preview: [1, 2, 3, 4, 5].map((n) => ({
      event_id: `evt_${9000 + n}`,
      type: n % 2 ? "page_viewed" : "order_placed",
      customer_id: n,
      at: `2026-10-02T09:0${n}:00Z`,
      properties: { path: `/shop/${n}`, referrer: null },
      session_id: `ses_${n}`,
    })),
    guess: [],
    key: [],
    rows: 4812,
  },
  orders: {
    columns: [
      ["id", "integer"],
      ["customer_id", "integer"],
      ["total", "decimal"],
      ["currency", "string"],
      ["placed_at", "timestamptz"],
      ["items", "json"],
      ["shipping", "json", true],
      // The Hive partition, last.
      ["dt", "string"],
    ],
    preview: [],
    guess: [],
    key: ["id"],
    rows: 24_310,
  },
  products: {
    columns: [
      ["id", "integer"],
      ["name", "string"],
      ["price", "float"],
      ["tags", "json"],
      ["active", "boolean"],
    ],
    preview: ["Notebook", "Pen", "Desk lamp", "Mug", "Backpack"].map(
      (name, i) => ({
        id: i + 1,
        name,
        price: 4.5 + i * 10,
        tags: ["office"],
        active: i !== 3,
      }),
    ),
    guess: ["id"],
    key: ["id"],
    rows: 40,
  },
};
const fileColumns = (t: FileTable): ConnectorColumn[] =>
  t.columns.map(([name, type, nullable]) => ({
    name,
    type,
    ...(nullable ? { nullable } : {}),
  }));

// S3's Discover at a test: credentials, the bucket, its listing laid out
// into tables, then each table's sample. The region it detects is stored.
function discoverS3(
  src: Source,
  s: S3ConnectorConfig,
): { discovery: ConnectorDiscovery; settings: ConnectorConfig } | SourceError {
  const where = `s3://${s.bucket}/${s.prefix || ""}`;
  if ("role" in s) {
    const setup = s3Setup(src.workspaceId),
      arn = s.role.roleArn || "";
    if (!setup)
      return invalid(
        "IAM role access is not available here; use an access key",
      );
    if (arn.includes("untrusted"))
      return refused(
        `Helix could not assume the role; check its trust policy names ${setup.principalArn} and requires external ID ${setup.externalId}`,
      );
    if (arn.includes("open"))
      return invalid(
        `your role's trust policy must require external ID ${setup.externalId}; Helix won't use a role that doesn't`,
      );
  } else {
    if (s.keys.endpoint && PRIVATE_HOST.test(new URL(s.keys.endpoint).hostname))
      return invalid(M9);
    if (src.secret.includes("bad"))
      return refused("S3 rejected the access key; check the key ID and secret");
  }
  if (s.bucket === "missing-bucket")
    return invalid(`bucket ${s.bucket} does not exist`);
  if (s.bucket === "denied-bucket")
    return refused(
      `Helix cannot list ${where}; allow s3:ListBucket on this folder`,
    );
  if (s.bucket === "empty-bucket")
    return invalid(
      `no files Helix can read under ${where}; Helix reads Parquet, JSON, JSON Lines and CSV`,
    );
  const fallback =
    (s.prefix || "").split("/").filter(Boolean).at(-1) || s.bucket!;
  const { datasets, skipped } = layout(fallback, s3Fixture);
  const missing = (s.tables || []).find(
    (t) => !datasets.some((d) => d.name === t),
  );
  if (missing)
    return invalid(`table "${missing}" is not in this folder any more`);
  const tables = datasets.map((d): ConnectorTable => {
    const t = s3Tables[d.name]!,
      problem = s.bucket === "bad-records" && d.name === "events";
    return {
      name: d.name,
      columns: fileColumns(t),
      primaryKey: t.guess,
      foreignKeys: [],
      format: d.format,
      fileCount: d.files.length,
      bytes: String(d.files.reduce((n, f) => n + f.size, 0)),
      preview: t.preview.map((row) => JSON.stringify(row)),
      ...(problem ? { problem: BAD_RECORD } : {}),
    };
  });
  return {
    discovery: {
      tables,
      unavailable: skipped.map((x) => `${x.name}: ${x.reason}`),
      maxBytes: String(S3_MAX_BYTES),
    },
    // AWS answers with the bucket's region; a store at an endpoint keeps the
    // one given.
    settings: {
      s3: {
        ...s,
        region: "keys" in s && s.keys.endpoint ? s.region : S3_REGION,
      },
    },
  };
}

// S3's Sync: every chosen table, two passes over every file, exact columns
// and the key pass 1 measures; a malformed record fails the sync.
function syncS3(s: S3ConnectorConfig, found: ConnectorDiscovery) {
  const chosen = s.tables?.length ? new Set(s.tables) : undefined;
  const tables = (found.tables || []).filter(
    (t) => !chosen || chosen.has(t.name),
  );
  if (tables.some((t) => t.problem)) return BAD_RECORD;
  return tables.map((t): SyncedSnapshot => {
    const fixture = s3Tables[t.name]!;
    return {
      name: t.name,
      columns: fileColumns(fixture),
      primaryKey: fixture.key,
      foreignKeys: [],
      rows: fixture.rows,
    };
  });
}

// ---------------------------------------------------------------- Kinds

/**
 * A Google service account's JSON key, or undefined for anything else: an
 * object of type service_account with its client_email, private_key_id and
 * a PEM private_key, as the backend's parseGoogleKey takes them (the mock
 * doesn't parse the RSA key inside).
 */
function serviceAccount(
  key: string,
): { client_email: string; private_key_id: string } | undefined {
  try {
    const k = JSON.parse(key) as Record<string, unknown>;
    return k?.type === "service_account" &&
      typeof k.client_email === "string" &&
      k.client_email &&
      typeof k.private_key_id === "string" &&
      k.private_key_id &&
      typeof k.private_key === "string" &&
      /-----BEGIN (RSA )?PRIVATE KEY-----/.test(k.private_key)
      ? { client_email: k.client_email, private_key_id: k.private_key_id }
      : undefined;
  } catch {
    return undefined;
  }
}

// ---------------------------------------------------------------- Shopify

// A Shopify store, as shopify.go reads it through the GraphQL Admin API with
// a Dev Dashboard app's Client ID and secret, or a custom app's Admin API
// access token: its tables in shopify.go's order, each keyed by id (a
// global id) unless it names its key, with their links and rows.
const shopifyObjects: [
  name: string,
  rows: number,
  links: [column: string, table: string][],
  key?: string[],
][] = [
  ["shop", 1, []],
  ["orders", 1240, [["customer_id", "customers"]]],
  ["order_journeys", 1240, [["order_id", "orders"]]],
  [
    "order_lines",
    2875,
    [
      ["order_id", "orders"],
      ["product_id", "products"],
      ["variant_id", "product_variants"],
    ],
  ],
  ["shipping_lines", 1236, [["order_id", "orders"]]],
  ["order_transactions", 1302, [["order_id", "orders"]]],
  ["refunds", 64, [["order_id", "orders"]]],
  [
    "fulfillments",
    1188,
    [
      ["order_id", "orders"],
      ["location_id", "locations"],
    ],
  ],
  [
    "fulfillment_lines",
    2650,
    [
      ["order_id", "orders"],
      ["fulfillment_id", "fulfillments"],
      ["line_item_id", "order_lines"],
    ],
  ],
  [
    "refund_restock_items",
    70,
    [
      ["order_id", "orders"],
      ["refund_id", "refunds"],
      ["line_item_id", "order_lines"],
    ],
  ],
  [
    "refund_lines",
    71,
    [
      ["order_id", "orders"],
      ["refund_id", "refunds"],
      ["return_id", "returns"],
      ["line_item_id", "order_lines"],
      ["shipping_line_id", "shipping_lines"],
    ],
  ],
  [
    "sales",
    3310,
    [
      ["order_id", "orders"],
      ["refund_id", "refunds"],
      ["return_id", "returns"],
      ["line_item_id", "order_lines"],
      ["shipping_line_id", "shipping_lines"],
    ],
  ],
  ["returns", 23, [["order_id", "orders"]]],
  [
    "return_lines",
    27,
    [
      ["return_id", "returns"],
      ["line_item_id", "order_lines"],
    ],
  ],
  ["abandoned_checkouts", 210, []],
  [
    "abandoned_checkout_lines",
    388,
    [
      ["checkout_id", "abandoned_checkouts"],
      ["product_id", "products"],
      ["variant_id", "product_variants"],
    ],
  ],
  ["customers", 918, []],
  ["products", 46, []],
  [
    "product_variants",
    133,
    [
      ["product_id", "products"],
      ["inventory_item_id", "inventory_items"],
    ],
  ],
  [
    "product_variant_components",
    17,
    [
      ["product_variant_id", "product_variants"],
      ["component_variant_id", "product_variants"],
    ],
    ["product_variant_id", "component_variant_id", "id"],
  ],
  ["inventory_items", 133, []],
  [
    "inventory_levels",
    266,
    [
      ["inventory_item_id", "inventory_items"],
      ["location_id", "locations"],
    ],
  ],
  ["purchase_orders", 31, [["location_id", "locations"]]],
  [
    "purchase_order_lines",
    164,
    [
      ["purchase_order_id", "purchase_orders"],
      ["inventory_item_id", "inventory_items"],
    ],
  ],
  [
    "inventory_transfers",
    14,
    [
      ["origin_location_id", "locations"],
      ["destination_location_id", "locations"],
    ],
  ],
  [
    "inventory_transfer_lines",
    52,
    [
      ["transfer_id", "inventory_transfers"],
      ["inventory_item_id", "inventory_items"],
    ],
  ],
  [
    "inventory_shipment_lines",
    47,
    [
      ["transfer_id", "inventory_transfers"],
      ["inventory_item_id", "inventory_items"],
    ],
  ],
  ["locations", 2, []],
  ["discounts", 12, []],
  ["gift_cards", 26, [["order_id", "orders"]]],
  ["gift_card_transactions", 41, [["gift_card_id", "gift_cards"]]],
  ["payments_balances", 2, []],
  ["payments_balance_history", 60, []],
  ["payouts", 180, []],
  [
    "balance_transactions",
    1490,
    [
      ["order_id", "orders"],
      ["payout_id", "payouts"],
      ["order_transaction_id", "order_transactions"],
    ],
  ],
  ["disputes", 3, [["order_id", "orders"]]],
];
const shopifyTables = (): ApiObject[] => [
  ...shopifyObjects.map(([name, rows, , key = ["id"]]) =>
    object(name, key, [], rows),
  ),
  object("daily_sessions", "day", ["day", "sessions"], 2),
  object(
    "daily_sales",
    ["day", "sales_channel", "shipping_country_code"],
    [
      "day",
      "sales_channel",
      "shipping_country_code",
      "orders",
      "gross_sales",
      "discounts",
      "sales_reversals",
      "net_sales",
      "shipping_charges",
      "duties",
      "additional_fees",
      "taxes",
      "total_sales",
      "currency_code",
    ],
    2,
  ),
  object(
    "daily_sales_taxes",
    ["day", "sales_channel", "tax_country", "tax_name", "tax_rate"],
    [
      "day",
      "sales_channel",
      "tax_country",
      "tax_name",
      "tax_rate",
      "sales_taxes",
      "currency_code",
    ],
    2,
  ),
  object(
    "monthly_inventory",
    ["month", "inventory_item_id"],
    [
      "month",
      "inventory_item_id",
      "starting_inventory_units",
      "ending_inventory_units",
      "inventory_units_sold",
      "days_in_stock",
      "days_out_of_stock",
      "ending_inventory_value",
      "currency_code",
    ],
    2,
  ),
];
const shopifyOrderTables = [
  "orders",
  "order_journeys",
  "order_lines",
  "shipping_lines",
  "order_transactions",
  "refunds",
  "fulfillments",
  "fulfillment_lines",
  "refund_restock_items",
  "refund_lines",
  "sales",
  "returns",
  "return_lines",
];

const shopifyReportTables = [
  "daily_sessions",
  "daily_sales",
  "daily_sales_taxes",
  "monthly_inventory",
];

const shopifyProtectedTables = [
  ...shopifyOrderTables,
  "abandoned_checkouts",
  "abandoned_checkout_lines",
  "customers",
];

/** shopify.go's shopifyLacks: a table unavailable without scope. */
const shopifyLacks = (scope: string) =>
  `the app lacks the ${scope} scope: add it to the app's version in the Dev Dashboard, release it, and approve it on the store`;
/** shopify.go's shopifyProtected. */
const SHOPIFY_PROTECTED =
  "the app isn't approved for protected customer data: in the Dev Dashboard, open the app's Settings › Access requests › Protected customer data, click Manage, and request access";
/** shopify.go's shopifyBulkOff. */
const SHOPIFY_BULK_OFF =
  "Shopify refused the app bulk queries, which Helix reads the store with: in the Dev Dashboard, open the app's Settings › Access requests and click Enable bulk queries (Shopify turns them off when the app goes weeks without one), then try again";
/** shopify.go's shopifyRecentOrders. */
const SHOPIFY_RECENT_ORDERS =
  "Shopify gives this app only the orders of the last 60 days, as it lacks read_all_orders: in the Dev Dashboard, open the app's Settings › Access requests and request Read all orders. Orders a sync has read stay when they pass 60 days, and the first sync after Shopify grants it reads every order";

// shopify.go's shopifyShop: a store's permanent domain from its bare name,
// its myshopify.com domain, or an https URL of it or of its admin
// (admin.shopify.com/store/<name>); "" for anything else.
function shopifyShop(typed: string): string {
  let t = typed.trim().toLowerCase();
  if (!t) return "";
  if (!t.includes("://"))
    t = "https://" + (/[./]/.test(t) ? t : `${t}.myshopify.com`);
  // Any port, :443 too (which URL drops), or sign-in is no store's.
  if (/^[a-z]+:\/\/[^/?#]*[:@]/.test(t)) return "";
  let u: URL;
  try {
    u = new URL(t);
  } catch {
    return "";
  }
  if (u.protocol !== "https:") return "";
  let host = u.hostname;
  if (host === "admin.shopify.com") {
    const parts = u.pathname.replace(/^\/+|\/+$/g, "").split("/");
    if (parts.length < 2 || parts[0] !== "store") return "";
    host = `${parts[1]}.myshopify.com`;
  }
  return /^[a-z0-9][a-z0-9-]{0,61}\.myshopify\.com$/.test(host) ? host : "";
}

function shopifyStoreSettings(
  raw: ShopifyConnectorConfig,
): { shop: string; historyStart: string } | SourceError {
  const shop = shopifyShop(String(raw.shop || ""));
  if (!shop)
    return invalid(
      "enter the store's myshopify.com domain, such as acme.myshopify.com (Settings › Domains), not a custom domain",
    );

  const today = new Date();
  const historyStart =
    String(raw.historyStart || "").trim() || isoDay(yearsBack(today, 2));
  const date = new Date(`${historyStart}T00:00:00Z`);
  if (
    !/^\d{4}-\d{2}-\d{2}$/.test(historyStart) ||
    isNaN(date.getTime()) ||
    isoDay(date) !== historyStart ||
    historyStart < "2022-10-01" ||
    historyStart > isoDay(today)
  )
    return invalid(
      "the Shopify reports history start must be a date from 2022-10-01 to today (UTC), in YYYY-MM-DD format",
    );
  return { shop, historyStart };
}

// shopify.go's Prepare: the store's permanent domain from its bare name,
// its myshopify.com domain, or a URL of it or of its admin; the Client ID
// trimmed; and a secret with no space, whose prefix only catches a field
// swapped (an access token as a Client secret, a Client secret alone).
function prepareShopify(
  raw: ShopifyConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const store = shopifyStoreSettings(raw);
  if ("message" in store) return store;
  const clientId = String(raw.clientId || "").trim(),
    secret = String(raw.apiKey || "").trim(),
    // shopify.go's shopifySpace: a space or control character.
    spaced = (t: string) => [...t].some((c) => c <= " " || c === "\x7f");
  if (spaced(clientId))
    return invalid(
      "the Client ID has a space in it: copy it again from the app's Settings in the Dev Dashboard",
    );
  if (!secret)
    return invalid(
      clientId
        ? "enter the app's Client secret"
        : "enter the app's Client ID and secret, or a custom app's Admin API access token",
    );
  if (spaced(secret))
    return invalid("the key has a space in it: copy it again");
  if (clientId && /^(shpat|shpca|shppa)_/.test(secret))
    return invalid(
      "this is an Admin API access token: leave Client ID empty, or enter the app's Client secret",
    );
  if (!clientId && secret.startsWith("shpss_"))
    return invalid(
      "this is an app's Client secret: also enter the app's Client ID",
    );
  return {
    kind: "shopify",
    settings: {
      shopify: {
        ...store,
        ...(clientId ? { clientId } : {}),
        ...(raw.sales === true ? { sales: true } : {}),
      },
    },
    secret,
    workspaceId,
  };
}

function shopifyUnavailableTables(secret: string): Map<string, string> {
  const why = new Map<string, string>(),
    lack = (reason: string, ...tables: string[]) =>
      tables.forEach((t) => why.has(t) || why.set(t, reason));
  if (secret.includes("noscope")) {
    lack(shopifyLacks("read_returns"), "returns", "return_lines");
    lack(shopifyLacks("read_inventory"), "inventory_items", "inventory_levels");
    lack(
      shopifyLacks("read_shopify_payments_payouts"),
      "payouts",
      "balance_transactions",
    );
  }
  if (secret.includes("noprotected"))
    lack(SHOPIFY_PROTECTED, ...shopifyProtectedTables);
  if (secret.includes("nopayments"))
    lack(
      "the store doesn't use Shopify Payments",
      "payments_balances",
      "payments_balance_history",
      "payouts",
      "balance_transactions",
      "disputes",
    );
  if (!secret.includes("withreports"))
    lack(shopifyLacks("read_reports"), ...shopifyReportTables);
  else if (secret.includes("noprotected"))
    for (const table of shopifyReportTables)
      lack(
        `Shopify denied the ${table.replaceAll("_", " ")} report: it requires read_reports and Level 2 protected customer data access`,
        table,
      );
  return why;
}

// shopify.go's Discover, in its words: a secret containing "bad" is
// refused, a store named "missing" doesn't exist, and a Client secret
// containing "notinstalled" is an app not installed on the store. A secret
// containing "noall" lacks read_all_orders (a warning: Shopify gives the
// last 60 days of orders), "nobulk" is refused bulk queries (the test
// fails), "noscope" lacks read_returns, read_inventory and
// read_shopify_payments_payouts, "noprotected" isn't approved for
// protected customer data (orders and customers can't be read),
// "nopayments" is a store without Shopify Payments, "hidden" reads
// customers without their names (a warning), and "nothing" has none of the
// scopes Helix reads with. The sales table is there only when it is chosen.
function discoverShopify(
  s: ShopifyConnectorConfig,
  secret: string,
): ConnectorDiscovery | SourceError {
  const shop = s.shop || "";
  if (secret.includes("bad"))
    return {
      ...refused(
        s.clientId
          ? "Shopify refused the Client ID or secret: copy both from the app's Settings in the Dev Dashboard"
          : "Shopify rejected the Admin API access token: it was revoked or the app was uninstalled",
      ),
      rejected: true,
    };
  if (shop.startsWith("missing."))
    return refused(
      `there is no Shopify store at ${shop}: check its myshopify.com domain`,
    );
  if (s.clientId && secret.includes("notinstalled"))
    return refused(
      `install the app on ${shop} from the Dev Dashboard, then test again`,
    );
  if (secret.includes("nothing"))
    return refused(
      "this Shopify app has none of the access scopes Helix reads with; add read_orders, read_customers, read_products or read_reports to the app's version, release it, then test again",
    );
  if (secret.includes("nobulk")) return refused(SHOPIFY_BULK_OFF);
  const why = shopifyUnavailableTables(secret);
  const d = apiDiscovery(
    shopifyTables().filter((t) => t.name !== "sales" || s.sales),
    {
      ...Object.fromEntries(
        shopifyObjects.map(([name, , links]) => [
          name,
          links.map(([column, table]) => fk(column, table, "id")),
        ]),
      ),
      monthly_inventory: [fk("inventory_item_id", "inventory_items", "id")],
    },
    (name) => !why.has(name),
    (name) => why.get(name) || "",
  );
  const warnings: string[] = [];
  if (secret.includes("noall") && !why.has("orders"))
    warnings.push(SHOPIFY_RECENT_ORDERS);
  if (secret.includes("hidden") && !why.has("customers"))
    warnings.push(
      s.clientId
        ? "Shopify withholds customers' names, emails, phones and addresses from this app until it is approved for them: in the Dev Dashboard, open the app's Settings › Access requests › Protected customer data, click Manage, and request name, email, phone and address, then test again"
        : "Shopify withholds customers' names, emails, phones and addresses from this app: a custom app made in the Shopify admin reads them only on stores whose plan includes them. Use a Dev Dashboard app, and request protected customer data access with names, emails, phones and addresses, to read them",
    );
  return warnings.length ? { ...d, warnings } : d;
}

// ---------------------------------------------------------------- Convex

// A Convex deployment's app (convex.go): users, the channels they post in
// and their messages, each keyed by _id, typed by Convex's table shapes
// (v.id() fields link to their table), beside a component's table.
const convexTables: {
  name: string;
  columns: ConnectorColumn[];
  links: Record<string, string>;
  rows: number;
}[] = [
  {
    name: "channels",
    columns: [
      { name: "_id", type: "id" },
      { name: "_creationTime", type: "float64" },
      { name: "name", type: "string" },
      { name: "private", type: "boolean" },
    ],
    links: {},
    rows: 18,
  },
  {
    name: "messages",
    columns: [
      { name: "_id", type: "id" },
      { name: "_creationTime", type: "float64" },
      { name: "author", type: "id" },
      { name: "body", type: "string" },
      { name: "channel", type: "id" },
      { name: "reactions", type: "object", nullable: true },
    ],
    links: { author: "users", channel: "channels" },
    rows: 9830,
  },
  {
    name: "users",
    columns: [
      { name: "_id", type: "id" },
      { name: "_creationTime", type: "float64" },
      { name: "email", type: "string" },
      { name: "name", type: "string" },
      { name: "plan", type: "string", nullable: true },
      { name: "seats", type: "int64" },
    ],
    links: {},
    rows: 412,
  },
];

// A later sync's change page (Convex's data sync from the stored cursor):
// it truncates messages, which an import replaced, so messages is read
// again in full, and deletes a user.
const convexChangePage: Record<string, number> = { messages: 9612, users: 411 };

// convex.go's Prepare: an https deployment origin (a bare host taken as
// https, never the .convex.site HTTP actions host), a deploy key with no
// space or control character, which, naming a deployment (prod:<name>|… or
// dev:<name>|…), must name a Convex Cloud URL's, and the tables trimmed.
function prepareConvex(
  raw: ConvexConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const example =
    "enter the deployment's URL, such as https://happy-otter-123.convex.cloud";
  let text = String(raw.deploymentUrl || "").trim();
  if (!text) return invalid(example);
  if (!text.includes("://")) text = "https://" + text;
  let u: URL;
  try {
    u = new URL(text);
  } catch {
    return invalid(example);
  }
  if (
    !u.hostname ||
    u.username ||
    u.password ||
    u.search ||
    u.hash ||
    u.pathname.replace(/\//g, "")
  )
    return invalid(example);
  if (u.protocol !== "https:")
    return invalid(
      "Helix sends the deploy key over HTTPS only: enter the deployment's https:// URL",
    );
  const host = u.host.toLowerCase();
  if (u.hostname.toLowerCase().endsWith(".convex.site"))
    return invalid(
      "enter the deployment's URL, which ends in .convex.cloud (on its Settings page), not its HTTP actions URL (.convex.site)",
    );
  const key = String(raw.apiKey || "").trim();
  if (!key || key.length > 4096 || /[\s\p{Cc}]/u.test(key))
    return invalid(
      "enter a deploy key with the deployment:data:view permission, from the Deploy keys of the deployment's Settings",
    );
  const named = /^(?:prod|dev):([^:|]+)\|/.exec(key)?.[1];
  if (named && host.endsWith(".convex.cloud")) {
    const deployment = host.slice(0, -".convex.cloud".length);
    if (deployment !== named)
      return invalid(
        `this deploy key is for deployment ${named}, not ${deployment}; make one in ${deployment}'s settings`,
      );
  }
  const tables = [
    ...new Set((raw.tables || []).map((t) => t.trim()).filter(Boolean)),
  ];
  return {
    kind: "convex",
    settings: {
      convex: {
        deploymentUrl: "https://" + host,
        ...(tables.length ? { tables } : {}),
      },
    },
    secret: key,
    workspaceId,
  };
}

// convex.go's Discover, in its words: a private deployment is refused
// before the key is sent; a key containing "bad" is rejected, one
// containing "free" is on a Convex team without the Pro plan (no streaming
// export), and one containing "noread" lacks deployment:data:view. The
// component's table and a chosen table the deployment lacks are
// unavailable.
function discoverConvex(
  s: ConvexConnectorConfig,
  secret: string,
): ConnectorDiscovery | SourceError {
  const url = s.deploymentUrl || "",
    host = new URL(url).hostname;
  if (PRIVATE_HOST.test(host))
    return invalid(
      `${url} is not on the public internet; Helix can only reach public deployments`,
    );
  if (secret.includes("bad"))
    return {
      ...refused(
        `Convex rejected the deploy key (The provided deploy key was invalid for deployment '${host.split(".")[0]}'.); make a new one under Deploy keys in the deployment's Settings`,
      ),
      rejected: true,
    };
  if (secret.includes("free"))
    return refused(
      "Convex offers streaming export, which Helix reads through, on its Pro plan only (Streaming export is not available on your current subscription. See https://www.convex.dev/plans to upgrade.); upgrade the team under Team settings › Billing in the Convex dashboard",
    );
  if (secret.includes("noread"))
    return refused(
      "the deploy key may not read the deployment's data (You do not have permission to perform this operation (deployment:data:view).); make one with the deployment:data:view permission",
    );
  const unavailable = [
    "rateLimiter/rateLimits: a table of the rateLimiter component; Helix reads the app's own tables",
  ];
  for (const t of s.tables || [])
    if (!convexTables.some((x) => x.name === t))
      unavailable.push(
        `${t}: the deployment has no table ${t}; choose the tables again`,
      );
  return {
    tables: convexTables.map((t) => ({
      name: t.name,
      columns: t.columns,
      primaryKey: ["_id"],
      foreignKeys: Object.entries(t.links).map(([column, table]) => ({
        column,
        referencedTable: table,
        referencedColumn: "_id",
      })),
      estimatedRows: String(t.rows),
    })),
    unavailable,
  };
}

// --------------------------------------------------------------- Klaviyo

// A Klaviyo account (klaviyo.go), its tables in klaviyo.go's order: its
// metrics (Placed Order a Shopify store's, so it is the default for events
// and the reports' conversions) and segments by id, and what each table
// holds. A key containing "noprofiles" lacks profiles:read; one containing
// "noorders" is an account without a Placed Order metric.
const KLAVIYO_METRICS: Record<string, string> = {
  UZf8Rk: "Placed Order",
  WqA9yd: "Ordered Product",
  SbXc3N: "Opened Email",
};
const KLAVIYO_SEGMENTS = ["Xv7PqL", "Hn2TzM"];
const KLAVIYO_STATISTICS = [
  "recipients",
  "delivered",
  "bounced",
  "failed",
  "opens",
  "opens_unique",
  "clicks",
  "clicks_unique",
  "conversions",
  "conversion_uniques",
  "conversion_value",
  "unsubscribes",
  "spam_complaints",
  "open_rate",
  "click_rate",
  "conversion_rate",
  "revenue_per_recipient",
  "average_order_value",
  "unsubscribe_uniques",
  "unsubscribe_rate",
  "message_segment_count_sum",
];
const klaviyoObjects = [
  object(
    "account",
    "id",
    [
      "id",
      "organization_name",
      "timezone",
      "preferred_currency",
      "industry",
      "locale",
      "test_account",
    ],
    1,
  ),
  object(
    "profiles",
    "id",
    [
      "id",
      "email",
      "phone_number",
      "external_id",
      "first_name",
      "last_name",
      "organization",
      "title",
      "locale",
      "created",
      "updated",
      "last_event_date",
      "city",
      "region",
      "country",
      "zip",
      "timezone",
      "email_consent",
      "email_consent_timestamp",
      "email_double_optin",
      "can_receive_email_marketing",
      "email_suppression_reason",
      "email_suppression_timestamp",
      "sms_consent",
      "sms_consent_timestamp",
      "can_receive_sms_marketing",
      "properties",
      "historic_clv",
      "predicted_clv",
      "total_clv",
      "historic_number_of_orders",
      "predicted_number_of_orders",
      "average_order_value",
      "average_days_between_orders",
      "churn_probability",
      "expected_date_of_next_order",
    ],
    8420,
  ),
  object(
    "lists",
    "id",
    ["id", "name", "opt_in_process", "created", "updated"],
    6,
  ),
  object(
    "list_members",
    ["list_id", "profile_id"],
    ["list_id", "profile_id", "joined_group_at"],
    11250,
  ),
  object(
    "segments",
    "id",
    [
      "id",
      "name",
      "is_active",
      "is_processing",
      "is_starred",
      "created",
      "updated",
      "definition",
    ],
    KLAVIYO_SEGMENTS.length,
  ),
  object(
    "segment_members",
    ["segment_id", "profile_id"],
    ["segment_id", "profile_id", "joined_group_at"],
    1930,
  ),
  object(
    "campaigns",
    "id",
    [
      "id",
      "name",
      "builder",
      "archived",
      "send_strategy",
      "send_timezone",
      "exit_condition_enabled",
      "exit_condition_conversion_metric_id",
      "created_at",
      "updated_at",
      "description",
    ],
    64,
  ),
  object(
    "campaign_audiences",
    "id",
    [
      "id",
      "campaign_id",
      "name",
      "priority",
      "included",
      "excluded",
      "created",
      "updated",
    ],
    64,
  ),
  object(
    "campaign_messages",
    "id",
    [
      "id",
      "campaign_id",
      "audience_id",
      "name",
      "status",
      "send_time",
      "send_strategy",
      "is_tracking_opens",
      "is_tracking_clicks",
      "is_add_utm",
      "created",
      "updated",
      "recipient_percentage",
      "send_times",
      "is_ignoring_unsubscribes",
      "tracking_params",
      "ab_test_winner_metric",
      "ab_test_winner_percentage",
      "ab_test_winner_wait_hours",
    ],
    71,
  ),
  object(
    "campaign_variations",
    "id",
    [
      "id",
      "message_id",
      "name",
      "channel",
      "subject",
      "preview_text",
      "from_email",
      "from_label",
      "template_id",
      "body",
      "created",
      "updated",
      "reply_to_email",
      "cc_email",
      "bcc_email",
      "cost",
      "add_info_link",
      "add_opt_out_language",
      "add_org_prefix",
      "include_contact_card",
      "shorten_links",
      "send_to_inbox",
      "send_to_primary",
      "content_available",
      "mutable_content",
      "use_personalized_content",
      "badge",
      "sound",
      "badge_config",
      "badge_value",
      "sound_file_name",
      "title",
      "text_message_type",
      "push_type",
      "push_platform_target",
      "open_action",
      "inbox_ttl_seconds",
      "android_deep_link",
      "ios_deep_link",
      "web_url",
      "fallback_title",
      "fallback_body",
      "dynamic_media_template",
      "mms_dynamic_image_template",
      "mms_static_image_asset_id",
      "mms_static_media_asset_id",
      "static_asset_id",
      "static_media_asset_id",
      "video_asset_id",
      "action_buttons",
      "carousel_cards",
      "message_hierarchy",
      "kv_pairs",
    ],
    80,
  ),
  object(
    "campaign_message_stats",
    ["campaign_message_id", "send_channel"],
    [
      "campaign_message_id",
      "send_channel",
      "campaign_id",
      ...KLAVIYO_STATISTICS,
      "text_message_spend",
      "text_message_credit_usage_amount",
    ],
    66,
  ),
  object(
    "flows",
    "id",
    ["id", "name", "status", "archived", "trigger_type", "created", "updated"],
    9,
  ),
  object(
    "flow_actions",
    "id",
    [
      "id",
      "flow_id",
      "action_type",
      "status",
      "definition",
      "created",
      "updated",
    ],
    41,
  ),
  object(
    "flow_messages",
    "id",
    [
      "id",
      "flow_action_id",
      "flow_id",
      "name",
      "channel",
      "subject",
      "preview_text",
      "from_email",
      "from_label",
      "template_id",
      "created",
      "updated",
    ],
    22,
  ),
  object(
    "flow_message_daily",
    ["flow_message_id", "send_channel", "date"],
    [
      "flow_message_id",
      "send_channel",
      "date",
      "flow_id",
      ...KLAVIYO_STATISTICS,
    ],
    9310,
  ),
  object(
    "flow_message_monthly",
    ["flow_message_id", "send_channel", "month"],
    [
      "flow_message_id",
      "send_channel",
      "month",
      "flow_id",
      "window_start",
      "window_end",
      "conversion_metric_id",
      ...KLAVIYO_STATISTICS,
    ],
    480,
  ),
  object(
    "metrics",
    "id",
    [
      "id",
      "name",
      "integration_name",
      "integration_category",
      "metric_type",
      "created",
      "updated",
    ],
    Object.keys(KLAVIYO_METRICS).length,
  ),
  object(
    "events",
    "id",
    [
      "id",
      "metric_id",
      "profile_id",
      "datetime",
      "uuid",
      "value",
      "event_id",
      "attributed_campaign_id",
      "attributed_campaign_message_id",
      "attributed_flow_id",
      "attributed_flow_message_id",
      "properties",
    ],
    15640,
  ),
  object(
    "metric_daily",
    ["metric_id", "date"],
    ["metric_id", "date", "count", "sum_value", "unique"],
    1980,
  ),
  object(
    "metric_channel_daily",
    ["metric_id", "date", "channel"],
    ["metric_id", "date", "channel", "count", "sum_value", "unique"],
    1240,
  ),
  object(
    "metric_message_monthly",
    ["metric_id", "message_id", "month"],
    [
      "metric_id",
      "message_id",
      "month",
      "metric_month",
      "grouping",
      "count",
      "sum_value",
      "unique",
    ],
    860,
  ),
  object(
    "segment_daily",
    ["segment_id", "date"],
    [
      "segment_id",
      "date",
      "members_added",
      "members_removed",
      "net_members_changed",
      "total_members",
    ],
    1100,
  ),
  object(
    "coupons",
    "id",
    [
      "id",
      "external_id",
      "description",
      "used_assignment",
      "unused_expired_assignment",
      "monitor_configuration",
    ],
    4,
  ),
  object(
    "coupon_codes",
    "id",
    ["id", "coupon_id", "unique_code", "status", "expires_at", "profile_id"],
    1320,
  ),
  object(
    "templates",
    "id",
    ["id", "html", "text", "name", "created", "updated"],
    2,
  ),
  object(
    "forms",
    "id",
    ["id", "name", "status", "ab_test", "created_at", "updated_at"],
    3,
  ),
  object(
    "form_versions",
    "id",
    [
      "id",
      "form_id",
      "form_type",
      "variation_name",
      "status",
      "ab_test_variation_name",
      "created_at",
      "updated_at",
    ],
    4,
  ),
  object(
    "form_daily",
    ["date", "form_id", "form_version_id"],
    [
      "date",
      "form_id",
      "form_version_id",
      "viewed_form",
      "viewed_form_uniques",
      "viewed_form_step",
      "viewed_form_step_uniques",
      "submitted_form_step",
      "submitted_form_step_uniques",
      "submits",
      "submit_rate",
      "qualified_form",
      "qualified_form_uniques",
      "closed_form",
      "closed_form_uniques",
    ],
    60,
  ),
  object(
    "custom_metrics",
    "id",
    ["id", "name", "created", "updated", "aggregation_method", "metric_groups"],
    1,
  ),
  object(
    "mapped_metrics",
    "id",
    ["id", "updated", "metric_id", "custom_metric_id"],
    7,
  ),
  object(
    "tracking_settings",
    "id",
    [
      "id",
      "auto_add_parameters",
      "utm_source",
      "utm_medium",
      "utm_campaign",
      "utm_id",
      "utm_term",
      "custom_parameters",
    ],
    1,
  ),
];
const klaviyoForeignKeys: Record<string, ConnectorForeignKey[]> = {
  list_members: [
    fk("list_id", "lists", "id"),
    fk("profile_id", "profiles", "id"),
  ],
  segment_members: [
    fk("segment_id", "segments", "id"),
    fk("profile_id", "profiles", "id"),
  ],
  campaign_audiences: [fk("campaign_id", "campaigns", "id")],
  campaign_messages: [
    fk("campaign_id", "campaigns", "id"),
    fk("audience_id", "campaign_audiences", "id"),
  ],
  campaign_variations: [fk("message_id", "campaign_messages", "id")],
  campaign_message_stats: [
    fk("campaign_message_id", "campaign_messages", "id"),
  ],
  flow_actions: [fk("flow_id", "flows", "id")],
  flow_messages: [fk("flow_action_id", "flow_actions", "id")],
  flow_message_daily: [fk("flow_message_id", "flow_messages", "id")],
  flow_message_monthly: [fk("flow_message_id", "flow_messages", "id")],
  events: [
    fk("metric_id", "metrics", "id"),
    fk("profile_id", "profiles", "id"),
    fk("attributed_campaign_id", "campaign_messages", "id"),
    fk("attributed_flow_message_id", "flow_messages", "id"),
  ],
  metric_daily: [fk("metric_id", "metrics", "id")],
  metric_channel_daily: [fk("metric_id", "metrics", "id")],
  metric_message_monthly: [fk("metric_id", "metrics", "id")],
  segment_daily: [fk("segment_id", "segments", "id")],
  form_versions: [fk("form_id", "forms", "id")],
  form_daily: [
    fk("form_id", "forms", "id"),
    fk("form_version_id", "form_versions", "id"),
  ],
  mapped_metrics: [
    fk("metric_id", "metrics", "id"),
    fk("custom_metric_id", "custom_metrics", "id"),
  ],
  coupon_codes: [
    fk("coupon_id", "coupons", "id"),
    fk("profile_id", "profiles", "id"),
  ],
};

// klaviyo.go's Prepare: a private key, a history start from 2012-01-01 to
// today (blank: two years back, stored), and metric and segment ids
// trimmed, sorted and without repeats, at most 100 segments.
function prepareKlaviyo(
  raw: KlaviyoConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const key = String(raw.apiKey || "").trim();
  if (!/^pk_[0-9A-Za-z_]{16,64}$/.test(key))
    return invalid("enter a Klaviyo private API key (pk_…)");
  const today = new Date().toISOString().slice(0, 10);
  let historyStart = String(raw.historyStart || "").trim();
  if (!historyStart) {
    const back = new Date(`${today}T00:00:00Z`);
    back.setUTCFullYear(back.getUTCFullYear() - 2);
    historyStart = back.toISOString().slice(0, 10);
  }
  const date = new Date(`${historyStart}T00:00:00Z`);
  if (
    !/^\d{4}-\d{2}-\d{2}$/.test(historyStart) ||
    isNaN(date.getTime()) ||
    date.toISOString().slice(0, 10) !== historyStart ||
    historyStart < "2012-01-01" ||
    historyStart > today
  )
    return invalid(
      "the history start must be a date from 2012-01-01 to today, like 2022-06-01",
    );
  const ids = (list: string[] | undefined, what: string) => {
    const out = [...new Set((list || []).map((id) => String(id).trim()))]
      .filter(Boolean)
      .sort();
    const bad = out.find((id) => !/^[0-9A-Za-z]{1,64}$/.test(id));
    return bad === undefined
      ? out
      : invalid(`${JSON.stringify(bad)} is not a Klaviyo ${what} id`);
  };
  const eventMetricIds = ids(raw.eventMetricIds, "metric"),
    segmentIds = ids(raw.segmentIds, "segment"),
    conversion = ids(
      raw.conversionMetricId ? [raw.conversionMetricId] : [],
      "metric",
    );
  if (!Array.isArray(eventMetricIds)) return eventMetricIds;
  if (!Array.isArray(segmentIds)) return segmentIds;
  if (!Array.isArray(conversion)) return conversion;
  if (segmentIds.length > 100) return invalid("choose at most 100 segments");
  return {
    kind: "klaviyo",
    settings: {
      klaviyo: {
        historyStart,
        ...(eventMetricIds.length ? { eventMetricIds } : {}),
        ...(segmentIds.length ? { segmentIds } : {}),
        ...(conversion.length ? { conversionMetricId: conversion[0] } : {}),
        ...(raw.predictiveAnalytics ? { predictiveAnalytics: true } : {}),
      },
    },
    secret: key,
    workspaceId,
  };
}

// klaviyo.go's Discover, in its words: a chosen metric or segment the
// account lacks is refused, empty event and conversion metrics are filled
// with Placed Order, and each table the key or the settings leave out is
// unavailable, saying why.
function discoverKlaviyo(
  s: KlaviyoConnectorConfig,
  secret: string,
): { discovery: ConnectorDiscovery; settings: ConnectorConfig } | SourceError {
  const metrics = Object.keys(KLAVIYO_METRICS).filter(
    (id) =>
      !secret.includes("noorders") || KLAVIYO_METRICS[id] !== "Placed Order",
  );
  const lacking = [...(s.eventMetricIds || []), s.conversionMetricId || ""]
    .filter(Boolean)
    .find((id) => !metrics.includes(id));
  if (lacking)
    return refused(
      `Klaviyo has no metric ${lacking}; choose metrics this account has`,
    );
  const segment = (s.segmentIds || []).find(
    (id) => !KLAVIYO_SEGMENTS.includes(id),
  );
  if (segment)
    return refused(
      `Klaviyo has no segment ${segment}; choose segments this account has`,
    );
  const placed = metrics.filter((id) => KLAVIYO_METRICS[id] === "Placed Order");
  const filled: KlaviyoConnectorConfig = {
    ...s,
    ...(!s.eventMetricIds?.length && placed.length
      ? { eventMetricIds: placed }
      : {}),
    ...(!s.conversionMetricId && placed.length
      ? { conversionMetricId: placed[0] }
      : {}),
  };
  const noProfiles = secret.includes("noprofiles");
  const reasons: Record<string, string> = {
    ...(secret.includes("notemplates")
      ? { templates: "the key lacks Read access to Templates (templates:read)" }
      : {}),
    ...(noProfiles
      ? {
          profiles: "the key lacks Read access to Profiles (profiles:read)",
          list_members: "the key lacks Read access to Profiles (profiles:read)",
          segment_members:
            "the key lacks Read access to Profiles (profiles:read)",
        }
      : {}),
    ...(!noProfiles && !filled.segmentIds?.length
      ? {
          segment_members:
            "choose the segments whose members to read in the connection's settings",
        }
      : {}),
    ...(!filled.eventMetricIds?.length
      ? {
          events:
            "this account has no Placed Order metric; choose the metrics whose events to read in the connection's settings",
        }
      : {}),
    ...(!filled.eventMetricIds?.length && !filled.conversionMetricId
      ? {
          metric_channel_daily:
            "this account has no Placed Order metric; choose the metrics whose events to read in the connection's settings",
        }
      : {}),
    ...(!filled.conversionMetricId
      ? Object.fromEntries(
          [
            "campaign_message_stats",
            "flow_message_daily",
            "flow_message_monthly",
          ].map((t) => [
            t,
            "this account has no Placed Order metric; choose a conversion metric in the connection's settings",
          ]),
        )
      : {}),
  };
  return {
    discovery: apiDiscovery(
      klaviyoObjects,
      klaviyoForeignKeys,
      (name) => !reasons[name],
      (name) => reasons[name]!,
    ),
    settings: { klaviyo: filled },
  };
}

// ---------------------------------------------------------------- Meta Ads

// Meta's Marketing API, as meta_ads.go reads it with a system user's
// token: the ad accounts it is assigned (act_1234567890, Acme Shop, and
// act_2345678901, Acme EU), their campaigns, ad sets, ads and creatives,
// and each ad's daily insights, also by age and gender, country and
// placement, its actions by type, and, when the connection chooses them
// (productInsights), by catalog product, and by region, device platform,
// impression device and hour (breakdowns); the accounts' images, videos,
// pixels and their stats, labels, pages and Instagram accounts; and the
// product catalog 4567890123456789 with its items, when named.
const META_ADS_ACCOUNTS = ["1234567890", "2345678901"];
const META_ADS_CATALOGS = ["4567890123456789"];
// meta_ads.go's metaAdsBreakdownOptions: each breakdown a connection may
// choose, its table and its words.
const META_ADS_BREAKDOWN_OPTIONS = [
  ["region", "ad_insights_region_daily", ["region"], "Region", 412_900],
  [
    "device_platform",
    "ad_insights_device_platform_daily",
    ["device_platform"],
    "Device platform",
    41_270,
  ],
  [
    "impression_device",
    "ad_insights_impression_device_daily",
    ["impression_device"],
    "Impression device",
    73_480,
  ],
  [
    "hourly",
    "ad_insights_hourly",
    ["hourly_stats_aggregated_by_advertiser_time_zone"],
    "Hour of day",
    398_610,
  ],
] as const;
// meta_ads.go's probed object tables: those a token containing "nopixels"
// may not read.
const META_ADS_PIXEL_TABLES = ["ads_pixels", "ads_pixel_stats"];
// meta_ads.go's metaAdsFromActions, in its order: a row of a breakdown
// carries each, then each by attribution window.
const META_ADS_PRODUCT_ACTIONS = [
  "purchases",
  "purchase_value",
  "add_to_cart",
  "initiate_checkout",
  "landing_page_views",
];
const META_ADS_WINDOW_COLUMNS = META_ADS_PRODUCT_ACTIONS.flatMap((m) =>
  ["1d_click", "7d_click", "28d_click", "1d_view"].map((w) => `${m}_${w}`),
);
// Who and which day every insights row is, as meta_ads.go's
// metaAdsIDColumns: account_month is the account and the day's month.
const META_ADS_ID_COLUMNS = [
  "account_id",
  "account_month",
  "date",
  "ad_id",
  "ad_set_id",
  "campaign_id",
];
const metaAdsObjects = [
  object(
    "ad_invoices",
    "invoice_node_id",
    [
      "invoice_node_id",
      "business_id",
      "ad_account_ids",
      "type",
      "account_id",
      "invoice_number",
      "invoice_date",
      "billing_period",
      "amount",
      "currency",
      "due_date",
      "amount_due",
      "amount_due_currency",
      "payment_status",
    ],
    2,
  ),
  object(
    "ad_accounts",
    "account_id",
    [
      "account_id",
      "name",
      "currency",
      "timezone_name",
      "timezone_offset_hours_utc",
      "account_status",
      "disable_reason",
      "business_id",
      "business_name",
      "amount_spent",
      "spend_cap",
      "created_time",
      "balance",
      "min_daily_budget",
    ],
    2,
  ),
  object(
    "campaigns",
    "campaign_id",
    [
      "campaign_id",
      "account_id",
      "name",
      "objective",
      "status",
      "configured_status",
      "effective_status",
      "buying_type",
      "bid_strategy",
      "daily_budget",
      "lifetime_budget",
      "budget_remaining",
      "spend_cap",
      "special_ad_categories",
      "start_time",
      "stop_time",
      "created_time",
      "updated_time",
      "special_ad_category",
      "smart_promotion_type",
      "source_campaign_id",
      "pacing_type",
      "issues_info",
    ],
    14,
  ),
  object(
    "ad_sets",
    "ad_set_id",
    [
      "ad_set_id",
      "campaign_id",
      "account_id",
      "name",
      "status",
      "effective_status",
      "optimization_goal",
      "billing_event",
      "bid_strategy",
      "bid_amount",
      "daily_budget",
      "lifetime_budget",
      "destination_type",
      "attribution_spec",
      "promoted_object",
      "targeting",
      "start_time",
      "end_time",
      "created_time",
      "updated_time",
      "configured_status",
      "budget_remaining",
      "daily_min_spend_target",
      "daily_spend_cap",
      "lifetime_min_spend_target",
      "lifetime_spend_cap",
      "is_dynamic_creative",
      "pacing_type",
      "learning_stage_info",
      "issues_info",
    ],
    38,
  ),
  object(
    "ads",
    "ad_id",
    [
      "ad_id",
      "ad_set_id",
      "campaign_id",
      "account_id",
      "creative_id",
      "name",
      "status",
      "configured_status",
      "effective_status",
      "created_time",
      "updated_time",
      "bid_amount",
      "conversion_domain",
      "source_ad_id",
      "preview_shareable_link",
      "ad_review_feedback",
      "issues_info",
    ],
    112,
  ),
  object(
    "ad_creatives",
    "creative_id",
    [
      "creative_id",
      "account_id",
      "name",
      "title",
      "body",
      "object_type",
      "call_to_action_type",
      "link_url",
      "url_tags",
      "image_url",
      "image_hash",
      "thumbnail_url",
      "video_id",
      "product_set_id",
      "effective_object_story_id",
      "instagram_permalink_url",
      "status",
      "object_story_spec",
      "asset_feed_spec",
    ],
    97,
  ),
  // meta_ads.go's account objects: a video, pixel, page or Instagram
  // account several ad accounts share is keyed by the account too.
  object(
    "ad_images",
    "image_id",
    [
      "image_id",
      "account_id",
      "hash",
      "name",
      "width",
      "height",
      "url_128",
      "permalink_url",
      "status",
      "created_time",
      "updated_time",
    ],
    214,
  ),
  object(
    "ad_videos",
    ["account_id", "video_id"],
    [
      "account_id",
      "video_id",
      "title",
      "length",
      "video_status",
      "created_time",
      "updated_time",
    ],
    38,
  ),
  object(
    "ads_pixels",
    ["account_id", "pixel_id"],
    [
      "account_id",
      "pixel_id",
      "name",
      "creation_time",
      "last_fired_time",
      "is_unavailable",
    ],
    2,
  ),
  object(
    "ads_pixel_stats",
    ["pixel_id", "aggregation", "start_time", "value"],
    ["pixel_id", "aggregation", "start_time", "value", "count"],
    1_176,
  ),
  object(
    "ad_labels",
    "label_id",
    ["label_id", "account_id", "name", "created_time", "updated_time"],
    9,
  ),
  object(
    "promoted_pages",
    ["account_id", "page_id"],
    ["account_id", "page_id", "name", "category", "is_published", "link"],
    2,
  ),
  object(
    "instagram_accounts",
    ["account_id", "instagram_account_id"],
    [
      "account_id",
      "instagram_account_id",
      "username",
      "is_published",
      "media_count",
    ],
    2,
  ),
  object(
    "product_catalogs",
    "catalog_id",
    [
      "catalog_id",
      "name",
      "vertical",
      "product_count",
      "business_id",
      "business_name",
    ],
    1,
  ),
  object(
    "product_items",
    "product_id",
    [
      "product_id",
      "catalog_id",
      "retailer_id",
      "retailer_product_group_id",
      "name",
      "brand",
      "availability",
      "condition",
      "visibility",
      "currency",
      "price",
      "sale_price",
      "url",
      "image_url",
    ],
    1_840,
  ),
  ...(
    [
      ["ad_insights_daily", [], 18_420],
      ["ad_insights_age_gender_daily", ["age", "gender"], 141_380],
      ["ad_insights_country_daily", ["country"], 52_310],
      [
        "ad_insights_placement_daily",
        ["publisher_platform", "platform_position"],
        96_840,
      ],
    ] as const
  ).map(([name, breakdowns, rows]) =>
    object(
      name,
      ["ad_id", "date", ...breakdowns],
      [
        ...META_ADS_ID_COLUMNS,
        ...breakdowns,
        // The names only the daily table carries, so a deleted ad, which
        // no object table lists, still reads by name.
        ...(breakdowns.length
          ? []
          : [
              "ad_name",
              "ad_set_name",
              "campaign_name",
              "objective",
              "optimization_goal",
              "attribution_setting",
              "quality_ranking",
              "engagement_rate_ranking",
              "conversion_rate_ranking",
            ]),
        "account_currency",
        "impressions",
        "clicks",
        "inline_link_clicks",
        "spend",
        "cpm",
        "cpc",
        "ctr",
        "purchases",
        "purchase_value",
        "add_to_cart",
        "initiate_checkout",
        "landing_page_views",
        ...(breakdowns.length ? META_ADS_WINDOW_COLUMNS : []),
        ...(breakdowns.length
          ? []
          : [
              "reach",
              "frequency",
              "outbound_clicks",
              "video_p25_watched",
              "video_p50_watched",
              "video_p75_watched",
              "video_p95_watched",
              "video_p100_watched",
              "video_thruplay_watched",
              "video_avg_time_watched",
              "unique_clicks",
              "unique_inline_link_clicks",
              "social_spend",
              "inline_post_engagement",
            ]),
      ],
      rows,
    ),
  ),
  object(
    "ad_actions_daily",
    ["ad_id", "date", "action_type"],
    [
      ...META_ADS_ID_COLUMNS,
      "action_type",
      "count",
      "value",
      ...["count", "value"].flatMap((m) =>
        ["1d_click", "7d_click", "28d_click", "1d_view"].map(
          (w) => `${m}_${w}`,
        ),
      ),
    ],
    88_060,
  ),
  // meta_ads.go's catalog product report: the metrics of a breakdown, the
  // ad set's attribution setting, and each action metric by window.
  object(
    "ad_insights_product_daily",
    ["ad_id", "date", "product_id"],
    [
      ...META_ADS_ID_COLUMNS,
      "product_id",
      "product_item_id",
      "attribution_setting",
      "account_currency",
      "impressions",
      "clicks",
      "inline_link_clicks",
      "spend",
      "cpm",
      "cpc",
      "ctr",
      ...META_ADS_PRODUCT_ACTIONS,
      ...META_ADS_WINDOW_COLUMNS,
    ],
    61_240,
  ),
  // meta_ads.go's more breakdowns, each a report of its own, as the
  // default breakdowns' tables.
  ...META_ADS_BREAKDOWN_OPTIONS.map(([, name, breakdowns, , rows]) =>
    object(
      name,
      ["ad_id", "date", ...breakdowns],
      [
        ...META_ADS_ID_COLUMNS,
        ...breakdowns,
        "account_currency",
        "impressions",
        "clicks",
        "inline_link_clicks",
        "spend",
        "cpm",
        "cpc",
        "ctr",
        ...META_ADS_PRODUCT_ACTIONS,
        ...META_ADS_WINDOW_COLUMNS,
      ],
      rows,
    ),
  ),
];
const metaAdsForeignKeys: Record<string, ConnectorForeignKey[]> = {
  ad_invoices: [fk("account_id", "ad_accounts")],
  campaigns: [fk("account_id", "ad_accounts")],
  ad_sets: [fk("campaign_id", "campaigns"), fk("account_id", "ad_accounts")],
  ads: [
    fk("ad_set_id", "ad_sets"),
    fk("campaign_id", "campaigns"),
    fk("creative_id", "ad_creatives"),
    fk("account_id", "ad_accounts"),
  ],
  ad_creatives: [fk("account_id", "ad_accounts")],
  ...Object.fromEntries(
    [
      "ad_images",
      "ad_videos",
      "ads_pixels",
      "ad_labels",
      "promoted_pages",
      "instagram_accounts",
    ].map((name) => [name, [fk("account_id", "ad_accounts")]]),
  ),
  product_items: [fk("catalog_id", "product_catalogs")],
  ...Object.fromEntries(
    metaAdsObjects
      .filter(
        (o) =>
          o.name.startsWith("ad_insights_") || o.name === "ad_actions_daily",
      )
      .map((o) => [
        o.name,
        [
          fk("ad_id", "ads"),
          fk("ad_set_id", "ad_sets"),
          fk("campaign_id", "campaigns"),
          fk("account_id", "ad_accounts"),
        ],
      ]),
  ),
};

/** A UTC day, YYYY-MM-DD. */
const utcDay = (d: Date) => d.toISOString().slice(0, 10);

/**
 * meta_ads.go's metaAdsServedFrom: the first of the first whole month Meta
 * still serves on `today` (`months` back, less 3 days).
 */
function metaAdsServedFrom(today: Date, months: number): string {
  const oldest = new Date(
    Date.UTC(
      today.getUTCFullYear(),
      today.getUTCMonth() - months,
      today.getUTCDate() + 3,
    ),
  );
  const first = new Date(
    Date.UTC(oldest.getUTCFullYear(), oldest.getUTCMonth(), 1),
  );
  if (first < oldest) first.setUTCMonth(first.getUTCMonth() + 1);
  return utcDay(first);
}

// meta_ads.go's Prepare: a token of 32 to 512 letters and digits, ad
// account ids as act_<digits> or <digits>, stored as digits, sorted and
// once each, a history start from 2010-01-01 to today, two years back
// when left empty, the choice of catalog product insights, kept only when
// made, with its months (2 to 37, kept only past 2), the more breakdowns,
// once each in the backend's order, and product catalog ids, sorted and
// once each.
function prepareMetaAds(
  raw: MetaAdsConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const token = String(raw.apiKey || "").trim();
  if (!/^[A-Za-z0-9]{32,512}$/.test(token))
    return invalid("enter a Meta system user access token");
  const ids: string[] = [];
  for (const id of (raw.adAccountIds || []).map((id) => String(id).trim())) {
    const digits = id.replace(/^act_/, "");
    if (!/^[0-9]{1,20}$/.test(digits))
      return invalid(
        `an ad account id is act_ and its digits, or the digits alone: ${JSON.stringify(id)} is neither`,
      );
    if (!ids.includes(digits)) ids.push(digits);
  }
  ids.sort();
  const now = new Date(),
    today = utcDay(now),
    historyStart =
      String(raw.historyStart || "").trim() ||
      utcDay(
        new Date(
          Date.UTC(
            now.getUTCFullYear() - 2,
            now.getUTCMonth(),
            now.getUTCDate(),
          ),
        ),
      );
  if (
    !/^\d{4}-\d{2}-\d{2}$/.test(historyStart) ||
    utcDay(new Date(historyStart + "T00:00:00Z")) !== historyStart
  )
    return invalid("the history start is a date, YYYY-MM-DD");
  if (historyStart < "2010-01-01" || historyStart > today)
    return invalid("the history start is a day from 2010-01-01 to today");
  const chosen = (raw.breakdowns || []).map((b) => String(b).trim());
  const unknown = chosen.find(
    (b) => !META_ADS_BREAKDOWN_OPTIONS.some(([option]) => option === b),
  );
  if (unknown !== undefined)
    return invalid(
      `${JSON.stringify(unknown)} is no breakdown this connector reads: choose region, device_platform, impression_device or hourly`,
    );
  const breakdowns = META_ADS_BREAKDOWN_OPTIONS.map(
    ([option]) => option,
  ).filter((option) => chosen.includes(option));
  const months = raw.productInsights ? Number(raw.productMonths) || 0 : 0;
  if (
    months &&
    months !== 2 &&
    !(months > 2 && months <= 37 && Number.isInteger(months))
  )
    return invalid("catalog product insights read 2 to 37 months");
  const catalogs: string[] = [];
  for (const id of (raw.catalogIds || []).map((id) => String(id).trim())) {
    if (!/^[0-9]{1,20}$/.test(id))
      return invalid(
        `a product catalog id is its digits: ${JSON.stringify(id)} isn't`,
      );
    if (!catalogs.includes(id)) catalogs.push(id);
  }
  catalogs.sort();
  return {
    kind: "meta_ads",
    settings: {
      metaAds: {
        ...(ids.length ? { adAccountIds: ids } : {}),
        historyStart,
        ...(raw.productInsights ? { productInsights: true } : {}),
        monthlyInvoices: raw.monthlyInvoices,
        ...(months > 2 ? { productMonths: months } : {}),
        ...(breakdowns.length ? { breakdowns } : {}),
        ...(catalogs.length ? { catalogIds: catalogs } : {}),
      },
    },
    secret: token,
    workspaceId,
  };
}

// meta_ads.go's Discover, in its words: a token containing "noperm" lacks
// ads_read, one containing "noaccount" is assigned no ad account (when
// none is named), and a named account the mock lacks can't be read. A
// history start before what Meta serves, and a token containing "devtier"
// (an app on the development access tier), warn. Catalog product insights
// are listed only when chosen; a test (not a sync's discovery, as the
// backend probes them only in a test) of a token containing "noproducts"
// then answers Meta's refusal of the product report. The more breakdowns
// are listed when chosen; a token containing "nopixels" may not read the
// pixels (unavailable with Meta's reason), and a chosen catalog the mock
// lacks fails the test, as the backend reads each.
function discoverMetaAds(
  s: MetaAdsConnectorConfig,
  secret: string,
  forSync: boolean,
): ConnectorDiscovery | SourceError {
  if (secret.includes("noperm"))
    return refused(
      "this access token lacks the ads_read permission; generate a new system user token with ads_read",
    );
  const named = s.adAccountIds || [];
  if (!named.length && secret.includes("noaccount"))
    return refused(
      "the system user is assigned no ad account; assign one in Business settings › Accounts › Ad accounts",
    );
  const lost = named.find((id) => !META_ADS_ACCOUNTS.includes(id));
  if (!lost && !forSync && s.productInsights && secret.includes("noproducts"))
    return refused(
      `Meta refused reading the catalog product insights of ad account act_${named[0] || META_ADS_ACCOUNTS[0]}: (#100) Param breakdowns[0] must be one of {age, gender, country, publisher_platform, platform_position}; turn off Catalog product insights to read the rest without them`,
    );
  if (lost)
    return refused(
      `the system user can't read ad account act_${lost}; assign it the account with View performance or Full control in Business settings › Accounts › Ad accounts`,
    );
  const catalogs = s.catalogIds || [];
  const missing = catalogs.find((id) => !META_ADS_CATALOGS.includes(id));
  if (missing)
    return refused(
      `the system user can't read product catalog ${missing}; assign it the catalog in Business settings › Data sources › Catalogs and generate its token with the catalog_management permission, or remove the catalog from this connector`,
    );
  const served = metaAdsServedFrom(new Date(), 37),
    hours = metaAdsServedFrom(new Date(), 13),
    warnings = [
      ...((s.historyStart || "") < served
        ? [
            `Meta serves insights only from ${served} on, so Foundry never reads the days before it; each day Foundry reads stays once Meta no longer serves it`,
          ]
        : []),
      ...(s.breakdowns?.includes("hourly") && (s.historyStart || "") < hours
        ? [
            `Meta serves insights by hour of day only from ${hours} on, so ad_insights_hourly never reads the days before it; each day Foundry reads stays once Meta no longer serves it`,
          ]
        : []),
      ...(s.productInsights && (s.productMonths || 0) > 2
        ? [metaAdsProductMonthsWarning(s)]
        : []),
      ...(secret.includes("devtier")
        ? [
            "this app has Meta's development access tier, whose low rate limit makes large accounts sync slowly; ask for standard access in the app's Marketing API settings",
          ]
        : []),
    ];
  const breakdowns = s.breakdowns || [];
  const listed = metaAdsObjects.filter(
    (o) =>
      (s.productInsights || o.name !== "ad_insights_product_daily") &&
      (s.monthlyInvoices || o.name !== "ad_invoices") &&
      (catalogs.length ||
        !["product_catalogs", "product_items"].includes(o.name)) &&
      META_ADS_BREAKDOWN_OPTIONS.every(
        ([option, table]) => table !== o.name || breakdowns.includes(option),
      ),
  );
  const pixels = secret.includes("nopixels"),
    reason =
      "Meta refused reading the ads pixels of ad account act_" +
      (named[0] || META_ADS_ACCOUNTS[0]) +
      ": (#200) Requires business_management permission to manage the object";
  const d = apiDiscovery(
    listed,
    {
      ...metaAdsForeignKeys,
      ...(catalogs.length
        ? {
            ad_insights_product_daily: [
              ...metaAdsForeignKeys.ad_insights_product_daily!,
              fk("product_item_id", "product_items", "product_id"),
            ],
          }
        : {}),
    },
    (name) => !pixels || !META_ADS_PIXEL_TABLES.includes(name),
    (name) =>
      name === "ads_pixel_stats"
        ? `it reads the ads pixels: ${reason}`
        : reason,
  );
  return warnings.length ? { ...d, warnings } : d;
}

// meta_ads.go's warning of a deeper catalog product window: the reports
// each daily full read builds, one a day from its first month's first.
function metaAdsProductMonthsWarning(s: MetaAdsConnectorConfig): string {
  const now = new Date(),
    months = s.productMonths || 2,
    first = utcDay(
      new Date(
        Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - (months - 1), 1),
      ),
    ),
    from = [first, s.historyStart || "", metaAdsServedFrom(now, 37)].sort()[2]!,
    days =
      Math.round(
        (Date.parse(utcDay(now) + "T00:00:00Z") -
          Date.parse(from + "T00:00:00Z")) /
          86_400_000,
      ) + 1;
  return `catalog product insights read ${months} months, one report a day: every daily full read builds ${days} reports for each ad account again, which can take hours; fewer months read faster`;
}

// ---------------------------------------------------------------- Google Ads

const GOOGLE_ADS_METRICS =
  "impressions clicks interactions cost_micros conversions conversions_value all_conversions all_conversions_value view_through_conversions";

// google_ads.go's tables: each keyed as the backend keys it, with
// customer_id first and a daily table's date and month after it. A link
// of two columns to one table (an ad's or a keyword's days) is its key to
// that table's two-column key.
const googleAdsTables: {
  name: string;
  key: string[];
  columns: string[];
  links: Record<string, string>;
  daily?: true;
  rows: number;
}[] = (
  [
    [
      "customers",
      ["customer_id"],
      "name currency_code time_zone manager test_account status auto_tagging_enabled manager_id optimization_score tracking_url_template final_url_suffix",
      {},
      false,
      3,
    ],
    [
      "campaigns",
      ["campaign_id"],
      "campaign_id name status serving_status primary_status channel_type channel_sub_type bidding_strategy_type start_date_time end_date_time budget_id budget_amount_micros bidding_strategy_id target_cpa_micros target_roas maximize_conversions_target_cpa_micros maximize_conversion_value_target_roas primary_status_reasons bidding_strategy_system_status ad_serving_optimization_status experiment_type payment_mode optimization_score tracking_url_template final_url_suffix target_google_search target_search_network target_content_network target_partner_search_network",
      {},
      false,
      14,
    ],
    [
      "ad_groups",
      ["ad_group_id"],
      "ad_group_id campaign_id name status type cpc_bid_micros primary_status primary_status_reasons ad_rotation_mode target_cpa_micros target_roas effective_target_cpa_micros effective_target_roas tracking_url_template final_url_suffix",
      { campaign_id: "campaigns" },
      false,
      41,
    ],
    [
      "asset_groups",
      ["asset_group_id"],
      "asset_group_id campaign_id name status primary_status ad_strength final_urls",
      { campaign_id: "campaigns" },
      false,
      7,
    ],
    [
      "ads",
      ["ad_group_id", "ad_id"],
      "ad_group_id ad_id campaign_id type name status ad_strength approval_status final_urls headlines descriptions primary_status primary_status_reasons",
      { ad_group_id: "ad_groups" },
      false,
      96,
    ],
    [
      "keywords",
      ["ad_group_id", "criterion_id"],
      "ad_group_id criterion_id campaign_id text match_type status negative cpc_bid_micros quality_score system_serving_status approval_status disapproval_reasons primary_status primary_status_reasons bid_modifier effective_cpc_bid_micros final_urls",
      { ad_group_id: "ad_groups" },
      false,
      318,
    ],
    [
      "conversion_actions",
      ["conversion_action_id"],
      "conversion_action_id name category type status primary_for_goal counting_type click_through_lookback_window_days default_value",
      {},
      false,
      6,
    ],
    [
      "labels",
      ["label_id"],
      "label_id name status description background_color",
      {},
      false,
      5,
    ],
    [
      "campaign_labels",
      ["campaign_id", "label_id"],
      "campaign_id label_id",
      { campaign_id: "campaigns", label_id: "labels" },
      false,
      9,
    ],
    [
      "ad_group_labels",
      ["ad_group_id", "label_id"],
      "ad_group_id label_id",
      { ad_group_id: "ad_groups", label_id: "labels" },
      false,
      17,
    ],
    [
      "ad_labels",
      ["ad_group_id", "ad_id", "label_id"],
      "ad_group_id ad_id label_id",
      { ad_group_id: "ads", ad_id: "ads", label_id: "labels" },
      false,
      22,
    ],
    [
      "keyword_labels",
      ["ad_group_id", "criterion_id", "label_id"],
      "ad_group_id criterion_id label_id",
      { ad_group_id: "keywords", criterion_id: "keywords", label_id: "labels" },
      false,
      40,
    ],
    [
      "assets",
      ["asset_id"],
      "asset_id name type text final_urls image_url youtube_video_id",
      {},
      false,
      64,
    ],
    [
      "campaign_assets",
      ["campaign_id", "asset_id", "field_type"],
      "campaign_id asset_id field_type status",
      { campaign_id: "campaigns", asset_id: "assets" },
      false,
      118,
    ],
    [
      "bidding_strategies",
      ["bidding_strategy_id"],
      "bidding_strategy_id name type status campaign_count target_cpa_micros target_roas maximize_conversions_target_cpa_micros maximize_conversion_value_target_roas",
      {},
      false,
      3,
    ],
    [
      "campaign_audiences",
      ["campaign_id", "criterion_id"],
      "campaign_id criterion_id type display_name status negative bid_modifier",
      { campaign_id: "campaigns" },
      false,
      21,
    ],
    [
      "recommendations",
      ["recommendation_id"],
      "recommendation_id type campaign_id ad_group_id dismissed base_impressions potential_impressions base_clicks potential_clicks base_cost_micros potential_cost_micros base_conversions potential_conversions base_conversions_value potential_conversions_value",
      {},
      false,
      12,
    ],
    [
      "campaign_budgets",
      ["budget_id", "date"],
      "budget_id name amount_micros total_amount_micros delivery_method period explicitly_shared status type reference_count",
      {},
      true,
      14,
    ],
    [
      "campaign_daily",
      ["campaign_id", "date"],
      `campaign_id ${GOOGLE_ADS_METRICS} search_impression_share search_top_impression_share search_absolute_top_impression_share search_budget_lost_impression_share search_rank_lost_impression_share content_impression_share content_budget_lost_impression_share content_rank_lost_impression_share`,
      { campaign_id: "campaigns" },
      true,
      5110,
    ],
    [
      "campaign_device_daily",
      ["campaign_id", "device", "date"],
      `campaign_id device ${GOOGLE_ADS_METRICS}`,
      { campaign_id: "campaigns" },
      true,
      15330,
    ],
    [
      "geographic_daily",
      [
        "campaign_id",
        "country_criterion_id",
        "location_type",
        "region_criterion_id",
        "date",
      ],
      `campaign_id country_criterion_id location_type region_criterion_id ${GOOGLE_ADS_METRICS}`,
      { campaign_id: "campaigns" },
      true,
      18640,
    ],
    [
      "campaign_audience_daily",
      ["campaign_id", "criterion_id", "date"],
      `campaign_id criterion_id ${GOOGLE_ADS_METRICS}`,
      { campaign_id: "campaign_audiences", criterion_id: "campaign_audiences" },
      true,
      1890,
    ],
    [
      "ad_group_daily",
      ["ad_group_id", "date"],
      `ad_group_id campaign_id ${GOOGLE_ADS_METRICS}`,
      { ad_group_id: "ad_groups" },
      true,
      14965,
    ],
    [
      "ad_daily",
      ["ad_group_id", "ad_id", "date"],
      `ad_group_id ad_id campaign_id ${GOOGLE_ADS_METRICS}`,
      { ad_group_id: "ads", ad_id: "ads" },
      true,
      31208,
    ],
    [
      "keyword_daily",
      ["ad_group_id", "criterion_id", "date"],
      `ad_group_id criterion_id campaign_id ${GOOGLE_ADS_METRICS}`,
      { ad_group_id: "keywords", criterion_id: "keywords" },
      true,
      87344,
    ],
    [
      "search_terms_daily",
      [
        "ad_group_id",
        "keyword_criterion_id",
        "search_term",
        "match_type",
        "date",
      ],
      "ad_group_id keyword_criterion_id search_term match_type campaign_id keyword_text status impressions clicks cost_micros conversions conversions_value",
      { ad_group_id: "ad_groups" },
      true,
      48211,
    ],
    [
      "pmax_search_terms_daily",
      ["campaign_id", "search_term", "date"],
      "campaign_id search_term impressions clicks cost_micros conversions conversions_value",
      { campaign_id: "campaigns" },
      true,
      9022,
    ],
    [
      "shopping_product_daily",
      ["campaign_id", "ad_group_id", "product_item_id", "date"],
      "campaign_id ad_group_id product_item_id impressions clicks cost_micros conversions conversions_value",
      { campaign_id: "campaigns", ad_group_id: "ad_groups" },
      true,
      26530,
    ],
    [
      "conversions_daily",
      ["campaign_id", "conversion_action_id", "date"],
      "campaign_id conversion_action_id conversions conversions_value all_conversions all_conversions_value conversions_by_conversion_date",
      { campaign_id: "campaigns", conversion_action_id: "conversion_actions" },
      true,
      7402,
    ],
    [
      "clicks",
      ["gclid_sha256", "date"],
      "gclid_sha256 campaign_id ad_group_id ad_id keyword_criterion_id clicks",
      { campaign_id: "campaigns" },
      true,
      21470,
    ],
    [
      "change_events",
      ["event_id", "date"],
      "event_id changed_at resource_type resource_id operation client_type campaign_id ad_group_id changed_fields",
      {},
      true,
      412,
    ],
  ] as const
).map(([name, key, columns, links, daily, rows]) => ({
  name,
  key: [...key],
  columns: [
    "customer_id",
    ...(daily ? ["date", "month"] : []),
    ...columns.split(" "),
  ].filter((c, i, all) => all.indexOf(c) === i),
  links: { customer_id: "customers", ...links },
  ...(daily ? { daily: true as const } : {}),
  rows,
}));

// The accounts a mock credential reaches (the header's words).
const GOOGLE_ADS_MANAGER = "1111111111",
  GOOGLE_ADS_DIRECT = "2222222222",
  GOOGLE_ADS_CLIENTS: Record<string, boolean> = {
    "3333333333": true,
    "4444444444": true,
    "5555555555": false,
  };

/** A customer ID as Google Ads shows it, as google_ads.go's googleAdsShown. */
const googleAdsShown = (id: string) =>
  id.replace(/^(\d{3})(\d{3})(\d{4})$/, "$1-$2-$3");

/** UTC day `months` and `days` from today, as Go's AddDate on the day. */
const googleAdsDayFrom = (years: number, months: number, days: number) => {
  const now = new Date();
  return new Date(
    Date.UTC(
      now.getUTCFullYear() + years,
      now.getUTCMonth() + months,
      now.getUTCDate() + days,
    ),
  )
    .toISOString()
    .slice(0, 10);
};

/** The credential the secret holds: its type, or undefined when it is none. */
function googleAdsAuth(
  secret: string,
):
  | { type: "service_account" | "authorized_user"; clientId: string }
  | undefined {
  if (serviceAccount(secret)) return { type: "service_account", clientId: "" };
  try {
    const k = JSON.parse(secret) as Record<string, unknown>;
    const part = (f: string) =>
      typeof k[f] === "string" ? String(k[f]).trim() : "";
    return k?.type === "authorized_user" &&
      part("client_id") &&
      part("client_secret") &&
      part("refresh_token")
      ? { type: "authorized_user", clientId: part("client_id") }
      : undefined;
  } catch {
    return undefined;
  }
}

// google_ads.go's Prepare: the credential's shape, customer IDs without
// their hyphens and spaces (10 digits, sorted, once each, at most 50), and
// the first day of history (two years back when blank).
function prepareGoogleAds(
  raw: GoogleAdsConnectorConfig & Record<string, unknown>,
  workspaceId: string,
): Source | SourceError {
  const secret = String(raw.credentialsJson || "").trim();
  if (!googleAdsAuth(secret))
    return invalid(
      "paste a service account's JSON key, or the OAuth client ID, client secret and refresh token (authorized-user JSON)",
    );
  const known = new Set([
    "credentialsJson",
    "loginCustomerId",
    "customerIds",
    "historyStart",
    "recentDays",
  ]);
  if (Object.keys(raw).some((k) => !known.has(k)))
    return invalid(
      "this connector takes only its credential, its login customer ID, its account IDs, the first day of history to keep and the days of detailed reports to keep",
    );
  // 90, the default, is stored as none.
  const recentDays = Number(raw.recentDays || 0);
  if (
    recentDays &&
    (!Number.isInteger(recentDays) || recentDays < 30 || recentDays > 1130)
  )
    return invalid("keep between 30 and 1130 days of the detailed reports");
  const id = (text: string, blank: boolean): string | SourceError => {
    const typed = String(text).trim(),
      digits = typed.replace(/[- ]/g, "");
    if (!digits && blank) return "";
    return /^\d{10}$/.test(digits)
      ? digits
      : invalid(
          `a Google Ads customer ID is 10 digits, such as 123-456-7890: ${JSON.stringify(typed)} is not one`,
        );
  };
  const login = id(raw.loginCustomerId || "", true);
  if (typeof login !== "string") return login;
  const ids: string[] = [];
  for (const text of raw.customerIds || []) {
    const one = id(text, false);
    if (typeof one !== "string") return one;
    ids.push(one);
  }
  const customerIds = [...new Set(ids)].sort();
  if (customerIds.length > 50)
    return invalid("choose at most 50 Google Ads accounts");
  const today = googleAdsDayFrom(0, 0, 0),
    typed = String(raw.historyStart || "").trim();
  let historyStart = typed || googleAdsDayFrom(-2, 0, 0);
  if (typed) {
    const day = /^(\d{4})-(\d{2})-(\d{2})$/.exec(typed),
      at = day && new Date(`${typed}T00:00:00Z`);
    if (
      !day ||
      !at ||
      Number.isNaN(at.getTime()) ||
      at.toISOString().slice(0, 10) !== typed
    )
      return invalid("enter the first day of history as YYYY-MM-DD");
    if (typed < "2000-01-01" || typed > today)
      return invalid(
        "the first day of history must be between 2000-01-01 and today",
      );
    historyStart = typed;
  }
  return {
    kind: "google_ads",
    settings: {
      googleAds: {
        ...(login ? { loginCustomerId: login } : {}),
        ...(customerIds.length ? { customerIds } : {}),
        historyStart,
        ...(recentDays && recentDays !== 90 ? { recentDays } : {}),
      },
    },
    secret,
    workspaceId,
  };
}

// google_ads.go's Discover, in its words: the credential (the header's
// trigger words), then the accounts read, stored when none were chosen,
// then every table, with the warnings a test gives.
function discoverGoogleAds(
  s: GoogleAdsConnectorConfig,
  secret: string,
  forSync: boolean,
): { discovery: ConnectorDiscovery; settings: ConnectorConfig } | SourceError {
  const project = "the Google Cloud project of this credential";
  if (secret.includes("bad"))
    return {
      ...refused(
        googleAdsAuth(secret)?.type === "authorized_user"
          ? "Google rejected the refresh token: it was revoked, went unused for six months, came from an OAuth app still in Testing (those last 7 days), or ran past a Google Workspace admin's session length for Google Cloud services (1 to 24 hours, for a token with the cloud-platform scope); create a new refresh token, or use a service account key"
          : "Google rejected this service account key: the key, or its service account, was deleted or disabled; create a new JSON key and paste it",
      ),
      rejected: true,
    };
  if (secret.includes("apioff"))
    return refused(
      `enable the Google Ads API in ${project} (APIs & Services › Library › Google Ads API)`,
    );
  if (secret.includes("testaccess"))
    return refused(
      `${project} has Test access to the Google Ads API only; apply for Explorer access on its Google Ads API page in Cloud Console`,
    );
  if (secret.includes("noaccounts"))
    return refused(
      "this Google account or service account is a user of no Google Ads account; add it under Admin › Access and security in Google Ads",
    );
  const login = s.loginCustomerId || "",
    chosen = s.customerIds || [];
  if (login && login !== GOOGLE_ADS_MANAGER && login !== GOOGLE_ADS_DIRECT)
    return refused(
      `${googleAdsShown(login)} is not an account this credential is a user of; use the manager account it was added to`,
    );
  // Each account's enabled state, and whether it is a manager.
  const known: Record<string, { enabled: boolean; manager: boolean }> =
    login === GOOGLE_ADS_MANAGER
      ? Object.fromEntries(
          Object.entries(GOOGLE_ADS_CLIENTS).map(([id, enabled]) => [
            id,
            { enabled, manager: false },
          ]),
        )
      : {
          [GOOGLE_ADS_MANAGER]: { enabled: true, manager: true },
          [GOOGLE_ADS_DIRECT]: { enabled: true, manager: false },
        };
  for (const id of chosen) {
    const a = known[id];
    if (!a && login)
      return refused(
        `the credential can't reach Google Ads account ${googleAdsShown(id)} through manager account ${googleAdsShown(login)}; check the account IDs and the login customer ID`,
      );
    if (!a)
      return refused(
        `the credential can't read Google Ads account ${googleAdsShown(id)}; set the manager account (login customer ID) it reaches ${googleAdsShown(id)} through, or add the credential to the account`,
      );
    if (a.manager)
      return invalid(
        `${googleAdsShown(id)} is a manager account: set it as the login customer ID and choose the client accounts under it`,
      );
    if (!a.enabled)
      return refused(
        `Google Ads account ${googleAdsShown(id)} is cancelled or not set up; remove it from the accounts`,
      );
  }
  const customerIds = chosen.length
    ? chosen
    : Object.entries(known)
        .filter(([, a]) => a.enabled && !a.manager)
        .map(([id]) => id)
        .sort();
  const floor = googleAdsDayFrom(0, -37, 2),
    warnings = forSync
      ? []
      : [
          ...((s.historyStart || "") < floor
            ? [
                `Google Ads keeps daily data for 37 months: days before ${floor} can't be read, and are kept only from earlier syncs`,
              ]
            : []),
          ...(secret.includes("sandbox")
            ? [
                "Google Ads test accounts serve no ads, so their reports have no metrics",
              ]
            : []),
        ];
  return {
    discovery: {
      tables: googleAdsTables.map((t) => ({
        name: t.name,
        columns: t.columns.map((name) => ({ name })),
        primaryKey: t.key,
        foreignKeys: Object.entries(t.links).map(([column, table]) => ({
          column,
          referencedTable: table,
          referencedColumn: column,
        })),
      })),
      ...(warnings.length ? { warnings } : {}),
    },
    settings: { googleAds: { ...s, customerIds } },
  };
}

// ---------------------------------------------------------------- Amazon

// amazon_seller.go's regions and their marketplaces, by id.
const AMAZON_MARKETPLACES: Record<string, Record<string, string>> = {
  na: {
    A2EUQ1WTGCTBG2: "CA",
    ATVPDKIKX0DER: "US",
    A1AM78C64UM0Y8: "MX",
    A2Q3Y263D00KWC: "BR",
  },
  eu: {
    A28R8C7NBKEWEA: "IE",
    A1RKKUPIHCS9HS: "ES",
    A1F83G8C2ARO7P: "UK",
    A13V1IB3VIYZZH: "FR",
    AMEN7PMS3EDWL: "BE",
    A1805IZSGTT6HS: "NL",
    A1PA6795UKMFR9: "DE",
    APJ6JRA9NG5V4: "IT",
    A2NODRKZP88ZB9: "SE",
    AE08WJ6YKNBMC: "ZA",
    A1C3SOZRARQ6R3: "PL",
    ARBP9OOSHTCHU: "EG",
    A33AVAJ2PDY3EV: "TR",
    A17E79C6D8DWNP: "SA",
    A2VIGQ35RCS4UG: "AE",
    A21TJRUUN4KGV: "IN",
  },
  fe: { A19VAU5U5O7RUS: "SG", A39IBJ37TRP1C6: "AU", A1VC38T7YXB528: "JP" },
};
// The marketplaces the mock's seller sells in, by region.
const amazonSells: Record<string, string[]> = {
  na: ["A2EUQ1WTGCTBG2", "ATVPDKIKX0DER"],
  eu: [
    "A13V1IB3VIYZZH",
    "A1F83G8C2ARO7P",
    "A1PA6795UKMFR9",
    "A1RKKUPIHCS9HS",
    "APJ6JRA9NG5V4",
  ],
  fe: ["A1VC38T7YXB528"],
};
const AMAZON_FINANCE = "Finance and Accounting",
  AMAZON_ORDERS = "Inventory and Order Tracking",
  AMAZON_FULFILLMENT = "Amazon Fulfillment",
  AMAZON_PRICING = "Pricing",
  AMAZON_LISTING = "Product Listing",
  AMAZON_BRAND = "Brand Analytics",
  AMAZON_INSIGHTS = "Selling Partner Insights",
  AMAZON_TAX = "Tax Invoicing";
// amazon_seller.go's tables: key, the roles any one of which reads them,
// the report window a full read asks a report for (days), rows a
// marketplace, and for an optional one how a report stream covers time
// (dated: a report a month; snapshot: one report; none: no report).
const amazonTables: {
  name: string;
  key: string[];
  roles: string[];
  windowDays?: number;
  rows: number;
  optional?: "dated" | "snapshot" | "none";
}[] = [
  { name: "marketplaces", key: ["marketplace_id"], roles: [], rows: 1 },
  {
    name: "order_items",
    key: ["amazon_order_id", "sku", "line"],
    roles: [AMAZON_ORDERS, AMAZON_FULFILLMENT, AMAZON_PRICING],
    windowDays: 30,
    rows: 2140,
  },
  {
    name: "transactions",
    key: ["transaction_id", "line"],
    roles: [AMAZON_FINANCE],
    rows: 3920,
  },
  {
    name: "transaction_breakdowns",
    key: ["transaction_id", "line", "breakdown"],
    roles: [AMAZON_FINANCE],
    rows: 15680,
    optional: "none",
  },
  {
    name: "financial_event_groups",
    key: ["financial_event_group_id"],
    roles: [AMAZON_FINANCE],
    rows: 52,
  },
  {
    name: "settlement_lines",
    key: ["settlement_id", "line"],
    roles: [AMAZON_FINANCE],
    rows: 610,
  },
  {
    name: "fba_inventory",
    key: ["marketplace_id", "seller_sku"],
    roles: [AMAZON_FULFILLMENT],
    rows: 84,
  },
  {
    name: "listings",
    key: ["marketplace_id", "seller_sku"],
    roles: [AMAZON_LISTING, AMAZON_ORDERS, AMAZON_PRICING],
    rows: 96,
  },
  {
    name: "catalog_items",
    key: ["marketplace_id", "asin"],
    roles: [AMAZON_LISTING],
    rows: 90,
  },
  {
    name: "fba_returns",
    key: ["order_id", "sku", "license_plate_number", "return_date"],
    roles: [AMAZON_FULFILLMENT, AMAZON_PRICING],
    windowDays: 30,
    rows: 71,
  },
  {
    name: "merchant_returns",
    key: ["order_id", "amazon_rma_id", "order_item_id"],
    roles: [AMAZON_ORDERS],
    windowDays: 60,
    rows: 12,
  },
  {
    name: "sales_traffic_daily",
    key: ["marketplace_id", "date"],
    roles: [AMAZON_BRAND],
    rows: 730,
  },
  {
    name: "sales_traffic_asin_daily",
    key: ["marketplace_id", "date", "asin"],
    roles: [AMAZON_BRAND],
    rows: 18200,
  },
  ...(
    [
      ["fba_fee_estimates", ["sku", "amazon_store"], "snapshot", 96],
      [
        "fba_inventory_ledger",
        ["date", "location", "fnsku", "msku", "disposition", "store"],
        "dated",
        4500,
      ],
      ["storage_fees", ["month", "fnsku", "fulfillment_center"], "dated", 240],
      [
        "long_term_storage_fees",
        ["month", "sku", "fnsku", "country", "surcharge_age_tier"],
        "dated",
        36,
      ],
      [
        "storage_overage_fees",
        ["month", "country_code", "storage_type"],
        "dated",
        3,
      ],
      ["reimbursements", ["reimbursement_id", "sku", "fnsku"], "dated", 18],
      [
        "removal_orders",
        ["order_id", "sku", "fnsku", "disposition"],
        "dated",
        9,
      ],
      [
        "removal_shipments",
        [
          "order_id",
          "sku",
          "fnsku",
          "disposition",
          "shipment_date",
          "tracking_number",
        ],
        "dated",
        7,
      ],
      ["stranded_inventory", ["sku", "fnsku"], "snapshot", 4],
      ["replacements", ["replacement_amazon_order_id", "sku"], "dated", 5],
    ] as const
  ).map(([name, key, optional, rows]) => ({
    name,
    key: [...key],
    roles: [AMAZON_FULFILLMENT],
    rows,
    optional,
  })),
  {
    name: "seller_feedback",
    key: ["order_id", "date"],
    roles: [AMAZON_INSIGHTS],
    rows: 22,
    optional: "dated",
  },
  {
    name: "seller_performance",
    key: ["marketplace_id", "metric", "fulfillment_channel"],
    roles: [AMAZON_INSIGHTS],
    rows: 14,
    optional: "snapshot",
  },
  {
    name: "vat_transactions",
    key: [
      "activity_transaction_id",
      "transaction_type",
      "transaction_event_id",
      "seller_sku",
    ],
    roles: [AMAZON_TAX],
    rows: 2600,
    optional: "dated",
  },
];
// amazon_seller_vat.go's stores with a VAT report.
const AMAZON_VAT_COUNTRIES = "AE BE DE ES FR IE IT NL PL SA SE UK".split(" ");
// amazon_seller_streams.go's report months: a dated stream's full read
// asks for 3 unless chosen, at most 18.
const AMAZON_REPORT_MONTHS = 3,
  AMAZON_MAX_REPORT_MONTHS = 18;
const amazonForeignKeys: Record<string, ConnectorForeignKey[]> = {
  ...Object.fromEntries(
    [
      "order_items",
      "fba_inventory",
      "listings",
      "catalog_items",
      "sales_traffic_daily",
      "sales_traffic_asin_daily",
      "transaction_breakdowns",
      "seller_performance",
    ].map((t) => [
      t,
      [
        {
          column: "marketplace_id",
          referencedTable: "marketplaces",
          referencedColumn: "marketplace_id",
        },
      ],
    ]),
  ),
  transactions: [
    {
      column: "financial_event_group_id",
      referencedTable: "financial_event_groups",
      referencedColumn: "financial_event_group_id",
    },
  ],
};

// amazon_seller.go's amazonLacks.
function amazonLacks(roles: string[]) {
  const fix =
    ": add it to the app in Seller Central, authorize the app again and enter the new refresh token";
  return roles.length === 1
    ? `the app lacks the ${roles[0]} role${fix}`
    : `the app has none of the roles ${roles.slice(0, -1).join(", ")} or ${roles.at(-1)}${fix.replace("add it", "add one")}`;
}

const utcMidnight = (d: Date) =>
  new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate()));
const isoDay = (d: Date) => d.toISOString().slice(0, 10);
const yearsBack = (d: Date, years: number) => {
  const out = new Date(d);
  out.setUTCFullYear(out.getUTCFullYear() - years);
  return out;
};

// amazon_seller.go's Prepare and amazonSecretOf, in their words; the
// secret is stored as their JSON, as AmazonSellerSecret seals it.
function prepareAmazonSeller(
  raw: AmazonSellerConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const region = String(raw.region || "")
    .trim()
    .toLowerCase();
  const table = AMAZON_MARKETPLACES[region];
  if (!table)
    return invalid(
      "choose the region you sell in: na (North America and Brazil), eu (Europe, Middle East, India and Africa) or fe (Far East)",
    );
  const clientId = String(raw.clientId || "").trim(),
    prefix = "amzn1.application-oa2-client.";
  if (
    clientId.startsWith("amzn1.sp.solution.") ||
    clientId.startsWith("amzn1.sellerapps.app.")
  )
    return invalid(
      "that is the app's ID; copy the LWA client identifier under View LWA credentials (amzn1.application-oa2-client.…)",
    );
  if (!clientId.startsWith(prefix) || clientId.length === prefix.length)
    return invalid(
      "enter the app's LWA client identifier (amzn1.application-oa2-client.…)",
    );
  const ids: string[] = [];
  for (const raw_ of raw.marketplaceIds || []) {
    const id = raw_.trim().toUpperCase();
    if (!table[id])
      return invalid(`"${id}" is not a marketplace of the ${region} region`);
    ids.push(id);
  }
  const marketplaceIds = [...new Set(ids)].sort();
  const optional = amazonTables.filter((t) => t.optional).map((t) => t.name);
  const chosen = (raw.extraTables || []).map((t) => String(t).trim());
  const unknown = chosen.find((t) => !optional.includes(t));
  if (unknown !== undefined)
    return invalid(
      `${JSON.stringify(unknown)} is no table this connector can add: choose ${optional.slice(0, -1).join(", ")} or ${optional.at(-1)}`,
    );
  const extraTables = optional.filter((t) => chosen.includes(t));
  const dated = amazonTables.some(
    (t) => t.optional === "dated" && extraTables.includes(t.name),
  );
  const months = Number(raw.reportMonths) || 0;
  if (
    months &&
    !(
      Number.isInteger(months) &&
      months >= 1 &&
      months <= AMAZON_MAX_REPORT_MONTHS
    )
  )
    return invalid(
      `the report streams read 1 to ${AMAZON_MAX_REPORT_MONTHS} months back`,
    );
  const reportMonths = dated && months !== AMAZON_REPORT_MONTHS ? months : 0;
  const today = utcMidnight(new Date());
  let historyStart = String(raw.historyStart || "").trim();
  if (!historyStart) historyStart = isoDay(yearsBack(today, 2));
  else {
    const start = new Date(historyStart + "T00:00:00Z");
    if (
      !/^\d{4}-\d{2}-\d{2}$/.test(historyStart) ||
      isNaN(start.getTime()) ||
      isoDay(start) !== historyStart
    )
      return invalid("enter the history start as a date, YYYY-MM-DD");
    if (start > today)
      return invalid("the history start can't be in the future");
    if (historyStart < "2015-01-01")
      return invalid("the history start can't be before 2015-01-01");
  }
  const clientSecret = String(raw.clientSecret || "").trim(),
    refreshToken = String(raw.refreshToken || "").trim();
  if (!clientSecret || !refreshToken)
    return invalid(
      !clientSecret && !refreshToken
        ? "enter the app's client secret and the refresh token"
        : "enter the client secret and the refresh token together: a change to either needs both",
    );
  if (
    !clientSecret.startsWith("amzn1.oa2-cs.v1.") ||
    clientSecret === "amzn1.oa2-cs.v1."
  )
    return invalid(
      "enter the app's LWA client secret (amzn1.oa2-cs.v1.…), under View LWA credentials",
    );
  if (!refreshToken.startsWith("Atzr|") || refreshToken === "Atzr|")
    return invalid(
      "enter the refresh token Seller Central shows when you authorize the app (Atzr|…)",
    );
  return {
    kind: "amazon_seller",
    settings: {
      amazonSeller: {
        region,
        ...(marketplaceIds.length ? { marketplaceIds } : {}),
        clientId,
        historyStart,
        ...(extraTables.length ? { extraTables } : {}),
        ...(reportMonths ? { reportMonths } : {}),
      },
    },
    secret: JSON.stringify({
      client_secret: clientSecret,
      refresh_token: refreshToken,
    }),
    workspaceId,
  };
}

/** The stored Amazon pair, as the form's fields name them. */
export function amazonSecretPair(secret: string) {
  try {
    const p = JSON.parse(secret) as {
      client_secret?: string;
      refresh_token?: string;
    };
    return {
      clientSecret: p.client_secret || "",
      refreshToken: p.refresh_token || "",
    };
  } catch {
    return { clientSecret: "", refreshToken: "" };
  }
}

// amazon_seller.go's Discover and amazonWarnings, in their words.
function discoverAmazonSeller(
  s: AmazonSellerConnectorConfig,
  secret: string,
  forSync: boolean,
): ConnectorDiscovery | SourceError {
  const { clientSecret, refreshToken } = amazonSecretPair(secret);
  if (refreshToken.includes("bad"))
    return {
      ...refused(
        "Amazon rejected the refresh token; authorize the app again in Seller Central › Apps and Services › Develop Apps and enter the new token with the client secret",
      ),
      rejected: true,
    };
  if (clientSecret.includes("expired"))
    return {
      ...refused(
        "Amazon rejected the app's client id or secret. Amazon requires a new client secret every 180 days: rotate it under View LWA credentials and enter it here with the refresh token",
      ),
      rejected: true,
    };
  const region = s.region || "",
    sells = amazonSells[region] || [];
  for (const id of s.marketplaceIds || [])
    if (!sells.includes(id))
      return refused(
        `the seller doesn't sell in marketplace ${id} (${AMAZON_MARKETPLACES[region]?.[id]}); choose another`,
      );
  const lacks = new Set([
    ...(refreshToken.includes("nofinance") ? [AMAZON_FINANCE] : []),
    ...(refreshToken.includes("nobrand") ? [AMAZON_BRAND] : []),
    ...(refreshToken.includes("noinsights") ? [AMAZON_INSIGHTS] : []),
    ...(refreshToken.includes("notax") ? [AMAZON_TAX] : []),
  ]);
  const markets = s.marketplaceIds?.length ? s.marketplaceIds : sells,
    // amazon_seller_streams.go's replacementsServed and
    // amazon_seller_vat.go's vatServed.
    unserved: Record<string, string> = {
      ...(region === "na" || markets.includes("A21TJRUUN4KGV")
        ? {}
        : {
            replacements:
              "Amazon reports replacements only in North America and India",
          }),
      ...(markets.some((id) =>
        AMAZON_VAT_COUNTRIES.includes(AMAZON_MARKETPLACES[region]?.[id] || ""),
      )
        ? {}
        : {
            vat_transactions:
              "Amazon reports VAT transactions only for Belgium, France, Germany, Ireland, Italy, the Netherlands, Poland, Spain, Sweden, the UK, Saudi Arabia and the UAE",
          }),
    };
  const offered = amazonTables.filter(
    (t) => !t.optional || (s.extraTables || []).includes(t.name),
  );
  const readable = (t: (typeof amazonTables)[number]) =>
    !unserved[t.name] &&
    (!t.roles.length || t.roles.some((r) => !lacks.has(r)));
  const ok = new Set(offered.filter(readable).map((t) => t.name));
  const d = apiDiscovery(
    offered.map((t) => object(t.name, t.key, [], t.rows)),
    amazonForeignKeys,
    (name) => ok.has(name),
    (name) =>
      unserved[name] ||
      amazonLacks(amazonTables.find((t) => t.name === name)!.roles),
  );
  if (forSync) return d;
  const now = new Date(),
    start = new Date((s.historyStart || "") + "T00:00:00Z"),
    warnings: string[] = [];
  if (
    start < yearsBack(utcMidnight(now), 2) &&
    (ok.has("transactions") ||
      ok.has("financial_event_groups") ||
      ok.has("sales_traffic_daily") ||
      ok.has("settlement_lines"))
  )
    warnings.push(
      "Amazon serves transactions, payouts and sales and traffic for the last 2 years and settlement reports for the last 90 days, whatever the history start; what earlier syncs read before then is kept, and orders older than 2 years come from Amazon's archived-orders report",
    );
  // amazonFirstReadWarning: a report a window of each windowed report
  // table, one a marketplace for listings and catalog items, seven for
  // settlements, a month of its last report months for a dated stream
  // (none before the history start's month; the VAT report's end 3 days
  // back and are at least 2) and one for a snapshot, at one a minute after
  // a burst of 15.
  const days = Math.floor((now.getTime() - start.getTime()) / 86400000) + 1,
    monthOf = (d: Date) => d.getUTCFullYear() * 12 + d.getUTCMonth(),
    chosen = s.reportMonths || AMAZON_REPORT_MONTHS,
    vatDay = new Date(now.getTime() - 4 * 86400000),
    streamMonths = (t: string) =>
      t === "vat_transactions"
        ? Math.max(
            0,
            Math.min(Math.max(chosen, 2), monthOf(vatDay) - monthOf(start) + 1),
          )
        : Math.min(chosen, monthOf(now) - monthOf(start) + 1);
  let reports = 0;
  for (const t of amazonTables) {
    if (!ok.has(t.name)) continue;
    if (t.optional === "dated") reports += streamMonths(t.name);
    else if (t.optional === "snapshot") reports += 1;
    else if (t.windowDays) reports += Math.ceil(days / t.windowDays);
    else if (t.name === "listings" || t.name === "catalog_items")
      reports += markets.length;
    else if (t.name === "settlement_lines") reports += 7 * markets.length;
  }
  const minutes = Math.max(reports - 15, 0) + 10;
  if (minutes >= 100)
    warnings.push(
      `a full read asks Amazon for about ${reports} reports, which takes about ${(minutes / 60).toFixed(1)} hours at Amazon's pace of one a minute: longer than one 2-hour sync attempt, so it may never finish. Choose a later history start, or on a local install raise foundry.sync.timeout`,
    );
  return warnings.length ? { ...d, warnings } : d;
}

// ---------------------------------------------------------------- eBay

// ebay.go's tables, in ebayTables' order, with the columns its rows write
// and the scope (after ebayScopePrefix) the read that fills them needs.
const EBAY_SCOPE_PREFIX = "https://api.ebay.com/oauth/api_scope/";
const ebayTables: (ApiObject & { scope: string })[] = (
  [
    [
      "orders",
      ["order_id"],
      "sell.fulfillment.readonly",
      1840,
      [
        "order_id",
        "created_at",
        "last_modified_at",
        "order_fulfillment_status",
        "order_payment_status",
        "currency",
        "total",
        "total_due_seller",
        "total_due_seller_currency",
        "total_marketplace_fee",
        "total_marketplace_fee_currency",
        "ship_to_country",
      ],
    ],
    [
      "order_line_items",
      ["line_item_id"],
      "sell.fulfillment.readonly",
      2310,
      [
        "line_item_id",
        "order_id",
        "order_created_at",
        "legacy_item_id",
        "sku",
        "title",
        "quantity",
        "currency",
        "total",
      ],
    ],
    [
      "shipping_fulfillments",
      ["order_id", "fulfillment_id"],
      "sell.fulfillment.readonly",
      212,
      [
        "order_id",
        "fulfillment_id",
        "order_created_at",
        "shipped_at",
        "shipping_carrier_code",
        "shipment_tracking_number",
      ],
    ],
    [
      "shipping_fulfillment_line_items",
      ["order_id", "fulfillment_id", "line_item_id"],
      "sell.fulfillment.readonly",
      268,
      ["order_id", "fulfillment_id", "line_item_id", "order_created_at"],
    ],
    [
      "payment_disputes",
      ["payment_dispute_id"],
      "sell.payment.dispute",
      9,
      [
        "payment_dispute_id",
        "order_id",
        "status",
        "reason",
        "open_date",
        "closed_date",
        "amount",
        "currency",
      ],
    ],
    [
      "transactions",
      ["transaction_key"],
      "sell.finances",
      4120,
      [
        "transaction_key",
        "transaction_id",
        "transaction_type",
        "transaction_status",
        "transaction_date",
        "booking_entry",
        "amount",
        "currency",
        "order_id",
        "payout_id",
      ],
    ],
    [
      "transaction_fees",
      ["transaction_key", "line_item_id", "fee_index"],
      "sell.finances",
      5480,
      [
        "transaction_key",
        "transaction_id",
        "transaction_type",
        "transaction_date",
        "line_item_id",
        "fee_index",
        "kind",
        "fee_type",
        "amount",
        "currency",
      ],
    ],
    [
      "payouts",
      ["payout_id"],
      "sell.finances",
      104,
      [
        "payout_id",
        "payout_status",
        "payout_date",
        "amount",
        "currency",
        "transaction_count",
      ],
    ],
    [
      "seller_funds",
      ["user_id"],
      "sell.finances",
      1,
      [
        "user_id",
        "total_funds",
        "processing_funds",
        "available_funds",
        "funds_on_hold",
        "currency",
      ],
    ],
    [
      "returns",
      ["return_id"],
      "sell.return.read",
      46,
      [
        "return_id",
        "order_id",
        "requested_at",
        "closed_at",
        "requester",
        "status",
      ],
    ],
    [
      "return_line_items",
      ["return_line_item_id"],
      "sell.return.read",
      48,
      [
        "return_line_item_id",
        "return_id",
        "line_item_id",
        "order_id",
        "requested_quantity",
        "reason",
      ],
    ],
    [
      "cancellations",
      ["cancellation_id"],
      "sell.cancellation.read",
      31,
      [
        "cancellation_id",
        "kind",
        "order_id",
        "requested_at",
        "requester",
        "reason",
        "status",
      ],
    ],
    [
      "cancellation_line_items",
      ["cancellation_line_item_id"],
      "sell.cancellation.read",
      33,
      [
        "cancellation_line_item_id",
        "cancellation_id",
        "line_item_id",
        "order_id",
        "requested_quantity",
        "cancelled_quantity",
      ],
    ],
    [
      "inquiries",
      ["inquiry_id"],
      "sell.inquiry.read",
      14,
      ["inquiry_id", "kind", "order_id", "created_at", "initiator", "status"],
    ],
    [
      "inquiry_line_items",
      ["inquiry_line_item_id"],
      "sell.inquiry.read",
      14,
      [
        "inquiry_line_item_id",
        "inquiry_id",
        "line_item_id",
        "order_id",
        "quantity",
      ],
    ],
    [
      "feedback",
      ["feedback_id"],
      "commerce.feedback.readonly",
      1290,
      [
        "feedback_id",
        "entered_at",
        "comment_type",
        "comment_text",
        "line_item_id",
        "listing_id",
        "listing_title",
      ],
    ],
    [
      "feedback_rating_summary",
      ["rating_type", "user_role", "period_days"],
      "commerce.feedback.readonly",
      7,
      ["rating_type", "user_role", "period_days", "metrics", "distribution"],
    ],
  ] as [string, string[], string, number, string[]][]
).map(([name, key, scope, rows, columns]) => ({
  ...object(name, key, columns, rows),
  scope,
}));
const ebayFk = (column: string, table: string, referenced = column) => ({
  column,
  referencedTable: table,
  referencedColumn: referenced,
});
// ebayForeignKeys.
const ebayForeignKeys: Record<string, ConnectorForeignKey[]> = {
  order_line_items: [ebayFk("order_id", "orders")],
  shipping_fulfillments: [ebayFk("order_id", "orders")],
  shipping_fulfillment_line_items: [
    ebayFk("order_id", "orders"),
    ebayFk("line_item_id", "order_line_items"),
  ],
  payment_disputes: [ebayFk("order_id", "orders")],
  transactions: [ebayFk("order_id", "orders"), ebayFk("payout_id", "payouts")],
  transaction_fees: [
    ebayFk("transaction_key", "transactions"),
    ebayFk("line_item_id", "order_line_items"),
  ],
  returns: [ebayFk("order_id", "orders")],
  return_line_items: [
    ebayFk("return_id", "returns"),
    ebayFk("line_item_id", "order_line_items"),
  ],
  cancellations: [ebayFk("order_id", "orders")],
  cancellation_line_items: [
    ebayFk("cancellation_id", "cancellations"),
    ebayFk("line_item_id", "order_line_items"),
  ],
  inquiries: [ebayFk("order_id", "orders")],
  inquiry_line_items: [
    ebayFk("inquiry_id", "inquiries"),
    ebayFk("line_item_id", "order_line_items"),
  ],
  feedback: [ebayFk("line_item_id", "order_line_items")],
};
// ebay.go's isSpaceOrControl, on any rune.
const ebayNoSpace = (v: string) => [...v].some((c) => c <= " " || c === "\x7f");

// ebay.go's Prepare and ebaySecretOf, in their words; the secret is stored
// as their JSON, as EbaySecret seals it.
function prepareEbay(
  raw: EbayConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const clientId = String(raw.clientId || "").trim();
  if (!clientId)
    return invalid(
      "enter the keyset's App ID (Client ID), under Application Keys",
    );
  if (clientId.includes("-SBX-"))
    return invalid(
      "that is a Sandbox App ID; enter your Production keyset's App ID",
    );
  if (clientId.length > 200 || ebayNoSpace(clientId))
    return invalid(
      "enter the keyset's App ID as eBay shows it, under Application Keys",
    );
  const today = utcMidnight(new Date());
  let historyStart = String(raw.historyStart || "").trim();
  if (!historyStart) historyStart = isoDay(yearsBack(today, 2));
  else {
    const start = new Date(historyStart + "T00:00:00Z");
    if (
      !/^\d{4}-\d{2}-\d{2}$/.test(historyStart) ||
      isNaN(start.getTime()) ||
      isoDay(start) !== historyStart
    )
      return invalid("enter the history start as a date, YYYY-MM-DD");
    if (start > today)
      return invalid("the history start can't be in the future");
    if (historyStart < "2015-01-01")
      return invalid("the history start can't be before 2015-01-01");
  }
  const secret = {
    client_secret: String(raw.clientSecret || "").trim(),
    refresh_token: String(raw.refreshToken || "").trim(),
    signing_key: String(raw.signingPrivateKey || "").trim(),
    signing_jwe: String(raw.signingJwe || "").trim(),
  };
  const { client_secret: cert, refresh_token: token } = secret;
  if (
    !secret.client_secret &&
    !token &&
    !secret.signing_key &&
    !secret.signing_jwe
  )
    return invalid("enter the keyset's Cert ID and the refresh token");
  if (!cert || !token)
    return invalid(
      "enter the Cert ID and the refresh token together: a change to any secret needs both",
    );
  if (cert.startsWith("SBX-"))
    return invalid(
      "that is a Sandbox Cert ID; enter your Production keyset's Cert ID",
    );
  if (cert.length > 200 || ebayNoSpace(cert))
    return invalid(
      "enter the keyset's Cert ID (Client Secret) as eBay shows it",
    );
  if (token.startsWith("AgAAAA"))
    return invalid(
      "that is an Auth'n'Auth token; enter the OAuth refresh token (v^1.1#…) eBay's authorization code grant gives",
    );
  if (token.length < 20 || token.length > 8000 || ebayNoSpace(token))
    return invalid(
      "enter the OAuth refresh token (v^1.1#…) eBay's authorization code grant gives",
    );
  if (!secret.signing_key !== !secret.signing_jwe)
    return invalid("enter the signing key's private key and its JWE together");
  if (secret.signing_key) {
    if (secret.signing_key.includes("bad"))
      return invalid(
        "the signing key isn't a private key eBay's Key Management API made; paste its privateKey as returned",
      );
    if (
      secret.signing_jwe.split(".").length !== 5 ||
      ebayNoSpace(secret.signing_jwe)
    )
      return invalid(
        "enter the signing key's JWE as the Key Management API returned it (five parts joined by dots)",
      );
  }
  return {
    kind: "ebay",
    settings: { ebay: { clientId, historyStart } },
    secret: JSON.stringify(
      Object.fromEntries(Object.entries(secret).filter(([, v]) => v)),
    ),
    workspaceId,
  };
}

/** The stored eBay secret, as the config's fields name them. */
export function ebaySecretParts(secret: string) {
  try {
    const p = JSON.parse(secret) as Record<string, string | undefined>;
    return {
      clientSecret: p.client_secret || "",
      refreshToken: p.refresh_token || "",
      signingPrivateKey: p.signing_key || "",
      signingJwe: p.signing_jwe || "",
    };
  } catch {
    return {
      clientSecret: "",
      refreshToken: "",
      signingPrivateKey: "",
      signingJwe: "",
    };
  }
}

/** The seller a stored eBay secret reads, which an edit never changes. */
export const ebaySeller = (secret: string) =>
  ebaySecretParts(secret).refreshToken.includes("otherseller")
    ? "other-shop"
    : "acme-shop";

// ebay.go's Discover and ebayWarnings, in their words.
function discoverEbay(
  s: EbayConnectorConfig,
  secret: string,
  forSync: boolean,
): ConnectorDiscovery | SourceError {
  const parts = ebaySecretParts(secret);
  if (parts.refreshToken.includes("bad"))
    return {
      ...refused(
        "eBay rejected the refresh token: it lasts 18 months and ends when the seller changes their eBay username or password, and the token eBay's User Tokens page shows is only an access token. Get a new one with eBay's authorization code grant and enter it with the Cert ID",
      ),
      rejected: true,
    };
  if (parts.clientSecret.includes("bad"))
    return {
      ...refused(
        "eBay rejected the App ID or Cert ID; copy both from the Production keyset under Application Keys",
      ),
      rejected: true,
    };
  const lacks = new Set([
    ...(parts.refreshToken.includes("nofinance") ? ["sell.finances"] : []),
    ...(parts.refreshToken.includes("noreturns") ? ["sell.return.read"] : []),
  ]);
  const unsigned =
    parts.refreshToken.includes("euseller") && !parts.signingPrivateKey;
  const why = (name: string) => {
    const t = ebayTables.find((t) => t.name === name)!;
    if (lacks.has(t.scope))
      return `the refresh token lacks the ${EBAY_SCOPE_PREFIX}${t.scope} scope; grant it to the keyset and enter a new refresh token`;
    if (unsigned && t.scope === "sell.finances")
      return "eBay requires signed Finances requests for sellers in the EU and the UK; create a signing key with eBay's Key Management API and enter its private key and JWE";
    return "";
  };
  const d = apiDiscovery(ebayTables, ebayForeignKeys, (n) => !why(n), why);
  if (forSync) return d;
  const today = utcMidnight(new Date()),
    start = s.historyStart || "",
    orders = isoDay(yearsBack(today, 2)),
    finances = isoDay(yearsBack(today, 5));
  const cases = new Date(today);
  cases.setUTCMonth(cases.getUTCMonth() - 18);
  return start < orders
    ? {
        ...d,
        warnings: [
          `the history start is before what eBay serves: orders are read from ${orders}, returns, cancellations, inquiries and payment disputes from ${isoDay(cases)}, and Finances from ${start < finances ? finances : start}`,
        ],
      }
    : d;
}

// ---------------------------------------------------------------- Triple Whale

// triple_whale.go's Discover: its tables, keys and columns.
const tripleWhaleObjects: ApiObject[] = [
  object(
    "daily_spend",
    ["shop_id", "account_id", "channel", "day"],
    [
      "shop_id",
      "account_id",
      "channel",
      "day",
      "currency",
      "timezone",
      "amount",
    ],
    1_460,
  ),
  object(
    "order_attribution",
    ["shop_id", "day", "order_id", "model", "touch_key"],
    [
      "shop_id",
      "day",
      "order_id",
      "model",
      "touch_key",
      "currency",
      "timezone",
      "channel",
      "attributed_revenue",
      "attributed_orders",
      "full_order_revenue",
      "order_currency",
      "is_new_customer",
      "campaign_id",
      "adset_id",
      "ad_id",
      "campaign_name",
      "adset_name",
      "ad_name",
      "click_ts",
    ],
    9_840,
  ),
];

// triple_whale_campaign.go's tables, read where the connector asks for them.
const tripleWhaleTables = (s: TripleWhaleConnectorConfig): ApiObject[] => [
  ...tripleWhaleObjects,
  ...(s.orderCosts
    ? [
        object(
          "order_costs",
          ["shop_id", "order_id"],
          [
            "shop_id",
            "order_id",
            "day",
            "currency",
            "timezone",
            "discount_amount",
            "discount_amount_for_shipping",
            "discount_amount_for_product",
            "fees",
            "handling_fees",
            "refund_money",
            "cost_of_goods",
            "products_discount_amount_for_product",
            "products_net_discount_amount_for_product",
          ],
          2460,
        ),
      ]
    : []),
  ...(s.adBids
    ? [
        object(
          "ad_bids",
          ["shop_id", "account_id", "channel", "day", "adset_id", "ad_id"],
          [
            "shop_id",
            "account_id",
            "channel",
            "day",
            "adset_id",
            "ad_id",
            "timezone",
            "ad_bid_amount",
            "adset_bid_amount",
          ],
          365,
        ),
      ]
    : []),
  ...(s.campaigns
    ? [
        object(
          "campaign_daily",
          ["shop_id", "day", "channel", "account_id", "campaign_id"],
          [
            "shop_id",
            "day",
            "channel",
            "account_id",
            "campaign_id",
            "currency",
            "timezone",
            "spend",
            "impressions",
            "clicks",
            "source_rows",
          ],
          5_110,
        ),
        object(
          "campaign_days",
          ["shop_id", "day"],
          [
            "shop_id",
            "day",
            "currency",
            "timezone",
            "spend",
            "impressions",
            "clicks",
            "source_rows",
            "status",
          ],
          365,
        ),
      ]
    : []),
  // triple_whale_report_columns.go's tables: their keys, then their values.
  ...(s.reports
    ? (
        [
          [
            "ad_delivery",
            ["channel", "account_id", "campaign_id", "adset_id", "ad_id"],
            ["campaign_name", "adset_name", "ad_name", "impressions", "clicks"],
          ],
          [
            "creatives",
            ["asset_type", "channel", "ad_id", "asset_id"],
            ["ad_title", "spend", "orders_quantity"],
          ],
          [
            "keywords",
            ["channel", "account_id", "adset_id", "keyword_id"],
            ["keyword_text", "spend", "all_conversions", "conversion_value"],
          ],
          [
            "custom_spend",
            ["channel", "category", "title", "is_ad_spend"],
            ["amount"],
          ],
          [
            "summary_metrics",
            ["platform"],
            [
              "spend",
              "gross_product_sales",
              "discount_amount_for_product",
              "total_refunded_price",
            ],
          ],
          ["product_analytics", ["entity", "id"], ["name", "revenue"]],
        ] as [string, string[], string[]][]
      ).map(([name, keys, values]) => {
        const key = ["shop_id", "day", ...keys];
        return object(
          name,
          key,
          [...key, "currency", "timezone", ...values],
          2460,
        );
      })
    : []),
];

// A day in a time zone, YYYY-MM-DD, or undefined for no zone Intl knows.
function dayIn(timeZone: string, daysAgo = 0) {
  try {
    return new Intl.DateTimeFormat("en-CA", { timeZone }).format(
      new Date(Date.now() - daysAgo * 86_400_000),
    );
  } catch {
    return undefined;
  }
}

// triple_whale.go's Prepare.
function prepareTripleWhale(
  raw: TripleWhaleConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const trimmed = (v?: string) => String(v || "").trim(),
    secret = trimmed(raw.apiKey),
    shopId = trimmed(raw.shopId),
    currency = trimmed(raw.currency),
    timezone = trimmed(raw.timezone);
  if (!secret || /\s/.test(secret))
    return invalid("enter a Triple Whale API key");
  if (!/^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$/.test(shopId))
    return invalid(
      "enter the shop ID as Triple Whale's address shows it after shop-id=, such as example.myshopify.com",
    );
  if (!/^[A-Z]{3}$/.test(currency))
    return invalid(
      "enter the reporting currency as a three-letter uppercase code, such as USD",
    );
  const today = timezone && dayIn(timezone);
  if (!today)
    return invalid(
      "enter the shop's IANA time zone (for example America/New_York)",
    );
  const [year, ...rest] = today.split("-"),
    historyStart =
      trimmed(raw.historyStart) ||
      utcDay(new Date([Number(year) - 1, ...rest].join("-") + "T00:00:00Z"));
  if (
    !/^\d{4}-\d{2}-\d{2}$/.test(historyStart) ||
    Number.isNaN(Date.parse(historyStart + "T00:00:00Z")) ||
    utcDay(new Date(historyStart + "T00:00:00Z")) !== historyStart ||
    historyStart < "2000-01-01" ||
    historyStart > today
  )
    return invalid(
      "enter a Triple Whale history start between 2000-01-01 and today (YYYY-MM-DD)",
    );
  return {
    kind: "triple_whale",
    settings: {
      tripleWhale: {
        shopId,
        currency,
        timezone,
        historyStart,
        ...(raw.campaigns && { campaigns: true }),
        ...(raw.orderCosts && { orderCosts: true }),
        ...(raw.adBids && { adBids: true }),
        ...(raw.reports && { reports: true }),
      },
    },
    secret,
    workspaceId,
  };
}

// triple_whale.go's Discover, which reads yesterday first and counts each
// table's rows but the campaigns'. A shop ID containing "missing" is a store the key's account
// hasn't connected, "refused" one Triple Whale won't take, and a key
// containing "limited" one past its rate limit: each fails the test, in the
// backend's words.
function discoverTripleWhale(
  s: TripleWhaleConnectorConfig,
  secret: string,
): ConnectorDiscovery | SourceError {
  const shop = s.shopId || "";
  if (secret.includes("limited"))
    return refused(
      "Triple Whale is limiting this account's requests; Helix will retry when the limit lifts",
    );
  if (shop.includes("refused"))
    return refused(
      `Triple Whale refused the shop ID ${JSON.stringify(shop)}; copy it from Triple Whale's address, after shop-id=, such as example.myshopify.com`,
    );
  if (shop.includes("missing"))
    return refused(
      `Triple Whale failed its daily_spend report for ${dayIn(s.timezone!, 1)} (HTTP 500); check that the shop ID ${JSON.stringify(shop)} is a store this API key's account has connected, else Helix will retry`,
    );
  const d = apiDiscovery(tripleWhaleTables(s), {}, () => true);
  return {
    ...d,
    tables: d.tables!.map((t) => {
      const counted = tripleWhaleObjects.find((o) => o.name === t.name);
      return counted ? { ...t, estimatedRows: String(counted.rows) } : t;
    }),
  };
}

// ---------------------------------------------------------------- PayPal

const paypalObjects: ApiObject[] = [
  object(
    "transactions",
    ["transaction_id", "transaction_event_code"],
    [
      "transaction_id",
      "transaction_event_code",
      "transaction_initiation_date",
      "transaction_updated_date",
      "transaction_status",
      "amount",
      "currency_code",
      "fee",
      "fee_currency_code",
      "paypal_reference_id",
      "paypal_reference_id_type",
      "invoice_id",
      "cart_items",
      "paypal_invoice_id",
      "tax_inclusive",
      "incentive_details",
      "bank_reference_id",
      "instrument_type",
      "instrument_sub_type",
      "payment_method_type",
      "protection_eligibility",
      "custom_field",
      "payment_tracking_id",
      "credit_term",
      "annual_percentage_rate",
      "discount_amount",
      "discount_currency_code",
      "sales_tax_amount",
      "sales_tax_currency_code",
      "shipping_amount",
      "shipping_currency_code",
      "shipping_discount_amount",
      "shipping_discount_currency_code",
      "shipping_tax_amount",
      "shipping_tax_currency_code",
      "insurance_amount",
      "insurance_currency_code",
      "tip_amount",
      "tip_currency_code",
      "other_amount",
      "other_currency_code",
      "credit_transactional_fee",
      "credit_transactional_fee_currency_code",
      "credit_promotional_fee",
      "credit_promotional_fee_currency_code",
    ],
    3,
  ),
  object(
    "balances",
    ["as_of_time", "currency_code"],
    [
      "as_of_time",
      "currency_code",
      "last_refresh_time",
      "is_primary",
      "total_balance",
      "available_balance",
      "withheld_balance",
    ],
    2,
  ),
  object(
    "disputes",
    "dispute_id",
    [
      "dispute_id",
      "create_time",
      "update_time",
      "status",
      "reason",
      "dispute_state",
      "lifecycle_stage",
      "channel",
      "amount",
      "currency_code",
      "asset_symbol",
      "asset_quantity",
      "seller_transaction_ids",
      "outcome_code",
      "amount_refunded",
      "refund_currency_code",
      "buyer_response_due_date",
      "external_reason_code",
      "outcome_reason",
      "disputed_transactions",
      "adjudications",
      "messages",
      "evidences",
      "supporting_info",
      "extensions",
      "offer",
      "refund_details",
      "allowed_response_options",
      "seller_response_due_date",
      "fund_movements",
    ],
    2,
  ),
  object(
    "balance_net_summary",
    ["from_date", "to_date"],
    [
      "from_date",
      "to_date",
      "last_refresh_date",
      "reconciliation_passed",
      "balance_summary",
      "net_activity",
    ],
    1,
  ),
  object(
    "daily_summary",
    ["from_date", "to_date"],
    ["from_date", "to_date", "currencies", "summaries"],
    1,
  ),
];

const paypalDateTime =
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(Z|[+-]\d{2}:\d{2})$/;
const paypalISO = (time: number) =>
  new Date(time).toISOString().replace(".000Z", "Z");

function paypalStart(value: string): number | null {
  const earliest = new Date();
  earliest.setUTCFullYear(earliest.getUTCFullYear() - 3);
  const start = Date.parse(value);
  return paypalDateTime.test(value) && start > earliest.getTime()
    ? start
    : null;
}

// An empty end means "up to the latest PayPal serves".
function paypalEnd(value: string, start: number): number | null {
  const latest = Date.now() - 3 * 3600_000;
  if (value && !paypalDateTime.test(value)) return null;
  const end = value ? Date.parse(value) : latest;
  return end > start && end <= latest ? end : null;
}

function preparePaypal(
  raw: PayPalConnectorConfig,
  workspaceId: string,
): Source | SourceError {
  const trimmed = (v?: string) => String(v || "").trim(),
    clientId = trimmed(raw.clientId),
    secret = trimmed(raw.clientSecret),
    startDate = trimmed(raw.startDate),
    endDate = trimmed(raw.endDate);
  if (!clientId || /[:\r\n]/.test(clientId))
    return invalid("enter a PayPal app client ID");
  if (!secret) return invalid("enter the PayPal app client secret");
  const start = paypalStart(startDate);
  if (start === null)
    return invalid(
      "enter a PayPal start date in RFC 3339 (whole seconds) within the last three years",
    );
  const end = paypalEnd(endDate, start);
  if (end === null)
    return invalid(
      "the PayPal end date must follow the start and be at least three hours ago",
    );
  return {
    kind: "paypal",
    settings: {
      paypal: {
        clientId,
        startDate: paypalISO(start),
        endDate: endDate ? paypalISO(end) : "",
      },
    },
    secret,
    workspaceId,
  };
}

function discoverPaypal(s: { paypal: PayPalConnectorConfig }, secret: string) {
  if (secret.includes("bad"))
    return refused("check the PayPal app client ID and secret");
  const discovery = apiDiscovery(
    paypalObjects,
    {},
    (name) => name !== "disputes" || !secret.includes("no-disputes"),
    () => "enable PayPal seller disputes read permission for the app",
  );
  return { discovery, settings: s };
}

// ---------------------------------------------------------------- sevdesk

// A sevdesk account's bookkeeping (sevdesk.go): its tables in
// sevdeskTables' order, each keyed by sevdesk's id (accounts by
// account_datev_id), with the columns sevdeskRow writes.
const sevdeskObjects: ApiObject[] = [
  object(
    "contacts",
    "id",
    [
      "id",
      "name",
      "surename",
      "familyname",
      "parent_id",
      "category_id",
      "customer_number",
      "vat_number",
      "tax_number",
      "created_at",
      "updated_at",
    ],
    412,
  ),
  object(
    "contact_addresses",
    "id",
    ["id", "contact_id", "street", "zip", "city", "country_id", "category_id"],
    380,
  ),
  object(
    "communication_ways",
    "id",
    ["id", "contact_id", "type", "value", "key_id", "main"],
    655,
  ),
  // What each communication way's key_id means.
  object("communication_way_keys", "id", ["id", "name", "translation_code"], 8),
  object(
    "accounting_contacts",
    "id",
    ["id", "contact_id", "debitor_number", "creditor_number"],
    398,
  ),
  object(
    "contact_custom_field_settings",
    "id",
    ["id", "name", "identifier", "description"],
    3,
  ),
  object(
    "contact_custom_fields",
    "id",
    ["id", "contact_id", "contact_custom_field_setting_id", "value"],
    140,
  ),
  // sevdesk's categories of contacts, addresses, documents and tasks.
  object(
    "categories",
    "id",
    [
      "id",
      "name",
      "object_type",
      "type",
      "code",
      "priority",
      "translation_code",
    ],
    27,
  ),
  object(
    "invoices",
    "id",
    [
      "id",
      "contact_id",
      "invoice_number",
      "invoice_type",
      "status",
      "invoice_date",
      "delivery_date",
      "pay_date",
      "currency",
      "sum_net",
      "sum_tax",
      "sum_gross",
      "paid_amount",
      "tax_rule_id",
      "enshrined",
      "origin_id",
      "origin_type",
      "created_at",
      "updated_at",
    ],
    1840,
  ),
  object(
    "invoice_positions",
    "id",
    [
      "id",
      "invoice_id",
      "part_id",
      "name",
      "text",
      "quantity",
      "price_net",
      "price_gross",
      "tax_rate",
      "sum_net_accounting",
    ],
    4210,
  ),
  object(
    "credit_notes",
    "id",
    [
      "id",
      "contact_id",
      "credit_note_number",
      "status",
      "credit_note_date",
      "sum_net",
      "sum_gross",
      "booking_category",
      "ref_src_invoice_id",
      "tax_rule_id",
    ],
    37,
  ),
  object(
    "credit_note_positions",
    "id",
    [
      "id",
      "credit_note_id",
      "part_id",
      "name",
      "quantity",
      "price_net",
      "tax_rate",
    ],
    52,
  ),
  object(
    "orders",
    "id",
    [
      "id",
      "contact_id",
      "order_number",
      "order_type",
      "status",
      "order_date",
      "sum_net",
      "sum_gross",
      "tax_rule_id",
      "created_at",
      "updated_at",
    ],
    264,
  ),
  object(
    "order_positions",
    "id",
    ["id", "order_id", "part_id", "name", "quantity", "price_net", "tax_rate"],
    590,
  ),
  object(
    "vouchers",
    "id",
    [
      "id",
      "supplier_id",
      "supplier_name",
      "voucher_type",
      "credit_debit",
      "status",
      "voucher_date",
      "pay_date",
      "sum_net",
      "sum_tax",
      "sum_gross",
      "paid_amount",
      "tax_rule_id",
      "enshrined",
      "document_id",
      "created_at",
      "updated_at",
    ],
    2315,
  ),
  object(
    "voucher_positions",
    "id",
    [
      "id",
      "voucher_id",
      "account_datev_id",
      "accounting_type_id",
      "tax_rate",
      "net",
      "sum_net",
      "sum_tax",
      "sum_gross",
      "is_asset",
      "comment",
    ],
    3120,
  ),
  // The documents' files (never their bytes): a receipt names its voucher.
  object(
    "documents",
    "id",
    [
      "id",
      "base_object_id",
      "base_object_type",
      "object_id",
      "object_type",
      "folder_id",
      "filename",
      "extension",
      "mime_type",
      "filesize",
      "status",
      "created_at",
    ],
    2180,
  ),
  object(
    "check_accounts",
    "id",
    [
      "id",
      "name",
      "type",
      "iban",
      "bic",
      "currency",
      "accounting_number",
      "balance",
      "status",
      "last_sync",
    ],
    4,
  ),
  // Each check account's balance at each month's end from its first transaction's.
  object(
    "check_account_balances",
    ["check_account_id", "day"],
    ["check_account_id", "day", "balance", "currency"],
    96,
  ),
  object(
    "check_account_transactions",
    "id",
    [
      "id",
      "check_account_id",
      "value_date",
      "entry_date",
      "amount",
      "payee_payer_name",
      "payee_payer_acct_no",
      "paymt_purpose",
      "status",
      "source_transaction_id",
      "target_transaction_id",
      "enshrined",
    ],
    5872,
  ),
  object(
    "transaction_bookings",
    "id",
    [
      "id",
      "check_account_transaction_id",
      "object_id",
      "object_type",
      "amount_paid",
      "booking_date",
      "from_status",
      "to_status",
    ],
    4033,
  ),
  object(
    "private_transaction_rules",
    "id",
    ["id", "check_account_id", "payment_purpose", "counterpart_name"],
    2,
  ),
  object(
    "accounts",
    "account_datev_id",
    [
      "account_datev_id",
      "account_number",
      "account_name",
      "description",
      "allowed_receipt_types",
    ],
    1208,
  ),
  // sevdesk's hundred DATEV accounts, and those voucher positions name beyond them.
  object(
    "datev_accounts",
    "id",
    [
      "id",
      "number",
      "name",
      "tax_rate",
      "expense_account",
      "revenue_account",
      "asset_account",
      "account_datev_category_id",
      "account_category_id",
      "balance_side",
      "deactivated",
    ],
    131,
  ),
  object(
    "accounting_types",
    "id",
    ["id", "name", "skr03", "skr04", "parent_id", "translation_code"],
    312,
  ),
  // sevdesk's own tax rules, the same for every account of a country.
  object(
    "tax_rules",
    "id",
    [
      "id",
      "name",
      "description",
      "code",
      "country_client_id",
      "country_contact_type",
      "additional_information",
    ],
    20,
  ),
  object(
    "parts",
    "id",
    [
      "id",
      "part_number",
      "name",
      "price_net",
      "price_gross",
      "price_purchase",
      "tax_rate",
      "stock",
      "unity_id",
      "status",
    ],
    96,
  ),
  object("tags", "id", ["id", "name"], 18),
  object(
    "tag_relations",
    "id",
    ["id", "tag_id", "object_id", "object_type"],
    240,
  ),
  // The account itself: default_currency is every sum_*_accounting's.
  object(
    "tenant",
    "id",
    [
      "id",
      "name",
      "default_currency",
      "chart_of_accounts",
      "accounting_system_id",
      "type",
      "created_at",
    ],
    1,
  ),
];
// sevdeskForeignKeys: the references whose both ends are tables.
const sevdeskForeignKeys: Record<string, ConnectorForeignKey[]> = {
  contacts: [
    fk("parent_id", "contacts", "id"),
    fk("category_id", "categories", "id"),
  ],
  contact_addresses: [
    fk("contact_id", "contacts", "id"),
    fk("category_id", "categories", "id"),
  ],
  communication_ways: [
    fk("contact_id", "contacts", "id"),
    fk("key_id", "communication_way_keys", "id"),
  ],
  accounting_contacts: [fk("contact_id", "contacts", "id")],
  contact_custom_fields: [
    fk("contact_id", "contacts", "id"),
    fk(
      "contact_custom_field_setting_id",
      "contact_custom_field_settings",
      "id",
    ),
  ],
  invoices: [
    fk("contact_id", "contacts", "id"),
    fk("tax_rule_id", "tax_rules", "id"),
  ],
  invoice_positions: [
    fk("invoice_id", "invoices", "id"),
    fk("part_id", "parts", "id"),
  ],
  credit_notes: [
    fk("contact_id", "contacts", "id"),
    fk("ref_src_invoice_id", "invoices", "id"),
    fk("tax_rule_id", "tax_rules", "id"),
  ],
  credit_note_positions: [
    fk("credit_note_id", "credit_notes", "id"),
    fk("part_id", "parts", "id"),
  ],
  orders: [
    fk("contact_id", "contacts", "id"),
    fk("tax_rule_id", "tax_rules", "id"),
  ],
  order_positions: [
    fk("order_id", "orders", "id"),
    fk("part_id", "parts", "id"),
  ],
  vouchers: [
    fk("supplier_id", "contacts", "id"),
    fk("tax_rule_id", "tax_rules", "id"),
  ],
  voucher_positions: [
    fk("voucher_id", "vouchers", "id"),
    fk("account_datev_id", "accounts", "account_datev_id"),
    fk("accounting_type_id", "accounting_types", "id"),
  ],
  check_account_transactions: [
    fk("check_account_id", "check_accounts", "id"),
    fk("source_transaction_id", "check_account_transactions", "id"),
    fk("target_transaction_id", "check_account_transactions", "id"),
  ],
  check_account_balances: [fk("check_account_id", "check_accounts", "id")],
  transaction_bookings: [
    fk("check_account_transaction_id", "check_account_transactions", "id"),
  ],
  tag_relations: [fk("tag_id", "tags", "id")],
};
// The lists outside sevdesk's published API, by their paths.
const sevdeskUnpublished: Record<string, string> = {
  categories: "/Category",
  documents: "/Document",
  transaction_bookings: "/CheckAccountTransactionLog",
  datev_accounts: "/AccountDatev",
  accounting_types: "/AccountingType",
  tax_rules: "/TaxRule",
  tenant: "/SevClient",
};
// The lists of bookkeeping system 2.0 alone, with why each is unavailable on 1.0.
const sevdeskSystem2: Record<string, string> = {
  accounts:
    "sevdesk serves booking accounts this way only on bookkeeping system 2.0",
  tax_rules:
    "sevdesk has tax rules only on bookkeeping system 2.0; documents of 1.0 name a tax type instead",
};

// sevdesk.go's Discover, in its words. A token is 32 hexadecimal
// characters, so its trigger words are hexadecimal too: one containing
// "fee" is on a tariff below Buchhaltung Pro (no API access: the test
// fails), "decade" an account still on bookkeeping system 1.0 (accounts and
// tax_rules unavailable, with a warning), "face" a user who isn't an
// administrator and may not read the bank accounts (check_accounts,
// check_account_balances, check_account_transactions and
// transaction_bookings unavailable), and "dead" one whose account sevdesk
// no longer serves the unpublished lists for (sevdeskUnpublished's tables
// unavailable). With tables
// chosen, only their lists are asked, so only they can be unreadable.
function discoverSevdesk(
  secret: string,
  chosen: string[] = [],
): ConnectorDiscovery | SourceError {
  if (secret.includes("fee"))
    return refused(
      "sevdesk refused API access; the API needs the Buchhaltung Pro tariff or higher",
    );
  const legacy = secret.includes("decade"),
    asked = (name: string) => !chosen.length || chosen.includes(name),
    why = (name: string) =>
      legacy && sevdeskSystem2[name]
        ? sevdeskSystem2[name]
        : !asked(name)
          ? ""
          : secret.includes("face") &&
              [
                "check_accounts",
                "check_account_balances",
                "check_account_transactions",
                "transaction_bookings",
              ].includes(name)
            ? `the sevdesk user this token belongs to may not read ${name.replaceAll("_", " ")}; use an administrator's API token`
            : secret.includes("dead") && sevdeskUnpublished[name]
              ? `sevdesk no longer serves ${sevdeskUnpublished[name]}, which is not part of its published API`
              : "";
  const d = apiDiscovery(
    sevdeskObjects,
    sevdeskForeignKeys,
    (name) => !why(name),
    why,
  );
  return legacy
    ? {
        ...d,
        warnings: [
          "this account still uses sevdesk's bookkeeping system 1.0; booking accounts come from accounting types",
        ],
      }
    : d;
}

/** The documents of the kinds that read files, none for any other. */
function fileDocuments(src: Source, syncedAt: string) {
  const s = src.settings;
  if ("microsoft365" in s) return m365Documents(src, syncedAt);
  return "sevdesk" in s
    ? sevdeskDocuments(src.secret, s.sevdesk, syncedAt)
    : [];
}

// sevdesk_files.go's streams, each with the files of three rows; off, or of
// a table not chosen, their sets empty.
function sevdeskDocuments(
  secret: string,
  { files, tables }: { files?: boolean; tables?: string[] },
  syncedAt: string,
): { stream: MockStream; documents: MockSourceDocument[] | null }[] {
  return [
    ["voucher_files", "vouchers", "Voucher receipts", "Receipt"],
    ["invoice_files", "invoices", "Invoice PDFs", "Invoice"],
  ].map(([name, table, title, row]) => ({
    stream: {
      name,
      table,
      title,
      description: `The PDF of each row of ${table}, under the row's id.`,
      mediaType: "application/pdf" as const,
    },
    documents:
      files && (!tables?.length || tables.includes(table))
        ? [1, 2, 3].map((n) => ({
            externalId: String(n),
            version: `2-${n}`,
            at: syncedAt,
            title: `${row} ${n}`,
            url: "",
            text: textPdf([[`${row} ${n}`]]),
            ...(secret.includes("beef") && n > 1
              ? { missed: "sevdesk refused the download or sent nothing" }
              : {}),
          }))
        : null,
  }));
}

// ---------------------------------------------------------------- DealHub

// A DealHub instance's quotes (dealhub.go): every 6th quote from the 1st
// is a draft and from the 5th archived, the rest submitted, every 3rd won.
const dealhubQuotes = Array.from({ length: 48 }, (_, i) => {
  const n = i + 1,
    status =
      n % 6 === 1
        ? "Draft"
        : n % 6 === 5
          ? "Archived"
          : n % 3 === 0
            ? "Won"
            : "Submitted",
    submitted =
      status === "Draft"
        ? ""
        : new Date(Date.UTC(2026, 8, 1) + n * 86_400_000).toISOString(),
    won =
      status === "Won"
        ? new Date(Date.UTC(2026, 8, 4) + n * 86_400_000).toISOString()
        : "";
  return {
    id: `dq_${String(n).padStart(4, "0")}`,
    number: `Q-${1000 + n}`,
    name: `${["Acme", "Globex", "Initech", "Umbrella"][n % 4]} renewal ${n}`,
    status,
    submitted,
    won,
    total: 4_800 + n * 350,
  };
});
const dealhubObjects: ApiObject[] = [
  object(
    "quotes",
    "dealhub_quote_id",
    [
      "dealhub_quote_id",
      "status",
      "dealhub_quote_number",
      "dealhub_quote_name",
      "account_name",
      "contact_email",
      "external_opportunity_id",
      "version_id",
      "currency",
      "total_net_price",
      "creation_date",
      "submission_date",
      "won_date",
      "deal_room_url",
    ],
    dealhubQuotes.length,
  ),
  object(
    "quote_line_items",
    ["dealhub_quote_id", "id"],
    ["dealhub_quote_id", "id", "sku", "name", "list_price", "net_price"],
    176,
  ),
  object(
    "quote_answers",
    ["dealhub_quote_id", "position"],
    ["dealhub_quote_id", "position", "group_name", "question", "answer"],
    288,
  ),
  object(
    "quote_approvals",
    ["dealhub_quote_id", "position"],
    ["dealhub_quote_id", "position", "reviewer", "step", "status"],
    23,
  ),
  object(
    "users",
    "id",
    ["id", "login", "email", "name", "position", "country", "is_active"],
    14,
  ),
  object("versions", "version_id", ["version_id", "name", "status"], 3),
  object(
    "products",
    ["version_id", "sku"],
    ["version_id", "sku", "name", "type", "price"],
    86,
  ),
];
const dealhubForeignKeys: Record<string, ConnectorForeignKey[]> = {
  quotes: [fk("version_id", "versions")],
  quote_line_items: [fk("dealhub_quote_id", "quotes")],
  quote_answers: [fk("dealhub_quote_id", "quotes")],
  quote_approvals: [fk("dealhub_quote_id", "quotes")],
  products: [fk("version_id", "versions")],
};
const dealhubStream: MockStream = {
  name: "quote_documents",
  table: "quotes",
  title: "Quote documents",
  description:
    "The PDF of each quote submitted in DealHub (never a draft), as DealHub generates it from the quote's " +
    "template, one document each: the newest 1,000 by when they were won, else submitted. Its text is read once, " +
    "as an uploaded PDF's is. The quotes table names each one's opportunity, account, contact, totals and status; " +
    "a quote generated as Word or Excel only has none.",
  mediaType: "application/pdf",
  keepNewest: 1000,
};

// dealhub.go's Discover and SyncPass, in their words: see the trigger
// words at the top. DealHub's 403 says "Access denied".
function discoverDealhub(
  d: DealhubConnectorConfig,
  secret: string,
  forSync: boolean,
): ConnectorDiscovery | SourceError {
  const host = d.host || "";
  if (secret.includes("bad"))
    return {
      ...refused(
        `DealHub rejected the API token on ${host}; check the host is your instance's and that the client ID and secret are current (Control Panel › System Settings › API Settings)`,
      ),
      rejected: true,
    };
  if (secret.includes("nothing"))
    return refused(
      `this DealHub token reads no quotes, users or versions on ${host}; use a token an administrator made on your instance's host`,
    );
  if (forSync && host.includes("toomany"))
    return refused(
      "this DealHub instance has more quotes than DealHub's API lists (at most 10050), so Helix can't read every quote and reads none rather than part of them",
    );
  const member = secret.includes("member"),
    denied = (what: string) =>
      `DealHub doesn't let this token read ${what} (Access denied); use a token an administrator made`,
    why = (name: string) =>
      member && (name === "versions" || name === "products")
        ? denied("versions")
        : member && name === "users"
          ? denied("users")
          : secret.includes("noversion") && name === "products"
            ? "DealHub has no active version, so it has no product catalog to read; activate a version in DealHub"
            : "";
  return apiDiscovery(
    dealhubObjects,
    dealhubForeignKeys,
    (name) => !why(name),
    why,
  );
}

// ---------------------------------------------------------------- Apollo

// An Apollo team (apollo.go): its tables in apolloTables' order, with the
// columns its rows carry.
const apolloObjects: ApiObject[] = [
  object(
    "contacts",
    "id",
    [
      "id",
      "name",
      "title",
      "email",
      "account_id",
      "owner_id",
      "contact_stage_id",
      "updated_at",
    ],
    1840,
  ),
  object(
    "accounts",
    "id",
    ["id", "name", "domain", "account_stage_id", "owner_id", "created_at"],
    312,
  ),
  object(
    "deals",
    "id",
    [
      "id",
      "name",
      "account_id",
      "opportunity_stage_id",
      "amount",
      "currency",
      "is_won",
      "created_at",
    ],
    96,
  ),
  object(
    "deal_stages",
    "id",
    ["id", "name", "display_order", "is_won", "is_closed", "probability"],
    7,
  ),
  object("contact_stages", "id", ["id", "name", "display_name", "category"], 9),
  object("account_stages", "id", ["id", "name", "display_name", "category"], 6),
  object("lists", "id", ["id", "name", "modality", "cached_count"], 14),
  object(
    "contact_lists",
    ["contact_id", "list_id"],
    ["contact_id", "list_id"],
    2210,
  ),
  object(
    "account_lists",
    ["account_id", "list_id"],
    ["account_id", "list_id"],
    280,
  ),
  object("users", "id", ["id", "name", "email", "title", "deleted"], 8),
  object(
    "sequences",
    "id",
    ["id", "name", "active", "archived", "num_steps", "unique_replied"],
    11,
  ),
  object(
    "sequence_contacts",
    ["contact_id", "sequence_id"],
    ["contact_id", "sequence_id", "status", "added_at", "finished_at"],
    930,
  ),
  object(
    "emails",
    "id",
    [
      "id",
      "contact_id",
      "emailer_campaign_id",
      "status",
      "subject",
      "completed_at",
    ],
    4120,
  ),
  object(
    "tasks",
    "id",
    ["id", "type", "status", "priority", "contact_id", "due_at"],
    205,
  ),
  object("custom_fields", "id", ["id", "name", "modality", "type"], 5),
];
// apolloForeignKeys: the references whose both ends are tables.
const apolloForeignKeys: Record<string, ConnectorForeignKey[]> = {
  contacts: [
    fk("account_id", "accounts", "id"),
    fk("owner_id", "users", "id"),
    fk("contact_stage_id", "contact_stages", "id"),
  ],
  accounts: [
    fk("parent_account_id", "accounts", "id"),
    fk("owner_id", "users", "id"),
    fk("account_stage_id", "account_stages", "id"),
  ],
  deals: [
    fk("account_id", "accounts", "id"),
    fk("owner_id", "users", "id"),
    fk("opportunity_stage_id", "deal_stages", "id"),
  ],
  lists: [fk("user_id", "users", "id")],
  contact_lists: [
    fk("contact_id", "contacts", "id"),
    fk("list_id", "lists", "id"),
  ],
  account_lists: [
    fk("account_id", "accounts", "id"),
    fk("list_id", "lists", "id"),
  ],
  sequences: [fk("user_id", "users", "id")],
  sequence_contacts: [
    fk("contact_id", "contacts", "id"),
    fk("sequence_id", "sequences", "id"),
  ],
  emails: [
    fk("contact_id", "contacts", "id"),
    fk("account_id", "accounts", "id"),
    fk("user_id", "users", "id"),
    fk("emailer_campaign_id", "sequences", "id"),
  ],
  tasks: [
    fk("contact_id", "contacts", "id"),
    fk("account_id", "accounts", "id"),
    fk("opportunity_id", "deals", "id"),
    fk("emailer_campaign_id", "sequences", "id"),
    fk("user_id", "users", "id"),
  ],
};
// Each table's endpoint, as a scoped key's permission names it.
const apolloScopes: Record<string, string> = {
  sequences: "api/v1/emailer_campaigns/search",
  emails: "api/v1/emailer_messages/search",
  tasks: "api/v1/tasks/search",
};

type RestStream = {
  name: string;
  key: string[];
  empty_keys?: string[];
  columns?: string[];
  project?: Record<string, string>;
  total_rows?: string;
  query?: Record<string, string>;
  body?: unknown;
  pagination?: {
    page_param?: string;
    offset_param?: string;
    offset_body_path?: string;
  };
};
type RestDefinition = {
  url: string;
  auth: string;
  request_limit?: number;
  allow_empty?: boolean;
  root: RestStream;
  child?: RestStream;
  window?: {
    days: number;
    column: string;
    timezone?: string;
    completed_days?: boolean;
    history_start?: string;
    backfill_from?: string;
    format?: string;
  };
};

// rest.go's restSettings and restStream, for its unknown fields.
const restFields = {
  definition:
    "url auth token signature root child window request_limit allow_empty".split(
      " ",
    ),
  stream:
    "name path method rows key empty_keys columns cursor_path cursor_param query body project pagination total_rows skip_missing".split(
      " ",
    ),
  window:
    "days column timezone completed_days history_start backfill_from format".split(
      " ",
    ),
};
const restColumnsOf = (t: RestStream) =>
  t.project && Object.keys(t.project).length
    ? Object.keys(t.project).sort()
    : t.columns || [];

/**
 * A REST definition as rest.go's parseRESTSettings checks it, in its words:
 * the checks a person meets while writing one. The mock takes the rest (the
 * paths, the paging and the window's bounds) as they come.
 */
export function restDefinition(definitionJson = ""): RestDefinition | string {
  let d: RestDefinition;
  try {
    d = JSON.parse(definitionJson);
  } catch (error) {
    // The line only: the parser quotes what it read. It names no line for a
    // stray word, which the mock then puts on the last.
    const line =
      /line (\d+)/.exec(String(error))?.[1] ??
      definitionJson.split("\n").length;
    return `the REST definition is not valid JSON; check line ${line}`;
  }
  const isObject = (v: unknown) =>
    typeof v === "object" && v !== null && !Array.isArray(v);
  if (!isObject(d)) return "a REST definition must be an object";
  for (const [at, value, fields] of [
    ["", d, restFields.definition],
    ["root", d.root ?? {}, restFields.stream],
    ["child", d.child ?? {}, restFields.stream],
    ["window", d.window ?? {}, restFields.window],
  ] as const) {
    if (!isObject(value))
      return `REST definition field ${at} must be an object`;
    const unknown = Object.keys(value).find((name) => !fields.includes(name));
    if (unknown)
      return `REST definition has an unknown field "${unknown}"; check its spelling and where it goes`;
  }
  let url: URL | undefined;
  try {
    url = new URL(d.url);
  } catch {
    // Said below.
  }
  if (
    url?.protocol !== "https:" ||
    url.username ||
    url.password ||
    url.pathname !== "/" ||
    url.search ||
    url.hash
  )
    return "REST definition field url must be an HTTPS origin without a path, query or credentials";
  if (!["bearer", "basic", "oauth2", "hmac_sha256"].includes(d.auth))
    return "REST definition field auth must be bearer, basic, oauth2 or hmac_sha256";
  if ((d.request_limit ?? 0) < 0 || (d.request_limit ?? 0) > 10_000)
    return "REST request_limit must not exceed 10000 pages";
  const named = /^[a-zA-Z_][a-zA-Z0-9_]*$/;
  for (const [at, t] of [
    ["root", d.root ?? {}],
    ...(d.child ? [["child", d.child] as const] : []),
  ] as const) {
    if (!named.test(t.name ?? "") || t.name.length > 255)
      return `REST definition field ${at}.name must be a table name of letters, digits and underscores, at most 255`;
    if (
      !Array.isArray(t.key) ||
      !t.key.length ||
      new Set(t.key).size !== t.key.length ||
      !t.key.every((k) => named.test(k))
    )
      return `REST definition field ${at}.key must list one or more different column names`;
    const columns = restColumnsOf(t),
      missing = t.key.find((k) => columns.length && !columns.includes(k));
    if (columns.length > 200)
      return `REST table ${t.name} names more than 200 columns`;
    if (missing)
      return `REST table ${t.name} must have its key column ${missing} in columns or project`;
  }
  return restOffsetBodyError(d) ?? restTablesError(d) ?? d;
}

// rest.go's checks across the tables and the window.
function restTablesError(d: RestDefinition) {
  if (d.child?.name.toLowerCase() === d.root.name.toLowerCase())
    return "REST root and child need different table names, and upper and lower case don't tell them apart";
  const emptyKeys = restEmptyKeysError(d);
  if (emptyKeys) return emptyKeys;
  if (d.window?.format && d.window.format !== "rfc3339")
    return "set a REST window format to rfc3339, or leave it out for dates";
  if (restEndless(d)) {
    if (d.window?.completed_days)
      return "window.completed_days needs a {to} or {through} bound in the REST root query or body";
    if (restCounted(d.root.pagination))
      return "a REST root with {from} alone needs cursor or next_link pagination: numbered and offset pages can skip a row when another changes";
  }
  if (!restHistoryStartOk(d))
    return "set window.history_start to a past date (YYYY-MM-DD) and put the window column in root.key";
  if (!restBackfillFromOk(d))
    return "set window.backfill_from to a past date (YYYY-MM-DD), without history_start or window bounds in the child";
  if (
    d.window?.backfill_from &&
    d.window.days === 1 &&
    !d.window.completed_days
  )
    return "window.backfill_from needs window.days of at least 2, or completed_days";
}

// Pagination by page number or offset, which an endless root can't use.
function restCounted(p: RestStream["pagination"]) {
  return !!(p?.page_param || p?.offset_param || p?.offset_body_path);
}

// rest.go's checks of pagination.offset_body_path. Unset, null and "" leave
// the other pagination modes to the server.
function restOffsetBodyError({ root, child }: RestDefinition) {
  for (const [at, t] of [
    ["root", root],
    ["child", child],
  ] as const) {
    const p = t?.pagination as Record<string, unknown> | undefined,
      path: unknown = p?.offset_body_path;
    if (!t || !p || path === undefined || path === null || path === "")
      continue;
    const field = `REST definition field ${at}.pagination`;
    if (typeof path !== "string")
      return `${field}.offset_body_path must be text`;
    if (p.offset_param)
      return `${field} takes one of offset_param and offset_body_path`;
    const { cursor_param, method } = t as RestStream & {
      cursor_param?: string;
      method?: string;
    };
    const other = [
      "page_param",
      "page_path",
      "total_pages",
      "has_more",
      "allow_boundary_overlap",
      "next_link",
    ].some((name) => p[name]);
    if (
      other ||
      cursor_param ||
      Object.keys(p.cursor_params ?? {}).length ||
      !t.total_rows
    )
      return `${field} needs one complete REST pagination mode: cursor_params with has_more, or page_param with page_path and total_pages, offset_param or offset_body_path with total_rows, or next_link`;
    if (
      at !== "root" ||
      method !== "REPORT_POST" ||
      !restOffsetPathFree(t.body, path)
    )
      return `${field}.offset_body_path must be a path in a REPORT_POST body that runs through only objects to a field the body doesn't set`;
  }
}

// rest.go's restResponsePath and restBodyWithOffset: at most 255 bytes and 16
// steps, through objects, to a field the body doesn't set.
function restOffsetPathFree(body: unknown, path: string) {
  const steps = path.split(".");
  if (new TextEncoder().encode(path).length > 255 || steps.length > 16)
    return false;
  let value = body;
  return steps.every((step, i) => {
    if (!step || typeof value !== "object" || !value || Array.isArray(value))
      return false;
    const set = Object.hasOwn(value, step);
    if (i === steps.length - 1) return !set;
    value = set ? (value as Record<string, unknown>)[step] : {};
    return true;
  });
}

// rest.go's checks of empty_keys; a child is keyed by its parent's key too.
function restEmptyKeysError({ root, child }: RestDefinition) {
  for (const [at, t, parts] of [
    ["root", root, 0],
    ["child", child, root.key.length],
  ] as const) {
    const empty = t?.empty_keys ?? [];
    if (
      t &&
      empty.length &&
      (parts + t.key.length < 2 ||
        new Set(empty).size !== empty.length ||
        !empty.every((k) => t.key.includes(k)))
    )
      return `REST definition field ${at}.empty_keys must list different key columns of a composite key`;
  }
}

// rest.go's checks of window.history_start.
function restHistoryStartOk({ window, root }: RestDefinition) {
  const since = window?.history_start;
  if (!since) return true;
  return (
    restPastDate(since, window.timezone) && root.key.includes(window.column)
  );
}

// A root that asks from {from} on, with no end, which only a backfill takes.
function restEndless({ window, root }: RestDefinition) {
  const bounds = JSON.stringify([Object.values(root.query ?? {}), root.body]);
  return (
    !!window?.backfill_from &&
    bounds.includes('"{from}"') &&
    !/"\{(?:to|through)\}"/.test(bounds)
  );
}

function restBackfillFromOk({ window, child }: RestDefinition) {
  const since = window?.backfill_from;
  if (!since) return true;
  return (
    !window.history_start &&
    restPastDate(since, window.timezone) &&
    !/\{(?:from|to|through)\}/.test(
      JSON.stringify([Object.values(child?.query ?? {}), child?.body]),
    )
  );
}

function restPastDate(date: string, timezone?: string) {
  return (
    /^\d{4}-\d{2}-\d{2}$/.test(date) &&
    !!new Date(date + "T00:00Z").toJSON()?.startsWith(date) &&
    date < (dayIn(timezone || "UTC") || "")
  );
}

// How many requests a sync reads a history in; none without history_start.
function restHistoryParts({ window }: RestDefinition) {
  if (!window?.history_start) return 0;
  const today = Date.parse(dayIn(window.timezone || "UTC") || ""),
    days = (today - Date.parse(window.history_start)) / 86_400_000;
  return Math.ceil((days + (window.completed_days ? 0 : 1)) / window.days);
}

// The fixture's tables: one row each, or none for an empty source.
function restTables(d: RestDefinition, rows = 1) {
  const columns = (t: RestStream) => {
      const named = restColumnsOf(t);
      return named.length ? named : t.key;
    },
    parentKey = d.root.key.map((key) => "parent_" + key),
    tables = [object(d.root.name, d.root.key, columns(d.root), rows)];
  if (d.child)
    tables.push(
      object(
        d.child.name,
        [...parentKey, ...d.child.key],
        [...columns(d.child), ...parentKey],
        rows,
      ),
    );
  return tables;
}

// rest.go's Discover, in its words. A credential containing "limited" is
// rate limited, "empty" reads no rows (refused unless total_rows says so,
// which the fixture's then does, or allow_empty takes it; a test of a history
// looks at its newest 24 parts alone, so it takes a longer one with a warning,
// and its syncs fail) and "changing"
// reads an API whose rows move between pages, so its test passes and its
// syncs fail until the next. A request_limit of 1 leaves none for a child.
function discoverRest(
  definitionJson: string | undefined,
  secret: string,
  forSync: boolean,
): ConnectorDiscovery | SourceError {
  const d = restDefinition(definitionJson);
  if (typeof d === "string") return invalid(d);
  const parts = restHistoryParts(d),
    unseen = secret.includes("empty") && !forSync && parts > 24,
    outOfPages = invalid(
      "REST page budget exhausted before the read finished; raise request_limit (at most 10000) or read less",
    );
  if (parts > (d.request_limit || 1000)) return outOfPages;
  if (secret.includes("limited"))
    return refused("REST source rate limited the read");
  if (
    secret.includes("empty") &&
    !unseen &&
    !d.root.total_rows &&
    !d.allow_empty
  )
    return refused(
      `REST table ${d.root.name} came back with no rows; Helix keeps the last read and will read it again. Check the credential's read scope, or set allow_empty in the definition if no rows is a real answer`,
    );
  if (d.child && d.request_limit === 1 && !secret.includes("empty"))
    return outOfPages;
  if (forSync && secret.includes("changing"))
    return refused(
      `REST table ${d.root.name} changed while Helix read it (it repeats a row key); Helix will read it again`,
    );
  return {
    tables: restTables(d).map(({ name, key, columns }, i) => ({
      name,
      primaryKey: key,
      columns: columns.map((name) => ({ name })),
      foreignKeys: i
        ? d.root.key.map((key) => ({
            column: "parent_" + key,
            referencedTable: d.root.name,
            referencedColumn: key,
          }))
        : [],
    })),
    ...(unseen && {
      warnings: [
        `REST table ${d.root.name} has no rows in the newest part of its history, all this test could read; a sync reads from history_start on and checks its rows, and any child table, only then. To test more of it, raise the window's days`,
      ],
    }),
  };
}

// apollo.go's Discover, in its words. A key containing "deactivated" is of
// a workspace Apollo turned off (the test fails), "noplan" a team whose
// plan Apollo serves no sequences or emails through its API, "noscope" a key that
// lacks the tasks and outreach emails endpoints, "big" a team with more
// contacts than one search shows, and "lowbudget" one with 40 of the day's
// 600 requests left.
function discoverApollo(secret: string): ConnectorDiscovery | SourceError {
  if (secret.includes("deactivated"))
    return invalid(
      "Apollo turned off API access because this Apollo workspace is no longer active; reactivate it in Apollo, then test the connection again",
    );
  const why = (name: string) =>
    secret.includes("noplan") && (name === "sequences" || name === "emails")
      ? `Apollo serves ${apolloScopes[name]} through its API only to some Apollo plans, and not to this team's`
      : secret.includes("noscope") && (name === "tasks" || name === "emails")
        ? `the API key may not call ${apolloScopes[name]}; tick it for the key in Apollo › Settings › Integrations › API Keys`
        : secret.includes("big") &&
            ["contacts", "contact_lists", "sequence_contacts"].includes(name)
          ? "Apollo's API shows at most 50000 contacts in one search and this team has 61234, so Helix can't read them all; bring the team's contacts under 50000 in Apollo to sync them"
          : "";
  const d = apiDiscovery(
    apolloObjects,
    apolloForeignKeys,
    (name) => !why(name),
    why,
  );
  return secret.includes("lowbudget")
    ? {
        ...d,
        warnings: [
          "Apollo allows this team 40 more requests to api/v1/contacts/search today, shared with its other Apollo apps; a full read of its contacts takes about 19",
        ],
      }
    : d;
}

/** keyHint: the key's type prefix and last four characters, "sk_live…4f2a". */
export function keyHint(key: string, prefixParts: number) {
  if (key.length < 12) return "…";
  // Only parts an underscore ends: "cal_abc…" keeps "cal", never the key.
  const parts = key.split("_"),
    prefix = parts.slice(0, Math.min(prefixParts, parts.length - 1)).join("_");
  return prefix + "…" + key.slice(-4);
}

/** A signed-in source of `kind`: its settings, and no stored credential. */
const signedIn = (
  kind: ConnectorKindName,
  settings: ConnectorConfig,
  workspaceId: string,
): Source => ({ kind, settings, secret: "", workspaceId, signIn: true });

/**
 * Splits a request's config into kind, settings and credential, then checks
 * the settings as the kind's Prepare does. API keys and S3 secrets are
 * trimmed; a database password is kept as sent.
 */
export function prepare(
  config: unknown,
  workspaceId: string,
  // As a signed-in connector: a kind that signs in, without its credential
  // (the broker's token stands for it), and only with the settings a
  // sign-in has (no Google subject; PostHog US Cloud only).
  signIn = false,
): Source | SourceError {
  const c = (config || {}) as Partial<Record<string, any>>;
  // protojson names sharepoint_server's field sharepointServer, sap_hana's
  // sapHana.
  const field = (k: ConnectorKindName) =>
    k.replace(/_([a-z])/g, (_, c: string) => c.toUpperCase());
  const set = kinds.map((k) => k.name).filter((k) => c[field(k)] !== undefined);
  if (set.length !== 1) return invalid("config is required");
  const kind = set[0]!,
    raw = c[field(kind)] || {};
  switch (kind) {
    case "mollie":
      return prepareMollie(raw, workspaceId);
    case "stripe": {
      if (signIn) return signedIn(kind, { stripe: {} }, workspaceId);
      const key = String(raw.apiKey || "").trim();
      if (!/^(sk|rk)_(test|live)_[A-Za-z0-9]+$/.test(key))
        return invalid(
          "enter a Stripe secret or restricted key (sk_… or rk_…)",
        );
      return { kind, settings: { stripe: {} }, secret: key, workspaceId };
    }
    case "workos": {
      const key = String(raw.apiKey || "").trim();
      if (!/^sk_[A-Za-z0-9_]+$/.test(key))
        return invalid("enter a WorkOS API key (sk_…)");
      return { kind, settings: { workos: {} }, secret: key, workspaceId };
    }
    case "posthog": {
      const key = signIn ? "" : String(raw.apiKey || "").trim(),
        p = raw as PostHogConnectorConfig;
      if (!signIn && !/^phx_[A-Za-z0-9_]+$/.test(key))
        return invalid("enter a PostHog personal API key (phx_…)");
      const region = p.region || "us";
      // Pipes' PostHog has no region: signing in reaches US Cloud only.
      if (signIn && region !== "us")
        return invalid(
          "PostHog signs in to US Cloud only; EU Cloud and self-hosted PostHog connect with a personal API key",
        );
      let host = "";
      if (region === "custom") {
        let url: URL | undefined;
        try {
          url = new URL((p.host || "").trim());
        } catch {
          url = undefined;
        }
        if (!url || url.protocol !== "https:" || !url.host || url.username)
          return invalid(
            "enter the HTTPS address of your PostHog, without credentials",
          );
        host = url.origin;
      } else if (region === "us" || region === "eu") {
        if (p.host)
          return invalid("a PostHog host is only used with the custom region");
      } else return invalid("PostHog region must be us, eu or custom");
      const projectId = (p.projectId || "").trim();
      if (projectId && !/^\d+$/.test(projectId))
        return invalid(
          "the PostHog project ID is a number, found in project settings",
        );
      const eventDays = p.eventDays || 30;
      if (eventDays < 1 || eventDays > 365)
        return invalid("PostHog event days must be between 1 and 365");
      return {
        kind,
        settings: {
          posthog: {
            region,
            ...(host ? { host } : {}),
            ...(projectId ? { projectId } : {}),
            eventDays,
          },
        },
        secret: key,
        workspaceId,
        ...(signIn ? { signIn } : {}),
      };
    }
    case "github": {
      const token = signIn ? "" : String(raw.token || "").trim(),
        g = raw as GitHubConnectorConfig;
      if (
        !signIn &&
        !/^(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})$/.test(
          token,
        )
      )
        return invalid(
          "enter a GitHub personal access token (github_pat_… or ghp_…)",
        );
      const repos: string[] = [];
      for (const r of (g.repos || []).map((r) => r.trim())) {
        if (!/^[A-Za-z0-9-]+\/[A-Za-z0-9._-]+$/.test(r))
          return invalid(`"${r}" is not a repository; write it as owner/name`);
        if (!repos.some((seen) => seen.toLowerCase() === r.toLowerCase()))
          repos.push(r);
      }
      if (repos.length > maxGitHubRepos)
        return invalid(`choose at most ${maxGitHubRepos} repositories`);
      const reviewDays = g.reviewDays || 90;
      if (reviewDays < 1 || reviewDays > 365)
        return invalid("review days must be between 1 and 365");
      return {
        kind,
        settings: {
          github: { ...(repos.length ? { repos } : {}), reviewDays },
        },
        secret: token,
        workspaceId,
        ...(signIn ? { signIn } : {}),
      };
    }
    case "linear": {
      if (signIn) return signedIn(kind, { linear: {} }, workspaceId);
      const key = String(raw.apiKey || "").trim();
      if (!/^lin_api_[A-Za-z0-9]+$/.test(key))
        return invalid("enter a Linear personal API key (lin_api_…)");
      return { kind, settings: { linear: {} }, secret: key, workspaceId };
    }
    case "calcom": {
      if (signIn) return signedIn(kind, { calcom: {} }, workspaceId);
      const key = String(raw.apiKey || "").trim();
      if (!/^cal_[A-Za-z0-9_]+$/.test(key))
        return invalid("enter a Cal.com API key (cal_live_… or cal_…)");
      return { kind, settings: { calcom: {} }, secret: key, workspaceId };
    }
    case "granola": {
      const key = String(raw.apiKey || "").trim();
      if (!/^grn_[A-Za-z0-9_-]+$/.test(key))
        return invalid("enter a Granola API key (grn_…)");
      return {
        kind,
        settings: { granola: { transcripts: raw.transcripts === true } },
        secret: key,
        workspaceId,
      };
    }
    case "slack": {
      // Through Helix's Slack app (helixApp), the workspace's install reads
      // it: no token, and at most 90 days. ./data.ts binds it.
      const app = !!raw.helixApp && typeof raw.helixApp === "object";
      const token = signIn || app ? "" : String(raw.botToken || "").trim();
      if (!signIn && !app && !/^xoxb-[A-Za-z0-9-]+$/.test(token))
        return invalid("enter a Slack bot token (xoxb-…)");
      const historyDays = raw.historyDays || 90;
      if (historyDays < 1 || historyDays > (app ? 90 : 365))
        return invalid(
          app
            ? "keep 1 to 90 days of history through Helix Foundry's Slack app"
            : "keep 1 to 365 days of history",
        );
      return {
        kind,
        settings: {
          slack: {
            historyDays,
            ...(app && {
              helixApp: {
                noticeVersion: Number(raw.helixApp.noticeVersion) || 0,
              },
            }),
          },
        },
        secret: token,
        workspaceId,
        ...(signIn ? { signIn } : {}),
      };
    }
    case "databuddy": {
      const key = String(raw.apiKey || "").trim();
      if (!/^dbdy_[A-Za-z0-9_-]+$/.test(key))
        return invalid("enter a Databuddy API key (dbdy_…)");
      const historyDays = raw.historyDays || 90;
      if (historyDays < 1 || historyDays > 365)
        return invalid("keep 1 to 365 days of history");
      const websiteIds: string[] = [];
      for (const id of ((raw.websiteIds || []) as string[]).map((id) =>
        String(id).trim(),
      )) {
        if (!id) return invalid("a website id is empty");
        if (!websiteIds.includes(id)) websiteIds.push(id);
      }
      return {
        kind,
        settings: {
          databuddy: {
            ...(websiteIds.length ? { websiteIds } : {}),
            historyDays,
          },
        },
        secret: key,
        workspaceId,
      };
    }
    case "attio": {
      if (signIn) return signedIn(kind, { attio: {} }, workspaceId);
      // attio.go's check: Attio's tokens are 64 characters (bytes, as Go
      // counts them), with no space or control character.
      const token = String(raw.apiKey || "").trim();
      if (Buffer.byteLength(token) !== 64 || /[\s\p{Cc}]/u.test(token))
        return invalid("enter an Attio access token (64 characters)");
      return { kind, settings: { attio: {} }, secret: token, workspaceId };
    }
    case "hubspot": {
      if (signIn) return signedIn(kind, { hubspot: {} }, workspaceId);
      // hubspot.go's check: pat-, a region (two letters and a digit), then
      // 36 characters.
      const token = String(raw.apiKey || "").trim();
      if (!/^pat-[a-z]{2}[0-9]-[0-9A-Za-z-]{36}$/.test(token))
        return invalid(
          "enter a HubSpot service key or private app access token (pat-…)",
        );
      return { kind, settings: { hubspot: {} }, secret: token, workspaceId };
    }
    case "salesforce": {
      // salesforce.go's checks: an https My Domain under my.salesforce.com
      // (or .mil), its host alone, and a key and secret of at most 255
      // characters with no space or control character.
      const domain = String(raw.myDomain || "").trim(),
        url = URL.canParse(
          domain.includes("://") ? domain : `https://${domain}`,
        )
          ? new URL(domain.includes("://") ? domain : `https://${domain}`)
          : undefined,
        host = url?.hostname || "",
        suffix = [".my.salesforce.com", ".my.salesforce.mil"].find((x) =>
          host.endsWith(x),
        );
      if (
        !url ||
        url.protocol !== "https:" ||
        url.username ||
        url.port ||
        url.search ||
        url.hash ||
        url.pathname.replace(/\//g, "")
      )
        return invalid(
          "enter the org's My Domain URL, such as https://acme.my.salesforce.com",
        );
      if (!suffix)
        return invalid(
          "enter the org's My Domain URL, which ends in .my.salesforce.com (Setup › My Domain), not its lightning.force.com address",
        );
      const name = host.slice(0, -suffix.length);
      if (
        !name ||
        name
          .split(".")
          .some((label) => !/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(label))
      )
        return invalid(
          "enter the org's My Domain URL, such as https://acme.my.salesforce.com",
        );
      const token = (v: string) =>
        !!v && v.length <= 255 && !/[\s\p{Cc}]/u.test(v);
      const consumerKey = String(raw.consumerKey || "").trim(),
        secret = String(raw.consumerSecret || "").trim();
      if (!token(consumerKey))
        return invalid("enter the External Client App's consumer key");
      if (!token(secret))
        return invalid("enter the External Client App's consumer secret");
      return {
        kind,
        settings: {
          salesforce: { myDomain: `https://${host}`, consumerKey },
        },
        secret,
        workspaceId,
      };
    }
    case "notion": {
      // notion.go's Prepare: its tables, each once (none: every table), and
      // which pages it reads; database rows only keeps the pages table to
      // the chosen databases' rows, so it needs that table and a
      // database's.
      const tables = [
          ...new Set(
            ((raw.tables || []) as unknown[]).map((t) => String(t).trim()),
          ),
        ].filter(Boolean),
        pages = raw.pages ?? "NOTION_PAGES_UNSPECIFIED";
      if (
        pages !== "NOTION_PAGES_UNSPECIFIED" &&
        pages !== "NOTION_PAGES_DATABASE_ROWS"
      )
        return invalid(
          "read every shared page, or only the rows of the chosen databases",
        );
      const rowsOnly = pages === "NOTION_PAGES_DATABASE_ROWS";
      if (rowsOnly && tables.length && !tables.includes("pages"))
        return invalid(
          "database rows only keeps the pages table to the chosen databases' rows: choose the pages table too",
        );
      if (
        rowsOnly &&
        tables.length &&
        !tables.some((t) => t !== "users" && t !== "pages")
      )
        return invalid(
          "database rows only keeps the pages table to the chosen databases' rows: choose a database's table too",
        );
      const notion: NotionConnectorConfig = {
        ...(tables.length ? { tables } : {}),
        ...(rowsOnly ? { pages } : {}),
      };
      if (signIn) return signedIn(kind, { notion }, workspaceId);
      const token = String(raw.token || "").trim();
      if (!/^(ntn|secret)_[A-Za-z0-9]+$/.test(token))
        return invalid("enter a Notion integration secret (ntn_…)");
      return { kind, settings: { notion }, secret: token, workspaceId };
    }
    case "google": {
      // Drive folders, as google.go's googleFolderIDs takes them: set, even
      // empty, it is a scope of 1 to 50 Drive ids, trimmed, each once.
      let driveFolders: GoogleDriveFolders | undefined;
      if (raw.driveFolders) {
        const ids: string[] = [];
        for (const typed of (raw.driveFolders.folderIds || []) as string[]) {
          const id = String(typed).trim();
          if (!/^[A-Za-z0-9_-]{1,128}$/.test(id))
            return invalid(
              `a Drive folder is named by its id, the part of its link after /folders/: ${JSON.stringify(id)} is not one`,
            );
          if (!ids.includes(id)) ids.push(id);
        }
        if (!ids.length)
          return invalid(
            "choose at least one Drive folder, or leave the folders out to read every file the user can open",
          );
        if (ids.length > 50) return invalid("choose at most 50 Drive folders");
        if (raw.driveFolders.pdfSetPerFolder && ids.length > 16)
          return invalid(
            "a PDF set for each folder takes at most 16 Drive folders; name fewer, or keep every folder's PDFs in one set",
          );
        driveFolders = {
          folderIds: ids,
          ...(raw.driveFolders.pdfSetPerFolder
            ? { pdfSetPerFolder: true }
            : {}),
        };
      }
      const scope = driveFolders ? { driveFolders } : {};
      // Signed in, it reads as the person who signed in: no service account,
      // and a subject is refused (a blank one is none).
      if (signIn) {
        if (String(raw.subject || "").trim())
          return invalid(
            "a signed-in Google Workspace connector reads as the user who signed in, and acts as no other",
          );
        const eventDays = raw.eventDays || 90;
        if (eventDays < 1 || eventDays > 365)
          return invalid("keep 1 to 365 days of past events");
        return signedIn(kind, { google: { eventDays, ...scope } }, workspaceId);
      }
      const key = String(raw.serviceAccountKey || "").trim();
      if (!serviceAccount(key))
        return invalid("paste the service account's JSON key");
      const subject = String(raw.subject || "")
        .trim()
        .toLowerCase();
      if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(subject))
        return invalid("enter the email of the Workspace user Foundry acts as");
      const eventDays = raw.eventDays || 90;
      if (eventDays < 1 || eventDays > 365)
        return invalid("keep 1 to 365 days of past events");
      return {
        kind,
        settings: { google: { subject, eventDays, ...scope } },
        secret: key,
        workspaceId,
      };
    }
    case "postgres":
    case "mysql":
    case "sqlserver": {
      const s = prepareDatabase(kind, raw);
      if ("code" in s) return s;
      const settings = { [kind]: s } as ConnectorConfig;
      return {
        kind,
        settings,
        secret: String(raw.password || ""),
        workspaceId,
      };
    }
    case "oracle": {
      const password = String(raw.password || ""),
        s = prepareOracle(raw, password);
      if ("code" in s) return s;
      return { kind, settings: { oracle: s }, secret: password, workspaceId };
    }
    case "sap_hana": {
      // As connector/sap_hana.go's Prepare: the host may be pasted as SAP
      // HANA Cloud Central's SQL endpoint, host:port, and names fold as SAP
      // HANA folds them.
      const text = (v: unknown) => String(v || "").trim(),
        name = (n: string) =>
          n.length >= 2 && n.startsWith('"') && n.endsWith('"')
            ? n.slice(1, -1).replaceAll('""', '"')
            : /^[A-Za-z_][A-Za-z0-9_#$]*$/.test(n)
              ? n.toUpperCase()
              : n,
        table = (t: string) => {
          const dot = t.indexOf(".");
          return dot < 0
            ? t
            : name(t.slice(0, dot)) + "." + name(t.slice(dot + 1));
        },
        list = (v: unknown, fold: (n: string) => string) => [
          ...new Set(
            ((v as string[]) || []).map((n) => fold(text(n))).filter(Boolean),
          ),
        ];
      let host = text(raw.host),
        port = Number(raw.port) || 0;
      const endpoint = /^(.+):(\d+)$/.exec(host);
      if (endpoint && !host.includes("::")) {
        const named = Number(endpoint[2]);
        if (port && port !== named)
          return invalid(
            `the host names port ${named} but the port is ${port}; give one`,
          );
        [host, port] = [endpoint[1]!, named];
      }
      if (!host || /[/\s@]/.test(host) || host.includes(":"))
        return invalid(
          "enter the SQL endpoint's host, such as the one SAP HANA Cloud Central's Copy SQL Endpoint gives",
        );
      const user = text(raw.user);
      if (!user) return invalid("enter the database user");
      if (!raw.password) return invalid("enter the database user's password");
      port ||= 443;
      if (port < 1 || port > 65535)
        return invalid("the SQL port must be between 1 and 65535");
      if (raw.disableTls && /\.hanacloud\.ondemand\.com$/i.test(host))
        return invalid(
          "SAP HANA Cloud takes TLS connections only; choose Require TLS",
        );
      const ca = raw.disableTls ? "" : String(raw.ca || "");
      if (ca && !ca.includes("-----BEGIN CERTIFICATE-----"))
        return invalid("the CA certificate is not a PEM certificate");
      const schemas = list(raw.schemas, name),
        tables = list(raw.tables, table);
      for (const t of tables) {
        const [schema, rest] = [t.split(".")[0]!, t.slice(t.indexOf(".") + 1)];
        if (!t.includes(".") || !schema || !rest)
          return invalid(`name table ${t} as SCHEMA.TABLE`);
        if (schemas.length && !schemas.includes(schema))
          return invalid(
            `table ${t} is in schema ${schema}, which is not chosen`,
          );
      }
      const cursorColumns: Record<string, string> = {};
      for (const [t, c] of Object.entries(raw.cursorColumns || {})) {
        const [tt, cc] = [table(text(t)), name(text(c))];
        if (!tt || !cc) continue;
        if (!tt.includes("."))
          return invalid(
            `name cursor column ${cc}'s table ${tt} as SCHEMA.TABLE`,
          );
        if (tables.length && !tables.includes(tt))
          return invalid(
            `cursor column ${cc} names table ${tt}, which is not chosen`,
          );
        cursorColumns[tt] = cc;
      }
      return {
        kind,
        settings: {
          sapHana: {
            host,
            port,
            user,
            ...(schemas.length ? { schemas } : {}),
            ...(tables.length ? { tables } : {}),
            ...(raw.disableTls ? { disableTls: true } : {}),
            ...(ca ? { ca } : {}),
            ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
          },
        },
        // Sent byte for byte, as a database password.
        secret: String(raw.password),
        workspaceId,
      };
    }
    case "snowflake": {
      // As connector/snowflake.go's Prepare: the account may be pasted as
      // its URL, and the key must be unencrypted PKCS#8.
      const account = String(raw.account || "")
          .trim()
          .toLowerCase()
          .replace(/\/$/, "")
          .replace(/^https:\/\//, "")
          .replace(/\.snowflakecomputing\.com$/, ""),
        key = String(raw.privateKey || "").trim(),
        text = (v: unknown) => String(v || "").trim(),
        list = (v: unknown) => [
          ...new Set(((v as string[]) || []).map(text).filter(Boolean)),
        ];
      if (
        !/^[A-Za-z0-9]([A-Za-z0-9_-]*[A-Za-z0-9])?(\.[A-Za-z0-9-]+)*$/.test(
          account,
        )
      )
        return invalid(
          "enter the account identifier, such as myorg-myaccount (Admin › Accounts in Snowsight)",
        );
      if (!text(raw.user)) return invalid("enter the Snowflake user");
      if (!text(raw.warehouse))
        return invalid("enter the warehouse the reads run on");
      if (!text(raw.database)) return invalid("enter the database to read");
      if (key.startsWith("-----BEGIN ENCRYPTED PRIVATE KEY-----"))
        return invalid(
          "the private key is encrypted; make an unencrypted one with openssl pkcs8 -topk8 -nocrypt",
        );
      if (key.startsWith("-----BEGIN RSA PRIVATE KEY-----"))
        return invalid(
          "the private key must be PKCS#8 (BEGIN PRIVATE KEY); convert it with openssl pkcs8 -topk8 -nocrypt",
        );
      if (!key.startsWith("-----BEGIN PRIVATE KEY-----"))
        return invalid(
          "paste the private key in PEM, from -----BEGIN PRIVATE KEY----- to -----END PRIVATE KEY-----",
        );
      const schemas = list(raw.schemas),
        tables = list(raw.tables);
      for (const t of tables) {
        const schema = t.split(".")[0]!;
        if (!t.includes(".") || !schema || t.endsWith("."))
          return invalid(`name table ${t} as SCHEMA.TABLE`);
        if (schemas.length && !schemas.includes(schema))
          return invalid(
            `table ${t} is in schema ${schema}, which is not chosen`,
          );
      }
      const cursorColumns: Record<string, string> = {};
      for (const [table, column] of Object.entries(raw.cursorColumns || {})) {
        if (!text(table) || !text(column)) continue;
        if (tables.length && !tables.includes(text(table)))
          return invalid(
            `cursor column ${text(column)} names table ${text(table)}, which is not chosen`,
          );
        cursorColumns[text(table)] = text(column);
      }
      return {
        kind,
        settings: {
          snowflake: {
            account,
            user: text(raw.user),
            ...(text(raw.role) ? { role: text(raw.role) } : {}),
            warehouse: text(raw.warehouse),
            database: text(raw.database),
            ...(schemas.length ? { schemas } : {}),
            ...(tables.length ? { tables } : {}),
            ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
          },
        },
        secret: key,
        workspaceId,
      };
    }
    case "bigquery": {
      // As connector/bigquery.go's Prepare: an empty project is the key's;
      // a dataset or table pasted with its project drops it.
      const key = String(raw.serviceAccountKey || "").trim();
      if (!serviceAccount(key))
        return invalid(
          "paste the service account's JSON key (IAM & Admin › Service accounts › Keys › Add key › Create new key › JSON)",
        );
      const keyProject = String(
          (JSON.parse(key) as { project_id?: unknown }).project_id || "",
        ),
        project =
          String(raw.project || "")
            .trim()
            .toLowerCase() || keyProject,
        bare = (v: string) => {
          const t = v.trim();
          for (const sep of [".", ":"])
            if (t.startsWith(project + sep)) return t.slice(project.length + 1);
          return t;
        },
        list = (v: unknown) => [
          ...new Set(((v as string[]) || []).map(bare).filter(Boolean)),
        ];
      if (
        !/^([a-z0-9][a-z0-9.-]*[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$/.test(
          project,
        )
      )
        return invalid(
          "enter the project ID that holds the datasets, such as my-project-123 (the project picker in the Google Cloud console shows it)",
        );
      const datasets = list(raw.datasets),
        tables = list(raw.tables);
      for (const d of datasets)
        if (!/^[A-Za-z0-9_]{1,1024}$/.test(d))
          return invalid(
            `dataset ${d}: a dataset ID has only letters, digits and underscores, and is in project ${project}`,
          );
      for (const t of tables) {
        const [dataset, ...rest] = t.split("."),
          name = rest.join(".");
        if (
          !/^[A-Za-z0-9_]{1,1024}$/.test(dataset!) ||
          !name ||
          [...name].some((c) => c === "`" || c === "\\" || c < " ")
        )
          return invalid(`name table ${t} as DATASET.TABLE`);
        if (datasets.length && !datasets.includes(dataset!))
          return invalid(
            `table ${t} is in dataset ${dataset}, which is not chosen`,
          );
      }
      const cursorColumns: Record<string, string> = {};
      for (const [table, column] of Object.entries(raw.cursorColumns || {})) {
        const [t, col] = [bare(table), String(column || "").trim()];
        if (!t || !col) continue;
        if (tables.length && !tables.includes(t))
          return invalid(
            `cursor column ${col} names table ${t}, which is not chosen`,
          );
        cursorColumns[t] = col;
      }
      return {
        kind,
        settings: {
          bigquery: {
            project,
            ...(datasets.length ? { datasets } : {}),
            ...(tables.length ? { tables } : {}),
            ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
          },
        },
        secret: key,
        workspaceId,
      };
    }
    case "clickhouse": {
      // As connector/clickhouse.go's Prepare: the host may be pasted as a
      // URL (its scheme sets TLS, its port the port) or as host:port.
      const text = (v: unknown) => String(v || "").trim(),
        list = (v: unknown) => [
          ...new Set(((v as string[]) || []).map(text).filter(Boolean)),
        ];
      let host = text(raw.host),
        port = Number(raw.port) || 0,
        disableTls = !!raw.disableTls;
      if (host.includes("://")) {
        let u: URL;
        try {
          u = new URL(host);
        } catch {
          return invalid(
            "enter the ClickHouse server's host name, or its https:// URL",
          );
        }
        if (!["https:", "http:"].includes(u.protocol) || !u.hostname)
          return invalid(
            "enter the ClickHouse server's host name, or its https:// URL",
          );
        host = u.hostname;
        disableTls ||= u.protocol === "http:";
        if (!port && u.port) port = Number(u.port);
      } else if (/^[^:]+:\d+$/.test(host) && !port) {
        port = Number(host.split(":")[1]);
        host = host.split(":")[0]!;
      }
      if (!host || /[/\s@?#[\]:]/.test(host))
        return invalid("enter the ClickHouse server's host name or IP address");
      if (!text(raw.user)) return invalid("enter the ClickHouse user");
      if (!raw.password) return invalid("enter the ClickHouse user's password");
      port ||= disableTls ? 8123 : 8443;
      if (port < 1 || port > 65535)
        return invalid("the port must be between 1 and 65535");
      if (raw.ca && !String(raw.ca).includes("-----BEGIN CERTIFICATE-----"))
        return invalid("the CA certificate is not a PEM certificate");
      const databases = list(raw.databases),
        tables = list(raw.tables);
      const system = databases.find((d) =>
        ["system", "INFORMATION_SCHEMA", "information_schema"].includes(d),
      );
      if (system)
        return invalid(
          `${system} is ClickHouse's own database; choose the databases that hold your tables`,
        );
      const checkTable = (t: string) => {
        const [db, ...rest] = t.split(".");
        if (!db || !rest.join("."))
          return invalid(`name table ${t} as DATABASE.TABLE`);
        if (databases.length && !databases.some((d) => t.startsWith(d + ".")))
          return invalid(
            `table ${t} is in database ${db}, which is not chosen`,
          );
      };
      for (const t of tables) {
        const bad = checkTable(t);
        if (bad) return bad;
      }
      const named = (table: string, what: string) =>
        checkTable(table) ||
        (tables.length && !tables.includes(table)
          ? invalid(`${what} names table ${table}, which is not chosen`)
          : undefined);
      const cursorColumns: Record<string, string> = {};
      for (const [table, column] of Object.entries(raw.cursorColumns || {})) {
        if (!text(table) || !text(column)) continue;
        const bad = named(text(table), `cursor column ${text(column)}`);
        if (bad) return bad;
        cursorColumns[text(table)] = text(column);
      }
      const keyColumns: Record<string, { columns: string[] }> = {};
      for (const [table, key] of Object.entries(
        (raw.keyColumns || {}) as Record<string, { columns?: string[] }>,
      )) {
        const columns = list(key.columns);
        if (!text(table) || !columns.length) continue;
        const bad = named(text(table), `key columns ${columns.join(", ")}`);
        if (bad) return bad;
        keyColumns[text(table)] = { columns };
      }
      return {
        kind,
        settings: {
          clickhouse: {
            host,
            port,
            user: text(raw.user),
            ...(databases.length ? { databases } : {}),
            ...(tables.length ? { tables } : {}),
            ...(disableTls ? { disableTls: true } : {}),
            ...(raw.ca ? { ca: String(raw.ca) } : {}),
            ...(Object.keys(cursorColumns).length ? { cursorColumns } : {}),
            ...(Object.keys(keyColumns).length ? { keyColumns } : {}),
          },
        },
        // Kept byte for byte, as a database's password.
        secret: String(raw.password),
        workspaceId,
      };
    }
    case "s3":
      return prepareS3(raw, workspaceId);
    case "redshift":
      return prepareRedshift(raw, workspaceId);
    case "databricks":
      return prepareDatabricks(raw, workspaceId);
    case "mongodb":
      return prepareMongoDB(raw, workspaceId);
    case "convex":
      return prepareConvex(raw, workspaceId);
    case "shopify":
      return prepareShopify(raw, workspaceId);
    case "klaviyo":
      return prepareKlaviyo(raw, workspaceId);
    case "meta_ads":
      return prepareMetaAds(raw, workspaceId);
    case "google_ads":
      return prepareGoogleAds(raw, workspaceId);
    case "microsoft_ads": {
      const clientId = String(raw.clientId || "")
        .trim()
        .toLowerCase();
      const customerId = String(raw.customerId || "").trim();
      const accountId = String(raw.accountId || "").trim();
      const historyStart = String(raw.historyStart || "").trim();
      if (
        !/^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(clientId) ||
        ![customerId, accountId].every(
          (id) =>
            /^[1-9][0-9]*$/.test(id) &&
            BigInt(id) <= BigInt("9223372036854775807"),
        )
      ) {
        return invalid(
          "enter the Entra application ID and numeric Microsoft Advertising customer and account IDs",
        );
      }
      const start = new Date(historyStart + "T00:00:00Z"),
        settled = isoDay(new Date(Date.now() - 2 * 86_400_000));
      if (
        historyStart &&
        (isNaN(start.getTime()) ||
          isoDay(start) !== historyStart ||
          historyStart > settled)
      )
        return invalid(
          "history start must be YYYY-MM-DD and at least two days ago",
        );
      const secret = String(raw.credentialsJson || "").trim();
      try {
        const grant = JSON.parse(secret);
        if (
          !["client_secret", "refresh_token", "developer_token"].every(
            (key) =>
              typeof grant?.[key] === "string" &&
              /^[!-~]+$/.test(grant[key].trim()),
          )
        )
          throw new Error();
      } catch {
        return invalid(
          "enter the Microsoft Ads client secret, refresh token and developer token",
        );
      }
      return {
        kind,
        settings: {
          microsoftAds: {
            clientId,
            customerId,
            accountId,
            ...(historyStart ? { historyStart } : {}),
          },
        },
        secret,
        workspaceId,
      };
    }
    case "amazon_seller":
      return prepareAmazonSeller(raw, workspaceId);
    case "triple_whale":
      return prepareTripleWhale(raw, workspaceId);
    case "paypal":
      return preparePaypal(raw, workspaceId);
    case "ebay":
      return prepareEbay(raw, workspaceId);
    case "sevdesk": {
      // sevdesk.go's checks: 32 hexadecimal characters, and tables it has,
      // kept in its tables' order.
      const token = String(raw.apiKey || "").trim();
      if (!/^[0-9a-fA-F]{32}$/.test(token))
        return invalid(
          "a sevdesk API token is 32 hexadecimal characters; copy it from Erweiterungen › API",
        );
      const chosen = (raw.tables || [])
        .map((t: string) => t.trim())
        .filter(Boolean);
      const unknown = chosen.find(
        (t: string) => !sevdeskObjects.some((o) => o.name === t),
      );
      if (unknown)
        return invalid(
          `sevdesk has no table "${unknown}"; test the connection and choose among its tables`,
        );
      const tables = sevdeskObjects
        .map((o) => o.name)
        .filter((n) => chosen.includes(n));
      return {
        kind,
        settings: {
          sevdesk: {
            ...(tables.length ? { tables } : {}),
            ...(raw.files === true ? { files: true } : {}),
          },
        },
        secret: token,
        workspaceId,
      };
    }
    case "dealhub": {
      // dealhub.go's Prepare: a secret with no space, a client ID with no
      // space or dot, and a host under dealhub.io, typed as a host or an
      // https URL on it.
      const secret = String(raw.clientSecret || "").trim(),
        clientId = String(raw.clientId || "").trim();
      if (!secret || secret.length > 1024 || /[\s\p{Cc}]/u.test(secret))
        return invalid(
          "enter the client secret of a DealHub API token, made in Control Panel › System Settings › API Settings",
        );
      let typed = String(raw.host || "")
        .trim()
        .toLowerCase();
      if (typed && !typed.includes("://")) typed = "https://" + typed;
      let host = "";
      try {
        const u = new URL(typed);
        // A typed port, even 443, which URL drops, is refused.
        const ported = /^[^:]*:\/\/[^/?#]*:\d*(?:[/?#]|$)/.test(typed);
        if (u.protocol === "https:" && !u.username && !u.port && !ported)
          host = u.hostname;
      } catch {
        // Not a URL: refused below.
      }
      if (!/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.dealhub\.io$/.test(host))
        return invalid(
          "choose your DealHub instance's host: service-us2.dealhub.io (US), service-eu2.dealhub.io (EU), api.dealhub.io, or another <name>.dealhub.io host, such as a sandbox's",
        );
      if (clientId.length > 256 || /[\s\p{Cc}.]/u.test(clientId))
        return invalid(
          "a DealHub client ID has no spaces or dots; copy it from Control Panel › System Settings › API Settings",
        );
      return {
        kind,
        settings: { dealhub: { host, ...(clientId && { clientId }) } },
        secret,
        workspaceId,
      };
    }
    case "rest": {
      const secret = String(raw.credential || ""),
        definitionJson = String(raw.definitionJson || ""),
        definition = restDefinition(definitionJson);
      if (typeof definition === "string") return invalid(definition);
      if (
        !secret ||
        (definition.auth === "basic"
          ? !/^[^:]+:.*$/.test(secret)
          : definition.auth === "hmac_sha256"
            ? !/^[^:]+:.+$/.test(secret)
            : /\s/.test(secret))
      )
        return invalid(
          "enter a read-only bearer token, a basic username:password credential or a signing key:secret",
        );
      return {
        kind,
        settings: { rest: { definitionJson } },
        secret,
        workspaceId,
      };
    }
    case "apollo": {
      // apollo.go's check: printable ASCII, no space, of a sane length.
      const key = String(raw.apiKey || "").trim();
      if (key.length < 12 || key.length > 200 || !/^[!-~]+$/.test(key))
        return invalid(
          "enter an Apollo API key, from Settings › Integrations › API Keys in Apollo",
        );
      return { kind, settings: { apollo: {} }, secret: key, workspaceId };
    }
    case "atlassian":
      return prepareAtlassian(raw, workspaceId);
    case "microsoft365": {
      // microsoft365.go's checks: a client secret's value, a tenant's GUID or
      // domain, the app's GUID, and each site as its address or Graph id.
      const secret = String(raw.clientSecret || "").trim(),
        tenantId = String(raw.tenantId || "")
          .trim()
          .toLowerCase(),
        clientId = String(raw.clientId || "")
          .trim()
          .toLowerCase(),
        guid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
      if (
        secret.length < 16 ||
        secret.length > 256 ||
        /[^\x21-\x7e]/.test(secret)
      )
        return invalid(
          "paste the client secret's value (not its ID) from the app registration's Certificates & secrets",
        );
      if (
        !guid.test(tenantId) &&
        !/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/.test(
          tenantId,
        )
      )
        return invalid(
          "enter the directory (tenant) ID from the app registration's Overview",
        );
      if (!guid.test(clientId))
        return invalid(
          "enter the application (client) ID from the app registration's Overview",
        );
      const sites: string[] = [];
      for (const given of (raw.sites || []) as string[]) {
        const site = String(given).trim().toLowerCase();
        let normal = "";
        if (
          /^[a-z0-9.-]+\.sharepoint\.com,[0-9a-f-]{36},[0-9a-f-]{36}$/.test(
            site,
          )
        )
          normal = site;
        else {
          const u = URL.canParse(site) ? new URL(site) : undefined;
          if (u?.hostname.endsWith("-my.sharepoint.com"))
            return invalid(
              `"${given}" is a OneDrive; read OneDrive instead of naming it as a site`,
            );
          if (
            u?.protocol === "https:" &&
            u.hostname.endsWith(".sharepoint.com") &&
            !u.port &&
            !u.search &&
            !u.hash &&
            !u.username &&
            !u.pathname.includes(":")
          )
            normal = `https://${u.hostname}${u.pathname.replace(/\/+$/, "")}`;
        }
        if (!normal)
          return invalid(
            `enter each site as its address, such as https://contoso.sharepoint.com/sites/sales, or its Graph site id ("${given}" is neither)`,
          );
        if (!sites.includes(normal)) sites.push(normal);
      }
      if (sites.length > 100)
        return invalid(
          "name at most 100 sites, or none to read every site the app may",
        );
      return {
        kind,
        settings: {
          microsoft365: {
            tenantId,
            clientId,
            sites,
            oneDrive: !!raw.oneDrive,
            ...(raw.teams ? { teams: true } : {}),
          },
        },
        secret,
        workspaceId,
      };
    }
    case "powerbi": {
      // powerbi.go's checks: a client secret's value, a tenant's GUID or
      // domain, the app's GUID, and each workspace as its ID or address.
      const secret = String(raw.clientSecret || "").trim(),
        tenantId = String(raw.tenantId || "")
          .trim()
          .toLowerCase(),
        clientId = String(raw.clientId || "")
          .trim()
          .toLowerCase(),
        guid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
      if (
        secret.length < 16 ||
        secret.length > 256 ||
        /[^\x21-\x7e]/.test(secret)
      )
        return invalid(
          "paste the client secret's value (not its ID) from the app registration's Certificates & secrets",
        );
      if (
        !guid.test(tenantId) &&
        !/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/.test(
          tenantId,
        )
      )
        return invalid(
          "enter the directory (tenant) ID from the app registration's Overview",
        );
      if (!guid.test(clientId))
        return invalid(
          "enter the application (client) ID from the app registration's Overview",
        );
      const workspaces: string[] = [];
      for (const given of (raw.workspaces || []) as string[]) {
        let id = String(given).trim().toLowerCase();
        const address = /\/groups\/([0-9a-f-]{36})(\/|$|\?)/.exec(id);
        if (address && id.startsWith("https://")) id = address[1];
        if (!guid.test(id))
          return invalid(
            `enter each workspace as its ID, or its address in Power BI (https://app.powerbi.com/groups/<ID>/…); "${given}" is neither`,
          );
        if (!workspaces.includes(id)) workspaces.push(id);
      }
      if (workspaces.length > 100)
        return invalid(
          "name at most 100 workspaces, or none to read every workspace the app is in",
        );
      const tables = [
        ...new Set(
          ((raw.tables || []) as string[])
            .map((t) => String(t).trim())
            .filter(Boolean),
        ),
      ];
      return {
        kind,
        settings: {
          powerbi: {
            tenantId,
            clientId,
            workspaces,
            ...(tables.length ? { tables } : {}),
          },
        },
        secret,
        workspaceId,
      };
    }
    case "events": {
      // A description, a text field and an id field, each only when sent (null is not
      // sent, as protojson reads it), so an update that leaves one out
      // keeps it. The fields a request declares are its schema's, not its
      // settings': ./data.ts checks and keeps them, and locks the text field.
      const events: EventsConnectorConfig = {};
      if (raw.description != null) {
        events.description = String(raw.description).trim();
        const n = [...events.description].length;
        if (n > MAX_EVENT_DESCRIPTION)
          return invalid(
            `a description holds at most ${MAX_EVENT_DESCRIPTION} characters; this one holds ${n}`,
          );
      }
      if (raw.textField != null) {
        events.textField = String(raw.textField);
        // "" clears it.
        const problem = events.textField && textFieldProblem(events.textField);
        if (problem) return invalid(problem);
      }
      if (raw.idField != null) {
        events.idField = String(raw.idField);
        // "id" is the one beside the data.
        const problem =
          !["", "id"].includes(events.idField) &&
          textFieldProblem(events.idField);
        if (problem) return invalid(problem);
      }
      return { kind, settings: { events }, secret: "", workspaceId };
    }
    case "clay": {
      // An API source's settings and Clay's key column, as the backend's
      // eventsKind with clay set prepares them.
      const clay: ClayConnectorConfig = {};
      if (raw.apiKey) return invalid("a Clay source takes no key");
      if (raw.description != null) {
        clay.description = String(raw.description).trim();
        const n = [...clay.description].length;
        if (n > MAX_EVENT_DESCRIPTION)
          return invalid(
            `a description holds at most ${MAX_EVENT_DESCRIPTION} characters; this one holds ${n}`,
          );
      }
      if (raw.keyColumn != null) {
        clay.keyColumn = String(raw.keyColumn).trim();
        const n = [...clay.keyColumn].length;
        if (n > MAX_CLAY_KEY_COLUMN)
          return invalid(
            `a key column's name holds at most ${MAX_CLAY_KEY_COLUMN} characters; this one holds ${n}`,
          );
        // eslint-disable-next-line no-control-regex
        if (/[\u0000-\u001f\u007f-\u009f]/.test(clay.keyColumn))
          return invalid(
            "a key column's name is one line of text: Clay's name for the column",
          );
      }
      if (raw.textField != null) {
        clay.textField = String(raw.textField);
        const problem = clay.textField && textFieldProblem(clay.textField);
        if (problem) return invalid(problem);
      }
      return { kind, settings: { clay }, secret: "", workspaceId };
    }
    case "sharepoint_server": {
      // A description alone: its Helix Gateway pushes with send tokens.
      if (raw.apiKey !== undefined)
        return invalid(
          "a SharePoint Server connection takes no key: its Helix Gateway sends with a send token",
        );
      const description = String(raw.description || "").trim(),
        n = [...description].length;
      if (n > MAX_EVENT_DESCRIPTION)
        return invalid(
          `a description holds at most ${MAX_EVENT_DESCRIPTION} characters; this one holds ${n}`,
        );
      return {
        kind,
        settings: { sharepointServer: { description } },
        secret: "",
        workspaceId,
      };
    }
  }
}

/**
 * Proves the credential and lists what it reads, as the kind's Discover
 * does. It may complete the settings (the PostHog project, the S3 region).
 * `forSync` is a sync's discovery (the Source's ForSync), which skips what
 * only a test checks.
 */
export function discover(
  src: Source,
  forSync = false,
): { discovery: ConnectorDiscovery; settings: ConnectorConfig } | SourceError {
  const s = src.settings;
  if ("s3" in s) return discoverS3(src, s.s3);
  // Nothing to dial: one table, events, keyed by the pieces' ids, whose
  // fields come with the first pieces.
  if ("events" in s || "clay" in s)
    return {
      discovery: {
        tables: [
          {
            name: "events",
            columns: columnsOf(new Map()),
            primaryKey: ["id"],
          },
        ],
      },
      settings: s,
    };
  // Nothing to dial: one table of the documents its gateway pushed.
  if ("sharepointServer" in s)
    return {
      discovery: {
        tables: [
          { name: "documents", columns: [], primaryKey: ["external_id"] },
        ],
      },
      settings: s,
    };
  if ("snowflake" in s) {
    const d = discoverSnowflake(s.snowflake, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("oracle" in s) {
    const d = discoverOracle(s.oracle, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("redshift" in s) {
    const d = discoverRedshift(src, s.redshift);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("databricks" in s) {
    const d = discoverDatabricks(s.databricks, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("sapHana" in s) {
    const d = discoverSapHana(s.sapHana, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("bigquery" in s) {
    const d = discoverBigQuery(s.bigquery, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("clickhouse" in s) {
    const d = discoverClickHouse(s.clickhouse, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  // Discover decides whether change streams follow it (a deployment that
  // isn't a standalone server), as the backend's does.
  if ("mongodb" in s) {
    const d = discoverMongoDB(s.mongodb, src.secret);
    if ("code" in d) return d;
    const standalone = mongoURI(s.mongodb.connectionString || "")!.hosts.some(
      (h) => h.includes("standalone"),
    );
    return {
      discovery: d,
      settings: {
        mongodb: {
          ...s.mongodb,
          ...(standalone ? {} : { changeStreams: true }),
        },
      },
    };
  }
  if ("convex" in s) {
    const d = discoverConvex(s.convex, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("shopify" in s) {
    const d = discoverShopify(s.shopify, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("googleAds" in s)
    return discoverGoogleAds(s.googleAds, src.secret, forSync);
  if ("microsoftAds" in s) {
    // A refresh token containing "expired" is no longer accepted, and a client
    // secret containing "bad" is refused, as microsoft_ads.go says each.
    const grant = JSON.parse(src.secret);
    if (grant.client_secret.includes("bad"))
      return {
        ...refused(
          "Microsoft doesn't accept this application ID and client secret, or the secret expired; check them and enter them again",
        ),
        rejected: true,
      };
    if (grant.refresh_token.includes("expired"))
      return {
        ...refused(
          "Microsoft no longer accepts the refresh token: it was revoked, or no sync has used it for about 90 days; get a new refresh token and enter it with the client secret and developer token",
        ),
        rejected: true,
      };
    return {
      discovery: apiDiscovery(microsoftAdsObjects, {}, () => true),
      settings: s,
    };
  }
  if ("paypal" in s) return discoverPaypal(s, src.secret);
  if ("amazonSeller" in s) {
    const d = discoverAmazonSeller(s.amazonSeller, src.secret, forSync);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("ebay" in s) {
    const d = discoverEbay(s.ebay, src.secret, forSync);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  const db = databaseOf(s);
  if (db) {
    const kind = databaseKinds.find((k) => k in s)!,
      d = discoverDatabase(kind, db, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("atlassian" in s) {
    const d = discoverAtlassian(src, s.atlassian);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("dealhub" in s) {
    const d = discoverDealhub(s.dealhub, src.secret, forSync);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if (src.secret.includes("bad"))
    return {
      ...refused(
        (
          {
            mollie: "Mollie rejected this access token",
            stripe: "Stripe rejected this key; check it and test again",
            workos: "WorkOS rejected this key; check it and test again",
            posthog:
              "PostHog rejected this key; check it and the region, then test again",
            github: "GitHub rejected this token; check it and enter it again",
            linear: "Linear rejected this key; check it and enter it again",
            calcom: "Cal.com rejected this key; check it and enter it again",
            granola: "Granola rejected this key; check it and enter it again",
            slack: "Slack rejected this token; check it and enter it again",
            notion: "Notion rejected this secret; check it and enter it again",
            google:
              "Google rejected this service account key; check it and paste it again",
            databuddy:
              "Databuddy rejected this key; check it and enter it again",
            attio: "Attio rejected this token; check it and enter it again",
            hubspot: "HubSpot rejected this token; check it and enter it again",
            klaviyo:
              "Klaviyo rejected this private API key; check it and enter it again",
            meta_ads:
              "Meta rejected this access token (expired, revoked, or its system user was removed); generate a new one and enter it again",
            triple_whale:
              "Triple Whale rejected the API key; check that it hasn't expired (keys last 90 days unless made otherwise) or been revoked under Data › APIs, and enter a current one",
            sevdesk:
              "sevdesk rejected the API token; copy the current one from Erweiterungen › API",
            rest: "REST source denied access; check the credential and read scope",
            apollo:
              "Apollo rejected the API key; make a new one in Settings › Integrations › API Keys and enter it",
            salesforce:
              "Salesforce rejected the consumer key or secret (invalid client credentials); copy both from the External Client App again",
            microsoft365:
              "Microsoft rejected this client secret; check it and paste it again",
            powerbi:
              "Microsoft rejected this client secret; check it and paste it again",
          } as Partial<Record<ConnectorKindName, string>>
        )[src.kind]!,
      ),
      rejected: true,
    };
  if ("mollie" in s) return discoverMollie(s, src.secret);
  if ("stripe" in s)
    return {
      discovery: apiDiscovery(
        stripeObjects,
        stripeForeignKeys,
        (name) => !src.secret.startsWith("rk_") || !stripeRestricted.has(name),
      ),
      settings: s,
    };
  if ("workos" in s)
    return {
      discovery: apiDiscovery(workosObjects, workosForeignKeys, () => true),
      settings: s,
    };
  if ("github" in s) {
    const missing = (s.github.repos || []).find((r) => /\/missing$/i.test(r));
    // Signed in, it reads where Helix Foundry is installed: a repository it
    // can't see is the app's install to make, not a credential to change.
    // The backend's words (connector/github.go), which the site's install
    // step knows by their opening.
    if (missing && src.signIn)
      return refused(
        `Helix Foundry can't see the GitHub repository ${missing}: install Helix Foundry's GitHub App on ${missing.split("/")[0]} (${GITHUB_APP_INSTALL_URL}), then Sync now`,
      );
    if (
      src.signIn &&
      !s.github.repos?.length &&
      knobs.githubInstalled === false
    )
      return invalid(
        `Helix Foundry can't see any repository this GitHub sign-in reads: install Helix Foundry's GitHub App on an account or organization (${GITHUB_APP_INSTALL_URL}), then Sync now`,
      );
    if (missing)
      return invalid(
        `GitHub has no repository ${missing} that this token can read`,
      );
    return {
      discovery: apiDiscovery(
        githubObjects,
        githubForeignKeys,
        (name) => !src.secret.includes("nopr") || !githubPullRequests.has(name),
      ),
      settings: s,
    };
  }
  if ("linear" in s)
    return {
      discovery: apiDiscovery(linearObjects, linearForeignKeys, () => true),
      settings: s,
    };
  if ("calcom" in s) {
    const discovery = apiDiscovery(
      calcomObjects,
      calcomForeignKeys,
      (name) => !src.secret.includes("solo") || !calcomTeams.has(name),
    );
    // calcom.go's Discover: a test (not a sync) warns when the key's user
    // administers none of its teams.
    if (src.secret.includes("member"))
      discovery.warnings = [
        "this key's user is not an admin of its Cal.com teams, so team_memberships and users " +
          "leave out the other members; use a team admin's key to read them",
      ];
    return { discovery, settings: s };
  }
  if ("granola" in s)
    return {
      discovery: apiDiscovery(
        granolaObjects,
        granolaForeignKeys,
        (name) => !src.secret.includes("personal") || name !== "spaces",
      ),
      settings: s,
    };
  if ("slack" in s) {
    // slack.go's Discover reads the token's scopes from auth.test: without
    // the history scope of the channels the app is in (the mock's are
    // public), messages and days are unavailable, saying which to add;
    // channel_members needs only the channel lists.
    const noHistory = (name: string) =>
      src.secret.includes("noscope") &&
      slackScopes[name] === "channels:history";
    const discovery = apiDiscovery(
      slackObjects,
      slackForeignKeys,
      (name) => !noHistory(name),
      (name) =>
        `add the ${slackScopes[name]} scope to the app and reinstall it`,
    );
    // A test (not a sync) warns when the app is in no channel, so reads none.
    if (src.secret.includes("lonely"))
      discovery.warnings = [
        `The app is in no channels yet: invite it to each channel to sync with /invite @${SLACK_BOT}, then test again`,
      ];
    return { discovery, settings: s };
  }
  if ("notion" in s) {
    if (src.secret.includes("empty"))
      return refused(
        "nothing is shared with this integration yet: in Notion, add it to a page or database from its ••• menu › Connections, then test again",
      );
    // Every table is typed; each shared database shows its first rows.
    const users = !src.secret.includes("nousers");
    const tables = notionTables
      .filter((t) => users || t.name !== "users")
      .map(
        (t): ConnectorTable => ({
          name: t.name,
          columns: t.columns.map(([name, type, nullable]) => ({
            name,
            type,
            ...(nullable ? { nullable } : {}),
          })),
          primaryKey: [t.name === "users" ? "user_id" : "page_id"],
          foreignKeys: (users && notionForeignKeys[t.name]) || [],
          ...(t.preview.length
            ? { preview: t.preview.map((row) => JSON.stringify(row)) }
            : {}),
        }),
      );
    return {
      discovery: users
        ? { tables }
        : {
            tables,
            unavailable: [
              "users: choose User information with email addresses on the connection's Configuration tab",
            ],
          },
      settings: s,
    };
  }
  if ("google" in s) {
    const subject = s.google.subject || "",
      email = serviceAccount(src.secret)?.client_email || "";
    if (subject.includes("nobody"))
      return refused(
        `Google has no user ${subject}, or the service account may not act as them; check the email`,
      );
    // A Drive folder whose id contains "denied" is one the user can't read:
    // a test refuses it, and a sync reads the others.
    const denied = s.google.driveFolders?.folderIds?.find((id) =>
      id.includes("denied"),
    );
    if (denied && !forSync)
      return refused(
        src.signIn
          ? `this sign-in cannot read Drive folder ${denied} as the signed-in user; check its id and that it is shared with them`
          : `this service account cannot read Drive folder ${denied} as ${subject}; check its id and that it is shared with them`,
      );
    // A subject that is the key's own client_email is the service account
    // reading as itself, which belongs to no Workspace: the Directory
    // answers its probe 400 invalid, so its users can't be read.
    const itself = !!email && subject.toLowerCase() === email.toLowerCase(),
      notAdmin = (name: string) =>
        (itself || subject.includes("member")) && name === "users",
      undelegated = (name: string) =>
        email.includes("nocalendar") &&
        googleScopes[name] === "calendar.readonly";
    return {
      discovery: apiDiscovery(
        googleObjects,
        googleForeignKeys,
        (name) => !notAdmin(name) && !undelegated(name),
        (name) =>
          notAdmin(name)
            ? itself
              ? `${subject} is in no Google Workspace, so the Directory's users can't be read; to read them, act as a Workspace admin through domain-wide delegation`
              : `${subject} is not an admin, so the Directory's users can't be read`
            : `allow the scope https://www.googleapis.com/auth/${googleScopes[name]} for the service account's client ID in the Admin console's domain-wide delegation`,
      ),
      settings: s,
    };
  }
  if ("attio" in s) {
    // attio.go reads the token's scopes from /v2/self: a table whose
    // endpoints need a scope the token lacks is unavailable, naming them.
    const held = attioScopes(src.secret),
      lacks = (t: AttioTable) => t.scopes.filter((scope) => !held.has(scope)),
      readable = attioTables.filter((t) => !lacks(t).length),
      names = new Set(readable.map((t) => t.name));
    const tables = readable.map(
      (t): ConnectorTable => ({
        name: t.name,
        // A column of no one type (a list's parent_object) has none.
        columns: t.columns.map(([name, type, nullable]) => ({
          name,
          ...(type ? { type } : {}),
          ...(nullable ? { nullable } : {}),
        })),
        primaryKey: t.key,
        foreignKeys: (attioForeignKeys[t.name] || []).filter((f) =>
          names.has(f.referencedTable),
        ),
        ...(t.preview.length
          ? { preview: t.preview.map((row) => JSON.stringify(row)) }
          : {}),
      }),
    );
    const unavailable = attioTables
      .filter((t) => lacks(t).length)
      .map((t) => {
        const missing = lacks(t);
        return `${t.name}: the token lacks the ${
          missing.length === 1
            ? `${missing[0]} scope`
            : `${missing.slice(0, -1).join(", ")} and ${missing.at(-1)} scopes`
        }`;
      });
    return {
      discovery: unavailable.length ? { tables, unavailable } : { tables },
      settings: s,
    };
  }
  if ("hubspot" in s)
    return { discovery: discoverHubSpot(src.secret), settings: s };
  if ("tripleWhale" in s) {
    const d = discoverTripleWhale(s.tripleWhale, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("sevdesk" in s) {
    const d = discoverSevdesk(src.secret, s.sevdesk.tables);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("rest" in s) {
    const d = discoverRest(s.rest.definitionJson, src.secret, forSync);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("apollo" in s) {
    const d = discoverApollo(src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("salesforce" in s) {
    if (s.salesforce.consumerKey?.includes("norunas"))
      return {
        ...refused(
          "Salesforce refused the client credentials flow (no client credentials user enabled); enable it on the External Client App, choose its Run As user, and use the org's My Domain URL",
        ),
        rejected: true,
      };
    if (src.secret.includes("limit"))
      return refused(
        "this Salesforce org has used 13500 of its 15000 API requests of the last 24 hours; Helix leaves the last 10% to your other integrations and will retry",
      );
    return { discovery: discoverSalesforce(src.secret), settings: s };
  }
  if ("microsoft365" in s) {
    const m = s.microsoft365,
      selected = src.secret.includes("selected") && !m.sites?.length,
      missing = (m.sites || []).find((site) => site.includes("missing"));
    if (m.tenantId?.includes("missing"))
      return refused(
        `Microsoft has no tenant ${m.tenantId}; check the directory (tenant) ID`,
      );
    if (missing)
      return refused(
        `the app can't read site ${missing}: check its address, and grant the app Sites.Read.All, or Sites.Selected with read access to it`,
      );
    if (m.oneDrive && src.secret.includes("nousers"))
      return refused(
        "reading OneDrive needs the User.Read.All application permission, to list the users whose OneDrives it reads; grant it, or turn OneDrive off",
      );
    const unreadable = (name: string) =>
      selected && ["sites", "drives", "files", M365_LIST].includes(name)
        ? "needs Sites.Read.All to list every site; with Sites.Selected, name the sites it was granted"
        : m365Needs[name] && src.secret.includes(m365Needs[name][0])
          ? `needs ${m365Needs[name][1]}`
          : "";
    // microsoft365_teams.go's discoverTeams: with Teams on, the app must
    // list the teams, and a test warns of the teams and private channels
    // its Teams package isn't in.
    if (m.teams && src.secret.includes("noteams"))
      return refused(
        "reading Teams needs the Team.ReadBasic.All application permission, to list the teams; grant it with admin consent, or turn Teams off",
      );
    const discovery = apiDiscovery(
      [
        ...m365Objects.filter((o) => o.name !== M365_LIST || !selected),
        ...(m.teams ? m365TeamsObjects : []),
      ],
      { ...m365ForeignKeys, ...(m.teams ? m365TeamsForeignKeys : {}) },
      (name) => !unreadable(name),
      unreadable,
    );
    if (!discovery.tables?.length)
      return refused(
        "the app may read none of the tenant's sites, users or groups; grant it Sites.Read.All, User.Read.All and GroupMember.Read.All with admin consent, then test again",
      );
    if (m.teams && src.secret.includes("noinstall"))
      discovery.warnings = [
        "The Helix Foundry app isn't in team Support: add it to each team to read (the team's ••• › Manage team › Apps), then test again",
        "The Helix Foundry app isn't in private or shared channel Sales › #Deals: add it to each private or shared channel to read (the channel's ••• › Manage channel › Apps), then test again",
      ];
    return { discovery, settings: s };
  }
  if ("powerbi" in s) {
    const d = discoverPowerBI(s.powerbi, src.secret);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("klaviyo" in s) return discoverKlaviyo(s.klaviyo, src.secret);
  if ("metaAds" in s) {
    const d = discoverMetaAds(s.metaAds, src.secret, forSync);
    return "code" in d ? d : { discovery: d, settings: s };
  }
  if ("databuddy" in s) {
    const lost = (s.databuddy.websiteIds || []).find(
      (id) => !databuddySites.includes(id),
    );
    if (lost)
      return refused(
        `this Databuddy key cannot read the website ${lost}; choose another or give the key access to it`,
      );
    const noPermission = (name: string) =>
      src.secret.includes("nocustom") && databuddyPermitted.has(name);
    return {
      discovery: apiDiscovery(
        databuddyObjects,
        databuddyForeignKeys,
        (name) => !noPermission(name),
        () => "Website permission required",
      ),
      settings: s,
    };
  }
  const p = (s as { posthog: PostHogConnectorConfig }).posthog;
  let projectId = p.projectId;
  if (!projectId) {
    if (src.secret.includes("multi"))
      return invalid("enter a PostHog project ID: Web (12345), Mobile (67890)");
    projectId = "12345";
  }
  return {
    discovery: apiDiscovery(posthogObjects, posthogForeignKeys, () => true),
    settings: { posthog: { ...p, projectId } },
  };
}

export function hint(src: Source) {
  if (takesPieces(src.kind) || src.kind === "sharepoint_server") return "";
  // The key's service account and its key id's last four characters.
  if (src.kind === "google" || src.kind === "bigquery") {
    const k = serviceAccount(src.secret);
    return k ? `${k.client_email}…${k.private_key_id.slice(-4)}` : "…";
  }
  if (src.kind === "slack")
    return src.secret.length < 12 ? "…" : "xoxb…" + src.secret.slice(-4);
  if (src.kind === "s3")
    return src.secret ? "secret …" + src.secret.slice(-4) : "IAM role";
  if (src.kind === "redshift") return src.secret ? "password set" : "IAM role";
  if (src.kind === "mollie") return "Mollie advanced access token";
  // An Attio token has no prefix: only its last four characters.
  if (
    src.kind === "attio" ||
    src.kind === "hubspot" ||
    src.kind === "meta_ads" ||
    src.kind === "triple_whale" ||
    src.kind === "sevdesk" ||
    src.kind === "dealhub" ||
    src.kind === "apollo"
  )
    return keyHint(src.secret, 0);
  // A token's type (dapi, dose) and its last four characters.
  if (src.kind === "databricks")
    return /^(dapi|dose)/.test(src.secret) && src.secret.length >= 12
      ? src.secret.slice(0, 4) + "…" + src.secret.slice(-4)
      : keyHint(src.secret, 0);
  if (src.kind === "rest") return "Configured";
  if (src.kind === "mongodb")
    return src.secret ? "password set" : "no password";
  // A service account's email and its key id's last four characters, or
  // the OAuth client's number's last four digits, as google_ads.go's Hint.
  if (src.kind === "google_ads") {
    const auth = googleAdsAuth(src.secret),
      k = serviceAccount(src.secret);
    if (k) return `${k.client_email}…${k.private_key_id.slice(-4)}`;
    return auth
      ? "OAuth client …" + auth.clientId.split("-")[0]!.slice(-4)
      : "…";
  }
  // What a deploy key says before its "|" (its type and deployment) and
  // its last four characters, as convex.go's Hint.
  if (src.kind === "convex") {
    const bar = src.secret.indexOf("|");
    return bar >= 0 && src.secret.length - bar - 1 >= 8
      ? `${src.secret.slice(0, bar)}|…${src.secret.slice(-4)}`
      : keyHint(src.secret, 0);
  }
  if (src.kind === "paypal") return "";
  if (src.kind === "microsoft_ads") return "Microsoft Ads OAuth";
  // The refresh token's prefix and last four characters, as
  // amazon_seller.go's Hint.
  if (src.kind === "amazon_seller") {
    const token = amazonSecretPair(src.secret).refreshToken;
    return token.length < 12 ? "…" : "Atzr|…" + token.slice(-4);
  }
  // ebay.go's Hint: the refresh token's prefix and last four characters.
  if (src.kind === "ebay") {
    const token = ebaySecretParts(src.secret).refreshToken;
    return token.length < 12
      ? "…"
      : (token.startsWith("v^1.1#") ? "v^1.1#" : "") + "…" + token.slice(-4);
  }
  // The public key's fingerprint, as DESC USER shows it.
  if (src.kind === "snowflake")
    return "SHA256:" + createHash("sha256").update(src.secret).digest("base64");
  // A consumer secret has no prefix either, nor an Atlassian API token.
  if (src.kind === "salesforce" || src.kind === "atlassian")
    return keyHint(src.secret, 0);
  // A client secret's first three characters, as Entra shows it.
  if (src.kind === "microsoft365" || src.kind === "powerbi")
    return src.secret.length < 16 ? "…" : src.secret.slice(0, 3) + "…";
  return (databaseKinds as string[]).includes(src.kind) ||
    src.kind === "oracle" ||
    src.kind === "sap_hana" ||
    src.kind === "clickhouse"
    ? "password set"
    : keyHint(
        src.secret,
        src.kind === "posthog" ||
          src.kind === "granola" ||
          src.kind === "notion" ||
          src.kind === "databuddy" ||
          src.kind === "shopify" ||
          src.kind === "klaviyo" ||
          (src.kind === "github" && !src.secret.startsWith("github_pat_"))
          ? 1
          : 2,
      );
}

/** One table a sync wrote: its schema and row count. */
export type SyncedSnapshot = ConnectorTable & { rows: number };
/**
 * Why a sync failed, and whether for good (the syncer's Failure.Permanent:
 * a setting to change, a key the provider rejects, data it can't read,
 * every table over a limit), which pauses the connector's schedule; any
 * other refusal is retried.
 */
export type SyncFailure = { error: string; permanent: boolean };
/**
 * A sync whose tables over a limit failed alone (the syncer's
 * Failure.TablesFailed): the rest are written, the failed ones keep what
 * they held, and the sync fails naming them, unretried and unpaused.
 */
export type SyncPartial = {
  written: SyncedSnapshot[];
  failed: string[];
  error: string;
};

/** foundry.sync.max_rows_per_table: the most rows one table may hold. */
export const MAX_ROWS_PER_TABLE = 2_000_000;
/** The syncer's words for a table past MAX_ROWS_PER_TABLE. */
const rowLimit = (table: string) =>
  `table ${table} has more than ${MAX_ROWS_PER_TABLE.toLocaleString("en-US")} rows, the most one table may hold`;

/**
 * What a sync of `src` writes, or why it fails. API tables gain their column
 * names from the rows; database tables keep their discovered columns; file
 * tables get the columns and key the sync measures. A table over the row
 * limit fails alone (the syncer's failTable); with every table over it, the
 * sync fails for good. `held` names the tables the connection has a snapshot of.
 */
export function syncTables(
  src: Source,
  held: ReadonlySet<string> = new Set(),
): SyncedSnapshot[] | SyncFailure | SyncPartial {
  const found = discover(src, true);
  if ("code" in found)
    return {
      error: found.message,
      permanent: found.code === "INVALID_ARGUMENT" || !!found.rejected,
    };
  const s = src.settings;
  if ("s3" in s) {
    const read = syncS3(s.s3, found.discovery);
    return typeof read === "string" ? { error: read, permanent: true } : read;
  }
  // PostHog's events past posthogRowLimitDays hold more than the limit.
  const eventsOver =
    "posthog" in s && (s.posthog.eventDays || 30) > posthogRowLimitDays;
  const db = databaseOf(s),
    // A warehouse's or another table-choice kind's settings, whose tables
    // scope the sync.
    scoped =
      db ??
      (
        [
          "snowflake",
          "oracle",
          "redshift",
          "databricks",
          "sapHana",
          "bigquery",
          "clickhouse",
          "mongodb",
          "convex",
          "powerbi",
          "notion",
          "sevdesk",
        ] as const
      )
        .map((k) => (s as Partial<Record<typeof k, { tables?: string[] }>>)[k])
        .find(Boolean);
  const chosen = scoped?.tables?.length ? new Set(scoped.tables) : undefined;
  // A warehouse's tables: the shop's, as its catalog names their types.
  const shops: Partial<Record<ConnectorKindName, DbTable[]>> = {
    snowflake: snowflakeShop,
    bigquery: bigqueryShop,
    redshift: shop,
    ...("databricks" in s && {
      databricks: databricksShop(s.databricks.catalogs![0]!),
    }),
    clickhouse: clickhouseShop,
    oracle: snowflakeShop,
    sap_hana: sapHanaShop,
  };
  const objects = db
    ? databaseTables(db)
    : (shops[src.kind] ??
      (
        {
          mollie: mollieObjects,
          stripe: stripeObjects,
          workos: workosObjects,
          posthog: posthogObjects,
          github: githubObjects,
          linear: linearObjects,
          calcom: calcomObjects,
          granola: granolaObjects,
          slack: slackObjects,
          notion: notionTables.map((t) =>
            object(
              t.name,
              [],
              [],
              t.name === "pages" && "notion" in s && notionRowsOnly(s.notion)
                ? notionRowTables(s.notion).reduce((n, d) => n + d.rows, 0)
                : t.rows,
            ),
          ),
          google: googleObjects,
          databuddy: databuddyObjects,
          klaviyo: klaviyoObjects,
          attio: attioTables.map((t) => object(t.name, [], [], t.rows)),
          salesforce: salesforceObjects.map((o) =>
            object(o.name, "Id", [], o.rows),
          ),
          ...("atlassian" in s && {
            atlassian: Object.values(
              atlassianObjects(
                (s.atlassian.projectKeys?.length
                  ? ATLASSIAN_PROJECTS.filter((k) =>
                      s.atlassian.projectKeys!.includes(k),
                    )
                  : ATLASSIAN_PROJECTS
                ).length,
                atlassianSpaces(s.atlassian),
              ),
            ).flat(),
          }),
          microsoft365: [...m365Objects, ...m365TeamsObjects],
          powerbi: powerbiObjects(),
          hubspot: hubspotTables(),
          ...("tripleWhale" in s && {
            triple_whale: tripleWhaleTables(s.tripleWhale),
          }),
          paypal: paypalObjects,
          sevdesk: sevdeskObjects,
          dealhub: dealhubObjects,
          apollo: apolloObjects,
          ...("rest" in s && {
            rest: restTables(
              restDefinition(s.rest.definitionJson) as RestDefinition,
              src.secret.includes("empty") ? 0 : 1,
            ),
          }),
          mongodb: mongoShop.map((c) =>
            object(`shop.${c.name}`, "_id", [], c.rows),
          ),
          convex: convexTables.map((t) => object(t.name, "_id", [], t.rows)),
          shopify: shopifyTables(),
          meta_ads: metaAdsObjects,
          microsoft_ads: microsoftAdsObjects,
          google_ads: googleAdsTables.map((t) =>
            object(t.name, t.key, t.columns, t.rows),
          ),
          amazon_seller: amazonTables.map((t) =>
            object(t.name, t.key, [], t.rows),
          ),
          ebay: ebayTables,
        } as Partial<Record<ConnectorKindName, ApiObject[]>>
      )[src.kind]!);
  // Slack's history is what its days hold: two messages each (a fed day
  // its own), as history lists them (a thread's reply is no row), and none
  // (nor members) where
  // the app is in no channel.
  const days = "slack" in s ? slackDays(src, new Date().toISOString()) : [],
    teamsDays = m365TeamsDays(src, new Date().toISOString()),
    counted: Record<string, number> =
      "slack" in s
        ? {
            messages: days.reduce((n, d) => n + d.messages.length, 0),
            channel_days: days.length,
            ...(src.secret.includes("lonely") ? { channel_members: 0 } : {}),
          }
        : "microsoft365" in s
          ? {
              // A thread's replies are rows too.
              messages: teamsDays.reduce(
                (n, d) =>
                  n + d.threads.reduce((m, t) => m + 1 + t.replies.length, 0),
                0,
              ),
              channel_days: teamsDays.length,
              ...(src.secret.includes("noinstall")
                ? { teams: 1, team_members: 4, channels: 2, channel_members: 0 }
                : {}),
            }
          : "convex" in s && held.size
            ? convexChangePage
            : "google" in s && s.google.driveFolders
              ? {
                  // The kept folders and the files in them.
                  files: [
                    ...Object.keys(googleFolders),
                    ...googleDocs.map((d) => d.folder),
                    ...googleTranscripts.map((t) => t.folder),
                    ...googlePdfs.map((p) => p.folder),
                    ...googleOfficeFiles.map((f) => f.folder),
                    ...googleTextFiles.map((f) => f.folder),
                  ].filter(googleKeeps(s.google)).length,
                }
              : {};
  const written = (found.discovery.tables || [])
    .filter((t) => !chosen || chosen.has(t.name))
    .map((t) => {
      const fake = objects.find((o) => o.name === t.name)!;
      // A test's estimate is no snapshot's.
      const { estimatedRows: _, ...table } = t;
      return {
        ...table,
        columns: t.columns?.length
          ? t.columns
          : (fake as ApiObject).columns.map((name) => ({ name })),
        rows: counted[t.name] ?? fake.rows,
      };
    })
    .sort((a, b) => a.name.localeCompare(b.name));
  const over = written.filter(
    (t) => t.rows > MAX_ROWS_PER_TABLE || (eventsOver && t.name === "events"),
  );
  if (!over.length) return written;
  const why = over.map((t) => rowLimit(t.name)).join("; ");
  return over.length === written.length
    ? { error: why, permanent: true }
    : {
        written: written.filter((t) => !over.includes(t)),
        failed: over.map((t) => t.name),
        error: `${why}; the other tables synced`,
      };
}
