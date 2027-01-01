import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { SELF_HOSTED } from "../../../shared/deployment";
import type {
  Connector,
  ConnectorDiscovery,
  ConnectorTable,
  S3ConnectorSetup,
  SlackConnectorSetup,
} from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { sentence, errorText } from "../../api";
import { Button, Segmented, Select, Tag, connectorLabel } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { planQuery } from "../workspace/plan";
import { ProGate, isProRequired } from "../workspace/pro-gate";
import {
  installFailed,
  installFailure,
  startSlackInstall,
} from "../workspace/slack-api";
import { ConnectionGuide, SignInGuide, TeamsGuide } from "./connection-guides";
import { RedshiftFields } from "./connection-redshift";
import { FileTableDetails, S3Fields, fileSummary } from "./connection-s3";
import {
  createConnector,
  syncConnector,
  testConnector,
  updateConnector,
} from "./data-api";
import {
  AMAZON_MARKETPLACES,
  AMAZON_OPTIONAL_TABLES,
  amazonDated,
  AMAZON_REGIONS,
  type AmazonRegion,
  DATABASE_DEFAULTS,
  DEALHUB_HOSTS,
  type DealhubInstance,
  MAX_DRIVE_PDF_SETS,
  META_ADS_BREAKDOWNS,
  ORACLE_PORT,
  DATABASE_PROVIDERS,
  SLACK_APP_HISTORY_DAYS,
  canLeaveTablesOut,
  cdcMethod,
  convexHost,
  restTarget,
  restWindowed,
  exclusionChoices,
  exclusionProblem,
  leftOutTables,
  withLeftOut,
  shopifyStore,
  detectProvider,
  driveFolders,
  emptyForm,
  fixedTables,
  formFromConfig,
  formatBytes,
  credentialName,
  hasCredential,
  hasTableChoice,
  isDatabase,
  noTlsLabel,
  notionRowsProblem,
  isHanaCloudHost,
  SAP_HANA_PORT,
  providerHints,
  providerPlaceholders,
  tlsHint,
  keySummary,
  newConnection,
  relatedTables,
  signInConfig,
  slackAppStep,
  slackNotice,
  suggestedName,
  tableRows,
  tableSelection,
  testTables,
  toConfig,
  type ConnectionForm as Form,
  type CredentialKind,
  type DatabaseKind,
  type DatabaseProvider,
  type SlackCredential,
} from "./model";
import { useOntologyNames } from "../documents/sets";
import { mapsTablesText } from "../ontology/model";
import { useTableMappings } from "./mapped-tables";
import { useSignInStart } from "./sign-in";
import { SyncChoice } from "./sync-choice";
import {
  accountLine,
  isSignInKind,
  keyInstead,
  leftOutRefusal,
  providerName,
  widenRefusal,
  widensReach,
} from "./sign-ins";

// One kind's credential form, in helix-foundry's connection-form style:
// fill in the credential, test it, choose what to sync, then connect. The
// credential lives in this form only: it is sent to the WFE, which never
// returns it, and is dropped when the dialog closes.
//
// Slack, where the kind carries its setup (`slack`, hosted with
// foundry.slack.feed on), opens on a choice: Helix's Slack app, through the
// workspace's install of it (Connectors › Slack), or the customer's own app's
// token, which reads its full history at once. The app side has no test:
// it adds the app (or adds it again for what it lacks), or names the
// connection that reads the Slack workspace already, else binds once an
// owner or admin accepts the storage notice. A connection already reading
// through the app sends no credential, so it keeps it; one switching from
// its token keeps syncing by it until the app has read the history.
//
// Editing (`connector` set) starts from the stored settings with the
// credential blank; left blank, the WFE keeps the stored one.
//
// PostgreSQL and MySQL on a hosted service (Supabase, Neon, RDS and Aurora,
// Cloud SQL, Azure) show that service's guide and placeholders: the one the
// host names (detectProvider), else the picker card's (`provider`). Under
// the fields, providerHints says what the host's service would refuse in
// words a failed test can't (Supabase's pooler username, a pooled Neon
// host, a missing CA). Editing one, its guide sits in a disclosure.
//
// S3 offers an IAM role only where the kind carries its setup (the
// principal and external ID to trust); otherwise a new connection reads with
// a key, and a stored role can be renamed but not tested. Redshift offers
// its IAM role the same way, beside a database user's password.
//
// Granola writes each note as a document, and its transcript too when
// Transcripts is on: a choice of what to sync, not of what the key reads,
// so it leaves a test standing.
//
// A Google Workspace key is a service account's JSON key, pasted whole:
// write-only like every credential, so an edit that leaves it blank keeps
// the stored one. Only these Drive folders keeps Drive's files to the
// folders named (links or ids) and those under them, each folder's PDFs in
// a set of their own (on in a new connection; off in one from before it,
// until someone turns it on), up to MAX_DRIVE_PDF_SETS folders; changing
// either reads Drive in full again, which the form says, with what moving
// the PDFs does to ontologies. A Notion test lists each shared database as
// a table of its own, with its columns and first rows.
//
// A kind that connects by signing in at its provider (`signIn`, hosted:
// GitHub, Linear, Slack, Notion, PostHog US Cloud, Cal.com, Stripe, Google
// Workspace, Attio and HubSpot) offers Connect with <provider> in place of its credential,
// with the settings the sign-in can't stand for above it (signInConfig:
// GitHub's repositories and review history, Slack's history, PostHog's
// project and event history, Google's event history and Drive folders), sent
// without a credential; the kind's own link ("Use a bot token instead",
// keyInstead) opens the credential's form, which PostHog's EU Cloud and
// self-hosted keep (Pipes' PostHog signs in to US Cloud only). One click starts the sign-in and leaves for the provider, which
// returns to /connect/callback. A connector that signs in has no
// credential to edit, and only the member whose access it reads with may
// widen it (widensReach: GitHub's repositories, PostHog's project, Google's
// Drive folders).

// Kinds whose credential is one API key: its field's label and placeholder.
const keyFields: Record<
  | "stripe"
  | "workos"
  | "linear"
  | "calcom"
  | "granola"
  | "attio"
  | "hubspot"
  | "triple_whale"
  | "mollie"
  | "sevdesk"
  | "apollo",
  [label: string, placeholder: string]
> = {
  stripe: ["Restricted API key", "rk_live_…"],
  workos: ["API key", "sk_…"],
  linear: ["Personal API key", "lin_api_…"],
  calcom: ["API key", "cal_live_…"],
  granola: ["API key", "grn_…"],
  attio: ["Access token", "64 characters"],
  hubspot: ["Service key or access token", "pat-na1-…"],
  triple_whale: ["API key", "From Data › APIs"],
  mollie: ["Advanced access token", "Paste a read-only token"],
  sevdesk: ["API token", "32 hexadecimal characters"],
  apollo: ["API key", "A scoped key, not a master key"],
};

type Field = { key: string; label: string; placeholder?: string };
const databaseFields = (kind: DatabaseKind): Field[] => [
  { key: "host", label: "Host", placeholder: "db.example.com" },
  { key: "port", label: "Port", placeholder: DATABASE_DEFAULTS[kind].port },
  { key: "database", label: "Database", placeholder: "app" },
  { key: "user", label: "Username", placeholder: "foundry_readonly" },
  { key: "password", label: "Password" },
  ...(DATABASE_DEFAULTS[kind].schema
    ? [
        {
          key: "schema",
          label: "Schema",
          placeholder: DATABASE_DEFAULTS[kind].schema,
        },
      ]
    : []),
];

// What change data capture follows, and what the server needs for it.
const CDC_HINT = {
  vstream:
    "Syncs follow PlanetScale’s change stream and read only the rows that changed. Nothing to set up.",
  binlog:
    "Syncs follow the binary log and read only the rows that changed. It needs binlog_format ROW, binlog_row_image FULL, a day of retention, and REPLICATION SLAVE and REPLICATION CLIENT for this user; the test checks them.",
  wal: "Syncs follow the write-ahead log and read only the rows that changed. It needs wal_level logical, a publication of the chosen tables and a user with REPLICATION; the test checks them.",
} as const;

function PayPalFields({
  form,
  update,
  keyFocus,
  credentialRequired,
  editing,
}: {
  form: Extract<Form, { kind: "paypal" }>;
  update: (key: string, v: string) => void;
  keyFocus: { "data-autofocus"?: string };
  credentialRequired: boolean;
  editing: boolean;
}) {
  return (
    <>
      <label>
        Client ID
        <input
          required
          autoComplete="off"
          spellCheck={false}
          value={form.clientId}
          onChange={(e) => update("clientId", e.target.value)}
        />
      </label>
      <label>
        Client secret
        <input
          {...keyFocus}
          type="password"
          autoComplete="off"
          spellCheck={false}
          required={credentialRequired}
          value={form.clientSecret}
          placeholder={
            editing ? "Leave blank to keep the stored one" : undefined
          }
          onChange={(e) => update("clientSecret", e.target.value)}
        />
      </label>
      <label>
        History start
        <input
          required
          placeholder="2025-01-01T00:00:00Z"
          spellCheck={false}
          value={form.startDate}
          onChange={(e) => update("startDate", e.target.value)}
        />
      </label>
      <label>
        History end (optional)
        <input
          placeholder="2025-02-01T00:00:00Z"
          spellCheck={false}
          value={form.endDate}
          onChange={(e) => update("endDate", e.target.value)}
        />
      </label>
      <p className="span2 muted small">
        Use RFC 3339 with a time zone. PayPal retains three years of transaction
        and balance data. Leave the end blank to read new records as PayPal
        makes them available (up to three hours later).
      </p>
    </>
  );
}

function MetaAdsChoices({
  form,
  setForm,
  setDirty,
}: {
  form: Extract<Form, { kind: "meta_ads" }>;
  setForm: (update: (f: Form) => Form) => void;
  setDirty: (dirty: boolean) => void;
}) {
  return (
    <>
      <div className="span2 selection-row">
        <label className="checkbox">
          <input
            type="checkbox"
            checked={form.productInsights}
            onChange={(e) => {
              const productInsights = e.target.checked;
              setForm((f) => ({ ...f, productInsights }) as Form);
              setDirty(true);
            }}
          />
          <span>
            Catalog product insights
            <small>
              Each catalog ad’s daily results by product, for this month and the
              one before unless you choose more months; older months are kept as
              read. Meta builds one report a day for these, so syncs take
              longer.
            </small>
          </span>
        </label>
      </div>
      <div className="span2 selection-row">
        <label className="checkbox">
          <input
            type="checkbox"
            checked={form.monthlyInvoices}
            onChange={(e) => {
              const monthlyInvoices = e.target.checked;
              setForm((f) => ({ ...f, monthlyInvoices }) as Form);
              setDirty(true);
            }}
          />
          <span>
            Monthly invoices
            <small>
              Read invoice and credit memo records for business-linked ad
              accounts. Documents covering unselected accounts are omitted.
            </small>
          </span>
        </label>
      </div>
    </>
  );
}

function ShopifyFields({
  form,
  update,
  change,
  keyFocus,
  credentialRequired,
  secretHint,
  shopifyMoved,
}: {
  form: Extract<Form, { kind: "shopify" }>;
  update: (key: string, value: string) => void;
  change: (patch: Partial<Form>) => void;
  keyFocus: { "data-autofocus"?: string };
  credentialRequired: boolean;
  secretHint?: string;
  shopifyMoved: boolean;
}) {
  return (
    <>
      <label className="span2">
        Store
        <input
          required
          inputMode="url"
          autoComplete="off"
          spellCheck={false}
          placeholder="acme.myshopify.com"
          value={form.shop}
          onChange={(e) => update("shop", e.target.value)}
        />
      </label>
      <label>
        Client ID
        <input
          autoComplete="off"
          spellCheck={false}
          placeholder="Blank for an access token"
          value={form.clientId}
          onChange={(e) => update("clientId", e.target.value)}
        />
      </label>
      <label>
        {form.clientId.trim()
          ? "Client secret"
          : "Client secret or access token"}
        <input
          {...keyFocus}
          type="password"
          autoComplete="off"
          spellCheck={false}
          required={credentialRequired}
          placeholder={
            secretHint && !shopifyMoved
              ? `Leave blank to keep ${secretHint}`
              : form.clientId.trim()
                ? "From the app's Settings"
                : "shpat_…"
          }
          value={form.apiKey}
          onChange={(e) => update("apiKey", e.target.value)}
        />
      </label>
      <label>
        Reports history start (optional)
        <input
          type="date"
          value={form.historyStart}
          onChange={(e) => update("historyStart", e.target.value)}
        />
        <small>
          Defaults to two years back; only the ShopifyQL reports (daily
          sessions, sales and taxes, monthly inventory) use this date.
        </small>
      </label>
      <div className="span2 selection-row">
        <label className="checkbox">
          <input
            type="checkbox"
            checked={form.sales}
            onChange={(e) =>
              change({ sales: e.target.checked } as Partial<Form>)
            }
          />
          <span>
            Sales
            <small>
              A sales table with a row for every item, shipping and other amount
              an order, edit, refund or return added or took away, dated when it
              happened. It has more rows than any other table: past the most a
              table may hold (2,000,000 hosted), it doesn’t sync, the
              connection’s syncs say so, and the other tables still sync.
            </small>
          </span>
        </label>
      </div>
    </>
  );
}

export function ConnectionForm({
  kind,
  connector,
  setup,
  slack,
  signIn = false,
  installUrl,
  returnPath,
  focusCredential = false,
  teams = false,
  provider,
  engine,
  onDone,
}: {
  kind: CredentialKind;
  // Editing this connector rather than creating one.
  connector?: Connector;
  // Opened to enter another key: the credential field takes the focus as
  // the dialog opens (the kit's Dialog focuses data-autofocus).
  focusCredential?: boolean;
  // A new Microsoft 365 connection starts with Teams on (the picker's
  // Microsoft Teams card, /data?add=teams).
  teams?: boolean;
  // The hosted service whose picker card opened the form: its guide and
  // placeholders until the host names another.
  provider?: DatabaseProvider;
  // Which of the card's engines the form is for, where one kind has two
  // (PlanetScale's Postgres and Neki): its guide and placeholders.
  engine?: string;
  // The kind's S3 role setup, where role access is configured.
  setup?: S3ConnectorSetup | null;
  // Slack's setup, where a connection may read through Helix's Slack app.
  slack?: SlackConnectorSetup | null;
  // The kind connects by signing in at its provider, and GitHub's app's
  // install page.
  signIn?: boolean;
  installUrl?: string;
  // Where the sign-in's callback returns once connected; none: the new
  // connector's page.
  returnPath?: string;
  onDone: (connector: Connector, message: string) => void | Promise<void>;
}) {
  const { id, notify, user } = useWorkspace();
  const editing = !!connector,
    stored = connector?.config,
    // The tables a stored connection syncs, for a kind whose test lists
    // tables to choose from: its config's (one member of the oneof) own.
    storedTables =
      (stored && connector && hasTableChoice(connector.kind)
        ? (Object.values(stored)[0] as { tables?: string[] } | undefined)
            ?.tables
        : undefined) || [],
    storedKey = !!stored && "s3" in stored && "keys" in stored.s3,
    storedPassword =
      !!stored && "redshift" in stored && "password" in stored.redshift,
    // A kind whose tables are fixed (sevdesk's) chooses them before a test,
    // which asks the source for the chosen ones alone.
    fixed = fixedTables(kind);
  const roleOff = !setup?.principalArn;
  const [form, setForm] = useState<Form>(() => {
      // An edit keeps the stored access, so a stored role stays one.
      if (editing) return formFromConfig(kind, stored, connector?.secretHint);
      const f = emptyForm(kind);
      if (f.kind === "slack" && slack && !SELF_HOSTED)
        return { ...f, credential: "app", historyDays: "90" };
      if (f.kind === "microsoft365" && teams) return { ...f, teams: true };
      // A Supabase project's database is always postgres.
      if (f.kind === "postgres" && provider === "supabase")
        return { ...f, database: "postgres" };
      return f.kind === "s3" && roleOff ? { ...f, access: "keys" } : f;
    }),
    [name, setName] = useState(connector?.name || ""),
    // The tables it leaves out (excludedTables): unticked in its list.
    [leftOut, setLeftOut] = useState<Set<string>>(
      () => new Set(leftOutTables(stored)),
    ),
    [dirty, setDirty] = useState(false),
    [discovered, setDiscovered] = useState<ConnectorDiscovery | null>(null),
    [chosen, setChosen] = useState<Set<string>>(
      () => new Set(fixed ? (storedTables.length ? storedTables : fixed) : []),
    ),
    // What is in flight: a test or a save.
    [pending, setPending] = useState<"test" | "save" | null>(null),
    [error, setError] = useState<Error | null>(null),
    // The settings changed after a test passed, or while one ran: Connect
    // waits for another test, and the form says so.
    [retest, setRetest] = useState(false),
    // A kind that signs in: its credential's form instead.
    [useKey, setUseKey] = useState(false),
    // A new connection's syncs: automatic unless the person asks for manual
    // only (SyncChoice), with its create or a sign-in's finish.
    [automatic, setAutomatic] = useState(true);
  // One sign-in per form (its client token): a retry after a refusal finds
  // it again, until the name or a setting changes (renew).
  const start = useSignInStart(),
    { renew } = start,
    account = connector?.account,
    signInKind = isSignInKind(form.kind) ? form.kind : null,
    // PostHog signs in to US Cloud only: EU Cloud and self-hosted keep a key.
    keyOnly = form.kind === "posthog" && form.region !== "us",
    signingIn =
      !editing && !SELF_HOSTED && signIn && !useKey && !!signInKind && !keyOnly,
    // No credential field: signing in, or signed in already.
    noKey = signingIn || !!account;
  // Slack through Helix's app: what its side shows, and whether this save
  // binds the connection to the install (a new one, a switch from a token,
  // or the workspace's Slack changed), which takes the storage notice.
  const slackApp = form.kind === "slack" && form.credential === "app",
    storedApp = !!stored && "slack" in stored && !!stored.slack.helixApp,
    binds =
      slackApp &&
      (!storedApp ||
        connector?.slackStatus?.state === "SLACK_FEED_STATE_TEAM_CHANGED"),
    step = slack ? slackAppStep(slack, connector?.id) : null,
    notice = slackNotice(slack?.noticeVersion),
    appReady =
      slackApp &&
      step?.kind === "ready" &&
      (!binds || (!!notice && form.noticeVersion === slack!.noticeVersion));
  const [installing, setInstalling] = useState(false),
    [installError, setInstallError] = useState("");
  // Adding the app (again) leaves for Slack, which comes back here: the
  // form (Slack's form page) or the connection's page.
  const addToSlack = async () => {
    setInstalling(true);
    setInstallError("");
    try {
      window.location.assign(
        await startSlackInstall(
          id,
          connector ? paths.connection(connector.id) : "/data?add=slack",
        ),
      );
    } catch (e) {
      installFailed(installFailure(e));
      setInstallError(errorText(e));
      setInstalling(false);
    }
  };
  const chooseCredential = (credential: SlackCredential) => {
    trackEvent("slack_connector_mode_chosen", { mode: credential });
    change({
      credential,
      // The app keeps at most 90 days.
      ...(credential === "app" &&
      form.kind === "slack" &&
      Number(form.historyDays) > SLACK_APP_HISTORY_DAYS
        ? { historyDays: String(SLACK_APP_HISTORY_DAYS) }
        : {}),
    } as Partial<Form>);
  };
  // Another name is another sign-in, as other settings are (change()).
  useEffect(() => void renew(), [name, renew]);
  const keyFocus = focusCredential ? { "data-autofocus": "" } : {};
  const label = connectorLabel(kind),
    // A database with Connection options: encryption and its certificate.
    database = isDatabase(kind) || kind === "oracle" || kind === "clickhouse",
    // The hosted service the guide is for: the host's, else the card's.
    service =
      form.kind === "postgres" ||
      form.kind === "mysql" ||
      form.kind === "sqlserver"
        ? (detectProvider(form.host) ?? (editing ? undefined : provider))
        : undefined,
    hints = providerHints(form, service),
    choice = hasTableChoice(kind),
    secretHint = connector?.secretHint;
  const value = (key: string) => String((form as Record<string, unknown>)[key]);
  // Change data capture is Max's (the WFE refuses it on other plans); a
  // local build has no plans. A stored CDC setting can always be turned off.
  // A plan that can't be read leaves it to the WFE, whose refusal shows the gate.
  const method = cdcMethod(form),
    plan = useQuery({ ...planQuery(id), enabled: !SELF_HOSTED && !!method }),
    cdcAllowed =
      SELF_HOSTED || plan.isError || plan.data?.tier === "FOUNDRY_TIER_MAX";
  // Counts changes to the settings, so a test can tell they changed while
  // it ran (an S3 test can take most of a minute).
  const edits = useRef(0);
  // Any change to the settings or credential invalidates the last test.
  const change = (patch: Partial<Form>) => {
    edits.current++;
    if (discovered || pending === "test") setRetest(true);
    setForm((f) => ({ ...f, ...patch }) as Form);
    setDirty(true);
    setDiscovered(null);
    // Fixed tables stay chosen; others are a test's to list again.
    if (!fixed) setChosen(new Set());
    renew();
  };
  const update = (key: string, v: string) => change({ [key]: v });
  const run = async (what: "test" | "save", fn: () => Promise<void>) => {
    setPending(what);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(e as Error);
    } finally {
      setPending(null);
    }
  };
  const tables: ConnectorTable[] =
      discovered?.tables || (fixed || []).map((name) => ({ name })),
    names = tables.map((t) => t.name),
    related = relatedTables(tables, chosen),
    unavailable = discovered?.unavailable || [],
    // Entries the source says why of ("name: reason") read as a list.
    reasons = unavailable.some((u) => u.includes(": "));
  const cantRead = (
    <div className="muted small">
      Helix can’t read:
      <ul className="dc-unavailable">
        {unavailable.map((u) => (
          <li key={u}>{u}</li>
        ))}
      </ul>
    </div>
  );
  // A kind that doesn't choose its tables may leave some out: those its
  // test lists, else, before one, those its syncs hold; Slack through
  // Helix's app reads them all.
  const excludable = canLeaveTablesOut(kind) && !slackApp,
    storedLeftOut = leftOutTables(stored),
    leftOutChoices = excludable
      ? exclusionChoices(
          discovered ? names : null,
          (connector?.tables || []).map((t) => t.name),
          storedLeftOut,
        )
      : [],
    leftOutProblem = excludable ? exclusionProblem(names, leftOut) : "",
    // Signed in, only the account's member syncs a table it leaves out again.
    syncsAgain =
      !!account &&
      account.userId !== user.id &&
      storedLeftOut.some((t) => !leftOut.has(t));
  // The ontologies whose current versions map a table it leaves out: their
  // loads and automatic refreshes fail until that changes.
  const leftOutMapped = useTableMappings(
    connector?.id || "",
    connector && excludable ? [...leftOut] : [],
    useOntologyNames(),
  );
  const toggleLeftOut = (table: string, synced: boolean) => {
    setLeftOut((s) => {
      const next = new Set(s);
      if (synced) next.delete(table);
      else next.add(table);
      return next;
    });
    setDirty(true);
  };
  // A signed-in Notion connection is never tested here (its token never
  // reaches the browser): its tables are chosen from those its syncs read,
  // which narrows it; every table (none chosen) and a table newly shared
  // take its member clearing the choice.
  const syncedNames =
      account && form.kind === "notion" && !discovered
        ? (connector?.tables || []).map((t) => t.name)
        : [],
    pickSynced = syncedNames.length > 0;
  const [syncedChosen, setSyncedChosen] = useState<Set<string>>(
    () => new Set(storedTables.length ? storedTables : syncedNames),
  );
  const selection: string[] | "none" = pickSynced
    ? !syncedChosen.size
      ? "none"
      : !storedTables.length && syncedChosen.size === syncedNames.length
        ? []
        : syncedNames.filter((t) => syncedChosen.has(t))
    : choice
      ? discovered || fixed
        ? tableSelection(names, chosen)
        : storedTables
      : [];
  // Database rows only needs pages and a database's table among the chosen.
  const rowsProblem =
    form.kind === "notion" && selection !== "none"
      ? notionRowsProblem(form.rowsOnly, selection)
      : "";
  // File sources cap the stored bytes a connection syncs.
  const maxBytes = Number(discovered?.maxBytes || 0),
    chosenBytes = tables
      .filter((t) => chosen.has(t.name))
      .reduce((n, t) => n + Number(t.bytes || 0), 0),
    overLimit = maxBytes > 0 && chosenBytes > maxBytes;
  // Fixed tables test the chosen ones alone; none chosen isn't tested.
  const testing = testTables(kind, chosen);
  const test = () =>
    run("test", async () => {
      if (testing === "none") return;
      setRetest(false);
      const at = edits.current;
      // A test of settings changed since reports nothing, pass or fail: its
      // tables and its error describe the old ones.
      const result = await testConnector(id, toConfig(form, testing)).catch(
        (e: unknown) => {
          if (edits.current !== at) return;
          trackEvent("connector_test_failed", { kind: form.kind });
          throw e;
        },
      );
      if (!result || edits.current !== at) return;
      const found = result.discovery || { tables: [] };
      // Pin syncs to the PostHog project the test resolved, and keep the
      // bucket's region it detected so syncs need not.
      const project =
          result.config && "posthog" in result.config
            ? result.config.posthog.projectId
            : "",
        region =
          result.config && "s3" in result.config ? result.config.s3.region : "";
      setForm((f) =>
        f.kind === "posthog" && project && !f.projectId
          ? { ...f, projectId: project }
          : f.kind === "s3" && region && region !== f.region
            ? { ...f, region }
            : f,
      );
      setDiscovered(found);
      // Fixed tables keep the choice the test was asked for.
      if (fixed) return;
      const all = (found.tables || []).map((t) => t.name);
      // A new connection syncs every table until some are cleared; an edit
      // keeps its stored choice.
      setChosen(
        new Set(
          editing && storedTables.length
            ? all.filter((t) => storedTables.includes(t))
            : all,
        ),
      );
    });
  const submit = () =>
    run("save", async () => {
      if (selection === "none") return;
      // A signed-in connector's settings go without a credential.
      const base =
          (account && signInConfig(form, selection)) ||
          toConfig(form, selection),
        config = excludable ? withLeftOut(base, leftOut) : base;
      if (connector) {
        const renamed = name.trim() !== connector.name,
          reconfigured = dirty || !!discovered;
        const saved = await updateConnector(id, connector.id, {
          ...(renamed ? { name: name.trim() } : {}),
          ...(reconfigured ? { config } : {}),
        });
        await onDone(
          saved.connector,
          slackApp && !storedApp && saved.connector.slackStatus?.switching
            ? "Switching to Helix Foundry’s Slack app. Your token keeps syncing until it has read the history"
            : "Connection saved",
        );
        return;
      }
      const created = await createConnector(
        id,
        newConnection(
          name.trim() || suggestedName(form, service),
          config,
          slackApp || automatic,
        ),
      );
      trackEvent("connector_created", { kind: form.kind });
      // Through the app, Slack sends its messages and the app reads the
      // history: there is no first sync to start.
      if (slackApp) {
        await onDone(
          created.connector,
          "Connected. Helix Foundry is reading the channels’ history",
        );
        return;
      }
      // Manual only, nothing syncs until someone presses Sync now.
      if (!automatic) {
        await onDone(
          created.connector,
          "Connected. Nothing syncs until you press Sync now",
        );
        return;
      }
      // The first sync starts with the connection; a refusal is reported but
      // the connection is kept.
      await syncConnector(id, created.connector.id, "created").catch((e) =>
        notify(errorText(e), true),
      );
      await onDone(created.connector, "Connected. The first sync is queued");
    });
  // Signed in, only the account's member widens what it reads, as the
  // WFE's widensReach decides: a GitHub repository it didn't name or
  // clearing the list, PostHog's project, a Drive folder it didn't name or
  // turning Only these Drive folders off.
  const settings = signInConfig(form, selection === "none" ? [] : selection),
    widened =
      !!account &&
      !!settings &&
      account.userId !== user.id &&
      widensReach(stored, settings);
  const connectWithProvider = () =>
    void start.go({
      kind: form.kind,
      name: name.trim() || suggestedName(form, service),
      // The settings alone: the provider's sign-in is the credential.
      config: settings,
      clientToken: start.clientToken,
      returnPath,
      // Carried to the callback, which makes it manual only.
      manual: !automatic,
    });
  const renamedOnly =
    editing && !dirty && !discovered && name.trim() !== connector!.name;
  const canSubmit =
    selection !== "none" &&
    !rowsProblem &&
    !overLimit &&
    !widened &&
    !leftOutProblem &&
    !syncsAgain &&
    (slackApp
      ? // Through the app there is nothing to test; a rename alone sends no
        // settings.
        editing
        ? name.trim() !== "" && (renamedOnly || (dirty && appReady))
        : appReady
      : editing
        ? name.trim() !== "" &&
          (name.trim() !== connector!.name || dirty || !!discovered)
        : !!discovered);
  // Leaving the app for a token takes a token: a blank one would keep the
  // app.
  // A Databricks secret signs in one way, as one principal: signing in
  // another way, or as another service principal, takes its own.
  const storedDatabricks =
      stored && "databricks" in stored ? stored.databricks : undefined,
    databricksMoved =
      form.kind === "databricks" &&
      !!storedDatabricks &&
      (form.auth === "oauth"
        ? !("oauth" in storedDatabricks) ||
          storedDatabricks.oauth.clientId !== form.clientId.trim()
        : !("token" in storedDatabricks));
  // A Convex deploy key belongs to its deployment: another one takes its own.
  const storedConvex = stored && "convex" in stored ? stored.convex : undefined,
    convexMoved =
      form.kind === "convex" &&
      !!storedConvex &&
      convexHost(form.deploymentUrl) !==
        convexHost(storedConvex.deploymentUrl || "");
  const restMoved =
    form.kind === "rest" &&
    stored &&
    "rest" in stored &&
    JSON.stringify(restTarget(form.definitionJson)) !==
      JSON.stringify(restTarget(stored.rest.definitionJson || ""));
  // A Shopify secret is one app's on one store: another store or app takes
  // its own.
  const storedShopify =
      stored && "shopify" in stored ? stored.shopify : undefined,
    shopifyMoved =
      form.kind === "shopify" &&
      !!storedShopify &&
      (shopifyStore(form.shop) !== shopifyStore(storedShopify.shop || "") ||
        form.clientId.trim() !== (storedShopify.clientId || ""));
  // An Amazon secret pair belongs to its region and app: another one takes
  // its own.
  const storedAmazon =
      stored && "amazonSeller" in stored ? stored.amazonSeller : undefined,
    amazonMoved =
      form.kind === "amazon_seller" &&
      !!storedAmazon &&
      (form.region !== storedAmazon.region ||
        form.clientId.trim() !== storedAmazon.clientId),
    // Its client secret and refresh token go together: one asks for both.
    amazonPair =
      form.kind === "amazon_seller" &&
      (!!form.clientSecret.trim() || !!form.refreshToken.trim());
  // An eBay secret belongs to its keyset: another App ID takes its own. Its
  // parts are stored as one: a change to any takes the Cert ID and the
  // refresh token, and a signing key's two parts go together.
  const storedEbay = stored && "ebay" in stored ? stored.ebay : undefined,
    ebayMoved =
      form.kind === "ebay" &&
      !!storedEbay &&
      form.clientId.trim() !== (storedEbay.clientId || ""),
    ebaySigning =
      form.kind === "ebay" &&
      (!!form.signingKey.trim() || !!form.signingJwe.trim()),
    ebayPair =
      form.kind === "ebay" &&
      (!!form.clientSecret.trim() || !!form.refreshToken.trim() || ebaySigning);
  // An edit that changes the Drive folders, or which sets hold their PDFs,
  // reads Drive in full again.
  const storedFolders =
      stored && "google" in stored ? stored.google.driveFolders : undefined,
    drive =
      form.kind === "google" ? driveFolders(form).driveFolders : undefined,
    refolders =
      editing &&
      form.kind === "google" &&
      JSON.stringify(drive?.folderIds) !==
        JSON.stringify(storedFolders && (storedFolders.folderIds || [])),
    resets =
      editing &&
      form.kind === "google" &&
      !!drive?.pdfSetPerFolder !== !!storedFolders?.pdfSetPerFolder;
  const credentialRequired =
      !editing ||
      (form.kind === "slack" && storedApp) ||
      databricksMoved ||
      convexMoved ||
      restMoved ||
      shopifyMoved ||
      amazonMoved ||
      ebayMoved,
    // An OAuth grant's parts go together: once one is set, all are needed.
    grantStarted =
      form.kind === "google_ads" &&
      form.auth === "oauth" &&
      [form.clientId, form.clientSecret, form.refreshToken].some((part) =>
        part.trim(),
      ),
    // A role can't be tested where role access is off.
    untestable =
      (form.kind === "s3" || form.kind === "redshift") &&
      form.access === "role" &&
      roleOff,
    testable =
      !signingIn &&
      !slackApp &&
      (!editing || hasCredential(form)) &&
      !untestable;
  return (
    <div className="connect-data">
      <form
        className="form-grid"
        onSubmit={(e) => {
          e.preventDefault();
          // Enter connects once a test passed, and tests until then: Test is
          // the form's submit button until one passes (a form of several
          // fields submits on Enter only through one).
          if (pending) return;
          const by = (e.nativeEvent as SubmitEvent).submitter;
          if (by instanceof HTMLElement && by.dataset.action === "test")
            void test();
          else if (canSubmit) void submit();
          else if (testable && !discovered) void test();
        }}
      >
        {/* The steps end "paste it below": they come before the fields. */}
        {signingIn && signInKind ? (
          <SignInGuide kind={signInKind} installUrl={installUrl} />
        ) : (
          !editing && (
            <ConnectionGuide form={form} provider={service} engine={engine} />
          )
        )}
        {editing &&
          form.kind === "microsoft365" &&
          form.teams &&
          !(
            stored &&
            "microsoft365" in stored &&
            stored.microsoft365.teams
          ) && <TeamsGuide clientId={form.clientId} />}
        {account && (
          <p className="span2 muted small">
            {accountLine(connector!)}. Sign it in again from its page to change
            the account.
          </p>
        )}
        {editing && (
          <label className="span2">
            Connection name
            <input
              required
              maxLength={120}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
        )}
        {(form.kind === "stripe" ||
          form.kind === "workos" ||
          form.kind === "linear" ||
          form.kind === "calcom" ||
          form.kind === "granola" ||
          form.kind === "attio" ||
          form.kind === "hubspot" ||
          form.kind === "triple_whale" ||
          form.kind === "mollie" ||
          form.kind === "sevdesk" ||
          form.kind === "apollo") &&
          !noKey && (
            <label className="span2">
              {keyFields[form.kind][0]}
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint
                    ? `Leave blank to keep ${secretHint}`
                    : keyFields[form.kind][1]
                }
                value={form.apiKey}
                onChange={(e) => update("apiKey", e.target.value)}
              />
            </label>
          )}
        {form.kind === "sevdesk" && (
          <div className="span2 selection-row">
            <label className="checkbox">
              <input
                type="checkbox"
                checked={!!form.files}
                onChange={(e) => {
                  const files = e.target.checked;
                  setForm((f) => ({ ...f, files }) as Form);
                  setDirty(true);
                }}
              />
              <span>
                Receipt and invoice files
                <small>
                  The PDF of each voucher and each sent invoice as a document
                  too. Images are left out, and the first sync asks sevdesk for
                  one file at a time.
                </small>
              </span>
            </label>
          </div>
        )}
        {form.kind === "granola" && (
          <div className="span2 selection-row">
            <label className="checkbox">
              <input
                type="checkbox"
                checked={form.transcripts}
                onChange={(e) => {
                  const transcripts = e.target.checked;
                  setForm((f) => ({ ...f, transcripts }) as Form);
                  setDirty(true);
                }}
              />
              <span>
                Transcripts
                <small>
                  Each note’s transcript as a document too, in a Transcripts set
                  beside Notes. Transcripts are long: reading one into an
                  ontology costs several times what a note does.
                </small>
              </span>
            </label>
          </div>
        )}
        {form.kind === "slack" && (
          <>
            {slack && !SELF_HOSTED && !account && (
              <div className="span2 dc-slack-choice">
                <Segmented
                  label="Read Slack with"
                  value={form.credential}
                  onChange={(v) => chooseCredential(v as SlackCredential)}
                  options={[
                    { value: "app", label: "Use the Helix Slack app" },
                    { value: "token", label: "Use your own app’s token" },
                  ]}
                />
                <small className="muted">
                  {slackApp
                    ? "New messages arrive as they’re posted, and older history fills in over the next days."
                    : "Reads the full history at once, through an app you make in Slack."}
                </small>
              </div>
            )}
            {!slackApp && !noKey && (
              <label className="span2">
                Bot token
                <input
                  {...keyFocus}
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  required={credentialRequired}
                  placeholder={
                    secretHint && !storedApp
                      ? `Leave blank to keep ${secretHint}`
                      : "xoxb-…"
                  }
                  value={form.botToken}
                  onChange={(e) => update("botToken", e.target.value)}
                />
              </label>
            )}
            {slackApp && !step && (
              <p className="span2 muted small">
                Syncing Slack through Helix Foundry’s app isn’t available here.
                Use your own app’s token.
              </p>
            )}
            {slackApp && step && step.kind !== "ready" && (
              <div className="span2 dc-slack-step" role="status">
                {step.kind === "in_use" ? (
                  <p className="small">
                    <Link to={paths.connection(step.connectorId)}>
                      Another connection
                    </Link>{" "}
                    already reads this Slack workspace: a Slack workspace is
                    read by one connection.
                  </p>
                ) : (
                  <>
                    <p className="small">
                      {step.kind === "install"
                        ? "Add Helix Foundry to your Slack workspace first: Slack asks you to allow it, then brings you back here."
                        : step.why === "scopes"
                          ? "Helix Foundry needs new Slack permissions to sync channels. Add it to Slack again to grant them; it keeps answering in Slack meanwhile."
                          : "A Slack workspace admin or owner must add Helix Foundry to Slack before it can sync channels. It was added by someone who isn’t one."}
                    </p>
                    {step.canInstall ? (
                      <Button
                        variant="primary"
                        pending={installing}
                        onClick={() => void addToSlack()}
                      >
                        {step.kind === "install"
                          ? "Add Helix Foundry to Slack"
                          : "Reinstall"}
                      </Button>
                    ) : (
                      <p className="muted small">
                        An owner or admin of this workspace adds it from
                        Connectors › Slack.
                      </p>
                    )}
                    {installError && (
                      <p role="alert" className="small error-text">
                        {installError}
                      </p>
                    )}
                  </>
                )}
              </div>
            )}
            {slackApp && step?.kind === "ready" && (
              <p className="span2 small">
                Reads <strong>{step.team}</strong> through Helix Foundry, the
                app added in Connectors › Slack.
                {editing &&
                  !storedApp &&
                  " Your token keeps syncing until Helix Foundry has read the history."}
                {/* The app reads every table: none stays left out. */}
                {!!storedLeftOut.length &&
                  ` It reads every table, so ${storedLeftOut.join(", ")} will sync again.`}
              </p>
            )}
            {(!slackApp || step?.kind === "ready") && (
              <label>
                Days of history
                <input
                  type="number"
                  min={1}
                  max={slackApp ? SLACK_APP_HISTORY_DAYS : 365}
                  value={form.historyDays}
                  onChange={(e) => update("historyDays", e.target.value)}
                />
              </label>
            )}
            {binds &&
              step?.kind === "ready" &&
              (notice ? (
                <div className="span2 selection-row">
                  <label className="checkbox">
                    <input
                      type="checkbox"
                      checked={form.noticeVersion === slack!.noticeVersion}
                      onChange={(e) =>
                        change({
                          noticeVersion: e.target.checked
                            ? slack!.noticeVersion || 0
                            : 0,
                        } as Partial<Form>)
                      }
                    />
                    <span>
                      I’m allowed to have Helix keep this copy of {step.team}’s
                      channels
                      <small>{notice}</small>
                    </span>
                  </label>
                </div>
              ) : (
                <p role="alert" className="span2 small error-text">
                  Reload the page to read Helix Foundry’s current storage notice
                  before connecting.
                </p>
              ))}
          </>
        )}
        {form.kind === "notion" && !noKey && (
          <label className="span2">
            Integration secret
            <input
              {...keyFocus}
              type="password"
              autoComplete="off"
              spellCheck={false}
              required={credentialRequired}
              placeholder={
                secretHint ? `Leave blank to keep ${secretHint}` : "ntn_…"
              }
              value={form.token}
              onChange={(e) => update("token", e.target.value)}
            />
          </label>
        )}
        {form.kind === "notion" && (
          <label className="span2 checkbox">
            <input
              type="checkbox"
              checked={form.rowsOnly}
              // Which pages it reads changes no test: the tables listed stay.
              onChange={(e) => {
                setForm((f) => ({ ...f, rowsOnly: e.target.checked }) as Form);
                setDirty(true);
                renew();
              }}
            />
            <span>
              Database rows only
              <small>
                The pages table and its documents hold only the rows of the
                databases that sync (every shared database’s while every table
                syncs). Pages outside a database aren’t read.
              </small>
            </span>
          </label>
        )}
        {form.kind === "google" && (
          <>
            {/* Signed in, it reads as the person who signed in: no service
                account, and no one to act as. */}
            {!noKey && (
              <>
                <label className="span2">
                  Service account JSON key
                  <textarea
                    autoComplete="off"
                    spellCheck={false}
                    required={credentialRequired}
                    placeholder={
                      secretHint
                        ? `Leave blank to keep ${secretHint}`
                        : '{"type": "service_account", …}'
                    }
                    {...keyFocus}
                    value={form.serviceAccountKey}
                    onChange={(e) =>
                      update("serviceAccountKey", e.target.value)
                    }
                  />
                </label>
                <label className="span2">
                  Acts as
                  <input
                    type="email"
                    required
                    autoComplete="off"
                    spellCheck={false}
                    placeholder="admin@example.com"
                    value={form.subject}
                    onChange={(e) => update("subject", e.target.value)}
                  />
                </label>
              </>
            )}
            <label>
              Days of past events
              <input
                type="number"
                min={1}
                max={365}
                value={form.eventDays}
                onChange={(e) => update("eventDays", e.target.value)}
              />
            </label>
            <div className="span2 selection-row">
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={form.folders !== null}
                  onChange={(e) =>
                    change({
                      folders: e.target.checked ? "" : null,
                    } as Partial<Form>)
                  }
                />
                <span>
                  Only these Drive folders
                  <small>
                    Reads the files in the folders you name and every folder
                    under them, and only their Docs, Sheets, Slides, Office and
                    text files, transcripts and PDFs. Leave it off to read every
                    file {noKey ? "you" : "that user"} can open. Calendar and
                    the Directory are read either way.
                  </small>
                </span>
              </label>
            </div>
            {form.folders !== null && (
              <label className="span2">
                Drive folders
                <textarea
                  required
                  spellCheck={false}
                  placeholder={
                    "https://drive.google.com/drive/folders/1AbC…\n1XyZ…"
                  }
                  value={form.folders}
                  onChange={(e) => update("folders", e.target.value)}
                />
                <small className="muted">
                  Each folder’s link, or its id (what follows /folders/ in it),
                  one per line, up to 50. A shared drive’s link reads the whole
                  drive.
                </small>
              </label>
            )}
            {drive && (
              <div className="span2 selection-row">
                <label className="checkbox">
                  <input
                    type="checkbox"
                    checked={drive.pdfSetPerFolder}
                    onChange={(e) =>
                      change({ pdfSets: e.target.checked } as Partial<Form>)
                    }
                  />
                  <span>
                    A PDF set for each folder
                    <small>
                      Each folder keeps its own newest 1,000 PDFs, so a busy one
                      doesn’t push out another’s. A PDF goes to the nearest
                      folder you named above it. Up to {MAX_DRIVE_PDF_SETS}{" "}
                      folders. Off, one set keeps the newest 1,000 of them all.
                    </small>
                  </span>
                </label>
              </div>
            )}
            {drive?.pdfSetPerFolder &&
              drive.folderIds.length > MAX_DRIVE_PDF_SETS && (
                <p className="span2 muted small" role="status">
                  You named {drive.folderIds.length} folders, and at most{" "}
                  {MAX_DRIVE_PDF_SETS} can have a PDF set each. Name fewer, or
                  turn off A PDF set for each folder.
                </p>
              )}
            {refolders && (
              <p className="span2 muted small" role="status">
                {form.folders === null
                  ? `Saving reads Drive again in full: every file ${noKey ? "you" : "that user"} can open, and its documents, join this connection.`
                  : "Saving reads Drive again in full: files outside the folders, and their documents, leave this connection."}
              </p>
            )}
            {resets && (
              <p className="span2 muted small" role="status">
                {drive?.pdfSetPerFolder
                  ? "Saving moves this connection’s PDFs out of its PDFs set and into a new set for each folder. Ontologies that read these PDFs lose them when they next load or refresh, until you draft a version that reads the new sets. Anyone given only the PDFs set in Settings › Access needs the new ones too."
                  : "Saving moves this connection’s PDFs out of the folders’ sets and into its one PDFs set. Ontologies that read these PDFs lose them when they next load or refresh, until you draft a version that reads the PDFs set. Anyone given only a folder’s set in Settings › Access needs the PDFs set too."}
              </p>
            )}
          </>
        )}
        {form.kind === "databuddy" && (
          <>
            <label className="span2">
              API key
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint ? `Leave blank to keep ${secretHint}` : "dbdy_…"
                }
                value={form.apiKey}
                onChange={(e) => update("apiKey", e.target.value)}
              />
            </label>
            <label className="span2">
              Websites (optional)
              <textarea
                spellCheck={false}
                placeholder={"web_…\nweb_…"}
                value={form.websiteIds}
                onChange={(e) => update("websiteIds", e.target.value)}
              />
              <small className="muted">
                One website id per line. Leave blank to sync every website the
                key can read.
              </small>
            </label>
            <label>
              Days of history
              <input
                type="number"
                min={1}
                max={365}
                value={form.historyDays}
                onChange={(e) => update("historyDays", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "triple_whale" && (
          <>
            <label>
              Shop ID
              <input
                required
                autoComplete="off"
                spellCheck={false}
                value={form.shopId}
                placeholder="example.myshopify.com"
                onChange={(e) => update("shopId", e.target.value)}
              />
              <small className="muted">
                In Triple Whale’s address, after shop-id=.
              </small>
            </label>
            <label>
              Reporting currency
              <input
                required
                autoComplete="off"
                spellCheck={false}
                maxLength={3}
                value={form.currency}
                placeholder="USD"
                onChange={(e) => update("currency", e.target.value)}
              />
            </label>
            <label>
              Shop time zone
              <input
                required
                autoComplete="off"
                spellCheck={false}
                value={form.timezone}
                placeholder="America/New_York"
                onChange={(e) => update("timezone", e.target.value)}
              />
            </label>
            <label>
              History start (optional)
              <input
                type="date"
                min="2000-01-01"
                value={form.historyStart}
                onChange={(e) => update("historyStart", e.target.value)}
              />
              <small className="muted">
                Leave blank for a year before today.
              </small>
            </label>
            <div className="span2 selection-row">
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={form.campaigns}
                  onChange={(e) => {
                    const campaigns = e.target.checked;
                    setForm((f) => ({ ...f, campaigns }) as Form);
                    setDirty(true);
                  }}
                />
                <span>
                  Campaigns by day
                  <small>
                    Spend, impressions and clicks of each campaign. Read in full
                    at every sync, two requests a day of history.
                  </small>
                </span>
              </label>
              {(
                [
                  [
                    "orderCosts",
                    "Order discounts, fees, refunds and cost of goods",
                  ],
                  ["adBids", "Ad and ad set bids"],
                  ["reports", "Marketing and sales reports"],
                ] as const
              ).map(([key, label]) => (
                <label className="checkbox" key={key}>
                  <input
                    type="checkbox"
                    checked={form[key]}
                    onChange={(e) => {
                      const checked = e.target.checked;
                      setForm((f) => ({ ...f, [key]: checked }) as Form);
                      setDirty(true);
                    }}
                  />
                  <span>{label}</span>
                </label>
              ))}
            </div>
          </>
        )}
        {form.kind === "klaviyo" && (
          <>
            <label className="span2">
              Private API key
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint ? `Leave blank to keep ${secretHint}` : "pk_…"
                }
                value={form.apiKey}
                onChange={(e) => update("apiKey", e.target.value)}
              />
            </label>
            <label>
              History from (optional)
              <input
                type="date"
                min="2012-01-01"
                max={new Date().toISOString().slice(0, 10)}
                value={form.historyStart}
                onChange={(e) => update("historyStart", e.target.value)}
              />
              <small className="muted">
                The first day of events and statistics. Leave blank for two
                years back. Segment statistics start at 2023-06-01 at the
                earliest, as far back as Klaviyo keeps them.
              </small>
            </label>
            <label>
              Conversion metric (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="Metric id"
                value={form.conversionMetricId}
                onChange={(e) => update("conversionMetricId", e.target.value)}
              />
              <small className="muted">
                The metric id campaign and flow statistics count conversions and
                revenue by. Leave blank for Placed Order.
              </small>
            </label>
            <label className="span2">
              Event metrics (optional)
              <textarea
                spellCheck={false}
                placeholder={"Metric id\nMetric id"}
                value={form.eventMetricIds}
                onChange={(e) => update("eventMetricIds", e.target.value)}
              />
              <small className="muted">
                One metric id per line: the events to sync. Leave blank for
                Placed Order. Every metric’s daily totals sync either way.
              </small>
            </label>
            <label className="span2">
              Segments (optional)
              <textarea
                spellCheck={false}
                placeholder={"Segment id\nSegment id"}
                value={form.segmentIds}
                onChange={(e) => update("segmentIds", e.target.value)}
              />
              <small className="muted">
                Up to 100 segment ids, one per line: their members sync. Leave
                blank to sync no segment’s members.
              </small>
            </label>
            <div className="span2 selection-row">
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={form.predictiveAnalytics}
                  onChange={(e) => {
                    const predictiveAnalytics = e.target.checked;
                    setForm((f) => ({ ...f, predictiveAnalytics }) as Form);
                    setDirty(true);
                  }}
                />
                <span>
                  Predictive analytics
                  <small>
                    Each profile’s predicted lifetime value, churn risk and next
                    order date. Profiles sync more slowly.
                  </small>
                </span>
              </label>
            </div>
          </>
        )}
        {form.kind === "meta_ads" && (
          <>
            <label className="span2">
              System user access token
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint ? `Leave blank to keep ${secretHint}` : "EAA…"
                }
                value={form.apiKey}
                onChange={(e) => update("apiKey", e.target.value)}
              />
            </label>
            <label className="span2">
              Ad accounts (optional)
              <textarea
                spellCheck={false}
                placeholder={"act_1234567890\nact_…"}
                value={form.adAccountIds}
                onChange={(e) => update("adAccountIds", e.target.value)}
              />
              <small className="muted">
                One ad account id per line. Leave blank to sync every ad account
                the system user is assigned.
              </small>
            </label>
            <label className="span2">
              History start (optional)
              <input
                type="date"
                min="2010-01-01"
                max={new Date().toISOString().slice(0, 10)}
                value={form.historyStart}
                onChange={(e) => update("historyStart", e.target.value)}
              />
              <small className="muted">
                The first day of insights to keep. Leave blank for two years
                before today. Meta serves only the last 37 months, so Foundry
                starts at whichever is later, and keeps every day it reads once
                Meta stops serving it.
              </small>
            </label>
            <MetaAdsChoices form={form} setForm={setForm} setDirty={setDirty} />
            {form.productInsights && (
              <label className="span2">
                Months of product insights (optional)
                <input
                  type="number"
                  min={2}
                  max={37}
                  placeholder="2"
                  value={form.productMonths}
                  onChange={(e) => update("productMonths", e.target.value)}
                />
                <small className="muted">
                  2 to 37. Every daily full read builds one report for each day
                  of them again, for each ad account, so a year takes hours.
                </small>
              </label>
            )}
            <fieldset className="span2 plain-fieldset">
              <legend>Breakdowns (optional)</legend>
              <p className="muted small">
                Each one you tick is a table of its own, one more report for
                every 92 days of each ad account. Region and hour of day hold
                many rows a day.
              </p>
              <div className="table-selection">
                {META_ADS_BREAKDOWNS.map((b) => (
                  <div className="selection-row" key={b.value}>
                    <label className="checkbox">
                      <input
                        type="checkbox"
                        checked={form.breakdowns.includes(b.value)}
                        onChange={(e) => {
                          const on = e.target.checked;
                          setForm(
                            (f) =>
                              ({
                                ...f,
                                breakdowns: on
                                  ? [
                                      ...(f as { breakdowns: string[] })
                                        .breakdowns,
                                      b.value,
                                    ]
                                  : (
                                      f as { breakdowns: string[] }
                                    ).breakdowns.filter((x) => x !== b.value),
                              }) as Form,
                          );
                          setDirty(true);
                        }}
                      />
                      <span>
                        {b.label}
                        <small>{b.table}</small>
                      </span>
                    </label>
                  </div>
                ))}
              </div>
            </fieldset>
            <label className="span2">
              Product catalogs (optional)
              <textarea
                spellCheck={false}
                placeholder={"1234567890123456"}
                value={form.catalogIds}
                onChange={(e) => update("catalogIds", e.target.value)}
              />
              <small className="muted">
                One catalog id per line, from Commerce Manager › Settings. Each
                catalog’s items land in product_items, whose retailer_id is your
                shop’s own id of the item. The token needs the
                catalog_management permission, and the system user the catalog.
              </small>
            </label>
          </>
        )}
        {form.kind === "salesforce" && (
          <>
            <label className="span2">
              My Domain URL
              <input
                type="url"
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="https://acme.my.salesforce.com"
                value={form.myDomain}
                onChange={(e) => update("myDomain", e.target.value)}
              />
            </label>
            <label className="span2">
              Consumer key
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="3MVG9…"
                value={form.consumerKey}
                onChange={(e) => update("consumerKey", e.target.value)}
              />
            </label>
            <label className="span2">
              Consumer secret
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint ? `Leave blank to keep ${secretHint}` : ""
                }
                value={form.consumerSecret}
                onChange={(e) => update("consumerSecret", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "dealhub" && (
          <>
            <label className="span2">
              Instance
              <Select<DealhubInstance>
                label="Instance"
                value={form.instance as DealhubInstance}
                placeholder="Choose where your DealHub instance runs…"
                onChange={(instance) => change({ instance } as Partial<Form>)}
                options={[
                  { value: "us", label: "US", hint: DEALHUB_HOSTS.us },
                  { value: "eu", label: "EU", hint: DEALHUB_HOSTS.eu },
                  {
                    value: "api",
                    label: "api.dealhub.io",
                    hint: DEALHUB_HOSTS.api,
                  },
                  { value: "other", label: "Other", hint: "a sandbox’s host" },
                ]}
              />
            </label>
            {form.instance === "other" && (
              <label className="span2">
                Host
                <input
                  required
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="acme-sandbox.dealhub.io"
                  value={form.host}
                  onChange={(e) => update("host", e.target.value)}
                />
              </label>
            )}
            <label>
              Client ID
              <input
                autoComplete="off"
                spellCheck={false}
                value={form.clientId}
                onChange={(e) => update("clientId", e.target.value)}
              />
            </label>
            <label>
              Client secret
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint ? `Leave blank to keep ${secretHint}` : ""
                }
                value={form.clientSecret}
                onChange={(e) => update("clientSecret", e.target.value)}
              />
            </label>
            <p className="span2 muted small">
              Leave Client ID blank for a token that is one secret. Use a token
              an administrator made, which sees every quote.
            </p>
          </>
        )}
        {form.kind === "paypal" && (
          <PayPalFields
            form={form}
            update={update}
            keyFocus={keyFocus}
            credentialRequired={credentialRequired}
            editing={editing}
          />
        )}
        {form.kind === "amazon_seller" && (
          <>
            <label>
              Region
              <Select
                label="Region"
                value={form.region}
                onChange={(region) =>
                  change({ region, marketplaces: [] } as Partial<Form>)
                }
                options={(Object.keys(AMAZON_REGIONS) as AmazonRegion[]).map(
                  (value) => ({ value, label: AMAZON_REGIONS[value] }),
                )}
              />
            </label>
            <label>
              History start (optional)
              <input
                type="date"
                min="2015-01-01"
                max={new Date().toISOString().slice(0, 10)}
                value={form.historyStart}
                onChange={(e) => update("historyStart", e.target.value)}
              />
            </label>
            <p className="span2 muted small">
              Left blank, Foundry reads the last two years. Orders go back as
              far as you choose (those older than two years from Amazon’s
              archive), but Amazon keeps settlement reports for 90 days and
              transactions, payouts and sales and traffic for two years,
              whatever this says. A longer history takes Amazon’s report quota
              for longer: about a minute for each month of orders.
            </p>
            <fieldset className="span2 plain-fieldset">
              <legend>Marketplaces (optional)</legend>
              <p className="muted small">
                Leave them all unticked to read every marketplace you sell in in
                this region.
              </p>
              <div className="table-selection">
                {AMAZON_MARKETPLACES[form.region].map(([id, country]) => (
                  <div className="selection-row" key={id}>
                    <label className="checkbox">
                      <input
                        type="checkbox"
                        checked={form.marketplaces.includes(id)}
                        onChange={(e) =>
                          change({
                            marketplaces: e.target.checked
                              ? [...form.marketplaces, id]
                              : form.marketplaces.filter((m) => m !== id),
                          } as Partial<Form>)
                        }
                      />
                      <span>
                        {country}
                        <small>{id}</small>
                      </span>
                    </label>
                  </div>
                ))}
              </div>
            </fieldset>
            <label className="span2">
              LWA client identifier
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="amzn1.application-oa2-client.…"
                value={form.clientId}
                onChange={(e) => update("clientId", e.target.value)}
              />
            </label>
            <label>
              LWA client secret
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired || amazonPair}
                placeholder={
                  secretHint && !amazonMoved && !amazonPair
                    ? "Leave blank to keep the stored one"
                    : "amzn1.oa2-cs.v1.…"
                }
                value={form.clientSecret}
                onChange={(e) => update("clientSecret", e.target.value)}
              />
            </label>
            <label>
              Refresh token
              <input
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired || amazonPair}
                placeholder={
                  secretHint && !amazonMoved && !amazonPair
                    ? `Leave blank to keep ${secretHint}`
                    : "Atzr|…"
                }
                value={form.refreshToken}
                onChange={(e) => update("refreshToken", e.target.value)}
              />
            </label>
            <p className="span2 muted small">
              Enter the client secret and the refresh token together: changing
              either takes both. Amazon makes you rotate the client secret every
              180 days; when you do, enter the new secret here with the refresh
              token.
            </p>
            <fieldset className="span2 plain-fieldset">
              <legend>Optional tables</legend>
              <p className="muted small">
                Each report you tick adds Amazon reports to every full read, at
                Amazon’s pace of about one a minute: one a month for a monthly
                one, one for the others. Fee breakdowns read no report.
              </p>
              <div className="table-selection">
                {AMAZON_OPTIONAL_TABLES.map(([table, label, about]) => (
                  <div className="selection-row" key={table}>
                    <label className="checkbox">
                      <input
                        type="checkbox"
                        checked={form.extraTables.includes(table)}
                        onChange={(e) =>
                          change({
                            extraTables: e.target.checked
                              ? [...form.extraTables, table]
                              : form.extraTables.filter((t) => t !== table),
                          } as Partial<Form>)
                        }
                      />
                      <span>
                        {label}
                        <small>
                          {about}
                          {amazonDated(table) &&
                          table !== "fba_inventory_ledger"
                            ? " · monthly"
                            : ""}
                        </small>
                      </span>
                    </label>
                  </div>
                ))}
              </div>
            </fieldset>
            {form.extraTables.some((t) => amazonDated(t)) && (
              <>
                <label>
                  Months of monthly reports (optional)
                  <input
                    type="number"
                    min={1}
                    max={18}
                    placeholder="3"
                    value={form.reportMonths}
                    onChange={(e) => update("reportMonths", e.target.value)}
                  />
                </label>
                <p className="span2 muted small">
                  How many months, this one counted, each full read asks for.
                  Earlier months stay as they were first read and are never
                  asked for again, so choose more before the first sync for more
                  history (Amazon keeps 18 months), then fewer for faster syncs.
                  {form.extraTables.includes("vat_transactions") &&
                    " VAT transactions always ask for at least 2."}
                </p>
              </>
            )}
          </>
        )}
        {form.kind === "ebay" && (
          <>
            <label>
              App ID (Client ID)
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="YourName-HelixFou-PRD-…"
                value={form.clientId}
                onChange={(e) => update("clientId", e.target.value)}
              />
            </label>
            <label>
              History start (optional)
              <input
                type="date"
                min="2015-01-01"
                max={new Date().toISOString().slice(0, 10)}
                value={form.historyStart}
                onChange={(e) => update("historyStart", e.target.value)}
              />
            </label>
            <p className="span2 muted small">
              Left blank, Foundry reads the last two years. eBay serves orders
              for two years, returns, cancellations, inquiries and payment
              disputes for 18 months and Finances for five years, whatever this
              says.
            </p>
            <label>
              Cert ID (Client Secret)
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired || ebayPair}
                placeholder={
                  secretHint && !ebayMoved && !ebayPair
                    ? "Leave blank to keep the stored one"
                    : "PRD-…"
                }
                value={form.clientSecret}
                onChange={(e) => update("clientSecret", e.target.value)}
              />
            </label>
            <label>
              User refresh token
              <input
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired || ebayPair}
                placeholder={
                  secretHint && !ebayMoved && !ebayPair
                    ? `Leave blank to keep ${secretHint}`
                    : "v^1.1#…"
                }
                value={form.refreshToken}
                onChange={(e) => update("refreshToken", e.target.value)}
              />
            </label>
            <p className="span2 muted small">
              Enter the Cert ID and the refresh token together: changing either,
              or the signing key, takes both, and the signing key again if the
              connection uses one. eBay’s refresh token lasts 18 months, and
              changing the seller’s eBay password ends it; then enter a new one
              here.
            </p>
            <details className="span2 disclosure">
              <summary>Signing key (sellers in the EU or the UK)</summary>
              <div className="form-grid">
                <p className="span2 muted small">
                  eBay’s Finances API answers sellers based in the EU or the UK
                  only to signed requests. Without a signing key, their
                  transactions, payouts and funds aren’t read. Enter the key’s
                  private key and its JWE together.
                </p>
                <label className="span2">
                  Private key
                  <textarea
                    autoComplete="off"
                    spellCheck={false}
                    required={ebaySigning}
                    placeholder={
                      secretHint && !ebayPair
                        ? "Leave blank to keep the stored key, if any"
                        : "-----BEGIN PRIVATE KEY-----"
                    }
                    value={form.signingKey}
                    onChange={(e) => update("signingKey", e.target.value)}
                  />
                </label>
                <label className="span2">
                  JWE
                  <textarea
                    autoComplete="off"
                    spellCheck={false}
                    required={ebaySigning}
                    placeholder="eyJ…"
                    value={form.signingJwe}
                    onChange={(e) => update("signingJwe", e.target.value)}
                  />
                </label>
              </div>
            </details>
          </>
        )}
        {form.kind === "microsoft365" && (
          <>
            <label>
              Directory (tenant) ID
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="contoso.onmicrosoft.com"
                value={form.tenantId}
                onChange={(e) => update("tenantId", e.target.value)}
              />
            </label>
            <label>
              Application (client) ID
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="00000000-0000-0000-0000-000000000000"
                value={form.clientId}
                onChange={(e) => update("clientId", e.target.value)}
              />
            </label>
            <label className="span2">
              Client secret value
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint
                    ? `Leave blank to keep ${secretHint}`
                    : "The secret’s Value, not its ID"
                }
                value={form.clientSecret}
                onChange={(e) => update("clientSecret", e.target.value)}
              />
            </label>
            <label className="span2">
              Sites (optional)
              <textarea
                spellCheck={false}
                placeholder={"https://contoso.sharepoint.com/sites/sales"}
                value={form.sites}
                onChange={(e) => update("sites", e.target.value)}
              />
              <small className="muted">
                One site address per line. Leave blank to sync every site the
                app can read; with Sites.Selected, list the sites it was
                granted.
              </small>
            </label>
            <div className="span2 selection-row">
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={form.oneDrive}
                  onChange={(e) => {
                    const oneDrive = e.target.checked;
                    setForm((f) => ({ ...f, oneDrive }) as Form);
                    setDirty(true);
                  }}
                />
                <span>
                  OneDrive
                  <small>
                    Every user’s OneDrive too: its files, and its PDFs, Office
                    and text files as documents in OneDrive sets.
                  </small>
                </span>
              </label>
            </div>
            <div className="span2 selection-row">
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={form.teams}
                  onChange={(e) => {
                    const teams = e.target.checked;
                    setForm((f) => ({ ...f, teams }) as Form);
                    setDirty(true);
                  }}
                />
                <span>
                  Microsoft Teams
                  <small>
                    The channels of each team the app’s Teams package is added
                    to: their messages and replies, and each channel’s day as a
                    document in Teams conversations. Changing it syncs again in
                    full.
                  </small>
                </span>
              </label>
            </div>
          </>
        )}
        {form.kind === "powerbi" && (
          <>
            <label>
              Directory (tenant) ID
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="contoso.onmicrosoft.com"
                value={form.tenantId}
                onChange={(e) => update("tenantId", e.target.value)}
              />
            </label>
            <label>
              Application (client) ID
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="00000000-0000-0000-0000-000000000000"
                value={form.clientId}
                onChange={(e) => update("clientId", e.target.value)}
              />
            </label>
            <label className="span2">
              Client secret value
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint
                    ? `Leave blank to keep ${secretHint}`
                    : "The secret’s Value, not its ID"
                }
                value={form.clientSecret}
                onChange={(e) => update("clientSecret", e.target.value)}
              />
            </label>
            <label className="span2">
              Workspaces (optional)
              <textarea
                spellCheck={false}
                placeholder="https://app.powerbi.com/groups/00000000-0000-0000-0000-000000000000/list"
                value={form.workspaces}
                onChange={(e) => update("workspaces", e.target.value)}
              />
              <small className="muted">
                One workspace address or ID per line. Leave blank to sync every
                workspace the app was added to.
              </small>
            </label>
          </>
        )}
        {form.kind === "github" && (
          <>
            {!noKey && (
              <label className="span2">
                Personal access token
                <input
                  {...keyFocus}
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  required={credentialRequired}
                  placeholder={
                    secretHint
                      ? `Leave blank to keep ${secretHint}`
                      : "github_pat_…"
                  }
                  value={form.token}
                  onChange={(e) => update("token", e.target.value)}
                />
              </label>
            )}
            <label className="span2">
              Repositories (optional)
              <textarea
                spellCheck={false}
                placeholder={"acme/api\nacme/web"}
                value={form.repos}
                onChange={(e) => update("repos", e.target.value)}
                aria-describedby={widened ? "dc-widen" : undefined}
              />
              <small className="muted">
                {noKey
                  ? "One owner/name per line. Leave blank to sync every repository Helix Foundry is installed on that the account can see; of more than 100, the 100 pushed to last."
                  : "One owner/name per line. Leave blank to sync every repository the token can read; of more than 100, the 100 pushed to last."}
              </small>
            </label>
            <label>
              Review history (days)
              <input
                type="number"
                min={1}
                max={365}
                value={form.reviewDays}
                onChange={(e) => update("reviewDays", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "posthog" && (
          <>
            {!noKey && (
              <label className="span2">
                Personal API key
                <input
                  {...keyFocus}
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  required={credentialRequired}
                  placeholder={
                    secretHint ? `Leave blank to keep ${secretHint}` : "phx_…"
                  }
                  value={form.apiKey}
                  onChange={(e) => update("apiKey", e.target.value)}
                />
              </label>
            )}
            {/* Signed in, it is US Cloud's: Pipes' PostHog has no region. */}
            {!account && (
              <label>
                Region
                <Select
                  label="Region"
                  value={form.region}
                  onChange={(v) => update("region", v)}
                  options={[
                    { value: "us", label: "US Cloud" },
                    { value: "eu", label: "EU Cloud" },
                    { value: "custom", label: "Self-hosted" },
                  ]}
                />
              </label>
            )}
            {!editing && !SELF_HOSTED && signIn && keyOnly && (
              <p className="span2 muted small">
                EU Cloud and self-hosted PostHog connect with a personal API
                key: signing in reaches US Cloud only.
              </p>
            )}
            <label>
              Project ID (optional)
              <input
                inputMode="numeric"
                placeholder="Found in project settings"
                value={form.projectId}
                onChange={(e) => update("projectId", e.target.value)}
                aria-describedby={widened ? "dc-widen" : undefined}
              />
            </label>
            {form.region === "custom" && (
              <label className="span2">
                PostHog URL
                <input
                  required
                  type="url"
                  placeholder="https://posthog.example.com"
                  value={form.host}
                  onChange={(e) => update("host", e.target.value)}
                />
              </label>
            )}
            <label>
              Event history (days)
              <input
                type="number"
                min={1}
                max={365}
                value={form.eventDays}
                onChange={(e) => update("eventDays", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "bigquery" && (
          <>
            <label className="span2">
              Service account JSON key
              <textarea
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint
                    ? `Leave blank to keep ${secretHint}`
                    : '{"type": "service_account", …}'
                }
                {...keyFocus}
                value={form.serviceAccountKey}
                onChange={(e) => update("serviceAccountKey", e.target.value)}
              />
            </label>
            <label>
              Project ID (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="The key’s project"
                value={form.project}
                onChange={(e) => update("project", e.target.value)}
              />
            </label>
            <label>
              Datasets (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="Every dataset it can read"
                value={form.datasets}
                onChange={(e) => update("datasets", e.target.value)}
              />
            </label>
            <label className="span2">
              Cursor columns (optional)
              <textarea
                autoComplete="off"
                spellCheck={false}
                placeholder="sales.orders updated_at"
                value={form.cursorColumns}
                onChange={(e) => update("cursorColumns", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "snowflake" && (
          <>
            <label className="span2">
              Account identifier
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="myorg-myaccount"
                value={form.account}
                onChange={(e) => update("account", e.target.value)}
              />
            </label>
            <label>
              Username
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="FOUNDRY"
                value={form.user}
                onChange={(e) => update("user", e.target.value)}
              />
            </label>
            <label>
              Role (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="FOUNDRY_READER"
                value={form.role}
                onChange={(e) => update("role", e.target.value)}
              />
            </label>
            <label className="span2">
              Private key
              <textarea
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint
                    ? `Leave blank to keep the key ${secretHint}`
                    : "-----BEGIN PRIVATE KEY-----"
                }
                {...keyFocus}
                value={form.privateKey}
                onChange={(e) => update("privateKey", e.target.value)}
              />
            </label>
            <label>
              Warehouse
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="FOUNDRY_XS"
                value={form.warehouse}
                onChange={(e) => update("warehouse", e.target.value)}
              />
            </label>
            <label>
              Database
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="ANALYTICS"
                value={form.database}
                onChange={(e) => update("database", e.target.value)}
              />
            </label>
            <label className="span2">
              Schemas (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="Every schema the role can read"
                value={form.schemas}
                onChange={(e) => update("schemas", e.target.value)}
              />
            </label>
            <label className="span2">
              Cursor columns (optional)
              <textarea
                autoComplete="off"
                spellCheck={false}
                placeholder="SALES.ORDERS UPDATED_AT"
                value={form.cursorColumns}
                onChange={(e) => update("cursorColumns", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "oracle" && (
          <>
            <label>
              Host
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="db.example.com"
                value={form.host}
                onChange={(e) => update("host", e.target.value)}
              />
            </label>
            <label>
              Port
              <input
                type="number"
                min={1}
                max={65535}
                autoComplete="off"
                placeholder={ORACLE_PORT}
                value={form.port}
                onChange={(e) => update("port", e.target.value)}
              />
            </label>
            <label>
              Service name
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="FREEPDB1"
                value={form.serviceName}
                onChange={(e) => update("serviceName", e.target.value)}
              />
            </label>
            <label>
              Username
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="FOUNDRY"
                value={form.user}
                onChange={(e) => update("user", e.target.value)}
              />
            </label>
            <label className="span2">
              Password
              <input
                type="password"
                autoComplete="off"
                required={credentialRequired}
                placeholder={
                  editing ? "Leave blank to keep the stored password" : ""
                }
                {...keyFocus}
                value={form.password}
                onChange={(e) => update("password", e.target.value)}
              />
            </label>
            <label className="span2">
              Schemas (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="Every schema the user can read"
                value={form.schemas}
                onChange={(e) => update("schemas", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "redshift" && (
          <RedshiftFields
            form={form}
            setup={setup}
            editing={editing}
            storedPassword={storedPassword}
            keyFocus={keyFocus}
            onChange={change}
          />
        )}
        {form.kind === "rest" && (
          <>
            <label className="span2">
              REST definition (JSON)
              <textarea
                rows={10}
                autoComplete="off"
                spellCheck={false}
                required
                placeholder={
                  '{"url":"https://api.example.com","auth":"bearer","root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"]}}'
                }
                value={form.definitionJson}
                onChange={(e) => update("definitionJson", e.target.value)}
              />
              <small className="muted">
                {stored &&
                "rest" in stored &&
                restWindowed(stored.rest.definitionJson || "")
                  ? "This definition has a window, so only its request_limit, its allow_empty and the window’s days can change. For anything else, make a new connection."
                  : "The guide has an example to start from. Never put a credential here."}
              </small>
            </label>
            <label className="span2">
              Read-only credential
              <input
                type="password"
                autoComplete="new-password"
                required={!!credentialRequired}
                placeholder={
                  secretHint && !restMoved
                    ? "Leave blank to keep the stored credential"
                    : "Token, username:password or the pair the API issued"
                }
                {...keyFocus}
                value={form.apiKey}
                onChange={(e) => update("apiKey", e.target.value)}
              />
            </label>
          </>
        )}

        {form.kind === "convex" && (
          <>
            <label className="span2">
              Deployment URL
              <input
                required
                inputMode="url"
                autoComplete="off"
                spellCheck={false}
                placeholder="https://happy-otter-123.convex.cloud"
                value={form.deploymentUrl}
                onChange={(e) => update("deploymentUrl", e.target.value)}
              />
            </label>
            <label className="span2">
              Deploy key
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint && !convexMoved
                    ? `Leave blank to keep ${secretHint}`
                    : "prod:happy-otter-123|…"
                }
                value={form.apiKey}
                onChange={(e) => update("apiKey", e.target.value)}
              />
            </label>
            <p className="span2 muted small">
              Foundry reads through Convex’s streaming export, which Convex
              Cloud offers on its{" "}
              <a
                href="https://www.convex.dev/plans"
                target="_blank"
                rel="noopener noreferrer"
              >
                Pro plan
              </a>
              . Self-hosted deployments have it.
            </p>
          </>
        )}
        {form.kind === "shopify" && (
          <ShopifyFields
            form={form}
            update={update}
            change={change}
            keyFocus={keyFocus}
            credentialRequired={credentialRequired}
            secretHint={secretHint}
            shopifyMoved={shopifyMoved}
          />
        )}
        {form.kind === "microsoft_ads" && (
          <>
            <label className="span2">
              Entra application (client) ID
              <input
                required
                autoComplete="off"
                spellCheck={false}
                value={form.clientId}
                onChange={(e) => update("clientId", e.target.value)}
              />
            </label>
            <label>
              Manager customer ID
              <input
                required
                inputMode="numeric"
                pattern="[1-9][0-9]*"
                readOnly={editing}
                value={form.customerId}
                onChange={(e) => update("customerId", e.target.value)}
              />
            </label>
            <label>
              Advertiser account ID
              <input
                required
                inputMode="numeric"
                pattern="[1-9][0-9]*"
                readOnly={editing}
                value={form.accountId}
                onChange={(e) => update("accountId", e.target.value)}
              />
            </label>
            <label className="span2">
              First day of history (optional)
              <input
                type="date"
                value={form.historyStart}
                onChange={(e) => update("historyStart", e.target.value)}
              />
            </label>
            {(
              [
                ["clientSecret", "Client secret"],
                ["refreshToken", "Refresh token"],
                ["developerToken", "Developer token"],
              ] as const
            ).map(([field, label]) => (
              <label key={field}>
                {label}
                <input
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  {...(field === "clientSecret" ? keyFocus : {})}
                  required={
                    credentialRequired ||
                    !!(
                      form.clientSecret ||
                      form.refreshToken ||
                      form.developerToken
                    )
                  }
                  placeholder={
                    secretHint
                      ? "Leave all three blank to keep credentials"
                      : undefined
                  }
                  value={form[field]}
                  onChange={(e) => update(field, e.target.value)}
                />
              </label>
            ))}
            <p className="span2 muted small">
              A refresh token lasts about 90 days and Foundry can’t renew it.
              Enter a new one before then, with the client secret and developer
              token, or syncs stop.
            </p>
          </>
        )}
        {form.kind === "google_ads" && (
          <>
            <div className="span2">
              <Segmented
                label="Sign in with"
                value={form.auth}
                onChange={(v) => update("auth", v)}
                options={[
                  { value: "key", label: "Service account key" },
                  { value: "oauth", label: "OAuth client" },
                ]}
              />
            </div>
            {form.auth === "key" ? (
              <label className="span2">
                JSON key
                <textarea
                  autoComplete="off"
                  spellCheck={false}
                  required={credentialRequired}
                  placeholder={
                    secretHint
                      ? `Leave blank to keep ${secretHint}`
                      : '{"type": "service_account", …}'
                  }
                  {...keyFocus}
                  value={form.credentialsJson}
                  onChange={(e) => update("credentialsJson", e.target.value)}
                />
              </label>
            ) : (
              <>
                <label>
                  Client ID
                  <input
                    required={credentialRequired || grantStarted}
                    autoComplete="off"
                    spellCheck={false}
                    placeholder={
                      secretHint
                        ? `Leave blank to keep ${secretHint}`
                        : "…apps.googleusercontent.com"
                    }
                    value={form.clientId}
                    onChange={(e) => update("clientId", e.target.value)}
                  />
                </label>
                <label>
                  Client secret
                  <input
                    {...keyFocus}
                    type="password"
                    autoComplete="off"
                    spellCheck={false}
                    required={credentialRequired || grantStarted}
                    value={form.clientSecret}
                    onChange={(e) => update("clientSecret", e.target.value)}
                  />
                </label>
                <label className="span2">
                  Refresh token
                  <input
                    type="password"
                    autoComplete="off"
                    spellCheck={false}
                    required={credentialRequired || grantStarted}
                    value={form.refreshToken}
                    onChange={(e) => update("refreshToken", e.target.value)}
                  />
                </label>
              </>
            )}
            <label>
              Manager account ID (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                inputMode="numeric"
                placeholder="123-456-7890"
                value={form.loginCustomerId}
                onChange={(e) => update("loginCustomerId", e.target.value)}
              />
            </label>
            <label>
              First day of history (optional)
              <input
                type="date"
                min="2000-01-01"
                max={new Date().toISOString().slice(0, 10)}
                value={form.historyStart}
                onChange={(e) => update("historyStart", e.target.value)}
              />
            </label>
            <label>
              Days of detailed reports
              <input
                type="number"
                min={30}
                max={1130}
                value={form.recentDays}
                onChange={(e) => update("recentDays", e.target.value)}
              />
            </label>
            <label className="span2">
              Account IDs (optional)
              <textarea
                autoComplete="off"
                spellCheck={false}
                placeholder="Every account it reaches, up to 50"
                value={form.customerIds}
                onChange={(e) => update("customerIds", e.target.value)}
              />
            </label>
            <p className="span2 muted small">
              Blank history starts two years back. Google Ads serves 37 months
              of daily data: Foundry keeps older days only from earlier syncs.
              Days of detailed reports is how long the days of ads, keywords,
              products, regions and audiences, and clicks, are kept. Google
              serves clicks for 90 days and change events for 30.
            </p>
          </>
        )}
        {form.kind === "databricks" && (
          <>
            <label className="span2">
              Workspace URL
              <input
                required
                inputMode="url"
                autoComplete="off"
                spellCheck={false}
                placeholder="https://dbc-a1b2c3d4-e5f6.cloud.databricks.com"
                value={form.workspaceUrl}
                onChange={(e) => update("workspaceUrl", e.target.value)}
              />
            </label>
            <label className="span2">
              SQL warehouse ID
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="a1b2c3d4e5f67890, or its HTTP path"
                value={form.warehouseId}
                onChange={(e) => update("warehouseId", e.target.value)}
              />
            </label>
            <div className="span2">
              <Segmented
                label="Sign in with"
                value={form.auth}
                onChange={(v) => update("auth", v)}
                options={[
                  { value: "oauth", label: "Service principal (OAuth)" },
                  { value: "token", label: "Personal access token" },
                ]}
              />
            </div>
            {form.auth === "oauth" ? (
              <>
                <label>
                  Client ID
                  <input
                    required
                    autoComplete="off"
                    spellCheck={false}
                    placeholder="6f1c2b0e-8d3a-4c5e-9f00-…"
                    value={form.clientId}
                    onChange={(e) => update("clientId", e.target.value)}
                  />
                </label>
                <label>
                  OAuth secret
                  <input
                    {...keyFocus}
                    type="password"
                    autoComplete="off"
                    spellCheck={false}
                    required={credentialRequired}
                    placeholder={
                      secretHint && !databricksMoved
                        ? `Leave blank to keep ${secretHint}`
                        : "dose…"
                    }
                    value={form.clientSecret}
                    onChange={(e) => update("clientSecret", e.target.value)}
                  />
                </label>
              </>
            ) : (
              <label className="span2">
                Personal access token
                <input
                  {...keyFocus}
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  required={credentialRequired}
                  placeholder={
                    secretHint && !databricksMoved
                      ? `Leave blank to keep ${secretHint}`
                      : "dapi…"
                  }
                  value={form.token}
                  onChange={(e) => update("token", e.target.value)}
                />
              </label>
            )}
            <label className="span2">
              Catalogs
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="main"
                value={form.catalogs}
                onChange={(e) => update("catalogs", e.target.value)}
              />
            </label>
            <label className="span2">
              Schemas (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="Every schema of the catalogs"
                value={form.schemas}
                onChange={(e) => update("schemas", e.target.value)}
              />
            </label>
            <label className="span2">
              Cursor columns (optional)
              <textarea
                autoComplete="off"
                spellCheck={false}
                placeholder="main.sales.orders updated_at"
                value={form.cursorColumns}
                onChange={(e) => update("cursorColumns", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "sap_hana" && (
          <>
            <label>
              Host
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="…hanacloud.ondemand.com"
                value={form.host}
                onChange={(e) => update("host", e.target.value)}
              />
            </label>
            <label>
              Port
              <input
                type="number"
                min={1}
                max={65535}
                autoComplete="off"
                placeholder={SAP_HANA_PORT}
                value={form.port}
                onChange={(e) => update("port", e.target.value)}
              />
            </label>
            <label>
              Username
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="FOUNDRY"
                value={form.user}
                onChange={(e) => update("user", e.target.value)}
              />
            </label>
            <label>
              Password
              <input
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  editing ? "Leave blank to keep the stored password" : ""
                }
                {...keyFocus}
                value={form.password}
                onChange={(e) => update("password", e.target.value)}
              />
            </label>
            <label className="span2">
              Schemas (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="Every schema the user can read"
                value={form.schemas}
                onChange={(e) => update("schemas", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "clickhouse" && (
          <>
            <label className="span2">
              Host
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="abc123.eu-west-1.aws.clickhouse.cloud"
                value={form.host}
                onChange={(e) => update("host", e.target.value)}
              />
              <small className="muted">
                Its host name, or the HTTPS URL ClickHouse Cloud’s Connect
                shows.
              </small>
            </label>
            <label>
              Port
              <input
                type="number"
                min={1}
                max={65535}
                autoComplete="off"
                placeholder={form.tls === "disable" ? "8123" : "8443"}
                value={form.port}
                onChange={(e) => update("port", e.target.value)}
              />
            </label>
            <label>
              Username
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="foundry_reader"
                value={form.user}
                onChange={(e) => update("user", e.target.value)}
              />
            </label>
            <label className="span2">
              Password
              <input
                type="password"
                autoComplete="off"
                required={credentialRequired}
                placeholder={
                  editing ? "Leave blank to keep the stored password" : ""
                }
                {...keyFocus}
                value={form.password}
                onChange={(e) => update("password", e.target.value)}
              />
            </label>
            <label className="span2">
              Databases (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="Every database the user can read"
                value={form.databases}
                onChange={(e) => update("databases", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "mongodb" && (
          <>
            <label className="span2">
              Connection string
              <input
                required
                autoComplete="off"
                spellCheck={false}
                placeholder="mongodb+srv://foundry@cluster0.abcde.mongodb.net/"
                value={form.connectionString}
                onChange={(e) => update("connectionString", e.target.value)}
              />
            </label>
            <label>
              Password
              <input
                type="password"
                autoComplete="off"
                spellCheck={false}
                placeholder={
                  editing
                    ? "Leave blank to keep the stored password"
                    : "Or in the connection string"
                }
                {...keyFocus}
                value={form.password}
                onChange={(e) => update("password", e.target.value)}
              />
            </label>
            <label>
              Databases (optional)
              <input
                autoComplete="off"
                spellCheck={false}
                placeholder="Every database the user can read"
                value={form.databases}
                onChange={(e) => update("databases", e.target.value)}
              />
            </label>
          </>
        )}
        {form.kind === "s3" && (
          <S3Fields
            form={form}
            setup={setup}
            editing={editing}
            storedKey={storedKey}
            onChange={change}
          />
        )}
        {form.kind === "atlassian" && (
          <>
            <label className="span2">
              Site
              <input
                required
                inputMode="url"
                autoComplete="off"
                spellCheck={false}
                placeholder="https://acme.atlassian.net"
                value={form.site}
                onChange={(e) => update("site", e.target.value)}
              />
            </label>
            <label>
              Account email
              <input
                required
                type="email"
                autoComplete="off"
                spellCheck={false}
                placeholder="foundry@acme.com"
                value={form.email}
                onChange={(e) => update("email", e.target.value)}
              />
            </label>
            <label>
              API token
              <input
                {...keyFocus}
                type="password"
                autoComplete="off"
                spellCheck={false}
                required={credentialRequired}
                placeholder={
                  secretHint ? `Leave blank to keep ${secretHint}` : "ATATT…"
                }
                value={form.apiToken}
                onChange={(e) => update("apiToken", e.target.value)}
              />
            </label>
            <div className="span2 selection-row">
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={form.jira}
                  onChange={(e) => change({ jira: e.target.checked })}
                />
                <span>
                  Jira
                  <small>
                    Projects, issues with their custom fields, comments, links
                    and users.
                  </small>
                </span>
              </label>
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={form.confluence}
                  onChange={(e) => change({ confluence: e.target.checked })}
                />
                <span>
                  Confluence
                  <small>
                    Spaces and pages, each page also a document in a Pages set.
                  </small>
                </span>
              </label>
            </div>
            {!form.jira && !form.confluence && (
              <p role="alert" className="span2 small error-text">
                Turn on Jira, Confluence or both.
              </p>
            )}
            {form.jira && (
              <label className="span2">
                Jira projects (optional)
                <textarea
                  spellCheck={false}
                  placeholder={"ENG\nOPS"}
                  value={form.projects}
                  onChange={(e) => update("projects", e.target.value)}
                />
                <small className="muted">
                  One project key per line. Leave blank to read every project
                  the account can browse.
                </small>
              </label>
            )}
            {form.confluence && (
              <label className="span2">
                Confluence spaces (optional)
                <textarea
                  spellCheck={false}
                  placeholder={"DOCS\nENG"}
                  value={form.spaces}
                  onChange={(e) => update("spaces", e.target.value)}
                />
                <small className="muted">
                  One space key per line. Leave blank to read every space the
                  account can view.
                </small>
              </label>
            )}
          </>
        )}
        {isDatabase(form.kind) &&
          databaseFields(form.kind).map(({ key, label, placeholder }) => (
            <label key={key}>
              {label}
              <input
                type={
                  key === "password"
                    ? "password"
                    : key === "port"
                      ? "number"
                      : "text"
                }
                min={key === "port" ? 1 : undefined}
                max={key === "port" ? 65535 : undefined}
                autoComplete="off"
                spellCheck={false}
                required={
                  key === "password"
                    ? credentialRequired
                    : !["port", "schema"].includes(key)
                }
                placeholder={
                  key === "password" && editing
                    ? "Leave blank to keep the stored password"
                    : (service &&
                        providerPlaceholders(service, engine)[
                          key as "host" | "database" | "user"
                        ]) ||
                      placeholder
                }
                {...(key === "password" ? keyFocus : {})}
                value={value(key)}
                onChange={(e) => update(key, e.target.value)}
              />
            </label>
          ))}
        {!!hints.length && (
          <ul className="span2 small dc-warnings" aria-label="About this host">
            {hints.map((h) => (
              <li key={h}>{h}</li>
            ))}
          </ul>
        )}
        {editing && service && (
          <details className="span2 disclosure">
            <summary>
              How to connect {DATABASE_PROVIDERS[service].title}
            </summary>
            <ConnectionGuide form={form} provider={service} engine={engine} />
          </details>
        )}
        {(!editing ||
          database ||
          form.kind === "sap_hana" ||
          form.kind === "mongodb") && (
          <details className="span2 disclosure">
            <summary>Connection options</summary>
            <div className="form-grid">
              {!editing && (
                <label className="span2">
                  Connection name (optional)
                  <input
                    maxLength={120}
                    value={name}
                    placeholder={suggestedName(form, service)}
                    onChange={(e) => setName(e.target.value)}
                  />
                </label>
              )}
              {(form.kind === "postgres" ||
                form.kind === "mysql" ||
                form.kind === "sqlserver" ||
                form.kind === "clickhouse") && (
                <>
                  <label className="span2">
                    Encryption
                    <Select
                      label="Encryption"
                      value={form.tls}
                      onChange={(v) => update("tls", v)}
                      options={[
                        {
                          value: "verify",
                          label: "Require TLS with certificate verification",
                        },
                        {
                          value: "disable",
                          label: noTlsLabel(form.kind),
                        },
                      ]}
                    />
                  </label>
                  {form.tls === "verify" && (
                    <label className="span2">
                      CA certificate (optional)
                      <textarea
                        placeholder="-----BEGIN CERTIFICATE-----"
                        value={form.ca}
                        onChange={(e) => update("ca", e.target.value)}
                      />
                    </label>
                  )}
                  {form.kind === "clickhouse" && (
                    <>
                      <label className="span2">
                        Key columns (optional)
                        <textarea
                          autoComplete="off"
                          spellCheck={false}
                          placeholder="analytics.events event_id"
                          value={form.keyColumns}
                          onChange={(e) => update("keyColumns", e.target.value)}
                        />
                        <small className="muted">
                          One table and the columns that tell its rows apart per
                          line. ClickHouse keeps no key unique: a
                          ReplacingMergeTree or other merging table is read with{" "}
                          <code>FINAL</code> and keyed by its sorting key; name
                          one for any other table to follow its changes.
                        </small>
                      </label>
                      <label className="span2">
                        Cursor columns (optional)
                        <textarea
                          autoComplete="off"
                          spellCheck={false}
                          placeholder="analytics.events updated_at"
                          value={form.cursorColumns}
                          onChange={(e) =>
                            update("cursorColumns", e.target.value)
                          }
                        />
                        <small className="muted">
                          One keyed table and the <code>DateTime</code>,{" "}
                          <code>Date</code> or integer column its application
                          sets on every write per line: syncs read only the rows
                          changed since the last.
                        </small>
                      </label>
                    </>
                  )}
                  {form.kind !== "clickhouse" && (
                    <label className="span2">
                      Cursor columns (optional)
                      <textarea
                        autoComplete="off"
                        spellCheck={false}
                        placeholder={
                          form.kind === "sqlserver"
                            ? "orders rv"
                            : "orders updated_at"
                        }
                        value={form.cursorColumns}
                        onChange={(e) =>
                          update("cursorColumns", e.target.value)
                        }
                      />
                      <small className="muted">
                        {form.kind === "sqlserver" ? (
                          <>
                            One table and its <code>rowversion</code> column per
                            line: syncs read only the rows changed since the
                            last.
                          </>
                        ) : (
                          "One table and the indexed column its application sets on every write per line: syncs read only the rows changed since the last. Deleted rows go at the next full read."
                        )}
                      </small>
                    </label>
                  )}
                  {method && form.kind !== "clickhouse" && (
                    <div className="span2 selection-row">
                      <label className="checkbox">
                        <input
                          type="checkbox"
                          checked={form.cdc}
                          disabled={!cdcAllowed && !form.cdc}
                          onChange={(e) => change({ cdc: e.target.checked })}
                        />
                        <span>
                          Change data capture
                          <small>{CDC_HINT[method]}</small>
                        </span>
                      </label>
                    </div>
                  )}
                  {form.kind === "postgres" && form.cdc && (
                    <label className="span2">
                      Publication (optional)
                      <input
                        autoComplete="off"
                        spellCheck={false}
                        placeholder="helix_foundry"
                        value={form.publication}
                        onChange={(e) => update("publication", e.target.value)}
                      />
                    </label>
                  )}
                  {method && !cdcAllowed && plan.isSuccess && (
                    <ProGate
                      compact
                      tier="max"
                      className="span2"
                      feature="Change data capture"
                      title="Change data capture needs Foundry Max"
                    />
                  )}
                </>
              )}
              {form.kind === "oracle" && (
                <>
                  <label className="span2">
                    Encryption
                    <Select
                      label="Encryption"
                      value={form.tls}
                      onChange={(v) => update("tls", v)}
                      options={[
                        {
                          value: "verify",
                          label: "TCPS (TLS) with certificate verification",
                        },
                        { value: "disable", label: noTlsLabel("oracle") },
                      ]}
                    />
                  </label>
                  {form.tls === "verify" && (
                    <>
                      <label className="span2">
                        CA certificate (optional)
                        <textarea
                          placeholder="-----BEGIN CERTIFICATE-----"
                          value={form.ca}
                          onChange={(e) => update("ca", e.target.value)}
                        />
                      </label>
                      <label className="span2">
                        Server certificate DN (optional)
                        <input
                          autoComplete="off"
                          spellCheck={false}
                          placeholder="CN=db.example.com,O=Acme,C=US"
                          value={form.serverCertDn}
                          onChange={(e) =>
                            update("serverCertDn", e.target.value)
                          }
                        />
                        <small className="muted">
                          Checked in place of the host name, for a certificate
                          that names no host, as <code>orapki</code> makes them.
                        </small>
                      </label>
                    </>
                  )}
                  <label className="span2">
                    Cursor columns (optional)
                    <textarea
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="SALES.ORDERS UPDATED_AT"
                      value={form.cursorColumns}
                      onChange={(e) => update("cursorColumns", e.target.value)}
                    />
                    <small className="muted">
                      One <code>SCHEMA.TABLE</code> and its <code>DATE</code>,{" "}
                      <code>TIMESTAMP</code> or <code>NUMBER</code> column per
                      line, set on every write: syncs read only the rows changed
                      since the last.
                    </small>
                  </label>
                </>
              )}
              {form.kind === "sap_hana" && (
                <>
                  <label className="span2">
                    Encryption
                    <Select
                      label="Encryption"
                      value={form.tls}
                      onChange={(v) => update("tls", v)}
                      options={[
                        {
                          value: "verify",
                          label: "Require TLS with certificate verification",
                        },
                        // SAP HANA Cloud takes TLS only.
                        isHanaCloudHost(form.host)
                          ? {
                              value: "disable",
                              label: "No TLS",
                              hint: "SAP HANA Cloud takes TLS only",
                              disabled: true,
                            }
                          : { value: "disable", label: "No TLS" },
                      ]}
                    />
                  </label>
                  {form.tls === "verify" && (
                    <label className="span2">
                      CA certificate (optional)
                      <textarea
                        placeholder="-----BEGIN CERTIFICATE-----"
                        value={form.ca}
                        onChange={(e) => update("ca", e.target.value)}
                      />
                    </label>
                  )}
                  <label className="span2">
                    Cursor columns (optional)
                    <textarea
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="SALES.ORDERS UPDATED_AT"
                      value={form.cursorColumns}
                      onChange={(e) => update("cursorColumns", e.target.value)}
                    />
                    <small className="muted">
                      One <code>SCHEMA.TABLE</code> and its timestamp, date,
                      integer or <code>DECIMAL</code> column (an ABAP time
                      stamp), or <code>NVARCHAR(8)</code> date, per line, set on
                      every write: syncs read only the rows changed since the
                      last.
                    </small>
                  </label>
                </>
              )}
              {form.kind === "mongodb" && (
                <>
                  <label className="span2">
                    CA certificate (optional)
                    <textarea
                      placeholder="-----BEGIN CERTIFICATE-----"
                      value={form.ca}
                      onChange={(e) => update("ca", e.target.value)}
                    />
                    <small className="muted">
                      For a server whose certificate isn’t signed by a public
                      authority; the connection string needs{" "}
                      <code>tls=true</code>.
                    </small>
                  </label>
                  <label className="span2">
                    Cursor fields (optional)
                    <textarea
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="shop.orders updatedAt"
                      value={form.cursorFields}
                      onChange={(e) => update("cursorFields", e.target.value)}
                    />
                    <small className="muted">
                      One collection and the date or number field its
                      application sets on every write, per line: where change
                      streams don’t follow it, syncs read only what changed.
                    </small>
                  </label>
                  <label>
                    Sample size
                    <input
                      type="number"
                      min={100}
                      max={10000}
                      placeholder="1000"
                      value={form.sampleSize}
                      onChange={(e) => update("sampleSize", e.target.value)}
                    />
                    <small className="muted">
                      Documents per collection its columns are read from.
                    </small>
                  </label>
                </>
              )}
            </div>
          </details>
        )}
        {pickSynced && (
          <fieldset className="span2 plain-fieldset">
            <legend>Choose tables to sync</legend>
            <div className="table-selection">
              {syncedNames.map((t) => (
                <div className="selection-row" key={t}>
                  <label className="checkbox">
                    <input
                      type="checkbox"
                      checked={syncedChosen.has(t)}
                      onChange={(e) => {
                        setSyncedChosen((s) => {
                          const next = new Set(s);
                          if (e.target.checked) next.add(t);
                          else next.delete(t);
                          return next;
                        });
                        setDirty(true);
                      }}
                    />
                    <span>{t}</span>
                  </label>
                </div>
              ))}
            </div>
            <p className="muted small">
              {storedTables.length
                ? "The tables it syncs now. Only the person who connected it can add tables."
                : "The tables its last sync read. Choosing some stops the rest syncing; only the person who connected it can sync every table again."}
            </p>
          </fieldset>
        )}
        {rowsProblem && (
          <p className="span2 small error-text" role="alert">
            {rowsProblem}
          </p>
        )}
        {editing && choice && !discovered && !pickSynced && !fixed && (
          <p className="span2 muted small">
            {storedTables.length
              ? `Syncs ${storedTables.join(", ")}.`
              : "Syncs every table."}
            {/* Signed in, its tables are chosen once a sync has read them. */}
            {account
              ? " Its tables can be chosen once a sync has read them."
              : " To change which tables sync, "}
            {account
              ? null
              : form.kind === "s3" && form.access === "role"
                ? untestable
                  ? "use an access key and test the connection."
                  : "test the connection."
                : form.kind === "redshift" && form.access === "role"
                  ? untestable
                    ? "use a database user and test the connection."
                    : "test the connection."
                  : form.kind === "mongodb"
                    ? "enter the password, or leave it blank for a server without sign-in, and test the connection."
                    : `enter ${credentialName(form)} and test the connection.`}
          </p>
        )}
        {signingIn && (
          <SyncChoice automatic={automatic} onChange={setAutomatic} />
        )}
        {signingIn && (
          <div className="span2 dc-sign-in">
            <Button
              variant="primary"
              pending={start.pending}
              onClick={connectWithProvider}
            >
              {`Connect with ${providerName(form.kind)}`}
            </Button>
            <button
              type="button"
              className="text-button"
              onClick={() => setUseKey(true)}
            >
              {keyInstead(signInKind!)}
            </button>
          </div>
        )}
        {!editing && !SELF_HOSTED && signIn && useKey && (
          <div className="span2">
            <button
              type="button"
              className="text-button"
              onClick={() => {
                setUseKey(false);
                // PostHog signs in to US Cloud only.
                if (keyOnly) change({ region: "us" } as Partial<Form>);
              }}
            >
              Connect with {providerName(form.kind)} instead
            </button>
          </div>
        )}
        {widened && (
          <p id="dc-widen" className="span2 small error-text" role="alert">
            {widenRefusal(connector!)}
          </p>
        )}
        {testable && (
          <div className="span2">
            <button
              className={discovered ? "button" : "button primary"}
              // The WFE says what a test lacks, not the browser.
              type={discovered ? "button" : "submit"}
              formNoValidate
              data-action="test"
              disabled={!!pending || testing === "none"}
              onClick={discovered ? () => void test() : undefined}
            >
              {pending === "test" ? "Testing connection…" : "Test connection"}
            </button>
            {retest && !discovered && pending !== "test" && (
              <p className="muted small" role="status">
                The settings changed since the last test. Test the connection
                again to connect.
              </p>
            )}
          </div>
        )}
        {(discovered || fixed) && choice && (
          <fieldset className="span2 plain-fieldset">
            <legend>Choose tables to sync</legend>
            {form.kind === "s3" && form.region && (
              <p className="muted small">The bucket is in {form.region}.</p>
            )}
            {names.length > 1 && (
              <div className="selection-actions">
                <button
                  type="button"
                  className="text-button"
                  disabled={chosen.size === names.length}
                  onClick={() => {
                    setChosen(new Set(names));
                    setDirty(true);
                  }}
                >
                  Select all
                </button>
                <button
                  type="button"
                  className="text-button"
                  disabled={chosen.size === 0}
                  onClick={() => {
                    setChosen(new Set());
                    setDirty(true);
                  }}
                >
                  Clear
                </button>
              </div>
            )}
            <div className="table-selection">
              {tables.map((t) => {
                // A database's own estimate, a hint: the sync's row limit
                // is what holds.
                const rows = discovered && tableRows(t, discovered.maxRows);
                return (
                  <div
                    className={
                      "selection-row" + (t.format ? " dc-file-row" : "")
                    }
                    key={t.name}
                    role={t.format ? "group" : undefined}
                    aria-label={t.format ? t.name : undefined}
                  >
                    <label className="checkbox">
                      <input
                        type="checkbox"
                        checked={chosen.has(t.name)}
                        onChange={(e) => {
                          setChosen((s) => {
                            const next = new Set(s);
                            if (e.target.checked) next.add(t.name);
                            else next.delete(t.name);
                            return next;
                          });
                          setDirty(true);
                        }}
                      />
                      <span>
                        {t.name}
                        {t.format && (
                          <Tag className="dc-format">
                            {t.format.toUpperCase()}
                          </Tag>
                        )}
                        {/* Fixed tables are offered before a test finds
                            their keys. */}
                        {discovered && (
                          <small>
                            {t.format ? fileSummary(t) : keySummary(t)}
                            {rows && !rows.over && ` · ${rows.text}`}
                            {related.has(t.name) &&
                              " · Related to your selection"}
                          </small>
                        )}
                        {t.problem && (
                          <small className="dc-problem">
                            {t.problem}. The sync will fail until this is fixed.
                          </small>
                        )}
                        {rows?.over && (
                          <small className="dc-problem">
                            {rows.text}. A sync that includes it fails.
                          </small>
                        )}
                      </span>
                    </label>
                    {/* A file's table, or a collection's sampled columns. */}
                    {(t.format || !!t.preview?.length) && (
                      <FileTableDetails table={t} />
                    )}
                  </div>
                );
              })}
            </div>
            {maxBytes > 0 && (
              <p
                className={"small " + (overLimit ? "error-text" : "muted")}
                role="status"
              >
                Selected {formatBytes(String(chosenBytes))} of{" "}
                {formatBytes(String(maxBytes))}
                {overLimit &&
                  ". Choose fewer tables or a narrower folder to connect"}
                .
              </p>
            )}
            <p className="muted small">
              {fixed
                ? `Only selected tables are tested and synced: Helix asks ${label} for no other list. Selecting every table also syncs tables added later.`
                : names.length
                  ? "Only selected tables are synced. Selecting every table also syncs tables added later."
                  : form.kind === "mongodb"
                    ? "No collections found. Check the databases and the user’s read role."
                    : "No tables found. Check the schema and the user’s read permissions."}
            </p>
            {!!unavailable.length && cantRead}
          </fieldset>
        )}
        {excludable && (discovered || leftOutChoices.length > 0) && (
          <fieldset className="span2 plain-fieldset">
            <legend>{label} tables to sync</legend>
            <div className="table-selection">
              {leftOutChoices.map((name) => {
                const t = tables.find((t) => t.name === name),
                  held = connector?.tables?.find((t) => t.name === name),
                  // What the source counts, where it does (Triple Whale's).
                  rows = discovered && t && tableRows(t, discovered.maxRows);
                return (
                  <div
                    className={
                      "selection-row" +
                      (t?.preview?.length ? " dc-file-row" : "")
                    }
                    key={name}
                  >
                    <label className="checkbox">
                      <input
                        type="checkbox"
                        checked={!leftOut.has(name)}
                        onChange={(e) => toggleLeftOut(name, e.target.checked)}
                      />
                      <span>
                        {name}
                        <small>
                          {t
                            ? keySummary(t)
                            : held
                              ? `${Number(held.rowCount || 0).toLocaleString()} rows stored`
                              : "Left out"}
                          {rows && !rows.over && ` · ${rows.text}`}
                        </small>
                        {rows?.over && !leftOut.has(name) && (
                          <small className="dc-problem">
                            {rows.text}. A sync that includes it fails.
                          </small>
                        )}
                      </span>
                    </label>
                    {!!t?.preview?.length && <FileTableDetails table={t} />}
                  </div>
                );
              })}
            </div>
            <p
              className={"small " + (leftOutProblem ? "error-text" : "muted")}
              role={leftOutProblem ? "alert" : undefined}
            >
              {leftOutProblem ||
                "Untick a table to leave it out: Helix never reads or stores it. The next sync removes what it holds, with any documents written from it, and ontologies that refresh automatically drop its records then, and other ontologies at their next load, unless a version maps the table: its loads then fail, naming it, and the current load serves on until the version is revised, or the table is ticked and synced again. Only whole tables can be left out, not columns."}
              {!discovered &&
                !leftOutProblem &&
                " Test the connection to see tables added since."}
              {!!unavailable.length &&
                !reasons &&
                ` This key cannot read: ${unavailable.join(", ")}.`}
            </p>
            {!leftOutProblem && leftOutMapped.length > 0 && (
              <p className="small error-text" role="status">
                {`${mapsTablesText(leftOutMapped)}: ${leftOutMapped.length === 1 ? "its" : "their"} loads and automatic refreshes fail, naming the tables, until ${leftOutMapped.length === 1 ? "the version is" : "the versions are"} revised to stop mapping them, or they are ticked and synced again.`}
              </p>
            )}
            {reasons && cantRead}
          </fieldset>
        )}
        {syncsAgain && (
          <p className="span2 small error-text" role="alert">
            {leftOutRefusal(connector!)}
          </p>
        )}
        {discovered && !choice && !excludable && (
          <fieldset className="span2 plain-fieldset">
            <legend>{label} objects this key can read</legend>
            <div className="table-selection" role="list">
              {tables.map((t) => (
                <div
                  className={
                    "selection-row" + (t.preview?.length ? " dc-file-row" : "")
                  }
                  key={t.name}
                  role="listitem"
                >
                  <span className="checkbox">
                    <span>
                      {t.name}
                      <small>{keySummary(t)}</small>
                    </span>
                  </span>
                  {/* A source with tables of its own making, such as a
                      Notion database, shows their columns and first rows. */}
                  {!!t.preview?.length && <FileTableDetails table={t} />}
                </div>
              ))}
            </div>
            <p className="muted small">
              Every object listed is synced.
              {!!unavailable.length &&
                !reasons &&
                ` This key cannot read: ${unavailable.join(", ")}.`}
            </p>
            {reasons && cantRead}
          </fieldset>
        )}
        {!!discovered?.warnings?.length && (
          <ul className="span2 small dc-warnings" aria-label="Warnings">
            {discovered.warnings.map((w) => (
              <li key={w}>{sentence(w)}</li>
            ))}
          </ul>
        )}
        {!editing && !slackApp && discovered && (
          <SyncChoice automatic={automatic} onChange={setAutomatic} />
        )}
        {(editing || discovered || (slackApp && step?.kind === "ready")) && (
          <button className="button primary" disabled={!!pending || !canSubmit}>
            {pending === "save"
              ? "Saving connection…"
              : editing
                ? "Save changes"
                : slackApp || !automatic
                  ? "Connect"
                  : choice
                    ? `Connect and sync ${
                        selection === "none"
                          ? "tables"
                          : selection.length
                            ? `${selection.length} ${selection.length === 1 ? "table" : "tables"}`
                            : "every table"
                      }`
                    : "Connect and sync"}
          </button>
        )}
      </form>
      {start.error && (
        <p role="alert" className="error-box">
          {errorText(start.error)}
        </p>
      )}
      {/* The plan can change under an open form: the WFE's Pro refusal
          becomes the gate, with its way to upgrade. */}
      {error &&
        (isProRequired(error) ? (
          // Change data capture is refused below Max, the kind below Pro.
          /change data capture/i.test(error.message) ? (
            <ProGate
              tier="max"
              feature="Change data capture"
              title="Change data capture needs Foundry Max"
              pitch="Max follows PostgreSQL’s and MySQL’s logs, so syncs read only the rows that changed. Or turn change data capture off under Connection options."
            />
          ) : (
            <ProGate feature={`${label} connections`} />
          )
        ) : (
          <p role="alert" className="error-box">
            {errorText(error)}
            {(isDatabase(kind) ||
              kind === "oracle" ||
              kind === "sap_hana" ||
              kind === "clickhouse") &&
              tlsHint(error.message, kind) && (
                <>
                  <br />
                  {tlsHint(error.message, kind)}
                </>
              )}
          </p>
        ))}
    </div>
  );
}
