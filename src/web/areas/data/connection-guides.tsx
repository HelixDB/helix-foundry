import type { ReactNode } from "react";
import { Copy, Download } from "lucide-react";
import { LOCAL } from "../../../shared/deployment";
import { Button } from "../../kit";
import { useWorkspace } from "../../ui";
import {
  noTlsLabel,
  rdsBundleUrl,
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
// (S3's policies to paste sit with its role and key fields).
// Adapted from helix-foundry's connection-guides.tsx for Helix Cloud: syncs
// are snapshots run from Helix's network, so there is no replication setup.

const External = ({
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
  const { notify } = useWorkspace();
  if (LOCAL) return <>this computer’s public IP address{end}</>;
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
      <Button
        size="sm"
        variant="ghost"
        icon={Copy}
        onClick={() =>
          navigator.clipboard
            .writeText(shown.join(", "))
            .then(() => notify("Copied Helix’s addresses."))
            .catch(() => notify("Couldn’t copy the addresses.", true))
        }
      >
        Copy
      </Button>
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
      Open{" "}
      <External href="https://api.slack.com/apps">your apps in Slack</External>,
      click <strong>Create New App</strong> and choose{" "}
      <strong>From scratch</strong>. Name it “Helix Foundry” and pick your
      workspace.
    </li>
    <li>
      Under <strong>OAuth &amp; Permissions</strong>, add the Bot Token Scopes{" "}
      <code>channels:read</code> and <code>channels:history</code> for public
      channels, <code>groups:read</code> and <code>groups:history</code> for
      private ones, and <code>users:read</code> and{" "}
      <code>users:read.email</code> to name people.
    </li>
    <li>
      Click <strong>Install to Workspace</strong>, copy the{" "}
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
        Name it “Helix Foundry”, then set <strong>Read</strong> for the objects
        you want (for example Customers, Products, Subscriptions, Invoices,
        Charges, Payment Intents, Disputes, Payouts, Balance). Leave everything
        else as <strong>None</strong>.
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
          Give it the <strong>Query</strong> and <strong>Project</strong> read
          scopes only, limited to the project you want to import.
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
  github: () => (
    <ol>
      <li>
        Open{" "}
        <External href="https://github.com/settings/personal-access-tokens/new">
          Fine-grained tokens in GitHub
        </External>{" "}
        and name it “Helix Foundry”. For an organization’s repositories, choose
        the organization as the resource owner; it may need to approve the
        token.
      </li>
      <li>
        Choose the repositories to import, then set <strong>Issues</strong> and{" "}
        <strong>Pull requests</strong> to <strong>Read-only</strong>. Leave
        everything else as it is.
      </li>
      <li>
        Click <strong>Generate token</strong>, copy the{" "}
        <code>github_pat_…</code> value, and paste it below. A classic token (
        <code>ghp_…</code>) with the <code>repo</code> scope works too.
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
        <strong>Read</strong> access.
      </li>
      <li>
        Copy the <code>lin_api_…</code> key and paste it below. It reads every
        team you can see in Linear.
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
        In{" "}
        <External href="https://app.databuddy.cc">
          your Databuddy dashboard
        </External>
        , open <strong>Organization settings → API keys</strong> and create a
        key named “Helix Foundry” with the <strong>read:data</strong> scope, for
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
        click <strong>Create service key</strong> (or create a{" "}
        <External href="https://developers.hubspot.com/docs/apps/legacy-apps/private-apps/overview">
          private app
        </External>
        ). Only a super admin can.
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
  granola: () => (
    <ol>
      <li>
        In the Granola desktop app, open{" "}
        <strong>Settings → Connectors → API keys</strong> and click{" "}
        <strong>Create new key</strong>. API keys come with{" "}
        <External href="https://docs.granola.ai/help-center/sharing/integrations/granola-api">
          Granola Business and Enterprise
        </External>
        .
      </li>
      <li>
        Choose the <strong>Personal notes</strong> scope, and{" "}
        <strong>Public notes</strong> too for notes shared with your team, then
        click <strong>Generate API Key</strong>.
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
        Open{" "}
        <External href="https://www.notion.so/profile/integrations">
          Integrations in Notion
        </External>
        , click <strong>New integration</strong> and make an{" "}
        <strong>Internal</strong> one named “Helix Foundry” for your workspace.
      </li>
      <li>
        Under <strong>Capabilities</strong>, keep <strong>Read content</strong>{" "}
        only, and choose{" "}
        <strong>Read user information including email addresses</strong>.
      </li>
      <li>
        Copy the <strong>Internal Integration Secret</strong> (
        <code>ntn_…</code>) and paste it below.
      </li>
      <li>
        Share each page or database to sync with it, from its{" "}
        <strong>•••</strong> menu › <strong>Connections</strong>. Sharing a page
        shares the pages under it.
      </li>
    </ol>
  ),
  google: () => (
    <ol>
      <li>
        In the{" "}
        <External href="https://console.cloud.google.com/iam-admin/serviceaccounts">
          Google Cloud console
        </External>
        , create a service account and add a JSON key under its{" "}
        <strong>Keys</strong>. In its project, enable the Google Drive API,
        Google Calendar API and Admin SDK API.
      </li>
      <li>
        In the{" "}
        <External href="https://admin.google.com">Admin console</External>, open
        Security › Access and data control › API controls ›{" "}
        <strong>Manage domain-wide delegation</strong> and add the service
        account’s client ID with these scopes:
        <pre>
          {[
            "https://www.googleapis.com/auth/drive.readonly",
            "https://www.googleapis.com/auth/calendar.readonly",
            "https://www.googleapis.com/auth/admin.directory.user.readonly",
          ].join(",")}
        </pre>
      </li>
      <li>
        Paste the JSON key below, and an admin’s email as Acts as. Foundry reads
        Drive and Calendar as that user, and each Google Doc, meeting transcript
        (.vtt file) and PDF (up to 3 MiB) they can open and download becomes a
        document.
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
        <code>Sites.Read.All</code>, <code>Files.Read.All</code>,{" "}
        <code>User.Read.All</code> and <code>GroupMember.Read.All</code>
        {form.kind === "microsoft365" && form.teams && (
          <>
            , and for Teams <code>Team.ReadBasic.All</code> (it lists the teams’
            names only)
          </>
        )}
        . Then click <strong>Grant admin consent for</strong> your organization
        (a Global or Privileged Role Administrator can). To read only some
        sites, add <code>Sites.Selected</code> in place of{" "}
        <code>Sites.Read.All</code>, grant the app read access to each site, and
        list them below.
      </li>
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
  powerbi: () => (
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
        <strong>Value</strong> (shown once) into Client secret value.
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
        In each workspace to read, click <strong>Manage access</strong> ›{" "}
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
  postgres: () => (
    <>
      <p>Run this as an administrator, replacing the database and password:</p>
      <pre>{`CREATE ROLE foundry_readonly LOGIN PASSWORD 'choose-a-password';
GRANT CONNECT ON DATABASE app TO foundry_readonly;
GRANT USAGE ON SCHEMA public TO foundry_readonly;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO foundry_readonly;`}</pre>
      <DatabaseReach />
    </>
  ),
  mysql: () => (
    <>
      <p>Run this as an administrator, replacing the database and password:</p>
      <pre>{`CREATE USER 'foundry'@'%' IDENTIFIED BY 'choose-a-password';
GRANT SELECT ON app.* TO 'foundry'@'%';`}</pre>
      <p>
        A sync reads each table in its own transaction, so tables can reflect
        slightly different moments.
      </p>
      <DatabaseReach />
    </>
  ),
  sqlserver: () => (
    <>
      <p>
        Run this as an administrator, replacing the database and password (in
        Azure SQL, run <code>CREATE LOGIN</code> in <code>master</code>):
      </p>
      <pre>{`CREATE LOGIN foundry_readonly WITH PASSWORD = 'choose-a-password';
USE app;
CREATE USER foundry_readonly FOR LOGIN foundry_readonly;
GRANT SELECT ON SCHEMA::dbo TO foundry_readonly;`}</pre>
      <p>
        Enter the host name alone: for a named instance, give its TCP port. To
        read a table’s changes instead of all of it on every sync, give it a{" "}
        <code>rowversion</code> column, which SQL Server updates on every write,
        and name it under Connection options › Cursor columns. A database with
        snapshot isolation allowed is read at one moment per table.
      </p>
      <p>
        Helix verifies the server’s certificate, so give SQL Server one for its
        host name (in its subject alternative names), from a public CA or your
        own, and paste your CA under Connection options. The certificate SQL
        Server makes for itself when it has none can’t be verified, and is made
        again at every restart. Without one, choose “{noTlsLabel("sqlserver")}”:
        the password is encrypted, but nothing is verified and the data isn’t.
      </p>
      <DatabaseReach />
    </>
  ),
  mongodb: () => (
    <>
      <p>
        On MongoDB Atlas, open your project’s Database &amp; Network Access page
        (under Security in the sidebar). On Database Users, click Add New
        Database User, choose Password, and give it a read-only role: the
        built-in role <code>readAnyDatabase</code>, or under Specific
        Privileges, <code>read</code> on each database to read. Then, under IP
        Access List, click Add IP Address and add <HelixAddresses /> On
        Clusters, click Connect, choose Drivers and copy the connection string.
      </p>
      <p>On your own server, run this in mongosh, replacing the database:</p>
      <pre>{`use admin
db.createUser({
  user: "foundry",
  pwd: passwordPrompt(),
  roles: [{ role: "read", db: "app" }]
})`}</pre>
      <p>
        Paste the connection string here; a password in it is taken out and kept
        apart. Each collection becomes a table keyed by <code>_id</code>, its
        columns the top-level fields of 1,000 of its documents (nested documents
        and arrays are JSON). On a replica set or sharded cluster, as Atlas
        always is, syncs read only what changed through change streams, which
        the <code>read</code> role allows. A standalone server has none: name a
        field the application sets on every write under Connection options ›
        Cursor fields, or each sync reads every collection.
      </p>
      {LOCAL ? (
        <p>
          Foundry connects from inside Docker, so a server on this computer is{" "}
          <code>host.docker.internal</code>, not <code>localhost</code>.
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
  snowflake: () => (
    <>
      <p>
        Helix signs in as a user with an RSA key pair and reads through
        Snowflake’s SQL API. Make the key pair, without a passphrase:
      </p>
      <pre>{`openssl genrsa 2048 | openssl pkcs8 -topk8 -nocrypt -out foundry_key.p8
openssl rsa -in foundry_key.p8 -pubout -out foundry_key.pub`}</pre>
      <p>
        Then, as an administrator, make a small warehouse that suspends itself,
        a read-only role and its user, pasting the public key without its BEGIN
        and END lines:
      </p>
      <pre>{`CREATE WAREHOUSE FOUNDRY_XS WAREHOUSE_SIZE = XSMALL
  AUTO_SUSPEND = 60 AUTO_RESUME = TRUE INITIALLY_SUSPENDED = TRUE;
CREATE ROLE FOUNDRY_READER;
GRANT USAGE ON WAREHOUSE FOUNDRY_XS TO ROLE FOUNDRY_READER;
GRANT USAGE ON DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT USAGE ON ALL SCHEMAS IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT USAGE ON FUTURE SCHEMAS IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT SELECT ON ALL TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
GRANT SELECT ON FUTURE TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;
CREATE USER FOUNDRY TYPE = SERVICE DEFAULT_ROLE = FOUNDRY_READER
  DEFAULT_SECONDARY_ROLES = () DEFAULT_WAREHOUSE = FOUNDRY_XS
  RSA_PUBLIC_KEY = 'MIIBIjANBgkqh…';
GRANT ROLE FOUNDRY_READER TO USER FOUNDRY;`}</pre>
      <p>
        A schema with future grants of its own ignores the database’s: run{" "}
        <code>
          GRANT SELECT ON FUTURE TABLES IN SCHEMA ANALYTICS.&lt;schema&gt; TO
          ROLE FOUNDRY_READER
        </code>{" "}
        there too. Helix reads tables, not views.
      </p>
      <p>
        Paste the private key (<code>foundry_key.p8</code>) here. Every read
        runs on the warehouse and spends its credits: a table without a cursor
        column is read in full, so such a connection syncs at most every six
        hours. Give large tables a cursor column, a timestamp or number the
        application sets on every write, to read only their changes. A cursor
        column needs the table’s primary key declared (
        <code>ALTER TABLE … ADD PRIMARY KEY (ID)</code>), and rows deleted since
        are found when Helix next reads the table in full.
      </p>
      {!LOCAL && EGRESS_IPS.length > 0 && (
        <p>
          If a network policy limits the account, allow <HelixAddresses />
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
      <pre>{`CREATE USER foundry IDENTIFIED BY "choose-a-password";
GRANT CREATE SESSION TO foundry;
-- 23ai and later: every table of the schema, new ones too
GRANT SELECT ANY TABLE ON SCHEMA app TO foundry;
-- Before 23ai: each table (run again for new ones)
BEGIN
  FOR t IN (SELECT table_name FROM all_tables WHERE owner = 'APP') LOOP
    EXECUTE IMMEDIATE 'GRANT SELECT ON APP."' || t.table_name || '" TO foundry';
  END LOOP;
END;
/`}</pre>
      <p>
        <strong>Autonomous Database</strong> connects with TLS and no wallet. On
        its Details page, under Network: next to Access control list, click Edit
        and add Helix’s address as an IP address; then next to Mutual TLS (mTLS)
        authentication, click Edit and clear “Require mutual TLS (mTLS)
        authentication”. Under Database connection, choose TLS for TLS
        authentication: a connection string there names the host (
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
        in full. Helix reads tables, not views.
      </p>
      <DatabaseReach />
    </>
  ),
  redshift: (form) => {
    const schema = (form.kind === "redshift" && form.schema.trim()) || "public";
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
              Then, as an administrator, in Query editor v2 or any SQL client,
              make a user that reads the schema (a password needs 8 to 64
              characters, with an upper-case letter, a lower-case letter and a
              digit):
            </p>
            <pre>{`CREATE USER foundry_reader PASSWORD 'Choose-a-passw0rd';
GRANT USAGE ON SCHEMA ${schema} TO foundry_reader;
GRANT SELECT ON ALL TABLES IN SCHEMA ${schema} TO foundry_reader;
ALTER DEFAULT PRIVILEGES IN SCHEMA ${schema} GRANT SELECT ON TABLES TO foundry_reader;`}</pre>
          </>
        )}
        <p>
          Helix connects from the internet, so turn on{" "}
          <strong>Publicly accessible</strong> (a workgroup’s{" "}
          <strong>Data access</strong> › <strong>Network and security</strong> ›{" "}
          <strong>Edit</strong>; a cluster’s <strong>Actions</strong> ›{" "}
          <strong>Modify publicly accessible setting</strong>) and add an
          inbound rule for port 5439 to its VPC security group from{" "}
          <HelixAddresses cidr />
        </p>
        <p>
          A table without a cursor column is read in full on every sync, which a
          Serverless workgroup bills as compute. Give large tables a cursor
          column (under Advanced), a timestamp, date or integer your application
          sets on every write, to read only their changes. Redshift doesn’t
          enforce keys, but Helix merges changed rows by the table’s primary
          key, so declare one (
          <code>ALTER TABLE orders ADD PRIMARY KEY (id)</code>). Rows deleted
          since are found when Helix next reads the table in full.
        </p>
      </>
    );
  },
  databricks: (form) => {
    const sp = form.kind === "databricks" && form.auth === "oauth",
      who = sp ? "<client ID>" : "<your email>";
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
              <strong>Application Id</strong> is the client ID.
            </li>
            <li>
              On its <strong>Secrets</strong> tab, click{" "}
              <strong>Generate secret</strong>, enter a lifetime (at most 730
              days), choose <strong>Other APIs</strong> ›{" "}
              <strong>Add scope</strong> › <code>sql</code>, keep its access at{" "}
              <strong>Read + Restricted query</strong> (Helix only reads), and
              click <strong>Generate</strong>. Copy the secret: it shows only
              once.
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
              <strong>Generate</strong>.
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
            , unless <strong>All workspace users</strong> already can use it.
            Its ID is beside its name on <strong>Overview</strong>, and ends the{" "}
            <strong>HTTP path</strong> under <strong>Connection details</strong>{" "}
            (paste either).
          </li>
          <li>
            In the SQL editor, grant {sp ? "it" : "yourself"} the catalog’s data
            {sp ? ", naming the service principal by its client ID" : ""}:
          </li>
        </ol>
        <pre>{`GRANT USE CATALOG ON CATALOG main TO \`${who}\`;
GRANT USE SCHEMA ON CATALOG main TO \`${who}\`;
GRANT SELECT ON CATALOG main TO \`${who}\`;`}</pre>
        <p>
          Grants on the catalog cover the schemas and tables made later too.
          Every read runs on the warehouse and spends its DBUs: a table without
          a cursor column is read in full, so such a connection syncs at most
          every six hours, and a stopped warehouse starts for it (a serverless
          one in seconds, a classic one in minutes). Give large tables a cursor
          column, a timestamp or number the application sets on every write, to
          read only their changes. A cursor column needs the table’s primary key
          declared (<code>ALTER TABLE … ADD CONSTRAINT … PRIMARY KEY (id)</code>
          , on NOT NULL columns), and rows deleted since are found when Helix
          next reads the table in full.
        </p>
        {!LOCAL && EGRESS_IPS.length > 0 && (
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
        In SAP HANA Cloud Central, open the instance’s actions menu and choose{" "}
        <strong>Copy SQL Endpoint</strong>: paste it as the host (it includes
        port 443). Then choose <strong>Open SQL Console</strong> and, as an
        administrator such as DBADMIN, make a read-only user, replacing the
        schema and password:
      </p>
      <pre>{`CREATE USER FOUNDRY PASSWORD "Choose-a-password1"
  NO FORCE_FIRST_PASSWORD_CHANGE;
ALTER USER FOUNDRY DISABLE PASSWORD LIFETIME;
GRANT SELECT ON SCHEMA SALES TO FOUNDRY;`}</pre>
      <p>
        Grant each schema to read, or leave Schemas blank to read every schema
        the user can (never SAP’s own). Helix reads tables, not views. To read a
        table’s changes instead of all of it on every sync, name a timestamp or
        integer column its application sets on every write under Connection
        options › Cursor columns; the table needs a primary key, and rows
        deleted since are found when Helix next reads it in full.
      </p>
      {LOCAL ? (
        <DatabaseReach />
      ) : (
        <p>
          SAP HANA Cloud takes connections only from the addresses its instance
          allows: in SAP HANA Cloud Central, open the instance’s{" "}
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
  bigquery: () => (
    <>
      <p>
        Helix runs read-only queries in the project, billed to it by the bytes
        of the columns they read, and reads tables, not views. A table without a
        cursor column is read in full, so such a connection syncs at most every
        six hours, and a test says how much a full read scans. Give large tables
        a cursor column, a <code>TIMESTAMP</code>, <code>DATETIME</code>,{" "}
        <code>DATE</code> or <code>INT64</code> the application sets on every
        write, to read only their changes: it needs the table’s primary key
        declared (
        <code>ALTER TABLE sales.orders ADD PRIMARY KEY (id) NOT ENFORCED</code>
        ), and a table partitioned by that column is read only from its recent
        partitions. Rows deleted since are found when Helix next reads the table
        in full.
      </p>
      <ol>
        <li>
          In the{" "}
          <External href="https://console.cloud.google.com/iam-admin/serviceaccounts/create">
            Google Cloud console
          </External>
          , pick the project that holds the datasets and create a service
          account (“foundry-reader”). Click <strong>Create and continue</strong>
          , grant it <strong>BigQuery Job User</strong> on the project, then
          click <strong>Done</strong>.
        </li>
        <li>
          In{" "}
          <External href="https://console.cloud.google.com/bigquery">
            BigQuery
          </External>
          ’s Explorer, open each dataset to read, click <strong>Sharing</strong>{" "}
          › <strong>Permissions</strong> › <strong>Add principal</strong>, enter
          the service account’s email and grant it{" "}
          <strong>BigQuery Data Viewer</strong>. Granted on the project instead,
          it reads every dataset there.
        </li>
        <li>
          Back in Service accounts, click the account’s email ›{" "}
          <strong>Keys</strong> › <strong>Add key</strong> ›{" "}
          <strong>Create new key</strong> › <strong>JSON</strong>, and paste the
          file it downloads here. If key creation is off (the{" "}
          <code>iam.disableServiceAccountKeyCreation</code> policy, on by
          default in organizations made since May 2024), an organization policy
          admin must allow it for this project.
        </li>
      </ol>
    </>
  ),
  clickhouse: () => (
    <>
      <p>
        Helix reads through ClickHouse’s HTTP interface, over HTTPS on port
        8443. On ClickHouse Cloud, select your service, click{" "}
        <strong>Connect</strong> and choose <strong>HTTPS</strong>: paste the
        URL its <code>curl</code> example shows as the host.
      </p>
      <p>
        Then make a read-only user, in the Cloud console’s SQL console or{" "}
        <code>clickhouse-client</code>, replacing the database and password
        (Cloud asks for at least 12 characters, mixing cases, digits and
        symbols):
      </p>
      <pre>{`CREATE USER foundry_reader IDENTIFIED BY 'choose-a-Long-password-1'
  SETTINGS readonly = 2;
GRANT SELECT ON analytics.* TO foundry_reader;`}</pre>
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
        next reads the table in full. Every sync wakes an idle Cloud service.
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
          <strong>Add IPs</strong> to allow Helix’s.
        </p>
      )}
    </>
  ),
  s3: () => (
    <>
      <p>
        Helix reads Parquet, JSON, JSON Lines and CSV files (plain, gzip, zstd
        or bzip2) from one folder of a bucket. Files with the same shape become
        one table, named after their folder or file name, and every sync reads
        them all again.
      </p>
      {!LOCAL && (
        <p>
          With an IAM role, Helix assumes it with this workspace’s external ID.
          The role’s trust policy must require that ID: Helix won’t use a role
          that doesn’t, and checks this on every test and sync with an ID that
          must fail, which your CloudTrail shows as a denied AssumeRole.
        </p>
      )}
      <p>
        If the bucket uses a customer-managed KMS key, also allow{" "}
        <code>kms:Decrypt</code> on that key. AWS bills your account for the
        requests and for data transferred out of the bucket’s region. For
        Cloudflare R2, MinIO, Backblaze B2 or Wasabi, use an access key and set
        the endpoint under Advanced.
      </p>
    </>
  ),
  salesforce: () => (
    <ol>
      <li>
        Make a user for Foundry to read as: in Setup, <strong>Users</strong> →{" "}
        <strong>New User</strong> with the{" "}
        <strong>Salesforce Integration</strong> licence and the{" "}
        <strong>Minimum Access - API Only Integrations</strong> profile. On the
        user’s page, under <strong>Permission Set License Assignments</strong>,
        click <strong>Edit Assignments</strong> and assign{" "}
        <strong>Salesforce API Integration</strong>: without it the user can’t
        be given access to accounts, contacts or other objects.
      </li>
      <li>
        Give the user a permission set with <strong>API Enabled</strong>, and in
        its <strong>Object Settings</strong>, for each object to sync,{" "}
        <strong>Read</strong>, <strong>View All</strong> where offered, and{" "}
        <strong>Read Access</strong> on its fields: a field the user can’t read
        isn’t synced. Foundry reads exactly what this user can.
      </li>
      <li>
        In Setup, open <strong>External Client App Manager</strong> →{" "}
        <strong>New External Client App</strong>, named “Helix Foundry”, with a
        contact email. Open <strong>API (Enable OAuth Settings)</strong>, check{" "}
        <strong>Enable OAuth</strong>, enter any callback URL (such as{" "}
        <code>https://login.salesforce.com/services/oauth2/success</code>; this
        flow doesn’t use it), add the{" "}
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
        On the app’s <strong>Policies</strong> tab, click <strong>Edit</strong>,
        and under <strong>OAuth Policies</strong> check{" "}
        <strong>Enable Client Credentials Flow</strong> and set{" "}
        <strong>Run As (Username)</strong> to the user above; save. Then, on the{" "}
        <strong>Settings</strong> tab under <strong>OAuth Settings</strong>,
        click <strong>Consumer Key and Secret</strong> (Salesforce emails you a
        code first, and shows them in a new tab) and paste both below.
      </li>
      <li>
        The My Domain URL is under <strong>Setup → My Domain</strong>, ending in{" "}
        <code>.my.salesforce.com</code>. Foundry only reads: accounts, contacts,
        leads, opportunities, cases, tasks, events, products, quotes and other
        standard objects, and every custom object. It leaves at least 10% of the
        org’s daily API requests to your other integrations.
      </li>
    </ol>
  ),
  atlassian: () => (
    <ol>
      <li>
        Sign in to Atlassian as the account Foundry should read as, one with
        access to Jira, Confluence or both on the site: best a user of its own
        that can only browse what Foundry should read, not an Atlassian service
        account, whose tokens are scoped. Jira users need the{" "}
        <strong>Browse users and groups</strong> global permission.
      </li>
      <li>
        At{" "}
        <External href="https://id.atlassian.com/manage-profile/security/api-tokens">
          id.atlassian.com → Security → API tokens
        </External>
        , click <strong>Create API token</strong> (not{" "}
        <strong>Create API token with scopes</strong>, which this connection
        can’t use), name it “Helix Foundry” and choose the longest expiry, a
        year: syncs stop when it expires.
      </li>
      <li>
        Paste the token below with the account’s email and your site (
        <code>https://acme.atlassian.net</code>). Foundry only reads: Jira’s
        projects, issues, comments, links and users, and Confluence’s spaces and
        pages, keeping each page as a document in Pages. Name project or space
        keys to read only those.
      </li>
    </ol>
  ),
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
        read it. It reads events and persons, and changes nothing.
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
        file) and PDF (up to 3 MiB) you can open becomes a document.
      </li>
      <li>
        The directory of your organization’s people needs an admin to sign in;
        for anyone else, that table is left out.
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

// A read-only user's SQL, in the engine's words, for the database named.
const readOnlyUser = (
  kind: "postgres" | "mysql",
  database: string,
  password = "choose-a-password",
) =>
  kind === "postgres"
    ? `CREATE ROLE foundry_readonly LOGIN PASSWORD '${password}';
GRANT CONNECT ON DATABASE ${database} TO foundry_readonly;
GRANT USAGE ON SCHEMA public TO foundry_readonly;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO foundry_readonly;`
    : `CREATE USER 'foundry'@'%' IDENTIFIED BY '${password}';
GRANT SELECT ON ${database}.* TO 'foundry'@'%';`;

// What a hosted service's guide reads of the form: its engine and host (an
// RDS host's region names its CA bundle).
type ProviderForm = { kind: "postgres" | "mysql"; host: string };

// Each hosted service's steps, from its own docs (console labels as they
// read): the read-only user, where the host and port are, letting Helix's
// addresses in, and what its TLS needs of the form.
const providerGuides: Record<
  DatabaseProvider,
  (form: ProviderForm) => ReactNode
> = {
  supabase: () => (
    <ol>
      <li>
        In the project’s <strong>SQL Editor</strong>, make a read-only role:
        <pre>{readOnlyUser("postgres", "postgres")}</pre>
      </li>
      <li>
        Click <strong>Connect</strong> at the top of the project and choose{" "}
        <strong>Session pooler</strong>. Copy its host (
        <code>aws-….pooler.supabase.com</code>) and port <code>5432</code>; the
        database is <code>postgres</code>. On the pooler the username is the
        role, a dot and the project ref (the dialog shows{" "}
        <code>postgres.&lt;project-ref&gt;</code>): enter{" "}
        <code>foundry_readonly.&lt;project-ref&gt;</code>.
      </li>
      <li>
        The session pooler suits Helix, which connects for each sync and reads
        each table in one long transaction. Not the transaction pooler (port{" "}
        <code>6543</code>): it doesn’t keep the prepared statements a sync reads
        with. The direct host (<code>db.&lt;project-ref&gt;.supabase.co</code>,
        the role alone as the username) works where the project has the IPv4
        add-on; without it, it answers over IPv6 only.
      </li>
      <li>
        Supabase signs its certificates with its own CA. In{" "}
        <strong>Database Settings › SSL Configuration</strong>, click{" "}
        <strong>Download certificate</strong> and paste it under Connection
        options › CA certificate. You can turn on{" "}
        <strong>Enforce SSL on incoming connections</strong> there too.
      </li>
      <li>
        If the project has <strong>Network Restrictions</strong> (Database
        Settings), allow <HelixAddresses cidr />
      </li>
    </ol>
  ),
  neon: () => (
    <ol>
      <li>
        In the <strong>SQL Editor</strong>, on the branch and database to
        import, make a read-only role. Neon refuses a password of under 60 bits
        of entropy: use 12 or more mixed characters.
        <pre>
          {readOnlyUser("postgres", "neondb", "Choose-a-l0ng-Passw0rd")}
        </pre>
      </li>
      <li>
        Click <strong>Connect</strong> on the project’s dashboard, choose the
        branch, database and role, and turn <strong>Connection pooling</strong>{" "}
        off. Copy the host (<code>ep-….neon.tech</code>, without{" "}
        <code>-pooler</code>): a sync reads each table in one long transaction,
        which Neon advises a direct connection for.
      </li>
      <li>
        Neon requires TLS, with a certificate from a public CA Helix trusts:
        leave Encryption as it is, with no CA certificate.
      </li>
      <li>
        If the project allows only listed addresses (
        <strong>Settings › Networking › Public internet access</strong>, then{" "}
        <strong>Save changes</strong>), add <HelixAddresses />
      </li>
    </ol>
  ),
  rds: ({ kind, host }) => (
    <ol>
      <li>
        Connect as the master user and make a read-only user:
        <pre>{readOnlyUser(kind, "app")}</pre>
      </li>
      <li>
        In the RDS console, open the database’s{" "}
        <strong>Connectivity &amp; security</strong> tab and copy its{" "}
        <strong>Endpoint</strong> and <strong>Port</strong>. An Aurora cluster
        has a writer endpoint (<code>….cluster-…</code>) and a reader endpoint (
        <code>….cluster-ro-…</code>); either reads the same data.
      </li>
      <li>
        It must be reachable from the internet: <strong>Public access</strong>{" "}
        on (Modify › Connectivity › Additional configuration), in subnets with
        an internet gateway.
      </li>
      <li>
        Under <strong>VPC security groups</strong>, open its group, then{" "}
        <strong>Inbound rules › Edit inbound rules › Add rule</strong>, with
        Type{" "}
        <strong>{kind === "postgres" ? "PostgreSQL" : "MYSQL/Aurora"}</strong>{" "}
        and Source <strong>Custom</strong>, then <strong>Save rules</strong>.
        Allow <HelixAddresses cidr />
      </li>
      <li>
        RDS signs its certificates with Amazon’s RDS CA. Download{" "}
        <External href={rdsBundleUrl(host)}>
          {rdsBundleUrl(host).includes("/global/")
            ? "the RDS CA bundle"
            : "your region’s RDS CA bundle"}
        </External>{" "}
        and paste it under Connection options › CA certificate. An RDS Proxy
        endpoint has a public certificate and needs none.
      </li>
    </ol>
  ),
  cloudsql: ({ kind }) => (
    <ol>
      <li>
        Connect as the <code>{kind === "postgres" ? "postgres" : "root"}</code>{" "}
        user and make a read-only user:
        <pre>{readOnlyUser(kind, "app")}</pre>
      </li>
      <li>
        The host is the instance’s public IP address, on its Overview page. In
        its <strong>Connections › Networking</strong>, check{" "}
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
        <External href="https://docs.cloud.google.com/sql/docs/postgres/customer-managed-ca">
          customer-managed CA
        </External>{" "}
        with a{" "}
        <External href="https://docs.cloud.google.com/sql/docs/postgres/custom-dns-name">
          custom DNS name
        </External>{" "}
        of yours that resolves to its public IP, enter that name as the host and
        paste your CA under Connection options. Otherwise the only way in is No
        TLS under Connection options, with the instance’s SSL mode (
        <strong>Connections › Security</strong>) allowing unencrypted traffic,
        and the data then crosses the internet unencrypted.
      </li>
    </ol>
  ),
  azure: ({ kind }) => (
    <ol>
      <li>
        Connect as the server’s administrator and make a read-only user:
        <pre>{readOnlyUser(kind, "app")}</pre>
      </li>
      <li>
        The host is the <strong>Server name</strong> on the server’s Overview (
        <code>
          ….{kind === "postgres" ? "postgres" : "mysql"}.database.azure.com
        </code>
        ), and the username the user alone.
      </li>
      <li>
        Under <strong>Settings › Networking</strong>, with public access
        (allowed IP addresses), add a firewall rule per address, the address
        both its <strong>Start IP address</strong> and{" "}
        <strong>End IP address</strong>, then click <strong>Save</strong>. The
        addresses: <HelixAddresses />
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
}: {
  form: ConnectionForm;
  provider?: DatabaseProvider;
}) {
  return (
    <div className="span2 muted small connection-guide">
      {provider && (form.kind === "postgres" || form.kind === "mysql")
        ? providerGuides[provider]({ kind: form.kind, host: form.host })
        : guides[form.kind](form)}
    </div>
  );
}
