import type { ReactNode } from "react";
import { Download } from "lucide-react";
import { LOCAL, SELF_HOSTED, TEAM } from "../../../shared/deployment";
import { CopyButton, Button } from "../../kit";
import {
  DATABASE_DEFAULTS,
  atlassianSite,
  providerPlaceholders,
  githubRepos,
  keyProject,
  noTlsLabel,
  rdsBundleUrl,
  redshiftEndpoint,
  type ConnectionForm,
  type CredentialKind,
  type DatabaseProvider,
} from "./model";
import type { SignInKind } from "./sign-ins";
import {
  TEAMS_APP_NAME,
  TEAMS_PACKAGE_FILE,
  TEAMS_RSC,
  isClientId,
  teamsPackage,
} from "./teams-package";

// How to make a read-only credential for each kind, shown above its form
// (S3's policies to paste sit with its role and key fields). Every step that
// sends someone to a vendor's page links that page, filled in from the form
// where its address takes the customer's own site, project or ID, and opens
// it in a new tab. With change data capture on, PostgreSQL's and MySQL's
// guides add what their log needs.

/** A link to a vendor's page, in a new tab that can't reach this one. */
export const External = ({
  href,
  children,
}: {
  href: string;
  children: ReactNode;
}) => (
  <a href={href} target="_blank" rel="noopener noreferrer">
    {children}
  </a>
);

// The addresses connector tests and syncs reach a database from: the stamp's
// NAT egress IPs, comma-separated, set per Vercel environment.
const EGRESS_IPS = (process.env.NEXT_PUBLIC_HELIX_EGRESS_IPS || "")
  .split(",")
  .map((ip) => ip.trim())
  .filter(Boolean);

/** The guide to a REST connector's definition, in the public repository. */
const REST_DOCS =
  "https://github.com/helixdb/helix-foundry/blob/main/docs/rest-connector.md";
/** Every part but the origin is as a real one: a root, its paging, a child. */
const REST_EXAMPLE = `{
  "url": "https://api.example.com",
  "auth": "bearer",
  "root": {
    "name": "tickets",
    "path": "/v1/tickets",
    "rows": "data",
    "key": ["id"],
    "cursor_path": "next",
    "cursor_param": "cursor"
  },
  "child": {
    "name": "messages",
    "path": "/v1/tickets/{id}/messages",
    "rows": "data",
    "key": ["id"]
  }
}`;

/** The scopes the eBay connector reads with (ebay.go's), after their prefix. */
const EBAY_SCOPES = [
  "commerce.identity.readonly",
  "sell.fulfillment.readonly",
  "sell.payment.dispute",
  "sell.finances",
  "commerce.feedback.readonly",
  "sell.return.read",
  "sell.cancellation.read",
  "sell.inquiry.read",
];

// A guide's commands to run, with a Copy button in their corner: copying
// them whole is what each step asks for.
function Code({
  children,
  what = "the commands",
}: {
  children: string;
  what?: string;
}) {
  return (
    <div className="dc-code">
      <pre>{children}</pre>
      <CopyButton
        size="sm"
        variant="ghost"
        className="dc-code-copy"
        text={children}
        what={what}
      >
        Copy
      </CopyButton>
    </div>
  );
}

// Helix's outbound addresses (as /32s with `cidr`), ending a sentence with
// `end` and a Copy button; where the stamp names none, words for them. A
// local build reaches a hosted database from this computer's own public
// address.
function HelixAddresses({
  cidr = false,
  end = ".",
}: {
  cidr?: boolean;
  end?: string;
}) {
  if (LOCAL) return <>this computer’s public IP address{end}</>;
  if (TEAM)
    return (
      <>
        this Foundry’s outbound IP addresses (its network’s NAT addresses: ask
        whoever installed it){end}
      </>
    );
  if (!EGRESS_IPS.length) return <>Helix’s outbound address{end}</>;
  const shown = EGRESS_IPS.map((ip) => (cidr ? `${ip}/32` : ip));
  return (
    <>
      {shown.map((ip, i) => (
        <span key={ip}>
          {i > 0 && ", "}
          <code>{ip}</code>
        </span>
      ))}
      {end}{" "}
      <CopyButton
        size="sm"
        variant="ghost"
        className="dc-inline-copy"
        text={shown.join(", ")}
        what="Helix’s addresses"
      >
        Copy
      </CopyButton>
    </>
  );
}

function DatabaseReach() {
  if (LOCAL)
    return (
      <p>
        Foundry connects from inside Docker, so a database on this computer is{" "}
        <code>host.docker.internal</code>, not <code>localhost</code>, and must
        accept connections from Docker’s network. If it has no TLS, choose No
        TLS under Connection options.
      </p>
    );
  if (TEAM)
    return (
      <p>
        Foundry connects from its own network in your cloud: a database in that
        network, or one peered with it, is reached at its private address;
        anywhere else, it must accept connections from <HelixAddresses /> If it
        has no TLS, choose No TLS under Connection options.
      </p>
    );
  const intro =
    "Helix connects over TLS from its own network, so the database must accept connections from the internet.";
  if (!EGRESS_IPS.length)
    return (
      <p>
        {intro} If it only accepts known addresses, allow Helix’s outbound
        address.
      </p>
    );
  return (
    <p>
      {intro} If it only accepts known addresses, allow{" "}
      {EGRESS_IPS.length === 1 ? "this address" : "these addresses"}:{" "}
      <HelixAddresses />
    </p>
  );
}

// The Slack token's steps: the customer's own app, made in Slack.
const SlackTokenGuide = () => (
  <ol>
    <li>
      <External href={SLACK_MANIFEST_URL}>Create the app in Slack</External>{" "}
      from Foundry’s manifest: pick your workspace, check it and click{" "}
      <strong>Create</strong>. It is named “Helix Foundry”, with the Bot Token
      Scopes <code>channels:read</code> and <code>channels:history</code> for
      public channels, <code>groups:read</code> and <code>groups:history</code>{" "}
      for private ones, and <code>users:read</code> and{" "}
      <code>users:read.email</code> to name people. (To make it by hand, in{" "}
      <External href="https://api.slack.com/apps">your apps in Slack</External>{" "}
      click <strong>Create New App</strong> › <strong>From scratch</strong> and
      add those scopes under <strong>OAuth &amp; Permissions</strong>.)
    </li>
    <li>
      In the app’s <strong>Install App</strong>, click{" "}
      <strong>Install to Workspace</strong>, copy the{" "}
      <strong>Bot User OAuth Token</strong> (<code>xoxb-…</code>) and paste it
      below.
    </li>
    <li>
      Invite the app to each channel to sync, public or private, with{" "}
      <code>/invite @Helix Foundry</code>. The messages of a kind of channel
      whose history scope the app lacks are not read. Direct messages are never
      read, nor are the answers of Helix’s own Slack app.
    </li>
  </ol>
);

// The restricted key's Read permissions the Stripe connector reads with:
// each object's name in the key's form and the permission Stripe's API
// reference names for it.
const STRIPE_READS = [
  ["Customers", "customer_read"],
  ["Products", "product_read"],
  ["Prices", "plan_read"],
  ["Coupons", "coupon_read"],
  ["Promotion codes", "promotion_code_read"],
  ["Subscriptions", "subscription_read"],
  ["Invoices", "invoice_read"],
  ["Charges", "charge_read"],
  ["Payment Intents", "payment_intent_read"],
  ["Disputes", "dispute_read"],
  ["Payouts", "payout_read"],
  ["Balance", "balance_read"],
  ["Events", "event_read"],
] as const;

// GitHub's fine-grained token form, filled in: its name, the longest
// expiry, the resource owner (the first repository's, once one is named)
// and read access to issues and pull requests.
const githubTokenUrl = (repos: string) => {
  const owner = githubRepos(repos)[0]?.split("/")[0] || "";
  return `https://github.com/settings/personal-access-tokens/new?${new URLSearchParams(
    {
      name: "Helix Foundry",
      description: "Read-only access for Helix Foundry",
      ...(owner && { target_name: owner }),
      expires_in: "366",
      issues: "read",
      pull_requests: "read",
    },
  )}`;
};

// The Slack app the token guide makes: Slack's create-from-manifest link,
// with the bot user and the bot scopes the connector reads with.
const SLACK_MANIFEST_URL = `https://api.slack.com/apps?new_app=1&manifest_json=${encodeURIComponent(
  JSON.stringify({
    display_information: { name: "Helix Foundry" },
    features: {
      bot_user: { display_name: "Helix Foundry", always_online: false },
    },
    oauth_config: {
      scopes: {
        bot: [
          "channels:read",
          "channels:history",
          "groups:read",
          "groups:history",
          "users:read",
          "users:read.email",
        ],
      },
    },
    settings: { token_rotation_enabled: false },
  }),
)}`;

// The client ID a pasted service account key names, which domain-wide
// delegation takes; "" until the key is one.
const googleClientId = (form: ConnectionForm) => {
  if (form.kind !== "google") return "";
  try {
    const key: unknown = JSON.parse(form.serviceAccountKey);
    const id =
      key && typeof key === "object" && "client_id" in key
        ? key.client_id
        : undefined;
    return typeof id === "string" && /^\d+$/.test(id) ? id : "";
  } catch {
    return "";
  }
};

// Whether a Microsoft 365 form names its sites, which Sites.Selected then
// reads in place of every site.
const m365Selected = (form: ConnectionForm) =>
  form.kind === "microsoft365" && form.sites.trim() !== "";

// The Graph application permissions a Microsoft 365 form needs: every site
// or only those granted, Files.Read.All only for OneDrive (site libraries
// read under the sites' permission), and Teams' list of teams.
const m365Permissions = (form: ConnectionForm) =>
  form.kind !== "microsoft365"
    ? []
    : [
        m365Selected(form) ? "Sites.Selected" : "Sites.Read.All",
        ...(form.oneDrive ? ["Files.Read.All"] : []),
        "User.Read.All",
        "GroupMember.Read.All",
        ...(form.teams ? ["Team.ReadBasic.All"] : []),
      ];

// The body of Graph's Create permission on a site, granting this app read.
const m365SiteGrant = (form: ConnectionForm) =>
  JSON.stringify(
    {
      roles: ["read"],
      grantedToIdentities: [
        {
          application: {
            id:
              form.kind === "microsoft365" && isClientId(form.clientId)
                ? form.clientId.trim()
                : "<Application (client) ID>",
            displayName: "Helix Foundry",
          },
        },
      ],
    },
    null,
    2,
  );

// The workspace IDs a Power BI form names, by ID or address, in the order
// typed and once each.
const powerbiWorkspaceIds = (form: ConnectionForm) =>
  form.kind === "powerbi"
    ? [
        ...new Set(
          (
            form.workspaces.match(
              /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi,
            ) || []
          ).map((id) => id.toLowerCase()),
        ),
      ]
    : [];

const guides: Record<CredentialKind, (form: ConnectionForm) => ReactNode> = {
  stripe: () => (
    <ol>
      <li>
        Open{" "}
        <External href="https://dashboard.stripe.com/apikeys">
          API keys in Stripe
        </External>{" "}
        and click <strong>Create restricted key</strong>. Use a sandbox or test
        mode first if you want to try Foundry without live data.
      </li>
      <li>
        Name it “Helix Foundry”, then set <strong>Read</strong> for each object
        Foundry reads:{" "}
        {STRIPE_READS.map(([label, id], i) => (
          <span key={id}>
            {i ? (i === STRIPE_READS.length - 1 ? " and " : ", ") : ""}
            {label} (<code>{id}</code>)
          </span>
        ))}
        . Charges also covers refunds, and Balance its transactions. Leave
        everything else as <strong>None</strong>. Without Events, every sync
        reads every object in full; an object left out isn’t read.
      </li>
      <li>
        Click <strong>Create key</strong>, copy the <code>rk_…</code> value, and
        paste it below. Stripe shows it only once.
      </li>
    </ol>
  ),
  workos: () => (
    <ol>
      <li>
        Open{" "}
        <External href="https://dashboard.workos.com/api-keys">
          API Keys in WorkOS
        </External>{" "}
        and switch to the environment you want to import (Staging or
        Production).
      </li>
      <li>
        Copy the secret key (<code>sk_…</code>). Production keys are shown only
        when created, so create a new one if you no longer have it.
      </li>
      <li>
        Paste it below. WorkOS keys can make changes, but Foundry only reads.
      </li>
    </ol>
  ),
  posthog: (form) => {
    const p = form.kind === "posthog" ? form : undefined,
      host =
        p?.region === "custom"
          ? /^https:\/\/[^/]+/.exec(p.host)?.[0] || null
          : `https://${p?.region === "eu" ? "eu" : "us"}.posthog.com`;
    return (
      <ol>
        <li>
          In PostHog, open{" "}
          {host ? (
            <External href={`${host}/settings/user-api-keys`}>
              Settings → Personal API keys
            </External>
          ) : (
            "Settings → Personal API keys"
          )}{" "}
          and click <strong>Create personal API key</strong>.
        </li>
        <li>
          Give it the <strong>Query</strong>, <strong>Project</strong> and{" "}
          <strong>Group</strong> read scopes only (<code>query:read</code>,{" "}
          <code>project:read</code>, <code>group:read</code>), limited to the
          project you want to import. Without Group, groups are read but their
          types show as <code>group_0</code>, <code>group_1</code>….
        </li>
        <li>
          Copy the <code>phx_…</code> key and paste it below. If the key can see
          several projects, copy the project ID from{" "}
          {host ? (
            <External href={`${host}/settings/project`}>
              project settings
            </External>
          ) : (
            "project settings"
          )}
          .
        </li>
      </ol>
    );
  },
  github: (form) => (
    <ol>
      <li>
        Open{" "}
        <External
          href={githubTokenUrl(form.kind === "github" ? form.repos : "")}
        >
          a new fine-grained token in GitHub
        </External>
        , filled in with its name, read access to issues and pull requests, and
        the longest expiry, 366 days (GitHub’s default is 30, and syncs stop
        when it expires; your organization may allow less). For an
        organization’s repositories, choose the organization as the resource
        owner; an owner may need to{" "}
        <External href="https://docs.github.com/en/organizations/managing-programmatic-access-to-your-organization/managing-requests-for-personal-access-tokens-in-your-organization">
          approve the token
        </External>
        .
      </li>
      <li>
        Choose the repositories to import, and check that{" "}
        <strong>Issues</strong> and <strong>Pull requests</strong> are{" "}
        <strong>Read-only</strong>. Leave everything else as it is.
      </li>
      <li>
        Click <strong>Generate token</strong>, copy the{" "}
        <code>github_pat_…</code> value, and paste it below. A classic token (
        <code>ghp_…</code>) with the <code>repo</code> scope works too, but{" "}
        <code>repo</code> can also write to every private repository you can;
        for an organization with SAML single sign-on, click{" "}
        <strong>Configure SSO</strong> › <strong>Authorize</strong> next to it (
        <External href="https://docs.github.com/en/enterprise-cloud@latest/authentication/authenticating-with-single-sign-on/authorizing-a-personal-access-token-for-use-with-single-sign-on">
          GitHub’s guide
        </External>
        ). A fine-grained token needs no such step.
      </li>
      <li>
        Foundry syncs issues, pull requests, comments, reviews, labels,
        milestones and people, not code.
      </li>
    </ol>
  ),
  linear: () => (
    <ol>
      <li>
        Open{" "}
        <External href="https://linear.app/settings/account/security">
          Security &amp; access in Linear
        </External>{" "}
        and create a personal API key named “Helix Foundry” with{" "}
        <strong>Read</strong> access and <strong>All teams</strong> (or only the
        teams to sync: Foundry then reads only those). No option to create one?
        An admin allows <strong>Member API keys</strong> under Settings ›
        Administration › API (
        <External href="https://linear.app/docs/api-and-webhooks">
          Linear’s guide
        </External>
        ).
      </li>
      <li>
        Copy the <code>lin_api_…</code> key and paste it below. It reads the
        teams the key may read that you can see in Linear.
      </li>
    </ol>
  ),
  calcom: () => (
    <ol>
      <li>
        Open{" "}
        <External href="https://app.cal.com/settings/developer/api-keys">
          Settings → Developer → API keys in Cal.com
        </External>{" "}
        and create a key named “Helix Foundry”. Turn on{" "}
        <strong>Never expires</strong>, or choose a long expiry: syncs stop when
        the key expires.
      </li>
      <li>
        Copy the <code>cal_live_…</code> key and paste it below. Cal.com shows
        it only once.
      </li>
      <li>
        Cal.com keys can make changes, but Foundry only reads: bookings and
        their attendees, event types, schedules, and teams on a Teams plan. Only
        a team admin’s key reads the team’s other members.
      </li>
    </ol>
  ),
  databuddy: () => (
    <ol>
      <li>
        Open{" "}
        <External href="https://app.databuddy.cc/organizations/settings#api-keys">
          Organization settings → API keys in Databuddy
        </External>
        , click <strong>Add API key</strong>, name it “Helix Foundry”, choose
        the <strong>Analytics</strong> preset (<code>read:data</code>), and pick
        every website or only the ones to sync.
      </li>
      <li>
        Copy the <code>dbdy_…</code> key and paste it below. Databuddy shows it
        only once.
      </li>
      <li>
        Foundry only reads: each website’s daily metrics, pages, referrers,
        custom events, sessions and visitors over the days of history you
        choose. Name website ids to sync only those; blank syncs every website
        the key reads.
      </li>
    </ol>
  ),
  meta_ads: () => (
    <ol>
      <li>
        Your business portfolio needs an app of type Business that it owns, with
        the <strong>Marketing API</strong> product added (
        <External href="https://developers.facebook.com/docs/marketing-api/system-users/overview">
          Meta’s guide
        </External>
        ).
      </li>
      <li>
        In{" "}
        <External href="https://business.facebook.com/settings/system-users">
          Business settings
        </External>
        , open <strong>Users › System users</strong>, click <strong>Add</strong>
        , name it “Helix Foundry” and give it the <strong>Employee</strong>{" "}
        role.
      </li>
      <li>
        Click <strong>Assign assets</strong>, choose{" "}
        <strong>Ad accounts</strong>, pick the accounts to sync and give each{" "}
        <strong>View performance</strong> (Full control works too).
      </li>
      <li>
        Click <strong>Generate new token</strong>, pick your app, set the expiry
        to <strong>Never</strong>, and give it only <code>ads_read</code>. Copy
        the token and paste it below: Meta shows it only once.
      </li>
      <li>
        Foundry only reads: each ad account, its campaigns, ad sets, ads and
        creatives, its images, videos, pixels, labels, Pages and Instagram
        accounts, and each ad’s daily results (spend, impressions, clicks,
        reach, purchases and video watch depth, also by age and gender, country
        and placement, and every action by type), archived and deleted ads
        included, as Ads Manager shows them under each ad set’s attribution
        setting. Every sync reads the last 30 days again, since Meta revises
        them for 28 days. Meta serves only the last 37 months, 13 by hour of
        day; Foundry keeps the days it has read after that. Remove the system
        user, or its token, to revoke Foundry’s access.
      </li>
      <li>
        For catalog ads (Advantage+ catalog ads), tick{" "}
        <strong>Catalog product insights</strong> to also sync each ad’s daily
        results by product ID, with its attribution setting and each attribution
        window, for this month and the one before (or up to 37 months), read
        again once a day. If Meta returns its most products for one ad on a day,
        that table keeps what it held rather than store an incomplete day, and
        the other tables still sync. To map product IDs to your catalog’s items,
        assign the system user the catalog under{" "}
        <strong>Data sources › Catalogs</strong>, generate its token with{" "}
        <code>catalog_management</code> too, and enter the catalog’s ID below.
      </li>
      <li>
        If Meta bills your business by monthly invoice, tick{" "}
        <strong>Monthly invoices</strong> to sync invoices and credit memos from
        the configured history start. The token must have access to billing data
        for the business. Foundry skips documents that also bill unselected ad
        accounts, because Meta does not split the total by account. Card
        receipts and PDFs are not included.
      </li>
      <li>
        Under <strong>Breakdowns</strong>, tick region, device or hour of day to
        sync each ad’s daily results by it too. Meta builds one report for each,
        so each one ticked makes syncs take longer.
      </li>
    </ol>
  ),
  attio: () => (
    <ol>
      <li>
        In Attio, open <strong>Workspace settings → Developers</strong> and
        click <strong>New access token</strong>. Only a workspace admin can (
        <External href="https://attio.com/help/apps/other-apps/generating-an-api-key">
          Attio’s guide
        </External>
        ).
      </li>
      <li>
        Name it “Helix Foundry” and give it <strong>Read</strong> access to{" "}
        <strong>Records</strong>, <strong>Object configuration</strong>,{" "}
        <strong>List entries</strong>, <strong>List configuration</strong>,{" "}
        <strong>Notes</strong>, <strong>Tasks</strong> and{" "}
        <strong>User management</strong>. Tables whose scope the token lacks
        aren’t read.
      </li>
      <li>
        Copy the token (64 characters) and paste it below. Foundry only reads:
        every object’s records, your lists and their entries, notes, tasks and
        workspace members, and keeps each note as a document in Notes. Attio
        tokens don’t expire; delete it in Attio to revoke Foundry’s access.
      </li>
    </ol>
  ),
  hubspot: () => (
    <ol>
      <li>
        In HubSpot, open <strong>Development → Keys → Service keys</strong> and
        click <strong>Create service key</strong> (
        <External href="https://developers.hubspot.com/docs/apps/developer-platform/build-apps/authentication/account-service-keys">
          HubSpot’s guide
        </External>
        ). Super admins and users with the Developer tools access permission
        can. HubSpot no longer creates private apps, but an existing private
        app’s token works too.
      </li>
      <li>
        Name it “Helix Foundry” and give it these read scopes:{" "}
        <code>crm.objects.contacts.read</code>,{" "}
        <code>crm.objects.companies.read</code>,{" "}
        <code>crm.objects.deals.read</code>,{" "}
        <code>crm.objects.tickets.read</code>,{" "}
        <code>crm.objects.owners.read</code>, <code>sales-email-read</code>,{" "}
        <code>crm.objects.products.read</code>,{" "}
        <code>crm.objects.line_items.read</code>,{" "}
        <code>crm.objects.quotes.read</code>,{" "}
        <code>crm.schemas.custom.read</code> and{" "}
        <code>crm.objects.custom.read</code>. Notes, calls, meetings and tasks
        are read with <code>crm.objects.contacts.read</code>, and emails also
        need <code>sales-email-read</code>. Tables whose scope the token lacks
        aren’t read.
      </li>
      <li>
        Copy the token (<code>pat-…</code>) and paste it below. Foundry only
        reads: contacts, companies, deals, tickets, tasks, products, line items,
        quotes, custom objects, owners, pipelines and their stages, and how
        records are associated, and keeps each note, email, call and meeting as
        a document. Delete the key in HubSpot to revoke Foundry’s access.
      </li>
    </ol>
  ),
  shopify: () => (
    <ol>
      <li>
        Open the{" "}
        <External href="https://dev.shopify.com/dashboard">
          Dev Dashboard
        </External>{" "}
        signed in as the store’s owner, and in <strong>Apps</strong> click{" "}
        <strong>Create app → Start from Dev Dashboard</strong> and name it
        “Helix Foundry” (
        <External href="https://shopify.dev/docs/apps/build/dev-dashboard/get-api-access-tokens">
          Shopify’s guide
        </External>
        ). The app must belong to the store’s own organization.
      </li>
      <li>
        On the app’s <strong>Versions</strong> page, choose these Admin API
        scopes, leave the redirect URLs empty and click <strong>Release</strong>
        : <code>read_orders</code>, <code>read_returns</code>,{" "}
        <code>read_customers</code>, <code>read_products</code>,{" "}
        <code>read_inventory</code>, <code>read_inventory_purchase_orders</code>
        , <code>read_inventory_transfers</code>,{" "}
        <code>read_inventory_shipments</code>, <code>read_locations</code>,{" "}
        <code>read_discounts</code>, <code>read_gift_cards</code>,{" "}
        <code>read_gift_card_transactions</code> and, for Shopify Payments,{" "}
        <code>read_shopify_payments_accounts</code>,{" "}
        <code>read_shopify_payments_payouts</code> and{" "}
        <code>read_shopify_payments_disputes</code> (
        <code>read_shopify_payments_bank_accounts</code> adds the last digits of
        each payout’s bank account). Gift cards also need an app user who may
        view gift cards, and inventory transfers one who may view products.
        Tables whose scope the app lacks aren’t read.
      </li>
      <li>
        In the app’s <strong>Settings → Access requests</strong>, under{" "}
        <strong>Bulk queries</strong>, click{" "}
        <strong>Enable bulk queries</strong>: Foundry reads the store with them,
        and Shopify turns them off when the app goes weeks without one.
      </li>
      <li>
        In <strong>Settings → Access requests → Protected customer data</strong>
        , click <strong>Manage</strong>, choose Level 1 and the name, email,
        phone and address fields, each with a reason, and answer the
        data-protection questions (<strong>Save</strong> waits for every
        answer). Access to your own stores needs no review (
        <External href="https://shopify.dev/docs/apps/launch/protected-customer-data">
          protected customer data
        </External>
        ). Without it, Shopify withholds orders and customers.
      </li>
      <li>
        Without <code>read_all_orders</code>, Shopify gives only the last 60
        days of orders: Foundry reads those, keeps each order it has read once
        it passes 60 days, and reads every order at the first sync after Shopify
        grants the scope. It isn’t a scope you add on the version: request it in{" "}
        <strong>Settings → Access requests</strong> under{" "}
        <strong>Read all orders</strong>, which needs a distribution method
        first (<strong>Distribution → Custom distribution</strong>, for which
        Shopify verifies your identity).
      </li>
      <li>
        Install the app on the store (<strong>Install app</strong> on the app’s
        page, then <strong>Install</strong> on Shopify’s page), copy the{" "}
        <strong>Client ID</strong> and <strong>Client secret</strong> from the
        app’s Settings, and paste them below with the store’s myshopify.com
        domain (the store admin’s <strong>Settings → Domains</strong>). A custom
        app made in the admin before 2026 works too: leave Client ID blank and
        paste its Admin API access token (<code>shpat_…</code>).
      </li>
      <li>
        Foundry only reads: orders with their lines, shipping lines,
        transactions, refunds, returns, fulfillments and their lines, and visit
        attribution (and, with <strong>Sales</strong> ticked below, every sale
        by the day it happened); customers; products, variants, the components
        of bundles, and inventory; purchase orders; inventory transfers with
        their lines and their shipments’ lines; abandoned checkouts; discounts;
        gift cards with their transactions; locations; and Shopify Payments
        payouts, balance transactions and disputes. The payments_balances table
        shows the current balance per currency; each sync replaces it.
        payments_balance_history keeps each UTC day’s last read balance per
        currency from the first sync on: a day without a sync has no row, nor
        has a currency Shopify left out. The ShopifyQL{" "}
        <code>daily_sessions</code> table reads complete days in the store’s
        time zone, starting at Reports history start (two years back if blank),
        and counts human sessions with browser activity (Shopify tells bots
        apart only from 7 October 2025, so earlier days may include them); every
        sync reads that whole history again. From the same day,{" "}
        <code>daily_sales</code> holds Shopify’s own sales figures by day,
        channel and shipping country (a refund or edit counts on the day it
        happened), <code>daily_sales_taxes</code> their taxes by rate, and{" "}
        <code>monthly_inventory</code> each item’s stock, value, units sold and
        days out of stock over all locations for each complete month. Shopify
        requires <code>read_reports</code> and Level 2 protected customer data
        access even though these reports read only aggregates. Foundry doesn’t
        read fulfillment orders’ lines yet. A table holds up to 2,000,000 rows
        hosted, and as many as a local install’s{" "}
        <code>foundry.sync.max_rows_per_table</code> allows: sales, then order
        lines, reach the cap first. Uninstall the app to revoke Foundry’s
        access.
      </li>
    </ol>
  ),
  triple_whale: () => (
    <ol>
      <li>
        In Triple Whale, open <strong>Data → APIs</strong> and click{" "}
        <strong>Generate API Key</strong> (
        <External href="https://triplewhale.readme.io/reference/creating-and-managing-triple-whale-api-keys">
          Triple Whale’s guide
        </External>
        ). Any scope works, so leave out <strong>Customer PII: Read</strong> and
        every Write scope. Triple Whale shows the key once.
      </li>
      <li>
        A key expires after 90 days unless you choose otherwise there. When it
        does, syncs pause until you paste a new one in Edit connection.
      </li>
      <li>
        Copy the shop ID from Triple Whale’s address, after{" "}
        <code>shop-id=</code>. It looks like <code>example.myshopify.com</code>.
      </li>
      <li>
        Enter the currency to report amounts in and the shop’s time zone, such
        as <code>America/New_York</code>.
      </li>
      <li>
        Foundry reads ad spend by day, and the orders each ad is credited with
        under First Click, Last Click, Linear All and Triple Attribution, up to
        yesterday. It reads no customer details. The optional campaign tables
        add up spend, impressions and clicks only, without attributed orders,
        and can miss an ad account Triple Whale’s Ads data lacks. Order
        discounts and fees, and ad bids, can be enabled independently; both are
        off by default. Google Ads and Meta bids are in cents of the ad
        account’s own currency, not the one entered here.
      </li>
      <li>
        The four models count the same orders, so compare them and never add
        them together. Within one of the first three, add up{" "}
        <code>attributed_revenue</code>. Triple Attribution repeats the whole
        order on every row, as <code>full_order_revenue</code>, so its channels
        add up to more than the shop’s revenue.
      </li>
      <li>
        A year of history is read unless you choose a first day. Orders take at
        least four rows each and a table holds at most 2,000,000, so a shop with
        over about 1,300 orders a day needs a later first day. The test counts
        the rows.
      </li>
    </ol>
  ),
  klaviyo: () => (
    <ol>
      <li>
        As an Owner, Admin or Manager in Klaviyo, click your organization’s name
        (bottom left), then <strong>Settings → API keys</strong>, and click{" "}
        <strong>Create Private API Key</strong> (
        <External href="https://help.klaviyo.com/hc/en-us/articles/7423954176283">
          Klaviyo’s guide
        </External>
        ).
      </li>
      <li>
        Name it “Helix Foundry”, choose <strong>Read-Only Key</strong> and click{" "}
        <strong>Create</strong>. A Custom key works too with Read access to
        Accounts, Profiles, Lists, Segments, Campaigns, Flows, Metrics, Events,
        Coupons, Coupon Codes, Templates, Forms and Tracking Settings (
        <code>accounts:read</code>, <code>profiles:read</code>,{" "}
        <code>lists:read</code>, <code>segments:read</code>,{" "}
        <code>campaigns:read</code>, <code>flows:read</code>,{" "}
        <code>metrics:read</code>, <code>events:read</code>,{" "}
        <code>coupons:read</code>, <code>coupon-codes:read</code>,{" "}
        <code>templates:read</code>, <code>forms:read</code>,{" "}
        <code>tracking-settings:read</code>); tables whose scope it lacks aren’t
        read.
      </li>
      <li>
        Copy the key (<code>pk_…</code>, shown once) and paste it below. Foundry
        only reads: the account, profiles with their consent, lists and their
        members, segments, campaigns with their audiences, messages and
        variations, flows with their actions and messages, metrics, coupons and
        their codes, email templates (HTML and plain text), forms with their
        versions and daily statistics (the latest 36 months), custom and mapped
        metrics, UTM tracking settings, and the events of the metrics you choose
        (Placed Order unless you name others). It also reads statistics: each
        campaign message’s, each flow message’s by day and by month (the latest
        36 months), each metric’s count and value by day and by the channel it
        is attributed to, each message’s email metrics and attributed orders by
        month (from two years back), and the chosen segments’ membership by day.
      </li>
      <li>
        History starts two years back unless you pick a date, from 2012 on.
        Klaviyo keeps segment statistics from 2023-06-01 only, so those start
        there at the earliest. To read a segment’s members, or another metric’s
        events, paste its id, from the address of its page in Klaviyo. Large
        segments make large tables: pick a few.
      </li>
      <li>
        Klaviyo allows an account 225 statistics reports a day, shared with its
        other integrations, so Foundry reads them again at most every six hours.
        Klaviyo lists no deletes: a deleted profile or campaign, or a member who
        left, leaves Foundry at the next full read, once a day. Delete the key
        in Klaviyo to revoke Foundry’s access.
      </li>
    </ol>
  ),
  apollo: () => (
    <ol>
      <li>
        Only an Apollo admin can make the key. In Apollo, open{" "}
        <External href="https://developer.apollo.io/#/keys">
          Settings → Integrations → API Keys
        </External>{" "}
        and click <strong>Create new key</strong> (
        <External href="https://docs.apollo.io/docs/create-api-key">
          Apollo’s guide
        </External>
        ). Name it “Helix Foundry”, choose the <strong>Private</strong>{" "}
        integration type and leave <strong>Set as master key</strong> off: a
        master key can do anything your Apollo account can.
      </li>
      <li>
        Select exactly these endpoints, each of which spends no credits:{" "}
        <code>api/v1/users/api_profile</code>,{" "}
        <code>api/v1/contacts/search</code>, <code>api/v1/accounts/search</code>
        , <code>deals/api/v1/opportunities/search</code>,{" "}
        <code>deals/api/v1/opportunity_stages/index</code>,{" "}
        <code>api/v1/contact_stages/index</code>,{" "}
        <code>api/v1/account_stages/index</code>,{" "}
        <code>api/v1/labels/index</code>, <code>api/v1/users/search</code>,{" "}
        <code>api/v1/emailer_campaigns/search</code>,{" "}
        <code>api/v1/emailer_messages/search</code>,{" "}
        <code>api/v1/tasks/search</code> and{" "}
        <code>api/v1/typed_custom_fields/index</code>. Tables whose endpoint the
        key lacks aren’t read.
      </li>
      <li>
        Click <strong>Create API key</strong>, copy it and paste it below.
        Foundry only reads: contacts, accounts and deals with their stages,
        lists and who is on each, users, sequences and who is in each, outreach
        emails (their status, never their text), tasks and custom fields. It
        never enriches a record or searches Apollo’s database, so it spends no
        credits.
      </li>
      <li>
        Apollo limits each endpoint’s requests per team by the minute, hour and
        day (on the Free plan 50, 200 and 600), shared with your other Apollo
        apps, so Foundry syncs once a day. Its API shows at most 50,000 records
        in one search, and Foundry reads 100 a request: a team with more
        contacts, accounts, deals, emails or tasks than that, or than an hour’s
        requests can read, can’t sync that table. Apollo lists no deletes: a
        deleted record leaves Foundry at the daily full read. Delete the key in
        Apollo to revoke Foundry’s access.
      </li>
    </ol>
  ),
  mollie: () => (
    <>
      <p>
        Create an{" "}
        <External href="https://docs.mollie.com/reference/authentication">
          advanced access token
        </External>{" "}
        in Mollie at organization level (not limited to one payment profile).
        For settlement reconciliation, grant <code>settlements.read</code>,{" "}
        <code>payments.read</code>, <code>refunds.read</code>,{" "}
        <code>balances.read</code> and <code>profiles.read</code>, plus{" "}
        <code>invoices.read</code> for Mollie’s invoices to you. Paste the token
        below, then test the connection.
      </p>
      <p>
        The test shows the tables the token can read and the scopes needed for
        the others. Open and next are observations, not additional payouts.
      </p>
    </>
  ),
  sevdesk: () => (
    <ol>
      <li>
        sevdesk’s API comes with the{" "}
        <External href="https://intercom.help/sevdesk/de/articles/9374668-sevdesk-api">
          Buchhaltung Pro tariff or higher
        </External>
        . Only administrators have an API token, and it reads with all of its
        user’s rights, so use an administrator’s.
      </li>
      <li>
        As that administrator, open <strong>Erweiterungen → API</strong> (older
        accounts: <strong>Einstellungen → Benutzer</strong>, then your user),
        confirm your password and copy the API token (32 hexadecimal
        characters). Generating a new one revokes the old one, and with it
        Foundry’s access.
      </li>
      <li>
        Paste it below. Foundry only reads: contacts with their addresses, email
        and phone entries, custom fields, categories and DATEV accounts,
        invoices, credit notes, orders and vouchers with their positions, the
        documents’ file names, bank accounts with their balance at each month’s
        end and their transactions, which documents each transaction was booked
        against, the rules that mark transactions private, the booking and DATEV
        accounts, sevdesk’s tax rules, parts, tags and the account’s own details
        (its default currency is the one every accounting sum is in). It syncs
        at most hourly and keeps its requests that fail to a minimum, since
        sevdesk may block a token that causes errors. Changed contacts,
        invoices, orders and vouchers are read at each sync; deletions show at
        the daily full read.
      </li>
      <li>
        Archived bank accounts are synced too (status 0), but sevdesk’s list of
        transactions leaves theirs out, so Foundry doesn’t have them: don’t read
        bank transactions as complete history if you archived an account.
      </li>
      <li>
        Choose the tables to sync before you test, such as only vouchers and
        voucher positions: the test and syncs ask sevdesk for nothing else.
      </li>
      <li>
        Tax rules holds every rule sevdesk has, by its id, whether or not a
        document uses it. A voucher, invoice, credit note or order names its
        rule by that id (tax_rule_id), so a voucher position reaches its rule
        through its voucher, never by the rule’s name, which may change. sevdesk
        accounts still on bookkeeping system 1.0 have no tax rules.
      </li>
      <li>
        With receipt and invoice files on, Foundry keeps up to the newest 1,000
        voucher PDFs and the newest 1,000 PDFs of invoices already sent. Each is
        read as a document once, and again only when it changes. Drafts, other
        unsent invoices and receipts stored as images are left out.
      </li>
      <li>
        sevdesk’s API has no BWA, SuSa or EÜR. Foundry never runs its DATEV
        export, the API’s only route to account-level bookings (manual entries,
        depreciation), so derive a BWA in your ontology from voucher and invoice
        positions by booking account, which leaves those out.
      </li>
    </ol>
  ),
  dealhub: () => (
    <ol>
      <li>
        As a DealHub CPQ administrator, open{" "}
        <strong>Control Panel → System Settings → API Settings</strong> and add
        a token. Copy its client ID and client secret as it is made: DealHub
        shows the secret only once. Make it as an administrator, or a user who
        sees every quote: DealHub may answer a token only with the quotes its
        user can see. Test with your{" "}
        <External href="https://developers.dealhub.io/docs/version-api-overview">
          sandbox
        </External>{" "}
        first if you have one.
      </li>
      <li>
        Choose where your instance runs: US (service-us2.dealhub.io), EU
        (service-eu2.dealhub.io), api.dealhub.io, or Other for a sandbox’s or
        another <code>.dealhub.io</code> host. Ask your DealHub admin if you
        aren’t sure: the token works on its own instance’s host only.
      </li>
      <li>
        Paste the client ID and secret below (a token that is one secret goes in
        Client secret, with Client ID blank). Foundry only reads: every quote
        with its line items, playbook answers and approvals, the users, the
        versions and the active version’s products, and each submitted quote’s
        PDF (the newest 1,000). Users’ phone numbers and addresses are left out.
      </li>
      <li>
        DealHub lists no changes, so every sync reads everything, one request
        per quote, at most once a day; Foundry paces its requests to three a
        second. DealHub’s API lists at most 10,050 quotes: an instance with more
        can’t be read. Delete the token in API Settings to revoke Foundry’s
        access.
      </li>
    </ol>
  ),
  granola: () => (
    <ol>
      <li>
        As a workspace admin, open{" "}
        <External href="https://grano.la/app?path=%2Fsettings%2Fintegrations%2Fworkspace-api-keys">
          Settings → Connectors → Workspace API keys
        </External>
        , click <strong>Create new key</strong>, keep{" "}
        <strong>All spaces</strong> and click <strong>Generate API Key</strong>.
        A workspace key reads every space with API access, and is the only kind
        that sees deleted notes, so they leave Foundry at the next sync. API
        keys come with{" "}
        <External href="https://docs.granola.ai/help-center/sharing/integrations/granola-api">
          Granola Business and Enterprise
        </External>
        .
      </li>
      <li>
        Not an admin? Open{" "}
        <External href="https://grano.la/app?path=%2Fsettings%2Fintegrations%2Fapi-keys">
          Settings → Connectors → API keys
        </External>{" "}
        for a personal key: choose the <strong>Personal notes</strong> scope,
        and <strong>Public notes</strong> too for notes shared with your team,
        then click <strong>Generate API Key</strong>.
      </li>
      <li>
        Copy the <code>grn_…</code> key and paste it below. Foundry syncs your
        notes with their summaries and attendees, and their folders and spaces,
        and keeps each summary as a document in Notes. Transcripts are kept only
        when you turn them on below.
      </li>
    </ol>
  ),
  slack: (form) =>
    form.kind === "slack" && form.credential === "app" ? (
      // Helix's own Slack app, added in Connectors › Slack.
      <p>
        Helix Foundry reads the channels you invite it to (
        <code>/invite @Helix Foundry</code>), public or private, never direct
        messages or channels shared with other organisations. New messages
        arrive as they’re posted. Older history fills in at the pace Slack
        allows apps outside the Slack Marketplace, which can take days. Slack
        delivers at most 30,000 messages an hour per workspace to an app, so in
        very busy workspaces some may be missed; to read everything now, use
        your own app’s token.
      </p>
    ) : (
      <SlackTokenGuide />
    ),
  notion: () => (
    <ol>
      <li>
        As a Workspace Owner, open{" "}
        <External href="https://app.notion.com/developers/connections">
          Developer connections in Notion
        </External>
        , click <strong>New connection</strong>, name it “Helix Foundry”, choose{" "}
        <strong>API token</strong> as its <strong>Authentication method</strong>{" "}
        and click <strong>Create connection</strong>.
      </li>
      <li>
        On its <strong>Configuration</strong> tab, keep{" "}
        <strong>Read content</strong> only, and choose{" "}
        <strong>User information with email addresses</strong>.
      </li>
      <li>
        Copy the <strong>API token</strong> (<code>ntn_…</code>) from the same
        tab and paste it below.
      </li>
      <li>
        Give it each page or database to sync: on its{" "}
        <strong>Content access</strong> tab, click <strong>Edit access</strong>,
        or from the page’s <strong>•••</strong> menu ›{" "}
        <strong>Connections</strong> › <strong>+ Add connection</strong>.
        Sharing a page shares the pages under it.
      </li>
    </ol>
  ),
  google: (form) => (
    <ol>
      <li>
        In the Google Cloud console,{" "}
        <External href="https://console.cloud.google.com/projectselector/iam-admin/serviceaccounts/create">
          create a service account
        </External>
        , then on its <strong>Keys</strong> tab click <strong>Add key</strong> ›{" "}
        <strong>Create new key</strong> › <strong>JSON</strong>. In its project,
        enable the{" "}
        <External href="https://console.cloud.google.com/flows/enableapi?apiid=drive.googleapis.com">
          Google Drive API
        </External>
        ,{" "}
        <External href="https://console.cloud.google.com/flows/enableapi?apiid=calendar-json.googleapis.com">
          Google Calendar API
        </External>{" "}
        and{" "}
        <External href="https://console.cloud.google.com/flows/enableapi?apiid=admin.googleapis.com">
          Admin SDK API
        </External>
        .
      </li>
      <li>
        As a super admin, open{" "}
        <External href="https://admin.google.com/ac/owl/domainwidedelegation">
          Manage Domain Wide Delegation
        </External>{" "}
        in the Admin console (Security › Access and data control › API
        controls), click <strong>Add new</strong> and add the service account’s
        client ID
        {googleClientId(form) ? (
          <>
            {" "}
            (<code>{googleClientId(form)}</code>, from the key)
          </>
        ) : (
          " (the key’s client_id)"
        )}{" "}
        with these scopes:
        <Code>
          {[
            "https://www.googleapis.com/auth/drive.readonly",
            "https://www.googleapis.com/auth/calendar.readonly",
            "https://www.googleapis.com/auth/admin.directory.user.readonly",
          ].join(",")}
        </Code>
      </li>
      <li>
        Paste the JSON key below, and an admin’s email as Acts as. Foundry reads
        Drive and Calendar as that user, and each Google Doc, meeting transcript
        (.vtt file), PDF (up to 3 MiB), Google Slides presentation, Google
        Sheet, Excel, Word, text, CSV and XML file (up to 10 MiB) they can open
        and download becomes a document.
      </li>
      <li>
        To read only a shared drive, skip domain-wide delegation: add the
        service account to the shared drive as a viewer and enter its own email
        (the key’s client_email) as Acts as. Foundry then reads that drive and
        the service account’s calendars, and leaves out the Directory’s users.
      </li>
    </ol>
  ),
  microsoft365: (form) => (
    <ol>
      <li>
        In the{" "}
        <External href="https://entra.microsoft.com/#view/Microsoft_AAD_RegisteredApps/ApplicationsListBlade">
          Microsoft Entra admin center
        </External>
        , open Entra ID › <strong>App registrations</strong> and click{" "}
        <strong>New registration</strong>. Name it “Helix Foundry”, keep{" "}
        <strong>Accounts in this organizational directory only</strong>, leave
        the redirect URI blank and click <strong>Register</strong>. Copy its{" "}
        <strong>Application (client) ID</strong> and{" "}
        <strong>Directory (tenant) ID</strong> from its Overview.
      </li>
      <li>
        Under <strong>API permissions</strong>, click{" "}
        <strong>Add a permission</strong> › <strong>Microsoft Graph</strong> ›{" "}
        <strong>Application permissions</strong> and add{" "}
        {m365Permissions(form).map((name, i, all) => (
          <span key={name}>
            {i ? (i === all.length - 1 ? " and " : ", ") : ""}
            <code>{name}</code>
          </span>
        ))}
        {form.kind === "microsoft365" && form.teams && (
          <> (Team.ReadBasic.All lists the teams’ names only)</>
        )}
        . Then click <strong>Grant admin consent for</strong> your organization
        (a Global or Privileged Role Administrator can).{" "}
        {m365Selected(form) ? (
          <>
            With sites listed below, <code>Sites.Selected</code> reads only
            those
            {form.kind === "microsoft365" && form.oneDrive
              ? "; OneDrive still needs Files.Read.All, which reads every file in the organization"
              : ": leave out Sites.Read.All and Files.Read.All, which read every site and file in the organization"}
            .
          </>
        ) : (
          <>
            To read only some sites, list them below: the guide then asks for{" "}
            <code>Sites.Selected</code> in place of <code>Sites.Read.All</code>.
          </>
        )}
      </li>
      {m365Selected(form) && (
        <li>
          Grant the app read access to each site listed: someone with{" "}
          <code>Sites.FullControl.All</code> (a SharePoint Administrator, in{" "}
          <External href="https://developer.microsoft.com/graph/graph-explorer">
            Graph Explorer
          </External>
          ) sends <code>POST /v1.0/sites/&#123;site-id&#125;/permissions</code>{" "}
          for each, with this body (
          <External href="https://learn.microsoft.com/en-us/graph/api/site-post-permissions?view=graph-rest-1.0">
            Microsoft’s guide
          </External>
          ):
          <Code>{m365SiteGrant(form)}</Code>
        </li>
      )}
      <li>
        Under <strong>Certificates &amp; secrets</strong> ›{" "}
        <strong>Client secrets</strong>, click{" "}
        <strong>New client secret</strong>, choose when it expires and copy its{" "}
        <strong>Value</strong> (shown once) into Client secret value. Before it
        expires, add a new one and paste it here.
      </li>
      {form.kind === "microsoft365" && form.teams && (
        <TeamsSteps clientId={form.clientId} />
      )}
      <li>
        Foundry reads the sites’ document libraries and lists, and with OneDrive
        on every user’s OneDrive. Each PDF (up to 3 MiB), Office document (as a
        PDF) and Markdown or text file becomes a document.
        {form.kind === "microsoft365" && form.teams && (
          <>
            {" "}
            With Teams on, it reads the last 90 days of each channel the app is
            in, and each channel’s day of messages and replies becomes a
            document in Teams conversations.
          </>
        )}
      </li>
    </ol>
  ),
  powerbi: (form) => (
    <ol>
      <li>
        In the{" "}
        <External href="https://entra.microsoft.com/#view/Microsoft_AAD_RegisteredApps/ApplicationsListBlade">
          Microsoft Entra admin center
        </External>
        , open Entra ID › <strong>App registrations</strong> and click{" "}
        <strong>New registration</strong>. Name it “Helix Foundry”, keep{" "}
        <strong>Accounts in this organizational directory only</strong>, leave
        the redirect URI blank and click <strong>Register</strong>. Copy its{" "}
        <strong>Application (client) ID</strong> and{" "}
        <strong>Directory (tenant) ID</strong> from its Overview. Add no API
        permissions: Power BI goes by the workspaces the app is in.
      </li>
      <li>
        Under <strong>Certificates &amp; secrets</strong> ›{" "}
        <strong>Client secrets</strong>, click{" "}
        <strong>New client secret</strong>, choose when it expires and copy its{" "}
        <strong>Value</strong> (shown once) into Client secret value. Before it
        expires, add a new one and paste it here.
      </li>
      <li>
        To allow only this app, make a security group for it: Entra ID ›{" "}
        <strong>Groups</strong> › <strong>New group</strong>, type{" "}
        <strong>Security</strong>, with the Helix Foundry app as a member.
      </li>
      <li>
        A Fabric administrator opens the tenant settings in{" "}
        <External href="https://app.fabric.microsoft.com">Fabric</External>:{" "}
        <strong>OneLake catalog</strong> › <strong>Govern</strong> ›{" "}
        <strong>Configurations</strong> › <strong>Tenant settings</strong>{" "}
        (where Govern hasn’t reached yet, <strong>Settings</strong> ›{" "}
        <strong>Admin portal</strong> › <strong>Tenant settings</strong>). Under{" "}
        <strong>Developer settings</strong>, turn on{" "}
        <strong>Service principals can call Fabric public APIs</strong>, for{" "}
        <strong>Specific security groups</strong> with the group above (or the
        entire organization). Under <strong>Integration settings</strong>, check
        that <strong>Semantic Model Execute Queries REST API</strong> is on for
        the app too (
        <External href="https://learn.microsoft.com/fabric/admin/service-admin-portal-developer">
          Microsoft’s guide
        </External>
        ). A change takes up to 15 minutes.
      </li>
      <li>
        In each workspace to read
        {powerbiWorkspaceIds(form).length > 0 && (
          <>
            {" "}
            (
            {powerbiWorkspaceIds(form).map((id, i) => (
              <span key={id}>
                {i > 0 && ", "}
                <External href={`https://app.powerbi.com/groups/${id}/list`}>
                  {id}
                </External>
              </span>
            ))}
            )
          </>
        )}
        , click <strong>Manage access</strong> ›{" "}
        <strong>Add people or groups</strong>, enter “Helix Foundry”, choose{" "}
        <strong>Contributor</strong> and click <strong>Add</strong>. A
        Contributor may query every model and read its measures’ DAX; a Viewer
        reads only the models it has Build permission on, without their DAX.
      </li>
      <li>
        Foundry reads each semantic model’s tables with DAX queries, a page of
        rows at a time, and lists the models and their measures (their DAX,
        never evaluated) as tables of their own. Every sync reads every table
        again, at most once an hour, on the workspace’s capacity. Power BI lets
        no app query a model with row-level security.
      </li>
    </ol>
  ),
  postgres: (form) => (
    <>
      <p>Run this as an administrator, replacing the database and password:</p>
      <Code>{readOnlyUser(sqlForm(form))}</Code>
      {form.kind === "postgres" && form.cdc && (
        <PostgresLog form={sqlForm(form)} />
      )}
      <DatabaseReach />
    </>
  ),
  mysql: (form) => (
    <>
      <p>Run this as an administrator, replacing the database and password:</p>
      <Code>{readOnlyUser(sqlForm(form))}</Code>
      {form.kind === "mysql" && form.cdc && (
        <p>
          Change data capture also needs the binary log on, with{" "}
          <code>binlog_format = ROW</code>, <code>binlog_row_image = FULL</code>{" "}
          and at least a day of retention (
          <code>binlog_expire_logs_seconds</code> of 86400 or more).
        </p>
      )}
      <p>
        A sync reads each table in its own transaction, so tables can reflect
        slightly different moments. On PlanetScale, make a password in its
        dashboard instead: the guide shows how once the host is a{" "}
        <code>….psdb.cloud</code> one.
      </p>
      <DatabaseReach />
    </>
  ),
  sqlserver: (form) => {
    const host = form.kind === "sqlserver" ? form.host : "",
      azure = azureSqlDatabase(host),
      rds = rdsSqlServer(host),
      mi = azureManagedInstance(host);
    return (
      <>
        {azure ? (
          <>
            <p>
              Azure SQL Database takes no <code>USE</code>: connect to the app’s
              database itself as an administrator and make a contained user,
              replacing the password (
              <External href="https://learn.microsoft.com/en-us/azure/azure-sql/database/transact-sql-tsql-differences-sql-server">
                Microsoft’s guide
              </External>
              ):
            </p>
            <Code>{`CREATE USER foundry_readonly WITH PASSWORD = 'Choose-a-passw0rd';
GRANT SELECT ON SCHEMA::${sqlForm(form).schema} TO foundry_readonly;`}</Code>
            <p>
              Allow Helix’s addresses under the server’s{" "}
              <strong>Networking</strong> › <strong>Firewall rules</strong> (
              <External href="https://learn.microsoft.com/en-us/azure/azure-sql/database/firewall-configure">
                Microsoft’s guide
              </External>
              ). Azure SQL’s certificates come from public CAs Helix trusts:
              leave the CA certificate empty.
            </p>
          </>
        ) : (
          <>
            <p>
              Run this as an administrator, replacing the database and password
              (on Azure SQL Managed Instance, run <code>CREATE LOGIN</code> in{" "}
              <code>master</code>):
            </p>
            <Code>{`CREATE LOGIN foundry_readonly WITH PASSWORD = 'choose-a-password';
USE ${sqlForm(form).database};
CREATE USER foundry_readonly FOR LOGIN foundry_readonly;
GRANT SELECT ON SCHEMA::${sqlForm(form).schema} TO foundry_readonly;`}</Code>
            {mi ? (
              <p>
                On the Managed Instance’s <strong>Security</strong> ›{" "}
                <strong>Networking</strong>, set{" "}
                <strong>Public endpoint (data)</strong> to{" "}
                <strong>Enable</strong> and click <strong>Save</strong>. Its
                public host, the one with <code>.public.</code> in it, takes
                port <code>3342</code>. In the network security group of its
                subnet, add an inbound rule for TCP port <code>3342</code>, with
                a higher priority than <code>deny_all_inbound</code> (
                <External href="https://learn.microsoft.com/en-us/azure/azure-sql/managed-instance/public-endpoint-configure">
                  Microsoft’s guide
                </External>
                ), from <HelixAddresses cidr />
              </p>
            ) : rds ? (
              <p>
                In the{" "}
                <External href="https://console.aws.amazon.com/rds/">
                  RDS console
                </External>
                , the instance needs <strong>Public access</strong> on (Modify ›
                Connectivity › Additional configuration). Under{" "}
                <strong>Connectivity &amp; security</strong> ›{" "}
                <strong>VPC security groups</strong>, open its group, then{" "}
                <strong>Inbound rules › Edit inbound rules › Add rule</strong>,
                with Type <strong>MSSQL</strong> and Source{" "}
                <strong>Custom</strong>, then <strong>Save rules</strong>. Allow{" "}
                <HelixAddresses cidr />
              </p>
            ) : (
              <p>
                A Managed Instance is reached over its public endpoint, on port{" "}
                <code>3342</code> (
                <External href="https://learn.microsoft.com/en-us/azure/azure-sql/managed-instance/public-endpoint-configure">
                  Microsoft’s guide
                </External>
                ).
              </p>
            )}
          </>
        )}
        <p>
          Enter the host name alone: for a named instance, give its TCP port. To
          read a table’s changes instead of all of it on every sync, give it a{" "}
          <code>rowversion</code> column, which SQL Server updates on every
          write, and name it under Connection options › Cursor columns. Rows
          deleted since are found when Helix next reads the table in full, a day
          or more after it last did. A database with{" "}
          <External href="https://learn.microsoft.com/en-us/sql/t-sql/statements/alter-database-transact-sql-set-options">
            snapshot isolation allowed
          </External>{" "}
          (<code>ALLOW_SNAPSHOT_ISOLATION ON</code>) is read at one moment per
          table.
        </p>
        {azure ? null : rds ? (
          <p>
            RDS signs SQL Server’s certificate with Amazon’s RDS CA (
            <External href="https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/SQLServer.Concepts.General.SSL.Using.html">
              Amazon’s guide
            </External>
            ). Download{" "}
            <External href={rdsBundleUrl(host)}>
              {rdsBundleUrl(host).includes("/global/")
                ? "the RDS CA bundle"
                : "your region’s RDS CA bundle"}
            </External>{" "}
            and paste it under Connection options › CA certificate. An RDS Proxy
            endpoint has a public certificate and needs none.
          </p>
        ) : mi ? (
          <p>
            A Managed Instance’s certificates come from public CAs Helix trusts:
            leave the CA certificate empty.
          </p>
        ) : (
          <p>
            Helix verifies the server’s certificate, so{" "}
            <External href="https://learn.microsoft.com/en-us/sql/database-engine/configure-windows/configure-sql-server-encryption">
              give SQL Server one
            </External>{" "}
            for its host name (in its subject alternative names), from a public
            CA or your own, and paste your CA under Connection options. The
            certificate SQL Server makes for itself when it has none can’t be
            verified, and is made again at every restart. Without a certificate,
            choose “{noTlsLabel("sqlserver")}”: the password is encrypted, but
            nothing is verified and the data isn’t.
          </p>
        )}
        {!rds && !mi && <DatabaseReach />}
      </>
    );
  },
  mongodb: () => (
    <>
      <p>
        On MongoDB Atlas, open your project’s{" "}
        <External href="https://cloud.mongodb.com/go?l=https%3A%2F%2Fcloud.mongodb.com%2Fv2%2F%3Cproject%3E%23%2Fsecurity%2Fdatabase">
          Database Users
        </External>{" "}
        (Database &amp; Network Access, under Security in the sidebar), click
        Add New Database User, choose Password, and give it a read-only role:
        the built-in role <code>readAnyDatabase</code>, or under Specific
        Privileges, <code>read</code> on each database to read. Then, under{" "}
        <External href="https://cloud.mongodb.com/go?l=https%3A%2F%2Fcloud.mongodb.com%2Fv2%2F%3Cproject%3E%23%2Fsecurity%2Fnetwork%2FaccessList">
          IP Access List
        </External>
        , click Add IP Address and add <HelixAddresses /> On{" "}
        <External href="https://cloud.mongodb.com/go?l=https%3A%2F%2Fcloud.mongodb.com%2Fv2%2F%3Cproject%3E%23%2Fclusters">
          Clusters
        </External>
        , click Connect, choose Drivers and copy the connection string.
      </p>
      <p>
        On your own server, run this in mongosh, replacing the database (
        <External href="https://www.mongodb.com/docs/manual/reference/method/db.createUser/">
          MongoDB’s reference
        </External>
        ):
      </p>
      <Code>{`use admin
db.createUser({
  user: "foundry",
  pwd: passwordPrompt(),
  roles: [{ role: "read", db: "app" }]
})`}</Code>
      <p>
        Paste the connection string here; a password in it is taken out and kept
        apart. Each collection becomes a table keyed by <code>_id</code>, its
        columns the top-level fields of 1,000 of its documents (nested documents
        and arrays are JSON). The user is made in <code>admin</code>, which
        Atlas’s string names. On your own server, add{" "}
        <code>authSource=admin</code> to a string that names a database (
        <code>…/app?authSource=admin</code>), or MongoDB signs in to that
        database instead (
        <External href="https://www.mongodb.com/docs/manual/reference/connection-string-options/#mongodb-urioption-urioption.authSource">
          MongoDB’s reference
        </External>
        ).
      </p>
      {SELF_HOSTED ? (
        <p>
          On a replica set or sharded cluster, as Atlas always is, syncs read
          only what changed through change streams, which the <code>read</code>{" "}
          role allows. On a standalone server, which has none, name a field the
          application sets on every write under Connection options › Cursor
          fields, or each sync reads every collection in full. A cursor field
          sees no deletes: they are found when Helix next reads the collection
          in full, a day or more after it last did.
        </p>
      ) : (
        <p>
          On Foundry Max, on a replica set or sharded cluster, as Atlas always
          is, syncs read only what changed through change streams, which the{" "}
          <code>read</code> role allows. On Pro, or on a standalone server,
          which has none, name a field the application sets on every write under
          Connection options › Cursor fields, or each sync reads every
          collection in full. A cursor field sees no deletes: they are found
          when Helix next reads the collection in full, a day or more after it
          last did.
        </p>
      )}
      {LOCAL ? (
        <p>
          Foundry connects from inside Docker, so a server on this computer is{" "}
          <code>host.docker.internal</code>, not <code>localhost</code>.
        </p>
      ) : TEAM ? (
        <p>
          Foundry connects from its own network in your cloud: a server there is
          reached at its private address, and TLS is verified when the string
          has <code>tls=true</code> (paste a private CA under Connection
          options).
        </p>
      ) : (
        <p>
          A server of your own must accept connections from the internet: Helix
          connects only to public addresses, and verifies TLS when the string
          has <code>tls=true</code> (paste a private CA under Connection
          options).
        </p>
      )}
    </>
  ),
  rest: () => (
    <>
      <p>
        The definition says where the API is and where its rows are. This one
        reads <code>GET https://api.example.com/v1/tickets</code>, whose answer
        holds the tickets in <code>data</code> and the next page’s cursor in{" "}
        <code>next</code> (<code>null</code> on the last), and then each
        ticket’s messages:
      </p>
      <Code what="the example">{REST_EXAMPLE}</Code>
      <p>
        <External href={REST_DOCS}>The REST API guide</External> has numbered
        pages, reports, rows without names, date windows and every field.
      </p>
      <p>
        Enter a credential that can only read, never in the definition:{" "}
        <code>bearer</code> takes a token, <code>basic</code> a{" "}
        <code>username:password</code>, <code>oauth2</code> a{" "}
        <code>client_id:client_secret</code> (then <code>:refresh_token</code>{" "}
        for that grant) and <code>hmac_sha256</code>, which signs each request,
        a <code>key:secret</code> whose secret is never sent. Foundry uses it
        with that one public HTTPS origin only and never follows a redirect. It
        reads everything again at most once an hour.
      </p>
    </>
  ),
  convex: () => (
    <ol>
      <li>
        Foundry reads through Convex’s{" "}
        <External href="https://docs.convex.dev/production/integrations/streaming-import-export">
          streaming export
        </External>{" "}
        (its{" "}
        <External href="https://docs.convex.dev/deployment-api/data-sync">
          Data Sync API
        </External>
        ), which Convex Cloud offers on the{" "}
        <External href="https://www.convex.dev/plans">Pro plan</External> only.
        A self-hosted deployment has it, at a public HTTPS address.
      </li>
      <li>
        In the Convex dashboard, open the deployment to read (usually
        Production) and its{" "}
        <External href="https://dashboard.convex.dev/deployment/settings">
          Settings
        </External>
        . Copy the deployment URL (<code>https://…convex.cloud</code>, not the
        HTTP actions URL ending <code>.convex.site</code>).
      </li>
      <li>
        Under <strong>Deploy keys</strong>, click{" "}
        <strong>Generate a deploy key</strong>, name it “Helix Foundry”, allow
        only <code>deployment:data:view</code>, which reads data (
        <External href="https://docs.convex.dev/cli/deploy-key-types">
          Convex’s guide
        </External>
        ), and paste the key below. Delete the key to revoke Foundry’s access.
      </li>
      <li>
        Each table of your app becomes a table keyed by <code>_id</code>, its
        columns the fields Convex’s schema keeps of its documents (
        <code>v.id()</code> fields link to their table; nested objects and
        arrays are JSON). Components’ tables aren’t read. After the first sync,
        each sync reads only what changed, deletes included.
      </li>
    </ol>
  ),
  microsoft_ads: () => (
    <ol>
      <li>
        Give the delegated Microsoft Advertising user the{" "}
        <a
          href="https://learn.microsoft.com/en-us/advertising/guides/account-hierarchy-permissions#user-roles-permissions"
          target="_blank"
          rel="noopener noreferrer"
        >
          Viewer role
        </a>{" "}
        on the advertiser account.
      </li>
      <li>
        Register an{" "}
        <a
          href="https://learn.microsoft.com/en-us/advertising/guides/authentication-oauth-register"
          target="_blank"
          rel="noopener noreferrer"
        >
          Entra web app
        </a>{" "}
        with the redirect URI <code>http://localhost:31544</code> and obtain the
        user's consent for <code>https://ads.microsoft.com/msads.manage</code>{" "}
        and <code>offline_access</code>. Enter the client secret and the user's
        refresh token.
      </li>
      <li>
        Plan to enter a new refresh token about every 90 days: Microsoft ends
        one 90 days after it was issued, however often it is used, and Foundry
        can’t renew it. Obtain it the same way and enter it in Edit connection
        with the client secret and developer token. Once it runs out, syncs stop
        until you do, and what was read stays.
      </li>
      <li>
        Copy the{" "}
        <a
          href="https://learn.microsoft.com/en-us/advertising/guides/get-started#get-developer-token"
          target="_blank"
          rel="noopener noreferrer"
        >
          production developer token
        </a>{" "}
        and the numeric customer and advertiser account IDs.
      </li>
      <li>
        It syncs once a day. The default is 90 settled days, ending two days
        ago; earlier days stay as they were last read. Microsoft keeps 36 months
        of daily campaign reports.
      </li>
    </ol>
  ),
  google_ads: (form) => {
    const oauth = form.kind === "google_ads" && form.auth === "oauth";
    return (
      <>
        <p>
          Helix reads through the Google Ads API with your own Google
          credential, so it needs no developer token: the accounts, campaigns,
          ad groups, ads, keywords, conversion actions, assets, bidding
          strategies, audiences, recommendations and budgets, and their daily
          metrics (by device, region and audience too), search terms
          (Performance Max’s too), conversions, clicks (each GCLID kept only as
          its SHA-256) and the account’s change history. It syncs at most
          hourly, and each sync reads the last 30 days again, since conversions
          arrive late. Google Ads serves 37 months of daily data: days before
          that are kept only from earlier syncs.
        </p>
        <ol>
          <li>
            In the Google Cloud console, pick or create a project and turn on
            the{" "}
            <External href="https://console.cloud.google.com/apis/library/googleads.googleapis.com">
              Google Ads API
            </External>
            . On the API’s page, under <strong>Access level</strong>, apply for{" "}
            <strong>Explorer access</strong>: a project with Test access reads
            test accounts only.
          </li>
          {oauth ? (
            <li>
              In{" "}
              <External href="https://console.cloud.google.com/auth/clients">
                Google Auth Platform › Clients
              </External>
              , click <strong>Create client</strong>, choose{" "}
              <strong>Web application</strong>, add{" "}
              <code>https://developers.google.com/oauthplayground</code> as an
              authorized redirect URI, and copy its client ID and secret. Under{" "}
              <strong>Audience</strong>, click <strong>Publish app</strong>: a
              refresh token of an app in Testing lasts 7 days. In the{" "}
              <External href="https://developers.google.com/oauthplayground">
                OAuth Playground
              </External>
              , open the gear, tick{" "}
              <strong>Use your own OAuth credentials</strong> and enter them,
              authorize the scope{" "}
              <code>https://www.googleapis.com/auth/adwords</code> alone as a
              user of the Google Ads accounts, click{" "}
              <strong>Exchange authorization code for tokens</strong> and paste
              the refresh token here. A token made by{" "}
              <code>gcloud auth application-default login</code> carries the{" "}
              <code>cloud-platform</code> scope, which a Google Workspace
              admin’s session length for Google Cloud can end within hours.
            </li>
          ) : (
            <li>
              In the project’s{" "}
              <External href="https://console.cloud.google.com/iam-admin/serviceaccounts/create">
                Service accounts
              </External>
              , create one (“foundry-ads-reader”) with no roles, then click its
              email › <strong>Keys</strong> › <strong>Add key</strong> ›{" "}
              <strong>Create new key</strong> › <strong>JSON</strong>, and paste
              the file it downloads here. If key creation is off, an
              organization policy admin must allow it for this project, or use
              an OAuth client instead.
            </li>
          )}
          <li>
            In{" "}
            <External href="https://ads.google.com/aw/accountaccess/users">
              Google Ads
            </External>
            , open <strong>Admin</strong> › <strong>Access and security</strong>{" "}
            › <strong>Users</strong>, click <strong>+</strong> and add{" "}
            {oauth
              ? "the Google account you authorized"
              : "the service account’s email"}{" "}
            with <strong>Read only</strong> access. Added in a manager account
            (MCC), it reads the client accounts under it: enter the manager’s ID
            as the manager account ID.
          </li>
          <li>
            Leave the account IDs blank to read every enabled account the
            credential reaches (stored when you connect: an account added later
            needs an edit), or list up to 50. The first day of history starts
            two years back unless you choose another.
          </li>
        </ol>
      </>
    );
  },
  paypal: () => (
    <ol>
      <li>
        In the{" "}
        <External href="https://developer.paypal.com/dashboard/applications/live">
          PayPal developer dashboard
        </External>
        , create or open a live REST app for your merchant account.
      </li>
      <li>
        Enable Transaction Search and seller Disputes read access. Balances,
        daily summary and balance and net activity summary require their
        respective reporting permissions. A connection test shows which tables
        the app can read.
      </li>
      <li>
        Copy the app’s client ID and secret. Choose a history start in the last
        three years. Transactions holds the entries that affect your balance.
        Disputes holds those opened in the last 180 days, and any read before
        stay as they last were. Foundry reads only; it does not make payments or
        change disputes.
      </li>
    </ol>
  ),
  ebay: (form) => {
    const id = (form.kind === "ebay" && form.clientId.trim()) || "",
      // As eBay makes them: no other text goes into an address or a command.
      appId = /^[\w-]+$/.test(id) ? id : "YOUR_APP_ID";
    return (
      <ol>
        <li>
          Foundry reads as an app of your own. Sign in to the{" "}
          <External href="https://developer.ebay.com/my/keys">
            eBay Developers Program
          </External>{" "}
          (joining is free) and create a <strong>Production</strong> keyset: its{" "}
          <strong>App ID (Client ID)</strong> and{" "}
          <strong>Cert ID (Client Secret)</strong> go below. eBay turns it on
          once you subscribe to its{" "}
          <External href="https://developer.ebay.com/marketplace-account-deletion">
            account deletion notifications
          </External>{" "}
          or it exempts you. A Sandbox keyset (with <code>SBX</code> in its IDs)
          reads no real seller.
        </li>
        <li>
          On the keyset’s <strong>User Tokens</strong> page, under{" "}
          <strong>Get a Token from eBay via Your Application</strong>, add an
          eBay redirect URL with OAuth enabled and copy its RuName. The token
          this page shows lasts two hours and isn’t the one to enter.
        </li>
        <li>
          Open this address with your RuName in it, sign in as the seller and
          agree. It asks for the scopes Foundry reads with:{" "}
          <code>commerce.identity.readonly</code> (always),{" "}
          <code>sell.fulfillment.readonly</code> (orders and shipping),{" "}
          <code>sell.payment.dispute</code> (payment disputes),{" "}
          <code>sell.finances</code> (transactions, payouts and funds),{" "}
          <code>commerce.feedback.readonly</code> (feedback),{" "}
          <code>sell.return.read</code>, <code>sell.cancellation.read</code> and{" "}
          <code>sell.inquiry.read</code> (returns, cancellations and inquiries).
          Take out any your keyset isn’t granted: its tables aren’t read, and
          the test says which. Foundry only reads: eBay offers no read-only
          scope for disputes or Finances, but Foundry never changes either.
          <Code what="the address">
            {`https://auth.ebay.com/oauth2/authorize?client_id=${appId}&redirect_uri=YOUR_RUNAME&response_type=code&scope=${EBAY_SCOPES.map(
              (s) =>
                encodeURIComponent(`https://api.ebay.com/oauth/api_scope/${s}`),
            ).join("%20")}`}
          </Code>
        </li>
        <li>
          eBay then opens your redirect URL with <code>code=…</code> in its
          address, good for five minutes. Exchange it as it stands there (up to
          the next <code>&amp;</code>), entering the Cert ID as the password
          curl asks for, and paste the answer’s <code>refresh_token</code> (
          <code>v^1.1#…</code>) below (
          <External href="https://developer.ebay.com/api-docs/static/oauth-authorization-code-grant.html">
            eBay’s guide
          </External>
          ).
          <Code what="the command">
            {`curl https://api.ebay.com/identity/v1/oauth2/token -u '${appId}' -d grant_type=authorization_code -d redirect_uri=YOUR_RUNAME -d 'code=THE_CODE'`}
          </Code>
        </li>
        <li>
          For a seller based in the EU or the UK, eBay’s Finances API answers
          only signed requests. Create a signing key with the{" "}
          <External href="https://developer.ebay.com/api-docs/developer/key-management/overview.html">
            Key Management API
          </External>{" "}
          (<code>ED25519</code>), and enter its private key, which eBay shows
          once, and its JWE under <strong>Signing key</strong>.
        </li>
        <li>
          The refresh token lasts 18 months, and changing the seller’s eBay
          username or password ends it. Then get a new one the same way, and
          edit this connection to enter it with the Cert ID. Foundry never
          stores a buyer’s name, address, email or username.
        </li>
      </ol>
    );
  },
  amazon_seller: () => (
    <ol>
      <li>
        Foundry reads as a private app of your own, which only the Seller
        Central account’s primary user can set up. In Seller Central, open{" "}
        <strong>Apps and Services → Develop Apps</strong>. The first time,
        register as a developer (
        <External href="https://developer-docs.amazon/sp-api/docs/register-as-a-private-developer">
          Amazon’s guide
        </External>
        ): under <strong>Data Access</strong> choose{" "}
        <strong>Private Developer</strong> and tick the roles below. Amazon
        reviews the profile, which can take a few days.
      </li>
      <li>
        Choose <strong>Add new app client</strong>, name it “Helix Foundry”,
        choose the API type <strong>SP API</strong> and give it the roles
        Foundry reads with: <strong>Inventory and Order Tracking</strong>{" "}
        (orders, merchant returns, listings),{" "}
        <strong>Finance and Accounting</strong> (transactions, payouts,
        settlements), <strong>Amazon Fulfillment</strong> (FBA inventory and
        returns), <strong>Product Listing</strong> (listings, catalog items and
        the marketplaces you sell in, which every read starts from) and, for a
        brand owner, <strong>Brand Analytics</strong> (daily sales and traffic).
        For the optional seller feedback and seller performance tables, add{" "}
        <strong>Selling Partner Insights</strong>, and for the optional VAT
        transactions <strong>Tax Invoicing</strong>, the one restricted role:
        Amazon asks why you need it. Tables whose role the app lacks aren’t
        read. Foundry never stores a buyer’s name, address, city or postal code.
      </li>
      <li>
        Under <strong>LWA credentials</strong>, choose <strong>View</strong> and
        copy the client identifier (<code>amzn1.application-oa2-client.…</code>)
        and the client secret (<code>amzn1.oa2-cs.v1.…</code>).
      </li>
      <li>
        Open the app’s menu beside <strong>Edit App</strong>, choose{" "}
        <strong>Authorize</strong>, then <strong>Authorize app</strong>, and
        copy the refresh token (<code>Atzr|…</code>) (
        <External href="https://developer-docs.amazon/sp-api/docs/self-authorization">
          Amazon’s guide
        </External>
        ). A private app has at most 10 self-authorizations. After adding a
        role, authorize the app again and enter the new token.
      </li>
      <li>
        Amazon makes you rotate the client secret every 180 days, under{" "}
        <strong>LWA credentials → View → Rotate secret</strong> (
        <External href="https://developer-docs.amazon/sp-api/docs/rotating-your-apps-lwa-credentials">
          Amazon’s guide
        </External>
        ); the old one stops working seven days later. Edit this connection and
        enter the new secret with the refresh token: the two are entered
        together.
      </li>
      <li>
        Foundry only reads. It keeps the history from the date you choose (two
        years back by default; orders older than two years come from Amazon’s
        archive), but Amazon serves settlement reports for 90 days and
        transactions, payouts and sales and traffic for two years (what earlier
        syncs read before then is kept). Amazon builds about one report a minute
        for an app, so the first sync takes about a minute for each month of
        orders and returns, and each full read builds them all again, settlement
        reports of the last 90 days included. In between, each sync reads the
        orders updated since, the last 30 days of transactions and returns and
        the last 60 days of sales and traffic, whose returns Amazon fills in
        late. Remove the app’s authorization in Seller Central to revoke
        Foundry’s access.
      </li>
      <li>
        Under <strong>Optional tables</strong>, tick the fee breakdowns (each
        fee of each transaction as a row) and the reports you want: FBA fees,
        storage fees, reimbursements, removals, stranded inventory,
        replacements, feedback and seller performance. A monthly report reads
        its last 3 months on each full read (choose up to 18) and keeps the
        months before as first read, so each one ticked adds a few reports, and
        a few minutes, to every full read.
      </li>
      <li>
        The FBA inventory ledger shows each day’s opening stock, movements and
        closing stock by FNSKU, merchant SKU, disposition and the country the
        stock is in, which may be one you don’t sell in. Amazon publishes a day
        up to a few days late, so the newest ones arrive with later syncs. If it
        skips a day between two others, Foundry keeps the ledger as it was and
        reads it again, while the other tables sync.
      </li>
    </ol>
  ),
  snowflake: () => (
    <>
      <p>
        Helix signs in as a user with an RSA key pair (
        <External href="https://docs.snowflake.com/en/user-guide/key-pair-auth">
          Snowflake’s guide
        </External>
        ) and reads through Snowflake’s SQL API. Make the key pair, without a
        passphrase:
      </p>
      <Code>{`openssl genrsa 2048 | openssl pkcs8 -topk8 -nocrypt -out foundry_key.p8
openssl rsa -in foundry_key.p8 -pubout -out foundry_key.pub`}</Code>
      <p>
        Then, as an administrator in a worksheet in{" "}
        <External href="https://app.snowflake.com">Snowsight</External>, make a
        small warehouse that suspends itself, a read-only role and its user,
        pasting the public key without its BEGIN and END lines (dynamic and
        Iceberg tables take grants of their own):
      </p>
      <Code>{`CREATE WAREHOUSE FOUNDRY_XS WAREHOUSE_SIZE = XSMALL
  AUTO_SUSPEND = 60 AUTO_RESUME = TRUE INITIALLY_SUSPENDED = TRUE;
CREATE ROLE FOUNDRY_READER;
GRANT USAGE ON WAREHOUSE FOUNDRY_XS TO ROLE FOUNDRY_READER;
GRANT USAGE ON DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT USAGE ON ALL SCHEMAS IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT USAGE ON FUTURE SCHEMAS IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT SELECT ON ALL TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT SELECT ON FUTURE TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT SELECT ON ALL DYNAMIC TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT SELECT ON FUTURE DYNAMIC TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT SELECT ON ALL ICEBERG TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT SELECT ON FUTURE ICEBERG TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
CREATE USER FOUNDRY TYPE = SERVICE DEFAULT_ROLE = FOUNDRY_READER
  DEFAULT_SECONDARY_ROLES = () DEFAULT_WAREHOUSE = FOUNDRY_XS
  RSA_PUBLIC_KEY = 'MIIBIjANBgkqh…';
GRANT ROLE FOUNDRY_READER TO USER FOUNDRY;`}</Code>
      <p>
        A schema with future grants of its own ignores the database’s: run{" "}
        <code>
          GRANT SELECT ON FUTURE TABLES IN SCHEMA ANALYTICS.&lt;schema&gt; TO
          ROLE FOUNDRY_READER
        </code>{" "}
        there too. Helix reads tables, not views.
      </p>
      <p>
        The account identifier is under the account selector at the bottom left
        › <strong>View account details</strong> (
        <External href="https://docs.snowflake.com/en/user-guide/admin-account-identifier">
          Snowflake’s guide
        </External>
        ): enter it as <code>orgname-account_name</code>, with a hyphen, not the
        dot Data Sharing shows. Paste the private key (
        <code>foundry_key.p8</code>) here. Every read runs on the warehouse and
        spends its credits: a table without a cursor column is read in full, so
        such a connection syncs at most every six hours. Give large tables a
        cursor column, a timestamp or number the application sets on every
        write, to read only their changes. A cursor column needs the table’s
        primary key declared (<code>ALTER TABLE … ADD PRIMARY KEY (ID)</code>),
        and rows deleted since are found when Helix next reads the table in
        full, a day or more after it last did.
      </p>
      {!SELF_HOSTED && EGRESS_IPS.length > 0 && (
        <p>
          If a{" "}
          <External href="https://docs.snowflake.com/en/user-guide/network-policies">
            network policy
          </External>{" "}
          (in Snowsight, <strong>Governance &amp; security</strong> ›{" "}
          <strong>Network policies</strong>) limits the account, allow{" "}
          <HelixAddresses />
        </p>
      )}
    </>
  ),
  oracle: () => (
    <>
      <p>
        Run this as an administrator in the pluggable database Helix reads (by
        its service, such as <code>ORCLPDB1</code>, not the container’s), or as{" "}
        <code>ADMIN</code> in an Autonomous Database, replacing the password and
        the schema:
      </p>
      <Code>{`CREATE USER foundry IDENTIFIED BY "choose-a-password";
GRANT CREATE SESSION TO foundry;
-- 23ai and later: every table of the schema, new ones too
GRANT READ ANY TABLE ON SCHEMA app TO foundry;
-- Before 23ai: each table (run again for new ones)
BEGIN
  FOR t IN (SELECT table_name FROM all_tables WHERE owner = 'APP') LOOP
    EXECUTE IMMEDIATE 'GRANT READ ON APP."' || t.table_name || '" TO foundry';
  END LOOP;
END;
/`}</Code>
      <p>
        <strong>Autonomous Database</strong> connects with TLS and no wallet. On
        its Details page, under Network: next to{" "}
        <External href="https://docs.oracle.com/en/cloud/paas/autonomous-database/adbsa/autonomous-network-access.html">
          Access control list
        </External>
        , click Edit and add Helix’s address as an IP address; then next to{" "}
        <External href="https://docs.oracle.com/en-us/iaas/autonomous-database-serverless/doc/support-tls-mtls-authentication.html">
          Mutual TLS (mTLS) authentication
        </External>
        , click Edit and clear “Require mutual TLS (mTLS) authentication”. Under
        Database connection, choose TLS for TLS authentication: a connection
        string there names the host (
        <code>adb.&lt;region&gt;.oraclecloud.com</code>), the port,{" "}
        <code>1522</code>, and the service, such as{" "}
        <code>app_low.adb.oraclecloud.com</code>.
      </p>
      <p>
        <strong>Your own server</strong> connects over TCPS: give the listener’s
        TCPS port (often <code>2484</code>) and, for a certificate from your own
        CA, paste the CA under Connection options. A certificate{" "}
        <code>orapki</code> makes names no host: give its subject as Server
        certificate DN (<code>orapki wallet display</code> lists it). Without
        TCPS, choose “{noTlsLabel("oracle")}”: the rows aren’t.
      </p>
      <p>
        To read a table’s changes instead of all of it on every sync, name a{" "}
        <code>DATE</code>, <code>TIMESTAMP</code> or <code>NUMBER</code> column
        the application sets on every write (in the database server’s time or
        UTC) under Connection options › Cursor columns. The table needs a
        primary key, and rows deleted since are found when Helix next reads it
        in full, a day or more after it last did. Helix reads tables, not views.
      </p>
      <DatabaseReach />
    </>
  ),
  redshift: (form) => {
    const schema = sqlIdent(
        "postgres",
        (form.kind === "redshift" && form.schema.trim()) || "public",
      ),
      region =
        form.kind === "redshift" ? redshiftEndpoint(form.host)?.region : "";
    return (
      <>
        <p>
          Helix reads one schema of a provisioned cluster or a Serverless
          workgroup over TLS, verified against Amazon’s certificate authorities.
          In the{" "}
          <External href="https://console.aws.amazon.com/redshiftv2/">
            Redshift console
          </External>
          , copy the endpoint from the <strong>General information</strong> of
          your workgroup (<strong>Redshift Serverless</strong> ›{" "}
          <strong>Workgroup configuration</strong>) or cluster (
          <strong>Clusters</strong>) and paste it whole: its port and database
          fill in.
        </p>
        {form.kind === "redshift" && form.access === "password" && (
          <>
            <p>
              Then, as an administrator, in{" "}
              {region ? (
                <External
                  href={`https://${region}.console.aws.amazon.com/sqlworkbench/home`}
                >
                  Query editor v2
                </External>
              ) : (
                "Query editor v2"
              )}{" "}
              or any SQL client, make a user that reads the schema (a password
              needs 8 to 64 characters, with an upper-case letter, a lower-case
              letter and a digit):
            </p>
            <Code>{`CREATE USER foundry_reader PASSWORD 'Choose-a-passw0rd';
GRANT USAGE ON SCHEMA ${schema} TO foundry_reader;
GRANT SELECT ON ALL TABLES IN SCHEMA ${schema} TO foundry_reader;
ALTER DEFAULT PRIVILEGES IN SCHEMA ${schema} GRANT SELECT ON TABLES TO foundry_reader;`}</Code>
          </>
        )}
        <p>
          Helix connects from the internet, so turn on{" "}
          <strong>Publicly accessible</strong> (a workgroup’s{" "}
          <strong>Data access</strong> › <strong>Network and security</strong> ›{" "}
          <strong>Edit</strong>; a cluster’s <strong>Actions</strong> ›{" "}
          <strong>Modify publicly accessible setting</strong>) and, in the{" "}
          <External href="https://console.aws.amazon.com/ec2/">
            EC2 console
          </External>
          , add an inbound rule for port 5439 to its VPC security group from{" "}
          <HelixAddresses cidr />
        </p>
        <p>
          A table without a cursor column is read in full on every sync, which a
          Serverless workgroup bills as compute. Give large tables a cursor
          column (under Advanced), a timestamp, date or integer your application
          sets on every write, to read only their changes. Helix reads in UTC,
          so a timestamp cursor must hold UTC (a <code>timestamptz</code>, or a{" "}
          <code>timestamp</code> written in UTC): one written in local time
          behind UTC misses changes until the next full read. Redshift doesn’t
          enforce keys, but Helix merges changed rows by the table’s primary
          key, so declare one (
          <code>ALTER TABLE orders ADD PRIMARY KEY (id)</code>). Rows deleted
          since are found when Helix next reads the table in full, a day or more
          after it last did.
        </p>
      </>
    );
  },
  databricks: (form) => {
    const sp = form.kind === "databricks" && form.auth === "oauth",
      who = sp ? "<client ID>" : "<your email>",
      catalogs = [
        ...new Set(
          (form.kind === "databricks" ? form.catalogs : "")
            .split(/[\s,]+/)
            .map((c) => c.replace(/`/g, ""))
            .filter(Boolean),
        ),
      ];
    return (
      <>
        <p>
          Helix reads Unity Catalog tables and views through a SQL warehouse’s
          Statement Execution API. As a workspace admin:
        </p>
        {sp ? (
          <ol>
            <li>
              Click your user icon at the top right, then{" "}
              <strong>Settings</strong> › <strong>Identity and access</strong>.
              Next to <strong>Service principals</strong>, click{" "}
              <strong>Manage</strong> › <strong>Add service principal</strong>,
              open the <strong>Service principal</strong> list and choose{" "}
              <strong>
                Add new service principal to account and workspace
              </strong>
              . Name it “Helix Foundry” and click{" "}
              <strong>Add service principal</strong>. Its page opens on{" "}
              <strong>Configurations</strong>, where{" "}
              <strong>Databricks SQL access</strong> is already on; its{" "}
              <strong>Application Id</strong> is the client ID (
              <External href="https://docs.databricks.com/aws/en/admin/users-groups/manage-service-principals">
                Databricks’ guide
              </External>
              ).
            </li>
            <li>
              On its <strong>Secrets</strong> tab, click{" "}
              <strong>Generate secret</strong>, enter a lifetime (at most 730
              days), choose <strong>Other APIs</strong> ›{" "}
              <strong>Add scope</strong> › <code>sql</code>, keep its access at{" "}
              <strong>Read + Restricted query</strong> (Helix only reads), and
              click <strong>Generate</strong>. Copy the secret: it shows only
              once (
              <External href="https://docs.databricks.com/aws/en/dev-tools/auth/oauth-m2m">
                Databricks’ guide
              </External>
              ).
            </li>
          </ol>
        ) : (
          <ol>
            <li>
              Click your user icon at the top right, then{" "}
              <strong>Settings</strong> › <strong>Developer</strong>. Next to{" "}
              <strong>Access tokens</strong>, click <strong>Manage</strong> ›{" "}
              <strong>Generate new token</strong>, name it “Helix Foundry”,
              enter a lifetime, choose <strong>Other APIs</strong> ›{" "}
              <strong>Add scope</strong> › <code>sql</code>, keep its access at{" "}
              <strong>Read + Restricted query</strong>, and click{" "}
              <strong>Generate</strong> (
              <External href="https://docs.databricks.com/aws/en/dev-tools/auth/pat">
                Databricks’ guide
              </External>
              ).
            </li>
            <li>
              The token reads as you, with your grants. For a connection the
              team shares, use a service principal instead.
            </li>
          </ol>
        )}
        <ol start={3}>
          <li>
            In <strong>SQL Warehouses</strong>, open the warehouse that runs the
            reads. Click <strong>Permissions</strong> and give{" "}
            {sp ? "the service principal" : "yourself"} <strong>Can use</strong>
            , unless <strong>All workspace users</strong> already can use it (
            <External href="https://docs.databricks.com/aws/en/security/auth/access-control/">
              Databricks’ guide
            </External>
            ). Its ID is beside its name on <strong>Overview</strong>, and ends
            the <strong>HTTP path</strong> under{" "}
            <strong>Connection details</strong> (paste either).
          </li>
          <li>
            In the SQL editor, grant {sp ? "it" : "yourself"} the catalog’s data
            {sp ? ", naming the service principal by its client ID" : ""}:
          </li>
        </ol>
        <Code>
          {(catalogs.length ? catalogs : ["main"])
            .map(
              (c) => `GRANT USE CATALOG ON CATALOG \`${c}\` TO \`${who}\`;
GRANT USE SCHEMA ON CATALOG \`${c}\` TO \`${who}\`;
GRANT SELECT ON CATALOG \`${c}\` TO \`${who}\`;`,
            )
            .join("\n")}
        </Code>
        <p>
          Grants on the catalog cover the schemas and tables made later too (
          <External href="https://docs.databricks.com/aws/en/data-governance/unity-catalog/manage-privileges/">
            Databricks’ guide
          </External>
          ). Every read runs on the warehouse and spends its DBUs: a table
          without a cursor column is read in full, so such a connection syncs at
          most every six hours, and a stopped warehouse starts for it (a
          serverless one in seconds, a classic one in minutes). Give large
          tables a cursor column, a timestamp or number the application sets on
          every write, to read only their changes. A cursor column needs the
          table’s primary key declared (
          <code>ALTER TABLE … ADD CONSTRAINT … PRIMARY KEY (id)</code>, on NOT
          NULL columns), and rows deleted since are found when Helix next reads
          the table in full, a day or more after it last did.
        </p>
        <p>
          Metric views come as their definitions, in the tables{" "}
          <code>metric_views</code>, <code>metric_view_measures</code> and{" "}
          <code>metric_view_dimensions</code>: how each measure is computed, not
          its values. To read values too, make a view of the metric view at the
          grain you report on (
          <code>
            SELECT day, MEASURE(revenue) AS revenue FROM … GROUP BY day
          </code>
          ), and don’t add one grain’s values up into another’s.
        </p>
        {!SELF_HOSTED && EGRESS_IPS.length > 0 && (
          <p>
            If an IP access list limits the workspace, allow <HelixAddresses />
          </p>
        )}
      </>
    );
  },
  sap_hana: () => (
    <>
      <p>
        In{" "}
        <External href="https://help.sap.com/docs/HANA_CLOUD/9ae9104a46f74a6583ce5182e7fb20cb/98793b872315442c906080aebcf0bb44.html">
          SAP HANA Cloud Central
        </External>{" "}
        (in the SAP BTP cockpit, your subaccount’s Instances and Subscriptions ›
        SAP HANA Cloud › Go to Application), open the instance’s actions menu
        and choose <strong>Copy SQL Endpoint</strong>: paste it as the host (it
        includes port 443). Then choose <strong>Open SQL Console</strong> and,
        as an administrator such as DBADMIN, make a read-only user, replacing
        the schema and password:
      </p>
      <Code>{`CREATE USER FOUNDRY PASSWORD "Choose-a-password1"
  NO FORCE_FIRST_PASSWORD_CHANGE;
ALTER USER FOUNDRY DISABLE PASSWORD LIFETIME;
GRANT SELECT ON SCHEMA SALES TO FOUNDRY;`}</Code>
      <p>
        An HDI container’s schema (a CAP or HANA Cloud app’s) refuses that
        grant: its owner grants it through the container’s API instead, as the
        container’s administrator, replacing the container (
        <External href="https://help.sap.com/docs/hana-cloud-database/sap-hana-cloud-sap-hana-database-deployment-infrastructure-hdi-reference/sap-hdi-container-administration">
          SAP’s guide
        </External>
        ):
      </p>
      <Code>{`CREATE LOCAL TEMPORARY COLUMN TABLE #PRIVILEGES LIKE _SYS_DI.TT_SCHEMA_PRIVILEGES;
INSERT INTO #PRIVILEGES (PRIVILEGE_NAME, PRINCIPAL_SCHEMA_NAME, PRINCIPAL_NAME)
  VALUES ('SELECT', '', 'FOUNDRY');
CALL "<CONTAINER>#DI".GRANT_CONTAINER_SCHEMA_PRIVILEGES(
  #PRIVILEGES, _SYS_DI.T_NO_PARAMETERS, ?, ?, ?);
DROP TABLE #PRIVILEGES;`}</Code>
      <p>
        Grant each schema to read, or leave Schemas blank to read every schema
        the user can (never SAP’s own). Helix reads tables, not views. To read a
        table’s changes instead of all of it on every sync, name a timestamp or
        integer column its application sets on every write (in the server’s time
        or UTC) under Connection options › Cursor columns; the table needs a
        primary key, and rows deleted since are found when Helix next reads it
        in full, a day or more after it last did.
      </p>
      {LOCAL ? (
        <DatabaseReach />
      ) : (
        <p>
          SAP HANA Cloud takes connections only from the addresses its instance
          allows (
          <External href="https://help.sap.com/docs/HANA_CLOUD/9ae9104a46f74a6583ce5182e7fb20cb/0610e4440c7643b48d869a6376ccaecd.html">
            SAP’s guide
          </External>
          ): in SAP HANA Cloud Central, open the instance’s{" "}
          <strong>Manage Configuration</strong>, and under{" "}
          <strong>Connections</strong> choose{" "}
          <strong>
            Allow specific IP addresses and IP ranges (in addition to BTP)
          </strong>{" "}
          and add <HelixAddresses />
        </p>
      )}
      <p>
        For SAP HANA on your own servers, the host is the server’s name and the
        port is the tenant database’s SQL port: <code>3&lt;instance&gt;15</code>{" "}
        for the first tenant, <code>3&lt;instance&gt;41</code> and up for later
        ones (the system database’s <code>SYS_DATABASES.M_SERVICES</code> lists
        them). Helix verifies the server’s certificate: the one SAP HANA makes
        for itself names no host, so give it one for its host name, from a
        public CA or your own pasted under Connection options, or choose No TLS.
      </p>
    </>
  ),
  bigquery: (form) => {
    const project =
      form.kind === "bigquery"
        ? form.project.trim() || keyProject(form.serviceAccountKey)
        : "";
    const inProject = (url: string) =>
      project ? `${url}?project=${encodeURIComponent(project)}` : url;
    return (
      <>
        <p>
          Helix runs read-only queries in the project, billed to it by the bytes
          of the columns they read, and reads tables, not views. A table without
          a cursor column is read in full, so such a connection syncs at most
          every six hours, and a test says how much a full read scans. Give
          large tables a cursor column, a <code>TIMESTAMP</code>,{" "}
          <code>DATETIME</code>, <code>DATE</code> or <code>INT64</code> the
          application sets on every write, to read only their changes: it needs
          the table’s primary key declared (
          <code>
            ALTER TABLE sales.orders ADD PRIMARY KEY (id) NOT ENFORCED
          </code>
          ), and a table partitioned by that column is read only from its recent
          partitions. Rows deleted since are found when Helix next reads the
          table in full, a day or more after it last did.
        </p>
        <ol>
          <li>
            In the{" "}
            <External
              href={inProject(
                "https://console.cloud.google.com/iam-admin/serviceaccounts/create",
              )}
            >
              Google Cloud console
            </External>
            , {project ? "in the project" : "pick the project"} that holds the
            datasets and create a service account (“foundry-reader”). Click{" "}
            <strong>Create and continue</strong>, grant it{" "}
            <strong>BigQuery Job User</strong> on the project, then click{" "}
            <strong>Done</strong>.
          </li>
          <li>
            In{" "}
            <External
              href={inProject("https://console.cloud.google.com/bigquery")}
            >
              BigQuery
            </External>
            ’s Explorer, click <strong>Datasets</strong>, open each dataset to
            read, click <strong>Sharing</strong> › <strong>Permissions</strong>{" "}
            › <strong>Add principal</strong>, enter the service account’s email
            and grant it <strong>BigQuery Data Viewer</strong>. Granted on the
            project instead, it reads every dataset there.
          </li>
          <li>
            Back in{" "}
            <External
              href={inProject(
                "https://console.cloud.google.com/iam-admin/serviceaccounts",
              )}
            >
              Service accounts
            </External>
            , click the account’s email › <strong>Keys</strong> ›{" "}
            <strong>Add key</strong> › <strong>Create new key</strong> ›{" "}
            <strong>JSON</strong>, and paste the file it downloads here. If key
            creation is off (the{" "}
            <code>iam.disableServiceAccountKeyCreation</code> or{" "}
            <code>iam.managed.disableServiceAccountKeyCreation</code> policy,
            enforced by default in organizations made since May 3, 2024), an
            organization policy admin must allow it for this project in{" "}
            <External
              href={inProject(
                "https://console.cloud.google.com/iam-admin/orgpolicies",
              )}
            >
              Organization policies
            </External>
            .
          </li>
          <li>
            If a test says BigQuery’s API is off, turn on the{" "}
            <External
              href={inProject(
                "https://console.cloud.google.com/apis/library/bigquery.googleapis.com",
              )}
            >
              BigQuery API
            </External>{" "}
            for the project.
          </li>
        </ol>
      </>
    );
  },
  clickhouse: () => (
    <>
      <p>
        Helix reads through ClickHouse’s HTTP interface, over HTTPS on port
        8443. On{" "}
        <External href="https://console.clickhouse.cloud">
          ClickHouse Cloud
        </External>
        , select your service, click <strong>Connect</strong> and choose{" "}
        <strong>HTTPS</strong>: paste the URL its <code>curl</code> example
        shows as the host (
        <External href="https://clickhouse.com/docs/cloud/guides/sql-console/gather-connection-details">
          ClickHouse’s guide
        </External>
        ).
      </p>
      <p>
        Then make a read-only user, in the Cloud console’s SQL console or{" "}
        <code>clickhouse-client</code>, replacing the database and password
        (Cloud asks for at least 12 characters, mixing cases, digits and
        symbols):
      </p>
      <Code>{`CREATE USER foundry_reader IDENTIFIED BY 'choose-a-Long-password-1'
  SETTINGS readonly = 2;
GRANT SELECT ON analytics.* TO foundry_reader;`}</Code>
      <p>
        The grant lets it only read. <code>readonly = 2</code> refuses writes
        and lets Helix set how ClickHouse writes its answers, which{" "}
        <code>readonly = 1</code> refuses. A view is read as its query gives it;
        a materialized view’s rows are read from the table it writes to, or,
        without one, from its inner table. A view ClickHouse can’t read, such as
        one over a dropped table, is listed as unavailable.
      </p>
      <p>
        ClickHouse keeps no key unique. A ReplacingMergeTree, Collapsing,
        Summing or Aggregating table is read with <code>FINAL</code>, one row
        per sorting key, which is its key. Any other table is read as it is,
        without a key, unless you name its key columns under Connection options.
        To read a large keyed table’s changes instead of all of it on every
        sync, name a cursor column, a <code>DateTime</code> or number its
        application sets on every write; rows deleted since are found when Helix
        next reads the table in full, a day or more after it last did. Every
        sync wakes an idle Cloud service.
      </p>
      {!LOCAL && (
        <p>
          A server of your own needs its <code>https_port</code> on, with a
          certificate for its host name: paste your CA under Connection options
          if a public one didn’t sign it, or choose No TLS for port 8123, which
          sends the password unencrypted.
        </p>
      )}
      <DatabaseReach />
      {!LOCAL && (
        <p>
          On ClickHouse Cloud, the service’s IP access list is under its{" "}
          <strong>Settings</strong> › <strong>Security</strong>: click{" "}
          <strong>Add IPs</strong> to allow{" "}
          {TEAM ? "this Foundry’s" : "Helix’s"} (
          <External href="https://clickhouse.com/docs/cloud/security/setting-ip-filters">
            ClickHouse’s guide
          </External>
          ).
        </p>
      )}
    </>
  ),
  s3: () => (
    <>
      <p>
        Helix reads Parquet, JSON, JSON Lines and CSV files (plain, gzip, zstd
        or bzip2) from one folder of a bucket, in{" "}
        <External href="https://console.aws.amazon.com/s3/">Amazon S3</External>{" "}
        or another S3 store. Files with the same shape become one table, named
        after their folder or file name. A table with a unique, never-empty{" "}
        <code>id</code> column whose new files sort after the earlier ones
        (date-named, say) reads only its new files; any other table is read
        again whenever its files change.
      </p>
      <p>
        A connection reads up to 10,000 files, 200 tables and{" "}
        {SELF_HOSTED
          ? "100 GiB, and a table up to 4 GiB as stored, 4 GiB uncompressed and 100,000,000 rows, unless your install’s settings say otherwise."
          : "20 GiB, and a table up to 2 GiB as stored, 2 GiB uncompressed and 2,000,000 rows."}{" "}
        A table with a file in Glacier, Deep Archive or an Intelligent-Tiering
        archive tier isn’t read until that file is restored or removed.
      </p>
      {!SELF_HOSTED && (
        <p>
          With an IAM role, Helix assumes it with this workspace’s external ID.
          The role’s trust policy must require that ID: Helix won’t use a role
          that doesn’t, and checks this on every test and sync with an ID that
          must fail, which your CloudTrail shows as a denied AssumeRole.
        </p>
      )}
      <p>
        If the bucket uses a customer-managed key in{" "}
        <External href="https://console.aws.amazon.com/kms">AWS KMS</External>,
        also allow <code>kms:Decrypt</code> on that key. AWS bills your account
        for the requests and for data transferred out of the bucket’s region.
      </p>
      <p>
        For another S3 store, use an access key and set its endpoint under
        Advanced:
      </p>
      <ul>
        <li>
          <External href="https://dash.cloudflare.com/?to=/:account/r2/overview">
            Cloudflare R2
          </External>
          : on the overview, under <strong>Account Details</strong>, click{" "}
          <strong>Manage</strong> next to <strong>API Tokens</strong> and create
          one with <strong>Object Read only</strong>. The endpoint is{" "}
          <code>https://&lt;ACCOUNT_ID&gt;.r2.cloudflarestorage.com</code>, with{" "}
          <code>.eu</code> before <code>.r2</code> for a bucket in the EU (
          <External href="https://developers.cloudflare.com/r2/api/tokens/">
            R2’s guide
          </External>
          ).
        </li>
        <li>
          <External href="https://www.backblaze.com/docs/cloud-storage-create-and-manage-app-keys">
            Backblaze B2
          </External>
          : <strong>Application Keys</strong> ›{" "}
          <strong>Add a New Application Key</strong>, read only, for this
          bucket. The endpoint is{" "}
          <code>https://s3.&lt;region&gt;.backblazeb2.com</code> (
          <External href="https://www.backblaze.com/docs/cloud-storage-call-the-s3-compatible-api">
            Backblaze’s guide
          </External>
          ), and its <code>&lt;region&gt;</code>, such as{" "}
          <code>us-west-004</code>, goes under Advanced › Region.
        </li>
        <li>
          <External href="https://docs.wasabi.com/docs/creating-a-new-access-key">
            Wasabi
          </External>
          : <strong>Access Keys</strong> › <strong>Create Access Key</strong>,
          for a sub-user with a read-only policy, such as{" "}
          <strong>WasabiReadOnlyAccess</strong>, attached. The endpoint is the{" "}
          <External href="https://docs.wasabi.com/docs/what-are-the-service-urls-for-wasabi-s-different-storage-regions">
            service URL of the bucket’s region
          </External>
          , and that region, such as <code>eu-central-1</code>, goes under
          Advanced › Region.
        </li>
        <li>
          MinIO: an access key from its console’s <strong>Access Keys</strong>.
          The endpoint is its S3 API address over HTTPS (not its console’s),
          reachable from Helix.
        </li>
      </ul>
    </>
  ),
  salesforce: (form) => {
    // The org's My Domain origin, once the form holds one (a sandbox's too;
    // the WFE takes a bare host as https), for the step that opens its
    // permission sets.
    const host =
        form.kind === "salesforce"
          ? form.myDomain.trim().replace(/^https:\/\//i, "")
          : "",
      org = /^([a-z0-9-]+\.)+my\.salesforce\.com\/?$/i.test(host)
        ? `https://${host.replace(/\/$/, "")}`
        : "";
    return (
      <ol>
        <li>
          First fill in the org’s <strong>My Domain URL</strong> below, under{" "}
          <strong>Setup → My Domain</strong> and ending in{" "}
          <code>.my.salesforce.com</code>: step 3 then opens your org’s
          permission sets.
        </li>
        <li>
          Make a user for Foundry to read as: in Setup, <strong>Users</strong> →{" "}
          <strong>New User</strong> with the{" "}
          <strong>Salesforce Integration</strong> licence and the{" "}
          <strong>Minimum Access - API Only Integrations</strong> profile. On
          the user’s page, under{" "}
          <strong>Permission Set License Assignments</strong>, click{" "}
          <strong>Edit Assignments</strong> and assign{" "}
          <strong>Salesforce API Integration</strong>: without it the user can’t
          be given access to accounts, contacts or other objects.
        </li>
        <li>
          Give the user a{" "}
          {org ? (
            <External href={`${org}/lightning/setup/PermSets/home`}>
              permission set
            </External>
          ) : (
            "permission set"
          )}{" "}
          with <strong>API Enabled</strong>, and in its{" "}
          <strong>Object Settings</strong>, for each object to sync,{" "}
          <strong>Read</strong>, <strong>View All</strong> where offered, and{" "}
          <strong>Read Access</strong> on its fields: a field the user can’t
          read isn’t synced. Foundry reads exactly what this user can.
        </li>
        <li>
          In Setup, open <strong>External Client App Manager</strong> →{" "}
          <strong>New External Client App</strong>, named “Helix Foundry”, with
          a contact email. Open <strong>API (Enable OAuth Settings)</strong>,
          check <strong>Enable OAuth</strong>, enter any callback URL (such as{" "}
          <code>https://login.salesforce.com/services/oauth2/success</code>;
          this flow doesn’t use it), add the{" "}
          <strong>Manage user data via APIs (api)</strong> scope (Full access
          alone isn’t enough), check{" "}
          <strong>Enable Client Credentials Flow</strong> and confirm, then{" "}
          <strong>Create</strong> (
          <External href="https://help.salesforce.com/s/articleView?id=xcloud.configure_client_credentials_flow_for_external_client_apps.htm&type=5">
            Salesforce’s guide
          </External>
          ).
        </li>
        <li>
          On the app’s <strong>Policies</strong> tab, click{" "}
          <strong>Edit</strong>, and under <strong>OAuth Policies</strong> check{" "}
          <strong>Enable Client Credentials Flow</strong> and set{" "}
          <strong>Run As (Username)</strong> to the user above; save. Then, on
          the <strong>Settings</strong> tab under{" "}
          <strong>OAuth Settings</strong>, click{" "}
          <strong>Consumer Key and Secret</strong> (Salesforce emails you a code
          first, and shows them in a new tab) and paste both below.
        </li>
        <li>
          Foundry only reads: accounts, contacts, leads, opportunities, cases,
          tasks, events, products, quotes and other standard objects, and every
          custom object. It leaves at least 10% of the org’s daily API requests
          to your other integrations.
        </li>
      </ol>
    );
  },
  atlassian: (form) => {
    const site = form.kind === "atlassian" ? atlassianSite(form.site) : "";
    return (
      <ol>
        <li>
          Sign in to Atlassian as the account Foundry should read as, one with
          access to Jira, Confluence or both on the site: best a user of its own
          that can only browse what Foundry should read (an org admin{" "}
          <External href="https://support.atlassian.com/user-management/docs/invite-a-user/">
            invites one
          </External>{" "}
          under Directory › Users), not an Atlassian service account, whose
          tokens are scoped. Jira users need the{" "}
          <strong>Browse users and groups</strong> global permission, which a
          Jira admin grants under Settings › System ›{" "}
          <External href="https://support.atlassian.com/jira-cloud-administration/docs/view-grant-revoke-global-permissions-in-jira/">
            Global permissions
          </External>
          .
        </li>
        <li>
          At{" "}
          <External href="https://id.atlassian.com/manage-profile/security/api-tokens">
            id.atlassian.com → Security → API tokens
          </External>
          , click <strong>Create API token</strong> (not{" "}
          <strong>Create API token with scopes</strong>, which this connection
          can’t use), name it “Helix Foundry” and choose the longest expiry, a
          year: syncs stop when it expires. If your organization blocks API
          tokens, an org admin allows them in Atlassian Administration (
          <External href="https://support.atlassian.com/security-and-access-policies/docs/set-api-token-access">
            Atlassian’s guide
          </External>
          ).
        </li>
        <li>
          Paste the token below with the account’s email and your site (
          <code>https://acme.atlassian.net</code>). Foundry only reads: Jira’s
          projects, issues, comments, links and users, and Confluence’s spaces
          and pages, keeping each page as a document in Pages. To read only
          some, name their keys: a project’s key starts its issues’ keys (ENG in
          ENG-12), listed under{" "}
          {site ? (
            <External href={`https://${site}.atlassian.net/jira/projects`}>
              Projects › View all projects
            </External>
          ) : (
            "Projects › View all projects"
          )}
          ; a space’s key is under its Space settings › Space details.
        </li>
      </ol>
    );
  },
};

// What every sign-in guide ends with: who keeps the sign-in, what stops it,
// and the credential as the alternative, below the button.
function KeptBy({ provider, instead }: { provider: string; instead: string }) {
  return (
    <li>
      {provider} keeps the sign-in, not Foundry: it reads as you, and stops if
      you leave this workspace, until an owner or admin signs it in again.{" "}
      {instead} works instead.
    </li>
  );
}

// Each kind's sign-in: what Helix Foundry asks to read at the provider, and
// what it then reads.
const signInGuides: Record<SignInKind, (installUrl?: string) => ReactNode> = {
  github: (installUrl) => (
    <ol>
      <li>
        Click <strong>Connect with GitHub</strong> and authorize Helix Foundry.
        It reads metadata, issues and pull requests, never code, and can change
        nothing.
      </li>
      <li>
        It reads only where Helix Foundry is installed, and only the
        repositories chosen there. If it isn’t installed on your account or
        organization yet, Foundry asks you to install it next{" "}
        {installUrl ? (
          <External href={installUrl}>on GitHub</External>
        ) : (
          "on GitHub"
        )}
        , where you choose the repositories, and GitHub brings you back to sync
        them. On an organization, an owner installs it; anyone else asks them
        to.
      </li>
      <li>
        Leave <strong>Repositories</strong> blank to read every one chosen
        there, or name some of them to read only those.
      </li>
      <KeptBy provider="GitHub" instead="A personal access token" />
    </ol>
  ),
  linear: () => (
    <ol>
      <li>
        Click <strong>Connect with Linear</strong> and authorize Helix Foundry
        to read your Linear workspace. It reads every team you can see, and can
        change nothing.
      </li>
      <KeptBy provider="Linear" instead="A personal API key" />
    </ol>
  ),
  slack: () => (
    <ol>
      <li>
        Click <strong>Connect with Slack</strong> and allow Helix Foundry in
        your Slack workspace. It reads the channels it is in, their messages and
        people, never direct messages, and posts nothing.
      </li>
      <li>
        Then invite it to each channel to sync, public or private, with{" "}
        <code>/invite @Helix Foundry</code>.
      </li>
      <KeptBy provider="Slack" instead="An app’s bot token" />
    </ol>
  ),
  notion: () => (
    <ol>
      <li>
        Click <strong>Connect with Notion</strong>. At Notion’s screen, choose
        the pages and databases Helix Foundry may read: it reads those and the
        pages under them, and the workspace’s people, and can change nothing.
      </li>
      <li>
        To read other pages later, sign it in again from its page and choose
        them there.
      </li>
      <KeptBy provider="Notion" instead="An internal integration’s secret" />
    </ol>
  ),
  posthog: () => (
    <ol>
      <li>
        For PostHog US Cloud: choose a project when you have several, then click{" "}
        <strong>Connect with PostHog</strong> and authorize Helix Foundry to
        read it. It reads events, persons and groups, and changes nothing.
      </li>
      <li>
        EU Cloud and self-hosted PostHog connect with a personal API key
        instead: choose its region.
      </li>
      <KeptBy provider="PostHog" instead="A personal API key" />
    </ol>
  ),
  calcom: () => (
    <ol>
      <li>
        Click <strong>Connect with Cal.com</strong> and authorize Helix Foundry
        to read your Cal.com account: bookings and their attendees, event types,
        schedules, and teams on a Teams plan. It changes nothing.
      </li>
      <KeptBy provider="Cal.com" instead="An API key" />
    </ol>
  ),
  stripe: () => (
    <ol>
      <li>
        Click <strong>Connect with Stripe</strong> and choose the account to
        connect. Helix Foundry asks for read-only access: customers,
        subscriptions, invoices and payments, never changes.
      </li>
      <KeptBy provider="Stripe" instead="A restricted key" />
    </ol>
  ),
  google: () => (
    <ol>
      <li>
        Click <strong>Connect with Google</strong> and allow Helix Foundry to
        read your Drive and Calendar. Signed in, it reads as you: the files and
        calendars you can see, and each Google Doc, meeting transcript (.vtt
        file), PDF (up to 3 MiB), Google Slides presentation, Google Sheet,
        Excel, Word, text, CSV and XML file (up to 10 MiB) you can open and
        download becomes a document.
      </li>
      <li>
        The directory of your organization’s people needs an admin to sign in;
        for anyone else, that table is left out.
      </li>
      <li>
        If Google says the app is blocked, a Workspace admin trusts Helix
        Foundry in the Admin console’s{" "}
        <External href="https://admin.google.com/ac/owl">API controls</External>{" "}
        › <strong>Manage App Access</strong>: point to it, click{" "}
        <strong>Change access</strong> and choose <strong>Trusted</strong>.
      </li>
      <KeptBy provider="Google" instead="A service account key" />
    </ol>
  ),
  attio: () => (
    <ol>
      <li>
        Click <strong>Connect with Attio</strong>, choose your Attio workspace
        and authorize Helix Foundry to read it: records of every object, lists
        and their entries, notes, tasks and workspace members. It changes
        nothing.
      </li>
      <li>Only an admin of the Attio workspace can authorize it.</li>
      <KeptBy provider="Attio" instead="An access token" />
    </ol>
  ),
  hubspot: () => (
    <ol>
      <li>
        Click <strong>Connect with HubSpot</strong>, choose your HubSpot account
        and authorize Helix Foundry to read it: contacts, companies, deals,
        tickets, activities, products, quotes and custom objects. It changes
        nothing.
      </li>
      <KeptBy provider="HubSpot" instead="A service key" />
    </ol>
  ),
};

/**
 * How connecting by signing in goes, for a kind that offers it, above its
 * Connect button: what Helix Foundry asks to read at the provider, and what
 * it then reads (for GitHub, where it reads and the install a private
 * repository needs; for Google, as the person who signs in). Its credential
 * stays the alternative, below the button.
 */
export function SignInGuide({
  kind,
  installUrl,
}: {
  kind: SignInKind;
  installUrl?: string;
}) {
  return (
    <div className="span2 muted small connection-guide">
      {signInGuides[kind](installUrl)}
    </div>
  );
}

/**
 * The Teams steps of a Microsoft 365 guide: download the Teams package the
 * client ID names, upload it, and add it to each team and private or
 * shared channel to read. Adding it grants the package's resource-specific
 * consent on that team or channel, which a team owner or admin can give.
 */
function TeamsSteps({ clientId }: { clientId: string }) {
  const ready = isClientId(clientId);
  return (
    <>
      <li>
        Download the Teams package of this app, which Foundry builds from its
        client ID. It asks, for each team it is added to, for{" "}
        {TEAMS_RSC.map((name, i) => (
          <span key={name}>
            {i ? (i === TEAMS_RSC.length - 1 ? " and " : ", ") : ""}
            <code>{name}</code>
          </span>
        ))}
        , and posts nothing.
        <span className="connection-guide-action">
          <Button
            icon={Download}
            disabled={!ready}
            onClick={() => {
              const url = URL.createObjectURL(
                new Blob([teamsPackage(clientId) as BlobPart], {
                  type: "application/zip",
                }),
              );
              const a = document.createElement("a");
              a.href = url;
              a.download = TEAMS_PACKAGE_FILE;
              a.click();
              setTimeout(() => URL.revokeObjectURL(url), 0);
            }}
          >
            Download Teams package
          </Button>
          {!ready && <small> Enter the application (client) ID first.</small>}
        </span>
      </li>
      <li>
        Upload it in the{" "}
        <External href="https://admin.teams.microsoft.com/policies/manage-apps">
          Teams admin center
        </External>{" "}
        (Teams apps › Manage apps › Actions › <strong>Upload new app</strong>),
        or in Teams under Apps › Manage your apps ›{" "}
        <strong>Upload a custom app</strong> where your organization allows it.
      </li>
      <li>
        Add <strong>{TEAMS_APP_NAME}</strong> to each team to read (the team’s
        ••• › Manage team › Apps), and to each private or shared channel to read
        in it (the channel’s ••• › Manage channel › Apps: select it and click{" "}
        <strong>Add</strong>). Test the connection to see which teams and
        channels it is in.
      </li>
      <li>
        Adding it grants its permissions only where your organization lets team
        owners consent for apps: if the test says the app isn’t in a team it was
        added to, a Global Administrator allows group owner consent for it in
        the Microsoft Entra admin center (Enterprise apps › Consent and
        permissions › User consent settings;{" "}
        <External href="https://learn.microsoft.com/en-us/microsoftteams/platform/graph-api/rsc/resource-specific-consent">
          Microsoft’s guide
        </External>
        ).
      </li>
    </>
  );
}

/**
 * What turning Teams on asks of a Microsoft 365 connection made without it,
 * shown while editing one with Teams on: the permission to list the teams,
 * then the Teams package's steps.
 */
export function TeamsGuide({ clientId }: { clientId: string }) {
  return (
    <div className="span2 muted small connection-guide">
      <ol>
        <li>
          In the app registration’s <strong>API permissions</strong>, add the
          Microsoft Graph application permission <code>Team.ReadBasic.All</code>{" "}
          and grant admin consent.
        </li>
        <TeamsSteps clientId={clientId} />
      </ol>
    </div>
  );
}

// A name as an identifier in the engine's SQL, always quoted (blank stays
// blank), so a hyphen, a space or a reserved word such as user or order can't
// break the SQL and PostgreSQL keeps its case (the backend looks a publication
// up by its name as typed): double quotes for PostgreSQL and Redshift,
// backticks for MySQL, brackets for SQL Server.
export const sqlIdent = (kind: SqlForm["kind"], name: string) =>
  name === ""
    ? name
    : kind === "mysql"
      ? `\`${name.replaceAll("`", "``")}\``
      : kind === "sqlserver"
        ? `[${name.replaceAll("]", "]]")}]`
        : `"${name.replaceAll('"', '""')}"`;

// What a database guide's SQL reads of the form: its engine, host, database,
// schema and PostgreSQL's publication as typed (placeholders while blank) and
// quoted as the engine's identifiers, and whether change data capture is on.
type SqlForm = {
  kind: "postgres" | "mysql" | "sqlserver";
  host: string;
  database: string;
  schema: string;
  cdc: boolean;
  publication: string;
};
const sqlForm = (form: ConnectionForm, database = "app"): SqlForm =>
  form.kind === "postgres" || form.kind === "mysql" || form.kind === "sqlserver"
    ? {
        kind: form.kind,
        host: form.host,
        database: sqlIdent(form.kind, form.database.trim() || database),
        schema: sqlIdent(
          form.kind,
          form.schema.trim() || DATABASE_DEFAULTS[form.kind].schema || "",
        ),
        cdc: form.cdc,
        publication: sqlIdent(
          form.kind,
          form.publication.trim() || "helix_foundry",
        ),
      }
    : {
        kind: "postgres",
        host: "",
        database,
        schema: "public",
        cdc: false,
        publication: "helix_foundry",
      };

// Whether a SQL Server host is an Azure SQL Database server
// (<server>.database.windows.net and its national clouds' names), which
// takes contained users and no USE; a Managed Instance's has its DNS zone
// too (<instance>.public.<zone>.database.windows.net).
const azureSqlDatabase = (host: string) =>
  /^[a-z0-9-]+\.database\.(windows\.net|usgovcloudapi\.net|chinacloudapi\.cn)\.?$/.test(
    host.trim().toLowerCase(),
  );

// A Managed Instance's public endpoint, which takes port 3342.
const azureManagedInstance = (host: string) =>
  /^[a-z0-9-]+\.public\.[a-z0-9]+\.database\.(windows\.net|usgovcloudapi\.net|chinacloudapi\.cn)\.?$/.test(
    host.trim().toLowerCase(),
  );

// An RDS for SQL Server endpoint, whose certificate Amazon's RDS CA signs.
const rdsSqlServer = (host: string) =>
  /\.rds\.amazonaws\.com$/.test(host.trim().toLowerCase());

// A read-only user's SQL, in the engine's words, for the database (and
// PostgreSQL's schema) named: PostgreSQL's default privileges cover tables
// made later, and with change data capture MySQL's user may read the
// binary log.
const readOnlyUser = (f: SqlForm, password = "choose-a-password") =>
  f.kind === "mysql"
    ? `CREATE USER 'foundry'@'%' IDENTIFIED BY '${password}';
GRANT SELECT ON ${f.database}.* TO 'foundry'@'%';${
        f.cdc
          ? `
GRANT REPLICATION SLAVE, REPLICATION CLIENT ON *.* TO 'foundry'@'%';`
          : ""
      }`
    : `CREATE ROLE foundry_readonly LOGIN PASSWORD '${password}';
GRANT CONNECT ON DATABASE ${f.database} TO foundry_readonly;
GRANT USAGE ON SCHEMA ${f.schema} TO foundry_readonly;
GRANT SELECT ON ALL TABLES IN SCHEMA ${f.schema} TO foundry_readonly;
-- As the role that creates the schema's tables, so later ones are read too:
ALTER DEFAULT PRIVILEGES IN SCHEMA ${f.schema} GRANT SELECT ON TABLES TO foundry_readonly;`;

/**
 * What PostgreSQL's change data capture needs beyond the read-only user:
 * logical decoding (`wal`, the service's way to turn it on), the right to
 * replicate (`replication`, the SQL that grants it) and the publication,
 * made by the tables' owner; then a cap on the WAL a stopped connection
 * keeps, as a lost slot only costs a full read.
 */
function PostgresLog({
  form,
  wal = (
    <>
      Set <code>wal_level = logical</code> and restart the server.
    </>
  ),
  replication = "ALTER ROLE foundry_readonly WITH REPLICATION;",
}: {
  form: SqlForm;
  wal?: ReactNode;
  // Empty where the service grants it with the role (PlanetScale).
  replication?: string;
}) {
  return (
    <>
      <p>
        Change data capture reads the write-ahead log. {wal} Then let the user
        replicate and, as the tables’ owner, publish the tables to sync:
      </p>
      <Code>
        {[
          replication,
          `CREATE PUBLICATION ${form.publication} FOR TABLE ${form.schema}.orders, ${form.schema}.customers;`,
        ]
          .filter(Boolean)
          .join("\n")}
      </Code>
      <p>
        Cap the log a stopped connection keeps with{" "}
        <code>max_slot_wal_keep_size</code> (such as <code>50GB</code>): if
        Helix falls further behind, it reads the tables in full again.
      </p>
    </>
  );
}

/**
 * PlanetScale's steps (a host on psdb.cloud), from its docs, by the engine
 * the card chose (a connection's host alone can't tell Neki from Postgres).
 * Its roles and passwords are made in its dashboard, and its certificates
 * come from a public CA.
 */
function PlanetScaleSteps({
  form,
  engine,
}: {
  form: SqlForm;
  engine?: string;
}) {
  const dashboard = (
    <External href="https://app.planetscale.com">PlanetScale</External>
  );
  const tls = (
    <li>
      PlanetScale requires TLS with a certificate from a public CA: leave the CA
      certificate empty.
    </li>
  );
  const reach = (
    <li>
      If the database only accepts known addresses, allow{" "}
      <HelixAddresses cidr />
    </li>
  );
  if (form.kind === "mysql")
    return (
      <ol>
        <li>
          PlanetScale makes no users in SQL. On the database’s page at{" "}
          {dashboard}, open <strong>Settings</strong> ›{" "}
          <strong>Passwords</strong> and click <strong>New password</strong>:
          name it “Helix Foundry”, choose the branch and the{" "}
          <strong>Read-only</strong> role, and click{" "}
          <strong>Generate password</strong> (
          <External href="https://planetscale.com/docs/vitess/security/password-roles">
            PlanetScale’s guide
          </External>
          ). The <strong>Connect</strong> button makes administrator passwords:
          don’t use it.
        </li>
        <li>
          Copy the host, username and password it shows (the password only once)
          and the database’s name.
        </li>
        {tls}
        {form.cdc && (
          <li>
            Change data capture follows PlanetScale’s change stream (VStream),
            which needs nothing set up.
          </li>
        )}
        {reach}
      </ol>
    );
  if (engine === "neki")
    return (
      <ol>
        <li>
          Neki is in PlanetScale’s Platform Preview. On the database’s page at{" "}
          {dashboard}, open <strong>Settings</strong> › <strong>Roles</strong>{" "}
          and click <strong>New role</strong>: name it “Helix Foundry”, choose
          the branch and give it <code>pg_read_all_data</code> (
          <External href="https://planetscale.com/docs/neki/connecting/roles">
            PlanetScale’s guide
          </External>
          ).
        </li>
        <li>
          Copy the host and password from its <strong>Connect</strong> page, and
          the username exactly as it shows it (with any router group suffix);
          the port is <code>5432</code> and the database <code>postgres</code>.
        </li>
        {tls}
        {form.cdc && (
          <li>
            PlanetScale doesn’t document logical replication for Neki yet: leave
            change data capture off, and each sync reads the tables in full.
          </li>
        )}
        {reach}
      </ol>
    );
  return (
    <ol>
      <li>
        On the database’s page at {dashboard}, open <strong>Settings</strong> ›{" "}
        <strong>Roles</strong> and click <strong>New role</strong>: name it
        “Helix Foundry”, choose the branch and give it{" "}
        <code>pg_read_all_data</code>
        {form.cdc && (
          <>
            , with <strong>Replication</strong> on
          </>
        )}{" "}
        (
        <External href="https://planetscale.com/docs/postgres/connecting/roles">
          PlanetScale’s guide
        </External>
        ).
      </li>
      <li>
        Copy the host (<code>….horizon.psdb.cloud</code>), the username (the
        role, a dot and the branch’s id, such as{" "}
        <code>foundry.abcdefghijkl</code>) and the password, shown once. Use
        port <code>5432</code>: <code>6432</code> is PgBouncer, in transaction
        mode, which doesn’t keep the prepared statements a sync reads with.
      </li>
      {tls}
      {form.cdc && (
        <li>
          <PostgresLog
            form={form}
            wal={
              <>
                In the cluster’s <strong>Parameters</strong>, set{" "}
                <code>wal_level</code> to <code>logical</code>, and{" "}
                <code>max_replication_slots</code> and{" "}
                <code>max_wal_senders</code> to twice its replicas (
                <External href="https://planetscale.com/docs/postgres/integrations/logical-cdc">
                  PlanetScale’s guide
                </External>
                ).
              </>
            }
            replication=""
          />
        </li>
      )}
      {reach}
    </ol>
  );
}

// Each hosted service's steps, from its own docs (console labels as they
// read): the read-only user, where the host and port are, letting Helix's
// addresses in, what its TLS needs of the form and, with change data
// capture on, how the service turns on its log.
const providerGuides: Record<
  DatabaseProvider,
  (form: SqlForm, engine?: string) => ReactNode
> = {
  planetscale: (form, engine) => (
    <PlanetScaleSteps form={form} engine={engine} />
  ),
  supabase: (form) => (
    <ol>
      <li>
        In the project’s{" "}
        <External href="https://supabase.com/dashboard/project/_/sql/new">
          SQL Editor
        </External>
        , make a read-only role. Supabase turns on row-level security, whose
        policies hide rows from a role without a word, so the last line lets
        this one read past them (
        <External href="https://supabase.com/docs/guides/database/postgres/row-level-security#bypassing-row-level-security">
          Supabase’s guide
        </External>
        ); Helix doesn’t sync a table whose rows may be hidden from it:
        <Code>{`${readOnlyUser(form)}
ALTER ROLE foundry_readonly WITH BYPASSRLS;`}</Code>
      </li>
      {form.cdc ? (
        <>
          <li>
            Change data capture needs a direct connection: Supabase’s poolers
            can’t replicate (
            <External href="https://supabase.com/docs/guides/database/postgres/setup-replication-external">
              Supabase’s guide
            </External>
            ). Click <strong>Connect</strong> at the top of the project and copy
            the <strong>Direct connection</strong> host (
            <code>db.&lt;project-ref&gt;.supabase.co</code>) and port{" "}
            <code>5432</code>; the database is <code>postgres</code> and the
            username the role alone. It answers over IPv6 only unless the
            project has the IPv4 add-on.
          </li>
          <li>
            <PostgresLog
              form={form}
              wal={<>Supabase has logical decoding on.</>}
            />
          </li>
        </>
      ) : (
        <>
          <li>
            Click <strong>Connect</strong> at the top of the project and choose{" "}
            <strong>Session pooler</strong>. Copy its host (
            <code>aws-….pooler.supabase.com</code>) and port <code>5432</code>;
            the database is <code>postgres</code>. On the pooler the username is
            the role, a dot and the project ref (the dialog shows{" "}
            <code>postgres.&lt;project-ref&gt;</code>): enter{" "}
            <code>foundry_readonly.&lt;project-ref&gt;</code>.
          </li>
          <li>
            The session pooler suits Helix, which connects for each sync and
            reads each table in one long transaction. Not the transaction pooler
            (port <code>6543</code>): it doesn’t keep the prepared statements a
            sync reads with. The direct host (
            <code>db.&lt;project-ref&gt;.supabase.co</code>, the role alone as
            the username) works where the project has the IPv4 add-on; without
            it, it answers over IPv6 only.
          </li>
        </>
      )}
      <li>
        Supabase signs its certificates with its own CA. In{" "}
        <External href="https://supabase.com/dashboard/project/_/database/settings">
          Database Settings
        </External>{" "}
        › <strong>SSL Configuration</strong>, click{" "}
        <strong>Download certificate</strong> and paste it under Connection
        options › CA certificate. You can turn on{" "}
        <strong>Enforce SSL on incoming connections</strong> there too (
        <External href="https://supabase.com/docs/guides/platform/ssl-enforcement">
          Supabase’s guide
        </External>
        ).
      </li>
      <li>
        If the project has <strong>Network Restrictions</strong> (
        <External href="https://supabase.com/dashboard/project/_/database/settings">
          Database Settings
        </External>
        ), allow <HelixAddresses cidr />
      </li>
    </ol>
  ),
  neon: (form) => (
    <ol>
      <li>
        In the{" "}
        <External href="https://console.neon.tech">Neon Console</External>, open
        the <strong>SQL Editor</strong> and, on the branch and database to
        import, make a read-only role. Neon refuses a password of under 60 bits
        of entropy: use 12 or more mixed characters.
        <Code>{readOnlyUser(form, "Choose-a-l0ng-Passw0rd")}</Code>
      </li>
      <li>
        Click <strong>Connect</strong> on the project’s dashboard, choose the
        branch, database and role, and turn <strong>Connection pooling</strong>{" "}
        off. Copy the host (<code>ep-….neon.tech</code>, without{" "}
        <code>-pooler</code>): a sync reads each table in one long transaction,
        which Neon advises a direct connection for
        {form.cdc ? ", and the pooler can’t replicate" : ""}.
      </li>
      {form.cdc && (
        <li>
          <PostgresLog
            form={form}
            wal={
              <>
                In the project’s <strong>Settings</strong> ›{" "}
                <strong>Postgres</strong> › <strong>Logical replication</strong>
                , click <strong>Enable</strong>; roles made in SQL lack
                REPLICATION until granted it (
                <External href="https://neon.com/docs/guides/logical-replication-neon">
                  Neon’s guide
                </External>
                ).
              </>
            }
          />
        </li>
      )}
      <li>
        Neon requires TLS, with a certificate from a public CA Helix trusts:
        leave Encryption as it is, with no CA certificate.
      </li>
      <li>
        If the project allows only listed addresses (
        <strong>Settings › Networking › Public internet access</strong>, then{" "}
        <strong>Save changes</strong>;{" "}
        <External href="https://neon.com/docs/introduction/ip-allow">
          Neon’s guide
        </External>
        ), add <HelixAddresses />
      </li>
    </ol>
  ),
  rds: (form) => (
    <ol>
      <li>
        Connect as the master user and make a read-only user:
        <Code>{readOnlyUser(form)}</Code>
      </li>
      <li>
        In the{" "}
        <External href="https://console.aws.amazon.com/rds/">
          RDS console
        </External>
        , open the database’s <strong>Connectivity &amp; security</strong> tab
        and copy its <strong>Endpoint</strong> and <strong>Port</strong>. An
        Aurora cluster has a writer endpoint (<code>….cluster-…</code>) and a
        reader endpoint (<code>….cluster-ro-…</code>);{" "}
        {form.cdc
          ? "change data capture needs the writer’s, as only the writer keeps the log."
          : "either reads the same data."}
      </li>
      {form.cdc && form.kind === "postgres" && (
        <li>
          <PostgresLog
            form={form}
            wal={
              <>
                In the DB parameter group (DB cluster parameter group on
                Aurora), set <code>rds.logical_replication</code> to{" "}
                <code>1</code> and reboot (
                <External href="https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/PostgreSQL.Concepts.General.FeatureSupport.LogicalReplication.html">
                  Amazon’s guide
                </External>
                ).
              </>
            }
            replication="GRANT rds_replication TO foundry_readonly;"
          />
        </li>
      )}
      {form.cdc && form.kind === "mysql" && (
        <li>
          Change data capture reads the binary log. On RDS for MySQL, automated
          backups turn it on; on Aurora, set <code>binlog_format</code> to{" "}
          <code>ROW</code> in the DB cluster parameter group and reboot the
          writer (
          <External href="https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/USER_LogAccess.MySQL.BinaryFormat.html">
            Amazon’s guide
          </External>
          ). Keep <code>binlog_format</code> <code>ROW</code> and{" "}
          <code>binlog_row_image</code> <code>FULL</code>, and keep the log a
          day:
          <Code>{`CALL mysql.rds_set_configuration('binlog retention hours', 24);`}</Code>
        </li>
      )}
      <li>
        It must be reachable from the internet: <strong>Public access</strong>{" "}
        on (Modify › Connectivity › Additional configuration), in subnets with
        an internet gateway.
      </li>
      <li>
        Under <strong>VPC security groups</strong>, open its group in the{" "}
        <External href="https://console.aws.amazon.com/ec2/">
          EC2 console
        </External>
        , then <strong>Inbound rules › Edit inbound rules › Add rule</strong>,
        with Type{" "}
        <strong>
          {form.kind === "postgres" ? "PostgreSQL" : "MYSQL/Aurora"}
        </strong>{" "}
        and Source <strong>Custom</strong>, then <strong>Save rules</strong>.
        Allow <HelixAddresses cidr />
      </li>
      <li>
        RDS signs its certificates with Amazon’s RDS CA. Download{" "}
        <External href={rdsBundleUrl(form.host)}>
          {rdsBundleUrl(form.host).includes("/global/")
            ? "the RDS CA bundle"
            : "your region’s RDS CA bundle"}
        </External>{" "}
        and paste it under Connection options › CA certificate. An RDS Proxy
        endpoint has a public certificate and needs none.
      </li>
    </ol>
  ),
  cloudsql: (form) => (
    <ol>
      <li>
        Connect as the{" "}
        <code>{form.kind === "postgres" ? "postgres" : "root"}</code> user and
        make a read-only user:
        <Code>{readOnlyUser(form)}</Code>
      </li>
      {form.cdc && form.kind === "postgres" && (
        <li>
          <PostgresLog
            form={form}
            wal={
              <>
                Set the instance’s <code>cloudsql.logical_decoding</code> flag
                to <code>on</code> (
                <External href="https://docs.cloud.google.com/sql/docs/postgres/replication/configure-logical-replication">
                  Google’s guide
                </External>
                ).
              </>
            }
          />
        </li>
      )}
      {form.cdc && form.kind === "mysql" && (
        <li>
          Change data capture reads the binary log, which Cloud SQL keeps with
          point-in-time recovery: edit the instance, and under{" "}
          <strong>Data Protection</strong> check{" "}
          <strong>point-in-time recovery</strong> (
          <External href="https://docs.cloud.google.com/sql/docs/mysql/backup-recovery/configure-pitr">
            Google’s guide
          </External>
          ).
        </li>
      )}
      <li>
        The host is the instance’s public IP address, on its Overview page in{" "}
        <External href="https://console.cloud.google.com/sql">
          Cloud SQL
        </External>
        . In its <strong>Connections › Networking</strong>, check{" "}
        <strong>Public IP</strong>, click <strong>Add network</strong> and name
        it “Helix Foundry”, then click <strong>Done</strong> and{" "}
        <strong>Save</strong>. Its <strong>Network</strong>:{" "}
        <HelixAddresses cidr />
      </li>
      <li>
        Encryption: Helix verifies that the server’s certificate names the host
        it connects to. A Cloud SQL certificate names the instance, not its IP
        address, so a connection by IP can’t be verified. To verify it, put the
        instance on a{" "}
        <External
          href={`https://docs.cloud.google.com/sql/docs/${form.kind === "postgres" ? "postgres" : "mysql"}/customer-managed-ca`}
        >
          customer-managed CA
        </External>{" "}
        with a{" "}
        <External
          href={`https://docs.cloud.google.com/sql/docs/${form.kind === "postgres" ? "postgres" : "mysql"}/custom-dns-name`}
        >
          custom DNS name
        </External>{" "}
        of yours that resolves to its public IP
        {form.kind === "mysql" ? " (MySQL 8.0.30 or later)" : ""}, enter that
        name as the host and paste your CA under Connection options. Otherwise
        the only way in is No TLS under Connection options, with the instance’s
        SSL mode (<strong>Connections › Security</strong>) allowing unencrypted
        traffic, and the data then crosses the internet unencrypted.
      </li>
    </ol>
  ),
  azure: (form) => (
    <ol>
      <li>
        Connect as the server’s administrator and make a read-only user:
        <Code>{readOnlyUser(form)}</Code>
      </li>
      {form.cdc && form.kind === "postgres" && (
        <li>
          <PostgresLog
            form={form}
            wal={
              <>
                Under the server’s <strong>Settings</strong> ›{" "}
                <strong>Server parameters</strong>, set <code>wal_level</code>{" "}
                to <code>logical</code>, save and restart it (
                <External href="https://learn.microsoft.com/en-us/azure/postgresql/flexible-server/concepts-logical">
                  Microsoft’s guide
                </External>
                ).
              </>
            }
          />
        </li>
      )}
      {form.cdc && form.kind === "mysql" && (
        <li>
          Change data capture reads the binary log: under the server’s{" "}
          <strong>Settings</strong> › <strong>Server parameters</strong>, set{" "}
          <code>binlog_expire_logs_seconds</code> to <code>86400</code> or more,
          and keep <code>binlog_row_image</code> <code>FULL</code> (
          <External href="https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-server-parameters">
            Microsoft’s guide
          </External>
          ).
        </li>
      )}
      <li>
        The host is the <strong>Server name</strong> on the server’s Overview in
        the <External href="https://portal.azure.com/">Azure portal</External> (
        <code>
          ….{form.kind === "postgres" ? "postgres" : "mysql"}
          .database.azure.com
        </code>
        ), and the username the user alone.
      </li>
      <li>
        Under <strong>Settings › Networking</strong>, with public access
        (allowed IP addresses), add a firewall rule per address, the address
        both its <strong>Start IP address</strong> and{" "}
        <strong>End IP address</strong>, then click <strong>Save</strong> (
        <External
          href={
            form.kind === "postgres"
              ? "https://learn.microsoft.com/en-us/azure/postgresql/network/how-to-networking-servers-deployed-public-access-add-firewall-rules"
              : "https://learn.microsoft.com/en-us/azure/mysql/security/security-how-to-manage-firewall-portal"
          }
        >
          Microsoft’s guide
        </External>
        ). The addresses: <HelixAddresses />
      </li>
      <li>
        Azure requires TLS, with certificates from public roots (DigiCert Global
        Root G2, Microsoft RSA Root CA 2017) that Helix trusts: leave Encryption
        as it is, with no CA certificate.
      </li>
    </ol>
  ),
};

/**
 * A form's steps: for PostgreSQL and MySQL on a hosted service
 * (`provider`), that service's; else its kind's own.
 */
export function ConnectionGuide({
  form,
  provider,
  engine,
}: {
  form: ConnectionForm;
  provider?: DatabaseProvider;
  // The card's engine, where one kind has two (PlanetScale's Neki).
  engine?: string;
}) {
  return (
    <div className="span2 muted small connection-guide">
      {provider && (form.kind === "postgres" || form.kind === "mysql")
        ? providerGuides[provider](
            sqlForm(form, providerPlaceholders(provider, engine).database),
            engine,
          )
        : guides[form.kind](form)}
    </div>
  );
}
